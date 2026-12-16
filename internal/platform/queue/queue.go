package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
)

// JobStatus represents the lifecycle state of a queued job.
type JobStatus string

const (
	StatusQueued    JobStatus = "queued"
	StatusRunning   JobStatus = "running"
	StatusSucceeded JobStatus = "succeeded"
	StatusFailed    JobStatus = "failed"
	StatusCancelled JobStatus = "cancelled"

	DefaultLeaseDuration     = 30 * time.Second
	DefaultBaseBackoff       = 1 * time.Second
	DefaultMaxBackoff        = 5 * time.Minute
	DefaultDBWriteTimeout    = 5 * time.Second
	minHeartbeatInterval     = 10 * time.Millisecond
	// sqliteTimeLayout is fixed-width UTC RFC3339 with 9 fractional digits so SQLite lexical
	// comparisons (<=, >=, ORDER BY) are strictly monotonic even across whole-second boundaries.
	sqliteTimeLayout         = "2006-01-02T15:04:05.000000000Z"
)

var (
	// ErrPlanAlreadyCompleted indicates a job with the same plan_hash has already succeeded.
	ErrPlanAlreadyCompleted = errors.New("queue: plan already completed")
	// ErrPlanAlreadyActive indicates a job with the same plan_hash is currently queued or running.
	ErrPlanAlreadyActive = errors.New("queue: plan already active")
	// ErrJobNotFound indicates no job exists with the requested ID.
	ErrJobNotFound = errors.New("queue: job not found")
	// ErrInvalidTransition indicates an invalid job state transition (e.g. cancelling a completed job).
	ErrInvalidTransition = errors.New("queue: invalid state transition")
)

var workerSeq atomic.Uint64

// Job represents a persistent SQLite-backed background task with lease & retry metadata.
type Job struct {
	ID             int64     `json:"id"`
	Type           string    `json:"type"`
	PlanHash       string    `json:"plan_hash"`
	PayloadJSON    string    `json:"payload_json"`
	Status         JobStatus `json:"status"`
	Priority       int       `json:"priority"`
	Attempts       int       `json:"attempts"`
	MaxAttempts    int       `json:"max_attempts"`
	LastError      string    `json:"last_error,omitempty"`
	ResultJSON     string    `json:"result_json,omitempty"`
	RunAfter       string    `json:"run_after"`
	NextRunAt      string    `json:"next_run_at,omitempty"`
	WorkerID       string    `json:"worker_id,omitempty"`
	LockedAt       string    `json:"locked_at,omitempty"`
	LeaseExpiresAt string    `json:"lease_expires_at,omitempty"`
	CreatedAt      string    `json:"created_at"`
	UpdatedAt      string    `json:"updated_at"`
	StartedAt      string    `json:"started_at,omitempty"`
	FinishedAt     string    `json:"finished_at,omitempty"`
}

// EnqueueRequest defines parameters for enqueuing a persistent job.
type EnqueueRequest struct {
	Type        string
	PlanHash    string
	Payload     any
	Priority    int
	MaxAttempts int
	RunAfter    time.Time
}

// HandlerFunc processes a claimed job and optionally returns a JSON-serializable result.
type HandlerFunc func(ctx context.Context, job *Job) (any, error)

// Options configures the SQLite job queue worker pool, lease renewal, and retry backoff.
type Options struct {
	Concurrency       int
	PollInterval      time.Duration
	WorkerID          string
	LeaseDuration     time.Duration
	HeartbeatInterval time.Duration
	RecoveryInterval  time.Duration
	BaseBackoff       time.Duration
	MaxBackoff        time.Duration
	Logger            *logx.Logger
	NowFunc           func() time.Time
}

// Stats summarizes queue counts by status for /api/go/status.
type Stats struct {
	Queued      int64 `json:"queued"`
	Running     int64 `json:"running"`
	Succeeded   int64 `json:"succeeded"`
	Failed      int64 `json:"failed"`
	Cancelled   int64 `json:"cancelled"`
	Concurrency int   `json:"concurrency"`
}

