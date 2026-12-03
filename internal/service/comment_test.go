package service

import (
	"context"
	"database/sql/driver"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/alicebob/miniredis/v2"
	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/cache"
	"github.com/raiki02/EG/internal/dao"
	"github.com/raiki02/EG/internal/errs"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/internal/mq"
	"github.com/raiki02/EG/internal/repo"
	"github.com/raiki02/EG/pkg/logger"
	"github.com/redis/go-redis/v9"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// newCommentServiceForTest 构造 sqlmock DB + miniredis 的 CommentService，
// 覆盖 CreateComment/AnswerComment 的 root_id 继承逻辑。
func newCommentServiceForTest(t *testing.T) (*CommentService, sqlmock.Sqlmock) {
	return newCommentServiceWithEffectForTest(t, config.EffectFast)
}

// newCommentServiceWithEffectForTest 与 newCommentServiceForTest 相同，但可指定审核模式，
// 用于覆盖线上 slow 与先发后审 fast 两种可见性分支。
func newCommentServiceWithEffectForTest(t *testing.T, effect string) (*CommentService, sqlmock.Sqlmock) {
	t.Helper()

	// EncryptedString 写库需要 PII 密钥
	t.Setenv("EG_PII_KEY", "test-pii-key")

	mr := miniredis.NewMiniRedis()
	if err := mr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mr.Close)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{
		NamingStrategy:         schema.NamingStrategy{SingularTable: true},
		SkipDefaultTransaction: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	ls := logger.NewLoggerSet()
	cd := dao.NewCommentDao(gdb, ls)
	ud := repo.NewUserRepo(dao.NewUserDao(gdb, ls), nil)
	lfr := cache.NewLikeFavoriteRedis(rdb)
	cfg := &config.Conf{}
	cfg.Auditor.Effect = config.AuditorEffect{Activity: effect, Post: effect}
	ar := repo.NewActivityRepo(dao.NewActDao(gdb, cfg, ls), cache.NewCache(rdb))
	pr := repo.NewPostRepo(dao.NewPostDao(gdb, cfg, ls), cache.NewCache(rdb), ls)
	ir := repo.NewInteractionRepo(dao.NewInteractionDao(gdb, cfg, ls), nil, ar, pr, lfr)
	sg := NewSubjectGetter(ar, pr, cd, cfg)
	testMQ := mq.NewMQ(rdb)
	svc := NewCommentService(cd, ud, ir, testMQ, sg, ls)
	return svc, mock
}

const (
	actID int64 = 1001        // 活动 ID
	userA       = "S20250001" // A：一级评论作者
	userB       = "S20250002" // B：回复 A 的人
	userC       = "S20250003" // C：回复 B 的人
)

// mockActivityPreloads 预置 FindActById 的主查询与两个 Preload 查询（Images -> Signers），
// 以及评论写入时对活动可见性的轻量查询（默认已通过）。
func mockActivityPreloads(mock sqlmock.Sqlmock) {
	mockActivityPreloadsFor(mock, model.StancePass)
}

// mockActivityPreloadsFor 与 mockActivityPreloads 相同，但可指定活动审核状态，
// 用于覆盖审核中/被驳回等活动走不同可见性分支的场景。
func mockActivityPreloadsFor(mock sqlmock.Sqlmock, isChecking string) {
	mock.ExpectQuery("SELECT \\* FROM `activity`").
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id"}).AddRow(actID, userA))
	mock.ExpectQuery("SELECT \\* FROM `image`").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery("SELECT \\* FROM `activity_signer`").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mockActivityVisible(mock, actID, userA, isChecking)
}

// mockActivityVisible 预置评论写路径的活动可见性检查：只打"轻量查询"这一条，
// 需要签署关系兜底的用例由调用方自行追加 approvement 查询。
func mockActivityVisible(mock sqlmock.Sqlmock, activityID int64, owner, isChecking string) {
	mock.ExpectQuery("SELECT `id`,`student_id`,`is_checking` FROM `activity` WHERE id = \\? ORDER BY `activity`.`id` LIMIT \\?").
		WithArgs(activityID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "is_checking"}).
			AddRow(activityID, owner, isChecking))
}

// mockGetUserInfo 预置评论者的用户信息查询（CreateComment/AnswerComment 第一步均会查评论者）
func mockGetUserInfo(mock sqlmock.Sqlmock, studentID string, name string) {
	mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id = \\?").
		WithArgs(studentID, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "name", "avatar"}).
			AddRow(1, studentID, name, ""))
}

