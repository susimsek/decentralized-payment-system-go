package repository

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type replayWithoutSecret struct{ seen *bool }

func (m replayWithoutSecret) Match(value driver.Value) bool {
	s, ok := value.(string)
	if !ok {
		return false
	}
	var envelope idempotency.Response
	if json.Unmarshal([]byte(s), &envelope) != nil {
		return false
	}
	var key tenancy.KeyView
	if json.Unmarshal(envelope.Body, &key) != nil || key.Secret != "" || key.ID == uuid.Nil {
		return false
	}
	*m.seen = true
	return true
}

func expectKeyAdminLock(mock sqlmock.Sqlmock, account uuid.UUID) {
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(account, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(account, true, true))
	mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys" WHERE id = \$1 AND account_id = \$2`).
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
}

func TestCreateKeyStoresRedactedReplay(t *testing.T) {
	payments, mock := mockRepository(t)
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	claim := &idempotency.Claim{Key: "scope-key", Owner: uuid.New()}
	ctx := idempotency.WithClaim(tenancy.WithPrincipal(context.Background(), principal), claim)
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	expectKeyAdminLock(mock, principal.Scope.AccountID)
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	seen := false
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WithArgs(replayWithoutSecret{&seen}, claim.Key, claim.Owner).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	store := NewCredentials(payments.db)
	view, err := store.CreateKey(ctx, tenancy.RestrictedKey, "worker", []string{"payments.read"})
	if err != nil {
		t.Fatal(err)
	}
	if store.missing.generation() != 1 {
		t.Fatal("key creation did not invalidate in-flight misses")
	}
	if !seen || !strings.HasPrefix(view.Secret, "pay_rk_test_") || claim.Response == nil {
		t.Fatalf("unexpected issuance result: seen=%v", seen)
	}
	var first tenancy.KeyView
	if err := json.Unmarshal(claim.Response.Body, &first); err != nil || first.Secret != view.Secret {
		t.Fatal("first response does not contain issued secret")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyPermissionsAndNotFound(t *testing.T) {
	payments, _ := mockRepository(t)
	ctx := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New()})
	if _, err := NewCredentials(payments.db).CreateKey(ctx, tenancy.SecretKey, "", nil); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("restricted issuance = %v", err)
	}
	if err := tenancy.ValidateKeySpec(tenancy.RestrictedKey, "", []string{"api_keys.write"}); !errors.Is(err, tenancy.ErrInvalidPermission) {
		t.Fatalf("admin grant = %v", err)
	}
}

