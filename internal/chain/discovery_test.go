package chain

import (
	"context"
	"errors"
	"math"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/trie"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

type discoveryProvider struct {
	*fakeVerifiedProvider
	fullBlock  *types.Block
	blockErr   error
	blockCalls int
}

func (p *discoveryProvider) nativeBlock(context.Context, uint64) (*types.Block, error) {
	p.blockCalls++
	return p.fullBlock, p.blockErr
}

func TestDiscoveryBlockCacheIsBoundedToWorkerPassAndRechecksCanonicality(t *testing.T) {
	address := common.HexToAddress("0x1111111111111111111111111111111111111111")
	v, a, b := discoveryVerified(discoveryBlock())
	ctx := WithDiscoveryBlockCache(context.Background())
	for range 2 {
		if _, err := v.ScanNativeBlock(ctx, 10, address.Hex(), "", "", 2); err != nil {
			t.Fatal(err)
		}
	}
	if a.blockCalls != 1 || b.blockCalls != 1 {
		t.Fatalf("block fetches: %d %d", a.blockCalls, b.blockCalls)
	}
	b.blocks[10] = common.HexToHash("0x1234")
	if _, err := v.ScanNativeBlock(ctx, 10, address.Hex(), "", "", 2); !errors.Is(err, ErrProviderDisagreement) {
		t.Fatalf("canonical recheck: %v", err)
	}
	b.blocks[10] = a.blocks[10]
	if _, err := v.ScanNativeBlock(WithDiscoveryBlockCache(context.Background()), 10, address.Hex(), "", "", 2); err != nil {
		t.Fatal(err)
	}
	if a.blockCalls != 2 || b.blockCalls != 2 {
		t.Fatalf("new pass block fetches: %d %d", a.blockCalls, b.blockCalls)
	}
}

func TestDiscoveryBlockCacheDoesNotCacheFailuresOrCrossProviders(t *testing.T) {
	block := discoveryBlock()
	v, a, b := discoveryVerified(block)
	ctx := WithDiscoveryBlockCache(context.Background())
	b.blockErr = errors.New("provider unavailable")
	if _, _, err := v.discoveryBlocks(ctx, a, b, 10); err == nil {
		t.Fatal("expected provider failure")
	}
	b.blockErr = nil
	if _, _, err := v.discoveryBlocks(ctx, a, b, 10); err != nil {
		t.Fatal(err)
	}
	if a.blockCalls != 2 || b.blockCalls != 2 {
		t.Fatalf("failure was cached: %d %d", a.blockCalls, b.blockCalls)
	}
	other, otherA, otherB := discoveryVerified(block)
	if _, _, err := other.discoveryBlocks(ctx, otherA, otherB, 10); err != nil {
		t.Fatal(err)
	}
	if otherA.blockCalls != 1 || otherB.blockCalls != 1 {
		t.Fatal("cache crossed provider pairs")
	}
}

func discoveryTransaction(t *testing.T, nonce uint64, to common.Address, amount int64, data []byte) (*types.Transaction, common.Address) {
	t.Helper()
	key, err := crypto.HexToECDSA("4f3edf983ac636a65a842ce7c78d9aa706d3b113bce9c46f30d7d21715b23b1d")
	if err != nil {
		t.Fatal(err)
	}
	tx := types.NewTx(&types.LegacyTx{Nonce: nonce, To: &to, Value: big.NewInt(amount), Gas: 21000, GasPrice: big.NewInt(1), Data: data})
	tx, err = types.SignTx(tx, types.LatestSignerForChainID(big.NewInt(31337)), key)
	if err != nil {
		t.Fatal(err)
	}
	return tx, crypto.PubkeyToAddress(key.PublicKey)
}

func discoveryBlock(txs ...*types.Transaction) *types.Block {
	header := &types.Header{Number: big.NewInt(10), Time: 1700000000, TxHash: types.DeriveSha(types.Transactions(txs), trie.NewStackTrie(nil))}
	return types.NewBlockWithHeader(header).WithBody(types.Body{Transactions: txs})
}

func discoveryVerified(block *types.Block) (*Verified, *discoveryProvider, *discoveryProvider) {
	a, b := &discoveryProvider{fakeVerifiedProvider: validProvider(), fullBlock: block}, &discoveryProvider{fakeVerifiedProvider: validProvider(), fullBlock: block}
	for _, p := range []*discoveryProvider{a, b} {
		p.block = block.Hash().Hex()
		p.blocks = map[uint64]common.Hash{10: block.Hash(), 12: common.HexToHash("0x123")}
	}
	return &Verified{primary: a, verification: b, checkpoints: &memoryCheckpoints{state: checkpoint.State{ChainID: 31337}}}, a, b
}

func TestScanNativeBlockMatchesSuccessfulTransfersInOrder(t *testing.T) {
	addr := common.HexToAddress("0x1111111111111111111111111111111111111111")
	other := common.HexToAddress("0x2222222222222222222222222222222222222222")
	tx1, sender := discoveryTransaction(t, 1, addr, 10, nil)
	unrelated, _ := discoveryTransaction(t, 2, other, 10, nil)
	call, _ := discoveryTransaction(t, 3, addr, 10, []byte{1})
	tx2, _ := discoveryTransaction(t, 4, addr, 10, nil)
	block := discoveryBlock(tx1, unrelated, call, tx2)
	v, _, _ := discoveryVerified(block)
	got, err := v.ScanNativeBlock(context.Background(), 10, addr.Hex(), sender.Hex(), "10", 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.BlockHash != block.Hash().Hex() || got.BlockNumber != 10 || !got.BlockTime.Equal(time.Unix(1700000000, 0)) || !got.Anchor.Initialized || got.Anchor.Height != 12 {
		t.Fatalf("scan metadata: %#v", got)
	}
	if len(got.Transfers) != 2 || got.Transfers[0].Hash != tx1.Hash().Hex() || got.Transfers[1].Hash != tx2.Hash().Hex() || got.Transfers[0].Sender != sender.Hex() || got.Transfers[0].AmountWei != "10" || got.Transfers[1].Nonce != 4 {
		t.Fatalf("transfers: %#v", got.Transfers)
	}
}

func TestScanNativeBlockDoesNotAdvanceOnUncertainEvidence(t *testing.T) {
	addr := common.HexToAddress("0x1111111111111111111111111111111111111111")
	tx, sender := discoveryTransaction(t, 1, addr, 10, nil)
	for _, tc := range []struct {
		name   string
		setup  func(*discoveryProvider, *discoveryProvider)
		height uint64
		want   error
	}{
		{"not finalized", func(_, _ *discoveryProvider) {}, 13, ErrReceiptUncertain},
		{"pending confirmation", func(a, b *discoveryProvider) {
			a.status, b.status = "submitted", "submitted"
			a.reason, b.reason = "awaiting_confirmations", "awaiting_confirmations"
		}, 10, ErrReceiptUncertain},
		{"receipt disagreement", func(_, b *discoveryProvider) { b.blockNumber = 9 }, 10, ErrProviderDisagreement},
		{"second provider unavailable", func(_, b *discoveryProvider) { b.blockErr = errors.New("unavailable") }, 10, nil},
		{"canonical disagreement", func(_, b *discoveryProvider) { b.blocks[10] = common.HexToHash("0x1234") }, 10, ErrProviderDisagreement},
		{"missing tx body", func(_, b *discoveryProvider) { b.fullBlock = b.fullBlock.WithBody(types.Body{}) }, 10, ErrProviderDisagreement},
		{"wrong timestamp", func(a, b *discoveryProvider) {
			h := a.fullBlock.Header()
			h.Time = math.MaxUint64
			a.fullBlock = types.NewBlockWithHeader(h).WithBody(types.Body{Transactions: a.fullBlock.Transactions()})
			b.fullBlock = a.fullBlock
		}, 10, ErrReceiptUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, a, b := discoveryVerified(discoveryBlock(tx))
			tc.setup(a, b)
			got, err := v.ScanNativeBlock(context.Background(), tc.height, addr.Hex(), sender.Hex(), "10", 2)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("scan = %#v, %v; want %v", got, err, tc.want)
			}
			if got.Anchor.Initialized || len(got.Transfers) != 0 {
				t.Fatalf("incomplete result: %#v", got)
			}
		})
	}
}

