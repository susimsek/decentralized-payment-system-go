package tenancy

import (
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	ErrInvalidPermission = errors.New("invalid API key permissions")
	ErrKeyNotFound       = errors.New("API key not found")
	ErrKeyInactive       = errors.New("API key is revoked or already rotated")
	ErrLastSecretKey     = errors.New("cannot revoke the last active secret key")
	ErrInvalidRotation   = errors.New("invalid key rotation interval")
	ErrInvalidCursor     = errors.New("invalid API key cursor")
)

type KeyPage struct {
	Data    []KeyView `json:"data"`
	HasMore bool      `json:"hasMore"`
}

type KeyView struct {
	ID          uuid.UUID  `json:"id" format:"uuid"`
	Name        string     `json:"name"`
	Type        KeyKind    `json:"type" enum:"secret,restricted"`
	Status      string     `json:"status" enum:"active,expiring,expired,revoked"`
	Livemode    bool       `json:"livemode"`
	Prefix      string     `json:"prefix"`
	LastFour    string     `json:"lastFour"`
	Permissions []string   `json:"permissions"`
	CreatedAt   time.Time  `json:"createdAt" format:"date-time"`
	ExpiresAt   *time.Time `json:"expiresAt,omitempty" format:"date-time"`
	RevokedAt   *time.Time `json:"revokedAt,omitempty" format:"date-time"`
	Secret      string     `json:"secret,omitempty" doc:"Shown only on initial creation or rotation, never on reads or idempotent replay."`
}

func ValidateKeySpec(kind KeyKind, name string, permissions []string) error {
	if len(strings.TrimSpace(name)) > 255 {
		return ErrInvalidPermission
	}
	if kind == SecretKey {
		if len(permissions) != 0 {
			return ErrInvalidPermission
		}
		return nil
	}
	if kind != RestrictedKey {
		return ErrInvalidPermission
	}
	seen := make(map[string]bool, len(permissions))
	for _, permission := range permissions {
		if (permission != "payments.read" && permission != "payments.write" && permission != "api_keys.read" && permission != "treasury.read") || seen[permission] {
			return ErrInvalidPermission
		}
		seen[permission] = true
	}
	return nil
}
