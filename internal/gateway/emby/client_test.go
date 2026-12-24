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
		adminAPIKey = "admin-api-key-super-secret"
	)

	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf, Format: "json", Level: "debug"})

	var (
		mu          sync.Mutex
		logoutCount int
		logoutToken string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Users/AuthenticateByName" && r.Method == http.MethodPost:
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
		case r.URL.Path == "/Sessions/Logout" && r.Method == http.MethodPost:
			mu.Lock()
			logoutCount++
			logoutToken = r.Header.Get("X-Emby-Token")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL: srv.URL,
		APIKey:  adminAPIKey,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	res, err := client.AuthenticateByName(context.Background(), "alice", secretPass)
	if err != nil {
		t.Fatalf("AuthenticateByName success case failed: %v", err)
	}
	if res.User.ID != "u-alice" {
		t.Fatalf("unexpected auth result user: %+v", res)
	}
	if res.AccessToken != "" {
		t.Fatalf("AuthenticateByName must clear revoked AccessToken, got non-empty token")
	}
	mu.Lock()
	gotLogoutCount, gotLogoutToken := logoutCount, logoutToken
	mu.Unlock()
	if gotLogoutCount != 1 || gotLogoutToken != returnToken {
		t.Fatalf("expected 1 POST /Sessions/Logout with issued token, got count=%d matched=%v", gotLogoutCount, gotLogoutToken == returnToken)
	}

	_, err = client.AuthenticateByName(context.Background(), "alice", secretPass+"-wrong")
	if err == nil {
		t.Fatal("expected authentication error for wrong password")
	}
	if strings.Contains(err.Error(), secretPass) || strings.Contains(err.Error(), returnToken) || strings.Contains(err.Error(), adminAPIKey) {
		t.Fatalf("error leaked secret: %s", err.Error())
	}
	if strings.Contains(logBuf.String(), secretPass) || strings.Contains(logBuf.String(), returnToken) || strings.Contains(logBuf.String(), adminAPIKey) {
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

func TestAuthenticateByNameLogsOutAndDeletesOnlyEphemeralDevice(t *testing.T) {
	const (
		userID      = "user-uuid-alice"
		issuedToken = "ephemeral-user-token-987654"
		adminKey    = "fbz-admin-key-123456"
	)

	var (
		mu            sync.Mutex
		calls         []string
		deletedDevIDs []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		mu.Unlock()

		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Users/AuthenticateByName":
			_ = json.NewEncoder(w).Encode(AuthResult{
				User:        User{ID: userID, Name: "alice"},
				AccessToken: issuedToken,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/emby/Sessions/Logout":
			if r.Header.Get("X-Emby-Token") != issuedToken {
				t.Errorf("logout X-Emby-Token mismatch: got %q", r.Header.Get("X-Emby-Token"))
			}
			if !strings.Contains(r.Header.Get("Authorization"), `Token="`+issuedToken+`"`) {
				t.Errorf("logout Authorization missing Token param: %q", r.Header.Get("Authorization"))
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/hosting/users/"+userID+"/devices":
			if r.Header.Get("X-Emby-Token") != adminKey {
				t.Errorf("hosting devices list must use admin key")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{"id": "dev-real-senplayer", "deviceId": "senplayer-ios-001", "deviceName": "iPhone", "clientName": "SenPlayer"},
					{"id": "dev-ephemeral-uuid", "deviceId": "mediahub-go-server", "deviceName": "MediaHub-Server", "clientName": "MediaHub-Go"},
					{"id": "dev-real-hills", "deviceId": "hills-win-002", "deviceName": "PC", "clientName": "Hills Windows"},
				},
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/admin/hosting/users/"+userID+"/devices/"):
			if r.Header.Get("X-Emby-Token") != adminKey {
				t.Errorf("hosting device delete must use admin key")
			}
			devID := strings.TrimPrefix(r.URL.Path, "/api/admin/hosting/users/"+userID+"/devices/")
			mu.Lock()
			deletedDevIDs = append(deletedDevIDs, devID)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "sessionsRevoked": 0})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL: srv.URL + "/emby",
		APIKey:  adminKey,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	res, err := client.AuthenticateByName(context.Background(), "alice", "correct-pw")
	if err != nil {
		t.Fatalf("AuthenticateByName failed: %v", err)
	}
	if res.User.ID != userID || res.AccessToken != "" {
		t.Fatalf("unexpected auth result: id=%q tokenEmpty=%v", res.User.ID, res.AccessToken == "")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(deletedDevIDs) != 1 || deletedDevIDs[0] != "dev-ephemeral-uuid" {
		t.Fatalf("expected ONLY ephemeral device deleted, got: %v", deletedDevIDs)
	}
	wantOrder := []string{
		"POST /emby/Users/AuthenticateByName",
		"POST /emby/Sessions/Logout",
		"GET /api/admin/hosting/users/" + userID + "/devices",
		"DELETE /api/admin/hosting/users/" + userID + "/devices/dev-ephemeral-uuid",
	}
	if len(calls) != len(wantOrder) {
		t.Fatalf("unexpected call sequence: got %v want %v", calls, wantOrder)
	}
	for i := range wantOrder {
		if calls[i] != wantOrder[i] {
			t.Fatalf("call[%d] = %q, want %q (all=%v)", i, calls[i], wantOrder[i], calls)
		}
	}
}

func TestAuthenticateByNameCleanupFailureDoesNotFailLoginOrLeakToken(t *testing.T) {
	const (
		secretPass  = "MySecretPassword#99"
		issuedToken = "secret-session-tok-abc123"
		adminKey    = "secret-admin-key-xyz789"
	)

	var logBuf bytes.Buffer
	logger := logx.New(logx.Options{Writer: &logBuf, Format: "json", Level: "debug"})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/AuthenticateByName":
			_ = json.NewEncoder(w).Encode(AuthResult{
				User:        User{ID: "u-bob", Name: "bob"},
				AccessToken: issuedToken,
			})
		case "/Sessions/Logout":
			http.Error(w, "upstream failure echoing "+issuedToken+" and "+secretPass, http.StatusInternalServerError)
		default:
			http.Error(w, "hosting failure echoing "+adminKey, http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{
		BaseURL: srv.URL,
		APIKey:  adminKey,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	// Best-effort cleanup failure must never fail AuthenticateByName.
	res, err := client.AuthenticateByName(context.Background(), "bob", secretPass)
	if err != nil {
		t.Fatalf("AuthenticateByName should succeed even when logout/cleanup fails: %v", err)
	}
	if res.User.ID != "u-bob" || res.AccessToken != "" {
		t.Fatalf("unexpected result: %+v", res)
	}

	// Direct LogoutSession and CleanupEphemeralSession errors must never leak secrets.
	logoutErr := client.LogoutSession(context.Background(), issuedToken)
	if logoutErr == nil {
		t.Fatal("expected LogoutSession to report 500 error")
	}
	if strings.Contains(logoutErr.Error(), issuedToken) || strings.Contains(logoutErr.Error(), secretPass) || strings.Contains(logoutErr.Error(), adminKey) {
		t.Fatalf("LogoutSession error leaked secret: %s", logoutErr.Error())
	}

	cleanupErr := client.CleanupEphemeralSession(context.Background(), "u-bob", issuedToken)
	if cleanupErr == nil {
		t.Fatal("expected CleanupEphemeralSession to report error on 500")
	}
	if strings.Contains(cleanupErr.Error(), issuedToken) || strings.Contains(cleanupErr.Error(), secretPass) || strings.Contains(cleanupErr.Error(), adminKey) {
		t.Fatalf("CleanupEphemeralSession error leaked secret: %s", cleanupErr.Error())
	}
	if strings.Contains(logBuf.String(), issuedToken) || strings.Contains(logBuf.String(), secretPass) || strings.Contains(logBuf.String(), adminKey) {
		t.Fatalf("logs leaked secret: %s", logBuf.String())
	}
}

func TestAuthenticateSessionKeepsTokenUntilExplicitCleanup(t *testing.T) {
	const (
		userID      = "u-carol"
		issuedToken = "live-session-tok-for-pw-change"
		adminKey    = "admin-k"
	)

	var (
		mu           sync.Mutex
		logoutCalled bool
		deviceDel    bool
		pwChanged    bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/Users/AuthenticateByName":
			_ = json.NewEncoder(w).Encode(AuthResult{
				User:        User{ID: userID, Name: "carol"},
				AccessToken: issuedToken,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/Users/"+userID+"/Password":
			if logoutCalled {
				http.Error(w, "token already revoked before password change!", http.StatusUnauthorized)
				return
			}
			if r.Header.Get("X-Emby-Token") != issuedToken {
				http.Error(w, "wrong token", http.StatusUnauthorized)
				return
			}
			pwChanged = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/Sessions/Logout":
			if r.Header.Get("X-Emby-Token") == issuedToken {
				logoutCalled = true
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/hosting/users/"+userID+"/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"devices": []map[string]any{
					{"id": "ephem-1", "deviceId": "mediahub-go-server"},
				},
			})
		case r.Method == http.MethodDelete && r.URL.Path == "/api/admin/hosting/users/"+userID+"/devices/ephem-1":
			deviceDel = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client, err := NewClientWithOptions(Options{BaseURL: srv.URL, APIKey: adminKey})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	res, err := client.AuthenticateSession(context.Background(), "carol", "old-pw")
	if err != nil {
		t.Fatalf("AuthenticateSession: %v", err)
	}
	if res.AccessToken != issuedToken {
		t.Fatalf("AuthenticateSession must return live AccessToken")
	}
	if err := client.SetUserPasswordWithToken(context.Background(), userID, "old-pw", "new-pw-123", res.AccessToken); err != nil {
		t.Fatalf("SetUserPasswordWithToken: %v", err)
	}
	if err := client.CleanupEphemeralSession(context.Background(), userID, res.AccessToken); err != nil {
		t.Fatalf("CleanupEphemeralSession: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !pwChanged || !logoutCalled || !deviceDel {
		t.Fatalf("expected pwChanged=%v logoutCalled=%v deviceDel=%v all true", pwChanged, logoutCalled, deviceDel)
	}
}

func TestQueryItemsPaginatedMultiPageAndTotalRecordCount(t *testing.T) {
	// Case 1: 12 items with Limit=5 => 3 pages (5, 5, 2), stops on final partial page.
	// Case 2: 10 items with Limit=5 => 2 pages (5, 5), stops on TotalRecordCount==10 without a 3rd request.
	for _, tc := range []struct {
		name      string
		total     int
		limit     int
		wantPages int
		wantStart []string
	}{
		{name: "partial_final_page", total: 12, limit: 5, wantPages: 3, wantStart: []string{"", "5", "10"}},
		{name: "exact_multiple_stops_on_total", total: 10, limit: 5, wantPages: 2, wantStart: []string{"", "5"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu     sync.Mutex
				starts []string
				limits []string
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/Items" {
					http.NotFound(w, r)
					return
				}
				q := r.URL.Query()
				if q.Get("Recursive") != "true" ||
					q.Get("IncludeItemTypes") != "Movie,Episode" ||
					q.Get("ParentId") != "lib-eu" ||
					q.Get("Fields") != "Path,MediaSources" ||
					q.Get("EnableTotalRecordCount") != "true" {
					http.Error(w, "missing expected query params: "+r.URL.RawQuery, http.StatusBadRequest)
					return
				}
				start := 0
				if raw := q.Get("StartIndex"); raw != "" {
					for _, ch := range raw {
						start = start*10 + int(ch-'0')
					}
				}
				lim := tc.limit
				if raw := q.Get("Limit"); raw != "" {
					lim = 0
					for _, ch := range raw {
						lim = lim*10 + int(ch-'0')
					}
				}
				mu.Lock()
				starts = append(starts, q.Get("StartIndex"))
				limits = append(limits, q.Get("Limit"))
				mu.Unlock()

				end := start + lim
				if end > tc.total {
					end = tc.total
				}
				items := make([]MediaItem, 0, max(0, end-start))
				for i := start; i < end; i++ {
					items = append(items, MediaItem{
						ID:   "item-" + string(rune('a'+i)),
						Name: "Item",
						Type: "Episode",
					})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"Items":            items,
					"TotalRecordCount": tc.total,
					"StartIndex":       start,
				})
			}))
			defer srv.Close()

			client := NewClient(srv.URL, "test-key", 5*time.Second)
			got, err := client.QueryItemsPaginated(context.Background(), ItemQueryOptions{
				ParentID:     "lib-eu",
				IncludeTypes: []string{"Movie", "Episode"},
				Fields:       "Path,MediaSources",
				Recursive:    true,
				Limit:        tc.limit,
			})
			if err != nil {
				t.Fatalf("QueryItemsPaginated: %v", err)
			}
			if len(got) != tc.total {
				t.Fatalf("got %d items, want %d", len(got), tc.total)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(starts) != tc.wantPages {
				t.Fatalf("got %d requests (starts=%v), want %d", len(starts), starts, tc.wantPages)
			}
			for i, want := range tc.wantStart {
				if starts[i] != want {
					t.Fatalf("request[%d] StartIndex=%q, want %q", i, starts[i], want)
				}
			}
		})
	}
}

func TestForEachItemPageEmptyPageAndSafetyGuard(t *testing.T) {
	t.Run("empty_page_terminates_cleanly", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items":            []MediaItem{},
				"TotalRecordCount": 0,
			})
		}))
		defer srv.Close()

		client := NewClient(srv.URL, "test-key", 5*time.Second)
		got, err := client.QueryItemsPaginated(context.Background(), ItemQueryOptions{Limit: 50})
		if err != nil {
			t.Fatalf("QueryItemsPaginated: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("expected 0 items, got %d", len(got))
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 request, got %d", calls.Load())
		}
	})

	t.Run("malformed_infinite_server_hits_safety_guard", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			// Malformed server: ignores StartIndex and always returns a full page
			// with TotalRecordCount=999999.
			items := []MediaItem{
				{ID: "x-1", Type: "Movie"},
				{ID: "x-2", Type: "Movie"},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items":            items,
				"TotalRecordCount": 999999,
			})
		}))
		defer srv.Close()

		client := NewClient(srv.URL, "test-key", 5*time.Second)
		err := client.forEachItemPageWithMaxPages(context.Background(), ItemQueryOptions{Limit: 2}, 4, func(*ItemQueryPage) error {
			return nil
		})
		if err == nil {
			t.Fatal("expected safety limit error for malformed infinite server")
		}
		if !strings.Contains(err.Error(), "safety limit") {
			t.Fatalf("unexpected error: %v", err)
		}
		if calls.Load() != 4 {
			t.Fatalf("expected exactly 4 calls before guard tripped, got %d", calls.Load())
		}
	})
}

