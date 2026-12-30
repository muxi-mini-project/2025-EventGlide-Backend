package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestHealthz 容器 HEALTHCHECK 依赖这个端点，必须稳定返回 200 且不依赖 DB/Redis。
func TestHealthz(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	h := &Handler{}
	h.healthz(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if !strings.Contains(w.Body.String(), "ok") {
		t.Fatalf("body = %q, want contains ok", w.Body.String())
	}
}

func TestRegisterSwaggerDisabledInRelease(t *testing.T) {
	oldMode := gin.Mode()
	t.Cleanup(func() { gin.SetMode(oldMode) })

	gin.SetMode(gin.ReleaseMode)
	h := &Handler{e: gin.New()}
	h.RegisterHandlers()
	if len(h.e.Routes()) != 1 {
		t.Fatalf("release 模式只应注册 healthz，got %v", h.e.Routes())
	}
	for _, tt := range []struct {
		path string
		want int
	}{
		{path: "/swagger/index.html", want: http.StatusNotFound},
		{path: "/healthz", want: http.StatusOK},
	} {
		w := httptest.NewRecorder()
		h.e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tt.path, nil))
		if w.Code != tt.want {
			t.Fatalf("GET %s status = %d, want %d", tt.path, w.Code, tt.want)
		}
	}

	gin.SetMode(gin.TestMode)
	h2 := &Handler{e: gin.New()}
	h2.RegisterSwagger()
	if len(h2.e.Routes()) == 0 {
		t.Fatal("非 release 模式应注册 swagger 路由")
	}
}
