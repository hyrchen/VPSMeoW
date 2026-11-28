package store

import (
	"testing"
	"time"
)

func TestGroupStock(t *testing.T) {
	base := time.Date(2026, 11, 28, 20, 30, 0, 0, time.UTC)
	mk := func(seq int64, merchant, typ, product string, offset time.Duration) *StockEvent {
		return &StockEvent{Seq: seq, Merchant: merchant, MerchantName: merchant, Type: typ, ProductID: product, TS: base.Add(offset)}
	}
	// 输入按 seq 倒序。
	events := []*StockEvent{
		mk(10, "panstar", "restock", "p1", 21*time.Minute),
		mk(9, "yunyoo", "restock", "y1", 20*time.Minute), // 其他商家插在中间，不应拆开 panstar
		mk(8, "panstar", "soldout", "p2", 19*time.Minute),
		mk(7, "panstar", "restock", "p2", 18*time.Minute),
		mk(6, "panstar", "soldout", "p1", 17*time.Minute), // 补货与售罄往复，同组
		mk(5, "dmit", "restock", "d1", 16*time.Minute),
		mk(4, "dmit", "restock", "d2", 0), // 间隔 16 分钟 > 窗口，另起一组
	}
	groups := GroupStock(events, 10*time.Minute)
	if len(groups) != 4 {
		t.Fatalf("组数 = %d，期望 4", len(groups))
	}
	g := groups[0]
	if g.Merchant != "panstar" || len(g.Events) != 4 || g.Products() != 2 || g.Latest().Seq != 10 || g.ID() != 6 {
		t.Errorf("panstar 组错误: events=%d products=%d id=%d", len(g.Events), g.Products(), g.ID())
	}
	if g.Type() != "mixed" || g.TypeCount("restock") != 2 || g.TypeCount("soldout") != 2 {
		t.Errorf("混合类型统计错误: %s", g.Type())
	}
	if groups[1].Merchant != "yunyoo" || !groups[1].Single() || groups[1].Type() != "restock" {
		t.Errorf("yunyoo 应单独成组")
	}
	if groups[2].Merchant != "dmit" || !groups[2].Single() || !groups[3].Single() {
		t.Errorf("超过时间窗口应拆组")
	}
	if len(GroupStock(nil, time.Minute)) != 0 {
		t.Error("空输入应返回空")
	}
}
