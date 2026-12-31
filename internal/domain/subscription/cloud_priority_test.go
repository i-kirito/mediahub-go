package subscription

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

func TestFBZSyncFulfilledAtLifecycleAndAutoWake(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{
				ID:          "fbz-inflight-1",
				PluginID:    "community.source.hdhive",
				MediaType:   "tv",
				TMDBID:      50101,
				Title:       "FBZ InFlight Drama",
				Enabled:     true,
				TargetSeasons: []int{1},
				LastStatus:  "fulfilled",
				LastMessage: "saved S01E01",
			},
		},
	}
	svc, _, mgr := newTestService(
		t,
		WithNowFunc(func() time.Time { return now }),
		WithFBZSubscriptionsClient(fbzClient),
	)

	// 1. Simulate legacy subscription_fbz_links without fbz_fulfilled_at column and verify backfill.
	legacySub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Legacy Fulfilled Movie",
		MediaType: "movie",
		TMDBID:    50100,
		SourceTag: "fbz_subscription",
	})
	if err != nil {
		t.Fatalf("create legacy sub: %v", err)
	}
	legacySyncedAt := now.Add(-1 * time.Hour).Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`DROP TABLE subscription_fbz_links`,
		`CREATE TABLE subscription_fbz_links (
			fbz_sub_id TEXT NOT NULL,
			subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
			plugin_id TEXT NOT NULL DEFAULT '',
			fbz_enabled INTEGER NOT NULL DEFAULT 1,
			fbz_last_status TEXT NOT NULL DEFAULT '',
			fbz_last_message TEXT NOT NULL DEFAULT '',
			pending_action TEXT NOT NULL DEFAULT '',
			synced_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (fbz_sub_id, subscription_id)
		)`,
	} {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("setup legacy fbz links %q: %v", stmt, err)
		}
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO subscription_fbz_links (fbz_sub_id, subscription_id, plugin_id, fbz_enabled, fbz_last_status, fbz_last_message, synced_at)
		VALUES ('fbz-legacy-1', ?, 'community.source.hdhive', 1, 'fulfilled', 'done', ?)
	`, legacySub.ID, legacySyncedAt); err != nil {
		t.Fatalf("insert legacy fbz link: %v", err)
	}
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema backfill: %v", err)
	}
	var backfilledAt string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT fbz_fulfilled_at FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-legacy-1'`).Scan(&backfilledAt); err != nil {
		t.Fatalf("read backfilled fbz_fulfilled_at: %v", err)
	}
	if backfilledAt != legacySyncedAt {
		t.Fatalf("expected backfilled fbz_fulfilled_at=%q, got %q", legacySyncedAt, backfilledAt)
	}

	// Enable auto runner so WakeAutoContentCheck behavior is exercised.
	autoCfg, err := svc.GetAutoRunnerConfig(ctx)
	if err != nil {
		t.Fatalf("GetAutoRunnerConfig: %v", err)
	}
	autoCfg.Enabled = true
	if _, err := svc.UpdateAutoRunnerConfig(ctx, autoCfg); err != nil {
		t.Fatalf("UpdateAutoRunnerConfig: %v", err)
	}

	// Remove the legacy link from DB so remote sync only sees fbzClient.items cleanly.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `DELETE FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-legacy-1'`); err != nil {
		t.Fatal(err)
	}

	// 2. First sync with fulfilled item -> sets fbz_fulfilled_at = T0, does NOT trigger autoManualWake.
	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatalf("sync 1: %v", err)
	}
	select {
	case <-svc.autoManualWake:
		t.Fatal("fulfilled/in-flight FBZ subscription should not wake auto content check")
	default:
	}
	t0Str := now.Format(time.RFC3339Nano)
	var gotFulfilledAt string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT fbz_fulfilled_at FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-inflight-1'`).Scan(&gotFulfilledAt); err != nil {
		t.Fatal(err)
	}
	if gotFulfilledAt != t0Str {
		t.Fatalf("sync 1 expected fbz_fulfilled_at=%q, got %q", t0Str, gotFulfilledAt)
	}

	// 3. Second sync 5m later with unchanged status & message -> MUST NOT renew fbz_fulfilled_at.
	now = now.Add(5 * time.Minute)
	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatalf("sync 2: %v", err)
	}
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT fbz_fulfilled_at FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-inflight-1'`).Scan(&gotFulfilledAt); err != nil {
		t.Fatal(err)
	}
	if gotFulfilledAt != t0Str {
		t.Fatalf("unchanged sync unexpectedly renewed fbz_fulfilled_at: got %q, want %q", gotFulfilledAt, t0Str)
	}

	// 4. Third sync 10m later with changed message -> MUST renew fbz_fulfilled_at.
	now = now.Add(5 * time.Minute)
	fbzClient.mu.Lock()
	fbzClient.items[0].LastMessage = "saved S01E02"
	fbzClient.mu.Unlock()
	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatalf("sync 3: %v", err)
	}
	t10Str := now.Format(time.RFC3339Nano)
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT fbz_fulfilled_at FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-inflight-1'`).Scan(&gotFulfilledAt); err != nil {
		t.Fatal(err)
	}
	if gotFulfilledAt != t10Str {
		t.Fatalf("changed message sync should renew fbz_fulfilled_at: got %q, want %q", gotFulfilledAt, t10Str)
	}

	// 5. Fourth sync 15m later leaving in-flight status -> MUST clear fbz_fulfilled_at.
	now = now.Add(5 * time.Minute)
	fbzClient.mu.Lock()
	fbzClient.items[0].LastStatus = "monitoring"
	fbzClient.items[0].LastMessage = "waiting next episode"
	fbzClient.mu.Unlock()
	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatalf("sync 4: %v", err)
	}
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT fbz_fulfilled_at FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-inflight-1'`).Scan(&gotFulfilledAt); err != nil {
		t.Fatal(err)
	}
	if gotFulfilledAt != "" {
		t.Fatalf("leaving in-flight status should clear fbz_fulfilled_at, got %q", gotFulfilledAt)
	}

	// 6. New non-in-flight FBZ subscription -> MUST trigger WakeAutoContentCheck and prioritize after request.
	manualSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Manual Priority Baseline",
		MediaType: "movie",
		TMDBID:    50199,
		SourceTag: "manual",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.BridgeRequestSubscriptions(ctx, []RequestSubscription{{
		ExternalRef: "portal:prio-1",
		Title:       "Request Priority",
		MediaType:   "movie",
		TMDBID:      50198,
	}}); err != nil {
		t.Fatal(err)
	}
	fbzClient.mu.Lock()
	fbzClient.items = append(fbzClient.items, FBZSubscriptionItem{
		ID:          "fbz-fresh-2",
		PluginID:    "community.source.hdhive",
		MediaType:   "movie",
		TMDBID:      50102,
		Title:       "FBZ Fresh Movie",
		Enabled:     true,
		LastStatus:  "pending",
		LastMessage: "queued",
	})
	fbzClient.mu.Unlock()

	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatalf("sync 5: %v", err)
	}
	select {
	case <-svc.autoManualWake:
		// expected
	default:
		t.Fatal("expected WakeAutoContentCheck signal for newly synced non-in-flight FBZ subscription")
	}

	// Verify activeContentIDs puts request first, then unchecked fbz_subscription before manual.
	ids, err := svc.activeContentIDs(ctx, true, false, 0)
	if err != nil {
		t.Fatalf("activeContentIDs: %v", err)
	}
	reqSub, err := svc.store.FindDuplicateContent(ctx, "movie", 50198, 0, "Request Priority", 0, 0)
	if err != nil || reqSub == nil {
		t.Fatalf("find request sub: %+v err=%v", reqSub, err)
	}
	fbzFresh, err := svc.store.FindDuplicateContent(ctx, "movie", 50102, 0, "FBZ Fresh Movie", 0, 0)
	if err != nil || fbzFresh == nil {
		t.Fatalf("find fbz fresh sub: %+v err=%v", fbzFresh, err)
	}
	idxReq := slices.Index(ids, reqSub.ID)
	idxFBZ := slices.Index(ids, fbzFresh.ID)
	idxManual := slices.Index(ids, manualSub.ID)
	if idxReq < 0 || idxFBZ < 0 || idxManual < 0 || !(idxReq < idxFBZ && idxFBZ < idxManual) {
		t.Fatalf("unexpected activeContentIDs priority order: ids=%v (req=%d fbz=%d manual=%d)", ids, reqSub.ID, fbzFresh.ID, manualSub.ID)
	}
}

