package middleware

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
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

func TestReserveLoginAtomicAcrossInstances(t *testing.T) {
	t.Setenv(clientIPLimitsEnv, "true")
	t.Setenv(TrustedProxiesEnv, "203.0.113.1/32")
	mr := miniredis.RunT(t)
	ctx := context.Background()
	clients := []*redis.Client{
		redis.NewClient(&redis.Options{Addr: mr.Addr()}),
		redis.NewClient(&redis.Options{Addr: mr.Addr()}),
	}
	for _, rdb := range clients {
		t.Cleanup(func() { _ = rdb.Close() })
	}
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ok, err := NewRateLimiter(clients[i%2]).ReserveLogin(ctx, fmt.Sprintf("192.0.2.%d", i+1), "2021000001")
			if err != nil {
				t.Errorf("ReserveLogin: %v", err)
			}
			if ok {
				allowed.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if n := allowed.Load(); n != 60 {
		t.Fatalf("global SID quota allowed %d, want 60", n)
	}
	// A rejection must neither extend the window nor consume another IP's quota.
	mr.FastForward(4 * time.Minute)
	ok, err := NewRateLimiter(clients[0]).ReserveLogin(ctx, "198.51.100.1", "2021000001")
	if err != nil || ok {
		t.Fatalf("over quota: allowed=%v err=%v", ok, err)
	}
	if clients[0].Exists(ctx, "ratelimit:login:ip:198.51.100.1").Val() != 0 {
		t.Fatal("denied attempt consumed a fresh IP quota")
	}
	mr.FastForward(time.Minute)
	ok, err = NewRateLimiter(clients[0]).ReserveLogin(ctx, "198.51.100.1", "2021000001")
	if err != nil || !ok {
		t.Fatalf("expired quota: allowed=%v err=%v", ok, err)
	}
}

func TestReserveLoginIsolatesOriginAndAccount(t *testing.T) {
	t.Setenv(clientIPLimitsEnv, "true")
	t.Setenv(TrustedProxiesEnv, "203.0.113.1/32")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rl := NewRateLimiter(rdb)
	ctx := context.Background()
	check := func(ip, sid string, want bool) {
		t.Helper()
		got, err := rl.ReserveLogin(ctx, ip, sid)
		if err != nil || got != want {
			t.Fatalf("ReserveLogin(%s,%s)=%v,%v want %v", ip, sid, got, err, want)
		}
	}
	for i := 0; i < 10; i++ {
		check("1.2.3.4", "target", true)
	}
	check("1.2.3.4", "target", false)
	check("5.6.7.8", "target", true) // one source cannot exhaust the global account quota
	for i := 0; i < 20; i++ {
		check("1.2.3.4", fmt.Sprintf("other-%d", i), true)
	}
	check("1.2.3.4", "another-account", false) // shared source quota
	mr.FastForward(5 * time.Minute)
	check("1.2.3.4", "target", true)
}

func TestReserveLoginFailsClosed(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	_ = rdb.Close()
	ok, err := NewRateLimiter(rdb).ReserveLogin(context.Background(), "1.2.3.4", "target")
	if err == nil || ok {
		t.Fatalf("Redis failure must not permit upstream auth: allowed=%v err=%v", ok, err)
	}
}

func TestReserveLoginUnknownSharedPeerDoesNotLockAllUsers(t *testing.T) {
	t.Setenv(clientIPLimitsEnv, "")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rl := NewRateLimiter(rdb)
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		ok, err := rl.ReserveLogin(ctx, "172.23.0.1", fmt.Sprintf("user-%d", i))
		if err != nil || !ok {
			t.Fatalf("unverified shared peer must not deny different users: %v, %v", ok, err)
		}
	}
	for i := 1; i < 60; i++ {
		ok, err := rl.ReserveLogin(ctx, "172.23.0.1", "user-0")
		if err != nil || !ok {
			t.Fatalf("within SID quota: %v, %v", ok, err)
		}
	}
	ok, err := rl.ReserveLogin(ctx, "172.23.0.2", "user-0")
	if err != nil || ok {
		t.Fatalf("global SID quota bypass: %v, %v", ok, err)
	}
}

func TestClientIPLimitsRequireTrustedProxy(t *testing.T) {
	t.Setenv(clientIPLimitsEnv, "true")
	for _, raw := range []string{"", ", ,", "*", "0.0.0.0/0", "::/0", "::ffff:0.0.0.0/96", "nginx"} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv(TrustedProxiesEnv, raw)
			defer func() {
				if recover() == nil {
					t.Fatalf("invalid proxy config %q allowed IP limits", raw)
				}
			}()
			_ = NewRateLimiter(nil)
		})
	}
}

func TestTrustedProxyWithoutClientIPDoesNotShareQuota(t *testing.T) {
	t.Setenv(clientIPLimitsEnv, "true")
	t.Setenv(TrustedProxiesEnv, "203.0.113.1/32")
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	rl := NewRateLimiter(rdb)
	ctx := context.Background()
	for i := 0; i < 100; i++ {
		ok, err := rl.ReserveLogin(ctx, "203.0.113.1", fmt.Sprintf("user-%d", i))
		if err != nil || !ok {
			t.Fatalf("proxy address must not deny different users without valid client IP: %v, %v", ok, err)
		}
	}
	if rl.ShouldLimitClientIP("203.0.113.1") || rl.ShouldLimitClientIP("") || !rl.ShouldLimitClientIP("192.0.2.1") {
		t.Fatal("unexpected client IP applicability")
	}
}
