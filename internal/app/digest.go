package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/filter"
	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 定时综合汇总：在每天配置的时间点，把上次汇总以来的命中文章与补货事件整理成素材，
// 交给 AI 按提示词生成一段文字，保存并推送到 MeoW。

const (
	digestLastKey = "digest_last" // 上次汇总的截止时间（RFC3339）
	summaryChars  = 120
)

// DigestOptions 为一次汇总的素材选取方式。
//   - 定时（Trigger 为 schedule）：区间为“上次定时简报以来”，最长 Hours 小时；条数按设置。
//   - 手动：区间为最近 Hours 小时，不影响定时简报的区间；Hours 与条数可在生成时临时修改。
type DigestOptions struct {
	Trigger     string // schedule | manual
	Hours       int
	MaxArticles int
	MaxStocks   int
	Push        bool // 手动生成后立即推送（定时简报按设置里的开关走）
}

// ScheduleOptions 返回定时简报的素材选取方式（取自设置）。
func (a *App) ScheduleOptions() DigestOptions {
	d := a.Config().Digest
	return DigestOptions{Trigger: "schedule", Hours: d.MaxHours, MaxArticles: d.MaxArticles, MaxStocks: d.MaxStocks}
}

// ManualOptions 返回手动生成的默认素材选取方式（取自设置）。
func (a *App) ManualOptions() DigestOptions {
	d := a.Config().Digest
	return DigestOptions{Trigger: "manual", Hours: d.ManualHours, MaxArticles: d.MaxArticles, MaxStocks: d.MaxStocks}
}

// Validate 校验素材选取方式的取值范围。
func (o DigestOptions) Validate() error {
	if o.Hours < 1 || o.Hours > config.MaxDigestHours {
		return fmt.Errorf("时间范围必须在 1–%d 小时之间", config.MaxDigestHours)
	}
	return config.ValidateDigestLimits(o.MaxArticles, o.MaxStocks)
}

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
		_, err := a.GenerateDigest(ctx, a.ScheduleOptions())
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

// digestWindow 返回本次汇总的素材区间 (start, end]，规则见 DigestOptions。
// 截止时间取上一个整秒：存储时间精确到秒，这一秒内的数据此时已全部写入，
// 配合左开右闭区间，相邻两次定时汇总不会重复也不会遗漏。
func (a *App) digestWindow(ctx context.Context, o DigestOptions) (start, end time.Time, err error) {
	end = time.Now().Truncate(time.Second).Add(-time.Second)
	limit := end.Add(-time.Duration(o.Hours) * time.Hour)
	if o.Trigger != "schedule" {
		return limit, end, nil
	}
	start = end.Add(-24 * time.Hour) // 从未生成过定时简报时
	raw, ok, err := a.Store.Get(ctx, digestLastKey)
	if err != nil {
		return start, end, err
	}
	if ok {
		if t, perr := time.Parse(time.RFC3339, raw); perr == nil {
			start = t
		}
	}
	if start.Before(limit) {
		start = limit
	}
	return start, end, nil
}

// loadMaterial 按选取方式取素材并整理成给 AI 的文本。
func (a *App) loadMaterial(ctx context.Context, o DigestOptions) (material, error) {
	start, end, err := a.digestWindow(ctx, o)
	if err != nil {
		return material{}, err
	}
	items, err := a.Store.ItemsBetween(ctx, start, end)
	if err != nil {
		return material{}, err
	}
	events, err := a.Store.StockBetween(ctx, start, end)
	if err != nil {
		return material{}, err
	}
	return buildMaterial(start, end, items, events, o.MaxArticles, o.MaxStocks), nil
}

// MaterialPreview 为素材预览的结果。
type MaterialPreview struct {
	Text                  string
	Start, End            time.Time
	Articles, Products    int // 实际包含的文章篇数（合并同标题后）与套餐数
	OmitItems, OmitStocks int
}

