package moviepilot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMoviePilotHealthDownloadsSubscribesAndAddSubscribe(t *testing.T) {
	const token = "mp-secret-api-token-778899"

	var lastReq AddSubscribeRequest
	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		// MoviePilot v2 rejects non-JWT tokens when Authorization: Bearer is sent.
		if r.Header.Get("Authorization") != "" {
			http.Error(w, `{"success":false,"message":"token校验不通过"}`, http.StatusForbidden)
			return false
		}
		if r.Header.Get("X-API-KEY") != token {
			http.Error(w, "invalid token: "+token, http.StatusUnauthorized)
			return false
		}
		return true
	}

	mux.HandleFunc("/api/v1/system/health", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"status":  "ok",
			"version": "2.4.1",
		})
	})

	mux.HandleFunc("/api/v1/download/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode([]DownloadTask{
			{
				Hash:     "hash-1",
				Title:    "Dune Part Two 2024 2160p",
				State:    "downloading",
				Progress: 68.5,
				Size:     1024000,
			},
		})
	})

	mux.HandleFunc("/api/v1/subscribe/", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data": []SubscribeItem{
					{
						ID:           11,
						Name:         "Severance",
						Year:         "2022",
						Type:         "电视剧",
						TMDBID:       95396,
						Season:       2,
						TotalEpisode: 10,
						LackEpisode:  2,
						State:        "R",
					},
				},
			})
		case http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&lastReq)
			if lastReq.TMDBID == 99999 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"success": false,
					"message": "already subscribed token=" + token,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"message": "订阅成功",
				"data":    map[string]any{"id": 88},
			})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient(srv.URL+"/", token)
	if client.BaseURL() != srv.URL || !client.Configured() {
		t.Fatalf("unexpected client state: base=%q configured=%v", client.BaseURL(), client.Configured())
	}

	ctx := context.Background()

	h, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health failed: %v", err)
	}
	if !h.OK || h.Version != "2.4.1" {
		t.Fatalf("unexpected health: %+v", h)
	}

	downloads, err := client.ListDownloads(ctx)
	if err != nil {
		t.Fatalf("ListDownloads failed: %v", err)
	}
	if len(downloads) != 1 || downloads[0].Hash != "hash-1" || downloads[0].Progress != 68.5 {
		t.Fatalf("unexpected downloads: %+v", downloads)
	}

	subs, err := client.ListSubscribes(ctx)
	if err != nil {
		t.Fatalf("ListSubscribes failed: %v", err)
	}
	if len(subs) != 1 || subs[0].TMDBID != 95396 || subs[0].LackEpisode != 2 {
		t.Fatalf("unexpected subscribes: %+v", subs)
	}

	addRes, err := client.AddSubscribe(ctx, AddSubscribeRequest{
		Name:   "The Last of Us",
		Type:   "电视剧",
		TMDBID: 100088,
		Season: 2,
	})
	if err != nil {
		t.Fatalf("AddSubscribe failed: %v", err)
	}
	if !addRes.OK || addRes.ID != 88 || lastReq.TMDBID != 100088 {
		t.Fatalf("unexpected AddSubscribe result=%+v req=%+v", addRes, lastReq)
	}

	// Rejected subscribe must return error with redacted token.
	_, err = client.AddSubscribe(ctx, AddSubscribeRequest{Name: "Dup", TMDBID: 99999})
	if err == nil {
		t.Fatal("expected error for rejected AddSubscribe")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("error leaked MoviePilot token: %q", err.Error())
	}

	// Missing name & tmdbid must return ErrInvalidArgument.
	if _, err := client.AddSubscribe(ctx, AddSubscribeRequest{}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument, got %v", err)
	}
}

func TestMoviePilotErrorRedactsTokenAndInvalidProxy(t *testing.T) {
	const token = "mp-leak-check-token-554433"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden X-API-KEY="+token+" Bearer "+token, http.StatusForbidden)
	}))
	defer srv.Close()

	client := NewClient(srv.URL, token)
	_, err := client.ListDownloads(context.Background())
	if err == nil {
		t.Fatal("expected 403 error")
	}
	if strings.Contains(err.Error(), token) {
		t.Fatalf("APIError leaked MoviePilot token: %q", err.Error())
	}

	if _, err := NewClientWithOptions(Options{
		BaseURL:  srv.URL,
		Token:    token,
		ProxyURL: "://bad-proxy",
	}); !errors.Is(err, ErrInvalidProxyURL) {
		t.Fatalf("expected ErrInvalidProxyURL, got %v", err)
	}
}
