package web

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/subscription"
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

func (s *stubSubCloud115Client) CreateOfflineTask(_ context.Context, _ string, targetCID string) (map[string]any, error) {
	s.transferCIDs = append(s.transferCIDs, targetCID)
	return map[string]any{"status": "success", "submitted": true, "target_cid": targetCID}, nil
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
