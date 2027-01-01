package controller

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

func TestFrozenChainUsesLocalized400Problem(t *testing.T) {
	for _, tc := range []struct{ lang, title string }{{"en", "Chain Frozen"}, {"tr", "Ödeme Ağı Donduruldu"}} {
		t.Run(tc.lang, func(t *testing.T) {
			id := uuid.New()
			store := newControllerStore()
			store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending}
			app := newTestServer(service.NewPayments(store, &controllerChain{err: checkpoint.ErrFrozen}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }).Handler()
			req := httptest.NewRequest(http.MethodPost, "/v1/payments/"+id.String()+"/transaction", strings.NewReader(`{"transactionHash":"0x`+strings.Repeat("a", 64)+`"}`))
			req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Language", tc.lang)
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != 400 || problem.Code != "CHAIN_FROZEN" || problem.Title != tc.title || res.Header.Get("Retry-After") != "" || res.Header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("status=%d problem=%#v headers=%v", res.StatusCode, problem, res.Header)
			}
		})
	}
}

func TestChainTimeoutUsesLocalized503Problem(t *testing.T) {
	for _, tc := range []struct{ language, title string }{{"en", "Chain Unavailable"}, {"tr", "Ağ Kullanılamıyor"}} {
		t.Run(tc.language, func(t *testing.T) {
			store := newControllerStore()
			id := uuid.New()
			store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending}
			server := newTestServer(service.NewPayments(store, &controllerChain{err: context.DeadlineExceeded}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
			request := httptest.NewRequest(http.MethodPost, "/v1/payments/"+id.String()+"/transaction", strings.NewReader(`{"transactionHash":"0x`+strings.Repeat("a", 64)+`"}`))
			request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Accept-Language", tc.language)
			response, err := server.Handler().Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusServiceUnavailable || problem.Code != "CHAIN_UNAVAILABLE" || problem.Title != tc.title || response.Header.Get("Content-Type") != "application/problem+json" || response.Header.Get("Retry-After") != "1" {
				t.Fatalf("response = %d %#v", response.StatusCode, problem)
			}
		})
	}
}

func TestEVMConnectionFailureCanRetrySameIdempotencyKey(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &atomicControllerStore{controllerStore: newControllerStore(), keys: keys}
	id := uuid.New()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending}
	client := &controllerChain{err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}}
	server := newTestServer(service.NewPayments(store, client, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys))
	app := server.Handler()
	request := func() *http.Response {
		req := httptest.NewRequest(http.MethodPost, "/v1/payments/"+id.String()+"/transaction", strings.NewReader(`{"transactionHash":"0x`+strings.Repeat("a", 64)+`"}`))
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "retry-connection")
		response, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	first := request()
	if first.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("first status = %d", first.StatusCode)
	}
	_ = first.Body.Close()
	client.err = nil
	second := request()
	defer func() { _ = second.Body.Close() }()
	if second.StatusCode != http.StatusOK || second.Header.Get("Idempotent-Replayed") != "" {
		t.Fatalf("retry = %d replay %q", second.StatusCode, second.Header.Get("Idempotent-Replayed"))
	}
}
