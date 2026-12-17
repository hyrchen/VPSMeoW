package config

import "testing"

func TestFeedAgeSettings(t *testing.T) {
	c, err := Parse([]byte(`{"feeds":{"nodeseek":{"interval_sec":30},"meowblog":{"max_age_hours":0},"gwvps":{"max_age_hours":720}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Feeds[NodeSeek].MaxAgeHours != 24 || c.Clone().Feeds[MeowBlog].MaxAgeHours != 0 || c.Feeds[GWVPS].MaxAgeHours != 720 {
		t.Fatalf("时效配置错误: %+v", c.Feeds)
	}
	for _, n := range []int{-1, 721} {
		f := c.Feeds[GWVPS]
		f.MaxAgeHours = n
		c.Feeds[GWVPS] = f
		if c.Validate() == nil {
			t.Errorf("不应接受 %d 小时", n)
		}
	}
}

func TestStockDefaults(t *testing.T) {
	c := Defaults()
	ex := c.Stock.Exchange
	if ex.Enabled || ex.IntervalSec != 180 || !ex.PushNew || !ex.PushSoldout || !ex.PushPrice || !ex.NotifyAuth {
		t.Error("交易所默认关闭监控，间隔 180 秒，开启全部推送及鉴权提醒")
	}
	s, sub := c.Stock, c.Subscription
	if !s.Enabled || !s.NotifyNewMerchants || !sub.PushRestock || !sub.PushSoldout || !sub.PushNew || !sub.PushPrice || s.CooldownMin != 0 || s.StaleMin != 0 || s.KeepDays != 7 {
		t.Error("普通补货默认应开启全部通知，冷却和时效为 0，历史保存 7 天")
	}
}

func TestParse(t *testing.T) {
	c, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Feeds) != len(FeedIDs) || len(c.ItemRules) != 0 || len(c.Subscription.MerchantIDs()) != 0 || !c.Subscription.PushRestock || !c.Subscription.PushNew || !c.Stock.NotifyNewMerchants || c.Stock.Exchange.IntervalSec != 180 {
		t.Fatalf("默认配置不完整: %+v", c)
	}
	// 保存的值覆盖默认值；缺失的来源与字段沿用默认；空规则列表不被默认值复活；空提示词恢复默认。
	c, err = Parse([]byte(`{"meow":{"nickname":"me"},"feeds":{"nodeseek":{"enabled":false,"interval_sec":30}},
		"digest":{"prompt":"  "},"item_rules":[],"subscription":{}}`))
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
		"无效正则":       func(c *Config) { c.ItemRules[0].Match.Regex = []string{"("} },
		"无条件且未全部接收":  func(c *Config) { c.ItemRules[0].Match.Keywords = nil },
		"未知来源":       func(c *Config) { c.ItemRules[0].Sources = []string{"x"} },
		"套餐 ID 无效":   func(c *Config) { c.Subscription.Products = []string{"dmit"} },
		"交易所不能整家订阅":  func(c *Config) { c.Subscription.Merchants = []string{ExchangeMerchant} },
		"交易所不能按套餐订阅": func(c *Config) { c.Subscription.Products = []string{ExchangeMerchant + ":1"} },
		"交易所不能按系列订阅": func(c *Config) { c.Subscription.Series = []StockSeries{{Merchant: ExchangeMerchant, Line: "LAX"}} },
		"系列缺少商家":     func(c *Config) { c.Subscription.Series = []StockSeries{{Line: "LAX"}} },
		"空关键词":       func(c *Config) { c.Subscription.Keywords = []string{" "} },
		"规则 ID 重复":   func(c *Config) { c.ItemRules[1].ID = c.ItemRules[0].ID },
		"昵称含斜杠":      func(c *Config) { c.Meow.Nickname = "a/b" },
		"汇总时间无效":     func(c *Config) { c.Digest.Times = []string{"25:00"} },
		"素材上限都为 0":   func(c *Config) { c.Digest.MaxArticles, c.Digest.MaxStocks = 0, 0 },
		"时间跨度超限":     func(c *Config) { c.Digest.MaxHours = MaxDigestHours + 1 },
		"冷却为负":       func(c *Config) { c.Stock.CooldownMin = -1 },
		"时效超限":       func(c *Config) { c.Stock.StaleMin = MaxStockMin + 1 },
		"保存天数超限":     func(c *Config) { c.ItemKeepDays = MaxKeepDays + 1 },
		"交易所间隔过短":    func(c *Config) { c.Stock.Exchange.IntervalSec = MinExchangeSec - 1 },
		"交易所开但无令牌":   func(c *Config) { c.Stock.Exchange.Enabled = true; c.Stock.Exchange.Token = " " },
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

func TestSubscriptionMerchantIDs(t *testing.T) {
	sub := StockSubscription{
		Merchants: []string{"dmit"},
		Series:    []StockSeries{{Merchant: "vmiss", Line: "Japan"}, {Merchant: "dmit", Line: "LAX"}},
		Products:  []string{"bwh:1", "dmit:2", "bwh:3"},
		Keywords:  []string{"Akko"},
	}
	if got := sub.MerchantIDs(); len(got) != 3 || got[0] != "bwh" || got[1] != "dmit" || got[2] != "vmiss" {
		t.Errorf("显式订阅的商家应去重排序，不包括待匹配的关键词: %v", got)
	}
}

func TestStockSubscriptionDefaultsAndValidation(t *testing.T) {
	c, err := Parse([]byte(`{"stock_rules":[{"id":"old","enabled":true,"merchants":["dmit"]}],"stock":{"exchange":{"interval_sec":180}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Subscription.MerchantIDs()) != 0 || !c.Stock.Exchange.PushNew || !c.Stock.Exchange.NotifyAuth {
		t.Fatalf("旧规则不应自动生效，交易所应有独立默认值: %+v", c.Subscription)
	}
	for _, s := range []StockSubscription{
		{Keywords: []string{"cn2", "CN2"}},
		{Merchants: []string{"dmit", "dmit"}},
		{Products: []string{"bwh:1", "bwh:1"}},
		{Series: []StockSeries{{Merchant: "bwh", Line: " "}}},
		{Series: []StockSeries{{Merchant: "bwh", Line: "premium"}, {Merchant: "bwh", Line: "premium"}}},
	} {
		if err := s.Validate(); err == nil {
			t.Errorf("应拒绝重复或无效订阅: %+v", s)
		}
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
