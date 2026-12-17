package app

import (
	"strings"
	"testing"
)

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
	for _, want := range []string{"NodeSeek ✓", "国外VPS测评 ✗", "国外VPS测评：HTTP 500", "补货：整家 0、系列 0、单款 0、关键词 0，监听 0 家商家", "简报：未开启"} {
		if !strings.Contains(got, want) {
			t.Errorf("缺少 %q:\n%s", want, got)
		}
	}
}
