package tenancy

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	ErrInvalidCredential        = errors.New("invalid API credential")
	ErrAuthenticationOverloaded = errors.New("authentication capacity exhausted")
	ErrExpiredCredential        = errors.New("expired API credential")
	ErrLiveModeDisabled         = errors.New("live mode is disabled")
)

// Credential contains only non-secret metadata and a one-way key digest.
type Credential struct {
	ID            uuid.UUID
	AccountID     uuid.UUID
	LiveMode      bool
	Kind          KeyKind
	Permissions   map[string]bool
	ExpiresAt     *time.Time
	Revoked       bool
	AccountActive bool
	LiveEnabled   bool
}

type CredentialLookup interface {
	LookupCredential(context.Context, [32]byte) (Credential, error)
}

// Authenticate always derives the scope from a stored credential; callers
// must not accept an account or environment supplied by the client.
func Authenticate(ctx context.Context, lookup CredentialLookup, raw string, now func() time.Time) (Principal, error) {
	format, err := ParseKey(raw)
	if err != nil {
		return Principal{}, ErrInvalidCredential
	}
	key, err := lookup.LookupCredential(ctx, KeyHash(raw))
	if err != nil {
		return Principal{}, err
	}
	if key.ID == uuid.Nil || key.AccountID == uuid.Nil || key.Revoked || !key.AccountActive ||
		key.LiveMode != format.LiveMode || key.Kind != format.Kind {
		return Principal{}, ErrInvalidCredential
	}
	if key.ExpiresAt != nil && !now().Before(*key.ExpiresAt) {
		return Principal{}, ErrExpiredCredential
	}
	if key.LiveMode && !key.LiveEnabled {
		return Principal{}, ErrLiveModeDisabled
	}
	return Principal{Scope: Scope{AccountID: key.AccountID, LiveMode: key.LiveMode}, KeyID: key.ID,
		Secret: key.Kind == SecretKey, Permissions: key.Permissions}, nil
}
