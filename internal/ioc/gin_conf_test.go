package ioc

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/raiki02/EG/config"
)

func TestInitGinHandlerWithConfRegistersCorsBeforeRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Conf{}
	cfg.Cors.AllowOrigins = []string{"https://app.example.com"}

	e := InitGinHandlerWithConf(cfg)
	e.GET("/ping", func(c *gin.Context) {
		c.String(http.StatusOK, "pong")
	})

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	req.Header.Set("Origin", "https://app.example.com")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("ACAO = %q, want whitelisted origin（CORS 必须在业务路由注册前生效）", got)
	}
}
