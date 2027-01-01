package controller

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

func TestExpiredPaymentProblemIsLocalized(t *testing.T) {
	for _, tc := range []struct{ language, title, detail string }{
		{"en", "Payment Expired", "The payment intent has expired; create a new payment intent."},
		{"tr", "Ödemenin Süresi Doldu", "Ödeme talebinin süresi doldu; yeni bir ödeme talebi oluşturun."},
	} {
		t.Run(tc.language, func(t *testing.T) {
			id := uuid.New()
			store := newControllerStore()
			store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending, ExpiresAt: time.Now().Add(-time.Minute)}
			app := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }).Handler()
			req := httptest.NewRequest("POST", "/v1/payments/"+id.String()+"/transaction", strings.NewReader(`{"transactionHash":"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`))
			req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Language", tc.language)
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != 400 || problem.Code != "PAYMENT_EXPIRED" || problem.Title != tc.title || problem.Detail != tc.detail {
				t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
			}
		})
	}
}
