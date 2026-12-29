package subscription

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
)

func TestListContentsSortAndTieBreaker(t *testing.T) {
	ctx := context.Background()
	svc, router, mgr := newTestService(t)

	// Create 4 synthetic active subscriptions, then set deterministic timestamps to test
	// latest-updated descending order, same-timestamp id DESC tie-breaking, and sort modes.
	a, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Synthetic Charlie",
		MediaType: "tv",
		TMDBID:    91001,
		Season:    1,
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatalf("create a: %v", err)
	}
	b, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Synthetic Alpha",
		MediaType: "tv",
		TMDBID:    91002,
		Season:    1,
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatalf("create b: %v", err)
	}
	c, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Synthetic Bravo",
		MediaType: "movie",
		TMDBID:    91003,
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatalf("create c: %v", err)
	}
	d, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Synthetic Delta",
		MediaType: "tv",
		TMDBID:    91004,
		Season:    1,
		Status:    StatusPaused,
	})
	if err != nil {
		t.Fatalf("create d: %v", err)
	}

	updates := []struct {
		id        int64
		createdAt string
		updatedAt string
		matchedAt string
	}{
		{a.ID, "2026-12-01T00:00:00Z", "2026-12-10T10:00:00Z", "2026-12-05T00:00:00Z"},
		{b.ID, "2026-12-02T00:00:00Z", "2026-12-10T10:00:00Z", ""},
		{c.ID, "2026-12-03T00:00:00Z", "2026-12-12T10:00:00Z", "2026-12-11T00:00:00Z"},
		{d.ID, "2026-12-04T00:00:00Z", "2026-12-08T10:00:00Z", "2026-12-12T00:00:00Z"},
	}
	for _, u := range updates {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
			`UPDATE content_subscriptions SET created_at = ?, updated_at = ?, last_matched_at = ? WHERE id = ?`,
			u.createdAt, u.updatedAt, u.matchedAt, u.id,
		); err != nil {
			t.Fatalf("seed timestamps for id=%d: %v", u.id, err)
		}
	}

	wantOrder := func(t *testing.T, res *ContentListResult, wantIDs ...int64) {
		t.Helper()
		if len(res.Items) != len(wantIDs) {
			t.Fatalf("got %d items, want %d", len(res.Items), len(wantIDs))
		}
		for i, id := range wantIDs {
			if res.Items[i].ID != id {
				t.Fatalf("index %d: got id=%d (%s), want id=%d", i, res.Items[i].ID, res.Items[i].Title, id)
			}
		}
	}

	t.Run("default updated_desc with id DESC tie-breaker", func(t *testing.T) {
		res, err := svc.ListContents(ctx, ContentFilter{Status: StatusActive})
		if err != nil {
			t.Fatalf("ListContents: %v", err)
		}
		if res.Sort != SortUpdatedDesc {
			t.Fatalf("got sort=%q, want %q", res.Sort, SortUpdatedDesc)
		}
		// c has newest updated_at (Dec 12); a and b tie on Dec 10 so higher id (b) comes before a.
		wantOrder(t, res, c.ID, b.ID, a.ID)
	})

	t.Run("explicit sort modes", func(t *testing.T) {
		resCreated, err := svc.ListContents(ctx, ContentFilter{Sort: SortCreatedDesc})
		if err != nil {
			t.Fatalf("created_desc: %v", err)
		}
		wantOrder(t, resCreated, d.ID, c.ID, b.ID, a.ID)

		resUpdatedAsc, err := svc.ListContents(ctx, ContentFilter{Sort: SortUpdatedAsc})
		if err != nil {
			t.Fatalf("updated_asc: %v", err)
		}
		// d (Dec 8), then b/a tie on Dec 10 with id DESC tie-breaker -> b before a, then c (Dec 12).
		wantOrder(t, resUpdatedAsc, d.ID, b.ID, a.ID, c.ID)

		resMatched, err := svc.ListContents(ctx, ContentFilter{Sort: SortMatchedDesc})
		if err != nil {
			t.Fatalf("matched_desc: %v", err)
		}
		// d (Dec 12), c (Dec 11), a (Dec 05), b ('')
		wantOrder(t, resMatched, d.ID, c.ID, a.ID, b.ID)

		resTitle, err := svc.ListContents(ctx, ContentFilter{Sort: SortTitleAsc})
		if err != nil {
			t.Fatalf("title_asc: %v", err)
		}
		// Alpha (b), Bravo (c), Charlie (a), Delta (d)
		wantOrder(t, resTitle, b.ID, c.ID, a.ID, d.ID)
	})

	t.Run("invalid and injection-like sort falls back to updated_desc via HTTP and store", func(t *testing.T) {
		badSorts := []string{
			"invalid_sort",
			"updated_at DESC; DROP TABLE content_subscriptions;--",
			"1; SELECT 1",
		}
		for _, bad := range badSorts {
			res, err := svc.ListContents(ctx, ContentFilter{Status: StatusActive, Sort: bad})
			if err != nil {
				t.Fatalf("ListContents(%q): %v", bad, err)
			}
			if res.Sort != SortUpdatedDesc {
				t.Fatalf("ListContents(%q): got sort=%q want %q", bad, res.Sort, SortUpdatedDesc)
			}
			wantOrder(t, res, c.ID, b.ID, a.ID)

			rec := doSubReq(t, router, http.MethodGet, "/api/subscription-center/contents?status=active&sort=bogus_order", nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("HTTP GET contents status=%d body=%s", rec.Code, rec.Body.String())
			}
			var payload struct {
				Status string            `json:"status"`
				Sort   string            `json:"sort"`
				Data   ContentListResult `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if payload.Sort != SortUpdatedDesc || payload.Data.Sort != SortUpdatedDesc {
				t.Fatalf("HTTP fallback sort=%q data.sort=%q, want %q", payload.Sort, payload.Data.Sort, SortUpdatedDesc)
			}
			wantOrder(t, &payload.Data, c.ID, b.ID, a.ID)
		}
	})
}

func TestRoutinePollingDoesNotChurnUpdatedAtWhileRealUpdatesBubbleTop(t *testing.T) {
	ctx := context.Background()
	curTime := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	svc, _, _ := newTestService(t, WithNowFunc(func() time.Time { return curTime }))

	// Create two active TV subscriptions at T0 and T0+1h.
	older, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Synthetic Older Series",
		MediaType: "tv",
		TMDBID:    92001,
		Season:    1,
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatalf("create older: %v", err)
	}
	curTime = curTime.Add(time.Hour)
	newer, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Synthetic Newer Series",
		MediaType: "tv",
		TMDBID:    92002,
		Season:    1,
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatalf("create newer: %v", err)
	}
	olderInitialUpdated := older.UpdatedAt

	// Configure routine auto-runner where library reports no new episodes yet and search has no match.
	presentEpisodes := []int{}
	totalEpisodes := 0
	svc.autoHandlers = AutoRunnerHandlers{
		SeasonInventory: func(context.Context, int64, int) (SeasonInventory, error) {
			return SeasonInventory{
				Present: append([]int(nil), presentEpisodes...),
				Aired:   []int{1},
				Total:   totalEpisodes,
			}, nil
		},
	}
	svc.resourceSearcher = func(context.Context, resources.Query) resources.Result {
		return resources.Result{AttemptedProviders: []string{"aiying"}, Reasons: map[string]resources.Code{"aiying": resources.Code("no_match")}}
	}

	// 1. Routine poll at T0+3h with no episode change and no match must NOT bump older.UpdatedAt.
	curTime = curTime.Add(2 * time.Hour)
	cfg := AutoRunnerConfig{Enabled: true, IntervalMinutes: 30, MaxPerRun: 10, CooldownMinutes: 120}
	if err := svc.runContentOnce(ctx, older.ID, cfg); err != nil {
		t.Fatalf("routine runContentOnce: %v", err)
	}
	gotOlder, err := svc.GetContent(ctx, older.ID)
	if err != nil {
		t.Fatalf("GetContent older: %v", err)
	}
	if gotOlder.UpdatedAt != olderInitialUpdated {
		t.Fatalf("routine no-match poll churned updated_at: got %q, want %q", gotOlder.UpdatedAt, olderInitialUpdated)
	}
	if gotOlder.LastCheckedAt == "" {
		t.Fatalf("expected last_checked_at to be recorded on routine poll")
	}

	// 2. Zero-match or error RecordSearchOutcome must also preserve updated_at.
	curTime = curTime.Add(time.Hour)
	if err := svc.RecordMatchOutcome(ctx, older.ID, 0, "temporary error"); err != nil {
		t.Fatalf("RecordMatchOutcome error: %v", err)
	}
	gotOlder, _ = svc.GetContent(ctx, older.ID)
	if gotOlder.UpdatedAt != olderInitialUpdated {
		t.Fatalf("failed search outcome churned updated_at: got %q, want %q", gotOlder.UpdatedAt, olderInitialUpdated)
	}

	// Ordering still keeps newer ahead of older.
	listBefore, err := svc.ListContents(ctx, ContentFilter{Status: StatusActive})
	if err != nil {
		t.Fatalf("ListContents before update: %v", err)
	}
	if len(listBefore.Items) != 2 || listBefore.Items[0].ID != newer.ID {
		t.Fatalf("expected newer (%d) first after no-op poll, got %+v", newer.ID, listBefore.Items)
	}

	// 3. Real new episode arrives in library -> inspectSubscription updates updated_at and bubbles older to the top.
	curTime = curTime.Add(time.Hour)
	presentEpisodes = []int{1}
	totalEpisodes = 12
	if _, err := svc.inspectSubscription(ctx, *gotOlder); err != nil {
		t.Fatalf("inspectSubscription with new episode: %v", err)
	}
	gotOlder, _ = svc.GetContent(ctx, older.ID)
	if gotOlder.UpdatedAt == olderInitialUpdated {
		t.Fatalf("expected updated_at to advance when downloaded episodes changed")
	}
	listAfterEp, err := svc.ListContents(ctx, ContentFilter{Status: StatusActive})
	if err != nil {
		t.Fatalf("ListContents after episode arrival: %v", err)
	}
	if len(listAfterEp.Items) != 2 || listAfterEp.Items[0].ID != older.ID {
		t.Fatalf("expected older (%d) to bubble to top after episode arrival, got %+v", older.ID, listAfterEp.Items)
	}

	// 4. Positive match via RecordMatchOutcome updates updated_at and bubbles newer back to the top.
	curTime = curTime.Add(time.Hour)
	if err := svc.RecordMatchOutcome(ctx, newer.ID, 1, ""); err != nil {
		t.Fatalf("RecordMatchOutcome positive: %v", err)
	}
	listAfterMatch, err := svc.ListContents(ctx, ContentFilter{Status: StatusActive})
	if err != nil {
		t.Fatalf("ListContents after match: %v", err)
	}
	if len(listAfterMatch.Items) != 2 || listAfterMatch.Items[0].ID != newer.ID {
		t.Fatalf("expected newer (%d) to bubble to top after positive match, got %+v", newer.ID, listAfterMatch.Items)
	}
}
