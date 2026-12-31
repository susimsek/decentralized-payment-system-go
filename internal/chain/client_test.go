package chain

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
)

type rpcMock struct {
	chainID         *big.Int
	head            uint64
	transaction     *types.Transaction
	txErr           error
	receipt         *types.Receipt
	receiptErr      error
	header          *types.Header
	finalizedHeader *types.Header
	headerErr       error
	blockErr        error
}

func (m *rpcMock) ChainId(context.Context) (*hexutil.Big, error) {
	value := hexutil.Big(*m.chainID)
	return &value, nil
}

func (m *rpcMock) BlockNumber(context.Context) (hexutil.Uint64, error) {
	if m.blockErr != nil {
		return 0, m.blockErr
	}
	return hexutil.Uint64(m.head), nil
}

func (m *rpcMock) GetTransactionByHash(context.Context, common.Hash) (json.RawMessage, error) {
	if m.txErr != nil {
		return nil, m.txErr
	}
	if m.transaction == nil {
		return json.RawMessage("null"), nil
	}
	return json.Marshal(m.transaction)
}

func (m *rpcMock) GetTransactionReceipt(context.Context, common.Hash) (json.RawMessage, error) {
	if m.receiptErr != nil {
		return nil, m.receiptErr
	}
	if m.receipt == nil {
		return json.RawMessage("null"), nil
	}
	return json.Marshal(m.receipt)
}

func (m *rpcMock) GetBlockByNumber(_ context.Context, number string, _ bool) (*types.Header, error) {
	if number == "finalized" && m.finalizedHeader != nil {
		return m.finalizedHeader, m.headerErr
	}
	return m.header, m.headerErr
}

func dialMock(t *testing.T, api *rpcMock) *Client {
	t.Helper()
	server := rpc.NewServer()
	if err := server.RegisterName("eth", api); err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server)
	t.Cleanup(httpServer.Close)
	client, err := Dial(context.Background(), httpServer.URL, api.chainID.Uint64(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func signedTransfer(t *testing.T, chainID uint64, to common.Address, value int64, data []byte) (*types.Transaction, common.Address) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	unsigned := types.NewTx(&types.LegacyTx{Nonce: 1, To: &to, Value: big.NewInt(value), Gas: 21_000, GasPrice: big.NewInt(1), Data: data})
	tx, err := types.SignTx(unsigned, types.LatestSignerForChainID(new(big.Int).SetUint64(chainID)), key)
	if err != nil {
		t.Fatal(err)
	}
	return tx, crypto.PubkeyToAddress(key.PublicKey)
}

func TestDialValidatesConnectionAndConfiguredChain(t *testing.T) {
	api := &rpcMock{chainID: big.NewInt(31337)}
	server := rpc.NewServer()
	if err := server.RegisterName("eth", api); err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server)
	defer httpServer.Close()
	client, err := Dial(context.Background(), httpServer.URL, 31337, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	if _, err := Dial(context.Background(), httpServer.URL, 1, time.Second); err == nil {
		t.Fatal("Dial() accepted a mismatched chain ID")
	}
	if _, err := Dial(context.Background(), "http://127.0.0.1:1", 31337, time.Second); err == nil {
		t.Fatal("Dial() accepted an unreachable endpoint")
	}
}

func TestDialVerifiedRequiresTwoMatchingProviders(t *testing.T) {
	newEndpoint := func(chainID int64) string {
		t.Helper()
		server := rpc.NewServer()
		if err := server.RegisterName("eth", &rpcMock{chainID: big.NewInt(chainID)}); err != nil {
			t.Fatal(err)
		}
		httpServer := httptest.NewServer(server)
		t.Cleanup(httpServer.Close)
		return httpServer.URL
	}
	first, second, wrong := newEndpoint(31337), newEndpoint(31337), newEndpoint(1)
	if _, err := DialVerified(context.Background(), first, second, 31337, time.Second, nil); err == nil {
		t.Fatal("DialVerified() accepted a missing checkpoint store")
	}
	client, err := DialVerified(context.Background(), first, second, 31337, time.Second, &memoryCheckpoints{})
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
	for _, tc := range []struct{ name, first, second string }{
		{"same endpoint", first, first},
		{"missing endpoint", first, ""},
		{"wrong first chain", wrong, second},
		{"wrong second chain", first, wrong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DialVerified(context.Background(), tc.first, tc.second, 31337, time.Second, &memoryCheckpoints{}); err == nil {
				t.Fatal("DialVerified() unexpectedly succeeded")
			}
		})
	}
}

func TestReadyReportsRPCResult(t *testing.T) {
	api := &rpcMock{chainID: big.NewInt(31337), head: 42}
	if err := dialMock(t, api).Ready(context.Background()); err != nil {
		t.Fatalf("Ready() error = %v", err)
	}
	api.blockErr = errors.New("rpc unavailable")
	if err := dialMock(t, api).Ready(context.Background()); err == nil {
		t.Fatal("Ready() succeeded while the RPC was unavailable")
	}
}

