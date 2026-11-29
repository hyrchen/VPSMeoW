package web

import (
	"context"
	"encoding/json"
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
	for _, name := range []string{"stock", "merchant", "merchant-card", "product-table", "settings", "dashboard", "digest-rows", "items"} {
		if s.tmpl.Lookup(name) == nil {
			t.Errorf("缺少模板 %s", name)
		}
	}
}

// 登录后逐页渲染，捕获模板执行期的错误（字段名写错、函数参数不对等，解析阶段发现不了）。
func TestPagesRender(t *testing.T) {
	now := time.Now()
	amt := 12.5
	cat, _ := json.Marshal(app.Catalog{FetchedAt: now,
		Merchants: []source.Merchant{{ID: "dmit", Name: "DMIT", Products: 1}},
		Products:  []source.Product{{ID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX.Pro", InStock: true, Price: &source.Price{Amount: &amt, Text: "$12.5/月"}}},
	})
	s := newTestServer(t, func(st *store.Store) { st.Set(context.Background(), "stock_catalog", string(cat)) })
	h := s.Handler()
	ctx := context.Background()
	s.saveCredential(ctx, "admin", "secret")
	cookies := post(h, "/login", url.Values{"username": {"admin"}, "password": {"secret"}}).Result().Cookies()

	// 准备数据：一份待重试推送的简报，一个在目录里的关注和一个已下架的关注。
	s.App.Store.InsertDigest(ctx, &store.Digest{CreatedAt: now, PeriodStart: now.Add(-time.Hour), PeriodEnd: now, ItemCount: 3, Content: "简报正文", Trigger: "schedule", PushStatus: store.PushPending})
	s.App.UpdateConfig(ctx, func(c *config.Config) error { c.Stock.Watch = []string{"dmit:1", "gone:9"}; return nil })

	get := func(path string) string {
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
	dash := get("/")
	for _, want := range []string{"运行状态", "NodeSeek", "简报正文", "待重试", "docker logs"} {
		if !strings.Contains(dash, want) {
			t.Errorf("总览缺少 %q", want)
		}
	}
	for _, gone := range []string{"最新命中", "命中补货", "live-dot", `href="/status"`, `href="/digests"`} {
		if strings.Contains(dash, gone) {
			t.Errorf("总览不应再包含 %q", gone)
		}
	}
	stock := get("/stock")
	if !strings.Contains(stock, "DMIT") || !strings.Contains(stock, "★") {
		t.Error("补货页应显示商家卡片，关注数以 ★ 标在卡片上")
	}
	for _, gone := range []string{"我的关注", "补货记录", "subnav"} {
		if strings.Contains(stock, gone) {
			t.Errorf("补货页不应再包含 %q", gone)
		}
	}
	if m := get("/stock/m/dmit"); !strings.Contains(m, "$12.5/月") || strings.Contains(m, "最近事件") {
		t.Error("商家页应有价格，且不再显示最近事件")
	}
	get("/items")
	get("/settings")

	// 旧地址跳转到合并后的页面。
	for from, to := range map[string]string{"/digests": "/", "/status": "/", "/stock/watch": "/stock", "/stock/history": "/stock"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, from, nil))
		if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != to {
			t.Errorf("%s 应跳转到 %s，得到 %d %s", from, to, w.Code, w.Header().Get("Location"))
		}
	}
}
