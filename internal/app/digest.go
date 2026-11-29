package app

import (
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
	for {
		next := a.NextDigest()
		wait := time.Hour // 未配置时间时定期醒来检查配置
		if !next.IsZero() {
			wait = time.Until(next)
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
		if next.IsZero() {
			continue
		}
		if _, err := a.GenerateDigest(ctx, "schedule"); err != nil && ctx.Err() == nil {
			a.Log("error", "digest", "定时汇总失败："+err.Error())
		}
	}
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
	material := buildMaterial(start, end, items, events, cfg.Digest.MaxItems)
	actx, cancel := context.WithTimeout(ctx, time.Duration(cfg.AI.TimeoutSec)*time.Second+10*time.Second)
	content, err := a.AI.Summarize(actx, cfg.AI, cfg.Digest.Prompt, material)
	cancel()
	if err != nil {
		return nil, err
	}
	d := &store.Digest{
		CreatedAt: end, PeriodStart: start, PeriodEnd: end, ItemCount: len(items), StockCount: len(events),
		Content: content, Trigger: trigger, PushStatus: store.PushNone,
	}
	if err := a.Store.InsertDigest(ctx, d); err != nil {
		return nil, err
	}
	if err := a.Store.Set(ctx, digestLastKey, end.Format(time.RFC3339)); err != nil {
		return nil, err
	}
	a.Log("info", "digest", fmt.Sprintf("已生成汇总：%d 篇文章、%d 条补货事件", len(items), len(events)))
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
		status, msg = "failed", err.Error()
		a.Log("error", "digest", "汇总推送失败："+err.Error())
	}
	if uerr := a.Store.UpdateDigestPush(ctx, d.ID, status, msg); uerr != nil {
		a.Log("error", "digest", uerr.Error())
	}
	d.PushStatus, d.PushError = status, msg
}

// buildMaterial 把素材整理成给 AI 的纯文本。补货事件按商家归并成一行一个产品，
// 文章按来源分组；总条数超过 maxItems 时优先保留最新的。
func buildMaterial(start, end time.Time, items []*store.Item, events []*store.StockEvent, maxItems int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "时间范围：%s 至 %s（北京时间）\n\n", start.In(CST).Format("01-02 15:04"), end.In(CST).Format("01-02 15:04"))

	if len(events) > 0 {
		b.WriteString("【补货事件】\n")
		lines := stockLines(events)
		if len(lines) > maxItems/2 {
			lines = lines[len(lines)-maxItems/2:]
		}
		for _, l := range lines {
			b.WriteString(l)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}

	budget := maxItems
	if len(events) > 0 {
		budget = maxItems - min(len(stockLines(events)), maxItems/2)
	}
	if len(items) > budget {
		items = items[len(items)-budget:]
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
	return strings.TrimSpace(b.String())
}

// stockLines 把事件按产品归并：每个产品一行，记录补货次数、最后状态和时间。
func stockLines(events []*store.StockEvent) []string {
	type agg struct {
		e        *store.StockEvent
		restocks int
		first    time.Time
	}
	order := []string{}
	m := map[string]*agg{}
	for _, e := range events {
		g, ok := m[e.ProductID]
		if !ok {
			g = &agg{first: e.TS}
			m[e.ProductID] = g
			order = append(order, e.ProductID)
		}
		g.e = e
		if e.Type == "restock" {
			g.restocks++
		}
	}
	var out []string
	for _, id := range order {
		g := m[id]
		state := "目前有货"
		if g.e.Type == "soldout" {
			state = "已售罄"
			if g.e.InStockSec != nil {
				state += "（本次有货 " + humanDuration(time.Duration(*g.e.InStockSec)*time.Second) + "）"
			}
		}
		spec := g.e.SpecText
		if spec != "" {
			spec = " " + spec
		}
		out = append(out, fmt.Sprintf("- %s %s%s：补货 %d 次，%s，最后变化 %s %s",
			g.e.MerchantName, g.e.Name, spec, g.restocks, state, g.e.TS.In(CST).Format("01-02 15:04"), g.e.URL))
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
