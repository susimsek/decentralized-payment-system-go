package chain

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
)

var (
	ErrReceiptNotFound     = errors.New("transaction receipt not found")
	ErrReceiptUncertain    = errors.New("receipt canonicality could not be established")
	ErrTransactionNotFound = errors.New("transaction not found")
	ErrInvalidTransfer     = errors.New("transaction does not match payment")
)

type Client struct {
	rpc     *ethclient.Client
	chainID *big.Int
	timeout time.Duration
	origins *originCache
}

func Dial(ctx context.Context, endpoint string, chainID uint64, timeout time.Duration) (*Client, error) {
	rpc, err := ethclient.DialContext(ctx, endpoint)
	if err != nil {
		return nil, fmt.Errorf("connect to EVM RPC: %w", err)
	}
	actual, err := rpc.ChainID(ctx)
	if err != nil {
		rpc.Close()
		return nil, fmt.Errorf("read EVM chain ID: %w", err)
	}
	wanted := new(big.Int).SetUint64(chainID)
	if actual.Cmp(wanted) != 0 {
		rpc.Close()
		return nil, fmt.Errorf("EVM chain ID mismatch: configured %s, RPC reports %s", wanted, actual)
	}
	origins, err := newOriginCache()
	if err != nil {
		rpc.Close()
		return nil, err
	}
	return &Client{rpc: rpc, chainID: wanted, timeout: timeout, origins: origins}, nil
}

func (c *Client) Close() {
	if c.origins != nil {
		c.origins.entries.Close()
	}
	c.rpc.Close()
}

func (c *Client) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	_, err := c.rpc.BlockNumber(ctx)
	return err
}

func (c *Client) VerifyTransfer(ctx context.Context, txHash, payer, recipient, amount string) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	tx, _, err := c.rpc.TransactionByHash(ctx, common.HexToHash(txHash))
	if err != nil {
		if errors.Is(err, ethereum.NotFound) {
			return ErrTransactionNotFound
		}
		return fmt.Errorf("read transaction: %w", err)
	}
	if tx.Hash() != common.HexToHash(txHash) {
		return fmt.Errorf("transaction hash does not match requested hash: %w", ErrInvalidTransfer)
	}
	if tx.ChainId() == nil || tx.ChainId().Cmp(c.chainID) != 0 {
		return fmt.Errorf("transaction is for a different chain: %w", ErrInvalidTransfer)
	}
	to := tx.To()
	if to == nil || *to != common.HexToAddress(recipient) {
		return fmt.Errorf("transaction recipient does not match payment: %w", ErrInvalidTransfer)
	}
	if tx.Value().String() != amount {
		return fmt.Errorf("transaction amount does not match payment: %w", ErrInvalidTransfer)
	}
	from, err := c.transactionSender(tx)
	if err != nil {
		return fmt.Errorf("recover transaction sender: %w: %w", err, ErrInvalidTransfer)
	}
	if from != common.HexToAddress(payer) {
		return fmt.Errorf("transaction sender does not match payment: %w", ErrInvalidTransfer)
	}
	if len(tx.Data()) != 0 {
		return fmt.Errorf("contract calls are not supported for native-asset payments: %w", ErrInvalidTransfer)
	}
	return nil
}

type receiptEvidence struct {
	transactionHash common.Hash
	blockHash       common.Hash
	blockNumber     uint64
	status          uint64
}

type receiptObservation struct {
	evidence receiptEvidence
	status   string
	reason   string
}

func extractReceiptEvidence(receipt *types.Receipt, expectedHash common.Hash) (receiptEvidence, error) {
	if receipt == nil || receipt.BlockNumber == nil || !receipt.BlockNumber.IsUint64() || receipt.TxHash != expectedHash ||
		(receipt.Status != types.ReceiptStatusSuccessful && receipt.Status != types.ReceiptStatusFailed) {
		return receiptEvidence{}, ErrReceiptUncertain
	}
	return receiptEvidence{transactionHash: receipt.TxHash, blockHash: receipt.BlockHash, blockNumber: receipt.BlockNumber.Uint64(), status: receipt.Status}, nil
}

func (c *Client) observe(ctx context.Context, txHash string, confirmations uint64) (receiptObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	hash := common.HexToHash(txHash)
	receipt, err := c.rpc.TransactionReceipt(ctx, hash)
	if err != nil {
		if errors.Is(err, ethereum.NotFound) {
			return receiptObservation{}, ErrReceiptNotFound
		}
		return receiptObservation{}, err
	}
	evidence, err := extractReceiptEvidence(receipt, hash)
	if err != nil {
		return receiptObservation{}, err
	}
	head, err := c.rpc.BlockNumber(ctx)
	if err != nil {
		return receiptObservation{}, fmt.Errorf("read latest block: %w", err)
	}
	if head < evidence.blockNumber {
		return receiptObservation{}, ErrReceiptUncertain
	}
	canonicalHeader, err := c.rpc.HeaderByNumber(ctx, receipt.BlockNumber)
	if err != nil {
		return receiptObservation{}, fmt.Errorf("read receipt block: %w", err)
	}
	if canonicalHeader == nil || canonicalHeader.Number == nil || !canonicalHeader.Number.IsUint64() || canonicalHeader.Number.Uint64() != evidence.blockNumber || canonicalHeader.Hash() != evidence.blockHash {
		return receiptObservation{}, ErrReceiptUncertain
	}
	depth := head - evidence.blockNumber + 1
	if depth < confirmations {
		return receiptObservation{evidence: evidence, status: "submitted", reason: "awaiting_confirmations"}, nil
	}
	if evidence.status == types.ReceiptStatusFailed {
		return receiptObservation{evidence: evidence, status: "failed", reason: "receipt_failed"}, nil
	}
	return receiptObservation{evidence: evidence, status: "confirmed", reason: "confirmation_policy_met"}, nil
}