func TestFinalityChecksReceiptAndCheckpoint(t *testing.T) {
	block := &types.Header{Number: big.NewInt(10), Time: 1, Difficulty: big.NewInt(1), GasLimit: 30_000_000}
	txHash := common.HexToHash("0x123")
	api := &rpcMock{chainID: big.NewInt(31337), header: block, receipt: &types.Receipt{Status: 1, TxHash: txHash, BlockNumber: big.NewInt(10), BlockHash: block.Hash(), Logs: []*types.Log{}}}
	client := dialMock(t, api)
	evidence, finalized, err := client.finality(context.Background(), txHash.Hex())
	if err != nil || evidence.blockNumber != 10 || finalized != 10 {
		t.Fatalf("finality() = %#v, %d, %v", evidence, finalized, err)
	}
	if got, err := client.blockHash(context.Background(), 10); err != nil || got != block.Hash() {
		t.Fatalf("blockHash() = %s, %v", got, err)
	}
	if _, _, err := client.finality(context.Background(), common.Hash{}.Hex()); !errors.Is(err, ErrReceiptUncertain) {
		t.Fatalf("mismatched receipt = %v", err)
	}
	if _, err := client.blockHash(context.Background(), 11); !errors.Is(err, ErrReceiptUncertain) {
		t.Fatalf("mismatched checkpoint = %v", err)
	}
	api.finalizedHeader = &types.Header{Number: big.NewInt(10), Time: 2, Difficulty: big.NewInt(1), GasLimit: 30_000_000}
	if _, err := client.finalizedHead(context.Background()); !errors.Is(err, ErrProviderDisagreement) {
		t.Fatalf("inconsistent finalized header = %v", err)
	}
}

