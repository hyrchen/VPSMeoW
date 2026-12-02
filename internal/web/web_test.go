package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/app"
	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 模板在运行时才解析，这里提前捕获语法错误和未定义的函数。
func TestTemplatesParse(t *testing.T) {
	s, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dashboard", "digests", "digest-settings", "digest-list", "item-rules", "item-rule-form", "items-history",
		"item-list", "stock-rules", "stock-rule-form", "stock-history", "stock-list", "rule-toggle", "dialogs", "status-rows", "pager", "bulk-bar"} {
		if s.tmpl.Lookup(name) == nil {
			t.Errorf("缺少模板 %s", name)
		}
	}
}

// testSession 建一个带商家目录的服务并登录，返回 GET / POST 辅助函数。
func testSession(t *testing.T) (*Server, func(path string) string, func(path string, form url.Values) *httptest.ResponseRecorder) {
	t.Helper()
	amt := 12.5
	cat, _ := json.Marshal(app.Catalog{FetchedAt: time.Now(),
		Merchants: []source.Merchant{{ID: "dmit", Name: "DMIT", Products: 2}, {ID: "bwh", Name: "BandwagonHost", Products: 1}},
		Products: []source.Product{
			{ID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX.Pro", InStock: true, SpecText: "2C2G", Price: &source.Price{Amount: &amt, Text: "$12.5/月"}},
			{ID: "dmit:2", Merchant: "dmit", MerchantName: "DMIT", Name: "HKG.Lite", Status: "sold_out"},
			{ID: "bwh:9", Merchant: "bwh", MerchantName: "BandwagonHost", Name: "THE PLAN", Status: "sold_out"},
		},
	})
	s := newTestServer(t, func(st *store.Store) { st.Set(context.Background(), "stock_catalog", string(cat)) })
	h := s.Handler()
	s.saveCredential(context.Background(), "admin", "secret")
	cookies := post(h, "/login", url.Values{"username": {"admin"}, "password": {"secret"}}).Result().Cookies()
	get := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, w.Code)
		}
		return w.Body.String()
	}
	// htmx 表单请求：带 HX-Request，便于服务端返回 HX-Redirect。
	hx := func(path string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.RemoteAddr = "203.0.113.7:5555"
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	return s, get, hx
}

