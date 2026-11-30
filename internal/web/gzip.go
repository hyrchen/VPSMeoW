package web

import (
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

// gzipPool 复用压缩器，避免每个请求分配约 1MB 的内部缓冲。
var gzipPool = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression)
	return zw
}}

// gzipHTML 压缩动态页面与 htmx 片段（HTML 压缩率通常在 80% 以上，远程访问时明显减少传输时间）。
// 静态资源已预压缩、SSE 需要逐条 flush，两者跳过。
func gzipHTML(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) || strings.HasPrefix(r.URL.Path, "/static/") || r.URL.Path == "/events" {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Accept-Encoding")
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.close()
		h.ServeHTTP(gw, r)
	})
}

// gzipWriter 在写出响应头时决定是否压缩：只压缩 text/html 与 JSON，且不处理已编码或无正文的响应。
type gzipWriter struct {
	http.ResponseWriter
	zw          *gzip.Writer
	wroteHeader bool
}

func (g *gzipWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	hd := g.Header()
	ct := hd.Get("Content-Type")
	if code != http.StatusNoContent && code != http.StatusNotModified && hd.Get("Content-Encoding") == "" &&
		(strings.HasPrefix(ct, "text/html") || strings.HasPrefix(ct, "application/json") || strings.HasPrefix(ct, "text/plain")) {
		hd.Del("Content-Length")
		hd.Set("Content-Encoding", "gzip")
		g.zw = gzipPool.Get().(*gzip.Writer)
		g.zw.Reset(g.ResponseWriter)
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if !g.wroteHeader {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(b))
		}
		g.WriteHeader(http.StatusOK)
	}
	if g.zw != nil {
		return g.zw.Write(b)
	}
	return g.ResponseWriter.Write(b)
}

func (g *gzipWriter) close() {
	if g.zw != nil {
		g.zw.Close()
		gzipPool.Put(g.zw)
	}
}

// Unwrap 让 http.ResponseController 能找到底层连接。
func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }
