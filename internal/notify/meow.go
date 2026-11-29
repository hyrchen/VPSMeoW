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

// MeoW 分类（category，最多 10 个字），App 内可按分类筛选。
const (
	CatStock    = "补货"
	CatNodeSeek = "NodeSeek"
	CatMeowBlog = "MeowVPS"
	CatGWVPS    = "国外VPS测评"
	CatDigest   = "简报"
	CatSystem   = "系统"
)

// iconBase 为推送图标的公网地址。MeoW 从公网拉取图标，部署的服务器不一定可被访问，
// 因此图标放在仓库 assets/icons 下，经 jsDelivr 提供。
const iconBase = "https://cdn.jsdelivr.net/gh/hyrchen/VPSMeoW@main/assets/icons/"

// 各类消息的图标（216×216 PNG）。MeoW 客户端按 URL 缓存图标，
// 重绘图标后需递增 ?v= 版本号，否则客户端仍显示旧图。
var (
	IconRestock = iconBase + "restock.png"
	IconSoldout = iconBase + "soldout.png"
	IconDigest  = iconBase + "digest.png"
	IconSystem  = iconBase + "system.png?v=2"
)

type Message struct {
	Category string
	Title    string
	Body     string
	URL      string
	ImgURL   string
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
	// 路径只放昵称；标题、分类等都放在 JSON 正文（正文字段优先于路径参数）。
	endpoint := fmt.Sprintf("%s/%s?msgType=text", base, url.PathEscape(nickname))
	body := map[string]string{"title": msg.Title, "msg": msg.Body, "category": msg.Category}
	if msg.URL != "" {
		body["url"] = msg.URL
	}
	if msg.ImgURL != "" {
		body["imgUrl"] = msg.ImgURL
	}
	payload, _ := json.Marshal(body)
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
