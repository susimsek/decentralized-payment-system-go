package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"github.com/susimsek/decentralized-payment-system-go/internal/treasury"
)

func treasuryTestPrincipal(live bool) tenancy.Principal {
	return tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.MustParse("faee57c2-3f36-423d-ab0a-0e078e11c579"), LiveMode: live}, KeyID: uuid.MustParse("b7432060-9c61-4f43-962b-bc3b18b0a7d2"), Secret: true}
}
func expectTreasuryChallengeLock(mock sqlmock.Sqlmock, c entity.TreasuryChallenge) {
	mock.ExpectQuery(`SELECT .* FROM "treasury_challenges" WHERE .*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "chain_id", "address", "message", "expires_at"}).AddRow(c.ID, c.AccountID, c.Livemode, c.ChainID, c.Address, c.Message, c.ExpiresAt))
	mock.ExpectQuery(`SELECT clock_timestamp\(\)`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(c.ExpiresAt.Add(-time.Minute)))
}

func TestLiveTreasuryChangeWaits48HoursAndConsumesProof(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(true)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, Livemode: true, ChainID: 31337, Address: "0x1111111111111111111111111111111111111111", Message: "signed message", ExpiresAt: now.Add(time.Hour)}
	anchor := checkpoint.State{ChainID: 31337, Height: 12, Revision: 2, Initialized: true, Hash: common.HexToHash("0x123")}
	mock.ExpectBegin()
	expectKeyAdminLock(mock, p.Scope.AccountID)
	expectTreasuryChallengeLock(mock, c)
	mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WithArgs(uint64(31337), 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(anchor.ChainID, anchor.Height, anchor.Hash.Hex(), anchor.Revision, true, false))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT CURRENT_TIMESTAMP`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(now))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4 LIMIT`).WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(uuid.New(), "active"))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectExec(`INSERT INTO "treasuries"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`UPDATE "treasury_challenges" SET "consumed_at"=CURRENT_TIMESTAMP`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	view, err := NewTreasuries(payments.db).AcceptTreasury(ctx, c, anchor)
	if err != nil || view.Status != "pending" || !view.EffectiveAt.Equal(now.Add(48*time.Hour)) {
		t.Fatalf("treasury = %#v, %v", view, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTreasuryProofRejectsChangedCheckpoint(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Address: "0x1111111111111111111111111111111111111111", Message: "message", ExpiresAt: time.Now().Add(time.Hour)}
	anchor := checkpoint.State{ChainID: 31337, Height: 12, Revision: 2, Initialized: true, Hash: common.HexToHash("0x123")}
	mock.ExpectBegin()
	expectKeyAdminLock(mock, p.Scope.AccountID)
	expectTreasuryChallengeLock(mock, c)
	mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WithArgs(uint64(31337), 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(anchor.ChainID, anchor.Height, anchor.Hash.Hex(), anchor.Revision+1, true, false))
	mock.ExpectRollback()
	if _, err := NewTreasuries(payments.db).AcceptTreasury(ctx, c, anchor); !errors.Is(err, checkpoint.ErrConcurrent) {
		t.Fatalf("stale checkpoint = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTreasuryChallengeIsScopedAndStoredAtomically(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Address: "0x1111111111111111111111111111111111111111", Message: "challenge", ExpiresAt: time.Now().Add(time.Minute)}
	mock.ExpectBegin()
	expectKeyAdminLock(mock, p.Scope.AccountID)
	mock.ExpectExec(`INSERT INTO "treasury_challenges"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	view, err := NewTreasuries(payments.db).CreateChallenge(ctx, c)
	if err != nil || view.Message != c.Message {
		t.Fatalf("challenge = %#v, %v", view, err)
	}
	mock.ExpectQuery(`SELECT .* FROM "treasury_challenges" WHERE account_id = \$1 AND livemode = \$2 AND chain_id = \$3 AND message = \$4`).WithArgs(p.Scope.AccountID, false, uint64(31337), c.Message, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if _, err := NewTreasuries(payments.db).FindChallenge(ctx, 31337, c.Message); !errors.Is(err, treasury.ErrChallengeInvalid) {
		t.Fatalf("expired challenge = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCancelPendingTreasuryIsScopedAndAudited(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(true)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	id := uuid.New()
	mock.ExpectBegin()
	expectKeyAdminLock(mock, p.Scope.AccountID)
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE \(account_id = \$1 AND livemode = \$2 AND chain_id = \$3\) AND id = \$4 .*FOR UPDATE`).WithArgs(p.Scope.AccountID, true, uint64(31337), id, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "chain_id", "status", "effective_at"}).AddRow(id, p.Scope.AccountID, true, 31337, "pending", time.Now().Add(time.Hour)))
	mock.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectCommit()
	view, err := NewTreasuries(payments.db).CancelTreasury(ctx, 31337, id)
	if err != nil || view.Status != "canceled" {
		t.Fatalf("cancel = %#v, %v", view, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTreasuryWorkerActivatesDueChangeAtomically(t *testing.T) {
	payments, mock := mockRepository(t)
	account, pending, active := uuid.New(), uuid.New(), uuid.New()
	rows := sqlmock.NewRows([]string{"id", "account_id", "livemode", "chain_id", "status"}).AddRow(pending, account, true, 31337, "pending")
	mock.ExpectQuery(`SELECT treasuries\.\* FROM "treasuries" JOIN accounts`).WillReturnRows(rows)
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(account, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(account, true, true))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "chain_id", "status"}).AddRow(pending, account, true, 31337, "pending"))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(active, "active"))
	mock.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectCommit()
	if err := NewTreasuries(payments.db).ActivateDue(context.Background(), 31337, true); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestReadTreasuriesScopesAccountAndMode(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	p.Secret = false
	p.Permissions = map[string]bool{"treasury.read": true}
	ctx := tenancy.WithPrincipal(context.Background(), p)
	id := uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(p.Scope.AccountID, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(p.Scope.AccountID, true, false))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE \(account_id = \$1 AND livemode = \$2 AND chain_id = \$3\) AND id = \$4`).WithArgs(p.Scope.AccountID, false, uint64(31337), id, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "chain_id", "status"}).AddRow(id, 31337, "active"))
	mock.ExpectCommit()
	view, err := NewTreasuries(payments.db).GetTreasury(ctx, 31337, id)
	if err != nil || view.ID != id {
		t.Fatalf("read = %#v, %v", view, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestListTreasuriesRejectsForeignCursor(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	id := uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(p.Scope.AccountID, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(p.Scope.AccountID, true))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE \(account_id = \$1 AND livemode = \$2 AND chain_id = \$3\) AND id = \$4`).WithArgs(p.Scope.AccountID, false, uint64(31337), id, 1).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectRollback()
	if _, err := NewTreasuries(payments.db).ListTreasuries(ctx, 31337, 20, &id, nil, ""); !errors.Is(err, treasury.ErrInvalidPage) {
		t.Fatalf("foreign cursor = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestListTreasuriesReturnsScopedPageAndMore(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	first, second := uuid.New(), uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(p.Scope.AccountID, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(p.Scope.AccountID, true))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .* ORDER BY .* LIMIT`).WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "chain_id", "status"}).AddRow(first, p.Scope.AccountID, false, 31337, "active").AddRow(second, p.Scope.AccountID, false, 31337, "pending"))
	mock.ExpectCommit()
	page, err := NewTreasuries(payments.db).ListTreasuries(ctx, 31337, 1, nil, nil, "")
	if err != nil || !page.HasMore || len(page.Data) != 1 || page.Data[0].ID != first {
		t.Fatalf("page = %#v, %v", page, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTreasuryChallengeReplayStoredWithMutation(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	claim := &idempotency.Claim{Key: "scope-key", Owner: uuid.New()}
	ctx := idempotency.WithClaim(tenancy.WithPrincipal(context.Background(), p), claim)
	c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Address: "0x1111111111111111111111111111111111111111", Message: "proof", ExpiresAt: time.Now().Add(time.Minute)}
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	expectKeyAdminLock(mock, p.Scope.AccountID)
	mock.ExpectExec(`INSERT INTO "treasury_challenges"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WithArgs(sqlmock.AnyArg(), claim.Key, claim.Owner).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	view, err := NewTreasuries(payments.db).CreateChallenge(ctx, c)
	if err != nil || view.Message != c.Message || claim.Response == nil {
		t.Fatalf("challenge = %#v, %v", view, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTreasuryChallengeRejectsOtherAccountAndMode(t *testing.T) {
	payments, _ := mockRepository(t)
	p := treasuryTestPrincipal(false)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	repo := NewTreasuries(payments.db)
	for _, c := range []entity.TreasuryChallenge{{AccountID: uuid.New()}, {AccountID: p.Scope.AccountID, Livemode: true}} {
		if _, err := repo.CreateChallenge(ctx, c); !errors.Is(err, treasury.ErrChallengeInvalid) {
			t.Fatalf("foreign challenge: %v", err)
		}
	}
	if _, err := repo.CreateChallenge(context.Background(), entity.TreasuryChallenge{}); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatal(err)
	}
}

func TestReplaceTestTreasuryWithoutPendingChange(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	now := time.Now().UTC()
	c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Address: "0x1111111111111111111111111111111111111111", Message: "signed", ExpiresAt: now.Add(time.Hour)}
	anchor := checkpoint.State{ChainID: 31337, Height: 12, Revision: 2, Initialized: true, Hash: common.HexToHash("0x123")}
	mock.ExpectBegin()
	expectKeyAdminLock(mock, p.Scope.AccountID)
	expectTreasuryChallengeLock(mock, c)
	mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WithArgs(uint64(31337), 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(anchor.ChainID, anchor.Height, anchor.Hash.Hex(), anchor.Revision, true, false))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT CURRENT_TIMESTAMP`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(now))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4 LIMIT`).WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(uuid.New(), "active"))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectExec(`UPDATE "treasuries" SET "status"=`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectExec(`INSERT INTO "treasuries"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(3))
	mock.ExpectExec(`UPDATE "treasury_challenges"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	view, err := NewTreasuries(payments.db).AcceptTreasury(ctx, c, anchor)
	if err != nil || view.Status != "active" || !view.EffectiveAt.Equal(now) {
		t.Fatalf("replacement %#v: %v", view, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTreasuryCancellationRejectsNonpendingOrForeign(t *testing.T) {
	for _, status := range []string{"active", "missing"} {
		t.Run(status, func(t *testing.T) {
			payments, mock := mockRepository(t)
			p := treasuryTestPrincipal(true)
			ctx := tenancy.WithPrincipal(context.Background(), p)
			id := uuid.New()
			mock.ExpectBegin()
			expectKeyAdminLock(mock, p.Scope.AccountID)
			mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
			rows := sqlmock.NewRows([]string{"id", "status"})
			if status != "missing" {
				rows.AddRow(id, status)
			}
			mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*FOR UPDATE`).WillReturnRows(rows)
			mock.ExpectRollback()
			_, err := NewTreasuries(payments.db).CancelTreasury(ctx, 31337, id)
			want := treasury.ErrNotPending
			if status == "missing" {
				want = treasury.ErrNotFound
			}
			if !errors.Is(err, want) {
				t.Fatalf("got %v", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestListTreasuriesSupportsBothCursorDirections(t *testing.T) {
	for _, before := range []bool{false, true} {
		t.Run(map[bool]string{true: "before", false: "after"}[before], func(t *testing.T) {
			assertTreasuryCursorDirection(t, before)
		})
	}
}

func assertTreasuryCursorDirection(t *testing.T, before bool) {
	t.Helper()
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	anchor := uuid.New()
	first, second := uuid.New(), uuid.New()
	now := time.Now()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(p.Scope.AccountID, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(p.Scope.AccountID, true))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE \(account_id = \$1 AND livemode = \$2 AND chain_id = \$3\) AND id = \$4`).WithArgs(p.Scope.AccountID, false, uint64(31337), anchor, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(anchor, now))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .* ORDER BY .* LIMIT`).WillReturnRows(sqlmock.NewRows([]string{"id", "status"}).AddRow(first, "active").AddRow(second, "active"))
	mock.ExpectCommit()
	var after, end *uuid.UUID
	if before {
		end = &anchor
	} else {
		after = &anchor
	}
	page, err := NewTreasuries(payments.db).ListTreasuries(ctx, 31337, 10, after, end, "active")
	if err != nil || len(page.Data) != 2 {
		t.Fatalf("page %#v: %v", page, err)
	}
	want := first
	if before {
		want = second
	}
	if page.Data[0].ID != want {
		t.Fatalf("wrong page order %#v", page.Data)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTreasuryRepositoryRejectsMalformedReadQueries(t *testing.T) {
	payments, _ := mockRepository(t)
	repo := NewTreasuries(payments.db)
	p := treasuryTestPrincipal(false)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	cursor := uuid.New()
	for _, tc := range []struct {
		limit         int
		after, before *uuid.UUID
		status        string
	}{{0, nil, nil, ""}, {101, nil, nil, ""}, {20, &cursor, &cursor, ""}, {20, nil, nil, "wrong"}} {
		if _, err := repo.ListTreasuries(ctx, 31337, tc.limit, tc.after, tc.before, tc.status); !errors.Is(err, treasury.ErrInvalidPage) {
			t.Fatalf("invalid page: %v", err)
		}
	}
	if _, err := repo.ListTreasuries(context.Background(), 31337, 20, nil, nil, ""); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatal(err)
	}
	if _, err := repo.GetTreasury(context.Background(), 31337, uuid.New()); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatal(err)
	}
}

func TestFirstLiveTreasuryIsActiveImmediately(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(true)
	ctx := tenancy.WithPrincipal(context.Background(), p)
	now := time.Now().UTC()
	c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, Livemode: true, ChainID: 31337, Address: "0x1111111111111111111111111111111111111111", Message: "proof", ExpiresAt: now.Add(time.Minute)}
	anchor := checkpoint.State{ChainID: 31337, Height: 12, Revision: 2, Initialized: true, Hash: common.HexToHash("0x123")}
	mock.ExpectBegin()
	expectKeyAdminLock(mock, p.Scope.AccountID)
	expectTreasuryChallengeLock(mock, c)
	mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WithArgs(uint64(31337), 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(anchor.ChainID, anchor.Height, anchor.Hash.Hex(), anchor.Revision, true, false))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT CURRENT_TIMESTAMP`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(now))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4 LIMIT`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	mock.ExpectExec(`INSERT INTO "treasuries"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "treasury_events"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`UPDATE "treasury_challenges"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	view, err := NewTreasuries(payments.db).AcceptTreasury(ctx, c, anchor)
	if err != nil || view.Status != "active" || !view.EffectiveAt.Equal(now) {
		t.Fatalf("first treasury: %#v %v", view, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestTreasuryPersistenceFailuresDoNotCommit(t *testing.T) {
	t.Run("challenge write", func(t *testing.T) {
		payments, mock := mockRepository(t)
		p := treasuryTestPrincipal(false)
		ctx := tenancy.WithPrincipal(context.Background(), p)
		c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Message: "proof"}
		dbErr := errors.New("insert failed")
		mock.ExpectBegin()
		expectKeyAdminLock(mock, p.Scope.AccountID)
		mock.ExpectExec(`INSERT INTO "treasury_challenges"`).WillReturnError(dbErr)
		mock.ExpectRollback()
		if _, err := NewTreasuries(payments.db).CreateChallenge(ctx, c); !errors.Is(err, dbErr) {
			t.Fatalf("got %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("expired proof", func(t *testing.T) {
		payments, mock := mockRepository(t)
		p := treasuryTestPrincipal(false)
		ctx := tenancy.WithPrincipal(context.Background(), p)
		c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Message: "proof"}
		mock.ExpectBegin()
		expectKeyAdminLock(mock, p.Scope.AccountID)
		mock.ExpectQuery(`SELECT .* FROM "treasury_challenges" WHERE .*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectRollback()
		if _, err := NewTreasuries(payments.db).AcceptTreasury(ctx, c, checkpoint.State{}); !errors.Is(err, treasury.ErrChallengeInvalid) {
			t.Fatalf("got %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("missing scoped treasury", func(t *testing.T) {
		payments, mock := mockRepository(t)
		p := treasuryTestPrincipal(false)
		ctx := tenancy.WithPrincipal(context.Background(), p)
		id := uuid.New()
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(p.Scope.AccountID, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(p.Scope.AccountID, true))
		mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE \(account_id = \$1 AND livemode = \$2 AND chain_id = \$3\) AND id = \$4`).WithArgs(p.Scope.AccountID, false, uint64(31337), id, 1).WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectRollback()
		if _, err := NewTreasuries(payments.db).GetTreasury(ctx, 31337, id); !errors.Is(err, treasury.ErrNotFound) {
			t.Fatalf("got %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestTreasuryAcceptDoesNotMutateOnDependencyFailure(t *testing.T) {
	for _, stage := range []string{"claim_lost", "account_inactive", "challenge_query", "checkpoint_query", "due_query", "database_time", "active_query"} {
		t.Run(stage, func(t *testing.T) {
			assertTreasuryDependencyFailure(t, stage)
		})
	}
}

func assertTreasuryDependencyFailure(t *testing.T, stage string) {
	t.Helper()
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Message: "proof", Address: "0x1111111111111111111111111111111111111111", ExpiresAt: time.Now().Add(time.Minute)}
	ctx := tenancy.WithPrincipal(context.Background(), p)
	failure := errors.New("storage failure")
	mock.ExpectBegin()
	switch stage {
	case "claim_lost":
		claim := &idempotency.Claim{Key: "key", Owner: uuid.New()}
		ctx = idempotency.WithClaim(ctx, claim)
		mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}))
	case "account_inactive":
		mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(p.Scope.AccountID, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(p.Scope.AccountID, false))
	default:
		expectTreasuryDependencyFailure(mock, p, c, stage, failure)
	}
	mock.ExpectRollback()
	anchor := checkpoint.State{ChainID: 31337, Height: 12, Revision: 2, Initialized: true, Hash: common.HexToHash("0x123")}
	if _, err := NewTreasuries(payments.db).AcceptTreasury(ctx, c, anchor); err == nil {
		t.Fatal("failure accepted")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func expectTreasuryDependencyFailure(mock sqlmock.Sqlmock, p tenancy.Principal, c entity.TreasuryChallenge, stage string, failure error) {
	expectKeyAdminLock(mock, p.Scope.AccountID)
	if stage == "challenge_query" {
		mock.ExpectQuery(`SELECT .* FROM "treasury_challenges" WHERE .*FOR UPDATE`).WillReturnError(failure)
		return
	}
	expectTreasuryChallengeLock(mock, c)
	if stage == "checkpoint_query" {
		mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WillReturnError(failure)
		return
	}
	anchor := checkpoint.State{ChainID: 31337, Height: 12, Revision: 2, Initialized: true, Hash: common.HexToHash("0x123")}
	mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WithArgs(uint64(31337), 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(anchor.ChainID, anchor.Height, anchor.Hash.Hex(), anchor.Revision, true, false))
	if stage == "due_query" {
		mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnError(failure)
		return
	}
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if stage == "database_time" {
		mock.ExpectQuery(`SELECT CURRENT_TIMESTAMP`).WillReturnError(failure)
		return
	}
	mock.ExpectQuery(`SELECT CURRENT_TIMESTAMP`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(time.Now()))
	mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4 LIMIT`).WillReturnError(failure)
}

func TestTreasuryClaimClearedWhenCommitFails(t *testing.T) {
	payments, mock := mockRepository(t)
	p := treasuryTestPrincipal(false)
	claim := &idempotency.Claim{Key: "scope-key", Owner: uuid.New()}
	ctx := idempotency.WithClaim(tenancy.WithPrincipal(context.Background(), p), claim)
	c := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Message: "proof", ExpiresAt: time.Now().Add(time.Minute)}
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	expectKeyAdminLock(mock, p.Scope.AccountID)
	mock.ExpectExec(`INSERT INTO "treasury_challenges"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WillReturnResult(sqlmock.NewResult(0, 1))
	failure := errors.New("commit failed")
	mock.ExpectCommit().WillReturnError(failure)
	if _, err := NewTreasuries(payments.db).CreateChallenge(ctx, c); !errors.Is(err, failure) || claim.Response != nil {
		t.Fatalf("commit error %v, claim response %v", err, claim.Response)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestFindChallengeDistinguishesExpiredUsedAndForeign(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	used := now.Add(-time.Second)
	for _, tc := range []struct {
		name     string
		expiry   time.Time
		consumed *time.Time
		found    bool
		want     error
	}{
		{"valid", now.Add(time.Minute), nil, true, nil},
		{"expired at boundary", now, nil, true, treasury.ErrChallengeExpired},
		{"used", now.Add(time.Minute), &used, true, treasury.ErrChallengeUsed},
		{"used and expired", now.Add(-time.Minute), &used, true, treasury.ErrChallengeUsed},
		{"missing or foreign", time.Time{}, nil, false, treasury.ErrChallengeInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, mock := mockRepository(t)
			p := treasuryTestPrincipal(false)
			ctx := tenancy.WithPrincipal(context.Background(), p)
			id := uuid.New()
			msg := "proof"
			rows := sqlmock.NewRows([]string{"id", "account_id", "livemode", "chain_id", "message", "expires_at", "consumed_at", "checked_at"})
			if tc.found {
				rows.AddRow(id, p.Scope.AccountID, false, 31337, msg, tc.expiry, tc.consumed, now)
			}
			mock.ExpectQuery(`SELECT .*clock_timestamp\(\) AS checked_at FROM "treasury_challenges" WHERE account_id = \$1 AND livemode = \$2 AND chain_id = \$3 AND message = \$4`).WithArgs(p.Scope.AccountID, false, uint64(31337), msg, 1).WillReturnRows(rows)
			challenge, err := NewTreasuries(payments.db).FindChallenge(ctx, 31337, msg)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error %v want %v", err, tc.want)
			}
			if err == nil && challenge.ID != id {
				t.Fatalf("unexpected challenge %#v", challenge)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAcceptTreasuryRechecksUsedAndExpiredAfterLock(t *testing.T) {
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	used := now.Add(-time.Second)
	for _, tc := range []struct {
		name     string
		expiry   time.Time
		consumed *time.Time
		want     error
	}{
		{"used by concurrent request", now.Add(time.Minute), &used, treasury.ErrChallengeUsed},
		{"expired while waiting for lock", now, nil, treasury.ErrChallengeExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, mock := mockRepository(t)
			p := treasuryTestPrincipal(false)
			ctx := tenancy.WithPrincipal(context.Background(), p)
			challenge := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, ChainID: 31337, Address: "0x1111111111111111111111111111111111111111", Message: "proof", ExpiresAt: tc.expiry, ConsumedAt: tc.consumed}
			mock.ExpectBegin()
			expectKeyAdminLock(mock, p.Scope.AccountID)
			mock.ExpectQuery(`SELECT .* FROM "treasury_challenges" WHERE .*FOR UPDATE`).WithArgs(challenge.ID, p.Scope.AccountID, false, uint64(31337), challenge.Message, challenge.Address, 1).
				WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "chain_id", "address", "message", "expires_at", "consumed_at"}).AddRow(challenge.ID, p.Scope.AccountID, false, 31337, challenge.Address, challenge.Message, tc.expiry, tc.consumed))
			if tc.consumed == nil {
				mock.ExpectQuery(`SELECT clock_timestamp\(\)`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(now))
			}
			mock.ExpectRollback()
			if _, err := NewTreasuries(payments.db).AcceptTreasury(ctx, challenge, checkpoint.State{}); !errors.Is(err, tc.want) {
				t.Fatalf("error %v want %v", err, tc.want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTreasuryRejectsPendingOrUnchangedWithoutMutating(t *testing.T) {
	for _, tc := range []struct {
		name          string
		live, pending bool
		activeAddress string
		want          error
	}{
		{"pending live", true, true, "0x2222222222222222222222222222222222222222", treasury.ErrChangePending},
		{"pending takes precedence over unchanged", true, true, "0x1111111111111111111111111111111111111111", treasury.ErrChangePending},
		{"unchanged live", true, false, "0xAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAa", treasury.ErrUnchanged},
		{"unchanged test", false, false, "0xAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAaAa", treasury.ErrUnchanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, mock := mockRepository(t)
			p := treasuryTestPrincipal(tc.live)
			ctx := tenancy.WithPrincipal(context.Background(), p)
			now := time.Now().UTC()
			addr := "0x1111111111111111111111111111111111111111"
			if !tc.pending {
				addr = "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			}
			challenge := entity.TreasuryChallenge{ID: uuid.New(), AccountID: p.Scope.AccountID, Livemode: tc.live, ChainID: 31337, Address: addr, Message: "proof", ExpiresAt: now.Add(time.Hour)}
			anchor := checkpoint.State{ChainID: 31337, Height: 12, Revision: 2, Initialized: true, Hash: common.HexToHash("0x123")}
			mock.ExpectBegin()
			expectKeyAdminLock(mock, p.Scope.AccountID)
			expectTreasuryChallengeLock(mock, challenge)
			mock.ExpectQuery(`SELECT .* FROM "chain_checkpoints" WHERE chain_id = \$1 .*FOR SHARE`).WithArgs(uint64(31337), 1).WillReturnRows(sqlmock.NewRows([]string{"chain_id", "block_number", "block_hash", "revision", "initialized", "frozen"}).AddRow(anchor.ChainID, anchor.Height, anchor.Hash.Hex(), anchor.Revision, true, false))
			mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*effective_at <= CURRENT_TIMESTAMP.*FOR UPDATE`).WithArgs(p.Scope.AccountID, tc.live, uint64(31337), "pending").WillReturnRows(sqlmock.NewRows([]string{"id"}))
			mock.ExpectQuery(`SELECT CURRENT_TIMESTAMP`).WillReturnRows(sqlmock.NewRows([]string{"now"}).AddRow(now))
			mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4 LIMIT`).WithArgs(p.Scope.AccountID, tc.live, uint64(31337), "active", 1).WillReturnRows(sqlmock.NewRows([]string{"id", "address", "status"}).AddRow(uuid.New(), tc.activeAddress, "active"))
			pendingRows := sqlmock.NewRows([]string{"id", "status"})
			if tc.pending {
				pendingRows.AddRow(uuid.New(), "pending")
			}
			mock.ExpectQuery(`SELECT .* FROM "treasuries" WHERE .*status = \$4.*FOR UPDATE`).WithArgs(p.Scope.AccountID, tc.live, uint64(31337), "pending").WillReturnRows(pendingRows)
			mock.ExpectRollback()
			view, err := NewTreasuries(payments.db).AcceptTreasury(ctx, challenge, anchor)
			if !errors.Is(err, tc.want) || view.ID != uuid.Nil {
				t.Fatalf("result=%#v error=%v, want %v", view, err, tc.want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
