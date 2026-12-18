package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/platform/logx"
)

func TestEmbyClientEndpointsAndAuthHeaders(t *testing.T) {
	const apiKey = "emby-secret-api-key-999"

	mux := http.NewServeMux()
	checkAuth := func(w http.ResponseWriter, r *http.Request) bool {
		if got := r.Header.Get("X-Emby-Token"); got != apiKey {
			http.Error(w, "missing or bad X-Emby-Token", http.StatusUnauthorized)
			return false
		}
		if auth := r.Header.Get("X-Emby-Authorization"); !strings.Contains(auth, `MediaBrowser Client="MediaHub-Go"`) {
			http.Error(w, "missing X-Emby-Authorization", http.StatusBadRequest)
			return false
		}
		return true
	}

	mux.HandleFunc("/System/Ping", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Emby Server"))
	})

	mux.HandleFunc("/System/Info", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(SystemInfo{
			ID:         "srv-1",
			ServerName: "Home-Emby",
			Version:    "4.8.10.0",
		})
	})

	mux.HandleFunc("/Items/Counts", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(ItemCounts{
			MovieCount:   1200,
			SeriesCount:  340,
			EpisodeCount: 9800,
		})
	})

	mux.HandleFunc("/Library/VirtualFolders", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode([]VirtualFolder{
			{Name: "Movies", ItemID: "lib-1", CollectionType: "movies", Locations: []string{"/media/movies"}},
			{Name: "TV Shows", ItemID: "lib-2", CollectionType: "tvshows", Locations: []string{"/media/tv"}},
		})
	})

	mux.HandleFunc("/Users", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode([]User{
			{ID: "u-1", Name: "alice", Policy: UserPolicy{IsAdministrator: true}},
			{ID: "u-2", Name: "bob", Policy: UserPolicy{IsAdministrator: false}},
		})
	})

	mux.HandleFunc("/Users/u-2", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode(User{
			ID:     "u-2",
			Name:   "bob",
			Policy: UserPolicy{IsAdministrator: false, EnableContentDownloading: false},
		})
	})

	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		_ = json.NewEncoder(w).Encode([]SessionInfo{
			{
				ID:       "sess-1",
				UserID:   "u-2",
				UserName: "bob",
				Client:   "Infuse",
				NowPlayingItem: &MediaItem{
					ID:   "mv-1",
					Name: "Inception",
					Type: "Movie",
				},
			},
		})
	})

	mux.HandleFunc("/Users/u-1/Items/Latest", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.URL.Query().Get("ParentId") != "lib-2" || r.URL.Query().Get("Limit") != "5" {
			http.Error(w, "unexpected query params", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode([]MediaItem{
			{ID: "series-100", Name: "Breaking Bad", Type: "Series"},
			{ID: "ep-101", Name: "Pilot", Type: "Episode"},
		})
	})

	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(w, r) {
			return
		}
		if r.URL.Query().Get("ParentId") != "" && r.URL.Query().Get("Limit") == "1" {
			total := 42
			if r.URL.Query().Get("ParentId") == "lib-2" {
				total = 7
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items":            []MediaItem{},
				"TotalRecordCount": total,
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []MediaItem{
				{ID: "mv-200", Name: "Interstellar", Type: "Movie"},
			},
		})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient(srv.URL, apiKey, 5*time.Second)
	ctx := context.Background()

	if err := client.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	info, err := client.GetSystemInfo(ctx)
	if err != nil || info.ServerName != "Home-Emby" || info.Version != "4.8.10.0" {
		t.Fatalf("GetSystemInfo: %+v, err=%v", info, err)
	}

	counts, err := client.GetItemCounts(ctx)
	if err != nil || counts.MovieCount != 1200 || counts.SeriesCount != 340 {
		t.Fatalf("GetItemCounts: %+v, err=%v", counts, err)
	}

	folders, err := client.GetVirtualFolders(ctx)
	if err != nil || len(folders) != 2 || folders[0].Name != "Movies" {
		t.Fatalf("GetVirtualFolders: %+v, err=%v", folders, err)
	}

	folderTotal, err := client.GetLibraryFolderTotal(ctx, "lib-1")
	if err != nil || folderTotal != 42 {
		t.Fatalf("GetLibraryFolderTotal lib-1: got %d, want 42 (err=%v)", folderTotal, err)
	}
	folderTotal, err = client.GetLibraryFolderTotal(ctx, "lib-2")
	if err != nil || folderTotal != 7 {
		t.Fatalf("GetLibraryFolderTotal lib-2: got %d, want 7 (err=%v)", folderTotal, err)
	}

	users, err := client.GetUsers(ctx)
	if err != nil || len(users) != 2 || !users[0].Policy.IsAdministrator {
		t.Fatalf("GetUsers: %+v, err=%v", users, err)
	}

	u2, err := client.GetUserByID(ctx, "u-2")
	if err != nil || u2.Name != "bob" {
		t.Fatalf("GetUserByID: %+v, err=%v", u2, err)
	}

	sessions, err := client.GetActiveSessions(ctx)
	if err != nil || len(sessions) != 1 || sessions[0].Client != "Infuse" {
		t.Fatalf("GetActiveSessions: %+v, err=%v", sessions, err)
	}

	latestForUser, err := client.GetLatestItems(ctx, "u-1", "lib-2", 5)
	if err != nil || len(latestForUser) != 2 || latestForUser[0].ID != "series-100" {
		t.Fatalf("GetLatestItems(user): %+v, err=%v", latestForUser, err)
	}

	latestAll, err := client.GetLatestItems(ctx, "", "", 10)
	if err != nil || len(latestAll) != 1 || latestAll[0].ID != "mv-200" {
		t.Fatalf("GetLatestItems(all): %+v, err=%v", latestAll, err)
	}
}

