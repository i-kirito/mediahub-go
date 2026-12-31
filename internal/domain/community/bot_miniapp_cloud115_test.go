package community

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/gateway/emby"
)

type fakeCloud115BotEmby struct {
	*fakeBotEmby
	adminUsers      []emby.AdminUser
	storageAccounts []emby.FBZStorageAccount
	userCalls       int
	lastMethod      string
	lastSubPath     string
	lastPayload     any
	callStatus      int
	callBody        []byte
	callErr         error

	// FBZ requests gateway fields
	fbzRequests        []emby.FBZRequest
	adminReqReadStatus int
	adminReqReadBody   []byte
	adminReqReadErr    error
	reqUserCalls       int
	lastReqMethod      string
	lastReqPath        string
	reqCallStatus      int
	reqCallBody        []byte
	reqCallErr         error
}

func (f *fakeCloud115BotEmby) GetAdminUsers(_ context.Context) ([]emby.AdminUser, error) {
	return f.adminUsers, nil
}

func (f *fakeCloud115BotEmby) GetAdminStorageAccounts(_ context.Context) ([]emby.FBZStorageAccount, error) {
	return f.storageAccounts, nil
}

func (f *fakeCloud115BotEmby) FBZUserCloud115Call(_ context.Context, _ string, _ string, method, subPath string, payload any) (int, []byte, error) {
	f.userCalls++
	f.lastMethod = method
	f.lastSubPath = subPath
	f.lastPayload = payload
	if f.callErr != nil {
		return 0, nil, f.callErr
	}
	if f.callStatus == 0 {
		return http.StatusOK, []byte(`{"ok":true}`), nil
	}
	return f.callStatus, f.callBody, nil
}

func (f *fakeCloud115BotEmby) ListFBZRequests(_ context.Context, _ string) ([]emby.FBZRequest, error) {
	return f.fbzRequests, nil
}

func (f *fakeCloud115BotEmby) FBZAdminRequestReadCall(_ context.Context, reqPath string) (int, []byte, error) {
	f.lastReqPath = reqPath
	if f.adminReqReadErr != nil {
		return 0, nil, f.adminReqReadErr
	}
	if f.adminReqReadStatus == 0 {
		return http.StatusOK, []byte(`{"items":[]}`), nil
	}
	return f.adminReqReadStatus, f.adminReqReadBody, nil
}

func (f *fakeCloud115BotEmby) FBZUserRequestCall(_ context.Context, _ string, _ string, method, reqPath string, _ any) (int, []byte, error) {
	f.reqUserCalls++
	f.lastReqMethod = method
	f.lastReqPath = reqPath
	if f.reqCallErr != nil {
		return 0, nil, f.reqCallErr
	}
	if f.reqCallStatus == 0 {
		return http.StatusOK, []byte(`{"ok":true}`), nil
	}
	return f.reqCallStatus, f.reqCallBody, nil
}

func TestMiniAppBotCloud115StatusUsesAdminAPIWithoutUserLogin(t *testing.T) {
	svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
	accID := "acc-115-uuid"
	accName := "alice 115 小号"
	fakeEmby := &fakeCloud115BotEmby{
		fakeBotEmby: baseEmby,
		adminUsers: []emby.AdminUser{
			{
				ID:                           "e1fb3f0a-dc6b-486a-9eea-d6e0cc47d8c4",
				Username:                     "alice",
				PreferredCloud115AccountID:   &accID,
				PreferredCloud115AccountName: &accName,
				RequirePersonalCloud115:      true,
			},
		},
		storageAccounts: []emby.FBZStorageAccount{
			{
				ID:          accID,
				Provider:    "cloud115",
				Name:        accName,
				Status:      "ready",
				CloudUserID: "37496456",
				AuthLabel:   "Cookie · 支付宝小程序",
			},
		},
	}
	svc.botEmby = fakeEmby
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)

	principal := &auth.Principal{
		UserID:     "e1fb3f0adc6b486a9eead6e0cc47d8c4",
		Username:   "alice",
		Role:       "user",
		AuthSource: "emby",
	}

	rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/cloud115/status", nil, principal)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if fakeEmby.userCalls != 0 {
		t.Fatalf("GET status must NOT perform user login, got userCalls=%d", fakeEmby.userCalls)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body["source"] != "admin_api" || body["bound"] != true || body["connected"] != true {
		t.Fatalf("unexpected status payload: %v", body)
	}
	if body["cloudUserId"] != "37496456" || body["adminAssigned"] != true {
		t.Fatalf("expected cloudUserId and adminAssigned populated, got %v", body)
	}
}

