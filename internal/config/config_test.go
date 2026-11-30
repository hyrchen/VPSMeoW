package config

import (
	"encoding/json"
	"testing"
)

func TestParseDefaultsAndMerge(t *testing.T) {
	c, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Feeds) != len(FeedIDs) || len(c.ItemRules) != 3 || len(c.StockRules) != 0 {
		t.Fatalf("默认配置应包含全部来源和默认文章规则: %+v", c.ItemRules)
	}
	// 新版配置缺少某来源时应沿用默认值。
	c, err = Parse([]byte(`{"meow":{"nickname":"me"},"feeds":{"nodeseek":{"enabled":false,"interval_sec":30}},"item_rules":[],"stock_rules":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Meow.Nickname != "me" || c.Feeds[NodeSeek].Enabled || c.Feeds[NodeSeek].IntervalSec != 30 {
		t.Errorf("保存的值未生效: %+v", c.Feeds[NodeSeek])
	}
	if !c.Feeds[GWVPS].Enabled || c.Feeds[GWVPS].IntervalSec != 900 {
		t.Errorf("缺失来源应保留默认值: %+v", c.Feeds[GWVPS])
	}
	if len(c.ItemRules) != 0 {
		t.Error("用户删光规则后不应被旧字段或默认值复活")
	}
	if c.AI.TimeoutSec != 60 || c.Digest.Prompt != DefaultDigestPrompt {
		t.Errorf("未保存的字段应保留默认值")
	}
}

// v0.4 配置：来源各自的规则集 + 订阅商家 + 单独关注，迁移后推送行为不变。
func TestMigrateV04(t *testing.T) {
	c, err := Parse([]byte(`{
		"feeds":{
			"nodeseek":{"enabled":true,"interval_sec":10,"push":true,"rules":{"scope":"title","keywords":["补货"],"groups":[["家","人"]],"blocked":["收"]}},
			"meowblog":{"enabled":true,"interval_sec":600,"push":true,"pass_all":true,"rules":{"scope":"all"}},
			"gwvps":{"enabled":false,"interval_sec":900,"push":false,"pass_all":true,"rules":{"scope":"all"}}},
		"stock":{"enabled":true,"subscribed":["dmit"],"watch":["dmit:9","vmiss:1","vmiss:2"],"push_soldout":true,"cooldown_min":5,"stale_min":10}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.ItemRules) != 3 {
		t.Fatalf("应迁移出 3 条文章规则: %+v", c.ItemRules)
	}
	ns := c.ItemRules[0]
	if !ns.Enabled || !ns.Push || ns.PassAll || !ns.AppliesTo(NodeSeek) || ns.AppliesTo(GWVPS) ||
		ns.Match.Scope != "title" || len(ns.Match.Groups) != 1 || ns.Match.Blocked[0] != "收" {
		t.Errorf("NodeSeek 规则迁移错误: %+v", ns)
	}
	if gw := c.ItemRules[2]; gw.Push || !gw.PassAll || !gw.AppliesTo(GWVPS) {
		t.Errorf("不单条推送的来源应迁移为不推送的规则: %+v", gw)
	}
	if c.Feeds[GWVPS].Enabled {
		t.Error("来源开关应保留")
	}
	if len(c.StockRules) != 2 {
		t.Fatalf("应迁移出整家 + 关注两条补货规则: %+v", c.StockRules)
	}
	whole, part := c.StockRules[0], c.StockRules[1]
	if whole.Merchants[0] != "dmit" || len(whole.Products) != 0 || !whole.PushSoldout {
		t.Errorf("订阅应迁移为整家规则: %+v", whole)
	}
	if len(part.Products) != 2 || part.Products[0] != "vmiss:1" {
		t.Errorf("关注应按商家合并，已订阅整家的商家不重复: %+v", part)
	}
	if got := c.EventMerchants(); len(got) != 2 || got[0] != "dmit" || got[1] != "vmiss" {
		t.Errorf("监听商家 = %v", got)
	}
}

// v0.2 没有 push 字段，按旧语义推断；v0.1 按 merchants 迁移订阅。
func TestMigrateOlder(t *testing.T) {
	c, err := Parse([]byte(`{"feeds":{
		"nodeseek":{"enabled":true,"interval_sec":10,"use_ai":true,"degrade_push":true,"rules":{"scope":"all","keywords":["a"]}},
		"gwvps":{"enabled":true,"interval_sec":900,"use_ai":true,"degrade_push":false,"pass_all":true,"rules":{"scope":"all"}}},
		"stock":{"enabled":true,"push":true,"merchants":["dmit","bwh"]},
		"digest":{"prompt":"  "}}`))
	if err != nil {
		t.Fatal(err)
	}
	push := map[string]bool{}
	for _, r := range c.ItemRules {
		push[r.Sources[0]] = r.Push
	}
	if !push[NodeSeek] || push[GWVPS] || !push[MeowBlog] {
		t.Errorf("旧推送语义迁移错误（缺失的 MeowVPS 沿用默认规则）: %v", push)
	}
	if len(c.StockRules) != 2 || c.StockRules[1].Merchants[0] != "bwh" {
		t.Errorf("v0.1 开启推送的商家应迁移为整家规则: %+v", c.StockRules)
	}
	if c.Digest.Prompt != DefaultDigestPrompt {
		t.Error("空提示词应恢复默认")
	}
	c, _ = Parse([]byte(`{"stock":{"push":false,"merchants":["dmit"]}}`))
	if len(c.StockRules) != 0 {
		t.Errorf("v0.1 未开启推送时不应生成规则: %+v", c.StockRules)
	}
}

func TestEventMerchantsOnlyEnabled(t *testing.T) {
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
}

func TestValidate(t *testing.T) {
	c := Defaults()
	c.ItemRules[0].Match.Regex = []string{"("}
	if err := c.Validate(); err == nil {
		t.Error("无效正则应报错")
	}
	c = Defaults()
	c.ItemRules[0].Match.Keywords = nil
	if err := c.Validate(); err == nil {
		t.Error("没有条件也未全部接收的规则应报错")
	}
	c = Defaults()
	c.StockRules = []StockRule{{ID: "x", Name: "空规则", Enabled: true}}
	if err := c.Validate(); err == nil {
		t.Error("没有选任何商家或套餐的补货规则应报错")
	}
	c = Defaults()
	c.ItemRules[1].ID = c.ItemRules[0].ID
	if err := c.Validate(); err == nil {
		t.Error("规则 ID 重复应报错")
	}
	c = Defaults()
	c.Meow.Nickname = "a/b"
	if err := c.Validate(); err == nil {
		t.Error("昵称含斜杠应报错")
	}
	c = Defaults()
	c.Digest.Times = []string{"9:00", "25:00"}
	if err := c.Validate(); err == nil {
		t.Error("无效汇总时间应报错")
	}
	if m, err := ParseClock("09:30"); err != nil || m != 570 {
		t.Errorf("ParseClock = %d %v", m, err)
	}
}

func TestClone(t *testing.T) {
	c := Defaults()
	d := c.Clone()
	d.ItemRules[0].Match.Keywords = append(d.ItemRules[0].Match.Keywords, "x")
	d.StockRules = append(d.StockRules, StockRule{ID: "y"})
	f := d.Feeds[NodeSeek]
	f.IntervalSec = 99
	d.Feeds[NodeSeek] = f
	if len(c.StockRules) != 0 || c.Feeds[NodeSeek].IntervalSec == 99 || len(c.ItemRules[0].Match.Keywords) != 7 {
		t.Error("Clone 应为深拷贝")
	}
}

// 冷却与时效默认关闭（0），允许设回 0；超出 7 天或为负数时拒绝。
func TestStockTimesOptional(t *testing.T) {
	c := Defaults()
	if c.Stock.CooldownMin != 0 || c.Stock.StaleMin != 0 {
		t.Errorf("冷却与时效默认应关闭: %+v", c.Stock)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("默认配置应合法: %v", err)
	}
	for _, s := range []Stock{{CooldownMin: -1}, {StaleMin: -1}, {StaleMin: MaxStockMin + 1}} {
		c.Stock = s
		if c.Validate() == nil {
			t.Errorf("应拒绝 %+v", s)
		}
	}
}

// 旧版补货规则没有 push_new：整家规则迁移为开启（保持原行为），只选几款的为关闭；已有字段按保存值。
func TestMigratePushNew(t *testing.T) {
	c, err := Parse([]byte(`{"stock_rules":[
		{"id":"a","name":"整家","enabled":true,"merchants":["dmit"]},
		{"id":"b","name":"几款","enabled":true,"products":["bwh:1"]},
		{"id":"c","name":"已关闭","enabled":true,"merchants":["rn"],"push_new":false}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !c.StockRules[0].PushNew || c.StockRules[1].PushNew || c.StockRules[2].PushNew {
		t.Errorf("push_new 迁移 = %v %v %v", c.StockRules[0].PushNew, c.StockRules[1].PushNew, c.StockRules[2].PushNew)
	}
	if !Defaults().Stock.NotifyNewMerchants {
		t.Error("有新商家时推送默认应开启")
	}
	if got := (StockRule{Merchants: []string{"dmit"}, Products: []string{"bwh:1", "dmit:2", "bwh:3"}}).MerchantIDs(); len(got) != 2 {
		t.Errorf("MerchantIDs = %v", got)
	}
}

// v0.6.0 把“有新商家时推送”存在推送设置（meow）下，升级后迁移到补货设置。
func TestMigrateNotifyNewMerchants(t *testing.T) {
	c, err := Parse([]byte(`{"meow":{"notify_new_merchants":false},"stock_rules":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Stock.NotifyNewMerchants {
		t.Error("旧位置的关闭状态应迁移过来")
	}
	c, _ = Parse([]byte(`{"meow":{"notify_new_merchants":false},"stock":{"enabled":true,"notify_new_merchants":true},"stock_rules":[]}`))
	if !c.Stock.NotifyNewMerchants {
		t.Error("新位置已有值时以新位置为准")
	}
}

// 用户没改过的旧版默认提示词升级后换成新默认；改过的保留。
func TestLegacyDigestPrompt(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"digest": map[string]any{"prompt": legacyDigestPrompts[0]}})
	c, err := Parse(raw)
	if err != nil || c.Digest.Prompt != DefaultDigestPrompt {
		t.Errorf("旧默认提示词应换成新默认: %v", err)
	}
	raw, _ = json.Marshal(map[string]any{"digest": map[string]any{"prompt": "我的提示词"}})
	if c, _ := Parse(raw); c.Digest.Prompt != "我的提示词" {
		t.Error("自定义提示词应保留")
	}
}

// 旧版共用的素材上限拆成文章与补货两个上限：改过的按“补货最多一半”拆分，旧默认 120 换成新默认。
func TestLegacyDigestMaxItems(t *testing.T) {
	c, err := Parse([]byte(`{"digest":{"max_items":200}}`))
	if err != nil || c.Digest.MaxArticles != 100 || c.Digest.MaxStocks != 100 {
		t.Errorf("200 应拆成 100/100: %+v %v", c.Digest, err)
	}
	c, _ = Parse([]byte(`{"digest":{"max_items":120}}`))
	if d := Defaults().Digest; c.Digest.MaxArticles != d.MaxArticles || c.Digest.MaxStocks != d.MaxStocks {
		t.Errorf("旧默认应换成新默认: %+v", c.Digest)
	}
	c, _ = Parse([]byte(`{"digest":{"max_items":200,"max_articles":30,"max_stocks":10}}`))
	if c.Digest.MaxArticles != 30 || c.Digest.MaxStocks != 10 {
		t.Errorf("已有新字段时不迁移: %+v", c.Digest)
	}
	if _, err := Parse([]byte(`{"digest":{"max_articles":0,"max_stocks":0}}`)); err == nil {
		t.Error("两类上限都为 0 应报错")
	}
	if _, err := Parse([]byte(`{"digest":{"max_hours":200}}`)); err == nil {
		t.Error("时间跨度超过 168 小时应报错")
	}
}
