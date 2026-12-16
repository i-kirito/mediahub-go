package queue

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func openTestQueue(t *testing.T, concurrency int) (*db.Manager, *Queue) {
	t.Helper()
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	q := New(mgr.MediaHub, Options{
		Concurrency:       concurrency,
		PollInterval:      20 * time.Millisecond,
		LeaseDuration:     300 * time.Millisecond,
		HeartbeatInterval: 80 * time.Millisecond,
		BaseBackoff:       20 * time.Millisecond,
		MaxBackoff:        200 * time.Millisecond,
	})
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = q.Stop(stopCtx)
		_ = mgr.Close()
	})
	return mgr, q
}

func waitForStatus(t *testing.T, q *Queue, id int64, want JobStatus) *Job {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		j, err := q.Get(context.Background(), id)
		if err != nil {
			t.Fatalf("Get(%d): %v", id, err)
		}
		if j.Status == want {
			return j
		}
		time.Sleep(15 * time.Millisecond)
	}
	j, _ := q.Get(context.Background(), id)
	t.Fatalf("timed out waiting for job %d to reach %q (last=%+v)", id, want, j)
	return nil
}

func TestQueueEnqueueIdempotentPlanHashAndStateFlow(t *testing.T) {
	_, q := openTestQueue(t, 2)
	ctx := context.Background()

	q.RegisterHandler("demo.sync", func(ctx context.Context, job *Job) (any, error) {
		return map[string]any{"ok": true, "id": job.ID}, nil
	})

	job, err := q.Enqueue(ctx, EnqueueRequest{
		Type:     "demo.sync",
		PlanHash: "sha256:plan-001",
		Payload:  map[string]string{"library": "movies"},
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	// Duplicate while still queued must return ErrPlanAlreadyActive.
	if _, err := q.Enqueue(ctx, EnqueueRequest{
		Type:     "demo.sync",
		PlanHash: "sha256:plan-001",
	}); !errors.Is(err, ErrPlanAlreadyActive) {
		t.Fatalf("expected ErrPlanAlreadyActive, got %v", err)
	}

	q.Start(ctx)
	done := waitForStatus(t, q, job.ID, StatusSucceeded)
	if done.Attempts != 1 || done.ResultJSON == "" {
		t.Fatalf("unexpected finished job: %+v", done)
	}

	// Duplicate after completion must return ErrPlanAlreadyCompleted.
	if _, err := q.Enqueue(ctx, EnqueueRequest{
		Type:     "demo.sync",
		PlanHash: "sha256:plan-001",
	}); !errors.Is(err, ErrPlanAlreadyCompleted) {
		t.Fatalf("expected ErrPlanAlreadyCompleted, got %v", err)
	}
}

func TestQueueFailedAndCancelledAndRetryAfterFailure(t *testing.T) {
	_, q := openTestQueue(t, 1)
	ctx := context.Background()

	q.RegisterHandler("demo.fail", func(ctx context.Context, job *Job) (any, error) {
		return nil, errors.New("upstream 500")
	})

	// Test cancel before start.
	queued, err := q.Enqueue(ctx, EnqueueRequest{
		Type:     "demo.fail",
		PlanHash: "sha256:cancel-me",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Cancel(ctx, queued.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	cancelled, err := q.Get(ctx, queued.ID)
	if err != nil || cancelled.Status != StatusCancelled {
		t.Fatalf("expected cancelled status, got %+v err=%v", cancelled, err)
	}

	// Test failed job transition and re-enqueue of failed plan_hash.
	failJob, err := q.Enqueue(ctx, EnqueueRequest{
		Type:     "demo.fail",
		PlanHash: "sha256:retry-plan",
	})
	if err != nil {
		t.Fatal(err)
	}
	q.Start(ctx)
	failed := waitForStatus(t, q, failJob.ID, StatusFailed)
	if failed.LastError != "upstream 500" {
		t.Fatalf("expected last_error 'upstream 500', got %q", failed.LastError)
	}

	// Re-enqueuing a previously failed plan_hash should succeed.
	q.RegisterHandler("demo.fail", func(ctx context.Context, job *Job) (any, error) {
		return "recovered", nil
	})
	retryJob, err := q.Enqueue(ctx, EnqueueRequest{
		Type:     "demo.fail",
		PlanHash: "sha256:retry-plan",
	})
	if err != nil {
		t.Fatalf("expected re-enqueue after failure to succeed, got %v", err)
	}
	waitForStatus(t, q, retryJob.ID, StatusSucceeded)
}

func TestQueueConcurrencyLimitAndGracefulStop(t *testing.T) {
	const maxConc = 2
	_, q := openTestQueue(t, maxConc)
	ctx := context.Background()

	var current atomic.Int32
	var peak atomic.Int32
	var completed atomic.Int32
	startedCh := make(chan struct{}, 6)

	q.RegisterHandler("demo.slow", func(ctx context.Context, job *Job) (any, error) {
		c := current.Add(1)
		for {
			p := peak.Load()
			if c <= p || peak.CompareAndSwap(p, c) {
				break
			}
		}
		startedCh <- struct{}{}
		time.Sleep(80 * time.Millisecond)
		current.Add(-1)
		completed.Add(1)
		return nil, nil
	})

	for i := 0; i < 4; i++ {
		if _, err := q.Enqueue(ctx, EnqueueRequest{Type: "demo.slow"}); err != nil {
			t.Fatal(err)
		}
	}

	q.Start(ctx)

	// Wait for at least 2 jobs to start, then request graceful stop.
	<-startedCh
	<-startedCh

	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := q.Stop(stopCtx); err != nil {
		t.Fatalf("Stop returned error: %v", err)
	}

	if peak.Load() > maxConc {
		t.Fatalf("concurrency limit exceeded: peak=%d max=%d", peak.Load(), maxConc)
	}
	if completed.Load() < 2 {
		t.Fatalf("expected in-flight jobs to complete during graceful Stop, completed=%d", completed.Load())
	}
}

func TestQueueRetryWithExponentialBackoffAndSucceed(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	q := New(mgr.MediaHub, Options{
		Concurrency:  2,
		PollInterval: 15 * time.Millisecond,
		BaseBackoff:  80 * time.Millisecond,
		MaxBackoff:   500 * time.Millisecond,
	})
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = q.Stop(stopCtx)
	}()

	var calls atomic.Int32
	var firstAt, secondAt atomic.Int64
	q.RegisterHandler("demo.flaky", func(ctx context.Context, job *Job) (any, error) {
		n := calls.Add(1)
		if n == 1 {
			firstAt.Store(time.Now().UnixNano())
			return nil, errors.New("transient network blip")
		}
		secondAt.Store(time.Now().UnixNano())
		return map[string]any{"attempt": n}, nil
	})

	job, err := q.Enqueue(ctx, EnqueueRequest{
		Type:        "demo.flaky",
		MaxAttempts: 3,
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	q.Start(ctx)
	done := waitForStatus(t, q, job.ID, StatusSucceeded)
	if done.Attempts != 2 {
		t.Fatalf("expected 2 attempts (1 fail + 1 retry success), got %d", done.Attempts)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected handler invoked twice, got %d", calls.Load())
	}
	gap := time.Duration(secondAt.Load() - firstAt.Load())
	if gap < 60*time.Millisecond {
		t.Fatalf("expected backoff delay between attempt 1 and 2, got %v", gap)
	}
}

func TestQueueExhaustsMaxAttemptsTransitionsToFailed(t *testing.T) {
	_, q := openTestQueue(t, 2)
	ctx := context.Background()

	var calls atomic.Int32
	q.RegisterHandler("demo.always_fail", func(ctx context.Context, job *Job) (any, error) {
		calls.Add(1)
		return nil, errors.New("permanent failure")
	})

	job, err := q.Enqueue(ctx, EnqueueRequest{
		Type:        "demo.always_fail",
		MaxAttempts: 3,
	})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	q.Start(ctx)
	failed := waitForStatus(t, q, job.ID, StatusFailed)
	if failed.Attempts != 3 {
		t.Fatalf("expected attempts=3 after exhausting MaxAttempts, got %d", failed.Attempts)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected exactly 3 executions, got %d", calls.Load())
	}
	if failed.LastError != "permanent failure" {
		t.Fatalf("expected LastError='permanent failure', got %q", failed.LastError)
	}
}

func TestQueueLeaseRecoveryProtectsActiveAndReclaimsExpired(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	q := New(mgr.MediaHub, Options{
		Concurrency:       2,
		PollInterval:      15 * time.Millisecond,
		WorkerID:          "active-worker-1",
		LeaseDuration:     180 * time.Millisecond,
		HeartbeatInterval: 40 * time.Millisecond,
		// Disable automatic periodic sweeper during this manual RecoverStaleRunning test
		// so the explicit RecoverStaleRunning() assertion is deterministic.
		RecoveryInterval:  time.Hour,
		BaseBackoff:       20 * time.Millisecond,
	})
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = q.Stop(stopCtx)
	}()

	startedCh := make(chan int64, 2)
	releaseActive := make(chan struct{})
	q.RegisterHandler("demo.active", func(ctx context.Context, job *Job) (any, error) {
		startedCh <- job.ID
		<-releaseActive
		return "active-done", nil
	})
	q.RegisterHandler("demo.orphan", func(ctx context.Context, job *Job) (any, error) {
		return "reclaimed-ok", nil
	})

	activeJob, err := q.Enqueue(ctx, EnqueueRequest{Type: "demo.active", MaxAttempts: 3})
	if err != nil {
		t.Fatalf("enqueue active: %v", err)
	}

	q.Start(ctx)
	<-startedCh

	// Wait longer than a single LeaseDuration (180ms) so heartbeat renewal must keep active lease fresh.
	time.Sleep(240 * time.Millisecond)

	// Insert a simulated crashed worker's expired running job directly into SQLite.
	past := time.Now().UTC().Add(-10 * time.Second).Format(time.RFC3339Nano)
	res, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO jobs (
			type, plan_hash, payload_json, status, priority, attempts, max_attempts,
			last_error, result_json, run_after, next_run_at,
			worker_id, locked_at, lease_expires_at,
			created_at, updated_at, started_at, finished_at
		) VALUES ('demo.orphan', '', '{}', 'running', 0, 1, 3, '', '', ?, NULL, 'dead-worker-9', ?, ?, ?, ?, ?, '')
	`, past, past, past, past, past, past)
	if err != nil {
		t.Fatalf("insert expired orphan job: %v", err)
	}
	orphanID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	// RecoverStaleRunning must ONLY reclaim the expired orphan job, NOT the active job.
	recovered, err := q.RecoverStaleRunning(ctx)
	if err != nil {
		t.Fatalf("RecoverStaleRunning: %v", err)
	}
	if recovered != 1 {
		t.Fatalf("expected exactly 1 expired job recovered (active lease protected), got %d", recovered)
	}

	activeSnapshot, err := q.Get(ctx, activeJob.ID)
	if err != nil {
		t.Fatalf("Get active job: %v", err)
	}
	if activeSnapshot.Status != StatusRunning || activeSnapshot.WorkerID != "active-worker-1" {
		t.Fatalf("expected active job to remain running on active-worker-1, got %+v", activeSnapshot)
	}

	// The recovered expired orphan job should now be claimed and succeeded by active worker.
	orphanDone := waitForStatus(t, q, orphanID, StatusSucceeded)
	if orphanDone.Attempts != 2 {
		t.Fatalf("expected reclaimed orphan job to finish on attempt 2, got %d", orphanDone.Attempts)
	}

	close(releaseActive)
	waitForStatus(t, q, activeJob.ID, StatusSucceeded)
}

func TestQueuePeriodicStaleLeaseRecoveryOnStartAndCleanStop(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	// Default RecoveryInterval is LeaseDuration/2 = 60ms.
	q := New(mgr.MediaHub, Options{
		Concurrency:       1,
		PollInterval:      15 * time.Millisecond,
		WorkerID:          "recovery-worker-1",
		LeaseDuration:     120 * time.Millisecond,
		HeartbeatInterval: 30 * time.Millisecond,
		BaseBackoff:       20 * time.Millisecond,
	})

	q.RegisterHandler("demo.auto_recover", func(ctx context.Context, job *Job) (any, error) {
		return "auto-reclaimed", nil
	})

	q.Start(ctx)

	// Insert an expired running job AFTER Start without calling RecoverStaleRunning manually.
	past := time.Now().UTC().Add(-10 * time.Second).Format(sqliteTimeLayout)
	res, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO jobs (
			type, plan_hash, payload_json, status, priority, attempts, max_attempts,
			last_error, result_json, run_after, next_run_at,
			worker_id, locked_at, lease_expires_at,
			created_at, updated_at, started_at, finished_at
		) VALUES ('demo.auto_recover', '', '{}', 'running', 0, 1, 3, '', '', ?, NULL, 'crashed-worker', ?, ?, ?, ?, ?, '')
	`, past, past, past, past, past, past)
	if err != nil {
		t.Fatalf("insert expired orphan job: %v", err)
	}
	orphanID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}

	// Periodic recovery goroutine should automatically reclaim and execute the expired job.
	done := waitForStatus(t, q, orphanID, StatusSucceeded)
	if done.Attempts != 2 {
		t.Fatalf("expected attempts=2 after automatic stale lease recovery, got %d", done.Attempts)
	}

	stopCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := q.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed to gracefully exit recovery goroutine: %v", err)
	}
}

func TestQueueHeartbeatFailureCancelsLocalJobOnLeaseExpiry(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	q := New(mgr.MediaHub, Options{
		Concurrency:       1,
		PollInterval:      15 * time.Millisecond,
		WorkerID:          "flaky-hb-worker",
		LeaseDuration:     120 * time.Millisecond,
		HeartbeatInterval: 30 * time.Millisecond,
		RecoveryInterval:  time.Hour,
		BaseBackoff:       20 * time.Millisecond,
	})
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = q.Stop(stopCtx)
	}()

	var renewAttempts atomic.Int32
	// Simulate continuous DB failures during lease renewal so local lease expires.
	q.renewLeaseOverride = func(ctx context.Context, id int64, workerID string) (time.Time, leaseRenewOutcome) {
		renewAttempts.Add(1)
		return time.Time{}, leaseOutcomeFailed
	}

	ctxCanceledCh := make(chan struct{}, 1)
	q.RegisterHandler("demo.long_job", func(jobCtx context.Context, job *Job) (any, error) {
		select {
		case <-jobCtx.Done():
			ctxCanceledCh <- struct{}{}
			return nil, jobCtx.Err()
		case <-time.After(2 * time.Second):
			return "should-have-been-canceled", nil
		}
	})

	job, err := q.Enqueue(ctx, EnqueueRequest{Type: "demo.long_job", MaxAttempts: 3})
	if err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	q.Start(ctx)

	select {
	case <-ctxCanceledCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected local jobCtx to be canceled once lease expired after heartbeat failures (renewAttempts=%d)", renewAttempts.Load())
	}

	if renewAttempts.Load() == 0 {
		t.Fatalf("expected at least one heartbeat renewal attempt before cancellation")
	}

	// Verify the job was NOT wrongly marked as cancelled so stale-lease recovery can still reclaim it.
	snap, err := q.Get(ctx, job.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if snap.Status == StatusCancelled || snap.Status == StatusSucceeded {
		t.Fatalf("expected lease-expired job not to be marked cancelled/succeeded, got %+v", snap)
	}
}
