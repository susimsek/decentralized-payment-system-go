package service

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/telemetry"
)

var (
	ErrNotFound = errors.New("payment not found")
	ErrInvalid  = errors.New("invalid payment request")
	ErrConflict = errors.New("payment state conflict")
)

type FieldError struct {
	Field   string
	Message string
}

func (e *FieldError) Error() string { return e.Message }
func (e *FieldError) Unwrap() error { return ErrInvalid }

type PaymentStore interface {
	Create(context.Context, *entity.Payment) error
	Get(context.Context, uuid.UUID) (entity.Payment, error)
	ByIdempotencyKey(context.Context, string) (entity.Payment, error)
	AttachTransaction(context.Context, uuid.UUID, string) error
	ReconciliationBatch(context.Context, int) ([]entity.Payment, error)
	SetChainState(context.Context, uuid.UUID, string, string, string) error
}

type Chain interface {
	VerifyTransfer(context.Context, string, string, string, string) error
	Reconcile(context.Context, string, uint64) (string, string, string, error)
}

type Payments struct {
	store         PaymentStore
	chain         Chain
	chainID       uint64
	confirmations uint64
}

func NewPayments(store PaymentStore, chainClient Chain, chainID, confirmations uint64) *Payments {
	return &Payments{store: store, chain: chainClient, chainID: chainID, confirmations: confirmations}
}

type CreatePayment struct {
	IdempotencyKey string
	Payer          string
	Recipient      string
	AmountWei      string
}

func (s *Payments) Create(ctx context.Context, input CreatePayment) (entity.Payment, error) {
	input.IdempotencyKey = strings.TrimSpace(input.IdempotencyKey)
	input.Payer = strings.ToLower(input.Payer)
	input.Recipient = strings.ToLower(input.Recipient)
	if len(input.IdempotencyKey) < 8 || len(input.IdempotencyKey) > 128 {
		return entity.Payment{}, &FieldError{Field: "Idempotency-Key", Message: "must contain 8 to 128 characters"}
	}
	if !common.IsHexAddress(input.Payer) || !common.IsHexAddress(input.Recipient) {
		if !common.IsHexAddress(input.Payer) {
			return entity.Payment{}, &FieldError{Field: "payerAddress", Message: "must be a valid EVM address"}
		}
		return entity.Payment{}, &FieldError{Field: "recipientAddress", Message: "must be a valid EVM address"}
	}
	amount, ok := new(big.Int).SetString(input.AmountWei, 10)
	if !ok || amount.Sign() <= 0 || len(input.AmountWei) > 78 || amount.String() != input.AmountWei {
		return entity.Payment{}, &FieldError{Field: "amountWei", Message: "must be a positive canonical base-10 integer of at most 78 digits"}
	}
	existing, err := s.store.ByIdempotencyKey(ctx, input.IdempotencyKey)
	if err == nil {
		if existing.PayerAddress == input.Payer && existing.RecipientAddress == input.Recipient && existing.AmountWei == input.AmountWei {
			return existing, nil
		}
		return entity.Payment{}, fmt.Errorf("idempotency key was used with different payment data: %w", ErrConflict)
	}
	if !repository.IsNotFound(err) {
		return entity.Payment{}, diagnostic.Wrap("postgresql", "find idempotent payment", err)
	}
	payment := entity.Payment{
		ID: uuid.New(), IdempotencyKey: input.IdempotencyKey, ChainID: s.chainID,
		PayerAddress: input.Payer, RecipientAddress: input.Recipient,
		AmountWei: input.AmountWei, Status: entity.PaymentPending,
	}
	if err := s.store.Create(ctx, &payment); err != nil {
		// Resolve a concurrent request that won the unique idempotency constraint.
		existing, lookupErr := s.store.ByIdempotencyKey(ctx, input.IdempotencyKey)
		if lookupErr == nil && existing.PayerAddress == input.Payer && existing.RecipientAddress == input.Recipient && existing.AmountWei == input.AmountWei {
			return existing, nil
		}
		if lookupErr == nil {
			return entity.Payment{}, fmt.Errorf("idempotency key was used with different payment data: %w", ErrConflict)
		}
		return entity.Payment{}, diagnostic.Wrap("postgresql", "create payment intent", err)
	}
	telemetry.RecordPaymentTransition("", entity.PaymentPending)
	return payment, nil
}

func (s *Payments) Get(ctx context.Context, id uuid.UUID) (entity.Payment, error) {
	payment, err := s.store.Get(ctx, id)
	if repository.IsNotFound(err) {
		return entity.Payment{}, ErrNotFound
	}
	if err != nil {
		return entity.Payment{}, diagnostic.Wrap("postgresql", "get payment", err)
	}
	return payment, nil
}

