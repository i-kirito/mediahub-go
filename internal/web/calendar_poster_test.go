package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"mediahub-go/internal/gateway/emby"
)

func TestOpsCalendarAdapterPopulatesPosterURLForFBZAndEmby(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Items" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Items": []map[string]any{
				{
					"Id":                "ep-fbz-1",
					"Name":              "Synthetic Ep 1",
					"Type":              "Episode",
					"SeriesId":          "11111111-2222-3333-4444-555555555555",
					"SeriesName":        "Synthetic Show A",
					"ParentIndexNumber": 1,
					"IndexNumber":       1,
					"PremiereDate":      "2026-12-16T00:00:00Z",
				},
				{
					"Id":                "ep-emby-2",
					"Name":              "Synthetic Ep 2",
					"Type":              "Episode",
					"SeriesId":          "98765",
					"SeriesName":        "Synthetic Show B",
					"ParentIndexNumber": 2,
					"IndexNumber":       3,
					"PremiereDate":      "2026-12-17T00:00:00Z",
				},
				{
					"Id":                "ep-parent-fallback",
					"Name":              "Synthetic Ep 3",
					"Type":              "Episode",
					"ParentId":          "season-parent-77",
					"SeriesName":        "Synthetic Show C",
					"ParentIndexNumber": 1,
					"IndexNumber":       4,
					"PremiereDate":      "2026-12-18T00:00:00Z",
				},
				{
					"Id":                 "ep-dotdot-skip",
					"Name":               "Synthetic Ep 4",
					"Type":               "Episode",
					"SeriesId":           "..",
					"PrimaryImageItemId": ".",
					"ParentId":           "valid-parent-88",
					"SeriesName":         "Synthetic Show D",
					"ParentIndexNumber":  1,
					"IndexNumber":        5,
					"PremiereDate":       "2026-12-19T00:00:00Z",
				},
				{
					"Id":                 "ep-all-invalid",
					"Name":               "Synthetic Ep 5",
					"Type":               "Episode",
					"SeriesId":           "0",
					"PrimaryImageItemId": "foo..bar",
					"ParentId":           "..",
					"SeriesName":         "Synthetic Show E",
					"ParentIndexNumber":  1,
					"IndexNumber":        6,
					"PremiereDate":       "2026-12-20T00:00:00Z",
				},
			},
			"TotalRecordCount": 5,
		})
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "test-key", 5*time.Second)
	adapter := NewOpsCalendarAdapter(client)

	entries, err := adapter.GetWeeklyCalendar(context.Background(), "2026-12-14", "2026-12-20")
	if err != nil {
		t.Fatalf("GetWeeklyCalendar: %v", err)
	}
	if len(entries) != 5 {
		t.Fatalf("len(entries) = %d, want 5", len(entries))
	}

	if entries[0].SeriesID != "11111111-2222-3333-4444-555555555555" ||
		entries[0].PosterURL != "/api/proxy/image/11111111-2222-3333-4444-555555555555/primary" ||
		!entries[0].InLibrary {
		t.Fatalf("unexpected FBZ entry: %+v", entries[0])
	}
	if entries[1].SeriesID != "98765" ||
		entries[1].PosterURL != "/api/proxy/image/98765/primary" ||
		!entries[1].InLibrary {
		t.Fatalf("unexpected Emby entry: %+v", entries[1])
	}
	if entries[2].SeriesID != "season-parent-77" ||
		entries[2].PosterURL != "/api/proxy/image/season-parent-77/primary" {
		t.Fatalf("unexpected parent-fallback entry: %+v", entries[2])
	}
	if entries[3].SeriesID != "valid-parent-88" ||
		entries[3].PosterURL != "/api/proxy/image/valid-parent-88/primary" {
		t.Fatalf("expected invalid ../. IDs to fall back to valid parent: %+v", entries[3])
	}
	if entries[4].SeriesID != "" || entries[4].PosterURL != "" {
		t.Fatalf("expected all-invalid IDs to yield empty SeriesID and PosterURL: %+v", entries[4])
	}
}

func TestNormalizeDashboardPosterPathAllowsProxyAndFBZPaths(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"/api/proxy/image/11111111-2222-3333-4444-555555555555/primary", "/api/proxy/image/11111111-2222-3333-4444-555555555555/primary"},
		{"/Items/uuid-1234/Images/Primary?api_key=secret", "/api/proxy/image/uuid-1234/primary"},
		{"/synthPoster99.jpg", "/synthPoster99.jpg"},
		{"https://image.tmdb.org/t/p/w500/synthPoster99.jpg", "/synthPoster99.jpg"},
		{"http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg", "https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg"},
		{"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg", "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg"},
		{"http://evil.example/bad.jpg", ""},
		{"/api/proxy/image/../etc/primary", ""},
		{"/api/proxy/image/../primary", ""},
		{"/api/proxy/image/./primary", ""},
		{"/api/proxy/image/0/primary", ""},
		{"/api/proxy/image/foo..bar/primary", ""},
		{"/Items/../Images/Primary", ""},
		{"/Items/./Images/Primary", ""},
		{"/Items/foo..bar/Images/Primary", ""},
		{"/api/proxy/image/%2e%2e/primary", ""},
		{"/api/proxy/clear_cache", ""},
	}
	for _, tc := range cases {
		if got := normalizeDashboardPosterPath(tc.raw); got != tc.want {
			t.Fatalf("normalizeDashboardPosterPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
