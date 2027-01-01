package controller

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/admin"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
)

type operatorHeaders struct {
	IdempotencyKey string `header:"Idempotency-Key" doc:"Optional safe retry key; replay omits secrets."`
	Signature      string `header:"Signature" doc:"RFC 9421 operator signature."`
	SignatureInput string `header:"Signature-Input" doc:"Signed components and parameters."`
	ContentDigest  string `header:"Content-Digest" doc:"RFC 9530 SHA-256 body digest."`
}
type createAccountInput struct {
	operatorHeaders
	Body struct {
		Name    string `json:"name" minLength:"1" maxLength:"200"`
		Contact struct {
			Name  string `json:"name" minLength:"1" maxLength:"200"`
			Email string `json:"email" format:"email"`
		} `json:"contact"`
		DueDiligence struct {
			Reference  string `json:"reference" minLength:"1" maxLength:"200"`
			ReviewedAt string `json:"reviewed_at" format:"date"`
			ReviewedBy string `json:"reviewed_by" minLength:"1" maxLength:"200"`
		} `json:"due_diligence"`
		ChargesEnabled bool   `json:"charges_enabled"`
		Reason         string `json:"reason" minLength:"1" maxLength:"1024"`
	}
}
type recoverKeyInput struct {
	operatorHeaders
	Account string `path:"account" format:"uuid"`
	Body    struct {
		Livemode       bool   `json:"livemode"`
		Name           string `json:"name,omitempty" maxLength:"200"`
		Reason         string `json:"reason" minLength:"1" maxLength:"1024"`
		RevokeExisting bool   `json:"revoke_existing,omitempty"`
	}
}
type issuedKey struct {
	ID       uuid.UUID `json:"id" format:"uuid"`
	Livemode bool      `json:"livemode"`
	Secret   string    `json:"secret" doc:"Shown once to the operator."`
}
type accountOutput struct {
	Body struct {
		ID             uuid.UUID   `json:"id" format:"uuid"`
		Name           string      `json:"name"`
		ChargesEnabled bool        `json:"charges_enabled"`
		APIKeys        []issuedKey `json:"api_keys"`
	}
}
type recoveryOutput struct{ Body issuedKey }
type updateAccountInput struct {
	operatorHeaders
	Account string `path:"account" format:"uuid"`
	Body    struct {
		ChargesEnabled *bool  `json:"charges_enabled"`
		Reason         string `json:"reason" minLength:"1" maxLength:"1024"`
	}
}

func signatureProblem(err error) *Problem {
	problem := newProblem(http.StatusUnauthorized, "")
	problem.Code = "SIGNATURE_INVALID"
	if errors.Is(err, admin.ErrReplayed) {
		problem.Code = "SIGNATURE_REPLAYED"
	}
	return problem
}

func (s *Server) registerOperatorOperations(api huma.API) {
	security := []map[string][]string{{"operatorSignature": {}}}
	huma.Register(api, huma.Operation{OperationID: "operatorCreateAccount", Method: http.MethodPost, Path: "/v1/admin/accounts", Summary: "Create a merchant account", Description: "Requires an RFC 9421 operator signature; issued keys are shown once.", Tags: []string{"Operator"}, Security: security, Errors: []int{400, 401, 409, 422, 503}}, s.createAccount)
	huma.Register(api, huma.Operation{OperationID: "operatorUpdateAccount", Method: http.MethodPost, Path: "/v1/admin/accounts/{account}", Summary: "Set live access for an account", Description: "Enables or disables live access; enabling it issues an initial live secret key when needed.", Tags: []string{"Operator"}, Security: security, Errors: []int{400, 401, 404, 409, 422, 503}}, s.updateAccount)
	huma.Register(api, huma.Operation{OperationID: "operatorRecoverKey", Method: http.MethodPost, Path: "/v1/admin/accounts/{account}/api_keys", Summary: "Issue a recovery key", Description: "Requires an RFC 9421 operator signature; optionally revokes existing keys in the selected mode.", Tags: []string{"Operator"}, Security: security, Errors: []int{400, 401, 404, 409, 422, 503}}, s.recoverAccountKey)
}

func (s *Server) createAccount(ctx context.Context, input *createAccountInput) (*accountOutput, error) {
	if s.operator == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	date, err := time.Parse("2006-01-02", input.Body.DueDiligence.ReviewedAt)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	details := tenancy.AccountDetails{Name: input.Body.Name, ContactName: input.Body.Contact.Name, ContactEmail: input.Body.Contact.Email, ReviewReference: input.Body.DueDiligence.Reference, ReviewedAt: date, ReviewedBy: input.Body.DueDiligence.ReviewedBy, Reason: input.Body.Reason, LiveEnabled: input.Body.ChargesEnabled}
	account, keys, err := s.operator.CreateAccount(ctx, details)
	if err != nil {
		return nil, mapOperatorError(ctx, err)
	}
	out := &accountOutput{}
	out.Body.ID, out.Body.Name, out.Body.ChargesEnabled = account.ID, account.Name, account.LiveEnabled
	out.Body.APIKeys = make([]issuedKey, 0, len(keys))
	for _, key := range keys {
		out.Body.APIKeys = append(out.Body.APIKeys, issuedKey{ID: key.ID, Livemode: key.LiveMode, Secret: key.Secret})
	}
	return out, nil
}

func (s *Server) updateAccount(ctx context.Context, input *updateAccountInput) (*accountOutput, error) {
	if s.operator == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	id, err := uuid.Parse(input.Account)
	if err != nil || input.Body.ChargesEnabled == nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	account, key, err := s.operator.SetLiveAccess(ctx, id, *input.Body.ChargesEnabled, input.Body.Reason)
	if err != nil {
		return nil, mapOperatorError(ctx, err)
	}
	out := &accountOutput{}
	out.Body.ID, out.Body.Name, out.Body.ChargesEnabled = account.ID, account.Name, account.LiveEnabled
	out.Body.APIKeys = []issuedKey{}
	if key != nil {
		out.Body.APIKeys = append(out.Body.APIKeys, issuedKey{ID: key.ID, Livemode: key.LiveMode, Secret: key.Secret})
	}
	return out, nil
}

func (s *Server) recoverAccountKey(ctx context.Context, input *recoverKeyInput) (*recoveryOutput, error) {
	if s.operator == nil {
		return nil, huma.Error503ServiceUnavailable("")
	}
	id, err := uuid.Parse(input.Account)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	key, err := s.operator.RecoverKey(ctx, id, input.Body.Livemode, input.Body.Name, input.Body.Reason, input.Body.RevokeExisting)
	if err != nil {
		return nil, mapOperatorError(ctx, err)
	}
	return &recoveryOutput{Body: issuedKey{ID: key.ID, Livemode: key.LiveMode, Secret: key.Secret}}, nil
}

func mapOperatorError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, service.ErrInvalidOperatorRequest):
		return huma.Error400BadRequest("")
	case errors.Is(err, gorm.ErrRecordNotFound):
		return huma.Error404NotFound("")
	case errors.Is(err, tenancy.ErrUnauthenticated):
		return huma.Error403Forbidden("")
	default:
		return mapKeyError(ctx, err)
	}
}
