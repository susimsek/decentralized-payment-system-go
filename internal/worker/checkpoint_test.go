package worker

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

type testCheckpointProbe struct {
	called chan struct{}
	err    error
}

func (p *testCheckpointProbe) Ready(context.Context) error {
	select {
	case p.called <- struct{}{}:
	default:
	}
	return p.err
}

func TestCheckpointMonitorRunsAndStops(t *testing.T) {
	var logs bytes.Buffer
	probe := &testCheckpointProbe{called: make(chan struct{}, 1), err: checkpoint.ErrFrozen}
	monitor := NewCheckpointMonitor(probe, time.Hour, slog.New(slog.NewJSONHandler(&logs, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); monitor.Run(ctx) }()
	select {
	case <-probe.called:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("checkpoint was not checked")
	}
	// The probe signal occurs before logging, so wait for shutdown before reading logs.
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("checkpoint monitor did not stop")
	}
}

func TestCheckpointMonitorLogsFrozenState(t *testing.T) {
	var logs bytes.Buffer
	probe := &testCheckpointProbe{called: make(chan struct{}, 1), err: checkpoint.ErrFrozen}
	ctx, cancel := context.WithCancel(context.Background())
	monitor := NewCheckpointMonitor(probe, time.Millisecond, slog.New(slog.NewJSONHandler(&logs, nil)))
	done := make(chan struct{})
	go func() { defer close(done); monitor.Run(ctx) }()
	<-probe.called
	// Wait until another invocation so the first failure has been logged.
	select {
	case <-probe.called:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("checkpoint monitor did not retry")
	}
	cancel()
	<-done
	if !strings.Contains(logs.String(), "checkpoint verification failed") {
		t.Fatalf("checkpoint log = %s", logs.String())
	}
}
