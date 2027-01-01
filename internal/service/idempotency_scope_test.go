package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type scopedClaims struct{ keys map[string]bool }

func (s *scopedClaims) Acquire(_ context.Context, key string, _ [32]byte, _ uuid.UUID) (idempotency.Outcome, *idempotency.Response, error) {
	if s.keys[key] {
		return idempotency.Replay, &idempotency.Response{Status: 200}, nil
	}
	s.keys[key] = true
	return idempotency.Claimed, nil, nil
}
func (*scopedClaims) Save(context.Context, *idempotency.Claim, idempotency.Response) (bool, error) {
	return true, nil
}
func (*scopedClaims) Release(context.Context, *idempotency.Claim) error { return nil }
func (*scopedClaims) Prune(context.Context) error                       { return nil }

func TestIdempotencyIsScopedByAccountAndMode(t *testing.T) {
	s := NewIdempotency(&scopedClaims{keys: make(map[string]bool)})
	accountA, accountB := uuid.New(), uuid.New()
	ctx := func(account uuid.UUID, live bool) context.Context {
		return tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: account, LiveMode: live}, KeyID: uuid.New()})
	}
	for _, tc := range []struct {
		account uuid.UUID
		live    bool
		want    idempotency.Outcome
	}{
		{accountA, false, idempotency.Claimed}, {accountA, false, idempotency.Replay},
		{accountB, false, idempotency.Claimed}, {accountA, true, idempotency.Claimed},
	} {
		got, _, _, err := s.Acquire(ctx(tc.account, tc.live), "same-key", "POST", "/v1/payments", nil)
		if err != nil || got != tc.want {
			t.Fatalf("scope %s/%v: got %v, %v", tc.account, tc.live, got, err)
		}
	}
	if _, _, _, err := s.Acquire(context.Background(), "key", "POST", "/v1/payments", nil); err == nil {
		t.Fatal("unauthenticated claim accepted")
	}
}

func TestOperatorIdempotencyHasSeparateNamespace(t *testing.T) {
	s := NewIdempotency(&scopedClaims{keys: make(map[string]bool)})
	ctx := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New()})
	operator, _, _, err := s.AcquireOperator(context.Background(), "same", "POST", "/v1/admin/accounts", nil)
	if err != nil || operator != idempotency.Claimed {
		t.Fatalf("operator claim: %v %v", operator, err)
	}
	merchant, _, _, err := s.Acquire(ctx, "same", "POST", "/v1/admin/accounts", nil)
	if err != nil || merchant != idempotency.Claimed {
		t.Fatalf("merchant claim: %v %v", merchant, err)
	}
	replay, _, _, err := s.AcquireOperator(context.Background(), "same", "POST", "/v1/admin/accounts", nil)
	if err != nil || replay != idempotency.Replay {
		t.Fatalf("operator replay: %v %v", replay, err)
	}
	if err := s.Prune(context.Background()); err != nil {
		t.Fatal(err)
	}
}
