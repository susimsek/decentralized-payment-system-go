package chain

import (
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

type fakeVerifiedProvider struct {
	status, block, reason                                         string
	reconcileErr, verifyErr, readyErr, finalityErr, checkpointErr error
	blockNumber, finalNumber                                      uint64
	checkpoint                                                    common.Hash
	verified, closed                                              bool
}

func (p *fakeVerifiedProvider) Ready(context.Context) error { return p.readyErr }
func (p *fakeVerifiedProvider) Close()                      { p.closed = true }
func (p *fakeVerifiedProvider) VerifyTransfer(context.Context, string, string, string, string) error {
	p.verified = true
	return p.verifyErr
}
func (p *fakeVerifiedProvider) Reconcile(context.Context, string, uint64) (string, string, string, error) {
	return p.status, p.block, p.reason, p.reconcileErr
}
func (p *fakeVerifiedProvider) finality(context.Context, string, string) (uint64, uint64, error) {
	return p.blockNumber, p.finalNumber, p.finalityErr
}
func (p *fakeVerifiedProvider) finalizedHead(context.Context) (uint64, error) {
	return p.finalNumber, p.finalityErr
}
func (p *fakeVerifiedProvider) blockHash(_ context.Context, number uint64) (common.Hash, error) {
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
		{"not finalized", func(a, b *fakeVerifiedProvider) { a.finalNumber, b.finalNumber = 9, 9 }, "submitted", nil},
		{"provider status disagreement", func(_, b *fakeVerifiedProvider) { b.status = "failed" }, "", ErrProviderDisagreement},
		{"provider block disagreement", func(_, b *fakeVerifiedProvider) { b.block = "0xdef" }, "", ErrProviderDisagreement},
		{"provider reason disagreement", func(_, b *fakeVerifiedProvider) { b.reason = "other" }, "", ErrProviderDisagreement},
		{"inclusion height disagreement", func(_, b *fakeVerifiedProvider) { b.blockNumber++ }, "", ErrProviderDisagreement},
		{"checkpoint disagreement", func(_, b *fakeVerifiedProvider) { b.checkpoint = common.HexToHash("0x456") }, "", ErrProviderDisagreement},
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := validProvider(), validProvider()
			tc.configure(a, b)
			status, _, _, err := (&Verified{primary: a, verification: b}).Reconcile(context.Background(), "hash", 2)
			if status != tc.wantStatus || !errors.Is(err, tc.wantErr) {
				t.Fatalf("Reconcile() = %q, %v; want %q, %v", status, err, tc.wantStatus, tc.wantErr)
			}
		})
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
			err := (&Verified{primary: a, verification: b}).VerifyTransfer(context.Background(), "hash", "payer", "recipient", "1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("VerifyTransfer() = %v; want %v", err, tc.want)
			}
		})
	}
}

func TestVerifiedChecksBothProviders(t *testing.T) {
	a, b := validProvider(), validProvider()
	v := &Verified{primary: a, verification: b}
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
		{"checkpoint mismatch", func(_, b *fakeVerifiedProvider) { b.checkpoint = common.HexToHash("0x456") }, ErrProviderDisagreement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := validProvider(), validProvider()
			tc.configure(a, b)
			if err := (&Verified{primary: a, verification: b}).Ready(context.Background()); !errors.Is(err, tc.want) {
				t.Fatalf("Ready() = %v; want %v", err, tc.want)
			}
		})
	}
}
