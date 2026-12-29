package subscription

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	if popCfg.DryRunDefault {
		t.Fatal("popular config must default to dry_run_default=false")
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

	// 2. Real Run (default when DryRun is omitted / nil): inserts the 2 eligible items with source_tag=popular
	runReal, err := svc.RunPopularOnce(ctx, PopularRunRequest{})
	if err != nil {
		t.Fatalf("RunPopularOnce real default: %v", err)
	}
	if runReal.DryRun || runReal.AddedCount != 2 {
		t.Fatalf("expected dry_run=false and added=2 on default run, got %+v", runReal)
	}
	listAfterReal, _ := svc.ListContents(ctx, ContentFilter{SourceTag: "popular"})
	if listAfterReal.Total != 2 {
		t.Fatalf("expected 2 popular subscriptions in DB, got %d", listAfterReal.Total)
	}

	// 3. Single-flight lock: concurrent execution returns ErrPopularRunInProgress
	blockCh := make(chan struct{})
	startedCh := make(chan struct{})
	var startOnce sync.Once
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(startedCh) })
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

// P2-1 regression: partial PUT updates omitting episode metadata must preserve existing progress.
func TestUpdateContentPreservesOmittedEpisodeMetadata(t *testing.T) {
	svc, r, _ := newTestService(t)
	ctx := context.Background()

	startEp := FlexInt(3)
	totalEp := FlexInt(24)
	created, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:              "三体",
		MediaType:          "tv",
		TMDBID:             136283,
		Year:               2023,
		Season:             1,
		StartEpisode:       &startEp,
		TotalEpisodes:      &totalEp,
		DownloadedEpisodes: []int{1, 2, 3},
		SourceTag:          "mp_import",
	})
	if err != nil {
		t.Fatalf("CreateContent: %v", err)
	}

	// Partial edit omitting start_episode, total_episodes, downloaded_episodes
	putRec := doSubReq(t, r, http.MethodPut, "/api/subscription-center/contents/1", map[string]any{
		"title":      "三体（修订）",
		"media_type": "tv",
		"tmdb_id":    136283,
		"year":       2023,
		"season":     1,
		"status":     "active",
		"enabled":    true,
	})
	if putRec.Code != http.StatusOK {
		t.Fatalf("partial PUT = %d: %s", putRec.Code, putRec.Body.String())
	}
	got, err := svc.GetContent(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetContent: %v", err)
	}
	if got.Title != "三体（修订）" || got.StartEpisode != 3 || got.TotalEpisodes != 24 || len(got.DownloadedEpisodes) != 3 {
		t.Fatalf("expected episode metadata preserved (start=3 total=24 dl=[1 2 3]), got %+v", got)
	}

	// Explicit update overrides episode metadata as requested
	putExplicit := doSubReq(t, r, http.MethodPut, "/api/subscription-center/contents/1", map[string]any{
		"title":               "三体（修订）",
		"media_type":          "tv",
		"tmdb_id":             136283,
		"year":                2023,
		"season":              1,
		"start_episode":       5,
		"total_episodes":      30,
		"downloaded_episodes": []int{1, 2, 3, 4, 5},
		"status":              "active",
		"enabled":             true,
	})
	if putExplicit.Code != http.StatusOK {
		t.Fatalf("explicit PUT = %d: %s", putExplicit.Code, putExplicit.Body.String())
	}
	got2, _ := svc.GetContent(ctx, created.ID)
	if got2.StartEpisode != 5 || got2.TotalEpisodes != 30 || len(got2.DownloadedEpisodes) != 5 {
		t.Fatalf("expected explicit episode update applied, got %+v", got2)
	}
}

