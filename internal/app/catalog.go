package app

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/filter"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 商家与产品目录：低频（默认 30 分钟）整体拉取一次并存入 SQLite，重启后直接读缓存，
// 不必立刻请求上游。已订阅商家的事件到达时就地修正对应产品的库存状态，所以这些产品
// 是实时的；其他商家的有货数最多滞后一个刷新周期。
//
// 订阅涉及的商家另外走商家过滤接口快刷（默认 5 分钟一次），用于更快发现新上架与改价，
// 全量目录仍按 catalogInterval 刷新：它负责商家列表与没订阅的商家。
// 关注商家的有货数最快 5 分钟更新一次，已订阅商家的补货 / 售罄仍由事件实时修正。

const (
	catalogKey      = "stock_catalog"
	catalogInterval = 30 * time.Minute
	// watchedInterval 为关注商家（订阅涉及）的快刷间隔。
	watchedInterval = 5 * time.Minute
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

// merge 用一批产品就地更新目录（快刷）：已有的替换，没有的追加。
// 不更新 FetchedAt：它表示全量目录的时间，决定下一轮全量刷新的时机；
// 若被快刷刷新，全量目录（商家列表、未订阅商家）会一直拖下去。
func (c *catalogState) merge(products []source.Product) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data == nil {
		c.data = &Catalog{}
	}
	if c.idx == nil {
		c.idx = make(map[string]int, len(c.data.Products))
		for i, p := range c.data.Products {
			c.idx[p.ID] = i
		}
	}
	for _, p := range products {
		if i, ok := c.idx[p.ID]; ok {
			c.data.Products[i] = p
			continue
		}
		c.idx[p.ID] = len(c.data.Products)
		c.data.Products = append(c.data.Products, p)
	}
}

// replaceMerchant 用一批产品整体替换某商家的套餐，并更新商家节点。
// 交易所挂单会卖出、撤单，目录必须跟着上游增减；全量目录里的其他商家不受影响。
func (c *catalogState) replaceMerchant(m source.Merchant, products []source.Product) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data == nil {
		c.data = &Catalog{}
	}
	out := make([]source.Product, 0, len(c.data.Products)+len(products))
	for _, p := range c.data.Products {
		if p.Merchant != m.ID {
			out = append(out, p)
		}
	}
	out = append(out, products...)
	c.data.Products = out
	c.idx = make(map[string]int, len(out))
	for i, p := range out {
		c.idx[p.ID] = i
	}
	c.setMerchantLocked(m)
}

// dropMerchant 把某商家的套餐与商家节点一起从目录里摘掉（交易所监控关闭时）。
func (c *catalogState) dropMerchant(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.data == nil {
		return
	}
	kept := c.data.Products[:0]
	for _, p := range c.data.Products {
		if p.Merchant != id {
			kept = append(kept, p)
		}
	}
	c.data.Products = kept
	c.idx = make(map[string]int, len(kept))
	for i, p := range kept {
		c.idx[p.ID] = i
	}
	c.data.Merchants = slices.DeleteFunc(c.data.Merchants, func(m source.Merchant) bool { return m.ID == id })
}

// setMerchantLocked 写入商家节点，调用方须持有锁。
func (c *catalogState) setMerchantLocked(m source.Merchant) {
	if c.data == nil {
		c.data = &Catalog{}
	}
	for i := range c.data.Merchants {
		if c.data.Merchants[i].ID == m.ID {
			c.data.Merchants[i] = m
			return
		}
	}
	c.data.Merchants = append(c.data.Merchants, m)
}

// clone 复制一份目录供序列化，避免与实时事件修正并发读写同一份数据。
func (c *catalogState) clone() *Catalog {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.data == nil {
		return nil
	}
	cp := *c.data
	cp.Merchants = append([]source.Merchant(nil), c.data.Merchants...)
	cp.Products = append([]source.Product(nil), c.data.Products...)
	return &cp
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
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	merchants, err := a.StockPing.Merchants(fctx)
	if err != nil {
		return err
	}
	products, err := a.StockPing.Products(fctx, nil)
	if err != nil {
		return err
	}
	// 配置文本统一拆成便于阅读的格式，目录、选择器、网页与推送共用。
	normalizeSpecs(products)
	prev := a.catalog.clone()
	// 交易所挂单不在 StockPing 里：开启交易所监控时把上一轮的挂单一起带进新目录。
	// 否则每次全量刷新都会清掉它们，下一轮交易所轮询又会把它们当成新上架重复记录。
	if a.Config().Stock.Exchange.Enabled && prev != nil {
		for _, p := range prev.Products {
			if p.Merchant == exchangeMerchant {
				products = append(products, p)
			}
		}
		for _, m := range prev.Merchants {
			if m.ID == exchangeMerchant {
				merchants = append(merchants, m)
			}
		}
	}
	cat := &Catalog{FetchedAt: time.Now(), Merchants: merchants, Products: products}
	data, err := json.Marshal(cat)
	if err != nil {
		return err
	}
	if err := a.Store.Set(ctx, catalogKey, string(data)); err != nil {
		return err
	}
	before := a.StockPingMerchants()
	a.catalog.set(cat)
	a.wakeStockScope(before)
	a.Log("info", "stock", fmt.Sprintf("目录已刷新：%d 个商家、%d 个产品", len(merchants), len(products)))
	a.recordNewProducts(ctx, prev, cat)
	a.recordPriceChanges(ctx, products)
	return nil
}

