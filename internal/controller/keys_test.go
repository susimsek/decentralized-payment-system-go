package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type testKeyManager struct {
	principalAuthenticator
	calls int
}

func (m *testKeyManager) ListKeys(context.Context, int, *uuid.UUID, *uuid.UUID) (tenancy.KeyPage, error) {
	m.calls++
	return tenancy.KeyPage{Data: []tenancy.KeyView{}}, nil
}
func (m *testKeyManager) GetKey(context.Context, uuid.UUID) (tenancy.KeyView, error) {
	m.calls++
	return tenancy.KeyView{}, tenancy.ErrKeyNotFound
}
func (m *testKeyManager) CreateKey(context.Context, tenancy.KeyKind, string, []string) (tenancy.KeyView, error) {
	m.calls++
	return tenancy.KeyView{ID: uuid.New(), Secret: "new-secret"}, nil
}
func (m *testKeyManager) RollKey(context.Context, uuid.UUID, int64) (tenancy.KeyView, error) {
	m.calls++
	return tenancy.KeyView{}, tenancy.ErrInvalidRotation
}
func (m *testKeyManager) RevokeKey(context.Context, uuid.UUID) error {
	m.calls++
	return tenancy.ErrLastSecretKey
}

func TestKeyEndpointsRequireSecretKey(t *testing.T) {
	account, id := uuid.New(), uuid.New()
	manager := &testKeyManager{principalAuthenticator: principalAuthenticator{
		"secret":     {Scope: tenancy.Scope{AccountID: account}, KeyID: id, Secret: true},
		"restricted": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Permissions: map[string]bool{"api_keys.read": true, "api_keys.write": true}},
	}}
	server := NewServer(nil, manager, func(context.Context) error { return nil })
	server.SetKeyManager(manager)
	app := server.Handler()
	for _, tc := range []struct {
		method, path, token, body string
		want, calls               int
	}{
		{"GET", "/v1/api_keys", "restricted", "", http.StatusOK, 1},
		{"POST", "/v1/api_keys", "restricted", `{}`, http.StatusForbidden, 1},
		{"GET", "/v1/api_keys", "secret", "", http.StatusOK, 2},
		{"GET", "/v1/api_keys/" + uuid.NewString(), "secret", "", http.StatusNotFound, 3},
		{"POST", "/v1/api_keys", "secret", `{}`, http.StatusOK, 4},
		{"POST", "/v1/api_keys/" + id.String() + "/roll", "secret", `{"expiresIn":0}`, http.StatusBadRequest, 5},
		{"DELETE", "/v1/api_keys/" + id.String(), "secret", "", http.StatusBadRequest, 6},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.want || manager.calls != tc.calls {
			t.Fatalf("%s %s: status %d calls %d", tc.method, tc.path, res.StatusCode, manager.calls)
		}
	}
}

type authFailure struct{ err error }

func (a authFailure) Authenticate(context.Context, string) (tenancy.Principal, error) {
	return tenancy.Principal{}, a.err
}

func TestAuthenticationFailureAndModeIsolation(t *testing.T) {
	account := uuid.New()
	cases := []struct {
		name string
		auth Authenticator
		want int
	}{
		{"database error", authFailure{err: errors.New("unavailable")}, http.StatusServiceUnavailable},
		{"live key with no key manager", principalAuthenticator{"key": {Scope: tenancy.Scope{AccountID: account, LiveMode: true}, KeyID: uuid.New(), Secret: true}}, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := NewServer(nil, tc.auth, func(context.Context) error { return nil }).Handler()
			req := httptest.NewRequest(http.MethodGet, "/v1/api_keys", nil)
			req.Header.Set("Authorization", "Bearer key")
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != tc.want {
				t.Fatalf("status = %d", res.StatusCode)
			}
		})
	}
}

func TestKeyErrorsHaveExpectedStatuses(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{tenancy.ErrInvalidPermission, 400}, {tenancy.ErrInvalidRotation, 400}, {tenancy.ErrInvalidCursor, 400},
		{tenancy.ErrLastSecretKey, 400}, {tenancy.ErrKeyNotFound, 404}, {tenancy.ErrUnauthenticated, 401}, {idempotency.ErrOwnershipLost, 409},
	} {
		mapped := mapKeyError(context.Background(), tc.err)
		status, ok := mapped.(interface{ GetStatus() int })
		if !ok || status.GetStatus() != tc.status {
			t.Fatalf("%v mapped to %v", tc.err, mapped)
		}
	}
}

