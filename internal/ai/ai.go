// Package ai 通过 OpenAI 兼容的 Chat Completions 接口生成定时汇总。
package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/hyrchen/VPSMeoW/internal/config"
)

type Client struct {
	HTTP *http.Client
}

// Summarize 以 system 提示词 + 素材文本调用模型，返回生成的文字。
func (c *Client) Summarize(ctx context.Context, cfg config.AI, prompt, material string) (string, error) {
	content, err := c.chat(ctx, cfg, map[string]any{
		"model": cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": prompt},
			{"role": "user", "content": material},
		},
		"temperature": 0.3,
	})
	if err != nil {
		return "", err
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return "", fmt.Errorf("AI 返回了空内容")
	}
	return content, nil
}

// Ping 用最小请求验证配置是否可用。
func (c *Client) Ping(ctx context.Context, cfg config.AI) error {
	_, err := c.chat(ctx, cfg, map[string]any{
		"model":      cfg.Model,
		"messages":   []map[string]string{{"role": "user", "content": "ping"}},
		"max_tokens": 5,
	})
	return err
}

func (c *Client) chat(ctx context.Context, cfg config.AI, payload map[string]any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSec)*time.Second)
	defer cancel()
	body, _ := json.Marshal(payload)
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("AI 请求构造失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("AI 请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("AI 响应读取失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("AI 接口返回 HTTP %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	var r struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", fmt.Errorf("AI 响应不是有效 JSON: %w", err)
	}
	if len(r.Choices) == 0 {
		return "", fmt.Errorf("AI 响应缺少 choices")
	}
	return r.Choices[0].Message.Content, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
