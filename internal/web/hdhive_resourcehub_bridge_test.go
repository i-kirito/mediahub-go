package web

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type stubWebHDHiveClient struct {
	configured  bool
	authorized  bool
	items       []plugins.HDHiveSearchItem
	unlockOut   *plugins.HDHiveUnlockOutcome
	unlockCalls int
}

func (s *stubWebHDHiveClient) Configured() bool { return s.configured }
func (s *stubWebHDHiveClient) Authorized(_ context.Context) bool {
	return s.configured && s.authorized
}
func (s *stubWebHDHiveClient) Search(_ context.Context, _ plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	return append([]plugins.HDHiveSearchItem(nil), s.items...), nil
}
func (s *stubWebHDHiveClient) Checkin(_ context.Context, _, _ string) (*plugins.HDHiveCheckinOutcome, error) {
	return &plugins.HDHiveCheckinOutcome{Success: true, PointsEarned: 5, Message: "ok"}, nil
}
func (s *stubWebHDHiveClient) Unlock(_ context.Context, _ plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	s.unlockCalls++
	return s.unlockOut, nil
}

func TestResourceHubHDHiveBridgeEndToEnd(t *testing.T) {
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
	defer mgr.Close()

	client := &stubWebHDHiveClient{
		configured: true,
		authorized: true,
		items: []plugins.HDHiveSearchItem{
			{
				Slug:        "slug-115-direct",
				Title:       "沙丘2 2160p HDR",
				MediaType:   "movie",
				Size:        "24.5 GB",
				Quality:     "4K",
				Unlocked:    true,
				PointsCost:  0,
				Raw: map[string]any{
					"slug":            "slug-115-direct",
					"title":           "沙丘2 2160p HDR",
					"pan_type":        "115",
					"share_url":       "https://115.com/s/swdune2024",
					"passcode":        "8899",
					"validate_status": "valid",
					"is_unlocked":     true,
					"unlock_points":   0,
				},
			},
			{
				Slug:       "slug-locked-paid",
				Title:      "沙丘2 REMUX 4K",
				MediaType:  "movie",
				Size:       "62 GB",
				Unlocked:   false,
				PointsCost: 5,
				Raw: map[string]any{
					"slug":            "slug-locked-paid",
					"title":           "沙丘2 REMUX 4K",
					"pan_type":        "115",
					"validate_status": "valid",
					"is_unlocked":     false,
					"unlock_points":   5,
				},
			},
		},
		unlockOut: &plugins.HDHiveUnlockOutcome{
			Success:    true,
			ShareURL:   "https://115.com/s/swremux01?password=z9x8",
			AccessCode: "z9x8",
			PointsCost: 5,
			Message:    "已解锁",
		},
	}

	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithDryRun(false),
		plugins.WithHDHiveClient(client),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("pluginsSvc.EnsureSchema: %v", err)
	}

	bridge := NewResourceHubHDHiveBridge(pluginsSvc)
	rhSvc := resourcehub.NewService(
		resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("web-bridge-test-key")),
		resourcehub.WithHDHiveBridge(bridge),
	)
	if err := rhSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("rhSvc.EnsureSchema: %v", err)
	}

	// Ping returns ok when configured and authorized
	pingRes, err := rhSvc.PingProvider(ctx, "hdhive")
	if err != nil || !pingRes.OK || pingRes.Status != "ok" {
		t.Fatalf("PingProvider(hdhive) failed: %+v err=%v", pingRes, err)
	}

	// Search returns mapped 115 + locked candidates
	searchRes, err := rhSvc.Search(ctx, resourcehub.SearchQuery{
		Keyword:      "沙丘2",
		Providers:    []string{"hdhive"},
		SaveSnapshot: true,
	})
	if err != nil {
		t.Fatalf("Search(hdhive): %v", err)
	}
	if searchRes.Total != 2 || searchRes.SnapshotID <= 0 {
		t.Fatalf("expected 2 candidates + snapshot, got total=%d snap=%d", searchRes.Total, searchRes.SnapshotID)
	}
	foundDirect := false
	foundLocked := false
	for _, c := range searchRes.Candidates {
		if c.Provider != "hdhive" {
			t.Fatalf("unexpected provider %q", c.Provider)
		}
		if c.ID == "slug-115-direct" {
			foundDirect = true
			if c.LinkType != "115" || !c.Transferable || c.Passcode != "8899" || c.Locked || c.SizeGB < 24 {
				t.Fatalf("unexpected direct candidate: %+v", c)
			}
		}
		if c.ID == "slug-locked-paid" {
			foundLocked = true
			if !c.Locked || c.CreditCost != 5 || c.LinkType != "locked" {
				t.Fatalf("unexpected locked candidate: %+v", c)
			}
		}
	}
	if !foundDirect || !foundLocked {
		t.Fatalf("expected both direct and locked candidates, got %+v", searchRes.Candidates)
	}

	// Unlock delegates to pluginsSvc and returns unredacted URL + passcode
	unlockRes, err := rhSvc.UnlockProvider(ctx, "hdhive", resourcehub.ProviderUnlockRequest{
		LinkID:       "slug-locked-paid",
		ExpectedCost: 5,
		Meta:         map[string]any{"slug": "slug-locked-paid", "title": "沙丘2 REMUX 4K"},
	})
	if err != nil || unlockRes == nil || !unlockRes.OK || unlockRes.ShareURL != "https://115.com/s/swremux01?password=z9x8" || unlockRes.Passcode != "z9x8" {
		t.Fatalf("UnlockProvider(hdhive) failed: %+v err=%v", unlockRes, err)
	}

	// SyncEnabled toggles plugin state cleanly
	if err := bridge.SyncEnabled(ctx, false); err != nil {
		t.Fatalf("SyncEnabled(false): %v", err)
	}
	def, err := pluginsSvc.GetPlugin(ctx, "hdhive")
	if err != nil || def.Enabled {
		t.Fatalf("expected hdhive plugin disabled after SyncEnabled(false), got %+v err=%v", def, err)
	}
	if err := rhSvc.ReconcileHDHiveEnabled(ctx, def.Enabled); err != nil {
		t.Fatalf("ReconcileHDHiveEnabled: %v", err)
	}
	sources, err := rhSvc.ListSources(ctx)
	if err != nil {
		t.Fatalf("ListSources: %v", err)
	}
	for _, s := range sources {
		if s.Key == "hdhive" && s.Enabled {
			t.Fatalf("expected hdhive disabled in sources after startup reconcile, got %+v", s)
		}
	}
}

