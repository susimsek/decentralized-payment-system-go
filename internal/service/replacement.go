package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/telemetry"
)

type replacementStore interface {
	SetReplacementCandidate(context.Context, uuid.UUID, string) (entity.Payment, error)
	ResolveReplacement(context.Context, entity.Payment, bool, string, checkpoint.State) (bool, error)
}

type replacementChain interface {
	VerifyReplacement(context.Context, chain.ReplacementRequest) (chain.ReplacementEvidence, error)
}

// SuggestReplacement records one candidate for later two-provider verification.
// An unverified candidate never changes the payment status.
func (s *Payments) SuggestReplacement(ctx context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	if !common.IsHexHash(hash) {
		return entity.Payment{}, &FieldError{Field: "transactionHash", Message: "must be a 32-byte hex hash"}
	}
	store, ok := s.store.(replacementStore)
	if !ok {
		return entity.Payment{}, errors.New("replacement verification unavailable")
	}
	payment, err := store.SetReplacementCandidate(ctx, id, strings.ToLower(hash))
	if repository.IsNotFound(err) {
		return entity.Payment{}, ErrNotFound
	}
	if repository.IsConflict(err) {
		return entity.Payment{}, ErrTransactionAlreadyUsed
	}
	if errors.Is(err, repository.ErrReplacementConflict) {
		return entity.Payment{}, ErrPaymentUnexpectedState
	}
	if err != nil {
		return entity.Payment{}, diagnostic.Wrap("postgresql", "record replacement transaction", err)
	}
	return payment, nil
}

func (s *Payments) reconcileReplacement(ctx context.Context, payment entity.Payment, started time.Time) error {
	verifier, ok := s.chain.(replacementChain)
	if !ok {
		return s.deferReconciliation(ctx, payment, "replacement_unavailable", started)
	}
	store, ok := s.store.(replacementStore)
	if !ok {
		return s.deferReconciliation(ctx, payment, "replacement_unavailable", started)
	}
	nonce, err := strconv.ParseUint(*payment.TransactionNonce, 10, 64)
	if err != nil {
		return diagnostic.Wrap("postgresql", "invalid transaction nonce", err)
	}
	destination := payment.RecipientAddress
	if payment.DepositAddress != nil {
		destination = *payment.DepositAddress
	}
	evidence, err := verifier.VerifyReplacement(ctx, chain.ReplacementRequest{Original: *payment.TransactionHash, Candidate: *payment.ReplacementHash, Payer: payment.PayerAddress, Recipient: destination, Amount: payment.AmountWei, Nonce: nonce, Confirmations: s.confirmations})
	if err != nil {
		return s.handleReconcileError(ctx, payment, err, started)
	}
	if evidence.Anchor == nil {
		return s.deferReconciliation(ctx, payment, "replacement_unresolved", started)
	}
	applied, err := store.ResolveReplacement(ctx, payment, evidence.Pays, evidence.BlockHash, *evidence.Anchor)
	if err != nil {
		return diagnostic.Wrap("postgresql", "resolve replacement transaction", err)
	}
	if applied {
		status := entity.PaymentReorged
		if evidence.Pays {
			status = entity.PaymentConfirmed
		}
		telemetry.RecordPaymentTransition(payment.Status, status)
		telemetry.RecordReconciliation(ctx, status, time.Since(started))
	}
	return nil
}
