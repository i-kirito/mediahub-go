package subscription

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type stubLibraryChecker struct {
	existing map[int64]string
}

func (s *stubLibraryChecker) IsInLibrary(_ context.Context, _ string, tmdbID int64, _ int) (bool, string, error) {
	if title, ok := s.existing[tmdbID]; ok {
		return true, title, nil
	}
	return false, "", nil
}

type stubTMDBResolver struct {
	matches map[string]*TMDBMetadataMatch
}

func (s *stubTMDBResolver) ResolveByTitle(_ context.Context, title, _ string, _ int) (*TMDBMetadataMatch, error) {
	if m, ok := s.matches[title]; ok {
		return m, nil
	}
	return nil, nil
}

func newTestService(t *testing.T, opts ...Option) (*Service, chi.Router, *db.Manager) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	baseOpts := []Option{WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer)}
	baseOpts = append(baseOpts, opts...)
	svc := NewService(baseOpts...)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := chi.NewRouter()
	svc.MountRoutes(r)
	return svc, r, mgr
}

func doSubReq(t *testing.T, h http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://mediahub.local"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestMigrationAndSeedIdempotency(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	// Calling EnsureSchema a second time must be idempotent and not duplicate preset templates.
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema failed: %v", err)
	}
	tpls, err := svc.ListRuleTemplates(ctx)
	if err != nil {
		t.Fatalf("ListRuleTemplates: %v", err)
	}
	if len(tpls) != 2 {
		t.Fatalf("expected exactly 2 preset rule templates, got %d", len(tpls))
	}
	if !tpls[0].IsDefault || tpls[0].Name != PresetTemplateDefaultHQ {
		t.Fatalf("unexpected default preset template: %+v", tpls[0])
	}
	if tpls[1].Name != PresetTemplateTVAnime || tpls[1].MediaType != "tv" {
		t.Fatalf("unexpected second preset template: %+v", tpls[1])
	}

	popCfg, err := svc.GetPopularConfig(ctx)
	if err != nil {
		t.Fatalf("GetPopularConfig: %v", err)
	}
	if popCfg.Enabled {
		t.Fatal("popular config must default to enabled=false")
	}
	if !popCfg.DryRunDefault {
		t.Fatal("popular config must default to dry_run_default=true")
	}
}

