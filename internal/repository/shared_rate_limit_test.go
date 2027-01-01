package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type sharedAccountWindowCase struct {
	name                      string
	live, globalOK, accountOK bool
	want                      bool
}

func TestSharedAccountWindows(t *testing.T) {
	for _, tc := range []sharedAccountWindowCase{
		{"test allowed", false, true, true, true}, {"global rejected", false, false, false, false}, {"account rejected", false, true, false, false}, {"live", true, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertSharedAccountWindow(t, tc)
		})
	}
}

func assertSharedAccountWindow(t *testing.T, tc sharedAccountWindowCase) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	scope := tenancy.Scope{AccountID: uuid.New(), LiveMode: tc.live}
	mock.ExpectBegin()
	rows := func(ok bool) *sqlmock.Rows {
		r := sqlmock.NewRows([]string{"count"})
		if ok {
			r.AddRow(1)
		}
		return r
	}
	if !tc.live {
		mock.ExpectQuery(`INSERT INTO shared_rate_windows`).WithArgs("test:global", 500).WillReturnRows(rows(tc.globalOK))
	}
	if tc.live || tc.globalOK {
		mock.ExpectQuery(`INSERT INTO shared_rate_windows`).WithArgs("account:"+map[bool]string{true: "true", false: "false"}[tc.live]+":"+scope.AccountID.String(), 25).WillReturnRows(rows(tc.accountOK))
	}
	if tc.want {
		mock.ExpectExec(`DELETE FROM shared_rate_windows`).WillReturnResult(sqlmock.NewResult(0, 0))
		mock.ExpectCommit()
	} else {
		mock.ExpectRollback()
	}
	got, err := NewSharedRateLimiter(db).AllowAccount(context.Background(), scope, 25, 500)
	if err != nil || got != tc.want {
		t.Fatalf("got %v, %v", got, err)
	}
	if err = mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSharedAccountErrorFailsClosed(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mock.ExpectBegin()
	mock.ExpectQuery(`INSERT INTO shared_rate_windows`).WillReturnError(errors.New("offline"))
	mock.ExpectRollback()
	ok, err := NewSharedRateLimiter(db).AllowAccount(context.Background(), tenancy.Scope{}, 25, 500)
	if ok || err == nil {
		t.Fatalf("got %v, %v", ok, err)
	}
}

func TestSharedIPReservation(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery(`SELECT EXISTS`).WillReturnRows(sqlmock.NewRows([]string{"exists", "count"}).AddRow(false, 1))
	mock.ExpectExec(`INSERT INTO shared_auth_buckets`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`DELETE FROM shared_auth_reservations`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery(`UPDATE shared_auth_buckets`).WillReturnRows(sqlmock.NewRows([]string{"tokens"}).AddRow(19))
	mock.ExpectExec(`INSERT INTO shared_auth_reservations`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	id, ok, err := NewSharedRateLimiter(db).ReserveIP(context.Background(), "127.0.0.1", 20)
	if err != nil || !ok || id == uuid.Nil {
		t.Fatalf("got %v %v %v", id, ok, err)
	}
	if err = mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

type sharedSettlementCase struct {
	name              string
	row, live, failed bool
}

func TestSharedIPSettlement(t *testing.T) {
	for _, tc := range []sharedSettlementCase{{"success", true, true, false}, {"failure", true, true, true}, {"expired", true, false, false}, {"duplicate", false, false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			assertSharedIPSettlement(t, tc)
		})
	}
}

func assertSharedIPSettlement(t *testing.T, tc sharedSettlementCase) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mock.ExpectBegin()
	mock.ExpectExec(`SELECT pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE shared_auth_buckets`).WillReturnResult(sqlmock.NewResult(0, 1))
	rows := sqlmock.NewRows([]string{"live"})
	if tc.row {
		rows.AddRow(tc.live)
	}
	mock.ExpectQuery(`DELETE FROM shared_auth_reservations`).WillReturnRows(rows)
	if tc.live && !tc.failed {
		mock.ExpectExec(`UPDATE shared_auth_buckets`).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	mock.ExpectCommit()
	if err = NewSharedRateLimiter(db).FinishIP(context.Background(), "127.0.0.1", 20, uuid.New(), tc.failed); err != nil {
		t.Fatal(err)
	}
	if err = mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
