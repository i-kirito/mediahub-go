package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"mediahub-go/internal/gateway/emby"
)

// TestEmbyAnalyticsAdapterPopulatesLibraryCounts guards against the dashboard
// "0 项" regression: Emby's /Items/Counts only returns server-wide totals, so
// per-library card counts must be resolved from each folder's recursive total.
func TestEmbyAnalyticsAdapterPopulatesLibraryCounts(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/Library/VirtualFolders", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]emby.VirtualFolder{
			{Name: "动画电影", ItemID: "20273", CollectionType: "movies"},
			{Name: "动漫", ItemID: "9958", CollectionType: "tvshows"},
		})
	})
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ParentId") != "" && r.URL.Query().Get("Limit") == "1" {
			total := 42
			if r.URL.Query().Get("ParentId") == "9958" {
				total = 7
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}, "TotalRecordCount": total})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Items": []any{}})
	})
	mux.HandleFunc("/Items/Counts", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(emby.ItemCounts{MovieCount: 100, SeriesCount: 10, EpisodeCount: 50})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := emby.NewClient(srv.URL, "k", 0)
	adapter := NewEmbyAnalyticsAdapter(client)

	counts, err := adapter.GetLibraryCounts(context.Background())
	if err != nil {
		t.Fatalf("GetLibraryCounts: %v", err)
	}
	if len(counts.Libraries) != 2 {
		t.Fatalf("expected 2 libraries, got %+v", counts.Libraries)
	}
	byID := map[string]int{}
	for _, l := range counts.Libraries {
		byID[l.ID] = l.ItemCount
	}
	if byID["20273"] != 42 || byID["9958"] != 7 {
		t.Fatalf("library counts not populated: %+v", byID)
	}
}

type fakeAdminLibrariesEmbyClient struct {
	emby.Client
	folders []emby.VirtualFolder
	admins  []emby.AdminLibrary
}

func (f *fakeAdminLibrariesEmbyClient) Configured() bool { return true }

func (f *fakeAdminLibrariesEmbyClient) GetVirtualFolders(ctx context.Context) ([]emby.VirtualFolder, error) {
	return f.folders, nil
}

func (f *fakeAdminLibrariesEmbyClient) GetAdminLibraries(ctx context.Context) ([]emby.AdminLibrary, error) {
	return f.admins, nil
}

func TestEmbyLibraryAdapterBackfillsEmptyIDFromAdminByName(t *testing.T) {
	adapter := NewEmbyLibraryAdapter(&fakeAdminLibrariesEmbyClient{
		folders: []emby.VirtualFolder{
			{Name: "电影", ItemID: "", CollectionType: "movies"},
			{Name: "动漫", ItemID: "existing-id", CollectionType: "tvshows"},
		},
		admins: []emby.AdminLibrary{
			{ID: "admin-movie-id", Name: "电影", ItemCount: 120},
			{ID: "admin-anime-id", Name: "动漫", ItemCount: 35},
		},
	})

	libs, err := adapter.GetVirtualFolders(context.Background())
	if err != nil {
		t.Fatalf("GetVirtualFolders: %v", err)
	}
	if len(libs) != 2 {
		t.Fatalf("expected 2 libraries, got %+v", libs)
	}
	if libs[0].ID != "admin-movie-id" || libs[0].ItemCount != 120 {
		t.Fatalf("expected empty virtual folder ID backfilled from adminByName, got %+v", libs[0])
	}
	if libs[1].ID != "existing-id" || libs[1].ItemCount != 35 {
		t.Fatalf("expected existing virtual folder ID preserved, got %+v", libs[1])
	}
}
