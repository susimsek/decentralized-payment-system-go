package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

func TestRateLimiterAccountsModesGlobalAndReset(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := newRateLimiter(RateLimits{TestPerSecond: 2, LivePerSecond: 1, TestGlobalPerSecond: 3, AuthFailuresPerMinute: 2})
	limiter.now = func() time.Time { return now }
	a := tenancy.Scope{AccountID: uuid.New()}
	b := tenancy.Scope{AccountID: uuid.New()}
	live := tenancy.Scope{AccountID: a.AccountID, LiveMode: true}
	for _, scope := range []tenancy.Scope{a, a, b, live} {
		if retry := limiter.allowAccount(scope); retry != 0 {
			t.Fatalf("unexpected limit: %d", retry)
		}
	}
	for _, scope := range []tenancy.Scope{a, b, live} {
		if retry := limiter.allowAccount(scope); retry != 1 {
			t.Fatalf("retry = %d", retry)
		}
	}
	now = now.Add(time.Second)
	if retry := limiter.allowAccount(a); retry != 0 {
		t.Fatalf("reset: %d", retry)
	}
}

func TestRateLimiterFailureWindowAndCapacity(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := newRateLimiter(RateLimits{TestPerSecond: 1, LivePerSecond: 1, TestGlobalPerSecond: 1, AuthFailuresPerMinute: 2})
	limiter.now = func() time.Time { return now }
	first, retry := limiter.reserveIP("one")
	if retry != 0 {
		t.Fatalf("first: %d", retry)
	}
	second, retry := limiter.reserveIP("one")
	if retry != 0 {
		t.Fatalf("second: %d", retry)
	}
	if _, retry := limiter.reserveIP("one"); retry != 1 {
		t.Fatalf("in-flight limit: %d", retry)
	}
	limiter.finishIP(first, false)
	third, retry := limiter.reserveIP("one")
	if retry != 0 {
		t.Fatalf("refund: %d", retry)
	}
	limiter.finishIP(second, true)
	limiter.finishIP(third, true)
	if _, retry := limiter.reserveIP("one"); retry != 1 {
		t.Fatalf("failed limit: %d", retry)
	}
	other, retry := limiter.reserveIP("other")
	if retry != 0 {
		t.Fatalf("other IP: %d", retry)
	}
	limiter.finishIP(other, false)
	now = now.Add(30 * time.Second)
	fresh, retry := limiter.reserveIP("one")
	if retry != 0 {
		t.Fatalf("refill: %d", retry)
	}
	limiter.finishIP(fresh, true)
	for range maxRateKeys {
		limiter.failures[uuid.NewString()] = &failureBucket{updated: now}
	}
	untracked, retry := limiter.reserveIP("untracked")
	if retry != 0 || untracked != nil {
		t.Fatalf("full table: %v %d", untracked, retry)
	}
	now = now.Add(time.Minute)
	fresh, retry = limiter.reserveIP("untracked")
	if retry != 0 || fresh == nil {
		t.Fatalf("expired table: %v %d", fresh, retry)
	}
	limiter.finishIP(fresh, false)
}

func TestRateLimiterConcurrentAuthenticationReservations(t *testing.T) {
	limiter := newRateLimiter(RateLimits{AuthFailuresPerMinute: 5})
	now := time.Now()
	limiter.now = func() time.Time { return now }
	reservations := make(chan *authReservation, 100)
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			reservation, retry := limiter.reserveIP("same")
			if retry == 0 {
				reservations <- reservation
			}
		})
	}
	wg.Wait()
	close(reservations)
	count := 0
	for reservation := range reservations {
		count++
		limiter.finishIP(reservation, false)
	}
	if count != 5 {
		t.Fatalf("admitted %d", count)
	}
	for range 5 {
		reservation, retry := limiter.reserveIP("same")
		if retry != 0 {
			t.Fatalf("refund failed: %d", retry)
		}
		limiter.finishIP(reservation, true)
	}
	if _, retry := limiter.reserveIP("same"); retry != 1 {
		t.Fatalf("expected limit, got %d", retry)
	}
}