func TestScanNativeBlockFailedTransferAndInput(t *testing.T) {
	addr := common.HexToAddress("0x1111111111111111111111111111111111111111")
	tx, sender := discoveryTransaction(t, 1, addr, 10, nil)
	v, a, b := discoveryVerified(discoveryBlock(tx))
	a.status, b.status, a.reason, b.reason = "failed", "failed", "receipt_failed", "receipt_failed"
	got, err := v.ScanNativeBlock(context.Background(), 10, addr.Hex(), sender.Hex(), "10", 2)
	if err != nil || len(got.Transfers) != 0 || !got.Anchor.Initialized {
		t.Fatalf("failed transfer: %#v, %v", got, err)
	}
	for _, tc := range []struct {
		address string
		depth   uint64
	}{{"invalid", 1}, {common.Address{}.Hex(), 1}, {addr.Hex(), 0}} {
		if _, err := v.ScanNativeBlock(context.Background(), 10, tc.address, sender.Hex(), "10", tc.depth); !errors.Is(err, ErrInvalidTransfer) {
			t.Fatalf("invalid input: %v", err)
		}
	}
}

func TestScanNativeBlockSkipsUnprotectedLegacyTransfer(t *testing.T) {
	addr := common.HexToAddress("0x1111111111111111111111111111111111111111")
	key, err := crypto.HexToECDSA("4f3edf983ac636a65a842ce7c78d9aa706d3b113bce9c46f30d7d21715b23b1d")
	if err != nil {
		t.Fatal(err)
	}
	unsigned := types.NewTx(&types.LegacyTx{Nonce: 1, To: &addr, Value: big.NewInt(20), Gas: 21000, GasPrice: big.NewInt(1)})
	legacy, err := types.SignTx(unsigned, types.HomesteadSigner{}, key)
	if err != nil {
		t.Fatal(err)
	}
	valid, sender := discoveryTransaction(t, 2, addr, 20, nil)
	v, _, _ := discoveryVerified(discoveryBlock(legacy, valid))
	got, err := v.ScanNativeBlock(context.Background(), 10, addr.Hex(), sender.Hex(), "20", 2)
	if err != nil || len(got.Transfers) != 1 || got.Transfers[0].Hash != valid.Hash().Hex() {
		t.Fatalf("scan = %#v, %v", got, err)
	}
}

