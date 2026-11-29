package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/filter"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

const (
	stockCursorKey = "stock_cursor"
	stockWaitSec   = 30
)

func (a *App) runStock(ctx context.Context) {
	backoff := time.Second
	for {
		sc := a.Config().Stock
		if !sc.Enabled {
			if !a.sleep(ctx, "stock", time.Minute) {
				return
			}
			continue
		}
		err := a.PollStock(ctx, stockWaitSec)
		if ctx.Err() != nil {
			return
		}
		a.recordResult(ctx, "stock", err)
		if err == nil {
			backoff = time.Second
			continue // 长轮询本身就是等待，成功后立即发起下一轮
		}
		if !a.sleep(ctx, "stock", backoff) {
			return
		}
		backoff = min(backoff*2, time.Minute)
	}
}

// PollStock 执行一次（长）轮询。游标保存在 kv 中，重启后从断点续传。
func (a *App) PollStock(ctx context.Context, wait int) error {
	a.retryPendingStock(ctx)

	raw, ok, err := a.Store.Get(ctx, stockCursorKey)
	if err != nil {
		return err
	}
	cursor, _ := strconv.ParseInt(raw, 10, 64)
	if !ok {
		// 首次启动：只取最新 next 作为基线，不回放历史事件。
		return a.resetStockBaseline(ctx, "首次启动建立基线")
	}

	pctx, cancel := context.WithTimeout(ctx, time.Duration(wait+20)*time.Second)
	resp, err := a.StockPing.Events(pctx, cursor, wait)
	cancel()
	if err != nil {
		return err
	}
	// 测试版 API 可能重置 seq：next 回退时重新建立基线。
	if resp.Next < cursor {
		return a.resetStockBaseline(ctx, fmt.Sprintf("检测到事件序号回退（%d → %d），重新建立基线", cursor, resp.Next))
	}
	cfg := a.Config()
	for _, e := range resp.Events {
		if ctx.Err() != nil {
			return nil
		}
		if err := a.handleStockEvent(ctx, cfg, e); err != nil {
			return err
		}
	}
	a.updateStatus("stock", func(s *SourceStatus) {
		s.LastNew = len(resp.Events)
		s.LastTotal += len(resp.Events)
	})
	if resp.Next != cursor {
		return a.Store.Set(ctx, stockCursorKey, strconv.FormatInt(resp.Next, 10))
	}
	return nil
}

func (a *App) resetStockBaseline(ctx context.Context, reason string) error {
	pctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	resp, err := a.StockPing.Events(pctx, -1, 0)
	if err != nil {
		return err
	}
	if err := a.Store.Set(ctx, stockCursorKey, strconv.FormatInt(resp.Next, 10)); err != nil {
		return err
	}
	a.Log("info", "stock", fmt.Sprintf("%s，游标 %d", reason, resp.Next))
	return nil
}

// eventQty 返回可信的剩余数量。事件里的 product 是抓取时的快照，stock_qty 会落后于
// 事件类型（实测补货事件带 0、售罄事件带 1），因此：售罄不显示数量，补货只保留正数。
func eventQty(e source.StockEvent) *int64 {
	q := e.Product.StockQty
	if e.Type != "restock" || q == nil || *q <= 0 {
		return nil
	}
	return q
}

func (a *App) handleStockEvent(ctx context.Context, cfg *config.Config, e source.StockEvent) error {
	p := e.Product
	rec := &store.StockEvent{
		Seq: e.Seq, Type: e.Type, TS: e.Time(), ProductID: e.ID, Merchant: e.Merchant, MerchantName: p.MerchantName,
		Line: p.Line, Name: p.Name, SpecText: p.SpecText, URL: p.URL, StockQty: eventQty(e), InStockSec: e.InStockSeconds,
		PushStatus: store.PushNone,
	}
	if rec.TS.IsZero() {
		rec.TS = time.Now()
	}
	m := filter.MatchStock(e, cfg.Stock)
	rec.Matched, rec.MatchReason = m.Matched, m.Reason
	push := m.Matched && cfg.Stock.Push && cfg.Meow.Nickname != ""
	if push && time.Since(rec.TS) > time.Duration(cfg.Stock.StaleMin)*time.Minute {
		// 断线续传时拿到的旧补货已无时效价值。
		push, rec.MatchReason = false, m.Reason+"（已过期）"
	}
	if push && e.Type == "restock" && cfg.Stock.CooldownMin > 0 {
		last, err := a.Store.LastStockPush(ctx, e.ID)
		if err != nil {
			return err
		}
		if !last.IsZero() && rec.TS.Sub(last) < time.Duration(cfg.Stock.CooldownMin)*time.Minute {
			push, rec.MatchReason = false, m.Reason+"（冷却中）"
		}
	}
	if push {
		rec.PushStatus = store.PushPending
	}
	inserted, err := a.Store.InsertStockEvent(ctx, rec)
	if err != nil || !inserted {
		return err
	}
	a.Hub.Publish(Event{Kind: "stock", ID: rec.Seq})
	if push {
		a.pushStock(ctx, rec)
	}
	return nil
}

