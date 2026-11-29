// Package config 定义运行配置。配置全部保存在 SQLite 中，通过前端页面修改，
// 不依赖环境变量；缺失字段在加载时用 Defaults() 补齐。
package config

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// 文章类来源 ID，与 source 包中的定义保持一致。
const (
	NodeSeek = "nodeseek"
	MeowBlog = "meowblog"
	GWVPS    = "gwvps"
)

// FeedIDs 为文章类来源的固定顺序。
var FeedIDs = []string{NodeSeek, MeowBlog, GWVPS}

type Config struct {
	Meow Meow `json:"meow"`
	AI   AI   `json:"ai"`
	// PushThreshold：AI 评分 × 来源权重 ≥ 该值才推送，范围 0–1。
	PushThreshold float64         `json:"push_threshold"`
	Feeds         map[string]Feed `json:"feeds"`
	Stock         Stock           `json:"stock"`
}

type Meow struct {
	Nickname     string `json:"nickname"`
	ShowLink     bool   `json:"show_link"`
	NotifyErrors bool   `json:"notify_errors"`
}

type AI struct {
	Enabled    bool   `json:"enabled"`
	BaseURL    string `json:"base_url"`
	APIKey     string `json:"api_key"`
	Model      string `json:"model"`
	DailyLimit int    `json:"daily_limit"`
	TimeoutSec int    `json:"timeout_sec"`
	// Focus：用户额外关注点，拼入提示词。
	Focus string `json:"focus"`
}

// Ready 表示 AI 已启用且配置完整。
func (a AI) Ready() bool {
	return a.Enabled && a.BaseURL != "" && a.APIKey != "" && a.Model != ""
}

type Feed struct {
	Enabled     bool    `json:"enabled"`
	IntervalSec int     `json:"interval_sec"`
	Weight      float64 `json:"weight"`
	UseAI       bool    `json:"use_ai"`
	// DegradePush：需要 AI 但 AI 不可用时，是否仍按规则结果推送（标题带〔未甄别〕）。
	DegradePush bool `json:"degrade_push"`
	// PassAll：忽略正向规则，全部进入后续流程（屏蔽词与版块过滤仍生效）。
	PassAll bool  `json:"pass_all"`
	Rules   Rules `json:"rules"`
}

type Rules struct {
	Scope          string     `json:"scope"` // title | summary | all
	Keywords       []string   `json:"keywords"`
	Groups         [][]string `json:"groups"`
	Regex          []string   `json:"regex"`
	Authors        []string   `json:"authors"`
	PushCategories []string   `json:"push_categories"`
	Categories     []string   `json:"categories"`
	Blocked        []string   `json:"blocked"`
}

// HasPositive 表示是否配置了任意正向规则。
func (r Rules) HasPositive() bool {
	return len(r.Keywords)+len(r.Groups)+len(r.Regex)+len(r.Authors)+len(r.PushCategories) > 0
}

// Stock 为补货监控配置。只有订阅的商家和关注的产品才会请求事件、推送通知。
type Stock struct {
	Enabled bool `json:"enabled"`
	// Subscribed：订阅全店的商家 ID，这些商家任一产品补货都推送。
	Subscribed []string `json:"subscribed"`
	// Watch：单独关注的产品 ID，补货必定推送。
	Watch       []string `json:"watch"`
	PushSoldout bool     `json:"push_soldout"`
	CooldownMin int      `json:"cooldown_min"`
	StaleMin    int      `json:"stale_min"`
}

// ProductMerchant 从产品 ID（形如 "dmit:253"）取出商家 ID。
func ProductMerchant(id string) string {
	m, _, _ := strings.Cut(id, ":")
	return m
}

