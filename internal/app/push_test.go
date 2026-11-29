package app

import (
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/notify"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

func sev(seq int64, merchant, typ, id, reason string) *store.StockEvent {
	return &store.StockEvent{Seq: seq, Merchant: merchant, MerchantName: strings.ToUpper(merchant), Type: typ, ProductID: id,
		Name: "套餐" + id, SpecText: "1C1G", URL: "https://buy/" + id, TS: time.Now(), MatchReason: reason, Picked: reason == "我的套餐"}
}

func TestPlanStockPushes(t *testing.T) {
	recs := []*store.StockEvent{
		sev(1, "panstar", "restock", "p1", "整家"),
		sev(2, "panstar", "restock", "p2", "整家"),
		sev(3, "dmit", "restock", "d1", "整家"),
		sev(4, "panstar", "restock", "p3", "整家"),
		sev(5, "panstar", "restock", "p9", "我的套餐"), // 单独选中的不参与合并
		sev(6, "dmit", "soldout", "d2", "整家"),
	}
	plan := planStockPushes(recs)
	if len(plan) != 4 {
		t.Fatalf("推送条数 = %d，期望 4（关注 1 + panstar 合并 1 + dmit 补货 1 + dmit 售罄 1）", len(plan))
	}
	if len(plan[0].events) != 1 || plan[0].events[0].ProductID != "p9" {
		t.Errorf("关注的套餐应单独推送")
	}
	if len(plan[1].events) != 3 {
		t.Errorf("panstar 3 个套餐应合并，得到 %d", len(plan[1].events))
	}
}

func TestFormatStock(t *testing.T) {
	qty := int64(3)
	r := sev(1, "dmit", "restock", "253", "我的套餐")
	r.StockQty = &qty
	m := FormatStock(r, false)
	if m.Title != "🟢 DMIT 补货｜套餐253" || m.Category != notify.CatStock || m.ImgURL != notify.IconRestock {
		t.Errorf("标题/分类/图标错误: %+v", m)
	}
	if m.Body != "1C1G\n剩余 3 · ★ 我的套餐" || m.URL != "https://buy/253" {
		t.Errorf("正文错误: %q", m.Body)
	}
	r.Price = "¥120/月"
	if m := FormatStock(r, false); !strings.HasPrefix(m.Body, "1C1G · ¥120/月\n") {
		t.Errorf("应在配置后附价格: %q", m.Body)
	}
	if strings.Contains(m.Body, "🕒") {
		t.Error("不应包含时间")
	}

	sec := int64(99)
	s := sev(2, "datawave", "soldout", "32", "整家")
	s.InStockSec = &sec
	m = FormatStock(s, false)
	if m.Title != "🔴 DATAWAVE 售罄｜套餐32" || m.ImgURL != notify.IconSoldout || !strings.Contains(m.Body, "本次有货 1 分 39 秒") {
		t.Errorf("售罄格式错误: %+v", m)
	}

	var many []*store.StockEvent
	for i := range 7 {
		many = append(many, sev(int64(i), "panstar", "restock", string(rune('a'+i)), "整家"))
	}
	g := FormatStockGroup(many, false)
	if g.Title != "🟢 PANSTAR 补货 7 个套餐" || !strings.HasSuffix(g.Body, "……另有 2 个") || strings.Count(g.Body, "\n") != 5 {
		t.Errorf("合并格式错误: %q\n%s", g.Title, g.Body)
	}
}

func TestFormatItem(t *testing.T) {
	f := source.NodeSeekFeed
	rec := &store.Item{Title: "出LowEnd", Link: "https://ns/1", Category: "trade", Author: "Junho", Summary: "续费21.5元一年",
		RuleReason: "关键词:出", Published: time.Now()}
	m := FormatItem(f, rec, false)
	if m.Title != "出LowEnd" || m.Category != "NodeSeek" || m.URL != "https://ns/1" {
		t.Errorf("基本字段错误: %+v", m)
	}
	if m.Body != "交易 · @Junho\n续费21.5元一年\n🎯 出（关键词）" {
		t.Errorf("正文错误: %q", m.Body)
	}
	rec.Published = time.Now().Add(-time.Hour)
	if m := FormatItem(f, rec, false); !strings.Contains(m.Body, "⏳ 延迟推送") {
		t.Error("补推时应注明延迟")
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

func TestNewerVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{{"0.4.0", "0.3.9", true}, {"0.10.0", "0.9.0", true}, {"0.4.0", "0.4.0", false}, {"0.3.0", "0.4.0", false}, {"x", "0.1.0", false}}
	for _, c := range cases {
		if got := newerVersion(c.a, c.b); got != c.want {
			t.Errorf("newerVersion(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

func TestHealthSummary(t *testing.T) {
	a, _ := newTestApp(t)
	a.recordResult(t.Context(), "nodeseek", nil)
	a.updateStatus("gwvps", func(s *SourceStatus) { s.LastError = "HTTP 500" })
	got := a.healthSummary()
	for _, want := range []string{"NodeSeek ✓", "国外VPS测评 ✗", "国外VPS测评：HTTP 500", "补货：0 条规则启用，监听 0 家商家", "简报：未开启"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q:\n%s", want, got)
		}
	}
}
