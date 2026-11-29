// Package filter 实现文章规则集与库存条件匹配。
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

// MatchItem 规则语义沿用 SeedMeow：版块过滤与屏蔽词可否决一切；
// 关键词 / 组合词 / 正则 / 作者 / 版块推送为“或”关系。
// passAll 时跳过正向规则，直接视为命中。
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

// Describe 把存储的命中原因转成易读的文字，供页面和推送共用：
// "关键词:补货,库存 | 组合词:家+人" → "补货、库存（关键词）；家+人（组合词）"。
// 存储格式保持不变，旧记录无需迁移；没有“类型:值”结构的原因（如“版块过滤”）原样返回。
func Describe(reason string) string {
	parts := strings.Split(reason, " | ")
	for i, p := range parts {
		kind, val, ok := strings.Cut(p, ":")
		if !ok || kind == "" || val == "" {
			continue
		}
		if kind != "正则" { // 正则本身可能含逗号，不拆
			val = strings.ReplaceAll(val, ",", "、")
		}
		parts[i] = val + "（" + kind + "）"
	}
	return strings.Join(parts, "；")
}

// MatchStock 判断补货/售罄事件是否推送：关注的产品与订阅商家的产品推送，
// 售罄事件只在开启“售罄也推送”时推送。
func MatchStock(e source.StockEvent, s config.Stock) Result {
	var reason string
	switch {
	case slices.Contains(s.Watch, e.ID):
		reason = "关注产品"
	case slices.Contains(s.Subscribed, e.Merchant):
		reason = "订阅商家"
	default:
		return Result{Reason: "未订阅"}
	}
	if e.Type == "soldout" && !s.PushSoldout {
		return Result{Reason: reason + "（售罄不推送）"}
	}
	return Result{Matched: true, Reason: reason}
}
