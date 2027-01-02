package library

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
)

type gapWorkerAiying struct {
	candidate   resources.TransferCandidate
	calls       int
	dry         bool
	unavailable bool
	err         error
	backoff     resources.Code
	until       time.Time
}

func (d *gapWorkerAiying) AiyingReady(context.Context) bool { return !d.unavailable }

func (d *gapWorkerAiying) AiyingBackoff() (resources.Code, time.Time) {
	return d.backoff, d.until
}

func (d *gapWorkerAiying) AiyingCandidate(slug string) (resources.TransferCandidate, bool) {
	return d.candidate, slug == "aiying:fixture"
}
func (d *gapWorkerAiying) TransferAiying(context.Context, resources.TransferCandidate) (map[string]any, error) {
	d.calls++
	return map[string]any{"submitted": true, "transferred": true}, d.err
}
func (d *gapWorkerAiying) IsCloud115DryRun(context.Context) bool { return d.dry }

func gapWorkerFixture(t *testing.T, records ...GapRecord) (*Service, *fakeEmby, *time.Time) {
	t.Helper()
	ctx := context.Background()
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	emby := &fakeEmby{configured: true}
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby), WithClock(func() time.Time { return now }))
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.store.ReplaceGapRecords(ctx, records); err != nil {
		t.Fatal(err)
	}
	if err := s.writeKVMap(ctx, "gaps_auto_fill", map[string]bool{"_all": true, "ignored": false}); err != nil {
		t.Fatal(err)
	}
	return s, emby, &now
}

func gapFixtureRecord(id string, ep int, air string) GapRecord {
	return GapRecord{SeriesID: id, SeriesName: "剧名", SeasonNumber: 1, EpisodeNumber: ep, AirDate: air, TMDBID: "207347", SeriesStatus: "Ended", SeriesState: "ended"}
}

func requireGapState(t *testing.T, s *Service, row GapRecord, status string) gapAutoFillState {
	t.Helper()
	states, err := s.gapAutoFillStates(context.Background())
	state := states[episodeKey(row)]
	if err != nil || state.status != status {
		t.Fatalf("%+v want %s, err=%v", state, status, err)
	}
	return state
}

func TestGapAutoFillCheckTimeAndWaitingLifecycle(t *testing.T) {
	ctx := context.Background()
	first, second, third := gapFixtureRecord("series", 1, ""), gapFixtureRecord("series", 2, ""), gapFixtureRecord("series", 3, "")
	s, emby, now := gapWorkerFixture(t, first, second, third, gapFixtureRecord("ignored", 1, ""), gapFixtureRecord("future", 1, "2027-01-10"))
	emby.items = []EmbyMediaItem{
		{ID: "already", Type: "Episode", SeriesID: "series", LibraryID: "series", ParentIndexNumber: 1, IndexNumber: 1},
		{ID: "virtual", Type: "Episode", LocationType: "Virtual", SeriesID: "series", LibraryID: "series", ParentIndexNumber: 1, IndexNumber: 2},
	}
	var searches, notices int
	drive := &gapWorkerAiying{}
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			searches++
			if q.TMDBID != 207347 || len(q.Episodes) == 0 || q.Episodes[0] != 2 {
				t.Fatalf("bad query: %+v", q)
			}
			drive.candidate = resources.TransferCandidate{Title: "剧名 全集", Season: 1, Kind: "115", Query: q, URL: fmt.Sprintf("https://115.com/s/fixture%d", searches)}
			if searches > 1 {
				drive.candidate.Episodes = []int{2}
			}
			return []map[string]any{{"slug": "aiying:fixture"}}, nil
		},
	}, drive)
	s.AttachGapAutoFill(nil, nil, nil, nil, func(_ context.Context, message string) error {
		notices++
		if !strings.Contains(message, "缺集巡检") {
			t.Error(message)
		}
		return nil
	})
	cfg := defaultGapAutoFillConfig()
	run := s.executeGapAutoFill(ctx, cfg, true)
	if !run.DryRun || run.Eligible != 3 || searches != 0 || drive.calls != 0 {
		t.Fatalf("dry run: %+v", run)
	}
	if history, _ := s.gapAutoFillHistory(ctx); len(history) != 0 {
		t.Fatal(history)
	}
	requireGapState(t, s, first, "")
	drive.dry = true
	run = s.executeGapAutoFill(ctx, cfg, false)
	if !run.DryRun || searches != 0 || notices != 0 {
		t.Fatalf("plugin dry run: %+v", run)
	}
	drive.dry = false

	run = s.executeGapAutoFill(ctx, cfg, false)
	if run.Completed != 1 || run.Waiting != 2 || run.Aiying != 1 || searches != 1 || drive.calls != 1 || notices != 1 {
		t.Fatalf("initial run: %+v", run)
	}
	requireGapState(t, s, first, gapCompleted)
	requireGapState(t, s, second, gapWaiting)
	requireGapState(t, s, third, gapWaiting)
	if err := s.GapEpisodeAdded(ctx, "series", 1, 3); err != nil {
		t.Fatal(err)
	}
	requireGapState(t, s, third, gapCompleted)
	run = s.executeGapAutoFill(ctx, cfg, false)
	if run.Waiting != 0 || searches != 1 || notices != 1 {
		t.Fatalf("cooling run: %+v", run)
	}
	if visible, total, err := s.store.ListGapRecords(ctx, GapListFilter{SeriesID: "series"}); err != nil || total != 1 || visible[0].EpisodeNumber != 2 {
		t.Fatalf("only missing episode 2 should remain visible: total=%d err=%v", total, err)
	}
	for i := 1; i <= 2; i++ {
		*now = now.Add(6*time.Hour + time.Second)
		run = s.executeGapAutoFill(ctx, cfg, false)
		if run.Waiting != 1 || requireGapState(t, s, second, gapWaiting).attempts != i {
			t.Fatalf("retry %d: %+v", i, run)
		}
	}
	*now = now.Add(6*time.Hour + time.Second)
	run = s.executeGapAutoFill(ctx, cfg, false)
	if run.Manual != 1 || searches != 3 || drive.calls != 3 || notices != 4 {
		t.Fatalf("manual: %+v", run)
	}
	requireGapState(t, s, second, gapManual)
}

