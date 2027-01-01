package repository

import (
	"context"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// DiscoveryBatch keeps scanning isolated addresses after their intents complete.
func (r *Payments) DiscoveryBatch(ctx context.Context, limit int) ([]entity.Payment, error) {
	if limit <= 0 {
		return nil, nil
	}
	var priority []entity.Payment
	statuses := []string{entity.PaymentPending, entity.PaymentConfirmed, entity.PaymentExpired}
	// Keep priority bounded and use a separate ordinary query so its updated_at
	// index remains usable and hints cannot consume the entire normal batch.
	priorityLimit := min(10, limit/10)
	if priorityLimit > 0 {
		err := r.db.WithContext(ctx).Model(&entity.Payment{}).Select("payments.*").Joins("JOIN payment_discovery_hints AS h ON h.payment_id = payments.id").
			Where("payments.livemode = ? AND payments.chain_id = ? AND payments.status IN ? AND payments.deposit_address IS NOT NULL AND payments.discovery_next_block IS NOT NULL AND h.created_at > CURRENT_TIMESTAMP - INTERVAL '5 minutes' AND h.expires_at > CURRENT_TIMESTAMP", r.liveMode, r.chainID, statuses).
			Order("h.created_at ASC").Limit(priorityLimit).Find(&priority).Error
		if err != nil {
			return nil, err
		}
	}
	query := r.db.WithContext(ctx).Where("livemode = ? AND chain_id = ? AND status IN ? AND deposit_address IS NOT NULL AND discovery_next_block IS NOT NULL", r.liveMode, r.chainID, statuses)
	if len(priority) > 0 {
		ids := make([]uuid.UUID, len(priority))
		for i, payment := range priority {
			ids[i] = payment.ID
		}
		query = query.Where("id NOT IN ?", ids)
	}
	var ordinary []entity.Payment
	if err := query.Order("updated_at ASC").Limit(limit - len(priority)).Find(&ordinary).Error; err != nil {
		return nil, err
	}
	return append(priority, ordinary...), nil
}

// SetDiscoveryHint queues untrusted input without claiming the hash or changing
// payment state. A bounded five-minute priority window prevents starvation.
func (r *Payments) SetDiscoveryHint(ctx context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	var payment entity.Payment
	principal, err := tenancy.FromContext(ctx)
	if err != nil {
		return payment, err
	}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		if err := tx.Where("account_id = ? AND livemode = ?", principal.Scope.AccountID, principal.Scope.LiveMode).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).First(&payment, idCondition, id).Error; err != nil {
			return err
		}
		if payment.DepositAddress == nil || payment.DiscoveryNextBlock == nil {
			return errors.New("payment discovery unavailable")
		}
		if err := tx.Exec("INSERT INTO payment_discovery_hints (payment_id, transaction_hash, created_at, expires_at) VALUES (?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP + INTERVAL '5 minutes') ON CONFLICT (payment_id) DO UPDATE SET transaction_hash = EXCLUDED.transaction_hash, created_at = EXCLUDED.created_at, expires_at = EXCLUDED.expires_at", id, hash).Error; err != nil {
			return err
		}
		return completeIdempotency(ctx, tx, payment)
	})
	if err != nil {
		if claim := idempotency.FromContext(ctx); claim != nil {
			claim.Response = nil
		}
	}
	return payment, err
}

// ListDeposits scopes even an empty list to the authenticated payment owner.
func (r *Payments) ListDeposits(ctx context.Context, paymentID uuid.UUID, limit, offset int) ([]entity.PaymentDeposit, error) {
	principal, err := tenancy.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	var deposits []entity.PaymentDeposit
	err = r.db.WithContext(ctx).Model(&entity.PaymentDeposit{}).
		Joins("JOIN payments ON payments.id = payment_deposits.payment_id").
		Where("payments.id = ? AND payments.account_id = ? AND payments.livemode = ?", paymentID, principal.Scope.AccountID, principal.Scope.LiveMode).
		Order("payment_deposits.block_number ASC, payment_deposits.transaction_index ASC, payment_deposits.id ASC").Limit(limit).Offset(offset).Find(&deposits).Error
	return deposits, err
}

// ApplyDiscovery fences both the chain checkpoint and the exact payment snapshot.
// The cursor, hash ownership, final status and append-only event commit together.
func (r *Payments) ApplyDiscovery(ctx context.Context, expected entity.Payment, observation entity.DiscoveryResult) (bool, error) {
	if err := validateDiscoveryObservation(expected, observation); err != nil {
		return false, err
	}
	applied := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		allowed, err := checkpointMatches(tx, expected.ChainID, observation.Anchor, true)
		if err != nil || !allowed {
			return err
		}
		var payment entity.Payment
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).First(&payment, idCondition, expected.ID).Error; err != nil {
			return err
		}
		if !sameDiscoverySnapshot(payment, expected) {
			return nil
		}
		if err := storeDiscoveryDeposits(tx, payment, observation); err != nil {
			return err
		}
		if err := updateDiscoveryPayment(tx, payment, observation); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied && err == nil, err
}

func updateDiscoveryPayment(tx *gorm.DB, payment entity.Payment, observation entity.DiscoveryResult) error {
	previousStatus := payment.Status
	updates := map[string]any{"discovery_next_block": observation.Height + 1, "updated_at": gorm.Expr("CURRENT_TIMESTAMP"), "reconciliation_version": gorm.Expr("reconciliation_version + 1")}
	status, reason := "", ""
	if payment.Status == entity.PaymentPending && observation.TransactionHash != "" {
		if err := claimPaymentHash(tx, payment.ID, observation.TransactionHash); err != nil {
			return err
		}
		status, reason = entity.PaymentConfirmed, "deposit_discovered"
		updates["transaction_hash"], updates["transaction_nonce"] = observation.TransactionHash, strconv.FormatUint(observation.TransactionNonce, 10)
		updates["receipt_block_hash"], updates["finality_verified"] = observation.BlockHash, true
	} else if payment.Status == entity.PaymentPending && observation.BlockTime.After(payment.ExpiresAt) {
		status, reason = entity.PaymentExpired, "deposit_window_expired"
	}
	if status != "" {
		updates["status"] = status
	}
	if err := tx.Model(&payment).Updates(updates).Error; err != nil {
		return err
	}
	if status != "" {
		if err := tx.Create(&entity.PaymentEvent{PaymentID: payment.ID, FromStatus: previousStatus, ToStatus: status, Reason: reason}).Error; err != nil {
			return err
		}
	}
	return nil
}

func storeDiscoveryDeposits(tx *gorm.DB, payment entity.Payment, observation entity.DiscoveryResult) error {
	var earlier bool
	if len(observation.Transfers) > 0 {
		if err := tx.Raw("SELECT EXISTS (SELECT 1 FROM payment_deposits WHERE payment_id = ?)", payment.ID).Scan(&earlier).Error; err != nil {
			return err
		}
	}
	for _, transfer := range observation.Transfers {
		if err := storeDiscoveryTransfer(tx, payment, observation, transfer, earlier); err != nil {
			return err
		}
		earlier = true
	}
	for _, transfer := range observation.Transfers {
		if err := tx.Exec("DELETE FROM payment_discovery_hints WHERE payment_id = ? AND transaction_hash = ?", payment.ID, strings.ToLower(transfer.TransactionHash)).Error; err != nil {
			return err
		}
	}
	return nil
}

func storeDiscoveryTransfer(tx *gorm.DB, payment entity.Payment, observation entity.DiscoveryResult, transfer entity.DiscoveredTransfer, earlier bool) error {
	classification, err := classifyDeposit(payment, observation, transfer)
	if err != nil {
		return err
	}
	timing, amountRelation := depositDimensions(payment, observation, transfer)
	deposit := entity.PaymentDeposit{ID: uuid.New(), PaymentID: payment.ID, TransactionHash: strings.ToLower(transfer.TransactionHash), TransactionNonce: strconv.FormatUint(transfer.Nonce, 10), SenderAddress: strings.ToLower(transfer.Sender), AmountWei: transfer.AmountWei, Classification: classification, Timing: timing, AmountRelation: amountRelation, SenderMatches: strings.EqualFold(transfer.Sender, payment.PayerAddress), Additional: earlier, BlockNumber: observation.Height, TransactionIndex: transfer.TransactionIndex, BlockHash: observation.BlockHash, BlockTime: observation.BlockTime}
	insert := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "transaction_hash"}}, DoNothing: true}).Create(&deposit)
	if insert.Error != nil {
		return insert.Error
	}
	if insert.RowsAffected == 0 {
		var existing entity.PaymentDeposit
		if err := tx.Where("transaction_hash = ?", deposit.TransactionHash).First(&existing).Error; err != nil {
			return err
		}
		if existing.PaymentID != payment.ID || existing.BlockNumber != deposit.BlockNumber || existing.TransactionIndex != deposit.TransactionIndex || !strings.EqualFold(existing.BlockHash, deposit.BlockHash) || !strings.EqualFold(existing.SenderAddress, deposit.SenderAddress) || existing.AmountWei != deposit.AmountWei || existing.TransactionNonce != deposit.TransactionNonce || !existing.BlockTime.Equal(deposit.BlockTime) {
			return errors.New("conflicting deposit evidence")
		}
	}
	return nil
}

