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
// DefaultDigestPrompt 为默认的简报提示词：目标是在 30 秒内看出有没有值得买的机器，
// 以及自己重点关注的渠道有没有值得留意的新东西，而不是复述全部素材。
const DefaultDigestPrompt = `你是我的 VPS 情报助手。下面是一段时间内收集到的补货事件、论坛帖子和博客文章。
我只想在 30 秒内知道：这段时间有没有值得出手的机器，以及我重点关注的渠道有没有值得留意的新内容。请据此挑选，不要复述全部素材。
如果系统另外给出了“用户关注侧重”，那是按我的订阅规则整理的：标“重点”的渠道要展开写，标“概览”的简要带过。

输出格式（纯文本，不要用 Markdown 的 #、**、[]() 等符号）：
第一行：一句话结论，例如“有 2 款值得看：DMIT LAX.Pro 年付 $39.9 有货中”，或“没有特别值得买的，但 MeoW 出了新品测评”。
【值得买】最多 5 条，按推荐程度排序，每条一行：
· 商家 套餐｜关键配置｜价格｜现在能不能买（有货 / 已售罄 / 限时）｜一句理由
  链接
【新品与动态】只在重点渠道有值得看的新内容时写，最多 3 条：是什么、有什么亮点、适合谁，一条一句话。
【可以留意】最多 3 条，每条一行，不写理由：商家或事件 + 关键信息 + 链接。
【风险提醒】只在出现跑路、涨价、大面积故障、政策变化时写，否则省略。

挑选标准：
- 优先：便宜且配置/线路有亮点的（如 CN2 GIA、9929、CMIN2、大流量、大内存）、限时促销、刚补货且仍有货的热门套餐。
- 标“重点”的渠道即使没有好价也要体现（例如新品发布、测评结论），不要因为“不值得买”就省略。
- 已售罄的只在补货很频繁、值得蹲守时提一句。
- 同一件事的多条信息合并成一条；求购、出售二手、闲聊、软文直接忽略。
- 价格、配置照抄素材，不要编造；素材里没有的信息不要补。
- 全文不超过 350 字（链接不计）。没有值得写的小节直接省略。`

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
	// PushNew：规则涉及的商家（整家或其中几款）上架新套餐时推送。新建规则默认开启。
	PushNew bool `json:"push_new"`
	// PushPrice：规则涉及的套餐改价时推送（涨价、降价都会推）。默认关闭，避免频繁调价打扰。
	PushPrice bool `json:"push_price"`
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
	// Exchange：DataWave 交易所的在售挂单，挂单在目录里表现为“DataWave 交易所”这家商家的套餐。
	Exchange Exchange `json:"exchange"`
}

// Exchange 为 DataWave 交易所监控设置。挂单与 StockPing 的套餐共用同一套规则、历史与推送，
// 因此没有单独的页面：新挂单算“新上架”，挂单改价算“价格变动”，挂单卖出后从目录移除。
type Exchange struct {
	Enabled bool `json:"enabled"`
	// Token 为登录后的 DataWave_token（JWT）。轮询会持续给它续期；
	// 服务停超过闲置时限后失效，需要重新填写。
	Token string `json:"token"`
	// IntervalSec 为轮询间隔（秒）。
	IntervalSec int `json:"interval_sec"`
}

// 交易所轮询间隔的取值范围。
const (
	MinExchangeSec = 60
	MaxExchangeSec = 3600
)

// MaxStockMin 为冷却与时效的上限（7 天，与库存事件保留期一致）。
const MaxStockMin = 7 * 24 * 60

// ProductMerchant 从产品 ID（形如 "dmit:253"）取出商家 ID。
func ProductMerchant(id string) string {
	m, _, _ := strings.Cut(id, ":")
	return m
}

// ExchangeMerchant 为 DataWave 交易挂在目录与补货规则里的商家 ID。
// 它不是 StockPing 的商家，事件与目录都由本地轮询生成，因此请求 StockPing 时要排除。
const ExchangeMerchant = "dw-exchange"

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

// StockPingMerchants 返回要向 StockPing 请求事件的商家：启用规则涉及的商家里去掉交易所。
// 交易所挂单由本地轮询，混进 StockPing 的商家过滤只会多一个空请求。
func (c *Config) StockPingMerchants() []string {
	merchants := c.EventMerchants()
	out := make([]string, 0, len(merchants))
	for _, m := range merchants {
		if m != ExchangeMerchant {
			out = append(out, m)
		}
	}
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
		Stock: Stock{Enabled: true, NotifyNewMerchants: true, KeepDays: 7,
			Exchange: Exchange{IntervalSec: 180}},
		// 文章与补货规则都不预置：命中什么完全由用户自己建的规则决定，空列表时页面给出新建引导。
		ItemKeepDays: 30,
		ItemRules:    []ItemRule{},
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

// Parse 把存储中的 JSON 合并到默认值上，再做校验。
func Parse(data []byte) (*Config, error) {
	c := Defaults()
	// encoding/json 解码到已有 map 时保留未出现的键，新增来源因此自动沿用默认值。
	if len(data) > 0 {
		if err := json.Unmarshal(data, c); err != nil {
			return nil, fmt.Errorf("配置 JSON 无效: %w", err)
		}
	}
	if strings.TrimSpace(c.Digest.Prompt) == "" {
		c.Digest.Prompt = DefaultDigestPrompt
	}
	return c, c.Validate()
}

var feedNames = map[string]string{NodeSeek: "NodeSeek", MeowBlog: "MeowVPS", GWVPS: "国外VPS测评"}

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
	if s.Exchange.IntervalSec < MinExchangeSec || s.Exchange.IntervalSec > MaxExchangeSec {
		return fmt.Errorf("交易所刷新间隔必须在 %d–%d 秒之间", MinExchangeSec, MaxExchangeSec)
	}
	if s.Exchange.Enabled && strings.TrimSpace(s.Exchange.Token) == "" {
		return fmt.Errorf("启用交易所监控需要填写 DataWave_token（登录 datawave.sh 后从 Cookie 复制）")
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
