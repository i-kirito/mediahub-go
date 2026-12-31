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

func TestWashQualityTierAndContextRoundtrip(t *testing.T) {
	cases := []struct {
		text string
		want int
	}{
		{"Dune.2021.2160p.UHD.BluRay.REMUX.HEVC.mkv", WashTierRemux},
		{"Dune.2021.1080p.BDRemux.AVC.mkv", WashTierRemux},
		{"Dune.2021.2160p.原盘", WashTierRemux},
		{"Dune.2021.2160p.UHD.BluRay.iso", WashTierRemux},
		{"Dune.2021.2160p.UHD.BluRay.x265.10bit.mkv", WashTierBluRay},
		{"Dune.2021.1080p.Blu-Ray.x264.mkv", WashTierBluRay},
		{"Dune.2021.1080p.BDRip.HEVC.mkv", WashTierBluRay},
		{"Dune.2021.2160p.WEB-DL.H265.mkv", WashTierWeb},
		{"Dune.2021.1080p.WEBRip.x264.mkv", WashTierWeb},
		{"Dune.2021.1080p.mkv", WashTierWeb},
		{"Dune.2021.Trailer.mkv", WashTierNone},
	}
	for _, tc := range cases {
		if got := WashQualityTier(tc.text); got != tc.want {
			t.Errorf("WashQualityTier(%q) = %d, want %d", tc.text, got, tc.want)
		}
	}

	if _, ok := WashLibraryQualityFromContext(nil); ok {
		t.Fatal("nil context should not report LibraryQuality")
	}
	if _, ok := WashLibraryQualityFromContext(context.Background()); ok {
		t.Fatal("bare context should not report LibraryQuality")
	}
	in := LibraryQuality{
		Exists:        true,
		MinHeight:     1080,
		MaxHeight:     2160,
		Has1080p:      true,
		Has1080pBest:  true,
		Max1080pTier:  WashTierBluRay,
		Has4K:         true,
		Has4KBest:     true,
		Has4KRemux:    true,
		Max4KTier:     WashTierRemux,
		IsRemux:       true,
	}
	ctx := WithWashLibraryQuality(context.Background(), in)
	got, ok := WashLibraryQualityFromContext(ctx)
	if !ok || got != in {
		t.Fatalf("context roundtrip mismatch: ok=%v got=%+v want=%+v", ok, got, in)
	}
}