// P2-2 regression: cross-instance backup restore must import custom templates and rebind subscriptions.
func TestImportBackupRestoresCustomTemplatesAcrossInstances(t *testing.T) {
	svcA, _, _ := newTestService(t)
	ctx := context.Background()

	customTpl, err := svcA.CreateRuleTemplate(ctx, RuleTemplateRequest{
		Name:        "自定义杜比4K",
		Description: "跨实例恢复测试模板",
		MediaType:   "movie",
		RuleConfig: &RuleConfig{
			Resolutions:        []string{"2160p"},
			HDRPreferred:       []string{"DoVi"},
			AllowSingleISO:     boolPtr(true),
			BlockDiscFragments: boolPtr(true),
		},
	})
	if err != nil {
		t.Fatalf("CreateRuleTemplate on A: %v", err)
	}
	_, err = svcA.CreateContent(ctx, ContentUpsertRequest{
		Title:          "沙丘2",
		MediaType:      "movie",
		TMDBID:         693134,
		Year:           2024,
		RuleTemplateID: &customTpl.ID,
	})
	if err != nil {
		t.Fatalf("CreateContent on A: %v", err)
	}
	backup, err := svcA.ExportBackup(ctx)
	if err != nil {
		t.Fatalf("ExportBackup on A: %v", err)
	}

	// Simulate different target IDs on fresh Instance B by creating an unrelated template first
	svcB, _, _ := newTestService(t)
	_, err = svcB.CreateRuleTemplate(ctx, RuleTemplateRequest{Name: "占位模板", MediaType: "all"})
	if err != nil {
		t.Fatalf("seed placeholder template on B: %v", err)
	}

	impRes, err := svcB.ImportBackup(ctx, BackupImportRequest{
		Mode:   "skip_existing",
		Backup: backup,
	})
	if err != nil {
		t.Fatalf("ImportBackup on B: %v", err)
	}
	if impRes.TemplatesAdded != 1 || impRes.Added != 1 {
		t.Fatalf("expected templates_added=1 added=1, got %+v", impRes)
	}
	listB, err := svcB.ListContents(ctx, ContentFilter{})
	if err != nil || len(listB.Items) != 1 {
		t.Fatalf("ListContents on B: err=%v len=%d", err, len(listB.Items))
	}
	restored := listB.Items[0]
	if restored.RuleTemplateID == nil || restored.RuleTemplateName != "自定义杜比4K" {
		t.Fatalf("expected restored subscription bound to imported template 自定义杜比4K, got id=%v name=%q", restored.RuleTemplateID, restored.RuleTemplateName)
	}
	if *restored.RuleTemplateID == customTpl.ID {
		// Because Instance B had a placeholder template at ID 3, new ID should be 4 != 3
		t.Fatalf("expected remapped template ID != old ID %d, got %d", customTpl.ID, *restored.RuleTemplateID)
	}
}

// P2-4 regression: invalid cron_expr returns HTTP 400; interval fallback fires on first tick.
func TestPopularConfigCronValidationAndFirstTickIntervalFallback(t *testing.T) {
	svc, r, _ := newTestService(t, WithChartProviders(
		&TMDBChartProvider{APIKey: ""},
	))
	ctx := context.Background()

	// 1. Invalid cron_expr rejected with HTTP 400
	badRec := doSubReq(t, r, http.MethodPut, "/api/subscription-center/popular/config", map[string]any{
		"enabled":          true,
		"cron_expr":        "invalid-cron-expr",
		"interval_minutes": 60,
		"dry_run_default":  true,
		"max_add_per_run":  5,
		"sources":          DefaultPopularSourcesConfig(),
	})
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid cron_expr PUT = %d want 400 (body=%s)", badRec.Code, badRec.Body.String())
	}

	// 2. Empty cron_expr (interval-only mode) accepted and triggers on FIRST tick (lastRunAt zero)
	okRec := doSubReq(t, r, http.MethodPut, "/api/subscription-center/popular/config", map[string]any{
		"enabled":          true,
		"cron_expr":        "",
		"interval_minutes": 60,
		"dry_run_default":  true,
		"max_add_per_run":  5,
		"sources":          PopularSourcesConfig{},
	})
	if okRec.Code != http.StatusOK {
		t.Fatalf("interval-only PUT = %d: %s", okRec.Code, okRec.Body.String())
	}

	var lastRunAt time.Time
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	svc.tickPopularScheduler(ctx, now, &lastRunAt)
	if lastRunAt.IsZero() {
		t.Fatal("expected interval fallback to trigger on first tick when lastRunAt is zero")
	}
	runs, err := svc.ListPopularRuns(ctx, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("expected 1 scheduled run after first tick, got len=%d err=%v", len(runs), err)
	}
}

// P2-5 regression: Douban items without year must recover year or be filtered when MinYear > 0.
func TestDoubanYearRecoveryAndUnknownYearFilteredWhenMinYearSet(t *testing.T) {
	doubanSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"subjects": []map[string]any{
				{"id": "1", "title": "老片无年份", "rate": "8.8"},
				{"id": "2", "title": "标题自带年份 (2025)", "rate": "8.5"},
				{"id": "3", "title": "经典旧片TMDB补全", "rate": "9.0"},
				{"id": "4", "title": "新片TMDB补全", "rate": "8.6"},
			},
		})
	}))
	defer doubanSrv.Close()

	resolver := &stubTMDBResolver{
		matches: map[string]*TMDBMetadataMatch{
			"经典旧片TMDB补全": {TMDBID: 7001, MediaType: "movie", Title: "经典旧片TMDB补全", Year: 2012},
			"新片TMDB补全":   {TMDBID: 7002, MediaType: "movie", Title: "新片TMDB补全", Year: 2024},
		},
	}

	svc, _, _ := newTestService(t,
		WithTMDBResolver(resolver),
		WithChartProviders(&DoubanChartProvider{BaseURL: doubanSrv.URL, HTTPClient: doubanSrv.Client()}),
	)
	ctx := context.Background()

	// Enable only douban_movie with MinYear = 2020
	cfg := PopularConfig{
		Enabled:                  false,
		DryRunDefault:            true,
		MaxAddPerRun:             10,
		SkipInLibrary:            true,
		SkipExistingSubscription: true,
		Sources: PopularSourcesConfig{
			DoubanMovie: PopularSourceConfig{Enabled: true, MinRating: 7.0, MinYear: 2020, MaxItems: 10},
		},
	}
	if _, err := svc.UpdatePopularConfig(ctx, cfg); err != nil {
		t.Fatalf("UpdatePopularConfig: %v", err)
	}

	dry := true
	run, err := svc.RunPopularOnce(ctx, PopularRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunPopularOnce: %v", err)
	}
	if run.WouldAddCount != 2 || run.FilteredCount != 2 {
		t.Fatalf("expected would_add=2 filtered=2, got %+v (items=%+v)", run, run.Items)
	}

	byTitle := map[string]PopularItem{}
	for _, it := range run.Items {
		byTitle[it.Title] = it
	}
	if byTitle["老片无年份"].Decision != "filtered" || !strings.Contains(byTitle["老片无年份"].Reason, "年份未知") {
		t.Fatalf("unknown-year Douban item must be filtered when MinYear>0, got %+v", byTitle["老片无年份"])
	}
	if byTitle["标题自带年份 (2025)"].Decision != "would_add" || byTitle["标题自带年份 (2025)"].Year != 2025 {
		t.Fatalf("title-year item should recover 2025 and pass, got %+v", byTitle["标题自带年份 (2025)"])
	}
	if byTitle["经典旧片TMDB补全"].Decision != "filtered" || byTitle["经典旧片TMDB补全"].Year != 2012 {
		t.Fatalf("TMDB-recovered 2012 item must be filtered, got %+v", byTitle["经典旧片TMDB补全"])
	}
	if byTitle["新片TMDB补全"].Decision != "would_add" || byTitle["新片TMDB补全"].Year != 2024 {
		t.Fatalf("TMDB-recovered 2024 item should pass, got %+v", byTitle["新片TMDB补全"])
	}
}

