package dao

import (
	"context"
	"errors"
	"time"

	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/pkg/logger"
	"github.com/raiki02/EG/tools"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type AuditorRepository interface {
	Insert(c context.Context, activityId int64, formUrl string, sub string) (*model.AuditorForm, error)
	Update(c context.Context, formId int64, status string, reason string) error
	UpdateIfUnchanged(c context.Context, formId int64, expected, status, reason string) (bool, error)
	FindReasonsBySubjectIDs(c context.Context, subject string, ids []int64) (map[int64]string, error)
	FindByActivity(c context.Context, activityId int64, sub string) (model.AuditorForm, error)
	MarkPushed(c context.Context, formId int64, pushedAt time.Time) error
	ResetPushed(c context.Context, formId int64) (bool, error)
	PostIsChecking(c context.Context, postId int64) (bool, error)
	ClaimForUpload(c context.Context, formId int64, now, leaseUntil time.Time) (bool, error)
	ReleaseClaim(c context.Context, formId int64, leaseUntil time.Time) error
	FindPushedPending(c context.Context, afterID int64, limit int) ([]model.AuditorForm, error)
	FindExpiredPushedPending(c context.Context, afterID int64, limit int) ([]model.AuditorForm, error)
	FindOrphanPendingPostForms(c context.Context, afterID int64, limit int) ([]model.AuditorForm, error)
	MarkRevoked(c context.Context, formId int64, revokedAt time.Time) error
	UpdateIfPending(c context.Context, formId int64, status string) error
	ParkAsPending(c context.Context, formId int64, observedStatus string) error
	FindByID(c context.Context, formId int64) (model.AuditorForm, error)
}
type AuditorRepo struct {
	db *gorm.DB

	l *zap.Logger
}

func NewAuditorRepo(db *gorm.DB, l *logger.LoggerSet) AuditorRepository {
	return &AuditorRepo{
		db: db,
		l:  l.Auditor.Named("dao"),
	}
}

func (a *AuditorRepo) Insert(c context.Context, activityId int64, formUrl string, sub string) (*model.AuditorForm, error) {
	form := model.AuditorForm{
		Id:         tools.MustGenerateID(),
		ActivityId: activityId,
		FormUrl:    formUrl,
		Subject:    sub,
	}
	if err := a.db.WithContext(c).Create(&form).Error; err != nil {
		return nil, err
	}

	return &form, nil
}

// UpdateIfUnchanged 以"回查平台前读到的状态"为版本做比较并交换：只有表单当前状态仍为
// expected 时才写入新结论。用于回调入口"先回查平台、再落库"的路径，避免并发下迟到的
// 旧回调覆盖更新的结论（例如把刚被驳回的帖子重新发布）。
// 返回 false 表示有别的写入已经改过这行，本次结论视为过期、不再应用。
// 事务内加行锁读取，写库仍走 Save 以触发 AfterUpdate 同步目标。
func (a *AuditorRepo) UpdateIfUnchanged(c context.Context, formId int64, expected, status, reason string) (bool, error) {
	var applied bool
	err := a.db.WithContext(c).Transaction(func(tx *gorm.DB) error {
		var form model.AuditorForm
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", formId).First(&form).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				// 与"状态被并发改写"区分开：这里没有可写的行，交由调用方按幂等成功处理。
				return ErrAuditorFormMissing
			}
			a.l.Error("auditor form not found on conditional update", zap.Error(err), zap.Int64("formId", formId))
			return err
		}
		if form.Status != expected {
			return nil
		}
		form.Status = status
		if status == model.StanceReject {
			if reason != "" {
				form.Reason = reason
			}
		} else {
			form.Reason = ""
		}
		if err := tx.Save(&form).Error; err != nil {
			a.l.Error("failed to update auditor form conditionally", zap.Error(err), zap.Int64("formId", formId))
			return err
		}
		applied = true
		return nil
	})
	return applied, err
}

// ErrAuditorFormMissing 表示按 id 回查不到表单行：平台回调指向了已被清理的本地行。
var ErrAuditorFormMissing = errors.New("auditor form missing")

