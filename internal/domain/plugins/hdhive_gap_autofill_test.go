package plugins

import (
	"context"
	"errors"
	"testing"
	"time"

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

type pointsLimitedHDHive struct {
	fakeHDHive
	failPaid   bool
	searchRows []HDHiveSearchItem
	unlocked   []string
}

func (p *pointsLimitedHDHive) Search(_ context.Context, _ HDHiveSearchRequest) ([]HDHiveSearchItem, error) {
	return p.searchRows, nil
}

func (p *pointsLimitedHDHive) Unlock(_ context.Context, req HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error) {
	p.unlockCalls.Add(1)
	p.unlocked = append(p.unlocked, req.Slug)
	if p.failPaid && req.Slug != "free-0" && req.Slug != "already-unlocked" {
		return nil, resources.ErrHDHiveInsufficientPoints
	}
	return &HDHiveUnlockOutcome{Success: true, ShareURL: "https://115.com/s/" + req.Slug, PointsCost: 0}, nil
}

func TestHDHiveInsufficientPointsCooldownAllowsFreeAndClearsOnCheckin(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	hive := &pointsLimitedHDHive{failPaid: true}
	drive := &fakeCloud115{}
	s := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(hive),
		WithCloud115Client(drive),
		WithClock(func() time.Time { return now }),
	)
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for id, cfg := range map[string]map[string]any{
		"cloud115": {"dry_run": false, "target_cid": "123"},
		"hdhive":   {"dry_run": false, "unlock_points_limit": 20, "unlock_rate_count": 20},
	} {
		if _, err := s.SavePluginConfig(ctx, id, cfg, "test"); err != nil {
			t.Fatal(err)
		}
	}

	// First paid attempt discovers insufficient points and activates cooldown.
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "paid-1", "title": "Paid 1", "unlock_points": 4, "unlock_points_known": true,
	}); !errors.Is(err, resources.ErrHDHiveInsufficientPoints) || hive.unlockCalls.Load() != 1 {
		t.Fatalf("first paid attempt err=%v calls=%d", err, hive.unlockCalls.Load())
	}
	if s.HDHiveInsufficientPointsCooldownUntil().IsZero() {
		t.Fatal("expected insufficient points cooldown to be active")
	}

	// Second paid attempt and unknown-points attempt must be skipped without upstream Unlock or extra history row.
	var historyBefore int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM hdhive_unlock_history").Scan(&historyBefore); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "paid-2", "title": "Paid 2", "unlock_points": 5, "unlock_points_known": true,
	}); !errors.Is(err, resources.ErrHDHiveInsufficientPoints) || hive.unlockCalls.Load() != 1 {
		t.Fatalf("second paid attempt should skip upstream unlock: err=%v calls=%d", err, hive.unlockCalls.Load())
	}
	var historyAfter int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM hdhive_unlock_history").Scan(&historyAfter); err != nil || historyAfter != historyBefore {
		t.Fatalf("blocked paid attempt wrote unlock history: before=%d after=%d err=%v", historyBefore, historyAfter, err)
	}

	// Confirmed 0-point free resource and already-unlocked resource still succeed during cooldown.
	if res, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "free-0", "title": "Free 0", "unlock_points": 0, "unlock_points_known": true,
	}); err != nil || res["transferred"] != true || hive.unlockCalls.Load() != 2 {
		t.Fatalf("free resource failed during cooldown: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}
	if res, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "already-unlocked", "title": "Unlocked", "unlock_points": 8, "unlock_points_known": true, "is_unlocked": true,
	}); err != nil || res["transferred"] != true || hive.unlockCalls.Load() != 3 {
		t.Fatalf("already unlocked resource failed during cooldown: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}

	// Automatic search during cooldown filters out paid items and keeps 0-point free items.
	hive.searchRows = []HDHiveSearchItem{
		{Slug: "paid-search", Title: "Paid", PointsCost: 5, Raw: map[string]any{"unlock_points": 5, "pan_type": "115"}},
	}
	if _, err := s.SearchHDHiveResources(ctx, resources.Query{Automatic: true, Title: "Fixture", MediaType: "movie"}); !errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
		t.Fatalf("paid-only search during cooldown got err=%v", err)
	}
	hive.searchRows = append(hive.searchRows, HDHiveSearchItem{
		Slug: "free-search", Title: "Free", PointsCost: 0, Raw: map[string]any{"unlock_points": 0, "pan_type": "115"},
	})
	rows, err := s.SearchHDHiveResources(ctx, resources.Query{Automatic: true, Title: "Fixture", MediaType: "movie"})
	if err != nil || len(rows) != 1 || rows[0]["slug"] != "free-search" {
		t.Fatalf("mixed search during cooldown got rows=%v err=%v", rows, err)
	}

	// Live checkin clears the cooldown so paid unlock can proceed again.
	hive.failPaid = false
	if _, err := s.CheckinHDHive(ctx, HDHiveCheckinRequest{AccountID: "primary", Mode: "normal"}); err != nil {
		t.Fatal(err)
	}
	if !s.HDHiveInsufficientPointsCooldownUntil().IsZero() {
		t.Fatal("checkin did not clear insufficient-points cooldown")
	}
	if res, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "paid-after-checkin", "title": "Paid After Checkin", "unlock_points": 4, "unlock_points_known": true,
	}); err != nil || res["transferred"] != true || hive.unlockCalls.Load() != 4 {
		t.Fatalf("paid unlock after checkin failed: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}
}
