package chain

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rpc"
)

type verifiedProvider interface {
	Ready(context.Context) error
	Close()
	VerifyTransfer(context.Context, string, string, string, string) error
	observe(context.Context, string, uint64) (receiptObservation, error)
	finality(context.Context, string) (receiptEvidence, uint64, error)
	finalizedHead(context.Context) (uint64, error)
	blockHash(context.Context, uint64) (common.Hash, error)
}

var ErrProviderDisagreement = errors.New("EVM providers disagree")

// Verified requires both configured providers to agree before advancing payment state.
type Verified struct{ primary, verification verifiedProvider }

func DialVerified(ctx context.Context, primaryURL, verificationURL string, chainID uint64, timeout time.Duration) (*Verified, error) {
	if primaryURL == "" || verificationURL == "" || primaryURL == verificationURL {
		return nil, errors.New("two distinct EVM RPC endpoints are required")
	}
	primary, err := Dial(ctx, primaryURL, chainID, timeout)
	if err != nil {
		return nil, fmt.Errorf("connect primary RPC: %w", err)
	}
	verification, err := Dial(ctx, verificationURL, chainID, timeout)
	if err != nil {
		primary.Close()
		return nil, fmt.Errorf("connect verification RPC: %w", err)
	}
	return &Verified{primary: primary, verification: verification}, nil
}

func (v *Verified) Close() { v.primary.Close(); v.verification.Close() }

func (v *Verified) Ready(ctx context.Context) error {
	if err := v.primary.Ready(ctx); err != nil {
		return err
	}
	if err := v.verification.Ready(ctx); err != nil {
		return err
	}
	first, err := v.primary.finalizedHead(ctx)
	if err != nil {
		return err
	}
	second, err := v.verification.finalizedHead(ctx)
	if err != nil {
		return err
	}
	return v.checkCheckpoint(ctx, min(first, second))
}

func (v *Verified) VerifyTransfer(ctx context.Context, hash, payer, recipient, amount string) error {
	first := v.primary.VerifyTransfer(ctx, hash, payer, recipient, amount)
	second := v.verification.VerifyTransfer(ctx, hash, payer, recipient, amount)
	if first == nil && second == nil {
		return nil
	}
	if errors.Is(first, ErrInvalidTransfer) && errors.Is(second, ErrInvalidTransfer) {
		return first
	}
	if errors.Is(first, ErrTransactionNotFound) && errors.Is(second, ErrTransactionNotFound) {
		return first
	}
	if first != nil && !errors.Is(first, ErrInvalidTransfer) && !errors.Is(first, ErrTransactionNotFound) {
		return first
	}
	if second != nil && !errors.Is(second, ErrInvalidTransfer) && !errors.Is(second, ErrTransactionNotFound) {
		return second
	}
	return ErrProviderDisagreement
}

func (v *Verified) Reconcile(ctx context.Context, hash string, confirmations uint64) (string, string, string, error) {
	observation, err := v.agreeReceipts(ctx, hash, confirmations)
	if err != nil {
		return "", "", "", err
	}
	if observation.status == "submitted" {
		return observation.status, observation.evidence.blockHash.Hex(), observation.reason, nil
	}
	return v.verifyFinality(ctx, hash, observation)
}

func (v *Verified) agreeReceipts(ctx context.Context, hash string, confirmations uint64) (receiptObservation, error) {
	first, firstErr := v.primary.observe(ctx, hash, confirmations)
	second, secondErr := v.verification.observe(ctx, hash, confirmations)
	if errors.Is(firstErr, ErrReceiptNotFound) && secondErr == nil || errors.Is(secondErr, ErrReceiptNotFound) && firstErr == nil {
		return receiptObservation{}, ErrProviderDisagreement
	}
	if firstErr != nil {
		return receiptObservation{}, firstErr
	}
	if secondErr != nil {
		return receiptObservation{}, secondErr
	}
	if first.evidence != second.evidence {
		return receiptObservation{}, ErrProviderDisagreement
	}
	if first.status == "submitted" && first.reason == "awaiting_confirmations" || second.status == "submitted" && second.reason == "awaiting_confirmations" {
		return receiptObservation{evidence: first.evidence, status: "submitted", reason: "awaiting_confirmations"}, nil
	}
	if first.status != second.status || first.reason != second.reason {
		return receiptObservation{}, ErrProviderDisagreement
	}
	return first, nil
}

