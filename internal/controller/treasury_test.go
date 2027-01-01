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

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"github.com/susimsek/decentralized-payment-system-go/internal/treasury"
)

type controllerTreasuryChain struct{}

func (controllerTreasuryChain) TreasuryIsContract(context.Context, common.Address) (bool, error) {
	return false, nil
}
func (controllerTreasuryChain) VerifyTreasury(context.Context, common.Address, string, []byte) (checkpoint.State, error) {
	return checkpoint.State{Initialized: true}, nil
}

type controllerTreasuryStore struct {
	challenge entity.TreasuryChallenge
	id        uuid.UUID
}

func (s *controllerTreasuryStore) CreateChallenge(_ context.Context, c entity.TreasuryChallenge) (treasury.ChallengeView, error) {
	s.challenge = c
	return treasury.ChallengeView{Message: c.Message, ExpiresAt: c.ExpiresAt}, nil
}
func (s *controllerTreasuryStore) FindChallenge(_ context.Context, _ uint64, message string) (entity.TreasuryChallenge, error) {
	if message != s.challenge.Message {
		return entity.TreasuryChallenge{}, treasury.ErrChallengeInvalid
	}
	return s.challenge, nil
}
func (s *controllerTreasuryStore) AcceptTreasury(_ context.Context, _ entity.TreasuryChallenge, _ checkpoint.State) (treasury.View, error) {
	return treasury.View{ID: s.id, Status: "pending"}, nil
}
func (s *controllerTreasuryStore) GetTreasury(_ context.Context, _ uint64, id uuid.UUID) (treasury.View, error) {
	if id != s.id {
		return treasury.View{}, treasury.ErrNotFound
	}
	return treasury.View{ID: id, Status: "pending"}, nil
}
func (s *controllerTreasuryStore) CancelTreasury(_ context.Context, _ uint64, id uuid.UUID) (treasury.View, error) {
	if id != s.id {
		return treasury.View{}, treasury.ErrNotFound
	}
	return treasury.View{ID: id, Status: "canceled"}, nil
}

func (*controllerTreasuryStore) ListTreasuries(context.Context, uint64, int, *uuid.UUID, *uuid.UUID, string) (treasury.Page, error) {
	return treasury.Page{Data: []treasury.View{}}, nil
}

func TestTreasuryEndpointsAndReadPermission(t *testing.T) {
	account := uuid.New()
	auth := principalAuthenticator{"secret": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Secret: true}, "reader": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Permissions: map[string]bool{"treasury.read": true}}}
	store := &controllerTreasuryStore{id: uuid.New()}
	treasuries, err := service.NewTreasuries(store, controllerTreasuryChain{}, 31337, "https://api.example")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(nil, auth, func(context.Context) error { return nil })
	server.SetTreasuries(treasuries, nil)
	app := server.Handler()
	request := func(method, path, token, body string) (int, []byte) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var raw json.RawMessage
		_ = json.NewDecoder(res.Body).Decode(&raw)
		return res.StatusCode, raw
	}
	status, _ := request("POST", "/v1/treasuries/challenge", "reader", `{"chainId":31337,"address":"0x1111111111111111111111111111111111111111"}`)
	if status != http.StatusForbidden {
		t.Fatalf("read-only challenge = %d", status)
	}
	status, raw := request("POST", "/v1/treasuries/challenge", "secret", `{"chainId":31337,"address":"0x1111111111111111111111111111111111111111"}`)
	var challenge treasury.ChallengeView
	if status != http.StatusOK || json.Unmarshal(raw, &challenge) != nil || challenge.Message == "" {
		t.Fatalf("challenge = %d %s", status, raw)
	}
	payload, _ := json.Marshal(map[string]any{"chainId": 31337, "message": challenge.Message, "signature": "0x01"})
	status, _ = request("POST", "/v1/treasuries", "secret", string(payload))
	if status != http.StatusOK {
		t.Fatalf("submit = %d", status)
	}
	status, _ = request("GET", "/v1/treasuries?chainId=31337&limit=20", "reader", "")
	if status != http.StatusOK {
		t.Fatalf("list = %d", status)
	}
	status, _ = request("GET", "/v1/treasuries?chainId=1&limit=20", "reader", "")
	if status != http.StatusBadRequest {
		t.Fatalf("wrong chain list = %d", status)
	}
	path := "/v1/treasuries/" + store.id.String()
	status, _ = request("GET", path, "reader", "")
	if status != http.StatusOK {
		t.Fatalf("read = %d", status)
	}
	status, _ = request("POST", path+"/cancel", "secret", "")
	if status != http.StatusOK {
		t.Fatalf("cancel = %d", status)
	}
	status, _ = request("GET", "/v1/treasuries/"+uuid.NewString(), "secret", "")
	if status != http.StatusNotFound {
		t.Fatalf("missing = %d", status)
	}
}

