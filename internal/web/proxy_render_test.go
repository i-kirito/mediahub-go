package web

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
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

	// 2. Second identical request hits in-memory cache without calling upstream.
	rec2 := httptest.NewRecorder()
	h.handleProxyTMDBPoster(rec2, httptest.NewRequest(http.MethodGet, "/api/proxy/tmdb_poster?path=/goodPoster123.png", nil))
	if rec2.Code != http.StatusOK || rec2.Header().Get("X-Proxy-Cache") != "HIT" || upstreamCalls != 1 {
		t.Fatalf("expected cache HIT without second upstream call: code=%d cache=%q calls=%d",
			rec2.Code, rec2.Header().Get("X-Proxy-Cache"), upstreamCalls)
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
