package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type memoryKey struct {
	fingerprint [32]byte
	owner       uuid.UUID
	response    *idempotency.Response
	created     time.Time
}

type memoryIdempotency struct {
	mu   sync.Mutex
	keys map[string]memoryKey
	now  time.Time
}

type faultyIdempotency struct {
	*memoryIdempotency
	acquireErr, saveErr, releaseErr error
	lost                            bool
}

func (s *faultyIdempotency) Acquire(ctx context.Context, key string, fingerprint [32]byte, owner uuid.UUID) (idempotency.Outcome, *idempotency.Response, error) {
	if s.acquireErr != nil {
		return idempotency.InUse, nil, s.acquireErr
	}
	return s.memoryIdempotency.Acquire(ctx, key, fingerprint, owner)
}

func (s *faultyIdempotency) Save(ctx context.Context, claim *idempotency.Claim, response idempotency.Response) (bool, error) {
	if s.saveErr != nil {
		return false, s.saveErr
	}
	if s.lost {
		return false, nil
	}
	return s.memoryIdempotency.Save(ctx, claim, response)
}

func (s *faultyIdempotency) Release(ctx context.Context, claim *idempotency.Claim) error {
	if s.releaseErr != nil {
		return s.releaseErr
	}
	return s.memoryIdempotency.Release(ctx, claim)
}

type idempotencySQLState string

func (s idempotencySQLState) Error() string    { return "database error" }
func (s idempotencySQLState) SQLState() string { return string(s) }

func (s *memoryIdempotency) Acquire(_ context.Context, key string, fingerprint [32]byte, owner uuid.UUID) (idempotency.Outcome, *idempotency.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, exists := s.keys[key]
	if !exists || s.now.Sub(record.created) > 24*time.Hour || (record.response == nil && record.fingerprint == fingerprint && s.now.Sub(record.created) > time.Minute) {
		s.keys[key] = memoryKey{fingerprint: fingerprint, owner: owner, created: s.now}
		return idempotency.Claimed, nil, nil
	}
	if record.fingerprint != fingerprint {
		return idempotency.DifferentRequest, nil, nil
	}
	if record.response != nil {
		return idempotency.Replay, record.response, nil
	}
	return idempotency.InUse, nil, nil
}

func (s *memoryIdempotency) Save(_ context.Context, claim *idempotency.Claim, response idempotency.Response) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record, exists := s.keys[claim.Key]
	if !exists || record.owner != claim.Owner || record.response != nil {
		return false, nil
	}
	record.response = &response
	s.keys[claim.Key] = record
	return true, nil
}

func (s *memoryIdempotency) Release(_ context.Context, claim *idempotency.Claim) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if record, ok := s.keys[claim.Key]; ok && record.owner == claim.Owner && record.response == nil {
		delete(s.keys, claim.Key)
	}
	return nil
}

func (*memoryIdempotency) Prune(context.Context) error { return nil }

type atomicControllerStore struct {
	*controllerStore
	keys *memoryIdempotency
}

type blockingControllerStore struct {
	*atomicControllerStore
	started chan struct{}
	proceed chan struct{}
}

func (s *blockingControllerStore) Create(ctx context.Context, payment *entity.Payment) (bool, error) {
	close(s.started)
	<-s.proceed
	return s.atomicControllerStore.Create(ctx, payment)
}

func (s *atomicControllerStore) Create(ctx context.Context, payment *entity.Payment) (bool, error) {
	created, err := s.controllerStore.Create(ctx, payment)
	if err != nil {
		return created, err
	}
	return created, s.complete(ctx, *payment)
}

func (s *atomicControllerStore) AttachTransaction(ctx context.Context, id uuid.UUID, hash string) error {
	if err := s.controllerStore.AttachTransaction(ctx, id, hash); err != nil {
		return err
	}
	return s.complete(ctx, s.payments[id])
}

func (s *atomicControllerStore) complete(ctx context.Context, payment entity.Payment) error {
	claim := idempotency.FromContext(ctx)
	if claim == nil {
		return nil
	}
	response, err := claim.Render(payment)
	if err != nil {
		return err
	}
	saved, err := s.keys.Save(ctx, claim, response)
	if err != nil {
		return err
	}
	if !saved {
		return idempotency.ErrOwnershipLost
	}
	claim.Response = &response
	return nil
}

