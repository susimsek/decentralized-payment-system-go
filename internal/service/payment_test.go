package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/gorm"
)

const (
	testPayer     = "0x1111111111111111111111111111111111111111"
	testRecipient = "0x2222222222222222222222222222222222222222"
)

type paymentStore struct {
	mu       sync.Mutex
	payments map[uuid.UUID]entity.Payment
	keys     map[string]uuid.UUID
	hashes   map[string]uuid.UUID
	barrier  bool
	lookups  atomic.Int32
	ready    chan struct{}
}

func newPaymentStore() *paymentStore {
	return &paymentStore{payments: make(map[uuid.UUID]entity.Payment), keys: make(map[string]uuid.UUID), hashes: make(map[string]uuid.UUID)}
}

func (s *paymentStore) Create(_ context.Context, payment *entity.Payment) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.keys[payment.IdempotencyKey]; exists {
		return gorm.ErrDuplicatedKey
	}
	s.payments[payment.ID] = *payment
	s.keys[payment.IdempotencyKey] = payment.ID
	return nil
}

func (s *paymentStore) Get(_ context.Context, id uuid.UUID) (entity.Payment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	payment, exists := s.payments[id]
	if !exists {
		return entity.Payment{}, gorm.ErrRecordNotFound
	}
	return payment, nil
}

func (s *paymentStore) ByIdempotencyKey(_ context.Context, key string) (entity.Payment, error) {
	lookup := s.lookups.Add(1)
	if s.barrier && lookup <= 2 {
		if lookup == 2 {
			close(s.ready)
		}
		<-s.ready
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id, exists := s.keys[key]
	if !exists {
		return entity.Payment{}, gorm.ErrRecordNotFound
	}
	return s.payments[id], nil
}

func (s *paymentStore) AttachTransaction(_ context.Context, id uuid.UUID, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if other, exists := s.hashes[hash]; exists && other != id {
		return gorm.ErrDuplicatedKey
	}
	payment := s.payments[id]
	if payment.Status == entity.PaymentSubmitted && payment.TransactionHash != nil && *payment.TransactionHash == hash {
		return nil
	}
	if payment.Status != entity.PaymentPending {
		return fmt.Errorf("payment cannot accept a transaction while %s", payment.Status)
	}
	payment.Status = entity.PaymentSubmitted
	payment.TransactionHash = &hash
	s.payments[id] = payment
	s.hashes[hash] = id
	return nil
}

func (s *paymentStore) ReconciliationBatch(context.Context, int) ([]entity.Payment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	payments := make([]entity.Payment, 0, len(s.payments))
	for _, payment := range s.payments {
		if payment.Status == entity.PaymentSubmitted || payment.Status == entity.PaymentConfirmed || payment.Status == entity.PaymentFailed || payment.Status == entity.PaymentReorged {
			payments = append(payments, payment)
		}
	}
	return payments, nil
}

func (s *paymentStore) SetChainState(_ context.Context, id uuid.UUID, status, blockHash, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	payment := s.payments[id]
	payment.Status = status
	if blockHash == "" {
		payment.ReceiptBlockHash = nil
	} else {
		payment.ReceiptBlockHash = &blockHash
	}
	s.payments[id] = payment
	return nil
}

func (s *paymentStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.payments)
}

type chainClient struct {
	verifyErr    error
	status       string
	blockHash    string
	reason       string
	reconcileErr error
	verified     bool
}

func (c *chainClient) VerifyTransfer(context.Context, string, string, string, string) error {
	c.verified = true
	return c.verifyErr
}

func (c *chainClient) Reconcile(context.Context, string, uint64) (string, string, string, error) {
	return c.status, c.blockHash, c.reason, c.reconcileErr
}

func TestCreateIsIdempotentAndRejectsChangedInput(t *testing.T) {
	store := newPaymentStore()
	application := NewPayments(store, &chainClient{}, 31337, 2)
	input := CreatePayment{IdempotencyKey: "payment-key-01", Payer: testPayer, Recipient: testRecipient, AmountWei: "1000000000000000"}

	first, err := application.Create(context.Background(), input)
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	replay, err := application.Create(context.Background(), input)
	if err != nil {
		t.Fatalf("replay payment: %v", err)
	}
	if replay.ID != first.ID || store.count() != 1 {
		t.Fatalf("replay = %s, stored payments = %d; want original payment %s and one record", replay.ID, store.count(), first.ID)
	}

	input.AmountWei = "2000000000000000"
	if _, err := application.Create(context.Background(), input); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed replay error = %v, want conflict", err)
	}
}

