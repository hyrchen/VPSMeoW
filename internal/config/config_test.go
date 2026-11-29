package config

import "testing"

func TestParseDefaultsAndMerge(t *testing.T) {
	c, err := Parse(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Feeds) != len(FeedIDs) {
		t.Fatalf("默认配置应包含全部来源")
	}
	// 旧配置缺少某来源时应沿用默认值。
	c, err = Parse([]byte(`{"meow":{"nickname":"me"},"feeds":{"nodeseek":{"enabled":false,"interval_sec":30,"weight":0.5,"rules":{"scope":"title"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Meow.Nickname != "me" || c.Feeds[NodeSeek].Enabled || c.Feeds[NodeSeek].IntervalSec != 30 {
		t.Errorf("保存的值未生效: %+v", c.Feeds[NodeSeek])
	}
	if !c.Feeds[GWVPS].Enabled || c.Feeds[GWVPS].Weight != 0.5 {
		t.Errorf("缺失来源应保留默认值: %+v", c.Feeds[GWVPS])
	}
	if c.AI.TimeoutSec != 30 {
		t.Errorf("未保存的字段应保留默认值")
	}
}

func TestValidate(t *testing.T) {
	c := Defaults()
	f := c.Feeds[NodeSeek]
	f.Rules.Regex = []string{"("}
	c.Feeds[NodeSeek] = f
	if err := c.Validate(); err == nil {
		t.Error("无效正则应报错")
	}
	c = Defaults()
	c.Meow.Nickname = "a/b"
	if err := c.Validate(); err == nil {
		t.Error("昵称含斜杠应报错")
	}
	c = Defaults()
	c.PushThreshold = 2
	if err := c.Validate(); err == nil {
		t.Error("阈值越界应报错")
	}
}

func TestMigrateStock(t *testing.T) {
	c, err := Parse([]byte(`{"stock":{"enabled":true,"push":true,"merchants":["dmit","bwh"],"watch":["vmiss:1"]}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Stock.Subscribed) != 2 || c.Stock.Subscribed[0] != "dmit" {
		t.Errorf("旧版开启推送的商家应迁移为订阅: %v", c.Stock.Subscribed)
	}
	if got := c.Stock.EventMerchants(); len(got) != 3 || got[2] != "vmiss" {
		t.Errorf("监听商家 = %v", got)
	}
	c, _ = Parse([]byte(`{"stock":{"push":false,"merchants":["dmit"]}}`))
	if len(c.Stock.Subscribed) != 0 {
		t.Errorf("旧版未开启推送时不应订阅: %v", c.Stock.Subscribed)
	}
	c, _ = Parse([]byte(`{"stock":{"push":true,"merchants":["dmit"],"subscribed":[]}}`))
	if len(c.Stock.Subscribed) != 0 {
		t.Errorf("已有新字段时不应再迁移")
	}
}

func TestClone(t *testing.T) {
	c := Defaults()
	d := c.Clone()
	d.Stock.Watch = append(d.Stock.Watch, "x")
	f := d.Feeds[NodeSeek]
	f.Weight = 0.1
	d.Feeds[NodeSeek] = f
	if len(c.Stock.Watch) != 0 || c.Feeds[NodeSeek].Weight == 0.1 {
		t.Error("Clone 应为深拷贝")
	}
}
