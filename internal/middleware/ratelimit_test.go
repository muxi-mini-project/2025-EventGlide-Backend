package middleware

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRateLimiterAllowWithinWindow(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	rl := NewRateLimiter(rdb)
	ctx := context.Background()

	if !rl.Allow(ctx, "login:ip:1.2.3.4", 2, time.Minute) {
		t.Fatal("第 1 次应放行")
	}
	if !rl.Allow(ctx, "login:ip:1.2.3.4", 2, time.Minute) {
		t.Fatal("第 2 次应放行")
	}
	if rl.Allow(ctx, "login:ip:1.2.3.4", 2, time.Minute) {
		t.Fatal("超过阈值应拒绝")
	}
	if !rl.Allow(ctx, "login:ip:5.6.7.8", 2, time.Minute) {
		t.Fatal("不同 key 应独立计数")
	}

	mr.FastForward(2 * time.Minute)
	if !rl.Allow(ctx, "login:ip:1.2.3.4", 2, time.Minute) {
		t.Fatal("窗口过期后应重新放行")
	}
}

func TestRateLimitDimensionHidesIdentity(t *testing.T) {
	cases := map[string]string{
		"login:ip:1.2.3.4":        "login:ip",
		"verify:sub:2021000001":   "verify:sub",
		"userinfo:sub:2021000001": "userinfo:sub",
		"weirdkey":                "unknown",
		"":                        "unknown",
	}
	for key, want := range cases {
		if got := rateLimitDimension(key); got != want {
			t.Fatalf("rateLimitDimension(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestRateLimiterExceededDoesNotIncrement(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rl := NewRateLimiter(rdb)
	ctx := context.Background()

	if rl.Exceeded(ctx, "login:sid:2021000001", 2) {
		t.Fatal("没有计数时不应判定超限")
	}
	for i := 0; i < 2; i++ {
		if !rl.Allow(ctx, "login:sid:2021000001", 2, time.Minute) {
			t.Fatalf("第 %d 次应放行", i+1)
		}
	}
	if !rl.Exceeded(ctx, "login:sid:2021000001", 2) {
		t.Fatal("失败计数达到阈值后应判定超限")
	}
	n, err := rdb.Get(ctx, "ratelimit:login:sid:2021000001").Int()
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("Exceeded 不应增加计数，count = %d, want 2", n)
	}
}
