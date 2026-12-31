package entity

import (
	"time"

	"github.com/google/uuid"
)

const (
	PaymentPending   = "pending"
	PaymentSubmitted = "submitted"
	PaymentConfirmed = "confirmed"
	PaymentFailed    = "failed"
	PaymentReorged   = "reorged"
)

type Payment struct {
	ID uuid.UUID `gorm:"type:uuid;primaryKey"`
	// IdempotencyKey is an internal per-creation token; client keys live in idempotency_keys.
	IdempotencyKey        string    `gorm:"size:128;not null;uniqueIndex"`
	ChainID               uint64    `gorm:"not null;index"`
	PayerAddress          string    `gorm:"size:42;not null;index"`
	RecipientAddress      string    `gorm:"size:42;not null"`
	AmountWei             string    `gorm:"type:numeric(78,0);not null"`
	Status                string    `gorm:"size:16;not null;index"`
	TransactionHash       *string   `gorm:"size:66;uniqueIndex"`
	ReceiptBlockHash      *string   `gorm:"size:66"`
	FinalityVerified      bool      `gorm:"not null;default:false"`
	ReconciliationVersion int64     `gorm:"not null;default:0"`
	CreatedAt             time.Time `gorm:"not null"`
	UpdatedAt             time.Time `gorm:"not null"`
}

type PaymentEvent struct {
	ID         uint64    `gorm:"primaryKey;autoIncrement"`
	PaymentID  uuid.UUID `gorm:"type:uuid;not null;index"`
	FromStatus string    `gorm:"size:16"`
	ToStatus   string    `gorm:"size:16;not null"`
	Reason     string    `gorm:"size:128;not null"`
	CreatedAt  time.Time `gorm:"not null"`
}
