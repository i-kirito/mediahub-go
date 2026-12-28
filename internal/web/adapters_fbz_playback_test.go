package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/platform/playback"
)

func TestFBZPlaybackSourcePairsEventsAndPaginates(t *testing.T) {
	var pages int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/admin/activity-logs" || r.Header.Get("X-Emby-Token") != "fbz-key" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("category") != "playback" {
			http.Error(w, "missing category", http.StatusBadRequest)
			return
		}
		pages++
		switch r.URL.Query().Get("cursor") {
		case "":
			w.Header().Set("X-Fbz-Has-More", "true")
			w.Header().Set("X-Fbz-Next-Cursor", "cur-page-2")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id": "e3", "seqId": 1257, "userId": "u-alice", "username": "alice",
					"action": "playback.started", "category": "playback",
					"resourceType": "media_item", "resourceId": "item-96",
					"resourceName": "沧元图 S01E96 · 你感受过死亡吗",
					"remoteAddr":   "127.0.0.1",
					"userAgent":    "Hills Windows/1.5.3 (windows; 26100)",
					"details":      map[string]any{"clientName": "Hills Windows", "deviceId": "dev-1", "playMethod": "direct_stream", "positionTicks": 0},
					"createdAt":    "2026-12-22T15:39:27.000Z",
				},
				{
					"id": "e2", "seqId": 1256, "userId": "u-alice", "username": "alice",
					"action": "playback.stopped", "category": "playback",
					"resourceType": "media_item", "resourceId": "item-95",
					"resourceName": "沧元图 S01E95 · 来了…来了！",
					"remoteAddr":   "198.51.100.21",
					"userAgent":    "Hills Windows/1.5.3 (windows; 26100)",
					"details":      map[string]any{"clientName": "Hills Windows", "deviceId": "dev-1", "playMethod": "direct_stream", "positionTicks": 11010000000},
					"createdAt":    "2026-12-22T15:39:18.000Z",
				},
			})
		case "cur-page-2":
			w.Header().Set("X-Fbz-Has-More", "false")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id": "e1", "seqId": 1255, "userId": "u-alice", "username": "alice",
					"action": "playback.started", "category": "playback",
					"resourceType": "media_item", "resourceId": "item-95",
					"resourceName": "沧元图 S01E95 · 来了…来了！",
					"remoteAddr":   "198.51.100.21",
					"userAgent":    "Hills Windows/1.5.3 (windows; 26100)",
					"details":      map[string]any{"clientName": "Hills Windows", "deviceId": "dev-1", "playMethod": "direct_stream", "positionTicks": 7980000000},
					"createdAt":    "2026-12-22T15:34:18.000Z",
				},
				{
					"id": "e0", "seqId": 1219, "userId": "u-bob", "username": "bob",
					"action": "playback.stopped", "category": "playback",
					"resourceType": "media_item", "resourceId": "movie-1",
					"resourceName": "穿普拉达的女王2",
					"remoteAddr":   "127.0.0.1",
					"userAgent":    "SenPlayer/6.4.3 (iPhone)",
					"details":      map[string]any{"clientName": "SenPlayer", "deviceId": "dev-2", "playMethod": "direct_stream", "positionTicks": 12000000000},
					"createdAt":    "2026-12-22T08:48:08.000Z",
				},
			})
		default:
			http.Error(w, "bad cursor", http.StatusUnprocessableEntity)
		}
	}))
	defer srv.Close()

	src := NewFBZPlaybackSource(srv.URL, "fbz-key")
	src.nowFn = func() time.Time { return time.Date(2026, 12, 22, 16, 0, 0, 0, time.UTC) }

	adapter := NewPlaybackAnalyticsAdapter(nil)
	adapter.nowFn = src.nowFn
	adapter.SetFBZPlaybackSource(src)
	adapter.SetUserNameLookup(func(_ context.Context, uid string) string {
		if uid == "legacy-32hex-alice" {
			return "alice"
		}
		return ""
	})

	items, total, err := adapter.GetRecentHistory(context.Background(), 20, 0, "", "")
	if err != nil {
		t.Fatalf("GetRecentHistory: %v", err)
	}
	if pages != 2 || total != 3 || len(items) != 3 {
		t.Fatalf("expected 2 pages and 3 synthesized sessions, got pages=%d total=%d len=%d items=%+v", pages, total, len(items), items)
	}
	// Newest is the open start event (item-96), followed by paired item-95 (300s duration), then movie-1 (1200s).
	if items[0].ID >= 0 || items[0].ItemID != "item-96" || items[0].ItemType != "Episode" || !strings.HasPrefix(items[0].ItemName, "沧元图 - S01E96") {
		t.Fatalf("unexpected newest item: %+v", items[0])
	}
	if items[1].ItemID != "item-95" || items[1].PlayDuration != 300 || items[1].DeviceName != "Windows" || items[1].RemoteEndPoint != "198.51.100.21" {
		t.Fatalf("unexpected paired episode item: %+v", items[1])
	}
	if items[2].ItemID != "movie-1" || items[2].ItemType != "Movie" || items[2].PlayDuration != 1200 || items[2].DeviceName != "iPhone" || items[2].RemoteEndPoint != "" {
		t.Fatalf("unexpected movie item: %+v", items[2])
	}

	// Filtering by legacy Emby 32-hex ID resolves display name "alice" and matches FBZ UUID rows.
	byUser, userTotal, err := adapter.GetRecentHistory(context.Background(), 20, 0, "legacy-32hex-alice", "")
	if err != nil || userTotal != 2 || len(byUser) != 2 {
		t.Fatalf("user filter failed: total=%d len=%d err=%v", userTotal, len(byUser), err)
	}

	// Even when userNameLookup returns empty, preserving the original FBZ UUID on context still matches FBZ rows.
	origCtx := analytics.WithOriginalPlaybackUserID(context.Background(), "u-bob")
	byOrig, origTotal, err := adapter.GetRecentHistory(origCtx, 20, 0, "legacy-32hex-unknown", "")
	if err != nil || origTotal != 1 || len(byOrig) != 1 || byOrig[0].UserName != "bob" {
		t.Fatalf("original FBZ UUID context fallback failed: total=%d len=%d items=%+v err=%v", origTotal, len(byOrig), byOrig, err)
	}

	// Totals & trend include FBZ rows (timezone-independent using adapter.nowFn location).
	totals, err := adapter.GetPlaybackTotals(context.Background(), time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	if err != nil || totals.PlayCount != 3 || totals.DurationSeconds != 1500 || totals.UniqueUsers != 2 {
		t.Fatalf("unexpected totals: %+v err=%v", totals, err)
	}
	trend, err := adapter.GetPlaybackTrend(context.Background(), 7)
	if err != nil || len(trend) != 1 || trend[0].PlayCount != 3 {
		t.Fatalf("unexpected trend: %+v err=%v", trend, err)
	}
}

