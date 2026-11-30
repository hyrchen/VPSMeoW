package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 定时综合汇总：在每天配置的时间点，把上次汇总以来的命中文章与补货事件整理成素材，
// 交给 AI 按提示词生成一段文字，保存并推送到 MeoW。

const (
	digestLastKey = "digest_last" // 上次汇总的截止时间（RFC3339）
	// digestMaxPeriod 限制单次素材的时间跨度，避免停机很久后第一次汇总塞入过多旧内容。
	digestMaxPeriod = 48 * time.Hour
	summaryChars    = 160
)

var digestMu sync.Mutex // 定时与手动触发不并发生成

// nextDigestTime 返回 after 之后最近的一个汇总时间点；times 为空时返回零值。
func nextDigestTime(times []string, after time.Time) time.Time {
	var mins []int
	for _, t := range times {
		if m, err := config.ParseClock(t); err == nil {
			mins = append(mins, m)
		}
	}
	if len(mins) == 0 {
		return time.Time{}
	}
	slices.Sort(mins)
	local := after.In(CST)
	day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, CST)
	for d := 0; d < 2; d++ {
		for _, m := range mins {
			t := day.AddDate(0, 0, d).Add(time.Duration(m) * time.Minute)
			if t.After(after) {
				return t
			}
		}
	}
	return time.Time{}
}

func (a *App) runDigest(ctx context.Context) {
	retry := 0 // 本时间点已重试的次数
	var retryAt time.Time
	for {
		pending := a.retryPendingDigests(ctx)
		if !a.Config().Digest.Enabled {
			retry, retryAt = 0, time.Time{} // 定时简报被关闭，不再重试
		}
		next := a.NextDigest()
		if !retryAt.IsZero() && (next.IsZero() || retryAt.Before(next)) {
			next = retryAt // 失败重试排在下一个定时点之前
		}
		wait := time.Hour // 未配置时间时定期醒来检查配置
		if !next.IsZero() {
			wait = time.Until(next)
		}
		if pending {
			wait = min(wait, digestPushRetry) // 有推送失败的简报时提前醒来补推
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-a.wake["digest"]:
			t.Stop()
			continue // 配置变化，重新计算下一个时间点
		case <-t.C:
		}
		if next.IsZero() || time.Now().Before(next) {
			continue // 只是为补推提前醒来
		}
		_, err := a.GenerateDigest(ctx, "schedule")
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			retry, retryAt = 0, time.Time{}
			continue
		}
		retry++
		if retry > len(digestRetryDelays) {
			a.Log("error", "digest", fmt.Sprintf("定时汇总失败，已重试 %d 次，放弃本次：%s", len(digestRetryDelays), err))
			if a.Config().Meow.NotifyErrors {
				a.notifySystem(ctx, "⚠️ 简报生成失败", fmt.Sprintf("已重试 %d 次仍失败：%s\n这段时间的内容会并入下一次简报。", len(digestRetryDelays), source.Truncate(err.Error(), 120)))
			}
			retry, retryAt = 0, time.Time{}
			continue
		}
		d := digestRetryDelays[retry-1]
		retryAt = time.Now().Add(d)
		a.Log("error", "digest", fmt.Sprintf("定时汇总失败，%s后重试：%s", humanDuration(d), err))
	}
}

// digestRetryDelays 为定时汇总失败后的重试间隔，逐次拉长。
var digestRetryDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// digestPushRetry 为简报推送失败后的补推间隔。
const digestPushRetry = 5 * time.Minute

// retryPendingDigests 补推之前推送失败的汇总；超过 pendingMaxAge 的放弃。返回是否仍有待补推的。
func (a *App) retryPendingDigests(ctx context.Context) bool {
	if a.Config().Meow.Nickname == "" {
		return false
	}
	list, err := a.Store.PendingDigests(ctx)
	if err != nil {
		a.Log("error", "digest", err.Error())
		return false
	}
	left := false
	for _, d := range list {
		if ctx.Err() != nil {
			return false
		}
		if time.Since(d.CreatedAt) > pendingMaxAge {
			if err := a.Store.UpdateDigestPush(ctx, d.ID, store.PushDropped, "超过重试期限："+d.PushError); err != nil {
				a.Log("error", "digest", err.Error())
			}
			continue
		}
		a.pushDigest(ctx, d)
		left = left || d.PushStatus == store.PushPending
	}
	return left
}

