package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type washTestClientsProvider struct {
	clients []ptsub.DownloadClientInfo
}

func (p *washTestClientsProvider) ListDownloadClients(_ context.Context, enabledOnly bool) ([]ptsub.DownloadClientInfo, error) {
	if !enabledOnly {
		return append([]ptsub.DownloadClientInfo(nil), p.clients...), nil
	}
	var out []ptsub.DownloadClientInfo
	for _, c := range p.clients {
		if c.Enabled {
			out = append(out, c)
		}
	}
	return out, nil
}

func TestSubscriptionWashPTHandlerUnconfiguredReturnsSkipped(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	ptSvc := ptsub.NewService(
		ptsub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("0123456789abcdef0123456789abcdef")),
		ptsub.WithSubscriptionService(subSvc),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	handler := NewSubscriptionWashPTHandler(ptSvc)
	outcome, err := handler(ctx, subscription.ContentSubscription{
		ID: 1, Title: "心诉", MediaType: "tv", Season: 1, Status: subscription.StatusWashPending,
	}, 1080, 1080, nil, subscription.WashQuality4K, false)
	if err != nil {
		t.Fatalf("expected clean skipped outcome without error, got err=%v", err)
	}
	if !outcome.Skipped || !strings.Contains(outcome.Message, "未配置可用 PT 站点或下载器") {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
}

func TestSubscriptionMovieQualityMultiMediaSourcesUnprobed4KStrm(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []map[string]any{
				{
					"Id":           "mv-1",
					"Name":         "Dune (2021)",
					"Type":         "Movie",
					"LocationType": "FileSystem",
					"Path":         "/media/movies/Dune (2021)/Dune.2021.1080p.mkv",
					"ProviderIds":  map[string]string{"Tmdb": "438631"},
					"MediaSources": []map[string]any{
						{
							"Id":   "src-1080",
							"Name": "Dune.2021.1080p.BluRay",
							"Path": "/media/movies/Dune (2021)/Dune.2021.1080p.mkv",
							"MediaStreams": []map[string]any{
								{"Type": "Video", "Width": 1920, "Height": 1080},
							},
						},
						{
							"Id":           "src-4k-strm",
							"Name":         "Dune.2021.2160p.UHD.REMUX",
							"Path":         "/media/movies/Dune (2021)/Dune.2021.2160p.UHD.REMUX.strm",
							"MediaStreams": []map[string]any{},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "test-api-key", 5*time.Second)
	fn := NewSubscriptionMovieQuality(client)
	got, err := fn(ctx, 438631)
	if err != nil {
		t.Fatalf("NewSubscriptionMovieQuality: %v", err)
	}
	if !got.Exists || got.MaxHeight != 2160 {
		t.Fatalf("expected Exists=true MaxHeight=2160 across multi MediaSources, got %+v", got)
	}
}

func TestSubscriptionWashPTHandlerMetaAntiDowngradeAndUpgradeDedupe(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	var rssMu sync.Mutex
	var rssXML string
	ptServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rssMu.Lock()
		body := rssXML
		rssMu.Unlock()
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(body))
	}))
	defer ptServer.Close()

	var qbMu sync.Mutex
	var pushedMagnets []string
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-wash-test", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			_ = r.ParseForm()
			qbMu.Lock()
			pushedMagnets = append(pushedMagnets, r.FormValue("urls"))
			qbMu.Unlock()
			_, _ = w.Write([]byte("Ok."))
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbServer.Close()

	ptSvc := ptsub.NewService(
		ptsub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("0123456789abcdef0123456789abcdef")),
		ptsub.WithSubscriptionService(subSvc),
		ptsub.WithDownloadClientProvider(&washTestClientsProvider{
			clients: []ptsub.DownloadClientInfo{{
				ID: 1, Name: "115-qB", ClientType: "qbittorrent", BaseURL: qbServer.URL,
				Username: "admin", Password: "pw", Enabled: true, IsDefault: true,
			}},
		}),
		ptsub.WithHTTPClient(ptServer.Client()),
		ptsub.WithQBHTTPClient(qbServer.Client()),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	site, err := ptSvc.CreateSite(ctx, ptsub.PTSiteUpsertRequest{
		Name:        "WashPT",
		SiteURL:     ptServer.URL,
		AdapterType: ptsub.AdapterRSSGeneric,
		RSSURL:      ptServer.URL + "/rss.xml",
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	handler := NewSubscriptionWashPTHandler(ptSvc)

	// 1. Movie subscription: reject wrong-year sequel, allow AllowUpgrade after prior 1080p push,
	// block duplicate 4K info_hash and fall through to next 4K candidate.
	movieSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:         "Dune",
		OriginalTitle: "Dune",
		MediaType:     "movie",
		TMDBID:        438631,
		Year:          2021,
		Status:        subscription.StatusWashPending,
	})
	if err != nil {
		t.Fatal(err)
	}

	hash1080 := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	hash4KDup := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	hash4KNew := "cccccccccccccccccccccccccccccccccccccccc"

	// Seed prior 1080p push for same movieSub (season=0, episode=0) and a previously pushed 4K hash.
	dryFalse := false
	subID := movieSub.ID
	if res, err := ptSvc.PushCandidate(ctx, ptsub.PushRequest{
		SiteID:         site.ID,
		SubscriptionID: &subID,
		Title:          "Dune.2021.1080p.BluRay.mkv",
		MagnetURL:      "magnet:?xt=urn:btih:" + hash1080,
		GUID:           "guid-1080-old",
		InfoHash:       hash1080,
		DryRun:         &dryFalse,
	}); err != nil || res.Status != ptsub.StatusPushed {
		t.Fatalf("seed 1080p push failed: res=%+v err=%v", res, err)
	}
	if res, err := ptSvc.PushCandidate(ctx, ptsub.PushRequest{
		SiteID:    site.ID,
		Title:     "Dune.2021.2160p.WEB-DL.mkv",
		MagnetURL: "magnet:?xt=urn:btih:" + hash4KDup,
		GUID:      "guid-4k-dup",
		InfoHash:  hash4KDup,
		DryRun:    &dryFalse,
	}); err != nil || res.Status != ptsub.StatusPushed {
		t.Fatalf("seed dup 4K push failed: res=%+v err=%v", res, err)
	}

	// Only wrong-year sequel in feed -> must be rejected by CandidateMatchesSubscriptionMeta.
	rssMu.Lock()
	rssXML = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.mkv</title>
    <guid>guid-sequel-2024</guid>
    <link>magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd</link>
  </item>
</channel></rss>`)
	rssMu.Unlock()

	outSequel, err := handler(ctx, *movieSub, 1080, 1080, nil, subscription.WashQuality4K, false)
	if err != nil {
		t.Fatalf("sequel filter handler err: %v", err)
	}
	if outSequel.Washed || outSequel.Matched {
		t.Fatalf("wrong-year sequel must be rejected, got %+v", outSequel)
	}

	// Feed has: (1) wrong-year sequel, (2) duplicate 4K hash (already pushed), (3) fresh 4K hash.
	// Handler must skip sequel, skip duplicate info_hash, bypass (sub_id,0,0) via AllowUpgrade, and push fresh 4K.
	rssMu.Lock()
	rssXML = fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Dune.Part.Two.2024.2160p.REMUX.mkv</title>
    <guid>guid-sequel-2024</guid>
    <link>magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd</link>
  </item>
  <item>
    <title>Dune.2021.2160p.REMUX.mkv</title>
    <guid>guid-4k-dup</guid>
    <link>magnet:?xt=urn:btih:%s</link>
  </item>
  <item>
    <title>Dune.2021.2160p.WEB-DL.HEVC.mkv</title>
    <guid>guid-4k-fresh</guid>
    <link>magnet:?xt=urn:btih:%s</link>
  </item>
</channel></rss>`, hash4KDup, hash4KNew)
	rssMu.Unlock()

	outMovie, err := handler(ctx, *movieSub, 1080, 1080, nil, subscription.WashQuality4K, false)
	if err != nil {
		t.Fatalf("movie upgrade handler err: %v", err)
	}
	if !outMovie.Washed || !strings.Contains(outMovie.CandidateTitle, "WEB-DL") {
		t.Fatalf("expected fallthrough push of fresh 4K candidate via AllowUpgrade, got %+v", outMovie)
	}
	qbMu.Lock()
	lastPushed := pushedMagnets[len(pushedMagnets)-1]
	qbMu.Unlock()
	if !strings.Contains(lastPushed, hash4KNew) {
		t.Fatalf("expected qB to receive fresh 4K magnet %s, got %q", hash4KNew, lastPushed)
	}

	// 2. Mixed-resolution TV season (E01=720p, E02=2160p):
	//    - 1080p full-season pack must be rejected (would downgrade E02 2160p);
	//    - 2160p single-episode candidate (S01E01) must be rejected;
	//    - 2160p full-season pack (S01 Complete) must be accepted.
	total2 := subscription.FlexInt(2)
	tvSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:         "Severance",
		OriginalTitle: "Severance",
		MediaType:     "tv",
		TMDBID:        95396,
		Year:          2022,
		Season:        1,
		TotalEpisodes: &total2,
		Status:        subscription.StatusWashPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	tvInv := &subscription.SeasonInventory{
		Present: []int{1, 2},
		Heights: map[int]int{1: 720, 2: 2160},
		Total:   2,
	}

	// Only 1080p full pack + 2160p single episode -> both MUST be rejected under any_higher.
	rssMu.Lock()
	rssXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Severance.2022.S01.Complete.1080p.WEB-DL</title>
    <guid>guid-tv-1080-pack</guid>
    <link>magnet:?xt=urn:btih:1111111111111111111111111111111111111111</link>
  </item>
  <item>
    <title>Severance.2022.S01E01.2160p.WEB-DL</title>
    <guid>guid-tv-2160-ep1</guid>
    <link>magnet:?xt=urn:btih:2222222222222222222222222222222222222222</link>
  </item>
