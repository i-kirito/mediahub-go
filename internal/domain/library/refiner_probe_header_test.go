package library

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"
	"mediahub-go/internal/gateway/cloud115"
)

// realGatewayProbeAdapter bridges *cloud115.HTTPClient onto library.Cloud115Client +
// Cloud115VideoProber + Cloud115FileInfoGetter + Cloud115RangeProber for end-to-end tests.
type realGatewayProbeAdapter struct {
	c *cloud115.HTTPClient
}

func (a *realGatewayProbeAdapter) Configured() bool                       { return a.c != nil && a.c.Configured() }
func (a *realGatewayProbeAdapter) AcquireBatchSlot(ctx context.Context) error { return a.c.AcquireBatchSlot(ctx) }
func (a *realGatewayProbeAdapter) ListFolders(context.Context, string) ([]Cloud115Folder, error) {
	return nil, nil
}
func (a *realGatewayProbeAdapter) MoveFile(context.Context, string, string) error { return nil }
func (a *realGatewayProbeAdapter) DeleteFile(context.Context, string) error       { return nil }
func (a *realGatewayProbeAdapter) UploadFile(context.Context, Cloud115UploadRequest) (*Cloud115UploadResult, error) {
	return nil, nil
}
func (a *realGatewayProbeAdapter) SearchFiles(ctx context.Context, query string, cid string) ([]Cloud115File, error) {
	var (
		entries []cloud115.FileEntry
		err     error
	)
	if query != "" {
		entries, err = a.c.SearchFiles(ctx, query, cid)
	} else {
		entries, err = a.c.ListFiles(ctx, cid, 200)
	}
	if err != nil {
		return nil, err
	}
	out := make([]Cloud115File, 0, len(entries))
	for _, e := range entries {
		out = append(out, Cloud115File{
			FileID:          e.FileID,
			CID:             e.CID,
			ParentCID:       e.ParentCID,
			Name:            e.Name,
			SizeBytes:       e.Size,
			PickCode:        e.PickCode,
			Sha1:            e.Sha1,
			IsDir:           e.IsDir,
			VideoDefinition: e.VideoDefinition,
			PlayLong:        e.PlayLong,
		})
	}
	return out, nil
}
func (a *realGatewayProbeAdapter) GetVideoPlayInfo(ctx context.Context, pickCode string) (*Cloud115VideoInfo, error) {
	info, err := a.c.GetVideoPlayInfo(ctx, pickCode)
	if err != nil || info == nil {
		return nil, err
	}
	return &Cloud115VideoInfo{
		PickCode:        info.PickCode,
		FileName:        info.FileName,
		FileSize:        info.FileSize,
		Width:           info.Width,
		Height:          info.Height,
		PlayLong:        info.PlayLong,
		VideoDefinition: info.VideoDefinition,
		VideoCodec:      info.VideoCodec,
		HasHDR:          info.HasHDR,
		HasDoVi:         info.HasDoVi,
	}, nil
}
func (a *realGatewayProbeAdapter) GetFileInfo(ctx context.Context, fileID string) (*Cloud115File, error) {
	e, err := a.c.GetFileInfo(ctx, fileID)
	if err != nil || e == nil {
		return nil, err
	}
	return &Cloud115File{
		FileID:          e.FileID,
		CID:             e.CID,
		ParentCID:       e.ParentCID,
		Name:            e.Name,
		SizeBytes:       e.Size,
		PickCode:        e.PickCode,
		Sha1:            e.Sha1,
		IsDir:           e.IsDir,
		VideoDefinition: e.VideoDefinition,
		PlayLong:        e.PlayLong,
	}, nil
}
func (a *realGatewayProbeAdapter) OpenRangeSession(ctx context.Context, pickCode string) (Cloud115RangeSession, error) {
	return a.c.OpenRangeSession(ctx, pickCode)
}

