package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestParseImageRenderParams(t *testing.T) {
	tests := []struct {
		name      string
		target    string
		wantQuery string
		wantCache string
	}{
		{name: "default", target: "/api/proxy/image/a/primary", wantQuery: "?maxWidth=600&quality=85"},
		{name: "thumbnail", target: "/api/proxy/image/a/primary?w=300&q=75", wantQuery: "?maxWidth=300&quality=75&format=Webp", wantCache: ":w300q75"},
		{name: "width only", target: "/api/proxy/image/a/primary?w=320", wantQuery: "?maxWidth=320&quality=85&format=Webp", wantCache: ":w320q85"},
		{name: "quality only", target: "/api/proxy/image/a/primary?q=70", wantQuery: "?maxWidth=600&quality=70&format=Webp", wantCache: ":w600q70"},
		{name: "clamp bounds", target: "/api/proxy/image/a/primary?w=8&q=99", wantQuery: "?maxWidth=600&quality=85"},
		{name: "invalid", target: "/api/proxy/image/a/primary?w=abc&q=xyz", wantQuery: "?maxWidth=600&quality=85"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseImageRenderParams(httptest.NewRequest("GET", tt.target, nil))
			if got.query != tt.wantQuery || got.cache != tt.wantCache {
				t.Fatalf("parseImageRenderParams(%q) = query %q cache %q, want query %q cache %q",
					tt.target, got.query, got.cache, tt.wantQuery, tt.wantCache)
			}
		})
	}
}

func TestProxyTMDBPoster_AuthPortalAndValidation(t *testing.T) {
	env := newDashboardOverviewTestEnv(t, false)
	validPath := "/api/proxy/tmdb_poster?path=/abcDEF1234.jpg"

	// 1. Unauthenticated -> 401
	unauthRec := httptest.NewRecorder()
	env.mainHandler.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+validPath, nil))
	if unauthRec.Code != http.StatusUnauthorized && unauthRec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated GET %s expected 401/403, got %d (%s)", validPath, unauthRec.Code, unauthRec.Body.String())
	}

	// 2. Portal listener -> 404 (not mounted on portal, even with admin cookie)
	portalReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+validPath, nil)
	portalReq.AddCookie(env.adminCookie)
	portalRec := httptest.NewRecorder()
	env.portalHandler.ServeHTTP(portalRec, portalReq)
	if portalRec.Code != http.StatusNotFound {
		t.Fatalf("portal GET %s expected 404, got %d (%s)", validPath, portalRec.Code, portalRec.Body.String())
	}

	// 3. Invalid inputs -> 400 Bad Request
	invalidTargets := []string{
		"/api/proxy/tmdb_poster",
		"/api/proxy/tmdb_poster?path=",
		"/api/proxy/tmdb_poster?path=/../etc/passwd.jpg",
		"/api/proxy/tmdb_poster?path=https://image.tmdb.org/t/p/w185/abcDEF1234.jpg",
		"/api/proxy/tmdb_poster?path=/abcDEF1234.svg",
		"/api/proxy/tmdb_poster?path=/abcDEF1234.html",
		"/api/proxy/tmdb_poster?path=/nested/abcDEF1234.jpg",
		"/api/proxy/tmdb_poster?path=/ab.jpg",
		"/api/proxy/tmdb_poster?path=/abcDEF1234.jpg&size=w500",
		"/api/proxy/tmdb_poster?path=/abcDEF1234.jpg&size=original",
		"/api/proxy/tmdb_poster?path=/abcDEF1234.jpg&size=../etc",
	}
	for _, target := range invalidTargets {
		rec := env.doAdminGet(target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s expected 400, got %d (%s)", target, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyTMDBPoster_UpstreamHitCacheAndMiss(t *testing.T) {
	// Minimal 1x1 valid PNG bytes.
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}

	var requestedURL string
	upstreamCalls := 0
	h := newProxyPWAHandler(Dependencies{})
	h.remoteImages = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		upstreamCalls++
		requestedURL = req.URL.String()
		if req.URL.Path == "/t/p/w342/missingPoster99.jpg" {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		}
		hdr := make(http.Header)
		hdr.Set("Content-Type", "image/png")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     hdr,
			Body:       io.NopCloser(bytes.NewReader(pngBytes)),
		}, nil
	}))

	// 1. Default size w185 hits upstream and caches.
	rec1 := httptest.NewRecorder()
	h.handleProxyTMDBPoster(rec1, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/goodPoster123.png", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec1.Code)
	}
	if requestedURL != "https://image.tmdb.org/t/p/w185/goodPoster123.png" {
		t.Fatalf("unexpected upstream URL: %q", requestedURL)
	}
	if rec1.Header().Get("X-Proxy-Cache") != "MISS" {
		t.Fatalf("expected X-Proxy-Cache=MISS, got %q", rec1.Header().Get("X-Proxy-Cache"))
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, max-age=604800, immutable" {
		t.Fatalf("expected 7d immutable private Cache-Control on 200, got %q", cc)
	}

	// 2. Second identical request hits in-memory cache without calling upstream.
	rec2 := httptest.NewRecorder()
	h.handleProxyTMDBPoster(rec2, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/goodPoster123.png", nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Proxy-Cache") != "HIT" || upstreamCalls != 1 {
		t.Fatalf("expected cache HIT without second upstream call: code=%d cache=%q calls=%d",
			rec2.Code, rec2.Header().Get("X-Proxy-Cache"), upstreamCalls)
	}
	if cc := rec2.Header().Get("Cache-Control"); cc != "private, max-age=604800, immutable" {
		t.Fatalf("expected 7d immutable private Cache-Control on HIT, got %q", cc)
	}

	// 3. Upstream 404 returns 404 with Cache-Control: no-store.
	rec3 := httptest.NewRecorder()
	h.handleProxyTMDBPoster(rec3, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/missingPoster99.jpg&size=w342", nil))
	if rec3.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on upstream miss, got %d", rec3.Code)
	}
	if cc := rec3.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control=no-store on 404, got %q", cc)
	}
}

