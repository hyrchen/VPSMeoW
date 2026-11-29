package source

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"strings"
)

type rssDoc struct {
	Items []struct {
		Title       string `xml:"title"`
		Link        string `xml:"link"`
		GUID        string `xml:"guid"`
		Description string `xml:"description"`
		Category    string `xml:"category"`
		Creator     string `xml:"creator"` // dc:creator，按本地名匹配
		PubDate     string `xml:"pubDate"`
	} `xml:"channel>item"`
}

// sanitizeXML 去掉 XML 1.0 不允许的控制字符（NodeSeek 摘要中常见 ANSI 转义 \x1b）
// 和无效 UTF-8，否则标准库解析器会整体失败。
func sanitizeXML(data []byte) []byte {
	data = bytes.ToValidUTF8(data, nil)
	return bytes.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' || r >= 0x20 && r != 0xFFFD && r != 0xFFFE && r != 0xFFFF {
			return r
		}
		return -1
	}, data)
}

// ParseRSS 解析 RSS 2.0。content:encoded 不读取，只取 description 作为摘要。
func ParseRSS(data []byte) ([]Item, error) {
	var doc rssDoc
	dec := xml.NewDecoder(bytes.NewReader(sanitizeXML(data)))
	dec.Strict = false
	dec.Entity = xml.HTMLEntity
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("RSS XML 解析失败: %w", err)
	}
	items := make([]Item, 0, len(doc.Items))
	for _, it := range doc.Items {
		link := strings.TrimSpace(it.Link)
		guid := strings.TrimSpace(it.GUID)
		if guid == "" {
			guid = link
		}
		if guid == "" {
			continue
		}
		items = append(items, Item{
			GUID:      guid,
			Title:     CleanText(it.Title),
			Link:      link,
			Summary:   Truncate(CleanText(it.Description), summaryLimit),
			Author:    strings.TrimSpace(it.Creator),
			Category:  strings.TrimSpace(it.Category),
			Published: parseTime(it.PubDate),
		})
	}
	return items, nil
}

func fetchRSS(url string) func(ctx context.Context, c *http.Client) ([]Item, error) {
	return func(ctx context.Context, c *http.Client) ([]Item, error) {
		body, err := get(ctx, c, url, "application/rss+xml, application/xml, text/xml")
		if err != nil {
			return nil, err
		}
		return ParseRSS(body)
	}
}

var NodeSeekFeed = &Feed{
	ID:       "nodeseek",
	Name:     "NodeSeek",
	Category: "NodeSeek",
	HomeURL:  "https://www.nodeseek.com/",
	IconURL:  "https://nodeseek.cc/uploads/default/optimized/1X/47c7a8a16553966c7b7b52b85dda45bbceb42d1b_2_512x512.png",
	Categories: map[string]string{
		"daily": "日常", "tech": "技术", "info": "情报", "review": "测评", "trade": "交易", "carpool": "拼车",
		"promo": "推广", "life": "生活", "dev": "Dev", "photo-share": "贴图", "expose": "曝光", "inner": "内版", "sandbox": "沙盒",
	},
	Fetch: fetchRSS("https://rss.nodeseek.com/"),
}

var MeowBlogFeed = &Feed{
	ID:       "meowblog",
	Name:     "MeowVPS",
	Category: "MeowVPS",
	HomeURL:  "https://meowvps.com/",
	// MeoW 需要 PNG 图标，favicon.ico 无法显示。
	IconURL: "https://meowvps.com/apple-touch-icon.png",
	Fetch:   fetchRSS("https://meowvps.com/rss.xml"),
}
