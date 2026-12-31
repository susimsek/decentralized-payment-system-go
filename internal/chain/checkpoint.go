package chain

import (
	"context"
	"errors"

	"github.com/ethereum/go-ethereum/common"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/diagnostic"
)

func (v *Verified) loadCheckpoint(ctx context.Context) (checkpoint.State, error) {
	state, err := v.checkpoints.Load(ctx)
	if err != nil {
		return checkpoint.State{}, diagnostic.Wrap("postgresql", "load finalized checkpoint", err)
	}
	return state, nil
}

func (v *Verified) saveCheckpoint(ctx context.Context, old, next checkpoint.State) (bool, error) {
	applied, err := v.checkpoints.CompareAndSet(ctx, old, next)
	if err != nil {
		return false, diagnostic.Wrap("postgresql", "update finalized checkpoint", err)
	}
	return applied, nil
}

// advanceCheckpoint never holds a database lock while contacting providers.
func (v *Verified) advanceCheckpoint(ctx context.Context, first, second uint64) (checkpoint.State, error) {
	for range 3 {
		state, retry, err := v.tryAdvanceCheckpoint(ctx, min(first, second))
		if !retry {
			return state, err
		}
	}
	return checkpoint.State{}, checkpoint.ErrConcurrent
}

func (v *Verified) tryAdvanceCheckpoint(ctx context.Context, height uint64) (checkpoint.State, bool, error) {
	old, err := v.loadCheckpoint(ctx)
	if err != nil {
		return checkpoint.State{}, false, err
	}
	if old.Frozen {
		return checkpoint.State{}, false, checkpoint.ErrFrozen
	}
	if old.Initialized && height < old.Height {
		return checkpoint.State{}, false, checkpoint.ErrStale
	}
	if err := v.checkHistory(ctx, old); err != nil {
		return v.resolveCheckpointError(ctx, old, err)
	}
	return v.updateCheckpoint(ctx, old, height)
}

func (v *Verified) checkHistory(ctx context.Context, old checkpoint.State) error {
	if !old.Initialized {
		return nil
	}
	previous, err := v.agreedBlockHash(ctx, old.Height)
	if err != nil {
		return err
	}
	if previous != old.Hash {
		return ErrProviderDisagreement
	}
	return nil
}

func (v *Verified) updateCheckpoint(ctx context.Context, old checkpoint.State, height uint64) (checkpoint.State, bool, error) {
	hash, err := v.agreedBlockHash(ctx, height)
	if err != nil {
		return v.resolveCheckpointError(ctx, old, err)
	}
	if old.Initialized && height == old.Height {
		if hash != old.Hash {
			return v.resolveCheckpointError(ctx, old, ErrProviderDisagreement)
		}
		return old, false, nil
	}
	next := old
	next.Height, next.Hash, next.Initialized = height, hash, true
	applied, err := v.saveCheckpoint(ctx, old, next)
	if err != nil {
		return checkpoint.State{}, false, err
	}
	if !applied {
		return checkpoint.State{}, true, nil
	}
	next.Revision++
	return next, false, nil
}

func (v *Verified) resolveCheckpointError(ctx context.Context, old checkpoint.State, err error) (checkpoint.State, bool, error) {
	if !errors.Is(err, ErrProviderDisagreement) {
		return checkpoint.State{}, false, err
	}
	frozen, freezeErr := v.freeze(ctx, old)
	if frozen || freezeErr != nil {
		return checkpoint.State{}, false, freezeErr
	}
	return checkpoint.State{}, true, nil
}

func (v *Verified) agreedBlockHash(ctx context.Context, number uint64) (common.Hash, error) {
	first, err := v.primary.blockHash(ctx, number)
	if err != nil {
		return common.Hash{}, err
	}
	second, err := v.verification.blockHash(ctx, number)
	if err != nil {
		return common.Hash{}, err
	}
	if first != second {
		return common.Hash{}, ErrProviderDisagreement
	}
	return first, nil
}

func (v *Verified) freeze(ctx context.Context, old checkpoint.State) (bool, error) {
	next := old
	next.Frozen = true
	applied, err := v.saveCheckpoint(ctx, old, next)
	if err != nil {
		return false, err
	}
	if applied {
		return true, checkpoint.ErrFrozen
	}
	return false, nil
}

func (v *Verified) freezeOnFinalityConflict(ctx context.Context, err error) error {
	if !errors.Is(err, ErrProviderDisagreement) {
		return err
	}
	for range 3 {
		old, loadErr := v.loadCheckpoint(ctx)
		if loadErr != nil {
			return loadErr
		}
		if old.Frozen {
			return checkpoint.ErrFrozen
		}
		if frozen, freezeErr := v.freeze(ctx, old); frozen || freezeErr != nil {
			return freezeErr
		}
	}
	return checkpoint.ErrConcurrent
}
