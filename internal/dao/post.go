package dao

import (
	"context"
	"errors"
	"fmt"

	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/pkg/logger"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

type PostDaoHdl interface {
	GetAllPost(ctx context.Context, page, limit int) (*model.PaginatedPosts, error)
	CreatePost(ctx context.Context, tx *gorm.DB, post *model.Post) error
	DeleteDraftByStudent(ctx context.Context, tx *gorm.DB, sid string) error
	FindPostByName(ctx context.Context, name string, page, limit int) (*model.PaginatedPosts, error)
	DeletePost(ctx context.Context, post *model.Post) (bool, []int64, error)
	FindPostByUser(ctx context.Context, sid string, keyword string, page, limit int) (*model.PaginatedPosts, error)
	CreateDraft(ctx context.Context, tx *gorm.DB, draft *model.PostDraft) error
	LoadDraft(ctx context.Context, sid string) (model.PostDraft, error)
	FindPostByOwnerID(ctx context.Context, id string, viewer string, page, limit int) (*model.PaginatedPosts, error)
	FindPostById(ctx context.Context, id int64) (model.Post, error)
	FindVisiblePostById(ctx context.Context, id int64, viewer string) (model.Post, error)
	FindPostsByIds(ctx context.Context, ids []int64, viewer string) ([]model.Post, error)
	IsPostVisibleTo(ctx context.Context, id int64, viewer string) (bool, error)
	SetVisibility(ctx context.Context, id int64, studentID, visibility string) (bool, error)
	FindPendingAuditorPosts(ctx context.Context) ([]model.Post, error)
}

type PostDao struct {
	db     *gorm.DB
	effect string
	l      *zap.Logger
}

func NewPostDao(db *gorm.DB, cfg *config.Conf, l *logger.LoggerSet) *PostDao {
	return &PostDao{
		db:     db,
		effect: cfg.Auditor.PostMode(),
		l:      l.Post.Named("dao"),
	}
}

func (pd *PostDao) DB() *gorm.DB {
	return pd.db
}

func (pd *PostDao) GetAllPost(ctx context.Context, page, limit int) (*model.PaginatedPosts, error) {
	var posts []model.Post
	var total int64
	offset := (page - 1) * limit

	err := pd.db.WithContext(ctx).Scopes(pd.SetEffect(), pd.PublicOnly()).Preload("Images").Order("created_at DESC").Limit(limit).Offset(offset).Find(&posts).Error
	if err != nil {
		return nil, err
	}
	err = pd.db.WithContext(ctx).Scopes(pd.SetEffect(), pd.PublicOnly()).Model(&model.Post{}).Count(&total).Error
	if err != nil {
		return nil, err
	}
	return &model.PaginatedPosts{
		Total: total,
		Page:  page,
		Limit: limit,
		Posts: posts,
	}, nil
}

func (pd *PostDao) CreatePost(ctx context.Context, tx *gorm.DB, post *model.Post) error {
	return tx.WithContext(ctx).Create(post).Error
}

func (pd *PostDao) DeleteDraftByStudent(ctx context.Context, tx *gorm.DB, sid string) error {
	var ids []int64
	if err := tx.WithContext(ctx).Model(&model.PostDraft{}).Where("student_id = ?", sid).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if err := deleteImagesByOwner(ctx, tx, "post_draft", ids); err != nil {
		return err
	}
	return tx.WithContext(ctx).Where("student_id = ?", sid).Delete(&model.PostDraft{}).Error
}

func (pd *PostDao) FindPostByName(ctx context.Context, name string, page, limit int) (*model.PaginatedPosts, error) {
	var posts []model.Post
	var total int64
	offset := (page - 1) * limit

	err := pd.db.WithContext(ctx).Scopes(pd.SetEffect(), pd.PublicOnly()).Preload("Images").Where("title like ?", fmt.Sprintf("%%%s%%", name)).Order("created_at DESC").Limit(limit).Offset(offset).Find(&posts).Error
	if err != nil {
		return nil, err
	}
	err = pd.db.WithContext(ctx).Scopes(pd.SetEffect(), pd.PublicOnly()).Where("title like ?", fmt.Sprintf("%%%s%%", name)).Model(&model.Post{}).Count(&total).Error
	if err != nil {
		return nil, err
	}
	return &model.PaginatedPosts{
		Total: total,
		Page:  page,
		Limit: limit,
		Posts: posts,
	}, nil
}

// DeletePost 删除本人帖子并级联清理评论、评论互动、帖子互动与图片，返回是否确实删除
// 以及被删评论的 id（供上层清理评论的 Redis 点赞缓存）。
// 未命中（帖子不存在或非本人）时不触碰任何从属数据，交由上层做幂等处理。
func (pd *PostDao) DeletePost(ctx context.Context, post *model.Post) (bool, []int64, error) {
	var deleted bool
	var commentIDs []int64
	err := pd.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Where("id = ? and student_id = ?", post.Id, post.StudentID).Delete(&model.Post{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		deleted = true
		ids, err := pd.deletePostComments(ctx, tx, post.Id)
		if err != nil {
			return err
		}
		commentIDs = ids
		if err := tx.WithContext(ctx).Where("post_id = ?", post.Id).Delete(&model.UserPostInteraction{}).Error; err != nil {
			return err
		}
		return deleteImagesByOwner(ctx, tx, "post", []int64{post.Id})
	})
	return deleted, commentIDs, err
}

// deletePostComments 删除帖子下的全部评论（一级与回复，按 root_object_id/root_object_type 归属）
// 及其评论互动，返回被删评论 id。评论无外键且为硬删，不级联清会残留孤儿行与悬空点赞。
func (pd *PostDao) deletePostComments(ctx context.Context, tx *gorm.DB, postId int64) ([]int64, error) {
	var ids []int64
	if err := tx.WithContext(ctx).Model(&model.Comment{}).
		Where("root_object_id = ? AND root_object_type = ?", postId, model.SubjectPost).
		Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		if err := tx.WithContext(ctx).Where("comment_id IN ?", ids).Delete(&model.UserCommentInteraction{}).Error; err != nil {
			return nil, err
		}
	}
	if err := tx.WithContext(ctx).
		Where("root_object_id = ? AND root_object_type = ?", postId, model.SubjectPost).
		Delete(&model.Comment{}).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

func (pd *PostDao) FindPostByUser(ctx context.Context, sid string, keyword string, page, limit int) (*model.PaginatedPosts, error) {
	var posts []model.Post
	var total int64
	offset := (page - 1) * limit

	// 用户内搜索查的是本人的帖子（调用方传的就是当前登录用户），故走本人豁免口径，
	// 与个人主页一致：自己的审核中/被驳回帖子同样能搜到。
	var err error
	if keyword == "" {
		err = pd.db.WithContext(ctx).Scopes(pd.SetEffectForViewer(sid)).Preload("Images").Where("student_id = ?", sid).Order("created_at DESC").Limit(limit).Offset(offset).Find(&posts).Error
		if err != nil {
			return nil, err
		}
		err = pd.db.WithContext(ctx).Scopes(pd.SetEffectForViewer(sid)).Where("student_id = ?", sid).Model(&model.Post{}).Count(&total).Error
		if err != nil {
			return nil, err
		}
	} else {
		err = pd.db.WithContext(ctx).Scopes(pd.SetEffectForViewer(sid)).Preload("Images").Where("student_id = ? and title like ?", sid, fmt.Sprintf("%%%s%%", keyword)).Order("created_at DESC").Limit(limit).Offset(offset).Find(&posts).Error
		if err != nil {
			return nil, err
		}
		err = pd.db.WithContext(ctx).Scopes(pd.SetEffectForViewer(sid)).Where("student_id = ? and title like ?", sid, fmt.Sprintf("%%%s%%", keyword)).Model(&model.Post{}).Count(&total).Error
		if err != nil {
			return nil, err
		}
	}
	return &model.PaginatedPosts{
		Total: total,
		Page:  page,
		Limit: limit,
		Posts: posts,
	}, nil
}

func (pd *PostDao) CreateDraft(ctx context.Context, tx *gorm.DB, draft *model.PostDraft) error {
	return tx.WithContext(ctx).Create(draft).Error
}

func (pd *PostDao) LoadDraft(ctx context.Context, sid string) (model.PostDraft, error) {
	var draft model.PostDraft
	err := pd.db.WithContext(ctx).Preload("Images").Where("student_id = ?", sid).First(&draft).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return model.PostDraft{}, nil
		}
		return model.PostDraft{}, err
	}
	return draft, nil
}

