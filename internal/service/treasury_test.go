package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"github.com/susimsek/decentralized-payment-system-go/internal/treasury"
)

type fakeTreasuryChain struct {
	contract bool
	err      error
}

func (c fakeTreasuryChain) TreasuryIsContract(context.Context, common.Address) (bool, error) {
	return c.contract, c.err
}
func (c fakeTreasuryChain) VerifyTreasury(context.Context, common.Address, string, []byte) (checkpoint.State, error) {
	return checkpoint.State{Initialized: true}, c.err
}

type fakeTreasuryStore struct {
	challenge entity.TreasuryChallenge
	accepted  bool
}

func (s *fakeTreasuryStore) CreateChallenge(_ context.Context, c entity.TreasuryChallenge) (treasury.ChallengeView, error) {
	s.challenge = c
	return treasury.ChallengeView{Message: c.Message, ExpiresAt: c.ExpiresAt}, nil
}
func (s *fakeTreasuryStore) FindChallenge(_ context.Context, _ uint64, message string) (entity.TreasuryChallenge, error) {
	if s.challenge.Message != message {
		return entity.TreasuryChallenge{}, treasury.ErrChallengeInvalid
	}
	return s.challenge, nil
}
func (s *fakeTreasuryStore) AcceptTreasury(_ context.Context, c entity.TreasuryChallenge, _ checkpoint.State) (treasury.View, error) {
	if s.accepted {
		return treasury.View{}, treasury.ErrChallengeInvalid
	}
	s.accepted = true
	return treasury.View{ID: uuid.New(), Address: c.Address}, nil
}
func (*fakeTreasuryStore) GetTreasury(context.Context, uint64, uuid.UUID) (treasury.View, error) {
	return treasury.View{}, nil
}
func (*fakeTreasuryStore) CancelTreasury(context.Context, uint64, uuid.UUID) (treasury.View, error) {
	return treasury.View{}, nil
}

func (*fakeTreasuryStore) ListTreasuries(context.Context, uint64, int, *uuid.UUID, *uuid.UUID, string) (treasury.Page, error) {
	return treasury.Page{Data: []treasury.View{}}, nil
}

func TestTreasuryChallengeBindsAccountAndChain(t *testing.T) {
	account := uuid.New()
	ctx := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: account, LiveMode: true}, KeyID: uuid.New(), Secret: true})
	for _, contract := range []bool{false, true} {
		store := &fakeTreasuryStore{}
		service, err := NewTreasuries(store, fakeTreasuryChain{contract: contract}, 1, "https://api.example")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		service.now = func() time.Time { return now }
		challenge, err := service.Challenge(ctx, 1, "0x1111111111111111111111111111111111111111")
		want := 10 * time.Minute
		if contract {
			want = 24 * time.Hour
		}
		if err != nil || challenge.ExpiresAt.Sub(now) != want || !strings.Contains(challenge.Message, account.String()) || !strings.Contains(challenge.Message, "Chain ID: 1") || !strings.Contains(challenge.Message, "(live)") {
			t.Fatalf("challenge = %#v, %v", challenge, err)
		}
		if _, err := service.Submit(ctx, 1, challenge.Message, "0x01"); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Submit(ctx, 1, challenge.Message, "0x01"); !errors.Is(err, treasury.ErrChallengeInvalid) {
			t.Fatalf("reused challenge = %v", err)
		}
	}
}

func TestTreasuryRejectsUnauthorizedAndMalformedRequests(t *testing.T) {
	store := &fakeTreasuryStore{}
	service, err := NewTreasuries(store, fakeTreasuryChain{}, 1, "https://api.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Challenge(context.Background(), 1, "0x1111111111111111111111111111111111111111"); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatal(err)
	}
	ctx := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New(), Secret: true})
	for _, address := range []string{"invalid", "0x0000000000000000000000000000000000000000"} {
		if _, err := service.Challenge(ctx, 1, address); !errors.Is(err, treasury.ErrChallengeInvalid) {
			t.Fatal(err)
		}
	}
	if _, err := service.Challenge(ctx, 2, "0x1111111111111111111111111111111111111111"); !errors.Is(err, treasury.ErrChallengeInvalid) {
		t.Fatal(err)
	}
	if _, err := service.Submit(ctx, 1, "message", "not-hex"); !errors.Is(err, treasury.ErrProofInvalid) {
		t.Fatal(err)
	}
	if _, err := NewTreasuries(store, fakeTreasuryChain{}, 1, "https://bad.example/path"); err == nil {
		t.Fatal("accepted origin path")
	}
}

func TestTreasuryReadAndListAuthorizationAndValidation(t *testing.T) {
	store := &fakeTreasuryStore{}
	svc, err := NewTreasuries(store, fakeTreasuryChain{}, 1, "https://api.example")
	if err != nil {
		t.Fatal(err)
	}
	reader := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New(), Permissions: map[string]bool{"treasury.read": true}})
	if _, err := svc.Get(reader, uuid.New()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.List(reader, 1, 20, nil, nil, "active"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Cancel(reader, uuid.New()); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("reader cancel: %v", err)
	}
	if _, err := svc.List(context.Background(), 1, 20, nil, nil, ""); !errors.Is(err, tenancy.ErrUnauthenticated) {
		t.Fatalf("anonymous list: %v", err)
	}
	cursor := uuid.New()
	for _, tc := range []struct {
		chain         uint64
		limit         int
		after, before *uuid.UUID
		status        string
	}{
		{2, 20, nil, nil, ""}, {1, 0, nil, nil, ""}, {1, 101, nil, nil, ""}, {1, 20, &cursor, &cursor, ""}, {1, 20, nil, nil, "other"},
	} {
		if _, err := svc.List(reader, tc.chain, tc.limit, tc.after, tc.before, tc.status); !errors.Is(err, treasury.ErrInvalidPage) {
			t.Fatalf("invalid page %#v: %v", tc, err)
		}
	}
}

func TestTreasuryProviderErrorsAndInvalidProof(t *testing.T) {
	ctx := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New(), Secret: true})
	store := &fakeTreasuryStore{}
	svc, err := NewTreasuries(store, fakeTreasuryChain{}, 1, "https://api.example")
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := svc.Challenge(ctx, 1, "0x1111111111111111111111111111111111111111")
	if err != nil {
		t.Fatal(err)
	}
	svc.chain = fakeTreasuryChain{err: chain.ErrInvalidTreasuryProof}
	if _, err := svc.Submit(ctx, 1, challenge.Message, "0x01"); !errors.Is(err, treasury.ErrProofInvalid) {
		t.Fatalf("invalid proof: %v", err)
	}
	svc.chain = fakeTreasuryChain{err: errors.New("provider unavailable")}
	if _, err := svc.Submit(ctx, 1, challenge.Message, "0x01"); err == nil {
		t.Fatal("provider failure accepted")
	}
	if _, err := svc.Challenge(ctx, 1, "0x1111111111111111111111111111111111111111"); err == nil {
		t.Fatal("provider failure accepted")
	}
}
