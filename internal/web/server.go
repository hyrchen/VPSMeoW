// Package web 提供管理页面：服务端渲染（html/template）+ htmx 局部刷新 + SSE 实时更新。
package web

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/app"
	"github.com/hyrchen/VPSMeoW/internal/filter"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

const (
	cookieName  = "vpsmeow_session"
	sessionTTL  = 30 * 24 * time.Hour
	pbkdf2Iters = 210000
	authKey     = "auth"
)

type Server struct {
	App  *app.App
	tmpl *template.Template
	// setupToken 为初始化管理员账号所需的一次性令牌，启动时随机生成并只打印到日志，
	// 防止公网部署后第一个访问 /setup 的陌生人抢先创建账号。
	setupToken string
	limiter    *loginLimiter
	// hashSem 限制同时进行的 PBKDF2 计算，避免并发登录请求打满 CPU。
	hashSem chan struct{}
}

// assetVersion 为内嵌静态文件内容的短哈希，拼到资源 URL 上。
// 静态资源设置了长缓存，升级后 URL 变化才能让浏览器取到新文件。
var assetVersion = func() string {
	h := sha256.New()
	fs.WalkDir(staticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			data, _ := staticFS.ReadFile(path)
			h.Write([]byte(path))
			h.Write(data)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:10]
}()

func New(a *app.App) (*Server, error) {
	tmpl, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("模板解析失败: %w", err)
	}
	s := &Server{App: a, tmpl: tmpl, limiter: newLoginLimiter(), hashSem: make(chan struct{}, 2)}
	b := make([]byte, 12)
	rand.Read(b)
	s.setupToken = hex.EncodeToString(b)
	if a != nil {
		cred, err := s.loadCredential(context.Background())
		if err != nil {
			return nil, err
		}
		if cred == nil {
			slog.Warn("尚未创建管理员账号，初始化页需要以下令牌（每次启动重新生成）", "setup_token", s.setupToken)
		}
	}
	return s, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", cacheStatic(http.FileServerFS(static))))

	mux.HandleFunc("GET /setup", s.setupPage)
	mux.HandleFunc("POST /setup", s.setupSubmit)
	mux.HandleFunc("GET /login", s.loginPage)
	mux.HandleFunc("POST /login", s.loginSubmit)

	auth := func(h http.HandlerFunc) http.Handler { return s.requireAuth(h) }
	mux.Handle("POST /logout", auth(s.logout))
	mux.Handle("GET /{$}", auth(s.dashboard))
	mux.Handle("GET /items", auth(s.itemsPage))
	mux.Handle("GET /items/list", auth(s.itemsList))
	mux.Handle("GET /items/{id}", auth(s.itemRow))
	mux.Handle("GET /stock", auth(s.stockPage))
	mux.Handle("GET /stock/m/{id}", auth(s.merchantPage))
	mux.Handle("POST /stock/watch", auth(s.stockWatch))
	mux.Handle("POST /stock/subscribe", auth(s.stockSubscribe))
	mux.Handle("POST /stock/refresh", auth(s.stockRefresh))
	mux.Handle("GET /settings", auth(s.settingsPage))
	mux.Handle("POST /settings/{section}", auth(s.settingsSave))
	mux.Handle("POST /actions/test-push", auth(s.testPush))
	mux.Handle("POST /actions/test-ai", auth(s.testAI))
	mux.Handle("POST /actions/run/{id}", auth(s.runNow))
	mux.Handle("POST /actions/password", auth(s.changePassword))
	mux.Handle("POST /digests/now", auth(s.digestNow))
	mux.Handle("GET /events", auth(s.sse))
	// 已合并的旧页面：简报与运行状态并入总览，我的关注与补货记录并入或移出补货页。保留跳转以免旧书签 404。
	for from, to := range map[string]string{"/digests": "/", "/status": "/", "/stock/watch": "/stock", "/stock/history": "/stock"} {
		mux.Handle("GET "+from, http.RedirectHandler(to, http.StatusMovedPermanently))
	}
	return securityHeaders(mux)
}

func cacheStatic(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=86400")
		h.ServeHTTP(w, r)
	})
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "same-origin")
		// 同一地址可能返回整页或片段，避免浏览器缓存混用。
		w.Header().Set("Vary", "HX-Request")
		// 防 CSRF：非 GET 请求要求同源（浏览器会带 Origin / Sec-Fetch-Site）。
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				http.Error(w, "跨站请求被拒绝", http.StatusForbidden)
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// ---- 认证 ----

type credential struct {
	User string
	Salt []byte
	Hash []byte
}

func (s *Server) loadCredential(ctx context.Context) (*credential, error) {
	raw, ok, err := s.App.Store.Get(ctx, authKey)
	if err != nil || !ok {
		return nil, err
	}
	parts := strings.SplitN(raw, ":", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf("账号数据损坏")
	}
	salt, err1 := hex.DecodeString(parts[1])
	hash, err2 := hex.DecodeString(parts[2])
	if err1 != nil || err2 != nil {
		return nil, fmt.Errorf("账号数据损坏")
	}
	return &credential{User: parts[0], Salt: salt, Hash: hash}, nil
}

