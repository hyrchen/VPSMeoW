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

	"github.com/hyrchen/VPSMeoW/internal/ai"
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
	cfg := s.App.Config()
	s.render(w, "dashboard", page{Title: "总览", Active: "dashboard", Data: map[string]any{
		"Counts": counts, "Items": items, "Stock": stock, "Statuses": s.App.Statuses(),
		"AIUsage": s.App.AIUsageToday(ctx), "Cfg": cfg, "NeedSetup": cfg.Meow.Nickname == "",
	}})
}

// ---- 信息流 ----

func parseItemQuery(r *http.Request) store.ItemQuery {
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	return store.ItemQuery{
		Source: q.Get("source"), View: q.Get("view"), Kind: q.Get("kind"),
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
	data["Kinds"] = ai.Kinds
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

// ---- 库存 ----

func (s *Server) stockPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := parseStockQuery(r)
	events, err := s.App.Store.ListStockEvents(ctx, q)
	if err != nil {
		s.fail(w, err)
		return
	}
	merchants, merr := s.App.StockPing.Merchants(ctx)
	sort.Slice(merchants, func(i, j int) bool { return merchants[i].Name < merchants[j].Name })
	data := stockData(events, q)
	data["Merchants"] = merchants
	if merr != nil {
		data["MerchantErr"] = merr.Error()
	}
	s.render(w, "stock", page{Title: "库存", Active: "stock", Data: data})
}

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
		w.Header().Set("HX-Replace-Url", "/stock?"+r.URL.RawQuery)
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

// productLimit 限制单次渲染行数，全量 2000+ 行时页面会明显变慢。
const productLimit = 300

// stockProducts 浏览 StockPing 全部产品（含售罄），用于查看库存与关注。
// 排序：已关注优先，其次有货 / 预订，再按商家与名称。
func (s *Server) stockProducts(w http.ResponseWriter, r *http.Request) {
	products, err := s.App.StockPing.AllProducts(r.Context())
	if err != nil {
		s.render(w, "flash", map[string]any{"OK": false, "Msg": err.Error()})
		return
	}
	merchant := r.URL.Query().Get("merchant")
	status := r.URL.Query().Get("status") // "" | in_stock | sold_out | watched
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	cfg := s.App.Config()
	watched := map[string]bool{}
	for _, id := range cfg.Stock.Watch {
		watched[id] = true
	}

	found := map[string]bool{}
	var out []source.Product
	for _, p := range products {
		found[p.ID] = true
		if merchant != "" && p.Merchant != merchant {
			continue
		}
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

	// 关注了但上游已不存在的产品（下架或 ID 变更），单独列出以便取消关注。
	var missing []string
	if status == "" || status == "watched" {
		for _, id := range cfg.Stock.Watch {
			if !found[id] {
				missing = append(missing, id)
			}
		}
	}
	matched := len(out)
	if len(out) > productLimit {
		out = out[:productLimit]
	}
	s.render(w, "stock-products", map[string]any{
		"Products": out, "Matched": matched, "Total": len(products), "Limit": productLimit,
		"Watch": cfg.Stock.Watch, "Missing": missing,
	})
}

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

// ---- 设置 ----

func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	merchants, err := s.App.StockPing.Merchants(r.Context())
	sort.Slice(merchants, func(i, j int) bool { return merchants[i].Name < merchants[j].Name })
	data := map[string]any{"Cfg": s.App.Config(), "Feeds": source.Feeds, "Merchants": merchants}
	if err != nil {
		data["MerchantErr"] = err.Error()
	}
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
		cfg.PushThreshold = pf("push_threshold")
	case "ai":
		cfg.AI.Enabled = checked(r, "enabled")
		cfg.AI.BaseURL = strings.TrimSpace(r.FormValue("base_url"))
		if key := strings.TrimSpace(r.FormValue("api_key")); key != "" {
			cfg.AI.APIKey = key // 留空表示不修改
		}
		cfg.AI.Model = strings.TrimSpace(r.FormValue("model"))
		cfg.AI.DailyLimit = pi("daily_limit")
		cfg.AI.TimeoutSec = pi("timeout_sec")
		cfg.AI.Focus = strings.TrimSpace(r.FormValue("focus"))
	case "stock":
		st := &cfg.Stock
		st.Enabled = checked(r, "enabled")
		st.Push = checked(r, "push")
		st.PushSoldout = checked(r, "push_soldout")
		st.Merchants = r.Form["merchants"]
		st.Keywords = splitLines(r.FormValue("keywords"))
		st.Blocked = splitLines(r.FormValue("blocked"))
		st.MinCPU = pf("min_cpu")
		st.MinRAMMB = pf("min_ram_gb") * 1024
		st.MinDiskGB = pf("min_disk_gb")
		st.MinPortMbps = pf("min_port_mbps")
		st.MinTrafficGB = pf("min_traffic_gb")
		st.Watch = splitRawLines(r.FormValue("watch"))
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
		f.Weight = pf("weight")
		f.UseAI = checked(r, "use_ai")
		f.DegradePush = checked(r, "degrade_push")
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
		"Statuses": s.App.Statuses(), "Logs": logs, "AIUsage": s.App.AIUsageToday(r.Context()), "Cfg": s.App.Config(),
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
