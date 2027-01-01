package emby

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
)

func TestFBZResourceSourceEndpointsAndTypes(t *testing.T) {
	const token = "fixture-fbz-secret-token"
	var sawSearchTMDBNumber atomic.Bool
	var sawFulfillReq atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != token || r.URL.RawQuery != "" {
			t.Errorf("expected header-only X-Emby-Token auth, got token=%q query=%q", r.Header.Get("X-Emby-Token"), r.URL.RawQuery)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/providers":
			_, _ = io.WriteString(w, `{"items":[{"pluginId":"community.source.hdhive","name":"HDHive (RE:0)","version":"1.0.2","description":"desc","handler":"hdhive"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/accounts":
			_, _ = io.WriteString(w, `{"items":[{"refKind":"v1","id":"acc-1","panType":"115","provider":"cloud115","name":"主115","status":"ready","ownership":"owner","supportsTransfer":true,"supportsUnpackTransfer":true,"supportsDirectShare":false,"supportsEd2kOffline":true}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/resource-sources/libraries":
			_, _ = io.WriteString(w, `{"items":[{"id":"lib-uuid-1","internalId":1,"libraryType":"movies","name":"电影库"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/auth/status":
			_, _ = io.WriteString(w, `{"data":{"bound":true,"connected":true,"bridgeReady":true,"status":"active","hdhiveUserId":42,"hdhiveUsername":"alice","hdhiveNickname":"Alice"},"todayPointsSpent":5}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/account/me":
			_, _ = io.WriteString(w, `{"ok":true,"data":{"id":42,"username":"alice","nickname":"Alice","points":120,"signin_days_total":15,"share_num":3,"level":"L2","is_vip":true,"is_forever_vip":false,"is_blocked":false,"checked_in_today":true,"weekly_free_quota":10,"weekly_free_quota_remaining":7,"weekly_free_quota_unlimited":false,"bonus_quota":2}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/account/checkin":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["isGambler"] != true {
				t.Errorf("expected isGambler=true, got %+v", body)
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"points_earned":8,"message":"签到成功"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/search":
			raw, _ := io.ReadAll(r.Body)
			// Verify tmdbId is serialized strictly as a JSON number, NOT a string.
			var check map[string]json.RawMessage
			if err := json.Unmarshal(raw, &check); err != nil {
				t.Errorf("decode search req: %v", err)
			}
			if string(check["tmdbId"]) == "12345" && string(check["mediaType"]) == `"tv"` {
				sawSearchTMDBNumber.Store(true)
			} else {
				t.Errorf("expected JSON integer tmdbId=12345 & mediaType=tv, got raw=%s", string(raw))
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"mediaType":"tv","tmdbId":12345,"total":1,"panCounts":{"115":1},"items":[{"slug":"slug-1","title":"Test Show","score":371,"unlockPoints":5}]}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/resource-sources/community.source.hdhive/fulfill":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["slug"] == "slug-1" && body["targetLibraryId"] == "lib-uuid-1" && body["deliveryMode"] == "transfer_missing" {
				sawFulfillReq.Store(true)
			}
			_, _ = io.WriteString(w, `{"ok":true,"data":{"summary":"已转存并入库","jobId":"job-99","deliveryMode":"transfer_missing","pointsCost":5,"alreadyOwned":false}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// BaseURL includes /emby suffix; FBZ calls must strip /emby to hit native root.
	c, err := NewClientWithOptions(Options{BaseURL: srv.URL + "/emby", APIKey: token})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	providers, err := c.FBZResourceSourceProviders(ctx)
	if err != nil || len(providers) != 1 || providers[0].PluginID != DefaultFBZHDHivePluginID {
		t.Fatalf("providers: %+v, %v", providers, err)
	}

	accounts, err := c.FBZResourceSourceAccounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].RefKind != "v1" || !accounts[0].SupportsUnpackTransfer {
		t.Fatalf("accounts: %+v, %v", accounts, err)
	}

	libs, err := c.FBZResourceSourceLibraries(ctx)
	if err != nil || len(libs) != 1 || libs[0].ID != "lib-uuid-1" || libs[0].LibraryType != "movies" {
		t.Fatalf("libraries: %+v, %v", libs, err)
	}

	status, err := c.FBZResourceSourceAuthStatus(ctx, DefaultFBZHDHivePluginID)
	if err != nil || !status.Bound || !status.Connected || status.TodayPointsSpent != 5 || status.HDHiveUserID != "42" {
		t.Fatalf("auth status: %+v, %v", status, err)
	}

	me, err := c.FBZResourceSourceAccountMe(ctx, DefaultFBZHDHivePluginID)
	if err != nil || me.Username != "alice" || me.Points == nil || *me.Points != 120 || me.IsVIP == nil || !*me.IsVIP {
		t.Fatalf("account me: %+v, %v", me, err)
	}

	checkin, err := c.FBZResourceSourceCheckin(ctx, DefaultFBZHDHivePluginID, true)
	if err != nil || !checkin.OK || checkin.PointsEarned != 8 {
		t.Fatalf("checkin: %+v, %v", checkin, err)
	}

	search, err := c.FBZResourceSourceSearch(ctx, DefaultFBZHDHivePluginID, "tv", 12345)
	if err != nil || !sawSearchTMDBNumber.Load() || len(search.Items) != 1 || search.Total != 1 {
		t.Fatalf("search: %+v, %v, sawNumber=%v", search, err, sawSearchTMDBNumber.Load())
	}

	pts := 5
	fulfill, err := c.FBZResourceSourceFulfill(ctx, DefaultFBZHDHivePluginID, FBZResourceSourceFulfillRequest{
		MediaType:        "tv",
		TMDBID:           12345,
		Title:            "Test Show",
		Slug:             "slug-1",
		PanType:          "115",
		ExpectedPoints:   &pts,
		DeliveryMode:     "transfer_missing",
		AccountRefKind:   "v1",
		AccountID:        "acc-1",
		AccountProvider:  "cloud115",
		TargetLibraryID:  "lib-uuid-1",
		SelectedEpisodes: []string{"S01E05"},
	})
	if err != nil || !sawFulfillReq.Load() || !fulfill.Success || fulfill.JobID != "job-99" || fulfill.PointsCost != 5 {
		t.Fatalf("fulfill: %+v, %v", fulfill, err)
	}
}

func TestFBZResourceSourceValidationNoRedirectAndRedaction(t *testing.T) {
	const token = "super-secret-fbz-api-key-999"

	// Plugin ID validation.
	for _, bad := range []string{"../evil", "a/b", "plugin id", "bad?q=1", strings.Repeat("a", 65)} {
		if ValidFBZResourceSourcePluginID(bad) {
			t.Fatalf("expected invalid plugin ID %q to fail", bad)
		}
		c := NewClient("http://127.0.0.1:9", token, 0)
		if _, err := c.FBZResourceSourceAuthStatus(context.Background(), bad); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("plugin ID %q expected ErrInvalidArgument, got %v", bad, err)
		}
	}

	// No-redirect guard: must never follow 307/302 and forward X-Emby-Token.
	t.Run("no redirect", func(t *testing.T) {
		var redirected atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/leak" {
				redirected.Add(1)
				return
			}
			http.Redirect(w, r, "/leak", http.StatusTemporaryRedirect)
		}))
		defer srv.Close()
		c := NewClient(srv.URL, token, 0)
		_, err := c.FBZResourceSourceProviders(context.Background())
		if err == nil || redirected.Load() != 0 {
			t.Fatalf("expected redirect blocked, err=%v redirects=%d", err, redirected.Load())
		}
	})

	// Secret redaction in error strings.
	t.Run("redact api key", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"boom `+token+` token=abc123secret"}`)
		}))
		defer srv.Close()
		c := NewClient(srv.URL, token, 0)
		_, err := c.FBZResourceSourceProviders(context.Background())
		if err == nil || strings.Contains(err.Error(), token) {
			t.Fatalf("expected redacted error without apiKey, got %v", err)
		}
	})
}

func TestFBZResourceSourceInsufficientPointsDetection(t *testing.T) {
	for _, tc := range []struct {
		name             string
		status           int
		body             string
		wantInsufficient bool
	}{
		{"http 402", http.StatusPaymentRequired, `{"message":"payment required"}`, true},
		{"http 400 code insufficient_points", http.StatusBadRequest, `{"code":"INSUFFICIENT_POINTS","message":"积分不足"}`, true},
		{"http 200 ok false zh", http.StatusOK, `{"ok":false,"message":"余额不足，无法解锁"}`, true},
		{"http 200 nested data ok false", http.StatusOK, `{"ok":true,"data":{"ok":false,"message":"上游处理失败"}}`, false},
		{"http 200 nested data success false", http.StatusOK, `{"ok":true,"data":{"success":false,"message":"转存未成功"}}`, false},
		{"http 200 nested data error string", http.StatusOK, `{"ok":true,"data":{"error":"storage offline"}}`, false},
		{"http 200 nested data error map", http.StatusOK, `{"ok":true,"data":{"error":{"code":"UPSTREAM_ERR","message":"bad gateway"}}}`, false},
		{"http 200 nested data insufficient points", http.StatusOK, `{"ok":true,"data":{"ok":false,"code":"INSUFFICIENT_POINTS","message":"积分不足"}}`, true},
		{"http 200 nested data error map insufficient points", http.StatusOK, `{"ok":true,"data":{"error":{"code":"INSUFFICIENT_POINTS","message":"余额不足"}}}`, true},
		{"http 502 unrelated title", http.StatusBadGateway, `{"title":"积分不足","error":"upstream timeout"}`, false},
		{"http 502 truncated json", http.StatusBadGateway, `{"title":"积分不足","note":"trunc`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := NewClient(srv.URL, "token", 0)
			_, err := c.FBZResourceSourceFulfill(context.Background(), DefaultFBZHDHivePluginID, FBZResourceSourceFulfillRequest{
				MediaType:       "movie",
				TMDBID:          100,
				Title:           "Test",
				Slug:            "slug-paid",
				PanType:         "115",
				DeliveryMode:    "transfer_full",
				AccountRefKind:  "v1",
				AccountID:       "acc-1",
				AccountProvider: "cloud115",
				TargetLibraryID: "lib-1",
			})
			if err == nil {
				t.Fatal("expected error")
			}
			got := IsFBZInsufficientPointsError(err)
			if got != tc.wantInsufficient {
				t.Fatalf("IsFBZInsufficientPointsError(%v) = %v, want %v", err, got, tc.wantInsufficient)
			}
		})
	}
}

