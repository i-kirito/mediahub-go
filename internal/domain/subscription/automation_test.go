package subscription

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

func TestSubscriptionSourceMigrationPreservesRowsIndexesSequence(t *testing.T) {
	ctx := context.Background()
	svc, _, mgr := newTestService(t)
	writer := mgr.MediaHub.Writer
	var currentDDL string
	if err := writer.QueryRowContext(ctx, "SELECT sql FROM sqlite_schema WHERE name = 'content_subscriptions'").Scan(&currentDDL); err != nil {
		t.Fatal(err)
	}
	legacy := strings.Replace(currentDDL, "('manual', 'popular', 'mp_import', 'request', 'gap_autofill')", "('manual', 'popular', 'mp_import')", 1)
	for _, column := range []string{"external_ref", "next_check_at", "last_provider", "requester_name"} {
		legacy = strings.Replace(legacy, column+" TEXT NOT NULL DEFAULT '',", "", 1)
	}
	for _, stmt := range []string{
		"DROP TABLE subscription_request_links", "DROP TABLE content_subscriptions", legacy,
		"CREATE INDEX fixture_subscription_title ON content_subscriptions (title)",
		`INSERT INTO content_subscriptions (id, title, media_type, tmdb_id, season, source_tag, status, rule_template_id,
			downloaded_episodes_json, last_error) VALUES (17,'Fixture','tv',2199,2,'mp_import','paused',1,'[1,4]','retained')`,
		"UPDATE sqlite_sequence SET seq = 43 WHERE name = 'content_subscriptions'",
	} {
		if _, err := writer.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := svc.EnsureSchema(ctx); err != nil {
			t.Fatal(err)
		}
	}
	row, err := svc.GetContent(ctx, 17)
	if err != nil || row.SourceTag != "mp_import" || row.Status != "paused" || row.LastError != "retained" ||
		row.ExternalRef != "" || row.RuleTemplateID == nil || *row.RuleTemplateID != 1 || !slices.Equal(row.DownloadedEpisodes, []int{1, 4}) {
		t.Fatalf("legacy row changed: %+v, %v", row, err)
	}
	var index string
	err = writer.QueryRowContext(ctx, "SELECT tbl_name FROM sqlite_schema WHERE name = 'fixture_subscription_title'").Scan(&index)
	if err != nil || index != "content_subscriptions" {
		t.Fatalf("custom index was lost: %q, %v", index, err)
	}
	added, err := svc.CreateContent(ctx, ContentUpsertRequest{Title: "New fixture", MediaType: "tv", TMDBID: 2452, Season: 1, SourceTag: "gap_autofill"})
	if err != nil || added.ID != 44 {
		t.Fatalf("unexpected post-migration ID: %+v, %v", added, err)
	}
}

func TestNewRequestReactivatesCardWithoutReapplyingUnchangedApproval(t *testing.T) {
	for _, previous := range []string{"cancelled", StatusPaused, StatusWashPending, StatusCompleted} {
		t.Run(previous, func(t *testing.T) {
			ctx := context.Background()
			svc, _, mgr := newTestService(t)
			request := RequestSubscription{ExternalRef: "portal:old", Title: "Fixture", MediaType: "movie", TMDBID: 800}
			bridge := func() {
				t.Helper()
				if err := svc.BridgeRequestSubscriptions(ctx, []RequestSubscription{request}); err != nil {
					t.Fatal(err)
				}
			}
			bridge()
			ids, err := svc.activeContentIDs(ctx, true, true, 0)
			if err != nil || len(ids) != 1 {
				t.Fatalf("first approval: ids=%v err=%v", ids, err)
			}
			id := ids[0]
			if previous == "cancelled" {
				if err := svc.CancelRequestSubscription(ctx, request.ExternalRef); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := mgr.MediaHub.Writer.ExecContext(ctx, "UPDATE content_subscriptions SET enabled = 0, status = ? WHERE id = ?", previous, id); err != nil {
					t.Fatal(err)
				}
				bridge() // Periodic sync of the same unchanged approval.
				row, err := svc.GetContent(ctx, id)
				if err != nil || row.Enabled || row.Status != previous {
					t.Fatalf("unchanged approval reset the card: %+v, %v", row, err)
				}
			}
			request.ExternalRef = "portal:new"
			bridge()
			row, err := svc.GetContent(ctx, id)
			if err != nil || !row.Enabled || row.Status != "active" || row.ExternalRef == "" {
				t.Fatalf("new approval did not reactivate existing card: %+v, %v", row, err)
			}
			if previous == "cancelled" && row.ExternalRef != request.ExternalRef {
				t.Fatalf("cancelled external ref retained: %+v", row)
			}
			ids, err = svc.activeContentIDs(ctx, true, true, 0)
			if err != nil || !slices.Equal(ids, []int64{id}) {
				t.Fatalf("reactivated card is ineligible: %v, %v", ids, err)
			}
			var fulfilled []string
			svc.autoHandlers = AutoRunnerHandlers{
				MovieInLibrary: func(context.Context, int64) (bool, error) { return true, nil },
				RequestComplete: func(_ context.Context, ref string) error {
					fulfilled = append(fulfilled, ref)
					return nil
				},
			}
			if err := svc.ReconcileSubscriptionsWithLibrary(ctx); err != nil {
				t.Fatal(err)
			}
			if row, err = svc.GetContent(ctx, id); err != nil || row.Status != StatusWashPending || row.Enabled || !slices.Contains(fulfilled, request.ExternalRef) {
				t.Fatalf("reactivated card did not reconcile into wash_pending: %+v, %v, %v", row, fulfilled, err)
			}
		})
	}
}