func TestTreasuryErrorMappingAndMissingModes(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{treasury.ErrChallengeInvalid, 400}, {treasury.ErrProofInvalid, 400}, {treasury.ErrDestination, 400}, {treasury.ErrNotConfigured, 400}, {treasury.ErrNotPending, 400}, {treasury.ErrNotFound, 404}, {checkpoint.ErrConcurrent, 503}, {checkpoint.ErrFrozen, 400}, {checkpoint.ErrStale, 503},
	} {
		mapped := mapTreasuryError(context.Background(), tc.err)
		status, ok := mapped.(interface{ GetStatus() int })
		if !ok || status.GetStatus() != tc.want {
			t.Fatalf("%v -> %v", tc.err, mapped)
		}
	}
	server := NewServer(nil, nil, nil)
	if _, err := server.treasuryFor(context.Background()); err == nil {
		t.Fatal("unauthenticated treasury")
	}
	ctx := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.New(), LiveMode: true}, KeyID: uuid.New(), Secret: true})
	if _, err := server.treasuryFor(ctx); err == nil {
		t.Fatal("missing live treasury service")
	}
}

func TestTreasuryHandlersRejectMalformedRequests(t *testing.T) {
	store := &controllerTreasuryStore{id: uuid.New()}
	treasuries, err := service.NewTreasuries(store, controllerTreasuryChain{}, 31337, "https://api.example")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(nil, nil, nil)
	server.SetTreasuries(treasuries, nil)
	ctx := tenancy.WithPrincipal(context.Background(), tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.New()}, KeyID: uuid.New(), Secret: true})
	if _, err := server.treasuryGet(ctx, &treasuryIDInput{ID: "invalid"}); err == nil {
		t.Fatal("bad get ID accepted")
	}
	if _, err := server.treasuryCancel(ctx, &treasuryCancelInput{ID: "invalid"}); err == nil {
		t.Fatal("bad cancel ID accepted")
	}
	if _, err := server.treasuryList(ctx, &treasuryListInput{StartingAfter: "bad", ChainID: 31337, Limit: 20}); err == nil {
		t.Fatal("bad after cursor accepted")
	}
	if _, err := server.treasuryList(ctx, &treasuryListInput{EndingBefore: "bad", ChainID: 31337, Limit: 20}); err == nil {
		t.Fatal("bad before cursor accepted")
	}
	if _, err := server.treasurySubmit(ctx, &treasurySubmitInput{}); err == nil {
		t.Fatal("bad proof accepted")
	}
	if _, err := server.treasuryChallenge(ctx, &treasuryChallengeInput{}); err == nil {
		t.Fatal("bad challenge accepted")
	}
	for _, call := range []func() error{
		func() error { _, e := server.treasuryGet(context.Background(), &treasuryIDInput{}); return e },
		func() error { _, e := server.treasuryCancel(context.Background(), &treasuryCancelInput{}); return e },
		func() error { _, e := server.treasuryList(context.Background(), &treasuryListInput{}); return e },
		func() error { _, e := server.treasurySubmit(context.Background(), &treasurySubmitInput{}); return e },
		func() error {
			_, e := server.treasuryChallenge(context.Background(), &treasuryChallengeInput{})
			return e
		},
	} {
		if err := call(); err == nil {
			t.Fatal("unauthenticated call accepted")
		}
	}
}

func TestTreasuryDependencyTimeoutAndUnexpectedFailureMapping(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{diagnostic.Wrap("evm_rpc", "verify treasury", context.DeadlineExceeded), http.StatusServiceUnavailable},
		{errors.New("unexpected"), http.StatusInternalServerError},
		{treasury.ErrInvalidPage, http.StatusBadRequest},
	} {
		got := mapTreasuryError(context.Background(), tc.err)
		status, ok := got.(interface{ GetStatus() int })
		if !ok || status.GetStatus() != tc.want {
			t.Fatalf("%v mapped to %v", tc.err, got)
		}
	}
}

type treasuryErrorPaymentStore struct {
	*controllerStore
	err error
}

func (s *treasuryErrorPaymentStore) Create(context.Context, *entity.Payment) (bool, error) {
	return false, s.err
}

type treasuryErrorStore struct {
	*controllerTreasuryStore
	cancelErr error
}

func (s *treasuryErrorStore) CancelTreasury(context.Context, uint64, uuid.UUID) (treasury.View, error) {
	return treasury.View{}, s.cancelErr
}

