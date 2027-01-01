package chain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/susimsek/decentralized-payment-system-go/internal/checkpoint"
)

var ErrInvalidTreasuryProof = errors.New("invalid treasury ownership proof")

const eip1271ABI = `[{"type":"function","name":"isValidSignature","stateMutability":"view","inputs":[{"name":"hash","type":"bytes32"},{"name":"signature","type":"bytes"}],"outputs":[{"name":"magicValue","type":"bytes4"}]}]`

func (c *Client) codeAt(ctx context.Context, address common.Address, hash *common.Hash) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if hash == nil {
		return c.rpc.CodeAt(ctx, address, nil)
	}
	return c.rpc.CodeAtHash(ctx, address, *hash)
}

func (c *Client) callAt(ctx context.Context, address common.Address, data []byte, hash common.Hash) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return c.rpc.CallContractAtHash(ctx, ethereum.CallMsg{To: &address, Data: data}, hash)
}

// TreasuryIsContract compares both providers before choosing the proof deadline.
func (v *Verified) TreasuryIsContract(ctx context.Context, address common.Address) (bool, error) {
	a, err := v.primary.codeAt(ctx, address, nil)
	if err != nil {
		return false, err
	}
	b, err := v.verification.codeAt(ctx, address, nil)
	if err != nil {
		return false, err
	}
	if !bytes.Equal(a, b) {
		return false, ErrProviderDisagreement
	}
	return len(a) != 0, nil
}

// VerifyTreasury proves ownership at the providers' common finalized checkpoint.
func (v *Verified) VerifyTreasury(ctx context.Context, address common.Address, message string, signature []byte) (checkpoint.State, error) {
	if address == (common.Address{}) || message == "" || isCounterfactualSignature(signature) {
		return checkpoint.State{}, ErrInvalidTreasuryProof
	}
	first, err := v.primary.finalizedHead(ctx)
	if err != nil {
		return checkpoint.State{}, v.freezeOnFinalityConflict(ctx, err)
	}
	second, err := v.verification.finalizedHead(ctx)
	if err != nil {
		return checkpoint.State{}, v.freezeOnFinalityConflict(ctx, err)
	}
	anchor, err := v.advanceCheckpoint(ctx, first, second)
	if err != nil {
		return checkpoint.State{}, err
	}
	a, err := v.primary.codeAt(ctx, address, &anchor.Hash)
	if err != nil {
		return checkpoint.State{}, err
	}
	b, err := v.verification.codeAt(ctx, address, &anchor.Hash)
	if err != nil {
		return checkpoint.State{}, err
	}
	if !bytes.Equal(a, b) {
		return checkpoint.State{}, ErrProviderDisagreement
	}
	digest := accounts.TextHash([]byte(message))
	if len(a) == 0 {
		if err := verifyEOA(address, digest, signature); err != nil {
			return checkpoint.State{}, err
		}
		return anchor, nil
	}
	contract, err := abi.JSON(strings.NewReader(eip1271ABI))
	if err != nil {
		return checkpoint.State{}, fmt.Errorf("parse signature ABI: %w", err)
	}
	var hash [32]byte
	copy(hash[:], digest)
	data, err := contract.Pack("isValidSignature", hash, signature)
	if err != nil {
		return checkpoint.State{}, fmt.Errorf("encode signature call: %w", err)
	}
	firstResult, err := v.primary.callAt(ctx, address, data, anchor.Hash)
	if err != nil {
		return checkpoint.State{}, err
	}
	secondResult, err := v.verification.callAt(ctx, address, data, anchor.Hash)
	if err != nil {
		return checkpoint.State{}, err
	}
	magic := []byte{0x16, 0x26, 0xba, 0x7e}
	if !bytes.Equal(firstResult, secondResult) {
		return checkpoint.State{}, ErrProviderDisagreement
	}
	if len(firstResult) < len(magic) || !bytes.Equal(firstResult[:len(magic)], magic) {
		return checkpoint.State{}, ErrInvalidTreasuryProof
	}
	return anchor, nil
}

func verifyEOA(address common.Address, digest, signature []byte) error {
	if len(signature) != 65 {
		return ErrInvalidTreasuryProof
	}
	copySignature := append([]byte(nil), signature...)
	if copySignature[64] == 27 || copySignature[64] == 28 {
		copySignature[64] -= 27
	}
	if copySignature[64] > 1 {
		return ErrInvalidTreasuryProof
	}
	public, err := crypto.SigToPub(digest, copySignature)
	if err != nil || crypto.PubkeyToAddress(*public) != address {
		return ErrInvalidTreasuryProof
	}
	return nil
}

func isCounterfactualSignature(signature []byte) bool {
	if len(signature) < 32 {
		return false
	}
	for i, b := range signature[len(signature)-32:] {
		if (i%2 == 0 && b != 0x64) || (i%2 == 1 && b != 0x92) {
			return false
		}
	}
	return true
}
