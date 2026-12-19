package plugins

import (
	"context"
	"errors"
	"testing"

	"mediahub-go/internal/domain/resources"
)

func TestHDHiveGapTransferUsesPointsRateAndDryRunGuards(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	hive, drive := &fakeHDHive{}, &fakeCloud115{}
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithHDHiveClient(hive), WithCloud115Client(drive))
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	configure := func(id string, config map[string]any) {
		t.Helper()
		if _, err := s.SavePluginConfig(ctx, id, config, "test"); err != nil {
			t.Fatal(err)
		}
	}
	row := map[string]any{"slug": "fixture", "title": "S01E01", "unlock_points": 6}
	configure("cloud115", map[string]any{"dry_run": false, "target_cid": "123"})
	configure("hdhive", map[string]any{"dry_run": true, "unlock_points_limit": 5, "unlock_rate_count": 1})
	if result, err := s.TransferHDHiveGap(ctx, row); err != nil || result["dry_run"] != true || hive.unlockCalls.Load() != 0 {
		t.Fatal(result, err)
	}
	configure("hdhive", map[string]any{"dry_run": false, "unlock_points_limit": 5, "unlock_rate_count": 1})
	if _, err := s.TransferHDHiveGap(ctx, row); !errors.Is(err, resources.PointsExceeded) || hive.unlockCalls.Load() != 0 {
		t.Fatal(err)
	}
	row["unlock_points"] = 5
	row["unlock_points_known"] = false
	if _, err := s.TransferHDHiveGap(ctx, row); !errors.Is(err, resources.PointsExceeded) || hive.unlockCalls.Load() != 0 {
		t.Fatal(err)
	}
	row["unlock_points_known"] = true
	if result, err := s.TransferHDHiveGap(ctx, row); err != nil || result["transferred"] != true || result["target_cid"] != "123" || hive.unlockCalls.Load() != 1 {
		t.Fatal(result, err)
	}
	if _, err := s.SearchHDHiveResources(ctx, resources.Query{Automatic: true, Title: "Fixture"}); !errors.Is(err, resources.RateLimited) {
		t.Fatal(err)
	}
	if _, err := s.TransferHDHiveGap(ctx, row); !errors.Is(err, resources.RateLimited) || hive.unlockCalls.Load() != 1 {
		t.Fatal(err)
	}
}

type gapOfflineDrive struct {
	fakeCloud115
	destination string
}

func (d *gapOfflineDrive) CreateOfflineTask(_ context.Context, _ string, cid string) (map[string]any, error) {
	d.destination = cid
	return map[string]any{"ok": true}, nil
}

func TestAutomaticAiyingOfflineSharesTheConfiguredIntake(t *testing.T) {
	ctx := context.Background()
	drive := &gapOfflineDrive{}
	s := NewService(WithCloud115Client(drive))
	configure := func(dry bool) {
		t.Helper()
		if _, err := s.SavePluginConfig(ctx, "cloud115", map[string]any{
			"dry_run": false, "offline_dry_run": dry, "target_cid": "123", "offline_folders": "manual-only:789",
		}, "test"); err != nil {
			t.Fatal(err)
		}
	}
	candidate := resources.TransferCandidate{Kind: "ed2k", URL: "ed2k://|file|Fixture|1|0123456789abcdef0123456789abcdef|/", Query: resources.Query{Automatic: true}}
	configure(true)
	if got, err := s.TransferAiying(ctx, candidate); err != nil || got["dry_run"] != true || drive.destination != "" {
		t.Fatal(got, err, drive.destination)
	}
	configure(false)
	if got, err := s.TransferAiying(ctx, candidate); err != nil || got["submitted"] != true || drive.destination != "123" {
		t.Fatal(got, err, drive.destination)
	}
}
