package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

type meowStub struct {
	mu     sync.Mutex
	titles []string
	fail   bool
}

func (m *meowStub) handler(w http.ResponseWriter, r *http.Request) {
	var p map[string]string
	json.NewDecoder(r.Body).Decode(&p)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	m.titles = append(m.titles, p["title"])
	w.Write([]byte(`{"status":200}`))
}

func (m *meowStub) sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.titles...)
}

func (m *meowStub) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.titles = nil
}

func newTestApp(t *testing.T) (*App, *meowStub) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a, err := New(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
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

func testFeed(items *[]source.Item) *source.Feed {
	return &source.Feed{ID: config.NodeSeek, Name: "NodeSeek", Fetch: func(ctx context.Context, c *http.Client) ([]source.Item, error) {
		return *items, nil
	}}
}

func TestPollFeedBaselineThenPush(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	now := time.Now()
	items := []source.Item{{GUID: "1", Title: "旧帖 补货", Link: "l1", Published: now.Add(-time.Minute)}}
	f := testFeed(&items)

	// 首次扫描只建立基线。
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	if len(m.sent()) != 0 {
		t.Fatal("基线阶段不应推送")
	}

	// 规则命中的新帖直接推送，不经过 AI。
	items = append(items,
		source.Item{GUID: "2", Title: "DMIT 补货", Link: "l2", Published: now},
		source.Item{GUID: "3", Title: "今天吃什么", Link: "l3", Published: now},
		source.Item{GUID: "4", Title: "很久以前的补货", Link: "l4", Published: now.Add(-48 * time.Hour)},
	)
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	got := m.sent()
	if len(got) != 1 || got[0] != "DMIT 补货" {
		t.Fatalf("推送结果 = %v", got)
	}
	list, _, _ := a.Store.ListItems(ctx, store.ItemQuery{View: "all", Limit: 10})
	status := map[string]string{}
	for _, it := range list {
		status[it.GUID] = it.Status
	}
	if status["3"] != store.StatusFiltered || status["4"] != store.StatusBaseline {
		t.Errorf("状态错误: %v", status)
	}

	// 重复轮询不重复推送。
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	if len(m.sent()) != 1 {
		t.Fatal("不应重复推送")
	}
}

func TestPollFeedPushOff(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.ItemRules[0].Push = false // NodeSeek 默认规则改为不单条推送
	a.SaveConfig(ctx, cfg)
	items := []source.Item{}
	f := testFeed(&items)
	a.PollFeed(ctx, f)
	items = []source.Item{{GUID: "x", Title: "DMIT 补货", Link: "lx", Published: time.Now()}}
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	if len(m.sent()) != 0 {
		t.Fatal("不单条推送的规则命中时不应推送")
	}
	list, _, _ := a.Store.ListItems(ctx, store.ItemQuery{View: "nopush", Limit: 10})
	if len(list) != 1 || list[0].Status != store.StatusMatched || !strings.Contains(list[0].RuleReason, "规则:NodeSeek 补货与优惠") {
		t.Fatalf("命中内容仍应入库供汇总使用，并记录命中的规则: %+v", list)
	}
}

func TestPollFeedRetryPending(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	items := []source.Item{}
	f := testFeed(&items)
	a.PollFeed(ctx, f) // 空基线
	m.fail = true
	items = []source.Item{{GUID: "9", Title: "补货啦", Link: "l9", Published: time.Now()}}
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	p, _ := a.Store.PendingItems(ctx, f.ID)
	if len(p) != 1 {
		t.Fatalf("推送失败应进入待重试，得到 %d", len(p))
	}
	m.fail = false
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 1 {
		t.Fatalf("重试后应推送一次，得到 %v", got)
	}
}

func TestGenerateDigest(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	var material, prompt string
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		prompt, material = req.Messages[0].Content, req.Messages[1].Content
		w.Write([]byte(`{"model":"m-1","choices":[{"message":{"content":"## 值得买\n**DMIT** 今日简报正文"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`))
	}))
	defer aiSrv.Close()

	// AI 未配置时报错。
	if _, err := a.GenerateDigest(ctx, a.ManualOptions()); err == nil {
		t.Fatal("AI 未配置时应报错")
	}
	cfg := a.Config().Clone()
	cfg.AI = config.AI{Enabled: true, BaseURL: aiSrv.URL, APIKey: "k", Model: "m", TimeoutSec: 10}
	cfg.Digest.Prompt = "我的提示词"
	a.SaveConfig(ctx, cfg)

	// 没有素材时不调用 AI。
	if d, err := a.GenerateDigest(ctx, a.ScheduleOptions()); err != nil || d != nil {
		t.Fatalf("无素材应跳过: %v %v", d, err)
	}
	// 模拟时间流逝：把上次汇总截止时间往前挪，避免与下面插入的素材落在同一秒。
	a.Store.Set(ctx, digestLastKey, time.Now().Add(-time.Minute).Format(time.RFC3339))

	now := time.Now().Add(-5 * time.Second)
	a.Store.InsertItem(ctx, &store.Item{Source: config.NodeSeek, GUID: "g1", Title: "DMIT 黑五", Link: "https://x/1", Summary: "年付 39",
		Category: "promo", Published: now, Fetched: now, Status: store.StatusMatched, AIStatus: store.AISkipped, PushStatus: store.PushNone})
	a.Store.InsertItem(ctx, &store.Item{Source: config.NodeSeek, GUID: "g2", Title: "闲聊", Link: "https://x/2",
		Published: now, Fetched: now, Status: store.StatusFiltered, AIStatus: store.AISkipped, PushStatus: store.PushNone})
	sec := int64(90)
	a.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 1, Type: "restock", TS: now, Received: now, ProductID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX.Pro", Price: "$39.9/年", PushStatus: store.PushNone})
	a.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 2, Type: "soldout", TS: now, Received: now, ProductID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX.Pro", Price: "$39.9/年", InStockSec: &sec, PushStatus: store.PushNone})
	// 断线续传补拉到的旧事件：发生在上次汇总之前，但写入在之后，也应进入本次汇总。
	a.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 3, Type: "restock", TS: now.Add(-time.Hour), Received: now, ProductID: "dmit:9", Merchant: "dmit", MerchantName: "DMIT", Name: "Late.Pro", PushStatus: store.PushNone})

	// 手动生成：只是预览，不推送，也不推进定时区间。
	before, _, _ := a.Store.Get(ctx, digestLastKey)
	md, err := a.GenerateDigest(ctx, a.ManualOptions())
	if err != nil || md == nil {
		t.Fatalf("手动生成失败: %v", err)
	}
	if after, _, _ := a.Store.Get(ctx, digestLastKey); after != before {
		t.Errorf("手动生成不应推进定时区间: %s → %s", before, after)
	}
	if got := m.sent(); len(got) != 0 || md.PushStatus != store.PushNone {
		t.Errorf("手动生成不应推送: %v", got)
	}
	if _, err := a.PushDigest(ctx, md.ID); err != nil || len(m.sent()) != 1 {
		t.Errorf("手动推送失败: %v", err)
	}
	m.reset()

	d, err := a.GenerateDigest(ctx, a.ScheduleOptions())
	if err != nil || d == nil {
		t.Fatalf("生成失败: %v", err)
	}
	if prompt != "我的提示词" || d.Content != "【值得买】\nDMIT 今日简报正文" || d.ItemCount != 1 || d.StockCount != 3 {
		t.Errorf("汇总结果错误: prompt=%q %+v", prompt, d)
	}
	if d.Model != "m-1" || d.PromptTokens != 100 || d.CompletionTokens != 20 {
		t.Errorf("应记录模型与用量: %+v", d)
	}
	if saved, ok, _ := a.Store.DigestMaterial(ctx, d.ID); !ok || saved != material {
		t.Error("应保存交给 AI 的素材原文")
	}
	if !strings.Contains(material, "DMIT 黑五") || strings.Contains(material, "闲聊") {
		t.Errorf("素材应只含命中内容:\n%s", material)
	}
	if !strings.Contains(material, "LAX.Pro $39.9/年") || !strings.Contains(material, "补货 1 次，已售罄") || !strings.Contains(material, "Late.Pro") {
		t.Errorf("补货事件应按产品归并并带价格、包含迟到事件:\n%s", material)
	}
	if got := m.sent(); len(got) != 1 || !strings.Contains(got[0], "VPS") {
		t.Errorf("定时生成应推送: %v", got)
	}
	// 再次定时生成：上次之后没有新内容。
	if d, _ := a.GenerateDigest(ctx, a.ScheduleOptions()); d != nil {
		t.Error("没有新内容时不应重复生成")
	}
	if p, _ := a.PreviewMaterial(ctx, a.ScheduleOptions()); p == nil || p.Text != "" {
		t.Errorf("定时区间内无新内容时预览应为空: %+v", p)
	}
	// 手动可以选更短的范围与更少的条数：最近 1 小时内只有 5 秒前的素材，补货上限 1。
	o := a.ManualOptions()
	o.Hours, o.MaxStocks = 1, 1
	if p, _ := a.PreviewMaterial(ctx, o); p == nil || p.Products != 1 || p.OmitStocks != 1 || p.Articles != 1 {
		t.Errorf("手动预览应按所选条数截断: %+v", p)
	}
	o.MaxArticles, o.MaxStocks = 0, 0
	if _, err := a.GenerateDigest(ctx, o); err == nil {
		t.Error("两类上限都为 0 时应报错")
	}
}

