package service

import (
	"errors"
	"strings"
	"testing"
)

func TestAmountWeiValidationBoundaries(t *testing.T) {
	tests := []struct{ name, amount, code string }{
		{"minimum", "1", ""},
		{"maximum", MaxAmountWei, ""},
		{"below zero", "-1", "AMOUNT_TOO_SMALL"},
		{"zero", "0", "AMOUNT_TOO_SMALL"},
		{"huge negative", "-" + strings.Repeat("9", 100), "AMOUNT_TOO_SMALL"},
		{"above maximum", "115792089237316195423570985008687907853269984665640564039457584007913129639936", "AMOUNT_TOO_LARGE"},
		{"too many digits", strings.Repeat("9", 79), "AMOUNT_TOO_LARGE"},
		{"empty", "", "INVALID_VALUE"},
		{"leading zero", "01", "INVALID_VALUE"},
		{"negative zero", "-0", "INVALID_VALUE"},
		{"decimal", "1.0", "INVALID_VALUE"},
		{"plus sign", "+1", "INVALID_VALUE"},
		{"whitespace", " 1", "INVALID_VALUE"},
		{"minus only", "-", "INVALID_VALUE"},
		{"non-ascii", "١", "INVALID_VALUE"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := AmountWeiValidationCode(tc.amount); got != tc.code {
				t.Fatalf("code = %q, want %q", got, tc.code)
			}
			input := CreatePayment{IdempotencyKey: "test-key", Payer: testPayer, Recipient: testRecipient, AmountWei: tc.amount}
			err := validateCreatePayment(input)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("valid amount: %v", err)
				}
				return
			}
			var field *FieldError
			if !errors.As(err, &field) || field.Field != "amountWei" || field.Code != tc.code {
				t.Fatalf("error = %#v", err)
			}
		})
	}
}
