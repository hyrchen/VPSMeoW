package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

func TestGenerateDigest(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	var material, prompt string
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		prompt, material = req.Messages[0].Content, req.Messages[1].Content
		w.Write([]byte(`{"model":"m-1","choices":[{"message":{"content":"## 值得买\n**DMIT** 今日简报正文"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`))
	}))
	defer aiSrv.Close()

	// AI 未配置时报错。
	if _, err := a.GenerateDigest(ctx, a.ManualOptions()); err == nil {
		t.Fatal("AI 未配置时应报错")
	}
	cfg := a.Config().Clone()
	cfg.AI = config.AI{Enabled: true, BaseURL: aiSrv.URL, APIKey: "k", Model: "m", TimeoutSec: 10}
	cfg.Digest.Prompt = "我的提示词"
	a.SaveConfig(ctx, cfg)

	// 没有素材时不调用 AI。
	if d, err := a.GenerateDigest(ctx, a.ScheduleOptions()); err != nil || d != nil {
		t.Fatalf("无素材应跳过: %v %v", d, err)
	}
	// 模拟时间流逝：把上次汇总截止时间往前挪，避免与下面插入的素材落在同一秒。
	a.Store.Set(ctx, digestLastKey, time.Now().Add(-time.Minute).Format(time.RFC3339))

	now := time.Now().Add(-5 * time.Second)
	a.Store.InsertItem(ctx, &store.Item{Source: config.NodeSeek, GUID: "g1", Title: "DMIT 黑五", Link: "https://x/1", Summary: "年付 39",
		Category: "promo", Published: now, Fetched: now, Status: store.StatusMatched, PushStatus: store.PushNone})
	a.Store.InsertItem(ctx, &store.Item{Source: config.NodeSeek, GUID: "g2", Title: "闲聊", Link: "https://x/2",
		Published: now, Fetched: now, Status: store.StatusFiltered, PushStatus: store.PushNone})
	sec := int64(90)
	a.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 1, Type: "restock", TS: now, Received: now, ProductID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX.Pro", Price: "$39.9/年", PushStatus: store.PushNone})
	a.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 2, Type: "soldout", TS: now, Received: now, ProductID: "dmit:1", Merchant: "dmit", MerchantName: "DMIT", Name: "LAX.Pro", Price: "$39.9/年", InStockSec: &sec, PushStatus: store.PushNone})
	// 断线续传补拉到的旧事件：发生在上次汇总之前，但写入在之后，也应进入本次汇总。
	a.Store.InsertStockEvent(ctx, &store.StockEvent{Seq: 3, Type: "restock", TS: now.Add(-time.Hour), Received: now, ProductID: "dmit:9", Merchant: "dmit", MerchantName: "DMIT", Name: "Late.Pro", PushStatus: store.PushNone})

	// 手动生成：只是预览，不推送，也不推进定时区间。
	before, _, _ := a.Store.Get(ctx, digestLastKey)
	md, err := a.GenerateDigest(ctx, a.ManualOptions())
	if err != nil || md == nil {
		t.Fatalf("手动生成失败: %v", err)
	}
	if after, _, _ := a.Store.Get(ctx, digestLastKey); after != before {
		t.Errorf("手动生成不应推进定时区间: %s → %s", before, after)
	}
	if got := m.sent(); len(got) != 0 || md.PushStatus != store.PushNone {
		t.Errorf("手动生成不应推送: %v", got)
	}
	if _, err := a.PushDigest(ctx, md.ID); err != nil || len(m.sent()) != 1 {
		t.Errorf("手动推送失败: %v", err)
	}
	m.reset()

	d, err := a.GenerateDigest(ctx, a.ScheduleOptions())
	if err != nil || d == nil {
		t.Fatalf("生成失败: %v", err)
	}
	if prompt != "我的提示词" || d.Content != "【值得买】\nDMIT 今日简报正文" || d.ItemCount != 1 || d.StockCount != 3 {
		t.Errorf("汇总结果错误: prompt=%q %+v", prompt, d)
	}
	if d.Model != "m-1" || d.PromptTokens != 100 || d.CompletionTokens != 20 {
		t.Errorf("应记录模型与用量: %+v", d)
	}
	if saved, ok, _ := a.Store.DigestMaterial(ctx, d.ID); !ok || saved != material {
		t.Error("应保存交给 AI 的素材原文")
	}
	if !strings.Contains(material, "DMIT 黑五") || strings.Contains(material, "闲聊") {
		t.Errorf("素材应只含命中内容:\n%s", material)
	}
	if !strings.Contains(material, "LAX.Pro $39.9/年") || !strings.Contains(material, "补货 1 次，已售罄") || !strings.Contains(material, "Late.Pro") {
		t.Errorf("补货事件应按产品归并并带价格、包含迟到事件:\n%s", material)
	}
	if got := m.sent(); len(got) != 1 || !strings.Contains(got[0], "VPS") {
		t.Errorf("定时生成应推送: %v", got)
	}
	// 再次定时生成：上次之后没有新内容。
	if d, _ := a.GenerateDigest(ctx, a.ScheduleOptions()); d != nil {
		t.Error("没有新内容时不应重复生成")
	}
	if p, _ := a.PreviewMaterial(ctx, a.ScheduleOptions()); p == nil || p.Text != "" {
		t.Errorf("定时区间内无新内容时预览应为空: %+v", p)
	}
	// 手动可以选更短的范围与更少的条数：最近 1 小时内只有 5 秒前的素材，补货上限 1。
	o := a.ManualOptions()
	o.Hours, o.MaxStocks = 1, 1
	if p, _ := a.PreviewMaterial(ctx, o); p == nil || p.Products != 1 || p.OmitStocks != 1 || p.Articles != 1 {
		t.Errorf("手动预览应按所选条数截断: %+v", p)
	}
	o.MaxArticles, o.MaxStocks = 0, 0
	if _, err := a.GenerateDigest(ctx, o); err == nil {
		t.Error("两类上限都为 0 时应报错")
	}
}

