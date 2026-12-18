package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/sysops"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/cms"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/gateway/quark"
	"mediahub-go/internal/gateway/tmdb"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/playback"
	"mediahub-go/migrations"
)

// TestErrorPathSmokeEmptyDBUnreachableEmby exercises the main GET surface with
// empty databases and an unreachable Emby/TMDB/CMS/115 upstream. The review
// requirement is "不应 500/白屏": every endpoint must answer with JSON and a
// 2xx/4xx status even when upstreams are down and stores are empty.
func TestErrorPathSmokeEmptyDBUnreachableEmby(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})

	dbMgr, err := db.Open(ctx, db.Options{
		DataDir:             filepath.Join(tmp, "data"),
		MediaHubDBPath:      filepath.Join(tmp, "data", "mediahub.db"),
		TelemetryDBPath:     filepath.Join(tmp, "data", "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbMgr.Close()

	// Port 9 (discard) refuses connections immediately: every upstream call
	// fails fast through the error paths under audit.
	dead := "http://127.0.0.1:9"
	enabled := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 dbMgr.MediaHub,
		JWTSecret:          "smoke-secret",
		LocalAuthEnabled:   &enabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "password123",
		Logger:             logger,
	})
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	embyClient, err := emby.NewClientWithOptions(emby.Options{BaseURL: dead, APIKey: "k", Logger: logger})
	if err != nil {
		t.Fatalf("emby: %v", err)
	}
	cmsClient, err := cms.NewClientWithOptions(cms.Options{BaseURL: dead, Token: "k", Logger: logger})
	if err != nil {
		t.Fatalf("cms: %v", err)
	}
	tmdbClient, err := tmdb.NewClientWithOptions(tmdb.Options{APIKey: "k", BaseURL: dead, Logger: logger})
	if err != nil {
		t.Fatalf("tmdb: %v", err)
	}
	cloud115Client, err := cloud115.NewClientWithOptions(cloud115.Options{Cookie: "c", BaseURL: dead, Logger: logger})
	if err != nil {
		t.Fatalf("cloud115: %v", err)
	}
	quarkClient, err := quark.NewClientWithOptions(quark.Options{Cookie: "c", BaseURL: dead, Logger: logger})
	if err != nil {
		t.Fatalf("quark: %v", err)
	}
	moviePilotClient, err := moviepilot.NewClientWithOptions(moviepilot.Options{BaseURL: dead, Token: "k", Logger: logger})
	if err != nil {
		t.Fatalf("moviepilot: %v", err)
	}
	playbackReader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: filepath.Join(tmp, "missing-playback.db")})
	defer playbackReader.Close()

	analyticsSvc := analytics.NewService(
		analytics.WithEmbyProvider(NewEmbyAnalyticsAdapter(embyClient)),
		analytics.WithPlaybackReader(NewPlaybackAnalyticsAdapter(playbackReader)),
		analytics.WithVersion("2.0.0-smoke"),
	)
	notifySvc := notify.NewEngine(notify.Config{DryRun: true}, notify.Dependencies{Telemetry: dbMgr.Telemetry, Logger: logger})
	defer notifySvc.Close(ctx)
	librarySvc := library.NewService(
		library.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		library.WithEmbyClient(NewEmbyLibraryAdapter(embyClient)),
		library.WithTMDBClient(NewTMDBLibraryAdapter(tmdbClient)),
		library.WithCMSClient(NewCMSLibraryAdapter(cmsClient, true)),
		library.WithCloud115Client(NewCloud115LibraryAdapter(cloud115Client, true)),
		library.WithLogger(logger),
	)
	ingestionSvc := ingestion.NewService(ingestion.WithLogger(logger))
	opsSvc := ops.NewService(ops.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer), ops.WithEmbyUsers(NewEmbyUsersAdapter(embyClient)), ops.WithLogger(logger))
	communitySvc := community.NewService(
		community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		community.WithTMDBSearcher(NewTMDBCommunityAdapter(tmdbClient)),
		community.WithEmbyChecker(NewEmbyCommunityAdapter(embyClient, dead)),
		community.WithLogger(logger),
	)
	pluginsSvc := plugins.NewService(
		plugins.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		plugins.WithSecretKey([]byte("smoke-key")),
		plugins.WithEmbyRestarter(NewEmbyRestarterAdapter(embyClient, true)),
		plugins.WithLogger(logger),
	)
	sysopsSvc := sysops.NewService(
		sysops.WithMediaHubDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer, dbMgr.MediaHub.Path),
		sysops.WithTelemetryDB(dbMgr.Telemetry.Reader, dbMgr.Telemetry.Writer, dbMgr.Telemetry.Path),
		sysops.WithEmbyProvider(NewEmbySysOpsAdapter(embyClient, true)),
		sysops.WithBackupDir(filepath.Join(tmp, "backup")),
		sysops.WithDryRun(true),
		sysops.WithLogger(logger),
	)

	deps := Dependencies{
		Logger:      logger,
		Emby:        embyClient,
		Auth:        authSvc,
		Analytics:   analyticsSvc,
		Notify:      notifySvc,
		Templates:   NewTemplateEngine(TemplateEngineOptions{AppVersion: "2.0.0-smoke"}),
		CMS:         cmsClient,
		TMDB:        tmdbClient,
		Cloud115:    cloud115Client,
		MoviePilot:  moviePilotClient,
		Quark:       quarkClient,
		Library:     librarySvc,
		Ingestion:   ingestionSvc,
		Ops:         opsSvc,
		Community:   communitySvc,
		Plugins:     pluginsSvc,
		SysOps:      sysopsSvc,
	}

	r := chi.NewRouter()
	mountPublicCompatRoutes(r)
	mountStage1Routes(r, deps)
	mountStage2Routes(r, deps)
	mountStage3Routes(r, deps)

	admin := &auth.Principal{UserID: "admin-1", Username: "admin", Role: "admin"}
	endpoints := []string{
		"/api/stats/overview",
		"/api/stats/library_details",
		"/api/stats/top_movies?period=month&sort_by=count",
		"/api/stats/top_users",
		"/api/stats/trend?dimension=day",
		"/api/history/list?page=1&limit=20",
		"/api/manage/requests?page=1&page_size=50&sort=status_asc",
		"/api/manage/requests/badge",
		"/api/manage/requests/auto/jobs",
		"/api/manage/requests/auto/settings",
		"/api/manage/users",
		"/api/users",
		"/api/messages/conversations",
		"/api/plugins",
		"/api/dedupe/results?page=1&page_size=40",
		"/api/dedupe/libraries",
		"/api/gaps/list",
		"/api/gaps/summary",
		"/api/gaps/config",
		"/api/gaps/libraries",
		"/api/insight/quality",
		"/api/insight/summary",
		"/api/calendar/weekly",
		"/api/audit/logs?page=1&page_size=20",
		"/api/risk/overview",
		"/api/notifications",
		"/api/points/balance",
	}

	for _, path := range endpoints {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), admin))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code >= http.StatusInternalServerError {
			t.Errorf("%s => 5xx (%d): %s", path, rec.Code, truncate(rec.Body.String(), 200))
			continue
		}
		ct := rec.Header().Get("Content-Type")
		if rec.Code >= 400 {
			continue // 4xx (401/403/404) acceptable for this surface audit
		}
		if ct != "" && !bytes.Contains([]byte(ct), []byte("json")) {
			t.Errorf("%s => non-JSON 2xx content-type %q", path, ct)
			continue
		}
		var probe any
		if err := json.Unmarshal(rec.Body.Bytes(), &probe); err != nil {
			t.Errorf("%s => 2xx but invalid JSON: %v", path, err)
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

