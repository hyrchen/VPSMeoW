package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/hyrchen/VPSMeoW/internal/store"
)

type meowStub struct {
	mu     sync.Mutex
	titles []string
	fail   bool
}

func (m *meowStub) handler(w http.ResponseWriter, r *http.Request) {
	var p map[string]string
	json.NewDecoder(r.Body).Decode(&p)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	m.titles = append(m.titles, p["title"])
	w.Write([]byte(`{"status":200}`))
}

func (m *meowStub) sent() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.titles...)
}

func (m *meowStub) setFail(v bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = v
}

func (m *meowStub) reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.titles = nil
}

func newTestApp(t *testing.T) (*App, *meowStub) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a, err := New(context.Background(), st)
	if err != nil {
		t.Fatal(err)
	}
	a.inlinePush = true // 测试里同步推送，写完事件即可断言推送结果
	m := &meowStub{}
	srv := httptest.NewServer(http.HandlerFunc(m.handler))
	t.Cleanup(srv.Close)
	a.Meow.Base = srv.URL
	cfg := a.Config().Clone()
	cfg.Meow.Nickname = "tester"
	if err := a.SaveConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	return a, m
}
