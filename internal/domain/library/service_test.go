package library

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
)

var nanoTimestampRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{9}Z$`)

// ---------------- Fakes ----------------

type fakeEmby struct {
	configured bool
	libraries  []EmbyLibrary
	items      []EmbyMediaItem
	refreshed  []string
	mu         sync.Mutex
}

func (f *fakeEmby) Configured() bool              { return f.configured }
func (f *fakeEmby) Ping(_ context.Context) error  { return nil }
func (f *fakeEmby) GetVirtualFolders(_ context.Context) ([]EmbyLibrary, error) {
	return f.libraries, nil
}
func (f *fakeEmby) ListItems(_ context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	typeSet := make(map[string]bool, len(q.IncludeTypes))
	for _, t := range q.IncludeTypes {
		typeSet[t] = true
	}
	var out []EmbyMediaItem
	for _, it := range f.items {
		if len(typeSet) > 0 && !typeSet[it.Type] {
			continue
		}
		if q.SeriesID != "" && it.SeriesID != q.SeriesID {
			continue
		}
		if q.ParentID != "" && it.LibraryID != q.ParentID {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}
func (f *fakeEmby) GetItemDetail(_ context.Context, itemID string) (*EmbyMediaItem, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, it := range f.items {
		if it.ID == itemID {
			cp := it
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}
func (f *fakeEmby) RefreshItem(_ context.Context, itemID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshed = append(f.refreshed, itemID)
	return nil
}

type fakeTMDB struct {
	configured bool
	series     map[int]TMDBSeries
	episodes   map[int]map[int][]TMDBEpisode
}

func (f *fakeTMDB) Configured() bool { return f.configured }
func (f *fakeTMDB) GetSeriesDetail(_ context.Context, tmdbID int) (*TMDBSeries, error) {
	s, ok := f.series[tmdbID]
	if !ok {
		return nil, ErrNotFound
	}
	return &s, nil
}
func (f *fakeTMDB) GetSeasonEpisodes(_ context.Context, tmdbID int, season int) ([]TMDBEpisode, error) {
	sm, ok := f.episodes[tmdbID]
	if !ok {
		return nil, nil
	}
	return sm[season], nil
}

type fakeCMS struct {
	configured bool
	err        error
	mu         sync.Mutex
	calls      []STRMRebuildRequest
	events     *[]string
}

func (f *fakeCMS) Configured() bool { return f.configured }
func (f *fakeCMS) RebuildSTRM(_ context.Context, req STRMRebuildRequest) (*STRMRebuildResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	if f.events != nil {
		*f.events = append(*f.events, "cms.RebuildSTRM")
	}
	if f.err != nil {
		return nil, f.err
	}
	return &STRMRebuildResult{Success: true, TaskID: "cms-1", Rebuilt: 1}, nil
}

type fake115 struct {
	configured bool
	folders    map[string][]Cloud115Folder
	files      []Cloud115File
	deleteErr  error
	moveErr    error
	uploadErr  error

	mu          sync.Mutex
	slots       int
	moved       []string
	deleted     []string
	uploaded    []Cloud115UploadRequest
	events      *[]string
}

func (f *fake115) Configured() bool { return f.configured }
func (f *fake115) AcquireBatchSlot(_ context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slots++
	if f.events != nil {
		*f.events = append(*f.events, "cloud115.AcquireBatchSlot")
	}
	return nil
}
func (f *fake115) ListFolders(_ context.Context, parentCID string) ([]Cloud115Folder, error) {
	return f.folders[parentCID], nil
}
func (f *fake115) MoveFile(_ context.Context, fileID, targetCID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events != nil {
		*f.events = append(*f.events, "cloud115.MoveFile:"+fileID+"->"+targetCID)
	}
	if f.moveErr != nil {
		return f.moveErr
	}
	f.moved = append(f.moved, fileID+"->"+targetCID)
	return nil
}
func (f *fake115) DeleteFile(_ context.Context, fileID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events != nil {
		*f.events = append(*f.events, "cloud115.DeleteFile:"+fileID)
	}
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, fileID)
	return nil
}
func (f *fake115) UploadFile(_ context.Context, req Cloud115UploadRequest) (*Cloud115UploadResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events != nil {
		*f.events = append(*f.events, "cloud115.UploadFile:"+req.LocalPath)
	}
	if f.uploadErr != nil {
		return nil, f.uploadErr
	}
	f.uploaded = append(f.uploaded, req)
	return &Cloud115UploadResult{FileID: "115-new-1", TargetCID: req.TargetCID, FileName: req.FileName}, nil
}
func (f *fake115) SearchFiles(_ context.Context, _ string, _ string) ([]Cloud115File, error) {
	return f.files, nil
}

type fakeLocalFiles struct {
	mu      sync.Mutex
	existing map[string]bool
	removed []string
	events  *[]string
}

func (f *fakeLocalFiles) FileExists(_ context.Context, path string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.existing[path], nil
}

func (f *fakeLocalFiles) RemoveFile(_ context.Context, path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.events != nil {
		*f.events = append(*f.events, "local.RemoveFile:"+path)
	}
	f.removed = append(f.removed, path)
	delete(f.existing, path)
	return nil
}

// ---------------- Helpers ----------------

func openTestDB(t *testing.T) *db.Manager {
	t.Helper()
	mgr, err := db.Open(context.Background(), db.Options{
		DataDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func doJSONReq(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// ---------------- Tests ----------------

func TestEnsureSchema_IdempotentAndLegacyCompatible(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// Seed legacy v1 schemas lacking newer columns.
	legacyDDL := `
		CREATE TABLE gap_records (id INTEGER PRIMARY KEY AUTOINCREMENT, series_id TEXT, series_name TEXT, season_number INTEGER, episode_number INTEGER, status INTEGER DEFAULT 0, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, UNIQUE(series_id, season_number, episode_number));
		CREATE TABLE gap_transfer_marks (resource_key TEXT PRIMARY KEY, resource_title TEXT DEFAULT '', series_name TEXT DEFAULT '', season_number INTEGER DEFAULT 0, episode_numbers_json TEXT DEFAULT '[]', status TEXT DEFAULT '', response_json TEXT DEFAULT '{}', updated_at DATETIME DEFAULT CURRENT_TIMESTAMP);
		CREATE TABLE dedupe_results (id INTEGER PRIMARY KEY AUTOINCREMENT, group_key TEXT, tmdb_id TEXT, media_type TEXT, title TEXT, season_num INTEGER, episode_num INTEGER, item_id TEXT, file_name TEXT, file_path TEXT, resolution TEXT, bitrate INTEGER, size_bytes REAL, video_codec TEXT, audio_codec TEXT, has_hdr INTEGER, has_dovi INTEGER, has_chi_sub INTEGER, has_ass_sub INTEGER, score INTEGER, is_recommended_del INTEGER DEFAULT 0, is_exempt INTEGER DEFAULT 0, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, library_name TEXT DEFAULT '');
	`
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, legacyDDL); err != nil {
		t.Fatalf("seed legacy DDL: %v", err)
	}

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("first EnsureSchema failed: %v", err)
	}
	// Idempotent second call.
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema failed: %v", err)
	}

	// Verify added columns exist.
	var colCount int
	err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM pragma_table_info('dedupe_results') WHERE name IN ('classification', 'action_hint', 'is_strm', 'dir_path')`).Scan(&colCount)
	if err != nil || colCount != 4 {
		t.Fatalf("expected 4 migrated columns on dedupe_results, got %d (err=%v)", colCount, err)
	}
}

