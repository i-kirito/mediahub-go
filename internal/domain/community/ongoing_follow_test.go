package community

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
)

type stubOngoingTV struct {
	progress map[int64]*TVSeasonProgress
}

func (s *stubOngoingTV) TVSeasonProgress(_ context.Context, tmdbID int64, _ int) (*TVSeasonProgress, error) {
	return s.progress[tmdbID], nil
}

type stubOngoingEpisodes struct {
	present map[int64][]int
}

func (s *stubOngoingEpisodes) PresentSeasonEpisodes(_ context.Context, tmdbID int64, _ int) ([]int, error) {
	return append([]int(nil), s.present[tmdbID]...), nil
}

func TestOngoingTVTransitionsToFollowingExemptFromOverdueAndAutoCompletesWhenEnded(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()

	tvStub := &stubOngoingTV{progress: map[int64]*TVSeasonProgress{
		279405: {
			SeriesStatus:      "Returning Series",
			SeasonNumber:      1,
			TotalEpisodes:     30,
			AiredEpisodes:     []int{1, 2, 3, 4, 5, 6, 7, 8},
			HasFutureEpisodes: true,
			IsEnded:           false,
		},
		99001: {
			// Returning series overall (e.g. awaiting S5), but S1 (8 eps) is completely aired & present.
			SeriesStatus:      "Returning Series",
			SeasonNumber:      1,
			TotalEpisodes:     8,
			AiredEpisodes:     []int{1, 2, 3, 4, 5, 6, 7, 8},
			HasFutureEpisodes: false,
			IsEnded:           false,
		},
	}}
	epStub := &stubOngoingEpisodes{present: map[int64][]int{
		279405: {1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
		99001:  {1, 2, 3, 4, 5, 6, 7, 8},
	}}
	s.AttachOngoingFollow(tvStub, epStub)

	oldCreated := formatSQLiteTime(now.Add(-48 * time.Hour))
	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, request_type, created_at, updated_at)
		VALUES
		  (279405, 'tv', '心诉', '2026', 7, 1, 'new', ?, ?),
		  (99001, 'tv', '老剧第一季', '2020', 7, 1, 'new', ?, ?)`,
		oldCreated, oldCreated, oldCreated, oldCreated)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Ongoing season enters RequestStatusFollowing (8) instead of Completed (2).
	if !s.completeRequestInLibrary(ctx, MediaRequest{TMDBID: 279405, Season: 1, MediaType: "tv", Title: "心诉", Status: 7}, &LibraryLink{ItemID: "ser-1", Exists: true}, "library_sweep") {
		t.Fatal("expected ongoing TV ticket to transition")
	}
	req1, ok := s.findRequestByTMDBSeason(ctx, 279405, 1)
	if !ok || req1.Status != RequestStatusFollowing {
		t.Fatalf("ongoing TV status = %+v, want RequestStatusFollowing (8)", req1)
	}

	// 2. Complete earlier season of a returning series closes cleanly to Completed (2).
	if !s.completeRequestInLibrary(ctx, MediaRequest{TMDBID: 99001, Season: 1, MediaType: "tv", Title: "老剧第一季", Status: 7}, &LibraryLink{ItemID: "ser-2", Exists: true}, "library_sweep") {
		t.Fatal("expected complete S1 ticket to complete")
	}
	req2, ok := s.findRequestByTMDBSeason(ctx, 99001, 1)
	if !ok || req2.Status != RequestStatusCompleted {
		t.Fatalf("complete S1 status = %+v, want RequestStatusCompleted (2)", req2)
	}

	// 3. Status 8 is counted under "8"/"following" and NEVER counted as overdue despite 48h age.
	counts, err := s.requestStatusCounts(ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	if counts["8"] != 1 || counts["following"] != 1 || counts["overdue"] != 0 {
		t.Fatalf("unexpected counts for following ticket: %+v", counts)
	}

	// 4. Once TMDB marks series Ended and all 30 episodes are in library, patrol auto-closes 8 -> 2.
	all30 := make([]int, 30)
	for i := range all30 {
		all30[i] = i + 1
	}
	tvStub.progress[279405] = &TVSeasonProgress{
		SeriesStatus:      "Ended",
		SeasonNumber:      1,
		TotalEpisodes:     30,
		AiredEpisodes:     all30,
		HasFutureEpisodes: false,
		IsEnded:           true,
	}
	epStub.present[279405] = all30
	*now = now.Add(3 * time.Hour)

	if checked := s.patrolFollowingRequests(ctx); checked != 1 {
		t.Fatalf("patrolFollowingRequests checked=%d, want 1", checked)
	}
	reqDone, ok := s.findRequestByTMDBSeason(ctx, 279405, 1)
	if !ok || reqDone.Status != RequestStatusCompleted {
		t.Fatalf("expected ended+complete series to close to Completed (2), got %+v", reqDone)
	}
}

func TestOngoingTVAutoFollowDispatchesNewAiredEpisodesCloudFirst(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()

	tvStub := &stubOngoingTV{progress: map[int64]*TVSeasonProgress{
		279405: {
			SeriesStatus:      "Returning Series",
			SeasonNumber:      1,
			TotalEpisodes:     30,
			AiredEpisodes:     []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
			HasFutureEpisodes: true,
			IsEnded:           false,
		},
	}}
	epStub := &stubOngoingEpisodes{present: map[int64][]int{
		279405: {1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
	}}
	s.AttachOngoingFollow(tvStub, epStub)

	var searchedEpisodes []int
	var transferredSlugs []string
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			searchedEpisodes = append([]int(nil), q.Episodes...)
			return []map[string]any{
				{"slug": "slug-e11-e12", "title": "心诉 S01E01-E12 4K", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
			}, nil
		},
	}, nil)
	s.AttachAutoDispatcher(AutoDispatchDeps{
		TransferHDHive: func(_ context.Context, row map[string]any, _ string, _ bool) (map[string]any, error) {
			slug, _ := row["slug"].(string)
			transferredSlugs = append(transferredSlugs, slug)
			return map[string]any{"transferred": true, "target_cid": "115-tv"}, nil
		},
	})

	nowStr := formatSQLiteTime(*now)
	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, request_type, created_at, updated_at)
		VALUES (279405, 'tv', '心诉', '2026', 8, 1, 'new', ?, ?)`, nowStr, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	if checked := s.patrolFollowingRequests(ctx); checked != 1 {
		t.Fatalf("patrolFollowingRequests checked=%d, want 1", checked)
	}
	if len(searchedEpisodes) != 2 || searchedEpisodes[0] != 11 || searchedEpisodes[1] != 12 {
		t.Fatalf("searched episodes = %v, want [11 12]", searchedEpisodes)
	}
	if len(transferredSlugs) != 1 || transferredSlugs[0] != "slug-e11-e12" {
		t.Fatalf("transferred slugs = %v, want [slug-e11-e12]", transferredSlugs)
	}

	st, ok := s.getFollowState(ctx, 279405, 1)
	if !ok || st.LastProvider != resources.HDHive || st.LastDispatchedSlug != "slug-e11-e12" || !strings.Contains(st.LastMessage, "E11,E12") {
		t.Fatalf("unexpected follow state: %+v", st)
	}

	// Second patrol within cooldown must NOT re-transfer.
	if checked := s.patrolFollowingRequests(ctx); checked != 0 {
		t.Fatalf("expected cooldown to skip second patrol, checked=%d", checked)
	}
	// Even on forced check, same slug must not be re-transferred.
	s.checkFollowingRequestNow(ctx, 279405, 1)
	if len(transferredSlugs) != 1 {
		t.Fatalf("same slug should not be re-transferred: %v", transferredSlugs)
	}
}

