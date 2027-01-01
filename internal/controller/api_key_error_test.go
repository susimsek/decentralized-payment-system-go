package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type credentialFixture struct {
	now  time.Time
	keys map[[32]byte]tenancy.Credential
	err  error
}

func (f credentialFixture) LookupCredential(_ context.Context, digest [32]byte) (tenancy.Credential, error) {
	if f.err != nil {
		return tenancy.Credential{}, f.err
	}
	credential, ok := f.keys[digest]
	if !ok {
		return tenancy.Credential{}, tenancy.ErrInvalidCredential
	}
	return credential, nil
}
func (f credentialFixture) Authenticate(ctx context.Context, raw string) (tenancy.Principal, error) {
	return tenancy.Authenticate(ctx, f, raw, func() time.Time { return f.now })
}

type apiKeyErrorCase struct{ name, auth, code, enTitle, enDetail, trTitle, trDetail, challenge string }

func TestAPIKeyErrorCodesAndLocalization(t *testing.T) {
	now := time.Now()
	expiredAt := now.Add(-time.Second)
	expired, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	credential := tenancy.Credential{ID: uuid.New(), AccountID: uuid.New(), Kind: tenancy.SecretKey, AccountActive: true, ExpiresAt: &expiredAt}
	revokedCredential := credential
	revokedCredential.Revoked = true
	fixture := credentialFixture{now: now, keys: map[[32]byte]tenancy.Credential{tenancy.KeyHash(expired): credential, tenancy.KeyHash(revoked): revokedCredential}}
	app := NewServer(nil, fixture, func(context.Context) error { return nil }).Handler()
	cases := []apiKeyErrorCase{
		{"missing", "", "API_KEY_MISSING", "API Key Missing", "A Bearer API key is required.", "API Anahtarı Eksik", "Bearer API anahtarı gereklidir.", `Bearer realm="Restricted"`},
		{"wrong scheme", "Basic abc", "API_KEY_MISSING", "API Key Missing", "A Bearer API key is required.", "API Anahtarı Eksik", "Bearer API anahtarı gereklidir.", `Bearer realm="Restricted"`},
		{"malformed", "Bearer invalid token", "API_KEY_INVALID", "API Key Invalid", "The API key is invalid or revoked.", "API Anahtarı Geçersiz", "API anahtarı geçersiz veya iptal edilmiş.", `Bearer realm="Restricted", error="invalid_token"`},
		{"unknown", "Bearer " + unknown, "API_KEY_INVALID", "API Key Invalid", "The API key is invalid or revoked.", "API Anahtarı Geçersiz", "API anahtarı geçersiz veya iptal edilmiş.", `Bearer realm="Restricted", error="invalid_token"`},
		{"revoked and expired", "Bearer " + revoked, "API_KEY_INVALID", "API Key Invalid", "The API key is invalid or revoked.", "API Anahtarı Geçersiz", "API anahtarı geçersiz veya iptal edilmiş.", `Bearer realm="Restricted", error="invalid_token"`},
		{"expired", "Bearer " + expired, "API_KEY_EXPIRED", "API Key Expired", "The API key has expired.", "API Anahtarının Süresi Dolmuş", "API anahtarının süresi dolmuş.", `Bearer realm="Restricted", error="invalid_token"`},
	}
	for _, tc := range cases {
		for _, locale := range []string{"en", "tr"} {
			t.Run(tc.name+"/"+locale, func(t *testing.T) {
				assertAPIKeyError(t, app, tc, locale)
			})
		}
	}
}

func assertAPIKeyError(t *testing.T, app *fiber.App, tc apiKeyErrorCase, locale string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/payments/"+uuid.NewString(), nil)
	req.Header.Set("Accept-Language", locale)
	if tc.auth != "" {
		req.Header.Set("Authorization", tc.auth)
	}
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var problem Problem
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatal(err)
	}
	title, detail := tc.enTitle, tc.enDetail
	if locale == "tr" {
		title, detail = tc.trTitle, tc.trDetail
	}
	if res.StatusCode != 401 || problem.Status != 401 || problem.Type != "about:blank" || problem.Code != tc.code || problem.Title != title || problem.Detail != detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") || res.Header.Get("WWW-Authenticate") != tc.challenge {
		t.Fatalf("problem=%#v headers=%#v", problem, res.Header)
	}
	if tc.auth != "" && strings.Contains(string(body), tc.auth) {
		t.Fatal("response contains authorization header")
	}
}

func TestAPIKeyLookupFailureIsNotReportedAsAuthenticationError(t *testing.T) {
	token, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	app := NewServer(nil, credentialFixture{now: time.Now(), err: errors.New("database unavailable")}, func(context.Context) error { return nil }).Handler()
	req := httptest.NewRequest(http.MethodGet, "/v1/payments/"+uuid.NewString(), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var problem Problem
	if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusServiceUnavailable || problem.Code != "SERVICE_UNAVAILABLE" {
		t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
	}
}

func TestLiveModeDisabledProblemAndFailureBudget(t *testing.T) {
	now := time.Now()
	liveKey, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.SecretKey, LiveMode: true})
	if err != nil {
		t.Fatal(err)
	}
	testKey, err := tenancy.NewKey(tenancy.KeyFormat{Kind: tenancy.SecretKey})
	if err != nil {
		t.Fatal(err)
	}
	account := uuid.New()
	live := tenancy.Credential{ID: uuid.New(), AccountID: account, Kind: tenancy.SecretKey, AccountActive: true, LiveMode: true}
	test := tenancy.Credential{ID: uuid.New(), AccountID: account, Kind: tenancy.SecretKey, AccountActive: true}
	fixture := credentialFixture{now: now, keys: map[[32]byte]tenancy.Credential{tenancy.KeyHash(liveKey): live, tenancy.KeyHash(testKey): test}}
	manager := &testKeyManager{}
	server := NewServer(nil, fixture, func(context.Context) error { return nil })
	server.SetKeyManager(manager)
	server.SetRateLimits(RateLimits{TestPerSecond: 25, LivePerSecond: 100, TestGlobalPerSecond: 500, AuthFailuresPerMinute: 1})
	app := server.Handler()
	for _, tc := range []struct{ locale, title, detail string }{
		{"en", "Live Mode Not Enabled", "Live mode is not enabled for this account."},
		{"tr", "Canlı Mod Etkin Değil", "Bu hesap için canlı mod etkin değil."},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/api_keys", nil)
		req.Header.Set("Authorization", "Bearer "+liveKey)
		req.Header.Set("Accept-Language", tc.locale)
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var problem Problem
		if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != 403 || problem.Status != 403 || problem.Type != "about:blank" || problem.Code != "TESTMODE_CHARGES_ONLY" || problem.Title != tc.title || problem.Detail != tc.detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") || res.Header.Get("WWW-Authenticate") != "" || res.Header.Get("Request-Id") == "" || res.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("problem=%+v headers=%v", problem, res.Header)
		}
	}
	if manager.calls != 0 {
		t.Fatal("denied live key reached handler")
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/api_keys", nil)
	req.Header.Set("Authorization", "Bearer "+testKey)
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || manager.calls != 1 {
		t.Fatalf("test-mode status=%d calls=%d", res.StatusCode, manager.calls)
	}
}
