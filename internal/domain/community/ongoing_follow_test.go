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