func TestNextDigestTime(t *testing.T) {
	base := time.Date(2026, 11, 29, 10, 0, 0, 0, CST)
	if got := nextDigestTime([]string{"21:00", "09:00"}, base); !got.Equal(time.Date(2026, 11, 29, 21, 0, 0, 0, CST)) {
		t.Errorf("下一次 = %v", got)
	}
	if got := nextDigestTime([]string{"09:00"}, base); !got.Equal(time.Date(2026, 11, 30, 9, 0, 0, 0, CST)) {
		t.Errorf("应顺延到次日: %v", got)
	}
	if !nextDigestTime(nil, base).IsZero() {
		t.Error("未配置时间应返回零值")
	}
}

func TestDigestTitle(t *testing.T) {
	am := &store.Digest{Trigger: "schedule", CreatedAt: time.Date(2026, 11, 29, 9, 0, 0, 0, CST)}
	pm := &store.Digest{Trigger: "schedule", CreatedAt: time.Date(2026, 11, 29, 21, 0, 0, 0, CST)}
	manual := &store.Digest{Trigger: "manual", CreatedAt: am.CreatedAt}
	if digestTitle(am) != "📰 VPS 早报" || digestTitle(pm) != "📰 VPS 晚报" || digestTitle(manual) != "📰 VPS 简报" {
		t.Error("简报标题错误")
	}
}

// 简报推送失败应进入待重试，之后补推成功。
func TestDigestPushRetry(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	d := &store.Digest{CreatedAt: time.Now(), PeriodStart: time.Now(), PeriodEnd: time.Now(), Content: "x", Trigger: "manual", PushStatus: store.PushNone}
	if err := a.Store.InsertDigest(ctx, d); err != nil {
		t.Fatal(err)
	}
	m.setFail(true)
	a.pushDigest(ctx, d)
	if d.PushStatus != store.PushPending {
		t.Fatalf("推送失败应待重试，状态 = %s", d.PushStatus)
	}
	if !a.retryPendingDigests(ctx) {
		t.Fatal("仍失败时应报告有待补推")
	}
	m.setFail(false)
	if a.retryPendingDigests(ctx) {
		t.Fatal("补推成功后不应再有待补推")
	}
	if got := m.sent(); len(got) != 1 {
		t.Fatalf("应补推一次，得到 %v", got)
	}
}

