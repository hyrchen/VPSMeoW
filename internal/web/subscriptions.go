package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/hyrchen/VPSMeoW/internal/app"
	"github.com/hyrchen/VPSMeoW/internal/config"
)

func (s *Server) stockSubscriptions(w http.ResponseWriter, r *http.Request) {
	tab := "merchants"
	data := map[string]any{"Listening": s.App.StockPingMerchants()}
	switch r.URL.Path {
	case "/stock/mine":
		tab = "mine"
	case "/stock/exchange":
		tab = "exchange"
		for _, status := range s.App.Statuses() {
			if status.ID == "exchange" {
				data["Exchange"] = status
				break
			}
		}
		if s.App.Config().Stock.Exchange.Enabled {
			data["Listings"] = s.App.Products(config.ExchangeMerchant)
		}
	}
	if cat := s.App.CatalogSnapshot(); cat != nil {
		data["FetchedAt"] = cat.FetchedAt
	}
	s.renderPage(w, r, "stock-subscriptions", page{Title: "补货", Active: "stock", Tab: tab, Data: data})
}

type catalogMerchant struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Items [][]any `json:"items"`
}

// 目录按需加载；每行依次为 ID、名称、原始系列、配置、价格、状态、有货标记和购买地址。
func (s *Server) stockCatalog(w http.ResponseWriter, r *http.Request) {
	merchants := []catalogMerchant{}
	for _, m := range s.App.CatalogTree() {
		if m.ID == config.ExchangeMerchant {
			continue
		}
		rows := make([][]any, 0, len(m.Items))
		for _, p := range m.Items {
			in := 0
			if p.InStock {
				in = 1
			}
			rows = append(rows, []any{p.ID, p.Name, p.Line, app.Oneline(p.SpecText), p.PriceText(), p.Status, in, p.URL})
		}
		merchants = append(merchants, catalogMerchant{m.ID, m.Name, rows})
	}
	s.subscriptionJSON(w, map[string]any{"merchants": merchants, "subscription": s.App.Config().Subscription})
}

func (s *Server) subscriptionJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(data); err != nil {
		s.App.Log("error", "web", "输出订阅数据失败："+err.Error())
	}
}

// 写入目标状态而非翻转，重试不会误取消，取消整家也不删除独立订阅。
func setSubscribed[T comparable](items []T, v T, enabled bool) []T {
	i := slices.Index(items, v)
	if enabled && i < 0 {
		return append(items, v)
	}
	if !enabled && i >= 0 {
		return slices.Delete(items, i, i+1)
	}
	return items
}

func (s *Server) stockSubscribe(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "订阅参数无效", 400)
		return
	}
	kind, value, merchant := r.PostForm.Get("kind"), r.PostForm.Get("value"), r.PostForm.Get("merchant")
	flag := r.PostForm.Get("enabled")
	if (flag != "true" && flag != "false") || strings.TrimSpace(value) == "" || len(value) > 1024 {
		http.Error(w, "请检查订阅内容和状态", 400)
		return
	}
	enabled := flag == "true"
	// 新增时核对目录；已下架的套餐或系列仍可以取消。
	if enabled && kind != "keyword" && !s.catalogContains(kind, merchant, value) {
		http.Error(w, "目录中找不到该订阅，请刷新后重试", 400)
		return
	}
	cfg, err := s.App.UpdateConfig(r.Context(), func(c *config.Config) error {
		sub := &c.Subscription
		switch kind {
		case "merchant":
			sub.Merchants = setSubscribed(sub.Merchants, value, enabled)
		case "product":
			sub.Products = setSubscribed(sub.Products, value, enabled)
		case "series":
			sub.Series = setSubscribed(sub.Series, config.StockSeries{Merchant: merchant, Line: value}, enabled)
		case "keyword":
			value = strings.TrimSpace(value)
			for _, word := range sub.Keywords {
				if strings.EqualFold(word, value) {
					value = word
					break
				}
			}
			sub.Keywords = setSubscribed(sub.Keywords, value, enabled)
		default:
			return fmt.Errorf("未知订阅类型")
		}
		return nil
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.subscriptionJSON(w, cfg.Subscription)
}

func (s *Server) catalogContains(kind, merchant, value string) bool {
	switch kind {
	case "merchant":
		cat := s.App.CatalogSnapshot()
		if cat != nil && value != config.ExchangeMerchant {
			for _, m := range cat.Merchants {
				if m.ID == value {
					return true
				}
			}
		}
	case "product":
		p, ok := s.App.Product(value)
		return ok && p.Merchant != config.ExchangeMerchant
	case "series":
		if merchant != "" && merchant != config.ExchangeMerchant {
			for _, p := range s.App.Products(merchant) {
				if p.Line == value {
					return true
				}
			}
		}
	}
	return false
}
