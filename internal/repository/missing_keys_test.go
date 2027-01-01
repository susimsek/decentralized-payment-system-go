package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
)

func testCredentials(t testing.TB, db *gorm.DB, maxConnections ...int) *Credentials {
	t.Helper()
	store := NewCredentials(db, maxConnections...)
	t.Cleanup(store.Close)
	return store
}

func TestMissingCredentialCacheBypassesDatabaseAndAuthSlotsUntilExpiry(t *testing.T) {
	payments, mock := mockRepository(t)
	store := testCredentials(t, payments.db, 1)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store.missing.now = func() time.Time { return now }
	digest := tenancy.KeyHash("unknown")
	query := `SELECT .* FROM "api_keys" JOIN accounts ON accounts.id = api_keys.account_id WHERE api_keys.key_hash = \$1 LIMIT \$2`
	mock.ExpectQuery(query).WithArgs(digest[:], 1).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if _, err := store.LookupCredential(context.Background(), digest); !errors.Is(err, tenancy.ErrInvalidCredential) {
		t.Fatal(err)
	}
	store.authSlots <- struct{}{}
	if _, err := store.LookupCredential(context.Background(), digest); !errors.Is(err, tenancy.ErrInvalidCredential) {
		t.Fatalf("cached miss = %v", err)
	}
	<-store.authSlots
	now = now.Add(missingKeyTTL)
	mock.ExpectQuery(query).WithArgs(digest[:], 1).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if _, err := store.LookupCredential(context.Background(), digest); !errors.Is(err, tenancy.ErrInvalidCredential) {
		t.Fatalf("expired miss = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestOnlyAbsentKeysAreCached(t *testing.T) {
	payments, mock := mockRepository(t)
	store := testCredentials(t, payments.db)
	digest := tenancy.KeyHash("key")
	query := `SELECT .* FROM "api_keys" JOIN accounts ON accounts.id = api_keys.account_id WHERE api_keys.key_hash = \$1 LIMIT \$2`
	dbErr := errors.New("database failure")
	mock.ExpectQuery(query).WithArgs(digest[:], 1).WillReturnError(dbErr)
	if _, err := store.LookupCredential(context.Background(), digest); !errors.Is(err, dbErr) {
		t.Fatal(err)
	}
	id, account := uuid.New(), uuid.New()
	for range 2 {
		rows := sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "permissions", "account_active", "live_enabled", "revoked_at"}).AddRow(id, account, false, "secret", []byte(`[]`), true, false, time.Now())
		mock.ExpectQuery(query).WithArgs(digest[:], 1).WillReturnRows(rows)
		if _, err := store.LookupCredential(context.Background(), digest); err != nil {
			t.Fatal(err)
		}
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMissingKeyInvalidationAndInflightMiss(t *testing.T) {
	store := testCredentials(t, nil)
	secret := "test-secret"
	digest := tenancy.KeyHash(secret)
	oldGeneration := store.missing.generation()
	store.missing.add(digest, oldGeneration)
	if !store.missing.contains(digest) {
		t.Fatal("expected cache entry")
	}
	store.invalidateIssuedKey(secret)
	if store.missing.contains(digest) {
		t.Fatal("issued key must invalidate cached miss")
	}
	store.missing.add(digest, oldGeneration)
	if store.missing.contains(digest) {
		t.Fatal("old in-flight miss must not be cached")
	}
	store.missing.add(digest, store.missing.generation())
	if !store.missing.contains(digest) {
		t.Fatal("new generation should cache miss")
	}
}

func TestMissingKeyCacheCapacityAndPruning(t *testing.T) {
	cache := newMissingKeyCache()
	t.Cleanup(cache.close)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cache.now = func() time.Time { return now }
	for range missingKeyCapacity {
		cache.add(tenancy.KeyHash(uuid.NewString()), cache.generation())
	}
	extra := tenancy.KeyHash("extra")
	cache.add(extra, cache.generation())
	if cache.contains(extra) || len(cache.entries) != missingKeyCapacity {
		t.Fatal("capacity exceeded")
	}
	now = now.Add(missingKeyTTL)
	cache.add(extra, cache.generation())
	if !cache.contains(extra) || len(cache.entries) != 1 {
		t.Fatal("expired entries not pruned")
	}
}

func TestMissingKeyRistrettoTTLAndClose(t *testing.T) {
	cache := newMissingKeyCache()
	t.Cleanup(cache.close)
	digest := tenancy.KeyHash("absent")
	cache.add(digest, cache.generation())
	if !cache.contains(digest) {
		t.Fatal("missing key must be cached")
	}
	ttl, ok := cache.cache.GetTTL(string(digest[:]))
	if !ok || ttl <= 0 || ttl > missingKeyTTL {
		t.Fatalf("TTL = %s, exists = %t", ttl, ok)
	}
	cache.close()
	cache.close()
	if cache.contains(digest) {
		t.Fatal("closed cache retained entry")
	}
	cache.add(digest, cache.generation())
	if cache.contains(digest) {
		t.Fatal("closed cache admitted entry")
	}
}

func TestMissingKeyRistrettoPendingSetCannotSurviveInvalidation(t *testing.T) {
	store := testCredentials(t, nil)
	secret := "issued-key"
	digest := tenancy.KeyHash(secret)
	for range 100 {
		generation := store.missing.generation()
		store.missing.add(digest, generation)
		store.invalidateIssuedKey(secret)
		store.missing.add(digest, generation)
		if store.missing.contains(digest) {
			t.Fatal("invalidated miss was restored")
		}
	}
}

func TestMissingKeyConcurrentLookupCannotRestoreInvalidatedEntry(t *testing.T) {
	store := testCredentials(t, nil)
	secret := "concurrent-key"
	digest := tenancy.KeyHash(secret)
	started := make(chan struct{})
	resume := make(chan struct{})
	done := make(chan struct{})
	go func() {
		generation := store.missing.generation()
		close(started)
		<-resume
		store.missing.add(digest, generation)
		close(done)
	}()
	<-started
	store.invalidateIssuedKey(secret)
	close(resume)
	<-done
	if store.missing.contains(digest) {
		t.Fatal("lookup started before issuance cached a stale miss")
	}
}

func TestCrossReplicaCachedMissIsRevalidated(t *testing.T) {
	payments, mock := mockRepository(t)
	store := testCredentials(t, payments.db)
	store.EnableCrossReplicaMissValidation()
	digest := tenancy.KeyHash("newly-issued-on-another-replica")
	store.missing.add(digest, store.missing.generation())
	if !store.missing.contains(digest) {
		t.Fatal("expected cached miss")
	}
	id, account := uuid.New(), uuid.New()
	mock.ExpectQuery(`SELECT EXISTS`).WithArgs(digest[:]).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	rows := sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "permissions", "account_active", "live_enabled"}).AddRow(id, account, false, "secret", []byte(`[]`), true, false)
	mock.ExpectQuery(`SELECT .* FROM "api_keys" JOIN accounts ON accounts.id = api_keys.account_id WHERE api_keys.key_hash = \$1 LIMIT \$2`).WithArgs(digest[:], 1).WillReturnRows(rows)
	credential, err := store.LookupCredential(context.Background(), digest)
	if err != nil || credential.ID != id {
		t.Fatalf("credential = %#v, err = %v", credential, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCrossReplicaCachedMissChecksExistence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		dbErr error
	}{{"missing", nil}, {"database failure", errors.New("unavailable")}} {
		t.Run(tc.name, func(t *testing.T) {
			payments, mock := mockRepository(t)
			store := testCredentials(t, payments.db)
			store.EnableCrossReplicaMissValidation()
			digest := tenancy.KeyHash("unknown")
			store.missing.add(digest, store.missing.generation())
			q := mock.ExpectQuery(`SELECT EXISTS`).WithArgs(digest[:])
			if tc.dbErr != nil {
				q.WillReturnError(tc.dbErr)
			} else {
				q.WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
			}
			_, err := store.LookupCredential(context.Background(), digest)
			want := tc.dbErr
			if want == nil {
				want = tenancy.ErrInvalidCredential
			}
			if !errors.Is(err, want) {
				t.Fatalf("got %v", err)
			}
			if err = mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
