package web

import "testing"

// 模板在运行时才解析，这里提前捕获语法错误和未定义的函数。
func TestTemplatesParse(t *testing.T) {
	s, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stock", "merchant", "watch", "events", "merchant-card", "product-table", "stock-table", "dash-stock", "settings", "dashboard", "items", "status", "digests", "digest-rows"} {
		if s.tmpl.Lookup(name) == nil {
			t.Errorf("缺少模板 %s", name)
		}
	}
}
