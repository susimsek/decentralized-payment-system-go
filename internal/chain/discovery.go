package chain

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

// NativeTransfer describes a successful top-level native transfer.
type NativeTransfer struct {
	Hash             string
	Sender           string
	AmountWei        string
	Nonce            uint64
	TransactionIndex uint64
}

// TargetScanError identifies a transfer-specific failure without asserting
// anything about the payment. Block-wide failures remain unqualified.
type TargetScanError struct {
	Address common.Address
	Err     error
}

func (e *TargetScanError) Error() string { return "scan target transfer: " + e.Err.Error() }
func (e *TargetScanError) Unwrap() error { return e.Err }

// NativeScan is one independently verified finalized block. Anchor must be
// fenced when persisting both the scan cursor and its payment result.
type NativeScan struct {
	BlockNumber uint64
	BlockHash   string
	BlockTime   time.Time
	Transfers   []NativeTransfer
	Anchor      checkpoint.State
}

type nativeBlockProvider interface {
	nativeBlock(context.Context, uint64) (*types.Block, error)
}

type discoveryCacheKey struct{}
type cachedBlocks struct{ primary, verification *types.Block }
type discoveryBlockCache struct {
	mu     sync.Mutex
	owner  *Verified
	blocks map[uint64]cachedBlocks
	order  []uint64
}

// WithDiscoveryBlockCache shares a bounded set of immutable block bodies for
// one worker pass. Finality, canonicality and receipts are still checked per scan.
func WithDiscoveryBlockCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, discoveryCacheKey{}, &discoveryBlockCache{blocks: make(map[uint64]cachedBlocks)})
}

func (v *Verified) discoveryBlocks(ctx context.Context, first, second nativeBlockProvider, height uint64) (*types.Block, *types.Block, error) {
	cache, _ := ctx.Value(discoveryCacheKey{}).(*discoveryBlockCache)
	if cache != nil {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cache.owner == nil {
			cache.owner = v
		}
		if cache.owner == v {
			if pair, ok := cache.blocks[height]; ok {
				return pair.primary, pair.verification, nil
			}
		}
	}
	a, err := first.nativeBlock(ctx, height)
	if err != nil {
		return nil, nil, err
	}
	b, err := second.nativeBlock(ctx, height)
	if err != nil {
		return nil, nil, err
	}
	if err = agreeNativeBlock(a, b, height); err != nil {
		return nil, nil, err
	}
	if cache != nil && cache.owner == v {
		if len(cache.order) == 10 {
			delete(cache.blocks, cache.order[0])
			cache.order = cache.order[1:]
		}
		cache.blocks[height] = cachedBlocks{a, b}
		cache.order = append(cache.order, height)
	}
	return a, b, nil
}

func (c *Client) nativeBlock(ctx context.Context, height uint64) (*types.Block, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	block, err := c.rpc.BlockByNumber(ctx, new(big.Int).SetUint64(height))
	if err != nil {
		return nil, fmt.Errorf("read discovery block: %w", err)
	}
	return block, nil
}

// NativeTarget identifies one isolated address to scan. Empty Payer and AmountWei
// select all supported transfers; otherwise both fields must match.
type NativeTarget struct {
	Address   string
	Payer     string
	AmountWei string
}

type nativeSelector struct {
	all    bool
	payer  common.Address
	amount *big.Int
}

// ScanNativeBlock scans a single address using the same evidence as a group scan.
func (v *Verified) ScanNativeBlock(ctx context.Context, height uint64, isolatedAddress, payerAddress, amountWei string, confirmations uint64) (NativeScan, error) {
	target := NativeTarget{Address: isolatedAddress, Payer: payerAddress, AmountWei: amountWei}
	scans, err := v.ScanNativeBlockGroup(ctx, height, []NativeTarget{target}, confirmations)
	if err != nil {
		return NativeScan{}, err
	}
	return scans[common.HexToAddress(isolatedAddress)], nil
}

// ScanNativeBlockGroup traverses a finalized block once for all addresses at the
// same cursor. No cursor is advanced here; every result must be fenced and
// committed separately against the payment's own checkpoint and snapshot.
func (v *Verified) ScanNativeBlockGroup(ctx context.Context, height uint64, targets []NativeTarget, confirmations uint64) (map[common.Address]NativeScan, error) {
	if len(targets) == 0 || len(targets) > 100 || confirmations == 0 {
		return nil, ErrInvalidTransfer
	}
	selectors, err := nativeSelectors(targets)
	if err != nil {
		return nil, err
	}
	first, ok := v.primary.(nativeBlockProvider)
	if !ok {
		return nil, errors.New("primary provider does not support native block discovery")
	}
	second, ok := v.verification.(nativeBlockProvider)
	if !ok {
		return nil, errors.New("verification provider does not support native block discovery")
	}
	firstHead, err := v.primary.finalizedHead(ctx)
	if err != nil {
		return nil, v.freezeOnFinalityConflict(ctx, err)
	}
	secondHead, err := v.verification.finalizedHead(ctx)
	if err != nil {
		return nil, v.freezeOnFinalityConflict(ctx, err)
	}
	anchor, err := v.advanceCheckpoint(ctx, firstHead, secondHead)
	if err != nil {
		return nil, err
	}
	if height > anchor.Height {
		return nil, ErrReceiptUncertain
	}
	block, other, err := v.discoveryBlocks(ctx, first, second, height)
	if err != nil {
		return nil, err
	}
	if err := agreeNativeBlock(block, other, height); err != nil {
		return nil, err
	}
	blockTime := block.Time()
	if blockTime > math.MaxInt64 {
		return nil, ErrReceiptUncertain
	}
	canonical, err := v.agreedBlockHash(ctx, height)
	if err != nil {
		return nil, err
	}
	if canonical != block.Hash() {
		return nil, ErrProviderDisagreement
	}
	scans := make(map[common.Address]NativeScan, len(targets))
	for address := range selectors {
		scans[address] = NativeScan{BlockNumber: height, BlockHash: block.Hash().Hex(), BlockTime: time.Unix(int64(blockTime), 0).UTC()}
	}
	if err := v.collectNativeTransfers(ctx, block, anchor.ChainID, selectors, scans, confirmations); err != nil {
		return nil, err
	}
	canonical, err = v.agreedBlockHash(ctx, height)
	if err != nil {
		return nil, err
	}
	if canonical != block.Hash() {
		return nil, ErrProviderDisagreement
	}
	anchor, err = v.loadCheckpoint(ctx)
	if err != nil {
		return nil, err
	}
	if anchor.Frozen {
		return nil, checkpoint.ErrFrozen
	}
	if !anchor.Initialized || height > anchor.Height {
		return nil, ErrReceiptUncertain
	}
	for address, result := range scans {
		result.Anchor = anchor
		scans[address] = result
	}
	return scans, nil
}

