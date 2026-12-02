package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// priceProduct 造一个带价格的套餐；cycle 为空表示上游没给计费周期。
func priceProduct(id, merchant, name string, amount float64, cycle, text string) source.Product {
	price := &source.Price{Amount: &amount, Currency: "CNY", Cycle: cycle, Text: text}
	p := source.Product{ID: id, Merchant: merchant, MerchantName: strings.ToUpper(merchant), Name: name, SpecText: "1C1G", Price: price}
	if text == "" {
		p.Price.Text = ""
	}
	return p
}

// catalogServer 模拟 StockPing 的商家与产品接口；?merchant=a,b 时只返回这些商家的产品。
func catalogServer(t *testing.T, merchants *[]source.Merchant, products *[]source.Product) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/merchants") {
			json.NewEncoder(w).Encode(map[string]any{"merchants": *merchants})
			return
		}
		list := *products
		if q := r.URL.Query().Get("merchant"); q != "" {
			ids := strings.Split(q, ",")
			var filtered []source.Product
			for _, p := range list {
				if slices.Contains(ids, p.Merchant) {
					filtered = append(filtered, p)
				}
			}
			list = filtered
		}
		json.NewEncoder(w).Encode(map[string]any{"products": list})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func priceEvents(t *testing.T, a *App, ctx context.Context) []*store.StockEvent {
	t.Helper()
	events, _, err := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "price"})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// 同一 SKU 改价：记录旧价与新价，规则开启“价格变动也推送”时推送，否则只记录。
// 计费周期变化（月付改年付）金额不可比，不算改价；未订阅商家改价不记录。
func TestPriceChangeRecordsAndPushes(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.StockRules = []config.StockRule{{ID: "r1", Name: "DMIT 整家", Enabled: true, Merchants: []string{"dmit"}}}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	merchants := []source.Merchant{{ID: "dmit", Name: "DMIT"}, {ID: "vmiss", Name: "VMISS"}}
	products := []source.Product{priceProduct("dmit:1", "dmit", "LAX", 100, "month", "¥100/月")}
	srv := catalogServer(t, &merchants, &products)
	a.StockPing.Base = srv.URL

	// 首次获取目录只建立基线。
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 0 {
		t.Fatalf("首次获取目录不应推送改价: %v", got)
	}
	if got := priceEvents(t, a, ctx); len(got) != 0 {
		t.Fatalf("首次获取目录不应记录改价: %+v", got)
	}

	// 关闭开关时降价：记录但不推送。
	products[0] = priceProduct("dmit:1", "dmit", "LAX", 90, "month", "¥90/月")
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 0 {
		t.Fatalf("未开启价格变动推送时不应推送: %v", got)
	}
	events := priceEvents(t, a, ctx)
	if len(events) != 1 {
		t.Fatalf("改价记录 = %+v", events)
	}
	if events[0].OldPrice != "¥100/月" || events[0].Price != "¥90/月" || events[0].PushStatus != store.PushNone {
		t.Errorf("改价记录字段 = %+v", events[0])
	}
	// 规则覆盖了这款套餐，只是没开价格推送：应属“规则涉及”（matched=1），而不是“规则外”。
	if !events[0].Matched || !strings.Contains(events[0].MatchReason, "价格变动不推送") {
		t.Errorf("未开启开关时应命中但标注不推送: %+v", events[0])
	}

	// 开启开关后：降价与涨价都推，标题带方向。
	cfg = a.Config().Clone()
	cfg.StockRules[0].PushPrice = true
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	products[0] = priceProduct("dmit:1", "dmit", "LAX", 80, "month", "¥80/月")
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 1 || !strings.HasPrefix(got[0], "🔽 LAX｜DMIT 价格变动") {
		t.Fatalf("降价推送 = %v", got)
	}
	products[0] = priceProduct("dmit:1", "dmit", "LAX", 95, "month", "¥95/月")
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 2 || !strings.HasPrefix(got[1], "🔼 LAX｜DMIT 价格变动") {
		t.Fatalf("涨价推送 = %v", got)
	}
	if events = priceEvents(t, a, ctx); len(events) != 3 {
		t.Fatalf("改价记录 = %+v", events)
	}
	var pushed *store.StockEvent
	for _, e := range events {
		if e.OldPrice == "¥80/月" {
			pushed = e
		}
	}
	if pushed == nil || pushed.PushStatus != store.PushSent {
		t.Fatalf("推送成功的改价记录 = %+v", pushed)
	}
	msg := FormatPriceChange(pushed, true)
	if !strings.Contains(msg.Body, "¥80/月 → ¥95/月（+19%）") {
		t.Errorf("改价推送正文 = %q", msg.Body)
	}

	// 计费周期从月付改年付：金额不可比，只更新基线，不记录改价。
	products[0] = priceProduct("dmit:1", "dmit", "LAX", 960, "year", "¥960/年")
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := priceEvents(t, a, ctx); len(got) != 3 {
		t.Fatalf("切换计费周期不应记为改价: %+v", got)
	}

	// 未订阅商家的改价不记录。
	products = append(products, priceProduct("vmiss:1", "vmiss", "JP", 50, "month", "¥50/月"))
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	products[1] = priceProduct("vmiss:1", "vmiss", "JP", 40, "month", "¥40/月")
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := priceEvents(t, a, ctx); len(got) != 3 {
		t.Fatalf("未订阅商家不应记录改价: %+v", got)
	}
}

