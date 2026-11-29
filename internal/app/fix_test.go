package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 并发订阅不同商家时，每一次修改都应保留，不能互相覆盖。
func TestUpdateConfigConcurrent(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			_, err := a.UpdateConfig(ctx, func(c *config.Config) error {
				c.StockRules = append(c.StockRules, config.StockRule{ID: fmt.Sprintf("r%d", i), Name: "r", Enabled: true, Merchants: []string{fmt.Sprintf("m%d", i)}})
				return nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := len(a.Config().StockRules); got != 20 {
		t.Fatalf("应保留全部 20 条规则，得到 %d", got)
	}
	// fn 出错时不保存。
	_, err := a.UpdateConfig(ctx, func(c *config.Config) error {
		c.StockRules = nil
		return fmt.Errorf("表单错误")
	})
	if err == nil || len(a.Config().StockRules) != 20 {
		t.Fatal("fn 返回错误时不应保存")
	}
}

// 超出素材上限时注明省略数量，计数为实际包含的条数，并保留最新的。
func TestBuildMaterialTruncation(t *testing.T) {
	now := time.Now()
	var items []*store.Item
	for i := range 15 {
		items = append(items, &store.Item{Source: config.NodeSeek, Title: fmt.Sprintf("帖子%02d", i), Published: now})
	}
	var events []*store.StockEvent
	for i := range 8 {
		id := fmt.Sprintf("p%d", i)
		events = append(events, &store.StockEvent{Seq: int64(i + 1), Type: "restock", ProductID: id, Name: "套餐" + id, MerchantName: "M", TS: now})
	}
	// p0 最后又补货一次：按最后变化排序后它是最新的，截断时应保留。
	events = append(events, &store.StockEvent{Seq: 100, Type: "restock", ProductID: "p0", Name: "套餐p0", MerchantName: "M", TS: now})

	m := buildMaterial(now.Add(-time.Hour), now, items, events, 10)
	if m.omitStocks != 3 || m.events != 6 { // 上限 10，补货最多 5 个产品：p0 两条 + 4 个各一条
		t.Errorf("补货：省略 %d，包含 %d 条事件", m.omitStocks, m.events)
	}
	if m.items != 5 || m.omitItems != 10 {
		t.Errorf("文章：包含 %d，省略 %d", m.items, m.omitItems)
	}
	for _, want := range []string{"另有 3 个产品", "另有 10 篇较早的文章", "帖子14", "套餐p0"} {
		if !strings.Contains(m.text, want) {
			t.Errorf("素材缺少 %q:\n%s", want, m.text)
		}
	}
	if strings.Contains(m.text, "帖子00") || strings.Contains(m.text, "套餐p1") {
		t.Errorf("应保留最新的内容:\n%s", m.text)
	}
}

// 简报推送失败应进入待重试，之后补推成功。
func TestDigestPushRetry(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	d := &store.Digest{CreatedAt: time.Now(), PeriodStart: time.Now(), PeriodEnd: time.Now(), Content: "x", Trigger: "manual", PushStatus: store.PushNone}
	if err := a.Store.InsertDigest(ctx, d); err != nil {
		t.Fatal(err)
	}
	m.fail = true
	a.pushDigest(ctx, d)
	if d.PushStatus != store.PushPending {
		t.Fatalf("推送失败应待重试，状态 = %s", d.PushStatus)
	}
	if !a.retryPendingDigests(ctx) {
		t.Fatal("仍失败时应报告有待补推")
	}
	m.fail = false
	if a.retryPendingDigests(ctx) {
		t.Fatal("补推成功后不应再有待补推")
	}
	if got := m.sent(); len(got) != 1 {
		t.Fatalf("应补推一次，得到 %v", got)
	}
}
