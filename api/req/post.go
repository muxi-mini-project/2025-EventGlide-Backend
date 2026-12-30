package req

import "github.com/raiki02/EG/pkg/utils"

type CreatePostReq struct {
	Title     string   `json:"title" validate:"max=100"`
	Introduce string   `json:"introduce" validate:"max=2000"`
	ShowImg   []string `json:"showImg"`
}

type CreatePostDraftReq struct {
	Title     string   `json:"title" validate:"max=100"`
	Introduce string   `json:"introduce" validate:"max=2000"`
	ShowImg   []string `json:"showImg"`
}

type FindPostReq struct {
	Name  string `json:"name" validate:"required"`
	Page  int    `json:"page"`
	Limit int    `json:"limit"`
}

type DeletePostReq struct {
	TargetID utils.SnowflakeID `json:"targetId" validate:"required" swaggertype:"string"`
}

type FindPostByIdReq struct {
	Id utils.SnowflakeID `json:"id" validate:"required" form:"-" uri:"id" swaggertype:"string"`
}

type SetPostVisibilityReq struct {
	Id         utils.SnowflakeID `json:"id" validate:"required" form:"id" uri:"id" swaggertype:"string"`
	Visibility string            `json:"visibility" validate:"required,oneof=public private"`
}

type FindByUserIDReq struct {
	UserID string `json:"userId" validate:"required" form:"userId" uri:"userId"`
	Page   int    `json:"page,omitempty"`
	Limit  int    `json:"limit,omitempty"`
}

type ListAllPostsReq struct {
	Page  int `json:"page"`
	Limit int `json:"limit"`
}

type FindPostByOwnerIDReq struct {
	Page  int `json:"page"`
	Limit int `json:"limit"`
}

type GetAllPostsReq struct {
	Page  int `json:"page"`
	Limit int `json:"limit"`
}

type FindPostByStudentIDReq struct {
	StudentID string `json:"studentId" form:"studentId" uri:"studentId"`
	Page      int    `json:"page"`
	Limit     int    `json:"limit"`
}
