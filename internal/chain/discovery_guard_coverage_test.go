package chain

import (
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

func TestDiscoveryRefusesMissingProvidersAndFinalityFailures(t *testing.T) {
	address := common.HexToAddress("0x1111111111111111111111111111111111111111").Hex()
	failure := errors.New("upstream unavailable")
	for _, tc := range []struct {
		name      string
		configure func(*Verified, *discoveryProvider, *discoveryProvider)
		want      error
	}{
		{"primary cannot scan", func(v *Verified, a, _ *discoveryProvider) { v.primary = a.fakeVerifiedProvider }, nil},
		{"verification cannot scan", func(v *Verified, _, b *discoveryProvider) { v.verification = b.fakeVerifiedProvider }, nil},
		{"primary finality unavailable", func(_ *Verified, a, _ *discoveryProvider) { a.finalityErr = failure }, failure},
		{"verification finality unavailable", func(_ *Verified, _, b *discoveryProvider) { b.finalityErr = failure }, failure},
		{"frozen checkpoint", func(v *Verified, _, _ *discoveryProvider) { v.checkpoints.(*memoryCheckpoints).state.Frozen = true }, checkpoint.ErrFrozen},
		{"primary block unavailable", func(_ *Verified, a, _ *discoveryProvider) { a.blockErr = failure }, failure},
		{"canonical block is different", func(_ *Verified, a, b *discoveryProvider) {
			a.blocks[10] = common.HexToHash("0xdead")
			b.blocks[10] = a.blocks[10]
		}, ErrProviderDisagreement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, a, b := discoveryVerified(discoveryBlock())
			tc.configure(v, a, b)
			got, err := v.ScanNativeBlock(context.Background(), 10, address, address, "1", 1)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("scan = %#v, %v", got, err)
			}
			if got.Anchor.Initialized {
				t.Fatal("accepted incomplete evidence")
			}
		})
	}
}

type changingForwarderCheckpoint struct {
	*memoryCheckpoints
	loads    int
	failAt   int
	changeAt int
	failure  error
}

func (c *changingForwarderCheckpoint) Load(ctx context.Context) (checkpoint.State, error) {
	c.loads++
	if c.loads == c.failAt {
		return checkpoint.State{}, c.failure
	}
	state, err := c.memoryCheckpoints.Load(ctx)
	if c.loads == c.changeAt {
		state.Revision++
	}
	return state, err
}

func TestDepositAddressRejectsCheckpointChangesAndFailures(t *testing.T) {
	failure := errors.New("checkpoint unavailable")
	for _, tc := range []struct {
		name             string
		failAt, changeAt int
		want             error
	}{
		{"ready checkpoint unavailable", 1, 0, failure},
		{"issuance checkpoint unavailable", 3, 0, failure},
		{"recheck unavailable", 4, 0, failure},
		{"checkpoint changed while verifying contracts", 0, 4, checkpoint.ErrConcurrent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, cfg, treasury, salt, _, _ := makeForwarderPair(t)
			v.checkpoints = &changingForwarderCheckpoint{memoryCheckpoints: v.checkpoints.(*memoryCheckpoints), failAt: tc.failAt, changeAt: tc.changeAt, failure: failure}
			address, anchor, err := v.DepositAddress(context.Background(), cfg, treasury, salt)
			if !errors.Is(err, tc.want) || anchor != nil || address != (common.Address{}) {
				t.Fatalf("deposit = %s %#v %v", address, anchor, err)
			}
		})
	}
}