// seedTopComment 预置一条一级评论 A（parent_id=活动ID，subject=activity），返回入库参数
func seedTopComment() model.Comment {
	return model.Comment{
		Id:             1,
		StudentID:      userA,
		Content:        "top",
		ParentID:       actID,
		RootID:         actID,
		Subject:        "activity",
		RootObjectID:   actID,
		RootObjectType: "activity",
		CreatorName:    "Alice",
	}
}

func TestAnswerCommentReplyToTopSetsRootToTop(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	mockGetUserInfo(mock, userB, "Bob")

	top := seedTopComment()
	rows := sqlmock.NewRows([]string{"id", "student_id", "parent_id", "root_id", "subject", "root_object_id", "root_object_type", "creator_name"}).
		AddRow(top.Id, top.StudentID, top.ParentID, top.RootID, top.Subject, top.RootObjectID, top.RootObjectType, string(top.CreatorName))
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE id = \\?").
		WithArgs(int64(1), sqlmock.AnyArg()).
		WillReturnRows(rows)
	mockActivityPreloads(mock)
	mock.ExpectExec("INSERT INTO `comment`").WillReturnResult(sqlmock.NewResult(2, 1))
	mock.ExpectExec("UPDATE `activity` SET `comment_num`").WillReturnResult(sqlmock.NewResult(0, 1))

	// C 端参数：回复 A，subject 传了脏值验证强制覆盖
	cmt := &model.Comment{
		Id:        2,
		StudentID: userB,
		Content:   "reply to top",
		ParentID:  1,
		Subject:   "post",
	}
	got, err := cs.AnswerComment(ctx, cmt, userB)
	if err != nil {
		t.Fatal(err)
	}

	if got.Subject != SubjectComment {
		t.Errorf("Subject = %q, want %q", got.Subject, SubjectComment)
	}
	if got.RootID != int64(1) {
		t.Errorf("RootID = %d, want 1 (top comment id)", got.RootID)
	}
	// 回复一级评论（直接回复楼主）不带 ReplyTo，前端用 parentId==rootId 区分
	if got.ReplyToUserID != "" {
		t.Errorf("ReplyToUserID = %q, want empty (reply to top carries no ReplyTo)", got.ReplyToUserID)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestAnswerCommentReplyToChildInheritsTopRootID(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	mockGetUserInfo(mock, userC, "Carol")

	rows := sqlmock.NewRows([]string{"id", "student_id", "parent_id", "root_id", "subject", "root_object_id", "root_object_type", "creator_name"}).
		AddRow(2, userB, 1, 1, "comment", actID, "activity", "Bob")
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE id = \\?").
		WithArgs(int64(2), sqlmock.AnyArg()).
		WillReturnRows(rows)
	mockActivityPreloads(mock)
	mock.ExpectExec("INSERT INTO `comment`").WillReturnResult(sqlmock.NewResult(3, 1))
	mock.ExpectExec("UPDATE `activity` SET `comment_num`").WillReturnResult(sqlmock.NewResult(0, 1))

	// C 回复 B（三级）
	cmt := &model.Comment{
		Id:        3,
		StudentID: userC,
		Content:   "reply to B",
		ParentID:  2,
		Subject:   SubjectComment,
	}
	got, err := cs.AnswerComment(ctx, cmt, userC)
	if err != nil {
		t.Fatal(err)
	}

	// 核心断言：三级评论 root_id 必须指向一级评论 A，而非直接父级 B
	if got.RootID != int64(1) {
		t.Errorf("RootID = %d, want 1 (top comment id, not parent's id)", got.RootID)
	}
	if got.RootObjectID != actID {
		t.Errorf("RootObjectID = %d, want %d", got.RootObjectID, actID)
	}
	if got.ReplyToUserID != userB {
		t.Errorf("ReplyToUserID = %q, want %q", got.ReplyToUserID, userB)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestCreateCommentSubjectCommentInheritsTopRootID(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	mockGetUserInfo(mock, userC, "Carol")

	rows := sqlmock.NewRows([]string{"id", "student_id", "parent_id", "root_id", "subject", "root_object_id", "root_object_type", "creator_name"}).
		AddRow(2, userB, 1, 1, "comment", actID, "activity", "Bob")
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE id = \\?").
		WithArgs(int64(2), sqlmock.AnyArg()).
		WillReturnRows(rows)
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE id = \\?").
		WithArgs(int64(2), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id"}).AddRow(2, userB))
	mockActivityPreloads(mock)
	mock.ExpectExec("INSERT INTO `comment`").WillReturnResult(sqlmock.NewResult(4, 1))
	mock.ExpectExec("UPDATE `activity` SET `comment_num`").WillReturnResult(sqlmock.NewResult(0, 1))

	cmt := &model.Comment{
		Id:        4,
		StudentID: userC,
		Content:   "create path reply to B",
		ParentID:  2,
		Subject:   SubjectComment,
	}
	got, err := cs.CreateComment(ctx, cmt, userC)
	if err != nil {
		t.Fatal(err)
	}

	if got.RootID != int64(1) {
		t.Errorf("RootID = %d, want 1 (top comment id, not parent's id)", got.RootID)
	}
	if got.ReplyToUserID != userB {
		t.Errorf("ReplyToUserID = %q, want %q", got.ReplyToUserID, userB)
	}
	if got.ReplyToUserName != "Bob" {
		t.Errorf("ReplyToUserName = %q, want %q", got.ReplyToUserName, "Bob")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestAnswerCommentRootNotFoundRejectsBeforeInsert(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	mockGetUserInfo(mock, userC, "Carol")

	rows := sqlmock.NewRows([]string{"id", "student_id", "parent_id", "root_id", "subject", "root_object_id", "root_object_type", "creator_name"}).
		AddRow(2, userB, 1, 1, "comment", actID, "activity", "Bob")
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE id = \\?").
		WithArgs(int64(2), sqlmock.AnyArg()).
		WillReturnRows(rows)
	// 根对象校验失败：返回 ErrRecordNotFound
	mock.ExpectQuery("SELECT \\* FROM `activity`").WillReturnError(gorm.ErrRecordNotFound)

	cmt := &model.Comment{
		Id:        5,
		StudentID: userC,
		Content:   "orphan reply",
		ParentID:  2,
		Subject:   SubjectComment,
	}
	_, err := cs.AnswerComment(ctx, cmt, userC)
	if err == nil {
		t.Fatal("want error when root object missing")
	}

	// 核心断言：校验失败时不得有任何 INSERT 发生
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unexpected SQL expectations: %v", err)
	}
}

// 删除一级评论：级联删子级 + 活动计数回减
func TestDeleteTopCommentCascadeAndDecreaseNum(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	mock.ExpectQuery("SELECT `id`,`student_id`,`parent_id`,`root_id`,`subject`,`root_object_id`,`root_object_type` FROM `comment`").
		WithArgs(int64(1), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "parent_id", "root_id", "subject", "root_object_id", "root_object_type"}).
			AddRow(1, userA, actID, actID, "activity", actID, "activity"))
	// 级联删除事务：本人评论 + root 子树（2 条：B、C）
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `comment` WHERE student_id = \\? and id = \\?").
		WithArgs(userA, int64(1)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("DELETE FROM `comment` WHERE root_id = \\? AND subject = 'comment'").
		WithArgs(int64(1)).
		WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()
	// 计数回减 3（一级 + B + C），CASE WHEN 表达式的 n 出现两次 + WHERE id
	mock.ExpectExec("UPDATE `activity` SET `comment_num`").
		WithArgs(int64(3), int64(3), actID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := cs.DeleteComment(ctx, 1, userA)
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 删除子级评论：只删自身（孙级回复挂一级继续展示），回减 1
func TestDeleteChildCommentOnlyDeletesSelf(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	// 查归属：B 是二级（subject=comment，root_object=activity）
	mock.ExpectQuery("SELECT `id`,`student_id`,`parent_id`,`root_id`,`subject`,`root_object_id`,`root_object_type` FROM `comment`").
		WithArgs(int64(2), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "parent_id", "root_id", "subject", "root_object_id", "root_object_type"}).
			AddRow(2, userB, 1, 1, "comment", actID, "activity"))
	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM `comment` WHERE student_id = \\? and id = \\?").
		WithArgs(userB, int64(2)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	// B 是子级：root_id=2 的子树不存在（孙级 root_id 指向一级 A），命中 0 行
	mock.ExpectExec("DELETE FROM `comment` WHERE root_id = \\? AND subject = 'comment'").
		WithArgs(int64(2)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	// 只删 B 一条 = 回减 1，CASE WHEN 表达式的 n 出现两次 + WHERE id
	mock.ExpectExec("UPDATE `activity` SET `comment_num`").
		WithArgs(int64(1), int64(1), actID).
		WillReturnResult(sqlmock.NewResult(0, 1))

	err := cs.DeleteComment(ctx, 2, userB)
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 删除他人评论：静默 no-op 返回成功，与"不存在"表现一致，且不发任何 DELETE
func TestDeleteOthersCommentIgnored(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	// 评论存在但作者是 A，操作者是 C：service 层越权校验即拦截，不发 DELETE
	mock.ExpectQuery("SELECT `id`,`student_id`,`parent_id`,`root_id`,`subject`,`root_object_id`,`root_object_type` FROM `comment`").
		WithArgs(int64(1), sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "parent_id", "root_id", "subject", "root_object_id", "root_object_type"}).
			AddRow(1, userA, actID, actID, "activity", actID, "activity"))

	if err := cs.DeleteComment(ctx, 1, userC); err != nil {
		t.Fatalf("want nil (silent no-op) when deleting others' comment, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 删除不存在的评论：幂等成功（不视为错误），无任何 DELETE
func TestDeleteNonExistentCommentIdempotent(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	mock.ExpectQuery("SELECT `id`,`student_id`,`parent_id`,`root_id`,`subject`,`root_object_id`,`root_object_type` FROM `comment`").
		WithArgs(int64(999), sqlmock.AnyArg()).
		WillReturnError(gorm.ErrRecordNotFound)

	err := cs.DeleteComment(ctx, 999, userC)
	if err != nil {
		t.Fatalf("want nil when deleting non-existent comment, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 回复评论的作者信息取自实时用户查询（EnrichReply 路径），而非评论写入时的快照
func TestEnrichReplyUsesLiveCreator(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	// EnrichReply 批量查 viewer + 回复作者
	mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id IN \\(\\?,\\?\\)").
		WithArgs(userA, userB).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "name", "avatar"}).
			AddRow(1, userA, "ViewerLive", "https://live.example/viewer.png").
			AddRow(2, userB, "BobLive", "https://live.example/bob.png"))
	// 点赞状态走 Redis（miniredis 空集合），无 SQL

	cmt := &model.Comment{
		Id:            2,
		StudentID:     userB,
		Content:       "reply",
		CreatorName:   "BobSnapshot",
		CreatorAvatar: "https://snap.example/bob.png",
		ParentID:      1,
		RootID:        1,
		Subject:       SubjectComment,
	}
	detail := cs.EnrichReply(ctx, cmt, userA)

	if detail.Creator.Name != "BobLive" {
		t.Errorf("Creator.Name = %q, want BobLive (live user query)", detail.Creator.Name)
	}
	if detail.Creator.Avatar != "https://live.example/bob.png" {
		t.Errorf("Creator.Avatar = %q, want live avatar", detail.Creator.Avatar)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// argCollector 透传匹配并记录实际 SQL 参数，供调用后做无序集合断言。
type argCollector struct {
	seen []string
}

func (c *argCollector) Match(v driver.Value) bool {
	if s, ok := v.(string); ok {
		c.seen = append(c.seen, s)
	}
	return true
}

// 批量 EnrichComments 路径：回复作者的实时信息同样从批量 userMap 取得（验证 idSet 收集了回复作者）
func TestEnrichCommentsUsesLiveCreatorForReplies(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	top := seedTopComment()
	// 批量加载一级评论的子级回复，作者为 C
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE root_id IN \\(\\?\\) AND subject = 'comment' ORDER BY created_at ASC, id ASC").
		WithArgs(top.Id).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "root_id", "subject", "creator_name", "creator_avatar"}).
			AddRow(2, userC, top.Id, "comment", "CarolSnapshot", "https://snap.example/carol.png"))

	// idSet 应为 {viewer=userA, 回复作者=userC}，map 迭代顺序不定故用收集器事后比集合
	args := &argCollector{}
	mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id IN \\(\\?,\\?\\)").
		WithArgs(args, args).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "name", "avatar"}).
			AddRow(1, userA, "AliceLive", "https://live.example/alice.png").
			AddRow(3, userC, "CarolLive", "https://live.example/carol.png"))

	details := cs.EnrichComments(ctx, []model.Comment{top}, userA)
	if len(details) != 1 || len(details[0].Replies) != 1 {
		t.Fatalf("want 1 comment with 1 reply, got %+v", details)
	}

	// 断言 user 查询参数恰为 {userA, userC}：漏收回复作者或多收都会失败
	gotIDs := make(map[string]bool, len(args.seen))
	for _, s := range args.seen {
		gotIDs[s] = true
	}
	if len(gotIDs) != 2 || !gotIDs[userA] || !gotIDs[userC] {
		t.Errorf("user query ids = %v, want exactly {userA, userC}", args.seen)
	}

	reply := details[0].Replies[0]
	if reply.Creator.Name != "CarolLive" {
		t.Errorf("reply Creator.Name = %q, want CarolLive (live batch user query)", reply.Creator.Name)
	}
	if reply.Creator.Avatar != "https://live.example/carol.png" {
		t.Errorf("reply Creator.Avatar = %q, want live avatar", reply.Creator.Avatar)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 批量路径：回复的"被回复者"昵称（回复@xxx）取实时值，被回复者也须进 idSet
func TestEnrichCommentsUsesLiveParentUserName(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	top := seedTopComment()
	// 回复由 C 发出、回复的是 B（ReplyToUserID=userB）
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE root_id IN \\(\\?\\) AND subject = 'comment' ORDER BY created_at ASC, id ASC").
		WithArgs(top.Id).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "root_id", "subject", "creator_name", "creator_avatar", "reply_to_user_id", "reply_to_user_name"}).
			AddRow(2, userC, top.Id, "comment", "CarolSnapshot", "https://snap.example/carol.png", userB, "BobSnapshot"))

	// idSet 应为 {viewer=userA, 回复作者=userC, 被回复者=userB}
	args := &argCollector{}
	mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id IN \\(\\?,\\?,\\?\\)").
		WithArgs(args, args, args).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "name", "avatar"}).
			AddRow(1, userA, "AliceLive", "https://live.example/alice.png").
			AddRow(3, userC, "CarolLive", "https://live.example/carol.png").
			AddRow(4, userB, "BobLive", "https://live.example/bob.png"))

	details := cs.EnrichComments(ctx, []model.Comment{top}, userA)
	if len(details) != 1 || len(details[0].Replies) != 1 {
		t.Fatalf("want 1 comment with 1 reply, got %+v", details)
	}

	// 被回复者必须进 user 查询集合，否则拿不到实时昵称
	gotIDs := make(map[string]bool, len(args.seen))
	for _, s := range args.seen {
		gotIDs[s] = true
	}
	if len(gotIDs) != 3 || !gotIDs[userA] || !gotIDs[userC] || !gotIDs[userB] {
		t.Errorf("user query ids = %v, want exactly {userA, userC, userB}", args.seen)
	}

	if got := details[0].Replies[0].ParentUserName; got != "BobLive" {
		t.Errorf("ParentUserName = %q, want BobLive (live batch user query)", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 单条 EnrichReply 路径：被回复者昵称实时优先
func TestEnrichReplyUsesLiveParentUserName(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id IN \\(\\?,\\?,\\?\\)").
		WithArgs(userA, userC, userB).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "name", "avatar"}).
			AddRow(1, userA, "AliceLive", "https://live.example/alice.png").
			AddRow(3, userC, "CarolLive", "https://live.example/carol.png").
			AddRow(4, userB, "BobLive", "https://live.example/bob.png"))

	cmt := &model.Comment{
		Id:              2,
		StudentID:       userC,
		Content:         "reply to B",
		CreatorName:     "CarolSnapshot",
		ReplyToUserID:   userB,
		ReplyToUserName: "BobSnapshot",
		ParentID:        1,
		RootID:          1,
		Subject:         SubjectComment,
	}
	detail := cs.EnrichReply(ctx, cmt, userA)

	if detail.ParentUserName != "BobLive" {
		t.Errorf("ParentUserName = %q, want BobLive (live user query)", detail.ParentUserName)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 批量路径：用户查询失败（userMap 为 nil）时不 panic，实时名为空（快照回退由 converter 兜底）
func TestEnrichCommentsParentNameFallsBackWhenUserQueryFails(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	top := seedTopComment()
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE root_id IN \\(\\?\\) AND subject = 'comment' ORDER BY created_at ASC, id ASC").
		WithArgs(top.Id).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "root_id", "subject", "creator_name", "creator_avatar", "reply_to_user_id", "reply_to_user_name"}).
			AddRow(2, userC, top.Id, "comment", "CarolSnapshot", "https://snap.example/carol.png", userB, "BobSnapshot"))
	mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id IN").
		WillReturnError(errors.New("db down"))

	details := cs.EnrichComments(ctx, []model.Comment{top}, userA)
	if len(details) != 1 || len(details[0].Replies) != 1 {
		t.Fatalf("want 1 comment with 1 reply, got %+v", details)
	}

	// service 只负责实时解析；userMap 缺失时返回空，快照回退在 converter
	if got := details[0].Replies[0].ParentUserName; got != "" {
		t.Errorf("ParentUserName = %q, want empty (live only; snapshot fallback is converter's job)", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 单条 EnrichComment 复用列表路径：其回复的作者也取实时值（此前仅查 viewer+评论作者，回复会回退快照）
func TestEnrichCommentUsesLiveCreatorForReplies(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	top := seedTopComment()
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE root_id IN \\(\\?\\) AND subject = 'comment' ORDER BY created_at ASC, id ASC").
		WithArgs(top.Id).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "root_id", "subject", "creator_name", "creator_avatar"}).
			AddRow(2, userC, top.Id, "comment", "CarolSnapshot", "https://snap.example/carol.png"))

	// idSet 应含 viewer=userA、评论作者=userA、回复作者=userC
	args := &argCollector{}
	mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id IN \\(\\?,\\?\\)").
		WithArgs(args, args).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "name", "avatar"}).
			AddRow(1, userA, "AliceLive", "https://live.example/alice.png").
			AddRow(3, userC, "CarolLive", "https://live.example/carol.png"))

	detail := cs.EnrichComment(ctx, &top, userA)
	if len(detail.Replies) != 1 {
		t.Fatalf("want 1 reply, got %+v", detail.Replies)
	}
	if got := detail.Replies[0].Creator.Name; got != "CarolLive" {
		t.Errorf("reply Creator.Name = %q, want CarolLive (live)", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// 一级评论自评（评论自己的活动）：也要计数 +1（修复前 return 在计数前）
func TestCreateSelfCommentStillCounts(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	// A 评论自己的活动（subject=activity，parent=actID，作者=A）
	mockGetUserInfo(mock, userA, "Alice")
	mockActivityPreloads(mock)
	mock.ExpectExec("INSERT INTO `comment`").WillReturnResult(sqlmock.NewResult(10, 1))
	// 计数 +1（自评也要计）
	mock.ExpectExec("UPDATE `activity` SET `comment_num`").
		WillReturnResult(sqlmock.NewResult(0, 1))
	// 自评不进 Feed，无 Publish

	cmt := &model.Comment{
		Id:        10,
		StudentID: userA,
		Content:   "self comment",
		ParentID:  actID,
		Subject:   SubjectActivity,
	}
	_, err := cs.CreateComment(ctx, cmt, userA)
	if err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestCreateCommentOnPrivateOthersPostRejected 评论他人私密帖按"帖子不存在"拒绝，
// 且不得写入评论（写兜底：读路径挡住入口后，防旧 id 直连绕过）。
func TestCreateCommentOnPrivateOthersPostRejected(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	const postID = int64(5001)

	mockGetUserInfo(mock, userB, "Bob")
	// SubjectGetter 取帖子（作者 A，私密）
	mock.ExpectQuery("SELECT \\* FROM `post` WHERE id = \\? ORDER BY `post`\\.`id` LIMIT \\?").
		WithArgs(postID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "title", "introduce", "visibility", "is_checking"}).
			AddRow(postID, userA, "私密帖", "正文", model.PostVisibilityPrivate, "pass"))
	mock.ExpectQuery("SELECT \\* FROM `image` WHERE `image`.`owner_id` = \\?").
		WithArgs(postID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "owner_id", "owner_type", "url"}))
	// 可见性判定：userB 非作者，命中 0 行
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `post` WHERE id = \\? AND \\(\\(post.is_checking != \\? OR post.student_id = \\?\\)\\) AND \\(visibility = \\? OR student_id = \\?\\)").
		WithArgs(postID, "reject", userB, model.PostVisibilityPublic, userB).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

	cmt := &model.Comment{
		Id:        20,
		StudentID: userB,
		Content:   "偷偷评论",
		ParentID:  postID,
		Subject:   SubjectPost,
	}
	_, err := cs.CreateComment(ctx, cmt, userB)
	if !errors.Is(err, errs.ErrPostNotFound) {
		t.Fatalf("expected ErrPostNotFound, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestLoadCommentsOnPrivateOthersPostEmpty 加载他人私密帖的评论返回空，避免通过评论列表泄露其存在与内容。
func TestLoadCommentsOnPrivateOthersPostEmpty(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	const postID = int64(5001)

	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE parent_id = \\? AND subject <> 'comment' ORDER BY created_at ASC, id ASC").
		WithArgs(postID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "parent_id", "subject"}).
			AddRow(1, userA, postID, model.SubjectPost))
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `post` WHERE id = \\? AND \\(\\(post.is_checking != \\? OR post.student_id = \\?\\)\\) AND \\(visibility = \\? OR student_id = \\?\\)").
		WithArgs(postID, "reject", userB, model.PostVisibilityPublic, userB).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

	cmts, err := cs.LoadComments(ctx, postID, userB)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cmts) != 0 {
		t.Fatalf("private post comments must be hidden from non-author, got %d", len(cmts))
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// mockLoadCommentsRows 预置某活动下一条一级评论。
func mockLoadCommentsRows(mock sqlmock.Sqlmock, activityID int64) {
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE parent_id = \\? AND subject <> 'comment' ORDER BY created_at ASC, id ASC").
		WithArgs(activityID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "parent_id", "subject"}).
			AddRow(1, userA, activityID, SubjectActivity))
}

