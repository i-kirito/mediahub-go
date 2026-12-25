package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/sysops"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/migrations"
)

func TestFull500FrontendContractWiringAndPortalIsolation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	logger := logx.New(logx.Options{Writer: io.Discard})

	cfg, err := config.LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "MH_CONFIG_DIR":
			return filepath.Join(tmp, "config"), true
		case "MH_LEGACY_UPSTREAM":
			return "none", true
		case "LOCAL_AUTH_ENABLED":
			return "true", true
		case "LOCAL_ADMIN_USERNAME":
			return "admin", true
		case "LOCAL_ADMIN_PASSWORD":
			return "p2-full-admin-pass-123", true
		case "JWT_SECRET":
			return "0123456789abcdef0123456789abcdef", true
		case "MH_STAGE2_DRY_RUN", "MH_STAGE3_DRY_RUN", "MH_NOTIFY_DRY_RUN":
			return "true", true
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

	analyticsSvc := analytics.NewService(
		analytics.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		analytics.WithLayoutStore(analytics.NewSQLiteLayoutStore(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer)),
		analytics.WithVersion("2.0.0"),
	)
	notifySvc := notify.NewEngine(notify.Config{DryRun: true}, notify.Dependencies{Telemetry: dbMgr.Telemetry, Logger: logger})
	defer notifySvc.Close(ctx)

	libSvc := library.NewService(library.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer), library.WithDryRun(true), library.WithLogger(logger))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library.EnsureSchema: %v", err)
	}
	ingSvc := ingestion.NewService(
		ingestion.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		ingestion.WithTelemetryDB(dbMgr.Telemetry.Reader, dbMgr.Telemetry.Writer),
		ingestion.WithSecretKey(authSvc.DeriveKey("ingestion")),
		ingestion.WithDryRun(true),
		ingestion.WithLogger(logger),
	)
	if err := ingSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("ingestion.EnsureSchema: %v", err)
	}
	opsSvc := ops.NewService(ops.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer), ops.WithLogger(logger))
	if err := opsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("ops.EnsureSchema: %v", err)
	}
	commSvc := community.NewService(
		community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		community.WithPrivateMode(false),
		community.WithDryRun(true),
		community.WithLogger(logger),
	)
	if err := commSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("community.EnsureSchema: %v", err)
	}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		plugins.WithSecretKey(authSvc.DeriveKey("plugins")),
		plugins.WithDryRun(true),
		plugins.WithLogger(logger),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins.EnsureSchema: %v", err)
	}
	sysopsSvc := sysops.NewService(
		sysops.WithDBManager(NewDBManagerSysOpsAdapter(dbMgr)),
		sysops.WithBackupDir(cfg.BackupDir),
		sysops.WithDryRun(true),
		sysops.WithLogger(logger),
	)
	if err := sysopsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("sysops.EnsureSchema: %v", err)
	}

	deps := Dependencies{
		Config:    cfg,
		DB:        dbMgr,
		Logger:    logger,
		Auth:      authSvc,
		Analytics: analyticsSvc,
		Notify:    notifySvc,
		Library:   libSvc,
		Ingestion: ingSvc,
		Ops:       opsSvc,
		Community: commSvc,
		Plugins:   pluginsSvc,
		SysOps:    sysopsSvc,
	}
	mainHandler := NewMainHandler(deps)
	portalHandler := NewPortalHandler(deps)

	// 1. Login as admin on Main
	loginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/login", strings.NewReader(`{"username":"admin","password":"p2-full-admin-pass-123"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "http://127.0.0.1:10317")
	loginRec := httptest.NewRecorder()
	mainHandler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK || !strings.Contains(loginRec.Body.String(), `"status":"success"`) {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName || strings.Contains(c.Name, "session") {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatalf("missing session cookie")
	}

	// 2. Verify representative endpoints across ALL newly implemented Phase 2B-2 & 2C domains return 200 + status:"success" on Main
	adminGETs := []string{
		// P1:plugins
		"/api/plugins/hdhive/dashboard",
		"/api/plugins/fcloudpan/account",
		"/api/plugins/re0-forwarder/rss/runs",
		"/api/plugins/user_backup/webdav_list",
		"/api/plugins/view_report/report_config/weekly",
		// P1:notify
		"/api/notify/channels_config",
		"/api/notify/rules",
		"/api/notify/types",
		"/api/notify_rules/mutes",
		"/api/notify_rules/users",
		// P1:analytics & P1:clients & P2:insight
		"/api/history/stats",
		"/api/stats/badges",
		"/api/stats/library_details",
		"/api/stats/monthly_stats",
		"/api/clients/data",
		"/api/clients/blacklist",
		"/api/clients/whitelist",
		"/api/insight/ignores",
		"/api/insight/quality",
		// P2:binding_115
		"/api/manage/115-binding/overview",
		// P1:system_search & P2:audit & P2:db_tools & P2:risk & P2:operations & P2:other
		"/api/global-search?q=test",
		"/api/library/search?q=test",
		"/api/release-notes",
		"/api/system/logs",
		"/api/system/network_summary",
		"/api/system/weather",
		"/api/audit/actions",
		"/api/audit/stats",
		"/api/db/deep_check",
		"/api/db/maintenance/status",
		"/api/db/migration/check",
		"/api/risk/config",
		"/api/risk/summary",
		"/api/operations",
		"/api/operations/diagnostics",
		"/api/operations/login-locks",
		"/api/operations/webhooks",
		"/api/users",
		"/api/routes",
		"/api/settings/ai-llm",
		"/api/manage/users",
		"/api/manage/invites",
		"/api/manage/tags",
		// P2:requests & P2:community_messages & P2:bot & P2:points
		"/api/manage/requests",
		"/api/manage/requests/ai/approvals",
		"/api/manage/requests/auto/settings",
		"/api/messages/bot_config",
		"/api/messages/conversations",
		"/api/messages/unread",
		"/api/bot/settings",
		"/api/bot/lottery_pool",
		"/api/bot/reg_stats",
		"/api/points",
		"/api/points/config",
		"/api/points/analytics",
	}
	for _, ep := range adminGETs {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10317"+ep, nil)
		req.AddCookie(sessionCookie)
		rec := httptest.NewRecorder()
		mainHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d body=%s", ep, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("GET %s invalid JSON: %v body=%s", ep, err, rec.Body.String())
		}
		if st, _ := payload["status"].(string); st != "success" {
			t.Fatalf("GET %s expected status=success, got %q body=%s", ep, st, rec.Body.String())
		}
	}

	// 3. Strict Portal Isolation: ALL Admin endpoints MUST return 404 on Portal (:10308)
	portalBlocked := []string{
		"/api/bot/settings",
		"/api/points/config",
		"/api/manage/requests",
		"/api/manage/users",
		"/api/manage/115-binding/overview",
		"/api/messages/broadcast",
		"/api/messages/conversations",
		"/api/plugins/hdhive/dashboard",
		"/api/notify/rules",
		"/api/risk/config",
		"/api/operations",
		"/api/clients/data",
		"/api/db/deep_check",
		"/api/settings/ai-llm",
	}
	for _, ep := range portalBlocked {
		rec := httptest.NewRecorder()
		portalHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10318"+ep, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("Portal isolation violation: GET %s returned %d (want 404)", ep, rec.Code)
		}
	}

	// 4. Verify Portal-allowed user/public routes work cleanly on Portal (:10308)
	uiJSRec := httptest.NewRecorder()
	portalHandler.ServeHTTP(uiJSRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10318/api/user/115-binding/ui.js", nil))
	if uiJSRec.Code != http.StatusOK || !strings.Contains(uiJSRec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("Portal /api/user/115-binding/ui.js failed: %d ct=%q", uiJSRec.Code, uiJSRec.Header().Get("Content-Type"))
	}

	pingReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10318/api/ping", strings.NewReader(`{}`))
	pingReq.Header.Set("Origin", "http://127.0.0.1:10318")
	pingRec := httptest.NewRecorder()
	portalHandler.ServeHTTP(pingRec, pingReq)
	if pingRec.Code != http.StatusOK || !strings.Contains(pingRec.Body.String(), `"status":"success"`) {
		t.Fatalf("Portal POST /api/ping failed: %d %s", pingRec.Code, pingRec.Body.String())
	}
}

