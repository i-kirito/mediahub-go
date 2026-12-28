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
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/migrations"
)

type dashTestEnv struct {
	mainHandler   http.Handler
	portalHandler http.Handler
	dbMgr         *db.Manager
	authSvc       *auth.Service
	ingestionSvc  *ingestion.Service
	adminCookie   *http.Cookie
}

func newDashboardOverviewTestEnv(t *testing.T, withSchemas bool) *dashTestEnv {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()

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
			return "/api/auth,/api/login,/api/dashboard", true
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
	t.Cleanup(func() { _ = dbMgr.Close() })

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

	var ingestionSvc *ingestion.Service
	if withSchemas {
		ingestionSvc = ingestion.NewService(
			ingestion.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
			ingestion.WithTelemetryDB(dbMgr.Telemetry.Reader, dbMgr.Telemetry.Writer),
			ingestion.WithSecretKey(authSvc.DeriveKey("test-ingestion")),
			ingestion.WithDownloader(NewDownloaderAdapter(true)),
			ingestion.WithDryRun(true),
		)
		if err := ingestionSvc.EnsureSchema(ctx); err != nil {
			t.Fatalf("ingestion EnsureSchema: %v", err)
		}

		subSvc := subscription.NewService(
			subscription.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		)
		if err := subSvc.EnsureSchema(ctx); err != nil {
			t.Fatalf("subscription EnsureSchema: %v", err)
		}

		ptSvc := ptsub.NewService(
			ptsub.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer, authSvc.DeriveKey("test-ptsub")),
			ptsub.WithSubscriptionService(subSvc),
		)
		if err := ptSvc.EnsureSchema(ctx); err != nil {
			t.Fatalf("ptsub EnsureSchema: %v", err)
		}

		plugSvc := plugins.NewService(
			plugins.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
			plugins.WithSecretKey(authSvc.DeriveKey("test-plugins")),
			plugins.WithDryRun(true),
		)
		if err := plugSvc.EnsureSchema(ctx); err != nil {
			t.Fatalf("plugins EnsureSchema: %v", err)
		}
	}

	deps := Dependencies{
		Config:    cfg,
		DB:        dbMgr,
		Logger:    logger,
		Auth:      authSvc,
		Ingestion: ingestionSvc,
	}

	mainH := NewMainHandler(deps)
	portalH := NewPortalHandler(deps)

	// Log in as local admin to get a real session cookie.
	loginBody := `{"username":"admin","password":"TestAdminPass!2026"}`
	loginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/login", strings.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	mainH.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login failed: code=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	var adminCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Value != "" {
			adminCookie = c
			break
		}
	}
	if adminCookie == nil {
		t.Fatalf("admin login returned no session cookie")
	}

	return &dashTestEnv{
		mainHandler:   mainH,
		portalHandler: portalH,
		dbMgr:         dbMgr,
		authSvc:       authSvc,
		ingestionSvc:  ingestionSvc,
		adminCookie:   adminCookie,
	}
}

func (e *dashTestEnv) doAdminGet(path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
	req.AddCookie(e.adminCookie)
	rec := httptest.NewRecorder()
	e.mainHandler.ServeHTTP(rec, req)
	return rec
}

func TestDashboardOverview_AuthPortalAndHeaders(t *testing.T) {
	env := newDashboardOverviewTestEnv(t, false)

	for _, ep := range []string{"/api/dashboard/subscriptions", "/api/dashboard/downloads"} {
		// 1. Unauthenticated -> 401
		unauthRec := httptest.NewRecorder()
		env.mainHandler.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+ep, nil))
		if unauthRec.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s unauth expected 401, got %d (%s)", ep, unauthRec.Code, unauthRec.Body.String())
		}

		// 2. Portal listener -> 404 (even with cookie)
		portalReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+ep, nil)
		portalReq.AddCookie(env.adminCookie)
		portalRec := httptest.NewRecorder()
		env.portalHandler.ServeHTTP(portalRec, portalReq)
		if portalRec.Code != http.StatusNotFound {
			t.Fatalf("GET %s on Portal expected 404, got %d (%s)", ep, portalRec.Code, portalRec.Body.String())
		}

		// 3. Authenticated admin with missing tables -> graceful 200 + Cache-Control: private, no-store
		rec := env.doAdminGet(ep)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s admin expected 200, got %d (%s)", ep, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "private, no-store" {
			t.Fatalf("GET %s expected Cache-Control 'private, no-store', got %q", ep, cc)
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("GET %s invalid JSON: %v", ep, err)
		}
		if payload["status"] != "success" {
			t.Fatalf("GET %s expected status=success, got %v", ep, payload["status"])
		}
	}
}

