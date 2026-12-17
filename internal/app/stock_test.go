package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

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

func sev(seq int64, merchant, typ, id, reason string) *store.StockEvent {
	return &store.StockEvent{Seq: seq, Merchant: merchant, MerchantName: strings.ToUpper(merchant), Type: typ, ProductID: id,
		Name: "套餐" + id, SpecText: "1C1G", URL: "https://buy/" + id, TS: time.Now(), MatchReason: reason, Picked: reason == "我的套餐"}
}

func TestOverlappingSubscriptionsPushOnce(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.Subscription = config.StockSubscription{
		Merchants: []string{"dmit"}, Products: []string{"dmit:1"},
		Series:   []config.StockSeries{{Merchant: "dmit", Line: "premium"}},
		Keywords: []string{"dmit"}, PushRestock: true,
	}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	e := ev(1, "restock", "dmit:1", time.Now())
	e.Product.Line = "premium"
	if err := a.processStockEvents(ctx, []source.StockEvent{e}); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 1 {
		t.Fatalf("四种订阅重叠时一条事件应只推送一次：%v", got)
	}
	cfg = a.Config().Clone()
	cfg.Subscription.Merchants, cfg.Subscription.Series, cfg.Subscription.Keywords = nil, nil, nil
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := a.processStockEvents(ctx, []source.StockEvent{ev(2, "restock", "dmit:1", time.Now()), ev(3, "restock", "dmit:2", time.Now())}); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 2 || !strings.Contains(got[1], "dmit:1") {
		t.Fatalf("取消整家后应保留单款订阅且不推送其他套餐：%v", got)
	}
}

func TestPollStock(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.Stock.CooldownMin, cfg.Stock.StaleMin = 10, 10 // 默认关闭，这里开启以覆盖冷却与时效逻辑
	cfg.Subscription = config.StockSubscription{Merchants: []string{"dmit"}, Products: []string{"vmiss:7"}, PushRestock: true}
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
	cfg.Subscription.Merchants = []string{"bwh"}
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

func TestPlanStockPushes(t *testing.T) {
	recs := []*store.StockEvent{
		sev(1, "panstar", "restock", "p1", "整家"),
		sev(2, "panstar", "restock", "p2", "整家"),
		sev(3, "dmit", "restock", "d1", "整家"),
		sev(4, "panstar", "restock", "p3", "整家"),
		sev(5, "panstar", "restock", "p9", "我的套餐"), // 单独选中的不参与合并
		sev(6, "dmit", "soldout", "d2", "整家"),
	}
	plan := planStockPushes(recs)
	if len(plan) != 4 {
		t.Fatalf("推送条数 = %d，期望 4（关注 1 + panstar 合并 1 + dmit 补货 1 + dmit 售罄 1）", len(plan))
	}
	if len(plan[0].events) != 1 || plan[0].events[0].ProductID != "p9" {
		t.Errorf("关注的套餐应单独推送")
	}
	if len(plan[1].events) != 3 {
		t.Errorf("panstar 3 个套餐应合并，得到 %d", len(plan[1].events))
	}
}

func TestFormatStock(t *testing.T) {
	qty := int64(3)
	r := sev(1, "dmit", "restock", "253", "我的套餐")
	r.StockQty = &qty
	m := FormatStock(r, false)
	if m.Title != "🟢 套餐253｜DMIT 补货" || m.Category != notify.CatStock || m.ImgURL != notify.IconRestock {
		t.Errorf("标题/分类/图标错误: %+v", m)
	}
	if m.Body != "1C1G\n剩余 3 · ★ 我的套餐" || m.URL != "https://buy/253" {
		t.Errorf("正文错误: %q", m.Body)
	}
	r.Price = "¥120/月"
	if m := FormatStock(r, false); !strings.HasPrefix(m.Body, "1C1G · ¥120/月\n") {
		t.Errorf("应在配置后附价格: %q", m.Body)
	}
	if strings.Contains(m.Body, "🕒") {
		t.Error("不应包含时间")
	}

	sec := int64(99)
	s := sev(2, "datawave", "soldout", "32", "整家")
	s.InStockSec = &sec
	m = FormatStock(s, false)
	if m.Title != "🔴 套餐32｜DATAWAVE 售罄" || m.ImgURL != notify.IconSoldout || !strings.Contains(m.Body, "本次有货 1 分 39 秒") {
		t.Errorf("售罄格式错误: %+v", m)
	}

	var many []*store.StockEvent
	for i := range 7 {
		many = append(many, sev(int64(i), "panstar", "restock", string(rune('a'+i)), "整家"))
	}
	g := FormatStockGroup(many, false)
	if g.Title != "🟢 套餐a 等 7 款｜PANSTAR 补货" || !strings.HasSuffix(g.Body, "……另有 2 个") || strings.Count(g.Body, "\n") != 5 {
		t.Errorf("合并格式错误: %q\n%s", g.Title, g.Body)
	}
}
