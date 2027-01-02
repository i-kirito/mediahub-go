package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/platform/db"
)

type gapTestPTClientProvider struct {
	clients []ptsub.DownloadClientInfo
}

func (p gapTestPTClientProvider) ListDownloadClients(context.Context, bool) ([]ptsub.DownloadClientInfo, error) {
	return p.clients, nil
}

func TestGapResourcePipelineOrdersCloudBeforeMagnets(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	hub := resourcehub.NewService(resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, nil))
	if err := hub.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"sidhub", "hhkan", "mikan", "dian115", "guanying"} {
		enabled := true
		if _, err := hub.UpdateProvider(ctx, key, resourcehub.ProviderConfigUpdateRequest{Enabled: &enabled}); err != nil {
			t.Fatalf("enable %s: %v", key, err)
		}
	}

	pipe := NewGapResourcePipeline(&resources.MultiSourceRouter{}, hub, nil, nil, mgr.MediaHub.Reader)
	order, err := pipe.Sources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	idx := func(key string) int { return slices.Index(order, key) }
	for _, cloud := range []string{"aiying", "hdhive", "tg_monitor", "sidhub", "dian115", "guanying"} {
		if idx(cloud) < 0 {
			t.Fatalf("missing enabled cloud provider %s in %v", cloud, order)
		}
		for _, mag := range []string{"hhkan", "mikan"} {
			if idx(mag) < 0 {
				t.Fatalf("missing enabled magnet provider %s in %v", mag, order)
			}
			if idx(cloud) > idx(mag) {
				t.Fatalf("cloud provider %s (idx=%d) must run before magnet provider %s (idx=%d): %v", cloud, idx(cloud), mag, idx(mag), order)
			}
		}
	}
}

func TestNewGapPTFallbackFilteringDedupeCapAndDryRun(t *testing.T) {
	ctx := context.Background()
	mgr, err := db.Open(ctx, db.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	// Minimal download_task_links table matching production schema for dedupe check.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS download_task_links (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			client_id INTEGER NOT NULL DEFAULT 0,
			task_id TEXT NOT NULL,
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			title TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'downloading'
		)
	`); err != nil {
		t.Fatal(err)
	}

	var qbAdds atomic.Int32
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			qbAdds.Add(1)
			_, _ = w.Write([]byte("Ok."))
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbSrv.Close()

	var ptFeedSrvURL string
	ptSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>MockPT</title>
  <item>
    <title>TestShow S01E01 2160p CAM</title>
    <guid>guid-cam</guid>
    <enclosure url="magnet:?xt=urn:btih:1111111111111111111111111111111111111111" type="application/x-bittorrent"/>
  </item>
  <item>
    <title>OtherShow S01E01 1080p WEB-DL</title>
    <guid>guid-wrong</guid>
    <enclosure url="magnet:?xt=urn:btih:2222222222222222222222222222222222222222" type="application/x-bittorrent"/>
  </item>
  <item>
    <title>TestShow S02E01 1080p WEB-DL</title>
    <guid>guid-wrong-season</guid>
    <enclosure url="magnet:?xt=urn:btih:3333333333333333333333333333333333333333" type="application/x-bittorrent"/>
  </item>
  <item>
    <title>TestShow S01E01 /BDMV/STREAM/00001.m2ts</title>
    <guid>guid-bdmv</guid>
    <enclosure url="magnet:?xt=urn:btih:4444444444444444444444444444444444444444" type="application/x-bittorrent"/>
  </item>
  <item>
    <title>TestShow S01E01 1080p BluRay DTS.iso</title>
    <guid>guid-iso-ok</guid>
    <enclosure url="magnet:?xt=urn:btih:5555555555555555555555555555555555555555" type="application/x-bittorrent"/>
  </item>
  <item>
    <title>TestShow S01E02 1080p HDTV.ts</title>
    <guid>guid-ts-ext-ok</guid>
    <enclosure url="magnet:?xt=urn:btih:6666666666666666666666666666666666666666" type="application/x-bittorrent"/>
  </item>
  <item>
    <title>TestShow S01E03 2160p WEB-DL</title>
    <guid>guid-dup-link</guid>
    <enclosure url="magnet:?xt=urn:btih:7777777777777777777777777777777777777777" type="application/x-bittorrent"/>
  </item>
</channel></rss>`))
		_ = ptFeedSrvURL
	}))
	defer ptSrv.Close()
	ptFeedSrvURL = ptSrv.URL

	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	ptKey := make([]byte, 32)
	for i := range ptKey {
		ptKey[i] = byte(i + 1)
	}
	ptSvc := ptsub.NewService(
		ptsub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, ptKey),
		ptsub.WithSubscriptionService(subSvc),
		ptsub.WithHTTPClient(ptSrv.Client()),
		ptsub.WithQBHTTPClient(qbSrv.Client()),
		ptsub.WithDownloadClientProvider(gapTestPTClientProvider{clients: []ptsub.DownloadClientInfo{
			{ID: 1, Name: "MockQB", ClientType: "qbittorrent", BaseURL: qbSrv.URL, Enabled: true, IsDefault: true},
		}}),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	boolTrue := true
	if _, err := ptSvc.CreateSite(ctx, ptsub.PTSiteUpsertRequest{
		Name: "MockPT", SiteURL: ptSrv.URL, RSSURL: ptSrv.URL, AdapterType: ptsub.AdapterRSSGeneric,
		Enabled: &boolTrue, SearchEnabled: &boolTrue,
	}); err != nil {
		t.Fatal(err)
	}
	maxTick := 2
	if _, err := ptSvc.PatchConfig(ctx, ptsub.EngineConfigUpdateRequest{MaxPushPerTick: &maxTick}); err != nil {
		t.Fatal(err)
	}

	// Mark S01E03 already in download_task_links.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO download_task_links (client_id, task_id, tmdb_id, season, title, status)
		VALUES (1, '7777777777777777777777777777777777777777', 9001, 1, 'TestShow S01E03', 'downloading')
	`); err != nil {
		t.Fatal(err)
	}

	fb := NewGapPTFallback(ptSvc, subSvc, mgr.MediaHub.Reader)
	if got := fb.EffectiveMaxPush(ctx, 5); got != 2 {
		t.Fatalf("EffectiveMaxPush(5) with max_push_per_tick=2 = %d, want 2", got)
	}

	q := resources.Query{Title: "TestShow", MediaType: "tv", TMDBID: 9001, Season: 1, Episodes: []int{1, 2, 3}}
	cands, code := fb.Search(ctx, q, nil)
	if code != resources.NoMatch {
		t.Fatalf("unexpected search code: %s", code)
	}
	if len(cands) != 2 {
		t.Fatalf("expected exactly 2 valid candidates (single .iso and .ts ext), got %d: %+v", len(cands), cands)
	}
	titles := []string{cands[0].Title, cands[1].Title}
	for _, want := range []string{"TestShow S01E01 1080p BluRay DTS.iso", "TestShow S01E02 1080p HDTV.ts"} {
		if !slices.Contains(titles, want) {
			t.Fatalf("missing expected candidate %q in %v", want, titles)
		}
	}

	// Verify dry-run uses Search only with 0 qB pushes and 0 dispatch history rows.
	var histCount int
	if qbAdds.Load() != 0 {
		t.Fatalf("Search unexpectedly pushed to qBittorrent: %d", qbAdds.Load())
	}
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM pt_dispatch_history`).Scan(&histCount)
	if histCount != 0 {
		t.Fatalf("Search unexpectedly wrote pt_dispatch_history: %d", histCount)
	}

	// Real push dispatches to qBittorrent and records pt_dispatch_history.
	pushed, dup, err := fb.Push(ctx, q, cands[0], cands[0].Episodes)
	if err != nil || !pushed || dup || qbAdds.Load() != 1 {
		t.Fatalf("push failed: pushed=%v dup=%v err=%v qbAdds=%d", pushed, dup, err, qbAdds.Load())
	}

	// Second push of the same candidate is deduplicated.
	pushed2, dup2, err2 := fb.Push(ctx, q, cands[0], cands[0].Episodes)
	if err2 != nil || pushed2 || !dup2 || qbAdds.Load() != 1 {
		t.Fatalf("expected duplicate guard, got pushed=%v dup=%v err=%v qbAdds=%d", pushed2, dup2, err2, qbAdds.Load())
	}
}

