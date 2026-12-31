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

	"github.com/danielgtaylor/huma/v2"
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

func TestProblemCodeCoversHTTPStatuses(t *testing.T) {
	for status, want := range map[int]string{
		http.StatusBadRequest: "BAD_REQUEST", http.StatusPaymentRequired: "PAYMENT_REQUIRED",
		http.StatusTooManyRequests: "TOO_MANY_REQUESTS", http.StatusUnprocessableEntity: "VALIDATION_ERROR",
		http.StatusUnauthorized: "UNAUTHORIZED", http.StatusForbidden: "FORBIDDEN", http.StatusNotFound: "NOT_FOUND",
		http.StatusMethodNotAllowed: "METHOD_NOT_ALLOWED", http.StatusNotAcceptable: "NOT_ACCEPTABLE",
		http.StatusRequestTimeout: "REQUEST_TIMEOUT", http.StatusRequestEntityTooLarge: "CONTENT_TOO_LARGE",
		http.StatusUnsupportedMediaType: "UNSUPPORTED_MEDIA_TYPE", http.StatusConflict: "CONFLICT",
		http.StatusInternalServerError: "INTERNAL_ERROR", http.StatusServiceUnavailable: "SERVICE_UNAVAILABLE",
		599: "HTTP_599",
	} {
		if got := problemCode(status); got != want {
			t.Errorf("problemCode(%d) = %q, want %q", status, got, want)
		}
		problem := newProblem(status, "ignored detail")
		if problem.Code != want || problem.Status != status || problem.Timestamp.IsZero() {
			t.Errorf("newProblem(%d) = %#v", status, problem)
		}
	}
	problem := &Problem{Detail: "problem detail"}
	if problem.Error() != "problem detail" || problem.GetStatus() != 0 {
		t.Fatalf("Problem methods returned unexpected result: %#v", problem)
	}
}

func TestValidationCodesAndMessageKeys(t *testing.T) {
	for _, tc := range []struct{ message, want string }{
		{"field is required", "REQUIRED"},
		{"field must not be empty", "EMPTY"},
		{"malformed input", "INVALID_VALUE"},
	} {
		if got := validationCode(tc.message); got != tc.want {
			t.Errorf("validationCode(%q) = %q, want %q", tc.message, got, tc.want)
		}
	}
	for _, tc := range []struct{ code, field, want string }{
		{"REQUIRED", "unknown", "validation.required"},
		{"EMPTY", "unknown", "validation.empty"},
		{"INVALID_VALUE", "amountWei", "validation.payment.amount"},
		{"INVALID_VALUE", "payerAddress", "validation.payment.address"},
		{"INVALID_VALUE", "recipientAddress", "validation.payment.address"},
		{"INVALID_VALUE", "transactionHash", "validation.payment.transactionHash"},
		{"INVALID_VALUE", "Idempotency-Key", "validation.payment.idempotencyKey"},
		{"INVALID_VALUE", "unknown", "validation.invalid"},
	} {
		if got := validationMessageKey(tc.code, tc.field); got != tc.want {
			t.Errorf("validationMessageKey(%q, %q) = %q, want %q", tc.code, tc.field, got, tc.want)
		}
	}
}

func TestHumaValidationErrorsBecomeProblemViolations(t *testing.T) {
	for _, tc := range []struct {
		status int
		err    error
		field  string
		code   string
	}{
		{http.StatusUnprocessableEntity, &huma.ErrorDetail{Message: "field is required", Location: "body.amountWei"}, "amountWei", "REQUIRED"},
		{http.StatusBadRequest, &huma.ErrorDetail{Message: "field must not be empty", Location: "header.Idempotency-Key"}, "Idempotency-Key", "EMPTY"},
		{http.StatusBadRequest, errors.New("invalid request"), "request", "INVALID_VALUE"},
	} {
		statusError, ok := huma.NewError(tc.status, "validation", tc.err).(*Problem)
		if !ok || statusError.Status != tc.status || len(statusError.Violations) != 1 {
			t.Fatalf("NewError() = %#v", statusError)
		}
		if statusError.Violations[0].Field != tc.field || statusError.Violations[0].Code != tc.code {
			t.Errorf("violations = %#v, want %s/%s", statusError.Violations, tc.field, tc.code)
		}
	}
	if statusError, ok := huma.NewError(http.StatusInternalServerError, "internal").(*Problem); !ok || statusError.Status != http.StatusInternalServerError {
		t.Fatalf("internal error mapping = %#v", statusError)
	}
}

func TestConflictMapsToCommonProblemDetailsCode(t *testing.T) {
	statusError := mapError(context.Background(), service.ErrConflict)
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

func TestTranslatedOrHTTPUsesGenericTextForUnknownProblemCode(t *testing.T) {
	for _, part := range []string{"title", "detail"} {
		got := translatedOrHTTP("en", "UNKNOWN_CODE", part)
		if strings.HasPrefix(got, "error.UNKNOWN_CODE.") || got == "" {
			t.Errorf("translatedOrHTTP(%q) = %q, expected generic text", part, got)
		}
	}
}