func TestGaps_ScanSummaryListMarks115FoldersAndQuickImportPreview(t *testing.T) {
	mgr := openTestDB(t)
	fixedNow := time.Date(2026, 12, 15, 8, 30, 0, 123456789, time.UTC)

	emby := &fakeEmby{
		configured: true,
		items: []EmbyMediaItem{
			{
				ID:          "ser-1",
				Name:        "Severance",
				Type:        "Series",
				LibraryID:   "lib-tv",
				LibraryName: "TV Shows",
				ProviderIDs: map[string]string{"Tmdb": "95396"},
			},
			{ID: "ep-1", SeriesID: "ser-1", Type: "Episode", ParentIndexNumber: 1, IndexNumber: 1},
			{ID: "ep-2", SeriesID: "ser-1", Type: "Episode", ParentIndexNumber: 1, IndexNumber: 3},
		},
	}
	tmdb := &fakeTMDB{
		configured: true,
		series: map[int]TMDBSeries{
			95396: {
				ID:   95396,
				Name: "Severance",
				Seasons: []TMDBSeasonSummary{
					{SeasonNumber: 0, EpisodeCount: 2}, // Specials ignored by default
					{SeasonNumber: 1, EpisodeCount: 4},
				},
			},
		},
		episodes: map[int]map[int][]TMDBEpisode{
			95396: {
				0: {
					{SeasonNumber: 0, EpisodeNumber: 1, Name: "Special", AirDate: "2022-01-01"},
				},
				1: {
					{SeasonNumber: 1, EpisodeNumber: 1, Name: "Good News About Hell", AirDate: "2022-02-18"},
					{SeasonNumber: 1, EpisodeNumber: 2, Name: "Half Loop", AirDate: "2022-02-18"},
					{SeasonNumber: 1, EpisodeNumber: 3, Name: "In Perpetuity", AirDate: "2022-02-25"},
					{SeasonNumber: 1, EpisodeNumber: 4, Name: "The You You Are", AirDate: "2022-03-04"},
					{SeasonNumber: 1, EpisodeNumber: 5, Name: "Future Episode", AirDate: "2027-01-01"}, // Unaired skipped
				},
			},
		},
	}
	c115 := &fake115{
		configured: true,
		folders: map[string][]Cloud115Folder{
			"0": {{CID: "100", ParentCID: "0", Name: "TV"}},
		},
		files: []Cloud115File{
			{FileID: "f-2", Name: "Severance.S01E02.2160p.mkv"},
			{FileID: "f-3", Name: "Severance.S01E03.2160p.mkv"},
			{FileID: "f-x", Name: "readme.txt"},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
		WithTMDBClient(tmdb),
		WithCloud115Client(c115),
		WithClock(func() time.Time { return fixedNow }),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	// 1. Scan gaps
	scanRR := doJSONReq(t, router, http.MethodPost, "/api/gaps/scan", nil)
	if scanRR.Code != http.StatusOK {
		t.Fatalf("POST /api/gaps/scan status=%d body=%s", scanRR.Code, scanRR.Body.String())
	}
	var scanRes GapScanResult
	_ = json.Unmarshal(scanRR.Body.Bytes(), &scanRes)
	if scanRes.TotalMissing != 2 || scanRes.GapSeries != 1 {
		t.Fatalf("expected 2 missing episodes (E02, E04) across 1 series, got %+v", scanRes)
	}
	if !nanoTimestampRe.MatchString(scanRes.Meta.StartedAt) {
		t.Fatalf("expected 9-digit nanosecond UTC timestamp, got %q", scanRes.Meta.StartedAt)
	}

	// 2. Scan meta & summary & list
	metaRR := doJSONReq(t, router, http.MethodGet, "/api/gaps/scan/meta", nil)
	if metaRR.Code != http.StatusOK {
		t.Fatalf("GET /api/gaps/scan/meta status=%d", metaRR.Code)
	}
	sumRR := doJSONReq(t, router, http.MethodGet, "/api/gaps/summary", nil)
	if sumRR.Code != http.StatusOK {
		t.Fatalf("GET /api/gaps/summary status=%d", sumRR.Code)
	}
	var sum GapSummary
	_ = json.Unmarshal(sumRR.Body.Bytes(), &sum)
	if sum.TotalMissing != 2 || sum.OpenMissing != 2 {
		t.Fatalf("unexpected gap summary: %+v", sum)
	}

	listRR := doJSONReq(t, router, http.MethodGet, "/api/gaps/list?series_id=ser-1&season=1", nil)
	if listRR.Code != http.StatusOK {
		t.Fatalf("GET /api/gaps/list status=%d", listRR.Code)
	}
	var listRes GapListResponse
	_ = json.Unmarshal(listRR.Body.Bytes(), &listRes)
	if listRes.Total != 2 || listRes.Items[0].EpisodeNumber != 2 || listRes.Items[1].EpisodeNumber != 4 {
		t.Fatalf("unexpected gap list: %+v", listRes)
	}
	if !nanoTimestampRe.MatchString(listRes.Items[0].CreatedAt) {
		t.Fatalf("expected nanosecond UTC timestamp in gap_records, got %q", listRes.Items[0].CreatedAt)
	}

	// 3. Transfer marks CRUD
	markRR := doJSONReq(t, router, http.MethodPost, "/api/gaps/transfer-marks", CreateTransferMarkRequest{
		ResourceKey:    "rk-sev-s01",
		ResourceTitle:  "Severance S01 Pack",
		SeriesID:       "ser-1",
		SeriesName:     "Severance",
		SeasonNumber:   1,
		EpisodeNumbers: []int{2, 4},
		Status:         "queued",
	})
	if markRR.Code != http.StatusOK {
		t.Fatalf("POST /api/gaps/transfer-marks status=%d body=%s", markRR.Code, markRR.Body.String())
	}
	marksRR := doJSONReq(t, router, http.MethodGet, "/api/gaps/transfer-marks", nil)
	if marksRR.Code != http.StatusOK || !bytes.Contains(marksRR.Body.Bytes(), []byte("rk-sev-s01")) {
		t.Fatalf("GET /api/gaps/transfer-marks failed: %d %s", marksRR.Code, marksRR.Body.String())
	}
	delRR := doJSONReq(t, router, http.MethodDelete, "/api/gaps/transfer-marks/rk-sev-s01", nil)
	if delRR.Code != http.StatusOK {
		t.Fatalf("DELETE /api/gaps/transfer-marks failed: %d %s", delRR.Code, delRR.Body.String())
	}
	delAgainRR := doJSONReq(t, router, http.MethodDelete, "/api/gaps/transfer-marks/rk-sev-s01", nil)
	if delAgainRR.Code != http.StatusNotFound {
		t.Fatalf("expected 404 deleting absent mark, got %d", delAgainRR.Code)
	}

	// 4. 115 folders
	foldersRR := doJSONReq(t, router, http.MethodGet, "/api/gaps/115/folders?cid=0", nil)
	if foldersRR.Code != http.StatusOK || !bytes.Contains(foldersRR.Body.Bytes(), []byte("TV")) {
		t.Fatalf("GET /api/gaps/115/folders failed: %d %s", foldersRR.Code, foldersRR.Body.String())
	}

	// 5. Quick import preview (DryRun=true)
	prevRR := doJSONReq(t, router, http.MethodPost, "/api/gaps/quick-import/preview", QuickImportPreviewRequest{
		SeriesID:     "ser-1",
		SeriesName:   "Severance",
		TMDBID:       95396,
		SeasonNumber: 1,
		FolderCID:    "100",
		TargetCID:    "200",
	})
	if prevRR.Code != http.StatusOK {
		t.Fatalf("POST /api/gaps/quick-import/preview status=%d body=%s", prevRR.Code, prevRR.Body.String())
	}
	var prevRes QuickImportPreviewResult
	_ = json.Unmarshal(prevRR.Body.Bytes(), &prevRes)
	if !prevRes.DryRun || !prevRes.RequiresSTRMRebuild || len(prevRes.Matched) != 2 {
		t.Fatalf("unexpected quick import preview: %+v", prevRes)
	}
	if prevRes.Matched[0].Action != "import_missing" || prevRes.Matched[1].Action != "skip_existing" {
		t.Fatalf("expected E02=import_missing and E03=skip_existing, got %+v", prevRes.Matched)
	}
}

func TestDedupe_ClassificationsAndIronRuleSafetyGates(t *testing.T) {
	mgr := openTestDB(t)
	var events []string
	c115 := &fake115{
		configured: true,
		events:     &events,
		files: []Cloud115File{
			{FileID: "115-inter-2160", CID: "cid-inter-primary", Name: "Interstellar.2160p.mkv"},
			{FileID: "115-inter-1080", CID: "cid-inter-arch", Name: "Interstellar.1080p.mkv"},
			{FileID: "115-matrix-2160", CID: "cid-matrix", Name: "Matrix.2160p.mkv"},
			{FileID: "115-ep-2160", CID: "cid-ep", Name: "Show.S01E01.2160p.strm.mkv"},
			{FileID: "115-ep-1080", CID: "cid-ep", Name: "Show.S01E01.1080p.mkv"},
		},
	}
	cms := &fakeCMS{configured: true, events: &events}
	localFiles := &fakeLocalFiles{
		existing: map[string]bool{
			"/local/movies/Matrix.1080p.mkv": true,
			"/local/movies/Dune.2160p.mkv":   true,
		},
		events: &events,
	}

	emby := &fakeEmby{
		configured: true,
		items: []EmbyMediaItem{
			// Group 1: Same-dir dual version movie (two .strm versions in same dir)
			{
				ID:          "m-same-1",
				Name:        "Inception",
				Type:        "Movie",
				LibraryName: "Movies",
				Path:        "/strm/Movies/Inception (2010)/Inception.2160p.HEVC.strm",
				ProviderIDs: map[string]string{"Tmdb": "27205"},
				MediaSources: []EmbyMediaSource{{
					Path: "/strm/Movies/Inception (2010)/Inception.2160p.HEVC.strm",
					Streams: []EmbyMediaStream{
						{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "HDR"},
					},
				}},
			},
			{
				ID:          "m-same-2",
				Name:        "Inception",
				Type:        "Movie",
				LibraryName: "Movies",
				Path:        "/strm/Movies/Inception (2010)/Inception.1080p.H264.strm",
				ProviderIDs: map[string]string{"Tmdb": "27205"},
				MediaSources: []EmbyMediaSource{{
					Path: "/strm/Movies/Inception (2010)/Inception.1080p.H264.strm",
					Streams: []EmbyMediaStream{
						{Type: "Video", Codec: "h264", Width: 1920, Height: 1080},
					},
				}},
			},
			// Group 2: Cross-directory movie duplicate (two .strm in different folders -> cross_dir_duplicate)
			{
				ID:          "m-cross-1",
				Name:        "Interstellar",
				Type:        "Movie",
				LibraryName: "Movies",
				Path:        "/strm/Movies/Interstellar (2014)/Interstellar.2160p.strm",
				ProviderIDs: map[string]string{"Tmdb": "157336"},
			},
			{
				ID:          "m-cross-2",
				Name:        "Interstellar",
				Type:        "Movie",
				LibraryName: "Movies 2",
				Path:        "/strm/Archive/Interstellar/Interstellar.1080p.strm",
				ProviderIDs: map[string]string{"Tmdb": "157336"},
			},
			// Group 3: Local 1080p mkv + 115 4K .strm -> local is cleanable_local
			{
				ID:          "m-mix-1",
				Name:        "The Matrix",
				Type:        "Movie",
				LibraryName: "Local",
				Path:        "/local/movies/Matrix.1080p.mkv",
				ProviderIDs: map[string]string{"Tmdb": "603"},
			},
			{
				ID:          "m-mix-2",
				Name:        "The Matrix",
				Type:        "Movie",
				LibraryName: "115",
				Path:        "/strm/Movies/Matrix/Matrix.2160p.strm",
				ProviderIDs: map[string]string{"Tmdb": "603"},
			},
			// Group 4: Local 4K mkv + 115 1080p .strm -> 115 lacks 4K -> local MUST be need_batch_upload_115
			{
				ID:          "m-up-1",
				Name:        "Dune",
				Type:        "Movie",
				LibraryName: "Local",
				Path:        "/local/movies/Dune.2160p.mkv",
				ProviderIDs: map[string]string{"Tmdb": "438631"},
			},
			{
				ID:          "m-up-2",
				Name:        "Dune",
				Type:        "Movie",
				LibraryName: "115",
				Path:        "/strm/Movies/Dune/Dune.1080p.strm",
				ProviderIDs: map[string]string{"Tmdb": "438631"},
			},
			// Group 5: Episode .strm duplicate -> lower .strm gets delete_115_and_rebuild_strm
			{
				ID:                "ep-dup-1",
				Name:              "Show S01E01 2160p",
				SeriesName:        "TestShow",
				Type:              "Episode",
				ParentIndexNumber: 1,
				IndexNumber:       1,
				LibraryName:       "115 TV",
				Path:              "/strm/TV/TestShow/Show.S01E01.2160p.strm",
				ProviderIDs:       map[string]string{"Tmdb": "88001"},
			},
			{
				ID:                "ep-dup-2",
				Name:              "Show S01E01 1080p",
				SeriesName:        "TestShow",
				Type:              "Episode",
				ParentIndexNumber: 1,
				IndexNumber:       1,
				LibraryName:       "115 TV",
				Path:              "/strm/TV/TestShow/Show.S01E01.1080p.strm",
				ProviderIDs:       map[string]string{"Tmdb": "88001"},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
		WithCloud115Client(c115),
		WithCMSClient(cms),
		WithLocalFileOps(localFiles),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	// 1. Scan dedupe
	scanRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/scan", nil)
	if scanRR.Code != http.StatusOK {
		t.Fatalf("POST /api/dedupe/scan status=%d body=%s", scanRR.Code, scanRR.Body.String())
	}
	var scanRes DedupeScanResult
	_ = json.Unmarshal(scanRR.Body.Bytes(), &scanRes)
	if scanRes.DuplicateGroups != 5 {
		t.Fatalf("expected 5 duplicate groups, got %d (%+v)", scanRes.DuplicateGroups, scanRes)
	}
	if scanRes.SameDirDualCount != 1 || scanRes.CrossDirDupCount != 1 {
		t.Fatalf("expected 1 same_dir and 1 cross_dir, got same=%d cross=%d", scanRes.SameDirDualCount, scanRes.CrossDirDupCount)
	}
	if scanRes.CleanableLocalCount != 1 || scanRes.NeedUpload115Count != 1 {
		t.Fatalf("expected 1 cleanable_local and 1 need_batch_upload_115, got clean=%d upload=%d", scanRes.CleanableLocalCount, scanRes.NeedUpload115Count)
	}

	// Verify GET /api/dedupe/results
	resRR := doJSONReq(t, router, http.MethodGet, "/api/dedupe/results?classification=cross_dir_duplicate", nil)
	if resRR.Code != http.StatusOK {
		t.Fatalf("GET /api/dedupe/results status=%d", resRR.Code)
	}
	var resBody DedupeResultsResponse
	_ = json.Unmarshal(resRR.Body.Bytes(), &resBody)
	if resBody.Total != 1 || resBody.Groups[0].GroupKey != "movie:tmdb:157336" {
		t.Fatalf("unexpected cross_dir results: %+v", resBody)
	}

	// 2. Iron Rule Gate: Direct local deletion of .strm MUST be forbidden!
	strmDelRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		Confirm: true,
		DryRun:  boolPtr(false),
		Actions: []DedupePlanAction{{
			ActionID:   "bad-1",
			GroupKey:   "movie:tmdb:27205",
			ItemID:     "m-same-2",
			FilePath:   "/strm/Movies/Inception (2010)/Inception.1080p.H264.strm",
			IsSTRM:     true,
			ActionType: DedupeActionDeleteLocalOnly,
		}},
	})
	if strmDelRR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for direct .strm local delete, got %d body=%s", strmDelRR.Code, strmDelRR.Body.String())
	}

	// 3. Iron Rule Gate: Cross-dir movie merge MUST be forbidden!
	crossMergeRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		Confirm: true,
		DryRun:  boolPtr(false),
		Actions: []DedupePlanAction{{
			ActionID:       "bad-2",
			GroupKey:       "movie:tmdb:157336",
			ItemID:         "m-cross-2",
			FilePath:       "/strm/Archive/Interstellar/Interstellar.1080p.strm",
			IsSTRM:         true,
			Classification: DedupeClassCrossDirDuplicate,
			ActionType:     DedupeActionMergeSameDir,
		}},
	})
	if crossMergeRR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for cross-dir movie merge, got %d body=%s", crossMergeRR.Code, crossMergeRR.Body.String())
	}

	// 4. Iron Rule Gate: Bare deleting unique local 4K source (Dune) MUST be forbidden!
	uniqueLocalDelRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		Confirm: true,
		DryRun:  boolPtr(false),
		Actions: []DedupePlanAction{{
			ActionID:       "bad-3",
			GroupKey:       "movie:tmdb:438631",
			ItemID:         "m-up-1",
			FilePath:       "/local/movies/Dune.2160p.mkv",
			IsSTRM:         false,
			Classification: DedupeClassLocalOnlyNo115,
			ActionType:     DedupeActionDeleteLocalOnly,
		}},
	})
	if uniqueLocalDelRR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for bare deleting unique local source, got %d body=%s", uniqueLocalDelRR.Code, uniqueLocalDelRR.Body.String())
	}

	// 5. DryRun default protection: omitting dry_run previews without calling 115/CMS/local
	planRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/plan", DedupePlanRequest{
		GroupKeys:    []string{"movie:tmdb:603"},
		Target115CID: "cid-movies",
	})
	if planRR.Code != http.StatusOK {
		t.Fatalf("POST /api/dedupe/plan status=%d body=%s", planRR.Code, planRR.Body.String())
	}
	var planWrap struct {
		Plan DedupePlan `json:"plan"`
	}
	_ = json.Unmarshal(planRR.Body.Bytes(), &planWrap)
	if !planWrap.Plan.DryRun {
		t.Fatalf("expected dedupe plan DryRun=true by default")
	}

	// DryRun omitted -> defaults to DryRun=true -> 0 writes
	previewExecRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		PlanID: planWrap.Plan.ID,
	})
	if previewExecRR.Code != http.StatusOK {
		t.Fatalf("preview execute failed: %d %s", previewExecRR.Code, previewExecRR.Body.String())
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 side effects on default DryRun preview, got %v", events)
	}

	// DryRun=false WITHOUT Confirm=true -> rejected 400
	noConfirmRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		PlanID:  planWrap.Plan.ID,
		DryRun:  boolPtr(false),
		Confirm: false,
	})
	if noConfirmRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when confirm=false, got %d", noConfirmRR.Code)
	}

	// 6. Execute 115 delete+rebuild STRM via persisted DedupePlan and verify strict ordering: DeleteFile -> RebuildSTRM (no duplicate AcquireBatchSlot)
	epPlanRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/plan", DedupePlanRequest{
		GroupKeys: []string{"episode:tmdb:88001:S01E01"},
	})
	if epPlanRR.Code != http.StatusOK {
		t.Fatalf("POST /api/dedupe/plan for episode status=%d body=%s", epPlanRR.Code, epPlanRR.Body.String())
	}
	var epPlanWrap struct {
		Plan DedupePlan `json:"plan"`
	}
	_ = json.Unmarshal(epPlanRR.Body.Bytes(), &epPlanWrap)
	if len(epPlanWrap.Plan.Actions) != 1 || epPlanWrap.Plan.Actions[0].Cloud115FileID != "115-ep-1080" {
		t.Fatalf("expected episode plan with real Cloud115FileID 115-ep-1080, got %+v", epPlanWrap.Plan.Actions)
	}

	events = nil
	exec115RR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		PlanID:  epPlanWrap.Plan.ID,
		DryRun:  boolPtr(false),
		Confirm: true,
	})
	if exec115RR.Code != http.StatusOK {
		t.Fatalf("execute 115 delete+rebuild failed: %d %s", exec115RR.Code, exec115RR.Body.String())
	}
	wantEvents := []string{
		"cloud115.DeleteFile:115-ep-1080",
		"cms.RebuildSTRM",
	}
	if len(events) != len(wantEvents) {
		t.Fatalf("expected events %v, got %v", wantEvents, events)
	}
	for i := range wantEvents {
		if events[i] != wantEvents[i] {
			t.Fatalf("event[%d] mismatch: want %q got %q", i, wantEvents[i], events[i])
		}
	}

	// 7. Execute cross-dir 115 move+rebuild, batch upload 115+rebuild, and clean_local_with_115 via persisted plan
	multiPlanRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/plan", DedupePlanRequest{
		GroupKeys:    []string{"movie:tmdb:157336", "movie:tmdb:438631", "movie:tmdb:603"},
		Target115CID: "cid-inter-primary",
	})
	if multiPlanRR.Code != http.StatusOK {
		t.Fatalf("POST /api/dedupe/plan multi status=%d body=%s", multiPlanRR.Code, multiPlanRR.Body.String())
	}
	var multiPlanWrap struct {
		Plan DedupePlan `json:"plan"`
	}
	_ = json.Unmarshal(multiPlanRR.Body.Bytes(), &multiPlanWrap)

	// Filter only the 3 expected actions (cross-dir move, batch upload, clean_local_with_115) as verified subset
	var subset []DedupePlanAction
	for _, a := range multiPlanWrap.Plan.Actions {
		if a.ItemID == "m-cross-2" || a.ItemID == "m-up-1" || a.ItemID == "m-mix-1" {
			subset = append(subset, a)
		}
	}
	if len(subset) != 3 {
		t.Fatalf("expected 3 subset actions in multi plan, got %+v", multiPlanWrap.Plan.Actions)
	}

	events = nil
	execMultiRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		PlanID:  multiPlanWrap.Plan.ID,
		DryRun:  boolPtr(false),
		Confirm: true,
		Actions: subset,
	})
	if execMultiRR.Code != http.StatusOK {
		t.Fatalf("multi execute failed: %d %s", execMultiRR.Code, execMultiRR.Body.String())
	}
	wantMulti := []string{
		"cloud115.MoveFile:115-inter-1080->cid-inter-primary",
		"cms.RebuildSTRM",
		"cloud115.UploadFile:/local/movies/Dune.2160p.mkv",
		"cms.RebuildSTRM",
		"local.RemoveFile:/local/movies/Matrix.1080p.mkv",
	}
	if len(events) != len(wantMulti) {
		t.Fatalf("expected multi events %v, got %v", wantMulti, events)
	}
	for i := range wantMulti {
		if events[i] != wantMulti[i] {
			t.Fatalf("multi event[%d] mismatch: want %q got %q", i, wantMulti[i], events[i])
		}
	}

	// 8. Reject clean_local_with_115 if group has no 115 copy
	no115CleanRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: true,
		Actions: []DedupePlanAction{{
			ActionID:   "bad-clean",
			GroupKey:   "movie:tmdb:999999",
			ItemID:     "m-orphan",
			FilePath:   "/local/movies/Orphan.mkv",
			ActionType: DedupeActionCleanLocalWith115,
		}},
	})
	if no115CleanRR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for clean_local_with_115 without 115 copy, got %d", no115CleanRR.Code)
	}
}

