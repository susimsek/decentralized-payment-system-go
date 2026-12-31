package controller

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/susimsek/decentralized-payment-system-go/internal/message"
)

var commonProblemResponses = map[string]struct {
	name, description string
	status            int
}{
	"400": {"BadRequest", "Malformed or invalid request.", http.StatusBadRequest},
	"401": {"Unauthorized", "Authentication is required.", http.StatusUnauthorized},
	"404": {"PaymentNotFound", "Payment not found.", http.StatusNotFound},
}

var validationExampleFields = map[string]string{
	"createPayment":            "amountWei",
	"submitPaymentTransaction": "transactionHash",
	"getPayment":               "id",
}

// addDefaultProblem documents application errors that do not have a status-specific response.
func addDefaultProblem(_ *huma.OpenAPI, operation *huma.Operation) {
	if operation.Responses == nil {
		operation.Responses = make(map[string]*huma.Response)
	}
	if _, exists := operation.Responses["default"]; !exists {
		operation.Responses["default"] = &huma.Response{Ref: "#/components/responses/Problem"}
	}
}

func customizeOperation(openapi *huma.OpenAPI, operation *huma.Operation) {
	addDefaultProblem(openapi, operation)
	operation.Parameters = append(operation.Parameters, &huma.Param{Ref: "#/components/parameters/AcceptLanguage"})
	addIdempotencyHeaders(operation)
	for code, response := range operation.Responses {
		if response == nil || response.Ref != "" {
			continue
		}
		if code == "422" {
			addValidationExample(response, operation.OperationID)
		}
		common, ok := commonProblemResponses[code]
		if !ok || len(response.Headers) != 0 || len(response.Links) != 0 || len(response.Extensions) != 0 {
			continue
		}
		if response.Description != http.StatusText(common.status) || len(response.Content) != 1 || !isStandardProblemMedia(response.Content["application/problem+json"]) {
			continue
		}
		// Share only Huma's standard generated response; keep custom responses intact.
		if _, exists := openapi.Components.Responses[common.name]; !exists {
			shared := &huma.Response{Description: common.description, Content: response.Content}
			addRequestIDHeader(shared)
			openapi.Components.Responses[common.name] = shared
		}
		operation.Responses[code] = &huma.Response{Ref: "#/components/responses/" + common.name}
	}
	addRequestIDHeaders(operation)
}

func addRequestIDHeaders(operation *huma.Operation) {
	for _, response := range operation.Responses {
		if response != nil && response.Ref == "" {
			addRequestIDHeader(response)
		}
	}
}

func addRequestIDHeader(response *huma.Response) {
	if response.Headers == nil {
		response.Headers = make(map[string]*huma.Param)
	}
	response.Headers["Request-Id"] = &huma.Param{Description: "Server-generated identifier for this HTTP request.", Schema: &huma.Schema{Type: "string"}}
}

func addIdempotencyHeaders(operation *huma.Operation) {
	if operation.OperationID != "createPayment" && operation.OperationID != "submitPaymentTransaction" {
		return
	}
	for _, code := range []string{"200", "201", "409"} {
		response := operation.Responses[code]
		if response == nil || response.Ref != "" {
			continue
		}
		if response.Headers == nil {
			response.Headers = make(map[string]*huma.Param)
		}
		response.Headers["Idempotent-Replayed"] = &huma.Param{Description: "True when the stored first response is replayed.", Schema: &huma.Schema{Type: "string", Enum: []any{"true"}}}
	}
}

func isStandardProblemMedia(media *huma.MediaType) bool {
	return media != nil && media.Schema != nil && media.Schema.Ref == "#/components/schemas/Problem" &&
		media.Example == nil && len(media.Examples) == 0 && len(media.Encoding) == 0 && len(media.Extensions) == 0
}

func addValidationExample(response *huma.Response, operationID string) {
	field := validationExampleFields[operationID]
	media := response.Content["application/problem+json"]
	if field == "" || media == nil || media.Example != nil || len(media.Examples) != 0 {
		return
	}
	media.Examples = map[string]*huma.Example{
		"validationError": {
			Summary: "Validation error.",
			Value: map[string]any{
				"type": "about:blank", "title": message.Text("en", "error.VALIDATION_ERROR.title"),
				"status": http.StatusUnprocessableEntity, "detail": message.Text("en", "error.VALIDATION_ERROR.detail"),
				"code": "VALIDATION_ERROR", "timestamp": "2026-12-10T18:30:00Z",
				"violations": []map[string]string{{"field": field, "code": "INVALID_VALUE", "message": message.Text("en", validationMessageKey("INVALID_VALUE", field))}},
			},
		},
	}
}
