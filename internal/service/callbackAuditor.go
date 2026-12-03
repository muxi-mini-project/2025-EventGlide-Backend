package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/raiki02/EG/internal/dao"
	"github.com/raiki02/EG/internal/errs"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/pkg/logger"
	"github.com/raiki02/EG/tools"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// callbackConfirmTimeout 回查平台当前状态的超时：回调处理是同步的，
// 平台慢响应不能长时间占住连接，超时按"无法确认"处理（退回 pending 交给对账）。
const callbackConfirmTimeout = 3 * time.Second

type CallbackAuditorService interface {
	UpdateStatus(c context.Context, id int64, status string, reason string) error
}

type callbackAuditorService struct {
	repo dao.AuditorRepository
	aud  AuditorService
	l    *zap.Logger
}

func (ad *callbackAuditorService) UpdateStatus(c context.Context, id int64, status string, reason string) error {
	mapped := tools.StatusMapper(status)
	if mapped == "" {
		return errs.ErrAuditorStatusInvalid.Wrap(errors.New("unknown auditor status: " + status))
	}

	form, err := ad.repo.FindByID(c, id)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		// 回调查不到本地表单行：hook_id 与本地行对不上、或表单已被清理，返回成功避免平台无休止重试。
		return nil
	case err != nil:
		// 读不到本地状态就无法做回查确认：返回 error 让平台重试，连续失败最终交给对账兜底。
		ad.l.Warn("find auditor form failed, return error for retry",
			zap.Int64("formId", id), zap.Error(err))
		return err
	}

	if mapped == model.StanceReject {
		if runes := []rune(reason); len(runes) > model.AuditorReasonMaxLen {
			ad.l.Warn("auditor callback reason truncated",
				zap.Int64("id", id),
				zap.Int("reasonLen", len(runes)),
				zap.Bool("truncated", true),
			)
			reason = string(runes[:model.AuditorReasonMaxLen])
		}
	}

	if form.Subject == model.SubjectPost {
		return ad.updatePostStatus(c, form, mapped, reason)
	}

	if form.Subject == model.SubjectActivity {
		// 回调没有顺序号/版本号：延迟到达的旧 pass/reject 会盖掉新一轮结论，
		// 平台重置为未审核的 pending 也可能已被后续结论取代。落结论前回查平台当前状态，
		// 以平台为权威源决定写什么。此路径非原子：FindByID -> 回查 -> 写库之间没有行锁，
		// 极端并发下仍可能互相覆盖；本改动只解决延迟到达的旧回调，不承诺并发原子性。
		ctx, cancel := context.WithTimeout(c, callbackConfirmTimeout)
		platformStatus, confirmErr := ad.aud.PlatformStatus(ctx, id)
		cancel()

		switch {
		case confirmErr != nil || platformStatus == "":
			// 无法确认平台结论。重置回调不能退回 pending：park 成 pending 后对账的
			// UpdateIfPending 读到 pending == pending 会早退，表单再也推不动，
			// 已出结论的活动也就永远退不回审核中。改为返回 error 让平台重试。
			if mapped == model.StancePending {
				ad.l.Warn("cannot confirm platform status for reset callback, return error for retry",
					zap.Int64("formId", id),
					zap.String("platformStatus", platformStatus),
					zap.Error(confirmErr))
				if confirmErr != nil {
					return confirmErr
				}
				return fmt.Errorf("cannot confirm platform status for reset callback: formId=%d", id)
			}
			// 终态回调无法确认时不应用本次回调：退回 pending，由 10 分钟一次的对账
			// 在平台给出结论后收敛（对账只扫 pending）。
			ad.l.Warn("cannot confirm platform status, park form as pending",
				zap.Int64("formId", id),
				zap.String("callbackStatus", mapped),
				zap.String("platformStatus", platformStatus),
				zap.Error(confirmErr))
			return ad.repo.ParkAsPending(c, id, form.Status)

		case platformStatus == model.StancePending:
			// 平台还没有结论。此时应用终态可能是读延迟造成的误判，会把已发布活动短暂拉下来；
			// 退回 pending 同样会扰动，两者都不如忽略——回调丢失由对账兜底。
			if mapped != model.StancePending {
				ad.l.Warn("ignore terminal callback while platform still pending",
					zap.Int64("formId", id),
					zap.String("callbackStatus", mapped))
				return nil
			}
			// 重置回调与平台一致，落到下方正常写库，由 AfterUpdate 把活动退回 pending_auditor。

		default:
			// 平台已有结论。本地与之一致说明回调是旧的或重复的，忽略以免抖动、
			// 也避免驳回原因被短暂清空；不一致时以平台为准，只有回调与平台一致才带上回调里的原因。
			// 例外：本地已驳回但没记原因（对账写入的 reject 不带原因），此时带原因的驳回回调
			// 要落库补上，否则原因会永久缺失。必须同时要求回调本身也是 reject：
			// 带消息的旧 pass/pending 回调不能借这条路改写已确认的驳回状态。
			backfillReason := form.Status == platformStatus && platformStatus == model.StanceReject &&
				mapped == model.StanceReject && form.Reason == "" && reason != ""
			if form.Status == platformStatus && !backfillReason {
				ad.l.Info("ignore callback already consistent with platform status",
					zap.Int64("formId", id), zap.String("status", platformStatus))
				return nil
			}
			if form.Status != platformStatus && mapped != platformStatus {
				ad.l.Warn("callback conflicts with platform status, align to platform",
					zap.Int64("formId", id),
					zap.String("callbackStatus", mapped),
					zap.String("platformStatus", platformStatus))
				return ad.repo.Update(c, id, platformStatus, "")
			}
			ad.l.Info("auditor callback confirmed by platform status",
				zap.Int64("formId", id), zap.String("status", mapped))
		}
	}

	return ad.repo.Update(c, id, mapped, reason)
}

