package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// 文章处理状态。
const (
	StatusBaseline = "baseline" // 首次扫描建立基线，不处理
	StatusFiltered = "filtered" // 规则未命中
	StatusMatched  = "matched"  // 规则命中，已完成后续流程
)

// 推送状态（文章与库存事件共用）。
const (
	PushNone    = "none"    // 不推送
	PushPending = "pending" // 待推送 / 待重试
	PushSent    = "sent"
	PushDropped = "dropped" // MeoW 明确拒绝（敏感词）或超期放弃
)

// AI 状态。
const (
	AISkipped     = "skipped" // 来源未启用 AI 或未命中规则
	AIOK          = "ok"
	AIError       = "error"       // 调用失败，已降级
	AIUnavailable = "unavailable" // 未配置或超出每日上限，已降级
)

type Item struct {
	ID         int64
	Source     string
	GUID       string
	Title      string
	Link       string
	Summary    string
	Author     string
	Category   string
	Published  time.Time
	Fetched    time.Time
	RuleReason string
	Status     string
	AIStatus   string
	AIRelevant bool
	AIKind     string
	AIMerchant string
	AISummary  string
	AIScore    float64
	AIReason   string
	AIError    string
	Score      float64
	PushStatus string
	PushError  string
	PushedAt   time.Time
}

const itemCols = `id, source, guid, title, link, summary, author, category, published, fetched, rule_reason, status,
ai_status, ai_relevant, ai_kind, ai_merchant, ai_summary, ai_score, ai_reason, ai_error, score, push_status, push_error, pushed_at`

func scanItem(row interface{ Scan(...any) error }) (*Item, error) {
	var it Item
	var pub, fet, pushed int64
	err := row.Scan(&it.ID, &it.Source, &it.GUID, &it.Title, &it.Link, &it.Summary, &it.Author, &it.Category, &pub, &fet,
		&it.RuleReason, &it.Status, &it.AIStatus, &it.AIRelevant, &it.AIKind, &it.AIMerchant, &it.AISummary, &it.AIScore,
		&it.AIReason, &it.AIError, &it.Score, &it.PushStatus, &it.PushError, &pushed)
	if err != nil {
		return nil, err
	}
	it.Published, it.Fetched = time.Unix(pub, 0), time.Unix(fet, 0)
	if pushed > 0 {
		it.PushedAt = time.Unix(pushed, 0)
	}
	return &it, nil
}

