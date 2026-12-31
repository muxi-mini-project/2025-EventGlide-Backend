package ginx

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v4"
	"github.com/raiki02/EG/api/resp"
	"github.com/raiki02/EG/internal/errs"
	"github.com/raiki02/EG/pkg/errorx"
)

type userClaims struct{}

var (
	UserClaimsKey userClaims
)

// HTTPStatusForError 把业务错误映射到语义化 HTTP 状态码，响应体仍保留业务码与文案。
func HTTPStatusForError(err error) int {
	var e *errorx.Error
	if errors.As(err, &e) {
		switch e.Code {
		case errs.InternalError,
			errs.ActivityCreateFailed,
			errs.PostCreateFailed,
			errs.FeedListFailed,
			errs.UploadFormFailed,
			errs.CreateFormFailed:
			return http.StatusInternalServerError
		case errs.Unauthorized, errs.JWTExpired, errs.JWTInvalid, errs.TokenExpired:
			return http.StatusUnauthorized
		case errs.Forbidden:
			return http.StatusForbidden
		case errs.NotFound:
			return http.StatusNotFound
		// 10429 为限流业务码（errs.RateLimited），映射为 429 便于客户端与网关识别。
		case errs.RateLimited:
			return http.StatusTooManyRequests
		default:
			return http.StatusBadRequest
		}
	}
	return http.StatusInternalServerError
}

func WrapRequest[request any](fn func(*gin.Context, request) (resp.Resp, error)) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		var (
			req request
			err error
		)

		if err = bind(ctx, &req); err != nil {
			ctx.AbortWithStatusJSON(http.StatusBadRequest, ReturnOnlyErrorResp(err))
			return
		}

		res, err := fn(ctx, req)
		if err != nil {
			ctx.AbortWithStatusJSON(HTTPStatusForError(err), ReturnOnlyErrorResp(err))
			return
		}

		ctx.JSON(res.Code, res)
	}
}

func WrapRequestWithClaims[request any](fn func(*gin.Context, request, jwt.RegisteredClaims) (resp.Resp, error)) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		var (
			req request
			err error
		)

		uk, ok := ctx.Get(UserClaimsKey)
		if !ok {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, ReturnOnlyErrorResp(errs.ErrUnauthorized))
			return
		}

		claim, ok := uk.(jwt.RegisteredClaims)
		if !ok {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, ReturnOnlyErrorResp(errs.ErrUnauthorized))
			return
		}

		if err = bind(ctx, &req); err != nil {
			ctx.AbortWithStatusJSON(http.StatusBadRequest, ReturnOnlyErrorResp(err))
			return
		}

		res, err := fn(ctx, req, claim)
		if err != nil {
			ctx.AbortWithStatusJSON(HTTPStatusForError(err), ReturnOnlyErrorResp(err))
			return
		}

		ctx.JSON(res.Code, res)
	}
}

func Wrap(fn func(*gin.Context) (resp.Resp, error)) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		res, err := fn(ctx)
		if err != nil {
			ctx.AbortWithStatusJSON(HTTPStatusForError(err), ReturnOnlyErrorResp(err))
			return
		}

		ctx.JSON(res.Code, res)
	}
}

func WrapWithClaims(fn func(*gin.Context, jwt.RegisteredClaims) (resp.Resp, error)) gin.HandlerFunc {
	return func(ctx *gin.Context) {
		uk, ok := ctx.Get(UserClaimsKey)
		if !ok {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, ReturnOnlyErrorResp(errs.ErrUnauthorized))
			return
		}

		claim, ok := uk.(jwt.RegisteredClaims)
		if !ok {
			ctx.AbortWithStatusJSON(http.StatusUnauthorized, ReturnOnlyErrorResp(errs.ErrUnauthorized))
			return
		}
		res, err := fn(ctx, claim)

		if err != nil {
			ctx.AbortWithStatusJSON(HTTPStatusForError(err), ReturnOnlyErrorResp(err))
			return
		}

		ctx.JSON(res.Code, res)
	}
}

func bind(ctx *gin.Context, req any) (err error) {
	if err = ctx.ShouldBindUri(req); err != nil {
		return paramInvalidError(err, "路径参数格式错误")
	}

	if ctx.Request.Method == http.MethodGet {
		if err = ctx.ShouldBindQuery(req); err != nil {
			return paramInvalidError(err, "查询参数格式错误")
		}
	} else {
		if ctx.Request.ContentLength > 0 {
			err = ctx.ShouldBind(req)
			if err != nil {
				return paramInvalidError(err, "请求体格式错误")
			}
		}
	}

	if err = validateRequest(req); err != nil {
		return paramInvalidError(err, "参数校验失败")
	}

	return nil
}

func ReturnError(err error) (resp.Resp, error) {
	var e *errorx.Error
	if errors.As(err, &e) {
		return resp.Resp{
			Code: e.Code,
			Msg:  e.Msg,
		}, err
	}
	return resp.Resp{
		Code: errs.InternalError,
		Msg:  "服务器错误",
	}, err
}

func ReturnOnlyErrorResp(err error) resp.Resp {
	var e *errorx.Error
	if errors.As(err, &e) {
		return resp.Resp{
			Code: e.Code,
			Msg:  e.Msg,
		}
	}
	return resp.Resp{
		Code: errs.InternalError,
		Msg:  "服务器错误",
	}
}

func ReturnSuccess(data any) (resp.Resp, error) {
	return resp.Resp{
		Code: 200,
		Msg:  "success",
		Data: data,
	}, nil
}
