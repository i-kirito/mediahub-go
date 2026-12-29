package web

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func TestSubscriptionWashPTHandlerUnconfiguredReturnsSkipped(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	ptSvc := ptsub.NewService(
		ptsub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("0123456789abcdef0123456789abcdef")),
		ptsub.WithSubscriptionService(subSvc),
	)
	if err := ptSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	handler := NewSubscriptionWashPTHandler(ptSvc)
	outcome, err := handler(ctx, subscription.ContentSubscription{
		ID: 1, Title: "心诉", MediaType: "tv", Season: 1, Status: subscription.StatusWashPending,
	}, 1080, subscription.WashQuality4K, false)
	if err != nil {
		t.Fatalf("expected clean skipped outcome without error, got err=%v", err)
	}
	if !outcome.Skipped || !strings.Contains(outcome.Message, "未配置可用 PT 站点或下载器") {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
}
