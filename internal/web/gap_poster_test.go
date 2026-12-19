package web

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/config"
)

type posterTransport func(*http.Request) (*http.Response, error)

func (f posterTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func gapPosterFixture(transport posterTransport) (*proxyPWAHandler, chi.Router) {
	h := newProxyPWAHandler(Dependencies{Config: &config.Config{EmbyHost: "https://fixture.invalid"}})
	h.httpClient.Transport = transport
	r := chi.NewRouter()
	h.mountPublicRoutes(r)
	return h, r
}

func posterResponse(code int) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"image/jpeg"}}, Body: io.NopCloser(strings.NewReader("poster"))}
}

func TestGapPosterTimeoutAndFallbackPolicy(t *testing.T) {
	for _, code := range []int{0, http.StatusNotFound, http.StatusBadGateway} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var image, search int
			h, router := gapPosterFixture(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/Items/a/Images/Primary" {
					image++
					if r.URL.Query().Get("tag") != "revision" {
						t.Error("image tag omitted")
					}
					if code == 0 {
						return nil, context.DeadlineExceeded
					}
					return posterResponse(code), nil
				}
				search++
				return posterResponse(http.StatusNotFound), nil
			})
			h.storeSmartTarget("Title", "fallback")
			if h.httpClient.Timeout != 15*time.Second {
				t.Fatal(h.httpClient.Timeout)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest("GET", "/api/gaps/poster/a?name=Title&tag=revision", nil))
			if image != 1 || (search > 0) != (code == http.StatusNotFound) {
				t.Fatalf("image=%d search=%d", image, search)
			}
			if rec.Code != http.StatusFound || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatal(rec.Code, rec.Header())
			}
		})
	}
}

func TestGapPosterDeduplicationAndConcurrency(t *testing.T) {
	var calls, live, maxLive atomic.Int32
	entered := make(chan struct{}, 40)
	release := make(chan struct{})
	h, router := gapPosterFixture(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		n := live.Add(1)
		defer live.Add(-1)
		for old := maxLive.Load(); n > old && !maxLive.CompareAndSwap(old, n); old = maxLive.Load() {
		}
		entered <- struct{}{}
		select {
		case <-release:
			return posterResponse(http.StatusOK), nil
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	var wg sync.WaitGroup
	var released bool
	defer func() {
		if !released {
			close(release)
		}
		wg.Wait()
	}()
	for i := range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest("GET", fmt.Sprintf("/api/gaps/poster/%d", i%10), nil))
			if rec.Code != 200 || rec.Body.String() != "poster" {
				t.Errorf("invalid poster response: %d", rec.Code)
			}
		}()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for range 8 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("eight different image requests did not occupy the gate")
		}
	}
	for {
		h.imageMu.Lock()
		total := 0
		for _, flight := range h.imageFlights {
			total += flight.waiters
		}
		h.imageMu.Unlock()
		if total == 30 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("only %d waiters joined", total)
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	released = true
	wg.Wait()
	if calls.Load() != 10 || maxLive.Load() != 8 {
		t.Fatal(calls.Load(), maxLive.Load())
	}
}

func TestProxyArtworkCachePolicyPreservesVersionedGapTags(t *testing.T) {
	var calls atomic.Int32
	h, router := gapPosterFixture(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return posterResponse(http.StatusOK), nil
	})
	for _, test := range []struct {
		path, key, cacheControl string
		ttl                     time.Duration
	}{
		{"/api/gaps/poster/a", "unversioned:gap-poster:a:w300q78", "public, max-age=300", unversionedImageCacheTTL},
		{"/api/gaps/poster/a?tag=unversioned", "gap-poster:a:w300q78:unversioned", "public, max-age=86400", proxyCacheTTL},
		{"/api/proxy/image/a/primary?v=revision", "item:a:Primary:revision", "public, max-age=86400", proxyCacheTTL},
	} {
		before := time.Now()
		for _, cache := range []string{"MISS", "HIT"} {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, test.path, nil))
			if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != test.cacheControl ||
				rec.Header().Get("X-Proxy-Cache") != cache {
				t.Fatalf("%s: status=%d headers=%v", test.path, rec.Code, rec.Header())
			}
		}
		entry, ok := h.cache.get(test.key)
		if !ok || entry.expiresAt.Before(before.Add(test.ttl)) || entry.expiresAt.After(time.Now().Add(test.ttl)) {
			t.Fatalf("%s: unexpected cache expiry %v (present=%t)", test.path, entry.expiresAt, ok)
		}
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("upstream image calls=%d, want 3", got)
	}
}
