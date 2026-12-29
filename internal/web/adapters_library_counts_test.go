package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/domain/analytics"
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

type fakeOrderedLibrariesClient struct {
	emby.Client
	orderedFolders []emby.VirtualFolder
	virtualFolders []emby.VirtualFolder
	orderedCalls   atomic.Int32
	virtualCalls   atomic.Int32
	countsCalls    atomic.Int32
	folderTotCalls atomic.Int32
}

func (f *fakeOrderedLibrariesClient) Configured() bool { return true }

func (f *fakeOrderedLibrariesClient) GetOrderedVirtualFolders(ctx context.Context) ([]emby.VirtualFolder, error) {
	f.orderedCalls.Add(1)
	return f.orderedFolders, nil
}

func (f *fakeOrderedLibrariesClient) GetVirtualFolders(ctx context.Context) ([]emby.VirtualFolder, error) {
	f.virtualCalls.Add(1)
	return f.virtualFolders, nil
}

func (f *fakeOrderedLibrariesClient) GetItemCounts(ctx context.Context) (*emby.ItemCounts, error) {
	f.countsCalls.Add(1)
	return &emby.ItemCounts{}, nil
}

func (f *fakeOrderedLibrariesClient) GetLibraryFolderTotal(ctx context.Context, folderID string) (int, error) {
	f.folderTotCalls.Add(1)
	return 99, nil
}

type fakeBasicVirtualFoldersClient struct {
	emby.Client
	folders        []emby.VirtualFolder
	virtualCalls   atomic.Int32
	countsCalls    atomic.Int32
	folderTotCalls atomic.Int32
}

func (f *fakeBasicVirtualFoldersClient) Configured() bool { return true }

func (f *fakeBasicVirtualFoldersClient) GetVirtualFolders(ctx context.Context) ([]emby.VirtualFolder, error) {
	f.virtualCalls.Add(1)
	return f.folders, nil
}

func (f *fakeBasicVirtualFoldersClient) GetItemCounts(ctx context.Context) (*emby.ItemCounts, error) {
	f.countsCalls.Add(1)
	return &emby.ItemCounts{}, nil
}

func (f *fakeBasicVirtualFoldersClient) GetLibraryFolderTotal(ctx context.Context, folderID string) (int, error) {
	f.folderTotCalls.Add(1)
	return 99, nil
}