// EventMerchants 返回需要请求事件的商家：订阅的商家加上关注产品所属商家，去重排序。
func (s Stock) EventMerchants() []string {
	set := map[string]bool{}
	for _, m := range s.Subscribed {
		set[m] = true
	}
	for _, id := range s.Watch {
		if m := ProductMerchant(id); m != "" {
			set[m] = true
		}
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	slices.Sort(out)
	return out
}

func Defaults() *Config {
	return &Config{
		Meow:          Meow{NotifyErrors: true},
		AI:            AI{BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat", DailyLimit: 500, TimeoutSec: 30},
		PushThreshold: 0.5,
		Feeds: map[string]Feed{
			NodeSeek: {
				Enabled: true, IntervalSec: 10, Weight: 0.8, UseAI: true, DegradePush: true,
				Rules: Rules{Scope: "all", Keywords: []string{"补货", "库存", "上新", "新品", "黑五", "促销", "优惠"}},
			},
			MeowBlog: {Enabled: true, IntervalSec: 600, Weight: 1, UseAI: true, DegradePush: true, PassAll: true, Rules: Rules{Scope: "all"}},
			GWVPS:    {Enabled: true, IntervalSec: 900, Weight: 0.5, UseAI: true, DegradePush: false, PassAll: true, Rules: Rules{Scope: "all"}},
		},
		Stock: Stock{Enabled: true, CooldownMin: 10, StaleMin: 10},
	}
}

// Clone 深拷贝配置，供设置页修改后整体替换。
func (c *Config) Clone() *Config {
	data, err := json.Marshal(c)
	if err != nil {
		panic(err) // 结构体全部可序列化，出错即程序缺陷
	}
	out := &Config{}
	if err := json.Unmarshal(data, out); err != nil {
		panic(err)
	}
	return out
}

// Parse 把存储中的 JSON 合并到默认值上，再做校验。
func Parse(data []byte) (*Config, error) {
	c := Defaults()
	// encoding/json 解码到已有 map 时保留未出现的键，新增来源因此自动沿用默认值。
	if len(data) > 0 {
		if err := json.Unmarshal(data, c); err != nil {
			return nil, fmt.Errorf("配置 JSON 无效: %w", err)
		}
		migrateStock(data, c)
	}
	return c, c.Validate()
}

// migrateStock 兼容 v0.1.x 的旧补货配置：旧版在开启推送时按 merchants 过滤，
// 这里把它们迁移为订阅商家。旧版未选商家表示“全部”，不再支持，迁移后为空。
func migrateStock(data []byte, c *Config) {
	var old struct {
		Stock struct {
			Subscribed *[]string `json:"subscribed"`
			Push       bool      `json:"push"`
			Merchants  []string  `json:"merchants"`
		} `json:"stock"`
	}
	if json.Unmarshal(data, &old) != nil || old.Stock.Subscribed != nil {
		return
	}
	if old.Stock.Push {
		c.Stock.Subscribed = old.Stock.Merchants
	}
}

func (c *Config) Validate() error {
	if strings.Contains(c.Meow.Nickname, "/") {
		return fmt.Errorf("MeoW 昵称不能包含斜杠")
	}
	if c.PushThreshold < 0 || c.PushThreshold > 1 {
		return fmt.Errorf("推送阈值必须在 0–1 之间")
	}
	if c.AI.DailyLimit < 0 {
		return fmt.Errorf("AI 每日上限不能为负数")
	}
	if c.AI.TimeoutSec < 5 || c.AI.TimeoutSec > 300 {
		return fmt.Errorf("AI 超时必须在 5–300 秒之间")
	}
	for _, id := range FeedIDs {
		f, ok := c.Feeds[id]
		if !ok {
			return fmt.Errorf("缺少来源配置 %s", id)
		}
		if f.IntervalSec < 5 || f.IntervalSec > 86400 {
			return fmt.Errorf("%s 轮询间隔必须在 5–86400 秒之间", id)
		}
		if f.Weight < 0 || f.Weight > 1 {
			return fmt.Errorf("%s 权重必须在 0–1 之间", id)
		}
		switch f.Rules.Scope {
		case "title", "summary", "all":
		default:
			return fmt.Errorf("%s 匹配范围只允许 title、summary、all", id)
		}
		for _, p := range f.Rules.Regex {
			if _, err := regexp.Compile("(?i)" + p); err != nil {
				return fmt.Errorf("%s 正则无效 %q: %v", id, p, err)
			}
		}
	}
	s := c.Stock
	if s.CooldownMin < 0 || s.StaleMin < 1 {
		return fmt.Errorf("库存冷却时间不能为负数，过期时间至少 1 分钟")
	}
	for _, id := range s.Watch {
		if ProductMerchant(id) == "" || !strings.Contains(id, ":") {
			return fmt.Errorf("关注的产品 ID 格式无效 %q，应为 商家:编号", id)
		}
	}
	return nil
}
