package source

import (
	"strings"
	"testing"
)

const nodeseekRSS = `<?xml version="1.0" encoding="UTF-8"?>
<rss xmlns:dc="http://purl.org/dc/elements/1.1/" version="2.0">
  <channel>
    <item>
      <title><![CDATA[香港 VPS 补货]]></title>
      <description><![CDATA[<p>年付&nbsp;100 元 &amp; 可退款</p>` + "\x1b[1m" + `终端</p>]]></description>
      <link>https://www.nodeseek.com/post-2-1</link>
      <guid isPermaLink="false">2</guid>
      <category><![CDATA[trade]]></category>
      <dc:creator><![CDATA[alice]]></dc:creator>
      <pubDate>Thu, 06 Aug 2026 13:09:07 GMT</pubDate>
    </item>
    <item>
      <title>无 guid 帖子</title>
      <description>价格 &lt; VPS 且内存 &gt; 2G</description>
      <link>https://www.nodeseek.com/post-1-1</link>
      <category>daily</category>
    </item>
    <item><title>无 ID</title></item>
  </channel>
</rss>`

func TestParseRSS(t *testing.T) {
	items, err := ParseRSS([]byte(nodeseekRSS))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("条目数 = %d，期望 2（缺少 guid 和 link 的应忽略）", len(items))
	}
	it := items[0]
	if it.GUID != "2" || it.Title != "香港 VPS 补货" || it.Author != "alice" || it.Category != "trade" {
		t.Errorf("字段解析错误: %+v", it)
	}
	if it.Summary != "年付 100 元 & 可退款 终端" {
		t.Errorf("摘要清理错误: %q", it.Summary)
	}
	if it.Published.IsZero() {
		t.Error("发布时间未解析")
	}
	if items[1].GUID != "https://www.nodeseek.com/post-1-1" {
		t.Errorf("无 guid 时应回退到 link: %q", items[1].GUID)
	}
	if items[1].Summary != "价格 < VPS 且内存 > 2G" {
		t.Errorf("实体表示的比较符号不应被当成标签删除: %q", items[1].Summary)
	}
}

func TestParseRSSInvalid(t *testing.T) {
	if _, err := ParseRSS([]byte("<rss><channel>")); err == nil || !strings.Contains(err.Error(), "RSS") {
		t.Fatalf("无效 XML 应明确失败，得到 %v", err)
	}
}

func TestCleanText(t *testing.T) {
	cases := map[string]string{
		"&copy; &mdash; &hellip;":      "© — …",
		"\x1b[1m测试\x1b[0m":             "测试",
		"终端输出 [H[J[1;32m正常文本":          "终端输出 正常文本",
		"<p>a</p>\n\n<p>b</p>":         "a b",
		"1 &lt; 2 &amp;&amp; 3 &gt; 2": "1 < 2 && 3 > 2",
	}
	for in, want := range cases {
		if got := CleanText(in); got != want {
			t.Errorf("CleanText(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestParseWPSkipsEnglish(t *testing.T) {
	data := `[{"id":2,"date_gmt":"2026-11-28T06:31:24","link":"https://www.gwvpsceping.com/en/2.html","title":{"rendered":"EN"},"excerpt":{"rendered":"<p>x</p>"}},
	{"id":1,"date_gmt":"2026-11-28T06:21:41","link":"https://www.gwvpsceping.com/1.html","title":{"rendered":"DediRock&#8211;黑五"},"excerpt":{"rendered":"<p>年付 10.18 美元</p>\n"}}]`
	items, err := ParseWP([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].GUID != "1" {
		t.Fatalf("应只保留中文文章: %+v", items)
	}
	if items[0].Title != "DediRock–黑五" || items[0].Summary != "年付 10.18 美元" {
		t.Errorf("清理错误: %+v", items[0])
	}
	if items[0].Published.Hour() != 6 {
		t.Errorf("应按 GMT 解析时间: %v", items[0].Published)
	}
}