func validateDiscoveryObservation(expected entity.Payment, observation entity.DiscoveryResult) error {
	if expected.DiscoveryNextBlock == nil || expected.DepositAddress == nil || observation.Height != *expected.DiscoveryNextBlock || observation.Height == math.MaxUint64 || observation.BlockTime.IsZero() {
		return errors.New("invalid discovery observation")
	}
	if observation.TransactionHash != "" && (!common.IsHexHash(observation.TransactionHash) || observation.BlockTime.Before(expected.CreatedAt.Truncate(time.Second)) || observation.BlockTime.After(expected.ExpiresAt)) {
		return errors.New("invalid discovered transaction")
	}
	for i, transfer := range observation.Transfers {
		if transfer.TransactionIndex > math.MaxInt64 || (i > 0 && transfer.TransactionIndex <= observation.Transfers[i-1].TransactionIndex) {
			return errors.New("invalid deposit transaction order")
		}
	}
	if observation.TransactionHash != "" && (!matchingDiscoveryTransfer(expected, observation) || expected.Status != entity.PaymentPending) {
		return errors.New("matching transfer evidence is missing")
	}
	return nil
}

func matchingDiscoveryTransfer(expected entity.Payment, observation entity.DiscoveryResult) bool {
	for _, transfer := range observation.Transfers {
		if strings.EqualFold(transfer.TransactionHash, observation.TransactionHash) && strings.EqualFold(transfer.Sender, expected.PayerAddress) && transfer.AmountWei == expected.AmountWei && transfer.Nonce == observation.TransactionNonce {
			return true
		}
	}
	return false
}

func depositDimensions(payment entity.Payment, observation entity.DiscoveryResult, transfer entity.DiscoveredTransfer) (string, string) {
	timing := "on_time"
	if observation.BlockTime.Before(payment.CreatedAt.Truncate(time.Second)) {
		timing = "early"
	} else if observation.BlockTime.After(payment.ExpiresAt) {
		timing = "late"
	}
	amount, _ := new(big.Int).SetString(transfer.AmountWei, 10)
	want, _ := new(big.Int).SetString(payment.AmountWei, 10)
	relation := "exact"
	if amount.Cmp(want) < 0 {
		relation = "underpaid"
	} else if amount.Cmp(want) > 0 {
		relation = "overpaid"
	}
	return timing, relation
}

func sameDiscoverySnapshot(current, expected entity.Payment) bool {
	return sameReconciliationSnapshot(current, expected) &&
		current.AccountID == expected.AccountID && current.Livemode == expected.Livemode && current.ChainID == expected.ChainID &&
		current.DiscoveryNextBlock != nil && expected.DiscoveryNextBlock != nil && *current.DiscoveryNextBlock == *expected.DiscoveryNextBlock &&
		value(current.DepositAddress) == value(expected.DepositAddress) && value(current.DepositFactory) == value(expected.DepositFactory) && value(current.DepositSalt) == value(expected.DepositSalt) &&
		current.PayerAddress == expected.PayerAddress && current.RecipientAddress == expected.RecipientAddress && current.AmountWei == expected.AmountWei &&
		current.CreatedAt.Equal(expected.CreatedAt) && current.ExpiresAt.Equal(expected.ExpiresAt)
}

// DeferDiscovery rotates unavailable/future blocks behind other scan work.
func (r *Payments) DeferDiscovery(ctx context.Context, expected entity.Payment) error {
	if expected.DiscoveryNextBlock == nil {
		return nil
	}
	return r.db.WithContext(ctx).Model(&entity.Payment{}).
		Where("id = ? AND status = ? AND discovery_next_block = ? AND reconciliation_version = ?", expected.ID, expected.Status, *expected.DiscoveryNextBlock, expected.ReconciliationVersion).
		Update("updated_at", gorm.Expr("CURRENT_TIMESTAMP")).Error
}

func classifyDeposit(payment entity.Payment, observation entity.DiscoveryResult, transfer entity.DiscoveredTransfer) (string, error) {
	amount, valid := new(big.Int).SetString(transfer.AmountWei, 10)
	want, validWant := new(big.Int).SetString(payment.AmountWei, 10)
	if !common.IsHexHash(transfer.TransactionHash) || !common.IsHexAddress(transfer.Sender) || !valid || !validWant || amount.Sign() <= 0 || amount.String() != transfer.AmountWei || len(transfer.AmountWei) > 78 || observation.Height > math.MaxInt64 || !common.IsHexHash(observation.BlockHash) {
		return "", errors.New("invalid finalized deposit evidence")
	}
	switch {
	case strings.EqualFold(transfer.TransactionHash, observation.TransactionHash) && observation.TransactionHash != "":
		return "matched", nil
	case observation.BlockTime.Before(payment.CreatedAt.Truncate(time.Second)):
		return "early", nil
	case observation.BlockTime.After(payment.ExpiresAt):
		return "late", nil
	case payment.Status == entity.PaymentConfirmed:
		return "duplicate", nil
	case !strings.EqualFold(transfer.Sender, payment.PayerAddress):
		return "unexpected_sender", nil
	case amount.Cmp(want) < 0:
		return "underpaid", nil
	case amount.Cmp(want) > 0:
		return "overpaid", nil
	default:
		return "duplicate", nil
	}
}