func TestGapAutoFillLiveAlreadyPresentConsumesNoSearch(t *testing.T) {
	row := gapFixtureRecord("series", 1, "")
	s, emby, _ := gapWorkerFixture(t, row)
	emby.items = []EmbyMediaItem{{Type: "Episode", SeriesID: "series", LibraryID: "series", ParentIndexNumber: 1, IndexNumber: 1}}
	fail := func(context.Context, resources.Query) ([]map[string]any, error) {
		t.Fatal("an already indexed episode consumed a search")
		return nil, nil
	}
	s.AttachResourceRouter(&resources.MultiSourceRouter{Aiying: fail, HDHive: fail}, nil)
	run := s.executeGapAutoFill(context.Background(), defaultGapAutoFillConfig(), false)
	if run.Completed != 1 || run.Error != "" {
		t.Fatal(run)
	}
	requireGapState(t, s, row, gapCompleted)
}

func TestGapAutoFillBackoffAndQuotaFallback(t *testing.T) {
	ctx := context.Background()
	t.Run("no resource backoff", func(t *testing.T) {
		fresh, old := gapFixtureRecord("fresh", 1, "2026-12-17"), gapFixtureRecord("old", 1, "2025-10-01")
		fresh.SeriesStatus, fresh.SeriesState = "", ""
		old.SeriesStatus, old.SeriesState = "", ""
		s, _, now := gapWorkerFixture(t, old, fresh)
		s.AttachResourceRouter(&resources.MultiSourceRouter{Aiying: func(context.Context, resources.Query) ([]map[string]any, error) { return nil, resources.NoMatch }}, nil)
		s.AttachGapAutoFill(nil, nil, nil, nil, func(context.Context, string) error { t.Fatal("empty run notified"); return nil })
		cfg := defaultGapAutoFillConfig()
		cfg.EndedOnly = false
		run := s.executeGapAutoFill(ctx, cfg, false)
		if run.NoResource != 2 {
			t.Fatal(run)
		}
		for row, hours := range map[GapRecord]int{fresh: 12, old: 72} {
			if until := requireGapState(t, s, row, gapNoResource).until; until != now.Add(time.Duration(hours)*time.Hour).Unix() {
				t.Fatalf("%s deadline=%d", row.SeriesID, until)
			}
		}
	})
	for _, reason := range []resources.Code{resources.QuotaExhausted, resources.MonthlyQuotaExhausted, resources.RateLimited, resources.Disabled, resources.Failed, resources.NoMatch} {
		t.Run(string(reason), func(t *testing.T) {
			first, later := gapFixtureRecord("first", 1, ""), gapFixtureRecord("later", 2, "")
			s, _, _ := gapWorkerFixture(t, first, later)
			var searches, transfers int
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return "aiying_then_hdhive" },
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
					return nil, reason
				},
				HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
					searches++
					return []map[string]any{{"slug": q.SeriesID}}, nil
				},
			}, nil)
			s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
				transfers++
				return map[string]any{"transferred": true}, nil
			}, func(q resources.Query, _ map[string]any) ([]int, bool) { return q.Episodes, true }, nil, nil, nil)
			run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
			if run.HDHive != 2 || run.Limit != "" || run.Error != "" || run.halt || searches != 2 || transfers != 2 {
				t.Fatalf("run=%+v searches=%d transfers=%d", run, searches, transfers)
			}
			if reason != resources.NoMatch && run.ProviderIssues[resources.Aiying] != reason {
				t.Fatalf("missing primary source issue: %+v", run)
			}
			requireGapState(t, s, first, gapWaiting)
			requireGapState(t, s, later, gapWaiting)
		})
	}
}

func TestGapAutoFillAllSourcesLimitedStillReconcilesFBZArrival(t *testing.T) {
	ctx := context.Background()
	s, inventory, now := gapWorkerFixture(t)
	s.fbz = &workerFBZ{}
	if err := s.saveGapSettings(ctx, map[string]any{"gap_data_source": fbzNative}); err != nil {
		t.Fatal(err)
	}
	waiting := gapFixtureRecord("zz", 10, "")
	if _, err := s.setGapAutoFillStates(ctx, map[gapEpisodeKey]gapAutoFillState{
		episodeKey(waiting): {status: gapWaiting, until: now.Add(6 * time.Hour).Unix()},
	}, false); err != nil {
		t.Fatal(err)
	}
	inventory.items = []EmbyMediaItem{{ID: "arrival", Type: "Episode", SeriesID: "zz", LibraryID: "zz", ParentIndexNumber: 1, IndexNumber: 10}}
	var aiying, hdhive int
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_then_hdhive" },
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			aiying++
			return nil, resources.QuotaExhausted
		},
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			hdhive++
			return nil, resources.RateLimited
		},
	}, nil)
	s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
		t.Fatal("limited sources cannot transfer")
		return nil, nil
	}, func(resources.Query, map[string]any) ([]int, bool) { return nil, false }, nil, nil, nil)
	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.Completed != 1 || run.Limit != "aiying:quota_exhausted" || !run.halt || run.Error != "" ||
		run.ProviderIssues[resources.HDHive] != resources.RateLimited || aiying != 1 || hdhive != 1 {
		t.Fatalf("run=%+v search calls=%d/%d", run, aiying, hdhive)
	}
	requireGapState(t, s, waiting, gapCompleted)
	requireGapState(t, s, gapFixtureRecord("fbz1", 1, ""), "")
}