// FindPostByOwnerID 返回 id 用户主页的帖子。viewer 为当前查看者：
// 查自己（id==viewer）时含私密帖；查他人时仅返回对方的公开帖。
func (pd *PostDao) FindPostByOwnerID(ctx context.Context, id string, viewer string, page, limit int) (*model.PaginatedPosts, error) {
	var posts []model.Post
	var total int64
	offset := (page - 1) * limit

	err := pd.db.WithContext(ctx).Scopes(pd.SetEffectForViewer(viewer), pd.VisibleTo(viewer)).Preload("Images").Where("student_id = ?", id).Order("created_at DESC").Limit(limit).Offset(offset).Find(&posts).Error
	if err != nil {
		return nil, err
	}
	err = pd.db.WithContext(ctx).Scopes(pd.SetEffectForViewer(viewer), pd.VisibleTo(viewer)).Where("student_id = ?", id).Model(&model.Post{}).Count(&total).Error
	if err != nil {
		return nil, err
	}
	return &model.PaginatedPosts{
		Total: total,
		Page:  page,
		Limit: limit,
		Posts: posts,
	}, nil
}

// FindPendingAuditorPosts 捞出待送审的帖子：仍为 checking 且尚无已推送的审核表单。
// 帖子在审核回调前一直保持 checking，直接按状态扫会把已推送的帖子也捞回来
// （每 tick 重复查询、并为其预加载图片），故用 NOT EXISTS 排除已推送表单
// （auditor_form 的 (activity_id, subject) 唯一索引可命中）。
func (pd *PostDao) FindPendingAuditorPosts(c context.Context) ([]model.Post, error) {
	var posts []model.Post
	err := pd.db.WithContext(c).
		Where("is_checking = ?", "checking").
		Where("NOT EXISTS (SELECT 1 FROM auditor_form af WHERE af.activity_id = post.id AND af.subject = ? AND af.pushed_at IS NOT NULL)", model.SubjectPost).
		Preload("Images").
		Find(&posts).Error
	if err != nil {
		return nil, err
	}
	return posts, nil
}

