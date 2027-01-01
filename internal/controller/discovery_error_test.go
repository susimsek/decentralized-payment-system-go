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

type hintControllerStore struct {
	*controllerStore
	hint string
}

func (s *hintControllerStore) SetDiscoveryHint(ctx context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	payment, err := s.Get(ctx, id)
	if err == nil {
		s.hint = hash
	}
	return payment, err
}

func TestAutomaticDiscoveryAcceptsUntrustedHint(t *testing.T) {
	for _, tc := range []struct{ lang, title string }{{"en", "Automatic Payment Discovery"}, {"tr", "Otomatik Ödeme Tespiti"}} {
		t.Run(tc.lang, func(t *testing.T) {
			id := uuid.New()
			address := "0x1111111111111111111111111111111111111111"
			store := &hintControllerStore{controllerStore: newControllerStore()}
			store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending, DepositAddress: &address}
			app := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }).Handler()
			req := httptest.NewRequest("POST", "/v1/payments/"+id.String()+"/transactions", strings.NewReader(`{"transactionHash":"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`))
			req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Language", tc.lang)
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			var response struct {
				Object          string `json:"object"`
				Status          string `json:"status"`
				TransactionHash string `json:"transactionHash"`
			}
			if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != 202 || response.Object != "transaction_submission" || response.Status != "received" || response.TransactionHash != store.hint || store.hint == "" {
				t.Fatalf("status=%d response=%#v hint=%s", res.StatusCode, response, store.hint)
			}

		})
	}
}

type hintAtomicStore struct {
	*atomicControllerStore
	hint string
}

func (s *hintAtomicStore) SetDiscoveryHint(ctx context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	payment, err := s.Get(ctx, id)
	if err != nil {
		return payment, err
	}
	s.hint = hash
	return payment, s.complete(ctx, payment)
}
func TestDiscoveryHintIdempotency(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &hintAtomicStore{atomicControllerStore: &atomicControllerStore{controllerStore: newControllerStore(), keys: keys}}
	id, address := uuid.New(), "0x1111111111111111111111111111111111111111"
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending, DepositAddress: &address}
	app := newTestServer(service.NewPayments(store, &controllerChain{}, 1, 1), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys)).Handler()
	post := func(hash string) (int, string) {
		req := httptest.NewRequest("POST", "/v1/payments/"+id.String()+"/transactions", strings.NewReader(`{"transactionHash":"`+hash+`"}`))
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "hint-key")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		return res.StatusCode, res.Header.Get("Idempotent-Replayed")
	}
	hash := "0x" + strings.Repeat("a", 64)
	if status, replay := post(hash); status != 202 || replay != "" {
		t.Fatalf("first %d %s", status, replay)
	}
	if status, replay := post(hash); status != 202 || replay != "" {
		t.Fatalf("replay %d %s", status, replay)
	}
	if status, _ := post("0x" + strings.Repeat("b", 64)); status != 202 {
		t.Fatalf("different hint %d", status)
	}
	if store.payments[id].Status != entity.PaymentPending || store.payments[id].TransactionHash != nil || store.hint != "0x"+strings.Repeat("b", 64) {
		t.Fatal("hint changed or attached payment")
	}
	if len(keys.keys) != 0 {
		t.Fatal("hint claimed an idempotency key")
	}
}

func TestDiscoveryHintValidationAuthorizationAndIgnoredKey(t *testing.T) {
	id, address := uuid.New(), "0x1111111111111111111111111111111111111111"
	store := &hintControllerStore{controllerStore: newControllerStore()}
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending, DepositAddress: &address}
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	app := newTestServer(service.NewPayments(store, &controllerChain{}, 1, 1), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys)).Handler()
	for _, tc := range []struct {
		name, id, body, token, key string
		want                       int
	}{
		{"invalid hash", id.String(), `{"transactionHash":"bad"}`, controllerAPIKey, "", 422},
		{"invalid id", "not-a-uuid", `{"transactionHash":"0x` + strings.Repeat("a", 64) + `"}`, controllerAPIKey, "", 422},
		{"missing key", id.String(), `{"transactionHash":"0x` + strings.Repeat("a", 64) + `"}`, "", "", 401},
		{"missing payment", uuid.NewString(), `{"transactionHash":"0x` + strings.Repeat("a", 64) + `"}`, controllerAPIKey, "", 404},
		{"ignored malformed idempotency key", id.String(), `{"transactionHash":"0x` + strings.Repeat("a", 64) + `"}`, controllerAPIKey, strings.Repeat("a", 256), 202},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/v1/payments/"+tc.id+"/transactions", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.key != "" {
				req.Header.Set("Idempotency-Key", tc.key)
			}
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != tc.want || res.Header.Get("Idempotent-Replayed") != "" {
				t.Fatalf("status=%d replay=%q", res.StatusCode, res.Header.Get("Idempotent-Replayed"))
			}
		})
	}
}
