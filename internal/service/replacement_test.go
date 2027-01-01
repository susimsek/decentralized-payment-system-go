package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
)

type replacementFakeStore struct {
	*paymentStore
	candidateErr error
	resolveErr   error
	applied      bool
	pays         bool
	resolved     bool
}

func (s *replacementFakeStore) SetReplacementCandidate(_ context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	if s.candidateErr != nil {
		return entity.Payment{}, s.candidateErr
	}
	p := s.payments[id]
	p.ReplacementHash = &hash
	s.payments[id] = p
	return p, nil
}
func (s *replacementFakeStore) ResolveReplacement(_ context.Context, p entity.Payment, pays bool, _ string, _ checkpoint.State) (bool, error) {
	s.resolved, s.pays = true, pays
	return s.applied, s.resolveErr
}

type replacementFakeChain struct {
	*chainClient
	evidence chain.ReplacementEvidence
	err      error
	calls    int
}

func (c *replacementFakeChain) VerifyReplacement(_ context.Context, _, _, _, _, _ string, _, _ uint64) (chain.ReplacementEvidence, error) {
	c.calls++
	return c.evidence, c.err
}

func TestReplacementWaitsForVerifiedFinality(t *testing.T) {
	for _, tc := range []struct {
		name        string
		evidence    chain.ReplacementEvidence
		verifyErr   error
		wantResolve bool
		pays        bool
	}{
		{"matching finalized", chain.ReplacementEvidence{Pays: true, BlockHash: "block", Anchor: &checkpoint.State{Initialized: true}}, nil, true, true},
		{"different finalized", chain.ReplacementEvidence{Pays: false, BlockHash: "block", Anchor: &checkpoint.State{Initialized: true}}, nil, true, false},
		{"provider disagreement", chain.ReplacementEvidence{}, chain.ErrProviderDisagreement, false, false},
		{"not finalized", chain.ReplacementEvidence{}, chain.ErrReceiptUncertain, false, false},
		{"missing anchor", chain.ReplacementEvidence{}, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := newPaymentStore()
			id := uuid.New()
			original, candidate, nonce := "original", "candidate", "1"
			base.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &original, ReplacementHash: &candidate, TransactionNonce: &nonce}
			store := &replacementFakeStore{paymentStore: base, applied: true}
			client := &replacementFakeChain{chainClient: &chainClient{reconcileErr: chain.ErrReceiptNotFound}, evidence: tc.evidence, err: tc.verifyErr}
			if err := NewPayments(store, client, 31337, 2).Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			if store.resolved != tc.wantResolve || (store.resolved && store.pays != tc.pays) {
				t.Fatalf("resolved=%v pays=%v", store.resolved, store.pays)
			}
		})
	}
}

func TestSuggestReplacementValidationAndErrors(t *testing.T) {
	id, hash := uuid.New(), "0x"+strings.Repeat("a", 64)
	store := &replacementFakeStore{paymentStore: newPaymentStore()}
	store.payments[id] = entity.Payment{ID: id}
	service := NewPayments(store, &chainClient{}, 1, 1)
	if _, err := service.SuggestReplacement(context.Background(), id, "bad"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid: %v", err)
	}
	if p, err := service.SuggestReplacement(context.Background(), id, hash); err != nil || p.ReplacementHash == nil || *p.ReplacementHash != hash {
		t.Fatalf("suggest: %#v %v", p, err)
	}
	store.candidateErr = repository.ErrReplacementConflict
	if _, err := service.SuggestReplacement(context.Background(), id, hash); !errors.Is(err, ErrPaymentUnexpectedState) {
		t.Fatalf("conflict: %v", err)
	}
	store.candidateErr = errors.New("database error")
	if _, err := service.SuggestReplacement(context.Background(), id, hash); err == nil {
		t.Fatal("missing database error")
	}
}

func TestReorgedPaymentDoesNotRegress(t *testing.T) {
	base := newPaymentStore()
	id, hash := uuid.New(), "hash"
	base.payments[id] = entity.Payment{ID: id, Status: entity.PaymentReorged, TransactionHash: &hash}
	client := &chainClient{status: entity.PaymentSubmitted}
	if err := NewPayments(base, client, 1, 1).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	p, _ := base.Get(context.Background(), id)
	if p.Status != entity.PaymentReorged || p.ReconciliationVersion != 0 {
		t.Fatalf("payment: %#v", p)
	}
}

func TestReplacementInvalidStoredNonce(t *testing.T) {
	id := uuid.New()
	hash, candidate, nonce := "h", "c", "bad"
	store := &replacementFakeStore{paymentStore: newPaymentStore()}
	client := &replacementFakeChain{chainClient: &chainClient{}}
	err := NewPayments(store, client, 1, 1).reconcileReplacement(context.Background(), entity.Payment{ID: id, TransactionHash: &hash, ReplacementHash: &candidate, TransactionNonce: &nonce}, time.Now())
	if err == nil || store.resolved {
		t.Fatalf("error=%v resolved=%v", err, store.resolved)
	}
}
