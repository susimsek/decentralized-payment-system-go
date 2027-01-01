package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type acceptOperatorSignature struct{}

func (acceptOperatorSignature) Verify(context.Context, *http.Request) error { return nil }

func TestOperatorCreationReplayDoesNotExposeSecret(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	orm, err := gorm.Open(postgres.New(postgres.Config{Conn: db}), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(nil, nil, func(context.Context) error { return nil }, service.NewIdempotency(repository.NewIdempotency(orm)))
	server.SetOperator(acceptOperatorSignature{}, service.NewOperator(repository.NewCredentials(orm)))
	app := server.Handler()
	body := `{"name":"Merchant","contact":{"name":"Owner","email":"owner@example.com"},"due_diligence":{"reference":"review","reviewed_at":"2026-01-01","reviewed_by":"reviewer"},"charges_enabled":false,"reason":"onboarding"}`
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO "idempotency_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "key" FROM "idempotency_keys".*FOR UPDATE`).WillReturnRows(sqlmock.NewRows([]string{"key"}).AddRow("claim"))
	mock.ExpectExec(`INSERT INTO "accounts"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	mock.ExpectExec(`INSERT INTO "api_keys"`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`INSERT INTO "account_audits"`).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	var saved string
	mock.ExpectExec(`UPDATE "idempotency_keys" SET "response"=\$1::jsonb`).WithArgs(captureReplay{&saved}, sqlmock.AnyArg(), sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	request := func() (int, string, accountOutput) {
		req := httptest.NewRequest(http.MethodPost, "/v1/admin/accounts", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "one-request")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var out accountOutput
		if err := json.NewDecoder(res.Body).Decode(&out.Body); err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header.Get("Idempotent-Replayed"), out
	}
	status, _, first := request()
	if status != 200 || len(first.Body.APIKeys) != 1 || first.Body.APIKeys[0].Secret == "" || saved == "" {
		t.Fatalf("first status %d, body %#v", status, first.Body)
	}
	fingerprint := idempotency.Fingerprint(http.MethodPost, "/v1/admin/accounts", []byte(body))
	mock.ExpectBegin()
	mock.ExpectExec(`SET LOCAL lock_timeout`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO "idempotency_keys"`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`SELECT "fingerprint","response" FROM "idempotency_keys"`).WillReturnRows(sqlmock.NewRows([]string{"fingerprint", "response"}).AddRow(fingerprint[:], []byte(saved)))
	mock.ExpectCommit()
	status, header, replay := request()
	if status != 200 || header != "true" || len(replay.Body.APIKeys) != 1 || replay.Body.APIKeys[0].Secret != "" || replay.Body.ID != first.Body.ID {
		t.Fatalf("invalid replay status=%d header=%s", status, header)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