// PreviewMaterial 返回按选取方式此刻会交给 AI 的素材（不调用 AI、不改变任何状态）。没有素材时 Text 为空。
func (a *App) PreviewMaterial(ctx context.Context, o DigestOptions) (*MaterialPreview, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	m, err := a.loadMaterial(ctx, o)
	if err != nil {
		return nil, err
	}
	p := &MaterialPreview{Start: m.start, End: m.end, Articles: m.items - m.dupItems, Products: m.products, OmitItems: m.omitItems, OmitStocks: m.omitStocks}
	if !m.empty() {
		p.Text = m.text
	}
	return p, nil
}

// GenerateDigest 按选取方式生成一次汇总。
// 定时生成按设置推送；手动生成只是预览，不推送（可在简报页点“推送”）。
// 没有新内容时不调用 AI，返回 nil, nil。
func (a *App) GenerateDigest(ctx context.Context, o DigestOptions) (*store.Digest, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	digestMu.Lock()
	defer digestMu.Unlock()
	cfg := a.Config()
	if !cfg.AI.Ready() {
		return nil, errors.New("AI 未启用或配置不完整，请先在设置页填写接口")
	}
	scheduled := o.Trigger == "schedule"
	mat, err := a.loadMaterial(ctx, o)
	if err != nil {
		return nil, err
	}
	start, end := mat.start, mat.end
	if mat.empty() {
		if !scheduled {
			return nil, nil
		}
		a.Log("info", "digest", "上次汇总以来没有新内容，跳过")
		return nil, a.Store.Set(ctx, digestLastKey, end.Format(time.RFC3339))
	}
	actx, cancel := context.WithTimeout(ctx, time.Duration(cfg.AI.TimeoutSec)*time.Second+10*time.Second)
	res, err := a.AI.Summarize(actx, cfg.AI, promptWithFocus(cfg), mat.text)
	cancel()
	if err != nil {
		return nil, err
	}
	// 计数为实际交给 AI 的条数，与简报内容一致。
	d := &store.Digest{
		CreatedAt: end, PeriodStart: start, PeriodEnd: end, ItemCount: mat.items, StockCount: mat.events,
		Content: cleanDigest(res.Content), Trigger: o.Trigger, PushStatus: store.PushNone,
		Material: mat.text, Model: res.Model, PromptTokens: res.PromptTokens, CompletionTokens: res.CompletionTokens,
		DurationMS: res.Duration.Milliseconds(),
	}
	if err := a.Store.InsertDigest(ctx, d); err != nil {
		return nil, err
	}
	if scheduled {
		if err := a.Store.Set(ctx, digestLastKey, end.Format(time.RFC3339)); err != nil {
			return nil, err
		}
	}
	msg := fmt.Sprintf("已生成汇总：%d 篇文章、%d 条补货事件", mat.items, mat.events)
	if mat.omitItems+mat.omitStocks > 0 {
		msg += fmt.Sprintf("（超出素材上限，省略 %d 篇文章、%d 个套餐，可在设置中调大上限）", mat.omitItems, mat.omitStocks)
	}
	a.Log("info", "digest", msg)
	a.Hub.Publish(Event{Kind: "digest", ID: d.ID})
	if scheduled && cfg.Digest.Push && cfg.Meow.Nickname != "" {
		a.pushDigest(ctx, d)
	}
	return d, nil
}

// PushDigest 手动推送（或重新推送）一份简报。
func (a *App) PushDigest(ctx context.Context, id int64) (*store.Digest, error) {
	if a.Config().Meow.Nickname == "" {
		return nil, errors.New("还没有填写 MeoW 昵称，无法推送")
	}
	d, err := a.Store.GetDigest(ctx, id)
	if err != nil || d == nil {
		return nil, cmp.Or(err, errors.New("简报不存在或已删除"))
	}
	a.pushDigest(ctx, d)
	if d.PushStatus != store.PushSent {
		return d, errors.New("推送失败：" + d.PushError)
	}
	return d, nil
}

