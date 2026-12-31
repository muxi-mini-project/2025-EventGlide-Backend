package handler

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v4"
	"github.com/raiki02/EG/api/req"
	"github.com/raiki02/EG/api/resp"
	"github.com/raiki02/EG/internal/converter"
	"github.com/raiki02/EG/internal/errs"
	"github.com/raiki02/EG/internal/middleware"
	"github.com/raiki02/EG/internal/service"
	"github.com/raiki02/EG/pkg/ginx"
	"github.com/raiki02/EG/pkg/logger"
	"github.com/raiki02/EG/pkg/utils"
	"go.uber.org/zap"
)

type UserHandler struct {
	us *service.UserService
	rl *middleware.RateLimiter
	l  *zap.Logger
}

func NewUserHandler(e *gin.Engine, us *service.UserService, j *middleware.Jwt, rl *middleware.RateLimiter, l *logger.LoggerSet) *UserHandler {
	u := &UserHandler{
		us: us,
		rl: rl,
		l:  l.User.Named("handler"),
	}
	u.RegisterUserHandlers(e, j.WrapCheckToken())

	return u
}

type rateCheck struct {
	key    string
	limit  int
	window time.Duration
}

func (uh *UserHandler) enforceRateLimits(ctx *gin.Context, checks ...rateCheck) error {
	for _, c := range checks {
		if !uh.rl.Allow(ctx.Request.Context(), c.key, c.limit, c.window) {
			return errs.ErrRateLimited
		}
	}
	return nil
}

// 始终按调用者限流；只有部署验证了真实客户端 IP，才启用共享 IP 维度。
func (uh *UserHandler) enforceSubjectRateLimits(ctx *gin.Context, subject, ip rateCheck) error {
	if uh.rl.ShouldLimitClientIP(ctx.ClientIP()) {
		return uh.enforceRateLimits(ctx, subject, ip)
	}
	return uh.enforceRateLimits(ctx, subject)
}

func (uh *UserHandler) RegisterUserHandlers(e *gin.Engine, handlerFunc gin.HandlerFunc) {
	user := e.Group("/user")
	{
		user.POST("/login", ginx.WrapRequest(uh.Login))

		user.Use(handlerFunc)
		{
			user.POST("/logout", ginx.Wrap(uh.Logout))
			user.GET("/token/qiniu", ginx.WrapWithClaims(uh.GenQiniuToken))
			user.GET("/info/:id", ginx.WrapRequestWithClaims(uh.GetUserInfo))
			user.POST("/avatar", ginx.WrapRequestWithClaims(uh.UpdateAvatar))
			user.POST("/username", ginx.WrapRequestWithClaims(uh.UpdateUsername))
			user.POST("/search/act", ginx.WrapRequestWithClaims(uh.SearchUserAct))
			user.POST("/search/post", ginx.WrapRequestWithClaims(uh.SearchUserPost))
			user.POST("/collect/act", ginx.WrapRequestWithClaims(uh.LoadCollectAct))
			user.POST("/collect/post", ginx.WrapRequestWithClaims(uh.LoadCollectPost))
			user.POST("/like/act", ginx.WrapRequestWithClaims(uh.LoadLikeAct))
			user.POST("/like/post", ginx.WrapRequestWithClaims(uh.LoadLikePost))
			user.GET("/checking", ginx.WrapWithClaims(uh.Checking))
			user.POST("/verify", ginx.WrapRequestWithClaims(uh.VerifyUser))
		}
	}
}

// Login
// @Tags User
// @Summary 登录
// @Produce json
// @Param user body req.LoginReq true "登录请求"
// @Success 200 {object} resp.Resp{data=resp.LoginResp}
// @Router /user/login [post]
func (uh *UserHandler) Login(ctx *gin.Context, req_ req.LoginReq) (resp.Resp, error) {
	// 所有额度均在认证前原子预占，不允许并发请求越过学号上限。
	allowed, err := uh.rl.ReserveLogin(ctx.Request.Context(), ctx.ClientIP(), req_.StudentID)
	if err != nil {
		return ginx.ReturnError(errs.ErrInternal.Wrap(err))
	}
	if !allowed {
		return ginx.ReturnError(errs.ErrRateLimited)
	}
	user, token, err := uh.us.Login(ctx, req_.StudentID, req_.Password)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(converter.ToLoginResp(user, token))
}

