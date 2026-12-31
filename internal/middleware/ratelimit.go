package middleware

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/raiki02/EG/pkg/logger"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// rateLimitScript 原子完成计数与首次过期设置，避免 INCR 后进程退出导致计数器永不过期。
var rateLimitScript = redis.NewScript(`
local c = redis.call("INCR", KEYS[1])
if c == 1 then
  redis.call("PEXPIRE", KEYS[1], ARGV[1])
end
return c
`)

// RateLimiter 基于 Redis 的固定窗口限流器，供多实例共享计数。
type RateLimiter struct {
	rdb *redis.Client
}

func NewRateLimiter(rdb *redis.Client) *RateLimiter {
	return &RateLimiter{rdb: rdb}
}

// Allow 在 window 窗口内最多放行 limit 次。Redis 异常时放行并记录告警，
// 避免限流组件故障放大为全站不可用。
func (rl *RateLimiter) Allow(ctx context.Context, key string, limit int, window time.Duration) bool {
	if rl == nil || rl.rdb == nil || limit <= 0 || window <= 0 {
		return true
	}
	n, err := rateLimitScript.Run(ctx, rl.rdb, []string{"ratelimit:" + key}, window.Milliseconds()).Int64()
	if err != nil {
		// 日志只记录接口维度与错误类别，避免把限流 key 里的学号或 IP 写入日志。
		logger.GetLogger("bff").Warn("rate limiter failed, allow request", zap.String("dimension", rateLimitDimension(key)), zap.Error(err))
		return true
	}
	return n <= int64(limit)
}

// Exceeded 只读查询当前窗口是否已达到阈值，不增加计数；用于登录失败计数在认证前拦截。
// Redis 异常时放行并记录告警，与 Allow 的 fail-open 策略保持一致。
func (rl *RateLimiter) Exceeded(ctx context.Context, key string, limit int) bool {
	if rl == nil || rl.rdb == nil || limit <= 0 {
		return false
	}
	n, err := rl.rdb.Get(ctx, "ratelimit:"+key).Int64()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return false
		}
		logger.GetLogger("bff").Warn("rate limiter check failed, allow request", zap.String("dimension", rateLimitDimension(key)), zap.Error(err))
		return false
	}
	return n >= int64(limit)
}

// rateLimitDimension 从 key 中提取接口与维度（如 login:ip），不包含具体用户或 IP。
func rateLimitDimension(key string) string {
	parts := strings.SplitN(key, ":", 3)
	if len(parts) >= 2 {
		return parts[0] + ":" + parts[1]
	}
	return "unknown"
}
