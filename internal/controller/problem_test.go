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
	"github.com/gofiber/fiber/v3"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

func TestServiceUnavailablePreservesExplicitRetryDelay(t *testing.T) {
	app := fiber.New()
	app.Get("/", func(c fiber.Ctx) error {
		c.Set("Retry-After", "7")
		return writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
	})
	res, err := app.Test(httptest.NewRequest(http.MethodGet, "/", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "7" {
		t.Fatalf("status=%d retry=%q", res.StatusCode, res.Header.Get("Retry-After"))
	}
}

func TestReadinessServiceUnavailableIncludesRetryAfter(t *testing.T) {
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return errors.New("not ready") }).Handler()
	res, err := app.Test(httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusServiceUnavailable || res.Header.Get("Retry-After") != "1" {
		t.Fatalf("status=%d retry=%q", res.StatusCode, res.Header.Get("Retry-After"))
	}
}

func TestUnauthorizedResponseUsesLocalizedProblemDetails(t *testing.T) {
	app := newTestServer(nil, strings.Repeat("a", 32), func(_ context.Context) error { return nil }).Handler()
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
	if problem.Type != "about:blank" || problem.Code != "API_KEY_MISSING" || problem.Status != http.StatusUnauthorized {
		t.Fatalf("problem envelope = %#v", problem)
	}
	if problem.Title != "API Anahtarı Eksik" || problem.Detail != "Bearer API anahtarı gereklidir." {
		t.Fatalf("localized problem = %#v", problem)
	}
	if problem.Timestamp.IsZero() || problem.Timestamp.Location() != time.UTC {
		t.Fatalf("timestamp = %v, want nonzero UTC timestamp", problem.Timestamp)
	}
}

func TestAPIKeyAuthenticationContract(t *testing.T) {
	server := newTestServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	app := server.Handler()
	for _, tc := range []struct {
		name, header, value, locale, title, challenge, code string
		status                                              int
	}{
		{"missing", "", "", "en", "API Key Missing", `Bearer realm="Restricted"`, "API_KEY_MISSING", http.StatusUnauthorized},
		{"legacy header", "X-API-Key", controllerAPIKey, "en", "API Key Missing", `Bearer realm="Restricted"`, "API_KEY_MISSING", http.StatusUnauthorized},
		{"wrong scheme", "Authorization", "Basic " + controllerAPIKey, "en", "API Key Missing", `Bearer realm="Restricted"`, "API_KEY_MISSING", http.StatusUnauthorized},
		{"missing token", "Authorization", "Bearer", "en", "API Key Missing", `Bearer realm="Restricted"`, "API_KEY_MISSING", http.StatusUnauthorized},
		{"invalid same length", "Authorization", "Bearer " + strings.Repeat("x", len(controllerAPIKey)), "tr", "API Anahtarı Geçersiz", `Bearer realm="Restricted", error="invalid_token"`, "API_KEY_INVALID", http.StatusUnauthorized},
		{"invalid short", "Authorization", "Bearer wrong", "en", "API Key Invalid", `Bearer realm="Restricted", error="invalid_token"`, "API_KEY_INVALID", http.StatusUnauthorized},
		{"valid", "Authorization", "Bearer " + controllerAPIKey, "en", "", "", "", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/v1/payments/00000000-0000-0000-0000-000000000001", nil)
			if tc.header != "" {
				request.Header.Set(tc.header, tc.value)
			}
			request.Header.Set("Accept-Language", tc.locale)
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != tc.status || problem.Status != tc.status {
				t.Fatalf("status = %d, problem = %#v", response.StatusCode, problem)
			}
			if tc.status == http.StatusUnauthorized && (problem.Code != tc.code || problem.Title != tc.title || response.Header.Get("Content-Type") != "application/problem+json" || response.Header.Get("WWW-Authenticate") != tc.challenge || !strings.Contains(response.Header.Get("Vary"), "Accept-Language")) {
				t.Fatalf("authentication response = %#v, headers = %#v", problem, response.Header)
			}
		})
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
		http.StatusGatewayTimeout: "GATEWAY_TIMEOUT",
		599:                       "HTTP_599",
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

func TestPaymentConflictsMapToBadRequest(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{service.ErrConflict, "BAD_REQUEST"},
		{service.ErrIdempotencyKeyReused, "IDEMPOTENCY_KEY_REUSED"},
		{service.ErrPaymentUnexpectedState, "PAYMENT_UNEXPECTED_STATE"},
		{service.ErrTransactionNotFound, "TRANSACTION_NOT_FOUND"},
		{service.ErrTransactionAlreadyUsed, "TRANSACTION_ALREADY_USED"},
	} {
		problem, ok := errors.AsType[*Problem](mapError(context.Background(), tc.err))
		if !ok || problem.Status != http.StatusBadRequest || problem.Code != tc.code {
			t.Errorf("mapError(%v) = %#v", tc.err, problem)
		}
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

func TestMissingRequiredBodyFieldUsesItsName(t *testing.T) {
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }).Handler()
	for _, tc := range []struct {
		name, path, body, field, language, message string
	}{
		{"missing payer", "/v1/payments", `{"recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"1"}`, "payerAddress", "en", "This field is required."},
		{"missing recipient", "/v1/payments", `{"payerAddress":"0x1111111111111111111111111111111111111111","amountWei":"1"}`, "recipientAddress", "tr", "Bu alan zorunludur."},
		{"missing amount", "/v1/payments", `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222"}`, "amountWei", "en", "This field is required."},
		{"missing transaction hash", "/v1/payments/00000000-0000-0000-0000-000000000001/transaction", `{}`, "transactionHash", "en", "This field is required."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			request.Header.Set("Idempotency-Key", "valid-key")
			request.Header.Set("Accept-Language", tc.language)
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusUnprocessableEntity || problem.Status != response.StatusCode || problem.Code != "VALIDATION_ERROR" {
				t.Fatalf("status = %d, problem = %#v", response.StatusCode, problem)
			}
			for _, violation := range problem.Violations {
				if violation.Field == tc.field && violation.Code == "REQUIRED" && violation.Message == tc.message {
					return
				}
			}
			t.Fatalf("missing %s REQUIRED violation: %#v", tc.field, problem.Violations)
		})
	}
}

