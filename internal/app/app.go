// Package app 是后台核心：持有配置与依赖，调度各来源采集、AI 甄别、推送与实时广播。
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/ai"
	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/secret"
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
	// FailingSince 为本轮连续失败的开始时间，成功后清零。
	FailingSince time.Time
	LastTotal    int
	LastNew      int
	// alerted 表示已发送异常通知，恢复时需要补发恢复通知。
	alerted     bool
	authAlerted bool
	AuthPaused  bool
}

type App struct {
	Store     *store.Store
	HTTP      *http.Client
	AI        *ai.Client
	Meow      *notify.Meow
	StockPing *source.StockPing
	DataWave  *source.DataWave
	Hub       *Hub

	mu sync.RWMutex
	// saveMu 串行化配置的“读取—修改—保存”，避免并发请求互相覆盖（如连点两个商家的订阅）。
	saveMu  sync.Mutex
	cfg     *config.Config
	status  map[string]*SourceStatus
	wake    map[string]chan struct{}
	catalog catalogState
	// catalogMu 串行化全量刷新与关注商家快刷，避免两次刷新交错导致同一新上架被重复记录。
	catalogMu sync.Mutex
	// pushMu 保证补货类推送同一时间只有一处在发，避免同一条待推送事件被重复发送。
	pushMu sync.Mutex
	// inlinePush 让写入事件后立即同步推送（仅测试使用，便于断言）；生产环境由推送协程异步发送。
	inlinePush bool
	// secrets 加解密配置里的 AI Key 与交易所令牌，密钥在数据目录的 secret.key。
	secrets *secret.Box
}

// secretKeyFile 为数据目录里的加密密钥文件名。
const secretKeyFile = "secret.key"

