package chain

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

type memoryCheckpoints struct {
	mu    sync.Mutex
	state checkpoint.State
}

func (s *memoryCheckpoints) Load(context.Context) (checkpoint.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state, nil
}
func (s *memoryCheckpoints) CompareAndSet(_ context.Context, old, next checkpoint.State) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Revision != old.Revision || s.state.Frozen {
		return false, nil
	}
	next.Revision++
	s.state = next
	return true, nil
}

func newVerified(a, b *fakeVerifiedProvider) *Verified {
	return &Verified{primary: a, verification: b, checkpoints: &memoryCheckpoints{state: checkpoint.State{ChainID: 31337}}}
}

type fakeVerifiedProvider struct {
	originValue                                                   verifiedOrigin
	originErr                                                     error
	status, block, reason                                         string
	reconcileErr, verifyErr, readyErr, finalityErr, checkpointErr error
	blockNumber, finalNumber                                      uint64
	checkpoint                                                    common.Hash
	blocks                                                        map[uint64]common.Hash
	finalEvidence                                                 *receiptEvidence
	verified, closed                                              bool
	code, callResult                                              []byte
	codeErr, callErr                                              error
}

func (p *fakeVerifiedProvider) codeAt(context.Context, common.Address, *common.Hash) ([]byte, error) {
	return p.code, p.codeErr
}
func (p *fakeVerifiedProvider) callAt(context.Context, common.Address, []byte, common.Hash) ([]byte, error) {
	return p.callResult, p.callErr
}

func (p *fakeVerifiedProvider) origin(context.Context, string) (verifiedOrigin, error) {
	return p.originValue, p.originErr
}

func (p *fakeVerifiedProvider) Ready(context.Context) error { return p.readyErr }
func (p *fakeVerifiedProvider) Close()                      { p.closed = true }
func (p *fakeVerifiedProvider) VerifyTransfer(context.Context, string, string, string, string) error {
	p.verified = true
	return p.verifyErr
}
func (p *fakeVerifiedProvider) evidence(hash string) receiptEvidence {
	status := uint64(types.ReceiptStatusSuccessful)
	if p.status == "failed" {
		status = types.ReceiptStatusFailed
	}
	return receiptEvidence{transactionHash: common.HexToHash(hash), blockHash: common.HexToHash(p.block), blockNumber: p.blockNumber, status: status}
}
func (p *fakeVerifiedProvider) observe(_ context.Context, hash string, _ uint64) (receiptObservation, error) {
	return receiptObservation{evidence: p.evidence(hash), status: p.status, reason: p.reason}, p.reconcileErr
}
func (p *fakeVerifiedProvider) finality(_ context.Context, hash string) (receiptEvidence, uint64, error) {
	evidence := p.evidence(hash)
	if p.finalEvidence != nil {
		evidence = *p.finalEvidence
	}
	return evidence, p.finalNumber, p.finalityErr
}
func (p *fakeVerifiedProvider) finalizedHead(context.Context) (uint64, error) {
	return p.finalNumber, p.finalityErr
}
func (p *fakeVerifiedProvider) blockHash(_ context.Context, number uint64) (common.Hash, error) {
	if hash, ok := p.blocks[number]; ok {
		return hash, p.checkpointErr
	}
	if number == p.blockNumber && p.checkpointErr == nil {
		return common.HexToHash(p.block), nil
	}
	return p.checkpoint, p.checkpointErr
}

func validProvider() *fakeVerifiedProvider {
	return &fakeVerifiedProvider{status: "confirmed", block: "0xabc", reason: "confirmation_policy_met", blockNumber: 10, finalNumber: 12, checkpoint: common.HexToHash("0x123")}
}

