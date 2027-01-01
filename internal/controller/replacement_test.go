package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type replacementControllerStore struct{ *controllerStore }

func (s *replacementControllerStore) SetReplacementCandidate(_ context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	payment, err := s.Get(context.Background(), id)
	if err != nil {
		return payment, err
	}
	payment.ReplacementHash = &hash
	s.payments[id] = payment
	return payment, nil
}
func (*replacementControllerStore) ResolveReplacement(context.Context, entity.Payment, bool, string, checkpoint.State) (bool, error) {
	return false, nil
}

func TestReplacementEndpointRequiresWritePermission(t *testing.T) {
	store := &replacementControllerStore{newControllerStore()}
	id := uuid.New()
	original := "0x" + strings.Repeat("a", 64)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &original}
	account := uuid.New()
	auth := principalAuthenticator{
		"write": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Permissions: map[string]bool{"payments.write": true}},
		"read":  {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Permissions: map[string]bool{"payments.read": true}},
	}
	app := NewServer(service.NewPayments(store, &controllerChain{}, 31337, 2), auth, func(context.Context) error { return nil }).Handler()
	path := "/v1/payments/" + id.String() + "/replacement"
	body := `{"transactionHash":"0x` + strings.Repeat("b", 64) + `"}`
	for _, tc := range []struct {
		token string
		want  int
	}{{"read", http.StatusForbidden}, {"", http.StatusUnauthorized}, {"write", http.StatusOK}} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.want {
			t.Fatalf("token=%s status=%d want=%d", tc.token, res.StatusCode, tc.want)
		}
	}
	if store.payments[id].ReplacementHash == nil {
		t.Fatal("candidate was not persisted")
	}
}

type replacementAtomicStore struct{ *atomicControllerStore }

func (s *replacementAtomicStore) SetReplacementCandidate(ctx context.Context, id uuid.UUID, hash string) (entity.Payment, error) {
	p, err := s.Get(ctx, id)
	if err != nil {
		return p, err
	}
	p.ReplacementHash = &hash
	s.payments[id] = p
	return p, s.complete(ctx, p)
}
func (*replacementAtomicStore) ResolveReplacement(context.Context, entity.Payment, bool, string, checkpoint.State) (bool, error) {
	return false, nil
}

func TestReplacementEndpointIdempotencyReplay(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &replacementAtomicStore{&atomicControllerStore{controllerStore: newControllerStore(), keys: keys}}
	id := uuid.New()
	original := "0x" + strings.Repeat("a", 64)
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentSubmitted, TransactionHash: &original}
	app := newTestServer(service.NewPayments(store, &controllerChain{}, 1, 1), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys)).Handler()
	post := func(hash string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/v1/payments/"+id.String()+"/replacement", strings.NewReader(`{"transactionHash":"`+hash+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set("Idempotency-Key", "replacement-key")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		return res.StatusCode, res.Header.Get("Idempotent-Replayed")
	}
	hash := "0x" + strings.Repeat("b", 64)
	if status, replay := post(hash); status != 200 || replay != "" {
		t.Fatalf("first %d %s", status, replay)
	}
	if status, replay := post(hash); status != 200 || replay != "true" {
		t.Fatalf("replay %d %s", status, replay)
	}
	if status, _ := post("0x" + strings.Repeat("c", 64)); status != 400 {
		t.Fatalf("different request %d", status)
	}
}

func TestDiscoveryAndReplacementHandlersRejectInvalidInputs(t *testing.T) {
	store := &replacementControllerStore{newControllerStore()}
	server := NewServer(service.NewPayments(store, &controllerChain{}, 31337, 2), nil, nil)
	ctx := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.New()}, Secret: true})
	invalidHint := &DiscoveryHintInput{ID: "invalid"}
	if _, err := server.submitDiscoveryHint(ctx, invalidHint); err == nil {
		t.Fatal("invalid hint ID accepted")
	}
	invalidHint.ID = uuid.NewString()
	invalidHint.Body.TransactionHash = "invalid"
	if _, err := server.submitDiscoveryHint(ctx, invalidHint); err == nil {
		t.Fatal("invalid hint hash accepted")
	}
	invalidReplacement := &SubmitInput{ID: "invalid"}
	if _, err := server.suggestReplacement(ctx, invalidReplacement); err == nil {
		t.Fatal("invalid replacement ID accepted")
	}
	invalidReplacement.ID = uuid.NewString()
	invalidReplacement.Body.TransactionHash = "invalid"
	if _, err := server.suggestReplacement(ctx, invalidReplacement); err == nil {
		t.Fatal("invalid replacement hash accepted")
	}
	if _, err := server.suggestReplacement(context.Background(), invalidReplacement); err == nil {
		t.Fatal("unauthenticated replacement accepted")
	}
}
