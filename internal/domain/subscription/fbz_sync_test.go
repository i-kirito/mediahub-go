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
	onList       func(context.Context)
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

func (c *stubFBZSubscriptionsClient) ListSubscriptions(ctx context.Context) ([]FBZSubscriptionItem, error) {
	c.mu.Lock()
	listErr := c.listErr
	onList := c.onList
	out := make([]FBZSubscriptionItem, len(c.items))
	copy(out, c.items)
	c.mu.Unlock()

	if onList != nil {
		onList(ctx)
	}
	if listErr != nil {
		return nil, listErr
	}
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

func TestFBZUpdateContentManualRuleEditDoesNotTriggerReversePauseOrResume(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{ID: "fbz-manual-1", MediaType: "movie", TMDBID: 6101, Title: "跨来源影片1", Enabled: false},
			{ID: "fbz-manual-2", MediaType: "movie", TMDBID: 6102, Title: "跨来源影片2", Enabled: true},
		},
	}
	svc, _, _ := newTestService(t, WithFBZSubscriptionsClient(fbzClient))

	trueVal := true
	falseVal := false
	activeManual, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "跨来源影片1",
		MediaType: "movie",
		TMDBID:    6101,
		SourceTag: "manual",
		Enabled:   &trueVal,
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatal(err)
	}
	pausedManual, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "跨来源影片2",
		MediaType: "movie",
		TMDBID:    6102,
		SourceTag: "manual",
		Enabled:   &falseVal,
		Status:    StatusPaused,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Link both manual subscriptions to FBZ subscriptions with opposite enabled states.
	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	fbzClient.resetCalls()

	// Edit rule field on active manual sub (keeping enabled=true, status=active): must NOT trigger FBZ resume.
	if _, err := svc.UpdateContent(ctx, activeManual.ID, ContentUpsertRequest{
		Title:        "跨来源影片1",
		MediaType:    "movie",
		TMDBID:       6101,
		IncludeRegex: "2160p",
		Enabled:      &trueVal,
		Status:       StatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	// Edit rule field on paused manual sub (keeping enabled=false, status=paused): must NOT trigger FBZ pause.
	if _, err := svc.UpdateContent(ctx, pausedManual.ID, ContentUpsertRequest{
		Title:        "跨来源影片2",
		MediaType:    "movie",
		TMDBID:       6102,
		IncludeRegex: "REMUX",
		Enabled:      &falseVal,
		Status:       StatusPaused,
	}); err != nil {
		t.Fatal(err)
	}
	if len(fbzClient.patchCalls) != 0 {
		t.Fatalf("editing rule fields without state transition must not call FBZ patch, got %+v", fbzClient.patchCalls)
	}
}

func TestFBZDeleteTransientErrorCompensatesAndDoesNotResurrect(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{ID: "fbz-del-1", MediaType: "movie", TMDBID: 6201, Title: "瞬时删除失败电影", Enabled: true},
		},
	}
	svc, _, mgr := newTestService(t, WithFBZSubscriptionsClient(fbzClient))

	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListContents(ctx, ContentFilter{PageSize: 10})
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("expected 1 synced item, got %+v err=%v", list, err)
	}
	subID := list.Items[0].ID

	// DeleteContent hits transient FBZ DELETE failure -> persisted in subscription_fbz_pending_deletes.
	fbzClient.deleteErr = errors.New("temporary 503")
	if err := svc.DeleteContent(ctx, subID); err != nil {
		t.Fatal(err)
	}
	if len(fbzClient.deleteCalls) != 1 || fbzClient.deleteCalls[0] != "fbz-del-1" {
		t.Fatalf("expected initial delete attempt, got %+v", fbzClient.deleteCalls)
	}
	var pendingCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_fbz_pending_deletes WHERE fbz_sub_id = 'fbz-del-1'`).Scan(&pendingCount); err != nil || pendingCount != 1 {
		t.Fatalf("expected pending delete row, got %d err=%v", pendingCount, err)
	}

	// Next sync while DELETE still fails: must NOT resurrect the deleted subscription.
	fbzClient.resetCalls()
	resStillFail, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resStillFail.Created != 0 || resStillFail.Skipped != 1 {
		t.Fatalf("expected deleted sub skipped during outage, got %+v", resStillFail)
	}
	afterOutage, err := svc.ListContents(ctx, ContentFilter{PageSize: 10})
	if err != nil || len(afterOutage.Items) != 0 {
		t.Fatalf("deleted sub must not resurrect during outage, got %+v err=%v", afterOutage, err)
	}

	// Next sync after FBZ recovers: compensates DELETE, clears pending record, and still does not resurrect.
	fbzClient.resetCalls()
	fbzClient.deleteErr = nil
	resRecovered, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(fbzClient.deleteCalls) != 1 || fbzClient.deleteCalls[0] != "fbz-del-1" {
		t.Fatalf("expected compensated delete call, got %+v", fbzClient.deleteCalls)
	}
	if resRecovered.Created != 0 || resRecovered.Skipped != 1 {
		t.Fatalf("expected compensated deleted sub not resurrected, got %+v", resRecovered)
	}
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_fbz_pending_deletes WHERE fbz_sub_id = 'fbz-del-1'`).Scan(&pendingCount); err != nil || pendingCount != 0 {
		t.Fatalf("expected pending delete row cleared, got %d err=%v", pendingCount, err)
	}
	afterRecover, err := svc.ListContents(ctx, ContentFilter{PageSize: 10})
	if err != nil || len(afterRecover.Items) != 0 {
		t.Fatalf("expected 0 local items after compensated delete, got %+v err=%v", afterRecover, err)
	}
}