// Queue provides a persistent SQLite-backed task queue with plan_hash idempotency,
// exponential retry backoff, lease heartbeats, bounded worker concurrency, and graceful shutdown.
type Queue struct {
	store             *db.SQLiteDB
	concurrency       int
	pollInterval      time.Duration
	workerID          string
	leaseDuration     time.Duration
	heartbeatInterval time.Duration
	recoveryInterval  time.Duration
	baseBackoff       time.Duration
	maxBackoff        time.Duration
	logger            *logx.Logger
	nowFn             func() time.Time
	// renewLeaseOverride is an optional internal test hook to simulate DB/lease renewal failures.
	renewLeaseOverride func(ctx context.Context, id int64, workerID string) (time.Time, leaseRenewOutcome)

	handlersMu sync.RWMutex
	handlers   map[string]HandlerFunc

	activeMu      sync.Mutex
	activeCancels map[int64]context.CancelFunc

	wakeCh chan struct{}

	runMu    sync.Mutex
	started  bool
	stopFn   context.CancelFunc
	workerWG sync.WaitGroup
}

// New creates a Queue backed by the given SQLiteDB (typically mediahub.db).
func New(store *db.SQLiteDB, opts Options) *Queue {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 2
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 250 * time.Millisecond
	}
	if strings.TrimSpace(opts.WorkerID) == "" {
		seq := workerSeq.Add(1)
		opts.WorkerID = fmt.Sprintf("worker-%d-%d", os.Getpid(), seq)
	}
	if opts.LeaseDuration <= 0 {
		opts.LeaseDuration = DefaultLeaseDuration
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = opts.LeaseDuration / 3
		if opts.HeartbeatInterval < minHeartbeatInterval {
			opts.HeartbeatInterval = minHeartbeatInterval
		}
	}
	if opts.RecoveryInterval <= 0 {
		opts.RecoveryInterval = opts.LeaseDuration / 2
		if opts.RecoveryInterval < minHeartbeatInterval {
			opts.RecoveryInterval = minHeartbeatInterval
		}
	}
	if opts.BaseBackoff <= 0 {
		opts.BaseBackoff = DefaultBaseBackoff
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = DefaultMaxBackoff
	}
	if opts.MaxBackoff < opts.BaseBackoff {
		opts.MaxBackoff = opts.BaseBackoff
	}
	if opts.NowFunc == nil {
		opts.NowFunc = func() time.Time { return time.Now().UTC() }
	}
	return &Queue{
		store:             store,
		concurrency:       opts.Concurrency,
		pollInterval:      opts.PollInterval,
		workerID:          opts.WorkerID,
		leaseDuration:     opts.LeaseDuration,
		heartbeatInterval: opts.HeartbeatInterval,
		recoveryInterval:  opts.RecoveryInterval,
		baseBackoff:       opts.BaseBackoff,
		maxBackoff:        opts.MaxBackoff,
		logger:            opts.Logger,
		nowFn:             opts.NowFunc,
		handlers:          make(map[string]HandlerFunc),
		activeCancels:     make(map[int64]context.CancelFunc),
		wakeCh:            make(chan struct{}, 1),
	}
}

// WorkerID returns this queue instance's worker identifier.
func (q *Queue) WorkerID() string {
	return q.workerID
}

// RegisterHandler associates a job type with its execution handler.
func (q *Queue) RegisterHandler(jobType string, fn HandlerFunc) {
	q.handlersMu.Lock()
	defer q.handlersMu.Unlock()
	q.handlers[jobType] = fn
}

