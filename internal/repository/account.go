package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type IssuedKey struct {
	ID       uuid.UUID
	Secret   string
	LiveMode bool
}

type operatorKeyResponse struct {
	ID       uuid.UUID `json:"id"`
	Livemode bool      `json:"livemode"`
	Secret   string    `json:"secret,omitempty"`
}
type operatorAccountResponse struct {
	ID             uuid.UUID             `json:"id"`
	Name           string                `json:"name"`
	ChargesEnabled bool                  `json:"charges_enabled"`
	APIKeys        []operatorKeyResponse `json:"api_keys"`
}

func operatorAccountResult(account entity.Account, keys []IssuedKey, reveal bool) operatorAccountResponse {
	out := operatorAccountResponse{ID: account.ID, Name: account.Name, ChargesEnabled: account.LiveEnabled, APIKeys: make([]operatorKeyResponse, 0, len(keys))}
	for _, key := range keys {
		v := operatorKeyResponse{ID: key.ID, Livemode: key.LiveMode}
		if reveal {
			v.Secret = key.Secret
		}
		out.APIKeys = append(out.APIKeys, v)
	}
	return out
}
func operatorKeyResult(key IssuedKey, reveal bool) operatorKeyResponse {
	v := operatorKeyResponse{ID: key.ID, Livemode: key.LiveMode}
	if reveal {
		v.Secret = key.Secret
	}
	return v
}
func storeOperatorResponse(ctx context.Context, tx *gorm.DB, first, replay any) error {
	if idempotency.FromContext(ctx) == nil {
		return nil
	}
	redacted, err := json.Marshal(replay)
	if err != nil {
		return err
	}
	body, err := json.Marshal(first) // #nosec G117 -- only the immediate authenticated response contains the generated secret.
	if err != nil {
		return err
	}
	return storeIdempotencyResponse(ctx, tx, idempotency.Response{Status: http.StatusOK, ContentType: "application/json", Body: redacted}, idempotency.Response{Status: http.StatusOK, ContentType: "application/json", Body: body})
}

// ProvisionAccount is for an operator with direct database access. The caller
// must deliver the returned secrets securely; they cannot be read back.
func (r *Credentials) ProvisionAccount(ctx context.Context, name string, liveEnabled bool) (entity.Account, []IssuedKey, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 255 {
		return entity.Account{}, nil, fmt.Errorf("account name must contain 1 to 255 bytes")
	}
	return r.provisionAccount(ctx, entity.Account{Name: name, LiveEnabled: liveEnabled}, "")
}

func (r *Credentials) ProvisionDetailedAccount(ctx context.Context, details tenancy.AccountDetails) (entity.Account, []IssuedKey, error) {
	name := strings.TrimSpace(details.Name)
	if name == "" || len(name) > 200 || strings.TrimSpace(details.ContactName) == "" || strings.TrimSpace(details.ContactEmail) == "" || strings.TrimSpace(details.ReviewReference) == "" || strings.TrimSpace(details.ReviewedBy) == "" || details.ReviewedAt.IsZero() || strings.TrimSpace(details.Reason) == "" || len(details.Reason) > 1024 {
		return entity.Account{}, nil, fmt.Errorf("invalid account details")
	}
	account := entity.Account{Name: name, LiveEnabled: details.LiveEnabled, ContactName: strings.TrimSpace(details.ContactName), ContactEmail: strings.TrimSpace(details.ContactEmail), DueDiligenceReference: strings.TrimSpace(details.ReviewReference), DueDiligenceReviewedBy: strings.TrimSpace(details.ReviewedBy), DueDiligenceReviewedAt: &details.ReviewedAt}
	return r.provisionAccount(ctx, account, details.Reason)
}

func (r *Credentials) provisionAccount(ctx context.Context, account entity.Account, reason string) (entity.Account, []IssuedKey, error) {
	account.ID, account.Active = uuid.New(), true
	liveEnabled := account.LiveEnabled
	keys := make([]entity.APIKey, 0, 2)
	issued := make([]IssuedKey, 0, 2)
	for _, live := range []bool{false, true} {
		if live && !liveEnabled {
			continue
		}
		key, secret, err := newKeyRecord(account.ID, live, tenancy.SecretKey, "initial", nil)
		if err != nil {
			return entity.Account{}, nil, err
		}
		keys = append(keys, key)
		issued = append(issued, IssuedKey{ID: key.ID, Secret: secret, LiveMode: live})
	}
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		// Explicit columns retain false values for live_enabled.
		if err := tx.Select("ID", "Name", "Active", "LiveEnabled", "ContactName", "ContactEmail", "DueDiligenceReference", "DueDiligenceReviewedBy", "DueDiligenceReviewedAt").Create(&account).Error; err != nil {
			return err
		}
		if err := tx.Create(&entity.AccountAudit{AccountID: account.ID, Action: "account.created", Reason: reason}).Error; err != nil {
			return err
		}
		for i := range keys {
			if err := tx.Create(&keys[i]).Error; err != nil {
				return err
			}
			if err := tx.Create(&entity.AccountAudit{AccountID: account.ID, Livemode: keys[i].Livemode, Action: "key.created", KeyID: &keys[i].ID}).Error; err != nil {
				return err
			}
		}
		return storeOperatorResponse(ctx, tx, operatorAccountResult(account, issued, true), operatorAccountResult(account, issued, false))
	})
	clearFailedClaim(ctx, err)
	if err != nil {
		return entity.Account{}, nil, err
	}
	for _, key := range issued {
		r.invalidateIssuedKey(key.Secret)
	}
	return account, issued, nil
}

