// Package treasury defines account-owned destination and challenge contracts.
package treasury

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	ErrNotFound         = errors.New("treasury not found")
	ErrChallengeInvalid = errors.New("treasury challenge is invalid or expired")
	ErrProofInvalid     = errors.New("treasury ownership proof is invalid")
	ErrChallengeExpired = errors.New("treasury challenge has expired")
	ErrChallengeUsed    = errors.New("treasury challenge has already been used")
	ErrDestination      = errors.New("payment destination is not the active treasury")
	ErrNotConfigured    = errors.New("treasury is not configured")
	ErrNotPending       = errors.New("treasury change is not pending")
	ErrChangePending    = errors.New("treasury change is already pending")
	ErrUnchanged        = errors.New("treasury address is unchanged")
	ErrInvalidPage      = errors.New("invalid treasury page")
)

type Page struct {
	Data    []View `json:"data"`
	HasMore bool   `json:"hasMore"`
}

type ChallengeView struct {
	Message   string    `json:"message"`
	ExpiresAt time.Time `json:"expiresAt" format:"date-time"`
}

type View struct {
	ID          uuid.UUID `json:"id" format:"uuid"`
	ChainID     uint64    `json:"chainId"`
	Address     string    `json:"address"`
	Status      string    `json:"status" enum:"active,pending,replaced,canceled"`
	EffectiveAt time.Time `json:"effectiveAt" format:"date-time"`
	CreatedAt   time.Time `json:"createdAt" format:"date-time"`
}
