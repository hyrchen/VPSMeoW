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
		list, _, err := st.ListItems(ctx, ItemQuery{View: view})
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
	if all, _, _ := st.ListItems(ctx, ItemQuery{View: "all"}); len(all) != len(seen) || len(seen) != len(items) {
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
		list, _, err := st.ListStockEvents(ctx, StockQuery{View: view})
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
	if all, _, _ := st.ListStockEvents(ctx, StockQuery{View: "all"}); len(all) != total || total != len(events) {
		t.Errorf("补货分类应恰好覆盖全部：全部 %d，各类合计 %d", len(all), total)
	}
}

// 删除只打标记：列表与计数不再显示，去重（KnownGUIDs）照常；按筛选删除只影响符合条件的；
// 保存天数为 0 时不清理，到期后连同已删除的一起真正清理。
func TestHideAndPrune(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now()
	old := now.AddDate(0, 0, -40)
	var ids []int64
	for i, s := range []struct {
		guid    string
		status  string
		fetched time.Time
	}{{"a", StatusMatched, now}, {"b", StatusFiltered, now}, {"c", StatusFiltered, now}, {"d", StatusMatched, old}} {
		it := &Item{Source: "ns", GUID: s.guid, Title: s.guid, Published: s.fetched, Fetched: s.fetched, Status: s.status, PushStatus: PushNone}
		if _, err := st.InsertItem(ctx, it); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, it.ID)
		_ = i
	}
	if n, _ := st.HideItems(ctx, ids[:1]); n != 1 {
		t.Fatalf("单条删除 = %d", n)
	}
	if n, _ := st.HideItemsMatching(ctx, ItemQuery{View: "unmatched"}); n != 2 {
		t.Fatalf("按筛选删除 = %d", n)
	}
	list, total, _ := st.ListItems(ctx, ItemQuery{View: "all"})
	if total != 1 || len(list) != 1 || list[0].GUID != "d" {
		t.Fatalf("删除后剩余 = %d %+v", total, list)
	}
	known, _ := st.KnownGUIDs(ctx, "ns", []string{"a", "b", "c", "d"})
	if len(known) != 4 {
		t.Errorf("已删除的文章仍应参与去重: %v", known)
	}
	// 永久保存：不清理；保存 30 天：40 天前的 d 被清理，已删除的 a/b/c 未到期仍保留（用于去重）。
	st.Prune(ctx, 0, 0, 0)
	if _, total, _ := st.ListItems(ctx, ItemQuery{View: "all"}); total != 1 {
		t.Error("保存天数为 0 时不应清理")
	}
	st.Prune(ctx, 30, 0, 0)
	if _, total, _ := st.ListItems(ctx, ItemQuery{View: "all"}); total != 0 {
		t.Error("过期文章应被清理")
	}
	if known, _ := st.KnownGUIDs(ctx, "ns", []string{"a", "d"}); !known["a"] || known["d"] {
		t.Errorf("未到期的已删除文章应保留、过期的应清理: %v", known)
	}

	// 简报：分页与直接删除。
	for i := range 5 {
		st.InsertDigest(ctx, &Digest{CreatedAt: now.Add(time.Duration(i) * time.Minute), Content: "d", Trigger: "manual", PushStatus: PushNone})
	}
	page2, total, _ := st.ListDigests(ctx, 2, 2)
	if total != 5 || len(page2) != 2 {
		t.Fatalf("简报分页 = %d %d", total, len(page2))
	}
	if n, _ := st.DeleteDigests(ctx, []int64{page2[0].ID}, false); n != 1 {
		t.Error("删除单份简报失败")
	}
	if n, _ := st.DeleteDigests(ctx, nil, true); n != 4 {
		t.Errorf("删除全部简报 = %d", n)
	}
}
