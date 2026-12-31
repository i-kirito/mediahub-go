package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
)

type stubUnifiedSiteProvider struct {
	key         string
	displayName string
	candidates  []resourcehub.Candidate
	searchCalls int
}

func (s *stubUnifiedSiteProvider) Key() string         { return s.key }
func (s *stubUnifiedSiteProvider) DisplayName() string { return s.displayName }
func (s *stubUnifiedSiteProvider) Capabilities() resourcehub.Capabilities {
	return resourcehub.Capabilities{Search: true, Supports115: true, SupportsMagnet: true}
}
func (s *stubUnifiedSiteProvider) Search(_ context.Context, _ resourcehub.ProviderConfig, _ resourcehub.SearchQuery) (*resourcehub.SearchResult, error) {
	s.searchCalls++
	return &resourcehub.SearchResult{Provider: s.key, Candidates: s.candidates}, nil
}
func (s *stubUnifiedSiteProvider) Ping(context.Context, resourcehub.ProviderConfig) (*resourcehub.PingResult, error) {
	return &resourcehub.PingResult{Provider: s.key, OK: true, Status: "ok"}, nil
}
func (s *stubUnifiedSiteProvider) Checkin(context.Context, resourcehub.ProviderConfig) (*resourcehub.CheckinResult, error) {
	return &resourcehub.CheckinResult{Provider: s.key, OK: true}, nil
}
func (s *stubUnifiedSiteProvider) Unlock(context.Context, resourcehub.ProviderConfig, resourcehub.UnlockRequest) (*resourcehub.UnlockResult, error) {
	return &resourcehub.UnlockResult{Provider: s.key, OK: true}, nil
}

type stubUnifiedCloud115 struct {
	lastShareCID   string
	lastOfflineCID string
	lastShareURL   string
	lastOfflineURL string
}

func (c *stubUnifiedCloud115) Configured() bool { return true }
func (c *stubUnifiedCloud115) ListFolders(context.Context, string) ([]plugins.Cloud115Folder, error) {
	return nil, nil
}
func (c *stubUnifiedCloud115) UploadFile(context.Context, string, string, int64) (*plugins.Cloud115TransferResult, error) {
	return nil, nil
}
func (c *stubUnifiedCloud115) TransferShare(_ context.Context, shareURL, _ string, cid string) (*plugins.Cloud115TransferResult, error) {
	c.lastShareURL = shareURL
	c.lastShareCID = cid
	return &plugins.Cloud115TransferResult{Success: true}, nil
}
func (c *stubUnifiedCloud115) CreateOfflineTask(_ context.Context, rawURL, cid string) (map[string]any, error) {
	c.lastOfflineURL = rawURL
	c.lastOfflineCID = cid
	return map[string]any{"ok": true, "submitted": true, "target_cid": cid}, nil
}

