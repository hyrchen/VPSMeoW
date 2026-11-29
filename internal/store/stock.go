package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type StockEvent struct {
	Seq          int64
	Type         string // restock | soldout
	TS           time.Time
	ProductID    string
	Merchant     string
	MerchantName string
	Line         string
	Name         string
	SpecText     string
	URL          string
	// Price 为价格文本（如 "¥120/月"），来自 StockPing；旧数据或上游未提供时为空。
	Price       string
	StockQty    *int64
	InStockSec  *int64
	Matched     bool
	MatchReason string
	// Picked：补货规则里单独选中了这款套餐（不是整家选中），推送时不与同商家其他套餐合并。
	Picked     bool
	PushStatus string
	PushError  string
	// Received 为写入本地的时间，由 InsertStockEvent 填写。
	Received time.Time
}

const stockCols = `seq, type, ts, product_id, merchant, merchant_name, line, name, spec_text, url, price, stock_qty, in_stock_sec, matched, match_reason, picked, push_status, push_error, received`

func scanStock(row interface{ Scan(...any) error }) (*StockEvent, error) {
	var e StockEvent
	var ts, recv int64
	var qty, sec sql.NullInt64
	if err := row.Scan(&e.Seq, &e.Type, &ts, &e.ProductID, &e.Merchant, &e.MerchantName, &e.Line, &e.Name, &e.SpecText, &e.URL, &e.Price,
		&qty, &sec, &e.Matched, &e.MatchReason, &e.Picked, &e.PushStatus, &e.PushError, &recv); err != nil {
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
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO stock_events(`+stockCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.Seq, e.Type, e.TS.Unix(), e.ProductID, e.Merchant, e.MerchantName, e.Line, e.Name, e.SpecText, e.URL, e.Price,
		e.StockQty, e.InStockSec, e.Matched, e.MatchReason, e.Picked, e.PushStatus, e.PushError, e.Received.Unix())
	if err != nil {
		return false, fmt.Errorf("写入库存事件失败: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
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

// LastStockPush 返回某产品最近一次成功推送补货的时间，用于冷却判断。
func (s *Store) LastStockPush(ctx context.Context, productID string) (time.Time, error) {
	var ts sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(ts) FROM stock_events WHERE product_id = ? AND type = 'restock' AND push_status = 'sent'`, productID).Scan(&ts)
	if err != nil || !ts.Valid {
		return time.Time{}, err
	}
	return time.Unix(ts.Int64, 0), nil
}

// StockQuery 为补货历史的筛选条件。
type StockQuery struct {
	// View：pushed（默认，已推送）| matched（命中规则，含冷却、过期等未推送的）| all（收到的全部事件）
	View     string
	Merchant string
	Type     string // restock | soldout，空为全部
	Q        string // 搜索套餐名、产品线、配置、商家名
	Before   int64  // 分页游标：seq < Before
	Limit    int
}

// ListStockEvents 按筛选条件返回补货历史，按 seq 倒序。
func (s *Store) ListStockEvents(ctx context.Context, q StockQuery) ([]*StockEvent, error) {
	var where []string
	var args []any
	switch q.View {
	case "all":
	case "matched":
		where = append(where, "matched = 1")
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
	if q.Before > 0 {
		where = append(where, "seq < ?")
		args = append(args, q.Before)
	}
	sqlText := `SELECT ` + stockCols + ` FROM stock_events`
	if len(where) > 0 {
		sqlText += " WHERE " + strings.Join(where, " AND ")
	}
	if q.Limit <= 0 {
		q.Limit = 50
	}
	sqlText += " ORDER BY seq DESC LIMIT ?"
	args = append(args, q.Limit)
	return s.queryStock(ctx, sqlText, args...)
}

// StockMerchant 为补货历史里出现过的商家，用作筛选项。
type StockMerchant struct {
	ID   string
	Name string
}

// StockMerchants 返回补货历史里出现过的商家，按名称排序。
func (s *Store) StockMerchants(ctx context.Context) ([]StockMerchant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT merchant, MAX(merchant_name) FROM stock_events GROUP BY merchant ORDER BY 2 COLLATE NOCASE`)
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
