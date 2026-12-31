package main

import (
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/raiki02/EG/pkg/encrypt"
	"regexp"
	"testing"
)

const oldSecret = "legacy-short"
const newSecret = "synthetic-0123456789abcdef0123456789abcdef"

func TestRotateAllRollsBackOnBadCiphertext(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, target := range targets {
		mock.ExpectQuery(regexp.QuoteMeta(checkEngineSQL)).WithArgs(target.table).WillReturnRows(sqlmock.NewRows([]string{"ENGINE"}).AddRow("InnoDB"))
	}
	mock.ExpectBegin()
	query := regexp.QuoteMeta("SELECT id, real_name FROM user WHERE id > ? ORDER BY id LIMIT ? FOR UPDATE")
	mock.ExpectQuery(query).WithArgs(int64(0), batchSize).WillReturnRows(sqlmock.NewRows([]string{"id", "real_name"}).AddRow(1, "v1:invalid"))
	mock.ExpectRollback()
	if err := rotateAll(db, oldSecret, newSecret, false); err == nil {
		t.Fatal("corrupt data should abort")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRotateTableWritesAndDryRunDoesNot(t *testing.T) {
	for _, dry := range []bool{false, true} {
		t.Run(map[bool]string{true: "dry", false: "apply"}[dry], func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			t.Setenv(encrypt.EnvKey, oldSecret)
			encrypt.SetKey("")
			old, err := encrypt.Encrypt("synthetic")
			if err != nil {
				t.Fatal(err)
			}
			mock.ExpectBegin()
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			query := regexp.QuoteMeta("SELECT id, real_name FROM user WHERE id > ? ORDER BY id LIMIT ? FOR UPDATE")
			mock.ExpectQuery(query).WithArgs(int64(0), batchSize).WillReturnRows(sqlmock.NewRows([]string{"id", "real_name"}).AddRow(1, old))
			if !dry {
				mock.ExpectExec(regexp.QuoteMeta("UPDATE user SET real_name = ? WHERE id = ?")).WithArgs(sqlmock.AnyArg(), int64(1)).WillReturnResult(sqlmock.NewResult(0, 1))
			}
			mock.ExpectQuery(query).WithArgs(int64(1), batchSize).WillReturnRows(sqlmock.NewRows([]string{"id", "real_name"}))
			mock.ExpectRollback()
			if err := rotateTable(tx, targets[0], oldSecret, newSecret, dry); err != nil {
				t.Fatal(err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRotationRefusesNontransactionalTableBeforeBegin(t *testing.T) {
	for _, engine := range []string{"MyISAM", ""} {
		t.Run(engine, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			rows := sqlmock.NewRows([]string{"ENGINE"})
			if engine != "" {
				rows.AddRow(engine)
			}
			mock.ExpectQuery(regexp.QuoteMeta(checkEngineSQL)).WithArgs(targets[0].table).WillReturnRows(rows)
			if err := rotateAll(db, oldSecret, newSecret, false); err == nil {
				t.Fatal("rotation accepted non-InnoDB or missing table")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
