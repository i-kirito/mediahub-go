package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

func makeRange(start, end int) []int {
	out := make([]int, 0, end-start+1)
	for ep := start; ep <= end; ep++ {
		out = append(out, ep)
	}
	return out
}

func TestInspectSubscriptionFullEpisodesTransitionsToWashPendingWithoutEnded(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)

	// Multi-season returning series (e.g. 心诉 tmdb=279405 S01 30/30) with Ended=false.
	fullSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "心诉",
		MediaType: "tv",
		TMDBID:    279405,
		Season:    1,
		SourceTag: "mp_import",
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Undetermined episode count (total == 0) MUST NOT falsely transition even if present has episodes.
	unknownTotalSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "未定集数长青剧",
		MediaType: "tv",
		TMDBID:    279406,
		Season:    1,
		SourceTag: "manual",
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Partial episodes (1..29 of 30) MUST remain active.
	partialSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "追更进行中剧集",
		MediaType: "tv",
		TMDBID:    279407,
		Season:    1,
		SourceTag: "manual",
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Fallback to sub.TotalEpisodes when inv.Total == 0.
	fallbackTotal := FlexInt(12)
	fallbackSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:         "回退总集数剧集",
		MediaType:     "tv",
		TMDBID:        279408,
		Season:        1,
		TotalEpisodes: &fallbackTotal,
		SourceTag:     "popular",
		Status:        StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}

	svc.autoHandlers.SeasonInventory = func(_ context.Context, tmdbID int64, _ int) (SeasonInventory, error) {
		switch tmdbID {
		case 279405:
			return SeasonInventory{
				Present: makeRange(1, 30),
				Aired:   makeRange(1, 28), // e.g. express/advance episodes already in library before official finale date
				Total:   30,
				Ended:   false,
			}, nil
		case 279406:
			return SeasonInventory{
				Present: makeRange(1, 10),
				Aired:   makeRange(1, 10),
				Total:   0,
				Ended:   false,
			}, nil
		case 279407:
			return SeasonInventory{
				Present: makeRange(1, 29),
				Aired:   makeRange(1, 29),
				Total:   30,
				Ended:   false,
			}, nil
		case 279408:
			return SeasonInventory{
				Present: makeRange(1, 12),
				Aired:   makeRange(1, 12),
				Total:   0,
				Ended:   false,
			}, nil
		default:
			return SeasonInventory{}, nil
		}
	}

	if err := svc.ReconcileSubscriptionsWithLibrary(ctx); err != nil {
		t.Fatalf("ReconcileSubscriptionsWithLibrary: %v", err)
	}

	gotFull, err := svc.GetContent(ctx, fullSub.ID)
	if err != nil || gotFull.Status != StatusWashPending || gotFull.Enabled || gotFull.TotalEpisodes != 30 || len(gotFull.DownloadedEpisodes) != 30 {
		t.Fatalf("full episode returning series should transition to wash_pending: %+v err=%v", gotFull, err)
	}
	gotUnknown, err := svc.GetContent(ctx, unknownTotalSub.ID)
	if err != nil || gotUnknown.Status != StatusActive || !gotUnknown.Enabled {
		t.Fatalf("total==0 TV should NOT falsely transition to wash_pending: %+v err=%v", gotUnknown, err)
	}
	gotPartial, err := svc.GetContent(ctx, partialSub.ID)
	if err != nil || gotPartial.Status != StatusActive || !gotPartial.Enabled {
		t.Fatalf("partial TV should remain active: %+v err=%v", gotPartial, err)
	}
	gotFallback, err := svc.GetContent(ctx, fallbackSub.ID)
	if err != nil || gotFallback.Status != StatusWashPending || gotFallback.Enabled {
		t.Fatalf("fallback sub.TotalEpisodes full TV should transition to wash_pending: %+v err=%v", gotFallback, err)
	}
}

