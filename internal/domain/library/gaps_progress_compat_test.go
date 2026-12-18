package library

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestGapScanProgressReadsLegacyGroupedCacheAndGroupsFallback(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `CREATE TABLE IF NOT EXISTS gap_scan_cache (id INTEGER PRIMARY KEY, result_json TEXT, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		t.Fatalf("create gap_scan_cache: %v", err)
	}
	legacyResults := `[{"series_id":"s1","series_name":"Show One","poster":"/api/gaps/poster/s1","library_name":"TV","gap_count":2,"gaps":[{"season":1,"episode":1,"status":0},{"season":1,"episode":2,"status":0}]},{"series_id":"ignored-series","series_name":"Ignored","gap_count":1,"gaps":[{"season":1,"episode":1,"status":0}]}]`
	if _, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `INSERT INTO gap_scan_cache (id, result_json) VALUES (1, ?)`, legacyResults); err != nil {
		t.Fatalf("seed gap_scan_cache: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `INSERT INTO gap_records (series_id, series_name, season_number, episode_number, status, created_at) VALUES ('ignored-series', 'Ignored', -1, -1, 1, '')`); err != nil {
		t.Fatalf("seed ignored series: %v", err)
	}

	router := chi.NewRouter()
	svc.MountRoutes(router)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gaps/scan/progress", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("progress code=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			Results []map[string]any `json:"results"`
			Summary map[string]any   `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode progress: %v", err)
	}
	if len(resp.Data.Results) != 1 || resp.Data.Results[0]["series_id"] != "s1" {
		t.Fatalf("expected filtered legacy grouped cache 1 series, got %v", resp.Data.Results)
	}
	if int(resp.Data.Summary["gap_count"].(float64)) != 2 || int(resp.Data.Summary["series_count"].(float64)) != 1 {
		t.Fatalf("unexpected summary: %v", resp.Data.Summary)
	}
}

func TestGapScanProgressFallbackGroupsRawRecords(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	_, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `INSERT INTO gap_records (series_id, series_name, tmdb_id, library_id, library_name, season_number, episode_number, episode_name, air_date, status, created_at) VALUES
		('s2', 'Show Two', '42', 'lib1', 'Anime', 2, 3, 'Ep3', '2026-12-01', 0, ''),
		('s2', 'Show Two', '42', 'lib1', 'Anime', 2, 4, 'Ep4', '2026-12-08', 0, '')`)
	if err != nil {
		t.Fatalf("seed gap_records: %v", err)
	}
	router := chi.NewRouter()
	svc.MountRoutes(router)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/gaps/scan/progress", nil))
	var resp struct {
		Data struct {
			Results []map[string]any `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode progress: %v", err)
	}
	if len(resp.Data.Results) != 1 {
		t.Fatalf("expected grouped 1 series, got %v", resp.Data.Results)
	}
	item := resp.Data.Results[0]
	gaps := item["gaps"].([]any)
	if len(gaps) != 2 {
		t.Fatalf("expected grouped 2 gaps, got %v", item)
	}
	first := gaps[0].(map[string]any)
	if first["season"].(float64) != 2 || first["episode"].(float64) != 3 || item["poster"] != "/api/gaps/poster/s2?name=Show+Two" {
		t.Fatalf("unexpected grouped gap item: %v", item)
	}
}