// mockActivityAuditBrief 预置活动可见性判断用的轻量查询（只取 id/student_id/is_checking）。
func mockActivityAuditBrief(mock sqlmock.Sqlmock, activityID int64, owner, isChecking string) {
	mock.ExpectQuery("SELECT `id`,`student_id`,`is_checking` FROM `activity` WHERE id = \\? ORDER BY `activity`.`id` LIMIT \\?").
		WithArgs(activityID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "is_checking"}).
			AddRow(activityID, owner, isChecking))
}

// TestLoadCommentsOnTakenDownActivityHidden 被驳回（下架）活动的评论区对非申办人返回空，
// 与详情页"活动不存在"的表现一致。
func TestLoadCommentsOnTakenDownActivityHidden(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	const id = int64(1001)

	mockLoadCommentsRows(mock, id)
	mockActivityAuditBrief(mock, id, userA, model.StanceReject)
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `approvement` WHERE activity_id = \\? AND student_id = \\?").
		WithArgs(id, userB).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

	cmts, err := cs.LoadComments(ctx, id, userB)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cmts) != 0 {
		t.Fatalf("taken-down activity comments must be hidden from non-participants, got %d", len(cmts))
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestLoadCommentsOnTakenDownActivityVisibleToSigner 签署人仍能看到被下架活动的评论区。
func TestLoadCommentsOnTakenDownActivityVisibleToSigner(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	const id = int64(1001)

	mockLoadCommentsRows(mock, id)
	mockActivityAuditBrief(mock, id, userA, model.StanceReject)
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `approvement` WHERE activity_id = \\? AND student_id = \\?").
		WithArgs(id, userC).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

	cmts, err := cs.LoadComments(ctx, id, userC)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cmts) != 1 {
		t.Fatalf("signer must still see comments, got %d", len(cmts))
	}
}

