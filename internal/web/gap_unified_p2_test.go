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

	// 2b. Unknown series_id MUST return 404 Not Found even when client supplies spoofed metadata.
	unknownBody, _ := json.Marshal(map[string]any{
		"season":  1,
		"tmdb_id": 888888,
		"title":   "SpoofedUnknownSeries",
		"year":    2026,
	})
	reqUnknown := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/nonexistent-999/promote", bytes.NewReader(unknownBody))
	reqUnknown.Header.Set("Content-Type", "application/json")
	reqUnknown.Header.Set("Origin", "http://mediahub.local")
	reqUnknown.AddCookie(adminCookie)
	recUnknown := httptest.NewRecorder()
	handler.ServeHTTP(recUnknown, reqUnknown)
	if recUnknown.Code != http.StatusNotFound {
		t.Fatalf("unknown series_id promote = %d want 404: %s", recUnknown.Code, recUnknown.Body.String())
	}

	// 3. Admin promote with conflicting client title/tmdb_id/year/poster_path must strictly ignore client metadata.
	bodyBytes, _ := json.Marshal(map[string]any{
		"season":      2,
		"tmdb_id":     999999,
		"title":       "ClientSpoofedTitle",
		"year":        2012,
		"poster_path": "/spoofed.jpg",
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
	if resp.Data.Year != 0 || resp.Data.PosterPath != "" {
		t.Fatalf("client-spoofed year/poster_path must be ignored, got year=%d poster=%q", resp.Data.Year, resp.Data.PosterPath)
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
	subReqAdmin := &auth.Principal{UserID: "local:23", Username: "subreqadm", Role: "sub_admin", AuthSource: "local", Permissions: []string{"requests_admin"}}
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

	// Follow 302 Location & verify per-tab sub_admin gating (P1-1 regression).
	followCases := []struct {
		name      string
		principal *auth.Principal
		startPath string
		wantLoc   string
		denied    []string
		emptyLoc  string
	}{
		{
			name:      "sub_gaps_follow",
			principal: subGaps,
			startPath: "/gaps",
			wantLoc:   "/subscriptions?tab=gaps",
			emptyLoc:  "/subscriptions?tab=gaps",
			denied:    []string{"/subscriptions?tab=requests", "/subscriptions?tab=contents", "/subscriptions?tab=templates", "/subscriptions?tab=popular", "/subscriptions?tab=pt", "/subscriptions?tab=providers"},
		},
		{
			name:      "sub_reqs_approve_follow",
			principal: subReqs,
			startPath: "/requests_admin",
			wantLoc:   "/subscriptions?tab=requests",
			emptyLoc:  "/subscriptions?tab=requests",
			denied:    []string{"/subscriptions?tab=gaps", "/subscriptions?tab=contents", "/subscriptions?tab=providers"},
		},
		{
			name:      "sub_reqs_admin_follow",
			principal: subReqAdmin,
			startPath: "/requests_admin",
			wantLoc:   "/subscriptions?tab=requests",
			emptyLoc:  "/subscriptions?tab=requests",
			denied:    []string{"/subscriptions?tab=gaps", "/subscriptions?tab=templates"},
		},
	}
	for _, fc := range followCases {
		t.Run(fc.name, func(t *testing.T) {
			rec := doPageRequest(r, http.MethodGet, fc.startPath, fc.principal)
			if rec.Code != http.StatusFound || rec.Header().Get("Location") != fc.wantLoc {
				t.Fatalf("%s start GET %s = %d loc=%q want 302 %q", fc.name, fc.startPath, rec.Code, rec.Header().Get("Location"), fc.wantLoc)
			}
			followed := doPageRequest(r, http.MethodGet, rec.Header().Get("Location"), fc.principal)
			if followed.Code != http.StatusOK {
				t.Fatalf("%s followed GET %s = %d want 200", fc.name, fc.wantLoc, followed.Code)
			}
			emptyRec := doPageRequest(r, http.MethodGet, "/subscriptions", fc.principal)
			if emptyRec.Code != http.StatusFound || emptyRec.Header().Get("Location") != fc.emptyLoc {
				t.Fatalf("%s GET /subscriptions = %d loc=%q want 302 %q", fc.name, emptyRec.Code, emptyRec.Header().Get("Location"), fc.emptyLoc)
			}
			for _, deniedPath := range fc.denied {
				dRec := doPageRequest(r, http.MethodGet, deniedPath, fc.principal)
				if dRec.Code != http.StatusForbidden {
					t.Fatalf("%s GET %s = %d want 403", fc.name, deniedPath, dRec.Code)
				}
			}
		})
	}
	for _, deniedPath := range []string{"/subscriptions", "/subscriptions?tab=gaps", "/subscriptions?tab=requests"} {
		dRec := doPageRequest(r, http.MethodGet, deniedPath, subNoPerm)
		if dRec.Code != http.StatusForbidden {
			t.Fatalf("subNoPerm GET %s = %d want 403", deniedPath, dRec.Code)
		}
	}

	// P2-R1 regression: sub_admin(["all"]) MUST NOT access admin-only subscription tabs;
	// bare /subscriptions redirects 302 -> /subscriptions?tab=gaps, ?tab=gaps|requests return 200,
	// and explicit admin tabs (?tab=providers|contents|templates|popular|pt) return 403.
	subAll := &auth.Principal{UserID: "local:24", Username: "suball", Role: "sub_admin", AuthSource: "local", Permissions: []string{"all"}}
	t.Run("sub_all_scoped_to_gaps_and_requests", func(t *testing.T) {
		bareRec := doPageRequest(r, http.MethodGet, "/subscriptions", subAll)
		if bareRec.Code != http.StatusFound || bareRec.Header().Get("Location") != "/subscriptions?tab=gaps" {
			t.Fatalf("sub_admin(all) GET /subscriptions = %d loc=%q want 302 /subscriptions?tab=gaps", bareRec.Code, bareRec.Header().Get("Location"))
		}
		for _, allowed := range []string{"/subscriptions?tab=gaps", "/subscriptions?tab=requests"} {
			okRec := doPageRequest(r, http.MethodGet, allowed, subAll)
			if okRec.Code != http.StatusOK {
				t.Fatalf("sub_admin(all) GET %s = %d want 200", allowed, okRec.Code)
			}
		}
		for _, denied := range []string{"/subscriptions?tab=providers", "/subscriptions?tab=contents", "/subscriptions?tab=templates", "/subscriptions?tab=popular", "/subscriptions?tab=pt"} {
			denyRec := doPageRequest(r, http.MethodGet, denied, subAll)
			if denyRec.Code != http.StatusForbidden {
				t.Fatalf("sub_admin(all) GET %s = %d want 403", denied, denyRec.Code)
			}
		}
	})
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

	// P2-1 regression: gap_perfect_series must also be excluded from dashboard summary.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_perfect_series (series_id, series_name) VALUES ('s2', '剧集B')
	`); err != nil {
		t.Fatalf("seed gap_perfect_series: %v", err)
	}
	rec2 := httptest.NewRecorder()
	h.handleSubscriptions(rec2, httptest.NewRequest(http.MethodGet, "/api/dashboard/subscriptions", nil))
	var payload2 struct {
		Data dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &payload2); err != nil {
		t.Fatalf("unmarshal dashboard subscriptions 2: %v", err)
	}
	if payload2.Data.GapSeriesCount != 1 || payload2.Data.GapMissingEpisodes != 2 {
		t.Fatalf("expected gap_perfect_series s2 excluded (1 series / 2 eps), got %+v", payload2.Data)
	}
}

func TestGapUnignoreWholeSeriesAndPerfectSeriesCleanup(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)
	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	localAuth := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 mgr.MediaHub,
		JWTSecret:          "unignore-test-secret-0123456789abcdef",
		LocalAuthEnabled:   &localAuth,
		LocalAdminUsername: "admin",
		LocalAdminPassword: "admin-test-password",
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}
	h := NewMainHandler(Dependencies{DB: mgr, Auth: authSvc, Library: libSvc})
	admCookie := loginTestCookie(t, h, "admin", "admin-test-password")

	// Seed a gap_perfect_series row and a whole-series ignored series (status=1 episode rows + season=-1 marker).
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_perfect_series (series_id, series_name) VALUES ('perf-1', '完美剧');
		INSERT INTO gap_records (series_id, series_name, season_number, episode_number, status, created_at)
		VALUES
			('ign-1', '整剧忽略测试', 1, 1, 1, '2026-12-29T00:00:00Z'),
			('ign-1', '整剧忽略测试', 1, 2, 1, '2026-12-29T00:00:00Z'),
			('ign-1', '整剧忽略测试', -1, -1, 1, '2026-12-29T00:00:00Z');
	`); err != nil {
		t.Fatalf("seed ignore fixtures: %v", err)
	}
	var markerID int64
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT id FROM gap_records WHERE series_id='ign-1' AND season_number=-1`).Scan(&markerID); err != nil {
		t.Fatalf("query marker id: %v", err)
	}

	// 1. Unignore type="perfect" deletes gap_perfect_series.
	reqPerf := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/gaps/unignore", strings.NewReader(`{"id":"perf-1","type":"perfect"}`))
	reqPerf.Header.Set("Content-Type", "application/json")
	reqPerf.Header.Set("Origin", "http://mediahub.local")
	reqPerf.AddCookie(admCookie)
	recPerf := httptest.NewRecorder()
	h.ServeHTTP(recPerf, reqPerf)
	if recPerf.Code != http.StatusOK {
		t.Fatalf("unignore perfect = %d: %s", recPerf.Code, recPerf.Body.String())
	}
	var perfCount int
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_perfect_series WHERE series_id='perf-1'`).Scan(&perfCount)
	if perfCount != 0 {
		t.Fatalf("expected gap_perfect_series deleted, got count=%d", perfCount)
	}

	// 2. Unignore type="record" on season_number=-1 marker cleans ALL status=1 rows for ign-1.
	bodyRec, _ := json.Marshal(map[string]any{"id": markerID, "type": "record"})
	reqRec := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/gaps/unignore", bytes.NewReader(bodyRec))
	reqRec.Header.Set("Content-Type", "application/json")
	reqRec.Header.Set("Origin", "http://mediahub.local")
	reqRec.AddCookie(admCookie)
	recRec := httptest.NewRecorder()
	h.ServeHTTP(recRec, reqRec)
	if recRec.Code != http.StatusOK {
		t.Fatalf("unignore record = %d: %s", recRec.Code, recRec.Body.String())
	}
	var remainCount int
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_records WHERE series_id='ign-1' AND status=1`).Scan(&remainCount)
	if remainCount != 0 {
		t.Fatalf("expected all status=1 rows for ign-1 cleaned, got remain=%d", remainCount)
	}
}

type stubHDHiveSearchClient struct {
	items []plugins.HDHiveSearchItem
}

func (s *stubHDHiveSearchClient) Configured() bool { return true }
func (s *stubHDHiveSearchClient) Search(_ context.Context, _ plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	return s.items, nil
}
func (s *stubHDHiveSearchClient) Checkin(_ context.Context, _, _ string) (*plugins.HDHiveCheckinOutcome, error) {
	return &plugins.HDHiveCheckinOutcome{Success: true}, nil
}
func (s *stubHDHiveSearchClient) Unlock(_ context.Context, req plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	return &plugins.HDHiveUnlockOutcome{Success: true, ShareURL: "https://115.com/s/hd" + req.Slug, PointsCost: 0}, nil
}

func TestHDHiveUnifiedMaxCreditOverridesLegacyLimitAndHHKanPackLedger(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)
	secretKey := []byte("0123456789abcdef0123456789abcdef")

	hdClient := &stubHDHiveSearchClient{
		items: []plugins.HDHiveSearchItem{
			{Slug: "cost-15", Title: "Show S01E01 2160p", PointsCost: 15, Raw: map[string]any{"pan_type": "115", "unlock_points": 15}},
			{Slug: "cost-25", Title: "Show S01E02 2160p", PointsCost: 25, Raw: map[string]any{"pan_type": "115", "unlock_points": 25}},
		},
	}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithSecretKey(secretKey),
		plugins.WithHDHiveClient(hdClient),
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
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false}, "test"); err != nil {
		t.Fatalf("save cloud115 config: %v", err)
	}
	// Legacy plugin limit is 0, but unified source controller sets MaxUnlockPoints = 20.
	if _, err := pluginsSvc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"dry_run":              false,
		"unlock_limit_enabled": true,
		"unlock_points_limit":  0,
	}, "test"); err != nil {
		t.Fatalf("save hdhive config: %v", err)
	}
	max20 := 20
	rows, err := pluginsSvc.SearchHDHiveResources(ctx, resources.Query{
		Automatic:       true,
		Title:           "Show",
		MediaType:       "tv",
		TMDBID:          12345,
		Season:          1,
		MaxUnlockPoints: &max20,
	})
	if err != nil {
		t.Fatalf("SearchHDHiveResources: %v", err)
	}
	if len(rows) != 1 || rows[0]["slug"] != "cost-15" {
		t.Fatalf("expected unified MaxUnlockPoints=20 to admit cost-15 and block cost-25 despite legacy limit=0, got %+v", rows)
	}

	// P2-3: multi-episode hhkan transfer writes gap_hhkan_submissions(is_pack=1) and blocks duplicate pack.
	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	libSvc.StartGapAutoFillWorker(ctx)
	defer libSvc.StopGapAutoFillWorker()

	mark1 := library.GapTransferMark{
		ResourceKey:    "hhkan:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ResourceTitle:  "Pack 1",
		SeriesID:       "s-pack",
		SeriesName:     "Pack Show",
		SeasonNumber:   1,
		EpisodeNumbers: []int{1, 2, 3},
	}
	if err := libSvc.WithSubscriptionTransfer(ctx, mark1, 12345, []string{"hhkan:mid:m1"}, func(context.Context, func(string, []string) error) (bool, bool, error) {
		return true, false, nil
	}); err != nil {
		t.Fatalf("first pack reservation failed: %v", err)
	}
	var packCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_hhkan_submissions WHERE series_id='s-pack' AND season_number=1 AND is_pack=1`).Scan(&packCount); err != nil || packCount != 1 {
		t.Fatalf("expected gap_hhkan_submissions pack lock recorded, count=%d err=%v", packCount, err)
	}
	// Second pack for same (series_id, season) with a different magnet MUST be rejected.
	mark2 := library.GapTransferMark{
		ResourceKey:    "hhkan:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		ResourceTitle:  "Pack 2",
		SeriesID:       "s-pack",
		SeriesName:     "Pack Show",
		SeasonNumber:   1,
		EpisodeNumbers: []int{4, 5},
	}
	if err := libSvc.WithSubscriptionTransfer(ctx, mark2, 12345, []string{"hhkan:mid:m2"}, func(context.Context, func(string, []string) error) (bool, bool, error) {
		return true, false, nil
	}); err == nil {
		t.Fatalf("expected second hhkan pack for same (series_id, season) to be blocked by gap_hhkan_submissions unique pack lock")
	}
	// Verify pre-probe filter skips marked pack without wasting ProbeMax.
	adapter := unifiedSubscriptionAdapter{db: mgr.MediaHub.Reader}
	if !adapter.hhkanReleaseMarked(ctx, "s-pack", 1, "m-other", true) {
		t.Fatalf("expected hhkanReleaseMarked to detect existing season pack before probing")
	}
}