// 逐页渲染，捕获模板执行期的错误（字段名写错、函数参数不对等，解析阶段发现不了）。
func TestPagesRender(t *testing.T) {
	s, get, _ := testSession(t)
	ctx := context.Background()
	now := time.Now()
	s.App.Store.InsertDigest(ctx, &store.Digest{CreatedAt: now, PeriodStart: now.Add(-time.Hour), PeriodEnd: now, ItemCount: 3, Content: "最新简报正文", Trigger: "schedule", PushStatus: store.PushPending, Material: "素材原文XYZ", Model: "deepseek-chat", PromptTokens: 900, CompletionTokens: 100})
	s.App.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 1, Type: "restock", TS: now, ProductID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX.Pro", Price: "$12.5/月", Matched: true, MatchReason: "DMIT 整家", PushStatus: store.PushSent})
	s.App.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 2, Type: "soldout", TS: now, ProductID: "dmit:2", Merchant: "dmit", MerchantName: "DMIT", Name: "HKG.Lite", Matched: true, MatchReason: "DMIT 整家（售罄不推送）", PushStatus: store.PushNone})
	s.App.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 3, Type: "price", TS: now, ProductID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX.Pro", Price: "$9.9/月", OldPrice: "$12.5/月", Matched: false, MatchReason: "DMIT 整家（价格变动不推送）", PushStatus: store.PushNone})
	s.App.UpdateConfig(ctx, func(c *config.Config) error {
		c.StockRules = []config.StockRule{{ID: "s1", Name: "DMIT 整家", Enabled: true, Merchants: []string{"dmit"}}, {ID: "s2", Name: "老套餐", Enabled: false, Products: []string{"gone:9"}}}
		// 默认配置不预置文章规则，这里建一条用于渲染列表与规则表单。
		c.ItemRules = []config.ItemRule{{ID: "ir1", Name: "NodeSeek 补货与优惠", Enabled: true, Sources: []string{config.NodeSeek}, Push: true,
			Match: config.Rules{Scope: "all", Keywords: []string{"补货"}}}}
		return nil
	})

	dash := get("/")
	for _, want := range []string{"接口状态", "NodeSeek", "AI 接口", "最新简报正文", "待重试", "user-menu", "dlg-account", "github.com/hyrchen/VPSMeoW", "theme-switch", `id="status-rows"`} {
		if !strings.Contains(dash, want) {
			t.Errorf("总览缺少 %q", want)
		}
	}
	for _, gone := range []string{`href="/settings"`, `href="/status"`, "最新命中", "live-dot"} {
		if strings.Contains(dash, gone) {
			t.Errorf("总览不应再包含 %q", gone)
		}
	}
	if d := get("/digests"); !strings.Contains(d, "最新简报正文") || !strings.Contains(d, "立即生成") || !strings.Contains(d, "deepseek-chat · 1000 tokens") || !strings.Contains(d, "查看素材") {
		t.Error("简报历史页缺内容")
	}
	if m := get("/digests/1/material"); !strings.Contains(m, "素材原文XYZ") || strings.Contains(m, "<html") {
		t.Errorf("素材片段错误: %.200s", m)
	}
	if p := get("/digests/preview?mode=schedule"); !strings.Contains(p, "下次定时简报会跳过") {
		t.Errorf("无素材时预览应提示: %.200s", p)
	}
	if p := get("/digests/preview?mode=manual&manual_hours=6"); !strings.Contains(p, "最近 6 小时没有命中的内容") {
		t.Errorf("手动预览应按所选范围: %.200s", p)
	}
	if p := get("/digests/preview?max_articles=0&max_stocks=0"); !strings.Contains(p, "不能都为 0") {
		t.Errorf("非法上限应提示: %.200s", p)
	}
	if d := get("/digests"); !strings.Contains(d, `id="dlg-digest-now"`) || !strings.Contains(d, `name="manual_hours" min="1" max="168" value="24"`) {
		t.Error("简报页应有立即生成弹框，默认 24 小时")
	}
	if d := get("/digests/settings"); !strings.Contains(d, `/settings/digest_material`) || !strings.Contains(d, `name="max_stocks"`) {
		t.Error("设置页应有素材选取")
	}
	if rows := get("/status/rows"); !strings.HasPrefix(strings.TrimSpace(rows), `<tbody id="status-rows"`) || !strings.Contains(rows, "StockPing") || strings.Contains(rows, "<html") {
		t.Errorf("接口状态片段错误: %.200s", rows)
	}
	if d := get("/digests/settings"); !strings.Contains(d, "API Key") || !strings.Contains(d, "提示词") {
		t.Error("简报设置页应包含 AI 接口与生成设置")
	}
	// 提示词下方要能看见按订阅规则自动追加的侧重。
	if d := get("/digests/settings"); !strings.Contains(d, "生成时会追加的「用户关注侧重」") || !strings.Contains(d, "[重点] NodeSeek 补货与优惠") {
		t.Errorf("简报设置页应预览关注侧重: %.300s", d)
	}
	if r := get("/items"); !strings.Contains(r, "NodeSeek 补货与优惠") || !strings.Contains(r, "来源设置") {
		t.Error("文章规则页应列出已建规则和来源设置")
	}
	get("/items/history")
	get("/items/rules/new")
	get("/items/rules/ir1")
	if r := get("/stock"); !strings.Contains(r, "DMIT 整家") || !strings.Contains(r, "补货设置") || strings.Contains(r, "mcard") {
		t.Error("补货规则页应列出规则与补货设置，不再有商家卡片墙")
	} else if !strings.Contains(r, "监控 DataWave 交易所") || !strings.Contains(r, `name="exchange_token"`) {
		t.Error("补货设置里应有交易所监控的开关与令牌输入")
	}
	form := get("/stock/rules/s2")
	for _, want := range []string{"BandwagonHost", "gone:9", "目录里已找不到", `data-catalog="/stock/catalog"`} {
		if !strings.Contains(form, want) {
			t.Errorf("补货规则表单缺少 %q", want)
		}
	}
	if strings.Contains(form, "LAX.Pro") {
		t.Error("套餐列表应由前端按需渲染，不应出现在页面里")
	}
	// 套餐目录 JSON：按商家分组，字段顺序固定。
	var catalog map[string][][]any
	if err := json.Unmarshal([]byte(get("/stock/catalog")), &catalog); err != nil {
		t.Fatalf("套餐目录不是合法 JSON: %v", err)
	}
	if rows := catalog["dmit"]; len(rows) != 2 || rows[1][1] != "LAX.Pro" || rows[1][4] != "$12.5/月" || rows[1][6] != float64(1) {
		t.Errorf("套餐目录内容错误: %v", catalog["dmit"])
	}
	hist := get("/stock/history")
	if !strings.Contains(hist, "LAX.Pro") || strings.Contains(hist, "HKG.Lite") {
		t.Error("补货历史默认只显示已推送的")
	}
	// 未推送：规则涉及但没推出去的（HKG.Lite 售罄不推送），不含已推送的 LAX.Pro。
	if u := get("/stock/history?view=unpushed"); !strings.Contains(u, "HKG.Lite") || strings.Contains(u, "LAX.Pro") {
		t.Error("view=unpushed 应只显示未推送的 HKG.Lite")
	}
	if all := get("/stock/history?view=all&type=soldout"); !strings.Contains(all, "HKG.Lite") || strings.Contains(all, "LAX.Pro") {
		t.Error("筛选全部事件里的售罄应只显示 HKG.Lite")
	}
	// 改价记录：类型徽章、旧价 → 新价与幅度，筛选下拉里也有这一项。
	if price := get("/stock/history?view=all&type=price"); !strings.Contains(price, "价格变动") || !strings.Contains(price, "$12.5/月 → $9.9/月（-21%）") {
		t.Errorf("改价记录展示错误: %.400s", price)
	}
	if all := get("/stock/history?view=all"); !strings.Contains(all, `value="price"`) {
		t.Error("补货历史的类型筛选应包含价格变动")
	}
	if m := get("/stock/history?merchant=bwh&view=all"); strings.Contains(m, "LAX.Pro") {
		t.Error("按商家筛选无效")
	}
}