// GenerateDigest 生成一次汇总并推送。trigger 为 schedule 或 manual。
// 没有新内容时不调用 AI，返回 nil, nil。
func (a *App) GenerateDigest(ctx context.Context, trigger string) (*store.Digest, error) {
	digestMu.Lock()
	defer digestMu.Unlock()
	cfg := a.Config()
	if !cfg.AI.Ready() {
		return nil, errors.New("AI 未启用或配置不完整，请先在设置页填写接口")
	}
	// 截止时间取上一个整秒：存储时间精确到秒，这一秒内的数据此时已全部写入，
	// 配合 (start, end] 区间，相邻两次汇总不会重复也不会遗漏。
	end := time.Now().Truncate(time.Second).Add(-time.Second)
	start := end.Add(-24 * time.Hour)
	if raw, ok, err := a.Store.Get(ctx, digestLastKey); err != nil {
		return nil, err
	} else if ok {
		if t, err := time.Parse(time.RFC3339, raw); err == nil {
			start = t
		}
	}
	if end.Sub(start) > digestMaxPeriod {
		start = end.Add(-digestMaxPeriod)
	}
	items, err := a.Store.ItemsBetween(ctx, start, end)
	if err != nil {
		return nil, err
	}
	events, err := a.Store.StockBetween(ctx, start, end)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 && len(events) == 0 {
		a.Log("info", "digest", "上次汇总以来没有新内容，跳过")
		return nil, a.Store.Set(ctx, digestLastKey, end.Format(time.RFC3339))
	}
	mat := buildMaterial(start, end, items, events, cfg.Digest.MaxItems)
	actx, cancel := context.WithTimeout(ctx, time.Duration(cfg.AI.TimeoutSec)*time.Second+10*time.Second)
	content, err := a.AI.Summarize(actx, cfg.AI, cfg.Digest.Prompt, mat.text)
	cancel()
	if err != nil {
		return nil, err
	}
	// 计数为实际交给 AI 的条数，与简报内容一致。
	d := &store.Digest{
		CreatedAt: end, PeriodStart: start, PeriodEnd: end, ItemCount: mat.items, StockCount: mat.events,
		Content: content, Trigger: trigger, PushStatus: store.PushNone,
	}
	if err := a.Store.InsertDigest(ctx, d); err != nil {
		return nil, err
	}
	if err := a.Store.Set(ctx, digestLastKey, end.Format(time.RFC3339)); err != nil {
		return nil, err
	}
	msg := fmt.Sprintf("已生成汇总：%d 篇文章、%d 条补货事件", mat.items, mat.events)
	if mat.omitItems+mat.omitStocks > 0 {
		msg += fmt.Sprintf("（超出素材上限，省略 %d 篇文章、%d 个产品，可在设置中调大上限）", mat.omitItems, mat.omitStocks)
	}
	a.Log("info", "digest", msg)
	a.Hub.Publish(Event{Kind: "digest", ID: d.ID})
	if cfg.Digest.Push && cfg.Meow.Nickname != "" {
		a.pushDigest(ctx, d)
	}
	return d, nil
}

// digestTitle：定时生成的按时段叫早报 / 晚报，手动生成的叫简报。
func digestTitle(d *store.Digest) string {
	if d.Trigger != "schedule" {
		return "📰 VPS 简报"
	}
	if d.CreatedAt.In(CST).Hour() < 12 {
		return "📰 VPS 早报"
	}
	return "📰 VPS 晚报"
}

func (a *App) pushDigest(ctx context.Context, d *store.Digest) {
	cfg := a.Config()
	err := a.Meow.Send(ctx, cfg.Meow.Nickname, notify.Message{
		Category: notify.CatDigest, Title: digestTitle(d), Body: d.Content, URL: "", ImgURL: notify.IconDigest,
	})
	status, msg := store.PushSent, ""
	switch {
	case err == nil:
	case errors.Is(err, notify.ErrRejected):
		status, msg = store.PushDropped, err.Error()
	default:
		status, msg = store.PushPending, err.Error() // 由 runDigest 定期补推
		a.Log("error", "digest", "汇总推送失败，稍后重试："+err.Error())
	}
	if uerr := a.Store.UpdateDigestPush(ctx, d.ID, status, msg); uerr != nil {
		a.Log("error", "digest", uerr.Error())
	}
	d.PushStatus, d.PushError = status, msg
}

// material 为交给 AI 的素材及其实际包含的条数。
type material struct {
	text       string
	items      int // 实际包含的文章数
	events     int // 实际包含的补货事件数（按产品归并前）
	omitItems  int // 因超出上限省略的文章数
	omitStocks int // 因超出上限省略的产品数
}