// persistCatalog 把当前目录写回数据库。快刷拿到的新套餐必须落盘：
// 否则重启后数据库里的目录没有它们，下一轮快刷会把同一批套餐再记一次“新上架”并重复推送。
func (a *App) persistCatalog(ctx context.Context) {
	cat := a.catalog.clone()
	if cat == nil {
		return
	}
	data, err := json.Marshal(cat)
	if err != nil {
		a.Log("error", "stock", "目录序列化失败："+err.Error())
		return
	}
	if err := a.Store.Set(ctx, catalogKey, string(data)); err != nil {
		a.Log("error", "stock", "目录缓存写入失败："+err.Error())
	}
}

// RefreshWatched 只拉取订阅涉及的商家（一次请求），用于更快发现新上架与改价。
// 与全量刷新共用一把锁：两者都会改目录，交错执行会让新上架被重复判定。
func (a *App) RefreshWatched(ctx context.Context, merchants []string) error {
	if len(merchants) == 0 {
		return nil
	}
	a.catalogMu.Lock()
	defer a.catalogMu.Unlock()
	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	products, err := a.StockPing.Products(fctx, merchants)
	if err != nil {
		return err
	}
	normalizeSpecs(products)
	prev := a.catalog.clone()
	added := addedProducts(prev, products)
	before := a.StockPingMerchants()
	a.catalog.merge(products)
	a.wakeStockScope(before)
	cfg := a.Config()
	a.recordNewListings(ctx, cfg, added)
	a.recordPriceChanges(ctx, products)
	if len(added) > 0 {
		a.persistCatalog(ctx)
	}
	return nil
}

// addedProducts 返回 products 里目录中还没有的套餐；prev 为空（还没拿到目录）时不算新增，
// 避免首次刷新把全部套餐当作新上架。
func addedProducts(prev *Catalog, products []source.Product) []source.Product {
	if prev == nil {
		return nil
	}
	old := make(map[string]bool, len(prev.Products))
	for _, p := range prev.Products {
		old[p.ID] = true
	}
	var out []source.Product
	for _, p := range products {
		if !old[p.ID] {
			out = append(out, p)
		}
	}
	return out
}

// insertLocalEvent 写入本地生成的事件（新上架 / 改价 / 新商家）并广播。
// wantPush 为真且配置了 MeoW 昵称时标记为待推送，返回是否进入了推送队列。
func (a *App) insertLocalEvent(ctx context.Context, cfg *config.Config, rec *store.StockEvent, wantPush bool) bool {
	if rec.TS.IsZero() {
		rec.TS = time.Now()
	}
	rec.PushStatus = store.PushNone
	if wantPush && cfg.Meow.Nickname != "" {
		rec.PushStatus = store.PushPending
	}
	if err := a.Store.InsertLocalStockEvent(ctx, rec); err != nil {
		a.Log("error", "stock", "记录目录变化失败："+err.Error())
		return false
	}
	a.Hub.Publish(Event{Kind: "stock", ID: rec.Seq})
	return rec.PushStatus == store.PushPending
}

// recordNewListings 新上架只匹配订阅覆盖的套餐；关闭新上架推送时仍记录历史。
func (a *App) recordNewListings(ctx context.Context, cfg *config.Config, added []source.Product) {
	pushes, n := 0, 0
	for _, p := range added {
		p.MerchantName = a.merchantNameOf(p)
		m := filter.MatchStock(source.StockEvent{Type: "new", Product: p}, cfg)
		if !m.Matched {
			continue
		}
		rec := &store.StockEvent{
			Type: "new", ProductID: p.ID, Merchant: p.Merchant, MerchantName: a.merchantNameOf(p),
			Line: p.Line, Name: p.Name, SpecText: p.SpecText, URL: p.URL, Price: p.PriceText(),
			StockQty: p.StockQty, InStock: p.InStock, Matched: true, MatchReason: m.Reason, Picked: m.Picked,
		}
		if a.insertLocalEvent(ctx, cfg, rec, m.Push) {
			pushes++
		}
		n++
	}
	if n > 0 {
		a.Log("info", "stock", fmt.Sprintf("发现新上架套餐 %d 个", n))
	}
	if pushes > 0 {
		a.requestPush(ctx)
	}
}

