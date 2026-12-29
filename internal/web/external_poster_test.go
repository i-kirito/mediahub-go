package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/platform/config"
)

// minimalValidWebP is a tiny RIFF/WEBP payload recognized by http.DetectContentType as image/webp.
var minimalValidWebP = []byte{
	'R', 'I', 'F', 'F', 0x1a, 0x00, 0x00, 0x00,
	'W', 'E', 'B', 'P', 'V', 'P', '8', ' ',
	0x0e, 0x00, 0x00, 0x00, 0x30, 0x01, 0x00, 0x9d,
	0x01, 0x2a, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00,
	0x00, 0x00,
}

func TestNormalizeExternalPosterURL(t *testing.T) {
	validCases := []struct {
		name      string
		raw       string
		wantURL   string
		wantRef   string
		wantHasUA bool
	}{
		{
			name:      "douban img3 jpg",
			raw:       "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
			wantURL:   "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
			wantRef:   doubanPosterReferer,
			wantHasUA: true,
		},
		{
			name:      "douban img9 webp",
			raw:       "https://img9.doubanio.com/view/photo/l/public/p2912345678.webp",
			wantURL:   "https://img9.doubanio.com/view/photo/l/public/p2912345678.webp",
			wantRef:   doubanPosterReferer,
			wantHasUA: true,
		},
		{
			name:      "douban uppercase host with 443 and uppercase ext preserved",
			raw:       "  https://IMG1.DOUBANIO.COM:443/view/photo/m_ratio_poster/public/p123456.JPG  ",
			wantURL:   "https://img1.doubanio.com/view/photo/m_ratio_poster/public/p123456.JPG",
			wantRef:   doubanPosterReferer,
			wantHasUA: true,
		},
		{
			name:      "bangumi large jpg",
			raw:       "https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg",
			wantURL:   "https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg",
			wantRef:   "",
			wantHasUA: false,
		},
		{
			name:      "bangumi common png with 443",
			raw:       "https://LAIN.BGM.TV:443/pic/cover/c/0a/ff/998877_xy-1.PNG",
			wantURL:   "https://lain.bgm.tv/pic/cover/c/0a/ff/998877_xy-1.PNG",
			wantRef:   "",
			wantHasUA: false,
		},
		{
			name:      "bangumi http upgraded to https",
			raw:       "http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg",
			wantURL:   "https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg",
			wantRef:   "",
			wantHasUA: false,
		},
		{
			name:      "bangumi uppercase http with port 80 upgraded to https",
			raw:       "http://LAIN.BGM.TV:80/pic/cover/c/0a/ff/998877_xy-1.png",
			wantURL:   "https://lain.bgm.tv/pic/cover/c/0a/ff/998877_xy-1.png",
			wantRef:   "",
			wantHasUA: false,
		},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			gotURL, gotRef, gotUA, ok := normalizeExternalPosterURL(tc.raw)
			if !ok {
				t.Fatalf("normalizeExternalPosterURL(%q) = false, want true", tc.raw)
			}
			if gotURL != tc.wantURL {
				t.Fatalf("canonicalURL = %q, want %q", gotURL, tc.wantURL)
			}
			if gotRef != tc.wantRef {
				t.Fatalf("referer = %q, want %q", gotRef, tc.wantRef)
			}
			if tc.wantHasUA && gotUA == "" {
				t.Fatalf("expected browser user-agent for %q", tc.raw)
			}
			if !tc.wantHasUA && gotUA != "" {
				t.Fatalf("expected empty user-agent override for %q, got %q", tc.raw, gotUA)
			}
		})
	}

	invalidCases := []string{
		"",
		"   ",
		"/abcDEF1234.jpg",
		"http://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"http://lain.bgm.tv:443/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"http://lain.bgm.tv:8080/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://lain.bgm.tv:80/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://img0.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://img10.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://evil.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://img3.doubanio.com.evil.example/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://evil.example/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://127.0.0.1/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://[::1]/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://img3.doubanio.com:8443/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://lain.bgm.tv:/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://user:pass@img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://user@lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg?foo=1",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg?",
		"https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg#frag",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/../public/p2912345678.jpg",
		"https://img3.doubanio.com/view/photo//s_ratio_poster/public/p2912345678.jpg",
		`https://img3.doubanio.com/view/photo/s_ratio_poster/public\p2912345678.jpg`,
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/%702912345678.jpg",
		"https://lain.bgm.tv/pic/cover/l/8f/2a/%2e%2e/123456_AbCdE.jpg",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/private/p2912345678.jpg",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p123.jpg",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.svg",
		"https://lain.bgm.tv/pic/cover/x/8f/2a/123456_AbCdE.jpg",
		"https://lain.bgm.tv/pic/cover/l/zz/2a/123456_AbCdE.jpg",
		"https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.html",
		"https://image.tmdb.org/t/p/w185/abcDEF1234.jpg",
	}
	for _, raw := range invalidCases {
		if gotURL, _, _, ok := normalizeExternalPosterURL(raw); ok {
			t.Fatalf("normalizeExternalPosterURL(%q) unexpectedly accepted as %q", raw, gotURL)
		}
	}
}