func TestAuthenticationRefillRespectsOutstandingReservations(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	limiter := newRateLimiter(RateLimits{AuthFailuresPerMinute: 20})
	limiter.now = func() time.Time { return now }
	holding, retry := limiter.reserveIP("same")
	if retry != 0 {
		t.Fatalf("reserve long request: %d", retry)
	}
	now = now.Add(3 * time.Second)
	for range 19 {
		reservation, retry := limiter.reserveIP("same")
		if retry != 0 {
			t.Fatalf("reserve failing request: %d", retry)
		}
		limiter.finishIP(reservation, true)
	}
	if _, retry := limiter.reserveIP("same"); retry == 0 {
		t.Fatal("a pending reservation must not refill")
	}
	limiter.finishIP(holding, false)
	limiter.finishIP(holding, false)
	reservation, retry := limiter.reserveIP("same")
	if retry != 0 {
		t.Fatalf("reserve returned token: %d", retry)
	}
	if _, retry := limiter.reserveIP("same"); retry == 0 {
		t.Fatal("completion must not refund a reservation twice")
	}
	limiter.finishIP(reservation, true)
	limiter.finishIP(reservation, false)
	if _, retry := limiter.reserveIP("same"); retry == 0 {
		t.Fatal("failed reservation must not be refunded on a later completion")
	}
}

func TestAuthenticationSingleTokenDoesNotRefillWhileInFlight(t *testing.T) {
	now := time.Now()
	limiter := newRateLimiter(RateLimits{AuthFailuresPerMinute: 1})
	limiter.now = func() time.Time { return now }
	reservation, retry := limiter.reserveIP("same")
	if retry != 0 {
		t.Fatalf("initial reservation: %d", retry)
	}
	now = now.Add(2 * time.Minute)
	if _, retry := limiter.reserveIP("same"); retry == 0 {
		t.Fatal("in-flight reservation must keep the only token occupied")
	}
	limiter.finishIP(reservation, true)
	if _, retry := limiter.reserveIP("same"); retry == 0 {
		t.Fatal("failed request must consume the reserved token")
	}
	now = now.Add(time.Minute)
	if _, retry := limiter.reserveIP("same"); retry != 0 {
		t.Fatalf("token should refill after failure: %d", retry)
	}
}

func TestAuthenticationCleanupPreservesInFlightReservation(t *testing.T) {
	now := time.Now()
	limiter := newRateLimiter(RateLimits{AuthFailuresPerMinute: 1})
	limiter.now = func() time.Time { return now }
	reservation, retry := limiter.reserveIP("pending")
	if retry != 0 {
		t.Fatalf("initial reservation: %d", retry)
	}
	for range maxRateKeys - 1 {
		limiter.failures[uuid.NewString()] = &failureBucket{updated: now}
	}
	now = now.Add(time.Minute)
	other, retry := limiter.reserveIP("other")
	if retry != 0 || other == nil {
		t.Fatalf("reserve after cleanup: %d", retry)
	}
	if limiter.failures["pending"] != reservation.bucket {
		t.Fatal("cleanup removed in-flight reservation")
	}
	if _, retry := limiter.reserveIP("pending"); retry == 0 {
		t.Fatal("cleanup allowed a second in-flight request")
	}
	limiter.finishIP(reservation, false)
	limiter.finishIP(other, false)
}

