package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/hhkan"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type stubSubCloud115Client struct {
	folders       map[string][]plugins.Cloud115Folder // parentCID -> children
	created       []string
	nextCID       int
	failCreate    bool
	transferCIDs  []string
	transferLinks []string
	offlineLinks  []string
}

func (s *stubSubCloud115Client) Configured() bool { return true }

func (s *stubSubCloud115Client) TestConnection(_ context.Context) (map[string]any, error) {
	return map[string]any{"ok": true}, nil
}

func (s *stubSubCloud115Client) ListFolders(_ context.Context, parentCID string) ([]plugins.Cloud115Folder, error) {
	return append([]plugins.Cloud115Folder(nil), s.folders[parentCID]...), nil
}

func (s *stubSubCloud115Client) CreateFolder(_ context.Context, name, parentCID string) (string, error) {
	if s.failCreate {
		return "", errors.New("mock 115 folder create denied")
	}
	s.nextCID++
	cid := fmt.Sprintf("cid-%d-%s", s.nextCID, name)
	s.folders[parentCID] = append(s.folders[parentCID], plugins.Cloud115Folder{CID: cid, Name: name})
	s.created = append(s.created, parentCID+"/"+name+"->"+cid)
	return cid, nil
}

func (s *stubSubCloud115Client) TransferShare(_ context.Context, shareURL, _ string, targetCID string) (*plugins.Cloud115TransferResult, error) {
	s.transferLinks = append(s.transferLinks, shareURL)
	s.transferCIDs = append(s.transferCIDs, targetCID)
	return &plugins.Cloud115TransferResult{Success: true, SavePath: targetCID, Message: "ok"}, nil
}

func (s *stubSubCloud115Client) UploadFile(_ context.Context, targetCID, _ string, _ int64) (*plugins.Cloud115TransferResult, error) {
	return &plugins.Cloud115TransferResult{Success: true, SavePath: targetCID}, nil
}

func (s *stubSubCloud115Client) CreateOfflineTask(_ context.Context, offlineURL string, targetCID string) (map[string]any, error) {
	s.offlineLinks = append(s.offlineLinks, offlineURL)
	s.transferCIDs = append(s.transferCIDs, targetCID)
	return map[string]any{"ok": true, "status": "success", "submitted": true, "target_cid": targetCID}, nil
}

func (s *stubSubCloud115Client) ListOfflineTasks(_ context.Context, _ int) ([]map[string]any, error) {
	return nil, nil
}

