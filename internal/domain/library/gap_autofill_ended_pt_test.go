package library

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

func TestGapAutoFillLegacyConfigDefaultsAndHTTPPatch(t *testing.T) {
	ctx := context.Background()
	ended := gapFixtureRecord("ended_show", 1, "2024-01-01")
	s, _, _ := gapWorkerFixture(t, ended)

	legacyJSON := `{"enabled":true,"interval_minutes":60,"max_series_per_run":10,"waiting_cooldown_hours":6,"airing_backoff_hours":12,"ended_backoff_hours":72,"max_retries":2,"notify_enabled":true}`
	if _, err := s.dbWriter.ExecContext(ctx, `INSERT OR REPLACE INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)`, gapAutoFillConfigKey, legacyJSON, "2026-12-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}

	cfg, err := s.loadGapAutoFillConfig(ctx)
	if err != nil {
		t.Fatalf("load legacy config: %v", err)
	}
	if !cfg.EndedOnly || !cfg.PTFallbackEnabled || cfg.MaxPTPushPerRun != 5 {
		t.Fatalf("unexpected legacy defaults: %+v", cfg)
	}
	if !cfg.Enabled || cfg.IntervalMinutes != 60 || cfg.MaxSeriesPerRun != 10 {
		t.Fatalf("legacy fields lost: %+v", cfg)
	}

	r := s.Routes()
	req := func(method, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		httpReq := httptest.NewRequest(method, "/api/gaps/auto-fill/config", strings.NewReader(body))
		httpReq.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(rec, httpReq)
		return rec
	}

	// GET returns normalized defaults.
	getRec := req(http.MethodGet, "")
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"ended_only":true`) ||
		!strings.Contains(getRec.Body.String(), `"pt_fallback_enabled":true`) ||
		!strings.Contains(getRec.Body.String(), `"max_pt_push_per_run":5`) {
		t.Fatalf("GET config = %d: %s", getRec.Code, getRec.Body.String())
	}

	// Validation rejects out-of-range max_pt_push_per_run.
	if rec := req(http.MethodPut, `{"max_pt_push_per_run":51}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for max_pt_push_per_run=51, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := req(http.MethodPost, `{"max_pt_push_per_run":-1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for max_pt_push_per_run=-1, got %d: %s", rec.Code, rec.Body.String())
	}

	// Explicit false and 0 persist properly via PUT.
	putRec := req(http.MethodPut, `{"ended_only":false,"pt_fallback_enabled":false,"max_pt_push_per_run":0}`)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT config = %d: %s", putRec.Code, putRec.Body.String())
	}
	reloaded, err := s.loadGapAutoFillConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.EndedOnly || reloaded.PTFallbackEnabled || reloaded.MaxPTPushPerRun != 0 {
		t.Fatalf("explicit false/0 did not persist: %+v", reloaded)
	}

	// Partial POST omitting new fields preserves existing explicit values.
	postRec := req(http.MethodPost, `{"interval_minutes":45}`)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST partial config = %d: %s", postRec.Code, postRec.Body.String())
	}
	reloaded, err = s.loadGapAutoFillConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.IntervalMinutes != 45 || reloaded.EndedOnly || reloaded.PTFallbackEnabled || reloaded.MaxPTPushPerRun != 0 {
		t.Fatalf("partial update corrupted fields: %+v", reloaded)
	}
}

func ensureContentSubscriptionsTable(t *testing.T, s *Service) {
	t.Helper()
	if _, err := s.dbWriter.ExecContext(context.Background(), `
		CREATE TABLE IF NOT EXISTS content_subscriptions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			media_type TEXT NOT NULL DEFAULT 'tv',
			status TEXT NOT NULL DEFAULT 'active',
			enabled INTEGER NOT NULL DEFAULT 1
		)
	`); err != nil {
		t.Fatal(err)
	}
}

func TestGapAutoFillEndedOnlyFilteringAndManualOverride(t *testing.T) {
	ctx := context.Background()
	ended := GapRecord{SeriesID: "s_ended", SeriesName: "完结剧", SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2024-01-01", TMDBID: "1001", SeriesStatus: "Ended", SeriesState: "ended"}
	ongoing := GapRecord{SeriesID: "s_ongoing", SeriesName: "连载剧", SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-18", TMDBID: "1002", SeriesStatus: "Returning Series", SeriesState: "ongoing"}
	unknown := GapRecord{SeriesID: "s_unknown", SeriesName: "未知状态剧", SeasonNumber: 1, EpisodeNumber: 3, AirDate: "2025-01-01", TMDBID: "1003"}
	s, _, _ := gapWorkerFixture(t, ended, ongoing, unknown)
	ensureContentSubscriptionsTable(t, s)

	var searched []string
	s.AttachGapResourcePipeline(GapResourcePipeline{
		Sources: func(context.Context) ([]string, error) { return []string{"aiying"}, nil },
		Search: func(_ context.Context, q resources.Query, _ string) ([]map[string]any, resources.Code) {
			searched = append(searched, q.SeriesID)
			return nil, resources.NoMatch
		},
		Coverage: func(resources.Query, string, map[string]any) ([]int, bool) { return nil, false },
		Transfer: func(context.Context, resources.Query, string, map[string]any, []int) (map[string]any, error) {
			return nil, errors.New("unexpected transfer")
		},
	})

	// 1. Default ended_only=true skips ongoing & unknown and reports ongoing_skipped=2.
	cfg := defaultGapAutoFillConfig()
	run := s.executeGapAutoFill(ctx, cfg, false)
	if run.Series != 1 || run.OngoingSkipped != 2 || !slices.Equal(searched, []string{"s_ended"}) {
		t.Fatalf("ended_only=true run=%+v searched=%v", run, searched)
	}
	requireGapState(t, s, ongoing, "")
	requireGapState(t, s, unknown, "")
	requireGapState(t, s, ended, gapNoResource)

	// 2. GET /api/gaps/auto-fill filters non-ended jobs and exposes ongoing_skipped + config flags.
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gaps/auto-fill", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/gaps/auto-fill = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data struct {
			EndedOnly         bool             `json:"ended_only"`
			PTFallbackEnabled bool             `json:"pt_fallback_enabled"`
			OngoingSkipped    int              `json:"ongoing_skipped"`
			Jobs              []map[string]any `json:"jobs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Data.EndedOnly || !payload.Data.PTFallbackEnabled || payload.Data.OngoingSkipped != 2 || len(payload.Data.Jobs) != 1 || payload.Data.Jobs[0]["series_id"] != "s_ended" {
		t.Fatalf("unexpected auto-fill list payload: %+v", payload.Data)
	}

	// 3. Explicit manual single-series run still processes ongoing series even when ended_only=true.
	searched = nil
	manualRun := s.executeGapAutoFillSelection(ctx, cfg, false, "s_ongoing", nil)
	if manualRun.Series != 1 || manualRun.OngoingSkipped != 0 || !slices.Equal(searched, []string{"s_ongoing"}) {
		t.Fatalf("manual ongoing run=%+v searched=%v", manualRun, searched)
	}

	// 4. ended_only=false includes all three series in automatic runs.
	s2, _, _ := gapWorkerFixture(t, ended, ongoing, unknown)
	ensureContentSubscriptionsTable(t, s2)
	searched = nil
	s2.AttachGapResourcePipeline(GapResourcePipeline{
		Sources: func(context.Context) ([]string, error) { return []string{"aiying"}, nil },
		Search: func(_ context.Context, q resources.Query, _ string) ([]map[string]any, resources.Code) {
			searched = append(searched, q.SeriesID)
			return nil, resources.NoMatch
		},
		Coverage: func(resources.Query, string, map[string]any) ([]int, bool) { return nil, false },
		Transfer: func(context.Context, resources.Query, string, map[string]any, []int) (map[string]any, error) {
			return nil, errors.New("unexpected transfer")
		},
	})
	cfgAll := defaultGapAutoFillConfig()
	cfgAll.EndedOnly = false
	runAll := s2.executeGapAutoFill(ctx, cfgAll, false)
	if runAll.Series != 3 || runAll.OngoingSkipped != 0 || len(searched) != 3 {
		t.Fatalf("ended_only=false run=%+v searched=%v", runAll, searched)
	}
}