// TestLoadCommentsOnNormalActivityVisible 未下架的活动评论区对所有登录用户可见，不查签署关系。
func TestLoadCommentsOnNormalActivityVisible(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()
	const id = int64(1001)

	mockLoadCommentsRows(mock, id)
	mockActivityAuditBrief(mock, id, userA, "pass")

	cmts, err := cs.LoadComments(ctx, id, userB)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(cmts) != 1 {
		t.Fatalf("published activity comments must be visible, got %d", len(cmts))
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestCreateCommentOnTakenDownActivityRejected 对被驳回（下架）活动写一级评论按"活动不存在"拒绝，
// 且不得写入：知道 id 的非参与者不能在已下架活动下继续制造评论与通知。
func TestCreateCommentOnTakenDownActivityRejected(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	mockGetUserInfo(mock, userB, "Bob")
	mock.ExpectQuery("SELECT \\* FROM `activity`").
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id"}).AddRow(actID, userA))
	mock.ExpectQuery("SELECT \\* FROM `image`").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery("SELECT \\* FROM `activity_signer`").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mockActivityVisible(mock, actID, userA, model.StanceReject)
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `approvement` WHERE activity_id = \\? AND student_id = \\?").
		WithArgs(actID, userB).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

	cmt := &model.Comment{
		Id:        30,
		StudentID: userB,
		Content:   "偷偷评论下架活动",
		ParentID:  actID,
		Subject:   SubjectActivity,
	}
	_, err := cs.CreateComment(ctx, cmt, userB)
	if !errors.Is(err, errs.ErrActivityNotFound) {
		t.Fatalf("expected ErrActivityNotFound, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestAnswerCommentOnTakenDownActivityRejected 对已下架活动下的评论回复同样按"活动不存在"拒绝。
func TestAnswerCommentOnTakenDownActivityRejected(t *testing.T) {
	cs, mock := newCommentServiceForTest(t)
	ctx := context.Background()

	top := seedTopComment()
	mockGetUserInfo(mock, userB, "Bob")
	mock.ExpectQuery("SELECT \\* FROM `comment` WHERE id = \\?").
		WithArgs(top.Id, sqlmock.AnyArg()).
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id", "parent_id", "root_id", "subject", "root_object_id", "root_object_type", "creator_name"}).
			AddRow(top.Id, top.StudentID, top.ParentID, top.RootID, top.Subject, top.RootObjectID, top.RootObjectType, string(top.CreatorName)))
	mock.ExpectQuery("SELECT \\* FROM `activity`").
		WillReturnRows(sqlmock.NewRows([]string{"id", "student_id"}).AddRow(actID, userA))
	mock.ExpectQuery("SELECT \\* FROM `image`").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery("SELECT \\* FROM `activity_signer`").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mockActivityVisible(mock, actID, userA, model.StanceReject)
	mock.ExpectQuery("SELECT count\\(\\*\\) FROM `approvement` WHERE activity_id = \\? AND student_id = \\?").
		WithArgs(actID, userB).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

	cmt := &model.Comment{
		Id:        31,
		StudentID: userB,
		Content:   "偷偷回复",
		ParentID:  top.Id,
		Subject:   SubjectComment,
	}
	_, err := cs.AnswerComment(ctx, cmt, userB)
	if !errors.Is(err, errs.ErrActivityNotFound) {
		t.Fatalf("expected ErrActivityNotFound, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

// TestLoadCommentsOnPendingActivitySlowEffect slow 先审后发：审核中的活动评论区只对创建者与签署人可见，
// 普通访客与详情页一致按"活动不存在"处理。
func TestLoadCommentsOnPendingActivitySlowEffect(t *testing.T) {
	cases := []struct {
		name     string
		viewer   string
		isSigner bool
		wantLen  int
	}{
		{name: "普通访客不可见", viewer: userB, wantLen: 0},
		{name: "创建者可见", viewer: userA, wantLen: 1},
		{name: "签署人可见", viewer: userC, isSigner: true, wantLen: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs, mock := newCommentServiceWithEffectForTest(t, config.EffectSlow)
			ctx := context.Background()
			const id = int64(1001)

			mockLoadCommentsRows(mock, id)
			mockActivityAuditBrief(mock, id, userA, "pending_auditor")
			// 创建者由 ActivityVisible 直接放行；其他人需要查签署关系。
			if tc.viewer != userA {
				count := 0
				if tc.isSigner {
					count = 1
				}
				mock.ExpectQuery("SELECT count\\(\\*\\) FROM `approvement` WHERE activity_id = \\? AND student_id = \\?").
					WithArgs(id, tc.viewer).
					WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(count))
			}

			cmts, err := cs.LoadComments(ctx, id, tc.viewer)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(cmts) != tc.wantLen {
				t.Fatalf("got %d comments, want %d", len(cmts), tc.wantLen)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestCreateCommentOnPendingActivitySlowEffect slow 模式下审核中的活动：普通访客按不存在拒绝，
// 创建者与签署人不受限。
func TestCreateCommentOnPendingActivitySlowEffect(t *testing.T) {
	cases := []struct {
		name       string
		viewer     string
		isSigner   bool
		wantDenied bool
	}{
		{name: "普通访客按不存在拒绝", viewer: userB, wantDenied: true},
		{name: "创建者可以评论", viewer: userA},
		{name: "签署人可以评论", viewer: userC, isSigner: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs, mock := newCommentServiceWithEffectForTest(t, config.EffectSlow)
			ctx := context.Background()

			mockGetUserInfo(mock, tc.viewer, "Viewer")
			mockActivityPreloadsFor(mock, "pending_auditor")
			if tc.viewer != userA {
				count := 0
				if tc.isSigner {
					count = 1
				}
				mock.ExpectQuery("SELECT count\\(\\*\\) FROM `approvement` WHERE activity_id = \\? AND student_id = \\?").
					WithArgs(actID, tc.viewer).
					WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(count))
			}
			if !tc.wantDenied {
				mock.ExpectExec("INSERT INTO `comment`").WillReturnResult(sqlmock.NewResult(40, 1))
				mock.ExpectExec("UPDATE `activity` SET `comment_num`").WillReturnResult(sqlmock.NewResult(0, 1))
			}

			cmt := &model.Comment{
				Id:        40,
				StudentID: tc.viewer,
				Content:   "审核中活动下的评论",
				ParentID:  actID,
				Subject:   SubjectActivity,
			}
			_, err := cs.CreateComment(ctx, cmt, tc.viewer)
			if tc.wantDenied {
				if !errors.Is(err, errs.ErrActivityNotFound) {
					t.Fatalf("expected ErrActivityNotFound, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}
