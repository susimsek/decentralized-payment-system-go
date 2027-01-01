package repository

import (
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

func TestAttachTransactionExpiredUnderLock(t *testing.T) {
	repo, mock := mockRepository(t)
	id := uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "payments" .*FOR UPDATE`).WillReturnRows(paymentRows(entity.Payment{ID: id, Status: entity.PaymentPending}))
	mock.ExpectExec(`INSERT INTO "payment_transaction_hashes"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "payments" SET .* WHERE expires_at > clock_timestamp\(\) AND "id" = \$[0-9]+`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectRollback()
	if err := repo.AttachTransaction(repositoryTestContext(), id, "hash"); !errors.Is(err, ErrPaymentExpired) {
		t.Fatalf("attach = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
