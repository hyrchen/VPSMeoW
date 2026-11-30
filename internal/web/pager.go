package web

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// 历史列表分页：页码与每页条数放在地址里（page、size），刷新、后退和分享都停在同一页。

// pageSizes 为可选的每页条数，第一个为默认。
var pageSizes = []int{20, 50, 100}

// pageOf 从请求里取页码与每页条数，非法值回落到第 1 页与默认条数。
func pageOf(r *http.Request) (page, size int) {
	q := r.URL.Query()
	page, _ = strconv.Atoi(q.Get("page"))
	if page < 1 {
		page = 1
	}
	size, _ = strconv.Atoi(q.Get("size"))
	valid := false
	for _, s := range pageSizes {
		if s == size {
			valid = true
		}
	}
	if !valid {
		size = pageSizes[0]
	}
	return page, size
}

// Pager 为分页栏的数据。Base 为不含 page 的查询串，模板用 Pager.URL 拼出各页地址。
type Pager struct {
	Path  string
	Base  url.Values
	Page  int
	Size  int
	Total int
	Pages int
	Sizes []int
	// From、To 为当前页第一条和最后一条的序号（从 1 开始），没有记录时为 0。
	From, To int
}

func newPager(r *http.Request, path string, page, size, total int) *Pager {
	p := &Pager{Path: path, Page: page, Size: size, Total: total, Sizes: pageSizes}
	p.Pages = max(1, (total+size-1)/size)
	if total > 0 {
		p.From = (page-1)*size + 1
		p.To = min(page*size, total)
	}
	p.Base = url.Values{}
	for k, v := range r.URL.Query() {
		if k != "page" {
			p.Base[k] = v
		}
	}
	return p
}

// URL 返回第 n 页的地址。
func (p *Pager) URL(n int) string {
	v := url.Values{}
	for k, vals := range p.Base {
		v[k] = vals
	}
	if n > 1 {
		v.Set("page", strconv.Itoa(n))
	}
	if s := v.Encode(); s != "" {
		return p.Path + "?" + s
	}
	return p.Path
}

// Links 返回要显示的页码，省略处为 0：首页、末页和当前页前后两页。
func (p *Pager) Links() []int {
	var out []int
	last := 0
	for n := 1; n <= p.Pages; n++ {
		if n == 1 || n == p.Pages || (n >= p.Page-2 && n <= p.Page+2) {
			if last != 0 && n-last > 1 {
				out = append(out, 0)
			}
			out = append(out, n)
			last = n
		}
	}
	return out
}

// Query 返回当前筛选条件（不含页码、每页条数）的查询串，供“删除筛选结果”提交。
func (p *Pager) Query() string {
	v := url.Values{}
	for k, vals := range p.Base {
		if k != "size" {
			v[k] = vals
		}
	}
	return v.Encode()
}

// idsOf 解析表单里的 id 列表（复选框 name="id"）。
func idsOf(r *http.Request) []int64 {
	var out []int64
	for _, s := range r.Form["id"] {
		if id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			out = append(out, id)
		}
	}
	return out
}
