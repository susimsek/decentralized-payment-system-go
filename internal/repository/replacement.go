package repository

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrReplacementConflict = errors.New("replacement candidate already exists or payment cannot be replaced")

type paymentHashClaim struct {
	TransactionHash string `gorm:"primaryKey"`
	PaymentID       uuid.UUID
}

func (paymentHashClaim) TableName() string { return "payment_transaction_hashes" }

func claimPaymentHash(tx *gorm.DB, id uuid.UUID, hash string) error {
	claim := paymentHashClaim{TransactionHash: hash, PaymentID: id}
	result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&claim)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		return nil
	}
	var existing paymentHashClaim
	if err := tx.First(&existing, "transaction_hash = ?", hash).Error; err != nil {
		return err
	}
	if existing.PaymentID != id {
		return gorm.ErrDuplicatedKey
	}
	return nil
}

// SetReplacementCandidate persists one current, replaceable hint with its
// idempotency response. Unverified hints do not reserve a transaction hash.
func (r *Payments) SetReplacementCandidate(ctx context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	var payment entity.Payment
	principal, err := tenancy.FromContext(ctx)
	if err != nil {
		return payment, err
	}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		if err := tx.Where("account_id = ? AND livemode = ?", principal.Scope.AccountID, principal.Scope.LiveMode).Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).First(&payment, paymentIDCondition, id).Error; err != nil {
			return err
		}
		if payment.Status != entity.PaymentSubmitted || payment.TransactionHash == nil || payment.TransactionNonce == nil || *payment.TransactionHash == hash {
			return ErrReplacementConflict
		}
		if payment.ReplacementHash == nil || *payment.ReplacementHash != hash {
			if err := tx.Model(&payment).Updates(map[string]any{"replacement_hash": hash, "reconciliation_version": gorm.Expr("reconciliation_version + 1")}).Error; err != nil {
				return err
			}
			payment.ReplacementHash = &hash
			payment.ReconciliationVersion++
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

// ResolveReplacement fences the verified observation with the checkpoint and
// exact row snapshot. A successful matching hash is claimed atomically with the
// payment transition; the original hash remains claimed to this payment.
func (r *Payments) ResolveReplacement(ctx context.Context, expected entity.Payment, pays bool, blockHash string, anchor checkpoint.State) (bool, error) {
	applied := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		allowed, err := checkpointMatches(tx, expected.ChainID, anchor, true)
		if err != nil || !allowed {
			return err
		}
		var payment entity.Payment
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).First(&payment, paymentIDCondition, expected.ID).Error; err != nil {
			return err
		}
		if !sameReconciliationSnapshot(payment, expected) || payment.Status != entity.PaymentSubmitted || payment.ReplacementHash == nil {
			return nil
		}
		status, reason := entity.PaymentReorged, "transaction_replaced"
		if pays {
			if err := claimPaymentHash(tx, payment.ID, *payment.ReplacementHash); err != nil {
				return err
			}
			status, reason = entity.PaymentConfirmed, "replacement_confirmed"
		}
		if err := writeChainState(tx, payment, status, blockHash, reason, true); err != nil {
			return err
		}
		if pays {
			if err := tx.Model(&payment).Update("transaction_hash", *payment.ReplacementHash).Error; err != nil {
				return err
			}
		}
		applied = true
		return nil
	})
	return applied && err == nil, err
}