func TestNextDigestTime(t *testing.T) {
	base := time.Date(2026, 11, 29, 10, 0, 0, 0, CST)
	if got := nextDigestTime([]string{"21:00", "09:00"}, base); !got.Equal(time.Date(2026, 11, 29, 21, 0, 0, 0, CST)) {
		t.Errorf("下一次 = %v", got)
	}
	if got := nextDigestTime([]string{"09:00"}, base); !got.Equal(time.Date(2026, 11, 30, 9, 0, 0, 0, CST)) {
		t.Errorf("应顺延到次日: %v", got)
	}
	if !nextDigestTime(nil, base).IsZero() {
		t.Error("未配置时间应返回零值")
	}
}

// stockStub 模拟 StockPing /v1/events，记录每次请求的 merchant 参数。
func stockStub(t *testing.T, merchants *[]string, handler func(since string) source.EventsResp) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		since := q.Get("since")
		if q.Get("limit") == "1" && since == "" {
			since = "latest"
		} else if merchants != nil {
			*merchants = append(*merchants, q.Get("merchant"))
		}
		json.NewEncoder(w).Encode(handler(since))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func ev(seq int64, typ, id string, ts time.Time) source.StockEvent {
	return source.StockEvent{Seq: seq, Type: typ, ID: id, Merchant: "dmit", TS: ts.Format(time.RFC3339),
		Product: source.Product{ID: id, Merchant: "dmit", MerchantName: "DMIT", Name: id, Status: "sold_out"}}
}

