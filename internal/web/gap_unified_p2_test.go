package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func openP2TestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func loginTestCookie(t *testing.T, handler http.Handler, username, password string) *http.Cookie {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": username, "password": password})
	req := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/login", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s = %d: %s", username, rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			return c
		}
	}
	t.Fatalf("missing session cookie for %s", username)
	return nil
}

func TestGapPromoteEndpointAuthoritativeMetadataIdempotentAndAuth(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)

	localAuth := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 mgr.MediaHub,
		JWTSecret:          "promote-test-secret-0123456789abcdef",
		LocalAuthEnabled:   &localAuth,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "admin-test-password",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}
	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("subscription schema: %v", err)
	}

	// Seed authoritative gap_records row for series-42.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_records (series_id, series_name, tmdb_id, season_number, episode_number, status, created_at)
		VALUES ('series-42', '权力的游戏', '1399', 2, 5, 0, '2026-12-29T00:00:00Z')
	`); err != nil {
		t.Fatalf("seed gap_records: %v", err)
	}

	// Seed local sub_admin with ["gaps", "all"].
	subHash, err := bcrypt.GenerateFromPassword([]byte("sub-pass-123"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO local_users (id, username, password_hash, role, is_enabled, permissions) VALUES (11, 'gapsub', ?, 'sub_admin', 1, '["gaps","all"]')`,
		string(subHash)); err != nil {
		t.Fatalf("seed sub_admin: %v", err)
	}

	handler := NewMainHandler(Dependencies{
		DB:           mgr,
		Auth:         authSvc,
		Library:      libSvc,
		Subscription: subSvc,
	})

	adminCookie := loginTestCookie(t, handler, "admin", "admin-test-password")
	subCookie := loginTestCookie(t, handler, "gapsub", "sub-pass-123")

	// 1. Sub-admin with gaps/all MUST still be forbidden (RequireAdmin).
	reqSub := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/series-42/promote",
		strings.NewReader(`{"season":2}`))
	reqSub.Header.Set("Content-Type", "application/json")
	reqSub.Header.Set("Origin", "http://mediahub.local")
	reqSub.AddCookie(subCookie)
	recSub := httptest.NewRecorder()
	handler.ServeHTTP(recSub, reqSub)
	if recSub.Code != http.StatusForbidden {
		t.Fatalf("sub_admin promote = %d want 403: %s", recSub.Code, recSub.Body.String())
	}

	// 2. Cross-origin CSRF attempt rejected (403).
	reqBadOrigin := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/series-42/promote",
		strings.NewReader(`{"season":2}`))
	reqBadOrigin.Header.Set("Content-Type", "application/json")
	reqBadOrigin.Header.Set("Origin", "https://evil.example")
	reqBadOrigin.AddCookie(adminCookie)
	recBadOrigin := httptest.NewRecorder()
	handler.ServeHTTP(recBadOrigin, reqBadOrigin)
	if recBadOrigin.Code != http.StatusForbidden {
		t.Fatalf("admin promote cross-origin = %d want 403: %s", recBadOrigin.Code, recBadOrigin.Body.String())
	}

	// 3. Admin promote with conflicting client title/tmdb_id must trust server metadata.
	bodyBytes, _ := json.Marshal(map[string]any{
		"season":  2,
		"tmdb_id": 999999,
		"title":   "ClientSpoofedTitle",
		"year":    2012,
	})
	req := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/series-42/promote", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://mediahub.local")
	req.AddCookie(adminCookie)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin promote = %d want 200: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Status  string                           `json:"status"`
		Created bool                             `json:"created"`
		Data    subscription.ContentSubscription `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal promote response: %v", err)
	}
	if !resp.Created {
		t.Fatalf("first promote must report created=true")
	}
	if resp.Data.Title != "权力的游戏" || resp.Data.TMDBID != 1399 || resp.Data.Season != 2 {
		t.Fatalf("expected server-authoritative metadata, got %+v", resp.Data)
	}
	if resp.Data.SourceTag != "gap_autofill" || !resp.Data.Enabled || resp.Data.Status != "active" {
		t.Fatalf("expected active gap_autofill subscription, got %+v", resp.Data)
	}
	if resp.Data.RuleTemplateID == nil || *resp.Data.RuleTemplateID <= 0 {
		t.Fatalf("expected default TV rule template attached, got %+v", resp.Data.RuleTemplateID)
	}

	// 4. Second promote is idempotent (same ID, created=false, no duplicate).
	req2 := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/series-42/promote", strings.NewReader(`{"season":2}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Origin", "http://mediahub.local")
	req2.AddCookie(adminCookie)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second promote = %d want 200: %s", rec2.Code, rec2.Body.String())
	}
	var resp2 struct {
		Created bool                             `json:"created"`
		Data    subscription.ContentSubscription `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("unmarshal second promote: %v", err)
	}
	if resp2.Created || resp2.Data.ID != resp.Data.ID {
		t.Fatalf("expected idempotent update on ID %d, got created=%v id=%d", resp.Data.ID, resp2.Created, resp2.Data.ID)
	}
}

func TestGapRunSlotSerializesGapAndSubscriptionWithoutDeadlock(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	mgr := openP2TestDB(t)

	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	libSvc.StartGapAutoFillWorker(ctx)
	defer libSvc.StopGapAutoFillWorker()

	var inFlight atomic.Int32
	var maxOverlap atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := libSvc.WithGapRunSlot(ctx, func(runCtx context.Context) {
				cur := inFlight.Add(1)
				for {
					prev := maxOverlap.Load()
					if cur <= prev || maxOverlap.CompareAndSwap(prev, cur) {
						break
					}
				}
				time.Sleep(25 * time.Millisecond)
				inFlight.Add(-1)
			}); err != nil {
				t.Errorf("WithGapRunSlot: %v", err)
			}
		}()
	}
	wg.Wait()
	if maxOverlap.Load() != 1 {
		t.Fatalf("expected strictly serialized execution (maxOverlap=1), got %d", maxOverlap.Load())
	}
}

func TestGapUnifiedPipelineLazyAnchorMaxCreditAndActiveSubSkip(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)

	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"0":   {{CID: "100", Name: "115转存"}},
			"100": {{CID: "101", Name: "电影"}, {CID: "102", Name: "剧集"}},
		},
	}
	stubHive := &stubUnifiedHDHiveClient{}
	secretKey := []byte("0123456789abcdef0123456789abcdef")

	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithSecretKey(secretKey),
		plugins.WithCloud115Client(stub115),
		plugins.WithHDHiveClient(stubHive),
		plugins.WithDryRun(false),
	)
	if err := pluginsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("plugins schema: %v", err)
	}
	enabled := true
	for _, id := range []string{"cloud115", "hdhive"} {
		if _, err := pluginsSvc.TogglePlugin(ctx, id, &enabled); err != nil {
			t.Fatalf("enable %s: %v", id, err)
		}
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "100"}, "test"); err != nil {
		t.Fatalf("save cloud115: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "hdhive", map[string]any{"dry_run": false, "unlock_points_limit": 0, "unlock_rate_count": 20}, "test"); err != nil {
		t.Fatalf("save hdhive: %v", err)
	}
	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("subscription schema: %v", err)
	}
	hubSvc := resourcehub.NewService(resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, secretKey))
	if err := hubSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("resourcehub schema: %v", err)
	}

	gapPipe := NewGapResourcePipeline(nil, hubSvc, pluginsSvc, libSvc, mgr.MediaHub.Reader)
	sources, err := gapPipe.Sources(ctx)
	if err != nil {
		t.Fatalf("gapPipe.Sources: %v", err)
	}
	if len(sources) == 0 || !strings.Contains(strings.Join(sources, ","), "sidhub") || !strings.Contains(strings.Join(sources, ","), "hdhive") {
		t.Fatalf("expected unified sources to include sidhub and hdhive, got %v", sources)
	}
	libSvc.AttachGapResourcePipeline(gapPipe)
	libSvc.StartGapAutoFillWorker(ctx)
	defer libSvc.StopGapAutoFillWorker()

	q := resources.Query{
		SeriesID:  "s-lazy",
		Title:     "测试剧集",
		TMDBID:    77777,
		Year:      2025,
		Season:    1,
		MediaType: "tv",
		Episodes:  []int{3},
	}

	// 1. Unverified 115 share link MUST fail before creating empty TMDB anchor directory.
	_, err = gapPipe.Transfer(ctx, q, "sidhub", map[string]any{
		"provider":  "sidhub",
		"slug":      "sidhub:dead-1",
		"title":     "测试剧集 S01E03 2160p",
		"share_url": "https://115.com/s/swinvalid999",
	}, []int{3})
	if err == nil {
		t.Fatalf("expected unverified 115 share to be rejected before folder creation")
	}
	if len(stub115.created) != 0 {
		t.Fatalf("must not create empty TMDB anchor directory on failed 115 check, created=%v", stub115.created)
	}

	// 2. Paid HDHive candidate MUST be rejected when max_credit=0 without creating any folder.
	_, err = gapPipe.Transfer(ctx, q, resources.HDHive, map[string]any{
		"provider":            resources.HDHive,
		"slug":                "hd-paid-1",
		"title":               "测试剧集 S01E03 2160p",
		"unlock_points":       5,
		"unlock_points_known": true,
	}, []int{3})
	if err == nil || resources.Reason(err) != resources.PointsExceeded {
		t.Fatalf("expected paid HDHive rejected with PointsExceeded, got %v", err)
	}
	if len(stub115.created) != 0 {
		t.Fatalf("must not create empty folder when max_credit blocks unlock, created=%v", stub115.created)
	}

	// 3. Active TV subscription skips gap season (subscription_seasons_skipped=1).
	if _, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:     "已追更剧集",
		MediaType: "tv",
		TMDBID:    54321,
		Season:    1,
		SourceTag: "manual",
	}); err != nil {
		t.Fatalf("create active TV subscription: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_records (series_id, series_name, tmdb_id, season_number, episode_number, status, created_at)
		VALUES ('s-subbed', '已追更剧集', '54321', 1, 2, 0, '2026-12-29T00:00:00Z')
	`); err != nil {
		t.Fatalf("seed gap_records: %v", err)
	}
	localAuth := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 mgr.MediaHub,
		JWTSecret:          "gap-skip-test-secret-0123456789abcdef",
		LocalAuthEnabled:   &localAuth,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "admin-test-password",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}
	h := NewMainHandler(Dependencies{DB: mgr, Auth: authSvc, Library: libSvc, Subscription: subSvc})
	admCookie := loginTestCookie(t, h, "admin", "admin-test-password")
	toggleReq := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/gaps/auto-fill/toggle-all", strings.NewReader(`{"enabled":true}`))
	toggleReq.Header.Set("Content-Type", "application/json")
	toggleReq.Header.Set("Origin", "http://mediahub.local")
	toggleReq.AddCookie(admCookie)
	toggleRec := httptest.NewRecorder()
	h.ServeHTTP(toggleRec, toggleReq)
	if toggleRec.Code != http.StatusOK {
		t.Fatalf("toggle-all = %d: %s", toggleRec.Code, toggleRec.Body.String())
	}
	req := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/gaps/auto-fill/run", strings.NewReader(`{"dry_run":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://mediahub.local")
	req.AddCookie(admCookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/gaps/auto-fill/run dry_run = %d: %s", rec.Code, rec.Body.String())
	}
	var runResp struct {
		Status string `json:"status"`
		Data   struct {
			Series                  int `json:"series"`
			SubscriptionSeasonsSkip int `json:"subscription_seasons_skipped"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &runResp); err != nil {
		t.Fatalf("unmarshal dry_run: %v", err)
	}
	if runResp.Data.SubscriptionSeasonsSkip != 1 || runResp.Data.Series != 0 {
		t.Fatalf("expected subscribed TV season to be skipped by gap_autofill, got %+v", runResp.Data)
	}
}

func TestLegacyGapsAndRequestsAdminRedirectAndAuthFiveScenarios(t *testing.T) {
	eng := newPagePermissionEngine(t)
	r := newStage23TestRouter(eng)

	portalUser := &auth.Principal{UserID: "portal:1", Username: "viewer", Role: "user", AuthSource: "emby"}
	subNoPerm := &auth.Principal{UserID: "local:20", Username: "noperm", Role: "sub_admin", AuthSource: "local", Permissions: []string{"dashboard"}}
	subGaps := &auth.Principal{UserID: "local:21", Username: "subgaps", Role: "sub_admin", AuthSource: "local", Permissions: []string{"gaps"}}
	subReqs := &auth.Principal{UserID: "local:22", Username: "subreqs", Role: "sub_admin", AuthSource: "local", Permissions: []string{"requests_approve"}}
	admin := &auth.Principal{UserID: "local-admin", Username: "admin", Role: "admin", AuthSource: "local"}

	cases := []struct {
		name         string
		path         string
		principal    *auth.Principal
		wantCode     int
		wantLocation string
		wantTemplate string
	}{
		// 1. Unauthenticated -> 307 /login (never bypasses auth)
		{"anon_gaps", "/gaps", nil, http.StatusTemporaryRedirect, "/login", ""},
		{"anon_gaps_legacy", "/gaps?legacy=1", nil, http.StatusTemporaryRedirect, "/login", ""},
		{"anon_reqs", "/requests_admin", nil, http.StatusTemporaryRedirect, "/login", ""},
		{"anon_reqs_legacy", "/requests_admin?legacy=1", nil, http.StatusTemporaryRedirect, "/login", ""},
		// 2. Regular portal user -> 307 /login
		{"portal_gaps", "/gaps", portalUser, http.StatusTemporaryRedirect, "/login", ""},
		{"portal_reqs_legacy", "/requests_admin?legacy=1", portalUser, http.StatusTemporaryRedirect, "/login", ""},
		// 3. sub_admin without permission -> 403
		{"sub_noperm_gaps", "/gaps", subNoPerm, http.StatusForbidden, "", ""},
		{"sub_noperm_gaps_legacy", "/gaps?legacy=1", subNoPerm, http.StatusForbidden, "", ""},
		{"sub_noperm_reqs", "/requests_admin", subNoPerm, http.StatusForbidden, "", ""},
		{"sub_noperm_reqs_legacy", "/requests_admin?legacy=1", subNoPerm, http.StatusForbidden, "", ""},
		// 4. sub_admin with permission -> 302 to subscriptions tab, or 200 legacy template
		{"sub_gaps_redirect", "/gaps", subGaps, http.StatusFound, "/subscriptions?tab=gaps", ""},
		{"sub_gaps_legacy", "/gaps?legacy=1", subGaps, http.StatusOK, "", `data-template="gaps.html"`},
		{"sub_gaps_denied_reqs", "/requests_admin", subGaps, http.StatusForbidden, "", ""},
		{"sub_reqs_redirect", "/requests_admin?filter=7", subReqs, http.StatusFound, "/subscriptions?filter=7&tab=requests", ""},
		{"sub_reqs_legacy", "/requests_admin?legacy=1", subReqs, http.StatusOK, "", `data-template="requests_admin.html"`},
		// 5. admin -> 302 to subscriptions tab (with open-redirect defense), or 200 legacy template
		{"admin_gaps_redirect", "/gaps?search=Severance", admin, http.StatusFound, "/subscriptions?search=Severance&tab=gaps", ""},
		{"admin_gaps_legacy", "/gaps?legacy=1", admin, http.StatusOK, "", `data-template="gaps.html"`},
		{"admin_reqs_redirect", "/requests_admin", admin, http.StatusFound, "/subscriptions?tab=requests", ""},
		{"admin_reqs_legacy", "/requests_admin?legacy=1", admin, http.StatusOK, "", `data-template="requests_admin.html"`},
		{"admin_open_redirect_guard", "/gaps?//evil.example=1&tab=evil", admin, http.StatusFound, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doPageRequest(r, http.MethodGet, tc.path, tc.principal)
			if rec.Code != tc.wantCode {
				t.Fatalf("%s GET %s = %d want %d (loc=%q body=%q)", tc.name, tc.path, rec.Code, tc.wantCode, rec.Header().Get("Location"), rec.Body.String())
			}
			if tc.wantLocation != "" && rec.Header().Get("Location") != tc.wantLocation {
				t.Fatalf("%s Location = %q want %q", tc.name, rec.Header().Get("Location"), tc.wantLocation)
			}
			if tc.name == "admin_open_redirect_guard" {
				loc := rec.Header().Get("Location")
				if !strings.HasPrefix(loc, "/subscriptions?") || !strings.Contains(loc, "tab=gaps") || strings.HasPrefix(loc, "//") {
					t.Fatalf("open redirect guard failed: %q", loc)
				}
			}
			if tc.wantTemplate != "" && !strings.Contains(rec.Body.String(), tc.wantTemplate) {
				t.Fatalf("%s body missing %q: %s", tc.name, tc.wantTemplate, rec.Body.String())
			}
		})
	}
}

func newStage23TestRouter(eng *TemplateEngine) http.Handler {
	r := chi.NewRouter()
	authMW := func(next http.Handler) http.Handler { return next }
	isAuthed := func(req *http.Request) bool {
		_, ok := auth.PrincipalFromContext(req.Context())
		return ok
	}
	eng.MountStage1PagesWithAuth(r, authMW, isAuthed)
	eng.MountStage23PagesWithAuth(r, authMW, isAuthed)
	return r
}

func TestDashboardSubscriptionsOverviewIncludesGapSummary(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)
	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("subscription schema: %v", err)
	}

	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_records (series_id, series_name, tmdb_id, season_number, episode_number, status, created_at)
		VALUES
			('s1', '剧集A', '101', 1, 2, 0, '2026-12-29T00:00:00Z'),
			('s1', '剧集A', '101', 1, 3, 0, '2026-12-29T00:00:00Z'),
			('s2', '剧集B', '102', 2, 1, 0, '2026-12-29T00:00:00Z'),
			('s3', '忽略剧', '103', -1, -1, 1, '2026-12-29T00:00:00Z'),
			('s3', '忽略剧', '103', 1, 1, 0, '2026-12-29T00:00:00Z')
	`); err != nil {
		t.Fatalf("seed gap_records: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO kv_state (key, value_json, updated_at)
		VALUES ('gaps_auto_fill_worker_config', '{"enabled":true}', '2026-12-29T00:00:00Z')
		ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json
	`); err != nil {
		t.Fatalf("seed autofill config: %v", err)
	}

	h := newDashboardOverviewHandler(Dependencies{DB: mgr, Library: libSvc, Subscription: subSvc})
	rec := httptest.NewRecorder()
	h.handleSubscriptions(rec, httptest.NewRequest(http.MethodGet, "/api/dashboard/subscriptions", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/dashboard/subscriptions = %d: %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Status string                     `json:"status"`
		Data   dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal dashboard subscriptions: %v", err)
	}
	if payload.Data.GapSeriesCount != 2 || payload.Data.GapMissingEpisodes != 3 || !payload.Data.GapAutoFillEnabled {
		t.Fatalf("unexpected gap summary: %+v", payload.Data)
	}
}
