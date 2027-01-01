package repository

import (
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

func TestAttachTransactionPersistsNonceAtomically(t *testing.T) {
	repo, mock := mockRepository(t)
	id, hash := uuid.New(), "0xabc"
	pending := entity.Payment{ID: id, Status: entity.PaymentPending}
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3 .*FOR UPDATE`).WithArgs(repositoryTestAccount, false, id, 1).WillReturnRows(paymentRows(pending))
	mock.ExpectExec(`INSERT INTO "payment_transaction_hashes"`).WithArgs(hash, id).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "payments" SET .*"transaction_nonce"=\$[0-9]+.*`).WithArgs(nil, entity.PaymentSubmitted, hash, "42", sqlmock.AnyArg(), id).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectCommit()
	if err := repo.AttachTransactionWithNonce(repositoryTestContext(), id, hash, "42"); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
