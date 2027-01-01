package chain

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
)

type discoveryAdapterMock struct {
	blockErr   error
	nonceErr   error
	nonceBlock json.RawMessage
}

func (m *discoveryAdapterMock) GetBlockByNumber(_ context.Context, _ string, _ bool) (json.RawMessage, error) {
	if m.blockErr != nil {
		return nil, m.blockErr
	}
	return json.RawMessage("null"), nil
}

func (m *discoveryAdapterMock) GetTransactionCount(_ context.Context, _ common.Address, block json.RawMessage) (hexutil.Uint64, error) {
	m.nonceBlock = append(json.RawMessage(nil), block...)
	return 7, m.nonceErr
}

func TestDiscoveryAdaptersUseBoundedRPCAndCheckpointHash(t *testing.T) {
	server := rpc.NewServer()
	api := &discoveryAdapterMock{}
	if err := server.RegisterName("eth", api); err != nil {
		t.Fatal(err)
	}
	client := &Client{rpc: ethclient.NewClient(rpc.DialInProc(server)), timeout: time.Second}
	defer client.Close()
	hash := common.HexToHash("0x1234")
	address := common.HexToAddress("0x1111111111111111111111111111111111111111")
	nonce, err := client.nonceAt(context.Background(), address, hash)
	if err != nil || nonce != 7 {
		t.Fatalf("nonce = %d, %v", nonce, err)
	}
	var selector struct {
		BlockHash common.Hash `json:"blockHash"`
	}
	if err := json.Unmarshal(api.nonceBlock, &selector); err != nil || selector.BlockHash != hash {
		t.Fatalf("checkpoint selector = %s, %v", api.nonceBlock, err)
	}
	if _, err := client.nativeBlock(context.Background(), 100); !errors.Is(err, ethereum.NotFound) {
		t.Fatalf("missing block = %v", err)
	}
	api.blockErr = errors.New("upstream unavailable")
	if _, err := client.nativeBlock(context.Background(), 100); err == nil {
		t.Fatal("block failure suppressed")
	}
	api.nonceErr = errors.New("upstream unavailable")
	if _, err := client.nonceAt(context.Background(), address, hash); err == nil {
		t.Fatal("nonce failure suppressed")
	}
}
