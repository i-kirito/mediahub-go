package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"mediahub-go/internal/domain/resources"
)

type stubCloud115NativeProbe struct {
	searchHits  []Cloud115File
	videoInfo   map[string]*Cloud115VideoInfo
	searchCalls int
	videoCalls  int
}

func (s *stubCloud115NativeProbe) Configured() bool                       { return true }
func (s *stubCloud115NativeProbe) AcquireBatchSlot(context.Context) error { return nil }
func (s *stubCloud115NativeProbe) ListFolders(context.Context, string) ([]Cloud115Folder, error) {
	return nil, nil
}
func (s *stubCloud115NativeProbe) MoveFile(context.Context, string, string) error { return nil }
func (s *stubCloud115NativeProbe) DeleteFile(context.Context, string) error       { return nil }
func (s *stubCloud115NativeProbe) UploadFile(context.Context, Cloud115UploadRequest) (*Cloud115UploadResult, error) {
	return nil, nil
}
func (s *stubCloud115NativeProbe) SearchFiles(_ context.Context, _ string, _ string) ([]Cloud115File, error) {
	s.searchCalls++
	return s.searchHits, nil
}
func (s *stubCloud115NativeProbe) GetVideoPlayInfo(_ context.Context, pickCode string) (*Cloud115VideoInfo, error) {
	s.videoCalls++
	return s.videoInfo[pickCode], nil
}