// recordNewProducts 处理全量目录刷新时的两类新增，都记入补货历史，需要推送的走补货推送队列
// （每个商家合并一条，失败后按补货事件的规则重试）：
//   - 新上架（type=new）：见 recordNewListings。
//   - 新商家（type=merchant）：目录里出现了之前没有的商家，按补货设置里的“有新商家时推送”。
//
// 首次获取目录（prev 为空）时不算新增。
func (a *App) recordNewProducts(ctx context.Context, prev, next *Catalog) {
	if prev == nil {
		return
	}
	cfg := a.Config()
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
	a.recordNewListings(ctx, cfg, addedProducts(prev, next.Products))

	// 新商家：不依赖订阅，按补货设置里的“有新商家时推送”决定是否推送；关闭时照样记录。
	pushes := 0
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
		rec := &store.StockEvent{
			Type: "merchant", ProductID: "merchant:" + m.ID, Merchant: m.ID, MerchantName: nameOf(m.ID, m.Name),
			Name: nameOf(m.ID, m.Name), SpecText: fmt.Sprintf("%d 款套餐，%d 款有货", count, inStock),
			InStock: inStock > 0, Matched: true, MatchReason: "新商家",
		}
		if a.insertLocalEvent(ctx, cfg, rec, cfg.Stock.Enabled && cfg.Stock.NotifyNewMerchants) {
			pushes++
		}
		a.Log("info", "stock", "发现新商家："+nameOf(m.ID, m.Name))
	}
	if pushes > 0 {
		a.requestPush(ctx)
	}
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

// runCatalog 按固定周期预取目录；有缓存且未过期时启动后不立即请求。
// 补货监控停用时也照常预取：订阅时要选商家和套餐，目录需要事先就绪。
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

// StockPingMerchants 合并显式订阅和关键词当前命中的商家。目录变化时重新计算，
// 只在范围改变时取消长轮询，继续沿用原有游标切换逻辑。
func (a *App) StockPingMerchants() []string {
	return a.stockPingMerchants(a.Config())
}

func (a *App) stockPingMerchants(cfg *config.Config) []string {
	if !cfg.Stock.Enabled {
		return nil
	}
	sub := cfg.Subscription
	ids := sub.MerchantIDs()
	if len(sub.Keywords) == 0 {
		return ids
	}
	a.catalog.mu.RLock()
	defer a.catalog.mu.RUnlock()
	cat := a.catalog.data
	if cat == nil {
		return ids
	}
	names := make(map[string]string, len(cat.Merchants))
	matched := map[string]bool{}
	for _, id := range ids {
		matched[id] = true
	}
	for _, m := range cat.Merchants {
		names[m.ID] = m.Name
		if !matched[m.ID] && filter.StockKeyword(source.Product{Merchant: m.ID, MerchantName: m.Name}, sub.Keywords) != "" {
			ids = append(ids, m.ID)
			matched[m.ID] = true
		}
	}
	for _, p := range cat.Products {
		if p.Merchant == "" || matched[p.Merchant] {
			continue
		}
		if p.MerchantName == "" {
			p.MerchantName = names[p.Merchant]
		}
		if filter.StockKeyword(p, sub.Keywords) != "" {
			ids = append(ids, p.Merchant)
			matched[p.Merchant] = true
		}
	}
	slices.Sort(ids)
	return ids
}

func (a *App) wakeStockScope(before []string) {
	if !slices.Equal(before, a.StockPingMerchants()) {
		a.Wake("stock")
		a.Wake("watched")
	}
}

// runWatched 按固定周期快刷关注商家（订阅涉及），用于更早发现新上架与改价。
// 没有订阅时完全不请求；补货监控停用时同样停止。
func (a *App) runWatched(ctx context.Context) {
	for {
		merchants := a.StockPingMerchants()
		if len(merchants) == 0 {
			if !a.sleep(ctx, "watched", time.Hour) {
				return
			}
			continue
		}
		if err := a.RefreshWatched(ctx, merchants); err != nil && ctx.Err() == nil {
			a.Log("error", "stock", "关注商家快刷失败："+err.Error())
		}
		if !a.sleep(ctx, "watched", watchedInterval) {
			return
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
	p.SpecText = displaySpecText(p.SpecText)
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

// MerchantNode 为订阅页里多级列表的一个商家节点：商家及其全部套餐（按名称排序）。
type MerchantNode struct {
	source.Merchant
	InStockNow int
	Items      []source.Product
}

// CatalogTree 返回按名称排序的商家与套餐，供管理订阅时选择。
// 数据来自定时预取并缓存在数据库里的目录，打开页面不请求上游。
func (a *App) CatalogTree() []MerchantNode {
	cat := a.CatalogSnapshot()
	var out []MerchantNode
	if cat == nil {
		return out
	}
	a.catalog.mu.RLock()
	byMerchant := map[string][]source.Product{}
	for _, p := range cat.Products {
		byMerchant[p.Merchant] = append(byMerchant[p.Merchant], p)
	}
	merchants := slices.Clone(cat.Merchants)
	a.catalog.mu.RUnlock()
	for _, m := range merchants {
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
	a.catalog.mu.RLock()
	defer a.catalog.mu.RUnlock()
	if cat := a.catalog.data; cat != nil {
		for _, m := range cat.Merchants {
			if m.ID == id {
				return m.Name
			}
		}
	}
	return id
}