func TestGapAutoFillCombinesNonOverlappingCoverage(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		order      string
		primaryErr error
	}{
		{name: "aiying first", order: "aiying_then_hdhive"},
		{name: "hdhive first", order: resources.DefaultOrder},
		{name: "uncertain primary transfer", order: "aiying_then_hdhive", primaryErr: errors.New("fixture transport failure")},
		{name: "primary did not submit", order: "aiying_then_hdhive", primaryErr: resources.ErrTransferNotStarted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := gapFixtureRecord("series", 1, ""), gapFixtureRecord("series", 2, "")
			s, _, _ := gapWorkerFixture(t, first, second)
			drive := &gapWorkerAiying{err: tc.primaryErr}
			aiEp, hiveEp := 1, 2
			if tc.order == resources.DefaultOrder {
				aiEp, hiveEp = 2, 1
			}
			notStarted := errors.Is(tc.primaryErr, resources.ErrTransferNotStarted)
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return tc.order },
				Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
					if tc.order == resources.DefaultOrder && !slices.Equal(q.Episodes, []int{aiEp}) {
						t.Fatal(q.Episodes)
					}
					drive.candidate = resources.TransferCandidate{Kind: "115", Season: 1, Episodes: []int{aiEp},
						Query: q, URL: "https://115.com/s/fixture"}
					return []map[string]any{{"slug": "aiying:fixture", "provider_backoff": resources.QuotaExhausted}}, nil
				},
				HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
					want := []int{hiveEp}
					if tc.order == resources.DefaultOrder || notStarted {
						want = []int{1, 2}
					}
					if !slices.Equal(q.Episodes, want) {
						t.Fatalf("fallback episodes = %v, want %v", q.Episodes, want)
					}
					single := map[string]any{"slug": "single", "eps": []int{hiveEp}}
					if tc.order == resources.DefaultOrder {
						return []map[string]any{single}, nil
					}
					return []map[string]any{
						{"slug": "overlap", "eps": []int{1, 2}},
						{"slug": "pack", "eps": []int(nil)},
						single,
					}, nil
				},
			}, drive)
			s.AttachGapAutoFill(func(_ context.Context, item map[string]any) (map[string]any, error) {
				want := "single"
				if notStarted {
					want = "overlap"
				}
				if item["slug"] != want {
					t.Fatalf("submitted %v, want %q", item["slug"], want)
				}
				return map[string]any{"transferred": true}, nil
			}, func(_ resources.Query, item map[string]any) ([]int, bool) { return item["eps"].([]int), true }, nil, nil, nil)
			run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
			if run.Limit != "" || run.Error != "" || run.halt || run.HDHive != 1 || drive.calls != 1 || run.Waiting+run.Manual != 2 {
				t.Fatalf("run=%+v aiying calls=%d", run, drive.calls)
			}
			status := gapWaiting
			if tc.primaryErr != nil && !notStarted {
				status = gapManual
			}
			st := requireGapState(t, s, first, status)
			if notStarted && st.provider != resources.HDHive {
				t.Fatal(st)
			}
			requireGapState(t, s, second, gapWaiting)
		})
	}
}