func TestHHKanGapStrictMatchAndDryRunSkipsResolve(t *testing.T) {
	ctx := context.Background()
	var resolveCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`{"items":[
				{"vodId":"bad-seq","title":"Dark 2","type":"电视剧","year":"2020"},
				{"vodId":"good","title":"Dark","type":"电视剧","year":"2017"}
			]}`))
		case "/bt":
			if r.URL.Query().Get("vodId") != "good" {
				t.Fatalf("should not probe rejected sequel card: %s", r.URL.Query().Get("vodId"))
			}
			_ = json.NewEncoder(w).Encode(plugins.HHKanBTResult{
				Title: "Dark",
				HasBT: true,
				Count: 2,
				Items: []plugins.HHKanBTItem{
					{MagnetID: "m-cam", Name: "Dark S01E01 1080p CAM"},
					{MagnetID: "m-ok", Name: "Dark S01E01 1080p WEB-DL"},
				},
			})
		case "/magnet":
			resolveCalls.Add(1)
			_, _ = w.Write([]byte(`{"name":"Dark S01E01 1080p WEB-DL","magnet":"magnet:?xt=urn:btih:8888888888888888888888888888888888888888"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	mgr, err := db.Open(ctx, db.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	hub := resourcehub.NewService(resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, nil))
	if err := hub.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	pluginSvc := plugins.NewService(
		plugins.WithDryRun(false),
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithCloud115Client(&stub115ForHHKanGap{}),
	)
	if _, err := pluginSvc.EnablePlugin(ctx, "cloud115"); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "123"}, "test"); err != nil {
		t.Fatal(err)
	}
	pluginSvc.SetHHKanConfigProvider(func(context.Context) (plugins.HHKanRuntimeConfig, error) {
		return plugins.HHKanRuntimeConfig{
			Enabled:          true,
			BaseURL:          srv.URL,
			OfflineDryRun:    false,
			OfflineTargetCID: "123",
		}, nil
	})
	adapter := unifiedSubscriptionAdapter{hub: hub, plugins: pluginSvc, db: mgr.MediaHub.Reader}
	rows, code := adapter.searchHHKanGap(ctx, resources.Query{
		Title: "Dark", MediaType: "tv", Year: 2017, Season: 1, Episodes: []int{1}, DryRun: true,
	})
	if code != "" || len(rows) != 1 || resolveCalls.Load() != 0 {
		t.Fatalf("expected 1 dry-run row with 0 magnet resolves, got rows=%+v code=%s resolves=%d", rows, code, resolveCalls.Load())
	}
	if !strings.Contains(rows[0]["title"].(string), "Dark S01E01") {
		t.Fatalf("unexpected row title: %+v", rows[0])
	}
}

type stub115ForHHKanGap struct {
	plugins.Cloud115Client
}

func (*stub115ForHHKanGap) Configured() bool { return true }
func (*stub115ForHHKanGap) CreateOfflineTask(context.Context, string, string) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}

var _ = library.GapPTCandidate{}
