package service

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type fakeKeyStore struct{ calls int }

func (s *fakeKeyStore) ListKeys(context.Context, int, *uuid.UUID, *uuid.UUID) (tenancy.KeyPage, error) {
	s.calls++
	return tenancy.KeyPage{}, nil
}
func (s *fakeKeyStore) GetKey(context.Context, uuid.UUID) (tenancy.KeyView, error) {
	s.calls++
	return tenancy.KeyView{}, nil
}
func (s *fakeKeyStore) CreateKey(context.Context, tenancy.KeyKind, string, []string) (tenancy.KeyView, error) {
	s.calls++
	return tenancy.KeyView{}, nil
}
func (s *fakeKeyStore) RollKey(context.Context, uuid.UUID, int64) (tenancy.KeyView, error) {
	s.calls++
	return tenancy.KeyView{}, nil
}
func (s *fakeKeyStore) RevokeKey(context.Context, uuid.UUID) error { s.calls++; return nil }

func TestKeyServiceRequiresAdminAndValidatesOperations(t *testing.T) {
	store := &fakeKeyStore{}
	service := NewKeys(store)
	account, key := uuid.New(), uuid.New()
	restricted := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: account}, KeyID: key})
	admin := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: account}, KeyID: key, Secret: true})
	if _, err := service.ListKeys(restricted, 20, nil, nil); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("restricted list = %v", err)
	}
	if _, err := service.GetKey(restricted, key); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("restricted get = %v", err)
	}
	if _, err := service.CreateKey(restricted, tenancy.SecretKey, "", nil); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("restricted create = %v", err)
	}
	if _, err := service.RollKey(restricted, key, 3600); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("restricted roll = %v", err)
	}
	if err := service.RevokeKey(restricted, key); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("restricted revoke = %v", err)
	}
	if store.calls != 0 {
		t.Fatal("unauthorized request reached repository")
	}
	if _, err := service.ListKeys(admin, 0, nil, nil); !errors.Is(err, tenancy.ErrInvalidCursor) {
		t.Fatalf("invalid page = %v", err)
	}
	if _, err := service.CreateKey(admin, tenancy.RestrictedKey, "", []string{"api_keys.write"}); !errors.Is(err, tenancy.ErrInvalidPermission) {
		t.Fatalf("invalid permission = %v", err)
	}
	if _, err := service.RollKey(admin, key, 0); !errors.Is(err, tenancy.ErrInvalidRotation) {
		t.Fatalf("immediate self roll = %v", err)
	}
	if _, err := service.ListKeys(admin, 20, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := service.GetKey(admin, key); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CreateKey(admin, tenancy.RestrictedKey, "worker", []string{"payments.read"}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.RollKey(admin, key, 3600); err != nil {
		t.Fatal(err)
	}
	if err := service.RevokeKey(admin, key); err != nil {
		t.Fatal(err)
	}
	if store.calls != 5 {
		t.Fatalf("calls = %d", store.calls)
	}
}
