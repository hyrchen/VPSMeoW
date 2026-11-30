package app

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 商家与产品目录：低频（默认 30 分钟）整体拉取一次并存入 SQLite，重启后直接读缓存，
// 不必立刻请求上游。规则内商家的事件到达时就地修正对应产品的库存状态，所以这些产品
// 是实时的；其他商家的有货数最多滞后一个刷新周期。

const (
	catalogKey      = "stock_catalog"
	catalogInterval = 30 * time.Minute
)

type Catalog struct {
	FetchedAt time.Time         `json:"fetched_at"`
	Merchants []source.Merchant `json:"merchants"`
	Products  []source.Product  `json:"products"`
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
	prev := a.CatalogSnapshot()
	a.catalog.set(cat)
	a.Log("info", "stock", fmt.Sprintf("目录已刷新：%d 个商家、%d 个产品", len(merchants), len(products)))
	a.recordNewProducts(ctx, prev, cat)
	return nil
}

// newProducts 返回 next 里新出现、且属于 merchants 的套餐，按商家分组（保持目录顺序）。
// prev 为空（首次获取目录）时不算新增，避免把全部套餐当作新上架。
func newProducts(prev, next *Catalog, merchants []string) map[string][]source.Product {
	if prev == nil || len(merchants) == 0 {
		return nil
	}
	old := make(map[string]bool, len(prev.Products))
	for _, p := range prev.Products {
		old[p.ID] = true
	}
	out := map[string][]source.Product{}
	for _, p := range next.Products {
		if !old[p.ID] && slices.Contains(merchants, p.Merchant) {
			out[p.Merchant] = append(out[p.Merchant], p)
		}
	}
	return out
}

// recordNewProducts 把目录刷新时新出现、且被启用的整家补货规则覆盖的套餐记成“新上架”事件，
// 进入补货历史；需要推送时走补货的推送队列（每个商家合并一条，失败后按补货事件的规则重试）。
// 新套餐若之后发生补货，仍按补货事件正常推送；这里补上“直接上架、没有补货事件”的情况。
func (a *App) recordNewProducts(ctx context.Context, prev, next *Catalog) {
	cfg := a.Config()
	if !cfg.Stock.Enabled {
		return
	}
	// 记下每家整家商家对应的规则名，作为命中原因。
	ruleOf := map[string][]string{}
	var merchants []string
	for _, r := range cfg.StockRules {
		if !r.Enabled {
			continue
		}
		for _, m := range r.Merchants {
			if !slices.Contains(merchants, m) {
				merchants = append(merchants, m)
			}
			ruleOf[m] = append(ruleOf[m], r.Name)
		}
	}
	added := newProducts(prev, next, merchants)
	if len(added) == 0 {
		return
	}
	names := map[string]string{}
	for _, m := range next.Merchants {
		names[m.ID] = m.Name
	}
	now := time.Now()
	var toPush []*store.StockEvent
	for _, mid := range slices.Sorted(maps.Keys(added)) {
		for _, p := range added[mid] {
			name := p.MerchantName
			if name == "" {
				name = names[mid]
			}
			if name == "" {
				name = mid
			}
			rec := &store.StockEvent{
				Type: "new", TS: now, ProductID: p.ID, Merchant: mid, MerchantName: name,
				Line: p.Line, Name: p.Name, SpecText: p.SpecText, URL: p.URL, Price: p.PriceText(),
				StockQty: p.StockQty, InStock: p.InStock,
				Matched: true, MatchReason: strings.Join(ruleOf[mid], "、"), PushStatus: store.PushNone,
			}
			if cfg.Meow.Nickname != "" {
				rec.PushStatus = store.PushPending
			}
			if err := a.Store.InsertLocalStockEvent(ctx, rec); err != nil {
				a.Log("error", "stock", "记录新上架失败："+err.Error())
				continue
			}
			a.Hub.Publish(Event{Kind: "stock", ID: rec.Seq})
			if rec.PushStatus == store.PushPending {
				toPush = append(toPush, rec)
			}
		}
	}
	a.Log("info", "stock", fmt.Sprintf("发现新上架套餐 %d 个", countProducts(added)))
	a.pushStockBatch(ctx, toPush)
}

func countProducts(m map[string][]source.Product) int {
	n := 0
	for _, v := range m {
		n += len(v)
	}
	return n
}

// runCatalog 按固定周期预取目录；有缓存且未过期时启动后不立即请求。
// 补货监控停用时也照常预取：新建补货规则时要选商家和套餐，目录需要事先就绪。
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

// MerchantNode 为规则编辑器里多级列表的一个商家节点：商家及其全部套餐（按名称排序）。
type MerchantNode struct {
	source.Merchant
	InStockNow int
	Items      []source.Product
}

// CatalogTree 返回按名称排序的商家与套餐，供新建 / 编辑补货规则时选择。
// 数据来自定时预取并缓存在数据库里的目录，打开页面不请求上游。
func (a *App) CatalogTree() []MerchantNode {
	cat := a.CatalogSnapshot()
	if cat == nil {
		return nil
	}
	a.catalog.mu.RLock()
	byMerchant := map[string][]source.Product{}
	for _, p := range cat.Products {
		byMerchant[p.Merchant] = append(byMerchant[p.Merchant], p)
	}
	a.catalog.mu.RUnlock()
	out := make([]MerchantNode, 0, len(cat.Merchants))
	for _, m := range cat.Merchants {
		items := byMerchant[m.ID]
		sort.SliceStable(items, func(i, j int) bool { return items[i].Name < items[j].Name })
		n := MerchantNode{Merchant: m, Items: items}
		for _, p := range items {
			if p.InStock {
				n.InStockNow++
			}
		}
		out = append(out, n)
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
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
