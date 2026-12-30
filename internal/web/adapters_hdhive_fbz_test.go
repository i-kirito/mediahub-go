package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

func TestFBZHDHiveAdapterAccountCachingRefreshUnboundAndFallback(t *testing.T) {
	var authCalls, meCalls atomic.Int32
	bound := true
	meFail := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/resource-sources/community.source.hdhive/auth/status":
			authCalls.Add(1)
			if !bound {
				_, _ = io.WriteString(w, `{"data":{"bound":false,"connected":false,"bridgeReady":false,"status":"unbound"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"data":{"bound":true,"connected":true,"bridgeReady":true,"status":"active","hdhiveUserId":7,"hdhiveUsername":"fbzuser","hdhiveNickname":"FBZUser","profile":{"points":88,"signin_days_total":12,"is_vip":true}},"todayPointsSpent":3}`)
		case "/api/resource-sources/community.source.hdhive/account/me":
			meCalls.Add(1)
			if meFail {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"message":"transient upstream error"}`)
				return
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"id":7,"username":"fbzuser","nickname":"FBZUser","points":150,"signin_days_total":20,"share_num":4,"level":"L3","is_vip":true,"is_forever_vip":false,"is_blocked":false,"checked_in_today":false,"weekly_free_quota":10,"weekly_free_quota_remaining":8,"weekly_free_quota_unlimited":false,"bonus_quota":1}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	adapter := NewFBZHDHiveAdapter(emby.NewClient(srv.URL+"/emby", "secret-fbz-key", 0), nil)
	adapter.nowFn = func() time.Time { return now }
	ctx := context.Background()

	// First call populates cache.
	info, err := adapter.AccountInfo(ctx)
	if err != nil {
		t.Fatalf("AccountInfo: %v", err)
	}
	if info["source"] != "fbz" || info["provider_label"] != "FBZ 插件" || info["authorized"] != true ||
		info["points"] != 150 || info["signin_days_total"] != 20 || info["weekly_free_quota_remaining"] != 8 ||
		info["bonus_quota"] != 1 || info["today_points_spent"] != 3 {
		t.Fatalf("unexpected account info: %+v", info)
	}
	if !adapter.Authorized(ctx) {
		t.Fatal("expected Authorized() == true")
	}
	if authCalls.Load() != 1 || meCalls.Load() != 1 {
		t.Fatalf("expected 60s cache hit, got auth=%d me=%d", authCalls.Load(), meCalls.Load())
	}

	// RefreshAccountInfo bypasses cache; simulate /account/me transient failure -> fallback to profile.
	meFail = true
	info2, err := adapter.RefreshAccountInfo(ctx)
	if err != nil {
		t.Fatalf("RefreshAccountInfo with fallback: %v", err)
	}
	if info2["authorized"] != true || info2["points"] != float64(88) || info2["nickname"] != "FBZUser" {
		t.Fatalf("expected profile fallback, got %+v", info2)
	}
	if authCalls.Load() != 2 || meCalls.Load() != 2 {
		t.Fatalf("expected refresh to hit upstream, got auth=%d me=%d", authCalls.Load(), meCalls.Load())
	}

	// Advance clock past TTL and simulate unbound status.
	now = now.Add(61 * time.Second)
	bound = false
	info3, err := adapter.AccountInfo(ctx)
	if err != nil {
		t.Fatalf("AccountInfo unbound: %v", err)
	}
	if info3["authorized"] != false || info3["source"] != "fbz" || info3["provider_label"] != "FBZ 插件" {
		t.Fatalf("expected unbound info, got %+v", info3)
	}
	if adapter.Authorized(ctx) {
		t.Fatal("expected Authorized() == false when unbound")
	}
}

func TestFBZHDHiveAdapterCheckinAndResolveQuery(t *testing.T) {
	var checkinCalls, authCalls atomic.Int32
	fbzSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/resource-sources/community.source.hdhive/auth/status":
			authCalls.Add(1)
			_, _ = io.WriteString(w, `{"data":{"bound":true,"connected":true,"status":"active"}}`)
		case "/api/resource-sources/community.source.hdhive/account/me":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"id":1,"username":"u","points":10,"checked_in_today":false}}`)
		case "/api/resource-sources/community.source.hdhive/account/checkin":
			checkinCalls.Add(1)
			var body map[string]bool
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !body["isGambler"] {
				t.Errorf("expected gambler mode")
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"points_earned":12,"message":"赌狗大赚"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer fbzSrv.Close()

	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"results":[{"id":603,"media_type":"movie","title":"黑客帝国","release_date":"1999-03-31","overview":"Matrix"},{"id":99,"media_type":"person","name":"Keanu"}]}`)
	}))
	defer tmdbSrv.Close()

	tmdbClient, err := tmdb.NewClientWithOptions(tmdb.Options{
		APIKey:       "tmdb-key",
		BaseURL:      tmdbSrv.URL,
		Timeout:      5 * time.Second,
		DisableCache: true,
		RateLimitRPS: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	adapter := NewFBZHDHiveAdapter(emby.NewClient(fbzSrv.URL, "fbz-key", 0), tmdbClient)
	ctx := context.Background()

	cands, err := adapter.ResolveQuery(ctx, "黑客帝国")
	if err != nil || len(cands) != 1 || cands[0].ID != 603 || cands[0].Type != "movie" || cands[0].Year != "1999" {
		t.Fatalf("ResolveQuery: %+v, %v", cands, err)
	}

	// Prime cache, then checkin -> cache must be invalidated.
	if _, err := adapter.AccountInfo(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := adapter.Checkin(ctx, "primary", "gambler")
	if err != nil || !out.Success || out.PointsEarned != 12 || out.Message != "赌狗大赚" || checkinCalls.Load() != 1 {
		t.Fatalf("Checkin: %+v, %v", out, err)
	}
	if _, err := adapter.AccountInfo(ctx); err != nil || authCalls.Load() != 2 {
		t.Fatalf("expected checkin to invalidate snapshot cache, authCalls=%d err=%v", authCalls.Load(), err)
	}

	// Standalone Unlock must fail cleanly.
	if _, err := adapter.Unlock(ctx, plugins.HDHiveUnlockRequest{Slug: "s1"}); err == nil {
		t.Fatal("expected Unlock to return descriptive error on FBZ adapter")
	}
}

func TestFBZHDHiveAdapterSearchNormalizesScorePendingAndTags(t *testing.T) {
	var seenTMDBRaw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/resource-sources/community.source.hdhive/search" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		var req map[string]json.RawMessage
		_ = json.Unmarshal(raw, &req)
		seenTMDBRaw = string(req["tmdbId"])
		_, _ = io.WriteString(w, `{
			"ok": true,
			"data": {
				"mediaType": "movie",
				"tmdbId": 603,
				"total": 2,
				"items": [
					{
						"slug": "slug-paid",
						"title": "The Matrix 4K Remux",
						"score": 371,
						"unlockPoints": 5,
						"effectivePoints": 5,
						"isUnlocked": false,
						"isOfficial": true,
						"validateStatus": "pending",
						"panType": "115",
						"shareSize": "62.5 GB",
						"remark": "中字",
						"mediaUrl": "https://re0.me/resource/115/slug-paid",
						"supportedByFbz": true,
						"supportedDeliveryModes": ["transfer_full"],
						"tags": [
							{"category": "resolution", "label": "2160p"},
							{"category": "source", "label": "REMUX"},
							{"category": "hdr", "label": "DV"},
							{"category": "subtitle", "label": "简繁中字"}
						]
					},
					{
						"slug": "slug-unlocked",
						"title": "The Matrix 1080p",
						"score": 210,
						"unlockPoints": 10,
						"effectivePoints": 0,
						"isUnlocked": true,
						"validateStatus": "valid",
						"panType": "115"
					}
				]
			}
		}`)
	}))
	defer srv.Close()

	adapter := NewFBZHDHiveAdapter(emby.NewClient(srv.URL, "fbz-key", 0), nil)
	items, err := adapter.Search(context.Background(), plugins.HDHiveSearchRequest{TMDBID: "603", MediaType: "movie"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if seenTMDBRaw != "603" {
		t.Fatalf("expected tmdbId serialized as integer 603, got %q", seenTMDBRaw)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}

	first := items[0]
	if _, hasScore := first.Raw["score"]; hasScore {
		t.Fatalf("CRITICAL: raw must NOT contain 'score' key (breaks unlock points): %+v", first.Raw)
	}
	if first.Raw["fbz_score"] != float64(371) {
		t.Fatalf("expected fbz_score=371, got %v", first.Raw["fbz_score"])
	}
	if first.PointsCost != 5 || first.Raw["unlock_points"] != 5 || first.Raw["unlock_points_known"] != true {
		t.Fatalf("unexpected points fields: cost=%d raw=%+v", first.PointsCost, first.Raw)
	}
	if first.Raw["validate_status"] != "" || first.Raw["fbz_validate_status"] != "pending" {
		t.Fatalf("pending validateStatus must map to empty string + fbz_validate_status=pending: %+v", first.Raw)
	}
	if first.Quality != "2160p REMUX DV" {
		t.Fatalf("unexpected quality %q", first.Quality)
	}

	second := items[1]
	if second.PointsCost != 0 || second.Raw["unlock_points"] != 0 || !second.Unlocked || second.Raw["validate_status"] != "valid" {
		t.Fatalf("unlocked item should use effectivePoints=0: %+v", second)
	}

	// Empty or invalid TMDBID returns empty slice cleanly without hitting upstream.
	if empty, err := adapter.Search(context.Background(), plugins.HDHiveSearchRequest{TMDBID: "not-a-number"}); err != nil || len(empty) != 0 {
		t.Fatalf("invalid tmdb id: %+v, %v", empty, err)
	}
}

func TestFBZHDHiveAdapterFulfillScenarios(t *testing.T) {
	const apiKey = "fbz-secret-fulfill-key-xyz"
	var lastFulfill map[string]any
	var accountsPayload string
	var libsPayload string
	var fulfillStatus int
	var fulfillBody string

	defaultLibs := `{"items":[
		{"id":"lib-r18-1","internalId":1,"libraryType":"movies","name":"麻豆"},
		{"id":"lib-r18-2","internalId":2,"libraryType":"movies","name":"合集"},
		{"id":"lib-r18-3","internalId":3,"libraryType":"movies","name":"里番"},
		{"id":"lib-r18-4","internalId":4,"libraryType":"movies","name":"小姐姐"},
		{"id":"lib-r18-5","internalId":5,"libraryType":"movies","name":"Cospuri"},
		{"id":"lib-movie-ok","internalId":6,"libraryType":"movies","name":"电影"},
		{"id":"lib-tv-ok","internalId":7,"libraryType":"tvshows","name":"剧集"}
	]}`
	defaultAccounts := `{"items":[
		{"refKind":"v2","id":"acc-offline","panType":"115","provider":"cloud115","name":"Offline115","status":"expired","supportsTransfer":true},
		{"refKind":"v1","id":"acc-v1","panType":"115","provider":"cloud115","name":"主115","status":"ready","supportsTransfer":true,"supportsUnpackTransfer":true,"supportsDirectShare":false,"supportsEd2kOffline":true},
		{"refKind":"share_115","id":"acc-share","panType":"115","provider":"share_115","name":"分享115","status":"ready","supportsTransfer":false,"supportsUnpackTransfer":false,"supportsDirectShare":true}
	]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/resource-sources/accounts":
			_, _ = io.WriteString(w, accountsPayload)
		case "/api/resource-sources/libraries":
			_, _ = io.WriteString(w, libsPayload)
		case "/api/resource-sources/community.source.hdhive/search":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"mediaType":"movie","tmdbId":603,"total":1,"items":[{"slug":"cached-slug","title":"Cached Movie","panType":"115","unlockPoints":3,"effectivePoints":3}]}}`)
		case "/api/resource-sources/community.source.hdhive/fulfill":
			lastFulfill = nil
			_ = json.NewDecoder(r.Body).Decode(&lastFulfill)
			w.WriteHeader(fulfillStatus)
			_, _ = io.WriteString(w, fulfillBody)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	newAdapter := func() *FBZHDHiveAdapter {
		return NewFBZHDHiveAdapter(emby.NewClient(srv.URL, apiKey, 0), nil)
	}
	ctx := context.Background()

	// 1. Movie fulfill skips all 5 R18 libraries and picks "电影" (lib-movie-ok) + v1 cloud115.
	t.Run("movie skips R18 libraries", func(t *testing.T) {
		accountsPayload = defaultAccounts
		libsPayload = defaultLibs
		fulfillStatus = http.StatusOK
		fulfillBody = `{"ok":true,"data":{"summary":"入库成功","jobId":"j-1","deliveryMode":"transfer_full","pointsCost":3}}`
		a := newAdapter()
		out, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:          "movie-slug",
			Title:         "The Matrix",
			MediaType:     "movie",
			TMDBID:        603,
			PanType:       "115",
			TargetCID:     "998877",
			SubfolderName: "The Matrix (1999) {tmdbid=603}",
		})
		if err != nil {
			t.Fatalf("FulfillHDHive movie: %v", err)
		}
		if out.LibraryID != "lib-movie-ok" || out.AccountID != "acc-v1" || out.DeliveryMode != "transfer_full" || out.JobID != "j-1" {
			t.Fatalf("unexpected outcome: %+v", out)
		}
		if lastFulfill["targetLibraryId"] != "lib-movie-ok" || lastFulfill["targetDirId"] != "998877" || lastFulfill["subfolderName"] != "The Matrix (1999) {tmdbid=603}" {
			t.Fatalf("unexpected fulfill payload: %+v", lastFulfill)
		}
	})

	// 2. TV missing episodes -> transfer_missing + S01E05 formatting + tvshows library.
	t.Run("tv missing episodes", func(t *testing.T) {
		accountsPayload = defaultAccounts
		libsPayload = defaultLibs
		fulfillStatus = http.StatusOK
		fulfillBody = `{"ok":true,"data":{"summary":"补集已提交","jobId":"j-2","deliveryMode":"transfer_missing","pointsCost":0}}`
		a := newAdapter()
		out, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:           "tv-slug",
			Title:          "Severance",
			MediaType:      "tv",
			TMDBID:         95396,
			PanType:        "115",
			TargetSeason:   1,
			TargetEpisodes: []int{5, 6},
		})
		if err != nil {
			t.Fatalf("FulfillHDHive tv: %v", err)
		}
		if out.LibraryID != "lib-tv-ok" || out.DeliveryMode != "transfer_missing" {
			t.Fatalf("unexpected tv outcome: %+v", out)
		}
		eps, _ := lastFulfill["selectedEpisodes"].([]any)
		if len(eps) != 2 || eps[0] != "S01E05" || eps[1] != "S01E06" {
			t.Fatalf("expected S01E05/S01E06, got %+v", lastFulfill["selectedEpisodes"])
		}
	})

	// 3. ed2k -> offline_ed2k delivery mode.
	t.Run("ed2k offline", func(t *testing.T) {
		accountsPayload = defaultAccounts
		libsPayload = defaultLibs
		fulfillStatus = http.StatusOK
		fulfillBody = `{"ok":true,"data":{"summary":"离线任务已提交","jobId":"j-3","deliveryMode":"offline_ed2k"}}`
		a := newAdapter()
		out, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:      "ed2k-slug",
			Title:     "Movie ED2K",
			MediaType: "movie",
			TMDBID:    603,
			PanType:   "ed2k",
		})
		if err != nil || out.DeliveryMode != "offline_ed2k" || lastFulfill["deliveryMode"] != "offline_ed2k" {
			t.Fatalf("ed2k fulfill: out=%+v err=%v req=%+v", out, err, lastFulfill)
		}
	})

	// 4. share_115 fallback when no transfer-capable 115 account is ready.
	t.Run("share_115 fallback", func(t *testing.T) {
		accountsPayload = `{"items":[{"refKind":"share_115","id":"acc-share","panType":"115","provider":"share_115","name":"分享115","status":"ready","supportsTransfer":false,"supportsDirectShare":true}]}`
		libsPayload = defaultLibs
		fulfillStatus = http.StatusOK
		fulfillBody = `{"ok":true,"data":{"summary":"分享挂载成功","deliveryMode":"share_full"}}`
		a := newAdapter()
		out, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:      "share-slug",
			Title:     "Movie Share",
			MediaType: "movie",
			TMDBID:    603,
			PanType:   "115",
		})
		if err != nil || out.AccountID != "acc-share" || lastFulfill["deliveryMode"] != "share_full" {
			t.Fatalf("share_115 fallback: out=%+v err=%v req=%+v", out, err, lastFulfill)
		}
	})

	// 5. Slug cache backfill when caller passes only slug.
	t.Run("slug cache backfill", func(t *testing.T) {
		accountsPayload = defaultAccounts
		libsPayload = defaultLibs
		fulfillStatus = http.StatusOK
		fulfillBody = `{"ok":true,"data":{"summary":"缓存回填成功"}}`
		a := newAdapter()
		if _, err := a.Search(ctx, plugins.HDHiveSearchRequest{TMDBID: "603", MediaType: "movie"}); err != nil {
			t.Fatal(err)
		}
		out, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{Slug: "cached-slug"})
		if err != nil || !out.Success {
			t.Fatalf("slug backfill fulfill failed: %+v, %v", out, err)
		}
		if lastFulfill["tmdbId"] != float64(603) || lastFulfill["mediaType"] != "movie" || lastFulfill["expectedPoints"] != float64(3) {
			t.Fatalf("expected backfilled metadata, got %+v", lastFulfill)
		}
	})

	// 6. Insufficient points wraps resources.ErrHDHiveInsufficientPoints and redacts apiKey.
	t.Run("insufficient points & redaction", func(t *testing.T) {
		accountsPayload = defaultAccounts
		libsPayload = defaultLibs
		fulfillStatus = http.StatusPaymentRequired
		fulfillBody = `{"message":"积分不足 ` + apiKey + `"}`
		a := newAdapter()
		_, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:      "paid-slug",
			Title:     "Expensive",
			MediaType: "movie",
			TMDBID:    603,
			PanType:   "115",
		})
		if !errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
			t.Fatalf("expected ErrHDHiveInsufficientPoints, got %v", err)
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Fatalf("error leaked apiKey: %v", err)
		}
	})

	// 7. Only adult libraries (by name or isAdult:true) must fail closed.
	t.Run("fail closed when only adult libraries exist", func(t *testing.T) {
		accountsPayload = defaultAccounts
		libsPayload = `{"items":[
			{"id":"lib-r18-name","internalId":1,"libraryType":"movies","name":"麻豆"},
			{"id":"lib-r18-flag","internalId":2,"libraryType":"movies","name":"常规电影","isAdult":true},
			{"id":"lib-r18-mixed","internalId":3,"libraryType":"mixed","name":"综合","isAdult":true}
		]}`
		fulfillStatus = http.StatusOK
		fulfillBody = `{"ok":true,"data":{"summary":"should not happen"}}`
		lastFulfill = nil
		a := newAdapter()
		_, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:      "safe-movie",
			Title:     "Safe Movie",
			MediaType: "movie",
			TMDBID:    603,
			PanType:   "115",
		})
		if err == nil || lastFulfill != nil {
			t.Fatalf("expected fail-closed error when only adult libraries exist, got err=%v req=%+v", err, lastFulfill)
		}
	})

	// 8. Normalize panType="夸克" -> "quark" and do NOT pass 115 targetDirId to quark or share_115.
	t.Run("normalize quark panType and strip targetDirId for quark and share_115", func(t *testing.T) {
		accountsPayload = `{"items":[
			{"refKind":"v1","id":"acc-quark","panType":"quark","provider":"quark","name":"夸克主号","status":"ready","supportsTransfer":true},
			{"refKind":"share_115","id":"acc-share","panType":"115","provider":"share_115","name":"分享115","status":"ready","supportsTransfer":false,"supportsDirectShare":true}
		]}`
		libsPayload = defaultLibs
		fulfillStatus = http.StatusOK
		fulfillBody = `{"ok":true,"data":{"summary":"入库成功","deliveryMode":"transfer_full"}}`
		a := newAdapter()
		out, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:      "quark-slug",
			Title:     "Quark Movie",
			MediaType: "movie",
			TMDBID:    603,
			PanType:   "夸克",
			TargetCID: "115-dir-999",
		})
		if err != nil || out.AccountID != "acc-quark" {
			t.Fatalf("quark fulfill failed: out=%+v err=%v", out, err)
		}
		if lastFulfill["panType"] != "quark" {
			t.Fatalf("expected panType normalized to quark, got %+v", lastFulfill["panType"])
		}
		if _, hasDir := lastFulfill["targetDirId"]; hasDir {
			t.Fatalf("quark fulfill must not receive 115 targetDirId: %+v", lastFulfill)
		}

		fulfillBody = `{"ok":true,"data":{"summary":"分享成功","deliveryMode":"share_full"}}`
		out2, err := a.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{
			Slug:      "share-slug-dir",
			Title:     "Share Movie",
			MediaType: "movie",
			TMDBID:    603,
			PanType:   "115网盘",
			TargetCID: "115-dir-999",
		})
		if err != nil || out2.AccountID != "acc-share" {
			t.Fatalf("share_115 fulfill failed: out=%+v err=%v", out2, err)
		}
		if lastFulfill["panType"] != "115" || lastFulfill["deliveryMode"] != "share_full" {
			t.Fatalf("unexpected share_115 payload: %+v", lastFulfill)
		}
		if _, hasDir := lastFulfill["targetDirId"]; hasDir {
			t.Fatalf("share_115 fulfill must not receive targetDirId: %+v", lastFulfill)
		}
	})
}

func TestFBZHDHiveAdapterPointsUnknownAndEffectiveZero(t *testing.T) {
	var lastFulfill map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/resource-sources/accounts":
			_, _ = io.WriteString(w, `{"items":[{"refKind":"v1","id":"acc-v1","panType":"115","provider":"cloud115","name":"主115","status":"ready","supportsTransfer":true}]}`)
		case "/api/resource-sources/libraries":
			_, _ = io.WriteString(w, `{"items":[{"id":"lib-movie-ok","internalId":1,"libraryType":"movies","name":"电影"}]}`)
		case "/api/resource-sources/community.source.hdhive/search":
			_, _ = io.WriteString(w, `{
				"ok": true,
				"data": {
					"mediaType": "movie",
					"tmdbId": 603,
					"total": 2,
					"items": [
						{
							"slug": "slug-unknown-pts",
							"title": "Unknown Points",
							"isUnlocked": false,
							"panType": "115"
						},
						{
							"slug": "slug-free-quota",
							"title": "Weekly Free Quota",
							"unlockPoints": 5,
							"effectivePoints": 0,
							"isUnlocked": false,
							"panType": "115"
						}
					]
				}
			}`)
		case "/api/resource-sources/community.source.hdhive/fulfill":
			lastFulfill = nil
			_ = json.NewDecoder(r.Body).Decode(&lastFulfill)
			_, _ = io.WriteString(w, `{"ok":true,"data":{"summary":"ok"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := NewFBZHDHiveAdapter(emby.NewClient(srv.URL, "fbz-key", 0), nil)
	ctx := context.Background()
	items, err := adapter.Search(ctx, plugins.HDHiveSearchRequest{TMDBID: "603", MediaType: "movie"})
	if err != nil || len(items) != 2 {
		t.Fatalf("Search: items=%+v err=%v", items, err)
	}

	// 1. Unknown points -> unlock_points_known == false, raw unlock_points omitted, FulfillHDHive omits expectedPoints.
	unknown := items[0]
	if unknown.Raw["unlock_points_known"] != false {
		t.Fatalf("expected unlock_points_known=false, got %+v", unknown.Raw)
	}
	if _, has := unknown.Raw["unlock_points"]; has {
		t.Fatalf("expected unlock_points omitted when unknown, got %+v", unknown.Raw)
	}
	if _, has := unknown.Raw["effective_points"]; has {
		t.Fatalf("expected effective_points omitted when unknown, got %+v", unknown.Raw)
	}
	if _, err := adapter.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{Slug: "slug-unknown-pts"}); err != nil {
		t.Fatalf("FulfillHDHive unknown points: %v", err)
	}
	if _, hasExp := lastFulfill["expectedPoints"]; hasExp {
		t.Fatalf("expected expectedPoints omitted for unknown points slug, got %+v", lastFulfill)
	}

	// 2. Locked item with effectivePoints=0 and unlockPoints=5 -> PointsCost==0, raw["unlock_points"]==0, cached effectivePoints=0.
	freeQuota := items[1]
	if freeQuota.PointsCost != 0 || freeQuota.Raw["unlock_points"] != 0 || freeQuota.Raw["effective_points"] != 0 || freeQuota.Raw["unlock_points_known"] != true {
		t.Fatalf("expected effectivePoints=0 to win over unlockPoints=5: cost=%d raw=%+v", freeQuota.PointsCost, freeQuota.Raw)
	}
	if _, err := adapter.FulfillHDHive(ctx, plugins.HDHiveFBZFulfillRequest{Slug: "slug-free-quota"}); err != nil {
		t.Fatalf("FulfillHDHive free quota: %v", err)
	}
	if lastFulfill["expectedPoints"] != float64(0) {
		t.Fatalf("expected cached expectedPoints=0, got %+v", lastFulfill)
	}
}

