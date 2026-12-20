package web

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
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
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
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
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(bytes.NewReader(tinyTestPNG))}
}

func TestGapPosterRedirectUsesConfiguredProxyAndCache(t *testing.T) {
	const target = "https://image.tmdb.org/t/p/original/poster.jpg"
	cdn := httptest.NewTLSServer(http.NotFoundHandler())
	defer cdn.Close()
	var upstream, proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		if r.Method != http.MethodConnect || r.Host != "image.tmdb.org:443" {
			t.Errorf("unexpected proxy request: %s %s", r.Method, r.Host)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = rw.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		if err := rw.Flush(); err != nil {
			t.Error(err)
			return
		}
		tunnel := tls.Server(conn, &tls.Config{Certificates: cdn.TLS.Certificates})
		request, err := http.ReadRequest(bufio.NewReader(tunnel))
		if err != nil {
			t.Error(err)
			return
		}
		defer request.Body.Close()
		if request.Host != "image.tmdb.org" || request.URL.Path != "/t/p/original/poster.jpg" {
			t.Errorf("unexpected CDN request: %s %s", request.Host, request.URL)
		}
		for _, header := range []string{"X-Emby-Token", "Authorization", "Cookie", "Referer"} {
			if request.Header.Get(header) != "" {
				t.Errorf("%s reached the CDN", header)
			}
		}
		resp := posterResponse(http.StatusOK)
		resp.ContentLength = int64(len(tinyTestPNG))
		resp.Close = true
		if err := resp.Write(tunnel); err != nil {
			t.Error(err)
		}
	}))
	defer proxy.Close()

	h := newProxyPWAHandler(Dependencies{Config: &config.Config{
		EmbyHost: "https://fixture.invalid", EmbyAPIKey: "fixture-emby-token", ProxyURL: proxy.URL,
	}})
	configuredTransport := h.remoteImages.Transport.(*http.Transport)
	configuredTransport.TLSClientConfig = cdn.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	configuredTransport.TLSClientConfig.ServerName = cdn.Certificate().DNSNames[0]
	defer h.remoteImages.CloseIdleConnections()
	h.httpClient.Transport = posterTransport(func(r *http.Request) (*http.Response, error) {
		upstream.Add(1)
		if r.Header.Get("X-Emby-Token") != "fixture-emby-token" {
			t.Error("Emby credential did not reach the media server")
		}
		resp := posterResponse(http.StatusFound)
		resp.Header.Set("Location", target)
		return resp, nil
	})
	router := chi.NewRouter()
	h.mountPublicRoutes(router)
	for _, cache := range []string{"MISS", "HIT"} {
		req := httptest.NewRequest(http.MethodGet, "/api/gaps/poster/a?tag=revision", nil)
		req.Header.Set("Authorization", "Bearer fixture-browser")
		req.Header.Set("Cookie", "session=fixture")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), tinyTestPNG) ||
			rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("X-Proxy-Cache") != cache {
			t.Fatalf("want %s with PNG, got %d %v", cache, rec.Code, rec.Header())
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
			rec.Header().Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
			t.Fatalf("missing image response protections on %s: %v", cache, rec.Header())
		}
	}
	if upstream.Load() != 1 || proxied.Load() != 1 {
		t.Fatalf("Emby requests=%d, proxy CONNECT requests=%d", upstream.Load(), proxied.Load())
	}
}

func TestGapPosterRejectsUnsafeRedirectTargets(t *testing.T) {
	for _, location := range []string{
		"", "/local/poster.jpg", "http://image.tmdb.org/poster.jpg",
		"https://image.tmdb.org.attacker.invalid/poster.jpg", "https://user:fixture@image.tmdb.org/poster.jpg",
		"https://image.tmdb.org:8443/poster.jpg", "https://127.0.0.1/poster.jpg",
		"https://192.168.1.1/poster.jpg", "https://[::1]/poster.jpg", "https://[::ffff:127.0.0.1]/poster.jpg",
	} {
		t.Run(location, func(t *testing.T) {
			h, router := gapPosterFixture(func(*http.Request) (*http.Response, error) {
				resp := posterResponse(http.StatusFound)
				resp.Header.Set("Location", location)
				return resp, nil
			})
			h.remoteImages.Transport = posterTransport(func(*http.Request) (*http.Response, error) {
				t.Error("unsafe redirect reached the external transport")
				return nil, fmt.Errorf("unexpected outbound request")
			})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gaps/poster/a", nil))
			if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/static/img/logo-app.png" {
				t.Fatal(rec.Code, rec.Header())
			}
		})
	}
}