func (a *App) retryPendingStock(ctx context.Context) {
	if a.Config().Meow.Nickname == "" {
		return
	}
	pending, err := a.Store.PendingStockEvents(ctx)
	if err != nil {
		a.Log("error", "stock", err.Error())
		return
	}
	stale := time.Duration(a.Config().Stock.StaleMin) * time.Minute
	for _, rec := range pending {
		if ctx.Err() != nil {
			return
		}
		if time.Since(rec.TS) > stale {
			if err := a.Store.UpdateStockPush(ctx, rec.Seq, store.PushDropped, "超过时效："+rec.PushError); err != nil {
				a.Log("error", "stock", err.Error())
			}
			continue
		}
		a.pushStock(ctx, rec)
	}
}

func (a *App) pushStock(ctx context.Context, rec *store.StockEvent) {
	cfg := a.Config()
	err := a.Meow.Send(ctx, cfg.Meow.Nickname, FormatStock(rec, cfg.Meow.ShowLink))
	status, msg := store.PushSent, ""
	switch {
	case err == nil:
		a.Log("info", "stock", fmt.Sprintf("推送成功 %s %s", rec.MerchantName, rec.Name))
	case errors.Is(err, notify.ErrRejected):
		status, msg = store.PushDropped, err.Error()
		a.Log("warn", "stock", "推送丢弃 "+rec.Name+"，"+err.Error())
	default:
		status, msg = store.PushPending, err.Error()
		a.Log("error", "stock", "推送失败 "+rec.Name+"，"+err.Error())
	}
	if uerr := a.Store.UpdateStockPush(ctx, rec.Seq, status, msg); uerr != nil {
		a.Log("error", "stock", uerr.Error())
	}
	a.Hub.Publish(Event{Kind: "stock", ID: rec.Seq})
}

func FormatStock(rec *store.StockEvent, showLink bool) notify.Message {
	icon, verb := "🟢", "补货"
	if rec.Type == "soldout" {
		icon, verb = "🔴", "售罄"
	}
	title := fmt.Sprintf("%s %s %s · %s", icon, verb, rec.MerchantName, rec.Name)
	lines := []string{joinNonEmpty(" · ", "📦 "+rec.SpecText, rec.Line)}
	if rec.StockQty != nil {
		lines = append(lines, fmt.Sprintf("🔢 剩余 %d", *rec.StockQty))
	}
	if rec.InStockSec != nil {
		lines = append(lines, "⏱ 本次有货 "+humanDuration(time.Duration(*rec.InStockSec)*time.Second))
	}
	if rec.MatchReason != "" && rec.MatchReason != "条件匹配" {
		lines = append(lines, "🎯 "+rec.MatchReason)
	}
	lines = append(lines, "🕒 "+rec.TS.In(CST).Format("01-02 15:04:05"))
	if showLink && rec.URL != "" {
		lines = append(lines, "🔗 "+rec.URL)
	}
	return notify.Message{Group: "补货", Title: title, Body: strings.Join(lines, "\n"), URL: rec.URL}
}

func humanDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d 分 %d 秒", int(d.Minutes()), int(d.Seconds())%60)
	default:
		return fmt.Sprintf("%d 小时 %d 分", int(d.Hours()), int(d.Minutes())%60)
	}
}
