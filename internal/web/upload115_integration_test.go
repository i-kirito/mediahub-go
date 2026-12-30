package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/upload115"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/migrations"
)

func TestUpload115RoutesAuthRedactionAndDashboardCompat(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	secret115Cookie := "UID=777111_A;CID=topsecretcid777;SEID=topsecretseid777"

	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})
	cfg, err := config.LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "MH_CONFIG_DIR":
			return filepath.Join(tmp, "config"), true
		case "LOCAL_AUTH_ENABLED":
			return "true", true
		case "LOCAL_ADMIN_USERNAME":
			return "admin", true
		case "LOCAL_ADMIN_PASSWORD":
			return "TestAdminPass!2026", true
		case "JWT_SECRET":
			return "0123456789abcdef0123456789abcdef", true
		case "MH_TAKEOVER_PREFIXES":
			return "/api/auth,/api/login,/api/dashboard,/api/upload115", true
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

	localAuth := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 dbMgr.MediaHub,
		JWTSecret:          cfg.JWTSecret,
		LocalAuthEnabled:   &localAuth,
		LocalAdminUsername: cfg.LocalAdminUsername,
		LocalAdminPassword: cfg.LocalAdminPassword,
		Logger:             logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	pluginsSvc := plugins.NewService(
		plugins.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		plugins.WithSecretKey(authSvc.DeriveKey("plugins-config")),
		plugins.WithDryRun(true),
		plugins.WithLogger(logger),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins EnsureSchema: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"cookie": secret115Cookie,
	}, "admin"); err != nil {
		t.Fatalf("SavePluginConfig cloud115: %v", err)
	}

	uploadSvc := upload115.NewService(
		upload115.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		upload115.WithCookieProvider(pluginsSvc.GetCloud115Cookie),
		upload115.WithLogger(logger),
	)
	if err := uploadSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("upload115 EnsureSchema: %v", err)
	}

	deps := Dependencies{
		Config:    cfg,
		DB:        dbMgr,
		Logger:    logger,
		Auth:      authSvc,
		Plugins:   pluginsSvc,
		Upload115: uploadSvc,
	}
	mainH := NewMainHandler(deps)
	portalH := NewPortalHandler(deps)

	// 1. Unauthenticated requests must be rejected with 401.
	for _, ep := range []struct{ method, path string }{
		{http.MethodGet, "/api/upload115/config"},
		{http.MethodPut, "/api/upload115/config"},
		{http.MethodGet, "/api/upload115/status"},
		{http.MethodGet, "/api/upload115/history"},
		{http.MethodPost, "/api/upload115/scan"},
		{http.MethodPost, "/api/upload115/jobs/1/retry"},
		{http.MethodPost, "/api/upload115/jobs/1/cancel"},
	} {
		req := httptest.NewRequest(ep.method, "http://127.0.0.1"+ep.path, strings.NewReader("{}"))
		req.Header.Set("Origin", "http://127.0.0.1")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mainH.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s: expected 401, got %d (%s)", ep.method, ep.path, rec.Code, rec.Body.String())
		}
	}

	// 2. Portal (:10308) must NEVER expose /api/upload115/*.
	portalRec := httptest.NewRecorder()
	portalH.ServeHTTP(portalRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/upload115/status", nil))
	if portalRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 on portal for /api/upload115/status, got %d", portalRec.Code)
	}

	// 3. Log in as local admin.
	loginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/login", strings.NewReader(`{"username":"admin","password":"TestAdminPass!2026"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	mainH.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var adminCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Value != "" {
			adminCookie = c
			break
		}
	}
	if adminCookie == nil {
		t.Fatal("missing admin session cookie")
	}

	// 4. GET /api/upload115/config -> safe defaults (enabled=false), has_115_cookie=true, ZERO raw cookie leakage!
	cfgReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/upload115/config", nil)
	cfgReq.AddCookie(adminCookie)
	cfgRec := httptest.NewRecorder()
	mainH.ServeHTTP(cfgRec, cfgReq)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("GET /api/upload115/config HTTP %d: %s", cfgRec.Code, cfgRec.Body.String())
	}
	if strings.Contains(cfgRec.Body.String(), "topsecretcid777") || strings.Contains(cfgRec.Body.String(), "topsecretseid777") {
		t.Fatalf("GET /api/upload115/config leaked raw 115 cookie!")
	}
	var cfgResp struct {
		Status string               `json:"status"`
		Data   upload115.ConfigView `json:"data"`
	}
	if err := json.Unmarshal(cfgRec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if cfgResp.Data.Enabled != false || !cfgResp.Data.Has115Cookie ||
		cfgResp.Data.MovieTargetCID != upload115.DefaultMovieTargetCID ||
		cfgResp.Data.TVTargetCID != upload115.DefaultTVTargetCID ||
		cfgResp.Data.MaxConcurrency != 1 {
		t.Fatalf("unexpected default config view: %+v", cfgResp.Data)
	}

	// 5. PUT /api/upload115/config (update speed_limit_kbps while keeping enabled=false)
	putReq := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/upload115/config", strings.NewReader(`{"speed_limit_kbps":2048,"settle_seconds":90}`))
	putReq.AddCookie(adminCookie)
	putReq.Header.Set("Origin", "http://127.0.0.1")
	putReq.Header.Set("Content-Type", "application/json")
	putRec := httptest.NewRecorder()
	mainH.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/upload115/config HTTP %d: %s", putRec.Code, putRec.Body.String())
	}
	var putResp struct {
		Data upload115.ConfigView `json:"data"`
	}
	_ = json.Unmarshal(putRec.Body.Bytes(), &putResp)
	if putResp.Data.SpeedLimitKBPS != 2048 || putResp.Data.SettleSeconds != 90 || putResp.Data.Enabled {
		t.Fatalf("unexpected updated config: %+v", putResp.Data)
	}

	// 6. Seed an active & recent upload job and verify /api/dashboard/downloads backward-compatible incremental field!
	if _, err := dbMgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO upload115_jobs (
			source_type, info_hash, title, media_type, target_path,
			file_count, completed_files, total_bytes, uploaded_bytes,
			speed_bps, current_file, upload_mode, status, created_at
		) VALUES
		('qb', 'abcd1234', 'Blade.Runner.2049', 'movie', '/115转存/电影/Blade.Runner.2049',
		 1, 0, 100000, 40000, 2000, 'Blade.Runner.2049.mkv', 'multipart', 'uploading', '2026-12-30T11:00:00Z'),
		('standalone', '', 'Completed.Film', 'movie', '/115转存/电影/Completed.Film',
		 1, 1, 50000, 50000, 0, '', 'rapid', 'completed', '2026-12-30T10:00:00Z')
	`); err != nil {
		t.Fatalf("seed upload115_jobs: %v", err)
	}

	dashReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/dashboard/downloads?refresh=1", nil)
	dashReq.AddCookie(adminCookie)
	dashRec := httptest.NewRecorder()
	mainH.ServeHTTP(dashRec, dashReq)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("GET /api/dashboard/downloads HTTP %d: %s", dashRec.Code, dashRec.Body.String())
	}
	var dashPayload struct {
		Status string `json:"status"`
		Data   struct {
			DlSpeed      int64                       `json:"dl_speed"`
			UpSpeed      int64                       `json:"up_speed"`
			Clients      []any                       `json:"clients"`
			Tasks        []any                       `json:"tasks"`
			PTPushes     []any                       `json:"pt_pushes"`
			Transfers115 map[string]any              `json:"transfers_115"`
			Upload115    *dashboardUpload115Summary  `json:"upload_115"`
			UpdatedAt    string                      `json:"updated_at"`
		} `json:"data"`
	}
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dashPayload); err != nil {
		t.Fatalf("decode dashboard downloads: %v", err)
	}
	if dashPayload.Status != "success" || dashPayload.Data.UpdatedAt == "" || dashPayload.Data.Transfers115 == nil {
		t.Fatalf("existing dashboard fields broken: %+v", dashPayload)
	}
	if dashPayload.Data.Upload115 == nil {
		t.Fatal("expected additive upload_115 field in /api/dashboard/downloads")
	}
	u := dashPayload.Data.Upload115
	if u.ActiveCount != 1 || u.SpeedBPS != 2000 || u.Total != 2 || len(u.ActiveJobs) != 1 || len(u.RecentJobs) != 2 {
		t.Fatalf("unexpected dashboard upload_115 summary: %+v", u)
	}
}