func TestGapAutoFillLimitNoticeWindows(t *testing.T) {
	ctx := context.Background()
	s, emby, now := gapWorkerFixture(t, gapFixtureRecord("series", 1, ""), gapFixtureRecord("series", 2, ""))
	cfg := defaultGapAutoFillConfig()
	quota := resources.Aiying + ":" + string(resources.QuotaExhausted)
	throttle := resources.Aiying + ":" + string(resources.RateLimited)
	drive := &gapWorkerAiying{backoff: resources.QuotaExhausted, until: now.Add(8 * time.Hour)}
	var notices int
	var transfer, failNotice bool
	router := &resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			if !transfer {
				return nil, drive.backoff
			}
			drive.candidate = resources.TransferCandidate{Query: q, Season: q.Season, Kind: "115",
				URL: "https://115.com/s/fixture", Episodes: []int{1}}
			return []map[string]any{{"slug": "aiying:fixture", "provider_backoff": drive.backoff}}, nil
		},
	}
	wire := func(s *Service) {
		s.AttachResourceRouter(router, drive)
		s.AttachGapAutoFill(nil, nil, nil, nil, func(context.Context, string) error {
			notices++
			if failNotice {
				return errors.New("notification delivery failed")
			}
			return nil
		})
	}
	wire(s)
	run := func(wantLimit string, wantNotices int) gapAutoFillRun {
		t.Helper()
		result := s.executeGapAutoFill(ctx, cfg, false)
		if result.Error != "" || result.Limit != wantLimit || notices != wantNotices {
			t.Fatalf("run = %+v, notices = %d, want limit %q and %d notices", result, notices, wantLimit, wantNotices)
		}
		return result
	}
	if result := s.executeGapAutoFill(ctx, cfg, true); !result.DryRun || notices != 0 {
		t.Fatalf("dry run = %+v, notices = %d", result, notices)
	}
	run(quota, 1)
	*now = now.Add(30 * time.Minute)
	run(quota, 1)

	// Recreate the service on the same database, as after a container restart.
	s = NewService(WithDB(s.dbReader, s.dbWriter), WithEmbyClient(emby), WithClock(func() time.Time { return *now }))
	wire(s)
	*now = now.Add(30 * time.Minute)
	run(quota, 1)
	history, err := s.gapAutoFillHistory(ctx)
	if err != nil || len(history) != 3 {
		t.Fatalf("history = %+v, err = %v", history, err)
	}

	*now = drive.until
	drive.until = time.Time{} // Quota notices use the daily suppression window.
	run(quota, 2)
	*now = now.Add(30 * time.Minute)
	run(quota, 2)
	*now = now.Add(23*time.Hour + 30*time.Minute)
	run(quota, 3)

	drive.backoff, drive.until = resources.RateLimited, now.Add(time.Hour)
	failNotice = true
	if result := run(throttle, 4); !result.NoticeError {
		t.Fatalf("notification failure missing from run: %+v", result)
	}
	history, err = s.gapAutoFillHistory(ctx)
	if err != nil || len(history) == 0 || !history[0].NoticeError {
		t.Fatalf("notification failure missing from history: %+v, err = %v", history, err)
	}
	var suppressed gapAutoFillLimitNotice
	if err := s.readGapAutoFillKV(ctx, gapAutoFillLimitNoticeKey, &suppressed); err != nil || suppressed.Reason != quota {
		t.Fatalf("failed notification changed suppression: %+v, err = %v", suppressed, err)
	}
	failNotice = false
	if result := run(throttle, 5); result.NoticeError {
		t.Fatalf("notification retry failed: %+v", result)
	}
	run(throttle, 5)
	*now = drive.until
	drive.until = now.Add(time.Hour)
	run(throttle, 6)

	transfer = true
	if result := run(throttle, 7); result.Aiying != 1 || result.Waiting != 1 || drive.calls != 1 {
		t.Fatalf("expected real transfer: %+v, calls = %d", result, drive.calls)
	}
	transfer = false
	run(throttle, 8)
	run(throttle, 8)

	local := now.In(time.FixedZone("Asia/Shanghai", 8*3600))
	drive.backoff = resources.MonthlyQuotaExhausted
	drive.until = time.Date(local.Year(), local.Month()+1, 1, 0, 5, 0, 0, local.Location())
	monthly := resources.Aiying + ":" + string(drive.backoff)
	run(monthly, 9)
	*now = now.AddDate(0, 0, 1)
	run(monthly, 9)
	*now = drive.until.Add(-time.Second)
	run(monthly, 9)

	t.Run("limit with a search error", func(t *testing.T) {
		s, _, now := gapWorkerFixture(t, gapFixtureRecord("series", 1, ""))
		s.AttachResourceRouter(&resources.MultiSourceRouter{
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return nil, resources.PointsExceeded
			},
			Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
				return nil, resources.Failed
			},
		}, nil)
		var notices int
		s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
			t.Fatal("failed search attempted a transfer")
			return nil, nil
		}, func(resources.Query, map[string]any) ([]int, bool) { return nil, false }, nil, nil, func(context.Context, string) error {
			notices++
			return nil
		})
		for i := 0; i < 3; i++ {
			result := s.executeGapAutoFill(ctx, cfg, false)
			if result.Limit != "hdhive:points_exceeded" || result.Error == "" || result.NoticeError ||
				result.Aiying+result.HDHive+result.Waiting+result.Manual != 0 || notices != 1 {
				t.Fatalf("run %d = %+v, notices = %d", i+1, result, notices)
			}
			*now = now.Add(30 * time.Minute)
		}
	})

	t.Run("expired short rate limit does not suppress until midnight", func(t *testing.T) {
		s, _, now := gapWorkerFixture(t, gapFixtureRecord("series", 1, ""))
		shortDrive := &gapWorkerAiying{backoff: resources.RateLimited, until: now.Add(-time.Second)}
		s.AttachResourceRouter(&resources.MultiSourceRouter{
			Order: func(context.Context) string { return "aiying_only" },
			Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
				return nil, resources.RateLimited
			},
		}, shortDrive)
		var notices int
		s.AttachGapAutoFill(nil, nil, nil, nil, func(context.Context, string) error {
			notices++
			return nil
		})
		for i := 1; i <= 2; i++ {
			result := s.executeGapAutoFill(ctx, cfg, false)
			if result.Limit != throttle || result.NoticeError || notices != i {
				t.Fatalf("run %d = %+v, notices = %d", i, result, notices)
			}
			*now = now.Add(10 * time.Minute)
		}
		var saved gapAutoFillLimitNotice
		if err := s.readGapAutoFillKV(ctx, gapAutoFillLimitNoticeKey, &saved); err != nil || !saved.SuppressUntil.IsZero() {
			t.Fatalf("expired rate limit must not persist midnight suppression: %+v err=%v", saved, err)
		}
	})
}

