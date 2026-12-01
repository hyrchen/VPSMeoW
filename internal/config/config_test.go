package config

import "testing"

func TestParse(t *testing.T) {
	c, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Feeds) != len(FeedIDs) || len(c.ItemRules) != 0 || len(c.StockRules) != 0 || !c.Stock.NotifyNewMerchants || c.Stock.Exchange.IntervalSec != 180 {
		t.Fatalf("默认配置不完整: %+v", c)
	}
	// 保存的值覆盖默认值；缺失的来源与字段沿用默认；空规则列表不被默认值复活；空提示词恢复默认。
	c, err = Parse([]byte(`{"meow":{"nickname":"me"},"feeds":{"nodeseek":{"enabled":false,"interval_sec":30}},
		"digest":{"prompt":"  "},"item_rules":[],"stock_rules":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Meow.Nickname != "me" || c.Feeds[NodeSeek].Enabled || c.Feeds[NodeSeek].IntervalSec != 30 {
		t.Errorf("保存的值未生效: %+v", c.Feeds[NodeSeek])
	}
	if !c.Feeds[GWVPS].Enabled || c.Feeds[GWVPS].IntervalSec != 900 || c.AI.TimeoutSec != 60 {
		t.Error("缺失字段应保留默认值")
	}
	if len(c.ItemRules) != 0 || c.Digest.Prompt != DefaultDigestPrompt {
		t.Errorf("规则或提示词处理错误: %d %q", len(c.ItemRules), c.Digest.Prompt)
	}
	if _, err := Parse([]byte(`{`)); err == nil {
		t.Error("无效 JSON 应报错")
	}
}

func TestValidate(t *testing.T) {
	cases := map[string]func(c *Config){
		"无效正则":      func(c *Config) { c.ItemRules[0].Match.Regex = []string{"("} },
		"无条件且未全部接收": func(c *Config) { c.ItemRules[0].Match.Keywords = nil },
		"未知来源":      func(c *Config) { c.ItemRules[0].Sources = []string{"x"} },
		"空补货规则":     func(c *Config) { c.StockRules = []StockRule{{ID: "x", Name: "空", Enabled: true}} },
		"套餐 ID 无效":  func(c *Config) { c.StockRules = []StockRule{{ID: "x", Name: "x", Products: []string{"dmit"}}} },
		"规则 ID 重复":  func(c *Config) { c.ItemRules[1].ID = c.ItemRules[0].ID },
		"昵称含斜杠":     func(c *Config) { c.Meow.Nickname = "a/b" },
		"汇总时间无效":    func(c *Config) { c.Digest.Times = []string{"25:00"} },
		"素材上限都为 0":  func(c *Config) { c.Digest.MaxArticles, c.Digest.MaxStocks = 0, 0 },
		"时间跨度超限":    func(c *Config) { c.Digest.MaxHours = MaxDigestHours + 1 },
		"冷却为负":      func(c *Config) { c.Stock.CooldownMin = -1 },
		"时效超限":      func(c *Config) { c.Stock.StaleMin = MaxStockMin + 1 },
		"保存天数超限":    func(c *Config) { c.ItemKeepDays = MaxKeepDays + 1 },
		"交易所间隔过短":   func(c *Config) { c.Stock.Exchange.IntervalSec = MinExchangeSec - 1 },
		"交易所开但无令牌":  func(c *Config) { c.Stock.Exchange.Enabled = true; c.Stock.Exchange.Token = " " },
	}
	if err := Defaults().Validate(); err != nil {
		t.Fatalf("默认配置应合法: %v", err)
	}
	for name, mutate := range cases {
		c := Defaults()
		// 默认配置不再预置文章规则，校验用例自己声明一条合法规则供各处 mutate 使用。
		c.ItemRules = []ItemRule{
			{ID: "r1", Name: "r1", Enabled: true, Sources: []string{NodeSeek}, Push: true, Match: Rules{Scope: "all", Keywords: []string{"补货"}}},
			{ID: "r2", Name: "r2", Enabled: true, Sources: []string{MeowBlog}, PassAll: true, Match: Rules{Scope: "all"}},
		}
		mutate(c)
		if c.Validate() == nil {
			t.Errorf("%s 应报错", name)
		}
	}
	if m, err := ParseClock("09:30"); err != nil || m != 570 {
		t.Errorf("ParseClock = %d %v", m, err)
	}
}

func TestEventMerchants(t *testing.T) {
	c := Defaults()
	c.StockRules = []StockRule{
		{ID: "a", Name: "a", Enabled: true, Merchants: []string{"dmit"}},
		{ID: "b", Name: "b", Enabled: false, Merchants: []string{"bwh"}},
		{ID: "c", Name: "c", Enabled: true, Products: []string{"vmiss:1"}},
	}
	if got := c.EventMerchants(); len(got) != 2 || got[0] != "dmit" || got[1] != "vmiss" {
		t.Errorf("只应监听启用规则的商家: %v", got)
	}
	c.Stock.Enabled = false
	if len(c.EventMerchants()) != 0 {
		t.Error("补货监控停用时不监听任何商家")
	}
	// 交易所是本地来源：规则覆盖它时事件商家包含它，但请求 StockPing 时要排除。
	c.Stock.Enabled = true
	c.StockRules = append(c.StockRules, StockRule{ID: "e", Name: "交易所", Enabled: true, Merchants: []string{ExchangeMerchant}})
	if got := c.EventMerchants(); len(got) != 3 {
		t.Errorf("事件商家应包含交易所: %v", got)
	}
	got := c.StockPingMerchants()
	if len(got) != 2 {
		t.Fatalf("StockPing 商家应排除交易所: %v", got)
	}
	for _, m := range got {
		if m == ExchangeMerchant {
			t.Errorf("StockPing 商家不应包含交易所: %v", got)
		}
	}
	if got := (StockRule{Merchants: []string{"dmit"}, Products: []string{"bwh:1", "dmit:2", "bwh:3"}}).MerchantIDs(); len(got) != 2 {
		t.Errorf("MerchantIDs = %v", got)
	}
}

func TestClone(t *testing.T) {
	c := Defaults()
	c.ItemRules = []ItemRule{{ID: "r1", Name: "r1", Enabled: true, Sources: []string{NodeSeek}, Push: true,
		Match: Rules{Scope: "all", Keywords: []string{"补货", "促销"}}}}
	d := c.Clone()
	d.ItemRules[0].Match.Keywords = append(d.ItemRules[0].Match.Keywords, "x")
	f := d.Feeds[NodeSeek]
	f.IntervalSec = 99
	d.Feeds[NodeSeek] = f
	if c.Feeds[NodeSeek].IntervalSec == 99 || len(c.ItemRules[0].Match.Keywords) != 2 {
		t.Error("Clone 应为深拷贝")
	}
}
