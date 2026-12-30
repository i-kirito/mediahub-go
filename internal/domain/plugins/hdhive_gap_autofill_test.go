package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

type concurrentBarrierHDHive struct {
	entered   chan string
	release   chan struct{}
	inFlight  atomic.Int32
	maxActive atomic.Int32
}

func (c *concurrentBarrierHDHive) Configured() bool { return true }
func (c *concurrentBarrierHDHive) Search(_ context.Context, _ HDHiveSearchRequest) ([]HDHiveSearchItem, error) {
	return nil, nil
}
func (c *concurrentBarrierHDHive) Checkin(_ context.Context, _, _ string) (*HDHiveCheckinOutcome, error) {
	return &HDHiveCheckinOutcome{Success: true}, nil
}
func (c *concurrentBarrierHDHive) Unlock(ctx context.Context, req HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error) {
	cur := c.inFlight.Add(1)
	defer c.inFlight.Add(-1)
	for {
		prev := c.maxActive.Load()
		if cur <= prev || c.maxActive.CompareAndSwap(prev, cur) {
			break
		}
	}
	c.entered <- req.Slug
	select {
	case <-c.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &HDHiveUnlockOutcome{Success: true, ShareURL: "https://115.com/s/" + req.Slug}, nil
}

func TestHDHiveGapUnlockDoesNotHoldMutexAcrossNetworkIO(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mgr := openTestDB(t)
	hive := &concurrentBarrierHDHive{
		entered: make(chan string, 2),
		release: make(chan struct{}),
	}
	drive := &fakeCloud115{}
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithHDHiveClient(hive), WithCloud115Client(drive))
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "123"}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePluginConfig(ctx, "hdhive", map[string]any{"dry_run": false, "unlock_points_limit": 10, "unlock_rate_count": 5}, "test"); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, slug := range []string{"slug-a", "slug-b"} {
		wg.Add(1)
		go func(sl string) {
			defer wg.Done()
			_, err := s.TransferHDHiveGap(ctx, map[string]any{
				"slug": sl, "title": "Show", "unlock_points": 0, "unlock_points_known": true,
			})
			errs <- err
		}(slug)
	}

	// Both distinct slugs MUST enter Unlock concurrently (proving gapUnlockMu is NOT held across network I/O).
	for i := 0; i < 2; i++ {
		select {
		case <-hive.entered:
		case <-time.After(2 * time.Second):
			close(hive.release)
			t.Fatalf("gapUnlockMu blocked concurrent Unlock network I/O (only %d entered)", i)
		}
	}
	close(hive.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("TransferHDHiveGap failed: %v", err)
		}
	}
	if hive.maxActive.Load() < 2 {
		t.Fatalf("expected concurrent Unlock network I/O (maxActive>=2), got %d", hive.maxActive.Load())
	}
}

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
	// P1-A: outside cooldown, is_unlocked=true without a direct 115 link must NOT bypass points/unknown-points limits.
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "unlocked-over-limit", "title": "OverLimit", "unlock_points": 6, "unlock_points_known": true, "is_unlocked": true,
	}); !errors.Is(err, resources.PointsExceeded) || hive.unlockCalls.Load() != 0 {
		t.Fatalf("is_unlocked without direct link bypassed points limit: err=%v calls=%d", err, hive.unlockCalls.Load())
	}
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "unlocked-unknown", "title": "Unknown", "unlock_points": 5, "unlock_points_known": false, "is_unlocked": true,
	}); !errors.Is(err, resources.PointsExceeded) || hive.unlockCalls.Load() != 0 {
		t.Fatalf("is_unlocked without direct link bypassed unknown-points guard: err=%v calls=%d", err, hive.unlockCalls.Load())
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
	// P1-B: disabling hdhive must block direct-115 share fast path too.
	if _, err := s.DisablePlugin(ctx, "hdhive"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "direct-while-disabled", "title": "Direct", "share_url": "https://115.com/s/directdisabled",
	}); !errors.Is(err, resources.ErrTransferNotStarted) || hive.unlockCalls.Load() != 1 {
		t.Fatalf("disabled hdhive plugin allowed direct 115 transfer: err=%v calls=%d", err, hive.unlockCalls.Load())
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

	// Confirmed 0-point free resource succeeds during cooldown.
	if res, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "free-0", "title": "Free 0", "unlock_points": 0, "unlock_points_known": true,
	}); err != nil || res["transferred"] != true || hive.unlockCalls.Load() != 2 {
		t.Fatalf("free resource failed during cooldown: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}
	// Fractional positive points (0.5) must never truncate to 0 free.
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "fractional-paid", "title": "Fractional", "unlock_points": 0.5,
	}); !errors.Is(err, resources.PointsExceeded) || hive.unlockCalls.Load() != 2 {
		t.Fatalf("fractional points should be rejected: err=%v calls=%d", err, hive.unlockCalls.Load())
	}
	// Unverified is_unlocked without a real direct 115 share URL must NOT bypass cooldown.
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "unverified-unlocked", "title": "Unverified", "unlock_points": 8, "unlock_points_known": true, "is_unlocked": true,
	}); !errors.Is(err, resources.ErrHDHiveInsufficientPoints) || hive.unlockCalls.Load() != 2 {
		t.Fatalf("unverified is_unlocked should be blocked during cooldown: err=%v calls=%d", err, hive.unlockCalls.Load())
	}
	// Non-Symedia candidate with a real direct 115 share URL transfers directly without calling Unlock.
	if res, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug": "direct-115", "title": "Direct 115", "unlock_points": 8, "share_url": "https://115.com/s/direct115", "access_code": "abcd",
	}); err != nil || res["transferred"] != true || hive.unlockCalls.Load() != 2 {
		t.Fatalf("direct 115 link should bypass unlock even in non-Symedia mode: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}

	// Automatic search during cooldown filters out paid, fractional, and unverified is_unlocked items; keeps 0-point free and direct 115 items.
	hive.searchRows = []HDHiveSearchItem{
		{Slug: "paid-search", Title: "Paid", PointsCost: 5, Raw: map[string]any{"unlock_points": 5, "pan_type": "115"}},
		{Slug: "fractional-search", Title: "Fractional", PointsCost: 0, Raw: map[string]any{"unlock_points": 0.5, "pan_type": "115"}},
		{Slug: "unverified-unlocked-search", Title: "UnlockedNoLink", PointsCost: 5, Unlocked: true, Raw: map[string]any{"unlock_points": 5, "is_unlocked": true, "pan_type": "115"}},
	}
	if _, err := s.SearchHDHiveResources(ctx, resources.Query{Automatic: true, Title: "Fixture", MediaType: "movie"}); !errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
		t.Fatalf("paid-only search during cooldown got err=%v", err)
	}
	hive.searchRows = append(hive.searchRows,
		HDHiveSearchItem{Slug: "free-search", Title: "Free", PointsCost: 0, Raw: map[string]any{"unlock_points": 0, "pan_type": "115"}},
		HDHiveSearchItem{Slug: "direct-search", Title: "Direct", PointsCost: 5, Raw: map[string]any{"unlock_points": 5, "share_url": "https://115.com/s/direct2", "pan_type": "115"}},
	)
	rows, err := s.SearchHDHiveResources(ctx, resources.Query{Automatic: true, Title: "Fixture", MediaType: "movie"})
	if err != nil || len(rows) != 2 || rows[0]["slug"] != "free-search" || rows[1]["slug"] != "direct-search" {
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
	}); err != nil || res["transferred"] != true || hive.unlockCalls.Load() != 3 {
		t.Fatalf("paid unlock after checkin failed: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}
}

func TestP1_1_TransferHDHiveSubscriptionMaxCreditZeroAndAlreadyUnlocked(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	hive := &pointsLimitedHDHive{failPaid: false}
	drive := &fakeCloud115{}
	s := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(hive),
		WithCloud115Client(drive),
	)
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for id, cfg := range map[string]map[string]any{
		"cloud115": {"dry_run": false, "target_cid": "123"},
		"hdhive":   {"dry_run": false, "unlock_points_limit": 0, "unlock_rate_count": 20},
	} {
		if _, err := s.SavePluginConfig(ctx, id, cfg, "test"); err != nil {
			t.Fatal(err)
		}
	}

	// 1. max_credit == 0 allows known 0-point free items (auto & manual).
	res, err := s.TransferHDHiveSubscription(ctx, map[string]any{
		"slug": "free-auto", "title": "Free Auto", "unlock_points": 0, "unlock_points_known": true,
	}, "123", 0, true)
	if err != nil || res["transferred"] != true || hive.unlockCalls.Load() != 1 {
		t.Fatalf("max_credit=0 should allow known 0-point free item in auto mode: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}
	res, err = s.TransferHDHiveSubscription(ctx, map[string]any{
		"slug": "free-manual", "title": "Free Manual", "unlock_points": 0, "unlock_points_known": true,
	}, "123", 0, false)
	if err != nil || res["transferred"] != true || hive.unlockCalls.Load() != 2 {
		t.Fatalf("max_credit=0 should allow known 0-point free item in manual mode: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}

	// 2. max_credit == 0 rejects points >= 1, unknown points, and negative max_credit with PointsExceeded.
	for _, tc := range []struct {
		name      string
		row       map[string]any
		maxCredit int
		automatic bool
	}{
		{
			name:      "paid_1_auto",
			row:       map[string]any{"slug": "paid-1", "title": "Paid 1", "unlock_points": 1, "unlock_points_known": true},
			maxCredit: 0,
			automatic: true,
		},
		{
			name:      "paid_1_manual_locked",
			row:       map[string]any{"slug": "paid-1-m", "title": "Paid 1 M", "unlock_points": 1, "unlock_points_known": true, "is_unlocked": false},
			maxCredit: 0,
			automatic: false,
		},
		{
			name:      "unknown_points_flag",
			row:       map[string]any{"slug": "unk-flag", "title": "Unknown", "unlock_points": 0, "unlock_points_known": false},
			maxCredit: 0,
			automatic: true,
		},
		{
			name:      "missing_points",
			row:       map[string]any{"slug": "unk-missing", "title": "Missing"},
			maxCredit: 0,
			automatic: true,
		},
		{
			name:      "negative_max_credit",
			row:       map[string]any{"slug": "neg-cap", "title": "Neg Cap", "unlock_points": 0, "unlock_points_known": true},
			maxCredit: -1,
			automatic: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := hive.unlockCalls.Load()
			if _, err := s.TransferHDHiveSubscription(ctx, tc.row, "123", tc.maxCredit, tc.automatic); !errors.Is(err, resources.PointsExceeded) {
				t.Fatalf("expected PointsExceeded, got %v", err)
			}
			if hive.unlockCalls.Load() != before {
				t.Fatalf("rejected candidate must not call Unlock: before=%d after=%d", before, hive.unlockCalls.Load())
			}
		})
	}

	// 3. Auto transfer with max_credit == 0 must STILL reject is_unlocked=true without direct link if points > 0.
	before := hive.unlockCalls.Load()
	if _, err := s.TransferHDHiveSubscription(ctx, map[string]any{
		"slug": "already-unlocked", "title": "Already Unlocked", "unlock_points": 5, "unlock_points_known": true, "is_unlocked": true,
	}, "123", 0, true); !errors.Is(err, resources.PointsExceeded) || hive.unlockCalls.Load() != before {
		t.Fatalf("auto transfer with max_credit=0 must not unlock paid is_unlocked item: err=%v calls=%d/%d", err, hive.unlockCalls.Load(), before)
	}

	// 4. Manual/non-auto transfer handles is_unlocked=true without deducting credits even under max_credit=0 & unlock_points_limit=0.
	res, err = s.TransferHDHiveSubscription(ctx, map[string]any{
		"slug": "already-unlocked", "title": "Already Unlocked", "unlock_points": 5, "unlock_points_known": true, "is_unlocked": true,
	}, "123", 0, false)
	if err != nil || res["transferred"] != true || hive.unlockCalls.Load() != before+1 {
		t.Fatalf("manual transfer of already-unlocked item failed: res=%v err=%v calls=%d", res, err, hive.unlockCalls.Load())
	}
	var spentPoints int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx,
		`SELECT points_cost FROM hdhive_unlock_history WHERE slug = 'already-unlocked' AND status = 'unlocked' ORDER BY id DESC LIMIT 1`,
	).Scan(&spentPoints); err != nil || spentPoints != 0 {
		t.Fatalf("expected 0 credits deducted for already-unlocked item, got points=%d err=%v", spentPoints, err)
	}
}

func TestHDHiveGapAndManualAnchoredViaFBZFulfiller(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	fulfiller := &stubFBZFulfillerHDHive{}
	var notified []string
	// Intentionally omit WithCloud115Client and keep default cloud115(dry_run=true)
	// to verify FBZ fulfiller does NOT require local 115 or cloud115.dry_run=false.
	s := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(fulfiller),
	)
	s.SetHDHiveIngestSuccessObserver(func(src string) { notified = append(notified, src) })
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePluginConfig(ctx, "hdhive", map[string]any{
		"account_source":      "fbz",
		"dry_run":             false,
		"unlock_points_limit": 10,
		"unlock_rate_count":   10,
	}, "test"); err != nil {
		t.Fatal(err)
	}

	// 1. Points limit still enforced before calling FulfillHDHive, and resolveTarget is not called on rejection.
	var resolveCalls int
	if _, err := s.TransferHDHiveSubscriptionTo(ctx, map[string]any{
		"slug":                "too-expensive",
		"title":               "Expensive Show",
		"media_type":          "tv",
		"tmdb_id":             95396,
		"unlock_points":       25,
		"unlock_points_known": true,
	}, 10, func(context.Context) (string, error) {
		resolveCalls++
		return "should-not-run", nil
	}); !errors.Is(err, resources.PointsExceeded) || fulfiller.calls != 0 || resolveCalls != 0 {
		t.Fatalf("expected PointsExceeded without calling fulfiller or resolveTarget, got err=%v calls=%d resolveCalls=%d", err, fulfiller.calls, resolveCalls)
	}

	// 2. Gap transfer succeeds under default cloud115(dry_run=true) without local cloud115, passes episodes, records history + episodes + observer.
	res, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug":                "fbz-gap-tv",
		"title":               "Severance S01E05",
		"media_title":         "Severance",
		"media_type":          "tv",
		"tmdb_id":             95396,
		"pan_type":            "115",
		"unlock_points":       3,
		"unlock_points_known": true,
		"target_season":       1,
		"target_episodes":     []int{5},
	})
	if err != nil || res["transferred"] != true || res["provider"] != "fbz_hdhive" || fulfiller.calls != 1 {
		t.Fatalf("FBZ gap transfer failed: res=%+v err=%v calls=%d", res, err, fulfiller.calls)
	}
	if fulfiller.lastReq.TMDBID != 95396 || fulfiller.lastReq.TargetSeason != 1 || len(fulfiller.lastReq.TargetEpisodes) != 1 || fulfiller.lastReq.TargetEpisodes[0] != 5 {
		t.Fatalf("unexpected FBZ gap fulfill req: %+v", fulfiller.lastReq)
	}

	// 2b. Candidate carrying a direct 115 share_url must STILL go through FBZ fulfiller without failing on missing local cloud115.
	directRes, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug":                "fbz-gap-direct-115",
		"title":               "Direct Share Movie",
		"media_type":          "movie",
		"tmdb_id":             603,
		"pan_type":            "115",
		"share_url":           "https://115.com/s/directfbz115",
		"unlock_points":       0,
		"unlock_points_known": true,
	})
	if err != nil || directRes["transferred"] != true || directRes["provider"] != "fbz_hdhive" || fulfiller.calls != 2 {
		t.Fatalf("FBZ gap transfer with 115 share_url failed: res=%+v err=%v calls=%d", directRes, err, fulfiller.calls)
	}

	// 3. Re-transferring the same already-recorded episode is skipped cleanly.
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug":                "fbz-gap-tv",
		"title":               "Severance S01E05",
		"media_type":          "tv",
		"tmdb_id":             95396,
		"unlock_points":       3,
		"unlock_points_known": true,
		"target_season":       1,
		"target_episodes":     []int{5},
	}); !errors.Is(err, resources.ErrTransferNotStarted) || fulfiller.calls != 2 {
		t.Fatalf("duplicate episode should be skipped: err=%v calls=%d", err, fulfiller.calls)
	}

	// 4. Insufficient points triggers cooldown.
	fulfiller.fulfillErr = resources.ErrHDHiveInsufficientPoints
	if _, err := s.TransferHDHiveGap(ctx, map[string]any{
		"slug":                "fbz-gap-paid",
		"title":               "Paid Movie",
		"media_type":          "movie",
		"tmdb_id":             603,
		"unlock_points":       5,
		"unlock_points_known": true,
	}); !errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
		t.Fatalf("expected ErrHDHiveInsufficientPoints, got %v", err)
	}
	if s.HDHiveInsufficientPointsCooldownUntil().IsZero() {
		t.Fatal("expected cooldown to activate on FBZ insufficient points")
	}

	// 5. Manual anchored transfer bypasses local cloud115 and passes TMDB anchor SubfolderName.
	fulfiller.fulfillErr = nil
	manualRes, err := s.TransferHDHiveManualAnchored(ctx, "fbz-manual-1", "黑客帝国", "1999", "", "movie", 603, true, false)
	if err != nil || manualRes["transferred"] != true || manualRes["provider"] != "hdhive" {
		t.Fatalf("FBZ manual anchored transfer failed: res=%+v err=%v", manualRes, err)
	}
	if fulfiller.lastReq.SubfolderName != "黑客帝国 (1999) {tmdbid=603}" || fulfiller.lastReq.TMDBID != 603 || fulfiller.lastReq.MediaType != "movie" {
		t.Fatalf("unexpected manual anchored fulfill req: %+v", fulfiller.lastReq)
	}
	if len(notified) != 3 || notified[0] != "fbz_hdhive" || notified[1] != "fbz_hdhive" || notified[2] != "fbz_hdhive" {
		t.Fatalf("expected 3 fbz_hdhive observer notifications, got %+v", notified)
	}

	// 6. When hdhive.dry_run=true, TransferHDHiveManualAnchored(..., dryRun=false) returns dry_run=true without calling fulfiller.
	if _, err := s.SavePluginConfig(ctx, "hdhive", map[string]any{"dry_run": true}, "test"); err != nil {
		t.Fatal(err)
	}
	callsBeforeDry := fulfiller.calls
	dryRes, err := s.TransferHDHiveManualAnchored(ctx, "fbz-manual-dry", "黑客帝国", "1999", "", "movie", 603, true, false)
	if err != nil || dryRes["dry_run"] != true || fulfiller.calls != callsBeforeDry {
		t.Fatalf("expected hdhive.dry_run=true to return dry_run=true without calling fulfiller: res=%+v err=%v calls=%d/%d", dryRes, err, fulfiller.calls, callsBeforeDry)
	}
}