func TestRefinerNative115ProbeEnrichesUnknownItem(t *testing.T) {
	c115 := &stubCloud115NativeProbe{
		searchHits: []Cloud115File{
			{
				FileID:          "fid-9001",
				ParentCID:       "cid-700",
				Name:            "Dune.2021.2160p.WEB-DL.HEVC.DV.mkv",
				PickCode:        "abc123pickcode",
				SizeBytes:       24_000_000_000,
				VideoDefinition: 5,
				PlayLong:        9300,
			},
		},
		videoInfo: map[string]*Cloud115VideoInfo{
			"abc123pickcode": {
				PickCode:        "abc123pickcode",
				FileName:        "Dune.2021.2160p.WEB-DL.HEVC.DV.mkv",
				FileSize:        24_000_000_000,
				Width:           3840,
				Height:          2160,
				PlayLong:        9300,
				VideoDefinition: 5,
				VideoCodec:      "hevc",
				HasHDR:          true,
				HasDoVi:         true,
			},
		},
	}

	svc := NewService(WithCloud115Client(c115))
	ctx := context.Background()
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{
			ItemID:         "item-dune-1",
			Title:          "Dune",
			MediaType:      "Movie",
			LibraryName:    "外语电影",
			TMDBID:         "438631",
			FilePath:       "外语电影/Dune (2021) {tmdbid=438631}/Dune.2021.strm",
			IsSTRM:         true,
			Resolution:     "unknown",
			CurrentQuality: "unknown",
			TargetQuality:  "2160p",
			Score:          25,
		},
	}); err != nil {
		t.Fatalf("seed refiner item: %v", err)
	}

	r := chi.NewRouter()
	svc.MountRefinerCompatRoutes(r)

	req := httptest.NewRequest(http.MethodPost, "/api/refiner/items/item-dune-1/probe", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			Probed       bool   `json:"probed"`
			Source       string `json:"source"`
			Resolution   string `json:"resolution"`
			VideoCodec   string `json:"video_codec"`
			VideoRange   string `json:"video_range"`
			SizeBytes    int64  `json:"size_bytes"`
			QualityScore int    `json:"quality_score"`
			IsAnomaly    bool   `json:"is_anomaly"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Data.Probed || resp.Data.Source != "115_video" {
		t.Fatalf("expected 115_video probe success, got %+v", resp.Data)
	}
	if resp.Data.Resolution != "2160p" || resp.Data.VideoCodec != "hevc" || resp.Data.VideoRange != "Dolby Vision" || resp.Data.SizeBytes != 24_000_000_000 || resp.Data.IsAnomaly {
		t.Fatalf("unexpected enriched metadata: %+v", resp.Data)
	}
	if resp.Data.QualityScore != 100 {
		t.Fatalf("expected upgraded clamped score == 100, got %d", resp.Data.QualityScore)
	}
	if c115.searchCalls != 1 || c115.videoCalls != 1 {
		t.Fatalf("expected 1 search + 1 video call, got search=%d video=%d", c115.searchCalls, c115.videoCalls)
	}

	persisted, err := svc.store.GetRefinerItem(ctx, "item-dune-1")
	if err != nil {
		t.Fatalf("GetRefinerItem: %v", err)
	}
	if persisted.Cloud115FileID != "fid-9001" || persisted.Cloud115CID != "cid-700" || persisted.Resolution != "2160p" {
		t.Fatalf("persisted item not updated: %+v", persisted)
	}
}

func TestRefinerFourSourceSearchAndNativeTransferRoute(t *testing.T) {
	svc := NewService()
	ctx := context.Background()
	_ = svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{
			ItemID:     "ep-1",
			Title:      "全领域异常解决室",
			MediaType:  "Episode",
			TMDBID:     "261792",
			FilePath:   "日韩剧/全领域异常解决室 (2024) {tmdbid=261792}/Season 1/S01E01.strm",
			Resolution: "unknown",
			Score:      25,
		},
	})
	svc.AttachResourceRouter(&resources.MultiSourceRouter{
		HDHive: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			return []map[string]any{{"title": q.Title + " 4K HDR", "slug": "hd-slug-1", "resolution": "2160p", "pan_type": "115"}}, nil
		},
		Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			return []map[string]any{{"title": q.Title + " 1080p", "slug": "aiying:ay-1", "pan_type": "115"}}, nil
		},
		HHKan: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			return []map[string]any{{"title": q.Title + " 2160p", "slug": "hhkan:m1", "magnet": "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}}, nil
		},
		TG: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			return []map[string]any{{"title": q.Title + " 115 合集", "share_url": "https://115cdn.com/s/sw123456789"}}, nil
		},
	}, nil)

	var captured RefinerNativeTransferRequest
	svc.AttachRefinerNativeTransfer(func(_ context.Context, req RefinerNativeTransferRequest) (RefinerTransferResult, error) {
		captured = req
		return RefinerTransferResult{
			Provider:     req.Provider,
			TargetCID:    "cid-tmdb-anchor",
			CategoryLeaf: "剧集",
			TMDBFolder:   "全领域异常解决室 (2024) {tmdbid=261792}",
			Message:      "已转存至 115（剧集 / 全领域异常解决室 (2024) {tmdbid=261792}）",
		}, nil
	})

	r := chi.NewRouter()
	svc.MountRefinerCompatRoutes(r)

	// 1. 4-source search returns all 4 providers normalized.
	sReq := httptest.NewRequest(http.MethodGet, "/api/refiner/search/all?keyword=全领域异常解决室&emby_id=ep-1", nil)
	sRec := httptest.NewRecorder()
	r.ServeHTTP(sRec, sReq)
	if sRec.Code != http.StatusOK {
		t.Fatalf("search status=%d body=%s", sRec.Code, sRec.Body.String())
	}
	var sResp struct {
		Status         string           `json:"status"`
		TMDBID         int              `json:"tmdb_id"`
		MediaType      string           `json:"media_type"`
		ProviderCounts map[string]int   `json:"provider_counts"`
		Data           []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(sRec.Body.Bytes(), &sResp); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	if sResp.TMDBID != 261792 || sResp.MediaType != "tv" || len(sResp.Data) != 4 {
		t.Fatalf("unexpected 4-source search response: %+v", sResp)
	}

	// 2. Native transfer enriches TMDB / Year / MediaType from emby_id automatically.
	bodyBytes, _ := json.Marshal(map[string]any{
		"emby_id":   "ep-1",
		"provider":  "tg_monitor",
		"share_url": "https://115cdn.com/s/sw123456789",
	})
	tReq := httptest.NewRequest(http.MethodPost, "/api/refiner/download/transfer", bytes.NewReader(bodyBytes))
	tRec := httptest.NewRecorder()
	r.ServeHTTP(tRec, tReq)
	if tRec.Code != http.StatusOK {
		t.Fatalf("transfer status=%d body=%s", tRec.Code, tRec.Body.String())
	}
	if captured.Provider != "tg_monitor" || captured.TMDBID != 261792 || captured.Year != "2024" || captured.MediaType != "tv" {
		t.Fatalf("unexpected native transfer context: %+v", captured)
	}
}

func TestRefinerFBZCloud115DirectUpgradeSkipsCMSAndSTRM(t *testing.T) {
	c115 := &stubCloud115NativeProbe{}
	svc := NewService(WithCloud115Client(c115), WithMediaServerStyle("fbz"))
	ctx := context.Background()

	// Enable FBZ native takeover explicitly (requires BOTH server=fbz AND fbz_native_takeover=true).
	cfg := DefaultRefinerConfig()
	cfg.FBZNativeTakeover = true
	if _, err := svc.SaveRefinerConfig(ctx, cfg); err != nil {
		t.Fatalf("SaveRefinerConfig: %v", err)
	}

	// Seed an FBZ native cloud115 item (real .mp4 path, IsSTRM=false, StorageCloud115Direct).
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{
			ItemID:         "fbz-cloud-movie-1",
			Title:          "10间敢死队",
			MediaType:      "Movie",
			LibraryName:    "华语电影",
			FilePath:       "华语电影/10间敢死队 (2026) {tmdbid=1492501}/10间敢死队 (2026) - 1080p.mp4",
			IsSTRM:         false,
			StorageType:    StorageCloud115Direct,
			Cloud115FileID: "old-fid-1",
			Cloud115CID:    "cid-cn-movies",
			Resolution:     "1080p",
			CurrentQuality: "1080p",
			TargetQuality:  "2160p",
			Score:          83,
		},
	}); err != nil {
		t.Fatalf("seed item: %v", err)
	}

	plan, err := svc.CreateRefinerPlan(ctx, CreateRefinerPlanRequest{
		ItemID: "fbz-cloud-movie-1",
		Candidate: &RefinerCandidate{
			Cloud115FileID: "new-4k-fid-2",
			TargetCID:      "cid-cn-movies",
		},
	})
	if err != nil {
		t.Fatalf("CreateRefinerPlan: %v", err)
	}
	if plan.StorageType != StorageCloud115Direct || plan.IsSTRM {
		t.Fatalf("expected cloud115_direct non-STRM plan, got storage=%s is_strm=%v", plan.StorageType, plan.IsSTRM)
	}

	dry := false
	// Execute with NO CMS client configured — must succeed directly on 115 without requiring CMS/STRM.
	res, err := svc.ExecuteRefinerPlan(ctx, plan.ID, RefinerExecuteRequest{
		DryRun:  &dry,
		Confirm: true,
	})
	if err != nil {
		t.Fatalf("ExecuteRefinerPlan for FBZ cloud115_direct failed: %v", err)
	}
	if res.STRMRebuilt || res.Plan.Status != PlanStatusCompleted {
		t.Fatalf("expected completed without STRM rebuild, got strm=%v status=%s steps=%v", res.STRMRebuilt, res.Plan.Status, res.Steps)
	}
}

func TestRefinerFBZNativeGateFallsBackToSTRM(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name             string
		serverStyle      string
		takeoverEnabled  bool
		itemIsSTRM       bool
		itemStorage      string
		wantSkipSTRM     bool
		wantActiveHealth bool
		wantRequireCMS   bool
	}{
		{
			name:             "emby_server_even_with_takeover_true_falls_back_to_strm",
			serverStyle:      "emby",
			takeoverEnabled:  true,
			itemIsSTRM:       false,
			itemStorage:      StorageCloud115Direct,
			wantSkipSTRM:     false,
			wantActiveHealth: false,
			wantRequireCMS:   true,
		},
		{
			name:             "fbz_server_with_takeover_false_falls_back_to_strm",
			serverStyle:      "fbz",
			takeoverEnabled:  false,
			itemIsSTRM:       false,
			itemStorage:      StorageCloud115Direct,
			wantSkipSTRM:     false,
			wantActiveHealth: false,
			wantRequireCMS:   true,
		},
		{
			name:             "fbz_server_with_takeover_true_but_strm_item_falls_back_to_strm",
			serverStyle:      "fbz",
			takeoverEnabled:  true,
			itemIsSTRM:       true,
			itemStorage:      StorageCloud115STRM,
			wantSkipSTRM:     false,
			wantActiveHealth: true,
			wantRequireCMS:   true,
		},
		{
			name:             "fbz_server_with_takeover_true_and_cloud115_direct_skips_strm",
			serverStyle:      "fbz",
			takeoverEnabled:  true,
			itemIsSTRM:       false,
			itemStorage:      StorageCloud115Direct,
			wantSkipSTRM:     true,
			wantActiveHealth: true,
			wantRequireCMS:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c115 := &stubCloud115NativeProbe{}
			svc := NewService(WithCloud115Client(c115), WithMediaServerStyle(tc.serverStyle))
			cfg := DefaultRefinerConfig()
			cfg.FBZNativeTakeover = tc.takeoverEnabled
			if _, err := svc.SaveRefinerConfig(ctx, cfg); err != nil {
				t.Fatalf("SaveRefinerConfig: %v", err)
			}

			health, err := svc.GetRefinerHealth(ctx)
			if err != nil {
				t.Fatalf("GetRefinerHealth: %v", err)
			}
			if health.FBZNativeActive != tc.wantActiveHealth {
				t.Fatalf("FBZNativeActive=%v want %v (health=%+v)", health.FBZNativeActive, tc.wantActiveHealth, health)
			}

			filePath := "华语电影/Test (2026) {tmdbid=100}/Test.mp4"
			if tc.itemIsSTRM {
				filePath = "麻豆/Test (2026)/Test.strm"
			}
			_ = svc.store.UpsertRefinerItems(ctx, []RefinerItem{
				{
					ItemID:         "item-1",
					Title:          "Test",
					MediaType:      "Movie",
					FilePath:       filePath,
					IsSTRM:         tc.itemIsSTRM,
					StorageType:    tc.itemStorage,
					Cloud115FileID: "old-fid",
					Cloud115CID:    "cid-1",
					Resolution:     "1080p",
					CurrentQuality: "1080p",
					TargetQuality:  "2160p",
					Score:          75,
				},
			})

			// 1. Verify ExecuteRefinerPlan requires CMS whenever FBZ native gate is not met.
			plan, err := svc.CreateRefinerPlan(ctx, CreateRefinerPlanRequest{
				ItemID:    "item-1",
				Candidate: &RefinerCandidate{Cloud115FileID: "new-fid", TargetCID: "cid-1"},
			})
			if err != nil {
				t.Fatalf("CreateRefinerPlan: %v", err)
			}
			dry := false
			_, execErr := svc.ExecuteRefinerPlan(ctx, plan.ID, RefinerExecuteRequest{DryRun: &dry, Confirm: true})
			if tc.wantRequireCMS && execErr == nil {
				t.Fatalf("expected CMS dependency error in STRM fallback mode, got nil")
			}
			if !tc.wantRequireCMS && execErr != nil {
				t.Fatalf("expected FBZ native execution without CMS, got err=%v", execErr)
			}

			// 2. Verify /api/refiner/download/transfer sets SkipSTRMRebuild accurately.
			var gotSkip bool
			svc.AttachRefinerNativeTransfer(func(_ context.Context, req RefinerNativeTransferRequest) (RefinerTransferResult, error) {
				gotSkip = req.SkipSTRMRebuild
				return RefinerTransferResult{Provider: req.Provider, StrmRebuilt: !req.SkipSTRMRebuild, Message: "ok"}, nil
			})
			r := chi.NewRouter()
			svc.MountRefinerCompatRoutes(r)
			body, _ := json.Marshal(map[string]any{
				"emby_id":    "item-1",
				"provider":   "hdhive",
				"slug":       "slug-1",
				"media_type": "movie",
			})
			req := httptest.NewRequest(http.MethodPost, "/api/refiner/download/transfer", bytes.NewReader(body))
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("transfer status=%d body=%s", rec.Code, rec.Body.String())
			}
			if gotSkip != tc.wantSkipSTRM {
				t.Fatalf("SkipSTRMRebuild=%v want %v", gotSkip, tc.wantSkipSTRM)
			}
		})
	}
}

func TestRefinerProbeCachePersistsAcrossRescanAndInvalidatesOnWebhook(t *testing.T) {
	c115 := &stubCloud115NativeProbe{
		searchHits: []Cloud115File{
			{
				FileID:          "fid-cache-1",
				ParentCID:       "cid-cache-1",
				Name:            "Interstellar.2014.2160p.HEVC.DV.mkv",
				PickCode:        "pc-cache-1",
				SizeBytes:       30_000_000_000,
				VideoDefinition: 5,
				PlayLong:        10140,
			},
		},
		videoInfo: map[string]*Cloud115VideoInfo{
			"pc-cache-1": {
				PickCode:        "pc-cache-1",
				FileName:        "Interstellar.2014.2160p.HEVC.DV.mkv",
				FileSize:        30_000_000_000,
				Width:           3840,
				Height:          2160,
				PlayLong:        10140,
				VideoDefinition: 5,
				VideoCodec:      "hevc",
				HasHDR:          true,
				HasDoVi:         true,
			},
		},
	}

	svc := NewService(WithCloud115Client(c115))
	ctx := context.Background()
	seed := RefinerItem{
		ItemID:         "old-strm-uuid-1",
		Title:          "Interstellar",
		MediaType:      "Movie",
		LibraryName:    "外语电影",
		FilePath:       "外语电影/Interstellar (2014) {tmdbid=157336}/Interstellar.2014.strm",
		IsSTRM:         true,
		StorageType:    StorageCloud115STRM,
		Resolution:     "unknown",
		CurrentQuality: "unknown",
		TargetQuality:  "2160p",
		Score:          25,
	}
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{seed}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	r := chi.NewRouter()
	svc.MountRefinerCompatRoutes(r)

	// 1. First probe calls 115 once and persists cache.
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/api/refiner/items/old-strm-uuid-1/probe", nil))
	if rec1.Code != http.StatusOK || c115.searchCalls != 1 || c115.videoCalls != 1 {
		t.Fatalf("first probe status=%d search=%d video=%d body=%s", rec1.Code, c115.searchCalls, c115.videoCalls, rec1.Body.String())
	}

	// 2. Second probe hits persistent cache with ZERO additional 115 calls!
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/refiner/items/old-strm-uuid-1/probe", nil))
	if rec2.Code != http.StatusOK || c115.searchCalls != 1 || c115.videoCalls != 1 {
		t.Fatalf("second probe should hit cache (0 new calls), got status=%d search=%d video=%d", rec2.Code, c115.searchCalls, c115.videoCalls)
	}
	var resp2 struct {
		Data struct {
			CacheHit bool   `json:"cache_hit"`
			Source   string `json:"source"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if !resp2.Data.CacheHit || resp2.Data.Source != "cache" {
		t.Fatalf("expected cache_hit=true source=cache, got %+v", resp2.Data)
	}

	// 3. Full rescan (even switching .strm -> .mkv with new FBZ UUID!) preserves cached 115 quality.
	if err := svc.store.ReplaceRefinerItems(ctx, []RefinerItem{
		{
			ItemID:         "new-fbz-uuid-2",
			Title:          "Interstellar",
			MediaType:      "Movie",
			LibraryName:    "外语电影",
			FilePath:       "外语电影/Interstellar (2014) {tmdbid=157336}/Interstellar.2014.mkv",
			IsSTRM:         false,
			StorageType:    StorageCloud115Direct,
			Resolution:     "unknown",
			CurrentQuality: "unknown",
			TargetQuality:  "2160p",
			Score:          25,
		},
	}); err != nil {
		t.Fatalf("ReplaceRefinerItems: %v", err)
	}
	afterScan, err := svc.store.GetRefinerItem(ctx, "new-fbz-uuid-2")
	if err != nil {
		t.Fatalf("GetRefinerItem after scan: %v", err)
	}
	if afterScan.Resolution != "2160p" || afterScan.VideoCodec != "hevc" || !afterScan.HasDoVi || afterScan.SizeBytes != 30_000_000_000 || afterScan.Cloud115FileID != "fid-cache-1" {
		t.Fatalf("expected rescan to preserve cached probe metadata via path_key, got %+v", afterScan)
	}

	// 4. Webhook library.new / wash invalidates the probe cache for that item so next probe re-fetches!
	svc.HandleRefinerWebhookEvent(ctx, RefinerWebhookEvent{
		EventType: "library.new",
		ItemID:    "new-fbz-uuid-2",
		Path:      "外语电影/Interstellar (2014) {tmdbid=157336}/Interstellar.2014.mkv",
	})
	if cnt := svc.store.CountRefinerProbeCache(ctx); cnt != 0 {
		t.Fatalf("expected probe cache invalidated by webhook, remaining=%d", cnt)
	}

	// Reset item to unknown to confirm probe actually re-runs after webhook invalidation.
	afterScan.Resolution = "unknown"
	afterScan.VideoCodec = ""
	afterScan.SizeBytes = 0
	afterScan.Cloud115FileID = ""
	_ = svc.store.UpsertRefinerItems(ctx, []RefinerItem{afterScan})

	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, httptest.NewRequest(http.MethodPost, "/api/refiner/items/new-fbz-uuid-2/probe", nil))
	if rec3.Code != http.StatusOK || c115.searchCalls != 2 || c115.videoCalls != 2 {
		t.Fatalf("expected fresh 115 probe after webhook invalidation, got status=%d search=%d video=%d", rec3.Code, c115.searchCalls, c115.videoCalls)
	}
}

