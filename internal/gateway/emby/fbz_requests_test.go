package emby

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFBZRequestsEndpoints(t *testing.T) {
	var writes atomic.Int32
	bodies := map[string]map[string]string{
		"approve":    {"note": ""},
		"processing": {"note": "wait"},
		"reject":     {"reason": "reason"},
		"fulfill":    {},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "fixture-token" {
			t.Error("missing request credential")
		}
		if r.Method == http.MethodGet && r.URL.Path == fbzRequestsPath {
			if r.URL.Query().Get("status") != "approved" {
				t.Errorf("unexpected filter: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`[{"id":"abc-123_X","mediaType":"tv","tmdbId":42,"title":"Fixture","year":2026,"seasonNumbers":[1,2],"requesterUsername":"tester","status":"approved","fulfilledMediaItemId":123}]`))
			return
		}
		action, ok := strings.CutPrefix(r.URL.Path, fbzRequestsPath+"/abc-123_X/")
		if !ok || r.Method != http.MethodPost {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]string
		want, defined := bodies[action]
		if action == "fulfill" && writes.Load() == 4 {
			want = map[string]string{"note": "done"}
		}
		if !defined || json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, want) {
			t.Errorf("%s received body %v, want %v", action, body, want)
		}
		writes.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/emby", "fixture-token", time.Second)
	ctx := context.Background()
	requests, err := c.ListFBZRequests(ctx, "approved")
	if err != nil || len(requests) != 1 || requests[0].TMDBID != 42 || requests[0].RequesterUsername != "tester" ||
		!reflect.DeepEqual(requests[0].SeasonNumbers, []int{1, 2}) || requests[0].FulfilledMediaItemID != "123" {
		t.Fatalf("requests=%+v err=%v", requests, err)
	}
	id := requests[0].ID
	for _, err := range []error{c.ApproveFBZRequest(ctx, id, ""), c.MarkFBZRequestProcessing(ctx, id, "wait"),
		c.RejectFBZRequest(ctx, id, "reason"), c.FulfillFBZRequest(ctx, id, ""), c.FulfillFBZRequest(ctx, id, "done")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []string{"", "../bad", "abc/def", "abc%2Fdef", "abc\n", strings.Repeat("A", 81)} {
		if err := c.ApproveFBZRequest(ctx, invalid, ""); err == nil {
			t.Errorf("unsafe ID accepted: %q", invalid)
		}
	}
	if writes.Load() != 5 {
		t.Fatalf("writes=%d", writes.Load())
	}
}

func TestFBZRequestsRejectRedirectAndMalformedResponses(t *testing.T) {
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
	}))
	defer target.Close()
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", 307, ""},
		{"unsupported", 404, "legacy endpoint"},
		{"upstream error", 500, "unavailable"},
		{"unsafe ID", 200, `[{"id":"bad/path"}]`},
		{"not array", 200, `{"items":[]}`},
		{"too large", 200, "[]" + strings.Repeat(" ", defaultMaxResponseBodyBytes)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.status == 307 {
					w.Header().Set("Location", target.URL)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			client := NewClient(server.URL, "fixture-token", 3*time.Second)
			_, err := client.ListFBZRequests(context.Background(), "")
			if err == nil {
				t.Fatal("accepted invalid response")
			}
			if tc.status != 200 {
				var api *APIError
				if !errors.As(err, &api) || tc.status != api.StatusCode {
					t.Fatalf("unexpected HTTP error %v", err)
				}
				if err := client.RejectFBZRequest(context.Background(), "request", "test"); err == nil {
					t.Fatal("accepted unsuccessful write")
				}
			}
		})
	}
	if targetCalls.Load() != 0 {
		t.Fatal("followed credential-bearing redirect")
	}
}

func TestFBZRequestsInventoryChecksExactTypeIDAndSeasons(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/emby/Items" || q.Get("Recursive") != "true" {
			t.Errorf("unexpected inventory path: %s", r.URL)
		}
		switch q.Get("IncludeItemTypes") {
		case "Movie":
			if q.Get("AnyProviderIdEquals") != "tmdb.22" {
				t.Error("movie lookup lacks TMDB predicate")
			}
			_, _ = w.Write([]byte(`{"Items":[{"Id":"m","Type":"Movie","ProviderIds":{"Tmdb":"22"}}]}`))
		case "Series":
			if q.Get("AnyProviderIdEquals") != "tmdb.42" {
				t.Error("series lookup lacks TMDB predicate")
			}
			_, _ = w.Write([]byte(`{"Items":[{"Id":"wrong","Type":"Series","ProviderIds":{"Tmdb":"43"}},{"Id":"tv","Type":"Series","ProviderIds":{"Tmdb":"42"}}]}`))
		case "Episode":
			if q.Get("ParentId") != "tv" || q.Get("IsMissing") != "false" {
				t.Errorf("unscoped episode query: %s", r.URL)
			}
			_, _ = w.Write([]byte(`{"Items":[{"Id":"s1","Type":"Episode","ParentIndexNumber":1},{"Id":"s2","Type":"Episode","ParentIndexNumber":2,"LocationType":"Virtual"},{"Id":"other","Type":"Episode","SeriesId":"wrong","ParentIndexNumber":3}]}`))
		default:
			t.Errorf("unexpected query: %s", r.URL)
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/emby", "token", time.Second)
	ctx := context.Background()
	missing, err := c.FBZRequestMissingSeasons(ctx, FBZRequest{MediaType: "tv", TMDBID: 42, SeasonNumbers: []int{1, 2, 3}})
	if err != nil || !reflect.DeepEqual(missing, []int{2, 3}) {
		t.Fatalf("missing=%v err=%v", missing, err)
	}
	missing, err = c.FBZRequestMissingSeasons(ctx, FBZRequest{MediaType: "movie", TMDBID: 22})
	if err != nil || len(missing) != 0 {
		t.Fatalf("movie missing=%v err=%v", missing, err)
	}
}