// Logout
// @Tags User
// @Summary 登出
// @Produce json
// @Param Authorization header string true "token"
// @Success 200 {object} resp.Resp
// @Router /user/logout [post]
func (uh *UserHandler) Logout(ctx *gin.Context) (resp.Resp, error) {
	token := ctx.GetHeader("Authorization")
	if err := uh.us.Logout(ctx, token); err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(nil)
}

// GetUserInfo
// @Tags User
// @Summary 获取用户信息
// @Produce json
// @Param Authorization header string true "token"
// @Param id path string true "用户id"
// @Success 200 {object} resp.Resp{data=resp.UserInfoResp}
// @Router /user/info/{id} [get]
func (uh *UserHandler) GetUserInfo(ctx *gin.Context, req_ req.GetUserInfoReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	if err := uh.enforceSubjectRateLimits(ctx,
		rateCheck{"userinfo:sub:" + claims.Subject, 300, time.Hour},
		rateCheck{"userinfo:ip:" + ctx.ClientIP(), 120, time.Minute},
	); err != nil {
		return ginx.ReturnError(err)
	}
	user, err := uh.us.GetUserInfo(ctx, req_.Id)
	if err != nil {
		return ginx.ReturnError(err)
	}
	info := converter.ToUserInfoResp(user)
	return ginx.ReturnSuccess(maskUserInfo(info, claims.Subject == req_.Id))
}

// maskUserInfo 仅本人可见完整信息（含学院、学校、内部 id），他人只能看到昵称与头像。
func maskUserInfo(info resp.UserInfoResp, self bool) resp.UserInfoResp {
	if self {
		return info
	}
	return resp.UserInfoResp{
		Username: info.Username,
		Avatar:   info.Avatar,
	}
}

// UpdateAvatar
// @Tags User
// @Summary 更新头像
// @Description not finished
// @Produce json
// @Param Authorization header string true "token"
// @Param userAvatarReq body req.UserAvatarReq true "用户头像更改"
// @Success 200 {object} resp.Resp
// @Router /user/avatar [post]
func (uh *UserHandler) UpdateAvatar(ctx *gin.Context, req_ req.UserAvatarReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	if err := uh.us.UpdateAvatar(ctx, req_, claims.Subject); err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(nil)
}

// UpdateUsername
// @Tags User
// @Summary 更新用户名
// @Produce json
// @Param Authorization header string true "token"
// @Param unr body req.UpdateNameReq true "更新用户名"
// @Success 200 {object} resp.Resp
// @Router /user/username [post]
func (uh *UserHandler) UpdateUsername(ctx *gin.Context, req_ req.UpdateNameReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	if err := uh.us.UpdateUsername(ctx, claims.Subject, req_.Name); err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(nil)
}

