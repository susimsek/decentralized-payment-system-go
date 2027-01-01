package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
)

type discoveryChain interface {
	DepositAddress(context.Context, chain.ForwarderConfig, common.Address, [32]byte) (common.Address, *checkpoint.State, error)
	ScanNativeBlock(context.Context, uint64, string, string, string, uint64) (chain.NativeScan, error)
}

type groupedDiscoveryChain interface {
	ScanNativeBlockGroup(context.Context, uint64, []chain.NativeTarget, uint64) (map[common.Address]chain.NativeScan, error)
}

type discoveryStore interface {
	DiscoveryBatch(context.Context, int) ([]entity.Payment, error)
	ApplyDiscovery(context.Context, entity.Payment, entity.DiscoveryResult) (bool, error)
	DeferDiscovery(context.Context, entity.Payment) error
}

type depositReader interface {
	ListDeposits(context.Context, uuid.UUID, int, int) ([]entity.PaymentDeposit, error)
}

// SubmitDiscoveryHint queues unverified input; it never attaches a transaction.
func (s *Payments) SubmitDiscoveryHint(ctx context.Context, id uuid.UUID, hash string) error {
	if !common.IsHexHash(hash) {
		return &FieldError{Field: "transactionHash", Message: "must be a 32-byte hex hash"}
	}
	payment, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if payment.DepositAddress == nil {
		return ErrPaymentUnexpectedState
	}
	store, ok := s.store.(interface {
		SetDiscoveryHint(context.Context, uuid.UUID, string) (entity.Payment, error)
	})
	if !ok {
		return errors.New("discovery hint store unavailable")
	}
	_, err = store.SetDiscoveryHint(ctx, id, strings.ToLower(hash))
	if repository.IsNotFound(err) {
		return ErrNotFound
	}
	if err != nil {
		return diagnostic.Wrap("postgresql", "queue discovery hint", err)
	}
	return nil
}

func (s *Payments) ListDeposits(ctx context.Context, id uuid.UUID, limit, offset int) ([]entity.PaymentDeposit, error) {
	if _, err := s.Get(ctx, id); err != nil {
		return nil, err
	}
	reader, ok := s.store.(depositReader)
	if !ok {
		return nil, errors.New("deposit tracking unavailable")
	}
	deposits, err := reader.ListDeposits(ctx, id, limit, offset)
	if err != nil {
		return nil, diagnostic.Wrap("postgresql", "list payment deposits", err)
	}
	return deposits, nil
}

func (s *Payments) prepareDiscovery(ctx context.Context, payment *entity.Payment) error {
	if s.discovery == nil {
		return nil
	}
	client, ok := s.chain.(discoveryChain)
	if !ok {
		return errors.New("isolated payment discovery is unavailable")
	}
	salt := crypto.Keccak256Hash([]byte("payment:"), payment.ID[:])
	address, anchor, err := client.DepositAddress(ctx, *s.discovery, common.HexToAddress(payment.RecipientAddress), salt)
	if err != nil {
		return diagnostic.Wrap("evm_rpc", "validate deposit forwarder", err)
	}
	if anchor == nil || !anchor.Initialized || anchor.Frozen || anchor.ChainID != s.chainID || anchor.Height == math.MaxUint64 || address == (common.Address{}) {
		return diagnostic.Wrap("evm_rpc", "validate discovery checkpoint", checkpoint.ErrConcurrent)
	}
	deposit, factory, saltHex := strings.ToLower(address.Hex()), strings.ToLower(s.discovery.Factory.Hex()), salt.Hex()
	next := anchor.Height + 1
	payment.DepositAddress, payment.DepositFactory, payment.DepositSalt, payment.DiscoveryNextBlock = &deposit, &factory, &saltHex, &next
	payment.DiscoveryAnchor = anchor
	payment.CreatedAt = time.Now().UTC()
	payment.ExpiresAt = payment.CreatedAt.Add(s.intentTTL)
	return nil
}