func TestDashboardSubscriptions_AggregatesAndRedaction(t *testing.T) {
	env := newDashboardOverviewTestEnv(t, true)
	w := env.dbMgr.MediaHub.Writer

	// Seed 8 active (to confirm limit 6), 1 paused, 1 completed.
	for i := 1; i <= 8; i++ {
		mtype := "tv"
		season := 1
		if i%2 == 0 {
			mtype = "movie"
			season = 0
		}
		ts := fmt.Sprintf("2026-12-28T10:%02d:00Z", i)
		if _, err := w.Exec(`
			INSERT INTO content_subscriptions (title, media_type, tmdb_id, year, season, source_tag, enabled, status, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 'manual', 1, 'active', ?, ?)
		`, fmt.Sprintf("Active Show %d", i), mtype, 1000+i, 2026, season, ts, ts); err != nil {
			t.Fatalf("seed active sub: %v", err)
		}
	}
	if _, err := w.Exec(`
		INSERT INTO content_subscriptions (title, media_type, tmdb_id, year, season, source_tag, enabled, status, created_at, updated_at)
		VALUES ('Paused Movie', 'movie', 2001, 2025, 0, 'popular', 0, 'paused', '2026-12-27T00:00:00Z', '2026-12-27T00:00:00Z'),
		       ('Done Series', 'tv', 2002, 2024, 2, 'mp_import', 1, 'completed', '2026-12-26T00:00:00Z', '2026-12-26T00:00:00Z')
	`); err != nil {
		t.Fatalf("seed paused/completed subs: %v", err)
	}

	// Seed PT sites with secrets that MUST NEVER appear in the response.
	if _, err := w.Exec(`
		INSERT INTO pt_sites (name, domain, adapter_type, rss_url_enc, cookie_enc, api_key_enc, enabled, created_at, updated_at)
		VALUES ('MockSiteA', 'mock-a.example', 'nexusphp', 'https://mock-a.example/rss?passkey=SECRET_PASSKEY_999', 'uid=1; pass=SECRET_COOKIE_888', 'SECRET_APIKEY_777', 1, '2026-12-28T01:00:00Z', '2026-12-28T01:00:00Z'),
		       ('MockSiteB', 'mock-b.example', 'rss_generic', '', '', '', 0, '2026-12-28T01:00:00Z', '2026-12-28T01:00:00Z')
	`); err != nil {
		t.Fatalf("seed pt_sites: %v", err)
	}
	if _, err := w.Exec(`UPDATE pt_engine_config SET rss_enabled = 1, dry_run_default = 0 WHERE id = 1`); err != nil {
		t.Fatalf("update pt_engine_config: %v", err)
	}

	// Seed 7 PT dispatch history rows (expect latest 5).
	for i := 1; i <= 7; i++ {
		ts := fmt.Sprintf("2026-12-28T11:%02d:00Z", i)
		if _, err := w.Exec(`
			INSERT INTO pt_dispatch_history (site_name, torrent_title, torrent_guid, info_hash, size_bytes, dry_run, status, created_at)
			VALUES ('MockSiteA', ?, ?, ?, 1073741824, 0, 'pushed', ?)
		`, fmt.Sprintf("Release.S01E%02d.2160p", i), fmt.Sprintf("guid-%d", i), fmt.Sprintf("hash-%d", i), ts); err != nil {
			t.Fatalf("seed pt_dispatch_history: %v", err)
		}
	}

	rec := env.doAdminGet("/api/dashboard/subscriptions")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rawBody := rec.Body.String()
	for _, secret := range []string{"SECRET_PASSKEY_999", "SECRET_COOKIE_888", "SECRET_APIKEY_777"} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("secret %q leaked in /api/dashboard/subscriptions response", secret)
		}
	}

	var resp struct {
		Status string                     `json:"status"`
		Data   dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Data.Total != 10 || resp.Data.Active != 8 || resp.Data.Paused != 1 || resp.Data.Completed != 1 {
		t.Fatalf("unexpected counts: %+v", resp.Data)
	}
	if resp.Data.Movies != 5 || resp.Data.TV != 5 {
		t.Fatalf("unexpected media split: movies=%d tv=%d", resp.Data.Movies, resp.Data.TV)
	}
	if resp.Data.PTSitesTotal != 2 || resp.Data.PTSitesEnabled != 1 || !resp.Data.PTRSSEnabled || resp.Data.PTDryRun {
		t.Fatalf("unexpected PT status: %+v", resp.Data)
	}
	if len(resp.Data.Subscriptions) != 6 {
		t.Fatalf("expected 6 latest active subscriptions, got %d", len(resp.Data.Subscriptions))
	}
	if resp.Data.Subscriptions[0].Title != "Active Show 8" {
		t.Fatalf("expected newest active sub first, got %q", resp.Data.Subscriptions[0].Title)
	}
	if len(resp.Data.PTPushes) != 5 {
		t.Fatalf("expected 5 latest PT pushes, got %d", len(resp.Data.PTPushes))
	}
	if resp.Data.PTPushes[0].Title != "Release.S01E07.2160p" {
		t.Fatalf("expected newest PT push first, got %q", resp.Data.PTPushes[0].Title)
	}
}