func TestRefiner_StateMachineDryRunAnd115Gate(t *testing.T) {
	// Unit test state machine transitions
	if !CanTransitionPlanStatus(PlanStatusPending, PlanStatusExecuting) {
		t.Fatal("pending -> executing should be valid")
	}
	if !CanTransitionPlanStatus(PlanStatusFailed, PlanStatusExecuting) {
		t.Fatal("failed -> executing retry should be valid")
	}
	if CanTransitionPlanStatus(PlanStatusCompleted, PlanStatusExecuting) {
		t.Fatal("completed -> executing must be invalid")
	}
	if CanTransitionPlanStatus(PlanStatusCancelled, PlanStatusPending) {
		t.Fatal("cancelled -> pending must be invalid")
	}

	mgr := openTestDB(t)
	var events []string
	c115 := &fake115{
		configured: true,
		events:     &events,
		files: []Cloud115File{
			{FileID: "115-inter-2160", CID: "cid-inter-primary", Name: "Interstellar.2160p.mkv"},
			{FileID: "115-inter-1080", CID: "cid-inter-arch", Name: "Interstellar.1080p.mkv"},
			{FileID: "115-matrix-2160", CID: "cid-matrix", Name: "Matrix.2160p.mkv"},
			{FileID: "115-ep-2160", CID: "cid-ep", Name: "Show.S01E01.2160p.strm.mkv"},
			{FileID: "115-ep-1080", CID: "cid-ep", Name: "Show.S01E01.1080p.mkv"},
		},
	}
	cms := &fakeCMS{configured: true, events: &events}
	emby := &fakeEmby{
		configured: true,
		items: []EmbyMediaItem{
			{
				ID:          "item-1",
				Name:        "Blade Runner 2049",
				Type:        "Movie",
				LibraryName: "115 Movies",
				Path:        "/strm/Movies/BR2049/BR2049.1080p.strm",
				ProviderIDs: map[string]string{"Tmdb": "335984"},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
		WithCloud115Client(c115),
		WithCMSClient(cms),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	// 1. Health & Config
	healthRR := doJSONReq(t, router, http.MethodGet, "/api/refiner/health", nil)
	if healthRR.Code != http.StatusOK {
		t.Fatalf("GET /api/refiner/health status=%d", healthRR.Code)
	}
	cfgSaveRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/config", RefinerConfig{
		TargetQuality:     "2160p",
		MinScoreThreshold: 120,
		DefaultDryRun:     true,
		BatchSize115:      5,
		Target115CID:      "cid-4k",
	})
	if cfgSaveRR.Code != http.StatusOK {
		t.Fatalf("POST /api/refiner/config status=%d body=%s", cfgSaveRR.Code, cfgSaveRR.Body.String())
	}
	cfgGetRR := doJSONReq(t, router, http.MethodGet, "/api/refiner/config", nil)
	if cfgGetRR.Code != http.StatusOK || !bytes.Contains(cfgGetRR.Body.Bytes(), []byte("cid-4k")) {
		t.Fatalf("GET /api/refiner/config failed: %d %s", cfgGetRR.Code, cfgGetRR.Body.String())
	}

	// 2. Refresh & List Items
	itemsRR := doJSONReq(t, router, http.MethodGet, "/api/refiner/items?refresh=true&upgrade_only=true", nil)
	if itemsRR.Code != http.StatusOK {
		t.Fatalf("GET /api/refiner/items status=%d body=%s", itemsRR.Code, itemsRR.Body.String())
	}
	var itemsRes RefinerItemsResponse
	_ = json.Unmarshal(itemsRR.Body.Bytes(), &itemsRes)
	if itemsRes.Total != 1 || !itemsRes.Items[0].IsSTRM || !itemsRes.Items[0].UpgradeCandidate {
		t.Fatalf("unexpected refiner items: %+v", itemsRes)
	}

	// 3. Create Plan
	planRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans", CreateRefinerPlanRequest{
		ItemID:         "item-1",
		Cloud115FileID: "115-old-1080",
		Cloud115CID:    "cid-4k",
		Candidate: &RefinerCandidate{
			Title:          "Blade Runner 2049 2160p DoVi",
			Source:         "cloud115",
			Quality:        "2160p",
			Cloud115FileID: "115-cand-2160",
			TargetCID:      "cid-4k",
		},
	})
	if planRR.Code != http.StatusOK {
		t.Fatalf("POST /api/refiner/plans status=%d body=%s", planRR.Code, planRR.Body.String())
	}
	var planWrap struct {
		Plan RefinerPlan `json:"plan"`
	}
	_ = json.Unmarshal(planRR.Body.Bytes(), &planWrap)
	planID := planWrap.Plan.ID
	if planWrap.Plan.Status != PlanStatusPending {
		t.Fatalf("expected pending plan status, got %s", planWrap.Plan.Status)
	}

	// 4. DryRun preview default (no body) -> does not mutate 115 or complete plan
	dryRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans/"+planID+"/execute", nil)
	if dryRR.Code != http.StatusOK {
		t.Fatalf("dry-run execute status=%d body=%s", dryRR.Code, dryRR.Body.String())
	}
	if len(events) != 0 {
		t.Fatalf("expected 0 external calls during dry-run, got %v", events)
	}

	// 5. 115 .strm direct local delete attempt MUST be rejected
	skip115RR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans/"+planID+"/execute", RefinerExecuteRequest{
		DryRun:          boolPtr(false),
		Confirm:         true,
		DeleteLocalOnly: true,
	})
	if skip115RR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on DeleteLocalOnly for .strm plan, got %d", skip115RR.Code)
	}

	// 6. Execute with DryRun=false && Confirm=true
	events = nil
	execRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans/"+planID+"/execute", RefinerExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: true,
	})
	if execRR.Code != http.StatusOK {
		t.Fatalf("real execute status=%d body=%s", execRR.Code, execRR.Body.String())
	}
	var execRes RefinerExecuteResult
	_ = json.Unmarshal(execRR.Body.Bytes(), &execRes)
	if execRes.Plan.Status != PlanStatusCompleted || !execRes.STRMRebuilt {
		t.Fatalf("expected completed plan with STRMRebuilt=true, got %+v", execRes)
	}
	wantEvents := []string{
		"cloud115.MoveFile:115-cand-2160->cid-4k",
		"cloud115.DeleteFile:115-old-1080",
		"cms.RebuildSTRM",
	}
	if len(events) != len(wantEvents) {
		t.Fatalf("expected refiner events %v, got %v", wantEvents, events)
	}

	// 7. Re-executing completed plan MUST fail state machine check (409 Conflict)
	reExecRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans/"+planID+"/execute", RefinerExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: true,
	})
	if reExecRR.Code != http.StatusConflict {
		t.Fatalf("expected 409 re-executing completed plan, got %d body=%s", reExecRR.Code, reExecRR.Body.String())
	}

	// 8. List plans & history
	plansRR := doJSONReq(t, router, http.MethodGet, "/api/refiner/plans?status=completed", nil)
	if plansRR.Code != http.StatusOK || !bytes.Contains(plansRR.Body.Bytes(), []byte(planID)) {
		t.Fatalf("GET /api/refiner/plans failed: %d %s", plansRR.Code, plansRR.Body.String())
	}
	histRR := doJSONReq(t, router, http.MethodGet, "/api/refiner/history?plan_id="+planID, nil)
	if histRR.Code != http.StatusOK || !bytes.Contains(histRR.Body.Bytes(), []byte("plan_executed")) {
		t.Fatalf("GET /api/refiner/history failed: %d %s", histRR.Code, histRR.Body.String())
	}

	// 9. Failed -> Retry transition & unique local protection
	cms.err = errors.New("cms temporary error")
	plan2RR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans", CreateRefinerPlanRequest{
		ItemID:         "item-1",
		Cloud115FileID: "115-old-2",
		Cloud115CID:    "cid-4k",
		Candidate: &RefinerCandidate{
			Title:          "BR2049 Retry",
			Source:         "cloud115",
			Quality:        "2160p",
			Cloud115FileID: "115-cand-2",
			TargetCID:      "cid-4k",
		},
	})
	var plan2Wrap struct {
		Plan RefinerPlan `json:"plan"`
	}
	_ = json.Unmarshal(plan2RR.Body.Bytes(), &plan2Wrap)
	failExecRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans/"+plan2Wrap.Plan.ID+"/execute", RefinerExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: true,
	})
	if failExecRR.Code == http.StatusOK {
		t.Fatalf("expected failure when CMS fails")
	}
	failedPlan, _ := svc.store.GetRefinerPlan(context.Background(), plan2Wrap.Plan.ID)
	if failedPlan.Status != PlanStatusFailed {
		t.Fatalf("expected failed plan status, got %s", failedPlan.Status)
	}

	// Retry succeeds once CMS recovers
	cms.err = nil
	retryExecRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans/"+plan2Wrap.Plan.ID+"/execute", RefinerExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: true,
	})
	if retryExecRR.Code != http.StatusOK {
		t.Fatalf("expected retry on failed plan to succeed, got %d %s", retryExecRR.Code, retryExecRR.Body.String())
	}

	// Local plan without candidate must be blocked by ErrUniqueLocalDeleteForbidden
	localPlanRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans", CreateRefinerPlanRequest{
		ItemID:     "local-only-1",
		Title:      "Unique Local Movie",
		SourcePath: "/local/movies/Unique.mkv",
	})
	var localWrap struct {
		Plan RefinerPlan `json:"plan"`
	}
	_ = json.Unmarshal(localPlanRR.Body.Bytes(), &localWrap)
	localFailRR := doJSONReq(t, router, http.MethodPost, "/api/refiner/plans/"+localWrap.Plan.ID+"/execute", RefinerExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: true,
	})
	if localFailRR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 blocking local plan without replacement candidate, got %d %s", localFailRR.Code, localFailRR.Body.String())
	}
}