// P2-3 regression: save_dir_override must genuinely resolve & route transfers to the requested 115 target.
func TestSubscriptionResourceTransfererSaveDirOverrideRouting(t *testing.T) {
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

	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"0":          {{CID: "cid-default-root", Name: "115转存"}},
			"cid-default-root": {{CID: "cid-default-movie", Name: "电影"}},
		},
	}

	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithCloud115Client(stub115),
		plugins.WithDryRun(false),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins EnsureSchema: %v", err)
	}
	enabled := true
	if _, err := pluginsSvc.TogglePlugin(ctx, "cloud115", &enabled); err != nil {
		t.Fatalf("enable cloud115: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"target_cid": "cid-default-root",
		"dry_run":    false,
	}, "test"); err != nil {
		t.Fatalf("save cloud115 config: %v", err)
	}

	transferer := NewSubscriptionResourceTransferer(pluginsSvc, nil, nil)

	// 1. Custom path override: "/自定义片单/科幻" -> resolves/creates folders and transfers directly there (no /电影 appended)
	outCustom, err := transferer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "沙丘2",
			MediaType:       "movie",
			SaveDirOverride: "/自定义片单/科幻",
		},
		Candidate: subscription.SearchCandidate{
			Provider: "tg_monitor",
			Slug:     "tg:1",
			Title:    "Dune.2024.2160p.mkv",
			ShareURL: "https://115.com/s/sw3abcd1234",
		},
		TargetPath: "/自定义片单/科幻",
		DryRun:     false,
	})
	if err != nil {
		t.Fatalf("custom override transfer failed: %v", err)
	}
	if outCustom.TargetPath != "/自定义片单/科幻" {
		t.Fatalf("expected TargetPath=/自定义片单/科幻, got %q", outCustom.TargetPath)
	}
	if len(stub115.transferCIDs) != 1 || !strings.HasSuffix(stub115.transferCIDs[0], "-科幻") {
		t.Fatalf("expected transfer routed to created 科幻 CID, got %v (created=%v)", stub115.transferCIDs, stub115.created)
	}
	if outCustom.TargetCID != stub115.transferCIDs[0] {
		t.Fatalf("response TargetCID %q must match actual transferred CID %q", outCustom.TargetCID, stub115.transferCIDs[0])
	}

	// 2. Numeric CID override: "99887766" -> passed directly as TargetCID
	outCID, err := transferer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "奥本海默",
			MediaType:       "movie",
			SaveDirOverride: "99887766",
		},
		Candidate: subscription.SearchCandidate{
			Provider: "tg_monitor",
			Slug:     "tg:2",
			Title:    "Oppenheimer.2023.2160p.mkv",
			ShareURL: "https://115.com/s/sw3efgh5678",
		},
		DryRun: false,
	})
	if err != nil {
		t.Fatalf("numeric CID override transfer failed: %v", err)
	}
	if outCID.TargetCID != "99887766" || stub115.transferCIDs[1] != "99887766" {
		t.Fatalf("expected numeric CID 99887766 routed directly, got out=%q actual=%q", outCID.TargetCID, stub115.transferCIDs[1])
	}

	// 3. Default routing (no override) -> uses default root + "电影" category folder
	outDef, err := transferer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:     "默认分类片",
			MediaType: "movie",
		},
		Candidate: subscription.SearchCandidate{
			Provider: "tg_monitor",
			Slug:     "tg:3",
			Title:    "Default.2024.1080p.mkv",
			ShareURL: "https://115.com/s/sw3ijkl9012",
		},
		DryRun: false,
	})
	if err != nil {
		t.Fatalf("default routing transfer failed: %v", err)
	}
	if outDef.TargetPath != subscription.DefaultMovieSaveDir || stub115.transferCIDs[2] != "cid-default-movie" {
		t.Fatalf("expected default movie routing cid-default-movie, got path=%q cid=%q", outDef.TargetPath, stub115.transferCIDs[2])
	}

	// 4. Unresolvable override path must fail cleanly instead of silently falling back to default target
	stub115.failCreate = true
	if _, err := transferer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "失败目录片",
			MediaType:       "movie",
			SaveDirOverride: "/不存在目录/测试",
		},
		Candidate: subscription.SearchCandidate{
			Provider: "tg_monitor",
			Slug:     "tg:4",
			Title:    "Fail.2024.1080p.mkv",
			ShareURL: "https://115.com/s/sw3mnop3456",
		},
		DryRun: false,
	}); err == nil {
		t.Fatal("expected error when save_dir_override cannot be resolved on 115")
	}
}

type stubSubQuarkClient struct {
	parsedURLs     []string
	transferredCID []string
}

func (q *stubSubQuarkClient) Configured() bool { return true }

func (q *stubSubQuarkClient) ParseShare(_ context.Context, shareURL, _ string) (*plugins.QuarkShareInfo, error) {
	q.parsedURLs = append(q.parsedURLs, shareURL)
	return &plugins.QuarkShareInfo{
		ShareCode: "qcode1",
		Title:     "Quark Movie",
		Items: []plugins.QuarkJobItem{
			{FileID: "f1", FileName: "Movie.2024.2160p.mkv", Size: 1024},
		},
	}, nil
}

func (q *stubSubQuarkClient) TransferItem(_ context.Context, _ string, _ plugins.QuarkJobItem, targetCID string) (*plugins.Cloud115TransferResult, error) {
	q.transferredCID = append(q.transferredCID, targetCID)
	return &plugins.Cloud115TransferResult{Success: true, SavePath: targetCID}, nil
}