// cleanDigest 去掉模型常带的 Markdown 标记：推送与页面都按纯文本显示，** 和 ### 只会成为噪音。
// 只处理明确的标记，不改动正文里的数字、价格等内容。
func cleanDigest(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = mdLink.ReplaceAllString(s, "$1 $2")
	s = mdBold.ReplaceAllString(s, "$2")
	s = strings.ReplaceAll(s, "`", "")
	lines := strings.Split(s, "\n")
	out := lines[:0]
	blank := 0
	for _, l := range lines {
		l = strings.TrimRight(l, " \t")
		l = mdHeading.ReplaceAllString(l, "【$1】")
		l = mdBullet.ReplaceAllString(l, "$1· ")
		if strings.TrimSpace(l) == "---" || strings.TrimSpace(l) == "***" {
			l = ""
		}
		if l == "" {
			if blank++; blank > 1 {
				continue // 连续空行只留一行
			}
		} else {
			blank = 0
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

var (
	mdLink    = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^)\s]+)\)`)
	mdBold    = regexp.MustCompile(`(\*\*|__)([^*_\n]+?)(\*\*|__)`)
	mdHeading = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*#*$`)
	mdBullet  = regexp.MustCompile(`^(\s*)[-*+]\s+`)
)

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

// RuleFocus 返回按当前订阅规则整理的"用户关注侧重"，供设置页预览；没有启用的规则时返回空串。
func (a *App) RuleFocus() string {
	return ruleFocus(a.Config())
}

// promptWithFocus 在用户提示词后面附上按订阅规则整理出来的"用户关注侧重"。
// 用户改过的提示词也照样生效：这段说明自带口径，不依赖默认提示词的写法。
func promptWithFocus(cfg *config.Config) string {
	focus := ruleFocus(cfg)
	if focus == "" {
		return cfg.Digest.Prompt
	}
	return cfg.Digest.Prompt + "\n\n" + focus
}

// ruleFocus 把用户启用的订阅规则整理成侧重说明：勾了单条推送的是用户最在意的渠道，要展开写；
// 只用于简报的做概览。返回空串表示没有可用规则，不追加这一段。
func ruleFocus(cfg *config.Config) string {
	var lines []string
	for _, r := range cfg.ItemRules {
		if !r.Enabled {
			continue
		}
		weight := "概览"
		if r.Push {
			weight = "重点"
		}
		lines = append(lines, "- ["+weight+"] "+r.Name+"（来源 "+focusFeeds(r.Sources)+"；"+focusItemMatch(r)+"）")
	}
	if cfg.Stock.Enabled {
		if scope := focusStockScope(cfg.Subscription); scope != "" {
			lines = append(lines, "- [补货] "+scope)
		}
	}
	if cfg.Stock.Exchange.Enabled {
		lines = append(lines, "- [补货] "+exchangeName)
	}
	if len(lines) == 0 {
		return ""
	}
	head := "## 用户关注侧重\n" +
		"下面是按用户自己设置的订阅规则整理出来的侧重，用来决定各部分的详略：\n" +
		"- [重点] 的规则会逐条推送到手机，是用户最在意的渠道：命中的内容要展开写，说清是什么、有什么价值，不能只做一句话概括。\n" +
		"- [概览] 的规则只进简报，简要概括即可。\n" +
		"- [补货] 是用户盯着的机器，按上面的挑选标准处理。\n" +
		"- 重点渠道的内容即使不适合买（例如新品发布、测评结论），也要体现出来，不要因为“不值得买”就省略。"
	return head + "\n" + strings.Join(lines, "\n")
}

// focusFeeds 把来源 ID 换成名称，未指定来源时按全部来源说明。
func focusFeeds(ids []string) string {
	if len(ids) == 0 {
		return "全部来源"
	}
	var names []string
	for _, id := range ids {
		for _, f := range source.Feeds {
			if f.ID == id {
				names = append(names, f.Name)
			}
		}
	}
	if len(names) == 0 {
		return "全部来源"
	}
	return strings.Join(names, "、")
}

