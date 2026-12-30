package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"mediahub-go/internal/gateway/emby"
)

func TestEmbyCommunityAdapterLookupByTMDBUsesAnyProviderIdEqualsAndSeasonCheck(t *testing.T) {
	var seenProviderQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		if q.Get("ParentId") == "series-96738" && q.Get("IncludeItemTypes") == "Season" {
			_, _ = w.Write([]byte(`{"Items":[{"Id":"season-1","Name":"第 1 季","Type":"Season","IndexNumber":1}]}`))
			return
		}
		seenProviderQuery = q.Get("AnyProviderIdEquals")
		if seenProviderQuery == "tmdb.96738" {
			_, _ = w.Write([]byte(`{"Items":[{"Id":"series-96738","Name":"大明风华","Type":"Series","ProviderIds":{"Tmdb":"96738"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"Items":[]}`))
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "test-api-key", 5*time.Second)
	adapter := NewEmbyCommunityAdapter(client, "https://fbz.example.net")

	// 1. Season 0 (whole-series request like 大明风华) hits immediately via AnyProviderIdEquals.
	link, err := adapter.LookupByTMDB(context.Background(), "tv", 96738, 0)
	if err != nil || link == nil || !link.Exists || link.ItemID != "series-96738" {
		t.Fatalf("expected 大明风华 hit, got link=%+v err=%v", link, err)
	}
	if seenProviderQuery != "tmdb.96738" {
		t.Fatalf("expected AnyProviderIdEquals=tmdb.96738, got %q", seenProviderQuery)
	}

	// 2. Season 1 matches existing Season 1; Season 2 does not falsely match.
	s1, err := adapter.LookupByTMDB(context.Background(), "tv", 96738, 1)
	if err != nil || s1 == nil || !s1.Exists {
		t.Fatalf("expected season 1 match, got %+v err=%v", s1, err)
	}
	s2, err := adapter.LookupByTMDB(context.Background(), "tv", 96738, 2)
	if err != nil || s2 == nil || s2.Exists {
		t.Fatalf("expected season 2 missing, got %+v err=%v", s2, err)
	}
}

func TestEmbyCommunityAdapterFetchLibraryLinksSnapshotPaginatesBeyond500(t *testing.T) {
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		start, _ := strconv.Atoi(q.Get("StartIndex"))
		limit, _ := strconv.Atoi(q.Get("Limit"))
		pages++
		w.Header().Set("Content-Type", "application/json")
		if start == 0 {
			// Return a full page of `limit` items so pagination advances.
			b := make([]byte, 0, limit*64)
			b = append(b, `{"Items":[`...)
			for i := 0; i < limit; i++ {
				if i > 0 {
					b = append(b, ',')
				}
				id := strconv.Itoa(i + 1)
				b = append(b, `{"Id":"m-`+id+`","Name":"M`+id+`","Type":"Movie","ProviderIds":{"Tmdb":"`+id+`"}}`...)
			}
			b = append(b, `]}`...)
			_, _ = w.Write(b)
			return
		}
		_, _ = w.Write([]byte(`{"Items":[{"Id":"series-96738","Name":"大明风华","Type":"Series","ProviderIds":{"Tmdb":"96738"}}]}`))
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "test-api-key", 5*time.Second)
	adapter := NewEmbyCommunityAdapter(client, "https://fbz.example.net")
	snap, err := adapter.fetchLibraryLinksSnapshot(context.Background())
	if err != nil {
		t.Fatalf("fetchLibraryLinksSnapshot: %v", err)
	}
	if pages < 2 {
		t.Fatalf("expected >=2 paginated fetches, got %d", pages)
	}
	if links, ok := snap[96738]; !ok || len(links) == 0 || !links[0].Exists || links[0].ItemID != "series-96738" {
		t.Fatalf("expected page-2 item 96738 in snapshot, got ok=%v links=%+v", ok, links)
	}
}