// P1-2 regression: TG Quark shares route through NewTGShareTransferer (quark115) instead of 115-only link transfer.
func TestP1_2_SubscriptionResourceTransfererTGQuarkRouting(t *testing.T) {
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

	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"0": {{CID: "cid-root", Name: "115转存"}},
		},
	}
	stubQuark := &stubSubQuarkClient{}

	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithSecretKey([]byte("0123456789abcdef0123456789abcdef")),
		plugins.WithCloud115Client(stub115),
		plugins.WithQuarkClient(stubQuark),
		plugins.WithDryRun(false),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins EnsureSchema: %v", err)
	}
	enabled := true
	if _, err := pluginsSvc.TogglePlugin(ctx, "quark115", &enabled); err != nil {
		t.Fatalf("enable quark115: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "quark115", map[string]any{
		"target_path": "/115转存",
		"dry_run":     false,
	}, "test"); err != nil {
		t.Fatalf("save quark115 config: %v", err)
	}

	transferer := NewSubscriptionResourceTransferer(pluginsSvc, nil, nil)
	out, err := transferer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:     "夸克测试电影",
			MediaType: "movie",
		},
		Candidate: subscription.SearchCandidate{
			Provider: "tg_monitor",
			Slug:     "tg:q1",
			Title:    "Quark.Movie.2024.2160p.mkv",
			PanType:  "quark",
			ShareURL: "https://pan.quark.cn/s/abc123def456",
			Passcode: "1234",
		},
		DryRun: false,
	})
	if err != nil {
		t.Fatalf("TG quark transfer failed: %v", err)
	}
	if !out.Success || out.Details["pan_type"] != "quark" {
		t.Fatalf("expected successful quark transfer outcome, got %+v", out)
	}
	if len(stubQuark.parsedURLs) != 1 || stubQuark.parsedURLs[0] != "https://pan.quark.cn/s/abc123def456" {
		t.Fatalf("expected quark client ParseShare called, got %v", stubQuark.parsedURLs)
	}
	if len(stub115.transferLinks) != 0 {
		t.Fatalf("115 TransferShare must not be called directly for Quark URLs, got %v", stub115.transferLinks)
	}
}

type stubUnifiedHDHiveClient struct {
	unlocks int
}

func (h *stubUnifiedHDHiveClient) Configured() bool { return true }
func (h *stubUnifiedHDHiveClient) Search(_ context.Context, _ plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	return nil, nil
}
func (h *stubUnifiedHDHiveClient) Checkin(_ context.Context, _, _ string) (*plugins.HDHiveCheckinOutcome, error) {
	return &plugins.HDHiveCheckinOutcome{Success: true}, nil
}
func (h *stubUnifiedHDHiveClient) Unlock(_ context.Context, req plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	h.unlocks++
	return &plugins.HDHiveUnlockOutcome{Success: true, ShareURL: "https://115.com/s/hd" + req.Slug, PointsCost: 0}, nil
}

