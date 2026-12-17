package app

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/filter"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 价格变化监控：StockPing 只发补货 / 售罄事件，改价没有任何事件可依赖，
// 因此这里保存每个套餐最后一次观察到的价格（product_prices 表），
// 每次目录刷新时与最新快照比较：金额、币种与计费周期都能对上才算改价。
// 计费周期从月付改年付时金额不可比，只更新基线，避免把切换周期误报成涨价。

// priceOf 取产品的价格信息；上游没给价格时 ok 为 false。
func priceOf(p source.Product) (store.ProductPrice, bool) {
	if p.Price == nil {
		return store.ProductPrice{}, false
	}
	pp := store.ProductPrice{ProductID: p.ID, Currency: p.Price.Currency, Cycle: p.Price.Cycle, Text: strings.TrimSpace(p.Price.Text)}
	if p.Price.Amount != nil {
		amount := *p.Price.Amount
		pp.Amount = &amount
	}
	if pp.Text == "" && pp.Amount != nil {
		// 上游只给金额、没给展示文本时自己拼一个，保证历史与推送里能看到价格。
		pp.Text = strings.TrimSpace(fmt.Sprintf("%g %s/%s", *pp.Amount, pp.Currency, pp.Cycle))
	}
	return pp, pp.Text != "" || pp.Amount != nil
}

// comparable 表示两笔价格可以直接比较金额：都有金额，且币种与计费周期一致。
func comparable(p, o store.ProductPrice) bool {
	return p.Amount != nil && o.Amount != nil &&
		strings.EqualFold(p.Currency, o.Currency) && strings.EqualFold(p.Cycle, o.Cycle)
}

// samePrice 判断两笔价格是否完全一致（含展示文本），用于跳过多余的基线写入。
func samePrice(a, b store.ProductPrice) bool {
	if a.Text != b.Text || a.Currency != b.Currency || a.Cycle != b.Cycle || (a.Amount == nil) != (b.Amount == nil) {
		return false
	}
	return a.Amount == nil || math.Abs(*a.Amount-*b.Amount) < 0.005
}

// priceChange 为一次改价：同一产品 ID 的旧价与新价。
type priceChange struct {
	product source.Product
	old     store.ProductPrice
	cur     store.ProductPrice
}

// diffPrices 比较价格基线与本次观察到的价格，返回改价列表与需要写入的基线。
// 只处理 merchants（当前监听的商家）：其余商家的价格变化不记录，避免历史被无关商家刷屏；
// 首次见到某个套餐时只建立基线，不算改价。
func diffPrices(baselines map[string]store.ProductPrice, products []source.Product, merchants []string) ([]priceChange, []store.ProductPrice) {
	var changes []priceChange
	var updates []store.ProductPrice
	now := time.Now()
	for _, p := range products {
		if !slices.Contains(merchants, p.Merchant) {
			continue
		}
		cur, ok := priceOf(p)
		if !ok {
			continue
		}
		cur.Updated = now
		base, seen := baselines[p.ID]
		if !seen || !samePrice(base, cur) {
			updates = append(updates, cur)
		}
		if !seen || !comparable(base, cur) || math.Abs(*cur.Amount-*base.Amount) < 0.005 {
			continue
		}
		changes = append(changes, priceChange{product: p, old: base, cur: cur})
	}
	return changes, updates
}

// recordPriceChanges 把同一 SKU 的价格变化记入补货历史，并按对应来源的“价格变动也推送”决定是否推送。
// 未开启该开关时仍然记录，页面上能看到调价轨迹。
func (a *App) recordPriceChanges(ctx context.Context, products []source.Product) {
	cfg := a.Config()
	merchants := a.stockPingMerchants(cfg)
	if cfg.Stock.Exchange.Enabled {
		merchants = append(merchants, exchangeMerchant)
	}
	if len(merchants) == 0 {
		return
	}
	baselines, err := a.Store.PriceBaselines(ctx)
	if err != nil {
		a.Log("error", "stock", err.Error())
		return
	}
	changes, updates := diffPrices(baselines, products, merchants)
	if err := a.Store.SavePriceBaselines(ctx, updates); err != nil {
		// 基线写失败只影响下一轮比较，不阻止本轮记录与推送。
		a.Log("error", "stock", err.Error())
	}
	if len(changes) == 0 {
		return
	}
	pushes := 0
	for _, c := range changes {
		p := c.product
		p.MerchantName = a.merchantNameOf(p)
		m := filter.MatchStock(source.StockEvent{Type: "price", Product: p}, cfg)
		rec := &store.StockEvent{
			Type: "price", TS: time.Now(), ProductID: p.ID, Merchant: p.Merchant, MerchantName: a.merchantNameOf(p),
			Line: p.Line, Name: p.Name, SpecText: p.SpecText, URL: p.URL,
			Price: c.cur.Text, OldPrice: c.old.Text, InStock: p.InStock,
			Matched: m.Matched, MatchReason: m.Reason, Picked: m.Picked,
		}
		if a.insertLocalEvent(ctx, cfg, rec, m.Push) {
			pushes++
		}
		a.Log("info", "stock", fmt.Sprintf("价格变化：%s %s，%s → %s", rec.MerchantName, rec.Name, rec.OldPrice, rec.Price))
	}
	if pushes > 0 {
		a.requestPush(ctx)
	}
}

