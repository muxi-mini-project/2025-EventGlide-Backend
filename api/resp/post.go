package resp

import "github.com/raiki02/EG/pkg/utils"

type CreatePostResp struct {
	Id          utils.SnowflakeID `json:"id" swaggertype:"string"`
	StudentID   string            `json:"studentId"`
	PublishTime string            `json:"publishTime"`

	Title      string   `json:"title"`
	Introduce  string   `json:"introduce"`
	ShowImg    []string `json:"showImg"`
	IsChecking string   `json:"isChecking"`
	Visibility string   `json:"visibility"`

	UserInfo UserInfo `json:"userInfo"`
}

type ListPostsResp struct {
	Id          utils.SnowflakeID `json:"id" swaggertype:"string"`
	UserInfo    UserInfo          `json:"userInfo"`
	PublishTime string            `json:"publishTime"`

	Introduce string   `json:"introduce"`
	ShowImg   []string `json:"showImg"`
	Title     string   `json:"title"`

	LikeNum    uint `json:"likeNum"`
	CollectNum uint `json:"collectNum"`
	CommentNum uint `json:"commentNum"`

	IsLike     string `json:"isLike"`
	IsCollect  string `json:"isCollect"`
	IsChecking string `json:"isChecking"`
	Visibility string `json:"visibility"`
	// RejectReason 仅审核不通过时返回，且只有作者能看到被驳回的帖子（见 PostDao.SetEffectForViewer）。
	RejectReason string `json:"rejectReason"`
}

type LoadPostDraftResp struct {
	Id        utils.SnowflakeID `json:"id" swaggertype:"string"`
	Title     string            `json:"title"`
	Introduce string            `json:"introduce"`
	ShowImg   []string          `json:"showImg"`
	StudentID string            `json:"studentId"`
	CreatedAt string            `json:"createdAt"`
}

type PaginatedListPostsResp struct {
	Total   int64           `json:"total"`
	Page    int             `json:"page"`
	Limit   int             `json:"limit"`
	Details []ListPostsResp `json:"details"`
}
