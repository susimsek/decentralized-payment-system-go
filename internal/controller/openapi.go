package controller

import (
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/susimsek/decentralized-payment-system-go/internal/message"
)

const (
	problemMediaType        = "application/problem+json"
	problemTypeBlank        = "about:blank"
	problemExampleTimestamp = "2026-12-10T18:30:00Z"
	problemMessagePrefix    = "error."
)

var commonProblemResponses = map[string]struct {
	name, description string
	status            int
}{
	"400": {"BadRequest", "Malformed or invalid request.", http.StatusBadRequest},
	"401": {"Unauthorized", "Authentication failed. Merchant API key error codes are API_KEY_MISSING, API_KEY_INVALID, and API_KEY_EXPIRED; operator signature failures use SIGNATURE_INVALID or SIGNATURE_REPLAYED.", http.StatusUnauthorized},
	"404": {"ResourceNotFound", "Resource not found.", http.StatusNotFound},
}

var validationExampleFields = map[string]string{
	"createPayment":            "amountWei",
	"submitPaymentTransaction": "transactionHash",
	"submitDiscoveryHint":      "transactionHash",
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
	addRateLimitResponse(openapi, operation)
	for code, response := range operation.Responses {
		customizeProblemResponse(openapi, operation, code, response)
	}
	addRequestIDHeaders(operation)
	addServiceUnavailableHeader(operation)
}

func customizeProblemResponse(openapi *huma.OpenAPI, operation *huma.Operation, code string, response *huma.Response) {
	if response == nil || response.Ref != "" {
		return
	}
	if code == "403" {
		addPermissionDeniedExample(response, operation)
	}
	if code == "422" {
		addValidationExample(response, operation.OperationID)
	}
	common, ok := commonProblemResponses[code]
	if !ok || len(response.Headers) != 0 || len(response.Links) != 0 || len(response.Extensions) != 0 {
		return
	}
	if response.Description != http.StatusText(common.status) || len(response.Content) != 1 || !isStandardProblemMedia(response.Content[problemMediaType]) {
		return
	}
	// Share only Huma's standard generated response; keep custom responses intact.
	if _, exists := openapi.Components.Responses[common.name]; !exists {
		shared := &huma.Response{Description: common.description, Content: response.Content}
		if code == "401" {
			media := *response.Content[problemMediaType]
			media.Examples = authenticationExamples()
			shared.Content = map[string]*huma.MediaType{problemMediaType: &media}
		}
		addRequestIDHeader(shared)
		openapi.Components.Responses[common.name] = shared
	}
	operation.Responses[code] = &huma.Response{Ref: "#/components/responses/" + common.name}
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
	response.Headers["Cache-Control"] = &huma.Param{Description: "Tenant and credential responses must not be stored.", Schema: &huma.Schema{Type: "string", Enum: []any{"no-store"}}}
}

func addIdempotencyHeaders(operation *huma.Operation) {
	if operation.OperationID != "createPayment" && operation.OperationID != "submitPaymentTransaction" && operation.OperationID != "createAPIKey" && operation.OperationID != "rollAPIKey" && operation.OperationID != "createTreasuryChallenge" && operation.OperationID != "submitTreasury" && operation.OperationID != "cancelTreasury" && operation.OperationID != "operatorCreateAccount" && operation.OperationID != "operatorUpdateAccount" && operation.OperationID != "operatorRecoverKey" {
		return
	}
	for _, parameter := range operation.Parameters {
		if parameter != nil && strings.EqualFold(parameter.Name, "Idempotency-Key") {
			parameter.Description = strings.TrimSpace(parameter.Description + " Executed business errors replay for 24 hours; input validation, authorization, rate limits and temporary unavailability are not stored. Replayed errors retain their original language.")
		}
	}
	for _, code := range []string{"200", "201", "409"} {
		response := operation.Responses[code]
		if response == nil || response.Ref != "" {
			continue
		}
		if response.Headers == nil {
			response.Headers = make(map[string]*huma.Param)
		}
		description := "True when the stored first response is replayed."
		if operation.OperationID == "createAPIKey" || operation.OperationID == "rollAPIKey" || operation.OperationID == "operatorCreateAccount" || operation.OperationID == "operatorUpdateAccount" || operation.OperationID == "operatorRecoverKey" {
			description = "True when the stored response is replayed; the secret is omitted."
		}
		response.Headers["Idempotent-Replayed"] = &huma.Param{Description: description, Schema: &huma.Schema{Type: "string", Enum: []any{"true"}}}
	}
}

func isStandardProblemMedia(media *huma.MediaType) bool {
	return media != nil && media.Schema != nil && media.Schema.Ref == "#/components/schemas/Problem" &&
		media.Example == nil && len(media.Examples) == 0 && len(media.Encoding) == 0 && len(media.Extensions) == 0
}

