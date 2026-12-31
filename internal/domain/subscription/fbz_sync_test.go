package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/resources"
)

type stubFBZPatchCall struct {
	SubID string
	Patch FBZSubscriptionPatch
}

type stubFBZSubscriptionsClient struct {
	mu           sync.Mutex
	configured   bool
	items        []FBZSubscriptionItem
	listErr      error
	patchErr     error
	patchErrByID map[string]error
	deleteErr    error
	patchCalls   []stubFBZPatchCall
	deleteCalls  []string
}

func (c *stubFBZSubscriptionsClient) Configured() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.configured
}

func (c *stubFBZSubscriptionsClient) ListSubscriptions(_ context.Context) ([]FBZSubscriptionItem, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.listErr != nil {
		return nil, c.listErr
	}
	out := make([]FBZSubscriptionItem, len(c.items))
	copy(out, c.items)
	return out, nil
}

func (c *stubFBZSubscriptionsClient) PatchSubscription(_ context.Context, subID string, patch FBZSubscriptionPatch) (*FBZSubscriptionItem, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.patchCalls = append(c.patchCalls, stubFBZPatchCall{SubID: subID, Patch: patch})
	if c.patchErrByID != nil {
		if err, ok := c.patchErrByID[subID]; ok {
			return nil, err
		}
	}
	if c.patchErr != nil {
		return nil, c.patchErr
	}
	for i := range c.items {
		if c.items[i].ID == subID {
			if patch.Enabled != nil {
				c.items[i].Enabled = *patch.Enabled
			}
			if patch.AutoUnlock != nil {
				c.items[i].AutoUnlock = *patch.AutoUnlock
			}
			cp := c.items[i]
			return &cp, nil
		}
	}
	return &FBZSubscriptionItem{ID: subID}, nil
}

func (c *stubFBZSubscriptionsClient) DeleteSubscription(_ context.Context, subID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deleteCalls = append(c.deleteCalls, subID)
	if c.deleteErr != nil {
		return c.deleteErr
	}
	return nil
}

func (c *stubFBZSubscriptionsClient) resetCalls() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.patchCalls = nil
	c.deleteCalls = nil
}

type stubTMDBDetailResolver struct {
	byID    map[int64]*TMDBMetadataMatch
	byTitle map[string]*TMDBMetadataMatch
}

func (r *stubTMDBDetailResolver) ResolveByTitle(_ context.Context, title, _ string, _ int) (*TMDBMetadataMatch, error) {
	if r.byTitle == nil {
		return nil, nil
	}
	return r.byTitle[title], nil
}

func (r *stubTMDBDetailResolver) ResolveByTMDBID(_ context.Context, _ string, tmdbID int64) (*TMDBMetadataMatch, error) {
	if r.byID == nil {
		return nil, nil
	}
	return r.byID[tmdbID], nil
}

