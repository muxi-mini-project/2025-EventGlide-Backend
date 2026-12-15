package ioc

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestInitGinHandlerIgnoresForwardedFor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(trustedProxiesEnv, "")
	e := newGinEngine()
	e.GET("/ip", func(c *gin.Context) {
		c.String(http.StatusOK, c.ClientIP())
	})

	req := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req.RemoteAddr = "1.2.3.4:5678"
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	if got := w.Body.String(); got != "1.2.3.4" {
		t.Fatalf("ClientIP = %q, want RemoteAddr 1.2.3.4，不应信任伪造的 X-Forwarded-For", got)
	}
}

func TestInitGinHandlerTrustsConfiguredProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := newGinEngineWithTrustedProxies("127.0.0.1/32")
	e.GET("/ip", func(c *gin.Context) {
		c.String(http.StatusOK, c.ClientIP())
	})

	req := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req.RemoteAddr = "127.0.0.1:5678"
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	if got := w.Body.String(); got != "9.9.9.9" {
		t.Fatalf("ClientIP = %q, want forwarded IP from trusted proxy", got)
	}
}

func TestNewGinEngineWithTrustedProxiesList(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := newGinEngineWithTrustedProxies("127.0.0.1/32, ::1/128")
	e.GET("/ip", func(c *gin.Context) {
		c.String(http.StatusOK, c.ClientIP())
	})
	req := httptest.NewRequest(http.MethodGet, "/ip", nil)
	req.RemoteAddr = "127.0.0.1:5678"
	req.Header.Set("X-Forwarded-For", "9.9.9.9")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	if got := w.Body.String(); got != "9.9.9.9" {
		t.Fatalf("ClientIP = %q, want forwarded IP", got)
	}
}