func TestEnsureSchemaMigratesCompleteActiveTVIdempotently(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	svc, _, mgr := newTestService(t, WithNowFunc(func() time.Time { return now }))
	writer := mgr.MediaHub.Writer

	full30, _ := json.Marshal(makeRange(1, 30))
	start5To10, _ := json.Marshal(makeRange(5, 10))
	partial29, _ := json.Marshal(makeRange(1, 29))

	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{
			`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, start_episode, total_episodes, downloaded_episodes_json, source_tag, enabled, status, next_check_at, last_error, updated_at)
			 VALUES (343, '心诉', 'tv', 279405, 1, 1, 30, ?, 'mp_import', 1, 'active', '2026-05-02T00:00:00Z', 'stale error', '2026-04-01T00:00:00Z')`,
			[]any{string(full30)},
		},
		{
			`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, start_episode, total_episodes, downloaded_episodes_json, source_tag, enabled, status, updated_at)
			 VALUES (344, '中途起订满集', 'tv', 279409, 1, 5, 10, ?, 'manual', 1, 'active', '2026-04-01T00:00:00Z')`,
			[]any{string(start5To10)},
		},
		{
			`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, start_episode, total_episodes, downloaded_episodes_json, source_tag, enabled, status, updated_at)
			 VALUES (345, '手动暂停满集', 'tv', 279410, 1, 1, 30, ?, 'manual', 0, 'paused', '2026-04-01T00:00:00Z')`,
			[]any{string(full30)},
		},
		{
			`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, start_episode, total_episodes, downloaded_episodes_json, source_tag, enabled, status, updated_at)
			 VALUES (346, '已完成满集', 'tv', 279411, 1, 1, 30, ?, 'manual', 0, 'completed', '2026-04-01T00:00:00Z')`,
			[]any{string(full30)},
		},
		{
			`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, start_episode, total_episodes, downloaded_episodes_json, source_tag, enabled, status, updated_at)
			 VALUES (347, '总集数为0', 'tv', 279412, 1, 1, 0, ?, 'manual', 1, 'active', '2026-04-01T00:00:00Z')`,
			[]any{string(full30)},
		},
		{
			`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, start_episode, total_episodes, downloaded_episodes_json, source_tag, enabled, status, updated_at)
			 VALUES (348, '未满集活跃', 'tv', 279413, 1, 1, 30, ?, 'manual', 1, 'active', '2026-04-01T00:00:00Z')`,
			[]any{string(partial29)},
		},
	} {
		if _, err := writer.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed row: %v", err)
		}
	}

	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("first EnsureSchema: %v", err)
	}
	firstMigratedUpdatedAt := now.Format(time.RFC3339Nano)

	// Advance clock and re-run EnsureSchema to verify strict idempotency.
	now = now.Add(time.Hour)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}

	check := func(id int64, wantStatus string, wantEnabled bool) *ContentSubscription {
		t.Helper()
		row, err := svc.GetContent(ctx, id)
		if err != nil {
			t.Fatalf("GetContent(%d): %v", id, err)
		}
		if row.Status != wantStatus || row.Enabled != wantEnabled {
			t.Fatalf("id=%d got status=%s enabled=%v, want status=%s enabled=%v", id, row.Status, row.Enabled, wantStatus, wantEnabled)
		}
		return row
	}

	row343 := check(343, StatusWashPending, false)
	if row343.NextCheckAt != "" || row343.LastError != "" || row343.UpdatedAt != firstMigratedUpdatedAt {
		t.Fatalf("id=343 migration fields unexpected: next=%q err=%q updated=%q", row343.NextCheckAt, row343.LastError, row343.UpdatedAt)
	}
	check(344, StatusWashPending, false)
	row345 := check(345, StatusPaused, false)
	if row345.UpdatedAt != "2026-04-01T00:00:00Z" {
		t.Fatalf("paused row #345 was touched: %+v", row345)
	}
	row346 := check(346, StatusCompleted, false)
	if row346.UpdatedAt != "2026-04-01T00:00:00Z" {
		t.Fatalf("completed row #346 was touched: %+v", row346)
	}
	check(347, StatusActive, true)
	check(348, StatusActive, true)
}

func TestUpdateContentAndMPImportConvergeCompleteTVToWashPending(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)

	total := FlexInt(4)
	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:              "更新收敛测试剧",
		MediaType:          "tv",
		TMDBID:             88101,
		Season:             1,
		TotalEpisodes:      &total,
		DownloadedEpisodes: []int{1, 2, 3},
		Status:             StatusActive,
	})
	if err != nil || sub.Status != StatusActive {
		t.Fatalf("partial create should stay active: %+v err=%v", sub, err)
	}

	// Updating downloaded_episodes to complete set while status=active converges to wash_pending.
	updated, err := svc.UpdateContent(ctx, sub.ID, ContentUpsertRequest{
		Title:              sub.Title,
		MediaType:          "tv",
		TMDBID:             88101,
		Season:             1,
		TotalEpisodes:      &total,
		DownloadedEpisodes: []int{1, 2, 3, 4},
		Status:             StatusActive,
	})
	if err != nil || updated.Status != StatusWashPending || updated.Enabled {
		t.Fatalf("complete TV update should converge to wash_pending: %+v err=%v", updated, err)
	}

	// Explicit completed override MUST be respected (not overwritten back to wash_pending).
	completed, err := svc.UpdateContent(ctx, sub.ID, ContentUpsertRequest{
		Title:     sub.Title,
		MediaType: "tv",
		TMDBID:    88101,
		Season:    1,
		Status:    StatusCompleted,
	})
	if err != nil || completed.Status != StatusCompleted || completed.Enabled {
		t.Fatalf("explicit completed status must be respected: %+v err=%v", completed, err)
	}

	// ExecuteMPImport with complete downloaded episodes converges active item to wash_pending.
	mpRes, err := svc.ExecuteMPImport(ctx, MPImportExecuteRequest{
		Items: []MPPreviewItem{
			{
				Title:              "MP导入满集剧",
				MediaType:          "tv",
				TMDBID:             88102,
				Season:             1,
				StartEpisode:       1,
				TotalEpisodes:      3,
				DownloadedEpisodes: []int{1, 2, 3},
				MPState:            "R",
			},
		},
	})
	if err != nil || mpRes.Added != 1 {
		t.Fatalf("ExecuteMPImport: %+v err=%v", mpRes, err)
	}
	imported, err := svc.GetContent(ctx, mpRes.Items[0].SubscriptionID)
	if err != nil || imported.Status != StatusWashPending || imported.Enabled {
		t.Fatalf("MP import full-episode TV should converge to wash_pending: %+v err=%v", imported, err)
	}
}

