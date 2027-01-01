package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const accountModeScope = "account_id = ? AND livemode = ?"

func keyPrincipal(ctx context.Context) (tenancy.Principal, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil {
		return p, err
	}
	if !p.Secret {
		return p, tenancy.ErrUnauthenticated
	}
	return p, nil
}

func keyReader(ctx context.Context) (tenancy.Principal, error) {
	p, err := tenancy.FromContext(ctx)
	if err != nil || !p.Allows("api_keys.read") {
		return tenancy.Principal{}, tenancy.ErrUnauthenticated
	}
	return p, nil
}

func keyView(key entity.APIKey) (tenancy.KeyView, error) {
	var permissions []string
	if err := json.Unmarshal(key.Permissions, &permissions); err != nil {
		return tenancy.KeyView{}, fmt.Errorf("decode permissions: %w", err)
	}
	status := "active"
	if key.RevokedAt != nil {
		status = "revoked"
	} else if key.ExpiresAt != nil {
		if time.Now().Before(*key.ExpiresAt) {
			status = "expiring"
		} else {
			status = "expired"
		}
	}
	return tenancy.KeyView{ID: key.ID, Name: key.Name, Type: tenancy.KeyKind(key.Kind), Status: status, Livemode: key.Livemode, Prefix: key.Prefix,
		LastFour: key.LastFour, Permissions: permissions, CreatedAt: key.CreatedAt.UTC(), ExpiresAt: key.ExpiresAt, RevokedAt: key.RevokedAt}, nil
}

func (r *Credentials) ListKeys(ctx context.Context, limit int, after, before *uuid.UUID) (tenancy.KeyPage, error) {
	p, err := keyReader(ctx)
	if err != nil {
		return tenancy.KeyPage{}, err
	}
	if limit < 1 || limit > 100 || (after != nil && before != nil) {
		return tenancy.KeyPage{}, tenancy.ErrInvalidCursor
	}
	query, err := r.keyPageQuery(ctx, p, after, before)
	if err != nil {
		return tenancy.KeyPage{}, err
	}
	var rows []entity.APIKey
	order := "created_at DESC, id DESC"
	if before != nil {
		order = "created_at ASC, id ASC"
	}
	if err := query.Order(order).Limit(limit + 1).Find(&rows).Error; err != nil {
		return tenancy.KeyPage{}, err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	if before != nil {
		slices.Reverse(rows)
	}
	out := tenancy.KeyPage{Data: make([]tenancy.KeyView, 0, len(rows)), HasMore: more}
	for _, row := range rows {
		view, err := keyView(row)
		if err != nil {
			return tenancy.KeyPage{}, err
		}
		out.Data = append(out.Data, view)
	}
	return out, nil
}

func (r *Credentials) keyPageQuery(ctx context.Context, p tenancy.Principal, after, before *uuid.UUID) (*gorm.DB, error) {
	query := r.db.WithContext(ctx).Omit("key_hash").Where(accountModeScope, p.Scope.AccountID, p.Scope.LiveMode)
	cursor := after
	if before != nil {
		cursor = before
	}
	if cursor != nil {
		var anchor entity.APIKey
		err := r.db.WithContext(ctx).Select("id", "created_at").Where(accountModeScope, p.Scope.AccountID, p.Scope.LiveMode).First(&anchor, idCondition, *cursor).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, tenancy.ErrInvalidCursor
		}
		if err != nil {
			return nil, err
		}
		if before != nil {
			query = query.Where("(created_at, id) > (?, ?)", anchor.CreatedAt, anchor.ID)
		} else {
			query = query.Where("(created_at, id) < (?, ?)", anchor.CreatedAt, anchor.ID)
		}
	}
	return query, nil
}

func (r *Credentials) GetKey(ctx context.Context, id uuid.UUID) (tenancy.KeyView, error) {
	p, err := keyReader(ctx)
	if err != nil {
		return tenancy.KeyView{}, err
	}
	var row entity.APIKey
	err = r.db.WithContext(ctx).Omit("key_hash").Where(accountModeScope, p.Scope.AccountID, p.Scope.LiveMode).First(&row, idCondition, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return tenancy.KeyView{}, tenancy.ErrKeyNotFound
	}
	if err != nil {
		return tenancy.KeyView{}, err
	}
	return keyView(row)
}

func lockActiveAccount(tx *gorm.DB, p tenancy.Principal) error {
	var account entity.Account
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&account, idCondition, p.Scope.AccountID).Error; err != nil {
		return err
	}
	if !account.Active || (p.Scope.LiveMode && !account.LiveEnabled) {
		return tenancy.ErrUnauthenticated
	}
	return nil
}

func lockAccount(tx *gorm.DB, p tenancy.Principal) error {
	if err := lockActiveAccount(tx, p); err != nil {
		return err
	}
	var count int64
	if err := tx.Model(&entity.APIKey{}).Where("id = ? AND account_id = ? AND livemode = ? AND kind = ? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > CURRENT_TIMESTAMP)", p.KeyID, p.Scope.AccountID, p.Scope.LiveMode, string(tenancy.SecretKey)).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return tenancy.ErrUnauthenticated
	}
	return nil
}

