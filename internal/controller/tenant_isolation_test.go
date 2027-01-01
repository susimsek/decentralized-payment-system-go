package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
)

type scopedControllerStore struct{ *atomicControllerStore }

func (s *scopedControllerStore) Create(ctx context.Context, payment *entity.Payment) (bool, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil {
		return false, err
	}
	payment.AccountID, payment.Livemode = p.Scope.AccountID, p.Scope.LiveMode
	return s.atomicControllerStore.Create(ctx, payment)
}

func (s *scopedControllerStore) Get(ctx context.Context, id uuid.UUID) (entity.Payment, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil {
		return entity.Payment{}, err
	}
	payment, err := s.atomicControllerStore.Get(ctx, id)
	if err == nil && (payment.AccountID != p.Scope.AccountID || payment.Livemode != p.Scope.LiveMode) {
		return entity.Payment{}, gorm.ErrRecordNotFound
	}
	return payment, err
}

func (s *scopedControllerStore) SetDiscoveryHint(ctx context.Context, id uuid.UUID, _ string) (entity.Payment, error) {
	return s.Get(ctx, id)
}

func TestDiscoveryHintRequiresWritePermissionAndOwnAccount(t *testing.T) {
	store := &scopedControllerStore{&atomicControllerStore{controllerStore: newControllerStore()}}
	accountA, accountB, id := uuid.New(), uuid.New(), uuid.New()
	address := "0x1111111111111111111111111111111111111111"
	store.payments[id] = entity.Payment{ID: id, AccountID: accountA, Status: entity.PaymentPending, DepositAddress: &address}
	principal := func(account uuid.UUID, permission string) tenancy.Principal {
		return tenancy.Principal{Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Permissions: map[string]bool{permission: true}}
	}
	auth := principalAuthenticator{"owner": principal(accountA, "payments.write"), "reader": principal(accountA, "payments.read"), "foreign": principal(accountB, "payments.write")}
	app := NewServer(service.NewPayments(store, &controllerChain{}, 1, 1), auth, func(context.Context) error { return nil }).Handler()
	for _, tc := range []struct {
		token string
		want  int
	}{{"owner", 202}, {"reader", 403}, {"foreign", 404}} {
		req := httptest.NewRequest(http.MethodPost, "/v1/payments/"+id.String()+"/transactions", strings.NewReader(`{"transactionHash":"0x`+strings.Repeat("a", 64)+`"}`))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("%s = %d, want %d", tc.token, res.StatusCode, tc.want)
		}
	}
}

func TestMissingAndForeignPaymentsShareNotFoundResponse(t *testing.T) {
	store := &scopedControllerStore{&atomicControllerStore{controllerStore: newControllerStore()}}
	owner, other, id := uuid.New(), uuid.New(), uuid.New()
	store.payments[id] = entity.Payment{ID: id, AccountID: owner, Status: entity.PaymentPending}
	auth := principalAuthenticator{"reader": {Scope: tenancy.Scope{AccountID: other}, KeyID: uuid.New(), Permissions: map[string]bool{"payments.read": true}}}
	app := NewServer(service.NewPayments(store, &controllerChain{}, 1, 1), auth, func(context.Context) error { return nil }).Handler()
	for _, paymentID := range []uuid.UUID{id, uuid.New()} {
		req := httptest.NewRequest(http.MethodGet, "/v1/payments/"+paymentID.String(), nil)
		req.Header.Set("Authorization", "Bearer reader")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		var problem Problem
		err = json.NewDecoder(res.Body).Decode(&problem)
		_ = res.Body.Close()
		if err != nil || res.StatusCode != http.StatusNotFound || problem.Code != "NOT_FOUND" || problem.Detail != "The requested resource was not found." {
			t.Fatalf("not found response = %#v, status = %d, error = %v", problem, res.StatusCode, err)
		}
	}
}

func TestAccountAccessAndAuthorizationBeforeReplay(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &scopedControllerStore{&atomicControllerStore{controllerStore: newControllerStore(), keys: keys}}
	accountA, accountB := uuid.New(), uuid.New()
	principal := func(account uuid.UUID, grants map[string]bool) tenancy.Principal {
		return tenancy.Principal{Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Permissions: grants}
	}
	auth := principalAuthenticator{
		"a-write": principal(accountA, map[string]bool{"payments.write": true}),
		"a-read":  principal(accountA, map[string]bool{"payments.read": true}),
		"b-write": principal(accountB, map[string]bool{"payments.write": true}),
	}
	app := NewServer(service.NewPayments(store, &controllerChain{}, 31337, 2), auth, func(context.Context) error { return nil }, service.NewIdempotency(keys)).Handler()
	body := `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"1"}`
	request := func(method, path, token string) (int, PaymentResponse, string) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "same-key")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var payment PaymentResponse
		if res.StatusCode < 300 {
			_ = json.NewDecoder(res.Body).Decode(&payment)
		}
		return res.StatusCode, payment, res.Header.Get("Idempotent-Replayed")
	}
	status, a, _ := request(http.MethodPost, "/v1/payments", "a-write")
	if status != http.StatusCreated {
		t.Fatalf("account A create: %d", status)
	}
	status, _, replay := request(http.MethodPost, "/v1/payments", "a-read")
	if status != http.StatusForbidden || replay != "" {
		t.Fatalf("read-only replay: %d %q", status, replay)
	}
	status, b, replay := request(http.MethodPost, "/v1/payments", "b-write")
	if status != http.StatusCreated || replay != "" || a.ID == b.ID {
		t.Fatalf("account B create: %d %q", status, replay)
	}
	status, _, _ = request(http.MethodGet, "/v1/payments/"+a.ID.String(), "b-write")
	if status != http.StatusNotFound {
		t.Fatalf("cross-account read: %d", status)
	}
	status, _, replay = request(http.MethodPost, "/v1/payments", "a-write")
	if status != http.StatusCreated || replay != "true" {
		t.Fatalf("own replay: %d %q", status, replay)
	}
}

func TestTestAndLiveKeysUseSeparateChainsInOneServer(t *testing.T) {
	account := uuid.New()
	makePrincipal := func(live bool) tenancy.Principal {
		return tenancy.Principal{Scope: tenancy.Scope{AccountID: account, LiveMode: live}, KeyID: uuid.New(), Secret: true}
	}
	auth := principalAuthenticator{"test": makePrincipal(false), "live": makePrincipal(true)}
	store := &scopedControllerStore{&atomicControllerStore{controllerStore: newControllerStore()}}
	server := NewServer(service.NewPayments(store, &controllerChain{}, 111, 2), auth, func(context.Context) error { return nil })
	server.SetLivePayments(service.NewPayments(store, &controllerChain{}, 222, 2))
	app := server.Handler()
	body := `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"1"}`
	create := func(token string) PaymentResponse {
		req := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var payment PaymentResponse
		if res.StatusCode != http.StatusCreated || json.NewDecoder(res.Body).Decode(&payment) != nil {
			t.Fatalf("%s mode status %d", token, res.StatusCode)
		}
		return payment
	}
	test := create("test")
	live := create("live")
	if test.ChainID != 111 || live.ChainID != 222 {
		t.Fatalf("chains = %d, %d", test.ChainID, live.ChainID)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/payments/"+test.ID.String(), nil)
	req.Header.Set("Authorization", "Bearer live")
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("cross-mode read status %d", res.StatusCode)
	}
}
