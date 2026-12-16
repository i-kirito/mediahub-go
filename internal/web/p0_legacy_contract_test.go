package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/playback"
	"mediahub-go/migrations"
)

func TestPhase1P0LegacyContractCompatibility(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Mock Emby server returning sessions with ticks, counts, users, and AuthenticateByName.
	embyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/System/Ping":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"Emby Server"`))
		case "/Items/Counts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MovieCount":   120,
				"SeriesCount":  30,
				"EpisodeCount": 640,
				"ItemCount":    790,
			})
		case "/Library/VirtualFolders":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Name": "Movies", "ItemId": "lib-1", "CollectionType": "movies"},
				{"Name": "TV Shows", "ItemId": "lib-2", "CollectionType": "tvshows"},
			})
		case "/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "u1", "Name": "Alice"},
				{"Id": "u2", "Name": "Bob"},
			})
		case "/Users/AuthenticateByName":
			var body struct {
				Username string `json:"Username"`
				Pw       string `json:"Pw"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Username == "embyuser" && body.Pw == "emby-secret" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"User": map[string]any{
						"Id":   "emby-u1",
						"Name": "embyuser",
						"Policy": map[string]any{
							"IsAdministrator": false,
							"IsDisabled":      false,
						},
					},
					"AccessToken": "fake-emby-tok",
					"ServerId":    "srv-1",
				})
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		case "/Sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"Id":         "sess-live-1",
					"UserId":     "u1",
					"UserName":   "Alice",
					"Client":     "Infuse",
					"DeviceName": "Apple TV",
					"NowPlayingItem": map[string]any{
						"Id":                 "ep-101",
						"Name":               "Pilot",
						"SeriesName":         "Severance",
						"SeriesId":           "ser-1",
						"PrimaryImageItemId": "ser-1",
						"Type":               "Episode",
						"RunTimeTicks":       36000000000,
					},
					"PlayState": map[string]any{
						"PositionTicks": 18000000000,
						"IsPaused":      false,
						"PlayMethod":    "DirectPlay",
					},
				},
			})
		case "/Items":
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer embyServer.Close()

	playbackSrc := filepath.Join(tmp, "playback_reporting.db")
	playbackSnap := filepath.Join(tmp, "data", "playback-reporting.snapshot.db")
	createTestPlaybackDB(t, playbackSrc)

	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})
	cfg, err := config.LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "MH_CONFIG_DIR":
			return filepath.Join(tmp, "config"), true
		case "EMBY_HOST":
			return embyServer.URL, true
		case "EMBY_API_KEY":
			return "test-emby-key", true
		case "LOCAL_AUTH_ENABLED":
			return "true", true
		case "LOCAL_ADMIN_USERNAME":
			return "admin", true
		case "LOCAL_ADMIN_PASSWORD":
			return "AdminSecret#2026", true
		case "JWT_SECRET":
			return "0123456789abcdef0123456789abcdef", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("config.LoadWithLookup: %v", err)
	}

	dbMgr, err := db.Open(ctx, db.Options{
		DataDir:             cfg.DataDir,
		MediaHubDBPath:      cfg.MediaHubDBPath(),
		TelemetryDBPath:     cfg.TelemetryDBPath(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbMgr.Close()

	syncer := playback.NewSnapshotSyncer(playback.SyncerConfig{
		SourcePath:   playbackSrc,
		SnapshotPath: playbackSnap,
		Interval:     time.Minute,
		Logger:       logger,
	})
	if res, err := syncer.SyncOnce(ctx); err != nil || !res.Synced {
		t.Fatalf("SyncOnce: %+v err=%v", res, err)
	}
	pbReader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: playbackSnap})
	defer pbReader.Close()

	embyClient, err := emby.NewClientWithOptions(emby.Options{
		BaseURL: cfg.EmbyHost,
		APIKey:  cfg.EmbyAPIKey,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("emby client: %v", err)
	}

	localAuth := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 dbMgr.MediaHub,
		Emby:               embyClient,
		JWTSecret:          cfg.JWTSecret,
		LocalAuthEnabled:   &localAuth,
		LocalAdminUsername: cfg.LocalAdminUsername,
		LocalAdminPassword: cfg.LocalAdminPassword,
		Logger:             logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	analyticsSvc := analytics.NewService(
		analytics.WithEmbyProvider(NewEmbyAnalyticsAdapter(embyClient)),
		analytics.WithPlaybackReader(NewPlaybackAnalyticsAdapter(pbReader)),
		analytics.WithLayoutStore(analytics.NewSQLiteLayoutStore(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer)),
		analytics.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		analytics.WithPrincipalResolver(func(r *http.Request) (string, bool) {
			if p, ok := auth.PrincipalFromContext(r.Context()); ok && p != nil {
				return p.UserID, p.IsAdmin()
			}
			return "", false
		}),
	)

	notifySvc := notify.NewEngine(notify.Config{DryRun: true}, notify.Dependencies{
		Telemetry: dbMgr.Telemetry,
		MediaHub:  dbMgr.MediaHub,
		Logger:    logger,
	})
	defer notifySvc.Close(ctx)

	communitySvc := community.NewService(
		community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		community.WithLogger(logger),
	)
	if err := communitySvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("community.EnsureSchema: %v", err)
	}

	tplEngine := NewTemplateEngine(TemplateEngineOptions{
		EmbyHost:   cfg.EmbyHost,
		AppVersion: "2.0.0",
	})

	deps := Dependencies{
		Config:    cfg,
		DB:        dbMgr,
		Logger:    logger,
		Auth:      authSvc,
		Analytics: analyticsSvc,
		Notify:    notifySvc,
		Community: communitySvc,
		Templates: tplEngine,
		Emby:      embyClient,
	}

	mainHandler := NewMainHandler(deps)
	portalHandler := NewPortalHandler(deps)

	// 1. Unauthenticated GET / redirects 307 -> /login; GET /dashboard -> 307 /; GET /login -> 200.
	rec := httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/login" {
		t.Fatalf("expected 307 -> /login on unauthenticated GET /, got %d location=%q", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/" {
		t.Fatalf("expected 307 -> / on GET /dashboard, got %d location=%q", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on GET /login, got %d", rec.Code)
	}

	// 2. /sw.js and /api/wallpaper on BOTH Main and Portal.
	for name, h := range map[string]http.Handler{"main": mainHandler, "portal": portalHandler} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sw.js", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "application/javascript") || !strings.Contains(rec.Body.String(), "RESET_VERSION") {
			t.Fatalf("%s GET /sw.js failed: code=%d ct=%q body=%q", name, rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
		}

		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/wallpaper", nil))
		var wp struct {
			Status string `json:"status"`
			URL    string `json:"url"`
			Title  string `json:"title"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &wp) != nil || wp.Status != "success" || !strings.HasPrefix(wp.URL, "https://") {
			t.Fatalf("%s GET /api/wallpaper unexpected: code=%d body=%s", name, rec.Code, rec.Body.String())
		}

		// 3. GET /api/auth/settings returns legacy nested data envelope.
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/settings", nil))
		var stResp struct {
			Status string `json:"status"`
			Data   struct {
				EnableLocalAuth bool `json:"enable_local_auth"`
				DisableEmbyAuth bool `json:"disable_emby_auth"`
				LocalUsersCount int  `json:"local_users_count"`
				HasLocalAdmin   bool `json:"has_local_admin"`
				EmbyConfigured  bool `json:"emby_configured"`
			} `json:"data"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &stResp) != nil {
			t.Fatalf("%s GET /api/auth/settings failed: code=%d body=%s", name, rec.Code, rec.Body.String())
		}
		if stResp.Status != "success" || !stResp.Data.EnableLocalAuth || stResp.Data.DisableEmbyAuth || !stResp.Data.HasLocalAdmin || stResp.Data.LocalUsersCount < 1 || !stResp.Data.EmbyConfigured {
			t.Fatalf("%s GET /api/auth/settings mismatch: %+v", name, stResp)
		}
	}

	// 4. POST /api/login returns status:"success", sets session cookie, and unlocks GET / and /api/me.
	loginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/login",
		strings.NewReader(`{"username":"admin","password":"AdminSecret#2026","auth_type":"local","totp_code":""}`))
	loginReq.RemoteAddr = "127.0.0.1:50001"
	loginReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, loginReq)
	var loginResp struct {
		Status string `json:"status"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &loginResp) != nil || loginResp.Status != "success" {
		t.Fatalf("POST /api/login failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var adminCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			adminCookie = c
		}
	}
	if adminCookie == nil || adminCookie.Value == "" {
		t.Fatal("POST /api/login did not set session_id cookie")
	}

	// Authenticated GET / renders 200 instead of 307.
	rootReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10317/", nil)
	rootReq.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, rootReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on authenticated GET /, got %d", rec.Code)
	}

	// GET /api/me returns legacy nested data with auth_type:"local".
	meReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10317/api/me", nil)
	meReq.AddCookie(adminCookie)
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, meReq)
	var meResp struct {
		Status string `json:"status"`
		Data   struct {
			Name     string `json:"name"`
			AuthType string `json:"auth_type"`
			IsAdmin  bool   `json:"is_admin"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &meResp) != nil || meResp.Status != "success" || meResp.Data.AuthType != "local" || !meResp.Data.IsAdmin {
		t.Fatalf("GET /api/me mismatch: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Portal login flow (/api/requests/auth -> /api/requests/check -> /api/requests/logout) on :10308 Portal!
	pLogin := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10308/api/requests/auth",
		strings.NewReader(`{"username":"embyuser","password":"emby-secret"}`))
	pLogin.RemoteAddr = "127.0.0.1:50002"
	pLogin.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, pLogin)
	var pLoginResp struct {
		Status string `json:"status"`
		User   struct {
			ID   string `json:"Id"`
			Name string `json:"Name"`
		} `json:"user"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &pLoginResp) != nil || pLoginResp.Status != "success" || pLoginResp.User.ID != "emby-u1" {
		t.Fatalf("Portal POST /api/requests/auth failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var portalCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			portalCookie = c
		}
	}
	if portalCookie == nil {
		t.Fatal("Portal login did not set session cookie")
	}

	pCheck := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/api/requests/check", nil)
	pCheck.AddCookie(portalCookie)
	rec = httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, pCheck)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) || !strings.Contains(rec.Body.String(), `"Id":"emby-u1"`) {
		t.Fatalf("Portal GET /api/requests/check failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 6. Dashboard P0 endpoints: preload_status, init, layout (device=desktop), system/monitor, stats/live.
	doAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		var rBody *strings.Reader
		if body != "" {
			rBody = strings.NewReader(body)
		} else {
			rBody = strings.NewReader("")
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:10317"+path, rBody)
		req.AddCookie(adminCookie)
		req.Header.Set("Origin", "http://127.0.0.1:10317")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		mainHandler.ServeHTTP(rr, req)
		return rr
	}

	rec = doAdmin(http.MethodGet, "/api/dashboard/preload_status", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) || !strings.Contains(rec.Body.String(), `"cached":false`) {
		t.Fatalf("initial preload_status mismatch: code=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doAdmin(http.MethodGet, "/api/dashboard/init", "")
	var initResp struct {
		Status string `json:"status"`
		Data   struct {
			Dashboard struct {
				TotalPlays int `json:"total_plays"`
				Library    struct {
					Movie   int `json:"movie"`
					Series  int `json:"series"`
					Episode int `json:"episode"`
				} `json:"library"`
				LibraryStatus struct {
					State string `json:"state"`
				} `json:"library_status"`
			} `json:"dashboard"`
			Users     []map[string]any `json:"users"`
			Libraries []map[string]any `json:"libraries"`
			TopUsers  []map[string]any `json:"top_users"`
			Trend     map[string]int64 `json:"trend"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &initResp) != nil || initResp.Status != "success" {
		t.Fatalf("GET /api/dashboard/init failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if initResp.Data.Dashboard.Library.Movie != 120 || initResp.Data.Dashboard.Library.Series != 30 || initResp.Data.Dashboard.LibraryStatus.State != "ready" {
		t.Fatalf("dashboard/init library counts mismatch: %+v", initResp.Data.Dashboard)
	}
	if len(initResp.Data.Libraries) != 2 || len(initResp.Data.Users) != 2 || len(initResp.Data.TopUsers) == 0 || len(initResp.Data.Trend) == 0 {
		t.Fatalf("dashboard/init arrays incomplete: libs=%d users=%d top=%d trend=%d",
			len(initResp.Data.Libraries), len(initResp.Data.Users), len(initResp.Data.TopUsers), len(initResp.Data.Trend))
	}

	// After init, preload_status reports cached:true.
	rec = doAdmin(http.MethodGet, "/api/dashboard/preload_status", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cached":true`) {
		t.Fatalf("post-init preload_status mismatch: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// Legacy device layout POST & GET roundtrip.
	rec = doAdmin(http.MethodPost, "/api/dashboard/layout?device=desktop", `{"order":["widget-stats","widget-storage"],"sizes":{"widget-stats":"2x2"},"visible":{"widget-stats":true}}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("POST legacy layout failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodGet, "/api/dashboard/layout?device=desktop", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) || !strings.Contains(rec.Body.String(), `"widget-stats"`) {
		t.Fatalf("GET legacy layout failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// GET /api/system/monitor
	rec = doAdmin(http.MethodGet, "/api/system/monitor", "")
	var monResp struct {
		Status string `json:"status"`
		Data   struct {
			CPU    float64 `json:"cpu"`
			Memory float64 `json:"memory"`
			Disk   float64 `json:"disk"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &monResp) != nil || monResp.Status != "success" ||
		monResp.Data.CPU < 0 || monResp.Data.CPU > 100 || monResp.Data.Memory < 0 || monResp.Data.Memory > 100 || monResp.Data.Disk < 0 || monResp.Data.Disk > 100 {
		t.Fatalf("GET /api/system/monitor mismatch: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// GET /api/stats/live
	rec = doAdmin(http.MethodGet, "/api/stats/live", "")
	var liveResp struct {
		Status string `json:"status"`
		Data   []struct {
			UserName       string `json:"UserName"`
			NowPlayingItem struct {
				ID           string `json:"Id"`
				SeriesName   string `json:"SeriesName"`
				RunTimeTicks int64  `json:"RunTimeTicks"`
			} `json:"NowPlayingItem"`
			PlayState struct {
				PositionTicks int64 `json:"PositionTicks"`
			} `json:"PlayState"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &liveResp) != nil || liveResp.Status != "success" || len(liveResp.Data) != 1 || liveResp.Data[0].NowPlayingItem.RunTimeTicks != 36000000000 || liveResp.Data[0].PlayState.PositionTicks != 18000000000 {
		t.Fatalf("GET /api/stats/live mismatch: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 7. System notifications full lifecycle.
	nid1, err := notifySvc.SeedInboxNotification(ctx, "request", "新求片", "用户请求电影 A", "/requests_admin", "")
	if err != nil {
		t.Fatalf("SeedInboxNotification 1: %v", err)
	}
	nid2, err := notifySvc.SeedInboxNotification(ctx, "risk", "并发告警", "检测到 4 设备同时播放", "/risk", "")
	if err != nil {
		t.Fatalf("SeedInboxNotification 2: %v", err)
	}
	nid3, err := notifySvc.SeedInboxNotification(ctx, "system", "系统通知", "快照已同步", "/", "")
	if err != nil {
		t.Fatalf("SeedInboxNotification 3: %v", err)
	}

	rec = doAdmin(http.MethodGet, "/api/notifications", "")
	var notiResp struct {
		Success     bool `json:"success"`
		UnreadCount int  `json:"unread_count"`
		Items       []struct {
			ID     int64 `json:"id"`
			Visual struct {
				Icon string `json:"icon"`
			} `json:"visual"`
		} `json:"items"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &notiResp) != nil || !notiResp.Success || notiResp.UnreadCount != 3 || len(notiResp.Items) != 3 {
		t.Fatalf("GET /api/notifications mismatch: code=%d body=%s", rec.Code, rec.Body.String())
	}

	rec = doAdmin(http.MethodPost, "/api/notifications/read", fmt.Sprintf(`{"id":%d}`, nid1))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("POST /api/notifications/read failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodPost, "/api/notifications/clear-read", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"affected":1`) {
		t.Fatalf("POST /api/notifications/clear-read failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodPost, fmt.Sprintf("/api/notifications/%d/snooze", nid2), `{"hours":5}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid snooze hours, got %d", rec.Code)
	}
	rec = doAdmin(http.MethodPost, fmt.Sprintf("/api/notifications/%d/snooze", nid2), `{"hours":24}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hours":24`) {
		t.Fatalf("POST snooze 24h failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodPost, fmt.Sprintf("/api/notifications/%d/archive", nid3), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("POST archive failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodDelete, fmt.Sprintf("/api/notifications/%d", nid3), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("DELETE notification failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodDelete, "/api/notifications/clear", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("DELETE /api/notifications/clear failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 8. GET /api/manage/requests/badge counts status IN (0, 4).
	if _, err := dbMgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO media_requests (tmdb_id, media_type, title, status, season) VALUES (1001, 'movie', 'M1', 0, 0), (1002, 'movie', 'M2', 4, 0), (1003, 'movie', 'M3', 2, 0)`,
	); err != nil {
		t.Fatalf("seed media_requests: %v", err)
	}
	rec = doAdmin(http.MethodGet, "/api/manage/requests/badge", "")
	var badgeResp struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &badgeResp) != nil || badgeResp.Status != "success" || badgeResp.Count != 2 {
		t.Fatalf("GET /api/manage/requests/badge mismatch: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 9. TOTP required login returns legacy message "需要验证器验证码" matching login.html:353.
	setup, err := authSvc.SetupTOTP(ctx, "local-admin", "admin")
	if err != nil {
		t.Fatalf("SetupTOTP: %v", err)
	}
	code, err := auth.GenerateTOTPCode(setup.Secret, time.Now())
	if err != nil {
		t.Fatalf("GenerateTOTPCode: %v", err)
	}
	if err := authSvc.VerifyAndEnableTOTP(ctx, "local-admin", code); err != nil {
		t.Fatalf("VerifyAndEnableTOTP: %v", err)
	}
	totpReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/login",
		strings.NewReader(`{"username":"admin","password":"AdminSecret#2026","auth_type":"local","totp_code":""}`))
	totpReq.RemoteAddr = "127.0.0.1:50003"
	totpReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, totpReq)
	var totpResp struct {
		Status       string `json:"status"`
		Message      string `json:"message"`
		TOTPRequired bool   `json:"totp_required"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &totpResp) != nil ||
		totpResp.Status != "error" || totpResp.Message != "需要验证器验证码" || !totpResp.TOTPRequired {
		t.Fatalf("TOTP-required login mismatch: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// 10. POST /api/logout returns status:"success" and GET /logout redirects 307 -> /login.
	rec = doAdmin(http.MethodPost, "/api/logout", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("POST /api/logout failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodGet, "/logout", "")
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "/login" {
		t.Fatalf("GET /logout redirect mismatch: code=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
}
