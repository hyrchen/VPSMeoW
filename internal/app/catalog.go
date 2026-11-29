package app

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
)

// 商家与产品目录：低频（默认 30 分钟）整体拉取一次并存入 SQLite，重启后直接读缓存，
// 不必立刻请求上游。订阅商家的事件到达时就地修正对应产品的库存状态，所以已订阅/关注的
// 产品是实时的；未订阅商家的有货数最多滞后一个刷新周期。

const (
	catalogKey      = "stock_catalog"
	catalogInterval = 30 * time.Minute
)

type Catalog struct {
	FetchedAt time.Time         `json:"fetched_at"`
	Merchants []source.Merchant `json:"merchants"`
	Products  []source.Product  `json:"products"`
}

// MerchantView 为商家卡片的展示数据。
type MerchantView struct {
	source.Merchant
	InStockNow int // 以目录（含事件修正）计算的有货数
	Subscribed bool
	Watched    int // 该商家下被单独关注的产品数
}

type catalogState struct {
	mu   sync.RWMutex
	data *Catalog
	idx  map[string]int // 产品 ID → Products 下标
}

func (c *catalogState) set(cat *Catalog) {
	idx := make(map[string]int, len(cat.Products))
	for i, p := range cat.Products {
		idx[p.ID] = i
	}
	c.mu.Lock()
	c.data, c.idx = cat, idx
	c.mu.Unlock()
}

// loadCatalog 从数据库恢复上次的目录。
func (a *App) loadCatalog(ctx context.Context) {
	raw, ok, err := a.Store.Get(ctx, catalogKey)
	if err != nil || !ok {
		return
	}
	var cat Catalog
	if err := json.Unmarshal([]byte(raw), &cat); err != nil {
		a.Log("warn", "stock", "目录缓存损坏，将重新获取："+err.Error())
		return
	}
	a.catalog.set(&cat)
}

// RefreshCatalog 从上游拉取商家与全量产品（两次请求），写入数据库。
func (a *App) RefreshCatalog(ctx context.Context) error {
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	merchants, err := a.StockPing.Merchants(fctx)
	if err != nil {
		return err
	}
	products, err := a.StockPing.AllProducts(fctx)
	if err != nil {
		return err
	}
	cat := &Catalog{FetchedAt: time.Now(), Merchants: merchants, Products: products}
	data, err := json.Marshal(cat)
	if err != nil {
		return err
	}
	if err := a.Store.Set(ctx, catalogKey, string(data)); err != nil {
		return err
	}
	a.catalog.set(cat)
	a.Log("info", "stock", fmt.Sprintf("目录已刷新：%d 个商家、%d 个产品", len(merchants), len(products)))
	return nil
}

// runCatalog 按固定周期刷新目录；有缓存且未过期时启动后不立即请求。
func (a *App) runCatalog(ctx context.Context) {
	for {
		wait := time.Duration(0)
		if cat := a.CatalogSnapshot(); cat != nil {
			wait = max(catalogInterval-time.Since(cat.FetchedAt), 0)
		}
		if wait > 0 {
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			case <-a.wake["catalog"]:
				t.Stop()
			}
		}
		if !a.Config().Stock.Enabled {
			// 停用时不请求上游，下一周期再看。
			if !a.sleep(ctx, "catalog", catalogInterval) {
				return
			}
			continue
		}
		err := a.RefreshCatalog(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			a.Log("error", "stock", "目录刷新失败："+err.Error())
			// 失败后 5 分钟重试，避免频繁打上游。
			if !a.sleep(ctx, "catalog", 5*time.Minute) {
				return
			}
		}
	}
}

// CatalogSnapshot 返回当前目录（只读）；尚未获取时为 nil。
func (a *App) CatalogSnapshot() *Catalog {
	a.catalog.mu.RLock()
	defer a.catalog.mu.RUnlock()
	return a.catalog.data
}

// applyEventToCatalog 用实时事件修正目录中的产品状态。
// 事件里的 product 快照可能落后，状态以事件类型为准。
func (a *App) applyEventToCatalog(e source.StockEvent) {
	c := &a.catalog
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data == nil {
		return
	}
	p := e.Product
	switch e.Type {
	case "restock":
		p.InStock = true
		if p.Status != "preorder" {
			p.Status = "in_stock"
		}
	case "soldout":
		p.InStock, p.Status, p.StockQty = false, "sold_out", nil
	}
	if p.ID == "" {
		p.ID = e.ID
	}
	if i, ok := c.idx[p.ID]; ok {
		c.data.Products[i] = p
	} else {
		c.idx[p.ID] = len(c.data.Products)
		c.data.Products = append(c.data.Products, p)
	}
}

// MerchantViews 汇总商家卡片：订阅的排在前面，其余按名称排序。
func (a *App) MerchantViews() []MerchantView {
	cat := a.CatalogSnapshot()
	if cat == nil {
		return nil
	}
	sc := a.Config().Stock
	sub := map[string]bool{}
	for _, m := range sc.Subscribed {
		sub[m] = true
	}
	watched := map[string]int{}
	for _, id := range sc.Watch {
		watched[config.ProductMerchant(id)]++
	}
	a.catalog.mu.RLock()
	inStock := map[string]int{}
	for _, p := range cat.Products {
		if p.InStock {
			inStock[p.Merchant]++
		}
	}
	a.catalog.mu.RUnlock()
	out := make([]MerchantView, 0, len(cat.Merchants))
	for _, m := range cat.Merchants {
		out = append(out, MerchantView{Merchant: m, InStockNow: inStock[m.ID], Subscribed: sub[m.ID], Watched: watched[m.ID]})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Subscribed != out[j].Subscribed {
			return out[i].Subscribed
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Products 返回某商家（空为全部）的产品副本。
func (a *App) Products(merchant string) []source.Product {
	cat := a.CatalogSnapshot()
	if cat == nil {
		return nil
	}
	a.catalog.mu.RLock()
	defer a.catalog.mu.RUnlock()
	var out []source.Product
	for _, p := range cat.Products {
		if merchant == "" || p.Merchant == merchant {
			out = append(out, p)
		}
	}
	return out
}

// Product 按 ID 查找产品。
func (a *App) Product(id string) (source.Product, bool) {
	a.catalog.mu.RLock()
	defer a.catalog.mu.RUnlock()
	if a.catalog.data == nil {
		return source.Product{}, false
	}
	i, ok := a.catalog.idx[id]
	if !ok {
		return source.Product{}, false
	}
	return a.catalog.data.Products[i], true
}

// MerchantName 返回商家显示名，找不到时返回 ID。
func (a *App) MerchantName(id string) string {
	if cat := a.CatalogSnapshot(); cat != nil {
		for _, m := range cat.Merchants {
			if m.ID == id {
				return m.Name
			}
		}
	}
	return id
}