func TestWashCompletionConditionsMatrixAndTVBackfill(t *testing.T) {
	ctx := context.Background()

	// Validate all 8 target qualities via HTTP PUT /wash/config.
	t.Run("all 8 target_quality enums accepted by PUT wash/config", func(t *testing.T) {
		_, r, _ := newTestService(t)
		for _, tq := range []string{
			WashQualityDualRemux, WashQuality4KRemux, WashQuality1080pRemux,
			WashQualityDualBest, WashQualityBest4K, WashQualityBest1080p,
			WashQuality4K, WashQualityAnyHigher,
		} {
			rec := doSubReq(t, r, http.MethodPut, "/api/subscription-center/wash/config", map[string]any{
				"target_quality": tq,
			})
			if rec.Code != http.StatusOK {
				t.Fatalf("PUT target_quality=%q returned %d: %s", tq, rec.Code, rec.Body.String())
			}
		}
	})

	t.Run("dual_remux requires both 1080p REMUX and 4K REMUX", func(t *testing.T) {
		// 1. 4K REMUX only -> NOT satisfied, accepts 1080p backfill, rejects 4K duplicate.
		q4KRemuxOnly := LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160, Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: WashTierRemux, IsRemux: true}
		if isLibraryQualitySatisfiedWithDetails(WashQualityDualRemux, q4KRemuxOnly, 2160, true) {
			t.Fatal("4K REMUX only must not satisfy dual_remux")
		}
		if !WashCandidateQualifiesForLibrary("Film 2025 1080p WEB-DL", q4KRemuxOnly, 2160, 2160, WashQualityDualRemux) {
			t.Fatal("dual_remux must allow 1080p WEB-DL slot backfill when only 4K REMUX exists")
		}
		if !WashCandidateQualifiesForLibrary("Film 2025 1080p REMUX", q4KRemuxOnly, 2160, 2160, WashQualityDualRemux) {
			t.Fatal("dual_remux must allow 1080p REMUX slot backfill when only 4K REMUX exists")
		}
		if WashCandidateQualifiesForLibrary("Film 2025 2160p REMUX", q4KRemuxOnly, 2160, 2160, WashQualityDualRemux) {
			t.Fatal("dual_remux must reject 4K REMUX duplicate when 4K REMUX already exists")
		}

		// 2. 1080p BluRay + 4K REMUX -> NOT satisfied, accepts 1080p REMUX, rejects 1080p BluRay & 4K.
		q1080BR4KRemux := LibraryQuality{
			Exists: true, MinHeight: 1080, MaxHeight: 2160,
			Has1080p: true, Has1080pBest: true, Max1080pTier: WashTierBluRay,
			Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: WashTierRemux, IsRemux: true,
		}
		if isLibraryQualitySatisfiedWithDetails(WashQualityDualRemux, q1080BR4KRemux, 2160, true) {
			t.Fatal("1080p BluRay + 4K REMUX must not satisfy dual_remux")
		}
		if WashCandidateQualifiesForLibrary("Film 2025 1080p BluRay x265", q1080BR4KRemux, 2160, 2160, WashQualityDualRemux) {
			t.Fatal("1080p BluRay must not re-wash 1080p BluRay under dual_remux")
		}
		if !WashCandidateQualifiesForLibrary("Film 2025 1080p REMUX", q1080BR4KRemux, 2160, 2160, WashQualityDualRemux) {
			t.Fatal("1080p REMUX must upgrade 1080p BluRay under dual_remux")
		}

		// 3. 1080p REMUX + 4K REMUX -> auto-completed via RunWash.
		svc, _, _ := newTestService(t)
		sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "双原盘电影", MediaType: "movie", TMDBID: 81001, Year: 2025, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.UpdateWashConfig(ctx, WashConfig{
			Enabled: false, Source: WashSourceCloud, TargetQuality: WashQualityDualRemux, IntervalMinutes: 180, MaxPerRun: 10,
		}); err != nil {
			t.Fatal(err)
		}
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(context.Context, int64) (LibraryQuality, error) {
				return LibraryQuality{
					Exists: true, MinHeight: 1080, MaxHeight: 2160,
					Has1080p: true, Has1080pBest: true, Has1080pRemux: true, Max1080pTier: WashTierRemux,
					Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: WashTierRemux, IsRemux: true,
				}, nil
			},
		}
		res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID})
		if err != nil || res.SatisfiedCount != 1 || res.Items[0].Action != WashActionAlreadySatisfied {
			t.Fatalf("expected dual_remux already_satisfied, got %+v err=%v", res, err)
		}
		if res.Items[0].Message != "媒体库已同时满足 1080p REMUX 与 4K REMUX，已自动标记为已完成" {
			t.Fatalf("unexpected dual_remux message: %q", res.Items[0].Message)
		}
		got, _ := svc.GetContent(ctx, sub.ID)
		if got.Status != StatusCompleted || got.Enabled {
			t.Fatalf("expected completed subscription, got %+v", got)
		}
	})

	t.Run("4k_remux and 1080p_remux auto-complete only at WashTierRemux", func(t *testing.T) {
		q4KBluRay := LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160, Has4K: true, Has4KBest: true, Max4KTier: WashTierBluRay}
		q4KRemux := LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160, Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: WashTierRemux}
		if isLibraryQualitySatisfiedWithDetails(WashQuality4KRemux, q4KBluRay, 2160, true) {
			t.Fatal("4K BluRay tier 2 must NOT satisfy 4k_remux")
		}
		if !isLibraryQualitySatisfiedWithDetails(WashQuality4KRemux, q4KRemux, 2160, true) {
			t.Fatal("4K REMUX tier 3 must satisfy 4k_remux")
		}

		q1080BluRay := LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080, Has1080p: true, Has1080pBest: true, Max1080pTier: WashTierBluRay}
		q1080Remux := LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080, Has1080p: true, Has1080pBest: true, Has1080pRemux: true, Max1080pTier: WashTierRemux}
		if isLibraryQualitySatisfiedWithDetails(WashQuality1080pRemux, q1080BluRay, 1080, true) {
			t.Fatal("1080p BluRay tier 2 must NOT satisfy 1080p_remux")
		}
		if !isLibraryQualitySatisfiedWithDetails(WashQuality1080pRemux, q1080Remux, 1080, true) {
			t.Fatal("1080p REMUX tier 3 must satisfy 1080p_remux")
		}

		svc, _, _ := newTestService(t)
		sub4K, _ := svc.CreateContent(ctx, ContentUpsertRequest{Title: "4K原盘片", MediaType: "movie", TMDBID: 81002, Year: 2025, Status: StatusWashPending})
		sub1080, _ := svc.CreateContent(ctx, ContentUpsertRequest{Title: "1080原盘片", MediaType: "movie", TMDBID: 81003, Year: 2025, Status: StatusWashPending})
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(_ context.Context, tmdbID int64) (LibraryQuality, error) {
				if tmdbID == 81002 {
					return q4KRemux, nil
				}
				return q1080Remux, nil
			},
		}
		_, _ = svc.UpdateWashConfig(ctx, WashConfig{Source: WashSourceCloud, TargetQuality: WashQuality4KRemux, IntervalMinutes: 180, MaxPerRun: 10})
		res4K, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub4K.ID})
		if err != nil || res4K.SatisfiedCount != 1 || res4K.Items[0].Message != "媒体库已满足 4K REMUX，已自动标记为已完成" {
			t.Fatalf("unexpected 4k_remux result: %+v err=%v", res4K, err)
		}
		_, _ = svc.UpdateWashConfig(ctx, WashConfig{Source: WashSourceCloud, TargetQuality: WashQuality1080pRemux, IntervalMinutes: 180, MaxPerRun: 10})
		res1080, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub1080.ID})
		if err != nil || res1080.SatisfiedCount != 1 || res1080.Items[0].Message != "媒体库已满足 1080p REMUX，已自动标记为已完成" {
			t.Fatalf("unexpected 1080p_remux result: %+v err=%v", res1080, err)
		}
	})

	t.Run("dual_best satisfies at BluRay tier 2, backfills missing 1080p on TV even with 4K episodes, and fails when 1 episode misses slot", func(t *testing.T) {
		svc, _, _ := newTestService(t)
		total2 := FlexInt(2)
		tvSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "双版本剧集", MediaType: "tv", TMDBID: 81010, Season: 1, TotalEpisodes: &total2, Status: StatusWashPending,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.UpdateWashConfig(ctx, WashConfig{
			Source: WashSourceCloud, TargetQuality: WashQualityDualBest, IntervalMinutes: 180, MaxPerRun: 10,
		}); err != nil {
			t.Fatal(err)
		}

		// Ep1 has 1080p REMUX + 4K REMUX, Ep2 has 4K REMUX ONLY -> season NOT satisfied;
		// cloud returns 1080p BluRay + 1080p REMUX -> MUST accept 1080p REMUX without being blocked by 4K height.
		var transferredSlug string
		svc.autoHandlers = AutoRunnerHandlers{
			SeasonInventory: func(context.Context, int64, int) (SeasonInventory, error) {
				return SeasonInventory{
					Present: []int{1, 2},
					Heights: map[int]int{1: 2160, 2: 2160},
					EpisodeQualities: map[int]LibraryQuality{
						1: {Exists: true, MinHeight: 1080, MaxHeight: 2160, Has1080p: true, Has1080pBest: true, Has1080pRemux: true, Max1080pTier: WashTierRemux, Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: WashTierRemux},
						2: {Exists: true, MinHeight: 2160, MaxHeight: 2160, Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: WashTierRemux},
					},
					Total: 2,
				}, nil
			},
		}
		svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
			Search: func(context.Context, resources.Query) resources.Result {
				return resources.Result{
					AttemptedProviders: []string{"hdhive"},
					Items: []map[string]any{
						{"provider": "hdhive", "slug": "tv-4k-dup", "title": "双版本剧集 S01 全2集 2160p REMUX", "check_115_status": "valid"},
						{"provider": "hdhive", "slug": "tv-1080-web", "title": "双版本剧集 S01 全2集 1080p WEB-DL", "check_115_status": "valid"},
						{"provider": "hdhive", "slug": "tv-1080-br", "title": "双版本剧集 S01 全2集 1080p BluRay x265", "check_115_status": "valid"},
						{"provider": "hdhive", "slug": "tv-1080-remux", "title": "双版本剧集 S01 全2集 1080p REMUX", "check_115_status": "valid"},
					},
				}
			},
			Transfer: func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
				transferredSlug = req.Candidate.Slug
				return &TransferOutcome{Success: true, Provider: "hdhive", Candidate: req.Candidate.Title}, nil
			},
		})

		res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: tvSub.ID})
		if err != nil || res.WashedCount != 1 {
			t.Fatalf("expected TV dual_best 1080p backfill to wash, got %+v err=%v", res, err)
		}
		if transferredSlug != "tv-1080-remux" {
			t.Fatalf("expected REMUX tier 3 prioritized first for 1080p backfill, got %q", transferredSlug)
		}

		// Once both episodes reach BluRay (tier 2) on both 1080p and 4K, dual_best auto-completes.
		svc.autoHandlers.SeasonInventory = func(context.Context, int64, int) (SeasonInventory, error) {
			bothBR := LibraryQuality{
				Exists: true, MinHeight: 1080, MaxHeight: 2160,
				Has1080p: true, Has1080pBest: true, Max1080pTier: WashTierBluRay,
				Has4K: true, Has4KBest: true, Max4KTier: WashTierBluRay,
			}
			return SeasonInventory{
				Present:          []int{1, 2},
				Heights:          map[int]int{1: 2160, 2: 2160},
				EpisodeQualities: map[int]LibraryQuality{1: bothBR, 2: bothBR},
				Total:            2,
			}, nil
		}
		resDone, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: tvSub.ID})
		if err != nil || resDone.SatisfiedCount != 1 || resDone.Items[0].Message != "媒体库已同时满足 1080p 最高画质与 4K 最高画质，已自动标记为已完成" {
			t.Fatalf("expected dual_best TV auto-complete at BluRay tier 2, got %+v err=%v", resDone, err)
		}
	})

	t.Run("best_1080p and best_4k slot isolation, tier upgrade, and REMUX priority sort", func(t *testing.T) {
		q1080Web := LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080, Has1080p: true, Max1080pTier: WashTierWeb}
		q1080BR := LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080, Has1080p: true, Has1080pBest: true, Max1080pTier: WashTierBluRay}
		// best_1080p rejects 4K, rejects 1080p WEB-DL over WEB-DL, accepts 1080p BluRay & REMUX.
		if WashCandidateQualifiesForLibrary("Film 2025 2160p REMUX", q1080Web, 1080, 1080, WashQualityBest1080p) {
			t.Fatal("best_1080p must reject 4K candidate")
		}
		if WashCandidateQualifiesForLibrary("Film 2025 1080p WEB-DL", q1080Web, 1080, 1080, WashQualityBest1080p) {
			t.Fatal("best_1080p must reject same-tier 1080p WEB-DL")
		}
		if !WashCandidateQualifiesForLibrary("Film 2025 1080p BluRay x265", q1080Web, 1080, 1080, WashQualityBest1080p) {
			t.Fatal("best_1080p must accept 1080p BluRay upgrade")
		}
		if !WashCandidateQualifiesForLibrary("Film 2025 1080p REMUX", q1080Web, 1080, 1080, WashQualityBest1080p) {
			t.Fatal("best_1080p must accept 1080p REMUX upgrade")
		}
		if !isLibraryQualitySatisfiedWithDetails(WashQualityBest1080p, q1080BR, 1080, true) {
			t.Fatal("best_1080p must auto-complete once Has1080pBest is true")
		}

		q4KWeb := LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160, Has4K: true, Max4KTier: WashTierWeb}
		q4KBR := LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160, Has4K: true, Has4KBest: true, Max4KTier: WashTierBluRay}
		if WashCandidateQualifiesForLibrary("Film 2025 1080p REMUX", q1080Web, 1080, 1080, WashQualityBest4K) {
			t.Fatal("best_4k must reject 1080p-only candidate")
		}
		if WashCandidateQualifiesForLibrary("Film 2025 2160p WEB-DL", q4KWeb, 2160, 2160, WashQualityBest4K) {
			t.Fatal("best_4k must reject same-tier 4K WEB-DL")
		}
		if !WashCandidateQualifiesForLibrary("Film 2025 2160p UHD BluRay x265", q4KWeb, 2160, 2160, WashQualityBest4K) {
			t.Fatal("best_4k must accept 4K BluRay upgrade")
		}
		if !WashCandidateQualifiesForLibrary("Film 2025 2160p REMUX", q4KWeb, 2160, 2160, WashQualityBest4K) {
			t.Fatal("best_4k must accept 4K REMUX upgrade")
		}
		if !isLibraryQualitySatisfiedWithDetails(WashQualityBest4K, q4KBR, 2160, true) {
			t.Fatal("best_4k must auto-complete once Has4KBest is true")
		}

		// Given [4K WEB-DL, 4K BluRay, 4K REMUX] in that exact order, cloud wash MUST pick 4K REMUX first!
		svc, _, _ := newTestService(t)
		sub, _ := svc.CreateContent(ctx, ContentUpsertRequest{
			Title: "优先级测试电影", MediaType: "movie", TMDBID: 81020, Year: 2025, Status: StatusWashPending,
		})
		_, _ = svc.UpdateWashConfig(ctx, WashConfig{Source: WashSourceCloud, TargetQuality: WashQualityBest4K, IntervalMinutes: 180, MaxPerRun: 10})
		svc.autoHandlers = AutoRunnerHandlers{
			MovieQuality: func(context.Context, int64) (LibraryQuality, error) {
				return q1080Web, nil
			},
		}
		var pickedSlug string
		svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
			Search: func(context.Context, resources.Query) resources.Result {
				return resources.Result{
					AttemptedProviders: []string{"hdhive"},
					Items: []map[string]any{
						{"provider": "hdhive", "slug": "c-web", "title": "优先级测试电影 2025 2160p WEB-DL HEVC", "check_115_status": "valid"},
						{"provider": "hdhive", "slug": "c-br", "title": "优先级测试电影 2025 2160p UHD BluRay x265", "check_115_status": "valid"},
						{"provider": "hdhive", "slug": "c-remux", "title": "优先级测试电影 2025 2160p UHD BluRay REMUX HEVC", "check_115_status": "valid"},
					},
				}
			},
			Transfer: func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
				pickedSlug = req.Candidate.Slug
				return &TransferOutcome{Success: true, Provider: "hdhive", Candidate: req.Candidate.Title}, nil
			},
		})
		res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID})
		if err != nil || res.WashedCount != 1 || pickedSlug != "c-remux" {
			t.Fatalf("expected cloud wash to pick 4K REMUX first, picked=%q res=%+v err=%v", pickedSlug, res, err)
		}
	})
}

