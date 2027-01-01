package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type fakeOperatorStore struct {
	calls  int
	revoke bool
}

func (s *fakeOperatorStore) ProvisionDetailedAccount(_ context.Context, d tenancy.AccountDetails) (entity.Account, []repository.IssuedKey, error) {
	s.calls++
	return entity.Account{Name: d.Name}, nil, nil
}
func (s *fakeOperatorStore) RecoverAccountKeyWithOptions(_ context.Context, _ uuid.UUID, _ bool, _ string, _ string, revoke bool) (repository.IssuedKey, error) {
	s.calls++
	s.revoke = revoke
	return repository.IssuedKey{ID: uuid.New()}, nil
}

func (s *fakeOperatorStore) SetLiveAccess(_ context.Context, account uuid.UUID, enabled bool, _ string) (entity.Account, *repository.IssuedKey, error) {
	s.calls++
	return entity.Account{ID: account, LiveEnabled: enabled}, nil, nil
}

func TestOperatorValidatesOnboardingAndRecovery(t *testing.T) {
	store := &fakeOperatorStore{}
	operator := NewOperator(store)
	details := tenancy.AccountDetails{Name: "Merchant", ContactName: "Owner", ContactEmail: "owner@example.com", ReviewReference: "review-1", ReviewedBy: "reviewer", ReviewedAt: time.Now(), Reason: "onboarding"}
	if account, _, err := operator.CreateAccount(context.Background(), details); err != nil || account.Name != details.Name {
		t.Fatalf("create = %#v, %v", account, err)
	}
	invalid := details
	invalid.ContactEmail = "not-an-email"
	if _, _, err := operator.CreateAccount(context.Background(), invalid); !errors.Is(err, ErrInvalidOperatorRequest) {
		t.Fatalf("email = %v", err)
	}
	if _, err := operator.RecoverKey(context.Background(), uuid.Nil, false, "", "reason", false); !errors.Is(err, ErrInvalidOperatorRequest) {
		t.Fatalf("empty account = %v", err)
	}
	if _, err := operator.RecoverKey(context.Background(), uuid.New(), true, "recovery", "verified", true); err != nil || !store.revoke {
		t.Fatalf("recover = %v", err)
	}
	if store.calls != 2 {
		t.Fatalf("calls = %d", store.calls)
	}
}

func TestOperatorValidatesLiveAccessUpdate(t *testing.T) {
	store := &fakeOperatorStore{}
	operator := NewOperator(store)
	id := uuid.New()
	if account, _, err := operator.SetLiveAccess(context.Background(), id, true, "approved"); err != nil || !account.LiveEnabled || account.ID != id {
		t.Fatalf("update = %#v %v", account, err)
	}
	for _, tc := range []struct {
		id     uuid.UUID
		reason string
	}{{uuid.Nil, "approved"}, {id, " "}} {
		if _, _, err := operator.SetLiveAccess(context.Background(), tc.id, true, tc.reason); !errors.Is(err, ErrInvalidOperatorRequest) {
			t.Fatalf("invalid update: %v", err)
		}
	}
}
