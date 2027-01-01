package chain

import (
	"context"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestScanNativeBlockFindsAllPositiveDeposits(t *testing.T) {
	address := common.HexToAddress("0x1111111111111111111111111111111111111111")
	other := common.HexToAddress("0x2222222222222222222222222222222222222222")
	unrelated, _ := discoveryTransaction(t, 0, other, 1, nil)
	under, _ := discoveryTransaction(t, 1, address, 9, nil)
	over, _ := discoveryTransaction(t, 2, address, 11, nil)
	exact, _ := discoveryTransaction(t, 3, address, 10, nil)
	v, _, _ := discoveryVerified(discoveryBlock(unrelated, under, over, exact))
	result, err := v.ScanNativeBlock(context.Background(), 10, address.Hex(), "", "", 2)
	if err != nil || len(result.Transfers) != 3 {
		t.Fatalf("scan = %#v, %v", result, err)
	}
	if result.Transfers[0].AmountWei != "9" || result.Transfers[1].AmountWei != "11" || result.Transfers[2].AmountWei != "10" || result.Transfers[0].TransactionIndex != 1 || result.Transfers[1].TransactionIndex != 2 || result.Transfers[2].TransactionIndex != 3 {
		t.Fatalf("transfers = %#v", result.Transfers)
	}
}
