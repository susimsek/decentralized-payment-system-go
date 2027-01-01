package controller

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

func TestDiscoveryPaymentResponseDistinguishesTreasuryAndDeposit(t *testing.T) {
	treasury := "0x1111111111111111111111111111111111111111"
	deposit := "0x2222222222222222222222222222222222222222"
	factory := "0x3333333333333333333333333333333333333333"
	salt := "0x" + strings.Repeat("a", 64)
	payment := entity.Payment{RecipientAddress: treasury, DepositAddress: &deposit, DepositFactory: &factory, DepositSalt: &salt, Status: entity.PaymentExpired}
	body, err := json.Marshal(output(payment, "").Body)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"recipientAddress": treasury, "depositAddress": deposit, "depositFactory": factory, "depositSalt": salt, "status": "expired"} {
		if decoded[name] != value {
			t.Errorf("%s = %v, want %s", name, decoded[name], value)
		}
	}
	payment.DepositAddress, payment.DepositFactory, payment.DepositSalt = nil, nil, nil
	body, err = json.Marshal(output(payment, "").Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "depositAddress") || strings.Contains(string(body), "depositFactory") || strings.Contains(string(body), "depositSalt") {
		t.Fatalf("direct payment includes discovery fields: %s", body)
	}
}
