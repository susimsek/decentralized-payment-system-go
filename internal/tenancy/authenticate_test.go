package tenancy

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeCredentials struct {
	credential Credential
	digest     [32]byte
	err        error
	calls      int
}

func (s *fakeCredentials) LookupCredential(_ context.Context, digest [32]byte) (Credential, error) {
	s.calls++
	if digest != s.digest {
		return Credential{}, ErrInvalidCredential
	}
	return s.credential, s.err
}

func TestAuthenticate(t *testing.T) {
	now := time.Now()
	token, err := NewKey(KeyFormat{Kind: RestrictedKey, LiveMode: false})
	if err != nil {
		t.Fatal(err)
	}
	valid := Credential{ID: uuid.New(), AccountID: uuid.New(), Kind: RestrictedKey, AccountActive: true,
		Permissions: map[string]bool{"payments.read": true}}
	cases := []struct {
		name   string
		change func(*Credential)
		want   bool
	}{
		{"valid", func(*Credential) {}, true},
		{"revoked", func(c *Credential) { c.Revoked = true }, false},
		{"inactive account", func(c *Credential) { c.AccountActive = false }, false},
		{"expired", func(c *Credential) { c.ExpiresAt = &now }, false},
		{"other mode", func(c *Credential) { c.LiveMode = true }, false},
		{"other kind", func(c *Credential) { c.Kind = SecretKey }, false},
		{"missing account", func(c *Credential) { c.AccountID = uuid.Nil }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			credential := valid
			tc.change(&credential)
			store := &fakeCredentials{credential: credential, digest: KeyHash(token)}
			principal, err := Authenticate(context.Background(), store, token, func() time.Time { return now })
			if (err == nil) != tc.want {
				t.Fatalf("Authenticate() = %+v, %v", principal, err)
			}
			if tc.want && (principal.Scope.AccountID != valid.AccountID || principal.Scope.LiveMode || principal.Secret || !principal.Allows("payments.read")) {
				t.Fatalf("incorrect principal: %+v", principal)
			}
		})
	}
	store := &fakeCredentials{credential: valid, digest: KeyHash(token)}
	if _, err := Authenticate(context.Background(), store, "invalid", func() time.Time { return now }); !errors.Is(err, ErrInvalidCredential) || store.calls != 0 {
		t.Fatalf("malformed key queried the store: %v", err)
	}
	store.err = errors.New("database unavailable")
	if _, err := Authenticate(context.Background(), store, token, func() time.Time { return now }); !errors.Is(err, store.err) {
		t.Fatalf("database failure lost: %v", err)
	}
}

func TestAuthenticateDistinguishesExpiredCredentials(t *testing.T) {
	now := time.Now()
	token, err := NewKey(KeyFormat{Kind: SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	base := Credential{ID: uuid.New(), AccountID: uuid.New(), Kind: SecretKey, AccountActive: true}
	before, after := now.Add(-time.Second), now.Add(time.Second)
	for _, tc := range []struct {
		name   string
		change func(*Credential)
		want   error
	}{
		{"expired", func(c *Credential) { c.ExpiresAt = &before }, ErrExpiredCredential},
		{"exact expiry", func(c *Credential) { c.ExpiresAt = &now }, ErrExpiredCredential},
		{"still valid", func(c *Credential) { c.ExpiresAt = &after }, nil},
		{"revoked and expired", func(c *Credential) { c.Revoked = true; c.ExpiresAt = &before }, ErrInvalidCredential},
		{"inactive and expired", func(c *Credential) { c.AccountActive = false; c.ExpiresAt = &before }, ErrInvalidCredential},
		{"wrong mode and expired", func(c *Credential) { c.LiveMode = true; c.ExpiresAt = &before }, ErrInvalidCredential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credential := base
			tc.change(&credential)
			store := &fakeCredentials{credential: credential, digest: KeyHash(token)}
			_, err := Authenticate(context.Background(), store, token, func() time.Time { return now })
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

type delayedCredentialLookup struct {
	credential Credential
	onLookup   func()
}

func (s delayedCredentialLookup) LookupCredential(context.Context, [32]byte) (Credential, error) {
	s.onLookup()
	return s.credential, nil
}

func TestAuthenticationChecksExpiryAfterCredentialLookup(t *testing.T) {
	key, err := NewKey(KeyFormat{Kind: SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	expires := now.Add(time.Second)
	lookup := delayedCredentialLookup{
		credential: Credential{ID: uuid.New(), AccountID: uuid.New(), Kind: SecretKey, AccountActive: true, ExpiresAt: &expires},
		onLookup:   func() { now = expires },
	}
	if _, err := Authenticate(context.Background(), lookup, key, func() time.Time { return now }); !errors.Is(err, ErrExpiredCredential) {
		t.Fatalf("credential expired during lookup: %v", err)
	}
}

func TestLiveModeDisabledRequiresOtherwiseValidLiveKey(t *testing.T) {
	now := time.Now()
	liveKey, err := NewKey(KeyFormat{Kind: SecretKey, LiveMode: true})
	if err != nil {
		t.Fatal(err)
	}
	testKey, err := NewKey(KeyFormat{Kind: SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	base := Credential{ID: uuid.New(), AccountID: uuid.New(), Kind: SecretKey, AccountActive: true, LiveMode: true}
	expired := now.Add(-time.Second)
	for _, tc := range []struct {
		name   string
		raw    string
		change func(*Credential)
		want   error
	}{
		{"live disabled", liveKey, func(*Credential) {}, ErrLiveModeDisabled},
		{"live enabled", liveKey, func(c *Credential) { c.LiveEnabled = true }, nil},
		{"expired live disabled", liveKey, func(c *Credential) { c.ExpiresAt = &expired }, ErrExpiredCredential},
		{"revoked live disabled", liveKey, func(c *Credential) { c.Revoked = true }, ErrInvalidCredential},
		{"inactive account", liveKey, func(c *Credential) { c.AccountActive = false }, ErrInvalidCredential},
		{"test mode available", testKey, func(c *Credential) { c.LiveMode = false }, nil},
		{"wrong key mode", testKey, func(*Credential) {}, ErrInvalidCredential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credential := base
			tc.change(&credential)
			store := &fakeCredentials{credential: credential, digest: KeyHash(tc.raw)}
			_, err := Authenticate(context.Background(), store, tc.raw, func() time.Time { return now })
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
