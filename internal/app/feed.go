package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/filter"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

const (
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

	// 博客文章可能在标注发布时间一天后才出现在订阅源中，给它们更长的时效窗口。
	maxAge := 24 * time.Hour
	if f.ID == config.MeowBlog || f.ID == config.GWVPS {
		maxAge = 72 * time.Hour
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
			PushStatus: store.PushNone,
		}
		if !hasBaseline || now.Sub(it.Published) > maxAge {
			rec.Status = store.StatusBaseline
			rec.RuleReason = "首次扫描"
			if hasBaseline {
				rec.RuleReason = fmt.Sprintf("发布已超过 %d 小时", maxAge/time.Hour)
			}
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

// processItem 用全部文章规则匹配一篇新文章：命中且有规则要求推送时单条推送；
// 命中的规则都不推送时，命中内容只进入文章历史和定时简报。
func (a *App) processItem(ctx context.Context, f *source.Feed, it source.Item, rec *store.Item) error {
	cfg := a.Config()
	m := filter.MatchRules(f.ID, it, cfg.ItemRules)
	rec.RuleReason = m.Reason
	if !m.Matched {
		rec.Status = store.StatusFiltered
		inserted, err := a.Store.InsertItem(ctx, rec)
		if err == nil && inserted {
			a.Hub.Publish(Event{Kind: "item", ID: rec.ID}) // 文章历史的“全部文章”“未命中”实时显示
		}
		return err
	}
	rec.Status = store.StatusMatched
	// 未配置昵称时只在页面展示，不进入待重试队列。
	if m.Push && cfg.Meow.Nickname != "" {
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

// pushDelayNote 推送晚于发布时间超过该值时（例如失败后补推），正文注明发布时间。
const pushDelayNote = 15 * time.Minute

// FormatItem 生成文章推送：标题为原文标题；正文依次为“版块 · 作者”、摘要、命中规则。
// 不写时间（MeoW 自带接收时间）和链接（点击通知即跳转），除非开启了“附带链接”。
func FormatItem(f *source.Feed, rec *store.Item, showLink bool) notify.Message {
	var lines []string
	var meta []string
	if rec.Category != "" {
		cat := rec.Category
		if name, ok := f.Categories[cat]; ok {
			cat = name
		}
		meta = append(meta, cat)
	}
	if rec.Author != "" {
		meta = append(meta, "@"+rec.Author)
	}
	if len(meta) > 0 {
		lines = append(lines, strings.Join(meta, " · "))
	}
	if s := source.Truncate(rec.Summary, 100); s != "" {
		lines = append(lines, s)
	}
	// 推送里只写命中的条件，不写规则名：全部接收的规则没有条件，不加这一行。
	if why := filter.Describe(filter.Conditions(rec.RuleReason)); why != "" {
		lines = append(lines, "🎯 "+why)
	}
	if !rec.Published.IsZero() && time.Since(rec.Published) > pushDelayNote {
		lines = append(lines, "⏳ 延迟推送，发布于 "+rec.Published.In(CST).Format("01-02 15:04"))
	}
	if showLink && rec.Link != "" {
		lines = append(lines, rec.Link)
	}
	return notify.Message{Category: f.Category, Title: rec.Title, Body: strings.Join(lines, "\n"), URL: rec.Link, ImgURL: f.IconURL}
}
