package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// 旧数据库的 stock_events 没有 old_price 列：升级后应自动补上，改价记录能正常读写。
func TestMigrateAddsOldPriceColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE stock_events (
		seq           INTEGER PRIMARY KEY,
		type          TEXT NOT NULL,
		ts            INTEGER NOT NULL,
		product_id    TEXT NOT NULL,
		merchant      TEXT NOT NULL,
		merchant_name TEXT NOT NULL,
		line          TEXT NOT NULL DEFAULT '',
		name          TEXT NOT NULL,
		spec_text     TEXT NOT NULL DEFAULT '',
		url           TEXT NOT NULL DEFAULT '',
		price         TEXT NOT NULL DEFAULT '',
		stock_qty     INTEGER,
		in_stock_sec  INTEGER,
		in_stock      INTEGER NOT NULL DEFAULT 0,
		matched       INTEGER NOT NULL DEFAULT 0,
		match_reason  TEXT NOT NULL DEFAULT '',
		picked        INTEGER NOT NULL DEFAULT 0,
		push_status   TEXT NOT NULL DEFAULT 'none',
		push_error    TEXT NOT NULL DEFAULT '',
		received      INTEGER NOT NULL DEFAULT 0,
		deleted       INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO stock_events(seq, type, ts, product_id, merchant, merchant_name, name) VALUES(1, 'restock', 1, 'dmit:1', 'dmit', 'DMIT', 'LAX')`); err != nil {
		t.Fatal(err)
	}
	// 旧版把“规则覆盖但没开推送开关”的售罄记成 matched=0，升级后应改回“规则涉及”；真正的规则外不动。
	if _, err := db.Exec(`INSERT INTO stock_events(seq, type, ts, product_id, merchant, merchant_name, name, matched, match_reason) VALUES
		(2, 'soldout', 2, 'dmit:2', 'dmit', 'DMIT', 'HKG', 0, 'DMIT 整家（售罄不推送）'),
		(3, 'restock', 3, 'bwh:1', 'bwh', 'BWH', 'X', 0, '不在任何规则内')`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("升级旧数据库失败: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	// 旧记录仍然可读，新增列取默认值。
	old, _, err := st.ListStockEvents(ctx, StockQuery{View: "all", Type: "restock", Merchant: "dmit"})
	if err != nil || len(old) != 1 || old[0].OldPrice != "" {
		t.Fatalf("旧记录读取失败: %+v %v", old, err)
	}
	out, _, _ := st.ListStockEvents(ctx, StockQuery{View: "outside"})
	for _, e := range out {
		if e.Seq == 2 {
			t.Fatalf("售罄不推送的记录不应再落在规则外: %+v", e)
		}
	}
	if !slices.ContainsFunc(out, func(e *StockEvent) bool { return e.Seq == 3 }) {
		t.Fatal("真正不在规则内的记录应留在规则外")
	}
	if un, _, _ := st.ListStockEvents(ctx, StockQuery{View: "unpushed"}); len(un) != 1 || un[0].Seq != 2 {
		t.Fatalf("售罄不推送应归入未推送: %+v", un)
	}
	// 改价事件能写入 old_price。
	rec := &StockEvent{Type: "price", TS: time.Now(), ProductID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX", Price: "¥90/月", OldPrice: "¥100/月", Matched: true}
	if err := st.InsertLocalStockEvent(ctx, rec); err != nil {
		t.Fatal(err)
	}
	list, _, err := st.ListStockEvents(ctx, StockQuery{View: "all", Type: "price"})
	if err != nil || len(list) != 1 || list[0].OldPrice != "¥100/月" || list[0].Price != "¥90/月" {
		t.Fatalf("改价记录 = %+v %v", list, err)
	}
}