func setupUnifiedSourcesHarness(t *testing.T) (
	*resourcehub.Service,
	*plugins.Service,
	*library.Service,
	*community.Service,
	*resources.MultiSourceRouter,
	*stubUnifiedCloud115,
	*stubUnifiedSiteProvider,
	*stubUnifiedSiteProvider,
) {
	t.Helper()
	ctx := context.Background()
	mgr := openP2TestDB(t)

	drive := &stubUnifiedCloud115{}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithSecretKey([]byte("0123456789abcdef0123456789abcdef")),
		plugins.WithCloud115Client(drive),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins EnsureSchema: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"enabled":    true,
		"dry_run":    false,
		"target_cid": "10001",
	}, "test"); err != nil {
		t.Fatalf("save cloud115 config: %v", err)
	}

	hubSvc := resourcehub.NewService(
		resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("0123456789abcdef0123456789abcdef")),
	)
	if err := hubSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("resourcehub EnsureSchema: %v", err)
	}

	sidhubProv := &stubUnifiedSiteProvider{
		key:         "sidhub",
		displayName: "SidHub",
		candidates: []resourcehub.Candidate{
			{
				ID:           "sh-1",
				Provider:     "sidhub",
				Title:        "三体 2024 4K HDR",
				Filename:     "Three.Body.S01.2160p.mkv",
				LinkType:     "115",
				ShareURL:     "https://115.com/s/shcode123",
				Passcode:     "abcd",
				SizeText:     "42.5 GB",
				DetailURL:    "https://sidhub.example/item/1",
				Transferable: true,
			},
		},
	}
	mikanProv := &stubUnifiedSiteProvider{
		key:         "mikan",
		displayName: "蜜柑计划",
		candidates: []resourcehub.Candidate{
			{
				ID:           "mk-1",
				Provider:     "mikan",
				Title:        "三体 S01 1080p",
				LinkType:     "magnet",
				Magnet:       "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
				SizeText:     "12.0 GB",
				DetailURL:    "https://mikan.example/torrent/1",
				Transferable: true,
			},
		},
	}
	hubSvc.RegisterProvider(sidhubProv)
	hubSvc.RegisterProvider(mikanProv)

	// Configure subscription-center sources:
	// - hdhive: enabled (priority 10)
	// - sidhub: enabled (priority 20)
	// - mikan: enabled (priority 30)
	// - aiying: DISABLED (must NOT appear in default SearchAll!)
	// - tg_monitor: DISABLED
	// - all other sites: DISABLED
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE subscription_legacy_sources SET enabled = 0`); err != nil {
		t.Fatalf("disable legacy sources: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE subscription_legacy_sources SET enabled = 1, priority = 10 WHERE source_key = 'hdhive'`); err != nil {
		t.Fatalf("enable hdhive: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE resource_provider_configs SET enabled = 0`); err != nil {
		t.Fatalf("disable site sources: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE resource_provider_configs SET enabled = 1, priority = 20 WHERE provider_key = 'sidhub'`); err != nil {
		t.Fatalf("enable sidhub: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE resource_provider_configs SET enabled = 1, priority = 30 WHERE provider_key = 'mikan'`); err != nil {
		t.Fatalf("enable mikan: %v", err)
	}

	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library EnsureSchema: %v", err)
	}
	libSvc.StartGapAutoFillWorker(ctx)
	t.Cleanup(libSvc.StopGapAutoFillWorker)
	commSvc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithPrincipalResolver(func(*http.Request) (*auth.Principal, bool) {
			return &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin", Permissions: []string{"all"}}, true
		}),
	)
	if err := commSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("community EnsureSchema: %v", err)
	}

	router := &resources.MultiSourceRouter{
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			return []map[string]any{{"slug": "hd-1", "title": "三体 影巢 4K", "pan_type": "115", "is_unlocked": true}}, nil
		},
		Aiying: func(context.Context, resources.Query) ([]map[string]any, error) {
			t.Error("disabled aiying source must NOT be queried in default SearchAll")
			return nil, nil
		},
	}
	router.DynamicSearchAll = NewDynamicMultiSourceSearchAll(router, hubSvc, pluginsSvc, libSvc, mgr.MediaHub.Reader)

	libSvc.AttachResourceRouter(router, pluginsSvc)
	libSvc.AttachUnifiedManualTransfer(NewUnifiedManualTransferer(router, hubSvc, pluginsSvc, libSvc, mgr.MediaHub.Reader))
	libSvc.AttachRefinerNativeTransfer(NewRefinerNativeTransferer(pluginsSvc, libSvc, nil))
	libSvc.AttachRequestPendingMarker(commSvc.MarkRequestWaitingLibrary)
	commSvc.AttachResourceRouter(router, libSvc.TransferAiyingResource)

	return hubSvc, pluginsSvc, libSvc, commSvc, router, drive, sidhubProv, mikanProv
}

