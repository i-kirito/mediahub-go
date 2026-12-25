package library

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

// slowEmby blocks ListItems until released, keeping an in-flight refiner scan
// observable for the single-flight tests. A closed release channel unblocks
// subsequent calls immediately, so restarts after completion work too.
type slowEmby struct {
	fakeEmby
	release chan struct{}
	items   []EmbyMediaItem
}

func (e *slowEmby) ListItems(_ context.Context, _ EmbyItemQuery) ([]EmbyMediaItem, error) {
	<-e.release
	return e.items, nil
}

// TestRefinerScanStartSingleFlight covers POST /api/refiner/scan/start
// (legacy refiner_engine "Start Scan"): the frontend starts a scan and polls
// scan/status; a second start while running must 400 with "进行中" in the
// message, and the status payload must carry the progress fields the
// dashboard reads (is_scanning/progress/scanned_count/total_count).
func TestRefinerScanStartSingleFlight(t *testing.T) {
	mgr := openTestDB(t)
	emby := &slowEmby{
		fakeEmby: fakeEmby{configured: true},
		release:  make(chan struct{}),
		items: []EmbyMediaItem{
			{ID: "m1", Name: "Movie One", Type: "Movie", LibraryID: "lib-1", LibraryName: "Movies", ProviderIDs: map[string]string{"Tmdb": "1"}},
			{ID: "m2", Name: "Movie Two", Type: "Movie", LibraryID: "lib-1", LibraryName: "Movies"},
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	type statusData struct {
		IsScanning   bool `json:"is_scanning"`
		ScannedCount int  `json:"scanned_count"`
		TotalCount   int  `json:"total_count"`
		Progress     int  `json:"progress"`
	}
	getStatus := func() statusData {
		t.Helper()
		rec := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/status", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("scan/status status=%d body=%s", rec.Code, rec.Body.String())
		}
		var status struct {
			Status string     `json:"status"`
			Data   statusData `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &status); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if status.Status != "success" {
			t.Fatalf("status envelope: %s", rec.Body.String())
		}
		return status.Data
	}

	// Start scan -> accepted, running.
	rec := doJSONReq(t, router, http.MethodPost, "/api/refiner/scan/start", map[string]any{"excluded_libraries": []string{"Trash"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("scan/start status=%d body=%s", rec.Code, rec.Body.String())
	}
	var start struct {
		Status string `json:"status"`
		Data   struct {
			IsScanning bool `json:"is_scanning"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &start); err != nil {
		t.Fatal(err)
	}
	if start.Status != "success" || !start.Data.IsScanning {
		t.Fatalf("unexpected start response: %s", rec.Body.String())
	}

	// Status while running.
	if d := getStatus(); !d.IsScanning {
		t.Fatalf("expected running status: %+v", d)
	}

	// Second start while running -> 400 with 进行中 (frontend special-case).
	rec = doJSONReq(t, router, http.MethodPost, "/api/refiner/scan/start", map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("double start status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}
	var errBody struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errBody.Message, "进行中") {
		t.Fatalf("double-start message must contain 进行中: %q", errBody.Message)
	}

	// Release the scan; status must settle to complete with counts.
	close(emby.release)
	deadline := time.Now().Add(5 * time.Second)
	var done statusData
	for {
		done = getStatus()
		if !done.IsScanning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scan never completed: %+v", done)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if done.Progress != 100 || done.ScannedCount != 2 || done.TotalCount != 2 {
		t.Fatalf("completed status wrong: %+v", done)
	}

	// A fresh start after completion is accepted again (channel stays closed).
	rec = doJSONReq(t, router, http.MethodPost, "/api/refiner/scan/start", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("restart status=%d body=%s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 100; i++ {
		if d := getStatus(); !d.IsScanning {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestRefinerScanStartEmbyUnconfigured verifies a scan cannot start without a
// configured Emby client (explicit error, not a silent success).
func TestRefinerScanStartEmbyUnconfigured(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	router := chi.NewRouter()
	svc.MountRoutes(router)

	rec := doJSONReq(t, router, http.MethodPost, "/api/refiner/scan/start", map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unconfigured status=%d want 400 body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status != "error" || !strings.Contains(body.Message, "Emby") {
		t.Fatalf("unexpected error body: %s", rec.Body.String())
	}
}

func TestRefinerExcludedLibrariesQueryAndPrune(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	emby := &slowEmby{
		fakeEmby: fakeEmby{configured: true},
		release:  make(chan struct{}),
		items: []EmbyMediaItem{
			{ID: "keep-1", Name: "正经电影", Type: "Movie", Path: "华语电影/正经电影.strm"},
		},
	}
	close(emby.release)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))

	// Seed legacy rows including one from an excluded library where library_name was blank.
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{ItemID: "keep-1", Title: "正经电影", MediaType: "Movie", FilePath: "华语电影/正经电影.strm", Resolution: "1080p", VideoCodec: "hevc", Score: 70},
		{ItemID: "adult-1", Title: "涩涩片", MediaType: "Movie", FilePath: "小姐姐/ABC-001.strm", Resolution: "1080p", VideoCodec: "h264", Score: 40},
		{ItemID: "adult-2", Title: "里番片", MediaType: "Movie", LibraryID: "lib-lifan", LibraryName: "里番", FilePath: "里番/01.strm", Resolution: "720p", VideoCodec: "h264", Score: 30},
	}); err != nil {
		t.Fatalf("seed refiner_items: %v", err)
	}
	if _, err := svc.SaveRefinerConfig(ctx, RefinerConfig{
		TargetQuality:     "2160p",
		MinScoreThreshold: 110,
		ExcludedLibraries: []string{"小姐姐", "lib-lifan"},
	}); err != nil {
		t.Fatalf("SaveRefinerConfig: %v", err)
	}

	router := chi.NewRouter()
	svc.MountRoutes(router)
	rec := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/items?page=1&page_size=20", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scan/items status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status string `json:"status"`
		Total  int    `json:"total"`
		Data   struct {
			Summary RefinerScanSummary `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode scan/items: %v", err)
	}
	if resp.Total != 1 || resp.Data.Summary.TotalCount != 1 {
		t.Fatalf("expected 1 visible item after exclusion, got total=%d summary=%+v", resp.Total, resp.Data.Summary)
	}

	// ReplaceRefinerItems must prune rows no longer in the scanned result.
	if err := svc.store.ReplaceRefinerItems(ctx, []RefinerItem{
		{ItemID: "keep-1", Title: "正经电影", MediaType: "Movie", LibraryName: "华语电影", FilePath: "华语电影/正经电影.strm", Resolution: "1080p", VideoCodec: "hevc", Score: 70},
	}); err != nil {
		t.Fatalf("ReplaceRefinerItems: %v", err)
	}
	var rawCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM refiner_items`).Scan(&rawCount); err != nil {
		t.Fatal(err)
	}
	if rawCount != 1 {
		t.Fatalf("expected ReplaceRefinerItems to prune stale rows to 1, got %d", rawCount)
	}
}

type countingFoldersEmby struct {
	fakeEmby
	calls int
}

func (c *countingFoldersEmby) GetVirtualFolders(_ context.Context) ([]EmbyLibrary, error) {
	c.calls++
	return []EmbyLibrary{
		{ID: "lib-adult", Name: "小姐姐", CollectionType: "movies"},
	}, nil
}

func TestRefinerScanItemsCacheIndexAndSDRSummary(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	emby := &countingFoldersEmby{fakeEmby: fakeEmby{configured: true}}
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))

	// Seed rows including a DV+HDR item (both flags set), an SDR 1080p item, and a Windows-backslash excluded item.
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{ItemID: "dv-1", Title: "杜比大片", MediaType: "Movie", FilePath: "华语电影/杜比大片.strm", Resolution: "2160p", VideoCodec: "hevc", HasHDR: true, HasDoVi: true, Score: 112},
		{ItemID: "sdr-1", Title: "普通1080", MediaType: "Movie", FilePath: "华语电影/普通1080.strm", Resolution: "1080p", VideoCodec: "h264", HasHDR: false, HasDoVi: false, Score: 45},
		{ItemID: "win-ex", Title: "屏蔽目录", MediaType: "Movie", FilePath: `小姐姐\WIN-001.strm`, Resolution: "1080p", VideoCodec: "h264", Score: 20},
	}); err != nil {
		t.Fatalf("seed refiner_items: %v", err)
	}
	if _, err := svc.SaveRefinerConfig(ctx, RefinerConfig{
		TargetQuality:     "2160p",
		MinScoreThreshold: 110,
		ExcludedLibraries: []string{"lib-adult"},
	}); err != nil {
		t.Fatalf("SaveRefinerConfig: %v", err)
	}

	// Verify idx_refiner_items_score_id exists.
	var idxName string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='index' AND name='idx_refiner_items_score_id'`).Scan(&idxName); err != nil {
		t.Fatalf("expected idx_refiner_items_score_id index: %v", err)
	}

	router := chi.NewRouter()
	svc.MountRoutes(router)

	// Two requests should only call GetVirtualFolders once thanks to the TTL cache.
	rec1 := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/items?page=1&page_size=20&sort_order=desc", nil)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first scan/items status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	rec2 := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/items?page=1&page_size=20&resolution=1080", nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second scan/items status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if emby.calls != 1 {
		t.Fatalf("expected GetVirtualFolders to be cached (1 call), got %d", emby.calls)
	}

	var resp1 struct {
		Total int `json:"total"`
		Data  struct {
			Items   []map[string]any   `json:"items"`
			Summary RefinerScanSummary `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec1.Body.Bytes(), &resp1); err != nil {
		t.Fatal(err)
	}
	if resp1.Total != 2 || resp1.Data.Summary.TotalCount != 2 {
		t.Fatalf("expected 2 visible items (Windows backslash path excluded), got total=%d summary=%+v", resp1.Total, resp1.Data.Summary)
	}
	if resp1.Data.Summary.HdrDist["sdr"] != 1 {
		t.Fatalf("expected accurate sdr=1 (DV+HDR must not double-subtract), got %+v", resp1.Data.Summary.HdrDist)
	}
	if len(resp1.Data.Items) != 2 || resp1.Data.Items[0]["emby_id"] != "dv-1" {
		t.Fatalf("expected descending score order starting with dv-1, got %+v", resp1.Data.Items)
	}

	var resp2 struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatal(err)
	}
	if resp2.Total != 1 {
		t.Fatalf("expected resolution=1080 alias to match 1 item, got %d", resp2.Total)
	}

	// Upsert must invalidate summary & count caches.
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{ItemID: "sdr-2", Title: "新增1080", MediaType: "Movie", FilePath: "华语电影/新增1080.strm", Resolution: "1080p", VideoCodec: "hevc", Score: 65},
	}); err != nil {
		t.Fatal(err)
	}
	rec3 := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/items?page=1&page_size=20&resolution=1080p", nil)
	if rec3.Code != http.StatusOK {
		t.Fatalf("third scan/items status=%d body=%s", rec3.Code, rec3.Body.String())
	}
	var resp3 struct {
		Total int `json:"total"`
		Data  struct {
			Summary RefinerScanSummary `json:"summary"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec3.Body.Bytes(), &resp3); err != nil {
		t.Fatal(err)
	}
	if resp3.Total != 2 || resp3.Data.Summary.TotalCount != 3 {
		t.Fatalf("expected cache invalidation after upsert (total=2, summary=3), got total=%d summary=%+v", resp3.Total, resp3.Data.Summary)
	}
}

func TestRefinerUnifiedSummaryFiltersAndIgnores(t *testing.T) {
	runCase := func(t *testing.T, withSQL bool) {
		ctx := context.Background()
		var svc *Service
		if withSQL {
			mgr := openTestDB(t)
			svc = NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
		} else {
			svc = NewService()
		}

		seed := []RefinerItem{
			{ItemID: "m-4k-dv", Title: "Blade 4K", MediaType: "Movie", LibraryName: "Movies", FilePath: "Movies/Blade.mkv", Resolution: "2160p", VideoCodec: "hevc", HasHDR: true, HasDoVi: true, Score: 100},
			{ItemID: "m-1080-hdr10", Title: "Arrival HDR10", MediaType: "Movie", LibraryName: "Movies", FilePath: "Movies/Arrival.mkv", Resolution: "1080p", VideoCodec: "h264", HasHDR: true, HasDoVi: false, Score: 75},
			{ItemID: "series-9_s1", Title: "Cosmos · S01", MediaType: "Season", SeriesID: "series-9", SeasonNumber: 1, EpisodeCount: 8, LibraryName: "TV", FilePath: "TV/Cosmos/Season 1", Resolution: "720p", VideoCodec: "av1", HasHDR: false, HasDoVi: false, Score: 55},
			{ItemID: "m-sd-other", Title: "Old Tape", MediaType: "Movie", LibraryName: "Movies", FilePath: "Movies/OldTape.avi", Resolution: "480p", VideoCodec: "mpeg4", HasHDR: false, HasDoVi: false, Score: 20},
			{ItemID: "m-unknown", Title: "Pending Probe", MediaType: "Movie", LibraryName: "Movies", FilePath: "Movies/Pending.strm", Resolution: "unknown", VideoCodec: "", HasHDR: false, HasDoVi: false, Score: 0},
		}
		if err := svc.store.UpsertRefinerItems(ctx, seed); err != nil {
			t.Fatalf("seed refiner_items: %v", err)
		}

		router := chi.NewRouter()
		svc.MountRoutes(router)

		fetchScan := func(qs string) (int, []map[string]any, RefinerScanSummary) {
			t.Helper()
			rec := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/items?"+qs, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/refiner/scan/items?%s status=%d body=%s", qs, rec.Code, rec.Body.String())
			}
			var resp struct {
				Status string `json:"status"`
				Total  int    `json:"total"`
				Data   struct {
					Items   []map[string]any   `json:"items"`
					Summary RefinerScanSummary `json:"summary"`
				} `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode scan/items: %v", err)
			}
			return resp.Total, resp.Data.Items, resp.Data.Summary
		}

		// 1. Full summary verification
		total, _, sum := fetchScan("page=1&page_size=20")
		if total != 5 || sum.Total != 5 || sum.TotalCount != 5 {
			t.Fatalf("total mismatch: total=%d sum=%+v", total, sum)
		}
		if sum.Res4K != 1 || sum.Res1080P != 1 || sum.Res720P != 1 || sum.ResOther != 1 || sum.AnomalyCount != 1 {
			t.Fatalf("resolution/anomaly breakdown mismatch (SD must not mix with unknown): %+v", sum)
		}
		if sum.HdrDV != 1 || sum.HdrHDR10 != 1 || sum.HdrSDR != 3 || (sum.HdrDV+sum.HdrHDR10+sum.HdrSDR) != sum.Total {
			t.Fatalf("hdr breakdown must be mutually exclusive and sum to total: %+v", sum)
		}
		if sum.CodecHEVC != 1 || sum.CodecH264 != 1 || sum.CodecAV1 != 1 || sum.CodecOther != 1 {
			t.Fatalf("codec breakdown mismatch: %+v", sum)
		}
		if sum.IgnoredCount != 0 {
			t.Fatalf("expected ignored_count=0, got %d", sum.IgnoredCount)
		}

		// 2. Multi-dimensional filter accuracy & cache isolation (hdr, codec, resolution)
		for _, tc := range []struct {
			qs      string
			wantLen int
			wantID  string
		}{
			{"hdr=dv", 1, "m-4k-dv"},
			{"hdr=dolby_vision", 1, "m-4k-dv"},
			{"hdr=hdr10", 1, "m-1080-hdr10"},
			{"hdr=hdr", 2, ""},
			{"hdr=sdr", 3, ""},
			{"codec=hevc", 1, "m-4k-dv"},
			{"codec=h264", 1, "m-1080-hdr10"},
			{"codec=avc", 1, "m-1080-hdr10"},
			{"codec=av1", 1, "series-9_s1"},
			{"codec=other", 1, "m-sd-other"},
			{"resolution=sd", 1, "m-sd-other"},
			{"resolution=other", 1, "m-sd-other"},
			{"anomaly=yes", 1, "m-unknown"},
			{"hdr=dv&codec=hevc", 1, "m-4k-dv"},
			{"hdr=dv&codec=h264", 0, ""},
		} {
			gotTotal, gotItems, _ := fetchScan("page=1&page_size=20&" + tc.qs)
			if gotTotal != tc.wantLen || len(gotItems) != tc.wantLen {
				t.Fatalf("filter %q: got total=%d len=%d want %d", tc.qs, gotTotal, len(gotItems), tc.wantLen)
			}
			if tc.wantID != "" && gotItems[0]["emby_id"] != tc.wantID {
				t.Fatalf("filter %q: got item %v want %s", tc.qs, gotItems[0]["emby_id"], tc.wantID)
			}
		}

		// 3. Ignore both an anomaly Movie and a Season item via /api/refiner/ignore_batch
		rec := doJSONReq(t, router, http.MethodPost, "/api/refiner/ignore_batch", map[string]any{
			"items": []map[string]string{
				{"item_id": "m-unknown", "item_name": "Pending Probe"},
				{"item_id": "series-9_s1", "item_name": "Cosmos · S01"},
			},
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("ignore_batch status=%d body=%s", rec.Code, rec.Body.String())
		}

		// Cache must be invalidated immediately; ignored items excluded from list & anomaly_count.
		totalAfter, itemsAfter, sumAfter := fetchScan("page=1&page_size=20")
		if totalAfter != 3 || len(itemsAfter) != 3 || sumAfter.Total != 3 || sumAfter.AnomalyCount != 0 || sumAfter.Res720P != 0 || sumAfter.IgnoredCount != 2 {
			t.Fatalf("post-ignore state mismatch: total=%d len=%d sum=%+v", totalAfter, len(itemsAfter), sumAfter)
		}

		// ListRefinerItems & /api/refiner/items & /api/refiner/scan/status must also exclude ignored entries.
		listedAfter, err := svc.ListRefinerItems(ctx, RefinerItemFilter{Limit: 20})
		if err != nil {
			t.Fatalf("ListRefinerItems post-ignore: %v", err)
		}
		if listedAfter.Total != 3 || len(listedAfter.Items) != 3 {
			t.Fatalf("ListRefinerItems post-ignore expected 3 items, got total=%d len=%d", listedAfter.Total, len(listedAfter.Items))
		}
		for _, it := range listedAfter.Items {
			if it.ItemID == "m-unknown" || it.ItemID == "series-9_s1" {
				t.Fatalf("ignored item %q leaked into ListRefinerItems", it.ItemID)
			}
		}
		stRec := doJSONReq(t, router, http.MethodGet, "/api/refiner/scan/status", nil)
		if stRec.Code != http.StatusOK {
			t.Fatalf("GET /api/refiner/scan/status = %d body=%s", stRec.Code, stRec.Body.String())
		}
		var stResp struct {
			Data struct {
				Total int `json:"total"`
			} `json:"data"`
		}
		if err := json.Unmarshal(stRec.Body.Bytes(), &stResp); err != nil {
			t.Fatal(err)
		}
		if stResp.Data.Total != 3 {
			t.Fatalf("scan/status total post-ignore = %d want 3", stResp.Data.Total)
		}

		// Verify GET /api/refiner/ignores returns enriched metadata for movie + season.
		igRec := doJSONReq(t, router, http.MethodGet, "/api/refiner/ignores", nil)
		if igRec.Code != http.StatusOK {
			t.Fatalf("GET /api/refiner/ignores status=%d body=%s", igRec.Code, igRec.Body.String())
		}
		var igResp struct {
			Status string              `json:"status"`
			Data   []RefinerIgnoreItem `json:"data"`
		}
		if err := json.Unmarshal(igRec.Body.Bytes(), &igResp); err != nil {
			t.Fatal(err)
		}
		if len(igResp.Data) != 2 {
			t.Fatalf("expected 2 ignored items, got %+v", igResp.Data)
		}
		foundSeason := false
		for _, it := range igResp.Data {
			if it.ItemID == "series-9_s1" && it.MediaType == "Season" && it.SeasonNumber == 1 && it.Resolution == "720p" {
				foundSeason = true
			}
		}
		if !foundSeason {
			t.Fatalf("expected enriched season metadata in /api/refiner/ignores, got %+v", igResp.Data)
		}

		// 4. Unignore restores items and invalidates cache immediately.
		unRec := doJSONReq(t, router, http.MethodPost, "/api/refiner/unignore_batch", map[string]any{
			"item_ids": []string{"m-unknown", "series-9_s1"},
		})
		if unRec.Code != http.StatusOK {
			t.Fatalf("unignore_batch status=%d body=%s", unRec.Code, unRec.Body.String())
		}
		totalRestored, _, sumRestored := fetchScan("page=1&page_size=20")
		if totalRestored != 5 || sumRestored.Total != 5 || sumRestored.AnomalyCount != 1 || sumRestored.Res720P != 1 || sumRestored.IgnoredCount != 0 {
			t.Fatalf("post-unignore state mismatch: total=%d sum=%+v", totalRestored, sumRestored)
		}
		listedRestored, err := svc.ListRefinerItems(ctx, RefinerItemFilter{Limit: 20})
		if err != nil {
			t.Fatalf("ListRefinerItems post-unignore: %v", err)
		}
		if listedRestored.Total != 5 || len(listedRestored.Items) != 5 {
			t.Fatalf("ListRefinerItems post-unignore expected 5 items, got total=%d len=%d", listedRestored.Total, len(listedRestored.Items))
		}
	}

	t.Run("sqlite", func(t *testing.T) { runCase(t, true) })
	t.Run("memory", func(t *testing.T) { runCase(t, false) })
}