type stubEmbySeasonScan struct {
	folders []EmbyLibrary
	items   []EmbyMediaItem
}

func (s *stubEmbySeasonScan) Configured() bool           { return true }
func (s *stubEmbySeasonScan) Ping(context.Context) error { return nil }
func (s *stubEmbySeasonScan) GetVirtualFolders(context.Context) ([]EmbyLibrary, error) {
	return s.folders, nil
}
func (s *stubEmbySeasonScan) ListItems(_ context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	if q.StartIndex > 0 {
		return nil, nil
	}
	var out []EmbyMediaItem
	for _, it := range s.items {
		if q.ParentID != "" && it.LibraryID != q.ParentID && it.SeriesID != q.ParentID {
			continue
		}
		if q.SeriesID != "" && it.SeriesID != q.SeriesID {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}
func (s *stubEmbySeasonScan) GetItemDetail(context.Context, string) (*EmbyMediaItem, error) {
	return nil, ErrNotFound
}
func (s *stubEmbySeasonScan) RefreshItem(context.Context, string) error { return nil }

func TestRefinerAggregatesTVByWholeSeasonAndFixesFalseAnomaly(t *testing.T) {
	embyStub := &stubEmbySeasonScan{
		folders: []EmbyLibrary{
			{ID: "lib-tv", Name: "动漫", IsCloudLibrary: true},
			{ID: "lib-mv", Name: "外语电影", IsCloudLibrary: true},
		},
		items: []EmbyMediaItem{
			// 2 episodes in Season 1 (one 1080p, one 720p -> season bottleneck should be 720p, count=2, summed size)
			{
				ID: "ep-1", Name: "第 1 集", Type: "Episode", LibraryID: "lib-tv", LibraryName: "动漫",
				SeriesID: "series-pk", SeriesName: "宝可梦 地平线", ParentIndexNumber: 1, IndexNumber: 1,
				Path:        "动漫/宝可梦 地平线 (2023) {tmdbid=220150}/Season 1/S01E01.1080p.mkv",
				ProviderIDs: map[string]string{"Tmdb": "9999001"},
				MediaSources: []EmbyMediaSource{{
					Size: 1_000_000_000, StorageProvider: "cloud115",
					Streams: []EmbyMediaStream{{Type: "Video", Width: 1920, Height: 1080, Codec: "hevc"}},
				}},
			},
			{
				ID: "ep-2", Name: "第 2 集", Type: "Episode", LibraryID: "lib-tv", LibraryName: "动漫",
				SeriesID: "series-pk", SeriesName: "宝可梦 地平线", ParentIndexNumber: 1, IndexNumber: 2,
				Path:        "动漫/宝可梦 地平线 (2023) {tmdbid=220150}/Season 1/S01E02.720p.mkv",
				ProviderIDs: map[string]string{"Tmdb": "9999002"},
				MediaSources: []EmbyMediaSource{{
					Size: 600_000_000, StorageProvider: "cloud115",
					Streams: []EmbyMediaStream{{Type: "Video", Width: 1280, Height: 720}}, // empty video_codec must NOT mark anomaly!
				}},
			},
			// 1 episode in Season 2 with 480p in filename (no streams -> recognized as 480p, NOT unknown!)
			{
				ID: "ep-3", Name: "第 1 集", Type: "Episode", LibraryID: "lib-tv", LibraryName: "动漫",
				SeriesID: "series-pk", SeriesName: "宝可梦 地平线", ParentIndexNumber: 2, IndexNumber: 1,
				Path:         "动漫/宝可梦 地平线 (2023) {tmdbid=220150}/Season 2/S02E01 - 480p.mkv",
				MediaSources: []EmbyMediaSource{{Size: 300_000_000, StorageProvider: "cloud115"}},
			},
			// Blu-ray ISO movie (36GB .iso -> recognized as 蓝光目录, NOT unknown anomaly!)
			{
				ID: "mv-iso", Name: "La bohème", Type: "Movie", LibraryID: "lib-mv", LibraryName: "外语电影",
				Path:         "外语电影/Puccini (2018) {tmdbid=548061}/Puccini (2018).iso",
				ProviderIDs:  map[string]string{"Tmdb": "548061"},
				MediaSources: []EmbyMediaSource{{Size: 38_000_000_000, StorageProvider: "cloud115"}},
			},
		},
	}

	svc := NewService(WithEmbyClient(embyStub), WithMediaServerStyle("fbz"))
	ctx := context.Background()
	cfg := DefaultRefinerConfig()
	cfg.FBZNativeTakeover = true
	_, _ = svc.SaveRefinerConfig(ctx, cfg)

	if err := svc.syncRefinerItemsFromEmbyEx(ctx, nil, nil); err != nil {
		t.Fatalf("syncRefinerItemsFromEmbyEx: %v", err)
	}

	items, total, err := svc.store.ListRefinerScanItems(ctx, RefinerScanQuery{MinScore: 0, MaxScore: 1 << 30, Limit: 20})
	if err != nil {
		t.Fatalf("ListRefinerScanItems: %v", err)
	}
	// Expect exactly 3 rows: 1 Movie + 2 Seasons (NOT 4 individual items!)
	if total != 3 || len(items) != 3 {
		t.Fatalf("expected 3 aggregated items (1 movie + 2 seasons), got total=%d items=%+v", total, items)
	}

	byID := make(map[string]RefinerItem, len(items))
	for _, it := range items {
		byID[it.ItemID] = it
	}

	s1, ok := byID["series-pk_s1"]
	if !ok {
		t.Fatalf("missing season 1 row series-pk_s1 in %+v", byID)
	}
	if s1.MediaType != "Season" || s1.SeriesID != "series-pk" || s1.SeasonNumber != 1 || s1.EpisodeCount != 2 {
		t.Fatalf("unexpected season 1 metadata: %+v", s1)
	}
	if s1.TMDBID != "220150" || s1.Resolution != "720p" || s1.SizeBytes != 1_600_000_000 || refinerItemIsAnomaly(s1) {
		t.Fatalf("unexpected season 1 quality/size/anomaly: %+v", s1)
	}

	s2, ok := byID["series-pk_s2"]
	if !ok {
		t.Fatalf("missing season 2 row series-pk_s2")
	}
	if s2.Resolution != "480p" || refinerItemIsAnomaly(s2) {
		t.Fatalf("expected season 2 480p non-anomaly, got %+v", s2)
	}

	mv, ok := byID["mv-iso"]
	if !ok {
		t.Fatalf("missing movie row mv-iso")
	}
	if mv.Resolution != "蓝光目录" || refinerItemIsAnomaly(mv) || mv.StorageType != StorageCloud115Direct {
		t.Fatalf("expected Blu-ray ISO recognized as 蓝光目录 non-anomaly cloud115_direct, got %+v", mv)
	}
}

func TestRefinerScanItemsRanksProbedBeforeUnknown(t *testing.T) {
	svc := NewService()
	ctx := context.Background()
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{ItemID: "0001-unknown", Title: "未探测片", MediaType: "Movie", Resolution: "unknown", Score: 25},
		{ItemID: "0002-720p", Title: "低清片", MediaType: "Movie", Resolution: "720p", Score: 50},
		{ItemID: "0003-480p", Title: "标清片", MediaType: "Movie", Resolution: "480p", Score: 25},
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	items, total, err := svc.store.ListRefinerScanItems(ctx, RefinerScanQuery{MinScore: 0, MaxScore: 1 << 30, Limit: 10})
	if err != nil {
		t.Fatalf("ListRefinerScanItems: %v", err)
	}
	if total != 3 || len(items) != 3 {
		t.Fatalf("expected 3 items, got total=%d len=%d", total, len(items))
	}
	if items[0].ItemID != "0003-480p" || items[1].ItemID != "0002-720p" || items[2].ItemID != "0001-unknown" {
		t.Fatalf("expected probed items ranked before unknown, got order: %s, %s, %s", items[0].ItemID, items[1].ItemID, items[2].ItemID)
	}
}

type dynamicCloud115Stub struct {
	mu         sync.Mutex
	searchFn   func(ctx context.Context, query, cid string) ([]Cloud115File, error)
	videoFn    func(ctx context.Context, pickCode string) (*Cloud115VideoInfo, error)
	searchLog  []string
	videoCalls int
}

func (d *dynamicCloud115Stub) Configured() bool                       { return true }
func (d *dynamicCloud115Stub) AcquireBatchSlot(context.Context) error { return nil }
func (d *dynamicCloud115Stub) ListFolders(context.Context, string) ([]Cloud115Folder, error) {
	return nil, nil
}
func (d *dynamicCloud115Stub) MoveFile(context.Context, string, string) error { return nil }
func (d *dynamicCloud115Stub) DeleteFile(context.Context, string) error       { return nil }
func (d *dynamicCloud115Stub) UploadFile(context.Context, Cloud115UploadRequest) (*Cloud115UploadResult, error) {
	return nil, nil
}
func (d *dynamicCloud115Stub) SearchFiles(ctx context.Context, query string, cid string) ([]Cloud115File, error) {
	d.mu.Lock()
	d.searchLog = append(d.searchLog, query+"@"+cid)
	fn := d.searchFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, query, cid)
	}
	return nil, nil
}
func (d *dynamicCloud115Stub) GetVideoPlayInfo(ctx context.Context, pickCode string) (*Cloud115VideoInfo, error) {
	d.mu.Lock()
	d.videoCalls++
	fn := d.videoFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, pickCode)
	}
	return nil, nil
}

