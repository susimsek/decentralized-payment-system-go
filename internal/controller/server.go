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
	"strings"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humafiber"
	"github.com/ethereum/go-ethereum/rpc"
	fiberotel "github.com/gofiber/contrib/v3/otel"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/healthcheck"
	"github.com/gofiber/fiber/v3/middleware/keyauth"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/admin"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/message"
	"github.com/susimsek/decentralized-payment-system-go/internal/repository"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

const (
	retryAfterHeader   = "Retry-After"
	invalidUUIDMessage = "must be a valid UUID"
)

type authFailureKey struct{}

type DependencyProbe func(context.Context) error

type Authenticator interface {
	Authenticate(context.Context, string) (tenancy.Principal, error)
}

type KeyManager interface {
	ListKeys(context.Context, int, *uuid.UUID, *uuid.UUID) (tenancy.KeyPage, error)
	GetKey(context.Context, uuid.UUID) (tenancy.KeyView, error)
	CreateKey(context.Context, tenancy.KeyKind, string, []string) (tenancy.KeyView, error)
	RollKey(context.Context, uuid.UUID, int64) (tenancy.KeyView, error)
	RevokeKey(context.Context, uuid.UUID) error
}

type OperatorVerifier interface {
	Verify(context.Context, *http.Request) error
}

type SharedAccountLimiter interface {
	AllowAccount(context.Context, tenancy.Scope, int, int) (bool, error)
}

type SharedAuthLimiter interface {
	ReserveIP(context.Context, string, int) (uuid.UUID, bool, error)
	FinishIP(context.Context, string, int, uuid.UUID, bool) error
}
type OperatorManager interface {
	CreateAccount(context.Context, tenancy.AccountDetails) (entity.Account, []repository.IssuedKey, error)
	RecoverKey(context.Context, uuid.UUID, bool, string, string, bool) (repository.IssuedKey, error)
	SetLiveAccess(context.Context, uuid.UUID, bool, string) (entity.Account, *repository.IssuedKey, error)
}

type Server struct {
	payments             *service.Payments
	livePayments         *service.Payments
	treasuries           *service.Treasuries
	liveTreasuries       *service.Treasuries
	auth                 Authenticator
	keys                 KeyManager
	ready                DependencyProbe
	idempotency          *service.Idempotency
	operatorVerifier     OperatorVerifier
	operator             OperatorManager
	rateLimits           RateLimits
	sharedAccountLimiter SharedAccountLimiter
	sharedAuthLimiter    SharedAuthLimiter
}

func (s *Server) SetRateLimits(limits RateLimits) { s.rateLimits = limits }

func (s *Server) SetSharedAccountLimiter(limiter SharedAccountLimiter) {
	s.sharedAccountLimiter = limiter
}

func (s *Server) SetSharedAuthLimiter(limiter SharedAuthLimiter) { s.sharedAuthLimiter = limiter }

func (s *Server) SetKeyManager(keys KeyManager) { s.keys = keys }

func (s *Server) SetOperator(verifier OperatorVerifier, operator OperatorManager) {
	s.operatorVerifier, s.operator = verifier, operator
}

func isOperatorPath(path string) bool {
	return path == "/v1/admin" || strings.HasPrefix(path, "/v1/admin/")
}

// SetLivePayments enables live-mode payments with their independently configured chain.
func (s *Server) SetLivePayments(payments *service.Payments) { s.livePayments = payments }

func (s *Server) SetTreasuries(test, live *service.Treasuries) {
	s.treasuries, s.liveTreasuries = test, live
}

func NewServer(payments *service.Payments, auth Authenticator, ready DependencyProbe, managers ...*service.Idempotency) *Server {
	server := &Server{payments: payments, auth: auth, ready: ready, rateLimits: DefaultRateLimits()}

	if len(managers) != 0 {
		server.idempotency = managers[0]
	}
	return server
}

