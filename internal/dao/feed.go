package dao

import (
	"context"
	"errors"

	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/pkg/logger"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	TableNameActivity = "activity"
	TableNamePost     = "post"
	TableNameComment  = "comment"
	TableNameImage    = "image"
)

type FeedTotalCnt struct {
	LikeAndCollect int
	CommentAndAt   int
	Total          int
}

type FeedDao struct {
	db     *gorm.DB
	effect string
	l      *zap.Logger
}

func NewFeedDao(db *gorm.DB, cfg *config.Conf, l *logger.LoggerSet) *FeedDao {
	return &FeedDao{
		db:     db,
		effect: cfg.Auditor.PostMode(),
		l:      l.Feed.Named("dao"),
	}
}

func (fd *FeedDao) CreateFeed(ctx context.Context, feed *model.Feed) error {
	return fd.db.WithContext(ctx).Clauses(clause.OnConflict{
		DoNothing: true,
	}).Create(feed).Error
}

func (fd *FeedDao) GetTotalCnt(ctx context.Context, id string) (*FeedTotalCnt, error) {
	var lc, ca int64
	err1 := fd.db.WithContext(ctx).Model(&model.Feed{}).Where("receiver = ? and action in ? and status = ? and student_id != ?", id, []string{"like", "collect"}, "未读", id).Count(&lc).Error
	err2 := fd.db.WithContext(ctx).Model(&model.Feed{}).Where("receiver = ? and action in ? and status = ? and student_id != ?", id, []string{"comment", "at"}, "未读", id).Count(&ca).Error

	if err1 != nil || err2 != nil {
		fd.l.Error("Get Total Cnt Failed", zap.Error(err1), zap.Error(err2))
		return nil, errors.Join(err1, err2)
	}

	return &FeedTotalCnt{
		LikeAndCollect: int(lc),
		CommentAndAt:   int(ca),
		Total:          int(lc + ca),
	}, nil
}

// feed 列表按 created_at 升序返回：前端将各类别作为升序输入做归并后再倒序展示。
func (fd *FeedDao) GetLikeFeed(ctx context.Context, id string) ([]*model.Feed, error) {
	var feeds []*model.Feed
	err := fd.db.WithContext(ctx).Where("receiver = ? and action = ? and student_id != ?", id, "like", id).
		Order("created_at ASC, id ASC").Find(&feeds).Error
	if err != nil {
		fd.l.Error("Get Like Feed Failed", zap.Error(err))
		return nil, err
	}
	return feeds, nil
}

func (fd *FeedDao) GetCollectFeed(ctx context.Context, id string) ([]*model.Feed, error) {
	var feeds []*model.Feed
	err := fd.db.WithContext(ctx).Where("receiver = ? and action = ? and student_id != ?", id, "collect", id).
		Order("created_at ASC, id ASC").Find(&feeds).Error
	if err != nil {
		fd.l.Error("Get Collect Feed Failed", zap.Error(err))
		return nil, err
	}
	return feeds, nil
}

func (fd *FeedDao) GetCommentFeed(ctx context.Context, id string) ([]*model.Feed, error) {
	var feeds []*model.Feed
	err := fd.db.WithContext(ctx).Where("receiver = ? and action = ? and student_id != ?", id, "comment", id).
		Order("created_at ASC, id ASC").Find(&feeds).Error
	if err != nil {
		fd.l.Error("Get Comment Feed Failed", zap.Error(err))
		return nil, err
	}
	return feeds, nil
}

func (fd *FeedDao) GetAtFeed(ctx context.Context, id string) ([]*model.Feed, error) {
	var feeds []*model.Feed
	err := fd.db.WithContext(ctx).Where("receiver = ? and action = ? and student_id != ?", id, "at", id).
		Order("created_at ASC, id ASC").Find(&feeds).Error
	if err != nil {
		fd.l.Error("Get At Feed Failed", zap.Error(err))
		return nil, err
	}
	return feeds, nil
}

func (fd *FeedDao) GetAuditorFeed(ctx context.Context, id string) ([]*model.Approvement, error) {
	var a []*model.Approvement
	if err := fd.db.WithContext(ctx).Where("stance = ? and student_id = ?", "pending", id).
		Order("created_at ASC, id ASC").Find(&a).Error; err != nil {
		fd.l.Error("Get Auditor Feed Failed", zap.Error(err))
		return nil, err
	}
	return a, nil
}

func (fd *FeedDao) ReadFeedDetail(ctx context.Context, sid string, id int64) error {
	return fd.db.WithContext(ctx).Model(&model.Feed{}).Where("receiver = ? AND id = ? ", sid, id).Update("status", "已读").Error
}

func (fd *FeedDao) ReadAllFeed(ctx context.Context, sid string) error {
	return fd.db.WithContext(ctx).Model(&model.Feed{}).Where("receiver = ? ", sid).Update("status", "已读").Error
}

func (fd *FeedDao) GetPictureFromObj(ctx context.Context, targetId int64, object string) (string, error) {
	switch object {
	case TableNameActivity:
		return fd.GetFirstImageByOwner(ctx, targetId, TableNameActivity)
	case TableNamePost:
		return fd.GetFirstImageByOwner(ctx, targetId, TableNamePost)
	default:
		return "", errors.New("invalid object type")
	}
}

func (fd *FeedDao) ResolveRootIDByCommentID(ctx context.Context, commentId int64) (int64, error) {
	rootID, _, err := fd.ResolveRootMetaByCommentID(ctx, commentId)
	return rootID, err
}

