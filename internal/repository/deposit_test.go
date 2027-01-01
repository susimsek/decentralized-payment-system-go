package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

func expectEarlierDeposits(mock sqlmock.Sqlmock, id uuid.UUID, exists bool) {
	mock.ExpectQuery(`SELECT EXISTS \(SELECT 1 FROM payment_deposits WHERE payment_id = \$1\)`).WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(exists))
}

func TestDepositClassification(t *testing.T) {
	payment, obs := discoveryRepositoryFixture()
	payment.PayerAddress = "0x1111111111111111111111111111111111111111"
	base := entity.DiscoveredTransfer{TransactionHash: "0x" + strings.Repeat("a", 64), Sender: payment.PayerAddress, AmountWei: "100"}
	for _, tc := range []struct {
		name   string
		change func(*entity.Payment, *entity.DiscoveryResult, *entity.DiscoveredTransfer)
		want   string
	}{
		{"matched", func(_ *entity.Payment, o *entity.DiscoveryResult, d *entity.DiscoveredTransfer) {
			o.TransactionHash = d.TransactionHash
		}, "matched"},
		{"underpaid", func(_ *entity.Payment, _ *entity.DiscoveryResult, d *entity.DiscoveredTransfer) { d.AmountWei = "99" }, "underpaid"},
		{"overpaid", func(_ *entity.Payment, _ *entity.DiscoveryResult, d *entity.DiscoveredTransfer) { d.AmountWei = "101" }, "overpaid"},
		{"late", func(_ *entity.Payment, o *entity.DiscoveryResult, _ *entity.DiscoveredTransfer) {
			o.BlockTime = payment.ExpiresAt.Add(time.Second)
		}, "late"},
		{"early", func(_ *entity.Payment, o *entity.DiscoveryResult, _ *entity.DiscoveredTransfer) {
			o.BlockTime = payment.CreatedAt.Add(-time.Second)
		}, "early"},
		{"duplicate", func(p *entity.Payment, _ *entity.DiscoveryResult, _ *entity.DiscoveredTransfer) {
			p.Status = entity.PaymentConfirmed
		}, "duplicate"},
		{"other sender", func(_ *entity.Payment, _ *entity.DiscoveryResult, d *entity.DiscoveredTransfer) {
			d.Sender = "0x2222222222222222222222222222222222222222"
		}, "unexpected_sender"},
		{"invalid amount", func(_ *entity.Payment, _ *entity.DiscoveryResult, d *entity.DiscoveredTransfer) { d.AmountWei = "-1" }, ""},
		{"invalid hash", func(_ *entity.Payment, _ *entity.DiscoveryResult, d *entity.DiscoveredTransfer) {
			d.TransactionHash = "bad"
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, o, d := payment, obs, base
			tc.change(&p, &o, &d)
			got, err := classifyDeposit(p, o, d)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatalf("classify = %q, %v", got, err)
			}
		})
	}
}

