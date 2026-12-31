package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/raiki02/EG/api/req"
	"github.com/raiki02/EG/api/resp"
	"github.com/raiki02/EG/internal/errs"
	"github.com/raiki02/EG/internal/middleware"
	"github.com/redis/go-redis/v9"
)

func TestMaskUserInfo(t *testing.T) {
	full := resp.UserInfoResp{
		College:  "计算机学院",
		Id:       7,
		Sid:      "2021000001",
		Username: "alice",
		Avatar:   "https://img.example.com/a.png",
		School:   "华中师范大学",
	}

	if got := maskUserInfo(full, true); got != full {
		t.Fatalf("本人应返回完整信息，got %+v", got)
	}
	got := maskUserInfo(full, false)
	if got.Username != full.Username || got.Avatar != full.Avatar {
		t.Fatalf("他人应保留用户名与头像，got %+v", got)
	}
	if got.College != "" || got.School != "" || got.Id != 0 || got.Sid != "" {
		t.Fatalf("他人信息不应暴露学院/学校/内部 id/学号，got %+v", got)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 {
		t.Fatalf("他人信息 JSON 应只含 username/avatar，got %s", raw)
	}
	for _, key := range []string{"username", "avatar"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("他人信息 JSON 缺少 %s: %s", key, raw)
		}
	}
}

func TestEnforceRateLimitsStopsBeforeIPWhenUserLimited(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	uh := &UserHandler{rl: middleware.NewRateLimiter(rdb)}

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/user/verify", nil)
	checks := []rateCheck{
		{key: "verify:sub:2021000001", limit: 1, window: time.Hour},
		{key: "verify:ip:1.2.3.4", limit: 5, window: time.Minute},
	}

	if err := uh.enforceRateLimits(c, checks...); err != nil {
		t.Fatalf("首次请求应放行: %v", err)
	}
	if err := uh.enforceRateLimits(c, checks...); !errors.Is(err, errs.ErrRateLimited) {
		t.Fatalf("第二次应命中用户限流，got %v", err)
	}
	n, err := rdb.Get(context.Background(), "ratelimit:verify:ip:1.2.3.4").Int()
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("用户限流命中后不应再消耗 IP 配额，IP count = %d, want 1", n)
	}
}

func TestLoginBlocksBeforeUpstreamWhenAttemptLimitExceeded(t *testing.T) {
	t.Setenv("EVENTGLIDE_ENFORCE_CLIENT_IP_LIMITS", "false")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	if err := rdb.Set(context.Background(), "ratelimit:login:sid:2021000001", 60, 5*time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	uh := &UserHandler{rl: middleware.NewRateLimiter(rdb)}

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/user/login", nil)

	_, err := uh.Login(c, req.LoginReq{StudentID: "2021000001", Password: "wrong"})
	if !errors.Is(err, errs.ErrRateLimited) {
		t.Fatalf("学号尝试计数达到阈值时应在调用上游前返回限流，got %v", err)
	}
}

func TestSubjectRateLimitsUnknownSharedPeer(t *testing.T) {
	t.Setenv("EVENTGLIDE_ENFORCE_CLIENT_IP_LIMITS", "false")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	uh := &UserHandler{rl: middleware.NewRateLimiter(rdb)}

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/user/verify", nil)
	ip := rateCheck{key: "verify:ip:172.23.0.1", limit: 1, window: time.Minute}
	for _, sid := range []string{"one", "two", "three"} {
		sub := rateCheck{key: "verify:sub:" + sid, limit: 1, window: time.Hour}
		if err := uh.enforceSubjectRateLimits(c, sub, ip); err != nil {
			t.Fatalf("different account should not share a quota: %v", err)
		}
		if err := uh.enforceSubjectRateLimits(c, sub, ip); !errors.Is(err, errs.ErrRateLimited) {
			t.Fatalf("account quota must still apply: %v", err)
		}
	}
	if rdb.Exists(context.Background(), "ratelimit:"+ip.key).Val() != 0 {
		t.Fatal("IP-only quota was created with unknown peer")
	}
}

func TestSubjectRateLimitsEnabledForResolvedClients(t *testing.T) {
	t.Setenv("EVENTGLIDE_ENFORCE_CLIENT_IP_LIMITS", "true")
	t.Setenv(middleware.TrustedProxiesEnv, "203.0.113.1/32")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	uh := &UserHandler{rl: middleware.NewRateLimiter(rdb)}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/user/verify", nil)
	c.Request.RemoteAddr = "192.0.2.1:1234"
	c.Request.Header.Set("X-Forwarded-For", "")
	ip := rateCheck{key: "verify:ip:192.0.2.1", limit: 1, window: time.Minute}
	if err := uh.enforceSubjectRateLimits(c, rateCheck{key: "verify:sub:a", limit: 1, window: time.Hour}, ip); err != nil {
		t.Fatal(err)
	}
	if err := uh.enforceSubjectRateLimits(c, rateCheck{key: "verify:sub:b", limit: 1, window: time.Hour}, ip); !errors.Is(err, errs.ErrRateLimited) {
		t.Fatalf("verified client IP quota should apply: %v", err)
	}
}