func TestEmbyAnalyticsAdapterGetLibrariesSkipsCountsAndFolderTotals(t *testing.T) {
	// 1. Client supporting GetOrderedVirtualFolders
	orderedClient := &fakeOrderedLibrariesClient{
		orderedFolders: []emby.VirtualFolder{
			{ItemID: "f-2", Name: "剧集", CollectionType: "tvshows"},
			{ItemID: "f-1", Name: "电影", CollectionType: "movies"},
		},
	}
	adapter := NewEmbyAnalyticsAdapter(orderedClient)
	libs, err := adapter.GetLibraries(context.Background())
	if err != nil {
		t.Fatalf("GetLibraries: %v", err)
	}
	if len(libs) != 2 || libs[0].ID != "f-2" || libs[0].Name != "剧集" || libs[0].Type != "tvshows" ||
		libs[1].ID != "f-1" || libs[1].Name != "电影" || libs[1].Type != "movies" {
		t.Fatalf("unexpected libraries: %+v", libs)
	}
	if orderedClient.orderedCalls.Load() != 1 {
		t.Fatalf("GetOrderedVirtualFolders calls=%d, want 1", orderedClient.orderedCalls.Load())
	}
	if orderedClient.countsCalls.Load() != 0 || orderedClient.folderTotCalls.Load() != 0 {
		t.Fatalf("unexpected heavy calls: GetItemCounts=%d GetLibraryFolderTotal=%d",
			orderedClient.countsCalls.Load(), orderedClient.folderTotCalls.Load())
	}

	// 2. Client supporting only GetVirtualFolders
	basicClient := &fakeBasicVirtualFoldersClient{
		folders: []emby.VirtualFolder{
			{ItemID: "b-1", Name: "动漫", CollectionType: "tvshows"},
		},
	}
	basicAdapter := NewEmbyAnalyticsAdapter(basicClient)
	libs, err = basicAdapter.GetLibraries(context.Background())
	if err != nil {
		t.Fatalf("basic GetLibraries: %v", err)
	}
	if len(libs) != 1 || libs[0].ID != "b-1" || libs[0].Name != "动漫" {
		t.Fatalf("unexpected basic libraries: %+v", libs)
	}
	if basicClient.virtualCalls.Load() != 1 || basicClient.countsCalls.Load() != 0 || basicClient.folderTotCalls.Load() != 0 {
		t.Fatalf("unexpected basic calls: virtual=%d counts=%d folderTot=%d",
			basicClient.virtualCalls.Load(), basicClient.countsCalls.Load(), basicClient.folderTotCalls.Load())
	}

	// 3. Real HTTP client: verify only /Library/VirtualFolders (+ optional /Users order) is hit,
	//    never /Items/Counts, /Items, /Items/Latest, or /Sessions.
	var vfHits, countsHits, itemsHits, latestHits, sessionsHits atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/Library/VirtualFolders", func(w http.ResponseWriter, r *http.Request) {
		vfHits.Add(1)
		_ = json.NewEncoder(w).Encode([]emby.VirtualFolder{
			{Name: "电影", ItemID: "m-1", CollectionType: "movies"},
			{Name: "动漫", ItemID: "a-1", CollectionType: "tvshows"},
		})
	})
	mux.HandleFunc("/Users", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]emby.User{})
	})
	mux.HandleFunc("/Items/Counts", func(w http.ResponseWriter, r *http.Request) {
		countsHits.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	})
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		itemsHits.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	})
	mux.HandleFunc("/Items/Latest", func(w http.ResponseWriter, r *http.Request) {
		latestHits.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	})
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		sessionsHits.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	httpAdapter := NewEmbyAnalyticsAdapter(emby.NewClient(srv.URL, "k", 0))
	libs, err = httpAdapter.GetLibraries(context.Background())
	if err != nil {
		t.Fatalf("httpAdapter.GetLibraries: %v", err)
	}
	if len(libs) != 2 || vfHits.Load() != 1 {
		t.Fatalf("unexpected http result: libs=%+v vfHits=%d", libs, vfHits.Load())
	}
	if countsHits.Load() != 0 || itemsHits.Load() != 0 || latestHits.Load() != 0 || sessionsHits.Load() != 0 {
		t.Fatalf("unexpected upstream calls: counts=%d items=%d latest=%d sessions=%d",
			countsHits.Load(), itemsHits.Load(), latestHits.Load(), sessionsHits.Load())
	}

	// 4. Unconfigured adapter returns ErrNotConfigured.
	unconf := NewEmbyAnalyticsAdapter(nil)
	if _, err := unconf.GetLibraries(context.Background()); !errors.Is(err, emby.ErrNotConfigured) {
		t.Fatalf("expected ErrNotConfigured, got %v", err)
	}

	// 5. MultiEmbyAnalyticsAdapter forwards to primary LibraryListProvider without calling GetLibraryCounts.
	multi := NewMultiEmbyAnalyticsAdapter(adapter)
	libs, err = multi.GetLibraries(context.Background())
	if err != nil || len(libs) != 2 {
		t.Fatalf("multi.GetLibraries: libs=%+v err=%v", libs, err)
	}
	if orderedClient.orderedCalls.Load() != 2 || orderedClient.countsCalls.Load() != 0 {
		t.Fatalf("multi forwarding counts mismatch: ordered=%d counts=%d",
			orderedClient.orderedCalls.Load(), orderedClient.countsCalls.Load())
	}

	// 6. FBZLiveAdapter returns empty slice and nil error.
	var fbz analytics.LibraryListProvider = NewFBZLiveAdapter("", "")
	fbzLibs, err := fbz.GetLibraries(context.Background())
	if err != nil || len(fbzLibs) != 0 {
		t.Fatalf("FBZLiveAdapter.GetLibraries: libs=%+v err=%v", fbzLibs, err)
	}
}