type PaymentInput struct {
	IdempotencyKey string `header:"Idempotency-Key" doc:"Optional request key; matching retries replay the first response for 24 hours."`
	Body           struct {
		PayerAddress     string `json:"payerAddress" minLength:"42" maxLength:"42" pattern:"^0x[0-9a-fA-F]{40}$" example:"0x1111111111111111111111111111111111111111" doc:"Expected sender address for the native-asset transfer."`
		RecipientAddress string `json:"recipientAddress" minLength:"42" maxLength:"42" pattern:"^0x[0-9a-fA-F]{40}$" example:"0x2222222222222222222222222222222222222222" doc:"Active treasury address for the selected account, mode, and network."`
		AmountWei        string `json:"amountWei" minLength:"1" maxLength:"78" pattern:"^[1-9][0-9]*$" example:"1000000000000000000" doc:"Canonical decimal wei from 1 through 115792089237316195423570985008687907853269984665640564039457584007913129639935 (uint256 maximum)."`
	}
}

type PaymentIDInput struct {
	ID string `path:"id" format:"uuid"`
}

type SubmitInput struct {
	ID             string `path:"id" format:"uuid"`
	IdempotencyKey string `header:"Idempotency-Key" doc:"Optional request key; matching retries replay the first response for 24 hours."`
	Body           struct {
		TransactionHash string `json:"transactionHash" minLength:"66" maxLength:"66" pattern:"^0x[0-9a-fA-F]{64}$" example:"0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	}
}

type DiscoveryHintInput struct {
	ID   string `path:"id" format:"uuid"`
	Body struct {
		TransactionHash string `json:"transactionHash" minLength:"66" maxLength:"66" pattern:"^0x[0-9a-fA-F]{64}$"`
	}
}

type DiscoveryHintOutput struct {
	Body struct {
		Object          string `json:"object" example:"transaction_submission"`
		Status          string `json:"status" example:"received"`
		TransactionHash string `json:"transactionHash"`
	}
}

type PaymentOutput struct {
	Location string `header:"Location"`
	Body     PaymentResponse
}

type PaymentResponse struct {
	ID                         uuid.UUID `json:"id" format:"uuid" doc:"Unique identifier of the payment intent."`
	ChainID                    uint64    `json:"chainId" example:"31337" doc:"EVM chain identifier for this payment."`
	PayerAddress               string    `json:"payerAddress" example:"0x1111111111111111111111111111111111111111" doc:"Expected sender address for the transfer."`
	RecipientAddress           string    `json:"recipientAddress" example:"0x2222222222222222222222222222222222222222" doc:"Treasury address associated with the payment."`
	DepositAddress             *string   `json:"depositAddress,omitempty" doc:"When discovery is enabled, send the native transfer to this isolated address, not recipientAddress."`
	DepositFactory             *string   `json:"depositFactory,omitempty" doc:"Forwarder factory used for this payment; required for an external flush."`
	DepositSalt                *string   `json:"depositSalt,omitempty" doc:"Public bytes32 salt for the forwarder and external flush."`
	AmountWei                  string    `json:"amountWei" example:"1000000000000000000" doc:"Expected transfer amount as a decimal string in wei."`
	Status                     string    `json:"status" enum:"pending,submitted,confirmed,failed,reorged,expired" doc:"Payment lifecycle status. A confirmed discovery payment is finalized at its deposit address; forwarding to the treasury is separate. Reorged indicates a finalized replacement that did not pay the intent."`
	Finalized                  bool      `json:"finalized" example:"false" doc:"True when both providers verified the receipt at an agreed finalized checkpoint; it does not indicate that a forwarder has been flushed to the treasury. For reorged payments this refers to the replacement transaction."`
	TransactionHash            *string   `json:"transactionHash,omitempty" doc:"Attached transaction hash, when available."`
	ReplacementTransactionHash *string   `json:"replacementTransactionHash,omitempty" doc:"The current suggested replacement; it may be unverified while the payment is submitted."`
	ExpiresAt                  time.Time `json:"expiresAt" format:"date-time" doc:"Payment deadline; discovered transfers qualify if included in the configured payment window."`
	CreatedAt                  time.Time `json:"createdAt" format:"date-time" doc:"UTC time at which the payment was created."`
	UpdatedAt                  time.Time `json:"updatedAt" format:"date-time" doc:"UTC time at which the payment was last updated."`
}

func (s *Server) requireOperator(c fiber.Ctx) error {
	if !isOperatorPath(c.Path()) {
		return c.Next()
	}
	if s.operatorVerifier == nil || s.operator == nil {
		return writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
	}
	req, err := http.NewRequestWithContext(c.Context(), c.Method(), "https://internal.invalid"+c.OriginalURL(), bytes.NewReader(c.Body()))
	if err != nil {
		return writeProblem(c, signatureProblem(admin.ErrInvalidSignature))
	}
	for k, v := range c.Request().Header.All() {
		req.Header.Add(string(k), string(v))
	}
	err = s.operatorVerifier.Verify(c.Context(), req)
	if errors.Is(err, admin.ErrInvalidSignature) || errors.Is(err, admin.ErrReplayed) {
		return writeProblem(c, signatureProblem(err))
	}
	if err != nil {
		diagnostic.Log(c.Context(), slog.Default(), "operator authentication failed", diagnostic.Wrap("postgresql", "verify operator replay", err))
		return writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
	}
	if s.idempotency == nil && len(c.Request().Header.PeekAll(idempotencyHeader)) != 0 {
		return writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
	}
	return c.Next()
}

func finishAuthAdmission(c fiber.Ctx, failed bool) {
	if admission, ok := c.Locals(authFailureKey{}).(*authAdmission); ok {
		admission.finish(c.Context(), failed)
	}
}

func (s *Server) validateMerchantKey(c fiber.Ctx, provided string) (bool, error) {
	if s.auth == nil {
		return false, errors.New("authentication unavailable")
	}
	principal, err := s.auth.Authenticate(c.Context(), provided)
	if errors.Is(err, tenancy.ErrInvalidCredential) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c.SetContext(tenancy.WithPrincipal(c.Context(), principal))
	finishAuthAdmission(c, false)
	return true, nil
}

func (s *Server) merchantAuthError(c fiber.Ctx, err error) error {
	code := "API_KEY_INVALID"
	switch {
	case errors.Is(err, tenancy.ErrExpiredCredential):
		code = "API_KEY_EXPIRED"
	case errors.Is(err, keyauth.ErrMissingOrMalformedAPIKey):
		parts := strings.Fields(c.Get(fiber.HeaderAuthorization))
		if len(parts) < 2 || !strings.EqualFold(parts[0], "Bearer") {
			code = "API_KEY_MISSING"
		}
	case errors.Is(err, tenancy.ErrLiveModeDisabled):
		finishAuthAdmission(c, false)
		problem := newProblem(http.StatusForbidden, "")
		problem.Code = "TESTMODE_CHARGES_ONLY"
		return writeProblem(c, problem)
	case errors.Is(err, tenancy.ErrAuthenticationOverloaded):
		finishAuthAdmission(c, false)
		c.Set(retryAfterHeader, "1")
		return writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
	case err != nil:
		finishAuthAdmission(c, false)
		diagnostic.Log(c.Context(), slog.Default(), "authentication failed", diagnostic.Wrap("postgresql", "authenticate API key", err))
		return writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
	}
	finishAuthAdmission(c, c.Context().Err() == nil)
	problem := newProblem(http.StatusUnauthorized, "")
	problem.Code = code
	return writeProblem(c, problem)
}

func (s *Server) merchantAdmission(limits *rateLimiter, merchantAuth fiber.Handler) fiber.Handler {
	return func(c fiber.Ctx) error {
		if isOperatorPath(c.Path()) {
			return c.Next()
		}
		ip := sourceIPBucket(c.IP())
		reservation, retry := limits.reserveIP(ip)
		if retry > 0 {
			return writeRateLimit(c, retry)
		}
		admission := &authAdmission{limiter: limits, reservation: reservation}
		if s.sharedAuthLimiter != nil {
			ctx, cancel := context.WithTimeout(c.Context(), time.Second)
			reservationID, allowed, err := s.sharedAuthLimiter.ReserveIP(ctx, ip, s.rateLimits.AuthFailuresPerMinute)
			cancel()
			if err != nil {
				admission.finish(c.Context(), false)
				diagnostic.Log(c.Context(), slog.Default(), "shared authentication limiter unavailable", diagnostic.Wrap("postgresql", "reserve authentication slot", err))
				c.Set(retryAfterHeader, "1")
				return writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
			}
			if !allowed {
				admission.finish(c.Context(), false)
				return writeRateLimit(c, 1)
			}
			if reservationID != uuid.Nil {
				admission.shared, admission.ip, admission.reservationID = s.sharedAuthLimiter, ip, reservationID
			}
		}
		c.Locals(authFailureKey{}, admission)
		defer admission.finish(c.Context(), false)
		return merchantAuth(c)
	}
}

func requestPermission(c fiber.Ctx) string {
	path, method := c.Path(), c.Method()
	var resource string
	switch {
	case path == "/v1/payments" || strings.HasPrefix(path, "/v1/payments/"):
		resource = "payments"
	case path == "/v1/api_keys" || strings.HasPrefix(path, "/v1/api_keys/"):
		resource = "api_keys"
	case path == "/v1/treasuries" || strings.HasPrefix(path, "/v1/treasuries/"):
		resource = "treasury"
	default:
		return ""
	}
	switch method {
	case http.MethodGet:
		return resource + ".read"
	case http.MethodPost:
		return resource + ".write"
	case http.MethodDelete:
		if resource == "api_keys" {
			return resource + ".write"
		}
	}
	return ""
}

func (s *Server) merchantAuthorization(limits *rateLimiter) fiber.Handler {
	return func(c fiber.Ctx) error {
		if isOperatorPath(c.Path()) {
			return c.Next()
		}
		principal, err := tenancy.FromContext(c.Context())
		if err != nil {
			return writeProblem(c, newProblem(http.StatusUnauthorized, ""))
		}
		if retry := limits.allowAccount(principal.Scope); retry > 0 {
			return writeRateLimit(c, retry)
		}
		if allowed, err := s.checkSharedAccountLimit(c, principal.Scope); !allowed {
			return err
		}
		if c.Endpoint() == nil {
			return writeProblem(c, newProblem(http.StatusNotFound, ""))
		}
		permission := requestPermission(c)
		if permission == "" || !principal.Allows(permission) {
			problem := newProblem(http.StatusForbidden, "")
			problem.Code = "PERMISSION_DENIED"
			return writeProblem(c, problem)
		}
		return c.Next()
	}
}

func (s *Server) checkSharedAccountLimit(c fiber.Ctx, scope tenancy.Scope) (bool, error) {
	if s.sharedAccountLimiter == nil {
		return true, nil
	}
	limit := s.rateLimits.TestPerSecond
	if scope.LiveMode {
		limit = s.rateLimits.LivePerSecond
	}
	ctx, cancel := context.WithTimeout(c.Context(), time.Second)
	allowed, err := s.sharedAccountLimiter.AllowAccount(ctx, scope, limit, s.rateLimits.TestGlobalPerSecond)
	cancel()
	if err != nil {
		diagnostic.Log(c.Context(), slog.Default(), "shared rate limiter unavailable", diagnostic.Wrap("postgresql", "check shared rate limit", err))
		c.Set(retryAfterHeader, "1")
		return false, writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
	}
	if !allowed {
		return false, writeRateLimit(c, 1)
	}
	return true, nil
}

func (s *Server) Handler() *fiber.App {
	huma.ValidateStrictCasing = true
	limits := newRateLimiter(s.rateLimits)
	app := fiber.New(fiber.Config{
		AppName: "Decentralized Payment API", CaseSensitive: true,
		ErrorHandler: func(c fiber.Ctx, err error) error {
			status := http.StatusInternalServerError
			if fiberError, ok := errors.AsType[*fiber.Error](err); ok {
				status = fiberError.Code
			}
			return writeProblem(c, newProblem(status, ""))
		},
	})
	app.Use(fiberotel.New())
	app.Use(func(c fiber.Ctx) error {
		c.Request().Header.Del("Request-Id")
		return c.Next()
	})
	app.Use(requestid.New(requestid.Config{Header: "Request-Id", Generator: func() string { return "req_" + uuid.NewString() }}))
	app.Use(func(c fiber.Ctx) error {
		id := requestid.FromContext(c)
		ctx := diagnostic.WithRequestID(c.Context(), id)
		trace.SpanFromContext(ctx).SetAttributes(attribute.String("request.id", id))
		c.SetContext(ctx)
		return c.Next()
	})
	app.Use(func(c fiber.Ctx) error {
		err := c.Next()
		if c.Response().StatusCode() == http.StatusServiceUnavailable && c.GetRespHeader(retryAfterHeader) == "" {
			c.Set(retryAfterHeader, "1")
		}
		return err
	})
	app.Use("/docs", enhanceReference)
	app.Get(healthcheck.LivenessEndpoint, healthcheck.New())
	app.Get(healthcheck.ReadinessEndpoint, healthcheck.New(healthcheck.Config{
		Probe: func(c fiber.Ctx) bool {
			ctx, cancel := context.WithTimeout(c.Context(), 2*time.Second)
			defer cancel()
			return s.ready(ctx) == nil
		},
	}))
	app.Use("/v1", func(c fiber.Ctx) error {
		c.Set("Cache-Control", "no-store")
		return c.Next()
	})
	app.Use("/v1", requestAdmission(256))
	app.Use("/v1/admin", s.requireOperator)
	merchantAuth := keyauth.New(keyauth.Config{
		Next:         func(c fiber.Ctx) bool { return isOperatorPath(c.Path()) },
		Validator:    s.validateMerchantKey,
		ErrorHandler: s.merchantAuthError,
	})
	app.Use("/v1", s.merchantAdmission(limits, merchantAuth))
	app.Use("/v1", s.merchantAuthorization(limits))
	if s.idempotency != nil {
		app.Use("/v1", s.idempotencyMiddleware)
	}
	config := huma.DefaultConfig("Decentralized Payment API", "0.1.0")
	config.Servers = []*huma.Server{{URL: "/"}}
	config.DocsRenderer = huma.DocsRendererScalar
	config.DocsRendererConfig = map[string]any{
		"layout":             "modern",
		"customCss":          referenceStyles,
		"defaultHttpClient":  map[string]string{"targetKey": "shell", "clientKey": "curl"},
		"hideClientButton":   true,
		"persistAuth":        false,
		"telemetry":          false,
		"showDeveloperTools": "never",
	}
	config.AllowAdditionalPropertiesByDefault = true
	config.CreateHooks = nil
	config.Components.Responses = map[string]*huma.Response{
		"Problem": {
			Description: "API error.",
			Content: map[string]*huma.MediaType{
				"application/problem+json": {Schema: &huma.Schema{Ref: "#/components/schemas/Problem"}},
			},
		},
	}
	addRequestIDHeader(config.Components.Responses["Problem"])
	config.Components.Parameters = map[string]*huma.Param{
		"AcceptLanguage": {
			Name: "Accept-Language", In: "header", Description: "Error message language; defaults to English.",
			Schema: &huma.Schema{Type: "string"}, Example: "en",
		},
	}
	config.OnAddOperation = append(config.OnAddOperation, customizeOperation)
	config.Info.Description = referenceIntroduction
	config.Tags = []*huma.Tag{
		{Name: "Payments", Description: "Payment intents, transaction submission, and deposits."},
		{Name: "Treasuries", Description: "Treasury ownership and account destinations."},
		{Name: "API keys", Description: "Account-scoped API key management."},
		{Name: "Operator", Description: "Signed operator account administration."},
	}
	config.Transformers = append(config.Transformers, func(ctx huma.Context, _ string, value any) (any, error) {
		if problem, ok := value.(*Problem); ok {
			localizeProblem(problem, humafiber.Unwrap(ctx))
		}
		return value, nil
	})
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearerAuth":        {Type: "http", Scheme: "bearer", Description: "Account-scoped API key."},
		"operatorSignature": {Type: "apiKey", In: "header", Name: "Signature", Description: "RFC 9421 Ed25519 operator signature; Signature-Input and Content-Digest are also required."},
	}
	api := humafiber.New(app, config)

	huma.Register(api, huma.Operation{
		OperationID: "createPayment", Method: http.MethodPost, Path: "/v1/payments",
		Summary: "Create a payment intent", Tags: []string{"Payments"},
		Description:   "Creates a native-asset payment intent. When discovery is configured, depositAddress is the isolated transfer destination; recipientAddress is the merchant treasury. A finalized deposit requires a separate external forwarder flush to reach that treasury. Amount is expressed in the asset's smallest unit. An unconfigured treasury returns TREASURY_NOT_SET; a recipient that differs from the active treasury returns TREASURY_DESTINATION_MISMATCH. A frozen chain returns CHAIN_FROZEN. An optional Idempotency-Key replays executed responses, including business errors, for 24 hours; malformed or invalid input, rate limits, and temporary unavailability are not stored. A different request with the same key returns 400 with IDEMPOTENCY_KEY_REUSED and an in-progress request returns 409.",
		DefaultStatus: http.StatusCreated, Security: []map[string][]string{{"bearerAuth": {}}},
		Errors: []int{http.StatusBadRequest, http.StatusConflict, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
	}, s.create)
	huma.Register(api, huma.Operation{
		OperationID: "submitPaymentTransaction", Method: http.MethodPost, Path: "/v1/payments/{id}/transaction",
		Summary: "Submit a signed transaction hash", Tags: []string{"Payments"},
		Description: "For a direct payment, verifies and associates a client-signed transaction hash. Discovery payments use the separate transaction hint operation. Submission after expiresAt returns 400 PAYMENT_EXPIRED, even if broadcast occurred earlier. An incompatible state returns PAYMENT_UNEXPECTED_STATE; a transaction attached elsewhere returns TRANSACTION_ALREADY_USED. A transaction not yet visible returns TRANSACTION_NOT_FOUND. An optional Idempotency-Key replays executed responses for 24 hours; a different request with the same key returns 400 IDEMPOTENCY_KEY_REUSED and an in-progress request returns 409. A frozen chain returns 400 CHAIN_FROZEN.",
		Security:    []map[string][]string{{"bearerAuth": {}}},
		Errors:      []int{http.StatusBadRequest, http.StatusConflict, http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
	}, s.submit)
	huma.Register(api, huma.Operation{
		OperationID: "submitDiscoveryHint", Method: http.MethodPost, Path: "/v1/payments/{id}/transactions",
		Summary: "Submit a transaction hint", Tags: []string{"Payments"},
		Description:   "Accepts an untrusted discovery hint without disclosing a payment result. The hint prioritizes scanning for up to five minutes; it never skips blocks or confirms a payment. Idempotency-Key is ignored for this operation. Poll the payment for its status.",
		DefaultStatus: http.StatusAccepted, Security: []map[string][]string{{"bearerAuth": {}}},
		Errors: []int{http.StatusBadRequest, http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
	}, s.submitDiscoveryHint)
	huma.Register(api, huma.Operation{
		OperationID: "getPayment", Method: http.MethodGet, Path: "/v1/payments/{id}",
		Summary: "Get a payment", Tags: []string{"Payments"},
		Description: "Returns the latest persisted payment status. Confirmation updates are made by the chain reconciler.",
		Security:    []map[string][]string{{"bearerAuth": {}}},
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable},
	}, s.get)
	huma.Register(api, huma.Operation{
		OperationID: "suggestPaymentReplacement", Method: http.MethodPost, Path: "/v1/payments/{id}/replacement",
		Summary: "Suggest a replacement transaction", Tags: []string{"Payments"},
		Description: "Records one candidate for asynchronous verification. Payment status changes only after both providers independently verify the same sender, nonce, canonical receipt and finality. A matching successful replacement confirms the payment; a different or failed replacement marks it reorged.",
		Security:    []map[string][]string{{"bearerAuth": {}}},
		Errors:      []int{http.StatusBadRequest, http.StatusConflict, http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
	}, s.suggestReplacement)
	s.registerKeyOperations(api)
	s.registerDepositOperations(api)
	s.registerOperatorOperations(api)
	s.registerTreasuryOperations(api)
	return app
}

func (s *Server) create(ctx context.Context, input *PaymentInput) (*PaymentOutput, error) {
	payments, err := s.paymentsFor(ctx)
	if err != nil {
		return nil, err
	}
	key := input.IdempotencyKey
	if claim := idempotency.FromContext(ctx); claim != nil {
		key = claim.Owner.String()
	} else if key == "" {
		key = uuid.NewString()
	}
	payment, err := payments.Create(ctx, service.CreatePayment{
		IdempotencyKey: key, Payer: input.Body.PayerAddress,
		Recipient: input.Body.RecipientAddress, AmountWei: input.Body.AmountWei,
	})
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return output(payment, "/v1/payments/"+payment.ID.String()), nil
}

func (s *Server) submit(ctx context.Context, input *SubmitInput) (*PaymentOutput, error) {
	payments, err := s.paymentsFor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, mapError(ctx, &service.FieldError{Field: "id", Message: invalidUUIDMessage})
	}
	payment, err := payments.Submit(ctx, id, input.Body.TransactionHash)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return output(payment, ""), nil
}

func (s *Server) submitDiscoveryHint(ctx context.Context, input *DiscoveryHintInput) (*DiscoveryHintOutput, error) {
	payments, err := s.paymentsFor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, mapError(ctx, &service.FieldError{Field: "id", Message: invalidUUIDMessage})
	}
	if err := payments.SubmitDiscoveryHint(ctx, id, input.Body.TransactionHash); err != nil {
		return nil, mapError(ctx, err)
	}
	result := &DiscoveryHintOutput{}
	result.Body.Object, result.Body.Status, result.Body.TransactionHash = "transaction_submission", "received", strings.ToLower(input.Body.TransactionHash)
	return result, nil
}

func (s *Server) get(ctx context.Context, input *PaymentIDInput) (*PaymentOutput, error) {
	payments, err := s.paymentsFor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, mapError(ctx, &service.FieldError{Field: "id", Message: invalidUUIDMessage})
	}
	payment, err := payments.Get(ctx, id)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return output(payment, ""), nil
}

func (s *Server) suggestReplacement(ctx context.Context, input *SubmitInput) (*PaymentOutput, error) {
	payments, err := s.paymentsFor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, mapError(ctx, &service.FieldError{Field: "id", Message: invalidUUIDMessage})
	}
	payment, err := payments.SuggestReplacement(ctx, id, input.Body.TransactionHash)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return output(payment, ""), nil
}

func (s *Server) paymentsFor(ctx context.Context) (*service.Payments, error) {
	principal, err := tenancy.FromContext(ctx)
	if err != nil {
		return nil, huma.Error401Unauthorized("")
	}
	payments := s.payments
	if principal.Scope.LiveMode {
		payments = s.livePayments
	}
	if payments == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	return payments, nil
}

func output(payment entity.Payment, location string) *PaymentOutput {
	status := payment.Status
	if !payment.FinalityVerified && (status == entity.PaymentConfirmed || status == entity.PaymentFailed) {
		status = entity.PaymentSubmitted
	}
	return &PaymentOutput{Location: location, Body: PaymentResponse{
		ID: payment.ID, ChainID: payment.ChainID, PayerAddress: payment.PayerAddress,
		RecipientAddress: payment.RecipientAddress, DepositAddress: payment.DepositAddress, DepositFactory: payment.DepositFactory, DepositSalt: payment.DepositSalt, AmountWei: payment.AmountWei,
		Status: status, Finalized: payment.FinalityVerified, TransactionHash: payment.TransactionHash, ReplacementTransactionHash: payment.ReplacementHash,
		ExpiresAt: payment.ExpiresAt.UTC(), CreatedAt: payment.CreatedAt.UTC(), UpdatedAt: payment.UpdatedAt.UTC(),
	}}
}

func mapError(ctx context.Context, err error) error {
	if errors.Is(err, checkpoint.ErrFrozen) {
		problem := newProblem(http.StatusBadRequest, "")
		problem.Code = "CHAIN_FROZEN"
		return problem
	}
	if problem := treasuryBadRequest(err); problem != nil {
		return problem
	}
	switch {
	case errors.Is(err, service.ErrNotFound):
		return huma.Error404NotFound("")
	case errors.Is(err, idempotency.ErrOwnershipLost):
		problem := newProblem(http.StatusConflict, "")
		problem.Code = "IDEMPOTENCY_KEY_IN_USE"
		return problem
	case errors.Is(err, service.ErrConflict):
		problem := newProblem(http.StatusBadRequest, "")
		switch {
		case errors.Is(err, service.ErrIdempotencyKeyReused):
			problem.Code = "IDEMPOTENCY_KEY_REUSED"
		case errors.Is(err, service.ErrPaymentUnexpectedState):
			problem.Code = "PAYMENT_UNEXPECTED_STATE"
		case errors.Is(err, service.ErrPaymentExpired):
			problem.Code = "PAYMENT_EXPIRED"
		case errors.Is(err, service.ErrTransactionNotFound):
			problem.Code = "TRANSACTION_NOT_FOUND"
		case errors.Is(err, service.ErrTransactionAlreadyUsed):
			problem.Code = "TRANSACTION_ALREADY_USED"
		}
		return problem
	case errors.Is(err, service.ErrInvalid):
		if fieldError, ok := errors.AsType[*service.FieldError](err); ok {
			problem := newProblem(http.StatusUnprocessableEntity, "")
			code := fieldError.Code
			if code == "" {
				code = "INVALID_VALUE"
			}
			messageKey := validationMessageKey(code, fieldError.Field)
			problem.Violations = []Violation{{
				Field: fieldError.Field, Code: code, Message: message.Text("en", messageKey), messageKey: messageKey,
			}}
			return problem
		}
		return huma.Error422UnprocessableEntity("")
	default:
		diagnostic.Log(ctx, slog.Default(), "payment request failed", err)
		status := dependencyStatus(ctx, err)
		problem := newProblem(status, "")
		var dependency *diagnostic.Error
		if status == http.StatusServiceUnavailable && errors.As(err, &dependency) && dependency.Dependency == "evm_rpc" {
			problem.Code = "CHAIN_UNAVAILABLE"
		}
		return problem
	}
}

func dependencyStatus(ctx context.Context, err error) int {
	var dependency *diagnostic.Error
	if ctx.Err() != nil || !errors.As(err, &dependency) {
		return http.StatusInternalServerError
	}
	var networkError net.Error
	timedOut := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout())
	if dependency.Dependency == "evm_rpc" && (timedOut || evmTransportUnavailable(err)) {
		return http.StatusServiceUnavailable
	}
	if dependency.Dependency == "evm_rpc" && (errors.Is(err, chain.ErrProviderDisagreement) || errors.Is(err, checkpoint.ErrFrozen)) {
		return http.StatusServiceUnavailable
	}
	if dependency.Dependency == "postgresql" && postgresUnavailable(err, timedOut) {
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// Treat only identifiable transport failures as temporary; unknown provider
// errors remain internal errors, and caller cancellation is handled above.
func evmTransportUnavailable(err error) bool {
	if providerHTTP, ok := errors.AsType[rpc.HTTPError](err); ok {
		switch providerHTTP.StatusCode {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	for _, cause := range []error{syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE, syscall.ENETUNREACH, syscall.EHOSTUNREACH} {
		if errors.Is(err, cause) {
			return true
		}
	}
	var dns *net.DNSError
	return errors.As(err, &dns) && dns.IsTemporary
}

func postgresUnavailable(err error, timedOut bool) bool {
	var operationError *net.OpError
	if timedOut || errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &operationError) {
		return true
	}
	var sqlError interface{ SQLState() string }
	if !errors.As(err, &sqlError) {
		return false
	}
	state := sqlError.SQLState()
	return strings.HasPrefix(state, "08") || state == "57P01" || state == "57P02" || state == "57P03" || state == "53300" || state == "55P03" || state == "40P01" || state == "40001"
}

func writeProblem(ctx fiber.Ctx, problem *Problem) error {
	localizeProblem(problem, ctx)
	body, err := json.Marshal(problem)
	if err != nil {
		return ctx.SendStatus(http.StatusInternalServerError)
	}
	ctx.Set(fiber.HeaderContentType, "application/problem+json")
	return ctx.Status(problem.Status).Send(body)
}