func TestGapAutoFillCascadeOrderingAndPTFallbackSkip(t *testing.T) {
	ctx := context.Background()

	t.Run("cloud then deferred magnet then magnet-only then PT fallback", func(t *testing.T) {
		row := gapFixtureRecord("s1", 1, "2024-01-01")
		s, _, _ := gapWorkerFixture(t, row)
		ensureContentSubscriptionsTable(t, s)
		var order []string
		s.AttachGapResourcePipeline(GapResourcePipeline{
			Sources: func(context.Context) ([]string, error) {
				return []string{"hdhive", "dian115", "hhkan", "mikan"}, nil
			},
			Search: func(_ context.Context, _ resources.Query, provider string) ([]map[string]any, resources.Code) {
				order = append(order, "search:"+provider)
				if provider == "hdhive" {
					// Return a magnet candidate from a hybrid provider: it must be deferred until after cloud shares.
					return []map[string]any{{"provider": "hdhive", "slug": "hyb-mag", "title": "剧名 S01E01", "pan_type": "magnet", "magnet": "magnet:?xt=urn:btih:1111111111111111111111111111111111111111"}}, ""
				}
				return nil, resources.NoMatch
			},
			Coverage: func(q resources.Query, _ string, _ map[string]any) ([]int, bool) { return q.Episodes, true },
			Transfer: func(_ context.Context, _ resources.Query, provider string, item map[string]any, _ []int) (map[string]any, error) {
				order = append(order, "transfer:"+provider+":"+item["slug"].(string))
				return map[string]any{"transferred": true}, nil
			},
		})
		var ptSearched atomic.Int32
		s.AttachGapPTFallback(GapPTFallback{
			Search: func(context.Context, resources.Query, map[string]bool) ([]GapPTCandidate, resources.Code) {
				ptSearched.Add(1)
				return nil, resources.NoMatch
			},
		})
		run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
		wantOrder := []string{"search:hdhive", "search:dian115", "transfer:hdhive:hyb-mag"}
		if !slices.Equal(order, wantOrder) {
			t.Fatalf("order=%v want=%v", order, wantOrder)
		}
		if run.HDHive != 1 || ptSearched.Load() != 0 {
			t.Fatalf("expected deferred magnet hit to skip PT fallback, run=%+v ptSearched=%d", run, ptSearched.Load())
		}
	})

	t.Run("magnet-only success skips PT fallback", func(t *testing.T) {
		row := gapFixtureRecord("s1", 1, "2024-01-01")
		s, _, _ := gapWorkerFixture(t, row)
		ensureContentSubscriptionsTable(t, s)
		s.AttachGapResourcePipeline(GapResourcePipeline{
			Sources: func(context.Context) ([]string, error) { return []string{"aiying", "mikan"}, nil },
			Search: func(_ context.Context, _ resources.Query, provider string) ([]map[string]any, resources.Code) {
				if provider == "mikan" {
					return []map[string]any{{"provider": "mikan", "slug": "mikan:1", "pan_type": "magnet", "magnet": "magnet:?xt=urn:btih:2222222222222222222222222222222222222222"}}, ""
				}
				return nil, resources.NoMatch
			},
			Coverage: func(q resources.Query, _ string, _ map[string]any) ([]int, bool) { return q.Episodes, true },
			Transfer: func(context.Context, resources.Query, string, map[string]any, []int) (map[string]any, error) {
				return map[string]any{"transferred": true}, nil
			},
		})
		var ptSearched atomic.Int32
		s.AttachGapPTFallback(GapPTFallback{
			Search: func(context.Context, resources.Query, map[string]bool) ([]GapPTCandidate, resources.Code) {
				ptSearched.Add(1)
				return nil, resources.NoMatch
			},
		})
		run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
		if run.Mikan != 1 || ptSearched.Load() != 0 {
			t.Fatalf("expected mikan hit to skip PT fallback, run=%+v ptSearched=%d", run, ptSearched.Load())
		}
	})

	t.Run("blocked and auth_required providers skip gracefully into PT fallback", func(t *testing.T) {
		row := gapFixtureRecord("s1", 1, "2024-01-01")
		s, _, now := gapWorkerFixture(t, row)
		ensureContentSubscriptionsTable(t, s)
		var order []string
		s.AttachGapResourcePipeline(GapResourcePipeline{
			Sources: func(context.Context) ([]string, error) {
				return []string{"sidhub", "dian115", "guanying", "hhkan"}, nil
			},
			Search: func(_ context.Context, _ resources.Query, provider string) ([]map[string]any, resources.Code) {
				order = append(order, provider)
				switch provider {
				case "sidhub":
					return nil, resources.Blocked
				case "dian115":
					return nil, resources.AuthRequired
				case "guanying":
					return nil, resources.RegionBlocked
				case "hhkan":
					return nil, resources.Skipped
				}
				return nil, resources.NoMatch
			},
			Coverage: func(resources.Query, string, map[string]any) ([]int, bool) { return nil, false },
			Transfer: func(context.Context, resources.Query, string, map[string]any, []int) (map[string]any, error) {
				return nil, errors.New("unexpected transfer")
			},
		})
		var pushedCount int
		s.AttachGapPTFallback(GapPTFallback{
			Search: func(_ context.Context, q resources.Query, _ map[string]bool) ([]GapPTCandidate, resources.Code) {
				order = append(order, "pt_search")
				return []GapPTCandidate{{
					SiteID: 1, SiteName: "PT1", Title: "剧名 S01E01 2160p WEB-DL",
					InfoHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", GUID: "g-1", Season: 1, Episodes: []int{1},
				}}, resources.NoMatch
			},
			Push: func(context.Context, resources.Query, GapPTCandidate, []int) (bool, bool, error) {
				pushedCount++
				return true, false, nil
			},
		})
		cfg := defaultGapAutoFillConfig()
		run := s.executeGapAutoFill(ctx, cfg, false)
		want := []string{"sidhub", "dian115", "guanying", "hhkan", "pt_search"}
		if !slices.Equal(order, want) {
			t.Fatalf("order=%v want=%v", order, want)
		}
		if run.Error != "" || run.PT != 1 || run.Waiting != 1 || pushedCount != 1 {
			t.Fatalf("run=%+v pushed=%d", run, pushedCount)
		}
		st := requireGapState(t, s, row, gapWaiting)
		wantUntil := now.Add(time.Duration(cfg.WaitingCooldownHours) * time.Hour).Unix()
		if st.provider != resources.PT || st.until != wantUntil {
			t.Fatalf("unexpected PT waiting state: %+v wantUntil=%d", st, wantUntil)
		}
	})
}

