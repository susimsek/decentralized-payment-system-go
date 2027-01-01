package entity

import (
	"time"

	"github.com/google/uuid"
)

type Account struct {
	ID                     uuid.UUID `gorm:"type:uuid;primaryKey"`
	Name                   string
	Active                 bool
	LiveEnabled            bool
	ContactName            string
	ContactEmail           string
	DueDiligenceReference  string
	DueDiligenceReviewedBy string
	DueDiligenceReviewedAt *time.Time
	CreatedAt              time.Time
}

type APIKey struct {
	ID          uuid.UUID `gorm:"type:uuid;primaryKey"`
	AccountID   uuid.UUID `gorm:"type:uuid;not null"`
	Livemode    bool
	Kind        string
	KeyHash     []byte
	Prefix      string
	LastFour    string
	Name        string
	Permissions []byte `gorm:"type:jsonb"`
	CreatedAt   time.Time
	ExpiresAt   *time.Time
	RevokedAt   *time.Time
}

func (APIKey) TableName() string { return "api_keys" }

type AccountAudit struct {
	ID           uint64     `gorm:"primaryKey;autoIncrement"`
	AccountID    uuid.UUID  `gorm:"type:uuid;not null"`
	Livemode     bool       `gorm:"not null"`
	ActorKeyID   *uuid.UUID `gorm:"type:uuid"`
	Action       string     `gorm:"not null"`
	Reason       string     `gorm:"not null"`
	KeyID        *uuid.UUID `gorm:"type:uuid"`
	RelatedKeyID *uuid.UUID `gorm:"type:uuid"`
	CreatedAt    time.Time
}
