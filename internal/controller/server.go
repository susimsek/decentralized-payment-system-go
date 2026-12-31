package controller

import (
	"context"
	"crypto/subtle"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humafiber"
	fiberotel "github.com/gofiber/contrib/v3/otel"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/healthcheck"
	"github.com/gofiber/fiber/v3/middleware/keyauth"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/message"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type DependencyProbe func(context.Context) error

type Server struct {
	payments    *service.Payments
	apiKey      string
	ready       DependencyProbe
	idempotency *service.Idempotency
}

func NewServer(payments *service.Payments, apiKey string, ready DependencyProbe, managers ...*service.Idempotency) *Server {
	server := &Server{payments: payments, apiKey: apiKey, ready: ready}
	if len(managers) != 0 {
		server.idempotency = managers[0]
	}
	return server
}

type PaymentInput struct {
	IdempotencyKey string `header:"Idempotency-Key" doc:"Optional request key; matching retries replay the first response for 24 hours."`
	Body           struct {
		PayerAddress     string `json:"payerAddress" minLength:"42" maxLength:"42" pattern:"^0x[0-9a-fA-F]{40}$" example:"0x1111111111111111111111111111111111111111"`
		RecipientAddress string `json:"recipientAddress" minLength:"42" maxLength:"42" pattern:"^0x[0-9a-fA-F]{40}$" example:"0x2222222222222222222222222222222222222222"`
		AmountWei        string `json:"amountWei" minLength:"1" maxLength:"78" pattern:"^[1-9][0-9]{0,77}$" example:"1000000000000000000"`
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

type PaymentOutput struct {
	Location string `header:"Location"`
	Body     PaymentResponse
}

type PaymentResponse struct {
	ID               uuid.UUID `json:"id" format:"uuid"`
	ChainID          uint64    `json:"chainId"`
	PayerAddress     string    `json:"payerAddress"`
	RecipientAddress string    `json:"recipientAddress"`
	AmountWei        string    `json:"amountWei"`
	Status           string    `json:"status" enum:"pending,submitted,confirmed,failed,reorged"`
	Finalized        bool      `json:"finalized" doc:"True when both configured providers verified the receipt at an agreed finalized checkpoint."`
	TransactionHash  *string   `json:"transactionHash,omitempty"`
	CreatedAt        time.Time `json:"createdAt" format:"date-time"`
	UpdatedAt        time.Time `json:"updatedAt" format:"date-time"`
}

func (s *Server) Handler() *fiber.App {
	huma.ValidateStrictCasing = true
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
	app.Get(healthcheck.LivenessEndpoint, healthcheck.New())
	app.Get(healthcheck.ReadinessEndpoint, healthcheck.New(healthcheck.Config{
		Probe: func(c fiber.Ctx) bool {
			ctx, cancel := context.WithTimeout(c.Context(), 2*time.Second)
			defer cancel()
			return s.ready(ctx) == nil
		},
	}))
	app.Use("/v1", keyauth.New(keyauth.Config{
		Validator: func(_ fiber.Ctx, provided string) (bool, error) {
			return len(provided) == len(s.apiKey) && subtle.ConstantTimeCompare([]byte(provided), []byte(s.apiKey)) == 1, nil
		},
		ErrorHandler: func(c fiber.Ctx, _ error) error {
			return writeProblem(c, newProblem(http.StatusUnauthorized, ""))
		},
	}))
	if s.idempotency != nil {
		app.Use("/v1", s.idempotencyMiddleware)
	}
	config := huma.DefaultConfig("Decentralized Payment API", "0.1.0")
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
	config.Info.Description = "Creates and tracks non-custodial native-asset payments on one configured EVM network."
	config.Tags = []*huma.Tag{{Name: "Payments", Description: "Payment intent and transaction lifecycle."}}
	config.Transformers = append(config.Transformers, func(ctx huma.Context, _ string, value any) (any, error) {
		if problem, ok := value.(*Problem); ok {
			localizeProblem(problem, humafiber.Unwrap(ctx))
		}
		return value, nil
	})
	config.Components.SecuritySchemes = map[string]*huma.SecurityScheme{
		"bearerAuth": {Type: "http", Scheme: "bearer", Description: "Shared service API key."},
	}
	api := humafiber.New(app, config)

	huma.Register(api, huma.Operation{
		OperationID: "createPayment", Method: http.MethodPost, Path: "/v1/payments",
		Summary: "Create a payment intent", Tags: []string{"Payments"},
		Description:   "Creates a native-asset payment intent. Amount is expressed in the asset's smallest unit. An optional Idempotency-Key replays the first response for 24 hours; a different request with the same key returns 400 and an in-progress request returns 409.",
		DefaultStatus: http.StatusCreated, Security: []map[string][]string{{"bearerAuth": {}}},
		Errors: []int{http.StatusBadRequest, http.StatusConflict, http.StatusUnauthorized, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
	}, s.create)
	huma.Register(api, huma.Operation{
		OperationID: "submitPaymentTransaction", Method: http.MethodPost, Path: "/v1/payments/{id}/transaction",
		Summary: "Submit a signed transaction hash", Tags: []string{"Payments"},
		Description: "Associates a client-signed transaction hash after verifying chain, sender, recipient, and amount. An optional Idempotency-Key replays the first response for 24 hours; a different request with the same key returns 400 and an in-progress request returns 409.",
		Security:    []map[string][]string{{"bearerAuth": {}}},
		Errors:      []int{http.StatusBadRequest, http.StatusConflict, http.StatusNotFound, http.StatusUnauthorized, http.StatusUnprocessableEntity, http.StatusServiceUnavailable, http.StatusGatewayTimeout},
	}, s.submit)
	huma.Register(api, huma.Operation{
		OperationID: "getPayment", Method: http.MethodGet, Path: "/v1/payments/{id}",
		Summary: "Get a payment", Tags: []string{"Payments"},
		Description: "Returns the latest persisted payment status. Confirmation updates are made by the chain reconciler.",
		Security:    []map[string][]string{{"bearerAuth": {}}},
		Errors:      []int{http.StatusBadRequest, http.StatusNotFound, http.StatusUnauthorized, http.StatusServiceUnavailable},
	}, s.get)
	return app
}

func (s *Server) create(ctx context.Context, input *PaymentInput) (*PaymentOutput, error) {
	key := input.IdempotencyKey
	if claim := idempotency.FromContext(ctx); claim != nil {
		key = claim.Owner.String()
	} else if key == "" {
		key = uuid.NewString()
	}
	payment, err := s.payments.Create(ctx, service.CreatePayment{
		IdempotencyKey: key, Payer: input.Body.PayerAddress,
		Recipient: input.Body.RecipientAddress, AmountWei: input.Body.AmountWei,
	})
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return output(payment, "/v1/payments/"+payment.ID.String()), nil
}

func (s *Server) submit(ctx context.Context, input *SubmitInput) (*PaymentOutput, error) {
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, mapError(ctx, &service.FieldError{Field: "id", Message: "must be a valid UUID"})
	}
	payment, err := s.payments.Submit(ctx, id, input.Body.TransactionHash)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return output(payment, ""), nil
}

func (s *Server) get(ctx context.Context, input *PaymentIDInput) (*PaymentOutput, error) {
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, mapError(ctx, &service.FieldError{Field: "id", Message: "must be a valid UUID"})
	}
	payment, err := s.payments.Get(ctx, id)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	return output(payment, ""), nil
}

func output(payment entity.Payment, location string) *PaymentOutput {
	status := payment.Status
	if !payment.FinalityVerified && (status == entity.PaymentConfirmed || status == entity.PaymentFailed) {
		status = entity.PaymentSubmitted
	}
	return &PaymentOutput{Location: location, Body: PaymentResponse{
		ID: payment.ID, ChainID: payment.ChainID, PayerAddress: payment.PayerAddress,
		RecipientAddress: payment.RecipientAddress, AmountWei: payment.AmountWei,
		Status: status, Finalized: payment.FinalityVerified, TransactionHash: payment.TransactionHash,
		CreatedAt: payment.CreatedAt.UTC(), UpdatedAt: payment.UpdatedAt.UTC(),
	}}
}

func mapError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, service.ErrNotFound):
		return huma.Error404NotFound("")
	case errors.Is(err, idempotency.ErrOwnershipLost):
		problem := newProblem(http.StatusConflict, "")
		problem.Code = "IDEMPOTENCY_KEY_IN_USE"
		return problem
	case errors.Is(err, service.ErrConflict):
		return huma.Error409Conflict("")
	case errors.Is(err, service.ErrInvalid):
		if fieldError, ok := errors.AsType[*service.FieldError](err); ok {
			problem := newProblem(http.StatusUnprocessableEntity, "")
			messageKey := validationMessageKey("INVALID_VALUE", fieldError.Field)
			problem.Violations = []Violation{{
				Field: fieldError.Field, Code: "INVALID_VALUE", Message: message.Text("en", messageKey), messageKey: messageKey,
			}}
			return problem
		}
		return huma.Error422UnprocessableEntity("")
	default:
		diagnostic.Log(ctx, slog.Default(), "payment request failed", err)
		status := dependencyStatus(ctx, err)
		return newProblem(status, "")
	}
}

func dependencyStatus(ctx context.Context, err error) int {
	var dependency *diagnostic.Error
	if ctx.Err() != nil || !errors.As(err, &dependency) {
		return http.StatusInternalServerError
	}
	var networkError net.Error
	timedOut := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout())
	if dependency.Dependency == "evm_rpc" && timedOut {
		return http.StatusGatewayTimeout
	}
	if dependency.Dependency == "evm_rpc" && (errors.Is(err, chain.ErrProviderDisagreement) || errors.Is(err, checkpoint.ErrFrozen)) {
		return http.StatusServiceUnavailable
	}
	if dependency.Dependency == "postgresql" && postgresUnavailable(err, timedOut) {
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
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
