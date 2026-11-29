package source

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"sync"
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
	URL          string `json:"url"`
	LastChange   string `json:"last_change"`
	LastChecked  string `json:"last_checked"`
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

	mu    sync.Mutex
	cache map[string]cached
}

type cached struct {
	at   time.Time
	data []byte
}

func NewStockPing(c *http.Client) *StockPing {
	return &StockPing{Base: StockPingBase, Client: c, cache: map[string]cached{}}
}

// Events 拉取 since 之后的事件；since<0 表示只取最新一条（用于建立基线），wait>0 为长轮询秒数。
func (s *StockPing) Events(ctx context.Context, since int64, wait int) (*EventsResp, error) {
	q := url.Values{}
	if since < 0 {
		q.Set("limit", "1")
	} else {
		q.Set("since", strconv.FormatInt(since, 10))
		q.Set("limit", "500")
	}
	if wait > 0 {
		q.Set("wait", strconv.Itoa(wait))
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

// cachedGet 对面板类查询做短时缓存，避免页面刷新频繁打上游。
func (s *StockPing) cachedGet(ctx context.Context, path string, ttl time.Duration) ([]byte, error) {
	s.mu.Lock()
	c, ok := s.cache[path]
	s.mu.Unlock()
	if ok && time.Since(c.at) < ttl {
		return c.data, nil
	}
	body, err := get(ctx, s.Client, s.Base+path, "application/json")
	if err != nil {
		return nil, fmt.Errorf("StockPing 请求失败: %w", err)
	}
	s.mu.Lock()
	s.cache[path] = cached{at: time.Now(), data: body}
	s.mu.Unlock()
	return body, nil
}

func (s *StockPing) Merchants(ctx context.Context) ([]Merchant, error) {
	body, err := s.cachedGet(ctx, "/v1/merchants", 5*time.Minute)
	if err != nil {
		return nil, err
	}
	var r struct {
		Merchants []Merchant `json:"merchants"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("商家列表解析失败: %w", err)
	}
	return r.Merchants, nil
}

// AllProducts 返回全部产品（含售罄），用于浏览与关注。
// 全量约 2000 条，gzip 后约 70KB（Go 默认请求 gzip）；缓存 30 秒，避免频繁打上游。
func (s *StockPing) AllProducts(ctx context.Context) ([]Product, error) {
	body, err := s.cachedGet(ctx, "/v1/products", 30*time.Second)
	if err != nil {
		return nil, err
	}
	var r struct {
		Products []Product `json:"products"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("产品列表解析失败: %w", err)
	}
	return r.Products, nil
}
