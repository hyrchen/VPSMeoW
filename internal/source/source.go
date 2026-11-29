// Package source 实现各信息来源的抓取与解析。
package source

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const UserAgent = "VPSMeoW/1.0 (+https://github.com/hyrchen/VPSMeoW)"

// Item 为文章类来源的统一结构。
type Item struct {
	GUID      string
	Title     string
	Link      string
	Summary   string
	Author    string
	Category  string
	Published time.Time
}

// Feed 描述一个文章类来源。
type Feed struct {
	ID      string
	Name    string
	HomeURL string
	IconURL string
	// Category 为 MeoW 推送分类（最多 10 个字）。
	Category string
	// Categories：版块 slug → 中文名，仅 NodeSeek 使用。
	Categories map[string]string
	Fetch      func(ctx context.Context, c *http.Client) ([]Item, error)
}

// Feeds 按固定顺序列出全部文章来源。
var Feeds = []*Feed{NodeSeekFeed, MeowBlogFeed, GWVPSFeed}

func FeedByID(id string) *Feed {
	for _, f := range Feeds {
		if f.ID == id {
			return f
		}
	}
	return nil
}

// summaryLimit 限制存储与送入 AI 的摘要长度。
const summaryLimit = 800

var (
	// 只把 "<字母"、"</"、"<!" 开头的片段当作标签，避免误删 "价格 < VPS" 这类已反转义的正文。
	tagRe      = regexp.MustCompile(`(?s)<[a-zA-Z/!][^>]*>`)
	ansiRe     = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	ansiLeftRe = regexp.MustCompile(`\[[0-9;]+[a-zA-Z]\b|\[[HJKR]\b`)
	spaceRe    = regexp.MustCompile(`\s+`)
)

// CleanText 去除 HTML 标签、实体和终端控制码，并压缩空白。
// 先去标签再反转义，避免把实体表示的 "<" 当成标签删掉。
func CleanText(s string) string {
	s = tagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = ansiRe.ReplaceAllString(s, "")
	s = ansiLeftRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\uFFFD", "")
	return strings.TrimSpace(spaceRe.ReplaceAllString(s, " "))
}

// Truncate 按字符截断。
func Truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func get(ctx context.Context, c *http.Client, url, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 20<<20))
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}

var timeLayouts = []string{time.RFC1123Z, time.RFC1123, time.RFC3339, "Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST"}

func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
