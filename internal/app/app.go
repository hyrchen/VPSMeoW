// Package app 是后台核心：持有配置与依赖，调度各来源采集、AI 甄别、推送与实时广播。
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/ai"
	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// CST 统一用于展示与“每日”统计边界，与 StockPing 时间保持一致。
var CST = time.FixedZone("CST", 8*3600)

const configKey = "config"

// SourceStatus 为状态页展示的来源运行情况。
type SourceStatus struct {
	ID        string
	Name      string
	LastRun   time.Time
	LastOK    time.Time
	LastError string
	Failures  int
	LastTotal int
	LastNew   int
	// alerted 表示已发送异常通知，恢复时需要补发恢复通知。
	alerted bool
}

type App struct {
	Store     *store.Store
	HTTP      *http.Client
	AI        *ai.Client
	Meow      *notify.Meow
	StockPing *source.StockPing
	Hub       *Hub

	mu      sync.RWMutex
	cfg     *config.Config
	status  map[string]*SourceStatus
	wake    map[string]chan struct{}
	aiMu    sync.Mutex
	catalog catalogState
}

func New(ctx context.Context, st *store.Store) (*App, error) {
	raw, _, err := st.Get(ctx, configKey)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("已保存的配置无效: %w", err)
	}
	// 不设置全局 Timeout：长轮询与普通请求分别用 context 控制超时。
	client := &http.Client{}
	a := &App{
		Store:     st,
		HTTP:      client,
		AI:        &ai.Client{HTTP: client},
		Meow:      &notify.Meow{HTTP: client},
		StockPing: source.NewStockPing(client),
		Hub:       NewHub(),
		cfg:       cfg,
		status:    map[string]*SourceStatus{},
		wake:      map[string]chan struct{}{},
	}
	for _, f := range source.Feeds {
		a.status[f.ID] = &SourceStatus{ID: f.ID, Name: f.Name}
		a.wake[f.ID] = make(chan struct{}, 1)
	}
	a.status["stock"] = &SourceStatus{ID: "stock", Name: "StockPing"}
	a.wake["stock"] = make(chan struct{}, 1)
	a.wake["catalog"] = make(chan struct{}, 1)
	a.loadCatalog(ctx)
	return a, nil
}

// Config 返回当前配置快照，调用方不得修改。
func (a *App) Config() *config.Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

func sameJSON(x, y any) bool {
	bx, _ := json.Marshal(x)
	by, _ := json.Marshal(y)
	return string(bx) == string(by)
}

// SaveConfig 校验、持久化并热更新配置。
// 只唤醒配置确实变化的任务，避免每次点“关注”都触发所有来源立刻请求上游。
func (a *App) SaveConfig(ctx context.Context, c *config.Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	data, err := jsonMarshal(c)
	if err != nil {
		return err
	}
	if err := a.Store.Set(ctx, configKey, data); err != nil {
		return err
	}
	a.mu.Lock()
	old := a.cfg
	a.cfg = c
	a.mu.Unlock()
	for _, id := range config.FeedIDs {
		if !sameJSON(old.Feeds[id], c.Feeds[id]) {
			a.Wake(id)
		}
	}
	if old.Stock.Enabled != c.Stock.Enabled || !slices.Equal(old.Stock.EventMerchants(), c.Stock.EventMerchants()) {
		a.Wake("stock")
	}
	if !old.Stock.Enabled && c.Stock.Enabled {
		a.Wake("catalog")
	}
	return nil
}

// Wake 让指定来源立即执行一轮（非阻塞）。
func (a *App) Wake(id string) {
	if ch, ok := a.wake[id]; ok {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (a *App) Statuses() []SourceStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := make([]SourceStatus, 0, len(a.status))
	for _, f := range source.Feeds {
		out = append(out, *a.status[f.ID])
	}
	out = append(out, *a.status["stock"])
	return out
}

func (a *App) updateStatus(id string, fn func(s *SourceStatus)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a.status[id])
}