func TestGapAutoFillRunEndpointProtectsReentryAndJoinsOnShutdown(t *testing.T) {
	s, _, _ := gapWorkerFixture(t, gapFixtureRecord("series", 1, ""))
	started, stopped := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	s.AttachResourceRouter(&resources.MultiSourceRouter{Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(ctx context.Context, _ resources.Query) ([]map[string]any, error) {
			attempts.Add(1)
			close(started)
			<-ctx.Done()
			close(stopped)
			return nil, ctx.Err()
		},
	}, nil)
	s.StartGapAutoFillWorker(context.Background())
	defer s.StopGapAutoFillWorker()
	r := s.Routes()
	request := func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
		return rec
	}
	if rec := request("/api/gaps/auto-fill/config", `{"interval_minutes":9}`); rec.Code != 400 {
		t.Fatal(rec.Body.String())
	}
	if rec := request("/api/gaps/auto-fill/run", `{"dry_run":true}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"dry_run":true`) {
		t.Fatal(rec.Body.String())
	}
	if rec := request("/api/gaps/auto-fill/run", `{}`); rec.Code != 202 {
		t.Fatal(rec.Body.String())
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("manual run did not start")
	}
	if rec := request("/api/gaps/auto-fill/run", `{}`); rec.Code != 409 {
		t.Fatal(rec.Body.String())
	}
	s.StopGapAutoFillWorker()
	select {
	case <-stopped:
	default:
		t.Fatal("stop returned before search exited")
	}
	if attempts.Load() != 1 {
		t.Fatal(attempts.Load())
	}
	if _, _, err := s.beginGapAutoFillRun(); !errors.Is(err, ErrDependencyNotConfigured) {
		t.Fatal(err)
	}
}

type workerFBZ struct{ requests int }

func (f *workerFBZ) FBZMissingSummary(context.Context) (emby.FBZMissingSummary, error) {
	f.requests++
	return emby.FBZMissingSummary{}, nil
}

func (f *workerFBZ) FBZMissingPage(context.Context, string) (emby.FBZMissingPage, error) {
	f.requests++
	return emby.FBZMissingPage{Items: []emby.FBZMissingEpisode{
		{SeriesID: "fbz1", SeriesTitle: "剧名", SeriesStatus: "Ended", Season: 1, Episode: 1, Status: "missing"},
		{SeriesID: "fbz1", SeriesTitle: "剧名", SeriesStatus: "Ended", Season: 1, Episode: 2, Status: "unaired"},
	}}, nil
}

func (f *workerFBZ) FBZSeriesTMDBID(context.Context, string) (int, error) {
	f.requests++
	return 207347, nil
}

func TestGapAutoFillNativePreviewAndArrivalDuringReceipt(t *testing.T) {
	ctx := context.Background()
	s, _, _ := gapWorkerFixture(t)
	fbz := &workerFBZ{}
	s.fbz = fbz
	if err := s.saveGapSettings(ctx, map[string]any{"gap_data_source": fbzNative}); err != nil {
		t.Fatal(err)
	}
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			if q.TMDBID != 207347 || q.SeriesID != "fbz1" || fmt.Sprint(q.Episodes) != "[1]" {
				t.Fatal(q)
			}
			return []map[string]any{{"slug": "x"}}, nil
		},
	}, nil)
	s.AttachGapAutoFill(func(ctx context.Context, _ map[string]any) (map[string]any, error) {
		if err := s.GapEpisodeAdded(ctx, "fbz1", 1, 1); err != nil {
			t.Fatal(err)
		}
		return map[string]any{"transferred": true}, nil
	}, func(resources.Query, map[string]any) ([]int, bool) { return []int{1}, true }, nil, nil, nil)
	cfg := defaultGapAutoFillConfig()
	run := s.executeGapAutoFill(ctx, cfg, true)
	if run.Error != errGapCacheEmpty.Error() || fbz.requests != 0 {
		t.Fatal(run, fbz.requests)
	}
	if _, _, _, err := s.rawFBZGaps(ctx, false); err != nil {
		t.Fatal(err)
	}
	run = s.executeGapAutoFill(ctx, cfg, true)
	if run.Eligible != 1 || fbz.requests != 2 || !run.DryRun {
		t.Fatal(run, fbz.requests)
	}
	run = s.executeGapAutoFill(ctx, cfg, false)
	if run.HDHive != 1 || run.Waiting != 0 || run.Completed != 1 || fbz.requests != 3 {
		t.Fatal(run, fbz.requests)
	}
	requireGapState(t, s, gapFixtureRecord("fbz1", 1, ""), gapCompleted)
	if rows, _, _, err := s.fbzGaps(ctx, true); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func TestGapAutoFillHistoryKeepsLatestHundred(t *testing.T) {
	s, _, _ := gapWorkerFixture(t)
	ctx := context.Background()
	for i := range 103 {
		if err := s.recordGapAutoFillRun(ctx, gapAutoFillRun{Series: i}); err != nil {
			t.Fatal(err)
		}
	}
	history, err := s.gapAutoFillHistory(ctx)
	if err != nil || len(history) != 100 || history[0].Series != 102 || history[99].Series != 3 {
		t.Fatal(len(history), err)
	}
}

func TestGapAutoFillPreservesPartialAiyingBackoffAfterFiltering(t *testing.T) {
	ctx := context.Background()
	for _, reason := range []resources.Code{resources.QuotaExhausted, resources.RateLimited} {
		for _, usable := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/usable=%t", reason, usable), func(t *testing.T) {
				first, later := gapFixtureRecord("first", 1, ""), gapFixtureRecord("later", 1, "")
				s, _, _ := gapWorkerFixture(t, first, later)
				drive := &gapWorkerAiying{candidate: resources.TransferCandidate{
					Kind: "115", Season: 1, Episodes: []int{1}, URL: "https://115.com/s/fixture",
				}}
				var primary, fallback int
				s.AttachResourceRouter(&resources.MultiSourceRouter{
					Order: func(context.Context) string { return "aiying_then_hdhive" },
					Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
						primary++
						drive.candidate.Query = q
						items := []map[string]any{{"slug": "aiying:expired", "provider_backoff": reason}}
						if usable {
							items = append(items, map[string]any{"slug": "aiying:fixture"})
						}
						return items, nil
					},
					HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
						fallback++
						return nil, resources.NoMatch
					},
				}, drive)
				s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
					t.Fatal("HDHive returned no transfer candidate")
					return nil, nil
				}, func(resources.Query, map[string]any) ([]int, bool) { return nil, false }, nil, nil, nil)
				run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
				wantFallback := 2
				if usable {
					wantFallback = 1
				}
				if run.Limit != "" || run.halt || run.NoResource != 0 || run.Error != "" || primary != 2 ||
					fallback != wantFallback || run.ProviderIssues[resources.Aiying] != reason {
					t.Fatalf("run=%+v primary=%d fallback=%d", run, primary, fallback)
				}
				if usable {
					requireGapState(t, s, first, gapWaiting)
				} else {
					requireGapState(t, s, first, "")
				}
				requireGapState(t, s, later, "")
			})
		}
	}
}

