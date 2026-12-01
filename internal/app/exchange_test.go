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

// exchangeServer 模拟 DataWave 交易所的在售列表接口。
func exchangeServer(t *testing.T, listings *[]source.DataWaveListing) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"msg":"认证失败","code":401}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"total": len(*listings), "rows": *listings})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func exchangeListing(id int64, name string, price float64) source.DataWaveListing {
	return source.DataWaveListing{
		ID: id, Price: price, Status: "0", InstanceName: name, ClusterName: "台湾 G1",
		CPU: 1, Memory: 1, Disk: 10, Bandwidth: 500, Flows: 1000, UsedFlows: 12,
		RenewPrice: "12.00", ExpireTime: "2027-01-01 00:00:00", UserName: "datanon",
	}
}

// 交易所挂单接进补货监控：目录里多出“DataWave 交易所”这家商家，新挂单按“新上架”推送，
// 挂单改价按“价格变动”推送，卖出的挂单从目录移除且不产生事件。
func TestExchangeListingsShareStockPipeline(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	listings := []source.DataWaveListing{exchangeListing(1538, "TW STD 1T", 12)}
	srv := exchangeServer(t, &listings)
	a.DataWave.Base = srv.URL

	cfg := a.Config().Clone()
	cfg.Stock.Exchange = config.Exchange{Enabled: true, Token: "tok", IntervalSec: 180}
	cfg.StockRules = []config.StockRule{{
		ID: "r1", Name: "DataWave 交易所", Enabled: true, Merchants: []string{exchangeMerchant},
		PushNew: true, PushPrice: true,
	}}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	// 第一轮只建立目录与价格基线，不推送。
	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 0 {
		t.Fatalf("首轮不应推送: %v", got)
	}
	var merchant *source.Merchant
	for _, n := range a.CatalogTree() {
		if n.ID == exchangeMerchant {
			mm := n.Merchant
			merchant = &mm
		}
	}
	if merchant == nil || merchant.Name != "DataWave 交易所" || len(a.Products(exchangeMerchant)) != 1 {
		t.Fatalf("目录里应有交易所商家与挂单: %+v", a.CatalogTree())
	}

	// 新挂单 + 已有挂单改价：分别按新上架、价格变动推送。
	listings = append(listings, exchangeListing(1539, "TW STD 1T", 30))
	listings[0].Price = 10
	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	got := m.sent()
	if len(got) != 2 {
		t.Fatalf("推送 = %v", got)
	}
	var sawNew, sawPrice bool
	for _, title := range got {
		sawNew = sawNew || strings.HasPrefix(title, "🆕 DataWave 交易所 新上架")
		sawPrice = sawPrice || strings.HasPrefix(title, "🔽 DataWave 交易所 价格变动")
	}
	if !sawNew || !sawPrice {
		t.Errorf("应同时推送新挂单与改价: %v", got)
	}

	// 卖出的挂单从目录移除，不产生事件。
	listings = slices.Delete(listings, 0, 1)
	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	if len(m.sent()) != 2 {
		t.Errorf("下架不应推送: %v", m.sent())
	}
	prods := a.Products(exchangeMerchant)
	if len(prods) != 1 || prods[0].ID != "dw-exchange:1539" {
		t.Fatalf("卖出的挂单应移出目录: %+v", prods)
	}

	// 事件进的是同一套补货历史与推送状态。
	events, _, err := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range events {
		if e.Merchant == exchangeMerchant {
			types = append(types, e.Type)
			if e.PushStatus != store.PushSent {
				t.Errorf("推送成功的记录状态 = %s", e.PushStatus)
			}
		}
	}
	slices.Sort(types)
	if !slices.Equal(types, []string{"new", "price"}) {
		t.Errorf("交易所事件 = %v", types)
	}
}

// 令牌无效时给出可操作的错误，方便在总览接口状态里看到。
func TestExchangeInvalidToken(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	listings := []source.DataWaveListing{}
	srv := exchangeServer(t, &listings)
	a.DataWave.Base = srv.URL
	cfg := a.Config().Clone()
	cfg.Stock.Exchange = config.Exchange{Enabled: true, Token: "wrong", IntervalSec: 180}
	cfg.StockRules = []config.StockRule{{ID: "r1", Name: "交易所", Enabled: true, Merchants: []string{exchangeMerchant}, PushNew: true}}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	err := a.RefreshExchange(ctx)
	if err == nil || !strings.Contains(err.Error(), "令牌") {
		t.Fatalf("令牌无效应返回可读错误: %v", err)
	}
}

// 全量目录刷新不能冲掉交易所挂单（否则下一轮会把它们当新上架重复记录），关闭监控后要清掉。
func TestRefreshCatalogKeepsExchangeProducts(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	listings := []source.DataWaveListing{exchangeListing(1540, "TW STD 1T", 35)}
	srv := exchangeServer(t, &listings)
	a.DataWave.Base = srv.URL
	merchants := []source.Merchant{{ID: "dmit", Name: "DMIT"}}
	products := []source.Product{{ID: "dmit:1", Merchant: "dmit", Name: "LAX"}}
	catalog := catalogServer(t, &merchants, &products)
	a.StockPing.Base = catalog.URL

	cfg := a.Config().Clone()
	cfg.Stock.Exchange = config.Exchange{Enabled: true, Token: "tok", IntervalSec: 180}
	cfg.StockRules = []config.StockRule{{ID: "r1", Name: "交易所", Enabled: true, Merchants: []string{exchangeMerchant}, PushNew: true}}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if len(a.Products(exchangeMerchant)) != 1 || a.MerchantName(exchangeMerchant) != "DataWave 交易所" {
		t.Fatalf("全量刷新后交易所挂单应保留: %+v", a.Products(exchangeMerchant))
	}

	// 关闭交易所监控后再全量刷新：挂单与商家节点一起消失。
	cfg = a.Config().Clone()
	cfg.Stock.Exchange.Enabled = false
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	a.catalog.dropMerchant(exchangeMerchant)
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if len(a.Products(exchangeMerchant)) != 0 {
		t.Fatalf("关闭后不应再有交易所挂单: %+v", a.Products(exchangeMerchant))
	}
	if a.MerchantName(exchangeMerchant) != exchangeMerchant {
		t.Errorf("关闭后不应再有交易所商家节点")
	}
}