func (s *Payments) Submit(ctx context.Context, id uuid.UUID, txHash string) (entity.Payment, error) {
	payment, err := s.Get(ctx, id)
	if err != nil {
		return entity.Payment{}, err
	}
	if payment.Status != entity.PaymentPending {
		if payment.Status == entity.PaymentSubmitted && payment.TransactionHash != nil && strings.EqualFold(*payment.TransactionHash, txHash) {
			return payment, nil
		}
		return entity.Payment{}, fmt.Errorf("payment is already %s: %w", payment.Status, ErrConflict)
	}
	if !common.IsHexHash(txHash) {
		return entity.Payment{}, &FieldError{Field: "transactionHash", Message: "must be a 32-byte hex hash"}
	}
	if err := s.chain.VerifyTransfer(ctx, txHash, payment.PayerAddress, payment.RecipientAddress, payment.AmountWei); err != nil {
		if errors.Is(err, chain.ErrTransactionNotFound) {
			return entity.Payment{}, fmt.Errorf("transaction is not visible on the configured chain yet: %w", ErrConflict)
		}
		if errors.Is(err, chain.ErrInvalidTransfer) {
			return entity.Payment{}, &FieldError{Field: "transactionHash", Message: err.Error()}
		}
		return entity.Payment{}, diagnostic.Wrap("evm_rpc", "verify payment transaction", err)
	}
	if err := s.store.AttachTransaction(ctx, id, strings.ToLower(txHash)); err != nil {
		if repository.IsConflict(err) {
			return entity.Payment{}, fmt.Errorf("transaction hash is already attached to a payment: %w", ErrConflict)
		}
		current, lookupErr := s.Get(ctx, id)
		if lookupErr == nil && current.Status == entity.PaymentSubmitted && current.TransactionHash != nil && strings.EqualFold(*current.TransactionHash, txHash) {
			return current, nil
		}
		if lookupErr == nil && current.Status != entity.PaymentPending {
			return entity.Payment{}, fmt.Errorf("payment is already %s: %w", current.Status, ErrConflict)
		}
		return entity.Payment{}, diagnostic.Wrap("postgresql", "attach transaction", err)
	}
	telemetry.RecordPaymentTransition(payment.Status, entity.PaymentSubmitted)
	return s.Get(ctx, id)
}

func (s *Payments) Reconcile(ctx context.Context) error {
	payments, err := s.store.ReconciliationBatch(ctx, 100)
	if err != nil {
		return diagnostic.Wrap("postgresql", "load payments for reconciliation", err)
	}
	var reconcileErrors []error
	for _, payment := range payments {
		if err := s.reconcilePayment(ctx, payment); err != nil {
			reconcileErrors = append(reconcileErrors, err)
		}
	}
	return errors.Join(reconcileErrors...)
}

func (s *Payments) reconcilePayment(ctx context.Context, payment entity.Payment) error {
	if payment.TransactionHash == nil {
		return nil
	}
	started := time.Now()
	status, blockHash, reason, err := s.chain.Reconcile(ctx, *payment.TransactionHash, s.confirmations)
	if err != nil {
		return s.handleReconcileError(ctx, payment, err, started)
	}
	if s.receiptBlockChanged(payment, blockHash) {
		return s.recordReorg(ctx, payment, "receipt_block_changed", "record receipt block change", started)
	}
	if err := s.store.SetChainState(ctx, payment.ID, status, blockHash, reason); err != nil {
		telemetry.RecordReconciliation(ctx, "persistence_error", time.Since(started))
		return diagnostic.Wrap("postgresql", "update reconciled payment state", err)
	}
	if payment.Status != status {
		telemetry.RecordPaymentTransition(payment.Status, status)
	}
	telemetry.RecordReconciliation(ctx, status, time.Since(started))
	return nil
}

func (s *Payments) handleReconcileError(ctx context.Context, payment entity.Payment, reconcileErr error, started time.Time) error {
	if errors.Is(reconcileErr, chain.ErrReceiptNotFound) {
		if payment.Status == entity.PaymentConfirmed || payment.Status == entity.PaymentFailed {
			return s.recordReorg(ctx, payment, "receipt_removed", "record receipt reorg", started)
		}
		if err := s.store.SetChainState(ctx, payment.ID, payment.Status, repositoryValue(payment.ReceiptBlockHash), "receipt_not_found"); err != nil {
			telemetry.RecordReconciliation(ctx, "receipt_not_found", time.Since(started))
			return diagnostic.Wrap("postgresql", "update reconciliation check time", err)
		}
		telemetry.RecordReconciliation(ctx, "receipt_not_found", time.Since(started))
		return nil
	}
	if err := s.store.SetChainState(ctx, payment.ID, payment.Status, repositoryValue(payment.ReceiptBlockHash), "rpc_retry"); err != nil {
		telemetry.RecordReconciliation(ctx, "rpc_error", time.Since(started))
		return errors.Join(diagnostic.Wrap("evm_rpc", "reconcile chain receipt", reconcileErr), diagnostic.Wrap("postgresql", "update reconciliation check time", err))
	}
	telemetry.RecordReconciliation(ctx, "rpc_error", time.Since(started))
	return diagnostic.Wrap("evm_rpc", "reconcile chain receipt", reconcileErr)
}

func (s *Payments) receiptBlockChanged(payment entity.Payment, blockHash string) bool {
	if payment.Status != entity.PaymentConfirmed && payment.Status != entity.PaymentFailed {
		return false
	}
	return payment.ReceiptBlockHash != nil && *payment.ReceiptBlockHash != blockHash
}

func (s *Payments) recordReorg(ctx context.Context, payment entity.Payment, reason, errorContext string, started time.Time) error {
	if err := s.store.SetChainState(ctx, payment.ID, entity.PaymentReorged, "", reason); err != nil {
		telemetry.RecordReconciliation(ctx, "reorg_error", time.Since(started))
		return diagnostic.Wrap("postgresql", errorContext, err)
	}
	telemetry.RecordPaymentTransition(payment.Status, entity.PaymentReorged)
	telemetry.RecordReconciliation(ctx, "reorg", time.Since(started))
	return nil
}

func repositoryValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