func TestProxyTMDBPoster_SingleFlightNegativeCacheAndDiskCache(t *testing.T) {
	// Verify remote image client transport pooling configuration.
	client := newRemoteImageClient("")
	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", client.Transport)
	}
	if tr.MaxIdleConns != 64 || tr.MaxIdleConnsPerHost != 24 || tr.MaxConnsPerHost != 24 || tr.IdleConnTimeout != 90*time.Second {
		t.Fatalf("unexpected transport pool config: maxIdle=%d maxIdlePerHost=%d maxPerHost=%d idleTimeout=%v",
			tr.MaxIdleConns, tr.MaxIdleConnsPerHost, tr.MaxConnsPerHost, tr.IdleConnTimeout)
	}

	dataDir := t.TempDir()
	var upstreamCalls atomic.Int32
	fetchStarted := make(chan struct{}, 1)
	releaseFetch := make(chan struct{})

	h := newProxyPWAHandler(Dependencies{
		Config: &config.Config{DataDir: dataDir},
	})
	h.remoteImages = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		upstreamCalls.Add(1)
		if req.URL.Path == "/t/p/w185/notFoundPoster88.jpg" {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		}
		select {
		case fetchStarted <- struct{}{}:
		default:
		}
		<-releaseFetch
		hdr := make(http.Header)
		hdr.Set("Content-Type", "image/jpeg")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     hdr,
			Body:       io.NopCloser(bytes.NewReader(minimalValidJPEG)),
		}, nil
	}))

	// 1. Concurrent single-flight deduplication: 8 goroutines -> exactly 1 upstream fetch.
	const workers = 8
	var wg sync.WaitGroup
	codes := make([]int, workers)
	cacheControls := make([]string, workers)
	bodies := make([][]byte, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.handleProxyTMDBPoster(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/concurrentPoster77.jpg&size=w185", nil))
			codes[idx] = rec.Code
			cacheControls[idx] = rec.Header().Get("Cache-Control")
			bodies[idx] = rec.Body.Bytes()
		}(i)
	}
	<-fetchStarted
	time.Sleep(20 * time.Millisecond)
	close(releaseFetch)
	wg.Wait()

	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("single-flight expected exactly 1 upstream fetch, got %d", got)
	}
	for i := 0; i < workers; i++ {
		if codes[i] != http.StatusOK {
			t.Fatalf("worker %d expected 200, got %d", i, codes[i])
		}
		if cacheControls[i] != "private, max-age=604800, immutable" {
			t.Fatalf("worker %d unexpected Cache-Control %q", i, cacheControls[i])
		}
		if !bytes.Equal(bodies[i], minimalValidJPEG) {
			t.Fatalf("worker %d body mismatch", i)
		}
	}

	// 2. Persistent disk cache: clear memory cache, next request hits disk with X-Proxy-Cache: DISK and 0 upstream calls.
	h.cache.clear()
	recDisk := httptest.NewRecorder()
	h.handleProxyTMDBPoster(recDisk, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/concurrentPoster77.jpg&size=w185", nil))
	if recDisk.Code != http.StatusOK {
		t.Fatalf("disk cache hit expected 200, got %d", recDisk.Code)
	}
	if recDisk.Header().Get("X-Proxy-Cache") != "DISK" {
		t.Fatalf("expected X-Proxy-Cache=DISK, got %q", recDisk.Header().Get("X-Proxy-Cache"))
	}
	if recDisk.Header().Get("Cache-Control") != "private, max-age=604800, immutable" {
		t.Fatalf("expected immutable private Cache-Control on DISK hit, got %q", recDisk.Header().Get("Cache-Control"))
	}
	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("disk cache hit should trigger 0 additional upstream fetches, total=%d", got)
	}
	if !bytes.Equal(recDisk.Body.Bytes(), minimalValidJPEG) {
		t.Fatalf("disk cache body mismatch")
	}

	// Memory cache should be backfilled after disk hit.
	recMem := httptest.NewRecorder()
	h.handleProxyTMDBPoster(recMem, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/concurrentPoster77.jpg&size=w185", nil))
	if recMem.Code != http.StatusOK || recMem.Header().Get("X-Proxy-Cache") != "HIT" {
		t.Fatalf("expected memory backfill HIT after DISK hit, got code=%d cache=%q", recMem.Code, recMem.Header().Get("X-Proxy-Cache"))
	}

	// 3. 404 negative cache: first 404 fetches upstream once, second 404 triggers 0 upstream fetches.
	before404 := upstreamCalls.Load()
	recMiss1 := httptest.NewRecorder()
	h.handleProxyTMDBPoster(recMiss1, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/notFoundPoster88.jpg&size=w185", nil))
	if recMiss1.Code != http.StatusNotFound || recMiss1.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("first 404 = %d cc=%q, want 404 no-store", recMiss1.Code, recMiss1.Header().Get("Cache-Control"))
	}
	if upstreamCalls.Load() != before404+1 {
		t.Fatalf("expected 1 upstream call on first 404, got %d", upstreamCalls.Load()-before404)
	}

	recMiss2 := httptest.NewRecorder()
	h.handleProxyTMDBPoster(recMiss2, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/notFoundPoster88.jpg&size=w185", nil))
	if recMiss2.Code != http.StatusNotFound || recMiss2.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("second 404 = %d cc=%q, want 404 no-store", recMiss2.Code, recMiss2.Header().Get("Cache-Control"))
	}
	if upstreamCalls.Load() != before404+1 {
		t.Fatalf("negative cache should prevent second upstream call, got delta=%d", upstreamCalls.Load()-before404)
	}

	// 4. handleClearProxyCache clears memory cache, disk cache files, and remote negative cache.
	diskFile := filepath.Join(dataDir, "tmdb_poster_cache", "w185_concurrentPoster77.jpg")
	if _, err := os.Stat(diskFile); err != nil {
		t.Fatalf("expected disk cache file %s to exist before clear: %v", diskFile, err)
	}
	recClear := httptest.NewRecorder()
	h.handleClearProxyCache(recClear, httptest.NewRequest(http.MethodPost, "/api/proxy/clear_cache", nil))
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear cache expected 200, got %d", recClear.Code)
	}
	if _, err := os.Stat(diskFile); !os.IsNotExist(err) {
		t.Fatalf("expected disk cache file %s to be deleted after clear, err=%v", diskFile, err)
	}
	// After clear, 404 negative cache should be cleared so next request hits upstream again.
	recMiss3 := httptest.NewRecorder()
	h.handleProxyTMDBPoster(recMiss3, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/notFoundPoster88.jpg&size=w185", nil))
	if recMiss3.Code != http.StatusNotFound || upstreamCalls.Load() != before404+2 {
		t.Fatalf("expected negative cache reset after clear: code=%d calls=%d", recMiss3.Code, upstreamCalls.Load())
	}
}

