package chain

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

type failingCheckpointStore struct {
	state            checkpoint.State
	loadErr, saveErr error
	conflict         bool
}

type checkpointChangedDuringFreeze struct {
	*memoryCheckpoints
	changed  bool
	newState checkpoint.State
}

func (s *checkpointChangedDuringFreeze) CompareAndSet(ctx context.Context, old, next checkpoint.State) (bool, error) {
	if !s.changed {
		s.changed = true
		s.mu.Lock()
		s.state = s.newState
		s.mu.Unlock()
		return false, nil
	}
	return s.memoryCheckpoints.CompareAndSet(ctx, old, next)
}

func (s *failingCheckpointStore) Load(context.Context) (checkpoint.State, error) {
	return s.state, s.loadErr
}

func (s *failingCheckpointStore) CompareAndSet(context.Context, checkpoint.State, checkpoint.State) (bool, error) {
	return !s.conflict && s.saveErr == nil, s.saveErr
}

func TestCheckpointPersistsProgressAndStopsOnConflict(t *testing.T) {
	ctx := context.Background()
	a, b := validProvider(), validProvider()
	v := newVerified(a, b)
	store := v.checkpoints
	initial, err := v.advanceCheckpoint(ctx, 12, 12)
	if err != nil || !initial.Initialized || initial.Height != 12 || initial.Revision != 1 {
		t.Fatalf("initial checkpoint = %#v, %v", initial, err)
	}
	same, err := v.advanceCheckpoint(ctx, 12, 12)
	if err != nil || same != initial {
		t.Fatalf("unchanged checkpoint = %#v, %v", same, err)
	}
	nextHash := common.HexToHash("0x222")
	a.blocks = map[uint64]common.Hash{12: initial.Hash, 15: nextHash}
	b.blocks = map[uint64]common.Hash{12: initial.Hash, 15: nextHash}
	advanced, err := v.advanceCheckpoint(ctx, 15, 16)
	if err != nil || advanced.Height != 15 || advanced.Hash != nextHash || advanced.Revision != 2 {
		t.Fatalf("advanced checkpoint = %#v, %v", advanced, err)
	}
	// Another instance observes the same persisted state after restart.
	restarted := &Verified{primary: a, verification: b, checkpoints: store}
	if _, err := restarted.advanceCheckpoint(ctx, 14, 16); !errors.Is(err, checkpoint.ErrStale) {
		t.Fatalf("lagging provider = %v", err)
	}
	current, _ := store.Load(ctx)
	if current.Frozen || current != advanced {
		t.Fatalf("lagging provider changed checkpoint: %#v", current)
	}
	assertHistoricalCheckpointConflict(t, restarted, v, a, b, advanced)
}

func assertHistoricalCheckpointConflict(t *testing.T, restarted, original *Verified, a, b *fakeVerifiedProvider, advanced checkpoint.State) {
	t.Helper()
	ctx := context.Background()
	a.blocks[15], b.blocks[15] = common.HexToHash("0x333"), common.HexToHash("0x333")
	if _, err := restarted.advanceCheckpoint(ctx, 15, 16); !errors.Is(err, checkpoint.ErrFrozen) {
		t.Fatalf("historical conflict = %v", err)
	}
	current, _ := original.checkpoints.Load(ctx)
	if !current.Frozen || current.Height != 15 || current.Hash != advanced.Hash {
		t.Fatalf("conflict was not durably frozen: %#v", current)
	}
	if _, err := original.advanceCheckpoint(ctx, 15, 16); !errors.Is(err, checkpoint.ErrFrozen) {
		t.Fatalf("frozen checkpoint reused = %v", err)
	}
	if err := original.Ready(ctx); !errors.Is(err, checkpoint.ErrFrozen) {
		t.Fatalf("frozen readiness = %v", err)
	}
	if err := original.VerifyTransfer(ctx, "hash", "payer", "recipient", "1"); !errors.Is(err, checkpoint.ErrFrozen) || a.verified || b.verified {
		t.Fatalf("frozen verification = %v", err)
	}
	if _, _, _, _, err := original.Reconcile(ctx, "hash", 2); !errors.Is(err, checkpoint.ErrFrozen) {
		t.Fatalf("frozen reconciliation = %v", err)
	}
}

func TestCheckpointFreezesProviderDisagreement(t *testing.T) {
	a, b := validProvider(), validProvider()
	b.checkpoint = common.HexToHash("0x456")
	v := newVerified(a, b)
	if _, err := v.advanceCheckpoint(context.Background(), 12, 12); !errors.Is(err, checkpoint.ErrFrozen) {
		t.Fatalf("conflicting providers = %v", err)
	}
	state, err := v.checkpoints.Load(context.Background())
	if err != nil || !state.Frozen || state.Initialized {
		t.Fatalf("frozen initial checkpoint = %#v, %v", state, err)
	}
}

