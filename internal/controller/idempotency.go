package controller

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
)

const idempotencyHeader = "Idempotency-Key"

func parseIdempotencyKey(values [][]byte) (string, bool, error) {
	if len(values) == 0 {
		return "", false, nil
	}
	if len(values) != 1 {
		return "", false, errors.New("multiple idempotency keys")
	}
	key := strings.TrimSpace(string(values[0]))
	if strings.HasPrefix(key, `"`) {
		var err error
		key, err = unquoteIdempotencyKey(key)
		if err != nil {
			return "", false, err
		}
	}
	if len(key) == 0 || len(key) > 255 || strings.TrimSpace(key) == "" {
		return "", false, errors.New("invalid key length")
	}
	for _, b := range []byte(key) {
		if b < 0x20 || b > 0x7e {
			return "", false, errors.New("invalid key character")
		}
	}
	return key, true, nil
}

func unquoteIdempotencyKey(key string) (string, error) {
	if len(key) < 2 || key[len(key)-1] != '"' {
		return "", errors.New("invalid quoted key")
	}
	var builder strings.Builder
	for i := 1; i < len(key)-1; i++ {
		switch key[i] {
		case '\\':
			i++
			if i >= len(key)-1 || (key[i] != '\\' && key[i] != '"') {
				return "", errors.New("invalid key escape")
			}
		case '"':
			return "", errors.New("invalid key quote")
		}
		builder.WriteByte(key[i])
	}
	return builder.String(), nil
}

func (s *Server) idempotencyMiddleware(c fiber.Ctx) error {
	if c.Method() != http.MethodPost || c.Response().StatusCode() >= http.StatusBadRequest {
		return c.Next()
	}
	parts := strings.Split(strings.TrimSuffix(c.Path(), "/"), "/")
	if len(parts) == 5 && parts[1] == "v1" && parts[2] == "payments" && parts[4] == "transactions" {
		return c.Next()
	}
	key, present, err := parseIdempotencyKey(c.Request().Header.PeekAll(idempotencyHeader))
	if err != nil {
		return writeProblem(c, newProblem(http.StatusBadRequest, ""))
	}
	if !present {
		return c.Next()
	}
	body := append([]byte(nil), c.Request().Body()...)
	if len(body) > 1<<20 {
		return writeProblem(c, newProblem(http.StatusBadRequest, ""))
	}
	claim, handled, err := s.claimIdempotency(c, key, body)
	if err != nil || handled {
		return err
	}
	claim.Render = paymentResponseRenderer(c.Path())
	c.SetContext(idempotency.WithClaim(c.Context(), claim))
	nextErr := c.Next()
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(c.Context()), 5*time.Second)
	defer cancel()
	return s.finishIdempotency(c, cleanup, claim, body, nextErr)
}

func (s *Server) claimIdempotency(c fiber.Ctx, key string, body []byte) (*idempotency.Claim, bool, error) {
	var outcome idempotency.Outcome
	var claim *idempotency.Claim
	var saved *idempotency.Response
	var err error
	if isOperatorPath(c.Path()) {
		outcome, claim, saved, err = s.idempotency.AcquireOperator(c.Context(), key, c.Method(), c.OriginalURL(), body)
	} else {
		outcome, claim, saved, err = s.idempotency.Acquire(c.Context(), key, c.Method(), c.OriginalURL(), body)
	}
	if err != nil {
		var state interface{ SQLState() string }
		if errors.As(err, &state) && state.SQLState() == "55P03" {
			return nil, true, writeIdempotencyProblem(c, http.StatusConflict, "IDEMPOTENCY_KEY_IN_USE")
		}
		diagnostic.Log(c.Context(), slog.Default(), "idempotency claim failed", diagnostic.Wrap("postgresql", "claim idempotency key", err))
		return nil, true, writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
	}
	switch outcome {
	case idempotency.DifferentRequest:
		return nil, true, writeIdempotencyProblem(c, http.StatusBadRequest, "IDEMPOTENCY_KEY_REUSED")
	case idempotency.InUse:
		return nil, true, writeIdempotencyProblem(c, http.StatusConflict, "IDEMPOTENCY_KEY_IN_USE")
	case idempotency.Replay:
		if saved == nil {
			return nil, true, writeProblem(c, newProblem(http.StatusServiceUnavailable, ""))
		}
		return nil, true, writeIdempotencyResponse(c, *saved, true)
	}
	return claim, false, nil
}

