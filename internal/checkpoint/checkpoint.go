// Package checkpoint defines the durable, per-chain finalized checkpoint contract.
package checkpoint

import (
	"context"
	"errors"

	"github.com/ethereum/go-ethereum/common"
)

var (
	ErrFrozen     = errors.New("finalized checkpoint is frozen")
	ErrStale      = errors.New("finalized provider head is behind the accepted checkpoint")
	ErrConcurrent = errors.New("checkpoint changed concurrently")
)

type State struct {
	ChainID     uint64
	Height      uint64
	Hash        common.Hash
	Revision    int64
	Initialized bool
	Frozen      bool
}

// Store uses a revision to serialize concurrent updates without holding locks over RPC calls.
type Store interface {
	Load(context.Context) (State, error)
	CompareAndSet(context.Context, State, State) (bool, error)
}
