package tenancy

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
)

func TestPrincipalPermissions(t *testing.T) {
	account, key := uuid.New(), uuid.New()
	cases := []struct {
		name       string
		principal  Principal
		permission string
		allowed    bool
	}{
		{"missing identity fails closed", Principal{Secret: true}, "payments.read", false},
		{"secret key", Principal{Scope: Scope{AccountID: account}, KeyID: key, Secret: true}, "api_keys.write", true},
		{"restricted read", Principal{Scope: Scope{AccountID: account}, KeyID: key, Permissions: map[string]bool{"payments.read": true}}, "payments.read", true},
		{"write includes read", Principal{Scope: Scope{AccountID: account}, KeyID: key, Permissions: map[string]bool{"payments.write": true}}, "payments.read", true},
		{"read does not include write", Principal{Scope: Scope{AccountID: account}, KeyID: key, Permissions: map[string]bool{"payments.read": true}}, "payments.write", false},
		{"restricted never manages keys", Principal{Scope: Scope{AccountID: account}, KeyID: key, Permissions: map[string]bool{"api_keys.write": true}}, "api_keys.write", false},
		{"restricted key may read keys", Principal{Scope: Scope{AccountID: account}, KeyID: key, Permissions: map[string]bool{"api_keys.read": true}}, "api_keys.read", true},
		{"restricted key may read treasury", Principal{Scope: Scope{AccountID: account}, KeyID: key, Permissions: map[string]bool{"treasury.read": true}}, "treasury.read", true},
		{"restricted key cannot write treasury", Principal{Scope: Scope{AccountID: account}, KeyID: key, Permissions: map[string]bool{"treasury.write": true}}, "treasury.write", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.principal.Allows(tc.permission); got != tc.allowed {
				t.Fatalf("Allows(%q) = %v", tc.permission, got)
			}
		})
	}
}

func TestPrincipalContext(t *testing.T) {
	if _, err := FromContext(context.Background()); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("missing principal: %v", err)
	}
	principal := Principal{Scope: Scope{AccountID: uuid.New(), LiveMode: false}, KeyID: uuid.New()}
	got, err := FromContext(WithPrincipal(context.Background(), principal))
	if err != nil || got.Scope != principal.Scope || got.KeyID != principal.KeyID {
		t.Fatalf("principal = %+v, %v", got, err)
	}
}
