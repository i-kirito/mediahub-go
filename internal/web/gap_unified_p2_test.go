package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"mediahub-go/internal/gateway/emby"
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

	// 5. P1-4 regressions:
	// 5a. Explicit season: 0 (S00 specials) MUST return 400 Bad Request.
	reqZero := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/series-42/promote", strings.NewReader(`{"season":0}`))
	reqZero.Header.Set("Content-Type", "application/json")
	reqZero.Header.Set("Origin", "http://mediahub.local")
	reqZero.AddCookie(adminCookie)
	recZero := httptest.NewRecorder()
	handler.ServeHTTP(recZero, reqZero)
	if recZero.Code != http.StatusBadRequest {
		t.Fatalf("promote season=0 = %d want 400: %s", recZero.Code, recZero.Body.String())
	}

	// 5b. Non-existent positive season (season=9 when only season=2 exists) MUST return 400 Bad Request.
	reqMissingSeason := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/series-42/promote", strings.NewReader(`{"season":9}`))
	reqMissingSeason.Header.Set("Content-Type", "application/json")
	reqMissingSeason.Header.Set("Origin", "http://mediahub.local")
	reqMissingSeason.AddCookie(adminCookie)
	recMissingSeason := httptest.NewRecorder()
	handler.ServeHTTP(recMissingSeason, reqMissingSeason)
	if recMissingSeason.Code != http.StatusBadRequest {
		t.Fatalf("promote non-existent season=9 = %d want 400: %s", recMissingSeason.Code, recMissingSeason.Body.String())
	}

	// 5c. Omitted season deterministically picks lowest real positive season (2).
	reqOmitted := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/series-42/promote", strings.NewReader(`{}`))
	reqOmitted.Header.Set("Content-Type", "application/json")
	reqOmitted.Header.Set("Origin", "http://mediahub.local")
	reqOmitted.AddCookie(adminCookie)
	recOmitted := httptest.NewRecorder()
	handler.ServeHTTP(recOmitted, reqOmitted)
	if recOmitted.Code != http.StatusOK {
		t.Fatalf("promote omitted season = %d want 200: %s", recOmitted.Code, recOmitted.Body.String())
	}
	var respOmitted struct {
		Data subscription.ContentSubscription `json:"data"`
	}
	if err := json.Unmarshal(recOmitted.Body.Bytes(), &respOmitted); err != nil || respOmitted.Data.Season != 2 {
		t.Fatalf("omitted season should pick deterministic positive season 2, got %+v err=%v", respOmitted.Data, err)
	}

	// 5d. Series with ONLY S00 specials MUST return 400 Bad Request even when season is omitted.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_records (series_id, series_name, tmdb_id, season_number, episode_number, status, created_at)
		VALUES ('series-s00-only', '纯特别篇剧', '2400', 0, 1, 0, '2026-12-29T00:00:00Z')
	`); err != nil {
		t.Fatalf("seed s00-only series: %v", err)
	}
	reqS00Only := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/subscription-center/gaps/series-s00-only/promote", strings.NewReader(`{}`))
	reqS00Only.Header.Set("Content-Type", "application/json")
	reqS00Only.Header.Set("Origin", "http://mediahub.local")
	reqS00Only.AddCookie(adminCookie)
	recS00Only := httptest.NewRecorder()
	handler.ServeHTTP(recS00Only, reqS00Only)
	if recS00Only.Code != http.StatusBadRequest {
		t.Fatalf("promote s00-only series = %d want 400: %s", recS00Only.Code, recS00Only.Body.String())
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

	// P2-1: Re-entrant WithGapRunSlot with the same slot context MUST NOT deadlock on itself.
	reentered := false
	if err := libSvc.WithGapRunSlot(ctx, func(outerCtx context.Context) {
		if err := libSvc.WithGapRunSlot(outerCtx, func(innerCtx context.Context) {
			reentered = true
		}); err != nil {
			t.Errorf("nested WithGapRunSlot failed: %v", err)
		}
	}); err != nil {
		t.Fatalf("outer WithGapRunSlot failed: %v", err)
	}
	if !reentered {
		t.Fatalf("expected nested WithGapRunSlot callback to execute")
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
		INSERT INTO gap_records (series_id, series_name, tmdb_id, season_number, episode_number, status, created_at, series_status, series_state)
		VALUES ('s-subbed', '已追更剧集', '54321', 1, 2, 0, '2026-12-29T00:00:00Z', 'Ended', 'ended')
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
		// 4. sub_admin with permission -> /gaps and /requests_admin render 200 directly; legacy bookmarks redirect 302
		{"sub_gaps_direct", "/gaps", subGaps, http.StatusOK, "", `data-template="gaps.html"`},
		{"sub_gaps_legacy", "/gaps?legacy=1", subGaps, http.StatusOK, "", `data-template="gaps.html"`},
		{"sub_gaps_bookmark_redirect", "/subscriptions?tab=gaps&search=Demo&legacy=1", subGaps, http.StatusFound, "/gaps?search=Demo", ""},
		{"sub_gaps_denied_reqs", "/requests_admin", subGaps, http.StatusForbidden, "", ""},
		{"sub_reqs_direct", "/requests_admin?filter=7", subReqs, http.StatusOK, "", `data-template="requests_admin.html"`},
		{"sub_reqs_legacy_param_still_renders", "/requests_admin?legacy=1", subReqs, http.StatusOK, "", `data-template="requests_admin.html"`},
		{"sub_reqs_bookmark_redirect", "/subscriptions?tab=requests&filter=7", subReqs, http.StatusFound, "/requests_admin?filter=7", ""},
		// 5. admin -> /gaps and /requests_admin render 200 directly; /subscriptions?tab=gaps|requests redirect 302 safely
		{"admin_gaps_direct", "/gaps?search=ShowA", admin, http.StatusOK, "", `data-template="gaps.html"`},
		{"admin_gaps_legacy", "/gaps?legacy=1", admin, http.StatusOK, "", `data-template="gaps.html"`},
		{"admin_gaps_bookmark_redirect", "/subscriptions?tab=gaps&search=ShowA&legacy=1", admin, http.StatusFound, "/gaps?search=ShowA", ""},
		{"admin_reqs_direct", "/requests_admin", admin, http.StatusOK, "", `data-template="requests_admin.html"`},
		{"admin_reqs_bookmark_redirect", "/subscriptions?tab=requests&search=ShowA", admin, http.StatusFound, "/requests_admin?search=ShowA", ""},
		{"admin_gaps_open_redirect_guard", "/subscriptions?tab=gaps&//evil.example=1&legacy=1", admin, http.StatusFound, "", ""},
		{"admin_reqs_open_redirect_guard", "/subscriptions?tab=requests&//evil.example=1", admin, http.StatusFound, "", ""},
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
			if tc.name == "admin_gaps_open_redirect_guard" {
				loc := rec.Header().Get("Location")
				if !strings.HasPrefix(loc, "/gaps?") || strings.Contains(loc, "tab=") || strings.Contains(loc, "legacy=") || strings.HasPrefix(loc, "//") {
					t.Fatalf("gaps bookmark open redirect guard failed: %q", loc)
				}
			}
			if tc.name == "admin_reqs_open_redirect_guard" {
				loc := rec.Header().Get("Location")
				if !strings.HasPrefix(loc, "/requests_admin?") || strings.Contains(loc, "tab=") || strings.HasPrefix(loc, "//") {
					t.Fatalf("requests bookmark open redirect guard failed: %q", loc)
				}
			}
			if tc.wantTemplate != "" && !strings.Contains(rec.Body.String(), tc.wantTemplate) {
				t.Fatalf("%s body missing %q: %s", tc.name, tc.wantTemplate, rec.Body.String())
			}
		})
	}

	// Follow 302 Location & verify strict isolation between standalone /gaps, /requests_admin, and admin-only /subscriptions.
	t.Run("sub_gaps_follow", func(t *testing.T) {
		directRec := doPageRequest(r, http.MethodGet, "/gaps", subGaps)
		if directRec.Code != http.StatusOK || !strings.Contains(directRec.Body.String(), `data-template="gaps.html"`) {
			t.Fatalf("sub_gaps GET /gaps = %d want 200 gaps.html", directRec.Code)
		}
		bookmarkRec := doPageRequest(r, http.MethodGet, "/subscriptions?tab=gaps", subGaps)
		if bookmarkRec.Code != http.StatusFound || bookmarkRec.Header().Get("Location") != "/gaps" {
			t.Fatalf("sub_gaps GET /subscriptions?tab=gaps = %d loc=%q want 302 /gaps", bookmarkRec.Code, bookmarkRec.Header().Get("Location"))
		}
		followed := doPageRequest(r, http.MethodGet, bookmarkRec.Header().Get("Location"), subGaps)
		if followed.Code != http.StatusOK {
			t.Fatalf("sub_gaps followed GET /gaps = %d want 200", followed.Code)
		}
		for _, deniedPath := range []string{"/subscriptions", "/subscriptions?tab=requests", "/subscriptions?tab=contents", "/subscriptions?tab=templates", "/subscriptions?tab=popular", "/subscriptions?tab=pt", "/subscriptions?tab=providers", "/requests_admin"} {
			dRec := doPageRequest(r, http.MethodGet, deniedPath, subGaps)
			if dRec.Code != http.StatusForbidden {
				t.Fatalf("sub_gaps GET %s = %d want 403", deniedPath, dRec.Code)
			}
		}
	})

	for _, rc := range []struct {
		name      string
		principal *auth.Principal
	}{
		{"sub_reqs_approve_isolation", subReqs},
		{"sub_reqs_admin_isolation", subReqAdmin},
	} {
		t.Run(rc.name, func(t *testing.T) {
			directRec := doPageRequest(r, http.MethodGet, "/requests_admin", rc.principal)
			if directRec.Code != http.StatusOK || !strings.Contains(directRec.Body.String(), `data-template="requests_admin.html"`) {
				t.Fatalf("%s GET /requests_admin = %d want 200 requests_admin.html", rc.name, directRec.Code)
			}
			bookmarkRec := doPageRequest(r, http.MethodGet, "/subscriptions?tab=requests", rc.principal)
			if bookmarkRec.Code != http.StatusFound || bookmarkRec.Header().Get("Location") != "/requests_admin" {
				t.Fatalf("%s GET /subscriptions?tab=requests = %d loc=%q want 302 /requests_admin", rc.name, bookmarkRec.Code, bookmarkRec.Header().Get("Location"))
			}
			followed := doPageRequest(r, http.MethodGet, bookmarkRec.Header().Get("Location"), rc.principal)
			if followed.Code != http.StatusOK {
				t.Fatalf("%s followed GET /requests_admin = %d want 200", rc.name, followed.Code)
			}
			for _, deniedPath := range []string{"/subscriptions", "/subscriptions?tab=gaps", "/subscriptions?tab=contents", "/subscriptions?tab=templates", "/subscriptions?tab=providers", "/gaps"} {
				dRec := doPageRequest(r, http.MethodGet, deniedPath, rc.principal)
				if dRec.Code != http.StatusForbidden {
					t.Fatalf("%s GET %s = %d want 403", rc.name, deniedPath, dRec.Code)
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

	// P2-R1 regression: sub_admin(["all"]) MUST NOT access admin-only /subscriptions (403 on bare and all admin tabs),
	// while standalone /gaps and /requests_admin return 200 and legacy ?tab=gaps / ?tab=requests bookmarks redirect 302.
	subAll := &auth.Principal{UserID: "local:24", Username: "suball", Role: "sub_admin", AuthSource: "local", Permissions: []string{"all"}}
	t.Run("sub_all_scoped_to_standalone_gaps_and_requests", func(t *testing.T) {
		if bareRec := doPageRequest(r, http.MethodGet, "/subscriptions", subAll); bareRec.Code != http.StatusForbidden {
			t.Fatalf("sub_admin(all) GET /subscriptions = %d want 403", bareRec.Code)
		}
		if gapsBookmark := doPageRequest(r, http.MethodGet, "/subscriptions?tab=gaps", subAll); gapsBookmark.Code != http.StatusFound || gapsBookmark.Header().Get("Location") != "/gaps" {
			t.Fatalf("sub_admin(all) GET /subscriptions?tab=gaps = %d loc=%q want 302 /gaps", gapsBookmark.Code, gapsBookmark.Header().Get("Location"))
		}
		if standaloneGaps := doPageRequest(r, http.MethodGet, "/gaps", subAll); standaloneGaps.Code != http.StatusOK {
			t.Fatalf("sub_admin(all) GET /gaps = %d want 200", standaloneGaps.Code)
		}
		if reqRec := doPageRequest(r, http.MethodGet, "/subscriptions?tab=requests", subAll); reqRec.Code != http.StatusFound || reqRec.Header().Get("Location") != "/requests_admin" {
			t.Fatalf("sub_admin(all) GET /subscriptions?tab=requests = %d loc=%q want 302 /requests_admin", reqRec.Code, reqRec.Header().Get("Location"))
		}
		if standaloneRec := doPageRequest(r, http.MethodGet, "/requests_admin", subAll); standaloneRec.Code != http.StatusOK {
			t.Fatalf("sub_admin(all) GET /requests_admin = %d want 200", standaloneRec.Code)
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
		VALUES
			('gaps_auto_fill_worker_config', '{"enabled":true}', '2026-12-29T00:00:00Z'),
			('gaps_auto_fill', '{"_all":true}', '2026-12-29T00:00:00Z')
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

	// P2-2a: worker_config.enabled=true with gaps_auto_fill={"_all":false} MUST report GapAutoFillEnabled=false;
	// enabling a single series {"s1":true,"_all":false} MUST report GapAutoFillEnabled=true.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		UPDATE kv_state SET value_json = '{"_all":false}' WHERE key = 'gaps_auto_fill'
	`); err != nil {
		t.Fatalf("disable gaps_auto_fill: %v", err)
	}
	recOff := httptest.NewRecorder()
	h.handleSubscriptions(recOff, httptest.NewRequest(http.MethodGet, "/api/dashboard/subscriptions", nil))
	var payloadOff struct {
		Data dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(recOff.Body.Bytes(), &payloadOff); err != nil {
		t.Fatalf("unmarshal dashboard subscriptions off: %v", err)
	}
	if payloadOff.Data.GapAutoFillEnabled {
		t.Fatalf("expected GapAutoFillEnabled=false when gaps_auto_fill has no true entry, got %+v", payloadOff.Data)
	}

	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		UPDATE kv_state SET value_json = '{"s1":true,"_all":false}' WHERE key = 'gaps_auto_fill'
	`); err != nil {
		t.Fatalf("enable single series gaps_auto_fill: %v", err)
	}
	recSingle := httptest.NewRecorder()
	h.handleSubscriptions(recSingle, httptest.NewRequest(http.MethodGet, "/api/dashboard/subscriptions", nil))
	var payloadSingle struct {
		Data dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(recSingle.Body.Bytes(), &payloadSingle); err != nil {
		t.Fatalf("unmarshal dashboard subscriptions single: %v", err)
	}
	if !payloadSingle.Data.GapAutoFillEnabled {
		t.Fatalf("expected GapAutoFillEnabled=true when single series toggle is enabled, got %+v", payloadSingle.Data)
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

	// P2-2b: gap_autofill_state(status='completed') MUST be excluded from self_scan, fallback SQL (Library==nil), and fbz_native summary.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_autofill_state (series_id, season_number, episode_number, status, updated_at)
		VALUES ('s1', 1, 2, 'completed', 1798500000)
	`); err != nil {
		t.Fatalf("seed gap_autofill_state completed ep2: %v", err)
	}
	recComp1 := httptest.NewRecorder()
	h.handleSubscriptions(recComp1, httptest.NewRequest(http.MethodGet, "/api/dashboard/subscriptions", nil))
	var payloadComp1 struct {
		Data dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(recComp1.Body.Bytes(), &payloadComp1); err != nil {
		t.Fatalf("unmarshal dashboard subscriptions comp1: %v", err)
	}
	if payloadComp1.Data.GapSeriesCount != 1 || payloadComp1.Data.GapMissingEpisodes != 1 {
		t.Fatalf("expected completed ep2 excluded (1 series / 1 ep), got %+v", payloadComp1.Data)
	}

	// Fallback SQL path when Dependencies.Library is nil must match.
	hNoLib := newDashboardOverviewHandler(Dependencies{DB: mgr, Subscription: subSvc})
	recNoLib := httptest.NewRecorder()
	hNoLib.handleSubscriptions(recNoLib, httptest.NewRequest(http.MethodGet, "/api/dashboard/subscriptions", nil))
	var payloadNoLib struct {
		Data dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(recNoLib.Body.Bytes(), &payloadNoLib); err != nil {
		t.Fatalf("unmarshal dashboard subscriptions no-lib: %v", err)
	}
	if payloadNoLib.Data.GapSeriesCount != 1 || payloadNoLib.Data.GapMissingEpisodes != 1 {
		t.Fatalf("fallback SQL must also exclude completed ep2 (1 series / 1 ep), got %+v", payloadNoLib.Data)
	}

	// Completing the remaining episode of s1 drops both GapSeriesCount and GapMissingEpisodes to 0.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_autofill_state (series_id, season_number, episode_number, status, updated_at)
		VALUES ('s1', 1, 3, 'completed', 1798500001)
	`); err != nil {
		t.Fatalf("seed gap_autofill_state completed ep3: %v", err)
	}
	recCompAll := httptest.NewRecorder()
	h.handleSubscriptions(recCompAll, httptest.NewRequest(http.MethodGet, "/api/dashboard/subscriptions", nil))
	var payloadCompAll struct {
		Data dashboardSubscriptionsData `json:"data"`
	}
	if err := json.Unmarshal(recCompAll.Body.Bytes(), &payloadCompAll); err != nil {
		t.Fatalf("unmarshal dashboard subscriptions compAll: %v", err)
	}
	if payloadCompAll.Data.GapSeriesCount != 0 || payloadCompAll.Data.GapMissingEpisodes != 0 {
		t.Fatalf("expected all completed episodes excluded (0 series / 0 eps), got %+v", payloadCompAll.Data)
	}

	// Verify fbz_native CachedGapSummary also excludes gap_autofill_state(status='completed').
	fbzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/admin/missing-episodes/summary":
			_, _ = w.Write([]byte(`{"totalMissing":3,"totalUnaired":0,"totalIgnored":0,"affectedSeriesCount":2,"libraries":[{"id":"L1","name":"TV"}]}`))
		case "/api/admin/missing-episodes":
			_, _ = w.Write([]byte(`{"items":[
				{"seriesId":"s1","seriesTitle":"剧集A","seasonNumber":1,"episodeNumber":2,"status":"missing","libraryId":"L1","tmdbId":101},
				{"seriesId":"s1","seriesTitle":"剧集A","seasonNumber":1,"episodeNumber":3,"status":"missing","libraryId":"L1","tmdbId":101},
				{"seriesId":"s4","seriesTitle":"剧集D","seasonNumber":1,"episodeNumber":1,"status":"missing","libraryId":"L1","tmdbId":104}
			]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fbzSrv.Close()
	fbzLib := library.NewService(
		library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		library.WithFBZMissingClient(emby.NewClient(fbzSrv.URL+"/emby", "test-key", 0)),
	)
	fbzRouter := fbzLib.Routes()
	recCfg := httptest.NewRecorder()
	fbzRouter.ServeHTTP(recCfg, httptest.NewRequest(http.MethodPost, "/api/gaps/config", strings.NewReader(`{"gap_data_source":"fbz_native"}`)))
	if recCfg.Code != http.StatusOK {
		t.Fatalf("enable fbz_native = %d: %s", recCfg.Code, recCfg.Body.String())
	}
	recWarm := httptest.NewRecorder()
	fbzRouter.ServeHTTP(recWarm, httptest.NewRequest(http.MethodGet, "/api/gaps/scan/progress", nil))
	if recWarm.Code != http.StatusOK {
		t.Fatalf("warm fbz_native cache = %d: %s", recWarm.Code, recWarm.Body.String())
	}
	fbzSummary, err := fbzLib.CachedGapSummary(ctx)
	if err != nil {
		t.Fatalf("fbzLib.CachedGapSummary: %v", err)
	}
	if fbzSummary.SeriesCount != 1 || fbzSummary.MissingEpisodes != 1 {
		t.Fatalf("expected fbz_native CachedGapSummary to exclude completed s1 S01E02/E03 and count only s4 (1 series / 1 ep), got %+v", fbzSummary)
	}

	// Verify ResolveGapSeriesMetadata handles legacy nullable series_name/tmdb_id in gap_records without dropping rows.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_config(key, value) VALUES('gap_data_source', '"self_scan"') ON CONFLICT(key) DO UPDATE SET value=excluded.value;
		DROP TABLE gap_records;
		CREATE TABLE gap_records (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			series_id TEXT,
			series_name TEXT,
			tmdb_id TEXT,
			season_number INTEGER,
			episode_number INTEGER,
			status INTEGER DEFAULT 0
		);
		INSERT INTO gap_records (series_id, series_name, tmdb_id, season_number, episode_number, status)
		VALUES ('s-null', NULL, NULL, 3, 1, 0);
	`); err != nil {
		t.Fatalf("seed nullable gap_records: %v", err)
	}
	nullMeta, err := libSvc.ResolveGapSeriesMetadata(ctx, "s-null", 3)
	if err != nil || nullMeta == nil || nullMeta.Season != 3 {
		t.Fatalf("expected ResolveGapSeriesMetadata to tolerate NULL series_name/tmdb_id, got meta=%+v err=%v", nullMeta, err)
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

	// Seed a gap_perfect_series row and a whole-series ignored series (status=1 episode rows + season=-1 marker)
	// plus an active status=0 episode row to prove P1-3 never deletes active records.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO gap_perfect_series (series_id, series_name) VALUES ('perf-1', '完美剧');
		INSERT INTO gap_records (series_id, series_name, season_number, episode_number, status, created_at)
		VALUES
			('ign-1', '整剧忽略测试', 1, 1, 1, '2026-12-29T00:00:00Z'),
			('ign-1', '整剧忽略测试', 1, 2, 1, '2026-12-29T00:00:00Z'),
			('ign-1', '整剧忽略测试', 1, 3, 0, '2026-12-29T00:00:00Z'),
			('ign-1', '整剧忽略测试', -1, -1, 1, '2026-12-29T00:00:00Z'),
			('ign-del', '删除忽略测试', -1, -1, 1, '2026-12-29T00:00:00Z'),
			('ign-del', '删除忽略测试', 1, 5, 0, '2026-12-29T00:00:00Z');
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
	var remainCount, activeCount int
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_records WHERE series_id='ign-1' AND status=1`).Scan(&remainCount)
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_records WHERE series_id='ign-1' AND status=0`).Scan(&activeCount)
	if remainCount != 0 || activeCount != 1 {
		t.Fatalf("expected all status=1 rows cleaned and status=0 preserved for ign-1, got status1=%d status0=%d", remainCount, activeCount)
	}

	// 3. P1-3: /api/gaps/ignore/delete target="全剧集" MUST also preserve status=0 active rows.
	reqDel := httptest.NewRequest(http.MethodPost, "http://mediahub.local/api/gaps/ignore/delete", strings.NewReader(`{"id":"ign-del","target":"全剧集"}`))
	reqDel.Header.Set("Content-Type", "application/json")
	reqDel.Header.Set("Origin", "http://mediahub.local")
	reqDel.AddCookie(admCookie)
	recDel := httptest.NewRecorder()
	h.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("ignore/delete = %d: %s", recDel.Code, recDel.Body.String())
	}
	var delIgn1, delAct0 int
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_records WHERE series_id='ign-del' AND status=1`).Scan(&delIgn1)
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_records WHERE series_id='ign-del' AND status=0`).Scan(&delAct0)
	if delIgn1 != 0 || delAct0 != 1 {
		t.Fatalf("ignore/delete must delete only status=1 rows and preserve status=0, got status1=%d status0=%d", delIgn1, delAct0)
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
	// Verify pre-probe filter skips marked pack AND persisted hhkan:mid: alias (P2-3) without wasting ProbeMax.
	adapter := unifiedSubscriptionAdapter{db: mgr.MediaHub.Reader}
	if !adapter.hhkanReleaseMarked(ctx, "s-pack", 1, "m-other", true) {
		t.Fatalf("expected hhkanReleaseMarked to detect existing season pack before probing")
	}
	if !adapter.hhkanReleaseMarked(ctx, "s-other", 2, "m1", false) {
		t.Fatalf("expected hhkanReleaseMarked to detect persisted hhkan:mid:m1 alias mark before probing")
	}

	// Verify in-run MagnetID dedupe does not probe duplicate MID twice or waste ProbeMax.
	var probeCalls int
	resolveFn := func(name, link string) func(context.Context) (string, string, error) {
		return func(context.Context) (string, string, error) {
			probeCalls++
			return name, link, nil
		}
	}
	qHH := resources.Query{SeriesID: "s-inrun", Title: "黑镜", Season: 1, Episodes: []int{1, 2}}
	hhQuery := resources.HHKanGapQuery{Title: "黑镜", Season: 1}
	hhRows, hhCode := adapter.collectHHKanGapRows(ctx, qHH, hhQuery, resources.HHKanGapCatalog{
		ProbeMax: 2,
		Releases: []resources.HHKanGapRelease{
			{MagnetID: "m1", Season: 1, Episodes: []int{1}, Resolve: resolveFn("黑镜.S01E01", "magnet:?xt=urn:btih:1111111111111111111111111111111111111111")},
			{MagnetID: "m-dup", Season: 1, Episodes: []int{1}, Resolve: resolveFn("黑镜.S01E01", "magnet:?xt=urn:btih:2222222222222222222222222222222222222222")},
			{MagnetID: "m-dup", Season: 1, Episodes: []int{1}, Resolve: resolveFn("黑镜.S01E01", "magnet:?xt=urn:btih:2222222222222222222222222222222222222222")},
			{MagnetID: "m-ep2", Season: 1, Episodes: []int{2}, Resolve: resolveFn("黑镜.S01E02", "magnet:?xt=urn:btih:3333333333333333333333333333333333333333")},
		},
	}, nil)
	if hhCode != "" || probeCalls != 2 || len(hhRows) != 2 {
		t.Fatalf("expected persisted m1 skipped + duplicate m-dup deduped in-run (2 probes, 2 rows), got code=%q probes=%d rows=%d", hhCode, probeCalls, len(hhRows))
	}
}

func TestGapConfigCIDJSONDecodeAndPreUnlockValidation(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)
	secretKey := []byte("0123456789abcdef0123456789abcdef")

	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"0":   {{CID: "100", Name: "115转存"}},
			"100": {{CID: "101", Name: "电影"}, {CID: "102", Name: "剧集"}},
		},
	}
	var unlockCount atomic.Int32
	stubHive := &stubHDHiveUnlockCounter{onUnlock: func() { unlockCount.Add(1) }}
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
	if _, err := pluginsSvc.SavePluginConfig(ctx, "hdhive", map[string]any{"dry_run": false, "unlock_points_limit": 50, "unlock_rate_count": 20}, "test"); err != nil {
		t.Fatalf("save hdhive: %v", err)
	}
	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	hubSvc := resourcehub.NewService(resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, secretKey))
	if err := hubSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("resourcehub schema: %v", err)
	}
	adapter := unifiedSubscriptionAdapter{hub: hubSvc, plugins: pluginsSvc, library: libSvc, db: mgr.MediaHub.Reader}
	sub := subscription.ContentSubscription{Title: "测试剧", MediaType: "tv", TMDBID: 1234, Season: 1, SourceTag: "gap_autofill"}

	setGapCID := func(raw string) {
		t.Helper()
		_, err := mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO gap_config(key, value) VALUES('cloud115_target_cid', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, raw)
		if err != nil {
			t.Fatalf("set gap_config %q: %v", raw, err)
		}
	}

	// 1. JSON-encoded empty string `""` falls back smoothly to cloud115 default target_cid ("100").
	setGapCID(`""`)
	cid, _, fromGap, err := adapter.validateTargetBase(ctx, sub, false)
	if err != nil || cid != "100" || fromGap {
		t.Fatalf("JSON empty string must fall back to default CID 100, got cid=%q fromGap=%v err=%v", cid, fromGap, err)
	}

	// 2. JSON-encoded numeric string `"12345"` decodes cleanly to "12345".
	setGapCID(`"12345"`)
	cid, _, fromGap, err = adapter.validateTargetBase(ctx, sub, false)
	if err != nil || cid != "12345" || !fromGap {
		t.Fatalf("JSON quoted CID must decode to 12345, got cid=%q fromGap=%v err=%v", cid, fromGap, err)
	}

	// 3. Legacy raw unquoted string `12345` decodes cleanly to "12345".
	setGapCID(`12345`)
	cid, _, fromGap, err = adapter.validateTargetBase(ctx, sub, false)
	if err != nil || cid != "12345" || !fromGap {
		t.Fatalf("legacy raw CID must decode to 12345, got cid=%q fromGap=%v err=%v", cid, fromGap, err)
	}

	// 4. Invalid CIDs ("123abc", JSON "\"123abc\"", negative, and invalid fallback default CID)
	// MUST all fail BEFORE paid unlock (0 unlocks executed).
	libSvc.StartGapAutoFillWorker(ctx)
	defer libSvc.StopGapAutoFillWorker()
	// Allow paid hdhive unlock in unified source settings so the ONLY blocker is target CID validation.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE subscription_legacy_sources SET max_credit = 50 WHERE source_key = 'hdhive'`); err != nil {
		t.Fatalf("update hdhive max_credit: %v", err)
	}
	for _, badRaw := range []string{`"not-a-cid"`, `123abc`, `"123abc"`, `"-42"`} {
		setGapCID(badRaw)
		_, err = adapter.transfer(ctx, subscription.TransferRequest{
			GapSeriesID:  "s-bad-cid",
			Automatic:    true,
			Subscription: sub,
			Candidate: subscription.SearchCandidate{
				Provider:     resources.HDHive,
				Slug:         "hd-paid-bad-" + badRaw,
				Title:        "测试剧 S01E01",
				Episodes:     []int{1},
				Locked:       true,
				UnlockPoints: 5,
			},
		})
		if err == nil {
			t.Fatalf("expected invalid CID %s to reject transfer", badRaw)
		}
		if unlockCount.Load() != 0 {
			t.Fatalf("paid unlock MUST NOT be called for invalid CID %s, got unlockCount=%d", badRaw, unlockCount.Load())
		}
	}

	// 5. Custom CID empty `""` with INVALID fallback default cloud115.target_cid MUST also fail before paid unlock.
	setGapCID(`""`)
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "123abc"}, "test"); err != nil {
		t.Fatalf("save bad default cloud115 target_cid: %v", err)
	}
	_, err = adapter.transfer(ctx, subscription.TransferRequest{
		GapSeriesID:  "s-bad-fallback-cid",
		Automatic:    true,
		Subscription: sub,
		Candidate: subscription.SearchCandidate{
			Provider:     resources.HDHive,
			Slug:         "hd-paid-bad-fallback",
			Title:        "测试剧 S01E01",
			Episodes:     []int{1},
			Locked:       true,
			UnlockPoints: 5,
		},
	})
	if err == nil {
		t.Fatalf("expected invalid fallback default CID to reject transfer")
	}
	if unlockCount.Load() != 0 {
		t.Fatalf("paid unlock MUST NOT be called when fallback default CID is invalid, got unlockCount=%d", unlockCount.Load())
	}

	// 6. Restoring valid fallback default CID ("100") with empty custom CID passes validateTargetBase cleanly.
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false, "target_cid": "100"}, "test"); err != nil {
		t.Fatalf("restore valid default cloud115 target_cid: %v", err)
	}
	cid, _, fromGap, err = adapter.validateTargetBase(ctx, sub, false)
	if err != nil || cid != "100" || fromGap {
		t.Fatalf("valid fallback CID 100 should pass validation, got cid=%q fromGap=%v err=%v", cid, fromGap, err)
	}

	// 7. P1-1: Locked non-HDHive resourcehub candidate with valid share CID ("100") but INVALID offline CID
	// ("离线:bad-off-cid" when auto_offline=true) MUST be rejected BEFORE calling site Unlock (0 unlocks).
	var siteUnlockCount atomic.Int32
	siteHub := resourcehub.NewService(
		resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, secretKey),
	)
	siteHub.RegisterProvider(&stubLockableRHProvider{key: "framehdr", onUnlock: func() { siteUnlockCount.Add(1) }})
	if err := siteHub.EnsureSchema(ctx); err != nil {
		t.Fatalf("siteHub schema: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE resource_provider_configs SET enabled = 1, max_credit = 50 WHERE provider_key = 'framehdr'`); err != nil {
		t.Fatalf("enable framehdr: %v", err)
	}
	if _, err := pluginsSvc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":         false,
		"target_cid":      "100",
		"auto_offline":    true,
		"offline_folders": "离线:bad-off-cid",
	}, "test"); err != nil {
		t.Fatalf("save cloud115 invalid offline_folders: %v", err)
	}
	siteAdapter := unifiedSubscriptionAdapter{hub: siteHub, plugins: pluginsSvc, library: libSvc, db: mgr.MediaHub.Reader}
	_, err = siteAdapter.transfer(ctx, subscription.TransferRequest{
		GapSeriesID:  "s-locked-bad-offline",
		Automatic:    true,
		Subscription: sub,
		Candidate: subscription.SearchCandidate{
			Provider:     "framehdr",
			Slug:         "framehdr:locked-1",
			Title:        "测试剧 S01E01",
			Episodes:     []int{1},
			Locked:       true,
			UnlockPoints: 5,
		},
	})
	if err == nil {
		t.Fatalf("expected locked candidate with invalid offline target CID to fail before unlock")
	}
	if siteUnlockCount.Load() != 0 {
		t.Fatalf("site Unlock MUST NOT be called when offline target CID is invalid, got siteUnlockCount=%d", siteUnlockCount.Load())
	}
}