func TestPollStock(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.Stock.CooldownMin, cfg.Stock.StaleMin = 10, 10 // 默认关闭，这里开启以覆盖冷却与时效逻辑
	cfg.StockRules = []config.StockRule{
		{ID: "r1", Name: "DMIT 整家", Enabled: true, Merchants: []string{"dmit"}},
		{ID: "r2", Name: "VMISS 7", Enabled: true, Products: []string{"vmiss:7"}},
	}
	a.SaveConfig(ctx, cfg)
	a.catalog.set(&Catalog{Products: []source.Product{{ID: "dmit:3", Merchant: "dmit", Status: "sold_out"}}})

	now := time.Now()
	var resp source.EventsResp
	var requested []string
	latest := int64(100)
	srv := stockStub(t, &requested, func(since string) source.EventsResp {
		if since == "latest" {
			return source.EventsResp{Next: latest}
		}
		return resp
	})
	a.StockPing.Base = srv.URL

	// 首次：建立基线游标。
	if err := a.PollStock(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := a.Store.Get(ctx, stockCursorKey); c != "100" {
		t.Fatalf("游标 = %s", c)
	}

	resp = source.EventsResp{Next: 105, Events: []source.StockEvent{
		ev(101, "restock", "dmit:1", now),
		ev(102, "soldout", "dmit:1", now),
		ev(103, "restock", "dmit:1", now),                 // 冷却期内
		ev(104, "restock", "dmit:2", now.Add(-time.Hour)), // 过期
		ev(105, "restock", "dmit:3", now),
	}}
	if err := a.PollStock(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if len(requested) != 1 || requested[0] != "dmit,vmiss" {
		t.Fatalf("应只请求订阅与关注涉及的商家，得到 %v", requested)
	}
	got := m.sent()
	if len(got) != 2 || !strings.Contains(got[0], "补货") || !strings.Contains(got[0], "dmit:1") || !strings.Contains(got[1], "dmit:3") {
		t.Fatalf("推送 = %v", got)
	}
	if c, _, _ := a.Store.Get(ctx, stockCursorKey); c != "105" {
		t.Fatalf("游标 = %s", c)
	}
	if p, _ := a.Product("dmit:3"); !p.InStock {
		t.Error("事件应修正目录中的库存状态")
	}

	// 订阅范围变化（dmit → bwh，vmiss 保留）：保留商家在旧游标之后的事件要取完并推送，
	// 新商家不回放历史，游标跳到全局最新。
	cfg = a.Config().Clone()
	cfg.StockRules[0].Merchants = []string{"bwh"}
	a.SaveConfig(ctx, cfg)
	latest = 200
	late := ev(150, "restock", "vmiss:7", now)
	late.Merchant, late.Product.Merchant, late.Product.MerchantName = "vmiss", "vmiss", "VMISS"
	resp = source.EventsResp{Next: 150, Events: []source.StockEvent{late}}
	requested = nil
	if err := a.PollStock(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if len(requested) != 1 || requested[0] != "vmiss" {
		t.Fatalf("切换时应只为保留的商家补取事件，得到 %v", requested)
	}
	if got := m.sent(); len(got) != 3 || !strings.Contains(got[2], "vmiss:7") {
		t.Fatalf("保留商家在切换期间的补货应推送，得到 %v", got)
	}
	if c, _, _ := a.Store.Get(ctx, stockScopeKey); c != "bwh,vmiss" {
		t.Fatalf("监听范围 = %s", c)
	}
	if c, _, _ := a.Store.Get(ctx, stockCursorKey); c != "200" {
		t.Fatalf("范围变化后游标应为全局最新，游标 = %s", c)
	}
	// 切换后正常轮询使用新范围；上面的事件再次返回时按 seq 去重，不重复推送。
	resp = source.EventsResp{Next: 200, Events: []source.StockEvent{late}}
	if err := a.PollStock(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if last := requested[len(requested)-1]; last != "bwh,vmiss" {
		t.Fatalf("应用新范围请求事件，得到 %s", last)
	}
	if got := m.sent(); len(got) != 3 {
		t.Fatalf("重复事件不应再次推送，得到 %v", got)
	}

	// seq 回退：重新建立基线。
	latest = 100
	a.Store.Set(ctx, stockCursorKey, "105")
	resp = source.EventsResp{Next: 3}
	if err := a.PollStock(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := a.Store.Get(ctx, stockCursorKey); c != "100" {
		t.Fatalf("回退后应重建基线，游标 = %s", c)
	}
}

func TestEventQty(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	cases := []struct {
		typ  string
		qty  *int64
		want *int64
	}{
		{"restock", n(3), n(3)},
		{"restock", n(0), nil}, // 快照落后：补货却带 0
		{"restock", nil, nil},
		{"soldout", n(1), nil}, // 快照落后：售罄却带 1
	}
	for _, c := range cases {
		e := source.StockEvent{Type: c.typ, Product: source.Product{StockQty: c.qty}}
		got := eventQty(e)
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s qty=%v → %v，期望 %v", c.typ, c.qty, got, c.want)
		}
	}
}

func TestRecordResultAlertsAfterSustainedFailure(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	// 短时间内连续失败（如长轮询退避重试）不告警。
	for range 5 {
		a.recordResult(ctx, "stock", fmt.Errorf("boom"))
	}
	if len(m.sent()) != 0 {
		t.Fatal("失败未持续 10 分钟不应告警")
	}
	// 持续超过阈值后只告警一次。
	a.updateStatus("stock", func(s *SourceStatus) { s.FailingSince = time.Now().Add(-11 * time.Minute) })
	a.recordResult(ctx, "stock", fmt.Errorf("boom"))
	a.recordResult(ctx, "stock", fmt.Errorf("boom"))
	a.recordResult(ctx, "stock", nil)
	got := m.sent()
	if len(got) != 2 || !strings.Contains(got[0], "异常") || !strings.Contains(got[1], "恢复") {
		t.Fatalf("告警序列 = %v", got)
	}
	// 持续时间够了但次数不足（低频来源单次失败）不告警；未告警过的恢复也不发通知。
	a.recordResult(ctx, "stock", fmt.Errorf("boom"))
	a.updateStatus("stock", func(s *SourceStatus) { s.FailingSince = time.Now().Add(-time.Hour) })
	a.recordResult(ctx, "stock", fmt.Errorf("boom"))
	a.recordResult(ctx, "stock", nil)
	if len(m.sent()) != 2 {
		t.Fatalf("次数不足不应告警: %v", m.sent())
	}
}

// 目录刷新：开启“新上架也推送”的启用规则涉及的商家（整家或其中几款）有新套餐时推送“新上架”；
// 未开启、规则停用或规则不涉及的商家不推送；新商家按推送设置的总开关推送；首次获取目录不算新增。
func TestRefreshCatalogNotifiesNewProducts(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.StockRules = []config.StockRule{
		{ID: "r1", Name: "DMIT 整家", Enabled: true, Merchants: []string{"dmit"}, PushNew: true},
		{ID: "r2", Name: "BWH 1 款", Enabled: true, Products: []string{"bwh:1"}, PushNew: true},
		{ID: "r3", Name: "停用", Enabled: false, Merchants: []string{"vmiss"}, PushNew: true},
		{ID: "r4", Name: "RN 整家", Enabled: true, Merchants: []string{"rn"}}, // 未开启新上架推送
	}
	a.SaveConfig(ctx, cfg)

	merchants := []source.Merchant{{ID: "dmit", Name: "DMIT"}, {ID: "bwh", Name: "BWH"}, {ID: "vmiss", Name: "VMISS"}, {ID: "rn", Name: "RackNerd"}, {ID: "other", Name: "Other"}}
	products := []source.Product{{ID: "dmit:1", Merchant: "dmit", Name: "LAX"}, {ID: "bwh:1", Merchant: "bwh", Name: "THE PLAN"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/merchants") {
			json.NewEncoder(w).Encode(map[string]any{"merchants": merchants})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"products": products})
	}))
	t.Cleanup(srv.Close)
	a.StockPing.Base = srv.URL

	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 0 {
		t.Fatalf("首次获取目录不应推送: %v", got)
	}
	products = append(products,
		source.Product{ID: "dmit:2", Merchant: "dmit", Name: "HKG", InStock: true, SpecText: "1C1G"},
		source.Product{ID: "dmit:3", Merchant: "dmit", Name: "TYO"},
		source.Product{ID: "bwh:2", Merchant: "bwh", Name: "NEW"},   // 只选了几款的商家，开启了开关：推送
		source.Product{ID: "vmiss:9", Merchant: "vmiss", Name: "X"}, // 规则停用：不推送
		source.Product{ID: "rn:5", Merchant: "rn", Name: "R"},       // 规则未开启开关：不推送
		source.Product{ID: "other:1", Merchant: "other", Name: "O"}, // 规则不涉及：不推送
	)
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 2 || !slices.Contains(got, "🆕 DMIT 新上架 2 个套餐") || !slices.Contains(got, "🆕 BWH 新上架｜NEW") {
		t.Fatalf("新上架推送 = %v", got)
	}
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if len(m.sent()) != 2 {
		t.Error("没有新套餐时不应再推送")
	}
	// 新上架记入补货历史：负数序号，已推送，带规则名与上架时的库存状态。
	news, _, err := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if len(news) != 3 || news[0].Seq >= 0 || news[0].PushStatus != store.PushSent {
		t.Fatalf("新上架历史 = %+v", news)
	}
	var hkg *store.StockEvent
	for _, e := range news {
		if e.ProductID == "dmit:2" {
			hkg = e
		}
	}
	if hkg == nil || !hkg.InStock || hkg.SpecText != "1C1G" || hkg.MatchReason != "DMIT 整家" {
		t.Errorf("新上架字段 = %+v", hkg)
	}
	msg := FormatNewProducts([]*store.StockEvent{hkg}, false)
	if msg.Title != "🆕 DMIT 新上架｜HKG" || !strings.Contains(msg.Body, "有货") {
		t.Errorf("单个新上架格式 = %+v", msg)
	}

	// 推送失败时进入待推送，恢复后按补货的重试逻辑补推。
	m.mu.Lock()
	m.fail = true
	m.mu.Unlock()
	products = append(products, source.Product{ID: "dmit:4", Merchant: "dmit", Name: "SJC"})
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _ := a.Store.PendingStockEvents(ctx)
	if len(pending) != 1 || pending[0].ProductID != "dmit:4" {
		t.Fatalf("推送失败的新上架应待重试: %+v", pending)
	}
	m.mu.Lock()
	m.fail = false
	m.mu.Unlock()
	a.retryPendingStock(ctx)
	if got := m.sent(); len(got) != 3 || got[2] != "🆕 DMIT 新上架｜SJC" {
		t.Errorf("重试后推送 = %v", got)
	}

	// 新商家：总开关开启时推送，关闭时只记录。
	merchants = append(merchants, source.Merchant{ID: "neo", Name: "NeoCloud"})
	products = append(products, source.Product{ID: "neo:1", Merchant: "neo", Name: "N1", InStock: true}, source.Product{ID: "neo:2", Merchant: "neo", Name: "N2"})
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 4 || got[3] != "🏪 新商家｜NeoCloud" {
		t.Fatalf("新商家推送 = %v", got)
	}
	nm, _, _ := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "merchant"})
	if len(nm) != 1 || nm[0].SpecText != "2 款套餐，1 款有货" {
		t.Fatalf("新商家历史 = %+v", nm)
	}
	cfg = a.Config().Clone()
	cfg.Stock.NotifyNewMerchants = false
	a.SaveConfig(ctx, cfg)
	merchants = append(merchants, source.Merchant{ID: "quiet", Name: "Quiet"})
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	nm, _, _ = a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "merchant"})
	var quiet *store.StockEvent
	for _, e := range nm {
		if e.Merchant == "quiet" {
			quiet = e
		}
	}
	if len(m.sent()) != 4 || quiet == nil || quiet.PushStatus != store.PushNone {
		t.Errorf("关闭总开关后新商家只记录不推送: sent=%v quiet=%+v", m.sent(), quiet)
	}
}