func TestFBZConcurrentDeleteDuringSyncDoesNotResurrect(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{ID: "fbz-race-1", MediaType: "movie", TMDBID: 6301, Title: "并发删除电影", Enabled: true},
		},
	}
	svc, _, _ := newTestService(t, WithFBZSubscriptionsClient(fbzClient))

	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListContents(ctx, ContentFilter{PageSize: 10})
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("expected 1 synced item, got %+v err=%v", list, err)
	}
	subID := list.Items[0].ID

	// Simulate DeleteContent running concurrently while SyncFBZSubscriptions is in ListSubscriptions
	// and receives a stale remote snapshot still containing fbz-race-1.
	var deleteErr error
	fbzClient.onList = func(listCtx context.Context) {
		deleteErr = svc.DeleteContent(listCtx, subID)
	}
	res, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if deleteErr != nil {
		t.Fatalf("concurrent DeleteContent failed: %v", deleteErr)
	}
	if res.Created != 0 || res.Skipped != 1 {
		t.Fatalf("expected concurrently deleted sub skipped, got %+v", res)
	}
	afterList, err := svc.ListContents(ctx, ContentFilter{PageSize: 10})
	if err != nil || len(afterList.Items) != 0 {
		t.Fatalf("concurrently deleted sub must not resurrect, got %+v err=%v", afterList, err)
	}
}

