package service

import (
	"context"
	"errors"
	"time"

	"github.com/raiki02/EG/api/req"
	"github.com/raiki02/EG/internal/converter"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/internal/repo"
	"github.com/raiki02/EG/pkg/logger"
	"github.com/raiki02/EG/pkg/safe"
	"go.uber.org/zap"
)

// pendingActivitySource / pendingPostSource 抽象待送审数据的读取，便于单测注入。
type pendingActivitySource interface {
	FindPendingAuditorActivities(ctx context.Context) ([]model.Activity, error)
}

type pendingPostSource interface {
	FindPendingAuditorPosts(ctx context.Context) ([]model.Post, error)
}

// postAuthorSource 批量取帖子作者的展示名，送审内容里用它代替学号。
type postAuthorSource interface {
	GetUsersByIDs(ctx context.Context, ids []string) (map[string]*model.User, error)
}

// perRecordUploadTimeout 单条记录送审序列（取/建 form -> 占用租约 -> 上传 -> 标记）的超时预算。
// 每条记录独立成 ctx：上传可能挂死，不能与整轮 tick 共享 deadline，否则同 tick 后续记录的
// DB 操作会复用一个已过期的 ctx（历史事故：一批 "Failed to get or create auditor form: context deadline exceeded"）。
const perRecordUploadTimeout = 30 * time.Second

type AuditorUploadWorker struct {
	activityRepo    pendingActivitySource
	postRepo        pendingPostSource
	userRepo        postAuthorSource
	auditorService  AuditorService
	logger          *logger.LoggerSet
	ticker          *time.Ticker
	reconcileTicker *time.Ticker
	revokeTicker    *time.Ticker
}

func NewAuditorUploadWorker(activityRepo *repo.ActivityRepo, postRepo *repo.PostRepo, userRepo *repo.UserRepo, auditorService AuditorService, logger *logger.LoggerSet) *AuditorUploadWorker {
	w := &AuditorUploadWorker{
		activityRepo:    activityRepo,
		postRepo:        postRepo,
		userRepo:        userRepo,
		auditorService:  auditorService,
		logger:          logger,
		ticker:          time.NewTicker(5 * time.Second),
		reconcileTicker: time.NewTicker(10 * time.Minute),
		// 过期条目撤销是低频运维动作（活动过期后才需要），一小时一轮足够，
		// 放在独立 ticker 里避免与上传/对账互相拖延。
		revokeTicker: time.NewTicker(time.Hour),
	}
	safe.Go(logger.Auditor, "auditor-worker.upload", w.run)
	safe.Go(logger.Auditor, "auditor-worker.reconcile", w.runReconcile)
	safe.Go(logger.Auditor, "auditor-worker.revoke", w.runRevoke)
	return w
}

func (w *AuditorUploadWorker) run() {
	for range w.ticker.C {
		// 活动与帖子在同一次 tick 里串行处理，各自有一份整轮预算；先跑活动，
		// 帖子最多被推后约一个预算（见 processPendingAuditorActivities/Posts 里的 ctx 检查），
		// 不会因为活动积压而无限期饿死。要真正并行需要拆成两个 goroutine，留到 worker
		// 生命周期改造时再做。
		// 每个队列单独 recover：单条数据的 panic 不应让整个 worker 永久停摆。
		safe.Run(w.logger.Auditor, "auditor-worker.activities", func() {
			w.processWithTimeout(w.processPendingAuditorActivities)
		})
		safe.Run(w.logger.Auditor, "auditor-worker.posts", func() {
			w.processWithTimeout(w.processPendingAuditorPosts)
		})
	}
}

// runReconcile 独立于上传循环运行：对账是慢速、逐条 HTTP 的长任务，
// 放同一 select 里会让上传被推迟到整轮对账结束。
func (w *AuditorUploadWorker) runReconcile() {
	for range w.reconcileTicker.C {
		safe.Run(w.logger.Auditor, "auditor-worker.reconcile", w.reconcile)
	}
}

// reconcile 回查已推送但仍 pending 的表单，弥补平台回调丢失。
func (w *AuditorUploadWorker) reconcile() {
	w.processWithTimeoutFor(2*time.Minute, w.auditorService.ReconcilePendingForms)
}

