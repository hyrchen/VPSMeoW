package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
)

// DataWave 交易所监控：挂单在目录里就是“DataWave 交易所”这家商家的套餐，
// 因此不另开页面——规则选择器、补货历史、推送、简报全部复用补货那一套：
//   - 新挂单 = 新上架（type=new），由规则里的“新上架也推送”决定是否推送
//   - 挂单改价 = 价格变动（type=price），由“价格变动也推送”决定
//   - 挂单卖出或撤单 = 从目录移除，不产生事件
//
// 交易所不在 StockPing 里，是唯一需要自己去轮询的来源。

const (
	// exchangeMerchant 为交易所在目录里的商家 ID，与 StockPing 的商家不会撞车。
	exchangeMerchant = "dw-exchange"
	exchangeName     = "DataWave 交易所"
	// exchangeURL 为挂单页面，作为推送与历史里的链接。
	exchangeURL = "https://datawave.sh/console/exchange"
)

// runExchange 按设置的间隔轮询交易所；关闭时把这家的挂单从目录里摘掉。
func (a *App) runExchange(ctx context.Context) {
	for {
		cfg := a.Config().Stock.Exchange
		if !cfg.Enabled {
			a.catalog.dropMerchant(exchangeMerchant)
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
		if !a.sleep(ctx, "exchange", time.Duration(cfg.IntervalSec)*time.Second) {
			return
		}
	}
}

// RefreshExchange 拉取一次在售挂单：新增的挂单按补货规则记录与推送，并整体更新这家商家的目录。
func (a *App) RefreshExchange(ctx context.Context) error {
	cfg := a.Config()
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	listings, err := a.DataWave.Listings(ctx, cfg.Stock.Exchange.Token)
	if err != nil {
		return err
	}
	products := exchangeProducts(listings)
	added := addedProducts(a.CatalogSnapshot(), products)
	a.catalog.replaceMerchant(exchangeMerchantNode(cfg, products), products)
	a.recordNewListings(ctx, cfg, added)
	a.recordPriceChanges(ctx, products)
	a.updateStatus("exchange", func(s *SourceStatus) {
		s.LastTotal, s.LastNew = len(products), len(added)
	})
	return nil
}

// exchangeMerchantNode 生成目录里的商家节点，供规则选择器显示“DataWave 交易所”。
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
// 备注里通常是卖家贴的测评链接，附在名称后面便于判断线路质量。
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

// exchangeSpecText 生成“1C512M10GB 2Gbps@1TB · 已用 121GB · 续费 ¥10/月 · 到期 12-12 · 卖家 xxx”。
func exchangeSpecText(l source.DataWaveListing) string {
	parts := []string{
		fmt.Sprintf("%gC%gM%gGB", l.CPU, l.Memory*1024, l.Disk),
		fmt.Sprintf("%gMbps@%gGB/月", l.Bandwidth, l.Flows),
	}
	if l.UsedFlows > 0 {
		parts = append(parts, fmt.Sprintf("已用 %gGB", l.UsedFlows))
	}
	if p := strings.TrimSpace(l.RenewPrice); p != "" {
		parts = append(parts, "续费 ¥"+p+"/月")
	}
	if d := l.ExpireDay(); d != "" {
		parts = append(parts, "到期 "+d)
	}
	if u := strings.TrimSpace(l.UserName); u != "" {
		parts = append(parts, "卖家 "+u)
	}
	return strings.Join(parts, " · ")
}
