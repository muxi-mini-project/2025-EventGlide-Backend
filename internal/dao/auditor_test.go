package dao

import (
	"bytes"
	"context"
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/pkg/logger"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func newAuditorDaoForTest(t *testing.T) (*AuditorRepo, sqlmock.Sqlmock) {
	t.Helper()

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

	return &AuditorRepo{db: gdb, l: logger.NewLoggerSet().Auditor}, mock
}

// TestClaimForUploadSQL 断言占用 SQL 可用且 RowsAffected>0 判定为占用成功。
func TestClaimForUploadSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)
	now := time.Now().Truncate(time.Second)
	lease := now.Add(time.Minute)

	mock.ExpectExec("UPDATE `auditor_form` SET `claimed_at`=").
		WillReturnResult(sqlmock.NewResult(0, 1))

	ok, err := repo.ClaimForUpload(context.Background(), 42, now, lease)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatalf("expected claim to succeed when RowsAffected=1")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestClaimForUploadSQL_ConditionIsGuarded 断言占用 SQL 的 WHERE 条件包含
// pushed_at IS NULL 与租约过期判断——防止有人误删守卫导致无条件占用。
func TestClaimForUploadSQL_ConditionIsGuarded(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)
	now := time.Now().Truncate(time.Second)
	lease := now.Add(time.Minute)

	mock.ExpectExec("WHERE id = \\? AND pushed_at IS NULL AND revoked_at IS NULL AND \\(claimed_at IS NULL OR claimed_at <= \\?\\)").
		WillReturnResult(sqlmock.NewResult(0, 0))

	ok, err := repo.ClaimForUpload(context.Background(), 42, now, lease)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Fatalf("expected claim to fail when RowsAffected=0")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestResetPushedSQL 断言重推只清 pushed_at，且只对仍未出结论、未被撤销、目标帖子仍在