func TestFBZSchemaUpgradeFromLegacy3TagAnd5TagPreservesAllRows(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name             string
		oldTagConstraint string
		withFBZLinks     bool
	}{
		{
			name:             "3-tag legacy schema",
			oldTagConstraint: "source_tag IN ('manual', 'popular', 'mp_import')",
			withFBZLinks:     false,
		},
		{
			name:             "5-tag legacy schema with existing fbz links",
			oldTagConstraint: "source_tag IN ('manual', 'popular', 'mp_import', 'request', 'gap_autofill')",
			withFBZLinks:     true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _, mgr := newTestService(t)
			writer := mgr.MediaHub.Writer

			var currentDDL string
			if err := writer.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name = 'content_subscriptions'").Scan(&currentDDL); err != nil {
				t.Fatal(err)
			}
			legacyDDL := strings.Replace(
				currentDDL,
				"source_tag IN ('manual', 'popular', 'mp_import', 'request', 'gap_autofill', 'fbz_subscription')",
				tc.oldTagConstraint,
				1,
			)
			if legacyDDL == currentDDL {
				t.Fatalf("failed to build legacy DDL from %s", currentDDL)
			}

			conn, err := writer.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			stmts := []string{
				"PRAGMA foreign_keys = OFF",
				"DROP TABLE IF EXISTS subscription_fbz_links",
				"DROP TABLE IF EXISTS subscription_request_links",
				"DROP TABLE content_subscriptions",
				legacyDDL,
				`CREATE TABLE subscription_request_links (
					external_ref TEXT NOT NULL,
					subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
					episodes_json TEXT NOT NULL DEFAULT '[]',
					ready INTEGER NOT NULL DEFAULT 0,
					fulfilled INTEGER NOT NULL DEFAULT 0,
					PRIMARY KEY (external_ref, subscription_id)
				)`,
				`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, source_tag, enabled, status)
					VALUES (10, 'Preserved Manual', 'movie', 1001, 0, 'manual', 1, 'active')`,
				`INSERT INTO subscription_request_links (external_ref, subscription_id, episodes_json)
					VALUES ('portal:10', 10, '[]')`,
			}
			if tc.withFBZLinks {
				stmts = append(stmts,
					`CREATE TABLE subscription_fbz_links (
						fbz_sub_id TEXT NOT NULL,
						subscription_id INTEGER NOT NULL REFERENCES content_subscriptions(id) ON DELETE CASCADE,
						plugin_id TEXT NOT NULL DEFAULT '',
						fbz_enabled INTEGER NOT NULL DEFAULT 1,
						fbz_last_status TEXT NOT NULL DEFAULT '',
						fbz_last_message TEXT NOT NULL DEFAULT '',
						synced_at TEXT NOT NULL DEFAULT '',
						PRIMARY KEY (fbz_sub_id, subscription_id)
					)`,
					`INSERT INTO subscription_fbz_links (fbz_sub_id, subscription_id, plugin_id, fbz_enabled)
						VALUES ('fbz-preserved-1', 10, 'community.source.hdhive', 1)`,
				)
			}
			stmts = append(stmts, "PRAGMA foreign_keys = ON")

			for _, stmt := range stmts {
				if _, err := conn.ExecContext(ctx, stmt); err != nil {
					conn.Close()
					t.Fatalf("setup %q: %v", stmt, err)
				}
			}
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}

			if err := svc.EnsureSchema(ctx); err != nil {
				t.Fatalf("EnsureSchema upgrade failed: %v", err)
			}

			// Verify preserved content row + request link + fbz link
			got, err := svc.GetContent(ctx, 10)
			if err != nil || got.Title != "Preserved Manual" {
				t.Fatalf("preserved row lost: %+v err=%v", got, err)
			}
			var reqLinks int
			if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_request_links WHERE subscription_id = 10`).Scan(&reqLinks); err != nil || reqLinks != 1 {
				t.Fatalf("expected 1 preserved request link, got %d err=%v", reqLinks, err)
			}
			if tc.withFBZLinks {
				if !got.FBZLinked {
					t.Fatalf("expected preserved fbz link on row 10")
				}
			}

			// Verify new fbz_subscription source_tag is now accepted
			created, err := svc.CreateContent(ctx, ContentUpsertRequest{
				Title:     "FBZ Native Sub",
				MediaType: "movie",
				TMDBID:    2002,
				SourceTag: "fbz_subscription",
			})
			if err != nil || created.SourceTag != "fbz_subscription" {
				t.Fatalf("expected fbz_subscription creation to succeed, got %+v err=%v", created, err)
			}
		})
	}
}

func TestSyncFBZSubscriptionsForwardSyncIdempotencyAndRules(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			// Invalid entries should be skipped
			{ID: "", MediaType: "movie", TMDBID: 1, Title: "Missing ID", Enabled: true},
			{ID: "bad-tmdb", MediaType: "movie", TMDBID: 0, Title: "No TMDB", Enabled: true},
			{ID: "disabled-new", MediaType: "movie", TMDBID: 9001, Title: "Disabled New", Enabled: false},
			// New movie
			{ID: "fbz-m1", PluginID: "community.source.hdhive", MediaType: "movie", TMDBID: 550, Title: "搏击俱乐部", Enabled: true, AutoUnlock: true, LastStatus: "idle"},
			// TV with explicit targetSeasons
			{ID: "fbz-tv1", PluginID: "community.source.hdhive", MediaType: "tv", TMDBID: 1396, Title: "绝命毒师", Enabled: true, TargetSeasons: []int{2, 1, 2}},
			// TV with targetEpisodes only
			{ID: "fbz-tv2", PluginID: "community.source.hdhive", MediaType: "tv", TMDBID: 66732, Title: "怪奇物语", Enabled: true, TargetEpisodes: []FBZTargetEpisode{{Season: 4, Episode: 1}, {Season: 4, Episode: 2}}},
			// TV with empty seasons -> resolved via TMDBDetailResolver latest season
			{ID: "fbz-tv3", PluginID: "community.source.hdhive", MediaType: "tv", TMDBID: 95396, Title: "人生切割术", Enabled: true},
			// TV with empty seasons and no TMDB detail -> fallback season 1
			{ID: "fbz-tv4", PluginID: "community.source.hdhive", MediaType: "tv", TMDBID: 88888, Title: "兜底剧集", Enabled: true},
			// Movie that already exists locally as manual -> must NOT overwrite source_tag or rules
			{ID: "fbz-m-existing", PluginID: "community.source.hdhive", MediaType: "movie", TMDBID: 693134, Title: "沙丘2", Enabled: true},
		},
	}
	resolver := &stubTMDBDetailResolver{
		byID: map[int64]*TMDBMetadataMatch{
			550:   {TMDBID: 550, MediaType: "movie", OriginalTitle: "Fight Club", Year: 1999, PosterPath: "/fc.jpg", Overview: "Soap"},
			95396: {TMDBID: 95396, MediaType: "tv", OriginalTitle: "Severance", Year: 2022, PosterPath: "/sev.jpg", LatestSeason: 2, SeasonEpisodes: map[int]int{2: 10}},
		},
	}
	svc, _, _ := newTestService(t, WithFBZSubscriptionsClient(fbzClient), WithTMDBResolver(resolver))

	// Pre-create manual subscription with custom include_regex
	manualSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:        "沙丘2",
		MediaType:    "movie",
		TMDBID:       693134,
		SourceTag:    "manual",
		IncludeRegex: "REMUX",
	})
	if err != nil {
		t.Fatal(err)
	}

	res, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatalf("SyncFBZSubscriptions failed: %v", err)
	}
	if res.Created != 6 || res.Linked != 1 || res.Skipped != 3 {
		t.Fatalf("unexpected sync counts: %+v", res)
	}
	// MUST NOT call PatchSubscription during import!
	if len(fbzClient.patchCalls) != 0 {
		t.Fatalf("import must not mutate FBZ subscriptions, got patches: %+v", fbzClient.patchCalls)
	}

	// Verify movie TMDB enrichment & default template & fbz_linked
	mList, err := svc.ListContents(ctx, ContentFilter{SourceTag: "fbz_subscription"})
	if err != nil || mList.Total != 6 {
		t.Fatalf("expected 6 fbz_subscription rows, got total=%d err=%v", mList.Total, err)
	}
	var foundMovie, foundTV3, foundTV4 *ContentSubscription
	for i := range mList.Items {
		it := &mList.Items[i]
		if !it.FBZLinked {
			t.Fatalf("expected FBZLinked=true on %+v", it)
		}
		switch it.TMDBID {
		case 550:
			foundMovie = it
		case 95396:
			foundTV3 = it
		case 88888:
			foundTV4 = it
		}
	}
	if foundMovie == nil || foundMovie.PosterPath != "/fc.jpg" || foundMovie.Year != 1999 || foundMovie.OriginalTitle != "Fight Club" || foundMovie.RuleTemplateID == nil {
		t.Fatalf("unexpected enriched movie: %+v", foundMovie)
	}
	if foundTV3 == nil || foundTV3.Season != 2 || foundTV3.TotalEpisodes != 10 {
		t.Fatalf("expected TV3 latest season=2 total=10, got %+v", foundTV3)
	}
	if foundTV4 == nil || foundTV4.Season != 1 {
		t.Fatalf("expected TV4 fallback season=1, got %+v", foundTV4)
	}

	// Verify pre-existing manual subscription preserved source_tag & rules, and gained FBZLinked=true
	gotManual, err := svc.GetContent(ctx, manualSub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotManual.SourceTag != "manual" || gotManual.IncludeRegex != "REMUX" || !gotManual.FBZLinked {
		t.Fatalf("manual subscription altered or not linked: %+v", gotManual)
	}

	// Second sync must be idempotent
	res2, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Created != 0 || res2.Linked != 0 || res2.Paused != 0 || res2.Resumed != 0 || len(fbzClient.patchCalls) != 0 {
		t.Fatalf("expected idempotent second sync, got %+v patches=%+v", res2, fbzClient.patchCalls)
	}
}

func TestSyncFBZSubscriptionsTransientErrorUnsupportedAndStateTransitions(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{ID: "fbz-a", MediaType: "movie", TMDBID: 101, Title: "片A", Enabled: true},
			{ID: "fbz-b", MediaType: "movie", TMDBID: 102, Title: "片B", Enabled: true},
			// Two FBZ subscriptions pointing to same movie (multi-link protection)
			{ID: "fbz-c1", MediaType: "movie", TMDBID: 103, Title: "片C", Enabled: true},
			{ID: "fbz-c2", MediaType: "movie", TMDBID: 103, Title: "片C", Enabled: true},
		},
	}
	svc, _, _ := newTestService(t, WithFBZSubscriptionsClient(fbzClient))
	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Unsupported endpoint returns Unsupported=true, nil error
	fbzClient.listErr = ErrFBZSubscriptionsUnsupported
	unsupRes, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil || !unsupRes.Unsupported {
		t.Fatalf("expected Unsupported=true nil err, got %+v err=%v", unsupRes, err)
	}

	// 2. Transient error must NOT unlink or pause any existing subscriptions
	fbzClient.listErr = errors.New("network timeout")
	if _, err := svc.SyncFBZSubscriptions(ctx); err == nil {
		t.Fatal("expected transient error")
	}
	fbzClient.listErr = nil
	listAfterErr, _ := svc.ListContents(ctx, ContentFilter{SourceTag: "fbz_subscription"})
	for _, it := range listAfterErr.Items {
		if it.Status != StatusActive || !it.FBZLinked {
			t.Fatalf("transient error must not alter subscription: %+v", it)
		}
	}

	// 3. Remote enabled 1->0 on fbz-a pauses 片A; 1->0 on fbz-c1 keeps 片C active (fbz-c2 still enabled);
	//    fbz-b vanishes -> unlinked and paused with last_error='FBZ 侧订阅已移除'
	fbzClient.items = []FBZSubscriptionItem{
		{ID: "fbz-a", MediaType: "movie", TMDBID: 101, Title: "片A", Enabled: false},
		{ID: "fbz-c1", MediaType: "movie", TMDBID: 103, Title: "片C", Enabled: false},
		{ID: "fbz-c2", MediaType: "movie", TMDBID: 103, Title: "片C", Enabled: true},
	}
	resTrans, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resTrans.Paused != 2 || resTrans.Unlinked != 1 {
		t.Fatalf("expected 2 paused and 1 unlinked, got %+v", resTrans)
	}

	byTMDB := map[int64]ContentSubscription{}
	all, _ := svc.ListContents(ctx, ContentFilter{PageSize: 50})
	for _, it := range all.Items {
		byTMDB[it.TMDBID] = it
	}
	if byTMDB[101].Status != StatusPaused || byTMDB[101].Enabled {
		t.Fatalf("expected 片A paused, got %+v", byTMDB[101])
	}
	if byTMDB[102].Status != StatusPaused || byTMDB[102].FBZLinked || byTMDB[102].LastError != "FBZ 侧订阅已移除" {
		t.Fatalf("expected 片B unlinked & paused with error, got %+v", byTMDB[102])
	}
	if byTMDB[103].Status != StatusActive || !byTMDB[103].Enabled {
		t.Fatalf("expected 片C kept active due to fbz-c2, got %+v", byTMDB[103])
	}

	// 4. Remote enabled 0->1 on fbz-a resumes 片A
	fbzClient.items[0].Enabled = true
	resResume, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resResume.Resumed != 1 {
		t.Fatalf("expected 1 resumed, got %+v", resResume)
	}
	subA, _ := svc.GetContent(ctx, byTMDB[101].ID)
	if subA.Status != StatusActive || !subA.Enabled {
		t.Fatalf("expected 片A resumed, got %+v", subA)
	}
}

func TestFBZReverseSyncOnCompletePauseResumeDeleteAndRetry(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{ID: "fbz-movie", MediaType: "movie", TMDBID: 501, Title: "电影501", Enabled: true},
			{ID: "fbz-tv-multi", MediaType: "tv", TMDBID: 502, Title: "多季剧502", Enabled: true, TargetSeasons: []int{1, 2}},
		},
	}
	svc, _, _ := newTestService(t, WithFBZSubscriptionsClient(fbzClient))
	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}

	all, _ := svc.ListContents(ctx, ContentFilter{PageSize: 50})
	var movieID, tvS1ID, tvS2ID int64
	for _, it := range all.Items {
		switch {
		case it.TMDBID == 501:
			movieID = it.ID
		case it.TMDBID == 502 && it.Season == 1:
			tvS1ID = it.ID
		case it.TMDBID == 502 && it.Season == 2:
			tvS2ID = it.ID
		}
	}
	if movieID == 0 || tvS1ID == 0 || tvS2ID == 0 {
		t.Fatalf("missing synced rows: movie=%d s1=%d s2=%d", movieID, tvS1ID, tvS2ID)
	}

	// 1. Library reconcile completes movie -> transient PATCH error keeps fbz_enabled=1 -> next sync retries & succeeds
	fbzClient.patchErr = errors.New("temporary 503")
	svc.autoHandlers = AutoRunnerHandlers{
		MovieInLibrary: func(_ context.Context, tmdbID int64) (bool, error) {
			return tmdbID == 501, nil
		},
		SeasonInventory: func(_ context.Context, _ int64, _ int) (SeasonInventory, error) {
			return SeasonInventory{Present: []int{}, Aired: []int{1}, Total: 10}, nil
		},
	}
	if err := svc.ReconcileSubscriptionsWithLibrary(ctx); err != nil {
		t.Fatal(err)
	}
	if len(fbzClient.patchCalls) == 0 || fbzClient.patchCalls[0].SubID != "fbz-movie" || fbzClient.patchCalls[0].Patch.Enabled == nil || *fbzClient.patchCalls[0].Patch.Enabled != false {
		t.Fatalf("expected reverse pause patch attempt for fbz-movie, got %+v", fbzClient.patchCalls)
	}
	// Clear transient error and retry via SyncFBZSubscriptions -> must reconcile and patch enabled=false
	fbzClient.resetCalls()
	fbzClient.patchErr = nil
	reconcileRes, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reconcileRes.Reconciled != 1 || len(fbzClient.patchCalls) != 1 || fbzClient.patchCalls[0].SubID != "fbz-movie" {
		t.Fatalf("expected compensation retry to reconcile fbz-movie, res=%+v calls=%+v", reconcileRes, fbzClient.patchCalls)
	}

	// 2. Manual pause on TV S1 alone must NOT pause fbz-tv-multi (S2 still active)
	fbzClient.resetCalls()
	f := false
	if _, err := svc.UpdateContent(ctx, tvS1ID, ContentUpsertRequest{
		Title: "多季剧502", MediaType: "tv", TMDBID: 502, Season: 1, Enabled: &f, Status: StatusPaused,
	}); err != nil {
		t.Fatal(err)
	}
	if len(fbzClient.patchCalls) != 0 {
		t.Fatalf("pausing only S1 must not pause multi-season FBZ sub, got %+v", fbzClient.patchCalls)
	}

	// Batch pause S2 -> now both S1 & S2 inactive -> pauses fbz-tv-multi
	if _, err := svc.BatchContents(ctx, BatchContentRequest{Action: "pause", IDs: []int64{tvS2ID}}); err != nil {
		t.Fatal(err)
	}
	if len(fbzClient.patchCalls) != 1 || fbzClient.patchCalls[0].SubID != "fbz-tv-multi" || *fbzClient.patchCalls[0].Patch.Enabled != false {
		t.Fatalf("expected fbz-tv-multi pause patch, got %+v", fbzClient.patchCalls)
	}

	// Batch enable S1 -> resumes fbz-tv-multi
	fbzClient.resetCalls()
	if _, err := svc.BatchContents(ctx, BatchContentRequest{Action: "enable", IDs: []int64{tvS1ID}}); err != nil {
		t.Fatal(err)
	}
	if len(fbzClient.patchCalls) != 1 || fbzClient.patchCalls[0].SubID != "fbz-tv-multi" || *fbzClient.patchCalls[0].Patch.Enabled != true {
		t.Fatalf("expected fbz-tv-multi resume patch, got %+v", fbzClient.patchCalls)
	}

	// 3. Delete S1 -> S2 still linked -> MUST NOT delete fbz-tv-multi
	fbzClient.resetCalls()
	if err := svc.DeleteContent(ctx, tvS1ID); err != nil {
		t.Fatal(err)
	}
	if len(fbzClient.deleteCalls) != 0 {
		t.Fatalf("deleting S1 must not delete multi-season FBZ sub, got %+v", fbzClient.deleteCalls)
	}

	// Batch delete remaining S2 and movie -> both reach 0 links -> delete both in FBZ
	if _, err := svc.BatchContents(ctx, BatchContentRequest{Action: "delete", IDs: []int64{tvS2ID, movieID}}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(fbzClient.deleteCalls)
	wantDeletes := []string{"fbz-movie", "fbz-tv-multi"}
	if !slices.Equal(fbzClient.deleteCalls, wantDeletes) {
		t.Fatalf("expected FBZ deletes %v, got %v", wantDeletes, fbzClient.deleteCalls)
	}
}

func TestFBZSubscriptionIncludedInAutoRunnerPTAndHTTPRoute(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{ID: "fbz-auto-1", MediaType: "movie", TMDBID: 777, Title: "自动巡检电影", Enabled: true},
		},
	}
	searched := false
	svc, _, _ := newTestService(
		t,
		WithFBZSubscriptionsClient(fbzClient),
		WithResourceSearcher(func(_ context.Context, q resources.Query) resources.Result {
			if q.TMDBID == 777 {
				searched = true
			}
			return resources.Result{AttemptedProviders: []string{"hdhive"}, Reasons: map[string]resources.Code{"hdhive": resources.Code("no_match")}}
		}),
	)

	// 1. Test HTTP route POST /api/subscription-center/fbz-sync
	router := chi.NewRouter()
	svc.MountRoutes(router)
	req := httptest.NewRequest(http.MethodPost, "/api/subscription-center/fbz-sync", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from POST /fbz-sync, got %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status string        `json:"status"`
		Data   FBZSyncResult `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "success" || resp.Data.Created != 1 {
		t.Fatalf("unexpected /fbz-sync payload: %+v", resp)
	}

	// 2. Verify ListActiveContents (PTSub) includes fbz_subscription
	activePT, err := svc.ListActiveContents(ctx)
	if err != nil || len(activePT) != 1 || activePT[0].SourceTag != "fbz_subscription" {
		t.Fatalf("ListActiveContents must include fbz_subscription, got %+v err=%v", activePT, err)
	}

	// 3. Verify runContentAuto picks up fbz_subscription
	svc.autoHandlers = AutoRunnerHandlers{
		MovieInLibrary: func(_ context.Context, _ int64) (bool, error) { return false, nil },
	}
	count, err := svc.runContentAuto(ctx, false)
	if err != nil || count != 1 || !searched {
		t.Fatalf("expected runContentAuto to search fbz_subscription, count=%d searched=%v err=%v", count, searched, err)
	}
}
