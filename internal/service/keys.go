package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type KeyStore interface {
	ListKeys(context.Context, int, *uuid.UUID, *uuid.UUID) (tenancy.KeyPage, error)
	GetKey(context.Context, uuid.UUID) (tenancy.KeyView, error)
	CreateKey(context.Context, tenancy.KeyKind, string, []string) (tenancy.KeyView, error)
	RollKey(context.Context, uuid.UUID, int64) (tenancy.KeyView, error)
	RevokeKey(context.Context, uuid.UUID) error
}

type Keys struct{ store KeyStore }

func NewKeys(store KeyStore) *Keys { return &Keys{store: store} }

func requireKeyAdmin(ctx context.Context) (tenancy.Principal, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil || !p.Secret {
		return tenancy.Principal{}, tenancy.ErrUnauthenticated
	}
	return p, nil
}

func requireKeyReader(ctx context.Context) (tenancy.Principal, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil || !p.Allows("api_keys.read") {
		return tenancy.Principal{}, tenancy.ErrUnauthenticated
	}
	return p, nil
}

func (s *Keys) ListKeys(ctx context.Context, limit int, after, before *uuid.UUID) (tenancy.KeyPage, error) {
	if _, err := requireKeyReader(ctx); err != nil {
		return tenancy.KeyPage{}, err
	}
	if limit < 1 || limit > 100 || (after != nil && before != nil) {
		return tenancy.KeyPage{}, tenancy.ErrInvalidCursor
	}
	return s.store.ListKeys(ctx, limit, after, before)
}

func (s *Keys) GetKey(ctx context.Context, id uuid.UUID) (tenancy.KeyView, error) {
	if _, err := requireKeyReader(ctx); err != nil {
		return tenancy.KeyView{}, err
	}
	return s.store.GetKey(ctx, id)
}

func (s *Keys) CreateKey(ctx context.Context, kind tenancy.KeyKind, name string, permissions []string) (tenancy.KeyView, error) {
	if _, err := requireKeyAdmin(ctx); err != nil {
		return tenancy.KeyView{}, err
	}
	if err := tenancy.ValidateKeySpec(kind, name, permissions); err != nil {
		return tenancy.KeyView{}, err
	}
	return s.store.CreateKey(ctx, kind, name, permissions)
}

func (s *Keys) RollKey(ctx context.Context, id uuid.UUID, seconds int64) (tenancy.KeyView, error) {
	p, err := requireKeyAdmin(ctx)
	if err != nil {
		return tenancy.KeyView{}, err
	}
	if seconds < 0 || seconds > 604800 || (id == p.KeyID && seconds < 3600) {
		return tenancy.KeyView{}, tenancy.ErrInvalidRotation
	}
	return s.store.RollKey(ctx, id, seconds)
}

func (s *Keys) RevokeKey(ctx context.Context, id uuid.UUID) error {
	if _, err := requireKeyAdmin(ctx); err != nil {
		return err
	}
	return s.store.RevokeKey(ctx, id)
}