func TestQueryItemsSingleOversizedResponseRejectedByBodyCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// Emit slightly more than defaultMaxResponseBodyBytes (16 MiB).
		_, _ = w.Write([]byte(`{"Items":[{"Id":"big","Name":"`))
		chunk := bytes.Repeat([]byte("A"), 64*1024)
		written := 0
		for written <= defaultMaxResponseBodyBytes {
			n, _ := w.Write(chunk)
			written += n
		}
		_, _ = w.Write([]byte(`"}]}`))
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-key", 5*time.Second)
	_, err := client.QueryItems(context.Background(), ItemQueryOptions{Limit: 100})
	if !errors.Is(err, ErrResponseBodyTooLarge) {
		t.Fatalf("expected ErrResponseBodyTooLarge, got %v", err)
	}
}

func TestForEachItemPageAdaptiveHalvingOnBodyTooLarge(t *testing.T) {
	const total = 120
	var (
		mu       sync.Mutex
		reqPairs []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		start := 0
		if raw := q.Get("StartIndex"); raw != "" {
			for _, ch := range raw {
				start = start*10 + int(ch-'0')
			}
		}
		lim := 0
		if raw := q.Get("Limit"); raw != "" {
			for _, ch := range raw {
				lim = lim*10 + int(ch-'0')
			}
		}
		mu.Lock()
		reqPairs = append(reqPairs, q.Get("StartIndex")+"/"+q.Get("Limit"))
		mu.Unlock()

		// Simulate a dense slice at StartIndex>=50 where Limit>50 blows the 16 MiB cap.
		if start >= 50 && lim > 50 {
			chunk := bytes.Repeat([]byte("B"), 64*1024)
			for written := 0; written <= defaultMaxResponseBodyBytes; written += len(chunk) {
				_, _ = w.Write(chunk)
			}
			return
		}
		end := start + lim
		if end > total {
			end = total
		}
		items := make([]MediaItem, 0, max(0, end-start))
		for i := start; i < end; i++ {
			items = append(items, MediaItem{ID: "ep-" + string(rune('0'+i/100)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10)), Type: "Episode"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items":            items,
			"TotalRecordCount": total,
		})
	}))
	defer srv.Close()

	client := NewClient(srv.URL, "test-key", 5*time.Second)
	got, err := client.QueryItemsPaginated(context.Background(), ItemQueryOptions{
		ParentID:     "lib-eu",
		IncludeTypes: []string{"Episode"},
		Recursive:    true,
		Limit:        100,
	})
	if err != nil {
		t.Fatalf("QueryItemsPaginated with adaptive halving failed: %v", err)
	}
	if len(got) != total {
		t.Fatalf("expected %d items, got %d", total, len(got))
	}
	seen := make(map[string]bool, len(got))
	for _, it := range got {
		if seen[it.ID] {
			t.Fatalf("duplicate item %q after adaptive halving", it.ID)
		}
		seen[it.ID] = true
	}
	// Expected request sequence:
	// ""/100 -> 100 items (0..99)
	// "100"/100 -> >16MiB error -> halve to 50
	// "100"/50 -> 20 items (100..119) -> done!
	mu.Lock()
	defer mu.Unlock()
	want := []string{"/100", "100/100", "100/50"}
	if len(reqPairs) != len(want) {
		t.Fatalf("request sequence = %v, want %v", reqPairs, want)
	}
	for i := range want {
		if reqPairs[i] != want[i] {
			t.Fatalf("request[%d] = %q, want %q (all=%v)", i, reqPairs[i], want[i], reqPairs)
		}
	}
}

func TestBuildItemQueryValuesPopulatesParentIDFromSeriesID(t *testing.T) {
	q := buildItemQueryValues(ItemQueryOptions{
		SeriesID:     "series-fbz-1",
		IncludeTypes: []string{"Episode"},
		Recursive:    true,
	})
	if got := q.Get("SeriesId"); got != "series-fbz-1" {
		t.Fatalf("SeriesId = %q, want series-fbz-1", got)
	}
	if got := q.Get("ParentId"); got != "series-fbz-1" {
		t.Fatalf("ParentId = %q, want series-fbz-1 (FBZ ignores SeriesId without ParentId)", got)
	}

	// Explicit ParentID must not be overwritten by SeriesID.
	q2 := buildItemQueryValues(ItemQueryOptions{
		ParentID: "season-1",
		SeriesID: "series-fbz-1",
	})
	if got := q2.Get("ParentId"); got != "season-1" {
		t.Fatalf("explicit ParentId = %q, want season-1", got)
	}
}
