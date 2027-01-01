package repository

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

func discoveryRepositoryFixture() (entity.Payment, entity.DiscoveryResult) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	addr, next := "0x1111111111111111111111111111111111111111", uint64(10)
	p := entity.Payment{ID: uuid.New(), ChainID: testAnchor.ChainID, Status: entity.PaymentPending, PayerAddress: "0x1111111111111111111111111111111111111111", RecipientAddress: "treasury", AmountWei: "100", CreatedAt: at, ExpiresAt: at.Add(time.Hour), DepositAddress: &addr, DiscoveryNextBlock: &next}
	return p, entity.DiscoveryResult{Height: next, BlockTime: at.Add(20 * time.Minute), BlockHash: "0x" + strings.Repeat("1", 64), Anchor: *testAnchor}
}

func discoveryPaymentRows(p entity.Payment) *sqlmock.Rows {
	columns := append(append([]string(nil), paymentColumns...), "deposit_address", "discovery_next_block", "expires_at")
	return sqlmock.NewRows(columns).AddRow(p.ID, p.IdempotencyKey, p.ChainID, p.PayerAddress, p.RecipientAddress, p.AmountWei, p.Status, p.TransactionHash, p.TransactionNonce, p.ReplacementHash, p.ReceiptBlockHash, p.FinalityVerified, p.ReconciliationVersion, p.CreatedAt, p.UpdatedAt, p.DepositAddress, p.DiscoveryNextBlock, p.ExpiresAt)
}

