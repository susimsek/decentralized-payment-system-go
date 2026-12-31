package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Payments struct{ db *gorm.DB }

const paymentIDCondition = "id = ?"

func NewPayments(db *gorm.DB) *Payments { return &Payments{db: db} }

func (r *Payments) Create(ctx context.Context, payment *entity.Payment) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(payment).Error; err != nil {
			return err
		}
		return tx.Create(&entity.PaymentEvent{
			PaymentID: payment.ID, ToStatus: entity.PaymentPending, Reason: "payment_created",
		}).Error
	})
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
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var payment entity.Payment
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).First(&payment, paymentIDCondition, id).Error; err != nil {
			return err
		}
		if payment.Status == entity.PaymentSubmitted && payment.TransactionHash != nil && *payment.TransactionHash == txHash {
			return nil
		}
		if payment.Status != entity.PaymentPending {
			return fmt.Errorf("payment cannot accept a transaction while %s", payment.Status)
		}
		if err := tx.Model(&payment).Updates(map[string]any{
			"status": entity.PaymentSubmitted, "transaction_hash": txHash, "receipt_block_hash": nil,
		}).Error; err != nil {
			return err
		}
		return tx.Create(&entity.PaymentEvent{
			PaymentID: id, FromStatus: entity.PaymentPending, ToStatus: entity.PaymentSubmitted,
			Reason: "transaction_attached",
		}).Error
	})
}

func (r *Payments) ReconciliationBatch(ctx context.Context, limit int) ([]entity.Payment, error) {
	var payments []entity.Payment
	err := r.db.WithContext(ctx).
		Where("status IN ?", []string{entity.PaymentSubmitted, entity.PaymentConfirmed, entity.PaymentFailed, entity.PaymentReorged}).
		Order("updated_at ASC").Limit(limit).Find(&payments).Error
	return payments, err
}

func (r *Payments) SetChainState(ctx context.Context, id uuid.UUID, status, blockHash, reason string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var payment entity.Payment
		if err := tx.Clauses(clause.Locking{Strength: clause.LockingStrengthUpdate}).First(&payment, paymentIDCondition, id).Error; err != nil {
			return err
		}
		if payment.Status == status && value(payment.ReceiptBlockHash) == blockHash {
			return tx.Model(&payment).Update("updated_at", gorm.Expr("CURRENT_TIMESTAMP")).Error
		}
		if err := tx.Model(&payment).Updates(map[string]any{
			"status": status, "receipt_block_hash": nullable(blockHash),
		}).Error; err != nil {
			return err
		}
		return tx.Create(&entity.PaymentEvent{
			PaymentID: id, FromStatus: payment.Status, ToStatus: status, Reason: reason,
		}).Error
	})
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