// Enqueue persists a new queued job. If PlanHash is non-empty and already succeeded,
// Enqueue returns ErrPlanAlreadyCompleted. If already queued or running, it returns ErrPlanAlreadyActive.
func (q *Queue) Enqueue(ctx context.Context, req EnqueueRequest) (*Job, error) {
	jobType := strings.TrimSpace(req.Type)
	if jobType == "" {
		return nil, errors.New("queue: job type is required")
	}

	payloadStr := "{}"
	if req.Payload != nil {
		switch v := req.Payload.(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				payloadStr = v
			}
		case json.RawMessage:
			if len(v) > 0 {
				payloadStr = string(v)
			}
		default:
			b, err := json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("marshal job payload: %w", err)
			}
			payloadStr = string(b)
		}
	}

	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}

	now := q.nowFn().UTC()
	nowStr := now.Format(sqliteTimeLayout)
	runAfter := now
	var nextRunAt sql.NullString
	if !req.RunAfter.IsZero() && req.RunAfter.After(now) {
		runAfter = req.RunAfter.UTC()
		nextRunAt = sql.NullString{String: runAfter.Format(sqliteTimeLayout), Valid: true}
	}
	runAfterStr := runAfter.Format(sqliteTimeLayout)
	planHash := strings.TrimSpace(req.PlanHash)

	tx, err := q.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin enqueue tx: %w", err)
	}
	defer tx.Rollback()

	if planHash != "" {
		var existingStatus string
		err := tx.QueryRowContext(
			ctx,
			`SELECT status FROM jobs WHERE plan_hash = ? AND status IN ('queued', 'running', 'succeeded') LIMIT 1`,
			planHash,
		).Scan(&existingStatus)
		if err == nil {
			switch JobStatus(existingStatus) {
			case StatusSucceeded:
				return nil, ErrPlanAlreadyCompleted
			case StatusQueued, StatusRunning:
				return nil, ErrPlanAlreadyActive
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("check plan_hash %q: %w", planHash, err)
		}
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO jobs (
			type, plan_hash, payload_json, status, priority, attempts, max_attempts,
			last_error, result_json, run_after, next_run_at,
			worker_id, locked_at, lease_expires_at,
			created_at, updated_at, started_at, finished_at
		) VALUES (?, ?, ?, 'queued', ?, 0, ?, '', '', ?, ?, '', '', '', ?, ?, '', '')
	`, jobType, planHash, payloadStr, req.Priority, maxAttempts, runAfterStr, nextRunAt, nowStr, nowStr)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") && planHash != "" {
			return nil, ErrPlanAlreadyActive
		}
		return nil, fmt.Errorf("insert job: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("last insert id: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit enqueue tx: %w", err)
	}

	q.signalWake()

	return &Job{
		ID:          id,
		Type:        jobType,
		PlanHash:    planHash,
		PayloadJSON: payloadStr,
		Status:      StatusQueued,
		Priority:    req.Priority,
		Attempts:    0,
		MaxAttempts: maxAttempts,
		RunAfter:    runAfterStr,
		NextRunAt:   nextRunAt.String,
		CreatedAt:   nowStr,
		UpdatedAt:   nowStr,
	}, nil
}

// Get fetches a job by ID.
func (q *Queue) Get(ctx context.Context, id int64) (*Job, error) {
	row := q.store.Reader.QueryRowContext(ctx, `
		SELECT id, type, plan_hash, payload_json, status, priority, attempts, max_attempts,
		       last_error, result_json, run_after, next_run_at,
		       worker_id, locked_at, lease_expires_at,
		       created_at, updated_at, started_at, finished_at
		FROM jobs WHERE id = ?
	`, id)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrJobNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get job %d: %w", id, err)
	}
	return j, nil
}

// Cancel marks a queued or running job as cancelled and cancels its in-flight context if running locally.
func (q *Queue) Cancel(ctx context.Context, id int64) error {
	nowStr := q.nowFn().UTC().Format(sqliteTimeLayout)
	res, err := q.store.Writer.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'cancelled', worker_id = '', locked_at = '', lease_expires_at = '', updated_at = ?, finished_at = ?
		WHERE id = ? AND status IN ('queued', 'running')
	`, nowStr, nowStr, id)
	if err != nil {
		return fmt.Errorf("cancel job %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		if _, err := q.Get(ctx, id); err != nil {
			return err
		}
		return ErrInvalidTransition
	}

	q.activeMu.Lock()
	if cancel, ok := q.activeCancels[id]; ok {
		cancel()
	}
	q.activeMu.Unlock()
	return nil
}