func TestFBZResourceSourceSearchRealV102ContractAndEnvelopes(t *testing.T) {
	// Mirrors real NAS community.source.hdhive v1.0.2 server.mjs / tagging.mjs output:
	// string tmdbId ("550"), panCounts, and nullable item fields.
	const realV102Item = `{
		"slug": "hdhive-real-115-slug",
		"title": "Fight Club 1999 2160p UHD BluRay REMUX HEVC",
		"panType": "115",
		"panLabel": "115网盘",
		"panTone": "emerald",
		"panHint": "支持转存与直连",
		"supportedByFbz": true,
		"supportedDeliveryModes": ["transfer_full", "share_full"],
		"canPreviewFiles": true,
		"shareSize": null,
		"unlockPoints": 5,
		"effectivePoints": 5,
		"isUnlocked": false,
		"isOfficial": true,
		"validateStatus": "pending",
		"statusBadge": {"label": "待校验", "tone": "muted"},
		"validateMessage": null,
		"lastValidatedAt": null,
		"unlockedUsersCount": 18,
		"remark": null,
		"mediaUrl": null,
		"sharer": null,
		"createdAt": null,
		"updatedAt": null,
		"tags": [
			{"category": "resolution", "label": "2160p", "tone": "blue"},
			{"category": "source", "label": "REMUX", "tone": "violet"},
			{"category": "hdr", "label": "HDR10", "tone": "amber"}
		],
		"score": 412
	}`

	cases := []struct {
		name      string
		body      string
		wantTMDB  int64
		wantTotal int
		wantErr   bool
	}{
		{
			name:      "wrapped ok+data with string tmdbId and nullable fields",
			body:      `{"ok":true,"data":{"mediaType":"movie","tmdbId":"550","total":1,"panCounts":{"115":1,"123":0},"items":[` + realV102Item + `]}}`,
			wantTMDB:  550,
			wantTotal: 1,
		},
		{
			name:      "wrapped data-only with string tmdbId",
			body:      `{"data":{"mediaType":"tv","tmdbId":"95396","total":1,"panCounts":{"115":1},"items":[` + realV102Item + `]}}`,
			wantTMDB:  95396,
			wantTotal: 1,
		},
		{
			name:      "unwrapped direct object with string tmdbId",
			body:      `{"mediaType":"movie","tmdbId":"550","total":1,"panCounts":{"115":1},"items":[` + realV102Item + `]}`,
			wantTMDB:  550,
			wantTotal: 1,
		},
		{
			name:      "wrapped with numeric tmdbId and null panCounts",
			body:      `{"ok":true,"data":{"mediaType":"movie","tmdbId":550,"panCounts":null,"items":[` + realV102Item + `]}}`,
			wantTMDB:  550,
			wantTotal: 1,
		},
		{
			name:    "wrapped null data rejected",
			body:    `{"ok":true,"data":null}`,
			wantErr: true,
		},
		{
			name:    "unrelated object rejected",
			body:    `{"foo":"bar"}`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/resource-sources/community.source.hdhive/search" {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			c := NewClient(srv.URL, "token", 0)
			res, err := c.FBZResourceSourceSearch(context.Background(), DefaultFBZHDHivePluginID, "movie", 550)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "FBZ 资源源搜索响应格式无效") {
					t.Fatalf("expected format error, got res=%+v err=%v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.TMDBID != tc.wantTMDB || res.Total != tc.wantTotal || len(res.Items) != 1 {
				t.Fatalf("unexpected search result: %+v", res)
			}
			if res.Items[0]["slug"] != "hdhive-real-115-slug" || res.Items[0]["panLabel"] != "115网盘" {
				t.Fatalf("unexpected item payload: %+v", res.Items[0])
			}
		})
	}
}

