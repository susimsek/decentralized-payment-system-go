package controller

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

func TestAPIReferenceUsesGeneratedOpenAPI(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/docs", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !strings.Contains(response.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("reference status=%d content-type=%q", response.StatusCode, response.Header.Get("Content-Type"))
	}
	document := html.UnescapeString(string(body))
	hash := sha256.Sum256([]byte(referenceScript))
	allowedScript := "'sha256-" + base64.StdEncoding.EncodeToString(hash[:]) + "'"
	policy := response.Header.Get("Content-Security-Policy")
	if !strings.Contains(policy, "script-src "+allowedScript+" ") || !strings.Contains(document, "<script>"+referenceScript+"</script>") {
		t.Error("reference copy controls are not protected by the expected CSP hash")
	}
	for directive := range strings.SplitSeq(policy, ";") {
		if strings.HasPrefix(strings.TrimSpace(directive), "script-src ") && strings.Contains(directive, "'unsafe-inline'") {
			t.Error("reference CSP permits arbitrary inline scripts")
		}
	}
	for _, expected := range []string{`id="api-reference"`, `data-url="/openapi.json"`, `@scalar/api-reference`, `"layout":"modern"`, `"customCss":`, `"defaultHttpClient":{"clientKey":"curl","targetKey":"shell"}`, `"hideClientButton":true`, `"persistAuth":false`, `"telemetry":false`} {
		if !strings.Contains(document, expected) {
			t.Errorf("reference missing %q", expected)
		}
	}
}

