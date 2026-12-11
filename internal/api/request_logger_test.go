package api

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestRequestLogger 访问日志必须在请求结束后落一条含方法/路径/状态码的记录，
// 且只记路径不记 query，避免把令牌等敏感参数写进日志。
func TestRequestLogger(t *testing.T) {
	gin.SetMode(gin.TestMode)
	var buf bytes.Buffer
	origOut := log.Writer()
	origFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	defer func() {
		log.SetOutput(origOut)
		log.SetFlags(origFlags)
	}()

	r := gin.New()
	r.Use(requestLogger())
	r.GET("/api/ping", func(c *gin.Context) { c.String(http.StatusTeapot, "ok") })

	req := httptest.NewRequest(http.MethodGet, "/api/ping?token=secret", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	if w.Code != http.StatusTeapot {
		t.Fatalf("状态码=%d, want 418", w.Code)
	}
	line := buf.String()
	for _, frag := range []string{"GET", "/api/ping", "418"} {
		if !strings.Contains(line, frag) {
			t.Fatalf("访问日志缺少片段 %q，实际: %q", frag, line)
		}
	}
	if strings.Contains(line, "token=secret") {
		t.Fatalf("访问日志不得记录 query 参数，实际: %q", line)
	}
}
