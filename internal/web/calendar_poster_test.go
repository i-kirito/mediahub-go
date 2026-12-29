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
			},
			"TotalRecordCount": 3,
		})
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "test-key", 5*time.Second)
	adapter := NewOpsCalendarAdapter(client)

	entries, err := adapter.GetWeeklyCalendar(context.Background(), "2026-12-14", "2026-12-20")
	if err != nil {
		t.Fatalf("GetWeeklyCalendar: %v", err)
	}
	if len(entries) != 3 {
		t.Fatalf("len(entries) = %d, want 3", len(entries))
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
	}
	for _, tc := range cases {
		if got := normalizeDashboardPosterPath(tc.raw); got != tc.want {
			t.Fatalf("normalizeDashboardPosterPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}