func TestScanNativeBlockIgnoresUnrelatedDepositsBeforeReceiptLookup(t *testing.T) {
	addr := common.HexToAddress("0x1111111111111111111111111111111111111111")
	wrongAmount, payer := discoveryTransaction(t, 1, addr, 9, nil)
	key, err := crypto.HexToECDSA("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	other := types.NewTx(&types.LegacyTx{Nonce: 2, To: &addr, Value: big.NewInt(10), Gas: 21000, GasPrice: big.NewInt(1)})
	other, err = types.SignTx(other, types.LatestSignerForChainID(big.NewInt(31337)), key)
	if err != nil {
		t.Fatal(err)
	}
	v, a, b := discoveryVerified(discoveryBlock(wrongAmount, other))
	// Receipt lookups fail if either irrelevant deposit reaches Reconcile.
	a.reconcileErr, b.reconcileErr = errors.New("receipt unavailable"), errors.New("receipt unavailable")
	got, err := v.ScanNativeBlock(context.Background(), 10, addr.Hex(), payer.Hex(), "10", 2)
	if err != nil || len(got.Transfers) != 0 || !got.Anchor.Initialized {
		t.Fatalf("unrelated deposits: %#v, %v", got, err)
	}
}

func TestScanNativeBlockRejectsInvalidPayerAndAmount(t *testing.T) {
	addr := common.HexToAddress("0x1111111111111111111111111111111111111111").Hex()
	v, _, _ := discoveryVerified(discoveryBlock())
	for _, tc := range []struct{ payer, amount string }{
		{"invalid", "1"}, {common.Address{}.Hex(), "1"}, {addr, ""}, {addr, "0"}, {addr, "-1"}, {addr, "01"}, {addr, "1.0"},
	} {
		if _, err := v.ScanNativeBlock(context.Background(), 10, addr, tc.payer, tc.amount, 2); !errors.Is(err, ErrInvalidTransfer) {
			t.Fatalf("payer %q amount %q: %v", tc.payer, tc.amount, err)
		}
	}
}

func TestAgreeNativeBlockRejectsMissingAndInvalidHeaders(t *testing.T) {
	valid := discoveryBlock()
	missingNumber := types.NewBlockWithHeader(&types.Header{})
	for _, tc := range []struct{ first, second *types.Block }{
		{nil, valid}, {valid, nil}, {missingNumber, valid}, {valid, missingNumber},
	} {
		if err := agreeNativeBlock(tc.first, tc.second, 10); !errors.Is(err, ErrProviderDisagreement) {
			t.Fatalf("block agreement = %v", err)
		}
	}
}

func TestGroupedDiscoverySeparatesAddressesAndPreservesTransactionOrder(t *testing.T) {
	a := common.HexToAddress("0x1111111111111111111111111111111111111111")
	b := common.HexToAddress("0x2222222222222222222222222222222222222222")
	txA, _ := discoveryTransaction(t, 1, a, 10, nil)
	txB, _ := discoveryTransaction(t, 2, b, 20, nil)
	v, first, second := discoveryVerified(discoveryBlock(txA, txB))
	got, err := v.ScanNativeBlockGroup(context.Background(), 10, []NativeTarget{{Address: a.Hex()}, {Address: b.Hex()}}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[a].Transfers) != 1 || got[a].Transfers[0].Hash != txA.Hash().Hex() || got[a].Transfers[0].TransactionIndex != 0 || len(got[b].Transfers) != 1 || got[b].Transfers[0].Hash != txB.Hash().Hex() || got[b].Transfers[0].TransactionIndex != 1 {
		t.Fatalf("scans = %#v", got)
	}
	if first.blockCalls != 1 || second.blockCalls != 1 {
		t.Fatalf("block reads = %d/%d", first.blockCalls, second.blockCalls)
	}
	if _, err := v.ScanNativeBlockGroup(context.Background(), 10, []NativeTarget{{Address: a.Hex()}, {Address: a.Hex()}}, 2); !errors.Is(err, ErrInvalidTransfer) {
		t.Fatalf("duplicate target: %v", err)
	}
}

func TestGroupedDiscoveryIdentifiesUncertainTarget(t *testing.T) {
	address := common.HexToAddress("0x1111111111111111111111111111111111111111")
	tx, _ := discoveryTransaction(t, 1, address, 10, nil)
	v, a, b := discoveryVerified(discoveryBlock(tx))
	a.reconcileErr, b.reconcileErr = ErrReceiptNotFound, ErrReceiptNotFound
	_, err := v.ScanNativeBlockGroup(context.Background(), 10, []NativeTarget{{Address: address.Hex()}}, 2)
	var target *TargetScanError
	if !errors.As(err, &target) || target.Address != address || !errors.Is(err, ErrReceiptNotFound) {
		t.Fatalf("target error = %v", err)
	}
}
