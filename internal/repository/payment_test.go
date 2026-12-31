package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var testAnchor = &checkpoint.State{ChainID: 0, Height: 12, Hash: common.HexToHash("0x123"), Revision: 1, Initialized: true}

func expectCheckpointGuard(mock sqlmock.Sqlmock) {
	mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 ORDER BY "chain_checkpoints"\."chain_id" LIMIT \$2.*FOR SHARE`).WithArgs(testAnchor.ChainID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(testAnchor.ChainID, testAnchor.Height, testAnchor.Hash.Hex(), testAnchor.Revision, true, false))
}

var paymentColumns = []string{
	"id", "idempotency_key", "chain_id", "payer_address", "recipient_address", "amount_wei",
	"status", "transaction_hash", "receipt_block_hash", "finality_verified", "reconciliation_version", "created_at", "updated_at",
}

func mockRepository(t *testing.T) (*Payments, sqlmock.Sqlmock) {
	t.Helper()
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	return NewPayments(db), mock
}

func paymentRows(payment entity.Payment) *sqlmock.Rows {
	return sqlmock.NewRows(paymentColumns).AddRow(payment.ID, payment.IdempotencyKey, payment.ChainID,
		payment.PayerAddress, payment.RecipientAddress, payment.AmountWei, payment.Status,
		payment.TransactionHash, payment.ReceiptBlockHash, payment.FinalityVerified, payment.ReconciliationVersion, payment.CreatedAt, payment.UpdatedAt)
}

func TestRepositoryReadsAndReconciliationBatch(t *testing.T) {
	repository, mock := mockRepository(t)
	id := uuid.New()
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	payment := entity.Payment{ID: id, IdempotencyKey: "repository-key", ChainID: 31337, PayerAddress: "payer", RecipientAddress: "recipient", AmountWei: "10", Status: entity.PaymentSubmitted, CreatedAt: created, UpdatedAt: created}

	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).
		WithArgs(id, 1).WillReturnRows(paymentRows(payment))
	if got, err := repository.Get(context.Background(), id); err != nil || got.ID != id {
		t.Fatalf("Get() = %#v, %v", got, err)
	}

	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE idempotency_key = \$1 ORDER BY "payments"\."id" LIMIT \$2`).
		WithArgs(payment.IdempotencyKey, 1).WillReturnRows(paymentRows(payment))
	if got, err := repository.ByIdempotencyKey(context.Background(), payment.IdempotencyKey); err != nil || got.ID != id {
		t.Fatalf("ByIdempotencyKey() = %#v, %v", got, err)
	}

	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE status IN \(\$1,\$2,\$3,\$4\) ORDER BY updated_at ASC LIMIT \$5`).
		WithArgs(entity.PaymentSubmitted, entity.PaymentConfirmed, entity.PaymentFailed, entity.PaymentReorged, 50).
		WillReturnRows(paymentRows(payment))
	if got, err := repository.ReconciliationBatch(context.Background(), 50); err != nil || len(got) != 1 || got[0].ID != id {
		t.Fatalf("ReconciliationBatch() = %#v, %v", got, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryCreateCommitsPaymentAndInitialEvent(t *testing.T) {
	repository, mock := mockRepository(t)
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	payment := entity.Payment{ID: uuid.New(), IdempotencyKey: "create-payment-key", ChainID: 31337, PayerAddress: "payer", RecipientAddress: "recipient", AmountWei: "10", Status: entity.PaymentPending, CreatedAt: created, UpdatedAt: created}
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "payments".*ON CONFLICT \("idempotency_key"\) DO NOTHING`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectCommit()
	if created, err := repository.Create(context.Background(), &payment); err != nil || !created {
		t.Fatalf("Create() = %v, %v", created, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryCreateReusesCommittedPayment(t *testing.T) {
	repository, mock := mockRepository(t)
	existing := entity.Payment{ID: uuid.New(), IdempotencyKey: "same-key", ChainID: 31337, PayerAddress: "payer", RecipientAddress: "recipient", AmountWei: "10", Status: entity.PaymentConfirmed}
	payment := entity.Payment{ID: uuid.New(), IdempotencyKey: existing.IdempotencyKey, Status: entity.PaymentPending}
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "payments".*ON CONFLICT \("idempotency_key"\) DO NOTHING`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE idempotency_key = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(existing.IdempotencyKey, 1).WillReturnRows(paymentRows(existing))
	mock.ExpectCommit()
	created, err := repository.Create(context.Background(), &payment)
	if err != nil || created || payment.ID != existing.ID || payment.Status != existing.Status {
		t.Fatalf("Create() = %v, %v, payment = %#v", created, err, payment)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryCreateRollsBackWhenConflictLookupFails(t *testing.T) {
	repository, mock := mockRepository(t)
	payment := entity.Payment{ID: uuid.New(), IdempotencyKey: "same-key", Status: entity.PaymentPending}
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "payments".*ON CONFLICT \("idempotency_key"\) DO NOTHING`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE idempotency_key = \$1`).WithArgs(payment.IdempotencyKey, 1).WillReturnError(errors.New("lookup failed"))
	mock.ExpectRollback()
	created, err := repository.Create(context.Background(), &payment)
	if err == nil || created {
		t.Fatalf("Create() = %v, %v", created, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryCreateDoesNotReportSuccessOnCommitFailure(t *testing.T) {
	repository, mock := mockRepository(t)
	payment := entity.Payment{ID: uuid.New(), IdempotencyKey: "commit-key", Status: entity.PaymentPending}
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "payments".*ON CONFLICT \("idempotency_key"\) DO NOTHING`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectCommit().WillReturnError(errors.New("commit failed"))
	created, err := repository.Create(context.Background(), &payment)
	if err == nil || created {
		t.Fatalf("Create() = %v, %v", created, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryAttachTransactionIsIdempotentAndRejectsOtherStates(t *testing.T) {
	repository, mock := mockRepository(t)
	id := uuid.New()
	txHash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	submitted := entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &txHash}
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).WillReturnRows(paymentRows(submitted))
	mock.ExpectCommit()
	if err := repository.AttachTransaction(context.Background(), id, txHash); err != nil {
		t.Fatalf("idempotent attach: %v", err)
	}

	confirmed := entity.Payment{ID: id, Status: entity.PaymentConfirmed}
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).WillReturnRows(paymentRows(confirmed))
	mock.ExpectRollback()
	if err := repository.AttachTransaction(context.Background(), id, txHash); err == nil {
		t.Fatal("attach to confirmed payment succeeded")
	}

	pending := entity.Payment{ID: id, Status: entity.PaymentPending}
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).WillReturnRows(paymentRows(pending))
	mock.ExpectExec(`UPDATE "payments"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectCommit()
	if err := repository.AttachTransaction(context.Background(), id, txHash); err != nil {
		t.Fatalf("attach to pending payment: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositorySetChainStateTouchesUnchangedAndAppendsTransition(t *testing.T) {
	repository, mock := mockRepository(t)
	id := uuid.New()
	blockHash := "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	confirmed := entity.Payment{ID: id, Status: entity.PaymentConfirmed, ReceiptBlockHash: &blockHash}
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).WillReturnRows(paymentRows(confirmed))
	mock.ExpectExec(`UPDATE "payments" SET "finality_verified"=\$1,"reconciliation_version"=reconciliation_version \+ 1,"updated_at"=CURRENT_TIMESTAMP WHERE "id" = \$2`).WithArgs(true, id).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if applied, err := repository.SetChainState(context.Background(), confirmed, entity.PaymentConfirmed, blockHash, "same_state", true, testAnchor); err != nil || !applied {
		t.Fatalf("unchanged chain state: %v", err)
	}

	pending := entity.Payment{ID: id, Status: entity.PaymentPending}
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).WillReturnRows(paymentRows(pending))
	mock.ExpectExec(`UPDATE "payments".*"reconciliation_version"=reconciliation_version \+ 1`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectCommit()
	if applied, err := repository.SetChainState(context.Background(), pending, entity.PaymentConfirmed, blockHash, "confirmation_policy_met", true, testAnchor); err != nil || !applied {
		t.Fatalf("chain state transition: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositorySetChainStateRejectsStaleSnapshots(t *testing.T) {
	id := uuid.New()
	txHash, blockHash := "transaction", "block"
	expected := entity.Payment{ID: id, Status: entity.PaymentConfirmed, TransactionHash: &txHash, ReceiptBlockHash: &blockHash, ReconciliationVersion: 7}
	for _, tc := range []struct {
		name   string
		change func(*entity.Payment)
	}{
		{"version including ABA", func(p *entity.Payment) { p.ReconciliationVersion++ }},
		{"finality", func(p *entity.Payment) { p.FinalityVerified = true }},
		{"status", func(p *entity.Payment) { p.Status = entity.PaymentReorged }},
		{"receipt", func(p *entity.Payment) { p.ReceiptBlockHash = nil }},
		{"transaction", func(p *entity.Payment) { p.TransactionHash = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repository, mock := mockRepository(t)
			current := expected
			tc.change(&current)
			mock.ExpectBegin()
			mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2.*FOR UPDATE`).WithArgs(id, 1).WillReturnRows(paymentRows(current))
			mock.ExpectCommit()
			applied, err := repository.SetChainState(context.Background(), expected, entity.PaymentReorged, "", "stale", false, nil)
			if err != nil || applied {
				t.Fatalf("stale state applied = %v, error = %v", applied, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRepositoryRejectsChangedOrFrozenCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*checkpoint.State)
	}{
		{"frozen after RPC", func(s *checkpoint.State) { s.Frozen = true }},
		{"advanced revision", func(s *checkpoint.State) { s.Revision++ }},
		{"changed hash", func(s *checkpoint.State) { s.Hash = common.HexToHash("0x999") }},
		{"changed height", func(s *checkpoint.State) { s.Height++ }},
		{"uninitialized", func(s *checkpoint.State) { s.Initialized = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repository, mock := mockRepository(t)
			current := *testAnchor
			tc.change(&current)
			mock.ExpectBegin()
			mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 ORDER BY "chain_checkpoints"\."chain_id" LIMIT \$2.*FOR SHARE`).WithArgs(testAnchor.ChainID, 1).WillReturnRows(checkpointRows(current))
			mock.ExpectCommit()
			applied, err := repository.SetChainState(context.Background(), entity.Payment{ID: uuid.New(), ChainID: testAnchor.ChainID, Status: entity.PaymentSubmitted}, entity.PaymentConfirmed, "block", "confirmed", true, testAnchor)
			if err != nil || applied {
				t.Fatalf("state update = %v, %v", applied, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRepositoryRejectsFinalityWithoutCheckpoint(t *testing.T) {
	repository, mock := mockRepository(t)
	mock.ExpectBegin()
	mock.ExpectRollback()
	_, err := repository.SetChainState(context.Background(), entity.Payment{ID: uuid.New(), Status: entity.PaymentSubmitted}, entity.PaymentConfirmed, "block", "confirmed", true, nil)
	if !errors.Is(err, checkpoint.ErrConcurrent) {
		t.Fatalf("missing checkpoint = %v", err)
	}
}

func TestRepositoryHelpersAndCreateRollback(t *testing.T) {
	if !IsNotFound(gorm.ErrRecordNotFound) || IsNotFound(nil) || !IsConflict(gorm.ErrDuplicatedKey) || IsConflict(nil) {
		t.Fatal("database error classification returned an unexpected result")
	}
	if nullable("") != nil || nullable("hash") != "hash" || value(nil) != "" {
		t.Fatal("nullable or value helper returned an unexpected result")
	}
	hash := "hash"
	if value(&hash) != hash {
		t.Fatal("value did not unwrap string pointer")
	}

	repository, mock := mockRepository(t)
	payment := entity.Payment{ID: uuid.New(), IdempotencyKey: "rollback-key", Status: entity.PaymentPending}
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "payments"`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnError(errors.New("event insert failed"))
	mock.ExpectRollback()
	if _, err := repository.Create(context.Background(), &payment); err == nil {
		t.Fatal("Create() succeeded after event insert failure")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	repository, mock = mockRepository(t)
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "payments"`).WillReturnError(errors.New("payment insert failed"))
	mock.ExpectRollback()
	if _, err := repository.Create(context.Background(), &payment); err == nil {
		t.Fatal("Create() succeeded after payment insert failure")
	}

	repository, mock = mockRepository(t)
	mock.ExpectBegin()
	expectCheckpointGuard(mock)
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(payment.ID, 1).WillReturnError(sql.ErrNoRows)
	mock.ExpectRollback()
	if _, err := repository.SetChainState(context.Background(), payment, entity.PaymentFailed, "", "failed", true, testAnchor); err == nil {
		t.Fatal("SetChainState() succeeded for a missing payment")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRepositoryTransactionMethodsRollBackOnWriteFailures(t *testing.T) {
	id := uuid.New()
	transactionHash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, tc := range []struct {
		name  string
		setup func(sqlmock.Sqlmock)
		call  func(*Payments) error
	}{
		{
			name: "attach update failure",
			setup: func(mock sqlmock.Sqlmock) {
				mock.ExpectBegin()
				mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).
					WillReturnRows(paymentRows(entity.Payment{ID: id, Status: entity.PaymentPending}))
				mock.ExpectExec(`UPDATE "payments"`).WillReturnError(errors.New("write failed"))
				mock.ExpectRollback()
			},
			call: func(repository *Payments) error {
				return repository.AttachTransaction(context.Background(), id, transactionHash)
			},
		},
		{
			name: "attach event failure",
			setup: func(mock sqlmock.Sqlmock) {
				mock.ExpectBegin()
				mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).
					WillReturnRows(paymentRows(entity.Payment{ID: id, Status: entity.PaymentPending}))
				mock.ExpectExec(`UPDATE "payments"`).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnError(errors.New("event write failed"))
				mock.ExpectRollback()
			},
			call: func(repository *Payments) error {
				return repository.AttachTransaction(context.Background(), id, transactionHash)
			},
		},
		{
			name: "chain state update failure",
			setup: func(mock sqlmock.Sqlmock) {
				mock.ExpectBegin()
				expectCheckpointGuard(mock)
				mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).
					WillReturnRows(paymentRows(entity.Payment{ID: id, Status: entity.PaymentSubmitted}))
				mock.ExpectExec(`UPDATE "payments"`).WillReturnError(errors.New("write failed"))
				mock.ExpectRollback()
			},
			call: func(repository *Payments) error {
				_, err := repository.SetChainState(context.Background(), entity.Payment{ID: id, Status: entity.PaymentSubmitted}, entity.PaymentConfirmed, "block", "confirmed", true, testAnchor)
				return err
			},
		},
		{
			name: "chain event failure",
			setup: func(mock sqlmock.Sqlmock) {
				mock.ExpectBegin()
				expectCheckpointGuard(mock)
				mock.ExpectQuery(`SELECT .* FROM "payments" WHERE id = \$1 ORDER BY "payments"\."id" LIMIT \$2`).WithArgs(id, 1).
					WillReturnRows(paymentRows(entity.Payment{ID: id, Status: entity.PaymentSubmitted}))
				mock.ExpectExec(`UPDATE "payments"`).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnError(errors.New("event write failed"))
				mock.ExpectRollback()
			},
			call: func(repository *Payments) error {
				_, err := repository.SetChainState(context.Background(), entity.Payment{ID: id, Status: entity.PaymentSubmitted}, entity.PaymentConfirmed, "block", "confirmed", true, testAnchor)
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repository, mock := mockRepository(t)
			tc.setup(mock)
			if err := tc.call(repository); err == nil {
				t.Fatal("transaction succeeded after a database write failure")
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
