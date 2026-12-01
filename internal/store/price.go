package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// ProductPrice 为某个套餐最后一次观察到的价格。StockPing 不提供改价事件，
// 同一 SKU 是否改价只能靠前后两次观察的价格对比来判断。
type ProductPrice struct {
	ProductID string
	// Amount 为可参与比较的金额，上游没给价格或只给了展示文本时为 nil。
	Amount   *float64
	Currency string
	Cycle    string
	Text     string
	Updated  time.Time
}

// PriceBaselines 返回全部套餐的价格基线，供一次刷新内批量比较。
func (s *Store) PriceBaselines(ctx context.Context) (map[string]ProductPrice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT product_id, amount, currency, cycle, text, updated FROM product_prices`)
	if err != nil {
		return nil, fmt.Errorf("查询价格基线失败: %w", err)
	}
	defer rows.Close()
	out := map[string]ProductPrice{}
	for rows.Next() {
		var p ProductPrice
		var amount sql.NullFloat64
		var updated int64
		if err := rows.Scan(&p.ProductID, &amount, &p.Currency, &p.Cycle, &p.Text, &updated); err != nil {
			return nil, err
		}
		if amount.Valid {
			v := amount.Float64
			p.Amount = &v
		}
		p.Updated = time.Unix(updated, 0)
		out[p.ProductID] = p
	}
	return out, rows.Err()
}

// SavePriceBaselines 批量写入价格基线（存在则覆盖）。
func (s *Store) SavePriceBaselines(ctx context.Context, prices []ProductPrice) error {
	if len(prices) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("写入价格基线失败: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO product_prices(product_id, amount, currency, cycle, text, updated) VALUES(?,?,?,?,?,?)
		ON CONFLICT(product_id) DO UPDATE SET amount = excluded.amount, currency = excluded.currency, cycle = excluded.cycle, text = excluded.text, updated = excluded.updated`)
	if err != nil {
		return fmt.Errorf("写入价格基线失败: %w", err)
	}
	defer stmt.Close()
	for _, p := range prices {
		updated := p.Updated
		if updated.IsZero() {
			updated = time.Now()
		}
		if _, err := stmt.ExecContext(ctx, p.ProductID, p.Amount, p.Currency, p.Cycle, p.Text, updated.Unix()); err != nil {
			return fmt.Errorf("写入价格基线失败: %w", err)
		}
	}
	return tx.Commit()
}
