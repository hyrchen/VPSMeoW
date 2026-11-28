package store

import "time"

// StockGroup 是同一商家、同一事件类型在短时间内连续发生的一组库存事件。
// 商家批量放货时往往一次放出十几个套餐，折叠后列表才看得出“谁在补货”。
type StockGroup struct {
	Merchant     string
	MerchantName string
	Type         string
	Events       []*StockEvent // 按 seq 倒序
}

func (g *StockGroup) Latest() *StockEvent   { return g.Events[0] }
func (g *StockGroup) Earliest() *StockEvent { return g.Events[len(g.Events)-1] }

// Single 表示只有一条事件，页面按普通行展示。
func (g *StockGroup) Single() bool { return len(g.Events) == 1 }

// Products 返回组内不同产品数（同一产品在组内反复补货只算一次）。
func (g *StockGroup) Products() int { return len(g.Unique()) }

// Unique 每个产品只保留组内最新一条，用于展开后的明细。
func (g *StockGroup) Unique() []*StockEvent {
	seen := map[string]bool{}
	var out []*StockEvent
	for _, e := range g.Events {
		if !seen[e.ProductID] {
			seen[e.ProductID] = true
			out = append(out, e)
		}
	}
	return out
}

// ID 用组内最早事件的 seq：新事件只会加在组的顶部，ID 因此保持稳定，
// 实时刷新后可据此恢复展开状态。
func (g *StockGroup) ID() int64 { return g.Earliest().Seq }

func (g *StockGroup) Count(pushStatus string) int {
	n := 0
	for _, e := range g.Events {
		if e.PushStatus == pushStatus {
			n++
		}
	}
	return n
}

func (g *StockGroup) MatchedCount() int {
	n := 0
	for _, e := range g.Events {
		if e.Matched {
			n++
		}
	}
	return n
}

// GroupStock 把按 seq 倒序排列的事件折叠成组：
// 相邻事件商家与类型相同、且时间间隔不超过 window 时归为一组。
// 只合并相邻事件，保证组的顺序与时间线一致。
func GroupStock(events []*StockEvent, window time.Duration) []*StockGroup {
	var groups []*StockGroup
	for _, e := range events {
		if n := len(groups); n > 0 {
			g := groups[n-1]
			last := g.Events[len(g.Events)-1]
			if g.Merchant == e.Merchant && g.Type == e.Type && last.TS.Sub(e.TS) <= window {
				g.Events = append(g.Events, e)
				continue
			}
		}
		groups = append(groups, &StockGroup{Merchant: e.Merchant, MerchantName: e.MerchantName, Type: e.Type, Events: []*StockEvent{e}})
	}
	return groups
}
