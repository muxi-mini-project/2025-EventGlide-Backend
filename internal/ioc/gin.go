package ioc

import (
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

const trustedProxiesEnv = "EVENTGLIDE_TRUSTED_PROXIES"

func InitGinHandler() *gin.Engine {
	return newGinEngine()
}

// newGinEngine 默认不信任客户端可伪造的 X-Forwarded-For；只有显式配置
// EVENTGLIDE_TRUSTED_PROXIES（逗号分隔的 IP/CIDR，例如边缘反代地址）时才采信其转发头。
func newGinEngine() *gin.Engine {
	return newGinEngineWithTrustedProxies(os.Getenv(trustedProxiesEnv))
}

func newGinEngineWithTrustedProxies(rawProxies string) *gin.Engine {
	e := gin.New()
	// 只有已验证反代写入/追加的 X-Forwarded-For 才可作为真实客户端 IP；
	// 不回退到可能未经反代处理的 X-Real-IP 等额外头。
	e.RemoteIPHeaders = []string{"X-Forwarded-For"}
	var proxies []string
	for _, item := range strings.Split(rawProxies, ",") {
		if proxy := strings.TrimSpace(item); proxy != "" {
			if _, network, err := net.ParseCIDR(proxy); err == nil {
				ones, _ := network.Mask.Size()
				if ones == 0 {
					panic(fmt.Errorf("%s must not trust all client addresses", trustedProxiesEnv))
				}
			}
			proxies = append(proxies, proxy)
		}
	}
	var err error
	if len(proxies) == 0 {
		err = e.SetTrustedProxies(nil)
	} else {
		err = e.SetTrustedProxies(proxies)
	}
	if err != nil {
		panic(fmt.Errorf("invalid %s: %w", trustedProxiesEnv, err))
	}
	e.Use(
		gin.LoggerWithConfig(gin.LoggerConfig{
			SkipPaths: []string{"/metrics", "/healthz"},
		}),
		gin.Recovery(),
	)
	return e
}