func TestVerifiedReconcileRequiresAgreementAndFinality(t *testing.T) {
	rpcError := errors.New("unavailable")
	for _, tc := range []struct {
		name       string
		configure  func(*fakeVerifiedProvider, *fakeVerifiedProvider)
		wantStatus string
		wantErr    error
	}{
		{"agreed finalized", func(_, _ *fakeVerifiedProvider) {}, "confirmed", nil},
		{"agreed failed receipt", func(a, b *fakeVerifiedProvider) {
			a.status, b.status, a.reason, b.reason = "failed", "failed", "receipt_failed", "receipt_failed"
		}, "failed", nil},
		{"not finalized", func(a, b *fakeVerifiedProvider) { a.finalNumber, b.finalNumber = 9, 9 }, "submitted", nil},
		{"provider status disagreement", func(_, b *fakeVerifiedProvider) { b.status = "failed" }, "", ErrProviderDisagreement},
		{"provider block disagreement", func(_, b *fakeVerifiedProvider) { b.block = "0xdef" }, "", ErrProviderDisagreement},
		{"provider reason disagreement", func(_, b *fakeVerifiedProvider) { b.reason = "other" }, "", ErrProviderDisagreement},
		{"inclusion height disagreement", func(_, b *fakeVerifiedProvider) { b.blockNumber++ }, "", ErrProviderDisagreement},
		{"checkpoint disagreement", func(_, b *fakeVerifiedProvider) { b.checkpoint = common.HexToHash("0x456") }, "", checkpoint.ErrFrozen},
		{"primary unavailable", func(a, _ *fakeVerifiedProvider) { a.reconcileErr = rpcError }, "", rpcError},
		{"verification unavailable", func(_, b *fakeVerifiedProvider) { b.reconcileErr = rpcError }, "", rpcError},
		{"one receipt missing", func(_, b *fakeVerifiedProvider) { b.reconcileErr = ErrReceiptNotFound }, "", ErrProviderDisagreement},
		{"both receipts missing", func(a, b *fakeVerifiedProvider) {
			a.reconcileErr, b.reconcileErr = ErrReceiptNotFound, ErrReceiptNotFound
		}, "", ErrReceiptNotFound},
		{"primary finality unavailable", func(a, _ *fakeVerifiedProvider) { a.finalityErr = rpcError }, "", rpcError},
		{"finality unavailable", func(_, b *fakeVerifiedProvider) { b.finalityErr = rpcError }, "", rpcError},
		{"primary checkpoint unavailable", func(a, _ *fakeVerifiedProvider) { a.checkpointErr = rpcError }, "", rpcError},
		{"checkpoint unavailable", func(_, b *fakeVerifiedProvider) { b.checkpointErr = rpcError }, "", rpcError},
		{"awaiting depth", func(a, b *fakeVerifiedProvider) {
			a.status, b.status, a.reason, b.reason = "submitted", "submitted", "awaiting_confirmations", "awaiting_confirmations"
		}, "submitted", nil},
		{"one head lagging", func(_, b *fakeVerifiedProvider) { b.status, b.reason = "submitted", "awaiting_confirmations" }, "submitted", nil},
		{"lagging head with conflicting receipt status", func(a, b *fakeVerifiedProvider) {
			a.status, a.reason = "submitted", "awaiting_confirmations"
			b.status, b.reason = "failed", "receipt_failed"
		}, "", ErrProviderDisagreement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := validProvider(), validProvider()
			tc.configure(a, b)
			status, _, _, _, err := newVerified(a, b).Reconcile(context.Background(), "hash", 2)
			if status != tc.wantStatus || !errors.Is(err, tc.wantErr) {
				t.Fatalf("Reconcile() = %q, %v; want %q, %v", status, err, tc.wantStatus, tc.wantErr)
			}
		})
	}
}

