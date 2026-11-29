package source

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// gwvpsceping.com 已关闭 Feed，改用 WordPress REST API。
// 中英文文章混排且 lang 参数无效，英文版链接带 /en/，据此排除。
const gwvpsAPI = "https://www.gwvpsceping.com/wp-json/wp/v2/posts?per_page=30&_fields=id,date_gmt,link,title,excerpt"

type wpPost struct {
	ID      int64  `json:"id"`
	DateGMT string `json:"date_gmt"`
	Link    string `json:"link"`
	Title   struct {
		Rendered string `json:"rendered"`
	} `json:"title"`
	Excerpt struct {
		Rendered string `json:"rendered"`
	} `json:"excerpt"`
}

func ParseWP(data []byte) ([]Item, error) {
	var posts []wpPost
	if err := json.Unmarshal(data, &posts); err != nil {
		return nil, fmt.Errorf("WordPress 响应解析失败: %w", err)
	}
	items := make([]Item, 0, len(posts))
	for _, p := range posts {
		if p.ID == 0 || strings.Contains(p.Link, "/en/") {
			continue
		}
		pub, _ := time.Parse("2006-01-02T15:04:05", p.DateGMT)
		items = append(items, Item{
			GUID:      strconv.FormatInt(p.ID, 10),
			Title:     CleanText(p.Title.Rendered),
			Link:      p.Link,
			Summary:   Truncate(CleanText(p.Excerpt.Rendered), summaryLimit),
			Published: pub,
		})
	}
	return items, nil
}

var GWVPSFeed = &Feed{
	ID:       "gwvps",
	Name:     "国外VPS测评",
	Category: "国外VPS测评",
	HomeURL:  "https://www.gwvpsceping.com/",
	// 原站只有 32px favicon，推送用仓库内的高清图标。
	IconURL: "https://cdn.jsdelivr.net/gh/hyrchen/VPSMeoW@main/assets/icons/gwvps.png",
	Fetch: func(ctx context.Context, c *http.Client) ([]Item, error) {
		body, err := get(ctx, c, gwvpsAPI, "application/json")
		if err != nil {
			return nil, err
		}
		return ParseWP(body)
	},
}