func TestFBZFulfilledWebhookKeepsOngoingTVInFollowing(t *testing.T) {
	s, f, _ := newFBZSyncFixture(t)
	ctx := context.Background()

	tvStub := &stubOngoingTV{progress: map[int64]*TVSeasonProgress{
		279405: {
			SeriesStatus:      "Returning Series",
			SeasonNumber:      1,
			TotalEpisodes:     30,
			AiredEpisodes:     []int{1, 2, 3, 4, 5, 6, 7, 8},
			HasFutureEpisodes: true,
			IsEnded:           false,
		},
	}}
	epStub := &stubOngoingEpisodes{present: map[int64][]int{
		279405: {1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
	}}
	s.AttachOngoingFollow(tvStub, epStub)

	f.requests = []emby.FBZRequest{{
		ID:             "fbz-xinsu-1",
		MediaType:      "tv",
		TMDBID:         279405,
		Title:          "心诉",
		Year:           2026,
		SeasonNumbers:  []int{1},
		EpisodeTargets: map[string][]int{"1": {5, 6, 7, 8}},
		Status:         "processing",
	}}
	runFBZFixture(t, s, false)

	// Simulate FBZ native fulfill_hook marking the single batch fulfilled once E05-E08 arrive.
	f.requests[0].Status = "fulfilled"
	runFBZFixture(t, s, false)

	req, ok := s.findRequestByTMDBSeason(ctx, 279405, 1)
	if !ok || req.Status != RequestStatusFollowing {
		t.Fatalf("expected MediaHub ticket to stay in RequestStatusFollowing (8) after FBZ fulfilled ongoing TV, got %+v", req)
	}

	// Re-syncing while FBZ remains fulfilled must continue preserving status 8.
	runFBZFixture(t, s, false)
	req2, ok := s.findRequestByTMDBSeason(ctx, 279405, 1)
	if !ok || req2.Status != RequestStatusFollowing {
		t.Fatalf("subsequent sync overwrote RequestStatusFollowing (8): got %+v", req2)
	}
}

type stubOngoingEpisodesWithHeights struct {
	present map[int64][]int
	heights map[int64]map[int]int
}

func (s *stubOngoingEpisodesWithHeights) PresentSeasonEpisodes(_ context.Context, tmdbID int64, _ int) ([]int, error) {
	return append([]int(nil), s.present[tmdbID]...), nil
}

func (s *stubOngoingEpisodesWithHeights) PresentSeasonEpisodeHeights(_ context.Context, tmdbID int64, _ int) (map[int]int, error) {
	out := make(map[int]int, len(s.heights[tmdbID]))
	for k, v := range s.heights[tmdbID] {
		out[k] = v
	}
	return out, nil
}

func TestEpisodeAirDateEligibleGraceWindow(t *testing.T) {
	cst := time.FixedZone("Asia/Shanghai", 8*3600)
	est := time.FixedZone("America/New_York", -5*3600)

	tests := []struct {
		name    string
		airDate string
		now     time.Time
		loc     *time.Location
		want    bool
	}{
		{
			name:    "midnight_incident_0059_cst_blocked",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 28, 0, 59, 0, 0, cst),
			loc:     cst,
			want:    false,
		},
		{
			name:    "before_grace_195959_cst_blocked",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 28, 19, 59, 59, 0, cst),
			loc:     cst,
			want:    false,
		},
		{
			name:    "exact_grace_200000_cst_eligible",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 28, 20, 0, 0, 0, cst),
			loc:     cst,
			want:    true,
		},
		{
			name:    "after_grace_2005_cst_eligible",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 28, 20, 5, 0, 0, cst),
			loc:     cst,
			want:    true,
		},
		{
			name:    "next_day_0100_cst_eligible",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 29, 1, 0, 0, 0, cst),
			loc:     cst,
			want:    true,
		},
		{
			name:    "previous_day_episode_at_0059_cst_eligible",
			airDate: "2026-12-27",
			now:     time.Date(2026, 12, 28, 0, 59, 0, 0, cst),
			loc:     cst,
			want:    true,
		},
		{
			name:    "utc_equivalent_to_0059_cst_blocked_with_default_loc",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 27, 16, 59, 0, 0, time.UTC),
			loc:     nil,
			want:    false,
		},
		{
			name:    "utc_equivalent_to_2005_cst_eligible_with_default_loc",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 28, 12, 5, 0, 0, time.UTC),
			loc:     nil,
			want:    true,
		},
		{
			name:    "custom_timezone_est_boundary",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 28, 19, 30, 0, 0, est),
			loc:     est,
			want:    false,
		},
		{
			name:    "custom_timezone_est_after_2000",
			airDate: "2026-12-28",
			now:     time.Date(2026, 12, 28, 20, 1, 0, 0, est),
			loc:     est,
			want:    true,
		},
		{
			name:    "empty_or_invalid_air_date",
			airDate: "",
			now:     time.Date(2026, 12, 29, 1, 0, 0, 0, cst),
			loc:     cst,
			want:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EpisodeAirDateEligible(tc.airDate, tc.now, tc.loc); got != tc.want {
				t.Fatalf("EpisodeAirDateEligible(%q, %v) = %v, want %v", tc.airDate, tc.now, got, tc.want)
			}
		})
	}
}

