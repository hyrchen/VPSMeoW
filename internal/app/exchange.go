package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/filter"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 交易所独立轮询与通知，复用普通补货的事件存储、队列及简报。
const (
	// exchangeMerchant 为交易所在目录里的商家 ID，与 StockPing 的商家不会撞车。
	exchangeMerchant = config.ExchangeMerchant
	exchangeName     = "DataWave 交易所"
	// exchangeURL 为挂单页面，作为推送与历史里的链接。
	exchangeURL = "https://datawave.sh/console/exchange"
)

// runExchange 按设置的间隔轮询交易所；关闭时把这家的挂单从目录里摘掉。
func (a *App) runExchange(ctx context.Context) {
	for {
		// 本轮会使用最新配置，合并已排队的唤醒，避免鉴权失败后立即重复请求。
		select {
		case <-ctx.Done():
			return
		case <-a.wake["exchange"]:
		default:
		}
		cfg := a.Config().Stock.Exchange
		if !cfg.Enabled {
			// 与目录刷新互斥：否则正在进行的全量刷新可能把刚摘掉的挂单又保留回来。
			a.catalogMu.Lock()
			a.catalog.dropMerchant(exchangeMerchant)
			a.catalogMu.Unlock()
			a.updateStatus("exchange", func(s *SourceStatus) {
				*s = SourceStatus{ID: s.ID, Name: s.Name}
			})
			if !a.sleep(ctx, "exchange", time.Hour) {
				return
			}
			continue
		}
		err := a.RefreshExchange(ctx)
		if ctx.Err() != nil {
			return
		}
		a.recordResult(ctx, "exchange", err)
		// 鉴权失败时不设置定时器，只响应手动验证、令牌更新和监控开关。
		if errors.Is(err, source.ErrDataWaveAuth) {
			select {
			case <-ctx.Done():
				return
			case <-a.wake["exchange"]:
				continue
			}
		}
		if !a.sleep(ctx, "exchange", time.Duration(a.Config().Stock.Exchange.IntervalSec)*time.Second) {
			return
		}
	}
}

// RefreshExchange 拉取一次在售挂单：新增的挂单按交易所设置记录与推送，并整体更新这家商家的目录。
func (a *App) RefreshExchange(ctx context.Context) error {
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	// 等待目录锁时用户可能已经清除了令牌。
	cfg := a.Config()
	if !cfg.Stock.Exchange.Enabled || cfg.Stock.Exchange.Token == "" {
		return nil
	}
	listings, err := a.DataWave.Listings(ctx, cfg.Stock.Exchange.Token)
	if err != nil {
		return err
	}
	products := exchangeProducts(listings)
	prev := a.catalog.clone()
	// 目录里还没有交易所这家商家（首次接入或重新开启）：这一轮只建立目录与价格基线，
	// 否则当前所有在售挂单都会当成“新上架”一次性推出去。
	seed := !catalogHasMerchant(prev, exchangeMerchant)
	added := addedProducts(prev, products)
	gone := goneProducts(a.Products(exchangeMerchant), products)
	before := len(a.Products(exchangeMerchant))
	a.catalog.replaceMerchant(exchangeMerchantNode(cfg, products), products)
	if seed {
		a.seedPrices(ctx, products)
	} else {
		a.recordNewListings(ctx, cfg, added)
		a.recordPriceChanges(ctx, products)
		a.recordSoldListings(ctx, cfg, gone)
	}
	if len(added) > 0 || before != len(products) {
		a.persistCatalog(ctx)
	}
	newCount := len(added)
	if seed {
		newCount = 0 // 首轮是建立基线，不能算“新增”
	}
	a.updateStatus("exchange", func(s *SourceStatus) {
		s.LastTotal, s.LastNew = len(products), newCount
	})
	return nil
}

// goneProducts 返回上一轮还在、这一轮消失的挂单（被买走或卖家撤单）。
func goneProducts(prev, cur []source.Product) []source.Product {
	now := make(map[string]bool, len(cur))
	for _, p := range cur {
		now[p.ID] = true
	}
	var out []source.Product
	for _, p := range prev {
		if !now[p.ID] {
			out = append(out, p)
		}
	}
	return out
}

// recordSoldListings 把消失的挂单记为售罄。接口只返回在售列表，买走与撤单无法区分，统一按售罄处理；
// 是否推送取决于交易所设置里的“售罄也推送”。挂单 ID 不复用，同一条不会重复记录。
func (a *App) recordSoldListings(ctx context.Context, cfg *config.Config, gone []source.Product) {
	pushes := 0
	for _, p := range gone {
		m := filter.MatchStock(source.StockEvent{Type: "soldout", ID: p.ID, Merchant: p.Merchant, Product: p}, cfg)
		rec := &store.StockEvent{
			Type: "soldout", ProductID: p.ID, Merchant: p.Merchant, MerchantName: exchangeName,
			Line: p.Line, Name: p.Name, SpecText: p.SpecText, URL: p.URL, Price: p.PriceText(),
			Matched: m.Matched, MatchReason: m.Reason, Picked: m.Picked,
		}
		if a.insertLocalEvent(ctx, cfg, rec, m.Push) {
			pushes++
		}
	}
	if len(gone) > 0 {
		a.Log("info", "stock", fmt.Sprintf("交易所有 %d 条挂单已售出或撤单", len(gone)))
	}
	if pushes > 0 {
		a.requestPush(ctx)
	}
}