func TestScheduledContentCheckKeepsApprovedRequestsRunningWithSwitchOff(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 2, 3, 12, 0, 0, 0, time.UTC)
	svc, _, _ := newTestService(t, WithNowFunc(func() time.Time { return now }))
	for id, source := range []string{"manual", "popular"} {
		if _, err := svc.CreateContent(ctx, ContentUpsertRequest{Title: source, MediaType: "tv", TMDBID: FlexInt(301 + id), Season: 1, SourceTag: source}); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.BridgeRequestSubscriptions(ctx, []RequestSubscription{{ExternalRef: "fbz:weekly", Title: "Weekly", MediaType: "tv", TMDBID: 303, Season: 1}}); err != nil {
		t.Fatal(err)
	}
	var inspected []int64
	var queries []resources.Query
	var aired = []int{1, 2}
	var present = []int{1}
	svc.autoHandlers.SeasonInventory = func(_ context.Context, id int64, _ int) (SeasonInventory, error) {
		inspected = append(inspected, id)
		return SeasonInventory{Present: present, Aired: aired, Total: 4}, nil
	}
	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{Search: func(_ context.Context, q resources.Query) resources.Result {
		queries = append(queries, q)
		return resources.Result{}
	}})
	cfg, err := svc.GetAutoRunnerConfig(ctx)
	if err != nil || cfg.Enabled {
		t.Fatalf("expected switch off by default: %+v, %v", cfg, err)
	}
	svc.runScheduledContentCheck(ctx, cfg)
	now = now.Add(time.Duration(cfg.IntervalMinutes) * time.Minute)
	svc.runScheduledContentCheck(ctx, cfg)
	if len(queries) != 1 || !slices.Equal(queries[0].Episodes, []int{2}) {
		t.Fatalf("cooldown not respected: %+v", queries)
	}
	now = now.Add(time.Duration(cfg.CooldownMinutes) * time.Minute)
	aired, present = []int{1, 2, 3}, []int{1, 2}
	svc.runScheduledContentCheck(ctx, cfg)
	if len(queries) != 2 || queries[1].TMDBID != 303 || !slices.Equal(queries[1].Episodes, []int{3}) ||
		slices.ContainsFunc(queries, func(q resources.Query) bool { return q.TMDBID != 303 }) {
		t.Fatalf("switch-off tick failed request retry or searched other subscriptions: %+v, %v", queries, inspected)
	}
	// Library reconciliation runs independently of auto_config.enabled so non-request full-season cards still settle.
	if !slices.Contains(inspected, 301) || !slices.Contains(inspected, 302) {
		t.Fatalf("switch-off tick should still reconcile non-request subscriptions against library: %v", inspected)
	}
	now = now.Add(time.Duration(cfg.CooldownMinutes) * time.Minute)
	cfg.Enabled = true
	if _, err := svc.UpdateAutoRunnerConfig(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	queries = nil
	svc.runScheduledContentCheck(ctx, cfg)
	if len(queries) != 3 || queries[0].TMDBID != 303 || queries[1].TMDBID != 301 || queries[2].TMDBID != 302 {
		t.Fatalf("switch-on tick did not check all sources with requests first: %+v", queries)
	}
}

