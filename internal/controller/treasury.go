package controller

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"github.com/susimsek/decentralized-payment-system-go/internal/treasury"
)

type treasuryChallengeInput struct {
	IdempotencyKey string `header:"Idempotency-Key"`
	Body           struct {
		ChainID uint64 `json:"chainId" minimum:"1"`
		Address string `json:"address" minLength:"42" maxLength:"42"`
	}
}
type treasurySubmitInput struct {
	IdempotencyKey string `header:"Idempotency-Key"`
	Body           struct {
		ChainID   uint64 `json:"chainId" minimum:"1"`
		Message   string `json:"message" minLength:"1" maxLength:"4096"`
		Signature string `json:"signature" minLength:"2" maxLength:"32770"`
	}
}
type treasuryIDInput struct {
	ID string `path:"id" format:"uuid"`
}
type treasuryCancelInput struct {
	ID             string `path:"id" format:"uuid"`
	IdempotencyKey string `header:"Idempotency-Key"`
}
type treasuryListInput struct {
	ChainID       uint64 `query:"chainId" minimum:"1"`
	Limit         int    `query:"limit" default:"20" minimum:"1" maximum:"100"`
	StartingAfter string `query:"starting_after" format:"uuid"`
	EndingBefore  string `query:"ending_before" format:"uuid"`
	Status        string `query:"status"`
}
type treasuryChallengeOutput struct{ Body treasury.ChallengeView }
type treasuryOutput struct{ Body treasury.View }
type treasuryListOutput struct{ Body treasury.Page }

func (s *Server) registerTreasuryOperations(api huma.API) {
	security := []map[string][]string{{"bearerAuth": {}}}
	huma.Register(api, huma.Operation{OperationID: "createTreasuryChallenge", Method: http.MethodPost, Path: "/v1/treasuries/challenge", Summary: "Create a treasury ownership challenge", Description: "An invalid chain or address returns TREASURY_CHALLENGE_INVALID.", Tags: []string{"Treasuries"}, Security: security, Errors: []int{400, 401, 403, 409, 422, 503}}, s.treasuryChallenge)
	huma.Register(api, huma.Operation{OperationID: "submitTreasury", Method: http.MethodPost, Path: "/v1/treasuries", Summary: "Prove and set a treasury", Description: "Live changes to an existing treasury are delayed 48 hours and may be canceled. Invalid, expired, or already used challenges return TREASURY_CHALLENGE_INVALID, TREASURY_CHALLENGE_EXPIRED, or TREASURY_CHALLENGE_USED; an invalid signature returns TREASURY_PROOF_INVALID. An existing pending change returns TREASURY_CHANGE_PENDING; the active address returns TREASURY_UNCHANGED. A frozen chain returns CHAIN_FROZEN.", Tags: []string{"Treasuries"}, Security: security, Errors: []int{400, 401, 403, 409, 422, 503}}, s.treasurySubmit)
	huma.Register(api, huma.Operation{OperationID: "listTreasuries", Method: http.MethodGet, Path: "/v1/treasuries", Summary: "List account treasuries", Description: "Lists the current account's treasuries for a chain, with optional status filtering and cursor pagination.", Tags: []string{"Treasuries"}, Security: security, Errors: []int{400, 401, 403, 422, 503}}, s.treasuryList)
	huma.Register(api, huma.Operation{OperationID: "getTreasury", Method: http.MethodGet, Path: "/v1/treasuries/{id}", Summary: "Get a treasury", Description: "Returns a treasury belonging to the current account and mode.", Tags: []string{"Treasuries"}, Security: security, Errors: []int{401, 403, 404, 422, 503}}, s.treasuryGet)
	huma.Register(api, huma.Operation{OperationID: "cancelTreasury", Method: http.MethodPost, Path: "/v1/treasuries/{id}/cancel", Summary: "Cancel a pending treasury change", Description: "A treasury that is not pending returns TREASURY_UNEXPECTED_STATE.", Tags: []string{"Treasuries"}, Security: security, Errors: []int{400, 401, 403, 404, 409, 422, 503}}, s.treasuryCancel)
}

