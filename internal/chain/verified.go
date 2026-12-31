package chain

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/rpc"
)

type verifiedProvider interface {
	Ready(context.Context) error
	Close()
	VerifyTransfer(context.Context, string, string, string, string) error
	Reconcile(context.Context, string, uint64) (string, string, string, error)
	finality(context.Context, string, string) (uint64, uint64, error)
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
	status, block, reason, err := v.agreeReceipts(ctx, hash, confirmations)
	if err != nil || status == "submitted" {
		return status, block, reason, err
	}
	return v.verifyFinality(ctx, hash, status, block, reason)
}

func (v *Verified) agreeReceipts(ctx context.Context, hash string, confirmations uint64) (string, string, string, error) {
	status, block, reason, firstErr := v.primary.Reconcile(ctx, hash, confirmations)
	otherStatus, otherBlock, otherReason, secondErr := v.verification.Reconcile(ctx, hash, confirmations)
	if errors.Is(firstErr, ErrReceiptNotFound) && secondErr == nil || errors.Is(secondErr, ErrReceiptNotFound) && firstErr == nil {
		return "", "", "", ErrProviderDisagreement
	}
	if firstErr != nil {
		return "", "", "", firstErr
	}
	if secondErr != nil {
		return "", "", "", secondErr
	}
	if block == otherBlock && (status == "submitted" && reason == "awaiting_confirmations" || otherStatus == "submitted" && otherReason == "awaiting_confirmations") {
		return "submitted", block, "awaiting_confirmations", nil
	}
	if status != otherStatus || block != otherBlock || reason != otherReason {
		return "", "", "", ErrProviderDisagreement
	}
	return status, block, reason, nil
}

func (v *Verified) verifyFinality(ctx context.Context, hash, status, block, reason string) (string, string, string, error) {
	firstBlock, firstFinal, err := v.primary.finality(ctx, hash, block)
	if err != nil {
		return "", "", "", err
	}
	secondBlock, secondFinal, err := v.verification.finality(ctx, hash, block)
	if err != nil {
		return "", "", "", err
	}
	if firstBlock != secondBlock {
		return "", "", "", ErrProviderDisagreement
	}
	checkpoint := min(firstFinal, secondFinal)
	if err := v.checkCheckpoint(ctx, checkpoint); err != nil {
		return "", "", "", err
	}
	if firstBlock > checkpoint {
		return "submitted", block, "awaiting_finality", nil
	}
	firstInclusion, err := v.primary.blockHash(ctx, firstBlock)
	if err != nil {
		return "", "", "", err
	}
	secondInclusion, err := v.verification.blockHash(ctx, firstBlock)
	if err != nil {
		return "", "", "", err
	}
	if firstInclusion != common.HexToHash(block) || secondInclusion != firstInclusion {
		return "", "", "", ErrProviderDisagreement
	}
	return status, block, reason, nil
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

func (c *Client) finality(ctx context.Context, txHash, expectedBlock string) (uint64, uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	receipt, err := c.rpc.TransactionReceipt(ctx, common.HexToHash(txHash))
	if err != nil {
		return 0, 0, err
	}
	if receipt == nil || receipt.BlockNumber == nil || receipt.BlockHash.Hex() != expectedBlock || receipt.TxHash != common.HexToHash(txHash) {
		return 0, 0, ErrReceiptUncertain
	}
	finalized, err := c.finalizedHead(ctx)
	if err != nil {
		return 0, 0, err
	}
	if !receipt.BlockNumber.IsUint64() {
		return 0, 0, ErrReceiptUncertain
	}
	return receipt.BlockNumber.Uint64(), finalized, nil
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
