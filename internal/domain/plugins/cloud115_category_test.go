package plugins

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubCategoryCloud115 struct {
	mu           sync.Mutex
	folders      map[string][]Cloud115Folder
	searchResult map[string]string
	created      []string
	createCalls  atomic.Int32
	listCalls    atomic.Int32
	createDelay  time.Duration
	lastTransfer string
	lastOffline  string
}

func (s *stubCategoryCloud115) Configured() bool { return true }
func (s *stubCategoryCloud115) ListFolders(_ context.Context, parentCID string) ([]Cloud115Folder, error) {
	s.listCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Cloud115Folder, len(s.folders[parentCID]))
	copy(out, s.folders[parentCID])
	return out, nil
}
func (s *stubCategoryCloud115) SearchFolder(_ context.Context, name, parentCID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.searchResult[parentCID+"|"+name], nil
}
func (s *stubCategoryCloud115) CreateFolder(_ context.Context, name, parentCID string) (string, error) {
	if s.createDelay > 0 {
		time.Sleep(s.createDelay)
	}
	s.createCalls.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	cid := "created-" + name
	s.created = append(s.created, parentCID+"/"+name)
	s.folders[parentCID] = append(s.folders[parentCID], Cloud115Folder{CID: cid, ParentCID: parentCID, Name: name})
	return cid, nil
}
func (s *stubCategoryCloud115) TransferShare(_ context.Context, _, _, targetCID string) (*Cloud115TransferResult, error) {
	s.mu.Lock()
	s.lastTransfer = targetCID
	s.mu.Unlock()
	return &Cloud115TransferResult{Success: true, SavePath: targetCID}, nil
}
func (s *stubCategoryCloud115) UploadFile(context.Context, string, string, int64) (*Cloud115TransferResult, error) {
	return &Cloud115TransferResult{Success: true}, nil
}
func (s *stubCategoryCloud115) CreateOfflineTask(_ context.Context, _, targetCID string) (map[string]any, error) {
	s.mu.Lock()
	s.lastOffline = targetCID
	s.mu.Unlock()
	return map[string]any{"ok": true, "target_cid": targetCID}, nil
}

func TestResolveCloud115CategoryCID_SingleflightAndSearchFallback(t *testing.T) {
	ctx := context.Background()
	stub := &stubCategoryCloud115{
		folders: map[string][]Cloud115Folder{
			"root-115": {
				{CID: "cid-movies", ParentCID: "root-115", Name: "电影"},
			},
		},
		searchResult: map[string]string{
			"root-truncated|剧集": "cid-searched-tv",
		},
		createDelay: 20 * time.Millisecond,
	}
	svc := NewService(WithCloud115Client(stub))

	// 1. Existing "电影" subfolder is resolved and cached.
	cid, leaf := svc.ResolveCloud115CategoryCID(ctx, "root-115", "movie")
	if cid != "cid-movies" || leaf != "电影" {
		t.Fatalf("expected cid-movies/电影, got %s/%s", cid, leaf)
	}
	cid2, _ := svc.ResolveCloud115CategoryCID(ctx, "root-115", "movie")
	if cid2 != "cid-movies" || stub.listCalls.Load() != 1 {
		t.Fatalf("expected cached lookup (listCalls=1), got cid=%s listCalls=%d", cid2, stub.listCalls.Load())
	}

	// 2. Concurrent singleflight for missing "剧集" subfolder calls CreateFolder exactly ONCE.
	var wg sync.WaitGroup
	results := make([]string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			got, _ := svc.ResolveCloud115CategoryCID(ctx, "root-115", "tv")
			results[idx] = got
		}(i)
	}
	wg.Wait()
	if stub.createCalls.Load() != 1 {
		t.Fatalf("expected singleflight CreateFolder called once, got %d", stub.createCalls.Load())
	}
	for i, r := range results {
		if r != "created-剧集" {
			t.Fatalf("goroutine %d got unexpected cid %q", i, r)
		}
	}

	// 3. When ListFolders is truncated (>=115 entries), SearchFolder finds existing folder without creating duplicate.
	searchedCID, searchedLeaf := svc.ResolveCloud115CategoryCID(ctx, "root-truncated", "tv")
	if searchedCID != "cid-searched-tv" || searchedLeaf != "剧集" {
		t.Fatalf("expected SearchFolder fallback cid-searched-tv/剧集, got %s/%s", searchedCID, searchedLeaf)
	}
	if stub.createCalls.Load() != 1 {
		t.Fatalf("SearchFolder hit must not trigger CreateFolder, got %d", stub.createCalls.Load())
	}

	// 4. Unknown mediaType falls back to baseCID untouched.
	base, emptyLeaf := svc.ResolveCloud115CategoryCID(ctx, "root-115", "")
	if base != "root-115" || emptyLeaf != "" {
		t.Fatalf("expected base fallback, got %s/%s", base, emptyLeaf)
	}
}

