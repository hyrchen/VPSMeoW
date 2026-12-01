// Package filter 实现文章规则与补货规则的匹配。
package filter

import (
	"regexp"
	"slices"
	"strings"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
)

type Result struct {
	Matched bool
	Reason  string
}

func lowerContains(text, sub string) bool {
	return strings.Contains(text, strings.ToLower(strings.TrimSpace(sub)))
}

// MatchItem 判断一篇文章是否满足一条规则的条件。
// 版块过滤与屏蔽词可否决一切；关键词 / 组合词 / 正则 / 作者 / 版块推送为“或”关系。
// passAll 时跳过正向条件，直接视为命中。
func MatchItem(it source.Item, r config.Rules, passAll bool) Result {
	if len(r.Categories) > 0 && !slices.Contains(r.Categories, it.Category) {
		return Result{Reason: "版块过滤"}
	}
	var text string
	switch r.Scope {
	case "title":
		text = it.Title
	case "summary":
		text = it.Summary
	default:
		text = it.Title + "\n" + it.Summary
	}
	lower := strings.ToLower(text)
	for _, b := range r.Blocked {
		if strings.TrimSpace(b) != "" && lowerContains(lower, b) {
			return Result{Reason: "屏蔽词:" + b}
		}
	}
	if passAll {
		return Result{Matched: true, Reason: "全部接收"}
	}

	var reasons []string
	if slices.Contains(r.PushCategories, "all") || slices.Contains(r.PushCategories, it.Category) && it.Category != "" {
		reasons = append(reasons, "版块:"+it.Category)
	}
	for _, a := range r.Authors {
		if a != "" && strings.EqualFold(strings.TrimSpace(a), it.Author) {
			reasons = append(reasons, "作者:"+it.Author)
			break
		}
	}
	var kws []string
	for _, k := range r.Keywords {
		if strings.TrimSpace(k) != "" && lowerContains(lower, k) {
			kws = append(kws, k)
		}
	}
	if len(kws) > 0 {
		reasons = append(reasons, "关键词:"+strings.Join(kws, ","))
	}
	for _, g := range r.Groups {
		if len(g) > 0 && !slices.ContainsFunc(g, func(k string) bool { return !lowerContains(lower, k) }) {
			reasons = append(reasons, "组合词:"+strings.Join(g, "+"))
		}
	}
	for _, p := range r.Regex {
		// 配置保存时已校验，这里编译失败只可能是脏数据，跳过即可。
		if re, err := regexp.Compile("(?i)" + p); err == nil && re.MatchString(text) {
			reasons = append(reasons, "正则:"+p)
		}
	}
	if len(reasons) == 0 {
		return Result{Reason: "未命中"}
	}
	return Result{Matched: true, Reason: strings.Join(reasons, " | ")}
}

// ItemMatch 为一篇文章对全部规则的匹配结果。
type ItemMatch struct {
	Matched bool
	// Push：命中的规则里至少有一条要求单条推送。
	Push bool
	// Reason 为存储与展示用的命中原因：命中时列出规则名与命中条件，未命中时为“未命中任何规则”。
	Reason string
}

// MatchRules 用全部启用且作用于该来源的文章规则匹配一篇文章：命中任一条即为命中。
func MatchRules(src string, it source.Item, rules []config.ItemRule) ItemMatch {
	var m ItemMatch
	var parts []string
	for _, r := range rules {
		if !r.Enabled || !r.AppliesTo(src) {
			continue
		}
		res := MatchItem(it, r.Match, r.PassAll)
		if !res.Matched {
			continue
		}
		m.Matched = true
		m.Push = m.Push || r.Push
		part := "规则:" + r.Name
		if res.Reason != "全部接收" {
			part += " | " + res.Reason
		}
		parts = append(parts, part)
	}
	if !m.Matched {
		m.Reason = "未命中任何规则"
		return m
	}
	m.Reason = strings.Join(parts, " | ")
	return m
}