func TestKeyManagementIsScopedAndProtectsLastSecret(t *testing.T) {
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	ctx := tenancy.WithPrincipal(context.Background(), principal)
	for _, tc := range []struct {
		name  string
		rows  *sqlmock.Rows
		count int64
		want  error
	}{
		{"another account", sqlmock.NewRows([]string{"id"}), 0, tenancy.ErrKeyNotFound},
		{"last secret", sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "permissions"}).AddRow(uuid.New(), principal.Scope.AccountID, false, "secret", []byte(`[]`)), 1, tenancy.ErrLastSecretKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, mock := mockRepository(t)
			id := uuid.New()
			mock.ExpectBegin()
			expectKeyAdminLock(mock, principal.Scope.AccountID)
			mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`).WithArgs(principal.Scope.AccountID, false, id, 1).WillReturnRows(tc.rows)
			if tc.count != 0 {
				mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys" WHERE account_id = \$1 AND livemode = \$2 AND kind = \$3`).WithArgs(principal.Scope.AccountID, false, "secret").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(tc.count))
			}
			mock.ExpectRollback()
			if err := NewCredentials(payments.db).RevokeKey(ctx, id); !errors.Is(err, tc.want) {
				t.Fatalf("RevokeKey() = %v", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
	payments, _ := mockRepository(t)
	if _, err := NewCredentials(payments.db).RollKey(ctx, principal.KeyID, 0); !errors.Is(err, tenancy.ErrInvalidRotation) {
		t.Fatalf("immediate self roll = %v", err)
	}
}

func TestRollKeyCreatesSuccessorAndExpiresOldKey(t *testing.T) {
	payments, mock := mockRepository(t)
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	ctx := tenancy.WithPrincipal(context.Background(), principal)
	mock.ExpectBegin()
	expectKeyAdminLock(mock, principal.Scope.AccountID)
	mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`).WithArgs(principal.Scope.AccountID, false, principal.KeyID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "name", "permissions"}).AddRow(principal.KeyID, principal.Scope.AccountID, false, "secret", "initial", []byte(`[]`)))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE "api_keys" SET "expires_at"=`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectCommit()
	store := NewCredentials(payments.db)
	view, err := store.RollKey(ctx, principal.KeyID, 3600)
	if err == nil && store.missing.generation() != 1 {
		t.Fatal("key rotation did not invalidate in-flight misses")
	}
	if err != nil || view.ID == principal.KeyID || !strings.HasPrefix(view.Secret, "pay_sk_test_") {
		t.Fatalf("RollKey() = %#v, %v", view, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestListKeysPagesWithinAccountAndMode(t *testing.T) {
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	ctx := tenancy.WithPrincipal(context.Background(), principal)
	for _, before := range []bool{false, true} {
		payments, mock := mockRepository(t)
		anchor, first, second := uuid.New(), uuid.New(), uuid.New()
		created := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
		mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`).WithArgs(principal.Scope.AccountID, false, anchor, 1).
			WillReturnRows(sqlmock.NewRows([]string{"id", "created_at"}).AddRow(anchor, created))
		mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND \(created_at, id\)`).
			WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "permissions", "created_at"}).
				AddRow(first, principal.Scope.AccountID, false, "secret", []byte(`[]`), created).
				AddRow(second, principal.Scope.AccountID, false, "restricted", []byte(`["payments.read"]`), created))
		var after, previous *uuid.UUID
		if before {
			previous = &anchor
		} else {
			after = &anchor
		}
		page, err := NewCredentials(payments.db).ListKeys(ctx, 1, after, previous)
		if err != nil || !page.HasMore || len(page.Data) != 1 || page.Data[0].ID != first {
			t.Fatalf("ListKeys() = %#v, %v", page, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
	payments, _ := mockRepository(t)
	if _, err := NewCredentials(payments.db).ListKeys(ctx, 0, nil, nil); !errors.Is(err, tenancy.ErrInvalidCursor) {
		t.Fatalf("invalid limit = %v", err)
	}
}

func TestGetKeyReturnsOnlyScopedMetadata(t *testing.T) {
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	ctx := tenancy.WithPrincipal(context.Background(), principal)
	id := uuid.New()
	payments, mock := mockRepository(t)
	query := `SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`
	mock.ExpectQuery(query).WithArgs(principal.Scope.AccountID, false, id, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "kind", "permissions", "prefix", "last_four"}).AddRow(id, principal.Scope.AccountID, "restricted", []byte(`["payments.read"]`), "pay_rk_test_", "Ab12"))
	view, err := NewCredentials(payments.db).GetKey(ctx, id)
	if err != nil || view.ID != id || view.Secret != "" || len(view.Permissions) != 1 {
		t.Fatalf("GetKey = %#v, %v", view, err)
	}
	mock.ExpectQuery(query).WithArgs(principal.Scope.AccountID, false, id, 1).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if _, err := NewCredentials(payments.db).GetKey(ctx, id); !errors.Is(err, tenancy.ErrKeyNotFound) {
		t.Fatalf("missing key = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyViewStatusAndValidation(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	for _, tc := range []struct {
		name             string
		expires, revoked *time.Time
		want             string
	}{
		{"active", nil, nil, "active"}, {"expiring", &future, nil, "expiring"}, {"expired", &past, nil, "expired"}, {"revoked", &future, &past, "revoked"},
	} {
		view, err := keyView(entity.APIKey{Permissions: []byte(`[]`), ExpiresAt: tc.expires, RevokedAt: tc.revoked})
		if err != nil || view.Status != tc.want {
			t.Errorf("%s = %q, %v", tc.name, view.Status, err)
		}
	}
	if _, err := keyView(entity.APIKey{Permissions: []byte(`not-json`)}); err == nil {
		t.Fatal("invalid permissions accepted")
	}
}

func TestKeyCursorAndPermissionFailures(t *testing.T) {
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	ctx := tenancy.WithPrincipal(context.Background(), principal)
	id := uuid.New()
	payments, mock := mockRepository(t)
	store := NewCredentials(payments.db)
	if _, err := store.ListKeys(ctx, 20, &id, &id); !errors.Is(err, tenancy.ErrInvalidCursor) {
		t.Fatalf("two cursors = %v", err)
	}
	mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`).WithArgs(principal.Scope.AccountID, false, id, 1).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if _, err := store.ListKeys(ctx, 20, &id, nil); !errors.Is(err, tenancy.ErrInvalidCursor) {
		t.Fatalf("foreign cursor = %v", err)
	}
	if _, err := store.CreateKey(ctx, tenancy.RestrictedKey, "", []string{"api_keys.write"}); !errors.Is(err, tenancy.ErrInvalidPermission) {
		t.Fatalf("admin grant = %v", err)
	}
	if _, err := store.RollKey(ctx, id, 604801); !errors.Is(err, tenancy.ErrInvalidRotation) {
		t.Fatalf("too long = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRevokeRestrictedKeyIsAudited(t *testing.T) {
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	ctx := tenancy.WithPrincipal(context.Background(), principal)
	payments, mock := mockRepository(t)
	id := uuid.New()
	mock.ExpectBegin()
	expectKeyAdminLock(mock, principal.Scope.AccountID)
	mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`).WithArgs(principal.Scope.AccountID, false, id, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "kind", "permissions"}).AddRow(id, principal.Scope.AccountID, "restricted", []byte(`[]`)))
	mock.ExpectExec(`UPDATE "api_keys" SET "revoked_at"=`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectCommit()
	if err := NewCredentials(payments.db).RevokeKey(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestKeyManagementErrorPaths(t *testing.T) {
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	ctx := tenancy.WithPrincipal(context.Background(), principal)
	dbErr := errors.New("database failure")
	id := uuid.New()
	t.Run("list failure", func(t *testing.T) {
		payments, mock := mockRepository(t)
		mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE account_id = \$1 AND livemode = \$2`).WillReturnError(dbErr)
		if _, err := NewCredentials(payments.db).ListKeys(ctx, 20, nil, nil); !errors.Is(err, dbErr) {
			t.Fatalf("list = %v", err)
		}
	})
	t.Run("get failure", func(t *testing.T) {
		payments, mock := mockRepository(t)
		mock.ExpectQuery(`SELECT .* FROM "api_keys"`).WillReturnError(dbErr)
		if _, err := NewCredentials(payments.db).GetKey(ctx, id); !errors.Is(err, dbErr) {
			t.Fatalf("get = %v", err)
		}
	})
	t.Run("creation rollback", func(t *testing.T) {
		payments, mock := mockRepository(t)
		mock.ExpectBegin()
		expectKeyAdminLock(mock, principal.Scope.AccountID)
		mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnError(dbErr)
		mock.ExpectRollback()
		if view, err := NewCredentials(payments.db).CreateKey(ctx, tenancy.SecretKey, "", nil); !errors.Is(err, dbErr) || view.Secret != "" {
			t.Fatalf("create = %v", err)
		}
	})
	for _, revoked := range []bool{false, true} {
		t.Run(fmt.Sprintf("roll revoked=%v", revoked), func(t *testing.T) {
			assertRollInactiveKey(t, ctx, principal, id, revoked)
		})
	}
	t.Run("revoked admin", func(t *testing.T) {
		payments, mock := mockRepository(t)
		mock.ExpectBegin()
		mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(principal.Scope.AccountID, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(principal.Scope.AccountID, true, false))
		mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys" WHERE id = \$1 AND account_id = \$2`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(0))
		mock.ExpectRollback()
		if err := NewCredentials(payments.db).RevokeKey(ctx, id); !errors.Is(err, tenancy.ErrUnauthenticated) {
			t.Fatalf("admin = %v", err)
		}
	})
}

func assertRollInactiveKey(t *testing.T, ctx context.Context, principal tenancy.Principal, id uuid.UUID, revoked bool) {
	t.Helper()
	payments, mock := mockRepository(t)
	mock.ExpectBegin()
	expectKeyAdminLock(mock, principal.Scope.AccountID)
	rows := sqlmock.NewRows([]string{"id", "account_id", "kind", "permissions", "revoked_at"})
	if revoked {
		rows.AddRow(id, principal.Scope.AccountID, "secret", []byte(`[]`), time.Now())
	}
	mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`).WillReturnRows(rows)
	mock.ExpectRollback()
	want := tenancy.ErrKeyNotFound
	if revoked {
		want = tenancy.ErrKeyInactive
	}
	if _, err := NewCredentials(payments.db).RollKey(ctx, id, 0); !errors.Is(err, want) {
		t.Fatalf("roll = %v", err)
	}
}

func TestCreateKeyAuditFailureRollsBackWithoutSecret(t *testing.T) {
	payments, mock := mockRepository(t)
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	claim := &idempotency.Claim{Key: "key", Owner: uuid.New()}
	ctx := idempotency.WithClaim(tenancy.WithPrincipal(context.Background(), principal), claim)
	dbErr := errors.New("audit failed")
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow(claim.Key))
	expectKeyAdminLock(mock, principal.Scope.AccountID)
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnError(dbErr)
	mock.ExpectRollback()
	view, err := NewCredentials(payments.db).CreateKey(ctx, tenancy.SecretKey, "", nil)
	if !errors.Is(err, dbErr) || view.Secret != "" || claim.Response != nil {
		t.Fatalf("create failure = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestInactiveAccountCannotManageKeys(t *testing.T) {
	payments, mock := mockRepository(t)
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	ctx := tenancy.WithPrincipal(context.Background(), principal)
	mock.ExpectBegin()
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(principal.Scope.AccountID, 1).
		WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(principal.Scope.AccountID, false, false))
	mock.ExpectRollback()
	if _, err := NewCredentials(payments.db).CreateKey(ctx, tenancy.SecretKey, "", nil); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("inactive account = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRollKeyRejectsInactiveAndForeignKeys(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	for _, tc := range []struct {
		name             string
		expires, revoked *time.Time
		found            bool
		want             error
	}{
		{"revoked", nil, &past, true, tenancy.ErrKeyInactive},
		{"already rotated with grace period", &future, nil, true, tenancy.ErrKeyInactive},
		{"expired after rotation", &past, nil, true, tenancy.ErrKeyInactive},
		{"unknown or foreign", nil, nil, false, tenancy.ErrKeyNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, mock := mockRepository(t)
			principal := treasuryTestPrincipal(false)
			ctx := tenancy.WithPrincipal(context.Background(), principal)
			id := uuid.New()
			mock.ExpectBegin()
			expectKeyAdminLock(mock, principal.Scope.AccountID)
			rows := sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "permissions", "expires_at", "revoked_at"})
			if tc.found {
				rows.AddRow(id, principal.Scope.AccountID, false, "secret", []byte(`[]`), tc.expires, tc.revoked)
			}
			mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`).WithArgs(principal.Scope.AccountID, false, id, 1).WillReturnRows(rows)
			mock.ExpectRollback()
			view, err := NewCredentials(payments.db).RollKey(ctx, id, 0)
			if !errors.Is(err, tc.want) || view.Secret != "" {
				t.Fatalf("view=%#v error=%v want=%v", view, err, tc.want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
