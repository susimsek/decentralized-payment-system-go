package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/gorm"
)

func replacementFixture() (entity.Payment, string) {
	original, nonce, candidate := "0xaaa", "7", "0xbbb"
	return entity.Payment{ID: uuid.New(), Status: entity.PaymentSubmitted, TransactionHash: &original, TransactionNonce: &nonce}, candidate
}

func expectReplacementPayment(mock sqlmock.Sqlmock, payment entity.Payment) {
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3 .*FOR UPDATE`).WithArgs(repositoryTestAccount, false, payment.ID, 1).WillReturnRows(paymentRows(payment))
}

func TestSetReplacementCandidate(t *testing.T) {
	t.Run("persist candidate without claiming hash", func(t *testing.T) {
		assertReplacementCandidateCreated(t)
	})
	t.Run("same candidate is idempotent", func(t *testing.T) {
		assertReplacementCandidateRepeated(t)
	})
	for _, name := range []string{"missing original nonce", "same as original", "terminal status", "foreign payment"} {
		t.Run(name, func(t *testing.T) {
			assertInvalidReplacementCandidate(t, name)
		})
	}
	t.Run("different candidate supersedes previous candidate", func(t *testing.T) {
		assertReplacementCandidateSuperseded(t)
	})

	t.Run("authentication required", func(t *testing.T) {
		assertReplacementAuthentication(t)
	})
}

func assertReplacementCandidateCreated(t *testing.T) {
	t.Helper()
	repo, mock := mockRepository(t)
	payment, candidate := replacementFixture()
	mock.ExpectBegin()
	expectReplacementPayment(mock, payment)
	mock.ExpectExec(`UPDATE "payments" SET .*`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	got, err := repo.SetReplacementCandidate(repositoryTestContext(), payment.ID, candidate)
	if err != nil || got.ReplacementHash == nil || *got.ReplacementHash != candidate || got.ReconciliationVersion != payment.ReconciliationVersion+1 {
		t.Fatalf("candidate = %#v, %v", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func assertReplacementCandidateRepeated(t *testing.T) {
	t.Helper()
	repo, mock := mockRepository(t)
	payment, candidate := replacementFixture()
	payment.ReplacementHash = &candidate
	mock.ExpectBegin()
	expectReplacementPayment(mock, payment)
	mock.ExpectCommit()
	got, err := repo.SetReplacementCandidate(repositoryTestContext(), payment.ID, candidate)
	if err != nil || got.ReplacementHash == nil || *got.ReplacementHash != candidate || got.ReconciliationVersion != payment.ReconciliationVersion {
		t.Fatalf("candidate = %#v, %v", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func assertReplacementCandidateSuperseded(t *testing.T) {
	t.Helper()
	repo, mock := mockRepository(t)
	payment, candidate := replacementFixture()
	other := "0xccc"
	payment.ReplacementHash = &other
	mock.ExpectBegin()
	expectReplacementPayment(mock, payment)
	mock.ExpectExec(`UPDATE "payments" SET .*`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	got, err := repo.SetReplacementCandidate(repositoryTestContext(), payment.ID, candidate)
	if err != nil || got.ReplacementHash == nil || *got.ReplacementHash != candidate || got.ReconciliationVersion != payment.ReconciliationVersion+1 {
		t.Fatalf("candidate = %#v, %v", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func assertReplacementAuthentication(t *testing.T) {
	t.Helper()
	repo, mock := mockRepository(t)
	_, err := repo.SetReplacementCandidate(context.Background(), uuid.New(), "hash")
	if err == nil {
		t.Fatal("missing principal accepted")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func assertInvalidReplacementCandidate(t *testing.T, name string) {
	t.Helper()
	repo, mock := mockRepository(t)
	payment, candidate := replacementFixture()
	switch name {
	case "missing original nonce":
		payment.TransactionNonce = nil
	case "same as original":
		candidate = *payment.TransactionHash
	case "terminal status":
		payment.Status = entity.PaymentConfirmed
	}
	mock.ExpectBegin()
	if name == "foreign payment" {
		mock.ExpectQuery(`SELECT .* FROM "payments" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3 .*FOR UPDATE`).WithArgs(repositoryTestAccount, false, payment.ID, 1).WillReturnRows(sqlmock.NewRows(paymentColumns))
	} else {
		expectReplacementPayment(mock, payment)
	}
	mock.ExpectRollback()
	_, err := repo.SetReplacementCandidate(repositoryTestContext(), payment.ID, candidate)
	wanted := ErrReplacementConflict
	if name == "foreign payment" {
		wanted = gorm.ErrRecordNotFound
	}
	if !errors.Is(err, wanted) {
		t.Fatalf("error = %v, want %v", err, wanted)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

type replacementResolutionCase struct {
	name        string
	pays, stale bool
}

func TestResolveReplacementUsesCheckpointAndSnapshot(t *testing.T) {
	for _, tc := range []replacementResolutionCase{
		{"matching confirmed replacement", true, false}, {"nonpaying replacement", false, false}, {"stale snapshot", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertReplacementResolution(t, tc)
		})
	}
}

func assertReplacementResolution(t *testing.T, tc replacementResolutionCase) {
	t.Helper()
	repo, mock := mockRepository(t)
	payment, candidate := replacementFixture()
	payment.ReplacementHash = &candidate
	current := payment
	if tc.stale {
		current.ReconciliationVersion++
	}
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(paymentRows(current))
	if !tc.stale {
		if tc.pays {
			mock.ExpectExec(`INSERT INTO "payment_transaction_hashes"`).WithArgs(candidate, payment.ID).WillReturnResult(sqlmock.NewResult(0, 1))
		}
		mock.ExpectExec(`UPDATE "payments" SET .*`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		if tc.pays {
			mock.ExpectExec(`UPDATE "payments" SET .*`).WillReturnResult(sqlmock.NewResult(0, 1))
		}
	}
	mock.ExpectCommit()
	applied, err := repo.ResolveReplacement(context.Background(), payment, tc.pays, "0xbeef", *testAnchor)
	if err != nil || applied == tc.stale {
		t.Fatalf("applied = %v, err = %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestReplacementCheckpointAndEventFailureDoNotAdvancePayment(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frozen bool
	}{{"frozen checkpoint", true}, {"event write fails", false}} {
		t.Run(tc.name, func(t *testing.T) {
			repo, mock := mockRepository(t)
			payment, candidate := replacementFixture()
			payment.ReplacementHash = &candidate
			mock.ExpectBegin()
			if tc.frozen {
				mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WithArgs(testAnchor.ChainID, 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(testAnchor.ChainID, testAnchor.Height, testAnchor.Hash.Hex(), testAnchor.Revision, true, true))
				mock.ExpectCommit()
			} else {
				expectCheckpointGuard(mock)
				mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(paymentRows(payment))
				mock.ExpectExec(`UPDATE "payments" SET .*`).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnError(errors.New("write failed"))
				mock.ExpectRollback()
			}
			applied, err := repo.ResolveReplacement(context.Background(), payment, false, "0xbeef", *testAnchor)
			if applied || (err != nil) == tc.frozen {
				t.Fatalf("applied = %v, err = %v", applied, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestResolveReplacementDoesNotClaimAnotherPaymentsHash(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, candidate := replacementFixture()
	payment.ReplacementHash = &candidate
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(paymentRows(payment))
	mock.ExpectExec(`INSERT INTO "payment_transaction_hashes"`).WithArgs(candidate, payment.ID).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT .* FROM "payment_transaction_hashes" WHERE transaction_hash = \$1 .*`).WithArgs(candidate, 1).WillReturnRows(sqlmock.NewRows([]string{"transaction_hash", "payment_id"}).AddRow(candidate, uuid.New()))
	mock.ExpectRollback()
	applied, err := repo.ResolveReplacement(context.Background(), payment, true, "0xbeef", *testAnchor)
	if applied || !errors.Is(err, gorm.ErrDuplicatedKey) {
		t.Fatalf("applied = %v, err = %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestResolveReplacementRejectsChangedCandidate(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, candidate := replacementFixture()
	payment.ReplacementHash = &candidate
	current := payment
	other := "0xccc"
	current.ReplacementHash = &other
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(paymentRows(current))
	mock.ExpectCommit()
	applied, err := repo.ResolveReplacement(context.Background(), payment, true, "0xbeef", *testAnchor)
	if applied || err != nil {
		t.Fatalf("applied = %v, err = %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