func TestRefinerUnignoreLargeBatchChunked(t *testing.T) {
	runCase := func(t *testing.T, withSQL bool) {
		ctx := context.Background()
		var svc *Service
		if withSQL {
			mgr := openTestDB(t)
			svc = NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
		} else {
			svc = NewService()
		}

		const batchSize = 1150
		ignores := make([]RefinerIgnoreItem, batchSize)
		ids := make([]string, batchSize)
		for i := 0; i < batchSize; i++ {
			id := fmt.Sprintf("bulk-item-%04d", i)
			ignores[i] = RefinerIgnoreItem{ItemID: id, ItemName: fmt.Sprintf("Bulk Movie %04d", i)}
			ids[i] = id
		}

		added, totalAfterAdd, err := svc.store.IgnoreRefinerItems(ctx, ignores)
		if err != nil {
			t.Fatalf("IgnoreRefinerItems(%d): %v", batchSize, err)
		}
		if added != batchSize || totalAfterAdd != batchSize {
			t.Fatalf("IgnoreRefinerItems got (%d,%d) want (%d,%d)", added, totalAfterAdd, batchSize, batchSize)
		}

		deleted, remaining, err := svc.store.UnignoreRefinerItems(ctx, ids)
		if err != nil {
			t.Fatalf("UnignoreRefinerItems(%d): %v", batchSize, err)
		}
		if deleted != batchSize || remaining != 0 {
			t.Fatalf("UnignoreRefinerItems got (%d,%d) want (%d,0)", deleted, remaining, batchSize)
		}
	}

	t.Run("sqlite", func(t *testing.T) { runCase(t, true) })
	t.Run("memory", func(t *testing.T) { runCase(t, false) })
}
