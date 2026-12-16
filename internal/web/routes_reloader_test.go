package web

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mediahub-go/internal/platform/logx"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestRoutesReloaderDynamicTakeoverRollbackAndBadSyntaxResilience(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("legacy:" + r.URL.Path))
	}))
	defer upstream.Close()

	var logBuf syncBuffer
	logger := logx.New(logx.Options{
		Level:           "debug",
		Format:          "json",
		Writer:          &logBuf,
		RateLimitBurst:  5,
		RateLimitWindow: time.Minute,
	})

	routesFile := filepath.Join(t.TempDir(), "routes.yaml")
	if err := os.WriteFile(routesFile, []byte("takeover_prefixes: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	policy := NewTakeoverPolicy(nil)
	sp, err := NewStranglerProxy(upstream.URL, policy, logger)
	if err != nil {
		t.Fatal(err)
	}
	goHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("go:" + r.URL.Path))
	})
	srv := httptest.NewServer(sp.Wrap(goHandler))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	reloader := NewRoutesReloader(routesFile, policy, 40*time.Millisecond, logger)
	reloader.Start(ctx)
	defer func() {
		cancel()
		reloader.Wait()
	}()

	fetch := func(path string) string {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}

	waitForBody := func(path, want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		var last string
		for time.Now().Before(deadline) {
			last = fetch(path)
			if last == want {
				return
			}
			time.Sleep(30 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s to return %q (last=%q)", path, want, last)
	}

	// 1. Initial empty routes file -> legacy upstream
	waitForBody("/api/ops/ping", "legacy:/api/ops/ping")

	// 2. Dynamically add /api/ops -> switches immediately to Go
	if err := os.WriteFile(routesFile, []byte("takeover_prefixes:\n  - /api/ops\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForBody("/api/ops/ping", "go:/api/ops/ping")

	// 3. Write malformed YAML -> retains last-good (/api/ops still served by Go) without crashing
	if err := os.WriteFile(routesFile, []byte("takeover_prefixes: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if got := fetch("/api/ops/ping"); got != "go:/api/ops/ping" {
		t.Fatalf("expected last-good Go route preserved on syntax error, got %q", got)
	}
	if !strings.Contains(logBuf.String(), "routes:reload:parse_error") {
		t.Fatalf("expected rate-limited warning logged on syntax error, got logs: %s", logBuf.String())
	}

	// 4. Truncate/empty routes file -> instant rollback to legacy upstream
	if err := os.WriteFile(routesFile, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForBody("/api/ops/ping", "legacy:/api/ops/ping")

	// 5. Graceful exit on ctx cancellation
	cancel()
	done := make(chan struct{})
	go func() {
		reloader.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("RoutesReloader did not exit promptly after context cancel")
	}
}