// 补货轮询由启用的补货规则驱动：没有规则时不请求事件接口，界面要说明原因而不是显示"收到 0 条事件"。
func TestStockIdleWithoutRules(t *testing.T) {
	_, get, hx := testSession(t)
	if dash := get("/"); !strings.Contains(dash, "未配置启用的补货规则，暂不轮询") || strings.Contains(dash, "本次运行收到 0 条事件") {
		t.Error("没有补货规则时状态表应说明暂不轮询")
	}
	if w := hx("/actions/run/stock", url.Values{}); !strings.Contains(w.Body.String(), `data-flash="error"`) {
		t.Errorf("没有补货规则时立即运行应提示原因，得到 %.200s", w.Body.String())
	}
}

func TestStockRuleCRUD(t *testing.T) {
	s, get, hx := testSession(t)
	// 新建：勾了 DMIT 整家，又单独勾了 dmit:1（应去重）和 bwh:9；名称留空自动命名。
	if !strings.Contains(get("/stock/rules/new"), `name="push_new" checked`) {
		t.Error("新建补货规则时“新上架也推送”默认应开启")
	}
	w := hx("/stock/rules/new", url.Values{"enabled": {"on"}, "push_new": {"on"}, "merchants": {"dmit"}, "products": {"dmit:1", "bwh:9"}})
	if w.Header().Get("HX-Redirect") != "/stock" {
		t.Fatalf("保存后应跳回规则列表: %d %s", w.Code, w.Body.String())
	}
	rules := s.App.Config().StockRules
	if !rules[0].PushNew {
		t.Error("应保存“新上架也推送”")
	}
	if len(rules) != 1 || len(rules[0].Merchants) != 1 || len(rules[0].Products) != 1 || rules[0].Products[0] != "bwh:9" {
		t.Fatalf("整家已覆盖的套餐不应重复保存: %+v", rules)
	}
	if rules[0].Name != "1 家商家、1 款套餐" {
		t.Errorf("自动命名 = %q", rules[0].Name)
	}
	if got := s.App.Config().EventMerchants(); len(got) != 2 {
		t.Errorf("监听商家 = %v", got)
	}
	id := rules[0].ID

	// 清空名称保存：按选择自动命名，返回跳转而不是错误。
	if w := hx("/stock/rules/"+id, url.Values{"enabled": {"on"}, "name": {""}, "merchants": {"dmit", "bwh"}}); w.Header().Get("HX-Redirect") != "/stock" {
		t.Fatalf("清空名称应能保存: %d %s", w.Code, w.Body.String())
	}
	if r := s.App.Config().StockRules[0]; r.Name != "DMIT、BandwagonHost 整家" {
		t.Errorf("多家整家自动命名 = %q", r.Name)
	}

	// 编辑：只选两款 DMIT 套餐。
	hx("/stock/rules/"+id, url.Values{"enabled": {"on"}, "products": {"dmit:1", "dmit:2"}})
	if r := s.App.Config().StockRules[0]; r.Name != "DMIT 2 款" || len(r.Merchants) != 0 {
		t.Errorf("编辑后 = %+v", r)
	}
	// 表单带回的仍是自动生成的旧名称：按新选择重新命名。
	hx("/stock/rules/"+id, url.Values{"enabled": {"on"}, "name": {"DMIT 2 款"}, "merchants": {"dmit"}})
	if r := s.App.Config().StockRules[0]; r.Name != "DMIT 整家" {
		t.Errorf("自动名称应随选择更新，得到 %q", r.Name)
	}
	// 自己起的名称：改选择后保持不变。
	hx("/stock/rules/"+id, url.Values{"enabled": {"on"}, "name": {"我的 DMIT"}, "merchants": {"dmit"}})
	hx("/stock/rules/"+id, url.Values{"enabled": {"on"}, "name": {"我的 DMIT"}, "merchants": {"dmit", "bwh"}})
	if r := s.App.Config().StockRules[0]; r.Name != "我的 DMIT" {
		t.Errorf("自定义名称不应被覆盖，得到 %q", r.Name)
	}
	// 什么都不选：拒绝保存。
	if w := hx("/stock/rules/"+id, url.Values{"name": {"空"}}); !strings.Contains(w.Body.String(), "至少要选") {
		t.Errorf("空规则应拒绝: %s", w.Body.String())
	}
	// 开关与删除。
	if w := hx("/rules/stock/"+id+"/toggle", nil); !strings.Contains(w.Body.String(), "toggle") || s.App.Config().StockRules[0].Enabled {
		t.Error("开关应停用规则")
	}
	if len(s.App.Config().EventMerchants()) != 0 {
		t.Error("停用后不应再监听")
	}
	hx("/rules/stock/"+id+"/delete", nil)
	if len(s.App.Config().StockRules) != 0 {
		t.Error("删除失败")
	}
	if w := hx("/rules/stock/nope/toggle", nil); w.Code != http.StatusNotFound {
		t.Errorf("不存在的规则应 404，得到 %d", w.Code)
	}
}

