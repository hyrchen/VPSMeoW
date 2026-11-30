package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Digest 为一次定时综合汇总。
type Digest struct {
	ID          int64
	CreatedAt   time.Time
	PeriodStart time.Time
	PeriodEnd   time.Time
	ItemCount   int // 文章素材数
	StockCount  int // 补货事件素材数
	Content     string
	Trigger     string // schedule | manual
	PushStatus  string
	PushError   string
	// Material 为交给 AI 的素材原文，便于核对简报依据和调整提示词。
	Material string
	// Model、PromptTokens、CompletionTokens、DurationMS 记录本次生成所用模型、用量与耗时；旧记录为零值。
	Model            string
	PromptTokens     int
	CompletionTokens int
	DurationMS       int64
}

const digestSchema = `
CREATE TABLE IF NOT EXISTS digests (
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at   INTEGER NOT NULL,
  period_start INTEGER NOT NULL,
  period_end   INTEGER NOT NULL,
  item_count   INTEGER NOT NULL,
  stock_count  INTEGER NOT NULL,
  content      TEXT NOT NULL,
  trigger      TEXT NOT NULL,
  push_status  TEXT NOT NULL DEFAULT 'none',
  push_error   TEXT NOT NULL DEFAULT '',
  material     TEXT NOT NULL DEFAULT '',
  model        TEXT NOT NULL DEFAULT '',
  prompt_tokens     INTEGER NOT NULL DEFAULT 0,
  completion_tokens INTEGER NOT NULL DEFAULT 0,
  duration_ms  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_digests_created ON digests(created_at DESC);
`

// digestCols 不含素材原文：列表页不需要，按需用 DigestMaterial 读取。
const digestCols = `id, created_at, period_start, period_end, item_count, stock_count, content, trigger, push_status, push_error,
model, prompt_tokens, completion_tokens, duration_ms`

func scanDigest(row interface{ Scan(...any) error }) (*Digest, error) {
	var d Digest
	var c, ps, pe int64
	if err := row.Scan(&d.ID, &c, &ps, &pe, &d.ItemCount, &d.StockCount, &d.Content, &d.Trigger, &d.PushStatus, &d.PushError,
		&d.Model, &d.PromptTokens, &d.CompletionTokens, &d.DurationMS); err != nil {
		return nil, err
	}
	d.CreatedAt, d.PeriodStart, d.PeriodEnd = time.Unix(c, 0), time.Unix(ps, 0), time.Unix(pe, 0)
	return &d, nil
}

func (s *Store) InsertDigest(ctx context.Context, d *Digest) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO digests(created_at, period_start, period_end, item_count, stock_count, content, trigger, push_status, push_error,
material, model, prompt_tokens, completion_tokens, duration_ms)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, d.CreatedAt.Unix(), d.PeriodStart.Unix(), d.PeriodEnd.Unix(), d.ItemCount, d.StockCount, d.Content, d.Trigger, d.PushStatus, d.PushError,
		d.Material, d.Model, d.PromptTokens, d.CompletionTokens, d.DurationMS)
	if err != nil {
		return fmt.Errorf("写入汇总失败: %w", err)
	}
	d.ID, _ = res.LastInsertId()
	return nil
}

func (s *Store) UpdateDigestPush(ctx context.Context, id int64, status, pushErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE digests SET push_status = ?, push_error = ? WHERE id = ?`, status, pushErr, id)
	return err
}

// ListDigests 分页返回简报（按 id 倒序），以及总数。page 从 1 开始。
func (s *Store) ListDigests(ctx context.Context, page, limit int) ([]*Digest, int, error) {
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM digests`).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计简报失败: %w", err)
	}
	l, offset := pageArgs(page, limit)
	rows, err := s.db.QueryContext(ctx, `SELECT `+digestCols+` FROM digests ORDER BY id DESC LIMIT ? OFFSET ?`, l, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("查询汇总失败: %w", err)
	}
	defer rows.Close()
	var out []*Digest
	for rows.Next() {
		d, err := scanDigest(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, d)
	}
	return out, total, rows.Err()
}

// DeleteDigests 删除指定简报。简报不参与去重，直接删除；all 为 true 时删除全部。返回实际删除的条数。
func (s *Store) DeleteDigests(ctx context.Context, ids []int64, all bool) (int, error) {
	var res sql.Result
	var err error
	switch {
	case all:
		res, err = s.db.ExecContext(ctx, `DELETE FROM digests`)
	case len(ids) == 0:
		return 0, nil
	default:
		args := make([]any, len(ids))
		for i, id := range ids {
			args[i] = id
		}
		res, err = s.db.ExecContext(ctx, `DELETE FROM digests WHERE id IN (`+placeholders(len(ids))+`)`, args...)
	}
	if err != nil {
		return 0, fmt.Errorf("删除简报失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// GetDigest 按 ID 读取一份简报（不含素材原文）；不存在时返回 nil, nil。
func (s *Store) GetDigest(ctx context.Context, id int64) (*Digest, error) {
	d, err := scanDigest(s.db.QueryRowContext(ctx, `SELECT `+digestCols+` FROM digests WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// DigestMaterial 读取简报的素材原文；旧版生成的简报没有保存素材，返回空串。
func (s *Store) DigestMaterial(ctx context.Context, id int64) (string, bool, error) {
	var m string
	err := s.db.QueryRowContext(ctx, `SELECT material FROM digests WHERE id = ?`, id).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return m, err == nil, err
}

func (s *Store) LatestDigest(ctx context.Context) (*Digest, error) {
	d, err := scanDigest(s.db.QueryRowContext(ctx, `SELECT `+digestCols+` FROM digests ORDER BY id DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return d, err
}

// ItemsBetween 返回 (from, to] 内抓取到的命中文章（按发布时间正序），用作汇总素材。
// 区间左开右闭：上次汇总的截止时间作为下次的起点，同一秒内的内容不会被重复或遗漏。
func (s *Store) ItemsBetween(ctx context.Context, from, to time.Time) ([]*Item, error) {
	return s.queryItems(ctx, `SELECT `+itemCols+` FROM items WHERE status = ? AND deleted = 0 AND fetched > ? AND fetched <= ? ORDER BY published, id`,
		StatusMatched, from.Unix(), to.Unix())
}

// StockBetween 返回 (from, to] 内写入本地的库存事件（按 seq 正序）。
// 按写入时间而非事件时间取，断线续传补拉到的旧事件也会进入下一次汇总。
func (s *Store) StockBetween(ctx context.Context, from, to time.Time) ([]*StockEvent, error) {
	return s.queryStock(ctx, `SELECT `+stockCols+` FROM stock_events WHERE deleted = 0 AND received > ? AND received <= ? ORDER BY ts, seq`, from.Unix(), to.Unix())
}

// PendingDigests 返回待重试推送的汇总，按 id 正序。
func (s *Store) PendingDigests(ctx context.Context) ([]*Digest, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+digestCols+` FROM digests WHERE push_status = ? ORDER BY id`, PushPending)
	if err != nil {
		return nil, fmt.Errorf("查询待推送汇总失败: %w", err)
	}
	defer rows.Close()
	var out []*Digest
	for rows.Next() {
		d, err := scanDigest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