// KnownGUIDs 返回某来源中已存在的 guid 集合，用于增量判断。
func (s *Store) KnownGUIDs(ctx context.Context, source string, guids []string) (map[string]bool, error) {
	known := make(map[string]bool, len(guids))
	if len(guids) == 0 {
		return known, nil
	}
	args := []any{source}
	for _, g := range guids {
		args = append(args, g)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT guid FROM items WHERE source = ? AND guid IN (`+placeholders(len(guids))+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("查询已知文章失败: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var g string
		if err := rows.Scan(&g); err != nil {
			return nil, err
		}
		known[g] = true
	}
	return known, rows.Err()
}

// InsertItem 写入新文章；(source, guid) 已存在时返回 inserted=false。
func (s *Store) InsertItem(ctx context.Context, it *Item) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO items(source, guid, title, link, summary, author, category, published, fetched,
rule_reason, status, ai_status, ai_relevant, ai_kind, ai_merchant, ai_summary, ai_score, ai_reason, ai_error, score, push_status, push_error, pushed_at)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		it.Source, it.GUID, it.Title, it.Link, it.Summary, it.Author, it.Category, it.Published.Unix(), it.Fetched.Unix(),
		it.RuleReason, it.Status, it.AIStatus, it.AIRelevant, it.AIKind, it.AIMerchant, it.AISummary, it.AIScore, it.AIReason,
		it.AIError, it.Score, it.PushStatus, it.PushError, unixOrZero(it.PushedAt))
	if err != nil {
		return false, fmt.Errorf("写入文章失败: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	it.ID, _ = res.LastInsertId()
	return true, nil
}

func (s *Store) UpdateItemPush(ctx context.Context, id int64, status, pushErr string, pushedAt time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE items SET push_status = ?, push_error = ?, pushed_at = ? WHERE id = ?`, status, pushErr, unixOrZero(pushedAt), id)
	if err != nil {
		return fmt.Errorf("更新推送状态失败: %w", err)
	}
	return nil
}

func (s *Store) GetItem(ctx context.Context, id int64) (*Item, error) {
	it, err := scanItem(s.db.QueryRowContext(ctx, `SELECT `+itemCols+` FROM items WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return it, err
}

// PendingItems 返回某来源待推送的文章，按发布时间正序。
func (s *Store) PendingItems(ctx context.Context, source string) ([]*Item, error) {
	return s.queryItems(ctx, `SELECT `+itemCols+` FROM items WHERE source = ? AND push_status = ? ORDER BY published, id`, source, PushPending)
}

type ItemQuery struct {
	Source string // 空为全部
	// View：互不重叠的分类，all 为全部。空（默认）= 已推送；nopush = 命中但规则不单条推送；
	// failed = 命中、要推送但没推出去（待推送 / 已丢弃）；unmatched = 未命中规则或基线。
	View string
	Kind string // AI 分类
	Q    string
	// 分页：Page 从 1 开始，Limit 为每页条数。
	Page  int
	Limit int
}

// where 返回筛选条件（不含分页）。已删除（隐藏）的文章不出现在任何列表里。
func (q ItemQuery) where() (string, []any) {
	where := []string{"deleted = 0"}
	var args []any
	if q.Source != "" {
		where = append(where, "source = ?")
		args = append(args, q.Source)
	}
	switch q.View {
	case "all":
	case "nopush":
		where = append(where, "status = 'matched' AND push_status = 'none'")
	case "failed":
		where = append(where, "status = 'matched' AND push_status IN ('pending', 'dropped')")
	case "unmatched":
		where = append(where, "status <> 'matched'")
	default:
		where = append(where, "push_status = 'sent'")
	}
	if q.Kind != "" {
		where = append(where, "ai_kind = ?")
		args = append(args, q.Kind)
	}
	if q.Q != "" {
		where = append(where, "(title LIKE ? OR summary LIKE ? OR ai_summary LIKE ? OR ai_merchant LIKE ? OR author LIKE ?)")
		like := "%" + q.Q + "%"
		args = append(args, like, like, like, like, like)
	}
	return strings.Join(where, " AND "), args
}

// ListItems 按筛选条件分页返回文章（按 id 倒序），以及符合条件的总数。
func (s *Store) ListItems(ctx context.Context, q ItemQuery) ([]*Item, int, error) {
	where, args := q.where()
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM items WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计文章失败: %w", err)
	}
	limit, offset := pageArgs(q.Page, q.Limit)
	list, err := s.queryItems(ctx, `SELECT `+itemCols+` FROM items WHERE `+where+` ORDER BY id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	return list, total, err
}

// HideItems 把指定文章从历史里删除（只打标记）：记录仍用于去重，避免下一轮抓取把它当成新文章再处理、再推送；
// 到了保存期限随过期清理一起真正删除。返回实际删除的条数。
func (s *Store) HideItems(ctx context.Context, ids []int64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	res, err := s.db.ExecContext(ctx, `UPDATE items SET deleted = 1 WHERE deleted = 0 AND id IN (`+placeholders(len(ids))+`)`, args...)
	if err != nil {
		return 0, fmt.Errorf("删除文章失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// HideItemsMatching 删除（隐藏）符合筛选条件的全部文章，不限当前页。
func (s *Store) HideItemsMatching(ctx context.Context, q ItemQuery) (int, error) {
	where, args := q.where()
	res, err := s.db.ExecContext(ctx, `UPDATE items SET deleted = 1 WHERE `+where, args...)
	if err != nil {
		return 0, fmt.Errorf("删除文章失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// pageArgs 把页码、每页条数换成 LIMIT / OFFSET；页码小于 1 按第 1 页。
func pageArgs(page, limit int) (int, int) {
	if limit <= 0 {
		limit = 20
	}
	if page < 1 {
		page = 1
	}
	return limit, (page - 1) * limit
}
func (s *Store) queryItems(ctx context.Context, q string, args ...any) ([]*Item, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询文章失败: %w", err)
	}
	defer rows.Close()
	var out []*Item
	for rows.Next() {
		it, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

type Counts struct {
	ItemsToday   int
	MatchedToday int
	PushedToday  int
	StockToday   int
	StockPushed  int
}

func (s *Store) TodayCounts(ctx context.Context, dayStart time.Time) (Counts, error) {
	var c Counts
	t := dayStart.Unix()
	err := s.db.QueryRowContext(ctx, `SELECT
 (SELECT COUNT(1) FROM items WHERE fetched >= ? AND deleted = 0),
 (SELECT COUNT(1) FROM items WHERE fetched >= ? AND status = 'matched' AND deleted = 0),
 (SELECT COUNT(1) FROM items WHERE pushed_at >= ? AND push_status = 'sent' AND deleted = 0),
 (SELECT COUNT(1) FROM stock_events WHERE ts >= ? AND deleted = 0),
 (SELECT COUNT(1) FROM stock_events WHERE ts >= ? AND push_status = 'sent' AND deleted = 0)`, t, t, t, t, t).
		Scan(&c.ItemsToday, &c.MatchedToday, &c.PushedToday, &c.StockToday, &c.StockPushed)
	return c, err
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}
