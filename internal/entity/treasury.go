package entity

import (
	"time"

	"github.com/google/uuid"
)

type TreasuryChallenge struct {
	ID         uuid.UUID `gorm:"type:uuid;primaryKey"`
	AccountID  uuid.UUID `gorm:"type:uuid;not null"`
	Livemode   bool      `gorm:"not null"`
	ChainID    uint64    `gorm:"not null"`
	Address    string    `gorm:"not null"`
	Message    string    `gorm:"not null"`
	ExpiresAt  time.Time `gorm:"not null"`
	ConsumedAt *time.Time
	CreatedAt  time.Time
}

type Treasury struct {
	ID          uuid.UUID `gorm:"type:uuid;primaryKey"`
	AccountID   uuid.UUID `gorm:"type:uuid;not null"`
	Livemode    bool      `gorm:"not null"`
	ChainID     uint64    `gorm:"not null"`
	Address     string    `gorm:"not null"`
	Status      string    `gorm:"not null"`
	EffectiveAt time.Time `gorm:"not null"`
	CreatedAt   time.Time
}

type TreasuryEvent struct {
	ID         uint64     `gorm:"primaryKey;autoIncrement"`
	TreasuryID uuid.UUID  `gorm:"type:uuid;not null"`
	ActorKeyID *uuid.UUID `gorm:"type:uuid"`
	Action     string     `gorm:"not null"`
	CreatedAt  time.Time
}
