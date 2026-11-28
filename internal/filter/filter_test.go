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

func f(v float64) *float64 { return &v }

func TestMatchStock(t *testing.T) {
	ev := source.StockEvent{Type: "restock", ID: "dmit:1", Product: source.Product{
		ID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Line: "HKG.Pro", Name: "HKG.AS3.Pro.TINY", SpecText: "1C1G",
		Spec: source.Spec{CPU: f(1), RAMMB: f(1024), DiskGB: nil, PortMbps: f(1000), TrafficGB: f(500)},
	}}
	cases := []struct {
		name    string
		cfg     config.Stock
		ev      func(e source.StockEvent) source.StockEvent
		matched bool
	}{
		{"默认全部", config.Stock{}, nil, true},
		{"商家不在列表", config.Stock{Merchants: []string{"vmiss"}}, nil, false},
		{"关键词命中产品线", config.Stock{Keywords: []string{"hkg"}}, nil, true},
		{"关键词未命中", config.Stock{Keywords: []string{"LAX"}}, nil, false},
		{"屏蔽词", config.Stock{Blocked: []string{"tiny"}}, nil, false},
		{"内存不足", config.Stock{MinRAMMB: 2048}, nil, false},
		{"硬盘字段缺失不过滤", config.Stock{MinDiskGB: 100}, nil, true},
		{"流量不足", config.Stock{MinTrafficGB: 1000}, nil, false},
		{"不限流量不受流量下限影响", config.Stock{MinTrafficGB: 1000}, func(e source.StockEvent) source.StockEvent {
			e.Product.Spec.TrafficUnlimited = true
			return e
		}, true},
		{"售罄默认不推", config.Stock{}, func(e source.StockEvent) source.StockEvent { e.Type = "soldout"; return e }, false},
		{"关注优先于其他条件", config.Stock{Merchants: []string{"vmiss"}, Watch: []string{"dmit:1"}}, nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := ev
			if c.ev != nil {
				e = c.ev(e)
			}
			if r := MatchStock(e, c.cfg); r.Matched != c.matched {
				t.Errorf("得到 %+v，期望 matched=%v", r, c.matched)
			}
		})
	}
}
