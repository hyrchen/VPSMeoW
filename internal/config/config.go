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
	Meow   Meow            `json:"meow"`
	AI     AI              `json:"ai"`
	Digest Digest          `json:"digest"`
	Feeds  map[string]Feed `json:"feeds"`
	Stock  Stock           `json:"stock"`
}

type Meow struct {
	Nickname     string `json:"nickname"`
	ShowLink     bool   `json:"show_link"`
	NotifyErrors bool   `json:"notify_errors"`
	// NotifyStartup：启动时推送一次状态。
	NotifyStartup bool `json:"notify_startup"`
	// HealthHours：定期自检推送间隔（小时），0 为关闭。
	HealthHours int `json:"health_hours"`
}

// AI 只用于定时汇总，不再逐篇甄别。
type AI struct {
	Enabled    bool   `json:"enabled"`
	BaseURL    string `json:"base_url"`
	APIKey     string `json:"api_key"`
	Model      string `json:"model"`
	TimeoutSec int    `json:"timeout_sec"`
}

// Digest 为定时综合汇总：在每天的固定时间把上次汇总以来各渠道的内容交给 AI 整理成一段文字。
type Digest struct {
	// Enabled：是否按时间自动生成；关闭时仍可手动生成。
	Enabled bool `json:"enabled"`
	// Times：每天生成的时间（北京时间，HH:MM）。
	Times  []string `json:"times"`
	Prompt string   `json:"prompt"`
	// Push：生成后推送到 MeoW。
	Push bool `json:"push"`
	// MaxItems：单次交给 AI 的素材条数上限，超出时保留最新的。
	MaxItems int `json:"max_items"`
}

// DefaultDigestPrompt 为默认汇总提示词；用户可在设置页修改，清空后恢复默认。
const DefaultDigestPrompt = `你是我的 VPS 资讯助理。下面是过去一段时间从各渠道收集到的信息，包括补货事件、论坛帖子和博客文章。
请整理成一份简洁的中文简报，按以下顺序分节，没有内容的小节直接省略：
1. 补货动态：哪些商家、哪些套餐补货了，持续多久，是否已售罄。
2. 优惠与新品：值得关注的促销、新品、价格信息。
3. 测评与教程：值得一看的测评或博客文章，一句话说明亮点。
4. 其他值得注意：商家公告、涨价、跑路、政策变化等。
要求：
- 合并同一件事的多条信息，不要逐条复述。
- 忽略广告软文、求购、闲聊等低价值内容。
- 保留关键数字（价格、配置、线路）和商家名，必要时附上原文链接。
- 纯文本输出，不要使用 Markdown 标题符号，全文控制在 600 字以内。`

// Ready 表示 AI 已启用且配置完整。
func (a AI) Ready() bool {
	return a.Enabled && a.BaseURL != "" && a.APIKey != "" && a.Model != ""
}

type Feed struct {
	Enabled     bool `json:"enabled"`
	IntervalSec int  `json:"interval_sec"`
	// Push：规则命中后单条推送到 MeoW；关闭时命中内容只进入页面和定时汇总。
	Push bool `json:"push"`
	// PassAll：忽略正向规则，全部视为命中（屏蔽词与版块过滤仍生效）。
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
		Meow:   Meow{NotifyErrors: true, NotifyStartup: true, HealthHours: 24},
		AI:     AI{BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat", TimeoutSec: 60},
		Digest: Digest{Times: []string{"09:00", "21:00"}, Prompt: DefaultDigestPrompt, Push: true, MaxItems: 120},
		Feeds: map[string]Feed{
			NodeSeek: {
				Enabled: true, IntervalSec: 10, Push: true,
				Rules: Rules{Scope: "all", Keywords: []string{"补货", "库存", "上新", "新品", "黑五", "促销", "优惠"}},
			},
			MeowBlog: {Enabled: true, IntervalSec: 600, Push: true, PassAll: true, Rules: Rules{Scope: "all"}},
			// 国外VPS测评广告较多，默认只进汇总、不单条推送。
			GWVPS: {Enabled: true, IntervalSec: 900, Push: false, PassAll: true, Rules: Rules{Scope: "all"}},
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
		migrateFeeds(data, c)
	}
	if strings.TrimSpace(c.Digest.Prompt) == "" {
		c.Digest.Prompt = DefaultDigestPrompt
	}
	return c, c.Validate()
}

// migrateFeeds 兼容 v0.2.x 的旧来源配置：旧版没有 push 字段，按旧语义推断——
// 不用 AI 或开启了降级推送的来源原本会推送，迁移为单条推送；否则只进汇总。
func migrateFeeds(data []byte, c *Config) {
	var old struct {
		Feeds map[string]struct {
			Push        *bool `json:"push"`
			UseAI       bool  `json:"use_ai"`
			DegradePush bool  `json:"degrade_push"`
		} `json:"feeds"`
	}
	if json.Unmarshal(data, &old) != nil {
		return
	}
	for id, f := range old.Feeds {
		cur, ok := c.Feeds[id]
		if !ok || f.Push != nil {
			continue
		}
		cur.Push = !f.UseAI || f.DegradePush
		c.Feeds[id] = cur
	}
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
	if c.Meow.HealthHours < 0 || c.Meow.HealthHours > 168 {
		return fmt.Errorf("自检间隔必须在 0–168 小时之间")
	}
	if c.AI.TimeoutSec < 5 || c.AI.TimeoutSec > 300 {
		return fmt.Errorf("AI 超时必须在 5–300 秒之间")
	}
	for _, t := range c.Digest.Times {
		if _, err := ParseClock(t); err != nil {
			return err
		}
	}
	if c.Digest.MaxItems < 10 || c.Digest.MaxItems > 500 {
		return fmt.Errorf("汇总素材上限必须在 10–500 之间")
	}
	for _, id := range FeedIDs {
		f, ok := c.Feeds[id]
		if !ok {
			return fmt.Errorf("缺少来源配置 %s", id)
		}
		if f.IntervalSec < 5 || f.IntervalSec > 86400 {
			return fmt.Errorf("%s 轮询间隔必须在 5–86400 秒之间", id)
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

// ParseClock 解析 "HH:MM"，返回当天的分钟数。
func ParseClock(s string) (int, error) {
	var h, m int
	if n, err := fmt.Sscanf(strings.TrimSpace(s), "%d:%d", &h, &m); err != nil || n != 2 || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, fmt.Errorf("汇总时间格式无效 %q，应为 HH:MM，例如 09:00", s)
	}
	return h*60 + m, nil
}
