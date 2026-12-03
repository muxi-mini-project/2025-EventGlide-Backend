package service

import (
	"context"

	"github.com/raiki02/EG/internal/errs"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/internal/repo"
	"github.com/raiki02/EG/pkg/logger"
	"go.uber.org/zap"
)

var _ PostServiceHdl = &PostService{}

type PostServiceHdl interface {
	GetAllPost(context.Context, int, int) (*model.PaginatedPosts, error)
	CreatePost(context.Context, *model.Post) error
	FindPostByName(context.Context, string, int, int) (*model.PaginatedPosts, error)
	DeletePost(context.Context, int64, string) error
	CreateDraft(context.Context, *model.PostDraft) error
	LoadDraft(context.Context, string) (model.PostDraft, error)
	FindPostByOwnerID(context.Context, string, string, int, int) (*model.PaginatedPosts, error)
	FindPostById(context.Context, int64, string) (model.Post, error)
	SetVisibility(context.Context, int64, string, string) error
	EnrichForSearcher(context.Context, []model.Post, string) []model.PostDetail
	EnrichOneForSearcher(context.Context, *model.Post, string) model.PostDetail
	AuthorBrief(context.Context, string) model.UserBrief
}

type PostService struct {
	pdh *repo.PostRepo
	ud  *repo.UserRepo
	id  *repo.InteractionRepo
	aud AuditorService
	l   *zap.Logger
}

func NewPostService(pdh *repo.PostRepo, ud *repo.UserRepo, id *repo.InteractionRepo, aud AuditorService, l *logger.LoggerSet) *PostService {
	return &PostService{
		pdh: pdh,
		ud:  ud,
		id:  id,
		aud: aud,
		l:   l.Post.Named("service"),
	}
}

func (ps *PostService) GetAllPost(c context.Context, page, limit int) (*model.PaginatedPosts, error) {
	posts, err := ps.pdh.GetAllPost(c, page, limit)
	if err != nil {
		ps.l.Error("Failed to get all posts", zap.Error(err))
		return nil, errs.ErrInternal.Wrap(err)
	}
	return posts, nil
}

// CreatePost 落库为审核中（is_checking=checking）；送审由后台 worker 异步完成，
// 请求内不做同步上传，创建接口不因审核服务慢而阻塞。可见性按 auditor.effect.post：
// 默认 fast 先发后审（审核中即对外可见），配成 slow 时审核通过前只有作者可见。
func (ps *PostService) CreatePost(c context.Context, post *model.Post) error {
	if err := ps.pdh.CreatePost(c, post); err != nil {
		ps.l.Error("Failed to create post", zap.Error(err), zap.Int64("id", post.Id))
		return errs.ErrPostCreateFailed.Wrap(err)
	}
	return nil
}