func TestScheduledContentCheckReconcilesNonRequestCompleteWhenAutoSwitchOff(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)

	mpSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "心诉",
		MediaType: "tv",
		TMDBID:    279405,
		Season:    1,
		SourceTag: "mp_import",
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	manualIncomplete, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "未满集手动剧",
		MediaType: "tv",
		TMDBID:    279499,
		Season:    1,
		SourceTag: "manual",
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}

	var searched []int
	svc.autoHandlers.SeasonInventory = func(_ context.Context, tmdbID int64, _ int) (SeasonInventory, error) {
		if tmdbID == 279405 {
			return SeasonInventory{Present: makeRange(1, 30), Aired: makeRange(1, 30), Total: 30, Ended: false}, nil
		}
		return SeasonInventory{Present: []int{1}, Aired: []int{1, 2}, Total: 10, Ended: false}, nil
	}
	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(_ context.Context, q resources.Query) resources.Result {
			searched = append(searched, q.TMDBID)
			return resources.Result{}
		},
	})

	cfg, err := svc.GetAutoRunnerConfig(ctx)
	if err != nil || cfg.Enabled {
		t.Fatalf("expected auto_config.enabled=false by default: %+v err=%v", cfg, err)
	}

	svc.runScheduledContentCheck(ctx, cfg)

	gotMP, err := svc.GetContent(ctx, mpSub.ID)
	if err != nil || gotMP.Status != StatusWashPending || gotMP.Enabled {
		t.Fatalf("non-request full TV must reconcile to wash_pending even with auto_config.enabled=false: %+v err=%v", gotMP, err)
	}
	gotManual, err := svc.GetContent(ctx, manualIncomplete.ID)
	if err != nil || gotManual.Status != StatusActive {
		t.Fatalf("incomplete manual TV should remain active: %+v err=%v", gotManual, err)
	}
	if len(searched) != 0 {
		t.Fatalf("auto_config.enabled=false must NOT trigger 115 search for non-request subs, searched=%v", searched)
	}
}