func TestRuleEngineSingleISODiscFragmentsGamblingAndInvalidRegex(t *testing.T) {
	svc, r, _ := newTestService(t)
	ctx := context.Background()
	tpls, err := svc.ListRuleTemplates(ctx)
	if err != nil || len(tpls) == 0 {
		t.Fatalf("ListRuleTemplates: %v", err)
	}
	defaultID := tpls[0].ID

	// Sandbox evaluation against default HQ preset template
	rec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/rule-templates/test", map[string]any{
		"template_id": defaultID,
		"samples": []map[string]any{
			{"title": "Movie.2024.2160p.UHD.BluRay.DIY.BDMV.iso", "size_gb": 65.2},
			{"title": "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi.HEVC.中字.mkv", "size_gb": 62.0},
			{"title": "Movie/BDMV/STREAM/00001.m2ts", "size_gb": 30.0},
			{"title": "Disc/VIDEO_TS/VTS_01_1.VOB", "size_gb": 4.2},
			{"title": "热辣滚烫.2024.1080p.澳门新葡京.mkv", "size_gb": 3.5},
			{"title": "某电影.2024.2160p.性感荷官在线发牌.mkv", "size_gb": 5.0},
			{"title": "某片.2024.1080p.博彩广告.mkv", "size_gb": 2.5},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("sandbox test status = %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Status string `json:"status"`
		Data   struct {
			Total        int              `json:"total"`
			MatchedCount int              `json:"matched_count"`
			Results      []RuleEvalResult `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode sandbox response: %v", err)
	}
	if env.Status != "success" || env.Data.Total != 7 || env.Data.MatchedCount != 2 {
		t.Fatalf("expected 2/7 matched, got %+v", env.Data)
	}
	if !env.Data.Results[0].Matched {
		t.Fatalf("single-file .iso containing BDMV token must be ALLOWED, got reject=%q", env.Data.Results[0].RejectReason)
	}
	if !env.Data.Results[1].Matched || env.Data.Results[1].Score <= 0 {
		t.Fatalf("single-file REMUX MKV must be ALLOWED with positive score, got %+v", env.Data.Results[1])
	}
	for idx := 2; idx < 7; idx++ {
		if env.Data.Results[idx].Matched {
			t.Fatalf("sample #%d (%s) must be REJECTED", idx, env.Data.Results[idx].Title)
		}
		if env.Data.Results[idx].RejectReason == "" {
			t.Fatalf("sample #%d missing reject_reason", idx)
		}
	}

	// Invalid regex must return HTTP 400 on compile, test, and template creation.
	badRegexPaths := []struct {
		path string
		body map[string]any
	}{
		{"/api/subscription-center/rule-templates/compile", map[string]any{"include_regex": "[unclosed("}},
		{"/api/subscription-center/rule-templates/test", map[string]any{"exclude_regex": "(?P<bad", "samples": []map[string]any{{"title": "a"}}}},
		{"/api/subscription-center/rule-templates", map[string]any{"name": "bad-tpl", "include_regex": "[invalid"}},
	}
	for _, tc := range badRegexPaths {
		resp := doSubReq(t, r, http.MethodPost, tc.path, tc.body)
		if resp.Code != http.StatusBadRequest {
			t.Fatalf("POST %s with invalid regex = %d want 400 (body=%s)", tc.path, resp.Code, resp.Body.String())
		}
	}
}

func TestContentCRUDDedupeBatchAndBackupExportImport(t *testing.T) {
	_, r, _ := newTestService(t)

	// 1. Create movie with TMDB ID
	createRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      "沙丘2",
		"media_type": "movie",
		"tmdb_id":    693134,
		"year":       2024,
	})
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create content = %d: %s", createRec.Code, createRec.Body.String())
	}
	var createdEnv struct {
		Data ContentSubscription `json:"data"`
	}
	_ = json.Unmarshal(createRec.Body.Bytes(), &createdEnv)
	id1 := createdEnv.Data.ID
	if createdEnv.Data.EffectiveSaveDir != DefaultMovieSaveDir {
		t.Fatalf("expected movie save dir %q, got %q", DefaultMovieSaveDir, createdEnv.Data.EffectiveSaveDir)
	}

	// 2. Duplicate TMDB ID must fail with 409 Conflict
	dupRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      "沙丘2 (重复)",
		"media_type": "movie",
		"tmdb_id":    693134,
		"year":       2024,
	})
	if dupRec.Code != http.StatusConflict {
		t.Fatalf("duplicate tmdb_id = %d want 409", dupRec.Code)
	}

	// 3. Create TV without TMDB ID, then test normalized title+year+type+season dedupe
	tvRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      "葬送的芙莉莲",
		"media_type": "tv",
		"year":       2023,
		"season":     1,
	})
	if tvRec.Code != http.StatusCreated {
		t.Fatalf("create tv = %d: %s", tvRec.Code, tvRec.Body.String())
	}
	var tvEnv struct {
		Data ContentSubscription `json:"data"`
	}
	_ = json.Unmarshal(tvRec.Body.Bytes(), &tvEnv)
	id2 := tvEnv.Data.ID
	if tvEnv.Data.EffectiveSaveDir != DefaultTVSaveDir {
		t.Fatalf("expected tv save dir %q, got %q", DefaultTVSaveDir, tvEnv.Data.EffectiveSaveDir)
	}

	tvDup := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents", map[string]any{
		"title":      " 葬送的芙莉莲! ",
		"media_type": "tv",
		"year":       2023,
		"season":     1,
	})
	if tvDup.Code != http.StatusConflict {
		t.Fatalf("duplicate normalized title without tmdb_id = %d want 409", tvDup.Code)
	}

	// 4. Batch pause then enable
	batchRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/batch", map[string]any{
		"action": "pause",
		"ids":    []int64{id1, id2},
	})
	if batchRec.Code != http.StatusOK {
		t.Fatalf("batch pause = %d: %s", batchRec.Code, batchRec.Body.String())
	}
	getRec := doSubReq(t, r, http.MethodGet, "/api/subscription-center/contents?status=paused", nil)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"total":2`) {
		t.Fatalf("expected 2 paused subscriptions, got %d %s", getRec.Code, getRec.Body.String())
	}

	// 5. Export JSON backup (must contain no secrets)
	expRec := doSubReq(t, r, http.MethodGet, "/api/subscription-center/contents/backup/export", nil)
	if expRec.Code != http.StatusOK {
		t.Fatalf("export backup = %d: %s", expRec.Code, expRec.Body.String())
	}
	var expEnv struct {
		Data BackupPayload `json:"data"`
	}
	if err := json.Unmarshal(expRec.Body.Bytes(), &expEnv); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if len(expEnv.Data.Subscriptions) != 2 {
		t.Fatalf("expected 2 exported subscriptions, got %d", len(expEnv.Data.Subscriptions))
	}

	// 6. Import with skip_existing -> both skipped
	impSkip := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/backup/import", map[string]any{
		"mode":   "skip_existing",
		"backup": expEnv.Data,
	})
	if impSkip.Code != http.StatusOK {
		t.Fatalf("import skip_existing = %d: %s", impSkip.Code, impSkip.Body.String())
	}
	var skipRes struct {
		Data BackupImportResult `json:"data"`
	}
	_ = json.Unmarshal(impSkip.Body.Bytes(), &skipRes)
	if skipRes.Data.Skipped != 2 || skipRes.Data.Added != 0 {
		t.Fatalf("expected skipped=2 added=0, got %+v", skipRes.Data)
	}

	// 7. Import with upsert (update existing + add 1 new)
	expEnv.Data.Subscriptions[0].Status = "active"
	expEnv.Data.Subscriptions[0].Enabled = true
	expEnv.Data.Subscriptions = append(expEnv.Data.Subscriptions, ContentSubscription{
		Title: "奥本海默", MediaType: "movie", TMDBID: 872585, Year: 2023, Enabled: true, Status: "active",
	})
	impUpsert := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/backup/import", map[string]any{
		"mode":   "upsert",
		"backup": expEnv.Data,
	})
	if impUpsert.Code != http.StatusOK {
		t.Fatalf("import upsert = %d: %s", impUpsert.Code, impUpsert.Body.String())
	}
	var upsertRes struct {
		Data BackupImportResult `json:"data"`
	}
	_ = json.Unmarshal(impUpsert.Body.Bytes(), &upsertRes)
	if upsertRes.Data.Updated != 2 || upsertRes.Data.Added != 1 {
		t.Fatalf("expected updated=2 added=1, got %+v", upsertRes.Data)
	}
}

