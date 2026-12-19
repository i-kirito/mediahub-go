package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/plugins"
)

func TestSymediaOpenAPIKeyDoesNotFollowRedirects(t *testing.T) {
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		if r.Header.Get("X-API-Key") != "" {
			t.Error("redirect destination received X-API-Key")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirectURL := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/open/system/health" {
			t.Errorf("unexpected upstream request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("X-API-Key") != "redirect-test-key" {
			t.Error("Open API request is missing its credential")
		}
		http.Redirect(w, r, redirectURL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
		return SymediaHDHiveConfig{BaseURL: server.URL, APIKey: "redirect-test-key", Timeout: 3 * time.Second}
	})
	if _, err := adapter.AccountInfo(context.Background()); err == nil {
		t.Fatal("expected redirected Open API request to fail")
	}
	if received.Load() != 0 {
		t.Fatal("redirect destination received the Open API request")
	}
}

func TestSymediaHDHiveAdapterAccountInfoAndSearch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/open/system/health", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-API-Key"); got != "test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"summary": "ok",
			"data": map[string]any{
				"version":         "1.0.0",
				"configured":      true,
				"reauth_required": false,
				"hdhive": map[string]any{
					"userid":             "54606",
					"display_name":       "g2412712507@gmail.com",
					"refresh_expires_at": "2027-01-01T00:00:00Z",
					"points":             9050,
					"checked_in_today":   true,
				},
			},
		})
	})
	mux.HandleFunc("/api/v1/open/resources/search", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-API-Key"); got != "test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["target"] != "hdhive" {
			t.Errorf("expected target=hdhive, got %v", body["target"])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": map[string]any{
				"items": []any{
					map[string]any{
						"slug":          "abc123",
						"resource_id":   "res-1",
						"title":         "测试影片",
						"media_type":    "movie",
						"tmdb_id":       678,
						"unlock_points": 12,
						"share_size":    "1.2GB",
					},
				},
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
		return SymediaHDHiveConfig{BaseURL: srv.URL, APIKey: "test-key", Timeout: 3 * time.Second}
	})
	if !adapter.Configured() {
		t.Fatalf("expected adapter configured")
	}
	info, err := adapter.AccountInfo(context.Background())
	if err != nil {
		t.Fatalf("AccountInfo: %v", err)
	}
	if info["userid"] != "54606" || info["source"] != "symedia" || info["provider_label"] != "Symedia" {
		t.Fatalf("unexpected account info: %+v", info)
	}
	if info["authorized"] != true {
		t.Fatalf("expected configured=true + reauth_required=false to be authorized, got %+v", info)
	}
	if info["points"] != float64(9050) && info["points"] != 9050 {
		t.Fatalf("expected points 9050, got %v", info["points"])
	}

	items, err := adapter.Search(context.Background(), plugins.HDHiveSearchRequest{Query: "测试", MediaType: "movie"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(items) != 1 || items[0].Slug != "abc123" || items[0].PointsCost != 12 {
		t.Fatalf("unexpected search items: %+v", items)
	}
	if _, err := adapter.Checkin(context.Background(), "primary", "normal"); err == nil || !strings.Contains(err.Error(), "签到") {
		t.Fatalf("expected checkin unsupported error, got %v", err)
	}
	if _, err := adapter.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "abc123"}); err == nil || !strings.Contains(err.Error(), "解锁") {
		t.Fatalf("expected unlock unsupported error, got %v", err)
	}
}