type stubLockableRHProvider struct {
	key      string
	onUnlock func()
}

func (p *stubLockableRHProvider) Key() string         { return p.key }
func (p *stubLockableRHProvider) DisplayName() string { return "StubSite" }
func (p *stubLockableRHProvider) Capabilities() resourcehub.Capabilities {
	return resourcehub.Capabilities{Search: true, Unlock: true}
}
func (p *stubLockableRHProvider) Ping(_ context.Context, _ resourcehub.ProviderConfig) (*resourcehub.PingResult, error) {
	return &resourcehub.PingResult{Provider: p.key, OK: true, Status: "ok"}, nil
}
func (p *stubLockableRHProvider) Checkin(_ context.Context, _ resourcehub.ProviderConfig) (*resourcehub.CheckinResult, error) {
	return &resourcehub.CheckinResult{Provider: p.key, OK: true}, nil
}
func (p *stubLockableRHProvider) Search(_ context.Context, _ resourcehub.ProviderConfig, _ resourcehub.SearchQuery) (*resourcehub.SearchResult, error) {
	return &resourcehub.SearchResult{Provider: p.key}, nil
}
func (p *stubLockableRHProvider) Unlock(_ context.Context, _ resourcehub.ProviderConfig, _ resourcehub.UnlockRequest) (*resourcehub.UnlockResult, error) {
	if p.onUnlock != nil {
		p.onUnlock()
	}
	return &resourcehub.UnlockResult{OK: true, URL: "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, nil
}

type stubHDHiveUnlockCounter struct {
	onUnlock func()
}

func (s *stubHDHiveUnlockCounter) Configured() bool { return true }
func (s *stubHDHiveUnlockCounter) Search(_ context.Context, _ plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	return nil, nil
}
func (s *stubHDHiveUnlockCounter) Checkin(_ context.Context, _, _ string) (*plugins.HDHiveCheckinOutcome, error) {
	return &plugins.HDHiveCheckinOutcome{Success: true}, nil
}
func (s *stubHDHiveUnlockCounter) Unlock(_ context.Context, req plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	if s.onUnlock != nil {
		s.onUnlock()
	}
	return &plugins.HDHiveUnlockOutcome{Success: true, ShareURL: "https://115.com/s/hd" + req.Slug}, nil
}

func TestResourceHubGapCoverageRequiresPositiveTitleOrTMDBMatch(t *testing.T) {
	adapter := unifiedSubscriptionAdapter{}
	q := resources.Query{
		Title:         "黑镜",
		OriginalTitle: "Black Mirror",
		Aliases:       []string{"黑镜子"},
		TMDBID:        42009,
		Year:          2025,
		Season:        1,
		Episodes:      []int{1, 2},
	}

	// 1. Different show with identical year/season/episode MUST be rejected.
	if eps, ok := adapter.gapCoverage(q, "sidhub", map[string]any{
		"slug":  "sidhub:wrong-show",
		"title": "完全不同的剧 S01E01 2025 1080p",
		"year":  "2025",
	}); ok || len(eps) != 0 {
		t.Fatalf("different show with same year/season/ep must be rejected, got eps=%v ok=%v", eps, ok)
	}

	// 2. Candidate with mismatched non-zero TMDB ID MUST be rejected even if title matches.
	if eps, ok := adapter.gapCoverage(q, "sidhub", map[string]any{
		"slug":    "sidhub:wrong-tmdb",
		"title":   "黑镜 S01E01 2025",
		"tmdb_id": 99999,
		"year":    "2025",
	}); ok || len(eps) != 0 {
		t.Fatalf("candidate with mismatched TMDB ID must be rejected, got eps=%v ok=%v", eps, ok)
	}

	// 3. Candidate with matching TMDB ID is accepted.
	if eps, ok := adapter.gapCoverage(q, "sidhub", map[string]any{
		"slug":    "sidhub:good-tmdb",
		"title":   "Alternative Localized Name S01E01",
		"tmdb_id": 42009,
		"year":    "2025",
	}); !ok || len(eps) != 1 || eps[0] != 1 {
		t.Fatalf("candidate with matching TMDB ID must pass, got eps=%v ok=%v", eps, ok)
	}

	// 4. Candidate matching normalized CJK title, English OriginalTitle, Alias, or bilingual split passes.
	for _, title := range []string{
		"黑镜 S01E02 2160p",
		"Black.Mirror.S01E02.1080p.WEB-DL",
		"黑镜子.S01E02",
		"[GM-Team] 黑镜 / Black Mirror S01E02 [2025][1080p]",
	} {
		if eps, ok := adapter.gapCoverage(q, "sidhub", map[string]any{
			"slug":  "sidhub:good-title",
			"title": title,
			"year":  "2025",
		}); !ok || len(eps) != 1 || eps[0] != 2 {
			t.Fatalf("expected title %q to match target, got eps=%v ok=%v", title, eps, ok)
		}
	}

	// 5. P1-2 strict full-name match: target "Dark" MUST reject prefix/in-word collisions
	// ("Dark Isolation S01E01 2024 1080p", "Dark Matter S01E01 2024 2160p WEB-DL")
	// and accept exact base title releases including "Dark.S01E01.2017.BD.ISO".
	qDark := resources.Query{
		Title:    "Dark",
		TMDBID:   70523,
		Season:   1,
		Episodes: []int{1},
	}
	for _, badTitle := range []string{
		"Dark Web S01E01 2024 1080p WEB-DL",
		"Dark Isolation S01E01 2024 1080p",
		"Dark Matter S01E01 2024 2160p WEB-DL",
		"Dark Matter S01E01 2017 1080p BluRay",
		"Darkness S01E01 2017 1080p",
	} {
		if eps, ok := adapter.gapCoverage(qDark, "sidhub", map[string]any{
			"slug":  "sidhub:dark-wrong",
			"title": badTitle,
		}); ok || len(eps) != 0 {
			t.Fatalf("target Dark must reject %q, got eps=%v ok=%v", badTitle, eps, ok)
		}
	}
	for _, goodTitle := range []string{
		"Dark S01E01 2017 1080p WEB-DL",
		"Dark S01E01 2017 1080p BluRay",
		"Dark.S01E01.2017.BD.ISO",
	} {
		if eps, ok := adapter.gapCoverage(qDark, "sidhub", map[string]any{
			"slug":  "sidhub:dark-right",
			"title": goodTitle,
		}); !ok || len(eps) != 1 || eps[0] != 1 {
			t.Fatalf("target Dark must accept %q, got eps=%v ok=%v", goodTitle, eps, ok)
		}
	}

	// 6. Year-prefixed series title ("1923") must still cut at subsequent release/season markers
	// while rejecting spin-off titles with extra words.
	qYearTitle := resources.Query{
		Title:    "1923",
		TMDBID:   157744,
		Season:   1,
		Episodes: []int{1},
	}
	for _, goodTitle := range []string{
		"1923 S01E01 2022 2160p WEB-DL",
		"1923.S01E01.1080p.BluRay",
	} {
		if eps, ok := adapter.gapCoverage(qYearTitle, "sidhub", map[string]any{
			"slug":  "sidhub:1923-right",
			"title": goodTitle,
		}); !ok || len(eps) != 1 || eps[0] != 1 {
			t.Fatalf("target 1923 must accept %q, got eps=%v ok=%v", goodTitle, eps, ok)
		}
	}
	if eps, ok := adapter.gapCoverage(qYearTitle, "sidhub", map[string]any{
		"slug":  "sidhub:1923-spinoff",
		"title": "1923 Spin Off S01E01 2024 1080p",
	}); ok || len(eps) != 0 {
		t.Fatalf("target 1923 must reject spin-off title, got eps=%v ok=%v", eps, ok)
	}
}

type stubFBZErrorHDHiveClient struct {
	fulfillErr   error
	fulfillCalls atomic.Int32
}

func (s *stubFBZErrorHDHiveClient) Configured() bool { return true }
func (s *stubFBZErrorHDHiveClient) AccountInfo(_ context.Context) (map[string]any, error) {
	return map[string]any{"authorized": true, "points": 100}, nil
}
func (s *stubFBZErrorHDHiveClient) Search(_ context.Context, _ plugins.HDHiveSearchRequest) ([]plugins.HDHiveSearchItem, error) {
	return []plugins.HDHiveSearchItem{
		{
			Slug:       "fbz-paid-1",
			Title:      "Test Show S01E03 2160p",
			MediaType:  "tv",
			TMDBID:     "88888",
			PointsCost: 5,
			Raw: map[string]any{
				"pan_type":            "115",
				"unlock_points":       5,
				"unlock_points_known": true,
				"validate_status":     "valid",
			},
		},
	}, nil
}
func (s *stubFBZErrorHDHiveClient) Checkin(_ context.Context, _, _ string) (*plugins.HDHiveCheckinOutcome, error) {
	return &plugins.HDHiveCheckinOutcome{Success: true}, nil
}
func (s *stubFBZErrorHDHiveClient) Unlock(_ context.Context, _ plugins.HDHiveUnlockRequest) (*plugins.HDHiveUnlockOutcome, error) {
	return nil, errors.New("unexpected unlock call")
}
func (s *stubFBZErrorHDHiveClient) FulfillHDHive(_ context.Context, _ plugins.HDHiveFBZFulfillRequest) (*plugins.HDHiveFBZFulfillOutcome, error) {
	s.fulfillCalls.Add(1)
	if s.fulfillErr != nil {
		return nil, s.fulfillErr
	}
	return &plugins.HDHiveFBZFulfillOutcome{Success: true, Summary: "ok", DeliveryMode: "transfer_missing"}, nil
}

func TestFBZ422RollsBackGapTransferMark(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)
	secretKey := []byte("0123456789abcdef0123456789abcdef")

	fbzHive := &stubFBZErrorHDHiveClient{
		fulfillErr: &emby.FBZResourceSourceError{StatusCode: http.StatusUnprocessableEntity, Message: "请先选择命中缺集的文件"},
	}
	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"0":   {{CID: "100", Name: "115转存"}},
			"100": {{CID: "101", Name: "电影"}, {CID: "102", Name: "剧集"}},
		},
	}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithSecretKey(secretKey),
		plugins.WithCloud115Client(stub115),
		plugins.WithHDHiveClient(fbzHive),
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
	if _, err := pluginsSvc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"dry_run":              false,
		"unlock_limit_enabled": false,
		"unlock_rate_count":    20,
	}, "test"); err != nil {
		t.Fatalf("save hdhive: %v", err)
	}
	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	hubSvc := resourcehub.NewService(resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, secretKey))
	if err := hubSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("resourcehub schema: %v", err)
	}
	libSvc.StartGapAutoFillWorker(ctx)
	defer libSvc.StopGapAutoFillWorker()

	gapPipe := NewGapResourcePipeline(nil, hubSvc, pluginsSvc, libSvc, mgr.MediaHub.Reader)
	q := resources.Query{
		SeriesID:  "s-fbz-422",
		Title:     "Test Show",
		TMDBID:    88888,
		Year:      2025,
		Season:    1,
		MediaType: "tv",
		Episodes:  []int{3},
	}
	_, err := gapPipe.Transfer(ctx, q, resources.HDHive, map[string]any{
		"provider":            resources.HDHive,
		"slug":                "fbz-paid-1",
		"title":               "Test Show S01E03 2160p",
		"pan_type":            "115",
		"unlock_points":       5,
		"unlock_points_known": true,
	}, []int{3})
	if !errors.Is(err, resources.ErrTransferNotStarted) {
		t.Fatalf("expected ErrTransferNotStarted on FBZ 422, got %v", err)
	}
	if fbzHive.fulfillCalls.Load() != 1 {
		t.Fatalf("expected 1 fulfill call, got %d", fbzHive.fulfillCalls.Load())
	}

	var pendingCount int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_transfer_marks WHERE series_id = 's-fbz-422' AND status = 'subscription_pending'`).Scan(&pendingCount); err != nil {
		t.Fatalf("query gap_transfer_marks: %v", err)
	}
	if pendingCount != 0 {
		t.Fatalf("expected FBZ 422 to roll back subscription_pending mark, got %d", pendingCount)
	}
}

func TestHDHiveUnlimitedPointsNotOverriddenByLegacyMaxCreditZero(t *testing.T) {
	ctx := context.Background()
	mgr := openP2TestDB(t)
	secretKey := []byte("0123456789abcdef0123456789abcdef")

	fbzHive := &stubFBZErrorHDHiveClient{}
	stub115 := &stubSubCloud115Client{
		folders: map[string][]plugins.Cloud115Folder{
			"0":   {{CID: "100", Name: "115转存"}},
			"100": {{CID: "101", Name: "电影"}, {CID: "102", Name: "剧集"}},
		},
	}
	pluginsSvc := plugins.NewService(
		plugins.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		plugins.WithSecretKey(secretKey),
		plugins.WithCloud115Client(stub115),
		plugins.WithHDHiveClient(fbzHive),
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
	libSvc := library.NewService(library.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library schema: %v", err)
	}
	hubSvc := resourcehub.NewService(resourcehub.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, secretKey))
	if err := hubSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("resourcehub schema: %v", err)
	}
	// Ensure legacy max_credit is explicitly seeded at default 0.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE subscription_legacy_sources SET max_credit = 0 WHERE source_key = 'hdhive'`); err != nil {
		t.Fatalf("set legacy max_credit=0: %v", err)
	}
	libSvc.StartGapAutoFillWorker(ctx)
	defer libSvc.StopGapAutoFillWorker()

	router := &resources.MultiSourceRouter{HDHive: pluginsSvc.SearchHDHiveResources}
	router.DynamicSearchAll = NewDynamicMultiSourceSearchAll(router, hubSvc, pluginsSvc, libSvc, mgr.MediaHub.Reader)
	adapter := unifiedSubscriptionAdapter{router: router, hub: hubSvc, plugins: pluginsSvc, library: libSvc, db: mgr.MediaHub.Reader}
	gapPipe := NewGapResourcePipeline(router, hubSvc, pluginsSvc, libSvc, mgr.MediaHub.Reader)

	// 1. unlock_limit_enabled=false + legacy max_credit=0 -> resolveHDHiveMaxUnlockPoints returns nil, search & transfer accept paid resource.
	if _, err := pluginsSvc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"dry_run":              false,
		"unlock_limit_enabled": false,
		"unlock_rate_count":    20,
	}, "test"); err != nil {
		t.Fatalf("save hdhive unlimited: %v", err)
	}
	srcZero := resourcehub.SourceSettings{Key: resources.HDHive, Legacy: true, Enabled: true, MaxCredit: 0}
	if got := adapter.resolveHDHiveMaxUnlockPoints(ctx, srcZero); got != nil {
		t.Fatalf("expected nil max unlock points when unlock_limit_enabled=false and max_credit=0, got %d", *got)
	}
	srcPos := resourcehub.SourceSettings{Key: resources.HDHive, Legacy: true, Enabled: true, MaxCredit: 3}
	if got := adapter.resolveHDHiveMaxUnlockPoints(ctx, srcPos); got == nil || *got != 3 {
		t.Fatalf("expected explicit positive max_credit=3 preserved, got %v", got)
	}

	q := resources.Query{
		Automatic: true,
		SeriesID:  "s-unlim",
		Title:     "Test Show",
		TMDBID:    88888,
		Year:      2025,
		Season:    1,
		MediaType: "tv",
		Episodes:  []int{3},
		Providers: []string{resources.HDHive},
	}
	dynRes := router.SearchAll(ctx, q)
	if len(dynRes.Items) != 1 || dynRes.Items[0]["slug"] != "fbz-paid-1" {
		t.Fatalf("expected DynamicSearchAll to accept paid HDHive item under unlock_limit_enabled=false, got items=%+v reasons=%+v", dynRes.Items, dynRes.Reasons)
	}
	items, code := adapter.searchSource(ctx, srcZero, q)
	if code != "" || len(items) != 1 || items[0]["slug"] != "fbz-paid-1" {
		t.Fatalf("expected searchSource to accept paid HDHive item under unlock_limit_enabled=false, got items=%+v code=%v", items, code)
	}

	// Strict gap transfer (TransferHDHiveSubscriptionToWithLimit).
	if _, err := gapPipe.Transfer(ctx, q, resources.HDHive, map[string]any{
		"provider":            resources.HDHive,
		"slug":                "fbz-paid-1",
		"title":               "Test Show S01E03 2160p",
		"pan_type":            "115",
		"unlock_points":       5,
		"unlock_points_known": true,
	}, []int{3}); err != nil {
		t.Fatalf("expected strict gap transfer to succeed under unlock_limit_enabled=false + max_credit=0, got %v", err)
	}

	// Non-strict transfer (TransferHDHiveSubscriptionWithLimit).
	if _, err := adapter.transfer(ctx, subscription.TransferRequest{
		Automatic: true,
		Subscription: subscription.ContentSubscription{
			Title:     "Test Show",
			MediaType: "tv",
			TMDBID:    88888,
			Year:      2025,
			Season:    1,
			SourceTag: "manual",
		},
		Candidate: subscription.SearchCandidate{
			Provider:     resources.HDHive,
			Slug:         "fbz-paid-non-strict",
			Title:        "Test Show S01E04 2160p",
			PanType:      "115",
			Episodes:     []int{4},
			Locked:       true,
			UnlockPoints: 5,
			ProviderData: map[string]any{
				"pan_type":            "115",
				"unlock_points":       5,
				"unlock_points_known": true,
			},
		},
	}); err != nil {
		t.Fatalf("expected non-strict transfer to succeed under unlock_limit_enabled=false + max_credit=0, got %v", err)
	}

	// 2. unlock_limit_enabled=true (default) + max_credit=0 -> resolveHDHiveMaxUnlockPoints returns &0, paid item rejected with PointsExceeded.
	if _, err := pluginsSvc.SavePluginConfig(ctx, "hdhive", map[string]any{
		"dry_run":              false,
		"unlock_limit_enabled": true,
		"unlock_points_limit":  10,
		"unlock_rate_count":    20,
	}, "test"); err != nil {
		t.Fatalf("save hdhive limited: %v", err)
	}
	if got := adapter.resolveHDHiveMaxUnlockPoints(ctx, srcZero); got == nil || *got != 0 {
		t.Fatalf("expected &0 when unlock_limit_enabled=true and max_credit=0, got %v", got)
	}
	if items, code := adapter.searchSource(ctx, srcZero, q); len(items) != 0 || code != resources.PointsExceeded {
		t.Fatalf("expected searchSource PointsExceeded when unlock_limit_enabled=true and max_credit=0, got items=%+v code=%v", items, code)
	}
	if _, err := gapPipe.Transfer(ctx, q, resources.HDHive, map[string]any{
		"provider":            resources.HDHive,
		"slug":                "fbz-paid-blocked",
		"title":               "Test Show S01E05 2160p",
		"pan_type":            "115",
		"unlock_points":       5,
		"unlock_points_known": true,
	}, []int{5}); err == nil || resources.Reason(err) != resources.PointsExceeded {
		t.Fatalf("expected PointsExceeded when unlock_limit_enabled=true and max_credit=0, got %v", err)
	}
}
