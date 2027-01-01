package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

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
	var doc struct {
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
	media := doc.Components.Responses["Problem"].Content["application/problem+json"]
	if media.Schema.Ref != "#/components/schemas/Problem" || len(doc.Components.Schemas["Problem"]) == 0 {
		t.Fatalf("shared Problem Details schema not registered: %#v", media.Schema)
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

func TestOpenAPIDocumentsOptionalIdempotencyAndReplay(t *testing.T) {
	server := newTestServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name, In string
				Required bool
			} `json:"parameters"`
			Responses map[string]struct {
				Headers map[string]json.RawMessage `json:"headers"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ path, status string }{{"/v1/payments", "201"}, {"/v1/payments/{id}/transaction", "200"}, {"/v1/api_keys", "200"}, {"/v1/api_keys/{id}/roll", "200"}} {
		op := doc.Paths[route.path]["post"]
		found := false
		for _, param := range op.Parameters {
			if param.Name == "Idempotency-Key" && param.In == "header" {
				found = true
				if param.Required {
					t.Errorf("%s key is required", route.path)
				}
			}
		}
		if !found || len(op.Responses[route.status].Headers["Idempotent-Replayed"]) == 0 {
			t.Errorf("%s missing idempotency documentation", route.path)
		}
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
	op := &huma.Operation{OperationID: "createPayment", Responses: map[string]*huma.Response{"400": custom}}
	api := &huma.OpenAPI{Components: &huma.Components{Responses: map[string]*huma.Response{}}}
	customizeOperation(api, op)
	if op.Responses["400"] != custom {
		t.Fatal("custom 400 response was replaced")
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
	for _, code := range []string{"API_KEY_MISSING", "API_KEY_INVALID", "API_KEY_EXPIRED", "SIGNATURE_INVALID", "SIGNATURE_REPLAYED"} {
		if !strings.Contains(description, code) {
			t.Errorf("401 description missing %s: %q", code, description)
		}
		example := doc.Components.Responses["Unauthorized"].Content["application/problem+json"].Examples[code].Value
		if example.Code != code || example.Status != http.StatusUnauthorized {
			t.Errorf("401 example %s = %#v", code, example)
		}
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
		if !strings.Contains(result.Description, "PERMISSION_DENIED") || example.Code != "PERMISSION_DENIED" || example.Status != http.StatusForbidden {
			t.Errorf("%s: description %q example %+v", path, result.Description, example)
		}
		liveExample := result.Content["application/problem+json"].Examples["testmodeChargesOnly"].Value
		if !strings.Contains(result.Description, "TESTMODE_CHARGES_ONLY") || liveExample.Code != "TESTMODE_CHARGES_ONLY" || liveExample.Status != http.StatusForbidden {
			t.Errorf("%s: description %q live example %+v", path, result.Description, liveExample)
		}
	}
}
