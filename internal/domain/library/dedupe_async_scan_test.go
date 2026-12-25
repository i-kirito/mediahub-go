package library

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
)

type blockingDedupeEmby struct {
	fakeEmby
	entered   chan struct{}
	release   chan struct{}
	listCalls atomic.Int32
	failErr   error
}

func (b *blockingDedupeEmby) ListItems(ctx context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	b.listCalls.Add(1)
	if b.entered != nil {
		select {
		case b.entered <- struct{}{}:
		default:
		}
	}
	if b.release != nil {
		select {
		case <-b.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if b.failErr != nil {
		return nil, b.failErr
	}
	return b.fakeEmby.ListItems(ctx, q)
}

func waitDedupeScanComplete(t *testing.T, router http.Handler) DedupeScanStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rr := doJSONReq(t, router, http.MethodGet, "/api/dedupe/status", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /api/dedupe/status code=%d body=%s", rr.Code, rr.Body.String())
		}
		var env struct {
			Success bool             `json:"success"`
			Data    DedupeScanStatus `json:"data"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode status: %v", err)
		}
		if !env.Data.IsScanning {
			return env.Data
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for async dedupe scan to complete")
	return DedupeScanStatus{}
}

func TestDedupeAsyncScan_ProgressSingleFlightAndExcludedLibraries(t *testing.T) {
	mgr := openTestDB(t)
	emby := &blockingDedupeEmby{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		fakeEmby: fakeEmby{
			configured: true,
			libraries: []EmbyLibrary{
				{ID: "lib-movies", Name: "Movies", CollectionType: "movies"},
				{ID: "lib-tv", Name: "TV Series", CollectionType: "tvshows"},
				{ID: "3", Name: "SkipByID", CollectionType: "movies"},
				{ID: "lib-skip-name", Name: "SkipByName", CollectionType: "movies"},
			},
			items: []EmbyMediaItem{
				// Included Movie duplicates (lib-movies) — note `/3/` in path must NOT be falsely excluded by library ID "3".
				{
					ID:          "mv-1",
					Name:        "Synthetic Horizon",
					Type:        "Movie",
					LibraryID:   "lib-movies",
					LibraryName: "Movies",
					Path:        "/media/movies/3/HorizonA/Horizon.2160p.strm",
					ProviderIDs: map[string]string{"Tmdb": "900101"},
				},
				{
					ID:          "mv-2",
					Name:        "Synthetic Horizon",
					Type:        "Movie",
					LibraryID:   "lib-movies",
					LibraryName: "Movies",
					Path:        "/media/archive/3/HorizonB/Horizon.1080p.strm",
					ProviderIDs: map[string]string{"Tmdb": "900101"},
				},
				// Included Episode duplicates (lib-tv)
				{
					ID:                "tv-1",
					Name:              "Synthetic Odyssey S01E01 2160p",
					SeriesName:        "Synthetic Odyssey",
					Type:              "Episode",
					ParentIndexNumber: 1,
					IndexNumber:       1,
					LibraryID:         "lib-tv",
					LibraryName:       "TV Series",
					Path:              "/media/tv/Odyssey.S01E01.2160p.strm",
					ProviderIDs:       map[string]string{"Tmdb": "900202"},
				},
				{
					ID:                "tv-2",
					Name:              "Synthetic Odyssey S01E01 1080p",
					SeriesName:        "Synthetic Odyssey",
					Type:              "Episode",
					ParentIndexNumber: 1,
					IndexNumber:       1,
					LibraryID:         "lib-tv",
					LibraryName:       "TV Series",
					Path:              "/media/tv/Odyssey.S01E01.1080p.strm",
					ProviderIDs:       map[string]string{"Tmdb": "900202"},
				},
				// Excluded by numeric Library ID ("3")
				{
					ID:          "skip-id-1",
					Name:        "Excluded By ID",
					Type:        "Movie",
					LibraryID:   "3",
					LibraryName: "SkipByID",
					Path:        "/media/skip1/A/SkipID.2160p.strm",
					ProviderIDs: map[string]string{"Tmdb": "900303"},
				},
				{
					ID:          "skip-id-2",
					Name:        "Excluded By ID",
					Type:        "Movie",
					LibraryID:   "3",
					LibraryName: "SkipByID",
					Path:        "/media/skip1/B/SkipID.1080p.strm",
					ProviderIDs: map[string]string{"Tmdb": "900303"},
				},
				// Excluded by Library Name (SkipByName)
				{
					ID:          "skip-name-1",
					Name:        "Excluded By Name",
					Type:        "Movie",
					LibraryID:   "lib-skip-name",
					LibraryName: "SkipByName",
					Path:        "/media/skip2/A/SkipName.2160p.strm",
					ProviderIDs: map[string]string{"Tmdb": "900404"},
				},
				{
					ID:          "skip-name-2",
					Name:        "Excluded By Name",
					Type:        "Movie",
					LibraryID:   "lib-skip-name",
					LibraryName: "SkipByName",
					Path:        "/media/skip2/B/SkipName.1080p.strm",
					ProviderIDs: map[string]string{"Tmdb": "900404"},
				},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	t.Cleanup(svc.StopDedupeScan)

	router := chi.NewRouter()
	svc.MountRoutes(router)

	// 0. Idle status before any scan must always return a non-empty message string.
	idleStatusRR := doJSONReq(t, router, http.MethodGet, "/api/dedupe/status", nil)
	if idleStatusRR.Code != http.StatusOK {
		t.Fatalf("idle GET /api/dedupe/status code=%d body=%s", idleStatusRR.Code, idleStatusRR.Body.String())
	}
	var idleEnv struct {
		Success bool             `json:"success"`
		Data    DedupeScanStatus `json:"data"`
	}
	if err := json.Unmarshal(idleStatusRR.Body.Bytes(), &idleEnv); err != nil {
		t.Fatalf("decode idle status: %v", err)
	}
	if !idleEnv.Success || idleEnv.Data.IsScanning || strings.TrimSpace(idleEnv.Data.Message) == "" {
		t.Fatalf("unexpected idle status: %+v", idleEnv)
	}

	// 1. Launch async scan with excluded_libraries (by numeric ID and by Name, with mixed case & whitespace).
	startRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/scan", map[string]any{
		"async":              true,
		"excluded_libraries": []string{"  3  ", " skipbyname "},
	})
	if startRR.Code != http.StatusOK {
		t.Fatalf("async POST /api/dedupe/scan code=%d body=%s", startRR.Code, startRR.Body.String())
	}
	var startRes DedupeScanResult
	if err := json.Unmarshal(startRR.Body.Bytes(), &startRes); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if !startRes.Success || startRes.Status != "success" || !startRes.IsScanning || strings.TrimSpace(startRes.Msg) == "" {
		t.Fatalf("expected immediate async start envelope, got %+v", startRes)
	}

	// Wait until background goroutine enters Emby ListItems.
	select {
	case <-emby.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for async dedupe scan to enter ListItems")
	}

	// 2. Poll GET /api/dedupe/status while scanning is active.
	runningRR := doJSONReq(t, router, http.MethodGet, "/api/dedupe/status", nil)
	if runningRR.Code != http.StatusOK {
		t.Fatalf("running GET /api/dedupe/status code=%d", runningRR.Code)
	}
	var runningEnv struct {
		Success bool             `json:"success"`
		Data    DedupeScanStatus `json:"data"`
	}
	if err := json.Unmarshal(runningRR.Body.Bytes(), &runningEnv); err != nil {
		t.Fatalf("decode running status: %v", err)
	}
	if !runningEnv.Success || !runningEnv.Data.IsScanning {
		t.Fatalf("expected is_scanning=true while blocked, got %+v", runningEnv)
	}
	if runningEnv.Data.Progress < 1 || runningEnv.Data.Progress >= 100 || strings.TrimSpace(runningEnv.Data.Message) == "" {
		t.Fatalf("expected bounded in-flight progress and non-empty message, got %+v", runningEnv.Data)
	}

	// 3. Concurrent async & sync POST /api/dedupe/scan must be atomically rejected (409 Conflict).
	for _, dupPayload := range []map[string]any{{"async": true}, {"async": false}} {
		dupRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/scan", dupPayload)
		if dupRR.Code != http.StatusConflict {
			t.Fatalf("expected 409 Conflict on concurrent scan (payload=%v), got %d body=%s", dupPayload, dupRR.Code, dupRR.Body.String())
		}
		var dupBody struct {
			Success    bool   `json:"success"`
			Status     string `json:"status"`
			IsScanning bool   `json:"is_scanning"`
			Msg        string `json:"msg"`
		}
		if err := json.Unmarshal(dupRR.Body.Bytes(), &dupBody); err != nil {
			t.Fatalf("decode 409 body: %v", err)
		}
		if dupBody.Success || !dupBody.IsScanning || strings.TrimSpace(dupBody.Msg) == "" {
			t.Fatalf("unexpected 409 conflict payload: %+v", dupBody)
		}
	}

	// Release the blocked scan and wait for natural completion via GET /api/dedupe/status.
	close(emby.release)
	doneStatus := waitDedupeScanComplete(t, router)
	if doneStatus.IsScanning || doneStatus.Progress != 100 || doneStatus.LastError != "" {
		t.Fatalf("expected completed scan status, got %+v", doneStatus)
	}
	if !strings.Contains(doneStatus.Message, "✅") {
		t.Fatalf("expected completion marker in message, got %q", doneStatus.Message)
	}
	if doneStatus.ScannedItems != 4 || doneStatus.GroupsFound != 2 {
		t.Fatalf("expected 4 scanned items and 2 duplicate groups after excluding 2 libraries, got %+v", doneStatus)
	}
	// Only 2 included libraries should have been queried (SkipByID and SkipByName skipped before ListItems).
	if gotCalls := emby.listCalls.Load(); gotCalls != 2 {
		t.Fatalf("expected ListItems called only for 2 non-excluded libraries, got %d", gotCalls)
	}

	// 4. Verify GET /api/dedupe/results carries facets and excludes both skipped libraries.
	resRR := doJSONReq(t, router, http.MethodGet, "/api/dedupe/results?page=1&page_size=40", nil)
	if resRR.Code != http.StatusOK {
		t.Fatalf("GET /api/dedupe/results code=%d body=%s", resRR.Code, resRR.Body.String())
	}
	var resEnv struct {
		Success        bool                        `json:"success"`
		Data           map[string][]map[string]any `json:"data"`
		TotalAllGroups int                         `json:"total_all_groups"`
		TypeCounts     map[string]int              `json:"type_counts"`
		Libraries      []DedupeLibraryFacet        `json:"libraries"`
	}
	if err := json.Unmarshal(resRR.Body.Bytes(), &resEnv); err != nil {
		t.Fatalf("decode results: %v", err)
	}
	if !resEnv.Success || len(resEnv.Data) != 2 || resEnv.TotalAllGroups != 2 {
		t.Fatalf("expected 2 non-excluded duplicate groups, got %+v", resEnv)
	}
	if _, bad := resEnv.Data["movie:tmdb:900303"]; bad {
		t.Fatalf("library excluded by ID leaked into results: %+v", resEnv.Data)
	}
	if _, bad := resEnv.Data["movie:tmdb:900404"]; bad {
		t.Fatalf("library excluded by Name leaked into results: %+v", resEnv.Data)
	}
	if resEnv.TypeCounts["Movie"] != 1 || resEnv.TypeCounts["Episode"] != 1 {
		t.Fatalf("unexpected type_counts: %+v", resEnv.TypeCounts)
	}
	if len(resEnv.Libraries) != 2 {
		t.Fatalf("expected 2 library facets, got %+v", resEnv.Libraries)
	}

	// 5. Verify GET /api/dedupe/libraries includes valid numeric item_count.
	libsRR := doJSONReq(t, router, http.MethodGet, "/api/dedupe/libraries", nil)
	if libsRR.Code != http.StatusOK {
		t.Fatalf("GET /api/dedupe/libraries code=%d body=%s", libsRR.Code, libsRR.Body.String())
	}
	var libsEnv struct {
		Success bool             `json:"success"`
		Data    []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(libsRR.Body.Bytes(), &libsEnv); err != nil {
		t.Fatalf("decode libraries: %v", err)
	}
	if !libsEnv.Success || len(libsEnv.Data) != 4 {
		t.Fatalf("expected 4 libraries, got %+v", libsEnv)
	}
	for _, lib := range libsEnv.Data {
		cnt, ok := lib["item_count"].(float64)
		if !ok || cnt != 2 {
			t.Fatalf("expected numeric item_count=2 on library %v, got %v", lib["name"], lib["item_count"])
		}
	}
}

func TestDedupeSyncCompatStrategyWhitelistClosedLoopAndErrorRedaction(t *testing.T) {
	mgr := openTestDB(t)
	emby := &blockingDedupeEmby{
		fakeEmby: fakeEmby{
			configured: true,
			items: []EmbyMediaItem{
				// Episode 1: 4K raw without Chinese subtitles
				{
					ID:                "ep-raw-4k",
					Name:              "SubTest S01E01 2160p",
					SeriesName:        "SubTest",
					Type:              "Episode",
					ParentIndexNumber: 1,
					IndexNumber:       1,
					LibraryName:       "Anime",
					Path:              "/media/anime/Raw/SubTest.S01E01.2160p.HEVC.strm",
					ProviderIDs:       map[string]string{"Tmdb": "810001"},
					MediaSources: []EmbyMediaSource{{
						Path: "/media/anime/Raw/SubTest.S01E01.2160p.HEVC.strm",
						Size: 12 * 1024 * 1024 * 1024,
						Streams: []EmbyMediaStream{
							{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160},
						},
					}},
				},
				// Episode 2: 1080p compact with ASS Chinese subtitles
				{
					ID:                "ep-ass-1080",
					Name:              "SubTest S01E01 1080p ASS",
					SeriesName:        "SubTest",
					Type:              "Episode",
					ParentIndexNumber: 1,
					IndexNumber:       1,
					LibraryName:       "Anime",
					Path:              "/media/anime/Sub/SubTest.S01E01.1080p.AV1.strm",
					ProviderIDs:       map[string]string{"Tmdb": "810001"},
					MediaSources: []EmbyMediaSource{{
						Path: "/media/anime/Sub/SubTest.S01E01.1080p.AV1.strm",
						Size: 1 * 1024 * 1024 * 1024,
						Streams: []EmbyMediaStream{
							{Type: "Video", Codec: "av1", Width: 1920, Height: 1080},
							{Type: "Subtitle", Codec: "ass", Language: "chi", DisplayTitle: "简中特效"},
						},
					}},
				},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	t.Cleanup(svc.StopDedupeScan)

	router := chi.NewRouter()
	svc.MountRoutes(router)

	// 1. Default synchronous POST /api/dedupe/scan (async: false) returns success: true & full result synchronously.
	syncRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/scan", map[string]any{})
	if syncRR.Code != http.StatusOK {
		t.Fatalf("sync POST /api/dedupe/scan code=%d body=%s", syncRR.Code, syncRR.Body.String())
	}
	var syncRes DedupeScanResult
	if err := json.Unmarshal(syncRR.Body.Bytes(), &syncRes); err != nil {
		t.Fatalf("decode sync scan result: %v", err)
	}
	if !syncRes.Success || syncRes.Status != "success" || syncRes.IsScanning || syncRes.DuplicateGroups != 1 {
		t.Fatalf("unexpected default sync scan result: %+v", syncRes)
	}
	// Under default quality strategy, 4K item is kept first.
	if syncRes.Groups[0].Items[0].ItemID != "ep-raw-4k" || syncRes.Groups[0].Items[0].ActionHint != DedupeHintKeep {
		t.Fatalf("expected default quality strategy to keep 4K item, got %+v", syncRes.Groups[0].Items)
	}

	// 2. Strategy "subs" and "custom" (with out-of-bounds weights clamped safely) prioritize ASS Chinese subtitles.
	for _, reqBody := range []map[string]any{
		{"strategy": "subs"},
		{"strategy": "custom", "custom_weights": map[string]int{"res": 20, "codec": 10, "hdr": 0, "chi": -10, "ass": 150}},
	} {
		stRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/scan", reqBody)
		if stRR.Code != http.StatusOK {
			t.Fatalf("strategy scan (%v) code=%d body=%s", reqBody, stRR.Code, stRR.Body.String())
		}
		var stRes DedupeScanResult
		if err := json.Unmarshal(stRR.Body.Bytes(), &stRes); err != nil {
			t.Fatalf("decode strategy scan: %v", err)
		}
		if stRes.Groups[0].Items[0].ItemID != "ep-ass-1080" || stRes.Groups[0].Items[0].ActionHint != DedupeHintKeep {
			t.Fatalf("expected strategy %v to keep ep-ass-1080, got %+v", reqBody, stRes.Groups[0].Items)
		}
	}

	// 3. Whitelist closed-loop with frontend `{ items: [{ group_key, title }] }` payload:
	//    ignore -> query whitelist -> results empty -> rescan stays exempt -> remove ({ group_keys }) -> restored!
	const gk = "episode:tmdb:810001:S01E01"
	ignoreRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/ignore", map[string]any{
		"items": []map[string]string{
			{"group_key": gk, "title": "SubTest S1E1"},
		},
	})
	if ignoreRR.Code != http.StatusOK {
		t.Fatalf("POST /api/dedupe/ignore items payload failed: %d body=%s", ignoreRR.Code, ignoreRR.Body.String())
	}

	wlRR := doJSONReq(t, router, http.MethodGet, "/api/dedupe/whitelist", nil)
	if wlRR.Code != http.StatusOK {
		t.Fatalf("GET /api/dedupe/whitelist code=%d", wlRR.Code)
	}
	var wlEnv struct {
		Success bool                   `json:"success"`
		Data    []DedupeWhitelistEntry `json:"data"`
	}
	if err := json.Unmarshal(wlRR.Body.Bytes(), &wlEnv); err != nil {
		t.Fatalf("decode whitelist: %v", err)
	}
	if !wlEnv.Success || len(wlEnv.Data) != 1 || wlEnv.Data[0].GroupKey != gk || wlEnv.Data[0].Title != "SubTest S1E1" {
		t.Fatalf("unexpected whitelist entries: %+v", wlEnv)
	}

	// Whitelisted group must immediately disappear from default GET /api/dedupe/results.
	afterIgnoreRes, err := svc.GetDedupeResults(context.Background(), DedupeFilter{})
	if err != nil || afterIgnoreRes.Total != 0 {
		t.Fatalf("expected 0 visible duplicate groups after ignore, got total=%d err=%v", afterIgnoreRes.Total, err)
	}

	// Rescanning must continue to honor dedupe_whitelist.
	rescanRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/scan", map[string]any{})
	if rescanRR.Code != http.StatusOK {
		t.Fatalf("rescan failed: %d", rescanRR.Code)
	}
	afterRescanRes, err := svc.GetDedupeResults(context.Background(), DedupeFilter{})
	if err != nil || afterRescanRes.Total != 0 {
		t.Fatalf("expected whitelisted group to remain hidden after rescan, got total=%d err=%v", afterRescanRes.Total, err)
	}

	// Remove from whitelist using frontend's `{ group_keys: [...] }` contract -> immediately restores group!
	rmRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/whitelist/remove", map[string]any{
		"group_keys": []string{gk},
	})
	if rmRR.Code != http.StatusOK {
		t.Fatalf("POST /api/dedupe/whitelist/remove group_keys failed: %d body=%s", rmRR.Code, rmRR.Body.String())
	}
	wlAfterRmRR := doJSONReq(t, router, http.MethodGet, "/api/dedupe/whitelist", nil)
	_ = json.Unmarshal(wlAfterRmRR.Body.Bytes(), &wlEnv)
	if len(wlEnv.Data) != 0 {
		t.Fatalf("expected empty whitelist after remove, got %+v", wlEnv.Data)
	}
	restoredRes, err := svc.GetDedupeResults(context.Background(), DedupeFilter{})
	if err != nil || restoredRes.Total != 1 {
		t.Fatalf("expected group restored immediately after whitelist remove, got total=%d err=%v", restoredRes.Total, err)
	}

	// 4. Async scan failure records desensitized error message with ❌ and resets is_scanning=false.
	emby.failErr = errors.New(`Get "http://198.51.100.42:8096/Items?api_key=synthetic_secret_token_123": upstream timeout`)
	failStartRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/scan", map[string]any{"async": true})
	if failStartRR.Code != http.StatusOK {
		t.Fatalf("async fail scan start code=%d", failStartRR.Code)
	}
	failStatus := waitDedupeScanComplete(t, router)
	if failStatus.IsScanning || !strings.Contains(failStatus.Message, "❌") || !strings.Contains(failStatus.LastError, "upstream timeout") {
		t.Fatalf("expected failed non-scanning status with ❌ message and sanitized upstream error, got %+v", failStatus)
	}
	for _, secret := range []string{"198.51.100.42", "synthetic_secret_token_123"} {
		if strings.Contains(failStatus.Message, secret) || strings.Contains(failStatus.LastError, secret) {
			t.Fatalf("status leaked sensitive detail %q: %+v", secret, failStatus)
		}
	}
}

func TestDedupeScanLifecycle_StopRaceSyncWaitAndRestart(t *testing.T) {
	// 1. Sync scan blocked in ListItems must be cancelled and waited on by StopDedupeScan.
	mgr := openTestDB(t)
	syncEntered := make(chan struct{}, 1)
	syncUnblock := make(chan struct{})
	syncEmby := &blockingDedupeEmby{
		entered: syncEntered,
		release: syncUnblock,
		fakeEmby: fakeEmby{
			configured: true,
			items: []EmbyMediaItem{
				{ID: "s-1", Name: "Sync Movie", Type: "Movie", Path: "/media/s1.strm", ProviderIDs: map[string]string{"Tmdb": "700001"}},
			},
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(syncEmby),
	)

	syncErrCh := make(chan error, 1)
	go func() {
		_, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{Async: false})
		syncErrCh <- err
	}()

	select {
	case <-syncEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for sync scan to enter ListItems")
	}

	stopDone := make(chan struct{})
	go func() {
		svc.StopDedupeScan()
		close(stopDone)
	}()

	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("StopDedupeScan did not cancel and finish blocked sync scan")
	}

	syncErr := <-syncErrCh
	if !errors.Is(syncErr, context.Canceled) {
		t.Fatalf("expected cancelled sync scan error, got %v", syncErr)
	}

	// 2. After StopDedupeScan, both sync and async scans must be rejected without calling ListItems.
	callsBefore := syncEmby.listCalls.Load()
	for _, async := range []bool{false, true} {
		_, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{Async: async})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled after StopDedupeScan (async=%v), got %v", async, err)
		}
	}
	if syncEmby.listCalls.Load() != callsBefore {
		t.Fatalf("expected no ListItems calls after StopDedupeScan, before=%d after=%d", callsBefore, syncEmby.listCalls.Load())
	}

	// 3. Restarting lifecycle via StartRefinerAutoRescan resets stopped and allows scanning again.
	close(syncUnblock)
	lifecycleCtx, lifecycleCancel := context.WithCancel(context.Background())
	defer lifecycleCancel()
	svc.StartRefinerAutoRescan(lifecycleCtx)
	t.Cleanup(svc.StopRefinerAutoRescan)

	res, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{Async: false})
	if err != nil || !res.Success {
		t.Fatalf("expected scan to succeed after StartRefinerAutoRescan, res=%+v err=%v", res, err)
	}

	// 4. Stress concurrent ScanDedupe(Async: true) + StopDedupeScan + StartRefinerAutoRescan under -race
	// to verify there is no WaitGroup misuse / Add-vs-Wait panic.
	for i := 0; i < 20; i++ {
		iterCtx, iterCancel := context.WithCancel(context.Background())
		svc.StartRefinerAutoRescan(iterCtx)

		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			_, _ = svc.ScanDedupe(context.Background(), DedupeScanRequest{Async: true})
		}()
		go func() {
			defer wg.Done()
			svc.StopDedupeScan()
		}()
		go func() {
			defer wg.Done()
			svc.StopDedupeScan()
		}()
		wg.Wait()
		iterCancel()
	}
}

func TestDedupeAsyncScan_ConcurrentWhitelistConsistencyAndTitlePreservation(t *testing.T) {
	mgr := openTestDB(t)
	const (
		groupA = "movie:tmdb:910001"
		groupB = "movie:tmdb:910002"
	)

	emby := &blockingDedupeEmby{
		entered: make(chan struct{}, 1),
		release: make(chan struct{}),
		fakeEmby: fakeEmby{
			configured: true,
			libraries: []EmbyLibrary{
				{ID: "lib-m", Name: "Movies", CollectionType: "movies"},
			},
			items: []EmbyMediaItem{
				// Group A: initially NOT whitelisted, ignored concurrently during async scan.
				{
					ID: "ga-1", Name: "Alpha Movie", Type: "Movie", LibraryID: "lib-m", LibraryName: "Movies",
					Path: "/media/movies/AlphaA/Alpha.2160p.strm", ProviderIDs: map[string]string{"Tmdb": "910001"},
					MediaSources: []EmbyMediaSource{{Path: "/media/movies/AlphaA/Alpha.2160p.strm", Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}}}},
				},
				{
					ID: "ga-2", Name: "Alpha Movie", Type: "Movie", LibraryID: "lib-m", LibraryName: "Movies",
					Path: "/media/movies/AlphaB/Alpha.1080p.strm", ProviderIDs: map[string]string{"Tmdb": "910001"},
					MediaSources: []EmbyMediaSource{{Path: "/media/movies/AlphaB/Alpha.1080p.strm", Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1080}}}},
				},
				// Group B: initially whitelisted, removed concurrently during async scan.
				{
					ID: "gb-1", Name: "Beta Movie", Type: "Movie", LibraryID: "lib-m", LibraryName: "Movies",
					Path: "/media/movies/BetaA/Beta.2160p.strm", ProviderIDs: map[string]string{"Tmdb": "910002"},
					MediaSources: []EmbyMediaSource{{Path: "/media/movies/BetaA/Beta.2160p.strm", Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160}}}},
				},
				{
					ID: "gb-2", Name: "Beta Movie", Type: "Movie", LibraryID: "lib-m", LibraryName: "Movies",
					Path: "/media/movies/BetaB/Beta.1080p.strm", ProviderIDs: map[string]string{"Tmdb": "910002"},
					MediaSources: []EmbyMediaSource{{Path: "/media/movies/BetaB/Beta.1080p.strm", Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1080}}}},
				},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
	)
	t.Cleanup(svc.StopDedupeScan)

	router := chi.NewRouter()
	svc.MountRoutes(router)

	// Pre-whitelist Group B before scan starts.
	preRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/ignore", map[string]any{
		"items": []map[string]string{{"group_key": groupB, "title": "Beta Movie"}},
	})
	if preRR.Code != http.StatusOK {
		t.Fatalf("pre-whitelist Group B failed: %d body=%s", preRR.Code, preRR.Body.String())
	}

	// Start async scan; it blocks inside ListItems.
	startRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/scan", map[string]any{"async": true})
	if startRR.Code != http.StatusOK {
		t.Fatalf("start async scan failed: %d body=%s", startRR.Code, startRR.Body.String())
	}
	select {
	case <-emby.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for async scan to block in ListItems")
	}

	// Concurrently ignore Group A and remove Group B from whitelist while scan is in-flight.
	ignoreRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/ignore", map[string]any{
		"items": []map[string]string{{"group_key": groupA, "title": "Alpha Movie Kept Title"}},
	})
	if ignoreRR.Code != http.StatusOK {
		t.Fatalf("concurrent ignore Group A failed: %d body=%s", ignoreRR.Code, ignoreRR.Body.String())
	}
	rmRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/whitelist/remove", map[string]any{
		"group_keys": []string{groupB},
	})
	if rmRR.Code != http.StatusOK {
		t.Fatalf("concurrent remove Group B failed: %d body=%s", rmRR.Code, rmRR.Body.String())
	}

	// Release scan and wait for completion.
	close(emby.release)
	doneStatus := waitDedupeScanComplete(t, router)
	if doneStatus.LastError != "" || doneStatus.GroupsFound != 1 {
		t.Fatalf("expected 1 active group after concurrent whitelist mutations, got %+v", doneStatus)
	}

	// Visible results must contain ONLY Group B, with IsRecommendedDel restored on lower-quality copy.
	visibleRes, err := svc.GetDedupeResults(context.Background(), DedupeFilter{})
	if err != nil {
		t.Fatalf("GetDedupeResults: %v", err)
	}
	if visibleRes.Total != 1 || len(visibleRes.Groups) != 1 || visibleRes.Groups[0].GroupKey != groupB {
		t.Fatalf("expected only Group B visible, got %+v", visibleRes.Groups)
	}
	hasRecDel := false
	for _, it := range visibleRes.Groups[0].Items {
		if it.IsExempt {
			t.Fatalf("Group B item should not be exempt: %+v", it)
		}
		if it.IsRecommendedDel {
			hasRecDel = true
		}
	}
	if !hasRecDel {
		t.Fatalf("expected Group B lower-quality item to have IsRecommendedDel=true, got %+v", visibleRes.Groups[0].Items)
	}

	// Group A must be persisted as exempt with IsRecommendedDel=false.
	allRes, err := svc.GetDedupeResults(context.Background(), DedupeFilter{IncludeExempt: true})
	if err != nil {
		t.Fatalf("GetDedupeResults(IncludeExempt): %v", err)
	}
	foundA := false
	for _, g := range allRes.Groups {
		if g.GroupKey == groupA {
			foundA = true
			for _, it := range g.Items {
				if !it.IsExempt || it.IsRecommendedDel {
					t.Fatalf("Group A item must be exempt and not recommended for delete: %+v", it)
				}
			}
		}
	}
	if !foundA {
		t.Fatalf("expected Group A persisted as exempt in dedupe_results")
	}

	// Direct transaction-level reconciliation test in Store.ReplaceDedupeResults (SQLite & memory):
	// Pass stale flags (Group A marked non-exempt/rec-del, Group B marked exempt/non-rec-del).
	staleItems := []DedupeItem{
		{
			ScanID: "stale-tx", GroupKey: groupA, ItemID: "ga-2", Title: "Alpha Movie",
			ActionHint: DedupeHintDelete115RebuildSTRM, IsExempt: false, IsRecommendedDel: true,
		},
		{
			ScanID: "stale-tx", GroupKey: groupB, ItemID: "gb-2", Title: "Beta Movie",
			ActionHint: DedupeHintDelete115RebuildSTRM, IsExempt: true, IsRecommendedDel: false,
		},
	}
	if err := svc.store.ReplaceDedupeResults(context.Background(), staleItems); err != nil {
		t.Fatalf("ReplaceDedupeResults(SQLite): %v", err)
	}
	afterTxItems, err := svc.store.ListDedupeResults(context.Background(), DedupeFilter{IncludeExempt: true})
	if err != nil || len(afterTxItems) != 2 {
		t.Fatalf("ListDedupeResults after tx: len=%d err=%v", len(afterTxItems), err)
	}
	for _, it := range afterTxItems {
		if it.GroupKey == groupA && (!it.IsExempt || it.IsRecommendedDel) {
			t.Fatalf("SQLite ReplaceDedupeResults failed to enforce whitelist on Group A: %+v", it)
		}
		if it.GroupKey == groupB && (it.IsExempt || !it.IsRecommendedDel) {
			t.Fatalf("SQLite ReplaceDedupeResults failed to restore Group B: %+v", it)
		}
	}

	// Duplicate ignore without title must preserve existing non-empty title & created_at (SQLite + memory).
	wlBefore, err := svc.store.ListDedupeWhitelistEntries(context.Background())
	if err != nil || len(wlBefore) != 1 {
		t.Fatalf("ListDedupeWhitelistEntries before: %+v err=%v", wlBefore, err)
	}
	origCreatedAt := wlBefore[0].CreatedAt

	dupIgnoreRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/ignore", map[string]any{
		"group_keys": []string{groupA},
	})
	if dupIgnoreRR.Code != http.StatusOK {
		t.Fatalf("duplicate ignore without title failed: %d body=%s", dupIgnoreRR.Code, dupIgnoreRR.Body.String())
	}
	wlAfter, err := svc.store.ListDedupeWhitelistEntries(context.Background())
	if err != nil || len(wlAfter) != 1 {
		t.Fatalf("ListDedupeWhitelistEntries after: %+v err=%v", wlAfter, err)
	}
	if wlAfter[0].Title != "Alpha Movie Kept Title" {
		t.Fatalf("expected existing whitelist title preserved, got %q", wlAfter[0].Title)
	}
	if wlAfter[0].CreatedAt != origCreatedAt {
		t.Fatalf("expected existing created_at preserved (%q), got %q", origCreatedAt, wlAfter[0].CreatedAt)
	}

	// Memory store parity check for AddDedupeWhitelist title preservation and ReplaceDedupeResults alignment.
	memStore := NewStore(nil, nil, func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) })
	if err := memStore.AddDedupeWhitelist(context.Background(), []DedupeWhitelistEntry{{GroupKey: groupA, Title: "Mem Title"}}); err != nil {
		t.Fatalf("mem AddDedupeWhitelist initial: %v", err)
	}
	if err := memStore.AddDedupeWhitelist(context.Background(), []DedupeWhitelistEntry{{GroupKey: groupA, Title: ""}}); err != nil {
		t.Fatalf("mem AddDedupeWhitelist empty title: %v", err)
	}
	memWL, err := memStore.ListDedupeWhitelistEntries(context.Background())
	if err != nil || len(memWL) != 1 || memWL[0].Title != "Mem Title" {
		t.Fatalf("mem store failed to preserve title: %+v err=%v", memWL, err)
	}
	if err := memStore.ReplaceDedupeResults(context.Background(), staleItems); err != nil {
		t.Fatalf("mem ReplaceDedupeResults: %v", err)
	}
	memItems, err := memStore.ListDedupeResults(context.Background(), DedupeFilter{IncludeExempt: true})
	if err != nil || len(memItems) != 2 {
		t.Fatalf("mem ListDedupeResults: %+v err=%v", memItems, err)
	}
	for _, it := range memItems {
		if it.GroupKey == groupA && (!it.IsExempt || it.IsRecommendedDel) {
			t.Fatalf("mem ReplaceDedupeResults failed to enforce whitelist on Group A: %+v", it)
		}
		if it.GroupKey == groupB && (it.IsExempt || !it.IsRecommendedDel) {
			t.Fatalf("mem ReplaceDedupeResults failed to restore Group B: %+v", it)
		}
	}
}

type pagingDedupeEmby struct {
	fakeEmby
	mu           sync.Mutex
	queries      []EmbyItemQuery
	pagesByStart map[int][]EmbyMediaItem
	totalCount   int
}

func (p *pagingDedupeEmby) ListItems(ctx context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	items, _, err := p.ListItemsPage(ctx, q)
	return items, err
}

func (p *pagingDedupeEmby) ListItemsPage(ctx context.Context, q EmbyItemQuery) ([]EmbyMediaItem, int, error) {
	p.mu.Lock()
	p.queries = append(p.queries, q)
	p.mu.Unlock()
	if p.pagesByStart != nil {
		page := p.pagesByStart[q.StartIndex]
		return page, p.totalCount, nil
	}
	items, err := p.fakeEmby.ListItems(ctx, q)
	return items, len(items), err
}

func TestDedupeScan_DuplicateItemIDNoSelfGroupAndEmptyOrExcludedLibraries(t *testing.T) {
	t.Run("duplicate ItemID across pages does not self-group", func(t *testing.T) {
		mgr := openTestDB(t)
		dupItem := EmbyMediaItem{
			ID:          "item-overlap-1",
			Name:        "Unique Film",
			Type:        "Movie",
			LibraryID:   "lib-1",
			LibraryName: "Movies",
			Path:        "/media/movies/Unique/Unique.2160p.strm",
			ProviderIDs: map[string]string{"Tmdb": "950001"},
		}
		multiSrcItem := EmbyMediaItem{
			ID:          "item-multi-1",
			Name:        "MultiSrc Film",
			Type:        "Movie",
			LibraryID:   "lib-1",
			LibraryName: "Movies",
			Path:        "/media/movies/Multi/Multi.2160p.strm",
			ProviderIDs: map[string]string{"Tmdb": "950002"},
			MediaSources: []EmbyMediaSource{
				{ID: "src-a", Path: "/media/movies/Multi/Multi.2160p.strm"},
			},
		}
		emby := &pagingDedupeEmby{
			fakeEmby: fakeEmby{
				configured: true,
				libraries:  []EmbyLibrary{{ID: "lib-1", Name: "Movies", CollectionType: "movies"}},
			},
			// Simulate page drift: StartIndex=0 returns 2 items, next StartIndex=2 repeats dupItem and multiSrcItem.
			pagesByStart: map[int][]EmbyMediaItem{
				0: {dupItem, multiSrcItem},
				2: {dupItem, multiSrcItem},
			},
			totalCount: 4,
		}
		svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
		t.Cleanup(svc.StopDedupeScan)

		res, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{Async: false})
		if err != nil {
			t.Fatalf("ScanDedupe: %v", err)
		}
		if res.TotalItemsScanned != 2 {
			t.Fatalf("expected 2 unique items scanned after ItemID dedupe, got %d", res.TotalItemsScanned)
		}
		if res.DuplicateGroups != 0 || len(res.Groups) != 0 {
			t.Fatalf("duplicate ItemID must not self-group into duplicate pair, got %+v", res.Groups)
		}
	})

	t.Run("excluding all libraries does not fall back to global scan", func(t *testing.T) {
		mgr := openTestDB(t)
		emby := &pagingDedupeEmby{
			fakeEmby: fakeEmby{
				configured: true,
				libraries: []EmbyLibrary{
					{ID: "lib-a", Name: "Movies"},
					{ID: "lib-b", Name: "Series"},
				},
				items: []EmbyMediaItem{
					{ID: "m1", Name: "A", Type: "Movie", LibraryID: "lib-a", LibraryName: "Movies", ProviderIDs: map[string]string{"Tmdb": "960001"}},
					{ID: "m2", Name: "A", Type: "Movie", LibraryID: "lib-a", LibraryName: "Movies", ProviderIDs: map[string]string{"Tmdb": "960001"}},
				},
			},
		}
		svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
		t.Cleanup(svc.StopDedupeScan)

		res, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{
			ExcludedLibraries: []string{"lib-a", "Series"},
		})
		if err != nil {
			t.Fatalf("ScanDedupe all excluded: %v", err)
		}
		if res.TotalItemsScanned != 0 || res.DuplicateGroups != 0 {
			t.Fatalf("expected 0 scanned items when all libraries excluded, got %+v", res)
		}
		if len(emby.queries) != 0 {
			t.Fatalf("expected 0 ListItems queries when all libraries excluded, got %+v", emby.queries)
		}
	})

	t.Run("empty VirtualFolder ID alongside valid ID does not trigger global ParentID empty scan", func(t *testing.T) {
		mgr := openTestDB(t)
		emby := &pagingDedupeEmby{
			fakeEmby: fakeEmby{
				configured: true,
				libraries: []EmbyLibrary{
					{ID: "lib-valid", Name: "ValidLib"},
					{ID: "", Name: "EmptyIDLib"},
				},
				items: []EmbyMediaItem{
					{ID: "v1", Name: "Valid Film", Type: "Movie", LibraryID: "lib-valid", LibraryName: "ValidLib", Path: "/media/v1.strm", ProviderIDs: map[string]string{"Tmdb": "970001"}},
					{ID: "v2", Name: "Valid Film", Type: "Movie", LibraryID: "lib-valid", LibraryName: "ValidLib", Path: "/media/v2.strm", ProviderIDs: map[string]string{"Tmdb": "970001"}},
				},
			},
		}
		svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
		t.Cleanup(svc.StopDedupeScan)

		res, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{})
		if err != nil {
			t.Fatalf("ScanDedupe mixed IDs: %v", err)
		}
		if len(emby.queries) != 1 || emby.queries[0].ParentID != "lib-valid" {
			t.Fatalf("expected exactly 1 query with ParentID=lib-valid (no global ParentID='' query), got %+v", emby.queries)
		}
		if res.DuplicateGroups != 1 {
			t.Fatalf("expected 1 duplicate group from valid library, got %+v", res)
		}
	})

	t.Run("all candidate VirtualFolders empty ID performs single global fallback filtered by LibraryName", func(t *testing.T) {
		mgr := openTestDB(t)
		emby := &pagingDedupeEmby{
			fakeEmby: fakeEmby{
				configured: true,
				libraries: []EmbyLibrary{
					{ID: "", Name: "KeepByName"},
					{ID: "", Name: "SkipByName"},
				},
				items: []EmbyMediaItem{
					{ID: "k1", Name: "Kept", Type: "Movie", LibraryName: "KeepByName", Path: "/media/k1.strm", ProviderIDs: map[string]string{"Tmdb": "980001"}},
					{ID: "k2", Name: "Kept", Type: "Movie", LibraryName: "KeepByName", Path: "/media/k2.strm", ProviderIDs: map[string]string{"Tmdb": "980001"}},
					{ID: "s1", Name: "Skipped", Type: "Movie", LibraryName: "SkipByName", Path: "/media/s1.strm", ProviderIDs: map[string]string{"Tmdb": "980002"}},
					{ID: "s2", Name: "Skipped", Type: "Movie", LibraryName: "SkipByName", Path: "/media/s2.strm", ProviderIDs: map[string]string{"Tmdb": "980002"}},
				},
			},
		}
		svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithEmbyClient(emby))
		t.Cleanup(svc.StopDedupeScan)

		res, err := svc.ScanDedupe(context.Background(), DedupeScanRequest{
			ExcludedLibraries: []string{"SkipByName"},
		})
		if err != nil {
			t.Fatalf("ScanDedupe all empty IDs: %v", err)
		}
		if len(emby.queries) != 1 || emby.queries[0].ParentID != "" {
			t.Fatalf("expected 1 global fallback query with ParentID='', got %+v", emby.queries)
		}
		if res.DuplicateGroups != 1 || res.Groups[0].GroupKey != "movie:tmdb:980001" {
			t.Fatalf("expected only KeepByName group, got %+v", res.Groups)
		}
	})
}

func TestSanitizeDedupeScanError_BearerAndUTF8Truncation(t *testing.T) {
	rawErr := errors.New(`auth failed: Authorization: Bearer synthetic_jwt_token_abc123; bearer another_token_xyz from http://198.51.100.42:8096/Items?api_key=synth_key`)
	sanitized := sanitizeDedupeScanError(rawErr)
	for _, forbidden := range []string{"synthetic_jwt_token_abc123", "another_token_xyz", "198.51.100.42", "synth_key"} {
		if strings.Contains(sanitized, forbidden) {
			t.Fatalf("sanitized error leaked %q: %q", forbidden, sanitized)
		}
	}
	if !strings.Contains(sanitized, "Bearer <redacted>") {
		t.Fatalf("expected Bearer token redaction marker, got %q", sanitized)
	}

	// Chinese error longer than 240 runes must truncate cleanly without invalid UTF-8 bytes.
	longCN := strings.Repeat("媒体库分页超限错误提示信息", 30) // 360 runes > 240
	got := sanitizeDedupeScanError(errors.New(longCN))
	if !utf8.ValidString(got) {
		t.Fatalf("truncated Chinese error is invalid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("expected ellipsis suffix on truncated error, got %q", got)
	}
	if runeLen := utf8.RuneCountInString(got); runeLen != 243 {
		t.Fatalf("expected 240 runes + 3 ellipsis runes = 243, got %d (%q)", runeLen, got)
	}
}
