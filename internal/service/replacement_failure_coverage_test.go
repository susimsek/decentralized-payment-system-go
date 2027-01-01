package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/gorm"
)

func TestSuggestReplacementDoesNotExposeForeignPaymentOrReuseHash(t *testing.T) {
	id, hash := uuid.New(), "0x"+strings.Repeat("b", 64)
	for _, tc := range []struct {
		name          string
		repoErr, want error
	}{
		{"unknown payment", gorm.ErrRecordNotFound, ErrNotFound},
		{"hash already used", gorm.ErrDuplicatedKey, ErrTransactionAlreadyUsed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &replacementFakeStore{paymentStore: newPaymentStore(), candidateErr: tc.repoErr}
			_, err := NewPayments(store, &chainClient{}, 1, 1).SuggestReplacement(context.Background(), id, hash)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestSuggestReplacementRequiresPersistenceSupport(t *testing.T) {
	base := newPaymentStore()
	_, err := NewPayments(base, &chainClient{}, 1, 1).SuggestReplacement(context.Background(), uuid.New(), "0x"+strings.Repeat("b", 64))
	if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("error = %v", err)
	}
}

func TestReplacementDoesNotSilentlyIgnoreCommitFailure(t *testing.T) {
	base := newPaymentStore()
	id := uuid.New()
	hash, candidate, nonce := "old", "candidate", "12"
	payment := entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &hash, ReplacementHash: &candidate, TransactionNonce: &nonce}
	base.payments[id] = payment
	dbErr := errors.New("database offline")
	store := &replacementFakeStore{paymentStore: base, resolveErr: dbErr}
	client := &replacementFakeChain{chainClient: &chainClient{}, evidence: chain.ReplacementEvidence{Anchor: &checkpoint.State{Initialized: true}, Pays: true, BlockHash: "block"}}
	err := NewPayments(store, client, 1, 1).reconcileReplacement(context.Background(), payment, time.Now())
	if !errors.Is(err, dbErr) || !store.resolved {
		t.Fatalf("error = %v resolved = %v", err, store.resolved)
	}
	if base.payments[id].Status != entity.PaymentSubmitted {
		t.Fatal("failed commit changed payment state")
	}
}
