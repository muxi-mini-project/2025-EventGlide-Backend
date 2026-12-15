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

func TestLoginBlocksBeforeUpstreamWhenFailureLimitExceeded(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	if err := rdb.Set(context.Background(), "ratelimit:login:sid:2021000001", 10, 5*time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	uh := &UserHandler{rl: middleware.NewRateLimiter(rdb)}

	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/user/login", nil)

	_, err := uh.Login(c, req.LoginReq{StudentID: "2021000001", Password: "wrong"})
	if !errors.Is(err, errs.ErrRateLimited) {
		t.Fatalf("学号失败计数达到阈值时应在调用上游前返回限流，got %v", err)
	}
}
