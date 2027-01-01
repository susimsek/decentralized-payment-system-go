package repository

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

// SharedRateLimiter enforces account and test-mode windows across API replicas.
// PostgreSQL serializes each row; failure is returned to the caller, which fails closed.
type SharedRateLimiter struct{ db *sql.DB }

func NewSharedRateLimiter(db *sql.DB) *SharedRateLimiter { return &SharedRateLimiter{db: db} }

const takeSharedWindow = `WITH instant AS MATERIALIZED (SELECT date_trunc('second', clock_timestamp()) AS window_start)
INSERT INTO shared_rate_windows (bucket, window_start, count)
SELECT $1, window_start, 1 FROM instant
ON CONFLICT (bucket) DO UPDATE SET
  count = CASE WHEN shared_rate_windows.window_start < (SELECT window_start FROM instant)
    THEN 1 ELSE shared_rate_windows.count + 1 END,
  window_start = GREATEST(shared_rate_windows.window_start, (SELECT window_start FROM instant))
WHERE shared_rate_windows.window_start < (SELECT window_start FROM instant)
   OR shared_rate_windows.count < $2
RETURNING count`

func takeWindow(ctx context.Context, tx *sql.Tx, bucket string, limit int) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx, takeSharedWindow, bucket, limit).Scan(&count)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (r *SharedRateLimiter) AllowAccount(ctx context.Context, scope tenancy.Scope, limit, globalLimit int) (bool, error) {
	if r == nil || r.db == nil || limit <= 0 || globalLimit <= 0 {
		return false, errors.New("invalid shared rate limiter configuration")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	// All test requests lock the global row first, then their account row.
	if !scope.LiveMode {
		allowed, err := takeWindow(ctx, tx, "test:global", globalLimit)
		if err != nil || !allowed {
			return false, err
		}
	}
	key := fmt.Sprintf("account:%t:%s", scope.LiveMode, scope.AccountID)
	allowed, err := takeWindow(ctx, tx, key, limit)
	if err != nil || !allowed {
		return false, err
	}
	// Rows for inactive accounts are pruned in small batches without waiting on
	// active counters. The global and current account rows cannot be expired.
	_, err = tx.ExecContext(ctx, `DELETE FROM shared_rate_windows WHERE bucket IN
(SELECT bucket FROM shared_rate_windows WHERE window_start < clock_timestamp() - interval '10 minutes'
 ORDER BY window_start LIMIT 32 FOR UPDATE SKIP LOCKED)`)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// ReserveIP creates a bounded lease. Crashed reservations expire as spent.
func (r *SharedRateLimiter) ReserveIP(ctx context.Context, ip string, limit int) (uuid.UUID, bool, error) {
	if r == nil || r.db == nil || limit <= 0 {
		return uuid.Nil, false, errors.New("invalid shared auth limiter")
	}
	digest := sha256.Sum256([]byte(ip))
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return uuid.Nil, false, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(764931001)`); err != nil {
		return uuid.Nil, false, err
	}
	var exists bool
	var count int
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM shared_auth_buckets WHERE digest = $1), (SELECT count(*) FROM shared_auth_buckets)`, digest[:]).Scan(&exists, &count)
	if err != nil {
		return uuid.Nil, false, err
	}
	if !exists && count >= 4096 {
		if _, err = tx.ExecContext(ctx, `DELETE FROM shared_auth_buckets WHERE digest IN (SELECT digest FROM shared_auth_buckets WHERE updated_at < clock_timestamp() - interval '2 minutes' ORDER BY updated_at LIMIT 256)`); err != nil {
			return uuid.Nil, false, err
		}
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM shared_auth_buckets`).Scan(&count); err != nil {
			return uuid.Nil, false, err
		}
		if count >= 4096 {
			return uuid.Nil, true, nil
		}
	}
	if !exists {
		if _, err = tx.ExecContext(ctx, `INSERT INTO shared_auth_buckets (digest, tokens, updated_at) VALUES ($1, $2, clock_timestamp())`, digest[:], limit); err != nil {
			return uuid.Nil, false, err
		}
	} else if err = refreshSharedBucket(ctx, tx, digest[:], limit); err != nil {
		return uuid.Nil, false, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM shared_auth_reservations WHERE digest = $1 AND expires_at <= clock_timestamp()`, digest[:]); err != nil {
		return uuid.Nil, false, err
	}
	var remaining float64
	err = tx.QueryRowContext(ctx, `UPDATE shared_auth_buckets SET tokens = tokens - 1 WHERE digest = $1 AND tokens >= 1 RETURNING tokens`, digest[:]).Scan(&remaining)
	if errors.Is(err, sql.ErrNoRows) {
		// Commit refills and expired-lease cleanup even when this attempt is
		// rejected; rolling it back could permanently strand stale leases.
		if err = tx.Commit(); err != nil {
			return uuid.Nil, false, err
		}
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	reservation := uuid.New()
	if _, err = tx.ExecContext(ctx, `INSERT INTO shared_auth_reservations (id, digest, expires_at) VALUES ($1, $2, clock_timestamp() + interval '60 seconds')`, reservation, digest[:]); err != nil {
		return uuid.Nil, false, err
	}
	if err = tx.Commit(); err != nil {
		return uuid.Nil, false, err
	}
	return reservation, true, nil
}

// A token cannot refill while it is reserved by an in-flight request.
func refreshSharedBucket(ctx context.Context, tx *sql.Tx, digest []byte, limit int) error {
	_, err := tx.ExecContext(ctx, `UPDATE shared_auth_buckets SET
 tokens = LEAST(GREATEST(0, $2 - (SELECT count(*) FROM shared_auth_reservations WHERE digest = $1)),
   tokens + GREATEST(0, EXTRACT(EPOCH FROM clock_timestamp() - updated_at)) * $2 / 60.0),
 updated_at = clock_timestamp() WHERE digest = $1`, digest, limit)
	return err
}

// FinishIP consumes a unique lease once; failed or expired leases do not receive a refund.
func (r *SharedRateLimiter) FinishIP(ctx context.Context, ip string, limit int, reservation uuid.UUID, failed bool) error {
	if r == nil || r.db == nil || limit <= 0 || reservation == uuid.Nil {
		return errors.New("invalid shared auth refund")
	}
	digest := sha256.Sum256([]byte(ip))
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(764931001)`); err != nil {
		return err
	}
	if err = refreshSharedBucket(ctx, tx, digest[:], limit); err != nil {
		return err
	}
	var live bool
	err = tx.QueryRowContext(ctx, `DELETE FROM shared_auth_reservations WHERE id = $1 AND digest = $2 RETURNING expires_at > clock_timestamp()`, reservation, digest[:]).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if live && !failed {
		if _, err = tx.ExecContext(ctx, `UPDATE shared_auth_buckets SET tokens = LEAST($2, tokens + 1) WHERE digest = $1`, digest[:], limit); err != nil {
			return err
		}
	}
	return tx.Commit()
}
