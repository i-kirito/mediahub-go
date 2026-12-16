package throttle

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

func (c *fakeClock) Sleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]time.Duration, len(c.sleeps))
	copy(out, c.sleeps)
	return out
}

func TestBatchThrottleEnforcesBatchCapAndCooldown(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)}
	bt := NewBatchThrottle(Config{
		BatchSize:               3,
		BatchCooldown:           45 * time.Second,
		ItemDelay:               2 * time.Second,
		CircuitBreakDuration:    5 * time.Minute,
		MaxCircuitBreakDuration: 30 * time.Minute,
		NowFunc:                 clk.Now,
		SleepFunc:               clk.Sleep,
	})

	ctx := context.Background()
	for i := 0; i < 7; i++ {
		if err := bt.Acquire(ctx); err != nil {
			t.Fatalf("Acquire(%d): %v", i, err)
		}
	}

	sleeps := clk.Sleeps()
	// Items 1..3: 0, 2s, 2s -> triggers 45s cooldown after item 3
	// Items 4..6: 45s, 2s, 2s -> triggers 45s cooldown after item 6
	// Item 7: 45s
	cooldowns := 0
	for _, d := range sleeps {
		if d == 45*time.Second {
			cooldowns++
		}
	}
	if cooldowns != 2 {
		t.Fatalf("expected exactly 2 batch cooldown sleeps of 45s, got sleeps=%v", sleeps)
	}

	snap := bt.Snapshot()
	if snap.TotalAcquired != 7 || snap.BatchesCompleted != 2 || snap.InBatch != 1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}
}

func TestBatchThrottleCircuitBreakerBackoffAndRunBatch(t *testing.T) {
	clk := &fakeClock{now: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)}
	bt := NewBatchThrottle(Config{
		BatchSize:               5,
		BatchCooldown:           30 * time.Second,
		CircuitBreakDuration:    2 * time.Minute,
		MaxCircuitBreakDuration: 6 * time.Minute,
		NowFunc:                 clk.Now,
		SleepFunc:               clk.Sleep,
	})

	items := []int{1, 2, 3, 4}
	res := RunBatch(context.Background(), bt, items, func(ctx context.Context, item int) error {
		if item == 3 {
			return fmt.Errorf("115 risk control 429: %w", ErrRateLimited)
		}
		return nil
	})

	if !res.RateLimited || !errors.Is(res.Err, ErrRateLimited) {
		t.Fatalf("expected RateLimited=true, got %+v", res)
	}
	if res.Processed != 2 {
		t.Fatalf("expected 2 processed before trip, got %d", res.Processed)
	}

	snap := bt.Snapshot()
	if snap.State != StateCircuitOpen || snap.TotalTrips != 1 {
		t.Fatalf("expected StateCircuitOpen with 1 trip, got %+v", snap)
	}

	// Second consecutive rate limit should double pause (4m), third should cap at 6m.
	p2 := bt.RecordRateLimit(0, "second hit")
	if p2 != 4*time.Minute {
		t.Fatalf("expected 4m backoff on second hit, got %s", p2)
	}
	p3 := bt.RecordRateLimit(0, "third hit")
	if p3 != 6*time.Minute {
		t.Fatalf("expected capped 6m backoff on third hit, got %s", p3)
	}

	// Acquire must wait the circuit break duration before succeeding.
	if err := bt.Acquire(context.Background()); err != nil {
		t.Fatalf("Acquire after circuit break: %v", err)
	}
	if snap2 := bt.Snapshot(); snap2.State != StateOpen {
		t.Fatalf("expected state open after waiting out circuit break, got %+v", snap2)
	}
}

func TestBatchThrottleContextCancelDuringCooldown(t *testing.T) {
	bt := NewBatchThrottle(Config{
		BatchSize:     1,
		BatchCooldown: 5 * time.Second,
	})
	if err := bt.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	err := bt.Acquire(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
}

func TestBatchThrottleConcurrentCallersSafe(t *testing.T) {
	bt := NewBatchThrottle(Config{
		BatchSize:     2,
		BatchCooldown: 5 * time.Millisecond,
	})
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := bt.Acquire(context.Background()); err != nil {
				t.Errorf("Acquire: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := bt.Snapshot().TotalAcquired; got != 6 {
		t.Fatalf("expected 6 total acquired, got %d", got)
	}
}
