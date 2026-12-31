package subscription

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func openWashSourcesTestService(t *testing.T) *Service {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return svc
}

func TestTryWashCloudUsesEnabledUnifiedSourcesAndFiltersDisabled(t *testing.T) {
	ctx := context.Background()
	svc := openWashSourcesTestService(t)

	// Enable wash with cloud strategy targeting 4K.
	if _, err := svc.UpdateWashConfig(ctx, WashConfig{
		Enabled:         true,
		Source:          WashSourceCloud,
		TargetQuality:   WashQuality4K,
		IntervalMinutes: 180,
		MaxPerRun:       10,
	}); err != nil {
		t.Fatalf("UpdateWashConfig: %v", err)
	}

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		TMDBID:    438631,
		MediaType: "movie",
		Title:     "沙丘",
		Year:      2021,
	})
	if err != nil {
		t.Fatalf("CreateContent: %v", err)
	}
	if _, err := svc.store.writer.ExecContext(ctx, `UPDATE content_subscriptions SET status = ? WHERE id = ?`, StatusWashPending, sub.ID); err != nil {
		t.Fatalf("mark wash_pending: %v", err)
	}

	// Simulate subscription-center enabled sources: sidhub + mikan enabled, aiying disabled.
	var searchedProviders []string
	var transferredProvider string
	svc.AttachUnifiedResourcePipeline(UnifiedResourcePipeline{
		Search: func(_ context.Context, q resources.Query) resources.Result {
			searchedProviders = []string{"sidhub", "mikan"}
			return resources.Result{
				AttemptedProviders: searchedProviders,
				ProviderLabels:     map[string]string{"sidhub": "SidHub", "mikan": "蜜柑计划"},
				ProviderCounts:     map[string]int{"sidhub": 1, "mikan": 1},
				Reasons:            map[string]resources.Code{},
				Items: []map[string]any{
					{
						"provider":         "sidhub",
						"provider_label":   "SidHub",
						"slug":             "sidhub:101",
						"title":            "沙丘 2021 1080p WEB-DL",
						"share_url":        "https://115.com/s/low1080",
						"check_115_status": "valid",
					},
					{
						"provider":         "mikan",
						"provider_label":   "蜜柑计划",
						"slug":             "mikan:202",
						"title":            "沙丘 2021 2160p 4K HDR10 HEVC",
						"magnet":           "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
						"check_115_status": "valid",
					},
				},
			}
		},
		Transfer: func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
			transferredProvider = req.Candidate.Provider
			return &TransferOutcome{
				Triggered: true,
				Success:   true,
				Provider:  req.Candidate.Provider,
				Candidate: req.Candidate.Title,
				Message:   "已提交 115 洗版转存",
			}, nil
		},
	})
	svc.autoHandlers.MovieQuality = func(context.Context, int64) (LibraryQuality, error) {
		return LibraryQuality{Exists: true, MinHeight: 1080, MaxHeight: 1080}, nil
	}

	res, err := svc.RunWash(ctx, WashRunRequest{SubscriptionID: sub.ID, DryRun: false})
	if err != nil {
		t.Fatalf("RunWash: %v", err)
	}
	if !reflect.DeepEqual(searchedProviders, []string{"sidhub", "mikan"}) {
		t.Fatalf("expected enabled sources [sidhub mikan], got %v", searchedProviders)
	}
	if res.WashedCount != 1 || len(res.Items) != 1 {
		t.Fatalf("expected 1 washed item, got %+v", res)
	}
	if transferredProvider != "mikan" || res.Items[0].Provider != "mikan" {
		t.Fatalf("expected 4K candidate from mikan to be washed (skipping 1080p sidhub), got provider=%q item=%+v", transferredProvider, res.Items[0])
	}
}
