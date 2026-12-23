package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/analytics"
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