</channel></rss>`
	rssMu.Unlock()

	outTVReject, err := handler(ctx, *tvSub, 720, 2160, tvInv, subscription.WashQualityAnyHigher, true)
	if err != nil {
		t.Fatalf("tv reject handler err: %v", err)
	}
	if outTVReject.WouldWash || outTVReject.Matched {
		t.Fatalf("1080p downgrade pack and single-episode 2160p must both be rejected, got %+v", outTVReject)
	}

	// Add 2160p full-season pack -> dryRun should match it.
	rssMu.Lock()
	rssXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Severance.2022.S01E01.2160p.WEB-DL</title>
    <guid>guid-tv-2160-ep1</guid>
    <link>magnet:?xt=urn:btih:2222222222222222222222222222222222222222</link>
  </item>
  <item>
    <title>Severance.2022.S01.Complete.2160p.WEB-DL</title>
    <guid>guid-tv-2160-pack</guid>
    <link>magnet:?xt=urn:btih:3333333333333333333333333333333333333333</link>
  </item>
</channel></rss>`
	rssMu.Unlock()

	outTVAccept, err := handler(ctx, *tvSub, 720, 2160, tvInv, subscription.WashQuality4K, true)
	if err != nil {
		t.Fatalf("tv accept handler err: %v", err)
	}
	if !outTVAccept.WouldWash || !strings.Contains(outTVAccept.CandidateTitle, "Complete.2160p") {
		t.Fatalf("expected 2160p full-season pack to qualify, got %+v", outTVAccept)
	}
}

