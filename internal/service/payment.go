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
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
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
	// Create replaces payment with the existing record on an idempotency-key collision.
	// Its boolean result is true only when the payment and initial event committed.
	Create(context.Context, *entity.Payment) (bool, error)
	Get(context.Context, uuid.UUID) (entity.Payment, error)
	ByIdempotencyKey(context.Context, string) (entity.Payment, error)
	AttachTransaction(context.Context, uuid.UUID, string) error
	ReconciliationBatch(context.Context, int) ([]entity.Payment, error)
	SetChainState(context.Context, entity.Payment, string, string, string, bool, *checkpoint.State) (bool, error)
}

type Chain interface {
	VerifyTransfer(context.Context, string, string, string, string) error
	Reconcile(context.Context, string, uint64) (string, string, string, *checkpoint.State, error)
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
	if err := validateCreatePayment(input); err != nil {
		return entity.Payment{}, err
	}
	existing, err := s.store.ByIdempotencyKey(ctx, input.IdempotencyKey)
	if err == nil {
		markNoPaymentChange(ctx)
		return replayPayment(existing, input)
	}
	if !repository.IsNotFound(err) {
		return entity.Payment{}, diagnostic.Wrap("postgresql", "find idempotent payment", err)
	}
	payment := entity.Payment{
		ID: uuid.New(), IdempotencyKey: input.IdempotencyKey, ChainID: s.chainID,
		PayerAddress: input.Payer, RecipientAddress: input.Recipient,
		AmountWei: input.AmountWei, Status: entity.PaymentPending,
	}
	created, err := s.store.Create(ctx, &payment)
	if err != nil {
		return s.resolveCreateFailure(ctx, input, err)
	}
	if !created {
		markNoPaymentChange(ctx)
		return replayPayment(payment, input)
	}
	telemetry.RecordPaymentTransition("", entity.PaymentPending)
	return payment, nil
}

func validateCreatePayment(input CreatePayment) error {
	if len(input.IdempotencyKey) < 8 || len(input.IdempotencyKey) > 128 {
		return &FieldError{Field: "Idempotency-Key", Message: "must contain 8 to 128 characters"}
	}
	if !common.IsHexAddress(input.Payer) {
		return &FieldError{Field: "payerAddress", Message: "must be a valid EVM address"}
	}
	if !common.IsHexAddress(input.Recipient) {
		return &FieldError{Field: "recipientAddress", Message: "must be a valid EVM address"}
	}
	amount, ok := new(big.Int).SetString(input.AmountWei, 10)
	if !ok || amount.Sign() <= 0 || len(input.AmountWei) > 78 || amount.String() != input.AmountWei {
		return &FieldError{Field: "amountWei", Message: "must be a positive canonical base-10 integer of at most 78 digits"}
	}
	return nil
}

func markNoPaymentChange(ctx context.Context) {
	if claim := idempotency.FromContext(ctx); claim != nil && claim.Response == nil {
		claim.NoChange = true
	}
}

func (s *Payments) resolveCreateFailure(ctx context.Context, input CreatePayment, err error) (entity.Payment, error) {
	if errors.Is(err, idempotency.ErrOwnershipLost) {
		return entity.Payment{}, err
	}
	// A failed commit can leave its outcome unknown; check for a committed payment.
	existing, lookupErr := s.store.ByIdempotencyKey(ctx, input.IdempotencyKey)
	if lookupErr == nil {
		markNoPaymentChange(ctx)
		return replayPayment(existing, input)
	}
	return entity.Payment{}, diagnostic.Wrap("postgresql", "create payment intent", err)
}

func replayPayment(payment entity.Payment, input CreatePayment) (entity.Payment, error) {
	if payment.PayerAddress != input.Payer || payment.RecipientAddress != input.Recipient || payment.AmountWei != input.AmountWei {
		return entity.Payment{}, fmt.Errorf("idempotency key was used with different payment data: %w", ErrConflict)
	}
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
			markNoPaymentChange(ctx)
			return payment, nil
		}
		return entity.Payment{}, fmt.Errorf("payment is already %s: %w", payment.Status, ErrConflict)
	}
	if !common.IsHexHash(txHash) {
		return entity.Payment{}, &FieldError{Field: "transactionHash", Message: "must be a 32-byte hex hash"}
	}
	if err := s.verifyTransfer(ctx, payment, txHash); err != nil {
		return entity.Payment{}, err
	}
	if err := s.store.AttachTransaction(ctx, id, strings.ToLower(txHash)); err != nil {
		return s.resolveAttachFailure(ctx, id, txHash, err)
	}
	telemetry.RecordPaymentTransition(payment.Status, entity.PaymentSubmitted)
	return s.Get(ctx, id)
}

func (s *Payments) verifyTransfer(ctx context.Context, payment entity.Payment, txHash string) error {
	err := s.chain.VerifyTransfer(ctx, txHash, payment.PayerAddress, payment.RecipientAddress, payment.AmountWei)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, chain.ErrTransactionNotFound):
		return fmt.Errorf("transaction is not visible on the configured chain yet: %w", ErrConflict)
	case errors.Is(err, chain.ErrInvalidTransfer):
		return &FieldError{Field: "transactionHash", Message: err.Error()}
	default:
		if _, ok := errors.AsType[*diagnostic.Error](err); ok {
			return err
		}
		return diagnostic.Wrap("evm_rpc", "verify payment transaction", err)
	}
}

