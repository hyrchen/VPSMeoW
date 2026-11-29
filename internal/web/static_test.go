package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 静态资源：支持 gzip 的客户端拿到压缩内容，解压后与原文一致；带版本号的地址长缓存。
func TestStaticGzip(t *testing.T) {
	s := newTestServer(t)
	h := s.Handler()

	req := httptest.NewRequest(http.MethodGet, "/static/app.css?v="+assetVersion, nil)
	req.Header.Set("Accept-Encoding", "br, gzip;q=0.9")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("应返回 gzip 的 CSS: %d %v", w.Code, w.Header())
	}
	if !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Error("带版本号的静态资源应长缓存")
	}
	zr, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	unzipped, _ := io.ReadAll(zr)
	raw, _ := staticFS.ReadFile("static/app.css")
	if !bytes.Equal(unzipped, raw) || w.Body.Len() >= len(raw)/3 {
		t.Errorf("解压结果不一致或压缩率异常：%d → %d", len(raw), w.Body.Len())
	}

	// 不支持 gzip 时返回原文。
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/vendor/basecoat.min.js", nil))
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "" || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Errorf("未声明 gzip 时应返回原文: %d %v", w.Code, w.Header())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/static/nope.css", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("不存在的文件应 404，得到 %d", w.Code)
	}
}
