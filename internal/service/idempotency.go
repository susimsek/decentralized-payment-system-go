package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type Idempotency struct{ store idempotency.Store }

func NewIdempotency(store idempotency.Store) *Idempotency { return &Idempotency{store: store} }

func (s *Idempotency) Acquire(ctx context.Context, key, method, target string, body []byte) (idempotency.Outcome, *idempotency.Claim, *idempotency.Response, error) {
	principal, err := tenancy.FromContext(ctx)
	if err != nil {
		return idempotency.InUse, nil, nil, err
	}
	mode := byte(0)
	if principal.Scope.LiveMode {
		mode = 1
	}
	value := append(append(append([]byte(nil), principal.Scope.AccountID[:]...), mode), []byte(key)...)
	digest := sha256.Sum256(value)
	key = hex.EncodeToString(digest[:])
	owner := uuid.New()
	outcome, response, err := s.store.Acquire(ctx, key, idempotency.Fingerprint(method, target, body), owner)
	return outcome, &idempotency.Claim{Key: key, Owner: owner}, response, err
}

// AcquireOperator uses a separate namespace from all merchant account keys.
func (s *Idempotency) AcquireOperator(ctx context.Context, key, method, target string, body []byte) (idempotency.Outcome, *idempotency.Claim, *idempotency.Response, error) {
	digest := sha256.Sum256(append([]byte("operator\x00"), []byte(key)...))
	scoped := hex.EncodeToString(digest[:])
	owner := uuid.New()
	outcome, response, err := s.store.Acquire(ctx, scoped, idempotency.Fingerprint(method, target, body), owner)
	return outcome, &idempotency.Claim{Key: scoped, Owner: owner}, response, err
}

func (s *Idempotency) Save(ctx context.Context, claim *idempotency.Claim, response idempotency.Response) (bool, error) {
	return s.store.Save(ctx, claim, response)
}

func (s *Idempotency) Release(ctx context.Context, claim *idempotency.Claim) error {
	return s.store.Release(ctx, claim)
}

func (s *Idempotency) Prune(ctx context.Context) error { return s.store.Prune(ctx) }

func (s *Idempotency) RunPruner(ctx context.Context) {
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Prune(ctx); err != nil {
				diagnostic.Log(ctx, slog.Default(), "idempotency cleanup failed", diagnostic.Wrap("postgresql", "prune idempotency keys", err))
			}
		}
	}
}
