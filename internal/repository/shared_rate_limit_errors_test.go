package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

func TestSharedRateLimiterRejectsInvalidConfiguration(t *testing.T) {
	var limiter *SharedRateLimiter
	if _, err := limiter.AllowAccount(context.Background(), tenancy.Scope{}, 1, 1); err == nil {
		t.Fatal("expected account configuration error")
	}
	if _, _, err := limiter.ReserveIP(context.Background(), "127.0.0.1", 1); err == nil {
		t.Fatal("expected reservation configuration error")
	}
	if err := limiter.FinishIP(context.Background(), "127.0.0.1", 1, uuid.New(), false); err == nil {
		t.Fatal("expected settlement configuration error")
	}
}

func TestSharedIPReservationFailurePaths(t *testing.T) {
	failure := errors.New("database unavailable")
	tests := []struct {
		name  string
		setup func(sqlmock.Sqlmock)
	}{
		{"begin", func(m sqlmock.Sqlmock) { m.ExpectBegin().WillReturnError(failure) }},
		{"lock", func(m sqlmock.Sqlmock) {
			m.ExpectBegin()
			m.ExpectExec(`SELECT pg_advisory_xact_lock`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"bucket lookup", func(m sqlmock.Sqlmock) {
			expectAuthLock(m)
			m.ExpectQuery(`SELECT EXISTS`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"bucket insert", func(m sqlmock.Sqlmock) {
			expectAuthBucket(m, false, 1)
			m.ExpectExec(`INSERT INTO shared_auth_buckets`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"bucket refill", func(m sqlmock.Sqlmock) {
			expectAuthBucket(m, true, 1)
			m.ExpectExec(`UPDATE shared_auth_buckets`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"expired reservation cleanup", func(m sqlmock.Sqlmock) {
			expectNewAuthBucket(m)
			m.ExpectExec(`DELETE FROM shared_auth_reservations`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"token lookup", func(m sqlmock.Sqlmock) {
			expectAuthCleanup(m)
			m.ExpectQuery(`UPDATE shared_auth_buckets`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"reservation insert", func(m sqlmock.Sqlmock) {
			expectAuthToken(m)
			m.ExpectExec(`INSERT INTO shared_auth_reservations`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"commit", func(m sqlmock.Sqlmock) {
			expectAuthToken(m)
			m.ExpectExec(`INSERT INTO shared_auth_reservations`).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectCommit().WillReturnError(failure)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, m, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			tc.setup(m)
			id, ok, err := NewSharedRateLimiter(db).ReserveIP(context.Background(), "127.0.0.1", 20)
			if !errors.Is(err, failure) || ok || id != uuid.Nil {
				t.Fatalf("got %v %v %v", id, ok, err)
			}
			if err = m.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func expectAuthLock(m sqlmock.Sqlmock) {
	m.ExpectBegin()
	m.ExpectExec(`SELECT pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 1))
}
func expectAuthBucket(m sqlmock.Sqlmock, exists bool, count int) {
	expectAuthLock(m)
	m.ExpectQuery(`SELECT EXISTS`).WillReturnRows(sqlmock.NewRows([]string{"exists", "count"}).AddRow(exists, count))
}
func expectNewAuthBucket(m sqlmock.Sqlmock) {
	expectAuthBucket(m, false, 1)
	m.ExpectExec(`INSERT INTO shared_auth_buckets`).WillReturnResult(sqlmock.NewResult(0, 1))
}
func expectAuthCleanup(m sqlmock.Sqlmock) {
	expectNewAuthBucket(m)
	m.ExpectExec(`DELETE FROM shared_auth_reservations`).WillReturnResult(sqlmock.NewResult(0, 0))
}
func expectAuthToken(m sqlmock.Sqlmock) {
	expectAuthCleanup(m)
	m.ExpectQuery(`UPDATE shared_auth_buckets`).WillReturnRows(sqlmock.NewRows([]string{"tokens"}).AddRow(19))
}

func TestSharedIPReservationEmptyBucket(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	expectAuthCleanup(m)
	m.ExpectQuery(`UPDATE shared_auth_buckets`).WillReturnError(sql.ErrNoRows)
	m.ExpectCommit()
	id, ok, err := NewSharedRateLimiter(db).ReserveIP(context.Background(), "127.0.0.1", 20)
	if err != nil || ok || id != uuid.Nil {
		t.Fatalf("got %v %v %v", id, ok, err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSharedIPReservationCapacity(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	expectAuthBucket(m, false, 4096)
	m.ExpectExec(`DELETE FROM shared_auth_buckets`).WillReturnResult(sqlmock.NewResult(0, 0))
	m.ExpectQuery(`SELECT count`).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(4096))
	m.ExpectRollback()
	id, ok, err := NewSharedRateLimiter(db).ReserveIP(context.Background(), "127.0.0.1", 20)
	if err != nil || !ok || id != uuid.Nil {
		t.Fatalf("got %v %v %v", id, ok, err)
	}
	if err = m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSharedIPSettlementFailurePaths(t *testing.T) {
	failure := errors.New("database unavailable")
	tests := []struct {
		name  string
		setup func(sqlmock.Sqlmock)
	}{
		{"begin", func(m sqlmock.Sqlmock) { m.ExpectBegin().WillReturnError(failure) }},
		{"lock", func(m sqlmock.Sqlmock) {
			m.ExpectBegin()
			m.ExpectExec(`SELECT pg_advisory_xact_lock`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"refill", func(m sqlmock.Sqlmock) {
			expectAuthLock(m)
			m.ExpectExec(`UPDATE shared_auth_buckets`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"reservation lookup", func(m sqlmock.Sqlmock) {
			expectSettlementRefill(m)
			m.ExpectQuery(`DELETE FROM shared_auth_reservations`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"refund", func(m sqlmock.Sqlmock) {
			expectSettlementLive(m)
			m.ExpectExec(`UPDATE shared_auth_buckets`).WillReturnError(failure)
			m.ExpectRollback()
		}},
		{"commit", func(m sqlmock.Sqlmock) {
			expectSettlementLive(m)
			m.ExpectExec(`UPDATE shared_auth_buckets`).WillReturnResult(sqlmock.NewResult(0, 1))
			m.ExpectCommit().WillReturnError(failure)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			tc.setup(mock)
			err = NewSharedRateLimiter(db).FinishIP(context.Background(), "127.0.0.1", 20, uuid.New(), false)
			if !errors.Is(err, failure) {
				t.Fatalf("got %v", err)
			}
			if err = mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func expectSettlementRefill(m sqlmock.Sqlmock) {
	expectAuthLock(m)
	m.ExpectExec(`UPDATE shared_auth_buckets`).WillReturnResult(sqlmock.NewResult(0, 1))
}

func expectSettlementLive(m sqlmock.Sqlmock) {
	expectSettlementRefill(m)
	m.ExpectQuery(`DELETE FROM shared_auth_reservations`).WillReturnRows(sqlmock.NewRows([]string{"live"}).AddRow(true))
}
