// Package filter 实现文章规则集与库存条件匹配。
package filter

import (
	"fmt"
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

// MatchStock 判断补货/售罄事件是否需要推送。关注列表优先于其他条件。
func MatchStock(e source.StockEvent, s config.Stock) Result {
	p := e.Product
	if slices.Contains(s.Watch, p.ID) {
		return Result{Matched: true, Reason: "关注产品"}
	}
	if e.Type == "soldout" && !s.PushSoldout {
		return Result{Reason: "售罄不推送"}
	}
	if len(s.Merchants) > 0 && !slices.Contains(s.Merchants, p.Merchant) {
		return Result{Reason: "商家未选择"}
	}
	text := strings.ToLower(strings.Join([]string{p.MerchantName, p.Line, p.Name, p.SpecText}, "\n"))
	for _, b := range s.Blocked {
		if strings.TrimSpace(b) != "" && lowerContains(text, b) {
			return Result{Reason: "屏蔽词:" + b}
		}
	}
	if len(s.Keywords) > 0 {
		hit := ""
		for _, k := range s.Keywords {
			if strings.TrimSpace(k) != "" && lowerContains(text, k) {
				hit = k
				break
			}
		}
		if hit == "" {
			return Result{Reason: "关键词未命中"}
		}
	}
	// 规格字段为 null（商家未公开）时不按该项过滤，避免误杀。
	checks := []struct {
		name string
		v    *float64
		min  float64
	}{
		{"CPU", p.Spec.CPU, s.MinCPU},
		{"内存", p.Spec.RAMMB, s.MinRAMMB},
		{"硬盘", p.Spec.DiskGB, s.MinDiskGB},
		{"带宽", p.Spec.PortMbps, s.MinPortMbps},
	}
	for _, c := range checks {
		if c.min > 0 && c.v != nil && *c.v < c.min {
			return Result{Reason: fmt.Sprintf("%s 低于下限", c.name)}
		}
	}
	if s.MinTrafficGB > 0 && !p.Spec.TrafficUnlimited && p.Spec.TrafficGB != nil && *p.Spec.TrafficGB < s.MinTrafficGB {
		return Result{Reason: "流量低于下限"}
	}
	return Result{Matched: true, Reason: "条件匹配"}
}
