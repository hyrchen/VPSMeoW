package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/app"
	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// page 为整页模板的公共数据。Tab 为页面内的子页（rules / history / settings），
// User 为右上角用户胶囊显示的用户名。
type page struct {
	Title  string
	Active string
	Tab    string
	User   string
	Cfg    *config.Config
	Data   any
}

// renderPage 渲染整页，补齐用户名与配置。
func (s *Server) renderPage(w http.ResponseWriter, r *http.Request, name string, p page) {
	if cred, err := s.loadCredential(r.Context()); err == nil && cred != nil {
		p.User = cred.User
	}
	p.Cfg = s.App.Config()
	s.render(w, name, p)
}

func (s *Server) dayStart() time.Time {
	now := time.Now().In(app.CST)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, app.CST)
}

// ---- 总览 ----
//
// 只显示今日数据、各来源与接口状态、最新一条简报；运行日志用 docker logs 查看。

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	counts, err := s.App.Store.TodayCounts(ctx, s.dayStart())
	if err != nil {
		s.fail(w, err)
		return
	}
	digest, err := s.App.Store.LatestDigest(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	cfg := s.App.Config()
	s.renderPage(w, r, "dashboard", page{Title: "总览", Active: "dashboard", Data: map[string]any{
		"Counts": counts, "Statuses": s.App.Statuses(), "Digest": digest, "NextDigest": s.App.NextDigest(),
		"NeedSetup": cfg.Meow.Nickname == "",
	}})
}

// ---- 简报 ----

func (s *Server) digestsPage(w http.ResponseWriter, r *http.Request) {
	pg, size := pageOf(r)
	list, total, err := s.App.Store.ListDigests(r.Context(), pg, size)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := map[string]any{"Digests": list, "Pager": newPager(r, "/digests", pg, size, total), "NextDigest": s.App.NextDigest(), "AIReady": s.App.Config().AI.Ready(), "Manual": s.App.ManualOptions()}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Replace-Url", r.URL.RequestURI())
		s.render(w, "digest-list", data)
		return
	}
	s.renderPage(w, r, "digests", page{Title: "简报", Active: "digests", Tab: "history", Data: data})
}

// digestsDelete 删除选中的简报，或 all=1 时删除全部。简报不参与去重，直接删除。
func (s *Server) digestsDelete(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	n, err := s.App.Store.DeleteDigests(r.Context(), idsOf(r), r.FormValue("all") == "1")
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.deleted(w, n)
}

// deleted 返回删除结果，并让列表重新加载当前页（删除后页内条数与总数都变了）。
func (s *Server) deleted(w http.ResponseWriter, n int) {
	w.Header().Set("HX-Trigger", "history-changed")
	s.flash(w, true, fmt.Sprintf("已删除 %d 条", n))
}
func (s *Server) digestSettingsPage(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, r, "digest-settings", page{Title: "简报设置", Active: "digests", Tab: "settings",
		Data: map[string]any{"NextDigest": s.App.NextDigest(), "Focus": s.App.RuleFocus()}})
}

// digestOptions 从请求里读取素材选取方式：mode=schedule 为定时简报，否则为手动生成。
// 未填写的字段取设置里的值，因此设置页可以按“尚未保存”的值预览。
func (s *Server) digestOptions(r *http.Request) (app.DigestOptions, error) {
	o := s.App.ManualOptions()
	if r.FormValue("mode") == "schedule" {
		o = s.App.ScheduleOptions()
	}
	var errs []error
	opt := func(name string, def int) int {
		if strings.TrimSpace(r.FormValue(name)) == "" {
			return def
		}
		v, err := parseFloat(r, name)
		if err != nil {
			errs = append(errs, err)
		}
		return int(v)
	}
	hoursField := "manual_hours"
	if o.Trigger == "schedule" {
		hoursField = "max_hours"
	}
	o.Hours = opt(hoursField, o.Hours)
	o.MaxArticles = opt("max_articles", o.MaxArticles)
	o.MaxStocks = opt("max_stocks", o.MaxStocks)
	o.Push = checked(r, "push")
	if len(errs) > 0 {
		return o, errs[0]
	}
	return o, o.Validate()
}