func TestOngoingFollowHHKanRegressionCoverageDedupeAndAccurateNotice(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()

	// Create gap_transfer_marks table to verify cross-subsystem dedupe & persistence.
	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS gap_transfer_marks (
			resource_key TEXT PRIMARY KEY,
			resource_title TEXT NOT NULL DEFAULT '',
			series_id TEXT NOT NULL DEFAULT '',
			series_name TEXT NOT NULL DEFAULT '',
			season_number INTEGER NOT NULL DEFAULT 0,
			episode_numbers_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT '',
			response_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`)
	if err != nil {
		s.store.writeMu.Unlock()
		t.Fatal(err)
	}
	preMarkedSlug := "hhkan:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO gap_transfer_marks (resource_key, resource_title, series_name, season_number, episode_numbers_json, status)
		VALUES (?, '旧离线', '心诉', 1, '[23]', 'autofill_transferred')`, preMarkedSlug)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	present22 := make([]int, 22)
	heights22 := make(map[int]int, 22)
	for i := range present22 {
		present22[i] = i + 1
		heights22[i+1] = 2160
	}
	aired24 := make([]int, 24)
	for i := range aired24 {
		aired24[i] = i + 1
	}

	tvStub := &stubOngoingTV{progress: map[int64]*TVSeasonProgress{
		279405: {
			SeriesStatus:      "Returning Series",
			SeasonNumber:      1,
			TotalEpisodes:     30,
			AiredEpisodes:     aired24,
			HasFutureEpisodes: true,
			IsEnded:           false,
		},
	}}
	epStub := &stubOngoingEpisodesWithHeights{
		present: map[int64][]int{279405: present22},
		heights: map[int64]map[int]int{279405: heights22},
	}
	s.AttachOngoingFollow(tvStub, epStub)

	// HDHive returns only an old [第 01-04 集] pack -> must be skipped by hard gate before TransferHDHive!
	hdhiveTransferCalls := 0
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, _ resources.Query) ([]map[string]any, error) {
			return []map[string]any{
				{
					"slug":                "hdhive-old-e01-04",
					"title":               "[连载分集] · 心诉[第 01-04 集] S01 2160p",
					"pan_type":            "115",
					"unlock_points":       0,
					"unlock_points_known": true,
				},
			}, nil
		},
	}, nil)

	var capturedOpts FollowDispatchOptions
	var notices []string
	realSlugE23 := "hhkan:0123456789abcdef0123456789abcdef01234567"
	s.AttachAutoDispatcher(AutoDispatchDeps{
		TransferHDHive: func(_ context.Context, _ map[string]any, _ string, _ bool) (map[string]any, error) {
			hdhiveTransferCalls++
			return map[string]any{"transferred": true}, nil
		},
		SearchAndOfflineHHKanFollow: func(_ context.Context, title, _ string, season int, _ []string, opts FollowDispatchOptions, _ bool) (*AutoDispatchCloudHit, error) {
			capturedOpts = opts
			// Simulate already-dispatched slug rejected by opts.SkipSlugs.
			if _, skip := opts.SkipSlugs[realSlugE23]; skip {
				return nil, nil
			}
			// Return a hit that ONLY covers E23 (not E24!).
			return &AutoDispatchCloudHit{
				Provider:        resources.HHKan,
				Slug:            realSlugE23,
				AltSlug:         "hhkan:mid:m23",
				Title:           "心诉[第 23 集].Sentencing.S01.2026.2160p.WEB-DL",
				MatchedEpisodes: []int{23},
			}, nil
		},
		SendTransferNotice: func(_ context.Context, providerLabel, displayTitle, _ string, _ int, ok bool, detail string) {
			notices = append(notices, providerLabel+"|"+displayTitle+"|"+detail)
		},
	})

	nowStr := formatSQLiteTime(*now)
	s.store.writeMu.Lock()
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, request_type, created_at, updated_at)
		VALUES (279405, 'tv', '心诉', '2026', 8, 1, 'new', ?, ?)`, nowStr, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	if checked := s.patrolFollowingRequests(ctx); checked != 1 {
		t.Fatalf("patrolFollowingRequests checked=%d, want 1", checked)
	}
	if hdhiveTransferCalls != 0 {
		t.Fatalf("old HDHive [第 01-04 集] candidate must be skipped before transfer, got %d calls", hdhiveTransferCalls)
	}
	if !slices.Equal(capturedOpts.TargetEpisodes, []int{23, 24}) {
		t.Fatalf("TargetEpisodes = %v, want [23 24]", capturedOpts.TargetEpisodes)
	}
	if len(capturedOpts.PresentEpisodes) != 22 || capturedOpts.PresentEpisodeHeights[1] != 2160 {
		t.Fatalf("expected 22 present episodes at 2160p, got len=%d heights[1]=%d", len(capturedOpts.PresentEpisodes), capturedOpts.PresentEpisodeHeights[1])
	}
	if _, hasPreMarked := capturedOpts.SkipSlugs[preMarkedSlug]; !hasPreMarked {
		t.Fatalf("expected pre-existing gap_transfer_marks slug in SkipSlugs, got %+v", capturedOpts.SkipSlugs)
	}

	// Verify notification ONLY claims E23 (not E23,E24!).
	if len(notices) != 1 || !strings.Contains(notices[0], "S01 E23") || strings.Contains(notices[0], "E24") {
		t.Fatalf("notification must accurately report only matched episode E23, got %v", notices)
	}

	// Verify request_follow_state has real non-zero slug and accurate episodes.
	st, ok := s.getFollowState(ctx, 279405, 1)
	if !ok || st.LastDispatchedSlug != realSlugE23 || st.LastDispatchedSlug == "hhkan:0:0" || st.LastDispatchedEpisodes != "E23" {
		t.Fatalf("unexpected follow state: %+v", st)
	}

	// Verify media_request_events.details recorded real slug and matched episodes [23] only.
	var detRaw string
	err = s.store.reader.QueryRowContext(ctx, `
		SELECT details FROM media_request_events
		WHERE tmdb_id = 279405 AND season = 1 AND event_type = 'follow_dispatched'
		ORDER BY id DESC LIMIT 1`).Scan(&detRaw)
	if err != nil {
		t.Fatalf("query follow_dispatched event: %v", err)
	}
	var det map[string]any
	if err := json.Unmarshal([]byte(detRaw), &det); err != nil {
		t.Fatalf("unmarshal event details: %v", err)
	}
	if det["slug"] != realSlugE23 || det["provider"] != resources.HHKan {
		t.Fatalf("event details slug/provider mismatch: %+v", det)
	}
	epsAny, _ := det["episodes"].([]any)
	if len(epsAny) != 1 || int(epsAny[0].(float64)) != 23 {
		t.Fatalf("event details episodes = %v, want [23]", det["episodes"])
	}

	// Verify gap_transfer_marks recorded realSlugE23 & altSlug.
	var markCount int
	if err := s.store.reader.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM gap_transfer_marks WHERE resource_key IN (?, 'hhkan:mid:m23')`, realSlugE23).Scan(&markCount); err != nil || markCount != 2 {
		t.Fatalf("expected 2 gap_transfer_marks rows written for real slug + alt slug, got count=%d err=%v", markCount, err)
	}

	// Next patrol (even forced after E25 airs so epSummary advances!) must STILL block immutable realSlugE23.
	tvStub.progress[279405].AiredEpisodes = append(aired24, 25)
	*now = now.Add(7 * time.Hour)
	s.checkFollowingRequestNow(ctx, 279405, 1)
	if _, skipped := capturedOpts.SkipSlugs[realSlugE23]; !skipped {
		t.Fatalf("immutable hhkan slug must remain in SkipSlugs on subsequent patrols: %+v", capturedOpts.SkipSlugs)
	}
	if len(notices) != 1 {
		t.Fatalf("already-dispatched hhkan slug must NOT trigger duplicate notification, got %d", len(notices))
	}
}

