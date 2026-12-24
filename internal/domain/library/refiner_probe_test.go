package library

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"mediahub-go/internal/domain/resources"
)

type stubCloud115NativeProbe struct {
	searchHits []Cloud115File
	videoInfo  map[string]*Cloud115VideoInfo
	searchCalls int
	videoCalls  int
}

func (s *stubCloud115NativeProbe) Configured() bool                             { return true }
func (s *stubCloud115NativeProbe) AcquireBatchSlot(context.Context) error       { return nil }
func (s *stubCloud115NativeProbe) ListFolders(context.Context, string) ([]Cloud115Folder, error) {
	return nil, nil
}
func (s *stubCloud115NativeProbe) MoveFile(context.Context, string, string) error   { return nil }
func (s *stubCloud115NativeProbe) DeleteFile(context.Context, string) error         { return nil }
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
	if resp.Data.QualityScore < 120 {
		t.Fatalf("expected upgraded score >= 120, got %d", resp.Data.QualityScore)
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
			ItemID:      "ep-1",
			Title:       "全领域异常解决室",
			MediaType:   "Episode",
			TMDBID:      "261792",
			FilePath:    "日韩剧/全领域异常解决室 (2024) {tmdbid=261792}/Season 1/S01E01.strm",
			Resolution:  "unknown",
			Score:       25,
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
		name              string
		serverStyle       string
		takeoverEnabled   bool
		itemIsSTRM        bool
		itemStorage       string
		wantSkipSTRM      bool
		wantActiveHealth  bool
		wantRequireCMS    bool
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
				"emby_id":   "item-1",
				"provider":  "hdhive",
				"slug":      "slug-1",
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

func (s *stubEmbySeasonScan) Configured() bool                        { return true }
func (s *stubEmbySeasonScan) Ping(context.Context) error              { return nil }
func (s *stubEmbySeasonScan) GetVirtualFolders(context.Context) ([]EmbyLibrary, error) {
	return s.folders, nil
}
func (s *stubEmbySeasonScan) ListItems(_ context.Context, q EmbyItemQuery) ([]EmbyMediaItem, error) {
	if q.StartIndex > 0 {
		return nil, nil
	}
	var out []EmbyMediaItem
	for _, it := range s.items {
		if q.ParentID != "" && it.LibraryID != q.ParentID {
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
				Path: "动漫/宝可梦 地平线 (2023) {tmdbid=220150}/Season 1/S01E01.1080p.mkv",
				ProviderIDs: map[string]string{"Tmdb": "9999001"},
				MediaSources: []EmbyMediaSource{{
					Size: 1_000_000_000, StorageProvider: "cloud115",
					Streams: []EmbyMediaStream{{Type: "Video", Width: 1920, Height: 1080, Codec: "hevc"}},
				}},
			},
			{
				ID: "ep-2", Name: "第 2 集", Type: "Episode", LibraryID: "lib-tv", LibraryName: "动漫",
				SeriesID: "series-pk", SeriesName: "宝可梦 地平线", ParentIndexNumber: 1, IndexNumber: 2,
				Path: "动漫/宝可梦 地平线 (2023) {tmdbid=220150}/Season 1/S01E02.720p.mkv",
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
				Path: "动漫/宝可梦 地平线 (2023) {tmdbid=220150}/Season 2/S02E01 - 480p.mkv",
				MediaSources: []EmbyMediaSource{{Size: 300_000_000, StorageProvider: "cloud115"}},
			},
			// Blu-ray ISO movie (36GB .iso -> recognized as 蓝光目录, NOT unknown anomaly!)
			{
				ID: "mv-iso", Name: "La bohème", Type: "Movie", LibraryID: "lib-mv", LibraryName: "外语电影",
				Path: "外语电影/Puccini (2018) {tmdbid=548061}/Puccini (2018).iso",
				ProviderIDs: map[string]string{"Tmdb": "548061"},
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
