package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/gorm"
)

const (
	testPayer     = "0x1111111111111111111111111111111111111111"
	testRecipient = "0x2222222222222222222222222222222222222222"
)

type paymentStore struct {
	mu             sync.Mutex
	payments       map[uuid.UUID]entity.Payment
	keys           map[string]uuid.UUID
	hashes         map[string]uuid.UUID
	createErr      error
	getErr         error
	getErrAfter    int
	getCalls       int
	lookupErr      error
	attachErr      error
	batchErr       error
	setErr         error
	attachAfterErr *entity.Payment
	barrier        bool
	lookups        atomic.Int32
	ready          chan struct{}
}

func newPaymentStore() *paymentStore {
	return &paymentStore{payments: make(map[uuid.UUID]entity.Payment), keys: make(map[string]uuid.UUID), hashes: make(map[string]uuid.UUID)}
}

func (s *paymentStore) Create(_ context.Context, payment *entity.Payment) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.createErr != nil {
		return false, s.createErr
	}
	if id, exists := s.keys[payment.IdempotencyKey]; exists {
		*payment = s.payments[id]
		return false, nil
	}
	s.payments[payment.ID] = *payment
	s.keys[payment.IdempotencyKey] = payment.ID
	return true, nil
}

func (s *paymentStore) Get(_ context.Context, id uuid.UUID) (entity.Payment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		s.getCalls++
		if s.getErrAfter == 0 || s.getCalls >= s.getErrAfter {
			return entity.Payment{}, s.getErr
		}
	}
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
	if s.lookupErr != nil {
		return entity.Payment{}, s.lookupErr
	}
	id, exists := s.keys[key]
	if !exists {
		return entity.Payment{}, gorm.ErrRecordNotFound
	}
	return s.payments[id], nil
}

func (s *paymentStore) AttachTransaction(_ context.Context, id uuid.UUID, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attachErr != nil {
		if s.attachAfterErr != nil {
			s.payments[id] = *s.attachAfterErr
		}
		return s.attachErr
	}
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
	if s.batchErr != nil {
		return nil, s.batchErr
	}
	payments := make([]entity.Payment, 0, len(s.payments))
	for _, payment := range s.payments {
		if payment.Status == entity.PaymentSubmitted || payment.Status == entity.PaymentConfirmed || payment.Status == entity.PaymentFailed || payment.Status == entity.PaymentReorged {
			payments = append(payments, payment)
		}
	}
	return payments, nil
}

func (s *paymentStore) SetChainState(_ context.Context, expected entity.Payment, status, blockHash, _ string, finalized bool, _ *checkpoint.State) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.setErr != nil {
		return false, s.setErr
	}
	payment := s.payments[expected.ID]
	if payment.ReconciliationVersion != expected.ReconciliationVersion || payment.FinalityVerified != expected.FinalityVerified || payment.Status != expected.Status || repositoryValue(payment.ReceiptBlockHash) != repositoryValue(expected.ReceiptBlockHash) || repositoryValue(payment.TransactionHash) != repositoryValue(expected.TransactionHash) {
		return false, nil
	}
	payment.Status = status
	payment.ReconciliationVersion++
	payment.FinalityVerified = finalized
	if blockHash == "" {
		payment.ReceiptBlockHash = nil
	} else {
		payment.ReceiptBlockHash = &blockHash
	}
	s.payments[expected.ID] = payment
	return true, nil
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

func (c *chainClient) Reconcile(context.Context, string, uint64) (string, string, string, *checkpoint.State, error) {
	return c.status, c.blockHash, c.reason, &checkpoint.State{Initialized: true}, c.reconcileErr
}

type delayedChain struct {
	started chan struct{}
	resume  chan struct{}
	status  string
	block   string
	err     error
}

func (*delayedChain) VerifyTransfer(context.Context, string, string, string, string) error {
	return nil
}

func (c *delayedChain) Reconcile(context.Context, string, uint64) (string, string, string, *checkpoint.State, error) {
	close(c.started)
	<-c.resume
	return c.status, c.block, "old observation", &checkpoint.State{Initialized: true}, c.err
}