func (s *Server) treasuryFor(ctx context.Context) (*service.Treasuries, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil {
		return nil, huma.Error401Unauthorized("")
	}
	t := s.treasuries
	if p.Scope.LiveMode {
		t = s.liveTreasuries
	}
	if t == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	return t, nil
}
func (s *Server) treasuryChallenge(ctx context.Context, input *treasuryChallengeInput) (*treasuryChallengeOutput, error) {
	t, err := s.treasuryFor(ctx)
	if err != nil {
		return nil, err
	}
	view, err := t.Challenge(ctx, input.Body.ChainID, input.Body.Address)
	if err != nil {
		return nil, mapTreasuryError(ctx, err)
	}
	return &treasuryChallengeOutput{Body: view}, nil
}
func (s *Server) treasurySubmit(ctx context.Context, input *treasurySubmitInput) (*treasuryOutput, error) {
	t, err := s.treasuryFor(ctx)
	if err != nil {
		return nil, err
	}
	view, err := t.Submit(ctx, input.Body.ChainID, input.Body.Message, input.Body.Signature)
	if err != nil {
		return nil, mapTreasuryError(ctx, err)
	}
	return &treasuryOutput{Body: view}, nil
}
func (s *Server) treasuryGet(ctx context.Context, input *treasuryIDInput) (*treasuryOutput, error) {
	t, err := s.treasuryFor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	view, err := t.Get(ctx, id)
	if err != nil {
		return nil, mapTreasuryError(ctx, err)
	}
	return &treasuryOutput{Body: view}, nil
}

func (s *Server) treasuryList(ctx context.Context, input *treasuryListInput) (*treasuryListOutput, error) {
	t, err := s.treasuryFor(ctx)
	if err != nil {
		return nil, err
	}
	parse := func(value string) (*uuid.UUID, error) {
		if value == "" {
			return nil, nil
		}
		id, err := uuid.Parse(value)
		if err != nil {
			return nil, treasury.ErrInvalidPage
		}
		return &id, nil
	}
	after, err := parse(input.StartingAfter)
	if err != nil {
		return nil, mapTreasuryError(ctx, err)
	}
	before, err := parse(input.EndingBefore)
	if err != nil {
		return nil, mapTreasuryError(ctx, err)
	}
	page, err := t.List(ctx, input.ChainID, input.Limit, after, before, input.Status)
	if err != nil {
		return nil, mapTreasuryError(ctx, err)
	}
	return &treasuryListOutput{Body: page}, nil
}
func (s *Server) treasuryCancel(ctx context.Context, input *treasuryCancelInput) (*treasuryOutput, error) {
	t, err := s.treasuryFor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	view, err := t.Cancel(ctx, id)
	if err != nil {
		return nil, mapTreasuryError(ctx, err)
	}
	return &treasuryOutput{Body: view}, nil
}
func treasuryBadRequest(err error) *Problem {
	code := ""
	switch {
	case errors.Is(err, treasury.ErrNotConfigured):
		code = "TREASURY_NOT_SET"
	case errors.Is(err, treasury.ErrDestination):
		code = "TREASURY_DESTINATION_MISMATCH"
	case errors.Is(err, treasury.ErrChallengeInvalid):
		code = "TREASURY_CHALLENGE_INVALID"
	case errors.Is(err, treasury.ErrProofInvalid):
		code = "TREASURY_PROOF_INVALID"
	case errors.Is(err, treasury.ErrChallengeExpired):
		code = "TREASURY_CHALLENGE_EXPIRED"
	case errors.Is(err, treasury.ErrChallengeUsed):
		code = "TREASURY_CHALLENGE_USED"
	case errors.Is(err, treasury.ErrChangePending):
		code = "TREASURY_CHANGE_PENDING"
	case errors.Is(err, treasury.ErrUnchanged):
		code = "TREASURY_UNCHANGED"
	case errors.Is(err, treasury.ErrNotPending):
		code = "TREASURY_UNEXPECTED_STATE"
	default:
		return nil
	}
	problem := newProblem(http.StatusBadRequest, "")
	problem.Code = code
	return problem
}

func mapTreasuryError(ctx context.Context, err error) error {
	if errors.Is(err, checkpoint.ErrFrozen) {
		return mapError(ctx, err)
	}
	if problem := treasuryBadRequest(err); problem != nil {
		return problem
	}
	switch {
	case errors.Is(err, treasury.ErrInvalidPage):
		return huma.Error400BadRequest("")
	case errors.Is(err, treasury.ErrNotFound):
		return huma.Error404NotFound("")
	case errors.Is(err, checkpoint.ErrConcurrent), errors.Is(err, checkpoint.ErrStale):
		return huma.Error503ServiceUnavailable("")
	default:
		if _, ok := errors.AsType[*diagnostic.Error](err); ok {
			return mapError(ctx, err)
		}
		return mapKeyError(ctx, err)
	}
}
