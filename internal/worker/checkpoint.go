package worker

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/telemetry"
)

type checkpointProbe interface{ Ready(context.Context) error }

type CheckpointMonitor struct {
	probe    checkpointProbe
	interval time.Duration
	logger   *slog.Logger
}

func NewCheckpointMonitor(probe checkpointProbe, interval time.Duration, logger *slog.Logger) *CheckpointMonitor {
	return &CheckpointMonitor{probe: probe, interval: interval, logger: logger}
}

func (m *CheckpointMonitor) Run(ctx context.Context) {
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	for {
		attempt, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := m.probe.Ready(attempt)
		cancel()
		if err != nil && ctx.Err() == nil {
			reason := "unavailable"
			if errors.Is(err, checkpoint.ErrFrozen) {
				reason = "frozen"
			} else if errors.Is(err, checkpoint.ErrStale) {
				reason = "stale"
			}
			telemetry.RecordCheckpointIssue(ctx, reason)
			if _, ok := errors.AsType[*diagnostic.Error](err); !ok {
				err = diagnostic.Wrap("evm_rpc", "verify finalized checkpoint", err)
			}
			diagnostic.Log(ctx, m.logger, "checkpoint verification failed", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
