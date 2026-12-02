package app

import (
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

func TestDisplaySpecText(t *testing.T) {
	cases := map[string]string{
		"1C1G10GB 1Gbps@1TB/月":           "1C / 1G / 10GB · 1Gbps / 1TB/月",
		"2C2G25GB SSD 100Mbps@2TB/月":     "2C / 2G / 25GB SSD · 100Mbps / 2TB/月",
		"4C4G40GB NVMe 2Gbps@4TB/月":      "4C / 4G / 40GB NVMe · 2Gbps / 4TB/月",
		"8C8G20GB 1Gbps@不限":              "8C / 8G / 20GB · 1Gbps / 不限",
		"8C8G40GB 1Gbps":                 "8C / 8G / 40GB · 1Gbps",
		"1C1024M20GB 1Gbps@1TB/月":        "1C / 1G / 20GB · 1Gbps / 1TB/月",
		"1C512M10GB 2Gbps@500GB/月":       "1C / 512M / 10GB · 2Gbps / 500GB/月",
		"256G2TB 1Gbps":                  "256G2TB 1Gbps", // 独服写法解析不出，保持原样
		"1C1G":                           "1C1G",
		"":                               "",
		"1C / 1G / 10GB · 1Gbps / 1TB/月": "1C / 1G / 10GB · 1Gbps / 1TB/月", // 已整理过的不重复处理
	}
	for in, want := range cases {
		if got := displaySpecText(in); got != want {
			t.Errorf("displaySpecText(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestExchangeSpecTextAndPush(t *testing.T) {
	l := source.DataWaveListing{
		ID: 1, Price: 468, Status: "0", InstanceName: "US BF-A", ClusterName: "美国 A1",
		CPU: 1, Memory: 1, Disk: 20, Bandwidth: 1000, Flows: 666, UsedFlows: 0.86,
		RenewPrice: "39.00", ExpireTime: "2026-11-29 00:00:00", UserName: "bolian4",
	}
	wantSpec := strings.Join([]string{
		"1C / 1G / 20GB · 1000Mbps / 666GB/月",
		"续费 ¥39.00/月 · 到期 11-29",
		"已用 0.86GB · 卖家 bolian4",
	}, "\n")
	if got := exchangeSpecText(l); got != wantSpec {
		t.Fatalf("挂单配置 = %q，期望 %q", got, wantSpec)
	}
	// 网页表格等单行展示位用 Oneline 压平。
	if got := Oneline(wantSpec); strings.Contains(got, "\n") || strings.Contains(got, "  ") {
		t.Errorf("Oneline = %q", got)
	}

	rec := &store.StockEvent{
		Seq: 1, Type: "new", TS: time.Now(), ProductID: "dw-exchange:1",
		Merchant: exchangeMerchant, MerchantName: exchangeName, Line: l.ClusterName,
		Name: l.InstanceName, SpecText: wantSpec, Price: "¥468", InStock: true,
	}
	msg := FormatNewProducts([]*store.StockEvent{rec}, false)
	if msg.Title != "🆕 US BF-A｜DataWave 交易所 新上架" {
		t.Errorf("新上架标题 = %q", msg.Title)
	}
	// 正文按行展开：配置 / 买断价与续费到期 / 已用与卖家。
	wantBody := strings.Join([]string{
		"1C / 1G / 20GB · 1000Mbps / 666GB/月",
		"买断价 ¥468 · 续费 ¥39.00/月 · 到期 11-29",
		"已用 0.86GB · 卖家 bolian4 · 有货",
	}, "\n")
	if msg.Body != wantBody {
		t.Errorf("新上架正文 = %q，期望 %q", msg.Body, wantBody)
	}
}
