package ptsub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
)

func TestMigrateDispatchHistoryAllowSkippedCloudAndCloudFirstConfig(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)
	w := mgr.MediaHub.Writer
	r := mgr.MediaHub.Reader

	// Recreate legacy pt_dispatch_history (no 'skipped_cloud') and legacy pt_engine_config (no cloud_first_enabled).
	legacyStmts := []string{
		`DROP TABLE IF EXISTS pt_dispatch_history`,
		`CREATE TABLE pt_dispatch_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			subscription_id INTEGER DEFAULT NULL,
			site_id INTEGER DEFAULT NULL,
			site_name TEXT NOT NULL DEFAULT '',
			torrent_title TEXT NOT NULL DEFAULT '',
			torrent_guid TEXT NOT NULL DEFAULT '',
			info_hash TEXT NOT NULL DEFAULT '',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			episode INTEGER NOT NULL DEFAULT 0,
			rule_score INTEGER NOT NULL DEFAULT 0,
			target_client_id INTEGER DEFAULT NULL,
			target_save_path TEXT NOT NULL DEFAULT '',
			dry_run INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'would_push' CHECK(status IN ('would_push', 'pushed', 'skipped_duplicate', 'skipped_in_library', 'failed')),
			message TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX idx_pt_dispatch_history_created ON pt_dispatch_history (created_at DESC, id DESC)`,
		`CREATE INDEX idx_pt_dispatch_history_sub ON pt_dispatch_history (subscription_id, status, dry_run)`,
		`CREATE UNIQUE INDEX idx_pt_dispatch_pushed_hash ON pt_dispatch_history (info_hash) WHERE dry_run = 0 AND status = 'pushed' AND info_hash <> ''`,
		`CREATE UNIQUE INDEX idx_pt_dispatch_pushed_guid ON pt_dispatch_history (torrent_guid) WHERE dry_run = 0 AND status = 'pushed' AND torrent_guid <> ''`,
		`CREATE UNIQUE INDEX idx_pt_dispatch_pushed_sub_ep ON pt_dispatch_history (subscription_id, season, episode) WHERE dry_run = 0 AND status = 'pushed' AND subscription_id IS NOT NULL AND season > 0 AND episode > 0`,
		`INSERT INTO pt_dispatch_history (id, subscription_id, site_id, site_name, torrent_title, torrent_guid, info_hash, size_bytes, season, episode, rule_score, target_save_path, dry_run, status, message, created_at)
			VALUES (10, 42, 1, 'LegacySite', 'Legacy.Movie.2025.2160p', 'legacy-guid-1', '0123456789abcdef0123456789abcdef01234567', 1024, 1, 3, 88, '/media/待上传/', 0, 'pushed', 'ok', '2026-01-01T00:00:00Z')`,
		`UPDATE sqlite_sequence SET seq = 25 WHERE name = 'pt_dispatch_history'`,
		`DROP TABLE IF EXISTS pt_engine_config`,
		`CREATE TABLE pt_engine_config (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			rss_enabled INTEGER NOT NULL DEFAULT 0,
			rss_interval_minutes INTEGER NOT NULL DEFAULT 15,
			dry_run_default INTEGER NOT NULL DEFAULT 0,
			default_client_id INTEGER DEFAULT NULL,
			default_save_path TEXT NOT NULL DEFAULT '/media/待上传/',
			default_category TEXT NOT NULL DEFAULT '115',
			prefer_free_only INTEGER NOT NULL DEFAULT 0,
			max_push_per_tick INTEGER NOT NULL DEFAULT 10,
			skip_in_library INTEGER NOT NULL DEFAULT 1,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO pt_engine_config (id, rss_enabled, rss_interval_minutes, dry_run_default, default_save_path, default_category, prefer_free_only, max_push_per_tick, skip_in_library, updated_at)
			VALUES (1, 1, 20, 0, '/media/custom/', '115', 1, 25, 1, '2026-01-01T00:00:00Z')`,
	}
	for _, stmt := range legacyStmts {
		if _, err := w.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("legacy setup %q: %v", stmt, err)
		}
	}

	svc := NewService(WithDB(r, w, []byte("ptsub-migration-test-key-01234567")))
	for i := 0; i < 2; i++ {
		if err := svc.EnsureSchema(ctx); err != nil {
			t.Fatalf("EnsureSchema #%d: %v", i+1, err)
		}
	}

	// 1. Verify historical row and sequence preserved.
	var title, status string
	if err := r.QueryRowContext(ctx, `SELECT torrent_title, status FROM pt_dispatch_history WHERE id = 10`).Scan(&title, &status); err != nil {
		t.Fatalf("historical row lost: %v", err)
	}
	if title != "Legacy.Movie.2025.2160p" || status != StatusPushed {
		t.Fatalf("historical row corrupted: title=%q status=%q", title, status)
	}

	// 2. Verify 'skipped_cloud' insert succeeds and sequence continues after 25.
	subID := int64(42)
	rec, err := svc.store.RecordDispatch(ctx, DispatchHistoryItem{
		SubscriptionID: &subID,
		SiteName:       "LegacySite",
		TorrentTitle:   "CloudFirst.Skipped.Movie.2026.2160p",
		TorrentGUID:    "guid-cloud-1",
		DryRun:         false,
		Status:         StatusSkippedCloud,
		Message:        "网盘优先已转存",
	})
	if err != nil {
		t.Fatalf("RecordDispatch skipped_cloud failed: %v", err)
	}
	if rec.ID <= 25 {
		t.Fatalf("expected autoincrement sequence > 25, got %d", rec.ID)
	}

	// 3. Verify all unique indexes were preserved after rebuild.
	for _, idxName := range []string{
		"idx_pt_dispatch_history_created",
		"idx_pt_dispatch_history_sub",
		"idx_pt_dispatch_pushed_hash",
		"idx_pt_dispatch_pushed_guid",
		"idx_pt_dispatch_pushed_sub_ep",
	} {
		var found string
		if err := r.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'pt_dispatch_history' AND name = ?`, idxName).Scan(&found); err != nil {
			t.Fatalf("expected index %s preserved after migration, err=%v", idxName, err)
		}
	}
	if _, err := svc.store.RecordDispatch(ctx, DispatchHistoryItem{
		SubscriptionID: &subID,
		SiteName:       "LegacySite",
		TorrentTitle:   "Duplicate GUID",
		TorrentGUID:    "legacy-guid-1",
		DryRun:         false,
		Status:         StatusPushed,
	}); err == nil || !isUniqueErr(err) {
		t.Fatalf("expected unique guid index enforcement after migration, got err=%v", err)
	}
	if _, err := svc.store.RecordDispatch(ctx, DispatchHistoryItem{
		SubscriptionID: &subID,
		SiteName:       "LegacySite",
		TorrentTitle:   "Duplicate Sub Ep",
		TorrentGUID:    "different-guid",
		Season:         1,
		Episode:        3,
		DryRun:         false,
		Status:         StatusPushed,
	}); err == nil || !isUniqueErr(err) {
		t.Fatalf("expected unique (subscription_id, season, episode) index enforcement after migration, got err=%v", err)
	}

	// 4. Verify pt_engine_config gained cloud_first_enabled=true while preserving custom settings.
	cfg, err := svc.GetConfigView(ctx)
	if err != nil {
		t.Fatalf("GetConfigView: %v", err)
	}
	if !cfg.CloudFirstEnabled {
		t.Fatal("expected migrated cloud_first_enabled default to true")
	}
	if !cfg.RSSEnabled || cfg.MaxPushPerTick != 25 || cfg.DefaultSavePath != "/media/custom/" {
		t.Fatalf("existing config overwritten during migration: %+v", cfg)
	}

	// 5. Verify PatchConfig toggles cloud_first_enabled and preserves it on unrelated partial updates.
	f := false
	updated, err := svc.PatchConfig(ctx, EngineConfigUpdateRequest{CloudFirstEnabled: &f})
	if err != nil || updated.CloudFirstEnabled {
		t.Fatalf("PatchConfig cloud_first_enabled=false failed: %+v err=%v", updated, err)
	}
	maxPush := 30
	updated2, err := svc.PatchConfig(ctx, EngineConfigUpdateRequest{MaxPushPerTick: &maxPush})
	if err != nil || updated2.CloudFirstEnabled || updated2.MaxPushPerTick != 30 {
		t.Fatalf("partial PatchConfig clobbered cloud_first_enabled: %+v err=%v", updated2, err)
	}
}

func newCloudFirstMockQBServer(t *testing.T, addCalls *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/v2/auth/login"):
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "mock-sid"})
			_, _ = w.Write([]byte("Ok."))
		case strings.HasSuffix(r.URL.Path, "/api/v2/torrents/add"):
			addCalls.Add(1)
			_, _ = w.Write([]byte("Ok."))
		case strings.HasSuffix(r.URL.Path, "/api/v2/torrents/info"):
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newCloudFirstMockRSSServer(t *testing.T, rssXML *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "download.php") {
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(sampleBencodeTorrent("Mock.Release.2026.2160p.mkv"))
			return
		}
		w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
		if v, ok := rssXML.Load().(string); ok {
			_, _ = w.Write([]byte(v))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRunRSSBlockedByFBZFulfilledInFlightMovieAndTVTTLs(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	mgr, _ := openTestDB(t)
	subSvc := subscription.NewService(
		subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		subscription.WithNowFunc(nowFn),
	)
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	movieSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "Dune Part Two",
		MediaType: "movie",
		TMDBID:    88001,
		SourceTag: "fbz_subscription",
	})
	if err != nil {
		t.Fatal(err)
	}
	tvSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "Three Body",
		MediaType: "tv",
		TMDBID:    88002,
		Season:    1,
		SourceTag: "fbz_subscription",
	})
	if err != nil {
		t.Fatal(err)
	}

	fulfilledAt := now.Format(time.RFC3339Nano)
	for _, row := range []struct {
		fbzID string
		subID int64
	}{
		{"fbz-movie-ttl", movieSub.ID},
		{"fbz-tv-ttl", tvSub.ID},
	} {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO subscription_fbz_links
				(fbz_sub_id, subscription_id, plugin_id, fbz_enabled, fbz_last_status, fbz_last_message, fbz_fulfilled_at, synced_at)
			VALUES (?, ?, 'community.source.hdhive', 1, 'fulfilled', '转存完成', ?, ?)
		`, row.fbzID, row.subID, fulfilledAt, fulfilledAt); err != nil {
			t.Fatal(err)
		}
	}

	var qbCalls atomic.Int32
	qbSrv := newCloudFirstMockQBServer(t, &qbCalls)
	var rssXML atomic.Value
	rssSrv := newCloudFirstMockRSSServer(t, &rssXML)

	ptSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("ptsub-fbz-ttl-test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{clients: []DownloadClientInfo{{
			ID: 1, Name: "MockQB", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Enabled: true, IsDefault: true,
		}}}),
		WithNowFunc(nowFn),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ptSvc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "MockTracker", SiteURL: rssSrv.URL, AdapterType: AdapterRSSGeneric, RSSURL: rssSrv.URL + "/rss.xml",
	}); err != nil {
		t.Fatal(err)
	}

	buildFeed := func(guidSuffix string) string {
		return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Mock</title>
  <item>
    <title>Dune.Part.Two.2024.2160p.BluRay.HEVC</title>
    <guid>dune-%s</guid>
    <link>magnet:?xt=urn:btih:111111111111111111111111111111111111111%s&amp;dn=Dune</link>
  </item>
  <item>
    <title>Three.Body.2023.S01E01.1080p.WEB-DL.HEVC.中字</title>
    <guid>threebody-%s</guid>
    <link>magnet:?xt=urn:btih:222222222222222222222222222222222222222%s&amp;dn=ThreeBody</link>
  </item>
</channel></rss>`, guidSuffix, guidSuffix, guidSuffix, guidSuffix)
	}

	dry := false
	// T+1h: BOTH movie (48h TTL) and TV (4h TTL) must be blocked by FBZ fulfilled guard.
	now = now.Add(1 * time.Hour)
	rssXML.Store(buildFeed("1"))
	res1, err := ptSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunRSS T+1h: %v", err)
	}
	if res1.SkippedCloud != 2 || res1.PushedCount != 0 || qbCalls.Load() != 0 {
		t.Fatalf("T+1h expected 2 skipped_cloud and 0 pushed, got %+v qbCalls=%d", res1, qbCalls.Load())
	}

	// T+5h: TV (past 4h TTL) is allowed to push; Movie (still within 48h TTL) remains blocked.
	now = now.Add(4 * time.Hour)
	rssXML.Store(buildFeed("2"))
	res2, err := ptSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunRSS T+5h: %v", err)
	}
	if res2.SkippedCloud != 1 || res2.PushedCount != 1 || qbCalls.Load() != 1 {
		t.Fatalf("T+5h expected 1 skipped_cloud (movie) and 1 pushed (tv), got %+v qbCalls=%d", res2, qbCalls.Load())
	}

	// T+49h: Movie (past 48h TTL) is now allowed to push!
	now = now.Add(44 * time.Hour)
	rssXML.Store(fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Mock</title>
  <item>
    <title>Dune.Part.Two.2024.2160p.BluRay.HEVC</title>
    <guid>dune-3</guid>
    <link>magnet:?xt=urn:btih:3333333333333333333333333333333333333333&amp;dn=Dune3</link>
  </item>
</channel></rss>`))
	res3, err := ptSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunRSS T+49h: %v", err)
	}
	if res3.SkippedCloud != 0 || res3.PushedCount != 1 || qbCalls.Load() != 2 {
		t.Fatalf("T+49h expected movie unblocked and pushed, got %+v qbCalls=%d", res3, qbCalls.Load())
	}
}

