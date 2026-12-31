package upload115

import (
	"context"
	"io"
	"sync"
	"time"
)

// TokenBucket implements a thread-safe byte-level token bucket rate limiter.
// rateBPS <= 0 disables throttling completely.
type TokenBucket struct {
	mu      sync.Mutex
	rateBPS float64
	burst   float64
	tokens  float64
	last    time.Time
	nowFn   func() time.Time
}

// NewTokenBucket creates a token bucket limiting throughput to kbps KiB/s (0 = unlimited).
func NewTokenBucket(kbps int64) *TokenBucket {
	return NewTokenBucketWithClock(kbps, time.Now)
}

// NewTokenBucketWithClock creates a token bucket with a custom clock (useful for tests).
func NewTokenBucketWithClock(kbps int64, nowFn func() time.Time) *TokenBucket {
	if nowFn == nil {
		nowFn = time.Now
	}
	tb := &TokenBucket{
		nowFn: nowFn,
		last:  nowFn(),
	}
	tb.SetLimitKBPS(kbps)
	return tb
}

// SetLimitKBPS updates the throughput limit dynamically (0 disables rate limiting).
// Calling with the same effective rate is an idempotent no-op so periodic polling
// never resets remaining tokens or the refill timestamp.
func (tb *TokenBucket) SetLimitKBPS(kbps int64) {
	if tb == nil {
		return
	}
	tb.mu.Lock()
	defer tb.mu.Unlock()
	var rate float64
	if kbps > 0 {
		rate = float64(kbps) * 1024.0
	}
	if rate == tb.rateBPS {
		return
	}
	if rate <= 0 {
		tb.rateBPS = 0
		tb.burst = 0
		tb.tokens = 0
		return
	}
	burst := rate
	if burst < 32*1024 {
		burst = 32 * 1024
	}
	tb.rateBPS = rate
	tb.burst = burst
	tb.tokens = burst
	tb.last = tb.nowFn()
}

// Wait blocks until n bytes are permitted or ctx is cancelled.
func (tb *TokenBucket) Wait(ctx context.Context, n int) error {
	if tb == nil || n <= 0 {
		return nil
	}
	remaining := float64(n)
	for remaining > 0 {
		tb.mu.Lock()
		if tb.rateBPS <= 0 {
			tb.mu.Unlock()
			return nil
		}
		now := tb.nowFn()
		elapsed := now.Sub(tb.last).Seconds()
		if elapsed > 0 {
			tb.tokens += elapsed * tb.rateBPS
			if tb.tokens > tb.burst {
				tb.tokens = tb.burst
			}
			tb.last = now
		}
		// Consume in chunks up to burst so large reads work smoothly.
		take := remaining
		if take > tb.burst {
			take = tb.burst
		}
		if tb.tokens >= take {
			tb.tokens -= take
			remaining -= take
			tb.mu.Unlock()
			continue
		}
		deficit := take - tb.tokens
		waitDur := time.Duration(deficit / tb.rateBPS * float64(time.Second))
		if waitDur < time.Millisecond {
			waitDur = time.Millisecond
		}
		tb.mu.Unlock()

		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return nil
}

// ProgressReader wraps an io.Reader with optional TokenBucket throttling and byte-progress callbacks.
type ProgressReader struct {
	ctx        context.Context
	r          io.Reader
	limiter    *TokenBucket
	onProgress func(delta int64)
}

func NewProgressReader(ctx context.Context, r io.Reader, limiter *TokenBucket, onProgress func(delta int64)) *ProgressReader {
	return &ProgressReader{
		ctx:        ctx,
		r:          r,
		limiter:    limiter,
		onProgress: onProgress,
	}
}

func (pr *ProgressReader) Read(p []byte) (int, error) {
	if err := pr.ctx.Err(); err != nil {
		return 0, err
	}
	// Cap single read chunk when rate-limited so pacing stays smooth.
	readBuf := p
	if pr.limiter != nil {
		pr.limiter.mu.Lock()
		limited := pr.limiter.rateBPS > 0
		pr.limiter.mu.Unlock()
		if limited && len(readBuf) > 32*1024 {
			readBuf = readBuf[:32*1024]
		}
	}
	n, err := pr.r.Read(readBuf)
	if n > 0 {
		if pr.limiter != nil {
			if wErr := pr.limiter.Wait(pr.ctx, n); wErr != nil {
				return n, wErr
			}
		}
		if pr.onProgress != nil {
			pr.onProgress(int64(n))
		}
	}
	return n, err
}
