package chain

import (
	"context"
	"errors"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

// Phala's Foundry-generated cross-language CREATE2 vector.
func TestForwarderAddressPhalaVector(t *testing.T) {
	factory := common.HexToAddress("0xe8A9Ab1AbC7651A5b7C2ED5B662F2f80BF5C446d")
	impl := common.HexToAddress("0xfeb1871c9897251C74b39DFC74e577888290faE6")
	treasury := common.HexToAddress("0x0000000000000000000000000000000000007EA5")
	salt := common.HexToHash("0x49ca4d3e9742aabea0012fd487b01b3e193c6dc51e241cee16d05e81e52d795f")
	got, err := ForwarderAddress(factory, impl, treasury, salt)
	if err != nil || got != common.HexToAddress("0xf3b71cAb85B33f8Ffea80700f01BCd4C26EF5440") {
		t.Fatalf("address = %s, %v", got, err)
	}
	for _, input := range [][3]common.Address{{{}, impl, treasury}, {factory, {}, treasury}, {factory, impl, {}}, {factory, factory, treasury}} {
		if _, err := ForwarderAddress(input[0], input[1], input[2], salt); !errors.Is(err, ErrInvalidForwarder) {
			t.Fatalf("invalid addresses: %v", err)
		}
	}
}

type forwarderProvider struct {
	*fakeVerifiedProvider
	cfg                                  ForwarderConfig
	treasury, deposit                    common.Address
	factoryCode, implCode, depositCode   []byte
	codeErr, callErr                     error
	wrongCode, wrongLink, wrongPredicted bool
	nonce                                uint64
	nonceErr                             error
}

func (p *forwarderProvider) nonceAt(context.Context, common.Address, common.Hash) (uint64, error) {
	return p.nonce, p.nonceErr
}

func (p *forwarderProvider) codeAt(_ context.Context, address common.Address, hash *common.Hash) ([]byte, error) {
	if p.codeErr != nil {
		return nil, p.codeErr
	}
	if hash == nil {
		return nil, errors.New("missing checkpoint")
	}
	if p.wrongCode && address == p.cfg.Factory {
		return []byte{99}, nil
	}
	switch address {
	case p.cfg.Factory:
		return p.factoryCode, nil
	case p.cfg.Implementation:
		return p.implCode, nil
	case p.deposit:
		return p.depositCode, nil
	}
	return nil, nil
}
func (p *forwarderProvider) callAt(_ context.Context, address common.Address, data []byte, _ common.Hash) ([]byte, error) {
	if p.callErr != nil {
		return nil, p.callErr
	}
	var target common.Address
	switch {
	case address == p.cfg.Implementation:
		target = p.cfg.Factory
	case len(data) == 4:
		target = p.cfg.Implementation
		if p.wrongLink {
			target = p.cfg.Factory
		}
	default:
		target = p.deposit
		if p.wrongPredicted {
			target = p.cfg.Factory
		}
	}
	return common.LeftPadBytes(target.Bytes(), 32), nil
}

func makeForwarderPair(t *testing.T) (*Verified, ForwarderConfig, common.Address, [32]byte, *forwarderProvider, *forwarderProvider) {
	t.Helper()
	cfg := ForwarderConfig{Factory: common.HexToAddress("0x1111"), Implementation: common.HexToAddress("0x2222"), FactoryCodeHash: crypto.Keccak256Hash([]byte{1}), ImplementationCodeHash: crypto.Keccak256Hash([]byte{2})}
	treasury := common.HexToAddress("0x3333")
	var salt [32]byte
	salt[0] = 1
	deposit, err := ForwarderAddress(cfg.Factory, cfg.Implementation, treasury, salt)
	if err != nil {
		t.Fatal(err)
	}
	p := func() *forwarderProvider {
		return &forwarderProvider{fakeVerifiedProvider: validProvider(), cfg: cfg, treasury: treasury, deposit: deposit, factoryCode: []byte{1}, implCode: []byte{2}}
	}
	a, b := p(), p()
	v := &Verified{primary: a, verification: b, checkpoints: &memoryCheckpoints{state: checkpoint.State{ChainID: 31337}}}
	return v, cfg, treasury, salt, a, b
}

func TestDepositAddressRequiresTrustedCodeAndLinks(t *testing.T) {
	unavailable := errors.New("unavailable")
	for _, tc := range []struct {
		name      string
		configure func(*forwarderProvider, *forwarderProvider, *ForwarderConfig)
		want      error
	}{
		{"valid", func(_, _ *forwarderProvider, _ *ForwarderConfig) {}, nil},
		{"missing configured hash", func(_, _ *forwarderProvider, c *ForwarderConfig) { c.FactoryCodeHash = common.Hash{} }, ErrInvalidForwarder},
		{"wrong runtime", func(_, b *forwarderProvider, _ *ForwarderConfig) { b.wrongCode = true }, ErrInvalidForwarder},
		{"wrong factory link", func(a, _ *forwarderProvider, _ *ForwarderConfig) { a.wrongLink = true }, ErrInvalidForwarder},
		{"wrong predicted address", func(_, b *forwarderProvider, _ *ForwarderConfig) { b.wrongPredicted = true }, ErrInvalidForwarder},
		{"provider code error", func(a, _ *forwarderProvider, _ *ForwarderConfig) { a.codeErr = unavailable }, unavailable},
		{"provider call error", func(_, b *forwarderProvider, _ *ForwarderConfig) { b.callErr = unavailable }, unavailable},
		{"unexpected deployed code", func(a, _ *forwarderProvider, _ *ForwarderConfig) { a.depositCode = []byte{42} }, ErrInvalidForwarder},
		{"counterfactual nonce used", func(_, b *forwarderProvider, _ *ForwarderConfig) { b.nonce = 1 }, ErrInvalidForwarder},
		{"nonce unavailable", func(a, _ *forwarderProvider, _ *ForwarderConfig) { a.nonceErr = unavailable }, unavailable},
		{"expected deployed clone", func(a, b *forwarderProvider, _ *ForwarderConfig) {
			code := append(common.FromHex("0x363d3d373d3d3d363d73"), a.cfg.Implementation.Bytes()...)
			code = append(code, common.FromHex("0x5af43d82803e903d91602b57fd5bf3")...)
			code = append(code, a.treasury.Bytes()...)
			a.depositCode = code
			b.depositCode = code
		}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, cfg, treasury, salt, a, b := makeForwarderPair(t)
			tc.configure(a, b, &cfg)
			address, anchor, err := v.DepositAddress(context.Background(), cfg, treasury, salt)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error=%v want %v", err, tc.want)
			}
			if err == nil && (address != a.deposit || anchor == nil || !anchor.Initialized || anchor.Frozen) {
				t.Fatalf("address=%s anchor=%+v", address, anchor)
			}
		})
	}
}