// Bug 1 Regression: Zero name match must NEVER match unrelated 115 videos; Season & Movie matching
// enforces title/season/episode/year rules and supports cleaned-title + directory fallback search.
func TestRefinerProbeBug1StrictMatchingAndFallback(t *testing.T) {
	unrelated := []Cloud115File{
		{
			FileID:          "fid-unrelated-999",
			ParentCID:       "cid-unrelated",
			Name:            "完全无关的热门大片.2024.2160p.HDR.HEVC.mkv",
			PickCode:        "pc-unrelated-999",
			SizeBytes:       25_000_000_000,
			VideoDefinition: 5,
			PlayLong:        7200,
		},
	}

	opm := RefinerItem{
		ItemID:       "series-opm_s1",
		Title:        "一拳超人 · S01",
		MediaType:    "Season",
		SeasonNumber: 1,
		LibraryName:  "动漫",
		FilePath:     "动漫/一拳超人 (2015) {tmdbid=63926}/Season 1/一拳超人 - S01E01.strm",
	}
	chengjia := RefinerItem{
		ItemID:       "series-cj_s1",
		Title:        "成家 · S01",
		MediaType:    "Season",
		SeasonNumber: 1,
		LibraryName:  "国剧",
		FilePath:     "国剧/成家 (2025) {tmdbid=255001}/Season 1/成家 - S01E01.strm",
	}

	// 1. Neither 一拳超人 · S01 nor 成家 · S01 may match an unrelated video even with high vdi & size.
	if m := pickBestCloud115FileMatch(opm, unrelated); m != nil {
		t.Fatalf("expected nil for 一拳超人 · S01 against unrelated video, got %+v", m)
	}
	if m := pickBestCloud115FileMatch(chengjia, unrelated); m != nil {
		t.Fatalf("expected nil for 成家 · S01 against unrelated video, got %+v", m)
	}

	// 2. Season mismatch rejection: S02 high-res must NOT match S01 item; same-title movie without episode rejected.
	seasonCandidates := []Cloud115File{
		{FileID: "fid-s2", Name: "一拳超人.S02E01.2160p.HEVC.mkv", VideoDefinition: 5, SizeBytes: 4_000_000_000},
		{FileID: "fid-mv", Name: "一拳超人.2015.2160p.mkv", VideoDefinition: 5, SizeBytes: 8_000_000_000},
	}
	if m := pickBestCloud115FileMatch(opm, seasonCandidates); m != nil {
		t.Fatalf("expected nil when only S02 or non-episodic movie exists for S01, got %+v", m)
	}
	// Adding valid S01E02 matches cleanly; qualityBonus only breaks ties of equal nameScore.
	seasonCandidates = append(seasonCandidates,
		Cloud115File{FileID: "fid-s1e2-low", Name: "一拳超人.S01E02.720p.mkv", VideoDefinition: 2, SizeBytes: 800_000_000},
		Cloud115File{FileID: "fid-s1e2-hi", Name: "一拳超人.S01E02.1080p.mkv", VideoDefinition: 3, SizeBytes: 1_800_000_000},
	)
	if m := pickBestCloud115FileMatch(opm, seasonCandidates); m == nil || m.FileID != "fid-s1e2-hi" {
		t.Fatalf("expected S01E02 higher-quality tie-break match, got %+v", m)
	}

	// 3. Movie validation: reject year conflict >1yr and reject TV episode S01E01.
	duneMovie := RefinerItem{
		ItemID:    "mv-dune-2021",
		Title:     "Dune",
		MediaType: "Movie",
		FilePath:  "外语电影/Dune (2021) {tmdbid=438631}/Dune.2021.strm",
	}
	movieBad := []Cloud115File{
		{FileID: "fid-1984", Name: "Dune.1984.2160p.BluRay.mkv", VideoDefinition: 5, SizeBytes: 30_000_000_000},
		{FileID: "fid-tv", Name: "Dune.2021.S01E01.2160p.mkv", VideoDefinition: 5, SizeBytes: 5_000_000_000},
	}
	if m := pickBestCloud115FileMatch(duneMovie, movieBad); m != nil {
		t.Fatalf("expected nil for year-mismatched 1984 movie and TV episode, got %+v", m)
	}

	// 4. Cleaned-title fallback search for punctuated Movie stem.
	c115Punct := &dynamicCloud115Stub{
		searchFn: func(_ context.Context, query, cid string) ([]Cloud115File, error) {
			if query == "沙丘2 2024" || query == "沙丘2 第二部 2024" {
				return []Cloud115File{
					{FileID: "fid-dune2", ParentCID: "cid-d2", Name: "沙丘2.2024.2160p.HEVC.mkv", PickCode: "pc-dune2", VideoDefinition: 5, SizeBytes: 18_000_000_000, PlayLong: 9960},
				}, nil
			}
			return nil, nil
		},
		videoFn: func(_ context.Context, pickCode string) (*Cloud115VideoInfo, error) {
			return &Cloud115VideoInfo{PickCode: pickCode, FileName: "沙丘2.2024.2160p.HEVC.mkv", FileSize: 18_000_000_000, Width: 3840, Height: 2160, PlayLong: 9960, VideoDefinition: 5, VideoCodec: "hevc"}, nil
		},
	}
	svcPunct := NewService(WithCloud115Client(c115Punct))
	ctx := context.Background()
	punctItem := RefinerItem{
		ItemID:         "mv-dune2",
		Title:          "沙丘2",
		MediaType:      "Movie",
		FilePath:       "外语电影/沙丘2 (2024)/沙丘2：第二部 (2024).strm",
		Resolution:     "unknown",
		CurrentQuality: "unknown",
		Score:          25,
	}
	_ = svcPunct.store.UpsertRefinerItems(ctx, []RefinerItem{punctItem})
	outPunct, err := svcPunct.probeSingleRefinerItem(ctx, punctItem, DefaultRefinerConfig())
	if err != nil || !outPunct.Probed || outPunct.Item.Resolution != "2160p" || outPunct.Item.Cloud115FileID != "fid-dune2" {
		t.Fatalf("expected cleaned fallback search to match Dune 2, err=%v out=%+v", err, outPunct)
	}

	// 5. Generic episode stem ("S01E01.strm") skips global "S01E01" search and uses directory fallback into Season 1.
	c115Dir := &dynamicCloud115Stub{
		searchFn: func(_ context.Context, query, cid string) ([]Cloud115File, error) {
			if query == "S01E01" {
				t.Fatalf("must not search generic bare stem S01E01 globally")
			}
			if query == "一拳超人" && cid == "0" {
				return []Cloud115File{
					{CID: "cid-opm-root", Name: "一拳超人 (2015) {tmdbid=63926}", IsDir: true},
				}, nil
			}
			if query == "" && cid == "cid-opm-root" {
				return []Cloud115File{
					{CID: "cid-opm-s1", Name: "Season 1", IsDir: true},
					{CID: "cid-opm-s2", Name: "Season 2", IsDir: true},
				}, nil
			}
			if query == "" && cid == "cid-opm-s1" {
				return []Cloud115File{
					{FileID: "fid-opm-s1e1", ParentCID: "cid-opm-s1", Name: "S01E01.mkv", PickCode: "pc-opm-s1e1", VideoDefinition: 3, SizeBytes: 1_500_000_000, PlayLong: 1440},
				}, nil
			}
			return nil, nil
		},
		videoFn: func(_ context.Context, pickCode string) (*Cloud115VideoInfo, error) {
			return &Cloud115VideoInfo{PickCode: pickCode, FileName: "S01E01.mkv", FileSize: 1_500_000_000, Width: 1920, Height: 1080, PlayLong: 1440, VideoDefinition: 3, VideoCodec: "hevc"}, nil
		},
	}
	svcDir := NewService(WithCloud115Client(c115Dir))
	genericSeason := RefinerItem{
		ItemID:         "opm_s1",
		Title:          "一拳超人 · S01",
		MediaType:      "Season",
		SeasonNumber:   1,
		TMDBID:         "63926",
		FilePath:       "动漫/一拳超人 (2015) {tmdbid=63926}/Season 1/S01E01.strm",
		Resolution:     "unknown",
		CurrentQuality: "unknown",
		SizeBytes:      18_000_000_000,
		Score:          25,
	}
	_ = svcDir.store.UpsertRefinerItems(ctx, []RefinerItem{genericSeason})
	outDir, err := svcDir.probeSingleRefinerItem(ctx, genericSeason, DefaultRefinerConfig())
	if err != nil || !outDir.Probed || outDir.Item.Resolution != "1080p" || outDir.Item.Cloud115FileID != "fid-opm-s1e1" {
		t.Fatalf("expected directory fallback to resolve Season 1, err=%v out=%+v", err, outDir)
	}
}

