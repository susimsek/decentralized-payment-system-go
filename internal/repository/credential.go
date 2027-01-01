package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
	"gorm.io/gorm"
)

type Credentials struct {
	db                   *gorm.DB
	authSlots            chan struct{}
	missing              *missingKeyCache
	validateCachedMisses bool
}

// NewCredentials reserves at most half the configured pool for authentication.
func NewCredentials(db *gorm.DB, maxConnections ...int) *Credentials {
	poolSize := 32
	if len(maxConnections) > 0 && maxConnections[0] > 0 {
		poolSize = maxConnections[0]
	}
	return &Credentials{db: db, authSlots: make(chan struct{}, max(1, poolSize/2)), missing: newMissingKeyCache()}
}

func (r *Credentials) Close() { r.missing.close() }

// EnableCrossReplicaMissValidation ensures a key issued by another replica is
// never rejected solely by this process's earlier cached miss.
func (r *Credentials) EnableCrossReplicaMissValidation() { r.validateCachedMisses = true }

func (r *Credentials) acquireAuthSlot(ctx context.Context, wait time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case r.authSlots <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-r.authSlots
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		if err := ctx.Err(); err != nil {
			return err
		}
		return tenancy.ErrAuthenticationOverloaded
	}
}

func (r *Credentials) Authenticate(ctx context.Context, raw string) (tenancy.Principal, error) {
	return tenancy.Authenticate(ctx, r, raw, time.Now)
}

func (r *Credentials) LookupCredential(ctx context.Context, digest [32]byte) (tenancy.Credential, error) {
	if err := ctx.Err(); err != nil {
		return tenancy.Credential{}, err
	}
	cachedMiss := r.missing.contains(digest)
	if !r.validateCachedMisses && cachedMiss {
		return tenancy.Credential{}, tenancy.ErrInvalidCredential
	}
	if err := r.acquireAuthSlot(ctx, 250*time.Millisecond); err != nil {
		return tenancy.Credential{}, err
	}
	defer func() { <-r.authSlots }()
	cachedMiss = cachedMiss || r.missing.contains(digest)
	if !r.validateCachedMisses && cachedMiss {
		return tenancy.Credential{}, tenancy.ErrInvalidCredential
	}
	if r.validateCachedMisses && cachedMiss {
		// A short authoritative existence check prevents a miss cached by this
		// replica from masking a key issued by a different process. Most misses
		// avoid the account join and credential materialization.
		var exists bool
		if err := r.db.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM api_keys WHERE key_hash = ?)`, digest[:]).Scan(&exists).Error; err != nil {
			return tenancy.Credential{}, err
		}
		if !exists {
			return tenancy.Credential{}, tenancy.ErrInvalidCredential
		}
	}
	generation := r.missing.generation()
	var row struct {
		entity.APIKey
		AccountActive bool
		LiveEnabled   bool
	}
	err := r.db.WithContext(ctx).Table("api_keys").
		Select("api_keys.*, accounts.active AS account_active, accounts.live_enabled").
		Joins("JOIN accounts ON accounts.id = api_keys.account_id").
		Where("api_keys.key_hash = ?", digest[:]).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if ctx.Err() == nil {
			r.missing.add(digest, generation)
		}
		return tenancy.Credential{}, tenancy.ErrInvalidCredential
	}
	if err != nil {
		return tenancy.Credential{}, err
	}
	var permissions []string
	if err := json.Unmarshal(row.Permissions, &permissions); err != nil {
		return tenancy.Credential{}, fmt.Errorf("decode API key permissions: %w", err)
	}
	grants := make(map[string]bool, len(permissions))
	for _, permission := range permissions {
		grants[permission] = true
	}
	return tenancy.Credential{ID: row.ID, AccountID: row.AccountID, LiveMode: row.Livemode,
		Kind: tenancy.KeyKind(row.Kind), Permissions: grants, ExpiresAt: row.ExpiresAt,
		Revoked: row.RevokedAt != nil, AccountActive: row.AccountActive, LiveEnabled: row.LiveEnabled}, nil
}