func TestFBZResourceSourceUnlockWrappedAndUnwrapped(t *testing.T) {
	cases := []struct {
		name             string
		status           int
		body             string
		wantURL          string
		wantFullURL      string
		wantCode         string
		wantAlreadyOwned bool
		wantErr          bool
		wantInsufficient bool
	}{
		{
			name:             "wrapped 115 share with accessCode",
			status:           http.StatusOK,
			body:             `{"ok":true,"data":{"url":"https://115cdn.com/s/sw123456","accessCode":"ab12","fullUrl":"https://115cdn.com/s/sw123456?password=ab12","alreadyOwned":false}}`,
			wantURL:          "https://115cdn.com/s/sw123456",
			wantFullURL:      "https://115cdn.com/s/sw123456?password=ab12",
			wantCode:         "ab12",
			wantAlreadyOwned: false,
		},
		{
			name:             "unwrapped 115 share alreadyOwned",
			status:           http.StatusOK,
			body:             `{"url":"https://115cdn.com/s/sw999999","accessCode":"cd34","fullUrl":"https://115cdn.com/s/sw999999?password=cd34","alreadyOwned":true}`,
			wantURL:          "https://115cdn.com/s/sw999999",
			wantFullURL:      "https://115cdn.com/s/sw999999?password=cd34",
			wantCode:         "cd34",
			wantAlreadyOwned: true,
		},
		{
			name:        "wrapped magnet link",
			status:      http.StatusOK,
			body:        `{"ok":true,"data":{"url":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567","accessCode":"","fullUrl":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567","alreadyOwned":false}}`,
			wantURL:     "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
			wantFullURL: "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		},
		{
			name:             "http 402 insufficient points",
			status:           http.StatusPaymentRequired,
			body:             `{"ok":false,"code":"INSUFFICIENT_POINTS","message":"积分不足"}`,
			wantErr:          true,
			wantInsufficient: true,
		},
		{
			name:    "missing url rejected",
			status:  http.StatusOK,
			body:    `{"ok":true,"data":{"accessCode":"ab12"}}`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotSlug string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/api/resource-sources/community.source.hdhive/unlock" {
					http.NotFound(w, r)
					return
				}
				var body map[string]string
				_ = json.NewDecoder(r.Body).Decode(&body)
				gotSlug = body["slug"]
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			c := NewClient(srv.URL, "token", 0)
			res, err := c.FBZResourceSourceUnlock(context.Background(), DefaultFBZHDHivePluginID, "slug-test-1")
			if gotSlug != "slug-test-1" {
				t.Fatalf("expected slug=slug-test-1, got %q", gotSlug)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				if IsFBZInsufficientPointsError(err) != tc.wantInsufficient {
					t.Fatalf("IsFBZInsufficientPointsError(%v) = %v, want %v", err, IsFBZInsufficientPointsError(err), tc.wantInsufficient)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.URL != tc.wantURL || res.FullURL != tc.wantFullURL || res.AccessCode != tc.wantCode || res.AlreadyOwned != tc.wantAlreadyOwned {
				t.Fatalf("unexpected unlock result: %+v", res)
			}
		})
	}
}

func TestFBZResourceSourceSubscriptionsCRUDAndFlexibleTypes(t *testing.T) {
	const token = "fbz-sub-secret-token-777"

	// 1. ID validation
	for _, good := range []string{"sub-1", "sub_2:abc.def", "12345"} {
		if !ValidFBZResourceSubscriptionID(good) {
			t.Fatalf("expected valid subscription ID %q", good)
		}
	}
	for _, bad := range []string{"", ".", "..", "a..b", "../x", "a/b", "bad id", "bad?q=1", strings.Repeat("a", 129)} {
		if ValidFBZResourceSubscriptionID(bad) {
			t.Fatalf("expected invalid subscription ID %q to be rejected", bad)
		}
		c := NewClient("http://127.0.0.1:9", token, 0)
		if _, err := c.FBZResourceSourcePatchSubscription(context.Background(), bad, FBZResourceSubscriptionPatch{}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("patch bad ID %q expected ErrInvalidArgument, got %v", bad, err)
		}
		if err := c.FBZResourceSourceDeleteSubscription(context.Background(), bad); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("delete bad ID %q expected ErrInvalidArgument, got %v", bad, err)
		}
	}

	// 2. List envelopes + flexible FBZInt64 & FBZTargetEpisode + redaction
	sampleItem := `{
		"id":"sub-101",
		"pluginId":"community.source.hdhive",
		"mediaType":"tv",
		"tmdbId":"1891953",
		"seriesId":42,
		"requestId":"req-9",
		"title":"测试剧集 ` + token + `",
		"enabled":true,
		"autoUnlock":true,
		"deliveryMode":"transfer_missing",
		"landingMode":"inbox",
		"targetDirId":"dir-1",
		"targetDirName":"目录 ` + token + `",
		"targetLibraryId":7,
		"targetSeasons":[1,2],
		"targetEpisodes":[{"seasonNumber":1,"episodeNumber":5},{"season":2,"episode":3},"S03E08",12],
		"preferredPanTypes":["115"],
		"checkIntervalMinutes":30,
		"lastStatus":"idle",
		"lastMessage":"ok token=abc123secret",
		"lastCheckedAt":"2026-12-30T10:00:00Z",
		"nextCheckAt":"2026-12-30T10:30:00Z",
		"createdAt":"2026-12-30T09:00:00Z"
	}`
	listEnvelopes := []struct {
		name string
		body string
	}{
		{"items envelope", `{"items":[` + sampleItem + `]}`},
		{"data.items envelope", `{"ok":true,"data":{"items":[` + sampleItem + `]}}`},
		{"bare array", `[` + sampleItem + `]`},
	}
	for _, tc := range listEnvelopes {
		t.Run("list "+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/resource-sources/subscriptions" {
					http.NotFound(w, r)
					return
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			c := NewClient(srv.URL+"/emby", token, 0)
			items, err := c.FBZResourceSourceListSubscriptions(context.Background())
			if err != nil {
				t.Fatalf("list failed: %v", err)
			}
			if len(items) != 1 {
				t.Fatalf("expected 1 item, got %d", len(items))
			}
			it := items[0]
			if it.ID != "sub-101" || it.TMDBID != 1891953 || it.SeriesID != "42" || it.RequestID != "req-9" || it.TargetLibraryID != "7" {
				t.Fatalf("unexpected decoded subscription: %+v", it)
			}
			if len(it.TargetEpisodes) != 4 ||
				it.TargetEpisodes[0] != (FBZTargetEpisode{Season: 1, Episode: 5}) ||
				it.TargetEpisodes[1] != (FBZTargetEpisode{Season: 2, Episode: 3}) ||
				it.TargetEpisodes[2] != (FBZTargetEpisode{Season: 3, Episode: 8}) ||
				it.TargetEpisodes[3] != (FBZTargetEpisode{Season: 0, Episode: 12}) {
				t.Fatalf("unexpected targetEpisodes: %+v", it.TargetEpisodes)
			}
			if strings.Contains(it.Title, token) || strings.Contains(it.TargetDirName, token) || strings.Contains(it.LastMessage, "abc123secret") {
				t.Fatalf("expected redacted fields, got title=%q dir=%q msg=%q", it.Title, it.TargetDirName, it.LastMessage)
			}
		})
	}

	// 3. Patch envelopes (item / data / direct) & 404 mapping
	patchBodies := []struct {
		name string
		body string
	}{
		{"item envelope", `{"item":{"id":"sub-101","tmdbId":1891953,"title":"T","enabled":false,"autoUnlock":true}}`},
		{"data envelope", `{"ok":true,"data":{"id":"sub-101","tmdbId":1891953,"title":"T","enabled":false,"autoUnlock":true}}`},
		{"direct object", `{"id":"sub-101","tmdbId":1891953,"title":"T","enabled":false,"autoUnlock":true}`},
	}
	for _, tc := range patchBodies {
		t.Run("patch "+tc.name, func(t *testing.T) {
			var gotEnabled any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPatch || r.URL.Path != "/api/resource-sources/subscriptions/sub-101" {
					http.NotFound(w, r)
					return
				}
				var body map[string]any
				_ = json.NewDecoder(r.Body).Decode(&body)
				gotEnabled = body["enabled"]
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			c := NewClient(srv.URL, token, 0)
			f := false
			res, err := c.FBZResourceSourcePatchSubscription(context.Background(), "sub-101", FBZResourceSubscriptionPatch{Enabled: &f})
			if err != nil {
				t.Fatalf("patch failed: %v", err)
			}
			if gotEnabled != false || res.ID != "sub-101" || res.Enabled != false || res.TMDBID != 1891953 {
				t.Fatalf("unexpected patch result: gotEnabled=%v res=%+v", gotEnabled, res)
			}
		})
	}

	// 4. Delete 204 empty body, 200 JSON envelope, and 404 error mapping
	t.Run("delete and 404 mapping", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodDelete && r.URL.Path == "/api/resource-sources/subscriptions/sub-204":
				w.WriteHeader(http.StatusNoContent)
			case r.Method == http.MethodDelete && r.URL.Path == "/api/resource-sources/subscriptions/sub-200":
				_, _ = io.WriteString(w, `{"ok":true}`)
			case r.Method == http.MethodDelete && r.URL.Path == "/api/resource-sources/subscriptions/sub-404":
				http.NotFound(w, r)
			case r.Method == http.MethodPatch && r.URL.Path == "/api/resource-sources/subscriptions/sub-404":
				http.NotFound(w, r)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		c := NewClient(srv.URL, token, 0)
		if err := c.FBZResourceSourceDeleteSubscription(context.Background(), "sub-204"); err != nil {
			t.Fatalf("delete 204 failed: %v", err)
		}
		if err := c.FBZResourceSourceDeleteSubscription(context.Background(), "sub-200"); err != nil {
			t.Fatalf("delete 200 failed: %v", err)
		}
		if err := c.FBZResourceSourceDeleteSubscription(context.Background(), "sub-404"); !IsFBZResourceSourceNotFound(err) {
			t.Fatalf("delete 404 expected IsFBZResourceSourceNotFound, got %v", err)
		}
		f := false
		if _, err := c.FBZResourceSourcePatchSubscription(context.Background(), "sub-404", FBZResourceSubscriptionPatch{Enabled: &f}); !IsFBZResourceSourceNotFound(err) {
			t.Fatalf("patch 404 expected IsFBZResourceSourceNotFound, got %v", err)
		}
	})

	// 5. Explicit null items, numeric id, snake_case targetEpisodes, and invalid object rejection
	t.Run("null items numeric id and snake_case episode", func(t *testing.T) {
		nullBodies := []struct {
			name string
			body string
		}{
			{"top-level items null", `{"items":null}`},
			{"nested data.items null", `{"ok":true,"data":{"items":null}}`},
		}
		for _, tc := range nullBodies {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, tc.body)
				}))
				defer srv.Close()
				c := NewClient(srv.URL, token, 0)
				items, err := c.FBZResourceSourceListSubscriptions(context.Background())
				if err != nil {
					t.Fatalf("expected nil error for %s, got %v", tc.name, err)
				}
				if items == nil || len(items) != 0 {
					t.Fatalf("expected empty non-nil slice for %s, got %#v", tc.name, items)
				}
			})
		}

		t.Run("missing items and data still rejected", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			defer srv.Close()
			c := NewClient(srv.URL, token, 0)
			if _, err := c.FBZResourceSourceListSubscriptions(context.Background()); err == nil {
				t.Fatal("expected format error for object without items/data")
			}
		})

		t.Run("numeric id and snake_case targetEpisodes", func(t *testing.T) {
			body := `{"items":[{"id":12345,"tmdbId":999,"title":"Numeric","enabled":true,"targetEpisodes":[{"season_number":2,"episode_number":6}]}]}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()
			c := NewClient(srv.URL, token, 0)
			items, err := c.FBZResourceSourceListSubscriptions(context.Background())
			if err != nil {
				t.Fatalf("list failed: %v", err)
			}
			if len(items) != 1 {
				t.Fatalf("expected 1 item, got %d", len(items))
			}
			if items[0].ID != FBZID("12345") {
				t.Fatalf("expected ID FBZID(12345), got %q", items[0].ID)
			}
			if len(items[0].TargetEpisodes) != 1 || items[0].TargetEpisodes[0] != (FBZTargetEpisode{Season: 2, Episode: 6}) {
				t.Fatalf("expected snake_case target episode {2,6}, got %+v", items[0].TargetEpisodes)
			}
		})
	})
}

func TestFBZPreviewFileFlagsSelectedFilesAndPreSubmitValidationError(t *testing.T) {
	// 1. PreviewFile unmarshaling: camelCase, snake_case, and omitted/null -> nil.
	var camel FBZResourceSourcePreviewFile
	if err := json.Unmarshal([]byte(`{"fileId":"f1","name":"Show.S02E01.2160p.mkv","path":"/S2/Show.S02E01.2160p.mkv","size":2048,"sha1":"abc","episodes":["S02E01"],"isVideo":true,"matchesMissing":false}`), &camel); err != nil {
		t.Fatalf("unmarshal camelCase: %v", err)
	}
	if camel.IsVideo == nil || !*camel.IsVideo || camel.MatchesMissing == nil || *camel.MatchesMissing {
		t.Fatalf("unexpected camelCase flags: isVideo=%v matchesMissing=%v", camel.IsVideo, camel.MatchesMissing)
	}

	var snake FBZResourceSourcePreviewFile
	if err := json.Unmarshal([]byte(`{"file_id":"f2","name":"sample.nfo","size":"128","is_video":false,"matches_missing":true}`), &snake); err != nil {
		t.Fatalf("unmarshal snake_case: %v", err)
	}
	if snake.IsVideo == nil || *snake.IsVideo || snake.MatchesMissing == nil || !*snake.MatchesMissing {
		t.Fatalf("unexpected snake_case flags: isVideo=%v matchesMissing=%v", snake.IsVideo, snake.MatchesMissing)
	}

	var omitted FBZResourceSourcePreviewFile
	if err := json.Unmarshal([]byte(`{"fileId":"f3","name":"ep.mkv","size":512,"matchesMissing":null}`), &omitted); err != nil {
		t.Fatalf("unmarshal omitted: %v", err)
	}
	if omitted.IsVideo != nil || omitted.MatchesMissing != nil {
		t.Fatalf("expected nil pointers when omitted/null, got isVideo=%v matchesMissing=%v", omitted.IsVideo, omitted.MatchesMissing)
	}

	// 2. FulfillRequest selectedFiles serialization and omitempty behavior.
	withFiles, err := json.Marshal(FBZResourceSourceFulfillRequest{
		Slug:         "s1",
		DeliveryMode: "transfer_missing",
		SelectedFiles: []FBZResourceSourceSelectedFile{
			{FileID: "f1", Name: "Show.S02E01.mkv", Path: "/S2/Show.S02E01.mkv", Size: 2048, SHA1: "abc", Episodes: []string{"S02E01"}},
		},
	})
	if err != nil {
		t.Fatalf("marshal with selectedFiles: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(withFiles, &decoded); err != nil {
		t.Fatalf("decode marshaled req: %v", err)
	}
	sfList, ok := decoded["selectedFiles"].([]any)
	if !ok || len(sfList) != 1 {
		t.Fatalf("expected selectedFiles length 1, got %#v", decoded["selectedFiles"])
	}
	sf0 := sfList[0].(map[string]any)
	if sf0["fileId"] != "f1" || sf0["name"] != "Show.S02E01.mkv" || sf0["path"] != "/S2/Show.S02E01.mkv" || sf0["size"] != float64(2048) || sf0["sha1"] != "abc" {
		t.Fatalf("unexpected selectedFiles[0]: %+v", sf0)
	}

	withoutFiles, err := json.Marshal(FBZResourceSourceFulfillRequest{Slug: "s1", DeliveryMode: "transfer_full"})
	if err != nil {
		t.Fatalf("marshal without selectedFiles: %v", err)
	}
	if strings.Contains(string(withoutFiles), "selectedFiles") {
		t.Fatalf("expected selectedFiles omitted when empty, got %s", string(withoutFiles))
	}

	// 3. IsFBZPreSubmitValidationError classification.
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"400", &FBZResourceSourceError{StatusCode: http.StatusBadRequest, Message: "bad request"}, true},
		{"404", &FBZResourceSourceError{StatusCode: http.StatusNotFound, Message: "not found"}, true},
		{"405", &FBZResourceSourceError{StatusCode: http.StatusMethodNotAllowed, Message: "method not allowed"}, true},
		{"422", &FBZResourceSourceError{StatusCode: http.StatusUnprocessableEntity, Message: "请先选择命中缺集的文件"}, true},
		{"501", &FBZResourceSourceError{StatusCode: http.StatusNotImplemented, Message: "not implemented"}, true},
		{"wrapped 422", errors.Join(errors.New("outer"), &FBZResourceSourceError{StatusCode: http.StatusUnprocessableEntity, Message: "bad"}), true},
		{"insufficient points", &FBZResourceSourceError{StatusCode: http.StatusPaymentRequired, InsufficientPoints: true, Message: "积分不足"}, true},
		{"sentinel insufficient points", ErrFBZInsufficientPoints, true},
		{"408 timeout", &FBZResourceSourceError{StatusCode: http.StatusRequestTimeout, Message: "timeout"}, false},
		{"409 conflict", &FBZResourceSourceError{StatusCode: http.StatusConflict, Message: "conflict"}, false},
		{"429 rate limit", &FBZResourceSourceError{StatusCode: http.StatusTooManyRequests, Message: "rate limit"}, false},
		{"500", &FBZResourceSourceError{StatusCode: http.StatusInternalServerError, Message: "internal"}, false},
		{"502", &FBZResourceSourceError{StatusCode: http.StatusBadGateway, Message: "bad gateway"}, false},
		{"503", &FBZResourceSourceError{StatusCode: http.StatusServiceUnavailable, Message: "unavailable"}, false},
		{"504", &FBZResourceSourceError{StatusCode: http.StatusGatewayTimeout, Message: "gateway timeout"}, false},
		{"200 non-points", &FBZResourceSourceError{StatusCode: http.StatusOK, InsufficientPoints: false, Message: "unknown"}, false},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"canceled", context.Canceled, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsFBZPreSubmitValidationError(tc.err); got != tc.want {
				t.Fatalf("IsFBZPreSubmitValidationError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