// 模型常带的 Markdown 标记应被清理成纯文本，链接保留地址。
func TestCleanDigest(t *testing.T) {
	in := "### 值得买\n\n\n- **DMIT** LAX [链接](https://x.com/a)\n* `CN2`\n---\n结尾"
	want := "【值得买】\n\n· DMIT LAX 链接 https://x.com/a\n· CN2\n\n结尾"
	if got := cleanDigest(in); got != want {
		t.Errorf("cleanDigest =\n%q\nwant\n%q", got, want)
	}
	if got := cleanDigest("价格 $3*4 不变"); got != "价格 $3*4 不变" {
		t.Errorf("不应改动普通星号: %q", got)
	}
}

// 简报素材：新上架的套餐写“新上架”，之后补货的照常计次；不写成“补货 0 次”。
func TestStockLinesNewListing(t *testing.T) {
	now := time.Now()
	lines := stockLines([]*store.StockEvent{
		{Seq: -1, Type: "new", TS: now.Add(-3 * time.Minute), ProductID: "a", MerchantName: "M", Name: "A"},
		{Seq: -2, Type: "new", TS: now.Add(-2 * time.Minute), ProductID: "b", MerchantName: "M", Name: "B", InStock: true},
		{Seq: 10, Type: "restock", TS: now.Add(-time.Minute), ProductID: "a", MerchantName: "M", Name: "A"},
	})
	if len(lines) != 2 {
		t.Fatalf("lines = %+v", lines)
	}
	if !strings.Contains(lines[0].text, "M B：新上架，目前有货") {
		t.Errorf("新上架有货 = %q", lines[0].text)
	}
	if !strings.Contains(lines[1].text, "M A：新上架，补货 1 次，目前有货") {
		t.Errorf("新上架后补货 = %q", lines[1].text)
	}
}

// 素材：同标题帖子合并、附上命中条件、摘要与标题重复时不再写一遍。
func TestBuildMaterialDedup(t *testing.T) {
	now := time.Now()
	items := []*store.Item{
		{Source: config.NodeSeek, Title: "DMIT 黑五 年付39", Summary: "DMIT 黑五 年付39 详情", RuleReason: "规则:默认 | 关键词:黑五", Published: now},
		{Source: config.NodeSeek, Title: "DMIT黑五，年付 39！", Published: now},
		{Source: config.NodeSeek, Title: "另一个帖子", Summary: "正文摘要", Published: now},
	}
	m := buildMaterial(now.Add(-time.Hour), now, items, nil, 100, 100)
	for _, want := range []string{"命中 黑五（关键词）", "同标题 2 帖", "正文摘要", "2 篇文章（已合并 1 篇同标题帖子）"} {
		if !strings.Contains(m.text, want) {
			t.Errorf("素材缺少 %q:\n%s", want, m.text)
		}
	}
	if strings.Count(m.text, "DMIT") != 1 || m.items != 3 {
		t.Errorf("同标题应只写一次，计数仍为 3:\n%s", m.text)
	}
}