func TestDepositListScopesAccountAndMode(t *testing.T) {
	repo, mock := mockRepository(t)
	id := uuid.New()
	mock.ExpectQuery(`SELECT .* FROM "payment_deposits" JOIN payments ON payments.id = payment_deposits.payment_id WHERE payments.id = \$1 AND payments.account_id = \$2 AND payments.livemode = \$3 ORDER BY payment_deposits.block_number ASC, payment_deposits.transaction_index ASC, payment_deposits.id ASC LIMIT \$4`).
		WithArgs(id, repositoryTestAccount, false, 21).WillReturnRows(sqlmock.NewRows([]string{"id", "payment_id", "classification"}).AddRow(uuid.New(), id, "late"))
	deposits, err := repo.ListDeposits(repositoryTestContext(), id, 21, 0)
	if err != nil || len(deposits) != 1 || deposits[0].Classification != "late" {
		t.Fatalf("deposits = %#v, %v", deposits, err)
	}
	if _, err := repo.ListDeposits(context.Background(), id, 1, 0); err == nil {
		t.Fatal("missing principal accepted")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDepositInsertFailureRollsBackCursor(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, obs := discoveryRepositoryFixture()
	obs.Transfers = []entity.DiscoveredTransfer{{TransactionHash: "0x" + strings.Repeat("a", 64), Sender: "0x1111111111111111111111111111111111111111", AmountWei: "20"}}
	failure := errors.New("cannot persist deposit")
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(discoveryPaymentRows(payment))
	expectEarlierDeposits(mock, payment.ID, false)
	mock.ExpectExec(`INSERT INTO "payment_deposits"`).WillReturnError(failure)
	mock.ExpectRollback()
	if applied, err := repo.ApplyDiscovery(context.Background(), payment, obs); applied || !errors.Is(err, failure) {
		t.Fatalf("applied %v error %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDepositsAndCursorCommitTogether(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, obs := discoveryRepositoryFixture()
	obs.Transfers = []entity.DiscoveredTransfer{
		{TransactionIndex: 0, TransactionHash: "0x" + strings.Repeat("a", 64), Sender: payment.PayerAddress, AmountWei: "90", Nonce: 1},
		{TransactionIndex: 1, TransactionHash: "0x" + strings.Repeat("b", 64), Sender: payment.PayerAddress, AmountWei: "100", Nonce: 2},
		{TransactionIndex: 2, TransactionHash: "0x" + strings.Repeat("c", 64), Sender: payment.PayerAddress, AmountWei: "100", Nonce: 3},
	}
	obs.TransactionHash, obs.TransactionNonce = obs.Transfers[1].TransactionHash, 2
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(discoveryPaymentRows(payment))
	expectEarlierDeposits(mock, payment.ID, false)
	for index, tc := range []struct{ tx, nonce, amount, category string }{
		{obs.Transfers[0].TransactionHash, "1", "90", "underpaid"},
		{obs.Transfers[1].TransactionHash, "2", "100", "matched"},
		{obs.Transfers[2].TransactionHash, "3", "100", "duplicate"},
	} {
		mock.ExpectExec(`INSERT INTO "payment_deposits"`).WithArgs(sqlmock.AnyArg(), payment.ID, tc.tx, tc.nonce, payment.PayerAddress, tc.amount, tc.category, "on_time", map[bool]string{true: "underpaid", false: "exact"}[index == 0], true, index > 0, obs.Height, uint64(index), obs.BlockHash, obs.BlockTime, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	for _, transfer := range obs.Transfers {
		mock.ExpectExec(`DELETE FROM payment_discovery_hints`).WithArgs(payment.ID, transfer.TransactionHash).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	mock.ExpectExec(`INSERT INTO "payment_transaction_hashes"`).WithArgs(obs.TransactionHash, payment.ID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "payments"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WithArgs(payment.ID, entity.PaymentPending, entity.PaymentConfirmed, "deposit_discovered", sqlmock.AnyArg()).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectCommit()
	applied, err := repo.ApplyDiscovery(context.Background(), payment, obs)
	if err != nil || !applied {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDepositConflictDoesNotAdvanceCursor(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, obs := discoveryRepositoryFixture()
	transfer := entity.DiscoveredTransfer{TransactionHash: "0x" + strings.Repeat("d", 64), Sender: payment.PayerAddress, AmountWei: "90"}
	obs.Transfers = []entity.DiscoveredTransfer{transfer}
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(discoveryPaymentRows(payment))
	expectEarlierDeposits(mock, payment.ID, false)
	mock.ExpectExec(`INSERT INTO "payment_deposits"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT .* FROM "payment_deposits" WHERE transaction_hash = \$1 .*`).WithArgs(transfer.TransactionHash, 1).
		WillReturnRows(sqlmock.NewRows([]string{"payment_id", "block_number", "block_hash", "sender_address", "amount_wei"}).AddRow(uuid.New(), obs.Height, obs.BlockHash, transfer.Sender, transfer.AmountWei))
	mock.ExpectRollback()
	applied, err := repo.ApplyDiscovery(context.Background(), payment, obs)
	if err == nil || applied {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoveryBatchKeepsConfirmedAndExpiredPayments(t *testing.T) {
	repo, mock := mockRepository(t)
	mock.ExpectQuery(`SELECT payments\.\* FROM "payments" JOIN payment_discovery_hints AS h .*`).
		WithArgs(false, uint64(31337), entity.PaymentPending, entity.PaymentConfirmed, entity.PaymentExpired, 10).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status"}))
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE livemode = \$1 AND chain_id = \$2 AND status IN \(\$3,\$4,\$5\).*`).
		WithArgs(false, uint64(31337), entity.PaymentPending, entity.PaymentConfirmed, entity.PaymentExpired, 100).
		WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(uuid.New(), entity.PaymentExpired).AddRow(uuid.New(), entity.PaymentConfirmed))
	payments, err := repo.DiscoveryBatch(context.Background(), 100)
	if err != nil || len(payments) != 2 {
		t.Fatalf("payments = %#v, %v", payments, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDepositRescanWithIdenticalEvidenceIsIdempotent(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, obs := discoveryRepositoryFixture()
	transfer := entity.DiscoveredTransfer{TransactionHash: "0x" + strings.Repeat("e", 64), Sender: payment.PayerAddress, AmountWei: "90", Nonce: 12}
	obs.Transfers = []entity.DiscoveredTransfer{transfer}
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(discoveryPaymentRows(payment))
	expectEarlierDeposits(mock, payment.ID, false)
	mock.ExpectExec(`INSERT INTO "payment_deposits"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT .* FROM "payment_deposits" WHERE transaction_hash = \$1 .*`).WithArgs(transfer.TransactionHash, 1).
		WillReturnRows(sqlmock.NewRows([]string{"payment_id", "block_number", "block_hash", "sender_address", "amount_wei", "transaction_nonce", "block_time"}).AddRow(payment.ID, obs.Height, obs.BlockHash, transfer.Sender, transfer.AmountWei, "12", obs.BlockTime))
	mock.ExpectExec(`DELETE FROM payment_discovery_hints`).WithArgs(payment.ID, transfer.TransactionHash).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "payments"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	applied, err := repo.ApplyDiscovery(context.Background(), payment, obs)
	if err != nil || !applied {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDepositDimensionsCanOverlap(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, obs := discoveryRepositoryFixture()
	payment.Status = entity.PaymentConfirmed
	obs.BlockTime = payment.ExpiresAt.Add(time.Second)
	transfer := entity.DiscoveredTransfer{TransactionHash: "0x" + strings.Repeat("f", 64), Sender: "0x2222222222222222222222222222222222222222", AmountWei: "150", Nonce: 9, TransactionIndex: 7}
	obs.Transfers = []entity.DiscoveredTransfer{transfer}
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 .*FOR UPDATE`).WithArgs(payment.ID, 1).WillReturnRows(discoveryPaymentRows(payment))
	expectEarlierDeposits(mock, payment.ID, true)
	mock.ExpectExec(`INSERT INTO "payment_deposits"`).WithArgs(sqlmock.AnyArg(), payment.ID, transfer.TransactionHash, "9", transfer.Sender, "150", "late", "late", "overpaid", false, true, obs.Height, uint64(7), obs.BlockHash, obs.BlockTime, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM payment_discovery_hints`).WithArgs(payment.ID, transfer.TransactionHash).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "payments"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	applied, err := repo.ApplyDiscovery(context.Background(), payment, obs)
	if err != nil || !applied {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoveryRejectsUnorderedTransactionIndices(t *testing.T) {
	repo, mock := mockRepository(t)
	payment, obs := discoveryRepositoryFixture()
	obs.Transfers = []entity.DiscoveredTransfer{{TransactionIndex: 4}, {TransactionIndex: 4}}
	applied, err := repo.ApplyDiscovery(context.Background(), payment, obs)
	if err == nil || applied {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDepositDimensionsAtWindowAndAmountBoundaries(t *testing.T) {
	payment, obs := discoveryRepositoryFixture()
	base := entity.DiscoveredTransfer{AmountWei: payment.AmountWei}
	for _, tc := range []struct {
		name                     string
		at                       time.Time
		amount, timing, relation string
	}{
		{"creation second", payment.CreatedAt.Truncate(time.Second), "100", "on_time", "exact"},
		{"before creation", payment.CreatedAt.Add(-time.Second), "99", "early", "underpaid"},
		{"expiry boundary", payment.ExpiresAt, "101", "on_time", "overpaid"},
		{"after expiry", payment.ExpiresAt.Add(time.Second), "99", "late", "underpaid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, transfer := obs, base
			o.BlockTime, transfer.AmountWei = tc.at, tc.amount
			timing, relation := depositDimensions(payment, o, transfer)
			if timing != tc.timing || relation != tc.relation {
				t.Fatalf("dimensions = %s %s", timing, relation)
			}
		})
	}
}
