package library

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