// 补货历史按事件时间排序翻页：本地新上架（负序号）与 StockPing 事件按时间交错，翻页不重复不遗漏。
func TestStockHistoryOrderAndPaging(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	for i, typ := range []string{"restock", "new", "soldout", "new", "restock"} {
		e := &store.StockEvent{Type: typ, TS: base.Add(time.Duration(i) * time.Minute), ProductID: fmt.Sprint("p", i), Merchant: "m", MerchantName: "M", Name: fmt.Sprint("套餐", i)}
		if typ == "new" {
			if err := a.Store.InsertLocalStockEvent(ctx, e); err != nil {
				t.Fatal(err)
			}
		} else {
			e.Seq = int64(100 + i)
			a.Store.InsertStockEvent(ctx, e)
		}
	}
	var got []string
	for pg := 1; pg <= 3; pg++ {
		page, total, err := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Page: pg, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if total != 5 {
			t.Fatalf("总数 = %d", total)
		}
		for _, e := range page {
			got = append(got, e.Name)
		}
	}
	if strings.Join(got, ",") != "套餐4,套餐3,套餐2,套餐1,套餐0" {
		t.Errorf("翻页顺序 = %v", got)
	}
}

// 简报素材：新上架的套餐写“新上架”，之后补货的照常计次；不写成“补货 0 次”。
func TestStockLinesNewListing(t *testing.T) {
	now := time.Now()
	lines := stockLines([]*store.StockEvent{
		{Seq: -1, Type: "new", TS: now.Add(-3 * time.Minute), ProductID: "a", MerchantName: "M", Name: "A"},
		{Seq: -2, Type: "new", TS: now.Add(-2 * time.Minute), ProductID: "b", MerchantName: "M", Name: "B", InStock: true},
		{Seq: 10, Type: "restock", TS: now.Add(-time.Minute), ProductID: "a", MerchantName: "M", Name: "A"},
	})
	if len(lines) != 2 {
		t.Fatalf("lines = %+v", lines)
	}
	if !strings.Contains(lines[0].text, "M B：新上架，目前有货") {
		t.Errorf("新上架有货 = %q", lines[0].text)
	}
	if !strings.Contains(lines[1].text, "M A：新上架，补货 1 次，目前有货") {
		t.Errorf("新上架后补货 = %q", lines[1].text)
	}
}

