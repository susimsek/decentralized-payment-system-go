package repository

import (
	"context"
	"errors"

	"github.com/ethereum/go-ethereum/common"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/entity"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Checkpoint struct {
	db      *gorm.DB
	chainID uint64
}

func NewCheckpoint(db *gorm.DB, chainID uint64) *Checkpoint {
	return &Checkpoint{db: db, chainID: chainID}
}

func (r *Checkpoint) Load(ctx context.Context) (checkpoint.State, error) {
	var row entity.ChainCheckpoint
	db := r.db.WithContext(ctx)
	err := db.First(&row, "chain_id = ?", r.chainID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if err = db.Clauses(clause.OnConflict{DoNothing: true}).Create(&entity.ChainCheckpoint{ChainID: r.chainID}).Error; err != nil {
			return checkpoint.State{}, err
		}
		err = db.First(&row, "chain_id = ?", r.chainID).Error
	}
	if err != nil {
		return checkpoint.State{}, err
	}
	return checkpoint.State{ChainID: row.ChainID, Height: row.BlockNumber, Hash: common.HexToHash(row.BlockHash), Revision: row.Revision, Initialized: row.Initialized, Frozen: row.Frozen}, nil
}

func (r *Checkpoint) CompareAndSet(ctx context.Context, expected, next checkpoint.State) (bool, error) {
	result := r.db.WithContext(ctx).Model(&entity.ChainCheckpoint{}).
		Where("chain_id = ? AND revision = ? AND frozen = ?", r.chainID, expected.Revision, false).
		Updates(map[string]any{"block_number": next.Height, "block_hash": next.Hash.Hex(), "initialized": next.Initialized, "frozen": next.Frozen, "revision": gorm.Expr("revision + 1")})
	return result.RowsAffected == 1, result.Error
}
