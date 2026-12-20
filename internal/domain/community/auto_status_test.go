package community_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/resources"
)

type stubAutoStatusProvider struct {
	mp map[string]map[string]any
}

func (s stubAutoStatusProvider) MoviePilotStatuses(ctx context.Context) (map[string]map[string]any, error) {
	return s.mp, nil
}

func (s stubAutoStatusProvider) HDHiveResults(ctx context.Context, item community.AutoStatusItem) ([]map[string]any, error) {
	// TV item with a valid, season-matching resource.
	return []map[string]any{
		{"validate_status": "valid", "title": "Severance S01E01-E10", "name": "Severance", "remark": "2160p WEB-DL"},
	}, nil
}

// TestAdminAutoStatusReturnsLegacyShape guards the requests_admin.html
// "自动接单状态" card contract: POST body {items:[...]} must produce data keyed
// by "media_type:tmdb_id:season" with {mp, hdhive, checked_at} per item.
func TestAdminAutoStatusReturnsLegacyShape(t *testing.T) {
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
		community.WithAutoStatusProvider(stubAutoStatusProvider{
			mp: map[string]map[string]any{
				"tv:66:1": {"state": "R", "total_episode": 10, "completed_episode": 4, "lack_episode": 6},
			},
		}),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	body := map[string]any{
		"items": []map[string]any{
			{"tmdb_id": 66, "season": 1, "media_type": "tv", "title": "Severance"},
			{"tmdb_id": 66, "season": 1, "media_type": "tv", "title": "Severance"}, // duplicate, must dedupe
			{"tmdb_id": 0, "season": 0, "media_type": "tv", "title": "bad"},        // invalid, dropped
		},
	}
	rec := doJSONReq(t, router, http.MethodPost, "/api/manage/requests/auto-status", body, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST auto-status = %d: %s", rec.Code, rec.Body.String())
	}
	m := assertSuccessStatus(t, "auto-status", rec)
	data, ok := m["data"].(map[string]any)
	if !ok {
		t.Fatalf("auto-status data not a map: %T %v", m["data"], m["data"])
	}
	if len(data) != 1 {
		t.Fatalf("expected 1 deduped item, got %d: %v", len(data), data)
	}
	entry, ok := data["tv:66:1"].(map[string]any)
	if !ok {
		t.Fatalf("missing tv:66:1 key: %v", data)
	}
	mp, _ := entry["mp"].(map[string]any)
	if mp == nil {
		t.Fatalf("missing mp state: %v", entry)
	}
	if mp["status"] != "running" || mp["label"] != "MP 订阅中" {
		t.Fatalf("unexpected mp state: %v", mp)
	}
	if mp["detail"] != "4/10，缺 6 集" {
		t.Fatalf("unexpected mp detail: %v", mp)
	}
	hd, _ := entry["hdhive"].(map[string]any)
	if hd == nil {
		t.Fatalf("missing hdhive state: %v", entry)
	}
	if hd["status"] != "available" || hd["matched_count"].(float64) != 1 {
		t.Fatalf("unexpected hdhive state: %v", hd)
	}
	if _, hasCheckedAt := entry["checked_at"]; !hasCheckedAt {
		t.Fatalf("missing checked_at: %v", entry)
	}

	// Empty items returns empty data map, not an error.
	rec = doJSONReq(t, router, http.MethodPost, "/api/manage/requests/auto-status", map[string]any{"items": []any{}}, adm)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST auto-status empty = %d: %s", rec.Code, rec.Body.String())
	}
	m = assertSuccessStatus(t, "auto-status empty", rec)
	if d, _ := m["data"].(map[string]any); d == nil || len(d) != 0 {
		t.Fatalf("expected empty data map, got %v", m["data"])
	}
}

