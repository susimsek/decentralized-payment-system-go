package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/susimsek/decentralized-payment-system-go/internal/chain"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
	"github.com/susimsek/decentralized-payment-system-go/internal/config"
	"gorm.io/gorm"
)

type forwarderChain struct {
	startupChain
	err    error
	called int
}

func TestStartupRejectsUnverifiedForwarders(t *testing.T) {
	for _, live := range []bool{false, true} {
		t.Run(map[bool]string{false: "test", true: "live"}[live], func(t *testing.T) {
			settings := startupSettings()
			cfg := &config.Forwarder{Factory: common.Address{1}, Implementation: common.Address{2}, FactoryCodeHash: common.Hash{3}, ImplementationCodeHash: common.Hash{4}}
			if live {
				settings.EVMLiveChainID = 1
				settings.EVMLiveForwarder = cfg
			} else {
				settings.EVMForwarder = cfg
			}
			deps, restore := testDependencies(t, settings)
			defer restore()
			deps.dialChain = func(_ context.Context, mode config.Settings, _ *gorm.DB) (applicationChain, error) {
				c := &forwarderChain{}
				if (mode.EVMChainID == 1) == live {
					c.err = errors.New("deployed code hash mismatch")
				}
				return c, nil
			}
			if err := runWith(deps); err == nil || !strings.Contains(err.Error(), "deployed code hash mismatch") {
				t.Fatalf("runWith = %v", err)
			}
		})
	}
}

func (c *forwarderChain) DepositAddress(_ context.Context, _ chain.ForwarderConfig, treasury common.Address, _ [32]byte) (common.Address, *checkpoint.State, error) {
	c.called++
	if treasury == (common.Address{}) {
		return common.Address{}, nil, errors.New("empty treasury")
	}
	return common.Address{1}, &checkpoint.State{Initialized: true}, c.err
}

func TestConfiguredForwarderVerification(t *testing.T) {
	if err := verifyForwarder(context.Background(), &startupChain{}, nil); err != nil {
		t.Fatal(err)
	}
	if forwarderConfig(nil) != nil {
		t.Fatal("absent forwarder was configured")
	}
	settings := &config.Forwarder{Factory: common.Address{1}, Implementation: common.Address{2}, FactoryCodeHash: common.Hash{3}, ImplementationCodeHash: common.Hash{4}}
	cfg := forwarderConfig(settings)
	if cfg.Factory != settings.Factory || cfg.ImplementationCodeHash != settings.ImplementationCodeHash {
		t.Fatal("configuration not copied")
	}
	if err := verifyForwarder(context.Background(), &startupChain{}, cfg); err == nil {
		t.Fatal("missing verifier accepted")
	}
	client := &forwarderChain{}
	if err := verifyForwarder(context.Background(), client, cfg); err != nil || client.called != 1 {
		t.Fatalf("verify = %v, calls=%d", err, client.called)
	}
	client.err = errors.New("code mismatch")
	if err := verifyForwarder(context.Background(), client, cfg); !errors.Is(err, client.err) {
		t.Fatalf("verify error = %v", err)
	}
}