func TestGapAutoFillPTCapDedupeAndDryRunSideEffects(t *testing.T) {
	ctx := context.Background()
	r1 := gapFixtureRecord("s1", 1, "2024-01-01")
	r2 := gapFixtureRecord("s2", 1, "2024-01-01")
	r3 := gapFixtureRecord("s3", 1, "2024-01-01")
	r2.SeriesName = "剧名二"
	r3.SeriesName = "剧名三"
	s, _, _ := gapWorkerFixture(t, r1, r2, r3)
	ensureContentSubscriptionsTable(t, s)

	var tier1Transfers, ptPushes atomic.Int32
	s.AttachGapResourcePipeline(GapResourcePipeline{
		Sources:  func(context.Context) ([]string, error) { return []string{"aiying"}, nil },
		Search:   func(context.Context, resources.Query, string) ([]map[string]any, resources.Code) { return nil, resources.NoMatch },
		Coverage: func(resources.Query, string, map[string]any) ([]int, bool) { return nil, false },
		Transfer: func(context.Context, resources.Query, string, map[string]any, []int) (map[string]any, error) {
			tier1Transfers.Add(1)
			return map[string]any{"transferred": true}, nil
		},
	})
	s.AttachGapPTFallback(GapPTFallback{
		EffectiveMaxPush: func(_ context.Context, cfgMax int) int {
			if cfgMax > 1 {
				return 1
			}
			return cfgMax
		},
		Search: func(_ context.Context, q resources.Query, _ map[string]bool) ([]GapPTCandidate, resources.Code) {
			return []GapPTCandidate{{
				SiteID: 1, Title: q.Title + " S01E01", InfoHash: q.SeriesID + "hash",
				GUID: q.SeriesID + "-guid", Season: 1, Episodes: []int{1},
			}}, resources.NoMatch
		},
		Push: func(context.Context, resources.Query, GapPTCandidate, []int) (bool, bool, error) {
			ptPushes.Add(1)
			return true, false, nil
		},
	})

	// 1. Dry-run evaluates Tier 1 + Tier 2 read-only with zero mutations or pushes.
	cfg := defaultGapAutoFillConfig()
	cfg.MaxPTPushPerRun = 5
	dry := s.executeGapAutoFill(ctx, cfg, true)
	if !dry.DryRun || dry.PT != 1 || tier1Transfers.Load() != 0 || ptPushes.Load() != 0 {
		t.Fatalf("dry-run side effect or cap mismatch: %+v transfers=%d pushes=%d", dry, tier1Transfers.Load(), ptPushes.Load())
	}
	if hist, err := s.gapAutoFillHistory(ctx); err != nil || len(hist) != 0 {
		t.Fatalf("dry-run persisted run history: %+v err=%v", hist, err)
	}
	requireGapState(t, s, r1, "")

	// 2. Real run honors EffectiveMaxPush cap (1 instead of 5).
	realRun := s.executeGapAutoFill(ctx, cfg, false)
	if realRun.PT != 1 || ptPushes.Load() != 1 || realRun.Waiting != 1 {
		t.Fatalf("expected PT push cap=1, run=%+v pushes=%d", realRun, ptPushes.Load())
	}
}
