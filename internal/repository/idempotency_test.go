package repository

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
)

func TestIdempotencyAcquire(t *testing.T) {
	for _, tc := range []struct {
		name              string
		affected          int64
		storedFingerprint string
		response          *idempotency.Response
		want              idempotency.Outcome
	}{
		{name: "new or taken over", affected: 1, want: idempotency.Claimed},
		{name: "in progress", storedFingerprint: "same", want: idempotency.InUse},
		{name: "different request", storedFingerprint: "different", want: idempotency.DifferentRequest},
		{name: "replay", storedFingerprint: "same", response: &idempotency.Response{Status: 201, Body: json.RawMessage(`{"status":"pending"}`)}, want: idempotency.Replay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, mock := mockRepository(t)
			store := NewIdempotency(payments.db)
			var fingerprint [32]byte
			copy(fingerprint[:], "same")
			mock.ExpectBegin()
			mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec(`INSERT INTO "idempotency_keys" .*ON CONFLICT`).WillReturnResult(sqlmock.NewResult(0, tc.affected))
			if tc.affected == 0 {
				expectIdempotencyRecord(t, mock, tc.storedFingerprint, tc.response)
			}
			mock.ExpectCommit()
			outcome, response, err := store.Acquire(context.Background(), "key", fingerprint, uuid.New())
			if err != nil || outcome != tc.want {
				t.Fatalf("Acquire() = %v, %#v, %v", outcome, response, err)
			}
			checkIdempotencyReplay(t, tc.response, response)
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func checkIdempotencyReplay(t *testing.T, want, got *idempotency.Response) {
	t.Helper()
	if want != nil && (got == nil || got.Status != want.Status || !bytes.Equal(got.Body, want.Body)) {
		t.Fatalf("replay = %#v", got)
	}
}

func expectIdempotencyRecord(t *testing.T, mock sqlmock.Sqlmock, fingerprint string, response *idempotency.Response) {
	t.Helper()
	stored := make([]byte, 32)
	copy(stored, fingerprint)
	var raw any
	if response != nil {
		data, err := json.Marshal(response)
		if err != nil {
			t.Fatal(err)
		}
		raw = data
	}
	mock.ExpectQuery(`SELECT "fingerprint","response" FROM "idempotency_keys" WHERE key = \$1`).WithArgs("key").WillReturnRows(sqlmock.NewRows([]string{"fingerprint", "response"}).AddRow(stored, raw))
}

func TestIdempotencyResponseRoundTripPreservesOriginalBytes(t *testing.T) {
	want := idempotency.Response{Status: 201, Body: []byte("{\"z\": 1, \"a\":2}\n"), Location: "/v1/payments/example", ContentType: "application/json"}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var restored idempotency.Response
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored.Body, want.Body) || restored.Location != want.Location || restored.Status != want.Status {
		t.Fatalf("restored = %#v", restored)
	}
}

func TestIdempotencyClaimUsesBoundedExpiryAndOwnerTakeover(t *testing.T) {
	payments, mock := mockRepository(t)
	store := NewIdempotency(payments.db)
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`(?s)INSERT INTO "idempotency_keys".*ON CONFLICT \("key"\) DO UPDATE SET .*"created_at"=CURRENT_TIMESTAMP.*"response"=\$\d+.*WHERE idempotency_keys.created_at < CURRENT_TIMESTAMP - INTERVAL '24 hours'.*idempotency_keys.response IS NULL.*idempotency_keys.fingerprint = EXCLUDED.fingerprint.*INTERVAL '1 minute'`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if outcome, _, err := store.Acquire(context.Background(), "key", [32]byte{}, uuid.New()); err != nil || outcome != idempotency.Claimed {
		t.Fatalf("Acquire() = %v, %v", outcome, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyLockAndCompleteAreTransactional(t *testing.T) {
	payments, mock := mockRepository(t)
	claim := &idempotency.Claim{Key: "key", Owner: uuid.New(), Render: func(entity.Payment) (idempotency.Response, error) {
		return idempotency.Response{Status: 201, Body: json.RawMessage(`{"status":"pending"}`)}, nil
	}}
	ctx := idempotency.WithClaim(repositoryTestContext(), claim)
	payment := entity.Payment{ID: uuid.New(), IdempotencyKey: claim.Owner.String(), Status: entity.PaymentPending}
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	expectActiveTreasury(mock, "")
	mock.ExpectExec(`INSERT INTO "payments"`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	created, err := payments.Create(ctx, &payment)
	if err != nil || !created || claim.Response == nil || claim.Response.Status != 201 {
		t.Fatalf("Create() = %v, %v, %#v", created, err, claim.Response)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyOwnershipLossRollsBackPayment(t *testing.T) {
	payments, mock := mockRepository(t)
	claim := &idempotency.Claim{Key: "key", Owner: uuid.New()}
	ctx := idempotency.WithClaim(repositoryTestContext(), claim)
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}))
	mock.ExpectRollback()
	created, err := payments.Create(ctx, &entity.Payment{ID: uuid.New()})
	if created || !errors.Is(err, idempotency.ErrOwnershipLost) {
		t.Fatalf("Create() = %v, %v", created, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencySubmissionCommitsResponseWithPayment(t *testing.T) {
	payments, mock := mockRepository(t)
	claim := &idempotency.Claim{Key: "submit-key", Owner: uuid.New(), Render: func(payment entity.Payment) (idempotency.Response, error) {
		if payment.Status != entity.PaymentSubmitted {
			t.Fatalf("rendered status = %s", payment.Status)
		}
		return idempotency.Response{Status: 200, Body: json.RawMessage(`{"status":"submitted"}`)}, nil
	}}
	ctx := idempotency.WithClaim(repositoryTestContext(), claim)
	id := uuid.New()
	hash := "0x" + strings.Repeat("a", 64)
	pending := entity.Payment{ID: id, IdempotencyKey: uuid.NewString(), Status: entity.PaymentPending}
	submitted := pending
	submitted.Status, submitted.TransactionHash = entity.PaymentSubmitted, &hash
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3 ORDER BY "payments"\."id" LIMIT \$4`).WithArgs(repositoryTestAccount, false, id, 1).WillReturnRows(paymentRows(pending))
	mock.ExpectExec(`INSERT INTO "payment_transaction_hashes"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "payments"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectQuery(`SELECT .* FROM "payments" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3 ORDER BY "payments"\."id" LIMIT \$4`).WithArgs(repositoryTestAccount, false, id, 1).WillReturnRows(paymentRows(submitted))
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := payments.AttachTransaction(ctx, id, hash); err != nil || claim.Response == nil || claim.Response.Status != 200 {
		t.Fatalf("AttachTransaction() = %v, response %#v", err, claim.Response)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyResponseFailureRollsBackPayment(t *testing.T) {
	payments, mock := mockRepository(t)
	claim := &idempotency.Claim{Key: "key", Owner: uuid.New(), Render: func(entity.Payment) (idempotency.Response, error) {
		return idempotency.Response{Status: 201, Body: json.RawMessage(`{}`)}, nil
	}}
	ctx := idempotency.WithClaim(repositoryTestContext(), claim)
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	expectActiveTreasury(mock, "")
	mock.ExpectExec(`INSERT INTO "payments"`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WillReturnError(errors.New("response write failed"))
	mock.ExpectRollback()
	created, err := payments.Create(ctx, &entity.Payment{ID: uuid.New(), IdempotencyKey: claim.Owner.String()})
	if created || err == nil || claim.Response != nil {
		t.Fatalf("Create() = %v, %v, response %#v", created, err, claim.Response)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencySaveReleaseAndPrune(t *testing.T) {
	payments, mock := mockRepository(t)
	store := NewIdempotency(payments.db)
	claim := &idempotency.Claim{Key: "key", Owner: uuid.New()}
	response := idempotency.Response{Status: 500, Body: json.RawMessage(`{"error":"internal"}`)}
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if saved, err := store.Save(context.Background(), claim, response); err != nil || !saved {
		t.Fatalf("Save() = %v, %v", saved, err)
	}
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM "idempotency_keys" WHERE key = \$1 AND owner = \$2 AND response IS NULL`).WithArgs(claim.Key, claim.Owner).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := store.Release(context.Background(), claim); err != nil {
		t.Fatal(err)
	}
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM "idempotency_keys" WHERE key IN \(SELECT "key" FROM "idempotency_keys".*FOR UPDATE SKIP LOCKED`).WillReturnResult(sqlmock.NewResult(0, 2))
	mock.ExpectCommit()
	if err := store.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Save(context.Background(), claim, idempotency.Response{Body: json.RawMessage(`{`)}); err == nil {
		t.Fatal("saved invalid JSON")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencySaveRejectsOldOwnerAndPrunesInBatches(t *testing.T) {
	payments, mock := mockRepository(t)
	store := NewIdempotency(payments.db)
	claim := &idempotency.Claim{Key: "key", Owner: uuid.New()}
	mock.ExpectBegin()
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectCommit()
	saved, err := store.Save(context.Background(), claim, idempotency.Response{Status: 500, Body: []byte(`{}`)})
	if err != nil || saved {
		t.Fatalf("stale Save() = %v, %v", saved, err)
	}
	for _, count := range []int64{1000, 2} {
		mock.ExpectBegin()
		mock.ExpectExec(`DELETE FROM "idempotency_keys" WHERE key IN \(SELECT "key" FROM "idempotency_keys".*FOR UPDATE SKIP LOCKED`).WillReturnResult(sqlmock.NewResult(0, count))
		mock.ExpectCommit()
	}
	if err := store.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyClearsUncommittedResponseWhenCommitFails(t *testing.T) {
	payments, mock := mockRepository(t)
	claim := &idempotency.Claim{Key: "key", Owner: uuid.New(), Render: func(entity.Payment) (idempotency.Response, error) {
		return idempotency.Response{Status: 201, Body: []byte(`{}`)}, nil
	}}
	ctx := idempotency.WithClaim(repositoryTestContext(), claim)
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	expectActiveTreasury(mock, "")
	mock.ExpectExec(`INSERT INTO "payments"`).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectQuery(`INSERT INTO "payment_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit().WillReturnError(errors.New("commit result unknown"))
	created, err := payments.Create(ctx, &entity.Payment{ID: uuid.New(), IdempotencyKey: claim.Owner.String()})
	if err == nil || created || claim.Response != nil {
		t.Fatalf("Create() = %v, %v, %#v", created, err, claim.Response)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestIdempotencyAcquireErrors(t *testing.T) {
	for _, stage := range []string{"lock", "insert", "select", "decode"} {
		t.Run(stage, func(t *testing.T) {
			payments, mock := mockRepository(t)
			store := NewIdempotency(payments.db)
			mock.ExpectBegin()
			expectIdempotencyAcquireFailure(mock, stage)
			mock.ExpectRollback()
			_, _, err := store.Acquire(context.Background(), "key", [32]byte{}, uuid.New())
			if err == nil {
				t.Fatalf("%s failure was not returned", stage)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestIdempotencyCompletionRejectsUnserializableResults(t *testing.T) {
	for _, tc := range []struct {
		name   string
		render func(entity.Payment) (idempotency.Response, error)
	}{
		{"renderer error", func(entity.Payment) (idempotency.Response, error) {
			return idempotency.Response{}, errors.New("render failure")
		}},
		{"invalid JSON", func(entity.Payment) (idempotency.Response, error) {
			return idempotency.Response{Body: []byte("{")}, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, _ := mockRepository(t)
			claim := &idempotency.Claim{Key: "key", Owner: uuid.New(), Render: tc.render}
			ctx := idempotency.WithClaim(repositoryTestContext(), claim)
			if err := completeIdempotency(ctx, payments.db, entity.Payment{}); err == nil || claim.Response != nil {
				t.Fatalf("complete = %v, response %#v", err, claim.Response)
			}
		})
	}
}

func TestIdempotencyLockPropagatesDatabaseErrors(t *testing.T) {
	payments, mock := mockRepository(t)
	claim := &idempotency.Claim{Key: "key", Owner: uuid.New()}
	ctx := idempotency.WithClaim(repositoryTestContext(), claim)
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnError(errors.New("connection failure"))
	if err := lockIdempotency(ctx, payments.db); err == nil {
		t.Fatal("lock failure ignored")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	payments, mock = mockRepository(t)
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnError(testDatabaseState("55P03"))
	if err := lockIdempotency(ctx, payments.db); !errors.Is(err, idempotency.ErrOwnershipLost) {
		t.Fatalf("lock timeout = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

type testDatabaseState string

func (s testDatabaseState) Error() string    { return "database error" }
func (s testDatabaseState) SQLState() string { return string(s) }

func TestIdempotencyPrunePropagatesFailure(t *testing.T) {
	payments, mock := mockRepository(t)
	store := NewIdempotency(payments.db)
	mock.ExpectBegin()
	mock.ExpectExec(`DELETE FROM "idempotency_keys"`).WillReturnError(errors.New("database unavailable"))
	mock.ExpectRollback()
	if err := store.Prune(context.Background()); err == nil {
		t.Fatal("prune failure ignored")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func expectIdempotencyAcquireFailure(mock sqlmock.Sqlmock, stage string) {
	lock := mock.ExpectExec(`SET LOCAL lock_timeout`)
	if stage == "lock" {
		lock.WillReturnError(errors.New("lock error"))
		return
	}
	lock.WillReturnResult(sqlmock.NewResult(0, 0))
	insert := mock.ExpectExec(`INSERT INTO "idempotency_keys" .*ON CONFLICT`)
	if stage == "insert" {
		insert.WillReturnError(errors.New("insert error"))
		return
	}
	insert.WillReturnResult(sqlmock.NewResult(0, 0))
	query := mock.ExpectQuery(`SELECT "fingerprint","response" FROM "idempotency_keys" WHERE key = \$1`).WithArgs("key")
	if stage == "select" {
		query.WillReturnError(errors.New("select error"))
		return
	}
	query.WillReturnRows(sqlmock.NewRows([]string{"fingerprint", "response"}).AddRow(make([]byte, 32), []byte("{")))
}
