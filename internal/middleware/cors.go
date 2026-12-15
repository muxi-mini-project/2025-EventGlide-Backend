package middleware

import (
	"log"
	"net/url"
	"strings"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"github.com/raiki02/EG/config"
)

type CorsHdl interface {
	HandleCors()
}

type Cors struct {
	e      *gin.Engine
	config config.CorsConf
}

func NewCors(e *gin.Engine, cfg *config.Conf) *Cors {
	c := &Cors{e: e}
	if cfg != nil {
		c.config = cfg.Cors
	}
	return c
}

// HandleCors 只对显式白名单 origin 启用 CORS；白名单为空表示纯同源/小程序场景，
// 不注册中间件。必须早于业务路由注册，否则 gin 不会把中间件挂到已注册的路由上。
func (c *Cors) HandleCors() {
	origins := normalizeCorsOrigins(c.config.AllowOrigins)
	if len(origins) == 0 {
		return
	}

	corsConf := cors.Config{
		AllowOrigins:     origins,
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Length", "Content-Type", "Authorization"},
		AllowCredentials: true,
	}
	c.e.Use(cors.New(corsConf))
}

// normalizeCorsOrigins 只保留合法的 scheme://host[:port] 来源；空值、*、子域通配符、
// 带路径或 userinfo 的配置会被忽略并记录警告，避免 cors.New 启动时 panic 或静默失效。
func normalizeCorsOrigins(raw []string) []string {
	origins := make([]string, 0, len(raw))
	for _, item := range raw {
		origin := strings.TrimRight(strings.TrimSpace(item), "/")
		if origin == "" {
			continue
		}
		if origin == "*" {
			log.Printf("cors: 忽略通配符 origin *，请配置显式白名单")
			continue
		}
		if strings.Contains(origin, "*") {
			log.Printf("cors: 忽略不支持的通配符 origin %q", origin)
			continue
		}
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			log.Printf("cors: 忽略非法 origin %q", origin)
			continue
		}
		origins = append(origins, origin)
	}
	return origins
}