func TestUnavailableKeyManager(t *testing.T) {
	server := NewServer(nil, nil, nil)
	if _, err := server.listKeys(context.Background(), &keyListInput{Limit: 20}); err == nil {
		t.Fatal("list without manager")
	}
	if _, err := server.createKey(context.Background(), &createKeyInput{}); err == nil {
		t.Fatal("create without manager")
	}
	id := uuid.NewString()
	if _, err := server.getKey(context.Background(), &keyIDInput{ID: id}); err == nil {
		t.Fatal("get without manager")
	}
	if _, err := server.rollKey(context.Background(), &rollKeyInput{ID: id}); err == nil {
		t.Fatal("roll without manager")
	}
	if _, err := server.revokeKey(context.Background(), &keyIDInput{ID: id}); err == nil {
		t.Fatal("revoke without manager")
	}
}

func TestKeyListCursorParsing(t *testing.T) {
	manager := &testKeyManager{}
	server := &Server{keys: manager}
	after, before := uuid.NewString(), uuid.NewString()
	for _, tc := range []struct {
		input keyListInput
		valid bool
	}{
		{keyListInput{Limit: 20, StartingAfter: after}, true},
		{keyListInput{Limit: 20, EndingBefore: before}, true},
		{keyListInput{Limit: 20, StartingAfter: "invalid"}, false},
		{keyListInput{Limit: 20, EndingBefore: "invalid"}, false},
	} {
		_, err := server.listKeys(context.Background(), &tc.input)
		if (err == nil) != tc.valid {
			t.Fatalf("list cursor = %v", err)
		}
	}
}

type ownershipLostKeyManager struct{ *testKeyManager }

func (m ownershipLostKeyManager) CreateKey(context.Context, tenancy.KeyKind, string, []string) (tenancy.KeyView, error) {
	return tenancy.KeyView{}, idempotency.ErrOwnershipLost
}

type keyProblemCase struct{ name, method, path, body, code, enTitle, enDetail, trTitle, trDetail string }

func TestLastKeyAndOwnershipLossProblems(t *testing.T) {
	for _, tc := range []keyProblemCase{
		{"last key", http.MethodDelete, "/v1/api_keys/" + uuid.NewString(), "", "LAST_API_KEY", "Last API Key", "The last non-expiring secret API key cannot be revoked.", "Son API Anahtarı", "Süresi dolmayacak son gizli API anahtarı iptal edilemez."},
		{"ownership lost", http.MethodPost, "/v1/api_keys", `{"type":"restricted","permissions":["payments.read"]}`, "IDEMPOTENCY_KEY_IN_USE", "Idempotency Key In Use", "A request with this idempotency key is still in progress.", "Tekrar İşlem Anahtarı Kullanımda", "Bu tekrar işlem anahtarıyla bir istek hâlâ işleniyor."},
	} {
		for _, locale := range []string{"en", "tr"} {
			t.Run(tc.name+"/"+locale, func(t *testing.T) {
				assertKeyProblem(t, tc, locale)
			})
		}
	}
}

func assertKeyProblem(t *testing.T, tc keyProblemCase, locale string) {
	t.Helper()
	account := uuid.New()
	auth := principalAuthenticator{"secret": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Secret: true}}
	manager := &testKeyManager{principalAuthenticator: auth}
	server := NewServer(nil, auth, func(context.Context) error { return nil })
	if tc.code == "LAST_API_KEY" {
		server.SetKeyManager(manager)
	} else {
		server.SetKeyManager(ownershipLostKeyManager{manager})
	}
	req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Accept-Language", locale)
	req.Header.Set("Content-Type", "application/json")
	res, err := server.Handler().Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var problem Problem
	if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	status := http.StatusBadRequest
	if tc.code == "IDEMPOTENCY_KEY_IN_USE" {
		status = http.StatusConflict
	}
	title, detail := tc.enTitle, tc.enDetail
	if locale == "tr" {
		title, detail = tc.trTitle, tc.trDetail
	}
	if res.StatusCode != status || problem.Status != status || problem.Type != "about:blank" || problem.Code != tc.code || problem.Title != title || problem.Detail != detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") {
		t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
	}
}

type inactiveRollKeyManager struct{ *testKeyManager }

func (m inactiveRollKeyManager) RollKey(context.Context, uuid.UUID, int64) (tenancy.KeyView, error) {
	return tenancy.KeyView{}, tenancy.ErrKeyInactive
}

