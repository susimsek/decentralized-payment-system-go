package entity

import (
	"time"

	"github.com/google/uuid"
)

type IdempotencyRecord struct {
	Key         string `gorm:"primaryKey"`
	Fingerprint []byte
	Owner       uuid.UUID
	Response    []byte    `gorm:"type:jsonb"`
	CreatedAt   time.Time `gorm:"autoCreateTime:false"`
}

func (IdempotencyRecord) TableName() string { return "idempotency_keys" }
