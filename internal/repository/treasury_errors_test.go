package repository

import (
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
)

func TestActivateDueTreasuryDatabaseErrors(t *testing.T) {
	failure := errors.New("database unavailable")
	pending, active := uuid.New(), uuid.New()
	tests := []struct {
		name  string
		setup func(sqlmock.Sqlmock)
	}{
		{"read pending", func(m sqlmock.Sqlmock) {
			m.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnError(failure)
		}},
		{"read active", func(m sqlmock.Sqlmock) {
			expectDuePending(m, pending)
			m.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4.*FOR UPDATE`).WillReturnError(failure)
		}},
		{"replace active", func(m sqlmock.Sqlmock) {
			expectDueActive(m, pending, active)
			m.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnError(failure)
		}},
		{"audit replacement", func(m sqlmock.Sqlmock) {
			expectDueActive(m, pending, active)
			m.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnError(failure)
		}},
		{"activate pending", func(m sqlmock.Sqlmock) {
			expectDueActive(m, pending, active)
			m.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
			m.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnError(failure)
		}},
		{"audit activation", func(m sqlmock.Sqlmock) {
			expectDueActive(m, pending, active)
			m.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
			m.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnError(failure)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			repo, mock := mockRepository(t)
			mock.ExpectBegin()
			tc.setup(mock)
			mock.ExpectRollback()
			err := repo.db.Transaction(func(tx *gorm.DB) error {
				return activateDueTreasury(tx, tenancy.Scope{AccountID: uuid.New()}, 31337)
			})
			if !errors.Is(err, failure) {
				t.Fatalf("got %v", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func expectDuePending(m sqlmock.Sqlmock, pending uuid.UUID) {
	m.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(pending, "pending"))
}

func expectDueActive(m sqlmock.Sqlmock, pending, active uuid.UUID) {
	expectDuePending(m, pending)
	m.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(active, "active"))
}
