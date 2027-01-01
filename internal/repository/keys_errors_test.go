package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

func TestRollKeyRollsBackDatabaseFailures(t *testing.T) {
	for _, stage := range []string{"read key", "create successor", "expire old key", "audit"} {
		t.Run(stage, func(t *testing.T) { assertRollFailure(t, stage) })
	}
}

func assertRollFailure(t *testing.T, stage string) {
	t.Helper()
	repo, mock := mockRepository(t)
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	id := uuid.New()
	failure := errors.New("database unavailable")
	mock.ExpectBegin()
	expectKeyAdminLock(mock, principal.Scope.AccountID)
	query := mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`)
	if stage == "read key" {
		query.WillReturnError(failure)
	} else {
		query.WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "name", "permissions"}).AddRow(id, principal.Scope.AccountID, false, "secret", "initial", []byte(`[]`)))
		expectRollWrites(mock, stage, failure)
	}
	mock.ExpectRollback()
	view, err := NewCredentials(repo.db).RollKey(tenancy.WithPrincipal(context.Background(), principal), id, 3600)
	if !errors.Is(err, failure) || view.Secret != "" {
		t.Fatalf("view=%+v error=%v", view, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func expectRollWrites(mock sqlmock.Sqlmock, stage string, failure error) {
	create := mock.ExpectExec(`INSERT INTO "api_keys"`)
	if stage == "create successor" {
		create.WillReturnError(failure)
		return
	}
	create.WillReturnResult(sqlmock.NewResult(0, 1))
	update := mock.ExpectExec(`UPDATE "api_keys" SET "expires_at"=`)
	if stage == "expire old key" {
		update.WillReturnError(failure)
		return
	}
	update.WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnError(failure)
}

func TestRevokeKeyFailureAndAlreadyRevoked(t *testing.T) {
	for _, stage := range []string{"read", "already revoked", "count", "update", "audit"} {
		t.Run(stage, func(t *testing.T) { assertRevokeKeyStage(t, stage) })
	}
}

func assertRevokeKeyStage(t *testing.T, stage string) {
	t.Helper()
	repo, mock := mockRepository(t)
	principal, _ := tenancy.FromContext(repositoryTestContext())
	principal.Secret = true
	id := uuid.New()
	failure := errors.New("database unavailable")
	mock.ExpectBegin()
	expectKeyAdminLock(mock, principal.Scope.AccountID)
	query := mock.ExpectQuery(`SELECT .* FROM "api_keys" WHERE \(account_id = \$1 AND livemode = \$2\) AND id = \$3`)
	if stage == "read" {
		query.WillReturnError(failure)
	} else {
		rows := sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "revoked_at"})
		var revoked any
		if stage == "already revoked" {
			revoked = time.Now()
		}
		query.WillReturnRows(rows.AddRow(id, principal.Scope.AccountID, false, "secret", revoked))
		if stage != "already revoked" {
			expectRevokeWrites(mock, stage, failure)
		}
	}
	if stage == "already revoked" {
		mock.ExpectCommit()
	} else {
		mock.ExpectRollback()
	}
	err := NewCredentials(repo.db).RevokeKey(tenancy.WithPrincipal(context.Background(), principal), id)
	if stage == "already revoked" {
		if err != nil {
			t.Fatalf("revocation replay = %v", err)
		}
	} else if !errors.Is(err, failure) {
		t.Fatalf("failure = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func expectRevokeWrites(mock sqlmock.Sqlmock, stage string, failure error) {
	count := mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys"`)
	if stage == "count" {
		count.WillReturnError(failure)
		return
	}
	count.WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	update := mock.ExpectExec(`UPDATE "api_keys" SET "revoked_at"=`)
	if stage == "update" {
		update.WillReturnError(failure)
		return
	}
	update.WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnError(failure)
}