func TestRateLimiterConcurrentAccountAdmission(t *testing.T) {
	limiter := newRateLimiter(RateLimits{TestPerSecond: 10, LivePerSecond: 10, TestGlobalPerSecond: 20, AuthFailuresPerMinute: 2})
	now := time.Now()
	limiter.now = func() time.Time { return now }
	scope := tenancy.Scope{AccountID: uuid.New()}
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if limiter.allowAccount(scope) == 0 {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 10 {
		t.Fatalf("admitted %d", admitted.Load())
	}
}

func TestFailedAuthenticationIPLimitAndLocalizedResponse(t *testing.T) {
	account := uuid.New()
	server := NewServer(nil, principalAuthenticator{"valid": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Secret: true}}, func(context.Context) error { return nil })
	server.SetRateLimits(RateLimits{TestPerSecond: 25, LivePerSecond: 100, TestGlobalPerSecond: 500, AuthFailuresPerMinute: 2})
	app := server.Handler()
	for i, token := range []string{"bad", "bad", "valid"} {
		req := httptest.NewRequest(http.MethodGet, "/v1/payments/"+uuid.NewString(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept-Language", "tr")
		req.Header.Set("X-Forwarded-For", uuid.NewString())
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var problem Problem
		if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if i < 2 && res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d", i, res.StatusCode)
		}
		if i == 2 && (res.StatusCode != http.StatusTooManyRequests || problem.Code != "RATE_LIMIT" || problem.Title != "İstek Sınırı Aşıldı" || res.Header.Get("Retry-After") == "" || res.Header.Get("Request-Id") == "") {
			t.Fatalf("limit: %d %+v %v", res.StatusCode, problem, res.Header)
		}
	}
}

func TestRateLimitOpenAPI(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	res, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Ref string `json:"$ref"`
			} `json:"responses"`
		} `json:"paths"`
		Components struct {
			Responses map[string]struct {
				Description string                     `json:"description"`
				Headers     map[string]json.RawMessage `json:"headers"`
				Content     map[string]struct {
					Example struct {
						Code   string `json:"code"`
						Status int    `json:"status"`
					} `json:"example"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"components"`
	}
	if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/payments", "/v1/api_keys", "/v1/treasuries/challenge"} {
		if ref := doc.Paths[path]["post"].Responses["429"].Ref; ref != "#/components/responses/RateLimit" {
			t.Errorf("%s: %s", path, ref)
		}
	}
	r := doc.Components.Responses["RateLimit"]
	if r.Description != "Too many requests." {
		t.Errorf("rate limit description = %q", r.Description)
	}
	if _, ok := r.Headers["Retry-After"]; !ok {
		t.Fatal("missing Retry-After")
	}
	if e := r.Content["application/problem+json"].Example; e.Code != "RATE_LIMIT" || e.Status != 429 {
		t.Fatalf("example = %+v", e)
	}
}

func TestAccountRateLimitHTTPAndModes(t *testing.T) {
	account := uuid.New()
	auth := principalAuthenticator{
		"test":  {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Secret: true},
		"other": {Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New(), Secret: true},
		"live":  {Scope: tenancy.Scope{AccountID: account, LiveMode: true}, KeyID: uuid.New(), Secret: true},
	}
	server := NewServer(nil, auth, func(context.Context) error { return nil })
	server.SetRateLimits(RateLimits{TestPerSecond: 1, LivePerSecond: 1, TestGlobalPerSecond: 2, AuthFailuresPerMinute: 5})
	app := server.Handler()
	for _, tc := range []struct {
		token string
		want  int
	}{{"test", 503}, {"test", 429}, {"other", 503}, {"live", 503}} {
		req := httptest.NewRequest(http.MethodGet, "/v1/payments/"+uuid.NewString(), nil)
		req.Header.Set("Authorization", "Bearer "+tc.token)
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var problem Problem
		if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.want {
			t.Fatalf("%s: status %d problem %+v", tc.token, res.StatusCode, problem)
		}
		if tc.want == 429 && (problem.Code != "RATE_LIMIT" || res.Header.Get("Retry-After") != "1" || problem.Title != "Rate Limit Exceeded") {
			t.Fatalf("limit: %+v %v", problem, res.Header)
		}
	}
}

func TestAuthenticationDependencyFailureDoesNotConsumeFailureLimit(t *testing.T) {
	server := NewServer(nil, authFailure{err: context.DeadlineExceeded}, func(context.Context) error { return nil })
	server.SetRateLimits(RateLimits{TestPerSecond: 1, LivePerSecond: 1, TestGlobalPerSecond: 1, AuthFailuresPerMinute: 1})
	app := server.Handler()
	for range 2 {
		req := httptest.NewRequest(http.MethodGet, "/v1/api_keys", nil)
		req.Header.Set("Authorization", "Bearer anything")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("status = %d", res.StatusCode)
		}
	}
	res, err := app.Test(httptest.NewRequest(http.MethodGet, "/livez", nil))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("liveness = %d", res.StatusCode)
	}
}

