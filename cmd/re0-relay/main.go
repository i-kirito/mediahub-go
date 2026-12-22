package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mediahub-go/internal/re0relay"
)

func main() {
	listenAddr := envOrDefault("RE0_RELAY_LISTEN", ":8787")
	rpm := envIntOrDefault("RE0_RELAY_RATE_LIMIT_RPM", 120)
	timeoutSec := envIntOrDefault("RE0_RELAY_TIMEOUT_SECONDS", 20)
	trustProxy := strings.EqualFold(strings.TrimSpace(os.Getenv("RE0_RELAY_TRUST_PROXY")), "true") ||
		strings.TrimSpace(os.Getenv("RE0_RELAY_TRUST_PROXY")) == "1"

	handler, err := re0relay.NewServer(re0relay.Config{
		ClientID:        os.Getenv("RE0_CLIENT_ID"),
		APIKey:          os.Getenv("RE0_API_KEY"),
		UpstreamBaseURL: os.Getenv("RE0_UPSTREAM_BASE_URL"),
		PublicBaseURL:   os.Getenv("RE0_RELAY_PUBLIC_URL"),
		SharedToken:     os.Getenv("RE0_RELAY_SHARED_TOKEN"),
		ProxyURL:        os.Getenv("RE0_UPSTREAM_PROXY"),
		RateLimitRPM:    rpm,
		TrustProxy:      trustProxy,
		Timeout:         time.Duration(timeoutSec) * time.Second,
	})
	if err != nil {
		log.Fatalf("init re0-relay failed: %v", err)
	}

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Printf("mediahub re0-relay listening on %s (client_id=%s, auth_required=%v, rpm=%d)",
			listenAddr, strings.TrimSpace(os.Getenv("RE0_CLIENT_ID")), strings.TrimSpace(os.Getenv("RE0_RELAY_SHARED_TOKEN")) != "", rpm)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		log.Fatalf("server error: %v", err)
	case sig := <-sigCh:
		log.Printf("received signal %s, shutting down...", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			log.Printf("graceful shutdown error: %v", err)
		}
	}
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOrDefault(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return fallback
	}
	return n
}
