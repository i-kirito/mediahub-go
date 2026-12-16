package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/gateway/wecom"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/playback"
	"mediahub-go/internal/platform/queue"
	"mediahub-go/internal/platform/throttle"
	"mediahub-go/migrations"
)

func createTestPlaybackDB(t *testing.T, dbPath string) {
	t.Helper()
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open test playback db: %v", err)
	}
	defer conn.Close()

	nowStr := time.Now().UTC().Format("2006-01-02 15:04:05")
	stmts := []string{
		`CREATE TABLE PlaybackActivity (
			DateCreated TEXT,
			UserId TEXT,
			UserName TEXT,
			ItemId TEXT,
			ItemType TEXT,
			ItemName TEXT,
			PlaybackMethod TEXT,
			ClientName TEXT,
			DeviceName TEXT,
			PlayDuration INTEGER,
			RemoteAddress TEXT
		)`,
		`CREATE TABLE UserList (UserId TEXT, UserName TEXT)`,
		`INSERT INTO UserList (UserId, UserName) VALUES ('u1', 'Alice')`,
		`INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress)
		 VALUES ('` + nowStr + `', 'u1', 'Alice', 'm1', 'Movie', 'Interstellar', 'DirectPlay', 'Infuse', 'Apple TV', 3600, '192.168.31.10')`,
		`INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress)
		 VALUES ('` + nowStr + `', 'u1', 'Alice', 'e1', 'Episode', 'S01E01 Pilot', 'DirectStream', 'Emby Web', 'Chrome', 1800, '192.168.31.11')`,
	}
	for _, stmt := range stmts {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatalf("seed playback db (%s): %v", stmt, err)
		}
	}
}

