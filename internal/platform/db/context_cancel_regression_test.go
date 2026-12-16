package db

import (
	"context"
	"database/sql/driver"
	"sync"
	"testing"
	"time"

	sqlite "modernc.org/sqlite"
)

// modernc.org/sqlite v1.37.0 leaked a *sql.Rows (and its prepared statement /
// read transaction) when the query context was canceled after sqlite3_step had
// already produced rows. The connection was then returned to database/sql's
// pool with an open read transaction, so every later query on that pooled
// connection kept seeing an old WAL snapshot (fix: modernc.org/sqlite !81,
// released in v1.40.1; v1.42.2 also ships the #241 interrupt-race fix).
//
// This test drives that exact race deterministically: a scalar SQL function is
// executing inside sqlite3_step when the context is canceled, and then returns
// a row. Afterwards the same pinned connection must still see rows committed
// after the cancellation.
func TestCanceledQueryDoesNotLeakReadTransaction(t *testing.T) {
	registerCancelRegressionFunction()
	mgr, err := Open(context.Background(), Options{DataDir: t.TempDir(), ReadMaxConns: 4})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer mgr.Close()
	s := mgr.MediaHub
	if _, err := s.Writer.Exec(`CREATE TABLE IF NOT EXISTS t (id INTEGER PRIMARY KEY, v TEXT); INSERT INTO t VALUES (1, 'old')`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	ctx0 := context.Background()
	conn, err := s.Reader.Conn(ctx0)
	if err != nil {
		t.Fatalf("pin reader conn: %v", err)
	}
	defer conn.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	cancelRegressionState.Lock()
	cancelRegressionEntered = entered
	cancelRegressionRelease = release
	cancelRegressionState.Unlock()

	qctx, cancel := context.WithCancel(ctx0)
	defer cancel()
	queryDone := make(chan error, 1)
	go func() {
		rows, err := conn.QueryContext(qctx, `SELECT db_cancel_regression_fn()`)
		if rows != nil {
			rows.Close()
		}
		queryDone <- err
	}()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("scalar function was never entered")
	}
	cancel()
	close(release)
	if err := <-queryDone; err == nil {
		t.Fatal("expected canceled query to return an error")
	}

	// Commit a new row after the cancellation, then read it through the SAME
	// pooled connection. With the v1.37.0 leak this fails with "interrupted (9)"
	// or returns the stale count (1 instead of 2).
	if _, err := s.Writer.Exec(`INSERT INTO t VALUES (2, 'new')`); err != nil {
		t.Fatalf("insert new row: %v", err)
	}
	var count int
	if err := conn.QueryRowContext(ctx0, `SELECT COUNT(*) FROM t`).Scan(&count); err != nil {
		t.Fatalf("same reader connection failed after canceled query: %v", err)
	}
	if count != 2 {
		t.Fatalf("same reader connection saw stale snapshot: count=%d, want 2", count)
	}

	// The leaked statement also kept the WAL read transaction open; a passive
	// checkpoint must still succeed.
	var busy, logFrames, checkpointed int
	if err := s.Writer.QueryRowContext(ctx0, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &logFrames, &checkpointed); err != nil {
		t.Fatalf("wal_checkpoint after canceled query: %v", err)
	}
	if busy != 0 {
		t.Fatalf("wal_checkpoint reported busy=%d (open leaked read transaction?)", busy)
	}
}

var (
	cancelRegressionOnce    sync.Once
	cancelRegressionState   sync.Mutex
	cancelRegressionEntered chan struct{}
	cancelRegressionRelease chan struct{}
)

func registerCancelRegressionFunction() {
	cancelRegressionOnce.Do(func() {
		sqlite.MustRegisterDeterministicScalarFunction(
			"db_cancel_regression_fn",
			0,
			func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
				cancelRegressionState.Lock()
				entered := cancelRegressionEntered
				release := cancelRegressionRelease
				cancelRegressionState.Unlock()
				if entered != nil {
					close(entered)
				}
				if release != nil {
					<-release
				}
				// Give the driver's interrupt goroutine time to run while this
				// scalar function (and thus sqlite3_step) is still executing.
				time.Sleep(5 * time.Millisecond)
				return "ok", nil
			},
		)
	})
}
