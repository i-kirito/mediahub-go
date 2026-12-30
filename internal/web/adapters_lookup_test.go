package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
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

func TestEmbyCommunityAdapterConcurrentListAndLookupRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		switch q.Get("AnyProviderIdEquals") {
		case "tmdb.555":
			if q.Get("IncludeItemTypes") == "Series" {
				_, _ = w.Write([]byte(`{"Items":[{"Id":"series-555-v2","Name":"Show 555","Type":"Series","ProviderIds":{"Tmdb":"555"}}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"Items":[{"Id":"movie-555-v2","Name":"Movie 555","Type":"Movie","ProviderIds":{"Tmdb":"555"}}]}`))
			return
		case "tmdb.777":
			_, _ = w.Write([]byte(`{"Items":[{"Id":"movie-777","Name":"Movie 777","Type":"Movie","ProviderIds":{"Tmdb":"777"}}]}`))
			return
		default:
			_, _ = w.Write([]byte(`{"Items":[{"Id":"movie-555","Name":"Movie 555","Type":"Movie","ProviderIds":{"Tmdb":"555"}}]}`))
		}
	}))
	defer srv.Close()

	client := emby.NewClient(srv.URL, "test-api-key", 5*time.Second)
	adapter := NewEmbyCommunityAdapter(client, "https://fbz.example.net")
	if _, err := adapter.fetchLibraryLinksSnapshot(context.Background()); err != nil {
		t.Fatalf("fetchLibraryLinksSnapshot: %v", err)
	}

	var wg sync.WaitGroup
	const readers = 6
	const writers = 4
	const iters = 80

	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				links, err := adapter.ListLibraryLinks(context.Background(), []int64{555, 777})
				if err != nil {
					t.Errorf("ListLibraryLinks: %v", err)
					return
				}
				for _, l := range links {
					_ = l.ItemID
					_ = l.MediaType
				}
			}
		}()
	}

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				mt := "movie"
				tid := int64(555)
				if (worker+i)%3 == 1 {
					mt = "tv"
				} else if (worker+i)%3 == 2 {
					tid = 777
				}
				if _, err := adapter.LookupByTMDB(context.Background(), mt, tid, 0); err != nil {
					t.Errorf("LookupByTMDB(%s, %d): %v", mt, tid, err)
					return
				}
			}
		}(w)
	}

	wg.Wait()

	finalLinks, err := adapter.ListLibraryLinks(context.Background(), []int64{555, 777})
	if err != nil {
		t.Fatalf("final ListLibraryLinks: %v", err)
	}
	foundMovie555, foundSeries555, foundMovie777 := false, false, false
	for _, l := range finalLinks {
		if l.TMDBID == 555 && l.MediaType == "movie" && l.Exists {
			foundMovie555 = true
		}
		if l.TMDBID == 555 && l.MediaType == "series" && l.Exists {
			foundSeries555 = true
		}
		if l.TMDBID == 777 && l.MediaType == "movie" && l.Exists {
			foundMovie777 = true
		}
	}
	if !foundMovie555 || !foundSeries555 || !foundMovie777 {
		t.Fatalf("expected movie:555, series:555, movie:777 in finalLinks, got %+v", finalLinks)
	}
}

func TestEmbySysOpsAdapterSkipsEpisodeTMDBID(t *testing.T) {
	adapter := NewEmbySysOpsAdapter(nil, true)
	got := adapter.toSysOpsMediaItems([]emby.MediaItem{
		{ID: "m-1", Name: "沙丘", Type: "Movie", ProviderIDs: map[string]string{"Tmdb": "438631"}},
		{ID: "s-1", Name: "沙丘：预言", Type: "Series", ProviderIDs: map[string]string{"Tmdb": "90228"}},
		{ID: "e-1", Name: "第 1 集", Type: "Episode", SeriesID: "s-1", ProviderIDs: map[string]string{"Tmdb": "999888"}},
	})
	if len(got) != 3 {
		t.Fatalf("expected 3 items, got %d", len(got))
	}
	if got[0].TMDBID != 438631 {
		t.Fatalf("expected Movie TMDBID=438631, got %d", got[0].TMDBID)
	}
	if got[1].TMDBID != 90228 {
		t.Fatalf("expected Series TMDBID=90228, got %d", got[1].TMDBID)
	}
	if got[2].TMDBID != 0 {
		t.Fatalf("expected Episode TMDBID=0 (must not populate episode-level TMDB ID), got %d", got[2].TMDBID)
	}
}
