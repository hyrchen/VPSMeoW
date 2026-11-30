// Package config 定义运行配置。配置全部保存在 SQLite 中，通过前端页面修改，
// 不依赖环境变量；缺失字段在加载时用 Defaults() 补齐。
package config

import (
	"crypto/rand"
	"encoding/hex"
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

// Config 为全部运行配置。推送条件统一由规则列表决定：
// 文章命中任一启用的 ItemRule 即为命中，补货事件命中任一启用的 StockRule 即推送。
type Config struct {
	Meow   Meow            `json:"meow"`
	AI     AI              `json:"ai"`
	Digest Digest          `json:"digest"`
	Feeds  map[string]Feed `json:"feeds"`
	Stock  Stock           `json:"stock"`
	// ItemKeepDays：文章历史保存天数，0 为永久。放在顶层，因为它对所有来源生效。
	ItemKeepDays int `json:"item_keep_days"`
	// ItemRules 为文章规则；StockRules 为补货规则。
	// 字段缺失（旧版配置）时由 Parse 从旧的来源规则集与订阅 / 关注迁移而来。
	ItemRules  []ItemRule  `json:"item_rules"`
	StockRules []StockRule `json:"stock_rules"`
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
	// MaxArticles / MaxStocks：单次交给 AI 的文章篇数与补货套餐数上限，超出时保留最新的；0 为不取该类素材。
	MaxArticles int `json:"max_articles"`
	MaxStocks   int `json:"max_stocks"`
	// MaxHours：定时简报素材的最长时间跨度（小时）。正常取“上次定时简报以来”，
	// 停机或关闭很久后第一次生成时最多往前取这么久，避免塞入过多旧内容。
	MaxHours int `json:"max_hours"`
	// ManualHours：手动生成默认汇总最近多少小时，生成时可临时修改。
	ManualHours int `json:"manual_hours"`
	// KeepDays：简报保存天数，0 为永久。
	KeepDays int `json:"keep_days"`
}

// 简报素材设置的取值范围。
const (
	MaxDigestHours = 168 // 素材时间跨度上限（7 天）
	MaxDigestItems = 500 // 单类素材条数上限
)

// MaxKeepDays 为保存天数上限；0 表示永久保存。
const MaxKeepDays = 365

// DefaultDigestPrompt 为默认汇总提示词；用户可在设置页修改，清空后恢复默认。
// 目标是让人 30 秒内看出这段时间有没有值得买的机器，而不是复述全部素材。
const DefaultDigestPrompt = `你是我的 VPS 选购助手。下面是一段时间内收集到的补货事件、论坛帖子和博客文章。
我只想在 30 秒内知道：这段时间有没有值得出手的机器（好鸡）。请据此挑选，不要复述全部素材。

输出格式（纯文本，不要用 Markdown 的 #、**、[]() 等符号）：
第一行：一句话结论，例如“有 2 款值得看：DMIT LAX.Pro 年付 $39.9 有货中”，或“没有特别值得买的”。
【值得买】最多 5 条，按推荐程度排序，每条一行：
· 商家 套餐｜关键配置｜价格｜现在能不能买（有货 / 已售罄 / 限时）｜一句理由
  链接
【可以留意】最多 3 条，每条一行，不写理由：商家或事件 + 关键信息 + 链接。
【风险提醒】只在出现跑路、涨价、大面积故障、政策变化时写，否则省略。

挑选标准：
- 优先：便宜且配置/线路有亮点的（如 CN2 GIA、9929、CMIN2、大流量、大内存）、限时促销、刚补货且仍有货的热门套餐。
- 已售罄的只在补货很频繁、值得蹲守时提一句。
- 同一件事的多条信息合并成一条；求购、出售二手、闲聊、软文直接忽略。
- 价格、配置照抄素材，不要编造；素材里没有的信息不要补。
- 全文不超过 300 字（链接不计）。没有值得写的小节直接省略。`

// legacyDigestPrompts 为旧版默认提示词。用户没改过时（仍等于旧默认）升级后换成新默认。
var legacyDigestPrompts = []string{`你是我的 VPS 资讯助理。下面是过去一段时间从各渠道收集到的信息，包括补货事件、论坛帖子和博客文章。
请整理成一份简洁的中文简报，按以下顺序分节，没有内容的小节直接省略：
1. 补货动态：哪些商家、哪些套餐补货了，持续多久，是否已售罄。
2. 优惠与新品：值得关注的促销、新品、价格信息。
3. 测评与教程：值得一看的测评或博客文章，一句话说明亮点。
4. 其他值得注意：商家公告、涨价、跑路、政策变化等。
要求：
- 合并同一件事的多条信息，不要逐条复述。
- 忽略广告软文、求购、闲聊等低价值内容。
- 保留关键数字（价格、配置、线路）和商家名，必要时附上原文链接。
- 纯文本输出，不要使用 Markdown 标题符号，全文控制在 600 字以内。`}

// Ready 表示 AI 已启用且配置完整。
func (a AI) Ready() bool {
	return a.Enabled && a.BaseURL != "" && a.APIKey != "" && a.Model != ""
}

// Feed 只保存来源的抓取设置；命中与推送由文章规则决定。
type Feed struct {
	Enabled     bool `json:"enabled"`
	IntervalSec int  `json:"interval_sec"`
}

// Rules 为一条文章规则里的匹配条件。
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

// ItemRule 为一条文章规则：作用于选定来源，命中的文章都进入文章历史与简报，Push 决定是否另外单条推送。
type ItemRule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Sources 为作用的来源 ID，空表示全部来源。
	Sources []string `json:"sources"`
	// Push：命中后另外单条推送到 MeoW；无论是否推送，命中内容都进入文章历史与定时简报。
	Push bool `json:"push"`
	// PassAll：跳过正向条件，来源的新文章全部命中（屏蔽词与版块过滤仍生效）。
	PassAll bool  `json:"pass_all"`
	Match   Rules `json:"match"`
}

