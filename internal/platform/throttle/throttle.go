package throttle

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrRateLimited can be returned by callbacks passed to RunBatch to trigger the 115 circuit breaker.
var ErrRateLimited = errors.New("throttle: upstream rate limited")

// State describes the current anti-risk state of the batch throttler.
type State string

const (
	StateOpen        State = "open"
	StateCooling     State = "cooling"
	StateCircuitOpen State = "circuit_open"
)

// Config configures the 115 anti-risk batch throttler.
type Config struct {
	// BatchSize is the maximum number of operations allowed in one batch before cooling down.
	BatchSize int
	// BatchCooldown is the mandatory pause between consecutive batches.
	BatchCooldown time.Duration
	// ItemDelay is an optional minimum spacing between items within the same batch.
	ItemDelay time.Duration
	// CircuitBreakDuration is the base pause duration when a rate-limit / risk-control error is detected.
	CircuitBreakDuration time.Duration
	// MaxCircuitBreakDuration caps exponential backoff on repeated rate-limit hits.
	MaxCircuitBreakDuration time.Duration
	// NowFunc overrides time.Now for deterministic testing.
	NowFunc func() time.Time
	// SleepFunc overrides timer waiting for deterministic testing.
	SleepFunc func(ctx context.Context, d time.Duration) error
}

// Stats provides a snapshot of the throttler state for observability and /api/go/status.
type Stats struct {
	State                 State  `json:"state"`
	BatchSize             int    `json:"batch_size"`
	BatchCooldown         string `json:"batch_cooldown"`
	InBatch               int    `json:"in_batch"`
	BatchesCompleted      int64  `json:"batches_completed"`
	TotalAcquired         int64  `json:"total_acquired"`
	TotalTrips            int64  `json:"total_trips"`
	ConsecutiveRateLimits int    `json:"consecutive_rate_limits"`
	CooldownUntil         string `json:"cooldown_until,omitempty"`
	CircuitUntil          string `json:"circuit_until,omitempty"`
	LastTripReason        string `json:"last_trip_reason,omitempty"`
}

// BatchResult summarizes the outcome of RunBatch.
type BatchResult struct {
	Processed   int
	RateLimited bool
	Err         error
}

// BatchThrottle enforces strict batch size caps, inter-batch cooldowns, and rate-limit
// circuit breaking so 115 uploads/transfers never bunch up and trigger account bans.
type BatchThrottle struct {
	mu sync.Mutex

	batchSize               int
	batchCooldown           time.Duration
	itemDelay               time.Duration
	circuitBreakDuration    time.Duration
	maxCircuitBreakDuration time.Duration

	nowFn   func() time.Time
	sleepFn func(ctx context.Context, d time.Duration) error

	inBatch               int
	batchesCompleted      int64
	totalAcquired         int64
	totalTrips            int64
	consecutiveRateLimits int

	nextItemAllowed time.Time
	cooldownUntil   time.Time
	circuitUntil    time.Time
	lastTripReason  string
}

