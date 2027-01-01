package worker

import (
	"context"
	"log/slog"
	"time"

	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
)

type TreasuryActivator interface {
	ActivateDue(context.Context, uint64, bool) error
}

type TreasuryWorker struct {
	store    TreasuryActivator
	chainID  uint64
	live     bool
	interval time.Duration
	logger   *slog.Logger
}

func NewTreasuryWorker(store TreasuryActivator, chainID uint64, live bool, interval time.Duration, logger *slog.Logger) *TreasuryWorker {
	return &TreasuryWorker{store: store, chainID: chainID, live: live, interval: interval, logger: logger}
}
func (w *TreasuryWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		if err := w.store.ActivateDue(ctx, w.chainID, w.live); err != nil && ctx.Err() == nil {
			diagnostic.Log(ctx, w.logger, "treasury activation failed", diagnostic.Wrap("postgresql", "activate pending treasuries", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
