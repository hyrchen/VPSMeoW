package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/app"
	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

type page struct {
	Title  string
	Active string
	Data   any
}

func (s *Server) dayStart() time.Time {
	now := time.Now().In(app.CST)
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, app.CST)
}

// ---- 总览 ----

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	counts, err := s.App.Store.TodayCounts(ctx, s.dayStart())
	if err != nil {
		s.fail(w, err)
		return
	}
	items, err := s.App.Store.ListItems(ctx, store.ItemQuery{View: "matched", Limit: 15})
	if err != nil {
		s.fail(w, err)
		return
	}
	stock, err := s.recentStock(ctx)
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
	s.render(w, "dashboard", page{Title: "总览", Active: "dashboard", Data: map[string]any{
		"Counts": counts, "Items": items, "Stock": stock, "Statuses": s.App.Statuses(),
		"Digest": digest, "NextDigest": s.App.NextDigest(), "Cfg": cfg, "NeedSetup": cfg.Meow.Nickname == "",
	}})
}

// ---- 汇总 ----

func (s *Server) digestsPage(w http.ResponseWriter, r *http.Request) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	list, err := s.App.Store.ListDigests(r.Context(), before, 20)
	if err != nil {
		s.fail(w, err)
		return
	}
	var next int64
	if len(list) == 20 {
		next = list[len(list)-1].ID
	}
	data := map[string]any{"Digests": list, "Next": next, "Cfg": s.App.Config(), "NextDigest": s.App.NextDigest()}
	if before > 0 {
		s.render(w, "digest-rows", data)
		return
	}
	s.render(w, "digests", page{Title: "简报", Active: "digests", Data: data})
}

// digestNow 立即生成一次汇总。
func (s *Server) digestNow(w http.ResponseWriter, r *http.Request) {
	d, err := s.App.GenerateDigest(r.Context(), "manual")
	if err != nil {
		s.flash(w, false, err.Error())
		return
	}
	if d == nil {
		s.flash(w, true, "上次汇总以来没有新内容")
		return
	}
	w.Header().Set("HX-Refresh", "true")
	s.flash(w, true, "已生成")
}

// ---- 信息流 ----

func parseItemQuery(r *http.Request) store.ItemQuery {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	return store.ItemQuery{
		Source: q.Get("source"), View: q.Get("view"),
		Q: strings.TrimSpace(q.Get("q")), Before: before, Limit: 30,
	}
}

func (s *Server) itemsData(ctx context.Context, q store.ItemQuery) (map[string]any, error) {
	items, err := s.App.Store.ListItems(ctx, q)
	if err != nil {
		return nil, err
	}
	var next int64
	if len(items) == q.Limit {
		next = items[len(items)-1].ID
	}
	return map[string]any{"Items": items, "Next": next, "Query": q}, nil
}

