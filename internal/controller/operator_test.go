package controller

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/admin"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"github.com/yaronf/httpsign"
	"gorm.io/gorm"
)

type operatorMemoryReplays struct{ seen map[[32]byte]bool }

func (s *operatorMemoryReplays) Claim(_ context.Context, key [32]byte) (bool, error) {
	if s.seen[key] {
		return false, nil
	}
	s.seen[key] = true
	return true, nil
}

type operatorStub struct{ calls int }

func (s *operatorStub) CreateAccount(_ context.Context, d tenancy.AccountDetails) (entity.Account, []repository.IssuedKey, error) {
	s.calls++
	return entity.Account{ID: uuid.New(), Name: d.Name, LiveEnabled: d.LiveEnabled}, []repository.IssuedKey{{ID: uuid.New(), Secret: "test-generated-secret"}}, nil
}
func (s *operatorStub) RecoverKey(context.Context, uuid.UUID, bool, string, string, bool) (repository.IssuedKey, error) {
	s.calls++
	return repository.IssuedKey{ID: uuid.New(), Secret: "test-generated-secret"}, nil
}

func (s *operatorStub) SetLiveAccess(_ context.Context, id uuid.UUID, enabled bool, _ string) (entity.Account, *repository.IssuedKey, error) {
	s.calls++
	return entity.Account{ID: id, LiveEnabled: enabled}, nil, nil
}

func TestOperatorEndpointRequiresSignedSingleUseRequest(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := admin.NewVerifier("https://api.example", "operator", base64.StdEncoding.EncodeToString(pub), &operatorMemoryReplays{seen: make(map[[32]byte]bool)})
	if err != nil {
		t.Fatal(err)
	}
	operator := &operatorStub{}
	server := NewServer(nil, nil, func(context.Context) error { return nil })
	server.SetOperator(verifier, operator)
	app := server.Handler()
	body := `{"name":"Merchant","contact":{"name":"Operator","email":"ops@example.com"},"due_diligence":{"reference":"review-1","reviewed_at":"2026-01-01","reviewed_by":"reviewer"},"charges_enabled":false,"reason":"onboarding"}`
	signed, err := http.NewRequest(http.MethodPost, "https://api.example/v1/admin/accounts", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	digest, err := httpsign.GenerateContentDigestHeader(&signed.Body, []string{httpsign.DigestSha256})
	if err != nil {
		t.Fatal(err)
	}
	signed.Header.Set("Content-Digest", digest)
	signer, err := httpsign.NewEd25519Signer(priv, httpsign.NewSignConfig().SetKeyID("operator"), httpsign.Headers("@method", "@target-uri", "content-digest"))
	if err != nil {
		t.Fatal(err)
	}
	input, signature, err := httpsign.SignRequest("sig1", *signer, signed)
	if err != nil {
		t.Fatal(err)
	}
	request := func(changed string, includeSignature bool) (int, string) {
		return operatorTestRequest(t, app, digest, input, signature, changed, includeSignature)
	}
	if got, code := request(body, false); got != http.StatusUnauthorized || code != "SIGNATURE_INVALID" {
		t.Fatalf("unsigned: %d %s", got, code)
	}
	if got, code := request(body+" ", true); got != http.StatusUnauthorized || code != "SIGNATURE_INVALID" {
		t.Fatalf("tampered: %d %s", got, code)
	}
	if got, _ := request(body, true); got != http.StatusOK {
		t.Fatalf("signed: %d", got)
	}
	if got, code := request(body, true); got != http.StatusUnauthorized || code != "SIGNATURE_REPLAYED" {
		t.Fatalf("replayed: %d %s", got, code)
	}
	if operator.calls != 1 {
		t.Fatalf("operator calls = %d", operator.calls)
	}
}

func operatorTestRequest(t *testing.T, app *fiber.App, digest, input, signature, changed string, includeSignature bool) (int, string) {
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/accounts", strings.NewReader(changed))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Digest", digest)
	if includeSignature {
		req.Header.Set("Signature-Input", input)
		req.Header.Set("Signature", signature)
	}
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("missing no-store")
	}
	var code string
	if res.StatusCode == http.StatusUnauthorized {
		var problem Problem
		if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
			t.Fatal(err)
		}
		code = problem.Code
	}
	return res.StatusCode, code
}

func TestOperatorRecoveryValidationAndErrorMapping(t *testing.T) {
	operator := &operatorStub{}
	s := NewServer(nil, nil, nil)
	s.operator = operator
	input := &recoverKeyInput{Account: uuid.NewString()}
	input.Body.Reason = "rotate exposed key"
	input.Body.RevokeExisting = true
	out, err := s.recoverAccountKey(context.Background(), input)
	if err != nil || out.Body.Secret == "" || operator.calls != 1 {
		t.Fatalf("recovery: %#v %v", out, err)
	}
	input.Account = "invalid"
	if _, err := s.recoverAccountKey(context.Background(), input); err == nil {
		t.Fatal("invalid account accepted")
	}
	for _, tc := range []struct {
		err    error
		status int
	}{
		{service.ErrInvalidOperatorRequest, 400}, {gorm.ErrRecordNotFound, 404}, {tenancy.ErrUnauthenticated, 403},
	} {
		got := mapOperatorError(context.Background(), tc.err)
		if status, ok := got.(interface{ GetStatus() int }); !ok || status.GetStatus() != tc.status {
			t.Fatalf("%v: %v", tc.err, got)
		}
	}
}

