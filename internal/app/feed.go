package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/ai"
	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/filter"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

const (
	// 超过该时长的“新”文章视为旧闻直接记为基线，防止来源长时间停用后重新启用时刷屏。
	itemMaxAge = 24 * time.Hour
	// 推送失败的消息最多重试这么久，之后放弃。
	pendingMaxAge = 24 * time.Hour
	fetchTimeout  = 30 * time.Second
)

func jsonMarshal(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func (a *App) runFeed(ctx context.Context, f *source.Feed) {
	for {
		fc := a.Config().Feeds[f.ID]
		if fc.Enabled {
			err := a.PollFeed(ctx, f)
			if ctx.Err() != nil {
				return
			}
			a.recordResult(ctx, f.ID, err)
		}
		// 停用时也周期性醒来检查配置变化；保存配置会立即唤醒。
		wait := time.Duration(fc.IntervalSec) * time.Second
		if !fc.Enabled {
			wait = time.Minute
		}
		if !a.sleep(ctx, f.ID, wait) {
			return
		}
	}
}

// PollFeed 执行一轮：重试待推送 → 抓取 → 去重 → 规则 → AI → 入库 → 推送。
func (a *App) PollFeed(ctx context.Context, f *source.Feed) error {
	a.retryPendingItems(ctx, f)

	fctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	items, err := f.Fetch(fctx, a.HTTP)
	cancel()
	if err != nil {
		return fmt.Errorf("%s 抓取失败: %w", f.Name, err)
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Published.Before(items[j].Published) })

	guids := make([]string, len(items))
	for i, it := range items {
		guids[i] = it.GUID
	}
	known, err := a.Store.KnownGUIDs(ctx, f.ID, guids)
	if err != nil {
		return err
	}
	baselineKey := "baseline:" + f.ID
	_, hasBaseline, err := a.Store.Get(ctx, baselineKey)
	if err != nil {
		return err
	}

	newCount := 0
	now := time.Now()
	for _, it := range items {
		if known[it.GUID] {
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		newCount++
		if it.Published.IsZero() {
			it.Published = now
		}
		rec := &store.Item{
			Source: f.ID, GUID: it.GUID, Title: it.Title, Link: it.Link, Summary: it.Summary,
			Author: it.Author, Category: it.Category, Published: it.Published, Fetched: now,
			AIStatus: store.AISkipped, PushStatus: store.PushNone,
		}
		if !hasBaseline || now.Sub(it.Published) > itemMaxAge {
			rec.Status = store.StatusBaseline
			if _, err := a.Store.InsertItem(ctx, rec); err != nil {
				return err
			}
			continue
		}
		if err := a.processItem(ctx, f, it, rec); err != nil {
			return err
		}
	}
	if !hasBaseline {
		if err := a.Store.Set(ctx, baselineKey, now.Format(time.RFC3339)); err != nil {
			return err
		}
		a.Log("info", f.ID, fmt.Sprintf("首次扫描建立基线，共 %d 条", len(items)))
	} else if newCount > 0 {
		a.Log("info", f.ID, fmt.Sprintf("获取 %d 条，新增 %d 条", len(items), newCount))
	}
	a.updateStatus(f.ID, func(s *SourceStatus) { s.LastTotal, s.LastNew = len(items), newCount })
	return nil
}

// processItem 对一条新文章执行规则、AI 与推送决策，写库后尝试推送。
func (a *App) processItem(ctx context.Context, f *source.Feed, it source.Item, rec *store.Item) error {
	cfg := a.Config()
	fc := cfg.Feeds[f.ID]
	m := filter.MatchItem(it, fc.Rules, fc.PassAll)
	rec.RuleReason = m.Reason
	if !m.Matched {
		rec.Status = store.StatusFiltered
		_, err := a.Store.InsertItem(ctx, rec)
		return err
	}
	rec.Status = store.StatusMatched

	push := decide(ctx, a, cfg, fc, f, it, rec)
	// 未配置昵称时只在页面展示，不进入待重试队列。
	if push && cfg.Meow.Nickname != "" {
		rec.PushStatus = store.PushPending
	}
	inserted, err := a.Store.InsertItem(ctx, rec)
	if err != nil || !inserted {
		return err
	}
	a.Hub.Publish(Event{Kind: "item", ID: rec.ID})
	if rec.PushStatus == store.PushPending {
		a.pushItem(ctx, f, rec)
	}
	return nil
}

// decide 填充 AI 字段与最终分数，返回是否推送。
// AI 不可用（未配置 / 超额 / 调用失败）时按来源的 DegradePush 降级。
func decide(ctx context.Context, a *App, cfg *config.Config, fc config.Feed, f *source.Feed, it source.Item, rec *store.Item) bool {
	if !fc.UseAI {
		rec.Score = fc.Weight
		return true
	}
	if !cfg.AI.Ready() {
		rec.AIStatus = store.AIUnavailable
		rec.AIError = "AI 未启用或配置不完整"
		return fc.DegradePush
	}
	ok, err := a.takeAIQuota(ctx, cfg.AI.DailyLimit)
	if err != nil || !ok {
		rec.AIStatus = store.AIUnavailable
		rec.AIError = "已达每日调用上限"
		if err != nil {
			rec.AIError = err.Error()
		}
		return fc.DegradePush
	}
	category := it.Category
	if name, ok := f.Categories[category]; ok {
		category = name
	}
	v, err := a.AI.Judge(ctx, cfg.AI, ai.Input{
		SourceName: f.Name, Title: it.Title, Summary: it.Summary, Author: it.Author, Category: category, Published: it.Published,
	})
	if err != nil {
		rec.AIStatus = store.AIError
		rec.AIError = err.Error()
		a.Log("warn", "ai", fmt.Sprintf("甄别失败，已降级：%s（%s）", it.Title, err))
		return fc.DegradePush
	}
	rec.AIStatus = store.AIOK
	rec.AIRelevant, rec.AIKind, rec.AIMerchant = v.Relevant, v.Kind, v.Merchant
	rec.AISummary, rec.AIScore, rec.AIReason = v.Summary, v.Score, v.Reason
	rec.Score = v.Score * fc.Weight
	return v.Relevant && rec.Score >= cfg.PushThreshold
}

func (a *App) retryPendingItems(ctx context.Context, f *source.Feed) {
	// 未配置昵称时不重试，避免日志被同一原因刷屏；配置后自动补推。
	if a.Config().Meow.Nickname == "" {
		return
	}
	pending, err := a.Store.PendingItems(ctx, f.ID)
	if err != nil {
		a.Log("error", f.ID, err.Error())
		return
	}
	for _, rec := range pending {
		if ctx.Err() != nil {
			return
		}
		if time.Since(rec.Fetched) > pendingMaxAge {
			if err := a.Store.UpdateItemPush(ctx, rec.ID, store.PushDropped, "超过重试期限："+rec.PushError, time.Time{}); err != nil {
				a.Log("error", f.ID, err.Error())
			}
			continue
		}
		a.pushItem(ctx, f, rec)
	}
}

func (a *App) pushItem(ctx context.Context, f *source.Feed, rec *store.Item) {
	cfg := a.Config()
	err := a.Meow.Send(ctx, cfg.Meow.Nickname, FormatItem(f, rec, cfg.Meow.ShowLink))
	status, msg, at := store.PushSent, "", time.Now()
	switch {
	case err == nil:
		a.Log("info", f.ID, "推送成功 "+rec.Link)
	case errors.Is(err, notify.ErrRejected):
		status, msg, at = store.PushDropped, err.Error(), time.Time{}
		a.Log("warn", f.ID, "推送丢弃 "+rec.Link+"，"+err.Error())
	default:
		status, msg, at = store.PushPending, err.Error(), time.Time{}
		a.Log("error", f.ID, "推送失败 "+rec.Link+"，"+err.Error())
	}
	if uerr := a.Store.UpdateItemPush(ctx, rec.ID, status, msg, at); uerr != nil {
		a.Log("error", f.ID, uerr.Error())
	}
	a.Hub.Publish(Event{Kind: "item", ID: rec.ID})
}

// Degraded 表示需要 AI 但未经甄别。
func Degraded(rec *store.Item) bool {
	return rec.AIStatus == store.AIError || rec.AIStatus == store.AIUnavailable
}

func FormatItem(f *source.Feed, rec *store.Item, showLink bool) notify.Message {
	title := rec.Title
	if Degraded(rec) {
		title = "〔未甄别〕" + title
	}
	var lines []string
	head := "📌 " + f.Name
	if rec.Category != "" {
		cat := rec.Category
		if name, ok := f.Categories[cat]; ok {
			cat = name
		}
		head += " · " + cat
	}
	if rec.Author != "" {
		head += " · 👤 " + rec.Author
	}
	lines = append(lines, head)
	if rec.AIStatus == store.AIOK {
		lines = append(lines, fmt.Sprintf("🤖 %s（%s · %.2f）", rec.AISummary, ai.KindNames[rec.AIKind], rec.Score))
	} else {
		lines = append(lines, "📝 "+source.Truncate(rec.Summary, 120))
	}
	if rec.RuleReason != "" && rec.RuleReason != "全部接收" {
		lines = append(lines, "🎯 "+rec.RuleReason)
	}
	lines = append(lines, "🕒 "+rec.Published.In(CST).Format("01-02 15:04"))
	if showLink && rec.Link != "" {
		lines = append(lines, "🔗 "+rec.Link)
	}
	return notify.Message{Group: f.Name, Title: title, Body: strings.Join(lines, "\n"), URL: rec.Link, ImgURL: f.IconURL}
}
