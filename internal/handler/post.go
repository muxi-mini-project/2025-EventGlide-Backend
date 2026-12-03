package handler

import (
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v4"
	"github.com/raiki02/EG/api/req"
	"github.com/raiki02/EG/api/resp"
	"github.com/raiki02/EG/internal/converter"
	"github.com/raiki02/EG/internal/middleware"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/internal/service"
	"github.com/raiki02/EG/pkg/ginx"
	"github.com/raiki02/EG/pkg/logger"
	"github.com/raiki02/EG/pkg/utils"
	"go.uber.org/zap"
)

type PostHandler struct {
	ps *service.PostService
	l  *zap.Logger
}

func NewPostHandler(e *gin.Engine, ps *service.PostService, j *middleware.Jwt, l *logger.LoggerSet) *PostHandler {
	p := &PostHandler{
		ps: ps,
		l:  l.Post.Named("handler"),
	}
	p.RegisterPostHandlers(e, j.WrapCheckToken())

	return p
}

func (ph *PostHandler) RegisterPostHandlers(e *gin.Engine, handlerFunc gin.HandlerFunc) {
	post := e.Group("/post")
	post.Use(handlerFunc)
	{
		post.POST("/all", ginx.WrapRequestWithClaims(ph.GetAllPost))
		post.POST("/create", ginx.WrapRequestWithClaims(ph.CreatePost))
		post.POST("/find", ginx.WrapRequestWithClaims(ph.FindPostByName))
		post.POST("/draft", ginx.WrapRequestWithClaims(ph.CreateDraft))
		post.POST("/delete", ginx.WrapRequestWithClaims(ph.DeletePost))
		post.GET("/load", ginx.WrapWithClaims(ph.LoadDraft))
		post.POST("/own", ginx.WrapRequestWithClaims(ph.FindPostByOwnerID))
		post.POST("/student/:studentId", ginx.WrapRequestWithClaims(ph.FindPostByStudentID))
		post.PATCH("/:id/visibility", ginx.WrapRequestWithClaims(ph.SetVisibility))
		post.GET("/:id", ginx.WrapRequestWithClaims(ph.FindPostById))
	}
}