func (pd *PostDao) FindPostById(ctx context.Context, id int64) (model.Post, error) {
	var post model.Post
	err := pd.db.WithContext(ctx).Preload("Images").Where("id = ?", id).First(&post).Error
	if err != nil {
		return model.Post{}, err
	}
	return post, nil
}

// FindVisiblePostById 取 viewer 有权查看的帖子：审核可见（本人豁免，见 SetEffectForViewer）
// 且（公开帖或 viewer 本人帖）。不可见与不存在同样返回 gorm.ErrRecordNotFound，
// 不区分，避免泄露私密帖存在性。
func (pd *PostDao) FindVisiblePostById(ctx context.Context, id int64, viewer string) (model.Post, error) {
	var post model.Post
	err := pd.db.WithContext(ctx).Scopes(pd.SetEffectForViewer(viewer), pd.VisibleTo(viewer)).Preload("Images").Where("id = ?", id).First(&post).Error
	if err != nil {
		return model.Post{}, err
	}
	return post, nil
}

// IsPostVisibleTo 判断 viewer 是否可查看指定帖子（审核可见且公开或本人帖，本人豁免审核过滤）。
// 帖子不存在返回 false。
func (pd *PostDao) IsPostVisibleTo(ctx context.Context, id int64, viewer string) (bool, error) {
	var count int64
	err := pd.db.WithContext(ctx).Model(&model.Post{}).Scopes(pd.SetEffectForViewer(viewer), pd.VisibleTo(viewer)).Where("id = ?", id).Count(&count).Error
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// SetVisibility 仅当帖子存在且属于 studentID 时更新可见性，返回是否命中。
// 未命中（不存在或非本人）时不改任何行，交由上层按"帖子不存在"处理。
// 先校验归属再更新：目标值与原值相同时 MySQL 影响 0 行，若以其判定命中会把幂等重试误判为不存在。
func (pd *PostDao) SetVisibility(ctx context.Context, id int64, studentID, visibility string) (bool, error) {
	var owned int64
	if err := pd.db.WithContext(ctx).Model(&model.Post{}).
		Where("id = ? AND student_id = ?", id, studentID).
		Count(&owned).Error; err != nil {
		return false, err
	}
	if owned == 0 {
		return false, nil
	}
	if err := pd.db.WithContext(ctx).Model(&model.Post{}).
		Where("id = ? AND student_id = ?", id, studentID).
		Update("visibility", visibility).Error; err != nil {
		return false, err
	}
	return true, nil
}

// SetEffect 按帖子的审核模式过滤列表（auditor.effect.post，未配置默认 fast 先发后审）：
// fast 只挡被驳回的帖子，审核中的照常可见；slow 先审后发，只放已通过的。
// 活动用 auditor.effect.activity，两类内容可以分开配置。
func (pd *PostDao) SetEffect() func(db *gorm.DB) *gorm.DB {
	if pd.effect == config.EffectFast {
		return func(db *gorm.DB) *gorm.DB {
			return db.Where("is_checking != ?", "reject")
		}
	}
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("is_checking = ?", "pass")
	}
}

