package re0relay

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestServerHealthInfoOAuthAndAPIProxy(t *testing.T) {
	var seenAPIKey, seenAuth, seenClientID, seenGrant, seenPath, seenQuery string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAPIKey = r.Header.Get("X-API-Key")
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.Path
		seenQuery = r.URL.RawQuery

		switch r.URL.Path {
		case "/api/public/openapi/oauth/token":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenClientID, _ = body["client_id"].(string)
			seenGrant, _ = body["grant_type"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"access_token":  "tok-access-1",
					"refresh_token": "tok-refresh-1",
					"expires_in":    3600,
				},
			})
		case "/api/public/openapi/oauth/refresh":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenClientID, _ = body["client_id"].(string)
			seenGrant, _ = body["grant_type"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": map[string]any{
					"access_token":  "tok-access-2",
					"refresh_token": "tok-refresh-2",
					"expires_in":    7200,
				},
			})
		case "/api/open/resources/movie/550":
			w.Header().Set("Retry-After", "180")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    []map[string]any{{"slug": "fight-club-4k"}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	srv, err := NewServer(Config{
		ClientID:        "app_owner_test",
		APIKey:          "owner-secret-api-key",
		UpstreamBaseURL: upstream.URL,
		PublicBaseURL:   "https://relay.example.com",
		HTTPClient:      upstream.Client(),
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// 1. /health exposes client_id and never exposes APIKey.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "app_owner_test") || strings.Contains(rec.Body.String(), "owner-secret-api-key") {
		t.Fatalf("unexpected /health: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. /re0/info returns discovery URLs.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/re0/info", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https://relay.example.com/re0/api") {
		t.Fatalf("unexpected /re0/info: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. /re0/oauth/token injects owner X-API-Key and forces owner client_id.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/re0/oauth/token", bytes.NewBufferString(`{"code":"abc123","redirect_uri":"https://mh.example.com/cb","client_id":"spoofed"}`))
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || seenAPIKey != "owner-secret-api-key" || seenClientID != "app_owner_test" || seenGrant != "authorization_code" {
		t.Fatalf("unexpected /re0/oauth/token: code=%d key=%q cid=%q grant=%q body=%s", rec.Code, seenAPIKey, seenClientID, seenGrant, rec.Body.String())
	}

	// 4. /re0/oauth/refresh injects owner X-API-Key and client_id.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/re0/oauth/refresh", bytes.NewBufferString(`{"refresh_token":"tok-refresh-1"}`))
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || seenGrant != "refresh_token" || !strings.Contains(rec.Body.String(), "tok-access-2") {
		t.Fatalf("unexpected /re0/oauth/refresh: code=%d grant=%q body=%s", rec.Code, seenGrant, rec.Body.String())
	}

	// 5. /re0/api/* rejects missing Bearer token before touching upstream.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/re0/api/resources/movie/550", nil))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "MISSING_ACCESS_TOKEN") {
		t.Fatalf("expected 401 MISSING_ACCESS_TOKEN, got %d %s", rec.Code, rec.Body.String())
	}

	// 6. /re0/api/* forwards Bearer token, injects X-API-Key, preserves query & Retry-After.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/re0/api/resources/movie/550?type=115", nil)
	req.Header.Set("Authorization", "Bearer tok-access-2")
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || seenPath != "/api/open/resources/movie/550" || seenQuery != "type=115" || seenAuth != "Bearer tok-access-2" || seenAPIKey != "owner-secret-api-key" || rec.Header().Get("Retry-After") != "180" {
		t.Fatalf("unexpected /re0/api proxy: code=%d path=%q query=%q auth=%q retry=%q body=%s", rec.Code, seenPath, seenQuery, seenAuth, rec.Header().Get("Retry-After"), rec.Body.String())
	}
}

func TestServerSecuritySharedTokenTraversalAndRateLimit(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	}))
	defer upstream.Close()

	now := time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC)
	srv, err := NewServer(Config{
		ClientID:        "app_owner",
		APIKey:          "secret-key",
		UpstreamBaseURL: upstream.URL,
		SharedToken:     "relay-shared-token",
		RateLimitRPM:    2,
		HTTPClient:      upstream.Client(),
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// Missing X-Relay-Token rejected on /re0/info.
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/re0/info", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without shared token, got %d", rec.Code)
	}

	// Path traversal rejected.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/re0/api/..%2fadmin", nil)
	req.Header.Set("X-Relay-Token", "relay-shared-token")
	req.Header.Set("Authorization", "Bearer user-tok")
	req.RemoteAddr = "203.0.113.10:12345"
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for path traversal, got %d %s", rec.Code, rec.Body.String())
	}

	// Rate limit enforces 2 rpm per IP (request above counted as #1).
	req2 := httptest.NewRequest(http.MethodGet, "/re0/info", nil)
	req2.Header.Set("X-Relay-Token", "relay-shared-token")
	req2.RemoteAddr = "203.0.113.10:12346"
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 2nd request to succeed, got %d", rec2.Code)
	}

	req3 := httptest.NewRequest(http.MethodGet, "/re0/info", nil)
	req3.Header.Set("X-Relay-Token", "relay-shared-token")
	req3.RemoteAddr = "203.0.113.10:12347"
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 3rd request to be rate-limited (429), got %d", rec3.Code)
	}
}