// updatePostStatus 处理帖子回调：先回查平台当前结论再落库。
// 回调没有顺序号，改判或重试的旧 reject 会把已通过的帖子下架，而帖子没有重送流程，
// 误下架只能人工改库；平台在通过/不通过两个方向都是权威源，确认后再写。
// 与活动不同，确认失败时不 park 成 pending：帖子无法重送，parked 表单不会再被对账选中，
// 会永久停在 pending。改为返回 error 让平台重试。
func (ad *callbackAuditorService) updatePostStatus(c context.Context, form model.AuditorForm, mapped, reason string) error {
	ctx, cancel := context.WithTimeout(c, callbackConfirmTimeout)
	platformStatus, err := ad.aud.PlatformStatus(ctx, form.Id)
	cancel()
	if err != nil || platformStatus == "" {
		ad.l.Warn("cannot confirm platform status for post callback, return error for retry",
			zap.Int64("formId", form.Id),
			zap.String("callbackStatus", mapped),
			zap.String("platformStatus", platformStatus),
			zap.Error(err))
		if err != nil {
			return err
		}
		return fmt.Errorf("cannot confirm platform status for post callback: formId=%d", form.Id)
	}

	if platformStatus == model.StancePending {
		// 平台把条目重置为待审（或还没给结论）。帖子没有重送流程，分两种情况：
		//   - 帖子仍在审核中：不动，等平台结论；对账会按 checking 继续回查。
		//   - 帖子已出结论（含已发布）：不再追这条平台条目，直接把本地表单收敛为已关闭，
		//     否则它会停在终态、既进不了对账也不再被撤销扫描，平台侧则永久挂着 pending。
		checking, err := ad.repo.PostIsChecking(c, form.ActivityId)
		if err != nil {
			ad.l.Warn("cannot check post audit state for reset callback, return error for retry",
				zap.Int64("formId", form.Id), zap.Int64("postId", form.ActivityId), zap.Error(err))
			return err
		}
		if checking {
			ad.l.Info("post form reopened on platform while post still under audit, waiting for conclusion",
				zap.Int64("formId", form.Id), zap.Int64("postId", form.ActivityId))
			return nil
		}
		ad.l.Warn("post form reopened on platform but post already concluded, closing local form",
			zap.Int64("formId", form.Id), zap.Int64("postId", form.ActivityId), zap.String("callbackStatus", mapped))
		return ad.repo.MarkRevoked(c, form.Id, time.Now())
	}

	if platformStatus != mapped {
		// 以平台为准，回调自带的原因只对驳回结论有效，跟随结论清空。
		ad.l.Warn("post callback conflicts with platform status, align to platform",
			zap.Int64("formId", form.Id), zap.String("callbackStatus", mapped), zap.String("platformStatus", platformStatus))
		mapped = platformStatus
		reason = ""
	}

	// 回查平台与写库之间没有锁：用"回查前读到的表单状态"做比较并交换，只有状态没被别人
	// 改过的那次才能落库。否则并发下迟到的 pass 会盖掉更新的 reject，把已下架的帖子重新发布。
	applied, err := ad.repo.UpdateIfUnchanged(c, form.Id, form.Status, mapped, reason)
	if errors.Is(err, dao.ErrAuditorFormMissing) {
		ad.l.Info("auditor form gone on post callback, treated as success", zap.Int64("formId", form.Id))
		return nil
	}
	if err != nil {
		return err
	}
	if !applied {
		ad.l.Warn("post callback conclusion superseded by a concurrent write, skipped",
			zap.Int64("formId", form.Id), zap.String("observed", form.Status), zap.String("callbackStatus", mapped))
		return nil
	}
	return nil
}

func NewCallbackAuditor(repo dao.AuditorRepository, aud AuditorService, l *logger.LoggerSet) CallbackAuditorService {
	return &callbackAuditorService{
		repo: repo,
		aud:  aud,
		l:    l.Auditor.Named("service"),
	}
}
