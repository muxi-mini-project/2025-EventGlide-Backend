package req

type DraftReq struct {
	Id int64 `json:"id"`
}

type UserAvatarReq struct {
	AvatarUrl string `json:"avatarUrl" validate:"required,url"`
}

type AuditWrapper struct {
	Subject   string
	StudentId string
	// AuthorName 是送审内容里展示的作者名；活动取签署人姓名，帖子取发帖人昵称，
	// 为空时退回学号（历史数据或用户表缺失时不至于把内容送不出去）。
	AuthorName string

	CactReq  *CreateActReq
	CpostReq *CreatePostReq
}

type GetUserInfoReq struct {
	Id string `json:"id" validate:"required" form:"-" uri:"id"`
}