func TestItemRuleSave(t *testing.T) {
	s, _, hx := testSession(t)
	w := hx("/items/rules/new", url.Values{"name": {"黑五"}, "enabled": {"on"}, "sources": {"nodeseek", "gwvps"},
		"scope": {"title"}, "keywords": {"黑五, 促销"}, "groups": {"家+人"}, "blocked": {"求购"}})
	if w.Header().Get("HX-Redirect") != "/items" {
		t.Fatalf("保存失败: %s", w.Body.String())
	}
	rules := s.App.Config().ItemRules
	r := rules[len(rules)-1]
	if r.Name != "黑五" || r.Push || len(r.Sources) != 2 || r.Match.Scope != "title" || len(r.Match.Keywords) != 2 ||
		len(r.Match.Groups) != 1 || r.Match.Groups[0][1] != "人" || r.Match.Blocked[0] != "求购" {
		t.Errorf("规则字段错误: %+v", r)
	}
	if w := hx("/items/rules/new", url.Values{"name": {"空"}}); !strings.Contains(w.Body.String(), "至少需要一个条件") {
		t.Errorf("没有条件的规则应拒绝: %s", w.Body.String())
	}
	// 名称留空：按来源自动命名；编辑时清空名称同样自动命名，不报错。
	if w := hx("/items/rules/new", url.Values{"enabled": {"on"}, "sources": {"nodeseek"}, "keywords": {"测试"}}); w.Header().Get("HX-Redirect") != "/items" {
		t.Fatalf("名称留空应能保存: %s", w.Body.String())
	}
	rules = s.App.Config().ItemRules
	r = rules[len(rules)-1]
	if r.Name != "NodeSeek 规则" {
		t.Errorf("文章规则自动命名 = %q", r.Name)
	}
	if w := hx("/items/rules/"+r.ID, url.Values{"enabled": {"on"}, "pass_all": {"on"}}); w.Header().Get("HX-Redirect") != "/items" {
		t.Fatalf("编辑时清空名称应能保存: %s", w.Body.String())
	}
	if got := s.App.Config().ItemRules[len(rules)-1].Name; got != "全部来源 全部文章" {
		t.Errorf("清空名称后自动命名 = %q", got)
	}
	// 表单带回的仍是自动生成的旧名称：改来源后按新来源重新命名。
	if w := hx("/items/rules/"+r.ID, url.Values{"enabled": {"on"}, "name": {"全部来源 全部文章"}, "pass_all": {"on"}, "sources": {"gwvps"}}); w.Header().Get("HX-Redirect") != "/items" {
		t.Fatalf("编辑规则失败: %s", w.Body.String())
	}
	if got := s.App.Config().ItemRules[len(rules)-1].Name; got != "国外VPS测评 全部文章" {
		t.Errorf("自动名称应随来源更新，得到 %q", got)
	}
	// 自己起的名称：改来源后保持不变。
	hx("/items/rules/"+r.ID, url.Values{"enabled": {"on"}, "name": {"我的规则"}, "pass_all": {"on"}, "sources": {"gwvps"}})
	hx("/items/rules/"+r.ID, url.Values{"enabled": {"on"}, "name": {"我的规则"}, "pass_all": {"on"}, "sources": {"nodeseek", "meowblog"}})
	if got := s.App.Config().ItemRules[len(rules)-1].Name; got != "我的规则" {
		t.Errorf("自定义名称不应被覆盖，得到 %q", got)
	}
	// 来源设置。
	hx("/settings/feeds", url.Values{"nodeseek_enabled": {"on"}, "nodeseek_interval": {"30"}, "meowblog_interval": {"600"}, "gwvps_interval": {"900"}})
	c := s.App.Config()
	if !c.Feeds["nodeseek"].Enabled || c.Feeds["nodeseek"].IntervalSec != 30 || c.Feeds["meowblog"].Enabled {
		t.Errorf("来源设置未生效: %+v", c.Feeds)
	}
}