// P1-2 regression: unified 115 target directory resolution keeps movies isolated from TV gap_config,
// resolves /电影 & /剧集 category + {Title} ({Year}) {tmdbid=X} anchor without double-nesting,
// and preserves save_dir_override as-is.
func TestP1_2_UnifiedSubscriptionTargetPathResolution(t *testing.T) {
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

	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS request_auto_settings (
		id INTEGER PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 0, config TEXT NOT NULL DEFAULT '{}', updated_at TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		t.Fatalf("create request_auto_settings: %v", err)
	}

	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"0":      {{CID: "100", Name: "115转存"}},
			"100":    {{CID: "101", Name: "电影"}, {CID: "102", Name: "剧集"}},
			"300":    {{CID: "301", Name: "电影"}, {CID: "302", Name: "剧集"}},
			"200":    {}, // TV-only gap_config folder (already points to TV folder, no nested /剧集)
			"998877": {},
		},
	}
	stubHive := &stubUnifiedHDHiveClient{}
	secretKey := []byte("0123456789abcdef0123456789abcdef")

	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithSecretKey(secretKey),
		plugins.WithCloud115Client(stub115),
		plugins.WithHDHiveClient(stubHive),
		plugins.WithDryRun(false),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins EnsureSchema: %v", err)
	}
	enabled := true
	for _, id := range []string{"cloud115", "hdhive"} {
		if _, err := pluginsSvc.TogglePlugin(ctx, id, &enabled); err != nil {
			t.Fatalf("enable %s: %v", id, err)
		}
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"target_cid":   "100",
		"dry_run":      false,
		"auto_offline": true,
	}, "test"); err != nil {
		t.Fatalf("save cloud115 config: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"dry_run":             false,
		"unlock_points_limit": 0,
		"unlock_rate_count":   20,
	}, "test"); err != nil {
		t.Fatalf("save hdhive config: %v", err)
	}

	hubSvc := resourcehub.NewService(resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, secretKey))
	if err := hubSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("resourcehub EnsureSchema: %v", err)
	}
	librarySvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := librarySvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library EnsureSchema: %v", err)
	}
	librarySvc.StartGapAutoFillWorker(ctx)
	t.Cleanup(librarySvc.StopGapAutoFillWorker)

	// Configure TV-only gap_config.cloud115_target_cid = 200.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO gap_config(key, value) VALUES ('cloud115_target_cid', '200') ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
	); err != nil {
		t.Fatalf("seed gap_config: %v", err)
	}

	adapter := unifiedSubscriptionAdapter{
		hub:     hubSvc,
		plugins: pluginsSvc,
		library: librarySvc,
		db:      mgr.MediaHub.Reader,
	}

	// 1. Movie subscription MUST NOT inherit TV-only gap_config.cloud115_target_cid (200);
	//    it falls back to default root 100 -> /电影 (101) -> TMDB anchor folder.
	movieCID, moviePath, err := adapter.target(ctx, subscription.ContentSubscription{
		Title:     "三傻大闹宝莱坞",
		MediaType: "movie",
		TMDBID:    20453,
		Year:      2009,
	}, false)
	if err != nil {
		t.Fatalf("movie target failed: %v", err)
	}
	wantMovieAnchor := "三傻大闹宝莱坞 (2009) {tmdbid=20453}"
	if !strings.HasSuffix(movieCID, "-"+wantMovieAnchor) || !strings.Contains(moviePath, "电影 / "+wantMovieAnchor) {
		t.Fatalf("expected movie routed to 101/%s, got cid=%q path=%q created=%v", wantMovieAnchor, movieCID, moviePath, stub115.created)
	}
	if !strings.HasPrefix(stub115.created[0], "101/"+wantMovieAnchor+"->") {
		t.Fatalf("movie anchor created under wrong parent: %v", stub115.created)
	}
	for _, entry := range stub115.created {
		if strings.HasPrefix(entry, "200/") {
			t.Fatalf("movie must never touch TV gap_config CID 200: created=%v", stub115.created)
		}
	}

	// 2. TV subscription with gap_config.cloud115_target_cid=200 uses 200 directly without double-nesting /剧集,
	//    and creates TMDB anchor folder directly under 200.
	createdBefore := len(stub115.created)
	tvGapCID, tvGapPath, err := adapter.target(ctx, subscription.ContentSubscription{
		Title:     "绝命毒师",
		MediaType: "tv",
		TMDBID:    1396,
		Year:      2008,
		Season:    1,
	}, false)
	if err != nil {
		t.Fatalf("tv gap target failed: %v", err)
	}
	wantTVAnchor := "绝命毒师 (2008) {tmdbid=1396}"
	if !strings.HasSuffix(tvGapCID, "-"+wantTVAnchor) || strings.Contains(tvGapPath, "剧集") {
		t.Fatalf("expected TV gap target under 200 without extra /剧集, got cid=%q path=%q", tvGapCID, tvGapPath)
	}
	if got := stub115.created[createdBefore:]; len(got) != 1 || !strings.HasPrefix(got[0], "200/"+wantTVAnchor+"->") {
		t.Fatalf("expected single anchor under 200 without /剧集 double-nesting, got %v", got)
	}

	// 3. Base root from request_auto_settings.target_cid=300 resolves /电影 & /剧集 + TMDB anchor.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO request_auto_settings(id, enabled, config, updated_at) VALUES (1, 1, '{"target_cid":"300"}', '2026-12-29T00:00:00Z')`,
	); err != nil {
		t.Fatalf("seed request_auto_settings: %v", err)
	}
	reqMovieCID, reqMoviePath, err := adapter.target(ctx, subscription.ContentSubscription{
		Title:     "沙丘2",
		MediaType: "movie",
		TMDBID:    693134,
		Year:      2024,
		SourceTag: "request",
	}, false)
	if err != nil {
		t.Fatalf("request movie target failed: %v", err)
	}
	if !strings.Contains(reqMoviePath, "电影 / 沙丘2 (2024) {tmdbid=693134}") {
		t.Fatalf("expected request base root 300 -> /电影 -> TMDB anchor, got cid=%q path=%q", reqMovieCID, reqMoviePath)
	}
	reqTVCID, reqTVPath, err := adapter.target(ctx, subscription.ContentSubscription{
		Title:     "黑镜",
		MediaType: "tv",
		TMDBID:    42009,
		Year:      2011,
		Season:    1,
		SourceTag: "request",
	}, false)
	if err != nil {
		t.Fatalf("request tv target failed: %v", err)
	}
	if !strings.Contains(reqTVPath, "剧集 / 黑镜 (2011) {tmdbid=42009}") {
		t.Fatalf("expected request tv base root 300 -> /剧集 -> TMDB anchor, got cid=%q path=%q", reqTVCID, reqTVPath)
	}

	// 4. End-to-end transfer across 115 share, offline magnet, and HDHive unlock resolves TMDB anchor ONCE without double-nesting.
	pipeline := NewUnifiedResourcePipeline(nil, hubSvc, pluginsSvc, librarySvc, mgr.MediaHub.Reader)
	createdBefore = len(stub115.created)
	hdOut, err := pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:     "盗梦空间",
			MediaType: "movie",
			TMDBID:    27205,
			Year:      2010,
			SourceTag: "request",
		},
		Candidate: subscription.SearchCandidate{
			Provider: resources.HDHive,
			Slug:     "inception-free",
			Title:    "Inception.2010.2160p",
			ProviderData: map[string]any{
				"unlock_points":       0,
				"unlock_points_known": true,
			},
		},
		Automatic:       true,
		ProviderConsole: true,
	})
	if err != nil || !hdOut.Success {
		t.Fatalf("HDHive transfer failed: out=%+v err=%v", hdOut, err)
	}
	wantInception := "盗梦空间 (2010) {tmdbid=27205}"
	if got := stub115.created[createdBefore:]; len(got) != 1 || !strings.HasPrefix(got[0], "301/"+wantInception+"->") {
		t.Fatalf("HDHive transfer must create TMDB anchor exactly once under 301 (no double-nesting), got %v", got)
	}
	if stub115.transferCIDs[len(stub115.transferCIDs)-1] != hdOut.TargetCID || !strings.HasSuffix(hdOut.TargetCID, "-"+wantInception) {
		t.Fatalf("HDHive transfer target mismatch: out=%q actual=%v", hdOut.TargetCID, stub115.transferCIDs)
	}

	// Offline transfer also reuses the single resolved TMDB anchor without double-nesting.
	createdBefore = len(stub115.created)
	offOut, err := pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:     "星际穿越",
			MediaType: "movie",
			TMDBID:    157336,
			Year:      2014,
			SourceTag: "request",
		},
		Candidate: subscription.SearchCandidate{
			Provider: resources.HHKan,
			Slug:     "hhkan:interstellar",
			Title:    "Interstellar.2014.2160p",
			Magnet:   "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		},
		ProviderConsole: true,
	})
	if err != nil || !offOut.Success {
		t.Fatalf("offline transfer failed: out=%+v err=%v", offOut, err)
	}
	wantInterstellar := "星际穿越 (2014) {tmdbid=157336}"
	if got := stub115.created[createdBefore:]; len(got) != 1 || !strings.HasPrefix(got[0], "301/"+wantInterstellar+"->") {
		t.Fatalf("offline transfer must create TMDB anchor once under 301, got %v", got)
	}

	// 5. SaveDirOverride != "" (numeric CID & custom path) is preserved as-is without extra category/TMDB nesting.
	createdBefore = len(stub115.created)
	ovOut, err := pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "星际穿越",
			MediaType:       "movie",
			TMDBID:          157336,
			Year:            2014,
			SaveDirOverride: "998877",
		},
		Candidate: subscription.SearchCandidate{
			Provider: resources.TGMonitor,
			Slug:     "tg:ov1",
			Title:    "Interstellar.2014.2160p",
			ShareURL: "https://115.com/s/sw3ov123456",
		},
		ProviderConsole: true,
	})
	if err != nil || !ovOut.Success || ovOut.TargetCID != "998877" {
		t.Fatalf("numeric SaveDirOverride failed: out=%+v err=%v", ovOut, err)
	}
	if len(stub115.created) != createdBefore {
		t.Fatalf("numeric SaveDirOverride must not create category/TMDB folders, created=%v", stub115.created[createdBefore:])
	}

	createdBefore = len(stub115.created)
	pathOut, err := pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "盗梦空间",
			MediaType:       "movie",
			TMDBID:          27205,
			Year:            2010,
			SaveDirOverride: "/自定义收藏/科幻",
		},
		Candidate: subscription.SearchCandidate{
			Provider: resources.HDHive,
			Slug:     "inception-override",
			Title:    "Inception.2010.2160p",
			ProviderData: map[string]any{
				"unlock_points":       0,
				"unlock_points_known": true,
			},
		},
		ProviderConsole: true,
	})
	if err != nil || !pathOut.Success || !strings.HasSuffix(pathOut.TargetCID, "-科幻") {
		t.Fatalf("custom path SaveDirOverride failed: out=%+v err=%v", pathOut, err)
	}
	for _, entry := range stub115.created[createdBefore:] {
		if strings.Contains(entry, "电影") || strings.Contains(entry, "tmdbid=") {
			t.Fatalf("SaveDirOverride must not append category or TMDB folder, created=%v", stub115.created[createdBefore:])
		}
	}
}

