package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
	"github.com/hyrchen/VPSMeoW/internal/source"
	"github.com/hyrchen/VPSMeoW/internal/store"
)

// AI Key 与交易所令牌落盘时加密：数据库里看不到明文，重启后能解密回来；
// 旧版明文配置启动时自动加密回写。
func TestSecretsEncryptedAtRest(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "t.db")

	// 模拟旧版：配置里直接存明文。
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old := config.Defaults()
	old.AI.APIKey = "sk-plain-old"
	old.Stock.Exchange = config.Exchange{Enabled: true, Token: "dw-plain-old", IntervalSec: 180}
	data, _ := jsonMarshal(old)
	if err := st.Set(ctx, configKey, data); err != nil {
		t.Fatal(err)
	}
	st.Close()

	a, _ := newTestAppAt(t, path)
	if c := a.Config(); c.AI.APIKey != "sk-plain-old" || c.Stock.Exchange.Token != "dw-plain-old" {
		t.Fatalf("内存里应是明文: %+v %+v", c.AI, c.Stock.Exchange)
	}
	raw, _, _ := a.Store.Get(ctx, configKey)
	if strings.Contains(raw, "sk-plain-old") || strings.Contains(raw, "dw-plain-old") {
		t.Fatalf("旧版明文启动后应已加密回写: %s", raw)
	}
	if !strings.Contains(raw, `"api_key":"enc:v1:`) || !strings.Contains(raw, `"token":"enc:v1:`) {
		t.Fatalf("应以密文保存: %s", raw)
	}

	// 改一次再保存：仍是密文；重启能解密。
	cfg := a.Config().Clone()
	cfg.AI.APIKey = "sk-new"
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	raw, _, _ = a.Store.Get(ctx, configKey)
	if strings.Contains(raw, "sk-new") {
		t.Fatalf("保存后不应出现明文: %s", raw)
	}
	a2, _ := newTestAppAt(t, path)
	if c := a2.Config(); c.AI.APIKey != "sk-new" || c.Stock.Exchange.Token != "dw-plain-old" {
		t.Fatalf("重启后应解密回明文: %+v %+v", c.AI, c.Stock.Exchange)
	}
}

// 密钥文件丢失：服务照常启动，只清空敏感字段并关闭交易所，让用户重新填写。
func TestSecretKeyLostClearsSecrets(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "t.db")
	a, _ := newTestAppAt(t, path)
	cfg := a.Config().Clone()
	cfg.AI.APIKey = "sk-x"
	cfg.Stock.Exchange = config.Exchange{Enabled: true, Token: "tok", IntervalSec: 180}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, secretKeyFile)); err != nil {
		t.Fatal(err)
	}
	a2, _ := newTestAppAt(t, path)
	if c := a2.Config(); c.AI.APIKey != "" || c.Stock.Exchange.Token != "" || c.Stock.Exchange.Enabled {
		t.Fatalf("密钥丢失后应清空敏感字段: %+v %+v", c.AI, c.Stock.Exchange)
	}
}

// 记事件与发推送拆开：MeoW 卡住时，补货监控照常写入事件、不被拖住；MeoW 恢复后推送协程补发。
func TestMonitoringNotBlockedBySlowPush(t *testing.T) {
	a, _ := newTestApp(t)
	a.inlinePush = false // 走生产路径：只唤醒推送协程
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	release := make(chan struct{})
	var sent atomic.Int32
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		sent.Add(1)
		w.Write([]byte(`{"status":200}`))
	}))
	t.Cleanup(func() { close(release); slow.Close() })
	a.Meow.Base = slow.URL

	cfg := a.Config().Clone()
	cfg.StockRules = []config.StockRule{{ID: "r1", Name: "DMIT 整家", Enabled: true, Merchants: []string{"dmit"}}}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	go a.runStockPush(ctx)

	start := time.Now()
	now := time.Now()
	if err := a.processStockEvents(ctx, []source.StockEvent{ev(1, "restock", "dmit:1", now)}); err != nil {
		t.Fatal(err)
	}
	if err := a.processStockEvents(ctx, []source.StockEvent{ev(2, "restock", "dmit:2", now)}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("MeoW 卡住时记录事件不应被拖慢，耗时 %v", d)
	}
	pending, _ := a.Store.PendingStockEvents(ctx)
	if len(pending) != 2 {
		t.Fatalf("事件应先以待推送写入，得到 %d 条", len(pending))
	}

	// MeoW 恢复：推送协程把两条都发出去并标记已推送。
	release <- struct{}{}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p, _ := a.Store.PendingStockEvents(ctx); len(p) == 0 {
			break
		}
		select {
		case release <- struct{}{}:
		case <-time.After(50 * time.Millisecond):
		}
	}
	if p, _ := a.Store.PendingStockEvents(ctx); len(p) != 0 {
		t.Fatalf("MeoW 恢复后待推送应清空，剩 %d 条", len(p))
	}
	if sent.Load() == 0 {
		t.Fatal("推送协程应已发送")
	}
}

// 推送异步后，上一条补货可能还在待推送：冷却也要算上它，否则冷却期内会连发两条。
func TestCooldownCountsPendingPush(t *testing.T) {
	a, _ := newTestApp(t)
	a.inlinePush = false // 不发送，让第一条停在待推送
	ctx := context.Background()
	cfg := a.Config().Clone()
	cfg.Stock.CooldownMin = 10
	cfg.StockRules = []config.StockRule{{ID: "r1", Name: "DMIT 整家", Enabled: true, Merchants: []string{"dmit"}}}
	if err := a.SaveConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a.processStockEvents(ctx, []source.StockEvent{ev(1, "restock", "dmit:1", now)})
	a.processStockEvents(ctx, []source.StockEvent{ev(2, "restock", "dmit:1", now.Add(time.Minute))})
	pending, _ := a.Store.PendingStockEvents(ctx)
	if len(pending) != 1 || pending[0].Seq != 1 {
		t.Fatalf("冷却期内第二次补货不应再排队: %+v", pending)
	}
}