// Bug 2 Regression: Failed/unknown probes must NOT write permanent lock cache; legacy unknown
// or illegal-score (>100) cache rows must be ignored and auto-cleaned on probe.
func TestRefinerProbeBug2NoLockOnUnknownAndIgnoresDirtyCache(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	returnValid := false
	c115 := &dynamicCloud115Stub{
		searchFn: func(_ context.Context, query, cid string) ([]Cloud115File, error) {
			if !returnValid {
				// Only unrelated video -> strict match rejects -> resolution stays unknown.
				return []Cloud115File{{FileID: "fid-noise", Name: "无关视频.mkv", VideoDefinition: 5, SizeBytes: 10_000_000_000}}, nil
			}
			return []Cloud115File{{FileID: "fid-cj-1", ParentCID: "cid-cj", Name: "成家.S01E01.1080p.mkv", PickCode: "pc-cj-1", VideoDefinition: 3, SizeBytes: 1_200_000_000, PlayLong: 2700}}, nil
		},
		videoFn: func(_ context.Context, pickCode string) (*Cloud115VideoInfo, error) {
			return &Cloud115VideoInfo{PickCode: pickCode, FileName: "成家.S01E01.1080p.mkv", FileSize: 1_200_000_000, Width: 1920, Height: 1080, PlayLong: 2700, VideoDefinition: 3, VideoCodec: "hevc"}, nil
		},
	}

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithCloud115Client(c115))
	item := RefinerItem{
		ItemID:         "cj_s1",
		Title:          "成家 · S01",
		MediaType:      "Season",
		SeasonNumber:   1,
		FilePath:       "国剧/成家 (2025)/Season 1/成家.S01E01.strm",
		Resolution:     "unknown",
		CurrentQuality: "unknown",
		Score:          25,
	}
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{item}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// 1. First probe finds nothing -> must NOT persist unknown cache.
	out1, err := svc.probeSingleRefinerItem(ctx, item, DefaultRefinerConfig())
	if err != nil || out1.Probed || !refinerItemIsAnomaly(out1.Item) {
		t.Fatalf("expected unresolved first probe, err=%v out=%+v", err, out1)
	}
	var rawCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM refiner_probe_cache`).Scan(&rawCount); err != nil {
		t.Fatalf("count cache: %v", err)
	}
	if rawCount != 0 {
		t.Fatalf("expected 0 cache rows persisted after failed unknown probe, got %d", rawCount)
	}

	// 2. Inject legacy dirty cache rows directly into SQLite (resolution='unknown' and score=109).
	_, err = mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO refiner_probe_cache (cache_key, item_id, file_path, path_key, resolution, score, probe_source, probed_at)
		VALUES ('id:cj_s1', 'cj_s1', ?, ?, 'unknown', 25, 'probed', '2026-01-01T00:00:00Z')
	`, item.FilePath, normalizeProbePathKey(item.FilePath))
	if err != nil {
		t.Fatalf("insert dirty unknown cache: %v", err)
	}
	// LoadRefinerProbeCacheMap must ignore dirty cache rows.
	byID, _, err := svc.store.LoadRefinerProbeCacheMap(ctx)
	if err != nil {
		t.Fatalf("LoadRefinerProbeCacheMap: %v", err)
	}
	if _, exists := byID["cj_s1"]; exists {
		t.Fatalf("expected LoadRefinerProbeCacheMap to skip dirty unknown cache")
	}

	// 3. Now 115 has a real match -> probe must ignore/clean dirty cache and succeed!
	returnValid = true
	out2, err := svc.probeSingleRefinerItem(ctx, item, DefaultRefinerConfig())
	if err != nil || out2.CacheHit || !out2.Probed || out2.Item.Resolution != "1080p" {
		t.Fatalf("expected probe to bypass dirty unknown cache and resolve 1080p, err=%v out=%+v", err, out2)
	}

	// 4. Inject legacy illegal score=109 cache row -> next probe must treat as dirty, not cache hit.
	_, err = mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE refiner_probe_cache SET score = 109 WHERE cache_key = 'id:cj_s1'`)
	if err != nil {
		t.Fatalf("update dirty score: %v", err)
	}
	itemReset := item
	out3, err := svc.probeSingleRefinerItem(ctx, itemReset, DefaultRefinerConfig())
	if err != nil || out3.CacheHit || out3.Item.Score > 100 {
		t.Fatalf("expected illegal score=109 cache to be ignored and re-probed with score<=100, err=%v out=%+v", err, out3)
	}
}

// Bug 3 Regression: Probing a single episode of a Season item must preserve whole-season
// aggregate SizeBytes while calculating Bitrate accurately from the single episode's FileSize.
func TestRefinerProbeBug3PreservesSeasonAggregateSizeBytes(t *testing.T) {
	const (
		wholeSeasonSize = int64(24_000_000_000) // 24 GB across 12 episodes
		singleEpSize    = int64(2_000_000_000)  // 2 GB single episode
		singleEpDur     = 1600.0                // 1600 seconds -> 10 Mbps
	)
	expectedBitrate := int64(float64(singleEpSize*8) / singleEpDur) // 10_000_000 bps

	c115 := &stubCloud115NativeProbe{
		searchHits: []Cloud115File{
			{
				FileID:          "fid-opm-ep1",
				ParentCID:       "cid-opm-s1",
				Name:            "一拳超人.S01E01.1080p.HEVC.mkv",
				PickCode:        "pc-opm-ep1",
				SizeBytes:       singleEpSize,
				VideoDefinition: 3,
				PlayLong:        singleEpDur,
			},
		},
		videoInfo: map[string]*Cloud115VideoInfo{
			"pc-opm-ep1": {
				PickCode:        "pc-opm-ep1",
				FileName:        "一拳超人.S01E01.1080p.HEVC.mkv",
				FileSize:        singleEpSize,
				Width:           1920,
				Height:          1080,
				PlayLong:        singleEpDur,
				VideoDefinition: 3,
				VideoCodec:      "hevc",
			},
		},
	}

	svc := NewService(WithCloud115Client(c115))
	ctx := context.Background()
	season := RefinerItem{
		ItemID:         "series-opm_s1",
		Title:          "一拳超人 · S01",
		MediaType:      "Season",
		SeasonNumber:   1,
		EpisodeCount:   12,
		FilePath:       "动漫/一拳超人 (2015)/Season 1/一拳超人.S01E01.mkv",
		Resolution:     "unknown",
		CurrentQuality: "unknown",
		SizeBytes:      wholeSeasonSize,
		Score:          25,
	}
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{season}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	out, err := svc.probeSingleRefinerItem(ctx, season, DefaultRefinerConfig())
	if err != nil {
		t.Fatalf("probeSingleRefinerItem: %v", err)
	}
	if out.Item.SizeBytes != wholeSeasonSize {
		t.Fatalf("Season aggregate SizeBytes was overwritten! got=%d want=%d", out.Item.SizeBytes, wholeSeasonSize)
	}
	if out.Item.Bitrate != expectedBitrate {
		t.Fatalf("expected single-episode Bitrate=%d, got %d", expectedBitrate, out.Item.Bitrate)
	}
	if out.Item.Resolution != "1080p" || out.Item.VideoCodec != "hevc" {
		t.Fatalf("unexpected probed season quality: %+v", out.Item)
	}

	// Also verify 115_search-only path (no videoInfo) preserves whole-season SizeBytes and computes single-episode Bitrate.
	c115SearchOnly := &stubCloud115NativeProbe{
		searchHits: c115.searchHits,
		videoInfo:  map[string]*Cloud115VideoInfo{},
	}
	svcSearchOnly := NewService(WithCloud115Client(c115SearchOnly))
	_ = svcSearchOnly.store.UpsertRefinerItems(ctx, []RefinerItem{season})
	outSearch, err := svcSearchOnly.probeSingleRefinerItem(ctx, season, DefaultRefinerConfig())
	if err != nil {
		t.Fatalf("search-only probe: %v", err)
	}
	if outSearch.Item.SizeBytes != wholeSeasonSize || outSearch.Item.Bitrate != expectedBitrate {
		t.Fatalf("search-only path corrupted Season size/bitrate: size=%d (want %d) bitrate=%d (want %d)",
			outSearch.Item.SizeBytes, wholeSeasonSize, outSearch.Item.Bitrate, expectedBitrate)
	}
}

// Bug 4 Regression: scoreMediaQuality and all score outputs must strictly clamp to [0, 100].
func TestScoreMediaQualityBug4ClampedTo100(t *testing.T) {
	cases := []struct {
		name      string
		tier      int
		vc, ac    string
		hdr, dovi bool
		chi, ass  bool
		bitrate   int64
		wantMin   int
		wantMax   int
	}{
		{"extreme_4k_dovi_remux", 4, "hevc", "truehd", true, true, true, true, 120_000_000, 100, 100},
		{"high_1080p_dovi_hevc", 3, "hevc", "truehd", true, true, true, true, 40_000_000, 100, 100},
		{"normal_1080p_h264", 3, "h264", "aac", false, false, false, false, 8_000_000, 94, 94},
		{"negative_tier_clamped_zero", -5, "", "", false, false, false, false, 0, 0, 0},
		{"sd_minimal", 1, "", "", false, false, false, false, 0, 25, 25},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scoreMediaQuality(tc.tier, tc.vc, tc.ac, tc.hdr, tc.dovi, tc.chi, tc.ass, tc.bitrate)
			if got < 0 || got > 100 {
				t.Fatalf("scoreMediaQuality out of [0,100]: got %d", got)
			}
			if got < tc.wantMin || got > tc.wantMax {
				t.Fatalf("scoreMediaQuality got %d, want [%d, %d]", got, tc.wantMin, tc.wantMax)
			}
		})
	}

	// Verify /api/refiner/scan/items clamps legacy DB rows with score=109 to 100.
	svc := NewService()
	ctx := context.Background()
	_ = svc.store.UpsertRefinerItems(ctx, []RefinerItem{
		{ItemID: "legacy-109", Title: "Legacy Over100", MediaType: "Movie", Resolution: "2160p", Score: 109},
	})
	r := chi.NewRouter()
	svc.MountRefinerCompatRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/refiner/scan/items?page=1&page_size=10", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Items []struct {
				QualityScore int `json:"quality_score"`
			} `json:"items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if len(resp.Data.Items) != 1 || resp.Data.Items[0].QualityScore != 100 {
		t.Fatalf("expected legacy score 109 clamped to 100 in API response, got %+v", resp.Data.Items)
	}
}