func TestCreateConcurrentSameKeyReturnsOnePayment(t *testing.T) {
	store := newPaymentStore()
	store.barrier = true
	store.ready = make(chan struct{})
	application := NewPayments(store, &chainClient{}, 31337, 2)
	input := CreatePayment{IdempotencyKey: "payment-key-concurrent", Payer: testPayer, Recipient: testRecipient, AmountWei: "1000000000000000"}
	type result struct {
		payment entity.Payment
		err     error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			payment, err := application.Create(context.Background(), input)
			results <- result{payment: payment, err: err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("concurrent create errors = %v, %v; want both requests to succeed", first.err, second.err)
	}
	if first.payment.ID != second.payment.ID || store.count() != 1 {
		t.Fatalf("concurrent IDs = %s, %s; stored payments = %d, want one shared payment", first.payment.ID, second.payment.ID, store.count())
	}
}

func TestCreateRejectsNonCanonicalAmount(t *testing.T) {
	application := NewPayments(newPaymentStore(), &chainClient{}, 31337, 2)
	_, err := application.Create(context.Background(), CreatePayment{
		IdempotencyKey: "payment-key-02", Payer: testPayer, Recipient: testRecipient, AmountWei: "01",
	})
	var fieldError *FieldError
	if !errors.As(err, &fieldError) || fieldError.Field != "amountWei" {
		t.Fatalf("create error = %v, want amountWei field error", err)
	}
}

func TestSubmitVerifiesTransactionBeforeAttaching(t *testing.T) {
	store := newPaymentStore()
	chain := &chainClient{}
	application := NewPayments(store, chain, 31337, 2)
	payment, err := application.Create(context.Background(), CreatePayment{
		IdempotencyKey: "payment-key-03", Payer: testPayer, Recipient: testRecipient, AmountWei: "99",
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}

	updated, err := application.Submit(context.Background(), payment.ID, "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("submit transaction: %v", err)
	}
	if !chain.verified || updated.Status != entity.PaymentSubmitted || updated.TransactionHash == nil {
		t.Fatalf("transaction was not verified and attached: %#v", updated)
	}
}

func TestSubmitDuplicateTransactionHashReturnsConflict(t *testing.T) {
	store := newPaymentStore()
	application := NewPayments(store, &chainClient{}, 31337, 2)
	input := CreatePayment{Payer: testPayer, Recipient: testRecipient, AmountWei: "99"}
	input.IdempotencyKey = "payment-key-first"
	first, err := application.Create(context.Background(), input)
	if err != nil {
		t.Fatalf("create first payment: %v", err)
	}
	input.IdempotencyKey = "payment-key-second"
	second, err := application.Create(context.Background(), input)
	if err != nil {
		t.Fatalf("create second payment: %v", err)
	}
	txHash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := application.Submit(context.Background(), first.ID, txHash); err != nil {
		t.Fatalf("attach transaction to first payment: %v", err)
	}
	if _, err := application.Submit(context.Background(), second.ID, txHash); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate transaction hash error = %v, want conflict", err)
	}
}

func TestReconcileRecordsConfirmation(t *testing.T) {
	store := newPaymentStore()
	chain := &chainClient{status: entity.PaymentConfirmed, blockHash: "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", reason: "confirmation_policy_met"}
	application := NewPayments(store, chain, 31337, 2)
	payment, err := application.Create(context.Background(), CreatePayment{
		IdempotencyKey: "payment-key-04", Payer: testPayer, Recipient: testRecipient, AmountWei: "99",
	})
	if err != nil {
		t.Fatalf("create payment: %v", err)
	}
	hash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	store.payments[payment.ID] = entity.Payment{ID: payment.ID, Status: entity.PaymentSubmitted, TransactionHash: &hash}
	if err := application.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile payment: %v", err)
	}
	updated := store.payments[payment.ID]
	if updated.Status != entity.PaymentConfirmed || updated.ReceiptBlockHash == nil || *updated.ReceiptBlockHash != chain.blockHash {
		t.Fatalf("reconciled payment = %#v, want confirmed with receipt block", updated)
	}
}

func TestReconcileMovesRemovedConfirmedReceiptToReorged(t *testing.T) {
	store := newPaymentStore()
	chain := &chainClient{reconcileErr: chain.ErrReceiptNotFound}
	application := NewPayments(store, chain, 31337, 2)
	hash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	blockHash := "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	id := uuid.New()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentConfirmed, TransactionHash: &hash, ReceiptBlockHash: &blockHash}

	if err := application.Reconcile(context.Background()); err != nil {
		t.Fatalf("reconcile reorg: %v", err)
	}
	if got := store.payments[id].Status; got != entity.PaymentReorged {
		t.Fatalf("reorged payment status = %s, want reorged", got)
	}
}