func TestVerifiedRejectsReceiptChangesDuringFinality(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*receiptEvidence)
	}{
		{"transaction hash", func(e *receiptEvidence) { e.transactionHash = common.HexToHash("0x123") }},
		{"block hash", func(e *receiptEvidence) { e.blockHash = common.HexToHash("0x456") }},
		{"block number", func(e *receiptEvidence) { e.blockNumber++ }},
		{"status", func(e *receiptEvidence) { e.status = types.ReceiptStatusFailed }},
	} {
		for _, provider := range []string{"primary", "verification", "both"} {
			t.Run(tc.name+"/"+provider, func(t *testing.T) {
				assertChangedEvidenceRejected(t, provider, tc.mutate)
			})
		}
	}
}

func assertChangedEvidenceRejected(t *testing.T, provider string, mutate func(*receiptEvidence)) {
	t.Helper()
	a, b := validProvider(), validProvider()
	changed := a.evidence("hash")
	mutate(&changed)
	if provider != "verification" {
		a.finalEvidence = &changed
	}
	if provider != "primary" {
		b.finalEvidence = &changed
	}
	status, _, _, _, err := newVerified(a, b).Reconcile(context.Background(), "hash", 2)
	if status != "" || !errors.Is(err, ErrProviderDisagreement) {
		t.Fatalf("changed evidence: status = %q, error = %v", status, err)
	}
}

func TestVerifiedTransferRejectsDisagreementAndPropagatesErrors(t *testing.T) {
	rpcError := errors.New("provider unavailable")
	for _, tc := range []struct {
		name                string
		first, second, want error
	}{
		{"both invalid", ErrInvalidTransfer, ErrInvalidTransfer, ErrInvalidTransfer},
		{"both missing", ErrTransactionNotFound, ErrTransactionNotFound, ErrTransactionNotFound},
		{"one invalid", nil, ErrInvalidTransfer, ErrProviderDisagreement},
		{"one missing", ErrTransactionNotFound, nil, ErrProviderDisagreement},
		{"first unavailable", rpcError, nil, rpcError},
		{"second unavailable", nil, rpcError, rpcError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := validProvider(), validProvider()
			a.verifyErr, b.verifyErr = tc.first, tc.second
			err := newVerified(a, b).VerifyTransfer(context.Background(), "hash", "payer", "recipient", "1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("VerifyTransfer() = %v; want %v", err, tc.want)
			}
		})
	}
}

func TestVerifiedChecksBothProviders(t *testing.T) {
	a, b := validProvider(), validProvider()
	v := newVerified(a, b)
	if err := v.Ready(context.Background()); err != nil {
		t.Fatalf("Ready() = %v", err)
	}
	if err := v.VerifyTransfer(context.Background(), "hash", "payer", "recipient", "1"); err != nil || !a.verified || !b.verified {
		t.Fatalf("VerifyTransfer() = %v", err)
	}
	b.readyErr = errors.New("verification unavailable")
	if err := v.Ready(context.Background()); !errors.Is(err, b.readyErr) {
		t.Fatalf("Ready() = %v", err)
	}
	v.Close()
	if !a.closed || !b.closed {
		t.Fatal("both providers must be closed")
	}
}

func TestVerifiedReadyFailsClosed(t *testing.T) {
	rpcError := errors.New("unavailable")
	for _, tc := range []struct {
		name      string
		configure func(*fakeVerifiedProvider, *fakeVerifiedProvider)
		want      error
	}{
		{"primary unavailable", func(a, _ *fakeVerifiedProvider) { a.readyErr = rpcError }, rpcError},
		{"finality unavailable", func(_, b *fakeVerifiedProvider) { b.finalityErr = rpcError }, rpcError},
		{"checkpoint mismatch", func(_, b *fakeVerifiedProvider) { b.checkpoint = common.HexToHash("0x456") }, checkpoint.ErrFrozen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := validProvider(), validProvider()
			tc.configure(a, b)
			if err := newVerified(a, b).Ready(context.Background()); !errors.Is(err, tc.want) {
				t.Fatalf("Ready() = %v; want %v", err, tc.want)
			}
		})
	}
}