// 超出素材上限时注明省略数量，计数为实际包含的条数，并保留最新的。
func TestBuildMaterialTruncation(t *testing.T) {
	now := time.Now()
	var items []*store.Item
	for i := range 15 {
		items = append(items, &store.Item{Source: config.NodeSeek, Title: fmt.Sprintf("帖子%02d", i), Published: now})
	}
	var events []*store.StockEvent
	for i := range 8 {
		id := fmt.Sprintf("p%d", i)
		events = append(events, &store.StockEvent{Seq: int64(i + 1), Type: "restock", ProductID: id, Name: "套餐" + id, MerchantName: "M", TS: now})
	}
	// p0 最后又补货一次：按最后变化排序后它是最新的，截断时应保留。
	events = append(events, &store.StockEvent{Seq: 100, Type: "restock", ProductID: "p0", Name: "套餐p0", MerchantName: "M", TS: now})

	m := buildMaterial(now.Add(-time.Hour), now, items, events, 5, 5)
	if m.omitStocks != 3 || m.events != 6 { // 补货上限 5 个产品：p0 两条 + 4 个各一条
		t.Errorf("补货：省略 %d，包含 %d 条事件", m.omitStocks, m.events)
	}
	if m.items != 5 || m.omitItems != 10 {
		t.Errorf("文章：包含 %d，省略 %d", m.items, m.omitItems)
	}
	for _, want := range []string{"另有 3 个产品", "另有 10 篇较早的文章", "帖子14", "套餐p0"} {
		if !strings.Contains(m.text, want) {
			t.Errorf("素材缺少 %q:\n%s", want, m.text)
		}
	}
	if strings.Contains(m.text, "帖子00") || strings.Contains(m.text, "套餐p1") {
		t.Errorf("应保留最新的内容:\n%s", m.text)
	}
}

// 简报的系统提示词要带上按订阅规则整理的"关注侧重"：勾了单条推送的展开，只进简报的概览。
func TestDigestPromptIncludesRuleFocus(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	var got string
	aiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		got = req.Messages[0].Content
		w.Write([]byte(`{"model":"m-1","choices":[{"message":{"content":"今日无好价"}}]}`))
	}))
	defer aiSrv.Close()

	cfg := a.Config().Clone()
	cfg.AI = config.AI{Enabled: true, BaseURL: aiSrv.URL, APIKey: "k", Model: "m", TimeoutSec: 10}
	cfg.Digest.Prompt = "我的提示词"
	cfg.ItemRules = []config.ItemRule{
		{ID: "r1", Name: "MeoW 全部文章", Enabled: true, Sources: []string{config.MeowBlog}, Push: true, PassAll: true, Match: config.Rules{Scope: "all"}},
		{ID: "r2", Name: "NodeSeek 关键词", Enabled: true, Sources: []string{config.NodeSeek}, Match: config.Rules{Scope: "all", Keywords: []string{"补货", "促销"}}},
		{ID: "r3", Name: "已停用的规则", Enabled: false, Sources: []string{config.NodeSeek}, Push: true, PassAll: true, Match: config.Rules{Scope: "all"}},
	}
	cfg.Subscription = config.StockSubscription{Merchants: []string{"dmit"}, Series: []config.StockSeries{{Merchant: "green", Line: "ssd"}}, Products: []string{"bwh:1"}, Keywords: []string{"9929"}, PushRestock: true}
	cfg.Stock.Exchange = config.Exchange{Enabled: true, Token: "private-token", IntervalSec: 180}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	a.Store.Set(ctx, digestLastKey, time.Now().Add(-time.Minute).Format(time.RFC3339))
	now := time.Now().Add(-5 * time.Second)
	a.Store.InsertItem(ctx, &store.Item{Source: config.NodeSeek, GUID: "g1", Title: "DMIT 黑五", Link: "https://x/1",
		Published: now, Fetched: now, Status: store.StatusMatched, PushStatus: store.PushNone})
	if _, err := a.GenerateDigest(ctx, a.ManualOptions()); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"我的提示词", "用户关注侧重", "[重点] MeoW 全部文章", "[概览] NodeSeek 关键词", "关键词 补货、促销", "[补货] 整家 dmit", "系列 green/ssd", "单款 bwh:1", "关键词 9929", "[补货] DataWave 交易所"} {
		if !strings.Contains(got, want) {
			t.Errorf("提示词缺少 %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, cfg.Stock.Exchange.Token) {
		t.Error("提示词不得暴露交易所令牌")
	}
	if strings.Contains(got, "已停用的规则") {
		t.Error("停用的规则不应出现在提示词里")
	}
}
