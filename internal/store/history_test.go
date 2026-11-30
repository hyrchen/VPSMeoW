package store

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// 历史筛选：除 all 外各分类互不重叠，合起来正好是全部。
func TestHistoryViewsPartition(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now()

	items := map[string][2]string{ // 标题 → 状态、推送状态
		"已推送": {StatusMatched, PushSent}, "只进简报": {StatusMatched, PushNone},
		"重试中": {StatusMatched, PushPending}, "已放弃": {StatusMatched, PushDropped},
		"未命中": {StatusFiltered, PushNone}, "基线": {StatusBaseline, PushNone},
	}
	for title, s := range items {
		if _, err := st.InsertItem(ctx, &Item{Source: "ns", GUID: title, Title: title, Published: now, Fetched: now, Status: s[0], PushStatus: s[1]}); err != nil {
			t.Fatal(err)
		}
	}
	itemViews := map[string][]string{
		"": {"已推送"}, "nopush": {"只进简报"}, "failed": {"已放弃", "重试中"}, "unmatched": {"基线", "未命中"},
	}
	var seen []string
	for view, want := range itemViews {
		list, err := st.ListItems(ctx, ItemQuery{View: view})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, it := range list {
			got = append(got, it.Title)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("文章 view=%q = %v，期望 %v", view, got, want)
		}
		seen = append(seen, got...)
	}
	if all, _ := st.ListItems(ctx, ItemQuery{View: "all"}); len(all) != len(seen) || len(seen) != len(items) {
		t.Errorf("文章分类应恰好覆盖全部：全部 %d，各类合计 %d", len(all), len(seen))
	}

	events := []*StockEvent{
		{Seq: 1, Name: "已推送", Matched: true, PushStatus: PushSent},
		{Seq: 2, Name: "售罄不推", Matched: true, PushStatus: PushNone},
		{Seq: 3, Name: "推送失败", Matched: true, PushStatus: PushDropped},
		{Seq: 4, Name: "规则外", Matched: false, PushStatus: PushNone},
	}
	for _, e := range events {
		e.Type, e.TS, e.ProductID, e.Merchant, e.MerchantName = "restock", now, e.Name, "m", "M"
		if _, err := st.InsertStockEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	stockViews := map[string][]string{"": {"已推送"}, "unpushed": {"售罄不推", "推送失败"}, "outside": {"规则外"}}
	total := 0
	for view, want := range stockViews {
		list, err := st.ListStockEvents(ctx, StockQuery{View: view})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, e := range list {
			got = append(got, e.Name)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("补货 view=%q = %v，期望 %v", view, got, want)
		}
		total += len(got)
	}
	if all, _ := st.ListStockEvents(ctx, StockQuery{View: "all"}); len(all) != total || total != len(events) {
		t.Errorf("补货分类应恰好覆盖全部：全部 %d，各类合计 %d", len(all), total)
	}
}