func TestCheckpointFreezesInconsistentFinalizedTag(t *testing.T) {
	a, b := validProvider(), validProvider()
	a.finalityErr = ErrProviderDisagreement
	v := newVerified(a, b)
	if err := v.Ready(context.Background()); !errors.Is(err, checkpoint.ErrFrozen) {
		t.Fatalf("inconsistent finalized tag = %v", err)
	}
	state, err := v.checkpoints.Load(context.Background())
	if err != nil || !state.Frozen {
		t.Fatalf("frozen state = %#v, %v", state, err)
	}
}

func TestCheckpointRPCFailureDoesNotFreeze(t *testing.T) {
	a, b := validProvider(), validProvider()
	rpcErr := errors.New("RPC unavailable")
	b.checkpointErr = rpcErr
	v := newVerified(a, b)
	if _, err := v.advanceCheckpoint(context.Background(), 12, 12); !errors.Is(err, rpcErr) {
		t.Fatalf("provider failure = %v", err)
	}
	state, _ := v.checkpoints.Load(context.Background())
	if state.Frozen || state.Initialized {
		t.Fatalf("provider failure changed checkpoint = %#v", state)
	}
}

func TestCheckpointConcurrentInstancesUseOneRevision(t *testing.T) {
	ctx := context.Background()
	a, b := validProvider(), validProvider()
	first := newVerified(a, b)
	second := &Verified{primary: a, verification: b, checkpoints: first.checkpoints}
	results := make(chan error, 2)
	var start sync.WaitGroup
	start.Add(1)
	for _, instance := range []*Verified{first, second} {
		go func() {
			start.Wait()
			_, err := instance.advanceCheckpoint(ctx, 12, 12)
			results <- err
		}()
	}
	start.Done()
	for range 2 {
		if err := <-results; err != nil {
			t.Fatalf("concurrent advance: %v", err)
		}
	}
	state, err := first.checkpoints.Load(ctx)
	if err != nil || !state.Initialized || state.Height != 12 || state.Revision != 1 || state.Frozen {
		t.Fatalf("concurrent state = %#v, %v", state, err)
	}
}

func TestCheckpointRetriesWhenConflictSnapshotBecomesStale(t *testing.T) {
	old := checkpoint.State{ChainID: 31337, Height: 12, Hash: common.HexToHash("0x111"), Revision: 1, Initialized: true}
	newer := checkpoint.State{ChainID: 31337, Height: 14, Hash: common.HexToHash("0x222"), Revision: 2, Initialized: true}
	store := &checkpointChangedDuringFreeze{memoryCheckpoints: &memoryCheckpoints{state: old}, newState: newer}
	a, b := validProvider(), validProvider()
	blocks := map[uint64]common.Hash{12: common.HexToHash("0x999"), 14: newer.Hash, 15: common.HexToHash("0x333")}
	a.blocks, b.blocks = blocks, blocks
	v := &Verified{primary: a, verification: b, checkpoints: store}
	got, err := v.advanceCheckpoint(context.Background(), 15, 15)
	if err != nil || got.Frozen || got.Height != 15 || got.Revision != 3 || got.Hash != blocks[15] {
		t.Fatalf("stale conflict was not retried safely: %#v, %v", got, err)
	}
}

func TestCheckpointFailsClosedOnStoreErrorsAndContention(t *testing.T) {
	dbErr := errors.New("database unavailable")
	for _, tc := range []struct {
		name  string
		store *failingCheckpointStore
		want  error
	}{
		{"load fails", &failingCheckpointStore{loadErr: dbErr}, dbErr},
		{"save fails", &failingCheckpointStore{saveErr: dbErr}, dbErr},
		{"concurrent changes", &failingCheckpointStore{conflict: true}, checkpoint.ErrConcurrent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := validProvider(), validProvider()
			v := &Verified{primary: a, verification: b, checkpoints: tc.store}
			if _, err := v.advanceCheckpoint(context.Background(), 12, 12); !errors.Is(err, tc.want) {
				t.Fatalf("advanceCheckpoint() = %v; want %v", err, tc.want)
			}
		})
	}
}

func TestCheckpointFreezeFailsClosedOnStoreErrorsAndContention(t *testing.T) {
	dbErr := errors.New("database unavailable")
	for _, tc := range []struct {
		name  string
		store *failingCheckpointStore
		want  error
	}{
		{"load fails", &failingCheckpointStore{loadErr: dbErr}, dbErr},
		{"freeze write fails", &failingCheckpointStore{saveErr: dbErr}, dbErr},
		{"concurrent changes", &failingCheckpointStore{conflict: true}, checkpoint.ErrConcurrent},
		{"already frozen", &failingCheckpointStore{state: checkpoint.State{Frozen: true}}, checkpoint.ErrFrozen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := validProvider(), validProvider()
			v := &Verified{primary: a, verification: b, checkpoints: tc.store}
			if err := v.freezeOnFinalityConflict(context.Background(), ErrProviderDisagreement); !errors.Is(err, tc.want) {
				t.Fatalf("freezeOnFinalityConflict() = %v; want %v", err, tc.want)
			}
		})
	}
}