// Update 无条件写入回调结论，读行与写库之间没有锁。
// 只用于活动路径：活动侧有"回查平台 + 本地已一致即跳过"兜着，且没有帖子那种
// "改判通过即重新发布"的可见性后果。帖子的回调必须走 UpdateIfUnchanged（比较并交换），
// 否则并发下迟到的旧结论会覆盖更新的结论。
func (a *AuditorRepo) Update(c context.Context, formId int64, status string, reason string) error {
	var form model.AuditorForm
	if err := a.db.WithContext(c).Model(&model.AuditorForm{}).Where("id = ?", formId).First(&form).Error; err != nil {
		// 回调查不到本地表单行：hook_id 与本地行对不上、或表单已被清理，都会落在这里。
		// 均返回成功（避免平台无休止重试），但升到 Warn 以便观测异常回调，而非静默 Info。
		if errors.Is(err, gorm.ErrRecordNotFound) {
			a.l.Warn("auditor form not found on update, treated as success", zap.Int64("formId", formId), zap.String("status", status))
			return nil
		}
		a.l.Error("auditor form not found", zap.Error(err))
		return err
	}
	prevStatus := form.Status
	form.Status = status
	// 原因只服务当前结论：非 reject 时清空，避免条目重置/对账把上一轮的旧原因当成当前原因展示；
	// 批量查询已按 status='reject' 过滤，清空不损失展示。
	// reject 回调可能不带原因（人工审核常见），空串不覆盖已有原因，避免把第一次写入的原因冲掉。
	if status == model.StanceReject {
		if reason != "" {
			form.Reason = reason
		}
	} else {
		form.Reason = ""
	}
	// 只写结论相关列：回调与上传并发时，读全行再 Save 会用旧快照覆盖 pushed_at/claimed_at，
	// 使已推送表单被当作未推送或占用被误清。
	if err := a.db.WithContext(c).Model(&form).Select("Status", "Reason").Updates(&form).Error; err != nil {
		a.l.Error("failed to update auditor form", zap.Error(err))
		return err
	}
	// 结论发生迁移时记录旧状态：回调没有顺序/版本号，reject 被改判为 pass 需要能从日志还原是谁盖了谁。
	if prevStatus != "" && prevStatus != status {
		if prevStatus == model.StanceReject && status == model.StancePass {
			a.l.Warn("auditor form transitioned reject -> pass by callback",
				zap.Int64("formId", formId), zap.Int64("activityId", form.ActivityId),
				zap.String("from", prevStatus), zap.String("to", status))
		} else {
			a.l.Info("auditor form status changed by callback",
				zap.Int64("formId", formId), zap.Int64("activityId", form.ActivityId),
				zap.String("from", prevStatus), zap.String("to", status))
		}
	}
	return nil
}

// FindReasonsBySubjectIDs 批量返回审核原因（目标 id -> reason，空串也返回），
// subject 区分活动与帖子，供列表接口一次取全，避免逐条查询。ids 为空时不发 SQL。
func (a *AuditorRepo) FindReasonsBySubjectIDs(c context.Context, subject string, ids []int64) (map[int64]string, error) {
	reasons := make(map[int64]string, len(ids))
	if len(ids) == 0 {
		return reasons, nil
	}

	var forms []model.AuditorForm
	if err := a.db.WithContext(c).
		Select("activity_id", "reason").
		Where("subject = ? AND status = ? AND activity_id IN ?", subject, model.StanceReject, ids).
		Find(&forms).Error; err != nil {
		a.l.Error("failed to find auditor reasons", zap.Error(err))
		return nil, err
	}
	for _, form := range forms {
		reasons[form.ActivityId] = form.Reason
	}
	return reasons, nil
}

func (a *AuditorRepo) FindByActivity(c context.Context, activityId int64, sub string) (model.AuditorForm, error) {
	var form model.AuditorForm
	err := a.db.WithContext(c).
		Where("activity_id = ? AND subject = ?", activityId, sub).
		First(&form).Error
	return form, err
}

func (a *AuditorRepo) MarkPushed(c context.Context, formId int64, pushedAt time.Time) error {
	res := a.db.WithContext(c).Model(&model.AuditorForm{}).
		Where("id = ? AND pushed_at IS NULL", formId).
		Updates(map[string]interface{}{"pushed_at": pushedAt, "claimed_at": nil})
	if res.Error != nil {
		a.l.Error("failed to mark auditor form pushed", zap.Error(res.Error), zap.Int64("formId", formId))
		return res.Error
	}
	if res.RowsAffected == 0 {
		// 条件未命中：表单不存在，或已被其它执行者标记（幂等成功）。
		var form model.AuditorForm
		if err := a.db.WithContext(c).Select("pushed_at").Where("id = ?", formId).First(&form).Error; err != nil {
			a.l.Error("failed to reload auditor form after mark", zap.Error(err), zap.Int64("formId", formId))
			return err
		}
		if form.PushedAt == nil {
			a.l.Error("auditor form mark pushed matched no row but pushed_at still null", zap.Int64("formId", formId))
			return errors.New("auditor form not marked pushed")
		}
		a.l.Info("auditor form already pushed, treated as success", zap.Int64("formId", formId))
	}
	return nil
}