// NewBatchThrottle creates a BatchThrottle with safe anti-risk defaults.
func NewBatchThrottle(cfg Config) *BatchThrottle {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 5
	}
	if cfg.BatchCooldown <= 0 {
		cfg.BatchCooldown = 60 * time.Second
	}
	if cfg.ItemDelay < 0 {
		cfg.ItemDelay = 0
	}
	if cfg.CircuitBreakDuration <= 0 {
		cfg.CircuitBreakDuration = 10 * time.Minute
	}
	if cfg.MaxCircuitBreakDuration < cfg.CircuitBreakDuration {
		cfg.MaxCircuitBreakDuration = cfg.CircuitBreakDuration * 6
	}
	if cfg.NowFunc == nil {
		cfg.NowFunc = time.Now
	}
	if cfg.SleepFunc == nil {
		cfg.SleepFunc = defaultSleep
	}

	return &BatchThrottle{
		batchSize:               cfg.BatchSize,
		batchCooldown:           cfg.BatchCooldown,
		itemDelay:               cfg.ItemDelay,
		circuitBreakDuration:    cfg.CircuitBreakDuration,
		maxCircuitBreakDuration: cfg.MaxCircuitBreakDuration,
		nowFn:                   cfg.NowFunc,
		sleepFn:                 cfg.SleepFunc,
	}
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Acquire blocks until a slot is available under the batch cap, cooldown, and circuit breaker,
// or until ctx is cancelled.
func (t *BatchThrottle) Acquire(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		t.mu.Lock()
		now := t.nowFn()

		var waitUntil time.Time
		if t.circuitUntil.After(now) {
			waitUntil = t.circuitUntil
		}
		if t.cooldownUntil.After(now) && t.cooldownUntil.After(waitUntil) {
			waitUntil = t.cooldownUntil
		}
		if t.nextItemAllowed.After(now) && t.nextItemAllowed.After(waitUntil) {
			waitUntil = t.nextItemAllowed
		}

		if waitUntil.After(now) {
			waitDur := waitUntil.Sub(now)
			t.mu.Unlock()
			if err := t.sleepFn(ctx, waitDur); err != nil {
				return err
			}
			continue
		}

		// Grant one slot in the current batch.
		t.inBatch++
		t.totalAcquired++
		if t.inBatch >= t.batchSize {
			t.inBatch = 0
			t.batchesCompleted++
			t.cooldownUntil = now.Add(t.batchCooldown)
			t.nextItemAllowed = time.Time{}
		} else if t.itemDelay > 0 {
			t.nextItemAllowed = now.Add(t.itemDelay)
		}
		t.mu.Unlock()
		return nil
	}
}

// RecordRateLimit trips the circuit breaker immediately, pausing all callers with exponential backoff.
// If retryAfter is greater than the computed backoff, retryAfter is used (still capped at MaxCircuitBreakDuration).
func (t *BatchThrottle) RecordRateLimit(retryAfter time.Duration, reason string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.nowFn()
	t.consecutiveRateLimits++
	t.totalTrips++
	t.inBatch = 0
	t.lastTripReason = reason

	shift := t.consecutiveRateLimits - 1
	if shift > 6 {
		shift = 6
	}
	pause := t.circuitBreakDuration * time.Duration(1<<shift)
	if retryAfter > pause {
		pause = retryAfter
	}
	if pause > t.maxCircuitBreakDuration {
		pause = t.maxCircuitBreakDuration
	}

	until := now.Add(pause)
	if until.After(t.circuitUntil) {
		t.circuitUntil = until
	}
	return pause
}

// RecordSuccess resets the consecutive rate-limit backoff counter.
func (t *BatchThrottle) RecordSuccess() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.consecutiveRateLimits = 0
}

// Snapshot returns the current state and metrics of the throttler.
func (t *BatchThrottle) Snapshot() Stats {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.nowFn()
	state := StateOpen
	if t.circuitUntil.After(now) {
		state = StateCircuitOpen
	} else if t.cooldownUntil.After(now) {
		state = StateCooling
	}

	st := Stats{
		State:                 state,
		BatchSize:             t.batchSize,
		BatchCooldown:         t.batchCooldown.String(),
		InBatch:               t.inBatch,
		BatchesCompleted:      t.batchesCompleted,
		TotalAcquired:         t.totalAcquired,
		TotalTrips:            t.totalTrips,
		ConsecutiveRateLimits: t.consecutiveRateLimits,
		LastTripReason:        t.lastTripReason,
	}
	if t.cooldownUntil.After(now) {
		st.CooldownUntil = t.cooldownUntil.UTC().Format(time.RFC3339)
	}
	if t.circuitUntil.After(now) {
		st.CircuitUntil = t.circuitUntil.UTC().Format(time.RFC3339)
	}
	return st
}

// RunBatch executes fn for each item in items while strictly obeying batch caps and cooldowns.
// If fn returns an error wrapping ErrRateLimited, RunBatch trips the circuit breaker and stops early.
func RunBatch[T any](ctx context.Context, bt *BatchThrottle, items []T, fn func(context.Context, T) error) BatchResult {
	var res BatchResult
	for _, item := range items {
		if err := bt.Acquire(ctx); err != nil {
			res.Err = err
			return res
		}
		if err := fn(ctx, item); err != nil {
			if errors.Is(err, ErrRateLimited) {
				bt.RecordRateLimit(0, err.Error())
				res.RateLimited = true
				res.Err = err
				return res
			}
			res.Err = err
			return res
		}
		bt.RecordSuccess()
		res.Processed++
	}
	return res
}