func (v *Verified) verifyFinality(ctx context.Context, hash string, initial receiptObservation) (string, string, string, error) {
	first, firstFinal, err := v.primary.finality(ctx, hash)
	if err != nil {
		return "", "", "", err
	}
	second, secondFinal, err := v.verification.finality(ctx, hash)
	if err != nil {
		return "", "", "", err
	}
	if first != initial.evidence || second != initial.evidence {
		return "", "", "", ErrProviderDisagreement
	}
	checkpoint := min(firstFinal, secondFinal)
	if err := v.checkCheckpoint(ctx, checkpoint); err != nil {
		return "", "", "", err
	}
	if first.blockNumber > checkpoint {
		return "submitted", first.blockHash.Hex(), "awaiting_finality", nil
	}
	firstInclusion, err := v.primary.blockHash(ctx, first.blockNumber)
	if err != nil {
		return "", "", "", err
	}
	secondInclusion, err := v.verification.blockHash(ctx, first.blockNumber)
	if err != nil {
		return "", "", "", err
	}
	if firstInclusion != first.blockHash || secondInclusion != firstInclusion {
		return "", "", "", ErrProviderDisagreement
	}
	return initial.status, first.blockHash.Hex(), initial.reason, nil
}

func (v *Verified) checkCheckpoint(ctx context.Context, number uint64) error {
	first, err := v.primary.blockHash(ctx, number)
	if err != nil {
		return err
	}
	second, err := v.verification.blockHash(ctx, number)
	if err != nil {
		return err
	}
	if first != second {
		return ErrProviderDisagreement
	}
	return nil
}

func (c *Client) finality(ctx context.Context, txHash string) (receiptEvidence, uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	receipt, err := c.rpc.TransactionReceipt(ctx, common.HexToHash(txHash))
	if err != nil {
		if errors.Is(err, ethereum.NotFound) {
			return receiptEvidence{}, 0, ErrReceiptNotFound
		}
		return receiptEvidence{}, 0, err
	}
	evidence, err := extractReceiptEvidence(receipt, common.HexToHash(txHash))
	if err != nil {
		return receiptEvidence{}, 0, err
	}
	finalized, err := c.finalizedHead(ctx)
	if err != nil {
		return receiptEvidence{}, 0, err
	}
	return evidence, finalized, nil
}

func (c *Client) finalizedHead(ctx context.Context) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	header, err := c.rpc.HeaderByNumber(ctx, big.NewInt(rpc.FinalizedBlockNumber.Int64()))
	if err != nil {
		return 0, fmt.Errorf("read finalized header: %w", err)
	}
	if header == nil || header.Number == nil || !header.Number.IsUint64() {
		return 0, ErrReceiptUncertain
	}
	number := header.Number.Uint64()
	canonical, err := c.blockHash(ctx, number)
	if err != nil {
		return 0, err
	}
	if canonical != header.Hash() {
		return 0, ErrProviderDisagreement
	}
	return number, nil
}

func (c *Client) blockHash(ctx context.Context, number uint64) (common.Hash, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	header, err := c.rpc.HeaderByNumber(ctx, new(big.Int).SetUint64(number))
	if err != nil {
		return common.Hash{}, fmt.Errorf("read finalized checkpoint: %w", err)
	}
	if header == nil || header.Number == nil || !header.Number.IsUint64() || header.Number.Uint64() != number {
		return common.Hash{}, ErrReceiptUncertain
	}
	return header.Hash(), nil
}
