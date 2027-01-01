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
)

type discoveryTestChain struct {
	*chainClient
	anchor     checkpoint.State
	address    common.Address
	depositErr error
	scan       chain.NativeScan
	scanErr    error
	calls      int
}

func (c *discoveryTestChain) DepositAddress(context.Context, chain.ForwarderConfig, common.Address, [32]byte) (common.Address, *checkpoint.State, error) {
	c.calls++
	return c.address, &c.anchor, c.depositErr
}
func (c *discoveryTestChain) ScanNativeBlock(context.Context, uint64, string, string, string, uint64) (chain.NativeScan, error) {
	return c.scan, c.scanErr
}

type discoveryTestStore struct {
	*paymentStore
	pending                      []entity.Payment
	results                      []entity.DiscoveryResult
	deferred                     int
	batchErr, applyErr, deferErr error
}

func (s *discoveryTestStore) SetDiscoveryHint(ctx context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	return s.Get(ctx, id)
}

func (s *discoveryTestStore) DiscoveryBatch(context.Context, int) ([]entity.Payment, error) {
	return s.pending, s.batchErr
}
func (s *discoveryTestStore) ApplyDiscovery(_ context.Context, _ entity.Payment, result entity.DiscoveryResult) (bool, error) {
	s.results = append(s.results, result)
	return true, s.applyErr
}
func (s *discoveryTestStore) DeferDiscovery(context.Context, entity.Payment) error {
	s.deferred++
	return s.deferErr
}

func TestIsolatedPaymentCreationAndReplay(t *testing.T) {
	ctx := context.Background()
	store := &discoveryTestStore{paymentStore: newPaymentStore()}
	client := &discoveryTestChain{chainClient: &chainClient{}, address: common.HexToAddress(testRecipient), anchor: checkpoint.State{ChainID: 31337, Height: 42, Initialized: true}}
	s := NewPayments(store, client, 31337, 2)
	s.SetDiscovery(chain.ForwarderConfig{Factory: common.HexToAddress(testPayer)})
	input := CreatePayment{IdempotencyKey: "creation-1", Payer: testPayer, Recipient: testRecipient, AmountWei: "10"}
	payment, err := s.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if payment.DepositAddress == nil || payment.DepositFactory == nil || payment.DepositSalt == nil || payment.DiscoveryNextBlock == nil || *payment.DiscoveryNextBlock != 43 || payment.DiscoveryAnchor == nil || payment.ExpiresAt.Sub(payment.CreatedAt) != 30*time.Minute {
		t.Fatalf("payment = %#v", payment)
	}
	if _, err := s.Create(ctx, input); err != nil || client.calls != 1 {
		t.Fatalf("replay err %v calls %d", err, client.calls)
	}
	if err := s.SubmitDiscoveryHint(ctx, payment.ID, "0x"+strings.Repeat("a", 64)); err != nil {
		t.Fatalf("manual isolated submit = %v", err)
	}
	if _, err := s.Submit(ctx, payment.ID, "0x"+strings.Repeat("a", 64)); !errors.Is(err, ErrPaymentUnexpectedState) {
		t.Fatalf("direct attachment to discovery payment = %v", err)
	}
}

