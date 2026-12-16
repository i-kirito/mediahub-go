package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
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

// minimal 1x1 transparent PNG
var tinyTestPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
	0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
	0x0a, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
	0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

func TestPhase2ARemainingP0EndpointsAndSSRFGuards(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	nowISO := time.Now().UTC().Format(time.RFC3339)
	embyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/System/Ping":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"Emby Server"`))
		case r.URL.Path == "/Items/Counts":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"MovieCount": 10, "SeriesCount": 5, "EpisodeCount": 50, "ItemCount": 65})
		case r.URL.Path == "/Library/VirtualFolders":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Name": "Movies", "ItemId": "lib-movies", "CollectionType": "movies"},
			})
		case r.URL.Path == "/Users":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{"Id": "u1", "Name": "Alice"}})
		case r.URL.Path == "/Sessions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]any{})
		case r.URL.Path == "/Items":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"Id": "m1", "Name": "Dune", "Type": "Movie", "ProductionYear": 2024, "DateCreated": nowISO},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/Items/") && strings.Contains(r.URL.Path, "/Images/"):
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tinyTestPNG)
		case strings.HasPrefix(r.URL.Path, "/Users/") && strings.HasSuffix(r.URL.Path, "/Images/Primary"):
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tinyTestPNG)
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
			return "super-secret-emby-api-key-999", true
		case "TMDB_API_KEY":
			return "super-secret-tmdb-key-999", true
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
	if _, err := syncer.SyncOnce(ctx); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}
	pbReader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: playbackSnap})
	defer pbReader.Close()

	embyClient, _ := emby.NewClientWithOptions(emby.Options{BaseURL: cfg.EmbyHost, APIKey: cfg.EmbyAPIKey, Logger: logger})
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
		analytics.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
	)
	notifySvc := notify.NewEngine(notify.Config{DryRun: true}, notify.Dependencies{
		Telemetry: dbMgr.Telemetry,
		MediaHub:  dbMgr.MediaHub,
		Logger:    logger,
	})
	defer notifySvc.Close(ctx)
	communitySvc := community.NewService(community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer))
	_ = communitySvc.EnsureSchema(ctx)

	deps := Dependencies{
		Config:    cfg,
		DB:        dbMgr,
		Logger:    logger,
		Auth:      authSvc,
		Analytics: analyticsSvc,
		Notify:    notifySvc,
		Community: communitySvc,
		Emby:      embyClient,
	}
	mainHandler := NewMainHandler(deps)
	portalHandler := NewPortalHandler(deps)

	// Login as admin
	loginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/login",
		strings.NewReader(`{"username":"admin","password":"AdminSecret#2026","auth_type":"local"}`))
	loginReq.RemoteAddr = "127.0.0.1:50101"
	loginReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, loginReq)
	var adminCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			adminCookie = c
		}
	}
	if adminCookie == nil {
		t.Fatalf("admin login failed: %d %s", rec.Code, rec.Body.String())
	}

	doAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:10317"+path, strings.NewReader(body))
		req.AddCookie(adminCookie)
		req.Header.Set("Origin", "http://127.0.0.1:10317")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		mainHandler.ServeHTTP(rr, req)
		return rr
	}

	// 1. Local users CRUD & Avatar
	rec = doAdmin(http.MethodPost, "/api/auth/local-users", `{"username":"subop1","password":"StrongPassword#1","role":"sub_admin","remark":"ops","permissions":["dashboard"]}`)
	var createUserResp struct {
		Status string `json:"status"`
		Data   struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &createUserResp) != nil || createUserResp.Status != "success" || createUserResp.Data.ID <= 0 {
		t.Fatalf("POST /api/auth/local-users failed: %d %s", rec.Code, rec.Body.String())
	}
	subID := createUserResp.Data.ID

	rec = doAdmin(http.MethodGet, "/api/auth/local-users", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"subop1"`) || strings.Contains(rec.Body.String(), "password_hash") {
		t.Fatalf("GET /api/auth/local-users mismatch or leaked hash: %d %s", rec.Code, rec.Body.String())
	}

	rec = doAdmin(http.MethodPut, fmt.Sprintf("/api/auth/local-users/%d", subID), `{"remark":"updated","is_enabled":true,"permissions":["dashboard","gaps"]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("PUT /api/auth/local-users/{id} failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = doAdmin(http.MethodPut, fmt.Sprintf("/api/auth/local-users/%d/password", subID), `{"new_password":"NewStrongPass#2"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("PUT /api/auth/local-users/{id}/password failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = doAdmin(http.MethodPut, fmt.Sprintf("/api/auth/local-users/%d/permissions", subID), `{"permissions":["dashboard"]}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("PUT /api/auth/local-users/{id}/permissions failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = doAdmin(http.MethodDelete, fmt.Sprintf("/api/auth/local-users/%d", subID), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("DELETE /api/auth/local-users/{id} failed: %d %s", rec.Code, rec.Body.String())
	}

	avatarDataURI := "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyTestPNG)
	rec = doAdmin(http.MethodPost, "/api/auth/avatar", fmt.Sprintf(`{"avatar":%q}`, avatarDataURI))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("POST /api/auth/avatar failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/avatar/local-admin", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET /api/auth/avatar/local-admin failed: %d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// 2. Dashboard remaining 5 endpoints
	rec = doAdmin(http.MethodGet, "/api/dashboard/attention", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) || !strings.Contains(rec.Body.String(), `"requests"`) {
		t.Fatalf("GET /api/dashboard/attention failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodGet, "/api/stats/libraries", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"lib-movies"`) {
		t.Fatalf("GET /api/stats/libraries failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodGet, "/api/stats/latest?limit=10", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Dune"`) {
		t.Fatalf("GET /api/stats/latest failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodGet, "/api/stats/recent?user_id=all", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"Interstellar"`) {
		t.Fatalf("GET /api/stats/recent failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodGet, "/api/stats/recent_added", "")
	var addedResp struct {
		Status string `json:"status"`
		Data   struct {
			TotalThisWeek int    `json:"total_this_week"`
			Trend         []int  `json:"trend"`
			State         string `json:"state"`
		} `json:"data"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &addedResp) != nil || addedResp.Status != "success" || len(addedResp.Data.Trend) != 7 || addedResp.Data.TotalThisWeek != 1 {
		t.Fatalf("GET /api/stats/recent_added mismatch: %d %s", rec.Code, rec.Body.String())
	}

	// 3. Image Proxy + SSRF Guards + PWA
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/image/m1/primary", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || rec.Header().Get("X-Proxy-Cache") != "MISS" {
		t.Fatalf("GET /api/proxy/image/m1/primary (MISS) failed: %d ct=%q cache=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("X-Proxy-Cache"))
	}
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/image/m1/primary", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Proxy-Cache") != "HIT" {
		t.Fatalf("GET /api/proxy/image/m1/primary (HIT) failed: %d cache=%q", rec.Code, rec.Header().Get("X-Proxy-Cache"))
	}
	// SSRF / invalid img_type rejected with 400
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/proxy/image/m1/evil_type", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid img_type, got %d", rec.Code)
	}
	// Portal image proxy & /api/library/image/{id}
	for _, p := range []string{"/api/proxy/smart_image?item_id=m1&type=Primary", "/api/proxy/user_image/u1", "/api/proxy/user_image?user_id=u1", "/api/library/image/m1"} {
		rec = httptest.NewRecorder()
		portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("Portal GET %s failed: %d ct=%q", p, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
	rec = doAdmin(http.MethodPost, "/api/proxy/clear_cache", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("POST /api/proxy/clear_cache failed: %d %s", rec.Code, rec.Body.String())
	}

	// PWA endpoints + icon upload/get/delete + path traversal guard
	rec = httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/pwa/manifest.json", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"start_url":"/request"`) {
		t.Fatalf("Portal GET /api/pwa/manifest.json failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodPost, "/api/pwa/set_app_name", `{"app_name":"影迹门户","app_short_name":"影迹"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("POST /api/pwa/set_app_name failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodPost, "/api/pwa/set_default_icon", `{"icon_id":"classic"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("POST /api/pwa/set_default_icon failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/pwa/config", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"影迹门户"`) || !strings.Contains(rec.Body.String(), `"classic"`) {
		t.Fatalf("GET /api/pwa/config mismatch: %d %s", rec.Code, rec.Body.String())
	}

	// Upload custom PNG icon
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "icon.png")
	_, _ = fw.Write(tinyTestPNG)
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/pwa/upload_icon", &mpBuf)
	upReq.AddCookie(adminCookie)
	upReq.Header.Set("Origin", "http://127.0.0.1:10317")
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, upReq)
	var upResp struct {
		Status string `json:"status"`
		Icon   struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		} `json:"icon"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &upResp) != nil || upResp.Status != "success" || !strings.HasPrefix(upResp.Icon.ID, "custom_icon_") {
		t.Fatalf("POST /api/pwa/upload_icon failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, upResp.Icon.URL, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET uploaded PWA icon failed: %d", rec.Code)
	}
	// Built-in icon delete refused
	rec = doAdmin(http.MethodDelete, "/api/pwa/delete_icon/default", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting built-in icon, got %d", rec.Code)
	}
	// Custom icon delete succeeds
	rec = doAdmin(http.MethodDelete, "/api/pwa/delete_icon/"+upResp.Icon.ID, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("DELETE custom PWA icon failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. Settings endpoints + secret masking
	rec = doAdmin(http.MethodGet, "/api/settings", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"emby_api_key":"****"`) || strings.Contains(rec.Body.String(), "super-secret-emby-api-key-999") || strings.Contains(rec.Body.String(), "super-secret-tmdb-key-999") {
		t.Fatalf("GET /api/settings secret masking failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodPost, "/api/settings", `{"welcome_message":"欢迎回家","emby_public_url":"javascript:alert(1)"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsafe URL scheme, got %d", rec.Code)
	}
	rec = doAdmin(http.MethodPost, "/api/settings", `{"welcome_message":"欢迎回家","emby_public_url":"https://emby.example.com"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("POST /api/settings failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodPost, "/api/settings/weather_greeting", `{"weather_greeting":"早安主人"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"success"`) {
		t.Fatalf("POST /api/settings/weather_greeting failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodGet, "/api/settings", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"欢迎回家"`) || !strings.Contains(rec.Body.String(), `"早安主人"`) {
		t.Fatalf("persisted settings missing on GET /api/settings: %d %s", rec.Code, rec.Body.String())
	}
}