func TestChangePasswordRequiresCurrent(t *testing.T) {
	s, _, hx := testSession(t)
	form := url.Values{"username": {"root"}, "current": {"wrong"}, "password": {"n3w"}, "password2": {"n3w"}}
	if w := hx("/actions/password", form); !strings.Contains(w.Body.String(), "当前密码不正确") {
		t.Fatalf("当前密码错误应拒绝: %s", w.Body.String())
	}
	form.Set("current", "secret")
	form.Set("password2", "different")
	if w := hx("/actions/password", form); !strings.Contains(w.Body.String(), "不一致") {
		t.Fatalf("两次密码不一致应拒绝: %s", w.Body.String())
	}
	form.Set("password2", "n3w")
	if w := hx("/actions/password", form); !strings.Contains(w.Body.String(), `data-flash="success"`) {
		t.Fatalf("应修改成功: %s", w.Body.String())
	}
	if c, _ := s.loadCredential(context.Background()); c.User != "root" {
		t.Errorf("用户名未更新: %s", c.User)
	}
}

// 历史分页、删除接口与保存天数设置。
func TestHistoryPagingDeleteAndKeepDays(t *testing.T) {
	s, get, hx := testSession(t)
	ctx := context.Background()
	now := time.Now()
	for i := range 25 {
		s.App.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: int64(i + 1), Type: "restock", TS: now.Add(time.Duration(i) * time.Second),
			ProductID: fmt.Sprint("dmit:", i), Merchant: "dmit", MerchantName: "DMIT", Name: fmt.Sprintf("P%02d", i), Matched: true, PushStatus: store.PushSent})
	}
	p1 := get("/stock/history")
	if !strings.Contains(p1, "共 25 条") || !strings.Contains(p1, "P24") || strings.Contains(p1, "P04") {
		t.Fatalf("第 1 页应为最新 20 条并显示总数")
	}
	if p2 := get("/stock/history?page=2"); !strings.Contains(p2, "P04") || strings.Contains(p2, "P05") {
		t.Error("第 2 页应为剩下的 5 条")
	}
	if p := get("/stock/history?size=50"); !strings.Contains(p, "P00") {
		t.Error("每页 50 条应显示全部")
	}
	// 单条、多选删除
	if w := hx("/stock/delete", url.Values{"id": {"25"}}); !strings.Contains(w.Body.String(), "已删除 1 条") || w.Header().Get("HX-Trigger") != "history-changed" {
		t.Errorf("单条删除: %s %v", w.Body.String(), w.Header())
	}
	hx("/stock/delete", url.Values{"id": {"24", "23"}})
	if p := get("/stock/history"); !strings.Contains(p, "共 22 条") || strings.Contains(p, "P24") {
		t.Error("多选删除后应剩 22 条")
	}
	// 删除筛选结果：只删搜索命中的
	if w := hx("/stock/delete", url.Values{"scope": {"filter"}, "query": {"q=P1"}}); !strings.Contains(w.Body.String(), "已删除 10 条") {
		t.Errorf("按筛选删除: %s", w.Body.String())
	}
	if p := get("/stock/history?size=50"); !strings.Contains(p, "共 12 条") {
		t.Error("按筛选删除后应剩 12 条")
	}
	// 保存天数：三处设置分别保存，非法值拒绝
	hx("/settings/feeds", url.Values{"nodeseek_interval": {"10"}, "meowblog_interval": {"600"}, "gwvps_interval": {"900"}, "keep_days": {"0"}})
	hx("/settings/stock", url.Values{"enabled": {"on"}, "keep_days": {"14"}})
	if w := hx("/settings/stock", url.Values{"keep_days": {"999"}}); !strings.Contains(w.Body.String(), "保存天数") {
		t.Errorf("超出范围应拒绝: %s", w.Body.String())
	}
	// 交易所监控与补货共用补货设置：启用时必须有令牌，令牌与间隔一起保存。
	if w := hx("/settings/stock", url.Values{"enabled": {"on"}, "keep_days": {"14"}, "exchange_enabled": {"on"}}); !strings.Contains(w.Body.String(), "DataWave_token") {
		t.Errorf("启用交易所但没填令牌应提示: %s", w.Body.String())
	}
	hx("/settings/stock", url.Values{"enabled": {"on"}, "keep_days": {"14"}, "exchange_enabled": {"on"}, "exchange_token": {"tok"}, "exchange_interval": {"300"}})
	if c := s.App.Config(); !c.Stock.Exchange.Enabled || c.Stock.Exchange.Token != "tok" || c.Stock.Exchange.IntervalSec != 300 {
		t.Errorf("交易所设置未保存: %+v", c.Stock.Exchange)
	}
	c := s.App.Config()
	if c.ItemKeepDays != 0 || c.Stock.KeepDays != 14 {
		t.Errorf("保存天数 = %d %d", c.ItemKeepDays, c.Stock.KeepDays)
	}
	if !strings.Contains(get("/items/history"), "永久保存") || !strings.Contains(get("/stock/history"), "保留 14 天") {
		t.Error("页面说明应反映保存天数")
	}
}