func TestOpenAPIReferenceIntroduction(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Info struct {
			Description string `json:"description"`
		} `json:"info"`
		Servers []struct {
			URL string `json:"url"`
		} `json:"servers"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Servers) != 1 || doc.Servers[0].URL != "/" {
		t.Fatalf("OpenAPI servers = %#v, want the current origin", doc.Servers)
	}
	if strings.Contains(doc.Info.Description, "## Expanding responses") {
		t.Error("reference includes an unsupported operation")
	}
	for _, heading := range []string{"Introduction", "Authentication", "Errors", "Idempotent requests", "Pagination", "Request IDs", "Versioning", "Enums", "Payment lifecycle"} {
		_, section, found := strings.Cut(doc.Info.Description, "## "+heading+"\n")
		if !found {
			t.Errorf("reference introduction missing %q", heading)
			continue
		}
		section, _, _ = strings.Cut(section, "\n## ")
		if !strings.Contains(section, "\n    ") {
			t.Errorf("reference section %q has no example", heading)
		}
	}
}

func TestReferenceDocumentsProblemAttributesAndAuthentication(t *testing.T) {
	for _, field := range []string{"type", "title", "status", "detail", "code", "timestamp", "violations"} {
		if !strings.Contains(referenceIntroduction, "| `"+field+"` |") {
			t.Errorf("reference missing Problem attribute %q", field)
		}
	}
	_, violations, found := strings.Cut(referenceIntroduction, "**Violation attributes**")
	if !found {
		t.Fatal("reference missing violation attributes")
	}
	violations, _, _ = strings.Cut(violations, "**HTTP status codes**")
	for _, field := range []string{"field", "code", "message"} {
		if !strings.Contains(violations, "| `"+field+"` |") {
			t.Errorf("reference missing violation attribute %q", field)
		}
	}
	for _, term := range []string{"bearerAuth", "Bearer Token", "Test Request", "Send Request"} {
		if !strings.Contains(referenceIntroduction, term) {
			t.Errorf("reference missing %q", term)
		}
	}
}

func TestReferenceDocumentsErrorAndViolationCodes(t *testing.T) {
	_, errorTable, found := strings.Cut(referenceIntroduction, "**Error codes**")
	if !found {
		t.Fatal("reference missing error codes")
	}
	errorTable, violationTable, found := strings.Cut(errorTable, "**Violation codes**")
	if !found {
		t.Fatal("reference missing violation codes")
	}
	violationTable, _, _ = strings.Cut(violationTable, "## Idempotent requests")
	for _, code := range []string{"API_KEY_MISSING", "API_KEY_INVALID", "API_KEY_EXPIRED", "PERMISSION_DENIED", "TESTMODE_CHARGES_ONLY", "IDEMPOTENCY_KEY_REUSED", "IDEMPOTENCY_KEY_IN_USE", "PAYMENT_EXPIRED", "PAYMENT_UNEXPECTED_STATE", "TRANSACTION_NOT_FOUND", "TRANSACTION_ALREADY_USED", "TREASURY_NOT_SET", "TREASURY_DESTINATION_MISMATCH", "TREASURY_CHALLENGE_INVALID", "TREASURY_CHALLENGE_EXPIRED", "TREASURY_CHALLENGE_USED", "TREASURY_PROOF_INVALID", "TREASURY_CHANGE_PENDING", "TREASURY_UNCHANGED", "TREASURY_UNEXPECTED_STATE", "API_KEY_INACTIVE", "LAST_API_KEY", "SIGNATURE_INVALID", "SIGNATURE_REPLAYED", "CHAIN_FROZEN", "CHAIN_UNAVAILABLE", "RATE_LIMIT", "INTERNAL_ERROR", "SERVICE_UNAVAILABLE", "VALIDATION_ERROR"} {
		if !strings.Contains(errorTable, "`"+code+"`") {
			t.Errorf("error table missing %s", code)
		}
	}
	for _, code := range []string{"REQUIRED", "EMPTY", "INVALID_VALUE", "AMOUNT_TOO_SMALL", "AMOUNT_TOO_LARGE"} {
		if !strings.Contains(violationTable, "| `"+code+"` |") {
			t.Errorf("violation table missing %s", code)
		}
	}
}

func TestOpenAPIOperationErrorDescriptions(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Description string `json:"description"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, method, status, code string }{
		{"/v1/payments", "post", "400", "TREASURY_NOT_SET"},
		{"/v1/payments/{id}/transaction", "post", "400", "PAYMENT_EXPIRED"},
		{"/v1/payments/{id}/transaction", "post", "503", "CHAIN_UNAVAILABLE"},
		{"/v1/payments", "post", "409", "IDEMPOTENCY_KEY_IN_USE"},
		{"/v1/payments/{id}/replacement", "post", "400", "IDEMPOTENCY_KEY_REUSED"},
		{"/v1/payments/{id}/replacement", "post", "409", "IDEMPOTENCY_KEY_IN_USE"},
		{"/v1/api_keys/{id}/roll", "post", "400", "API_KEY_INACTIVE"},
		{"/v1/treasuries", "post", "400", "TREASURY_CHALLENGE_USED"},
	} {
		if got := doc.Paths[tc.path][tc.method].Responses[tc.status].Description; !strings.Contains(got, tc.code) {
			t.Errorf("%s %s %s description %q missing %s", tc.method, tc.path, tc.status, got, tc.code)
		}
	}
}

type exampleResponse struct {
	Ref     string `json:"$ref"`
	Content map[string]struct {
		Example  map[string]any `json:"example"`
		Examples map[string]struct {
			Value map[string]any `json:"value"`
		} `json:"examples"`
	} `json:"content"`
}

type errorExampleDocument struct {
	Paths map[string]map[string]struct {
		Responses map[string]exampleResponse `json:"responses"`
	} `json:"paths"`
	Components struct {
		Responses map[string]exampleResponse `json:"responses"`
	} `json:"components"`
}

func TestOpenAPIErrorResponsesHaveRealisticExamples(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()

	var doc errorExampleDocument
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range doc.Paths {
		for method, operation := range methods {
			for status, response := range operation.Responses {
				checkProblemExamples(t, doc, path, method, status, response)
			}
		}
	}
}

