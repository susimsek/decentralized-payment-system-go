package chain

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
)

func TestTreasuryProofForEOA(t *testing.T) {
	private, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	address := crypto.PubkeyToAddress(private.PublicKey)
	message := "example ownership challenge"
	signature, err := crypto.Sign(accounts.TextHash([]byte(message)), private)
	if err != nil {
		t.Fatal(err)
	}
	a, b := validProvider(), validProvider()
	v := newVerified(a, b)
	anchor, err := v.VerifyTreasury(context.Background(), address, message, signature)
	if err != nil || !anchor.Initialized {
		t.Fatalf("proof = %#v, %v", anchor, err)
	}
	if _, err := v.VerifyTreasury(context.Background(), common.HexToAddress("0x1111111111111111111111111111111111111111"), message, signature); !errors.Is(err, ErrInvalidTreasuryProof) {
		t.Fatalf("wrong owner = %v", err)
	}
	if _, err := v.VerifyTreasury(context.Background(), address, message+"x", signature); !errors.Is(err, ErrInvalidTreasuryProof) {
		t.Fatalf("wrong message = %v", err)
	}
	legacy := append([]byte(nil), signature...)
	legacy[64] += 27
	if _, err := v.VerifyTreasury(context.Background(), address, message, legacy); err != nil {
		t.Fatalf("legacy recovery value = %v", err)
	}
}

func TestTreasuryProofForContractRequiresBothProviders(t *testing.T) {
	a, b := validProvider(), validProvider()
	a.code, b.code = []byte{1}, []byte{1}
	a.callResult, b.callResult = []byte{0x16, 0x26, 0xba, 0x7e}, []byte{0x16, 0x26, 0xba, 0x7e}
	v := newVerified(a, b)
	address := common.HexToAddress("0x1111111111111111111111111111111111111111")
	if contract, err := v.TreasuryIsContract(context.Background(), address); err != nil || !contract {
		t.Fatalf("contract = %v, %v", contract, err)
	}
	if _, err := v.VerifyTreasury(context.Background(), address, "message", []byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.VerifyTreasury(context.Background(), address, "message", nil); err != nil {
		t.Fatalf("on-chain approval: %v", err)
	}
	b.callResult = []byte{1, 2, 3, 4}
	if _, err := v.VerifyTreasury(context.Background(), address, "message", []byte{1}); !errors.Is(err, ErrProviderDisagreement) {
		t.Fatalf("inconsistent call = %v", err)
	}
	b.callResult = a.callResult
	b.code = []byte{2}
	if _, err := v.VerifyTreasury(context.Background(), address, "message", []byte{1}); !errors.Is(err, ErrProviderDisagreement) {
		t.Fatalf("inconsistent code = %v", err)
	}
	if _, err := v.TreasuryIsContract(context.Background(), address); !errors.Is(err, ErrProviderDisagreement) {
		t.Fatalf("inconsistent latest code = %v", err)
	}
}

func TestTreasuryProofRejectsCounterfactualAndBadSignatures(t *testing.T) {
	a, b := validProvider(), validProvider()
	v := newVerified(a, b)
	address := common.HexToAddress("0x1111111111111111111111111111111111111111")
	counterfactual := make([]byte, 32)
	for i := range counterfactual {
		if i%2 == 0 {
			counterfactual[i] = 0x64
		} else {
			counterfactual[i] = 0x92
		}
	}
	for _, signature := range [][]byte{nil, counterfactual} {
		if _, err := v.VerifyTreasury(context.Background(), address, "message", signature); !errors.Is(err, ErrInvalidTreasuryProof) {
			t.Fatalf("signature = %v", err)
		}
	}
	if err := verifyEOA(address, make([]byte, 32), []byte{1}); !errors.Is(err, ErrInvalidTreasuryProof) {
		t.Fatal(err)
	}
}

type fakeWalletRPC struct{ calls int }

func (s *fakeWalletRPC) GetCode(context.Context, common.Address, json.RawMessage) (hexutil.Bytes, error) {
	s.calls++
	return hexutil.Bytes{1, 2}, nil
}
func (s *fakeWalletRPC) Call(context.Context, map[string]any, json.RawMessage) (hexutil.Bytes, error) {
	s.calls++
	return hexutil.Bytes{0x16, 0x26, 0xba, 0x7e}, nil
}

func TestTreasuryRPCAdaptersUseInProcessMock(t *testing.T) {
	server := rpc.NewServer()
	api := &fakeWalletRPC{}
	if err := server.RegisterName("eth", api); err != nil {
		t.Fatal(err)
	}
	client := &Client{rpc: ethclient.NewClient(rpc.DialInProc(server)), timeout: time.Second}
	defer client.Close()
	addr := common.HexToAddress("0x1111111111111111111111111111111111111111")
	hash := common.HexToHash("0x123")
	if code, err := client.codeAt(context.Background(), addr, nil); err != nil || len(code) != 2 {
		t.Fatalf("latest code %v", err)
	}
	if code, err := client.codeAt(context.Background(), addr, &hash); err != nil || len(code) != 2 {
		t.Fatalf("checkpoint code %v", err)
	}
	if out, err := client.callAt(context.Background(), addr, []byte{1}, hash); err != nil || len(out) != 4 {
		t.Fatalf("contract call %v", err)
	}
	if api.calls != 3 {
		t.Fatalf("RPC calls = %d", api.calls)
	}
}

func TestTreasuryProofFailsClosedOnProviderFailures(t *testing.T) {
	address := common.HexToAddress("0x1111111111111111111111111111111111111111")
	failure := errors.New("provider unavailable")
	for _, tc := range []struct {
		name      string
		configure func(*fakeVerifiedProvider, *fakeVerifiedProvider)
	}{
		{"primary finalized", func(a, b *fakeVerifiedProvider) { a.finalityErr = failure }},
		{"verification finalized", func(a, b *fakeVerifiedProvider) { b.finalityErr = failure }},
		{"primary code", func(a, b *fakeVerifiedProvider) { a.codeErr = failure }},
		{"verification code", func(a, b *fakeVerifiedProvider) { b.codeErr = failure }},
		{"primary contract call", func(a, b *fakeVerifiedProvider) { a.code = []byte{1}; b.code = []byte{1}; a.callErr = failure }},
		{"verification contract call", func(a, b *fakeVerifiedProvider) { a.code = []byte{1}; b.code = []byte{1}; b.callErr = failure }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := validProvider(), validProvider()
			tc.configure(a, b)
			_, err := newVerified(a, b).VerifyTreasury(context.Background(), address, "proof", []byte{1})
			if !errors.Is(err, failure) {
				t.Fatalf("error %v", err)
			}
		})
	}
	for _, primary := range []bool{true, false} {
		a, b := validProvider(), validProvider()
		if primary {
			a.codeErr = failure
		} else {
			b.codeErr = failure
		}
		if _, err := newVerified(a, b).TreasuryIsContract(context.Background(), address); !errors.Is(err, failure) {
			t.Fatalf("code error %v", err)
		}
	}
	a, b := validProvider(), validProvider()
	a.code = []byte{1}
	b.code = []byte{1}
	a.callResult = []byte{0, 0, 0, 0}
	b.callResult = []byte{0, 0, 0, 0}
	if _, err := newVerified(a, b).VerifyTreasury(context.Background(), address, "proof", nil); !errors.Is(err, ErrInvalidTreasuryProof) {
		t.Fatalf("bad contract magic %v", err)
	}
}
