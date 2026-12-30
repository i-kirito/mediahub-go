package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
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
	if resp.Data.Tasks[0].Hash != "h1" || resp.Data.Tasks[0].ClientID <= 0 {
		t.Fatalf("expected stable task key fields (hash=h1, client_id>0), got %+v", resp.Data.Tasks[0])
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

type fakeDashboardDownloader struct {
	mu      sync.Mutex
	calls   int
	lastCfg ingestion.DownloadClientConfig
	err     error
	tasks   []ingestion.DownloadTask
}

func (f *fakeDashboardDownloader) Ping(_ context.Context, _ ingestion.DownloadClientConfig) error {
	return nil
}

func (f *fakeDashboardDownloader) ListTasks(_ context.Context, cfg ingestion.DownloadClientConfig) ([]ingestion.DownloadTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastCfg = cfg
	if f.err != nil {
		return nil, f.err
	}
	out := make([]ingestion.DownloadTask, len(f.tasks))
	copy(out, f.tasks)
	return out, nil
}

func (f *fakeDashboardDownloader) DeleteTasks(_ context.Context, _ ingestion.DownloadClientConfig, _ []string, _ bool) error {
	return nil
}

func (f *fakeDashboardDownloader) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestDashboardDownloads_AuthFailureBackoffResetAndExpiry(t *testing.T) {
	env := newDashboardOverviewTestEnv(t, true)
	ctx := context.Background()
	nowTS := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curNow := nowTS
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	// Seed a single download client via ingestion.
	saved, err := env.ingestionSvc.EnsureSchema(ctx), error(nil)
	if saved != nil {
		t.Fatalf("EnsureSchema: %v", saved)
	}
	if _, err = env.dbMgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO download_clients (id, name, client_type, base_url, username, password_enc, enabled, is_default, verify_tls, default_category, created_at, updated_at)
		VALUES (1, 'TestQB', 'qbittorrent', 'http://127.0.0.1:8080', 'qbuser', 'badpass-1', 1, 1, 0, 'media', ?, ?)
	`, nowTS.Format(time.RFC3339), nowTS.Format(time.RFC3339)); err != nil {
		t.Fatalf("seed client: %v", err)
	}

	fakeDL := &fakeDashboardDownloader{
		err: errors.New("qbittorrent authentication forbidden or IP banned (status=403)"),
	}
	h := newDashboardOverviewHandler(Dependencies{
		DB:        env.dbMgr,
		Ingestion: env.ingestionSvc,
		Logger:    logx.New(logx.Options{Writer: &bytes.Buffer{}}),
	})
	h.downloader = fakeDL
	h.nowFn = nowFn
	h.cacheTTL = 0 // disable short response cache to exercise backoff directly

	// 1. First poll fails with auth error -> records 90s backoff.
	d1 := h.buildDownloadsData(ctx, nowFn())
	if fakeDL.callCount() != 1 {
		t.Fatalf("expected 1 ListTasks call, got %d", fakeDL.callCount())
	}
	if len(d1.Clients) != 1 || d1.Clients[0].Online || !strings.Contains(d1.Clients[0].Error, "403") {
		t.Fatalf("expected offline client with 403 error, got %+v", d1.Clients)
	}

	// 2. Repeated polls within 90s MUST NOT call ListTasks again.
	advance(15 * time.Second)
	d2 := h.buildDownloadsData(ctx, nowFn())
	advance(30 * time.Second)
	d3 := h.buildDownloadsData(ctx, nowFn())
	if fakeDL.callCount() != 1 {
		t.Fatalf("expected backoff to suppress repeated polls (calls=1), got %d", fakeDL.callCount())
	}
	if d2.Clients[0].Online || d2.Clients[0].Error != d1.Clients[0].Error || d3.Clients[0].Error != d1.Clients[0].Error {
		t.Fatalf("expected cached offline auth error during backoff, got d2=%+v d3=%+v", d2.Clients, d3.Clients)
	}

	// 3. Changing credentials immediately invalidates backoff and retries.
	if _, err := env.dbMgr.MediaHub.Writer.ExecContext(ctx, `UPDATE download_clients SET password_enc = 'goodpass-2' WHERE id = 1`); err != nil {
		t.Fatalf("update password: %v", err)
	}
	fakeDL.mu.Lock()
	fakeDL.err = nil
	fakeDL.tasks = []ingestion.DownloadTask{{Hash: "abc", Name: "Sample.mkv", State: "seeding", Progress: 100}}
	fakeDL.mu.Unlock()

	d4 := h.buildDownloadsData(ctx, nowFn())
	if fakeDL.callCount() != 2 {
		t.Fatalf("expected credential change to reset backoff (calls=2), got %d", fakeDL.callCount())
	}
	if !d4.Clients[0].Online || d4.Clients[0].TaskCount != 1 {
		t.Fatalf("expected client online after credential update, got %+v", d4.Clients)
	}

	// 4. Trigger auth error again, advance past 90s cooldown, and verify retry executes cleanly.
	fakeDL.mu.Lock()
	fakeDL.err = errors.New("qbittorrent authentication failed (status=200): Fails.")
	fakeDL.tasks = nil
	fakeDL.mu.Unlock()

	_ = h.buildDownloadsData(ctx, nowFn())
	if fakeDL.callCount() != 3 {
		t.Fatalf("expected calls=3, got %d", fakeDL.callCount())
	}
	advance(89 * time.Second)
	_ = h.buildDownloadsData(ctx, nowFn())
	if fakeDL.callCount() != 3 {
		t.Fatalf("expected backoff still active at 89s (calls=3), got %d", fakeDL.callCount())
	}

	advance(2 * time.Second) // now 91s after failure
	fakeDL.mu.Lock()
	fakeDL.err = nil
	fakeDL.tasks = []ingestion.DownloadTask{{Hash: "def", Name: "Recovered.mkv", State: "downloading", Progress: 50}}
	fakeDL.mu.Unlock()

	d5 := h.buildDownloadsData(ctx, nowFn())
	if fakeDL.callCount() != 4 {
		t.Fatalf("expected retry after cooldown expiry (calls=4), got %d", fakeDL.callCount())
	}
	if !d5.Clients[0].Online || d5.Clients[0].TaskCount != 1 {
		t.Fatalf("expected client online after cooldown expiry, got %+v", d5.Clients)
	}
}

func TestDashboardOverview_LoadDownloadClientsDoesNotFallbackWhenIngestionErrors(t *testing.T) {
	// Open a separate DB for the fallback reader that has a real download_clients row,
	// while wiring h.deps.Ingestion to a closed DB so ListClientsForDispatch returns an error.
	env := newDashboardOverviewTestEnv(t, true)
	ctx := context.Background()
	nowTS := time.Now().UTC().Format(time.RFC3339)
	if _, err := env.dbMgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO download_clients (name, client_type, base_url, username, password_enc, enabled, is_default, verify_tls, default_category, created_at, updated_at)
		VALUES ('FallbackTrapQB', 'qbittorrent', 'http://127.0.0.1:8080', 'admin', 'secret', 1, 1, 0, 'media', ?, ?)
	`, nowTS, nowTS); err != nil {
		t.Fatalf("seed reader db: %v", err)
	}

	closedDir := t.TempDir()
	closedMgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(closedDir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(closedDir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("open temp db: %v", err)
	}
	brokenIngestion := ingestion.NewService(
		ingestion.WithDB(closedMgr.MediaHub.Reader, closedMgr.MediaHub.Writer),
		ingestion.WithTelemetryDB(closedMgr.Telemetry.Reader, closedMgr.Telemetry.Writer),
	)
	if err := brokenIngestion.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema brokenIngestion: %v", err)
	}
	// Close DB so ListClientsForDispatch returns an error.
	_ = closedMgr.Close()

	var logBuf bytes.Buffer
	h := newDashboardOverviewHandler(Dependencies{
		DB:        env.dbMgr,
		Ingestion: brokenIngestion,
		Logger:    logx.New(logx.Options{Writer: &logBuf}),
	})

	clients := h.loadDownloadClients(ctx, env.dbMgr.MediaHub.Reader)
	if clients != nil {
		t.Fatalf("expected nil when h.deps.Ingestion errors (must NOT fall back to passwordless SQL), got %+v", clients)
	}
	if !strings.Contains(logBuf.String(), "dashboard failed to load download clients") {
		t.Fatalf("expected safe warning log on ingestion error, got %q", logBuf.String())
	}
}

