package controller

import (
	"context"
	"crypto/subtle"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type testAuthenticator struct{ key string }

func (a testAuthenticator) Authenticate(_ context.Context, key string) (tenancy.Principal, error) {
	if subtle.ConstantTimeCompare([]byte(a.key), []byte(key)) != 1 {
		return tenancy.Principal{}, tenancy.ErrInvalidCredential
	}
	return tenancy.Principal{Scope: tenancy.Scope{AccountID: uuid.MustParse("c17f9ccc-5b1a-4627-bd2f-7c9a2ad99e3d")}, KeyID: uuid.MustParse("3bd27272-92c3-4e28-b613-c996c73b8265"), Secret: true}, nil
}

func newTestServer(payments *service.Payments, key string, ready DependencyProbe, managers ...*service.Idempotency) *Server {
	return NewServer(payments, testAuthenticator{key: key}, ready, managers...)
}

type principalAuthenticator map[string]tenancy.Principal

func (a principalAuthenticator) Authenticate(_ context.Context, token string) (tenancy.Principal, error) {
	principal, ok := a[token]
	if !ok {
		return tenancy.Principal{}, tenancy.ErrInvalidCredential
	}
	return principal, nil
}

func controllerTestContext() context.Context {
	p, _ := (testAuthenticator{key: controllerAPIKey}).Authenticate(context.Background(), controllerAPIKey)
	return tenancy.WithPrincipal(context.Background(), p)
}
