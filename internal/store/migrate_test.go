package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// 旧版数据库没有 received / price 列：打开时应补齐，并用事件时间回填 received。
func TestMigrateOldSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	old := `CREATE TABLE stock_events (
  seq INTEGER PRIMARY KEY, type TEXT NOT NULL, ts INTEGER NOT NULL, product_id TEXT NOT NULL, merchant TEXT NOT NULL,
  merchant_name TEXT NOT NULL, line TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, spec_text TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL DEFAULT '', stock_qty INTEGER, in_stock_sec INTEGER, matched INTEGER NOT NULL DEFAULT 0,
  match_reason TEXT NOT NULL DEFAULT '', push_status TEXT NOT NULL DEFAULT 'none', push_error TEXT NOT NULL DEFAULT '');
INSERT INTO stock_events(seq, type, ts, product_id, merchant, merchant_name, name) VALUES(1, 'restock', 1700000000, 'd:1', 'd', 'D', 'P');` +
		digestSchema + `INSERT INTO digests(created_at, period_start, period_end, item_count, stock_count, content, trigger, push_status) VALUES(1,1,1,0,0,'x','manual','failed');`
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for range 2 { // 重复打开也不应出错
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	evs, err := s.StockBetween(ctx, time.Unix(1699999999, 0), time.Unix(1700000000, 0))
	if err != nil || len(evs) != 1 || evs[0].Price != "" || !evs[0].Received.Equal(time.Unix(1700000000, 0)) {
		t.Fatalf("旧事件应以 ts 回填 received: %v %+v", err, evs)
	}
	ds, _, _ := s.ListDigests(ctx, 1, 10)
	if len(ds) != 1 || ds[0].PushStatus != PushDropped {
		t.Fatalf("旧的 failed 状态应迁移为 dropped: %+v", ds)
	}
}
