package controller

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type unknownRouteCase struct {
	name, method, path, token, language, code, detail string
	status                                            int
}

func TestUnknownMerchantRoutes(t *testing.T) {
	account := uuid.New()
	auth := principalAuthenticator{
		"secret": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Secret: true},
		"read":   {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Permissions: map[string]bool{"payments.read": true}},
	}
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	app := NewServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), auth, func(context.Context) error { return nil }, service.NewIdempotency(keys)).Handler()
	for _, tc := range []unknownRouteCase{
		{"unknown secret", "GET", "/v1/unknown", "secret", "en", "NOT_FOUND", "The requested resource was not found.", 404},
		{"unknown restricted", "GET", "/v1/unknown", "read", "tr", "NOT_FOUND", "İstenen kaynak bulunamadı.", 404},
		{"nested payment", "POST", "/v1/payments/123/unknown", "read", "en", "NOT_FOUND", "The requested resource was not found.", 404},
		{"nested key", "GET", "/v1/api_keys/123/unknown", "read", "en", "NOT_FOUND", "The requested resource was not found.", 404},
		{"nested treasury", "GET", "/v1/treasuries/123/unknown", "read", "en", "NOT_FOUND", "The requested resource was not found.", 404},
		{"unsupported method", "PATCH", "/v1/payments/" + uuid.NewString(), "secret", "en", "NOT_FOUND", "The requested resource was not found.", 404},
		{"missing credentials", "GET", "/v1/unknown", "", "en", "API_KEY_MISSING", "", 401},
		{"invalid credentials", "GET", "/v1/unknown", "wrong", "en", "API_KEY_INVALID", "", 401},
		{"insufficient permission", "POST", "/v1/payments", "read", "en", "PERMISSION_DENIED", "", 403},
		{"known path invalid uuid", "GET", "/v1/payments/not-a-uuid", "read", "en", "VALIDATION_ERROR", "", 422},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertUnknownRoute(t, app, tc)
		})
	}
	if len(keys.keys) != 0 {
		t.Fatalf("unexpected idempotency claims: %d", len(keys.keys))
	}
}

func assertUnknownRoute(t *testing.T, app *fiber.App, tc unknownRouteCase) {
	t.Helper()
	req := httptest.NewRequest(tc.method, tc.path, nil)
	if tc.token != "" {
		req.Header.Set("Authorization", "Bearer "+tc.token)
	}
	req.Header.Set("Accept-Language", tc.language)
	req.Header.Set("Idempotency-Key", "unknown-route-test")
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var problem Problem
	if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != tc.status || problem.Status != tc.status || problem.Code != tc.code {
		t.Fatalf("status = %d, problem = %#v", res.StatusCode, problem)
	}
	if tc.detail != "" && problem.Detail != tc.detail {
		t.Errorf("detail = %q, want %q", problem.Detail, tc.detail)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") || res.Header.Get("Request-Id") == "" || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("problem headers = %#v", res.Header)
	}
}