type cancelOnFetchProvider struct {
	cancel func()
}

func (p *cancelOnFetchProvider) Name() string               { return "tmdb" }
func (p *cancelOnFetchProvider) Supports(key string) bool   { return key == "tmdb_trending_movie" }
func (p *cancelOnFetchProvider) Fetch(ctx context.Context, _ string, _ int) ([]ChartItem, error) {
	if p.cancel != nil {
		p.cancel()
	}
	return nil, ctx.Err()
}

// P2-6 regression: canceling runCtx must still finalize popular_subscription_runs to a non-running terminal state.
func TestPopularRunFinalizesWithDetachedContextOnCancellation(t *testing.T) {
	baseCtx := context.Background()
	runCtx, cancel := context.WithCancel(baseCtx)
	defer cancel()

	svc, _, _ := newTestService(t, WithChartProviders(&cancelOnFetchProvider{cancel: cancel}))
	cfg := PopularConfig{
		DryRunDefault: true,
		MaxAddPerRun:  5,
		Sources: PopularSourcesConfig{
			TMDBTrendingMovie: PopularSourceConfig{Enabled: true, MinRating: 7.0, MinYear: 2020, MaxItems: 5},
		},
	}
	if _, err := svc.UpdatePopularConfig(baseCtx, cfg); err != nil {
		t.Fatalf("UpdatePopularConfig: %v", err)
	}

	dry := true
	run, err := svc.RunPopularOnce(runCtx, PopularRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunPopularOnce must finalize cleanly after context cancellation, got err: %v", err)
	}
	if run.Status == "running" || run.FinishedAt == "" {
		t.Fatalf("expected finalized non-running status with finished_at, got status=%q finished_at=%q", run.Status, run.FinishedAt)
	}
	persisted, err := svc.GetPopularRun(baseCtx, run.ID)
	if err != nil {
		t.Fatalf("GetPopularRun: %v", err)
	}
	if persisted.Status != "failed" || persisted.FinishedAt == "" || persisted.ErrorMessage == "" {
		t.Fatalf("expected persisted failed run with error_message, got %+v", persisted)
	}
}