func TestSubscriptionMovieQualityDualVersionMediaSources(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []map[string]any{
				{
					"Id":           "mv-dual",
					"Name":         "Dune (2021)",
					"Type":         "Movie",
					"LocationType": "FileSystem",
					"Path":         "/media/movies/Dune (2021)/Dune.2021.1080p.WEB-DL.mkv",
					"ProviderIds":  map[string]string{"Tmdb": "438631"},
					"MediaSources": []map[string]any{
						{
							"Id":   "src-1080-web",
							"Name": "Dune.2021.1080p.WEB-DL.H265",
							"Path": "/media/movies/Dune (2021)/Dune.2021.1080p.WEB-DL.mkv",
							"MediaStreams": []map[string]any{
								{"Type": "Video", "Width": 1920, "Height": 1080},
							},
						},
						{
							"Id":           "src-4k-remux",
							"Name":         "Dune.2021.2160p.UHD.BluRay.REMUX",
							"Path":         "/media/movies/Dune (2021)/Dune.2021.2160p.UHD.BluRay.REMUX.strm",
							"MediaStreams": []map[string]any{},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "test-api-key", 5*time.Second)
	got, err := NewSubscriptionMovieQuality(client)(ctx, 438631)
	if err != nil {
		t.Fatalf("NewSubscriptionMovieQuality: %v", err)
	}
	if !got.Exists || got.MaxHeight != 2160 {
		t.Fatalf("unexpected Exists/MaxHeight: %+v", got)
	}
	if !got.Has1080p || got.Max1080pTier != subscription.WashTierWeb || got.Has1080pBest || got.Has1080pRemux {
		t.Fatalf("unexpected 1080p slot fields: %+v", got)
	}
	if !got.Has4K || got.Max4KTier != subscription.WashTierRemux || !got.Has4KBest || !got.Has4KRemux || !got.IsRemux {
		t.Fatalf("unexpected 4K slot fields: %+v", got)
	}
}

func TestSubscriptionWashPTHandlerDualBackfillAndRemuxPrioritySort(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	var rssMu sync.Mutex
	var rssXML string
	ptServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rssMu.Lock()
		body := rssXML
		rssMu.Unlock()
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(body))
	}))
	defer ptServer.Close()

	ptSvc := ptsub.NewService(
		ptsub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("0123456789abcdef0123456789abcdef")),
		ptsub.WithSubscriptionService(subSvc),
		ptsub.WithHTTPClient(ptServer.Client()),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := ptSvc.CreateSite(ctx, ptsub.PTSiteUpsertRequest{
		Name:        "WashPT",
		SiteURL:     ptServer.URL,
		AdapterType: ptsub.AdapterRSSGeneric,
		RSSURL:      ptServer.URL + "/rss.xml",
	}); err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	handler := NewSubscriptionWashPTHandler(ptSvc)

	movieSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title: "Dune", OriginalTitle: "Dune", MediaType: "movie", TMDBID: 438631, Year: 2021, Status: subscription.StatusWashPending,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Priority sort: given [4K WEB-DL, 4K BluRay, 4K REMUX], PT handler MUST pick 4K REMUX first!
	rssMu.Lock()
	rssXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Dune.2021.2160p.WEB-DL.HEVC.mkv</title>
    <guid>guid-4k-web</guid>
    <link>magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa</link>
  </item>
  <item>
    <title>Dune.2021.2160p.UHD.BluRay.x265.10bit.mkv</title>
    <guid>guid-4k-bluray</guid>
    <link>magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb</link>
  </item>
  <item>
    <title>Dune.2021.2160p.UHD.BluRay.REMUX.HEVC.mkv</title>
    <guid>guid-4k-remux</guid>
    <link>magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc</link>
  </item>
