package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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

func TestSubscriptionSeasonInventoryOngoingAndEndedFlags(t *testing.T) {
	ctx := context.Background()
	cst := time.FixedZone("Asia/Shanghai", 8*3600)
	now := time.Date(2026, 12, 30, 21, 0, 0, 0, cst)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Items":[],"TotalRecordCount":0}`))
	}))
	defer server.Close()
	embyClient, err := emby.NewClientWithOptions(emby.Options{BaseURL: server.URL, APIKey: "fixture-key"})
	if err != nil {
		t.Fatal(err)
	}

	allAired := []tmdb.Episode{
		{EpisodeNumber: 1, AirDate: "2026-12-01"},
		{EpisodeNumber: 2, AirDate: "2026-12-08"},
	}
	withFuture := []tmdb.Episode{
		{EpisodeNumber: 1, AirDate: "2026-12-01"},
		{EpisodeNumber: 2, AirDate: "2027-01-10"},
	}
	twoSeasons := []tmdb.SeasonSummary{
		{SeasonNumber: 0, EpisodeCount: 1},
		{SeasonNumber: 1, EpisodeCount: 2},
		{SeasonNumber: 2, EpisodeCount: 2},
	}

	cases := []struct {
		name        string
		status      string
		seasons     []tmdb.SeasonSummary
		querySeason int
		episodes    []tmdb.Episode
		wantOngoing bool
		wantEnded   bool
	}{
		{
			name:        "returning series latest season without future episodes",
			status:      "Returning Series",
			seasons:     twoSeasons,
			querySeason: 2,
			episodes:    allAired,
			wantOngoing: true,
			wantEnded:   false,
		},
		{
			name:        "returning series older completed season without future episodes",
			status:      "Returning Series",
			seasons:     twoSeasons,
			querySeason: 1,
			episodes:    allAired,
			wantOngoing: false,
			wantEnded:   false,
		},
		{
			name:        "ended series without future episodes",
			status:      "Ended",
			seasons:     twoSeasons,
			querySeason: 2,
			episodes:    allAired,
			wantOngoing: false,
			wantEnded:   true,
		},
		{
			name:        "older season with future episodes",
			status:      "Returning Series",
			seasons:     twoSeasons,
			querySeason: 1,
			episodes:    withFuture,
			wantOngoing: true,
			wantEnded:   false,
		},
		{
			name:        "ended series with future episodes",
			status:      "Ended",
			seasons:     twoSeasons,
			querySeason: 2,
			episodes:    withFuture,
			wantOngoing: true,
			wantEnded:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter := NewTMDBSeasonCounterAdapter(&stubTMDBProgressClient{
				tv: &tmdb.TVDetail{
					ID:      42,
					Status:  tc.status,
					Seasons: tc.seasons,
				},
				season: &tmdb.TVSeasonDetail{
					SeasonNumber: tc.querySeason,
					Episodes:     tc.episodes,
				},
			})
			adapter.nowFn = func() time.Time { return now }
			adapter.loc = cst

			inv, err := NewSubscriptionSeasonInventory(adapter, embyClient)(ctx, 42, tc.querySeason)
			if err != nil {
				t.Fatalf("NewSubscriptionSeasonInventory error: %v", err)
			}
			if inv.Ongoing != tc.wantOngoing || inv.Ended != tc.wantEnded {
				t.Fatalf("got Ongoing=%v Ended=%v, want Ongoing=%v Ended=%v (inv=%+v)",
					inv.Ongoing, inv.Ended, tc.wantOngoing, tc.wantEnded, inv)
			}
		})
	}
}
