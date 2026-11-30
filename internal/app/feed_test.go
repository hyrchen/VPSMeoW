package app

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

func testFeed(items *[]source.Item) *source.Feed {
	return &source.Feed{ID: config.NodeSeek, Name: "NodeSeek", Fetch: func(ctx context.Context, c *http.Client) ([]source.Item, error) {
		return *items, nil
	}}
}

// withNodeSeekRule 建一条 NodeSeek 文章规则。默认配置不再预置规则，需要命中的用例自己声明。
func withNodeSeekRule(t *testing.T, a *App, push bool) {
	t.Helper()
	cfg := a.Config().Clone()
	cfg.ItemRules = []config.ItemRule{{
		ID: "t-nodeseek", Name: "NodeSeek 补货与优惠", Enabled: true, Sources: []string{config.NodeSeek}, Push: push,
		Match: config.Rules{Scope: "all", Keywords: []string{"补货"}},
	}}
	if err := a.SaveConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

func TestPollFeedBaselineThenPush(t *testing.T) {
	a, m := newTestApp(t)
	withNodeSeekRule(t, a, true)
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
	withNodeSeekRule(t, a, false) // 命中但不单条推送
	ctx := context.Background()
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
	withNodeSeekRule(t, a, true)
	ctx := context.Background()
	items := []source.Item{}
	f := testFeed(&items)
	a.PollFeed(ctx, f) // 空基线
	m.setFail(true)
	items = []source.Item{{GUID: "9", Title: "补货啦", Link: "l9", Published: time.Now()}}
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	p, _ := a.Store.PendingItems(ctx, f.ID)
	if len(p) != 1 {
		t.Fatalf("推送失败应进入待重试，得到 %d", len(p))
	}
	m.setFail(false)
	if err := a.PollFeed(ctx, f); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 1 {
		t.Fatalf("重试后应推送一次，得到 %v", got)
	}
}

func TestFormatItem(t *testing.T) {
	f := source.NodeSeekFeed
	rec := &store.Item{Title: "出LowEnd", Link: "https://ns/1", Category: "trade", Author: "Junho", Summary: "续费21.5元一年",
		RuleReason: "关键词:出", Published: time.Now()}
	m := FormatItem(f, rec, false)
	if m.Title != "出LowEnd" || m.Category != "NodeSeek" || m.URL != "https://ns/1" {
		t.Errorf("基本字段错误: %+v", m)
	}
	if m.Body != "交易 · @Junho\n续费21.5元一年\n🎯 出（关键词）" {
		t.Errorf("正文错误: %q", m.Body)
	}
	rec.Published = time.Now().Add(-time.Hour)
	if m := FormatItem(f, rec, false); !strings.Contains(m.Body, "⏳ 延迟推送") {
		t.Error("补推时应注明延迟")
	}
}
