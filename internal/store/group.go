package store

import "time"

// StockGroup 是同一商家在短时间内连续发生的一组库存事件（补货与售罄可混合）。
// 商家批量放货时往往一次放出十几个套餐，且会在补货/售罄之间来回切换，
// 折叠后列表才看得出“谁在补货”。
type StockGroup struct {
	Merchant     string
	MerchantName string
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

func (g *StockGroup) TypeCount(typ string) int {
	n := 0
	for _, e := range g.Events {
		if e.Type == typ {
			n++
		}
	}
	return n
}

// Type 为组内统一的事件类型；补货与售罄混合时返回 "mixed"。
func (g *StockGroup) Type() string {
	t := g.Events[0].Type
	for _, e := range g.Events[1:] {
		if e.Type != t {
			return "mixed"
		}
	}
	return t
}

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

// GroupStock 把按 seq 倒序排列的事件按商家折叠：事件与该商家当前组的最早事件
// 间隔不超过 window 时并入该组，否则另起一组。不要求相邻，因此其他商家的事件
// 插在中间时不会把同一波放货拆开；组按其最新事件的时间排序。
func GroupStock(events []*StockEvent, window time.Duration) []*StockGroup {
	var groups []*StockGroup
	open := map[string]*StockGroup{}
	for _, e := range events {
		if g, ok := open[e.Merchant]; ok && g.Earliest().TS.Sub(e.TS) <= window {
			g.Events = append(g.Events, e)
			continue
		}
		g := &StockGroup{Merchant: e.Merchant, MerchantName: e.MerchantName, Events: []*StockEvent{e}}
		open[e.Merchant] = g
		groups = append(groups, g)
	}
	return groups
}