// focusItemMatch 用一句话说明文章规则的匹配条件，词表类最多列 6 个，其余只给条数。
func focusItemMatch(r config.ItemRule) string {
	var parts []string
	if r.PassAll {
		parts = append(parts, "该来源的全部文章")
	}
	if len(r.Match.Keywords) > 0 {
		parts = append(parts, "关键词 "+focusList(r.Match.Keywords))
	}
	if len(r.Match.Groups) > 0 {
		parts = append(parts, fmt.Sprintf("组合词 %d 组", len(r.Match.Groups)))
	}
	if len(r.Match.Regex) > 0 {
		parts = append(parts, fmt.Sprintf("正则 %d 条", len(r.Match.Regex)))
	}
	if len(r.Match.Authors) > 0 {
		parts = append(parts, "作者 "+focusList(r.Match.Authors))
	}
	if len(r.Match.PushCategories) > 0 {
		parts = append(parts, fmt.Sprintf("版块直接命中 %d 个", len(r.Match.PushCategories)))
	}
	if len(r.Match.Blocked) > 0 {
		parts = append(parts, "屏蔽词 "+focusList(r.Match.Blocked))
	}
	if len(parts) == 0 {
		return "不限条件"
	}
	return strings.Join(parts, "，")
}

// focusStockScope 只描述用户主动选择的范围，不把关键词命中的商家扩大成整家订阅。
func focusStockScope(r config.StockSubscription) string {
	var parts, series []string
	for _, s := range r.Series {
		series = append(series, s.Merchant+"/"+s.Line)
	}
	for _, group := range []struct {
		name   string
		values []string
	}{
		{"整家", r.Merchants}, {"系列", series}, {"单款", r.Products}, {"关键词", r.Keywords},
	} {
		if len(group.values) > 0 {
			parts = append(parts, group.name+" "+focusList(group.values))
		}
	}
	return strings.Join(parts, "，")
}

func focusList(items []string) string {
	const max = 6
	if len(items) <= max {
		return strings.Join(items, "、")
	}
	return strings.Join(items[:max], "、") + fmt.Sprintf(" 等 %d 个", len(items))
}

// material 为交给 AI 的素材及其实际包含的条数。
type material struct {
	text       string
	start, end time.Time
	items      int // 实际包含的文章数（含合并掉的重复标题）
	events     int // 实际包含的补货事件数（按产品归并前）
	products   int // 实际包含的产品行数
	dupItems   int // 标题重复而合并掉的文章数
	omitItems  int // 因超出上限省略的文章数
	omitStocks int // 因超出上限省略的产品数
}

func (m material) empty() bool { return m.items == 0 && m.events == 0 }

