package repository

import (
	"log/slog"
	"sync"
	"time"

	"github.com/dgraph-io/ristretto/v2"
	"github.com/susimsek/decentralized-payment-system-go/internal/tenancy"
)

const missingKeyTTL = time.Minute
const missingKeyCapacity = 4096

// The index enforces the existing admission limit and makes expiry testable;
// negative values are stored only in Ristretto. Neither holds raw API keys.
type missingKeyCache struct {
	mu            sync.Mutex
	entries       map[[32]byte]time.Time
	cache         *ristretto.Cache[string, [32]byte]
	initAttempted bool
	closed        bool
	revision      uint64
	now           func() time.Time
}

func newMissingKeyCache() *missingKeyCache {
	return &missingKeyCache{entries: make(map[[32]byte]time.Time), now: time.Now}
}

func (c *missingKeyCache) initialize() bool {
	if c.initAttempted || c.closed {
		return c.cache != nil
	}
	c.initAttempted = true
	cache, err := ristretto.NewCache(&ristretto.Config[string, [32]byte]{
		NumCounters: missingKeyCapacity * 10, MaxCost: missingKeyCapacity,
		BufferItems: 64, IgnoreInternalCost: true,
	})
	if err != nil {
		slog.Error("initialize negative key cache", "error", err)
		return false
	}
	c.cache = cache
	return true
}

func (c *missingKeyCache) contains(digest [32]byte) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	expires, ok := c.entries[digest]
	if !ok || c.cache == nil {
		return false
	}
	if !c.now().Before(expires) {
		c.cache.Del(string(digest[:]))
		c.cache.Wait()
		delete(c.entries, digest)
		return false
	}
	value, found := c.cache.Get(string(digest[:]))
	if !found || value != digest {
		delete(c.entries, digest)
		return false
	}
	return true
}

func (c *missingKeyCache) generation() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.revision
}

func (c *missingKeyCache) add(digest [32]byte, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation != c.revision || !c.initialize() {
		return
	}
	now := c.now()
	if len(c.entries) >= missingKeyCapacity {
		for key, expires := range c.entries {
			if !now.Before(expires) {
				c.cache.Del(string(key[:]))
				delete(c.entries, key)
			}
		}
		c.cache.Wait()
		if len(c.entries) >= missingKeyCapacity {
			return
		}
	}
	if !c.cache.SetWithTTL(string(digest[:]), digest, 1, missingKeyTTL) {
		return
	}
	// A write is buffered and may be rejected by Ristretto's admission policy.
	c.cache.Wait()
	if value, ok := c.cache.Get(string(digest[:])); ok && value == digest {
		c.entries[digest] = now.Add(missingKeyTTL)
	}
}

func (c *missingKeyCache) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	if c.cache != nil {
		c.cache.Close()
		c.cache = nil
	}
	clear(c.entries)
}

// invalidateIssuedKey must be called after the issuing transaction commits.
// The mutex and Wait prevent a buffered set from reviving an invalidated miss.
func (r *Credentials) invalidateIssuedKey(secret string) {
	if secret == "" {
		return
	}
	digest := tenancy.KeyHash(secret)
	r.missing.mu.Lock()
	defer r.missing.mu.Unlock()
	r.missing.revision++
	if r.missing.cache != nil {
		r.missing.cache.Del(string(digest[:]))
		r.missing.cache.Wait()
	}
	delete(r.missing.entries, digest)
}
