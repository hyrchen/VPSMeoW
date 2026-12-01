package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type StockEvent struct {
	Seq int64
	// Type：restock | soldout 来自 StockPing 事件；new 为目录刷新时发现的新上架套餐（本地生成，Seq 为负数）。
	Type         string
	TS           time.Time
	ProductID    string
	Merchant     string
	MerchantName string
	Line         string
	Name         string
	SpecText     string
	URL          string
	// Price 为价格文本（如 "¥120/月"），来自 StockPing；上游未提供时为空。
	Price string
	// OldPrice 只对改价事件（type=price）有意义，保存变化前的价格文本。
	OldPrice   string
	StockQty   *int64
	InStockSec *int64
	// InStock：新上架时是否有货（只对 new 有意义；补货 / 售罄的状态由 Type 表示）。
	InStock     bool
	Matched     bool
	MatchReason string
	// Picked：补货规则里单独选中了这款套餐（不是整家选中），推送时不与同商家其他套餐合并。
	Picked     bool
	PushStatus string
	PushError  string
	// Received 为写入本地的时间，由 InsertStockEvent 填写。
	Received time.Time
}

const stockCols = `seq, type, ts, product_id, merchant, merchant_name, line, name, spec_text, url, price, old_price, stock_qty, in_stock_sec, in_stock, matched, match_reason, picked, push_status, push_error, received`

func scanStock(row interface{ Scan(...any) error }) (*StockEvent, error) {
	var e StockEvent
	var ts, recv int64
	var qty, sec sql.NullInt64
	if err := row.Scan(&e.Seq, &e.Type, &ts, &e.ProductID, &e.Merchant, &e.MerchantName, &e.Line, &e.Name, &e.SpecText, &e.URL, &e.Price, &e.OldPrice,
		&qty, &sec, &e.InStock, &e.Matched, &e.MatchReason, &e.Picked, &e.PushStatus, &e.PushError, &recv); err != nil {
		return nil, err
	}
	e.TS, e.Received = time.Unix(ts, 0), time.Unix(recv, 0)
	if qty.Valid {
		e.StockQty = &qty.Int64
	}
	if sec.Valid {
		e.InStockSec = &sec.Int64
	}
	return &e, nil
}

// InsertStockEvent 按 seq 幂等写入，并把 Received 设为当前时间。
func (s *Store) InsertStockEvent(ctx context.Context, e *StockEvent) (bool, error) {
	if e.Received.IsZero() {
		e.Received = time.Now()
	}
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO stock_events(`+stockCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.Seq, e.Type, e.TS.Unix(), e.ProductID, e.Merchant, e.MerchantName, e.Line, e.Name, e.SpecText, e.URL, e.Price, e.OldPrice,
		e.StockQty, e.InStockSec, e.InStock, e.Matched, e.MatchReason, e.Picked, e.PushStatus, e.PushError, e.Received.Unix())
	if err != nil {
		return false, fmt.Errorf("写入库存事件失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// InsertLocalStockEvent 写入本地生成的事件（新上架）：StockPing 的序号为正数，本地事件取负数序号，
// 两者不会冲突。调用方只有目录刷新一个协程，无需额外加锁。
func (s *Store) InsertLocalStockEvent(ctx context.Context, e *StockEvent) error {
	var minSeq int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MIN(seq), 0) FROM stock_events`).Scan(&minSeq); err != nil {
		return fmt.Errorf("分配本地事件序号失败: %w", err)
	}
	e.Seq = min(minSeq, 0) - 1
	_, err := s.InsertStockEvent(ctx, e)
	return err
}

func (s *Store) UpdateStockPush(ctx context.Context, seq int64, status, pushErr string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE stock_events SET push_status = ?, push_error = ? WHERE seq = ?`, status, pushErr, seq)
	if err != nil {
		return fmt.Errorf("更新库存推送状态失败: %w", err)
	}
	return nil
}

func (s *Store) PendingStockEvents(ctx context.Context) ([]*StockEvent, error) {
	return s.queryStock(ctx, `SELECT `+stockCols+` FROM stock_events WHERE push_status = ? ORDER BY seq`, PushPending)
}

// LastStockPush 返回某产品最近一次已推送或排队待推送的补货时间，用于冷却判断。
// 推送是异步的，上一条补货可能还在 pending：也要算进冷却，否则冷却期内会连发两条。
func (s *Store) LastStockPush(ctx context.Context, productID string) (time.Time, error) {
	var ts sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(ts) FROM stock_events WHERE product_id = ? AND type = 'restock' AND push_status IN ('sent', 'pending')`, productID).Scan(&ts)
	if err != nil || !ts.Valid {
		return time.Time{}, err
	}
	return time.Unix(ts.Int64, 0), nil
}