// P1-1 regression: multi-source include_regex uses AND semantics, exclude_regex uses OR semantics,
// and isSingleISOFile strictly honors non-empty filename without letting .m2ts fragments slip through.
func TestP1_1_RuleEngineANDIncludeORExcludeAndSingleISOFilename(t *testing.T) {
	svc, _, _ := newTestService(t)
	ctx := context.Background()

	tpl, err := svc.CreateRuleTemplate(ctx, RuleTemplateRequest{
		Name:         "P1-1 Base Template",
		MediaType:    "movie",
		IncludeRegex: `(?i)2160p`,
		ExcludeRegex: `(?i)CAM`,
		RuleConfig: &RuleConfig{
			AllowSingleISO:     boolPtr(true),
			BlockDiscFragments: boolPtr(true),
		},
	})
	if err != nil {
		t.Fatalf("CreateRuleTemplate: %v", err)
	}

	compiled, err := svc.CompileRuleRequest(ctx, RuleCompileRequest{
		TemplateID:   &tpl.ID,
		IncludeRegex: `(?i)中字`,
		ExcludeRegex: `(?i)枪版`,
	})
	if err != nil {
		t.Fatalf("CompileRuleRequest: %v", err)
	}

	// Must satisfy BOTH template include_regex (2160p) AND override include_regex (中字)
	if r := compiled.Evaluate(RuleTestSample{Title: "Movie.2024.2160p.REMUX.mkv"}); r.Matched {
		t.Fatalf("expected missing 中字 to be rejected under AND semantics, got %+v", r)
	}
	if r := compiled.Evaluate(RuleTestSample{Title: "Movie.2024.1080p.中字.mkv"}); r.Matched {
		t.Fatalf("expected missing 2160p to be rejected under AND semantics, got %+v", r)
	}
	if r := compiled.Evaluate(RuleTestSample{Title: "Movie.2024.2160p.REMUX.中字.mkv"}); !r.Matched {
		t.Fatalf("expected matching both 2160p and 中字 to pass, got %+v", r)
	}
	// Must reject if EITHER template exclude_regex (CAM) OR override exclude_regex (枪版) matches
	if r := compiled.Evaluate(RuleTestSample{Title: "Movie.2024.2160p.CAM.中字.mkv"}); r.Matched {
		t.Fatalf("expected CAM to be rejected under OR exclude semantics")
	}
	if r := compiled.Evaluate(RuleTestSample{Title: "Movie.2024.2160p.枪版.中字.mkv"}); r.Matched {
		t.Fatalf("expected 枪版 to be rejected under OR exclude semantics")
	}

	// isSingleISOFile: non-empty filename must win over title; .m2ts fragment must NEVER be treated as single ISO
	if isSingleISOFile("Movie.2024.2160p.UHD.BluRay.iso", "00001.m2ts") {
		t.Fatal("00001.m2ts filename must never be classified as single ISO even if title ends with .iso")
	}
	if isSingleISOFile("Movie.2024.iso", "Movie.2024.mkv") {
		t.Fatal("non-iso filename must not be classified as single ISO")
	}
	if !isSingleISOFile("Movie 2024", "Movie.2024.2160p.BDMV.iso") {
		t.Fatal("single .iso filename with BDMV token must be classified as single ISO")
	}
	if r := compiled.Evaluate(RuleTestSample{
		Title:    "Movie.2024.2160p.中字.iso",
		Filename: "00001.m2ts",
	}); r.Matched {
		t.Fatalf("sample with .m2ts filename must be blocked even when title mentions .iso, got %+v", r)
	}
}

// P1-2 regression: manual transfer with candidate_slug hits searchCache without re-searching or inflating match_count,
// and normalizeSearchCandidate preserves quality metadata fields into rule evaluation.
func TestP1_2_SearchCacheTransferNoResearchAndMetadataEvaluation(t *testing.T) {
	searchCount := 0
	var transferredSlugs []string

	searcher := func(_ context.Context, q resources.Query) resources.Result {
		searchCount++
		// Simulate provider returning an ephemeral random slug every search call.
		ephemeralSlug := fmt.Sprintf("rand-slug-%d", searchCount)
		return resources.Result{
			AttemptedProviders: []string{"hdhive"},
			Items: []map[string]any{
				{
					"provider":          "hdhive",
					"slug":              ephemeralSlug,
					"title":             q.Title,
					"remark":            "官方精选",
					"description":       "特效字幕",
					"video_resolution":  []string{"2160p"},
					"source":            []string{"REMUX"},
					"video_codec":       []string{"HEVC"},
					"subtitle_language": []string{"中字"},
					"share_size":        "58 GB",
				},
			},
		}
	}
	transferer := func(_ context.Context, req TransferRequest) (*TransferOutcome, error) {
		transferredSlugs = append(transferredSlugs, req.Candidate.Slug)
		return &TransferOutcome{
			Triggered:  true,
			Success:    true,
			Provider:   req.Candidate.Provider,
			Candidate:  req.Candidate.Title,
			TargetPath: req.TargetPath,
		}, nil
	}

	svc, _, _ := newTestService(t, WithResourceSearcher(searcher), WithResourceTransferer(transferer))
	ctx := context.Background()

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "奥本海默",
		MediaType: "movie",
		TMDBID:    872585,
		Year:      2023,
	})
	if err != nil {
		t.Fatalf("CreateContent: %v", err)
	}

	// 1. Initial search: quality tags live in metadata fields, NOT in title; rule must still match & score!
	s1, err := svc.SearchContent(ctx, sub.ID, SearchContentRequest{AutoTransfer: false})
	if err != nil {
		t.Fatalf("SearchContent initial: %v", err)
	}
	if searchCount != 1 || s1.MatchedCount != 1 || len(s1.Candidates) != 1 {
		t.Fatalf("expected 1 matched candidate via metadata tags, got count=%d res=%+v", searchCount, s1)
	}
	firstSlug := s1.Candidates[0].Slug
	if s1.Candidates[0].Description != "特效字幕" || len(s1.Candidates[0].VideoResolution) != 1 {
		t.Fatalf("expected candidate metadata preserved, got %+v", s1.Candidates[0])
	}
	afterSearch, _ := svc.GetContent(ctx, sub.ID)
	if afterSearch.MatchCount != 1 {
		t.Fatalf("expected match_count=1 after initial search, got %d", afterSearch.MatchCount)
	}

	// 2. Manual transfer using ephemeral slug from s1 -> MUST hit searchCache, NOT call searcher again, NOT inflate match_count!
	s2, err := svc.SearchContent(ctx, sub.ID, SearchContentRequest{
		AutoTransfer:  true,
		CandidateSlug: firstSlug,
	})
	if err != nil {
		t.Fatalf("SearchContent manual transfer: %v", err)
	}
	if searchCount != 1 {
		t.Fatalf("expected cached transfer NOT to re-search providers, got searchCount=%d", searchCount)
	}
	if s2.Transfer == nil || !s2.Transfer.Success || len(transferredSlugs) != 1 || transferredSlugs[0] != firstSlug {
		t.Fatalf("expected cached candidate %q transferred, got transfer=%+v slugs=%v", firstSlug, s2.Transfer, transferredSlugs)
	}
	afterTransfer, _ := svc.GetContent(ctx, sub.ID)
	if afterTransfer.MatchCount != 1 {
		t.Fatalf("cached manual transfer must NOT inflate match_count, got %d", afterTransfer.MatchCount)
	}
}

