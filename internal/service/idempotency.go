package service

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
)

type Idempotency struct{ store idempotency.Store }

func NewIdempotency(store idempotency.Store) *Idempotency { return &Idempotency{store: store} }

func (s *Idempotency) Acquire(ctx context.Context, key, method, target string, body []byte) (idempotency.Outcome, *idempotency.Claim, *idempotency.Response, error) {
	owner := uuid.New()
	outcome, response, err := s.store.Acquire(ctx, key, idempotency.Fingerprint(method, target, body), owner)
	return outcome, &idempotency.Claim{Key: key, Owner: owner}, response, err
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
