package subscription

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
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
	if sub, err = svc.GetContent(ctx, id); err != nil || sub.Status != "completed" || fulfilled != 1 {
		t.Fatalf("targeted episodes did not fulfill exactly once: %+v, %d, %v", sub, fulfilled, err)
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
