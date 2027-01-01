package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAPIDocumentsVerifiedReorgedStatus(t *testing.T) {
	app := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil }).Handler()
	response, err := app.Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct {
					Description string   `json:"description"`
					Enum        []string `json:"enum"`
				} `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	status := doc.Components.Schemas["PaymentResponse"].Properties["status"]
	if !strings.Contains(status.Description, "finalized replacement") {
		t.Fatalf("status description = %q", status.Description)
	}
	found := false
	for _, value := range status.Enum {
		found = found || value == "reorged"
	}
	if !found {
		t.Fatalf("reorged status missing from schema: %#v", status.Enum)
	}
}
