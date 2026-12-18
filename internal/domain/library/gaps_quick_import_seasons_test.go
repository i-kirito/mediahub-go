package library

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
)

// TestQuickImportTMDBSeasonsContract guards GET /api/gaps/quick-import/tmdb/{tmdb_id}/seasons
// (legacy overlay.gaps_extensions "Get Tmdb Seasons"). The quick-import modal
// rejects the entire list unless every row has a unique integer season_number in
// 1..99, so TMDB specials (season 0) and duplicates must be filtered; an
// unavailable TMDB must degrade to an empty list, not a 500.
func TestQuickImportTMDBSeasonsContract(t *testing.T) {
	mgr := openTestDB(t)
	tmdb := &fakeTMDB{
		configured: true,
		series: map[int]TMDBSeries{
			95396: {
				ID:   95396,
				Name: "Severance",
				Seasons: []TMDBSeasonSummary{
					{SeasonNumber: 0, Name: "Specials", EpisodeCount: 2}, // must be filtered (FE rejects < 1)
					{SeasonNumber: 1, Name: "Season 1", EpisodeCount: 9},
					{SeasonNumber: 2, Name: "Season 2", EpisodeCount: 0},     // selectable=false (0 episodes)
					{SeasonNumber: 1, Name: "Season 1 dup", EpisodeCount: 9}, // must be deduped
					{SeasonNumber: 120, Name: "Too high", EpisodeCount: 3},   // must be filtered (> 99)
				},
			},
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTMDBClient(tmdb),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	rec := doJSONReq(t, router, http.MethodGet, "/api/gaps/quick-import/tmdb/95396/seasons", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Status string `json:"status"`
		Data   struct {
			TMDBID  int `json:"tmdb_id"`
			Name    string
			Seasons []struct {
				SeasonNumber int `json:"season_number"`
				EpisodeCount int `json:"episode_count"`
				Selectable   bool
				Name         string
			}
		}
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Status != "success" || body.Data.TMDBID != 95396 {
		t.Fatalf("unexpected envelope: %+v", body)
	}
	if len(body.Data.Seasons) != 2 {
		t.Fatalf("expected 2 seasons (specials/>99 filtered, dup deduped), got %+v", body.Data.Seasons)
	}
	if body.Data.Seasons[0].SeasonNumber != 1 || !body.Data.Seasons[0].Selectable || body.Data.Seasons[0].EpisodeCount != 9 {
		t.Fatalf("season 1 row wrong: %+v", body.Data.Seasons[0])
	}
	if body.Data.Seasons[1].SeasonNumber != 2 || body.Data.Seasons[1].Selectable {
		t.Fatalf("season 2 row wrong (0 episodes => selectable=false): %+v", body.Data.Seasons[1])
	}

	// Invalid id => 400, never 500.
	bad := doJSONReq(t, router, http.MethodGet, "/api/gaps/quick-import/tmdb/not-a-number/seasons", nil)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid id status=%d want 400", bad.Code)
	}

	// TMDB unconfigured => graceful empty list (modal shows retry message).
	svcNoTMDB := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	router2 := chi.NewRouter()
	svcNoTMDB.MountRoutes(router2)
	rec2 := doJSONReq(t, router2, http.MethodGet, "/api/gaps/quick-import/tmdb/95396/seasons", nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("unconfigured TMDB status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var body2 struct {
		Status string `json:"status"`
		Data   struct {
			TMDBID  int `json:"tmdb_id"`
			Seasons []map[string]any
		}
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &body2); err != nil {
		t.Fatalf("decode2: %v", err)
	}
	if body2.Status != "success" || body2.Data.TMDBID != 95396 || len(body2.Data.Seasons) != 0 {
		t.Fatalf("unconfigured TMDB should degrade to empty seasons: %+v", body2)
	}

	// TMDB upstream error => also graceful empty list, not 500.
	svcErrTMDB := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTMDBClient(&fakeTMDB{configured: true}), // id 777 unknown => GetSeriesDetail ErrNotFound
	)
	router3 := chi.NewRouter()
	svcErrTMDB.MountRoutes(router3)
	rec3 := doJSONReq(t, router3, http.MethodGet, "/api/gaps/quick-import/tmdb/777/seasons", nil)
	if rec3.Code != http.StatusOK {
		t.Fatalf("TMDB error status=%d body=%s", rec3.Code, rec3.Body.String())
	}
}