func TestProxyExternalPoster_AuthPortalAndValidation(t *testing.T) {
	env := newDashboardOverviewTestEnv(t, false)
	validDouban := "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg"
	validTarget := "/api/proxy/external_poster?url=" + url.QueryEscape(validDouban)

	// 1. Unauthenticated -> 401/403
	unauthRec := httptest.NewRecorder()
	env.mainHandler.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+validTarget, nil))
	if unauthRec.Code != http.StatusUnauthorized && unauthRec.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated GET %s expected 401/403, got %d (%s)", validTarget, unauthRec.Code, unauthRec.Body.String())
	}

	// 2. Portal listener -> 404 (not mounted on portal, even with admin cookie)
	portalReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+validTarget, nil)
	portalReq.AddCookie(env.adminCookie)
	portalRec := httptest.NewRecorder()
	env.portalHandler.ServeHTTP(portalRec, portalReq)
	if portalRec.Code != http.StatusNotFound {
		t.Fatalf("portal GET %s expected 404, got %d (%s)", validTarget, portalRec.Code, portalRec.Body.String())
	}

	// 3. Invalid URLs -> 400 Bad Request
	invalidURLs := []string{
		"",
		"http://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://evil.example/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://user:pass@img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg?x=1",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg#frag",
		"https://img3.doubanio.com/view/photo/s_ratio_poster/public/../public/p2912345678.jpg",
		"https://lain.bgm.tv:8443/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"http://lain.bgm.tv:443/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"http://lain.bgm.tv:8080/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://lain.bgm.tv:80/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://127.0.0.1/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"https://image.tmdb.org/t/p/w185/abcDEF1234.jpg",
	}
	for _, bad := range invalidURLs {
		target := "/api/proxy/external_poster?url=" + url.QueryEscape(bad)
		rec := env.doAdminGet(target)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s expected 400, got %d (%s)", target, rec.Code, rec.Body.String())
		}
	}
}

