package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hyrchen/VPSMeoW/internal/config"
)

func TestSummarize(t *testing.T) {
	var got struct {
		Messages []struct{ Role, Content string } `json:"messages"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"choices":[{"message":{"content":"  简报内容 \n"}}]}`))
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client()}
	cfg := config.AI{BaseURL: srv.URL + "/", APIKey: "k", Model: "m", TimeoutSec: 5}
	out, err := c.Summarize(context.Background(), cfg, "提示词", "素材")
	if err != nil {
		t.Fatal(err)
	}
	if out != "简报内容" {
		t.Errorf("输出 = %q", out)
	}
	if len(got.Messages) != 2 || got.Messages[0].Content != "提示词" || got.Messages[1].Content != "素材" {
		t.Errorf("请求消息 = %+v", got.Messages)
	}
	cfg.APIKey = "bad"
	if _, err := c.Summarize(context.Background(), cfg, "p", "m"); err == nil {
		t.Error("401 应报错")
	}
}
