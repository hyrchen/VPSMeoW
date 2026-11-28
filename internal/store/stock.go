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
	StockQty     *int64
	InStockSec   *int64
	Matched      bool
	MatchReason  string
	PushStatus   string
	PushError    string
}

const stockCols = `seq, type, ts, product_id, merchant, merchant_name, line, name, spec_text, url, stock_qty, in_stock_sec, matched, match_reason, push_status, push_error`

func scanStock(row interface{ Scan(...any) error }) (*StockEvent, error) {
	var e StockEvent
	var ts int64
	var qty, sec sql.NullInt64
	if err := row.Scan(&e.Seq, &e.Type, &ts, &e.ProductID, &e.Merchant, &e.MerchantName, &e.Line, &e.Name, &e.SpecText, &e.URL,
		&qty, &sec, &e.Matched, &e.MatchReason, &e.PushStatus, &e.PushError); err != nil {
		return nil, err
	}
	e.TS = time.Unix(ts, 0)
	if qty.Valid {
		e.StockQty = &qty.Int64
	}
	if sec.Valid {
		e.InStockSec = &sec.Int64
	}
	return &e, nil
}

// InsertStockEvent 按 seq 幂等写入。
func (s *Store) InsertStockEvent(ctx context.Context, e *StockEvent) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO stock_events(`+stockCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		e.Seq, e.Type, e.TS.Unix(), e.ProductID, e.Merchant, e.MerchantName, e.Line, e.Name, e.SpecText, e.URL,
		e.StockQty, e.InStockSec, e.Matched, e.MatchReason, e.PushStatus, e.PushError)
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

type StockQuery struct {
	Merchant string
	Type     string
	Matched  bool
	// LatestPerProduct：每个产品只保留最新一条（总览去重用）。
	LatestPerProduct bool
	Q                string
	Before           int64
	Limit            int
}

func (s *Store) ListStockEvents(ctx context.Context, q StockQuery) ([]*StockEvent, error) {
	var where []string
	var args []any
	if q.Merchant != "" {
		where = append(where, "merchant = ?")
		args = append(args, q.Merchant)
	}
	if q.Type != "" {
		where = append(where, "type = ?")
		args = append(args, q.Type)
	}
	if q.Matched {
		where = append(where, "matched = 1")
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
	if q.LatestPerProduct {
		cond := ""
		if len(where) > 0 {
			cond = " WHERE " + strings.Join(where, " AND ")
		}
		where = []string{"seq IN (SELECT MAX(seq) FROM stock_events" + cond + " GROUP BY product_id)"}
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