type invalidTreasuryProofChain struct{ controllerTreasuryChain }

func (invalidTreasuryProofChain) VerifyTreasury(context.Context, common.Address, string, []byte) (checkpoint.State, error) {
	return checkpoint.State{}, chain.ErrInvalidTreasuryProof
}

func TestTreasuryProblemCodesAcrossPaymentAndTreasuryEndpoints(t *testing.T) {
	cases := []struct {
		name, method, path, body                   string
		paymentErr, cancelErr                      error
		code, enTitle, enDetail, trTitle, trDetail string
	}{
		{"not configured", http.MethodPost, "/v1/payments", `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"100"}`, treasury.ErrNotConfigured, nil, "TREASURY_NOT_SET", "Treasury Not Set", "No active treasury is configured for this account and chain.", "Hazine Adresi Ayarlanmamış", "Bu hesap ve zincir için etkin bir hazine adresi ayarlanmamış."},
		{"destination mismatch", http.MethodPost, "/v1/payments", `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"100"}`, treasury.ErrDestination, nil, "TREASURY_DESTINATION_MISMATCH", "Treasury Destination Mismatch", "The payment recipient must match the active treasury.", "Hazine Adresi Uyuşmuyor", "Ödeme alıcısı etkin hazine adresiyle eşleşmelidir."},
		{"invalid challenge", http.MethodPost, "/v1/treasuries/challenge", `{"chainId":1,"address":"0x1111111111111111111111111111111111111111"}`, nil, nil, "TREASURY_CHALLENGE_INVALID", "Treasury Challenge Invalid", "The treasury challenge is invalid or does not match this request.", "Hazine Doğrulama İsteği Geçersiz", "Hazine doğrulama isteği geçersiz veya bu istekle eşleşmiyor."},
		{"invalid proof", http.MethodPost, "/v1/treasuries", `{"chainId":31337,"message":"proof","signature":"0x01"}`, nil, nil, "TREASURY_PROOF_INVALID", "Treasury Proof Invalid", "The treasury ownership proof is invalid.", "Hazine Sahiplik Kanıtı Geçersiz", "Hazine adresi sahiplik kanıtı geçersiz."},
		{"not pending", http.MethodPost, "/v1/treasuries/" + uuid.NewString() + "/cancel", "", nil, treasury.ErrNotPending, "TREASURY_UNEXPECTED_STATE", "Treasury Unexpected State", "Only a pending treasury change can be canceled.", "Hazine Durumu Geçersiz", "Yalnızca bekleyen hazine değişikliği iptal edilebilir."},
	}
	for _, tc := range cases {
		for _, locale := range []string{"en", "tr"} {
			t.Run(tc.name+"/"+locale, func(t *testing.T) {
				paymentStore := &treasuryErrorPaymentStore{controllerStore: newControllerStore(), err: tc.paymentErr}
				server := newTestServer(service.NewPayments(paymentStore, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
				store := &treasuryErrorStore{controllerTreasuryStore: &controllerTreasuryStore{challenge: entity.TreasuryChallenge{Message: "proof", Address: "0x1111111111111111111111111111111111111111"}}, cancelErr: tc.cancelErr}
				treasuries, err := service.NewTreasuries(store, invalidTreasuryProofChain{}, 31337, "https://api.example")
				if err != nil {
					t.Fatal(err)
				}
				server.SetTreasuries(treasuries, nil)
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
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
				if res.StatusCode != 400 || problem.Status != 400 || problem.Type != "about:blank" || problem.Code != tc.code || problem.Title != title || problem.Detail != detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") {
					t.Fatalf("status=%d problem=%#v headers=%#v", res.StatusCode, problem, res.Header)
				}
			})
		}
	}
}

type challengeStateStore struct {
	*controllerTreasuryStore
	state error
}

func (s *challengeStateStore) FindChallenge(context.Context, uint64, string) (entity.TreasuryChallenge, error) {
	return entity.TreasuryChallenge{}, s.state
}

func TestTreasuryChallengeExpiredAndUsedProblems(t *testing.T) {
	cases := []struct {
		name                                       string
		err                                        error
		code, enTitle, enDetail, trTitle, trDetail string
	}{
		{"expired", treasury.ErrChallengeExpired, "TREASURY_CHALLENGE_EXPIRED", "Treasury Challenge Expired", "The treasury challenge has expired; request a new one.", "Hazine Doğrulama İsteğinin Süresi Dolmuş", "Hazine doğrulama isteğinin süresi dolmuş; yeni bir istek oluşturun."},
		{"used", treasury.ErrChallengeUsed, "TREASURY_CHALLENGE_USED", "Treasury Challenge Used", "The treasury challenge has already been used; request a new one.", "Hazine Doğrulama İsteği Kullanılmış", "Hazine doğrulama isteği daha önce kullanılmış; yeni bir istek oluşturun."},
	}
	for _, tc := range cases {
		for _, locale := range []string{"en", "tr"} {
			t.Run(tc.name+"/"+locale, func(t *testing.T) {
				server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
				store := &challengeStateStore{controllerTreasuryStore: &controllerTreasuryStore{}, state: tc.err}
				treasuries, err := service.NewTreasuries(store, controllerTreasuryChain{}, 31337, "https://api.example")
				if err != nil {
					t.Fatal(err)
				}
				server.SetTreasuries(treasuries, nil)
				req := httptest.NewRequest(http.MethodPost, "/v1/treasuries", strings.NewReader(`{"chainId":31337,"message":"proof","signature":"0x01"}`))
				req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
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
				if res.StatusCode != 400 || problem.Status != 400 || problem.Code != tc.code || problem.Title != title || problem.Detail != detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") {
					t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
				}
			})
		}
	}
}

