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

func TestLookupCredential(t *testing.T) {
	id, account := uuid.New(), uuid.New()
	digest := tenancy.KeyHash("opaque key")
	for _, tc := range []struct {
		name        string
		rows        *sqlmock.Rows
		wantErr     error
		active      bool
		liveEnabled bool
	}{
		{"test mode remains enabled", sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "permissions", "account_active", "live_enabled"}).AddRow(id, account, false, "restricted", []byte(`["payments.read"]`), true, false), nil, true, false},
		{"live disabled", sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "permissions", "account_active", "live_enabled"}).AddRow(id, account, true, "restricted", []byte(`["payments.read"]`), true, false), nil, true, false},
		{"not found", sqlmock.NewRows([]string{"id"}), tenancy.ErrInvalidCredential, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, mock := mockRepository(t)
			mock.ExpectQuery(`SELECT .* FROM "api_keys" JOIN accounts ON accounts.id = api_keys.account_id WHERE api_keys.key_hash = \$1 LIMIT \$2`).WithArgs(digest[:], 1).WillReturnRows(tc.rows)
			key, err := testCredentials(t, payments.db).LookupCredential(context.Background(), digest)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("LookupCredential() error = %v", err)
			}
			if err == nil && (key.ID != id || key.AccountID != account || key.AccountActive != tc.active || key.LiveEnabled != tc.liveEnabled || !key.Permissions["payments.read"]) {
				t.Fatalf("unexpected credential: %+v", key)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAuthenticateUsesStoredKeyAndRejectsUnknown(t *testing.T) {
	raw, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.RestrictedKey})
	if err != nil {
		t.Fatal(err)
	}
	id, account := uuid.New(), uuid.New()
	digest := tenancy.KeyHash(raw)
	payments, mock := mockRepository(t)
	query := `SELECT .* FROM "api_keys" JOIN accounts ON accounts.id = api_keys.account_id WHERE api_keys.key_hash = \$1 LIMIT \$2`
	mock.ExpectQuery(query).WithArgs(digest[:], 1).WillReturnRows(sqlmock.NewRows([]string{"id", "account_id", "livemode", "kind", "permissions", "account_active", "live_enabled"}).AddRow(id, account, false, "restricted", []byte(`["payments.read"]`), true, false))
	principal, err := testCredentials(t, payments.db).Authenticate(context.Background(), raw)
	if err != nil || principal.Scope.AccountID != account || !principal.Allows("payments.read") {
		t.Fatalf("Authenticate = %#v, %v", principal, err)
	}
	mock.ExpectQuery(query).WithArgs(digest[:], 1).WillReturnRows(sqlmock.NewRows([]string{"id"}))
	if _, err := testCredentials(t, payments.db).Authenticate(context.Background(), raw); !errors.Is(err, tenancy.ErrInvalidCredential) {
		t.Fatalf("unknown key = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestAuthenticationSlotBoundTimeoutAndCancellation(t *testing.T) {
	credentials := testCredentials(t, nil, 4)
	if cap(credentials.authSlots) != 2 {
		t.Fatalf("slot count = %d", cap(credentials.authSlots))
	}
	for range 2 {
		if err := credentials.acquireAuthSlot(context.Background(), time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if err := credentials.acquireAuthSlot(context.Background(), time.Millisecond); !errors.Is(err, tenancy.ErrAuthenticationOverloaded) {
		t.Fatalf("full gate = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := credentials.acquireAuthSlot(ctx, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled = %v", err)
	}
	<-credentials.authSlots
	if err := credentials.acquireAuthSlot(context.Background(), time.Second); err != nil {
		t.Fatalf("released slot = %v", err)
	}
	<-credentials.authSlots
	<-credentials.authSlots
	if cap(testCredentials(t, nil, 1).authSlots) != 1 {
		t.Fatal("minimum must be one slot")
	}
}

func TestAuthenticateOnlyValidFormatUsesSlotAndReleasesOnError(t *testing.T) {
	payments, mock := mockRepository(t)
	credentials := testCredentials(t, payments.db, 1)
	credentials.authSlots <- struct{}{}
	if _, err := credentials.Authenticate(context.Background(), "invalid"); !errors.Is(err, tenancy.ErrInvalidCredential) {
		t.Fatalf("malformed = %v", err)
	}
	key, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := credentials.Authenticate(context.Background(), key); !errors.Is(err, tenancy.ErrAuthenticationOverloaded) {
		t.Fatalf("full gate = %v", err)
	}
	<-credentials.authSlots
	digest := tenancy.KeyHash(key)
	query := `SELECT .* FROM "api_keys" JOIN accounts ON accounts.id = api_keys.account_id WHERE api_keys.key_hash = \$1 LIMIT \$2`
	mock.ExpectQuery(query).WithArgs(digest[:], 1).WillReturnError(errors.New("database error"))
	if _, err := credentials.Authenticate(context.Background(), key); err == nil || errors.Is(err, tenancy.ErrAuthenticationOverloaded) {
		t.Fatalf("database failure = %v", err)
	}
	if len(credentials.authSlots) != 0 {
		t.Fatal("slot leaked after database error")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialRejectsMalformedPermissionsAndCanceledContext(t *testing.T) {
	payments, mock := mockRepository(t)
	store := testCredentials(t, payments.db)
	digest := tenancy.KeyHash("stored credential")
	id, account := uuid.New(), uuid.New()
	rows := sqlmock.NewRows([]string{"id", "account_id", "kind", "permissions", "account_active"}).AddRow(id, account, "restricted", []byte(`not-json`), true)
	mock.ExpectQuery(`SELECT .* FROM "api_keys" JOIN accounts ON accounts.id = api_keys.account_id WHERE api_keys.key_hash = \$1 LIMIT \$2`).WithArgs(digest[:], 1).WillReturnRows(rows)
	if _, err := store.LookupCredential(context.Background(), digest); err == nil {
		t.Fatal("malformed permissions accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.LookupCredential(ctx, digest); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup = %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestWaitingAuthenticationSlotRespondsToCancellation(t *testing.T) {
	store := testCredentials(t, nil, 1)
	store.authSlots <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	go func() { finished <- store.acquireAuthSlot(ctx, time.Second) }()
	cancel()
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting slot = %v", err)
	}
	<-store.authSlots
}