type blockedAuthentication struct {
	entered chan struct{}
	release chan struct{}
}

func (a blockedAuthentication) Authenticate(ctx context.Context, _ string) (tenancy.Principal, error) {
	a.entered <- struct{}{}
	select {
	case <-a.release:
		return tenancy.Principal{}, tenancy.ErrInvalidCredential
	case <-ctx.Done():
		return tenancy.Principal{}, ctx.Err()
	}
}

func TestConcurrentFailedAuthenticationStopsBeforeAuthenticator(t *testing.T) {
	auth := blockedAuthentication{entered: make(chan struct{}, 3), release: make(chan struct{})}
	server := NewServer(nil, auth, func(context.Context) error { return nil })
	server.SetRateLimits(RateLimits{TestPerSecond: 25, LivePerSecond: 100, TestGlobalPerSecond: 500, AuthFailuresPerMinute: 2})
	app := server.Handler()
	request := func() int {
		req := httptest.NewRequest(http.MethodGet, "/v1/api_keys", nil)
		req.Header.Set("Authorization", "Bearer invalid")
		res, err := app.Test(req)
		if err != nil {
			return 0
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	results := make(chan int, 2)
	for range 2 {
		go func() { results <- request() }()
	}
	for range 2 {
		select {
		case <-auth.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("authenticator not entered")
		}
	}
	if status := request(); status != http.StatusTooManyRequests {
		t.Fatalf("concurrent status = %d", status)
	}
	close(auth.release)
	for range 2 {
		if status := <-results; status != http.StatusUnauthorized {
			t.Fatalf("failure status = %d", status)
		}
	}
}

func TestAuthenticationOverloadRefundsTokenAndReturnsRetryAfter(t *testing.T) {
	server := NewServer(nil, authFailure{err: tenancy.ErrAuthenticationOverloaded}, func(context.Context) error { return nil })
	server.SetRateLimits(RateLimits{TestPerSecond: 1, LivePerSecond: 1, TestGlobalPerSecond: 1, AuthFailuresPerMinute: 1})
	app := server.Handler()
	for range 2 {
		req := httptest.NewRequest(http.MethodGet, "/v1/api_keys", nil)
		req.Header.Set("Authorization", "Bearer key")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var problem Problem
		if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusServiceUnavailable || problem.Code != "SERVICE_UNAVAILABLE" || res.Header.Get("Retry-After") != "1" {
			t.Fatalf("overload = %d %+v %v", res.StatusCode, problem, res.Header)
		}
	}
}

func TestSuccessfulAuthenticationRefundsIPReservation(t *testing.T) {
	account := uuid.New()
	manager := &testKeyManager{principalAuthenticator: principalAuthenticator{
		"valid": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Secret: true},
	}}
	server := NewServer(nil, manager, func(context.Context) error { return nil })
	server.SetKeyManager(manager)
	server.SetRateLimits(RateLimits{TestPerSecond: 25, LivePerSecond: 100, TestGlobalPerSecond: 500, AuthFailuresPerMinute: 1})
	app := server.Handler()
	for range 3 {
		req := httptest.NewRequest(http.MethodGet, "/v1/api_keys", nil)
		req.Header.Set("Authorization", "Bearer valid")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", res.StatusCode)
		}
	}
}

func TestAuthenticationOverloadOpenAPI(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	res, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Headers map[string]json.RawMessage `json:"headers"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/payments", "/v1/api_keys", "/v1/treasuries/challenge"} {
		if _, ok := doc.Paths[path]["post"].Responses["503"].Headers["Retry-After"]; !ok {
			t.Errorf("%s: missing 503 Retry-After", path)
		}
	}
}
