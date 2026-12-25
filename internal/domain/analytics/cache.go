package analytics

import (
	"context"
	"sync"
	"time"
)

type cacheEntry struct {
	value     any
	expiresAt time.Time
}

type flightCall struct {
	wg  sync.WaitGroup
	val any
	err error
}

// ttlCache is a lightweight, race-safe in-memory TTL cache with per-key
// singleflight deduplication to prevent cache stampedes against Emby APIs.
type ttlCache struct {
	mu       sync.Mutex
	ttl      time.Duration
	now      func() time.Time
	entries  map[string]cacheEntry
	inflight map[string]*flightCall
}

func newTTLCache(ttl time.Duration, nowFn func() time.Time) *ttlCache {
	if ttl <= 0 {
		ttl = 30 * time.Second
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &ttlCache{
		ttl:      ttl,
		now:      nowFn,
		entries:  make(map[string]cacheEntry),
		inflight: make(map[string]*flightCall),
	}
}

// GetOrLoad returns a cached value if valid and forceRefresh is false.
// Otherwise it executes loader once per concurrent key burst (singleflight)
// and stores the fresh value for the configured TTL.
// The boolean return indicates whether the result came from an existing cache hit.
func (c *ttlCache) GetOrLoad(ctx context.Context, key string, forceRefresh bool, loader func(context.Context) (any, error)) (any, bool, error) {
	return c.GetOrLoadDynamic(ctx, key, forceRefresh, nil, loader)
}

// GetOrLoadDynamic is GetOrLoad with a per-result TTL override:
//   - ttlFor returning a positive duration replaces the cache default TTL;
//   - ttlFor returning 0 uses the cache default TTL;
//   - ttlFor returning a negative duration skips storing the value in the cache
//     (used to avoid caching degraded snapshots while still serving them).
func (c *ttlCache) GetOrLoadDynamic(ctx context.Context, key string, forceRefresh bool, ttlFor func(any) time.Duration, loader func(context.Context) (any, error)) (any, bool, error) {
	now := c.now()

	c.mu.Lock()
	if !forceRefresh {
		if ent, ok := c.entries[key]; ok && now.Before(ent.expiresAt) {
			c.mu.Unlock()
			return ent.value, true, nil
		}
	}

	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		done := make(chan struct{})
		go func() {
			call.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
			return call.val, false, call.err
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}

	call := &flightCall{}
	call.wg.Add(1)
	c.inflight[key] = call
	c.mu.Unlock()

	val, err := loader(ctx)

	c.mu.Lock()
	call.val = val
	call.err = err
	if err == nil {
		ttl := c.ttl
		store := true
		if ttlFor != nil {
			custom := ttlFor(val)
			if custom < 0 {
				store = false
			} else if custom > 0 {
				ttl = custom
			}
		}
		if store {
			c.entries[key] = cacheEntry{
				value:     val,
				expiresAt: c.now().Add(ttl),
			}
		}
	}
	delete(c.inflight, key)
	call.wg.Done()
	c.mu.Unlock()

	return val, false, err
}

// Invalidate removes a single key from the cache.
func (c *ttlCache) Invalidate(key string) {
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

// InvalidateAll clears all cached entries.
func (c *ttlCache) InvalidateAll() {
	c.mu.Lock()
	c.entries = make(map[string]cacheEntry)
	c.mu.Unlock()
}