type failingChartProvider struct {
	source string
}

func (p *failingChartProvider) Name() string             { return "fail" }
func (p *failingChartProvider) Supports(key string) bool { return key == p.source }
func (p *failingChartProvider) Fetch(_ context.Context, _ string, _ int) ([]ChartItem, error) {
	return nil, errors.New("upstream 503")
}

// P1-3 regression: valid cron is never overridden by shorter interval, all-sources-failed marks status=failed,
// and TV items never inherit DefaultMovieTemplateID when DefaultTVTemplateID is nil.
func TestP1_3_PopularSchedulerCronOnlyAllFailedStatusAndStrictTVTemplate(t *testing.T) {
	// 1. Valid cron must NOT be triggered by shorter interval_minutes when cron is not due
	svcCron, _, _ := newTestService(t, WithChartProviders(&TMDBChartProvider{APIKey: ""}))
	ctx := context.Background()
	_, err := svcCron.UpdatePopularConfig(ctx, PopularConfig{
		Enabled:         true,
		CronExpr:        "0 3 * * *", // daily at 03:00
		IntervalMinutes: 15,          // much shorter than cron!
		DryRunDefault:   true,
		MaxAddPerRun:    5,
		Sources:         PopularSourcesConfig{},
	})
	if err != nil {
		t.Fatalf("UpdatePopularConfig: %v", err)
	}
	lastRun := time.Date(2026, 12, 28, 3, 0, 0, 0, time.Local)
	tickTime := time.Date(2026, 12, 28, 4, 0, 0, 0, time.Local) // 1 hour later (> 15m interval), but next cron is tomorrow 03:00
	svcCron.tickPopularScheduler(ctx, tickTime, &lastRun)
	if runs, _ := svcCron.ListPopularRuns(ctx, 10); len(runs) != 0 {
		t.Fatalf("valid cron must NOT be prematurely triggered by interval_minutes, got %d runs", len(runs))
	}

	// 2. All enabled sources failing with 0 fetched items must produce status="failed" (not "partial")
	svcFail, _, _ := newTestService(t, WithChartProviders(&failingChartProvider{source: "tmdb_trending_movie"}))
	_, err = svcFail.UpdatePopularConfig(ctx, PopularConfig{
		DryRunDefault: true,
		MaxAddPerRun:  5,
		Sources: PopularSourcesConfig{
			TMDBTrendingMovie: PopularSourceConfig{Enabled: true, MinRating: 7.0, MinYear: 2020, MaxItems: 5},
		},
	})
	if err != nil {
		t.Fatalf("UpdatePopularConfig fail: %v", err)
	}
	dry := true
	failedRun, err := svcFail.RunPopularOnce(ctx, PopularRunRequest{DryRun: &dry})
	if err != nil {
		t.Fatalf("RunPopularOnce all-failed: %v", err)
	}
	if failedRun.Status != "failed" {
		t.Fatalf("expected status=failed when all enabled sources fail, got %q", failedRun.Status)
	}

	// 3. TV popular item must NOT inherit DefaultMovieTemplateID when DefaultTVTemplateID is nil
	tmdbTV := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"id": 99001, "name": "纯剧集测试", "first_air_date": "2025-03-01", "vote_average": 8.8},
			},
		})
	}))
	defer tmdbTV.Close()

	svcTV, _, _ := newTestService(t, WithChartProviders(
		&TMDBChartProvider{APIKey: "k", BaseURL: tmdbTV.URL, HTTPClient: tmdbTV.Client()},
	))
	movieTpl, err := svcTV.CreateRuleTemplate(ctx, RuleTemplateRequest{Name: "仅电影模板", MediaType: "movie"})
	if err != nil {
		t.Fatalf("create movie tpl: %v", err)
	}
	_, err = svcTV.UpdatePopularConfig(ctx, PopularConfig{
		DryRunDefault:          false,
		MaxAddPerRun:           5,
		DefaultMovieTemplateID: &movieTpl.ID,
		DefaultTVTemplateID:    nil,
		Sources: PopularSourcesConfig{
			TMDBTrendingTV: PopularSourceConfig{Enabled: true, MinRating: 7.0, MinYear: 2020, MaxItems: 5},
		},
	})
	if err != nil {
		t.Fatalf("UpdatePopularConfig TV: %v", err)
	}
	realRun := false
	tvRun, err := svcTV.RunPopularOnce(ctx, PopularRunRequest{DryRun: &realRun})
	if err != nil || tvRun.AddedCount != 1 {
		t.Fatalf("RunPopularOnce TV: err=%v run=%+v", err, tvRun)
	}
	subs, _ := svcTV.ListContents(ctx, ContentFilter{MediaType: "tv"})
	if len(subs.Items) != 1 || subs.Items[0].RuleTemplateID != nil {
		t.Fatalf("TV subscription must NOT inherit DefaultMovieTemplateID, got %+v", subs.Items)
	}
}