func TestIdempotencyReplaysOriginalResponseAndRejectsDifferentRequest(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &atomicControllerStore{controllerStore: newControllerStore(), keys: keys}
	server := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys))
	app := server.Handler()
	body := `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"100"}`
	request := idempotencyRequester(t, app)
	firstStatus, firstHeader, firstBody := request("retry-key", body)
	if firstStatus != http.StatusCreated {
		t.Fatalf("first = %d %s", firstStatus, firstBody)
	}
	var payment PaymentResponse
	if err := json.Unmarshal(firstBody, &payment); err != nil {
		t.Fatal(err)
	}
	updated := store.payments[payment.ID]
	updated.Status = entity.PaymentConfirmed
	store.payments[payment.ID] = updated
	replayStatus, replayHeader, replayBody := request("retry-key", body)
	if replayStatus != firstStatus || string(replayBody) != string(firstBody) || replayHeader.Get("Idempotent-Replayed") != "true" || replayHeader.Get("Location") != firstHeader.Get("Location") {
		t.Fatalf("replay = %d %s, headers %#v; first = %s", replayStatus, replayBody, replayHeader, firstBody)
	}
	if firstHeader.Get("Request-Id") == "" || firstHeader.Get("Request-Id") == replayHeader.Get("Request-Id") || replayHeader.Get("Request-Id") == "" {
		t.Fatalf("each request needs its own ID: first=%q replay=%q", firstHeader.Get("Request-Id"), replayHeader.Get("Request-Id"))
	}
	conflictStatus, _, conflictBody := request("retry-key", strings.Replace(body, `"100"`, `"200"`, 1))
	if conflictStatus != http.StatusBadRequest || !strings.Contains(string(conflictBody), `"code":"IDEMPOTENCY_KEY_REUSED"`) {
		t.Fatalf("conflict = %d %s", conflictStatus, conflictBody)
	}
	for _, tc := range []struct{ language, title, detail string }{
		{"en", "Idempotency Key Reused", "The idempotency key was used for a different request."},
		{"tr", "Tekrar İşlem Anahtarı Yeniden Kullanılmış", "Tekrar işlem anahtarı farklı bir istekte kullanılmış."},
	} {
		status, headers, body := request("retry-key", strings.Replace(body, `"100"`, `"200"`, 1), tc.language)
		var problem Problem
		if err := json.Unmarshal(body, &problem); err != nil {
			t.Fatal(err)
		}
		if status != http.StatusBadRequest || problem.Code != "IDEMPOTENCY_KEY_REUSED" || problem.Title != tc.title || problem.Detail != tc.detail || !strings.HasPrefix(headers.Get("Content-Type"), "application/problem+json") {
			t.Fatalf("%s conflict = %d %s", tc.language, status, body)
		}
	}
	keys.now = keys.now.Add(25 * time.Hour)
	expiredStatus, expiredHeader, expiredBody := request("retry-key", body)
	if expiredStatus != http.StatusCreated || string(expiredBody) == string(firstBody) || expiredHeader.Get("Idempotent-Replayed") != "" {
		t.Fatalf("expired = %d %s", expiredStatus, expiredBody)
	}
	noKeyStatus, _, noKeyBody := request("", body)
	if noKeyStatus != http.StatusCreated {
		t.Fatalf("unkeyed = %d %s", noKeyStatus, noKeyBody)
	}
}

func idempotencyRequester(t *testing.T, app *fiber.App) func(string, string, ...string) (int, http.Header, []byte) {
	t.Helper()
	return func(key, body string, language ...string) (int, http.Header, []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		if len(language) > 0 {
			req.Header.Set("Accept-Language", language[0])
		}
		if key != "" {
			req.Header.Set(idempotencyHeader, key)
		}
		response, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, response.Header.Clone(), data
	}
}

func TestIdempotencyKeyParsing(t *testing.T) {
	for _, tc := range []struct {
		input            [][]byte
		key              string
		present, invalid bool
	}{
		{nil, "", false, false},
		{[][]byte{[]byte("  abc  ")}, "abc", true, false},
		{[][]byte{[]byte(`"a\\\"b"`)}, `a\"b`, true, false},
		{[][]byte{[]byte(" ")}, "", false, true},
		{[][]byte{[]byte(`"abc";p=1`)}, "", false, true},
		{[][]byte{[]byte("a"), []byte("b")}, "", false, true},
		{[][]byte{[]byte(strings.Repeat("a", 256))}, "", false, true},
		{[][]byte{[]byte("ö")}, "", false, true},
	} {
		key, present, err := parseIdempotencyKey(tc.input)
		if key != tc.key || present != tc.present || (err != nil) != tc.invalid {
			t.Errorf("parse %q = %q, %v, %v", tc.input, key, present, err)
		}
	}
}