func (s *Server) itemsPage(w http.ResponseWriter, r *http.Request) {
	q := parseItemQuery(r)
	data, err := s.itemsData(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	data["Feeds"] = source.Feeds
	s.render(w, "items", page{Title: "信息流", Active: "items", Data: data})
}

// itemsList 返回列表片段（筛选、翻页由 htmx 请求）。
// 筛选后通过 HX-Replace-Url 把地址栏换成完整页面地址，刷新、后退和分享都能得到完整页面。
func (s *Server) itemsList(w http.ResponseWriter, r *http.Request) {
	q := parseItemQuery(r)
	if r.Header.Get("HX-Request") != "true" {
		http.Redirect(w, r, "/items?"+r.URL.RawQuery, http.StatusSeeOther)
		return
	}
	data, err := s.itemsData(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	if q.Before > 0 {
		s.render(w, "item-rows", data)
		return
	}
	w.Header().Set("HX-Replace-Url", "/items?"+r.URL.RawQuery)
	s.render(w, "item-list", data)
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

// ---- 库存（补货监控） ----
//
// 页面数据全部来自本地目录（低频刷新）和本地事件库，打开页面不会请求 StockPing。

// stockPage 商家卡片墙。
func (s *Server) stockPage(w http.ResponseWriter, r *http.Request) {
	cat := s.App.CatalogSnapshot()
	views := s.App.MerchantViews()
	cfg := s.App.Config()
	var subscribed, others []app.MerchantView
	for _, v := range views {
		if v.Subscribed {
			subscribed = append(subscribed, v)
		} else {
			others = append(others, v)
		}
	}
	data := map[string]any{
		"Subscribed": subscribed, "Others": others, "Cfg": cfg,
		"WatchCount": len(cfg.Stock.Watch), "Listening": cfg.Stock.EventMerchants(),
	}
	if cat != nil {
		data["FetchedAt"] = cat.FetchedAt
	}
	s.render(w, "stock", page{Title: "补货", Active: "stock", Data: data})
}

// stockSubscribe 订阅 / 取消订阅商家全店，返回更新后的卡片。
func (s *Server) stockSubscribe(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		http.Error(w, "缺少商家 ID", http.StatusBadRequest)
		return
	}
	cfg := s.App.Config().Clone()
	on := !slices.Contains(cfg.Stock.Subscribed, id)
	if on {
		cfg.Stock.Subscribed = append(cfg.Stock.Subscribed, id)
	} else {
		cfg.Stock.Subscribed = slices.DeleteFunc(cfg.Stock.Subscribed, func(x string) bool { return x == id })
	}
	if err := s.App.SaveConfig(r.Context(), cfg); err != nil {
		s.fail(w, err)
		return
	}
	s.App.Log("info", "stock", fmt.Sprintf("%s订阅 %s", map[bool]string{true: "", false: "取消"}[on], s.App.MerchantName(id)))
	if r.FormValue("view") == "button" {
		s.render(w, "subscribe-btn", map[string]any{"ID": id, "On": on, "Large": true})
		return
	}
	for _, v := range s.App.MerchantViews() {
		if v.ID == id {
			s.render(w, "merchant-card", v)
			return
		}
	}
	http.NotFound(w, r)
}

// productFilter 按状态与关键词筛选产品。
func productFilter(products []source.Product, status, q string, watched map[string]bool) []source.Product {
	q = strings.ToLower(strings.TrimSpace(q))
	var out []source.Product
	for _, p := range products {
		switch status {
		case "in_stock":
			if !p.InStock {
				continue
			}
		case "sold_out":
			if p.InStock {
				continue
			}
		case "watched":
			if !watched[p.ID] {
				continue
			}
		}
		if q != "" && !strings.Contains(strings.ToLower(p.MerchantName+" "+p.Line+" "+p.Name+" "+p.SpecText+" "+p.ID), q) {
			continue
		}
		out = append(out, p)
	}
	// 已关注优先，其次有货，最后售罄；同级按名称。
	rank := func(p source.Product) int {
		switch {
		case watched[p.ID]:
			return 0
		case p.InStock:
			return 1
		default:
			return 2
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := rank(out[i]), rank(out[j]); ri != rj {
			return ri < rj
		}
		if out[i].MerchantName != out[j].MerchantName {
			return out[i].MerchantName < out[j].MerchantName
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (s *Server) watchedSet() map[string]bool {
	m := map[string]bool{}
	for _, id := range s.App.Config().Stock.Watch {
		m[id] = true
	}
	return m
}

// merchantPage 商家详情：全部产品，可逐个关注。
func (s *Server) merchantPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var view *app.MerchantView
	for _, v := range s.App.MerchantViews() {
		if v.ID == id {
			view = &v
			break
		}
	}
	if view == nil {
		http.NotFound(w, r)
		return
	}
	q := r.URL.Query()
	products := productFilter(s.App.Products(id), q.Get("status"), q.Get("q"), s.watchedSet())
	events, err := s.App.Store.ListStockEvents(r.Context(), store.StockQuery{Merchant: id, Limit: 30})
	if err != nil {
		s.fail(w, err)
		return
	}
	data := map[string]any{
		"M": view, "Products": products, "Status": q.Get("status"), "Q": q.Get("q"),
		"Groups": store.GroupStock(events, groupWindow), "Watch": s.App.Config().Stock.Watch,
	}
	if r.Header.Get("HX-Request") == "true" && r.URL.Query().Has("status") {
		s.render(w, "product-table", data)
		return
	}
	s.render(w, "merchant", page{Title: view.Name, Active: "stock", Data: data})
}

// watchPage 我的关注：所有单独关注的产品与当前状态。
func (s *Server) watchPage(w http.ResponseWriter, r *http.Request) {
	cfg := s.App.Config()
	var products []source.Product
	var missing []string
	for _, id := range cfg.Stock.Watch {
		if p, ok := s.App.Product(id); ok {
			products = append(products, p)
		} else {
			missing = append(missing, id)
		}
	}
	products = productFilter(products, "", "", s.watchedSet())
	s.render(w, "watch", page{Title: "我的关注", Active: "stock", Data: map[string]any{
		"Products": products, "Missing": missing, "HasCatalog": s.App.CatalogSnapshot() != nil,
	}})
}

// stockWatch 关注 / 取消关注单个产品。
func (s *Server) stockWatch(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.FormValue("id"))
	if id == "" {
		http.Error(w, "缺少产品 ID", http.StatusBadRequest)
		return
	}
	cfg := s.App.Config().Clone()
	watching := slices.Contains(cfg.Stock.Watch, id)
	if watching {
		cfg.Stock.Watch = slices.DeleteFunc(cfg.Stock.Watch, func(x string) bool { return x == id })
	} else {
		cfg.Stock.Watch = append(cfg.Stock.Watch, id)
	}
	if err := s.App.SaveConfig(r.Context(), cfg); err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "watch-btn", map[string]any{"ID": id, "Watching": !watching})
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

// ---- 补货记录 ----

// groupWindow：同一商家相邻事件间隔不超过该值时折叠为一组。
const groupWindow = 10 * time.Minute

// stockPageSize 按事件条数分页；一组恰好跨页时会拆成两段，影响很小。
const stockPageSize = 150

func stockData(events []*store.StockEvent, q store.StockQuery) map[string]any {
	return map[string]any{"Groups": store.GroupStock(events, groupWindow), "Query": q, "Next": nextSeq(events, q.Limit)}
}

func parseStockQuery(r *http.Request) store.StockQuery {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	return store.StockQuery{
		Merchant: q.Get("merchant"), Type: q.Get("type"), Matched: q.Get("matched") == "1",
		Q: strings.TrimSpace(q.Get("q")), Before: before, Limit: stockPageSize,
	}
}

func nextSeq(events []*store.StockEvent, limit int) int64 {
	if len(events) == limit {
		return events[len(events)-1].Seq
	}
	return 0
}

// eventsPage 补货记录：订阅与关注范围内收到的全部事件。
func (s *Server) eventsPage(w http.ResponseWriter, r *http.Request) {
	q := parseStockQuery(r)
	events, err := s.App.Store.ListStockEvents(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := stockData(events, q)
	data["Merchants"] = s.App.MerchantViews()
	s.render(w, "events", page{Title: "补货记录", Active: "stock", Data: data})
}

func (s *Server) stockEvents(w http.ResponseWriter, r *http.Request) {
	q := parseStockQuery(r)
	events, err := s.App.Store.ListStockEvents(r.Context(), q)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := stockData(events, q)
	if q.Before > 0 {
		s.render(w, "stock-rows", data)
		return
	}
	// 筛选时同步地址栏（实时刷新请求带 refresh=1，不改地址）。
	if r.URL.Query().Get("refresh") == "" {
		w.Header().Set("HX-Replace-Url", "/stock/history?"+r.URL.RawQuery)
	}
	s.render(w, "stock-table", data)
}

// recentStock 为总览取最近命中的补货并折叠，最多 8 组。
func (s *Server) recentStock(ctx context.Context) ([]*store.StockGroup, error) {
	events, err := s.App.Store.ListStockEvents(ctx, store.StockQuery{Type: "restock", Matched: true, Limit: 200})
	if err != nil {
		return nil, err
	}
	groups := store.GroupStock(events, groupWindow)
	return groups[:min(len(groups), 8)], nil
}

func (s *Server) stockRecent(w http.ResponseWriter, r *http.Request) {
	groups, err := s.recentStock(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "dash-stock", groups)
}

// ---- 设置 ----

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{"Cfg": s.App.Config(), "Feeds": source.Feeds}
	if cred, err := s.loadCredential(r.Context()); err == nil && cred != nil {
		data["Username"] = cred.User
	}
	s.render(w, "settings", page{Title: "设置", Active: "settings", Data: data})
}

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

// splitRawLines 每行一个条目，不按逗号拆分（用于正则、产品 ID）。
func splitRawLines(v string) []string {
	var out []string
	for _, line := range strings.FieldsFunc(v, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if p := strings.TrimSpace(line); p != "" {
			out = append(out, p)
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

func parseInt(r *http.Request, name string) (int, error) {
	f, err := parseFloat(r, name)
	return int(f), err
}

func checked(r *http.Request, name string) bool { return r.FormValue(name) == "on" }

func (s *Server) settingsSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	cfg := s.App.Config().Clone()
	var errs []error
	pf := func(name string) float64 {
		v, err := parseFloat(r, name)
		if err != nil {
			errs = append(errs, err)
		}
		return v
	}
	pi := func(name string) int { return int(pf(name)) }

	section := r.PathValue("section")
	switch section {
	case "general":
		cfg.Meow.Nickname = strings.TrimSpace(r.FormValue("nickname"))
		cfg.Meow.ShowLink = checked(r, "show_link")
		cfg.Meow.NotifyErrors = checked(r, "notify_errors")
		cfg.Meow.NotifyStartup = checked(r, "notify_startup")
		cfg.Meow.HealthHours = pi("health_hours")
	case "ai":
		cfg.AI.Enabled = checked(r, "enabled")
		cfg.AI.BaseURL = strings.TrimSpace(r.FormValue("base_url"))
		if key := strings.TrimSpace(r.FormValue("api_key")); key != "" {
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
		cfg.Digest.MaxItems = pi("max_items")
		cfg.Digest.Prompt = strings.TrimSpace(r.FormValue("prompt"))
		if cfg.Digest.Prompt == "" {
			cfg.Digest.Prompt = config.DefaultDigestPrompt // 清空即恢复默认
		}
	case "stock":
		// 订阅与关注在补货页操作，这里只保存开关和时效参数。
		st := &cfg.Stock
		st.Enabled = checked(r, "enabled")
		st.PushSoldout = checked(r, "push_soldout")
		st.CooldownMin = pi("cooldown_min")
		st.StaleMin = pi("stale_min")
	default:
		if !slices.Contains(config.FeedIDs, section) {
			http.NotFound(w, r)
			return
		}
		f := cfg.Feeds[section]
		f.Enabled = checked(r, "enabled")
		f.IntervalSec = pi("interval_sec")
		f.Push = checked(r, "push")
		f.PassAll = checked(r, "pass_all")
		f.Rules = config.Rules{
			Scope:          r.FormValue("scope"),
			Keywords:       splitLines(r.FormValue("keywords")),
			Regex:          splitRawLines(r.FormValue("regex")),
			Authors:        splitLines(r.FormValue("authors")),
			PushCategories: r.Form["push_categories"],
			Categories:     r.Form["categories"],
			Blocked:        splitLines(r.FormValue("blocked")),
		}
		for _, line := range splitRawLines(r.FormValue("groups")) {
			var g []string
			for _, p := range strings.Split(line, "+") {
				if p = strings.TrimSpace(p); p != "" {
					g = append(g, p)
				}
			}
			if len(g) > 0 {
				f.Rules.Groups = append(f.Rules.Groups, g)
			}
		}
		if f.Rules.Scope == "" {
			f.Rules.Scope = "all"
		}
		if !f.PassAll && !f.Rules.HasPositive() {
			errs = append(errs, fmt.Errorf("未勾选“全部接收”时至少需要一条正向规则"))
		}
		cfg.Feeds[section] = f
	}
	if len(errs) > 0 {
		s.flash(w, false, errs[0].Error())
		return
	}
	if err := s.App.SaveConfig(r.Context(), cfg); err != nil {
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
	s.App.Wake(r.PathValue("id"))
	s.flash(w, true, "已触发")
}

// ---- 状态 ----

func (s *Server) statusPage(w http.ResponseWriter, r *http.Request) {
	logs, err := s.App.Store.RecentLogs(r.Context(), 200)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "status", page{Title: "运行状态", Active: "status", Data: map[string]any{
		"Statuses": s.App.Statuses(), "Logs": logs, "Cfg": s.App.Config(),
	}})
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
			// data 为纯 ID，前端用 hx-get 拉取片段；htmx SSE 扩展按事件名分发。
			fmt.Fprintf(w, "event: %s\ndata: %d\n\n", e.Kind, e.ID)
		}
		flusher.Flush()
	}
}