func New(ctx context.Context, st *store.Store) (*App, error) {
	box, err := secret.LoadOrCreate(filepath.Join(st.Dir(), secretKeyFile))
	if err != nil {
		return nil, err
	}
	raw, _, err := st.Get(ctx, configKey)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Parse([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("已保存的配置无效: %w", err)
	}
	// 解密敏感字段；旧版保存的是明文，解密时原样返回，下面会立即加密回写。
	plainBefore := hasPlainSecrets(cfg)
	if err := openSecrets(box, cfg); err != nil {
		// 密钥丢失或被换掉：清空这些字段让用户重新填写，而不是让整个服务起不来。
		slog.Warn("敏感配置解密失败，已清空 AI Key 与交易所令牌，请重新填写", "err", err)
		cfg.AI.APIKey, cfg.Stock.Exchange.Token = "", ""
		cfg.Stock.Exchange.Enabled = false
	}
	// 不设置全局 Timeout：长轮询与普通请求分别用 context 控制超时。
	client := &http.Client{}
	a := &App{
		Store:     st,
		HTTP:      client,
		AI:        &ai.Client{HTTP: client},
		Meow:      &notify.Meow{HTTP: client},
		StockPing: source.NewStockPing(client),
		DataWave:  source.NewDataWave(client),
		Hub:       NewHub(),
		cfg:       cfg,
		status:    map[string]*SourceStatus{},
		wake:      map[string]chan struct{}{},
		secrets:   box,
	}
	for _, f := range source.Feeds {
		a.status[f.ID] = &SourceStatus{ID: f.ID, Name: f.Name}
		a.wake[f.ID] = make(chan struct{}, 1)
	}
	a.status["stock"] = &SourceStatus{ID: "stock", Name: "StockPing"}
	a.wake["stock"] = make(chan struct{}, 1)
	a.status["exchange"] = &SourceStatus{ID: "exchange", Name: "DataWave 交易所"}
	a.wake["exchange"] = make(chan struct{}, 1)
	a.wake["catalog"] = make(chan struct{}, 1)
	a.wake["watched"] = make(chan struct{}, 1)
	a.wake["push"] = make(chan struct{}, 1)
	a.wake["digest"] = make(chan struct{}, 1)
	a.wake["prune"] = make(chan struct{}, 1)
	a.loadCatalog(ctx)
	// 旧版明文：立即按新格式加密回写，之后数据库里不再有明文。
	if plainBefore {
		if err := a.SaveConfig(ctx, cfg.Clone()); err != nil {
			return nil, fmt.Errorf("加密保存敏感配置失败: %w", err)
		}
		slog.Info("已将 AI Key 与交易所令牌改为加密保存")
	}
	return a, nil
}

// hasPlainSecrets 表示配置里有尚未加密的敏感字段（旧版数据）。
func hasPlainSecrets(c *config.Config) bool {
	for _, s := range []string{c.AI.APIKey, c.Stock.Exchange.Token} {
		if s != "" && !secret.IsSealed(s) {
			return true
		}
	}
	return false
}

// openSecrets 就地解密配置里的敏感字段。
func openSecrets(box *secret.Box, c *config.Config) error {
	for _, p := range []*string{&c.AI.APIKey, &c.Stock.Exchange.Token} {
		v, err := box.Open(*p)
		if err != nil {
			return err
		}
		*p = v
	}
	return nil
}

// sealedJSON 返回敏感字段加密后的配置 JSON；内存里的配置始终是明文，只有落盘时加密。
func (a *App) sealedJSON(c *config.Config) (string, error) {
	cp := c.Clone()
	for _, p := range []*string{&cp.AI.APIKey, &cp.Stock.Exchange.Token} {
		v, err := a.secrets.Seal(*p)
		if err != nil {
			return "", err
		}
		*p = v
	}
	return jsonMarshal(cp)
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

// SaveConfig 用 c 整体替换当前配置。c 必须基于最新配置修改，否则会覆盖并发的修改；
// 页面请求应使用 UpdateConfig。
func (a *App) SaveConfig(ctx context.Context, c *config.Config) error {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	return a.saveLocked(ctx, c)
}

// UpdateConfig 在锁内基于最新配置的副本执行 fn，再校验并保存，返回保存后的配置。
// fn 返回错误时不保存。
func (a *App) UpdateConfig(ctx context.Context, fn func(c *config.Config) error) (*config.Config, error) {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	c := a.Config().Clone()
	if err := fn(c); err != nil {
		return nil, err
	}
	if err := a.saveLocked(ctx, c); err != nil {
		return nil, err
	}
	return c, nil
}

// saveLocked 校验、持久化并热更新配置，调用方须持有 saveMu。
// 只唤醒配置确实变化的任务，避免每次点“关注”都触发所有来源立刻请求上游。
func (a *App) saveLocked(ctx context.Context, c *config.Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	data, err := a.sealedJSON(c)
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
	if old.Stock.Enabled != c.Stock.Enabled || !sameJSON(old.Subscription, c.Subscription) {
		a.Wake("stock")
		a.Wake("watched")
	}
	if prev, next := old.Stock.Exchange, c.Stock.Exchange; prev.Enabled != next.Enabled || prev.Token != next.Token {
		a.Wake("exchange")
	}
	if old.Digest.Enabled != c.Digest.Enabled || !slices.Equal(old.Digest.Times, c.Digest.Times) {
		a.Wake("digest")
	}
	if old.ItemKeepDays != c.ItemKeepDays || old.Stock.KeepDays != c.Stock.KeepDays || old.Digest.KeepDays != c.Digest.KeepDays {
		a.Wake("prune")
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
	out = append(out, *a.status["stock"], *a.status["exchange"])
	return out
}

// updateStatus 修改来源状态，并通知前端（总览页的接口状态表据此局部刷新）。
func (a *App) updateStatus(id string, fn func(s *SourceStatus)) {
	a.mu.Lock()
	fn(a.status[id])
	a.mu.Unlock()
	if a.Hub != nil {
		a.Hub.Publish(Event{Kind: "status"})
	}
}

// Log 输出运行日志到标准错误，部署后用 docker logs 查看；不写数据库。
func (a *App) Log(level, scope, msg string) {
	switch level {
	case "error":
		slog.Error(msg, "scope", scope)
	case "warn":
		slog.Warn(msg, "scope", scope)
	default:
		slog.Info(msg, "scope", scope)
	}
}

// ---- 通知 ----

// notifySystem 推送系统类通知（启动 / 自检 / 异常 / 恢复），失败只记日志。
func (a *App) notifySystem(ctx context.Context, title, body string) {
	cfg := a.Config()
	if cfg.Meow.Nickname == "" {
		return
	}
	err := a.Meow.Send(ctx, cfg.Meow.Nickname, notify.Message{Category: notify.CatSystem, Title: title, Body: body, ImgURL: notify.IconSystem})
	if err != nil {
		a.Log("error", "meow", "系统通知推送失败："+err.Error())
	}
}

func (a *App) TestPush(ctx context.Context) error {
	cfg := a.Config()
	return a.Meow.Send(ctx, cfg.Meow.Nickname, notify.Message{
		Category: notify.CatSystem, Title: "🐱 VPSMeoW 测试推送", Body: "MeoW 推送配置正常。", ImgURL: notify.IconSystem,
	})
}

// 连续失败告警阈值：至少失败 alertMinFailures 次，且持续 alertMinDuration 以上才推送告警。
// 上游偶尔抖动（超时、502）通常几分钟内自行恢复，不必打扰；
// 两个条件同时满足，高频来源不会几秒内就告警，低频来源也不会单次失败就告警。
const (
	alertMinFailures = 3
	alertMinDuration = 10 * time.Minute
)

// recordResult 统一处理来源成功 / 失败的状态、连续失败告警与恢复通知（只在告警过之后才发恢复通知）。
func (a *App) recordResult(ctx context.Context, id string, err error) {
	cfg := a.Config()
	authFailure := id == "exchange" && errors.Is(err, source.ErrDataWaveAuth)
	var alert, recovered, authAlert, authRecovered bool
	var name string
	var failures int
	var since time.Time
	a.updateStatus(id, func(s *SourceStatus) {
		name = s.Name
		now := time.Now()
		s.LastRun = now
		s.AuthPaused = authFailure
		if err == nil {
			authRecovered = s.authAlerted
			s.authAlerted = false
			recovered = s.alerted
			s.LastOK, s.LastError, s.Failures, s.FailingSince, s.alerted = now, "", 0, time.Time{}, false
			return
		}
		s.LastError = err.Error()
		if s.Failures == 0 {
			s.FailingSince = now
		}
		s.Failures++
		failures, since = s.Failures, s.FailingSince
		// 交易所鉴权失败不能靠网络重试恢复：独立开关、立即提醒，成功前只发一次。
		if authFailure {
			if cfg.Stock.Exchange.NotifyAuth && !s.authAlerted && cfg.Meow.Nickname != "" {
				authAlert, s.authAlerted = true, true
			}
			return
		}
		if !s.alerted && !s.authAlerted && s.Failures >= alertMinFailures && now.Sub(s.FailingSince) >= alertMinDuration {
			alert, s.alerted = true, true
		}
	})
	if err != nil {
		a.Log("error", id, err.Error())
	}
	if authAlert {
		a.notifySystem(ctx, "⚠️ "+name+" 鉴权失败", err.Error())
		return
	}
	if authRecovered && cfg.Stock.Exchange.NotifyAuth {
		a.notifySystem(ctx, "✅ "+name+" 已恢复", "鉴权已恢复，监控正常运行。")
		return
	}
	if !cfg.Meow.NotifyErrors {
		return
	}
	if alert {
		a.notifySystem(ctx, "⚠️ "+name+" 连接异常", fmt.Sprintf("已连续失败 %d 分钟（%d 次）：%s\n恢复后会再通知",
			int(time.Since(since).Minutes()), failures, err.Error()))
	}
	if recovered {
		a.Log("info", id, "连接已恢复")
		a.notifySystem(ctx, "✅ "+name+" 已恢复", "连接已恢复，监控正常运行。")
	}
}

// Run 启动全部后台任务，阻塞直到 ctx 取消。
func (a *App) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, f := range source.Feeds {
		wg.Go(func() { a.runFeed(ctx, f) })
	}
	wg.Go(func() { a.runStock(ctx) })
	wg.Go(func() { a.runStockPush(ctx) })
	wg.Go(func() { a.runExchange(ctx) })
	wg.Go(func() { a.runCatalog(ctx) })
	wg.Go(func() { a.runWatched(ctx) })
	wg.Go(func() { a.runDigest(ctx) })
	wg.Go(func() { a.runHealth(ctx) })
	wg.Go(func() { a.runPrune(ctx) })
	wg.Wait()
}

// runPrune 每 6 小时按配置的保存天数清理一次；保存天数改动后立即清理一次。
func (a *App) runPrune(ctx context.Context) {
	for {
		cfg := a.Config()
		if err := a.Store.Prune(ctx, cfg.ItemKeepDays, cfg.Stock.KeepDays, cfg.Digest.KeepDays); err != nil && ctx.Err() == nil {
			a.Log("error", "store", err.Error())
		}
		if !a.sleep(ctx, "prune", 6*time.Hour) {
			return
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