func TestGapAutoFillMixedHDHiveDryRunRequiresLiveAiying(t *testing.T) {
	ctx := context.Background()
	row := gapFixtureRecord("show", 1, "")
	for _, order := range []string{resources.DefaultOrder, "aiying_then_hdhive"} {
		t.Run(order, func(t *testing.T) {
			s, emby, _ := gapWorkerFixture(t, row)
			probe := &flakyGapEmby{fakeEmby: emby}
			s.emby = probe
			drive := &gapWorkerAiying{unavailable: true}
			searches := 0
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				Order: func(context.Context) string { return order },
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
					searches++
					return nil, resources.NoMatch
				},
				HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
					t.Fatal("HDHive dry-run source issued a search")
					return nil, nil
				},
			}, drive)
			s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
				t.Fatal("HDHive dry-run source tried to transfer")
				return nil, nil
			}, func(resources.Query, map[string]any) ([]int, bool) { return nil, false }, func(context.Context) bool { return true }, nil, nil)
			cfg := defaultGapAutoFillConfig()
			run := s.executeGapAutoFill(ctx, cfg, false)
			history, err := s.gapAutoFillHistory(ctx)
			if !run.DryRun || run.Eligible != 1 || run.Error != "" || err != nil || len(history) != 0 ||
				searches != 0 || len(probe.checked) != 0 || drive.calls != 0 {
				t.Fatalf("run=%+v history=%+v err=%v searches=%d inventory=%v", run, history, err, searches, probe.checked)
			}
			requireGapState(t, s, row, "")
			drive.unavailable = false
			run = s.executeGapAutoFill(ctx, cfg, false)
			if run.DryRun || run.NoResource != 1 || searches != 1 || len(probe.checked) != 1 {
				t.Fatalf("live alternate was skipped: run=%+v searches=%d inventory=%v", run, searches, probe.checked)
			}
			requireGapState(t, s, row, gapNoResource)
		})
	}
}

func TestGapAutoFillBackoffRequiresAnActualSearchResult(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		hdhive, aiying resources.Code
		backoff        bool
	}{
		{hdhive: resources.Disabled, aiying: resources.Disabled},
		{hdhive: resources.Unauthorized, aiying: resources.Disabled},
		{hdhive: resources.Unauthorized, aiying: resources.Unauthorized},
		{hdhive: resources.Unauthorized, aiying: resources.NoMatch, backoff: true},
		{hdhive: resources.PointsExceeded, aiying: resources.Disabled, backoff: true},
	} {
		t.Run(string(tt.hdhive)+"/"+string(tt.aiying), func(t *testing.T) {
			row := gapFixtureRecord("show", 1, "2020-01-01")
			s, _, now := gapWorkerFixture(t, row)
			s.AttachResourceRouter(&resources.MultiSourceRouter{
				HDHive: func(context.Context, resources.Query) ([]map[string]any, error) { return nil, tt.hdhive },
				Aiying: func(context.Context, resources.Query) ([]map[string]any, error) { return nil, tt.aiying },
			}, nil)
			s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
				t.Fatal("no candidate was offered for transfer")
				return nil, nil
			}, func(resources.Query, map[string]any) ([]int, bool) { return nil, false }, nil, nil, nil)
			run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
			if run.Error != "" || run.Eligible != 1 {
				t.Fatal(run)
			}
			if tt.backoff {
				state := requireGapState(t, s, row, gapNoResource)
				if run.NoResource != 1 || state.until != now.Add(72*time.Hour).Unix() {
					t.Fatal(run, state)
				}
			} else {
				if run.NoResource != 0 {
					t.Fatal(run)
				}
				requireGapState(t, s, row, "")
			}
		})
	}
}

type flakyGapEmby struct {
	*fakeEmby
	checked      []string
	failedSeries string
}

func (e *flakyGapEmby) ListItems(ctx context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	e.checked = append(e.checked, q.SeriesID)
	if q.SeriesID == e.failedSeries {
		return nil, context.DeadlineExceeded
	}
	return e.fakeEmby.ListItems(ctx, q)
}

