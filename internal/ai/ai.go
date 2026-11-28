// Package ai 通过 OpenAI 兼容的 Chat Completions 接口对文章做甄别打分。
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

// Kinds 为 AI 允许输出的分类，前端筛选也使用这组值。
var Kinds = []string{"restock", "deal", "review", "announcement", "news", "ad", "chat", "other"}

var KindNames = map[string]string{
	"restock": "补货", "deal": "优惠", "review": "测评", "announcement": "公告",
	"news": "资讯", "ad": "广告", "chat": "水帖", "other": "其他",
}

type Input struct {
	SourceName string
	Title      string
	Summary    string
	Author     string
	Category   string
	Published  time.Time
}

type Verdict struct {
	Relevant bool    `json:"relevant"`
	Kind     string  `json:"kind"`
	Merchant string  `json:"merchant"`
	Summary  string  `json:"summary"`
	Score    float64 `json:"score"`
	Reason   string  `json:"reason"`
}

const systemPrompt = `你是 VPS 资讯甄别助手，帮助用户从论坛帖子和博客文章中筛出值得立即关注的 VPS 信息。
判断标准（score 0–1）：
- 0.8–1：重要商家补货、限时/大幅优惠、新品上架、商家重要公告（涨价、跑路、政策变化），时效性强、信息具体（价格/配置/链接）。
- 0.5–0.8：有价值的测评、普通优惠、可参考的经验信息。
- 0.2–0.5：泛泛而谈、旧闻、信息不完整。
- 0–0.2：与 VPS 无关、软文广告、水帖、求购、闲聊。
广告软文、只为引流 aff 的内容要压低分数。
kind 只能是：restock(补货) deal(优惠) review(测评) announcement(商家公告) news(资讯) ad(广告) chat(水帖/闲聊) other。
只输出 JSON 对象：{"relevant":bool,"kind":string,"merchant":"商家名，无则空","summary":"不超过60字中文摘要，包含价格配置等关键信息","score":number,"reason":"不超过30字的打分理由"}`

type Client struct {
	HTTP *http.Client
}

func (c *Client) Judge(ctx context.Context, cfg config.AI, in Input) (*Verdict, error) {
	var user strings.Builder
	fmt.Fprintf(&user, "来源：%s\n标题：%s\n", in.SourceName, in.Title)
	if in.Author != "" {
		fmt.Fprintf(&user, "作者：%s\n", in.Author)
	}
	if in.Category != "" {
		fmt.Fprintf(&user, "版块：%s\n", in.Category)
	}
	if !in.Published.IsZero() {
		fmt.Fprintf(&user, "发布时间：%s\n", in.Published.In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04"))
	}
	fmt.Fprintf(&user, "正文摘要：%s", in.Summary)
	system := systemPrompt
	if f := strings.TrimSpace(cfg.Focus); f != "" {
		system += "\n用户特别关注：" + f + "（相关内容适当加分）"
	}

	payload := map[string]any{
		"model": cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user.String()},
		},
		"temperature":     0.2,
		"response_format": map[string]string{"type": "json_object"},
	}
	content, err := c.chat(ctx, cfg, payload)
	if err != nil {
		return nil, err
	}
	return ParseVerdict(content)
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

// ParseVerdict 解析模型输出，兼容 ```json 代码块包裹，并规范化取值范围。
func ParseVerdict(content string) (*Verdict, error) {
	s := strings.TrimSpace(content)
	if i := strings.Index(s, "{"); i >= 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			s = s[i : j+1]
		}
	}
	var v Verdict
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return nil, fmt.Errorf("AI 输出无法解析: %s", truncate(content, 120))
	}
	v.Score = min(max(v.Score, 0), 1)
	if _, ok := KindNames[v.Kind]; !ok {
		v.Kind = "other"
	}
	v.Summary = truncate(strings.TrimSpace(v.Summary), 120)
	v.Reason = truncate(strings.TrimSpace(v.Reason), 60)
	v.Merchant = truncate(strings.TrimSpace(v.Merchant), 40)
	return &v, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
