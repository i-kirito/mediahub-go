package community_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
)

type legacyEmbyUserLister struct {
	users []community.EmbyUserInfo
}

func (l *legacyEmbyUserLister) ListCommunityUsers(context.Context) ([]community.EmbyUserInfo, error) {
	return l.users, nil
}

func TestLegacyPointsAdminEndpointsAndRequestEpisodesField(t *testing.T) {
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithEmbyChecker(&mockEmby{links: map[int64]community.LibraryLink{}}),
		community.WithEmbyUserLister(&legacyEmbyUserLister{users: []community.EmbyUserInfo{
			{ID: "u1", Name: "Alice", LastActivityDate: "2026-12-15T08:00:00Z"},
			{ID: "u2", Name: "Bob", LastActivityDate: ""},
			{ID: "u4", Name: "Dave", LastActivityDate: "2026-12-14T20:30:00Z"},
		}}),
		community.WithPrivateMode(false),
	)
	ctx := context.Background()
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS point_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT, username TEXT, action TEXT,
		amount INTEGER, balance INTEGER, created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		t.Fatalf("create point_logs: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO users_meta (user_id, points) VALUES ('u1', 120), ('u2', 50), ('u3', 0), ('u9', 10)`); err != nil {
		t.Fatalf("seed users_meta: %v", err)
	}
	// 25 recent rows for u1 -> triggers legacy anomaly threshold (>=20 ops).
	for i := 0; i < 25; i++ {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
			`INSERT INTO point_logs (user_id, username, action, amount, balance) VALUES ('u1', 'Alice', '每日签到', 60, 120)`); err != nil {
			t.Fatalf("seed point_logs %d: %v", i, err)
		}
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO point_logs (user_id, username, action, amount, balance) VALUES ('u2', 'Bob', '商城兑换', -10, 50), ('u9', 'Ghost', '每日签到', 5, 10)`); err != nil {
		t.Fatalf("seed extra point_logs: %v", err)
	}
	// Request with empty episodes must still serialize the episodes key.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season, episodes, request_type, created_at, updated_at)
		VALUES (999001, 'tv', 'No Episodes', '2026', 0, 1, '', 'update', ?, ?)`,
		time.Now().UTC().Format("2006-01-02 15:04:05"), time.Now().UTC().Format("2006-01-02 15:04:05")); err != nil {
		t.Fatalf("seed media_requests: %v", err)
	}

	mainRouter := chi.NewRouter()
	svc.MountAdminRoutes(mainRouter)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	// /api/points/users merges Emby users with users_meta.points and returns legacy ui fields.
	usersResp := assertSuccessStatus(t, "points/users", doJSONReq(t, mainRouter, http.MethodGet, "/api/points/users?page=1&page_size=50", nil, adm))
	usersRaw := usersResp["data"].([]any)
	if len(usersRaw) == 0 {
		t.Fatalf("expected non-empty legacy points users, got %v", usersResp)
	}
	byID := make(map[string]map[string]any)
	for _, raw := range usersRaw {
		u := raw.(map[string]any)
		byID[u["id"].(string)] = u
	}
	for _, uid := range []string{"u1", "u2", "u3", "u4", "u9"} {
		if _, ok := byID[uid]; !ok {
			t.Fatalf("missing merged user %s in %v", uid, usersRaw)
		}
	}
	u1 := byID["u1"]
	if u1["name"] != "Alice" || int(u1["points"].(float64)) != 120 || int(u1["balance"].(float64)) != 120 {
		t.Fatalf("unexpected u1 points row: %v", u1)
	}
	if int(u1["total_earned"].(float64)) != 1500 || int(u1["total_spent"].(float64)) != 0 {
		t.Fatalf("unexpected u1 earned/spent aggregates: %v", u1)
	}
	for _, key := range []string{"user_id", "username", "streak_count", "last_checkin_date", "checked_in_today"} {
		if _, ok := u1[key]; !ok {
			t.Fatalf("u1 points row missing %s: %v", key, u1)
		}
	}
	if last, _ := u1["last_active"].(string); last == "" || last == "从未活跃" {
		t.Fatalf("expected formatted last_active for u1, got %v", u1["last_active"])
	}
	if byID["u2"]["name"] != "Bob" || byID["u2"]["last_active"] != "从未活跃" || int(byID["u2"]["points"].(float64)) != 50 {
		t.Fatalf("unexpected u2 row: %v", byID["u2"])
	}
	if byID["u3"]["name"] != "u3" || int(byID["u3"]["points"].(float64)) != 0 {
		t.Fatalf("unexpected non-emby left join row u3: %v", byID["u3"])
	}

	// /api/points/analytics returns legacy summary/trend/anomalies shape backed by point_logs.
	an := assertSuccessStatus(t, "points/analytics", doJSONReq(t, mainRouter, http.MethodGet, "/api/points/analytics?days=30", nil, adm))
	data := an["data"].(map[string]any)
	summary := data["summary"].(map[string]any)
	issued := summary["issued"].(float64)
	consumed := summary["consumed"].(float64)
	if issued <= 0 || consumed <= 0 || summary["net"].(float64) != issued-consumed {
		t.Fatalf("unexpected legacy analytics summary: %v", summary)
	}
	trend := data["trend"].([]any)
	if len(trend) != 30 {
		t.Fatalf("expected 30-day trend, got %d", len(trend))
	}
	last := trend[len(trend)-1].(map[string]any)
	if last["operations"].(float64) <= 0 {
		t.Fatalf("expected non-empty today trend bucket: %v", last)
	}
	anomalies := data["anomalies"].([]any)
	if len(anomalies) == 0 {
		t.Fatalf("expected legacy anomaly for u1, got %v", data)
	}
	a0 := anomalies[0].(map[string]any)
	if a0["user_id"] != "u1" || a0["username"] != "Alice" || a0["operations"].(float64) < 20 || a0["volume"].(float64) < 1000 {
		t.Fatalf("unexpected anomaly row: %v", a0)
	}

	// /api/points/logs reads point_logs with balance and local created_at fields.
	logsResp := assertSuccessStatus(t, "points/logs", doJSONReq(t, mainRouter, http.MethodGet, "/api/points/logs?page=1&page_size=50", nil, adm))
	if int(logsResp["total"].(float64)) < 27 {
		t.Fatalf("expected legacy point_logs total >=27, got %v", logsResp["total"])
	}
	logs := logsResp["data"].([]any)
	if len(logs) == 0 {
		t.Fatalf("expected non-empty legacy point logs")
	}
	log0 := logs[0].(map[string]any)
	for _, key := range []string{"user_id", "username", "action", "amount", "balance", "created_at"} {
		if _, ok := log0[key]; !ok {
			t.Fatalf("legacy point log missing %s: %v", key, log0)
		}
	}
	if created, _ := log0["created_at"].(string); len(created) < 16 {
		t.Fatalf("legacy point log created_at malformed: %v", log0["created_at"])
	}

	// /api/manage/requests must always serialize episodes (even empty string) to avoid Alpine errors.
	reqResp := assertSuccessStatus(t, "manage/requests", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests?page=1&page_size=50", nil, adm))
	items := reqResp["items"].([]any)
	found := false
	for _, raw := range items {
		item := raw.(map[string]any)
		if int(item["tmdb_id"].(float64)) == 999001 {
			found = true
			episodes, ok := item["episodes"]
			if !ok {
				t.Fatalf("episodes key omitted for empty episodes request: %v", item)
			}
			if episodes != "" {
				t.Fatalf("expected empty episodes string, got %v", episodes)
			}
		}
	}
	if !found {
		t.Fatalf("seeded request 999001 not found in %v", items)
	}
}
