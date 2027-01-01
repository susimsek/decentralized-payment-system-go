package controller

import (
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/susimsek/decentralized-payment-system-go/internal/message"
)

// referenceStyles customizes Scalar's reference layout while leaving navigation and
// the interactive client under the renderer's control.
const referenceStyles = `
.light-mode .scalar-app {
  --reference-api-color: #2386bb;
  --scalar-background-1: #fff;
  --scalar-background-2: #f5f7f6;
  --scalar-color-1: #252c27;
  --scalar-color-2: #5c6660;
  --scalar-color-accent: #416b3b;
  --scalar-border-color: #e1e5e1;
  --scalar-sidebar-background-1: #fff;
  --scalar-sidebar-border-color: #e1e5e1;
  --scalar-sidebar-color-active: #292e29;
  --scalar-sidebar-item-active-background: #edf0ee;
  --scalar-sidebar-item-hover-background: #f5f7f6;
}
.dark-mode .scalar-app {
  --reference-api-color: #70bce7;
  --scalar-background-1: #0a0c0a;
  --scalar-background-2: #131613;
  --scalar-background-3: #202620;
  --scalar-border-color: #2d332d;
  --scalar-color-1: #f2f5ee;
  --scalar-color-2: #aab5aa;
  --scalar-color-accent: #bfe161;
  --scalar-sidebar-background-1: #0a0c0a;
  --scalar-sidebar-border-color: #2d332d;
  --scalar-sidebar-color-1: #f2f5ee;
  --scalar-sidebar-color-2: #aab5aa;
  --scalar-sidebar-color-active: #f2f5ee;
  --scalar-sidebar-item-active-background: #262b27;
  --scalar-sidebar-item-hover-background: #181e18;
}
.light-mode .scalar-app .request-card {
  --scalar-background-1: #fff;
  --scalar-background-2: #f5f7f6;
  --scalar-background-3: #edf1ef;
  --scalar-color-1: #202826;
  --scalar-color-2: #59635f;
  --scalar-border-color: #dce3df;
}
.light-mode .scalar-app .hljs { color: #38433e; }
.light-mode .scalar-app .hljs-keyword { color: #00669d; }
.light-mode .scalar-app .hljs-string,
.light-mode .scalar-app .hljs-symbol { color: #3e6900; }
.light-mode .scalar-app .hljs-literal,
.light-mode .scalar-app .hljs-number { color: #405b45; }
.dark-mode .scalar-app .hljs-keyword { color: #8ac5e2; }
.dark-mode .scalar-app .hljs-string,
.dark-mode .scalar-app .hljs-symbol { color: #bbd994; }
.dark-mode .scalar-app .hljs-literal,
.dark-mode .scalar-app .hljs-number { color: #d3c093; }
.dark-mode .scalar-app .request-card {
  --scalar-background-1: #0a0c0a;
  --scalar-background-2: #131613;
  --scalar-background-3: #202620;
  --scalar-color-1: #f2f5ee;
  --scalar-color-2: #aab5aa;
  --scalar-border-color: #2d332d;
}
.request-card [data-testid="client-picker"] {
  padding: 4px 8px;
  border: 1px solid var(--scalar-border-color);
  border-radius: 6px;
  font-size: 12px;
}
.request-card [data-testid="client-picker"][aria-label$="Shell Curl"] {
  font-size: 0;
}
.request-card [data-testid="client-picker"][aria-label$="Shell Curl"]::before {
  content: "cURL";
  font-size: 12px;
}
.request-card [data-testid="client-picker"][aria-label$="Shell Curl"] svg {
  font-size: 12px;
}
[id^="headlessui-popover-panel-"]:has([aria-label="Search clients"]) {
  width: 220px;
  max-height: min(440px, 70vh);
}
.reference-request-copy {
  margin-left: 8px;
  padding: 4px 8px;
  border: 1px solid var(--scalar-border-color);
  border-radius: 6px;
  color: var(--scalar-color-1);
  background: var(--scalar-background-1);
  font-size: 12px;
  cursor: pointer;
}
.reference-request-copy:focus-visible {
  outline: 2px solid var(--scalar-color-accent);
  outline-offset: 2px;
}
.request-card:has(.reference-request-copy) .scalar-code-copy {
  display: none;
}
.endpoints-card:has(.reference-endpoint-summary) {
  background: transparent;
  border: 0;
  border-radius: 0;
}
.endpoints-card:has(.reference-endpoint-summary) .scalar-card-header {
  display: none;
}
.endpoints-card:has(.reference-endpoint-summary) .endpoints {
  width: 100%;
  padding: 0;
  background: transparent;
}
.endpoints-card .endpoint:has(.reference-endpoint-summary) {
  display: grid;
  grid-template-columns: auto minmax(0, 1fr) 18px;
  gap: 4px 8px;
  align-items: center;
  padding: 12px 0;
  border-bottom: 1px solid var(--scalar-border-color);
  text-decoration: none;
}
.endpoints-card .reference-endpoint-summary {
  grid-column: 1 / 3;
  grid-row: 1;
  color: var(--scalar-color-1);
  font-family: var(--scalar-font);
  font-size: 15px;
  font-weight: 600;
}
.endpoints-card .endpoint:has(.reference-endpoint-summary) .endpoint-method {
  grid-column: 1;
  grid-row: 2;
  width: auto;
  min-width: 0;
  justify-content: start;
}
.endpoints-card .endpoint:has(.reference-endpoint-summary) .endpoint-path {
  grid-column: 2;
  grid-row: 2;
  min-width: 0;
  overflow-wrap: anywhere;
  color: var(--scalar-color-2);
}
.endpoints-card .endpoint:has(.reference-endpoint-summary)::after {
  content: "›";
  grid-column: 3;
  grid-row: 1 / 3;
  color: var(--scalar-color-2);
  font-size: 24px;
}
@media (min-width: 1024px) {
  .references-container::before {
    content: "API Reference";
    position: sticky;
    z-index: 10;
    top: 0;
    display: flex;
    align-items: center;
    justify-content: flex-end;
    height: 56px;
    padding: 0 32px;
    border-bottom: 1px solid var(--scalar-border-color);
    background: var(--scalar-background-1);
    color: var(--scalar-color-2);
    font-size: 13px;
    font-weight: 600;
  }
  .introduction-section .sticky-cards {
    top: 80px !important;
  }
}
.introduction-description-heading h2 {
  font-size: 24px;
  letter-spacing: -0.025em;
}
.introduction-section .section-column:nth-child(2) {
  display: none;
}
.introduction-description .markdown th:first-child,
.introduction-description .markdown td:first-child {
  white-space: nowrap;
}
.introduction-description .markdown table {
  display: block;
  max-width: 100%;
  margin-top: 0;
  overflow-x: auto;
}
.introduction-description .markdown table code {
  white-space: nowrap;
}
.introduction-description .markdown pre {
  position: relative;
  overflow: hidden;
  border: 1px solid var(--scalar-border-color);
  border-radius: 8px;
  background: var(--scalar-background-2);
}
.introduction-description .markdown pre::before {
  content: "EXAMPLE";
  display: block;
  padding: 12px 16px;
  border-bottom: 1px solid var(--scalar-border-color);
  color: var(--scalar-color-2);
  font-family: var(--scalar-font);
  font-size: 11px;
  font-weight: 700;
  letter-spacing: 0.04em;
}
.reference-copy {
  position: absolute;
  top: 6px;
  right: 8px;
  padding: 5px 8px;
  border: 1px solid var(--scalar-border-color);
  border-radius: 5px;
  color: var(--scalar-color-1);
  background: var(--scalar-background-1);
  font-family: var(--scalar-font);
  font-size: 12px;
  cursor: pointer;
}
.reference-copy:focus-visible {
  outline: 2px solid var(--scalar-color-accent);
  outline-offset: 2px;
}
.introduction-description-heading[id$="/introduction"] + .introduction-description-heading pre::before {
  content: "PAYMENT REQUEST";
}
.introduction-description-heading[id$="/authentication"] + .introduction-description-heading pre::before {
  content: "AUTHENTICATION";
}
.introduction-description-heading[id$="/request-ids"] + .introduction-description-heading pre::before {
  content: "RESPONSE HEADER";
}
.introduction-description-heading[id$="/idempotent-requests"] + .introduction-description-heading pre::before {
  content: "REQUEST HEADER";
}
.introduction-description-heading[id$="/pagination"] + .introduction-description-heading pre::before {
  content: "PAGINATION EXAMPLES";
}
.introduction-description-heading[id$="/errors"] + .introduction-description-heading pre::before {
  content: "ERROR RESPONSE";
}
.introduction-description-heading[id$="/versioning"] + .introduction-description-heading pre::before {
  content: "VERSIONED URL";
}
.introduction-description-heading[id$="/enums"] + .introduction-description-heading pre::before {
  content: "PAYMENT STATUS";
}
.introduction-description-heading[id$="/payment-lifecycle"] + .introduction-description-heading pre::before {
  content: "PAYMENT STATUS";
}
.introduction-description .markdown pre code {
  display: block;
  margin: 0;
  overflow-x: auto;
  padding: 16px;
}
@media (min-width: 1024px) {
  .introduction-description-heading:not([id]) .markdown {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
    column-gap: 48px;
    align-items: start;
  }
  .introduction-description-heading:not([id]) .markdown > :not(pre) {
    grid-column: 1;
  }
  .introduction-description-heading:not([id]) .markdown > pre {
    grid-column: 2;
    grid-row: 1 / span 8;
    margin: 0;
  }
  .introduction-description-heading:not([id]) .markdown:has(table) > table:has(tr > :nth-child(3)) {
    grid-column: 1 / -1;
  }
}
.t-doc__sidebar .reference-brand {
  display: block;
  flex: none;
  padding: 18px 64px 8px 16px;
  color: var(--scalar-color-1);
  font-size: 16px;
  font-weight: 700;
  letter-spacing: -0.02em;
}
.t-doc__sidebar .reference-brand span {
  color: var(--reference-api-color);
}
.t-doc__sidebar .darklight-reference button {
  position: absolute;
  top: 18px;
  right: 16px;
}
.introduction-description-heading[id]:not([id$="/introduction"]) {
  position: relative;
  margin-top: 64px;
  padding-top: 56px;
}
.introduction-description-heading[id]:not([id$="/introduction"])::before {
  content: "";
  position: absolute;
  top: 0;
  left: -24px;
  width: 100vw;
  border-top: 1px solid var(--scalar-border-color);
}
@media (min-width: 1024px) {
  .introduction-description-heading[id]:not([id$="/introduction"])::before {
    width: calc(100vw - var(--refs-sidebar-width));
  }
}
@media (min-width: 1280px) {
  .introduction-description-heading[id]:not([id$="/introduction"])::before {
    left: -60px;
  }
}
`

