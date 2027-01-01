package controller

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type fakeSharedLimits struct {
	reserveAllowed, accountAllowed bool
	reserveErr, accountErr         error
	refunds                        int
}

func (f *fakeSharedLimits) ReserveIP(context.Context, string, int) (uuid.UUID, bool, error) {
	return uuid.New(), f.reserveAllowed, f.reserveErr
}
func (f *fakeSharedLimits) FinishIP(_ context.Context, _ string, _ int, _ uuid.UUID, failed bool) error {
	if !failed {
		f.refunds++
	}
	return nil
}
func (f *fakeSharedLimits) AllowAccount(context.Context, tenancy.Scope, int, int) (bool, error) {
	return f.accountAllowed, f.accountErr
}
func TestSharedLimitsFailClosedAndRefund(t *testing.T) {
	for _, tc := range []struct {
		name, token            string
		reserve, account       bool
		reserveErr, accountErr error
		status, refunds        int
	}{
		{"success", "key", true, true, nil, nil, 404, 1}, {"bad key", "bad", true, true, nil, nil, 401, 0},
		{"ip limited", "key", false, true, nil, nil, 429, 0}, {"ip unavailable", "key", false, true, errors.New("offline"), nil, 503, 0},
		{"account limited", "key", true, false, nil, nil, 429, 1}, {"account unavailable", "key", true, false, nil, errors.New("offline"), 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shared := &fakeSharedLimits{reserveAllowed: tc.reserve, accountAllowed: tc.account, reserveErr: tc.reserveErr, accountErr: tc.accountErr}
			account := uuid.New()
			server := NewServer(nil, principalAuthenticator{"key": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Secret: true}}, func(context.Context) error { return nil })
			server.SetSharedAccountLimiter(shared)
			server.SetSharedAuthLimiter(shared)
			req := httptest.NewRequest("GET", "/v1/unknown", nil)
			req.Header.Set("Authorization", "Bearer "+tc.token)
			res, err := server.Handler().Test(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != tc.status || shared.refunds != tc.refunds {
				t.Fatalf("status=%d refunds=%d", res.StatusCode, shared.refunds)
			}
			if (tc.status == 429 || tc.status == 503) && res.Header.Get("Retry-After") != "1" {
				t.Fatal("missing Retry-After")
			}
		})
	}
}
