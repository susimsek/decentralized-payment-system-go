package chain

import (
	"fmt"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// Sender is an immutable property of a signed transaction, but provider
// availability, transaction presence and chain canonicality are not cached.
type transactionOrigin struct {
	hash   common.Hash
	sender common.Address
}

type originCache struct {
	entries *ristretto.Cache[string, transactionOrigin]
}

func newOriginCache() (*originCache, error) {
	entries, err := ristretto.NewCache(&ristretto.Config[string, transactionOrigin]{
		NumCounters: 10240, MaxCost: 1024, BufferItems: 64, IgnoreInternalCost: true,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize transaction origin cache: %w", err)
	}
	return &originCache{entries: entries}, nil
}

func (c *Client) transactionSender(tx *types.Transaction) (common.Address, error) {
	hash := tx.Hash()
	key := string(hash[:])
	if c.origins != nil {
		if origin, ok := c.origins.entries.Get(key); ok && origin.hash == hash {
			return origin.sender, nil
		}
	}
	sender, err := types.Sender(types.LatestSignerForChainID(c.chainID), tx)
	if err != nil {
		return common.Address{}, err
	}
	if c.origins != nil {
		c.origins.entries.Set(key, transactionOrigin{hash: hash, sender: sender}, 1)
	}
	return sender, nil
}
