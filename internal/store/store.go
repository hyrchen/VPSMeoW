// Package store 封装 SQLite 持久化：配置、键值状态、文章、库存事件、会话与运行日志。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

const schema = `
CREATE TABLE IF NOT EXISTS kv (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS items (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  source      TEXT NOT NULL,
  guid        TEXT NOT NULL,
  title       TEXT NOT NULL,
  link        TEXT NOT NULL,
  summary     TEXT NOT NULL DEFAULT '',
  author      TEXT NOT NULL DEFAULT '',
  category    TEXT NOT NULL DEFAULT '',
  published   INTEGER NOT NULL,
  fetched     INTEGER NOT NULL,
  rule_reason TEXT NOT NULL DEFAULT '',
  status      TEXT NOT NULL,
  ai_status   TEXT NOT NULL DEFAULT 'skipped',
  ai_relevant INTEGER NOT NULL DEFAULT 0,
  ai_kind     TEXT NOT NULL DEFAULT '',
  ai_merchant TEXT NOT NULL DEFAULT '',
  ai_summary  TEXT NOT NULL DEFAULT '',
  ai_score    REAL NOT NULL DEFAULT 0,
  ai_reason   TEXT NOT NULL DEFAULT '',
  ai_error    TEXT NOT NULL DEFAULT '',
  score       REAL NOT NULL DEFAULT 0,
  push_status TEXT NOT NULL DEFAULT 'none',
  push_error  TEXT NOT NULL DEFAULT '',
  pushed_at   INTEGER NOT NULL DEFAULT 0,
  UNIQUE(source, guid)
);
CREATE INDEX IF NOT EXISTS idx_items_published ON items(published DESC);
CREATE INDEX IF NOT EXISTS idx_items_push ON items(push_status);
CREATE TABLE IF NOT EXISTS stock_events (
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
  stock_qty     INTEGER,
  in_stock_sec  INTEGER,
  matched       INTEGER NOT NULL DEFAULT 0,
  match_reason  TEXT NOT NULL DEFAULT '',
  push_status   TEXT NOT NULL DEFAULT 'none',
  push_error    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_stock_ts ON stock_events(ts DESC);
CREATE INDEX IF NOT EXISTS idx_stock_push ON stock_events(push_status);
CREATE TABLE IF NOT EXISTS sessions (
  token   TEXT PRIMARY KEY,
  expires INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS logs (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  ts      INTEGER NOT NULL,
  level   TEXT NOT NULL,
  scope   TEXT NOT NULL,
  message TEXT NOT NULL
);
`

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	// 提前检查可写，把 SQLite 晦涩的 "unable to open database file (14)" 换成可操作的提示。
	probe, err := os.CreateTemp(filepath.Dir(path), ".write-test-*")
	if err != nil {
		return nil, fmt.Errorf("数据目录 %s 不可写（当前用户 uid=%d），请检查挂载目录的属主与权限: %w", filepath.Dir(path), os.Getuid(), err)
	}
	probe.Close()
	os.Remove(probe.Name())
	// WAL + busy_timeout：允许页面读与后台写并发，避免 SQLITE_BUSY。
	dsn := "file:" + filepath.ToSlash(path) + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	db.SetMaxOpenConns(1) // SQLite 单写；单连接最简单且无锁竞争
	if _, err := db.Exec(schema + digestSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("初始化表结构失败: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// ---- 键值 ----

func (s *Store) Get(ctx context.Context, key string) (string, bool, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("读取 %s 失败: %w", key, err)
	}
	return v, true, nil
}

func (s *Store) Set(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	if err != nil {
		return fmt.Errorf("写入 %s 失败: %w", key, err)
	}
	return nil
}

// ---- 会话 ----

func (s *Store) Delete(ctx context.Context, key string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, key); err != nil {
		return fmt.Errorf("删除 %s 失败: %w", key, err)
	}
	return nil
}

func (s *Store) CreateSession(ctx context.Context, token string, expires time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions(token, expires) VALUES(?, ?)`, token, expires.Unix())
	return err
}

func (s *Store) ValidSession(ctx context.Context, token string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM sessions WHERE token = ? AND expires > ?`, token, time.Now().Unix()).Scan(&n)
	return n > 0, err
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token = ?`, token)
	return err
}

func (s *Store) DeleteAllSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions`)
	return err
}

// ---- 日志 ----

type LogEntry struct {
	TS      time.Time
	Level   string
	Scope   string
	Message string
}

func (s *Store) AddLog(ctx context.Context, level, scope, message string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO logs(ts, level, scope, message) VALUES(?, ?, ?, ?)`, time.Now().Unix(), level, scope, message)
	return err
}

func (s *Store) RecentLogs(ctx context.Context, limit int) ([]LogEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ts, level, scope, message FROM logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogEntry
	for rows.Next() {
		var e LogEntry
		var ts int64
		if err := rows.Scan(&ts, &e.Level, &e.Scope, &e.Message); err != nil {
			return nil, err
		}
		e.TS = time.Unix(ts, 0)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Prune 清理过期数据，防止数据库无限增长。
func (s *Store) Prune(ctx context.Context, itemDays, stockDays, logDays int) error {
	now := time.Now()
	stmts := []struct {
		q    string
		args []any
	}{
		{`DELETE FROM items WHERE published < ? AND push_status NOT IN ('pending')`, []any{now.AddDate(0, 0, -itemDays).Unix()}},
		{`DELETE FROM stock_events WHERE ts < ? AND push_status NOT IN ('pending')`, []any{now.AddDate(0, 0, -stockDays).Unix()}},
		{`DELETE FROM logs WHERE ts < ?`, []any{now.AddDate(0, 0, -logDays).Unix()}},
		{`DELETE FROM digests WHERE created_at < ?`, []any{now.AddDate(0, 0, -itemDays).Unix()}},
		{`DELETE FROM sessions WHERE expires < ?`, []any{now.Unix()}},
	}
	for _, st := range stmts {
		if _, err := s.db.ExecContext(ctx, st.q, st.args...); err != nil {
			return fmt.Errorf("清理数据失败: %w", err)
		}
	}
	return nil
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}