func TestGapAutoFillInventoryFailureSkipsOnlyAffectedSeries(t *testing.T) {
	ctx := context.Background()
	first, later := gapFixtureRecord("first", 1, ""), gapFixtureRecord("later", 1, "")
	s, emby, _ := gapWorkerFixture(t, first, later)
	probe := &flakyGapEmby{fakeEmby: emby, failedSeries: first.SeriesID}
	s.emby = probe
	var searched []string
	s.AttachResourceRouter(&resources.MultiSourceRouter{Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
		searched = append(searched, q.SeriesID)
		return nil, resources.NoMatch
	}}, nil)
	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.Error != "" || run.NoResource != 1 || strings.Join(probe.checked, ",") != "first,later" ||
		strings.Join(searched, ",") != "later" {
		t.Fatalf("run=%+v checks=%v searches=%v", run, probe.checked, searched)
	}
	history, err := s.gapAutoFillHistory(ctx)
	expected := gapAutoFillLibraryCheckFailure{SeriesID: first.SeriesID, Reason: "inventory_check_timeout"}
	if err != nil || len(history) != 1 || len(history[0].LibraryCheckFailures) != 1 || history[0].LibraryCheckFailures[0] != expected {
		t.Fatalf("history=%+v err=%v", history, err)
	}
	requireGapState(t, s, first, "")
	requireGapState(t, s, later, gapNoResource)
}

func TestGapAutoFillInsufficientPointsSkipsPaidContinuesFreeAndAvoidsManual(t *testing.T) {
	ctx := context.Background()
	show1 := gapFixtureRecord("a_show", 1, "2026-12-18")
	show2 := gapFixtureRecord("b_show", 1, "2020-01-01") // Ended show: must get 4h cooldown, NOT 72h!
	s, _, now := gapWorkerFixture(t, show1, show2)

	var attempted []string
	var notices []string
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			if q.SeriesID == "a_show" {
				return []map[string]any{
					{"slug": "paid-1", "unlock_points": 4, "unlock_points_known": true, "eps": []int{1}},
					{"slug": "paid-2", "unlock_points": 6, "unlock_points_known": true, "eps": []int{1}},
					{"slug": "unknown-1", "unlock_points": 0, "unlock_points_known": false, "eps": []int{1}},
					{"slug": "free-1", "unlock_points": 0, "unlock_points_known": true, "eps": []int{1}},
				}, nil
			}
			return []map[string]any{
				{"slug": "paid-3", "unlock_points": 5, "unlock_points_known": true, "eps": []int{1}},
			}, nil
		},
	}, nil)
	s.AttachGapAutoFill(func(_ context.Context, item map[string]any) (map[string]any, error) {
		slug, _ := item["slug"].(string)
		attempted = append(attempted, slug)
		if slug == "paid-1" {
			return nil, resources.ErrHDHiveInsufficientPoints
		}
		if slug == "free-1" {
			return map[string]any{"transferred": true}, nil
		}
		t.Fatalf("unexpected transfer attempt for %q", slug)
		return nil, nil
	}, func(_ resources.Query, item map[string]any) ([]int, bool) {
		return item["eps"].([]int), true
	}, nil, nil, func(_ context.Context, msg string) error {
		notices = append(notices, msg)
		return nil
	})

	run := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run.HDHive != 1 || run.Waiting != 1 || run.NoResource != 1 || run.Manual != 0 ||
		run.Limit != "hdhive:insufficient_points" || run.ProviderIssues[resources.HDHive] != resources.InsufficientPoints {
		t.Fatalf("unexpected run=%+v", run)
	}
	if strings.Join(attempted, ",") != "paid-1,free-1" {
		t.Fatalf("attempted transfers=%v want [paid-1 free-1]", attempted)
	}
	requireGapState(t, s, show1, gapWaiting)
	st2 := requireGapState(t, s, show2, gapNoResource)
	if st2.detail != "影巢积分不足" || st2.until != now.Add(4*time.Hour).Unix() {
		t.Fatalf("ended show2 should use 4h insufficient-points cooldown (not 72h), got state=%+v", st2)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "0 集需人工核对") || !strings.Contains(notices[0], "影巢积分不足") {
		t.Fatalf("unexpected notices=%v", notices)
	}

	// Verify failed paid slug left no durable transfer mark behind.
	marks, err := s.ListTransferMarks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range marks {
		if m.ResourceKey == hdhiveGapKey("paid-1") {
			t.Fatalf("failed insufficient-points candidate retained mark: %+v", m)
		}
	}

	// Verify an untyped post-submission error whose message mentions "积分不足" MUST stay manual_required.
	t.Run("untyped post-submission error keeps manual_required protection", func(t *testing.T) {
		row := gapFixtureRecord("post_submit", 1, "2026-12-18")
		s2, _, _ := gapWorkerFixture(t, row)
		s2.AttachResourceRouter(&resources.MultiSourceRouter{
			Order: func(context.Context) string { return "hdhive_only" },
			HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
				return []map[string]any{{"slug": "post-1", "unlock_points": 0, "unlock_points_known": true, "eps": []int{1}}}, nil
			},
		}, nil)
		s2.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
			return nil, errors.New("115 转存异常：目录名 积分不足 HTTP 402")
		}, func(_ resources.Query, item map[string]any) ([]int, bool) {
			return item["eps"].([]int), true
		}, nil, nil, nil)
		run2 := s2.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
		if run2.Manual != 1 {
			t.Fatalf("untyped post-submission error must preserve manual_required, got run=%+v", run2)
		}
		requireGapState(t, s2, row, gapManual)
	})
}

