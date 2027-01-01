package chain

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

// ForwarderConfig identifies trusted, already deployed Phala-compatible code.
// Runtime hashes must be pinned to independently reviewed deployment artifacts.
type ForwarderConfig struct {
	Factory, Implementation                 common.Address
	FactoryCodeHash, ImplementationCodeHash common.Hash
}

type forwarderNonceReader interface {
	nonceAt(context.Context, common.Address, common.Hash) (uint64, error)
}

func (c *Client) nonceAt(ctx context.Context, address common.Address, block common.Hash) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return c.rpc.NonceAtHash(ctx, address, block)
}

var ErrInvalidForwarder = errors.New("invalid forwarder deployment")

// ForwarderAddress predicts an OpenZeppelin 5.x clone with immutable treasury.
func ForwarderAddress(factory, implementation, treasury common.Address, salt [32]byte) (common.Address, error) {
	if factory == (common.Address{}) || implementation == (common.Address{}) || treasury == (common.Address{}) || factory == implementation {
		return common.Address{}, ErrInvalidForwarder
	}
	// OpenZeppelin Clones._cloneCodeWithImmutableArgs, with 20-byte treasury.
	code := append(common.FromHex("0x6100413d81600a3d39f3363d3d373d3d3d363d73"), implementation.Bytes()...)
	code = append(code, common.FromHex("0x5af43d82803e903d91602b57fd5bf3")...)
	code = append(code, treasury.Bytes()...)
	return crypto.CreateAddress2(factory, salt, crypto.Keccak256(code)), nil
}

// DepositAddress validates each deployed contract, both immutable cross-links,
// and the prediction against both providers at the same finalized checkpoint.
// A successful result does not deploy or flush the forwarder.
func (v *Verified) DepositAddress(ctx context.Context, cfg ForwarderConfig, treasury common.Address, salt [32]byte) (common.Address, *checkpoint.State, error) {
	predicted, err := ForwarderAddress(cfg.Factory, cfg.Implementation, treasury, salt)
	if err != nil || cfg.FactoryCodeHash == (common.Hash{}) || cfg.ImplementationCodeHash == (common.Hash{}) {
		return common.Address{}, nil, ErrInvalidForwarder
	}
	if err := v.Ready(ctx); err != nil {
		return common.Address{}, nil, err
	}
	anchor, err := v.loadCheckpoint(ctx)
	if err != nil {
		return common.Address{}, nil, err
	}
	if !anchor.Initialized || anchor.Frozen {
		return common.Address{}, nil, checkpoint.ErrFrozen
	}
	for _, provider := range []verifiedProvider{v.primary, v.verification} {
		if err := verifyForwarderAt(ctx, provider, cfg, treasury, salt, predicted, anchor.Hash); err != nil {
			return common.Address{}, nil, err
		}
	}
	current, err := v.loadCheckpoint(ctx)
	if err != nil {
		return common.Address{}, nil, err
	}
	if current != anchor {
		return common.Address{}, nil, checkpoint.ErrConcurrent
	}
	return predicted, &anchor, nil
}

func verifyForwarderAt(ctx context.Context, p verifiedProvider, cfg ForwarderConfig, treasury common.Address, salt [32]byte, predicted common.Address, block common.Hash) error {
	for _, item := range []struct {
		address common.Address
		hash    common.Hash
	}{
		{cfg.Factory, cfg.FactoryCodeHash}, {cfg.Implementation, cfg.ImplementationCodeHash},
	} {
		code, err := p.codeAt(ctx, item.address, &block)
		if err != nil {
			return err
		}
		if len(code) == 0 || crypto.Keccak256Hash(code) != item.hash {
			return fmt.Errorf("contract code mismatch: %w", ErrInvalidForwarder)
		}
	}
	for _, item := range []struct {
		address  common.Address
		data     []byte
		expected common.Address
	}{
		{cfg.Factory, crypto.Keccak256([]byte("implementation()"))[:4], cfg.Implementation},
		{cfg.Implementation, crypto.Keccak256([]byte("factory()"))[:4], cfg.Factory},
		{cfg.Factory, addressOfCall(treasury, salt), predicted},
	} {
		value, err := p.callAt(ctx, item.address, item.data, block)
		if err != nil {
			return err
		}
		if len(value) != 32 || !bytes.Equal(value[:12], make([]byte, 12)) || common.BytesToAddress(value[12:]) != item.expected {
			return fmt.Errorf("contract address mismatch: %w", ErrInvalidForwarder)
		}
	}
	return verifyPredictedForwarder(ctx, p, cfg, treasury, predicted, block)
}

func verifyPredictedForwarder(ctx context.Context, p verifiedProvider, cfg ForwarderConfig, treasury, predicted common.Address, block common.Hash) error {
	code, err := p.codeAt(ctx, predicted, &block)
	if err != nil {
		return err
	}
	if len(code) != 0 {
		expected := append(common.FromHex("0x363d3d373d3d3d363d73"), cfg.Implementation.Bytes()...)
		expected = append(expected, common.FromHex("0x5af43d82803e903d91602b57fd5bf3")...)
		expected = append(expected, treasury.Bytes()...)
		if !bytes.Equal(code, expected) {
			return fmt.Errorf("existing forwarder code mismatch: %w", ErrInvalidForwarder)
		}
	} else {
		reader, ok := p.(forwarderNonceReader)
		if !ok {
			return fmt.Errorf("forwarder nonce unavailable: %w", ErrInvalidForwarder)
		}
		nonce, err := reader.nonceAt(ctx, predicted, block)
		if err != nil {
			return err
		}
		if nonce != 0 {
			return fmt.Errorf("forwarder address cannot be deployed: %w", ErrInvalidForwarder)
		}
	}
	return nil
}

func addressOfCall(treasury common.Address, salt [32]byte) []byte {
	data := make([]byte, 68)
	copy(data[:4], crypto.Keccak256([]byte("addressOf(address,bytes32)"))[:4])
	copy(data[16:36], treasury.Bytes())
	copy(data[36:], salt[:])
	return data
}
