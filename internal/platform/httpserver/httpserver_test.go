package httpserver

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"mediahub-go/internal/platform/logx"
)

func TestServerGroupStartRecoverAndShutdown(t *testing.T) {
	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Level: "info", Format: "json", Writer: &logBuf})

	mux := http.NewServeMux()
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("pong"))
	})
	mux.HandleFunc("/panic", func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	})

	srv := NewManagedServer(ServerConfig{
		Name:    "test-main",
		Addr:    "127.0.0.1:0",
		Handler: RecoverMiddleware(logger)(mux),
	})
	grp := NewGroup(logger, srv)
	errCh := make(chan error, 1)

	if err := grp.StartAll(errCh); err != nil {
		t.Fatalf("StartAll: %v", err)
	}

	resp, err := http.Get("http://" + srv.Addr() + "/ok")
	if err != nil {
		t.Fatalf("GET /ok: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "pong" {
		t.Fatalf("unexpected /ok response: status=%d body=%q", resp.StatusCode, string(body))
	}

	resp2, err := http.Get("http://" + srv.Addr() + "/panic")
	if err != nil {
		t.Fatalf("GET /panic: %v", err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusInternalServerError {
		t.Fatalf("expected 500 from panic recovery, got %d", resp2.StatusCode)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := grp.ShutdownAll(shutCtx); err != nil {
		t.Fatalf("ShutdownAll: %v", err)
	}
}
