package community

import (
	"context"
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
