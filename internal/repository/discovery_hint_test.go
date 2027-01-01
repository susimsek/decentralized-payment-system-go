package repository

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/gorm"
)

type discoveryHintCase struct {
	name          string
	foreign, fail bool
}

func TestDiscoveryHintIsAccountScopedAndNeverChangesPayment(t *testing.T) {
	for _, tc := range []discoveryHintCase{{"accepted", false, false}, {"foreign", true, false}, {"database failure", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			assertDiscoveryHint(t, tc)
		})
	}
	if _, err := NewPayments(nil, 1, false).SetDiscoveryHint(context.Background(), uuid.New(), "x"); err == nil {
		t.Fatal("missing principal accepted")
	}
}

func assertDiscoveryHint(t *testing.T, tc discoveryHintCase) {
	t.Helper()
	repo, mock := mockRepository(t)
	p, _ := discoveryRepositoryFixture()
	hash := "0x" + strings.Repeat("a", 64)
	mock.ExpectBegin()
	query := mock.ExpectQuery(`SELECT .* FROM "payments" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3 .*FOR UPDATE`).WithArgs(repositoryTestAccount, false, p.ID, 1)
	if tc.foreign {
		query.WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectRollback()
	} else {
		query.WillReturnRows(discoveryPaymentRows(p))
		insert := mock.ExpectExec(`INSERT INTO payment_discovery_hints`).WithArgs(p.ID, hash)
		if tc.fail {
			insert.WillReturnError(errors.New("database failure"))
			mock.ExpectRollback()
		} else {
			insert.WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()
		}
	}
	got, err := repo.SetDiscoveryHint(repositoryTestContext(), p.ID, hash)
	if tc.foreign && !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign: %v", err)
	}
	if tc.fail && err == nil {
		t.Fatal("database failure not propagated")
	}
	if !tc.foreign && !tc.fail && (err != nil || got.Status != p.Status || got.TransactionHash != nil) {
		t.Fatalf("got=%#v err=%v", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoveryHintRejectsDirectPayment(t *testing.T) {
	repo, mock := mockRepository(t)
	p, _ := discoveryRepositoryFixture()
	p.DepositAddress, p.DiscoveryNextBlock = nil, nil
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3 .*FOR UPDATE`).WithArgs(repositoryTestAccount, false, p.ID, 1).WillReturnRows(discoveryPaymentRows(p))
	mock.ExpectRollback()
	if _, err := repo.SetDiscoveryHint(repositoryTestContext(), p.ID, "0x"+strings.Repeat("a", 64)); err == nil {
		t.Fatal("direct payment accepted")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoveryBatchReservesPriorityAndExcludesDuplicates(t *testing.T) {
	repo, mock := mockRepository(t)
	priorityID, ordinaryID := uuid.New(), uuid.New()
	mock.ExpectQuery(`SELECT payments\.\* FROM "payments" JOIN payment_discovery_hints AS h .*`).
		WithArgs(false, uint64(31337), entity.PaymentPending, entity.PaymentConfirmed, entity.PaymentExpired, 10).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(priorityID, entity.PaymentPending))
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE .* AND id NOT IN \(\$6\).*`).
		WithArgs(false, uint64(31337), entity.PaymentPending, entity.PaymentConfirmed, entity.PaymentExpired, priorityID, 99).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(ordinaryID, entity.PaymentPending))
	payments, err := repo.DiscoveryBatch(context.Background(), 100)
	if err != nil || len(payments) != 2 || payments[0].ID != priorityID || payments[1].ID != ordinaryID {
		t.Fatalf("payments=%#v err=%v", payments, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.DiscoveryBatch(context.Background(), 0); err != nil || len(got) != 0 {
		t.Fatalf("empty limit: %v %v", got, err)
	}
}
