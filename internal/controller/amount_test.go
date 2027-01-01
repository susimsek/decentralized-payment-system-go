package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/susimsek/decentralized-payment-system-go/internal/service"
)

type amountBoundaryCase struct {
	name, amount, code, en, tr string
	valid                      bool
}

func TestAmountWeiHTTPValidationBoundaries(t *testing.T) {
	tests := []amountBoundaryCase{
		{"minimum", "1", "", "", "", true},
		{"maximum", service.MaxAmountWei, "", "", "", true},
		{"zero", "0", "AMOUNT_TOO_SMALL", "Amount must be at least 1 wei.", "Tutar en az 1 wei olmalıdır.", false},
		{"negative", "-1", "AMOUNT_TOO_SMALL", "Amount must be at least 1 wei.", "Tutar en az 1 wei olmalıdır.", false},
		{"huge negative", "-" + strings.Repeat("9", 100), "AMOUNT_TOO_SMALL", "Amount must be at least 1 wei.", "Tutar en az 1 wei olmalıdır.", false},
		{"maximum plus one", "115792089237316195423570985008687907853269984665640564039457584007913129639936", "AMOUNT_TOO_LARGE", "Amount must not exceed the uint256 maximum.", "Tutar uint256 üst sınırını aşmamalıdır.", false},
		{"79 digits", strings.Repeat("9", 79), "AMOUNT_TOO_LARGE", "Amount must not exceed the uint256 maximum.", "Tutar uint256 üst sınırını aşmamalıdır.", false},
		{"invalid decimal", "1.5", "INVALID_VALUE", "Amount must be a positive integer in the asset's smallest unit.", "Tutar, varlığın en küçük biriminde pozitif bir tam sayı olmalıdır.", false},
		{"leading zero", "01", "INVALID_VALUE", "Amount must be a positive integer in the asset's smallest unit.", "Tutar, varlığın en küçük biriminde pozitif bir tam sayı olmalıdır.", false},
	}
	for _, tc := range tests {
		for _, lang := range []string{"en", "tr"} {
			t.Run(tc.name+"/"+lang, func(t *testing.T) {
				assertAmountBoundary(t, tc, lang)
			})
		}
	}
}

func assertAmountBoundary(t *testing.T, tc amountBoundaryCase, lang string) {
	t.Helper()
	app := newTestServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }).Handler()
	body := `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":"` + tc.amount + `"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", lang)
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if tc.valid {
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("valid status=%d", res.StatusCode)
		}
		return
	}
	var problem Problem
	if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	wantMessage := tc.en
	if lang == "tr" {
		wantMessage = tc.tr
	}
	if res.StatusCode != 422 || res.Header.Get("Content-Type") != "application/problem+json" || problem.Code != "VALIDATION_ERROR" || len(problem.Violations) != 1 || problem.Violations[0].Field != "amountWei" || problem.Violations[0].Code != tc.code || problem.Violations[0].Message != wantMessage {
		t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
	}
}

func TestAmountWeiRejectsNonString(t *testing.T) {
	app := newTestServer(service.NewPayments(newControllerStore(), &controllerChain{}, 31337, 2), controllerAPIKey, func(context.Context) error { return nil }).Handler()
	body := `{"payerAddress":"0x1111111111111111111111111111111111111111","recipientAddress":"0x2222222222222222222222222222222222222222","amountWei":-1}`
	req := httptest.NewRequest(http.MethodPost, "/v1/payments", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+controllerAPIKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var problem Problem
	if err := json.NewDecoder(res.Body).Decode(&problem); err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 422 || problem.Code != "VALIDATION_ERROR" || len(problem.Violations) != 1 || problem.Violations[0].Code != "INVALID_VALUE" {
		t.Fatalf("status=%d problem=%#v", res.StatusCode, problem)
	}
}