func TestContentRunnerRecordsInventoryFailureWithoutSearching(t *testing.T) {
	for _, tc := range []struct {
		name, mediaType string
		err             error
	}{
		{"movie Emby unavailable", "movie", emby.ErrNotConfigured},
		{"TV Emby unavailable", "tv", emby.ErrNotConfigured},
		{"TMDB unavailable", "tv", tmdb.ErrNotConfigured},
		{"TMDB rate limit", "tv", errors.New("TMDB HTTP 429")},
		{"TMDB season network error", "tv", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			svc, _, _ := newTestService(t)
			sub, err := svc.CreateContent(ctx, ContentUpsertRequest{Title: "Fixture", MediaType: tc.mediaType, TMDBID: 999, Season: 1})
			if err != nil {
				t.Fatal(err)
			}
			svc.autoHandlers.MovieInLibrary = func(context.Context, int64) (bool, error) { return false, tc.err }
			svc.autoHandlers.SeasonInventory = func(context.Context, int64, int) (SeasonInventory, error) { return SeasonInventory{}, tc.err }
			svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
				Search: func(context.Context, resources.Query) resources.Result {
					t.Fatal("inventory failure started a search")
					return resources.Result{}
				},
				Transfer: func(context.Context, TransferRequest) (*TransferOutcome, error) {
					t.Fatal("inventory failure started a transfer")
					return nil, nil
				},
			})
			if _, err := svc.runContentAuto(ctx, false); !errors.Is(err, tc.err) {
				t.Fatalf("expected inventory error, got %v", err)
			}
			row, err := svc.GetContent(ctx, sub.ID)
			if err != nil || !strings.Contains(row.LastError, tc.err.Error()) || row.Status != "active" || row.NextCheckAt == "" {
				t.Fatalf("inventory failure not recorded: %+v, %v", row, err)
			}
		})
	}
}

