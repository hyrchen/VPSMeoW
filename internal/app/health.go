package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/source"
)

// Version 由构建时注入（-ldflags "-X .../internal/app.Version=1.0.0"）；本地构建为 dev。
var Version = "dev"

const releaseAPI = "https://api.github.com/repos/hyrchen/VPSMeoW/releases/latest"

// runHealth 启动后推送一次状态（来源完成第一轮后），之后按间隔推送自检。
func (a *App) runHealth(ctx context.Context) {
	// 等各来源跑完第一轮，状态里才有成功 / 失败信息；最多等 90 秒。
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) && !a.allSourcesRan() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
	if a.Config().Meow.NotifyStartup {
		a.pushHealth(ctx, true)
	}
	for {
		hours := a.Config().Meow.HealthHours
		wait := time.Duration(hours) * time.Hour
		if hours <= 0 {
			wait = time.Hour // 关闭时定期醒来检查配置
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if a.Config().Meow.HealthHours > 0 {
			a.pushHealth(ctx, false)
		}
	}
}

// allSourcesRan 表示已启用的来源都至少完成了一轮（无论成功失败）。
func (a *App) allSourcesRan() bool {
	cfg := a.Config()
	for _, s := range a.Statuses() {
		var enabled bool
		switch s.ID {
		case "stock":
			enabled = len(a.stockPingMerchants(cfg)) > 0
		case "exchange":
			enabled = cfg.Stock.Exchange.Enabled
		default:
			enabled = cfg.Feeds[s.ID].Enabled
		}
		if enabled && s.LastRun.IsZero() {
			return false
		}
	}
	return true
}

func (a *App) pushHealth(ctx context.Context, startup bool) {
	title := "🐱 VPSMeoW 自检"
	if startup {
		title = "🐱 VPSMeoW 已启动"
	}
	title += " v" + Version
	body := a.healthSummary()
	if latest, url := a.checkUpdate(ctx); latest != "" {
		body += fmt.Sprintf("\n🆕 发现新版本 v%s：%s", latest, url)
	}
	a.notifySystem(ctx, title, body)
	a.Log("info", "health", strings.SplitN(title, " ", 2)[1]+"通知已推送")
}

// healthSummary 生成启动 / 自检通知正文：来源状态、补货订阅、简报设置。
func (a *App) healthSummary() string {
	cfg := a.Config()
	var parts, errs []string
	for _, s := range a.Statuses() {
		var enabled bool
		switch s.ID {
		case "stock":
			enabled = cfg.Stock.Enabled
		case "exchange":
			enabled = cfg.Stock.Exchange.Enabled
		default:
			enabled = cfg.Feeds[s.ID].Enabled
		}
		mark := "✓"
		switch {
		case !enabled:
			mark = "—"
		case s.LastError != "":
			mark = "✗"
			errs = append(errs, s.Name+"："+source.Truncate(s.LastError, 80))
		case s.LastOK.IsZero():
			mark = "…"
		}
		parts = append(parts, s.Name+" "+mark)
	}
	lines := []string{strings.Join(parts, " · ")}
	lines = append(lines, errs...)
	if cfg.Stock.Enabled {
		sub := cfg.Subscription
		lines = append(lines, fmt.Sprintf("补货：整家 %d、系列 %d、单款 %d、关键词 %d，监听 %d 家商家", len(sub.Merchants), len(sub.Series), len(sub.Products), len(sub.Keywords), len(a.stockPingMerchants(cfg))))
	} else {
		lines = append(lines, "补货：未开启")
	}
	switch {
	case !cfg.Digest.Enabled:
		lines = append(lines, "简报：未开启")
	case !cfg.AI.Ready():
		lines = append(lines, "简报：已开启，但 AI 接口未配置")
	default:
		lines = append(lines, "简报："+strings.Join(cfg.Digest.Times, "、"))
	}
	return strings.Join(lines, "\n")
}

// checkUpdate 查询 GitHub 最新 Release，有更新时返回版本号与地址；失败或已是最新时返回空。
func (a *App) checkUpdate(ctx context.Context) (string, string) {
	if Version == "dev" {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, releaseAPI, nil)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", source.UserAgent)
	resp, err := a.HTTP.Do(req)
	if err != nil {
		a.Log("warn", "health", "检查更新失败："+err.Error())
		return "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		a.Log("warn", "health", fmt.Sprintf("检查更新失败：HTTP %d", resp.StatusCode))
		return "", ""
	}
	var r struct {
		TagName string `json:"tag_name"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", ""
	}
	latest := strings.TrimPrefix(r.TagName, "v")
	if newerVersion(latest, Version) {
		return latest, r.HTMLURL
	}
	return "", ""
}

// newerVersion 比较 x.y.z 形式的版本号，a 比 b 新时返回 true；格式无效返回 false。
func newerVersion(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	if len(pa) != 3 || len(pb) != 3 {
		return false
	}
	for i := range 3 {
		x, err1 := strconv.Atoi(pa[i])
		y, err2 := strconv.Atoi(pb[i])
		if err1 != nil || err2 != nil {
			return false
		}
		if x != y {
			return x > y
		}
	}
	return false
}