func TestDynamicMultiSourceSearchAllOnlyEnabledSourcesAndPriorityOrder(t *testing.T) {
	ctx := context.Background()
	hubSvc, pluginsSvc, libSvc, commSvc, router, _, _, _ := setupUnifiedSourcesHarness(t)

	// 1. Router SearchAll returns ONLY enabled sources [hdhive, sidhub, mikan] in priority order.
	res := router.SearchAll(ctx, resources.Query{Title: "三体", MediaType: "tv", Season: 1, Mode: "all", Limit: 20})
	wantOrder := []string{"hdhive", "sidhub", "mikan"}
	if !reflect.DeepEqual(res.AttemptedProviders, wantOrder) {
		t.Fatalf("attempted=%v want %v", res.AttemptedProviders, wantOrder)
	}
	if slices.Contains(res.AttemptedProviders, "aiying") || slices.Contains(res.AttemptedProviders, "tg_monitor") {
		t.Fatalf("disabled sources leaked into attempted_providers: %v", res.AttemptedProviders)
	}
	if res.ProviderLabels["hdhive"] != "影巢" || res.ProviderLabels["sidhub"] == "" || res.ProviderLabels["mikan"] == "" {
		t.Fatalf("missing provider_labels: %+v", res.ProviderLabels)
	}
	if len(res.Items) != 3 {
		t.Fatalf("expected 3 items across 3 enabled sources, got %d (%+v)", len(res.Items), res.Items)
	}
	if res.Items[1]["provider"] != "sidhub" || res.Items[1]["provider_label"] == "" || res.Items[1]["detail_url"] != "https://sidhub.example/item/1" {
		t.Fatalf("sidhub item missing normalized fields: %+v", res.Items[1])
	}

	// 2. Explicit disabled provider request returns Disabled reason (supporting "tg" -> "tg_monitor" alias).
	dis := router.SearchAll(ctx, resources.Query{Title: "三体", Providers: []string{"aiying", "tg"}})
	if !reflect.DeepEqual(dis.AttemptedProviders, []string{"aiying", "tg_monitor"}) {
		t.Fatalf("unexpected explicit attempted=%v", dis.AttemptedProviders)
	}
	if dis.Reasons["aiying"] != resources.Disabled || dis.Reasons["tg_monitor"] != resources.Disabled {
		t.Fatalf("expected disabled reasons, got %+v", dis.Reasons)
	}

	// 3. NewGapResourcePipeline Sources() only returns enabled sources.
	gapPipe := NewGapResourcePipeline(router, hubSvc, pluginsSvc, libSvc, nil)
	gapSources, err := gapPipe.Sources(ctx)
	if err != nil {
		t.Fatalf("gapPipe.Sources: %v", err)
	}
	if !reflect.DeepEqual(gapSources, wantOrder) {
		t.Fatalf("gapPipe.Sources=%v want %v", gapSources, wantOrder)
	}

	// 4. Community /api/manage/requests/resources/search returns provider_labels & only enabled attempted_providers.
	commRouter := chi.NewRouter()
	commSvc.MountAdminRoutes(commRouter)
	req := httptest.NewRequest(http.MethodPost, "/api/manage/requests/resources/search", strings.NewReader(`{"mode":"all","title":"三体","media_type":"tv","season":1}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	commRouter.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("requests search = %d: %s", rec.Code, rec.Body.String())
	}
	var commResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &commResp); err != nil {
		t.Fatal(err)
	}
	labels, _ := commResp["provider_labels"].(map[string]any)
	if labels["sidhub"] == nil || labels["mikan"] == nil || labels["aiying"] != nil {
		t.Fatalf("unexpected community provider_labels: %+v", labels)
	}
}

func TestUnifiedGapsAndRefinerSearchAndTransferRoutes(t *testing.T) {
	ctx := context.Background()
	_, _, libSvc, commSvc, _, drive, _, _ := setupUnifiedSourcesHarness(t)

	// Create a pending request so mark_request_pending can be verified.
	reqRec, _, err := commSvc.SubmitRequest(ctx, community.SubmitRequestInput{
		TMDBID: 108545, MediaType: "tv", Title: "三体", Season: 1,
	}, "u1", "tester")
	if err != nil || reqRec == nil {
		t.Fatalf("SubmitRequest: %v", err)
	}

	httpRouter := chi.NewRouter()
	libSvc.MountRoutes(httpRouter)

	// 1. POST /api/gaps/search_hdhive returns dynamic multi-source results + provider_labels + attempted_providers.
	rec := httptest.NewRecorder()
	httpRouter.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/gaps/search_hdhive",
		strings.NewReader(`{"mode":"all","title":"三体","tmdb_id":108545,"season":1,"episodes":[1]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("gaps search = %d: %s", rec.Code, rec.Body.String())
	}
	var gapResp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &gapResp); err != nil {
		t.Fatal(err)
	}
	if _, ok := gapResp["provider_labels"].(map[string]any); !ok {
		t.Fatalf("gaps search missing provider_labels: %s", rec.Body.String())
	}
	if dataArr, _ := gapResp["data"].([]any); len(dataArr) != 3 {
		t.Fatalf("expected 3 items from enabled sources in gaps search, got %d: %s", len(dataArr), rec.Body.String())
	}

	// 2. POST /api/gaps/download_hdhive transfers a mikan magnet with exact_target_cid & marks request waiting.
	dlBody, _ := json.Marshal(map[string]any{
		"source":               "mikan",
		"slug":                 "mikan:mk-1",
		"title":                "三体 S01 1080p",
		"series_name":          "三体",
		"media_type":           "tv",
		"tmdb_id":              108545,
		"season":               1,
		"magnet":               "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		"target_cid":           "777888",
		"exact_target_cid":     true,
		"mark_request_pending": true,
	})
	dlRec := httptest.NewRecorder()
	httpRouter.ServeHTTP(dlRec, httptest.NewRequest(http.MethodPost, "/api/gaps/download_hdhive", bytes.NewReader(dlBody)))
	if dlRec.Code != http.StatusOK {
		t.Fatalf("gaps download_hdhive = %d: %s", dlRec.Code, dlRec.Body.String())
	}
	var dlResp map[string]any
	if err := json.Unmarshal(dlRec.Body.Bytes(), &dlResp); err != nil {
		t.Fatal(err)
	}
	if dlResp["status"] != "success" || dlResp["provider"] != "mikan" || dlResp["request_marked_waiting"] != true {
		t.Fatalf("unexpected mikan transfer response: %+v", dlResp)
	}
	if drive.lastOfflineCID != "777888" {
		t.Fatalf("expected exact_target_cid=777888, got %q", drive.lastOfflineCID)
	}

	// 3. GET /api/refiner/search/all returns provider_labels & attempted_providers.
	refAllRec := httptest.NewRecorder()
	httpRouter.ServeHTTP(refAllRec, httptest.NewRequest(http.MethodGet, "/api/refiner/search/all?keyword=%E4%B8%89%E4%BD%93&media_type=tv&tmdb_id=108545", nil))
	if refAllRec.Code != http.StatusOK {
		t.Fatalf("refiner search all = %d: %s", refAllRec.Code, refAllRec.Body.String())
	}
	var refAllResp map[string]any
	if err := json.Unmarshal(refAllRec.Body.Bytes(), &refAllResp); err != nil {
		t.Fatal(err)
	}
	if _, ok := refAllResp["provider_labels"].(map[string]any); !ok {
		t.Fatalf("refiner search all missing provider_labels: %s", refAllRec.Body.String())
	}

	// 4. GET /api/refiner/search/sidhub returns 200 (not 400); invalid_src still returns 400.
	refSidRec := httptest.NewRecorder()
	httpRouter.ServeHTTP(refSidRec, httptest.NewRequest(http.MethodGet, "/api/refiner/search/sidhub?keyword=%E4%B8%89%E4%BD%93", nil))
	if refSidRec.Code != http.StatusOK {
		t.Fatalf("refiner search sidhub = %d: %s", refSidRec.Code, refSidRec.Body.String())
	}
	refBadRec := httptest.NewRecorder()
	httpRouter.ServeHTTP(refBadRec, httptest.NewRequest(http.MethodGet, "/api/refiner/search/invalid_src?keyword=%E4%B8%89%E4%BD%93", nil))
	if refBadRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid_src, got %d", refBadRec.Code)
	}

	// 5. POST /api/refiner/download/transfer supports resourcehub site source with exact_target_cid.
	refTrBody, _ := json.Marshal(map[string]any{
		"provider":         "sidhub",
		"slug":             "sidhub:sh-1",
		"title":            "三体 2024 4K HDR",
		"media_type":       "tv",
		"tmdb_id":          108545,
		"share_url":        "https://115.com/s/shcode123",
		"passcode":         "abcd",
		"detail_url":       "https://sidhub.example/item/1",
		"target_cid":       "999001",
		"exact_target_cid": true,
	})
	refTrRec := httptest.NewRecorder()
	httpRouter.ServeHTTP(refTrRec, httptest.NewRequest(http.MethodPost, "/api/refiner/download/transfer", bytes.NewReader(refTrBody)))
	if refTrRec.Code != http.StatusOK {
		t.Fatalf("refiner transfer sidhub = %d: %s", refTrRec.Code, refTrRec.Body.String())
	}
	if drive.lastShareCID != "999001" {
		t.Fatalf("expected refiner sidhub exact_target_cid=999001, got %q", drive.lastShareCID)
	}
}
