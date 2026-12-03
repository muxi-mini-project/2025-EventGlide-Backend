package dao

import (
	"context"
	"database/sql/driver"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/raiki02/EG/config"
	"github.com/raiki02/EG/internal/model"
	"github.com/raiki02/EG/pkg/logger"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func newFeedDaoForTest(t *testing.T) (*FeedDao, sqlmock.Sqlmock) {
	return newFeedDaoWithPostEffectForTest(t, "")
}

// newFeedDaoWithPostEffectForTest 指定 effect.post 构造 DAO，覆盖 fast/slow 两种通知流可见性。
func newFeedDaoWithPostEffectForTest(t *testing.T, postEffect string) (*FeedDao, sqlmock.Sqlmock) {
	t.Helper()

	cfg := &config.Conf{}
	cfg.Auditor.Effect = config.AuditorEffect{Post: postEffect}

	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })

	gdb, err := gorm.Open(mysql.New(mysql.Config{Conn: sqlDB, SkipInitializeWithVersion: true}), &gorm.Config{
		NamingStrategy: schema.NamingStrategy{SingularTable: true},
	})
	if err != nil {
		t.Fatal(err)
	}

	return NewFeedDao(gdb, cfg, logger.NewLoggerSet()), mock
}

// TestFeedListQueriesAreOrderedAscending 锁定 feed 列表查询的排序契约：
// 前端把 feed 列表当升序输入做归并再倒序展示，排序键与方向都需保持稳定。
func TestFeedListQueriesAreOrderedAscending(t *testing.T) {
	ctx := context.Background()
	const sid = "S20250001"
	const feedOrder = " ORDER BY created_at ASC, id ASC$"

	cases := []struct {
		name  string
		query string
		args  []driver.Value
		run   func(*FeedDao) error
	}{
		{
			name:  "like",
			query: "SELECT \\* FROM `feed` WHERE receiver = \\? and action = \\? and student_id != \\?" + feedOrder,
			args:  []driver.Value{sid, "like", sid},
			run: func(fd *FeedDao) error {
				_, err := fd.GetLikeFeed(ctx, sid)
				return err
			},
		},
		{
			name:  "collect",
			query: "SELECT \\* FROM `feed` WHERE receiver = \\? and action = \\? and student_id != \\?" + feedOrder,
			args:  []driver.Value{sid, "collect", sid},
			run: func(fd *FeedDao) error {
				_, err := fd.GetCollectFeed(ctx, sid)
				return err
			},
		},
		{
			name:  "comment",
			query: "SELECT \\* FROM `feed` WHERE receiver = \\? and action = \\? and student_id != \\?" + feedOrder,
			args:  []driver.Value{sid, "comment", sid},
			run: func(fd *FeedDao) error {
				_, err := fd.GetCommentFeed(ctx, sid)
				return err
			},
		},
		{
			name:  "at",
			query: "SELECT \\* FROM `feed` WHERE receiver = \\? and action = \\? and student_id != \\?" + feedOrder,
			args:  []driver.Value{sid, "at", sid},
			run: func(fd *FeedDao) error {
				_, err := fd.GetAtFeed(ctx, sid)
				return err
			},
		},
		{
			name:  "auditor",
			query: "SELECT \\* FROM `approvement` WHERE stance = \\? and student_id = \\? ORDER BY created_at ASC, id ASC$",
			args:  []driver.Value{"pending", sid},
			run: func(fd *FeedDao) error {
				_, err := fd.GetAuditorFeed(ctx, sid)
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fd, mock := newFeedDaoForTest(t)

			mock.ExpectQuery(tc.query).WithArgs(tc.args...).
				WillReturnRows(sqlmock.NewRows([]string{"id"}))

			if err := tc.run(fd); err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestAccessiblePostBatchSQL 断言帖子可访问性批量判断按 post 主键一次 IN 查询（避免逐条 COUNT 的 N+1），
// 且过滤条件带 viewer（公开或本人帖）与审核可见（与详情/列表同口径，本人豁免）。
func TestAccessiblePostBatchSQL(t *testing.T) {
	fd, mock := newFeedDaoForTest(t)

	mock.ExpectQuery("SELECT `id` FROM `post` WHERE id IN \\(\\?,\\?\\)").
		WithArgs(int64(1001), int64(1002), model.PostVisibilityPublic, "S_viewer", "reject", "S_viewer").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1001))

	accessible, err := fd.AccessiblePostBatch(context.Background(), "S_viewer", []int64{1001, 1002})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !accessible[1001] || accessible[1002] {
		t.Fatalf("expected only 1001 to be accessible, got %+v", accessible)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAccessibleActivityBatchSQL 断言活动可展示性批量判断按活动主键一次 IN 查询，
// 且只排除审核结论为 reject 的活动（is_checking 为 NULL 的历史行仍算可展示）。
func TestAccessibleActivityBatchSQL(t *testing.T) {
	fd, mock := newFeedDaoForTest(t)

	mock.ExpectQuery("SELECT `id` FROM `activity` WHERE id IN \\(\\?,\\?\\) AND \\(is_checking IS NULL OR is_checking <> \\?\\)").
		WithArgs(int64(2001), int64(2002), "reject").
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2001))

	accessible, err := fd.AccessibleActivityBatch(context.Background(), []int64{2001, 2002})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !accessible[2001] || accessible[2002] {
		t.Fatalf("expected only 2001 to be accessible, got %+v", accessible)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestAccessiblePostBatchSlowEffectOnlyPass 帖子配成 slow（先审后发）时，通知流只放已通过的帖子，
// 审核中的帖子不再返回首图；作者自己的帖子仍可访问，与详情/列表同一套豁免口径。
func TestAccessiblePostBatchSlowEffectOnlyPass(t *testing.T) {
	fd, mock := newFeedDaoWithPostEffectForTest(t, config.EffectSlow)

	mock.ExpectQuery("SELECT `id` FROM `post` WHERE id IN \\(\\?\\)").
		WithArgs(int64(1001), model.PostVisibilityPublic, "S_viewer", "pass", "S_viewer").
		WillReturnRows(sqlmock.NewRows([]string{"id"}))

	accessible, err := fd.AccessiblePostBatch(context.Background(), "S_viewer", []int64{1001})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if accessible[1001] {
		t.Fatalf("slow 模式下审核中的帖子不得在通知流里可访问")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