// minimalValidJPEG is a tiny valid JPEG payload recognized by http.DetectContentType.
var minimalValidJPEG = []byte{
	0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 0x4a, 0x46, 0x49, 0x46, 0x00, 0x01,
	0x01, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0xff, 0xd9,
}

func TestFormatCanonicalUUID(t *testing.T) {
	tests := []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"ABCDEF01-2345-4678-89AB-CDEF01234567", "abcdef01-2345-4678-89ab-cdef01234567", true},
		{"abcdef012345467889abcdef01234567", "abcdef01-2345-4678-89ab-cdef01234567", true},
		{"ABCDEF012345467889ABCDEF01234567", "abcdef01-2345-4678-89ab-cdef01234567", true},
		{"not-a-uuid", "", false},
		{"abcdef01-2345-4678-89ab-cdef0123456g", "", false},
		{"abcdef012345467889abcdef0123456", "", false},
		{"", "", false},
	}
	for _, tc := range tests {
		got, ok := formatCanonicalUUID(tc.in)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("formatCanonicalUUID(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestProxyUserImage_FBZNativeAvatarHitAndNormalization(t *testing.T) {
	const (
		canonicalUUID = "11111111-2222-4333-8444-555555555555"
		hexUUID       = "11111111222243338444555555555555"
	)

	var mu sync.Mutex
	var requestedPaths []string
	var lastUA, lastToken string

	h := newProxyPWAHandler(Dependencies{
		Config: &config.Config{
			EmbyHost:      "http://mock-fbz.invalid",
			EmbyAPIKey:    "test-token",
			EmbyLinkStyle: "fbz",
		},
	})
	h.httpClient = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		requestedPaths = append(requestedPaths, req.URL.Path)
		lastUA = req.Header.Get("User-Agent")
		lastToken = req.Header.Get("X-Emby-Token")
		mu.Unlock()
		if req.URL.Path == "/api/users/"+canonicalUUID+"/avatar" {
			hdr := make(http.Header)
			hdr.Set("Content-Type", "image/jpeg")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     hdr,
				Body:       io.NopCloser(bytes.NewReader(minimalValidJPEG)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusUnauthorized,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"error":"unauthorized"}`)),
		}, nil
	}))

	router := chi.NewRouter()
	h.mountPublicRoutes(router)

	// 1. 36-char hyphenated UUID hits FBZ native /api/users/{uuid}/avatar.
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/"+strings.ToUpper(canonicalUUID), nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("hyphenated UUID status = %d, want 200 (loc=%q)", rec1.Code, rec1.Header().Get("Location"))
	}
	if ct := rec1.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("Content-Type = %q, want image/jpeg", ct)
	}
	if lastUA != mediaHubUserAgent || lastToken != "test-token" {
		t.Fatalf("headers UA=%q token=%q, want %q / test-token", lastUA, lastToken, mediaHubUserAgent)
	}

	// 2. 32-char hex UUID normalizes to the same canonical UUID and hits cache (no extra upstream call).
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/"+strings.ToUpper(hexUUID), nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("32-hex UUID status=%d ct=%q, want 200 image/jpeg", rec2.Code, rec2.Header().Get("Content-Type"))
	}
	if rec2.Header().Get("X-Proxy-Cache") != "HIT" {
		t.Fatalf("32-hex UUID X-Proxy-Cache = %q, want HIT via canonical key", rec2.Header().Get("X-Proxy-Cache"))
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requestedPaths) != 1 || requestedPaths[0] != "/api/users/"+canonicalUUID+"/avatar" {
		t.Fatalf("upstream paths = %v, want single /api/users/%s/avatar", requestedPaths, canonicalUUID)
	}
}

func TestProxyUserImage_FBZ404NegativeCacheSkipsFallback(t *testing.T) {
	const (
		missingUUID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
		deniedUUID  = "bbbbbbbb-cccc-4ddd-8eee-ffffffffffff"
	)

	var mu sync.Mutex
	var requestedPaths []string

	h := newProxyPWAHandler(Dependencies{
		Config: &config.Config{
			EmbyHost:      "http://mock-fbz.invalid",
			EmbyAPIKey:    "test-token",
			EmbyLinkStyle: "fbz",
		},
	})
	h.httpClient = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		requestedPaths = append(requestedPaths, req.URL.Path)
		mu.Unlock()
		hdr := make(http.Header)
		hdr.Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/api/users/" + missingUUID + "/avatar":
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader(`{"error":"not found"}`)),
			}, nil
		case "/api/users/" + deniedUUID + "/avatar":
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader(`{"error":"unauthorized"}`)),
			}, nil
		default:
			t.Errorf("unexpected fallback request to %s", req.URL.Path)
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader(`{"error":"unauthorized"}`)),
			}, nil
		}
	}))

	router := chi.NewRouter()
	h.mountPublicRoutes(router)

	// First 404 redirects to default avatar and populates negative cache.
	rec1 := httptest.NewRecorder()
	router.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/"+missingUUID, nil))
	if rec1.Code != http.StatusFound || rec1.Header().Get("Location") != defaultUserAvatarURL {
		t.Fatalf("first 404 = %d loc=%q, want 302 %s", rec1.Code, rec1.Header().Get("Location"), defaultUserAvatarURL)
	}

	// Second request (even using 32-hex form) hits negative cache without calling FBZ again.
	rec2 := httptest.NewRecorder()
	router.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/"+strings.ReplaceAll(missingUUID, "-", ""), nil))
	if rec2.Code != http.StatusFound || rec2.Header().Get("Location") != defaultUserAvatarURL {
		t.Fatalf("cached 404 = %d loc=%q, want 302 %s", rec2.Code, rec2.Header().Get("Location"), defaultUserAvatarURL)
	}

	// 401 skips Emby /Users/.../Images/Primary fallback and redirects to default.
	rec3 := httptest.NewRecorder()
	router.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/"+deniedUUID, nil))
	if rec3.Code != http.StatusFound || rec3.Header().Get("Location") != defaultUserAvatarURL {
		t.Fatalf("401 = %d loc=%q, want 302 %s", rec3.Code, rec3.Header().Get("Location"), defaultUserAvatarURL)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requestedPaths) != 2 {
		t.Fatalf("upstream paths = %v, want exactly 2 calls (1x 404 + 1x 401, zero /Users fallback)", requestedPaths)
	}
}

func TestProxyUserImage_NonFBZUsesEmbyPrimaryImage(t *testing.T) {
	const embyUUID = "12345678-1234-4123-8123-1234567890ab"
	var gotPath string

	h := newProxyPWAHandler(Dependencies{
		Config: &config.Config{
			EmbyHost:      "http://mock-emby.invalid",
			EmbyAPIKey:    "emby-key",
			EmbyLinkStyle: "emby",
		},
	})
	h.httpClient = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotPath = req.URL.RequestURI()
		hdr := make(http.Header)
		hdr.Set("Content-Type", "image/jpeg")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     hdr,
			Body:       io.NopCloser(bytes.NewReader(minimalValidJPEG)),
		}, nil
	}))

	router := chi.NewRouter()
	h.mountPublicRoutes(router)

	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/"+embyUUID, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("non-FBZ status=%d ct=%q, want 200 image/jpeg", rec.Code, rec.Header().Get("Content-Type"))
	}
	want := "/Users/" + embyUUID + "/Images/Primary?width=200&height=200&mode=Crop&quality=90"
	if gotPath != want {
		t.Fatalf("non-FBZ upstream URI = %q, want %q", gotPath, want)
	}
}

func TestProxyUserImage_LocalKVUploadTakesPriorityOverFBZ(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, db.Options{DataDir: t.TempDir(), MediaHubMigrations: migrations.MediaHubFS()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Persist server_type=fbz and a locally uploaded avatar keyed by canonical UUID.
	const canonicalUUID = "22222222-3333-4444-8555-666666666666"
	const hexUUID = "22222222333344448555666666666666"
	avatarDataURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(minimalValidJPEG)
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := store.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?), (?, ?, ?)`,
		legacySettingsKVKey, `{"server_type":"fbz"}`, now,
		"avatar:"+canonicalUUID, fmt.Sprintf("%q", avatarDataURI), now,
	); err != nil {
		t.Fatal(err)
	}

	upstreamCalls := 0
	h := newProxyPWAHandler(Dependencies{
		DB: store,
		Config: &config.Config{
			EmbyHost:   "http://mock-fbz.invalid",
			EmbyAPIKey: "fbz-key",
		},
	})
	h.httpClient = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		upstreamCalls++
		return nil, fmt.Errorf("upstream should not be called when local upload exists")
	}))

	router := chi.NewRouter()
	h.mountPublicRoutes(router)

	// Requesting via 32-hex ID should still find the canonical UUID upload in kv_state.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/"+hexUUID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Header().Get("X-Avatar-Source") != "upload" || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("headers = %v, want X-Avatar-Source=upload & image/jpeg", rec.Header())
	}
	if upstreamCalls != 0 {
		t.Fatalf("upstreamCalls = %d, want 0", upstreamCalls)
	}
}