func (s *Payments) reconcileDiscovery(ctx context.Context) error {
	ctx = chain.WithDiscoveryBlockCache(ctx)
	store, ok := s.store.(discoveryStore)
	if !ok {
		if s.discovery != nil {
			return errors.New("isolated payment discovery store is unavailable")
		}
		return nil
	}
	payments, err := store.DiscoveryBatch(ctx, 100)
	if err != nil {
		return diagnostic.Wrap("postgresql", "load discovery payments", err)
	}
	if len(payments) == 0 {
		return nil
	}
	client, ok := s.chain.(discoveryChain)
	if !ok {
		return errors.New("isolated payment discovery chain is unavailable")
	}
	if grouped, ok := s.chain.(groupedDiscoveryChain); ok {
		return s.scanPaymentGroups(ctx, store, grouped, payments)
	}
	return s.scanIndividualPayments(ctx, store, client, payments)
}

func (s *Payments) scanIndividualPayments(ctx context.Context, store discoveryStore, client discoveryChain, payments []entity.Payment) error {
	var errs []error
	for _, payment := range payments {
		// Bounded catch-up prevents a normal block cadence faster than the
		// reconciliation interval from leaving discovery permanently behind.
		for range 10 {
			more, err := s.scanPayment(ctx, store, client, payment)
			if err != nil {
				errs = append(errs, err)
				break
			}
			if !more {
				break
			}
			next := *payment.DiscoveryNextBlock + 1
			payment.DiscoveryNextBlock = &next
			payment.ReconciliationVersion++
		}
	}
	return errors.Join(errs...)
}

// Group only equal cursors. Each row is fenced and committed independently;
// a concurrent update cannot advance another payment or skip its blocks.
func (s *Payments) scanPaymentGroups(ctx context.Context, store discoveryStore, client groupedDiscoveryChain, payments []entity.Payment) error {
	active := append([]entity.Payment(nil), payments...)
	var errs []error
	for round := 0; round < 10 && len(active) > 0; round++ {
		groups := make(map[uint64][]entity.Payment)
		for _, payment := range active {
			if payment.DepositAddress == nil || payment.DiscoveryNextBlock == nil {
				errs = append(errs, errors.New("invalid discovery payment"))
				continue
			}
			groups[*payment.DiscoveryNextBlock] = append(groups[*payment.DiscoveryNextBlock], payment)
		}
		active = nil
		for height, group := range groups {
			next, groupErrs := s.scanPaymentGroup(ctx, store, client, height, group)
			active = append(active, next...)
			errs = append(errs, groupErrs...)
		}
	}
	return errors.Join(errs...)
}

func (s *Payments) scanPaymentGroup(ctx context.Context, store discoveryStore, client groupedDiscoveryChain, height uint64, group []entity.Payment) ([]entity.Payment, []error) {
	targets := make([]chain.NativeTarget, 0, len(group))
	for _, payment := range group {
		targets = append(targets, chain.NativeTarget{Address: *payment.DepositAddress})
	}
	scans, err := client.ScanNativeBlockGroup(ctx, height, targets, s.confirmations)
	group, scans, errs, err := s.retryDiscoveryGroup(ctx, store, client, height, group, scans, err)
	if err != nil {
		for _, payment := range group {
			if deferErr := store.DeferDiscovery(ctx, payment); deferErr != nil {
				errs = append(errs, deferErr)
			}
		}
		return nil, append(errs, diagnostic.Wrap("evm_rpc", "scan payment deposits", err))
	}
	var next []entity.Payment
	for _, payment := range group {
		scan, found := scans[common.HexToAddress(*payment.DepositAddress)]
		if !found {
			errs = append(errs, errors.New("missing grouped discovery result"))
			continue
		}
		more, applyErr := s.applyDiscoveryScan(ctx, store, payment, scan)
		if applyErr != nil {
			errs = append(errs, applyErr)
			continue
		}
		if more {
			cursor := *payment.DiscoveryNextBlock + 1
			payment.DiscoveryNextBlock = &cursor
			payment.ReconciliationVersion++
			next = append(next, payment)
		}
	}
	return next, errs
}