func TestDownloaderAdapter_QBLoginReferer403AndRejectsCiphertext(t *testing.T) {
	ctx := context.Background()
	adapter := NewDownloaderAdapter(false)

	var hits atomic.Int32
	var gotLoginReferer string
	var gotDeleteReferer string
	var loginStatus atomic.Int32
	loginStatus.Store(http.StatusOK)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/api/v2/auth/login":
			gotLoginReferer = r.Header.Get("Referer")
			code := int(loginStatus.Load())
			w.WriteHeader(code)
			if code == http.StatusOK {
				_, _ = w.Write([]byte("Ok."))
			} else if code == http.StatusForbidden {
				_, _ = w.Write([]byte("Your IP address has been banned after too many failed authentication attempts."))
			}
		case "/api/v2/torrents/delete":
			gotDeleteReferer = r.Header.Get("Referer")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. Rejects raw ENC2: and enc:v1: ciphertext passwords WITHOUT hitting HTTP server.
	for _, cipherPass := range []string{
		"ENC2:syntheticCiphertextPayload==",
		"  ENC2:paddedCiphertextPayload==  ",
		"enc:v1:syntheticNativePayload",
		"  enc:v1:paddedNativePayload  ",
	} {
		err := adapter.Ping(ctx, ingestion.DownloadClientConfig{
			ClientType: "qbittorrent",
			BaseURL:    srv.URL,
			Username:   "admin",
			Password:   cipherPass,
		})
		if err == nil || !strings.Contains(err.Error(), "qbittorrent password decryption failed") {
			t.Fatalf("expected ciphertext rejection for %q, got %v", cipherPass, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests for ciphertext passwords, got %d", hits.Load())
	}

	// 2. HTTP 403 returns distinct forbidden / IP banned error and sets Referer: baseURL.
	loginStatus.Store(http.StatusForbidden)
	err := adapter.Ping(ctx, ingestion.DownloadClientConfig{
		ClientType: "qbittorrent",
		BaseURL:    srv.URL + "/",
		Username:   "admin",
		Password:   "synthetic-pass",
	})
	if err == nil || !strings.Contains(err.Error(), "forbidden or IP banned (status=403)") {
		t.Fatalf("expected distinct 403 error message, got %v", err)
	}
	if strings.Contains(err.Error(), "synthetic-pass") {
		t.Fatalf("password leaked in 403 error: %v", err)
	}
	if gotLoginReferer != srv.URL {
		t.Fatalf("expected login Referer=%q, got %q", srv.URL, gotLoginReferer)
	}

	// 3. DeleteTasks POST also sets Referer: baseURL.
	loginStatus.Store(http.StatusOK)
	if err := adapter.DeleteTasks(ctx, ingestion.DownloadClientConfig{
		ClientType: "qbittorrent",
		BaseURL:    srv.URL,
		Username:   "admin",
		Password:   "synthetic-pass",
	}, []string{"deadbeef"}, false); err != nil {
		t.Fatalf("DeleteTasks failed: %v", err)
	}
	if gotDeleteReferer != srv.URL {
		t.Fatalf("expected delete Referer=%q, got %q", srv.URL, gotDeleteReferer)
	}
}

func TestNormalizeDashboardTMDBPosterPath(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "raw jpg", raw: "/abcDEF_12-34.jpg", want: "/abcDEF_12-34.jpg"},
		{name: "raw uppercase ext", raw: "/Poster99.JPG", want: "/Poster99.jpg"},
		{name: "raw webp", raw: "/poster_2026.webp", want: "/poster_2026.webp"},
		{name: "full tmdb w500", raw: "https://image.tmdb.org/t/p/w500/kyeqWdyUXW608qlYkRqosgbbJyK.jpg", want: "/kyeqWdyUXW608qlYkRqosgbbJyK.jpg"},
		{name: "full tmdb 443 original png", raw: "https://image.tmdb.org:443/t/p/original/AbCd1234.PNG", want: "/AbCd1234.png"},
		{name: "http rejected", raw: "http://image.tmdb.org/t/p/w185/AbCd1234.jpg", want: ""},
		{name: "foreign host rejected", raw: "https://evil.example/t/p/w185/AbCd1234.jpg", want: ""},
		{name: "userinfo rejected", raw: "https://user:pass@image.tmdb.org/t/p/w185/AbCd1234.jpg", want: ""},
		{name: "query string rejected", raw: "https://image.tmdb.org/t/p/w185/AbCd1234.jpg?x=1", want: ""},
		{name: "fragment rejected", raw: "https://image.tmdb.org/t/p/w185/AbCd1234.jpg#top", want: ""},
		{name: "traversal in path", raw: "/../secret.jpg", want: ""},
		{name: "traversal in url", raw: "https://image.tmdb.org/t/p/../AbCd1234.jpg", want: ""},
		{name: "extra slash rejected", raw: "/nested/AbCd1234.jpg", want: ""},
		{name: "svg rejected", raw: "/AbCd1234.svg", want: ""},
		{name: "too short rejected", raw: "/ab.jpg", want: ""},
		{name: "empty", raw: "   ", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeDashboardTMDBPosterPath(tc.raw); got != tc.want {
				t.Fatalf("normalizeDashboardTMDBPosterPath(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestDashboardSubscriptions_PosterAndEpisodes(t *testing.T) {
	env := newDashboardOverviewTestEnv(t, true)
	w := env.dbMgr.MediaHub.Writer

	rows := []struct {
		title      string
		mediaType  string
		tmdbID     int64
		season     int
		year       int
		poster     string
		totalEps   int
		dlJSON     string
		updatedAt  string
	}{
		{"仙逆", "tv", 234567, 1, 2023, "https://image.tmdb.org/t/p/w500/xianniPoster123.jpg", 24, "[1,2,3,4,5,6]", "2026-12-28T10:03:00Z"},
		{"流浪地球3", "movie", 345678, 0, 2027, "/earth3Poster_99.webp", 0, "[]", "2026-12-28T10:02:00Z"},
		{"异常JSON剧集", "tv", 456789, 2, 2026, "http://evil.example/bad.jpg", 12, "{not-valid-json", "2026-12-28T10:01:00Z"},
	}
	for _, row := range rows {
		if _, err := w.Exec(`
			INSERT INTO content_subscriptions (
				title, media_type, tmdb_id, year, season, poster_path,
				total_episodes, downloaded_episodes_json, source_tag, enabled, status, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'manual', 1, 'active', ?, ?)
		`, row.title, row.mediaType, row.tmdbID, row.year, row.season, row.poster,
			row.totalEps, row.dlJSON, row.updatedAt, row.updatedAt); err != nil {
			t.Fatalf("seed sub %s: %v", row.title, err)
		}
	}

	rec := env.doAdminGet("/api/dashboard/subscriptions")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Status string                     `json:"status"`
		Data   dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Data.Subscriptions) != 3 {
		t.Fatalf("expected 3 subscriptions, got %d", len(resp.Data.Subscriptions))
	}
	if resp.Data.PTDryRun {
		t.Fatalf("expected default pt_dry_run=false, got true")
	}
	first := resp.Data.Subscriptions[0]
	if first.TMDBID != 234567 || first.PosterPath != "/xianniPoster123.jpg" || first.TotalEpisodes != 24 || first.DownloadedEpisodes != 6 {
		t.Fatalf("unexpected first subscription item: %+v", first)
	}
	second := resp.Data.Subscriptions[1]
	if second.TMDBID != 345678 || second.PosterPath != "/earth3Poster_99.webp" || second.TotalEpisodes != 0 || second.DownloadedEpisodes != 0 {
		t.Fatalf("unexpected second subscription item: %+v", second)
	}
	third := resp.Data.Subscriptions[2]
	if third.TMDBID != 456789 || third.PosterPath != "" || third.TotalEpisodes != 12 || third.DownloadedEpisodes != 0 {
		t.Fatalf("expected invalid poster dropped and malformed json tolerated, got %+v", third)
	}
}

func TestDashboardSubscriptions_ExternalPostersAllowedAndUnsafeDropped(t *testing.T) {
	env := newDashboardOverviewTestEnv(t, true)
	w := env.dbMgr.MediaHub.Writer

	doubanPoster := "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg"
	bgmPoster := "https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg"
	bgmHTTPPoster := "http://lain.bgm.tv/pic/cover/l/44/89/707667_JL0l8.jpg"
	bgmHTTPSCanonical := "https://lain.bgm.tv/pic/cover/l/44/89/707667_JL0l8.jpg"

	rows := []struct {
		title     string
		mediaType string
		poster    string
		updatedAt string
	}{
		{"夜店小子", "movie", doubanPoster, "2026-12-28T12:05:00Z"},
		{"轻音少女", "tv", bgmPoster, "2026-12-28T12:04:00Z"},
		{"存量HTTP番剧", "tv", bgmHTTPPoster, "2026-12-28T12:03:00Z"},
		{"TMDB剧集", "tv", "https://image.tmdb.org/t/p/w500/tmdbOk1234.jpg", "2026-12-28T12:02:00Z"},
		{"恶意链接", "movie", "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg?x=1", "2026-12-28T12:01:00Z"},
	}
	for _, row := range rows {
		if _, err := w.Exec(`
			INSERT INTO content_subscriptions (
				title, media_type, tmdb_id, year, season, poster_path,
				total_episodes, downloaded_episodes_json, source_tag, enabled, status, created_at, updated_at
			) VALUES (?, ?, 0, 2026, 0, ?, 0, '[]', 'popular', 1, 'active', ?, ?)
		`, row.title, row.mediaType, row.poster, row.updatedAt, row.updatedAt); err != nil {
			t.Fatalf("seed sub %s: %v", row.title, err)
		}
	}

	rec := env.doAdminGet("/api/dashboard/subscriptions")
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status string                     `json:"status"`
		Data   dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Data.Subscriptions) != 5 {
		t.Fatalf("expected 5 subscriptions, got %d", len(resp.Data.Subscriptions))
	}
	if resp.Data.Subscriptions[0].PosterPath != doubanPoster {
		t.Fatalf("expected douban poster preserved, got %q", resp.Data.Subscriptions[0].PosterPath)
	}
	if resp.Data.Subscriptions[1].PosterPath != bgmPoster {
		t.Fatalf("expected bangumi poster preserved, got %q", resp.Data.Subscriptions[1].PosterPath)
	}
	if resp.Data.Subscriptions[2].PosterPath != bgmHTTPSCanonical {
		t.Fatalf("expected legacy http bangumi poster upgraded to %q, got %q", bgmHTTPSCanonical, resp.Data.Subscriptions[2].PosterPath)
	}
	if resp.Data.Subscriptions[3].PosterPath != "/tmdbOk1234.jpg" {
		t.Fatalf("expected tmdb poster normalized, got %q", resp.Data.Subscriptions[3].PosterPath)
	}
	if resp.Data.Subscriptions[4].PosterPath != "" {
		t.Fatalf("expected unsafe query poster dropped, got %q", resp.Data.Subscriptions[4].PosterPath)
	}
}