type challengeRaceStore struct {
	*controllerTreasuryStore
	state error
}

func (s *challengeRaceStore) AcceptTreasury(context.Context, entity.TreasuryChallenge, checkpoint.State) (treasury.View, error) {
	return treasury.View{}, s.state
}

func TestTreasuryChallengeStateChangeDuringProof(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{{treasury.ErrChallengeExpired, "TREASURY_CHALLENGE_EXPIRED"}, {treasury.ErrChallengeUsed, "TREASURY_CHALLENGE_USED"}} {
		t.Run(tc.code, func(t *testing.T) {
			server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
			store := &challengeRaceStore{controllerTreasuryStore: &controllerTreasuryStore{challenge: entity.TreasuryChallenge{Message: "proof", Address: "0x1111111111111111111111111111111111111111"}}, state: tc.err}
			treasuries, err := service.NewTreasuries(store, controllerTreasuryChain{}, 31337, "https://api.example")
			if err != nil {
				t.Fatal(err)
			}
			server.SetTreasuries(treasuries, nil)
			req := httptest.NewRequest(http.MethodPost, "/v1/treasuries", strings.NewReader(`{"chainId":31337,"message":"proof","signature":"0x01"}`))
			req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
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
			if res.StatusCode != http.StatusBadRequest || problem.Code != tc.code {
				t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
			}
		})
	}
}

func TestTreasuryOwnershipLossUsesIdempotencyInUseProblem(t *testing.T) {
	for _, tc := range []struct{ locale, title, detail string }{
		{"en", "Idempotency Key In Use", "A request with this idempotency key is still in progress."},
		{"tr", "Tekrar İşlem Anahtarı Kullanımda", "Bu tekrar işlem anahtarıyla bir istek hâlâ işleniyor."},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
			store := &challengeRaceStore{controllerTreasuryStore: &controllerTreasuryStore{challenge: entity.TreasuryChallenge{Message: "proof", Address: "0x1111111111111111111111111111111111111111"}}, state: idempotency.ErrOwnershipLost}
			treasuries, err := service.NewTreasuries(store, controllerTreasuryChain{}, 31337, "https://api.example")
			if err != nil {
				t.Fatal(err)
			}
			server.SetTreasuries(treasuries, nil)
			req := httptest.NewRequest(http.MethodPost, "/v1/treasuries", strings.NewReader(`{"chainId":31337,"message":"proof","signature":"0x01"}`))
			req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept-Language", tc.locale)
			res, err := server.Handler().Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			var problem Problem
			if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != http.StatusConflict || problem.Status != http.StatusConflict || problem.Code != "IDEMPOTENCY_KEY_IN_USE" || problem.Title != tc.title || problem.Detail != tc.detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") {
				t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
			}
		})
	}
}

