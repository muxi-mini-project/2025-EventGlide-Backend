package dao

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestSearchQueryUsesBangEscape(t *testing.T) {
	t.Run("activity", func(t *testing.T) {
		d, mock := newActDaoForTest(t)
		mock.ExpectQuery(`SELECT .*title like \? ESCAPE '!'`).
			WithArgs("%a!%b%", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectQuery(`SELECT count\(\*\) FROM .*title like \? ESCAPE '!'`).
			WithArgs("%a!%b%", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

		if _, err := d.FindActByName(context.Background(), "a%b", 1, 10); err != nil {
			t.Fatalf("FindActByName error: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("post", func(t *testing.T) {
		d, mock := newPostDaoForTest(t)
		mock.ExpectQuery(`SELECT .*title like \? ESCAPE '!'`).
			WithArgs("%a!_b%", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectQuery(`SELECT count\(\*\) FROM .*title like \? ESCAPE '!'`).
			WithArgs("%a!_b%", sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))

		if _, err := d.FindPostByName(context.Background(), "a_b", 1, 10); err != nil {
			t.Fatalf("FindPostByName error: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}
