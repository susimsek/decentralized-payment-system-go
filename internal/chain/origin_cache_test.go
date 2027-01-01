package chain

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
)

type originRPC struct {
	tx    *types.Transaction
	calls int
	err   error
}

func (s *originRPC) GetTransactionByHash(context.Context, common.Hash) (json.RawMessage, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	if s.tx == nil {
		return json.RawMessage("null"), nil
	}
	return json.Marshal(s.tx)
}

func newOriginTestClient(t *testing.T, api *originRPC) *Client {
	t.Helper()
	server := rpc.NewServer()
	t.Cleanup(server.Stop)
	if err := server.RegisterName("eth", api); err != nil {
		t.Fatal(err)
	}
	origins, err := newOriginCache()
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{rpc: ethclient.NewClient(rpc.DialInProc(server)), chainID: big.NewInt(31337), timeout: time.Second, origins: origins}
	t.Cleanup(client.Close)
	return client
}

func TestOriginCacheAlwaysFetchesFreshTransactionAndChecksPayment(t *testing.T) {
	recipient := common.HexToAddress("0x2222222222222222222222222222222222222222")
	tx, payer := signedTransfer(t, 31337, recipient, 100, nil)
	api := &originRPC{tx: tx}
	client := newOriginTestClient(t, api)
	verify := func(payer, recipient common.Address, amount string) error {
		return client.VerifyTransfer(context.Background(), tx.Hash().Hex(), payer.Hex(), recipient.Hex(), amount)
	}
	if err := verify(payer, recipient, "100"); err != nil {
		t.Fatal(err)
	}
	client.origins.entries.Wait()
	key := tx.Hash()
	if origin, ok := client.origins.entries.Get(string(key[:])); !ok || origin.hash != key || origin.sender != payer {
		t.Fatalf("cached origin = %+v, %t", origin, ok)
	}
	if err := verify(common.Address{}, recipient, "100"); !errors.Is(err, ErrInvalidTransfer) {
		t.Fatalf("wrong payer = %v", err)
	}
	if err := verify(payer, recipient, "101"); !errors.Is(err, ErrInvalidTransfer) {
		t.Fatalf("wrong amount = %v", err)
	}
	if api.calls != 3 {
		t.Fatalf("transaction reads = %d", api.calls)
	}
	api.tx = nil
	if err := verify(payer, recipient, "100"); !errors.Is(err, ErrTransactionNotFound) {
		t.Fatalf("transaction disappeared = %v", err)
	}
	api.err = errors.New("provider unavailable")
	if err := verify(payer, recipient, "100"); err == nil || err.Error() != "read transaction: provider unavailable" {
		t.Fatalf("provider failure = %v", err)
	}
}

func TestOriginCachesAreProviderLocalAndDoNotCacheInvalidSignatures(t *testing.T) {
	recipient := common.HexToAddress("0x2222222222222222222222222222222222222222")
	tx, payer := signedTransfer(t, 31337, recipient, 100, nil)
	primary := newOriginTestClient(t, &originRPC{tx: tx})
	verification := newOriginTestClient(t, &originRPC{tx: tx})
	if err := primary.VerifyTransfer(context.Background(), tx.Hash().Hex(), payer.Hex(), recipient.Hex(), "100"); err != nil {
		t.Fatal(err)
	}
	primary.origins.entries.Wait()
	hash := tx.Hash()
	if _, ok := verification.origins.entries.Get(string(hash[:])); ok {
		t.Fatal("provider caches must not be shared")
	}
	unsigned := types.NewTx(&types.LegacyTx{To: &recipient, Value: big.NewInt(100), Gas: 21000, GasPrice: big.NewInt(1)})
	if _, err := verification.transactionSender(unsigned); err == nil {
		t.Fatal("unsigned transaction accepted")
	}
	verification.origins.entries.Wait()
	unsignedHash := unsigned.Hash()
	if _, ok := verification.origins.entries.Get(string(unsignedHash[:])); ok {
		t.Fatal("invalid signature cached")
	}
}

func TestCachedOriginDoesNotHideProviderDisagreement(t *testing.T) {
	recipient := common.HexToAddress("0x2222222222222222222222222222222222222222")
	tx, payer := signedTransfer(t, 31337, recipient, 100, nil)
	firstAPI, secondAPI := &originRPC{tx: tx}, &originRPC{tx: tx}
	first, second := newOriginTestClient(t, firstAPI), newOriginTestClient(t, secondAPI)
	verified := &Verified{primary: first, verification: second, checkpoints: &memoryCheckpoints{}}
	if err := verified.VerifyTransfer(context.Background(), tx.Hash().Hex(), payer.Hex(), recipient.Hex(), "100"); err != nil {
		t.Fatal(err)
	}
	first.origins.entries.Wait()
	second.origins.entries.Wait()
	secondAPI.tx = nil
	if err := verified.VerifyTransfer(context.Background(), tx.Hash().Hex(), payer.Hex(), recipient.Hex(), "100"); !errors.Is(err, ErrProviderDisagreement) {
		t.Fatalf("provider disagreement = %v", err)
	}
	if firstAPI.calls != 2 || secondAPI.calls != 2 {
		t.Fatalf("RPC reads: %d, %d", firstAPI.calls, secondAPI.calls)
	}
}