func TestRunContentOnceSkipsFBZFulfilledInFlight(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 2, 12, 0, 0, 0, time.UTC)
	svc, _, mgr := newTestService(t, WithNowFunc(func() time.Time { return now }))

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "InFlight FBZ Movie",
		MediaType: "movie",
		TMDBID:    60101,
		SourceTag: "fbz_subscription",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO subscription_fbz_links
			(fbz_sub_id, subscription_id, plugin_id, fbz_enabled, fbz_last_status, fbz_last_message, fbz_fulfilled_at, synced_at)
		VALUES ('fbz-skip-1', ?, 'community.source.hdhive', 1, 'fulfilled', '转存成功', ?, ?)
	`, sub.ID, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	svc.autoHandlers = AutoRunnerHandlers{
		MovieInLibrary: func(context.Context, int64) (bool, error) { return false, nil },
	}
	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(context.Context, resources.Query) resources.Result {
			t.Fatal("runContentOnce must skip cloud search when FBZ is fulfilled in-flight")
			return resources.Result{}
		},
		Transfer: func(context.Context, TransferRequest) (*TransferOutcome, error) {
			t.Fatal("runContentOnce must skip cloud transfer when FBZ is fulfilled in-flight")
			return nil, nil
		},
	})

	cfg, err := svc.GetAutoRunnerConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.runContentOnce(ctx, sub.ID, cfg); err != nil {
		t.Fatalf("runContentOnce: %v", err)
	}

	got, err := svc.GetContent(ctx, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastCheckedAt == "" || got.NextCheckAt == "" {
		t.Fatalf("expected cooldown timestamps recorded, got %+v", got)
	}
	if !strings.Contains(got.LastError, "FBZ") {
		t.Fatalf("expected FBZ in-flight skip reason in last_error, got %q", got.LastError)
	}
}

func TestSearchContentRecordsCloudTransferAndCompleteSubscriptionClearsIt(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 3, 8, 0, 0, 0, time.UTC)
	svc, _, _ := newTestService(t, WithNowFunc(func() time.Time { return now }))

	movieSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Cloud Reservation Movie",
		MediaType: "movie",
		TMDBID:    70101,
	})
	if err != nil {
		t.Fatal(err)
	}
	tvSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Cloud Reservation Show",
		MediaType: "tv",
		TMDBID:    70102,
		Season:    1,
	})
	if err != nil {
		t.Fatal(err)
	}

	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(_ context.Context, q resources.Query) resources.Result {
			if q.MediaType == "tv" {
				return resources.Result{
					AttemptedProviders: []string{"hdhive"},
					Items: []map[string]any{{
						"provider":         "hdhive",
						"slug":             "tv-s01e01",
						"title":            "Cloud.Reservation.Show.S01E01.2160p.WEB-DL.HEVC.中字",
						"check_115_status": "valid",
					}},
				}
			}
			return resources.Result{
				AttemptedProviders: []string{"hdhive"},
				Items: []map[string]any{{
					"provider":         "hdhive",
					"slug":             "movie-4k",
					"title":            "Cloud.Reservation.Movie.2026.2160p.BluRay.HEVC",
					"check_115_status": "valid",
				}},
			}
		},
		Transfer: func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
			return &TransferOutcome{
				Triggered:  true,
				Success:    true,
				DryRun:     req.DryRun,
				Provider:   req.Candidate.Provider,
				Candidate:  req.Candidate.Title,
				TargetPath: req.TargetPath,
			}, nil
		},
	})

	// 1. Movie real transfer -> writes reservation; completeSubscription clears it.
	res, err := svc.SearchContent(ctx, movieSub.ID, SearchContentRequest{AutoTransfer: true})
	if err != nil || res.Transfer == nil || !res.Transfer.Success {
		t.Fatalf("movie SearchContent failed: %+v err=%v", res, err)
	}
	if blocked, reason := svc.CheckCloudFulfilledOrInFlight(ctx, *movieSub, 0, 0, 0); !blocked || !strings.Contains(reason, "hdhive") {
		t.Fatalf("expected movie cloud reservation active, got blocked=%v reason=%q", blocked, reason)
	}
	if err := svc.completeSubscription(ctx, movieSub.ID); err != nil {
		t.Fatalf("completeSubscription: %v", err)
	}
	if blocked, reason := svc.CheckCloudFulfilledOrInFlight(ctx, *movieSub, 0, 0, 0); blocked {
		t.Fatalf("expected movie cloud reservation cleared on completeSubscription, still blocked: %q", reason)
	}

	// 2. TV S01E01 real transfer -> blocks S01E01 only, NOT S01E02 and NOT full-season pack.
	tvRes, err := svc.SearchContent(ctx, tvSub.ID, SearchContentRequest{AutoTransfer: true})
	if err != nil || tvRes.Transfer == nil || !tvRes.Transfer.Success {
		t.Fatalf("tv SearchContent failed: %+v err=%v", tvRes, err)
	}
	if blocked, _ := svc.CheckCloudFulfilledOrInFlight(ctx, *tvSub, 1, 1, 1); !blocked {
		t.Fatal("expected TV S01E01 reservation to block S01E01")
	}
	if blocked, reason := svc.CheckCloudFulfilledOrInFlight(ctx, *tvSub, 1, 2, 2); blocked {
		t.Fatalf("S01E01 reservation must NOT block S01E02, got reason=%q", reason)
	}
	if blocked, reason := svc.CheckCloudFulfilledOrInFlight(ctx, *tvSub, 1, 0, 0); blocked {
		t.Fatalf("S01E01 reservation must NOT block full-season pack, got reason=%q", reason)
	}
}

func TestTryCloudPriorityForPTConcurrentRaceAndMissCacheCap(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 4, 10, 0, 0, 0, time.UTC)
	svc, _, _ := newTestService(t, WithNowFunc(func() time.Time { return now }))

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Concurrent Cloud Priority Show",
		MediaType: "tv",
		TMDBID:    70201,
		Season:    1,
	})
	if err != nil {
		t.Fatal(err)
	}

	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(context.Context, resources.Query) resources.Result {
			return resources.Result{AttemptedProviders: []string{"hdhive"}}
		},
		Transfer: func(context.Context, TransferRequest) (*TransferOutcome, error) {
			return nil, nil
		},
	})

	// Populate > 512 negative cache entries concurrently to verify bounded cap & race safety.
	var wg sync.WaitGroup
	for i := 1; i <= 16; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				key := fmt.Sprintf("synthetic:%d:%d", worker, j)
				svc.putPTCloudMiss(key, now.Add(time.Duration(worker*40+j)*time.Millisecond))
				_ = svc.isPTCloudMissCached(key, now)
			}
			_, _, _ = svc.TryCloudPriorityForPT(ctx, *sub, 1, worker, worker)
			_, _ = svc.CheckCloudFulfilledOrInFlight(ctx, *sub, 1, worker, worker)
		}(i)
	}
	wg.Wait()

	svc.ptCloudMissMu.Lock()
	size := len(svc.ptCloudMissCache)
	svc.ptCloudMissMu.Unlock()
	if size > ptCloudMissCacheMaxEntries {
		t.Fatalf("ptCloudMissCache exceeded max cap %d: got %d", ptCloudMissCacheMaxEntries, size)
	}
}
