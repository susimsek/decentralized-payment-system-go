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
	return &Client{rpc: rpc, chainID: wanted, timeout: timeout}, nil
}

func (c *Client) Close() { c.rpc.Close() }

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
	from, err := types.Sender(types.LatestSignerForChainID(c.chainID), tx)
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

func (c *Client) Reconcile(ctx context.Context, txHash string, confirmations uint64) (status, blockHash, reason string, err error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	receipt, err := c.rpc.TransactionReceipt(ctx, common.HexToHash(txHash))
	if err != nil {
		if errors.Is(err, ethereum.NotFound) {
			return "", "", "", ErrReceiptNotFound
		}
		return "", "", "", err
	}
	blockHash = receipt.BlockHash.Hex()
	head, err := c.rpc.BlockNumber(ctx)
	if err != nil {
		return "", "", "", fmt.Errorf("read latest block: %w", err)
	}
	if receipt.BlockNumber == nil || head < receipt.BlockNumber.Uint64() {
		return "", "", "", ErrReceiptUncertain
	}
	canonicalHeader, err := c.rpc.HeaderByNumber(ctx, receipt.BlockNumber)
	if err != nil {
		return "", "", "", fmt.Errorf("read receipt block: %w", err)
	}
	if canonicalHeader.Hash() != receipt.BlockHash {
		return "", "", "", ErrReceiptUncertain
	}
	depth := head - receipt.BlockNumber.Uint64() + 1
	if depth < confirmations {
		return "submitted", blockHash, "awaiting_confirmations", nil
	}
	if receipt.Status != types.ReceiptStatusSuccessful {
		return "failed", blockHash, "receipt_failed", nil
	}
	return "confirmed", blockHash, "confirmation_policy_met", nil
}