func TestReconcileDiscardsLateWorkerResults(t *testing.T) {
	for _, tc := range []struct {
		name       string
		startState string
		lateErr    error
		lateStatus string
	}{
		{"late unconfirmed result", entity.PaymentSubmitted, nil, entity.PaymentSubmitted},
		{"late missing receipt", entity.PaymentConfirmed, chain.ErrReceiptNotFound, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newPaymentStore()
			id, hash, block := uuid.New(), "transaction", "block"
			store.payments[id] = entity.Payment{ID: id, Status: tc.startState, TransactionHash: &hash, ReceiptBlockHash: &block}
			slow := &delayedChain{started: make(chan struct{}), resume: make(chan struct{}), status: tc.lateStatus, block: block, err: tc.lateErr}
			lateResult := make(chan error, 1)
			go func() { lateResult <- NewPayments(store, slow, 31337, 2).Reconcile(context.Background()) }()
			<-slow.started
			fast := NewPayments(store, &chainClient{status: entity.PaymentConfirmed, blockHash: block}, 31337, 2)
			if err := fast.Reconcile(context.Background()); err != nil {
				t.Fatalf("newer reconciliation: %v", err)
			}
			close(slow.resume)
			if err := <-lateResult; err != nil {
				t.Fatalf("late reconciliation: %v", err)
			}
			got, err := store.Get(context.Background(), id)
			if err != nil || got.Status != entity.PaymentConfirmed || got.ReconciliationVersion != 1 {
				t.Fatalf("payment after late result = %#v, error = %v", got, err)
			}
		})
	}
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
	updated := store.payments[first.ID]
	updated.Status = entity.PaymentConfirmed
	store.payments[first.ID] = updated
	replay, err = application.Create(context.Background(), input)
	if err != nil || replay.ID != first.ID || replay.Status != entity.PaymentConfirmed {
		t.Fatalf("updated replay = %#v, %v", replay, err)
	}

	input.AmountWei = "2000000000000000"
	if _, err := application.Create(context.Background(), input); !errors.Is(err, ErrIdempotencyKeyReused) {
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

func TestCreateConcurrentDifferentInputsRejectsOneRequest(t *testing.T) {
	store := newPaymentStore()
	store.barrier = true
	store.ready = make(chan struct{})
	application := NewPayments(store, &chainClient{}, 31337, 2)
	results := make(chan error, 2)
	for _, amount := range []string{"100", "200"} {
		go func() {
			_, err := application.Create(context.Background(), CreatePayment{IdempotencyKey: "payment-key-concurrent", Payer: testPayer, Recipient: testRecipient, AmountWei: amount})
			results <- err
		}()
	}
	first, second := <-results, <-results
	firstSucceeded := first == nil && errors.Is(second, ErrConflict)
	secondSucceeded := second == nil && errors.Is(first, ErrConflict)
	if (!firstSucceeded && !secondSucceeded) || store.count() != 1 {
		t.Fatalf("concurrent results = %v, %v; count = %d", first, second, store.count())
	}
}

type ambiguousCommitStore struct{ *paymentStore }

func (s *ambiguousCommitStore) Create(ctx context.Context, payment *entity.Payment) (bool, error) {
	if _, err := s.paymentStore.Create(ctx, payment); err != nil {
		return false, err
	}
	return false, errors.New("commit response lost")
}

func TestCreateRecoversCommittedPaymentAfterAmbiguousError(t *testing.T) {
	store := &ambiguousCommitStore{newPaymentStore()}
	application := NewPayments(store, &chainClient{}, 31337, 2)
	input := CreatePayment{IdempotencyKey: "payment-key-ambiguous", Payer: testPayer, Recipient: testRecipient, AmountWei: "100"}
	first, err := application.Create(context.Background(), input)
	if err != nil {
		t.Fatalf("recover committed payment: %v", err)
	}
	replay, err := application.Create(context.Background(), input)
	if err != nil || first.ID != replay.ID || store.count() != 1 {
		t.Fatalf("first = %#v, replay = %#v, err = %v", first, replay, err)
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
	if _, err := application.Submit(context.Background(), second.ID, txHash); !errors.Is(err, ErrTransactionAlreadyUsed) {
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
	if updated.Status != entity.PaymentConfirmed || !updated.FinalityVerified || updated.ReceiptBlockHash == nil || *updated.ReceiptBlockHash != chain.blockHash {
		t.Fatalf("reconciled payment = %#v, want confirmed with receipt block", updated)
	}
}

func TestReconcilePreservesConfirmedPaymentWhenReceiptIsMissing(t *testing.T) {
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
	if got := store.payments[id]; got.Status != entity.PaymentConfirmed || got.ReceiptBlockHash == nil || *got.ReceiptBlockHash != blockHash {
		t.Fatalf("payment after missing receipt = %#v", got)
	}
}

func TestReconcilePreservesFinalizedPaymentWhenProvidersDisagree(t *testing.T) {
	id, txHash, block := uuid.New(), "transaction", "block"
	store := newPaymentStore()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentConfirmed, TransactionHash: &txHash, ReceiptBlockHash: &block, FinalityVerified: true}
	client := &chainClient{reconcileErr: chain.ErrProviderDisagreement}
	if err := NewPayments(store, client, 31337, 2).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := store.payments[id]
	if got.Status != entity.PaymentConfirmed || !got.FinalityVerified || got.ReceiptBlockHash == nil || *got.ReceiptBlockHash != block {
		t.Fatalf("finalized payment changed: %#v", got)
	}
}

func TestReconcilePreservesStateForUnresolvedReceipts(t *testing.T) {
	for _, tc := range []struct {
		name, initial, status, block string
		err                          error
	}{
		{"missing failed receipt", entity.PaymentFailed, "", "", chain.ErrReceiptNotFound},
		{"unverified confirmed receipt", entity.PaymentConfirmed, "", "", chain.ErrReceiptUncertain},
		{"unverified failed receipt", entity.PaymentFailed, "", "", chain.ErrReceiptUncertain},
		{"unverified submitted receipt", entity.PaymentSubmitted, "", "", chain.ErrReceiptUncertain},
		{"providers disagree", entity.PaymentSubmitted, "", "", chain.ErrProviderDisagreement},
		{"providers disagree on confirmed payment", entity.PaymentConfirmed, "", "", chain.ErrProviderDisagreement},
		{"providers disagree on failed payment", entity.PaymentFailed, "", "", chain.ErrProviderDisagreement},
		{"checkpoint frozen", entity.PaymentSubmitted, "", "", checkpoint.ErrFrozen},
		{"checkpoint head stale", entity.PaymentSubmitted, "", "", checkpoint.ErrStale},
		{"checkpoint concurrently changed", entity.PaymentSubmitted, "", "", checkpoint.ErrConcurrent},
		{"lagging confirmations", entity.PaymentConfirmed, entity.PaymentSubmitted, "block", nil},
		{"contradictory receipt", entity.PaymentFailed, entity.PaymentConfirmed, "block", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, txHash, block := uuid.New(), "transaction", "block"
			store := newPaymentStore()
			store.payments[id] = entity.Payment{ID: id, Status: tc.initial, TransactionHash: &txHash, ReceiptBlockHash: &block}
			client := &chainClient{status: tc.status, blockHash: tc.block, reconcileErr: tc.err}
			if err := NewPayments(store, client, 31337, 2).Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := store.payments[id]
			if got.Status != tc.initial || got.ReceiptBlockHash == nil || *got.ReceiptBlockHash != block || got.ReconciliationVersion != 1 {
				t.Fatalf("unresolved receipt changed payment: %#v", got)
			}
		})
	}
}

func TestReconcileRecoversWhenReceiptReturns(t *testing.T) {
	id, txHash, block := uuid.New(), "transaction", "block"
	store := newPaymentStore()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &txHash}
	client := &chainClient{reconcileErr: chain.ErrReceiptNotFound}
	application := NewPayments(store, client, 31337, 2)
	if err := application.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	client.reconcileErr, client.status, client.blockHash = nil, entity.PaymentConfirmed, block
	if err := application.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := store.payments[id]
	if got.Status != entity.PaymentConfirmed || got.ReceiptBlockHash == nil || *got.ReceiptBlockHash != block {
		t.Fatalf("payment after receipt returned = %#v", got)
	}
}