func TestVerifyTransferChecksTransactionFacts(t *testing.T) {
	chainID := uint64(31337)
	recipient := common.HexToAddress("0x2222222222222222222222222222222222222222")
	validTx, payer := signedTransfer(t, chainID, recipient, 100, nil)
	for _, tc := range []struct {
		name        string
		transaction *types.Transaction
		err         error
		payer       common.Address
		recipient   common.Address
		amount      string
		want        error
		wantMessage string
	}{
		{name: "valid signed native transfer", transaction: validTx, payer: payer, recipient: recipient, amount: "100"},
		{name: "transaction missing", payer: payer, recipient: recipient, amount: "100", want: ErrTransactionNotFound},
		{name: "RPC failure", err: errors.New("rpc unavailable"), payer: payer, recipient: recipient, amount: "100", wantMessage: "read transaction: rpc unavailable"},
		{name: "wrong chain", transaction: func() *types.Transaction { tx, _ := signedTransfer(t, 1, recipient, 100, nil); return tx }(), payer: payer, recipient: recipient, amount: "100", want: ErrInvalidTransfer},
		{name: "wrong recipient", transaction: validTx, payer: payer, recipient: common.Address{}, amount: "100", want: ErrInvalidTransfer},
		{name: "wrong amount", transaction: validTx, payer: payer, recipient: recipient, amount: "101", want: ErrInvalidTransfer},
		{name: "wrong payer", transaction: validTx, payer: common.Address{}, recipient: recipient, amount: "100", want: ErrInvalidTransfer},
		{name: "contract call", transaction: func() *types.Transaction { tx, _ := signedTransfer(t, chainID, recipient, 100, []byte{1}); return tx }(), payer: payer, recipient: recipient, amount: "100", want: ErrInvalidTransfer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &rpcMock{chainID: new(big.Int).SetUint64(chainID), transaction: tc.transaction, txErr: tc.err}
			err := dialMock(t, api).VerifyTransfer(context.Background(), validTx.Hash().Hex(), tc.payer.Hex(), tc.recipient.Hex(), tc.amount)
			if tc.wantMessage != "" {
				assertErrorMessage(t, err, tc.wantMessage)
				return
			}
			if tc.want == nil && err != nil {
				t.Fatalf("VerifyTransfer() error = %v", err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("VerifyTransfer() error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestReconcileReceiptOutcomes(t *testing.T) {
	chainID := big.NewInt(31337)
	block := &types.Header{Number: big.NewInt(10), Time: 1, Difficulty: big.NewInt(1), GasLimit: 30_000_000}
	blockHash := block.Hash()
	for _, tc := range []struct {
		name          string
		head          uint64
		receipt       *types.Receipt
		receiptErr    error
		header        *types.Header
		headerErr     error
		blockErr      error
		confirmations uint64
		wantStatus    string
		wantReason    string
		wantErr       error
	}{
		{name: "confirmed", head: 11, receipt: &types.Receipt{Status: types.ReceiptStatusSuccessful, BlockNumber: big.NewInt(10), BlockHash: blockHash, Logs: []*types.Log{}}, header: block, confirmations: 2, wantStatus: "confirmed", wantReason: "confirmation_policy_met"},
		{name: "awaiting confirmations", head: 10, receipt: &types.Receipt{Status: types.ReceiptStatusSuccessful, BlockNumber: big.NewInt(10), BlockHash: blockHash, Logs: []*types.Log{}}, header: block, confirmations: 2, wantStatus: "submitted", wantReason: "awaiting_confirmations"},
		{name: "failed receipt", head: 11, receipt: &types.Receipt{Status: types.ReceiptStatusFailed, BlockNumber: big.NewInt(10), BlockHash: blockHash, Logs: []*types.Log{}}, header: block, confirmations: 2, wantStatus: "failed", wantReason: "receipt_failed"},
		{name: "receipt not found", wantErr: ErrReceiptNotFound},
		{name: "receipt RPC failure", receiptErr: errors.New("rpc unavailable"), wantErr: errors.New("rpc unavailable")},
		{name: "head RPC failure", head: 11, receipt: &types.Receipt{Status: types.ReceiptStatusSuccessful, BlockNumber: big.NewInt(10), BlockHash: blockHash, Logs: []*types.Log{}}, blockErr: errors.New("rpc unavailable"), wantErr: errors.New("read latest block: rpc unavailable")},
		{name: "receipt block unavailable", head: 11, receipt: &types.Receipt{Status: types.ReceiptStatusSuccessful, BlockNumber: big.NewInt(10), BlockHash: blockHash, Logs: []*types.Log{}}, headerErr: errors.New("header unavailable"), wantErr: errors.New("read receipt block: header unavailable")},
		{name: "noncanonical receipt", head: 11, receipt: &types.Receipt{Status: types.ReceiptStatusSuccessful, BlockNumber: big.NewInt(10), BlockHash: blockHash, Logs: []*types.Log{}}, header: &types.Header{Number: big.NewInt(10), Time: 2, Difficulty: big.NewInt(1), GasLimit: 30_000_000}, confirmations: 2, wantErr: ErrReceiptUncertain},
		{name: "missing receipt number", head: 11, receipt: &types.Receipt{Status: types.ReceiptStatusSuccessful, BlockHash: blockHash, Logs: []*types.Log{}}, confirmations: 2, wantErr: ErrReceiptUncertain},
		{name: "head behind receipt", head: 9, receipt: &types.Receipt{Status: types.ReceiptStatusSuccessful, BlockNumber: big.NewInt(10), BlockHash: blockHash, Logs: []*types.Log{}}, confirmations: 2, wantErr: ErrReceiptUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &rpcMock{chainID: chainID, head: tc.head, receipt: tc.receipt, receiptErr: tc.receiptErr, header: tc.header, headerErr: tc.headerErr, blockErr: tc.blockErr}
			observation, err := dialMock(t, api).observe(context.Background(), common.Hash{}.Hex(), tc.confirmations)
			if tc.wantErr != nil {
				assertErrorMessage(t, err, tc.wantErr.Error())
				return
			}
			if err != nil || observation.status != tc.wantStatus || observation.reason != tc.wantReason {
				t.Fatalf("observe() = %q, %q, %v; want %q, %q", observation.status, observation.reason, err, tc.wantStatus, tc.wantReason)
			}
			if tc.receipt != nil && observation.evidence.blockHash != tc.receipt.BlockHash {
				t.Fatalf("block hash = %q, want %q", observation.evidence.blockHash, tc.receipt.BlockHash)
			}
		})
	}
}

func TestExtractReceiptEvidenceRejectsMalformedReceipts(t *testing.T) {
	txHash := common.HexToHash("0x123")
	valid := types.Receipt{TxHash: txHash, BlockHash: common.HexToHash("0x456"), BlockNumber: big.NewInt(10), Status: types.ReceiptStatusSuccessful}
	for _, tc := range []struct {
		name   string
		change func(*types.Receipt)
	}{
		{"missing block number", func(r *types.Receipt) { r.BlockNumber = nil }},
		{"negative block number", func(r *types.Receipt) { r.BlockNumber = big.NewInt(-1) }},
		{"oversized block number", func(r *types.Receipt) { r.BlockNumber = new(big.Int).Lsh(big.NewInt(1), 64) }},
		{"wrong transaction", func(r *types.Receipt) { r.TxHash = common.HexToHash("0x999") }},
		{"unknown status", func(r *types.Receipt) { r.Status = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := valid
			tc.change(&invalid)
			if _, err := extractReceiptEvidence(&invalid, txHash); !errors.Is(err, ErrReceiptUncertain) {
				t.Fatalf("extractReceiptEvidence() = %v", err)
			}
		})
	}
	if _, err := extractReceiptEvidence(nil, txHash); !errors.Is(err, ErrReceiptUncertain) {
		t.Fatalf("nil receipt = %v", err)
	}
	got, err := extractReceiptEvidence(&valid, txHash)
	if err != nil || got.transactionHash != txHash || got.blockHash != valid.BlockHash || got.blockNumber != 10 || got.status != types.ReceiptStatusSuccessful {
		t.Fatalf("valid evidence = %#v, %v", got, err)
	}
}

func assertErrorMessage(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
