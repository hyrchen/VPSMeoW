// Package notify 实现 MeoW 推送，接口与 SeedMeow 保持一致。
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const meowBase = "https://api.chuckfang.com"

// ErrRejected 表示 MeoW 明确拒绝该消息（如敏感词 403），重试无意义。
var ErrRejected = errors.New("MeoW 拒绝消息")

type Message struct {
	Group  string // MeoW 分组（URL 第二段），按来源区分
	Title  string
	Body   string
	URL    string
	ImgURL string
}

type Meow struct {
	HTTP *http.Client
	Base string // 测试时可替换
}

func (m *Meow) Send(ctx context.Context, nickname string, msg Message) error {
	if strings.TrimSpace(nickname) == "" {
		return fmt.Errorf("未配置 MeoW 昵称")
	}
	base := m.Base
	if base == "" {
		base = meowBase
	}
	endpoint := fmt.Sprintf("%s/%s/%s?msgType=text", base, url.PathEscape(nickname), url.PathEscape(msg.Group))
	payload, _ := json.Marshal(map[string]string{"title": msg.Title, "msg": msg.Body, "url": msg.URL, "imgUrl": msg.ImgURL})
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("MeoW 请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var r struct {
		Status  int    `json:"status"`
		Msg     string `json:"msg"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &r) // 非 JSON 时按 HTTP 状态判断
	detail := strings.TrimSpace(r.Msg + " " + r.Message)
	if resp.StatusCode == http.StatusForbidden || r.Status == http.StatusForbidden {
		if strings.Contains(detail, "敏感词") || strings.Contains(string(raw), "敏感词") {
			return fmt.Errorf("%w: %s", ErrRejected, detail)
		}
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("MeoW 请求失败: HTTP %d %s", resp.StatusCode, detail)
	}
	if r.Status != http.StatusOK {
		return fmt.Errorf("MeoW 推送失败: %d %s", r.Status, detail)
	}
	return nil
}
