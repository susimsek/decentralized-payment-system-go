package chain

import (
	"context"
	"errors"
	"fmt"
	"strings"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

// ReplacementEvidence is returned only after independently verified finality.
// Pays is true only when the finalized candidate successfully pays the intent.
type ReplacementEvidence struct {
	Status    string
	BlockHash string
	Pays      bool
	Anchor    *checkpoint.State
}

// ReplacementRequest describes the original transfer and its proposed replacement.
type ReplacementRequest struct {
	Original, Candidate, Payer, Recipient, Amount string
	Nonce, Confirmations                          uint64
}

type verifiedOrigin struct {
	Sender common.Address
	Nonce  uint64
}

// origin reads the signed transaction from the provider on every call. A cache
// of recovered senders must not imply that a transaction is still available.
func (c *Client) origin(ctx context.Context, hash string) (verifiedOrigin, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if !common.IsHexHash(hash) {
		return verifiedOrigin{}, ErrInvalidTransfer
	}
	tx, _, err := c.rpc.TransactionByHash(ctx, common.HexToHash(hash))
	if errors.Is(err, ethereum.NotFound) {
		return verifiedOrigin{}, ErrTransactionNotFound
	}
	if err != nil {
		return verifiedOrigin{}, fmt.Errorf("read transaction origin: %w", err)
	}
	if tx == nil || tx.Hash() != common.HexToHash(hash) || tx.ChainId() == nil || tx.ChainId().Cmp(c.chainID) != 0 {
		return verifiedOrigin{}, ErrInvalidTransfer
	}
	sender, err := c.transactionSender(tx)
	if err != nil {
		return verifiedOrigin{}, fmt.Errorf("recover transaction origin: %w", ErrInvalidTransfer)
	}
	return verifiedOrigin{Sender: sender, Nonce: tx.Nonce()}, nil
}

// VerifyReplacement never infers replacement from nonce advancement or a
// missing receipt alone. The original nonce must have been captured from both
// providers when it was attached. Both must independently verify the candidate.
func (v *Verified) VerifyReplacement(ctx context.Context, request ReplacementRequest) (ReplacementEvidence, error) {
	original, candidate, payer := request.Original, request.Candidate, request.Payer
	nonce, confirmations := request.Nonce, request.Confirmations
	if !common.IsHexHash(original) || !common.IsHexHash(candidate) || strings.EqualFold(original, candidate) || !common.IsHexAddress(payer) {
		return ReplacementEvidence{}, ErrInvalidTransfer
	}
	state, err := v.loadCheckpoint(ctx)
	if err != nil {
		return ReplacementEvidence{}, err
	}
	if state.Frozen {
		return ReplacementEvidence{}, checkpoint.ErrFrozen
	}
	if err := v.requireMissingReceipt(ctx, original, confirmations); err != nil {
		return ReplacementEvidence{}, err
	}
	if err := v.requireCandidateOrigin(ctx, candidate, common.HexToAddress(payer), nonce); err != nil {
		return ReplacementEvidence{}, err
	}
	status, block, _, anchor, err := v.Reconcile(ctx, candidate, confirmations)
	if err != nil {
		return ReplacementEvidence{}, err
	}
	if status != "confirmed" && status != "failed" || anchor == nil || !anchor.Initialized || anchor.Frozen {
		return ReplacementEvidence{}, ErrReceiptUncertain
	}
	// Re-read the original after the candidate proof: a re-included original
	// must be followed, never declared replaced on stale absence evidence.
	if err := v.requireMissingReceipt(ctx, original, confirmations); err != nil {
		return ReplacementEvidence{}, err
	}
	pays := false
	if status == "confirmed" {
		pays, err = v.replacementPays(ctx, request)
		if err != nil {
			return ReplacementEvidence{}, err
		}
	}
	return ReplacementEvidence{Status: status, BlockHash: block, Pays: pays, Anchor: anchor}, nil
}

func (v *Verified) replacementPays(ctx context.Context, request ReplacementRequest) (bool, error) {
	first := v.primary.VerifyTransfer(ctx, request.Candidate, request.Payer, request.Recipient, request.Amount)
	second := v.verification.VerifyTransfer(ctx, request.Candidate, request.Payer, request.Recipient, request.Amount)
	switch {
	case first == nil && second == nil:
		return true, nil
	case errors.Is(first, ErrInvalidTransfer) && errors.Is(second, ErrInvalidTransfer):
		return false, nil
	case first != nil && !errors.Is(first, ErrInvalidTransfer):
		return false, first
	case second != nil && !errors.Is(second, ErrInvalidTransfer):
		return false, second
	default:
		return false, ErrProviderDisagreement
	}
}

func (v *Verified) requireMissingReceipt(ctx context.Context, hash string, confirmations uint64) error {
	_, a := v.primary.observe(ctx, hash, confirmations)
	_, b := v.verification.observe(ctx, hash, confirmations)
	if errors.Is(a, ErrReceiptNotFound) && errors.Is(b, ErrReceiptNotFound) {
		return nil
	}
	if a != nil && !errors.Is(a, ErrReceiptNotFound) {
		return a
	}
	if b != nil && !errors.Is(b, ErrReceiptNotFound) {
		return b
	}
	if a == nil && b == nil {
		return ErrReceiptUncertain
	}
	return ErrProviderDisagreement
}

// OriginalOrigin independently validates the original transaction on both
// providers and returns the nonce for durable storage before it can be evicted.
func (v *Verified) OriginalOrigin(ctx context.Context, original, payer string) (uint64, error) {
	if !common.IsHexHash(original) || !common.IsHexAddress(payer) {
		return 0, ErrInvalidTransfer
	}
	state, err := v.loadCheckpoint(ctx)
	if err != nil {
		return 0, err
	}
	if state.Frozen {
		return 0, checkpoint.ErrFrozen
	}
	a, err := v.primary.origin(ctx, original)
	if err != nil {
		return 0, err
	}
	b, err := v.verification.origin(ctx, original)
	if err != nil {
		return 0, err
	}
	if a != b {
		return 0, ErrProviderDisagreement
	}
	if a.Sender != common.HexToAddress(payer) {
		return 0, ErrInvalidTransfer
	}
	return a.Nonce, nil
}

func (v *Verified) requireCandidateOrigin(ctx context.Context, candidate string, payer common.Address, nonce uint64) error {
	a, err := v.primary.origin(ctx, candidate)
	if err != nil {
		return err
	}
	b, err := v.verification.origin(ctx, candidate)
	if err != nil {
		return err
	}
	if a != b {
		return ErrProviderDisagreement
	}
	if a.Sender != payer || a.Nonce != nonce {
		return ErrInvalidTransfer
	}
	return nil
}