func TestReconcileWashPendingCompletionOnIngestWake(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestService(t)

	if _, err := svc.UpdateWashConfig(ctx, WashConfig{
		Enabled: false, Source: WashSourceCloud, TargetQuality: WashQuality4KRemux, IntervalMinutes: 180, MaxPerRun: 10,
	}); err != nil {
		t.Fatal(err)
	}

	satisfiedSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "入库即达标电影", MediaType: "movie", TMDBID: 82001, Year: 2025, Status: StatusWashPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	unsatisfiedSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "仅蓝光压制未达标", MediaType: "movie", TMDBID: 82002, Year: 2025, Status: StatusWashPending,
	})
	if err != nil {
		t.Fatal(err)
	}
	activeReadySub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "追更入库直通完成", MediaType: "movie", TMDBID: 82003, Year: 2025, Status: StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}

	searchCalled := false
	svc.autoHandlers = AutoRunnerHandlers{
		MovieInLibrary: func(_ context.Context, tmdbID int64) (bool, error) {
			return tmdbID == 82003, nil
		},
		MovieQuality: func(_ context.Context, tmdbID int64) (LibraryQuality, error) {
			switch tmdbID {
			case 82001, 82003:
				return LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160, Has4K: true, Has4KBest: true, Has4KRemux: true, Max4KTier: WashTierRemux, IsRemux: true}, nil
			case 82002:
				return LibraryQuality{Exists: true, MinHeight: 2160, MaxHeight: 2160, Has4K: true, Has4KBest: true, Max4KTier: WashTierBluRay}, nil
			default:
				return LibraryQuality{}, nil
			}
		},
	}
	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(context.Context, resources.Query) resources.Result {
			searchCalled = true
			return resources.Result{}
		},
	})

	svc.reconcileOnWake(ctx, false)

	if searchCalled {
		t.Fatal("reconcileOnWake / reconcileWashPendingCompletion must NEVER trigger resource search")
	}
	gotSatisfied, _ := svc.GetContent(ctx, satisfiedSub.ID)
	if gotSatisfied.Status != StatusCompleted || gotSatisfied.Enabled {
		t.Fatalf("satisfied wash_pending item should transition to completed, got %+v", gotSatisfied)
	}
	gotUnsatisfied, _ := svc.GetContent(ctx, unsatisfiedSub.ID)
	if gotUnsatisfied.Status != StatusWashPending {
		t.Fatalf("unsatisfied wash_pending item must stay wash_pending, got %+v", gotUnsatisfied)
	}
	gotActiveReady, _ := svc.GetContent(ctx, activeReadySub.ID)
	if gotActiveReady.Status != StatusCompleted || gotActiveReady.Enabled {
		t.Fatalf("active item ingested with 4K REMUX should promote straight to completed on ingest wake, got %+v", gotActiveReady)
	}
}
