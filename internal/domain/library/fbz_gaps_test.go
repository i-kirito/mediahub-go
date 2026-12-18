package library

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/gateway/emby"
)

func TestFBZGapsPaginationCacheMarksAndFailure(t *testing.T) {
	const base = "/api/admin/missing-episodes"
	var summaryCalls, pageCalls atomic.Int32
	var unsupported, loop atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "fixture-key" {
			t.Error("native request missing header")
		}
		if unsupported.Load() {
			http.Error(w, "fixture-key", http.StatusNotFound)
			return
		}
		switch r.URL.Path {
		case base + "/summary":
			summaryCalls.Add(1)
			fmt.Fprint(w, `{"totalMissing":2,"totalUnaired":1,"totalIgnored":1,"affectedSeriesCount":1,"libraries":[{"id":"L1","name":"TV"}]}`)
		case base:
			pageCalls.Add(1)
			if r.URL.Query().Get("limit") != "200" {
				t.Error("incorrect limit")
			}
			switch r.URL.Query().Get("cursor") {
			case "":
				fmt.Fprint(w, `{"items":[
					{"seriesId":"S1","seriesTitle":"Severance","seasonNumber":2,"episodeNumber":3,"status":"missing","airDate":"2025-01-29","libraryId":"L1","tmdbId":42},
					{"seriesId":"S1","seasonNumber":2,"episodeNumber":4,"status":"unaired"},
					{"seriesId":"S2","seasonNumber":1,"episodeNumber":1,"status":"ignored"}
				],"nextCursor":"v/+=1"}`)
			case "v/+=1":
				fmt.Fprint(w, `{"items":[
					{"seriesId":"S1","seriesTitle":"Severance","seasonNumber":2,"episodeNumber":3,"status":"missing"},
					{"seriesId":"S1","seriesTitle":"Severance","seasonNumber":2,"episodeNumber":5,"status":"missing","libraryId":"L1"}
				]`)
				if loop.Load() {
					fmt.Fprint(w, `,"nextCursor":"v/+=1"}`)
				} else {
					fmt.Fprint(w, "}")
				}
			default:
				t.Error("cursor escaped incorrectly")
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithFBZMissingClient(emby.NewClient(server.URL+"/emby", "fixture-key", 0)))
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	router := svc.Routes()
	request := func(method, path, payload string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(payload)))
		return rec
	}
	if rec := request("GET", "/api/gaps/config", ""); !strings.Contains(rec.Body.String(), `"gap_data_source":"self_scan"`) {
		t.Fatal(rec.Body.String())
	}
	if rec := request("POST", "/api/gaps/config", `{"gap_data_source":"fbz_native","resource_source_order":"aiying_only"}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	if order := svc.ResourceSourceOrder(ctx); order != "aiying_only" {
		t.Fatalf("persisted order=%s", order)
	}
	if rec := request("POST", "/api/gaps/config", `{"resource_source_order":"invalid"}`); rec.Code != 400 {
		t.Fatal(rec.Body.String())
	}
	if rec := request("POST", "/api/gaps/auto-fill/toggle", `{"series_id":"S1","enabled":true}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	if _, err := svc.CreateTransferMark(ctx, CreateTransferMarkRequest{
		ResourceKey: "mark-1", SeriesID: "S1", SeasonNumber: 2, EpisodeNumbers: []int{3}, Status: "transferred",
	}); err != nil {
		t.Fatal(err)
	}
	rec := request("GET", "/api/gaps/scan/progress", "")
	var out struct {
		Data struct {
			Results []struct {
				SeriesName  string `json:"series_name"`
				LibraryName string `json:"library_name"`
				AutoFill    bool   `json:"auto_fill"`
				Gaps        []struct {
					Episode, Status int
					Date            string
				}
			}
		}
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Data.Results) != 1 {
		t.Fatal(rec.Body.String())
	}
	series := out.Data.Results[0]
	if series.SeriesName != "Severance" || series.LibraryName != "TV" || !series.AutoFill || len(series.Gaps) != 2 ||
		series.Gaps[0].Episode != 3 || series.Gaps[0].Status != 1 || series.Gaps[0].Date != "2025-01-29" || series.Gaps[1].Episode != 5 {
		t.Fatal(rec.Body.String())
	}
	request("GET", "/api/gaps/scan/progress", "")
	if summaryCalls.Load() != 1 || pageCalls.Load() != 2 {
		t.Fatal("snapshot cache was bypassed")
	}
	if rec = request("POST", "/api/gaps/scan/start", ""); rec.Code != 200 || summaryCalls.Load() != 2 || pageCalls.Load() != 4 {
		t.Fatal(rec.Body.String())
	}
	loop.Store(true)
	if rec = request("GET", "/api/gaps/scan/progress?refresh=1", ""); rec.Code != 502 || !strings.Contains(rec.Body.String(), "游标") {
		t.Fatal(rec.Body.String())
	}
	unsupported.Store(true)
	if rec = request("POST", "/api/gaps/scan/start", ""); rec.Code != 502 || !strings.Contains(rec.Body.String(), "未提供") ||
		strings.Contains(rec.Body.String(), "fixture-key") {
		t.Fatal(rec.Body.String())
	}
}