func TestFBZManualPauseAndResumeTransientErrorCompensatesWithoutRemoteOverwrite(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{ID: "fbz-pr-1", MediaType: "movie", TMDBID: 6401, Title: "启停补偿电影", Enabled: true},
		},
	}
	svc, _, mgr := newTestService(t, WithFBZSubscriptionsClient(fbzClient))

	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListContents(ctx, ContentFilter{PageSize: 10})
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("expected 1 synced item, got %+v err=%v", list, err)
	}
	subID := list.Items[0].ID

	// 1. Manual pause hits transient PATCH error -> pending_action='pause'.
	fbzClient.patchErr = errors.New("temporary 503")
	if _, err := svc.BatchContents(ctx, BatchContentRequest{Action: "pause", IDs: []int64{subID}}); err != nil {
		t.Fatal(err)
	}
	var pendingAction string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT pending_action FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-pr-1'`).Scan(&pendingAction); err != nil || pendingAction != "pause" {
		t.Fatalf("expected pending_action='pause', got %q err=%v", pendingAction, err)
	}

	// Next sync after FBZ recovers (remote still reports enabled=true):
	// must NOT overwrite local paused state, and must reconcile PATCH enabled=false.
	fbzClient.resetCalls()
	fbzClient.patchErr = nil
	resPause, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resPause.Reconciled != 1 || resPause.Resumed != 0 {
		t.Fatalf("expected pause compensation reconciled=1 resumed=0, got %+v", resPause)
	}
	if len(fbzClient.patchCalls) != 1 || fbzClient.patchCalls[0].SubID != "fbz-pr-1" || fbzClient.patchCalls[0].Patch.Enabled == nil || *fbzClient.patchCalls[0].Patch.Enabled != false {
		t.Fatalf("expected compensated pause patch, got %+v", fbzClient.patchCalls)
	}
	gotPaused, err := svc.GetContent(ctx, subID)
	if err != nil || gotPaused.Status != StatusPaused || gotPaused.Enabled {
		t.Fatalf("local paused state must be preserved, got %+v err=%v", gotPaused, err)
	}
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT pending_action FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-pr-1'`).Scan(&pendingAction); err != nil || pendingAction != "" {
		t.Fatalf("expected cleared pending_action after pause reconcile, got %q err=%v", pendingAction, err)
	}

	// 2. Manual resume hits transient PATCH error -> pending_action='resume'.
	fbzClient.resetCalls()
	fbzClient.patchErr = errors.New("temporary 503")
	if _, err := svc.BatchContents(ctx, BatchContentRequest{Action: "enable", IDs: []int64{subID}}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT pending_action FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-pr-1'`).Scan(&pendingAction); err != nil || pendingAction != "resume" {
		t.Fatalf("expected pending_action='resume', got %q err=%v", pendingAction, err)
	}

	// Next sync after FBZ recovers (remote still reports enabled=false):
	// must NOT overwrite local active state, and must reconcile PATCH enabled=true.
	fbzClient.resetCalls()
	fbzClient.patchErr = nil
	resResume, err := svc.SyncFBZSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if resResume.Reconciled != 1 || resResume.Paused != 0 {
		t.Fatalf("expected resume compensation reconciled=1 paused=0, got %+v", resResume)
	}
	if len(fbzClient.patchCalls) != 1 || fbzClient.patchCalls[0].SubID != "fbz-pr-1" || fbzClient.patchCalls[0].Patch.Enabled == nil || *fbzClient.patchCalls[0].Patch.Enabled != true {
		t.Fatalf("expected compensated resume patch, got %+v", fbzClient.patchCalls)
	}
	gotActive, err := svc.GetContent(ctx, subID)
	if err != nil || gotActive.Status != StatusActive || !gotActive.Enabled {
		t.Fatalf("local active state must be preserved, got %+v err=%v", gotActive, err)
	}
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT pending_action FROM subscription_fbz_links WHERE fbz_sub_id = 'fbz-pr-1'`).Scan(&pendingAction); err != nil || pendingAction != "" {
		t.Fatalf("expected cleared pending_action after resume reconcile, got %q err=%v", pendingAction, err)
	}
}

func TestFBZOngoingLatestSeasonTVStaysActiveUntilOngoingClears(t *testing.T) {
	ctx := context.Background()
	fbzClient := &stubFBZSubscriptionsClient{
		configured: true,
		items: []FBZSubscriptionItem{
			{
				ID:            "fbz-ongoing-tv",
				MediaType:     "tv",
				TMDBID:        99001,
				Title:         "连载追更剧",
				Enabled:       true,
				TargetSeasons: []int{2},
			},
		},
	}
	svc, _, _ := newTestService(t, WithFBZSubscriptionsClient(fbzClient))
	if _, err := svc.SyncFBZSubscriptions(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := svc.ListContents(ctx, ContentFilter{SourceTag: "fbz_subscription", PageSize: 10})
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("expected 1 synced fbz_subscription, got %+v err=%v", list, err)
	}
	subID := list.Items[0].ID

	eps := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	ongoing := true
	svc.autoHandlers = AutoRunnerHandlers{
		SeasonInventory: func(_ context.Context, tmdbID int64, season int) (SeasonInventory, error) {
			if tmdbID != 99001 || season != 2 {
				t.Errorf("unexpected inventory lookup tmdb=%d season=%d", tmdbID, season)
			}
			return SeasonInventory{
				Present: eps,
				Aired:   eps,
				Total:   10,
				Ongoing: ongoing,
			}, nil
		},
	}

	// 1. ReconcileSubscriptionsWithLibrary must keep ongoing latest-season active without reverse-pausing FBZ.
	if err := svc.ReconcileSubscriptionsWithLibrary(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetContent(ctx, subID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusActive || !got.Enabled {
		t.Fatalf("ongoing latest-season TV must stay active after reconcile, got %+v", got)
	}
	if len(fbzClient.patchCalls) != 0 {
		t.Fatalf("ongoing latest-season TV must not reverse-pause FBZ after reconcile, got %+v", fbzClient.patchCalls)
	}

	// 2. runContentOnce must also keep it active without reverse-pausing FBZ.
	cfg, err := svc.GetAutoRunnerConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.runContentOnce(ctx, subID, cfg); err != nil {
		t.Fatal(err)
	}
	got, err = svc.GetContent(ctx, subID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusActive || !got.Enabled {
		t.Fatalf("ongoing latest-season TV must stay active after runContentOnce, got %+v", got)
	}
	if len(fbzClient.patchCalls) != 0 {
		t.Fatalf("ongoing latest-season TV must not reverse-pause FBZ after runContentOnce, got %+v", fbzClient.patchCalls)
	}

	// 3. Once Ongoing flips to false, it transitions to wash_pending and reverse-pauses FBZ.
	ongoing = false
	if err := svc.ReconcileSubscriptionsWithLibrary(ctx); err != nil {
		t.Fatal(err)
	}
	got, err = svc.GetContent(ctx, subID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusWashPending || got.Enabled {
		t.Fatalf("completed non-ongoing TV must transition to wash_pending, got %+v", got)
	}
	if len(fbzClient.patchCalls) != 1 || fbzClient.patchCalls[0].SubID != "fbz-ongoing-tv" ||
		fbzClient.patchCalls[0].Patch.Enabled == nil || *fbzClient.patchCalls[0].Patch.Enabled != false {
		t.Fatalf("expected reverse-pause PatchSubscription(enabled=false), got %+v", fbzClient.patchCalls)
	}
}