// 简报正文按纯文本转义后再加链接与小节标签，模型输出里的 HTML 不能生效。
func TestDigestHTML(t *testing.T) {
	got := string(digestHTML("【值得买】\n<script>x</script> https://a.com/p?q=1&r=2）"))
	for _, want := range []string{`<strong class="font-semibold">【值得买】</strong>`, "&lt;script&gt;", `href="https://a.com/p?q=1&amp;r=2"`} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "<script>") || strings.Contains(got, "）\"") {
		t.Errorf("转义或链接边界错误:\n%s", got)
	}
}

// 多行配置在补货历史表格里压成一行显示，价格与产品线仍接在后面。
func TestStockHistoryFlattensSpecText(t *testing.T) {
	s, get, _ := testSession(t)
	ctx := context.Background()
	s.App.Store.InsertStockEvent(ctx, &store.StockEvent{
		Seq: 10, Type: "new", TS: time.Now(), ProductID: "dw:1", Merchant: "dw", MerchantName: "DataWave 交易所",
		Name: "US BF-A", Line: "美国 A1", Price: "¥468", InStock: true, Matched: true, MatchReason: "交易所", PushStatus: store.PushSent,
		SpecText: "1C / 1G / 20GB · 1000Mbps / 666GB/月\n续费 ¥39.00/月 · 到期 11-29\n已用 0.86GB · 卖家 bolian4",
	})
	want := "1C / 1G / 20GB · 1000Mbps / 666GB/月 · 续费 ¥39.00/月 · 到期 11-29 · 已用 0.86GB · 卖家 bolian4 · ¥468 · 美国 A1"
	if page := get("/stock/history?view=all"); !strings.Contains(page, want) {
		t.Errorf("补货历史应把多行配置压成一行: %q", want)
	}
}