func TestRequestSourcesUseSameRouterForProbeSearchAndTransfer(t *testing.T) {
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO media_requests (tmdb_id, media_type, title, status, season, request_type, created_at, updated_at) VALUES (66, 'tv', 'Severance', 0, 2, 'new', '2026-01-01 00:00:00', '2026-01-01 00:00:00')`); err != nil {
		t.Fatal(err)
	}

	hdCalls, aiyingCalls, transferCalls := 0, 0, 0
	order := "hdhive_then_aiying"
	router := &resources.MultiSourceRouter{
		Order: func(context.Context) string { return order },
		HDHive: func(context.Context, resources.Query) ([]map[string]any, error) {
			hdCalls++
			return []map[string]any{{"title": "Severance S01E01", "validate_status": "valid"}}, nil
		},
		Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			aiyingCalls++
			if q.TMDBID != 66 || q.Season != 2 || q.Title != "Severance" {
				t.Errorf("scope lost: %#v", q)
			}
			return []map[string]any{{"slug": "aiying:cached-resource", "title": "Severance S02E03"}}, nil
		},
		AcceptHDHive: community.HDHiveResourceMatches,
	}
	svc.AttachResourceRouter(router, func(_ context.Context, slug string, dryRun bool) (map[string]any, error) {
		transferCalls++
		if slug != "aiying:cached-resource" || dryRun {
			t.Errorf("wrong slug=%s dryRun=%v", slug, dryRun)
		}
		return map[string]any{"status": "success", "provider": "aiying"}, nil
	})
	r := chi.NewRouter()
	svc.MountAdminRoutes(r)
	admin := &auth.Principal{UserID: "admin", Role: "admin"}
	query := map[string]any{"media_type": "tv", "tmdb_id": 66, "season": 2, "title": "Severance", "episodes": []int{3}}

	// P1-4: background auto-status polling must NEVER call Aiying, even if Order is aiying_only.
	order = "aiying_only"
	rec := doJSONReq(t, r, http.MethodPost, "/api/manage/requests/auto-status", map[string]any{"items": []any{query}}, admin)
	m := assertSuccessStatus(t, "auto-status", rec)
	data := m["data"].(map[string]any)["tv:66:2"].(map[string]any)
	if aiyingCalls != 0 || hdCalls != 1 {
		t.Fatalf("auto-status must only query HDHive and never Aiying: HD=%d Aiying=%d", hdCalls, aiyingCalls)
	}
	if mp, _ := data["matched_provider"].(string); mp != "" {
		t.Fatalf("expected no matched_provider when HDHive had no season match, got %#v", data)
	}

	// Explicit resource search endpoints DO route through Aiying fallback.
	order = "hdhive_then_aiying"
	rec = doJSONReq(t, r, http.MethodPost, "/api/manage/requests/resources/search", query, admin)
	m = assertSuccessStatus(t, "resource search", rec)
	if m["matched_provider"] != "aiying" || m["fallback_used"] != true || m["fallback_reason"] != "no_match" {
		t.Fatalf("wrong route result: %#v", m)
	}
	rec = doJSONReq(t, r, http.MethodPost, "/api/manage/requests/ai/hdhive-search", query, admin)
	m = assertSuccessStatus(t, "ai hdhive-search", rec)
	if m["matched_provider"] != "aiying" || aiyingCalls != 2 {
		t.Fatalf("ai hdhive-search did not route to aiying: %#v aiyingCalls=%d", m, aiyingCalls)
	}

	// Dry-run execute must not call transfer or mutate request status.
	rec = doJSONReq(t, r, http.MethodPost, "/api/manage/requests/ai/one-click/execute", map[string]any{
		"slug": "aiying:cached-resource", "tmdb_id": 66, "season": 2, "mark_request_pending": true, "dry_run": true,
	}, admin)
	m = assertSuccessStatus(t, "dry transfer", rec)
	if m["dry_run"] != true || transferCalls != 0 {
		t.Fatal("dry-run transfer escaped")
	}
	var st int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT status FROM media_requests WHERE tmdb_id = 66 AND season = 2`).Scan(&st); err != nil || st != 0 {
		t.Fatalf("dry-run mutated request status to %d (err=%v)", st, err)
	}

	// Live execute with mark_request_pending transitions status 0 -> 7 (waiting_library).
	rec = doJSONReq(t, r, http.MethodPost, "/api/manage/requests/ai/one-click/execute", map[string]any{
		"slug": "aiying:cached-resource", "tmdb_id": 66, "season": 2, "mark_request_pending": true,
	}, admin)
	assertSuccessStatus(t, "Aiying one click", rec)
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT status FROM media_requests WHERE tmdb_id = 66 AND season = 2`).Scan(&st); err != nil || st != 7 {
		t.Fatalf("expected request status 7 (waiting_library), got %d (err=%v)", st, err)
	}
	if hdCalls != 3 || aiyingCalls != 2 || transferCalls != 1 {
		t.Fatalf("receipts: HD=%d Aiying=%d transfer=%d", hdCalls, aiyingCalls, transferCalls)
	}
}

func TestHDHiveResourceMatchesFiltersNon115Websites(t *testing.T) {
	// Manual search accepts both 115 and Quark, while rejecting unsupported pans like Baidu.
	movieManual := resources.Query{TMDBID: 1022789, MediaType: "movie", Season: 0}
	if !community.HDHiveResourceMatches(movieManual, map[string]any{"title": "头脑特工队2", "website": "quark"}) {
		t.Fatal("expected manual movie query to accept quark website")
	}
	if !community.HDHiveResourceMatches(movieManual, map[string]any{"title": "头脑特工队2", "url": "https://pan.quark.cn/s/6130624d1c2d"}) {
		t.Fatal("expected manual movie query to accept pan.quark.cn url")
	}
	if community.HDHiveResourceMatches(movieManual, map[string]any{"title": "头脑特工队2", "website": "baidu"}) {
		t.Fatal("expected manual movie query to reject baidu website")
	}
	if !community.HDHiveResourceMatches(movieManual, map[string]any{"title": "头脑特工队2", "website": "115"}) {
		t.Fatal("expected manual movie query to accept 115 website")
	}
	// Automatic unattended search stays 115-only.
	movieAuto := resources.Query{TMDBID: 1022789, MediaType: "movie", Season: 0, Automatic: true}
	if community.HDHiveResourceMatches(movieAuto, map[string]any{"title": "头脑特工队2", "website": "quark"}) {
		t.Fatal("expected automatic movie query to reject quark website")
	}
	tvQ := resources.Query{TMDBID: 100, MediaType: "tv", Season: 1}
	if community.HDHiveResourceMatches(tvQ, map[string]any{"title": "S01 全集", "website": "baidu"}) {
		t.Fatal("expected tv query to reject baidu website")
	}
	if !community.HDHiveResourceMatches(tvQ, map[string]any{"title": "S01 全集", "website": "quark"}) {
		t.Fatal("expected manual tv query to accept quark website")
	}
	if !community.HDHiveResourceMatches(tvQ, map[string]any{"title": "S01 全集", "website": "115"}) {
		t.Fatal("expected tv query to accept 115 website")
	}
}