func TestRunRSSBlockedByCloudReservationMovieAndEpisodeGranularity(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	mgr, _ := openTestDB(t)
	subSvc := subscription.NewService(
		subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		subscription.WithNowFunc(nowFn),
	)
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	store := subscription.NewStore(mgr.MediaHub.Reader, mgr.MediaHub.Writer, nowFn)

	movieSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "Interstellar",
		MediaType: "movie",
		TMDBID:    89001,
	})
	if err != nil {
		t.Fatal(err)
	}
	tvSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "Severance",
		MediaType: "tv",
		TMDBID:    89002,
		Season:    1,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := store.RecordCloudTransfer(ctx, *movieSub, 0, nil, true, "hdhive", "Interstellar.2160p", 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordCloudTransfer(ctx, *tvSub, 1, []int{1}, false, "hdhive", "Severance.S01E01.2160p", 24*time.Hour); err != nil {
		t.Fatal(err)
	}

	var qbCalls atomic.Int32
	qbSrv := newCloudFirstMockQBServer(t, &qbCalls)
	var rssXML atomic.Value
	rssSrv := newCloudFirstMockRSSServer(t, &rssXML)

	ptSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("ptsub-resv-test-key-0123456789012")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{clients: []DownloadClientInfo{{
			ID: 1, Name: "MockQB", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Enabled: true, IsDefault: true,
		}}}),
		WithNowFunc(nowFn),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ptSvc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "MockTracker", SiteURL: rssSrv.URL, AdapterType: AdapterRSSGeneric, RSSURL: rssSrv.URL + "/rss.xml",
	}); err != nil {
		t.Fatal(err)
	}

	rssXML.Store(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Mock</title>
  <item>
    <title>Interstellar.2014.2160p.BluRay.HEVC</title>
    <guid>interstellar-1</guid>
    <link>magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&amp;dn=Interstellar</link>
  </item>
  <item>
    <title>Severance.2022.S01E01.1080p.WEB-DL.HEVC.中字</title>
    <guid>sev-e01</guid>
    <link>magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb&amp;dn=SevE01</link>
  </item>
  <item>
    <title>Severance.2022.S01E02.1080p.WEB-DL.HEVC.中字</title>
    <guid>sev-e02</guid>
    <link>magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc&amp;dn=SevE02</link>
  </item>
</channel></rss>`)

	dry := false
	res, err := ptSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunRSS: %v", err)
	}
	// Movie blocked (1), Severance S01E01 blocked (1), Severance S01E02 pushed (1).
	if res.SkippedCloud != 2 || res.PushedCount != 1 || qbCalls.Load() != 1 {
		t.Fatalf("expected 2 skipped_cloud (movie + S01E01) and 1 pushed (S01E02), got %+v qbCalls=%d", res, qbCalls.Load())
	}

	// Manual PushCandidate MUST still work for a movie with active cloud reservation.
	manualRes, err := ptSvc.PushCandidate(ctx, PushRequest{
		SubscriptionID: &movieSub.ID,
		Title:          "Interstellar.2014.2160p.REMUX",
		MagnetURL:      "magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd&dn=InterstellarRemux",
		DryRun:         &dry,
	})
	if err != nil || manualRes.Status != StatusPushed || qbCalls.Load() != 2 {
		t.Fatalf("manual PushCandidate should bypass cloud-first guard, got %+v err=%v qbCalls=%d", manualRes, err, qbCalls.Load())
	}
}

func TestRunRSSCloudFirstSuccessSkipsQBAndMarksSeen(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 12, 9, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	mgr, _ := openTestDB(t)
	subSvc := subscription.NewService(
		subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		subscription.WithNowFunc(nowFn),
	)
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	movieSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "Oppenheimer",
		MediaType: "movie",
		TMDBID:    90001,
	})
	if err != nil {
		t.Fatal(err)
	}

	var cloudSearchCalls, cloudTransferCalls atomic.Int32
	subSvc.AttachUnifiedResourcePipeline(subscription.UnifiedResourcePipeline{
		Search: func(_ context.Context, _ resources.Query) resources.Result {
			cloudSearchCalls.Add(1)
			return resources.Result{
				AttemptedProviders: []string{"hdhive"},
				Items: []map[string]any{{
					"provider":         "hdhive",
					"slug":             "opp-4k",
					"title":            "Oppenheimer.2023.2160p.BluRay.HEVC",
					"check_115_status": "valid",
				}},
			}
		},
		Transfer: func(_ context.Context, req subscription.TransferRequest) (*subscription.TransferOutcome, error) {
			cloudTransferCalls.Add(1)
			return &subscription.TransferOutcome{
				Triggered:  true,
				Success:    true,
				DryRun:     req.DryRun,
				Provider:   "hdhive",
				Candidate:  req.Candidate.Title,
				TargetPath: req.TargetPath,
			}, nil
		},
	})

	var qbCalls atomic.Int32
	qbSrv := newCloudFirstMockQBServer(t, &qbCalls)
	var rssXML atomic.Value
	rssXML.Store(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Mock</title>
  <item>
    <title>Oppenheimer.2023.2160p.BluRay.HEVC</title>
    <guid>opp-guid-1</guid>
    <link>magnet:?xt=urn:btih:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee&amp;dn=Opp</link>
  </item>
</channel></rss>`)
	rssSrv := newCloudFirstMockRSSServer(t, &rssXML)

	ptSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("ptsub-cf-ok-test-key-012345678901")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{clients: []DownloadClientInfo{{
			ID: 1, Name: "MockQB", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Enabled: true, IsDefault: true,
		}}}),
		WithNowFunc(nowFn),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	site, err := ptSvc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "MockTracker", SiteURL: rssSrv.URL, AdapterType: AdapterRSSGeneric, RSSURL: rssSrv.URL + "/rss.xml",
	})
	if err != nil {
		t.Fatal(err)
	}

	dry := false
	res, err := ptSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunRSS: %v", err)
	}
	if res.SkippedCloud != 1 || res.PushedCount != 0 || qbCalls.Load() != 0 {
		t.Fatalf("expected cloud-first transfer to skip QB: %+v qbCalls=%d", res, qbCalls.Load())
	}
	if cloudSearchCalls.Load() != 1 || cloudTransferCalls.Load() != 1 {
		t.Fatalf("expected 1 cloud search & 1 transfer, got search=%d transfer=%d", cloudSearchCalls.Load(), cloudTransferCalls.Load())
	}

	// Second tick: RSS item must be marked seen.
	res2, err := ptSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunRSS second tick: %v", err)
	}
	if res2.MatchedTotal != 0 || len(res2.SiteSummaries) != 1 || res2.SiteSummaries[0].SeenSkipped != 1 {
		t.Fatalf("expected item marked seen after cloud-first skip, got %+v", res2)
	}

	// Subscription metadata updated.
	updatedSub, err := subSvc.GetContent(ctx, movieSub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updatedSub.LastProvider != "hdhive" || updatedSub.MatchCount != 1 || updatedSub.LastMatchedAt == "" {
		t.Fatalf("expected subscription updated on cloud-first transfer, got %+v", updatedSub)
	}

	// Dispatch history recorded skipped_cloud.
	hist, err := ptSvc.ListHistory(ctx, HistoryFilter{Status: StatusSkippedCloud, SiteID: site.ID})
	if err != nil || hist.Total != 1 {
		t.Fatalf("expected 1 skipped_cloud history row, got %+v err=%v", hist, err)
	}
}