// Bug 5 Regression: Batch probe covers >500 anomalies smoothly, pauses cleanly on 115 rate-limit,
// and safe dirty-cache cleanup removes invalid/cross-matched records without touching valid cache.
func TestRefinerProbeBug5FullBatchRateLimitPauseAndSafeCacheClean(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// Part A: Full batch > 500 anomalies (520 items) completes in one smooth run.
	c115Fast := &dynamicCloud115Stub{
		searchFn: func(_ context.Context, query, cid string) ([]Cloud115File, error) {
			return []Cloud115File{
				{
					FileID:          "fid-" + query,
					ParentCID:       "cid-batch",
					Name:            query + ".1080p.HEVC.mkv",
					PickCode:        "pc-" + query,
					SizeBytes:       2_000_000_000,
					VideoDefinition: 3,
					PlayLong:        3600,
				},
			}, nil
		},
		videoFn: func(_ context.Context, pickCode string) (*Cloud115VideoInfo, error) {
			return &Cloud115VideoInfo{
				PickCode:        pickCode,
				FileName:        pickCode + ".1080p.HEVC.mkv",
				FileSize:        2_000_000_000,
				Width:           1920,
				Height:          1080,
				PlayLong:        3600,
				VideoDefinition: 3,
				VideoCodec:      "hevc",
			}, nil
		},
	}

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithCloud115Client(c115Fast))
	svc.refinerProbeDelay = time.Microsecond

	const totalAnomalies = 520
	seed := make([]RefinerItem, 0, totalAnomalies)
	for i := 0; i < totalAnomalies; i++ {
		seed = append(seed, RefinerItem{
			ItemID:         fmt.Sprintf("anom-%04d", i),
			Title:          fmt.Sprintf("TestMovie%04d", i),
			MediaType:      "Movie",
			FilePath:       fmt.Sprintf("外语电影/TestMovie%04d (2024)/TestMovie%04d.strm", i, i),
			Resolution:     "unknown",
			CurrentQuality: "unknown",
			Score:          25,
		})
	}
	if err := svc.store.UpsertRefinerItems(ctx, seed); err != nil {
		t.Fatalf("seed 520 anomalies: %v", err)
	}

	r := chi.NewRouter()
	svc.MountRefinerCompatRoutes(r)

	startBody, _ := json.Marshal(map[string]any{"all": true, "only_anomaly": true})
	startRec := httptest.NewRecorder()
	r.ServeHTTP(startRec, httptest.NewRequest(http.MethodPost, "/api/refiner/probe/start", bytes.NewReader(startBody)))
	if startRec.Code != http.StatusOK {
		t.Fatalf("start status=%d body=%s", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		Data struct {
			IsProbing bool `json:"is_probing"`
			Total     int  `json:"total"`
		} `json:"data"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &startResp)
	if !startResp.Data.IsProbing || startResp.Data.Total != totalAnomalies {
		t.Fatalf("expected full batch total=%d (>500), got %+v", totalAnomalies, startResp.Data)
	}

	// Wait for background batch to finish.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		stRec := httptest.NewRecorder()
		r.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/refiner/probe/status", nil))
		var stResp struct {
			Data struct {
				IsProbing bool `json:"is_probing"`
				Processed int  `json:"processed"`
				Updated   int  `json:"updated"`
				Failed    int  `json:"failed"`
			} `json:"data"`
		}
		_ = json.Unmarshal(stRec.Body.Bytes(), &stResp)
		if !stResp.Data.IsProbing {
			if stResp.Data.Processed != totalAnomalies || stResp.Data.Updated != totalAnomalies || stResp.Data.Failed != 0 {
				t.Fatalf("expected all %d anomalies probed & updated, got %+v", totalAnomalies, stResp.Data)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Part B: Rate-limit error mid-batch pauses cleanly and exposes paused + pause_reason + remaining.
	mgrRL := openTestDB(t)
	var rlCalls int
	c115RL := &dynamicCloud115Stub{
		searchFn: func(_ context.Context, query, cid string) ([]Cloud115File, error) {
			rlCalls++
			if rlCalls >= 2 {
				return nil, errors.New("cloud115 HTTP 429: 触发风控冷却")
			}
			return []Cloud115File{{FileID: "fid-ok-1", Name: query + ".1080p.mkv", PickCode: "pc-ok-1", VideoDefinition: 3, SizeBytes: 1_000_000_000}}, nil
		},
		videoFn: func(_ context.Context, pickCode string) (*Cloud115VideoInfo, error) {
			return &Cloud115VideoInfo{PickCode: pickCode, FileName: "ok.1080p.mkv", FileSize: 1_000_000_000, Width: 1920, Height: 1080, PlayLong: 1800, VideoDefinition: 3}, nil
		},
	}
	svcRL := NewService(WithDB(mgrRL.MediaHub.Reader, mgrRL.MediaHub.Writer), WithCloud115Client(c115RL))
	svcRL.refinerProbeDelay = time.Microsecond
	_ = svcRL.store.UpsertRefinerItems(ctx, []RefinerItem{
		{ItemID: "rl-1", Title: "AlphaMovie", MediaType: "Movie", FilePath: "外语电影/AlphaMovie (2024)/AlphaMovie.strm", Resolution: "unknown", Score: 25},
		{ItemID: "rl-2", Title: "BetaMovie", MediaType: "Movie", FilePath: "外语电影/BetaMovie (2024)/BetaMovie.strm", Resolution: "unknown", Score: 25},
		{ItemID: "rl-3", Title: "GammaMovie", MediaType: "Movie", FilePath: "外语电影/GammaMovie (2024)/GammaMovie.strm", Resolution: "unknown", Score: 25},
	})
	rRL := chi.NewRouter()
	svcRL.MountRefinerCompatRoutes(rRL)
	rlStartRec := httptest.NewRecorder()
	rRL.ServeHTTP(rlStartRec, httptest.NewRequest(http.MethodPost, "/api/refiner/probe/start", bytes.NewBufferString(`{"all":true}`)))
	if rlStartRec.Code != http.StatusOK {
		t.Fatalf("rl start status=%d body=%s", rlStartRec.Code, rlStartRec.Body.String())
	}
	deadline = time.Now().Add(5 * time.Second)
	var pausedGot bool
	var pauseReasonGot string
	var remainingGot int
	for time.Now().Before(deadline) {
		stRec := httptest.NewRecorder()
		rRL.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/refiner/probe/status", nil))
		var stResp struct {
			Data struct {
				IsProbing   bool   `json:"is_probing"`
				Paused      bool   `json:"paused"`
				PauseReason string `json:"pause_reason"`
				Remaining   int    `json:"remaining"`
			} `json:"data"`
		}
		_ = json.Unmarshal(stRec.Body.Bytes(), &stResp)
		if !stResp.Data.IsProbing {
			pausedGot = stResp.Data.Paused
			pauseReasonGot = stResp.Data.PauseReason
			remainingGot = stResp.Data.Remaining
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !pausedGot || pauseReasonGot == "" || remainingGot != 1 {
		t.Fatalf("expected paused=true with pause_reason and remaining=1, got paused=%v reason=%q remaining=%d", pausedGot, pauseReasonGot, remainingGot)
	}

	// Part C: Safe dirty-cache cleanup removes unknown/score>100/cross-matched rows, clamps item score>100,
	// resets cross-matched items (preserving Season SizeBytes), and preserves normal verified cache!
	mgrClean := openTestDB(t)
	svcClean := NewService(WithDB(mgrClean.MediaHub.Reader, mgrClean.MediaHub.Writer))
	if err := svcClean.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	_ = svcClean.store.UpsertRefinerItems(ctx, []RefinerItem{
		// Normal verified item -> must stay intact!
		{ItemID: "good-1", Title: "NormalMovie", MediaType: "Movie", FilePath: "电影/NormalMovie.mkv", Cloud115FileID: "fid-good-1", Resolution: "2160p", Score: 100},
		// Legacy over-100 score -> score clamped to 100, resolution preserved!
		{ItemID: "over-1", Title: "OverScoreMovie", MediaType: "Movie", FilePath: "电影/OverScoreMovie.mkv", Cloud115FileID: "fid-over-1", Resolution: "2160p", Score: 109},
		// Two distinct seasons cross-matched to the exact same 115 file_id -> reset to unknown, Season SizeBytes preserved!
		{ItemID: "cross-opm", Title: "一拳超人 · S01", MediaType: "Season", FilePath: "动漫/一拳超人/S01E01.mkv", Cloud115FileID: "fid-shared-bad", Resolution: "1080p", SizeBytes: 20_000_000_000, Score: 90},
		{ItemID: "cross-cj", Title: "成家 · S01", MediaType: "Season", FilePath: "国剧/成家/S01E01.mkv", Cloud115FileID: "fid-shared-bad", Resolution: "1080p", SizeBytes: 15_000_000_000, Score: 90},
	})
	// Seed cache rows directly: 1 valid, 1 unknown, 1 score>100, 2 cross-matched.
	insertCache := func(key, itemID, fp, fid, pc, res string, score int) {
		_, err := mgrClean.MediaHub.Writer.ExecContext(ctx, `
			INSERT INTO refiner_probe_cache (cache_key, item_id, file_path, path_key, cloud115_file_id, pick_code, resolution, score, probe_source, probed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, '115_video', '2026-01-01T00:00:00Z')
		`, key, itemID, fp, normalizeProbePathKey(fp), fid, pc, res, score)
		if err != nil {
			t.Fatalf("insert cache %s: %v", key, err)
		}
	}
	insertCache("id:good-1", "good-1", "电影/NormalMovie.mkv", "fid-good-1", "pc-good-1", "2160p", 100)
	insertCache("id:unk-1", "unk-1", "电影/Unknown.mkv", "", "", "unknown", 25)
	insertCache("id:over-1", "over-1", "电影/OverScoreMovie.mkv", "fid-over-1", "pc-over-1", "2160p", 109)
	insertCache("id:cross-opm", "cross-opm", "动漫/一拳超人/S01E01.mkv", "fid-shared-bad", "pc-shared-bad", "1080p", 90)
	insertCache("id:cross-cj", "cross-cj", "国剧/成家/S01E01.mkv", "fid-shared-bad", "pc-shared-bad", "1080p", 90)

	rClean := chi.NewRouter()
	svcClean.MountRefinerCompatRoutes(rClean)
	cleanRec := httptest.NewRecorder()
	rClean.ServeHTTP(cleanRec, httptest.NewRequest(http.MethodPost, "/api/refiner/probe/cache/clean", bytes.NewBufferString(`{"scope":"invalid"}`)))
	if cleanRec.Code != http.StatusOK {
		t.Fatalf("clean status=%d body=%s", cleanRec.Code, cleanRec.Body.String())
	}
	var cleanResp struct {
		Data RefinerProbeCacheCleanResult `json:"data"`
	}
	_ = json.Unmarshal(cleanRec.Body.Bytes(), &cleanResp)
	cr := cleanResp.Data
	if cr.RemovedInvalid != 2 || cr.RemovedCrossMatched != 2 || cr.RemainingCache != 1 || cr.ClampedItemScores != 1 || cr.ResetCrossMatchedItems != 2 {
		t.Fatalf("unexpected clean result: %+v", cr)
	}

	// Verify normal verified cache entry is untouched!
	goodCache, ok, _ := svcClean.store.GetRefinerProbeCache(ctx, "good-1", "电影/NormalMovie.mkv")
	if !ok || goodCache == nil || goodCache.Resolution != "2160p" {
		t.Fatalf("normal verified cache entry was unexpectedly deleted: ok=%v entry=%+v", ok, goodCache)
	}
	// Verify over-1 item score clamped to 100 without losing 2160p.
	overItem, _ := svcClean.store.GetRefinerItem(ctx, "over-1")
	if overItem.Score != 100 || overItem.Resolution != "2160p" {
		t.Fatalf("expected over-1 clamped to 100 keeping 2160p, got %+v", overItem)
	}
	// Verify cross-matched Season items reset to unknown while preserving aggregate SizeBytes!
	opmAfter, _ := svcClean.store.GetRefinerItem(ctx, "cross-opm")
	cjAfter, _ := svcClean.store.GetRefinerItem(ctx, "cross-cj")
	if !refinerItemIsAnomaly(opmAfter) || opmAfter.Cloud115FileID != "" || opmAfter.SizeBytes != 20_000_000_000 {
		t.Fatalf("expected cross-opm reset to unknown preserving 20GB season size, got %+v", opmAfter)
	}
	if !refinerItemIsAnomaly(cjAfter) || cjAfter.Cloud115FileID != "" || cjAfter.SizeBytes != 15_000_000_000 {
		t.Fatalf("expected cross-cj reset to unknown preserving 15GB season size, got %+v", cjAfter)
	}

	// Part D: force_reprobe=true bypasses valid cache and refreshes items when requested.
	mgrForce := openTestDB(t)
	c115Force := &dynamicCloud115Stub{
		searchFn: func(_ context.Context, query, cid string) ([]Cloud115File, error) {
			return []Cloud115File{{FileID: "fid-force-4k", Name: "ForceMovie.2160p.HEVC.mkv", PickCode: "pc-force-4k", VideoDefinition: 5, SizeBytes: 20_000_000_000}}, nil
		},
		videoFn: func(_ context.Context, pickCode string) (*Cloud115VideoInfo, error) {
			return &Cloud115VideoInfo{PickCode: pickCode, FileName: "ForceMovie.2160p.HEVC.mkv", FileSize: 20_000_000_000, Width: 3840, Height: 2160, PlayLong: 7200, VideoDefinition: 5, VideoCodec: "hevc"}, nil
		},
	}
	svcForce := NewService(WithDB(mgrForce.MediaHub.Reader, mgrForce.MediaHub.Writer), WithCloud115Client(c115Force))
	svcForce.refinerProbeDelay = time.Microsecond
	_ = svcForce.store.UpsertRefinerItems(ctx, []RefinerItem{
		{ItemID: "fm-1", Title: "ForceMovie", MediaType: "Movie", FilePath: "电影/ForceMovie (2024)/ForceMovie.strm", Resolution: "720p", Score: 50},
	})
	_ = svcForce.store.SaveRefinerProbeCache(ctx, RefinerProbeCacheEntry{
		ItemID: "fm-1", FilePath: "电影/ForceMovie (2024)/ForceMovie.strm", Resolution: "720p", Score: 50, ProbeSource: "115_video",
	})
	rForce := chi.NewRouter()
	svcForce.MountRefinerCompatRoutes(rForce)
	fRec := httptest.NewRecorder()
	rForce.ServeHTTP(fRec, httptest.NewRequest(http.MethodPost, "/api/refiner/probe/start", bytes.NewBufferString(`{"all":true,"only_anomaly":false,"force_reprobe":true}`)))
	if fRec.Code != http.StatusOK {
		t.Fatalf("force_reprobe start status=%d body=%s", fRec.Code, fRec.Body.String())
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		stRec := httptest.NewRecorder()
		rForce.ServeHTTP(stRec, httptest.NewRequest(http.MethodGet, "/api/refiner/probe/status", nil))
		var stResp struct {
			Data struct {
				IsProbing bool `json:"is_probing"`
				Updated   int  `json:"updated"`
			} `json:"data"`
		}
		_ = json.Unmarshal(stRec.Body.Bytes(), &stResp)
		if !stResp.Data.IsProbing {
			if stResp.Data.Updated != 1 {
				t.Fatalf("expected force_reprobe to update 1 item, got %+v", stResp.Data)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	fmAfter, _ := svcForce.store.GetRefinerItem(ctx, "fm-1")
	if fmAfter.Resolution != "2160p" || fmAfter.Score != 100 {
		t.Fatalf("expected ForceMovie refreshed to 2160p (score 100), got %+v", fmAfter)
	}
}

func TestRefinerProbeSeasonSkipsSpecialsAndReachesBeyond30Episodes(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// Build a multi-season series with:
	// - S00E01 special (ParentIndexNumber=0, 480p in /Specials/) returned FIRST
	// - 35 episodes in Season 1 (1080p)
	// - S02E01 at index 36 (2160p HDR, past the old 30-item cap)
	// - 1 cross-series rogue episode that must be ignored
	items := make([]EmbyMediaItem, 0, 38)
	items = append(items,
		EmbyMediaItem{
			ID: "ep-rogue", Name: "Rogue S01E01", Type: "Episode", LibraryID: "lib-tv", LibraryName: "国产剧",
			SeriesID: "other-series", ParentIndexNumber: 1, IndexNumber: 1,
			Path: "国产剧/Other Show/Season 1/S01E01.720p.mkv",
			MediaSources: []EmbyMediaSource{{
				Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 1280, Height: 720}},
			}},
		},
		EmbyMediaItem{
			ID: "ep-s00e01", Name: "OVA 特别篇", Type: "Episode", LibraryID: "lib-tv", LibraryName: "国产剧",
			SeriesID: "series-long", SeriesName: "庆余年", ParentIndexNumber: 0, IndexNumber: 1,
			Path: "国产剧/庆余年 (2019)/Specials/S00E01.480p.mkv",
			MediaSources: []EmbyMediaSource{{
				Streams: []EmbyMediaStream{{Type: "Video", Codec: "h264", Width: 854, Height: 480}},
			}},
		},
	)
	for i := 1; i <= 35; i++ {
		items = append(items, EmbyMediaItem{
			ID: fmt.Sprintf("ep-s01e%02d", i), Name: fmt.Sprintf("第 %d 集", i), Type: "Episode",
			LibraryID: "lib-tv", LibraryName: "国产剧", SeriesID: "series-long", SeriesName: "庆余年",
			ParentIndexNumber: 1, IndexNumber: i,
			Path: fmt.Sprintf("国产剧/庆余年 (2019)/Season 1/S01E%02d.1080p.mkv", i),
			MediaSources: []EmbyMediaSource{{
				Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 1920, Height: 1080}},
			}},
		})
	}
	items = append(items, EmbyMediaItem{
		ID: "ep-s02e01", Name: "第 1 集", Type: "Episode", LibraryID: "lib-tv", LibraryName: "国产剧",
		SeriesID: "series-long", SeriesName: "庆余年", ParentIndexNumber: 2, IndexNumber: 1,
		Path: "国产剧/庆余年 (2019)/Season 2/S02E01.2160p.DV.mkv",
		MediaSources: []EmbyMediaSource{{
			Streams: []EmbyMediaStream{{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "DolbyVision"}},
		}},
	})

	embyStub := &stubEmbySeasonScan{
		folders: []EmbyLibrary{{ID: "lib-tv", Name: "国产剧", IsCloudLibrary: true}},
		items:   items,
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithEmbyClient(embyStub),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	cfg := DefaultRefinerConfig()
	itemS0 := RefinerItem{ItemID: "season-s0", Title: "庆余年 · 特别篇", MediaType: "Season", SeriesID: "series-long", SeasonNumber: 0, Resolution: "unknown", SizeBytes: 500_000_000}
	itemS1 := RefinerItem{ItemID: "season-s1", Title: "庆余年 · S01", MediaType: "Season", SeriesID: "series-long", SeasonNumber: 1, Resolution: "unknown", SizeBytes: 35_000_000_000}
	itemS2 := RefinerItem{ItemID: "season-s2", Title: "庆余年 · S02", MediaType: "Season", SeriesID: "series-long", SeasonNumber: 2, Resolution: "unknown", SizeBytes: 60_000_000_000}
	if err := svc.store.UpsertRefinerItems(ctx, []RefinerItem{itemS0, itemS1, itemS2}); err != nil {
		t.Fatalf("UpsertRefinerItems: %v", err)
	}

	// 1. Season 1 must NOT be polluted by S00E01 (ParentIndexNumber=0).
	resS1, err := svc.probeSingleRefinerItem(ctx, itemS1, cfg)
	if err != nil {
		t.Fatalf("probeSingleRefinerItem S01: %v", err)
	}
	if resS1.Item.Resolution != "1080p" || !strings.Contains(resS1.Item.DirPath, "Season 1") {
		t.Fatalf("expected S01=1080p in Season 1 dir (not polluted by Specials), got res=%q dir=%q", resS1.Item.Resolution, resS1.Item.DirPath)
	}

	// 2. Season 2 (after 35 episodes of Season 1) must be reached via paging and resolved to 2160p DoVi.
	resS2, err := svc.probeSingleRefinerItem(ctx, itemS2, cfg)
	if err != nil {
		t.Fatalf("probeSingleRefinerItem S02: %v", err)
	}
	if resS2.Item.Resolution != "2160p" || !resS2.Item.HasDoVi || !strings.Contains(resS2.Item.DirPath, "Season 2") {
		t.Fatalf("expected S02=2160p DoVi in Season 2 dir, got %+v", resS2.Item)
	}

	// 3. Season 0 (Specials) must match S00E01 (480p), never S01E01.
	resS0, err := svc.probeSingleRefinerItem(ctx, itemS0, cfg)
	if err != nil {
		t.Fatalf("probeSingleRefinerItem S00: %v", err)
	}
	if resS0.Item.Resolution != "480p" || !strings.Contains(resS0.Item.DirPath, "Specials") {
		t.Fatalf("expected S00=480p in Specials dir, got %+v", resS0.Item)
	}
}