func TestAPIKeyInactiveProblemIsLocalized(t *testing.T) {
	for _, tc := range []struct{ locale, title, detail string }{
		{"en", "API Key Inactive", "The API key has been revoked or already rotated."},
		{"tr", "API Anahtarı Etkin Değil", "API anahtarı iptal edilmiş veya daha önce yenilenmiş."},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			auth := principalAuthenticator{"secret": {Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New(), Secret: true}}
			server := NewServer(nil, auth, func(context.Context) error { return nil })
			server.SetKeyManager(inactiveRollKeyManager{&testKeyManager{principalAuthenticator: auth}})
			req := httptest.NewRequest(http.MethodPost, "/v1/api_keys/"+uuid.NewString()+"/roll", strings.NewReader(`{"expiresIn":3600}`))
			req.Header.Set("Authorization", "Bearer secret")
			req.Header.Set("Accept-Language", tc.locale)
			req.Header.Set("Content-Type", "application/json")
			res, err := server.Handler().Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != http.StatusBadRequest || problem.Status != http.StatusBadRequest || problem.Type != "about:blank" || problem.Code != "API_KEY_INACTIVE" || problem.Title != tc.title || problem.Detail != tc.detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") {
				t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
			}
		})
	}
}

type localizedPermissionCase struct{ locale, title, detail string }

func TestInsufficientPermissionReturnsLocalizedProblem(t *testing.T) {
	manager := &testKeyManager{principalAuthenticator: principalAuthenticator{
		"restricted": {Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New(), Permissions: map[string]bool{"api_keys.read": true}},
	}}
	server := NewServer(nil, manager, func(context.Context) error { return nil })
	server.SetKeyManager(manager)
	app := server.Handler()
	for _, tc := range []localizedPermissionCase{
		{"en", "Permission Denied", "The API key does not have permission to perform this operation."},
		{"tr", "Yetki Reddedildi", "API anahtarının bu işlemi gerçekleştirme yetkisi yok."},
	} {
		for _, path := range []string{"/v1/api_keys", "/v1/payments", "/v1/treasuries/challenge"} {
			t.Run(tc.locale+path, func(t *testing.T) {
				assertPermissionProblem(t, app, tc, path)
			})
		}
	}
	if manager.calls != 0 {
		t.Fatalf("unauthorized operations reached manager: %d", manager.calls)
	}
}

func assertPermissionProblem(t *testing.T, app *fiber.App, tc localizedPermissionCase, path string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer restricted")
	req.Header.Set("Accept-Language", tc.locale)
	req.Header.Set("Content-Type", "application/json")
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var problem Problem
	if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusForbidden || problem.Status != http.StatusForbidden || problem.Code != "PERMISSION_DENIED" || problem.Type != "about:blank" || problem.Title != tc.title || problem.Detail != tc.detail {
		t.Fatalf("status %d problem %+v", res.StatusCode, problem)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") || res.Header.Get("Request-Id") == "" || !strings.Contains(res.Header.Get("Vary"), "Accept-Language") {
		t.Fatalf("unexpected headers: %v", res.Header)
	}
}

type successfulKeyManager struct{ *testKeyManager }

func (m successfulKeyManager) GetKey(_ context.Context, id uuid.UUID) (tenancy.KeyView, error) {
	return tenancy.KeyView{ID: id}, nil
}
func (m successfulKeyManager) RollKey(_ context.Context, id uuid.UUID, _ int64) (tenancy.KeyView, error) {
	return tenancy.KeyView{ID: id}, nil
}
func (m successfulKeyManager) RevokeKey(context.Context, uuid.UUID) error { return nil }

func TestKeyHandlersValidateIDsAndReturnResults(t *testing.T) {
	server := NewServer(nil, nil, nil)
	server.SetKeyManager(successfulKeyManager{&testKeyManager{}})
	ctx := context.Background()
	id := uuid.New()
	if _, err := server.getKey(ctx, &keyIDInput{ID: "invalid"}); err == nil {
		t.Fatal("invalid get ID accepted")
	}
	if _, err := server.rollKey(ctx, &rollKeyInput{ID: "invalid"}); err == nil {
		t.Fatal("invalid roll ID accepted")
	}
	if _, err := server.revokeKey(ctx, &keyIDInput{ID: "invalid"}); err == nil {
		t.Fatal("invalid revoke ID accepted")
	}
	got, err := server.getKey(ctx, &keyIDInput{ID: id.String()})
	if err != nil || got.Body.ID != id {
		t.Fatalf("get = %+v %v", got, err)
	}
	rolled, err := server.rollKey(ctx, &rollKeyInput{ID: id.String()})
	if err != nil || rolled.Body.ID != id {
		t.Fatalf("roll = %+v %v", rolled, err)
	}
	if _, err := server.revokeKey(ctx, &keyIDInput{ID: id.String()}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.listKeys(ctx, &keyListInput{EndingBefore: "invalid"}); err == nil {
		t.Fatal("invalid ending cursor accepted")
	}
}