// AppliesTo 表示规则是否作用于该来源。
func (r ItemRule) AppliesTo(source string) bool {
	return len(r.Sources) == 0 || slices.Contains(r.Sources, source)
}

// StockRule 为一条补货规则：Merchants 中商家的全部套餐，以及 Products 中单独选定的套餐。
type StockRule struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Enabled   bool     `json:"enabled"`
	Merchants []string `json:"merchants"`
	Products  []string `json:"products"`
	// PushSoldout：售罄也推送；默认只推送补货。
	PushSoldout bool `json:"push_soldout"`
	// PushNew：规则涉及的商家（整家或其中几款）上架新套餐时推送。新建规则默认开启；
	// 旧版配置没有此字段时按开启迁移（v0.5.4 起整家规则即会推送新上架）。
	PushNew bool `json:"push_new"`
}

// MerchantIDs 返回规则涉及的商家：整家选中的，以及单独选中套餐所属的，去重。
func (r StockRule) MerchantIDs() []string {
	out := slices.Clone(r.Merchants)
	for _, p := range r.Products {
		if m := ProductMerchant(p); !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

// Covers 表示规则是否覆盖该产品（整家选中或单独选中）。
func (r StockRule) Covers(merchant, product string) bool {
	return slices.Contains(r.Merchants, merchant) || slices.Contains(r.Products, product)
}

// Stock 为补货监控的全局设置；推送哪些商家与套餐由补货规则决定。
// CooldownMin、StaleMin 为 0 表示关闭（默认）。
type Stock struct {
	Enabled bool `json:"enabled"`
	// CooldownMin：同一套餐推送补货后，这段时间内不再推送。
	CooldownMin int `json:"cooldown_min"`
	// StaleMin：断线恢复后，发生时间早于这段时间的事件只记录不推送。
	StaleMin int `json:"stale_min"`
	// NotifyNewMerchants：商家目录里出现新商家时推送（不依赖补货规则，关闭时只记入历史）。
	NotifyNewMerchants bool `json:"notify_new_merchants"`
	// KeepDays：补货历史保存天数，0 为永久。
	KeepDays int `json:"keep_days"`
}

// MaxStockMin 为冷却与时效的上限（7 天，与库存事件保留期一致）。
const MaxStockMin = 7 * 24 * 60

// ProductMerchant 从产品 ID（形如 "dmit:253"）取出商家 ID。
func ProductMerchant(id string) string {
	m, _, _ := strings.Cut(id, ":")
	return m
}

// EventMerchants 返回需要请求补货事件的商家：启用的补货规则涉及的商家，去重排序。
// 补货监控停用时为空，完全不请求事件接口。
func (c *Config) EventMerchants() []string {
	if !c.Stock.Enabled {
		return nil
	}
	set := map[string]bool{}
	for _, r := range c.StockRules {
		if !r.Enabled {
			continue
		}
		for _, m := range r.Merchants {
			set[m] = true
		}
		for _, id := range r.Products {
			if m := ProductMerchant(id); m != "" {
				set[m] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for m := range set {
		out = append(out, m)
	}
	slices.Sort(out)
	return out
}

// NewRuleID 生成规则 ID。
func NewRuleID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ItemRule 按 ID 查找文章规则。
func (c *Config) ItemRule(id string) (int, bool) {
	i := slices.IndexFunc(c.ItemRules, func(r ItemRule) bool { return r.ID == id })
	return i, i >= 0
}

// StockRule 按 ID 查找补货规则。
func (c *Config) StockRule(id string) (int, bool) {
	i := slices.IndexFunc(c.StockRules, func(r StockRule) bool { return r.ID == id })
	return i, i >= 0
}

// defaultItemRules 为新安装的文章规则，与旧版默认行为一致。
func defaultItemRules() []ItemRule {
	return []ItemRule{
		{ID: "ns-default", Name: "NodeSeek 补货与优惠", Enabled: true, Sources: []string{NodeSeek}, Push: true,
			Match: Rules{Scope: "all", Keywords: []string{"补货", "库存", "上新", "新品", "黑五", "促销", "优惠"}}},
		{ID: "mb-default", Name: "MeowVPS 全部文章", Enabled: true, Sources: []string{MeowBlog}, Push: true, PassAll: true, Match: Rules{Scope: "all"}},
		// 国外VPS测评广告较多，默认不单条推送，只用于历史与简报。
		{ID: "gw-default", Name: "国外VPS测评 全部文章（不推送）", Enabled: true, Sources: []string{GWVPS}, PassAll: true, Match: Rules{Scope: "all"}},
	}
}

func Defaults() *Config {
	return &Config{
		Meow: Meow{NotifyErrors: true, NotifyStartup: true, HealthHours: 24},
		AI:   AI{BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-chat", TimeoutSec: 60},
		Digest: Digest{Times: []string{"09:00", "21:00"}, Prompt: DefaultDigestPrompt, Push: true,
			MaxArticles: 80, MaxStocks: 40, MaxHours: 48, ManualHours: 24, KeepDays: 30},
		Feeds: map[string]Feed{
			NodeSeek: {Enabled: true, IntervalSec: 10},
			MeowBlog: {Enabled: true, IntervalSec: 600},
			GWVPS:    {Enabled: true, IntervalSec: 900},
		},
		Stock:        Stock{Enabled: true, NotifyNewMerchants: true, KeepDays: 7},
		ItemKeepDays: 30,
		ItemRules:    defaultItemRules(),
		StockRules:   []StockRule{},
	}
}

// Clone 深拷贝配置，供修改后整体替换。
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

// Parse 把存储中的 JSON 合并到默认值上，迁移旧版字段，再做校验。
func Parse(data []byte) (*Config, error) {
	c := Defaults()
	// encoding/json 解码到已有 map 时保留未出现的键，新增来源因此自动沿用默认值。
	if len(data) > 0 {
		if err := json.Unmarshal(data, c); err != nil {
			return nil, fmt.Errorf("配置 JSON 无效: %w", err)
		}
		if err := migrateRules(data, c); err != nil {
			return nil, err
		}
	}
	if p := strings.TrimSpace(c.Digest.Prompt); p == "" || slices.Contains(legacyDigestPrompts, p) {
		c.Digest.Prompt = DefaultDigestPrompt
	}
	return c, c.Validate()
}

// legacy 为规则化之前的配置字段（v0.1–v0.4）。
type legacy struct {
	ItemRules  *json.RawMessage `json:"item_rules"`
	StockRules *json.RawMessage `json:"stock_rules"`
	Feeds      map[string]struct {
		Push        *bool `json:"push"`
		UseAI       bool  `json:"use_ai"`
		DegradePush bool  `json:"degrade_push"`
		PassAll     bool  `json:"pass_all"`
		Rules       Rules `json:"rules"`
	} `json:"feeds"`
	Meow struct {
		NotifyNewMerchants *bool `json:"notify_new_merchants"` // v0.6.0 存在推送设置里
	} `json:"meow"`
	Digest struct {
		MaxItems    *int            `json:"max_items"` // v0.7.0 及以前：文章与补货共用一个上限，补货最多占一半
		MaxArticles json.RawMessage `json:"max_articles"`
	} `json:"digest"`
	Stock struct {
		NotifyNewMerchants *bool     `json:"notify_new_merchants"`
		Subscribed         *[]string `json:"subscribed"`
		Watch              []string  `json:"watch"`
		PushSoldout        bool      `json:"push_soldout"`
		Push               bool      `json:"push"`      // v0.1
		Merchants          []string  `json:"merchants"` // v0.1
	} `json:"stock"`
}

var feedNames = map[string]string{NodeSeek: "NodeSeek", MeowBlog: "MeowVPS", GWVPS: "国外VPS测评"}

// migrateRules 把旧版配置转换为规则，升级后推送行为保持不变：
//   - 每个来源的规则集变成一条只作用于该来源的文章规则；旧版不单条推送的来源，规则不单条推送。
//     旧版没有 push 字段（v0.2）时按旧语义推断：不用 AI 或开启了降级推送的来源原本会推送。
//   - 每个订阅的商家变成一条整家规则；单独关注的套餐按商家合并成规则，已订阅整家的商家不再重复。
//     v0.1 在开启推送时按 merchants 过滤，同样迁移为订阅。
//
// 新版字段已存在时不迁移，用户删光规则后也不会被旧字段复活。
func migrateRules(data []byte, c *Config) error {
	var old legacy
	if err := json.Unmarshal(data, &old); err != nil {
		return fmt.Errorf("配置 JSON 无效: %w", err)
	}
	// v0.7.0 及以前的共用上限：补货最多占一半，其余给文章；改过上限的用户升级后总量不变。
	if old.Digest.MaxItems != nil && old.Digest.MaxArticles == nil {
		if n := *old.Digest.MaxItems; n != 120 { // 120 为旧默认，沿用新默认值
			c.Digest.MaxStocks = n / 2
			c.Digest.MaxArticles = n - n/2
		}
	}
	if old.ItemRules == nil && len(old.Feeds) > 0 {
		var rules []ItemRule
		for _, id := range FeedIDs {
			f, ok := old.Feeds[id]
			if !ok {
				// 旧配置里没有这个来源：沿用该来源的默认规则。
				for _, r := range defaultItemRules() {
					if r.AppliesTo(id) && len(r.Sources) > 0 {
						rules = append(rules, r)
					}
				}
				continue
			}
			push := !f.UseAI || f.DegradePush
			if f.Push != nil {
				push = *f.Push
			}
			if f.Rules.Scope == "" {
				f.Rules.Scope = "all"
			}
			if !f.PassAll && !f.Rules.HasPositive() {
				continue // 旧版不会出现：未全部接收时至少有一条正向规则
			}
			rules = append(rules, ItemRule{ID: NewRuleID(), Name: feedNames[id] + " 规则", Enabled: true,
				Sources: []string{id}, Push: push, PassAll: f.PassAll, Match: f.Rules})
		}
		c.ItemRules = rules
	}
	if old.Stock.NotifyNewMerchants == nil && old.Meow.NotifyNewMerchants != nil {
		c.Stock.NotifyNewMerchants = *old.Meow.NotifyNewMerchants
	}
	if old.StockRules == nil {
		subscribed := old.Stock.Merchants
		if old.Stock.Subscribed != nil {
			subscribed = *old.Stock.Subscribed
		} else if !old.Stock.Push {
			subscribed = nil
		}
		var rules []StockRule
		for _, m := range subscribed {
			rules = append(rules, StockRule{ID: NewRuleID(), Name: m + " 整家", Enabled: true, Merchants: []string{m}, PushSoldout: old.Stock.PushSoldout, PushNew: true})
		}
		byMerchant := map[string][]string{}
		var order []string
		for _, id := range old.Stock.Watch {
			m := ProductMerchant(id)
			if m == "" || slices.Contains(subscribed, m) {
				continue
			}
			if _, ok := byMerchant[m]; !ok {
				order = append(order, m)
			}
			byMerchant[m] = append(byMerchant[m], id)
		}
		for _, m := range order {
			rules = append(rules, StockRule{ID: NewRuleID(), Name: fmt.Sprintf("%s 关注 %d 款", m, len(byMerchant[m])), Enabled: true,
				Products: byMerchant[m], PushSoldout: old.Stock.PushSoldout})
		}
		if rules == nil {
			rules = []StockRule{}
		}
		c.StockRules = rules
	} else {
		migratePushNew(*old.StockRules, c)
	}
	return nil
}

// migratePushNew：v0.5.9 及以前的补货规则没有 push_new 字段。当时整家规则会推送新上架、
// 只选几款的不会，升级后保持这一行为；字段已存在的规则按保存的值。
func migratePushNew(raw json.RawMessage, c *Config) {
	var rules []map[string]json.RawMessage
	if json.Unmarshal(raw, &rules) != nil {
		return
	}
	for i := range c.StockRules {
		if i >= len(rules) {
			break
		}
		if _, ok := rules[i]["push_new"]; !ok {
			c.StockRules[i].PushNew = len(c.StockRules[i].Merchants) > 0
		}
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
	if err := ValidateDigestLimits(c.Digest.MaxArticles, c.Digest.MaxStocks); err != nil {
		return err
	}
	for _, h := range []struct {
		name string
		v    int
	}{{"定时简报最长时间跨度", c.Digest.MaxHours}, {"手动生成默认时间范围", c.Digest.ManualHours}} {
		if h.v < 1 || h.v > MaxDigestHours {
			return fmt.Errorf("%s必须在 1–%d 小时之间", h.name, MaxDigestHours)
		}
	}
	for _, id := range FeedIDs {
		f, ok := c.Feeds[id]
		if !ok {
			return fmt.Errorf("缺少来源配置 %s", id)
		}
		if f.IntervalSec < 5 || f.IntervalSec > 86400 {
			return fmt.Errorf("%s 轮询间隔必须在 5–86400 秒之间", feedNames[id])
		}
	}
	ids := map[string]bool{}
	for _, r := range c.ItemRules {
		if err := r.Validate(); err != nil {
			return err
		}
		if ids[r.ID] {
			return fmt.Errorf("规则 ID 重复：%s", r.ID)
		}
		ids[r.ID] = true
	}
	for _, r := range c.StockRules {
		if err := r.Validate(); err != nil {
			return err
		}
		if ids[r.ID] {
			return fmt.Errorf("规则 ID 重复：%s", r.ID)
		}
		ids[r.ID] = true
	}
	for _, d := range []struct {
		name string
		v    int
	}{{"文章", c.ItemKeepDays}, {"补货历史", c.Stock.KeepDays}, {"简报", c.Digest.KeepDays}} {
		if d.v < 0 || d.v > MaxKeepDays {
			return fmt.Errorf("%s保存天数必须在 1–%d 之间，0 为永久保存", d.name, MaxKeepDays)
		}
	}
	s := c.Stock
	if s.CooldownMin < 0 || s.CooldownMin > MaxStockMin || s.StaleMin < 0 || s.StaleMin > MaxStockMin {
		return fmt.Errorf("冷却与时效必须在 1–%d 分钟之间，0 为关闭", MaxStockMin)
	}
	return nil
}

// ValidateDigestLimits 校验简报素材的条数上限：各自 0–MaxDigestItems，且不能都为 0。
func ValidateDigestLimits(articles, stocks int) error {
	if articles < 0 || articles > MaxDigestItems || stocks < 0 || stocks > MaxDigestItems {
		return fmt.Errorf("素材上限必须在 0–%d 之间，0 为不取该类素材", MaxDigestItems)
	}
	if articles == 0 && stocks == 0 {
		return fmt.Errorf("文章与补货的素材上限不能都为 0")
	}
	return nil
}

// Validate 校验一条文章规则。
func (r ItemRule) Validate() error {
	if r.ID == "" {
		return fmt.Errorf("规则缺少 ID")
	}
	if strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("规则名称不能为空")
	}
	for _, s := range r.Sources {
		if !slices.Contains(FeedIDs, s) {
			return fmt.Errorf("规则「%s」的来源 %q 不存在", r.Name, s)
		}
	}
	switch r.Match.Scope {
	case "title", "summary", "all":
	default:
		return fmt.Errorf("规则「%s」的匹配范围只允许 title、summary、all", r.Name)
	}
	if !r.PassAll && !r.Match.HasPositive() {
		return fmt.Errorf("规则「%s」未勾选“全部接收”时至少需要一个条件", r.Name)
	}
	for _, p := range r.Match.Regex {
		if _, err := regexp.Compile("(?i)" + p); err != nil {
			return fmt.Errorf("规则「%s」的正则无效 %q: %v", r.Name, p, err)
		}
	}
	return nil
}

// Validate 校验一条补货规则。
func (r StockRule) Validate() error {
	if r.ID == "" {
		return fmt.Errorf("规则缺少 ID")
	}
	if strings.TrimSpace(r.Name) == "" {
		return fmt.Errorf("规则名称不能为空")
	}
	if len(r.Merchants)+len(r.Products) == 0 {
		return fmt.Errorf("规则「%s」至少要选一个商家或套餐", r.Name)
	}
	for _, id := range r.Products {
		if ProductMerchant(id) == "" || !strings.Contains(id, ":") {
			return fmt.Errorf("规则「%s」的套餐 ID 格式无效 %q，应为 商家:编号", r.Name, id)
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