// 模型常带的 Markdown 标记应被清理成纯文本，链接保留地址。
func TestCleanDigest(t *testing.T) {
	in := "### 值得买\n\n\n- **DMIT** LAX [链接](https://x.com/a)\n* `CN2`\n---\n结尾"
	want := "【值得买】\n\n· DMIT LAX 链接 https://x.com/a\n· CN2\n\n结尾"
	if got := cleanDigest(in); got != want {
		t.Errorf("cleanDigest =\n%q\nwant\n%q", got, want)
	}
	if got := cleanDigest("价格 $3*4 不变"); got != "价格 $3*4 不变" {
		t.Errorf("不应改动普通星号: %q", got)
	}
}

// 素材：同标题帖子合并、附上命中条件、摘要与标题重复时不再写一遍。
func TestBuildMaterialDedup(t *testing.T) {
	now := time.Now()
	items := []*store.Item{
		{Source: config.NodeSeek, Title: "DMIT 黑五 年付39", Summary: "DMIT 黑五 年付39 详情", RuleReason: "规则:默认 | 关键词:黑五", Published: now},
		{Source: config.NodeSeek, Title: "DMIT黑五，年付 39！", Published: now},
		{Source: config.NodeSeek, Title: "另一个帖子", Summary: "正文摘要", Published: now},
	}
	m := buildMaterial(now.Add(-time.Hour), now, items, nil, 100, 100)
	for _, want := range []string{"命中 黑五（关键词）", "同标题 2 帖", "正文摘要", "2 篇文章（已合并 1 篇同标题帖子）"} {
		if !strings.Contains(m.text, want) {
			t.Errorf("素材缺少 %q:\n%s", want, m.text)
		}
	}
	if strings.Count(m.text, "DMIT") != 1 || m.items != 3 {
		t.Errorf("同标题应只写一次，计数仍为 3:\n%s", m.text)
	}
}
