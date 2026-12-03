package service

import (
	"context"
	"testing"

	"github.com/raiki02/EG/internal/model"
	"go.uber.org/zap"
)

// TestPostRejectReasonsOnlyForRejected 只有审核不通过的帖子才透出原因；
// 平台在 pass 时也可能带 msg，不能当作驳回原因展示。
func TestPostRejectReasonsOnlyForRejected(t *testing.T) {
	aud := &fakeAuditorSvc{reasons: map[int64]string{1: "含敏感内容", 2: "通过时也带的原因"}}
	svc := &PostService{aud: aud, l: zap.NewNop()}

	got := svc.RejectReasons(context.Background(),
		model.Post{Id: 1, IsChecking: model.StanceReject},
		model.Post{Id: 2, IsChecking: model.StancePass},
	)

	if got[1] != "含敏感内容" {
		t.Fatalf("expected reason for rejected post, got %+v", got)
	}
	if _, ok := got[2]; ok {
		t.Fatalf("pass post must not carry rejectReason, got %+v", got)
	}
	if len(aud.reasonIds) != 1 || aud.reasonIds[0] != 1 {
		t.Fatalf("only rejected post should be queried, got %v", aud.reasonIds)
	}
}

// TestPostRejectReasonsNoRejected 没有被驳回的帖子时不查库。
func TestPostRejectReasonsNoRejected(t *testing.T) {
	aud := &fakeAuditorSvc{}
	svc := &PostService{aud: aud, l: zap.NewNop()}

	if got := svc.RejectReasons(context.Background(), model.Post{Id: 1, IsChecking: "checking"}); got != nil {
		t.Fatalf("expected nil reasons, got %+v", got)
	}
	if len(aud.reasonIds) != 0 {
		t.Fatalf("no rejected post, expected no query, got ids %v", aud.reasonIds)
	}
}