type stubSysOpsEmbyProvider struct {
	items []sysops.EmbyMediaItem
}

func (s *stubSysOpsEmbyProvider) Configured() bool { return true }
func (s *stubSysOpsEmbyProvider) GetActiveSessions(context.Context) ([]sysops.EmbySession, error) {
	return nil, nil
}
func (s *stubSysOpsEmbyProvider) ListUsers(context.Context) ([]sysops.EmbyUser, error) {
	return nil, nil
}
func (s *stubSysOpsEmbyProvider) GetUserByID(context.Context, string) (*sysops.EmbyUser, error) {
	return nil, nil
}
func (s *stubSysOpsEmbyProvider) SetUserDisabled(context.Context, string, bool) error { return nil }
func (s *stubSysOpsEmbyProvider) UpdateUserPolicy(context.Context, string, sysops.EmbyUserPolicy) error {
	return nil
}
func (s *stubSysOpsEmbyProvider) ListMediaItems(context.Context, int) ([]sysops.EmbyMediaItem, error) {
	return append([]sysops.EmbyMediaItem(nil), s.items...), nil
}
func (s *stubSysOpsEmbyProvider) SearchMediaItems(context.Context, string, int) ([]sysops.EmbyMediaItem, error) {
	return nil, nil
}

func TestUnifiedInsightIgnoreInvalidatesRefinerCache(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	logger := logx.New(logx.Options{Writer: io.Discard})

	cfg, err := config.LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "MH_CONFIG_DIR":
			return filepath.Join(tmp, "config"), true
		case "MH_LEGACY_UPSTREAM":
			return "none", true
		case "LOCAL_AUTH_ENABLED":
			return "true", true
		case "LOCAL_ADMIN_USERNAME":
			return "admin", true
		case "LOCAL_ADMIN_PASSWORD":
			return "test-pass-123", true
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
	analyticsSvc := analytics.NewService(analytics.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer))
	libSvc := library.NewService(library.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer), library.WithDryRun(true), library.WithLogger(logger))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("libSvc.EnsureSchema: %v", err)
	}
	stubEmby := &stubSysOpsEmbyProvider{
		items: []sysops.EmbyMediaItem{
			{ID: "mv-1", Name: "Movie Alpha", Type: "Movie", LibraryName: "Movies", Streams: []sysops.EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}}},
			{ID: "tv-2_s1", Name: "Series Beta · S01", Type: "Season", LibraryName: "TV", Streams: []sysops.EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1280, Height: 720}}},
		},
	}
	sysopsSvc := sysops.NewService(
		sysops.WithDBManager(NewDBManagerSysOpsAdapter(dbMgr)),
		sysops.WithEmbyProvider(stubEmby),
		sysops.WithBackupDir(cfg.BackupDir),
		sysops.WithDryRun(true),
		sysops.WithLogger(logger),
	)
	if err := sysopsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("sysopsSvc.EnsureSchema: %v", err)
	}
	if err := library.NewStore(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer, nil).UpsertRefinerItems(ctx, []library.RefinerItem{
		{ItemID: "mv-1", Title: "Movie Alpha", MediaType: "Movie", Resolution: "2160p", VideoCodec: "hevc", HasHDR: true, HasDoVi: true, Score: 100},
		{ItemID: "tv-2_s1", Title: "Series Beta · S01", MediaType: "Season", SeriesID: "tv-2", SeasonNumber: 1, Resolution: "unknown", Score: 0},
	}); err != nil {
		t.Fatalf("seed refiner_items: %v", err)
	}

	handler := NewMainHandler(Dependencies{
		Config:    cfg,
		DB:        dbMgr,
		Logger:    logger,
		Auth:      authSvc,
		Analytics: analyticsSvc,
		Library:   libSvc,
		SysOps:    sysopsSvc,
	})

	// Sign in as local admin to get session cookie.
	loginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10307/api/auth/login", strings.NewReader(`{"username":"admin","password":"test-pass-123"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginReq.Header.Set("Origin", "http://127.0.0.1:10307")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK || len(loginRec.Result().Cookies()) == 0 {
		t.Fatalf("admin login failed: %d body=%s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()

	doAuth := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:10307"+path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://127.0.0.1:10307")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	assertAllViews := func(step string, wantTotal, wantAnom, wantIgn, wantLowQuality int) {
		t.Helper()

		// 1. /api/refiner/scan/items
		recScan := doAuth(http.MethodGet, "/api/refiner/scan/items?page=1&page_size=20", "")
		if recScan.Code != http.StatusOK {
			t.Fatalf("%s: GET /api/refiner/scan/items = %d body=%s", step, recScan.Code, recScan.Body.String())
		}
		var scanOut struct {
			Total int `json:"total"`
			Data  struct {
				Summary library.RefinerScanSummary `json:"summary"`
			} `json:"data"`
		}
		if err := json.Unmarshal(recScan.Body.Bytes(), &scanOut); err != nil {
			t.Fatal(err)
		}
		if scanOut.Total != wantTotal || scanOut.Data.Summary.AnomalyCount != wantAnom || scanOut.Data.Summary.IgnoredCount != wantIgn {
			t.Fatalf("%s: /api/refiner/scan/items = (%d,%d,%d) want (%d,%d,%d)",
				step, scanOut.Total, scanOut.Data.Summary.AnomalyCount, scanOut.Data.Summary.IgnoredCount,
				wantTotal, wantAnom, wantIgn)
		}

		// 2. /api/refiner/items
		recItems := doAuth(http.MethodGet, "/api/refiner/items?limit=20", "")
		if recItems.Code != http.StatusOK {
			t.Fatalf("%s: GET /api/refiner/items = %d body=%s", step, recItems.Code, recItems.Body.String())
		}
		var itemsOut library.RefinerItemsResponse
		if err := json.Unmarshal(recItems.Body.Bytes(), &itemsOut); err != nil {
			t.Fatal(err)
		}
		if itemsOut.Total != wantTotal || len(itemsOut.Items) != wantTotal {
			t.Fatalf("%s: /api/refiner/items total=%d len=%d want %d", step, itemsOut.Total, len(itemsOut.Items), wantTotal)
		}

		// 3. /api/refiner/scan/status
		recStatus := doAuth(http.MethodGet, "/api/refiner/scan/status", "")
		if recStatus.Code != http.StatusOK {
			t.Fatalf("%s: GET /api/refiner/scan/status = %d body=%s", step, recStatus.Code, recStatus.Body.String())
		}
		var statusOut struct {
			Data struct {
				Total      int `json:"total"`
				Upgradable int `json:"upgradable"`
			} `json:"data"`
		}
		if err := json.Unmarshal(recStatus.Body.Bytes(), &statusOut); err != nil {
			t.Fatal(err)
		}
		if statusOut.Data.Total != wantTotal || statusOut.Data.Upgradable != wantTotal {
			t.Fatalf("%s: /api/refiner/scan/status = (%d,%d) want (%d,%d)",
				step, statusOut.Data.Total, statusOut.Data.Upgradable, wantTotal, wantTotal)
		}

		// 4. /api/insight/summary (sysops, cached)
		recInsight := doAuth(http.MethodGet, "/api/insight/summary", "")
		if recInsight.Code != http.StatusOK {
			t.Fatalf("%s: GET /api/insight/summary = %d body=%s", step, recInsight.Code, recInsight.Body.String())
		}
		var insightOut sysops.InsightSummaryResponse
		if err := json.Unmarshal(recInsight.Body.Bytes(), &insightOut); err != nil {
			t.Fatal(err)
		}
		if insightOut.TotalItems != wantTotal || insightOut.LowQualityCount != wantLowQuality || insightOut.Source != "refiner_items" {
			t.Fatalf("%s: /api/insight/summary total=%d low_quality=%d source=%q want (%d,%d,refiner_items)",
				step, insightOut.TotalItems, insightOut.LowQualityCount, insightOut.Source, wantTotal, wantLowQuality)
		}

		// 5. /api/insight/low-quality (sysops, cached)
		recLQ := doAuth(http.MethodGet, "/api/insight/low-quality", "")
		if recLQ.Code != http.StatusOK {
			t.Fatalf("%s: GET /api/insight/low-quality = %d body=%s", step, recLQ.Code, recLQ.Body.String())
		}
		var lqOut sysops.InsightLowQualityResponse
		if err := json.Unmarshal(recLQ.Body.Bytes(), &lqOut); err != nil {
			t.Fatal(err)
		}
		if lqOut.Total != wantLowQuality || len(lqOut.Items) != wantLowQuality {
			t.Fatalf("%s: /api/insight/low-quality total=%d len=%d want %d", step, lqOut.Total, len(lqOut.Items), wantLowQuality)
		}
	}

	// 1. Prime both refiner & sysops insight caches (total=2, anomaly=1, ignored=0, lowQuality=1).
	assertAllViews("initial", 2, 1, 0, 1)

	// 2. Ignore via /api/refiner/ignore_batch -> MUST invalidate sysops insight cache immediately.
	if rec := doAuth(http.MethodPost, "/api/refiner/ignore_batch", `{"items":[{"item_id":"tv-2_s1","item_name":"Series Beta · S01"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/refiner/ignore_batch = %d body=%s", rec.Code, rec.Body.String())
	}
	assertAllViews("after /api/refiner/ignore_batch", 1, 0, 1, 0)

	// 3. Unignore via /api/refiner/unignore_batch -> MUST invalidate sysops insight cache immediately.
	if rec := doAuth(http.MethodPost, "/api/refiner/unignore_batch", `{"item_ids":["tv-2_s1"]}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/refiner/unignore_batch = %d body=%s", rec.Code, rec.Body.String())
	}
	assertAllViews("after /api/refiner/unignore_batch", 2, 1, 0, 1)

	// 4. Ignore via legacy /api/insight/ignore_batch -> MUST invalidate both refiner & sysops caches immediately.
	if rec := doAuth(http.MethodPost, "/api/insight/ignore_batch", `{"items":[{"item_id":"tv-2_s1","item_name":"Series Beta · S01"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/insight/ignore_batch = %d body=%s", rec.Code, rec.Body.String())
	}
	assertAllViews("after /api/insight/ignore_batch", 1, 0, 1, 0)

	// 5. Ignore ALL remaining refiner_items -> /api/insight/summary MUST return total_items=0
	//    and MUST NOT fall back to Emby dirty data.
	if rec := doAuth(http.MethodPost, "/api/refiner/ignore_batch", `{"items":[{"item_id":"mv-1","item_name":"Movie Alpha"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/refiner/ignore_batch (all) = %d body=%s", rec.Code, rec.Body.String())
	}
	assertAllViews("after ignoring all refiner_items", 0, 0, 2, 0)

	// 6. Unignore all via legacy /api/insight/unignore_batch -> MUST restore all endpoints immediately.
	if rec := doAuth(http.MethodPost, "/api/insight/unignore_batch", `{"item_ids":["tv-2_s1","mv-1"]}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/insight/unignore_batch = %d body=%s", rec.Code, rec.Body.String())
	}
	assertAllViews("after /api/insight/unignore_batch all", 2, 1, 0, 1)

	// 7. When refiner_items is genuinely empty, Emby fallback MUST still skip insight_ignores.
	if _, err := dbMgr.MediaHub.Writer.ExecContext(ctx, `DELETE FROM refiner_items`); err != nil {
		t.Fatalf("clear refiner_items: %v", err)
	}
	if rec := doAuth(http.MethodPost, "/api/insight/ignore_batch", `{"items":[{"item_id":"tv-2_s1","item_name":"Series Beta · S01"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("POST /api/insight/ignore_batch (fallback) = %d body=%s", rec.Code, rec.Body.String())
	}
	recFallback := doAuth(http.MethodGet, "/api/insight/summary", "")
	if recFallback.Code != http.StatusOK {
		t.Fatalf("GET /api/insight/summary fallback = %d body=%s", recFallback.Code, recFallback.Body.String())
	}
	var fbOut sysops.InsightSummaryResponse
	if err := json.Unmarshal(recFallback.Body.Bytes(), &fbOut); err != nil {
		t.Fatal(err)
	}
	if fbOut.Source != "emby" || fbOut.TotalItems != 1 || fbOut.LowQualityCount != 0 {
		t.Fatalf("emby fallback must filter ignored items: got source=%q total=%d low_quality=%d", fbOut.Source, fbOut.TotalItems, fbOut.LowQualityCount)
	}
}