// postCheckingVisible 返回"帖子对 viewer 审核可见"的 SQL 条件与参数，table 为帖子表名或别名。
// fast 先发后审只挡 reject，slow 先审后发只放 pass，两者都对 viewer 本人发帖豁免
// （作者被驳回后仍能在个人主页看到帖子与原因，不至于内容凭空消失）。
// 列表、详情、互动写兜底、通知流共用这一份，避免以后新增审核状态时多处口径分叉
// （与 ActivityVisible 用同一套状态白名单思路对应）。
// 括号写在这里，不依赖 ORM 是否给表达式补括号：`A AND B OR C` 的优先级会让
// student_id 逃出前面的 AND，那是私密帖泄漏级别的问题。
func postCheckingVisible(effect, table, viewer string) (string, []any) {
	if effect == config.EffectFast {
		return "(" + table + ".is_checking != ? OR " + table + ".student_id = ?)", []any{"reject", viewer}
	}
	return "(" + table + ".is_checking = ? OR " + table + ".student_id = ?)", []any{"pass", viewer}
}

// SetEffectForViewer 在审核过滤上叠加"本人豁免"。只用于归属相关的读路径
// （详情、个人主页、点赞/收藏列表、互动写兜底、通知流）；广场与搜索用 SetEffect，
// 审核中与被驳回的帖子不进公共列表。
func (pd *PostDao) SetEffectForViewer(viewer string) func(db *gorm.DB) *gorm.DB {
	cond, args := postCheckingVisible(pd.effect, "post", viewer)
	return func(db *gorm.DB) *gorm.DB {
		return db.Where(cond, args...)
	}
}

// PublicOnly 只返回公开帖，用于发现页（广场、搜索）：私密帖对所有人（含作者）都不出现。
func (pd *PostDao) PublicOnly() func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("visibility = ?", model.PostVisibilityPublic)
	}
}

// VisibleTo 返回 viewer 可查看的帖子：公开帖，或 viewer 本人发布的帖子（含私密）。
// 个人主页、帖子详情、点赞/收藏列表等"归属相关"读路径使用。
func (pd *PostDao) VisibleTo(viewer string) func(db *gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		return db.Where("visibility = ? OR student_id = ?", model.PostVisibilityPublic, viewer)
	}
}

func (pd *PostDao) GetChecking(c context.Context, sid string) ([]model.Post, error) {
	var posts []model.Post
	err := pd.db.WithContext(c).Preload("Images").Where("student_id = ? AND is_checking = ?", sid, "checking").Find(&posts).Error
	if err != nil {
		pd.l.Error("Failed to get checking posts", zap.Error(err), zap.String("student_id", sid))
		return nil, err
	}
	return posts, nil
}

func (pd *PostDao) FindPostsByIds(c context.Context, ids []int64, viewer string) ([]model.Post, error) {
	if len(ids) == 0 {
		return []model.Post{}, nil
	}
	var posts []model.Post
	err := pd.db.WithContext(c).Scopes(pd.SetEffectForViewer(viewer), pd.VisibleTo(viewer)).Preload("Images").Where("id IN ?", ids).Find(&posts).Error
	return posts, err
}
