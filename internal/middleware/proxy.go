package middleware

import (
	"fmt"
	"net"
	"strings"
)

const TrustedProxiesEnv = "EVENTGLIDE_TRUSTED_PROXIES"

// ParseTrustedProxies 仅允许明确的 IP/CIDR，禁止通配符及信任全部地址。
// Gin 与限流器共同使用此校验，避免两处配置语义不一致。
func ParseTrustedProxies(raw string) ([]string, error) {
	var proxies []string
	for _, item := range strings.Split(raw, ",") {
		proxy := strings.TrimSpace(item)
		if proxy == "" {
			continue
		}
		if ip := net.ParseIP(proxy); ip == nil {
			_, network, err := net.ParseCIDR(proxy)
			if err != nil {
				return nil, fmt.Errorf("%s must contain explicit IP addresses or CIDR ranges", TrustedProxiesEnv)
			}
			ones, bits := network.Mask.Size()
			// IPv4-mapped IPv6 /96 also covers every IPv4 address.
			if ones == 0 || (bits == 128 && ones <= 96 && network.IP.To4() != nil) {
				return nil, fmt.Errorf("%s must not trust all client addresses", TrustedProxiesEnv)
			}
		}
		proxies = append(proxies, proxy)
	}
	return proxies, nil
}

// IsTrustedProxyIP 返回已解析出的 IP 是否仍属于已配置的代理范围。
// 当可信代理没有注入有效客户端地址时，不应把代理地址当成客户端 IP 额度。
func IsTrustedProxyIP(ip net.IP, proxies []string) bool {
	for _, proxy := range proxies {
		if exact := net.ParseIP(proxy); exact != nil {
			if exact.Equal(ip) {
				return true
			}
			continue
		}
		if _, network, err := net.ParseCIDR(proxy); err == nil && network.Contains(ip) {
			return true
		}
	}
	return false
}