// ClaimForUpload 以条件更新原子占用一条未推送表单的上传权（租约）。
// 抢占条件：未推送、未被撤销、且无人持有或租约已过期。返回是否获得占用。
// 必须排除已撤销：帖子删除后孤儿撤销会把还没推送的表单标成 revoked_at，
// 此时仍在跑旧列表的 worker 若还能 claim，就会把已删内容重新推上平台，
// 而之后没有任何扫描会再选中这行（对账要求帖子存在，孤儿扫描要求 revoked_at 为空）。
func (a *AuditorRepo) ClaimForUpload(c context.Context, formId int64, now, leaseUntil time.Time) (bool, error) {
	res := a.db.WithContext(c).Model(&model.AuditorForm{}).
		Where("id = ? AND pushed_at IS NULL AND revoked_at IS NULL AND (claimed_at IS NULL OR claimed_at <= ?)", formId, now).
		Update("claimed_at", leaseUntil)
	if res.Error != nil {
		a.l.Error("failed to claim auditor form for upload", zap.Error(res.Error), zap.Int64("formId", formId))
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// ResetPushed 清掉已推送标记，让该表单重新进入待送审队列（平台条目丢失后的自愈路径）。
// 返回 false 表示没有重新排队：表单已出结论/已被撤销，或目标帖子已不在 checking
// （送审 worker 只扫 checking，清掉 pushed_at 后不会被任何人重新捞出，不能谎报已重推）。
// 上传请求带的是同一个 form.Id，平台若已有条目会返回"已存在"，由 UploadForm 回查收敛，
// 故重推是幂等的；对账十分钟一轮，重推频率天然受限。
func (a *AuditorRepo) ResetPushed(c context.Context, formId int64) (bool, error) {
	res := a.db.WithContext(c).Model(&model.AuditorForm{}).
		Where("id = ? AND status = ? AND revoked_at IS NULL", formId, "pending").
		Where("EXISTS (SELECT 1 FROM post p WHERE p.id = auditor_form.activity_id AND p.is_checking = ?)", "checking").
		UpdateColumn("pushed_at", nil)
	if res.Error != nil {
		a.l.Error("failed to reset auditor form pushed flag", zap.Error(res.Error), zap.Int64("formId", formId))
		return false, res.Error
	}
	return res.RowsAffected > 0, nil
}

// PostIsChecking 回查帖子是否仍处于审核中；帖子不存在或已出结论都返回 false。
// 用于判断"平台把表单重置为待审"时该重推还是该关闭：只有仍在审核中的帖子才有人会重推。
func (a *AuditorRepo) PostIsChecking(c context.Context, postId int64) (bool, error) {
	var state string
	err := a.db.WithContext(c).Model(&model.Post{}).Select("COALESCE(is_checking, '')").Where("id = ?", postId).Scan(&state).Error
	if err != nil {
		return false, err
	}
	return state == "checking", nil
}

// ReleaseClaim 释放占用，仅当占用值仍为本次持有的租约值时生效，
// 避免误清其它执行者后来建立的新占用。
func (a *AuditorRepo) ReleaseClaim(c context.Context, formId int64, leaseUntil time.Time) error {
	if err := a.db.WithContext(c).Model(&model.AuditorForm{}).
		Where("id = ? AND claimed_at = ?", formId, leaseUntil).
		Update("claimed_at", nil).Error; err != nil {
		a.l.Error("failed to release auditor form claim", zap.Error(err), zap.Int64("formId", formId))
		return err
	}
	return nil
}

// FindPushedPending 按 id 游标分批返回"已推送但平台仍未给结论"的表单，
// 供定时对账分批回查（回调可能丢失，导致表单永久停在 pending）。
// 以 id 升序、取 id > afterID 的前 limit 条；调用方处理完后推进游标，取完回绕。
// 只取目标仍可能需要结论的表单：活动已过期的不取（在所有列表都不可见，结论没有意义），
// 帖子只取仍在 checking 的。
// 不纳入"帖子已 pass、表单仍 pending"的遗留行（只可能来自"帖子免审核"时期）：那批行
// 是每次部署都会追溯审核存量公开内容，且平台不结论时会变成永久轮询；要处理应作为一次性
// 运维动作显式做，而不是让对账在部署瞬间改变已发布内容的可见性。
// 也排除已被撤销任务标记的表单：它们已不需要结论，继续回查只会重复告警。
func (a *AuditorRepo) FindPushedPending(c context.Context, afterID int64, limit int) ([]model.AuditorForm, error) {
	var forms []model.AuditorForm
	err := a.db.WithContext(c).
		Where("pushed_at IS NOT NULL AND status = ? AND revoked_at IS NULL AND id > ?", "pending", afterID).
		Where("(subject = ? AND EXISTS (SELECT 1 FROM activity a WHERE a.id = auditor_form.activity_id AND a.end_time > ?)) OR (subject = ? AND EXISTS (SELECT 1 FROM post p WHERE p.id = auditor_form.activity_id AND p.is_checking = ?))",
			model.SubjectActivity, time.Now(), model.SubjectPost, "checking").
		Order("id ASC").
		Limit(limit).
		Find(&forms).Error
	if err != nil {
		a.l.Error("failed to find pushed pending auditor forms", zap.Error(err))
		return nil, err
	}
	return forms, nil
}

// FindOrphanPendingPostForms 按 id 游标分批捞出"帖子已不存在、平台仍停在 pending"的帖子审核表单（孤儿）。
// 帖子为硬删除，故 subject='post' 且 post 表无对应 id 精确等价于"帖子已被删"，
// 用作待撤销队列，无需额外状态列。
// 只取 pending：已出结论的表单在平台上保留审核记录，删除帖子不应连记录一并抹掉。
func (a *AuditorRepo) FindOrphanPendingPostForms(c context.Context, afterID int64, limit int) ([]model.AuditorForm, error) {
	var forms []model.AuditorForm
	err := a.db.WithContext(c).
		Where("subject = ? AND status = ? AND revoked_at IS NULL AND id > ?", model.SubjectPost, "pending", afterID).
		Where("NOT EXISTS (SELECT 1 FROM post p WHERE p.id = auditor_form.activity_id)").
		Order("id ASC").
		Limit(limit).
		Find(&forms).Error
	if err != nil {
		a.l.Error("failed to find orphan pending post auditor forms", zap.Error(err))
		return nil, err
	}
	return forms, nil
}

// FindExpiredPushedPending 按 id 游标分批返回"已推送、平台仍 pending、但所属活动已过期"的活动表单，
// 供定时任务撤销这些已经没有展示意义的平台审核条目。
// 与 FindPushedPending 互补：那边只回查未过期活动，这边只取已过期的，互不重叠。
// 活动已不在本地存在（表单指向的活动被删）时 EXISTS 不命中，不纳入撤销范围。
// 已撤销的行（revoked_at 非空）不再返回，避免每小时重复回查平台。
func (a *AuditorRepo) FindExpiredPushedPending(c context.Context, afterID int64, limit int) ([]model.AuditorForm, error) {
	var forms []model.AuditorForm
	err := a.db.WithContext(c).
		Where("subject = ? AND status = ? AND pushed_at IS NOT NULL AND revoked_at IS NULL AND id > ?", model.SubjectActivity, "pending", afterID).
		Where("EXISTS (SELECT 1 FROM activity a WHERE a.id = auditor_form.activity_id AND a.end_time <= ?)", time.Now()).
		Order("id ASC").
		Limit(limit).
		Find(&forms).Error
	if err != nil {
		a.l.Error("failed to find expired pushed pending auditor forms", zap.Error(err))
		return nil, err
	}
	return forms, nil
}

// MarkRevoked 记录该表单的平台条目已被过期撤销，写入 revoked_at 后其不再进入撤销扫描。
// 只写这一列：审核状态与其它字段保留原值，本地行留作记录，也不触发 AfterUpdate 推进活动。
// 条件 revoked_at IS NULL 让并发/重试只保留第一次的撤销时间；条件未命中视为已完成。
func (a *AuditorRepo) MarkRevoked(c context.Context, formId int64, revokedAt time.Time) error {
	res := a.db.WithContext(c).Model(&model.AuditorForm{}).
		Where("id = ? AND revoked_at IS NULL", formId).
		UpdateColumn("revoked_at", revokedAt)
	if res.Error != nil {
		a.l.Error("failed to mark auditor form revoked", zap.Error(res.Error), zap.Int64("formId", formId))
		return res.Error
	}
	return nil
}

// UpdateIfPending 仅在表单当前仍为 pending 时更新状态，避免对账用平台过期结果覆盖
// 回调已写入的终态（pass/reject）。条件未命中（已被回调更新）时视为无需处理，返回 nil。
// 在事务内对行加锁，使"读当前状态 -> 写回"对同一行的并发回调写入原子，消除 TOCTOU。
// 平台结论与现值一致时不写库；状态确有变化时仍走 Save，以触发 AuditorForm.AfterUpdate 推进活动。
func (a *AuditorRepo) UpdateIfPending(c context.Context, formId int64, status string) error {
	return a.db.WithContext(c).Transaction(func(tx *gorm.DB) error {
		var form model.AuditorForm
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", formId).First(&form).Error; err != nil {
			// 表单行已被删除：对账视为幂等成功，避免对已删行报错刷日志。
			if errors.Is(err, gorm.ErrRecordNotFound) {
				a.l.Info("auditor form already gone on reconcile update, treated as success", zap.Int64("formId", formId))
				return nil
			}
			a.l.Error("auditor form not found", zap.Error(err), zap.Int64("formId", formId))
			return err
		}
		if form.Status != "pending" {
			a.l.Info("auditor form no longer pending, skip reconcile update",
				zap.Int64("formId", formId), zap.String("status", form.Status))
			return nil
		}
		// 平台结论与现值一致：跳过写库，避免每轮对账反复刷新 updated_at。
		if form.Status == status {
			return nil
		}
		form.Status = status
		// 原因只服务 reject 结论：写回非 reject 时清空。否则"驳回(有原因) -> 回查无法确认退回
		// pending（保留原因） -> 对账写回 pass"后旧原因会残留，被后续不带原因的 reject 回调沿用。
		if status != model.StanceReject {
			form.Reason = ""
		}
		if err := tx.Save(&form).Error; err != nil {
			a.l.Error("failed to update auditor form", zap.Error(err), zap.Int64("formId", formId))
			return err
		}
		return nil
	})
}

// ErrAuditorParkConflict 表示回查期间该表单的结论已被并发写入改变，
// 本次不进 park（不覆盖对方刚写入的终态），让平台重试回调。
var ErrAuditorParkConflict = errors.New("auditor form status changed while parking")

// ParkAsPending 把表单退回 pending，并把「读取时的状态」作为原子更新条件：
// 只有结论在回查期间没有被并发改动时才退回。并发路径刚写入的 pass/reject 不会被覆盖，
// 条件未命中时重新读一次：已是 pending 或行已删除视为幂等成功，变成终态则返回
// ErrAuditorParkConflict 让平台重试，由下一次回查/对账收敛。
// 只写 status 一列，不碰 reason/pushed_at/claimed_at；AuditorForm.AfterUpdate 因 Subject 为空
// 跳过活动同步：仅凭一次失败的平台回查不能把已发布/已驳回的活动改回待审核。
func (a *AuditorRepo) ParkAsPending(c context.Context, formId int64, observedStatus string) error {
	form := model.AuditorForm{Id: formId, Status: model.StancePending}
	res := a.db.WithContext(c).
		Model(&model.AuditorForm{}).
		Where("id = ? AND status = ?", formId, observedStatus).
		Select("Status").
		Updates(&form)
	if res.Error != nil {
		a.l.Error("failed to park auditor form as pending", zap.Error(res.Error), zap.Int64("formId", formId))
		return res.Error
	}
	if res.RowsAffected > 0 {
		return nil
	}

	var cur model.AuditorForm
	err := a.db.WithContext(c).Select("status").Where("id = ?", formId).First(&cur).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		a.l.Info("auditor form gone, skip parking", zap.Int64("formId", formId))
		return nil
	}
	if err != nil {
		a.l.Error("failed to reload auditor form after park miss", zap.Error(err), zap.Int64("formId", formId))
		return err
	}
	if cur.Status == model.StancePending {
		a.l.Info("auditor form already parked, skip", zap.Int64("formId", formId))
		return nil
	}
	a.l.Warn("auditor form changed while parking, keep the concurrent conclusion",
		zap.Int64("formId", formId),
		zap.String("observed", observedStatus),
		zap.String("current", cur.Status))
	return ErrAuditorParkConflict
}

// FindByID 按主键回查表单最新状态。
func (a *AuditorRepo) FindByID(c context.Context, formId int64) (model.AuditorForm, error) {
	var form model.AuditorForm
	err := a.db.WithContext(c).Where("id = ?", formId).First(&form).Error
	return form, err
}