func TestInvalidPathUUIDReturnsValidationError(t *testing.T) {
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }).Handler()
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/payments/not-a-uuid", ""},
		{http.MethodPost, "/v1/payments/not-a-uuid/transaction", `{"transactionHash":"0x` + strings.Repeat("a", 64) + `"}`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusUnprocessableEntity || problem.Status != response.StatusCode || problem.Code != "VALIDATION_ERROR" || response.Header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("status = %d, problem = %#v", response.StatusCode, problem)
			}
			if len(problem.Violations) != 1 || problem.Violations[0].Field != "id" {
				t.Fatalf("violations = %#v", problem.Violations)
			}
		})
	}
}

func TestMalformedJSONAndInvalidBodyUseDifferentStatuses(t *testing.T) {
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }).Handler()
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"malformed JSON", `{"amountWei":`, "BAD_REQUEST", http.StatusBadRequest},
		{"invalid amount", `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"0"}`, "VALIDATION_ERROR", http.StatusUnprocessableEntity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(tc.body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			request.Header.Set("Idempotency-Key", "valid-key")
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != tc.status || problem.Status != tc.status || problem.Code != tc.code {
				t.Fatalf("status = %d, problem = %#v", response.StatusCode, problem)
			}
		})
	}
}

func TestValidUnknownUUIDReturnsNotFound(t *testing.T) {
	server := newTestServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	request := httptest.NewRequest(http.MethodGet, "/v1/payments/00000000-0000-0000-0000-000000000001", nil)
	request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
	response, err := server.Handler().Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var problem Problem
	if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusNotFound || problem.Status != response.StatusCode || problem.Code != "NOT_FOUND" {
		t.Fatalf("status = %d, problem = %#v", response.StatusCode, problem)
	}
}