func TestLibrary_ConcurrentReaderWriterSafety(t *testing.T) {
	mgr := openTestDB(t)
	var seq atomic.Int64
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithClock(func() time.Time {
			n := seq.Add(1)
			return time.Unix(1700000000, n*1000).UTC()
		}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	router := chi.NewRouter()
	svc.MountRoutes(router)

	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctx := context.Background()
			if idx%2 == 0 {
				_, _ = svc.CreateTransferMark(ctx, CreateTransferMarkRequest{
					ResourceKey:  filepath.Join("rk", string(rune('a'+idx))),
					SeriesName:   "Test",
					SeasonNumber: 1,
					Status:       "marked",
				})
				_, _ = svc.CreateRefinerPlan(ctx, CreateRefinerPlanRequest{
					ItemID:        "it-" + string(rune('a'+idx)),
					Title:         "Title",
					TargetQuality: "2160p",
				})
			} else {
				_ = doJSONReq(t, router, http.MethodGet, "/api/gaps/summary", nil)
				_ = doJSONReq(t, router, http.MethodGet, "/api/dedupe/results", nil)
				_ = doJSONReq(t, router, http.MethodGet, "/api/refiner/health", nil)
				_ = doJSONReq(t, router, http.MethodGet, "/api/refiner/history", nil)
			}
		}(i)
	}
	wg.Wait()

	// Verify in-memory fallback works cleanly with zero-arg NewService().
	memSvc := NewService()
	if _, err := memSvc.GetRefinerHealth(context.Background()); err != nil {
		t.Fatalf("zero-arg NewService health check failed: %v", err)
	}
	var dummyDB *sql.DB
	_ = dummyDB
	_ = errors.New
}