func TestFBZInventoryRejectsInvalidScopeBeforeHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("invalid scope reached FBZ inventory")
	}))
	defer srv.Close()
	client := NewClient(srv.URL, "test-token", time.Second)
	for _, req := range []FBZRequest{
		{MediaType: "tv", TMDBID: -1},
		{MediaType: "series", TMDBID: 1},
		{MediaType: "tv", TMDBID: 1, SeasonNumbers: []int{-1}},
		{MediaType: "tv", TMDBID: 1, SeasonNumbers: []int{10000}},
		{MediaType: "tv", TMDBID: 1, SeasonNumbers: make([]int, 101)},
	} {
		if missing, err := client.FBZRequestMissingSeasons(context.Background(), req); err == nil {
			t.Errorf("invalid scope accepted: req=%+v missing=%v", req, missing)
		}
	}
}

func TestFBZRequestMissingSeasonsRespectsEpisodeTargets(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("IncludeItemTypes") {
		case "Series":
			_, _ = w.Write([]byte(`{"Items":[{"Id":"tv-279405","Type":"Series","ProviderIds":{"Tmdb":"279405"}}]}`))
		case "Episode":
			// Only S01E01..E04 exist; S01E05..E08 are still missing!
			_, _ = w.Write([]byte(`{"Items":[
				{"Id":"e1","Type":"Episode","ParentIndexNumber":1,"IndexNumber":1},
				{"Id":"e2","Type":"Episode","ParentIndexNumber":1,"IndexNumber":2},
				{"Id":"e3","Type":"Episode","ParentIndexNumber":1,"IndexNumber":3},
				{"Id":"e4","Type":"Episode","ParentIndexNumber":1,"IndexNumber":4}
			]}`))
		}
	}))
	defer srv.Close()
	c := NewClient(srv.URL+"/emby", "token", time.Second)
	ctx := context.Background()

	// Requesting S01E05-E08 must report season 1 as still missing.
	missing, err := c.FBZRequestMissingSeasons(ctx, FBZRequest{
		MediaType:      "tv",
		TMDBID:         279405,
		SeasonNumbers:  []int{1},
		EpisodeTargets: map[string][]int{"1": {5, 6, 7, 8}},
	})
	if err != nil || !reflect.DeepEqual(missing, []int{1}) {
		t.Fatalf("episodeTargets S01E05-08 missing=%v err=%v, want [1]", missing, err)
	}

	// Requesting S01E01-E04 (all present) must report empty missing.
	missing, err = c.FBZRequestMissingSeasons(ctx, FBZRequest{
		MediaType:      "tv",
		TMDBID:         279405,
		SeasonNumbers:  []int{1},
		EpisodeTargets: map[string][]int{"1": {1, 2, 3, 4}},
	})
	if err != nil || len(missing) != 0 {
		t.Fatalf("episodeTargets S01E01-04 missing=%v err=%v, want []", missing, err)
	}
}

