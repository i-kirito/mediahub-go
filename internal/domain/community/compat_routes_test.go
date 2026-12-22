package community_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
)

func decodeJSONMap(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("failed to decode json (status=%d): %v | body=%s", rec.Code, err, rec.Body.String())
	}
	return m
}

func assertSuccessStatus(t *testing.T, label string, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: expected 200, got %d: %s", label, rec.Code, rec.Body.String())
	}
	m := decodeJSONMap(t, rec)
	if m["status"] != "success" {
		t.Fatalf("%s: expected status=success, got %v: %s", label, m["status"], rec.Body.String())
	}
	return m
}

// TestPortalRouterIsolation strictly verifies that MountPortalRoutes NEVER exposes any admin route.
func TestPortalRouterIsolation(t *testing.T) {
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithPrivateMode(false),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	portal := chi.NewRouter()
	svc.MountPortalRoutes(portal)

	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	// These admin routes MUST return 404 on the Portal router even with an admin Principal!
	must404 := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodGet, "/api/bot/settings", nil},
		{http.MethodPost, "/api/bot/settings", map[string]any{"enable_bot": true}},
		{http.MethodGet, "/api/bot/tg_bindings", nil},
		{http.MethodPost, "/api/bot/lottery_draw", nil},
		{http.MethodGet, "/api/bot/library-notify/libraries", nil},
		{http.MethodGet, "/api/points", nil},
		{http.MethodGet, "/api/points/config", nil},
		{http.MethodPost, "/api/points/config", map[string]any{"configs": map[string]any{"req_cost": "10"}}},
		{http.MethodGet, "/api/points/analytics", nil},
		{http.MethodGet, "/api/points/users", nil},
		{http.MethodGet, "/api/points/logs", nil},
		{http.MethodPost, "/api/points/batch_update", map[string]any{"user_ids": []string{"u1"}, "amount": 10}},
		{http.MethodPost, "/api/points/pk/clear", nil},
		{http.MethodGet, "/api/manage/requests", nil},
		{http.MethodGet, "/api/manage/requests/ai/approvals", nil},
		{http.MethodGet, "/api/manage/requests/auto/settings", nil},
		{http.MethodPost, "/api/manage/requests/batch", map[string]any{"items": []any{}, "action": "approve"}},
		{http.MethodPost, "/api/manage/feedback/action", map[string]any{"id": 1, "action": "resolve"}},
		{http.MethodPost, "/api/messages/broadcast", map[string]any{"content": "hi"}},
		{http.MethodPost, "/api/messages/send", map[string]any{"user_id": "u1", "content": "hi"}},
		{http.MethodGet, "/api/messages/conversations", nil},
		{http.MethodGet, "/api/messages/mutes", nil},
		{http.MethodPost, "/api/messages/mute", map[string]any{"user_id": "u1"}},
		{http.MethodGet, "/api/messages/bot_config", nil},
	}
	for _, tc := range must404 {
		rec := doJSONReq(t, portal, tc.method, tc.path, tc.body, adm)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("PORTAL ISOLATION VIOLATION: %s %s returned %d, want 404: %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// PUT/DELETE /api/announcements/{id} must NOT succeed on Portal (405 Method Not Allowed since GET exists).
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		rec := doJSONReq(t, portal, method, "/api/announcements/1", map[string]any{"title": "hacked"}, adm)
		if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
			t.Fatalf("PORTAL ISOLATION VIOLATION: %s /api/announcements/1 returned %d, want 404/405: %s", method, rec.Code, rec.Body.String())
		}
	}
}

