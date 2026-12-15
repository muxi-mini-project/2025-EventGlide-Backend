package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v4"
	"github.com/google/uuid"
	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/errs"
	"github.com/raiki02/EG/pkg/ginx"
	"github.com/raiki02/EG/pkg/logger"
	"github.com/raiki02/EG/tools"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

type JwtHdl interface {
	GenToken(context.Context, string) string
	StoreInRedis(context.Context, string, string) error
	CheckToken(context.Context, string) error
	ClearToken(context.Context, string) error
}
type Jwt struct {
	rdb    *redis.Client
	cfg    *config.Conf
	jwtKey []byte
}

func NewJwt(rdb *redis.Client, cfg *config.Conf) *Jwt {
	jwtKey := cfg.JWT.Key
	return &Jwt{
		jwtKey: []byte(jwtKey),
		rdb:    rdb,
		cfg:    cfg,
	}
}

func (c *Jwt) GenToken(ctx context.Context, sid string) string {
	claims := jwt.RegisteredClaims{
		ID:        uuid.New().String(),
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(setTTL(c.cfg))),
		Subject:   sid,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	t, err := token.SignedString(c.jwtKey)
	if err != nil {
		return ""
	}
	return t
}

func (c *Jwt) StoreInRedis(ctx context.Context, sid string, token string) error {
	id := c.parseTokenId(token)
	key := "token:" + id
	err := c.rdb.Set(ctx, key, sid, setTTL(c.cfg)).Err()
	if err != nil {
		return err
	}
	return nil
}

func (c *Jwt) CheckToken(ctx context.Context, token string) error {
	id := c.parseTokenId(token)
	if id == "" {
		return errs.ErrJWTInvalid
	}
	id = "token:" + id
	_, err := c.rdb.Get(ctx, id).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return errs.ErrJWTExpired.Wrap(err)
		}
		// 会话存储故障不能当作 token 过期返回 401，否则客户端可能误登出。
		return errs.ErrInternal.Wrap(err)
	}
	// 滑动续期：每次有效请求重置 TTL，活跃用户不掉线
	if err := c.rdb.Expire(ctx, id, setTTL(c.cfg)).Err(); err != nil {
		logger.GetLogger("bff").Warn("sliding expiry failed", zap.Error(err))
	}
	return nil
}

func (c *Jwt) ClearToken(ctx context.Context, token string) error {
	id := c.parseTokenId(token)
	id = "token:" + id
	err := c.rdb.Del(ctx, id).Err()
	if err != nil {
		return err
	}
	return nil
}

func (c *Jwt) parseTokenId(token string) string {
	if token == "" {
		return ""
	}
	if strings.HasPrefix(token, "Bearer") {
		_, token, _ = strings.Cut(token, " ")
	}
	t, err := jwt.ParseWithClaims(token, &jwt.RegisteredClaims{}, func(token *jwt.Token) (interface{}, error) {
		return c.jwtKey, nil
	})
	if err != nil {
		return ""
	}
	if c, ok := t.Claims.(*jwt.RegisteredClaims); ok && t.Valid {
		return c.ID
	}
	return ""
}

func setTTL(cfg *config.Conf) time.Duration {
	ttl := cfg.JWT.Ttl
	return time.Second * time.Duration(ttl)
}

func (c *Jwt) WrapCheckToken() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		token := ctx.GetHeader("Authorization")
		if token == "" {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, tools.ReturnMSG(errs.ErrUnauthorized.Code, "token is empty", nil))
			return
		}
		reqCtx := ctx.Request.Context()
		err := c.CheckToken(reqCtx, token)
		if err != nil {
			status := ginx.HTTPStatusForError(err)
			if status >= http.StatusInternalServerError {
				cause := errors.Unwrap(err)
				if cause == nil {
					cause = err
				}
				logger.GetLogger("bff").Warn("check token dependency failed", zap.Error(cause))
			}
			ctx.AbortWithStatusJSON(status, ginx.ReturnOnlyErrorResp(err))
			return
		}
		rawCtx := ctx.Request.Context()
		rawCtx = context.WithValue(rawCtx, "studentid", c.parseSid(token))
		ctx.Request = ctx.Request.WithContext(rawCtx)
		claims := c.parseToken(token)
		ctx.Set(ginx.UserClaimsKey, *claims)
		ctx.Next()
	}
}

func (c *Jwt) parseSid(token string) string {
	if token == "" {
		return ""
	}
	if strings.HasPrefix(token, "Bearer") {
		_, token, _ = strings.Cut(token, " ")
	}
	t, err := jwt.ParseWithClaims(token, &jwt.RegisteredClaims{}, func(token *jwt.Token) (interface{}, error) {
		return c.jwtKey, nil
	})
	if err != nil {
		return ""
	}
	if c, ok := t.Claims.(*jwt.RegisteredClaims); ok && t.Valid {
		return c.Subject
	}
	return ""
}

func (c *Jwt) parseToken(token string) *jwt.RegisteredClaims {
	if token == "" {
		return nil
	}
	if strings.HasPrefix(token, "Bearer") {
		_, token, _ = strings.Cut(token, " ")
	}
	t, err := jwt.ParseWithClaims(token, &jwt.RegisteredClaims{}, func(token *jwt.Token) (interface{}, error) {
		return c.jwtKey, nil
	})
	if err != nil {
		return nil
	}
	if c, ok := t.Claims.(*jwt.RegisteredClaims); ok && t.Valid {
		return c
	}
	return nil
}