// digestNow 立即生成一次汇总：按弹框里选的时间范围与条数，不影响定时简报的区间；
// 勾了“生成后推送”时生成完立即推到 MeoW。
func (s *Server) digestNow(w http.ResponseWriter, r *http.Request) {
	o, err := s.digestOptions(r)
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	o.Trigger = "manual"
	d, err := s.App.GenerateDigest(r.Context(), o)
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	if d == nil {
		s.flash(w, true, fmt.Sprintf("最近 %d 小时没有命中的内容", o.Hours))
		return
	}
	w.Header().Set("HX-Trigger", "history-changed")
	if !o.Push {
		s.flash(w, true, "已生成，未推送；需要时点卡片上的“推送”")
		return
	}
	if _, err := s.App.PushDigest(r.Context(), d.ID); err != nil {
		s.flash(w, false, "简报已生成，推送失败："+err.Error())
		return
	}
	s.flash(w, true, "已生成并推送到 MeoW")
}

// digestPush 手动推送或重新推送一份简报。
func (s *Server) digestPush(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	_, err = s.App.PushDigest(r.Context(), id)
	w.Header().Set("HX-Trigger", "history-changed") // 推送状态变了，刷新列表
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.flash(w, true, "已推送")
}

// digestMaterial 返回一份简报当时交给 AI 的素材原文。
func (s *Server) digestMaterial(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	text, ok, err := s.App.Store.DigestMaterial(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.render(w, "digest-material", map[string]any{"Text": text, "Empty": "这份简报没有保存素材。"})
}

// digestPreview 返回按选取方式此刻会交给 AI 的素材，不调用 AI。
func (s *Server) digestPreview(w http.ResponseWriter, r *http.Request) {
	o, err := s.digestOptions(r)
	if err != nil {
		s.render(w, "digest-material", map[string]any{"Error": err.Error()})
		return
	}
	p, err := s.App.PreviewMaterial(r.Context(), o)
	if err != nil {
		s.fail(w, err)
		return
	}
	empty := fmt.Sprintf("最近 %d 小时没有命中的内容。", o.Hours)
	if o.Trigger == "schedule" {
		empty = "上次定时简报以来还没有命中的内容，下次定时简报会跳过。"
	}
	s.render(w, "digest-material", map[string]any{"Text": p.Text, "Empty": empty, "Preview": p})
}

// ---- 文章 ----

func parseItemQuery(r *http.Request) store.ItemQuery {
	q := r.URL.Query()
	pg, size := pageOf(r)
	return store.ItemQuery{
		Source: q.Get("source"), View: q.Get("view"),
		Q: strings.TrimSpace(q.Get("q")), Page: pg, Limit: size,
	}
}

// itemsHistory 文章历史。筛选与翻页由 htmx 请求同一地址，只返回列表片段，
// 并通过 HX-Replace-Url 同步地址栏，刷新、后退和分享都能得到完整页面。
func (s *Server) itemsHistory(w http.ResponseWriter, r *http.Request) {
	q := parseItemQuery(r)
	items, total, err := s.App.Store.ListItems(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := map[string]any{"Items": items, "Query": q, "Pager": newPager(r, "/items/history", q.Page, q.Limit, total)}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Replace-Url", r.URL.RequestURI())
		s.render(w, "item-list", data)
		return
	}
	data["Feeds"] = source.Feeds
	s.renderPage(w, r, "items-history", page{Title: "文章历史", Active: "items", Tab: "history", Data: data})
}

// itemsDelete 从文章历史删除：选中的（id），或 scope=filter 时删除当前筛选条件下的全部。
// 只打删除标记，记录仍用于去重，到保存期限随过期清理一起删除。
func (s *Server) itemsDelete(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	var n int
	var err error
	if r.FormValue("scope") == "filter" {
		fr := &http.Request{URL: &url.URL{RawQuery: r.FormValue("query")}}
		n, err = s.App.Store.HideItemsMatching(r.Context(), parseItemQuery(fr))
	} else {
		n, err = s.App.Store.HideItems(r.Context(), idsOf(r))
	}
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.deleted(w, n)
}

// itemRow 返回单条片段，供 SSE 新事件插入。
func (s *Server) itemRow(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	it, err := s.App.Store.GetItem(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	if it == nil {
		http.NotFound(w, r)
		return
	}
	s.render(w, "item-card", it)
}

func (s *Server) itemRulesPage(w http.ResponseWriter, r *http.Request) {
	s.renderPage(w, r, "item-rules", page{Title: "文章规则", Active: "items", Tab: "rules", Data: map[string]any{"Feeds": source.Feeds}})
}

// itemRuleForm 新建（id 为 new）或编辑文章规则。
func (s *Server) itemRuleForm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rule := config.ItemRule{Enabled: true, Push: true, Match: config.Rules{Scope: "all"}}
	if id != "new" {
		cfg := s.App.Config()
		i, ok := cfg.ItemRule(id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		rule = cfg.ItemRules[i]
	}
	s.renderPage(w, r, "item-rule-form", page{Title: "文章规则", Active: "items", Tab: "rules", Data: map[string]any{
		"Rule": rule, "New": id == "new", "Feeds": source.Feeds, "NodeSeek": source.NodeSeekFeed,
	}})
}

func (s *Server) itemRuleSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	id := r.PathValue("id")
	rule := config.ItemRule{
		Name: strings.TrimSpace(r.FormValue("name")), Enabled: checked(r, "enabled"), Push: checked(r, "push"),
		Sources: r.Form["sources"], PassAll: checked(r, "pass_all"),
		Match: config.Rules{
			Scope: r.FormValue("scope"), Keywords: splitLines(r.FormValue("keywords")), Regex: splitRawLines(r.FormValue("regex")),
			Authors: splitLines(r.FormValue("authors")), PushCategories: r.Form["push_categories"], Categories: r.Form["categories"],
			Blocked: splitLines(r.FormValue("blocked")), Groups: parseGroups(r.FormValue("groups")),
		},
	}
	if rule.Match.Scope == "" {
		rule.Match.Scope = "all"
	}
	if !rule.PassAll && !rule.Match.HasPositive() {
		s.flash(w, false, "未勾选“全部接收”时至少需要一个条件")
		return
	}
	// 名称留空，或仍是按旧来源自动生成的名称（用户没改过）时，按新的来源重新命名；自己起的名字保持不变。
	// 与补货规则保持一致：表单会把自动生成的旧名称带回，不能当成用户自定义的名称。
	if id != "new" {
		cfg := s.App.Config()
		if i, ok := cfg.ItemRule(id); ok && rule.Name == defaultItemRuleName(cfg.ItemRules[i]) {
			rule.Name = ""
		}
	}
	if rule.Name == "" {
		rule.Name = defaultItemRuleName(rule)
	}
	_, err := s.App.UpdateConfig(r.Context(), func(c *config.Config) error {
		if id == "new" {
			rule.ID = config.NewRuleID()
			c.ItemRules = append(c.ItemRules, rule)
			return nil
		}
		i, ok := c.ItemRule(id)
		if !ok {
			return errNoRule
		}
		rule.ID = id
		c.ItemRules[i] = rule
		return nil
	})
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.App.Log("info", "web", "已保存文章规则："+rule.Name)
	redirect(w, r, "/items")
}

// defaultItemRuleName 文章规则名称留空时的默认名：“来源 + 规则”，没选来源时为“全部来源规则”。
func defaultItemRuleName(r config.ItemRule) string {
	src := "全部来源"
	if len(r.Sources) > 0 {
		names := make([]string, 0, len(r.Sources))
		for _, id := range r.Sources {
			for _, f := range source.Feeds {
				if f.ID == id {
					names = append(names, f.Name)
				}
			}
		}
		if len(names) > 0 {
			src = strings.Join(names, "、")
		}
	}
	if r.PassAll {
		return src + " 全部文章"
	}
	return src + " 规则"
}

// ---- 补货 ----
//
// 页面数据全部来自本地：目录每 30 分钟预取一次并缓存，历史来自本地事件库，打开页面不请求 StockPing。

func (s *Server) stockRulesPage(w http.ResponseWriter, r *http.Request) {
	cfg := s.App.Config()
	data := map[string]any{"Listening": cfg.StockPingMerchants()}
	if cfg.Stock.Exchange.Enabled {
		for _, status := range s.App.Statuses() {
			if status.ID == "exchange" {
				data["Exchange"] = status
				data["ExchangeRule"] = slices.Contains(cfg.EventMerchants(), config.ExchangeMerchant)
				break
			}
		}
	}
	if cat := s.App.CatalogSnapshot(); cat != nil {
		data["FetchedAt"] = cat.FetchedAt
	}
	s.renderPage(w, r, "stock-rules", page{Title: "补货规则", Active: "stock", Tab: "rules", Data: data})
}

// stockRuleForm 新建（id 为 new）或编辑补货规则。选择器为商家 → 套餐两级列表，数据来自预取的目录。
func (s *Server) stockRuleForm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	rule := config.StockRule{Enabled: true, PushNew: true} // 新建规则默认推送新上架
	if id != "new" {
		cfg := s.App.Config()
		i, ok := cfg.StockRule(id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		rule = cfg.StockRules[i]
	}
	tree := s.App.CatalogTree()
	// 规则里选了、但目录里已找不到的套餐（下架或改了 ID），单独列出，方便取消。
	known := map[string]bool{}
	for _, m := range tree {
		for _, p := range m.Items {
			known[p.ID] = true
		}
	}
	var missing []string
	picked := []string{}
	for _, p := range rule.Products {
		if known[p] {
			picked = append(picked, p)
		} else {
			missing = append(missing, p)
		}
	}
	// 套餐列表不在页面里渲染（两千多款、HTML 近 2MB），由前端从 /stock/catalog 取 JSON 按需展开；
	// Picked 为目录里仍存在的已选套餐，交给前端维护选择状态。
	pickedJSON, _ := json.Marshal(picked)
	data := map[string]any{"Rule": rule, "New": id == "new", "Tree": tree, "Missing": missing, "Picked": string(pickedJSON)}
	if cat := s.App.CatalogSnapshot(); cat != nil {
		data["FetchedAt"] = cat.FetchedAt
	}
	s.renderPage(w, r, "stock-rule-form", page{Title: "补货规则", Active: "stock", Tab: "rules", Data: data})
}

// stockCatalog 以紧凑 JSON 返回全部套餐，供补货规则编辑页按需渲染。
// 格式：{"商家ID": [[ID, 名称, 产品线, 配置, 价格, 状态, 有货(0/1)], ...]}，套餐按名称排序。
// 有货状态会随实时事件变化，不做缓存；响应经 gzip 后约百 KB。
func (s *Server) stockCatalog(w http.ResponseWriter, r *http.Request) {
	out := map[string][][]any{}
	for _, m := range s.App.CatalogTree() {
		rows := make([][]any, 0, len(m.Items))
		for _, p := range m.Items {
			in := 0
			if p.InStock {
				in = 1
			}
			rows = append(rows, []any{p.ID, p.Name, lineLabel(p.Line), app.Oneline(p.SpecText), p.PriceText(), p.Status, in})
		}
		out[m.ID] = rows
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		s.App.Log("error", "web", "输出套餐目录失败："+err.Error())
	}
}

func (s *Server) stockRuleSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	id := r.PathValue("id")
	merchants := r.Form["merchants"]
	// 整家选中的商家，单独勾选的套餐已被覆盖，不再重复保存。
	var products []string
	for _, p := range r.Form["products"] {
		if !slices.Contains(merchants, config.ProductMerchant(p)) && !slices.Contains(products, p) {
			products = append(products, p)
		}
	}
	rule := config.StockRule{
		Name: strings.TrimSpace(r.FormValue("name")), Enabled: checked(r, "enabled"), PushSoldout: checked(r, "push_soldout"),
		PushNew: checked(r, "push_new"), PushPrice: checked(r, "push_price"),
		Merchants: slices.Compact(merchants), Products: products,
	}
	if len(rule.Merchants)+len(rule.Products) == 0 {
		s.flash(w, false, "至少要选一个商家或套餐")
		return
	}
	// 名称留空，或仍是按旧选择自动生成的名称（用户没改过）时，按新的选择重新命名；自己起的名字保持不变。
	if id != "new" {
		cfg := s.App.Config()
		if i, ok := cfg.StockRule(id); ok && rule.Name == s.defaultStockRuleName(cfg.StockRules[i]) {
			rule.Name = ""
		}
	}
	if rule.Name == "" {
		rule.Name = s.defaultStockRuleName(rule)
	}
	_, err := s.App.UpdateConfig(r.Context(), func(c *config.Config) error {
		if id == "new" {
			rule.ID = config.NewRuleID()
			c.StockRules = append(c.StockRules, rule)
			return nil
		}
		i, ok := c.StockRule(id)
		if !ok {
			return errNoRule
		}
		rule.ID = id
		c.StockRules[i] = rule
		return nil
	})
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.App.Log("info", "web", "已保存补货规则："+rule.Name)
	redirect(w, r, "/stock")
}

