package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/raiki02/EG/config"
)

func newCorsTestEngine(origins []string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	cfg := &config.Conf{}
	cfg.Cors.AllowOrigins = origins
	NewCors(e, cfg).HandleCors()
	e.GET("/ping", func(c *gin.Context) {
		c.String(http.StatusOK, "pong")
	})
	return e
}

func doCorsRequest(e *gin.Engine, origin string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func TestCorsAllowsWhitelistedOrigin(t *testing.T) {
	e := newCorsTestEngine([]string{"https://app.example.com"})
	w := doCorsRequest(e, "https://app.example.com")
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("ACAO = %q, want whitelisted origin", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("ACAC = %q, want true", got)
	}
}

func TestCorsRejectsUnknownOrigin(t *testing.T) {
	e := newCorsTestEngine([]string{"https://app.example.com"})
	w := doCorsRequest(e, "https://evil.example.com")
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("未在白名单的 origin 不应获得 ACAO，got %q", got)
	}
}

func TestCorsIgnoresWildcard(t *testing.T) {
	for _, origin := range []string{"*", "https://*.example.com"} {
		e := newCorsTestEngine([]string{origin})
		w := doCorsRequest(e, "https://evil.example.com")
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("配置 %q 不应放开任意 origin，got %q", origin, got)
		}
		if got := w.Header().Get("Access-Control-Allow-Credentials"); got != "" {
			t.Fatalf("ACAC = %q, want empty", got)
		}
	}
}

func TestCorsEmptyWhitelistNoHeaders(t *testing.T) {
	e := newCorsTestEngine(nil)
	w := doCorsRequest(e, "https://app.example.com")
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("白名单为空不应启用 CORS，got %q", got)
	}
}

func TestCorsNormalizesOriginsAndIgnoresInvalid(t *testing.T) {
	e := newCorsTestEngine([]string{"  https://app.example.com/  ", "app.example.com", "https://app.example.com/path", "https://user@app.example.com"})
	w := doCorsRequest(e, "https://app.example.com")
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("ACAO = %q, want trimmed whitelisted origin", got)
	}
}

func TestCorsPreflightAllowsPatch(t *testing.T) {
	e := newCorsTestEngine([]string{"https://app.example.com"})
	req := httptest.NewRequest(http.MethodOptions, "/ping", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", http.MethodPatch)
	req.Header.Set("Access-Control-Request-Headers", "Authorization, Content-Type")
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example.com" {
		t.Fatalf("ACAO = %q, want whitelisted origin", got)
	}
	if got := w.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, http.MethodPatch) {
		t.Fatalf("ACAM = %q, want PATCH", got)
	}
}

func TestCorsPreflightRejectsUnknownOrigin(t *testing.T) {
	e := newCorsTestEngine([]string{"https://app.example.com"})
	req := httptest.NewRequest(http.MethodOptions, "/ping", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("Access-Control-Request-Method", http.MethodPatch)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)

	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("未授权来源预检不应获得 ACAO，got %q", got)
	}
}

func TestNormalizeCorsOrigins(t *testing.T) {
	got := normalizeCorsOrigins([]string{
		"  https://app.example.com/  ",
		"https://app.example.com",
		"http://localhost:8080",
		"*",
		"https://*.example.com",
		"app.example.com",
		"https://app.example.com/path",
		"https://user@app.example.com",
		"",
	})
	want := []string{"https://app.example.com", "https://app.example.com", "http://localhost:8080"}
	if len(got) != len(want) {
		t.Fatalf("normalizeCorsOrigins = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("normalizeCorsOrigins[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