// 审核中的表单生效：已出结论的不需要再审，撤销过的行不该被复活，目标已出结论的帖子
// 也不会被 worker 重新捞出（清 pushed_at 等于把这行藏起来），此时必须返回 false。
func TestResetPushedSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectExec("UPDATE `auditor_form` SET `pushed_at`=\\? WHERE \\(id = \\? AND status = \\? AND revoked_at IS NULL\\) AND \\(EXISTS \\(SELECT 1 FROM post p WHERE p.id = auditor_form.activity_id AND p.is_checking = \\?\\)\\)").
		WillReturnResult(sqlmock.NewResult(0, 1))

	requeued, err := repo.ResetPushed(context.Background(), 42)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !requeued {
		t.Fatalf("expected requeue when the post is still under audit")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestReleaseClaimSQL 断言释放按 (id, claimed_at) 精确匹配，避免误清他人占用。
func TestReleaseClaimSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)
	lease := time.Now().Truncate(time.Second).Add(time.Minute)

	mock.ExpectExec("UPDATE `auditor_form` SET `claimed_at`=.*WHERE id = \\? AND claimed_at = \\?").
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.ReleaseClaim(context.Background(), 42, lease); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestFindPushedPendingSQL 断言对账查询按 id 游标只取"已推送但平台仍 pending"且未被撤销的表单，
// 且目标仍可能需要结论：未过期活动，或仍在审核中（checking）的帖子。
func TestFindPushedPendingSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE \\(pushed_at IS NOT NULL AND status = \\? AND revoked_at IS NULL AND id > \\?\\).*"+
		"subject = \\? AND EXISTS \\(SELECT 1 FROM activity a WHERE a.id = auditor_form.activity_id AND a.end_time > \\?\\).*"+
		"subject = \\? AND EXISTS \\(SELECT 1 FROM post p WHERE p.id = auditor_form.activity_id AND p.is_checking = \\?\\).*"+
		"ORDER BY id ASC LIMIT \\?").
		WithArgs("pending", int64(10), "activity", sqlmock.AnyArg(), "post", "checking", 100).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 7, "activity", "pending"))

	forms, err := repo.FindPushedPending(context.Background(), 10, 100)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(forms) != 1 || forms[0].Id != 42 {
		t.Fatalf("expected one form id=42, got %+v", forms)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestFindOrphanPendingPostFormsSQL 锁定"待撤销帖子表单"的判据：subject='post'、仍为 pending、
// 未被撤销，且对应帖子已不存在（孤儿）。帖子是硬删除，故该判据精确等价于"帖子已被删"；
// 只取 pending 是为了不动平台已出结论的审核记录。
func TestFindOrphanPendingPostFormsSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE \\(subject = \\? AND status = \\? AND revoked_at IS NULL AND id > \\?\\) AND NOT EXISTS \\(SELECT 1 FROM post p WHERE p.id = auditor_form.activity_id\\) ORDER BY id ASC LIMIT \\?").
		WithArgs("post", "pending", int64(10), 50).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "pushed_at"}).
			AddRow(9, 1001, "post", nil))

	forms, err := repo.FindOrphanPendingPostForms(context.Background(), 10, 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(forms) != 1 || forms[0].Id != 9 {
		t.Fatalf("expected the single orphan form, got %+v", forms)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestFindExpiredPushedPendingSQL 断言撤销查询只取 subject=activity、仍 pending、未被撤销且所属活动已过期的表单。
func TestFindExpiredPushedPendingSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE \\(subject = \\? AND status = \\? AND pushed_at IS NOT NULL AND revoked_at IS NULL AND id > \\?\\) AND \\(EXISTS \\(SELECT 1 FROM activity a WHERE a.id = auditor_form.activity_id AND a.end_time <= \\?\\)\\) ORDER BY id ASC LIMIT \\?").
		WithArgs("activity", "pending", int64(10), sqlmock.AnyArg(), 50).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 7, "activity", "pending"))

	forms, err := repo.FindExpiredPushedPending(context.Background(), 10, 50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(forms) != 1 || forms[0].Id != 42 {
		t.Fatalf("expected one form id=42, got %+v", forms)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestMarkRevokedSQL 断言撤销标记只写 revoked_at 一列，且以 revoked_at IS NULL 保证幂等。
func TestMarkRevokedSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)
	now := time.Now()

	mock.ExpectExec("UPDATE `auditor_form` SET `revoked_at`=\\? WHERE id = \\? AND revoked_at IS NULL").
		WithArgs(now, int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.MarkRevoked(context.Background(), 42, now); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateIfPendingSkipsTerminal 表单已是终态（pass）时，对账不得覆盖写回。
func TestUpdateIfPendingSkipsTerminal(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(42, "pass"))
	// 不期望任何 UPDATE：条件未命中即返回
	mock.ExpectCommit()

	if err := repo.UpdateIfPending(context.Background(), 42, "pending"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateIfPendingUpdatesWhenChanged 表单仍为 pending 且平台给出不同结论时正常写回，
// 并触发 AfterUpdate 推进活动状态。
func TestUpdateIfPendingUpdatesWhenChanged(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subject", "activity_id"}).
			AddRow(42, "pending", "activity", 1001))
	mock.ExpectExec("UPDATE `auditor_form` SET").WillReturnResult(sqlmock.NewResult(0, 1))
	// AfterUpdate 的 pass 分支：仅当活动仍待审核且无未通过审批时才置为 pass
	mock.ExpectExec("UPDATE activity SET is_checking = 'pass' WHERE id = \\? AND is_checking IN \\('pending_auditor','reject'\\) AND replaced_by = 0 AND NOT EXISTS \\( SELECT 1 FROM approvement WHERE activity_id = \\? AND stance != 'pass' \\)").
		WithArgs(int64(1001), int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	if err := repo.UpdateIfPending(context.Background(), 42, "pass"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateIfPendingSkipsWhenUnchanged 平台结论与现值相同（仍为 pending）时不得写库，
// 避免每轮对账反复刷新 updated_at。
func TestUpdateIfPendingSkipsWhenUnchanged(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subject"}).AddRow(42, "pending", "activity"))
	// 不期望任何 UPDATE：状态未变化即返回
	mock.ExpectCommit()

	if err := repo.UpdateIfPending(context.Background(), 42, "pending"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateIfPendingPostSyncsPost 对账把平台结论写回帖子表单时，要经 AfterUpdate 把帖子
// 从 checking 推进到 pass；帖子靠这条路径补齐丢失的回调。
func TestUpdateIfPendingPostSyncsPost(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subject", "activity_id"}).
			AddRow(42, "pending", "post", 1001))
	mock.ExpectExec("UPDATE `auditor_form` SET").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE post SET is_checking = 'pass' WHERE id = \\? AND is_checking IN \\('checking','reject'\\)$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	if err := repo.UpdateIfPending(context.Background(), 42, "pass"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateIfPendingClearsReasonForNonReject 对账写回非 reject 结论时必须清空旧的驳回原因：
// 否则"驳回(有原因) -> 回查无法确认退回 pending（保留原因） -> 对账写回 pass"之后旧原因残留，
// 后续不带原因的 reject 回调会把它当成新的驳回原因展示。
func TestUpdateIfPendingClearsReasonForNonReject(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subject", "activity_id", "reason", "form_url"}).
			AddRow(42, "pending", "activity", 1001, "旧原因", ""))
	mock.ExpectExec("UPDATE `auditor_form` SET").
		WithArgs("activity", int64(1001), "pass", "", "", nil, nil, nil, sqlmock.AnyArg(), sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity SET is_checking = 'pass'").
		WithArgs(int64(1001), int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	if err := repo.UpdateIfPending(context.Background(), 42, "pass"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// captureStdLog 把标准库 log 输出重定向到返回的 buffer，供断言 AfterUpdate 的告警。
// 依赖本包测试不使用 t.Parallel：log.SetOutput 是进程级全局状态，并行用例会互相
// 覆盖输出、造成跨用例串扰。
func captureStdLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

// TestUpdateIfPendingNoWarnWhenActivityAlreadyReject 退回 pending 的表单随后由对账写回 reject 时，
// 活动通常已是 reject（条件更新命中 0 行），属同结论写入，AfterUpdate 不应再打 WARN，
// 否则这条正常路径会持续刷假告警。
func TestUpdateIfPendingNoWarnWhenActivityAlreadyReject(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	buf := captureStdLog(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subject", "activity_id"}).
			AddRow(42, "pending", "activity", 1001))
	mock.ExpectExec("UPDATE `auditor_form` SET").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity SET is_checking = 'reject' WHERE id = \\? AND is_checking IN \\('pending_auditor','pass'\\) AND replaced_by = 0$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT COALESCE\\(is_checking, ''\\) FROM `activity` WHERE id = \\?").
		WithArgs(int64(1001)).
		WillReturnRows(sqlmock.NewRows([]string{"is_checking"}).AddRow("reject"))
	mock.ExpectCommit()

	if err := repo.UpdateIfPending(context.Background(), 42, "reject"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "WARN") {
		t.Fatalf("same-conclusion reconcile write must stay quiet, got log: %s", buf.String())
	}
}

// TestUpdateIfPendingWarnsWhenActivityMissing 活动查不到时 cur 为空串，
// 说明结论没有真正落到活动上，AfterUpdate 必须告警而不是静默当成同结论。
func TestUpdateIfPendingWarnsWhenActivityMissing(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	buf := captureStdLog(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subject", "activity_id"}).
			AddRow(42, "pending", "activity", 1001))
	mock.ExpectExec("UPDATE `auditor_form` SET").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity SET is_checking = 'reject' WHERE id = \\? AND is_checking IN \\('pending_auditor','pass'\\) AND replaced_by = 0$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	// 活动不存在：查询命中 0 行，cur 保持空串
	mock.ExpectQuery("SELECT COALESCE\\(is_checking, ''\\) FROM `activity` WHERE id = \\?").
		WithArgs(int64(1001)).
		WillReturnRows(sqlmock.NewRows([]string{"is_checking"}))
	mock.ExpectCommit()

	if err := repo.UpdateIfPending(context.Background(), 42, "reject"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `is_checking=""`) {
		t.Fatalf("missing activity must WARN with empty is_checking, got log: %s", buf.String())
	}
}

// TestAuditorFormAfterUpdatePassAllowsReject 平台改判为通过时，已驳回的活动要跟着放行：
// pass 分支的 SQL 必须允许 is_checking 从 reject 迁移，且保留"送审人不全为 pass 则不放行"的守卫。
func TestAuditorFormAfterUpdatePassAllowsReject(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	// 活动已驳回（reject），平台再次回调把表单改成 pass
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 7, "activity", "reject"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pass", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity SET is_checking = 'pass' WHERE id = \\? AND is_checking IN \\('pending_auditor','reject'\\) AND replaced_by = 0 AND NOT EXISTS \\( SELECT 1 FROM approvement WHERE activity_id = \\? AND stance != 'pass' \\)$").
		WithArgs(int64(7), int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "pass", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditorFormAfterUpdateRejectDemotesPass 平台把已通过的活动改判不通过时，
// reject 分支必须允许 pass -> reject（下架），否则平台显示不通过而用户侧仍可见。
func TestAuditorFormAfterUpdateRejectDemotesPass(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 7, "activity", "pass"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("reject", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity SET is_checking = 'reject' WHERE id = \\? AND is_checking IN \\('pending_auditor','pass'\\) AND replaced_by = 0$").
		WithArgs(int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "reject", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateIfPendingMissingIsIdempotent 表单行已被删除时，对账更新应幂等成功（与 Update 一致），
// 避免对已删行报错刷日志。
func TestUpdateIfPendingMissingIsIdempotent(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectCommit()

	if err := repo.UpdateIfPending(context.Background(), 42, "pass"); err != nil {
		t.Fatalf("missing form on reconcile update must be idempotent success, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestParkAsPendingSQL 条件命中时只写 status（updated_at 由 GORM 自动维护），
// 不触碰 reason/pushed_at/claimed_at，避免回查抖动清空驳回原因或冲掉上传信息。
func TestParkAsPendingSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectExec("^UPDATE `auditor_form` SET `status`=\\?,`updated_at`=\\? WHERE id = \\? AND status = \\?$").
		WithArgs("pending", sqlmock.AnyArg(), int64(42), "reject").
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.ParkAsPending(context.Background(), 42, "reject"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestParkAsPendingSkipsWhenAlreadyPending 条件未命中且当前已是 pending（另一个回调先 park 了），
// 视为幂等成功。同时确认退回 pending 不会触发活动同步。
func TestParkAsPendingSkipsWhenAlreadyPending(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectExec("^UPDATE `auditor_form` SET `status`=\\?,`updated_at`=\\? WHERE id = \\? AND status = \\?$").
		WithArgs("pending", sqlmock.AnyArg(), int64(42), "reject").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT `status` FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("pending"))

	if err := repo.ParkAsPending(context.Background(), 42, "reject"); err != nil {
		t.Fatalf("rows affected=0 must be idempotent success, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestParkAsPendingKeepsConcurrentConclusion 回查期间结论被并发写入（reject -> pass）时，
// 不能把 pass 覆盖成 pending，返回冲突让平台重试。
func TestParkAsPendingKeepsConcurrentConclusion(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectExec("^UPDATE `auditor_form` SET `status`=\\?,`updated_at`=\\? WHERE id = \\? AND status = \\?$").
		WithArgs("pending", sqlmock.AnyArg(), int64(42), "reject").
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT `status` FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"status"}).AddRow("pass"))

	if err := repo.ParkAsPending(context.Background(), 42, "reject"); !errors.Is(err, ErrAuditorParkConflict) {
		t.Fatalf("err = %v, want ErrAuditorParkConflict", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditorFormAfterUpdatePassesPost 帖子回调通过时把帖子从 checking 推进到 pass；
// 只允许从 checking 迁移，保证迟到/重复回调不会改写已有结论。
func TestAuditorFormAfterUpdatePassesPost(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 1001, "post", "pending"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pass", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE post SET is_checking = 'pass' WHERE id = \\? AND is_checking IN \\('checking','reject'\\)$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "pass", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditorFormAfterUpdateRejectDemotesPost 平台把已通过的帖子改判不通过时，
// 帖子必须下架：SQL 要允许 pass -> reject，否则平台显示驳回而用户侧仍可见。
func TestAuditorFormAfterUpdateRejectDemotesPost(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 1001, "post", "pass"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("reject", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE post SET is_checking = 'reject' WHERE id = \\? AND is_checking IN \\('checking','pass'\\)$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "reject", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditorFormAfterUpdatePostWarnsOnDivergence 结论文本没命中、且帖子当前状态既不是目标值
// 也不是空（例如历史遗留的其他审核状态）时，不能静默当成"已落库"：要告警，
// 否则这类分歧只能靠用户投诉发现。
func TestAuditorFormAfterUpdatePostWarnsOnDivergence(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	buf := captureStdLog(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 1001, "post", "pending"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pass", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE post SET is_checking = 'pass' WHERE id = \\? AND is_checking IN \\('checking','reject'\\)$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT COALESCE\\(is_checking, ''\\) FROM `post` WHERE id = \\?").
		WithArgs(int64(1001)).
		WillReturnRows(sqlmock.NewRows([]string{"is_checking"}).AddRow("pending_auditor"))

	if err := repo.Update(context.Background(), 42, "pass", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `post is_checking="pending_auditor"`) {
		t.Fatalf("diverged post must WARN with the actual status, got log: %s", buf.String())
	}
}

// TestAuditorFormAfterUpdatePostMissingIsSilent 帖子已删除时回调命中 0 行属于正常路径，不告警。
func TestAuditorFormAfterUpdatePostMissingIsSilent(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	buf := captureStdLog(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 1001, "post", "pending"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("reject", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE post SET is_checking = 'reject' WHERE id = \\? AND is_checking IN \\('checking','pass'\\)$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT COALESCE\\(is_checking, ''\\) FROM `post` WHERE id = \\?").
		WithArgs(int64(1001)).
		WillReturnRows(sqlmock.NewRows([]string{"is_checking"}))

	if err := repo.Update(context.Background(), 42, "reject", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "WARN") {
		t.Fatalf("missing post must not WARN, got log: %s", buf.String())
	}
}

// TestAuditorFormAfterUpdatePostPendingKeepsStatus 平台把表单重置为 pending 时，
// 帖子没有重送流程，不能因此退回审核中（否则已发布帖子会无端消失）；
// 状态机对 pending 不写库（平台重置由回调入口收敛，见 updatePostStatus）。
func TestAuditorFormAfterUpdatePostPendingKeepsStatus(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 1001, "post", "reject"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pending", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	if err := repo.Update(context.Background(), 42, "pending", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditorFormAfterUpdatePassBlockedForReplacedActivity 被新申请替代的旧活动即使平台改判通过
// 也不重新上架：pass 分支的 SQL 必须带 replaced_by = 0。条件不满足时命中 0 行，活动保持原结论。
func TestAuditorFormAfterUpdatePassBlockedForReplacedActivity(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	buf := captureStdLog(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 7, "activity", "reject"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pass", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	// replaced_by 非 0 时条件不成立：UPDATE 命中 0 行，活动仍是 reject
	mock.ExpectExec("UPDATE activity SET is_checking = 'pass' WHERE id = \\? AND is_checking IN \\('pending_auditor','reject'\\) AND replaced_by = 0 AND NOT EXISTS \\( SELECT 1 FROM approvement WHERE activity_id = \\? AND stance != 'pass' \\)$").
		WithArgs(int64(7), int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT COALESCE\\(is_checking, ''\\) FROM `activity` WHERE id = \\?").
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"is_checking"}).AddRow("reject"))

	if err := repo.Update(context.Background(), 42, "pass", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	// 表单已 pass、活动仍 reject：结论没落到活动上，必须告警而不是静默
	if !strings.Contains(buf.String(), "WARN") {
		t.Fatalf("replaced activity not promoted must WARN, got log: %s", buf.String())
	}
}

// TestAuditorFormAfterUpdatePendingResetsActivity 平台把条目重置为未审核时，
// 已出结论（pass/reject）的活动必须退回 pending_auditor；被替代的旧活动不再参与流转。
func TestAuditorFormAfterUpdatePendingResetsActivity(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 7, "activity", "pass"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pending", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity SET is_checking = 'pending_auditor' WHERE id = \\? AND is_checking IN \\('pass','reject'\\) AND replaced_by = 0$").
		WithArgs(int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "pending", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditorFormAfterUpdatePendingNoWarnWhenAlreadyChecking 活动已经回到 pending_auditor
// （例如重复的重置回调）时命中 0 行属同结论写入，不得告警。
func TestAuditorFormAfterUpdatePendingNoWarnWhenAlreadyChecking(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	buf := captureStdLog(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 7, "activity", "pass"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pending", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity SET is_checking = 'pending_auditor' WHERE id = \\? AND is_checking IN \\('pass','reject'\\) AND replaced_by = 0$").
		WithArgs(int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT COALESCE\\(is_checking, ''\\) FROM `activity` WHERE id = \\?").
		WithArgs(int64(7)).
		WillReturnRows(sqlmock.NewRows([]string{"is_checking"}).AddRow("pending_auditor"))

	if err := repo.Update(context.Background(), 42, "pending", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "WARN") {
		t.Fatalf("same-conclusion reset must stay quiet, got log: %s", buf.String())
	}
}

// TestUpdateAuditorFormMissingIsIdempotent 表单行已消失时，迟到的审核回调应视为幂等成功，
// 而不是报错让平台无休止重试。
func TestUpdateAuditorFormMissingIsIdempotent(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(9), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	if err := repo.Update(context.Background(), 9, "pass", ""); err != nil {
		t.Fatalf("missing form on update must be idempotent success, got %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditorFormFindByIDSQL 断言按 id 回查表单。
func TestAuditorFormFindByIDSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(9), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject"}).AddRow(9, 1001, "post"))

	form, err := repo.FindByID(context.Background(), 9)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if form.Id != 9 {
		t.Fatalf("expected form 9, got %d", form.Id)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateAuditorFormWritesReason 回调带的原因必须与状态一起落库。
func TestUpdateAuditorFormWritesReason(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "subject", "activity_id", "status"}).
			AddRow(42, "activity", 7, "pending"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("reject", "资料不全", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	// 拒绝状态会经 AuditorForm.AfterUpdate 把活动推进为 is_checking='reject'
	mock.ExpectExec("UPDATE activity").WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "reject", "资料不全"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateAuditorFormKeepsReasonOnEmptyRejectMsg 驳回回调不带原因时保留已有原因，
// 避免第二次 reject 回调把第一次写入的原因冲成空串。
func TestUpdateAuditorFormKeepsReasonOnEmptyRejectMsg(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "subject", "activity_id", "status", "reason"}).
			AddRow(42, "activity", 7, "pending", "资料不全"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("reject", "资料不全", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity").WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "reject", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateAuditorFormClearsReasonWhenNotReject 非 reject 状态清空原因：
// 平台把条目重置为 pending 后会保留旧原因，若随后 reject 回调丢失、由对账改回 reject，
// 旧原因会被当成当前原因展示。重置同时把已出结论的活动退回 pending_auditor。
func TestUpdateAuditorFormClearsReasonWhenNotReject(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "subject", "activity_id", "status", "reason"}).
			AddRow(42, "activity", 7, "reject", "旧原因"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pending", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity SET is_checking = 'pending_auditor'").
		WithArgs(int64(7)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "pending", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateAuditorFormDoesNotWriteUploadColumns 回调更新只写结论列，不得用读到的旧快照覆盖
// pushed_at / claimed_at：与上传并发时会把已推送表单改回未推送，或误清他人的上传占用。
func TestUpdateAuditorFormDoesNotWriteUploadColumns(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)
	pushedAt := time.Now().Add(-time.Hour)
	claimedAt := time.Now().Add(-time.Minute)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "subject", "activity_id", "status", "reason", "pushed_at", "claimed_at"}).
			AddRow(42, "activity", 7, "pending", "", pushedAt, claimedAt))
	// SQL 只含 status/reason/updated_at 三列；若带上 pushed_at 或 claimed_at 该断言会失败。
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pass", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE activity").WillReturnResult(sqlmock.NewResult(0, 1))

	if err := repo.Update(context.Background(), 42, "pass", ""); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestFindReasonsByActivityIDsSQL 批量查原因只取拒绝状态的表单，返回目标 id -> reason；subject 区分活动与帖子。
func TestFindReasonsByActivityIDsSQL(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT `activity_id`,`reason` FROM `auditor_form` WHERE subject = \\? AND status = \\? AND activity_id IN \\(\\?,\\?\\)").
		WithArgs("activity", "reject", int64(7), int64(8)).
		WillReturnRows(sqlmock.NewRows([]string{"activity_id", "reason"}).
			AddRow(7, "资料不全").
			AddRow(8, ""))

	reasons, err := repo.FindReasonsBySubjectIDs(context.Background(), model.SubjectActivity, []int64{7, 8})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reasons[7] != "资料不全" {
		t.Fatalf("expected reason for 7, got %+v", reasons)
	}
	if reason, ok := reasons[8]; !ok || reason != "" {
		t.Fatalf("expected empty reason for 8 to be present, got %+v", reasons)
	}
	if len(reasons) != 2 {
		t.Fatalf("expected 2 reasons, got %+v", reasons)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestFindReasonsByActivityIDsEmpty 空 ids 不得发 SQL，直接返回空 map。
func TestFindReasonsByActivityIDsEmpty(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	reasons, err := repo.FindReasonsBySubjectIDs(context.Background(), model.SubjectPost, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if reasons == nil || len(reasons) != 0 {
		t.Fatalf("expected empty non-nil map, got %+v", reasons)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditorFormAfterUpdatePostStatusQueryFails 帖子结论命中 0 行、又读不到帖子当前状态时，
// 必须让整条结论回滚（返回 error 交给平台重试/对账），不能留下"表单已通过、帖子没动"的分歧。
func TestAuditorFormAfterUpdatePostStatusQueryFails(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\? ORDER BY `auditor_form`.`id` LIMIT \\?").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "activity_id", "subject", "status"}).
			AddRow(42, 1001, "post", "pending"))
	mock.ExpectExec("UPDATE `auditor_form` SET `status`=\\?,`reason`=\\?,`updated_at`=\\? WHERE `id` = \\?").
		WithArgs("pass", "", sqlmock.AnyArg(), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE post SET is_checking = 'pass' WHERE id = \\? AND is_checking IN \\('checking','reject'\\)$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("SELECT COALESCE\\(is_checking, ''\\) FROM `post` WHERE id = \\?").
		WithArgs(int64(1001)).
		WillReturnError(errors.New("db down"))

	if err := repo.Update(context.Background(), 42, "pass", ""); err == nil {
		t.Fatalf("expected error so the whole conclusion rolls back")
	}
}

// TestPostCheckingVisibleBindsBothParams 锁住"多返回值调用不能直接塞进 Where"：
// Where(f()) 会把 f 返回的 []any 当成一个参数，GORM 再把它展开成 (?,?)，占位符与参数
// 就对不上了（sqlmock 不校验占位符数量，只有真实数据库才会报错）。这里用 DryRun 直接看
// 生成的 SQL 与参数个数。
func TestPostCheckingVisibleBindsBothParams(t *testing.T) {
	gdb, _ := newPostGormForTest(t)

	cases := []struct{ effect, want string }{
		{config.EffectFast, "p.is_checking != ?"},
		{config.EffectSlow, "p.is_checking = ?"},
	}
	for _, tc := range cases {
		cond, args := postCheckingVisible(tc.effect, "p", "S_viewer")
		stmt := gdb.Session(&gorm.Session{DryRun: true}).Where(cond, args...).Find(&model.Post{}).Statement
		sql := stmt.SQL.String()
		if strings.Contains(sql, "(?,?)") {
			t.Fatalf("effect=%s: 参数被当成一个切片展开成了 (?,?)，SQL=%s", tc.effect, sql)
		}
		if !strings.Contains(sql, tc.want+" OR p.student_id = ?") {
			t.Fatalf("effect=%s: 条件不符合预期，SQL=%s", tc.effect, sql)
		}
		if len(stmt.Vars) != 2 {
			t.Fatalf("effect=%s: 期望绑定 2 个参数，实际 %d 个", tc.effect, len(stmt.Vars))
		}
	}
}

// TestUpdateIfUnchangedCAS 回调落库用"回查前读到的状态"做版本：状态已被并发改写时不落库。
func TestUpdateIfUnchangedCAS(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subject", "activity_id"}).
			AddRow(42, "reject", "post", 1001))
	mock.ExpectCommit()

	applied, err := repo.UpdateIfUnchanged(context.Background(), 42, "pending", "pass", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if applied {
		t.Fatalf("stale conclusion must not be applied when the form status changed concurrently")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestUpdateIfUnchangedAppliesWhenStatusMatches 状态与回查前一致时才写入，并经 AfterUpdate 推进帖子。
func TestUpdateIfUnchangedAppliesWhenStatusMatches(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status", "subject", "activity_id"}).
			AddRow(42, "pending", "post", 1001))
	mock.ExpectExec("UPDATE `auditor_form` SET").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE post SET is_checking = 'pass' WHERE id = \\? AND is_checking IN \\('checking','reject'\\)$").
		WithArgs(int64(1001)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	applied, err := repo.UpdateIfUnchanged(context.Background(), 42, "pending", "pass", "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !applied {
		t.Fatalf("expected the conclusion to be applied")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAuditFilterBindsAllPlaceholders 覆盖真实 DAO 方法的"占位符个数 == 绑定参数个数"。
// 只断言 helper 是守错层：Where(f()) 这类写法会把返回的 []any 当成一个参数、再被 GORM
// 展开成 (?,?)，出问题的是调用点，而 sqlmock 的宽松 SQL 正则抓不到（只有真实数据库会报错）。
// 这里用 DryRun 把 SQL 与参数都取出来，逐条比对数量，比断言 SQL 文本耐久。
func TestAuditFilterBindsAllPlaceholders(t *testing.T) {
	capture := func(t *testing.T) (*gorm.DB, *[]*gorm.Statement) {
		t.Helper()
		gdb, _ := newPostGormForTest(t)
		var stmts []*gorm.Statement
		if err := gdb.Callback().Query().After("gorm:query").Register("capture_stmt", func(tx *gorm.DB) {
			stmts = append(stmts, tx.Statement)
		}); err != nil {
			t.Fatalf("register capture callback: %v", err)
		}
		return gdb.Session(&gorm.Session{DryRun: true}), &stmts
	}

	assertBinds := func(t *testing.T, name string, stmts []*gorm.Statement) {
		t.Helper()
		if len(stmts) == 0 {
			t.Fatalf("%s: 没有捕获到 SQL", name)
		}
		for _, stmt := range stmts {
			sql := stmt.SQL.String()
			if n := strings.Count(sql, "?"); n != len(stmt.Vars) {
				t.Fatalf("%s: 占位符 %d 个、绑定 %d 个，SQL=%s", name, n, len(stmt.Vars), sql)
			}
		}
	}

	t.Run("FindVisiblePostById", func(t *testing.T) {
		db, stmts := capture(t)
		pd := &PostDao{db: db, effect: config.EffectSlow, l: logger.NewLoggerSet().Post}
		if _, err := pd.FindVisiblePostById(context.Background(), 1001, "S_viewer"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertBinds(t, "FindVisiblePostById", *stmts)
	})

	t.Run("GetUserLikedPostIds", func(t *testing.T) {
		db, stmts := capture(t)
		id := &InteractionDao{db: db, effect: config.EffectSlow, l: logger.NewLoggerSet().Interaction}
		if _, err := id.GetUserLikedPostIds(context.Background(), 9, "S_viewer", 1, 10); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertBinds(t, "GetUserLikedPostIds", *stmts)
	})

	t.Run("AccessiblePostBatch", func(t *testing.T) {
		db, stmts := capture(t)
		fd := &FeedDao{db: db, effect: config.EffectSlow, l: logger.NewLoggerSet().Feed}
		if _, err := fd.AccessiblePostBatch(context.Background(), "S_viewer", []int64{1001, 1002}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		assertBinds(t, "AccessiblePostBatch", *stmts)
	})
}

// TestUpdateIfUnchangedMissingRowReturnsSentinel 回查不到表单行时返回独立哨兵，
// 不要和"状态被并发改写"混成同一个 applied=false，否则日志会指向错误的原因。
func TestUpdateIfUnchangedMissingRowReturnsSentinel(t *testing.T) {
	repo, mock := newAuditorDaoForTest(t)

	mock.ExpectBegin()
	mock.ExpectQuery("SELECT \\* FROM `auditor_form` WHERE id = \\?.*FOR UPDATE").
		WithArgs(int64(42), 1).
		WillReturnError(gorm.ErrRecordNotFound)
	mock.ExpectRollback()

	applied, err := repo.UpdateIfUnchanged(context.Background(), 42, "pending", "pass", "")
	if applied || !errors.Is(err, ErrAuditorFormMissing) {
		t.Fatalf("expected missing-form sentinel, got applied=%v err=%v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