func TestPR126_HDHiveBridgeUnlockCreditFallbackAndEmptyShareURL(t *testing.T) {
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
	defer mgr.Close()

	client := &stubWebHDHiveClient{
		configured: true,
		authorized: true,
		unlockOut: &plugins.HDHiveUnlockOutcome{
			Success:    true,
			ShareURL:   "",
			PointsCost: 0,
			Message:    "",
		},
	}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithDryRun(false),
		plugins.WithHDHiveClient(client),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("pluginsSvc.EnsureSchema: %v", err)
	}
	bridge := NewResourceHubHDHiveBridge(pluginsSvc)

	// 1. ExpectedCost=0 falls back to Meta["points"]=10 and blocks when MaxCredit=5
	res, err := bridge.Unlock(ctx, resourcehub.ProviderUnlockRequest{
		LinkID:       "slug-over-limit",
		ExpectedCost: 0,
		MaxCredit:    5,
		Meta:         map[string]any{"points": 10},
	})
	if !errors.Is(err, resourcehub.ErrCreditLimitExceeded) {
		t.Fatalf("expected ErrCreditLimitExceeded, got err=%v res=%+v", err, res)
	}
	if res == nil || res.OK || res.Status != "credit_exceeded" || res.Cost != 10 {
		t.Fatalf("unexpected credit_exceeded result: %+v", res)
	}
	if client.unlockCalls != 0 {
		t.Fatalf("expected upstream unlock not called on credit_exceeded, got %d calls", client.unlockCalls)
	}

	// 2. Upstream returns Success: true with empty ShareURL -> OK=false, Status="error", no "解锁成功"
	res2, err2 := bridge.Unlock(ctx, resourcehub.ProviderUnlockRequest{
		LinkID:       "slug-empty-url",
		ExpectedCost: 2,
		MaxCredit:    5,
	})
	if err2 != nil {
		t.Fatalf("unexpected error on empty share URL result: %v", err2)
	}
	if res2 == nil || res2.OK || res2.Status != "error" {
		t.Fatalf("expected OK=false Status=error when ShareURL is empty, got %+v", res2)
	}
	if strings.Contains(res2.Message, "解锁成功") {
		t.Fatalf("empty ShareURL message must not claim 解锁成功, got %q", res2.Message)
	}
}