func TestProxyExternalPoster_HeadersRefererCachingAndNoHeaderLeak(t *testing.T) {
	doubanURL := "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.webp"
	bgmURL := "https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg"

	var mu sync.Mutex
	var gotRequests []*http.Request

	h := newProxyPWAHandler(Dependencies{
		Config: &config.Config{DataDir: t.TempDir()},
	})
	h.remoteImages = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		gotRequests = append(gotRequests, req.Clone(context.Background()))
		mu.Unlock()
		switch req.URL.Host {
		case "img3.doubanio.com":
			if req.Header.Get("Referer") != doubanPosterReferer {
				return &http.Response{
					StatusCode: http.StatusTeapot,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewReader(nil)),
				}, nil
			}
			hdr := make(http.Header)
			hdr.Set("Content-Type", "image/webp")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     hdr,
				Body:       io.NopCloser(bytes.NewReader(minimalValidWebP)),
			}, nil
		case "lain.bgm.tv":
			hdr := make(http.Header)
			hdr.Set("Content-Type", "image/jpeg")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     hdr,
				Body:       io.NopCloser(bytes.NewReader(minimalValidJPEG)),
			}, nil
		default:
			return nil, fmt.Errorf("unexpected host %q", req.URL.Host)
		}
	}))

	// 1. Douban request carries Referer + browser UA, strips client Cookie/Authorization.
	req1 := httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(doubanURL), nil)
	req1.Header.Set("Cookie", "mh_session=super-secret-cookie")
	req1.Header.Set("Authorization", "Bearer top-secret-token")
	rec1 := httptest.NewRecorder()
	h.handleProxyExternalPoster(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("douban proxy expected 200, got %d", rec1.Code)
	}
	if rec1.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("douban Content-Type = %q, want image/webp", rec1.Header().Get("Content-Type"))
	}
	if rec1.Header().Get("X-Proxy-Cache") != "MISS" {
		t.Fatalf("douban first X-Proxy-Cache = %q, want MISS", rec1.Header().Get("X-Proxy-Cache"))
	}
	if rec1.Header().Get("Cache-Control") != tmdbPosterBrowserCache {
		t.Fatalf("douban Cache-Control = %q, want %q", rec1.Header().Get("Cache-Control"), tmdbPosterBrowserCache)
	}

	// Second Douban request hits in-memory cache (0 additional upstream calls).
	rec1Hit := httptest.NewRecorder()
	h.handleProxyExternalPoster(rec1Hit, httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(doubanURL), nil))
	if rec1Hit.Code != http.StatusOK || rec1Hit.Header().Get("X-Proxy-Cache") != "HIT" {
		t.Fatalf("douban second request expected 200 HIT, got %d %q", rec1Hit.Code, rec1Hit.Header().Get("X-Proxy-Cache"))
	}

	// 2. Bangumi request has empty Referer, MediaHub UA, and no leaked headers.
	req2 := httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(bgmURL), nil)
	req2.Header.Set("Cookie", "mh_session=super-secret-cookie")
	req2.Header.Set("Authorization", "Bearer top-secret-token")
	rec2 := httptest.NewRecorder()
	h.handleProxyExternalPoster(rec2, req2)
	if rec2.Code != http.StatusOK || rec2.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("bangumi proxy expected 200 image/jpeg, got %d %q", rec2.Code, rec2.Header().Get("Content-Type"))
	}

	// 3. Bangumi HTTP URL is upgraded to HTTPS before upstream fetch.
	bgmHTTPURL := "http://lain.bgm.tv/pic/cover/l/44/89/707667_JL0l8.jpg"
	req3 := httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(bgmHTTPURL), nil)
	rec3 := httptest.NewRecorder()
	h.handleProxyExternalPoster(rec3, req3)
	if rec3.Code != http.StatusOK || rec3.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("bangumi http proxy expected 200 image/jpeg, got %d %q", rec3.Code, rec3.Header().Get("Content-Type"))
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotRequests) != 3 {
		t.Fatalf("expected exactly 3 upstream calls, got %d", len(gotRequests))
	}
	dReq := gotRequests[0]
	if dReq.Header.Get("Referer") != doubanPosterReferer {
		t.Fatalf("douban Referer = %q, want %q", dReq.Header.Get("Referer"), doubanPosterReferer)
	}
	if dReq.Header.Get("User-Agent") != externalPosterBrowserUserAgent {
		t.Fatalf("douban UA = %q, want %q", dReq.Header.Get("User-Agent"), externalPosterBrowserUserAgent)
	}
	if dReq.Header.Get("Cookie") != "" || dReq.Header.Get("Authorization") != "" {
		t.Fatalf("douban leaked sensitive headers: cookie=%q auth=%q", dReq.Header.Get("Cookie"), dReq.Header.Get("Authorization"))
	}

	bReq := gotRequests[1]
	if bReq.Header.Get("Referer") != "" {
		t.Fatalf("bangumi Referer = %q, want empty", bReq.Header.Get("Referer"))
	}
	if bReq.Header.Get("User-Agent") != mediaHubUserAgent {
		t.Fatalf("bangumi UA = %q, want %q", bReq.Header.Get("User-Agent"), mediaHubUserAgent)
	}
	if bReq.Header.Get("Cookie") != "" || bReq.Header.Get("Authorization") != "" {
		t.Fatalf("bangumi leaked sensitive headers: cookie=%q auth=%q", bReq.Header.Get("Cookie"), bReq.Header.Get("Authorization"))
	}

	bHTTPReq := gotRequests[2]
	if bHTTPReq.URL.Scheme != "https" || bHTTPReq.URL.Host != "lain.bgm.tv" || bHTTPReq.URL.Path != "/pic/cover/l/44/89/707667_JL0l8.jpg" {
		t.Fatalf("bangumi http input must fetch via https, got %q", bHTTPReq.URL.String())
	}
	if bHTTPReq.Header.Get("Referer") != "" {
		t.Fatalf("bangumi http Referer = %q, want empty", bHTTPReq.Header.Get("Referer"))
	}
	if bHTTPReq.Header.Get("User-Agent") != mediaHubUserAgent {
		t.Fatalf("bangumi http UA = %q, want %q", bHTTPReq.Header.Get("User-Agent"), mediaHubUserAgent)
	}
}