func checkProblemExamples(t *testing.T, doc errorExampleDocument, path, method, status string, response exampleResponse) {
	t.Helper()
	if status != "default" && (len(status) != 3 || status[0] < '4') {
		return
	}
	if name, ok := strings.CutPrefix(response.Ref, "#/components/responses/"); ok {
		response = doc.Components.Responses[name]
	}
	media := response.Content[problemMediaType]
	examples := []map[string]any{}
	if media.Example != nil {
		examples = append(examples, media.Example)
	}
	for _, example := range media.Examples {
		examples = append(examples, example.Value)
	}
	if len(examples) == 0 {
		t.Errorf("%s %s %s has no Problem example", method, path, status)
	}
	for _, example := range examples {
		checkProblemExample(t, path, method, status, example)
	}
}

func checkProblemExample(t *testing.T, path, method, status string, example map[string]any) {
	t.Helper()
	wantStatus := status
	if status == "default" {
		wantStatus = "500"
	}
	if fmt.Sprint(example["status"]) != wantStatus || example["type"] != "about:blank" {
		t.Errorf("%s %s %s invalid example: %#v", method, path, status, example)
	}
	for _, field := range []string{"code", "title", "detail", "timestamp"} {
		if value, ok := example[field].(string); !ok || value == "" {
			t.Errorf("%s %s %s missing example %s: %#v", method, path, status, field, example)
		}
	}
	if _, extra := example["additionalProperty"]; extra {
		t.Errorf("%s %s %s has a placeholder property", method, path, status)
	}
}

func TestOpenAPIProblemAttributeDescriptions(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for schema, fields := range map[string][]string{
		"Problem":   {"type", "title", "status", "detail", "code", "timestamp", "violations"},
		"Violation": {"field", "code", "message"},
	} {
		for _, field := range fields {
			if doc.Components.Schemas[schema].Properties[field].Description == "" {
				t.Errorf("%s.%s is missing a description", schema, field)
			}
		}
	}
}

func TestOpenAPIPaymentFieldDescriptions(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for schema, fields := range map[string][]string{
		"PaymentInputBody": {"payerAddress", "recipientAddress", "amountWei"},
		"PaymentResponse":  {"id", "chainId", "payerAddress", "recipientAddress", "amountWei", "status", "finalized", "transactionHash", "expiresAt", "createdAt", "updatedAt"},
	} {
		for _, field := range fields {
			if doc.Components.Schemas[schema].Properties[field].Description == "" {
				t.Errorf("%s.%s is missing a description", schema, field)
			}
		}
	}
}