func TestReconcileVerifiesPreviouslyConfirmedPayment(t *testing.T) {
	id, txHash, block := uuid.New(), "transaction", "block"
	store := newPaymentStore()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentConfirmed, TransactionHash: &txHash, ReceiptBlockHash: &block}
	client := &chainClient{status: entity.PaymentConfirmed, blockHash: block}
	if err := NewPayments(store, client, 31337, 2).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := store.payments[id]; !got.FinalityVerified || got.Status != entity.PaymentConfirmed {
		t.Fatalf("payment not verified: %#v", got)
	}
}

func TestCreateValidationAndStoreErrors(t *testing.T) {
	valid := CreatePayment{IdempotencyKey: "payment-key-05", Payer: testPayer, Recipient: testRecipient, AmountWei: "1"}
	for _, tc := range []struct {
		name  string
		input CreatePayment
		field string
	}{
		{name: "short idempotency key", input: CreatePayment{IdempotencyKey: "short", Payer: testPayer, Recipient: testRecipient, AmountWei: "1"}, field: "Idempotency-Key"},
		{name: "long idempotency key", input: CreatePayment{IdempotencyKey: strings.Repeat("k", 129), Payer: testPayer, Recipient: testRecipient, AmountWei: "1"}, field: "Idempotency-Key"},
		{name: "invalid payer", input: CreatePayment{IdempotencyKey: valid.IdempotencyKey, Payer: "bad", Recipient: testRecipient, AmountWei: "1"}, field: "payerAddress"},
		{name: "invalid recipient", input: CreatePayment{IdempotencyKey: valid.IdempotencyKey, Payer: testPayer, Recipient: "bad", AmountWei: "1"}, field: "recipientAddress"},
		{name: "invalid amount", input: CreatePayment{IdempotencyKey: valid.IdempotencyKey, Payer: testPayer, Recipient: testRecipient, AmountWei: "not-an-integer"}, field: "amountWei"},
		{name: "zero amount", input: CreatePayment{IdempotencyKey: valid.IdempotencyKey, Payer: testPayer, Recipient: testRecipient, AmountWei: "0"}, field: "amountWei"},
		{name: "too many amount digits", input: CreatePayment{IdempotencyKey: valid.IdempotencyKey, Payer: testPayer, Recipient: testRecipient, AmountWei: strings.Repeat("9", 79)}, field: "amountWei"},
		{name: "noncanonical amount", input: CreatePayment{IdempotencyKey: valid.IdempotencyKey, Payer: testPayer, Recipient: testRecipient, AmountWei: "01"}, field: "amountWei"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			application := NewPayments(newPaymentStore(), &chainClient{}, 31337, 2)
			_, err := application.Create(context.Background(), tc.input)
			var fieldError *FieldError
			if !errors.As(err, &fieldError) || fieldError.Field != tc.field || !errors.Is(err, ErrInvalid) {
				t.Fatalf("Create() error = %v, want invalid %s field", err, tc.field)
			}
		})
	}

	store := newPaymentStore()
	store.lookupErr = errors.New("database unavailable")
	if _, err := NewPayments(store, &chainClient{}, 31337, 2).Create(context.Background(), valid); err == nil || !strings.Contains(err.Error(), "find idempotent payment") {
		t.Fatalf("Create() lookup failure = %v", err)
	}
	store = newPaymentStore()
	store.createErr = errors.New("database unavailable")
	if _, err := NewPayments(store, &chainClient{}, 31337, 2).Create(context.Background(), valid); err == nil || !strings.Contains(err.Error(), "create payment intent") {
		t.Fatalf("Create() insert failure = %v", err)
	}
}