func hashPassword(password string, salt []byte) []byte {
	key, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iters, 32)
	if err != nil {
		panic(err) // 参数固定，出错即程序缺陷
	}
	return key
}

// hashLimited 在并发上限内计算口令哈希；排队超过 5 秒或请求取消时返回 false。
func (s *Server) hashLimited(ctx context.Context, password string, salt []byte) ([]byte, bool) {
	t := time.NewTimer(5 * time.Second)
	defer t.Stop()
	select {
	case s.hashSem <- struct{}{}:
	case <-t.C:
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
	defer func() { <-s.hashSem }()
	return hashPassword(password, salt), true
}

func waitMsg(d time.Duration) string {
	return fmt.Sprintf("失败次数过多，请 %d 分钟后再试", int(d.Minutes())+1)
}

func (s *Server) saveCredential(ctx context.Context, user, password string) error {
	salt := make([]byte, 16)
	rand.Read(salt)
	// 用户名中不允许冒号，保证存储格式可解析。
	return s.App.Store.Set(ctx, authKey, user+":"+hex.EncodeToString(salt)+":"+hex.EncodeToString(hashPassword(password, salt)))
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request) error {
	b := make([]byte, 32)
	rand.Read(b)
	token := base64.RawURLEncoding.EncodeToString(b)
	if err := s.App.Store.CreateSession(r.Context(), token, time.Now().Add(sessionTTL)); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", MaxAge: int(sessionTTL.Seconds()),
	})
	return nil
}

func (s *Server) requireAuth(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cred, err := s.loadCredential(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		if cred == nil {
			redirect(w, r, "/setup")
			return
		}
		c, err := r.Cookie(cookieName)
		if err == nil {
			ok, err := s.App.Store.ValidSession(r.Context(), c.Value)
			if err != nil {
				s.fail(w, err)
				return
			}
			if ok {
				next(w, r)
				return
			}
		}
		redirect(w, r, "/login")
	})
}

