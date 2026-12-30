package community_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/community"
)

type typedMockEmby struct {
	links []community.LibraryLink
}

func (m *typedMockEmby) LookupByTMDB(_ context.Context, mediaType string, tmdbID int64, _ int) (*community.LibraryLink, error) {
	for _, l := range m.links {
		if l.TMDBID == tmdbID && (mediaType == "" || l.MediaType == "" || l.MediaType == mediaType) {
			cp := l
			return &cp, nil
		}
	}
	return &community.LibraryLink{TMDBID: tmdbID, Exists: false}, nil
}

func (m *typedMockEmby) ListLibraryLinks(_ context.Context, tmdbIDs []int64) ([]community.LibraryLink, error) {
	want := make(map[int64]bool, len(tmdbIDs))
	for _, id := range tmdbIDs {
		want[id] = true
	}
	out := make([]community.LibraryLink, 0, len(m.links))
	for _, l := range m.links {
		if want[l.TMDBID] {
			out = append(out, l)
		}
	}
	return out, nil
}

func TestIsReleaseDateUnreleased(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)

	cases := []struct {
		name string
		date string
		want bool
	}{
		{name: "empty date is unreleased", date: "", want: true},
		{name: "whitespace date is unreleased", date: "   ", want: true},
		{name: "future full date is unreleased", date: "2027-01-01", want: true},
		{name: "future far date is unreleased", date: "2029-12-21", want: true},
		{name: "future timestamp is unreleased", date: "2027-06-15T00:00:00Z", want: true},
		{name: "future 4-digit year is unreleased", date: "2028", want: true},
		{name: "today is released", date: "2026-12-31", want: false},
		{name: "past date is released", date: "2024-03-01", want: false},
		{name: "current 4-digit year is released", date: "2026", want: false},
		{name: "past 4-digit year is released", date: "2021", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := community.IsReleaseDateUnreleased(tc.date, now); got != tc.want {
				t.Fatalf("IsReleaseDateUnreleased(%q, %s) = %v, want %v", tc.date, now.Format(time.DateOnly), got, tc.want)
			}
		})
	}
}

func TestSearchMediaUnreleasedAndTypedLibraryDedup(t *testing.T) {
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	tmdb := &mockTMDB{
		items: []community.TMDBSearchItem{
			{
				TMDBID:      9001,
				MediaType:   "movie",
				Title:       "沙丘：救世主",
				Year:        "2027",
				ReleaseDate: "2027-12-18",
			},
			{
				TMDBID:      9002,
				MediaType:   "tv",
				Title:       "三体：黑暗森林",
				Year:        "",
				ReleaseDate: "",
			},
			{
				TMDBID:      9003,
				MediaType:   "movie",
				Title:       "星际穿越",
				Year:        "2014",
				ReleaseDate: "2014-11-07",
			},
			{
				// Same TMDB ID 555 as TV below, only movie is in library.
				TMDBID:      555,
				MediaType:   "movie",
				Title:       "同名电影",
				Year:        "2024",
				ReleaseDate: "2024-05-01",
			},
			{
				TMDBID:      555,
				MediaType:   "tv",
				Title:       "同名剧集",
				Year:        "2025",
				ReleaseDate: "2025-05-01",
			},
		},
	}
	embyChecker := &typedMockEmby{
		links: []community.LibraryLink{
			{TMDBID: 555, MediaType: "movie", ItemID: "emby-m-555", Exists: true},
		},
	}

	svc := community.NewService(
		community.WithTMDBSearcher(tmdb),
		community.WithEmbyChecker(embyChecker),
		community.WithClock(func() time.Time { return now }),
	)

	r := chi.NewRouter()
	svc.MountPortalRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/requests/search?query=%20&q=a", nil))
	// Query matching all items via empty-fallback isn't allowed; call SearchMedia directly and via HTTP with matching query.
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/requests/search?query=沙丘", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("GET /api/requests/search = %d: %s", rec2.Code, rec2.Body.String())
	}
	var payload struct {
		Status string                     `json:"status"`
		Data   []community.TMDBSearchItem `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(payload.Data) != 1 {
		t.Fatalf("expected 1 unreleased movie, got %+v", payload.Data)
	}
	if !payload.Data[0].IsUnreleased || payload.Data[0].AvailabilityStatus != "unreleased" || payload.Data[0].InLibrary {
		t.Fatalf("unexpected unreleased movie fields: %+v", payload.Data[0])
	}

	// Verify empty release date TV show is marked unreleased.
	tvItems, _, err := svc.SearchMedia(context.Background(), "黑暗森林", "all", 1)
	if err != nil || len(tvItems) != 1 {
		t.Fatalf("SearchMedia TV err=%v items=%+v", err, tvItems)
	}
	if !tvItems[0].IsUnreleased || tvItems[0].AvailabilityStatus != "unreleased" {
		t.Fatalf("expected empty release_date TV to be unreleased, got %+v", tvItems[0])
	}

	// Verify released not-in-library movie.
	relItems, _, err := svc.SearchMedia(context.Background(), "星际穿越", "all", 1)
	if err != nil || len(relItems) != 1 {
		t.Fatalf("SearchMedia released err=%v items=%+v", err, relItems)
	}
	if relItems[0].IsUnreleased || relItems[0].AvailabilityStatus != "not_in_library" || relItems[0].InLibrary {
		t.Fatalf("expected released not_in_library, got %+v", relItems[0])
	}

	// Verify movie:555 vs tv:555 typed dedup does NOT cross-contaminate.
	sameIDItems, _, err := svc.SearchMedia(context.Background(), "同名", "all", 1)
	if err != nil || len(sameIDItems) != 2 {
		t.Fatalf("SearchMedia sameID err=%v items=%+v", err, sameIDItems)
	}
	byType := map[string]community.TMDBSearchItem{}
	for _, it := range sameIDItems {
		byType[it.MediaType] = it
	}
	if !byType["movie"].InLibrary || byType["movie"].AvailabilityStatus != "in_library" {
		t.Fatalf("expected movie:555 in_library, got %+v", byType["movie"])
	}
	if byType["tv"].InLibrary || byType["tv"].AvailabilityStatus != "not_in_library" {
		t.Fatalf("expected tv:555 NOT in_library, got %+v", byType["tv"])
	}
}
