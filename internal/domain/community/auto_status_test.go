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
	svc := community.NewService()
	hdCalls, aiyingCalls, transferCalls := 0, 0, 0
	router := &resources.MultiSourceRouter{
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
	svc.AttachResourceRouter(router, func(_ context.Context, slug string) (map[string]any, error) {
		transferCalls++
		if slug != "aiying:cached-resource" {
			t.Errorf("wrong slug %s", slug)
		}
		return map[string]any{"status": "success", "provider": "aiying"}, nil
	})
	r := chi.NewRouter()
	svc.MountAdminRoutes(r)
	admin := &auth.Principal{UserID: "admin", Role: "admin"}
	query := map[string]any{"media_type": "tv", "tmdb_id": 66, "season": 2, "title": "Severance", "episodes": []int{3}}
	rec := doJSONReq(t, r, http.MethodPost, "/api/manage/requests/auto-status", map[string]any{"items": []any{query}}, admin)
	m := assertSuccessStatus(t, "auto-status", rec)
	data := m["data"].(map[string]any)["tv:66:2"].(map[string]any)
	if data["matched_provider"] != "aiying" || data["hdhive"].(map[string]any)["status"] != "available" ||
		len(data["aiying"].([]any)) != 1 {
		t.Fatalf("probe lost candidate or legacy shape: %#v", data)
	}
	rec = doJSONReq(t, r, http.MethodPost, "/api/manage/requests/resources/search", query, admin)
	m = assertSuccessStatus(t, "resource search", rec)
	if m["matched_provider"] != "aiying" || m["fallback_used"] != true || m["fallback_reason"] != "no_match" {
		t.Fatalf("wrong route result: %#v", m)
	}
	rec = doJSONReq(t, r, http.MethodPost, "/api/manage/requests/ai/one-click/execute", map[string]any{"slug": "aiying:cached-resource", "dry_run": true}, admin)
	m = assertSuccessStatus(t, "dry transfer", rec)
	if m["dry_run"] != true || transferCalls != 0 {
		t.Fatal("dry-run transfer escaped")
	}
	rec = doJSONReq(t, r, http.MethodPost, "/api/manage/requests/ai/one-click/execute", map[string]any{"slug": "aiying:cached-resource"}, admin)
	assertSuccessStatus(t, "Aiying one click", rec)
	if hdCalls != 2 || aiyingCalls != 2 || transferCalls != 1 {
		t.Fatalf("receipts: HD=%d Aiying=%d transfer=%d", hdCalls, aiyingCalls, transferCalls)
	}
}