func TestUnifiedHHKanLazyTransferTargetCIDGuardAndQuotaError(t *testing.T) {
	ctx := context.Background()
	var magnetCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`{"items":[{"i":0,"vodId":"v1","title":"人体雕像","year":"2006","type":"电影"}]}`))
		case "/bt":
			_, _ = w.Write([]byte(`{"title":"人体雕像","has_bt":true,"count":2,"bt_items":[
				{"j":0,"magnetId":"4jo8pylg76","name":"Taxidermia.2006.1080p.BluRay.REMUX.mkv","size":"21.8 GB"},
				{"j":1,"magnetId":"quota-mid","name":"Taxidermia.2006.720p.BluRay.mkv","size":"6.4 GB"}
			]}`))
		case "/magnet":
			magnetCalls.Add(1)
			switch r.URL.Query().Get("magnetId") {
			case "4jo8pylg76":
				_, _ = w.Write([]byte(`{"name":"Taxidermia.2006.1080p.BluRay.REMUX.mkv","magnet":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567","size":"21.8 GB"}`))
			case "quota-mid":
				_, _ = w.Write([]byte(`{"type":"toast","message":"今天查阅已超上限，请明天再访问。"}`))
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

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

	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"300": {{CID: "301", Name: "电影"}},
			"301": {},
		},
	}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithCloud115Client(stub115),
		plugins.WithDryRun(false),
	)
	t.Cleanup(pluginsSvc.CloseAiying)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins EnsureSchema: %v", err)
	}
	if _, err := pluginsSvc.EnablePlugin(ctx, "cloud115"); err != nil {
		t.Fatalf("EnablePlugin cloud115: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run": false,
	}, "test"); err != nil {
		t.Fatalf("SavePluginConfig cloud115: %v", err)
	}

	librarySvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := librarySvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library EnsureSchema: %v", err)
	}
	librarySvc.StartGapAutoFillWorker(ctx)
	t.Cleanup(librarySvc.StopGapAutoFillWorker)

	hubSvc := resourcehub.NewService(
		resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("unified-hhkan-test-key")),
		resourcehub.WithAllowPrivateNetworkForTest(true),
	)
	if err := hubSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("hub EnsureSchema: %v", err)
	}
	enabled := true
	baseURL := srv.URL
	if _, err := hubSvc.UpdateProvider(ctx, "hhkan", resourcehub.ProviderConfigUpdateRequest{
		Enabled: &enabled,
		BaseURL: &baseURL,
	}); err != nil {
		t.Fatalf("UpdateProvider hhkan: %v", err)
	}

	pipeline := NewUnifiedResourcePipeline(nil, hubSvc, pluginsSvc, librarySvc, mgr.MediaHub.Reader)

	// 1. Search via unified pipeline must make 0 /magnet calls and pass through magnet_id/vod_id/lazy_magnet.
	searchRes := pipeline.Search(ctx, resources.Query{
		Title:     "人体雕像",
		MediaType: "movie",
		Providers: []string{"hhkan"},
	})
	if magnetCalls.Load() != 0 {
		t.Fatalf("pipeline.Search must make 0 /magnet calls, got %d", magnetCalls.Load())
	}
	if len(searchRes.Items) != 2 {
		t.Fatalf("expected 2 hhkan rows, got %+v", searchRes.Items)
	}
	firstRow := searchRes.Items[0]
	if firstRow["magnet"] != "" || firstRow["magnet_id"] != "4jo8pylg76" || firstRow["vod_id"] != "v1" || firstRow["lazy_magnet"] != true {
		t.Fatalf("unexpected lazy row fields: %+v", firstRow)
	}

	// 2. Transfer with INVALID target CID MUST fail BEFORE resolving magnet (0 quota consumed!).
	cand1 := subscription.CandidateFromResource(firstRow)
	if _, err := pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "人体雕像",
			MediaType:       "movie",
			TMDBID:          13189,
			Year:            2006,
			SaveDirOverride: "0",
		},
		Candidate:       cand1,
		ProviderConsole: true,
	}); err == nil || !strings.Contains(err.Error(), "无效的 115 目录 CID") {
		t.Fatalf("expected invalid target CID error, got %v", err)
	}
	if magnetCalls.Load() != 0 {
		t.Fatalf("invalid target CID must NOT consume hhkan quota, magnetCalls=%d", magnetCalls.Load())
	}

	// 3. Transfer with valid target CID lazily resolves magnet once and submits offline to 115.
	out, err := pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "人体雕像",
			MediaType:       "movie",
			TMDBID:          13189,
			Year:            2006,
			SaveDirOverride: "301",
		},
		Candidate:       cand1,
		ProviderConsole: true,
	})
	if err != nil || !out.Success {
		t.Fatalf("lazy hhkan transfer failed: out=%+v err=%v", out, err)
	}
	if magnetCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 /magnet call for lazy transfer, got %d", magnetCalls.Load())
	}
	if len(stub115.offlineLinks) != 1 || stub115.offlineLinks[0] != "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("unexpected 115 offline link submitted: %v", stub115.offlineLinks)
	}
	// Verify the resolved magnet was persisted into SQLite hhkan_magnet_cache.
	if cached, ok := hubSvc.GetCachedHHKanMagnet(ctx, "4jo8pylg76"); !ok || cached.Magnet != "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("expected persisted hhkan_magnet_cache entry, ok=%v cached=%+v", ok, cached)
	}

	// 4. Quota toast during lazy resolution surfaces resources.QuotaExhausted + real Chinese message.
	cand2 := subscription.CandidateFromResource(searchRes.Items[1])
	_, err = pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "人体雕像",
			MediaType:       "movie",
			TMDBID:          13189,
			Year:            2006,
			SaveDirOverride: "301",
		},
		Candidate:       cand2,
		ProviderConsole: true,
	})
	if err == nil {
		t.Fatal("expected quota exceeded error")
	}
	if !errors.Is(err, resources.QuotaExhausted) || resources.Reason(err) != resources.QuotaExhausted {
		t.Fatalf("expected resources.QuotaExhausted, got err=%v reason=%q", err, resources.Reason(err))
	}
	if !errors.Is(err, hhkan.ErrDailyQuotaExceeded) {
		t.Fatalf("expected hhkan.ErrDailyQuotaExceeded, got %v", err)
	}
	if !strings.Contains(err.Error(), "今天查阅已超上限") || strings.Contains(err.Error(), "该资源未包含可用的磁力或离线链接") {
		t.Fatalf("unexpected quota error text: %q", err.Error())
	}
}