func TestGapPosterRejectsInvalidRedirectResponses(t *testing.T) {
	for _, test := range []string{"second redirect", "non-image", "oversize", "empty"} {
		t.Run(test, func(t *testing.T) {
			h, router := gapPosterFixture(func(*http.Request) (*http.Response, error) {
				resp := posterResponse(http.StatusFound)
				resp.Header.Set("Location", "https://image.tmdb.org/t/p/original/poster.jpg")
				return resp, nil
			})
			var calls int
			h.remoteImages.Transport = posterTransport(func(*http.Request) (*http.Response, error) {
				calls++
				resp := posterResponse(http.StatusOK)
				switch test {
				case "second redirect":
					resp.StatusCode = http.StatusTemporaryRedirect
					resp.Header.Set("Location", "https://image.tmdb.org/another.jpg")
				case "non-image":
					resp.Header.Set("Content-Type", "text/html")
				case "oversize":
					resp.Body = io.NopCloser(strings.NewReader(strings.Repeat("x", maxProxyImageBytes+1)))
				case "empty":
					resp.Body = http.NoBody
				}
				return resp, nil
			})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gaps/poster/a", nil))
			if calls != 1 || rec.Code != http.StatusFound || rec.Header().Get("Location") != "/static/img/logo-app.png" {
				t.Fatal(calls, rec.Code, rec.Header())
			}
			if _, ok := h.cache.get("unversioned:gap-poster:a:w300q78"); ok {
				t.Fatal("invalid poster was cached")
			}
		})
	}
}

func TestGapPosterRejectsUntrustedImageContent(t *testing.T) {
	const svg = `<svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>`
	for _, test := range []struct {
		name, contentType, body string
	}{
		{"SVG", "image/svg+xml", svg},
		{"SVG disguised as PNG", "image/png", svg},
		{"XML SVG disguised as JPEG", "image/jpeg", `<?xml version="1.0"?>` + svg},
		{"HTML disguised as WebP", "image/webp", "<!DOCTYPE HTML><html><body>fixture</body></html>"},
		{"SVG disguised as AVIF", "image/avif", svg},
		{"unlisted image type", "image/tiff", string(tinyTestPNG)},
		{"malformed media type", "image/png; invalid", string(tinyTestPNG)},
		{"missing media type", "", string(tinyTestPNG)},
	} {
		t.Run(test.name, func(t *testing.T) {
			untrusted := func(*http.Request) (*http.Response, error) {
				resp := posterResponse(http.StatusOK)
				resp.Header.Set("Content-Type", test.contentType)
				resp.Body = io.NopCloser(strings.NewReader(test.body))
				return resp, nil
			}
			for _, source := range []string{"Emby", "redirect"} {
				t.Run(source, func(t *testing.T) {
					upstream := untrusted
					if source == "redirect" {
						upstream = func(*http.Request) (*http.Response, error) {
							resp := posterResponse(http.StatusFound)
							resp.Header.Set("Location", "https://image.tmdb.org/t/p/original/poster.jpg")
							return resp, nil
						}
					}
					h, router := gapPosterFixture(upstream)
					h.remoteImages.Transport = posterTransport(untrusted)
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gaps/poster/a", nil))
					if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/static/img/logo-app.png" {
						t.Fatalf("untrusted image returned %d %v", rec.Code, rec.Header())
					}
					if _, ok := h.cache.get("unversioned:gap-poster:a:w300q78"); ok {
						t.Fatal("untrusted image was cached")
					}
				})
			}
		})
	}
}

func TestReadProxyImageRecognizesRasterMIMEs(t *testing.T) {
	for _, test := range []struct {
		contentType, body string
	}{
		{"image/jpeg", "\xff\xd8\xff"},
		{"image/png", string(tinyTestPNG)},
		{"image/webp", "RIFF\x00\x00\x00\x00WEBPVP"},
		{"image/gif", "GIF89a"},
		{"image/bmp", "BM"},
		{"image/avif", "\x00\x00\x00\x14ftypavif\x00\x00\x00\x00mif1"},
		{"image/avif", "\x00\x00\x00\x14ftypmsf1\x00\x00\x00\x00avis"},
	} {
		t.Run(test.contentType, func(t *testing.T) {
			resp := posterResponse(http.StatusOK)
			resp.Header.Set("Content-Type", test.contentType+"; fixture=1")
			resp.Body = io.NopCloser(strings.NewReader(test.body))
			img, status := readProxyImage(resp)
			if status != http.StatusOK || img.contentType != test.contentType || string(img.body) != test.body {
				t.Fatalf("raster signature rejected: status=%d type=%q", status, img.contentType)
			}
		})
	}
	for _, test := range []struct {
		name, body string
	}{
		{"size smaller than header", "\x00\x00\x00\x0cftypavif\x00\x00\x00\x00"},
		{"unaligned box size", "\x00\x00\x00\x12ftypavif\x00\x00\x00\x00mif1"},
		{"box larger than body", "\x00\x00\x00\x40ftypavif\x00\x00\x00\x00mif1"},
		{"brand only in minor version", "\x00\x00\x00\x14ftypisomavifmif1"},
	} {
		t.Run("malformed avif "+test.name, func(t *testing.T) {
			resp := posterResponse(http.StatusOK)
			resp.Header.Set("Content-Type", "image/avif")
			resp.Body = io.NopCloser(strings.NewReader(test.body))
			if _, status := readProxyImage(resp); status != 0 {
				t.Fatalf("malformed AVIF accepted with status %d", status)
			}
		})
	}
}

