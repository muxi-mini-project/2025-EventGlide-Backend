package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/muxi-Infra/auditor-Backend/sdk/v2/client"
	"github.com/raiki02/EG/internal/dao"
	"github.com/raiki02/EG/internal/model"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// fakeAuditorRepo 记录 Insert 调用次数，用于锁定后台轮询的幂等契约。
type fakeAuditorRepo struct {
	existing       *model.AuditorForm // FindByActivity 的返回值，nil 表示未找到
	byID           *model.AuditorForm // FindByID 的返回值，nil 表示未找到
	findErr        error              // 非 nil 时 FindByID 返回该错误
	insertCnt      int
	lastFormId     int64
	insertDup      *model.AuditorForm  // 非 nil 时 Insert 模拟撞唯一键，并假定并发方已插入该行
	updatedTo      string              // Update 写入的最后一个状态
	updatedReason  string              // Update 写入的最后一个原因
	parkCnt        int                 // ParkAsPending 调用次数
	parkFormId     int64               // ParkAsPending 收到的表单 id
	parkObserved   string              // ParkAsPending 收到的读取时状态
	reasons        map[int64]string    // FindReasonsByActivityIDs 的返回值
	pushedPending  []model.AuditorForm // FindPushedPending 的返回值
	expiredForms   []model.AuditorForm // FindExpiredPushedPending 的返回值
	orphanForms    []model.AuditorForm // FindOrphanPendingPostForms 的返回值
	markRevokedErr error               // 非 nil 时 MarkRevoked 返回该错误
	resetPushedIds []int64             // ResetPushed 收到的表单 id
	requeueAllowed bool                // false 时 ResetPushed 模拟目标已不在审核中
	postChecking   bool                // PostIsChecking 的返回值
}

var _ dao.AuditorRepository = (*fakeAuditorRepo)(nil)

func (f *fakeAuditorRepo) Insert(_ context.Context, activityId int64, formUrl string, sub string) (*model.AuditorForm, error) {
	f.insertCnt++
	if f.insertDup != nil {
		f.existing = f.insertDup
		return nil, gorm.ErrDuplicatedKey
	}
	form := &model.AuditorForm{
		Id:         int64(1000 + f.insertCnt),
		ActivityId: activityId,
		Subject:    sub,
		FormUrl:    formUrl,
		Status:     "pending",
	}
	f.existing = form
	return form, nil
}

func (f *fakeAuditorRepo) Update(_ context.Context, _ int64, status string, reason string) error {
	f.updatedTo = status
	f.updatedReason = reason
	return nil
}

// UpdateIfUnchanged 模拟比较并交换：expected 与当前状态不一致时不写库。
func (f *fakeAuditorRepo) UpdateIfUnchanged(_ context.Context, formId int64, expected, status, reason string) (bool, error) {
	if f.byID == nil || f.byID.Id != formId || f.byID.Status != expected {
		return false, nil
	}
	f.byID.Status = status
	f.updatedTo = status
	f.updatedReason = reason
	return true, nil
}

func (f *fakeAuditorRepo) FindReasonsBySubjectIDs(_ context.Context, subject string, ids []int64) (map[int64]string, error) {
	if len(ids) == 0 {
		return map[int64]string{}, nil
	}
	out := make(map[int64]string, len(ids))
	for _, id := range ids {
		if reason, ok := f.reasons[id]; ok {
			out[id] = reason
		}
	}
	return out, nil
}

func (f *fakeAuditorRepo) UpdateIfPending(_ context.Context, _ int64, status string) error {
	f.updatedTo = status
	return nil
}

// ParkAsPending 模拟条件更新：真实 DAO 只在状态与读取时一致时才写行。
func (f *fakeAuditorRepo) ParkAsPending(_ context.Context, formId int64, observedStatus string) error {
	f.parkCnt++
	f.parkFormId = formId
	f.parkObserved = observedStatus
	return nil
}

func (f *fakeAuditorRepo) FindByActivity(_ context.Context, _ int64, _ string) (model.AuditorForm, error) {
	if f.existing == nil {
		return model.AuditorForm{}, gorm.ErrRecordNotFound
	}
	return *f.existing, nil
}

func (f *fakeAuditorRepo) MarkPushed(_ context.Context, formId int64, pushedAt time.Time) error {
	if f.existing != nil {
		f.existing.PushedAt = &pushedAt
	}
	f.lastFormId = formId
	return nil
}

func (f *fakeAuditorRepo) ClaimForUpload(_ context.Context, formId int64, now, leaseUntil time.Time) (bool, error) {
	if f.existing == nil || f.existing.PushedAt != nil {
		return false, nil
	}
	if f.existing.ClaimedAt != nil && f.existing.ClaimedAt.After(now) {
		return false, nil // 已被持有且租约未过期
	}
	f.existing.ClaimedAt = &leaseUntil
	return true, nil
}