func TestMiniAppBotCloud115PersonalSummaryPersistsAndClearsOnDisconnect(t *testing.T) {
	svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
	fakeEmby := &fakeCloud115BotEmby{
		fakeBotEmby: baseEmby,
		adminUsers: []emby.AdminUser{
			{ID: "a1b2c3d4-1111-2222-3333-444455556666", Username: "selfbinder", RequirePersonalCloud115: true},
		},
		callStatus: http.StatusOK,
		callBody:   []byte(`{"bound":true,"connected":true,"cloudUserId":"99887766","authLabel":"Cookie · 支付宝小程序","cookieApp":"alipaymini","cachedFilesCount":5,"cachedTotalBytes":1048576}`),
	}
	svc.botEmby = fakeEmby
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)

	principal := &auth.Principal{
		UserID:     "a1b2c3d4111122223333444455556666",
		Username:   "selfbinder",
		Role:       "user",
		AuthSource: "emby",
	}

	// 1. Live POST /import-cookie persists non-sensitive summary in kv_state
	rec := miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/cloud115/import-cookie", map[string]any{
		"password":  "pw",
		"cookie":    "UID=99887766; CID=secret; SEID=secret",
		"cookieApp": "alipaymini",
	}, principal)
	if rec.Code != http.StatusOK {
		t.Fatalf("import-cookie failed: %d %s", rec.Code, rec.Body.String())
	}

	// 2. Cold-start GET /status (Admin API, 0 user login!) merges persisted personal summary
	fakeEmby.userCalls = 0
	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/cloud115/status", nil, principal)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status failed: %d %s", rec.Code, rec.Body.String())
	}
	if fakeEmby.userCalls != 0 {
		t.Fatalf("cold-start GET status must not perform user login")
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["bound"] != true || body["connected"] != true || body["cloudUserId"] != "99887766" {
		t.Fatalf("expected merged personal summary, got %v", body)
	}

	// 3. Disconnect clears persisted summary
	fakeEmby.callBody = []byte(`{"ok":true}`)
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/cloud115/disconnect", map[string]any{"password": "pw"}, principal)
	if rec.Code != http.StatusOK {
		t.Fatalf("disconnect failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/cloud115/status", nil, principal)
	var after map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &after)
	if after["bound"] != false || after["connected"] != false || after["cloudUserId"] != "" {
		t.Fatalf("expected cleared summary after disconnect, got %v", after)
	}
}