// TestMainCombinedRouterAndAll118CompatEndpoints mounts BOTH MountAdminRoutes and MountPortalRoutes
// on the same chi.Router (mirroring internal/web/router.go Main :10307) and exercises all Phase 2C endpoints.
func TestMainCombinedRouterAndAllCompatEndpoints(t *testing.T) {
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	tmdb := &mockTMDB{
		items: []community.TMDBSearchItem{
			{TMDBID: 603, MediaType: "movie", Title: "The Matrix", Year: "1999", PosterPath: "/matrix.jpg", Overview: "Red pill", VoteAverage: 8.7},
			{TMDBID: 1399, MediaType: "tv", Title: "Game of Thrones", Year: "2011", PosterPath: "/got.jpg", Overview: "Winter is coming", VoteAverage: 8.4},
		},
	}
	emby := &mockEmby{
		links: map[int64]community.LibraryLink{
			603: {TMDBID: 603, Exists: true, ItemID: "emby-603", Title: "The Matrix", LibraryName: "Movies"},
		},
	}
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithTMDBSearcher(tmdb),
		community.WithEmbyChecker(emby),
		community.WithClock(func() time.Time { return now }),
		community.WithDryRun(true),
		community.WithPrivateMode(false),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Mirror internal/web/router.go mounting both Admin and Portal groups onto a shared Main router.
	mainRouter := chi.NewRouter()
	mainRouter.Group(func(admin chi.Router) {
		svc.MountAdminRoutes(admin)
	})
	mainRouter.Group(func(portal chi.Router) {
		svc.MountPortalRoutes(portal)
	})

	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}
	u1 := &auth.Principal{UserID: "user-1", Username: "alice", Role: "user"}
	u2 := &auth.Principal{UserID: "user-2", Username: "bob", Role: "user"}

	// Seed a movie request and a TV request from u1.
	assertSuccessStatus(t, "submit movie", doJSONReq(t, mainRouter, http.MethodPost, "/api/requests/submit", map[string]any{
		"tmdb_id": 603, "media_type": "movie", "title": "The Matrix", "year": "1999", "poster_path": "/matrix.jpg",
	}, u1))
	assertSuccessStatus(t, "submit tv", doJSONReq(t, mainRouter, http.MethodPost, "/api/requests/submit", map[string]any{
		"tmdb_id": 1399, "media_type": "tv", "title": "Game of Thrones", "season": 1, "poster_path": "/got.jpg",
	}, u1))

	// ============== 1. Admin Requests (26 endpoints) ==============
	t.Run("AdminRequests26", func(t *testing.T) {
		// 1. GET /api/manage/requests (+ ?badge=1)
		m := assertSuccessStatus(t, "manage/requests", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests?page=1&page_size=20", nil, adm))
		if m["counts"] == nil || m["requests"] == nil || m["data"] == nil {
			t.Fatalf("missing counts/requests/data in /api/manage/requests: %+v", m)
		}
		assertSuccessStatus(t, "manage/requests?badge=1", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests?badge=1", nil, adm))

		// 2-5. AI approvals CRUD + approve/reject
		c1 := assertSuccessStatus(t, "ai/approvals create 1", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/ai/approvals", map[string]any{
			"tmdb_id": 603, "media_type": "movie", "title": "The Matrix", "source": "ai-src-1",
		}, adm))
		id1 := int64(c1["item"].(map[string]any)["id"].(float64))
		c2 := assertSuccessStatus(t, "ai/approvals create 2", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/ai/approvals", map[string]any{
			"tmdb_id": 1399, "season": 1, "media_type": "tv", "title": "GoT", "source": "ai-src-2",
		}, adm))
		id2 := int64(c2["item"].(map[string]any)["id"].(float64))
		assertSuccessStatus(t, "ai/approvals list", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests/ai/approvals", nil, adm))
		assertSuccessStatus(t, "ai/approvals approve", doJSONReq(t, mainRouter, http.MethodPost, fmt.Sprintf("/api/manage/requests/ai/approvals/%d/approve", id1), nil, adm))
		assertSuccessStatus(t, "ai/approvals reject", doJSONReq(t, mainRouter, http.MethodPost, fmt.Sprintf("/api/manage/requests/ai/approvals/%d/reject", id2), map[string]any{"reason": "dup"}, adm))

		// 6-14. AI one-click, jobs, ticket-state, tmdb-lookup, analyze, fix/apply, hdhive-search, transfer/preview
		ocExec := assertSuccessStatus(t, "ai/one-click/execute", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/ai/one-click/execute", map[string]any{
			"tmdb_id": 603, "media_type": "movie", "title": "The Matrix",
		}, adm))
		jobID := int64(ocExec["job_id"].(float64))
		assertSuccessStatus(t, "ai/jobs/{id}", doJSONReq(t, mainRouter, http.MethodGet, fmt.Sprintf("/api/manage/requests/ai/jobs/%d", jobID), nil, adm))
		assertSuccessStatus(t, "ai/ticket-state", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests/ai/ticket-state?tmdb_id=603&season=0", nil, adm))
		assertSuccessStatus(t, "ai/tmdb-lookup", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests/ai/tmdb-lookup?q=Matrix", nil, adm))
		assertSuccessStatus(t, "ai/analyze", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/ai/analyze", map[string]any{"tmdb_id": 603, "title": "The Matrix"}, adm))
		assertSuccessStatus(t, "ai/fix/apply", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/ai/fix/apply", map[string]any{"tmdb_id": 603, "status": 2}, adm))
		assertSuccessStatus(t, "ai/hdhive-search", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/ai/hdhive-search", map[string]any{"tmdb_id": 603}, adm))
		assertSuccessStatus(t, "ai/one-click/preview", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/ai/one-click/preview", map[string]any{"tmdb_id": 603}, adm))
		assertSuccessStatus(t, "ai/transfer/preview", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/ai/transfer/preview", map[string]any{"tmdb_id": 603, "media_type": "movie"}, adm))

		// 15-19. Auto settings, status, enqueue-pending, jobs
		assertSuccessStatus(t, "auto/settings get", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests/auto/settings", nil, adm))
		assertSuccessStatus(t, "auto/settings post", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/auto/settings", map[string]any{"enabled": true, "interval_minutes": 15}, adm))
		assertSuccessStatus(t, "auto-status", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/auto-status", map[string]any{"enabled": true}, adm))
		assertSuccessStatus(t, "auto/enqueue-pending", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/auto/enqueue-pending", nil, adm))
		assertSuccessStatus(t, "auto/jobs", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests/auto/jobs", nil, adm))

		// 20-26. Batch, episodes, posters, quick-import-files, refresh-emby
		assertSuccessStatus(t, "batch approve", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/batch", map[string]any{
			"items": []map[string]any{{"tmdb_id": 603, "season": 0}}, "action": "approve",
		}, adm))
		assertSuccessStatus(t, "search_episodes", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/search_episodes", map[string]any{"tmdb_id": 1399, "season": 1}, adm))
		assertSuccessStatus(t, "download_episodes", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/download_episodes", map[string]any{"tmdb_id": 1399, "season": 1, "episodes": []int{1, 2}}, adm))
		posterRec := doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests/poster/movie/603", nil, adm)
		if posterRec.Code != http.StatusOK || !strings.Contains(posterRec.Header().Get("Content-Type"), "image/svg+xml") {
			t.Fatalf("poster endpoint failed: code=%d ct=%s", posterRec.Code, posterRec.Header().Get("Content-Type"))
		}
		postersM := assertSuccessStatus(t, "posters", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests/posters?tmdb_ids=603,1399", nil, adm))
		if postersM["data"].(map[string]any)["603"] != "/matrix.jpg" {
			t.Fatalf("expected /matrix.jpg in posters map: %+v", postersM)
		}
		assertSuccessStatus(t, "quick-import-files", doJSONReq(t, mainRouter, http.MethodGet, "/api/manage/requests/movie/603/quick-import-files", nil, adm))
		assertSuccessStatus(t, "refresh-emby", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/movie/603/refresh-emby", nil, adm))

		// Verify existing Stage 3 /api/manage/requests/{id}/status still works alongside {media_type}/{tmdb_id}/*
		assertSuccessStatus(t, "stage3 status update", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/requests/603:0/status", map[string]any{"status": 2}, adm))
	})

	// ============== 2. Admin Community & Messages (22 endpoints) ==============
	t.Run("AdminCommunityAndMessages22", func(t *testing.T) {
		// Announcements create -> GET/view (Portal) -> PUT/DELETE (Admin)
		annCreate := assertSuccessStatus(t, "ann create", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/announcements", map[string]any{
			"title": "Notice V1", "content": "Body V1", "priority": 5,
		}, adm))
		annID := int64(annCreate["item"].(map[string]any)["id"].(float64))

		assertSuccessStatus(t, "portal ann get", doJSONReq(t, mainRouter, http.MethodGet, fmt.Sprintf("/api/announcements/%d", annID), nil, nil))
		vRec := assertSuccessStatus(t, "portal ann view", doJSONReq(t, mainRouter, http.MethodPost, fmt.Sprintf("/api/announcements/%d/view", annID), nil, nil))
		if int(vRec["view_count"].(float64)) != 1 {
			t.Fatalf("expected view_count=1, got %+v", vRec)
		}
		assertSuccessStatus(t, "admin ann put", doJSONReq(t, mainRouter, http.MethodPut, fmt.Sprintf("/api/announcements/%d", annID), map[string]any{
			"title": "Notice V2", "is_active": true,
		}, adm))

		// User reads announcement -> is_new flips true -> false
		ua1 := assertSuccessStatus(t, "user ann before read", doJSONReq(t, mainRouter, http.MethodGet, "/api/user/announcements", nil, u1))
		if ua1["data"].([]any)[0].(map[string]any)["is_new"] != true {
			t.Fatalf("expected is_new=true before read")
		}
		assertSuccessStatus(t, "user ann read", doJSONReq(t, mainRouter, http.MethodPost, fmt.Sprintf("/api/user/announcements/%d/read", annID), nil, u1))
		ua2 := assertSuccessStatus(t, "user ann after read", doJSONReq(t, mainRouter, http.MethodGet, "/api/user/announcements", nil, u1))
		if ua2["data"].([]any)[0].(map[string]any)["is_new"] != false {
			t.Fatalf("expected is_new=false after read")
		}

		assertSuccessStatus(t, "admin ann delete", doJSONReq(t, mainRouter, http.MethodDelete, fmt.Sprintf("/api/announcements/%d", annID), nil, adm))

		// Feedback action & batch
		fb1 := assertSuccessStatus(t, "fb submit 1", doJSONReq(t, mainRouter, http.MethodPost, "/api/requests/feedback/submit", map[string]any{
			"item_name": "The Matrix", "issue_type": "audio", "description": "no audio",
		}, u1))
		fbID1 := int64(fb1["item"].(map[string]any)["id"].(float64))
		fb2 := assertSuccessStatus(t, "fb submit 2", doJSONReq(t, mainRouter, http.MethodPost, "/api/requests/feedback/submit", map[string]any{
			"item_name": "GoT", "issue_type": "subtitle", "description": "sync off",
		}, u2))
		fbID2 := int64(fb2["item"].(map[string]any)["id"].(float64))

		// Cross-user isolation on /api/requests/feedback/my
		myFb := assertSuccessStatus(t, "u1 feedback/my", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/feedback/my", nil, u1))
		if len(myFb["data"].([]any)) != 1 {
			t.Fatalf("expected u1 to see only 1 own feedback, got %+v", myFb)
		}

		assertSuccessStatus(t, "feedback/action", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/feedback/action", map[string]any{"id": fbID1, "action": "resolve"}, adm))
		assertSuccessStatus(t, "feedback/batch", doJSONReq(t, mainRouter, http.MethodPost, "/api/manage/feedback/batch", map[string]any{"items": []int64{fbID2}, "action": "ignore"}, adm))

		// Messages bot_config, conversations, send, broadcast, unread, updates, mutes, notify_block
		assertSuccessStatus(t, "messages/bot_config get", doJSONReq(t, mainRouter, http.MethodGet, "/api/messages/bot_config", nil, adm))
		assertSuccessStatus(t, "messages/bot_config post", doJSONReq(t, mainRouter, http.MethodPost, "/api/messages/bot_config", map[string]any{"enabled": true, "reply_via_bot": true}, adm))

		assertSuccessStatus(t, "user/messages/send", doJSONReq(t, mainRouter, http.MethodPost, "/api/user/messages/send", map[string]any{"content": "Hello Admin!"}, u1))
		unreadM := assertSuccessStatus(t, "messages/unread", doJSONReq(t, mainRouter, http.MethodGet, "/api/messages/unread", nil, adm))
		if int(unreadM["unread_count"].(float64)) < 1 {
			t.Fatalf("expected unread_count >= 1, got %+v", unreadM)
		}
		assertSuccessStatus(t, "messages/conversations", doJSONReq(t, mainRouter, http.MethodGet, "/api/messages/conversations", nil, adm))
		assertSuccessStatus(t, "messages/conversation/{uid}", doJSONReq(t, mainRouter, http.MethodGet, "/api/messages/conversation/user-1", nil, adm))
		assertSuccessStatus(t, "messages/send", doJSONReq(t, mainRouter, http.MethodPost, "/api/messages/send", map[string]any{"user_id": "user-1", "content": "Hello Alice!"}, adm))
		assertSuccessStatus(t, "messages/conversation/{uid}/updates", doJSONReq(t, mainRouter, http.MethodGet, "/api/messages/conversation/user-1/updates?after_id=0", nil, adm))
		assertSuccessStatus(t, "messages/broadcast", doJSONReq(t, mainRouter, http.MethodPost, "/api/messages/broadcast", map[string]any{"user_ids": []string{"user-1", "user-2"}, "content": "System update"}, adm))
		assertSuccessStatus(t, "user/messages", doJSONReq(t, mainRouter, http.MethodGet, "/api/user/messages", nil, u1))

		// Mutes block user sending
		assertSuccessStatus(t, "messages/mute", doJSONReq(t, mainRouter, http.MethodPost, "/api/messages/mute", map[string]any{"user_id": "user-1", "duration": 60, "reason": "spam"}, adm))
		chk := assertSuccessStatus(t, "messages/mute/check", doJSONReq(t, mainRouter, http.MethodGet, "/api/messages/mute/check/user-1", nil, adm))
		if chk["is_muted"] != true {
			t.Fatalf("expected is_muted=true: %+v", chk)
		}
		uMute := assertSuccessStatus(t, "user/mute_status", doJSONReq(t, mainRouter, http.MethodGet, "/api/user/mute_status", nil, u1))
		if uMute["is_muted"] != true {
			t.Fatalf("expected user mute_status is_muted=true")
		}
		mutedSend := doJSONReq(t, mainRouter, http.MethodPost, "/api/user/messages/send", map[string]any{"content": "should fail"}, u1)
		if mutedSend.Code != http.StatusForbidden {
			t.Fatalf("expected 403 when muted user sends message, got %d: %s", mutedSend.Code, mutedSend.Body.String())
		}
		assertSuccessStatus(t, "messages/mutes", doJSONReq(t, mainRouter, http.MethodGet, "/api/messages/mutes", nil, adm))
		assertSuccessStatus(t, "messages/mute delete", doJSONReq(t, mainRouter, http.MethodDelete, "/api/messages/mute/user-1", nil, adm))
		assertSuccessStatus(t, "messages/mute/batch", doJSONReq(t, mainRouter, http.MethodPost, "/api/messages/mute/batch", map[string]any{"user_ids": []string{"user-1", "user-2"}, "reason": "batch"}, adm))
		assertSuccessStatus(t, "messages/unmute", doJSONReq(t, mainRouter, http.MethodPost, "/api/messages/unmute", map[string]any{"user_ids": []string{"user-1", "user-2"}}, adm))

		// Notify block
		assertSuccessStatus(t, "notify_block add", doJSONReq(t, mainRouter, http.MethodPost, "/api/messages/notify_block/user-1", nil, adm))
		assertSuccessStatus(t, "notify_block list", doJSONReq(t, mainRouter, http.MethodGet, "/api/messages/notify_block", nil, adm))
		assertSuccessStatus(t, "notify_block del", doJSONReq(t, mainRouter, http.MethodDelete, "/api/messages/notify_block/user-1", nil, adm))

		// Delete single conversation & all conversations
		assertSuccessStatus(t, "conversation del", doJSONReq(t, mainRouter, http.MethodDelete, "/api/messages/conversation/user-1", nil, adm))
		assertSuccessStatus(t, "conversations del all", doJSONReq(t, mainRouter, http.MethodDelete, "/api/messages/conversations/all", nil, adm))
	})

	// ============== 3. Admin Bot (28 endpoints) + Strict Secret Masking ==============
	t.Run("AdminBot28AndSecretMasking", func(t *testing.T) {
		// Library filter endpoints (6)
		assertSuccessStatus(t, "library-block-notify post", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/library-block-notify/libraries", map[string]any{"blocked_library_ids": []string{"anime"}}, adm))
		assertSuccessStatus(t, "library-block-notify get", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/library-block-notify/libraries", nil, adm))
		assertSuccessStatus(t, "library-notify post", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/library-notify/libraries", map[string]any{"mosaic_library_ids": []string{"anime"}}, adm))
		assertSuccessStatus(t, "library-notify get", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/library-notify/libraries", nil, adm))
		assertSuccessStatus(t, "playback-notify post", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/playback-notify/libraries", map[string]any{"excluded_library_ids": []string{"movies"}}, adm))
		assertSuccessStatus(t, "playback-notify get", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/playback-notify/libraries", nil, adm))

		// Lottery & scratch (6)
		assertSuccessStatus(t, "lottery_init_pool", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/lottery_init_pool", map[string]any{"init_pool": 500}, adm))
		pool := assertSuccessStatus(t, "lottery_pool", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/lottery_pool", nil, adm))
		if int(pool["data"].(map[string]any)["today_pool"].(float64)) != 500 {
			t.Fatalf("expected today_pool=500, got %+v", pool)
		}
		assertSuccessStatus(t, "lottery_fix_pool", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/lottery_fix_pool", nil, adm))
		assertSuccessStatus(t, "lottery_draw", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/lottery_draw", nil, adm))
		assertSuccessStatus(t, "lottery_reset", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/lottery_reset", nil, adm))
		assertSuccessStatus(t, "scratch_clear", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/scratch_clear", nil, adm))

		// Reg logs, quota, stats, reset, open_reg_notify (6)
		assertSuccessStatus(t, "reg_logs", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/reg_logs?days=30", nil, adm))
		assertSuccessStatus(t, "reg_quota_status", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/reg_quota_status", nil, adm))
		assertSuccessStatus(t, "reg_stats", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/reg_stats", nil, adm))
		assertSuccessStatus(t, "reg_batch_reset", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/reg_batch_reset", nil, adm))
		assertSuccessStatus(t, "open_reg_notify", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/open_reg_notify", map[string]any{"is_open": true}, adm))
		assertSuccessStatus(t, "reg_logs/clear", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/reg_logs/clear", nil, adm))

		// Bot settings secret masking invariant!
		rawToken := "123456:ABC-SUPER-SECRET-BOT-TOKEN"
		rawWeComSecret := "WECOM-SUPER-SECRET-VALUE"
		saveRec := doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/settings", map[string]any{
			"tg_bot_token":     rawToken,
			"tg_chat_id":       "-100123456",
			"wecom_corpid":     "ww123",
			"wecom_agentid":    "1",
			"wecom_corpsecret": rawWeComSecret,
			"enable_bot":       true,
		}, adm)
		assertSuccessStatus(t, "bot/settings save", saveRec)
		if strings.Contains(saveRec.Body.String(), rawToken) || strings.Contains(saveRec.Body.String(), rawWeComSecret) {
			t.Fatalf("SECURITY VIOLATION: POST /api/bot/settings leaked raw secret: %s", saveRec.Body.String())
		}

		getRec := doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/settings", nil, adm)
		getM := assertSuccessStatus(t, "bot/settings get", getRec)
		if strings.Contains(getRec.Body.String(), rawToken) || strings.Contains(getRec.Body.String(), rawWeComSecret) {
			t.Fatalf("SECURITY VIOLATION: GET /api/bot/settings leaked raw secret: %s", getRec.Body.String())
		}
		d := getM["data"].(map[string]any)
		if d["tg_bot_token"] != "****" || d["has_tg_bot_token"] != true || d["wecom_corpsecret"] != "****" || d["has_wecom_corpsecret"] != true {
			t.Fatalf("expected masked tokens and has_* flags, got: %+v", d)
		}

		// Sending masked placeholder on POST must preserve existing secret!
		assertSuccessStatus(t, "bot/settings preserve secret", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/settings", map[string]any{
			"tg_bot_token": "****",
			"enable_bot":   false,
		}, adm))
		getRec2 := assertSuccessStatus(t, "bot/settings get after masked save", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/settings", nil, adm))
		if getRec2["data"].(map[string]any)["has_tg_bot_token"] != true {
			t.Fatalf("masked placeholder wiped stored secret!")
		}

		// Callback secrets must be masked on write and read, including after a blank save.
		callbackToken := "synthetic-wecom-callback-token"
		callbackKey := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0x23}, 32))
		for _, payload := range []map[string]any{
			{"wecom_callback_enabled": true, "wecom_callback_token": callbackToken, "wecom_callback_aes_key": callbackKey, "wecom_admin_users": "alice,bob"},
			{"wecom_callback_enabled": true, "wecom_callback_token": "", "wecom_callback_aes_key": ""},
		} {
			rec := doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/settings", payload, adm)
			data := assertSuccessStatus(t, "save callback settings", rec)["data"].(map[string]any)
			if data["wecom_callback_token"] != "****" || data["wecom_callback_aes_key"] != "****" ||
				strings.Contains(rec.Body.String(), callbackKey) || strings.Contains(rec.Body.String(), callbackToken) {
				t.Fatal("callback settings response leaked or cleared credentials")
			}
		}
		callback, err := svc.WeComCallbackConfig(context.Background())
		if err != nil || !callback.Enabled || callback.Token != callbackToken || callback.AESKey != callbackKey || callback.AdminUsers != "alice,bob" {
			t.Fatal("runtime callback settings were not preserved")
		}

		// Bindings (must never leak init_password), sync, tests, blacklist
		_, _ = mgr.MediaHub.Writer.Exec(`INSERT INTO tg_user_bindings (tg_user_id, emby_user_id, emby_username, tg_username, init_password) VALUES ('tg-1', 'user-1', 'alice', 'alice_tg', 'TOP_SECRET_INIT_PW')`)
		bindRec := doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/tg_bindings", nil, adm)
		assertSuccessStatus(t, "tg_bindings", bindRec)
		if strings.Contains(bindRec.Body.String(), "TOP_SECRET_INIT_PW") {
			t.Fatalf("SECURITY VIOLATION: tg_bindings leaked init_password!")
		}
		assertSuccessStatus(t, "sync_tg_usernames", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/sync_tg_usernames", nil, adm))
		assertSuccessStatus(t, "bot/test", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/test", nil, adm))
		assertSuccessStatus(t, "bot/test_channel", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/test_channel", map[string]any{"channel": "tg_bot"}, adm))
		assertSuccessStatus(t, "bot/test_wecom", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/test_wecom", nil, adm))
		assertSuccessStatus(t, "user_blacklist/add", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/user_blacklist/add", map[string]any{"tg_user_id": "tg-bad", "reason": "abuse"}, adm))
		assertSuccessStatus(t, "user_blacklist get", doJSONReq(t, mainRouter, http.MethodGet, "/api/bot/user_blacklist", nil, adm))
		assertSuccessStatus(t, "user_blacklist/remove", doJSONReq(t, mainRouter, http.MethodPost, "/api/bot/user_blacklist/remove", map[string]any{"tg_user_id": "tg-bad"}, adm))
	})

	// ============== 4. Admin Points (9 endpoints) + Concurrent Atomic Checkin ==============
	t.Run("AdminPoints9AndAtomicCheckin", func(t *testing.T) {
		assertSuccessStatus(t, "points/config get", doJSONReq(t, mainRouter, http.MethodGet, "/api/points/config", nil, adm))
		assertSuccessStatus(t, "points/config save", doJSONReq(t, mainRouter, http.MethodPost, "/api/points/config", map[string]any{
			"configs": map[string]any{"enable_req_cost": "1", "req_cost": "30"},
		}, adm))
		assertSuccessStatus(t, "points/config/simulate", doJSONReq(t, mainRouter, http.MethodPost, "/api/points/config/simulate", map[string]any{"users": 100, "days": 30}, adm))

		// Atomic concurrent user checkin via /api/user/points/checkin (10 goroutines -> exactly 1 succeeds!)
		var okCheckins atomic.Int32
		var conflictCheckins atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := doJSONReq(t, mainRouter, http.MethodPost, "/api/user/points/checkin", nil, u1)
				if rec.Code == http.StatusOK {
					okCheckins.Add(1)
				} else if rec.Code == http.StatusConflict {
					conflictCheckins.Add(1)
				}
			}()
		}
		wg.Wait()
		if okCheckins.Load() != 1 || conflictCheckins.Load() != 9 {
			t.Fatalf("atomic checkin violated: ok=%d conflict=%d", okCheckins.Load(), conflictCheckins.Load())
		}

		// User points info reflects updated balance & config
		pInfo := assertSuccessStatus(t, "user/points/info", doJSONReq(t, mainRouter, http.MethodGet, "/api/user/points/info", nil, u1))
		if pInfo["data"].(map[string]any)["checked_in_today"] != true {
			t.Fatalf("expected checked_in_today=true: %+v", pInfo)
		}

		// Admin batch_update (grant + prevent negative balance)
		assertSuccessStatus(t, "points/batch_update grant", doJSONReq(t, mainRouter, http.MethodPost, "/api/points/batch_update", map[string]any{
			"user_ids": []string{"user-1", "user-2"}, "amount": 50, "reason": "bonus",
		}, adm))
		deductRes := assertSuccessStatus(t, "points/batch_update over-deduct", doJSONReq(t, mainRouter, http.MethodPost, "/api/points/batch_update", map[string]any{
			"user_ids": []string{"user-2"}, "amount": -9999, "reason": "should fail gracefully",
		}, adm))
		if int(deductRes["failed"].(float64)) != 1 {
			t.Fatalf("expected over-deduct to fail for insufficient balance: %+v", deductRes)
		}

		assertSuccessStatus(t, "points overview", doJSONReq(t, mainRouter, http.MethodGet, "/api/points", nil, adm))
		assertSuccessStatus(t, "points/analytics", doJSONReq(t, mainRouter, http.MethodGet, "/api/points/analytics", nil, adm))
		assertSuccessStatus(t, "points/users", doJSONReq(t, mainRouter, http.MethodGet, "/api/points/users?page=1&page_size=20", nil, adm))
		assertSuccessStatus(t, "points/logs", doJSONReq(t, mainRouter, http.MethodGet, "/api/points/logs?page=1&page_size=20", nil, adm))
		assertSuccessStatus(t, "points/pk/clear", doJSONReq(t, mainRouter, http.MethodPost, "/api/points/pk/clear", nil, adm))
	})

	// ============== 5 & 6. Remaining Portal Requests, Series & Profile Endpoints ==============
	t.Run("PortalRequestsSeriesAndProfile", func(t *testing.T) {
		assertSuccessStatus(t, "check/movie", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/check/movie/603", nil, nil))
		coverRec := doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/code-search/cover?code=ABP-123", nil, nil)
		if coverRec.Code != http.StatusOK || !strings.Contains(coverRec.Header().Get("Content-Type"), "image/svg+xml") {
			t.Fatalf("code-search/cover failed: code=%d", coverRec.Code)
		}
		assertSuccessStatus(t, "hub_data", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/hub_data", nil, nil))
		assertSuccessStatus(t, "item_info", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/item_info?item_id=603", nil, nil))
		assertSuccessStatus(t, "requests/my", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/my", nil, u1))
		assertSuccessStatus(t, "safe_latest", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/safe_latest?limit=10", nil, nil))
		assertSuccessStatus(t, "safe_top", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/safe_top?category=Movie", nil, nil))
		assertSuccessStatus(t, "trending", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/trending", nil, nil))
		assertSuccessStatus(t, "requests/tv", doJSONReq(t, mainRouter, http.MethodGet, "/api/requests/tv/1399", nil, nil))
		// quick-transfer now requires a valid official 115 share link and records
		// a durable quick_import_requested submission event (round-3 port).
		assertSuccessStatus(t, "quick-transfer", doJSONReq(t, mainRouter, http.MethodPost, "/api/requests/quick-transfer", map[string]any{
			"tmdb_id": 603, "media_type": "movie", "title": "The Matrix",
			"share_url": "https://115.com/s/abc123XYZ",
		}, u1))
		badShareRec := doJSONReq(t, mainRouter, http.MethodPost, "/api/requests/quick-transfer", map[string]any{
			"tmdb_id": 603, "media_type": "movie", "title": "The Matrix",
			"share_url": "https://example.com/s/whatever",
		}, u1)
		if badShareRec.Code != http.StatusBadRequest {
			t.Fatalf("quick-transfer with foreign share: expected 400, got %d: %s", badShareRec.Code, badShareRec.Body.String())
		}

		assertSuccessStatus(t, "user/my_series", doJSONReq(t, mainRouter, http.MethodGet, "/api/user/my_series", nil, u1))
		assertSuccessStatus(t, "user/my_series/refresh", doJSONReq(t, mainRouter, http.MethodPost, "/api/user/my_series/refresh", nil, u1))
		assertSuccessStatus(t, "user/request_update", doJSONReq(t, mainRouter, http.MethodPost, "/api/user/request_update", map[string]any{"tmdb_id": 1399, "season": 2, "episodes": "1-5", "series_name": "GoT"}, u1))
		assertSuccessStatus(t, "user/request_update_batch", doJSONReq(t, mainRouter, http.MethodPost, "/api/user/request_update_batch", map[string]any{
			"tmdb_id": 1399, "series_name": "GoT",
			"requests": []map[string]any{{"season": 3, "episodes": "1-3"}, {"season": 4, "episodes": "1-2"}},
		}, u1))

		// User avatar upload + image retrieval
		pngTiny := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00}
		assertSuccessStatus(t, "user/avatar", doJSONReq(t, mainRouter, http.MethodPost, "/api/user/avatar", map[string]any{
			"avatar":       base64.StdEncoding.EncodeToString(pngTiny),
			"content_type": "image/png",
		}, u1))
		imgRec := doJSONReq(t, mainRouter, http.MethodGet, "/api/user/image/user-1", nil, nil)
		if imgRec.Code != http.StatusOK || !bytes.Equal(imgRec.Body.Bytes(), pngTiny) {
			t.Fatalf("user/image did not serve uploaded avatar: code=%d len=%d", imgRec.Code, imgRec.Body.Len())
		}

		// Libraries & hidden_libraries
		assertSuccessStatus(t, "user/hidden_libraries", doJSONReq(t, mainRouter, http.MethodPost, "/api/user/hidden_libraries", map[string]any{"hidden_libraries": []string{"anime"}}, u1))
		libsRes := assertSuccessStatus(t, "user/libraries", doJSONReq(t, mainRouter, http.MethodGet, "/api/user/libraries", nil, u1))
		foundHidden := false
		for _, raw := range libsRes["data"].([]any) {
			m := raw.(map[string]any)
			if m["id"] == "anime" && m["hidden"] == true {
				foundHidden = true
			}
		}
		if !foundHidden {
			t.Fatalf("expected anime library hidden=true: %+v", libsRes)
		}

		// Password update (never leaks hash; enforces old_password verification)
		pwRec := doJSONReq(t, mainRouter, http.MethodPost, "/api/user/password", map[string]any{"old_password": "", "new_password": "newSecretPassword1"}, u1)
		assertSuccessStatus(t, "user/password first set", pwRec)
		if strings.Contains(pwRec.Body.String(), "sha256$") || strings.Contains(pwRec.Body.String(), "newSecretPassword1") {
			t.Fatalf("SECURITY VIOLATION: password endpoint leaked password/hash: %s", pwRec.Body.String())
		}
		badOld := doJSONReq(t, mainRouter, http.MethodPost, "/api/user/password", map[string]any{"old_password": "wrong", "new_password": "anotherPassword2"}, u1)
		if badOld.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 on wrong old_password, got %d", badOld.Code)
		}
		assertSuccessStatus(t, "user/password second change", doJSONReq(t, mainRouter, http.MethodPost, "/api/user/password", map[string]any{"old_password": "newSecretPassword1", "new_password": "anotherPassword2"}, u1))

		// Atomic invite code redemption via /api/user/renew, /api/register, /api/requests/register
		_, err := mgr.MediaHub.Writer.Exec(`INSERT INTO invitations (code, days, used_count, max_uses, type) VALUES ('RENEW-30', 30, 0, 1, 'renew'), ('REG-CODE-1', 60, 0, 1, 'register'), ('REG-CODE-2', 15, 0, 1, 'register')`)
		if err != nil {
			t.Fatalf("seed invitations: %v", err)
		}
		assertSuccessStatus(t, "user/renew", doJSONReq(t, mainRouter, http.MethodPost, "/api/user/renew", map[string]any{"code": "RENEW-30"}, u1))
		reuseRenew := doJSONReq(t, mainRouter, http.MethodPost, "/api/user/renew", map[string]any{"code": "RENEW-30"}, u1)
		if reuseRenew.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 when reusing exhausted renew code, got %d: %s", reuseRenew.Code, reuseRenew.Body.String())
		}

		regRec := doJSONReq(t, mainRouter, http.MethodPost, "/api/register", map[string]any{"code": "REG-CODE-1", "username": "newuser1", "password": "strongPassword1"}, nil)
		assertSuccessStatus(t, "POST /api/register", regRec)
		if strings.Contains(regRec.Body.String(), "strongPassword1") || strings.Contains(regRec.Body.String(), "sha256$") {
			t.Fatalf("SECURITY VIOLATION: /api/register leaked password/hash")
		}
		assertSuccessStatus(t, "POST /api/requests/register", doJSONReq(t, mainRouter, http.MethodPost, "/api/requests/register", map[string]any{"code": "REG-CODE-2", "username": "newuser2", "password": "strongPassword2"}, nil))

		// Ping
		assertSuccessStatus(t, "POST /api/ping", doJSONReq(t, mainRouter, http.MethodPost, "/api/ping", nil, nil))
	})
}

func TestEnabledWeComCallbackSettingsValidation(t *testing.T) {
	svc := community.NewService()
	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	admin := &auth.Principal{UserID: "admin", Role: "admin"}
	key := base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{0x41}, 32))
	const token, secret = "fixture-callback-token", "fixture-app-secret"
	complete := map[string]any{
		"wecom_callback_enabled": true,
		"wecom_corpid":           "fixture-corp", "wecom_agentid": "42", "wecom_corpsecret": secret,
		"wecom_callback_token": token, "wecom_callback_aes_key": key, "wecom_admin_users": "user.one, user-two",
	}
	save := func(payload map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return doJSONReq(t, router, http.MethodPost, "/api/bot/settings", payload, admin)
	}
	reject := func(payload map[string]any, field string) {
		t.Helper()
		rec := save(payload)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), field) {
			t.Fatalf("expected HTTP 400 naming %s, got %d %s", field, rec.Code, rec.Body.String())
		}
	}
	for _, field := range []string{"wecom_agentid", "wecom_corpsecret", "wecom_corpid", "wecom_callback_token", "wecom_callback_aes_key", "wecom_admin_users"} {
		payload := maps.Clone(complete)
		delete(payload, field)
		reject(payload, field)
	}
	if cfg, err := svc.WeComCallbackConfig(context.Background()); err != nil || cfg.Enabled {
		t.Fatalf("an incomplete configuration was persisted: %v", err)
	}
	rec := save(complete)
	assertSuccessStatus(t, "save complete WeCom callback settings", rec)
	for _, value := range []string{token, key, secret} {
		if strings.Contains(rec.Body.String(), value) {
			t.Fatal("settings response leaked a credential")
		}
	}
	for _, field := range []string{"wecom_agentid", "wecom_corpid", "wecom_admin_users"} {
		reject(map[string]any{field: ""}, field)
	}
	reject(map[string]any{"wecom_agentid": "not-a-number"}, "wecom_agentid")
	reject(map[string]any{"wecom_callback_aes_key": strings.Repeat("!", 43)}, "wecom_callback_aes_key")
	reject(map[string]any{"wecom_admin_users": "user.one,@all"}, "wecom_admin_users")
	assertSuccessStatus(t, "preserve blank secrets in a partial update", save(map[string]any{
		"wecom_corpsecret": "", "wecom_callback_token": "", "wecom_callback_aes_key": "",
	}))
	cfg, err := svc.WeComCallbackConfig(context.Background())
	if err != nil || !cfg.Enabled || cfg.App.CorpID != "fixture-corp" || cfg.App.AgentID != "42" ||
		cfg.App.Secret != secret || cfg.Token != token || cfg.AESKey != key || cfg.AdminUsers != "user.one, user-two" {
		t.Fatalf("effective configuration changed after rejected or placeholder updates: %v", err)
	}
}

func TestPrivateModeBlocksPortalUserPointsEndpoints(t *testing.T) {
	mgr := openTestDB(t)
	svcPriv := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithPrivateMode(true),
	)
	portal := chi.NewRouter()
	svcPriv.MountPortalRoutes(portal)
	u := &auth.Principal{UserID: "u-priv", Username: "priv", Role: "user"}

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/user/points/info"},
		{http.MethodPost, "/api/user/points/checkin"},
	} {
		rec := doJSONReq(t, portal, tc.method, tc.path, nil, u)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("PrivateMode=true %s %s returned %d, want 404", tc.method, tc.path, rec.Code)
		}
	}
}

func TestBotSettingsConfigHydrationMaskingEmbyLibrariesAndTelegramTest(t *testing.T) {
	mgr := openTestDB(t)
	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "config.json")

	rawTGBotToken := "111222:TG-BOT-SECRET-TOKEN"
	rawUserBotToken := "333444:TG-USER-BOT-SECRET-TOKEN"
	rawEmbyKey := "SUPER-SECRET-EMBY-API-KEY"
	rawWebhookTok := "wh-tok-visible-123"
	rawNotifyChannels := `[{"chat_id":"-1002083717355","name":"影院频道","enabled":true,"notify_types":["movie","episode"]}]`
	rawNotifyGroups := `[{"chat_id":"-10099887766","name":"交流群","enabled":true}]`

	cfgDoc := map[string]any{
		"emby_api_key":                         rawEmbyKey,
		"enable_bot":                           true,
		"enable_notify":                        true,
		"enable_library_notify":                true,
		"tg_bot_token":                         rawTGBotToken,
		"tg_chat_id":                           "10001, 10002",
		"tg_user_bot_token":                    rawUserBotToken,
		"webhook_token":                        rawWebhookTok,
		"library_notify_channels":              `["tg_channel","tg_group"]`,
		"notify_channels":                      rawNotifyChannels,
		"notify_groups":                        rawNotifyGroups,
		"user_bot_portal_url":                  "https://portal.example.net",
		"user_bot_reg_days":                    45,
		"library_notify_blocked_library_ids":   []string{"218692", "999001"},
		"library_notify_mosaic_library_ids":    []string{"420047"},
		"playback_notify_excluded_library_ids": []string{"555001"},
	}
	cfgBytes, err := json.Marshal(cfgDoc)
	if err != nil {
		t.Fatalf("marshal config.json: %v", err)
	}
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	type tgCall struct {
		token  string
		chatID string
		text   string
	}
	var tgMu sync.Mutex
	var tgCalls []tgCall
	var tgSendErr error

	type reloadSnap struct {
		settings    map[string]any
		blockedIDs  []string
		mosaicIDs   []string
		excludedIDs []string
	}
	var reloadMu sync.Mutex
	var reloads []reloadSnap

	embyLibs := []map[string]any{
		{"id": "218692", "name": "小姐姐", "type": "movies"},
		{"id": "420047", "name": "里番", "type": "tvshows"},
		{"id": "555001", "name": "华语电影", "type": "movies"},
	}
	var embyErr error

	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithConfigFile(cfgPath),
		community.WithEmbyLibraries(func(_ context.Context) ([]map[string]any, error) {
			if embyErr != nil {
				return nil, embyErr
			}
			return embyLibs, nil
		}),
		community.WithTelegramSender(func(_ context.Context, botToken, chatID, text string) error {
			tgMu.Lock()
			defer tgMu.Unlock()
			tgCalls = append(tgCalls, tgCall{token: botToken, chatID: chatID, text: text})
			return tgSendErr
		}),
		community.WithNotifyReloader(func(_ context.Context, settings map[string]any, blockedIDs, mosaicIDs, playbackExcludedIDs []string) {
			reloadMu.Lock()
			defer reloadMu.Unlock()
			cp := make(map[string]any, len(settings))
			for k, v := range settings {
				cp[k] = v
			}
			reloads = append(reloads, reloadSnap{
				settings:    cp,
				blockedIDs:  append([]string(nil), blockedIDs...),
				mosaicIDs:   append([]string(nil), mosaicIDs...),
				excludedIDs: append([]string(nil), playbackExcludedIDs...),
			})
		}),
		community.WithDryRun(false),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	router := chi.NewRouter()
	svc.MountAdminRoutes(router)
	adm := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	// 1. GET /api/bot/settings hydrates config.json, masks tg_bot_token & webhook_token, never leaks unrelated secrets.
	getRec := doJSONReq(t, router, http.MethodGet, "/api/bot/settings", nil, adm)
	getM := assertSuccessStatus(t, "bot/settings hydrated", getRec)
	rawBody := getRec.Body.String()
	for _, secret := range []string{rawTGBotToken, rawUserBotToken, rawEmbyKey, rawWebhookTok} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("SECURITY VIOLATION: /api/bot/settings leaked secret %q", secret)
		}
	}
	d := getM["data"].(map[string]any)
	if d["enable_bot"] != true || d["enable_notify"] != true || d["enable_library_notify"] != true {
		t.Fatalf("expected toggles hydrated true, got: %+v", d)
	}
	if d["tg_bot_token"] != "****" || d["has_tg_bot_token"] != true {
		t.Fatalf("expected tg_bot_token masked, got %v / %v", d["tg_bot_token"], d["has_tg_bot_token"])
	}
	// Unified single bot: retired per-role token keys must not be exposed or resurrected.
	if _, exists := d["tg_user_bot_token"]; exists {
		t.Fatalf("retired tg_user_bot_token should not be exposed: %v", d["tg_user_bot_token"])
	}
	if _, exists := d["user_bot_token"]; exists {
		t.Fatalf("retired user_bot_token should not be exposed: %v", d["user_bot_token"])
	}
	if d["webhook_token"] != "****" || d["has_webhook_token"] != true {
		t.Fatalf("expected webhook_token masked, got %v / %v", d["webhook_token"], d["has_webhook_token"])
	}
	if d["notify_channels"] != rawNotifyChannels || d["notify_groups"] != rawNotifyGroups {
		t.Fatalf("expected notify_channels/notify_groups preserved as JSON strings, got ch=%v grp=%v", d["notify_channels"], d["notify_groups"])
	}
	if d["user_bot_portal_url"] != "https://portal.example.net" || int(d["user_bot_reg_days"].(float64)) != 45 {
		t.Fatalf("expected user_bot_* hydrated, got portal=%v days=%v", d["user_bot_portal_url"], d["user_bot_reg_days"])
	}

	// 2. GET library filter endpoints return real Emby libraries and hydrate IDs from config.json.
	blkGet := assertSuccessStatus(t, "block-notify get", doJSONReq(t, router, http.MethodGet, "/api/bot/library-block-notify/libraries", nil, adm))
	blkData := blkGet["data"].(map[string]any)
	blkLibs := blkData["libraries"].([]any)
	if len(blkLibs) != 3 || blkLibs[0].(map[string]any)["id"] != "218692" {
		t.Fatalf("expected live Emby libraries, got %+v", blkLibs)
	}
	if len(blkData["blocked_library_ids"].([]any)) != 2 {
		t.Fatalf("expected 2 hydrated blocked_library_ids, got %+v", blkData["blocked_library_ids"])
	}

	mosGet := assertSuccessStatus(t, "library-notify get", doJSONReq(t, router, http.MethodGet, "/api/bot/library-notify/libraries", nil, adm))
	mosData := mosGet["data"].(map[string]any)
	if len(mosData["mosaic_library_ids"].([]any)) != 1 || mosData["mosaic_library_ids"].([]any)[0] != "420047" {
		t.Fatalf("expected hydrated mosaic_library_ids=[420047], got %+v", mosData["mosaic_library_ids"])
	}

	pbGet := assertSuccessStatus(t, "playback-notify get", doJSONReq(t, router, http.MethodGet, "/api/bot/playback-notify/libraries", nil, adm))
	pbData := pbGet["data"].(map[string]any)
	if len(pbData["excluded_library_ids"].([]any)) != 1 || pbData["excluded_library_ids"].([]any)[0] != "555001" {
		t.Fatalf("expected hydrated playback excluded_library_ids=[555001], got %+v", pbData["excluded_library_ids"])
	}

	// Fallback to defaultLibrariesList when Emby provider errors.
	embyErr = errors.New("emby unreachable")
	fbGet := assertSuccessStatus(t, "fallback libraries", doJSONReq(t, router, http.MethodGet, "/api/bot/library-notify/libraries", nil, adm))
	fbLibs := fbGet["data"].(map[string]any)["libraries"].([]any)
	if len(fbLibs) == 0 || fbLibs[0].(map[string]any)["id"] != "movies" {
		t.Fatalf("expected fallback default libraries, got %+v", fbLibs)
	}
	embyErr = nil

	// 3. POST /api/bot/settings preserves masked tg_user_bot_token & blank tg_bot_token, persists UI override, and triggers notifyReloader.
	saveRec := doJSONReq(t, router, http.MethodPost, "/api/bot/settings", map[string]any{
		"tg_bot_token":        "",
		"tg_user_bot_token":   "****",
		"enable_notify":       false,
		"user_bot_portal_url": "https://portal.example.com",
	}, adm)
	assertSuccessStatus(t, "bot/settings save override", saveRec)
	if strings.Contains(saveRec.Body.String(), rawTGBotToken) || strings.Contains(saveRec.Body.String(), rawUserBotToken) {
		t.Fatalf("POST /api/bot/settings leaked raw secret")
	}

	getAfter := assertSuccessStatus(t, "bot/settings get after override", doJSONReq(t, router, http.MethodGet, "/api/bot/settings", nil, adm))
	dAfter := getAfter["data"].(map[string]any)
	if dAfter["enable_notify"] != false || dAfter["user_bot_portal_url"] != "https://portal.example.com" {
		t.Fatalf("UI overrides did not persist: %+v", dAfter)
	}
	if dAfter["has_tg_bot_token"] != true {
		t.Fatalf("unified bot token was wiped on masked/blank save: %+v", dAfter)
	}
	if _, exists := dAfter["tg_user_bot_token"]; exists {
		t.Fatalf("retired tg_user_bot_token resurrected on save: %+v", dAfter)
	}

	reloadMu.Lock()
	if len(reloads) != 1 {
		reloadMu.Unlock()
		t.Fatalf("expected 1 reload callback after settings save, got %d", len(reloads))
	}
	if reloads[0].settings["tg_bot_token"] != rawTGBotToken {
		reloadMu.Unlock()
		t.Fatalf("reloader did not receive preserved unified bot token: %+v", reloads[0].settings)
	}
	if _, exists := reloads[0].settings["tg_user_bot_token"]; exists {
		reloadMu.Unlock()
		t.Fatalf("reloader received retired tg_user_bot_token: %+v", reloads[0].settings)
	}
	if len(reloads[0].blockedIDs) != 2 || len(reloads[0].mosaicIDs) != 1 || len(reloads[0].excludedIDs) != 1 {
		reloadMu.Unlock()
		t.Fatalf("reloader did not receive hydrated library IDs: %+v", reloads[0])
	}
	reloadMu.Unlock()

	// 4. POST library filter saves (including clearing to empty []) override config.json and trigger notifyReloader.
	assertSuccessStatus(t, "block-notify clear", doJSONReq(t, router, http.MethodPost, "/api/bot/library-block-notify/libraries", map[string]any{"blocked_library_ids": []string{}}, adm))
	blkAfter := assertSuccessStatus(t, "block-notify get after clear", doJSONReq(t, router, http.MethodGet, "/api/bot/library-block-notify/libraries", nil, adm))
	if len(blkAfter["data"].(map[string]any)["blocked_library_ids"].([]any)) != 0 {
		t.Fatalf("expected empty blocked_library_ids after explicit clear, got %+v", blkAfter)
	}
	assertSuccessStatus(t, "library-notify save", doJSONReq(t, router, http.MethodPost, "/api/bot/library-notify/libraries", map[string]any{"mosaic_library_ids": []string{"218692", "420047"}}, adm))
	assertSuccessStatus(t, "playback-notify save", doJSONReq(t, router, http.MethodPost, "/api/bot/playback-notify/libraries", map[string]any{"excluded_library_ids": []string{"420047"}}, adm))

	reloadMu.Lock()
	if len(reloads) != 4 {
		reloadMu.Unlock()
		t.Fatalf("expected 4 total reload callbacks, got %d", len(reloads))
	}
	lastReload := reloads[len(reloads)-1]
	if len(lastReload.blockedIDs) != 0 || len(lastReload.mosaicIDs) != 2 || len(lastReload.excludedIDs) != 1 || lastReload.excludedIDs[0] != "420047" {
		reloadMu.Unlock()
		t.Fatalf("unexpected latest reload state: %+v", lastReload)
	}
	reloadMu.Unlock()

	// 5. Real Telegram test buttons: POST /api/bot/test and POST /api/bot/test_channel.
	testRes := assertSuccessStatus(t, "bot/test real send", doJSONReq(t, router, http.MethodPost, "/api/bot/test", nil, adm))
	if int(testRes["sent"].(float64)) != 2 {
		t.Fatalf("expected 2 test messages sent for CSV chat IDs, got %+v", testRes)
	}
	tgMu.Lock()
	if len(tgCalls) != 2 || tgCalls[0].token != rawTGBotToken || tgCalls[0].chatID != "10001" || tgCalls[1].chatID != "10002" {
		tgMu.Unlock()
		t.Fatalf("unexpected tg test calls: %+v", tgCalls)
	}
	if tgCalls[0].text != "✅ MediaHub-Go Telegram 机器人连通性测试成功" {
		tgMu.Unlock()
		t.Fatalf("unexpected tg test message text: %q", tgCalls[0].text)
	}
	tgCalls = nil
	tgMu.Unlock()

	chRes := assertSuccessStatus(t, "bot/test_channel real send", doJSONReq(t, router, http.MethodPost, "/api/bot/test_channel", map[string]any{
		"chat_id": "-1002083717355",
		"name":    "影院频道",
	}, adm))
	if chRes["chat_id"] != "-1002083717355" {
		t.Fatalf("unexpected test_channel response: %+v", chRes)
	}
	tgMu.Lock()
	if len(tgCalls) != 1 || tgCalls[0].token != rawTGBotToken || tgCalls[0].chatID != "-1002083717355" || tgCalls[0].text != "✅ MediaHub-Go 频道/群聊通知测试成功" {
		tgMu.Unlock()
		t.Fatalf("unexpected tg test_channel calls: %+v", tgCalls)
	}
	tgCalls = nil
	tgSendErr = errors.New("telegram timeout")
	tgMu.Unlock()

	// Error paths when Telegram sender fails or chat_id is missing.
	failTest := decodeJSONMap(t, doJSONReq(t, router, http.MethodPost, "/api/bot/test", nil, adm))
	if failTest["status"] != "error" {
		t.Fatalf("expected status=error when tgSender fails, got %+v", failTest)
	}
	failChan := decodeJSONMap(t, doJSONReq(t, router, http.MethodPost, "/api/bot/test_channel", map[string]any{"chat_id": "-1001"}, adm))
	if failChan["status"] != "error" {
		t.Fatalf("expected status=error when test_channel fails, got %+v", failChan)
	}
	emptyChan := decodeJSONMap(t, doJSONReq(t, router, http.MethodPost, "/api/bot/test_channel", map[string]any{"chat_id": ""}, adm))
	if emptyChan["status"] != "error" {
		t.Fatalf("expected status=error when test_channel chat_id is empty, got %+v", emptyChan)
	}

	// Unconfigured bot/test returns status=error when live tgSender is wired.
	unconfSvc := community.NewService(
		community.WithTelegramSender(func(_ context.Context, _, _, _ string) error { return nil }),
		community.WithDryRun(false),
	)
	unconfRouter := chi.NewRouter()
	unconfSvc.MountAdminRoutes(unconfRouter)
	unconfRes := decodeJSONMap(t, doJSONReq(t, unconfRouter, http.MethodPost, "/api/bot/test", nil, adm))
	if unconfRes["status"] != "error" || unconfRes["configured"] != false {
		t.Fatalf("expected status=error & configured=false on live unconfigured bot/test, got %+v", unconfRes)
	}
}
