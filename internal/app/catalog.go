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

// recordNewProducts 处理目录刷新时的两类新增，都记入补货历史，需要推送的走补货推送队列
// （每个商家合并一条，失败后按补货事件的规则重试）：
//   - 新上架（type=new）：启用的补货规则涉及的商家（整家或其中几款）上架了新套餐，
//     且其中有规则开启了“新上架也推送”。新套餐之后若补货，仍按补货事件正常推送。
//   - 新商家（type=merchant）：目录里出现了之前没有的商家，按补货设置里的“有新商家时推送”。
//
// 首次获取目录（prev 为空）时不算新增。
func (a *App) recordNewProducts(ctx context.Context, prev, next *Catalog) {
	if prev == nil {
		return
	}
	cfg := a.Config()
	push := cfg.Meow.Nickname != ""
	names := map[string]string{}
	for _, m := range next.Merchants {
		names[m.ID] = m.Name
	}
	nameOf := func(id, fallback string) string {
		if fallback != "" {
			return fallback
		}
		if n := names[id]; n != "" {
			return n
		}
		return id
	}
	now := time.Now()
	var toPush []*store.StockEvent
	record := func(rec *store.StockEvent, wantPush bool) {
		rec.TS, rec.Matched, rec.PushStatus = now, true, store.PushNone
		if wantPush && push {
			rec.PushStatus = store.PushPending
		}
		if err := a.Store.InsertLocalStockEvent(ctx, rec); err != nil {
			a.Log("error", "stock", "记录目录新增失败："+err.Error())
			return
		}
		a.Hub.Publish(Event{Kind: "stock", ID: rec.Seq})
		if rec.PushStatus == store.PushPending {
			toPush = append(toPush, rec)
		}
	}

	// 新上架：只看开启了“新上架也推送”的启用规则涉及的商家。
	if cfg.Stock.Enabled {
		ruleOf := map[string][]string{}
		var merchants []string
		for _, r := range cfg.StockRules {
			if !r.Enabled || !r.PushNew {
				continue
			}
			for _, m := range r.MerchantIDs() {
				if !slices.Contains(merchants, m) {
					merchants = append(merchants, m)
				}
				ruleOf[m] = append(ruleOf[m], r.Name)
			}
		}
		added := newProducts(prev, next, merchants)
		for _, mid := range slices.Sorted(maps.Keys(added)) {
			for _, p := range added[mid] {
				record(&store.StockEvent{
					Type: "new", ProductID: p.ID, Merchant: mid, MerchantName: nameOf(mid, p.MerchantName),
					Line: p.Line, Name: p.Name, SpecText: p.SpecText, URL: p.URL, Price: p.PriceText(),
					StockQty: p.StockQty, InStock: p.InStock, MatchReason: strings.Join(ruleOf[mid], "、"),
				}, true)
			}
		}
		if n := countProducts(added); n > 0 {
			a.Log("info", "stock", fmt.Sprintf("发现新上架套餐 %d 个", n))
		}
	}

	// 新商家：不依赖补货规则，按补货设置里的“有新商家时推送”决定是否推送；关闭时照样记录。
	for _, m := range newMerchants(prev, next) {
		count, inStock := 0, 0
		for _, p := range next.Products {
			if p.Merchant == m.ID {
				count++
				if p.InStock {
					inStock++
				}
			}
		}
		record(&store.StockEvent{
			Type: "merchant", ProductID: "merchant:" + m.ID, Merchant: m.ID, MerchantName: nameOf(m.ID, m.Name),
			Name: nameOf(m.ID, m.Name), SpecText: fmt.Sprintf("%d 款套餐，%d 款有货", count, inStock),
			InStock: inStock > 0, MatchReason: "新商家",
		}, cfg.Stock.NotifyNewMerchants)
		a.Log("info", "stock", "发现新商家："+nameOf(m.ID, m.Name))
	}
	a.pushStockBatch(ctx, toPush)
}

// newMerchants 返回 next 里新出现的商家（保持目录顺序）。
func newMerchants(prev, next *Catalog) []source.Merchant {
	old := make(map[string]bool, len(prev.Merchants))
	for _, m := range prev.Merchants {
		old[m.ID] = true
	}
	var out []source.Merchant
	for _, m := range next.Merchants {
		if !old[m.ID] {
			out = append(out, m)
		}
	}
	return out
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