func TestProxyExternalPoster_BlocksRedirectSSRFAndDisallowedFetch(t *testing.T) {
	var evilHits atomic.Int32
	evilServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		evilHits.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(minimalValidJPEG)
	}))
	defer evilServer.Close()

	// Verify real newRemoteImageClient refuses redirects via http.ErrUseLastResponse.
	realClient := newRemoteImageClient("")
	if realClient.CheckRedirect == nil {
		t.Fatal("newRemoteImageClient must set CheckRedirect")
	}
	if err := realClient.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
		t.Fatalf("newRemoteImageClient CheckRedirect = %v, want http.ErrUseLastResponse", err)
	}

	var transportCalls atomic.Int32
	h := newProxyPWAHandler(Dependencies{})
	h.remoteImages = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		transportCalls.Add(1)
		if req.URL.Host == "img9.doubanio.com" {
			hdr := make(http.Header)
			hdr.Set("Location", evilServer.URL+"/internal-secret.jpg")
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     hdr,
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		}
		return http.DefaultTransport.RoundTrip(req)
	}))

	// 1. 302 redirect from an allowlisted domain must NOT be followed.
	redirectPoster := "https://img9.doubanio.com/view/photo/s_ratio_poster/public/p99999999.jpg"
	rec := httptest.NewRecorder()
	h.handleProxyExternalPoster(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(redirectPoster), nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("redirecting upstream expected 404, got %d", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("redirecting upstream expected Cache-Control=no-store, got %q", rec.Header().Get("Cache-Control"))
	}
	if evilHits.Load() != 0 {
		t.Fatalf("SSRF redirect target received %d hits, want 0", evilHits.Load())
	}
	if transportCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream request (no redirect follow), got %d", transportCalls.Load())
	}

	// 2. Direct call to fetchRemoteImageStatusWithOptions rejects non-allowlisted URL before transport.
	before := transportCalls.Load()
	if _, status := h.fetchRemoteImageStatusWithOptions(context.Background(), "https://evil.example/a.jpg", remoteImageOptions{referer: "https://evil.example/"}); status != 0 {
		t.Fatalf("disallowed URL returned status %d, want 0", status)
	}
	if transportCalls.Load() != before {
		t.Fatalf("disallowed URL hit transport %d times, want 0", transportCalls.Load()-before)
	}
}