func TestGetMapsNotFoundAndDatabaseErrors(t *testing.T) {
	store := newPaymentStore()
	application := NewPayments(store, &chainClient{}, 31337, 2)
	if _, err := application.Get(context.Background(), uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing Get() error = %v, want not found", err)
	}
	store.getErr = errors.New("database unavailable")
	if _, err := application.Get(context.Background(), uuid.New()); err == nil || !strings.Contains(err.Error(), "get payment") {
		t.Fatalf("failed Get() error = %v", err)
	}
}

func newPendingPayment() (*paymentStore, *Payments, uuid.UUID) {
	store := newPaymentStore()
	id := uuid.New()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending, PayerAddress: testPayer, RecipientAddress: testRecipient, AmountWei: "99"}
	return store, NewPayments(store, &chainClient{}, 31337, 2), id
}

func TestSubmitFailureAndIdempotentPaths(t *testing.T) {
	validHash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	_, application, id := newPendingPayment()
	_, err := application.Submit(context.Background(), id, "bad")
	var fieldError *FieldError
	if !errors.As(err, &fieldError) || fieldError.Field != "transactionHash" {
		t.Fatalf("invalid hash error = %v", err)
	}

	_, application, id = newPendingPayment()
	application.chain = &chainClient{verifyErr: chain.ErrTransactionNotFound}
	if _, err := application.Submit(context.Background(), id, validHash); !errors.Is(err, ErrTransactionNotFound) {
		t.Fatalf("not-yet-visible transaction error = %v", err)
	}

	_, application, id = newPendingPayment()
	application.chain = &chainClient{verifyErr: chain.ErrInvalidTransfer}
	if _, err := application.Submit(context.Background(), id, validHash); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched transfer error = %v", err)
	}

	_, application, id = newPendingPayment()
	application.chain = &chainClient{verifyErr: errors.New("RPC unavailable")}
	if _, err := application.Submit(context.Background(), id, validHash); err == nil || !strings.Contains(err.Error(), "verify payment transaction") {
		t.Fatalf("RPC failure error = %v", err)
	}

}