func TestCloud115DirectLeafCategoryCID_SkipsNestedSubfolderAndPreservesFallback(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	stub := &stubCategoryCloud115{
		folders: map[string][]Cloud115Folder{
			"legacy-parent": {
				{CID: "legacy-movies", ParentCID: "legacy-parent", Name: "电影"},
				{CID: "legacy-tv", ParentCID: "legacy-parent", Name: "剧集"},
			},
			"leaf-movie-cid":   {},
			"leaf-tv-cid":      {},
			"leaf-off-tv-cid":  {},
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithCloud115Client(stub),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	dry := false

	// 1. Direct leaf movie_target_cid: MUST NOT look up or create a nested "电影" subfolder under leaf-movie-cid.
	if _, err := svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":                  false,
		"target_cid":               "legacy-parent",
		"movie_target_cid":         "leaf-movie-cid",
		"tv_target_cid":            "leaf-tv-cid",
		"offline_tv_target_cid":    "leaf-off-tv-cid",
	}, "test"); err != nil {
		t.Fatal(err)
	}

	if _, err := svc.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:  "https://115cdn.com/s/sw123?password=abcd",
		MediaType: "movie",
		Title:     "Dune",
		Year:      "2024",
		TMDBID:    693134,
		DryRun:    &dry,
	}); err != nil {
		t.Fatalf("TransferCloud115Link movie direct leaf: %v", err)
	}
	for _, createdPath := range stub.created {
		if createdPath == "leaf-movie-cid/电影" {
			t.Fatalf("must NOT create nested 电影 subfolder under direct leaf CID; created=%v", stub.created)
		}
	}
	if stub.lastTransfer != "created-Dune (2024) {tmdbid=693134}" {
		t.Fatalf("expected transfer directly into TMDB anchor under leaf-movie-cid, got %q (created=%v)", stub.lastTransfer, stub.created)
	}

	// 2. Offline direct leaf offline_tv_target_cid with episode mediaType: skips ResolveCloud115CategoryCID.
	stub.created = nil
	if _, err := svc.TransferCloud115Offline(ctx, Cloud115OfflineRequest{
		URL:       "ed2k://|file|Ep01.mkv|1024|AABBCC|/",
		MediaType: "episode",
		Title:     "Severance",
		Year:      "2022",
		TMDBID:    95396,
		DryRun:    &dry,
	}); err != nil {
		t.Fatalf("TransferCloud115Offline tv direct leaf: %v", err)
	}
	for _, createdPath := range stub.created {
		if createdPath == "leaf-off-tv-cid/剧集" {
			t.Fatalf("must NOT create nested 剧集 subfolder under direct offline leaf CID; created=%v", stub.created)
		}
	}
	if stub.lastOffline != "created-Severance (2022) {tmdbid=95396}" {
		t.Fatalf("expected offline task directly into TMDB anchor under leaf-off-tv-cid, got %q (created=%v)", stub.lastOffline, stub.created)
	}

	// 3. Clearing direct leaf CIDs falls back 100% to legacy parent target_cid + ResolveCloud115CategoryCID.
	if _, err := svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"movie_target_cid":         "",
		"tv_target_cid":            "",
		"offline_movie_target_cid": "",
		"offline_tv_target_cid":    "",
	}, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TransferCloud115Link(ctx, Cloud115TransferRequest{
		ShareURL:  "https://115cdn.com/s/sw456?password=efgh",
		MediaType: "movie",
		DryRun:    &dry,
	}); err != nil {
		t.Fatalf("TransferCloud115Link legacy fallback: %v", err)
	}
	if stub.lastTransfer != "legacy-movies" {
		t.Fatalf("expected legacy parent category resolution to legacy-movies, got %q", stub.lastTransfer)
	}
}