type requestExampleDocument struct {
	Paths map[string]map[string]struct {
		RequestBody struct {
			Content map[string]struct {
				Example map[string]any `json:"example"`
				Schema  struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"content"`
		} `json:"requestBody"`
	} `json:"paths"`
	Components struct {
		Schemas map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		} `json:"schemas"`
	} `json:"components"`
}

func TestOpenAPIRequestExamplesMatchBodySchemas(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc requestExampleDocument
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range doc.Paths {
		for method := range methods {
			checkRequestExample(t, doc, path, method)
		}
	}
}

func checkRequestExample(t *testing.T, doc requestExampleDocument, path, method string) {
	t.Helper()
	media, ok := doc.Paths[path][method].RequestBody.Content["application/json"]
	if !ok {
		return
	}
	if len(media.Example) == 0 {
		t.Errorf("%s %s has no request example", method, path)
		return
	}
	name := strings.TrimPrefix(media.Schema.Ref, "#/components/schemas/")
	schema, ok := doc.Components.Schemas[name]
	if !ok {
		t.Errorf("%s %s has an unresolved request schema %q", method, path, media.Schema.Ref)
		return
	}
	for field := range media.Example {
		if _, ok := schema.Properties[field]; !ok {
			t.Errorf("%s %s example includes undocumented field %q", method, path, field)
		}
	}
	for _, field := range schema.Required {
		if _, ok := media.Example[field]; !ok {
			t.Errorf("%s %s example omits required field %q", method, path, field)
		}
	}
}

func TestOpenAPIPaymentExampleMatchesPendingState(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Examples []any `json:"examples"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	properties := doc.Components.Schemas["PaymentResponse"].Properties
	finalized, amount := properties["finalized"].Examples, properties["amountWei"].Examples
	if len(finalized) != 1 || finalized[0] != false || len(amount) != 1 || amount[0] != "1000000000000000000" {
		t.Fatalf("payment examples: finalized = %v, amount = %v", finalized, amount)
	}
}

type defaultProblemDocument struct {
	Paths map[string]map[string]struct {
		Responses map[string]json.RawMessage `json:"responses"`
	} `json:"paths"`
	Components struct {
		Responses map[string]struct {
			Content map[string]struct {
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"content"`
		} `json:"responses"`
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
}

func TestOpenAPIDocumentsSharedDefaultProblem(t *testing.T) {
	server := newTestServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("OpenAPI status = %d", response.StatusCode)
	}
	var doc defaultProblemDocument
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct {
		path, method, success string
		errors                []string
	}{
		{"/v1/payments", "post", "201", []string{"400", "401", "403", "409", "422", "503"}},
		{"/v1/payments/{id}", "get", "200", []string{"400", "401", "403", "404", "422", "503"}},
		{"/v1/payments/{id}/deposits", "get", "200", []string{"400", "401", "403", "404", "422", "503"}},
		{"/v1/payments/{id}/transaction", "post", "200", []string{"400", "401", "403", "404", "409", "422", "503"}},
		{"/v1/payments/{id}/transactions", "post", "202", []string{"400", "401", "403", "404", "422", "503"}},
		{"/v1/api_keys", "get", "200", []string{"401", "403", "503"}},
		{"/v1/api_keys", "post", "200", []string{"400", "401", "403", "409", "422", "503"}},
		{"/v1/api_keys/{id}", "get", "200", []string{"401", "403", "404", "422", "503"}},
		{"/v1/api_keys/{id}", "delete", "204", []string{"400", "401", "403", "404", "422", "503"}},
		{"/v1/api_keys/{id}/roll", "post", "200", []string{"400", "401", "403", "404", "409", "422", "503"}},
	} {
		responses := doc.Paths[route.path][route.method].Responses
		var defaultResponse struct {
			Ref string `json:"$ref"`
		}
		if err := json.Unmarshal(responses["default"], &defaultResponse); err != nil || defaultResponse.Ref != "#/components/responses/Problem" {
			t.Errorf("%s %s default = %s", route.method, route.path, responses["default"])
		}
		for _, code := range append([]string{route.success}, route.errors...) {
			if len(responses[code]) == 0 {
				t.Errorf("%s %s missing response %s", route.method, route.path, code)
			}
		}
	}
	for path, methods := range doc.Paths {
		for method := range methods {
			checkDefaultResponses(t, doc, path, method)
		}
	}
	media := doc.Components.Responses["Problem"].Content["application/problem+json"]
	if media.Schema.Ref != "#/components/schemas/Problem" || len(doc.Components.Schemas["Problem"]) == 0 {
		t.Fatalf("shared Problem Details schema not registered: %#v", media.Schema)
	}
}

func checkDefaultResponses(t *testing.T, doc defaultProblemDocument, path, method string) {
	t.Helper()
	responses := doc.Paths[path][method].Responses
	if _, exists := responses["500"]; exists {
		t.Errorf("%s %s has a redundant 500 response", method, path)
	}
	if len(responses["default"]) == 0 {
		t.Errorf("%s %s is missing its default response", method, path)
	}
	if raw, exists := responses["503"]; exists {
		var unavailable struct {
			Headers map[string]json.RawMessage `json:"headers"`
		}
		if err := json.Unmarshal(raw, &unavailable); err != nil || len(unavailable.Headers["Retry-After"]) == 0 {
			t.Errorf("%s %s 503 missing Retry-After: %s", method, path, raw)
		}
	}
}

func TestOpenAPIDocumentsBearerAPIKey(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Components struct {
			SecuritySchemes map[string]struct {
				Type   string `json:"type"`
				Scheme string `json:"scheme"`
			} `json:"securitySchemes"`
		} `json:"components"`
		Paths map[string]map[string]struct {
			Security []map[string][]string `json:"security"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	scheme := doc.Components.SecuritySchemes["bearerAuth"]
	if scheme.Type != "http" || scheme.Scheme != "bearer" {
		t.Fatalf("security scheme = %#v", scheme)
	}
	for _, route := range []struct{ path, method string }{
		{"/v1/payments", "post"}, {"/v1/payments/{id}", "get"}, {"/v1/payments/{id}/deposits", "get"}, {"/v1/payments/{id}/transaction", "post"},
		{"/v1/api_keys", "get"}, {"/v1/api_keys", "post"}, {"/v1/api_keys/{id}", "get"}, {"/v1/api_keys/{id}", "delete"}, {"/v1/api_keys/{id}/roll", "post"},
	} {
		security := doc.Paths[route.path][route.method].Security
		if len(security) != 1 || security[0]["bearerAuth"] == nil {
			t.Errorf("%s %s security = %#v", route.method, route.path, security)
		}
	}
}

func TestOpenAPIDocumentsHintWithoutIdempotency(t *testing.T) {
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }).Handler()
	res, err := app.Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name string `json:"name"`
			} `json:"parameters"`
			Responses map[string]struct {
				Headers map[string]json.RawMessage `json:"headers"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(res.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	op := doc.Paths["/v1/payments/{id}/transactions"]["post"]
	if _, ok := op.Responses["202"]; !ok {
		t.Fatal("missing 202 response")
	}
	for _, p := range op.Parameters {
		if strings.EqualFold(p.Name, "Idempotency-Key") {
			t.Fatal("hint must not declare idempotency")
		}
	}
	if _, ok := op.Responses["202"].Headers["Idempotent-Replayed"]; ok {
		t.Fatal("hint must not declare replay")
	}
}

func TestOpenAPIDocumentsRequestIDOnResponses(t *testing.T) {
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }).Handler()
	response, err := app.Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	type documentedResponse struct {
		Ref     string                     `json:"$ref"`
		Headers map[string]json.RawMessage `json:"headers"`
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]documentedResponse `json:"responses"`
		} `json:"paths"`
		Components struct {
			Responses map[string]documentedResponse `json:"responses"`
		} `json:"components"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ path, method string }{
		{"/v1/payments", "post"}, {"/v1/payments/{id}", "get"}, {"/v1/payments/{id}/transaction", "post"},
		{"/v1/api_keys", "get"}, {"/v1/api_keys", "post"}, {"/v1/api_keys/{id}", "get"}, {"/v1/api_keys/{id}", "delete"}, {"/v1/api_keys/{id}/roll", "post"},
	} {
		for code, item := range doc.Paths[route.path][route.method].Responses {
			if item.Ref != "" {
				item = doc.Components.Responses[strings.TrimPrefix(item.Ref, "#/components/responses/")]
			}
			if len(item.Headers["Request-Id"]) == 0 {
				t.Errorf("%s %s response %s missing Request-Id", route.method, route.path, code)
			}
		}
	}
}

type idempotencyDocument struct {
	Paths map[string]map[string]struct {
		Parameters []struct {
			Name, In, Description string
			Required              bool
			Schema                struct{ Description string } `json:"schema"`
		} `json:"parameters"`
		Responses map[string]struct {
			Headers map[string]json.RawMessage `json:"headers"`
		} `json:"responses"`
	} `json:"paths"`
}

func TestOpenAPIDocumentsOptionalIdempotencyAndReplay(t *testing.T) {
	server := newTestServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc idempotencyDocument
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ path, status string }{{"/v1/payments", "201"}, {"/v1/payments/{id}/transaction", "200"}, {"/v1/api_keys", "200"}, {"/v1/api_keys/{id}/roll", "200"}} {
		checkIdempotencyDocumentation(t, doc, route.path, route.status)
	}
}

func checkIdempotencyDocumentation(t *testing.T, doc idempotencyDocument, path, status string) {
	t.Helper()
	op := doc.Paths[path]["post"]
	found := false
	for _, param := range op.Parameters {
		if param.Name != "Idempotency-Key" || param.In != "header" {
			continue
		}
		found = true
		if param.Required {
			t.Errorf("%s key is required", path)
		}
		if param.Schema.Description != "" && strings.Contains(param.Description, param.Schema.Description) {
			t.Errorf("%s key description is duplicated in its schema", path)
		}
	}
	if !found || len(op.Responses[status].Headers["Idempotent-Replayed"]) == 0 {
		t.Errorf("%s missing idempotency documentation", path)
	}
}

func TestAddDefaultProblemPreservesExplicitResponses(t *testing.T) {
	explicit := &huma.Response{Description: "Custom default"}
	serverError := &huma.Response{Description: "Explicit server error"}
	op := &huma.Operation{Responses: map[string]*huma.Response{"default": explicit, "500": serverError}}
	addDefaultProblem(nil, op)
	if op.Responses["default"] != explicit || op.Responses["500"] != serverError {
		t.Fatalf("explicit responses changed: %#v", op.Responses)
	}
}

type openAPIDocument struct {
	Paths map[string]map[string]struct {
		Parameters []struct {
			Ref string `json:"$ref"`
		} `json:"parameters"`
		Responses map[string]json.RawMessage `json:"responses"`
	} `json:"paths"`
	Components struct {
		Parameters map[string]struct {
			Name    string `json:"name"`
			In      string `json:"in"`
			Example string `json:"example"`
		} `json:"parameters"`
		Responses map[string]struct {
			Content map[string]struct {
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"content"`
		} `json:"responses"`
	} `json:"components"`
}

func TestOpenAPIDocumentsLanguageAndValidationExample(t *testing.T) {
	server := newTestServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	app := server.Handler()
	response, err := app.Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc openAPIDocument
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	assertLanguageAndResponses(t, doc)

	var validation struct {
		Content map[string]struct {
			Examples map[string]struct {
				Value struct {
					Code       string `json:"code"`
					Violations []struct {
						Field   string `json:"field"`
						Code    string `json:"code"`
						Message string `json:"message"`
					} `json:"violations"`
				} `json:"value"`
			} `json:"examples"`
		} `json:"content"`
	}
	create := doc.Paths["/v1/payments"]["post"]
	if err := json.Unmarshal(create.Responses["422"], &validation); err != nil {
		t.Fatal(err)
	}
	example := validation.Content["application/problem+json"].Examples["validationError"].Value
	request := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(`{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"0"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
	request.Header.Set("Idempotency-Key", "payment-example")
	actual, err := app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = actual.Body.Close() }()
	var problem Problem
	if err := json.NewDecoder(actual.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if actual.StatusCode != http.StatusUnprocessableEntity || len(example.Violations) != 1 || len(problem.Violations) != 1 {
		t.Fatalf("validation example = %#v, response = %#v", example, problem)
	}
	want := example.Violations[0]
	got := problem.Violations[0]
	if example.Code != problem.Code || want.Field != got.Field || want.Code != got.Code || want.Message != got.Message {
		t.Fatalf("example = %#v, response = %#v", example, problem)
	}
	assertOtherValidationExamples(t, app, doc)
}

func assertOtherValidationExamples(t *testing.T, app *fiber.App, doc openAPIDocument) {
	t.Helper()
	for _, tc := range []struct {
		path, method, target, body string
	}{
		{"/v1/payments/{id}", "get", "/v1/payments/not-a-uuid", ""},
		{"/v1/payments/{id}/transaction", "post", "/v1/payments/00000000-0000-0000-0000-000000000001/transaction", `{"transactionHash":"0x` + strings.Repeat("z", 64) + `"}`},
		{"/v1/api_keys", "get", "/v1/api_keys?limit=0", ""},
		{"/v1/treasuries", "get", "/v1/treasuries?chainId=0", ""},
	} {
		var validation struct {
			Content map[string]struct {
				Examples map[string]struct {
					Value Problem `json:"value"`
				} `json:"examples"`
			} `json:"content"`
		}
		if err := json.Unmarshal(doc.Paths[tc.path][tc.method].Responses["422"], &validation); err != nil {
			t.Fatal(err)
		}
		example := validation.Content["application/problem+json"].Examples["validationError"].Value
		request := httptest.NewRequest(strings.ToUpper(tc.method), tc.target, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "Bearer "+controllerAPIKey)
		actual, err := app.Test(request)
		if err != nil {
			t.Fatal(err)
		}
		var problem Problem
		err = json.NewDecoder(actual.Body).Decode(&problem)
		_ = actual.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if actual.StatusCode != http.StatusUnprocessableEntity || len(example.Violations) != 1 || len(problem.Violations) != 1 {
			t.Errorf("%s: example = %#v, response = %#v", tc.path, example, problem)
			continue
		}
		want, got := example.Violations[0], problem.Violations[0]
		if example.Code != problem.Code || want.Field != got.Field || want.Code != got.Code || want.Message != got.Message {
			t.Errorf("%s: example = %#v, response = %#v", tc.path, example, problem)
		}
	}
}

func assertLanguageAndResponses(t *testing.T, doc openAPIDocument) {
	t.Helper()
	language := doc.Components.Parameters["AcceptLanguage"]
	if language.Name != "Accept-Language" || language.In != "header" || language.Example != "en" {
		t.Fatalf("language parameter = %#v", language)
	}
	for _, route := range []struct{ path, method string }{{"/v1/payments", "post"}, {"/v1/payments/{id}", "get"}, {"/v1/payments/{id}/transaction", "post"}} {
		op := doc.Paths[route.path][route.method]
		found := false
		for _, param := range op.Parameters {
			if param.Ref == "#/components/parameters/AcceptLanguage" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s %s has no Accept-Language parameter", route.method, route.path)
		}
		var unauthorized struct {
			Ref string `json:"$ref"`
		}
		if err := json.Unmarshal(op.Responses["401"], &unauthorized); err != nil || unauthorized.Ref != "#/components/responses/Unauthorized" {
			t.Errorf("%s %s unauthorized response = %s", route.method, route.path, op.Responses["401"])
		}
	}
	if got := doc.Components.Responses["Unauthorized"].Content["application/problem+json"].Schema.Ref; got != "#/components/schemas/Problem" {
		t.Fatalf("unauthorized schema = %q", got)
	}

}

func TestCustomizeOperationPreservesCustomResponses(t *testing.T) {
	custom := &huma.Response{Description: "Custom", Content: map[string]*huma.MediaType{"application/problem+json": {Schema: &huma.Schema{Ref: "#/components/schemas/Problem"}}}}
	serverError := &huma.Response{Description: "Custom server error"}
	op := &huma.Operation{OperationID: "createPayment", Responses: map[string]*huma.Response{"400": custom, "500": serverError}}
	api := &huma.OpenAPI{Components: &huma.Components{Responses: map[string]*huma.Response{}}}
	customizeOperation(api, op)
	if op.Responses["400"] != custom {
		t.Fatal("custom 400 response was replaced")
	}
	if op.Responses["500"] != serverError {
		t.Fatal("custom 500 response was removed")
	}
}

func TestOpenAPIDocumentsAPIKeyErrorCodes(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Info struct {
			Description string `json:"description"`
		} `json:"info"`
		Components struct {
			Responses map[string]struct {
				Description string `json:"description"`
				Content     map[string]struct {
					Examples map[string]struct {
						Value struct {
							Code   string `json:"code"`
							Status int    `json:"status"`
						} `json:"value"`
					} `json:"examples"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"components"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	description := doc.Components.Responses["Unauthorized"].Description
	if description != "Authentication failed." {
		t.Errorf("401 description = %q", description)
	}
	for _, entry := range []struct{ response, code string }{
		{"Unauthorized", "API_KEY_MISSING"}, {"Unauthorized", "API_KEY_INVALID"}, {"Unauthorized", "API_KEY_EXPIRED"},
		{"OperatorUnauthorized", "SIGNATURE_INVALID"}, {"OperatorUnauthorized", "SIGNATURE_REPLAYED"},
	} {
		code := entry.code
		if !strings.Contains(doc.Info.Description, code) {
			t.Errorf("error reference missing %s", code)
		}
		example := doc.Components.Responses[entry.response].Content["application/problem+json"].Examples[code].Value
		if example.Code != code || example.Status != http.StatusUnauthorized {
			t.Errorf("401 example %s = %#v", code, example)
		}
	}
	if _, exists := doc.Components.Responses["Unauthorized"].Content[problemMediaType].Examples["SIGNATURE_INVALID"]; exists {
		t.Error("merchant authentication includes an operator signature example")
	}
	if _, exists := doc.Components.Responses["OperatorUnauthorized"].Content[problemMediaType].Examples["API_KEY_INVALID"]; exists {
		t.Error("operator authentication includes a merchant key example")
	}
}

func TestOpenAPIDocumentsTreasuryErrors(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, code string }{
		{"/v1/payments", "TREASURY_NOT_SET"}, {"/v1/payments", "TREASURY_DESTINATION_MISMATCH"},
		{"/v1/treasuries/challenge", "TREASURY_CHALLENGE_INVALID"}, {"/v1/treasuries", "TREASURY_PROOF_INVALID"},
		{"/v1/treasuries", "TREASURY_CHALLENGE_EXPIRED"}, {"/v1/treasuries", "TREASURY_CHALLENGE_USED"},
		{"/v1/treasuries", "TREASURY_CHANGE_PENDING"}, {"/v1/treasuries", "TREASURY_UNCHANGED"},
		{"/v1/treasuries/{id}/cancel", "TREASURY_UNEXPECTED_STATE"},
	} {
		if !strings.Contains(doc.Paths[tc.path]["post"].Description, tc.code) {
			t.Errorf("%s missing %s", tc.path, tc.code)
		}
	}
}

func TestOpenAPIDocumentsOperatorRetryAndLastKeyErrors(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
			Responses   map[string]struct {
				Headers map[string]json.RawMessage `json:"headers"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/admin/accounts", "/v1/admin/accounts/{account}", "/v1/admin/accounts/{account}/api_keys"} {
		responses := doc.Paths[path]["post"].Responses
		if _, ok := responses["409"]; !ok {
			t.Errorf("%s missing 409", path)
		}
		for _, status := range []string{"200", "409"} {
			if len(responses[status].Headers["Idempotent-Replayed"]) == 0 {
				t.Errorf("%s %s missing idempotent replay header", path, status)
			}
		}
	}
	if !strings.Contains(doc.Paths["/v1/api_keys/{id}"]["delete"].Description, "LAST_API_KEY") {
		t.Error("key revocation does not document LAST_API_KEY")
	}
	if !strings.Contains(doc.Paths["/v1/api_keys/{id}/roll"]["post"].Description, "API_KEY_INACTIVE") {
		t.Error("key rotation does not document API_KEY_INACTIVE")
	}
}

func TestOpenAPIDocumentsPermissionDenied(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Description string `json:"description"`
				Content     map[string]struct {
					Examples map[string]struct {
						Value struct {
							Code   string `json:"code"`
							Status int    `json:"status"`
						} `json:"value"`
					} `json:"examples"`
				} `json:"content"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/payments", "/v1/api_keys", "/v1/treasuries/challenge"} {
		result := doc.Paths[path]["post"].Responses["403"]
		example := result.Content["application/problem+json"].Examples["permissionDenied"].Value
		if result.Description != "Access denied." || example.Code != "PERMISSION_DENIED" || example.Status != http.StatusForbidden {
			t.Errorf("%s: description %q example %+v", path, result.Description, example)
		}
		liveExample := result.Content["application/problem+json"].Examples["testmodeChargesOnly"].Value
		if liveExample.Code != "TESTMODE_CHARGES_ONLY" || liveExample.Status != http.StatusForbidden {
			t.Errorf("%s: description %q live example %+v", path, result.Description, liveExample)
		}
	}
}
