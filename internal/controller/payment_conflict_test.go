package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"gorm.io/gorm"
)

type duplicateTransactionStore struct{ *controllerStore }

func (s duplicateTransactionStore) AttachTransaction(context.Context, uuid.UUID, string) error {
	return gorm.ErrDuplicatedKey
}

type conflictCase struct {
	name, code, enTitle, enDetail, trTitle, trDetail string
	state                                            string
	chainErr                                         error
	duplicate                                        bool
}

func TestPaymentConflictResponses(t *testing.T) {
	for _, tc := range []conflictCase{
		{"state", "PAYMENT_UNEXPECTED_STATE", "Payment State Invalid", "The payment's current state does not allow this operation.", "Ödeme Durumu Geçersiz", "Ödemenin mevcut durumu bu işleme izin vermiyor.", entity.PaymentConfirmed, nil, false},
		{"not yet visible", "TRANSACTION_NOT_FOUND", "Transaction Not Found", "The transaction is not yet visible on the configured network. Retry after it is broadcast.", "İşlem Bulunamadı", "İşlem henüz yapılandırılmış ağda görünmüyor. Ağa gönderildikten sonra tekrar deneyin.", entity.PaymentPending, chain.ErrTransactionNotFound, false},
		{"already used", "TRANSACTION_ALREADY_USED", "Transaction Already Used", "This transaction is already attached to a payment.", "İşlem Zaten Kullanılmış", "Bu işlem zaten bir ödemeye eklenmiş.", entity.PaymentPending, nil, true},
	} {
		for _, locale := range []string{"en", "tr"} {
			t.Run(tc.name+"/"+locale, func(t *testing.T) {
				assertPaymentConflict(t, tc, locale)
			})
		}
	}
}

func assertPaymentConflict(t *testing.T, tc conflictCase, locale string) {
	t.Helper()
	id := uuid.New()
	store := newControllerStore()
	store.payments[id] = entity.Payment{ID: id, Status: tc.state}
	var paymentStore service.PaymentStore = store
	if tc.duplicate {
		paymentStore = duplicateTransactionStore{store}
	}
	app := newTestServer(service.NewPayments(paymentStore, &controllerChain{err: tc.chainErr}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }).Handler()
	request := httptest.NewRequest(http.MethodPost, "/v1/payments/"+id.String()+"/transaction", strings.NewReader(`{"transactionHash":"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`))
	request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept-Language", locale)
	response, err := app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var problem Problem
	if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	title, detail := tc.enTitle, tc.enDetail
	if locale == "tr" {
		title, detail = tc.trTitle, tc.trDetail
	}
	if response.StatusCode != 400 || problem.Status != 400 || problem.Code != tc.code || problem.Title != title || problem.Detail != detail || problem.Type != "about:blank" || !strings.HasPrefix(response.Header.Get("Content-Type"), "application/problem+json") {
		t.Fatalf("status=%d problem=%+v", response.StatusCode, problem)
	}
}

func TestPaymentConflictDocumentation(t *testing.T) {
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }).Handler()
	response, err := app.Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	description := doc.Paths["/v1/payments/{id}/transaction"]["post"].Description
	for _, code := range []string{"PAYMENT_UNEXPECTED_STATE", "TRANSACTION_NOT_FOUND", "TRANSACTION_ALREADY_USED", "IDEMPOTENCY_KEY_REUSED"} {
		if !strings.Contains(description, code) {
			t.Errorf("operation description missing %s", code)
		}
	}
}