func TestProxyUserImage_InvalidOrTraversalIDRedirectsToDefault(t *testing.T) {
	upstreamCalls := 0
	h := newProxyPWAHandler(Dependencies{
		Config: &config.Config{
			EmbyHost:      "http://mock-fbz.invalid",
			EmbyAPIKey:    "fbz-key",
			EmbyLinkStyle: "fbz",
		},
	})
	h.httpClient = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		upstreamCalls++
		return nil, fmt.Errorf("upstream should not be called for invalid user IDs")
	}))

	router := chi.NewRouter()
	h.mountPublicRoutes(router)

	invalidTargets := []string{
		"/api/proxy/user_image",
		"/api/proxy/user_image?user_id=",
		"/api/proxy/user_image?user_id=undefined",
		"/api/proxy/user_image?user_id=null",
		"/api/proxy/user_image?user_id=../etc/passwd",
		"/api/proxy/user_image?user_id=foo/bar",
		"/api/proxy/user_image?user_id=foo%20bar",
		"/api/proxy/user_image/undefined",
		"/api/proxy/user_image/null",
	}
	for _, target := range invalidTargets {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != defaultUserAvatarURL {
			t.Fatalf("GET %s = %d loc=%q, want 302 %s", target, rec.Code, rec.Header().Get("Location"), defaultUserAvatarURL)
		}
	}
	if upstreamCalls != 0 {
		t.Fatalf("upstreamCalls = %d, want 0", upstreamCalls)
	}
}