// runRevoke 撤销所属活动已过期、平台仍 pending 的审核条目。
func (w *AuditorUploadWorker) runRevoke() {
	for range w.revokeTicker.C {
		safe.Run(w.logger.Auditor, "auditor-worker.revoke", w.revoke)
	}
}

// revoke 两个撤销任务各用一份预算：过期活动是无界游标循环，一轮就可能吃掉整轮预算，
// 共用同一个 ctx 会让孤儿帖子永远拿不到执行机会。
// 整轮超时给到 5 分钟：单批 revokeBatchSize 条、条间有限流，
// 既要覆盖一批慢请求，又不能无限期占用 goroutine。
func (w *AuditorUploadWorker) revoke() {
	w.processWithTimeoutFor(5*time.Minute, w.auditorService.RevokeExpiredForms)
	w.processWithTimeoutFor(5*time.Minute, w.auditorService.RevokeOrphanPostForms)
}

func (w *AuditorUploadWorker) processWithTimeout(fn func(context.Context)) {
	w.processWithTimeoutFor(30*time.Second, fn)
}

func (w *AuditorUploadWorker) processWithTimeoutFor(d time.Duration, fn func(context.Context)) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	fn(ctx)
}

func (w *AuditorUploadWorker) processPendingAuditorActivities(ctx context.Context) {
	acts, err := w.activityRepo.FindPendingAuditorActivities(ctx)
	if err != nil {
		w.logger.Auditor.Error("Failed to find pending auditor activities", zap.Error(err))
		return
	}

	for i, act := range acts {
		// 整轮预算用尽就不再启动新记录：单条记录各有自己的 ctx（避免共用 tick ctx 造成
		// 后续记录全超时），但一轮无界地跑下去会把同 tick 的帖子送审一直往后挤。
		// 没来得及处理的记录仍是 checking/未推送，下个 tick 会被重新捞出。
		if ctx.Err() != nil {
			w.logger.Auditor.Warn("Auditor upload round budget exhausted, remaining activities deferred",
				zap.Int("processed", i), zap.Int("total", len(acts)))
			return
		}
		// 历史活动可能没有申请表（早期 activeForm 非必填）。空表单仍送审，
		// 但显式告警，避免与正常带表活动混在同一句成功日志里。
		if act.ActiveForm == "" {
			w.logger.Auditor.Warn("Activity has no active form, uploading without it", zap.Int64("actId", act.Id))
		}
		aw := &req.AuditWrapper{
			Subject:   SubjectActivity,
			StudentId: act.StudentID,
			CactReq:   converter.ActivityToAuditReq(&act),
		}
		w.uploadPendingForm(act.Id, act.ActiveForm, SubjectActivity, aw, zap.Int64("actId", act.Id))
	}
}

func (w *AuditorUploadWorker) processPendingAuditorPosts(ctx context.Context) {
	posts, err := w.postRepo.FindPendingAuditorPosts(ctx)
	if err != nil {
		w.logger.Auditor.Error("Failed to find pending auditor posts", zap.Error(err))
		return
	}

	names := w.postAuthorNames(ctx, posts)
	for i, post := range posts {
		// 与活动同规则：整轮预算用尽就停下，剩下的下个 tick 继续，避免帖子队列
		// 把整轮时间吃光、也避免这一轮无界地跑下去。
		if ctx.Err() != nil {
			w.logger.Auditor.Warn("Auditor upload round budget exhausted, remaining posts deferred",
				zap.Int("processed", i), zap.Int("total", len(posts)))
			return
		}
		aw := &req.AuditWrapper{
			Subject:    SubjectPost,
			StudentId:  post.StudentID,
			AuthorName: names[post.StudentID],
			CpostReq:   converter.PostToAuditReq(&post),
		}
		w.uploadPendingForm(post.Id, "", SubjectPost, aw, zap.Int64("postId", post.Id))
	}
}

