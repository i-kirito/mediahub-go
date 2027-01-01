package emby

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestNormalizeSeriesState(t *testing.T) {
	endedCases := []string{
		"ended",
		"Ended",
		"  ENDED  ",
		"canceled",
		"Canceled",
		"cancelled",
		"CANCELLED",
		"已完结",
		" 完结 ",
	}
	for _, raw := range endedCases {
		if got := NormalizeSeriesState(raw); got != "ended" {
			t.Errorf("NormalizeSeriesState(%q) = %q, want %q", raw, got, "ended")
		}
	}

	ongoingCases := []string{
		"returning series",
		"Returning Series",
		"  RETURNING SERIES ",
		"continuing",
		"Continuing",
		"returning",
		"in production",
		"In Production",
		"planned",
		"pilot",
		"连载中",
		" 播出中 ",
		"更新中",
	}
	for _, raw := range ongoingCases {
		if got := NormalizeSeriesState(raw); got != "ongoing" {
			t.Errorf("NormalizeSeriesState(%q) = %q, want %q", raw, got, "ongoing")
		}
	}

	unknownCases := []string{
		"",
		"   ",
		"unknown",
		"on hiatus",
		"待定",
		"movie",
	}
	for _, raw := range unknownCases {
		if got := NormalizeSeriesState(raw); got != "" {
			t.Errorf("NormalizeSeriesState(%q) = %q, want empty string", raw, got)
		}
	}
}

func TestFBZMissingPageSeriesStatusAndSeriesStateQuery(t *testing.T) {
	var seenQueries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/admin/missing-episodes" {
			http.NotFound(w, r)
			return
		}
		seenQueries = append(seenQueries, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"items": [
				{
					"id": 9620,
					"seriesId": "5db710f4-8092-4456-a63e-ba4aa54fc4c2",
					"seriesPosterTag": "1083698",
					"seriesStatus": "Ended",
					"seriesTitle": "斗破苍穹之少年归来",
					"seasonNumber": 1,
					"episodeNumber": 4,
					"episodeName": "萧炎知道了古玉来历",
					"airDate": "2023-12-08",
					"status": "missing",
					"tmdbId": "241007",
					"libraryId": "370c37da-5450-41fa-8c5b-f3dc7ab26679",
					"libraryName": "国漫"
				},
				{
					"id": 9621,
					"seriesId": "legacy-series-0275",
					"seriesTitle": "旧版兼容剧集",
					"seasonNumber": 1,
					"episodeNumber": 2,
					"status": "missing",
					"tmdbId": "100001",
					"libraryId": "lib-1",
					"libraryName": "国产剧"
				},
				{
					"id": 9622,
					"seriesId": "null-status-series",
					"seriesStatus": null,
					"seriesTitle": "空状态剧集",
					"seasonNumber": 1,
					"episodeNumber": 3,
					"status": "missing",
					"tmdbId": "100002",
					"libraryId": "lib-1",
					"libraryName": "国产剧"
				}
			],
			"nextCursor": ""
		}`)
	}))
	defer srv.Close()

	client := NewClient(srv.URL+"/emby", "test-key", 0)
	ctx := context.Background()

	// 1. Default FBZMissingPage omits seriesState and parses seriesStatus cleanly (including legacy & null).
	page, err := client.FBZMissingPage(ctx, "")
	if err != nil {
		t.Fatalf("FBZMissingPage failed: %v", err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(page.Items))
	}
	if page.Items[0].SeriesStatus != "Ended" || NormalizeSeriesState(page.Items[0].SeriesStatus) != "ended" {
		t.Fatalf("item[0] seriesStatus=%q", page.Items[0].SeriesStatus)
	}
	if page.Items[1].SeriesStatus != "" || page.Items[2].SeriesStatus != "" {
		t.Fatalf("expected legacy/null seriesStatus empty, got %q and %q", page.Items[1].SeriesStatus, page.Items[2].SeriesStatus)
	}
	if seenQueries[0].Has("seriesState") {
		t.Fatalf("default call must omit seriesState, got query %q", seenQueries[0].Encode())
	}

	// 2. Explicit seriesState="all" also omits seriesState.
	if _, err := client.FBZMissingPageWithOptions(ctx, FBZMissingPageOptions{SeriesState: "all"}); err != nil {
		t.Fatalf("SeriesState=all failed: %v", err)
	}
	if seenQueries[1].Has("seriesState") {
		t.Fatalf("seriesState=all must omit seriesState, got query %q", seenQueries[1].Encode())
	}

	// 3. Explicit "ended" and "ongoing" forward seriesState.
	if _, err := client.FBZMissingPageWithOptions(ctx, FBZMissingPageOptions{Cursor: "c1", SeriesState: "ended"}); err != nil {
		t.Fatalf("SeriesState=ended failed: %v", err)
	}
	if got := seenQueries[2].Get("seriesState"); got != "ended" {
		t.Fatalf("expected seriesState=ended, got %q", got)
	}
	if got := seenQueries[2].Get("cursor"); got != "c1" {
		t.Fatalf("expected cursor=c1, got %q", got)
	}

	if _, err := client.FBZMissingPageWithOptions(ctx, FBZMissingPageOptions{SeriesState: "ONGOING"}); err != nil {
		t.Fatalf("SeriesState=ONGOING failed: %v", err)
	}
	if got := seenQueries[3].Get("seriesState"); got != "ongoing" {
		t.Fatalf("expected seriesState=ongoing, got %q", got)
	}

	// 4. Invalid seriesState fails closed without issuing an upstream HTTP request.
	before := len(seenQueries)
	if _, err := client.FBZMissingPageWithOptions(ctx, FBZMissingPageOptions{SeriesState: "bogus"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for invalid seriesState, got %v", err)
	}
	if len(seenQueries) != before {
		t.Fatalf("invalid seriesState should not hit upstream server")
	}
}