func TestIdempotencyKeyLengthBoundaries(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &atomicControllerStore{controllerStore: newControllerStore(), keys: keys}
	server := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys))
	app := server.Handler()
	for _, tc := range []struct {
		key  string
		want int
	}{
		{"x", http.StatusCreated}, {strings.Repeat("x", 255), http.StatusCreated}, {strings.Repeat("x", 256), http.StatusBadRequest},
	} {
		body := `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"1"}`
		req := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set(idempotencyHeader, tc.key)
		response, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != tc.want {
			t.Errorf("key length %d: status = %d, want %d", len(tc.key), response.StatusCode, tc.want)
		}
	}
}

func TestIdempotencyFailureReplayAndTransientRelease(t *testing.T) {
	for _, tc := range []struct {
		status     int
		wantCalls  int
		wantReplay bool
	}{
		{http.StatusInternalServerError, 1, true},
		{http.StatusServiceUnavailable, 2, false},
		{http.StatusBadRequest, 2, false},
		{http.StatusUnauthorized, 2, false},
		{http.StatusForbidden, 2, false},
		{http.StatusTooManyRequests, 2, false},
		{http.StatusUnprocessableEntity, 2, false},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
			server := &Server{idempotency: service.NewIdempotency(keys)}
			app := fiber.New()
			app.Use(func(c fiber.Ctx) error {
				p, _ := (testAuthenticator{key: controllerAPIKey}).Authenticate(c.Context(), controllerAPIKey)
				c.SetContext(tenancy.WithPrincipal(c.Context(), p))
				return c.Next()
			})
			app.Use(server.idempotencyMiddleware)
			calls := 0
			app.Post("/v1/test", func(c fiber.Ctx) error {
				calls++
				return c.Status(tc.status).JSON(map[string]string{"error": "example"})
			})
			for i := range 2 {
				request := httptest.NewRequest(http.MethodPost, "/v1/test", strings.NewReader(`{}`))
				request.Header.Set(idempotencyHeader, "same-key")
				response, err := app.Test(request)
				if err != nil {
					t.Fatal(err)
				}
				_ = response.Body.Close()
				if response.StatusCode != tc.status || (i == 1 && (response.Header.Get("Idempotent-Replayed") == "true") != tc.wantReplay) {
					t.Fatalf("response = %d, replay %q", response.StatusCode, response.Header.Get("Idempotent-Replayed"))
				}
			}
			if calls != tc.wantCalls {
				t.Fatalf("handler called %d times, want %d", calls, tc.wantCalls)
			}
		})
	}
}

func TestIdempotencyTakeoverFencesOldOwner(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	fingerprint := idempotency.Fingerprint(http.MethodPost, "/v1/payments", []byte(`{}`))
	old := &idempotency.Claim{Key: "key", Owner: uuid.New()}
	if result, _, _ := keys.Acquire(context.Background(), old.Key, fingerprint, old.Owner); result != idempotency.Claimed {
		t.Fatal(result)
	}
	if result, _, _ := keys.Acquire(context.Background(), old.Key, fingerprint, uuid.New()); result != idempotency.InUse {
		t.Fatal(result)
	}
	keys.now = keys.now.Add(time.Minute + time.Second)
	newOwner := uuid.New()
	if result, _, _ := keys.Acquire(context.Background(), old.Key, fingerprint, newOwner); result != idempotency.Claimed {
		t.Fatal(result)
	}
	saved, err := keys.Save(context.Background(), old, idempotency.Response{Status: 201, Body: json.RawMessage(`{}`)})
	if err != nil || saved {
		t.Fatalf("old owner saved = %v, %v", saved, err)
	}
}

