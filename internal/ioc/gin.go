package ioc

import (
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
	var proxies []string
	for _, item := range strings.Split(rawProxies, ",") {
		if proxy := strings.TrimSpace(item); proxy != "" {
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
		panic(err)
	}
	e.Use(
		gin.LoggerWithConfig(gin.LoggerConfig{
			SkipPaths: []string{"/metrics", "/healthz"},
		}),
		gin.Recovery(),
	)
	return e
}
