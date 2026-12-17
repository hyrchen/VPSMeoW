package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/app"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

func newTestServer(t *testing.T, seed ...func(st *store.Store)) *Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, f := range seed { // 在 App 加载之前写入数据，例如商家目录缓存
		f(st)
	}
	a, err := app.New(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(a)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func post(h http.Handler, path string, form url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "203.0.113.7:5555"
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestSetupRequiresToken(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	form := url.Values{"username": {"admin"}, "password": {"pw"}, "token": {"wrong"}}
	if w := post(h, "/setup", form); w.Code != http.StatusForbidden {
		t.Fatalf("令牌错误应拒绝，得到 %d", w.Code)
	}
	if cred, _ := s.loadCredential(context.Background()); cred != nil {
		t.Fatal("令牌错误时不应创建账号")
	}
	form.Set("token", s.setupToken)
	w := post(h, "/setup", form)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("令牌正确应创建账号，得到 %d", w.Code)
	}
	// 初始化完成后要落到看板，不能跳到一个没有路由的地址。
	if to := w.Header().Get("Location"); to != "/" {
		t.Fatalf("初始化完成后应跳转到 /，得到 %q", to)
	}
}

func TestLoginRateLimit(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	if err := s.saveCredential(context.Background(), "admin", "secret"); err != nil {
		t.Fatal(err)
	}
	bad := url.Values{"username": {"admin"}, "password": {"nope"}}
	for i := range s.limiter.free {
		if w := post(h, "/login", bad); w.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次失败应返回 401，得到 %d", i+1, w.Code)
		}
	}
	post(h, "/login", bad) // 超出免锁定次数，开始锁定
	good := url.Values{"username": {"admin"}, "password": {"secret"}}
	if w := post(h, "/login", good); w.Code != http.StatusTooManyRequests {
		t.Fatalf("锁定期间即使密码正确也应拒绝，得到 %d", w.Code)
	}
	// 锁定到期后可以登录，成功后清除记录。
	s.limiter.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if w := post(h, "/login", good); w.Code != http.StatusSeeOther {
		t.Fatalf("锁定到期后应可登录，得到 %d", w.Code)
	}
	if s.limiter.blocked("203.0.113.7") != 0 {
		t.Fatal("登录成功后应清除失败记录")
	}
}

func TestLogoutCookie(t *testing.T) {
	s := newTestServer(t)
	for _, tc := range []struct {
		name, target, forwardedProto string
		secure                       bool
	}{
		{"HTTP", "http://example.test/logout", "", false},
		{"HTTPS", "https://example.test/logout", "", true},
		{"ProxiedHTTPS", "http://example.test/logout", "https", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, tc.target, nil)
			if tc.forwardedProto != "" {
				r.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
			}
			w := httptest.NewRecorder()
			s.logout(w, r)
			cookies := w.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("登出应返回一个 Cookie，得到 %d 个", len(cookies))
			}
			c := cookies[0]
			if c.Name != cookieName || c.Path != "/" || c.Value != "" || c.MaxAge != -1 {
				t.Fatalf("未正确清除会话 Cookie: %s", c)
			}
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != tc.secure {
				t.Fatalf("登出 Cookie 属性不符: %s", c)
			}
		})
	}
}

func TestLimiterBackoff(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	l.now = func() time.Time { return now }
	for range l.free {
		l.fail("ip")
	}
	if l.blocked("ip") != 0 {
		t.Fatal("免锁定次数内不应锁定")
	}
	l.fail("ip")
	if d := l.blocked("ip"); d != time.Minute {
		t.Fatalf("首次锁定 1 分钟，得到 %v", d)
	}
	l.fail("ip")
	if d := l.blocked("ip"); d != 2*time.Minute {
		t.Fatalf("第二次锁定 2 分钟，得到 %v", d)
	}
	for range 20 {
		l.fail("ip")
	}
	if d := l.blocked("ip"); d != limiterMaxLock {
		t.Fatalf("锁定上限 1 小时，得到 %v", d)
	}
}

func TestAIKeyBoundToBaseURL(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()
	ctx := context.Background()
	s.saveCredential(ctx, "admin", "secret")
	w := post(h, "/login", url.Values{"username": {"admin"}, "password": {"secret"}})
	cookies := w.Result().Cookies()

	form := url.Values{"enabled": {"on"}, "base_url": {"https://api.deepseek.com/v1"}, "api_key": {"sk-real"}, "model": {"m"}, "timeout_sec": {"60"}}
	if w := post(h, "/settings/ai", form, cookies...); !strings.Contains(w.Body.String(), `data-flash="success"`) {
		t.Fatalf("首次保存应成功: %s", w.Body.String())
	}
	// 只改模型、Key 留空：沿用已保存的 Key。
	form.Set("api_key", "")
	form.Set("model", "m2")
	if w := post(h, "/settings/ai", form, cookies...); !strings.Contains(w.Body.String(), `data-flash="success"`) {
		t.Fatalf("不改地址时 Key 留空应可保存: %s", w.Body.String())
	}
	// 改地址、Key 留空：拒绝，防止把旧 Key 发往新地址。
	form.Set("base_url", "https://evil.example/v1")
	if w := post(h, "/settings/ai", form, cookies...); !strings.Contains(w.Body.String(), "重新填写 API Key") {
		t.Fatalf("改地址未填 Key 应拒绝: %s", w.Body.String())
	}
	if c := s.App.Config().AI; c.BaseURL != "https://api.deepseek.com/v1" || c.APIKey != "sk-real" || c.Model != "m2" {
		t.Fatalf("被拒绝的保存不应生效: %+v", c)
	}
}