// RecoverStaleRunning resets only expired 'running' jobs (lease_expires_at <= now) back to 'queued'
// so active jobs held by healthy workers are never stolen.
func (q *Queue) RecoverStaleRunning(ctx context.Context) (int64, error) {
	nowStr := q.nowFn().UTC().Format(sqliteTimeLayout)
	res, err := q.store.Writer.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'queued',
		    worker_id = '',
		    locked_at = '',
		    lease_expires_at = '',
		    next_run_at = NULL,
		    updated_at = ?
		WHERE status = 'running'
		  AND (lease_expires_at = '' OR lease_expires_at <= ?)
	`, nowStr, nowStr)
	if err != nil {
		return 0, fmt.Errorf("recover stale running jobs: %w", err)
	}
	recovered, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if recovered > 0 {
		q.signalWake()
	}
	return recovered, nil
}

// Start begins background worker goroutines up to the configured concurrency
// and a periodic stale-lease recovery goroutine that exits cleanly on Stop.
func (q *Queue) Start(ctx context.Context) {
	q.runMu.Lock()
	defer q.runMu.Unlock()
	if q.started {
		return
	}
	workerCtx, cancel := context.WithCancel(ctx)
	q.stopFn = cancel
	q.started = true

	q.workerWG.Add(1)
	go q.recoveryLoop(workerCtx)

	for i := 0; i < q.concurrency; i++ {
		q.workerWG.Add(1)
		go q.workerLoop(workerCtx)
	}
}

// Stop stops claiming new jobs and waits for in-flight jobs to complete or until ctx expires.
func (q *Queue) Stop(ctx context.Context) error {
	q.runMu.Lock()
	if !q.started {
		q.runMu.Unlock()
		return nil
	}
	cancel := q.stopFn
	q.started = false
	q.runMu.Unlock()

	cancel()

	done := make(chan struct{})
	go func() {
		q.workerWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		// Force-cancel active job contexts on shutdown timeout.
		q.activeMu.Lock()
		for _, fn := range q.activeCancels {
			fn()
		}
		q.activeMu.Unlock()
		return ctx.Err()
	}
}

// Stats returns counts of jobs grouped by status.
func (q *Queue) Stats(ctx context.Context) (Stats, error) {
	s := Stats{Concurrency: q.concurrency}
	rows, err := q.store.Reader.QueryContext(ctx, `SELECT status, COUNT(1) FROM jobs GROUP BY status`)
	if err != nil {
		return s, err
	}
	defer rows.Close()

	for rows.Next() {
		var status string
		var cnt int64
		if err := rows.Scan(&status, &cnt); err != nil {
			return s, err
		}
		switch JobStatus(status) {
		case StatusQueued:
			s.Queued = cnt
		case StatusRunning:
			s.Running = cnt
		case StatusSucceeded:
			s.Succeeded = cnt
		case StatusFailed:
			s.Failed = cnt
		case StatusCancelled:
			s.Cancelled = cnt
		}
	}
	return s, rows.Err()
}

func (q *Queue) signalWake() {
	select {
	case q.wakeCh <- struct{}{}:
	default:
	}
}

func (q *Queue) recoveryLoop(loopCtx context.Context) {
	defer q.workerWG.Done()
	ticker := time.NewTicker(q.recoveryInterval)
	defer ticker.Stop()

	for {
		select {
		case <-loopCtx.Done():
			return
		case <-ticker.C:
			if loopCtx.Err() != nil {
				return
			}
			recovered, err := q.RecoverStaleRunning(loopCtx)
			if err != nil {
				if loopCtx.Err() != nil {
					return
				}
				if q.logger != nil {
					q.logger.WarnRateLimited(loopCtx, "queue:recovery:error", "periodic stale lease recovery failed", "error", err.Error())
				}
				continue
			}
			if recovered > 0 && q.logger != nil {
				q.logger.Info("periodic stale lease recovery reclaimed jobs", "count", recovered)
			}
		}
	}
}

func (q *Queue) workerLoop(loopCtx context.Context) {
	defer q.workerWG.Done()
	ticker := time.NewTicker(q.pollInterval)
	defer ticker.Stop()

	for {
		if loopCtx.Err() != nil {
			return
		}

		job, err := q.claimNext(loopCtx)
		if err != nil {
			if loopCtx.Err() != nil {
				return
			}
			if q.logger != nil {
				q.logger.WarnRateLimited(loopCtx, "queue:claim:error", "claim next job failed", "error", err.Error())
			}
		}
		if job != nil {
			q.executeJob(job)
			continue
		}

		select {
		case <-loopCtx.Done():
			return
		case <-q.wakeCh:
		case <-ticker.C:
		}
	}
}

func (q *Queue) claimNext(ctx context.Context) (*Job, error) {
	now := q.nowFn().UTC()
	nowStr := now.Format(sqliteTimeLayout)
	leaseExpiresStr := now.Add(q.leaseDuration).Format(sqliteTimeLayout)

	tx, err := q.store.Writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var id int64
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM jobs
		WHERE status = 'queued'
		  AND (next_run_at IS NULL OR next_run_at = '' OR next_run_at <= ?)
		ORDER BY priority DESC, COALESCE(NULLIF(next_run_at, ''), created_at) ASC, id ASC
		LIMIT 1
	`, nowStr).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'running',
		    attempts = attempts + 1,
		    worker_id = ?,
		    locked_at = ?,
		    lease_expires_at = ?,
		    started_at = CASE WHEN started_at = '' THEN ? ELSE started_at END,
		    updated_at = ?
		WHERE id = ? AND status = 'queued'
	`, q.workerID, nowStr, leaseExpiresStr, nowStr, nowStr, id)
	if err != nil {
		return nil, err
	}
	affected, err := res.RowsAffected()
	if err != nil || affected == 0 {
		return nil, nil
	}

	row := tx.QueryRowContext(ctx, `
		SELECT id, type, plan_hash, payload_json, status, priority, attempts, max_attempts,
		       last_error, result_json, run_after, next_run_at,
		       worker_id, locked_at, lease_expires_at,
		       created_at, updated_at, started_at, finished_at
		FROM jobs WHERE id = ?
	`, id)
	job, err := scanJob(row)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return job, nil
}

func (q *Queue) executeJob(job *Job) {
	q.handlersMu.RLock()
	handler, ok := q.handlers[job.Type]
	q.handlersMu.RUnlock()

	if !ok {
		q.finishJob(job.ID, job.WorkerID, StatusFailed, "", fmt.Sprintf("no handler registered for job type %q", job.Type))
		return
	}

	// Detach from loopCtx so graceful shutdown lets in-flight jobs finish unless explicitly cancelled.
	jobCtx, cancel := context.WithCancel(context.Background())
	q.activeMu.Lock()
	q.activeCancels[job.ID] = cancel
	q.activeMu.Unlock()

	// Start periodic lease heartbeat renewal while the job is running.
	// Track the last confirmed lease expiration time; if consecutive renewal failures
	// cause local time to reach or exceed lastLeaseExpiresAt (or the lease is lost in DB),
	// actively cancel jobCtx to prevent split-brain double execution.
	lastLeaseExpiresAt := q.nowFn().UTC().Add(q.leaseDuration)
	if parsedExp, parseErr := time.Parse(sqliteTimeLayout, job.LeaseExpiresAt); parseErr == nil {
		lastLeaseExpiresAt = parsedExp.UTC()
	}
	var leaseExpired atomic.Bool

	hbDone := make(chan struct{})
	hbStop := make(chan struct{})
	var stopHBOnce sync.Once
	stopHeartbeat := func() {
		stopHBOnce.Do(func() {
			close(hbStop)
			<-hbDone
		})
	}
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(q.heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hbStop:
				return
			case <-jobCtx.Done():
				return
			case <-ticker.C:
				newExp, outcome := q.renewLease(job.ID, job.WorkerID)
				switch outcome {
				case leaseOutcomeRenewed:
					lastLeaseExpiresAt = newExp
				case leaseOutcomeLost:
					leaseExpired.Store(true)
					if q.logger != nil {
						q.logger.WarnRateLimited(context.Background(), "queue:lease:lost",
							"job lease lost in database; cancelling local job context to prevent double execution",
							"job_id", job.ID,
							"worker_id", job.WorkerID,
						)
					}
					cancel()
					return
				case leaseOutcomeFailed:
					now := q.nowFn().UTC()
					if !now.Before(lastLeaseExpiresAt) {
						leaseExpired.Store(true)
						if q.logger != nil {
							q.logger.WarnRateLimited(context.Background(), "queue:lease:expired_local",
								"job lease expired locally after heartbeat failures; cancelling local job context",
								"job_id", job.ID,
								"worker_id", job.WorkerID,
								"lease_expires_at", lastLeaseExpiresAt.Format(sqliteTimeLayout),
							)
						}
						cancel()
						return
					}
				}
			}
		}
	}()

	defer func() {
		stopHeartbeat()
		cancel()
		q.activeMu.Lock()
		delete(q.activeCancels, job.ID)
		q.activeMu.Unlock()
	}()

	result, err := handler(jobCtx, job)
	stopHeartbeat()
	if leaseExpired.Load() {
		// Do not finalize as cancelled/succeeded/failed after lease expiry or loss;
		// another worker or periodic stale-lease recovery owns the job transition.
		return
	}
	if err != nil {
		if errors.Is(err, context.Canceled) && jobCtx.Err() != nil {
			q.finishJob(job.ID, job.WorkerID, StatusCancelled, "", "cancelled")
			return
		}
		if job.Attempts < job.MaxAttempts {
			delay := q.backoffDuration(job.Attempts)
			nextRun := q.nowFn().UTC().Add(delay)
			q.requeueForRetry(job.ID, job.WorkerID, err.Error(), nextRun)
			return
		}
		q.finishJob(job.ID, job.WorkerID, StatusFailed, "", err.Error())
		return
	}

	resultJSON := ""
	if result != nil {
		if b, mErr := json.Marshal(result); mErr == nil {
			resultJSON = string(b)
		}
	}
	q.finishJob(job.ID, job.WorkerID, StatusSucceeded, resultJSON, "")
}

func (q *Queue) backoffDuration(attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	delay := q.baseBackoff
	for i := 1; i < attempts; i++ {
		if delay >= q.maxBackoff/2 {
			return q.maxBackoff
		}
		delay *= 2
	}
	if delay > q.maxBackoff {
		return q.maxBackoff
	}
	return delay
}

type leaseRenewOutcome int

const (
	leaseOutcomeRenewed leaseRenewOutcome = iota
	leaseOutcomeFailed
	leaseOutcomeLost
)

func (q *Queue) renewLease(id int64, workerID string) (time.Time, leaseRenewOutcome) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultDBWriteTimeout)
	defer cancel()

	if q.renewLeaseOverride != nil {
		return q.renewLeaseOverride(ctx, id, workerID)
	}

	now := q.nowFn().UTC()
	nowStr := now.Format(sqliteTimeLayout)
	newExpires := now.Add(q.leaseDuration)
	leaseExpiresStr := newExpires.Format(sqliteTimeLayout)

	res, err := q.store.Writer.ExecContext(ctx, `
		UPDATE jobs
		SET lease_expires_at = ?, updated_at = ?
		WHERE id = ? AND status = 'running' AND worker_id = ?
	`, leaseExpiresStr, nowStr, id, workerID)
	if err != nil {
		if q.logger != nil {
			q.logger.WarnRateLimited(ctx, "queue:lease:renew_error", "failed to renew job lease",
				"job_id", id,
				"worker_id", workerID,
				"error", err.Error(),
			)
		}
		return time.Time{}, leaseOutcomeFailed
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return time.Time{}, leaseOutcomeFailed
	}
	if affected == 0 {
		return time.Time{}, leaseOutcomeLost
	}
	return newExpires, leaseOutcomeRenewed
}

func (q *Queue) requeueForRetry(id int64, workerID, lastErr string, nextRun time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultDBWriteTimeout)
	defer cancel()

	nowStr := q.nowFn().UTC().Format(sqliteTimeLayout)
	nextRunStr := nextRun.UTC().Format(sqliteTimeLayout)

	_, err := q.store.Writer.ExecContext(ctx, `
		UPDATE jobs
		SET status = 'queued',
		    last_error = ?,
		    run_after = ?,
		    next_run_at = ?,
		    worker_id = '',
		    locked_at = '',
		    lease_expires_at = '',
		    updated_at = ?
		WHERE id = ? AND status = 'running' AND worker_id = ?
	`, lastErr, nextRunStr, nextRunStr, nowStr, id, workerID)
	if err != nil && q.logger != nil {
		q.logger.ErrorRateLimited(ctx, "queue:retry:update_error", "failed to requeue job for retry",
			"job_id", id,
			"worker_id", workerID,
			"error", err.Error(),
		)
	}
}

func (q *Queue) finishJob(id int64, workerID string, status JobStatus, resultJSON, lastErr string) {
	ctx, cancel := context.WithTimeout(context.Background(), DefaultDBWriteTimeout)
	defer cancel()

	nowStr := q.nowFn().UTC().Format(sqliteTimeLayout)
	// Only transition out of 'running' owned by workerID so concurrent Cancel or lease recovery is preserved.
	_, err := q.store.Writer.ExecContext(ctx, `
		UPDATE jobs
		SET status = ?,
		    result_json = ?,
		    last_error = ?,
		    worker_id = '',
		    locked_at = '',
		    lease_expires_at = '',
		    updated_at = ?,
		    finished_at = ?
		WHERE id = ? AND status = 'running' AND worker_id = ?
	`, string(status), resultJSON, lastErr, nowStr, nowStr, id, workerID)
	if err != nil && q.logger != nil {
		q.logger.ErrorRateLimited(ctx, "queue:finish:update_error", "failed to finalize job status",
			"job_id", id,
			"worker_id", workerID,
			"target_status", string(status),
			"error", err.Error(),
		)
	}
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanJob(row rowScanner) (*Job, error) {
	var j Job
	var status string
	var nextRunAt sql.NullString
	if err := row.Scan(
		&j.ID, &j.Type, &j.PlanHash, &j.PayloadJSON, &status, &j.Priority,
		&j.Attempts, &j.MaxAttempts, &j.LastError, &j.ResultJSON,
		&j.RunAfter, &nextRunAt,
		&j.WorkerID, &j.LockedAt, &j.LeaseExpiresAt,
		&j.CreatedAt, &j.UpdatedAt, &j.StartedAt, &j.FinishedAt,
	); err != nil {
		return nil, err
	}
	j.Status = JobStatus(status)
	if nextRunAt.Valid {
		j.NextRunAt = nextRunAt.String
	}
	return &j, nil
}