func TestOperatorUpdateLiveAccess(t *testing.T) {
	stub := &operatorStub{}
	s := NewServer(nil, nil, nil)
	s.operator = stub
	enabled := true
	input := &updateAccountInput{Account: uuid.NewString()}
	input.Body.ChargesEnabled, input.Body.Reason = &enabled, "approved"
	out, err := s.updateAccount(context.Background(), input)
	if err != nil || !out.Body.ChargesEnabled || stub.calls != 1 {
		t.Fatalf("update=%#v %v", out, err)
	}
	input.Body.ChargesEnabled = nil
	if _, err := s.updateAccount(context.Background(), input); err == nil {
		t.Fatal("accepted missing setting")
	}
	input.Body.ChargesEnabled, input.Account = &enabled, "bad"
	if _, err := s.updateAccount(context.Background(), input); err == nil {
		t.Fatal("accepted bad id")
	}
}

type failingOperator struct {
	err error
}

func (s *failingOperator) CreateAccount(context.Context, tenancy.AccountDetails) (entity.Account, []repository.IssuedKey, error) {
	return entity.Account{}, nil, s.err
}
func (s *failingOperator) RecoverKey(context.Context, uuid.UUID, bool, string, string, bool) (repository.IssuedKey, error) {
	return repository.IssuedKey{}, s.err
}
func (s *failingOperator) SetLiveAccess(context.Context, uuid.UUID, bool, string) (entity.Account, *repository.IssuedKey, error) {
	return entity.Account{}, nil, s.err
}

func TestOperatorHandlersRejectFailures(t *testing.T) {
	ctx := context.Background()
	server := NewServer(nil, nil, nil)
	id := uuid.NewString()
	enabled := true
	create := &createAccountInput{}
	create.Body.DueDiligence.ReviewedAt = "invalid"
	update := &updateAccountInput{Account: id}
	update.Body.ChargesEnabled = &enabled
	recoverKey := &recoverKeyInput{Account: id}
	if _, err := server.createAccount(ctx, create); err == nil {
		t.Fatal("missing operator")
	}
	if _, err := server.updateAccount(ctx, update); err == nil {
		t.Fatal("missing operator")
	}
	if _, err := server.recoverAccountKey(ctx, recoverKey); err == nil {
		t.Fatal("missing operator")
	}
	server.operator = &failingOperator{err: gorm.ErrRecordNotFound}
	if _, err := server.createAccount(ctx, create); err == nil {
		t.Fatal("invalid review date")
	}
	create.Body.DueDiligence.ReviewedAt = "2026-01-01"
	for _, call := range []func() error{func() error { _, e := server.createAccount(ctx, create); return e }, func() error { _, e := server.updateAccount(ctx, update); return e }, func() error { _, e := server.recoverAccountKey(ctx, recoverKey); return e }} {
		e := call()
		status, ok := e.(interface{ GetStatus() int })
		if !ok || status.GetStatus() != http.StatusNotFound {
			t.Fatalf("operator error %v", e)
		}
	}
}

type failingSignatureVerifier struct{ err error }

func (v failingSignatureVerifier) Verify(context.Context, *http.Request) error { return v.err }

type operatorProblemCase struct {
	err                                        error
	code, enTitle, enDetail, trTitle, trDetail string
}

func TestOperatorSignatureProblemsAreLocalized(t *testing.T) {
	cases := []operatorProblemCase{
		{admin.ErrInvalidSignature, "SIGNATURE_INVALID", "Invalid Signature", "The operator request signature is invalid.", "Geçersiz İmza", "Operatör isteğinin imzası geçersiz."},
		{admin.ErrReplayed, "SIGNATURE_REPLAYED", "Signature Already Used", "The operator request signature was already used; sign the request again.", "İmza Daha Önce Kullanılmış", "Operatör isteğinin imzası daha önce kullanılmış; isteği yeniden imzalayın."},
	}
	for _, tc := range cases {
		for _, locale := range []string{"en", "tr"} {
			t.Run(tc.code+"/"+locale, func(t *testing.T) {
				assertOperatorProblem(t, tc, locale)
			})
		}
	}
}

func assertOperatorProblem(t *testing.T, tc operatorProblemCase, locale string) {
	t.Helper()
	server := NewServer(nil, nil, func(context.Context) error { return nil })
	server.SetOperator(failingSignatureVerifier{tc.err}, &operatorStub{})
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/accounts", strings.NewReader(`{}`))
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
	title, detail := tc.enTitle, tc.enDetail
	if locale == "tr" {
		title, detail = tc.trTitle, tc.trDetail
	}
	if res.StatusCode != 401 || problem.Status != 401 || problem.Type != "about:blank" || problem.Code != tc.code || problem.Title != title || problem.Detail != detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") {
		t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
	}
}

type operatorFailureCase struct {
	name        string
	configure   func(*Server)
	idempotency bool
}

func TestOperatorAuthenticationDependencyFailures(t *testing.T) {
	for _, tc := range []operatorFailureCase{
		{name: "operator not configured"},
		{name: "signature verification storage unavailable", configure: func(s *Server) {
			s.SetOperator(failingSignatureVerifier{errors.New("storage unavailable")}, &operatorStub{})
		}},
		{name: "idempotency storage unavailable", configure: func(s *Server) { s.SetOperator(acceptOperatorSignature{}, &operatorStub{}) }, idempotency: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertOperatorDependencyFailure(t, tc)
		})
	}
}

func assertOperatorDependencyFailure(t *testing.T, tc operatorFailureCase) {
	t.Helper()
	server := NewServer(nil, nil, func(context.Context) error { return nil })
	if tc.configure != nil {
		tc.configure(server)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/admin/accounts", strings.NewReader(`{}`))
	if tc.idempotency {
		req.Header.Set("Idempotency-Key", "attempt")
	}
	res, err := server.Handler().Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if res.Header.Get("Retry-After") == "" {
		t.Fatal("missing retry guidance")
	}
}
