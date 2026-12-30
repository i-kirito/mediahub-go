package sysops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type librarySearchStubEmby struct {
	items []EmbyMediaItem
}

func (f *librarySearchStubEmby) Configured() bool                                    { return true }
func (f *librarySearchStubEmby) GetActiveSessions(context.Context) ([]EmbySession, error) { return nil, nil }
func (f *librarySearchStubEmby) ListUsers(context.Context) ([]EmbyUser, error)       { return nil, nil }
func (f *librarySearchStubEmby) GetUserByID(context.Context, string) (*EmbyUser, error) {
	return nil, ErrNotFound
}
func (f *librarySearchStubEmby) SetUserDisabled(context.Context, string, bool) error { return nil }
func (f *librarySearchStubEmby) UpdateUserPolicy(context.Context, string, EmbyUserPolicy) error {
	return nil
}
func (f *librarySearchStubEmby) ListMediaItems(context.Context, int) ([]EmbyMediaItem, error) {
	return f.items, nil
}
func (f *librarySearchStubEmby) SearchMediaItems(_ context.Context, _ string, _ int) ([]EmbyMediaItem, error) {
	return f.items, nil
}

func TestLibrarySearchIncludesTMDBIDFromRefinerAndEmby(t *testing.T) {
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

	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO refiner_items (item_id, title, media_type, tmdb_id, library_name, resolution, video_codec, file_path, size_bytes, updated_at)
		VALUES ('local-1', '沙丘', 'Movie', '438631', '电影', '2160p', 'hevc', '/media/Dune.mkv', 1024, '2026-12-30T00:00:00Z')
	`); err != nil {
		t.Fatalf("insert refiner_items: %v", err)
	}

	svc := NewService(
		WithMediaHubDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, mgr.MediaHub.Path),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer, mgr.Telemetry.Path),
		WithEmbyProvider(&librarySearchStubEmby{
			items: []EmbyMediaItem{
				{
					ID:     "emby-2",
					Name:   "沙丘：预言",
					Type:   "Series",
					TMDBID: 90228,
					Year:   2024,
				},
			},
		}),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	r := chi.NewRouter()
	svc.MountRoutes(r)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/library/search?query=沙丘", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/library/search = %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Status string              `json:"status"`
		Data   []LibrarySearchItem `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Data) != 2 {
		t.Fatalf("expected 2 items, got %+v", resp.Data)
	}

	byID := map[string]LibrarySearchItem{}
	for _, it := range resp.Data {
		byID[it.ItemID] = it
	}
	if byID["local-1"].TMDBID != 438631 {
		t.Fatalf("expected refiner_items tmdb_id=438631, got %+v", byID["local-1"])
	}
	if byID["emby-2"].TMDBID != 90228 {
		t.Fatalf("expected emby item tmdb_id=90228, got %+v", byID["emby-2"])
	}
}