// SearchUserAct
// @Tags User
// @Summary 搜索用户活动
// @Produce json
// @Param Authorization header string true "token"
// @Param ureq body req.UserSearchReq true "搜索请求"
// @Success 200 {object} resp.Resp{data=[]resp.ListActivitiesResp}
// @Router /user/search/act [post]
func (uh *UserHandler) SearchUserAct(ctx *gin.Context, req_ req.UserSearchReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	details, err := uh.us.SearchUserAct(ctx, claims.Subject, req_.Keyword, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(converter.ToListActivitiesResp(details))
}

// SearchUserPost
// @Tags User
// @Summary 搜索用户帖子
// @Produce json
// @Param Authorization header string true "token"
// @Param ureq body req.UserSearchReq true "搜索请求"
// @Success 200 {object} resp.Resp{data=resp.PaginatedListPostsResp}
// @Router /user/search/post [post]
func (uh *UserHandler) SearchUserPost(ctx *gin.Context, req_ req.UserSearchReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	details, err := uh.us.SearchUserPost(ctx, claims.Subject, req_.Keyword, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(converter.ToListPostsResp(details))
}

// GenQiniuToken
// @Tags User
// @Summary 获取七牛云token
// @Produce json
// @Param Authorization header string true "token"
// @Success 200 {object} resp.Resp{data=resp.ImgBedResp}
// @Router /user/token/qiniu [get]
func (uh *UserHandler) GenQiniuToken(ctx *gin.Context, claims jwt.RegisteredClaims) (resp.Resp, error) {
	token, domain := uh.us.GenQINIUToken(ctx, claims.Subject)
	return ginx.ReturnSuccess(converter.ToImgBedResp(token, domain))
}

// LoadCollectAct
// @Tags User
// @Summary 加载活动收藏
// @Produce json
// @Param Authorization header string true "token"
// @Param cr body req.UserSearchReq true "加载收藏请求"
// @Success 200 {object} resp.Resp{data=[]resp.ListActivitiesResp}
// @Router /user/collect/act [post]
func (uh *UserHandler) LoadCollectAct(ctx *gin.Context, req_ req.UserSearchReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	result, err := uh.us.LoadCollectAct(ctx, claims.Subject, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	details := uh.us.EnrichActivitiesForResponse(ctx, result.Acts, claims.Subject)
	return ginx.ReturnSuccess(converter.ToPaginatedListActivitiesResp(result.Total, result.Page, result.Limit, details))
}

// LoadCollectPost
// @Tags User
// @Summary 加载帖子收藏
// @Produce json
// @Param Authorization header string true "token"
// @Param cr body req.UserSearchReq true "加载收藏请求"
// @Success 200 {object} resp.Resp{data=resp.PaginatedListPostsResp}
// @Router /user/collect/post [post]
func (uh *UserHandler) LoadCollectPost(ctx *gin.Context, req_ req.UserSearchReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	result, err := uh.us.LoadCollectPost(ctx, claims.Subject, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	details := uh.us.EnrichPostsForResponse(ctx, result.Posts, claims.Subject)
	return ginx.ReturnSuccess(converter.ToPaginatedListPostsResp(result.Total, result.Page, result.Limit, details))
}

// LoadLikePost
// @Tags User
// @Summary 加载点赞过的帖子
// @Produce json
// @Param Authorization header string true "token"
// @Param cr body req.UserSearchReq true "点赞请求"
// @Success 200 {object} resp.Resp{data=resp.PaginatedListPostsResp}
// @Router /user/like/post [post]
func (uh *UserHandler) LoadLikePost(ctx *gin.Context, req_ req.UserSearchReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	result, err := uh.us.LoadLikePost(ctx, claims.Subject, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	details := uh.us.EnrichPostsForResponse(ctx, result.Posts, claims.Subject)
	return ginx.ReturnSuccess(converter.ToPaginatedListPostsResp(result.Total, result.Page, result.Limit, details))
}

// LoadLikeAct
// @Tags User
// @Summary 加载点赞过的活动
// @Produce json
// @Param Authorization header string true "token"
// @Param cr body req.UserSearchReq true "点赞请求"
// @Success 200 {object} resp.Resp{data=resp.PaginatedListActivitiesResp}
// @Router /user/like/act [post]
func (uh *UserHandler) LoadLikeAct(ctx *gin.Context, req_ req.UserSearchReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	result, err := uh.us.LoadLikeAct(ctx, claims.Subject, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	details := uh.us.EnrichActivitiesForResponse(ctx, result.Acts, claims.Subject)
	return ginx.ReturnSuccess(converter.ToPaginatedListActivitiesResp(result.Total, result.Page, result.Limit, details))
}

// Checking
// @Tags User
// @Summary 获取用户处于审核状态中的活动和帖子
// @Description 已过期的活动不再返回：end_time <= now 的活动不会再送审、也不会有审核结论。
// @Produce json
// @Param Authorization header string true "token"
// @Success 200 {object} resp.Resp{data=resp.CheckingResp}
// @Router /user/checking [get]
func (uh *UserHandler) Checking(ctx *gin.Context, claims jwt.RegisteredClaims) (resp.Resp, error) {
	acts, posts, err := uh.us.GetChecking(ctx, claims.Subject)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(converter.ToCheckingResp(acts, posts))
}

// VerifyUser
// @Tags User
// @Summary 验证用户是否存在以及姓名学号是否匹配
// @Produce json
// @Param req body req.VerifyUserReq true "验证请求"
// @Success 200 {object} resp.Resp{data=resp.VerifyUserResp}
// @Router /user/verify [post]
func (uh *UserHandler) VerifyUser(ctx *gin.Context, req_ req.VerifyUserReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	// 按调用者而不是被查学号限流，避免任意登录用户用错名打满他人额度。
	if err := uh.enforceSubjectRateLimits(ctx,
		rateCheck{"verify:sub:" + claims.Subject, 20, 24 * time.Hour},
		rateCheck{"verify:ip:" + ctx.ClientIP(), 60, time.Minute},
	); err != nil {
		return ginx.ReturnError(err)
	}
	valid, err := uh.us.VerifyUser(ctx, req_.StudentID, req_.RealName)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(resp.VerifyUserResp{Valid: valid})
}
