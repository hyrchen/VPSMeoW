package app

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/hyrchen/VPSMeoW/internal/source"
)

// specTextPattern 匹配 StockPing 常见的配置写法：“1C1G10GB 1Gbps@1TB/月”、
// “2C2G25GB SSD 100Mbps@2TB/月”、“8C8G40GB 1Gbps”。只有整串完全匹配才拆成便于阅读的
// 分段格式；独服、缺字段或带其它说明的文本无法确定含义，原样保留。
var specTextPattern = regexp.MustCompile(`^(\d+(?:\.\d+)?)C(\d+(?:\.\d+)?)(M|G)(\d+(?:\.\d+)?)(GB|TB)(?: ?(SSD|NVMe|HDD))?(?: (\d+(?:\.\d+)?)(Mbps|Gbps))?(?:@(.+))?$`)

// displaySpecText 把上游的配置文本整理成“1C / 1G / 10GB · 1Gbps / 1TB/月”。
// 识别不了的写法原样返回；整理过的文本不会再次匹配，因此可以重复调用。
func displaySpecText(s string) string {
	s = strings.TrimSpace(s)
	m := specTextPattern.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	ram, err := strconv.ParseFloat(m[2], 64)
	if err != nil {
		return s
	}
	disk := m[4] + m[5]
	if m[6] != "" {
		disk += " " + m[6]
	}
	config := m[1] + "C / " + memoryText(ram, m[3]) + " / " + disk
	if m[7] == "" {
		return config
	}
	network := m[7] + m[8]
	if m[9] != "" {
		network += " / " + m[9]
	}
	return config + " · " + network
}

// memoryText 把内存统一成 M 或 G：不足 1G 用 M，其余用 G（1024M → 1G）。
func memoryText(v float64, unit string) string {
	mb := v
	if unit == "G" {
		mb = v * 1024
	}
	if mb < 1024 {
		return numText(mb) + "M"
	}
	return numText(mb/1024) + "G"
}

// numText 去掉多余的小数位，如 1.50 → 1.5、20 → 20。
func numText(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// normalizeSpecs 就地整理一批 StockPing 套餐的配置文本，目录、选择器与推送共用。
func normalizeSpecs(products []source.Product) {
	for i := range products {
		products[i].SpecText = displaySpecText(products[i].SpecText)
	}
}

// Oneline 把多行配置文本压成一行，供网页表格、套餐选择器与简报这类单行展示位使用。
func Oneline(s string) string {
	return strings.ReplaceAll(s, "\n", " · ")
}

// specGroups 按行拆分配置文本并丢弃空行。
func specGroups(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// stockName 返回推送标题里最先展示的名称：套餐名优先，缺失时退回产品线。
// 产品线太短（如 “31”“c49” 这类内部编号）时不展示，与网页的 lineLabel 口径一致。
func stockName(name, line string) string {
	if n := strings.TrimSpace(name); n != "" {
		return n
	}
	if l := strings.TrimSpace(line); len([]rune(l)) > 4 {
		return l
	}
	return ""
}

// stockTitle 生成补货类推送标题：套餐名在前，其次商家与动作；合并多条时写“等 N 款”。
// 没有可用的套餐名时退回原来的“商家 动作”样式。
func stockTitle(icon, merchant, verb, name string, count int) string {
	if name != "" {
		if count > 1 {
			return fmt.Sprintf("%s %s 等 %d 款｜%s %s", icon, name, count, merchant, verb)
		}
		return fmt.Sprintf("%s %s｜%s %s", icon, name, merchant, verb)
	}
	if count > 1 {
		return fmt.Sprintf("%s %s %s %d 个套餐", icon, merchant, verb, count)
	}
	return fmt.Sprintf("%s %s %s", icon, merchant, verb)
}

// stockSpecLines 生成推送正文里的配置与价格行：单行配置保持“配置 · 价格”；
// 交易所挂单的多行配置把价格并到续费 / 到期那一行，其余行原样展开。
func stockSpecLines(specText, price string, exchange bool) []string {
	groups := specGroups(specText)
	if len(groups) == 0 {
		return nil
	}
	if len(groups) == 1 {
		if line := joinNonEmpty(" · ", groups[0], price); line != "" {
			return []string{line}
		}
		return nil
	}
	out := []string{groups[0]}
	if price == "" {
		return append(out, groups[1:]...)
	}
	if exchange {
		price = "买断价 " + price
	}
	out = append(out, joinNonEmpty(" · ", price, groups[1]))
	return append(out, groups[2:]...)
}
