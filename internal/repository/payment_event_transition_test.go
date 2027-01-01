package repository

import (
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/gorm"
)

func TestChainStateEventPreservesPreviousStatus(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, reason string
	}{
		{"confirmed", entity.PaymentSubmitted, entity.PaymentConfirmed, "confirmed"},
		{"failed", entity.PaymentSubmitted, entity.PaymentFailed, "failed"},
		{"replacement", entity.PaymentSubmitted, entity.PaymentReorged, "transaction_replaced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, mock := mockRepository(t)
			id := uuid.New()
			mock.ExpectBegin()
			mock.ExpectExec(`UPDATE "payments"`).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`INSERT INTO "payment_events"`).
				WithArgs(id, tc.from, tc.to, tc.reason, sqlmock.AnyArg()).
				WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
			mock.ExpectCommit()
			err := repo.db.Transaction(func(tx *gorm.DB) error {
				return writeChainState(tx, entity.Payment{ID: id, Status: tc.from}, tc.to, "0xabc", tc.reason, true)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
