package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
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

// TestDumpRouteInventory walks every route registered by the Stage 1/2/3 and
// Portal mount functions and writes the inventory to
// $MH_ROUTE_DUMP (default: skips). It is a developer tool for contract diffs,
// not an assertion test: it passes as long as the router builds.
func TestDumpRouteInventory(t *testing.T) {
	outPath := os.Getenv("MH_ROUTE_DUMP")
	if outPath == "" {
		t.Skip("set MH_ROUTE_DUMP to dump the route inventory")
	}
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

	enabled := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 dbMgr.MediaHub,
		JWTSecret:          "route-inventory-secret",
		LocalAuthEnabled:   &enabled,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "password123",
		Logger:             logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}
	analyticsSvc := analytics.NewService(analytics.WithVersion("2.0.0"))
	notifySvc := notify.NewEngine(notify.Config{DryRun: true}, notify.Dependencies{Telemetry: dbMgr.Telemetry, Logger: logger})
	defer notifySvc.Close(ctx)
	librarySvc := library.NewService(library.WithLogger(logger))
	ingestionSvc := ingestion.NewService(ingestion.WithLogger(logger))
	opsSvc := ops.NewService(ops.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer), ops.WithLogger(logger))
	communitySvc := community.NewService(community.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer), community.WithLogger(logger))
	pluginsSvc := plugins.NewService(plugins.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer), plugins.WithSecretKey([]byte("route-inventory-key")), plugins.WithLogger(logger))
	sysopsSvc := sysops.NewService(sysops.WithBackupDir(filepath.Join(tmp, "backup")), sysops.WithLogger(logger))

	embyClient, err := emby.NewClientWithOptions(emby.Options{BaseURL: "http://emby.invalid", APIKey: "k", Logger: logger})
	if err != nil {
		t.Fatalf("emby: %v", err)
	}
	cmsClient, err := cms.NewClientWithOptions(cms.Options{BaseURL: "http://cms.invalid", Token: "k", Logger: logger})
	if err != nil {
		t.Fatalf("cms: %v", err)
	}
	tmdbClient, err := tmdb.NewClientWithOptions(tmdb.Options{APIKey: "k", BaseURL: "http://tmdb.invalid", Logger: logger})
	if err != nil {
		t.Fatalf("tmdb: %v", err)
	}
	cloud115Client, err := cloud115.NewClientWithOptions(cloud115.Options{Cookie: "c", BaseURL: "http://115.invalid", Logger: logger})
	if err != nil {
		t.Fatalf("cloud115: %v", err)
	}
	quarkClient, err := quark.NewClientWithOptions(quark.Options{Cookie: "c", BaseURL: "http://quark.invalid", Logger: logger})
	if err != nil {
		t.Fatalf("quark: %v", err)
	}
	moviePilotClient, err := moviepilot.NewClientWithOptions(moviepilot.Options{BaseURL: "http://mp.invalid", Token: "k", Logger: logger})
	if err != nil {
		t.Fatalf("moviepilot: %v", err)
	}
	playbackReader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: filepath.Join(tmp, "playback.db")})
	defer playbackReader.Close()

	deps := Dependencies{
		Logger:     logger,
		Emby:       embyClient,
		Auth:       authSvc,
		Analytics:  analyticsSvc,
		Notify:     notifySvc,
		Templates:  NewTemplateEngine(TemplateEngineOptions{AppVersion: "2.0.0"}),
		CMS:        cmsClient,
		TMDB:       tmdbClient,
		Cloud115:   cloud115Client,
		MoviePilot: moviePilotClient,
		Quark:      quarkClient,
		Library:    librarySvc,
		Ingestion:  ingestionSvc,
		Ops:        opsSvc,
		Community:  communitySvc,
		Plugins:    pluginsSvc,
		SysOps:     sysopsSvc,
	}

	type routeRec struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Group  string `json:"group"`
	}
	var routes []routeRec
	walk := func(group string, r chi.Router) {
		_ = chi.Walk(r, func(method, route string, handler http.Handler, middlewares ...func(http.Handler) http.Handler) error {
			routes = append(routes, routeRec{Method: method, Path: route, Group: group})
			return nil
		})
	}

	main := chi.NewRouter()
	mountPublicCompatRoutes(main)
	mountStage1Routes(main, deps)
	mountStage2Routes(main, deps)
	mountStage3Routes(main, deps)
	registerDomainSkeletons(main)
	walk("main", main)

	portal := chi.NewRouter()
	mountPortalRoutes(portal, deps)
	walk("portal", portal)

	sort.Slice(routes, func(i, j int) bool {
		if routes[i].Path != routes[j].Path {
			return routes[i].Path < routes[j].Path
		}
		return routes[i].Method < routes[j].Method
	})
	buf, err := json.MarshalIndent(routes, "", " ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(outPath, buf, 0o644); err != nil {
		t.Fatalf("write %s: %v", outPath, err)
	}
	fmt.Printf("wrote %d routes to %s\n", len(routes), outPath)
}