func TestSubmitStorageAndIdempotentPaths(t *testing.T) {
	validHash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	store, application, id := newPendingPayment()
	store.attachErr = gorm.ErrDuplicatedKey
	if _, err := application.Submit(context.Background(), id, validHash); !errors.Is(err, ErrTransactionAlreadyUsed) {
		t.Fatalf("duplicate attach error = %v", err)
	}

	store, application, id = newPendingPayment()
	store.attachErr = errors.New("database unavailable")
	if _, err := application.Submit(context.Background(), id, validHash); err == nil || !strings.Contains(err.Error(), "attach transaction") {
		t.Fatalf("attach storage error = %v", err)
	}
	store.getErr = errors.New("database unavailable")
	store.getErrAfter = 2
	if _, err := application.Submit(context.Background(), id, validHash); err == nil || !strings.Contains(err.Error(), "attach transaction") {
		t.Fatalf("attach and reread error = %v", err)
	}

	store, application, id = newPendingPayment()
	store.attachErr = errors.New("concurrent attach")
	store.attachAfterErr = &entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &validHash}
	if payment, err := application.Submit(context.Background(), id, validHash); err != nil || payment.Status != entity.PaymentSubmitted {
		t.Fatalf("concurrent same transaction attach = %#v, %v", payment, err)
	}

	store, application, id = newPendingPayment()
	store.attachErr = errors.New("concurrent state change")
	store.attachAfterErr = &entity.Payment{ID: id, Status: entity.PaymentConfirmed}
	if _, err := application.Submit(context.Background(), id, validHash); !errors.Is(err, ErrPaymentUnexpectedState) {
		t.Fatalf("concurrent different state attach error = %v", err)
	}

	submittedHash := strings.ToUpper(validHash)
	store, application, id = newPendingPayment()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &submittedHash}
	if payment, err := application.Submit(context.Background(), id, validHash); err != nil || payment.Status != entity.PaymentSubmitted {
		t.Fatalf("idempotent submitted transaction = %#v, %v", payment, err)
	}
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentConfirmed, TransactionHash: &submittedHash}
	if _, err := application.Submit(context.Background(), id, validHash); !errors.Is(err, ErrPaymentUnexpectedState) {
		t.Fatalf("confirmed payment submit error = %v", err)
	}
}

