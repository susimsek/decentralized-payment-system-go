package service

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

func TestReconciliationFollowsReincludedTransaction(t *testing.T) {
	id, txHash, oldBlock := uuid.New(), "transaction", "old-block"
	store := newPaymentStore()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &txHash, ReceiptBlockHash: &oldBlock}
	client := &chainClient{reconcileErr: chain.ErrReceiptNotFound}
	payments := NewPayments(store, client, 31337, 2)
	check := func(status, block string, finalized bool) {
		t.Helper()
		got := store.payments[id]
		if got.Status != status || got.FinalityVerified != finalized || got.ReceiptBlockHash == nil || *got.ReceiptBlockHash != block {
			t.Fatalf("payment = %#v, want %s in %s, finalized %t", got, status, block, finalized)
		}
	}
	if err := payments.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	check(entity.PaymentSubmitted, oldBlock, false)

	client.reconcileErr = nil
	client.status, client.blockHash, client.reason = entity.PaymentSubmitted, "new-block", "awaiting_finality"
	if err := payments.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	check(entity.PaymentSubmitted, "new-block", false)

	client.status, client.reason = entity.PaymentConfirmed, "confirmation_policy_met"
	if err := payments.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	check(entity.PaymentConfirmed, "new-block", true)
}