func keyResponse(ctx context.Context, tx *gorm.DB, row entity.APIKey, secret string) (tenancy.KeyView, error) {
	view, err := keyView(row)
	if err != nil {
		return view, err
	}
	if idempotency.FromContext(ctx) == nil {
		view.Secret = secret
		return view, nil
	}
	replay, err := json.Marshal(view) // #nosec G117 -- view has no secret; the persisted replay is deliberately redacted.
	if err != nil {
		return view, err
	}
	view.Secret = secret
	first, err := json.Marshal(view) // #nosec G117 -- the newly issued secret is intentionally returned once to the authenticated caller.
	if err != nil {
		return view, err
	}
	response := func(body []byte) idempotency.Response {
		return idempotency.Response{Status: http.StatusOK, ContentType: "application/json", Body: body}
	}
	return view, storeIdempotencyResponse(ctx, tx, response(replay), response(first))
}

func (r *Credentials) CreateKey(ctx context.Context, kind tenancy.KeyKind, name string, permissions []string) (tenancy.KeyView, error) {
	p, err := keyPrincipal(ctx)
	if err != nil {
		return tenancy.KeyView{}, err
	}
	if err := tenancy.ValidateKeySpec(kind, name, permissions); err != nil {
		return tenancy.KeyView{}, err
	}
	key, secret, err := newKeyRecord(p.Scope.AccountID, p.Scope.LiveMode, kind, strings.TrimSpace(name), permissions)
	if err != nil {
		return tenancy.KeyView{}, err
	}
	var view tenancy.KeyView
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		if err := lockAccount(tx, p); err != nil {
			return err
		}
		if err := tx.Create(&key).Error; err != nil {
			return err
		}
		if err := tx.Create(&entity.AccountAudit{AccountID: p.Scope.AccountID, Livemode: p.Scope.LiveMode, ActorKeyID: &p.KeyID, Action: "key.created", KeyID: &key.ID}).Error; err != nil {
			return err
		}
		var err error
		view, err = keyResponse(ctx, tx, key, secret)
		return err
	})
	if err != nil {
		if claim := idempotency.FromContext(ctx); claim != nil {
			claim.Response = nil
		}
		return tenancy.KeyView{}, err
	}
	r.invalidateIssuedKey(view.Secret)
	return view, nil
}

func (r *Credentials) RollKey(ctx context.Context, id uuid.UUID, seconds int64) (tenancy.KeyView, error) {
	p, err := keyPrincipal(ctx)
	if err != nil {
		return tenancy.KeyView{}, err
	}
	if seconds < 0 || seconds > 7*24*60*60 || (id == p.KeyID && seconds < 3600) {
		return tenancy.KeyView{}, tenancy.ErrInvalidRotation
	}
	var view tenancy.KeyView
	err = r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockIdempotency(ctx, tx); err != nil {
			return err
		}
		if err := lockAccount(tx, p); err != nil {
			return err
		}
		var old entity.APIKey
		err := tx.Where(accountModeScope, p.Scope.AccountID, p.Scope.LiveMode).First(&old, idCondition, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tenancy.ErrKeyNotFound
		}
		if err != nil {
			return err
		}
		if old.RevokedAt != nil || old.ExpiresAt != nil {
			return tenancy.ErrKeyInactive
		}
		now := time.Now().UTC()
		var grants []string
		if err := json.Unmarshal(old.Permissions, &grants); err != nil {
			return err
		}
		key, secret, err := newKeyRecord(old.AccountID, old.Livemode, tenancy.KeyKind(old.Kind), old.Name, grants)
		if err != nil {
			return err
		}
		if err := tx.Create(&key).Error; err != nil {
			return err
		}
		changes := map[string]any{}
		if seconds == 0 {
			changes["revoked_at"] = now
		} else {
			changes["expires_at"] = now.Add(time.Duration(seconds) * time.Second)
		}
		if err := tx.Model(&old).Updates(changes).Error; err != nil {
			return err
		}
		if err := tx.Create(&entity.AccountAudit{AccountID: p.Scope.AccountID, Livemode: p.Scope.LiveMode, ActorKeyID: &p.KeyID, Action: "key.rolled", KeyID: &key.ID, RelatedKeyID: &old.ID}).Error; err != nil {
			return err
		}
		view, err = keyResponse(ctx, tx, key, secret)
		return err
	})
	if err != nil {
		if claim := idempotency.FromContext(ctx); claim != nil {
			claim.Response = nil
		}
		return tenancy.KeyView{}, err
	}
	r.invalidateIssuedKey(view.Secret)
	return view, nil
}

func (r *Credentials) RevokeKey(ctx context.Context, id uuid.UUID) error {
	p, err := keyPrincipal(ctx)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockAccount(tx, p); err != nil {
			return err
		}
		var key entity.APIKey
		err := tx.Where(accountModeScope, p.Scope.AccountID, p.Scope.LiveMode).First(&key, idCondition, id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return tenancy.ErrKeyNotFound
		}
		if err != nil {
			return err
		}
		if key.RevokedAt != nil {
			return nil
		}
		if key.Kind == string(tenancy.SecretKey) && key.ExpiresAt == nil {
			var count int64
			if err := tx.Model(&entity.APIKey{}).Where(accountModeScope+" AND kind = ? AND revoked_at IS NULL AND expires_at IS NULL", p.Scope.AccountID, p.Scope.LiveMode, string(tenancy.SecretKey)).Count(&count).Error; err != nil {
				return err
			}
			if count <= 1 {
				return tenancy.ErrLastSecretKey
			}
		}
		if err := tx.Model(&key).Update("revoked_at", time.Now().UTC()).Error; err != nil {
			return err
		}
		return tx.Create(&entity.AccountAudit{AccountID: p.Scope.AccountID, Livemode: p.Scope.LiveMode, ActorKeyID: &p.KeyID, Action: "key.revoked", KeyID: &key.ID}).Error
	})
}