func TestDedupe_RejectsForgedActionsInsufficientTierAndMissingFileID(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	tmp := t.TempDir()
	victimPath := filepath.Join(tmp, "victim.mkv")
	if err := os.WriteFile(victimPath, []byte("precious-data"), 0o600); err != nil {
		t.Fatal(err)
	}

	var events []string
	c115 := &fake115{configured: true, events: &events}
	cms := &fakeCMS{configured: true, events: &events}
	localFiles := &fakeLocalFiles{
		existing: map[string]bool{
			victimPath:                     true,
			"/media/movies/Dune.2160p.mkv": true,
		},
		events: &events,
	}
	emby := &fakeEmby{
		configured: true,
		items: []EmbyMediaItem{
			// Local 4K vs 115 1080p .strm
			{
				ID:          "m-dune-4k",
				Name:        "Dune",
				Type:        "Movie",
				LibraryName: "Local",
				Path:        "/media/movies/Dune.2160p.mkv",
				ProviderIDs: map[string]string{"Tmdb": "438631"},
			},
			{
				ID:          "m-dune-1080",
				Name:        "Dune",
				Type:        "Movie",
				LibraryName: "115",
				Path:        "/media/115/Dune/Dune.1080p.strm",
				ProviderIDs: map[string]string{"Tmdb": "438631"},
			},
			// Episode .strm duplicate without Cloud115FileID (fake115.files is empty)
			{
				ID:                "ep-nofid-1",
				Name:              "MissingFID S01E01 2160p",
				SeriesName:        "MissingFID",
				Type:              "Episode",
				ParentIndexNumber: 1,
				IndexNumber:       1,
				Path:              "/media/115/MissingFID.S01E01.2160p.strm",
				ProviderIDs:       map[string]string{"Tmdb": "77001"},
			},
			{
				ID:                "ep-nofid-2",
				Name:              "MissingFID S01E01 1080p",
				SeriesName:        "MissingFID",
				Type:              "Episode",
				ParentIndexNumber: 1,
				IndexNumber:       1,
				Path:              "/media/115/MissingFID.S01E01.1080p.strm",
				ProviderIDs:       map[string]string{"Tmdb": "77001"},
			},
		},
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(emby),
		WithCloud115Client(c115),
		WithCMSClient(cms),
		WithLocalFileOps(localFiles),
	)
	router := chi.NewRouter()
	svc.MountRoutes(router)

	if _, err := svc.ScanDedupe(ctx, DedupeScanRequest{}); err != nil {
		t.Fatalf("ScanDedupe: %v", err)
	}
	plan, err := svc.CreateDedupePlan(ctx, DedupePlanRequest{Target115CID: "cid-target"})
	if err != nil {
		t.Fatalf("CreateDedupePlan: %v", err)
	}

	// 1. Client forges req.Actions with /tmp/victim.mkv (with PlanID and without PlanID) -> MUST be rejected 400 and victim untouched!
	forgedWithPlanRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		PlanID:  plan.ID,
		DryRun:  boolPtr(false),
		Confirm: true,
		Actions: []DedupePlanAction{{
			ActionID:   plan.Actions[0].ActionID,
			GroupKey:   plan.Actions[0].GroupKey,
			ItemID:     plan.Actions[0].ItemID,
			FilePath:   victimPath,
			ActionType: DedupeActionCleanLocalWith115,
		}},
	})
	if forgedWithPlanRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting forged req.Actions with PlanID, got %d body=%s", forgedWithPlanRR.Code, forgedWithPlanRR.Body.String())
	}

	forgedNoPlanRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: true,
		Actions: []DedupePlanAction{{
			ActionID:   "forged-1",
			GroupKey:   "movie:tmdb:438631",
			ItemID:     "m-dune-4k",
			FilePath:   victimPath,
			ActionType: DedupeActionCleanLocalWith115,
		}},
	})
	if forgedNoPlanRR.Code != http.StatusUnprocessableEntity && forgedNoPlanRR.Code != http.StatusBadRequest {
		t.Fatalf("expected 4xx rejecting forged req.Actions without PlanID, got %d body=%s", forgedNoPlanRR.Code, forgedNoPlanRR.Body.String())
	}
	if _, err := os.Stat(victimPath); err != nil {
		t.Fatalf("victim file MUST remain intact: %v", err)
	}

	// 2. 115 only has 1080p .strm while local is 4K .mkv -> clean_local_with_115 MUST be rejected!
	tierMismatchRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		DryRun:  boolPtr(false),
		Confirm: true,
		Actions: []DedupePlanAction{{
			ActionID:   "tier-bad",
			GroupKey:   "movie:tmdb:438631",
			ItemID:     "m-dune-4k",
			FilePath:   "/media/movies/Dune.2160p.mkv",
			ActionType: DedupeActionCleanLocalWith115,
		}},
	})
	if tierMismatchRR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 rejecting clean_local_with_115 when 115 only has 1080p vs local 4K, got %d body=%s", tierMismatchRR.Code, tierMismatchRR.Body.String())
	}

	// 3. Missing Cloud115FileID on delete_115_and_rebuild_strm / move_115_and_rebuild_strm MUST fail closed with 0 calls to 115!
	events = nil
	var epDelAct DedupePlanAction
	for _, a := range plan.Actions {
		if a.ItemID == "ep-nofid-2" {
			epDelAct = a
			break
		}
	}
	if epDelAct.ActionID == "" {
		t.Fatalf("expected action for ep-nofid-2 in plan: %+v", plan.Actions)
	}
	missingFIDRR := doJSONReq(t, router, http.MethodPost, "/api/dedupe/execute", DedupeExecuteRequest{
		PlanID:  plan.ID,
		DryRun:  boolPtr(false),
		Confirm: true,
		Actions: []DedupePlanAction{epDelAct},
	})
	if missingFIDRR.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 ErrMissingCloud115FileID, got %d body=%s", missingFIDRR.Code, missingFIDRR.Body.String())
	}
	if len(c115.deleted) != 0 || len(c115.moved) != 0 || len(events) != 0 {
		t.Fatalf("expected 0 calls to 115 when Cloud115FileID missing, got events=%v", events)
	}
}