// P1-4 regression: preserve RuleConfig on partial update, transactional dedupe for concurrent tmdb_id=0 writes,
// backup import omitted enabled handling, ContentStats no double counting, and media-type-first default template lookup.
func TestP1_4_RuleConfigPreserveConcurrentDedupeBackupEnabledStatsAndDefaultTemplate(t *testing.T) {
	svc, r, _ := newTestService(t)
	ctx := context.Background()

	// 1. UpdateContent omitting RuleConfig must preserve existing RuleConfig
	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "规则保留测试",
		MediaType: "movie",
		TMDBID:    444001,
		Year:      2024,
		RuleConfig: &RuleConfig{
			Resolutions: []string{"2160p"},
			MustInclude: []string{"REMUX"},
			MinSizeGB:   20,
		},
	})
	if err != nil {
		t.Fatalf("CreateContent: %v", err)
	}
	updated, err := svc.UpdateContent(ctx, sub.ID, ContentUpsertRequest{
		Title:     "规则保留测试（改名）",
		MediaType: "movie",
		TMDBID:    444001,
		Year:      2024,
	})
	if err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}
	if len(updated.RuleConfig.MustInclude) != 1 || updated.RuleConfig.MustInclude[0] != "REMUX" || updated.RuleConfig.MinSizeGB != 20 {
		t.Fatalf("expected RuleConfig preserved on omitted update, got %+v", updated.RuleConfig)
	}

	// 2. Concurrent CreateContent with tmdb_id=0 must allow only 1 insert (no TOCTOU duplicate)
	const workers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount := 0
	dupCount := 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, cErr := svc.CreateContent(ctx, ContentUpsertRequest{
				Title:     "并发去重无TMDB剧",
				MediaType: "tv",
				Year:      2025,
				Season:    1,
			})
			mu.Lock()
			defer mu.Unlock()
			if cErr == nil {
				okCount++
			} else if errors.Is(cErr, ErrDuplicate) {
				dupCount++
			}
		}()
	}
	wg.Wait()
	if okCount != 1 || dupCount != workers-1 {
		t.Fatalf("expected exactly 1 insert and %d duplicates under concurrency, got ok=%d dup=%d", workers-1, okCount, dupCount)
	}

	// 3. ImportBackup: omitted enabled defaults to enabled=true,status=active; explicit enabled=false+status=active reconciles to paused
	impRec := doSubReq(t, r, http.MethodPost, "/api/subscription-center/contents/backup/import", map[string]any{
		"mode": "skip_existing",
		"subscriptions": []map[string]any{
			{"title": "省略enabled条目", "media_type": "movie", "tmdb_id": 880001, "year": 2024},
			{"title": "显式禁用条目", "media_type": "movie", "tmdb_id": 880002, "year": 2024, "enabled": false, "status": "active"},
			{"title": "已完成禁启用条目", "media_type": "movie", "tmdb_id": 880003, "year": 2024, "enabled": false, "status": "completed"},
		},
	})
	if impRec.Code != http.StatusOK {
		t.Fatalf("backup import = %d: %s", impRec.Code, impRec.Body.String())
	}
	allList, _ := svc.ListContents(ctx, ContentFilter{PageSize: 50})
	byTitle := map[string]ContentSubscription{}
	for _, it := range allList.Items {
		byTitle[it.Title] = it
	}
	if !byTitle["省略enabled条目"].Enabled || byTitle["省略enabled条目"].Status != "active" {
		t.Fatalf("omitted enabled should default to enabled=true,status=active, got %+v", byTitle["省略enabled条目"])
	}
	if byTitle["显式禁用条目"].Enabled || byTitle["显式禁用条目"].Status != "paused" {
		t.Fatalf("explicit enabled=false+active should reconcile to paused, got %+v", byTitle["显式禁用条目"])
	}

	// 4. ContentStats must NOT double-count completed (enabled=false) inside Paused
	if allList.Stats.Completed != 1 {
		t.Fatalf("expected completed=1, got %+v", allList.Stats)
	}
	if allList.Stats.Paused != 1 {
		t.Fatalf("expected paused=1 (excluding completed item with enabled=false), got %+v", allList.Stats)
	}

	// 5. GetDefaultRuleTemplate must NOT pick a movie-only is_default=1 template for a TV subscription when a TV/all template exists
	_, err = svc.CreateRuleTemplate(ctx, RuleTemplateRequest{
		Name:      "电影全局默认",
		MediaType: "movie",
		IsDefault: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("create movie-only default: %v", err)
	}
	tvDefault, err := svc.store.GetDefaultRuleTemplate(ctx, "tv")
	if err != nil {
		t.Fatalf("GetDefaultRuleTemplate(tv): %v", err)
	}
	if tvDefault.MediaType == "movie" {
		t.Fatalf("GetDefaultRuleTemplate(tv) must not return movie-only template, got %+v", tvDefault)
	}
}

