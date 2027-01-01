package service

import (
	"context"
	"errors"
	"net/mail"
	"strings"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

var ErrInvalidOperatorRequest = errors.New("invalid operator request")

type OperatorStore interface {
	ProvisionDetailedAccount(context.Context, tenancy.AccountDetails) (entity.Account, []repository.IssuedKey, error)
	RecoverAccountKeyWithOptions(context.Context, uuid.UUID, bool, string, string, bool) (repository.IssuedKey, error)
	SetLiveAccess(context.Context, uuid.UUID, bool, string) (entity.Account, *repository.IssuedKey, error)
}

type Operator struct{ store OperatorStore }

func NewOperator(store OperatorStore) *Operator { return &Operator{store: store} }

func validBounded(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && len(value) <= limit
}

func (s *Operator) CreateAccount(ctx context.Context, details tenancy.AccountDetails) (entity.Account, []repository.IssuedKey, error) {
	address, err := mail.ParseAddress(details.ContactEmail)
	if err != nil || address.Address != details.ContactEmail || !validBounded(details.Name, 200) || !validBounded(details.ContactName, 200) || !validBounded(details.ContactEmail, 254) || !validBounded(details.ReviewReference, 200) || !validBounded(details.ReviewedBy, 200) || details.ReviewedAt.IsZero() || !validBounded(details.Reason, 1024) {
		return entity.Account{}, nil, ErrInvalidOperatorRequest
	}
	return s.store.ProvisionDetailedAccount(ctx, details)
}

func (s *Operator) RecoverKey(ctx context.Context, account uuid.UUID, live bool, name, reason string, revoke bool) (repository.IssuedKey, error) {
	if account == uuid.Nil || len(name) > 200 || !validBounded(reason, 1024) {
		return repository.IssuedKey{}, ErrInvalidOperatorRequest
	}
	return s.store.RecoverAccountKeyWithOptions(ctx, account, live, name, reason, revoke)
}

func (s *Operator) SetLiveAccess(ctx context.Context, account uuid.UUID, enabled bool, reason string) (entity.Account, *repository.IssuedKey, error) {
	if account == uuid.Nil || !validBounded(reason, 1024) {
		return entity.Account{}, nil, ErrInvalidOperatorRequest
	}
	return s.store.SetLiveAccess(ctx, account, enabled, reason)
}
