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
		`正则:\d{1,3},\d`: `\d{1,3},\d（正则）`,
		"屏蔽词:CN2":       "CN2（屏蔽词）",
		"版块过滤":          "版块过滤",
		"":              "",
	}
	for in, want := range cases {
		if got := Describe(in); got != want {
			t.Errorf("Describe(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestMatchStock(t *testing.T) {
	ev := source.StockEvent{Type: "restock", ID: "dmit:1", Merchant: "dmit", Product: source.Product{ID: "dmit:1", Merchant: "dmit"}}
	soldout := ev
	soldout.Type = "soldout"
	cases := []struct {
		name    string
		cfg     config.Stock
		ev      source.StockEvent
		matched bool
	}{
		{"未订阅不推送", config.Stock{}, ev, false},
		{"订阅商家", config.Stock{Subscribed: []string{"dmit"}}, ev, true},
		{"订阅其他商家", config.Stock{Subscribed: []string{"vmiss"}}, ev, false},
		{"关注产品", config.Stock{Watch: []string{"dmit:1"}}, ev, true},
		{"关注同商家其他产品", config.Stock{Watch: []string{"dmit:2"}}, ev, false},
		{"售罄默认不推", config.Stock{Watch: []string{"dmit:1"}}, soldout, false},
		{"售罄开启后推送", config.Stock{Watch: []string{"dmit:1"}, PushSoldout: true}, soldout, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if r := MatchStock(c.ev, c.cfg); r.Matched != c.matched {
				t.Errorf("得到 %+v，期望 matched=%v", r, c.matched)
			}
		})
	}
}