func TestDiscoveryRepositoryRejectsInvalidEvidence(t *testing.T) {
	for _, name := range []string{"missing cursor", "missing deposit", "wrong height", "max height", "missing block time", "invalid hash", "before window", "after window"} {
		t.Run(name, func(t *testing.T) {
			repo, mock := mockRepository(t)
			p, result := discoveryRepositoryFixture()
			switch name {
			case "missing cursor":
				p.DiscoveryNextBlock = nil
			case "missing deposit":
				p.DepositAddress = nil
			case "wrong height":
				result.Height++
			case "max height":
				h := uint64(math.MaxUint64)
				p.DiscoveryNextBlock = &h
				result.Height = h
			case "missing block time":
				result.BlockTime = time.Time{}
			case "invalid hash":
				result.TransactionHash = "bad"
			case "before window":
				result.TransactionHash = "0x" + strings.Repeat("a", 64)
				result.BlockTime = p.CreatedAt.Add(-time.Second)
			case "after window":
				result.TransactionHash = "0x" + strings.Repeat("a", 64)
				result.BlockTime = p.ExpiresAt.Add(time.Second)
			}
			applied, err := repo.ApplyDiscovery(context.Background(), p, result)
			if err == nil || applied {
				t.Fatalf("invalid observation accepted: applied %v error %v", applied, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type discoveryTransitionCase struct {
	name                            string
	matched, expired, stale, frozen bool
}

func TestDiscoveryRepositoryCommitsCursorAndTransitions(t *testing.T) {
	for _, tc := range []discoveryTransitionCase{
		{name: "advance cursor"}, {name: "confirm matching transfer", matched: true}, {name: "expire after finalized coverage", expired: true}, {name: "fence stale payment", stale: true}, {name: "fence frozen checkpoint", frozen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertDiscoveryTransition(t, tc)
		})
	}
}

func assertDiscoveryTransition(t *testing.T, tc discoveryTransitionCase) {
	t.Helper()
	repo, mock := mockRepository(t)
	payment, obs := discoveryRepositoryFixture()
	if tc.matched {
		obs.TransactionHash = "0x" + strings.Repeat("a", 64)
		obs.TransactionNonce = 9
		obs.Transfers = []entity.DiscoveredTransfer{{TransactionHash: obs.TransactionHash, Sender: payment.PayerAddress, AmountWei: payment.AmountWei, Nonce: 9}}
	}
	if tc.expired {
		obs.BlockTime = payment.ExpiresAt.Add(time.Second)
	}
	expectDiscoveryTransition(mock, tc, payment, obs)
	applied, err := repo.ApplyDiscovery(context.Background(), payment, obs)
	if err != nil || applied != (!tc.stale && !tc.frozen) {
		t.Fatalf("applied %v error %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func expectDiscoveryTransition(mock sqlmock.Sqlmock, tc discoveryTransitionCase, payment entity.Payment, obs entity.DiscoveryResult) {
	mock.ExpectBegin()
	if tc.frozen {
		mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WithArgs(testAnchor.ChainID, 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(testAnchor.ChainID, testAnchor.Height, testAnchor.Hash.Hex(), testAnchor.Revision, true, true))
		mock.ExpectCommit()
		return
	}
	expectCheckpointGuard(mock)
	current := payment
	if tc.stale {
		current.ReconciliationVersion++
	}
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(discoveryPaymentRows(current))
	if !tc.stale {
		if tc.matched {
			expectEarlierDeposits(mock, payment.ID, false)
			mock.ExpectExec(`INSERT INTO "payment_deposits"`).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectExec(`DELETE FROM payment_discovery_hints`).WithArgs(payment.ID, obs.TransactionHash).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectExec(`INSERT INTO "payment_transaction_hashes"`).WithArgs(obs.TransactionHash, payment.ID).WillReturnResult(sqlmock.NewResult(0, 1))
		}
		mock.ExpectExec(`UPDATE "payments" SET .*`).WillReturnResult(sqlmock.NewResult(0, 1))
		if tc.matched || tc.expired {
			to, reason := entity.PaymentConfirmed, "deposit_discovered"
			if tc.expired {
				to, reason = entity.PaymentExpired, "deposit_window_expired"
			}
			mock.ExpectQuery(`INSERT INTO "payment_events"`).WithArgs(payment.ID, entity.PaymentPending, to, reason, sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		}
	}
	mock.ExpectCommit()
}

func TestDiscoveryRepositoryRollsBackOnClaimOrEventFailure(t *testing.T) {
	for _, name := range []string{"checkpoint read", "hash claim", "event write"} {
		t.Run(name, func(t *testing.T) {
			assertDiscoveryRollback(t, name)
		})
	}
}

func assertDiscoveryRollback(t *testing.T, name string) {
	t.Helper()
	repo, mock := mockRepository(t)
	payment, obs := discoveryRepositoryFixture()
	obs.TransactionHash = "0x" + strings.Repeat("a", 64)
	obs.Transfers = []entity.DiscoveredTransfer{{TransactionHash: obs.TransactionHash, Sender: payment.PayerAddress, AmountWei: payment.AmountWei}}
	fault := errors.New("database failure")
	mock.ExpectBegin()
	if name == "checkpoint read" {
		mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" .*FOR SHARE`).WillReturnError(fault)
	} else {
		expectCheckpointGuard(mock)
		mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(discoveryPaymentRows(payment))
		expectEarlierDeposits(mock, payment.ID, false)
		mock.ExpectExec(`INSERT INTO "payment_deposits"`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`DELETE FROM payment_discovery_hints`).WithArgs(payment.ID, obs.TransactionHash).WillReturnResult(sqlmock.NewResult(0, 1))
		claim := mock.ExpectExec(`INSERT INTO "payment_transaction_hashes"`).WithArgs(obs.TransactionHash, payment.ID)
		if name == "hash claim" {
			claim.WillReturnError(fault)
		} else {
			claim.WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectExec(`UPDATE "payments" SET .*`).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnError(fault)
		}
	}
	mock.ExpectRollback()
	applied, err := repo.ApplyDiscovery(context.Background(), payment, obs)
	if applied || !errors.Is(err, fault) {
		t.Fatalf("applied %v error %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoveryCreationFencesCheckpoint(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, _ := discoveryRepositoryFixture()
	payment.DiscoveryAnchor = testAnchor
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" .*FOR SHARE`).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(testAnchor.ChainID, testAnchor.Height, testAnchor.Hash.Hex(), testAnchor.Revision, true, true))
	mock.ExpectRollback()
	created, err := repo.Create(repositoryTestContext(), &payment)
	if created || !errors.Is(err, checkpoint.ErrConcurrent) {
		t.Fatalf("created %v error %v", created, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

type discoveryDeferCase struct {
	name          string
	missingCursor bool
	failure       bool
}

func TestDiscoveryDeferPreservesCursorAndVersionFence(t *testing.T) {
	for _, tc := range []discoveryDeferCase{
		{name: "retry rotates payment"},
		{name: "no cursor is a no-op", missingCursor: true},
		{name: "database error propagates", failure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertDiscoveryDefer(t, tc)
		})
	}
}

func assertDiscoveryDefer(t *testing.T, tc discoveryDeferCase) {
	t.Helper()
	repo, mock := mockRepository(t)
	payment, _ := discoveryRepositoryFixture()
	fault := errors.New("database unavailable")
	if tc.missingCursor {
		payment.DiscoveryNextBlock = nil
	} else {
		mock.ExpectBegin()
		update := mock.ExpectExec(`UPDATE "payments" SET .* WHERE id = \$1 AND status = \$2 AND discovery_next_block = \$3 AND reconciliation_version = \$4`).WithArgs(payment.ID, entity.PaymentPending, *payment.DiscoveryNextBlock, payment.ReconciliationVersion)
		if tc.failure {
			update.WillReturnError(fault)
			mock.ExpectRollback()
		} else {
			update.WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()
		}
	}
	err := repo.DeferDiscovery(context.Background(), payment)
	if tc.failure != errors.Is(err, fault) {
		t.Fatalf("defer error = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverySnapshotFencesEveryMatchingField(t *testing.T) {
	expected, _ := discoveryRepositoryFixture()
	for _, tc := range []struct {
		name   string
		change func(*entity.Payment)
	}{
		{"version", func(p *entity.Payment) { p.ReconciliationVersion++ }},
		{"status", func(p *entity.Payment) { p.Status = entity.PaymentExpired }},
		{"missing cursor", func(p *entity.Payment) { p.DiscoveryNextBlock = nil }},
		{"cursor", func(p *entity.Payment) { next := *p.DiscoveryNextBlock + 1; p.DiscoveryNextBlock = &next }},
		{"address", func(p *entity.Payment) { address := "different"; p.DepositAddress = &address }},
		{"payer", func(p *entity.Payment) { p.PayerAddress = "different" }},
		{"amount", func(p *entity.Payment) { p.AmountWei = "101" }},
		{"created time", func(p *entity.Payment) { p.CreatedAt = p.CreatedAt.Add(time.Second) }},
		{"expiry time", func(p *entity.Payment) { p.ExpiresAt = p.ExpiresAt.Add(time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := expected
			tc.change(&current)
			if sameDiscoverySnapshot(current, expected) {
				t.Fatal("changed payment matched stale observation")
			}
		})
	}
	if !sameDiscoverySnapshot(expected, expected) {
		t.Fatal("unchanged payment must match")
	}
}