// RejectReasons 返回给定帖子中审核不通过者的驳回原因（post id -> reason）。
// 仅 is_checking='reject' 的帖子返回原因：平台在 pass 时也可能带 msg，不能当作驳回原因展示。
// 被驳回的帖子只对作者可见（见 PostDao.SetEffectForViewer），因此原因也只会到作者手里。
// 查询失败只记日志返回空，不阻断列表/详情。
func (ps *PostService) RejectReasons(c context.Context, posts ...model.Post) map[int64]string {
	ids := make([]int64, 0, len(posts))
	for _, post := range posts {
		if post.IsChecking == model.StanceReject {
			ids = append(ids, post.Id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	reasons, err := ps.aud.GetPostReasons(c, ids)
	if err != nil {
		ps.l.Error("Failed to get post reject reasons", zap.Error(err))
		return nil
	}
	return reasons
}

func (ps *PostService) FindPostByName(c context.Context, name string, page, limit int) (*model.PaginatedPosts, error) {
	posts, err := ps.pdh.FindPostByName(c, name, page, limit)
	if err != nil {
		ps.l.Error("Failed to find posts by name", zap.Error(err))
		return nil, errs.ErrInternal.Wrap(err)
	}
	return posts, nil
}

func (ps *PostService) DeletePost(c context.Context, id int64, studentID string) error {
	deleted, commentIDs, err := ps.pdh.DeletePost(c, &model.Post{
		Id:        id,
		StudentID: studentID,
	})
	if err != nil {
		ps.l.Error("Failed to delete post", zap.Error(err), zap.Int64("id", id))
		return errs.ErrInternal.Wrap(err)
	}
	if !deleted {
		return nil
	}
	// 帖子已删，清掉 Redis 里对应的点赞/收藏 Set 与计数 key。失败只告警，不回滚已提交的删除。
	if err := ps.id.DeletePostInteractionCache(c, id); err != nil {
		ps.l.Error("Failed to clear post interaction cache", zap.Error(err), zap.Int64("id", id))
	}
	if len(commentIDs) > 0 {
		if err := ps.id.DeleteCommentInteractionCache(c, commentIDs); err != nil {
			ps.l.Error("Failed to clear comment interaction cache", zap.Error(err), zap.Int64("id", id))
		}
	}
	return nil
}

func (ps *PostService) CreateDraft(c context.Context, draft *model.PostDraft) error {
	if err := ps.pdh.CreateDraft(c, draft); err != nil {
		ps.l.Error("Failed to create draft", zap.Error(err))
		return errs.ErrInternal.Wrap(err)
	}
	return nil
}

func (ps *PostService) LoadDraft(c context.Context, sid string) (model.PostDraft, error) {
	draft, err := ps.pdh.LoadDraft(c, sid)
	if err != nil {
		ps.l.Error("Failed to load draft", zap.Error(err), zap.String("sid", sid))
		return model.PostDraft{}, errs.ErrDraftNotFound.Wrap(err)
	}
	return draft, nil
}

func (ps *PostService) FindPostByOwnerID(c context.Context, studentID string, viewer string, page, limit int) (*model.PaginatedPosts, error) {
	posts, err := ps.pdh.FindPostByOwnerID(c, studentID, viewer, page, limit)
	if err != nil {
		ps.l.Error("Failed to find posts by owner id", zap.Error(err))
		return nil, errs.ErrInternal.Wrap(err)
	}
	return posts, nil
}

// FindPostById 取 viewer 有权查看的帖子详情；私密帖仅作者可见，其余按"帖子不存在"返回。
func (ps *PostService) FindPostById(c context.Context, id int64, viewer string) (model.Post, error) {
	post, err := ps.pdh.FindVisiblePostById(c, id, viewer)
	if err != nil {
		ps.l.Error("Failed to find post by id", zap.Error(err), zap.Int64("id", id))
		return model.Post{}, errs.ErrPostNotFound.Wrap(err)
	}
	return post, nil
}

// SetVisibility 设置本人帖子的可见性（public/private）。非作者或帖子不存在按"帖子不存在"处理，幂等。
func (ps *PostService) SetVisibility(c context.Context, id int64, studentID, visibility string) error {
	updated, err := ps.pdh.SetVisibility(c, id, studentID, visibility)
	if err != nil {
		ps.l.Error("Failed to set post visibility", zap.Error(err), zap.Int64("id", id))
		return errs.ErrInternal.Wrap(err)
	}
	if !updated {
		return errs.ErrPostNotFound
	}
	return nil
}

func (ps *PostService) EnrichForSearcher(c context.Context, posts []model.Post, viewerID string) []model.PostDetail {
	if len(posts) == 0 {
		return []model.PostDetail{}
	}

	studentIDs := make([]string, 0, len(posts)+1)
	studentIDs = append(studentIDs, viewerID)
	for _, post := range posts {
		studentIDs = append(studentIDs, post.StudentID)
	}
	usersMap, err := ps.ud.GetUsersByIDs(c, studentIDs)
	if err != nil {
		ps.l.Error("Failed to batch get users when enriching posts", zap.Error(err))
	}
	searcher := usersMap[viewerID]

	viewerUserId := int64(0)
	if searcher != nil {
		viewerUserId = int64(searcher.Id)
	}

	postIds := make([]int64, len(posts))
	for i := range posts {
		postIds[i] = posts[i].Id
	}
	// 批量查询互动状态（单次 Redis pipeline，避免 N+1）
	likedMap, collectedMap, err := ps.id.GetUserPostInteractionMaps(c, viewerUserId, postIds)
	if err != nil {
		ps.l.Error("Failed to batch get post interaction status", zap.Error(err))
		likedMap = make(map[int64]bool)
		collectedMap = make(map[int64]bool)
	}

	details := make([]model.PostDetail, 0, len(posts))
	for i := range posts {
		post := &posts[i]
		author := usersMap[post.StudentID]
		if author == nil {
			author = &model.User{}
		}
		details = append(details, model.PostDetail{
			Post: *post,
			Author: model.UserBrief{
				StudentID: author.StudentID,
				Name:      author.Name,
				Avatar:    author.Avatar,
				School:    author.School,
			},
			Images:    post.Images,
			IsLike:    likedMap[post.Id],
			IsCollect: collectedMap[post.Id],
		})
	}
	return details
}

// EnrichForSearcherWithStatuses 批量 enrich 并注入互动状态（避免 N+1）
func (ps *PostService) EnrichForSearcherWithStatuses(c context.Context, posts []model.Post, viewerID string, likedMap, collectedMap map[int64]bool) []model.PostDetail {
	studentIDs := make([]string, 0, len(posts)+1)
	studentIDs = append(studentIDs, viewerID)
	for _, post := range posts {
		studentIDs = append(studentIDs, post.StudentID)
	}
	usersMap, err := ps.ud.GetUsersByIDs(c, studentIDs)
	if err != nil {
		ps.l.Error("Failed to batch get users when enriching posts", zap.Error(err))
	}

	details := make([]model.PostDetail, 0, len(posts))
	for i := range posts {
		post := &posts[i]
		author := usersMap[post.StudentID]
		if author == nil {
			author = &model.User{}
		}
		details = append(details, model.PostDetail{
			Post: *post,
			Author: model.UserBrief{
				StudentID: author.StudentID,
				Name:      author.Name,
				Avatar:    author.Avatar,
				School:    author.School,
			},
			Images:    post.Images,
			IsLike:    likedMap[post.Id],
			IsCollect: collectedMap[post.Id],
		})
	}
	return details
}

func (ps *PostService) EnrichOneForSearcher(c context.Context, post *model.Post, viewerID string) model.PostDetail {
	return ps.enrichOne(c, post, viewerID)
}

func (ps *PostService) AuthorBrief(c context.Context, studentID string) model.UserBrief {
	usersMap, err := ps.ud.GetUsersByIDs(c, []string{studentID})
	if err != nil {
		ps.l.Error("Failed to get user when building author brief", zap.Error(err), zap.String("studentID", studentID))
	}
	if len(usersMap) == 0 {
		return model.UserBrief{}
	}
	user := usersMap[studentID]
	if user == nil {
		return model.UserBrief{}
	}
	return model.UserBrief{
		StudentID: user.StudentID,
		Name:      user.Name,
		Avatar:    user.Avatar,
		School:    user.School,
	}
}

func (ps *PostService) enrichOne(c context.Context, post *model.Post, viewerID string) model.PostDetail {
	usersMap, err := ps.ud.GetUsersByIDs(c, []string{viewerID, post.StudentID})
	if err != nil {
		ps.l.Error("Failed to batch get users when enriching post", zap.Error(err))
	}
	searcher := usersMap[viewerID]
	author := usersMap[post.StudentID]
	if searcher == nil {
		searcher = &model.User{}
	}
	if author == nil {
		author = &model.User{}
	}

	viewerUserId := int64(searcher.Id)

	return model.PostDetail{
		Post: *post,
		Author: model.UserBrief{
			StudentID: author.StudentID,
			Name:      author.Name,
			Avatar:    author.Avatar,
			School:    author.School,
		},
		Images:    post.Images,
		IsLike:    ps.id.IsUserLikedPost(c, viewerUserId, post.Id),
		IsCollect: ps.id.IsUserCollectedPost(c, viewerUserId, post.Id),
	}
}
