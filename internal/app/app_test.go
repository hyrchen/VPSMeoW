package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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

func TestPollFeedBaselineThenDegradedPush(t *testing.T) {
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

	// AI 未启用 + DegradePush=true：命中规则的新帖降级推送，标题带〔未甄别〕。
	items = append(items,
		source.Item{GUID: "2", Title: "DMIT 补货", Link: "l2", Published: now},
		source.Item{GUID: "3", Title: "今天吃什么", Link: "l3", Published: now},
		source.Item{GUID: "4", Title: "很久以前的补货", Link: "l4", Published: now.Add(-48 * time.Hour)},
	)
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	got := m.sent()
	if len(got) != 1 || got[0] != "〔未甄别〕DMIT 补货" {
		t.Fatalf("推送结果 = %v", got)
	}
	list, _ := a.Store.ListItems(ctx, store.ItemQuery{View: "all", Limit: 10})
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

func TestPollFeedWithAI(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		score, kind := 0.9, "restock"
		if strings.Contains(req.Messages[1].Content, "软文") {
			score, kind = 0.1, "ad"
		}
		content, _ := json.Marshal(map[string]any{"relevant": kind != "ad", "kind": kind, "merchant": "DMIT", "summary": "摘要", "score": score, "reason": "r"})
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}}}})
	}))
	defer aiSrv.Close()
	cfg := a.Config().Clone()
	cfg.AI = config.AI{Enabled: true, BaseURL: aiSrv.URL, APIKey: "k", Model: "m", TimeoutSec: 10, DailyLimit: 10}
	a.SaveConfig(ctx, cfg)

	items := []source.Item{}
	f := testFeed(&items)
	a.PollFeed(ctx, f)
	items = []source.Item{
		{GUID: "a", Title: "DMIT 补货", Link: "la", Published: time.Now()},
		{GUID: "b", Title: "补货 软文", Link: "lb", Published: time.Now()},
	}
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	got := m.sent()
	if len(got) != 1 || got[0] != "DMIT 补货" {
		t.Fatalf("应只推送高分文章，得到 %v", got)
	}
	if a.AIUsageToday(ctx) != 2 {
		t.Errorf("AI 调用计数 = %d", a.AIUsageToday(ctx))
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
	cfg.Stock.Subscribed = []string{"dmit"}
	cfg.Stock.Watch = []string{"vmiss:7"}
	a.SaveConfig(ctx, cfg)
	a.catalog.set(&Catalog{Products: []source.Product{{ID: "dmit:3", Merchant: "dmit", Status: "sold_out"}}})

	now := time.Now()
	var resp source.EventsResp
	var requested []string
	srv := stockStub(t, &requested, func(since string) source.EventsResp {
		if since == "latest" {
			return source.EventsResp{Next: 100}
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

	// 订阅范围变化：重建基线，不回放旧事件。
	cfg = a.Config().Clone()
	cfg.Stock.Subscribed = []string{"bwh"}
	a.SaveConfig(ctx, cfg)
	if err := a.PollStock(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := a.Store.Get(ctx, stockScopeKey); c != "bwh,vmiss" {
		t.Fatalf("监听范围 = %s", c)
	}
	if c, _, _ := a.Store.Get(ctx, stockCursorKey); c != "100" {
		t.Fatalf("范围变化后应重建基线，游标 = %s", c)
	}

	// seq 回退：重新建立基线。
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

func TestRecordResultAlertsOnSecondFailure(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	a.recordResult(ctx, "stock", fmt.Errorf("boom"))
	if len(m.sent()) != 0 {
		t.Fatal("首次失败不告警")
	}
	a.recordResult(ctx, "stock", fmt.Errorf("boom"))
	a.recordResult(ctx, "stock", fmt.Errorf("boom"))
	a.recordResult(ctx, "stock", nil)
	got := m.sent()
	if len(got) != 2 || !strings.Contains(got[0], "异常") || !strings.Contains(got[1], "恢复") {
		t.Fatalf("告警序列 = %v", got)
	}
}
