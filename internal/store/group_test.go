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
		mk(9, "panstar", "restock", "p1", 20*time.Minute),
		mk(8, "panstar", "restock", "p2", 19*time.Minute),
		mk(7, "panstar", "restock", "p1", 18*time.Minute), // 同一产品再次补货，仍在组内
		mk(6, "panstar", "soldout", "p1", 17*time.Minute), // 类型不同，另起一组
		mk(5, "dmit", "restock", "d1", 16*time.Minute),    // 商家不同
		mk(4, "dmit", "restock", "d2", 0),                 // 间隔 16 分钟 > 窗口
	}
	groups := GroupStock(events, 10*time.Minute)
	if len(groups) != 4 {
		t.Fatalf("组数 = %d，期望 4", len(groups))
	}
	g := groups[0]
	if len(g.Events) != 3 || g.Products() != 2 || g.Latest().Seq != 9 || g.Earliest().Seq != 7 || g.Single() {
		t.Errorf("第一组错误: events=%d products=%d", len(g.Events), g.Products())
	}
	if !groups[1].Single() || groups[1].Type != "soldout" {
		t.Errorf("售罄应单独成组")
	}
	if groups[2].Merchant != "dmit" || !groups[2].Single() || !groups[3].Single() {
		t.Errorf("超过时间窗口应拆组")
	}
	if len(GroupStock(nil, time.Minute)) != 0 {
		t.Error("空输入应返回空")
	}
}