// redirect 兼容 htmx：局部请求用 HX-Redirect 让整页跳转。
func redirect(w http.ResponseWriter, r *http.Request, to string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", to)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) setupPage(w http.ResponseWriter, r *http.Request) {
	cred, err := s.loadCredential(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if cred != nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	s.render(w, "auth", map[string]any{"Setup": true, "Token": r.URL.Query().Get("token")})
}

func (s *Server) setupSubmit(w http.ResponseWriter, r *http.Request) {
	cred, err := s.loadCredential(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if cred != nil {
		http.Error(w, "账号已存在", http.StatusForbidden)
		return
	}
	user := strings.TrimSpace(r.FormValue("username"))
	pass := r.FormValue("password")
	ip := clientIP(r)
	if wait := s.limiter.blocked(ip); wait > 0 {
		w.WriteHeader(http.StatusTooManyRequests)
		s.render(w, "auth", map[string]any{"Setup": true, "Username": user, "Error": waitMsg(wait)})
		return
	}
	token := strings.TrimSpace(r.FormValue("token"))
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.setupToken)) != 1 {
		s.limiter.fail(ip)
		w.WriteHeader(http.StatusForbidden)
		s.render(w, "auth", map[string]any{"Setup": true, "Username": user, "Error": "初始化令牌错误，请查看容器日志（docker logs vpsmeow）中的 setup_token"})
		return
	}
	s.limiter.success(ip)
	if user == "" || pass == "" || strings.Contains(user, ":") {
		s.render(w, "auth", map[string]any{"Setup": true, "Token": token, "Error": "用户名和密码不能为空，用户名不能包含冒号"})
		return
	}
	if err := s.saveCredential(r.Context(), user, pass); err != nil {
		s.fail(w, err)
		return
	}
	if err := s.startSession(w, r); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/settings", http.StatusSeeOther)
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	cred, err := s.loadCredential(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if cred == nil {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	s.render(w, "auth", map[string]any{})
}

func (s *Server) loginSubmit(w http.ResponseWriter, r *http.Request) {
	cred, err := s.loadCredential(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	if cred == nil {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	user := strings.TrimSpace(r.FormValue("username"))
	ip := clientIP(r)
	if wait := s.limiter.blocked(ip); wait > 0 {
		w.WriteHeader(http.StatusTooManyRequests)
		s.render(w, "auth", map[string]any{"Error": waitMsg(wait), "Username": user})
		return
	}
	hash, ok := s.hashLimited(r.Context(), r.FormValue("password"), cred.Salt)
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
		s.render(w, "auth", map[string]any{"Error": "登录请求过多，请稍后再试", "Username": user})
		return
	}
	if subtle.ConstantTimeCompare([]byte(user), []byte(cred.User)) != 1 || subtle.ConstantTimeCompare(hash, cred.Hash) != 1 {
		s.limiter.fail(ip)
		s.App.Log("warn", "web", "登录失败，来源 "+ip)
		w.WriteHeader(http.StatusUnauthorized)
		s.render(w, "auth", map[string]any{"Error": "用户名或密码错误", "Username": user})
		return
	}
	s.limiter.success(ip)
	if err := s.startSession(w, r); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		_ = s.App.Store.DeleteSession(r.Context(), c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
	redirect(w, r, "/login")
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	user := strings.TrimSpace(r.FormValue("username"))
	pass := r.FormValue("password")
	if user == "" || pass == "" || strings.Contains(user, ":") {
		s.flash(w, false, "用户名和密码不能为空，用户名不能包含冒号")
		return
	}
	if err := s.saveCredential(r.Context(), user, pass); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	// 改密后使其他会话失效，并为当前浏览器重新签发会话。
	if err := s.App.Store.DeleteAllSessions(r.Context()); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	if err := s.startSession(w, r); err != nil {
		s.flash(w, false, err.Error())
		return
	}
	s.flash(w, true, "账号已更新")
}

// ---- 渲染 ----

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl.ExecuteTemplate(w, name, data); err != nil {
		s.App.Log("error", "web", "模板渲染失败 "+name+"："+err.Error())
	}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.App.Log("error", "web", err.Error())
	http.Error(w, "服务器内部错误："+err.Error(), http.StatusInternalServerError)
}

func (s *Server) flash(w http.ResponseWriter, ok bool, msg string) {
	s.render(w, "flash", map[string]any{"OK": ok, "Msg": msg})
}

var funcs = template.FuncMap{
	"fmtTime": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.In(app.CST).Format("01-02 15:04")
	},
	"fmtFull": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.In(app.CST).Format("2006-01-02 15:04:05")
	},
	"hm": func(t time.Time) string { return t.In(app.CST).Format("15:04") },
	// sameDay 判断 t 是否为今天（北京时间）。
	"sameDay": func(t time.Time) bool {
		return t.In(app.CST).Format("2006-01-02") == time.Now().In(app.CST).Format("2006-01-02")
	},
	// why 把命中原因转成“家+人（组合词）”这种读法。
	"why":   filter.Describe,
	"asset": func(name string) string { return "/static/" + name + "?v=" + assetVersion },
	// dur 把有货持续秒数格式化为“38 分”“2 小时 5 分”这类短文本。
	"dur": func(p *int64) string {
		if p == nil {
			return ""
		}
		d := time.Duration(*p) * time.Second
		switch {
		case d < time.Minute:
			return fmt.Sprintf("%d 秒", int(d.Seconds()))
		case d < time.Hour:
			return fmt.Sprintf("%d 分", int(d.Minutes()))
		default:
			return fmt.Sprintf("%d 小时 %d 分", int(d.Hours()), int(d.Minutes())%60)
		}
	},
	"sameMinute": func(a, b time.Time) bool {
		return a.In(app.CST).Format("01-02 15:04") == b.In(app.CST).Format("01-02 15:04")
	},
	// preview 列出组内前 n 个产品名，其余以“等”收尾。
	"preview": func(events []*store.StockEvent, n int) string {
		var names []string
		for i, e := range events {
			if i == n {
				return strings.Join(names, "、") + " 等"
			}
			names = append(names, e.Name)
		}
		return strings.Join(names, "、")
	},
	"ago": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		d := time.Since(t)
		switch {
		case d < time.Minute:
			return "刚刚"
		case d < time.Hour:
			return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
		case d < 24*time.Hour:
			return fmt.Sprintf("%d 小时前", int(d.Hours()))
		default:
			return fmt.Sprintf("%d 天前", int(d.Hours()/24))
		}
	},
	"sourceName": func(id string) string {
		if f := source.FeedByID(id); f != nil {
			return f.Name
		}
		return id
	},
	"catName": func(src, cat string) string {
		if f := source.FeedByID(src); f != nil {
			if n, ok := f.Categories[cat]; ok {
				return n
			}
		}
		return cat
	},
	"join":  strings.Join,
	"lines": func(v []string) string { return strings.Join(v, "\n") },
	"groupLines": func(v [][]string) string {
		out := make([]string, len(v))
		for i, g := range v {
			out[i] = strings.Join(g, "+")
		}
		return strings.Join(out, "\n")
	},
	"contains": func(list []string, v string) bool {
		for _, x := range list {
			if x == v {
				return true
			}
		}
		return false
	},
	"mbToGB": func(v float64) string { return fmt.Sprintf("%g", v/1024) },
	"num":    func(v float64) string { return fmt.Sprintf("%g", v) },
	"deref": func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	},
	// lineLabel：部分商家的产品线只是内部编号（如 "28"、"pr"），对人无意义，不展示。
	"lineLabel": func(line string) string {
		if len([]rune(line)) <= 4 {
			return ""
		}
		return line
	},
	// dict 构造模板参数：dict "K1" v1 "K2" v2。
	"dict": func(kv ...any) map[string]any {
		m := make(map[string]any, len(kv)/2)
		for i := 0; i+1 < len(kv); i += 2 {
			if k, ok := kv[i].(string); ok {
				m[k] = kv[i+1]
			}
		}
		return m
	},
	// ratio 返回百分比（0–100），分母为 0 时返回 0。
	"ratio": func(a, b int) int {
		if b <= 0 {
			return 0
		}
		return a * 100 / b
	},
}