// 关注商家快刷：新上架与改价在两次快刷之间就能发现，重复快刷不会重复记录，
// 之后的全量刷新也不会把同一变化再记一遍（基线已更新）。
func TestRefreshWatchedCatchesNewListingAndPrice(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.StockRules = []config.StockRule{{ID: "r1", Name: "DMIT 整家", Enabled: true, Merchants: []string{"dmit"}, PushNew: true, PushPrice: true}}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	merchants := []source.Merchant{{ID: "dmit", Name: "DMIT"}, {ID: "akko", Name: "AkkoCloud"}}
	products := []source.Product{
		priceProduct("dmit:1", "dmit", "LAX", 100, "month", "¥100/月"),
		priceProduct("akko:1", "akko", "HKG", 30, "month", "¥30/月"),
	}
	srv := catalogServer(t, &merchants, &products)
	a.StockPing.Base = srv.URL

	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 0 {
		t.Fatalf("首次获取目录不应推送: %v", got)
	}

	// 快刷只带关注商家：新上架 dmit:2、dmit:1 降价。
	products = append(products, priceProduct("dmit:2", "dmit", "HKG", 60, "month", "¥60/月"))
	products[0] = priceProduct("dmit:1", "dmit", "LAX", 80, "month", "¥80/月")
	products = append(products, priceProduct("akko:2", "akko", "TYO", 20, "month", "¥20/月"))
	if err := a.RefreshWatched(ctx, []string{"dmit"}); err != nil {
		t.Fatal(err)
	}
	got := m.sent()
	if len(got) != 2 || !slices.Contains(got, "🆕 HKG｜DMIT 新上架") || !slices.Contains(got, "🔽 LAX｜DMIT 价格变动") {
		t.Fatalf("快刷推送 = %v", got)
	}
	if _, ok := a.Product("dmit:2"); !ok {
		t.Error("快刷拿到的新套餐应合入目录")
	}
	if _, ok := a.Product("akko:2"); ok {
		t.Error("快刷不应合入未订阅商家的套餐")
	}

	// 同样的数据再快刷一次：不重复记录。
	if err := a.RefreshWatched(ctx, []string{"dmit"}); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 2 {
		t.Fatalf("重复快刷不应再推送: %v", got)
	}
	if events := priceEvents(t, a, ctx); len(events) != 1 {
		t.Fatalf("重复快刷不应再记录改价: %+v", events)
	}

	// 随后全量刷新：基线已更新，同一改价不会再记一遍。
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 2 {
		t.Fatalf("全量刷新不应重复推送: %v", got)
	}
	if events := priceEvents(t, a, ctx); len(events) != 1 {
		t.Fatalf("全量刷新不应重复记录改价: %+v", events)
	}
}

// PriceDeltaText 只在两边都能解析出金额时给出幅度。
func TestPriceDeltaText(t *testing.T) {
	cases := []struct{ old, cur, want string }{
		{"¥198/月", "¥168/月", "¥198/月 → ¥168/月（-15%）"},
		{"$39.90/年", "$49.90/年", "$39.90/年 → $49.90/年（+25%）"},
		{"¥100/月", "¥100/月", "¥100/月 → ¥100/月"},
		{"", "¥10/月", ""},
		{"月付", "年付", "月付 → 年付"},
	}
	for _, c := range cases {
		if got := PriceDeltaText(c.old, c.cur); got != c.want {
			t.Errorf("PriceDeltaText(%q, %q) = %q，期望 %q", c.old, c.cur, got, c.want)
		}
	}
}