func TestGaps_QuickImportPreviewEmptyGapRecords(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	tmdb := &fakeTMDB{
		configured: true,
		episodes: map[int]map[int][]TMDBEpisode{
			12345: {
				1: {
					{SeasonNumber: 1, EpisodeNumber: 1, Name: "Pilot"},
					{SeasonNumber: 1, EpisodeNumber: 2, Name: "Second"},
					{SeasonNumber: 1, EpisodeNumber: 3, Name: "Third"},
				},
			},
		},
	}
	c115 := &fake115{
		configured: true,
		files: []Cloud115File{
			{FileID: "f1", Name: "Show.S01E01.2160p.mkv"},
			{FileID: "f2", Name: "Show.S01E02.2160p.mkv"},
			{FileID: "f3", Name: "Show.S01E03.2160p.mkv"},
			{CID: "d1", Name: "Extras", IsDir: true},
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTMDBClient(tmdb),
		WithCloud115Client(c115),
	)

	res, err := svc.PreviewQuickImport(ctx, QuickImportPreviewRequest{
		SeriesID:     "no-gaps-series",
		SeriesName:   "Show",
		TMDBID:       12345,
		SeasonNumber: 1,
		FolderCID:    "1001",
	})
	if err != nil {
		t.Fatalf("PreviewQuickImport: %v", err)
	}
	if len(res.Matched) != 3 {
		t.Fatalf("expected all 3 episodes matched, got %d (%+v)", len(res.Matched), res.Matched)
	}
	for _, m := range res.Matched {
		if !m.IsMissing || m.Action != "import_missing" {
			t.Fatalf("expected all episodes marked import_missing when gap_records empty, got %+v", m)
		}
	}
}

func TestRefiner_RejectsSameSourceAndCandidateAndUploadNotSupported(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	var events []string
	c115 := &fake115{configured: true, events: &events}
	cms := &fakeCMS{configured: true, events: &events}
	localFiles := &fakeLocalFiles{
		existing: map[string]bool{
			"/media/movies/LocalOld.1080p.mkv":  true,
			"/media/movies/LocalCand.2160p.mkv": true,
		},
		events: &events,
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithCloud115Client(c115),
		WithCMSClient(cms),
		WithLocalFileOps(localFiles),
	)

	// (a) candidate.Cloud115FileID == plan.Cloud115FileID MUST fail with ErrSameSourceAndCandidate and 0 Move/Delete calls
	p1, err := svc.CreateRefinerPlan(ctx, CreateRefinerPlanRequest{
		ItemID:         "it-same-115",
		Title:          "Same115",
		SourcePath:     "/media/115/Same115.strm",
		Cloud115FileID: "115-fid-same",
		Cloud115CID:    "cid-target",
		Candidate: &RefinerCandidate{
			Source:         "cloud115",
			Quality:        "2160p",
			Cloud115FileID: "115-fid-same",
			TargetCID:      "cid-target",
		},
	})
	if err != nil {
		t.Fatalf("CreateRefinerPlan p1: %v", err)
	}
	dryFalse := false
	_, err = svc.ExecuteRefinerPlan(ctx, p1.ID, RefinerExecuteRequest{DryRun: &dryFalse, Confirm: true})
	if !errors.Is(err, ErrSameSourceAndCandidate) {
		t.Fatalf("expected ErrSameSourceAndCandidate for same 115 fid, got %v", err)
	}
	if len(c115.moved) != 0 || len(c115.deleted) != 0 {
		t.Fatalf("expected 0 Move/Delete calls when candidate matches source, got moved=%v deleted=%v", c115.moved, c115.deleted)
	}

	// (b) candidate.FilePath == "" and non-115 candidate MUST be rejected and NEVER fallback to uploading plan.SourcePath
	p2, err := svc.CreateRefinerPlan(ctx, CreateRefinerPlanRequest{
		ItemID:     "it-local-empty-cand",
		Title:      "LocalEmptyCand",
		SourcePath: "/media/movies/LocalOld.1080p.mkv",
		Candidate: &RefinerCandidate{
			Source:   "hdhive",
			Quality:  "2160p",
			FilePath: "",
		},
	})
	if err != nil {
		t.Fatalf("CreateRefinerPlan p2: %v", err)
	}
	_, err = svc.ExecuteRefinerPlan(ctx, p2.ID, RefinerExecuteRequest{DryRun: &dryFalse, Confirm: true})
	if !errors.Is(err, ErrUniqueLocalDeleteForbidden) {
		t.Fatalf("expected ErrUniqueLocalDeleteForbidden for empty candidate path, got %v", err)
	}
	if len(c115.uploaded) != 0 || len(localFiles.removed) != 0 {
		t.Fatalf("must NEVER upload plan.SourcePath or remove source: uploaded=%v removed=%v", c115.uploaded, localFiles.removed)
	}

	// (c) UploadFile returning ErrLocalUploadNotSupported MUST abort and NEVER delete old local source
	c115.uploadErr = ErrLocalUploadNotSupported
	p3, err := svc.CreateRefinerPlan(ctx, CreateRefinerPlanRequest{
		ItemID:      "it-local-upload-unsupported",
		Title:       "LocalUploadUnsupported",
		SourcePath:  "/media/movies/LocalOld.1080p.mkv",
		Cloud115CID: "cid-target",
		Candidate: &RefinerCandidate{
			Source:   "local",
			Quality:  "2160p",
			FilePath: "/media/movies/LocalCand.2160p.mkv",
		},
	})
	if err != nil {
		t.Fatalf("CreateRefinerPlan p3: %v", err)
	}
	_, err = svc.ExecuteRefinerPlan(ctx, p3.ID, RefinerExecuteRequest{DryRun: &dryFalse, Confirm: true})
	if !errors.Is(err, ErrLocalUploadNotSupported) {
		t.Fatalf("expected ErrLocalUploadNotSupported, got %v", err)
	}
	if len(localFiles.removed) != 0 || !localFiles.existing["/media/movies/LocalOld.1080p.mkv"] {
		t.Fatalf("old local source MUST NOT be deleted when upload fails: removed=%v", localFiles.removed)
	}
}

func boolPtr(b bool) *bool { return &b }
