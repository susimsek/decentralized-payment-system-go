package worker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"gorm.io/gorm"
)

type workerStore struct {
	called chan struct{}
	err    error
}

func (s *workerStore) Create(context.Context, *entity.Payment) (bool, error) { return true, nil }
func (s *workerStore) Get(context.Context, uuid.UUID) (entity.Payment, error) {
	return entity.Payment{}, gorm.ErrRecordNotFound
}
func (s *workerStore) ByIdempotencyKey(context.Context, string) (entity.Payment, error) {
	return entity.Payment{}, gorm.ErrRecordNotFound
}
func (s *workerStore) AttachTransaction(context.Context, uuid.UUID, string) error { return nil }
func (s *workerStore) ReconciliationBatch(context.Context, int) ([]entity.Payment, error) {
	select {
	case s.called <- struct{}{}:
	default:
	}
	return nil, s.err
}
func (s *workerStore) SetChainState(context.Context, entity.Payment, string, string, string, bool, *checkpoint.State) (bool, error) {
	return true, nil
}

type workerChain struct{}

func (workerChain) VerifyTransfer(context.Context, string, string, string, string) error { return nil }
func (workerChain) Reconcile(context.Context, string, uint64) (string, string, string, *checkpoint.State, error) {
	return entity.PaymentConfirmed, "", "", &checkpoint.State{Initialized: true}, nil
}

func TestReconcilerRunsImmediatelyAndStopsOnCancellation(t *testing.T) {
	store := &workerStore{called: make(chan struct{}, 1)}
	payments := service.NewPayments(store, workerChain{}, 31337, 2)
	reconciler := NewReconciler(payments, time.Hour, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		reconciler.Run(ctx)
		close(done)
	}()
	select {
	case <-store.called:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("reconciliation did not run immediately")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reconciler did not stop after cancellation")
	}
}

func TestReconcilerLogsAndContinuesAfterStoreFailure(t *testing.T) {
	var output bytes.Buffer
	store := &workerStore{called: make(chan struct{}, 1), err: errors.New("database unavailable")}
	payments := service.NewPayments(store, workerChain{}, 31337, 2)
	reconciler := NewReconciler(payments, time.Hour, slog.New(slog.NewJSONHandler(&output, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		reconciler.Run(ctx)
		close(done)
	}()
	select {
	case <-store.called:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("failed reconciliation did not run")
	}
	cancel()
	<-done
	if output.Len() == 0 || !bytes.Contains(output.Bytes(), []byte("payment reconciliation failed")) {
		t.Fatalf("failure log = %q", output.String())
	}
}