func TestOngoingFollowRejectsUnmatchedHHKanHitAndAiyingPartialPack(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()

	present22 := make([]int, 22)
	for i := range present22 {
		present22[i] = i + 1
	}
	aired24 := make([]int, 24)
	for i := range aired24 {
		aired24[i] = i + 1
	}
	s.AttachOngoingFollow(
		&stubOngoingTV{progress: map[int64]*TVSeasonProgress{
			279405: {SeriesStatus: "Returning Series", SeasonNumber: 1, TotalEpisodes: 30, AiredEpisodes: aired24, HasFutureEpisodes: true},
		}},
		&stubOngoingEpisodes{present: map[int64][]int{279405: present22}},
	)

	aiyingCalls := 0
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(_ context.Context, _ resources.Query) ([]map[string]any, error) {
			return []map[string]any{
				{"slug": "aiying:partial-1", "title": "[连载分集] · 心诉[第 01-04 集] 1080p"},
				{"slug": "aiying:ambig-2", "title": "[连载分集] · 心诉 S01 2026 1080p"},
			}, nil
		},
	}, func(_ context.Context, _ string, _ bool) (map[string]any, error) {
		aiyingCalls++
		return map[string]any{"transferred": true}, nil
	})

	notices := 0
	s.AttachAutoDispatcher(AutoDispatchDeps{
		// Defensive test: even if a broken provider returned the E01-E04 hit with empty MatchedEpisodes,
		// ongoing_follow's defensive gate must NOT emit a fake dispatch event/notification.
		SearchAndOfflineHHKanFollow: func(_ context.Context, _, _ string, _ int, _ []string, _ FollowDispatchOptions, _ bool) (*AutoDispatchCloudHit, error) {
			return &AutoDispatchCloudHit{
				Provider: resources.HHKan,
				Slug:     "hhkan:0:0",
				Title:    "[连载分集] · 心诉[第 01-04 集][国语配音/中文字幕].Sentencing.S01.2026.1080p.iQIYI.WEB-DL.H264.AAC-DeePTV",
			}, nil
		},
		SendTransferNotice: func(_ context.Context, _, _, _ string, _ int, _ bool, _ string) {
			notices++
		},
	})

	nowStr := formatSQLiteTime(*now)
	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, request_type, created_at, updated_at)
		VALUES (279405, 'tv', '心诉', '2026', 8, 1, 'new', ?, ?)`, nowStr, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	s.patrolFollowingRequests(ctx)
	if aiyingCalls != 0 {
		t.Fatalf("expected ambiguous/mismatched Aiying candidates rejected, got %d transfers", aiyingCalls)
	}
	if notices != 0 {
		t.Fatalf("expected 0 notifications for rejected partial packs, got %d", notices)
	}
	st, ok := s.getFollowState(ctx, 279405, 1)
	if !ok || st.LastDispatchedSlug != "" || !strings.Contains(st.LastMessage, "暂未匹配到可用资源") {
		t.Fatalf("expected no-match follow state, got %+v", st)
	}
}

func TestOngoingFollowDedupePartialAiyingLiveTGAndHDHiveSubtractedTargets(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()

	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS gap_transfer_marks (
			resource_key TEXT PRIMARY KEY,
			resource_title TEXT NOT NULL DEFAULT '',
			series_id TEXT NOT NULL DEFAULT '',
			series_name TEXT NOT NULL DEFAULT '',
			season_number INTEGER NOT NULL DEFAULT 0,
			episode_numbers_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT '',
			response_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`)
	if err != nil {
		s.store.writeMu.Unlock()
		t.Fatal(err)
	}
	// Pre-populate:
	// - live TG share with E23,E24 dispatched (must NOT be permanently in SkipSlugs, only in SkipSlugEpisodes!)
	// - whole-share TG mark with empty episodes (MUST be in SkipSlugs)
	// - autofill:hdhive:hd-live-1 with E23 dispatched (MUST normalize to bare "hd-live-1" in SkipSlugEpisodes!)
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO gap_transfer_marks (resource_key, resource_title, series_name, season_number, episode_numbers_json, status) VALUES
		('tg:live-share', '心诉 活分享', '心诉', 1, '[23,24]', 'follow_dispatched'),
		('tg:whole-share', '心诉 全集', '心诉', 1, '[]', 'follow_dispatched'),
		('autofill:hdhive:hd-live-1', '心诉 4K', '心诉', 1, '[23]', 'autofill_transferred')`)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verify loadFollowSkipSlugs classification & normalization directly, including alt_slug from events.
	s.RecordRequestEvent(ctx, RequestEvent{
		TMDBID:    279405,
		Season:    1,
		EventType: "follow_dispatched",
		Source:    "ongoing_follow",
		Details: map[string]any{
			"provider": resources.HHKan,
			"slug":     "hhkan:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
			"alt_slug": "hhkan:mid:m-alt-99",
			"episodes": []int{23},
		},
	})
	skipSlugs, skipSlugEps := s.loadFollowSkipSlugs(ctx, 279405, 1, "", "", "E25,E26")
	if _, ok := skipSlugs["tg:live-share"]; ok {
		t.Fatalf("live TG share with explicit episodes must NOT be permanently in skipSlugs: %+v", skipSlugs)
	}
	if _, ok := skipSlugEps["tg:live-share"][23]; !ok {
		t.Fatalf("expected tg:live-share episode 23 in skipSlugEps, got %+v", skipSlugEps)
	}
	if _, ok := skipSlugEps["tg:live-share"][24]; !ok {
		t.Fatalf("expected tg:live-share episode 24 in skipSlugEps, got %+v", skipSlugEps)
	}
	if _, ok := skipSlugs["tg:whole-share"]; !ok {
		t.Fatalf("empty-episode TG mark must be in skipSlugs: %+v", skipSlugs)
	}
	if _, ok := skipSlugEps["hd-live-1"][23]; !ok {
		t.Fatalf("autofill:hdhive:hd-live-1 must normalize to bare hd-live-1 in skipSlugEps, got %+v", skipSlugEps)
	}
	if _, ok := skipSlugs["hhkan:mid:m-alt-99"]; !ok {
		t.Fatalf("hhkan alt_slug from event must be in skipSlugs: %+v", skipSlugs)
	}

	// 2. Verify Aiying partial-match does NOT loop every 6h when missing=[23,24] and Aiying only covers E23,
	//    persists mark in gap_transfer_marks, and DOES dispatch E24 once Aiying updates to E23-24.
	present22 := make([]int, 22)
	for i := range present22 {
		present22[i] = i + 1
	}
	aired24 := make([]int, 24)
	for i := range aired24 {
		aired24[i] = i + 1
	}
	s.AttachOngoingFollow(
		&stubOngoingTV{progress: map[int64]*TVSeasonProgress{
			279405: {SeriesStatus: "Returning Series", SeasonNumber: 1, TotalEpisodes: 30, AiredEpisodes: aired24, HasFutureEpisodes: true},
		}},
		&stubOngoingEpisodes{present: map[int64][]int{279405: present22}},
	)

	aiyingTitle := "心诉 第23集 2160p"
	aiyingCalls := 0
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_only" },
		Aiying: func(_ context.Context, _ resources.Query) ([]map[string]any, error) {
			return []map[string]any{
				{"slug": "aiying:live-1", "title": aiyingTitle},
			}, nil
		},
	}, func(_ context.Context, _ string, _ bool) (map[string]any, error) {
		aiyingCalls++
		return map[string]any{"transferred": true}, nil
	})
	s.AttachAutoDispatcher(AutoDispatchDeps{})

	nowStr := formatSQLiteTime(*now)
	s.store.writeMu.Lock()
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, request_type, created_at, updated_at)
		VALUES (279405, 'tv', '心诉', '2026', 8, 1, 'new', ?, ?)`, nowStr, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// Patrol 1: dispatches E23.
	s.patrolFollowingRequests(ctx)
	if aiyingCalls != 1 {
		t.Fatalf("patrol 1 aiyingCalls = %d, want 1", aiyingCalls)
	}
	var markEpsRaw string
	if err := s.store.reader.QueryRowContext(ctx, `SELECT episode_numbers_json FROM gap_transfer_marks WHERE resource_key = 'aiying:live-1'`).Scan(&markEpsRaw); err != nil || markEpsRaw != "[23]" {
		t.Fatalf("expected aiying:live-1 persisted in gap_transfer_marks with [23], got %q err=%v", markEpsRaw, err)
	}

	// Patrol 2 (after 6h cooldown, still missing [23,24], Aiying still only has E23): MUST NOT re-dispatch!
	*now = now.Add(7 * time.Hour)
	s.patrolFollowingRequests(ctx)
	if aiyingCalls != 1 {
		t.Fatalf("patrol 2 must NOT re-dispatch already-sent E23, got aiyingCalls=%d", aiyingCalls)
	}

	// Patrol 3: Aiying share updates to 第23-24集 -> dispatches E24!
	aiyingTitle = "心诉 第23-24集 2160p"
	*now = now.Add(5 * time.Hour)
	s.patrolFollowingRequests(ctx)
	if aiyingCalls != 2 {
		t.Fatalf("patrol 3 must dispatch updated E24, got aiyingCalls=%d", aiyingCalls)
	}

	// 3. Verify HDHive subtracts already-dispatched E23 (from autofill:hdhive:hd-live-1) and passes target_episodes=[24].
	var hdhiveTargetEps []int
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, _ resources.Query) ([]map[string]any, error) {
			return []map[string]any{
				// Explicit E23-only must be skipped after subtracting {23}!
				{"slug": "hd-live-1", "title": "心诉 第23集 2160p", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
				// Updated share covering E23-24 must pass target_episodes=[24]!
				{"slug": "hd-live-1", "title": "心诉 更新至24集 2160p", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
			}, nil
		},
	}, nil)
	s.AttachAutoDispatcher(AutoDispatchDeps{
		TransferHDHive: func(_ context.Context, row map[string]any, _ string, _ bool) (map[string]any, error) {
			if eps, ok := row["target_episodes"].([]int); ok {
				hdhiveTargetEps = slices.Clone(eps)
			}
			return map[string]any{"transferred": true, "matched_episodes": hdhiveTargetEps}, nil
		},
	})
	*now = now.Add(7 * time.Hour)
	s.patrolFollowingRequests(ctx)
	if !slices.Equal(hdhiveTargetEps, []int{24}) {
		t.Fatalf("HDHive target_episodes = %v, want [24] (E23 subtracted via normalized autofill:hdhive mark)", hdhiveTargetEps)
	}
}