func TestEndToEnd115HeaderRangeProbeAndPermanentCache(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// Synthesize a realistic 3840x2160 HEVC Dolby Vision MKV binary payload.
	var mkvBuf bytes.Buffer
	mkvBuf.Write(buildSynthMKVHeader())
	mkvBuf.Write(ebmlElem(mkvIDSegment, ebmlElem(mkvIDTracks, buildSynthMKVTrackEntry(synthMKVTrackSpec{
		trackType:    1,
		codecID:      "V_MPEGH/ISO/HEVC",
		pixelW:       3840,
		pixelH:       2160,
		transferChar: 16,
		blockAddType: mkvBlockAddTypeDoViDvcC,
	}))))
	mkvBuf.Write(make([]byte, 32*1024))
	mkvBytes := mkvBuf.Bytes()

	const (
		syntheticCookie = "UID=synthetic_uid_e2e; CID=synthetic_cid_e2e; SEID=synthetic_seid_e2e"
		syntheticUA     = "MediaHub-Synthetic-ProbeUA/2.0"
		wholeSeasonSize = int64(24_000_000_000)
		singleEpSize    = int64(2_400_000_000)
		singleEpDur     = 1600.0
	)

	var getInfoHits, videoHits, downurlHits, cdnRangeHits atomic.Int32
	var cdnObservedUA, cdnObservedRange atomic.Value

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/get_info":
			getInfoHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": []map[string]any{
					{
						"fid":       "fid_synthetic_115",
						"pid":       "cid_synthetic_s1",
						"n":         "Untranscoded.Show.S01E01.mkv",
						"pc":        "synthetic_pick_code_001",
						"s":         singleEpSize,
						"play_long": singleEpDur,
					},
				},
			})
		case "/files/video":
			videoHits.Add(1)
			// Simulate Class-A untranscoded file: only "原画" (definition=100), width=0, height=0!
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":           true,
				"file_name":       "Untranscoded.Show.S01E01.mkv",
				"file_size":       singleEpSize,
				"play_long":       singleEpDur,
				"width":           0,
				"height":          0,
				"definition":      100,
				"definition_list": map[string]any{"100": "原画"},
				"video_url": map[string]any{
					"100": map[string]any{"title": "原画", "url": srv.URL + "/hls/orig.m3u8", "width": 0, "height": 0},
				},
			})
		case "/app/chrome/downurl":
			downurlHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"fid_synthetic_115": map[string]any{
						"file_name": "Untranscoded.Show.S01E01.mkv",
						"file_size": fmt.Sprintf("%d", len(mkvBytes)),
						"pick_code": "synthetic_pick_code_001",
						"url": map[string]any{
							"url": srv.URL + "/cdn/Untranscoded.Show.S01E01.mkv?sig=SYNTHETIC_SIG",
						},
					},
				},
			})
		case "/cdn/Untranscoded.Show.S01E01.mkv":
			cdnRangeHits.Add(1)
			cdnObservedUA.Store(r.Header.Get("User-Agent"))
			cdnObservedRange.Store(r.Header.Get("Range"))
			var start, end int
			_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
			if end >= len(mkvBytes) {
				end = len(mkvBytes) - 1
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(mkvBytes)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(mkvBytes[start : end+1])
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c115Client, err := cloud115.NewClientWithOptions(cloud115.Options{
		Cookie:    syntheticCookie,
		BaseURL:   srv.URL,
		UserAgent: syntheticUA,
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	// Pass a non-existent local probe root so local_header falls back cleanly to 115_header.
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithCloud115Client(&realGatewayProbeAdapter{c: c115Client}),
		WithLocalProbeRoots(filepath.Join(t.TempDir(), "unmounted")),
	)

	// Class-A Season item: already has Cloud115FileID and whole-season SizeBytes, NO stored PickCode, Resolution="unknown".
	item := RefinerItem{
		ItemID:         "series-untranscoded_s1",
		Title:          "未转码剧集 · S01",
		MediaType:      "Season",
		SeasonNumber:   1,
		EpisodeCount:   10,
		FilePath:       "国产剧/未转码剧集 (2025) {tmdbid=900001}/Season 1/Untranscoded.Show.S01E01.mkv",
		Cloud115FileID: "fid_synthetic_115",
		Cloud115CID:    "cid_synthetic_s1",
		SizeBytes:      wholeSeasonSize,
		Resolution:     "unknown",
		CurrentQuality: "unknown",
		Score:          25,
	}
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{item}); err != nil {
		t.Fatalf("seed item: %v", err)
	}

	r := chi.NewRouter()
	svc.MountRefinerCompatRoutes(r)

	// 1. First probe recovers pick_code via /files/get_info, sees 0x0 "原画" in /files/video,
	// negotiates /app/chrome/downurl + HTTP Range, and resolves 2160p HEVC DoVi!
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/refiner/items/series-untranscoded_s1/probe", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("probe status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Probed       bool   `json:"probed"`
			Source       string `json:"source"`
			SourceLabel  string `json:"source_label"`
			PickCode     string `json:"pick_code"`
			Resolution   string `json:"resolution"`
			VideoCodec   string `json:"video_codec"`
			VideoRange   string `json:"video_range"`
			SizeBytes    int64  `json:"size_bytes"`
			Bitrate      int64  `json:"bitrate"`
			QualityScore int    `json:"quality_score"`
			IsAnomaly    bool   `json:"is_anomaly"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.Data.Probed || resp.Data.Source != "115_header" || resp.Data.SourceLabel != "115 容器头精准探测" {
		t.Fatalf("expected 115_header source, got %+v", resp.Data)
	}
	if resp.Data.Resolution != "2160p" || resp.Data.VideoCodec != "hevc" || resp.Data.VideoRange != "Dolby Vision" || resp.Data.IsAnomaly {
		t.Fatalf("unexpected resolved quality: %+v", resp.Data)
	}
	if resp.Data.SizeBytes != wholeSeasonSize {
		t.Fatalf("Season aggregate SizeBytes must stay %d, got %d", wholeSeasonSize, resp.Data.SizeBytes)
	}
	wantBitrate := int64(float64(singleEpSize*8) / singleEpDur)
	if resp.Data.Bitrate != wantBitrate {
		t.Fatalf("single-episode Bitrate = %d, want %d", resp.Data.Bitrate, wantBitrate)
	}
	if resp.Data.QualityScore != 100 {
		t.Fatalf("QualityScore = %d, want clamped 100", resp.Data.QualityScore)
	}
	if gotUA, _ := cdnObservedUA.Load().(string); gotUA != syntheticUA {
		t.Fatalf("CDN Range User-Agent = %q, want %q", gotUA, syntheticUA)
	}
	if getInfoHits.Load() != 1 || videoHits.Load() != 1 || downurlHits.Load() != 1 || cdnRangeHits.Load() != 1 {
		t.Fatalf("unexpected API call counts: get_info=%d video=%d downurl=%d cdn_range=%d",
			getInfoHits.Load(), videoHits.Load(), downurlHits.Load(), cdnRangeHits.Load())
	}

	// 2. Dirty-cache cleanup must preserve valid 115_header cache entries, and second probe must hit cache with ZERO network calls!
	cleanRes, err := svc.store.PurgeInvalidRefinerProbeCache(ctx)
	if err != nil || cleanRes.RemovedTotal != 0 || cleanRes.RemainingCache != 1 {
		t.Fatalf("115_header cache entry must survive dirty-cache purge: res=%+v err=%v", cleanRes, err)
	}
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/refiner/items/series-untranscoded_s1/probe", nil))
	var resp2 struct {
		Data struct {
			CacheHit bool   `json:"cache_hit"`
			Source   string `json:"source"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if !resp2.Data.CacheHit || resp2.Data.Source != "cache" || downurlHits.Load() != 1 || cdnRangeHits.Load() != 1 {
		t.Fatalf("expected second probe to hit permanent cache with 0 extra Range calls, got %+v", resp2.Data)
	}
}