func TestSearchContentScoringAndExplicitAutoTransfer(t *testing.T) {
	var transferCalls []TransferRequest
	searcher := func(_ context.Context, q resources.Query) resources.Result {
		return resources.Result{
			AttemptedProviders: []string{"hdhive", "tg_monitor"},
			Items: []map[string]any{
				{"provider": "hdhive", "slug": "s-bdmv", "title": q.Title + "/BDMV/STREAM/00001.m2ts", "share_size": "35 GB"},
				{"provider": "tg_monitor", "slug": "s-iso", "title": q.Title + ".2024.2160p.UHD.BluRay.DIY.BDMV.iso", "share_size": "68 GB"},
				{"provider": "hdhive", "slug": "s-remux", "title": q.Title + ".2024.2160p.UHD.BluRay.REMUX.DoVi.HEVC.中字.mkv", "share_size": "62 GB"},
				{"provider": "tg_monitor", "slug": "s-spam", "title": q.Title + ".2024.1080p.澳门新葡京.mkv", "share_size": "4 GB"},
			},
		}
	}
	transferer := func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
		transferCalls = append(transferCalls, req)
		return &TransferOutcome{
			Triggered:  true,
			Success:    true,
			Provider:   req.Candidate.Provider,
			Candidate:  req.Candidate.Title,
			TargetPath: req.TargetPath,
			Message:    "mock transferred",
		}, nil
	}

	svc, r, _ := newTestService(t, WithResourceSearcher(searcher), WithResourceTransferer(transferer))
	ctx := context.Background()

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "沙丘2",
		MediaType: "movie",
		TMDBID:    693134,
		Year:      2024,
	})
	if err != nil {
		t.Fatalf("CreateContent: %v", err)
	}

	// Default search (auto_transfer omitted / false): MUST NOT trigger transfer!
	rec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/1/search", map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("search default = %d: %s", rec.Code, rec.Body.String())
	}
	if len(transferCalls) != 0 {
		t.Fatalf("default search must not trigger transfer, got %d calls", len(transferCalls))
	}
	var sEnv struct {
		Data SearchContentResponse `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &sEnv)
	if sEnv.Data.MatchedCount != 2 || sEnv.Data.TotalCandidates != 4 {
		t.Fatalf("expected 2/4 matched candidates, got %+v", sEnv.Data)
	}
	if sEnv.Data.Candidates[0].Slug != "s-remux" {
		t.Fatalf("expected highest scored candidate s-remux first, got %s (score=%d)", sEnv.Data.Candidates[0].Slug, sEnv.Data.Candidates[0].Score)
	}

	// Explicit auto_transfer: true -> triggers transfer to /115转存/电影
	rec2 := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/1/search", map[string]any{
		"auto_transfer": true,
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("search auto_transfer = %d: %s", rec2.Code, rec2.Body.String())
	}
	if len(transferCalls) != 1 {
		t.Fatalf("expected 1 transfer call, got %d", len(transferCalls))
	}
	if transferCalls[0].TargetPath != DefaultMovieSaveDir || transferCalls[0].Subscription.ID != sub.ID {
		t.Fatalf("unexpected transfer target: %+v", transferCalls[0])
	}
}

func TestPopularEngineProvidersDedupeDryRunAndSingleFlightLock(t *testing.T) {
	// Mock TMDB server
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/trending/movie/week":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"id": 1001, "title": "新片Alpha", "release_date": "2025-02-01", "vote_average": 8.4},
					{"id": 1002, "title": "库内已有电影", "release_date": "2024-06-01", "vote_average": 8.1},
					{"id": 1003, "title": "低分电影", "release_date": "2025-01-01", "vote_average": 4.2},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		}
	}))
	defer tmdbSrv.Close()

	// Mock Douban server: movie returns 403 anti-bot, tv succeeds
	doubanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") == "movie" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"subjects": []map[string]any{
				{"id": "d1", "title": "豆瓣高分剧", "rate": "8.9", "year": "2025"},
			},
		})
	}))
	defer doubanSrv.Close()

	// Mock Bangumi server: checks User-Agent header
	var gotBGMUA string
	bgmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBGMUA = r.Header.Get("User-Agent")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"items": []map[string]any{
					{
						"id":       99,
						"name":     "Sousou no Frieren",
						"name_cn":  "葬送的芙莉莲",
						"air_date": "2025-01-10",
						"rating":   map[string]any{"score": 9.1},
					},
				},
			},
		})
	}))
	defer bgmSrv.Close()

	libChecker := &stubLibraryChecker{existing: map[int64]string{1002: "库内已有电影"}}
	resolver := &stubTMDBResolver{
		matches: map[string]*TMDBMetadataMatch{
			"葬送的芙莉莲": {TMDBID: 209867, MediaType: "tv", Title: "葬送的芙莉莲", Year: 2025},
		},
	}

	svc, _, _ := newTestService(t,
		WithLibraryChecker(libChecker),
		WithTMDBResolver(resolver),
		WithChartProviders(
			&TMDBChartProvider{APIKey: "fake-key", BaseURL: tmdbSrv.URL, HTTPClient: tmdbSrv.Client()},
			&DoubanChartProvider{BaseURL: doubanSrv.URL, HTTPClient: doubanSrv.Client()},
			&BangumiChartProvider{BaseURL: bgmSrv.URL, HTTPClient: bgmSrv.Client()},
		),
	)
	ctx := context.Background()

	// Pre-create one subscription so skip_existing is exercised
	_, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "葬送的芙莉莲", MediaType: "tv", TMDBID: 209867, Year: 2025, Season: 1,
	})
	if err != nil {
		t.Fatalf("seed existing sub: %v", err)
	}

	// 1. Dry-Run: must NOT write new rows to content_subscriptions
	dry := true
	runDry, err := svc.RunPopularOnce(ctx, PopularRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunPopularOnce dry: %v", err)
	}
	if !strings.Contains(gotBGMUA, "MediaHub-Go") {
		t.Fatalf("expected Bangumi User-Agent to include MediaHub-Go, got %q", gotBGMUA)
	}
	if runDry.WouldAddCount != 2 || runDry.AddedCount != 0 || runDry.SkippedLibraryCount != 1 || runDry.SkippedExistingCount != 1 || runDry.FilteredCount != 1 {
		t.Fatalf("unexpected dry run counts: %+v", runDry)
	}
	if runDry.ErrorMessage == "" || !strings.Contains(runDry.ErrorMessage, "douban_movie") {
		t.Fatalf("expected partial warning for douban_movie 403, got %q", runDry.ErrorMessage)
	}
	listAfterDry, _ := svc.ListContents(ctx, ContentFilter{})
	if listAfterDry.Total != 1 {
		t.Fatalf("dry-run must not write content_subscriptions, got total=%d", listAfterDry.Total)
	}

	// 2. Real Run: inserts the 2 eligible items with source_tag=popular
	real := false
	runReal, err := svc.RunPopularOnce(ctx, PopularRunRequest{DryRun: &real})
	if err != nil {
		t.Fatalf("RunPopularOnce real: %v", err)
	}
	if runReal.AddedCount != 2 {
		t.Fatalf("expected added=2 on real run, got %+v", runReal)
	}
	listAfterReal, _ := svc.ListContents(ctx, ContentFilter{SourceTag: "popular"})
	if listAfterReal.Total != 2 {
		t.Fatalf("expected 2 popular subscriptions in DB, got %d", listAfterReal.Total)
	}

	// 3. Single-flight lock: concurrent execution returns ErrPopularRunInProgress
	blockCh := make(chan struct{})
	startedCh := make(chan struct{})
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(startedCh)
		<-blockCh
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
	}))
	defer slowSrv.Close()

	svcSlow, _, _ := newTestService(t, WithChartProviders(
		&TMDBChartProvider{APIKey: "k", BaseURL: slowSrv.URL, HTTPClient: slowSrv.Client()},
	))
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = svcSlow.RunPopularOnce(ctx, PopularRunRequest{DryRun: &dry})
	}()
	select {
	case <-startedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("slow provider did not start")
	}
	if _, err := svcSlow.RunPopularOnce(ctx, PopularRunRequest{DryRun: &dry}); err != ErrPopularRunInProgress {
		close(blockCh)
		t.Fatalf("expected ErrPopularRunInProgress on concurrent run, got %v", err)
	}
	close(blockCh)
	wg.Wait()
}

func TestMPImportOfflineJSONLiveReadOnlyAndIdempotentExecute(t *testing.T) {
	const secretToken = "mp-super-secret-token-never-echo-999"
	var gotAuthHeader string
	mpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthHeader = r.Header.Get("X-API-KEY")
		if gotAuthHeader == "" {
			gotAuthHeader = r.URL.Query().Get("apikey")
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"id": 11, "name": "黑神话测试片", "year": "2024", "type": "电影", "tmdbid": 555001, "state": "R"},
			{"id": 12, "name": "库内片", "year": "2023", "type": "电视剧", "tmdbid": 555002, "season": 2, "state": "R"},
		})
	}))
	defer mpSrv.Close()

	libChecker := &stubLibraryChecker{existing: map[int64]string{555002: "库内片"}}
	svc, r, _ := newTestService(t, WithLibraryChecker(libChecker), WithMoviePilotHTTPClient(mpSrv.Client()))
	ctx := context.Background()

	// Seed 555001 so already_in_mediahub is true
	_, _ = svc.CreateContent(ctx, ContentUpsertRequest{Title: "黑神话测试片", MediaType: "movie", TMDBID: 555001, Year: 2024})

	// 1. Live read-only preview via temporary token (token must NEVER be echoed in response)
	apiPrev := doSubReq(t, r, http.MethodPost, "/api/subscription-center/mp-import/preview", map[string]any{
		"mode":     "api",
		"base_url": mpSrv.URL,
		"token":    secretToken,
	})
	if apiPrev.Code != http.StatusOK {
		t.Fatalf("mp api preview = %d: %s", apiPrev.Code, apiPrev.Body.String())
	}
	if strings.Contains(apiPrev.Body.String(), secretToken) {
		t.Fatal("MP API preview response leaked secret token!")
	}
	if gotAuthHeader != secretToken {
		t.Fatalf("expected MP client to authenticate with secretToken, got %q", gotAuthHeader)
	}
	var prevEnv struct {
		Data MPImportPreviewResponse `json:"data"`
	}
	_ = json.Unmarshal(apiPrev.Body.Bytes(), &prevEnv)
	if prevEnv.Data.Total != 2 || prevEnv.Data.AlreadyInMediaHubNum != 1 || prevEnv.Data.AlreadyInLibraryNum != 1 {
		t.Fatalf("unexpected preview annotations: %+v", prevEnv.Data)
	}

	// 2. Offline JSON preview
	rawJSON := `[{"name":"三体","year":"2023","type":"电视剧","tmdbid":136283,"season":1},{"name":"黑神话测试片","year":"2024","type":"电影","tmdbid":555001}]`
	jsonPrev := doSubReq(t, r, http.MethodPost, "/api/subscription-center/mp-import/preview", map[string]any{
		"mode":     "json",
		"raw_json": rawJSON,
	})
	if jsonPrev.Code != http.StatusOK {
		t.Fatalf("mp json preview = %d: %s", jsonPrev.Code, jsonPrev.Body.String())
	}
	var jEnv struct {
		Data MPImportPreviewResponse `json:"data"`
	}
	_ = json.Unmarshal(jsonPrev.Body.Bytes(), &jEnv)
	if jEnv.Data.Total != 2 {
		t.Fatalf("expected 2 parsed JSON items, got %d", jEnv.Data.Total)
	}

	// 3. Execute selective import -> 1 added, 1 skipped; running again -> 0 added, 2 skipped (idempotent)
	exec1 := doSubReq(t, r, http.MethodPost, "/api/subscription-center/mp-import/execute", map[string]any{
		"items": jEnv.Data.Items,
	})
	if exec1.Code != http.StatusOK {
		t.Fatalf("mp execute 1 = %d: %s", exec1.Code, exec1.Body.String())
	}
	var ex1 struct {
		Data MPImportExecuteResponse `json:"data"`
	}
	_ = json.Unmarshal(exec1.Body.Bytes(), &ex1)
	if ex1.Data.Added != 1 || ex1.Data.Skipped != 1 || ex1.Data.Failed != 0 {
		t.Fatalf("unexpected execute 1 result: %+v", ex1.Data)
	}

	exec2 := doSubReq(t, r, http.MethodPost, "/api/subscription-center/mp-import/execute", map[string]any{
		"items": jEnv.Data.Items,
	})
	var ex2 struct {
		Data MPImportExecuteResponse `json:"data"`
	}
	_ = json.Unmarshal(exec2.Body.Bytes(), &ex2)
	if ex2.Data.Added != 0 || ex2.Data.Skipped != 2 {
		t.Fatalf("expected idempotent re-import added=0 skipped=2, got %+v", ex2.Data)
	}
}