// 立即生成时勾了"推送到 MeoW"，生成完直接推送并如实汇报结果。
func TestDigestNowPush(t *testing.T) {
	s, _, hx := testSession(t)
	ctx := context.Background()
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"model":"m-1","choices":[{"message":{"content":"今日无好价"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	}))
	defer aiSrv.Close()
	var pushed int
	meowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pushed++
		w.Write([]byte(`{"status":200,"msg":"ok"}`))
	}))
	defer meowSrv.Close()

	s.App.Meow.Base = meowSrv.URL
	cfg := s.App.Config().Clone()
	cfg.AI = config.AI{Enabled: true, BaseURL: aiSrv.URL, APIKey: "k", Model: "m", TimeoutSec: 10}
	cfg.Meow.Nickname = "tester"
	if err := s.App.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-5 * time.Second) // 汇总截止到上一整秒，留出余量
	if _, err := s.App.Store.InsertItem(ctx, &store.Item{Source: config.GWVPS, GUID: "push-1", Title: "DMIT 补货",
		Link: "https://x/1", Published: now, Fetched: now, Status: store.StatusMatched, PushStatus: store.PushNone}); err != nil {
		t.Fatal(err)
	}

	body := url.Values{"mode": {"manual"}, "manual_hours": {"24"}, "max_articles": {"10"}, "max_stocks": {"0"}, "push": {"on"}}
	if w := hx("/digests/now", body); !strings.Contains(w.Body.String(), "已生成并推送到 MeoW") {
		t.Fatalf("勾选推送后应直接推送: %s", w.Body.String())
	}
	if pushed != 1 {
		t.Errorf("应推送一次，实际 %d", pushed)
	}

	// 不勾选时仍然只生成、不推送。
	body.Del("push")
	if w := hx("/digests/now", body); !strings.Contains(w.Body.String(), "已生成，未推送") {
		t.Fatalf("不勾选推送时不应推送: %s", w.Body.String())
	}
	if pushed != 1 {
		t.Errorf("不勾选时不应再推送，实际 %d", pushed)
	}
}
