package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

func TestDiscoveryKeepsLaterTransfersAfterPaymentCompletion(t *testing.T) {
	for _, status := range []string{entity.PaymentPending, entity.PaymentConfirmed, entity.PaymentExpired} {
		t.Run(status, func(t *testing.T) {
			height, address := uint64(10), testRecipient
			created := time.Unix(1000, 0)
			payment := entity.Payment{ID: uuid.New(), ChainID: 31337, Status: status, DepositAddress: &address, DiscoveryNextBlock: &height, PayerAddress: testPayer, AmountWei: "10", CreatedAt: created, ExpiresAt: created.Add(time.Minute)}
			scan := chain.NativeScan{BlockNumber: height, BlockHash: "0x" + strings.Repeat("a", 64), BlockTime: created.Add(2 * time.Minute), Anchor: checkpoint.State{ChainID: 31337, Height: height, Initialized: true}, Transfers: []chain.NativeTransfer{
				{Hash: "0x" + strings.Repeat("b", 64), Sender: testPayer, AmountWei: "9"},
				{Hash: "0x" + strings.Repeat("c", 64), Sender: testPayer, AmountWei: "11"},
			}}
			store := &discoveryTestStore{paymentStore: newPaymentStore()}
			client := &discoveryTestChain{chainClient: &chainClient{}, scan: scan}
			more, err := NewPayments(store, client, 31337, 2).scanPayment(context.Background(), store, client, payment)
			if err != nil || len(store.results) != 1 || len(store.results[0].Transfers) != 2 || store.results[0].TransactionHash != "" {
				t.Fatalf("scan = %v, %#v, %v", more, store.results, err)
			}
			if more != (status != entity.PaymentPending) {
				t.Fatalf("continue = %v for %s", more, status)
			}
		})
	}
}
