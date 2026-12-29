package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

type failingTMDBSeasonClient struct {
	stubTMDBProgressClient
	seasonErr error
}

func (s *failingTMDBSeasonClient) GetTVSeason(context.Context, int, int, ...tmdb.DetailOption) (*tmdb.TVSeasonDetail, error) {
	return nil, s.seasonErr
}

func TestSubscriptionInventoryFailsClosedAndLegacyProgressKeepsItsFallback(t *testing.T) {
	ctx := context.Background()
	if exists, err := NewSubscriptionLibraryAdapter(nil).MovieInLibrary(ctx, 42); exists || !errors.Is(err, emby.ErrNotConfigured) {
		t.Fatalf("missing movie inventory adapter: exists=%v err=%v", exists, err)
	}
	var unconfiguredEmby emby.HTTPClient
	if exists, err := NewSubscriptionLibraryAdapter(NewEmbyCommunityAdapter(&unconfiguredEmby, "")).MovieInLibrary(ctx, 42); exists || !errors.Is(err, emby.ErrNotConfigured) {
		t.Fatalf("unconfigured movie inventory: exists=%v err=%v", exists, err)
	}
	for _, client := range []*emby.HTTPClient{nil, &unconfiguredEmby} {
		if _, err := NewSubscriptionSeasonInventory(nil, client)(ctx, 42, 1); !errors.Is(err, emby.ErrNotConfigured) {
			t.Fatalf("unconfigured episode inventory: %v", err)
		}
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Items":[],"TotalRecordCount":0}`))
	}))
	defer server.Close()
	embyClient, err := emby.NewClientWithOptions(emby.Options{BaseURL: server.URL, APIKey: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}
	var unconfiguredTMDB tmdb.HTTPClient
	for _, adapter := range []*TMDBSeasonCounterAdapter{nil, NewTMDBSeasonCounterAdapter(&unconfiguredTMDB)} {
		if _, err := NewSubscriptionSeasonInventory(adapter, embyClient)(ctx, 42, 1); !errors.Is(err, tmdb.ErrNotConfigured) {
			t.Fatalf("unconfigured TMDB inventory: %v", err)
		}
	}
	for _, seasonErr := range []error{errors.New("TMDB HTTP 429"), context.DeadlineExceeded} {
		adapter := NewTMDBSeasonCounterAdapter(&failingTMDBSeasonClient{
			stubTMDBProgressClient: stubTMDBProgressClient{tv: &tmdb.TVDetail{Status: "Ended"}},
			seasonErr:              seasonErr,
		})
		if _, err := NewSubscriptionSeasonInventory(adapter, embyClient)(ctx, 42, 1); !errors.Is(err, seasonErr) || !strings.Contains(err.Error(), "TMDB 季集详情") {
			t.Fatalf("season failure swallowed or changed: %v", err)
		}
		if progress, err := adapter.TVSeasonProgress(ctx, 42, 1); err != nil || progress == nil || !progress.IsEnded {
			t.Fatalf("legacy progress fallback changed: %+v, %v", progress, err)
		}
	}
}