// Retry once without an independently identified uncertain transfer.
func (s *Payments) retryDiscoveryGroup(ctx context.Context, store discoveryStore, client groupedDiscoveryChain, height uint64, group []entity.Payment, scans map[common.Address]chain.NativeScan, err error) ([]entity.Payment, map[common.Address]chain.NativeScan, []error, error) {
	var targetErr *chain.TargetScanError
	if !errors.As(err, &targetErr) || len(group) <= 1 || ctx.Err() != nil {
		return group, scans, nil, err
	}
	remaining := make([]entity.Payment, 0, len(group)-1)
	targets := make([]chain.NativeTarget, 0, len(group)-1)
	var errs []error
	for _, payment := range group {
		if common.HexToAddress(*payment.DepositAddress) == targetErr.Address {
			if deferErr := store.DeferDiscovery(ctx, payment); deferErr != nil {
				errs = append(errs, deferErr)
			}
			continue
		}
		remaining = append(remaining, payment)
		targets = append(targets, chain.NativeTarget{Address: *payment.DepositAddress})
	}
	if len(remaining) < len(group) && len(remaining) > 0 {
		errs = append(errs, diagnostic.Wrap("evm_rpc", "scan payment deposit", err))
		group = remaining
		scans, err = client.ScanNativeBlockGroup(ctx, height, targets, s.confirmations)
	}
	return group, scans, errs, err
}

func (s *Payments) scanPayment(ctx context.Context, store discoveryStore, client discoveryChain, payment entity.Payment) (bool, error) {
	if payment.DepositAddress == nil || payment.DiscoveryNextBlock == nil {
		return false, errors.New("invalid discovery payment")
	}
	scan, err := client.ScanNativeBlock(ctx, *payment.DiscoveryNextBlock, *payment.DepositAddress, "", "", s.confirmations)
	if err != nil {
		if deferErr := store.DeferDiscovery(ctx, payment); deferErr != nil {
			return false, errors.Join(err, deferErr)
		}
		return false, diagnostic.Wrap("evm_rpc", "scan payment deposit", err)
	}
	return s.applyDiscoveryScan(ctx, store, payment, scan)
}

func (s *Payments) applyDiscoveryScan(ctx context.Context, store discoveryStore, payment entity.Payment, scan chain.NativeScan) (bool, error) {
	if scan.BlockNumber != *payment.DiscoveryNextBlock || scan.Anchor.ChainID != payment.ChainID || !scan.Anchor.Initialized || scan.Anchor.Frozen || scan.BlockNumber > scan.Anchor.Height || scan.BlockTime.IsZero() || !common.IsHexHash(scan.BlockHash) {
		return false, fmt.Errorf("invalid discovery block evidence: %w", checkpoint.ErrConcurrent)
	}
	result := entity.DiscoveryResult{Height: scan.BlockNumber, BlockHash: scan.BlockHash, BlockTime: scan.BlockTime, Anchor: scan.Anchor}
	// EVM timestamps have second precision; the unpredictable per-intent address
	// is disclosed only after creation, so include the creation second.
	for _, transfer := range scan.Transfers {
		if !common.IsHexHash(transfer.Hash) || !common.IsHexAddress(transfer.Sender) {
			return false, errors.New("invalid discovered transfer")
		}
		result.Transfers = append(result.Transfers, entity.DiscoveredTransfer{TransactionHash: strings.ToLower(transfer.Hash), Sender: strings.ToLower(transfer.Sender), AmountWei: transfer.AmountWei, Nonce: transfer.Nonce, TransactionIndex: transfer.TransactionIndex})
		if payment.Status == entity.PaymentPending && result.TransactionHash == "" && !scan.BlockTime.Before(payment.CreatedAt.Truncate(time.Second)) && !scan.BlockTime.After(payment.ExpiresAt) {
			if strings.EqualFold(transfer.Sender, payment.PayerAddress) && transfer.AmountWei == payment.AmountWei {
				result.TransactionHash = strings.ToLower(transfer.Hash)
				result.TransactionNonce = transfer.Nonce
			}
		}
	}
	applied, err := store.ApplyDiscovery(ctx, payment, result)
	if err != nil {
		return false, diagnostic.Wrap("postgresql", "apply payment discovery", err)
	}
	return applied && result.TransactionHash == "" && (payment.Status != entity.PaymentPending || !result.BlockTime.After(payment.ExpiresAt)), nil
}