func nativeSelectors(targets []NativeTarget) (map[common.Address]nativeSelector, error) {
	selectors := make(map[common.Address]nativeSelector, len(targets))
	for _, t := range targets {
		address := common.HexToAddress(t.Address)
		amount, ok := new(big.Int).SetString(t.AmountWei, 10)
		all := t.Payer == "" && t.AmountWei == ""
		if !common.IsHexAddress(t.Address) || address == (common.Address{}) || (!all && (!common.IsHexAddress(t.Payer) || common.HexToAddress(t.Payer) == (common.Address{}) || !ok || amount.Sign() <= 0 || amount.String() != t.AmountWei)) {
			return nil, ErrInvalidTransfer
		}
		if _, exists := selectors[address]; exists {
			return nil, ErrInvalidTransfer
		}
		selectors[address] = nativeSelector{all: all, payer: common.HexToAddress(t.Payer), amount: amount}
	}
	return selectors, nil
}

func (v *Verified) collectNativeTransfers(ctx context.Context, block *types.Block, chainID uint64, selectors map[common.Address]nativeSelector, scans map[common.Address]NativeScan, confirmations uint64) error {
	for index, tx := range block.Transactions() {
		transfer, err := v.nativeTransfer(ctx, block, tx, chainID, selectors, confirmations)
		if err != nil {
			return err
		}
		if transfer != nil {
			transfer.TransactionIndex = uint64(index)
			result := scans[*tx.To()]
			result.Transfers = append(result.Transfers, *transfer)
			scans[*tx.To()] = result
		}
	}
	return nil
}

func (v *Verified) nativeTransfer(ctx context.Context, block *types.Block, tx *types.Transaction, chainID uint64, selectors map[common.Address]nativeSelector, confirmations uint64) (*NativeTransfer, error) {
	if tx.To() == nil || len(tx.Data()) != 0 || tx.Value().Sign() <= 0 {
		return nil, nil
	}
	selector, found := selectors[*tx.To()]
	if !found || (!selector.all && tx.Value().Cmp(selector.amount) != 0) {
		return nil, nil
	}
	if tx.ChainId() == nil || !tx.ChainId().IsUint64() || tx.ChainId().Uint64() != chainID {
		return nil, nil
	}
	sender, err := types.Sender(types.LatestSignerForChainID(tx.ChainId()), tx)
	if err != nil {
		return nil, &TargetScanError{Address: *tx.To(), Err: fmt.Errorf("recover discovery transaction sender: %w", ErrInvalidTransfer)}
	}
	if !selector.all && sender != selector.payer {
		return nil, nil
	}
	status, receiptBlock, _, _, err := v.Reconcile(ctx, tx.Hash().Hex(), confirmations)
	if err != nil {
		return nil, &TargetScanError{Address: *tx.To(), Err: err}
	}
	if status == "submitted" {
		return nil, &TargetScanError{Address: *tx.To(), Err: ErrReceiptUncertain}
	}
	if receiptBlock != block.Hash().Hex() {
		return nil, &TargetScanError{Address: *tx.To(), Err: ErrProviderDisagreement}
	}
	if status == "failed" {
		return nil, nil
	}
	if status != "confirmed" {
		return nil, &TargetScanError{Address: *tx.To(), Err: ErrReceiptUncertain}
	}
	return &NativeTransfer{Hash: tx.Hash().Hex(), Sender: sender.Hex(), AmountWei: tx.Value().String(), Nonce: tx.Nonce()}, nil
}

func agreeNativeBlock(a, b *types.Block, height uint64) error {
	if a == nil || b == nil {
		return ErrProviderDisagreement
	}
	firstHeader, secondHeader := a.Header(), b.Header()
	if firstHeader.Number == nil || secondHeader.Number == nil || !firstHeader.Number.IsUint64() || !secondHeader.Number.IsUint64() || firstHeader.Number.Uint64() != height || secondHeader.Number.Uint64() != height || a.Hash() != b.Hash() {
		return ErrProviderDisagreement
	}
	// ethclient only checks whether the body is empty. Verify the full bodies
	// against the header's committed transaction trie root for both providers.
	if types.DeriveSha(a.Transactions(), trie.NewStackTrie(nil)) != a.TxHash() || types.DeriveSha(b.Transactions(), trie.NewStackTrie(nil)) != b.TxHash() {
		return ErrProviderDisagreement
	}
	return nil
}