const (
	problemMediaType        = "application/problem+json"
	problemTypeBlank        = "about:blank"
	problemExampleTimestamp = "2026-12-10T18:30:00Z"
	problemMessagePrefix    = "error."
	problemTitleSuffix      = ".title"
	idempotencyBadRequest   = "BAD_REQUEST or IDEMPOTENCY_KEY_REUSED."
)

var commonProblemResponses = map[string]struct {
	name, description string
	status            int
}{
	"400": {"BadRequest", "Malformed or invalid request.", http.StatusBadRequest},
	"401": {"Unauthorized", "Authentication failed.", http.StatusUnauthorized},
	"404": {"ResourceNotFound", "Resource not found.", http.StatusNotFound},
}

var validationExampleFields = map[string]string{
	"createPayment":             "amountWei",
	"submitPaymentTransaction":  "transactionHash",
	"submitDiscoveryHint":       "transactionHash",
	"getPayment":                "id",
	"suggestPaymentReplacement": "transactionHash",
	"listPaymentDeposits":       "id",
	"listAPIKeys":               "query.limit",
	"getAPIKey":                 "id",
	"createAPIKey":              "type",
	"rollAPIKey":                "id",
	"revokeAPIKey":              "id",
	"createTreasuryChallenge":   "address",
	"submitTreasury":            "signature",
	"listTreasuries":            "query.chainId",
	"getTreasury":               "id",
	"cancelTreasury":            "id",
	"operatorCreateAccount":     "name",
	"operatorUpdateAccount":     "account",
	"operatorRecoverKey":        "account",
}