// defaultStockRuleName 用户没填名称时按所选内容起名，如“DMIT 整家”“DMIT 3 款”“DMIT、BWH 整家”。
func (s *Server) defaultStockRuleName(r config.StockRule) string {
	switch {
	case len(r.Merchants) == 0 && len(r.Products) == 0:
		return "未选择内容"
	case len(r.Merchants) == 1 && len(r.Products) == 0:
		return s.App.MerchantName(r.Merchants[0]) + " 整家"
	case len(r.Merchants) <= 3 && len(r.Products) == 0:
		names := make([]string, len(r.Merchants))
		for i, m := range r.Merchants {
			names[i] = s.App.MerchantName(m)
		}
		return strings.Join(names, "、") + " 整家"
	case len(r.Merchants) == 0 && len(r.Products) > 0:
		m := config.ProductMerchant(r.Products[0])
		same := !slices.ContainsFunc(r.Products, func(p string) bool { return config.ProductMerchant(p) != m })
		if same {
			return fmt.Sprintf("%s %d 款", s.App.MerchantName(m), len(r.Products))
		}
	case len(r.Products) == 0:
		return fmt.Sprintf("%d 家商家整家", len(r.Merchants))
	}
	if len(r.Merchants) == 0 {
		return fmt.Sprintf("%d 款套餐", len(r.Products))
	}
	return fmt.Sprintf("%d 家商家、%d 款套餐", len(r.Merchants), len(r.Products))
}