func TestPresentSeasonEpisodeHeights(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch q.Get("IncludeItemTypes") {
		case "Series":
			_, _ = w.Write([]byte(`{"Items":[
				{"Id":"tv-wrong","Type":"Series","ProviderIds":{"Tmdb":"999999"}},
				{"Id":"tv-279405","Type":"Series","ProviderIds":{"Tmdb":"279405"}}
			]}`))
		case "Episode":
			if !strings.Contains(q.Get("Fields"), "MediaStreams") || !strings.Contains(q.Get("Fields"), "MediaSources") || !strings.Contains(q.Get("Fields"), "Path") {
				t.Errorf("expected MediaStreams,MediaSources,Path fields, got %q", q.Get("Fields"))
			}
			_, _ = w.Write([]byte(`{"Items":[
				{"Id":"e1-stream","Type":"Episode","SeriesId":"tv-279405","ParentIndexNumber":1,"IndexNumber":1,"MediaStreams":[{"Type":"Audio","Height":0},{"Type":"Video","Width":3840,"Height":2160}]},
				{"Id":"e2-sources","Type":"Episode","SeriesId":"tv-279405","ParentIndexNumber":1,"IndexNumber":2,"MediaSources":[
					{"MediaStreams":[{"Type":"Video","Width":1920,"Height":1080}]},
					{"MediaStreams":[{"Type":"Video","Width":3840,"Height":2160}]}
				]},
				{"Id":"e3-path-4k","Type":"Episode","SeriesId":"tv-279405","ParentIndexNumber":1,"IndexNumber":3,"Path":"/strm/Show (2026) 4K/S01E03.strm"},
				{"Id":"e4-path-1080","Type":"Episode","SeriesId":"tv-279405","ParentIndexNumber":1,"IndexNumber":4,"Path":"/strm/sw34k9abc/Show.S01E04.1080p.strm"},
				{"Id":"e5-path-false-4k","Type":"Episode","SeriesId":"tv-279405","ParentIndexNumber":1,"IndexNumber":5,"Path":"/strm/sw34k9abc/S01E05.strm"},
				{"Id":"e6-virtual","Type":"Episode","SeriesId":"tv-279405","ParentIndexNumber":1,"IndexNumber":6,"LocationType":"Virtual","Path":"/strm/Show.4K/S01E06.strm"},
				{"Id":"e7-missing","Type":"Episode","SeriesId":"tv-279405","ParentIndexNumber":1,"IndexNumber":7,"IsMissing":true,"Path":"/strm/Show.4K/S01E07.strm"},
				{"Id":"e8-s2","Type":"Episode","SeriesId":"tv-279405","ParentIndexNumber":2,"IndexNumber":8,"Path":"/strm/Show.4K/S02E08.strm"},
				{"Id":"e9-wrong-series","Type":"Episode","SeriesId":"tv-wrong","ParentIndexNumber":1,"IndexNumber":9,"Path":"/strm/Show.4K/S01E09.strm"}
			]}`))
		default:
			t.Errorf("unexpected query: %s", r.URL)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/emby", "token", time.Second)
	heights, err := c.PresentSeasonEpisodeHeights(context.Background(), 279405, 1)
	if err != nil {
		t.Fatalf("PresentSeasonEpisodeHeights error: %v", err)
	}
	want := map[int]int{
		1: 2160, // MediaStreams
		2: 2160, // MediaSources multi-version max
		3: 2160, // Path bounded 4K
		4: 1080, // Path bounded 1080p while ignoring non-boundary sw34k9abc
		5: 0,    // Path non-boundary sw34k9abc must NOT misclassify as 2160
	}
	if !reflect.DeepEqual(heights, want) {
		t.Fatalf("heights = %v, want %v", heights, want)
	}
}

func TestPresentSeasonEpisodeDetails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("IncludeItemTypes") {
		case "Series":
			_, _ = w.Write([]byte(`{"Items":[{"Id":"tv-95396","Type":"Series","ProviderIds":{"Tmdb":"95396"}}]}`))
		case "Episode":
			_, _ = w.Write([]byte(`{"Items":[
				{"Id":"e1","Type":"Episode","SeriesId":"tv-95396","ParentIndexNumber":1,"IndexNumber":1,"MediaSources":[
					{"Name":"Severance.S01E01.1080p.WEB-DL","Path":"/media/Severance.S01E01.1080p.WEB-DL.mkv","MediaStreams":[{"Type":"Video","Width":1920,"Height":1080}]},
					{"Name":"Severance.S01E01.2160p.UHD.REMUX","Path":"/media/Severance.S01E01.2160p.UHD.REMUX.strm","MediaStreams":[]}
				]},
				{"Id":"e2","Type":"Episode","SeriesId":"tv-95396","ParentIndexNumber":1,"IndexNumber":2,"Path":"/media/Severance.S01E02.1080p.BluRay.x265.mkv","MediaStreams":[{"Type":"Video","Width":1920,"Height":1080}]}
			]}`))
		default:
			t.Errorf("unexpected query: %s", r.URL)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL+"/emby", "token", time.Second)
	heights, variants, err := c.PresentSeasonEpisodeDetails(context.Background(), 95396, 1)
	if err != nil {
		t.Fatalf("PresentSeasonEpisodeDetails error: %v", err)
	}
	if heights[1] != 2160 || heights[2] != 1080 {
		t.Fatalf("unexpected heights: %v", heights)
	}
	if len(variants[1]) != 2 || variants[1][0].Height != 1080 || variants[1][1].Height != 2160 || !strings.Contains(variants[1][1].Label, "REMUX") {
		t.Fatalf("unexpected episode 1 variants: %+v", variants[1])
	}
	if len(variants[2]) != 1 || variants[2][0].Height != 1080 || !strings.Contains(variants[2][0].Label, "BluRay") {
		t.Fatalf("unexpected episode 2 variants: %+v", variants[2])
	}
}