func TestReconcileHandlesEmptyBatchesErrorsAndReorgs(t *testing.T) {
	store := newPaymentStore()
	application := NewPayments(store, &chainClient{}, 31337, 2)
	if err := application.Reconcile(context.Background()); err != nil {
		t.Fatalf("empty reconciliation: %v", err)
	}
	store.batchErr = errors.New("database unavailable")
	if err := application.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "load payments") {
		t.Fatalf("batch error = %v", err)
	}

	store = newPaymentStore()
	application = NewPayments(store, &chainClient{reconcileErr: errors.New("RPC unavailable")}, 31337, 2)
	hash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id := uuid.New()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &hash}
	if err := application.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "reconcile chain receipt") {
		t.Fatalf("RPC reconciliation error = %v", err)
	}

	store.setErr = errors.New("database unavailable")
	if err := application.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "update reconciliation check time") {
		t.Fatalf("RPC touch error = %v", err)
	}

}

func TestReconcileStateChangesAndReorgs(t *testing.T) {
	hash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	id := uuid.New()
	store := newPaymentStore()
	application := NewPayments(store, &chainClient{status: entity.PaymentConfirmed, blockHash: "new-block", reason: "confirmed"}, 31337, 2)
	oldHash := "old-block"
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentConfirmed, TransactionHash: &hash, ReceiptBlockHash: &oldHash}
	if err := application.Reconcile(context.Background()); err != nil || store.payments[id].Status != entity.PaymentConfirmed {
		t.Fatalf("changed receipt block result = %v, payment = %#v", err, store.payments[id])
	}

	store = newPaymentStore()
	application = NewPayments(store, &chainClient{status: entity.PaymentConfirmed, blockHash: "new-block", reason: "confirmed"}, 31337, 2)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &hash}
	store.setErr = errors.New("database unavailable")
	if err := application.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "update reconciled payment state") {
		t.Fatalf("state update error = %v", err)
	}

	store = newPaymentStore()
	application = NewPayments(store, &chainClient{reconcileErr: chain.ErrReceiptNotFound}, 31337, 2)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &hash}
	if err := application.Reconcile(context.Background()); err != nil || store.payments[id].Status != entity.PaymentSubmitted {
		t.Fatalf("missing unconfirmed receipt result = %v, payment = %#v", err, store.payments[id])
	}

	store = newPaymentStore()
	application = NewPayments(store, &chainClient{reconcileErr: chain.ErrReceiptNotFound}, 31337, 2)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentConfirmed, TransactionHash: &hash}
	store.setErr = errors.New("database unavailable")
	if err := application.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "update reconciliation check time") {
		t.Fatalf("removed receipt write error = %v", err)
	}

	store = newPaymentStore()
	application = NewPayments(store, &chainClient{reconcileErr: chain.ErrReceiptNotFound}, 31337, 2)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &hash}
	store.setErr = errors.New("database unavailable")
	if err := application.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "update reconciliation check time") {
		t.Fatalf("missing receipt touch error = %v", err)
	}

	store = newPaymentStore()
	application = NewPayments(store, &chainClient{status: entity.PaymentConfirmed, blockHash: "new-block", reason: "confirmed"}, 31337, 2)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentConfirmed, TransactionHash: &hash, ReceiptBlockHash: &oldHash}
	store.setErr = errors.New("database unavailable")
	if err := application.Reconcile(context.Background()); err == nil || !strings.Contains(err.Error(), "update reconciliation check time") {
		t.Fatalf("changed receipt block write error = %v", err)
	}

	store = newPaymentStore()
	application = NewPayments(store, &chainClient{}, 31337, 2)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted}
	if err := application.Reconcile(context.Background()); err != nil {
		t.Fatalf("submitted payment without hash: %v", err)
	}
}

func TestRepositoryValueHandlesNilAndPresentValues(t *testing.T) {
	if got := repositoryValue(nil); got != "" {
		t.Fatalf("repositoryValue(nil) = %q, want empty string", got)
	}
	value := "0xblock"
	if got := repositoryValue(&value); got != value {
		t.Fatalf("repositoryValue(&value) = %q, want %q", got, value)
	}
}

func TestFieldErrorMethods(t *testing.T) {
	fieldError := &FieldError{Field: "amountWei", Message: "invalid amount"}
	if fieldError.Error() != "invalid amount" || !errors.Is(fieldError, ErrInvalid) {
		t.Fatalf("field error methods returned unexpected values: %v", fieldError)
	}
}