func TestAuthenticateByNameDoesNotLeakSecrets(t *testing.T) {
	const (
		secretPass  = "SuperSecretPass!@#42"
		returnToken = "emby-access-token-very-secret-xyz"
	)

	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf, Format: "json", Level: "debug"})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Users/AuthenticateByName" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Emby-Token") != "" {
			http.Error(w, "AuthenticateByName must not send admin X-Emby-Token", http.StatusBadRequest)
			return
		}
		if !strings.Contains(r.Header.Get("X-Emby-Authorization"), "MediaBrowser") {
			http.Error(w, "missing X-Emby-Authorization", http.StatusBadRequest)
			return
		}
		var body struct {
			Username string `json:"Username"`
			Pw       string `json:"Pw"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Username == "alice" && body.Pw == secretPass {
			_ = json.NewEncoder(w).Encode(AuthResult{
				User:        User{ID: "u-alice", Name: "alice", Policy: UserPolicy{IsAdministrator: true}},
				AccessToken: returnToken,
				ServerID:    "srv-1",
			})
			return
		}
		http.Error(w, "invalid password="+body.Pw+" token="+returnToken, http.StatusUnauthorized)
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL: srv.URL,
		APIKey:  "admin-api-key",
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	res, err := client.AuthenticateByName(context.Background(), "alice", secretPass)
	if err != nil {
		t.Fatalf("AuthenticateByName success case failed: %v", err)
	}
	if res.User.ID != "u-alice" || res.AccessToken != returnToken {
		t.Fatalf("unexpected auth result: %+v", res)
	}

	_, err = client.AuthenticateByName(context.Background(), "alice", secretPass+"-wrong")
	if err == nil {
		t.Fatal("expected authentication error for wrong password")
	}
	if strings.Contains(err.Error(), secretPass) || strings.Contains(err.Error(), returnToken) {
		t.Fatalf("error leaked secret: %s", err.Error())
	}
	if strings.Contains(logBuf.String(), secretPass) || strings.Contains(logBuf.String(), returnToken) {
		t.Fatalf("logs leaked secret: %s", logBuf.String())
	}
}

func TestGetPlaybackInfoContainerSkipAnd500FailureCache(t *testing.T) {
	var nowMu sync.Mutex
	curTime := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		curTime = curTime.Add(d)
		nowMu.Unlock()
	}

	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{
		Writer:          &logBuf,
		Format:          "json",
		Level:           "debug",
		RateLimitWindow: 60 * time.Second,
		RateLimitBurst:  2,
		NowFunc:         nowFn,
	})

	var playbackCalls atomic.Int32
	var return500 atomic.Bool
	return500.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/u-1/Items/Latest":
			_ = json.NewEncoder(w).Encode([]MediaItem{
				{ID: "series-99", Name: "The Wire", Type: "Series"},
				{ID: "season-99", Name: "Season 1", Type: "Season"},
			})
		case "/Items/bad-item/PlaybackInfo":
			playbackCalls.Add(1)
			if return500.Load() {
				http.Error(w, "NullReferenceException api_key=should-redact", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(PlaybackInfoResponse{
				PlaySessionID: "ps-ok",
				MediaSources:  []MediaSource{{ID: "ms-1", Container: "mkv"}},
			})
		default:
			playbackCalls.Add(1)
			http.Error(w, "should not be called for container items", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL:              srv.URL,
		APIKey:               "secret-key-abc",
		Logger:               logger,
		PlaybackFailCacheTTL: 5 * time.Minute,
		NowFunc:              nowFn,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	ctx := context.Background()

	// 1. Explicit container type via WithItemType and GetPlaybackInfoWithType must skip upstream.
	resp, err := client.GetPlaybackInfo(WithItemType(ctx, "Series"), "any-series", "u-1")
	if err != nil || !resp.Skipped {
		t.Fatalf("expected Series skip, got resp=%+v err=%v", resp, err)
	}
	resp, err = client.GetPlaybackInfoWithType(ctx, "any-season", "u-1", "Season")
	if err != nil || !resp.Skipped {
		t.Fatalf("expected Season skip, got resp=%+v err=%v", resp, err)
	}

	// 2. GetLatestItems caches item types, so subsequent GetPlaybackInfo skips Series/Season automatically.
	if _, err := client.GetLatestItems(ctx, "u-1", "", 5); err != nil {
		t.Fatalf("GetLatestItems: %v", err)
	}
	resp, err = client.GetPlaybackInfo(ctx, "series-99", "u-1")
	if err != nil || !resp.Skipped {
		t.Fatalf("expected learned Series skip, got resp=%+v err=%v", resp, err)
	}
	resp, err = client.GetPlaybackInfo(ctx, "season-99", "u-1")
	if err != nil || !resp.Skipped {
		t.Fatalf("expected learned Season skip, got resp=%+v err=%v", resp, err)
	}
	if playbackCalls.Load() != 0 {
		t.Fatalf("expected 0 upstream calls for container items, got %d", playbackCalls.Load())
	}

	// 3. Upstream 500 should be cached for 5 minutes.
	_, err = client.GetPlaybackInfo(ctx, "bad-item", "u-1")
	if err == nil {
		t.Fatal("expected error on 500")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 500 {
		t.Fatalf("expected APIError 500, got %v", err)
	}
	if playbackCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream call, got %d", playbackCalls.Load())
	}

	// Repeated calls within 5 minutes hit failure cache without hitting Emby.
	for i := 0; i < 10; i++ {
		_, cerr := client.GetPlaybackInfo(ctx, "bad-item", "u-1")
		if !errors.Is(cerr, ErrPlaybackInfoCached) {
			t.Fatalf("expected ErrPlaybackInfoCached on call %d, got %v", i, cerr)
		}
	}
	if playbackCalls.Load() != 1 {
		t.Fatalf("failure cache bypassed! upstream calls = %d", playbackCalls.Load())
	}

	// Advance 5m1s: cache expires and Emby recovers.
	advance(5*time.Minute + time.Second)
	return500.Store(false)

	okResp, err := client.GetPlaybackInfo(ctx, "bad-item", "u-1")
	if err != nil || okResp.PlaySessionID != "ps-ok" {
		t.Fatalf("expected recovered PlaybackInfo after TTL expiry, got resp=%+v err=%v", okResp, err)
	}
	if playbackCalls.Load() != 2 {
		t.Fatalf("expected 2 total upstream calls after TTL expiry, got %d", playbackCalls.Load())
	}

	// Verify logs never leak api_key.
	if strings.Contains(logBuf.String(), "secret-key-abc") || strings.Contains(logBuf.String(), "should-redact") {
		t.Fatalf("logs leaked sensitive values: %s", logBuf.String())
	}
}

func TestGetPlaybackInfoRateLimitedLogsAndConcurrentRace(t *testing.T) {
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	safeWriter := &syncWriter{mu: &logMu, buf: &logBuf}

	logger := logx.New(logx.Options{
		Writer:          safeWriter,
		Format:          "json",
		Level:           "error",
		RateLimitWindow: 60 * time.Second,
		RateLimitBurst:  2,
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL:              srv.URL,
		APIKey:               "k1",
		Logger:               logger,
		PlaybackFailCacheTTL: time.Nanosecond, // force cache miss so rate limiter gets exercised
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = client.GetPlaybackInfo(context.Background(), "flood-item", "u-1")
		}()
	}
	wg.Wait()

	logMu.Lock()
	lines := strings.Split(strings.TrimSpace(logBuf.String()), "\n")
	logMu.Unlock()
	if len(lines) > 2 {
		t.Fatalf("expected ErrorRateLimited to cap log lines at burst=2, got %d lines", len(lines))
	}
}

func TestContextCancellationNotCachedAndProxyValidation(t *testing.T) {
	if _, err := NewClientWithOptions(Options{BaseURL: "http://emby:8096", APIKey: "k", ProxyURL: "://bad"}); err == nil {
		t.Fatal("expected invalid proxy url error")
	}

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(PlaybackInfoResponse{PlaySessionID: "ok"})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "k", 5*time.Second)

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.GetPlaybackInfo(canceledCtx, "ep-1", "u-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Next call with live context must succeed and not be blocked by failure cache.
	resp, err := client.GetPlaybackInfo(context.Background(), "ep-1", "u-1")
	if err != nil || resp.PlaySessionID != "ok" {
		t.Fatalf("expected live call to succeed after canceled call, got resp=%+v err=%v", resp, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 upstream call, got %d", calls.Load())
	}
}

type syncWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func TestAuthenticateByNameClientBlockedAndUserAgent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); !strings.HasPrefix(ua, "MediaHub-Go/") {
			t.Errorf("User-Agent = %q, want MediaHub-Go/<version>", ua)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"CLIENT_BLOCKED","message":"client blocked"}}`))
	}))
	defer srv.Close()
	client, err := NewClientWithOptions(Options{BaseURL: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	_, err = client.AuthenticateByName(context.Background(), "alice", "pw")
	if !errors.Is(err, ErrClientBlocked) {
		t.Fatalf("expected ErrClientBlocked, got %v", err)
	}
}
