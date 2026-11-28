package ai

import "testing"

func TestParseVerdict(t *testing.T) {
	v, err := ParseVerdict("```json\n{\"relevant\":true,\"kind\":\"restock\",\"merchant\":\"DMIT\",\"summary\":\"补货\",\"score\":1.7,\"reason\":\"重要\"}\n```")
	if err != nil {
		t.Fatal(err)
	}
	if !v.Relevant || v.Kind != "restock" || v.Score != 1 {
		t.Errorf("解析或规范化错误: %+v", v)
	}
	v, err = ParseVerdict(`{"relevant":false,"kind":"weird","score":-1}`)
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != "other" || v.Score != 0 {
		t.Errorf("未知分类应归为 other、分数应夹到 0: %+v", v)
	}
	if _, err := ParseVerdict("我觉得不错"); err == nil {
		t.Error("非 JSON 输出应报错")
	}
}
