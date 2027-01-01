package chain

import (
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

const originalHash = "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const candidateHash = "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
const payerAddress = "0x1111111111111111111111111111111111111111"
const recipientAddress = "0x2222222222222222222222222222222222222222"

type replacementProvider struct {
	*fakeVerifiedProvider
	originalReceiptErr error
	originalPresent    bool
	originalReappears  bool
	originalCalls      int
	originalOrigin     verifiedOrigin
	candidateOrigin    verifiedOrigin
	originalOriginErr  error
	candidateOriginErr error
}

func newReplacementProvider() *replacementProvider {
	origin := verifiedOrigin{Sender: common.HexToAddress(payerAddress), Nonce: 5}
	return &replacementProvider{fakeVerifiedProvider: validProvider(), originalOrigin: origin, candidateOrigin: origin, originalReceiptErr: ErrReceiptNotFound}
}

func (p *replacementProvider) observe(ctx context.Context, hash string, confirmations uint64) (receiptObservation, error) {
	if hash == originalHash {
		p.originalCalls++
		if !p.originalPresent && (!p.originalReappears || p.originalCalls <= 1) {
			return receiptObservation{}, p.originalReceiptErr
		}
	}
	return p.fakeVerifiedProvider.observe(ctx, hash, confirmations)
}

func (p *replacementProvider) origin(_ context.Context, hash string) (verifiedOrigin, error) {
	if hash == originalHash {
		return p.originalOrigin, p.originalOriginErr
	}
	return p.candidateOrigin, p.candidateOriginErr
}

func replacementVerifier(a, b *replacementProvider) *Verified {
	return &Verified{primary: a, verification: b, checkpoints: &memoryCheckpoints{state: checkpoint.State{ChainID: 31337}}}
}

func TestReplacementRequiresTwoProviderFinalizedProof(t *testing.T) {
	errOffline := errors.New("provider offline")
	for _, tc := range []struct {
		name       string
		setup      func(*replacementProvider, *replacementProvider)
		wantPays   bool
		wantStatus string
		wantErr    error
	}{
		{"successful speedup", func(_, _ *replacementProvider) {}, true, "confirmed", nil},
		{"different successful transaction", func(a, b *replacementProvider) { a.verifyErr, b.verifyErr = ErrInvalidTransfer, ErrInvalidTransfer }, false, "confirmed", nil},
		{"reverted candidate", func(a, b *replacementProvider) {
			a.status, b.status, a.reason, b.reason = "failed", "failed", "receipt_failed", "receipt_failed"
		}, false, "failed", nil},
		{"candidate sender disagreement", func(_, b *replacementProvider) { b.candidateOrigin.Sender = common.Address{} }, false, "", ErrProviderDisagreement},
		{"candidate nonce disagreement", func(_, b *replacementProvider) { b.candidateOrigin.Nonce++ }, false, "", ErrProviderDisagreement},
		{"candidate different nonce", func(a, b *replacementProvider) { a.candidateOrigin.Nonce++; b.candidateOrigin.Nonce++ }, false, "", ErrInvalidTransfer},
		{"candidate different sender", func(a, b *replacementProvider) {
			a.candidateOrigin.Sender = common.Address{}
			b.candidateOrigin.Sender = common.Address{}
		}, false, "", ErrInvalidTransfer},
		{"candidate missing", func(a, _ *replacementProvider) { a.candidateOriginErr = ErrTransactionNotFound }, false, "", ErrTransactionNotFound},
		{"original reappeared", func(a, b *replacementProvider) { a.originalPresent, b.originalPresent = true, true }, false, "", ErrReceiptUncertain},
		{"original reappears after candidate proof", func(a, b *replacementProvider) { a.originalReappears, b.originalReappears = true, true }, false, "", ErrReceiptUncertain},
		{"original one provider", func(a, _ *replacementProvider) { a.originalPresent = true }, false, "", ErrProviderDisagreement},
		{"original read failure", func(a, _ *replacementProvider) { a.originalReceiptErr = errOffline }, false, "", errOffline},
		{"candidate receipt disagreement", func(_, b *replacementProvider) { b.block = "0xdef" }, false, "", ErrProviderDisagreement},
		{"candidate not finalized", func(a, b *replacementProvider) { a.finalNumber, b.finalNumber = 9, 9 }, false, "", ErrReceiptUncertain},
		{"candidate transfer disagreement", func(_, b *replacementProvider) { b.verifyErr = ErrInvalidTransfer }, false, "", ErrProviderDisagreement},
		{"candidate transfer unavailable", func(a, _ *replacementProvider) { a.verifyErr = errOffline }, false, "", errOffline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := newReplacementProvider(), newReplacementProvider()
			tc.setup(a, b)
			evidence, err := replacementVerifier(a, b).VerifyReplacement(context.Background(), ReplacementRequest{Original: originalHash, Candidate: candidateHash, Payer: payerAddress, Recipient: recipientAddress, Amount: "100", Nonce: 5, Confirmations: 2})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			if err == nil && (evidence.Pays != tc.wantPays || evidence.Status != tc.wantStatus || evidence.Anchor == nil || !evidence.Anchor.Initialized) {
				t.Fatalf("evidence = %#v", evidence)
			}
		})
	}
}

func TestOriginalOriginIsIndependentlyAgreed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		setup   func(*replacementProvider, *replacementProvider)
		wantErr error
	}{
		{"valid", func(_, _ *replacementProvider) {}, nil},
		{"original missing", func(a, _ *replacementProvider) { a.originalOriginErr = ErrTransactionNotFound }, ErrTransactionNotFound},
		{"providers disagree", func(_, b *replacementProvider) { b.originalOrigin.Nonce++ }, ErrProviderDisagreement},
		{"wrong payer", func(a, b *replacementProvider) {
			a.originalOrigin.Sender = common.Address{}
			b.originalOrigin.Sender = common.Address{}
		}, ErrInvalidTransfer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := newReplacementProvider(), newReplacementProvider()
			tc.setup(a, b)
			nonce, err := replacementVerifier(a, b).OriginalOrigin(context.Background(), originalHash, payerAddress)
			if !errors.Is(err, tc.wantErr) || err == nil && nonce != 5 {
				t.Fatalf("nonce=%d error=%v", nonce, err)
			}
		})
	}
}

func TestClientOriginChecksSignedTransactionAndAvailability(t *testing.T) {
	recipient := common.HexToAddress(recipientAddress)
	tx, payer := signedTransfer(t, 31337, recipient, 100, nil)
	api := &originRPC{tx: tx}
	client := newOriginTestClient(t, api)
	origin, err := client.origin(context.Background(), tx.Hash().Hex())
	if err != nil || origin.Sender != payer || origin.Nonce != tx.Nonce() {
		t.Fatalf("origin = %#v, %v", origin, err)
	}
	if _, err := client.origin(context.Background(), "bad"); !errors.Is(err, ErrInvalidTransfer) {
		t.Fatalf("invalid hash error = %v", err)
	}
	if _, err := client.origin(context.Background(), candidateHash); !errors.Is(err, ErrInvalidTransfer) {
		t.Fatalf("mismatched returned transaction error = %v", err)
	}
	api.tx = nil
	if _, err := client.origin(context.Background(), tx.Hash().Hex()); !errors.Is(err, ErrTransactionNotFound) {
		t.Fatalf("evicted transaction error = %v", err)
	}
	api.err = errors.New("unavailable")
	if _, err := client.origin(context.Background(), tx.Hash().Hex()); err == nil {
		t.Fatal("unavailable provider accepted")
	}
}