// buildMaterial 把素材整理成给 AI 的纯文本。补货事件按产品归并成一行，最多占一半上限；
// 文章按来源分组。超出上限时保留最新的，并在素材中注明省略了多少，让 AI 与读者都知道并不完整。
func buildMaterial(start, end time.Time, items []*store.Item, events []*store.StockEvent, maxItems int) material {
	var m material
	var b strings.Builder
	fmt.Fprintf(&b, "时间范围：%s 至 %s（北京时间）\n\n", start.In(CST).Format("01-02 15:04"), end.In(CST).Format("01-02 15:04"))

	lines := stockLines(events)
	if len(lines) > maxItems/2 {
		m.omitStocks = len(lines) - maxItems/2
		lines = lines[m.omitStocks:]
	}
	for _, l := range lines {
		m.events += l.events
	}
	if len(lines) > 0 {
		b.WriteString("【补货与新上架】\n")
		if m.omitStocks > 0 {
			fmt.Fprintf(&b, "（另有 %d 个产品的较早变化因篇幅省略）\n", m.omitStocks)
		}
		for _, l := range lines {
			b.WriteString(l.text)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}

	if budget := maxItems - len(lines); len(items) > budget {
		m.omitItems = len(items) - budget
		items = items[m.omitItems:]
	}
	m.items = len(items)
	if m.omitItems > 0 {
		fmt.Fprintf(&b, "（另有 %d 篇较早的文章因篇幅省略）\n\n", m.omitItems)
	}
	bySource := map[string][]*store.Item{}
	for _, it := range items {
		bySource[it.Source] = append(bySource[it.Source], it)
	}
	for _, f := range source.Feeds {
		list := bySource[f.ID]
		if len(list) == 0 {
			continue
		}
		fmt.Fprintf(&b, "【%s】\n", f.Name)
		for _, it := range list {
			meta := []string{it.Published.In(CST).Format("01-02 15:04")}
			if it.Category != "" {
				cat := it.Category
				if n, ok := f.Categories[cat]; ok {
					cat = n
				}
				meta = append(meta, cat)
			}
			if it.Author != "" {
				meta = append(meta, "@"+it.Author)
			}
			fmt.Fprintf(&b, "- %s（%s）\n", it.Title, strings.Join(meta, " · "))
			if s := source.Truncate(it.Summary, summaryChars); s != "" {
				fmt.Fprintf(&b, "  %s\n", s)
			}
			if it.Link != "" {
				fmt.Fprintf(&b, "  %s\n", it.Link)
			}
		}
		b.WriteByte('\n')
	}
	m.text = strings.TrimSpace(b.String())
	return m
}

type stockLine struct {
	text   string
	events int // 归并进这一行的事件数
}

// stockLines 把事件按产品归并：每个产品一行，记录补货次数、最后状态和时间；按最后变化排序，最新的在后。
func stockLines(events []*store.StockEvent) []stockLine {
	type agg struct {
		e          *store.StockEvent
		restocks   int
		n          int
		isNew      bool // 期间内新上架
		isMerchant bool // 新商家（ProductID 为 merchant:ID）
		newStock   bool // 新上架时有货
	}
	order := []string{}
	m := map[string]*agg{}
	for _, e := range events {
		g, ok := m[e.ProductID]
		if !ok {
			g = &agg{}
			m[e.ProductID] = g
			order = append(order, e.ProductID)
		}
		g.n++
		if e.Type == "merchant" {
			g.e, g.isMerchant = e, true
			continue
		}
		if e.Type == "new" {
			// 新上架只记标记，不覆盖最后状态：之后若有补货 / 售罄，以那些为准。
			g.isNew, g.newStock = true, e.InStock
			if g.e == nil {
				g.e = e
			}
			continue
		}
		g.e = e
		if e.Type == "restock" {
			g.restocks++
		}
	}
	// 截断时保留最新的：按最后一条事件的时间排序（新上架为本地事件，序号与上游不在同一条线上）。
	slices.SortStableFunc(order, func(x, y string) int {
		if c := m[x].e.TS.Compare(m[y].e.TS); c != 0 {
			return c
		}
		return cmp.Compare(m[x].e.Seq, m[y].e.Seq)
	})
	var out []stockLine
	for _, id := range order {
		g := m[id]
		if g.isMerchant {
			out = append(out, stockLine{events: g.n, text: fmt.Sprintf("- 新商家 %s：%s，发现于 %s", g.e.MerchantName, g.e.SpecText, g.e.TS.In(CST).Format("01-02 15:04"))})
			continue
		}
		state := "目前有货"
		switch {
		case g.e.Type == "soldout":
			state = "已售罄"
			if g.e.InStockSec != nil {
				state += "（本次有货 " + humanDuration(time.Duration(*g.e.InStockSec)*time.Second) + "）"
			}
		case g.e.Type == "new" && !g.newStock:
			state = "暂无货"
		}
		desc := joinNonEmpty(" ", g.e.SpecText, g.e.Price)
		if desc != "" {
			desc = " " + desc
		}
		what := fmt.Sprintf("补货 %d 次", g.restocks)
		if g.isNew {
			what = "新上架"
			if g.restocks > 0 {
				what += fmt.Sprintf("，补货 %d 次", g.restocks)
			}
		}
		out = append(out, stockLine{events: g.n, text: fmt.Sprintf("- %s %s%s：%s，%s，最后变化 %s %s",
			g.e.MerchantName, g.e.Name, desc, what, state, g.e.TS.In(CST).Format("01-02 15:04"), g.e.URL)})
	}
	return out
}

// NextDigest 返回下一次定时汇总的时间；未启用或未配置时间时返回零值。
func (a *App) NextDigest() time.Time {
	d := a.Config().Digest
	if !d.Enabled {
		return time.Time{}
	}
	return nextDigestTime(d.Times, time.Now())
}