func TestStage1EndToEndTakeoverAndDryRunIntegration(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. Mock legacy Python upstream (:10307)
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
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`"Emby Server"`))
		case "/Items/Counts":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MovieCount":   42,
				"SeriesCount":  15,
				"EpisodeCount": 320,
				"ItemCount":    377,
			})
		case "/Library/VirtualFolders":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Name": "Movies", "ItemId": "lib-1", "CollectionType": "movies"},
				{"Name": "Cospuri", "ItemId": "lib-cospuri", "CollectionType": "homevideos"},
			})
		case "/Users":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "u1", "Name": "Alice"},
				{"Id": "u2", "Name": "Bob"},
			})
		case "/Sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"Id":             "sess-1",
					"UserId":         "u1",
					"UserName":       "Alice",
					"Client":         "Infuse",
					"DeviceName":     "Apple TV",
					"RemoteEndPoint": "192.168.31.10",
					"NowPlayingItem": map[string]any{
						"Id":   "m1",
						"Name": "Interstellar",
						"Type": "Movie",
					},
					"PlayState": map[string]any{
						"PlayMethod": "DirectPlay",
						"IsPaused":   false,
					},
				},
			})
		case "/Items":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{
						"Id":             "m1",
						"Name":           "Interstellar",
						"Type":           "Movie",
						"ProductionYear": 2014,
						"DateCreated":    "2026-12-15T01:00:00Z",
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer embyServer.Close()

	// 3. Mock external Telegram & WeCom endpoints that MUST receive ZERO calls when DryRun=true.
	var externalOutboundCalls atomic.Int64
	externalGuard := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalOutboundCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer externalGuard.Close()

	// 4. Seed read-only playback source DB and run atomic snapshot sync.
	playbackSrc := filepath.Join(tmp, "playback_reporting.db")
	playbackSnap := filepath.Join(tmp, "data", "playback-reporting.snapshot.db")
	createTestPlaybackDB(t, playbackSrc)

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
			return "test-emby-secret-key", true
		case "EP_WEBHOOK_TOKEN":
			return "stage1-webhook-secret-token", true
		case "MH_NOTIFY_DRY_RUN":
			return "true", true
		case "EP_PLAYBACK_DB_SOURCE":
			return playbackSrc, true
		case "EP_PLAYBACK_DB_SNAPSHOT":
			return playbackSnap, true
		case "LOCAL_AUTH_ENABLED":
			return "true", true
		case "LOCAL_ADMIN_USERNAME":
			return "admin", true
		case "LOCAL_ADMIN_PASSWORD":
			return "super-secret-admin-pass", true
		case "JWT_SECRET":
			return "0123456789abcdef0123456789abcdef", true
		case "MH_GO_TAKEOVER_PREFIXES":
			return "/api/stats,/api/dashboard,/api/history/recent,/api/auth,/api/notify,/api/v1/webhook", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("config.LoadWithLookup: %v", err)
	}

	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})

	// 5. Dual DB open & migrate (0001 -> 0002).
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

	// 6. Playback sync + reader
	syncer := playback.NewSnapshotSyncer(playback.SyncerConfig{
		SourcePath:   cfg.PlaybackDBSource,
		SnapshotPath: cfg.PlaybackSnapshotPath,
		Interval:     cfg.PlaybackSnapshotInterval,
		Logger:       logger,
	})
	if res, err := syncer.SyncOnce(ctx); err != nil || !res.Synced {
		t.Fatalf("SyncOnce failed: res=%+v err=%v", res, err)
	}
	pbReader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: cfg.PlaybackSnapshotPath})
	defer pbReader.Close()

	// 7. Wire Stage 1 services
	embyClient, err := emby.NewClientWithOptions(emby.Options{
		BaseURL: cfg.EmbyHost,
		APIKey:  cfg.EmbyAPIKey,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("emby.NewClientWithOptions: %v", err)
	}

	tgClient, err := telegram.NewClientWithConfig(telegram.Config{
		BotToken: "123456:fake-tg-token",
		ChatID:   "-100123456",
		BaseURL:  externalGuard.URL,
	})
	if err != nil {
		t.Fatalf("telegram.NewClientWithConfig: %v", err)
	}
	wecomClient, err := wecom.NewClientWithConfig(wecom.Config{
		WebhookURL: externalGuard.URL + "/webhook",
		BaseURL:    externalGuard.URL,
	})
	if err != nil {
		t.Fatalf("wecom.NewClientWithConfig: %v", err)
	}

	notifySvc := notify.NewEngine(notify.Config{
		DryRun:             cfg.NotifyDryRun,
		WebhookAuthEnabled: true,
		WebhookAuth: notify.WebhookAuthConfig{
			Token:  cfg.WebhookToken,
			Logger: logger,
		},
	}, notify.Dependencies{
		Telegram:  tgClient,
		WeCom:     wecomClient,
		Telemetry: dbMgr.Telemetry,
		Logger:    logger,
	})
	defer notifySvc.Close(context.Background())

	localAuth := cfg.LocalAuthEnabled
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
		analytics.WithVersion("2.0.0-stage1"),
		analytics.WithPrincipalResolver(func(r *http.Request) (string, bool) {
			if p, ok := auth.PrincipalFromContext(r.Context()); ok && p != nil {
				return p.UserID, p.IsAdmin()
			}
			return "", false
		}),
	)

	tplEngine := NewTemplateEngine(TemplateEngineOptions{
		EmbyHost:   cfg.EmbyHost,
		AppVersion: cfg.AppVersion,
	})

	policy := NewTakeoverPolicy(cfg.TakeoverPrefixes)
	strangler, err := NewStranglerProxy(cfg.LegacyUpstream, policy, logger)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}

	handler := NewMainHandler(Dependencies{
		Config:           cfg,
		DB:               dbMgr,
		Queue:            queue.New(dbMgr.MediaHub, queue.Options{Concurrency: 1}),
		Cloud115Throttle: throttle.NewBatchThrottle(throttle.Config{BatchSize: 5, BatchCooldown: time.Minute}),
		Strangler:        strangler,
		Logger:           logger,
		Build:            BuildInfo{Version: "2.0.0-stage1", Commit: "test", BuildTime: "now"},
		StartedAt:        time.Now().UTC(),
		Emby:             embyClient,
		PlaybackSyncer:   syncer,
		Auth:             authSvc,
		Analytics:        analyticsSvc,
		Notify:           notifySvc,
		Templates:        tplEngine,
	})

	// A. Verify /api/go/status includes stage1 health indicators & schema 0003/0002 & zero secrets.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/go/status", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on /api/go/status, got %d header=%q body=%s", rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
	}
	statusBody := rec.Body.String()
	for _, secret := range []string{"test-emby-secret-key", "stage1-webhook-secret-token", "super-secret-admin-pass"} {
		if strings.Contains(statusBody, secret) {
			t.Fatalf("/api/go/status leaked secret %q", secret)
		}
	}
	var statusJSON struct {
		Databases struct {
			MediaHub  struct{ SchemaVersion string `json:"schema_version"` } `json:"mediahub"`
			Telemetry struct{ SchemaVersion string `json:"schema_version"` } `json:"telemetry"`
		} `json:"databases"`
		Stage1 struct {
			PlaybackSnapshotReady bool `json:"playback_snapshot_ready"`
			NotifyDryRun          bool `json:"notify_dry_run"`
			EmbyConfigured        bool `json:"emby_configured"`
			TemplatesLoaded       bool `json:"templates_loaded"`
		} `json:"stage1"`
	}
	if err := json.Unmarshal([]byte(statusBody), &statusJSON); err != nil {
		t.Fatalf("unmarshal /api/go/status: %v", err)
	}
	if statusJSON.Databases.MediaHub.SchemaVersion != "0004" || statusJSON.Databases.Telemetry.SchemaVersion != "0002" {
		t.Fatalf("expected schema_version mh=0004 tel=0002, got %+v", statusJSON.Databases)
	}
	if !statusJSON.Stage1.PlaybackSnapshotReady || !statusJSON.Stage1.NotifyDryRun || !statusJSON.Stage1.EmbyConfigured || !statusJSON.Stage1.TemplatesLoaded {
		t.Fatalf("unexpected stage1 status: %+v", statusJSON.Stage1)
	}

	// B0. Verify unauthenticated requests to analytics & notify admin endpoints are strictly rejected (401).
	for _, unauthPath := range []string{"/api/stats/overview", "/api/stats/dashboard", "/api/dashboard/summary", "/api/history/recent", "/api/dashboard/layout", "/api/notify/status"} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, unauthPath, nil))
		if rec.Code != http.StatusUnauthorized || rec.Header().Get(HandlerHeader) != "go" {
			t.Fatalf("expected 401 go on unauthenticated GET %s, got %d header=%q body=%s", unauthPath, rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
		}
	}
	for _, unauthPost := range []string{"/api/dashboard/layout", "/api/notify/test"} {
		rec = httptest.NewRecorder()
		postReq := httptest.NewRequest(http.MethodPost, unauthPost, strings.NewReader(`{}`))
		postReq.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(rec, postReq)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get(HandlerHeader) != "go" {
			t.Fatalf("expected 401 go on unauthenticated POST %s, got %d header=%q body=%s", unauthPost, rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
		}
	}

	// Login as local admin to obtain a valid session cookie for authenticated Stage 1 API calls.
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"super-secret-admin-pass"}`))
	loginReq.RemoteAddr = "127.0.0.1:45678"
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on local admin login, got %d body=%s", loginRec.Code, loginRec.Body.String())
	}
	var sessionCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil {
		t.Fatalf("expected session cookie %q after admin login", auth.DefaultSessionCookieName)
	}

	// B. Verify authenticated /api/stats/overview, /api/stats/dashboard, and /api/dashboard/summary handled by Go with real Emby + Playback data.
	for _, ep := range []string{"/api/stats/overview", "/api/stats/dashboard", "/api/dashboard/summary"} {
		rec = httptest.NewRecorder()
		authedReq := httptest.NewRequest(http.MethodGet, ep, nil)
		authedReq.AddCookie(sessionCookie)
		handler.ServeHTTP(rec, authedReq)
		if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
			t.Fatalf("expected 200 go on %s, got %d header=%q body=%s", ep, rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
		}
		var ov analytics.OverviewResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
			t.Fatalf("unmarshal %s: %v", ep, err)
		}
		if ov.Library.Movies != 42 || ov.Library.Series != 15 || ov.Library.Episodes != 320 {
			t.Fatalf("unexpected library counts on %s: %+v", ep, ov.Library)
		}
		if ov.Operations.TotalUsers != 2 || ov.Operations.ActiveSessionCount != 1 {
			t.Fatalf("unexpected operations on %s: %+v", ep, ov.Operations)
		}
		if ov.Operations.Last7Days.PlayCount != 2 || ov.Operations.Last7Days.DurationSeconds != 5400 {
			t.Fatalf("unexpected playback 7d totals on %s: %+v", ep, ov.Operations.Last7Days)
		}
	}

	// B2. Verify CSRF blocks cross-origin POST /api/dashboard/layout and authenticated same-origin save binds to principal UserID (anti-spoofing).
	csrfBadReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/dashboard/layout", strings.NewReader(`{"columns":4,"cards":[{"id":"overview","x":0,"y":0,"w":2,"h":2}]}`))
	csrfBadReq.AddCookie(sessionCookie)
	csrfBadReq.Header.Set("Origin", "https://evil.example.com")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, csrfBadReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 csrf_failed on cross-origin layout save, got %d body=%s", rec.Code, rec.Body.String())
	}

	saveLayoutReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/dashboard/layout?user_id=victim", strings.NewReader(`{"user_id":"victim","columns":4,"cards":[{"id":"overview","x":0,"y":0,"w":2,"h":2}]}`))
	saveLayoutReq.AddCookie(sessionCookie)
	saveLayoutReq.Header.Set("Origin", "http://127.0.0.1:10317")
	saveLayoutReq.Header.Set("X-MediaHub-User-ID", "victim")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, saveLayoutReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on same-origin authenticated layout save, got %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"user_id":"victim"`) {
		t.Fatalf("layout save MUST NOT trust client-supplied user_id spoofing: %s", rec.Body.String())
	}

	// C. Verify authenticated /api/history/recent returns snapshot history via Go.
	rec = httptest.NewRecorder()
	histReq := httptest.NewRequest(http.MethodGet, "/api/history/recent?limit=10", nil)
	histReq.AddCookie(sessionCookie)
	handler.ServeHTTP(rec, histReq)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on /api/history/recent, got %d header=%q", rec.Code, rec.Header().Get(HandlerHeader))
	}
	var hist analytics.HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &hist); err != nil {
		t.Fatalf("unmarshal history: %v", err)
	}
	if hist.Total != 2 || len(hist.Items) != 2 {
		t.Fatalf("expected 2 playback history items, got total=%d len=%d", hist.Total, len(hist.Items))
	}

	// D. Verify /api/auth/settings remains readable for login UI and reports emby_configured=true.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/auth/settings", nil))
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on /api/auth/settings, got %d header=%q body=%s", rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"emby_configured":true`) {
		t.Fatalf("expected emby_configured=true in /api/auth/settings: %s", rec.Body.String())
	}

	// E. Verify authenticated /api/notify/status reports dry_run=true and Cospuri blocked, and admin POST /api/notify/test works in dry-run.
	rec = httptest.NewRecorder()
	notifyStatusReq := httptest.NewRequest(http.MethodGet, "/api/notify/status", nil)
	notifyStatusReq.AddCookie(sessionCookie)
	handler.ServeHTTP(rec, notifyStatusReq)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go on /api/notify/status, got %d header=%q", rec.Code, rec.Header().Get(HandlerHeader))
	}
	notifyStatusBody := strings.ToLower(rec.Body.String())
	if !strings.Contains(notifyStatusBody, `"dry_run":true`) || !strings.Contains(notifyStatusBody, `"cospuri"`) {
		t.Fatalf("expected dry_run=true and cospuri blocked in /api/notify/status: %s", rec.Body.String())
	}

	notifyTestReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/notify/test", strings.NewReader(`{"title":"audit-test"}`))
	notifyTestReq.AddCookie(sessionCookie)
	notifyTestReq.Header.Set("Origin", "http://127.0.0.1:10317")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, notifyTestReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"outcome":"dry_run"`) {
		t.Fatalf("expected 200 dry_run on admin POST /api/notify/test, got %d body=%s", rec.Code, rec.Body.String())
	}

	// F. Verify POST /api/v1/webhook rejects bad token (403) and succeeds in DryRun=true with ZERO external sends.
	badWebhookReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(`{"Event":"library.new","Title":"Dune","Item":{"Type":"Movie","Name":"Dune"}}`))
	badWebhookReq.Header.Set("Content-Type", "application/json")
	badWebhookReq.Header.Set("X-Webhook-Token", "wrong-token")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, badWebhookReq)
	if rec.Code != http.StatusForbidden || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 403 go for bad webhook token, got %d header=%q", rec.Code, rec.Header().Get(HandlerHeader))
	}

	okWebhookReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(`{"Event":"library.new","Title":"Dune","Item":{"Type":"Movie","Name":"Dune","Path":"/media/Movies/Dune.mkv"}}`))
	okWebhookReq.Header.Set("Content-Type", "application/json")
	okWebhookReq.Header.Set("X-Webhook-Token", cfg.WebhookToken)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, okWebhookReq)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 200 go for valid dry-run webhook, got %d header=%q body=%s", rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"outcome":"dry_run"`) {
		t.Fatalf("expected dry_run outcome for webhook, got body=%s", rec.Body.String())
	}

	// Cospuri library.new must be blocked.
	cospuriReq := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(`{"Event":"library.new","Title":"Cospuri Set","Item":{"Type":"Movie","Name":"Set 01","Path":"/media/Cospuri/Set01.mp4"}}`))
	cospuriReq.Header.Set("Content-Type", "application/json")
	cospuriReq.Header.Set("X-Webhook-Token", cfg.WebhookToken)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, cospuriReq)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"outcome":"blocked"`) {
		t.Fatalf("expected Cospuri webhook to be blocked, got code=%d body=%s", rec.Code, rec.Body.String())
	}

	if calls := externalOutboundCalls.Load(); calls != 0 {
		t.Fatalf("DryRun=true MUST make ZERO external Telegram/WeCom calls, got %d", calls)
	}

	// G. Verify unmigrated paths (/login, /api/library/items) AND unimplemented sub-routes inside
	// taken-over prefixes (/api/stats/unimplemented_probe, /api/dashboard/unimplemented_probe, /api/notify/unimplemented_probe)
	// transparently fall back to legacy-proxy instead of returning Go 404!
	for _, legacyPath := range []string{
		"/login",
		"/api/library/items",
		"/api/stats/unimplemented_probe",
		"/api/dashboard/unimplemented_probe",
		"/api/notify/unimplemented_probe",
	} {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, legacyPath, nil))
		if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "legacy-proxy" {
			t.Fatalf("expected 200 legacy-proxy on %s, got %d header=%q body=%s", legacyPath, rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
		}
		if rec.Body.String() != "legacy-upstream:"+legacyPath {
			t.Fatalf("unexpected legacy proxy body for %s: %q", legacyPath, rec.Body.String())
		}
	}

	// G2. Verify registered Go routes returning 404 (and builtin /api/go/*) do NOT fall back to legacy!
	policy.SetPrefixes(append(policy.Prefixes(), "/api/tokens"))
	delTokReq := httptest.NewRequest(http.MethodDelete, "http://127.0.0.1:10317/api/tokens/99999", nil)
	delTokReq.AddCookie(sessionCookie)
	delTokReq.Header.Set("Origin", "http://127.0.0.1:10317")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, delTokReq)
	if rec.Code != http.StatusNotFound || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 404 go on registered DELETE /api/tokens/99999, got %d header=%q body=%s", rec.Code, rec.Header().Get(HandlerHeader), rec.Body.String())
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/go/nonexistent", nil))
	if rec.Code != http.StatusNotFound || rec.Header().Get(HandlerHeader) != "go" {
		t.Fatalf("expected 404 go on builtin /api/go/nonexistent, got %d header=%q", rec.Code, rec.Header().Get(HandlerHeader))
	}

	// H. Verify non-admin authenticated user receives 403 Forbidden on admin analytics & notify routes,
	// and verify analytics history defense-in-depth never leaks another user's history.
	if _, err := authSvc.CreateLocalUser(ctx, "bob", "bob-pass-12345", "user", true); err != nil {
		t.Fatalf("CreateLocalUser bob: %v", err)
	}
	bobLoginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"bob","password":"bob-pass-12345"}`))
	bobLoginReq.RemoteAddr = "127.0.0.1:45679"
	bobLoginReq.Header.Set("Content-Type", "application/json")
	bobLoginRec := httptest.NewRecorder()
	handler.ServeHTTP(bobLoginRec, bobLoginReq)
	if bobLoginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on bob login, got %d body=%s", bobLoginRec.Code, bobLoginRec.Body.String())
	}
	var bobCookie *http.Cookie
	for _, c := range bobLoginRec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			bobCookie = c
			break
		}
	}
	if bobCookie == nil {
		t.Fatalf("expected session cookie for bob")
	}

	for _, adminOnly := range []string{"/api/stats/overview", "/api/dashboard/summary", "/api/history/recent?user_id=u1", "/api/dashboard/layout", "/api/notify/status"} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, adminOnly, nil)
		req.AddCookie(bobCookie)
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin on GET %s, got %d body=%s", adminOnly, rec.Code, rec.Body.String())
		}
	}

	bobNotifyTest := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/notify/test", strings.NewReader(`{"title":"denied"}`))
	bobNotifyTest.AddCookie(bobCookie)
	bobNotifyTest.Header.Set("Origin", "http://127.0.0.1:10317")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, bobNotifyTest)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin on POST /api/notify/test, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Defense-in-depth check on analytics.Service directly: non-admin querying ?user_id=u1 gets forced to caller's own user_id ("u2").
	directAnalytics := analytics.NewService(
		analytics.WithPlaybackReader(NewPlaybackAnalyticsAdapter(pbReader)),
		analytics.WithPrincipalResolver(func(r *http.Request) (string, bool) {
			return "u2", false
		}),
	)
	directRouter := chi.NewRouter()
	directAnalytics.MountRoutes(directRouter)
	rec = httptest.NewRecorder()
	directRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/history/recent?user_id=u1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on direct non-admin history check, got %d body=%s", rec.Code, rec.Body.String())
	}
	var isolatedHist analytics.HistoryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &isolatedHist); err != nil {
		t.Fatalf("unmarshal isolatedHist: %v", err)
	}
	if isolatedHist.Total != 0 || len(isolatedHist.Items) != 0 {
		t.Fatalf("non-admin u2 MUST NOT see u1's playback history, got total=%d items=%+v", isolatedHist.Total, isolatedHist.Items)
	}
}

