package middleware

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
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
	rdb            *redis.Client
	clientIPLimits bool
	trustedProxies []string
}

const clientIPLimitsEnv = "EVENTGLIDE_ENFORCE_CLIENT_IP_LIMITS"

func NewRateLimiter(rdb *redis.Client) *RateLimiter {
	enabled := false
	if raw := strings.TrimSpace(os.Getenv(clientIPLimitsEnv)); raw != "" {
		var err error
		enabled, err = strconv.ParseBool(raw)
		if err != nil {
			panic(fmt.Errorf("%s must be a boolean: %w", clientIPLimitsEnv, err))
		}
	}
	proxies, err := ParseTrustedProxies(os.Getenv(TrustedProxiesEnv))
	if err != nil {
		panic(err)
	}
	if enabled && len(proxies) == 0 {
		panic(fmt.Errorf("%s requires verified %s", clientIPLimitsEnv, TrustedProxiesEnv))
	}
	return &RateLimiter{rdb: rdb, clientIPLimits: enabled, trustedProxies: proxies}
}

// ClientIPLimitsEnabled 只有运维确认真实客户端 IP 来源后才显式开启 IP
// 聚合额度。未知反代链路下，不采信转发头，也不把反代地址当成全站配额。
func (rl *RateLimiter) ClientIPLimitsEnabled() bool {
	return rl != nil && rl.clientIPLimits
}

// ShouldLimitClientIP 对未解析出的客户端地址或仍指向共享可信代理的地址
// 跳过 IP 聚合额度。学号额度不受影响；无效/缺失 XFF 不能锁定全站。
func (rl *RateLimiter) ShouldLimitClientIP(rawIP string) bool {
	if !rl.ClientIPLimitsEnabled() {
		return false
	}
	ip := net.ParseIP(rawIP)
	return ip != nil && !IsTrustedProxyIP(ip, rl.trustedProxies)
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

// loginReserveScript 原子检查所有维度并预占一次上游认证额度。拒绝请求
// 不修改计数及 TTL；每个独立固定窗口从首次实际放行开始。
var loginReserveScript = redis.NewScript(`
for i = 1, #KEYS do
  local c = tonumber(redis.call("GET", KEYS[i]) or "0")
  if c >= tonumber(ARGV[2*i-1]) then
    return 0
  end
end
for i = 1, #KEYS do
  local c = redis.call("INCR", KEYS[i])
  if c == 1 then
    redis.call("PEXPIRE", KEYS[i], ARGV[2*i])
  end
end
return 1
`)

// ReserveLogin 在调用上游认证前原子预占多维额度，避免先查后增造成的并发绕过。
// 按实际认证尝试计数，不因成功/失败、客户端断连或进程退出而重置窗口。
// 全局学号额度限制分布式尝试；确认客户端 IP 可信后，额外启用 IP 与
// 学号+IP 两个维度，避免单一来源轻易锁定他人账号。
// Redis 故障时不再请求上游（登录本身依赖 Redis 会话）。
func (rl *RateLimiter) ReserveLogin(ctx context.Context, ip, studentID string) (bool, error) {
	if rl == nil || rl.rdb == nil {
		return false, fmt.Errorf("login rate limiter unavailable")
	}
	keys := []string{"ratelimit:login:sid:" + studentID}
	args := []any{60, (5 * time.Minute).Milliseconds()}
	if rl.ShouldLimitClientIP(ip) {
		keys = append(keys, "ratelimit:login:ip:"+ip, "ratelimit:login:pair:"+studentID+":"+ip)
		args = append(args, 30, time.Minute.Milliseconds(), 10, (5 * time.Minute).Milliseconds())
	}
	n, err := loginReserveScript.Run(ctx, rl.rdb, keys, args...).Int64()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// rateLimitDimension 从 key 中提取接口与维度（如 login:ip），不包含具体用户或 IP。
func rateLimitDimension(key string) string {
	parts := strings.SplitN(key, ":", 3)
	if len(parts) >= 2 {
		return parts[0] + ":" + parts[1]
	}
	return "unknown"
}
