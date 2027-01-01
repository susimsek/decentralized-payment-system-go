package controller

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type testKeyAuthManager struct {
	principalAuthenticator
	*repository.Credentials
}

func (m testKeyAuthManager) Authenticate(ctx context.Context, key string) (tenancy.Principal, error) {
	return m.principalAuthenticator.Authenticate(ctx, key)
}

type captureReplay struct{ value *string }

func (m captureReplay) Match(v driver.Value) bool {
	value, ok := v.(string)
	if ok {
		*m.value = value
	}
	return ok
}

func TestKeyCreationReplayOmitsSecret(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	orm, err := gorm.Open(postgres.New(postgres.Config{Conn: db}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	account, keyID := uuid.New(), uuid.New()
	principal := tenancy.Principal{Scope: tenancy.Scope{AccountID: account}, KeyID: keyID, Secret: true}
	manager := testKeyAuthManager{principalAuthenticator: principalAuthenticator{"admin": principal}, Credentials: repository.NewCredentials(orm)}
	server := NewServer(nil, manager, func(context.Context) error { return nil }, service.NewIdempotency(repository.NewIdempotency(orm)))
	server.SetKeyManager(service.NewKeys(manager.Credentials))
	app := server.Handler()
	body := `{"type":"restricted","name":"worker","permissions":["payments.read"]}`
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO "idempotency_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow("claim"))
	mock.ExpectQuery(`SELECT .* FROM "accounts" WHERE id = \$1 .*FOR UPDATE`).WithArgs(account, 1).WillReturnRows(sqlmock.NewRows([]string{"id", "active", "live_enabled"}).AddRow(account, true, false))
	mock.ExpectQuery(`SELECT count\(\*\) FROM "api_keys" WHERE id = \$1 AND account_id = \$2`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	var saved string
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WithArgs(captureReplay{&saved}, sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	request := func() (int, string, tenancy.KeyView) {
		req := httptest.NewRequest(http.MethodPost, "/v1/api_keys", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer admin")
		req.Header.Set("Idempotency-Key", "one-request")
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var view tenancy.KeyView
		if err := json.NewDecoder(res.Body).Decode(&view); err != nil {
			t.Fatalf("decode response %d: %v", res.StatusCode, err)
		}
		return res.StatusCode, res.Header.Get("Idempotent-Replayed"), view
	}
	first, _, issued := request()
	if first != http.StatusOK || issued.Secret == "" || saved == "" {
		t.Fatalf("first status %d, secret present %v", first, issued.Secret != "")
	}
	fingerprint := idempotency.Fingerprint(http.MethodPost, "/v1/api_keys", []byte(body))
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO "idempotency_keys"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "fingerprint","response" FROM "idempotency_keys"`).WillReturnRows(sqlmock.NewRows([]string{"fingerprint", "response"}).AddRow(fingerprint[:], []byte(saved)))
	mock.ExpectCommit()
	replayed, replayHeader, view := request()
	if replayed != http.StatusOK || replayHeader != "true" || view.Secret != "" || view.ID != issued.ID {
		t.Fatalf("replay status %d, secret present %v", replayed, view.Secret != "")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