func TestFBZHDHiveAdapterRealV102SearchAndUnlock(t *testing.T) {
	var unlockMode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/resource-sources/community.source.hdhive/search":
			// Real community.source.hdhive v1.0.2 shape: string tmdbId + nullable fields + sharer + panLabel + tags.
			_, _ = io.WriteString(w, `{
				"ok": true,
				"data": {
					"mediaType": "movie",
					"tmdbId": "550",
					"total": 2,
					"panCounts": {"115": 1, "123": 1},
					"items": [
						{
							"slug": "real-115-slug",
							"title": "搏击俱乐部 4K Remux",
							"panType": "115",
							"panLabel": "115网盘",
							"panTone": "emerald",
							"panHint": "支持转存",
							"supportedByFbz": true,
							"supportedDeliveryModes": ["transfer_full"],
							"canPreviewFiles": true,
							"shareSize": "58.2 GB",
							"unlockPoints": 3,
							"effectivePoints": 3,
							"isUnlocked": false,
							"isOfficial": true,
							"validateStatus": "valid",
							"statusBadge": {"label": "有效", "tone": "emerald"},
							"validateMessage": null,
							"lastValidatedAt": null,
							"unlockedUsersCount": 42,
							"remark": "国英双语中字",
							"mediaUrl": "https://re0.me/resource/115/real-115-slug",
							"sharer": {"username": "cinema_master", "nickname": "影迷"},
							"createdAt": "2026-12-20T00:00:00Z",
							"updatedAt": null,
							"tags": [
								{"category": "resolution", "label": "2160p", "tone": "blue"},
								{"category": "source", "label": "REMUX", "tone": "violet"},
								{"category": "codec", "label": "HEVC", "tone": "slate"}
							],
							"score": 399
						},
						{
							"slug": "real-nullable-slug",
							"title": "搏击俱乐部 1080p",
							"panType": "123",
							"panLabel": "123云盘",
							"panTone": "indigo",
							"panHint": "暂不支持直转",
							"supportedByFbz": false,
							"supportedDeliveryModes": [],
							"canPreviewFiles": false,
							"shareSize": null,
							"unlockPoints": 0,
							"effectivePoints": 0,
							"isUnlocked": false,
							"isOfficial": false,
							"validateStatus": "pending",
							"statusBadge": {"label": "待校验", "tone": "muted"},
							"validateMessage": null,
							"lastValidatedAt": null,
							"unlockedUsersCount": 0,
							"remark": null,
							"mediaUrl": null,
							"sharer": null,
							"createdAt": null,
							"updatedAt": null,
							"tags": [],
							"score": 120
						}
					]
				}
			}`)
		case "/api/resource-sources/community.source.hdhive/unlock":
			switch unlockMode {
			case "115_with_code":
				_, _ = io.WriteString(w, `{"ok":true,"data":{"url":"https://115cdn.com/s/sw987654","accessCode":"xy99","fullUrl":"","alreadyOwned":false}}`)
			case "115_unwrapped_owned":
				_, _ = io.WriteString(w, `{"url":"https://115cdn.com/s/sw111222","accessCode":"ab12","fullUrl":"https://115cdn.com/s/sw111222?password=ab12","alreadyOwned":true}`)
			case "magnet":
				_, _ = io.WriteString(w, `{"ok":true,"data":{"url":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567","accessCode":"","fullUrl":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567","alreadyOwned":false}}`)
			case "402":
				w.WriteHeader(http.StatusPaymentRequired)
				_, _ = io.WriteString(w, `{"ok":false,"code":"INSUFFICIENT_POINTS","message":"积分不足"}`)
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	adapter := NewFBZHDHiveAdapter(emby.NewClient(srv.URL, "fbz-key", 0), nil)
	ctx := context.Background()

	items, err := adapter.Search(ctx, plugins.HDHiveSearchRequest{TMDBID: "550", MediaType: "movie"})
	if err != nil {
		t.Fatalf("Search with string tmdbId failed: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	first := items[0]
	if first.Slug != "real-115-slug" || first.Size != "58.2 GB" || first.PointsCost != 3 ||
		first.Raw["pan_type"] != "115" || first.Raw["pan_label"] != "115网盘" || first.Raw["unlocked_users_count"] != 42 {
		t.Fatalf("unexpected mapped v1.0.2 item 0: %+v", first)
	}
	if user, ok := first.Raw["user"].(map[string]any); !ok || user["username"] != "cinema_master" {
		t.Fatalf("expected sharer mapped to user: %+v", first.Raw["user"])
	}
	if _, hasScore := first.Raw["score"]; hasScore || first.Raw["fbz_score"] != float64(399) {
		t.Fatalf("score must be moved to fbz_score: %+v", first.Raw)
	}
	second := items[1]
	if second.Slug != "real-nullable-slug" || second.Size != "" || second.Raw["pan_type"] != "123" ||
		second.Raw["pan_label"] != "123云盘" || second.Raw["validate_status"] != "" || second.Raw["fbz_validate_status"] != "pending" {
		t.Fatalf("unexpected mapped nullable v1.0.2 item 1: %+v", second)
	}

	// Unlock 115 share link appends accessCode when fullUrl is empty.
	unlockMode = "115_with_code"
	out1, err := adapter.Unlock(ctx, plugins.HDHiveUnlockRequest{Slug: "real-115-slug"})
	if err != nil {
		t.Fatalf("Unlock 115_with_code: %v", err)
	}
	if !out1.Success || out1.ShareURL != "https://115cdn.com/s/sw987654?password=xy99" || out1.AccessCode != "xy99" || out1.AlreadyOwned {
		t.Fatalf("unexpected unlock 115 outcome: %+v", out1)
	}

	// Unlock unwrapped alreadyOwned 115 share link.
	unlockMode = "115_unwrapped_owned"
	out2, err := adapter.Unlock(ctx, plugins.HDHiveUnlockRequest{Slug: "real-115-slug"})
	if err != nil {
		t.Fatalf("Unlock 115_unwrapped_owned: %v", err)
	}
	if !out2.Success || out2.ShareURL != "https://115cdn.com/s/sw111222?password=ab12" || !out2.AlreadyOwned {
		t.Fatalf("unexpected unwrapped unlock outcome: %+v", out2)
	}

	// Unlock magnet link stays intact without rejecting non-http scheme.
	unlockMode = "magnet"
	out3, err := adapter.Unlock(ctx, plugins.HDHiveUnlockRequest{Slug: "magnet-slug"})
	if err != nil {
		t.Fatalf("Unlock magnet: %v", err)
	}
	if !out3.Success || !strings.HasPrefix(out3.ShareURL, "magnet:?xt=urn:btih:") {
		t.Fatalf("unexpected magnet unlock outcome: %+v", out3)
	}

	// Unlock HTTP 402 wraps ErrHDHiveInsufficientPoints.
	unlockMode = "402"
	if _, err := adapter.Unlock(ctx, plugins.HDHiveUnlockRequest{Slug: "paid-slug"}); !errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
		t.Fatalf("expected ErrHDHiveInsufficientPoints, got %v", err)
	}
}
