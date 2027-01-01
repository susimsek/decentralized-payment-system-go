package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
)

func TestPaymentIntentExpiry(t *testing.T) {
	store := newPaymentStore()
	chain := &chainClient{}
	payments := NewPayments(store, chain, 31337, 2)
	payments.SetIntentTTL(10 * time.Minute)
	before := time.Now()
	payment, err := payments.Create(context.Background(), CreatePayment{IdempotencyKey: "expiry-test-key", Payer: testPayer, Recipient: testRecipient, AmountWei: "10"})
	if err != nil {
		t.Fatal(err)
	}
	if payment.ExpiresAt.Before(before.Add(10*time.Minute)) || payment.ExpiresAt.After(time.Now().Add(10*time.Minute)) {
		t.Fatalf("expiry = %v", payment.ExpiresAt)
	}
	payment.ExpiresAt = time.Now().Add(-time.Second)
	store.payments[payment.ID] = payment
	if _, err := payments.Submit(context.Background(), payment.ID, "0x"+strings.Repeat("a", 64)); !errors.Is(err, ErrPaymentExpired) {
		t.Fatalf("expired submit: %v", err)
	}
	if chain.verified {
		t.Fatal("expired payment must not verify transaction")
	}
	payment.ExpiresAt = time.Now().Add(time.Minute)
	store.payments[payment.ID] = payment
	store.attachErr = repository.ErrPaymentExpired
	if _, err := payments.Submit(context.Background(), payment.ID, "0x"+strings.Repeat("a", 64)); !errors.Is(err, ErrPaymentExpired) {
		t.Fatalf("expiry during verification: %v", err)
	}
	current := store.payments[payment.ID]
	if current.Status != entity.PaymentPending || current.TransactionHash != nil {
		t.Fatalf("payment changed: %#v", current)
	}
}

func TestPaymentAlreadySubmittedRemainsReplayableAfterExpiry(t *testing.T) {
	store := newPaymentStore()
	id, hash := uuid.New(), "0x"+strings.Repeat("a", 64)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &hash, ExpiresAt: time.Now().Add(-time.Hour)}
	got, err := NewPayments(store, &chainClient{}, 31337, 2).Submit(context.Background(), id, hash)
	if err != nil || got.Status != entity.PaymentSubmitted {
		t.Fatalf("replay: %#v, %v", got, err)
	}
}