// postAuthorNames 批量取帖子作者的展示名（送审内容里展示昵称而不是学号）。
// 查不到或查库失败时返回空 map，转换层会退回学号，不阻断送审。
func (w *AuditorUploadWorker) postAuthorNames(ctx context.Context, posts []model.Post) map[string]string {
	if w.userRepo == nil || len(posts) == 0 {
		return nil
	}
	ids := make([]string, 0, len(posts))
	seen := make(map[string]struct{}, len(posts))
	for _, post := range posts {
		if _, ok := seen[post.StudentID]; ok {
			continue
		}
		seen[post.StudentID] = struct{}{}
		ids = append(ids, post.StudentID)
	}
	users, err := w.userRepo.GetUsersByIDs(ctx, ids)
	if err != nil {
		w.logger.Auditor.Warn("Failed to load post authors for audit upload, fallback to student id", zap.Error(err))
		return nil
	}
	names := make(map[string]string, len(users))
	for id, user := range users {
		if user != nil {
			names[id] = user.Name
		}
	}
	return names
}

// uploadPendingForm 对单条待送审记录执行「取/建 form -> 占用租约 -> 上传 -> 标记」的幂等序列。
// idField 用于日志字段区分（actId / postId）。
func (w *AuditorUploadWorker) uploadPendingForm(id int64, formUrl, subject string, aw *req.AuditWrapper, idField zap.Field) {
	// 每条记录独立超时，与整轮 tick 的 ctx 解耦：单条挂死的上传不应拖垮同 tick 后续记录。
	ctx, cancel := context.WithTimeout(context.Background(), perRecordUploadTimeout)
	defer cancel()

	// 复用尚未成功推送的 form；若该记录已送审成功则跳过，避免回调到达前每个 tick 重复送审。
	form, err := w.auditorService.GetOrCreatePendingForm(ctx, id, formUrl, subject)
	if err != nil {
		if errors.Is(err, ErrFormAlreadyPushed) {
			return
		}
		w.logger.Auditor.Error("Failed to get or create auditor form", zap.Error(err), idField)
		return
	}
	// 上传前原子占用，避免多个实例同时读到同一未推送表单而各自重复上传。
	leaseUntil, claimed, err := w.auditorService.ClaimForUpload(ctx, form.Id)
	if err != nil {
		w.logger.Auditor.Error("Failed to claim form for upload", zap.Error(err), idField, zap.Int64("formId", form.Id))
		return
	}
	if !claimed {
		return
	}
	if err := w.auditorService.UploadForm(ctx, aw, form.Id); err != nil {
		w.logger.Auditor.Error("Failed to upload form", zap.Error(err), idField, zap.Int64("formId", form.Id))
		w.releaseClaim(form.Id, idField, leaseUntil)
		return
	}
	// 上传已成功，标记本地状态失败不应触发远端重传：本地重试标记；仍失败则保留占用，
	// 由租约到期后再兜底（最坏为 at-least-once，不会每 5s 重传）。
	if err := w.markPushedWithRetry(form.Id); err != nil {
		w.logger.Auditor.Error("Failed to mark form pushed after retries", zap.Error(err), idField, zap.Int64("formId", form.Id))
		return
	}
	w.logger.Auditor.Info("Successfully uploaded form to auditor", idField, zap.Int64("formId", form.Id))
}

func (w *AuditorUploadWorker) releaseClaim(formId int64, idField zap.Field, leaseUntil time.Time) {
	// 用独立短超时 ctx：入参 ctx 可能已随本次 tick 超时被取消，否则释放会失败、占用只能等租约自然到期。
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := w.auditorService.ReleaseClaim(ctx, formId, leaseUntil); err != nil {
		w.logger.Auditor.Error("Failed to release form claim", zap.Error(err), idField, zap.Int64("formId", formId))
	}
}

// markPushedWithRetry 本地重试标记送审成功，避免因一次 DB 抖动导致下个 tick 重新远端上传。
// 用独立短超时 ctx：此时上传已成功，标记不应因上传消耗了本条记录的 ctx 预算而失败。
func (w *AuditorUploadWorker) markPushedWithRetry(formId int64) error {
	const attempts = 3
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var err error
	for i := 1; i <= attempts; i++ {
		err = w.auditorService.MarkPushed(ctx, formId, time.Now())
		if err == nil {
			return nil
		}
		if i == attempts || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(i) * 300 * time.Millisecond):
		}
	}
	return err
}

func (w *AuditorUploadWorker) Stop() {
	if w.ticker != nil {
		w.ticker.Stop()
	}
	if w.reconcileTicker != nil {
		w.reconcileTicker.Stop()
	}
	if w.revokeTicker != nil {
		w.revokeTicker.Stop()
	}
}