// P1-5 regression: SSRF/IMDS validation, no-redirect X-API-KEY protection, and proxy credential redaction.
func TestP1_5_MPBaseURLValidationNoRedirectLeakAndProxyRedaction(t *testing.T) {
	// 1. validateMPBaseURL blocks IMDS, link-local, userinfo, query/fragment, and non-http schemes
	badURLs := []string{
		"http://169.254.169.254/latest/meta-data",
		"http://[::ffff:169.254.169.254]:80",
		"http://[fe80::1]:3000",
		"http://[fd00:ec2::254]/latest",
		"http://metadata.google.internal",
		"http://user:pass@moviepilot:3000",
		"http://moviepilot:3000?a=1",
		"http://moviepilot:3000#frag",
		"ftp://moviepilot:3000",
		"file:///etc/passwd",
	}
	for _, bad := range badURLs {
		if _, err := validateMPBaseURL(bad); err == nil {
			t.Fatalf("validateMPBaseURL(%q) must fail", bad)
		}
	}
	if got, err := validateMPBaseURL("http://127.0.0.1:3000/"); err != nil || got != "http://127.0.0.1:3000" {
		t.Fatalf("valid loopback URL failed: got=%q err=%v", got, err)
	}

	// 2. HTTP 302 redirect from MP server must NOT be followed and must NOT leak X-API-KEY to target
	const secretToken = "mp-redirect-secret-token-777"
	leakedToTarget := false
	evilTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-KEY") != "" || strings.Contains(r.URL.RawQuery, secretToken) {
			leakedToTarget = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer evilTarget.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, evilTarget.URL+"/steal", http.StatusFound)
	}))
	defer redirector.Close()

	svc, _, _ := newTestService(t, WithMoviePilotHTTPClient(redirector.Client()))
	_, err := svc.PreviewMPImport(context.Background(), MPImportPreviewRequest{
		Mode:    "api",
		BaseURL: redirector.URL,
		Token:   secretToken,
	})
	if err == nil {
		t.Fatal("expected error when MP server responds with 302 redirect")
	}
	if leakedToTarget {
		t.Fatal("302 redirect leaked X-API-KEY to external target!")
	}
	if strings.Contains(err.Error(), secretToken) {
		t.Fatalf("error message leaked secret token: %s", err.Error())
	}

	// 3. redactChartError strips proxy user:pass@ credentials
	rawErr := errors.New(`Get "https://api.themoviedb.org/3/trending": proxyconnect tcp: dial tcp http://alice:superSecretPass@proxy.local:7890: connection refused`)
	redacted := redactChartError(rawErr, "tmdb-api-key")
	if strings.Contains(redacted.Error(), "alice") || strings.Contains(redacted.Error(), "superSecretPass") {
		t.Fatalf("redactChartError failed to strip proxy credentials: %s", redacted.Error())
	}
	if !strings.Contains(redacted.Error(), "http://[REDACTED]@proxy.local:7890") {
		t.Fatalf("expected redacted proxy URI, got: %s", redacted.Error())
	}
}

type stubChartProvider struct {
	sourceKey string
	items     []ChartItem
}

func (p *stubChartProvider) Name() string { return "stub" }

func (p *stubChartProvider) Supports(sourceKey string) bool { return sourceKey == p.sourceKey }

func (p *stubChartProvider) Fetch(_ context.Context, _ string, _ int) ([]ChartItem, error) {
	return p.items, nil
}