func (a *App) Log(level, scope, msg string) {
	switch level {
	case "error":
		slog.Error(msg, "scope", scope)
	case "warn":
		slog.Warn(msg, "scope", scope)
	default:
		slog.Info(msg, "scope", scope)
	}
	// 日志写库失败不影响主流程，仅输出到标准错误。
	if err := a.Store.AddLog(context.Background(), level, scope, msg); err != nil {
		slog.Error("日志写入失败", "err", err)
	}
}

// ---- AI 每日用量 ----

func aiUsageKey(now time.Time) string { return "ai_usage:" + now.In(CST).Format("2006-01-02") }

// takeAIQuota 在未超出每日上限时占用一次额度。上限为 0 表示不限。
func (a *App) takeAIQuota(ctx context.Context, limit int) (bool, error) {
	a.aiMu.Lock()
	defer a.aiMu.Unlock()
	key := aiUsageKey(time.Now())
	raw, _, err := a.Store.Get(ctx, key)
	if err != nil {
		return false, err
	}
	n, _ := strconv.Atoi(raw)
	if limit > 0 && n >= limit {
		return false, nil
	}
	return true, a.Store.Set(ctx, key, strconv.Itoa(n+1))
}

func (a *App) AIUsageToday(ctx context.Context) int {
	raw, _, _ := a.Store.Get(ctx, aiUsageKey(time.Now()))
	n, _ := strconv.Atoi(raw)
	return n
}

// ---- 通知 ----

// notifySystem 推送系统类通知（异常 / 恢复 / 测试），失败只记日志。
func (a *App) notifySystem(ctx context.Context, title, body string) {
	cfg := a.Config()
	if cfg.Meow.Nickname == "" {
		return
	}
	err := a.Meow.Send(ctx, cfg.Meow.Nickname, notify.Message{Group: "VPSMeoW", Title: title, Body: body})
	if err != nil {
		a.Log("error", "meow", "系统通知推送失败："+err.Error())
	}
}

func (a *App) TestPush(ctx context.Context) error {
	cfg := a.Config()
	return a.Meow.Send(ctx, cfg.Meow.Nickname, notify.Message{
		Group: "VPSMeoW", Title: "VPSMeoW 测试推送",
		Body: "MeoW 推送配置正常。\n🕒 " + time.Now().In(CST).Format("2006-01-02 15:04:05"),
	})
}

// recordResult 统一处理来源成功 / 失败的状态、连续失败告警与恢复通知（沿用 SeedMeow：连续 2 次失败才告警）。
func (a *App) recordResult(ctx context.Context, id string, err error) {
	var alert, recovered bool
	var name string
	a.updateStatus(id, func(s *SourceStatus) {
		name = s.Name
		s.LastRun = time.Now()
		if err == nil {
			recovered = s.alerted
			s.LastOK, s.LastError, s.Failures, s.alerted = time.Now(), "", 0, false
			return
		}
		s.LastError = err.Error()
		s.Failures++
		if s.Failures == 2 {
			alert, s.alerted = true, true
		}
	})
	if err != nil {
		a.Log("error", id, err.Error())
	}
	if !a.Config().Meow.NotifyErrors {
		return
	}
	if alert {
		a.notifySystem(ctx, "VPSMeoW · "+name+" 异常", err.Error())
	}
	if recovered {
		a.Log("info", id, "连接已恢复")
		a.notifySystem(ctx, "VPSMeoW · "+name+" 恢复", "连接已恢复，监控正常运行。")
	}
}

// Run 启动全部后台任务，阻塞直到 ctx 取消。
func (a *App) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, f := range source.Feeds {
		wg.Go(func() { a.runFeed(ctx, f) })
	}
	wg.Go(func() { a.runStock(ctx) })
	wg.Go(func() { a.runCatalog(ctx) })
	wg.Go(func() { a.runPrune(ctx) })
	wg.Wait()
}

func (a *App) runPrune(ctx context.Context) {
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for {
		if err := a.Store.Prune(ctx, 30, 7, 7); err != nil && ctx.Err() == nil {
			a.Log("error", "store", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// sleep 等待 d 或被唤醒；ctx 取消时返回 false。
func (a *App) sleep(ctx context.Context, id string, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-a.wake[id]:
	}
	return true
}

func joinNonEmpty(sep string, parts ...string) string {
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, sep)
}