func TestTreasuryPendingAndUnchangedProblemsAreLocalized(t *testing.T) {
	for _, tc := range []struct {
		err                                        error
		code, enTitle, enDetail, trTitle, trDetail string
	}{
		{treasury.ErrChangePending, "TREASURY_CHANGE_PENDING", "Treasury Change Pending", "A treasury change is already pending on this chain; cancel it first.", "Hazine Değişikliği Bekliyor", "Bu zincirde zaten bekleyen bir hazine değişikliği var; önce onu iptal edin."},
		{treasury.ErrUnchanged, "TREASURY_UNCHANGED", "Treasury Unchanged", "This address is already the active treasury on this chain.", "Hazine Adresi Değişmedi", "Bu adres zaten bu zincirde etkin hazine adresidir."},
	} {
		for _, locale := range []string{"en", "tr"} {
			t.Run(tc.code+"/"+locale, func(t *testing.T) {
				server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
				store := &challengeRaceStore{controllerTreasuryStore: &controllerTreasuryStore{challenge: entity.TreasuryChallenge{Message: "proof", Address: "0x1111111111111111111111111111111111111111"}}, state: tc.err}
				treasuries, err := service.NewTreasuries(store, controllerTreasuryChain{}, 31337, "https://api.example")
				if err != nil {
					t.Fatal(err)
				}
				server.SetTreasuries(treasuries, nil)
				req := httptest.NewRequest(http.MethodPost, "/v1/treasuries", strings.NewReader(`{"chainId":31337,"message":"proof","signature":"0x01"}`))
				req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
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
				if res.StatusCode != http.StatusBadRequest || problem.Status != http.StatusBadRequest || problem.Type != "about:blank" || problem.Code != tc.code || problem.Title != title || problem.Detail != detail || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/problem+json") {
					t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
				}
			})
		}
	}
}

type retryTreasuryStore struct {
	*controllerTreasuryStore
	claims            *memoryIdempotency
	blocked, consumed bool
	finds, accepts    int
}

func (s *retryTreasuryStore) FindChallenge(ctx context.Context, chainID uint64, message string) (entity.TreasuryChallenge, error) {
	s.finds++
	if s.consumed {
		return entity.TreasuryChallenge{}, treasury.ErrChallengeUsed
	}
	return s.controllerTreasuryStore.FindChallenge(ctx, chainID, message)
}
func (s *retryTreasuryStore) AcceptTreasury(ctx context.Context, _ entity.TreasuryChallenge, _ checkpoint.State) (treasury.View, error) {
	s.accepts++
	if s.blocked {
		return treasury.View{}, treasury.ErrChangePending
	}
	view := treasury.View{ID: s.id, ChainID: 31337, Status: "pending"}
	body, err := json.Marshal(view)
	if err != nil {
		return treasury.View{}, err
	}
	claim := idempotency.FromContext(ctx)
	response := idempotency.Response{Status: http.StatusOK, ContentType: "application/json", Body: body}
	saved, err := s.claims.Save(ctx, claim, response)
	if err != nil {
		return treasury.View{}, err
	}
	if !saved {
		return treasury.View{}, idempotency.ErrOwnershipLost
	}
	claim.Response = &response
	s.consumed = true
	return view, nil
}

func TestTreasuryPendingFailureReplaysAndNewKeyCanSucceed(t *testing.T) {
	claims := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &retryTreasuryStore{controllerTreasuryStore: &controllerTreasuryStore{id: uuid.New(), challenge: entity.TreasuryChallenge{Message: "proof", Address: "0x1111111111111111111111111111111111111111"}}, claims: claims, blocked: true}
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(claims))
	treasuries, err := service.NewTreasuries(store, controllerTreasuryChain{}, 31337, "https://api.example")
	if err != nil {
		t.Fatal(err)
	}
	server.SetTreasuries(treasuries, nil)
	app := server.Handler()
	request := func(key string) (int, string, []byte) {
		req := httptest.NewRequest(http.MethodPost, "/v1/treasuries", strings.NewReader(`{"chainId":31337,"message":"proof","signature":"0x01"}`))
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header.Get("Idempotent-Replayed"), body
	}
	status, _, body := request("treasury-change")
	if status != 400 || !strings.Contains(string(body), `"code":"TREASURY_CHANGE_PENDING"`) || store.consumed {
		t.Fatalf("pending response %d %s", status, body)
	}
	store.blocked = false
	status, replayed, second := request("treasury-change")
	if status != 400 || replayed != "true" || string(second) != string(body) || store.consumed || store.finds != 1 || store.accepts != 1 {
		t.Fatalf("business error replay status=%d replayed=%q finds=%d accepts=%d body=%s", status, replayed, store.finds, store.accepts, second)
	}
	status, replayed, firstSuccess := request("new-treasury-change")
	if status != 200 || replayed != "" || !store.consumed {
		t.Fatalf("new-key response %d %s", status, firstSuccess)
	}
	status, replayed, replaySuccess := request("new-treasury-change")
	if status != 200 || replayed != "true" || string(replaySuccess) != string(firstSuccess) || store.finds != 2 || store.accepts != 2 {
		t.Fatalf("success replay status=%d replayed=%q finds=%d accepts=%d", status, replayed, store.finds, store.accepts)
	}
}
