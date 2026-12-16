package web

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHttpsEnforcementBlocksExternalHostSpoofing(t *testing.T) {
	mw := HttpsEnforcementMiddleware(HttpsEnforcementConfig{
		Enabled:  true,
		PulseURL: "https://media.example.com",
	})
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	spoofedHosts := []string{
		"localhost",
		"localhost:10307",
		"127.0.0.1",
		"127.0.0.1:10308",
		"[::1]:10308",
		"192.168.31.213:10307",
		"nas.local",
	}

	for _, host := range spoofedHosts {
		// Auth write from public IP with spoofed localhost/LAN Host must be rejected (403).
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "http://media.example.com/api/login", nil)
		req.Host = host
		req.RemoteAddr = "203.0.113.55:44123"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for external POST /api/login spoofing Host=%q, got %d", host, rec.Code)
		}

		// Plain HTTP GET from public IP with spoofed Host must redirect (308) to PulseURL.
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "http://media.example.com/request", nil)
		req.Host = host
		req.RemoteAddr = "203.0.113.55:44124"
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusPermanentRedirect {
			t.Fatalf("expected 308 for external GET /request spoofing Host=%q, got %d", host, rec.Code)
		}
	}
}

func TestHttpsEnforcementPortalEdgeLoopbackRequiresHTTPSMarker(t *testing.T) {
	// Portal 10308 mode behind Edge (127.0.0.1 -> 10308): TrustedProxyMode=true,
	// TrustLoopbackAsLocal defaults to false.
	portalMW := HttpsEnforcementMiddleware(HttpsEnforcementConfig{
		Enabled:          true,
		PulseURL:         "https://media.example.com",
		TrustedProxyMode: true,
	})
	h := portalMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 1. Loopback peer WITHOUT X-Forwarded-Proto: https -> MUST NOT bypass!
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://media.example.com/api/login", nil)
	req.RemoteAddr = "127.0.0.1:51000"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on portal loopback plain HTTP POST /api/login without HTTPS marker, got %d", rec.Code)
	}

	// 2. Loopback peer with spoofed Host: localhost and NO HTTPS marker -> MUST NOT bypass!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://localhost/request?x=1", nil)
	req.Host = "localhost"
	req.RemoteAddr = "127.0.0.1:51001"
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusPermanentRedirect || rec.Header().Get("Location") != "https://media.example.com/request?x=1" {
		t.Fatalf("expected 308 redirect on portal loopback plain HTTP GET without HTTPS marker, got code=%d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 3. Loopback peer WITH X-Forwarded-Proto: https -> ALLOWED + HSTS!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://media.example.com/api/login", nil)
	req.RemoteAddr = "127.0.0.1:51002"
	req.Header.Set("X-Forwarded-Proto", "https")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("expected 200 + HSTS on trusted proxy loopback with X-Forwarded-Proto: https, got code=%d hsts=%q", rec.Code, rec.Header().Get("Strict-Transport-Security"))
	}

	// 4. External public IP spoofing X-Forwarded-Proto: https even in TrustedProxyMode -> MUST NOT bypass!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://media.example.com/api/login", nil)
	req.RemoteAddr = "198.51.100.7:51003"
	req.Header.Set("X-Forwarded-Proto", "https")
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when external client spoofs X-Forwarded-Proto: https in TrustedProxyMode, got %d", rec.Code)
	}
}

func TestHttpsEnforcementDirectAdminVsStrictModes(t *testing.T) {
	// Direct Admin (10307): TrustedProxyMode=false, TrustLoopbackAsLocal defaults to true.
	adminMW := HttpsEnforcementMiddleware(HttpsEnforcementConfig{
		Enabled:  true,
		PulseURL: "https://media.example.com",
	})
	adminH := adminMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Direct loopback admin allowed.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10307/api/login", nil)
	req.RemoteAddr = "127.0.0.1:52000"
	adminH.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected direct admin loopback 200, got %d", rec.Code)
	}

	// Direct LAN peer allowed.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://192.168.31.213:10307/api/login", nil)
	req.RemoteAddr = "192.168.31.88:52001"
	adminH.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected direct LAN peer 200, got %d", rec.Code)
	}

	// FRP Edge listener socket (127.0.0.2) without TrustedProxyMode must NOT be treated as local!
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://media.example.com/api/login", nil)
	req.RemoteAddr = "127.0.0.1:52002"
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP("127.0.0.2"), Port: 19298}))
	adminH.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for plain HTTP arriving on FRP Edge 127.0.0.2 without trusted HTTPS, got %d", rec.Code)
	}

	// Explicit TrustLoopbackAsLocal=false with TrustedProxyMode=false ignores X-Forwarded-Proto even from loopback.
	strictMW := HttpsEnforcementMiddleware(HttpsEnforcementConfig{
		Enabled:              true,
		PulseURL:             "https://media.example.com",
		TrustedProxyMode:     false,
		TrustLoopbackAsLocal: BoolPtr(false),
	})
	strictH := strictMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "http://media.example.com/api/login", nil)
	req.RemoteAddr = "127.0.0.1:52003"
	req.Header.Set("X-Forwarded-Proto", "https")
	strictH.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when TrustedProxyMode=false and TrustLoopbackAsLocal=false even with X-Forwarded-Proto: https, got %d", rec.Code)
	}
}