func TestPopularEngine_TMDBEnrichmentPrefersTMDBPosterOverExternalURL(t *testing.T) {
	doubanPoster := "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg"
	bgmPoster := "https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg"

	prov := &stubChartProvider{
		sourceKey: "douban_movie",
		items: []ChartItem{
			{
				Source:     "douban_movie",
				MediaType:  "movie",
				Title:      "有TMDB海报的豆瓣片",
				Year:       2026,
				Rating:     8.5,
				PosterPath: doubanPoster,
			},
			{
				Source:     "douban_movie",
				MediaType:  "movie",
				Title:      "无TMDB海报的外部片",
				Year:       2026,
				Rating:     8.2,
				PosterPath: bgmPoster,
			},
			{
				Source:     "douban_movie",
				MediaType:  "movie",
				Title:      "空海报匹配TMDB片",
				Year:       2026,
				Rating:     8.0,
				PosterPath: "",
			},
		},
	}
	resolver := &stubTMDBResolver{
		matches: map[string]*TMDBMetadataMatch{
			"有TMDB海报的豆瓣片": {
				TMDBID:     700001,
				MediaType:  "movie",
				Year:       2026,
				PosterPath: "/tmdbPreferredPoster1.jpg",
			},
			"无TMDB海报的外部片": {
				TMDBID:     700002,
				MediaType:  "movie",
				Year:       2026,
				PosterPath: "",
			},
			"空海报匹配TMDB片": {
				TMDBID:     700003,
				MediaType:  "movie",
				Year:       2026,
				PosterPath: "/tmdbFilledPoster3.jpg",
			},
		},
	}

	svc, _, _ := newTestService(t, WithChartProviders(prov), WithTMDBResolver(resolver))
	ctx := context.Background()
	_, err := svc.UpdatePopularConfig(ctx, PopularConfig{
		Enabled:      true,
		MaxAddPerRun: 10,
		Sources: PopularSourcesConfig{
			DoubanMovie: PopularSourceConfig{Enabled: true, MaxItems: 10},
		},
	})
	if err != nil {
		t.Fatalf("UpdatePopularConfig: %v", err)
	}

	dryRun := false
	run, err := svc.RunPopularOnce(ctx, PopularRunRequest{DryRun: &dryRun})
	if err != nil {
		t.Fatalf("RunPopularOnce: %v", err)
	}
	if run.AddedCount != 3 {
		t.Fatalf("expected 3 added items, got %+v", run)
	}

	listed, err := svc.ListContents(ctx, ContentFilter{PageSize: 20})
	if err != nil {
		t.Fatalf("ListContents: %v", err)
	}
	byTitle := map[string]ContentSubscription{}
	for _, it := range listed.Items {
		byTitle[it.Title] = it
	}
	if got := byTitle["有TMDB海报的豆瓣片"].PosterPath; got != "/tmdbPreferredPoster1.jpg" {
		t.Fatalf("expected TMDB poster to override Douban external URL, got %q", got)
	}
	if got := byTitle["无TMDB海报的外部片"].PosterPath; got != bgmPoster {
		t.Fatalf("expected original external URL retained when TMDB match has no poster, got %q", got)
	}
	if got := byTitle["空海报匹配TMDB片"].PosterPath; got != "/tmdbFilledPoster3.jpg" {
		t.Fatalf("expected TMDB poster filled for empty poster, got %q", got)
	}
}

func TestBangumiChartProvider_NormalizesHTTPPosterURL(t *testing.T) {
	bgmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"items": []map[string]any{
					{
						"id":       1,
						"name":     "Anime A",
						"name_cn":  "番剧HTTP升级",
						"air_date": "2026-04-01",
						"images": map[string]any{
							"large": "http://lain.bgm.tv/pic/cover/l/44/89/707667_JL0l8.jpg",
						},
					},
					{
						"id":       2,
						"name":     "Anime B",
						"name_cn":  "番剧端口80升级",
						"air_date": "2026-04-02",
						"images": map[string]any{
							"common": "http://LAIN.BGM.TV:80/pic/cover/c/0a/ff/998877_xy-1.jpg",
						},
					},
					{
						"id":       3,
						"name":     "Anime C",
						"name_cn":  "番剧非80端口不误改",
						"air_date": "2026-04-03",
						"images": map[string]any{
							"large": "http://lain.bgm.tv:8080/pic/cover/l/8f/2a/123456_AbCdE.jpg",
						},
					},
					{
						"id":       4,
						"name":     "Anime D",
						"name_cn":  "番剧非白名单域名不误改",
						"air_date": "2026-04-04",
						"images": map[string]any{
							"medium": "http://evil.example/pic/cover/l/8f/2a/123456_AbCdE.jpg",
						},
					},
				},
			},
		})
	}))
	defer bgmSrv.Close()

	prov := &BangumiChartProvider{BaseURL: bgmSrv.URL, HTTPClient: bgmSrv.Client()}
	items, err := prov.Fetch(context.Background(), "bangumi_calendar", 10)
	if err != nil {
		t.Fatalf("BangumiChartProvider.Fetch: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("expected 4 items, got %d", len(items))
	}
	wantPosters := []string{
		"https://lain.bgm.tv/pic/cover/l/44/89/707667_JL0l8.jpg",
		"https://lain.bgm.tv/pic/cover/c/0a/ff/998877_xy-1.jpg",
		"http://lain.bgm.tv:8080/pic/cover/l/8f/2a/123456_AbCdE.jpg",
		"http://evil.example/pic/cover/l/8f/2a/123456_AbCdE.jpg",
	}
	for i, want := range wantPosters {
		if items[i].PosterPath != want {
			t.Fatalf("item[%d] (%s) PosterPath = %q, want %q", i, items[i].Title, items[i].PosterPath, want)
		}
	}
}