// catalogHasMerchant 判断目录里是否已有这家商家。
func catalogHasMerchant(cat *Catalog, id string) bool {
	if cat == nil {
		return false
	}
	for _, m := range cat.Merchants {
		if m.ID == id {
			return true
		}
	}
	return slices.ContainsFunc(cat.Products, func(p source.Product) bool { return p.Merchant == id })
}

// exchangeMerchantNode 生成目录里的商家节点，用于标识“DataWave 交易所”。
func exchangeMerchantNode(cfg *config.Config, products []source.Product) source.Merchant {
	inStock := 0
	for _, p := range products {
		if p.InStock {
			inStock++
		}
	}
	return source.Merchant{
		ID: exchangeMerchant, Name: exchangeName,
		Products: len(products), InStock: inStock,
		PollIntervalS: float64(cfg.Stock.Exchange.IntervalSec),
		LastChecked:   time.Now().Format(time.RFC3339),
	}
}

// exchangeProducts 把挂单映射成目录里的套餐：名称是挂单标题，产品行是机房，价格是挂单价。
// 续费价、到期时间、已用流量与卖家放进配置说明，推送与历史里都能看到。
func exchangeProducts(listings []source.DataWaveListing) []source.Product {
	out := make([]source.Product, 0, len(listings))
	for _, l := range listings {
		amount := l.Price
		name := strings.TrimSpace(l.InstanceName)
		if name == "" {
			name = strings.TrimSpace(l.SecondName)
		}
		line := strings.TrimSpace(l.ClusterName)
		if line == "" {
			line = strings.TrimSpace(l.FirstName)
		}
		out = append(out, source.Product{
			ID: fmt.Sprintf("%s:%d", exchangeMerchant, l.ID), Merchant: exchangeMerchant, MerchantName: exchangeName,
			Line: line, Name: name, Status: "in_stock", InStock: true,
			Spec:     exchangeSpec(l),
			SpecText: exchangeSpecText(l),
			Price:    &source.Price{Amount: &amount, Currency: "CNY", Text: fmt.Sprintf("¥%g", l.Price)},
			URL:      exchangeURL,
		})
	}
	return out
}

func exchangeSpec(l source.DataWaveListing) source.Spec {
	cpu, ram, disk := l.CPU, l.Memory, l.Disk
	port, traffic := l.Bandwidth, l.Flows
	return source.Spec{CPU: &cpu, RAMMB: mbOf(ram), DiskGB: &disk, PortMbps: &port, TrafficGB: &traffic}
}

// mbOf 把挂单里以 GB 为单位的运存换算成 MB，与 StockPing 的字段口径一致。
func mbOf(gb float64) *float64 {
	mb := gb * 1024
	return &mb
}

// exchangeSpecText 生成挂单的配置说明，按展示顺序分行：
//
//	1C / 1G / 20GB · 1000Mbps / 666GB/月
//	续费 ¥39.00/月 · 到期 11-29
//	已用 0.86GB · 卖家 bolian4
//
// 网页表格、套餐选择器这类单行展示位用 Oneline 压平；推送按行展开。
func exchangeSpecText(l source.DataWaveListing) string {
	config := fmt.Sprintf("%sC / %s / %sGB", numText(l.CPU), memoryText(l.Memory, "G"), numText(l.Disk))
	var network []string
	if l.Bandwidth > 0 {
		network = append(network, numText(l.Bandwidth)+"Mbps")
	}
	if l.Flows > 0 {
		network = append(network, numText(l.Flows)+"GB/月")
	}
	groups := []string{joinNonEmpty(" · ", config, strings.Join(network, " / "))}
	var renew []string
	if p := strings.TrimSpace(l.RenewPrice); p != "" {
		renew = append(renew, "续费 ¥"+p+"/月")
	}
	if d := l.ExpireDay(); d != "" {
		renew = append(renew, "到期 "+d)
	}
	if s := joinNonEmpty(" · ", renew...); s != "" {
		groups = append(groups, s)
	}
	var owner []string
	if l.UsedFlows > 0 {
		owner = append(owner, fmt.Sprintf("已用 %gGB", l.UsedFlows))
	}
	if u := strings.TrimSpace(l.UserName); u != "" {
		owner = append(owner, "卖家 "+u)
	}
	if s := joinNonEmpty(" · ", owner...); s != "" {
		groups = append(groups, s)
	}
	return strings.Join(groups, "\n")
}