func TestZeroQPSLocalMountHeaderProbeAndTraversalSecurity(t *testing.T) {
	ctx := context.Background()
	mountRoot := t.TempDir()
	outsideDir := t.TempDir()

	// Create a real MP4 (1920x1080 AV1 HDR) inside mountRoot.
	stsd := buildSynthVisualStsd("av01", 1920, 1080, buildSynthNclxColrBox(16))
	trak := mp4Box("trak", append(buildSynthTkhdBox(0, 1920, 1080), mp4Box("mdia", append(buildSynthHdlrBox("vide"), mp4Box("minf", mp4Box("stbl", stsd))...))...))
	mp4Bytes := append(buildSynthFtypBox(), mp4Box("moov", trak)...)

	relMediaPath := "外语电影/SampleLocal (2025) {tmdbid=777777}/SampleLocal.2025.mp4"
	fullMountedFile := filepath.Join(mountRoot, filepath.FromSlash(relMediaPath))
	if err := os.MkdirAll(filepath.Dir(fullMountedFile), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(fullMountedFile, mp4Bytes, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Create an outside file and an escaping symlink inside mountRoot -> must NEVER be read!
	outsideFile := filepath.Join(outsideDir, "Escaped.mp4")
	_ = os.WriteFile(outsideFile, mp4Bytes, 0o644)
	escapeLink := filepath.Join(mountRoot, "Escaped.mp4")
	_ = os.Symlink(outsideFile, escapeLink)

	c115MustNotBeCalled := &dynamicCloud115Stub{
		searchFn: func(context.Context, string, string) ([]Cloud115File, error) {
			t.Fatalf("local_header fast path must NOT issue 115 SearchFiles")
			return nil, nil
		},
		videoFn: func(context.Context, string) (*Cloud115VideoInfo, error) {
			t.Fatalf("local_header fast path must NOT issue 115 GetVideoPlayInfo")
			return nil, nil
		},
	}

	svc := NewService(
		WithCloud115Client(c115MustNotBeCalled),
		WithLocalProbeRoots(mountRoot),
	)

	// Security checks: traversal and symlink escapes must return "".
	for _, unsafePath := range []string{
		"../" + filepath.Base(outsideDir) + "/Escaped.mp4",
		"外语电影/../../Escaped.mp4",
		"Escaped.mp4", // symlink pointing outside mountRoot
		"外语电影/SampleLocal (2025) {tmdbid=777777}", // directory, not regular file
	} {
		if got := svc.resolveSafeLocalProbeFile(unsafePath); got != "" {
			t.Fatalf("unsafe path %q must be rejected, got %q", unsafePath, got)
		}
	}

	// Valid mounted file probes with ZERO 115 QPS and stores probe_source="local_header"!
	item := RefinerItem{
		ItemID:         "local-mv-1",
		Title:          "SampleLocal",
		MediaType:      "Movie",
		FilePath:       relMediaPath,
		Resolution:     "unknown",
		CurrentQuality: "unknown",
		Score:          25,
	}
	_ = svc.store.UpsertRefinerItems(ctx, []RefinerItem{item})

	out, err := svc.probeSingleRefinerItem(ctx, item, DefaultRefinerConfig())
	if err != nil {
		t.Fatalf("probeSingleRefinerItem local_header: %v", err)
	}
	if !out.Probed || out.Source != "local_header" || out.UsedCloud115 {
		t.Fatalf("expected zero-QPS local_header probe, got %+v", out)
	}
	if out.Item.Resolution != "1080p" || out.Item.VideoCodec != "av1" || !out.Item.HasHDR {
		t.Fatalf("unexpected local_header quality: %+v", out.Item)
	}
	cached, ok, _ := svc.store.GetRefinerProbeCache(ctx, "local-mv-1", relMediaPath)
	if !ok || cached == nil || cached.ProbeSource != "local_header" {
		t.Fatalf("expected cached probe_source=local_header, got ok=%v cached=%+v", ok, cached)
	}
}

func TestRefinerMatchingNumericTitleForeignPunctuatedFolderAndCrossSeasonGuard(t *testing.T) {
	ctx := context.Background()

	t.Run("pure_numeric_title_940920_matches_while_bare_episode_stems_stay_blocked", func(t *testing.T) {
		// Bare episode/disc stems must STILL be strictly classified as generic!
		for _, bare := range []string{"01", "10", "105", "E10", "EP05", "S01E10", "Episode 10", "第10集", "CD1", "Disc 1", "S01E01.1080p.HEVC"} {
			if !isGenericEpisodeStem(bare) {
				t.Fatalf("bare stem %q MUST remain generic (rejected)", bare)
			}
		}
		// Pure numeric show title "940920" must NOT be rejected as generic!
		if isGenericEpisodeStem("940920 - S01E10") || isGenericEpisodeStem("940920") {
			t.Fatalf("valid numeric show title 940920 was wrongly marked generic")
		}

		item940920 := RefinerItem{
			ItemID:         "series-940920_s1",
			Title:          "940920 · S01",
			MediaType:      "Season",
			SeasonNumber:   1,
			LibraryName:    "国产剧",
			TMDBID:         "194572",
			FilePath:       "国产剧/940920 (2022) {tmdbid=194572}/Season 1/940920 - S01E10.mp4",
			Resolution:     "unknown",
			CurrentQuality: "unknown",
			SizeBytes:      12_000_000_000,
			Score:          25,
		}

		queries := buildCloud115ProbeSearchQueries(item940920)
		if len(queries) == 0 || queries[0] != "940920 - S01E10" {
			t.Fatalf("expected primary query '940920 - S01E10', got %v", queries)
		}

		entries := []Cloud115File{
			{FileID: "fid_bare_01", Name: "01.mp4", PickCode: "synthetic_pc_bare", SizeBytes: 900_000_000, VideoDefinition: 5},
			{FileID: "fid_hash_noise", Name: "Unrelated.19409205.S01E10.mp4", PickCode: "synthetic_pc_noise", SizeBytes: 900_000_000, VideoDefinition: 5},
			{FileID: "fid_940920_s1e10", ParentCID: "cid_940920_s1", Name: "940920 - S01E10.mp4", PickCode: "synthetic_pc_940920", SizeBytes: 800_000_000, VideoDefinition: 3, PlayLong: 2400},
		}
		got := pickBestCloud115FileMatch(item940920, entries)
		if got == nil || got.FileID != "fid_940920_s1e10" {
			t.Fatalf("expected fid_940920_s1e10, got %+v", got)
		}

		// Bare 01.mp4 alone must NEVER match an unrelated show!
		otherShow := RefinerItem{
			ItemID:       "series-other_s1",
			Title:        "白夜追凶 · S01",
			MediaType:    "Season",
			SeasonNumber: 1,
			FilePath:     "国产剧/白夜追凶 (2017)/Season 1/01.mp4",
		}
		if bad := pickBestCloud115FileMatch(otherShow, entries[:2]); bad != nil {
			t.Fatalf("bare 01.mp4 must NEVER match unrelated show globally, got %+v", bad)
		}
	})

	t.Run("chinese_title_with_foreign_punctuated_folder_NEW_GAME", func(t *testing.T) {
		newGameItem := RefinerItem{
			ItemID:         "series-newgame_s1",
			Title:          "新游戏 · S01",
			MediaType:      "Season",
			SeasonNumber:   1,
			LibraryName:    "动漫",
			TMDBID:         "67012",
			FilePath:       "动漫/NEW GAME! (2016) {tmdbid=67012}/Season 1/NEW GAME!.2016.S01E05.mkv",
			Resolution:     "unknown",
			CurrentQuality: "unknown",
			SizeBytes:      9_600_000_000,
			Score:          25,
		}

		aliases := extractItemTitleAliases(newGameItem)
		hasRawAlias, hasCleanAlias := false, false
		for _, a := range aliases {
			if a == "NEW GAME!" {
				hasRawAlias = true
			}
			if a == "NEW GAME" {
				hasCleanAlias = true
			}
		}
		if !hasRawAlias || !hasCleanAlias {
			t.Fatalf("expected both 'NEW GAME!' and 'NEW GAME' in aliases, got %v", aliases)
		}

		queries := buildCloud115ProbeSearchQueries(newGameItem)
		hasCleanQuery, hasChineseQuery := false, false
		for _, q := range queries {
			if q == "NEW GAME" || q == "NEW GAME S01E05" {
				hasCleanQuery = true
			}
			if q == "新游戏" {
				hasChineseQuery = true
			}
		}
		if !hasCleanQuery || !hasChineseQuery {
			t.Fatalf("expected both cleaned foreign 'NEW GAME' and Chinese '新游戏' in search queries, got %v", queries)
		}

		// Simulate 115 search engine where Chinese "新游戏" and punctuated "NEW GAME!.2016.S01E05"
		// return 0 hits, and ONLY punctuation-cleaned "NEW GAME" / "NEW GAME S01E05" hits!
		c115 := &dynamicCloud115Stub{
			searchFn: func(_ context.Context, query, cid string) ([]Cloud115File, error) {
				if query == "NEW GAME" || query == "NEW GAME S01E05" {
					return []Cloud115File{
						{
							FileID:          "fid_synthetic_newgame_05",
							ParentCID:       "cid_synthetic_newgame_s1",
							Name:            "NEW GAME!.2016.S01E05.mkv",
							PickCode:        "synthetic_pc_newgame_05",
							SizeBytes:       800_000_000,
							VideoDefinition: 3,
							PlayLong:        1420,
						},
					}, nil
				}
				return nil, nil
			},
			videoFn: func(_ context.Context, pickCode string) (*Cloud115VideoInfo, error) {
				return &Cloud115VideoInfo{
					PickCode:  pickCode,
					FileName:  "NEW GAME!.2016.S01E05.mkv",
					FileSize:  800_000_000,
					Width:     1920,
					Height:    1080,
					PlayLong:  1420,
					VideoCodec: "hevc",
				}, nil
			},
		}
		svc := NewService(WithCloud115Client(c115), WithLocalProbeRoots(filepath.Join(t.TempDir(), "none")))
		_ = svc.store.UpsertRefinerItems(ctx, []RefinerItem{newGameItem})

		out, err := svc.probeSingleRefinerItem(ctx, newGameItem, DefaultRefinerConfig())
		if err != nil || !out.Probed || out.Item.Cloud115FileID != "fid_synthetic_newgame_05" || out.Item.Resolution != "1080p" {
			t.Fatalf("expected NEW GAME! heteronym + punctuation fallback match, err=%v out=%+v", err, out)
		}

		// Verify [tmdbid=...] + BDMV subfolder skipping in extractWorkTitleFromPath for Movies as well.
		bdmvTitle := extractWorkTitleFromPath("外语电影/Ghost in the Shell! (1995) [tmdbid=9323]/BDMV/STREAM/00001.m2ts")
		if bdmvTitle != "Ghost in the Shell!" {
			t.Fatalf("extractWorkTitleFromPath BDMV = %q, want 'Ghost in the Shell!'", bdmvTitle)
		}
	})

	t.Run("cross_season_s01_s02_s00_and_chinese_season_strict_isolation", func(t *testing.T) {
		s0 := RefinerItem{
			ItemID:       "show_s0",
			Title:        "测试番剧 · 特别篇",
			MediaType:    "Season",
			SeasonNumber: 0,
			FilePath:     "动漫/测试番剧 (2023) {tmdbid=800001}/Specials/测试番剧 - S00E01.mkv",
		}
		s1 := RefinerItem{
			ItemID:       "show_s1",
			Title:        "测试番剧 · S01",
			MediaType:    "Season",
			SeasonNumber: 1,
			FilePath:     "动漫/测试番剧 (2023) {tmdbid=800001}/Season 1/测试番剧 - S01E01.mkv",
		}
		s2 := RefinerItem{
			ItemID:       "show_s2",
			Title:        "测试番剧 · S02",
			MediaType:    "Season",
			SeasonNumber: 2,
			FilePath:     "动漫/测试番剧 (2023) {tmdbid=800001}/Season 2/测试番剧 - S02E01.mkv",
		}

		s1OnlyPool := []Cloud115File{
			{FileID: "fid_s1_ar", Name: "测试番剧.S01E05.1080p.mkv", SizeBytes: 1_000_000_000, VideoDefinition: 3},
			{FileID: "fid_s1_cn", Name: "测试番剧 第一季 第05集.mkv", SizeBytes: 1_000_000_000, VideoDefinition: 3},
			{FileID: "fid_s1_ep", Name: "测试番剧 - EP05.mkv", SizeBytes: 1_000_000_000, VideoDefinition: 3},
		}
		// S02 and S00 must NEVER match S01 files (including Chinese "第一季" or un-seasoned "EP05")!
		if m := pickBestCloud115FileMatch(s2, s1OnlyPool); m != nil {
			t.Fatalf("S02 must NEVER cross-match S01 pool, got %+v", m)
		}
		if m := pickBestCloud115FileMatch(s0, s1OnlyPool); m != nil {
			t.Fatalf("S00 Specials must NEVER cross-match S01 EP05 pool, got %+v", m)
		}
		// Even in show root directory mode, S02 and S00 must reject un-seasoned S01 files!
		if m := pickBestCloud115FileMatchWithMode(s2, s1OnlyPool, probeDirMatchShowRoot); m != nil {
			t.Fatalf("S02 in show root dir must NEVER hijack un-seasoned S01 file, got %+v", m)
		}
		if m := pickBestCloud115FileMatchWithMode(s0, s1OnlyPool, probeDirMatchShowRoot); m != nil {
			t.Fatalf("S00 in show root dir must NEVER hijack un-seasoned S01 file, got %+v", m)
		}

		// S01 must NEVER match OVA / SP01 special files or 第二季 / 2nd Season files!
		nonS1Pool := []Cloud115File{
			{FileID: "fid_ova", Name: "测试番剧 - OVA1.mkv", SizeBytes: 1_000_000_000, VideoDefinition: 3},
			{FileID: "fid_sp", Name: "测试番剧 - SP01.mkv", SizeBytes: 1_000_000_000, VideoDefinition: 3},
			{FileID: "fid_s2_cn", Name: "测试番剧 第二季 第01集.mkv", SizeBytes: 1_000_000_000, VideoDefinition: 3},
			{FileID: "fid_s2_ord", Name: "测试番剧 2nd Season EP01.mkv", SizeBytes: 1_000_000_000, VideoDefinition: 3},
		}
		if m := pickBestCloud115FileMatch(s1, nonS1Pool); m != nil {
			t.Fatalf("S01 must NEVER cross-match OVA/SP/第二季/2nd Season, got %+v", m)
		}
		// Meanwhile S02 matches "测试番剧 第二季 第01集.mkv" and S00 matches "测试番剧 - OVA1.mkv" cleanly!
		if m := pickBestCloud115FileMatch(s2, nonS1Pool); m == nil || (m.FileID != "fid_s2_cn" && m.FileID != "fid_s2_ord") {
			t.Fatalf("expected S02 to match Chinese/ordinal season 2 file, got %+v", m)
		}
		if m := pickBestCloud115FileMatch(s0, nonS1Pool); m == nil || (m.FileID != "fid_ova" && m.FileID != "fid_sp") {
			t.Fatalf("expected S00 to match OVA/SP file, got %+v", m)
		}
	})

	t.Run("orphan_cache_collision_pruned_without_destroying_live_item", func(t *testing.T) {
		mgr := openTestDB(t)
		svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
		if err := svc.EnsureSchema(ctx); err != nil {
			t.Fatalf("EnsureSchema: %v", err)
		}

		// Live reorganized item in refiner_items:
		liveItem := RefinerItem{
			ItemID:         "new-reorg-id",
			Title:          "ReorganizedMovie",
			MediaType:      "Movie",
			FilePath:       "外语电影/ReorganizedMovie (2024) {tmdbid=500001}/ReorganizedMovie.2024.mkv",
			Cloud115FileID: "fid_synthetic_reorg_1",
			Resolution:     "2160p",
			SizeBytes:      15_000_000_000,
			Score:          100,
		}
		if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{liveItem}); err != nil {
			t.Fatalf("UpsertRefinerItems: %v", err)
		}

		// Insert a stale dead-orphan cache row from pre-reorganization (old item_id + old path, same fid)
		// alongside the live item's cache row:
		_, err := mgr.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO refiner_probe_cache (cache_key, item_id, file_path, path_key, cloud115_file_id, pick_code, resolution, score, probe_source, probed_at)
			VALUES
				('id:old-deleted-id', 'old-deleted-id', '外语电影/OldFolder/ReorganizedMovie.mkv', '外语电影/oldfolder/reorganizedmovie', 'fid_synthetic_reorg_1', 'synthetic_pc_reorg_1', '2160p', 100, '115_header', '2026-01-01T00:00:00Z'),
				('id:new-reorg-id', 'new-reorg-id', ?, ?, 'fid_synthetic_reorg_1', 'synthetic_pc_reorg_1', '2160p', 100, '115_header', '2026-01-02T00:00:00Z')
		`, liveItem.FilePath, normalizeProbePathKey(liveItem.FilePath))
		if err != nil {
			t.Fatalf("seed cache rows: %v", err)
		}

		inv, cross := svc.store.CountDirtyRefinerProbeCache(ctx)
		if inv != 0 || cross != 1 {
			t.Fatalf("expected only the 1 dead orphan row counted dirty, got invalid=%d cross=%d", inv, cross)
		}

		cleanRes, err := svc.store.PurgeInvalidRefinerProbeCache(ctx)
		if err != nil {
			t.Fatalf("PurgeInvalidRefinerProbeCache: %v", err)
		}
		if cleanRes.RemovedCrossMatched != 1 || cleanRes.ResetCrossMatchedItems != 0 || cleanRes.RemainingCache != 1 {
			t.Fatalf("expected dead orphan removed while preserving 1 live item & cache, got %+v", cleanRes)
		}

		afterItem, err := svc.store.GetRefinerItem(ctx, "new-reorg-id")
		if err != nil || afterItem.Resolution != "2160p" || afterItem.Cloud115FileID != "fid_synthetic_reorg_1" {
			t.Fatalf("live item must stay 2160p intact after orphan cleanup, got %+v err=%v", afterItem, err)
		}
		invAfter, crossAfter := svc.store.CountDirtyRefinerProbeCache(ctx)
		if invAfter != 0 || crossAfter != 0 {
			t.Fatalf("expected 0 dirty/cross-matched cache after cleanup, got invalid=%d cross=%d", invAfter, crossAfter)
		}
	})
}

func TestDetectResolutionHDHintAndHeaderProbePriority(t *testing.T) {
	// 1. Substring "hd" inside TrueHD / DTS-HD / HD-MA / HD.Remaster / Watchdogs must NOT fake 720p.
	for _, name := range []string{
		"Untranscoded.Movie.2024.HEVC.TrueHD.7.1.DTS-HD.MA.mkv",
		"Watchdogs.2014.HEVC.mkv",
		"Show.HD.Remaster.S01E01.mkv",
		"Movie.DTS-HD.HRA.mkv",
		"Movie.HD.Audio.mkv",
	} {
		if got, _ := detectResolution(0, 0, name); got != "unknown" {
			t.Fatalf("detectResolution(%q) = %q, want unknown", name, got)
		}
	}
	if got, _ := detectResolution(0, 0, "Movie.2024.HD.mkv"); got != "720p" {
		t.Fatalf("standalone HD tag must still map to 720p, got %q", got)
	}

	// Build a real 3840x2160 HEVC MKV payload for container header verification.
	var mkvBuf bytes.Buffer
	mkvBuf.Write(buildSynthMKVHeader())
	mkvBuf.Write(ebmlElem(mkvIDSegment, ebmlElem(mkvIDTracks, buildSynthMKVTrackEntry(synthMKVTrackSpec{
		trackType: 1,
		codecID:   "V_MPEGH/ISO/HEVC",
		pixelW:    3840,
		pixelH:    2160,
	}))))
	mkvBuf.Write(make([]byte, 16*1024))
	mkvBytes := mkvBuf.Bytes()

	ctx := context.Background()

	// 2. Even when the filename contains TrueHD/DTS-HD OR a mislabeled "1080p.HEVC" tag,
	// untranscoded 0x0 ("原画") from /files/video must NOT be short-circuited by filename hints;
	// it must run 115_header and resolve the real 2160p container resolution!
	for _, tc := range []struct {
		name     string
		fileName string
	}{
		{
			name:     "truehd_dtshd_untranscoded_uses_115_header",
			fileName: "Untranscoded.Movie.2024.HEVC.TrueHD.7.1.DTS-HD.MA.mkv",
		},
		{
			name:     "mislabeled_1080p_hevc_filename_overridden_by_115_header",
			fileName: "Untranscoded.Movie.2024.1080p.HEVC.mkv",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cdnRangeHits atomic.Int32
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/files/get_info":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"state": true,
						"data": []map[string]any{{
							"fid":       "fid_priority_1",
							"pid":       "cid_priority_1",
							"n":         tc.fileName,
							"pc":        "synthetic_pc_prio",
							"s":         len(mkvBytes),
							"play_long": 5400,
						}},
					})
				case "/files/video":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"state":           true,
						"file_name":       tc.fileName,
						"file_size":       len(mkvBytes),
						"play_long":       5400,
						"width":           0,
						"height":          0,
						"definition":      100,
						"definition_list": map[string]any{"100": "原画"},
					})
				case "/app/chrome/downurl":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"state": true,
						"data": map[string]any{
							"fid_priority_1": map[string]any{
								"file_name": tc.fileName,
								"file_size": fmt.Sprintf("%d", len(mkvBytes)),
								"pick_code": "synthetic_pc_prio",
								"url":       map[string]any{"url": srv.URL + "/cdn/movie.mkv"},
							},
						},
					})
				case "/cdn/movie.mkv":
					cdnRangeHits.Add(1)
					var start, end int
					_, _ = fmt.Sscanf(r.Header.Get("Range"), "bytes=%d-%d", &start, &end)
					if end >= len(mkvBytes) {
						end = len(mkvBytes) - 1
					}
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(mkvBytes)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(mkvBytes[start : end+1])
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			c115Client, err := cloud115.NewClientWithOptions(cloud115.Options{
				Cookie:  "UID=synthetic_u; CID=synthetic_c; SEID=synthetic_s",
				BaseURL: srv.URL,
			})
			if err != nil {
				t.Fatalf("NewClientWithOptions: %v", err)
			}

			svc := NewService(
				WithCloud115Client(&realGatewayProbeAdapter{c: c115Client}),
				WithLocalProbeRoots(filepath.Join(t.TempDir(), "unmounted")),
			)
			item := RefinerItem{
				ItemID:         "prio-item-" + tc.name,
				Title:          "Untranscoded Movie",
				MediaType:      "Movie",
				FilePath:       "外语电影/Untranscoded Movie (2024)/" + tc.fileName,
				Cloud115FileID: "fid_priority_1",
				Resolution:     "unknown",
				CurrentQuality: "unknown",
				Score:          25,
			}
			_ = svc.store.UpsertRefinerItems(ctx, []RefinerItem{item})

			out, err := svc.probeSingleRefinerItem(ctx, item, DefaultRefinerConfig())
			if err != nil {
				t.Fatalf("probeSingleRefinerItem: %v", err)
			}
			if out.Source != "115_header" || out.Item.Resolution != "2160p" || out.Item.VideoCodec != "hevc" || cdnRangeHits.Load() == 0 {
				t.Fatalf("expected 115_header 2160p hevc, got source=%q res=%q codec=%q rangeHits=%d",
					out.Source, out.Item.Resolution, out.Item.VideoCodec, cdnRangeHits.Load())
			}
		})
	}

	// 3. When mounted locally, local_header MUST also run before filename guessing (even on "1080p.HEVC" mislabeled name).
	t.Run("local_header_overrides_mislabeled_1080p_hevc_filename_with_zero_115_qps", func(t *testing.T) {
		mountRoot := t.TempDir()
		relPath := "外语电影/Untranscoded Movie (2024)/Untranscoded.Movie.2024.1080p.HEVC.TrueHD.mkv"
		fullPath := filepath.Join(mountRoot, filepath.FromSlash(relPath))
		if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(fullPath, mkvBytes, 0o644); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}

		c115MustNotRun := &dynamicCloud115Stub{
			searchFn: func(context.Context, string, string) ([]Cloud115File, error) {
				t.Fatal("local_header must not call 115 SearchFiles")
				return nil, nil
			},
			videoFn: func(context.Context, string) (*Cloud115VideoInfo, error) {
				t.Fatal("local_header must not call 115 GetVideoPlayInfo")
				return nil, nil
			},
		}
		svc := NewService(WithCloud115Client(c115MustNotRun), WithLocalProbeRoots(mountRoot))
		item := RefinerItem{
			ItemID:         "local-prio-1",
			Title:          "Untranscoded Movie",
			MediaType:      "Movie",
			FilePath:       relPath,
			Resolution:     "unknown",
			CurrentQuality: "unknown",
			Score:          25,
		}
		_ = svc.store.UpsertRefinerItems(ctx, []RefinerItem{item})

		out, err := svc.probeSingleRefinerItem(ctx, item, DefaultRefinerConfig())
		if err != nil {
			t.Fatalf("probeSingleRefinerItem local_header: %v", err)
		}
		if out.Source != "local_header" || out.UsedCloud115 || out.Item.Resolution != "2160p" || out.Item.VideoCodec != "hevc" {
			t.Fatalf("expected zero-QPS local_header 2160p hevc, got %+v", out)
		}
	})
}

func TestExtractWorkTitleFromPathRootlessAndCategoryGuards(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{
			path: "NEW GAME! (2016) {tmdbid=67012}/Season 1/NEW GAME!.2016.S01E05.mkv",
			want: "NEW GAME!",
		},
		{
			path: "NEW GAME! (2016) {tmdbid=67012}/Season 1",
			want: "NEW GAME!",
		},
		{
			path: "Ghost in the Shell! (1995) [tmdbid=9323]/BDMV/STREAM/00001.m2ts",
			want: "Ghost in the Shell!",
		},
		{
			path: "1917 (2019)/CD1/1917.CD1.mkv",
			want: "1917",
		},
		{
			path: "动漫/NEW GAME! (2016) {tmdbid=67012}/Season 1/NEW GAME!.2016.S01E05.mkv",
			want: "NEW GAME!",
		},
		{
			path: "/media/115/动漫/NEW GAME! (2016)/Season 1/01.mkv",
			want: "NEW GAME!",
		},
		{
			path: "动漫/Season 1/01.mkv",
			want: "",
		},
		{
			path: "/media/Season 1/01.mkv",
			want: "",
		},
	}

	for _, tc := range cases {
		if got := extractWorkTitleFromPath(tc.path); got != tc.want {
			t.Fatalf("extractWorkTitleFromPath(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}