func addValidationExample(response *huma.Response, operationID string) {
	field := validationExampleFields[operationID]
	media := response.Content[problemMediaType]
	if field == "" || media == nil || media.Example != nil || len(media.Examples) != 0 {
		return
	}
	code := "INVALID_VALUE"
	if operationID == "createPayment" {
		code = "AMOUNT_TOO_SMALL"
	}
	media.Examples = map[string]*huma.Example{
		"validationError": {
			Summary: "Validation error.",
			Value: map[string]any{
				"type": problemTypeBlank, "title": message.Text("en", "error.VALIDATION_ERROR.title"),
				"status": http.StatusUnprocessableEntity, "detail": message.Text("en", "error.VALIDATION_ERROR.detail"),
				"code": "VALIDATION_ERROR", "timestamp": problemExampleTimestamp,
				"violations": []map[string]string{{"field": field, "code": code, "message": message.Text("en", validationMessageKey(code, field))}},
			},
		},
	}
	if operationID == "createPayment" {
		media.Examples["amountTooLarge"] = &huma.Example{
			Summary: "Amount exceeds uint256 maximum.",
			Value: map[string]any{
				"type": problemTypeBlank, "title": message.Text("en", "error.VALIDATION_ERROR.title"),
				"status": http.StatusUnprocessableEntity, "detail": message.Text("en", "error.VALIDATION_ERROR.detail"),
				"code": "VALIDATION_ERROR", "timestamp": problemExampleTimestamp,
				"violations": []map[string]string{{"field": "amountWei", "code": "AMOUNT_TOO_LARGE", "message": message.Text("en", "validation.payment.amountTooLarge")}},
			},
		}
	}
}

func authenticationExamples() map[string]*huma.Example {
	examples := make(map[string]*huma.Example, 6)
	for _, code := range []string{"API_KEY_MISSING", "API_KEY_INVALID", "API_KEY_EXPIRED", "SIGNATURE_INVALID", "SIGNATURE_REPLAYED", "UNAUTHORIZED"} {
		examples[code] = &huma.Example{Summary: message.Text("en", problemMessagePrefix+code+".title"), Value: map[string]any{
			"type": problemTypeBlank, "title": message.Text("en", problemMessagePrefix+code+".title"), "status": http.StatusUnauthorized,
			"detail": message.Text("en", problemMessagePrefix+code+".detail"), "code": code, "timestamp": problemExampleTimestamp,
		}}
	}
	return examples
}

func addPermissionDeniedExample(response *huma.Response, operation *huma.Operation) {
	merchant := false
	for _, security := range operation.Security {
		if _, ok := security["bearerAuth"]; ok {
			merchant = true
			break
		}
	}
	media := response.Content[problemMediaType]
	if !merchant || response.Description != http.StatusText(http.StatusForbidden) || !isStandardProblemMedia(media) {
		return
	}
	response.Description = "The API key lacks the required permission (PERMISSION_DENIED), or live mode is not enabled for the account (TESTMODE_CHARGES_ONLY)."
	media.Examples = map[string]*huma.Example{"permissionDenied": {
		Summary: message.Text("en", "error.PERMISSION_DENIED.title"),
		Value: map[string]any{
			"type": problemTypeBlank, "title": message.Text("en", "error.PERMISSION_DENIED.title"),
			"status": http.StatusForbidden, "detail": message.Text("en", "error.PERMISSION_DENIED.detail"),
			"code": "PERMISSION_DENIED", "timestamp": problemExampleTimestamp,
		},
	}, "testmodeChargesOnly": {
		Summary: message.Text("en", "error.TESTMODE_CHARGES_ONLY.title"),
		Value: map[string]any{
			"type": problemTypeBlank, "title": message.Text("en", "error.TESTMODE_CHARGES_ONLY.title"),
			"status": http.StatusForbidden, "detail": message.Text("en", "error.TESTMODE_CHARGES_ONLY.detail"),
			"code": "TESTMODE_CHARGES_ONLY", "timestamp": problemExampleTimestamp,
		},
	}}
}

func addRateLimitResponse(openapi *huma.OpenAPI, operation *huma.Operation) {
	merchant := false
	for _, security := range operation.Security {
		if _, ok := security["bearerAuth"]; ok {
			merchant = true
			break
		}
	}
	if !merchant {
		return
	}
	if _, exists := operation.Responses["429"]; exists {
		return
	}
	if _, exists := openapi.Components.Responses["RateLimit"]; !exists {
		response := &huma.Response{Description: "Request limit exceeded (RATE_LIMIT); retry after the indicated number of seconds.",
			Content: map[string]*huma.MediaType{problemMediaType: {
				Schema: &huma.Schema{Ref: "#/components/schemas/Problem"},
				Example: map[string]any{"type": problemTypeBlank, "status": http.StatusTooManyRequests,
					"title": message.Text("en", "error.RATE_LIMIT.title"), "detail": message.Text("en", "error.RATE_LIMIT.detail"),
					"code": "RATE_LIMIT", "timestamp": problemExampleTimestamp},
			}},
			Headers: map[string]*huma.Param{"Retry-After": {Description: "Seconds to wait before retrying.", Schema: &huma.Schema{Type: "integer"}}},
		}
		addRequestIDHeader(response)
		openapi.Components.Responses["RateLimit"] = response
	}
	operation.Responses["429"] = &huma.Response{Ref: "#/components/responses/RateLimit"}
}

func addServiceUnavailableHeader(operation *huma.Operation) {
	response := operation.Responses["503"]
	if response == nil || response.Ref != "" {
		return
	}
	if response.Headers == nil {
		response.Headers = make(map[string]*huma.Param)
	}
	response.Headers["Retry-After"] = &huma.Param{Description: "Seconds to wait before retrying an application-generated 503 response.", Schema: &huma.Schema{Type: "integer"}}
}
