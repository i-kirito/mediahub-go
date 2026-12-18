package community_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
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
