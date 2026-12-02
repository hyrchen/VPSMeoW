package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// 目录刷新：开启“新上架也推送”的启用规则涉及的商家（整家或其中几款）有新套餐时推送“新上架”；
// 未开启、规则停用或规则不涉及的商家不推送；新商家按推送设置的总开关推送；首次获取目录不算新增。
func TestRefreshCatalogNotifiesNewProducts(t *testing.T) {
	a, m := newTestApp(t)
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.StockRules = []config.StockRule{
		{ID: "r1", Name: "DMIT 整家", Enabled: true, Merchants: []string{"dmit"}, PushNew: true},
		{ID: "r2", Name: "BWH 1 款", Enabled: true, Products: []string{"bwh:1"}, PushNew: true},
		{ID: "r3", Name: "停用", Enabled: false, Merchants: []string{"vmiss"}, PushNew: true},
		{ID: "r4", Name: "RN 整家", Enabled: true, Merchants: []string{"rn"}}, // 未开启新上架推送
	}
	a.SaveConfig(ctx, cfg)

	merchants := []source.Merchant{{ID: "dmit", Name: "DMIT"}, {ID: "bwh", Name: "BWH"}, {ID: "vmiss", Name: "VMISS"}, {ID: "rn", Name: "RackNerd"}, {ID: "other", Name: "Other"}}
	products := []source.Product{{ID: "dmit:1", Merchant: "dmit", Name: "LAX"}, {ID: "bwh:1", Merchant: "bwh", Name: "THE PLAN"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/merchants") {
			json.NewEncoder(w).Encode(map[string]any{"merchants": merchants})
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"products": products})
	}))
	t.Cleanup(srv.Close)
	a.StockPing.Base = srv.URL

	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 0 {
		t.Fatalf("首次获取目录不应推送: %v", got)
	}
	products = append(products,
		source.Product{ID: "dmit:2", Merchant: "dmit", Name: "HKG", InStock: true, SpecText: "1C1G"},
		source.Product{ID: "dmit:3", Merchant: "dmit", Name: "TYO"},
		source.Product{ID: "bwh:2", Merchant: "bwh", Name: "NEW"},   // 只选了几款的商家，开启了开关：推送
		source.Product{ID: "vmiss:9", Merchant: "vmiss", Name: "X"}, // 规则停用：不推送
		source.Product{ID: "rn:5", Merchant: "rn", Name: "R"},       // 规则未开启开关：不推送
		source.Product{ID: "other:1", Merchant: "other", Name: "O"}, // 规则不涉及：不推送
	)
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 2 || !slices.Contains(got, "🆕 TYO 等 2 款｜DMIT 新上架") || !slices.Contains(got, "🆕 NEW｜BWH 新上架") {
		t.Fatalf("新上架推送 = %v", got)
	}
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if len(m.sent()) != 2 {
		t.Error("没有新套餐时不应再推送")
	}
	// 新上架记入补货历史：负数序号，已推送，带规则名与上架时的库存状态。
	news, _, err := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "new"})
	if err != nil {
		t.Fatal(err)
	}
	if len(news) != 3 || news[0].Seq >= 0 || news[0].PushStatus != store.PushSent {
		t.Fatalf("新上架历史 = %+v", news)
	}
	var hkg *store.StockEvent
	for _, e := range news {
		if e.ProductID == "dmit:2" {
			hkg = e
		}
	}
	if hkg == nil || !hkg.InStock || hkg.SpecText != "1C1G" || hkg.MatchReason != "DMIT 整家" {
		t.Errorf("新上架字段 = %+v", hkg)
	}
	msg := FormatNewProducts([]*store.StockEvent{hkg}, false)
	if msg.Title != "🆕 HKG｜DMIT 新上架" || !strings.Contains(msg.Body, "有货") {
		t.Errorf("单个新上架格式 = %+v", msg)
	}

	// 推送失败时进入待推送，恢复后按补货的重试逻辑补推。
	m.setFail(true)
	products = append(products, source.Product{ID: "dmit:4", Merchant: "dmit", Name: "SJC"})
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	pending, _ := a.Store.PendingStockEvents(ctx)
	if len(pending) != 1 || pending[0].ProductID != "dmit:4" {
		t.Fatalf("推送失败的新上架应待重试: %+v", pending)
	}
	m.setFail(false)
	a.deliverPending(ctx)
	if got := m.sent(); len(got) != 3 || got[2] != "🆕 SJC｜DMIT 新上架" {
		t.Errorf("重试后推送 = %v", got)
	}

	// 新商家：总开关开启时推送，关闭时只记录。
	merchants = append(merchants, source.Merchant{ID: "neo", Name: "NeoCloud"})
	products = append(products, source.Product{ID: "neo:1", Merchant: "neo", Name: "N1", InStock: true}, source.Product{ID: "neo:2", Merchant: "neo", Name: "N2"})
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := m.sent(); len(got) != 4 || got[3] != "🏪 新商家｜NeoCloud" {
		t.Fatalf("新商家推送 = %v", got)
	}
	nm, _, _ := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "merchant"})
	if len(nm) != 1 || nm[0].SpecText != "2 款套餐，1 款有货" {
		t.Fatalf("新商家历史 = %+v", nm)
	}
	cfg = a.Config().Clone()
	cfg.Stock.NotifyNewMerchants = false
	a.SaveConfig(ctx, cfg)
	merchants = append(merchants, source.Merchant{ID: "quiet", Name: "Quiet"})
	if err := a.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	nm, _, _ = a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Type: "merchant"})
	var quiet *store.StockEvent
	for _, e := range nm {
		if e.Merchant == "quiet" {
			quiet = e
		}
	}
	if len(m.sent()) != 4 || quiet == nil || quiet.PushStatus != store.PushNone {
		t.Errorf("关闭总开关后新商家只记录不推送: sent=%v quiet=%+v", m.sent(), quiet)
	}
}

// 补货历史按事件时间排序翻页：本地新上架（负序号）与 StockPing 事件按时间交错，翻页不重复不遗漏。
func TestStockHistoryOrderAndPaging(t *testing.T) {
	a, _ := newTestApp(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	for i, typ := range []string{"restock", "new", "soldout", "new", "restock"} {
		e := &store.StockEvent{Type: typ, TS: base.Add(time.Duration(i) * time.Minute), ProductID: fmt.Sprint("p", i), Merchant: "m", MerchantName: "M", Name: fmt.Sprint("套餐", i)}
		if typ == "new" {
			if err := a.Store.InsertLocalStockEvent(ctx, e); err != nil {
				t.Fatal(err)
			}
		} else {
			e.Seq = int64(100 + i)
			a.Store.InsertStockEvent(ctx, e)
		}
	}
	var got []string
	for pg := 1; pg <= 3; pg++ {
		page, total, err := a.Store.ListStockEvents(ctx, store.StockQuery{View: "all", Page: pg, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if total != 5 {
			t.Fatalf("总数 = %d", total)
		}
		for _, e := range page {
			got = append(got, e.Name)
		}
	}
	if strings.Join(got, ",") != "套餐4,套餐3,套餐2,套餐1,套餐0" {
		t.Errorf("翻页顺序 = %v", got)
	}
}