func TestProxyExternalPoster_DiskCacheReadPruneAndClear(t *testing.T) {
	dataDir := t.TempDir()
	doubanURL := "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2900001234.webp"
	missingURL := "https://lain.bgm.tv/pic/cover/l/aa/bb/404040_missing.jpg"

	var upstreamCalls atomic.Int32
	h := newProxyPWAHandler(Dependencies{
		Config: &config.Config{DataDir: dataDir},
	})
	h.remoteImages = newImageClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		upstreamCalls.Add(1)
		if req.URL.String() == missingURL {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewReader(nil)),
			}, nil
		}
		hdr := make(http.Header)
		hdr.Set("Content-Type", "image/webp")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     hdr,
			Body:       io.NopCloser(bytes.NewReader(minimalValidWebP)),
		}, nil
	}))

	// 1. Fetch writes ext_<sha256>.img to tmdb_poster_cache.
	rec1 := httptest.NewRecorder()
	h.handleProxyExternalPoster(rec1, httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(doubanURL), nil))
	if rec1.Code != http.StatusOK || rec1.Header().Get("X-Proxy-Cache") != "MISS" {
		t.Fatalf("first fetch expected 200 MISS, got %d %q", rec1.Code, rec1.Header().Get("X-Proxy-Cache"))
	}

	sum := sha256.Sum256([]byte(doubanURL))
	diskFile := filepath.Join(dataDir, "tmdb_poster_cache", "ext_"+hex.EncodeToString(sum[:])+".img")
	if _, err := os.Stat(diskFile); err != nil {
		t.Fatalf("expected external disk cache file %s to exist: %v", diskFile, err)
	}

	// 2. Clear memory cache; next request reads .img from disk and detects image/webp.
	h.cache.clear()
	recDisk := httptest.NewRecorder()
	h.handleProxyExternalPoster(recDisk, httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(doubanURL), nil))
	if recDisk.Code != http.StatusOK {
		t.Fatalf("disk hit expected 200, got %d", recDisk.Code)
	}
	if recDisk.Header().Get("X-Proxy-Cache") != "DISK" {
		t.Fatalf("expected X-Proxy-Cache=DISK, got %q", recDisk.Header().Get("X-Proxy-Cache"))
	}
	if recDisk.Header().Get("Content-Type") != "image/webp" {
		t.Fatalf("expected Content-Type=image/webp from .img sniff, got %q", recDisk.Header().Get("Content-Type"))
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("disk hit should not re-fetch upstream, calls=%d", upstreamCalls.Load())
	}

	// 3. 404 negative cache deduplicates upstream miss.
	recMiss1 := httptest.NewRecorder()
	h.handleProxyExternalPoster(recMiss1, httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(missingURL), nil))
	recMiss2 := httptest.NewRecorder()
	h.handleProxyExternalPoster(recMiss2, httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(missingURL), nil))
	if recMiss1.Code != http.StatusNotFound || recMiss2.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on missing poster, got %d / %d", recMiss1.Code, recMiss2.Code)
	}
	if upstreamCalls.Load() != 2 {
		t.Fatalf("expected negative cache to keep upstreamCalls=2, got %d", upstreamCalls.Load())
	}

	// 4. Prune deletes oldest ext_*.img when file count exceeds maxTMDBPosterDiskFiles.
	pruneDir := filepath.Join(t.TempDir(), "prune_cache")
	if err := os.MkdirAll(pruneDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldestExt := filepath.Join(pruneDir, "ext_0000000000000000000000000000000000000000000000000000000000000000.img")
	if err := os.WriteFile(oldestExt, minimalValidJPEG, 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(oldestExt, oldTime, oldTime)
	for i := 0; i < maxTMDBPosterDiskFiles; i++ {
		p := filepath.Join(pruneDir, fmt.Sprintf("w185_item%04d.jpg", i))
		if err := os.WriteFile(p, minimalValidJPEG, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h.pruneTMDBPosterDiskCache(pruneDir)
	if _, err := os.Stat(oldestExt); !os.IsNotExist(err) {
		t.Fatalf("expected pruneTMDBPosterDiskCache to remove oldest ext_*.img, err=%v", err)
	}

	// 5. handleClearProxyCache removes ext_*.img and clears negative cache.
	recClear := httptest.NewRecorder()
	h.handleClearProxyCache(recClear, httptest.NewRequest(http.MethodPost, "/api/proxy/clear_cache", nil))
	if recClear.Code != http.StatusOK {
		t.Fatalf("clear cache expected 200, got %d", recClear.Code)
	}
	if _, err := os.Stat(diskFile); !os.IsNotExist(err) {
		t.Fatalf("expected ext_*.img removed after clear_cache, err=%v", err)
	}
	recMiss3 := httptest.NewRecorder()
	h.handleProxyExternalPoster(recMiss3, httptest.NewRequest(http.MethodGet, "/api/proxy/external_poster?url="+url.QueryEscape(missingURL), nil))
	if recMiss3.Code != http.StatusNotFound || upstreamCalls.Load() != 3 {
		t.Fatalf("expected negative cache cleared so next 404 hits upstream: code=%d calls=%d", recMiss3.Code, upstreamCalls.Load())
	}
}