// buildMaterial 把素材整理成给 AI 的纯文本。补货事件按产品归并成一行，最多 maxStocks 行；
// 文章最多 maxArticles 篇，按来源分组，标题相同（忽略空格与标点）的合并成一条，并附上命中的规则条件。
// 超出上限时保留最新的，并在素材中注明省略了多少，让 AI 与读者都知道并不完整。
func buildMaterial(start, end time.Time, items []*store.Item, events []*store.StockEvent, maxArticles, maxStocks int) material {
	m := material{start: start, end: end}
	var body strings.Builder

	lines := stockLines(events)
	if len(lines) > maxStocks {
		m.omitStocks = len(lines) - maxStocks
		lines = lines[m.omitStocks:]
	}
	m.products = len(lines)
	for _, l := range lines {
		m.events += l.events
	}
	if len(lines) > 0 {
		body.WriteString("【补货、新上架与价格变动】（每行一个套餐：商家 套餐 配置 价格：期间变化，当前状态，最后变化时间 链接）\n")
		if m.omitStocks > 0 {
			fmt.Fprintf(&body, "（另有 %d 个产品的较早变化因篇幅省略）\n", m.omitStocks)
		}
		for _, l := range lines {
			body.WriteString(l.text)
			body.WriteByte('\n')
		}
		body.WriteByte('\n')
	}

	if len(items) > maxArticles {
		m.omitItems = len(items) - maxArticles
		items = items[m.omitItems:]
	}
	m.items = len(items)
	if m.omitItems > 0 {
		fmt.Fprintf(&body, "（另有 %d 篇较早的文章因篇幅省略）\n\n", m.omitItems)
	}
	bySource := map[string][]*store.Item{}
	for _, it := range items {
		bySource[it.Source] = append(bySource[it.Source], it)
	}
	for _, f := range source.Feeds {
		groups := dedupItems(bySource[f.ID])
		if len(groups) == 0 {
			continue
		}
		fmt.Fprintf(&body, "【%s】\n", f.Name)
		for _, g := range groups {
			it := g[0]
			m.dupItems += len(g) - 1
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
			if why := filter.Describe(filter.Conditions(it.RuleReason)); why != "" {
				meta = append(meta, "命中 "+why)
			}
			if len(g) > 1 {
				meta = append(meta, fmt.Sprintf("同标题 %d 帖", len(g)))
			}
			fmt.Fprintf(&body, "- %s（%s）\n", it.Title, strings.Join(meta, " · "))
			// 摘要与标题重复（短帖常见）时不再写一遍，省下篇幅。
			if s := source.Truncate(strings.TrimSpace(it.Summary), summaryChars); s != "" && !strings.HasPrefix(normTitle(s), normTitle(it.Title)) {
				fmt.Fprintf(&body, "  %s\n", s)
			}
			if it.Link != "" {
				fmt.Fprintf(&body, "  %s\n", it.Link)
			}
		}
		body.WriteByte('\n')
	}

	var b strings.Builder
	fmt.Fprintf(&b, "时间范围：%s 至 %s（北京时间）\n", start.In(CST).Format("01-02 15:04"), end.In(CST).Format("01-02 15:04"))
	fmt.Fprintf(&b, "共 %d 个套餐有库存或价格动态、%d 篇文章", m.products, m.items-m.dupItems)
	if m.dupItems > 0 {
		fmt.Fprintf(&b, "（已合并 %d 篇同标题帖子）", m.dupItems)
	}
	b.WriteString("\n\n")
	b.WriteString(body.String())
	m.text = strings.TrimSpace(b.String())
	return m
}

// dedupItems 把标题相同（忽略大小写、空格与标点）的文章归为一组，保持首次出现的顺序。
func dedupItems(items []*store.Item) [][]*store.Item {
	var out [][]*store.Item
	idx := map[string]int{}
	for _, it := range items {
		k := normTitle(it.Title)
		if i, ok := idx[k]; ok && k != "" {
			out[i] = append(out[i], it)
			continue
		}
		idx[k] = len(out)
		out = append(out, []*store.Item{it})
	}
	return out
}

// normTitle 只保留字母与数字并转小写，用于判断两个标题是否为同一件事。
func normTitle(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

type stockLine struct {
	text   string
	events int // 归并进这一行的事件数
}

// stockLines 把事件按产品归并：每个产品一行，记录补货次数、最后状态、改价与时间；按最后变化排序，最新的在后。
func stockLines(events []*store.StockEvent) []stockLine {
	type agg struct {
		e          *store.StockEvent
		restocks   int
		n          int
		isNew      bool // 期间内新上架
		isMerchant bool // 新商家（ProductID 为 merchant:ID）
		newStock   bool // 新上架时有货
		price      *store.StockEvent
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
		if e.Type == "price" {
			// 改价单独记：价格不是库存状态，多了它也不影响补货 / 售罄的判定。
			g.price = e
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
		case g.e.Type == "price":
			// 改价事件不改变库存状态，这里只能沿用快照里的有货标记。
			state = "暂无货"
			if g.e.InStock {
				state = "目前有货"
			}
		}
		desc := joinNonEmpty(" ", Oneline(g.e.SpecText), g.e.Price)
		if desc != "" {
			desc = " " + desc
		}
		what := fmt.Sprintf("补货 %d 次", g.restocks)
		if g.isNew {
			what = "新上架"
			if g.restocks > 0 {
				what += fmt.Sprintf("，补货 %d 次", g.restocks)
			}
		} else if g.e.Type == "price" {
			what = "价格变动"
		}
		if g.price != nil {
			what += "，价格 " + PriceDeltaText(g.price.OldPrice, g.price.Price)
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
