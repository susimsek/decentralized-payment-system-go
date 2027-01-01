package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

func TestProvisionAccountCreatesSeparateModeKeys(t *testing.T) {
	for _, live := range []bool{false, true} {
		assertProvisionAccountModes(t, live)
	}
}

func assertProvisionAccountModes(t *testing.T, live bool) {
	t.Helper()
	payments, mock := mockRepository(t)
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "accounts"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	if live {
		mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	}
	mock.ExpectCommit()
	account, keys, err := NewCredentials(payments.db).ProvisionAccount(context.Background(), " merchant ", live)
	if err != nil || account.Name != "merchant" || account.LiveEnabled != live {
		t.Fatalf("ProvisionAccount() = %#v, %v", account, err)
	}
	want := 1
	if live {
		want = 2
	}
	if len(keys) != want {
		t.Fatalf("got %d keys", len(keys))
	}
	for i, key := range keys {
		format, err := tenancy.ParseKey(key.Secret)
		if err != nil || format.Kind != tenancy.SecretKey || format.LiveMode != (i == 1) {
			t.Fatalf("invalid initial key: %v", err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestProvisionAccountRollsBackOnKeyFailure(t *testing.T) {
	payments, mock := mockRepository(t)
	dbErr := errors.New("database unavailable")
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "accounts"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnError(dbErr)
	mock.ExpectRollback()
	account, keys, err := NewCredentials(payments.db).ProvisionAccount(context.Background(), "merchant", false)
	if !errors.Is(err, dbErr) || account.Name != "" || keys != nil {
		t.Fatalf("provision failure returned secrets: %v", err)
	}
	if _, _, err := NewCredentials(payments.db).ProvisionAccount(context.Background(), "  ", false); err == nil {
		t.Fatal("accepted empty account name")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

type recoveryModeCase struct {
	name                      string
	live, active, enabled, ok bool
}

func TestOperatorKeyRecoveryEnforcesAccountMode(t *testing.T) {
	for _, tc := range []recoveryModeCase{
		{"test", false, true, false, true},
		{"live", true, true, true, true},
		{"live disabled", true, true, false, false},
		{"account disabled", false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertRecoveryMode(t, tc)
		})
	}
	payments, _ := mockRepository(t)
	if _, err := NewCredentials(payments.db).RecoverAccountKey(context.Background(), uuid.Nil, false); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("empty account: %v", err)
	}
}

func assertRecoveryMode(t *testing.T, tc recoveryModeCase) {
	t.Helper()
	payments, mock := mockRepository(t)
	account := uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(account, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(account, tc.active, tc.enabled))
	if tc.ok {
		mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		mock.ExpectCommit()
	} else {
		mock.ExpectRollback()
	}
	key, err := NewCredentials(payments.db).RecoverAccountKey(context.Background(), account, tc.live)
	if (err == nil) != tc.ok {
		t.Fatalf("recovery = %v", err)
	}
	if tc.ok {
		format, err := tenancy.ParseKey(key.Secret)
		if err != nil || format.LiveMode != tc.live {
			t.Fatal("invalid recovered key")
		}
	}
	if !tc.ok && key.Secret != "" {
		t.Fatal("failed transaction exposed a key")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDetailedAccountProvisionAndRevokingRecovery(t *testing.T) {
	payments, mock := mockRepository(t)
	details := tenancy.AccountDetails{Name: "merchant", ContactName: "Owner", ContactEmail: "owner@example.com", ReviewReference: "review", ReviewedBy: "auditor", ReviewedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Reason: "verified"}
	mock.ExpectBegin()
	mock.ExpectExec(`INSERT INTO "accounts"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectCommit()
	account, keys, err := NewCredentials(payments.db).ProvisionDetailedAccount(context.Background(), details)
	if err != nil || account.ContactName != details.ContactName || len(keys) != 1 {
		t.Fatalf("account = %#v %v", account, err)
	}
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(account.ID, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(account.ID, true, false))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "api_keys" SET "revoked_at"=CURRENT_TIMESTAMP`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(3))
	mock.ExpectCommit()
	key, err := NewCredentials(payments.db).RecoverAccountKeyWithOptions(context.Background(), account.ID, false, "new", "lost key", true)
	if err != nil || key.Secret == "" {
		t.Fatalf("recovery = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

type liveAccessCase struct {
	name     string
	enabled  bool
	existing int64
	newKey   bool
}

func TestSetLiveAccessIssuesOnlyMissingPermanentKey(t *testing.T) {
	for _, tc := range []liveAccessCase{
		{"enable first time", true, 0, true}, {"enable existing", true, 1, false}, {"disable", false, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertLiveAccess(t, tc)
		})
	}
}

func assertLiveAccess(t *testing.T, tc liveAccessCase) {
	t.Helper()
	payments, mock := mockRepository(t)
	id := uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(id, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "name", "active", "live_enabled"}).AddRow(id, "merchant", true, !tc.enabled))
	if tc.enabled {
		mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys"`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(tc.existing))
		if tc.newKey {
			mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
		}
	}
	mock.ExpectExec(`UPDATE "accounts" SET "live_enabled"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	mock.ExpectCommit()
	account, key, err := NewCredentials(payments.db).SetLiveAccess(context.Background(), id, tc.enabled, "approved")
	if err != nil || account.LiveEnabled != tc.enabled || (key != nil) != tc.newKey {
		t.Fatalf("account=%#v key=%#v err=%v", account, key, err)
	}
	if key != nil {
		format, err := tenancy.ParseKey(key.Secret)
		if err != nil || !format.LiveMode {
			t.Fatal("invalid live secret")
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSetLiveAccessRollsBackAndNeverReturnsIssuedKeyOnFailure(t *testing.T) {
	payments, mock := mockRepository(t)
	id := uuid.New()
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(id, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(id, true))
	mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys"`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`UPDATE "accounts"`).WillReturnError(errors.New("database failure"))
	mock.ExpectRollback()
	_, key, err := NewCredentials(payments.db).SetLiveAccess(context.Background(), id, true, "approved")
	if err == nil || key != nil {
		t.Fatal("failed transaction exposed secret")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSetLiveAccessRejectsInactiveMissingAndInvalidAccounts(t *testing.T) {
	payments, mock := mockRepository(t)
	repo := NewCredentials(payments.db)
	if _, _, err := repo.SetLiveAccess(context.Background(), uuid.Nil, true, "approved"); err == nil {
		t.Fatal("nil id accepted")
	}
	if _, _, err := repo.SetLiveAccess(context.Background(), uuid.New(), true, " "); err == nil {
		t.Fatal("empty reason accepted")
	}
	for _, active := range []bool{false, true} {
		id := uuid.New()
		mock.ExpectBegin()
		rows := sqlmock.NewRows([]string{"id", "active"})
		if !active {
			rows.AddRow(id, false)
		}
		mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(id, 1).WillReturnRows(rows)
		mock.ExpectRollback()
		_, key, err := repo.SetLiveAccess(context.Background(), id, true, "approved")
		if err == nil || key != nil {
			t.Fatal("inactive or missing account accepted")
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorRecoveryReplayRedactsSecretAtomically(t *testing.T) {
	payments, mock := mockRepository(t)
	account := uuid.New()
	claim := &idempotency.Claim{Key: "operator", Owner: uuid.New()}
	ctx := idempotency.WithClaim(context.Background(), claim)
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(account, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(account, true, false))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	seen := false
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WithArgs(replayWithoutSecret{&seen}, claim.Key, claim.Owner).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	key, err := NewCredentials(payments.db).RecoverAccountKeyWithOptions(ctx, account, false, "recovery", "verified", false)
	if err != nil || !seen || key.Secret == "" || claim.Response == nil {
		t.Fatalf("recovery error=%v redacted=%v", err, seen)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorRecoveryAuditFailureReturnsNoSecret(t *testing.T) {
	payments, mock := mockRepository(t)
	account := uuid.New()
	failure := errors.New("audit failed")
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(account, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(account, true, false))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnError(failure)
	mock.ExpectRollback()
	key, err := NewCredentials(payments.db).RecoverAccountKeyWithOptions(context.Background(), account, false, "recovery", "verified", false)
	if !errors.Is(err, failure) || key.Secret != "" {
		t.Fatalf("unsafe recovery result: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestEnableLiveAccessRollsBackDatabaseFailures(t *testing.T) {
	for _, stage := range []string{"count", "insert", "key_audit", "account_audit"} {
		t.Run(stage, func(t *testing.T) {
			assertEnableLiveAccessFailure(t, stage)
		})
	}
}

func assertEnableLiveAccessFailure(t *testing.T, stage string) {
	t.Helper()
	payments, mock := mockRepository(t)
	id := uuid.New()
	failure := errors.New("database unavailable")
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(id, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(id, true))
	if stage == "count" {
		mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys"`).WillReturnError(failure)
	} else {
		mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys"`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
		if stage == "insert" {
			mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnError(failure)
		} else {
			mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
			if stage == "key_audit" {
				mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnError(failure)
			} else {
				mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
				mock.ExpectExec(`UPDATE "accounts" SET "live_enabled"`).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnError(failure)
			}
		}
	}
	mock.ExpectRollback()
	_, key, err := NewCredentials(payments.db).SetLiveAccess(context.Background(), id, true, "approved")
	if !errors.Is(err, failure) || key != nil {
		t.Fatalf("err=%v, returned key=%v", err, key != nil)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDetailedAccountAndRecoveryRejectInvalidArguments(t *testing.T) {
	payments, _ := mockRepository(t)
	repo := NewCredentials(payments.db)
	if _, _, err := repo.ProvisionDetailedAccount(context.Background(), tenancy.AccountDetails{}); err == nil {
		t.Fatal("invalid account accepted")
	}
	if _, err := repo.RecoverAccountKeyWithOptions(context.Background(), uuid.New(), false, strings.Repeat("x", 201), "reason", false); err == nil {
		t.Fatal("oversize name accepted")
	}
}

func TestRecoveryRejectsLostClaimAndRevocationFailure(t *testing.T) {
	t.Run("lost claim", func(t *testing.T) {
		payments, mock := mockRepository(t)
		claim := &idempotency.Claim{Key: "scope", Owner: uuid.New()}
		ctx := idempotency.WithClaim(context.Background(), claim)
		mock.ExpectBegin()
		mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}))
		mock.ExpectRollback()
		key, err := NewCredentials(payments.db).RecoverAccountKeyWithOptions(ctx, uuid.New(), false, "", "reason", true)
		if !errors.Is(err, idempotency.ErrOwnershipLost) || key.Secret != "" {
			t.Fatalf("lost claim: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("revoke failed", func(t *testing.T) {
		payments, mock := mockRepository(t)
		id := uuid.New()
		failure := errors.New("revoke failed")
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(id, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(id, true))
		mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
		mock.ExpectExec(`UPDATE "api_keys" SET "revoked_at"=CURRENT_TIMESTAMP`).WillReturnError(failure)
		mock.ExpectRollback()
		key, err := NewCredentials(payments.db).RecoverAccountKeyWithOptions(context.Background(), id, false, "", "reason", true)
		if !errors.Is(err, failure) || key.Secret != "" {
			t.Fatalf("revocation: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}