func paymentResponseRenderer(path string) func(entity.Payment) (idempotency.Response, error) {
	create := strings.TrimRight(path, "/") == "/v1/payments"
	return func(payment entity.Payment) (idempotency.Response, error) {
		location := ""
		status := http.StatusOK
		if create {
			status, location = http.StatusCreated, "/v1/payments/"+payment.ID.String()
		}
		body, err := json.Marshal(output(payment, location).Body)
		return idempotency.Response{Status: status, Body: body, Location: location, ContentType: "application/json"}, err
	}
}

func (s *Server) finishIdempotency(c fiber.Ctx, cleanup context.Context, claim *idempotency.Claim, body []byte, nextErr error) error {
	if nextErr != nil {
		if err := c.App().ErrorHandler(c, nextErr); err != nil {
			s.releaseIdempotency(cleanup, claim)
			return err
		}
	}
	status := c.Response().StatusCode()
	if unsavedIdempotencyResponse(status, c.Response().Body()) {
		s.releaseIdempotency(cleanup, claim)
		return nil
	}
	if status >= 200 && status < 300 && claim.Response != nil {
		return writeIdempotencyResponse(c, *claim.Response, false)
	}
	if status >= 200 && status < 300 && !claim.NoChange {
		return writeProblem(c, newProblem(http.StatusInternalServerError, ""))
	}
	response := idempotency.Response{Status: status, Body: append([]byte(nil), c.Response().Body()...), Location: c.GetRespHeader("Location"), ContentType: c.GetRespHeader("Content-Type")}
	if !json.Valid(response.Body) {
		s.releaseIdempotency(cleanup, claim)
		return nil
	}
	return s.saveIdempotencyResponse(c, cleanup, claim, body, response)
}

// Responses rejected before execution can be retried with the same key. Domain
// 400s are replayed, including a transaction that has not propagated yet.
func unsavedIdempotencyResponse(status int, body []byte) bool {
	switch status {
	case http.StatusBadRequest:
		var problem struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(body, &problem) != nil || problem.Code == "" {
			return true
		}
		return problem.Code == "BAD_REQUEST"
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		return true
	default:
		return false
	}
}

func (s *Server) releaseIdempotency(ctx context.Context, claim *idempotency.Claim) {
	if err := s.idempotency.Release(ctx, claim); err != nil {
		logIdempotencyError(ctx, err)
	}
}

func (s *Server) saveIdempotencyResponse(c fiber.Ctx, cleanup context.Context, claim *idempotency.Claim, body []byte, response idempotency.Response) error {
	stored, err := s.idempotency.Save(cleanup, claim, response)
	if err != nil {
		logIdempotencyError(cleanup, err)
		return nil
	}
	if !stored {
		if response.Status >= http.StatusBadRequest {
			return nil
		}
		outcome, replacement, saved, lookupErr := s.idempotency.Acquire(cleanup, claim.Key, c.Method(), c.OriginalURL(), body)
		if lookupErr == nil && outcome == idempotency.Replay && saved != nil {
			return writeIdempotencyResponse(c, *saved, true)
		}
		if lookupErr == nil && outcome == idempotency.Claimed {
			s.releaseIdempotency(cleanup, replacement)
		}
		return writeIdempotencyProblem(c, http.StatusConflict, "IDEMPOTENCY_KEY_IN_USE")
	}
	return nil
}

func logIdempotencyError(ctx context.Context, err error) {
	diagnostic.Log(ctx, slog.Default(), "idempotency response failed", diagnostic.Wrap("postgresql", "save idempotency response", err))
}

func writeIdempotencyProblem(c fiber.Ctx, status int, code string) error {
	problem := newProblem(status, "")
	problem.Code = code
	return writeProblem(c, problem)
}

func writeIdempotencyResponse(c fiber.Ctx, response idempotency.Response, replay bool) error {
	if response.Location != "" {
		c.Set("Location", response.Location)
	}
	if response.ContentType != "" {
		c.Set("Content-Type", response.ContentType)
	}
	if strings.HasPrefix(response.ContentType, "application/problem+json") {
		c.Vary("Accept-Language")
	}
	if replay {
		c.Set("Idempotent-Replayed", "true")
	}
	return c.Status(response.Status).Send(response.Body)
}