func (s *Payments) resolveAttachFailure(ctx context.Context, id uuid.UUID, txHash string, err error) (entity.Payment, error) {
	if errors.Is(err, idempotency.ErrOwnershipLost) {
		return entity.Payment{}, err
	}
	if repository.IsConflict(err) {
		return entity.Payment{}, fmt.Errorf("transaction hash is already attached to a payment: %w", ErrConflict)
	}
	current, lookupErr := s.Get(ctx, id)
	if lookupErr == nil && current.Status == entity.PaymentSubmitted && current.TransactionHash != nil && strings.EqualFold(*current.TransactionHash, txHash) {
		markNoPaymentChange(ctx)
		return current, nil
	}
	if lookupErr == nil && current.Status != entity.PaymentPending {
		return entity.Payment{}, fmt.Errorf("payment is already %s: %w", current.Status, ErrConflict)
	}
	return entity.Payment{}, diagnostic.Wrap("postgresql", "attach transaction", err)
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
	status, blockHash, reason, anchor, err := s.chain.Reconcile(ctx, *payment.TransactionHash, s.confirmations)
	if err != nil {
		return s.handleReconcileError(ctx, payment, err, started)
	}
	if anchor == nil {
		return diagnostic.Wrap("evm_rpc", "missing checkpoint evidence", checkpoint.ErrConcurrent)
	}
	if s.receiptBlockChanged(payment, blockHash) {
		if status == entity.PaymentSubmitted {
			return s.deferReconciliation(ctx, payment, "receipt_unresolved", started)
		}
		return s.deferReconciliation(ctx, payment, "provider_disagreement", started)
	}
	if (payment.Status == entity.PaymentConfirmed || payment.Status == entity.PaymentFailed) && status != payment.Status {
		return s.deferReconciliation(ctx, payment, "receipt_unresolved", started)
	}
	finalityVerified := status == entity.PaymentConfirmed || status == entity.PaymentFailed
	applied, err := s.store.SetChainState(ctx, payment, status, blockHash, reason, finalityVerified, anchor)
	if err != nil {
		telemetry.RecordReconciliation(ctx, "persistence_error", time.Since(started))
		return diagnostic.Wrap("postgresql", "update reconciled payment state", err)
	}
	if !applied {
		return nil
	}
	if payment.Status != status {
		telemetry.RecordPaymentTransition(payment.Status, status)
	}
	telemetry.RecordReconciliation(ctx, status, time.Since(started))
	return nil
}

func (s *Payments) handleReconcileError(ctx context.Context, payment entity.Payment, reconcileErr error, started time.Time) error {
	if _, ok := errors.AsType[*diagnostic.Error](reconcileErr); ok {
		return reconcileErr
	}
	if errors.Is(reconcileErr, checkpoint.ErrFrozen) {
		return s.deferReconciliation(ctx, payment, "checkpoint_frozen", started)
	}
	if errors.Is(reconcileErr, checkpoint.ErrStale) || errors.Is(reconcileErr, checkpoint.ErrConcurrent) {
		return s.deferReconciliation(ctx, payment, "checkpoint_stale", started)
	}
	if errors.Is(reconcileErr, chain.ErrProviderDisagreement) {
		return s.deferReconciliation(ctx, payment, "provider_disagreement", started)
	}
	if errors.Is(reconcileErr, chain.ErrReceiptNotFound) {
		return s.deferReconciliation(ctx, payment, "receipt_not_found", started)
	}
	if errors.Is(reconcileErr, chain.ErrReceiptUncertain) {
		return s.deferReconciliation(ctx, payment, "receipt_unresolved", started)
	}
	if _, err := s.store.SetChainState(ctx, payment, payment.Status, repositoryValue(payment.ReceiptBlockHash), "rpc_retry", payment.FinalityVerified, nil); err != nil {
		telemetry.RecordReconciliation(ctx, "rpc_error", time.Since(started))
		return errors.Join(diagnostic.Wrap("evm_rpc", "reconcile chain receipt", reconcileErr), diagnostic.Wrap("postgresql", "update reconciliation check time", err))
	}
	telemetry.RecordReconciliation(ctx, "rpc_error", time.Since(started))
	return diagnostic.Wrap("evm_rpc", "reconcile chain receipt", reconcileErr)
}

func (s *Payments) deferReconciliation(ctx context.Context, payment entity.Payment, reason string, started time.Time) error {
	if _, err := s.store.SetChainState(ctx, payment, payment.Status, repositoryValue(payment.ReceiptBlockHash), reason, payment.FinalityVerified, nil); err != nil {
		telemetry.RecordReconciliation(ctx, reason, time.Since(started))
		return diagnostic.Wrap("postgresql", "update reconciliation check time", err)
	}
	telemetry.RecordReconciliation(ctx, reason, time.Since(started))
	return nil
}

func (s *Payments) receiptBlockChanged(payment entity.Payment, blockHash string) bool {
	if payment.Status != entity.PaymentConfirmed && payment.Status != entity.PaymentFailed {
		return false
	}
	return payment.ReceiptBlockHash != nil && *payment.ReceiptBlockHash != blockHash
}

func repositoryValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
