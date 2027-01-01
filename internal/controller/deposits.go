package controller

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
)

type depositListInput struct {
	ID   string `path:"id" format:"uuid"`
	Page int    `query:"page" default:"0" minimum:"0" maximum:"999"`
	Size int    `query:"size" default:"20" minimum:"1" maximum:"100"`
}

type depositListOutput struct {
	Body struct {
		Data    []entity.PaymentDeposit `json:"data"`
		Page    int                     `json:"page"`
		Size    int                     `json:"size"`
		HasMore bool                    `json:"hasMore" doc:"Whether another page of transfers is available."`
	}
}

func (s *Server) registerDepositOperations(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "listPaymentDeposits", Method: http.MethodGet, Path: "/v1/payments/{id}/deposits",
		Summary: "List finalized transfers to a payment address", Tags: []string{"Payments"},
		Description: "Lists finalized native transfers separately, including unmatched and later transfers. Use zero-based page and size to paginate. Classification does not imply funds reached the treasury.",
		Security:    []map[string][]string{{"bearerAuth": {}}}, Errors: []int{400, 401, 403, 404, 422, 503},
	}, s.listPaymentDeposits)
}

func (s *Server) listPaymentDeposits(ctx context.Context, input *depositListInput) (*depositListOutput, error) {
	payments, err := s.paymentsFor(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(input.ID)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity("")
	}
	deposits, err := payments.ListDeposits(ctx, id, input.Size+1, input.Page*input.Size)
	if err != nil {
		return nil, mapError(ctx, err)
	}
	output := &depositListOutput{}
	output.Body.Page, output.Body.Size = input.Page, input.Size
	output.Body.HasMore = len(deposits) > input.Size
	if output.Body.HasMore {
		deposits = deposits[:input.Size]
	}
	if deposits == nil {
		deposits = []entity.PaymentDeposit{}
	}
	output.Body.Data = deposits
	return output, nil
}