func (fd *FeedDao) ResolveRootMetaByCommentID(ctx context.Context, commentId int64) (int64, string, error) {
	curId := commentId
	for i := 0; i < 20; i++ {
		var cmt model.Comment
		if err := fd.db.WithContext(ctx).Where("id = ?", curId).First(&cmt).Error; err != nil {
			return 0, "", err
		}

		switch cmt.Subject {
		case TableNamePost, TableNameActivity:
			return cmt.ParentID, cmt.Subject, nil
		case TableNameComment:
			if cmt.ParentID == 0 {
				return 0, "", errors.New("comment parent id is empty")
			}
			curId = cmt.ParentID
		default:
			return 0, "", errors.New("unknown comment subject")
		}
	}

	return 0, "", errors.New("comment chain too deep")
}

func int64ToString(id int64) string {
	if id == 0 {
		return ""
	}
	// Convert int64 to string representation
	s := ""
	for i := id; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}

func (fd *FeedDao) GetPictureFromRootID(ctx context.Context, rootId int64) (string, error) {
	if pic, ok, err := fd.findImageByOwner(ctx, TableNamePost, rootId); err != nil {
		return "", err
	} else if ok {
		return pic, nil
	}

	if pic, ok, err := fd.findImageByOwner(ctx, TableNameActivity, rootId); err != nil {
		return "", err
	} else if ok {
		return pic, nil
	}

	return "", gorm.ErrRecordNotFound
}

// AccessiblePostBatch 一次查询返回给定帖子 id 中 viewer 可访问的集合（feed 标记不可访问内容用）。
// 可访问 = 帖子存在、公开或 viewer 本人发布、且审核可见；审核可见与详情/列表同一套口径
// （见 PostDao.SetEffectForViewer）：fast 先发后审只挡 reject，slow 先审后发只放 pass，
// 两者都对 viewer 本人发帖豁免，避免作者在自己通知流里看到"内容已删除"。
// 私密他人帖、已删帖、审核不可见帖同样不可访问。
func (fd *FeedDao) AccessiblePostBatch(ctx context.Context, viewer string, postIds []int64) (map[int64]bool, error) {
	accessible := make(map[int64]bool, len(postIds))
	if len(postIds) == 0 {
		return accessible, nil
	}
	checking, args := postCheckingVisible(fd.effect, "post", viewer)
	var found []int64
	if err := fd.db.WithContext(ctx).
		Table(TableNamePost).
		Where("id IN ?", postIds).
		Where("visibility = ? OR student_id = ?", model.PostVisibilityPublic, viewer).
		Where(checking, args...).
		Pluck("id", &found).Error; err != nil {
		fd.l.Error("Batch check post accessible failed", zap.Error(err))
		return nil, err
	}
	for _, id := range found {
		accessible[id] = true
	}
	return accessible, nil
}

// AccessibleActivityBatch 一次查询返回给定活动 id 中仍可展示的集合（feed 标记下架活动用）。
// 可展示 = 活动存在且审核结论不是 reject（改判不通过即下架，对所有人不可见）。
// is_checking 为 NULL 的历史行按可展示处理：列有默认值，NULL 不代表审核不通过。
// 这里只判断"目标是否仍存在/是否被下架"，不承担面向用户的可见性判定；feed 接收者
// 以创建者与签署人为主，审核中活动对普通访客的可见性由 service.ActivityVisible 负责。
func (fd *FeedDao) AccessibleActivityBatch(ctx context.Context, actIds []int64) (map[int64]bool, error) {
	accessible := make(map[int64]bool, len(actIds))
	if len(actIds) == 0 {
		return accessible, nil
	}
	var found []int64
	if err := fd.db.WithContext(ctx).
		Table(TableNameActivity).
		Where("id IN ?", actIds).
		Where("is_checking IS NULL OR is_checking <> ?", model.StanceReject).
		Pluck("id", &found).Error; err != nil {
		fd.l.Error("Batch check activity accessible failed", zap.Error(err))
		return nil, err
	}
	for _, id := range found {
		accessible[id] = true
	}
	return accessible, nil
}

func (fd *FeedDao) ResolveRootSubjectByID(ctx context.Context, rootId int64) (string, error) {
	if ok, err := fd.existsByTableAndId(ctx, TableNamePost, rootId); err != nil {
		return "", err
	} else if ok {
		return TableNamePost, nil
	}

	if ok, err := fd.existsByTableAndId(ctx, TableNameActivity, rootId); err != nil {
		return "", err
	} else if ok {
		return TableNameActivity, nil
	}

	return "", gorm.ErrRecordNotFound
}

func (fd *FeedDao) GetFirstImageByOwner(ctx context.Context, ownerId int64, ownerType string) (string, error) {
	pic, ok, err := fd.findImageByOwner(ctx, ownerType, ownerId)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", nil
	}
	return pic, nil
}

func (fd *FeedDao) findImageByOwner(ctx context.Context, ownerType string, ownerId int64) (string, bool, error) {
	type Result struct {
		URL string `gorm:"column:url"`
	}
	var res Result
	err := fd.db.WithContext(ctx).
		Table(TableNameImage).
		Where("owner_id = ? AND owner_type = ?", ownerId, ownerType).
		Order("id ASC").
		Select("url").
		Take(&res).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		fd.l.Error("Get First Pic Failed", zap.Error(err), zap.String("ownerType", ownerType), zap.Int64("ownerId", ownerId))
		return "", false, err
	}
	return res.URL, true, nil
}

func (fd *FeedDao) existsByTableAndId(ctx context.Context, tableName string, id int64) (bool, error) {
	var cnt int64
	err := fd.db.WithContext(ctx).Table(tableName).Where("id = ?", id).Count(&cnt).Error
	if err != nil {
		fd.l.Error("Check Record Exists Failed", zap.Error(err), zap.String("table", tableName), zap.Int64("id", id))
		return false, err
	}
	return cnt > 0, nil
}
