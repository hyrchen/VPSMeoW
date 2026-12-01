package filter

import (
	"strings"
	"testing"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
)

func TestMatchItem(t *testing.T) {
	it := source.Item{Title: "香港 CN2 VPS 补货", Summary: "年付 99 元", Author: "DMIT官方", Category: "promo"}
	cases := []struct {
		name    string
		rules   config.Rules
		passAll bool
		matched bool
		reason  string
	}{
		{"关键词", config.Rules{Scope: "all", Keywords: []string{"cn2"}}, false, true, "关键词:cn2"},
		{"标题范围不看摘要", config.Rules{Scope: "title", Keywords: []string{"年付"}}, false, false, "未命中"},
		{"组合词全部命中", config.Rules{Scope: "all", Groups: [][]string{{"香港", "年付"}}}, false, true, "组合词:香港+年付"},
		{"组合词部分命中", config.Rules{Scope: "all", Groups: [][]string{{"香港", "日本"}}}, false, false, "未命中"},
		{"正则", config.Rules{Scope: "all", Regex: []string{`年付\s*\d+`}}, false, true, "正则:"},
		{"作者", config.Rules{Scope: "all", Authors: []string{"dmit官方"}}, false, true, "作者:DMIT官方"},
		{"版块推送", config.Rules{Scope: "all", PushCategories: []string{"promo"}}, false, true, "版块:promo"},
		{"版块过滤否决", config.Rules{Scope: "all", Keywords: []string{"补货"}, Categories: []string{"trade"}}, false, false, "版块过滤"},
		{"屏蔽词否决", config.Rules{Scope: "all", Keywords: []string{"补货"}, Blocked: []string{"CN2"}}, false, false, "屏蔽词:CN2"},
		{"全部接收", config.Rules{Scope: "all"}, true, true, "全部接收"},
		{"全部接收仍受屏蔽词约束", config.Rules{Scope: "all", Blocked: []string{"补货"}}, true, false, "屏蔽词"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := MatchItem(it, c.rules, c.passAll)
			if r.Matched != c.matched || !strings.Contains(r.Reason, c.reason) {
				t.Errorf("得到 %+v，期望 matched=%v reason 含 %q", r, c.matched, c.reason)
			}
		})
	}
}

