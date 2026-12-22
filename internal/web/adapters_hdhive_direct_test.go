package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/re0relay"
)

func TestDirectHDHiveMissingDependencies(t *testing.T) {
	ctx := context.Background()
	adapter := NewDirectHDHiveAdapter(nil, nil)
	var resolver plugins.HDHiveQueryResolver = adapter
	if _, err := resolver.ResolveQuery(ctx, "测试"); !errors.Is(err, plugins.ErrDependencyNotConfigured) {
		t.Fatalf("missing resolver: %v", err)
	}
	if adapter.Configured() {
		t.Fatal("adapter without settings reported configured")
	}
	if _, err := adapter.AccountInfo(ctx); !errors.Is(err, plugins.ErrDependencyNotConfigured) {
		t.Fatalf("missing settings: %v", err)
	}
}

func TestDirectHDHiveOpenAPI(t *testing.T) {
	var profileCalls, quotaCalls, searchCalls, checkinCalls, unlockCalls atomic.Int32
	mux := http.NewServeMux()
	wrap := func(path, method string, response func(*http.Request) any) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != method || r.Header.Get("X-API-Key") != "fake-app-key" || r.Header.Get("Authorization") != "Bearer fake-user-token" {
				t.Error("missing Open API request method or credentials")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "data": response(r)})
		})
	}
	wrap("/api/open/me", http.MethodGet, func(*http.Request) any {
		profileCalls.Add(1)
		return map[string]any{
			"id": 1, "nickname": "测试账号", "level": "L1", "is_vip": true, "is_forever_vip": false,
			"user_meta": map[string]any{"points": 0, "signin_days_total": 2, "secret": "drop-private-fields"},
		}
	})
	wrap("/api/open/vip/weekly-free-quota", http.MethodGet, func(*http.Request) any {
		quotaCalls.Add(1)
		return map[string]any{"limit": 3, "remaining": 0, "unlimited": false}
	})
	wrap("/api/open/resources/tv/123", http.MethodGet, func(*http.Request) any {
		searchCalls.Add(1)
		return []any{map[string]any{"slug": "share-slug", "title": "示例剧", "unlock_points": 10}}
	})
	wrap("/api/open/checkin", http.MethodPost, func(r *http.Request) any {
		checkinCalls.Add(1)
		var body map[string]bool
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body["is_gambler"] {
			t.Error("expected gambler mode")
		}
		return map[string]any{"checked_in": true, "points_earned": -5}
	})
	wrap("/api/open/resources/unlock", http.MethodPost, func(r *http.Request) any {
		unlockCalls.Add(1)
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["slug"] != "share-slug" {
			t.Error("expected resource slug")
		}
		return map[string]any{"url": "https://115.com/s/example", "access_code": "abcd", "points_cost": 10}
	})

	server := httptest.NewTLSServer(mux)
	defer server.Close()
	a := NewDirectHDHiveAdapter(func(context.Context) (string, string, string) {
		return server.URL, "fake-app-key", "fake-user-token"
	}, nil)
	a.httpClient.Transport = server.Client().Transport
	ctx := context.Background()
	info, err := a.AccountInfo(ctx)
	if err != nil || info["authorized"] != true || info["nickname"] != "测试账号" || info["level"] != "L1" ||
		info["points"] != float64(0) || info["signin_days_total"] != float64(2) ||
		info["weekly_free_quota_remaining"] != float64(0) || info["weekly_free_quota"] != float64(3) ||
		info["is_vip"] != true || info["is_forever_vip"] != false || info["secret"] != nil {
		t.Fatalf("account snapshot: %+v, %v", info, err)
	}
	info["nickname"] = "changed"
	if again, err := a.AccountInfo(ctx); err != nil || again["nickname"] != "测试账号" || profileCalls.Load() != 1 || quotaCalls.Load() != 1 {
		t.Fatalf("cached account snapshot: %+v, %v (%d profile, %d quota)", again, err, profileCalls.Load(), quotaCalls.Load())
	}
	if _, err := a.RefreshAccountInfo(ctx); err != nil || profileCalls.Load() != 2 {
		t.Fatalf("forced refresh: %d, %v", profileCalls.Load(), err)
	}

	items, err := a.Search(ctx, plugins.HDHiveSearchRequest{TMDBID: "123", MediaType: "tv"})
	if err != nil || len(items) != 1 || items[0].Slug != "share-slug" || items[0].PointsCost != 10 || searchCalls.Load() != 1 {
		t.Fatalf("search: %+v, %v", items, err)
	}
	checkin, err := a.Checkin(ctx, "primary", "gambler")
	if err != nil || checkin.PointsEarned != -5 || checkinCalls.Load() != 1 {
		t.Fatalf("checkin: %+v, %v", checkin, err)
	}
	if _, err := a.AccountInfo(ctx); err != nil || profileCalls.Load() != 3 {
		t.Fatalf("post-checkin refresh: %d, %v", profileCalls.Load(), err)
	}
	unlock, err := a.Unlock(ctx, plugins.HDHiveUnlockRequest{Slug: items[0].Slug})
	if err != nil || unlock.ShareURL != "https://115.com/s/example?password=abcd" || unlock.PointsCost != 10 || unlockCalls.Load() != 1 {
		t.Fatalf("unlock: %+v, %v", unlock, err)
	}
	if _, err := a.AccountInfo(ctx); err != nil || profileCalls.Load() != 4 {
		t.Fatalf("post-unlock refresh: %d, %v", profileCalls.Load(), err)
	}
}

func TestHDHiveAccountAuthorizationShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  map[string]any
		want bool
	}{
		{"v2.0.4 health", map[string]any{"configured": true, "reauth_required": false}, true},
		{"reauth overrides stale authorized", map[string]any{"hdhive": map[string]any{"authorized": true, "nickname": "stale"}, "configured": true, "reauth_required": true}, false},
		{"unconfigured overrides stale identity", map[string]any{"hdhive": map[string]any{"id": 1}, "configured": false, "reauth_required": false}, false},
		{"explicit legacy flag", map[string]any{"hdhive_authorized": true}, true},
		{"legacy identity", map[string]any{"hdhive": map[string]any{"userid": "user"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := symediaExtractHDHiveInfo(tc.raw)
			if got := symediaInferAuthorized(info, tc.raw); got != tc.want {
				t.Fatalf("authorization = %v, want %v", got, tc.want)
			}
			if info["points"] != nil {
				t.Fatalf("missing points must stay absent: %v", info)
			}
		})
	}
	if account, err := directHDHiveAccount(map[string]any{"id": 1, "is_blocked": true}); err != nil || account["authorized"] != false || account["points"] != nil {
		t.Fatalf("native blocked account: %+v, %v", account, err)
	}
}

func TestDirectHDHiveUnlockDetectsInsufficientPoints(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"http 402", http.StatusPaymentRequired, `{"success":false,"code":"INSUFFICIENT_POINTS","message":"积分不足"}`},
		{"http 402 empty body", http.StatusPaymentRequired, `{}`},
		{"http 400 code", http.StatusBadRequest, `{"success":false,"error":"INSUFFICIENT_POINTS"}`},
		{"http 200 zh message", http.StatusOK, `{"success":false,"message":"积分不足，无法解锁"}`},
		{"http 403 balance message", http.StatusForbidden, `{"success":false,"message":"余额不足"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			a := NewDirectHDHiveAdapter(func(context.Context) (string, string, string) {
				return srv.URL, "fake-app-key", "fake-user-token"
			}, nil)
			a.httpClient.Transport = srv.Client().Transport
			_, err := a.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "paid-slug"})
			if !errors.Is(err, resources.ErrHDHiveInsufficientPoints) || !errors.Is(err, resources.InsufficientPoints) {
				t.Fatalf("got err=%v want ErrHDHiveInsufficientPoints", err)
			}
		})
	}
}

func TestDirectHDHiveAutoRefreshOn401(t *testing.T) {
	var meCalls, refreshCalls atomic.Int32
	currentToken := "expired-token"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/open/me" {
			meCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer fresh-token" {
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]any{"success": false, "message": "token expired"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"id": 9, "nickname": "续期成功"},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	a := NewDirectHDHiveAdapter(func(context.Context) (string, string, string) {
		return srv.URL, "fake-app-key", currentToken
	}, nil)
	a.httpClient.Transport = srv.Client().Transport
	a.SetTokenRefresher(func(context.Context) (string, error) {
		refreshCalls.Add(1)
		currentToken = "fresh-token"
		return currentToken, nil
	})

	info, err := a.AccountInfo(context.Background())
	if err != nil {
		t.Fatalf("AccountInfo after 401 refresh: %v", err)
	}
	if info["nickname"] != "续期成功" || meCalls.Load() != 2 || refreshCalls.Load() != 1 {
		t.Fatalf("unexpected refresh result: info=%+v meCalls=%d refreshCalls=%d", info, meCalls.Load(), refreshCalls.Load())
	}
}

func TestDirectHDHiveProxyProviderValidation(t *testing.T) {
	a := NewDirectHDHiveAdapter(func(context.Context) (string, string, string) {
		return "https://re0.example.com", "fake-app-key", "fake-user-token"
	}, nil)
	a.SetProxyProvider(func(context.Context) string {
		return "ftp://127.0.0.1:7890"
	})
	if _, err := a.AccountInfo(context.Background()); err == nil {
		t.Fatal("expected unsupported proxy scheme to fail")
	}

	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		// Reject CONNECT immediately so the test finishes instantaneously while proving proxy routing was used.
		http.Error(w, "proxy reached", http.StatusBadGateway)
	}))
	defer proxySrv.Close()

	a.SetProxyProvider(func(context.Context) string {
		return proxySrv.URL
	})
	_, _ = a.AccountInfo(context.Background())
	if proxyHits.Load() == 0 {
		t.Fatal("expected direct HDHive request to route through configured proxy")
	}
}

func TestDirectHDHiveRelayModeEndToEnd(t *testing.T) {
	var seenAPIKey, seenAuth string
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAPIKey = r.Header.Get("X-API-Key")
		seenAuth = r.Header.Get("Authorization")
		if r.URL.Path == "/api/open/me" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"id": 7, "nickname": "中转模式用户", "points": 888},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer upstream.Close()

	relayHandler, err := re0relay.NewServer(re0relay.Config{
		ClientID:        "app_owner_e2e",
		APIKey:          "server-side-api-key",
		UpstreamBaseURL: upstream.URL,
		SharedToken:     "e2e-relay-token",
		HTTPClient:      upstream.Client(),
	})
	if err != nil {
		t.Fatalf("re0relay.NewServer: %v", err)
	}
	relaySrv := httptest.NewTLSServer(relayHandler)
	defer relaySrv.Close()

	// Client has NO apiKey, only user accessToken + relay URL/token.
	a := NewDirectHDHiveAdapter(func(context.Context) (string, string, string) {
		return "https://re0.me", "", "user-oauth-bearer-token"
	}, nil)
	a.SetRelayProvider(func(context.Context) (string, string) {
		return relaySrv.URL, "e2e-relay-token"
	})
	a.httpClient.Transport = relaySrv.Client().Transport

	if !a.Configured() {
		t.Fatal("expected relay-backed DirectHDHiveAdapter to report Configured() == true")
	}
	info, err := a.AccountInfo(context.Background())
	if err != nil {
		t.Fatalf("AccountInfo via relay: %v", err)
	}
	if info["nickname"] != "中转模式用户" || seenAPIKey != "server-side-api-key" || seenAuth != "Bearer user-oauth-bearer-token" {
		t.Fatalf("unexpected e2e relay result: info=%+v apiKey=%q auth=%q", info, seenAPIKey, seenAuth)
	}
}