// GetAllPost
// @Tags Post
// @Summary 获取所有帖子
// @Produce json
// @Param Authorization header string true "token"
// @Param req body req.ListAllPostsReq true "分页请求"
// @Success 200 {object} resp.Resp{data=resp.PaginatedListPostsResp}
// @Router /post/all [post]
func (ph *PostHandler) GetAllPost(ctx *gin.Context, req_ req.ListAllPostsReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	paginated, err := ph.ps.GetAllPost(ctx, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(ph.postsResp(ctx, paginated, claims.Subject))
}

// CreatePost
// @Tags Post
// @Summary 创建帖子
// @Produce json
// @Accept json
// @Param Authorization header string true "token"
// @Param post body req.CreatePostReq true "帖子"
// @Success 200 {object} resp.Resp{}
// @Router /post/create [post]
func (ph *PostHandler) CreatePost(ctx *gin.Context, req_ req.CreatePostReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	post := converter.CreatePostFromReq(&req_, claims.Subject)
	if err := ph.ps.CreatePost(ctx, post); err != nil {
		return ginx.ReturnError(err)
	}
	// 直接用落库的实体构造响应：帖子在 slow 模式下新建即为审核中，按详情查询会因审核
	// 不可见被当成"帖子不存在"，把成功的创建变成 404。
	detail := ph.ps.EnrichOneForSearcher(ctx, post, claims.Subject)
	return ginx.ReturnSuccess(converter.ToCreatePostResp(detail))
}

// FindPostByName
// @Tags Post
// @Summary 通过帖子名查找帖子
// @Produce json
// @Param Authorization header string true "token"
// @Param req body req.FindPostReq true "帖子名"
// @Success 200 {object} resp.Resp{data=resp.PaginatedListPostsResp}
// @Router /post/find [post]
func (ph *PostHandler) FindPostByName(ctx *gin.Context, req_ req.FindPostReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	paginated, err := ph.ps.FindPostByName(ctx, req_.Name, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(ph.postsResp(ctx, paginated, claims.Subject))
}

// DeletePost
// @Tags Post
// @Summary 删除帖子
// @Produce json
// @Accept json
// @Param Authorization header string true "token"
// @Param post body req.DeletePostReq true "帖子"
// @Success 200 {object} resp.Resp
// @Router /post/delete [post]
func (ph *PostHandler) DeletePost(ctx *gin.Context, req_ req.DeletePostReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	if err := ph.ps.DeletePost(ctx, int64(req_.TargetID), claims.Subject); err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(nil)
}

// CreateDraft
// @Tags Post
// @Summary 创建草稿
// @Produce json
// @Accept json
// @Param Authorization header string true "token"
// @Param post body req.CreatePostDraftReq true "草稿"
// @Success 200 {object} resp.Resp{data=req.CreatePostReq}
// @Router /post/draft [post]
func (ph *PostHandler) CreateDraft(ctx *gin.Context, req_ req.CreatePostReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	draft := converter.CreatePostDraftFromReq(&req_, claims.Subject)
	if err := ph.ps.CreateDraft(ctx, draft); err != nil {
		return ginx.ReturnError(err)
	}
	author := ph.ps.AuthorBrief(ctx, draft.StudentID)
	return ginx.ReturnSuccess(converter.ToCreatePostRespFromDraft(*draft, author))
}

// LoadDraft
// @Tags Post
// @Summary 加载草稿
// @Produce json
// @Accept json
// @Param Authorization header string true "token"
// @Success 200 {object} resp.Resp{data=resp.LoadPostDraftResp}
// @Router /post/load [get]
func (ph *PostHandler) LoadDraft(ctx *gin.Context, claims jwt.RegisteredClaims) (resp.Resp, error) {
	draft, err := ph.ps.LoadDraft(ctx, claims.Subject)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(converter.ToLoadPostDraftResp(draft))
}

// FindPostByOwnerID
// @Tags Post
// @Summary 通过用户ID查找帖子
// @Produce json
// @Accept json
// @Param Authorization header string true "token"
// @Param req body req.FindPostByOwnerIDReq true "分页请求"
// @Success 200 {object} resp.Resp{data=resp.PaginatedListPostsResp}
// @Router /post/own [post]
func (ph *PostHandler) FindPostByOwnerID(ctx *gin.Context, req_ req.FindPostByOwnerIDReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	paginated, err := ph.ps.FindPostByOwnerID(ctx, claims.Subject, claims.Subject, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(ph.postsResp(ctx, paginated, claims.Subject))
}

// FindPostByStudentID
// @Tags Post
// @Summary 通过学号获取帖子
// @Produce json
// @Accept json
// @Param Authorization header string true "token"
// @Param studentId path string true "学号"
// @Param req body req.FindPostByStudentIDReq true "分页请求"
// @Success 200 {object} resp.Resp{data=resp.PaginatedListPostsResp}
// @Router /post/student/{studentId} [post]
func (ph *PostHandler) FindPostByStudentID(ctx *gin.Context, req_ req.FindPostByStudentIDReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	req_.Page, req_.Limit = utils.IndexValid(req_.Page, req_.Limit)
	paginated, err := ph.ps.FindPostByOwnerID(ctx, req_.StudentID, claims.Subject, req_.Page, req_.Limit)
	if err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(ph.postsResp(ctx, paginated, claims.Subject))
}

// FindPostById
// @Tags Post
// @Summary 通过bid返回帖子详情
// @Produce json
// @Param Authorization header string true "token"
// @Success 200 {object} resp.Resp{data=resp.ListPostsResp}
// @Router /post/{id} [get]
func (ph *PostHandler) FindPostById(ctx *gin.Context, req_ req.FindPostByIdReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	post, err := ph.ps.FindPostById(ctx, int64(req_.Id), claims.Subject)
	if err != nil {
		return ginx.ReturnError(err)
	}
	details := ph.ps.EnrichOneForSearcher(ctx, &post, claims.Subject)
	res := converter.ToListPostResp(details)
	res.RejectReason = ph.ps.RejectReasons(ctx, post)[post.Id]
	return ginx.ReturnSuccess(res)
}

// SetVisibility
// @Tags Post
// @Summary 设置帖子可见性（公开/私密），仅作者可操作
// @Produce json
// @Accept json
// @Param Authorization header string true "token"
// @Param id path string true "帖子id"
// @Param req body req.SetPostVisibilityReq true "可见性"
// @Success 200 {object} resp.Resp
// @Router /post/{id}/visibility [patch]
func (ph *PostHandler) SetVisibility(ctx *gin.Context, req_ req.SetPostVisibilityReq, claims jwt.RegisteredClaims) (resp.Resp, error) {
	if err := ph.ps.SetVisibility(ctx, int64(req_.Id), claims.Subject, req_.Visibility); err != nil {
		return ginx.ReturnError(err)
	}
	return ginx.ReturnSuccess(nil)
}

// postsResp 构建帖子列表响应，并补上驳回原因。
// 被驳回的帖子只对作者可见（PostDao.SetEffectForViewer），所以原因天然只到作者手里；
// 公共列表里不存在驳回帖，这一步是空操作。
func (ph *PostHandler) postsResp(ctx *gin.Context, paginated *model.PaginatedPosts, viewer string) resp.PaginatedListPostsResp {
	details := ph.ps.EnrichForSearcher(ctx, paginated.Posts, viewer)
	res := converter.ToPaginatedListPostsResp(paginated.Total, paginated.Page, paginated.Limit, details)
	reasons := ph.ps.RejectReasons(ctx, paginated.Posts...)
	if len(reasons) == 0 {
		return res
	}
	byID := make(map[int64]model.Post, len(paginated.Posts))
	for _, post := range paginated.Posts {
		byID[post.Id] = post
	}
	// 按 id 对齐而不是按下标：Enrich 将来若有过滤，原因也不会补到别的帖子上。
	for i := range res.Details {
		if post, ok := byID[int64(res.Details[i].Id)]; ok {
			res.Details[i].RejectReason = reasons[post.Id]
		}
	}
	return res
}