func TestDashboardDownloads_MockQBittorrentCacheAndRedaction(t *testing.T) {
	env := newDashboardOverviewTestEnv(t, true)
	ctx := context.Background()

	var qbHits atomic.Int32
	mockQB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/info":
			qbHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			items := []map[string]any{
				{
					"hash": "h1", "name": "Severance.S02E01.2160p", "state": "downloading",
					"progress": 0.625, "size": 4294967296, "dlspeed": 15728640, "upspeed": 524288,
					"category": "tv", "added_on": 1735300000,
				},
				{
					"hash": "h2", "name": "Dune.Part.Two.REMUX", "state": "uploading",
					"progress": 1.0, "size": 53687091200, "dlspeed": 0, "upspeed": 3145728,
					"category": "movies", "added_on": 1735200000,
				},
				{
					"hash": "h3", "name": "Paused.Doc.1080p", "state": "pausedDL",
					"progress": 0.25, "size": 2147483648, "dlspeed": 0, "upspeed": 0,
					"category": "doc", "added_on": 1735100000,
				},
				{
					"hash": "h4", "name": "Completed.Movie.4K", "state": "pausedUP",
					"progress": 1.0, "size": 10737418240, "dlspeed": 0, "upspeed": 0,
					"category": "movies", "added_on": 1735000000,
				},
			}
			// Add 10 extra seeding items to test the 12-task cap.
			for i := 5; i <= 14; i++ {
				items = append(items, map[string]any{
					"hash": fmt.Sprintf("h%d", i), "name": fmt.Sprintf("Extra.Seed.%02d", i),
					"state": "stalledUP", "progress": 1.0, "size": 1073741824,
					"dlspeed": 0, "upspeed": 0, "category": "115", "added_on": 1734900000 + i,
				})
			}
			_ = json.NewEncoder(w).Encode(items)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockQB.Close()

	// Insert an online mock qBittorrent client AND an offline client with credentials in URL/password.
	secretPass := "SuperSecretQBPass!9981"
	nowTS := time.Now().UTC().Format(time.RFC3339)
	if _, err := env.dbMgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO download_clients (name, client_type, base_url, username, password_enc, enabled, is_default, verify_tls, default_category, created_at, updated_at)
		VALUES ('MainQB', 'qbittorrent', ?, 'qbadmin', '', 1, 1, 0, '115', ?, ?)
	`, mockQB.URL, nowTS, nowTS); err != nil {
		t.Fatalf("insert online qb: %v", err)
	}
	offlineURL := fmt.Sprintf("http://secretuser:%s@127.0.0.1:1/qb?apikey=TOK_LEAK_123", secretPass)
	if _, err := env.dbMgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO download_clients (name, client_type, base_url, username, password_enc, enabled, is_default, verify_tls, default_category, created_at, updated_at)
		VALUES ('OfflineQB', 'qbittorrent', ?, 'secretuser', '', 1, 0, 0, '115', ?, ?)
	`, offlineURL, nowTS, nowTS); err != nil {
		t.Fatalf("insert offline qb: %v", err)
	}

	// Seed PT push history + 115 transfer job (with secret passcode that must not leak).
	if _, err := env.dbMgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO pt_dispatch_history (site_name, torrent_title, torrent_guid, info_hash, size_bytes, dry_run, status, created_at)
		VALUES ('MockSiteA', 'PT.Push.Sample.2160p', 'g-dl-1', 'ih-dl-1', 2147483648, 0, 'pushed', '2026-12-28T12:00:00Z')
	`); err != nil {
		t.Fatalf("seed pt_dispatch_history: %v", err)
	}
	if _, err := env.dbMgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO quark115_jobs (id, share_url, share_code, passcode, target_cid, target_path, series_name, status, dry_run, total_items, processed_items, created_at, updated_at)
		VALUES ('job-1', 'https://pan.quark.cn/s/SECRET_SHARE_URL', 'sc1', 'PASSCODE_XYZ', '123', '/media/tv', 'Andor S02', 'completed', 0, 4, 4, ?, ?)
	`, time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatalf("seed quark115_jobs: %v", err)
	}

	rec := env.doAdminGet("/api/dashboard/downloads")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	rawBody := rec.Body.String()
	for _, forbidden := range []string{secretPass, "secretuser", "TOK_LEAK_123", "PASSCODE_XYZ", "SECRET_SHARE_URL"} {
		if strings.Contains(rawBody, forbidden) {
			t.Fatalf("sensitive string %q leaked in /api/dashboard/downloads response: %s", forbidden, rawBody)
		}
	}

	var resp struct {
		Status string                 `json:"status"`
		Data   dashboardDownloadsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Status != "success" {
		t.Fatalf("expected status=success, got %q", resp.Status)
	}
	if resp.Data.ConfiguredClients != 2 || resp.Data.OnlineClients != 1 {
		t.Fatalf("expected 2 configured / 1 online clients, got %d/%d", resp.Data.ConfiguredClients, resp.Data.OnlineClients)
	}
	if resp.Data.DlSpeed != 15728640 || resp.Data.UpSpeed != 3670016 {
		t.Fatalf("unexpected speeds: dl=%d up=%d", resp.Data.DlSpeed, resp.Data.UpSpeed)
	}
	if resp.Data.Downloading != 1 || resp.Data.Seeding != 11 || resp.Data.Paused != 1 || resp.Data.Completed != 1 || resp.Data.Total != 14 {
		t.Fatalf("unexpected task counts: %+v", resp.Data)
	}
	if len(resp.Data.Tasks) != 12 {
		t.Fatalf("expected tasks capped at 12, got %d", len(resp.Data.Tasks))
	}
	if resp.Data.Tasks[0].Name != "Severance.S02E01.2160p" || resp.Data.Tasks[0].Progress != 62.5 {
		t.Fatalf("expected active downloading task first, got %+v", resp.Data.Tasks[0])
	}
	if len(resp.Data.PTPushes) != 1 || resp.Data.PTPushes[0].Title != "PT.Push.Sample.2160p" {
		t.Fatalf("expected PT push fallback record, got %+v", resp.Data.PTPushes)
	}
	if resp.Data.Transfers115.Total != 1 || len(resp.Data.Transfers115.Items) != 1 || resp.Data.Transfers115.Items[0].Title != "Andor S02" {
		t.Fatalf("expected 115 transfer summary, got %+v", resp.Data.Transfers115)
	}

	// Verify 5s in-memory cache hits without re-querying mock qBittorrent.
	hitsAfterFirst := qbHits.Load()
	recCached := env.doAdminGet("/api/dashboard/downloads")
	if recCached.Code != http.StatusOK {
		t.Fatalf("cached request failed: %d", recCached.Code)
	}
	if qbHits.Load() != hitsAfterFirst {
		t.Fatalf("expected 5s cache hit (qbHits=%d), got %d", hitsAfterFirst, qbHits.Load())
	}

	// Verify ?refresh=1 bypasses cache.
	recRefresh := env.doAdminGet("/api/dashboard/downloads?refresh=1")
	if recRefresh.Code != http.StatusOK {
		t.Fatalf("refresh request failed: %d", recRefresh.Code)
	}
	if qbHits.Load() <= hitsAfterFirst {
		t.Fatalf("expected ?refresh=1 to bypass cache, qbHits stayed %d", qbHits.Load())
	}
}
