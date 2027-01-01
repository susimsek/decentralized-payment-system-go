package repository

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"github.com/susimsek/decentralized-payment-system-go/internal/idempotency"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Idempotency struct{ db *gorm.DB }

const activeClaimCondition = "key = ? AND owner = ? AND response IS NULL"

func NewIdempotency(db *gorm.DB) *Idempotency { return &Idempotency{db: db} }

func (s *Idempotency) Acquire(ctx context.Context, key string, fingerprint [32]byte, owner uuid.UUID) (idempotency.Outcome, *idempotency.Response, error) {
	outcome := idempotency.InUse
	var response *idempotency.Response
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL lock_timeout = '5s'").Error; err != nil {
			return err
		}
		result := tx.Clauses(clause.OnConflict{
			Columns: []clause.Column{{Name: "key"}},
			DoUpdates: clause.Assignments(map[string]any{
				"fingerprint": gorm.Expr("EXCLUDED.fingerprint"), "owner": gorm.Expr("EXCLUDED.owner"),
				"response": nil, "created_at": gorm.Expr("CURRENT_TIMESTAMP"),
			}),
			Where: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: `idempotency_keys.created_at < CURRENT_TIMESTAMP - INTERVAL '24 hours'
				OR (idempotency_keys.response IS NULL AND idempotency_keys.fingerprint = EXCLUDED.fingerprint
				AND idempotency_keys.created_at < CURRENT_TIMESTAMP - INTERVAL '1 minute')`}}},
		}).Omit("Response", "CreatedAt").Create(&entity.IdempotencyRecord{Key: key, Fingerprint: fingerprint[:], Owner: owner})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 1 {
			outcome = idempotency.Claimed
			return nil
		}
		var readErr error
		outcome, response, readErr = readIdempotencyRecord(tx, key, fingerprint)
		return readErr
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	return outcome, response, err
}

func readIdempotencyRecord(tx *gorm.DB, key string, fingerprint [32]byte) (idempotency.Outcome, *idempotency.Response, error) {
	var row entity.IdempotencyRecord
	result := tx.Select("fingerprint", "response").Where("key = ?", key).Find(&row)
	if result.Error != nil {
		return idempotency.InUse, nil, result.Error
	}
	if result.RowsAffected == 0 {
		return idempotency.InUse, nil, nil
	}
	if !bytes.Equal(row.Fingerprint, fingerprint[:]) {
		return idempotency.DifferentRequest, nil, nil
	}
	if len(row.Response) == 0 {
		return idempotency.InUse, nil, nil
	}
	var decoded idempotency.Response
	if err := json.Unmarshal(row.Response, &decoded); err != nil {
		return idempotency.InUse, nil, fmt.Errorf("decode idempotency response: %w", err)
	}
	return idempotency.Replay, &decoded, nil
}

// Lock fences a request that lost ownership before any payment mutation.
func lockIdempotency(ctx context.Context, tx *gorm.DB) error {
	claim := idempotency.FromContext(ctx)
	if claim == nil {
		return nil
	}
	if err := tx.Exec("SET LOCAL lock_timeout = '5s'").Error; err != nil {
		return err
	}
	var record entity.IdempotencyRecord
	result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("key").Where(activeClaimCondition, claim.Key, claim.Owner).Find(&record)
	if result.Error != nil {
		var state interface{ SQLState() string }
		if errors.As(result.Error, &state) && state.SQLState() == "55P03" {
			return idempotency.ErrOwnershipLost
		}
		return result.Error
	}
	if result.RowsAffected != 1 {
		return idempotency.ErrOwnershipLost
	}
	return nil
}

// Complete stores the response in the same transaction as the payment mutation.
func completeIdempotency(ctx context.Context, tx *gorm.DB, payment entity.Payment) error {
	claim := idempotency.FromContext(ctx)
	if claim == nil {
		return nil
	}
	response, err := claim.Render(payment)
	if err != nil {
		return err
	}
	return storeIdempotencyResponse(ctx, tx, response, response)
}

// storeIdempotencyResponse stores a safe replay and returns the first response
// separately; secrets shown only once must never be stored in the replay.
func storeIdempotencyResponse(ctx context.Context, tx *gorm.DB, replay, first idempotency.Response) error {
	claim := idempotency.FromContext(ctx)
	if claim == nil {
		return nil
	}
	if !json.Valid(replay.Body) {
		return errors.New("idempotency response is not JSON")
	}
	encoded, err := json.Marshal(replay)
	if err != nil {
		return err
	}
	result := tx.Model(&entity.IdempotencyRecord{}).Where(activeClaimCondition, claim.Key, claim.Owner).Update("response", gorm.Expr("?::jsonb", string(encoded)))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return idempotency.ErrOwnershipLost
	}
	claim.Response = &first
	return nil
}

func (s *Idempotency) Save(ctx context.Context, claim *idempotency.Claim, response idempotency.Response) (bool, error) {
	if !json.Valid(response.Body) {
		return false, errors.New("idempotency response is not JSON")
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return false, err
	}
	result := s.db.WithContext(ctx).Model(&entity.IdempotencyRecord{}).Where(activeClaimCondition, claim.Key, claim.Owner).Update("response", gorm.Expr("?::jsonb", string(encoded)))
	return result.RowsAffected == 1, result.Error
}

func (s *Idempotency) Release(ctx context.Context, claim *idempotency.Claim) error {
	return s.db.WithContext(ctx).Where(activeClaimCondition, claim.Key, claim.Owner).Delete(&entity.IdempotencyRecord{}).Error
}

func (s *Idempotency) Prune(ctx context.Context) error {
	for {
		tx := s.db.WithContext(ctx)
		expired := tx.Model(&entity.IdempotencyRecord{}).Select("key").Where("created_at < CURRENT_TIMESTAMP - INTERVAL '24 hours'").Order("created_at").Limit(1000).Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
		result := tx.Where("key IN (?)", expired).Delete(&entity.IdempotencyRecord{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected < 1000 {
			return nil
		}
	}
}

func clearFailedClaim(ctx context.Context, err error) {
	if err != nil {
		if claim := idempotency.FromContext(ctx); claim != nil {
			claim.Response = nil
		}
	}
}
