package controller

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/rpc"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"gorm.io/gorm"
)

const controllerAPIKey = "0123456789abcdef0123456789abcdef"

func TestOutputDoesNotExposeUnverifiedConfirmation(t *testing.T) {
	payment := entity.Payment{ID: uuid.New(), Status: entity.PaymentConfirmed}
	response := output(payment, "").Body
	if response.Status != entity.PaymentSubmitted || response.Finalized {
		t.Fatalf("unverified response = %#v", response)
	}
	payment.FinalityVerified = true
	response = output(payment, "").Body
	if response.Status != entity.PaymentConfirmed || !response.Finalized {
		t.Fatalf("verified response = %#v", response)
	}
}

type controllerStore struct {
	payments map[uuid.UUID]entity.Payment
	keys     map[string]uuid.UUID
}

func newControllerStore() *controllerStore {
	return &controllerStore{payments: make(map[uuid.UUID]entity.Payment), keys: make(map[string]uuid.UUID)}
}

func (s *controllerStore) Create(_ context.Context, payment *entity.Payment) (bool, error) {
	if id, exists := s.keys[payment.IdempotencyKey]; exists {
		*payment = s.payments[id]
		return false, nil
	}
	s.payments[payment.ID] = *payment
	s.keys[payment.IdempotencyKey] = payment.ID
	return true, nil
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

func (*controllerStore) SetChainState(context.Context, entity.Payment, string, string, string, bool, *checkpoint.State) (bool, error) {
	return true, nil
}

type controllerChain struct{ err error }

func (c *controllerChain) VerifyTransfer(context.Context, string, string, string, string) error {
	return c.err
}

func (controllerChain) Reconcile(context.Context, string, uint64) (string, string, string, *checkpoint.State, error) {
	return entity.PaymentSubmitted, "", "", &checkpoint.State{Initialized: true}, nil
}

func TestCreateMapsPaymentAndValidationError(t *testing.T) {
	store := newControllerStore()
	server := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	input := &PaymentInput{IdempotencyKey: "controller-payment-01"}
	input.Body.PayerAddress = "0x1111111111111111111111111111111111111111"
	input.Body.RecipientAddress = "0x2222222222222222222222222222222222222222"
	input.Body.AmountWei = "100"
	output, err := server.create(controllerTestContext(), input)
	if err != nil {
		t.Fatal(err)
	}
	if output.Location != "/v1/payments/"+output.Body.ID.String() || output.Body.Status != entity.PaymentPending || output.Body.ChainID != 31337 {
		t.Fatalf("create output = %#v", output)
	}
	input.Body.AmountWei = "0"
	if _, err := server.create(controllerTestContext(), input); err == nil {
		t.Fatal("create accepted an invalid amount")
	}
}

func TestGetAndSubmitPaymentControllerMethods(t *testing.T) {
	store := newControllerStore()
	chainClient := &controllerChain{}
	server := newTestServer(service.NewPayments(store, chainClient, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	input := &PaymentInput{IdempotencyKey: "controller-payment-02"}
	input.Body.PayerAddress = "0x1111111111111111111111111111111111111111"
	input.Body.RecipientAddress = "0x2222222222222222222222222222222222222222"
	input.Body.AmountWei = "100"
	created, err := server.create(controllerTestContext(), input)
	if err != nil {
		t.Fatal(err)
	}
	got, err := server.get(controllerTestContext(), &PaymentIDInput{ID: created.Body.ID.String()})
	if err != nil || got.Body.ID != created.Body.ID {
		t.Fatalf("get output = %#v, %v", got, err)
	}
	txHash := "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	submitted, err := server.submit(controllerTestContext(), &SubmitInput{ID: created.Body.ID.String()})
	if err == nil {
		t.Fatal("submit accepted missing transaction hash")
	}
	_ = submitted
	input.IdempotencyKey = "controller-payment-03"
	input.Body.AmountWei = "101"
	created, err = server.create(controllerTestContext(), input)
	if err != nil {
		t.Fatal(err)
	}
	submitted, err = server.submit(controllerTestContext(), &SubmitInput{ID: created.Body.ID.String(), Body: struct {
		TransactionHash string `json:"transactionHash" minLength:"66" maxLength:"66" pattern:"^0x[0-9a-fA-F]{64}$" example:"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	}{TransactionHash: txHash}})
	if err != nil || submitted.Body.Status != entity.PaymentSubmitted {
		t.Fatalf("submit output = %#v, %v", submitted, err)
	}
	for _, invalidID := range []func() error{
		func() error {
			_, err := server.get(controllerTestContext(), &PaymentIDInput{ID: "not-a-uuid"})
			return err
		},
		func() error {
			_, err := server.submit(controllerTestContext(), &SubmitInput{ID: "not-a-uuid"})
			return err
		},
	} {
		problem, ok := errors.AsType[*Problem](invalidID())
		if !ok || problem.Status != http.StatusUnprocessableEntity || len(problem.Violations) != 1 || problem.Violations[0].Field != "id" {
			t.Fatalf("invalid UUID problem = %#v", problem)
		}
	}
	if _, err := server.get(controllerTestContext(), &PaymentIDInput{ID: uuid.NewString()}); err == nil {
		t.Fatal("get succeeded for missing payment")
	}
	chainClient.err = chain.ErrInvalidTransfer
	input.IdempotencyKey = "controller-payment-04"
	created, err = server.create(controllerTestContext(), input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.submit(controllerTestContext(), &SubmitInput{ID: created.Body.ID.String(), Body: struct {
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
		{service.ErrConflict, http.StatusBadRequest},
		{service.ErrInvalid, http.StatusUnprocessableEntity},
		{errors.New("unexpected error"), http.StatusInternalServerError},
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

type testSQLState string

func (e testSQLState) Error() string    { return "database error" }
func (e testSQLState) SQLState() string { return string(e) }

func TestDependencyFailureStatuses(t *testing.T) {
	for _, tc := range []struct {
		name, dependency string
		err              error
		want             int
	}{
		{"rpc timeout", "evm_rpc", context.DeadlineExceeded, http.StatusServiceUnavailable},
		{"rpc network timeout", "evm_rpc", &net.DNSError{IsTimeout: true}, http.StatusServiceUnavailable},
		{"rpc connection refused", "evm_rpc", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, http.StatusServiceUnavailable},
		{"rpc connection reset", "evm_rpc", syscall.ECONNRESET, http.StatusServiceUnavailable},
		{"rpc closed stream", "evm_rpc", io.ErrUnexpectedEOF, http.StatusServiceUnavailable},
		{"rpc temporary DNS", "evm_rpc", &net.DNSError{IsTemporary: true}, http.StatusServiceUnavailable},
		{"rpc provider throttled", "evm_rpc", rpc.HTTPError{StatusCode: 429}, http.StatusServiceUnavailable},
		{"rpc bad gateway", "evm_rpc", rpc.HTTPError{StatusCode: 502}, http.StatusServiceUnavailable},
		{"rpc provider unavailable", "evm_rpc", rpc.HTTPError{StatusCode: 503}, http.StatusServiceUnavailable},
		{"rpc gateway timeout", "evm_rpc", rpc.HTTPError{StatusCode: 504}, http.StatusServiceUnavailable},
		{"rpc invalid provider credentials", "evm_rpc", rpc.HTTPError{StatusCode: 401}, http.StatusInternalServerError},
		{"rpc permanent DNS", "evm_rpc", &net.DNSError{IsNotFound: true}, http.StatusInternalServerError},
		{"rpc permission denied", "evm_rpc", &net.OpError{Op: "dial", Err: syscall.EACCES}, http.StatusInternalServerError},
		{"rpc providers disagree", "evm_rpc", chain.ErrProviderDisagreement, http.StatusServiceUnavailable},
		{"checkpoint frozen", "evm_rpc", checkpoint.ErrFrozen, http.StatusBadRequest},
		{"rpc other failure", "evm_rpc", errors.New("provider failure"), http.StatusInternalServerError},
		{"postgres timeout", "postgresql", context.DeadlineExceeded, http.StatusServiceUnavailable},
		{"postgres closed connection", "postgresql", driver.ErrBadConn, http.StatusServiceUnavailable},
		{"postgres network failure", "postgresql", &net.OpError{Op: "dial", Err: errors.New("connection refused")}, http.StatusServiceUnavailable},
		{"postgres unavailable", "postgresql", testSQLState("57P03"), http.StatusServiceUnavailable},
		{"postgres connection exception", "postgresql", testSQLState("08006"), http.StatusServiceUnavailable},
		{"postgres lock timeout", "postgresql", testSQLState("55P03"), http.StatusServiceUnavailable},
		{"postgres deadlock", "postgresql", testSQLState("40P01"), http.StatusServiceUnavailable},
		{"postgres serialization failure", "postgresql", testSQLState("40001"), http.StatusServiceUnavailable},
		{"postgres query error", "postgresql", testSQLState("42601"), http.StatusInternalServerError},
		{"unknown dependency", "unknown", context.DeadlineExceeded, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := diagnostic.Wrap(tc.dependency, "operation", tc.err)
			problem, ok := errors.AsType[*Problem](mapError(context.Background(), err))
			wantCode := problemCode(tc.want)
			if tc.dependency == "evm_rpc" && tc.want == http.StatusServiceUnavailable {
				wantCode = "CHAIN_UNAVAILABLE"
			}
			if errors.Is(tc.err, checkpoint.ErrFrozen) {
				wantCode = "CHAIN_FROZEN"
			}
			if !ok || problem.Status != tc.want || problem.Code != wantCode {
				t.Fatalf("problem = %#v, want status %d", problem, tc.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if status := dependencyStatus(ctx, diagnostic.Wrap("evm_rpc", "operation", context.DeadlineExceeded)); status != http.StatusInternalServerError {
		t.Fatalf("canceled request classified as %d", status)
	}
}

func TestHandlerPaymentRoutesAndHealthProbes(t *testing.T) {
	store := newControllerStore()
	readyErr := errors.New("dependency unavailable")
	server := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error {
		return readyErr
	})
	app := server.Handler()

	request := func(method, path, body string, authenticated bool) int {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if authenticated {
			req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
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
	createRequest.Header.Set("Authorization", "Bearer "+controllerAPIKey)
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

func TestDependencyFailureHTTPResponses(t *testing.T) {
	id := uuid.New()
	base := newControllerStore()
	base.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending}
	for _, tc := range []struct {
		name, method, path, body, code, title string
		store                                 service.PaymentStore
		chain                                 *controllerChain
		status                                int
	}{
		{"postgres", http.MethodGet, "/v1/payments/" + id.String(), "", "SERVICE_UNAVAILABLE", "Servis Kullanılamıyor", &failingGetStore{controllerStore: base, err: driver.ErrBadConn}, &controllerChain{}, http.StatusServiceUnavailable},
		{"rpc", http.MethodPost, "/v1/payments/" + id.String() + "/transaction", `{"transactionHash":"0x` + strings.Repeat("a", 64) + `"}`, "CHAIN_UNAVAILABLE", "Ağ Kullanılamıyor", base, &controllerChain{err: context.DeadlineExceeded}, http.StatusServiceUnavailable},
		{"frozen", http.MethodPost, "/v1/payments/" + id.String() + "/transaction", `{"transactionHash":"0x` + strings.Repeat("a", 64) + `"}`, "CHAIN_FROZEN", "Ödeme Ağı Donduruldu", base, &controllerChain{err: checkpoint.ErrFrozen}, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newTestServer(service.NewPayments(tc.store, tc.chain, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
			request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Accept-Language", "tr")
			response, err := server.Handler().Test(request)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(response.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != tc.status || problem.Status != tc.status || problem.Code != tc.code || problem.Title != tc.title || response.Header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("response = %d, problem = %#v", response.StatusCode, problem)
			}
			if tc.status == http.StatusServiceUnavailable && response.Header.Get("Retry-After") != "1" {
				t.Fatalf("missing retry delay: %v", response.Header)
			}
			if tc.code == "CHAIN_FROZEN" && response.Header.Get("Retry-After") != "" {
				t.Fatalf("frozen chain must not advertise automatic retry: %v", response.Header)
			}
		})
	}
}

func TestRequestFailureLogsSafeDependencyContext(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	secret := strings.Repeat("q", 42)
	store := &failingGetStore{controllerStore: newControllerStore(), err: errors.New("postgres://user:" + secret + "@host/database")}
	server := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	request := httptest.NewRequest(http.MethodGet, "/v1/payments/00000000-0000-0000-0000-000000000001", nil)
	request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
	response, err := server.Handler().Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if id := response.Header.Get("Request-Id"); id == "" || !strings.Contains(output.String(), `"request_id":"`+id+`"`) {
		t.Fatalf("request ID is missing from response or log: %q, %s", id, output.String())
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

func TestRequestIDIsServerGeneratedAndAttachedToTrace(t *testing.T) {
	previous := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(provider)
	t.Cleanup(func() { otel.SetTracerProvider(previous); _ = provider.Shutdown(context.Background()) })
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }).Handler()
	ids := make(map[string]bool)
	for _, path := range []string{"/livez", "/v1/payments/00000000-0000-0000-0000-000000000001", "/missing"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Request-Id", "client-supplied")
		response, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		id := response.Header.Get("Request-Id")
		if !strings.HasPrefix(id, "req_") || id == "client-supplied" || ids[id] {
			t.Fatalf("unexpected request ID %q", id)
		}
		if _, err := uuid.Parse(strings.TrimPrefix(id, "req_")); err != nil {
			t.Fatalf("invalid request ID %q: %v", id, err)
		}
		ids[id] = true
	}
	for _, span := range recorder.Ended() {
		for _, attr := range span.Attributes() {
			if string(attr.Key) == "request.id" {
				delete(ids, attr.Value.AsString())
			}
		}
	}
	if len(ids) != 0 {
		t.Fatalf("request IDs missing from spans: %v", ids)
	}
}