func TestWashConfigHTTPRoundtripAndValidation(t *testing.T) {
	_, r, _ := newTestService(t)

	// 1. Default GET
	getRec := doSubReq(t, r, http.MethodGet, "/api/subscription-center/wash/config", nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET wash/config = %d: %s", getRec.Code, getRec.Body.String())
	}
	var env struct {
		Data WashConfig `json:"data"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal GET wash/config: %v", err)
	}
	if env.Data.Enabled || env.Data.Source != WashSourceCloudFirst || env.Data.TargetQuality != WashQuality4K ||
		env.Data.IntervalMinutes != 180 || env.Data.MaxPerRun != 10 {
		t.Fatalf("unexpected default wash config: %+v", env.Data)
	}

	// 2. Valid PUT
	putRec := doSubReq(t, r, http.MethodPut, "/api/subscription-center/wash/config", map[string]any{
		"enabled":          true,
		"source":           "pt_first",
		"target_quality":   "4k_remux",
		"interval_minutes": 60,
		"max_per_run":      25,
	})
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT wash/config = %d: %s", putRec.Code, putRec.Body.String())
	}
	getRec2 := doSubReq(t, r, http.MethodGet, "/api/subscription-center/wash/config", nil)
	if err := json.Unmarshal(getRec2.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if !env.Data.Enabled || env.Data.Source != WashSourcePTFirst || env.Data.TargetQuality != WashQuality4KRemux ||
		env.Data.IntervalMinutes != 60 || env.Data.MaxPerRun != 25 || env.Data.UpdatedAt == "" {
		t.Fatalf("persisted wash config mismatch: %+v", env.Data)
	}

	// 3. Invalid enum / out-of-range payloads MUST return 400
	badCases := []struct {
		name string
		body map[string]any
	}{
		{"bad source", map[string]any{"source": "ed2k_only"}},
		{"empty source", map[string]any{"source": ""}},
		{"bad target_quality", map[string]any{"target_quality": "8k_ultra"}},
		{"interval too low", map[string]any{"interval_minutes": 14}},
		{"interval too high", map[string]any{"interval_minutes": 10081}},
		{"max_per_run zero", map[string]any{"max_per_run": 0}},
		{"max_per_run too high", map[string]any{"max_per_run": 101}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doSubReq(t, r, http.MethodPut, "/api/subscription-center/wash/config", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s: got %d want 400, body=%s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestWashEngineFourModesAntiDowngradeSatisfiedAndDryRun(t *testing.T) {
	ctx := context.Background()

	t.Run("four source modes dispatch order and fallback", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			source      string
			cloudHas4K  bool
			ptHas4K     bool
			wantOrder   []string
			wantAction  string
			wantChannel string
			wantProv    string
		}{
			{"cloud only hits cloud", WashSourceCloud, true, true, []string{"cloud"}, WashActionWashed, WashSourceCloud, "hdhive"},
			{"cloud only misses does not call pt", WashSourceCloud, false, true, []string{"cloud"}, WashActionNoMatch, "", ""},
			{"pt only hits pt", WashSourcePT, true, true, []string{"pt"}, WashActionWashed, WashSourcePT, "PT-Alpha"},
			{"pt only misses does not call cloud", WashSourcePT, true, false, []string{"pt"}, WashActionNoMatch, "", ""},
			{"cloud_first short-circuits on cloud hit", WashSourceCloudFirst, true, true, []string{"cloud"}, WashActionWashed, WashSourceCloud, "hdhive"},
			{"cloud_first falls back to pt", WashSourceCloudFirst, false, true, []string{"cloud", "pt"}, WashActionWashed, WashSourcePT, "PT-Alpha"},
			{"pt_first short-circuits on pt hit", WashSourcePTFirst, true, true, []string{"pt"}, WashActionWashed, WashSourcePT, "PT-Alpha"},
			{"pt_first falls back to cloud", WashSourcePTFirst, true, false, []string{"pt", "cloud"}, WashActionWashed, WashSourceCloud, "hdhive"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, _, _ := newTestService(t)
				sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
					Title: "测试电影", MediaType: "movie", TMDBID: 77001, Year: 2025, Status: StatusWashPending,
				})
				if err != nil {
					t.Fatal(err)
				}
				var calls []string
				svc.autoHandlers = AutoRunnerHandlers{
					MovieQuality: func(context.Context, int64) (LibraryQuality, error) {
						return LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080}, nil
					},
					WashPTSearch: func(_ context.Context, _ ContentSubscription, minH, maxH int, _ *SeasonInventory, tq string, dry bool) (WashChannelOutcome, error) {
						calls = append(calls, "pt")
						if minH != 1080 || maxH != 1080 || tq != WashQuality4K || dry {
							t.Fatalf("unexpected PT args: minH=%d maxH=%d tq=%s dry=%v", minH, maxH, tq, dry)
						}
						if !tc.ptHas4K {
							return WashChannelOutcome{Matched: false, Message: "PT 无候选"}, nil
						}
						return WashChannelOutcome{Matched: true, Washed: true, Provider: "PT-Alpha", CandidateTitle: "测试电影 2160p WEB-DL"}, nil
					},
				}
				svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
					Search: func(_ context.Context, _ resources.Query) resources.Result {
						calls = append(calls, "cloud")
						items := []map[string]any{
							{"provider": "hdhive", "slug": "low-1080", "title": "测试电影 2025 1080p WEB-DL"},
						}
						if tc.cloudHas4K {
							items = append(items, map[string]any{
								"provider": "hdhive", "slug": "hi-4k", "title": "测试电影 2025 2160p HDR HEVC", "check_115_status": "valid",
							})
						}
						return resources.Result{AttemptedProviders: []string{"hdhive"}, Items: items}
					},
					Transfer: func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
						if req.Candidate.Slug != "hi-4k" {
							t.Fatalf("anti-downgrade violated: transferred %+v", req.Candidate)
						}
						return &TransferOutcome{Success: true, Provider: "hdhive", Candidate: req.Candidate.Title}, nil
					},
				})

				res, err := svc.RunWash(ctx, WashRunRequest{
					SubscriptionID: sub.ID,
					SourceOverride: tc.source,
				})
				if err != nil {
					t.Fatalf("RunWash: %v", err)
				}
				if !slices.Equal(calls, tc.wantOrder) {
					t.Fatalf("channel order = %v want %v", calls, tc.wantOrder)
				}
				if len(res.Items) != 1 || res.Items[0].Action != tc.wantAction || res.Items[0].Source != tc.wantChannel || res.Items[0].Provider != tc.wantProv {
					t.Fatalf("unexpected wash item result: %+v", res.Items)
				}
			})
		}
	})

	t.Run("already_satisfied transitions 4k to completed but not 4k_remux", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		subMovie, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "已4K电影", MediaType: "movie", TMDBID: 77010, Year: 2025, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		total2 := FlexInt(2)
		subTV, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "已4K剧集", MediaType: "tv", TMDBID: 77011, Season: 1, TotalEpisodes: &total2, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(context.Context, int64) (LibraryQuality, error) {
				return LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160}, nil
			},
			SeasonInventory: func(context.Context, int64, int) (SeasonInventory, error) {
				return SeasonInventory{Present: []int{1, 2}, Heights: map[int]int{1: 2160, 2: 2160}, Total: 2}, nil
			},
		}

		// With target_quality=4k_remux, height=2160 alone MUST NOT auto-mark completed.
		if _, err := svc.UpdateWashConfig(ctx, WashConfig{
			Enabled: false, Source: WashSourceCloud, TargetQuality: WashQuality4KRemux, IntervalMinutes: 180, MaxPerRun: 10,
		}); err != nil {
			t.Fatal(err)
		}
		resRemux, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: subMovie.ID})
		if err != nil || resRemux.Items[0].Action == WashActionAlreadySatisfied {
			t.Fatalf("4k_remux must not auto-satisfy from height alone: %+v err=%v", resRemux, err)
		}
		stillPending, _ := svc.GetContent(ctx, subMovie.ID)
		if stillPending.Status != StatusWashPending {
			t.Fatalf("expected still wash_pending under 4k_remux, got %s", stillPending.Status)
		}

		// Switch target_quality to 4k -> both movie & TV become completed with already_satisfied.
		if _, err := svc.UpdateWashConfig(ctx, WashConfig{
			Enabled: false, Source: WashSourceCloud, TargetQuality: WashQuality4K, IntervalMinutes: 180, MaxPerRun: 10,
		}); err != nil {
			t.Fatal(err)
		}
		res4K, err := svc.RunWash(ctx, WashRunRequest{})
		if err != nil || res4K.SatisfiedCount != 2 {
			t.Fatalf("expected 2 already_satisfied, got %+v err=%v", res4K, err)
		}
		gotMovie, _ := svc.GetContent(ctx, subMovie.ID)
		gotTV, _ := svc.GetContent(ctx, subTV.ID)
		if gotMovie.Status != StatusCompleted || gotMovie.Enabled || gotTV.Status != StatusCompleted || gotTV.Enabled {
			t.Fatalf("already_satisfied items must transition to completed: movie=%+v tv=%+v", gotMovie, gotTV)
		}
	})

	t.Run("dry_run has zero side effects and anti-downgrade blocks same/lower quality", func(t *testing.T) {
		svc, r, _ := newTestService(t)
		sub4K, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "预演4K达标", MediaType: "movie", TMDBID: 77020, Year: 2025, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		sub1080, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "预演1080待升4K", MediaType: "movie", TMDBID: 77021, Year: 2025, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		subActive, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "追更中不可洗版", MediaType: "movie", TMDBID: 77022, Year: 2025, Status: StatusActive,
		})
		if err != nil {
			t.Fatal(err)
		}

		transferred := false
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(_ context.Context, tmdbID int64) (LibraryQuality, error) {
				if tmdbID == 77020 {
					return LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160}, nil
				}
				return LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080}, nil
			},
		}
		svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
			Search: func(_ context.Context, _ resources.Query) resources.Result {
				return resources.Result{
					AttemptedProviders: []string{"hdhive"},
					Items: []map[string]any{
						{"provider": "hdhive", "slug": "same-1080", "title": "预演1080待升4K 1080p BluRay"},
						{"provider": "hdhive", "slug": "up-4k", "title": "预演1080待升4K 2160p HDR HEVC", "check_115_status": "valid"},
					},
				}
			},
			Transfer: func(context.Context, TransferRequest) (*TransferOutcome, error) {
				transferred = true
				return &TransferOutcome{Success: true}, nil
			},
		})

		dryRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/wash/run", map[string]any{
			"dry_run":         true,
			"source_override": "cloud",
		})
		if dryRec.Code != http.StatusOK {
			t.Fatalf("dry_run wash = %d: %s", dryRec.Code, dryRec.Body.String())
		}
		var runEnv struct {
			Data WashRunResult `json:"data"`
		}
		if err := json.Unmarshal(dryRec.Body.Bytes(), &runEnv); err != nil {
			t.Fatal(err)
		}
		if !runEnv.Data.DryRun || runEnv.Data.SatisfiedCount != 1 || runEnv.Data.WouldWashCount != 1 || runEnv.Data.WashedCount != 0 {
			t.Fatalf("unexpected dry_run summary: %+v", runEnv.Data)
		}
		if transferred {
			t.Fatal("dry_run must NEVER trigger transfer")
		}
		// Verify zero DB mutations on both wash_pending rows.
		after4K, _ := svc.GetContent(ctx, sub4K.ID)
		after1080, _ := svc.GetContent(ctx, sub1080.ID)
		if after4K.Status != StatusWashPending || after4K.LastCheckedAt != "" || after1080.LastCheckedAt != "" || after1080.MatchCount != 0 {
			t.Fatalf("dry_run mutated DB state: sub4K=%+v sub1080=%+v", after4K, after1080)
		}

		// Non-existent subscription_id -> 404
		notFoundRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/wash/run", map[string]any{
			"subscription_id": 999999,
		})
		if notFoundRec.Code != http.StatusNotFound {
			t.Fatalf("missing subscription_id got %d want 404", notFoundRec.Code)
		}
		// Non-wash_pending subscription_id -> 400
		notWashRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/wash/run", map[string]any{
			"subscription_id": subActive.ID,
		})
		if notWashRec.Code != http.StatusBadRequest {
			t.Fatalf("non-wash_pending subscription_id got %d want 400: %s", notWashRec.Code, notWashRec.Body.String())
		}
		// Invalid source_override -> 400
		badOverrideRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/wash/run", map[string]any{
			"source_override": "invalid_src",
		})
		if badOverrideRec.Code != http.StatusBadRequest {
			t.Fatalf("invalid source_override got %d want 400", badOverrideRec.Code)
		}

		// Verify WashCandidateQualifies anti-downgrade matrix
		if WashCandidateQualifies("Film 1080p BluRay", 1080, WashQuality4K) {
			t.Fatal("1080p candidate must not satisfy 4k target")
		}
		if WashCandidateQualifies("Film 1080p REMUX", 2160, WashQuality1080pRemux) {
			t.Fatal("1080p REMUX must not downgrade a 2160p library item")
		}
		if !WashCandidateQualifies("Film 1080p REMUX", 1080, WashQuality1080pRemux) {
			t.Fatal("1080p REMUX should qualify over 1080p library for 1080p_remux target")
		}
		if WashCandidateQualifies("Film 1080p WEB-DL", 1080, WashQualityAnyHigher) {
			t.Fatal("same-height 1080p must not qualify for any_higher")
		}
		if !WashCandidateQualifies("Film 2160p WEB-DL", 1080, WashQualityAnyHigher) {
			t.Fatal("2160p should qualify over 1080p for any_higher")
		}
		_ = strconv.FormatInt(subActive.ID, 10)
	})
}

func TestWashFailClosedQualityProbeErrorAndUnknownHeight(t *testing.T) {
	ctx := context.Background()

	// WashCandidateQualifies / WashCandidateQualifiesWithMax must fail closed when currentHeight <= 0.
	for _, tq := range []string{WashQuality4K, WashQuality4KRemux, WashQuality1080pRemux, WashQualityAnyHigher} {
		if WashCandidateQualifies("Film 2025 2160p REMUX", 0, tq) {
			t.Fatalf("expected WashCandidateQualifies(..., 0, %q) to return false", tq)
		}
		if WashCandidateQualifiesWithMax("Film 2025 2160p REMUX", 0, 0, tq) {
			t.Fatalf("expected WashCandidateQualifiesWithMax(..., 0, 0, %q) to return false", tq)
		}
	}

	t.Run("MovieQuality error fails closed without invoking search or transfer", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "探测报错电影", MediaType: "movie", TMDBID: 78001, Year: 2025, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		searchCalled := false
		transferCalled := false
		ptCalled := false
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(context.Context, int64) (LibraryQuality, error) {
				return LibraryQuality{}, errors.New("emby timeout")
			},
			WashPTSearch: func(context.Context, ContentSubscription, int, int, *SeasonInventory, string, bool) (WashChannelOutcome, error) {
				ptCalled = true
				return WashChannelOutcome{}, nil
			},
		}
		svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
			Search: func(context.Context, resources.Query) resources.Result {
				searchCalled = true
				return resources.Result{}
			},
			Transfer: func(context.Context, TransferRequest) (*TransferOutcome, error) {
				transferCalled = true
				return &TransferOutcome{Success: true}, nil
			},
		})

		res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID, SourceOverride: WashSourceCloudFirst})
		if err != nil {
			t.Fatalf("RunWash: %v", err)
		}
		if searchCalled || transferCalled || ptCalled {
			t.Fatalf("must not invoke search/transfer/pt on MovieQuality error: search=%v transfer=%v pt=%v", searchCalled, transferCalled, ptCalled)
		}
		if res.ErrorCount != 1 || len(res.Items) != 1 || res.Items[0].Action != WashActionError || !strings.Contains(res.Items[0].Message, "读取媒体库当前画质失败") {
			t.Fatalf("expected WashActionError on MovieQuality failure, got %+v", res)
		}
		got, _ := svc.GetContent(ctx, sub.ID)
		if !strings.Contains(got.LastError, "emby timeout") {
			t.Fatalf("expected LastError recorded on non-dryRun, got %+v", got)
		}
	})

	t.Run("SeasonInventory error fails closed without invoking search or transfer", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "探测报错剧集", MediaType: "tv", TMDBID: 78002, Season: 1, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		searchCalled := false
		svc.autoHandlers = AutoRunnerHandlers{
			SeasonInventory: func(context.Context, int64, int) (SeasonInventory, error) {
				return SeasonInventory{}, errors.New("fbz 503")
			},
		}
		svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
			Search: func(context.Context, resources.Query) resources.Result {
				searchCalled = true
				return resources.Result{}
			},
		})

		res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID, SourceOverride: WashSourceCloud})
		if err != nil {
			t.Fatalf("RunWash: %v", err)
		}
		if searchCalled {
			t.Fatal("must not call cloud search when SeasonInventory returns error")
		}
		if res.ErrorCount != 1 || len(res.Items) != 1 || res.Items[0].Action != WashActionError || !strings.Contains(res.Items[0].Message, "读取媒体库当前画质失败") {
			t.Fatalf("expected WashActionError on SeasonInventory failure, got %+v", res)
		}
	})

	t.Run("unknown currentHeight fails closed with skipped", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "画质未知电影", MediaType: "movie", TMDBID: 78003, Year: 2025, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		searchCalled := false
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(context.Context, int64) (LibraryQuality, error) {
				// Exists in library but unprobed / height == 0
				return LibraryQuality{Exists: true, MinHeight: 0, MaxHeight: 0}, nil
			},
		}
		svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
			Search: func(context.Context, resources.Query) resources.Result {
				searchCalled = true
				return resources.Result{
					AttemptedProviders: []string{"hdhive"},
					Items: []map[string]any{
						{"provider": "hdhive", "slug": "uhd", "title": "画质未知电影 2025 2160p REMUX"},
					},
				}
			},
		})

		res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID, SourceOverride: WashSourceCloud})
		if err != nil {
			t.Fatalf("RunWash: %v", err)
		}
		if searchCalled {
			t.Fatal("must not call search when currentHeight == 0")
		}
		if res.SkippedCount != 1 || len(res.Items) != 1 || res.Items[0].Action != WashActionSkipped || !strings.Contains(res.Items[0].Message, "无法确认媒体库当前画质") {
			t.Fatalf("expected WashActionSkipped on unknown quality, got %+v", res)
		}
	})
}

func TestWashRemuxCandidateExcludesEncodes(t *testing.T) {
	if WashCandidateQualifies("Movie 2025 2160p UHD BluRay x265 10bit", 1080, WashQuality4KRemux) {
		t.Fatal("UHD BluRay x265 encode must NOT satisfy 4k_remux")
	}
	if WashCandidateQualifies("Movie 2025 2160p UHD BluRay H.265 HDR", 1080, WashQuality4KRemux) {
		t.Fatal("UHD BluRay H.265 encode must NOT satisfy 4k_remux")
	}
	if WashCandidateQualifies("Movie 2025 2160p UHD BluRay BDRip", 1080, WashQuality4KRemux) {
		t.Fatal("UHD BluRay BDRip must NOT satisfy 4k_remux")
	}
	if !WashCandidateQualifies("Movie 2025 2160p UHD BluRay REMUX HEVC", 1080, WashQuality4KRemux) {
		t.Fatal("2160p UHD BluRay REMUX should satisfy 4k_remux")
	}
	if !WashCandidateQualifies("Movie 2025 2160p UHD BluRay x265 REMUX", 1080, WashQuality4KRemux) {
		t.Fatal("explicit REMUX tag should still satisfy 4k_remux")
	}
	if !WashCandidateQualifies("Movie 2025 2160p UHD BluRay 原盘", 1080, WashQuality4KRemux) {
		t.Fatal("2160p 原盘 should satisfy 4k_remux")
	}
	if !WashCandidateQualifies("Movie.2025.2160p.UHD.BluRay.iso", 1080, WashQuality4KRemux) {
		t.Fatal("2160p single .iso should satisfy 4k_remux")
	}
}

func TestWashCloudFallthroughOnReservedAndAutomaticPropagation(t *testing.T) {
	ctx := context.Background()

	t.Run("first candidate reserved falls through to second candidate", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "顺延候选电影", MediaType: "movie", TMDBID: 78010, Year: 2025, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(context.Context, int64) (LibraryQuality, error) {
				return LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080}, nil
			},
		}
		var tried []string
		var sawAutomatic bool
		svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
			Search: func(context.Context, resources.Query) resources.Result {
				return resources.Result{
					AttemptedProviders: []string{"hdhive"},
					Items: []map[string]any{
						{"provider": "hdhive", "slug": "cand-1", "title": "顺延候选电影 2025 2160p REMUX HDR HEVC", "check_115_status": "valid"},
						{"provider": "hdhive", "slug": "cand-2", "title": "顺延候选电影 2025 2160p WEB-DL HEVC", "check_115_status": "valid"},
					},
				}
			},
			Transfer: func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
				tried = append(tried, req.Candidate.Slug)
				sawAutomatic = req.Automatic
				if req.Candidate.Slug == "cand-1" {
					return nil, fmt.Errorf("%w: 该资源或目标集数已提交 115，等待入库核对", resources.ErrTransferNotStarted)
				}
				return &TransferOutcome{Success: true, Provider: "hdhive", Candidate: req.Candidate.Title}, nil
			},
		})

		res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID, SourceOverride: WashSourceCloud, automatic: true})
		if err != nil {
			t.Fatalf("RunWash: %v", err)
		}
		if len(tried) != 2 || tried[0] != "cand-1" || tried[1] != "cand-2" {
			t.Fatalf("expected fallthrough [cand-1 cand-2], got %v", tried)
		}
		if !sawAutomatic {
			t.Fatal("expected WashRunRequest.automatic=true to propagate to TransferRequest.Automatic")
		}
		if res.WashedCount != 1 || res.Items[0].Action != WashActionWashed {
			t.Fatalf("expected washed on second candidate, got %+v", res)
		}
	})

	t.Run("all qualified candidates reserved returns skipped instead of error", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "全预约电影", MediaType: "movie", TMDBID: 78011, Year: 2025, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(context.Context, int64) (LibraryQuality, error) {
				return LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080}, nil
			},
		}
		svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
			Search: func(context.Context, resources.Query) resources.Result {
				return resources.Result{
					AttemptedProviders: []string{"hdhive"},
					Items: []map[string]any{
						{"provider": "hdhive", "slug": "cand-a", "title": "全预约电影 2025 2160p HDR", "check_115_status": "valid"},
						{"provider": "hdhive", "slug": "cand-b", "title": "全预约电影 2025 2160p REMUX", "check_115_status": "valid"},
					},
				}
			},
			Transfer: func(context.Context, TransferRequest) (*TransferOutcome, error) {
				return nil, errors.New("该资源或目标集数已提交 115，等待入库核对")
			},
		})

		res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID, SourceOverride: WashSourceCloud})
		if err != nil {
			t.Fatalf("RunWash: %v", err)
		}
		if res.SkippedCount != 1 || res.ErrorCount != 0 || res.Items[0].Action != WashActionSkipped || !strings.Contains(res.Items[0].Message, "已提交") {
			t.Fatalf("expected WashActionSkipped when all candidates reserved, got %+v", res)
		}
	})
}

func TestWashPTSearchReceivesMaxPresentHeightAndSeasonInventory(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)

	total := FlexInt(2)
	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "混合画质剧集", MediaType: "tv", TMDBID: 78020, Season: 1, TotalEpisodes: &total, Status: StatusWashPending,
	})
	if err != nil {
		t.Fatal(err)
	}

	var gotMinH, gotMaxH int
	var gotInv *SeasonInventory
	svc.autoHandlers = AutoRunnerHandlers{
		SeasonInventory: func(context.Context, int64, int) (SeasonInventory, error) {
			return SeasonInventory{
				Present: []int{1, 2},
				Heights: map[int]int{1: 720, 2: 2160},
				Total:   2,
			}, nil
		},
		WashPTSearch: func(_ context.Context, _ ContentSubscription, minH, maxH int, tvInv *SeasonInventory, _ string, _ bool) (WashChannelOutcome, error) {
			gotMinH = minH
			gotMaxH = maxH
			gotInv = tvInv
			return WashChannelOutcome{Matched: false, Message: "无合格整季 4K"}, nil
		},
	}

	res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID, SourceOverride: WashSourcePT})
	if err != nil {
		t.Fatalf("RunWash: %v", err)
	}
	if res.NoMatchCount != 1 {
		t.Fatalf("expected no_match, got %+v", res)
	}
	if gotMinH != 720 || gotMaxH != 2160 {
		t.Fatalf("expected minH=720 maxH=2160, got minH=%d maxH=%d", gotMinH, gotMaxH)
	}
	if gotInv == nil || len(gotInv.Present) != 2 || gotInv.Heights[1] != 720 || gotInv.Heights[2] != 2160 {
		t.Fatalf("expected full tvInv forwarded to WashPTSearch, got %+v", gotInv)
	}
}
