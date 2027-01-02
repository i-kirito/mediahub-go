package library

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
)

func TestActiveGapSubscriptionsProtectsAssistantPausedShows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "gap_owner.db")
	db, err := sql.Open("sqlite", dbPath+"?_pragma=foreign_keys(ON)")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	defer db.Close()

	for _, stmt := range []string{
		`CREATE TABLE content_subscriptions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			media_type TEXT NOT NULL,
			tmdb_id INTEGER NOT NULL,
			season INTEGER NOT NULL,
			enabled INTEGER NOT NULL,
			status TEXT NOT NULL
		)`,
		`INSERT INTO content_subscriptions (id, media_type, tmdb_id, season, enabled, status) VALUES
			(1, 'tv', 101, 1, 1, 'active'),
			(2, 'tv', 102, 1, 0, 'paused'),
			(3, 'tv', 103, 1, 0, 'paused'),
			(4, 'tv', 104, 1, 0, 'completed')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %s: %v", stmt, err)
		}
	}

	svc := &Service{dbReader: db, dbWriter: db}
	svc.autoFill.pipeline = &GapResourcePipeline{}

	// 1. Without subscription_lifecycle_states table: graceful fallback to active only.
	owned, err := svc.activeGapSubscriptions(context.Background())
	if err != nil {
		t.Fatalf("fallback query failed: %v", err)
	}
	if !owned[gapSubscriptionKey{101, 1}] || owned[gapSubscriptionKey{102, 1}] || owned[gapSubscriptionKey{103, 1}] || owned[gapSubscriptionKey{104, 1}] {
		t.Fatalf("unexpected fallback ownership: %+v", owned)
	}

	// 2. With subscription_lifecycle_states table: protects managed_paused=1 and external pause, releases completed.
	for _, stmt := range []string{
		`CREATE TABLE subscription_lifecycle_states (
			subscription_id INTEGER PRIMARY KEY,
			managed_paused INTEGER NOT NULL DEFAULT 0,
			pause_reason TEXT NOT NULL DEFAULT ''
		)`,
		`INSERT INTO subscription_lifecycle_states (subscription_id, managed_paused, pause_reason) VALUES
			(2, 1, 'airing_gap'),
			(3, 0, 'external')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("exec %s: %v", stmt, err)
		}
	}

	owned, err = svc.activeGapSubscriptions(context.Background())
	if err != nil {
		t.Fatalf("lifecycle query failed: %v", err)
	}
	if !owned[gapSubscriptionKey{101, 1}] || !owned[gapSubscriptionKey{102, 1}] || !owned[gapSubscriptionKey{103, 1}] {
		t.Fatalf("expected active, managed_paused, and external-paused TV subs owned: %+v", owned)
	}
	if owned[gapSubscriptionKey{104, 1}] {
		t.Fatalf("completed subscription must not remain owned")
	}
}