func TestRequestSubscriptionRunnerPrioritizesAiredTargetsAndFulfillment(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 5, 18, 0, 0, 0, time.UTC)
	svc, _, _ := newTestService(t, WithNowFunc(func() time.Time { return now }))
	manual, err := svc.CreateContent(ctx, ContentUpsertRequest{Title: "Manual season", MediaType: "tv", TMDBID: 111, Season: 1})
	if err != nil {
		t.Fatal(err)
	}
	request := RequestSubscription{ExternalRef: "fbz:synthetic", Title: "Request season", MediaType: "tv", TMDBID: 222, Season: 1, Episodes: []int{2, 3}}
	for range 2 {
		if err := svc.BridgeRequestSubscriptions(ctx, []RequestSubscription{request}); err != nil {
			t.Fatal(err)
		}
	}
	result, err := svc.ListContents(ctx, ContentFilter{SourceTag: "request"})
	if err != nil || result.Total != 1 || result.Items[0].RuleTemplateID == nil {
		t.Fatalf("bridge created an invalid card: %+v, %v", result, err)
	}
	id := result.Items[0].ID
	inventory := []int{1}
	var queryIDs []int
	var submitted, fulfilled int
	svc.autoHandlers = AutoRunnerHandlers{
		SeasonInventory: func(_ context.Context, _ int64, _ int) (SeasonInventory, error) {
			return SeasonInventory{Present: slices.Clone(inventory), Heights: map[int]int{1: 2160}, Total: 6, Aired: []int{1, 2}}, nil
		},
		RequestComplete: func(_ context.Context, externalRef string) error {
			if externalRef != request.ExternalRef {
				t.Fatalf("wrong fulfillment reference: %q", externalRef)
			}
			fulfilled++
			return nil
		},
	}
	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(_ context.Context, q resources.Query) resources.Result {
			queryIDs = append(queryIDs, q.TMDBID)
			if q.TMDBID == 222 && (!q.Automatic || !slices.Equal(q.Episodes, []int{2})) {
				t.Fatalf("unexpected search targets: %+v", q)
			}
			return resources.Result{AttemptedProviders: []string{"aiying", "sidhub"}, Items: []map[string]any{
				{"provider": "aiying", "slug": "bad", "title": "Request S01E01-E02 1080p"},
				{"provider": "sidhub", "slug": "dead", "title": "Request S01E02 2160p", "check_115_status": "invalid"},
				{"provider": "sidhub", "slug": "live", "title": "Request S01E02 2160p", "check_115_status": "valid"},
			}}
		},
		Transfer: func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
			if req.Candidate.Slug != "live" || !slices.Equal(req.Candidate.Episodes, []int{2}) {
				t.Fatalf("selected unsafe candidate: %+v", req.Candidate)
			}
			submitted++
			return &TransferOutcome{Success: true, Provider: "sidhub"}, nil
		},
	})
	if _, err := svc.UpdateAutoRunnerConfig(ctx, AutoRunnerConfig{IntervalMinutes: 30, MaxPerRun: 1, CooldownMinutes: 120}); err != nil {
		t.Fatal(err)
	}
	if count, err := svc.runContentAuto(ctx, false); err != nil || count != 1 || !slices.Equal(queryIDs, []int{222}) {
		t.Fatalf("request should run first: %d, %v, %v", count, err, queryIDs)
	}
	sub, err := svc.GetContent(ctx, id)
	if err != nil || submitted != 1 || sub.LastProvider != "sidhub" || sub.NextCheckAt == "" ||
		sub.Status != "active" || sub.TotalEpisodes != 6 || !slices.Equal(sub.DownloadedEpisodes, []int{1}) {
		t.Fatalf("unexpected waiting state: %+v, %v", sub, err)
	}
	if count, err := svc.runContentAuto(ctx, true); count != 0 || err != nil {
		t.Fatalf("request cooldown ignored: %d, %v", count, err)
	}
	inventory = []int{1, 2, 3}
	for range 2 {
		if err := svc.ReconcileSubscriptionsWithLibrary(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if sub, err = svc.GetContent(ctx, id); err != nil || sub.Status != StatusWashPending || sub.Enabled || fulfilled != 1 {
		t.Fatalf("targeted episodes did not fulfill into wash_pending exactly once: %+v, %d, %v", sub, fulfilled, err)
	}
	if sub, err = svc.GetContent(ctx, manual.ID); err != nil || sub.Status != "active" {
		t.Fatalf("ongoing whole-season subscription completed early: %+v, %v", sub, err)
	}
	request.ExternalRef, request.Episodes = "fbz:later", []int{5}
	if err := svc.BridgeRequestSubscriptions(ctx, []RequestSubscription{request}); err != nil {
		t.Fatal(err)
	}
	svc.autoHandlers.RequestComplete = func(context.Context, string) error { return errors.New("completed before requested episode arrived") }
	if err := svc.ReconcileSubscriptionsWithLibrary(ctx); err != nil {
		t.Fatal(err)
	}
	if sub, err = svc.GetContent(ctx, id); err != nil || sub.Status != "active" {
		t.Fatalf("a new request for an unaired episode should reuse and reopen the card: %+v, %v", sub, err)
	}
}

func TestEvaluateUnifiedCandidate_HHKanStrictGuardsAndShortDramaPolicy(t *testing.T) {
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	eval := func(sub ContentSubscription, cand SearchCandidate, inspection *libraryInspection) SearchCandidate {
		cand.Matched = true
		evaluateUnifiedCandidate(sub, SearchContentRequest{inspection: inspection}, &cand, now)
		return cand
	}

	// Negative: movie rejects TV, year mismatch, sequel mismatch, fuzzy title, short drama, and future movie.
	badCases := []struct {
		name string
		sub  ContentSubscription
		cand SearchCandidate
	}{
		{
			name: "movie_rejects_tv_pack",
			sub:  ContentSubscription{Title: "狼牙行动", MediaType: "movie", TMDBID: 1004, Year: 2026},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "s1", Title: "[全集打包] 琅琊榜 S01 [全54集]"},
		},
		{
			name: "movie_rejects_year_mismatch",
			sub:  ContentSubscription{Title: "人工智能", MediaType: "movie", TMDBID: 1013, Year: 2026},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "s2", Title: "人工智能 2001 1080p", ProviderData: map[string]any{"year": "2001"}},
		},
		{
			name: "movie_rejects_sequel_mismatch",
			sub:  ContentSubscription{Title: "勇敢者游戏3：失控世界", MediaType: "movie", TMDBID: 1011, Year: 2026},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "s3", Title: "勇敢者游戏2再战巅峰 2019 1080p"},
		},
		{
			name: "tv_without_tmdb_rejects_short_drama",
			sub:  ContentSubscription{Title: "不羡鸳鸯只羡仙", MediaType: "tv", TMDBID: 0, Year: 2026, Season: 1},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "s4", Title: "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集].2026.2160p"},
		},
		{
			name: "unreleased_future_movie_rejected",
			sub:  ContentSubscription{Title: "养蜂人2", MediaType: "movie", TMDBID: 1009, Year: 2027},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "s5", Title: "养蜂人2 2027 1080p"},
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			got := eval(tc.sub, tc.cand, nil)
			if got.Matched {
				t.Fatalf("expected candidate rejected, got matched=%v (sub=%+v cand=%+v)", got.Matched, tc.sub, tc.cand)
			}
		})
	}

	// Positive: valid hhkan cases including TMDB-backed short drama and bilingual Nocturne.
	goodCases := []struct {
		name string
		sub  ContentSubscription
		cand SearchCandidate
	}{
		{
			name: "short_drama_with_tmdb_allowed",
			sub:  ContentSubscription{Title: "不羡鸳鸯只羡仙", MediaType: "tv", TMDBID: 347120, Year: 2026, Season: 1},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "g1", Title: "[连载分集] · 不羡鸳鸯只羡仙[短剧][第06-08集][国语音轨/简繁英字幕].2026.2160p.WEB-DL.DDP5.1.H265.HDR-MiniTV", ProviderData: map[string]any{"card_title": "不羡鸳鸯只羡仙", "card_type": "短剧", "card_year": "2026"}},
		},
		{
			name: "bilingual_nocturne",
			sub:  ContentSubscription{Title: "夜行杀机", OriginalTitle: "Nocturne", MediaType: "tv", TMDBID: 2003, Year: 2026, Season: 1},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "g2", Title: "夜曲 · [连载分集] · 夜曲[杜比视界版本][第08集][简繁英字幕].Nocturne.S01.2160p.Apple.TV/.WEB-DL.DDP.5.1.Atmos.DV.H.265-BlackTV", ProviderData: map[string]any{"card_title": "夜曲", "card_type": "剧集", "card_year": "2026", "filename": "[连载分集] · 夜曲[杜比视界版本][第08集][简繁英字幕].Nocturne.S01.2160p.Apple.TV/.WEB-DL.DDP.5.1.Atmos.DV.H.265-BlackTV"}},
		},
		{
			name: "menggui_leyuan_movie",
			sub:  ContentSubscription{Title: "猛鬼乐园", MediaType: "movie", TMDBID: 2002, Year: 2026},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "g3", Title: "猛鬼乐园[简繁英字幕].Kijsada.Paradise.2026.1080p.NF.WEB-DL.DDP.5.1.H.264-DreamHD", ProviderData: map[string]any{"card_title": "猛鬼乐园", "card_type": "电影", "card_year": "2026"}},
		},
		{
			name: "lego_ninjago_s4",
			sub:  ContentSubscription{Title: "乐高幻影忍者：神龙崛起", MediaType: "tv", TMDBID: 2004, Year: 2023, Season: 4},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "g4", Title: "乐高幻影忍者神龙崛起 · [全集] · 乐高幻影忍者：神龙崛起[全10集][国英多音轨+简繁英字幕].1080p.NF.WEB-DL.DDP5.1.H264-LelveTV", ProviderData: map[string]any{"card_title": "乐高幻影忍者神龙崛起", "card_type": "动漫", "card_episodes": "全10集", "card_year": "2026"}},
		},
		{
			name: "young_justice_s4",
			sub:  ContentSubscription{Title: "少年正义联盟", OriginalTitle: "Young Justice", MediaType: "tv", TMDBID: 2009, Year: 2010, Season: 4},
			cand: SearchCandidate{Provider: resources.HHKan, Slug: "g5", Title: "少年正义联盟第四季 · [第04集] · Young.Justice.S04E04.Involuntary.1080p.HMAX.WEBRip.DD5.1.x264-NTb", ProviderData: map[string]any{"card_title": "少年正义联盟第四季", "card_type": "动漫", "card_year": "2021"}},
		},
	}
	for _, tc := range goodCases {
		t.Run(tc.name, func(t *testing.T) {
			got := eval(tc.sub, tc.cand, nil)
			if !got.Matched {
				t.Fatalf("expected candidate matched, rejected with %q", got.RejectReason)
			}
		})
	}
}

func TestRunContentOnce_SkipsUnreleasedFutureMovieSearch(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	svc, _, _ := newTestService(t, WithNowFunc(func() time.Time { return now }))
	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "养蜂人2", MediaType: "movie", TMDBID: 1009, Year: 2027,
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.autoHandlers.MovieInLibrary = func(context.Context, int64) (bool, error) { return false, nil }
	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(context.Context, resources.Query) resources.Result {
			t.Fatal("unreleased future movie must not trigger automatic search")
			return resources.Result{}
		},
	})
	cfg := AutoRunnerConfig{Enabled: true, IntervalMinutes: 30, MaxPerRun: 10, CooldownMinutes: 60}
	if err := svc.runContentOnce(ctx, sub.ID, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetContent(ctx, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.LastError, "未上映电影") {
		t.Fatalf("expected unreleased movie status message, got %q", got.LastError)
	}
}
