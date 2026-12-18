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
