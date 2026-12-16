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
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/cms"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/gateway/tmdb"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/playback"
	"mediahub-go/internal/platform/queue"
	"mediahub-go/internal/platform/throttle"
	"mediahub-go/migrations"
)

func TestStage2EndToEndWiringAuthPortalAndDryRunIntegration(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// Track any mutating outbound calls (MUST stay 0 under Stage2DryRun=true).
	var destructiveCalls atomic.Int64

	// 1. Mock legacy upstream (:10307)
	legacyUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("legacy-upstream:" + r.URL.Path))
	}))
	defer legacyUpstream.Close()

	// 2. Mock Emby server
	embyServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/System/Ping":
			_, _ = w.Write([]byte(`"Emby Server"`))
		case "/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "u-admin", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}},
				{"Id": "u-victim", "Name": "victim", "Policy": map[string]any{"IsAdministrator": false}},
			})
		case "/Library/VirtualFolders":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Name": "Movies", "ItemId": "lib-1", "CollectionType": "movies"},
			})
		case "/Items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{
						"Id":             "m-101",
						"Name":           "Interstellar",
						"Type":           "Movie",
						"ParentId":       "lib-1",
						"ProductionYear": 2014,
						"PremiereDate":   time.Now().UTC().Format("2006-01-02") + "T00:00:00Z",
						"ProviderIds":    map[string]string{"Tmdb": "157336"},
						"Path":           "/media/115/Movies/Interstellar/Interstellar.2160p.strm",
					},
					{
						"Id":             "m-102",
						"Name":           "Interstellar",
						"Type":           "Movie",
						"ParentId":       "lib-1",
						"ProductionYear": 2014,
						"PremiereDate":   time.Now().UTC().Format("2006-01-02") + "T00:00:00Z",
						"ProviderIds":    map[string]string{"Tmdb": "157336"},
						"Path":           "/media/115/Archive/Interstellar/Interstellar.1080p.strm",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer embyServer.Close()

	// 3. Mock qBittorrent downloader (delete endpoint MUST NOT be hit in DryRun=true)
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/version":
			_, _ = w.Write([]byte("v4.6.5"))
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"hash":          "deadbeef1111",
					"name":          "FakeInstaller.exe",
					"state":         "stalledDL",
					"progress":      0.0,
					"size":          1048576,
					"downloaded":    0,
					"dlspeed":       0,
					"num_seeds":     0,
					"num_leechs":    0,
					"save_path":     "/downloads/test",
					"added_on":      time.Now().UTC().Add(-2 * time.Hour).Unix(),
					"completion_on": 0,
				},
			})
		case "/api/v2/torrents/delete":
			destructiveCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbServer.Close()

	// 4. Mock external gateways (115 / CMS / TMDB / MoviePilot); mutations must NEVER be called.
	cloud115Guard := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && (r.URL.Path == "/files" || r.URL.Path == "/files/search") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": []map[string]any{
					{"fid": "f-101", "cid": "cid-movies", "n": "Interstellar.2160p.mkv", "s": 1000000},
					{"fid": "f-102", "cid": "cid-archive", "n": "Interstellar.1080p.mkv", "s": 500000},
				},
			})
			return
		}
		destructiveCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer cloud115Guard.Close()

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
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	defer tmdbServer.Close()

	mpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	}))
	defer mpServer.Close()

	playbackSrc := filepath.Join(tmp, "playback_reporting.db")
	createTestPlaybackDB(t, playbackSrc)

	const (
		secretEmbyKey    = "stage2-secret-emby-key"
		secretTMDBKey    = "stage2-secret-tmdb-key"
		secretCMSToken   = "stage2-secret-cms-token"
		secretMPToken    = "stage2-secret-mp-token"
		secret115Cookie  = "UID=999_A1_1;CID=secretcid999;SEID=secretseid999"
		secretAdminPass  = "stage2-super-admin-pass"
		secretJWTSecret  = "0123456789abcdef0123456789abcdef"
		secretQBPassword = "stage2-secret-qb-password"
	)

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
			return "/api/stats,/api/dashboard,/api/history/recent,/api/auth,/api/notify,/api/v1/webhook,/api/gaps,/api/dedupe,/api/refiner,/api/download-center,/api/system/transfer-settings,/api/115-playback-guard,/api/manage/115-binding,/api/user/115-binding,/api/calendar/weekly,/api/search,/api/tasks", true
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
	cfg.MoviePilotURL = mpServer.URL
	cfg.MoviePilotToken = secretMPToken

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
		BaseURL:  cloud115Guard.URL,
		Throttle: bt,
		DryRun:   true,
		Logger:   logger,
	})
	if err != nil {
		t.Fatalf("cloud115 client: %v", err)
	}
	mpClient, err := moviepilot.NewClientWithOptions(moviepilot.Options{BaseURL: cfg.MoviePilotURL, Token: cfg.MoviePilotToken, Logger: logger})
	if err != nil {
		t.Fatalf("moviepilot client: %v", err)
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

	syncer := playback.NewSnapshotSyncer(playback.SyncerConfig{
		SourcePath:   cfg.PlaybackDBSource,
		SnapshotPath: cfg.PlaybackSnapshotPath,
		Interval:     cfg.PlaybackSnapshotInterval,
		Logger:       logger,
	})
	_, _ = syncer.SyncOnce(ctx)
	pbReader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: cfg.PlaybackSnapshotPath})
	defer pbReader.Close()

	analyticsSvc := analytics.NewService(
		analytics.WithEmbyProvider(NewEmbyAnalyticsAdapter(embyClient)),
		analytics.WithPlaybackReader(NewPlaybackAnalyticsAdapter(pbReader)),
		analytics.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
	)
	notifySvc := notify.NewEngine(notify.Config{DryRun: true}, notify.Dependencies{Telemetry: dbMgr.Telemetry, Logger: logger})
	defer notifySvc.Close(context.Background())

	stage2DryRun := cfg.Stage2DryRun || cfg.NotifyDryRun
	librarySvc := library.NewService(
		library.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		library.WithEmbyClient(NewEmbyLibraryAdapter(embyClient)),
		library.WithTMDBClient(NewTMDBLibraryAdapter(tmdbClient)),
		library.WithCMSClient(NewCMSLibraryAdapter(cmsClient, stage2DryRun)),
		library.WithCloud115Client(NewCloud115LibraryAdapter(cloud115Client, stage2DryRun)),
		library.WithLocalFileOps(NewSafeLocalFileOps(stage2DryRun)),
		library.WithDryRun(stage2DryRun),
		library.WithLogger(logger),
	)
	if err := librarySvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("librarySvc.EnsureSchema: %v", err)
	}

	ingestionSvc := ingestion.NewService(
		ingestion.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		ingestion.WithTelemetryDB(dbMgr.Telemetry.Reader, dbMgr.Telemetry.Writer),
		ingestion.WithSecretKey([]byte(cfg.JWTSecret)),
		ingestion.WithDownloader(NewDownloaderAdapter(stage2DryRun)),
		ingestion.WithDownloadClients(ingestion.DownloadClientConfig{
			ID:         1,
			Name:       "TestQB",
			ClientType: "qbittorrent",
			BaseURL:    qbServer.URL,
			Username:   "qbuser",
			Password:   secretQBPassword,
			Enabled:    true,
			IsDefault:  true,
		}),
		ingestion.WithTransferTester(NewTransferTesterAdapter()),
		ingestion.WithThrottle(bt),
		ingestion.WithDryRun(stage2DryRun),
		ingestion.WithInitialTransferSettings(ingestion.TransferSettings{
			DefaultBackend:    "115",
			Cloud115Enabled:   true,
			Cloud115Cookie:    secret115Cookie,
			CMSEnabled:        true,
			CMSBaseURL:        cmsServer.URL,
			CMSAPIToken:       secretCMSToken,
			MoviePilotEnabled: true,
			MoviePilotBaseURL: mpServer.URL,
			MoviePilotToken:   secretMPToken,
		}),
		ingestion.WithLogger(logger),
	)
	if err := ingestionSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("ingestionSvc.EnsureSchema: %v", err)
	}

	opsSvc := ops.NewService(
		ops.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		ops.WithEmbyUsers(NewEmbyUsersAdapter(embyClient)),
		ops.WithCalendarProvider(NewOpsCalendarAdapter(embyClient)),
		ops.WithSearchProvider("emby", NewEmbySearchAdapter(embyClient)),
		ops.WithSearchProvider("tmdb", NewTMDBSearchAdapter(tmdbClient)),
		ops.WithPrincipalResolver(func(r *http.Request) (*auth.Principal, bool) {
			return auth.PrincipalFromContext(r.Context())
		}),
		ops.WithLogger(logger),
	)
	if err := opsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("opsSvc.EnsureSchema: %v", err)
	}

	// Seed a dedupe result & a 115 user binding for victim & bob so isolation and dry-run execute can be verified.
	if err := dbMgr.MediaHub.Writer.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := opsSvc.UpsertUser115Binding(ctx, ops.User115Binding{
		UserID:   "victim",
		Username: "victim",
		Bound:    true,
		UID115:   "victim-115-uid",
	}); err != nil {
		t.Fatalf("seed victim binding: %v", err)
	}

	policy := NewTakeoverPolicy(cfg.TakeoverPrefixes)
	strangler, err := NewStranglerProxy(cfg.LegacyUpstream, policy, logger)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}

	if strings.TrimSpace(cfg.AppVersion) == "" {
		cfg.AppVersion = "2.0.0-stage2"
	}
	tplEngine := NewTemplateEngine(TemplateEngineOptions{
		EmbyHost:   cfg.EmbyHost,
		AppVersion: cfg.AppVersion,
	})

	deps := Dependencies{
		Config:           cfg,
		DB:               dbMgr,
		Queue:            queue.New(dbMgr.MediaHub, queue.Options{Concurrency: 1}),
		Cloud115Throttle: bt,
		Strangler:        strangler,
		Logger:           logger,
		Build:            BuildInfo{Version: "2.0.0-stage2", Commit: "test", BuildTime: "now"},
		StartedAt:        time.Now().UTC(),
		Emby:             embyClient,
		PlaybackSyncer:   syncer,
		Auth:             authSvc,
		Analytics:        analyticsSvc,
		Notify:           notifySvc,
		Templates:        tplEngine,
		CMS:              cmsClient,
		TMDB:             tmdbClient,
		Cloud115:         cloud115Client,
		MoviePilot:       mpClient,
		Library:          librarySvc,
		Ingestion:        ingestionSvc,
		Ops:              opsSvc,
	}

	mainHandler := NewMainHandler(deps)
	portalHandler := NewPortalHandler(deps)

	// 1. /api/go/status: schema 0003, stage2 all ready, zero secret leaks.
	rec := httptest.NewRecorder()
	statusReq := httptest.NewRequest(http.MethodGet, "/api/go/status", nil)
	statusReq.RemoteAddr = "127.0.0.1:45678"
	mainHandler.ServeHTTP(rec, statusReq)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on /api/go/status, got %d header=%q body=%s", rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
	}
	statusBody := rec.Body.String()
	for _, secret := range []string{secretEmbyKey, secretTMDBKey, secretCMSToken, secretMPToken, secret115Cookie, secretAdminPass, secretJWTSecret, secretQBPassword, "secretcid999", "secretseid999"} {
		if strings.Contains(statusBody, secret) {
			t.Fatalf("/api/go/status leaked secret %q", secret)
		}
	}
	var statusPayload struct {
		Build struct {
			Version string `json:"version"`
		} `json:"build"`
		Databases struct {
			MediaHub  struct{ SchemaVersion string `json:"schema_version"` } `json:"mediahub"`
			Telemetry struct{ SchemaVersion string `json:"schema_version"` } `json:"telemetry"`
		} `json:"databases"`
		Stage1 struct {
			AppVersion string `json:"app_version"`
		} `json:"stage1"`
		Stage2 struct {
			LibraryReady         bool `json:"library_ready"`
			IngestionReady       bool `json:"ingestion_ready"`
			OpsReady             bool `json:"ops_ready"`
			Stage2DryRun         bool `json:"stage2_dry_run"`
			CMSConfigured        bool `json:"cms_configured"`
			TMDBConfigured       bool `json:"tmdb_configured"`
			Cloud115Configured   bool `json:"cloud115_configured"`
			MoviePilotConfigured bool `json:"moviepilot_configured"`
		} `json:"stage2"`
	}
	if err := json.Unmarshal([]byte(statusBody), &statusPayload); err != nil {
		t.Fatalf("unmarshal /api/go/status: %v", err)
	}
	if statusPayload.Databases.MediaHub.SchemaVersion != "0004" || statusPayload.Databases.Telemetry.SchemaVersion != "0002" {
		t.Fatalf("expected mh=0004 tel=0002, got %+v", statusPayload.Databases)
	}
	if statusPayload.Stage1.AppVersion != "2.0.0-stage2" || statusPayload.Build.Version != "2.0.0-stage2" {
		t.Fatalf("expected aligned stage1.app_version and build.version = 2.0.0-stage2, got stage1=%q build=%q", statusPayload.Stage1.AppVersion, statusPayload.Build.Version)
	}
	if !statusPayload.Stage2.LibraryReady || !statusPayload.Stage2.IngestionReady || !statusPayload.Stage2.OpsReady ||
		!statusPayload.Stage2.Stage2DryRun || !statusPayload.Stage2.CMSConfigured || !statusPayload.Stage2.TMDBConfigured ||
		!statusPayload.Stage2.Cloud115Configured || !statusPayload.Stage2.MoviePilotConfigured {
		t.Fatalf("expected all stage2 flags true, got %+v", statusPayload.Stage2)
	}

	// 2. Negative Security: unauthenticated requests to Stage 2 routes return 401.
	unauthPaths := []string{
		"/api/gaps/summary",
		"/api/dedupe/results",
		"/api/refiner/health",
		"/api/download-center/status",
		"/api/system/transfer-settings",
		"/api/manage/115-binding/status",
		"/api/tasks",
		"/api/user/115-binding/status",
	}
	for _, p := range unauthPaths {
		rec = httptest.NewRecorder()
		mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusUnauthorized || rec.Header().Get(HandlerHeader) != "go" {
			t.Fatalf("expected 401 go on unauthenticated GET %s, got %d header=%q body=%s", p, rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
		}
	}

	// Login as admin and as non-admin user bob.
	adminCookie := mustLoginSessionCookie(t, mainHandler, "admin", secretAdminPass)
	if _, err := authSvc.CreateLocalUser(ctx, "bob", "bob-pass-12345", "user", true); err != nil {
		t.Fatalf("CreateLocalUser bob: %v", err)
	}
	bobCookie := mustLoginSessionCookie(t, mainHandler, "bob", "bob-pass-12345")

	// 3. Non-admin user accessing admin Stage 2 routes receives 403 Forbidden.
	adminOnlyPaths := []string{
		"/api/gaps/summary",
		"/api/dedupe/results",
		"/api/refiner/health",
		"/api/download-center/status",
		"/api/system/transfer-settings",
		"/api/manage/115-binding/status",
		"/api/tasks",
	}
	for _, p := range adminOnlyPaths {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.AddCookie(bobCookie)
		mainHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin on GET %s, got %d body=%s", p, rec.Code, rec.Body.String())
		}
	}

	// 4. Non-admin accessing /api/user/115-binding/status?user_id=victim returns 200 strictly bound to bob (never leaks victim).
	rec = httptest.NewRecorder()
	userBindReq := httptest.NewRequest(http.MethodGet, "/api/user/115-binding/status?user_id=victim", nil)
	userBindReq.AddCookie(bobCookie)
	mainHandler.ServeHTTP(rec, userBindReq)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on /api/user/115-binding/status, got %d body=%s", rec.Code, rec.Body.String())
	}
	var bobBindStatus ops.User115StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &bobBindStatus); err != nil {
		t.Fatalf("unmarshal user 115 status: %v", err)
	}
	if strings.Contains(rec.Body.String(), "victim") || bobBindStatus.UserID == "" || bobBindStatus.Username != "bob" {
		t.Fatalf("/api/user/115-binding/status MUST bind strictly to bob and never leak victim: %+v raw=%s", bobBindStatus, rec.Body.String())
	}

	// 5. Cross-origin POST /api/dedupe/execute with Cookie and no same-origin Origin returns 403 csrf_failed.
	csrfReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/dedupe/execute", strings.NewReader(`{"dry_run":true,"actions":[]}`))
	csrfReq.AddCookie(adminCookie)
	csrfReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, csrfReq)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "csrf_failed") {
		t.Fatalf("expected 403 csrf_failed on POST /api/dedupe/execute without Origin, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 6. 10308 Portal isolation: admin paths return 404; /api/calendar/weekly with X-Forwarded-Proto: https returns 200 go.
	portalBlocked := []string{
		"/api/gaps/summary",
		"/api/dedupe/results",
		"/api/refiner/health",
		"/api/download-center/status",
		"/api/manage/115-binding/status",
		"/api/tasks",
	}
	for _, p := range portalBlocked {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308"+p, nil)
		req.RemoteAddr = "127.0.0.1:51234"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.AddCookie(adminCookie)
		portalHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 on Portal for %s, got %d body=%s", p, rec.Code, rec.Body.String())
		}
	}

	rec = httptest.NewRecorder()
	calPortalReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/api/calendar/weekly", nil)
	calPortalReq.RemoteAddr = "127.0.0.1:51234"
	calPortalReq.Header.Set("X-Forwarded-Proto", "https")
	portalHandler.ServeHTTP(rec, calPortalReq)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on Portal /api/calendar/weekly, got %d header=%q body=%s", rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
	}

	// 7. Strangler transparent fallback: unimplemented sub-path under taken-over prefix falls back to legacy-proxy.
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gaps/ai-import/status", nil))
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "legacy-proxy" || rec.Body.String() != "legacy-upstream:/api/gaps/ai-import/status" {
		t.Fatalf("expected 200 legacy-proxy on /api/gaps/ai-import/status, got %d header=%q body=%s", rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
	}

	// 8. Admin authenticated end-to-end checks on all Stage 2 endpoints.
	adminGetEndpoints := []string{
		"/api/gaps/summary",
		"/api/dedupe/results",
		"/api/refiner/health",
		"/api/download-center/cleanup-status",
		"/api/system/transfer-settings",
		"/api/manage/115-binding/status",
		"/api/calendar/weekly",
		"/api/tasks",
		"/api/search?q=Interstellar",
	}
	for _, ep := range adminGetEndpoints {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, ep, nil)
		req.AddCookie(adminCookie)
		mainHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
			t.Fatalf("expected 200 go on admin GET %s, got %d header=%q body=%s", ep, rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
		}
		if ep == "/api/system/transfer-settings" {
			body := rec.Body.String()
			for _, sec := range []string{secret115Cookie, secretCMSToken, secretMPToken, "secretcid999", "secretseid999"} {
				if strings.Contains(body, sec) {
					t.Fatalf("/api/system/transfer-settings leaked plaintext secret %q", sec)
				}
			}
		}
	}

	// 9. Forced DryRun=true: scan + plan + execute with dry_run=false MUST still execute as dry_run=true and make ZERO destructive calls.
	scanReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/dedupe/scan", strings.NewReader(`{}`))
	scanReq.AddCookie(adminCookie)
	scanReq.Header.Set("Origin", "http://127.0.0.1:10317")
	scanReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, scanReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST /api/dedupe/scan, got %d body=%s", rec.Code, rec.Body.String())
	}

	planReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/dedupe/plan", strings.NewReader(`{"target_115_cid":"cid-movies"}`))
	planReq.AddCookie(adminCookie)
	planReq.Header.Set("Origin", "http://127.0.0.1:10317")
	planReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, planReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST /api/dedupe/plan, got %d body=%s", rec.Code, rec.Body.String())
	}
	var planWrap struct {
		Plan library.DedupePlan `json:"plan"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &planWrap); err != nil {
		t.Fatalf("unmarshal dedupe plan: %v", err)
	}

	dedupeExecBody, _ := json.Marshal(map[string]any{
		"plan_id": planWrap.Plan.ID,
		"dry_run": false,
		"confirm": true,
	})
	dedupeReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/dedupe/execute", bytes.NewReader(dedupeExecBody))
	dedupeReq.AddCookie(adminCookie)
	dedupeReq.Header.Set("Origin", "http://127.0.0.1:10317")
	dedupeReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, dedupeReq)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on POST /api/dedupe/execute, got %d body=%s", rec.Code, rec.Body.String())
	}
	var dedupeRes library.DedupeExecutionResult
	if err := json.Unmarshal(rec.Body.Bytes(), &dedupeRes); err != nil {
		t.Fatalf("unmarshal dedupe execute: %v", err)
	}
	if !dedupeRes.DryRun || dedupeRes.Executed != 0 || dedupeRes.Previewed != 1 {
		t.Fatalf("expected forced DryRun preview on POST /api/dedupe/execute, got %+v", dedupeRes)
	}

	cleanupReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/download-center/cleanup-run", strings.NewReader(`{"dry_run":false,"delete_files":true}`))
	cleanupReq.AddCookie(adminCookie)
	cleanupReq.Header.Set("Origin", "http://127.0.0.1:10317")
	cleanupReq.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, cleanupReq)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on POST /api/download-center/cleanup-run, got %d body=%s", rec.Code, rec.Body.String())
	}
	var cleanupRes ingestion.CleanupRunResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &cleanupRes); err != nil {
		t.Fatalf("unmarshal cleanup run: %v", err)
	}
	if !cleanupRes.DryRun || cleanupRes.Run.DeletedCount != 0 || cleanupRes.Run.MatchedCount != 1 {
		t.Fatalf("expected forced DryRun cleanup run (matched=1, deleted=0), got %+v", cleanupRes)
	}

	if got := destructiveCalls.Load(); got != 0 {
		t.Fatalf("expected ZERO destructive outbound calls under DryRun=true, got %d", got)
	}
}

func TestStage2_Cloud115AdapterSearchFilesAndQuickImportFolderCID(t *testing.T) {
	const cookie = "UID=1001_A1_1;CID=cid1001;SEID=seid1001"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": []map[string]any{
					{"cid": "2001", "pid": "1001", "n": "Extras"},
					{"fid": "f-e01", "cid": "1001", "pid": "0", "n": "Andor.S01E01.2160p.mkv", "s": 4000000000},
					{"fid": "f-e02", "cid": "1001", "pid": "0", "n": "Andor.S01E02.2160p.mkv", "s": 4100000000},
					{"fid": "f-e03", "cid": "1001", "pid": "0", "n": "Andor.S01E03.2160p.mkv", "s": 4200000000},
				},
			})
		case "/files/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": []map[string]any{
					{"cid": "1001", "pid": "0", "n": "Andor"},
					{"fid": "f-e01", "cid": "1001", "pid": "0", "n": "Andor.S01E01.2160p.mkv", "s": 4000000000},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c115Client, err := cloud115.NewClientWithOptions(cloud115.Options{
		Cookie:     cookie,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}
	adapter := NewCloud115LibraryAdapter(c115Client, false)

	// 1. SearchFiles with keyword hits /files/search and returns both dir and file
	searched, err := adapter.SearchFiles(context.Background(), "Andor", "")
	if err != nil {
		t.Fatalf("adapter.SearchFiles keyword: %v", err)
	}
	if len(searched) != 2 || !searched[0].IsDir || searched[1].IsDir || searched[1].FileID != "f-e01" {
		t.Fatalf("expected dir + real file from SearchFiles(keyword), got %+v", searched)
	}

	// 2. PreviewQuickImport with FolderCID (and empty gap_records) via real Cloud115LibraryAdapter
	tmp := t.TempDir()
	dbMgr, err := db.Open(context.Background(), db.Options{
		DataDir:             tmp,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbMgr.Close()

	libSvc := library.NewService(
		library.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		library.WithCloud115Client(adapter),
	)
	prev, err := libSvc.PreviewQuickImport(context.Background(), library.QuickImportPreviewRequest{
		SeriesID:     "andor-1",
		SeriesName:   "Andor",
		TMDBID:       83867,
		SeasonNumber: 1,
		FolderCID:    "1001",
	})
	if err != nil {
		t.Fatalf("PreviewQuickImport FolderCID: %v", err)
	}
	if len(prev.Matched) != 3 {
		t.Fatalf("expected 3 matched episode files via FolderCID, got %d (%+v)", len(prev.Matched), prev.Matched)
	}
	for _, m := range prev.Matched {
		if m.Action != "import_missing" || !m.IsMissing {
			t.Fatalf("expected all 3 episodes to be import_missing, got %+v", m)
		}
	}
}

func TestStage2_BatchThrottleSingleAcquisitionPer115Write(t *testing.T) {
	const cookie = "UID=2002_A1_1;CID=cid2002;SEID=seid2002"
	var sleepCalls atomic.Int32
	bt := throttle.NewBatchThrottle(throttle.Config{
		BatchSize:     2,
		BatchCooldown: time.Hour,
		SleepFunc: func(_ context.Context, _ time.Duration) error {
			sleepCalls.Add(1)
			return nil
		},
	})

	var deleteCalls, moveCalls, cmsCalls atomic.Int32
	c115Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": []map[string]any{
					{"fid": "115-fid-1", "cid": "cid-src", "n": "Ep.S01E01.2160p.mkv"},
					{"fid": "115-fid-2", "cid": "cid-src", "n": "Ep.S01E02.1080p.mkv"},
					{"fid": "115-fid-3", "cid": "cid-src", "n": "Ep.S01E03.1080p.mkv"},
				},
			})
		case "/rb/delete":
			deleteCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "message": "deleted"})
		case "/files/move":
			moveCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "message": "moved"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer c115Srv.Close()

	cmsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cmsCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "task_id": "sync-1"})
	}))
	defer cmsSrv.Close()

	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []map[string]any{
				{"Id": "e1", "Name": "Ep", "SeriesName": "Ep", "Type": "Episode", "ParentIndexNumber": 1, "IndexNumber": 1, "ProviderIds": map[string]string{"Tmdb": "555"}, "Path": "/media/115/Ep.S01E01.2160p.strm"},
				{"Id": "e2", "Name": "Ep", "SeriesName": "Ep", "Type": "Episode", "ParentIndexNumber": 1, "IndexNumber": 1, "ProviderIds": map[string]string{"Tmdb": "555"}, "Path": "/media/115/Ep.S01E02.1080p.strm"},
				{"Id": "e3", "Name": "Ep", "SeriesName": "Ep", "Type": "Episode", "ParentIndexNumber": 1, "IndexNumber": 1, "ProviderIds": map[string]string{"Tmdb": "555"}, "Path": "/media/115/Ep.S01E03.1080p.strm"},
			},
		})
	}))
	defer embySrv.Close()

	c115Client, err := cloud115.NewClientWithOptions(cloud115.Options{
		Cookie:     cookie,
		Throttle:   bt,
		BaseURL:    c115Srv.URL,
		HTTPClient: c115Srv.Client(),
		DryRun:     false,
	})
	if err != nil {
		t.Fatalf("cloud115 client: %v", err)
	}
	cmsClient, _ := cms.NewClientWithOptions(cms.Options{BaseURL: cmsSrv.URL, Token: "tok"})
	embyClient, _ := emby.NewClientWithOptions(emby.Options{BaseURL: embySrv.URL, APIKey: "key"})

	tmp := t.TempDir()
	dbMgr, err := db.Open(context.Background(), db.Options{
		DataDir:             tmp,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbMgr.Close()

	svc := library.NewService(
		library.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		library.WithEmbyClient(NewEmbyLibraryAdapter(embyClient)),
		library.WithCloud115Client(NewCloud115LibraryAdapter(c115Client, false)),
		library.WithCMSClient(NewCMSLibraryAdapter(cmsClient, false)),
		library.WithDryRun(false),
	)

	ctx := context.Background()
	if _, err := svc.ScanDedupe(ctx, library.DedupeScanRequest{}); err != nil {
		t.Fatalf("ScanDedupe: %v", err)
	}
	plan, err := svc.CreateDedupePlan(ctx, library.DedupePlanRequest{Target115CID: "cid-dst"})
	if err != nil {
		t.Fatalf("CreateDedupePlan: %v", err)
	}
	if len(plan.Actions) != 2 {
		t.Fatalf("expected 2 delete_115_and_rebuild_strm actions, got %d (%+v)", len(plan.Actions), plan.Actions)
	}

	dryFalse := false
	res, err := svc.ExecuteDedupe(ctx, library.DedupeExecuteRequest{
		PlanID:  plan.ID,
		DryRun:  &dryFalse,
		Confirm: true,
	})
	if err != nil || res.Executed != 2 {
		t.Fatalf("ExecuteDedupe failed: res=%+v err=%v", res, err)
	}

	snap := bt.Snapshot()
	if snap.TotalAcquired != 2 || snap.BatchesCompleted != 1 || snap.InBatch != 0 {
		t.Fatalf("expected exactly 2 batch slots consumed (TotalAcquired=2, BatchesCompleted=1, InBatch=0), got %+v", snap)
	}
	if sleepCalls.Load() != 0 {
		t.Fatalf("expected no premature cooldown sleep during 2 ops on BatchSize=2, got sleepCalls=%d", sleepCalls.Load())
	}
	if deleteCalls.Load() != 2 || cmsCalls.Load() != 2 || moveCalls.Load() != 0 {
		t.Fatalf("unexpected backend call counts: delete=%d cms=%d move=%d", deleteCalls.Load(), cmsCalls.Load(), moveCalls.Load())
	}
}

func mustLoginSessionCookie(t *testing.T, handler http.Handler, username, password string) *http.Cookie {
	t.Helper()
	body, _ := json.Marshal(map[string]string{
		"username": username,
		"password": password,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s failed: %d body=%s", username, rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			return c
		}
	}
	t.Fatalf("missing session cookie for %s", username)
	return nil
}