func newKeyRecord(account uuid.UUID, live bool, kind tenancy.KeyKind, name string, permissions []string) (entity.APIKey, string, error) {
	secret, err := tenancy.NewKey(tenancy.KeyFormat{Kind: kind, LiveMode: live})
	if err != nil {
		return entity.APIKey{}, "", err
	}
	digest := tenancy.KeyHash(secret)
	encoded, err := json.Marshal(permissions)
	if err != nil {
		return entity.APIKey{}, "", err
	}
	if permissions == nil {
		encoded = []byte("[]")
	}
	prefix := strings.TrimSuffix(secret[:len(secret)-49], "_") + "_"
	return entity.APIKey{ID: uuid.New(), AccountID: account, Livemode: live, Kind: string(kind), KeyHash: digest[:], Prefix: prefix, LastFour: secret[len(secret)-4:], Name: name, Permissions: encoded}, secret, nil
}

// RecoverAccountKey issues a replacement secret key to a trusted operator.
func (r *Credentials) RecoverAccountKey(ctx context.Context, accountID uuid.UUID, live bool) (IssuedKey, error) {
	return r.RecoverAccountKeyWithOptions(ctx, accountID, live, "recovery", "", false)
}

func (r *Credentials) RecoverAccountKeyWithOptions(ctx context.Context, accountID uuid.UUID, live bool, name, reason string, revokeExisting bool) (IssuedKey, error) {
	if accountID == uuid.Nil {
		return IssuedKey{}, tenancy.ErrUnauthenticated
	}
	if len(name) > 200 || len(reason) > 1024 {
		return IssuedKey{}, fmt.Errorf("invalid recovery details")
	}
	key, secret, err := newKeyRecord(accountID, live, tenancy.SecretKey, name, nil)
	if err != nil {
		return IssuedKey{}, err
	}
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		var account entity.Account
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, "id = ?", accountID).Error; err != nil {
			return err
		}
		if !account.Active || (live && !account.LiveEnabled) {
			return tenancy.ErrUnauthenticated
		}
		if err := tx.Create(&key).Error; err != nil {
			return err
		}
		if revokeExisting {
			if err := tx.Model(&entity.APIKey{}).Where("account_id = ? AND livemode = ? AND id <> ? AND revoked_at IS NULL", accountID, live, key.ID).Update("revoked_at", gorm.Expr("CURRENT_TIMESTAMP")).Error; err != nil {
				return err
			}
		}
		action := "key.recovered"
		if revokeExisting {
			action = "key.recovered_revoked"
		}
		if err := tx.Create(&entity.AccountAudit{AccountID: accountID, Livemode: live, Action: action, Reason: reason, KeyID: &key.ID}).Error; err != nil {
			return err
		}
		issued := IssuedKey{ID: key.ID, Secret: secret, LiveMode: live}
		return storeOperatorResponse(ctx, tx, operatorKeyResult(issued, true), operatorKeyResult(issued, false))
	})
	clearFailedClaim(ctx, err)
	if err != nil {
		return IssuedKey{}, err
	}
	r.invalidateIssuedKey(secret)
	return IssuedKey{ID: key.ID, Secret: secret, LiveMode: live}, nil
}

// SetLiveAccess serializes changes with key management and returns a first live
// secret only when no usable permanent live secret exists.
func (r *Credentials) SetLiveAccess(ctx context.Context, id uuid.UUID, enabled bool, reason string) (entity.Account, *IssuedKey, error) {
	if id == uuid.Nil || strings.TrimSpace(reason) == "" || len(reason) > 1024 {
		return entity.Account{}, nil, fmt.Errorf("invalid account update")
	}
	var account entity.Account
	var issued *IssuedKey
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, "id = ?", id).Error; err != nil {
			return err
		}
		if !account.Active {
			return tenancy.ErrUnauthenticated
		}
		if enabled {
			var count int64
			if err := tx.Model(&entity.APIKey{}).Where("account_id = ? AND livemode = ? AND kind = ? AND revoked_at IS NULL AND expires_at IS NULL", id, true, string(tenancy.SecretKey)).Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				key, secret, err := newKeyRecord(id, true, tenancy.SecretKey, "initial", nil)
				if err != nil {
					return err
				}
				if err := tx.Create(&key).Error; err != nil {
					return err
				}
				if err := tx.Create(&entity.AccountAudit{AccountID: id, Livemode: true, Action: "key.created", Reason: reason, KeyID: &key.ID}).Error; err != nil {
					return err
				}
				issued = &IssuedKey{ID: key.ID, Secret: secret, LiveMode: true}
			}
		}
		if err := tx.Model(&account).Update("live_enabled", enabled).Error; err != nil {
			return err
		}
		account.LiveEnabled = enabled
		if err := tx.Create(&entity.AccountAudit{AccountID: id, Action: "account.updated", Reason: reason}).Error; err != nil {
			return err
		}
		keys := []IssuedKey{}
		if issued != nil {
			keys = append(keys, *issued)
		}
		return storeOperatorResponse(ctx, tx, operatorAccountResult(account, keys, true), operatorAccountResult(account, keys, false))
	})
	clearFailedClaim(ctx, err)
	if err != nil {
		return entity.Account{}, nil, err
	}
	if issued != nil {
		r.invalidateIssuedKey(issued.Secret)
	}
	return account, issued, nil
}