func TestPortalHandlerEnforcesHTTPSOnLoopbackWithoutTrustedHeader(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("portal-ok"))
	}))
	defer upstream.Close()

	sp, err := NewStranglerProxy(upstream.URL, NewTakeoverPolicy(nil), nil)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}

	portal := NewPortalHandler(Dependencies{
		Config:    &config.Config{PulseURL: "https://portal.example.com"},
		Strangler: sp,
		Logger:    logx.New(logx.Options{Writer: &bytes.Buffer{}}),
	})

	// Plain HTTP from loopback without X-Forwarded-Proto: https must redirect (TrustLoopbackAsLocal=false).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/request", nil)
	req.RemoteAddr = "127.0.0.1:51234"
	portal.ServeHTTP(rec, req)
	if rec.Code != http.StatusPermanentRedirect {
		t.Fatalf("expected 308 redirect on plain HTTP loopback portal request, got %d", rec.Code)
	}

	// Same loopback request with X-Forwarded-Proto: https must succeed (TrustedProxyMode=true).
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/request", nil)
	req.RemoteAddr = "127.0.0.1:51234"
	req.Header.Set("X-Forwarded-Proto", "https")
	portal.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "portal-ok" {
		t.Fatalf("expected 200 with trusted X-Forwarded-Proto: https, got %d body=%q", rec.Code, rec.Body.String())
	}

	// Portal isolation: admin/health paths MUST return 404, and /api/stats/overview MUST NOT hit Go admin analytics.
	for _, blocked := range []string{"/healthz", "/readyz", "/api/go/status", "/api/notify/status", "/api/dashboard/layout"} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308"+blocked, nil)
		req.RemoteAddr = "127.0.0.1:51234"
		req.Header.Set("X-Forwarded-Proto", "https")
		portal.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 on portal for %s, got %d", blocked, rec.Code)
		}
	}

	// Even when /api/stats is in TakeoverPolicy, Portal does not mount admin analytics so /api/stats/overview proxies to legacy.
	sp.Policy().SetPrefixes([]string{"/api/stats"})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:10308/api/stats/overview", nil)
	req.RemoteAddr = "127.0.0.1:51234"
	req.Header.Set("X-Forwarded-Proto", "https")
	portal.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get(HandlerHeader) != "legacy-proxy" {
		t.Fatalf("expected portal /api/stats/overview to proxy to legacy, got %d header=%q", rec.Code, rec.Header().Get(HandlerHeader))
	}
}