func TestIdempotencyTransactionSubmissionReplay(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &atomicControllerStore{controllerStore: newControllerStore(), keys: keys}
	id := uuid.New()
	store.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending}
	server := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys))
	app := server.Handler()
	path := "/v1/payments/" + id.String() + "/transaction"
	body := `{"transactionHash":"0x` + strings.Repeat("a", 64) + `"}`
	request := func(key string) (int, http.Header, []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set(idempotencyHeader, key)
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header.Clone(), data
	}
	firstStatus, _, original := request("submit-key")
	if firstStatus != http.StatusOK {
		t.Fatalf("submit = %d %s", firstStatus, original)
	}
	sameStatus, _, sameBody := request("different-key")
	var samePayment PaymentResponse
	if err := json.Unmarshal(sameBody, &samePayment); err != nil {
		t.Fatal(err)
	}
	if sameStatus != http.StatusOK || samePayment.ID != id || samePayment.Status != entity.PaymentSubmitted {
		t.Fatalf("same transaction = %d %s", sameStatus, sameBody)
	}
	sameReplay, sameHeaders, sameReplayBody := request("different-key")
	if sameReplay != http.StatusOK || sameHeaders.Get("Idempotent-Replayed") != "true" || string(sameReplayBody) != string(sameBody) {
		t.Fatalf("same transaction replay = %d %s", sameReplay, sameReplayBody)
	}
	updated := store.payments[id]
	updated.Status = entity.PaymentConfirmed
	store.payments[id] = updated
	replayedStatus, replayedHeaders, bodyReplay := request("submit-key")
	if replayedStatus != http.StatusOK || replayedHeaders.Get("Idempotent-Replayed") != "true" || string(bodyReplay) != string(original) {
		t.Fatalf("replay = %d %s, want %s", replayedStatus, bodyReplay, original)
	}
}

func TestIdempotencyValidationFailureReleasesKey(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &atomicControllerStore{controllerStore: newControllerStore(), keys: keys}
	server := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys))
	app := server.Handler()
	request := func(body string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set(idempotencyHeader, "same-key")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		return res.StatusCode
	}
	if got := request(`{"amountWei":`); got != http.StatusBadRequest {
		t.Fatalf("invalid status = %d", got)
	}
	valid := `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"100"}`
	if got := request(valid); got != http.StatusCreated {
		t.Fatalf("valid status = %d", got)
	}
}

func TestIdempotencyAuthenticatesBeforeClaim(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys))
	request := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(`{}`))
	request.Header.Set(idempotencyHeader, "key")
	res, err := server.Handler().Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusUnauthorized || len(keys.keys) != 0 {
		t.Fatalf("status = %d, claims = %d", res.StatusCode, len(keys.keys))
	}
}

func TestIdempotencyConcurrentRequestReturnsConflict(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &blockingControllerStore{atomicControllerStore: &atomicControllerStore{controllerStore: newControllerStore(), keys: keys}, started: make(chan struct{}), proceed: make(chan struct{})}
	server := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys))
	app := server.Handler()
	body := `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"100"}`
	type result struct {
		status int
		replay string
		err    error
	}
	request := func() result {
		req := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set(idempotencyHeader, "concurrent-key")
		res, err := app.Test(req, fiber.TestConfig{Timeout: 0})
		if err != nil {
			return result{err: err}
		}
		defer func() { _ = res.Body.Close() }()
		return result{status: res.StatusCode, replay: res.Header.Get("Idempotent-Replayed")}
	}
	results := make(chan result, 1)
	go func() { results <- request() }()
	<-store.started
	second := request()
	if second.err != nil {
		close(store.proceed)
		t.Fatal(second.err)
	}
	if second.status != http.StatusConflict {
		close(store.proceed)
		t.Fatalf("second status = %d", second.status)
	}
	close(store.proceed)
	first := <-results
	if first.err != nil {
		t.Fatal(first.err)
	}
	if first.status != http.StatusCreated {
		t.Fatalf("first status = %d", first.status)
	}
	replay := request()
	if replay.err != nil || replay.status != http.StatusCreated || replay.replay != "true" {
		t.Fatalf("replay = %#v", replay)
	}
}