// seedPrices 只把当前价格写成基线，不产生改价事件（首次接入交易所时建立基线用）。
func (a *App) seedPrices(ctx context.Context, products []source.Product) {
	now := time.Now()
	var prices []store.ProductPrice
	for _, p := range products {
		pp, ok := priceOf(p)
		if !ok {
			continue
		}
		pp.Updated = now
		prices = append(prices, pp)
	}
	if err := a.Store.SavePriceBaselines(ctx, prices); err != nil {
		a.Log("error", "stock", err.Error())
	}
}

// merchantNameOf 优先用产品自带的商家名，缺失时回退到目录里的商家名。
func (a *App) merchantNameOf(p source.Product) string {
	if p.MerchantName != "" {
		return p.MerchantName
	}
	return a.MerchantName(p.Merchant)
}

// parsePriceAmount 取价格文本里的第一个数字，如 "¥144/月" → 144、"$39.90/年" → 39.9。
func parsePriceAmount(s string) (float64, bool) {
	start := strings.IndexFunc(s, func(r rune) bool { return (r >= '0' && r <= '9') || r == '.' })
	if start < 0 {
		return 0, false
	}
	end := start
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.') {
		end++
	}
	v, err := strconv.ParseFloat(s[start:end], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// PriceDeltaText 把旧价与新价拼成展示文本：“¥198/月 → ¥168/月（-15%）”。
// 解析不出金额时只显示箭头，不做猜测。
func PriceDeltaText(oldPrice, newPrice string) string {
	oldPrice, newPrice = strings.TrimSpace(oldPrice), strings.TrimSpace(newPrice)
	if oldPrice == "" || newPrice == "" {
		return ""
	}
	text := oldPrice + " → " + newPrice
	oldAmount, ok1 := parsePriceAmount(oldPrice)
	newAmount, ok2 := parsePriceAmount(newPrice)
	if !ok1 || !ok2 || oldAmount <= 0 {
		return text
	}
	pct := (newAmount - oldAmount) / oldAmount * 100
	if math.Abs(pct) < 0.05 {
		return text
	}
	sign := "-"
	if pct > 0 {
		sign = "+"
	}
	abs := math.Abs(pct)
	if abs >= 10 {
		return fmt.Sprintf("%s（%s%.0f%%）", text, sign, abs)
	}
	return fmt.Sprintf("%s（%s%.1f%%）", text, sign, abs)
}

// priceDown 判断改价方向；解析不出金额时按“未降价”处理。
func priceDown(oldPrice, newPrice string) bool {
	o, ok1 := parsePriceAmount(oldPrice)
	n, ok2 := parsePriceAmount(newPrice)
	return ok1 && ok2 && n < o
}

// FormatPriceChange 生成单个套餐的价格变动推送：标题“🔽 套餐｜商家 价格变动”，
// 正文为配置、旧价 → 新价（幅度），以及命中的规则与链接。
func FormatPriceChange(rec *store.StockEvent, showLink bool) notify.Message {
	icon, img := "🔼", notify.IconSoldout
	if priceDown(rec.OldPrice, rec.Price) {
		icon, img = "🔽", notify.IconRestock
	}
	title := stockTitle(icon, rec.MerchantName, "价格变动", stockName(rec.Name, rec.Line), 1)
	lines := stockSpecLines(rec.SpecText, "", rec.Merchant == exchangeMerchant)
	if d := PriceDeltaText(rec.OldPrice, rec.Price); d != "" {
		lines = append(lines, d)
	}
	if rec.Picked && rec.MatchReason != "" {
		lines = append(lines, "★ "+rec.MatchReason)
	}
	if showLink && rec.URL != "" {
		lines = append(lines, rec.URL)
	}
	return notify.Message{Category: notify.CatStock, Title: title, Body: strings.Join(lines, "\n"), URL: rec.URL, ImgURL: img}
}

// FormatPriceChanges 把同一商家同一批的多款改价合并为一条推送，最多列出 mergeShown 个。
func FormatPriceChanges(recs []*store.StockEvent, showLink bool) notify.Message {
	first := recs[0]
	if len(recs) == 1 {
		return FormatPriceChange(first, showLink)
	}
	title := stockTitle("💹", first.MerchantName, "价格变动", stockName(first.Name, first.Line), len(recs))
	var lines []string
	for i, r := range recs {
		if i == mergeShown {
			lines = append(lines, fmt.Sprintf("……另有 %d 个", len(recs)-mergeShown))
			break
		}
		line := joinNonEmpty(" · ", r.Name, Oneline(r.SpecText), PriceDeltaText(r.OldPrice, r.Price))
		if showLink && r.URL != "" {
			line += "\n" + r.URL
		}
		lines = append(lines, line)
	}
	return notify.Message{Category: notify.CatStock, Title: title, Body: strings.Join(lines, "\n"), URL: first.URL, ImgURL: notify.IconRestock}
}