func TestDescribe(t *testing.T) {
	cases := map[string]string{
		"组合词:家+人": "家+人（组合词）",
		"关键词:补货,库存 | 组合词:香港+年付": "补货、库存（关键词）；香港+年付（组合词）",
		`正则:\d{1,3},\d`:      `\d{1,3},\d（正则）`,
		"屏蔽词:CN2":            "CN2（屏蔽词）",
		"规则:默认, 新 | 组合词:家+人": "默认, 新（规则）；家+人（组合词）",
		"版块过滤":               "版块过滤",
		"":                   "",
	}
	for in, want := range cases {
		if got := Describe(in); got != want {
			t.Errorf("Describe(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestExplain(t *testing.T) {
	cases := map[string]string{
		"规则:NodeSeek 规则 | 关键词:红包":                  "红包（关键词）",
		"规则:MeowVPS 全部文章":                          "MeowVPS 全部文章（全部接收）",
		"规则:a | 关键词:补货 | 规则:b | 关键词:补货,库存 | 规则:全收": "补货（关键词）；补货、库存（关键词）；全收（全部接收）",
		"规则:a | 关键词:补货 | 规则:b | 关键词:补货":            "补货（关键词）",
		"版块过滤":    "版块过滤",
		"未命中任何规则": "未命中任何规则",
	}
	for in, want := range cases {
		if got := Explain(in); got != want {
			t.Errorf("Explain(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestConditions(t *testing.T) {
	if got := Conditions("规则:a | 关键词:补货 | 规则:b | 关键词:补货 | 规则:c"); got != "关键词:补货" {
		t.Errorf("Conditions = %q", got)
	}
	if got := Conditions("规则:全收"); got != "" {
		t.Errorf("只有规则名时应为空，得到 %q", got)
	}
}

func TestMatchRules(t *testing.T) {
	it := source.Item{Title: "DMIT 补货 年付", Category: "promo"}
	rules := []config.ItemRule{
		{ID: "a", Name: "补货", Enabled: true, Sources: []string{"nodeseek"}, Match: config.Rules{Scope: "all", Keywords: []string{"补货"}}},
		{ID: "b", Name: "年付推送", Enabled: true, Push: true, Match: config.Rules{Scope: "all", Keywords: []string{"年付"}}},
		{ID: "c", Name: "停用", Enabled: false, Push: true, Match: config.Rules{Scope: "all", Keywords: []string{"DMIT"}}},
		{ID: "d", Name: "别的来源", Enabled: true, Push: true, Sources: []string{"gwvps"}, Match: config.Rules{Scope: "all", Keywords: []string{"DMIT"}}},
	}
	m := MatchRules("nodeseek", it, rules)
	if !m.Matched || !m.Push || m.Reason != "规则:补货 | 关键词:补货 | 规则:年付推送 | 关键词:年付" {
		t.Errorf("命中多条规则时应合并原因、任一要求推送即推送: %+v", m)
	}
	if m := MatchRules("nodeseek", it, rules[:1]); !m.Matched || m.Push {
		t.Errorf("不单条推送的规则命中时不应推送: %+v", m)
	}
	if m := MatchRules("meowblog", it, rules[:1]); m.Matched {
		t.Errorf("规则不作用于其他来源: %+v", m)
	}
	all := []config.ItemRule{{ID: "e", Name: "全收", Enabled: true, PassAll: true, Match: config.Rules{Scope: "all", Blocked: []string{"年付"}}}}
	if m := MatchRules("nodeseek", it, all); m.Matched {
		t.Error("全部接收仍受规则内屏蔽词约束")
	}
}

func TestMatchStock(t *testing.T) {
	ev := source.StockEvent{Type: "restock", ID: "dmit:1", Merchant: "dmit", Product: source.Product{ID: "dmit:1", Merchant: "dmit"}}
	soldout := ev
	soldout.Type = "soldout"
	price := ev
	price.Type = "price"
	r := func(enabled, soldout bool, merchants, products []string) config.StockRule {
		return config.StockRule{ID: "x", Name: "规则", Enabled: enabled, Merchants: merchants, Products: products, PushSoldout: soldout}
	}
	priceRule := func(push bool, merchants []string) config.StockRule {
		return config.StockRule{ID: "p", Name: "价格规则", Enabled: true, Merchants: merchants, PushPrice: push}
	}
	// matched：规则是否覆盖（决定“规则涉及 / 规则外”）；push：是否推送。两者分开判断。
	cases := []struct {
		name    string
		rules   []config.StockRule
		ev      source.StockEvent
		matched bool
		push    bool
		picked  bool
	}{
		{"没有规则不推送", nil, ev, false, false, false},
		{"整家规则", []config.StockRule{r(true, false, []string{"dmit"}, nil)}, ev, true, true, false},
		{"停用的规则不生效", []config.StockRule{r(false, false, []string{"dmit"}, nil)}, ev, false, false, false},
		{"其他商家", []config.StockRule{r(true, false, []string{"vmiss"}, nil)}, ev, false, false, false},
		{"选中该套餐", []config.StockRule{r(true, false, nil, []string{"dmit:1"})}, ev, true, true, true},
		{"选中同商家其他套餐", []config.StockRule{r(true, false, nil, []string{"dmit:2"})}, ev, false, false, false},
		{"售罄默认不推但仍属规则涉及", []config.StockRule{r(true, false, nil, []string{"dmit:1"})}, soldout, true, false, true},
		{"售罄开启后推送", []config.StockRule{r(true, true, nil, []string{"dmit:1"})}, soldout, true, true, true},
		{"改价默认不推但仍属规则涉及", []config.StockRule{priceRule(false, []string{"dmit"})}, price, true, false, false},
		{"改价开启后推送", []config.StockRule{priceRule(true, []string{"dmit"})}, price, true, true, false},
		{"改价不在规则内", []config.StockRule{priceRule(true, []string{"vmiss"})}, price, false, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if m := MatchStock(c.ev, c.rules); m.Matched != c.matched || m.Push != c.push || m.Picked != c.picked {
				t.Errorf("得到 %+v，期望 matched=%v push=%v picked=%v", m, c.matched, c.push, c.picked)
			}
		})
	}
}
