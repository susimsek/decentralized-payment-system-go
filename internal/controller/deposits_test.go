package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/service"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

type depositControllerStore struct {
	*scopedControllerStore
	rows []entity.PaymentDeposit
}

func (s *depositControllerStore) ListDeposits(_ context.Context, _ uuid.UUID, limit, offset int) ([]entity.PaymentDeposit, error) {
	if offset >= len(s.rows) {
		return nil, nil
	}
	end := min(len(s.rows), offset+limit)
	return s.rows[offset:end], nil
}

func TestPaymentDepositsAreAccountScopedAndPaginated(t *testing.T) {
	account, other, paymentID := uuid.New(), uuid.New(), uuid.New()
	store := &depositControllerStore{scopedControllerStore: &scopedControllerStore{&atomicControllerStore{controllerStore: newControllerStore()}}}
	store.payments[paymentID] = entity.Payment{ID: paymentID, AccountID: account}
	store.rows = []entity.PaymentDeposit{{ID: uuid.New(), PaymentID: paymentID, Classification: "late", Timing: "late", AmountRelation: "overpaid", SenderMatches: false, Additional: true, TransactionIndex: 7}, {ID: uuid.New(), PaymentID: paymentID, Classification: "underpaid"}}
	auth := principalAuthenticator{
		"owner":  {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New(), Permissions: map[string]bool{"payments.read": true}},
		"other":  {Scope: tenancy.Scope{AccountID: other}, KeyID: uuid.New(), Permissions: map[string]bool{"payments.read": true}},
		"denied": {Scope: tenancy.Scope{AccountID: account}, KeyID: uuid.New()},
	}
	app := NewServer(service.NewPayments(store, &controllerChain{}, 31337, 2), auth, func(context.Context) error { return nil }).Handler()
	for _, tc := range []struct {
		token  string
		status int
		check  bool
	}{{"owner", 200, true}, {"other", 404, false}, {"denied", 403, false}, {"wrong", 401, false}} {
		t.Run(tc.token, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/payments/"+paymentID.String()+"/deposits?size=1", nil)
			req.Header.Set("Authorization", "Bearer "+tc.token)
			res, err := app.Test(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != tc.status {
				t.Fatalf("status = %d", res.StatusCode)
			}
			if tc.check {
				var body struct {
					Data    []entity.PaymentDeposit `json:"data"`
					HasMore bool                    `json:"hasMore"`
				}
				if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if !body.HasMore || len(body.Data) != 1 || body.Data[0].Classification != "late" || body.Data[0].Timing != "late" || body.Data[0].AmountRelation != "overpaid" || body.Data[0].SenderMatches || !body.Data[0].Additional || body.Data[0].TransactionIndex != 7 {
					t.Fatalf("body = %#v", body)
				}
			}
		})
	}
}

func TestDepositOpenAPIDocumentsIndependentDimensions(t *testing.T) {
	server := newTestServer(nil, controllerAPIKey, func(context.Context) error { return nil })
	response, err := server.Handler().Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.NewDecoder(response.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	properties := doc.Components.Schemas["PaymentDeposit"].Properties
	for _, name := range []string{"timing", "amountRelation", "senderMatches", "additional", "transactionIndex"} {
		if len(properties[name]) == 0 {
			t.Errorf("missing deposit property %s", name)
		}
	}
}