type stubFBZFulfillFallbackHDHive struct {
	stubFBZFulfillerHDHive
	unlockOut *HDHiveUnlockOutcome
	unlockErr error
	unlocks   int
}

func (f *stubFBZFulfillFallbackHDHive) Unlock(_ context.Context, _ HDHiveUnlockRequest) (*HDHiveUnlockOutcome, error) {
	f.unlocks++
	if f.unlockErr != nil {
		return nil, f.unlockErr
	}
	return f.unlockOut, nil
}

type stubOffline115Drive struct {
	fakeCloud115
	lastShareURL  string
	lastShareCode string
	lastOffline   string
	shareCalls    int
	offlineCalls  int
}

func (d *stubOffline115Drive) TransferShare(_ context.Context, shareURL, passcode, targetCID string) (*Cloud115TransferResult, error) {
	d.shareCalls++
	d.lastShareURL = shareURL
	d.lastShareCode = passcode
	return &Cloud115TransferResult{Success: true, FileID: targetCID}, nil
}

func (d *stubOffline115Drive) CreateOfflineTask(_ context.Context, offlineURL, targetCID string) (map[string]any, error) {
	d.offlineCalls++
	d.lastOffline = offlineURL
	return map[string]any{"ok": true, "submitted": true, "target_cid": targetCID}, nil
}

