package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

func TestUnauthorizedResponseUsesLocalizedProblemDetails(t *testing.T) {
	app := NewServer(nil, strings.Repeat("a", 32), func(_ context.Context) error { return nil }).Handler()
	request := httptest.NewRequest(http.MethodGet, "/v1/payments/00000000-0000-0000-0000-000000000000", nil)
	request.Header.Set("Accept-Language", "tr")
	response, err := app.Test(request)
	if err != nil {
		t.Fatalf("send request: %v", err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close response body: %v", err)
		}
	}()

	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.StatusCode, http.StatusUnauthorized)
	}
	if got := response.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/problem+json") {
		t.Fatalf("content type = %q, want application/problem+json", got)
	}
	var problem Problem
	if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if problem.Type != "about:blank" || problem.Code != "UNAUTHORIZED" || problem.Status != http.StatusUnauthorized {
		t.Fatalf("problem envelope = %#v", problem)
	}
	if problem.Title != "Kimlik Doğrulaması Gerekli" || problem.Detail != "Kimlik doğrulaması gerekiyor." {
		t.Fatalf("localized problem = %#v", problem)
	}
	if problem.Timestamp.IsZero() || problem.Timestamp.Location() != time.UTC {
		t.Fatalf("timestamp = %v, want nonzero UTC timestamp", problem.Timestamp)
	}
}

func TestConflictMapsToCommonProblemDetailsCode(t *testing.T) {
	statusError := mapError(service.ErrConflict)
	problem, ok := errors.AsType[*Problem](statusError)
	if !ok {
		t.Fatalf("mapped conflict type = %T, want *Problem", statusError)
	}
	if problem.Status != http.StatusConflict {
		t.Fatalf("status = %d, want %d", problem.Status, http.StatusConflict)
	}
	if problem.Code != "CONFLICT" || problem.Detail != "The request conflicts with the current resource state." {
		t.Fatalf("problem = %#v, want shared CONFLICT catalog entry", problem)
	}
	if got := problem.ContentType("application/json"); got != "application/problem+json" {
		t.Fatalf("content type = %q, want application/problem+json", got)
	}
}