// Conditions 从命中原因里去掉规则名，只留命中的条件，并去重。
func Conditions(reason string) string {
	var out []string
	for _, p := range strings.Split(reason, " | ") {
		if p == "" || strings.HasPrefix(p, "规则:") || slices.Contains(out, p) {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, " | ")
}

// Explain 把存储的命中原因转成页面上的“命中：”文字。按规则分段：
// 有命中条件的规则只显示条件（条件本来就属于该规则，不再重复规则名），
// 全部接收的规则没有条件可列，显示“规则名（全部接收）”；相同的条件只出现一次。
// "规则:NodeSeek 规则 | 关键词:红包" → "红包（关键词）"；"规则:MeowVPS 全部文章" → "MeowVPS 全部文章（全部接收）"。
// 不以规则名开头的原因（如“未命中任何规则”）按 Describe 处理。
func Explain(reason string) string {
	if !strings.HasPrefix(reason, "规则:") {
		return Describe(reason)
	}
	var out []string
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	var rule string
	var conds []string
	flush := func() {
		if rule == "" {
			return
		}
		if len(conds) == 0 {
			add(rule + "（全部接收）")
		}
		for _, c := range conds {
			add(Describe(c))
		}
		rule, conds = "", nil
	}
	for _, p := range strings.Split(reason, " | ") {
		if name, ok := strings.CutPrefix(p, "规则:"); ok {
			flush()
			rule = name
			continue
		}
		if p != "" {
			conds = append(conds, p)
		}
	}
	flush()
	return strings.Join(out, "；")
}

// Describe 把存储的命中原因转成易读的文字，供页面和推送共用：
// "规则:默认 | 关键词:补货,库存 | 组合词:家+人" → "默认（规则）；补货、库存（关键词）；家+人（组合词）"。
// 没有“类型:值”结构的原因（如“版块过滤”）原样返回。
func Describe(reason string) string {
	parts := strings.Split(reason, " | ")
	for i, p := range parts {
		kind, val, ok := strings.Cut(p, ":")
		if !ok || kind == "" || val == "" {
			continue
		}
		if kind != "正则" && kind != "规则" { // 正则和规则名本身可能含逗号，不拆
			val = strings.ReplaceAll(val, ",", "、")
		}
		parts[i] = val + "（" + kind + "）"
	}
	return strings.Join(parts, "；")
}

// StockMatch 为一条补货事件的匹配结果。
type StockMatch struct {
	// Matched：有启用的规则覆盖这款套餐。历史里据此区分“规则涉及”与“规则外”。
	Matched bool
	// Push：覆盖它的规则要求推送这类事件。售罄、改价需要对应开关，补货与新上架默认推送。
	Push bool
	// Picked：有启用的规则单独选中了这款套餐（不是整家选中）。这类推送不和同商家其他套餐合并。
	Picked bool
	// Reason 为覆盖该套餐的启用规则名，售罄 / 改价不推送时附注原因。
	Reason string
}

// MatchStock 用启用的补货规则判断事件：任一规则覆盖该套餐即为命中（记入“规则涉及”）；
// 是否推送另算——售罄只在覆盖它的规则里有一条开启“售罄也推送”时推送，
// 改价（type=price）只在有一条规则开启“价格变动也推送”时推送。
func MatchStock(e source.StockEvent, rules []config.StockRule) StockMatch {
	var m StockMatch
	var names []string
	soldoutOK, priceOK := false, false
	for _, r := range rules {
		if !r.Enabled || !r.Covers(e.Merchant, e.ID) {
			continue
		}
		names = append(names, r.Name)
		soldoutOK = soldoutOK || r.PushSoldout
		priceOK = priceOK || r.PushPrice
		m.Picked = m.Picked || slices.Contains(r.Products, e.ID)
	}
	if len(names) == 0 {
		m.Reason = "不在任何规则内"
		return m
	}
	m.Matched = true
	m.Reason = strings.Join(names, "、")
	switch {
	case e.Type == "soldout" && !soldoutOK:
		m.Reason += "（售罄不推送）"
	case e.Type == "price" && !priceOK:
		m.Reason += "（价格变动不推送）"
	default:
		m.Push = true
	}
	return m
}