func TestDiscoveryMatchingAndWindow(t *testing.T) {
	created := time.Unix(1000, 500000000).UTC()
	next := uint64(20)
	address := testRecipient
	payment := entity.Payment{ID: uuid.New(), ChainID: 31337, Status: entity.PaymentPending, DepositAddress: &address, DiscoveryNextBlock: &next, CreatedAt: created, ExpiresAt: created.Add(time.Minute), PayerAddress: testPayer, AmountWei: "10"}
	baseScan := chain.NativeScan{BlockNumber: next, BlockHash: "0x" + strings.Repeat("a", 64), BlockTime: created.Truncate(time.Second), Anchor: checkpoint.State{ChainID: 31337, Height: 21, Initialized: true}, Transfers: []chain.NativeTransfer{{Hash: "0x" + strings.Repeat("b", 64), Sender: testPayer, AmountWei: "10", Nonce: 9, TransactionIndex: 7}}}
	for _, tc := range []struct {
		name  string
		scan  chain.NativeScan
		match bool
	}{
		{"creation second", baseScan, true},
		{"after creation", func() chain.NativeScan { v := baseScan; v.BlockTime = created.Add(time.Second); return v }(), true},
		{"before creation", func() chain.NativeScan {
			v := baseScan
			v.BlockTime = created.Add(-time.Second).Truncate(time.Second)
			return v
		}(), false},
		{"expiry boundary", func() chain.NativeScan { v := baseScan; v.BlockTime = payment.ExpiresAt; return v }(), true},
		{"after expiry", func() chain.NativeScan { v := baseScan; v.BlockTime = payment.ExpiresAt.Add(time.Second); return v }(), false},
		{"wrong payer", func() chain.NativeScan {
			v := baseScan
			v.Transfers = []chain.NativeTransfer{{Hash: baseScan.Transfers[0].Hash, Sender: testRecipient, AmountWei: "10"}}
			return v
		}(), false},
		{"wrong amount", func() chain.NativeScan {
			v := baseScan
			v.Transfers = []chain.NativeTransfer{{Hash: baseScan.Transfers[0].Hash, Sender: testPayer, AmountWei: "11"}}
			return v
		}(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &discoveryTestStore{paymentStore: newPaymentStore(), pending: []entity.Payment{payment}}
			client := &discoveryTestChain{chainClient: &chainClient{}, scan: tc.scan}
			if _, err := NewPayments(store, client, 31337, 2).scanPayment(context.Background(), store, client, payment); err != nil {
				t.Fatal(err)
			}
			if len(store.results) != 1 || (store.results[0].TransactionHash != "") != tc.match {
				t.Fatalf("result %#v", store.results)
			}
			if tc.match && (len(store.results[0].Transfers) != 1 || store.results[0].Transfers[0].TransactionIndex != 7) {
				t.Fatalf("transaction index not preserved: %#v", store.results)
			}
		})
	}
}

