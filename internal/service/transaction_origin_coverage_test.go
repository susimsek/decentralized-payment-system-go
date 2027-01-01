package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

type originTestChain struct {
	*chainClient
	nonce uint64
	err   error
	calls int
}

func (c *originTestChain) OriginalOrigin(_ context.Context, _, _ string) (uint64, error) {
	c.calls++
	return c.nonce, c.err
}

type originTestStore struct {
	*paymentStore
	nonce string
}

func (s *originTestStore) AttachTransactionWithNonce(ctx context.Context, id uuid.UUID, hash, nonce string) error {
	s.nonce = nonce
	return s.AttachTransaction(ctx, id, hash)
}

func TestSubmitPersistsVerifiedOriginForReplacement(t *testing.T) {
	base := newPaymentStore()
	id := uuid.New()
	base.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending, PayerAddress: testPayer, RecipientAddress: testRecipient, AmountWei: "10", ExpiresAt: time.Now().Add(time.Hour)}
	store := &originTestStore{paymentStore: base}
	client := &originTestChain{chainClient: &chainClient{}, nonce: 42}
	hash := "0x" + strings.Repeat("A", 64)
	payment, err := NewPayments(store, client, 1, 1).Submit(context.Background(), id, hash)
	if err != nil {
		t.Fatal(err)
	}
	if payment.Status != entity.PaymentSubmitted || payment.TransactionHash == nil || *payment.TransactionHash != strings.ToLower(hash) || store.nonce != "42" || client.calls != 1 {
		t.Fatalf("payment = %#v nonce = %q origin calls = %d", payment, store.nonce, client.calls)
	}
}

type originFailureCase struct {
	name       string
	withWriter bool
	originErr  error
}

func TestSubmitRejectsUnverifiableTransactionOrigin(t *testing.T) {
	for _, tc := range []originFailureCase{
		{name: "repository does not persist nonce"},
		{name: "providers disagree", withWriter: true, originErr: errors.New("provider disagreement")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertUnverifiableOrigin(t, tc)
		})
	}
}

func assertUnverifiableOrigin(t *testing.T, tc originFailureCase) {
	t.Helper()
	base := newPaymentStore()
	id := uuid.New()
	base.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending, PayerAddress: testPayer, RecipientAddress: testRecipient, AmountWei: "10", ExpiresAt: time.Now().Add(time.Hour)}
	client := &originTestChain{chainClient: &chainClient{}, err: tc.originErr}
	var store PaymentStore = base
	if tc.withWriter {
		store = &originTestStore{paymentStore: base}
	}
	_, err := NewPayments(store, client, 1, 1).Submit(context.Background(), id, "0x"+strings.Repeat("a", 64))
	if err == nil {
		t.Fatal("unverifiable transaction was accepted")
	}
	if tc.originErr != nil {
		var diagnosticErr *diagnostic.Error
		if !errors.Is(err, tc.originErr) || !errors.As(err, &diagnosticErr) || diagnosticErr.Dependency != "evm_rpc" {
			t.Fatalf("origin error = %v", err)
		}
	}
	if got := base.payments[id]; got.Status != entity.PaymentPending || got.TransactionHash != nil {
		t.Fatalf("payment changed after refusal: %#v", got)
	}
}
