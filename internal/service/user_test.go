package service

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/raiki02/EG/internal/dao"
	"github.com/raiki02/EG/internal/errs"
	"github.com/raiki02/EG/internal/repo"
	"github.com/raiki02/EG/pkg/logger"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

func newUserServiceForVerifyTest(t *testing.T) (*UserService, sqlmock.Sqlmock) {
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

	ls := logger.NewLoggerSet()
	us := &UserService{
		udh: repo.NewUserRepo(dao.NewUserDao(gdb, ls), nil),
		l:   ls.User.Named("service"),
	}
	return us, mock
}

// TestVerifyUserUnifiedError 用户不存在与姓名不匹配必须返回同一错误，避免存在性/真名枚举。
func TestVerifyUserUnifiedError(t *testing.T) {
	const sid = "2021000001"
	ctx := context.Background()

	t.Run("用户不存在", func(t *testing.T) {
		us, mock := newUserServiceForVerifyTest(t)
		mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id = \\? ORDER BY `user`.`id` LIMIT \\?").
			WithArgs(sid, 1).
			WillReturnError(gorm.ErrRecordNotFound)

		valid, err := us.VerifyUser(ctx, sid, "张三")
		if valid {
			t.Fatal("用户不存在时 valid 应为 false")
		}
		if !errors.Is(err, errs.ErrRealNameMismatch) {
			t.Fatalf("应返回统一错误 ErrRealNameMismatch，got %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("数据库故障", func(t *testing.T) {
		us, mock := newUserServiceForVerifyTest(t)
		mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id = \\? ORDER BY `user`\\.`id` LIMIT \\?").
			WithArgs(sid, 1).
			WillReturnError(errors.New("db timeout"))

		valid, err := us.VerifyUser(ctx, sid, "张三")
		if valid {
			t.Fatal("数据库故障时 valid 应为 false")
		}
		if errors.Is(err, errs.ErrRealNameMismatch) || !errors.Is(err, errs.ErrInternal) {
			t.Fatalf("数据库故障应返回内部错误而不是姓名不匹配，got %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("姓名不匹配与匹配", func(t *testing.T) {
		us, mock := newUserServiceForVerifyTest(t)
		cols := []string{"id", "student_id", "real_name"}
		mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id = \\? ORDER BY `user`.`id` LIMIT \\?").
			WithArgs(sid, 1).
			WillReturnRows(sqlmock.NewRows(cols).AddRow(1, sid, "张三"))
		valid, err := us.VerifyUser(ctx, sid, "李四")
		if valid || !errors.Is(err, errs.ErrRealNameMismatch) {
			t.Fatalf("姓名不匹配应返回统一错误，got valid=%v err=%v", valid, err)
		}

		mock.ExpectQuery("SELECT \\* FROM `user` WHERE student_id = \\? ORDER BY `user`.`id` LIMIT \\?").
			WithArgs(sid, 1).
			WillReturnRows(sqlmock.NewRows(cols).AddRow(1, sid, "张三"))
		valid, err = us.VerifyUser(ctx, sid, "张三")
		if !valid || err != nil {
			t.Fatalf("姓名匹配应通过，got valid=%v err=%v", valid, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}
