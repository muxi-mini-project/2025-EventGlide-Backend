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

func TestTrustedProxyOnlyUsesValidatedForwardedChain(t *testing.T) {
	e := newGinEngineWithTrustedProxies("127.0.0.1/32")
	e.GET("/ip", func(c *gin.Context) { c.String(http.StatusOK, c.ClientIP()) })
	request := func(xff, realIP string) string {
		r := httptest.NewRequest(http.MethodGet, "/ip", nil)
		r.RemoteAddr = "127.0.0.1:5678"
		r.Header.Set("X-Forwarded-For", xff)
		r.Header.Set("X-Real-IP", realIP)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, r)
		return w.Body.String()
	}
	if got := request("1.1.1.1, 2.2.2.2", "3.3.3.3"); got != "2.2.2.2" {
		t.Fatalf("want rightmost untrusted appended address, got %q", got)
	}
	if got := request("", "3.3.3.3"); got != "127.0.0.1" {
		t.Fatalf("must not use alternate unverified headers: %q", got)
	}
}

func TestRejectTrustAllProxyCIDR(t *testing.T) {
	for _, raw := range []string{"*", "0.0.0.0/0", "::/0", "::ffff:0.0.0.0/96", "nginx"} {
		t.Run(raw, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("trust-all CIDR must be rejected")
				}
			}()
			_ = newGinEngineWithTrustedProxies(raw)
		})
	}
}

func TestConfiguredProxyDoesNotTrustDirectSpoof(t *testing.T) {
	e := newGinEngineWithTrustedProxies("203.0.113.1/32")
	e.GET("/ip", func(c *gin.Context) { c.String(http.StatusOK, c.ClientIP()) })
	r := httptest.NewRequest(http.MethodGet, "/ip", nil)
	r.RemoteAddr = "192.0.2.1:5678"
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, r)
	if got := w.Body.String(); got != "192.0.2.1" {
		t.Fatalf("direct untrusted peer spoof accepted: %q", got)
	}
}