func TestRunRSSCloudFirstMissFallsBackToQBWithNegativeCacheAcrossSites(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 13, 9, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	mgr, _ := openTestDB(t)
	subSvc := subscription.NewService(
		subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		subscription.WithNowFunc(nowFn),
	)
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "Blade Runner 2049",
		MediaType: "movie",
		TMDBID:    91001,
	}); err != nil {
		t.Fatal(err)
	}

	var cloudSearchCalls atomic.Int32
	subSvc.AttachUnifiedResourcePipeline(subscription.UnifiedResourcePipeline{
		Search: func(_ context.Context, _ resources.Query) resources.Result {
			cloudSearchCalls.Add(1)
			return resources.Result{AttemptedProviders: []string{"hdhive"}}
		},
		Transfer: func(_ context.Context, _ subscription.TransferRequest) (*subscription.TransferOutcome, error) {
			t.Fatal("transfer should not be called when search returns no candidates")
			return nil, nil
		},
	})

	var qbCalls atomic.Int32
	qbSrv := newCloudFirstMockQBServer(t, &qbCalls)
	var rssXMLA, rssXMLB atomic.Value
	rssXMLA.Store(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>SiteA</title>
  <item>
    <title>Blade.Runner.2049.2017.2160p.BluRay.HEVC</title>
    <guid>br-site-a-1</guid>
    <link>magnet:?xt=urn:btih:1234567890abcdef1234567890abcdef12345678&amp;dn=BR2049A</link>
  </item>
</channel></rss>`)
	rssXMLB.Store(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>SiteB</title>
  <item>
    <title>Blade.Runner.2049.2017.2160p.BluRay.HEVC.REPACK</title>
    <guid>br-site-b-1</guid>
    <link>magnet:?xt=urn:btih:abcdef1234567890abcdef1234567890abcdef12&amp;dn=BR2049B</link>
  </item>
</channel></rss>`)
	srvA := newCloudFirstMockRSSServer(t, &rssXMLA)
	srvB := newCloudFirstMockRSSServer(t, &rssXMLB)

	ptSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("ptsub-cf-miss-test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{clients: []DownloadClientInfo{{
			ID: 1, Name: "MockQB", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Enabled: true, IsDefault: true,
		}}}),
		WithNowFunc(nowFn),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ptSvc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "SiteA", Domain: "sitea.example", SiteURL: srvA.URL, AdapterType: AdapterRSSGeneric, RSSURL: srvA.URL + "/rss.xml",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ptSvc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "SiteB", Domain: "siteb.example", SiteURL: srvB.URL, AdapterType: AdapterRSSGeneric, RSSURL: srvB.URL + "/rss.xml",
	}); err != nil {
		t.Fatal(err)
	}

	dry := false
	res, err := ptSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunRSS: %v", err)
	}
	// Cloud search called ONCE across both sites thanks to 30m negative cache; SiteA pushed to QB; SiteB deduped.
	if cloudSearchCalls.Load() != 1 {
		t.Fatalf("expected 1 cloud search across 2 sites due to negative cache, got %d", cloudSearchCalls.Load())
	}
	if res.PushedCount != 1 || res.SkippedDup != 1 || res.SkippedCloud != 0 || qbCalls.Load() != 1 {
		t.Fatalf("expected fallback push on SiteA and dedupe on SiteB, got %+v qbCalls=%d", res, qbCalls.Load())
	}
}

