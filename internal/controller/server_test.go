package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"gorm.io/gorm"
)

const controllerAPIKey = "0123456789abcdef0123456789abcdef"

type controllerStore struct {
	payments map[uuid.UUID]entity.Payment
	keys     map[string]uuid.UUID
}

func newControllerStore() *controllerStore {
	return &controllerStore{payments: make(map[uuid.UUID]entity.Payment), keys: make(map[string]uuid.UUID)}
}

func (s *controllerStore) Create(_ context.Context, payment *entity.Payment) error {
	s.payments[payment.ID] = *payment
	s.keys[payment.IdempotencyKey] = payment.ID
	return nil
}

func (s *controllerStore) Get(_ context.Context, id uuid.UUID) (entity.Payment, error) {
	payment, exists := s.payments[id]
	if !exists {
		return entity.Payment{}, gorm.ErrRecordNotFound
	}
	return payment, nil
}

func (s *controllerStore) ByIdempotencyKey(_ context.Context, key string) (entity.Payment, error) {
	id, exists := s.keys[key]
	if !exists {
		return entity.Payment{}, gorm.ErrRecordNotFound
	}
	return s.payments[id], nil
}

func (s *controllerStore) AttachTransaction(_ context.Context, id uuid.UUID, hash string) error {
	payment := s.payments[id]
	payment.Status = entity.PaymentSubmitted
	payment.TransactionHash = &hash
	s.payments[id] = payment
	return nil
}

func (*controllerStore) ReconciliationBatch(context.Context, int) ([]entity.Payment, error) {
	return nil, nil
}

func (*controllerStore) SetChainState(context.Context, uuid.UUID, string, string, string) error {
	return nil
}

type controllerChain struct{ err error }

func (c *controllerChain) VerifyTransfer(context.Context, string, string, string, string) error {
	return c.err
}

func (controllerChain) Reconcile(context.Context, string, uint64) (string, string, string, error) {
	return entity.PaymentSubmitted, "", "", nil
}