func (f *fakeAuditorRepo) FindPushedPending(_ context.Context, afterID int64, limit int) ([]model.AuditorForm, error) {
	forms := append([]model.AuditorForm(nil), f.pushedPending...)
	sort.Slice(forms, func(i, j int) bool { return forms[i].Id < forms[j].Id })
	var out []model.AuditorForm
	for _, form := range forms {
		if form.Id > afterID {
			out = append(out, form)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (f *fakeAuditorRepo) FindExpiredPushedPending(_ context.Context, afterID int64, limit int) ([]model.AuditorForm, error) {
	forms := append([]model.AuditorForm(nil), f.expiredForms...)
	sort.Slice(forms, func(i, j int) bool { return forms[i].Id < forms[j].Id })
	var out []model.AuditorForm
	for _, form := range forms {
		// 与真实查询一致：已撤销的行不再返回。
		if form.RevokedAt == nil && form.Id > afterID {
			out = append(out, form)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// FindOrphanPendingPostForms 模拟孤儿帖子表单查询：已撤销的行不再返回，按 id 游标推进。
func (f *fakeAuditorRepo) FindOrphanPendingPostForms(_ context.Context, afterID int64, limit int) ([]model.AuditorForm, error) {
	forms := append([]model.AuditorForm(nil), f.orphanForms...)
	sort.Slice(forms, func(i, j int) bool { return forms[i].Id < forms[j].Id })
	var out []model.AuditorForm
	for _, form := range forms {
		if form.RevokedAt == nil && form.Id > afterID {
			out = append(out, form)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ResetPushed 记录重推请求，并把内存副本的 pushed_at 清空以模拟回到待送审队列。
// requeueAllowed 为 false 时模拟"目标已不在审核中"，返回未重新排队。
func (f *fakeAuditorRepo) ResetPushed(_ context.Context, formId int64) (bool, error) {
	if !f.requeueAllowed {
		return false, nil
	}
	f.resetPushedIds = append(f.resetPushedIds, formId)
	for i := range f.pushedPending {
		if f.pushedPending[i].Id == formId {
			f.pushedPending[i].PushedAt = nil
		}
	}
	return true, nil
}

// PostIsChecking 模拟帖子审核状态回查。
func (f *fakeAuditorRepo) PostIsChecking(_ context.Context, postId int64) (bool, error) {
	return f.postChecking, nil
}

// MarkRevoked 模拟写入 revoked_at：只更新内存中的表单副本，供后续查询过滤。
func (f *fakeAuditorRepo) MarkRevoked(_ context.Context, formId int64, revokedAt time.Time) error {
	if f.markRevokedErr != nil {
		return f.markRevokedErr
	}
	for _, list := range [][]model.AuditorForm{f.expiredForms, f.orphanForms, f.pushedPending} {
		for i := range list {
			if list[i].Id == formId {
				list[i].RevokedAt = &revokedAt
				return nil
			}
		}
	}
	if f.byID != nil && f.byID.Id == formId {
		f.byID.RevokedAt = &revokedAt
	}
	return nil
}

// revokedForm 返回内存中该表单的 revoked_at，nil 表示未被标记撤销。
func (f *fakeAuditorRepo) revokedForm(formId int64) *time.Time {
	for _, list := range [][]model.AuditorForm{f.expiredForms, f.orphanForms, f.pushedPending} {
		for i := range list {
			if list[i].Id == formId {
				return list[i].RevokedAt
			}
		}
	}
	if f.byID != nil && f.byID.Id == formId {
		return f.byID.RevokedAt
	}
	return nil
}

func (f *fakeAuditorRepo) ReleaseClaim(_ context.Context, formId int64, leaseUntil time.Time) error {
	if f.existing != nil && f.existing.ClaimedAt != nil && f.existing.ClaimedAt.Equal(leaseUntil) {
		f.existing.ClaimedAt = nil
	}
	return nil
}

func (f *fakeAuditorRepo) FindByID(_ context.Context, formId int64) (model.AuditorForm, error) {
	if f.findErr != nil {
		return model.AuditorForm{}, f.findErr
	}
	if f.byID == nil || f.byID.Id != formId {
		return model.AuditorForm{}, gorm.ErrRecordNotFound
	}
	return *f.byID, nil
}

func newAuditorServiceForTest(repo dao.AuditorRepository) *auditorService {
	return &auditorService{AuditorRepo: repo, l: nil}
}

// TestGetOrCreatePendingForm_NoFormInserts 没有表单时应新建。
func TestGetOrCreatePendingForm_NoFormInserts(t *testing.T) {
	repo := &fakeAuditorRepo{}
	svc := newAuditorServiceForTest(repo)

	form, err := svc.GetOrCreatePendingForm(context.Background(), 1, "https://form", SubjectActivity)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if form == nil || repo.insertCnt != 1 {
		t.Fatalf("expected 1 insert, got %d (form=%v)", repo.insertCnt, form)
	}
}

// TestGetOrCreatePendingForm_UnpushedReuses 存在未推送表单时应复用，不新建。
func TestGetOrCreatePendingForm_UnpushedReuses(t *testing.T) {
	repo := &fakeAuditorRepo{existing: &model.AuditorForm{Id: 42, ActivityId: 1, Subject: SubjectActivity}}
	svc := newAuditorServiceForTest(repo)

	form, err := svc.GetOrCreatePendingForm(context.Background(), 1, "https://form", SubjectActivity)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if form.Id != 42 || repo.insertCnt != 0 {
		t.Fatalf("expected reuse of form 42 with 0 inserts, got id=%d inserts=%d", form.Id, repo.insertCnt)
	}
}

// TestGetOrCreatePendingForm_PushedSkips 已推送成功的表单应跳过，既不新建也不返回表单。
// 这是"回调到达前 worker 每 5s 重复送审"的核心回归点。
func TestGetOrCreatePendingForm_PushedSkips(t *testing.T) {
	now := time.Now()
	repo := &fakeAuditorRepo{existing: &model.AuditorForm{Id: 42, ActivityId: 1, Subject: SubjectActivity, PushedAt: &now}}
	svc := newAuditorServiceForTest(repo)

	form, err := svc.GetOrCreatePendingForm(context.Background(), 1, "https://form", SubjectActivity)
	if !errors.Is(err, ErrFormAlreadyPushed) {
		t.Fatalf("expected ErrFormAlreadyPushed, got %v", err)
	}
	if form != nil {
		t.Fatalf("expected nil form when already pushed, got %v", form)
	}
	if repo.insertCnt != 0 {
		t.Fatalf("expected 0 inserts when already pushed, got %d", repo.insertCnt)
	}
}

// TestGetOrCreatePendingForm_DupKeyReuses 并发下 Insert 撞唯一键时，应回读已存在行并复用，
// 而不是把错误抛给调用方（多实例场景的兜底）。
func TestGetOrCreatePendingForm_DupKeyReuses(t *testing.T) {
	repo := &fakeAuditorRepo{insertDup: &model.AuditorForm{Id: 42, ActivityId: 1, Subject: SubjectActivity}}
	svc := newAuditorServiceForTest(repo)

	form, err := svc.GetOrCreatePendingForm(context.Background(), 1, "https://form", SubjectActivity)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if form == nil || form.Id != 42 {
		t.Fatalf("expected reused form 42, got %v", form)
	}
	if repo.insertCnt != 1 {
		t.Fatalf("expected 1 insert attempt, got %d", repo.insertCnt)
	}
}

// TestGetOrCreatePendingForm_DupKeyPushedSkips 并发撞键且已存在行已推送时，应返回 ErrFormAlreadyPushed。
func TestGetOrCreatePendingForm_DupKeyPushedSkips(t *testing.T) {
	now := time.Now()
	repo := &fakeAuditorRepo{insertDup: &model.AuditorForm{Id: 42, ActivityId: 1, Subject: SubjectActivity, PushedAt: &now}}
	svc := newAuditorServiceForTest(repo)

	form, err := svc.GetOrCreatePendingForm(context.Background(), 1, "https://form", SubjectActivity)
	if !errors.Is(err, ErrFormAlreadyPushed) {
		t.Fatalf("expected ErrFormAlreadyPushed, got %v", err)
	}
	if form != nil {
		t.Fatalf("expected nil form, got %v", form)
	}
	if repo.insertCnt != 1 {
		t.Fatalf("expected 1 insert attempt, got %d", repo.insertCnt)
	}
}

// TestClaimForUpload_HeldLeaseBlocksSecondClaim 第一个执行者占用后，租约未过期时第二个不能占用。
// 这是"两个 worker 同时读到同一未推送表单、各自重复上传"的回归点。
func TestClaimForUpload_HeldLeaseBlocksSecondClaim(t *testing.T) {
	repo := &fakeAuditorRepo{existing: &model.AuditorForm{Id: 42, ActivityId: 1, Subject: SubjectActivity}}
	first := newAuditorServiceForTest(repo)
	second := newAuditorServiceForTest(repo)

	_, ok, err := first.ClaimForUpload(context.Background(), 42)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatalf("first claimant should acquire the lease")
	}
	_, ok, err = second.ClaimForUpload(context.Background(), 42)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Fatalf("second claimant must not acquire while lease is held")
	}
}

// TestClaimForUpload_ExpiredLeaseAllowsReclaim 租约过期后应可重新占用（避免永久卡死）。
func TestClaimForUpload_ExpiredLeaseAllowsReclaim(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	repo := &fakeAuditorRepo{existing: &model.AuditorForm{Id: 42, ActivityId: 1, Subject: SubjectActivity, ClaimedAt: &past}}
	svc := newAuditorServiceForTest(repo)

	_, ok, err := svc.ClaimForUpload(context.Background(), 42)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatalf("expired lease should be reclaimable")
	}
}

// TestReleaseClaim_FreesForRetry 上传失败释放占用后，下一次可立即重新占用。
func TestReleaseClaim_FreesForRetry(t *testing.T) {
	repo := &fakeAuditorRepo{existing: &model.AuditorForm{Id: 42, ActivityId: 1, Subject: SubjectActivity}}
	svc := newAuditorServiceForTest(repo)

	lease, ok, err := svc.ClaimForUpload(context.Background(), 42)
	if err != nil || !ok {
		t.Fatalf("expected claim, got ok=%v err=%v", ok, err)
	}
	if err := svc.ReleaseClaim(context.Background(), 42, lease); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	_, ok, err = svc.ClaimForUpload(context.Background(), 42)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatalf("should be able to reclaim after release")
	}
}

// TestSyncExistingFormStatus_BigHookID 平台 hook_id 是 int64 雪花值，经 SDK 的
// interface{} 反序列化会被 float64 丢精度。回查必须据此判定"条目已存在"并同步状态，
// 而不是用 id 相等比较（那会永不命中 → 误判不存在 → 继续重传）。
func TestSyncExistingFormStatus_BigHookID(t *testing.T) {
	const bigID int64 = 638278946403647490 // > 2^53，float64 无法精确表示
	platformJSON := `{"msg":"","code":200,"data":{"items":[{"status":0,"hook_id":638278946403647490}]}}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(platformJSON))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo}

	ok, err := svc.syncExistingFormStatus(context.Background(), bigID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatalf("item with big hook_id should be detected as existing")
	}
	if repo.updatedTo != "pending" {
		t.Fatalf("expected status synced to pending, got %q", repo.updatedTo)
	}
}

// TestSyncExistingFormStatus_EmptyItems 平台返回空 items 时应判定为不存在。
func TestSyncExistingFormStatus_EmptyItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: &fakeAuditorRepo{}}

	ok, err := svc.syncExistingFormStatus(context.Background(), 42)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Fatalf("empty items should be treated as not existing")
	}
}

// TestSyncExistingFormStatus_MultipleItems 平台返回多条时无法确认哪条对应本表单：
// 按"存在"处理以止住重传，但不得写库。
func TestSyncExistingFormStatus_MultipleItems(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":1},{"status":2}]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	ok, err := svc.syncExistingFormStatus(context.Background(), 42)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatalf("multiple items should be treated as existing")
	}
	if repo.updatedTo != "" {
		t.Fatalf("multiple items must not be written back, got %q", repo.updatedTo)
	}
}

// TestReconcilePendingForms_SyncsConclusion 平台已出结论时，对账应把状态落库。
func TestReconcilePendingForms_SyncsConclusion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// status=1 -> Pass
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":1,"hook_id":42}]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{pushedPending: []model.AuditorForm{{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"}}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.ReconcilePendingForms(context.Background())

	if repo.updatedTo != "pass" {
		t.Fatalf("expected synced status pass, got %q", repo.updatedTo)
	}
}

// TestReconcilePendingForms_RequeuesMissingPost 帖子的平台条目丢失时清掉 pushed_at 重推：
// 帖子没有别的收敛出口，不重推的话 fast 模式会永远挂在审核中、slow 模式永远不出现。
func TestReconcilePendingForms_RequeuesMissingPost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	pushed := time.Now()
	repo := &fakeAuditorRepo{
		requeueAllowed: true,
		pushedPending: []model.AuditorForm{
			{Id: 42, ActivityId: 1001, Subject: SubjectPost, Status: "pending", PushedAt: &pushed},
		},
	}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.ReconcilePendingForms(context.Background())

	if len(repo.resetPushedIds) != 1 || repo.resetPushedIds[0] != 42 {
		t.Fatalf("missing post form must be requeued, got %v", repo.resetPushedIds)
	}
	if repo.updatedTo != "" {
		t.Fatalf("missing item must not be written back, got %q", repo.updatedTo)
	}
}

// TestReconcilePendingForms_ClosesMissingPostWhenConcluded 平台条目丢失、但帖子已不在审核中时
// 不能清 pushed_at（worker 只扫 checking，清了这行就彻底没人管），要把表单收敛为已关闭。
func TestReconcilePendingForms_ClosesMissingPostWhenConcluded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	pushed := time.Now()
	repo := &fakeAuditorRepo{pushedPending: []model.AuditorForm{
		{Id: 42, ActivityId: 1001, Subject: SubjectPost, Status: "pending", PushedAt: &pushed},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.ReconcilePendingForms(context.Background())

	if len(repo.resetPushedIds) != 0 {
		t.Fatalf("concluded post must not be requeued, got %v", repo.resetPushedIds)
	}
	if repo.revokedForm(42) == nil {
		t.Fatalf("missing item for a concluded post must be closed locally")
	}
}

// TestReconcilePendingForms_SkipsMissing 平台无该条目时活动仅告警，不重推、不落库。
func TestReconcilePendingForms_SkipsMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{pushedPending: []model.AuditorForm{{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"}}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.ReconcilePendingForms(context.Background())

	if repo.updatedTo != "" {
		t.Fatalf("missing item must not be written back, got %q", repo.updatedTo)
	}
	if len(repo.resetPushedIds) != 0 {
		t.Fatalf("activity form must not be requeued automatically, got %v", repo.resetPushedIds)
	}
}

// TestReconcilePendingForms_CursorWrapsAfterShortBatch 不足一批（已到尾部）时游标应回绕到 0。
func TestReconcilePendingForms_CursorWrapsAfterShortBatch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{pushedPending: []model.AuditorForm{{Id: 42, Subject: SubjectActivity, Status: "pending"}}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.ReconcilePendingForms(context.Background())

	if svc.reconcileCursor != 0 {
		t.Fatalf("cursor should wrap to 0 after a short batch, got %d", svc.reconcileCursor)
	}
}

func newAuditorServiceWithServer(t *testing.T, handler http.HandlerFunc) (*auditorService, *fakeAuditorRepo) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{}
	return &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}, repo
}

// TestRevokeExpiredForms_RevokesOnlyPending 只有平台仍 pending 的过期条目才撤销；
// 平台已出结论（pass/reject）的不删，直接标记撤销完成。本地表单行一律保留。
func TestRevokeExpiredForms_RevokesOnlyPending(t *testing.T) {
	var mu sync.Mutex
	var deleted []string
	queryCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			queryCnt++
			mu.Unlock()
			ids := r.URL.Query().Get("ids")
			status := 0 // pending
			if ids == "43" {
				status = 1 // pass：平台已出结论，不应撤销
			}
			_, _ = fmt.Fprintf(w, `{"msg":"","code":200,"data":{"items":[{"status":%d,"hook_id":%s}]}}`, status, ids)
		case http.MethodDelete:
			mu.Lock()
			deleted = append(deleted, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":42}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{expiredForms: []model.AuditorForm{
		{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"},
		{Id: 43, ActivityId: 8, Subject: SubjectActivity, Status: "pending"},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	if len(deleted) != 1 || !strings.HasSuffix(deleted[0], "/42") {
		mu.Unlock()
		t.Fatalf("only the still-pending form should be deleted, got %v", deleted)
	}
	queriesAfterFirstRound := queryCnt
	mu.Unlock()
	// 两条都已写入 revoked_at：撤销过的与已出结论的都不再参与下一轮扫描。
	if repo.revokedForm(42) == nil {
		t.Fatalf("deleted form must have revoked_at set")
	}
	if repo.revokedForm(43) == nil {
		t.Fatalf("concluded form must have revoked_at set")
	}

	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if queryCnt != queriesAfterFirstRound {
		t.Fatalf("revoked rows must not be scanned again, extra platform queries=%d", queryCnt-queriesAfterFirstRound)
	}
	if len(deleted) != 1 {
		t.Fatalf("revoked rows must not be deleted again, got %v", deleted)
	}
}

// TestRevokeExpiredForms_KeepsOnPlatformFailure 平台撤销失败时不能标记完成，下一轮应重试。
func TestRevokeExpiredForms_KeepsOnPlatformFailure(t *testing.T) {
	var mu sync.Mutex
	deleteCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":0}]}}`))
		case http.MethodDelete:
			mu.Lock()
			deleteCnt++
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`boom`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{expiredForms: []model.AuditorForm{
		{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeExpiredForms(context.Background())
	if repo.revokedForm(42) != nil {
		t.Fatalf("failed delete must not set revoked_at")
	}
	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if deleteCnt != 2 {
		t.Fatalf("failed form should be retried next round, delete calls=%d", deleteCnt)
	}
}

// TestRevokeExpiredForms_ItemMissingTreatedAsSuccess 平台上已无该条目视为已撤销，不再发删除请求。
func TestRevokeExpiredForms_ItemMissingTreatedAsSuccess(t *testing.T) {
	var mu sync.Mutex
	deleteCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			deleteCnt++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":42}`))
			return
		}
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{expiredForms: []model.AuditorForm{
		{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if deleteCnt != 0 {
		t.Fatalf("item already gone must not trigger delete, got %d calls", deleteCnt)
	}
	if repo.revokedForm(42) == nil {
		t.Fatalf("item already gone should set revoked_at")
	}
}

// TestRevokeExpiredForms_DeleteErrorButItemGone 删除请求报错（如条目已不存在导致 4xx）时，
// 回查确认平台已无该条目即按撤销成功处理，避免每小时重试。
func TestRevokeExpiredForms_DeleteErrorButItemGone(t *testing.T) {
	var mu sync.Mutex
	deleteCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			deleteCnt++
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`not found`))
			return
		}
		mu.Lock()
		gone := deleteCnt > 0
		mu.Unlock()
		if gone {
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":0}]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{expiredForms: []model.AuditorForm{
		{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeExpiredForms(context.Background())

	if repo.revokedForm(42) == nil {
		t.Fatalf("item confirmed gone after delete error should set revoked_at")
	}
}

// TestRevokeExpiredForms_DeleteErrorButPlatformConcluded 删除失败后回查发现平台已出结论
// （审核已结束），条目已不需要撤销：标记完成，下一轮不再扫描。
func TestRevokeExpiredForms_DeleteErrorButPlatformConcluded(t *testing.T) {
	var mu sync.Mutex
	deleteCnt := 0
	queryCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			mu.Lock()
			deleteCnt++
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`boom`))
		default:
			mu.Lock()
			concluded := deleteCnt > 0
			queryCnt++
			mu.Unlock()
			if concluded {
				// 删除失败后回查：平台已给出 pass 结论。
				_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":1}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":0}]}}`))
		}
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{expiredForms: []model.AuditorForm{
		{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	queriesAfterFirstRound := queryCnt
	mu.Unlock()
	if repo.revokedForm(42) == nil {
		t.Fatalf("platform concluded after delete attempt should set revoked_at")
	}

	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if queryCnt != queriesAfterFirstRound {
		t.Fatalf("revoked rows must not be scanned again, extra platform queries=%d", queryCnt-queriesAfterFirstRound)
	}
	if deleteCnt != 1 {
		t.Fatalf("revoked rows must not be deleted again, delete calls=%d", deleteCnt)
	}
}

// TestRevokeExpiredForms_DeleteErrorStatusUnknownRetried 删除失败后回查也失败（网络/非法响应）时，
// 无法确认条目是否还在，不能标记完成，下一轮必须重试。
func TestRevokeExpiredForms_DeleteErrorStatusUnknownRetried(t *testing.T) {
	var mu sync.Mutex
	deleteCnt := 0
	queryCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			mu.Lock()
			deleteCnt++
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`boom`))
		default:
			mu.Lock()
			queryCnt++
			n := queryCnt
			mu.Unlock()
			// 奇数号为撤销前的状态查询（仍 pending），偶数号为删除失败后的回查（异常）。
			if n%2 == 0 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`boom`))
				return
			}
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":0}]}}`))
		}
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{expiredForms: []model.AuditorForm{
		{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeExpiredForms(context.Background())
	if repo.revokedForm(42) != nil {
		t.Fatalf("unknown platform status must not set revoked_at")
	}

	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if repo.revokedForm(42) != nil {
		t.Fatalf("unknown platform status must not set revoked_at on retry")
	}
	if deleteCnt != 2 {
		t.Fatalf("unknown platform status should retry next round, delete calls=%d", deleteCnt)
	}
}

// TestRevokeExpiredForms_DeleteResponseShapeErrorConfirmedGone 平台以 200 + 非预期 data 形状
// 返回删除结果时，SDK 会判为业务失败；回查确认条目已不在平台后仍应视为撤销成功，避免每小时重试。
func TestRevokeExpiredForms_DeleteResponseShapeErrorConfirmedGone(t *testing.T) {
	var mu sync.Mutex
	deleteCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			mu.Lock()
			deleteCnt++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":null}`))
		default:
			// 首次回查仍 pending（删除前），删除后的回查返回空集。
			mu.Lock()
			gone := deleteCnt > 0
			mu.Unlock()
			if gone {
				_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":0}]}}`))
		}
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{expiredForms: []model.AuditorForm{
		{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if deleteCnt != 1 {
		t.Fatalf("expected exactly one delete attempt, got %d", deleteCnt)
	}
	if repo.revokedForm(42) == nil {
		t.Fatalf("item confirmed gone after delete must set revoked_at")
	}
}

// TestRevokeExpiredForms_MarkRevokedFailureRetried 撤销成功但写 revoked_at 失败时，
// 该行不会被隐藏，下一轮会再次扫描并补写标记（平台条目缺失时不会重复删除）。
func TestRevokeExpiredForms_MarkRevokedFailureRetried(t *testing.T) {
	var mu sync.Mutex
	deleteCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			mu.Lock()
			deleteCnt++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":42}`))
		default:
			mu.Lock()
			gone := deleteCnt > 0
			mu.Unlock()
			if gone {
				_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[{"status":0}]}}`))
		}
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{
		expiredForms:   []model.AuditorForm{{Id: 42, ActivityId: 7, Subject: SubjectActivity, Status: "pending"}},
		markRevokedErr: errors.New("db down"),
	}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeExpiredForms(context.Background())
	if repo.revokedForm(42) != nil {
		t.Fatalf("mark failure must not persist revoked_at")
	}

	repo.markRevokedErr = nil
	svc.RevokeExpiredForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if repo.revokedForm(42) == nil {
		t.Fatalf("retry should persist revoked_at")
	}
	if deleteCnt != 1 {
		t.Fatalf("platform item already gone, must not delete twice, got %d", deleteCnt)
	}
}

// TestPlatformStatusMissingIsSentinel 平台无条目时返回可判定的哨兵错误，撤销流程据此区分"已无需撤销"。
func TestPlatformStatusMissingIsSentinel(t *testing.T) {
	svc, _ := newAuditorServiceWithServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
	})

	_, err := svc.PlatformStatus(context.Background(), 42)
	if !errors.Is(err, ErrAuditorItemNotFound) {
		t.Fatalf("expected ErrAuditorItemNotFound, got %v", err)
	}
}

// TestPlatformStatus 平台状态映射与条目数校验：仅当恰好一条时才采信，否则报错。
func TestPlatformStatus(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
		want       string
		wantError  bool
	}{
		{name: "pending", body: `{"msg":"","code":200,"data":{"items":[{"status":0}]}}`, want: "pending"},
		{name: "pass", body: `{"msg":"","code":200,"data":{"items":[{"status":1}]}}`, want: "pass"},
		{name: "reject", body: `{"msg":"","code":200,"data":{"items":[{"status":2}]}}`, want: "reject"},
		{name: "unknown status", body: `{"msg":"","code":200,"data":{"items":[{"status":99}]}}`, want: ""},
		{name: "empty items", body: `{"msg":"","code":200,"data":{"items":[]}}`, wantError: true},
		{name: "two items", body: `{"msg":"","code":200,"data":{"items":[{"status":1},{"status":2}]}}`, wantError: true},
		{name: "data type illegal", body: `{"msg":"","code":200,"data":"boom"}`, wantError: true},
		{name: "http 500", statusCode: http.StatusInternalServerError, body: `boom`, wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, _ := newAuditorServiceWithServer(t, func(w http.ResponseWriter, _ *http.Request) {
				if tt.statusCode != 0 {
					w.WriteHeader(tt.statusCode)
				}
				_, _ = w.Write([]byte(tt.body))
			})

			got, err := svc.PlatformStatus(context.Background(), 42)
			if tt.wantError {
				if err == nil {
					t.Fatalf("expected error, got status %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("expected status %q, got %q", tt.want, got)
			}
		})
	}
}

// TestRevokeOrphanPostForms_RevokesAndCloses 已删帖子的 pending 表单要撤销平台条目并写 revoked_at；
// 已关闭的行不再回查平台，避免每小时重复请求。
func TestRevokeOrphanPostForms_RevokesAndCloses(t *testing.T) {
	var mu sync.Mutex
	var deleted []string
	queryCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			queryCnt++
			mu.Unlock()
			ids := r.URL.Query().Get("ids")
			_, _ = fmt.Fprintf(w, `{"msg":"","code":200,"data":{"items":[{"status":0,"hook_id":%s}]}}`, ids)
		case http.MethodDelete:
			mu.Lock()
			deleted = append(deleted, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"msg":"","code":200,"data":9}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{orphanForms: []model.AuditorForm{
		{Id: 9, ActivityId: 1001, Subject: SubjectPost, Status: "pending", PushedAt: func() *time.Time { now := time.Now(); return &now }()},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeOrphanPostForms(context.Background())

	mu.Lock()
	if len(deleted) != 1 || !strings.HasSuffix(deleted[0], "/9") {
		mu.Unlock()
		t.Fatalf("orphan post form should be deleted on platform, got %v", deleted)
	}
	queriesAfterFirstRound := queryCnt
	mu.Unlock()

	if repo.orphanForms[0].RevokedAt == nil {
		t.Fatalf("revoked orphan form must be marked with revoked_at")
	}

	svc.RevokeOrphanPostForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if queryCnt != queriesAfterFirstRound {
		t.Fatalf("revoked rows must not be scanned again, extra platform queries=%d", queryCnt-queriesAfterFirstRound)
	}
	if len(deleted) != 1 {
		t.Fatalf("revoked rows must not be deleted again, got %v", deleted)
	}
}

// TestRevokeOrphanPostForms_SkipsPlatformForNeverPushed 从未推送、也没被占用的孤儿表单
// 不可能存在于平台，直接关闭本地行，不必为不存在的 id 打一次查询。
func TestRevokeOrphanPostForms_SkipsPlatformForNeverPushed(t *testing.T) {
	var mu sync.Mutex
	queryCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queryCnt++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	repo := &fakeAuditorRepo{orphanForms: []model.AuditorForm{
		{Id: 11, ActivityId: 2002, Subject: SubjectPost, Status: "pending"},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeOrphanPostForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if queryCnt != 0 {
		t.Fatalf("never-pushed form must not query platform, got %d", queryCnt)
	}
	if repo.orphanForms[0].RevokedAt == nil {
		t.Fatalf("never-pushed orphan form should be closed locally")
	}
}

// TestReconcilePendingForms_BusinessFailureDoesNotRequeue 平台返回非成功业务码时不能当成
// "条目缺失"去重推：条目可能还在，只是这次查询被拒。对账应记错误并留待下一轮。
func TestReconcilePendingForms_BusinessFailureDoesNotRequeue(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// data 形状不合法，SDK 会给出非成功业务码（不是"条目为空"），用于覆盖"业务失败≠缺失"。
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":123}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	pushed := time.Now()
	repo := &fakeAuditorRepo{
		requeueAllowed: true,
		pushedPending: []model.AuditorForm{
			{Id: 42, ActivityId: 1001, Subject: SubjectPost, Status: "pending", PushedAt: &pushed},
		},
	}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.ReconcilePendingForms(context.Background())

	if len(repo.resetPushedIds) != 0 {
		t.Fatalf("platform business failure must not be treated as a missing item, got requeue %v", repo.resetPushedIds)
	}
}

// TestRevokeOrphanPostForms_AdvancesCursorPastActiveLease 一批全是"上传进行中"的表单时，
// 跳过也要推进游标，否则外层循环会原地重读同一批直到 ctx 到期，并挡住后面的 id。
func TestRevokeOrphanPostForms_AdvancesCursorPastActiveLease(t *testing.T) {
	var mu sync.Mutex
	queryCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queryCnt++
		mu.Unlock()
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}

	lease := time.Now().Add(time.Minute)
	forms := make([]model.AuditorForm, 0, revokeBatchSize)
	for i := 1; i <= revokeBatchSize; i++ {
		forms = append(forms, model.AuditorForm{
			Id: int64(i), ActivityId: int64(1000 + i), Subject: SubjectPost, Status: "pending", ClaimedAt: &lease,
		})
	}
	repo := &fakeAuditorRepo{orphanForms: forms}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	svc.RevokeOrphanPostForms(ctx)

	if ctx.Err() != nil {
		t.Fatalf("orphan revoke must finish instead of looping on the same leased batch")
	}
	mu.Lock()
	defer mu.Unlock()
	if queryCnt != 0 {
		t.Fatalf("forms with an active upload lease must not be queried, got %d", queryCnt)
	}
	if repo.revokedForm(1) != nil {
		t.Fatalf("forms with an active upload lease must not be revoked")
	}
}

// TestRevokeOrphanPostForms_ExpiredClaimChecksPlatform 曾被占用但没标记 pushed_at 的表单
// 可能已经在平台上（上传成功、写库失败），租约到期后必须回查平台再决定撤销，而不是直接本地关闭。
func TestRevokeOrphanPostForms_ExpiredClaimChecksPlatform(t *testing.T) {
	var mu sync.Mutex
	queryCnt := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queryCnt++
		mu.Unlock()
		_, _ = w.Write([]byte(`{"msg":"","code":200,"data":{"items":[]}}`))
	}))
	defer srv.Close()

	cli, err := client.NewClient(client.Config{ApiKey: "k", Region: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-time.Minute)
	repo := &fakeAuditorRepo{orphanForms: []model.AuditorForm{
		{Id: 9, ActivityId: 1001, Subject: SubjectPost, Status: "pending", ClaimedAt: &expired},
	}}
	svc := &auditorService{MuxiCli: cli, AuditorRepo: repo, l: zap.NewNop()}

	svc.RevokeOrphanPostForms(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if queryCnt != 1 {
		t.Fatalf("expired claim might already be on platform, expected one status query, got %d", queryCnt)
	}
	if repo.revokedForm(9) == nil {
		t.Fatalf("form must be closed after平台确认条目不存在")
	}
}