func TestRunRSSDryRunChecksInFlightWithoutTriggeringCloudTransfer(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 14, 9, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return now }

	mgr, _ := openTestDB(t)
	subSvc := subscription.NewService(
		subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		subscription.WithNowFunc(nowFn),
	)
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	store := subscription.NewStore(mgr.MediaHub.Reader, mgr.MediaHub.Writer, nowFn)

	inFlightSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "Arrival",
		MediaType: "movie",
		TMDBID:    92001,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordCloudTransfer(ctx, *inFlightSub, 0, nil, true, "hdhive", "Arrival.2160p", 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "Tenet",
		MediaType: "movie",
		TMDBID:    92002,
	}); err != nil {
		t.Fatal(err)
	}

	var cloudSearchCalls, cloudTransferCalls atomic.Int32
	subSvc.AttachUnifiedResourcePipeline(subscription.UnifiedResourcePipeline{
		Search: func(_ context.Context, _ resources.Query) resources.Result {
			cloudSearchCalls.Add(1)
			return resources.Result{}
		},
		Transfer: func(_ context.Context, _ subscription.TransferRequest) (*subscription.TransferOutcome, error) {
			cloudTransferCalls.Add(1)
			return nil, nil
		},
	})

	var rssXML atomic.Value
	rssXML.Store(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>DryRun</title>
  <item>
    <title>Arrival.2016.2160p.BluRay.HEVC</title>
    <guid>arrival-dry-1</guid>
    <link>magnet:?xt=urn:btih:1111222233334444555566667777888899990000&amp;dn=Arrival</link>
  </item>
  <item>
    <title>Tenet.2020.2160p.BluRay.HEVC</title>
    <guid>tenet-dry-1</guid>
    <link>magnet:?xt=urn:btih:0000999988887777666655554444333322221111&amp;dn=Tenet</link>
  </item>
</channel></rss>`)
	rssSrv := newCloudFirstMockRSSServer(t, &rssXML)

	ptSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("ptsub-dryrun-test-key-01234567890")),
		WithSubscriptionService(subSvc),
		WithNowFunc(nowFn),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ptSvc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "DryTracker", SiteURL: rssSrv.URL, AdapterType: AdapterRSSGeneric, RSSURL: rssSrv.URL + "/rss.xml",
	}); err != nil {
		t.Fatal(err)
	}

	dry := true
	res, err := ptSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunRSS dry_run: %v", err)
	}
	if res.SkippedCloud != 1 || res.WouldPushCount != 1 {
		t.Fatalf("expected 1 skipped_cloud (in-flight Arrival) and 1 would_push (Tenet), got %+v", res)
	}
	if cloudSearchCalls.Load() != 0 || cloudTransferCalls.Load() != 0 {
		t.Fatalf("dry_run MUST NOT trigger real cloud search/transfer, got search=%d transfer=%d", cloudSearchCalls.Load(), cloudTransferCalls.Load())
	}
}
