package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

func TestExchangePauseAndResume(t *testing.T) {
	a, _ := newTestApp(t)
	listings := []source.DataWaveListing{}
	a.DataWave.Base = exchangeServer(t, &listings).URL
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	update := func(edit func(*config.Exchange)) {
		t.Helper()
		if _, err := a.UpdateConfig(ctx, func(c *config.Config) error {
			edit(&c.Stock.Exchange)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	update(func(e *config.Exchange) { e.Enabled, e.Token, e.NotifyAuth = true, "expired", false })
	done := make(chan struct{})
	go func() { defer close(done); a.runExchange(ctx) }()
	defer func() { cancel(); <-done }()
	waitStatus := func(failures int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			for _, s := range a.Statuses() {
				if s.ID == "exchange" && !s.LastRun.IsZero() && s.Failures == failures && s.AuthPaused == (failures > 0) {
					return
				}
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("交易所未达到预期状态，期望连续失败 %d 次", failures)
	}
	waitStatus(1)
	update(func(e *config.Exchange) { e.PushPrice = !e.PushPrice; e.IntervalSec = 120 })
	a.Wake("exchange")
	waitStatus(2)
	update(func(e *config.Exchange) { e.Token = "tok" })
	waitStatus(0)
}

// newTestAppAt 在指定数据库文件上启动实例，用于模拟“同一个库重启后再起一个进程”。
func newTestAppAt(t *testing.T, path string) (*App, *meowStub) {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a, err := New(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	a.inlinePush = true
	m := &meowStub{}
	srv := httptest.NewServer(http.HandlerFunc(m.handler))
	t.Cleanup(srv.Close)
	a.Meow.Base = srv.URL
	cfg := a.Config().Clone()
	cfg.Meow.Nickname = "tester"
	if err := a.SaveConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	return a, m
}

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

// 交易所独立监控，共用补货推送与历史；新挂单、改价、售罄各有独立开关。
func TestExchangeListingsShareStockPipeline(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	listings := []source.DataWaveListing{exchangeListing(1538, "TW STD 1T", 12)}
	srv := exchangeServer(t, &listings)
	a.DataWave.Base = srv.URL

	cfg := a.Config().Clone()
	cfg.Stock.Exchange = config.Exchange{Enabled: true, Token: "tok", IntervalSec: 180}
	cfg.Stock.Exchange.PushNew, cfg.Stock.Exchange.PushPrice = true, true
	cfg.Stock.Enabled = false // 普通商家监控关闭也不应影响交易所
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

	// 令牌过期时即使 HTTP 返回 200，也不能清空目录或误报售罄。
	expired := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"code":401,"msg":"认证失败"}`))
	}))
	t.Cleanup(expired.Close)
	a.DataWave.Base = expired.URL
	if err := a.RefreshExchange(ctx); err == nil || !strings.Contains(err.Error(), "令牌") {
		t.Fatalf("应识别登录失效: %v", err)
	}
	if len(a.Products(exchangeMerchant)) != 1 || len(m.sent()) != 0 {
		t.Fatal("登录失效应保留原目录且不推送")
	}
	a.DataWave.Base = srv.URL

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
		sawNew = sawNew || strings.HasPrefix(title, "🆕 TW STD 1T｜DataWave 交易所 新上架")
		sawPrice = sawPrice || strings.HasPrefix(title, "🔽 TW STD 1T｜DataWave 交易所 价格变动")
	}
	if !sawNew || !sawPrice {
		t.Errorf("应同时推送新挂单与改价: %v", got)
	}

	// 挂单被买走或撤单 = 售罄：记一条售罄并移出目录。交易所未开售罄推送时只记录。
	listings = slices.Delete(listings, 0, 1)
	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	if len(m.sent()) != 2 {
		t.Errorf("未开售罄推送时不应推送: %v", m.sent())
	}
	prods := a.Products(exchangeMerchant)
	if len(prods) != 1 || prods[0].ID != "dw-exchange:1539" {
		t.Fatalf("卖出的挂单应移出目录: %+v", prods)
	}
	sold, _, err := a.Store.ListStockEvents(ctx, store.StockQuery{View: "unpushed", Type: "soldout"})
	if err != nil {
		t.Fatal(err)
	}
	if len(sold) != 1 || sold[0].ProductID != "dw-exchange:1538" || !sold[0].Matched || sold[0].PushStatus != store.PushNone {
		t.Fatalf("卖出应记为匹配但未推送的售罄: %+v", sold)
	}

	// 开启“售罄也推送”后，再有挂单卖出就推送 🔴 售罄。
	cfg = a.Config().Clone()
	cfg.Stock.Exchange.PushSoldout = true
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	listings = []source.DataWaveListing{}
	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 3 || got[2] != "🔴 TW STD 1T｜DataWave 交易所 售罄" {
		t.Fatalf("售罄推送 = %v", got)
	}

	// 所有事件进的是同一套补货历史。
	events, _, err := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all"})
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range events {
		if e.Merchant == exchangeMerchant {
			types = append(types, e.Type)
		}
	}
	slices.Sort(types)
	if !slices.Equal(types, []string{"new", "price", "soldout", "soldout"}) {
		t.Errorf("交易所事件 = %v", types)
	}
}

// 首次接入交易所只建立目录与价格基线，不把当前所有在售挂单当成新上架一次推出去；
// 之后新增挂单照常推送，改价能对上基线。
func TestExchangeFirstPollSeedsSilently(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	listings := []source.DataWaveListing{
		exchangeListing(1, "TW STD 1T", 12),
		exchangeListing(2, "HK STD 1T", 40),
		exchangeListing(3, "JP STD 1T", 40),
	}
	srv := exchangeServer(t, &listings)
	a.DataWave.Base = srv.URL

	cfg := a.Config().Clone()
	cfg.Stock.Exchange = config.Exchange{Enabled: true, Token: "tok", IntervalSec: 180}
	cfg.Stock.Exchange.PushNew, cfg.Stock.Exchange.PushPrice = true, true
	cfg.Stock.Enabled = false // 普通商家监控关闭也不应影响交易所
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 0 {
		t.Fatalf("首次接入不应推送现有挂单: %v", got)
	}
	if events, _, _ := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all"}); len(events) != 0 {
		t.Fatalf("首次接入不应记事件: %+v", events)
	}
	if len(a.Products(exchangeMerchant)) != 3 {
		t.Fatalf("挂单应进目录: %+v", a.Products(exchangeMerchant))
	}

	// 基线已建立：只改价也应被识别。
	listings[0].Price = 9
	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 1 || !strings.HasPrefix(got[0], "🔽 TW STD 1T｜DataWave 交易所 价格变动") {
		t.Fatalf("改价推送 = %v", got)
	}

	// 新增一条挂单只推这一条。
	listings = append(listings, exchangeListing(4, "SG STD 1T", 30))
	if err := a.RefreshExchange(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 2 || !strings.HasPrefix(got[1], "🆕 SG STD 1T｜DataWave 交易所 新上架") {
		t.Fatalf("新增挂单推送 = %v", got)
	}
}

// 快刷拿到的新套餐必须落盘：否则重启后目录里没有它，下一轮快刷会重复记录同一条“新上架”。
func TestFastRefreshPersistsNewProducts(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "t.db")
	a, m := newTestAppAt(t, path)
	merchants := []source.Merchant{{ID: "dmit", Name: "DMIT"}}
	products := []source.Product{{ID: "dmit:1", Merchant: "dmit", Name: "LAX"}}
	srv := catalogServer(t, &merchants, &products)
	a.StockPing.Base = srv.URL
	cfg := a.Config().Clone()
	cfg.Subscription = config.StockSubscription{Merchants: []string{"dmit"}, PushRestock: true, PushNew: true}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	products = append(products, source.Product{ID: "dmit:2", Merchant: "dmit", Name: "HKG"})
	if err := a.RefreshWatched(ctx, []string{"dmit"}); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 1 || !strings.HasPrefix(got[0], "🆕 HKG｜DMIT 新上架") {
		t.Fatalf("快刷新上架推送 = %v", got)
	}

	// 模拟重启：同一个数据库新建实例，目录应从缓存里恢复出 dmit:2。
	a2, m2 := newTestAppAt(t, path)
	if _, ok := a2.Product("dmit:2"); !ok {
		t.Fatal("快刷发现的新套餐应已写入目录缓存")
	}
	a2.StockPing.Base = srv.URL
	if err := a2.RefreshWatched(ctx, []string{"dmit"}); err != nil {
		t.Fatal(err)
	}
	if got := m2.sent(); len(got) != 0 {
		t.Fatalf("重启后不应重复推送新上架: %v", got)
	}
	if _, _, err := a2.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "new"}); err != nil {
		t.Fatal(err)
	}
	news, _, _ := a2.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "new"})
	if len(news) != 1 {
		t.Errorf("重启后不应重复记录新上架: %+v", news)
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
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	err := a.RefreshExchange(ctx)
	if err == nil || !strings.Contains(err.Error(), "令牌") {
		t.Fatalf("令牌无效应返回可读错误: %v", err)
	}
}

// 交易所鉴权提醒受独立开关控制；持续失败不能反复通知，恢复后下次故障应能再次告警。
func TestExchangeAuthNotifications(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		a, m := newTestApp(t)
		ctx := context.Background()
		cfg := a.Config().Clone()
		cfg.Meow.NotifyErrors = !enabled
		cfg.Stock.Exchange = config.Exchange{Enabled: true, Token: "wrong", IntervalSec: 180, NotifyAuth: enabled}
		if err := a.SaveConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		for i, err := range []error{source.ErrDataWaveAuth, source.ErrDataWaveAuth, nil, source.ErrDataWaveAuth} {
			a.recordResult(ctx, "exchange", err)
			want := 0
			if enabled {
				want = []int{1, 1, 2, 3}[i]
			}
			if got := m.sent(); len(got) != want {
				t.Fatalf("NotifyAuth=%t 第 %d 次期望累计 %d 条通知，实际 %v", enabled, i+1, want, got)
			}
		}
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