var requestBodyExamples = map[string]map[string]any{
	"createPayment": {
		"payerAddress": "0x1111111111111111111111111111111111111111", "recipientAddress": "0x2222222222222222222222222222222222222222", "amountWei": "1000000000000000000",
	},
	"submitPaymentTransaction":  {"transactionHash": "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	"submitDiscoveryHint":       {"transactionHash": "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	"suggestPaymentReplacement": {"transactionHash": "0xaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
	"createAPIKey":              {"name": "Example key", "type": "secret"},
	"rollAPIKey":                {"expiresIn": 3600},
	"createTreasuryChallenge":   {"chainId": 31337, "address": "0x2222222222222222222222222222222222222222"},
	"submitTreasury":            {"chainId": 31337, "message": "<challenge message>", "signature": "<wallet signature>"},
	"operatorCreateAccount": {
		"name": "Example merchant", "contact": map[string]any{"name": "Example contact", "email": "merchant@example.com"},
		"due_diligence":   map[string]any{"reference": "review-123", "reviewed_at": "2025-01-01", "reviewed_by": "operator"},
		"charges_enabled": false, "reason": "Initial setup",
	},
	"operatorUpdateAccount": {"charges_enabled": true, "reason": "Enable live access"},
	"operatorRecoverKey":    {"livemode": false, "reason": "Replace a lost key"},
}

// operationErrorDescriptions list domain errors that apply to each operation;
// generic authentication, validation and availability responses remain shared.
var operationErrorDescriptions = map[string]map[string]string{
	"createPayment":             {"400": "BAD_REQUEST, IDEMPOTENCY_KEY_REUSED, CHAIN_FROZEN, TREASURY_NOT_SET, or TREASURY_DESTINATION_MISMATCH.", "503": "SERVICE_UNAVAILABLE or CHAIN_UNAVAILABLE. Retry after the indicated delay."},
	"submitPaymentTransaction":  {"400": "BAD_REQUEST, IDEMPOTENCY_KEY_REUSED, CHAIN_FROZEN, PAYMENT_EXPIRED, PAYMENT_UNEXPECTED_STATE, TRANSACTION_NOT_FOUND, or TRANSACTION_ALREADY_USED.", "503": "SERVICE_UNAVAILABLE or CHAIN_UNAVAILABLE. Retry after the indicated delay."},
	"submitDiscoveryHint":       {"400": "BAD_REQUEST or PAYMENT_UNEXPECTED_STATE."},
	"suggestPaymentReplacement": {"400": "BAD_REQUEST, IDEMPOTENCY_KEY_REUSED, PAYMENT_UNEXPECTED_STATE, or TRANSACTION_ALREADY_USED."},
	"createAPIKey":              {"400": idempotencyBadRequest},
	"rollAPIKey":                {"400": "BAD_REQUEST, IDEMPOTENCY_KEY_REUSED, or API_KEY_INACTIVE."},
	"revokeAPIKey":              {"400": "BAD_REQUEST or LAST_API_KEY."},
	"createTreasuryChallenge":   {"400": "BAD_REQUEST, IDEMPOTENCY_KEY_REUSED, or TREASURY_CHALLENGE_INVALID."},
	"submitTreasury":            {"400": "BAD_REQUEST, IDEMPOTENCY_KEY_REUSED, CHAIN_FROZEN, TREASURY_CHALLENGE_INVALID, TREASURY_CHALLENGE_EXPIRED, TREASURY_CHALLENGE_USED, TREASURY_PROOF_INVALID, TREASURY_CHANGE_PENDING, or TREASURY_UNCHANGED."},
	"cancelTreasury":            {"400": "BAD_REQUEST, IDEMPOTENCY_KEY_REUSED, or TREASURY_UNEXPECTED_STATE."},
	"operatorCreateAccount":     {"400": idempotencyBadRequest},
	"operatorUpdateAccount":     {"400": idempotencyBadRequest},
	"operatorRecoverKey":        {"400": idempotencyBadRequest},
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
	if operation.RequestBody != nil {
		media := operation.RequestBody.Content["application/json"]
		if example := requestBodyExamples[operation.OperationID]; media != nil && example != nil && media.Example == nil && len(media.Examples) == 0 {
			media.Example = example
		}
	}
	// Huma adds this generic response automatically; the shared default covers it.
	if response := operation.Responses["500"]; response != nil && response.Ref == "" && response.Description == http.StatusText(http.StatusInternalServerError) && len(response.Headers) == 0 && len(response.Links) == 0 && len(response.Extensions) == 0 && len(response.Content) == 1 && isStandardProblemMedia(response.Content[problemMediaType]) {
		delete(operation.Responses, "500")
	}
	operation.Parameters = append(operation.Parameters, &huma.Param{Ref: "#/components/parameters/AcceptLanguage"})
	addIdempotencyHeaders(operation)
	addRateLimitResponse(openapi, operation)
	for code, response := range operation.Responses {
		customizeProblemResponse(openapi, operation, code, response)
	}
	addProblemExamples(openapi, operation)
	addRequestIDHeaders(operation)
	addServiceUnavailableHeader(operation)
}

// problemExample uses the same localized messages as runtime Problem Details.
func problemExample(status int, code string) map[string]any {
	return map[string]any{
		"type": problemTypeBlank, "title": translatedOrHTTP("en", code, "title"),
		"status": status, "detail": translatedOrHTTP("en", code, "detail"),
		"code": code, "timestamp": problemExampleTimestamp,
	}
}

func addProblemExamples(openapi *huma.OpenAPI, operation *huma.Operation) {
	for status, response := range operation.Responses {
		addProblemExample(openapi, operation, status, response)
	}
}

func addProblemExample(openapi *huma.OpenAPI, operation *huma.Operation, status string, response *huma.Response) {
	if response == nil {
		return
	}
	if response.Ref != "" {
		name, ok := strings.CutPrefix(response.Ref, "#/components/responses/")
		if !ok {
			return
		}
		response = openapi.Components.Responses[name]
		if response == nil {
			return
		}
	}
	media := response.Content[problemMediaType]
	if !isStandardProblemMedia(media) {
		return
	}
	statusCode, code := exampleStatus(status)
	if statusCode == 0 {
		return
	}
	if status == "400" && operationErrorDescriptions[operation.OperationID][status] != "" {
		media.Examples = describedProblemExamples(statusCode, operationErrorDescriptions[operation.OperationID][status])
		return
	}
	if status == "503" && strings.Contains(operationErrorDescriptions[operation.OperationID][status], "CHAIN_UNAVAILABLE") {
		media.Examples = map[string]*huma.Example{
			"SERVICE_UNAVAILABLE": {Summary: "Service unavailable", Value: problemExample(statusCode, code)},
			"CHAIN_UNAVAILABLE":   {Summary: "Payment network unavailable", Value: problemExample(statusCode, "CHAIN_UNAVAILABLE")},
		}
		return
	}
	media.Example = problemExample(statusCode, code)
}

func describedProblemExamples(status int, description string) map[string]*huma.Example {
	examples := make(map[string]*huma.Example)
	for _, code := range strings.FieldsFunc(description, func(r rune) bool { return r == ' ' || r == ',' || r == '.' }) {
		key := problemMessagePrefix + code + problemTitleSuffix
		if !strings.Contains(code, "_") || message.Text("en", key) == key {
			continue
		}
		examples[code] = &huma.Example{Summary: message.Text("en", key), Value: problemExample(status, code)}
	}
	return examples
}

func exampleStatus(status string) (int, string) {
	switch status {
	case "400":
		return http.StatusBadRequest, "BAD_REQUEST"
	case "403":
		return http.StatusForbidden, "FORBIDDEN"
	case "404":
		return http.StatusNotFound, "NOT_FOUND"
	case "409":
		return http.StatusConflict, "IDEMPOTENCY_KEY_IN_USE"
	case "422":
		return http.StatusUnprocessableEntity, "VALIDATION_ERROR"
	case "503":
		return http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE"
	case "default":
		return http.StatusInternalServerError, "INTERNAL_ERROR"
	default:
		return 0, ""
	}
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
	if description := operationErrorDescriptions[operation.OperationID][code]; description != "" && response.Description == http.StatusText(responseStatus(code)) && isStandardProblemMedia(response.Content[problemMediaType]) {
		response.Description = description
	}
	if code == "409" && response.Description == http.StatusText(http.StatusConflict) && isStandardProblemMedia(response.Content[problemMediaType]) {
		response.Description = "IDEMPOTENCY_KEY_IN_USE: the request is still processing or its claim was lost. Retry the same request with the same key."
	}
	common, ok := commonProblemResponses[code]
	if !ok || len(response.Headers) != 0 || len(response.Links) != 0 || len(response.Extensions) != 0 {
		return
	}
	if response.Description != http.StatusText(common.status) || len(response.Content) != 1 || !isStandardProblemMedia(response.Content[problemMediaType]) {
		return
	}
	shareProblemResponse(openapi, operation, code, response, common.name, common.description)
}

func shareProblemResponse(openapi *huma.OpenAPI, operation *huma.Operation, code string, response *huma.Response, name, description string) {
	operator := false
	if code == "401" {
		for _, security := range operation.Security {
			if _, ok := security["operatorSignature"]; ok {
				operator = true
				name = "OperatorUnauthorized"
				break
			}
		}
	}
	// Share only Huma's standard generated response; keep custom responses intact.
	if _, exists := openapi.Components.Responses[name]; !exists {
		shared := &huma.Response{Description: description, Content: response.Content}
		if code == "401" {
			media := *response.Content[problemMediaType]
			media.Examples = authenticationExamples(operator)
			shared.Content = map[string]*huma.MediaType{problemMediaType: &media}
		}
		addRequestIDHeader(shared)
		openapi.Components.Responses[name] = shared
	}
	operation.Responses[code] = &huma.Response{Ref: "#/components/responses/" + name}
}

func responseStatus(code string) int {
	switch code {
	case "400":
		return http.StatusBadRequest
	case "503":
		return http.StatusServiceUnavailable
	default:
		return 0
	}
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
	if operation.OperationID != "createPayment" && operation.OperationID != "submitPaymentTransaction" && operation.OperationID != "suggestPaymentReplacement" && operation.OperationID != "createAPIKey" && operation.OperationID != "rollAPIKey" && operation.OperationID != "createTreasuryChallenge" && operation.OperationID != "submitTreasury" && operation.OperationID != "cancelTreasury" && operation.OperationID != "operatorCreateAccount" && operation.OperationID != "operatorUpdateAccount" && operation.OperationID != "operatorRecoverKey" {
		return
	}
	addIdempotencyParameterDescription(operation)
	for _, code := range []string{"200", "201", "409"} {
		addReplayHeader(operation, code)
	}
}

func addIdempotencyParameterDescription(operation *huma.Operation) {
	for _, parameter := range operation.Parameters {
		if parameter != nil && strings.EqualFold(parameter.Name, "Idempotency-Key") {
			if parameter.Schema != nil && parameter.Schema.Description == parameter.Description {
				parameter.Schema.Description = ""
			}
			parameter.Description = strings.TrimSpace(parameter.Description + " Executed business errors replay for 24 hours; input validation, authorization, rate limits and temporary unavailability are not stored. Replayed errors retain their original language.")
		}
	}
}

func addReplayHeader(operation *huma.Operation, code string) {
	response := operation.Responses[code]
	if response == nil || response.Ref != "" {
		return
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

func authenticationExamples(operator bool) map[string]*huma.Example {
	examples := make(map[string]*huma.Example, 6)
	codes := []string{"API_KEY_MISSING", "API_KEY_INVALID", "API_KEY_EXPIRED", "UNAUTHORIZED"}
	if operator {
		codes = []string{"SIGNATURE_INVALID", "SIGNATURE_REPLAYED"}
	}
	for _, code := range codes {
		examples[code] = &huma.Example{Summary: message.Text("en", problemMessagePrefix+code+problemTitleSuffix), Value: map[string]any{
			"type": problemTypeBlank, "title": message.Text("en", problemMessagePrefix+code+problemTitleSuffix), "status": http.StatusUnauthorized,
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
	response.Description = "Access denied."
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
		response := &huma.Response{Description: "Too many requests.",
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