func TestPlaybackAnalyticsAdapterGetTopUsersMergesSnapshotAndFBZ(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	recent1 := now.Add(-2 * time.Hour)
	recent2 := now.Add(-4 * time.Hour)
	old40d := now.AddDate(0, 0, -40)

	// Build a real legacy playback snapshot SQLite DB containing:
	// - legacy 32-hex Emby ID for MaMba (within 7 days)
	// - shared FBZ UUID for bob (within 7 days) to test same-raw-ID merge
	// - old row (40 days ago) for charlie (excluded from 7d, included in 365d)
	snapPath := filepath.Join(t.TempDir(), "playback.snapshot.db")
	conn, err := sql.Open("sqlite", snapPath)
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	const (
		legacyMambaID = "abcdef0123456789abcdef0123456789"
		fbzMambaUUID  = "be17bcf8-a524-43ae-8cbf-f1747a4603d0"
		fbzBobUUID    = "11111111-2222-4333-8444-555555555555"
		legacyOldID   = "00000000000000000000000000000001"
	)
	if _, err := conn.Exec(`
		CREATE TABLE PlaybackActivity (
			DateCreated TEXT, UserId TEXT, UserName TEXT, ItemId TEXT, ItemType TEXT,
			ItemName TEXT, PlaybackMethod TEXT, ClientName TEXT, DeviceName TEXT,
			PlayDuration INTEGER, RemoteAddress TEXT
		);
	`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	insertSnap := func(ts time.Time, uid, uname string, dur int64) {
		t.Helper()
		if _, err := conn.Exec(
			`INSERT INTO PlaybackActivity (DateCreated, UserId, UserName, ItemId, ItemType, ItemName, PlaybackMethod, ClientName, DeviceName, PlayDuration, RemoteAddress)
			 VALUES (?, ?, ?, 'item-1', 'Movie', 'TestMovie', 'DirectPlay', 'Infuse', 'Apple TV', ?, '198.51.100.1')`,
			ts.In(time.Local).Format("2006-01-02 15:04:05"), uid, uname, dur,
		); err != nil {
			t.Fatalf("insert snap: %v", err)
		}
	}
	insertSnap(recent2, legacyMambaID, "", 1800)
	insertSnap(recent2, fbzBobUUID, "", 600)
	insertSnap(old40d, legacyOldID, "old-charlie", 900)
	_ = conn.Close()

	// Mock FBZ activity logs:
	// - MaMba (FBZ UUID) played 1200s recently (kept separate from legacy 32-hex ID at adapter level)
	// - bob (same FBZ UUID as snapshot) played 400s recently (merged with snapshot row by raw ID)
	// - bob also has an older play 40 days ago (1000s) -> excluded for days=7, included for days=365
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fbz-Has-More", "false")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"id": "f1", "seqId": 103, "userId": fbzMambaUUID, "username": "MaMba",
				"action": "playback.stopped", "category": "playback",
				"resourceType": "movie", "resourceId": "m-1", "resourceName": "Movie 1",
				"details":   map[string]any{"positionTicks": int64(1200) * fbzTicksPerSecond},
				"createdAt": recent1.Format(time.RFC3339),
			},
			{
				"id": "f2", "seqId": 102, "userId": fbzBobUUID, "username": "bob",
				"action": "playback.stopped", "category": "playback",
				"resourceType": "movie", "resourceId": "m-2", "resourceName": "Movie 2",
				"details":   map[string]any{"positionTicks": int64(400) * fbzTicksPerSecond},
				"createdAt": recent1.Format(time.RFC3339),
			},
			{
				"id": "f3", "seqId": 101, "userId": fbzBobUUID, "username": "bob",
				"action": "playback.stopped", "category": "playback",
				"resourceType": "movie", "resourceId": "m-3", "resourceName": "Movie 3",
				"details":   map[string]any{"positionTicks": int64(1000) * fbzTicksPerSecond},
				"createdAt": old40d.Format(time.RFC3339),
			},
		})
	}))
	defer srv.Close()

	fbzSrc := NewFBZPlaybackSource(srv.URL, "fbz-key")
	fbzSrc.nowFn = func() time.Time { return now }

	reader := playback.NewPlaybackReader(playback.ReaderConfig{SnapshotPath: snapPath})
	defer func() { _ = reader.Close() }()

	adapter := NewPlaybackAnalyticsAdapter(reader)
	adapter.nowFn = func() time.Time { return now }
	adapter.SetFBZPlaybackSource(fbzSrc)

	// 1) days=7: excludes 40-day-old plays; merges bob's same raw UUID; keeps MaMba legacy + FBZ UUID separate.
	top7, err := adapter.GetTopUsers(context.Background(), 7, 10)
	if err != nil {
		t.Fatalf("GetTopUsers(7): %v", err)
	}
	if len(top7) != 3 {
		t.Fatalf("expected 3 raw user rows in 7d window, got %+v", top7)
	}
	// Expected order by DurationSeconds DESC: legacyMamba (1800), fbzMamba (1200), bob (600+400=1000).
	if top7[0].UserID != legacyMambaID || top7[0].DurationSeconds != 1800 || top7[0].PlayCount != 1 {
		t.Fatalf("unexpected rank 0: %+v", top7[0])
	}
	if top7[1].UserID != fbzMambaUUID || top7[1].UserName != "MaMba" || top7[1].DurationSeconds != 1200 || top7[1].PlayCount != 1 {
		t.Fatalf("unexpected rank 1: %+v", top7[1])
	}
	if top7[2].UserID != fbzBobUUID || top7[2].UserName != "bob" || top7[2].DurationSeconds != 1000 || top7[2].PlayCount != 2 {
		t.Fatalf("unexpected rank 2 (merged bob): %+v", top7[2])
	}

	// 2) days=365: includes ALL FBZ rows (no cutoff) and 40d snapshot row.
	top365, err := adapter.GetTopUsers(context.Background(), 365, 10)
	if err != nil {
		t.Fatalf("GetTopUsers(365): %v", err)
	}
	byID := make(map[string]analytics.TopUserStat, len(top365))
	for _, u := range top365 {
		byID[u.UserID] = u
	}
	if bob := byID[fbzBobUUID]; bob.PlayCount != 3 || bob.DurationSeconds != 2000 {
		t.Fatalf("expected bob 365d to include 40d FBZ play (3 plays, 2000s), got %+v", bob)
	}
	if ch := byID[legacyOldID]; ch.PlayCount != 1 || ch.DurationSeconds != 900 {
		t.Fatalf("expected old charlie snapshot row in 365d, got %+v", ch)
	}

	// 3) reader == nil with fbz != nil still returns FBZ top users.
	fbzOnly := NewPlaybackAnalyticsAdapter(nil)
	fbzOnly.nowFn = func() time.Time { return now }
	fbzOnly.SetFBZPlaybackSource(fbzSrc)
	onlyUsers, err := fbzOnly.GetTopUsers(context.Background(), 7, 10)
	if err != nil {
		t.Fatalf("GetTopUsers(fbzOnly): %v", err)
	}
	if len(onlyUsers) != 2 || onlyUsers[0].UserID != fbzMambaUUID || onlyUsers[0].DurationSeconds != 1200 || onlyUsers[1].UserID != fbzBobUUID || onlyUsers[1].DurationSeconds != 400 {
		t.Fatalf("unexpected fbzOnly top users: %+v", onlyUsers)
	}
}
