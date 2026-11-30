package app

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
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
