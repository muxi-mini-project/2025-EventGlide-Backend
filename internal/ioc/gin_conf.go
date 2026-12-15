package ioc

import (
	"github.com/gin-gonic/gin"
	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/middleware"
)

// InitGinHandlerWithConf 在生产启动时按配置装配引擎，并在业务路由注册前挂载 CORS；
// 复用 InitGinHandler() 以保留统一的可信代理与日志/恢复中间件设置。
func InitGinHandlerWithConf(conf *config.Conf) *gin.Engine {
	e := InitGinHandler()
	middleware.NewCors(e, conf).HandleCors()
	return e
}
