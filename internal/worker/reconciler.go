package worker

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

type Reconciler struct {
	payments *service.Payments
	interval time.Duration
	logger   *slog.Logger
}

func NewReconciler(payments *service.Payments, interval time.Duration, logger *slog.Logger) *Reconciler {
	return &Reconciler{payments: payments, interval: interval, logger: logger}
}

func (r *Reconciler) Run(ctx context.Context) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		if err := r.payments.Reconcile(ctx); err != nil && ctx.Err() == nil {
			r.logger.ErrorContext(ctx, "payment reconciliation failed", "error_type", fmt.Sprintf("%T", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