</channel></rss>`
	rssMu.Unlock()

	q1080Web := subscription.LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080, Has1080p: true, Max1080pTier: subscription.WashTierWeb}
	outPriority, err := handler(subscription.WithWashLibraryQuality(ctx, q1080Web), *movieSub, 1080, 1080, nil, subscription.WashQualityBest4K, true)
	if err != nil {
		t.Fatalf("priority sort handler err: %v", err)
	}
	if !outPriority.WouldWash || !strings.Contains(outPriority.CandidateTitle, "REMUX") {
		t.Fatalf("expected PT handler to pick 4K REMUX first, got %+v", outPriority)
	}

	// 2. Movie dual_best 1080p slot backfill when library already has 4K REMUX only.
	rssMu.Lock()
	rssXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Dune.2021.2160p.UHD.BluRay.REMUX.mkv</title>
    <guid>guid-4k-dup</guid>
    <link>magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd</link>
  </item>
  <item>
    <title>Dune.2021.1080p.BluRay.x265.mkv</title>
    <guid>guid-1080-br</guid>
    <link>magnet:?xt=urn:btih:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee</link>
  </item>
  <item>
    <title>Dune.2021.1080p.REMUX.AVC.mkv</title>
    <guid>guid-1080-remux</guid>
    <link>magnet:?xt=urn:btih:ffffffffffffffffffffffffffffffffffffffff</link>
  </item>
</channel></rss>`
	rssMu.Unlock()

	q4KRemuxOnly := subscription.LibraryQuality{
		Exists: true, MinHeight: 2160, MaxHeight: 2160,
		Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: subscription.WashTierRemux, IsRemux: true,
	}
	outMovieBackfill, err := handler(subscription.WithWashLibraryQuality(ctx, q4KRemuxOnly), *movieSub, 2160, 2160, nil, subscription.WashQualityDualBest, true)
	if err != nil {
		t.Fatalf("movie dual_best backfill err: %v", err)
	}
	if !outMovieBackfill.WouldWash || !strings.Contains(outMovieBackfill.CandidateTitle, "1080p.REMUX") {
		t.Fatalf("expected movie dual_best to backfill 1080p REMUX first, got %+v", outMovieBackfill)
	}

	// 3. TV dual_remux 1080p slot backfill when present episodes are 4K REMUX + 1080p BluRay (not blocked by 4K height).
	total2 := subscription.FlexInt(2)
	tvSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title: "Severance", OriginalTitle: "Severance", MediaType: "tv", TMDBID: 95396, Year: 2022, Season: 1, TotalEpisodes: &total2, Status: subscription.StatusWashPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	tvInv := &subscription.SeasonInventory{
		Present: []int{1, 2},
		Heights: map[int]int{1: 2160, 2: 2160},
		Total:   2,
	}
	qTV1080BR4KRemux := subscription.LibraryQuality{
		Exists: true, MinHeight: 1080, MaxHeight: 2160,
		Has1080p: true, Has1080pBest: true, Max1080pTier: subscription.WashTierBluRay,
		Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: subscription.WashTierRemux, IsRemux: true,
	}
	rssMu.Lock()
	rssXML = `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Severance.2022.S01.Complete.1080p.BluRay.x265</title>
    <guid>guid-tv-1080-br</guid>
    <link>magnet:?xt=urn:btih:1212121212121212121212121212121212121212</link>
  </item>
  <item>
    <title>Severance.2022.S01.Complete.1080p.REMUX</title>
    <guid>guid-tv-1080-remux</guid>
    <link>magnet:?xt=urn:btih:3434343434343434343434343434343434343434</link>
  </item>
</channel></rss>`
	rssMu.Unlock()

	outTVBackfill, err := handler(subscription.WithWashLibraryQuality(ctx, qTV1080BR4KRemux), *tvSub, 2160, 2160, tvInv, subscription.WashQualityDualRemux, true)
	if err != nil {
		t.Fatalf("tv dual_remux backfill err: %v", err)
	}
	if !outTVBackfill.WouldWash || !strings.Contains(outTVBackfill.CandidateTitle, "1080p.REMUX") {
		t.Fatalf("expected TV dual_remux to backfill 1080p REMUX without 4K downgrade rejection, got %+v", outTVBackfill)
	}
}
