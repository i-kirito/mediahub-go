package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/sysops"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/cms"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/quark"
	"mediahub-go/internal/gateway/tmdb"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/playback"
	"mediahub-go/internal/platform/queue"
	"mediahub-go/internal/platform/throttle"
	"mediahub-go/migrations"
)

type mockMomoSearcher struct{}

func (mockMomoSearcher) SearchCode(_ context.Context, code string) (*community.MomoCodeResult, error) {
	return &community.MomoCodeResult{
		Code:    code,
		MovieID: "momo-1",
		Title:   "Sample Title",
		Magnets: []community.MomoMagnet{
			{Hash: "0123456789abcdef0123456789abcdef01234567", Name: "Sample 4K", Magnet: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567", Size: "4.2GB"},
		},
	}, nil
}

func TestStage3EndToEndWiringAuthPortalSecurityAndDryRun(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	var destructiveCalls, organizerScans atomic.Int64

	// 1. Mock legacy upstream (:10307)
	legacyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("legacy-upstream:" + r.URL.Path))
	}))
	defer legacyUpstream.Close()

	// 2. Mock Emby server (restart & policy mutation endpoints MUST NEVER be called in DryRun=true)
	embyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/System/Ping":
			_, _ = w.Write([]byte(`"Emby Server"`))
		case r.URL.Path == "/System/Info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id":         "srv-1",
				"ServerName": "ShadowEmby",
				"Version":    "4.8.10.0",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/admin/organizer/mappings":
			_, _ = w.Write([]byte(`{"items":[{"id":"intake","name":"115 入库","sourceMode":"cloud115","sourcePath":"private-intake-path","enabled":true}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/admin/organizer/mappings/intake/scan":
			organizerScans.Add(1)
			_, _ = w.Write([]byte(`{"job":{"id":"scan-1","status":"queued"}}`))
		case r.URL.Path == "/System/Restart":
			destructiveCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case strings.HasPrefix(r.URL.Path, "/Users/") && strings.HasSuffix(r.URL.Path, "/Policy"):
			destructiveCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "u-admin", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}},
				{"Id": "u-member", "Name": "member", "Policy": map[string]any{"IsAdministrator": false}},
			})
		case r.URL.Path == "/Users/u-member":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": "u-member", "Name": "member", "Policy": map[string]any{"IsAdministrator": false},
			})
		case r.URL.Path == "/Sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"Id":             "sess-a",
					"UserId":         "u-member",
					"UserName":       "member",
					"Client":         "Infuse",
					"DeviceId":       "dev-1",
					"DeviceName":     "Apple TV",
					"RemoteEndPoint": "203.0.113.10",
					"NowPlayingItem": map[string]any{"Id": "m-1", "Name": "Dune", "Type": "Movie"},
				},
				{
					"Id":             "sess-b",
					"UserId":         "u-member",
					"UserName":       "member",
					"Client":         "Emby Web",
					"DeviceId":       "dev-2",
					"DeviceName":     "Chrome",
					"RemoteEndPoint": "203.0.113.11",
					"NowPlayingItem": map[string]any{"Id": "m-2", "Name": "Arrival", "Type": "Movie"},
				},
			})
		case r.URL.Path == "/Items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{
						"Id":          "m-1",
						"Name":        "Dune",
						"Type":        "Movie",
						"ProviderIds": map[string]string{"Tmdb": "438631"},
						"Path":        "/media/115/Movies/Dune.2160p.strm",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer embyServer.Close()

	// 3. Mock Quark / Cloud115 / CMS / TMDB gateways (mutating endpoints MUST stay at 0 calls)
	quarkServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "save") {
			destructiveCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if strings.Contains(r.URL.Path, "token") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": 200,
				"code":   0,
				"data":   map[string]any{"stoken": "mock-stoken", "title": "Mock Share"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": 200,
			"code":   0,
			"data": map[string]any{
				"list": []map[string]any{
					{"fid": "q-fid-1", "file_name": "Dune.2160p.mkv", "size": 1024000, "dir": false},
				},
			},
		})
	}))
	defer quarkServer.Close()

	cloud115Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		destructiveCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer cloud115Server.Close()

	cmsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/sync" || r.URL.Path == "/api/sync/lift" {
			destructiveCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "ok": true})
	}))
	defer cmsServer.Close()

	tmdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"id": 438631, "media_type": "movie", "title": "Dune", "release_date": "2021-10-22"},
			},
			"total_results": 1,
		})
	}))
	defer tmdbServer.Close()

	playbackSrc := filepath.Join(tmp, "playback_reporting.db")
	createTestPlaybackDB(t, playbackSrc)

	const (
		secretEmbyKey     = "stage3-secret-emby-key"
		secretTMDBKey     = "stage3-secret-tmdb-key"
		secretCMSToken    = "stage3-secret-cms-token"
		secret115Cookie   = "UID=333_A1_1;CID=secret333;SEID=secret333seid"
		secretQuarkCookie = "__pus=super-secret-quark-token; b-user-id=u999"
		secretPluginToken = "hdhive-super-secret-cookie-value-98765"
		secretAdminPass   = "stage3-admin-pass"
		secretJWTSecret   = "fedcba9876543210fedcba9876543210"
	)

	takeoverPrefixes := strings.Join([]string{
		"/api/auth", "/api/stats", "/api/dashboard", "/api/notify", "/api/v1/webhook",
		"/api/requests", "/api/announcements", "/api/messages", "/api/feedback", "/api/points",
		"/api/lottery", "/api/wheel", "/api/scratch", "/api/slot", "/api/guess",
		"/api/manage/requests", "/api/manage/announcements", "/api/manage/feedback",
		"/api/user/messages", "/api/user/feedback",
		"/api/plugins", "/api/plugin-center",
		"/api/audit", "/api/risk", "/api/insight",
		"/api/db", "/api/users", "/api/invites",
		"/api/settings", "/api/system", "/api/gaps", "/api/refine", "/api/refiner",
		"/api/notify_rules", "/api/notifications", "/api/release-notes",
		"/api/tasks", "/api/calendar", "/api/clients", "/api/history",
		"/api/global-search", "/api/search", "/api/library",
		"/api/manage", "/api/routes", "/api/bot", "/api/115-playback-guard",
		"/api/download-center", "/api/points", "/api/messages",
		"/gaps", "/requests_admin", "/subscriptions", "/content", "/insight", "/refine",
		"/settings", "/users_manage", "/plugins", "/audit",
	}, ",")

	cfg, err := config.LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "MH_CONFIG_DIR":
			return filepath.Join(tmp, "config"), true
		case "MH_LEGACY_UPSTREAM":
			return legacyUpstream.URL, true
		case "EMBY_HOST":
			return embyServer.URL, true
		case "EMBY_API_KEY":
			return secretEmbyKey, true
		case "MH_NOTIFY_DRY_RUN":
			return "true", true
		case "MH_STAGE2_DRY_RUN":
			return "true", true
		case "MH_STAGE3_DRY_RUN":
			return "true", true
		case "EP_PRIVATE_MODE":
			return "false", true
		case "EP_PLAYBACK_DB_SOURCE":
			return playbackSrc, true
		case "EP_PLAYBACK_DB_SNAPSHOT":
			return filepath.Join(tmp, "data", "playback-reporting.snapshot.db"), true
		case "LOCAL_AUTH_ENABLED":
			return "true", true
		case "LOCAL_ADMIN_USERNAME":
			return "admin", true
		case "LOCAL_ADMIN_PASSWORD":
			return secretAdminPass, true
		case "JWT_SECRET":
			return secretJWTSecret, true
		case "EP_PUBLIC_BASE_URL":
			return "https://portal.example.com", true
		case "MH_GO_TAKEOVER_PREFIXES":
			return takeoverPrefixes, true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("config.LoadWithLookup: %v", err)
	}
	cfg.TMDBAPIKey = secretTMDBKey
	cfg.CMSURL = cmsServer.URL
	cfg.CMSToken = secretCMSToken
	cfg.Cloud115Cookie = secret115Cookie
	cfg.QuarkCookie = secretQuarkCookie

	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})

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
		SourcePath:   cfg.PlaybackDBSource,
		SnapshotPath: cfg.PlaybackSnapshotPath,
		Interval:     time.Minute,
		Logger:       logger,
	})
	if _, err := syncer.SyncOnce(ctx); err != nil {
		t.Fatalf("playback sync: %v", err)
	}
	playbackReader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: cfg.PlaybackSnapshotPath})
	defer playbackReader.Close()

	bt := throttle.NewBatchThrottle(throttle.Config{BatchSize: 5, BatchCooldown: time.Minute})
	embyClient, err := emby.NewClientWithOptions(emby.Options{BaseURL: cfg.EmbyHost, APIKey: cfg.EmbyAPIKey, Logger: logger})
	if err != nil {
		t.Fatalf("emby client: %v", err)
	}
	cmsClient, err := cms.NewClientWithOptions(cms.Options{BaseURL: cfg.CMSURL, Token: cfg.CMSToken, Logger: logger})
	if err != nil {
		t.Fatalf("cms client: %v", err)
	}
	tmdbClient, err := tmdb.NewClientWithOptions(tmdb.Options{APIKey: cfg.TMDBAPIKey, BaseURL: tmdbServer.URL, Logger: logger})
	if err != nil {
		t.Fatalf("tmdb client: %v", err)
	}
	cloud115Client, err := cloud115.NewClientWithOptions(cloud115.Options{
		Cookie:   cfg.Cloud115Cookie,
		BaseURL:  cloud115Server.URL,
		Throttle: bt,
		DryRun:   true,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("cloud115 client: %v", err)
	}
	dryRunTrue := true
	quarkClient, err := quark.NewClientWithOptions(quark.Options{
		Cookie:  cfg.QuarkCookie,
		BaseURL: quarkServer.URL,
		DryRun:  &dryRunTrue,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("quark client: %v", err)
	}

	localAuthEnabled := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 dbMgr.MediaHub,
		JWTSecret:          cfg.JWTSecret,
		LocalAuthEnabled:   &localAuthEnabled,
		LocalAdminUsername: cfg.LocalAdminUsername,
		LocalAdminPassword: cfg.LocalAdminPassword,
		Logger:             logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	analyticsSvc := analytics.NewService(
		analytics.WithEmbyProvider(NewEmbyAnalyticsAdapter(embyClient)),
		analytics.WithPlaybackReader(NewPlaybackAnalyticsAdapter(playbackReader)),
		analytics.WithVersion("2.0.0-stage3"),
		analytics.WithPrincipalResolver(func(r *http.Request) (string, bool) {
			if p, ok := auth.PrincipalFromContext(r.Context()); ok && p != nil {
				return p.UserID, p.IsAdmin()
			}
			return "", false
		}),
	)
	notifySvc := notify.NewEngine(notify.Config{DryRun: true}, notify.Dependencies{Telemetry: dbMgr.Telemetry, Logger: logger})
	defer notifySvc.Close(ctx)
	opsSvc := ops.NewService(ops.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer), ops.WithLogger(logger))
	if err := opsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("ops EnsureSchema: %v", err)
	}

	communitySvc := community.NewService(
		community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		community.WithTMDBSearcher(NewTMDBCommunityAdapter(tmdbClient)),
		community.WithEmbyChecker(NewEmbyCommunityAdapter(embyClient, "https://emby.example.com")),
		community.WithMomoSearcher(mockMomoSearcher{}),
		community.WithPrivateMode(false),
		community.WithDryRun(true),
		community.WithLogger(logger),
	)
	if err := communitySvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("community EnsureSchema: %v", err)
	}
	var organizerDryRun atomic.Bool
	organizerDryRun.Store(true)
	communitySvc.StartFBZOrganizer(ctx, embyClient, func(context.Context) bool { return organizerDryRun.Load() })
	defer communitySvc.StopFBZOrganizer()

	pluginsSvc := plugins.NewService(
		plugins.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		plugins.WithSecretKey(authSvc.DeriveKey("plugins-config")),
		plugins.WithThrottle(bt),
		plugins.WithDryRun(true),
		plugins.WithBackupDir(cfg.BackupDir),
		plugins.WithEmbyRestarter(NewEmbyRestarterAdapter(embyClient, true)),
		plugins.WithQuarkClient(NewQuarkPluginAdapter(quarkClient, true)),
		plugins.WithCloud115Client(NewCloud115PluginAdapter(cloud115Client, true)),
		plugins.WithCMSClient(NewCMSPluginAdapter(cmsClient, true)),
		plugins.WithUserDirectory(NewEmbyUserDirAdapter(embyClient, true)),
		plugins.WithReportProvider(NewPlaybackReportAdapter(playbackReader)),
		plugins.WithLogger(logger),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins EnsureSchema: %v", err)
	}

	sysopsSvc := sysops.NewService(
		sysops.WithDBManager(NewDBManagerSysOpsAdapter(dbMgr)),
		sysops.WithEmbyProvider(NewEmbySysOpsAdapter(embyClient, true)),
		sysops.WithPlaybackProvider(NewPlaybackSysOpsAdapter(playbackReader)),
		sysops.WithBackupDir(cfg.BackupDir),
		sysops.WithDryRun(true),
		sysops.WithLogger(logger),
	)
	if err := sysopsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("sysops EnsureSchema: %v", err)
	}

	templateEngine := NewTemplateEngine(TemplateEngineOptions{
		AppVersion:   "2.0.0-stage3",
		TemplateDirs: []string{filepath.Join("..", "..", "frontend", "templates")},
	})
	strangler, err := NewStranglerProxy(cfg.LegacyUpstream, NewTakeoverPolicy(cfg.TakeoverPrefixes), logger)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}
	jq := queue.New(dbMgr.MediaHub, queue.Options{Concurrency: 1, Logger: logger})

	deps := Dependencies{
		Config:           cfg,
		DB:               dbMgr,
		Queue:            jq,
		Cloud115Throttle: bt,
		Strangler:        strangler,
		Logger:           logger,
		Build:            BuildInfo{Version: "2.0.0-stage3", Commit: "test", BuildTime: "2026-12-15T00:00:00Z"},
		StartedAt:        time.Now().UTC(),
		Emby:             embyClient,
		PlaybackSyncer:   syncer,
		Auth:             authSvc,
		Analytics:        analyticsSvc,
		Notify:           notifySvc,
		Templates:        templateEngine,
		CMS:              cmsClient,
		TMDB:             tmdbClient,
		Cloud115:         cloud115Client,
		Quark:            quarkClient,
		Ops:              opsSvc,
		Community:        communitySvc,
		Plugins:          pluginsSvc,
		SysOps:           sysopsSvc,
	}

	mainHandler := NewMainHandler(deps)
	portalHandler := NewPortalHandler(deps)

	// ---- 1. Verify /api/go/status (loopback-only, version alignment, schema 0004/0002, zero secret leaks) ----
	lanStatusReq := httptest.NewRequest(http.MethodGet, "/api/go/status", nil)
	lanStatusReq.RemoteAddr = "192.168.31.99:55555"
	lanStatusRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(lanStatusRR, lanStatusReq)
	if lanStatusRR.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback /api/go/status, got %d", lanStatusRR.Code)
	}

	statusReq := httptest.NewRequest(http.MethodGet, "/api/go/status", nil)
	statusReq.RemoteAddr = "127.0.0.1:41234"
	statusRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(statusRR, statusReq)
	if statusRR.Code != http.StatusOK {
		t.Fatalf("expected 200 for loopback /api/go/status, got %d: %s", statusRR.Code, statusRR.Body.String())
	}
	statusBody := statusRR.Body.String()
	for _, secret := range []string{secretEmbyKey, secretTMDBKey, secretCMSToken, secret115Cookie, secretQuarkCookie, secretAdminPass, secretJWTSecret} {
		if strings.Contains(statusBody, secret) {
			t.Fatalf("/api/go/status leaked secret %q", secret)
		}
	}
	var statusPayload map[string]any
	if err := json.Unmarshal(statusRR.Body.Bytes(), &statusPayload); err != nil {
		t.Fatalf("decode /api/go/status: %v", err)
	}
	buildMap := statusPayload["build"].(map[string]any)
	stage1Map := statusPayload["stage1"].(map[string]any)
	stage3Map := statusPayload["stage3"].(map[string]any)
	dbMap := statusPayload["databases"].(map[string]any)
	if buildMap["version"] != "2.0.0-stage3" || stage1Map["app_version"] != "2.0.0-stage3" {
		t.Fatalf("version mismatch: build=%v stage1=%v", buildMap["version"], stage1Map["app_version"])
	}
	if dbMap["mediahub"].(map[string]any)["schema_version"] != "0012" {
		t.Fatalf("expected mediahub schema_version=0012, got %v", dbMap["mediahub"])
	}
	if dbMap["telemetry"].(map[string]any)["schema_version"] != "0002" {
		t.Fatalf("expected telemetry schema_version=0002, got %v", dbMap["telemetry"])
	}
	if stage3Map["community_ready"] != true || stage3Map["plugins_ready"] != true || stage3Map["sysops_ready"] != true ||
		stage3Map["stage3_dry_run"] != true || stage3Map["quark_configured"] != true || stage3Map["plugin_count"].(float64) != 14 {
		t.Fatalf("unexpected stage3 status: %+v", stage3Map)
	}

	// ---- 2. Auth, RBAC, and CSRF enforcement on Main (:10307) ----
	for _, path := range []string{"/api/plugins", "/api/plugins/aiying/status", "/api/plugins/aiying/config", "/api/audit/logs", "/api/risk/status", "/api/db/health", "/api/users/list", "/api/manage/requests/list", "/api/manage/requests/fbz-sync/config", "/api/manage/requests/fbz-sync/status"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:41234"
		rr := httptest.NewRecorder()
		mainHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusUnauthorized || rr.Header().Get("X-MediaHub-Handler") != "go" {
			t.Fatalf("unauth GET %s expected 401 go, got %d (%q)", path, rr.Code, rr.Header().Get("X-MediaHub-Handler"))
		}
	}

	// Login as admin (local auth)
	loginBody, _ := json.Marshal(map[string]any{"username": "admin", "password": secretAdminPass, "auth_type": "local"})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	loginReq.RemoteAddr = "127.0.0.1:41234"
	loginReq.Header.Set("Content-Type", "application/json")
	loginRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(loginRR, loginReq)
	if loginRR.Code != http.StatusOK || len(loginRR.Result().Cookies()) == 0 {
		t.Fatalf("admin login failed: %d %s", loginRR.Code, loginRR.Body.String())
	}
	adminCookie := loginRR.Result().Cookies()[0]

	// Create non-admin session directly via authSvc
	userSess, err := authSvc.CreateSession(ctx, auth.SessionData{
		UserID:     "u-member",
		Username:   "member",
		Role:       "user",
		AuthSource: "emby",
	})
	if err != nil {
		t.Fatalf("CreateSession for member: %v", err)
	}
	userCookie := &http.Cookie{Name: auth.DefaultSessionCookieName, Value: userSess.ID}

	// Non-admin must get 403 on all Stage 3 admin endpoints
	for _, path := range []string{"/api/plugins", "/api/plugins/aiying/status", "/api/plugins/aiying/config", "/api/audit/logs", "/api/db/health", "/api/users/list", "/api/manage/requests/list", "/api/manage/requests/fbz-sync/config", "/api/manage/requests/fbz-sync/status"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:41234"
		req.AddCookie(userCookie)
		rr := httptest.NewRecorder()
		mainHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusForbidden {
			t.Fatalf("non-admin GET %s expected 403, got %d (%s)", path, rr.Code, rr.Body.String())
		}
	}

	// Local sub-admin (mediahub) permission matrix through the full Main router.
	const subAdminPass = "stage3-mediahub-pass"
	subHash, err := auth.HashPassword(subAdminPass)
	if err != nil {
		t.Fatalf("HashPassword sub-admin: %v", err)
	}
	if _, err := dbMgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO local_users (id, username, password_hash, role, is_enabled, permissions) VALUES (2, 'mediahub', ?, 'sub_admin', 1, ?)`,
		subHash, `["dashboard","content","insight","gaps","refine","requests_admin","requests_approve"]`); err != nil {
		t.Fatalf("seed mediahub local user: %v", err)
	}
	subLoginBody, _ := json.Marshal(map[string]any{"username": "mediahub", "password": subAdminPass, "auth_type": "local"})
	subLoginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(subLoginBody))
	subLoginReq.RemoteAddr = "127.0.0.1:41234"
	subLoginReq.Header.Set("Content-Type", "application/json")
	subLoginRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(subLoginRR, subLoginReq)
	if subLoginRR.Code != http.StatusOK || len(subLoginRR.Result().Cookies()) == 0 {
		t.Fatalf("mediahub login failed: %d %s", subLoginRR.Code, subLoginRR.Body.String())
	}
	subCookie := subLoginRR.Result().Cookies()[0]

	doSub := func(method, path, body string) *httptest.ResponseRecorder {
		var reader *strings.Reader
		if body != "" {
			reader = strings.NewReader(body)
		} else {
			reader = strings.NewReader("")
		}
		req := httptest.NewRequest(method, "http://127.0.0.1:10317"+path, reader)
		req.RemoteAddr = "127.0.0.1:41234"
		req.Header.Set("Origin", "http://127.0.0.1:10317")
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(subCookie)
		rr := httptest.NewRecorder()
		mainHandler.ServeHTTP(rr, req)
		return rr
	}

	// Authorized pages and PR#3 routes must not be 401/403/404/500.
	for _, path := range []string{
		"/api/dashboard/init",
		"/api/gaps/summary",
		"/api/manage/requests/list",
		"/api/manage/requests/fbz-sync/config",
		"/api/manage/requests/fbz-sync/status",
		"/api/manage/requests/ai/approvals",
		"/api/notify/rules",
		"/api/settings/public",
		"/api/users/directory",
		"/api/refine/health",
		"/api/insight/summary",
		"/api/release-notes",
		"/api/notifications",
	} {
		rr := doSub(http.MethodGet, path, "")
		if rr.Code != http.StatusOK {
			t.Fatalf("mediahub GET %s expected 200, got %d (%s)", path, rr.Code, rr.Body.String())
		}
	}
	if rr := doSub(http.MethodPost, "/api/manage/requests/fbz-sync/run", `{"dry_run":true}`); rr.Code != http.StatusOK {
		t.Fatalf("mediahub POST fbz-sync/run expected 200, got %d (%s)", rr.Code, rr.Body.String())
	}
	if rr := doSub(http.MethodPost, "/api/manage/requests/resources/search", `{"title":"Dune","limit":5}`); rr.Code != http.StatusOK {
		t.Fatalf("mediahub POST resources/search expected 200, got %d (%s)", rr.Code, rr.Body.String())
	}

	// Unauthorized admin surfaces must be strictly 403 for mediahub.
	for _, path := range []string{
		"/api/settings",
		"/api/settings/ai-llm",
		"/api/users",
		"/api/users/all",
		"/api/users/list",
		"/api/users/1",
		"/api/plugins",
		"/api/plugins/aiying/status",
		"/api/audit/logs",
		"/api/risk/status",
		"/api/db/health",
		"/api/system/logs",
		"/api/system/network_check",
		"/api/manage/users",
		"/api/routes",
		"/api/bot/settings",
		"/api/115-playback-guard",
		"/api/manage/requests/fbz-organizer/config",
		"/api/manage/requests/fbz-organizer/mappings",
	} {
		rr := doSub(http.MethodGet, path, "")
		if rr.Code != http.StatusForbidden {
			t.Fatalf("mediahub GET %s expected 403, got %d (%s)", path, rr.Code, rr.Body.String())
		}
	}
	if rr := doSub(http.MethodPost, "/api/manage/requests/fbz-organizer/scan", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("mediahub POST /api/manage/requests/fbz-organizer/scan expected 403, got %d", rr.Code)
	}
	if rr := doSub(http.MethodPost, "/api/settings", `{}`); rr.Code != http.StatusForbidden {
		t.Fatalf("mediahub POST /api/settings expected 403, got %d", rr.Code)
	}

	// Unauthorized pages are blocked for mediahub, authorized pages render.
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/gaps", http.StatusOK},
		{"/gaps?legacy=1", http.StatusOK},
		{"/subscriptions", http.StatusForbidden},
		{"/subscriptions?tab=gaps", http.StatusFound},
		{"/requests_admin", http.StatusOK},
		{"/subscriptions?tab=requests", http.StatusFound},
		{"/content", http.StatusOK},
		{"/insight", http.StatusFound},
		{"/refine", http.StatusOK},
		{"/settings", http.StatusForbidden},
		{"/users_manage", http.StatusForbidden},
		{"/plugins", http.StatusForbidden},
		{"/audit", http.StatusForbidden},
	} {
		rr := doSub(http.MethodGet, tc.path, "")
		if rr.Code != tc.want {
			t.Fatalf("mediahub GET page %s expected %d, got %d", tc.path, tc.want, rr.Code)
		}
	}

	// Permissions survive session refresh and remain readable through /api/auth/me.
	if rr := doSub(http.MethodPost, "/api/auth/refresh", ""); rr.Code != http.StatusOK {
		t.Fatalf("mediahub refresh expected 200, got %d (%s)", rr.Code, rr.Body.String())
	}
	meRR := doSub(http.MethodGet, "/api/auth/me", "")
	if meRR.Code != http.StatusOK {
		t.Fatalf("mediahub /api/auth/me expected 200, got %d", meRR.Code)
	}
	for _, perm := range []string{"dashboard", "content", "insight", "gaps", "refine", "requests_admin", "requests_approve"} {
		if !strings.Contains(meRR.Body.String(), `"`+perm+`"`) {
			t.Fatalf("mediahub /api/auth/me missing permission %q: %s", perm, meRR.Body.String())
		}
	}
	if strings.Contains(meRR.Body.String(), `"settings"`) {
		t.Fatalf("mediahub /api/auth/me unexpectedly includes settings: %s", meRR.Body.String())
	}

	// Every Aiying session/search operation must be mounted inside admin RBAC.
	for _, action := range []string{"config", "send_code", "verify_code", "import_telethon", "logout", "search"} {
		path := "/api/plugins/aiying/" + action
		for _, test := range []struct {
			cookie *http.Cookie
			code   int
		}{
			{nil, http.StatusUnauthorized}, {userCookie, http.StatusForbidden},
		} {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317"+path, strings.NewReader("{}"))
			req.Header.Set("Origin", "http://127.0.0.1:10317")
			if test.cookie != nil {
				req.AddCookie(test.cookie)
			}
			rr := httptest.NewRecorder()
			mainHandler.ServeHTTP(rr, req)
			if rr.Code != test.code {
				t.Fatalf("POST %s returned %d want %d", path, rr.Code, test.code)
			}
		}
	}

	// Cross-origin CSRF attack on Stage 3 admin POST must return 403
	csrfReq := httptest.NewRequest(http.MethodPost, "/api/plugins/quark115/submit", strings.NewReader(`{}`))
	csrfReq.Host = "127.0.0.1:10317"
	csrfReq.RemoteAddr = "127.0.0.1:41234"
	csrfReq.Header.Set("Origin", "https://evil.attacker.invalid")
	csrfReq.Header.Set("Content-Type", "application/json")
	csrfReq.AddCookie(adminCookie)
	csrfRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(csrfRR, csrfReq)
	if csrfRR.Code != http.StatusForbidden {
		t.Fatalf("expected 403 CSRF block, got %d (%s)", csrfRR.Code, csrfRR.Body.String())
	}

	const fbzBase = "/api/manage/requests/fbz-"
	for _, route := range []struct {
		method string
		path   string
		body   string
		admin  int
		verify string
	}{
		{http.MethodGet, "sync/config", "", http.StatusOK, ""},
		{http.MethodGet, "sync/status", "", http.StatusOK, ""},
		{http.MethodPost, "sync/config", `{"enabled":false}`, http.StatusOK, ""},
		{http.MethodPost, "sync/run", `{"dry_run":true}`, http.StatusOK, ""},
		{http.MethodGet, "organizer/config", "", http.StatusOK, `"enabled":false`},
		{http.MethodGet, "organizer/mappings", "", http.StatusOK, `"id":"intake"`},
		{http.MethodPost, "organizer/config", `{"mapping_id":"../other"}`, http.StatusBadRequest, ""},
		{http.MethodPost, "organizer/config", `{"mapping_id":"intake","debounce_seconds":5,"min_interval_seconds":30}`, http.StatusOK, `"mapping_id":"intake"`},
		{http.MethodPost, "organizer/scan", "{}", http.StatusConflict, ""},
		{http.MethodPost, "organizer/scan", "{}", http.StatusOK, `"job_id":"scan-1"`},
		{http.MethodGet, "organizer/config", "", http.StatusOK, `"last_job_id":"scan-1"`},
	} {
		organizerDryRun.Store(route.path != "organizer/scan" || route.admin != http.StatusOK)
		for _, test := range []struct {
			name   string
			router http.Handler
			cookie *http.Cookie
			origin string
			want   int
		}{
			{"admin", mainHandler, adminCookie, "http://127.0.0.1:10307", route.admin},
			{"anonymous", mainHandler, nil, "http://127.0.0.1:10307", http.StatusUnauthorized},
			{"non-admin", mainHandler, userCookie, "http://127.0.0.1:10307", http.StatusForbidden},
			{"portal", portalHandler, adminCookie, "http://127.0.0.1:10308", http.StatusNotFound},
			{"cross-origin", mainHandler, adminCookie, "https://untrusted.invalid", http.StatusForbidden},
		} {
			if route.method == http.MethodGet && test.name == "cross-origin" {
				continue
			}
			host := "http://127.0.0.1:10307"
			if test.name == "portal" {
				host = "http://127.0.0.1:10308"
			}
			req := httptest.NewRequest(route.method, host+fbzBase+route.path, strings.NewReader(route.body))
			req.Header.Set("Origin", test.origin)
			if test.cookie != nil {
				req.AddCookie(test.cookie)
			}
			rec := httptest.NewRecorder()
			test.router.ServeHTTP(rec, req)
			if rec.Code != test.want {
				t.Fatalf("FBZ %s %s %s: got %d want %d, %s", test.name, route.method, route.path, rec.Code, test.want, rec.Body)
			}
			if test.name == "admin" && !strings.Contains(rec.Body.String(), route.verify) {
				t.Fatalf("FBZ %s missing %s: %s", route.path, route.verify, rec.Body)
			}
			if route.path == "organizer/mappings" && strings.Contains(rec.Body.String(), "private-intake-path") {
				t.Fatalf("FBZ mapping leaked its source path: %s", rec.Body)
			}
		}
	}
	if organizerScans.Load() != 1 {
		t.Fatalf("expected exactly one authorized live organizer scan, got %d", organizerScans.Load())
	}
	restarted := community.NewService(community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer))
	restarted.StartFBZOrganizer(ctx, embyClient, func(context.Context) bool { return true })
	defer restarted.StopFBZOrganizer()
	restartedDeps := deps
	restartedDeps.Community = restarted
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10307"+fbzBase+"organizer/config", nil)
	req.AddCookie(adminCookie)
	restartedConfig := httptest.NewRecorder()
	NewMainHandler(restartedDeps).ServeHTTP(restartedConfig, req)
	if restartedConfig.Code != http.StatusOK || !strings.Contains(restartedConfig.Body.String(),
		`"config":{"enabled":false,"mapping_id":"intake","debounce_seconds":5,"min_interval_seconds":30}`) {
		t.Fatalf("organizer config did not survive restart: %d %s", restartedConfig.Code, restartedConfig.Body)
	}
	pageReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10307/requests_admin", nil)
	pageReq.RemoteAddr = "127.0.0.1:50000"
	pageReq.Header.Set("Accept", "text/html")
	pageReq.AddCookie(adminCookie)
	page := httptest.NewRecorder()
	mainHandler.ServeHTTP(page, pageReq)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "FBZ 求片自动联动") {
		t.Fatalf("admin FBZ auto-sync bar did not render: %d", page.Code)
	}
	if !strings.Contains(page.Body.String(), "'检验'") {
		t.Errorf("admin FBZ auto-sync bar missing verify button")
	}

	// ---- 3. Portal (:10308) physical isolation + user portal routes ----
	for _, blocked := range []string{
		"/api/plugins", "/api/plugins/quark115/status", "/api/audit/logs", "/api/risk/status",
		"/api/insight/summary", "/api/db/health", "/api/db/restore",
		"/api/users/list", "/api/invites/list",
		"/api/manage/requests/list", "/api/manage/announcements", "/api/manage/feedback",
		"/api/go/status", "/healthz",
	} {
		req := httptest.NewRequest(http.MethodGet, blocked, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.AddCookie(adminCookie)
		rr := httptest.NewRecorder()
		portalHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("portal %s expected 404 isolation block, got %d", blocked, rr.Code)
		}
	}

	// Public read-only portal endpoints return 200 go; removed Web user portal endpoints return 404.
	for _, pub := range []string{"/api/announcements", "/api/requests/search?q=Dune"} {
		req := httptest.NewRequest(http.MethodGet, pub, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("X-Forwarded-Proto", "https")
		rr := httptest.NewRecorder()
		portalHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK || rr.Header().Get("X-MediaHub-Handler") != "go" {
			t.Fatalf("portal GET %s expected 200 go, got %d (%q) body=%s", pub, rr.Code, rr.Header().Get("X-MediaHub-Handler"), rr.Body.String())
		}
	}
	for _, removed := range []string{"/request", "/request_login", "/api/requests/list", "/api/requests/code-search?code=ABP-123"} {
		req := httptest.NewRequest(http.MethodGet, removed, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("X-Forwarded-Proto", "https")
		rr := httptest.NewRecorder()
		portalHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("portal GET removed %s expected 404, got %d body=%s", removed, rr.Code, rr.Body.String())
		}
	}

	// Portal user authenticated routes: 401 when anonymous, 200 when logged in
	unauthFB := httptest.NewRequest(http.MethodPost, "/api/user/feedback/submit", strings.NewReader(`{"item_name":"Dune","issue_type":"subtitle","description":"need sub"}`))
	unauthFB.RemoteAddr = "127.0.0.1:50000"
	unauthFB.Header.Set("X-Forwarded-Proto", "https")
	unauthFB.Header.Set("Content-Type", "application/json")
	unauthFBRR := httptest.NewRecorder()
	portalHandler.ServeHTTP(unauthFBRR, unauthFB)
	if unauthFBRR.Code != http.StatusUnauthorized {
		t.Fatalf("portal unauth POST /api/user/feedback/submit expected 401, got %d", unauthFBRR.Code)
	}

	authFB := httptest.NewRequest(http.MethodPost, "/api/user/feedback/submit", strings.NewReader(`{"item_name":"Dune","issue_type":"subtitle","description":"need sub"}`))
	authFB.Host = "portal.example.com"
	authFB.RemoteAddr = "127.0.0.1:50000"
	authFB.Header.Set("X-Forwarded-Proto", "https")
	authFB.Header.Set("Origin", "https://portal.example.com")
	authFB.Header.Set("Content-Type", "application/json")
	authFB.AddCookie(userCookie)
	authFBRR := httptest.NewRecorder()
	portalHandler.ServeHTTP(authFBRR, authFB)
	if authFBRR.Code != http.StatusOK && authFBRR.Code != http.StatusCreated {
		t.Fatalf("portal user POST /api/user/feedback/submit expected 200/201, got %d: %s", authFBRR.Code, authFBRR.Body.String())
	}

	// Portal user inbox via /api/user/messages/inbox alias (allowed by 23-prefix PortalAllowlist)
	inboxReq := httptest.NewRequest(http.MethodGet, "/api/user/messages/inbox", nil)
	inboxReq.RemoteAddr = "127.0.0.1:50000"
	inboxReq.Header.Set("X-Forwarded-Proto", "https")
	inboxReq.AddCookie(userCookie)
	inboxRR := httptest.NewRecorder()
	portalHandler.ServeHTTP(inboxRR, inboxReq)
	if inboxRR.Code != http.StatusOK || inboxRR.Header().Get("X-MediaHub-Handler") != "go" {
		t.Fatalf("portal GET /api/user/messages/inbox expected 200 go, got %d (%q): %s", inboxRR.Code, inboxRR.Header().Get("X-MediaHub-Handler"), inboxRR.Body.String())
	}

	// Portal user profile stats must be mounted on :10308 without exposing admin analytics routes.
	for _, p := range []string{
		"/api/stats/user_details?user_id=u-member",
		"/api/stats/badges?user_id=u-member",
		"/api/stats/trend?dimension=day&user_id=u-member",
		"/api/stats/poster_data?user_id=u-member",
	} {
		statsReq := httptest.NewRequest(http.MethodGet, p, nil)
		statsReq.RemoteAddr = "127.0.0.1:50000"
		statsReq.Header.Set("X-Forwarded-Proto", "https")
		statsReq.AddCookie(userCookie)
		statsRR := httptest.NewRecorder()
		portalHandler.ServeHTTP(statsRR, statsReq)
		if statsRR.Code != http.StatusOK || statsRR.Header().Get("X-MediaHub-Handler") != "go" {
			t.Fatalf("portal GET %s expected 200 go, got %d (%q): %s", p, statsRR.Code, statsRR.Header().Get("X-MediaHub-Handler"), statsRR.Body.String())
		}
	}

	unauthStatsReq := httptest.NewRequest(http.MethodGet, "/api/stats/user_details?user_id=u-member", nil)
	unauthStatsReq.RemoteAddr = "127.0.0.1:50000"
	unauthStatsReq.Header.Set("X-Forwarded-Proto", "https")
	unauthStatsRR := httptest.NewRecorder()
	portalHandler.ServeHTTP(unauthStatsRR, unauthStatsReq)
	if unauthStatsRR.Code != http.StatusUnauthorized || unauthStatsRR.Header().Get("X-MediaHub-Handler") != "go" {
		t.Fatalf("portal unauth GET /api/stats/user_details expected 401 go, got %d (%q): %s", unauthStatsRR.Code, unauthStatsRR.Header().Get("X-MediaHub-Handler"), unauthStatsRR.Body.String())
	}

	// ---- 4. Plugins: removed plugins absent from list & return 404 + encrypted config at rest + DryRun ----
	listPlugReq := httptest.NewRequest(http.MethodGet, "/api/plugins", nil)
	listPlugReq.Host = "127.0.0.1:10317"
	listPlugReq.RemoteAddr = "127.0.0.1:41234"
	listPlugReq.AddCookie(adminCookie)
	listPlugRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(listPlugRR, listPlugReq)
	if listPlugRR.Code != http.StatusOK {
		t.Fatalf("GET /api/plugins failed: %d (%s)", listPlugRR.Code, listPlugRR.Body.String())
	}
	for _, removedID := range []string{"emby_restart", "smart_collections", "re0_to_fcloudpan"} {
		if strings.Contains(listPlugRR.Body.String(), `"`+removedID+`"`) {
			t.Fatalf("GET /api/plugins must not contain removed plugin %q: %s", removedID, listPlugRR.Body.String())
		}
	}
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/plugins/re0_to_fcloudpan/enable"},
		{http.MethodPost, "/api/plugins/emby_restart/enable"},
		{http.MethodPost, "/api/plugins/smart_collections/enable"},
		{http.MethodGet, "/api/plugin-center/panels/emby_restart"},
		{http.MethodGet, "/api/plugin-center/panels/smart_collections"},
		{http.MethodGet, "/api/plugin-center/panels/re0_to_fcloudpan"},
	} {
		rmReq := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		rmReq.Host = "127.0.0.1:10317"
		rmReq.RemoteAddr = "127.0.0.1:41234"
		rmReq.Header.Set("Origin", "http://127.0.0.1:10317")
		rmReq.AddCookie(adminCookie)
		rmRR := httptest.NewRecorder()
		mainHandler.ServeHTTP(rmRR, rmReq)
		if rmRR.Code != http.StatusNotFound {
			t.Fatalf("expected 404 on removed plugin endpoint %s %s, got %d (%s)", tc.method, tc.path, rmRR.Code, rmRR.Body.String())
		}
	}
	// Without legacy strangler proxy, removed plugin sub-routes cleanly return 404 from Go router.
	standaloneDeps := deps
	standaloneDeps.Strangler = nil
	standaloneHandler := NewMainHandler(standaloneDeps)
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/plugins/emby_restart/status"},
		{http.MethodPost, "/api/plugins/emby_restart/trigger"},
		{http.MethodGet, "/api/plugins/smart_collections/list"},
		{http.MethodGet, "/api/plugins/smart_collections/collection/1"},
	} {
		rmReq := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		rmReq.Host = "127.0.0.1:10317"
		rmReq.RemoteAddr = "127.0.0.1:41234"
		rmReq.Header.Set("Origin", "http://127.0.0.1:10317")
		rmReq.AddCookie(adminCookie)
		rmRR := httptest.NewRecorder()
		standaloneHandler.ServeHTTP(rmRR, rmReq)
		if rmRR.Code != http.StatusNotFound {
			t.Fatalf("expected 404 on standalone Go router for %s %s, got %d (%s)", tc.method, tc.path, rmRR.Code, rmRR.Body.String())
		}
	}

	// Save sensitive plugin config -> verify encrypted in DB and redacted in GET
	saveCfgBody, _ := json.Marshal(map[string]any{"cookie": secretPluginToken, "auto_checkin": true})
	saveCfgReq := httptest.NewRequest(http.MethodPost, "/api/plugins/hdhive/config", bytes.NewReader(saveCfgBody))
	saveCfgReq.Host = "127.0.0.1:10317"
	saveCfgReq.RemoteAddr = "127.0.0.1:41234"
	saveCfgReq.Header.Set("Origin", "http://127.0.0.1:10317")
	saveCfgReq.Header.Set("Content-Type", "application/json")
	saveCfgReq.AddCookie(adminCookie)
	saveCfgRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(saveCfgRR, saveCfgReq)
	if saveCfgRR.Code != http.StatusOK {
		t.Fatalf("save hdhive config failed: %d %s", saveCfgRR.Code, saveCfgRR.Body.String())
	}
	if strings.Contains(saveCfgRR.Body.String(), secretPluginToken) {
		t.Fatalf("save hdhive config response leaked plaintext secret")
	}
	var rawCfgJSON string
	if err := dbMgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT config_json FROM plugin_configs WHERE plugin_id = 'hdhive'`).Scan(&rawCfgJSON); err != nil {
		t.Fatalf("read plugin_configs: %v", err)
	}
	if strings.Contains(rawCfgJSON, secretPluginToken) || !strings.Contains(rawCfgJSON, "enc:v1:") {
		t.Fatalf("expected encrypted plugin_configs at rest without plaintext secret, got %s", rawCfgJSON)
	}

	// Trigger DryRun-protected mutating endpoints across Plugins & SysOps
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/plugins/quark115/submit", `{"share_url":"https://pan.quark.cn/s/abc12345","target_cid":"0","dry_run":false}`},
		{"/api/risk/check", `{"dry_run":false}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Host = "127.0.0.1:10317"
		req.RemoteAddr = "127.0.0.1:41234"
		req.Header.Set("Origin", "http://127.0.0.1:10317")
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(adminCookie)
		rr := httptest.NewRecorder()
		mainHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("POST %s expected 200 in DryRun mode, got %d: %s", tc.path, rr.Code, rr.Body.String())
		}
	}
	if got := destructiveCalls.Load(); got != 0 {
		t.Fatalf("expected 0 destructive upstream calls under Stage3DryRun=true, got %d", got)
	}

	// ---- 5. Path traversal defense on user_backup & /api/db/restore ----
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/plugins/user_backup/restore", `{"filename":"../../etc/passwd","confirm":true}`},
		{"/api/db/restore", `{"db":"mediahub","filename":"../mediahub.db","confirm":true}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Host = "127.0.0.1:10317"
		req.RemoteAddr = "127.0.0.1:41234"
		req.Header.Set("Origin", "http://127.0.0.1:10317")
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(adminCookie)
		rr := httptest.NewRecorder()
		mainHandler.ServeHTTP(rr, req)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("traversal POST %s expected 400, got %d: %s", tc.path, rr.Code, rr.Body.String())
		}
	}

	// ---- 6. Live SQLite hot backup + health check ----
	bakReq := httptest.NewRequest(http.MethodPost, "/api/db/backup", strings.NewReader(`{"db":"mediahub"}`))
	bakReq.Host = "127.0.0.1:10317"
	bakReq.RemoteAddr = "127.0.0.1:41234"
	bakReq.Header.Set("Origin", "http://127.0.0.1:10317")
	bakReq.Header.Set("Content-Type", "application/json")
	bakReq.AddCookie(adminCookie)
	bakRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(bakRR, bakReq)
	if bakRR.Code != http.StatusOK {
		t.Fatalf("POST /api/db/backup failed: %d %s", bakRR.Code, bakRR.Body.String())
	}

	healthReq := httptest.NewRequest(http.MethodGet, "/api/db/health", nil)
	healthReq.RemoteAddr = "127.0.0.1:41234"
	healthReq.AddCookie(adminCookie)
	healthRR := httptest.NewRecorder()
	mainHandler.ServeHTTP(healthRR, healthReq)
	if healthRR.Code != http.StatusOK || !strings.Contains(healthRR.Body.String(), `"quick_check":"ok"`) {
		t.Fatalf("GET /api/db/health expected quick_check=ok, got %d: %s", healthRR.Code, healthRR.Body.String())
	}

	// ---- 7. EP_PRIVATE_MODE=true disables points/lottery with 404 ----
	privCommunity := community.NewService(
		community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		community.WithPrivateMode(true),
		community.WithDryRun(true),
	)
	privDeps := deps
	privDeps.Community = privCommunity
	privPortal := NewPortalHandler(privDeps)
	for _, p := range []string{"/api/points/balance", "/api/lottery/info"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.AddCookie(userCookie)
		rr := httptest.NewRecorder()
		privPortal.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("EP_PRIVATE_MODE=true GET %s expected 404, got %d", p, rr.Code)
		}
	}

	// ---- 8. Fail-closed 503 when deps.Auth == nil ----
	noAuthDeps := deps
	noAuthDeps.Auth = nil
	noAuthMain := NewMainHandler(noAuthDeps)
	for _, p := range []string{"/api/plugins", "/api/audit/logs", "/api/manage/requests/list", "/api/announcements"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.RemoteAddr = "127.0.0.1:41234"
		rr := httptest.NewRecorder()
		noAuthMain.ServeHTTP(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("Auth==nil GET %s expected 503 fail-closed, got %d", p, rr.Code)
		}
	}
}