func TestHDHiveFBZUnlockFallbackAndLinkDispatch(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	drive := &stubOffline115Drive{}
	qk := &fakeQuark{}
	fbzClient := &stubFBZFulfillFallbackHDHive{}
	fbzClient.fulfillErr = errors.New("FBZ 未找到可用于 115 的就绪存储账号")

	s := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(fbzClient),
		WithCloud115Client(drive),
		WithQuarkClient(qk),
		WithSecretKey([]byte("fixture-secret-key")),
		WithDryRun(false),
	)
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnablePlugin(ctx, "hdhive"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnablePlugin(ctx, "quark115"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePluginConfig(ctx, "hdhive", map[string]any{"account_source": "fbz", "dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "cid-root"}, "test"); err != nil {
		t.Fatal(err)
	}

	// 1. 115 share link from FBZ /unlock routes to Cloud115 share transfer (NOT offline/magnet), passing accessCode.
	fbzClient.unlockOut = &HDHiveUnlockOutcome{
		Success:    true,
		ShareURL:   "https://115cdn.com/s/swreal115",
		AccessCode: "xy99",
		Message:    "解锁成功",
	}
	res115, err := s.TransferHDHiveManualWithOptions(ctx, HDHiveManualTransferOptions{
		Slug:        "slug-fbz-115",
		Title:       "Fight Club",
		MediaType:   "movie",
		PanType:     "115",
		TMDBID:      550,
		RebuildSTRM: true,
	})
	if err != nil {
		t.Fatalf("115 unlock fallback failed: %v", err)
	}
	if res115["pan_type"] != "115" || res115["transferred"] != true || drive.shareCalls != 1 || drive.offlineCalls != 0 ||
		drive.lastShareURL != "https://115cdn.com/s/swreal115" || drive.lastShareCode != "xy99" {
		t.Fatalf("unexpected 115 fallback dispatch: res=%+v shareCalls=%d offlineCalls=%d url=%q code=%q",
			res115, drive.shareCalls, drive.offlineCalls, drive.lastShareURL, drive.lastShareCode)
	}

	// 2. Quark share link from FBZ /unlock routes to quark115 plugin.
	fbzClient.unlockOut = &HDHiveUnlockOutcome{
		Success:    true,
		ShareURL:   "https://pan.quark.cn/s/qk123456",
		AccessCode: "q888",
		Message:    "解锁成功",
	}
	resQuark, err := s.TransferHDHiveManualWithOptions(ctx, HDHiveManualTransferOptions{
		Slug:        "slug-fbz-quark",
		Title:       "Fight Club Quark",
		MediaType:   "movie",
		PanType:     "quark",
		TMDBID:      550,
		RebuildSTRM: true,
	})
	if err != nil {
		t.Fatalf("quark unlock fallback failed: %v", err)
	}
	if resQuark["pan_type"] != "quark" || resQuark["provider"] != "quark115" || qk.transferCalls.Load() == 0 {
		t.Fatalf("unexpected quark fallback dispatch: res=%+v qkCalls=%d", resQuark, qk.transferCalls.Load())
	}

	// 3. Magnet / ED2K link from FBZ /unlock routes to Cloud115 offline download.
	const mag = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
	fbzClient.unlockOut = &HDHiveUnlockOutcome{
		Success:  true,
		ShareURL: mag,
		Message:  "解锁成功",
	}
	resMag, err := s.TransferHDHiveManualWithOptions(ctx, HDHiveManualTransferOptions{
		Slug:      "slug-fbz-magnet",
		Title:     "Fight Club Magnet",
		MediaType: "movie",
		PanType:   "magnet",
		TMDBID:    550,
	})
	if err != nil {
		t.Fatalf("magnet unlock fallback failed: %v", err)
	}
	if resMag["pan_type"] != "magnet" || drive.offlineCalls != 1 || drive.lastOffline != mag {
		t.Fatalf("unexpected magnet dispatch: res=%+v offlineCalls=%d lastOffline=%q", resMag, drive.offlineCalls, drive.lastOffline)
	}

	// 4. Unsupported pan (123pan) returns clear Chinese error (never "no magnet link on this resource")
	// without invoking FBZ /unlock (0 credit burn).
	unlocksBefore123 := fbzClient.unlocks
	fbzClient.unlockOut = &HDHiveUnlockOutcome{
		Success:  true,
		ShareURL: "https://www.123pan.com/s/abc123",
		Message:  "解锁成功",
	}
	_, err123 := s.TransferHDHiveManualWithOptions(ctx, HDHiveManualTransferOptions{
		Slug:      "slug-fbz-123",
		Title:     "Fight Club 123",
		MediaType: "movie",
		PanType:   "123",
		TMDBID:    550,
	})
	if err123 == nil || strings.Contains(err123.Error(), "no magnet link") || !strings.Contains(err123.Error(), "暂不支持自动转存") {
		t.Fatalf("expected clear Chinese error for 123pan, got %v", err123)
	}
	if fbzClient.unlocks != unlocksBefore123 {
		t.Fatalf("expected 0 /unlock calls for unsupported pan_type=123, got %d -> %d", unlocksBefore123, fbzClient.unlocks)
	}

	// 4b. Unknown PanType ("") unlocks and returns an unsupported 123pan URL -> dispatchUnlockedHDHiveLink still rejects it.
	unlocksBeforeUnknown := fbzClient.unlocks
	fbzClient.unlockOut = &HDHiveUnlockOutcome{
		Success:  true,
		ShareURL: "https://www.123pan.com/s/abc123",
		Message:  "解锁成功",
	}
	_, errUnknown123 := s.TransferHDHiveManualWithOptions(ctx, HDHiveManualTransferOptions{
		Slug:      "slug-fbz-unknown-123",
		Title:     "Fight Club Unknown 123",
		MediaType: "movie",
		PanType:   "",
		TMDBID:    550,
	})
	if errUnknown123 == nil || !strings.Contains(errUnknown123.Error(), "暂不支持自动转存") {
		t.Fatalf("expected dispatchUnlockedHDHiveLink to reject 123pan URL when PanType is empty, got %v", errUnknown123)
	}
	if fbzClient.unlocks != unlocksBeforeUnknown+1 {
		t.Fatalf("expected 1 /unlock call when PanType is empty, got %d -> %d", unlocksBeforeUnknown, fbzClient.unlocks)
	}

	// 4c. PanType="quark" without configured Quark client (only cloud115 ready) must NOT invoke /unlock.
	fbzNoQuark := &stubFBZFulfillFallbackHDHive{}
	fbzNoQuark.fulfillErr = errors.New("FBZ 未找到可用于 quark 的就绪存储账号")
	sNoQuark := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(fbzNoQuark),
		WithCloud115Client(drive),
		WithSecretKey([]byte("fixture-secret-key")),
		WithDryRun(false),
	)
	_, errQuarkNoClient := sNoQuark.TransferHDHiveManualWithOptions(ctx, HDHiveManualTransferOptions{
		Slug:      "slug-fbz-quark-unconfigured",
		Title:     "Fight Club Quark Missing",
		MediaType: "movie",
		PanType:   "quark",
		TMDBID:    550,
	})
	if errQuarkNoClient == nil {
		t.Fatal("expected error when PanType=quark and quark client is unconfigured")
	}
	if fbzNoQuark.unlocks != 0 {
		t.Fatalf("expected 0 /unlock calls when PanType=quark and quark client is unconfigured, got %d", fbzNoQuark.unlocks)
	}

	// 5. HDHiveSearchRequest tolerates legacy `type` key (sent by layout.html global search).
	var sr HDHiveSearchRequest
	if err := json.Unmarshal([]byte(`{"tmdb_id":95396,"type":"tv"}`), &sr); err != nil {
		t.Fatalf("unmarshal HDHiveSearchRequest: %v", err)
	}
	if sr.TMDBID != "95396" || sr.MediaType != "tv" {
		t.Fatalf("expected tmdb_id=95396 media_type=tv, got %+v", sr)
	}
}
