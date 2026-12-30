package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/alicebob/miniredis/v2"
	"github.com/raiki02/EG/api/resp"
	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/errs"
	"github.com/redis/go-redis/v9"
)

func newTestJwt() (*Jwt, *miniredis.Miniredis, *redis.Client, error) {
	s, err := miniredis.Run()
	if err != nil {
		return nil, nil, nil, err
	}
	rdb := redis.NewClient(&redis.Options{Addr: s.Addr()})
	cfg := &config.Conf{}
	cfg.JWT.Key = "test-jwt-key"
	cfg.JWT.Ttl = 259200
	return NewJwt(rdb, cfg), s, rdb, nil
}

func TestCheckTokenSlidingExpiry(t *testing.T) {
	j, s, rdb, err := newTestJwt()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer rdb.Close()

	ctx := context.Background()
	token := j.GenToken(ctx, "2021000001")
	if err := j.StoreInRedis(ctx, "2021000001", token); err != nil {
		t.Fatal(err)
	}
	id := j.parseTokenId(token)
	key := "token:" + id

	// 模拟 token 快过期（TTL 10 秒）
	if err := rdb.Expire(ctx, key, 10*time.Second).Err(); err != nil {
		t.Fatal(err)
	}

	if err := j.CheckToken(ctx, token); err != nil {
		t.Fatalf("CheckToken error: %v", err)
	}

	ttl, err := rdb.TTL(ctx, key).Result()
	if err != nil {
		t.Fatal(err)
	}
	if ttl < 259200*time.Second {
		t.Fatalf("CheckToken 未续期: TTL = %v, 期望重置为 ~3 天", ttl)
	}
}

func TestCheckTokenExpired(t *testing.T) {
	j, s, rdb, err := newTestJwt()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	defer rdb.Close()

	ctx := context.Background()
	token := j.GenToken(ctx, "2021000001")
	if err := j.StoreInRedis(ctx, "2021000001", token); err != nil {
		t.Fatal(err)
	}

	// 删除 key 模拟过期
	id := j.parseTokenId(token)
	if err := rdb.Del(ctx, "token:"+id).Err(); err != nil {
		t.Fatal(err)
	}

	if err := j.CheckToken(ctx, token); !errors.Is(err, redis.Nil) || !errors.Is(err, errs.ErrJWTExpired) {
		t.Fatalf("CheckToken 应因 key 不存在返回过期错误（底层 redis.Nil），got: %v", err)
	}
}

func TestCheckTokenDependencyErrorIsInternal(t *testing.T) {
	j, s, rdb, err := newTestJwt()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	ctx := context.Background()
	token := j.GenToken(ctx, "2021000001")
	if err := j.StoreInRedis(ctx, "2021000001", token); err != nil {
		t.Fatal(err)
	}
	if err := rdb.Close(); err != nil {
		t.Fatal(err)
	}

	err = j.CheckToken(ctx, token)
	if err == nil || errors.Is(err, redis.Nil) || !errors.Is(err, errs.ErrInternal) {
		t.Fatalf("Redis 故障应返回内部错误，got: %v", err)
	}
}

func TestWrapCheckTokenStatusByFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newRouter := func(j *Jwt) *gin.Engine {
		r := gin.New()
		r.GET("/x", j.WrapCheckToken(), func(c *gin.Context) { c.JSON(http.StatusOK, resp.Resp{Code: 200, Msg: "success"}) })
		return r
	}
	doRequest := func(r *gin.Engine, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	t.Run("valid token", func(t *testing.T) {
		j, s, rdb, err := newTestJwt()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		defer rdb.Close()
		token := j.GenToken(context.Background(), "2021000001")
		if err := j.StoreInRedis(context.Background(), "2021000001", token); err != nil {
			t.Fatal(err)
		}
		w := doRequest(newRouter(j), token)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
	})

	t.Run("expired token", func(t *testing.T) {
		j, s, rdb, err := newTestJwt()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		defer rdb.Close()
		token := j.GenToken(context.Background(), "2021000001")
		if err := j.StoreInRedis(context.Background(), "2021000001", token); err != nil {
			t.Fatal(err)
		}
		if err := rdb.Del(context.Background(), "token:"+j.parseTokenId(token)).Err(); err != nil {
			t.Fatal(err)
		}
		w := doRequest(newRouter(j), token)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
		var body resp.Resp
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Code != errs.JWTExpired {
			t.Fatalf("code = %d, want %d", body.Code, errs.JWTExpired)
		}
	})

	t.Run("redis dependency failure", func(t *testing.T) {
		j, s, rdb, err := newTestJwt()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		token := j.GenToken(context.Background(), "2021000001")
		if err := j.StoreInRedis(context.Background(), "2021000001", token); err != nil {
			t.Fatal(err)
		}
		if err := rdb.Close(); err != nil {
			t.Fatal(err)
		}
		w := doRequest(newRouter(j), token)
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", w.Code)
		}
		var body resp.Resp
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.Code != errs.InternalError {
			t.Fatalf("code = %d, want %d", body.Code, errs.InternalError)
		}
	})
}

func TestWrapCheckTokenReturns401(t *testing.T) {
	gin.SetMode(gin.TestMode)
	j := &Jwt{cfg: &config.Conf{}}

	tests := []struct {
		name   string
		header string
		code   int
	}{
		{name: "缺少 token", header: "", code: errs.Unauthorized},
		{name: "无效 token", header: "Bearer not-a-jwt", code: errs.JWTInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := gin.New()
			r.GET("/x", j.WrapCheckToken(), func(c *gin.Context) { c.Status(http.StatusOK) })
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", w.Code)
			}
			var body resp.Resp
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Code != tt.code {
				t.Fatalf("code = %d, want %d", body.Code, tt.code)
			}
		})
	}
}