func TestMiniAppBotCloud115EndpointsAndWrongPasswordReturn400Not401(t *testing.T) {
	svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
	fakeEmby := &fakeCloud115BotEmby{
		fakeBotEmby: baseEmby,
		callStatus:  http.StatusOK,
		callBody:    []byte(`{"attemptId":"att-1","qrContent":"https://115.com/scan/dg-abc","interval":3}`),
	}
	svc.botEmby = fakeEmby
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)

	principal := &auth.Principal{UserID: "u-1", Username: "alice", Role: "user", AuthSource: "emby"}

	// Missing password -> 400
	rec := miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/cloud115/login", map[string]any{
		"cookieApp": "alipaymini",
	}, principal)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when password missing, got %d", rec.Code)
	}

	// Valid password -> 200
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/cloud115/login", map[string]any{
		"password":  "correct-pw",
		"cookieApp": "alipaymini",
	}, principal)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if fakeEmby.lastSubPath != "/login" || fakeEmby.userCalls != 1 {
		t.Fatalf("unexpected gateway call: subPath=%q calls=%d", fakeEmby.lastSubPath, fakeEmby.userCalls)
	}

	// Poll -> 200
	fakeEmby.callBody = []byte(`{"authenticated":false,"scanned":true,"state":"scanned"}`)
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/cloud115/poll", map[string]any{
		"password":  "correct-pw",
		"attemptId": "att-1",
	}, principal)
	if rec.Code != http.StatusOK || fakeEmby.lastSubPath != "/poll" {
		t.Fatalf("poll failed: code=%d subPath=%q body=%s", rec.Code, fakeEmby.lastSubPath, rec.Body.String())
	}

	// Wrong FBZ password -> 400 invalid_password (must NOT return 401 and wipe MediaHub JWT)
	fakeEmby.callErr = &emby.APIError{StatusCode: http.StatusUnauthorized, Message: "authentication failed"}
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/cloud115/login", map[string]any{
		"password":  "wrong-pw",
		"cookieApp": "alipaymini",
	}, principal)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 invalid_password on wrong FBZ password, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestMiniAppBotFBZRequestsZeroFootprintProxy(t *testing.T) {
	svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
	fakeEmby := &fakeCloud115BotEmby{
		fakeBotEmby: baseEmby,
		fbzRequests: []emby.FBZRequest{
			{ID: "r1", MediaType: "movie", TMDBID: 27205, Title: "Inception", Year: 2010, Status: "pending", VoteCount: 2, RequesterUsername: "alice", CreatedAt: "2026-12-24T01:00:00Z"},
			{ID: "r2", MediaType: "tv", TMDBID: 1396, Title: "Breaking Bad", Year: 2008, Status: "approved", VoteCount: 5, RequesterUsername: "bob", CreatedAt: "2026-12-24T02:00:00Z"},
		},
		adminReqReadStatus: http.StatusOK,
		adminReqReadBody:   []byte(`{"items":[{"tmdbId":27205,"mediaType":"movie","title":"Inception","year":2010}]}`),
		reqCallStatus:      http.StatusOK,
		reqCallBody:        []byte(`{"request":{"id":"r3","status":"pending","voteCount":1},"message":"ok"}`),
	}
	svc.botEmby = fakeEmby
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)
	principal := &auth.Principal{UserID: "u-alice", Username: "alice", Role: "user", AuthSource: "emby"}

	// 1. GET list (mine) uses Admin API with 0 user logins and filters by alice
	rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/fbz-requests?scope=mine", nil, principal)
	if rec.Code != http.StatusOK || fakeEmby.reqUserCalls != 0 {
		t.Fatalf("mine list failed: code=%d userCalls=%d body=%s", rec.Code, fakeEmby.reqUserCalls, rec.Body.String())
	}
	var listResp struct {
		Items []map[string]any `json:"items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0]["id"] != "r1" || listResp.Items[0]["isMine"] != true {
		t.Fatalf("expected only alice's request r1, got %+v", listResp.Items)
	}

	// 2. GET list (community) returns both sorted newest first
	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/fbz-requests?scope=community", nil, principal)
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 2 || listResp.Items[0]["id"] != "r2" {
		t.Fatalf("expected community sorted newest first, got %+v", listResp.Items)
	}

	// 3. GET search uses Admin API with 0 user logins
	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/fbz-requests/search?q=Inception", nil, principal)
	if rec.Code != http.StatusOK || fakeEmby.reqUserCalls != 0 {
		t.Fatalf("search failed: code=%d userCalls=%d body=%s", rec.Code, fakeEmby.reqUserCalls, rec.Body.String())
	}

	// 4. POST submit without password -> 400 password_required
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/fbz-requests", map[string]any{
		"mediaType": "movie", "tmdbId": 27205, "title": "Inception",
	}, principal)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without password, got %d", rec.Code)
	}

	// 5. POST submit, vote, cancel with password -> 200 via ephemeral user call
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/fbz-requests", map[string]any{
		"password": "pw", "mediaType": "movie", "tmdbId": 27205, "title": "Inception",
	}, principal)
	if rec.Code != http.StatusOK || fakeEmby.lastReqPath != "/api/requests" {
		t.Fatalf("submit failed: code=%d path=%q body=%s", rec.Code, fakeEmby.lastReqPath, rec.Body.String())
	}

	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/fbz-requests/r2/vote", map[string]any{"password": "pw"}, principal)
	if rec.Code != http.StatusOK || fakeEmby.lastReqPath != "/api/requests/r2/vote" {
		t.Fatalf("vote failed: code=%d path=%q", rec.Code, fakeEmby.lastReqPath)
	}

	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/fbz-requests/r1/cancel", map[string]any{"password": "pw"}, principal)
	if rec.Code != http.StatusOK || fakeEmby.lastReqMethod != http.MethodDelete || fakeEmby.lastReqPath != "/api/requests/r1" {
		t.Fatalf("cancel failed: code=%d method=%s path=%q", rec.Code, fakeEmby.lastReqMethod, fakeEmby.lastReqPath)
	}

	// 6. Wrong password on vote -> 400 invalid_password (not 401)
	fakeEmby.reqCallErr = &emby.APIError{StatusCode: http.StatusUnauthorized, Message: "authentication failed"}
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/fbz-requests/r2/vote", map[string]any{"password": "bad"}, principal)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on wrong password, got %d: %s", rec.Code, rec.Body.String())
	}
}

type fakeCommunityFBZBridge struct {
	configured bool
	records    []emby.FBZUser115BindingRecord
	err        error
}

func (f *fakeCommunityFBZBridge) Configured() bool {
	return f != nil && f.configured
}

func (f *fakeCommunityFBZBridge) ListUser115Bindings(_ context.Context) ([]emby.FBZUser115BindingRecord, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.records, nil
}

func TestMiniAppBotCloud115StatusBridgePersonalAndFallback(t *testing.T) {
	t.Run("bridge_personal_ready", func(t *testing.T) {
		svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
		fakeEmby := &fakeCloud115BotEmby{
			fakeBotEmby: baseEmby,
			adminUsers: []emby.AdminUser{
				{ID: "11111111-2222-3333-4444-555555555555", Username: "webbinder", RequirePersonalCloud115: true},
			},
		}
		svc.botEmby = fakeEmby
		svc.fbzBridge = &fakeCommunityFBZBridge{
			configured: true,
			records: []emby.FBZUser115BindingRecord{
				{
					UserID:              "11111111-2222-3333-4444-555555555555",
					Username:            "webbinder",
					HasPersonal:         true,
					PersonalStatus:      "ready",
					PersonalCloudUserID: "55443322",
					PersonalAuthMode:    "cookie",
				},
			},
		}
		router := chi.NewRouter()
		svc.MountPortalRoutes(router)

		principal := &auth.Principal{UserID: "11111111222233334444555555555555", Username: "webbinder", Role: "user", AuthSource: "emby"}
		rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/cloud115/status", nil, principal)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["bound"] != true || body["connected"] != true || body["cloudUserId"] != "55443322" || body["authLabel"] != "Cookie" || body["source"] != "admin_api_bridge" {
			t.Fatalf("unexpected personal ready body: %+v", body)
		}
	})

	t.Run("bridge_personal_expired", func(t *testing.T) {
		svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
		fakeEmby := &fakeCloud115BotEmby{
			fakeBotEmby: baseEmby,
			adminUsers:  []emby.AdminUser{{ID: "22222222-2222-3333-4444-555555555555", Username: "expuser"}},
		}
		svc.botEmby = fakeEmby
		svc.fbzBridge = &fakeCommunityFBZBridge{
			configured: true,
			records: []emby.FBZUser115BindingRecord{
				{
					UserID:              "22222222-2222-3333-4444-555555555555",
					Username:            "expuser",
					HasPersonal:         true,
					PersonalStatus:      "expired",
					PersonalCloudUserID: "66554433",
					PersonalAuthMode:    "openapi",
				},
			},
		}
		router := chi.NewRouter()
		svc.MountPortalRoutes(router)

		principal := &auth.Principal{UserID: "22222222222233334444555555555555", Username: "expuser", Role: "user", AuthSource: "emby"}
		rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/cloud115/status", nil, principal)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["bound"] != true || body["connected"] != false || body["authLabel"] != "OpenAPI" {
			t.Fatalf("expected bound=true connected=false for expired personal 115, got %+v", body)
		}
	})

	t.Run("bridge_personal_pending", func(t *testing.T) {
		svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
		fakeEmby := &fakeCloud115BotEmby{
			fakeBotEmby: baseEmby,
			adminUsers:  []emby.AdminUser{{ID: "33333333-2222-3333-4444-555555555555", Username: "penduser"}},
		}
		svc.botEmby = fakeEmby
		svc.fbzBridge = &fakeCommunityFBZBridge{
			configured: true,
			records: []emby.FBZUser115BindingRecord{
				{
					UserID:         "33333333-2222-3333-4444-555555555555",
					Username:       "penduser",
					HasPersonal:    true,
					PersonalStatus: "pending",
				},
			},
		}
		router := chi.NewRouter()
		svc.MountPortalRoutes(router)

		principal := &auth.Principal{UserID: "33333333222233334444555555555555", Username: "penduser", Role: "user", AuthSource: "emby"}
		rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/cloud115/status", nil, principal)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["bound"] != false || body["connected"] != false {
			t.Fatalf("expected bound=false connected=false for pending personal 115, got %+v", body)
		}
	})

	t.Run("bridge_confirms_unbound_over_stale_kv_state", func(t *testing.T) {
		svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
		fakeEmby := &fakeCloud115BotEmby{
			fakeBotEmby: baseEmby,
			adminUsers:  []emby.AdminUser{{ID: "44444444-2222-3333-4444-555555555555", Username: "staleuser"}},
		}
		svc.botEmby = fakeEmby
		ident := miniAppBindingInfo{EmbyUserID: "44444444222233334444555555555555", EmbyUsername: "staleuser"}
		svc.saveMiniAppCloud115Summary(context.Background(), ident, miniAppCloud115Summary{
			Bound:       true,
			Connected:   true,
			CloudUserID: "stale-uid",
		})
		svc.fbzBridge = &fakeCommunityFBZBridge{
			configured: true,
			records: []emby.FBZUser115BindingRecord{
				{
					UserID:      "44444444-2222-3333-4444-555555555555",
					Username:    "staleuser",
					HasPersonal: false,
				},
			},
		}
		router := chi.NewRouter()
		svc.MountPortalRoutes(router)

		principal := &auth.Principal{UserID: "44444444222233334444555555555555", Username: "staleuser", Role: "user", AuthSource: "emby"}
		rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/cloud115/status", nil, principal)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["bound"] != false || body["connected"] != false || body["cloudUserId"] != "" {
			t.Fatalf("bridge unbound must override stale kv_state, got %+v", body)
		}
	})

	t.Run("bridge_unavailable_falls_back_to_kv_state", func(t *testing.T) {
		svc, _, baseEmby, _, _ := newBotTestEnv(t, nil)
		fakeEmby := &fakeCloud115BotEmby{
			fakeBotEmby: baseEmby,
			adminUsers:  []emby.AdminUser{{ID: "55555555-2222-3333-4444-555555555555", Username: "fallbackuser"}},
		}
		svc.botEmby = fakeEmby
		ident := miniAppBindingInfo{EmbyUserID: "55555555222233334444555555555555", EmbyUsername: "fallbackuser"}
		svc.saveMiniAppCloud115Summary(context.Background(), ident, miniAppCloud115Summary{
			Bound:       true,
			Connected:   true,
			CloudUserID: "cached-uid",
			AuthLabel:   "Cookie · 支付宝小程序",
		})
		svc.fbzBridge = &fakeCommunityFBZBridge{
			configured: true,
			err:        context.DeadlineExceeded,
		}
		router := chi.NewRouter()
		svc.MountPortalRoutes(router)

		principal := &auth.Principal{UserID: "55555555222233334444555555555555", Username: "fallbackuser", Role: "user", AuthSource: "emby"}
		rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/cloud115/status", nil, principal)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if body["bound"] != true || body["connected"] != true || body["cloudUserId"] != "cached-uid" {
			t.Fatalf("expected fallback to kv_state when bridge fails, got %+v", body)
		}
	})
}
