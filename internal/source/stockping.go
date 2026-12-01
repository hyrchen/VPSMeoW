package source

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const StockPingBase = "https://stockping.meowvps.com"

type Spec struct {
	CPU              *float64 `json:"cpu"`
	RAMMB            *float64 `json:"ram_mb"`
	DiskGB           *float64 `json:"disk_gb"`
	DiskType         *string  `json:"disk_type"`
	PortMbps         *float64 `json:"port_mbps"`
	TrafficGB        *float64 `json:"traffic_gb"`
	TrafficUnlimited bool     `json:"traffic_unlimited"`
}

type Product struct {
	ID           string `json:"id"`
	Merchant     string `json:"merchant"`
	MerchantName string `json:"merchant_name"`
	Line         string `json:"line"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	InStock      bool   `json:"in_stock"`
	StockQty     *int64 `json:"stock_qty"`
	Spec         Spec   `json:"spec"`
	SpecText     string `json:"spec_text"`
	Price        *Price `json:"price"`
	URL          string `json:"url"`
	LastChange   string `json:"last_change"`
	LastChecked  string `json:"last_checked"`
}

// Price 为 StockPing 提供的价格；Text 为已格式化的展示文本（如 "¥120/月"）。
type Price struct {
	Amount   *float64 `json:"amount"`
	Currency string   `json:"currency"`
	Cycle    string   `json:"cycle"`
	Text     string   `json:"text"`
}

// PriceText 返回价格展示文本，未提供价格时为空。
func (p Product) PriceText() string {
	if p.Price == nil {
		return ""
	}
	return strings.TrimSpace(p.Price.Text)
}

// StockEvent 中的 product 是“当前快照”而非事件发生时的状态，
// 补货/售罄语义必须以 Type 为准。
type StockEvent struct {
	Seq            int64   `json:"seq"`
	Type           string  `json:"type"`
	TS             string  `json:"ts"`
	ID             string  `json:"id"`
	Merchant       string  `json:"merchant"`
	InStockSeconds *int64  `json:"in_stock_seconds"`
	Product        Product `json:"product"`
}

func (e StockEvent) Time() time.Time {
	t, _ := time.Parse(time.RFC3339, e.TS)
	return t
}

type EventsResp struct {
	Count  int          `json:"count"`
	Next   int64        `json:"next"`
	Events []StockEvent `json:"events"`
}

type Merchant struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Products      int     `json:"products"`
	InStock       int     `json:"in_stock"`
	PollIntervalS float64 `json:"poll_interval_s"`
	SourceDelayS  float64 `json:"source_delay_s"`
	LastChecked   string  `json:"last_checked"`
}

type StockPing struct {
	Base   string
	Client *http.Client
}

func NewStockPing(c *http.Client) *StockPing {
	return &StockPing{Base: StockPingBase, Client: c}
}

// EventsLimit 为单次请求返回的事件数上限；返回数达到上限时可能还有后续事件。
const EventsLimit = 500

// Events 拉取 since 之后的事件；since<0 表示只取最新一条（用于建立基线），wait>0 为长轮询秒数。
// merchants 非空时只返回这些商家的事件。返回的 next 可直接作为下一次的 since，但带商家过滤时
// 它只前进到最后一条匹配的事件（没有匹配时等于 since），不代表全局最新序号（2026-11 实测）。
func (s *StockPing) Events(ctx context.Context, since int64, wait int, merchants []string) (*EventsResp, error) {
	q := url.Values{}
	if since < 0 {
		q.Set("limit", "1")
	} else {
		q.Set("since", strconv.FormatInt(since, 10))
		q.Set("limit", strconv.Itoa(EventsLimit))
	}
	if wait > 0 {
		q.Set("wait", strconv.Itoa(wait))
	}
	if len(merchants) > 0 {
		q.Set("merchant", strings.Join(merchants, ","))
	}
	body, err := get(ctx, s.Client, s.Base+"/v1/events?"+q.Encode(), "application/json")
	if err != nil {
		return nil, fmt.Errorf("StockPing 事件请求失败: %w", err)
	}
	var r EventsResp
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("StockPing 事件解析失败: %w", err)
	}
	return &r, nil
}

// Merchants 返回商家列表。调用方（目录）负责低频缓存。
func (s *StockPing) Merchants(ctx context.Context) ([]Merchant, error) {
	body, err := get(ctx, s.Client, s.Base+"/v1/merchants", "application/json")
	if err != nil {
		return nil, fmt.Errorf("StockPing 商家列表请求失败: %w", err)
	}
	var r struct {
		Merchants []Merchant `json:"merchants"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("商家列表解析失败: %w", err)
	}
	return r.Merchants, nil
}

// AllProducts 返回全部产品（含售罄）。全量约 2000 条，gzip 后约 70KB（Go 默认请求 gzip）。
func (s *StockPing) AllProducts(ctx context.Context) ([]Product, error) {
	return s.Products(ctx, nil)
}

// Products 返回指定商家的产品（含售罄）；merchants 为空时返回全部。
// 带商家过滤时响应只含这些商家的套餐，供关注商家的快刷使用（见 app.RefreshWatched）。
func (s *StockPing) Products(ctx context.Context, merchants []string) ([]Product, error) {
	endpoint := s.Base + "/v1/products"
	if len(merchants) > 0 {
		q := url.Values{}
		q.Set("merchant", strings.Join(merchants, ","))
		endpoint += "?" + q.Encode()
	}
	body, err := get(ctx, s.Client, endpoint, "application/json")
	if err != nil {
		return nil, fmt.Errorf("StockPing 产品列表请求失败: %w", err)
	}
	var r struct {
		Products []Product `json:"products"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("产品列表解析失败: %w", err)
	}
	return r.Products, nil
}