func TestStranglerProxyStripsExtendedForwardingHeadersAndPinsUpstreamHost(t *testing.T) {
	var gotHost, gotPort, gotPrefix, gotServer string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost = r.Host
		gotPort = r.Header.Get("X-Forwarded-Port")
		gotPrefix = r.Header.Get("X-Forwarded-Prefix")
		gotServer = r.Header.Get("X-Forwarded-Server")
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	sp, err := NewStranglerProxy(upstream.URL, NewTakeoverPolicy(nil), nil)
	if err != nil {
		t.Fatalf("NewStranglerProxy: %v", err)
	}

	req := httptest.NewRequest(http.MethodGet, "http://evil.spoofed.invalid/login", nil)
	req.Host = "evil.spoofed.invalid"
	req.Header.Set("X-Forwarded-Port", "9999")
	req.Header.Set("X-Forwarded-Prefix", "/admin")
	req.Header.Set("X-Forwarded-Server", "fake-proxy")

	rec := httptest.NewRecorder()
	sp.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if gotPort != "" || gotPrefix != "" || gotServer != "" {
		t.Fatalf("expected extended X-Forwarded-* headers stripped, got port=%q prefix=%q server=%q", gotPort, gotPrefix, gotServer)
	}
	if gotHost == "evil.spoofed.invalid" {
		t.Fatalf("upstream Host MUST NOT reflect untrusted spoofed Host header %q", gotHost)
	}
}
