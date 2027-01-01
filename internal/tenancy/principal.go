// Package tenancy defines the authenticated account and mode of a request.
package tenancy

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

var ErrUnauthenticated = errors.New("authenticated account is required")

type Scope struct {
	AccountID uuid.UUID
	LiveMode  bool
}

type Principal struct {
	Scope       Scope
	KeyID       uuid.UUID
	Secret      bool
	Permissions map[string]bool
}

// Allows grants secret keys all permissions, and restricted write keys the
// corresponding read permission. It never grants key management to a
// restricted key, even if a malformed database row contains that permission.
func (p Principal) Allows(permission string) bool {
	if p.Scope.AccountID == uuid.Nil || p.KeyID == uuid.Nil {
		return false
	}
	if p.Secret {
		return true
	}
	if permission != "payments.read" && permission != "payments.write" && permission != "api_keys.read" && permission != "treasury.read" {
		return false
	}
	if p.Permissions[permission] {
		return true
	}
	const suffix = ".read"
	if len(permission) > len(suffix) && permission[len(permission)-len(suffix):] == suffix {
		return p.Permissions[permission[:len(permission)-len(suffix)]+".write"]
	}
	return false
}

type contextKey struct{}

func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	return context.WithValue(ctx, contextKey{}, principal)
}

func FromContext(ctx context.Context) (Principal, error) {
	principal, ok := ctx.Value(contextKey{}).(Principal)
	if !ok || principal.Scope.AccountID == uuid.Nil || principal.KeyID == uuid.Nil {
		return Principal{}, ErrUnauthenticated
	}
	return principal, nil
}