func TestCreateMapsPaymentAndValidationError(t *testing.T) {
	store := newControllerStore()
	server := NewServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	input := &PaymentInput{IdempotencyKey: "controller-payment-01"}
	input.Body.PayerAddress = "0x1111111111111111111111111111111111111111"
	input.Body.RecipientAddress = "0x2222222222222222222222222222222222222222"
	input.Body.AmountWei = "100"
	output, err := server.create(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if output.Location != "/v1/payments/"+output.Body.ID.String() || output.Body.Status != entity.PaymentPending || output.Body.ChainID != 31337 {
		t.Fatalf("create output = %#v", output)
	}
	input.Body.AmountWei = "0"
	if _, err := server.create(context.Background(), input); err == nil {
		t.Fatal("create accepted an invalid amount")
	}
}

func TestGetAndSubmitPaymentControllerMethods(t *testing.T) {
	store := newControllerStore()
	chainClient := &controllerChain{}
	server := NewServer(service.NewPayments(store, chainClient, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	input := &PaymentInput{IdempotencyKey: "controller-payment-02"}
	input.Body.PayerAddress = "0x1111111111111111111111111111111111111111"
	input.Body.RecipientAddress = "0x2222222222222222222222222222222222222222"
	input.Body.AmountWei = "100"
	created, err := server.create(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	got, err := server.get(context.Background(), &PaymentIDInput{ID: created.Body.ID.String()})
	if err != nil || got.Body.ID != created.Body.ID {
		t.Fatalf("get output = %#v, %v", got, err)
	}
	txHash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	submitted, err := server.submit(context.Background(), &SubmitInput{ID: created.Body.ID.String()})
	if err == nil {
		t.Fatal("submit accepted missing transaction hash")
	}
	_ = submitted
	input.IdempotencyKey = "controller-payment-03"
	input.Body.AmountWei = "101"
	created, err = server.create(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	submitted, err = server.submit(context.Background(), &SubmitInput{ID: created.Body.ID.String(), Body: struct {
		TransactionHash string `json:"transactionHash" minLength:"66" maxLength:"66" pattern:"^0x[0-9a-fA-F]{64}$" example:"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	}{TransactionHash: txHash}})
	if err != nil || submitted.Body.Status != entity.PaymentSubmitted {
		t.Fatalf("submit output = %#v, %v", submitted, err)
	}
	if _, err := server.get(context.Background(), &PaymentIDInput{ID: "not-a-uuid"}); err == nil {
		t.Fatal("get accepted malformed UUID")
	}
	if _, err := server.submit(context.Background(), &SubmitInput{ID: "not-a-uuid"}); err == nil {
		t.Fatal("submit accepted malformed UUID")
	}
	if _, err := server.get(context.Background(), &PaymentIDInput{ID: uuid.NewString()}); err == nil {
		t.Fatal("get succeeded for missing payment")
	}
	chainClient.err = chain.ErrInvalidTransfer
	input.IdempotencyKey = "controller-payment-04"
	created, err = server.create(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.submit(context.Background(), &SubmitInput{ID: created.Body.ID.String(), Body: struct {
		TransactionHash string `json:"transactionHash" minLength:"66" maxLength:"66" pattern:"^0x[0-9a-fA-F]{64}$" example:"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	}{TransactionHash: "0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}); err == nil {
		t.Fatal("submit accepted a chain mismatch")
	}
}

func TestMapErrorAndOutput(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{service.ErrNotFound, http.StatusNotFound},
		{service.ErrConflict, http.StatusConflict},
		{service.ErrInvalid, http.StatusUnprocessableEntity},
		{errors.New("temporary dependency error"), http.StatusServiceUnavailable},
	} {
		mapped := mapError(context.Background(), tc.err)
		status, ok := mapped.(interface{ GetStatus() int })
		if !ok || status.GetStatus() != tc.want {
			t.Errorf("mapError(%v) = %T, want status %d", tc.err, mapped, tc.want)
		}
	}
	fieldErr := &service.FieldError{Field: "amountWei", Message: "invalid"}
	var problem *Problem
	if !errors.As(mapError(context.Background(), fieldErr), &problem) || problem.Status != http.StatusUnprocessableEntity || len(problem.Violations) != 1 || problem.Violations[0].Field != "amountWei" {
		t.Fatalf("field validation mapping = %#v", problem)
	}
	createdAt := time.Date(2026, time.December, 31, 10, 0, 0, 0, time.FixedZone("offset", 3*60*60))
	hash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	payment := entity.Payment{ID: uuid.New(), ChainID: 1, PayerAddress: "payer", RecipientAddress: "recipient", AmountWei: "1", Status: entity.PaymentPending, TransactionHash: &hash, CreatedAt: createdAt, UpdatedAt: createdAt}
	got := output(payment, "/v1/payments/"+payment.ID.String())
	if got.Location == "" || got.Body.CreatedAt.Location() != time.UTC || got.Body.UpdatedAt.Location() != time.UTC || got.Body.TransactionHash == nil {
		t.Fatalf("payment output = %#v", got)
	}
	if strings.TrimSpace(got.Location) == "" {
		t.Fatal("output location was empty")
	}
}

func TestHandlerPaymentRoutesAndHealthProbes(t *testing.T) {
	store := newControllerStore()
	readyErr := errors.New("dependency unavailable")
	server := NewServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error {
		return readyErr
	})
	app := server.Handler()

	request := func(method, path, body string, authenticated bool) int {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if authenticated {
			req.Header.Set("X-API-Key", controllerAPIKey)
		}
		response, err := app.Test(req)
		if err != nil {
			t.Fatalf("app.Test(%s %s): %v", method, path, err)
		}
		defer func() { _ = response.Body.Close() }()
		return response.StatusCode
	}

	if status := request(http.MethodGet, "/livez", "", false); status != http.StatusOK {
		t.Fatalf("liveness status = %d, want %d", status, http.StatusOK)
	}
	if status := request(http.MethodGet, "/readyz", "", false); status != http.StatusServiceUnavailable {
		t.Fatalf("readiness status = %d, want %d", status, http.StatusServiceUnavailable)
	}
	if status := request(http.MethodGet, "/v1/payments/00000000-0000-0000-0000-000000000000", "", false); status != http.StatusUnauthorized {
		t.Fatalf("unauthorized status = %d, want %d", status, http.StatusUnauthorized)
	}

	createRequest := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(`{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"100"}`))
	createRequest.Header.Set("Content-Type", "application/json")
	createRequest.Header.Set("X-API-Key", controllerAPIKey)
	createRequest.Header.Set("Idempotency-Key", "handler-payment-01")
	created, err := app.Test(createRequest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = created.Body.Close() })
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d, want %d", created.StatusCode, http.StatusCreated)
	}
	var payment PaymentResponse
	if err := json.NewDecoder(created.Body).Decode(&payment); err != nil {
		t.Fatal(err)
	}
	if payment.ID == uuid.Nil || payment.Status != entity.PaymentPending || created.Header.Get("Location") == "" {
		t.Fatalf("create response = %#v, location = %q", payment, created.Header.Get("Location"))
	}

	if status := request(http.MethodGet, "/v1/payments/"+payment.ID.String(), "", true); status != http.StatusOK {
		t.Fatalf("get status = %d, want %d", status, http.StatusOK)
	}

	txHash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	submitBody := `{"transactionHash":"` + txHash + `"}`
	if status := request(http.MethodPost, "/v1/payments/"+payment.ID.String()+"/transaction", submitBody, true); status != http.StatusOK {
		t.Fatalf("submit status = %d, want %d", status, http.StatusOK)
	}
	if status := request(http.MethodPost, "/v1/payments/not-a-uuid/transaction", submitBody, true); status != http.StatusUnprocessableEntity {
		t.Fatalf("malformed submit status = %d, want %d", status, http.StatusUnprocessableEntity)
	}
	if status := request(http.MethodPost, "/v1/payments", `{"amountWei":"0"}`, true); status != http.StatusUnprocessableEntity {
		t.Fatalf("validation status = %d, want %d", status, http.StatusUnprocessableEntity)
	}
}

type failingGetStore struct {
	*controllerStore
	err error
}

func (s *failingGetStore) Get(context.Context, uuid.UUID) (entity.Payment, error) {
	return entity.Payment{}, s.err
}

func TestRequestFailureLogsSafeDependencyContext(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	secret := strings.Repeat("q", 42)
	store := &failingGetStore{controllerStore: newControllerStore(), err: errors.New("postgres://user:" + secret + "@host/database")}
	server := NewServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	request := httptest.NewRequest(http.MethodGet, "/v1/payments/00000000-0000-0000-0000-000000000001", nil)
	request.Header.Set("X-API-Key", controllerAPIKey)
	response, err := server.Handler().Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", response.StatusCode)
	}
	for _, want := range []string{`"dependency":"postgresql"`, `"operation":"get payment"`, `"error_kind":"failure"`} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("log missing %s: %s", want, output.String())
		}
	}
	if strings.Contains(output.String(), secret) || strings.Contains(string(body), secret) {
		t.Fatal("database error leaked in log or response")
	}
}
