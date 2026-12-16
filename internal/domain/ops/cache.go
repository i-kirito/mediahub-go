package ops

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

// ttlCache provides thread-safe TTL caching with per-key singleflight deduplication.
type ttlCache struct {
	mu       sync.Mutex
	ttl      time.Duration
	now      func() time.Time
	entries  map[string]cacheEntry
	inflight map[string]*flightCall
}

func newTTLCache(ttl time.Duration, nowFn func() time.Time) *ttlCache {
	if ttl <= 0 {
		ttl = 5 * time.Minute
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

func (c *ttlCache) GetOrLoad(ctx context.Context, key string, forceRefresh bool, loader func(context.Context) (any, error)) (any, bool, error) {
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
		c.entries[key] = cacheEntry{
			value:     val,
			expiresAt: c.now().Add(c.ttl),
		}
	}
	delete(c.inflight, key)
	call.wg.Done()
	c.mu.Unlock()

	return val, false, err
}

// SetTTL updates the TTL applied to subsequent cache writes.
func (c *ttlCache) SetTTL(ttl time.Duration) {
	if c == nil || ttl <= 0 {
		return
	}
	c.mu.Lock()
	c.ttl = ttl
	c.mu.Unlock()
}

func (c *ttlCache) InvalidateAll() {
	c.mu.Lock()
	c.entries = make(map[string]cacheEntry)
	c.mu.Unlock()
}