// StockQuery 为补货历史的筛选条件。
type StockQuery struct {
	// View：互不重叠的分类，all 为全部。空（默认）= 已推送；unpushed = 规则涉及或新商家、
	// 但没推出去的（售罄不推、冷却、过期、推送失败、开关关闭等）；outside = 规则不涉及的事件。
	View     string
	Merchant string
	Type     string // restock | soldout | new | merchant，空为全部
	Q        string // 搜索套餐名、产品线、配置、商家名
	// 分页：Page 从 1 开始，Limit 为每页条数。
	Page  int
	Limit int
}

// where 返回筛选条件（不含分页）。已删除（隐藏）的事件不出现在任何列表里。
func (q StockQuery) where() (string, []any) {
	where := []string{"deleted = 0"}
	var args []any
	switch q.View {
	case "all":
	case "unpushed":
		where = append(where, "matched = 1 AND push_status <> 'sent'")
	case "outside":
		where = append(where, "matched = 0")
	default:
		where = append(where, "push_status = 'sent'")
	}
	if q.Merchant != "" {
		where = append(where, "merchant = ?")
		args = append(args, q.Merchant)
	}
	if q.Type != "" {
		where = append(where, "type = ?")
		args = append(args, q.Type)
	}
	if q.Q != "" {
		like := "%" + q.Q + "%"
		where = append(where, "(name LIKE ? OR line LIKE ? OR spec_text LIKE ? OR merchant_name LIKE ?)")
		args = append(args, like, like, like, like)
	}
	return strings.Join(where, " AND "), args
}

// ListStockEvents 按筛选条件分页返回补货历史，按事件时间倒序（同一时间再按序号），以及总数。
// 不只按序号排：本地生成的新上架事件序号为负数，和 StockPing 的序号不在同一条时间线上。
func (s *Store) ListStockEvents(ctx context.Context, q StockQuery) ([]*StockEvent, int, error) {
	where, args := q.where()
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM stock_events WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("统计补货历史失败: %w", err)
	}
	limit, offset := pageArgs(q.Page, q.Limit)
	list, err := s.queryStock(ctx, `SELECT `+stockCols+` FROM stock_events WHERE `+where+` ORDER BY ts DESC, seq DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	return list, total, err
}

// HideStockEvents 把指定事件从补货历史里删除（只打标记）：记录仍用于冷却判断与按序号去重，
// 到了保存期限随过期清理一起真正删除。返回实际删除的条数。
func (s *Store) HideStockEvents(ctx context.Context, seqs []int64) (int, error) {
	if len(seqs) == 0 {
		return 0, nil
	}
	args := make([]any, len(seqs))
	for i, v := range seqs {
		args[i] = v
	}
	res, err := s.db.ExecContext(ctx, `UPDATE stock_events SET deleted = 1 WHERE deleted = 0 AND seq IN (`+placeholders(len(seqs))+`)`, args...)
	if err != nil {
		return 0, fmt.Errorf("删除补货历史失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// HideStockEventsMatching 删除（隐藏）符合筛选条件的全部事件，不限当前页。
func (s *Store) HideStockEventsMatching(ctx context.Context, q StockQuery) (int, error) {
	where, args := q.where()
	res, err := s.db.ExecContext(ctx, `UPDATE stock_events SET deleted = 1 WHERE `+where, args...)
	if err != nil {
		return 0, fmt.Errorf("删除补货历史失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// StockMerchant 为补货历史里出现过的商家，用作筛选项。
type StockMerchant struct {
	ID   string
	Name string
}

// StockMerchants 返回补货历史里出现过的商家，按名称排序。
func (s *Store) StockMerchants(ctx context.Context) ([]StockMerchant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT merchant, MAX(merchant_name) FROM stock_events WHERE deleted = 0 GROUP BY merchant ORDER BY 2 COLLATE NOCASE`)
	if err != nil {
		return nil, fmt.Errorf("查询补货商家失败: %w", err)
	}
	defer rows.Close()
	var out []StockMerchant
	for rows.Next() {
		var m StockMerchant
		if err := rows.Scan(&m.ID, &m.Name); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *Store) queryStock(ctx context.Context, q string, args ...any) ([]*StockEvent, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询库存事件失败: %w", err)
	}
	defer rows.Close()
	var out []*StockEvent
	for rows.Next() {
		e, err := scanStock(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