func TestIdempotencyStorageAndHandlerFailures(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		acquireErr, saveErr, releaseErr error
		lost, handlerError, noChange    bool
		handlerStatus, wantStatus       int
	}{
		{name: "database unavailable", acquireErr: errors.New("database"), wantStatus: 503},
		{name: "lock timeout", acquireErr: idempotencySQLState("55P03"), wantStatus: 409},
		{name: "handler error", handlerError: true, wantStatus: 500},
		{name: "release failure", releaseErr: errors.New("release"), handlerStatus: 422, wantStatus: 422},
		{name: "save failure", saveErr: errors.New("save"), handlerStatus: 500, wantStatus: 500},
		{name: "lost ownership", lost: true, handlerStatus: 500, wantStatus: 500},
		{name: "unsaved mutation", handlerStatus: 201, wantStatus: 500},
		{name: "unchanged resource", noChange: true, handlerStatus: 200, wantStatus: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := &faultyIdempotency{memoryIdempotency: &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}, acquireErr: tc.acquireErr, saveErr: tc.saveErr, releaseErr: tc.releaseErr, lost: tc.lost}
			server := &Server{idempotency: service.NewIdempotency(keys)}
			app := fiber.New(fiber.Config{ErrorHandler: func(c fiber.Ctx, _ error) error { return writeProblem(c, newProblem(500, "")) }})
			app.Use(func(c fiber.Ctx) error {
				p, _ := (testAuthenticator{key: controllerAPIKey}).Authenticate(c.Context(), controllerAPIKey)
				c.SetContext(tenancy.WithPrincipal(c.Context(), p))
				return c.Next()
			})
			app.Use(server.idempotencyMiddleware)
			app.Post("/v1/test", func(c fiber.Ctx) error {
				if tc.handlerError {
					return errors.New("handler failed")
				}
				if tc.noChange {
					idempotency.FromContext(c.Context()).NoChange = true
				}
				return c.Status(tc.handlerStatus).JSON(map[string]string{"result": "example"})
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/test", strings.NewReader(`{}`))
			req.Header.Set(idempotencyHeader, "key")
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", res.StatusCode, tc.wantStatus)
			}
		})
	}
}

func TestIdempotencyTransactionNotFoundReplaysUntilNewKey(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	base := newControllerStore()
	id := uuid.New()
	base.payments[id] = entity.Payment{ID: id, Status: entity.PaymentPending}
	store := &atomicControllerStore{controllerStore: base, keys: keys}
	chainClient := &controllerChain{err: chain.ErrTransactionNotFound}
	server := newTestServer(service.NewPayments(store, chainClient, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys))
	app := server.Handler()
	hash := "0x" + strings.Repeat("a", 64)
	request := func(key, language, txHash string) (int, http.Header, []byte) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/payments/"+id.String()+"/transaction", strings.NewReader(`{"transactionHash":"`+txHash+`"}`))
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept-Language", language)
		req.Header.Set(idempotencyHeader, key)
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header.Clone(), body
	}
	status, firstHeaders, first := request("first-key", "en", hash)
	if status != http.StatusBadRequest || !strings.Contains(string(first), `"code":"TRANSACTION_NOT_FOUND"`) {
		t.Fatalf("first = %d %s", status, first)
	}
	chainClient.err = nil
	status, headers, replay := request("first-key", "tr", hash)
	if status != http.StatusBadRequest || headers.Get("Idempotent-Replayed") != "true" || string(replay) != string(first) || headers.Get("Request-Id") == firstHeaders.Get("Request-Id") || base.payments[id].Status != entity.PaymentPending {
		t.Fatalf("replay = %d %s headers=%v", status, replay, headers)
	}
	status, _, mismatch := request("first-key", "en", "0x"+strings.Repeat("b", 64))
	if status != http.StatusBadRequest || !strings.Contains(string(mismatch), `"code":"IDEMPOTENCY_KEY_REUSED"`) {
		t.Fatalf("mismatch = %d %s", status, mismatch)
	}
	status, headers, success := request("new-key", "en", hash)
	if status != http.StatusOK || headers.Get("Idempotent-Replayed") != "" || base.payments[id].Status != entity.PaymentSubmitted {
		t.Fatalf("new attempt = %d %s", status, success)
	}
}

func TestIdempotencyFieldValidationFailureReleasesKey(t *testing.T) {
	keys := &memoryIdempotency{keys: make(map[string]memoryKey), now: time.Now()}
	store := &atomicControllerStore{controllerStore: newControllerStore(), keys: keys}
	app := newTestServer(service.NewPayments(store, &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }, service.NewIdempotency(keys)).Handler()
	request := func(amount string) int {
		req := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(`{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"`+amount+`"}`))
		req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(idempotencyHeader, "retry-validation")
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		return res.StatusCode
	}
	if status := request("0"); status != http.StatusUnprocessableEntity {
		t.Fatalf("invalid = %d", status)
	}
	if status := request("115792089237316195423570985008687907853269984665640564039457584007913129639936"); status != http.StatusUnprocessableEntity {
		t.Fatalf("overflow = %d", status)
	}
	if status := request("100"); status != http.StatusCreated {
		t.Fatalf("corrected = %d", status)
	}
}
