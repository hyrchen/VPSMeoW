package app

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	// stockScopeKey 保存游标对应的商家集合；集合变化时由 switchStockScope 切换，新订阅的商家不回放历史。
	stockScopeKey = "stock_scope"
	stockWaitSec  = 30
)

// runStock 只为订阅涉及的商家做长轮询；没有时完全不请求事件接口。
func (a *App) runStock(ctx context.Context) {
	backoff := time.Second
	for {
		if len(a.StockPingMerchants()) == 0 {
			a.updateStatus("stock", func(s *SourceStatus) { s.LastError, s.Failures, s.FailingSince = "", 0, time.Time{} })
			// 订阅或目录变化时 会唤醒这里。
			if !a.sleep(ctx, "stock", time.Hour) {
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
// 长轮询期间订阅发生变化时会被立即打断，用新的商家集合重新请求。
func (a *App) PollStock(ctx context.Context, wait int) error {
	// 先清掉已有的唤醒信号：下面读到的就是最新配置，旧信号不应再打断本轮请求。
	select {
	case <-a.wake["stock"]:
	default:
	}
	merchants := a.StockPingMerchants()
	if len(merchants) == 0 {
		return nil
	}
	scope := strings.Join(merchants, ",")
	raw, ok, err := a.Store.Get(ctx, stockCursorKey)
	if err != nil {
		return err
	}
	savedScope, _, err := a.Store.Get(ctx, stockScopeKey)
	if err != nil {
		return err
	}
	cursor, _ := strconv.ParseInt(raw, 10, 64)
	if !ok {
		return a.resetStockBaseline(ctx, "首次启动建立基线", scope)
	}
	if savedScope != scope {
		return a.switchStockScope(ctx, cursor, savedScope, merchants)
	}

	pctx, cancel := context.WithTimeout(ctx, time.Duration(wait+20)*time.Second)
	defer cancel()
	go func() {
		// 保存配置会向 wake 发信号：取消当前长轮询，让新订阅立即生效。
		select {
		case <-pctx.Done():
		case <-a.wake["stock"]:
			cancel()
		}
	}()
	resp, err := a.StockPing.Events(pctx, cursor, wait, merchants)
	if err != nil {
		if pctx.Err() != nil && ctx.Err() == nil && !errors.Is(pctx.Err(), context.DeadlineExceeded) {
			return nil // 被配置变化打断，不算失败
		}
		return err
	}
	// 测试版 API 可能重置 seq：next 回退时重新建立基线。
	if resp.Next < cursor {
		return a.resetStockBaseline(ctx, fmt.Sprintf("检测到事件序号回退（%d → %d），重新建立基线", cursor, resp.Next), scope)
	}
	if err := a.processStockEvents(ctx, resp.Events); err != nil || ctx.Err() != nil {
		return err
	}
	if resp.Next != cursor {
		return a.Store.Set(ctx, stockCursorKey, strconv.FormatInt(resp.Next, 10))
	}
	return nil
}

// processStockEvents 记录一批事件，需要推送的标成 pending 后交给推送协程。按 seq 幂等，重复处理不会重复推送。
func (a *App) processStockEvents(ctx context.Context, events []source.StockEvent) error {
	cfg := a.Config()
	queued := map[string]bool{} // 本批已排队推送补货的产品，用于批内冷却
	pushes := 0
	for _, e := range events {
		if ctx.Err() != nil {
			return nil
		}
		push, err := a.handleStockEvent(ctx, cfg, e, queued)
		if err != nil {
			return err
		}
		if push {
			pushes++
			if e.Type == "restock" {
				queued[e.ID] = true
			}
		}
	}
	// 一轮的事件写完再唤醒推送协程，同一商家批量放货时可以合并成一条。
	if pushes > 0 {
		a.requestPush(ctx)
	}
	a.updateStatus("stock", func(s *SourceStatus) {
		s.LastNew = len(events)
		s.LastTotal += len(events)
	})
	return nil
}

// switchStockScope 处理监听商家集合的变化，同时满足两点：
// 新加入的商家不回放历史；继续保留的商家不丢事件。
// 带商家过滤时上游的 next 只前进到最后一条匹配的事件，游标可能远落后于全局最新序号，
// 因此不能直接带着旧游标请求新集合（会回放新商家的历史），也不能直接跳到最新（会丢保留商家的事件）。
// 做法：先取全局最新序号 L，再把保留商家在旧游标之后的事件取完，最后把游标设为 L。
// 取完之后、seq 大于 L 的事件下一轮会再次返回，按 seq 幂等不会重复推送。
// 中途失败时游标与范围都不变，下一轮重试。
func (a *App) switchStockScope(ctx context.Context, cursor int64, oldScope string, merchants []string) error {
	pctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	latest, err := a.StockPing.Events(pctx, -1, 0, nil)
	if err != nil {
		return err
	}
	old := strings.Split(oldScope, ",")
	var kept []string
	for _, m := range merchants {
		if slices.Contains(old, m) {
			kept = append(kept, m)
		}
	}
	// latest.Next < cursor 说明上游序号被重置，旧游标已无意义，直接以 L 为基线。
	if len(kept) > 0 && latest.Next >= cursor {
		for since := cursor; ; {
			resp, err := a.StockPing.Events(pctx, since, 0, kept)
			if err != nil {
				return err
			}
			if err := a.processStockEvents(ctx, resp.Events); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			if len(resp.Events) < source.EventsLimit || resp.Next <= since {
				break
			}
			since = resp.Next
		}
	}
	scope := strings.Join(merchants, ",")
	if err := a.Store.Set(ctx, stockCursorKey, strconv.FormatInt(latest.Next, 10)); err != nil {
		return err
	}
	if err := a.Store.Set(ctx, stockScopeKey, scope); err != nil {
		return err
	}
	a.Log("info", "stock", fmt.Sprintf("订阅范围变化，游标 %d，监听商家：%s", latest.Next, scope))
	return nil
}

func (a *App) resetStockBaseline(ctx context.Context, reason, scope string) error {
	pctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	resp, err := a.StockPing.Events(pctx, -1, 0, nil)
	if err != nil {
		return err
	}
	if err := a.Store.Set(ctx, stockCursorKey, strconv.FormatInt(resp.Next, 10)); err != nil {
		return err
	}
	if err := a.Store.Set(ctx, stockScopeKey, scope); err != nil {
		return err
	}
	a.Log("info", "stock", fmt.Sprintf("%s，游标 %d，监听商家：%s", reason, resp.Next, scope))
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

// handleStockEvent 记录事件并判断是否推送：需要推送的事件以 pending 状态写入，由推送协程发送。
// queued 为本批已排队推送补货的产品，用于批内冷却。
func (a *App) handleStockEvent(ctx context.Context, cfg *config.Config, e source.StockEvent, queued map[string]bool) (bool, error) {
	p := e.Product
	if p.Merchant == "" {
		p.Merchant = e.Merchant
	}
	p.MerchantName = a.merchantNameOf(p)
	p.SpecText = displaySpecText(p.SpecText)
	rec := &store.StockEvent{
		Seq: e.Seq, Type: e.Type, TS: e.Time(), ProductID: e.ID, Merchant: e.Merchant, MerchantName: p.MerchantName,
		Line: p.Line, Name: p.Name, SpecText: p.SpecText, URL: p.URL, Price: p.PriceText(), StockQty: eventQty(e), InStockSec: e.InStockSeconds,
		PushStatus: store.PushNone,
	}
	if rec.TS.IsZero() {
		rec.TS = time.Now()
	}
	e.Product = p
	a.applyEventToCatalog(e)
	m := filter.MatchStock(e, cfg)
	rec.Matched, rec.MatchReason, rec.Picked = m.Matched, m.Reason, m.Picked
	push := m.Push && cfg.Meow.Nickname != ""
	if push && cfg.Stock.StaleMin > 0 && time.Since(rec.TS) > time.Duration(cfg.Stock.StaleMin)*time.Minute {
		// 断线续传时拿到的旧补货已无时效价值。
		push, rec.MatchReason = false, m.Reason+"（已过期）"
	}
	if push && e.Type == "restock" && cfg.Stock.CooldownMin > 0 && queued[e.ID] {
		push, rec.MatchReason = false, m.Reason+"（冷却中）"
	}
	if push && e.Type == "restock" && cfg.Stock.CooldownMin > 0 {
		last, err := a.Store.LastStockPush(ctx, e.ID)
		if err != nil {
			return false, err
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
		return false, err
	}
	a.Hub.Publish(Event{Kind: "stock", ID: rec.Seq})
	return push, nil
}

// requestPush 通知推送协程有新的待推送事件。监控循环只负责写库，从不等待 MeoW：
// MeoW 慢或不可用时补货监控照常跑，事件留在 pending，由推送协程发送与重试。
func (a *App) requestPush(ctx context.Context) {
	if a.inlinePush {
		a.deliverPending(ctx)
		return
	}
	a.Wake("push")
}

// pushRetryInterval 为没有新事件时推送协程检查待推送（失败重试）的间隔。
const pushRetryInterval = time.Minute

// runStockPush 是唯一发送补货类推送的协程：收到唤醒立即发送，否则每分钟重试一次失败的推送。
func (a *App) runStockPush(ctx context.Context) {
	for {
		a.deliverPending(ctx)
		if !a.sleep(ctx, "push", pushRetryInterval) {
			return
		}
	}
}

// deliverPending 发送全部待推送事件（新事件与失败重试都走这里），同一商家的一批会合并。
// pushMu 保证同一时间只有一处在发，避免同一条事件被并发取到重复发送。
func (a *App) deliverPending(ctx context.Context) {
	a.pushMu.Lock()
	defer a.pushMu.Unlock()
	if a.Config().Meow.Nickname == "" {
		return
	}
	pending, err := a.Store.PendingStockEvents(ctx)
	if err != nil {
		a.Log("error", "stock", err.Error())
		return
	}
	// 时效关闭时一直重试；待推送事件最多保留 7 天（随库存事件一起清理）。
	stale := time.Duration(a.Config().Stock.StaleMin) * time.Minute
	var send []*store.StockEvent
	for _, rec := range pending {
		if stale > 0 && time.Since(rec.TS) > stale {
			if err := a.Store.UpdateStockPush(ctx, rec.Seq, store.PushDropped, "超过时效："+rec.PushError); err != nil {
				a.Log("error", "stock", err.Error())
			}
			continue
		}
		send = append(send, rec)
	}
	a.pushStockBatch(ctx, send)
}

// mergeMin：同一商家、同一类型在一批事件里达到这个数量时合并成一条推送。
const (
	mergeMin   = 3
	mergeShown = 5
)

// stockPush 是一条待发送的补货推送，可能包含多个事件。
type stockPush struct {
	events []*store.StockEvent
}

// planStockPushes 把一批待推送事件分组：单独订阅的套餐始终单独推送；
// 其余按（商家, 类型）归组，达到 mergeMin 个产品时合并为一条，否则逐条推送。
func planStockPushes(recs []*store.StockEvent) []stockPush {
	type key struct{ merchant, typ string }
	var order []key
	groups := map[key][]*store.StockEvent{}
	var out []stockPush
	for _, r := range recs {
		if r.Picked {
			out = append(out, stockPush{events: []*store.StockEvent{r}})
			continue
		}
		k := key{r.Merchant, r.Type}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}
	for _, k := range order {
		g := groups[k]
		// 同一产品在一批里重复出现时只保留最新一条用于展示，但全部事件都标记为已推送。
		products := map[string]bool{}
		for _, r := range g {
			products[r.ProductID] = true
		}
		// 新上架每个商家一条，不论几款都合并；改价同理，避免商家整体调价时连发。
		if len(products) >= mergeMin || k.typ == "new" || k.typ == "price" {
			out = append(out, stockPush{events: g})
			continue
		}
		for _, r := range g {
			out = append(out, stockPush{events: []*store.StockEvent{r}})
		}
	}
	return out
}

func (a *App) pushStockBatch(ctx context.Context, recs []*store.StockEvent) {
	if len(recs) == 0 {
		return
	}
	cfg := a.Config()
	for _, p := range planStockPushes(recs) {
		if ctx.Err() != nil {
			return
		}
		var msg notify.Message
		switch {
		case p.events[0].Type == "merchant":
			msg = FormatNewMerchant(p.events[0])
		case p.events[0].Type == "new":
			msg = FormatNewProducts(p.events, cfg.Meow.ShowLink)
		case p.events[0].Type == "price":
			msg = FormatPriceChanges(p.events, cfg.Meow.ShowLink)
		case len(p.events) == 1:
			msg = FormatStock(p.events[0], cfg.Meow.ShowLink)
		default:
			msg = FormatStockGroup(p.events, cfg.Meow.ShowLink)
		}
		err := a.Meow.Send(ctx, cfg.Meow.Nickname, msg)
		status, errMsg := store.PushSent, ""
		switch {
		case err == nil:
			a.Log("info", "stock", "推送成功 "+msg.Title)
		case errors.Is(err, notify.ErrRejected):
			status, errMsg = store.PushDropped, err.Error()
			a.Log("warn", "stock", "推送丢弃 "+msg.Title+"，"+err.Error())
		default:
			status, errMsg = store.PushPending, err.Error()
			a.Log("error", "stock", "推送失败 "+msg.Title+"，"+err.Error())
		}
		for _, rec := range p.events {
			if uerr := a.Store.UpdateStockPush(ctx, rec.Seq, status, errMsg); uerr != nil {
				a.Log("error", "stock", uerr.Error())
			}
			a.Hub.Publish(Event{Kind: "stock", ID: rec.Seq})
		}
	}
}

// FormatStock 生成单个套餐的补货 / 售罄推送：
// 标题“🟢 套餐｜商家 补货”，正文为配置与价格，以及剩余数量 / 有货时长 / 命中的规则。
func FormatStock(rec *store.StockEvent, showLink bool) notify.Message {
	icon, verb, img := "🟢", "补货", notify.IconRestock
	if rec.Type == "soldout" {
		icon, verb, img = "🔴", "售罄", notify.IconSoldout
	}
	title := stockTitle(icon, rec.MerchantName, verb, stockName(rec.Name, rec.Line), 1)
	lines := stockSpecLines(rec.SpecText, rec.Price, rec.Merchant == exchangeMerchant)
	var extra []string
	if rec.StockQty != nil {
		extra = append(extra, fmt.Sprintf("剩余 %d", *rec.StockQty))
	}
	if rec.Type == "soldout" && rec.InStockSec != nil {
		extra = append(extra, "本次有货 "+humanDuration(time.Duration(*rec.InStockSec)*time.Second))
	}
	if rec.Picked && rec.MatchReason != "" {
		extra = append(extra, "★ "+rec.MatchReason)
	}
	if len(extra) > 0 {
		lines = append(lines, strings.Join(extra, " · "))
	}
	if time.Since(rec.TS) > pushDelayNote {
		lines = append(lines, "⏳ 延迟推送，发生于 "+rec.TS.In(CST).Format("01-02 15:04"))
	}
	if showLink && rec.URL != "" {
		lines = append(lines, rec.URL)
	}
	return notify.Message{Category: notify.CatStock, Title: title, Body: strings.Join(lines, "\n"), URL: rec.URL, ImgURL: img}
}

// FormatStockGroup 把同一商家同一批的多个套餐合并为一条推送，最多列出 mergeShown 个。
func FormatStockGroup(recs []*store.StockEvent, showLink bool) notify.Message {
	// 每个产品取最后一条事件展示。
	seen := map[string]int{}
	var uniq []*store.StockEvent
	for _, r := range recs {
		if i, ok := seen[r.ProductID]; ok {
			uniq[i] = r
			continue
		}
		seen[r.ProductID] = len(uniq)
		uniq = append(uniq, r)
	}
	first := uniq[0]
	icon, verb, img := "🟢", "补货", notify.IconRestock
	if first.Type == "soldout" {
		icon, verb, img = "🔴", "售罄", notify.IconSoldout
	}
	title := stockTitle(icon, first.MerchantName, verb, stockName(first.Name, first.Line), len(uniq))
	var lines []string
	for i, r := range uniq {
		if i == mergeShown {
			lines = append(lines, fmt.Sprintf("……另有 %d 个", len(uniq)-mergeShown))
			break
		}
		line := joinNonEmpty(" · ", r.Name, Oneline(r.SpecText), r.Price)
		if showLink && r.URL != "" {
			line += "\n" + r.URL
		}
		lines = append(lines, line)
	}
	return notify.Message{Category: notify.CatStock, Title: title, Body: strings.Join(lines, "\n"), URL: first.URL, ImgURL: img}
}

// FormatNewMerchant 生成新商家推送：标题“🏪 新商家｜名称”，正文为套餐数与有货数。
func FormatNewMerchant(rec *store.StockEvent) notify.Message {
	lines := []string{"StockPing 新收录了这家商家：" + rec.SpecText}
	if time.Since(rec.TS) > pushDelayNote {
		lines = append(lines, "⏳ 延迟推送，发现于 "+rec.TS.In(CST).Format("01-02 15:04"))
	}
	img := notify.IconSoldout
	if rec.InStock {
		img = notify.IconRestock
	}
	return notify.Message{Category: notify.CatStock, Title: "🏪 新商家｜" + rec.Name, Body: strings.Join(lines, "\n"), ImgURL: img}
}

// FormatNewProducts 生成同一商家新上架套餐的推送，最多列出 mergeShown 个。
// 标题“🆕 套餐｜商家 新上架”（多个时为“🆕 套餐 等 N 款｜商家 新上架”）；
// 单个时正文按配置 / 价格 / 归属分几行，多个时每款一行。
func FormatNewProducts(recs []*store.StockEvent, showLink bool) notify.Message {
	first := recs[0]
	title := stockTitle("🆕", first.MerchantName, "新上架", stockName(first.Name, first.Line), len(recs))
	img := notify.IconSoldout
	for _, r := range recs {
		if r.InStock {
			img = notify.IconRestock
		}
	}
	var lines []string
	if len(recs) == 1 {
		r := first
		lines = stockSpecLines(r.SpecText, r.Price, r.Merchant == exchangeMerchant)
		state := stockState(r)
		if len(lines) == 0 {
			lines = append(lines, state)
		} else {
			lines[len(lines)-1] = joinNonEmpty(" · ", lines[len(lines)-1], state)
		}
		if showLink && r.URL != "" {
			lines = append(lines, r.URL)
		}
	} else {
		for i, r := range recs {
			if i == mergeShown {
				lines = append(lines, fmt.Sprintf("……另有 %d 个", len(recs)-mergeShown))
				break
			}
			line := joinNonEmpty(" · ", r.Name, Oneline(r.SpecText), r.Price, stockState(r))
			if showLink && r.URL != "" {
				line += "\n" + r.URL
			}
			lines = append(lines, line)
		}
	}
	if time.Since(first.TS) > pushDelayNote {
		lines = append(lines, "⏳ 延迟推送，发现于 "+first.TS.In(CST).Format("01-02 15:04"))
	}
	return notify.Message{Category: notify.CatStock, Title: title, Body: strings.Join(lines, "\n"), URL: first.URL, ImgURL: img}
}

// stockState 返回新上架推送里的库存状态文案。
func stockState(r *store.StockEvent) string {
	if r.InStock {
		return "有货"
	}
	return "暂无货"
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