func TestDiscoveryRejectsUnverifiedAndRetries(t *testing.T) {
	next := uint64(1)
	address := testRecipient
	payment := entity.Payment{ID: uuid.New(), ChainID: 31337, Status: entity.PaymentPending, DepositAddress: &address, DiscoveryNextBlock: &next, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
	store := &discoveryTestStore{paymentStore: newPaymentStore(), pending: []entity.Payment{payment}}
	client := &discoveryTestChain{chainClient: &chainClient{}, scanErr: errors.New("provider unavailable")}
	s := NewPayments(store, client, 31337, 2)
	if err := s.reconcileDiscovery(context.Background()); err == nil || store.deferred != 1 || len(store.results) != 0 {
		t.Fatalf("retry err=%v deferred=%d results=%v", err, store.deferred, store.results)
	}
	client.scanErr = nil
	client.scan = chain.NativeScan{BlockNumber: 1, BlockHash: "0x" + strings.Repeat("a", 64), BlockTime: time.Now(), Anchor: checkpoint.State{ChainID: 31337, Height: 1, Initialized: true, Frozen: true}}
	if err := s.reconcileDiscovery(context.Background()); err == nil || len(store.results) != 0 {
		t.Fatalf("frozen checkpoint accepted: %v", err)
	}
}

type destinationReplacementChain struct {
	*chainClient
	recipient string
}

func (c *destinationReplacementChain) VerifyReplacement(_ context.Context, _, _, _, recipient, _ string, _, _ uint64) (chain.ReplacementEvidence, error) {
	c.recipient = recipient
	return chain.ReplacementEvidence{Anchor: &checkpoint.State{Initialized: true}, Pays: true}, nil
}

func TestReplacementUsesPaymentDestination(t *testing.T) {
	for _, isolated := range []bool{false, true} {
		store := &replacementFakeStore{paymentStore: newPaymentStore()}
		original, candidate, nonce, deposit := "original", "candidate", "1", "0x3333333333333333333333333333333333333333"
		payment := entity.Payment{ID: uuid.New(), RecipientAddress: testRecipient, TransactionHash: &original, ReplacementHash: &candidate, TransactionNonce: &nonce}
		want := testRecipient
		if isolated {
			payment.DepositAddress = &deposit
			want = deposit
		}
		client := &destinationReplacementChain{chainClient: &chainClient{}}
		if err := NewPayments(store, client, 31337, 2).reconcileReplacement(context.Background(), payment, time.Now()); err != nil {
			t.Fatal(err)
		}
		if client.recipient != want {
			t.Fatalf("recipient = %s, want %s", client.recipient, want)
		}
	}
}

type catchupDiscoveryChain struct{ *discoveryTestChain }

func (c *catchupDiscoveryChain) ScanNativeBlock(_ context.Context, height uint64, _, _, _ string, _ uint64) (chain.NativeScan, error) {
	return chain.NativeScan{BlockNumber: height, BlockHash: "0x" + strings.Repeat("a", 64), BlockTime: time.Unix(1001, 0), Anchor: checkpoint.State{ChainID: 31337, Height: 100, Initialized: true}}, nil
}
func TestDiscoveryPerIntentCatchupIsBounded(t *testing.T) {
	next := uint64(20)
	address := testRecipient
	payment := entity.Payment{ID: uuid.New(), ChainID: 31337, Status: entity.PaymentPending, DepositAddress: &address, DiscoveryNextBlock: &next, CreatedAt: time.Unix(1000, 0), ExpiresAt: time.Unix(2000, 0)}
	store := &discoveryTestStore{paymentStore: newPaymentStore(), pending: []entity.Payment{payment}}
	client := &catchupDiscoveryChain{&discoveryTestChain{chainClient: &chainClient{}}}
	if err := NewPayments(store, client, 31337, 2).reconcileDiscovery(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(store.results) != 10 || store.results[0].Height != 20 || store.results[9].Height != 29 {
		t.Fatalf("catchup results=%#v", store.results)
	}
}

type groupedTestChain struct {
	*discoveryTestChain
	calls          int
	failure        error
	missing        bool
	failingAddress common.Address
}

func (c *groupedTestChain) ScanNativeBlockGroup(_ context.Context, height uint64, targets []chain.NativeTarget, _ uint64) (map[common.Address]chain.NativeScan, error) {
	c.calls++
	if c.failure != nil {
		return nil, c.failure
	}
	for _, target := range targets {
		if c.failingAddress != (common.Address{}) && common.HexToAddress(target.Address) == c.failingAddress {
			return nil, &chain.TargetScanError{Address: c.failingAddress, Err: chain.ErrReceiptUncertain}
		}
	}
	results := make(map[common.Address]chain.NativeScan, len(targets))
	if c.missing {
		return results, nil
	}
	for _, target := range targets {
		results[common.HexToAddress(target.Address)] = chain.NativeScan{BlockNumber: height, BlockHash: "0x" + strings.Repeat("a", 64), BlockTime: time.Unix(1100, 0), Anchor: checkpoint.State{ChainID: 31337, Height: height, Initialized: true}}
	}
	return results, nil
}

func TestGroupedDiscoveryIsolatesOneUncertainReceipt(t *testing.T) {
	height := uint64(10)
	first, second := testPayer, testRecipient
	payments := []entity.Payment{
		{ID: uuid.New(), ChainID: 31337, Status: entity.PaymentPending, DepositAddress: &first, DiscoveryNextBlock: &height, CreatedAt: time.Unix(1000, 0), ExpiresAt: time.Unix(2000, 0)},
		{ID: uuid.New(), ChainID: 31337, Status: entity.PaymentPending, DepositAddress: &second, DiscoveryNextBlock: &height, CreatedAt: time.Unix(1000, 0), ExpiresAt: time.Unix(2000, 0)},
	}
	store := &discoveryTestStore{paymentStore: newPaymentStore(), pending: payments}
	client := &groupedTestChain{discoveryTestChain: &discoveryTestChain{chainClient: &chainClient{}}, failingAddress: common.HexToAddress(first)}
	err := NewPayments(store, client, 31337, 2).reconcileDiscovery(context.Background())
	if !errors.Is(err, chain.ErrReceiptUncertain) || store.deferred != 1 || len(store.results) != 10 || client.calls != 11 {
		t.Fatalf("error=%v deferred=%d results=%d calls=%d", err, store.deferred, len(store.results), client.calls)
	}
}

func TestGroupedDiscoveryDoesNotAdvanceMissingOrInvalidEvidence(t *testing.T) {
	height, address := uint64(10), testPayer
	payment := entity.Payment{ID: uuid.New(), ChainID: 31337, Status: entity.PaymentPending, DepositAddress: &address, DiscoveryNextBlock: &height}
	store := &discoveryTestStore{paymentStore: newPaymentStore(), pending: []entity.Payment{payment}}
	client := &groupedTestChain{discoveryTestChain: &discoveryTestChain{chainClient: &chainClient{}}, missing: true}
	if err := NewPayments(store, client, 31337, 2).reconcileDiscovery(context.Background()); err == nil || len(store.results) != 0 {
		t.Fatalf("missing result: %v", err)
	}
	payment.DepositAddress = nil
	store.pending = []entity.Payment{payment}
	if err := NewPayments(store, client, 31337, 2).reconcileDiscovery(context.Background()); err == nil || len(store.results) != 0 {
		t.Fatalf("invalid payment: %v", err)
	}
	client.missing = false
	payment.DepositAddress = &address
	store.pending = []entity.Payment{payment}
	store.applyErr = errors.New("persistence unavailable")
	if err := NewPayments(store, client, 31337, 2).reconcileDiscovery(context.Background()); err == nil || client.calls != 2 {
		t.Fatalf("persistence error: %v, calls %d", err, client.calls)
	}
}
func TestGroupedDiscoveryFencesEachPaymentAndBoundsCatchup(t *testing.T) {
	height := uint64(10)
	first, second := testPayer, testRecipient
	payments := []entity.Payment{{ID: uuid.New(), ChainID: 31337, Status: entity.PaymentPending, DepositAddress: &first, DiscoveryNextBlock: &height, CreatedAt: time.Unix(1000, 0), ExpiresAt: time.Unix(2000, 0)}, {ID: uuid.New(), ChainID: 31337, Status: entity.PaymentPending, DepositAddress: &second, DiscoveryNextBlock: &height, CreatedAt: time.Unix(1000, 0), ExpiresAt: time.Unix(2000, 0)}}
	store := &discoveryTestStore{paymentStore: newPaymentStore(), pending: payments}
	client := &groupedTestChain{discoveryTestChain: &discoveryTestChain{chainClient: &chainClient{}}}
	if err := NewPayments(store, client, 31337, 2).reconcileDiscovery(context.Background()); err != nil {
		t.Fatal(err)
	}
	if client.calls != 10 || len(store.results) != 20 {
		t.Fatalf("group calls %d results %d", client.calls, len(store.results))
	}
	client.failure = errors.New("rpc failure")
	store.results = nil
	if err := NewPayments(store, client, 31337, 2).reconcileDiscovery(context.Background()); err == nil || store.deferred != 2 || len(store.results) != 0 {
		t.Fatalf("deferred=%d results=%d error=%v", store.deferred, len(store.results), err)
	}
}

func TestDiscoveryHintRejectsInvalidHashAndMissingStore(t *testing.T) {
	address := testRecipient
	payment := entity.Payment{ID: uuid.New(), DepositAddress: &address, Status: entity.PaymentPending}
	store := newPaymentStore()
	store.payments[payment.ID] = payment
	svc := NewPayments(store, &chainClient{}, 31337, 2)
	if err := svc.SubmitDiscoveryHint(context.Background(), payment.ID, "invalid"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid hash: %v", err)
	}
	if err := svc.SubmitDiscoveryHint(context.Background(), payment.ID, "0x"+strings.Repeat("a", 64)); err == nil {
		t.Fatal("missing hint store accepted")
	}
	store.payments[payment.ID] = entity.Payment{ID: payment.ID, Status: entity.PaymentPending}
	if err := svc.SubmitDiscoveryHint(context.Background(), payment.ID, "0x"+strings.Repeat("a", 64)); !errors.Is(err, ErrPaymentUnexpectedState) {
		t.Fatalf("direct payment hint: %v", err)
	}
	if err := svc.SubmitDiscoveryHint(context.Background(), uuid.New(), "0x"+strings.Repeat("a", 64)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing payment hint: %v", err)
	}
}