func TestOngoingFollowHDHiveRejectsAmbiguousPartialAndDowngradePacks(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()

	present22 := make([]int, 22)
	heights22 := make(map[int]int, 22)
	for i := range present22 {
		present22[i] = i + 1
		heights22[i+1] = 2160
	}
	aired24 := make([]int, 24)
	for i := range aired24 {
		aired24[i] = i + 1
	}
	s.AttachOngoingFollow(
		&stubOngoingTV{progress: map[int64]*TVSeasonProgress{
			279405: {SeriesStatus: "Returning Series", SeasonNumber: 1, TotalEpisodes: 30, AiredEpisodes: aired24, HasFutureEpisodes: true},
		}},
		&stubOngoingEpisodesWithHeights{
			present: map[int64][]int{279405: present22},
			heights: map[int64]map[int]int{279405: heights22},
		},
	)

	var hdhiveItems []map[string]any
	var transferredSlugs []string
	s.AttachResourceRouter(&resources.MultiSourceRouter{
		Order: func(context.Context) string { return "hdhive_only" },
		HDHive: func(_ context.Context, _ resources.Query) ([]map[string]any, error) {
			return hdhiveItems, nil
		},
	}, nil)
	s.AttachAutoDispatcher(AutoDispatchDeps{
		TransferHDHive: func(_ context.Context, row map[string]any, _ string, _ bool) (map[string]any, error) {
			transferredSlugs = append(transferredSlugs, anyToString(row["slug"]))
			return map[string]any{"transferred": true, "matched_episodes": []int{23, 24}}, nil
		},
	})

	nowStr := formatSQLiteTime(*now)
	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, request_type, created_at, updated_at)
		VALUES (279405, 'tv', '心诉', '2026', 8, 1, 'new', ?, ?)`, nowStr, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// 1. Ambiguous partial pack, unmarked pack, and 1080p full-pack downgrade MUST all be blocked before TransferHDHive.
	hdhiveItems = []map[string]any{
		{"slug": "hd-ambig-partial", "title": "[连载分集] · 心诉 S01 2026 1080p", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
		{"slug": "hd-unmarked", "title": "心诉 S01 2026 1080p", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
		{"slug": "hd-downgrade-1080", "title": "心诉 全24集 1080p", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
	}
	s.patrolFollowingRequests(ctx)
	if len(transferredSlugs) != 0 {
		t.Fatalf("ambiguous/unmarked/downgrade HDHive packs must be blocked before transfer, got %v", transferredSlugs)
	}

	// 2. 2160p updated-to-24 pack passes both coverage and downgrade gates.
	hdhiveItems = []map[string]any{
		{"slug": "hd-4k-24", "title": "心诉 更新至24集 2160p", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
	}
	*now = now.Add(5 * time.Hour)
	s.patrolFollowingRequests(ctx)
	if !slices.Equal(transferredSlugs, []string{"hd-4k-24"}) {
		t.Fatalf("expected 2160p updated-to-24 transferred, got %v", transferredSlugs)
	}

	// 3. Targeted 1080p E23-24 (zero overlap with 4K E01-E22) also passes!
	hdhiveItems = []map[string]any{
		{"slug": "hd-targeted-1080", "title": "心诉 第23-24集 1080p", "pan_type": "115", "unlock_points": 0, "unlock_points_known": true},
	}
	*now = now.Add(7 * time.Hour)
	s.patrolFollowingRequests(ctx)
	if !slices.Equal(transferredSlugs, []string{"hd-4k-24", "hd-targeted-1080"}) {
		t.Fatalf("expected targeted 1080p E23-24 accepted, got %v", transferredSlugs)
	}
}

func TestOngoingFollowEndedSeriesKeepsFollowingWhenMissingOrFutureEpisodes(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()

	ep1to23 := make([]int, 23)
	for i := range ep1to23 {
		ep1to23[i] = i + 1
	}
	ep1to24 := append(slices.Clone(ep1to23), 24)
	ep1to16 := make([]int, 16)
	for i := range ep1to16 {
		ep1to16[i] = i + 1
	}

	tvStub := &stubOngoingTV{progress: map[int64]*TVSeasonProgress{
		// Case A: Ended series with undated E24 included in AiredEpisodes -> missing [24] -> must STAY Following.
		301001: {
			SeriesStatus:      "Ended",
			SeasonNumber:      1,
			TotalEpisodes:     24,
			AiredEpisodes:     ep1to24,
			HasFutureEpisodes: false,
			IsEnded:           true,
		},
		// Case B: Ended series with HasFutureEpisodes=true and no missingAired -> must STAY Following.
		301002: {
			SeriesStatus:      "Ended",
			SeasonNumber:      1,
			TotalEpisodes:     24,
			AiredEpisodes:     ep1to23,
			HasFutureEpisodes: true,
			IsEnded:           true,
		},
		// Case C: Canceled series with planned=24 but only 16 aired & all 16 present, HasFutureEpisodes=false -> MUST close to Completed.
		301003: {
			SeriesStatus:      "Canceled",
			SeasonNumber:      1,
			TotalEpisodes:     24,
			AiredEpisodes:     ep1to16,
			HasFutureEpisodes: false,
			IsEnded:           true,
		},
	}}
	epStub := &stubOngoingEpisodes{present: map[int64][]int{
		301001: ep1to23,
		301002: ep1to23,
		301003: ep1to16,
	}}
	s.AttachOngoingFollow(tvStub, epStub)
	s.AttachAutoDispatcher(AutoDispatchDeps{})

	nowStr := formatSQLiteTime(*now)
	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, request_type, created_at, updated_at) VALUES
		(301001, 'tv', '完结缺无日期集', '2025', 8, 1, 'new', ?, ?),
		(301002, 'tv', '完结含未播集', '2025', 8, 1, 'new', ?, ?),
		(301003, 'tv', '被砍短季', '2025', 8, 1, 'new', ?, ?)`,
		nowStr, nowStr, nowStr, nowStr, nowStr, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	if checked := s.patrolFollowingRequests(ctx); checked != 3 {
		t.Fatalf("patrolFollowingRequests checked=%d, want 3", checked)
	}

	reqA, _ := s.findRequestByTMDBSeason(ctx, 301001, 1)
	if reqA == nil || reqA.Status != RequestStatusFollowing {
		t.Fatalf("ended series missing undated E24 must stay RequestStatusFollowing (8), got %+v", reqA)
	}
	reqB, _ := s.findRequestByTMDBSeason(ctx, 301002, 1)
	if reqB == nil || reqB.Status != RequestStatusFollowing {
		t.Fatalf("ended series with HasFutureEpisodes=true must stay RequestStatusFollowing (8), got %+v", reqB)
	}
	reqC, _ := s.findRequestByTMDBSeason(ctx, 301003, 1)
	if reqC == nil || reqC.Status != RequestStatusCompleted {
		t.Fatalf("canceled series with all 16 aired episodes present must close to RequestStatusCompleted (2), got %+v", reqC)
	}
}

