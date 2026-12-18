package community_test

// request_events_test.go covers the media_request_events port: recording
// (truncation, defaults, failure isolation), newest-first retrieval, and the
// in-memory store path.

import (
	"context"
	"strings"
	"testing"

	"mediahub-go/internal/domain/community"
)

func newEventsService(t *testing.T) *community.Service {
	t.Helper()
	mgr := openTestDB(t)
	svc := community.NewService(community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return svc
}

func TestRecordRequestEventSQLPath(t *testing.T) {
	svc := newEventsService(t)
	ctx := context.Background()

	ok := svc.RecordRequestEvent(ctx, community.RequestEvent{
		TMDBID: 100, Season: 2, EventType: "submitted",
		Source: "user_web", ActorID: "u-1", ActorName: "Alice",
		Message: "用户提交求片",
		Details: map[string]any{"title": "Severance"},
	})
	if !ok {
		t.Fatalf("RecordRequestEvent returned false")
	}
	ok = svc.RecordRequestEvent(ctx, community.RequestEvent{
		TMDBID: 100, Season: 2, EventType: "approve",
		FromStatus: ptr(0), ToStatus: ptr(1),
		Message: strings.Repeat("长", 1500), // must truncate to 1000 runes
	})
	if !ok {
		t.Fatalf("second RecordRequestEvent returned false")
	}

	events, err := svc.GetRequestEvents(ctx, 100, 2, 50)
	if err != nil {
		t.Fatalf("GetRequestEvents: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	// Newest first (ORDER BY id DESC).
	if events[0].EventType != "approve" || events[1].EventType != "submitted" {
		t.Fatalf("expected newest-first ordering, got %s then %s", events[0].EventType, events[1].EventType)
	}
	if runes := []rune(events[0].Message); len(runes) != 1000 {
		t.Fatalf("expected message truncated to 1000 runes, got %d", len(runes))
	}
	if events[1].Details["title"] != "Severance" {
		t.Fatalf("details not preserved: %v", events[1].Details)
	}
	if events[1].Source != "user_web" {
		t.Fatalf("source not preserved: %q", events[1].Source)
	}
	if events[0].FromStatus == nil || *events[0].FromStatus != 0 || events[0].ToStatus == nil || *events[0].ToStatus != 1 {
		t.Fatalf("status transitions not preserved: %+v", events[0])
	}
	// Other tickets are not returned.
	other, _ := svc.GetRequestEvents(ctx, 101, 2, 50)
	if len(other) != 0 {
		t.Fatalf("expected no events for other ticket, got %d", len(other))
	}
	// Label mapping matches the legacy EVENT_LABELS table.
	if community.RequestEventLabel("quick_import_admin_approved") != "管理员通过审核" {
		t.Fatalf("unexpected label: %s", community.RequestEventLabel("quick_import_admin_approved"))
	}
}

func TestRecordRequestEventDefaultsAndIsolation(t *testing.T) {
	svc := newEventsService(t)
	ctx := context.Background()

	// Empty event type defaults to status_changed; empty source to system.
	ok := svc.RecordRequestEvent(ctx, community.RequestEvent{TMDBID: 200, Season: 0})
	if !ok {
		t.Fatalf("RecordRequestEvent returned false")
	}
	events, err := svc.GetRequestEvents(ctx, 200, 0, 10)
	if err != nil || len(events) != 1 {
		t.Fatalf("GetRequestEvents: %v %v", err, events)
	}
	if events[0].EventType != "status_changed" || events[0].Source != "system" {
		t.Fatalf("unexpected defaults: %+v", events[0])
	}
	// Non-positive tmdb_id is rejected without touching the store.
	if svc.RecordRequestEvent(ctx, community.RequestEvent{TMDBID: 0, Season: 0, EventType: "x"}) {
		t.Fatalf("expected tmdb_id<=0 to be rejected")
	}
}

func TestRecordRequestEventMemoryPath(t *testing.T) {
	// No DB handles => in-memory store.
	svc := community.NewService()
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if !svc.RecordRequestEvent(ctx, community.RequestEvent{
			TMDBID: 300, Season: 1, EventType: "submitted", Message: "m",
		}) {
			t.Fatalf("mem RecordRequestEvent %d failed", i)
		}
	}
	events, err := svc.GetRequestEvents(ctx, 300, 1, 10)
	if err != nil {
		t.Fatalf("GetRequestEvents: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("expected 3 events, got %d", len(events))
	}
	if events[0].ID <= events[2].ID {
		t.Fatalf("expected newest first in memory path: %+v", events)
	}
}

func ptr(v int) *int { return &v }