func TestUnifiedHHKanLazyInvalidLinkRejectedAndMagnetIDTrimmed(t *testing.T) {
	ctx := context.Background()
	var gotMagnetIDs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/magnet" {
			http.NotFound(w, r)
			return
		}
		mid := r.URL.Query().Get("magnetId")
		gotMagnetIDs = append(gotMagnetIDs, mid)
		switch mid {
		case "bad-link-mid":
			_, _ = w.Write([]byte(`{"name":"Broken.mkv","magnet":"https://example.com/not-a-magnet","size":"1 GB"}`))
		case "good-trim-mid":
			_, _ = w.Write([]byte(`{"name":"Good.mkv","magnet":"magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":"2 GB"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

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

	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"301": {},
		},
	}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithCloud115Client(stub115),
		plugins.WithDryRun(false),
	)
	t.Cleanup(pluginsSvc.CloseAiying)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins EnsureSchema: %v", err)
	}
	if _, err := pluginsSvc.EnablePlugin(ctx, "cloud115"); err != nil {
		t.Fatalf("EnablePlugin cloud115: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false}, "test"); err != nil {
		t.Fatalf("SavePluginConfig cloud115: %v", err)
	}

	librarySvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := librarySvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library EnsureSchema: %v", err)
	}
	librarySvc.StartGapAutoFillWorker(ctx)
	t.Cleanup(librarySvc.StopGapAutoFillWorker)

	hubSvc := resourcehub.NewService(
		resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("lazy-invalid-link-key")),
		resourcehub.WithAllowPrivateNetworkForTest(true),
	)
	if err := hubSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("hub EnsureSchema: %v", err)
	}
	enabled := true
	baseURL := srv.URL
	if _, err := hubSvc.UpdateProvider(ctx, "hhkan", resourcehub.ProviderConfigUpdateRequest{
		Enabled: &enabled,
		BaseURL: &baseURL,
	}); err != nil {
		t.Fatalf("UpdateProvider hhkan: %v", err)
	}

	pipeline := NewUnifiedResourcePipeline(nil, hubSvc, pluginsSvc, librarySvc, mgr.MediaHub.Reader)

	// 1. Lazy resolution returning an invalid non-magnet URL MUST be rejected (not passed to 115) and trim MagnetID.
	_, err = pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "无效链接测试",
			MediaType:       "movie",
			SaveDirOverride: "301",
		},
		Candidate: subscription.SearchCandidate{
			Provider: resources.HHKan,
			Slug:     "hhkan:mid:bad-link-mid",
			Title:    "Broken.mkv",
			MagnetID: "  bad-link-mid  ",
		},
		ProviderConsole: true,
	})
	if err == nil || !errors.Is(err, resources.ErrTransferNotStarted) {
		t.Fatalf("expected ErrTransferNotStarted for invalid lazy link, got %v", err)
	}
	if len(stub115.offlineLinks) != 0 {
		t.Fatalf("invalid lazy link must NEVER reach 115 offline submitter: %v", stub115.offlineLinks)
	}
	if len(gotMagnetIDs) != 1 || gotMagnetIDs[0] != "bad-link-mid" {
		t.Fatalf("expected trimmed magnetId bad-link-mid, got %v", gotMagnetIDs)
	}
	var markCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_transfer_marks`).Scan(&markCount); err != nil || markCount != 0 {
		t.Fatalf("failed invalid lazy link must not leave pending transfer marks, count=%d err=%v", markCount, err)
	}

	// 2. Valid padded MagnetID trims cleanly and persists canonical hhkan:mid:<trimmed> key.
	out, err := pipeline.Transfer(ctx, subscription.TransferRequest{
		Subscription: subscription.ContentSubscription{
			Title:           "空格修剪测试",
			MediaType:       "movie",
			SaveDirOverride: "301",
		},
		Candidate: subscription.SearchCandidate{
			Provider: resources.HHKan,
			Slug:     "hhkan:mid:good-trim-mid",
			Title:    "Good.mkv",
			MagnetID: "  good-trim-mid  ",
		},
		ProviderConsole: true,
	})
	if err != nil || !out.Success {
		t.Fatalf("trimmed valid lazy transfer failed: out=%+v err=%v", out, err)
	}
	var trimmedMarkCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_transfer_marks WHERE resource_key = 'hhkan:mid:good-trim-mid'`).Scan(&trimmedMarkCount); err != nil || trimmedMarkCount != 1 {
		t.Fatalf("expected trimmed hhkan:mid:good-trim-mid transfer mark, count=%d err=%v", trimmedMarkCount, err)
	}
}