// stockRefresh 手动刷新目录（两次上游请求）。
func (s *Server) stockRefresh(w http.ResponseWriter, r *http.Request) {
	if err := s.App.RefreshCatalog(r.Context()); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	w.Header().Set("HX-Refresh", "true")
	s.flash(w, true, "已刷新")
}

const stockPageSize = 50

func parseStockQuery(r *http.Request) store.StockQuery {
	q := r.URL.Query()
	pg, size := pageOf(r)
	return store.StockQuery{
		View: q.Get("view"), Merchant: q.Get("merchant"), Type: q.Get("type"),
		Q: strings.TrimSpace(q.Get("q")), Page: pg, Limit: size,
	}
}

// stockHistory 补货历史：默认只看已推送的，可切换到未推送、规则外或全部，按商家、类型、关键词筛选。
func (s *Server) stockHistory(w http.ResponseWriter, r *http.Request) {
	q := parseStockQuery(r)
	events, total, err := s.App.Store.ListStockEvents(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := map[string]any{"Events": events, "Query": q, "Pager": newPager(r, "/stock/history", q.Page, q.Limit, total)}
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Replace-Url", r.URL.RequestURI())
		s.render(w, "stock-list", data)
		return
	}
	merchants, err := s.App.Store.StockMerchants(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	data["Merchants"] = merchants
	s.renderPage(w, r, "stock-history", page{Title: "补货历史", Active: "stock", Tab: "history", Data: data})
}

// stockDelete 从补货历史删除：选中的（id 为事件序号），或 scope=filter 时删除当前筛选条件下的全部。
// 只打删除标记，记录仍用于冷却判断，到保存期限随过期清理一起删除。
func (s *Server) stockDelete(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	var n int
	var err error
	if r.FormValue("scope") == "filter" {
		fr := &http.Request{URL: &url.URL{RawQuery: r.FormValue("query")}}
		n, err = s.App.Store.HideStockEventsMatching(r.Context(), parseStockQuery(fr))
	} else {
		n, err = s.App.Store.HideStockEvents(r.Context(), idsOf(r))
	}
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.deleted(w, n)
}

// ---- 规则开关与删除（文章、补货共用） ----

var errNoRule = errors.New("规则不存在，可能已被删除")

// ruleToggle 启用 / 停用一条规则，返回更新后的开关。
func (s *Server) ruleToggle(w http.ResponseWriter, r *http.Request) {
	kind, id := r.PathValue("kind"), r.PathValue("id")
	var on bool
	_, err := s.App.UpdateConfig(r.Context(), func(c *config.Config) error {
		switch kind {
		case "item":
			i, ok := c.ItemRule(id)
			if !ok {
				return errNoRule
			}
			c.ItemRules[i].Enabled = !c.ItemRules[i].Enabled
			on = c.ItemRules[i].Enabled
		case "stock":
			i, ok := c.StockRule(id)
			if !ok {
				return errNoRule
			}
			c.StockRules[i].Enabled = !c.StockRules[i].Enabled
			on = c.StockRules[i].Enabled
		default:
			return errNoRule
		}
		return nil
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	s.render(w, "rule-toggle", map[string]any{"Kind": kind, "ID": id, "On": on})
}

func (s *Server) ruleDelete(w http.ResponseWriter, r *http.Request) {
	kind, id := r.PathValue("kind"), r.PathValue("id")
	_, err := s.App.UpdateConfig(r.Context(), func(c *config.Config) error {
		switch kind {
		case "item":
			i, ok := c.ItemRule(id)
			if !ok {
				return errNoRule
			}
			c.ItemRules = slices.Delete(c.ItemRules, i, i+1)
		case "stock":
			i, ok := c.StockRule(id)
			if !ok {
				return errNoRule
			}
			c.StockRules = slices.Delete(c.StockRules, i, i+1)
		default:
			return errNoRule
		}
		return nil
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusOK) // htmx 用空响应替换掉该行
}

// ---- 表单工具 ----

func splitLines(v string) []string {
	var out []string
	for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
		// 每行一个条目；关键词类允许用英文逗号分隔多个。
		for _, part := range strings.Split(line, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// splitRawLines 每行一个条目，不按逗号拆分（用于正则）。
func splitRawLines(v string) []string {
	var out []string
	for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if p := strings.TrimSpace(line); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseGroups 解析组合词：每行一组，组内用 + 连接。
func parseGroups(v string) [][]string {
	var out [][]string
	for _, line := range splitRawLines(v) {
		var g []string
		for _, p := range strings.Split(line, "+") {
			if p = strings.TrimSpace(p); p != "" {
				g = append(g, p)
			}
		}
		if len(g) > 0 {
			out = append(out, g)
		}
	}
	return out
}

func parseFloat(r *http.Request, name string) (float64, error) {
	v := strings.TrimSpace(r.FormValue(name))
	if v == "" {
		return 0, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s 不是有效数字", name)
	}
	return f, nil
}

func checked(r *http.Request, name string) bool { return r.FormValue(name) == "on" }

// ---- 设置分区（简报设置页、推送设置弹框、来源设置、补货设置） ----

// errUnknownSection 表示设置分区不存在，返回 404。
var errUnknownSection = errors.New("未知的设置分区")

func (s *Server) settingsSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	section := r.PathValue("section")
	// 在锁内基于最新配置应用表单，避免与规则开关等并发修改互相覆盖。
	_, err := s.App.UpdateConfig(r.Context(), func(cfg *config.Config) error { return applySettings(cfg, section, r) })
	if errors.Is(err, errUnknownSection) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.App.Log("info", "web", "已保存设置："+section)
	if section == "digest" {
		if next := s.App.NextDigest(); !next.IsZero() {
			s.flash(w, true, "已保存，下次生成 "+next.In(app.CST).Format("01-02 15:04"))
			return
		}
	}
	s.flash(w, true, "已保存")
}

// applySettings 把某个设置分区的表单写入 cfg，返回第一个表单错误。
func applySettings(cfg *config.Config, section string, r *http.Request) error {
	var errs []error
	pi := func(name string) int {
		v, err := parseFloat(r, name)
		if err != nil {
			errs = append(errs, err)
		}
		return int(v)
	}

	switch section {
	case "general":
		cfg.Meow.Nickname = strings.TrimSpace(r.FormValue("nickname"))
		cfg.Meow.ShowLink = checked(r, "show_link")
		cfg.Meow.NotifyErrors = checked(r, "notify_errors")
		cfg.Meow.NotifyStartup = checked(r, "notify_startup")
		cfg.Meow.HealthHours = pi("health_hours")
	case "ai":
		cfg.AI.Enabled = checked(r, "enabled")
		baseURL := strings.TrimRight(strings.TrimSpace(r.FormValue("base_url")), "/")
		key := strings.TrimSpace(r.FormValue("api_key"))
		// 已保存的 Key 只发往保存时的接口地址：改地址必须重新填写 Key，
		// 防止把地址改成他人服务器后点“测试连接”把旧 Key 发过去。
		if key == "" && cfg.AI.APIKey != "" && baseURL != strings.TrimRight(cfg.AI.BaseURL, "/") {
			errs = append(errs, fmt.Errorf("修改接口地址后需要重新填写 API Key"))
		}
		cfg.AI.BaseURL = baseURL
		if key != "" {
			cfg.AI.APIKey = key // 留空表示不修改
		}
		cfg.AI.Model = strings.TrimSpace(r.FormValue("model"))
		cfg.AI.TimeoutSec = pi("timeout_sec")
	case "digest":
		var times []string
		for _, t := range strings.FieldsFunc(r.FormValue("times"), func(r rune) bool { return r == ',' || r == '，' || r == ' ' || r == '\n' || r == '\r' }) {
			if m, err := config.ParseClock(t); err != nil {
				errs = append(errs, err)
			} else {
				times = append(times, fmt.Sprintf("%02d:%02d", m/60, m%60))
			}
		}
		slices.Sort(times)
		cfg.Digest.Times = slices.Compact(times)
		cfg.Digest.Enabled = checked(r, "enabled")
		if cfg.Digest.Enabled && len(cfg.Digest.Times) == 0 {
			errs = append(errs, fmt.Errorf("启用定时简报时至少需要一个生成时间"))
		}
		cfg.Digest.Push = checked(r, "push")
		cfg.Digest.KeepDays = pi("keep_days")
		cfg.Digest.Prompt = strings.TrimSpace(r.FormValue("prompt"))
		if cfg.Digest.Prompt == "" {
			cfg.Digest.Prompt = config.DefaultDigestPrompt // 清空即恢复默认
		}
	case "digest_material":
		cfg.Digest.MaxArticles = pi("max_articles")
		cfg.Digest.MaxStocks = pi("max_stocks")
		cfg.Digest.MaxHours = pi("max_hours")
		cfg.Digest.ManualHours = pi("manual_hours")
	case "stock":
		cfg.Stock.Enabled = checked(r, "enabled")
		cfg.Stock.NotifyNewMerchants = checked(r, "notify_new_merchants")
		cfg.Stock.CooldownMin = pi("cooldown_min")
		cfg.Stock.StaleMin = pi("stale_min")
		cfg.Stock.KeepDays = pi("keep_days")
		cfg.Stock.Exchange.Enabled = checked(r, "exchange_enabled")
		// 令牌和 AI Key 一样不回显到页面：留空表示保持已保存的令牌不变。
		if t := strings.TrimSpace(r.FormValue("exchange_token")); t != "" {
			cfg.Stock.Exchange.Token = t
		}
		if r.Form.Has("exchange_interval") {
			cfg.Stock.Exchange.IntervalSec = pi("exchange_interval")
		}
	case "feeds":
		// 三个来源的开关与轮询间隔放在同一张表单里。
		for _, id := range config.FeedIDs {
			f := cfg.Feeds[id]
			f.Enabled = checked(r, id+"_enabled")
			f.IntervalSec = pi(id + "_interval")
			cfg.Feeds[id] = f
		}
		cfg.ItemKeepDays = pi("keep_days")
	default:
		return errUnknownSection
	}
	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

func (s *Server) testPush(w http.ResponseWriter, r *http.Request) {
	if err := s.App.TestPush(r.Context()); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.flash(w, true, "测试推送已发送，请查看 MeoW")
}

func (s *Server) testAI(w http.ResponseWriter, r *http.Request) {
	cfg := s.App.Config().AI
	if cfg.BaseURL == "" || cfg.APIKey == "" || cfg.Model == "" {
		s.flash(w, false, "请先填写并保存接口地址、API Key 和模型")
		return
	}
	start := time.Now()
	if err := s.App.AI.Ping(r.Context(), cfg); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.flash(w, true, fmt.Sprintf("AI 接口正常（%d ms）", time.Since(start).Milliseconds()))
}

func (s *Server) runNow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// 补货事件的轮询完全由启用的补货规则驱动，没有规则时触发只是空转，直接说明原因。
	if id == "stock" {
		cfg := s.App.Config()
		if !cfg.Stock.Enabled {
			s.flash(w, false, "补货监控已关闭，先在「补货」页打开总开关")
			return
		}
		if len(cfg.EventMerchants()) == 0 {
			s.flash(w, false, "还没有启用的补货规则，先到「补货」页新建一条")
			return
		}
	}
	if id == "exchange" {
		cfg := s.App.Config()
		if !cfg.Stock.Exchange.Enabled {
			s.flash(w, false, "交易所监控未开启，先在「补货」页的补货设置里打开")
			return
		}
		if strings.TrimSpace(cfg.Stock.Exchange.Token) == "" {
			s.flash(w, false, "还没有填写 DataWave_token")
			return
		}
	}
	s.App.Wake(id)
	s.flash(w, true, "已触发")
}

// statusRows 返回总览页接口状态表的行，来源状态变化时由前端局部刷新。
func (s *Server) statusRows(w http.ResponseWriter, r *http.Request) {
	s.render(w, "status-rows", map[string]any{"Statuses": s.App.Statuses(), "Cfg": s.App.Config()})
}

// ---- SSE ----

func (s *Server) sse(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "不支持流式响应", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no") // 关闭 Nginx 缓冲
	ch, unsub := s.App.Hub.Subscribe()
	defer unsub()
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
		case e := <-ch:
			// data 为纯 ID，前端按 ID 拉取片段。
			fmt.Fprintf(w, "event: %s\ndata: %d\n\n", e.Kind, e.ID)
		}
		flusher.Flush()
	}
}