func TestGapAutoFillHaltReconcilesWaitingWithoutAdvancingCursorOrQuota(t *testing.T) {
	ctx := context.Background()
	s1 := gapFixtureRecord("a_trigger_halt", 1, "2026-12-18")
	s2 := gapFixtureRecord("b_unsearched", 1, "2026-12-18")
	s3 := gapFixtureRecord("c_waiting_arrived", 1, "2026-12-18")
	s, emby, now := gapWorkerFixture(t, s1, s2, s3)

	// Mark s3 as waiting_library AND already present in Emby so it must reconcile even when halted
	// and even when MaxSeriesPerRun=1 was already consumed by s1.
	if _, err := s.setGapAutoFillStates(ctx, map[gapEpisodeKey]gapAutoFillState{
		episodeKey(s3): {status: gapWaiting, provider: resources.HDHive, until: now.Add(6 * time.Hour).Unix()},
	}, false); err != nil {
		t.Fatal(err)
	}
	emby.items = []EmbyMediaItem{{ID: "ep-c1", SeriesID: "c_waiting_arrived", LibraryID: "c_waiting_arrived", Type: "Episode", ParentIndexNumber: 1, IndexNumber: 1}}

	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			return nil, resources.RateLimited
		},
	}, nil)
	s.AttachGapAutoFill(func(context.Context, map[string]any) (map[string]any, error) {
		return nil, resources.ErrTransferNotStarted
	}, func(resources.Query, map[string]any) ([]int, bool) { return nil, false }, nil, nil, nil)

	cfg := defaultGapAutoFillConfig()
	cfg.MaxSeriesPerRun = 1
	run := s.executeGapAutoFill(ctx, cfg, false)
	if run.Limit != "hdhive:rate_limited" {
		t.Fatalf("expected rate_limited halt, got run=%+v", run)
	}
	if run.Series != 1 || run.Eligible != 1 || run.Completed != 1 {
		t.Fatalf("expected Series=1 Eligible=1 Completed=1 (s2 untouched, s3 reconciled), got run=%+v", run)
	}
	if s.autoFill.cursor != "a_trigger_halt" {
		t.Fatalf("cursor must stop at halted series a_trigger_halt, got %q", s.autoFill.cursor)
	}
	requireGapState(t, s, s2, "")
	requireGapState(t, s, s3, gapCompleted)
}

func TestGapAutoFillHDHivePassesTargetEpisodesAndReusesOngoingSlugForNewEpisodes(t *testing.T) {
	ctx := context.Background()
	e13 := gapFixtureRecord("xinsu", 13, "2026-12-18")
	e14 := gapFixtureRecord("xinsu", 14, "2026-12-18")
	s, emby, now := gapWorkerFixture(t, e13, e14)

	// S01E01..E12 are already present in Emby.
	for ep := 1; ep <= 12; ep++ {
		emby.items = append(emby.items, EmbyMediaItem{
			ID: fmt.Sprintf("ep-%d", ep), SeriesID: "xinsu", LibraryID: "xinsu",
			Type: "Episode", ParentIndexNumber: 1, IndexNumber: ep,
		})
	}

	availableMaxEp := 14
	var receivedTargets [][]int
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			eps := make([]int, availableMaxEp)
			for i := range eps {
				eps[i] = i + 1
			}
			return []map[string]any{{"slug": "ongoing-xinsu-slug", "eps": eps}}, nil
		},
	}, nil)
	s.AttachGapAutoFill(func(_ context.Context, item map[string]any) (map[string]any, error) {
		season, _ := item["target_season"].(int)
		eps, _ := item["target_episodes"].([]int)
		if season != 1 {
			t.Fatalf("expected target_season=1, got %v", item["target_season"])
		}
		receivedTargets = append(receivedTargets, slices.Clone(eps))
		return map[string]any{"transferred": true}, nil
	}, func(_ resources.Query, item map[string]any) ([]int, bool) {
		return item["eps"].([]int), true
	}, nil, nil, nil)

	// Run 1: transfers [13, 14] from cumulative 1..14 share.
	run1 := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run1.HDHive != 1 || len(receivedTargets) != 1 || !slices.Equal(receivedTargets[0], []int{13, 14}) {
		t.Fatalf("run1=%+v targets=%v", run1, receivedTargets)
	}

	// After cooldown expires before E13/E14 arrive, the same slug MUST NOT be re-transferred for [13, 14].
	*now = now.Add(7 * time.Hour)
	run2 := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run2.HDHive != 0 || len(receivedTargets) != 1 {
		t.Fatalf("same slug should not re-transfer [13,14]: run2=%+v targets=%v", run2, receivedTargets)
	}

	// Now E13 & E14 arrive in library, E15 & E16 air, and uploader updates the same slug to 1..16.
	for _, ep := range []int{13, 14} {
		emby.items = append(emby.items, EmbyMediaItem{
			ID: fmt.Sprintf("ep-%d", ep), SeriesID: "xinsu", LibraryID: "xinsu",
			Type: "Episode", ParentIndexNumber: 1, IndexNumber: ep,
		})
	}
	e15 := gapFixtureRecord("xinsu", 15, "2026-12-19")
	e16 := gapFixtureRecord("xinsu", 16, "2026-12-19")
	if err := s.store.ReplaceGapRecords(ctx, []GapRecord{e13, e14, e15, e16}); err != nil {
		t.Fatal(err)
	}
	availableMaxEp = 16
	*now = now.Add(time.Hour)

	run3 := s.executeGapAutoFill(ctx, defaultGapAutoFillConfig(), false)
	if run3.HDHive != 1 || len(receivedTargets) != 2 || !slices.Equal(receivedTargets[1], []int{15, 16}) {
		t.Fatalf("expected updated ongoing slug to transfer [15,16]: run3=%+v targets=%v", run3, receivedTargets)
	}
	marks, err := s.ListTransferMarks(ctx)
	if err != nil || len(marks) != 1 || !slices.Equal(marks[0].EpisodeNumbers, []int{13, 14, 15, 16}) {
		t.Fatalf("expected single merged mark [13 14 15 16], got marks=%+v err=%v", marks, err)
	}
}
