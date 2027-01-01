package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

func TestReferenceBearerAuthentication(t *testing.T) {
	key, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	id, account := uuid.New(), uuid.New()
	store := newControllerStore()
	store.payments[id] = entity.Payment{ID: id, AccountID: account, Status: entity.PaymentPending, AmountWei: "1", CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
	credential := tenancy.Credential{ID: uuid.New(), AccountID: account, Kind: tenancy.SecretKey, AccountActive: true}
	auth := credentialFixture{now: now, keys: map[[32]byte]tenancy.Credential{tenancy.KeyHash(key): credential}}
	app := NewServer(service.NewPayments(store, &controllerChain{}, 1, 1), auth, func(context.Context) error { return nil }).Handler()

	for _, tc := range []struct {
		name, token, code string
		status            int
	}{
		{"missing", "", "API_KEY_MISSING", http.StatusUnauthorized},
		{"invalid", "not-a-valid-key", "API_KEY_INVALID", http.StatusUnauthorized},
		{"valid", key, "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/payments/"+id.String(), nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", res.StatusCode, tc.status)
			}
			assertReferenceAuthResponse(t, res, tc.code, id)
		})
	}
}

func assertReferenceAuthResponse(t *testing.T, res *http.Response, code string, id uuid.UUID) {
	t.Helper()
	if code != "" {
		var problem Problem
		if err := json.NewDecoder(res.Body).Decode(&problem); err != nil || problem.Code != code {
			t.Fatalf("problem = %#v, error = %v", problem, err)
		}
		return
	}
	var payment PaymentResponse
	if err := json.NewDecoder(res.Body).Decode(&payment); err != nil || payment.ID != id {
		t.Fatalf("payment = %#v, error = %v", payment, err)
	}
}
