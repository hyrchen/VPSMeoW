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
	ev := source.StockEvent{ID: "dmit:1", Merchant: "dmit", Product: source.Product{ID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT Cloud", Line: "premium", Name: "LAX", SpecText: "2C4G"}}
	whole := config.StockSubscription{Merchants: []string{"dmit"}, PushRestock: true, PushNew: true}
	single := config.StockSubscription{Products: []string{"dmit:1"}, PushRestock: true, PushSoldout: true, PushPrice: true}
	series := config.StockSubscription{Series: []config.StockSeries{{Merchant: "dmit", Line: "premium"}}, PushRestock: true, PushNew: true}
	for _, tc := range []struct {
		name, kind            string
		sub                   config.StockSubscription
		matched, push, picked bool
	}{
		{"未订阅", "restock", config.StockSubscription{}, false, false, false},
		{"整家补货", "restock", whole, true, true, false},
		{"只记录补货", "restock", config.StockSubscription{Merchants: whole.Merchants}, true, false, false},
		{"其他商家", "restock", config.StockSubscription{Merchants: []string{"vmiss"}, PushRestock: true}, false, false, false},
		{"套餐补货", "restock", single, true, true, true},
		{"其他套餐", "restock", config.StockSubscription{Products: []string{"dmit:2"}, PushRestock: true}, false, false, false},
		{"售罄仅记录", "soldout", whole, true, false, false},
		{"售罄推送", "soldout", single, true, true, true},
		{"改价仅记录", "price", whole, true, false, false},
		{"改价推送", "price", single, true, true, true},
		{"系列补货", "restock", series, true, true, false},
		{"同商家其他系列", "restock", config.StockSubscription{Series: []config.StockSeries{{Merchant: "dmit", Line: "other"}}, PushRestock: true}, false, false, false},
		{"其他商家同名系列", "restock", config.StockSubscription{Series: []config.StockSeries{{Merchant: "vmiss", Line: "premium"}}, PushRestock: true}, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Defaults()
			cfg.Subscription = tc.sub
			e := ev
			e.Type = tc.kind
			if m := MatchStock(e, cfg); m.Matched != tc.matched || m.Push != tc.push || m.Picked != tc.picked {
				t.Errorf("得到 %+v，期望 matched=%v push=%v picked=%v", m, tc.matched, tc.push, tc.picked)
			}
		})
	}
	ev.Type = "restock"
	for _, key := range []string{"CloUD", "PremIum", "laX", "2c4g"} {
		cfg := config.Defaults()
		cfg.Subscription.Keywords = []string{"无关", key}
		if m := MatchStock(ev, cfg); !m.Matched || !m.Push {
			t.Errorf("关键词 %q 未按 OR 忽略大小写匹配：%+v", key, m)
		}
	}
}

func TestExchangeIndependentOfStockPing(t *testing.T) {
	cfg := config.Defaults()
	cfg.Subscription.Keywords = []string{"LAX"}
	cfg.Subscription.PushPrice = true
	ev := source.StockEvent{Type: "price", Merchant: config.ExchangeMerchant, ID: config.ExchangeMerchant + ":1", Product: source.Product{Merchant: config.ExchangeMerchant, ID: config.ExchangeMerchant + ":1", Name: "LAX"}}
	if m := MatchStock(ev, cfg); m.Matched || m.Push {
		t.Fatalf("普通订阅不能匹配交易所: %+v", m)
	}
	cfg.Stock.Exchange.Enabled = true
	cfg.Stock.Exchange.PushPrice = false
	if m := MatchStock(ev, cfg); !m.Matched || m.Push {
		t.Fatalf("交易所关闭改价推送时只记录: %+v", m)
	}
	cfg.Stock.Enabled = false
	cfg.Stock.Exchange.PushPrice = true
	if m := MatchStock(ev, cfg); !m.Matched || !m.Push {
		t.Fatalf("交易所不受普通商家总开关影响: %+v", m)
	}
}