func TestArtworkProxyRoutesEnforceRasterPolicy(t *testing.T) {
	for _, route := range []struct {
		path           string
		rejectedStatus int
	}{
		{"/api/proxy/image/%s/primary", http.StatusFound},
		{"/api/proxy/smart_image?item_id=%s", http.StatusNotFound},
		{"/api/proxy/user_image?user_id=%s", http.StatusFound},
		{"/api/proxy/user_image/%s", http.StatusFound},
		{"/api/library/image/%s", http.StatusFound},
		{"/api/gaps/poster/%s", http.StatusFound},
	} {
		t.Run(route.path, func(t *testing.T) {
			_, router := gapPosterFixture(func(r *http.Request) (*http.Response, error) {
				response := posterResponse(http.StatusOK)
				if strings.Contains(r.URL.Path, "/b/") {
					response.Body = io.NopCloser(strings.NewReader("<svg></svg>"))
				}
				return response, nil
			})
			for _, cache := range []string{"MISS", "HIT"} {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf(route.path, "a"), nil))
				headers := rec.Header()
				if rec.Code != http.StatusOK || headers.Get("Content-Type") != "image/png" ||
					headers.Get("X-Proxy-Cache") != cache || headers.Get("X-Content-Type-Options") != "nosniff" ||
					headers.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
					t.Fatalf("raster %s: status = %d, headers = %v", cache, rec.Code, headers)
				}
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf(route.path, "b"), nil))
			if rec.Code != route.rejectedStatus {
				t.Fatalf("mismatched signature: status = %d, want %d", rec.Code, route.rejectedStatus)
			}
		})
	}
}

func TestProxyUserImageChecksStoredAvatarContent(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, db.Options{DataDir: t.TempDir(), MediaHubMigrations: migrations.MediaHubFS()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := newProxyPWAHandler(Dependencies{DB: store})
	router := chi.NewRouter()
	h.mountPublicRoutes(router)

	for _, test := range []struct {
		id, body string
		want     int
	}{
		{"raster", string(tinyTestPNG), http.StatusOK},
		{"markup", "<svg></svg>", http.StatusFound},
	} {
		t.Run(test.id, func(t *testing.T) {
			avatar := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(test.body))
			if _, err := store.MediaHub.Writer.ExecContext(ctx,
				"INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)",
				"avatar:"+test.id, fmt.Sprintf("%q", avatar), time.Now().UTC().Format(time.RFC3339),
			); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/user_image/"+test.id, nil))
			if rec.Code != test.want {
				t.Fatalf("status=%d, want %d", rec.Code, test.want)
			}
			if test.want == http.StatusOK {
				if rec.Header().Get("X-Avatar-Source") != "upload" || rec.Header().Get("Content-Type") != "image/png" ||
					rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
					rec.Header().Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
					t.Fatal(rec.Header())
				}
			} else if rec.Header().Get("Location") != defaultUserAvatarURL {
				t.Fatal(rec.Header())
			}
		})
	}
}

func TestRemoteImageDialRejectsNonPublicIP(t *testing.T) {
	for _, addr := range []string{
		"0.0.0.1:443", "127.0.0.1:443", "192.168.1.1:443", "169.254.169.254:443",
		"100.64.0.1:443", "240.0.0.1:443", "[::1]:443", "[::ffff:127.0.0.1]:443",
		"[64:ff9b::127.0.0.1]:443", "[2002:7f00:0001::1]:443",
	} {
		if err := guardRemoteImageDial("tcp", addr, nil); err == nil {
			t.Errorf("accepted %s", addr)
		}
	}
	for _, addr := range []string{"1.1.1.1:443", "[2606:4700:4700::1111]:443"} {
		if err := guardRemoteImageDial("tcp", addr, nil); err != nil {
			t.Errorf("rejected %s: %v", addr, err)
		}
	}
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
			if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), tinyTestPNG) {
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