func TestOngoingFollowTGCrossTableAltSlugDedupeAndUpdate(t *testing.T) {
	s, _, now := newFBZSyncFixture(t)
	ctx := context.Background()

	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS gap_transfer_marks (
			resource_key TEXT PRIMARY KEY,
			resource_title TEXT NOT NULL DEFAULT '',
			series_id TEXT NOT NULL DEFAULT '',
			series_name TEXT NOT NULL DEFAULT '',
			season_number INTEGER NOT NULL DEFAULT 0,
			episode_numbers_json TEXT NOT NULL DEFAULT '[]',
			status TEXT NOT NULL DEFAULT '',
			response_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	present22 := make([]int, 22)
	for i := range present22 {
		present22[i] = i + 1
	}
	aired24 := make([]int, 24)
	for i := range aired24 {
		aired24[i] = i + 1
	}
	s.AttachOngoingFollow(
		&stubOngoingTV{progress: map[int64]*TVSeasonProgress{
			279405: {SeriesStatus: "Returning Series", SeasonNumber: 1, TotalEpisodes: 30, AiredEpisodes: aired24, HasFutureEpisodes: true},
		}},
		&stubOngoingEpisodes{present: map[int64][]int{279405: present22}},
	)

	tgCalls := 0
	var lastCapturedOpts FollowDispatchOptions
	shareAvailableEps := []int{23}
	s.AttachAutoDispatcher(AutoDispatchDeps{
		SearchAndTransferTGFollow: func(_ context.Context, _ int64, _, _ string, _ int, opts FollowDispatchOptions, _ bool) (*AutoDispatchCloudHit, error) {
			lastCapturedOpts = opts
			altKey := "tg:115:/s/swcross1"
			if _, skip := opts.SkipSlugs[altKey]; skip {
				return nil, nil
			}
			rem := subtractEpisodeSet(shareAvailableEps, opts.SkipSlugEpisodes[altKey])
			if len(rem) == 0 {
				return nil, nil
			}
			tgCalls++
			// Patrol 1 comes from tg_channel_monitor_state (mon-key-1), patrol 3 from studio_tg_items (studio-key-2), both sharing AltSlug.
			slug := "tg:mon-key-1"
			if tgCalls > 1 {
				slug = "tg:studio-key-2"
			}
			return &AutoDispatchCloudHit{
				Provider:        resources.TGMonitor,
				Slug:            slug,
				AltSlug:         altKey,
				Title:           "心诉 活分享 2160p",
				MatchedEpisodes: rem,
			}, nil
		},
	})

	nowStr := formatSQLiteTime(*now)
	s.store.writeMu.Lock()
	_, err = s.store.writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, request_type, created_at, updated_at)
		VALUES (279405, 'tv', '心诉', '2026', 8, 1, 'new', ?, ?)`, nowStr, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}

	// Patrol 1: dispatches E23 via mon-key-1 + alt_slug tg:115:/s/swcross1.
	s.patrolFollowingRequests(ctx)
	if tgCalls != 1 {
		t.Fatalf("patrol 1 tgCalls = %d, want 1", tgCalls)
	}
	var altMarkRaw string
	if err := s.store.reader.QueryRowContext(ctx, `SELECT episode_numbers_json FROM gap_transfer_marks WHERE resource_key = 'tg:115:/s/swcross1'`).Scan(&altMarkRaw); err != nil || altMarkRaw != "[23]" {
		t.Fatalf("expected alt_slug mark [23], got %q err=%v", altMarkRaw, err)
	}
	var evDetRaw string
	if err := s.store.reader.QueryRowContext(ctx, `
		SELECT details FROM media_request_events
		WHERE tmdb_id = 279405 AND season = 1 AND event_type = 'follow_dispatched'
		ORDER BY id DESC LIMIT 1`).Scan(&evDetRaw); err != nil {
		t.Fatal(err)
	}
	var evDet map[string]any
	if err := json.Unmarshal([]byte(evDetRaw), &evDet); err != nil || evDet["alt_slug"] != "tg:115:/s/swcross1" {
		t.Fatalf("expected event details alt_slug=tg:115:/s/swcross1, got %+v err=%v", evDet, err)
	}

	// Verify event-only alt_slug recovery (even without gap_transfer_marks row).
	s.store.writeMu.Lock()
	_, _ = s.store.writer.ExecContext(ctx, `DELETE FROM gap_transfer_marks WHERE resource_key = 'tg:115:/s/swcross1'`)
	s.store.writeMu.Unlock()
	skipSlugs, skipSlugEps := s.loadFollowSkipSlugs(ctx, 279405, 1, "tg:mon-key-1", "E23", "E23,E24")
	if _, perm := skipSlugs["tg:115:/s/swcross1"]; perm {
		t.Fatalf("mutable tg alt_slug must not be permanently blacklisted in skipSlugs: %+v", skipSlugs)
	}
	if _, ok := skipSlugEps["tg:115:/s/swcross1"][23]; !ok {
		t.Fatalf("expected event alt_slug episode 23 in skipSlugEps, got %+v", skipSlugEps)
	}

	// Restore mark for patrol 2 & 3 atomic merge check.
	s.recordFollowTransferMark(ctx, "tg:115:/s/swcross1", "心诉 活分享 2160p", MediaRequest{TMDBID: 279405, Title: "心诉"}, 1, []int{23})

	// Patrol 2 (after 6h cooldown, share still only has E23): MUST NOT re-dispatch across tables!
	*now = now.Add(7 * time.Hour)
	s.patrolFollowingRequests(ctx)
	if tgCalls != 1 {
		t.Fatalf("patrol 2 must not re-dispatch already-sent E23 across tables, got tgCalls=%d opts=%+v", tgCalls, lastCapturedOpts)
	}

	// Patrol 3: live share updates to [23, 24] -> dispatches E24 only and merges [23,24] in gap_transfer_marks!
	shareAvailableEps = []int{23, 24}
	*now = now.Add(5 * time.Hour)
	s.patrolFollowingRequests(ctx)
	if tgCalls != 2 {
		t.Fatalf("patrol 3 must dispatch newly added E24, got tgCalls=%d", tgCalls)
	}
	if err := s.store.reader.QueryRowContext(ctx, `SELECT episode_numbers_json FROM gap_transfer_marks WHERE resource_key = 'tg:115:/s/swcross1'`).Scan(&altMarkRaw); err != nil || altMarkRaw != "[23,24]" {
		t.Fatalf("expected merged alt_slug mark [23,24], got %q err=%v", altMarkRaw, err)
	}
}
