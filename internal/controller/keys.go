package controller

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

const apiKeysTag = "API keys"

type createKeyInput struct {
	IdempotencyKey string `header:"Idempotency-Key"`
	Body           struct {
		Name        string          `json:"name,omitempty" maxLength:"255" doc:"Optional name for the API key."`
		Type        tenancy.KeyKind `json:"type,omitempty" enum:"secret,restricted" doc:"Key type; defaults to secret when omitted."`
		Permissions []string        `json:"permissions,omitempty" doc:"Permissions for a restricted key; secret keys do not take permissions."`
	}
}

type keyIDInput struct {
	ID string `path:"id" format:"uuid"`
}
type rollKeyInput struct {
	ID             string `path:"id" format:"uuid"`
	IdempotencyKey string `header:"Idempotency-Key"`
	Body           struct {
		ExpiresIn int64 `json:"expiresIn" minimum:"0" maximum:"604800" doc:"Seconds before the old key expires; zero revokes it immediately. Rotating the current key requires at least 3600 seconds."`
	}
}
type keyOutput struct{ Body tenancy.KeyView }
type keyListInput struct {
	Limit         int    `query:"limit" default:"20" minimum:"1" maximum:"100"`
	StartingAfter string `query:"starting_after" format:"uuid"`
	EndingBefore  string `query:"ending_before" format:"uuid"`
}
type keyListOutput struct{ Body tenancy.KeyPage }
type keyDeleteOutput struct{}

func (s *Server) registerKeyOperations(api huma.API) {
	security := []map[string][]string{{"bearerAuth": {}}}
	huma.Register(api, huma.Operation{OperationID: "listAPIKeys", Method: http.MethodGet, Path: "/v1/api_keys", Summary: "List account API keys", Description: "Returns keys for the current account and mode. Use limit, starting_after, or ending_before to paginate.", Tags: []string{apiKeysTag}, Security: security, Errors: []int{401, 403, 503}}, s.listKeys)
	huma.Register(api, huma.Operation{OperationID: "getAPIKey", Method: http.MethodGet, Path: "/v1/api_keys/{id}", Summary: "Get an account API key", Description: "Returns a key belonging to the current account and mode. Secret values are shown only on creation or rotation.", Tags: []string{apiKeysTag}, Security: security, Errors: []int{401, 403, 404, 422, 503}}, s.getKey)
	huma.Register(api, huma.Operation{OperationID: "createAPIKey", Method: http.MethodPost, Path: "/v1/api_keys", Summary: "Create an account API key", Description: "The secret is shown once; an idempotent replay omits it.", Tags: []string{apiKeysTag}, Security: security, Errors: []int{400, 401, 403, 409, 422, 503}}, s.createKey)
	huma.Register(api, huma.Operation{OperationID: "rollAPIKey", Method: http.MethodPost, Path: "/v1/api_keys/{id}/roll", Summary: "Rotate an account API key", Description: "The new secret is shown once; an idempotent replay omits it. A revoked or already rotated key returns API_KEY_INACTIVE.", Tags: []string{apiKeysTag}, Security: security, Errors: []int{400, 401, 403, 404, 409, 422, 503}}, s.rollKey)
	huma.Register(api, huma.Operation{OperationID: "revokeAPIKey", Method: http.MethodDelete, Path: "/v1/api_keys/{id}", Summary: "Revoke an account API key", Description: "Revoking the last non-expiring secret key returns LAST_API_KEY.", DefaultStatus: http.StatusNoContent, Tags: []string{apiKeysTag}, Security: security, Errors: []int{400, 401, 403, 404, 422, 503}}, s.revokeKey)
}

func (s *Server) listKeys(ctx context.Context, input *keyListInput) (*keyListOutput, error) {
	if s.keys == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	parse := func(value string) (*uuid.UUID, error) {
		if value == "" {
			return nil, nil
		}
		id, err := uuid.Parse(value)
		if err != nil {
			return nil, tenancy.ErrInvalidCursor
		}
		return &id, nil
	}
	after, err := parse(input.StartingAfter)
	if err != nil {
		return nil, mapKeyError(ctx, err)
	}
	before, err := parse(input.EndingBefore)
	if err != nil {
		return nil, mapKeyError(ctx, err)
	}
	keys, err := s.keys.ListKeys(ctx, input.Limit, after, before)
	if err != nil {
		return nil, mapKeyError(ctx, err)
	}
	return &keyListOutput{Body: keys}, nil
}

func (s *Server) getKey(ctx context.Context, input *keyIDInput) (*keyOutput, error) {
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	if s.keys == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	key, err := s.keys.GetKey(ctx, id)
	if err != nil {
		return nil, mapKeyError(ctx, err)
	}
	return &keyOutput{Body: key}, nil
}

func (s *Server) createKey(ctx context.Context, input *createKeyInput) (*keyOutput, error) {
	if s.keys == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	kind := input.Body.Type
	if kind == "" {
		kind = tenancy.SecretKey
	}
	key, err := s.keys.CreateKey(ctx, kind, input.Body.Name, input.Body.Permissions)
	if err != nil {
		return nil, mapKeyError(ctx, err)
	}
	return &keyOutput{Body: key}, nil
}

func (s *Server) rollKey(ctx context.Context, input *rollKeyInput) (*keyOutput, error) {
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	if s.keys == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	key, err := s.keys.RollKey(ctx, id, input.Body.ExpiresIn)
	if err != nil {
		return nil, mapKeyError(ctx, err)
	}
	return &keyOutput{Body: key}, nil
}

func (s *Server) revokeKey(ctx context.Context, input *keyIDInput) (*keyDeleteOutput, error) {
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	if s.keys == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	if err := s.keys.RevokeKey(ctx, id); err != nil {
		return nil, mapKeyError(ctx, err)
	}
	return &keyDeleteOutput{}, nil
}

func mapKeyError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, tenancy.ErrKeyNotFound):
		return huma.Error404NotFound("")
	case errors.Is(err, tenancy.ErrKeyInactive):
		problem := newProblem(http.StatusBadRequest, "")
		problem.Code = "API_KEY_INACTIVE"
		return problem
	case errors.Is(err, tenancy.ErrLastSecretKey):
		problem := newProblem(http.StatusBadRequest, "")
		problem.Code = "LAST_API_KEY"
		return problem
	case errors.Is(err, tenancy.ErrInvalidPermission), errors.Is(err, tenancy.ErrInvalidRotation), errors.Is(err, tenancy.ErrInvalidCursor):
		return huma.Error400BadRequest("")
	case errors.Is(err, tenancy.ErrUnauthenticated):
		return huma.Error401Unauthorized("")
	case errors.Is(err, idempotency.ErrOwnershipLost):
		return mapError(ctx, err)
	default:
		return mapError(ctx, diagnostic.Wrap("postgresql", "manage API key", err))
	}
}
