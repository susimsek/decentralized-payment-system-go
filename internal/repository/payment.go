package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Payments struct{ db *gorm.DB }

const paymentIDCondition = "id = ?"

func NewPayments(db *gorm.DB) *Payments { return &Payments{db: db} }

func (r *Payments) Create(ctx context.Context, payment *entity.Payment) (bool, error) {
	created := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		// The unique key serializes competing inserts; READ COMMITTED lets the next
		// statement see the winning transaction after ON CONFLICT waits for it.
		result := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "idempotency_key"}}, DoNothing: true,
		}).Create(payment)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			var existing entity.Payment
			if err := tx.Where("idempotency_key = ?", payment.IdempotencyKey).First(&existing).Error; err != nil {
				return err
			}
			*payment = existing
			return completeIdempotency(ctx, tx, existing)
		}
		if err := tx.Create(&entity.PaymentEvent{
			PaymentID: payment.ID, ToStatus: entity.PaymentPending, Reason: "payment_created",
		}).Error; err != nil {
			return err
		}
		created = true
		return completeIdempotency(ctx, tx, *payment)
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		if claim := idempotency.FromContext(ctx); claim != nil {
			claim.Response = nil
		}
	}
	return created && err == nil, err
}

func (r *Payments) Get(ctx context.Context, id uuid.UUID) (entity.Payment, error) {
	var payment entity.Payment
	err := r.db.WithContext(ctx).First(&payment, paymentIDCondition, id).Error
	return payment, err
}

func (r *Payments) ByIdempotencyKey(ctx context.Context, key string) (entity.Payment, error) {
	var payment entity.Payment
	err := r.db.WithContext(ctx).First(&payment, "idempotency_key = ?", key).Error
	return payment, err
}

func (r *Payments) AttachTransaction(ctx context.Context, id uuid.UUID, txHash string) error {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return attachTransaction(ctx, tx, id, txHash)
	})
	if err != nil {
		if claim := idempotency.FromContext(ctx); claim != nil {
			claim.Response = nil
		}
	}
	return err
}

func attachTransaction(ctx context.Context, tx *gorm.DB, id uuid.UUID, txHash string) error {
	if err := lockIdempotency(ctx, tx); err != nil {
		return err
	}
	var payment entity.Payment
	if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).First(&payment, paymentIDCondition, id).Error; err != nil {
		return err
	}
	if payment.Status == entity.PaymentSubmitted && payment.TransactionHash != nil && *payment.TransactionHash == txHash {
		return completeIdempotency(ctx, tx, payment)
	}
	if payment.Status != entity.PaymentPending {
		return fmt.Errorf("payment cannot accept a transaction while %s", payment.Status)
	}
	if err := tx.Model(&payment).Updates(map[string]any{
		"status": entity.PaymentSubmitted, "transaction_hash": txHash, "receipt_block_hash": nil,
	}).Error; err != nil {
		return err
	}
	if err := tx.Create(&entity.PaymentEvent{
		PaymentID: id, FromStatus: entity.PaymentPending, ToStatus: entity.PaymentSubmitted, Reason: "transaction_attached",
	}).Error; err != nil {
		return err
	}
	if idempotency.FromContext(ctx) != nil {
		var updated entity.Payment
		if err := tx.First(&updated, paymentIDCondition, id).Error; err != nil {
			return err
		}
		payment = updated
	}
	return completeIdempotency(ctx, tx, payment)
}

func (r *Payments) ReconciliationBatch(ctx context.Context, limit int) ([]entity.Payment, error) {
	var payments []entity.Payment
	err := r.db.WithContext(ctx).
		Where("status IN ?", []string{entity.PaymentSubmitted, entity.PaymentConfirmed, entity.PaymentFailed, entity.PaymentReorged}).
		Order("updated_at ASC").Limit(limit).Find(&payments).Error
	return payments, err
}

func (r *Payments) SetChainState(ctx context.Context, expected entity.Payment, status, blockHash, reason string, finalized bool, anchor *checkpoint.State) (bool, error) {
	applied := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		allowed, err := checkpointAllowsUpdate(tx, expected, status, blockHash, finalized, anchor)
		if err != nil || !allowed {
			return err
		}
		var payment entity.Payment
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).First(&payment, paymentIDCondition, expected.ID).Error; err != nil {
			return err
		}
		if !sameReconciliationSnapshot(payment, expected) {
			return nil
		}
		if err := writeChainState(tx, payment, status, blockHash, reason, finalized); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied && err == nil, err
}

func checkpointAllowsUpdate(tx *gorm.DB, expected entity.Payment, status, blockHash string, finalized bool, anchor *checkpoint.State) (bool, error) {
	if anchor == nil {
		if finalized && (!expected.FinalityVerified || expected.Status != status || value(expected.ReceiptBlockHash) != blockHash) {
			return false, checkpoint.ErrConcurrent
		}
		return true, nil
	}
	var current entity.ChainCheckpoint
	if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&current, "chain_id = ?", expected.ChainID).Error; err != nil {
		return false, err
	}
	return !current.Frozen && current.Revision == anchor.Revision && current.ChainID == anchor.ChainID &&
		current.Initialized == anchor.Initialized && current.BlockNumber == anchor.Height &&
		(!current.Initialized || current.BlockHash == anchor.Hash.Hex()) && (!finalized || current.Initialized), nil
}

func writeChainState(tx *gorm.DB, payment entity.Payment, status, blockHash, reason string, finalized bool) error {
	updates := map[string]any{"reconciliation_version": gorm.Expr("reconciliation_version + 1"), "updated_at": gorm.Expr("CURRENT_TIMESTAMP"), "finality_verified": finalized}
	if payment.Status == status && value(payment.ReceiptBlockHash) == blockHash {
		return tx.Model(&payment).Updates(updates).Error
	}
	updates["status"] = status
	updates["receipt_block_hash"] = nullable(blockHash)
	if err := tx.Model(&payment).Updates(updates).Error; err != nil {
		return err
	}
	return tx.Create(&entity.PaymentEvent{PaymentID: payment.ID, FromStatus: payment.Status, ToStatus: status, Reason: reason}).Error
}

func sameReconciliationSnapshot(current, expected entity.Payment) bool {
	return current.ReconciliationVersion == expected.ReconciliationVersion && current.FinalityVerified == expected.FinalityVerified && current.Status == expected.Status &&
		value(current.ReceiptBlockHash) == value(expected.ReceiptBlockHash) && value(current.TransactionHash) == value(expected.TransactionHash)
}

func IsNotFound(err error) bool { return errors.Is(err, gorm.ErrRecordNotFound) }

func IsConflict(err error) bool { return errors.Is(err, gorm.ErrDuplicatedKey) }

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func value(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
