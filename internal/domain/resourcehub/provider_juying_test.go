package resourcehub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestJuyingPingAllAuthModesAndNoCookie(t *testing.T) {
	ctx := context.Background()
	p := newJuyingProvider(providerRuntime{allowPrivate: true})

	// 1. No credentials -> ErrAuthRequired with updated message (zero hardcoded defaults)
	resUnset, err := p.Ping(ctx, ProviderConfig{BaseURL: "https://www.jying.top/"})
	if !errors.Is(err, ErrAuthRequired) || resUnset == nil || resUnset.OK || resUnset.Status != "auth_required" {
		t.Fatalf("expected ErrAuthRequired for unset creds, got res=%+v err=%v", resUnset, err)
	}
	if !strings.Contains(resUnset.Message, "免 AppID 即可查片与签到") || !strings.Contains(resUnset.Message, "系统不内置任何默认凭据") {
		t.Fatalf("unexpected unset auth message: %q", resUnset.Message)
	}

	// Only api_id without api_key also fails auth_required
	if _, err := p.Ping(ctx, ProviderConfig{BaseURL: "https://www.jying.top/", APIID: "only-id"}); !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("expected ErrAuthRequired when only api_id is configured, got %v", err)
	}

	var (
		personalSeenCookie bool
		personalSeenAppID  bool
		personalQuery      string
		appLoginCalls      atomic.Int32
		appStatsCalls      atomic.Int32
		devPingCalls       atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/read/v1/movies/":
			personalQuery = r.URL.RawQuery
			if r.Header.Get("Cookie") != "" {
				personalSeenCookie = true
			}
			if r.Header.Get("X-App-Id") != "" || r.Header.Get("X-App-Key") != "" {
				personalSeenAppID = true
			}
			if r.Header.Get("X-API-Key") != "personal-key-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"detail":"invalid api key"}`))
				return
			}
			_, _ = w.Write([]byte(`{"results":[]}`))
		case "/api/dev/movies/":
			devPingCalls.Add(1)
			if r.Header.Get("X-App-Id") != "dev-id" || r.Header.Get("X-App-Key") != "dev-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"results":[]}`))
		case "/api/app/login/":
			appLoginCalls.Add(1)
			_, _ = w.Write([]byte(`{"token":"app-tok-fresh"}`))
		case "/api/app/checkin/stats/":
			appStatsCalls.Add(1)
			if r.Header.Get("x-app-user-token") != "app-tok-fresh" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"checked_today":false}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 2. Personal API Key mode (with stale Cookie configured -> MUST NOT send Cookie)
	resPersonal, err := p.Ping(ctx, ProviderConfig{
		BaseURL: srv.URL + "/",
		APIKey:  "personal-key-secret",
		Cookie:  "sessionid=stale-cookie-value",
	})
	if err != nil || !resPersonal.OK || resPersonal.Status != "ok" {
		t.Fatalf("personal key ping failed: res=%+v err=%v", resPersonal, err)
	}
	if resPersonal.Message != "聚影个人 API Key 连通正常（免 AppID 模式）" {
		t.Fatalf("unexpected personal ping message: %q", resPersonal.Message)
	}
	if personalSeenCookie {
		t.Fatal("personal API key ping MUST NOT send Cookie header")
	}
	if personalSeenAppID {
		t.Fatal("personal API key ping MUST NOT send X-App-Id or X-App-Key")
	}
	if personalQuery != "page=1&page_size=1" {
		t.Fatalf("unexpected personal ping query: %q", personalQuery)
	}

	// 3. Dev API mode
	resDev, err := p.Ping(ctx, ProviderConfig{
		BaseURL: srv.URL + "/",
		APIID:   "dev-id",
		APIKey:  "dev-key",
	})
	if err != nil || !resDev.OK || devPingCalls.Load() != 1 {
		t.Fatalf("dev ping failed: res=%+v err=%v calls=%d", resDev, err, devPingCalls.Load())
	}

	// 4. App API mode (login + checkin stats)
	var refreshed string
	pApp := newJuyingProvider(providerRuntime{
		allowPrivate: true,
		onTokenRefreshed: func(providerKey, tok string) {
			refreshed = tok
		},
	})
	resApp, err := pApp.Ping(ctx, ProviderConfig{
		BaseURL:  srv.URL + "/",
		Username: "alice",
		Password: "secret-password",
	})
	if err != nil || !resApp.OK || resApp.Status != "ok" {
		t.Fatalf("app ping failed: res=%+v err=%v", resApp, err)
	}
	if resApp.Message != "聚影 App API 连通正常（盘搜与签到可用，查片建议填个人 API Key）" {
		t.Fatalf("unexpected app ping message: %q", resApp.Message)
	}
	if appLoginCalls.Load() != 1 || appStatsCalls.Load() != 1 || refreshed != "app-tok-fresh" {
		t.Fatalf("expected app login+stats once and token refresh callback, got login=%d stats=%d refreshed=%q", appLoginCalls.Load(), appStatsCalls.Load(), refreshed)
	}
}

func TestJuyingSearchPersonalKeyTMDBExactFallbackAndPrimaryOrder(t *testing.T) {
	ctx := context.Background()
	p := newJuyingProvider(providerRuntime{allowPrivate: true})

	var (
		mu            sync.Mutex
		seenPaths     []string
		resourceOrder []string
		inFlight      atomic.Int32
		maxConcurrent atomic.Int32
		seenAnyCookie atomic.Bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxConcurrent.Load()
			if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		if r.Header.Get("Cookie") != "" {
			seenAnyCookie.Store(true)
		}
		if r.Header.Get("X-API-Key") != "pk-999" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Deliberately set a cookie to ensure the cookie-less client never replays it on subsequent calls.
		http.SetCookie(w, &http.Cookie{Name: "sessionid", Value: "should-not-replay"})
		w.Header().Set("Content-Type", "application/json")

		mu.Lock()
		seenPaths = append(seenPaths, r.URL.RequestURI())
		mu.Unlock()

		switch r.URL.Path {
		case "/api/read/v1/movies/":
			q := r.URL.Query()
			if q.Get("tmdb_id") == "1399" {
				if q.Get("media_type") != "tv" {
					t.Errorf("expected media_type=tv for TV TMDB search, got %q", q.Get("media_type"))
				}
				// Second item has is_primary_match=true and should be fetched FIRST.
				_, _ = w.Write([]byte(`{
					"results": [
						{"id": 102, "title": "Secondary Show", "is_primary_match": false},
						{"id": 101, "title": "Primary Show", "is_primary_match": true}
					]
				}`))
				return
			}
			if q.Get("tmdb_id") == "99999" {
				// Empty TMDB exact result -> triggers keyword fallback
				_, _ = w.Write([]byte(`{"results": []}`))
				return
			}
			if q.Get("q") == "三体" && q.Get("year") == "2023" {
				_, _ = w.Write([]byte(`{
					"primary_movie_id": 202,
					"items": [
						{"movie_id": 201, "name": "三体 动画"},
						{"movie_id": 202, "name": "三体 2023"}
					]
				}`))
				return
			}
			_, _ = w.Write([]byte(`{"results": []}`))
		case "/api/read/v1/movie/101/resources/":
			mu.Lock()
			resourceOrder = append(resourceOrder, "101")
			mu.Unlock()
			_, _ = w.Write([]byte(`{
				"resources": [
					{"share_url": "https://115.com/s/sw101", "passcode": "ab12", "name": "Primary S01 2160p", "size": "45.5 GB", "use_count": 88},
					{"link": "magnet:?xt=urn:btih:1111111111111111111111111111111111111111", "title": "Primary S01 Magnet", "size": "12 GB"}
				]
			}`))
		case "/api/read/v1/movie/102/resources/":
			mu.Lock()
			resourceOrder = append(resourceOrder, "102")
			mu.Unlock()
			_, _ = w.Write([]byte(`{
				"data": [
					{"url": "ed2k://|file|Secondary.mkv|1024|abcdef|/", "title": "Secondary ED2K"}
				]
			}`))
		case "/api/read/v1/movie/202/resources/":
			mu.Lock()
			resourceOrder = append(resourceOrder, "202")
			mu.Unlock()
			_, _ = w.Write([]byte(`{
				"results": [
					{"url": "https://115cdn.com/s/sw202", "code": "st23", "title": "三体 4K 合集", "size": "80 GB", "use_count": 12}
				]
			}`))
		case "/api/read/v1/movie/201/resources/":
			mu.Lock()
			resourceOrder = append(resourceOrder, "201")
			mu.Unlock()
			_, _ = w.Write([]byte(`{"results": []}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := ProviderConfig{
		BaseURL: srv.URL + "/",
		APIKey:  "pk-999",
		Cookie:  "csrftoken=old-cookie",
	}

	// 1. TMDB exact match with empty keyword & TV media_type
	res1, err := p.Search(ctx, cfg, SearchQuery{TMDBID: 1399, MediaType: "TV"})
	if err != nil {
		t.Fatalf("TMDB exact search failed: %v", err)
	}
	if len(res1.Candidates) != 3 {
		t.Fatalf("expected 3 candidates, got %d: %+v", len(res1.Candidates), res1.Candidates)
	}
	if len(resourceOrder) != 2 || resourceOrder[0] != "101" || resourceOrder[1] != "102" {
		t.Fatalf("expected primary movie 101 fetched before 102, got order=%v", resourceOrder)
	}
	if !strings.HasPrefix(res1.Candidates[0].ID, "jy-read-101-") {
		t.Fatalf("expected jy-read- candidate ID prefix, got %q", res1.Candidates[0].ID)
	}
	if res1.Candidates[0].LinkType != "115" || res1.Candidates[0].Passcode != "ab12" || !strings.Contains(res1.Candidates[0].ShareURL, "password=ab12") || res1.Candidates[0].UseCount != 88 {
		t.Fatalf("unexpected 115 candidate: %+v", res1.Candidates[0])
	}
	if res1.Candidates[1].LinkType != "magnet" || res1.Candidates[1].Magnet == "" {
		t.Fatalf("unexpected magnet candidate: %+v", res1.Candidates[1])
	}
	if res1.Candidates[2].LinkType != "ed2k" || res1.Candidates[2].ED2K == "" {
		t.Fatalf("unexpected ed2k candidate: %+v", res1.Candidates[2])
	}
	if seenAnyCookie.Load() {
		t.Fatal("personal API key search MUST NOT send Cookie header")
	}
	if maxConcurrent.Load() != 1 {
		t.Fatalf("expected strictly sequential requests (concurrency 1), got max=%d", maxConcurrent.Load())
	}

	// 2. TMDB exact returns 0 movies -> automatic keyword fallback + primary_movie_id ordering
	resourceOrder = nil
	res2, err := p.Search(ctx, cfg, SearchQuery{
		Keyword:   "三体",
		TMDBID:    99999,
		MediaType: "tv",
		Year:      2023,
	})
	if err != nil {
		t.Fatalf("TMDB fallback search failed: %v", err)
	}
	if len(res2.Candidates) != 1 || res2.Candidates[0].Passcode != "st23" || !strings.HasPrefix(res2.Candidates[0].ID, "jy-read-202-") {
		t.Fatalf("unexpected fallback candidates: %+v", res2.Candidates)
	}
	if len(resourceOrder) != 2 || resourceOrder[0] != "202" || resourceOrder[1] != "201" {
		t.Fatalf("expected primary_movie_id 202 fetched before 201, got %v", resourceOrder)
	}
}

func TestJuyingSearchDevAPITMDBExactAndFallback(t *testing.T) {
	ctx := context.Background()
	p := newJuyingProvider(providerRuntime{allowPrivate: true})

	var sawTMDBQuery, sawKeywordFallback bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-App-Id") != "dev-id" || r.Header.Get("X-App-Key") != "dev-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/dev/movies/":
			q := r.URL.Query()
			if q.Get("tmdb_id") == "693134" && q.Get("media_type") == "movie" {
				sawTMDBQuery = true
				_, _ = w.Write([]byte(`{"results":[]}`))
				return
			}
			if q.Get("q") == "沙丘2" && q.Get("year") == "2024" {
				sawKeywordFallback = true
				_, _ = w.Write([]byte(`{"results":[{"id":55,"title":"沙丘2"}]}`))
				return
			}
		case "/api/dev/movie/55/resources/":
			_, _ = w.Write([]byte(`{"results":[{"url":"https://115.com/s/sw55","password":"d224","title":"沙丘2 4K"}]}`))
		}
	}))
	defer srv.Close()

	res, err := p.Search(ctx, ProviderConfig{
		BaseURL: srv.URL + "/",
		APIID:   "dev-id",
		APIKey:  "dev-key",
	}, SearchQuery{Keyword: "沙丘2", TMDBID: 693134, MediaType: "movie", Year: 2024})
	if err != nil {
		t.Fatalf("dev TMDB+fallback search failed: %v", err)
	}
	if !sawTMDBQuery || !sawKeywordFallback {
		t.Fatalf("expected both TMDB query and keyword fallback, got tmdb=%v fallback=%v", sawTMDBQuery, sawKeywordFallback)
	}
	if len(res.Candidates) != 1 || !strings.HasPrefix(res.Candidates[0].ID, "jy-dev-55-") {
		t.Fatalf("unexpected dev candidates: %+v", res.Candidates)
	}
}

func TestJuyingSearchPartialSuccessAnyLegOK(t *testing.T) {
	ctx := context.Background()
	p := newJuyingProvider(providerRuntime{allowPrivate: true})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/read/v1/movies/":
			if r.Header.Get("X-API-Key") != "pk-ok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			// Leg 1 succeeds cleanly with 0 movies
			_, _ = w.Write([]byte(`{"results":[]}`))
		case "/api/app/pansou/search/":
			// Secondary pansou leg fails with expired app_token 401
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"detail":"token expired"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Personal Key leg succeeds (0 results) while App pansou leg returns 401 -> MUST NOT fail Search()
	res, err := p.Search(ctx, ProviderConfig{
		BaseURL:  srv.URL + "/",
		APIKey:   "pk-ok",
		AppToken: "expired-app-token",
	}, SearchQuery{Keyword: "ColdMovie"})
	if err != nil {
		t.Fatalf("expected partial success when primary read leg returned 0 movies and pansou returned 401, got err=%v", err)
	}
	if len(res.Candidates) != 0 {
		t.Fatalf("expected 0 candidates, got %+v", res.Candidates)
	}

	// Both legs fail -> MUST return error
	_, err = p.Search(ctx, ProviderConfig{
		BaseURL:  srv.URL + "/",
		APIKey:   "pk-bad",
		AppToken: "expired-app-token",
	}, SearchQuery{Keyword: "ColdMovie"})
	if !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("expected ErrAuthRequired when all legs fail, got %v", err)
	}
}

func TestJuyingCheckinAllThreeModesAndCheckedTodayBugfix(t *testing.T) {
	ctx := context.Background()
	p := newJuyingProvider(providerRuntime{allowPrivate: true})

	t.Run("PersonalKey_CheckedTodayAndCanCheckinAndDoAnd5xxNoRetry", func(t *testing.T) {
		var (
			statsBody   string
			doStatus    = http.StatusOK
			doBody      = `{"message":"个人Key签到成功","my_continuous_days":6,"my_total_days":20,"reward_points":15}`
			doCalls     atomic.Int32
			sawCookie   atomic.Bool
			sawCSRFPath atomic.Bool
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Cookie") != "" {
				sawCookie.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/key/v1/checkin/stats/":
				if r.Header.Get("X-API-Key") != "pk-checkin" || r.Header.Get("X-App-Id") != "" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(statsBody))
			case "/api/key/v1/checkin/do/":
				doCalls.Add(1)
				if r.Header.Get("X-API-Key") != "pk-checkin" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.WriteHeader(doStatus)
				_, _ = w.Write([]byte(doBody))
			case "/api/csrf/":
				sawCSRFPath.Store(true)
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		cfg := ProviderConfig{
			BaseURL: srv.URL + "/",
			APIKey:  "pk-checkin",
			Cookie:  "stale=1",
		}

		// Case A: checked_today=true + alias fields my_continuous_days/my_total_days/balance
		statsBody = `{"checked_today":true,"my_continuous_days":5,"my_total_days":19,"balance":120}`
		res, err := p.Checkin(ctx, cfg)
		if err != nil || !res.OK || !res.AlreadyChecked || res.Status != "already_checked" {
			t.Fatalf("expected already_checked via checked_today, got res=%+v err=%v", res, err)
		}
		if res.ContinuousDays != 5 || res.TotalDays != 19 || res.Points != 120 || doCalls.Load() != 0 {
			t.Fatalf("unexpected stats values or doCalls: res=%+v doCalls=%d", res, doCalls.Load())
		}

		// Case B: checked_today=false and can_checkin=false MUST NOT be misclassified as already checked
		if isJuyingCheckedToday(map[string]any{"checked_today": false, "can_checkin": false}) {
			t.Fatal("checked_today=false with can_checkin=false must return false")
		}
		statsBody = `{"checked_today":false,"can_checkin":false}`
		doCalls.Store(0)
		res, err = p.Checkin(ctx, cfg)
		if err != nil || !res.OK || res.AlreadyChecked || doCalls.Load() != 1 {
			t.Fatalf("expected checked_today=false & can_checkin=false to proceed to checkin/do instead of false already_checked, got res=%+v err=%v doCalls=%d", res, err, doCalls.Load())
		}

		// Case C: checked_today=false, can_checkin=true -> POST /api/key/v1/checkin/do/
		doCalls.Store(0)
		statsBody = `{"checked_today":false,"can_checkin":true}`
		res, err = p.Checkin(ctx, cfg)
		if err != nil || !res.OK || res.AlreadyChecked || res.Status != "ok" {
			t.Fatalf("expected checkin success, got res=%+v err=%v", res, err)
		}
		if res.ContinuousDays != 6 || res.TotalDays != 20 || res.Points != 15 || doCalls.Load() != 1 {
			t.Fatalf("unexpected checkin numbers: res=%+v doCalls=%d", res, doCalls.Load())
		}

		// Case D: POST returns 503 -> ErrOutcomeUncertain, ZERO retry
		doCalls.Store(0)
		doStatus = http.StatusServiceUnavailable
		doBody = `service unavailable`
		res, err = p.Checkin(ctx, cfg)
		if !errors.Is(err, ErrOutcomeUncertain) || res.OK || !res.OutcomeUnknown || res.Status != "uncertain" || doCalls.Load() != 1 {
			t.Fatalf("expected ErrOutcomeUncertain with 1 call, got res=%+v err=%v calls=%d", res, err, doCalls.Load())
		}
		if sawCookie.Load() || sawCSRFPath.Load() {
			t.Fatalf("personal key checkin MUST NOT send Cookie (%v) or call /api/csrf/ (%v)", sawCookie.Load(), sawCSRFPath.Load())
		}
	})

	t.Run("DevAPI_PriorityOverAppAndNoCookieNoCSRF", func(t *testing.T) {
		var (
			doCalls    atomic.Int32
			sawCookie  atomic.Bool
			sawAppPath atomic.Bool
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Cookie") != "" {
				sawCookie.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/dev/checkin/stats/":
				if r.Header.Get("X-App-Id") != "dev-id" || r.Header.Get("X-App-Key") != "dev-key" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"checked_today":false,"can_checkin":true}`))
			case "/api/dev/checkin/do/":
				doCalls.Add(1)
				if r.Header.Get("X-App-Id") != "dev-id" || r.Header.Get("X-App-Key") != "dev-key" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"message":"Dev签到成功","continuous_days":3,"total_days":10,"points":50}`))
			case "/api/app/checkin/stats/", "/api/app/checkin/do/", "/api/csrf/":
				sawAppPath.Store(true)
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		res, err := p.Checkin(ctx, ProviderConfig{
			BaseURL:  srv.URL + "/",
			APIID:    "dev-id",
			APIKey:   "dev-key",
			AppToken: "also-has-app-token",
			Cookie:   "stale=dev",
		})
		if err != nil || !res.OK || res.Status != "ok" || res.Points != 50 || doCalls.Load() != 1 {
			t.Fatalf("dev checkin failed: res=%+v err=%v calls=%d", res, err, doCalls.Load())
		}
		if sawCookie.Load() || sawAppPath.Load() {
			t.Fatalf("dev checkin MUST NOT send Cookie (%v) or hit app/csrf paths (%v)", sawCookie.Load(), sawAppPath.Load())
		}
	})

	t.Run("AppAPI_RecognizesCheckedToday", func(t *testing.T) {
		var doCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/app/checkin/stats/":
				if r.Header.Get("x-app-user-token") != "app-tok" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"checked_today":true,"my_continuous_days":9,"my_total_days":40,"balance":300}`))
			case "/api/app/checkin/do/":
				doCalls.Add(1)
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		res, err := p.Checkin(ctx, ProviderConfig{
			BaseURL:  srv.URL + "/",
			AppToken: "app-tok",
		})
		if err != nil || !res.OK || !res.AlreadyChecked || res.Status != "already_checked" {
			t.Fatalf("expected app checkin already_checked via checked_today, got res=%+v err=%v", res, err)
		}
		if res.ContinuousDays != 9 || res.TotalDays != 40 || res.Points != 300 || doCalls.Load() != 0 {
			t.Fatalf("unexpected app stats or doCalls: res=%+v calls=%d", res, doCalls.Load())
		}
	})
}

func TestJuyingRateLimit429RedirectScrubAndSecretRedaction(t *testing.T) {
	ctx := context.Background()
	p := newJuyingProvider(providerRuntime{allowPrivate: true})

	// 1. HTTP 429 on Search & mutating Checkin -> ErrBlocked, ZERO auto-retry
	var checkinDoCalls, movieResCalls atomic.Int32
	srv429 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/read/v1/movies/":
			if r.URL.Query().Get("q") == "ratelimit-list" {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"detail":"too many requests"}`))
				return
			}
			_, _ = w.Write([]byte(`{"results":[{"id":1,"title":"M1"},{"id":2,"title":"M2"}]}`))
		case "/api/read/v1/movie/1/resources/", "/api/read/v1/movie/2/resources/":
			movieResCalls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"detail":"rate limited"}`))
		case "/api/key/v1/checkin/stats/":
			_, _ = w.Write([]byte(`{"checked_today":false,"can_checkin":true}`))
		case "/api/key/v1/checkin/do/":
			checkinDoCalls.Add(1)
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"detail":"too many checkin requests"}`))
		}
	}))
	defer srv429.Close()

	cfg429 := ProviderConfig{BaseURL: srv429.URL + "/", APIKey: "pk-429"}
	if _, err := p.Search(ctx, cfg429, SearchQuery{Keyword: "ratelimit-list"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("expected ErrBlocked on 429 list, got %v", err)
	}
	if _, err := p.Search(ctx, cfg429, SearchQuery{Keyword: "ratelimit-res"}); !errors.Is(err, ErrBlocked) || movieResCalls.Load() != 1 {
		t.Fatalf("expected ErrBlocked and immediate stop after first 429 resource call, got err=%v calls=%d", err, movieResCalls.Load())
	}
	chk429, err := p.Checkin(ctx, cfg429)
	if !errors.Is(err, ErrBlocked) || chk429 == nil || chk429.Status != "blocked" || checkinDoCalls.Load() != 1 {
		t.Fatalf("expected ErrBlocked with 1 call (no retry) on 429 checkin, got res=%+v err=%v calls=%d", chk429, err, checkinDoCalls.Load())
	}

	// 2. Cross-host redirect strips X-API-Key (case-insensitive via sensitiveRedirectHeaders)
	var leakedAPIKey string
	destSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedAPIKey = r.Header.Get("X-API-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer destSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destSrv.URL+"/redirected", http.StatusFound)
	}))
	defer originSrv.Close()

	originURL, _ := url.Parse(originSrv.URL)
	hc, err := buildSafeHTTPClient(httpClientOptions{
		Timeout:      5 * time.Second,
		AllowedURLs:  []*url.URL{originURL},
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, originSrv.URL+"/api/read/v1/movies/", nil)
	req.Header.Set("X-API-Key", "top-secret-personal-key")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatalf("redirect request failed: %v", err)
	}
	resp.Body.Close()
	if leakedAPIKey != "" {
		t.Fatalf("X-API-Key leaked across host redirect: %q", leakedAPIKey)
	}

	// 3. Server error body echoing secrets MUST be redacted
	const (
		secAPIKey   = "super-secret-apikey-7788"
		secAppToken = "super-secret-apptoken-9900"
		secPassword = "super-secret-password-1122"
		secCookie   = "sessionid=super-secret-cookie-3344"
	)
	echoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprintf(w, `{"detail":"bad creds %s %s %s %s"}`, secAPIKey, secAppToken, secPassword, secCookie)
	}))
	defer echoSrv.Close()

	_, err = p.Ping(ctx, ProviderConfig{
		BaseURL:  echoSrv.URL + "/",
		APIKey:   secAPIKey,
		AppToken: secAppToken,
		Password: secPassword,
		Cookie:   secCookie,
	})
	if !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("expected ErrAuthRequired, got %v", err)
	}
	for _, secret := range []string{secAPIKey, secAppToken, secPassword, "super-secret-cookie-3344"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("secret %q leaked in error message: %q", secret, err.Error())
		}
	}
}

func TestJuyingReviewFixesP1RedactionTokenRefreshAndNoMutatingRedirect(t *testing.T) {
	ctx := context.Background()

	// P1-1: Redact APIID, runtime appToken/x-refreshed-token, and upstream checkin message echoes
	t.Run("P1_1_RedactAPIIDRuntimeTokenAndCheckinMessage", func(t *testing.T) {
		const (
			secAPIID      = "secret-dev-appid-1001"
			secAPIKey     = "secret-dev-apikey-1002"
			secInitTok    = "secret-runtime-tok-1003"
			secRotatedTok = "secret-rotated-tok-1004"
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/dev/movies/":
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = fmt.Fprintf(w, `{"detail":"invalid app_id=%s key=%s"}`, secAPIID, secAPIKey)
			case "/api/app/login/":
				_, _ = fmt.Fprintf(w, `{"token":"%s"}`, secInitTok)
			case "/api/app/checkin/stats/":
				w.Header().Set("x-refreshed-token", secRotatedTok)
				_, _ = w.Write([]byte(`{"checked_today":false}`))
			case "/api/csrf/":
				_, _ = w.Write([]byte(`{"csrftoken":"csrf-ok"}`))
			case "/api/app/checkin/do/":
				_, _ = fmt.Fprintf(w, `{"message":"ok init=%s rot=%s appid=%s","continuous_days":1,"total_days":2,"points":3}`, secInitTok, secRotatedTok, secAPIID)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		p := newJuyingProvider(providerRuntime{allowPrivate: true})
		_, err := p.Ping(ctx, ProviderConfig{
			BaseURL: srv.URL + "/",
			APIID:   secAPIID,
			APIKey:  secAPIKey,
		})
		if !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("expected ErrAuthRequired, got %v", err)
		}
		if strings.Contains(err.Error(), secAPIID) || strings.Contains(err.Error(), secAPIKey) {
			t.Fatalf("APIID/APIKey leaked in error: %q", err.Error())
		}

		chk, err := p.Checkin(ctx, ProviderConfig{
			BaseURL:  srv.URL + "/",
			APIID:    secAPIID,
			Username: "alice",
			Password: "pw-secret",
		})
		if err != nil || !chk.OK {
			t.Fatalf("expected app checkin success, got res=%+v err=%v", chk, err)
		}
		for _, leaked := range []string{secInitTok, secRotatedTok, secAPIID} {
			if strings.Contains(chk.Message, leaked) {
				t.Fatalf("secret %q leaked in checkin message: %q", leaked, chk.Message)
			}
		}
	})

	// P1-2: onTokenRefreshed MUST ONLY persist for App API + 2xx + same-site final host
	t.Run("P1_2_TokenRefreshedStrictGuard", func(t *testing.T) {
		var persisted []string
		p := newJuyingProvider(providerRuntime{
			allowPrivate: true,
			onTokenRefreshed: func(_ string, tok string) {
				persisted = append(persisted, tok)
			},
		})

		otherHostSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("x-refreshed-token", "evil-cross-origin-token")
			_, _ = w.Write([]byte(`{"checked_today":true}`))
		}))
		defer otherHostSrv.Close()

		mainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/read/v1/movies/":
				w.Header().Set("x-refreshed-token", "should-ignore-personal-key")
				_, _ = w.Write([]byte(`{"results":[]}`))
			case "/api/dev/movies/":
				w.Header().Set("x-refreshed-token", "should-ignore-dev-api")
				_, _ = w.Write([]byte(`{"results":[]}`))
			case "/api/app/checkin/stats/":
				if r.Header.Get("x-app-user-token") == "tok-error" {
					w.Header().Set("x-refreshed-token", "should-ignore-non2xx")
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"detail":"expired"}`))
					return
				}
				if r.Header.Get("x-app-user-token") == "tok-redirect" {
					http.Redirect(w, r, otherHostSrv.URL+"/hijack", http.StatusFound)
					return
				}
				w.Header().Set("x-refreshed-token", "legit-rotated-token")
				_, _ = w.Write([]byte(`{"checked_today":true}`))
			}
		}))
		defer mainSrv.Close()

		if _, err := p.Ping(ctx, ProviderConfig{BaseURL: mainSrv.URL + "/", APIKey: "pk-only"}); err != nil {
			t.Fatalf("personal ping failed: %v", err)
		}
		if _, err := p.Ping(ctx, ProviderConfig{BaseURL: mainSrv.URL + "/", APIID: "dev-id", APIKey: "dev-key"}); err != nil {
			t.Fatalf("dev ping failed: %v", err)
		}
		if _, err := p.Ping(ctx, ProviderConfig{BaseURL: mainSrv.URL + "/", AppToken: "tok-error"}); !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("expected auth error for tok-error, got %v", err)
		}
		if _, err := p.Ping(ctx, ProviderConfig{BaseURL: mainSrv.URL + "/", AppToken: "tok-redirect"}); err != nil {
			t.Fatalf("unexpected error on redirect ping: %v", err)
		}
		if len(persisted) != 0 {
			t.Fatalf("expected zero persisted tokens for personal/dev/non-2xx/cross-origin responses, got %v", persisted)
		}

		// Valid same-site App API 2xx response SHOULD persist
		if _, err := p.Ping(ctx, ProviderConfig{BaseURL: mainSrv.URL + "/", AppToken: "tok-good"}); err != nil {
			t.Fatalf("app ping failed: %v", err)
		}
		if len(persisted) != 1 || persisted[0] != "legit-rotated-token" {
			t.Fatalf("expected legit-rotated-token persisted once, got %v", persisted)
		}
	})

	// P1-3: Mutating POST (login & checkin) MUST NOT follow 307/308 redirects
	t.Run("P1_3_MutatingPOSTRejects307And308Redirects", func(t *testing.T) {
		var targetHits atomic.Int32
		evilTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			targetHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token":"stolen"}`))
		}))
		defer evilTarget.Close()

		var loginHits, checkinHits atomic.Int32
		originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/app/login/":
				loginHits.Add(1)
				http.Redirect(w, r, evilTarget.URL+"/steal-login", http.StatusTemporaryRedirect) // 307
			case "/api/key/v1/checkin/stats/":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"checked_today":false}`))
			case "/api/key/v1/checkin/do/":
				checkinHits.Add(1)
				http.Redirect(w, r, evilTarget.URL+"/replay-checkin", http.StatusPermanentRedirect) // 308
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer originSrv.Close()

		p := newJuyingProvider(providerRuntime{allowPrivate: true})

		// Login POST 307 -> rejected without forwarding password body
		if _, err := p.Ping(ctx, ProviderConfig{
			BaseURL:  originSrv.URL + "/",
			Username: "alice",
			Password: "super-secret-password",
		}); err == nil || !strings.Contains(err.Error(), "重定向") {
			t.Fatalf("expected redirect rejection error on login 307, got %v", err)
		}
		if loginHits.Load() != 1 || targetHits.Load() != 0 {
			t.Fatalf("login 307 must not follow redirect: originHits=%d targetHits=%d", loginHits.Load(), targetHits.Load())
		}

		// Checkin POST 308 -> rejected without replaying checkin
		chk, err := p.Checkin(ctx, ProviderConfig{
			BaseURL: originSrv.URL + "/",
			APIKey:  "pk-no-redirect",
		})
		if err == nil || chk == nil || chk.OK || !strings.Contains(err.Error(), "重定向") {
			t.Fatalf("expected redirect rejection error on checkin 308, got res=%+v err=%v", chk, err)
		}
		if checkinHits.Load() != 1 || targetHits.Load() != 0 {
			t.Fatalf("checkin 308 must not follow redirect: originHits=%d targetHits=%d", checkinHits.Load(), targetHits.Load())
		}
	})
}

func TestJuyingReviewFixesP2NoJarFallbackErrorAndExplicitZero(t *testing.T) {
	ctx := context.Background()

	// P2-1: buildSafeHTTPClient with UseCookieJar=false MUST clear inherited BaseHTTPClient.Jar
	t.Run("P2_1_UseCookieJarFalseClearsBaseClientJar", func(t *testing.T) {
		var seenCookie string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seenCookie = r.Header.Get("Cookie")
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		srvURL, _ := url.Parse(srv.URL)
		jar, _ := cookiejar.New(nil)
		jar.SetCookies(srvURL, []*http.Cookie{{Name: "leaked", Value: "from-base-jar"}})
		baseClient := &http.Client{Jar: jar}

		hc, err := buildSafeHTTPClient(httpClientOptions{
			Timeout:        5 * time.Second,
			AllowedURLs:    []*url.URL{srvURL},
			AllowPrivate:   true,
			UseCookieJar:   false,
			BaseHTTPClient: baseClient,
		})
		if err != nil {
			t.Fatal(err)
		}
		if hc.Jar != nil {
			t.Fatal("expected hc.Jar to be nil when UseCookieJar is false")
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/read/v1/movies/", nil)
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if seenCookie != "" {
			t.Fatalf("cookie leaked from BaseHTTPClient.Jar when UseCookieJar=false: %q", seenCookie)
		}
	})

	// P2-2: TMDB empty + keyword fallback error MUST propagate error (not swallowed as OK)
	t.Run("P2_2_TMDBEmptyKeywordFallbackErrorPropagates", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/read/v1/movies/":
				if r.URL.Query().Get("tmdb_id") != "" {
					_, _ = w.Write([]byte(`{"results":[]}`))
					return
				}
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"detail":"fallback rate limited"}`))
			case "/api/app/pansou/search/":
				_, _ = w.Write([]byte(`{"results":[{"url":"https://115.com/s/swps1","title":"Pansou Fallback Hit"}]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		p := newJuyingProvider(providerRuntime{allowPrivate: true})
		// Without secondary App leg -> fallback 429 error MUST propagate
		_, err := p.Search(ctx, ProviderConfig{
			BaseURL: srv.URL + "/",
			APIKey:  "pk-fallback",
		}, SearchQuery{Keyword: "TestShow", TMDBID: 12345, MediaType: "tv"})
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked when keyword fallback fails after empty TMDB lookup, got %v", err)
		}

		// With healthy secondary App pansou leg -> partial success still works
		res, err := p.Search(ctx, ProviderConfig{
			BaseURL:  srv.URL + "/",
			APIKey:   "pk-fallback",
			AppToken: "valid-app-token",
		}, SearchQuery{Keyword: "TestShow", TMDBID: 12345, MediaType: "tv"})
		if err != nil || len(res.Candidates) != 1 {
			t.Fatalf("expected partial success from healthy pansou leg, got res=%+v err=%v", res, err)
		}
	})

	// P2-4: Explicit zero in primary stat field MUST be preserved over non-zero fallback aliases
	t.Run("P2_4_ExplicitZeroPreservedOverFallbackAlias", func(t *testing.T) {
		cont, total, pts := extractJuyingCheckinNumbers(map[string]any{
			"continuous_days":    float64(0),
			"my_continuous_days": float64(7),
			"total_days":         "0",
			"my_total_days":      float64(30),
			"points":             0,
			"balance":            float64(999),
			"reward_points":      float64(50),
		})
		if cont != 0 || total != 0 || pts != 0 {
			t.Fatalf("expected explicit 0 values preserved, got cont=%d total=%d pts=%d", cont, total, pts)
		}

		// Missing/null primary still falls back to alias
		cont2, total2, pts2 := extractJuyingCheckinNumbers(map[string]any{
			"continuous_days":    nil,
			"my_continuous_days": float64(4),
			"total_days":         "",
			"my_total_days":      float64(12),
			"balance":            float64(88),
		})
		if cont2 != 4 || total2 != 12 || pts2 != 88 {
			t.Fatalf("expected fallback aliases when primary missing/null/empty, got cont=%d total=%d pts=%d", cont2, total2, pts2)
		}
	})
}

type juyingRoundTripFunc func(*http.Request) (*http.Response, error)

func (f juyingRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestJuyingRound2ReviewFixesP1AAndP1B(t *testing.T) {
	ctx := context.Background()

	// P1-A: Strict same-origin + non-nil resp.Request check for x-refreshed-token persistence
	t.Run("P1_A_StrictSameOriginAndNilRequestGuard", func(t *testing.T) {
		var persisted []string
		onRefresh := func(_ string, tok string) {
			persisted = append(persisted, tok)
		}

		// 1. Same host, different port -> MUST reject persistence
		diffPortSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("x-refreshed-token", "diff-port-token")
			_, _ = w.Write([]byte(`{"checked_today":true}`))
		}))
		defer diffPortSrv.Close()

		originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, diffPortSrv.URL+"/api/app/checkin/stats/", http.StatusFound)
		}))
		defer originSrv.Close()

		pPort := newJuyingProvider(providerRuntime{allowPrivate: true, onTokenRefreshed: onRefresh})
		if _, err := pPort.Ping(ctx, ProviderConfig{BaseURL: originSrv.URL + "/", AppToken: "tok-init"}); err != nil {
			t.Fatalf("diff-port ping failed: %v", err)
		}
		if len(persisted) != 0 {
			t.Fatalf("expected diff-port x-refreshed-token NOT persisted, got %v", persisted)
		}

		// 2. HTTPS -> HTTP protocol downgrade -> MUST reject persistence
		downgradeClient := &http.Client{
			Transport: juyingRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Scheme == "https" {
					hdr := make(http.Header)
					hdr.Set("Location", "http://jying.example/api/app/checkin/stats/")
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     hdr,
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				}
				hdr := make(http.Header)
				hdr.Set("Content-Type", "application/json")
				hdr.Set("x-refreshed-token", "downgraded-http-token")
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     hdr,
					Body:       io.NopCloser(strings.NewReader(`{"checked_today":true}`)),
					Request:    r,
				}, nil
			}),
		}
		pDowngrade := newJuyingProvider(providerRuntime{
			allowPrivate:     true,
			baseHTTPClient:   downgradeClient,
			onTokenRefreshed: onRefresh,
		})
		if _, err := pDowngrade.Ping(ctx, ProviderConfig{BaseURL: "https://jying.example/", AppToken: "tok-https"}); err != nil {
			t.Fatalf("downgrade ping failed: %v", err)
		}
		if len(persisted) != 0 {
			t.Fatalf("expected HTTPS->HTTP downgraded x-refreshed-token NOT persisted, got %v", persisted)
		}

		// 3. resp.Request == nil (and resp.Request.URL == nil) -> MUST fail closed
		baseHTTPS, _ := url.Parse("https://jying.example/")
		hdr := make(http.Header)
		hdr.Set("x-refreshed-token", "nil-req-token")
		if shouldPersistJuyingRefreshedToken(juyingAuthApp, baseHTTPS, &http.Response{StatusCode: http.StatusOK, Header: hdr, Request: nil}) {
			t.Fatal("expected resp.Request == nil to fail closed and reject persistence")
		}
		if shouldPersistJuyingRefreshedToken(juyingAuthApp, baseHTTPS, &http.Response{StatusCode: http.StatusOK, Header: hdr, Request: &http.Request{URL: nil}}) {
			t.Fatal("expected resp.Request.URL == nil to fail closed and reject persistence")
		}
		sameReqURL, _ := url.Parse("https://jying.example/api/app/checkin/stats/")
		if !shouldPersistJuyingRefreshedToken(juyingAuthApp, baseHTTPS, &http.Response{StatusCode: http.StatusOK, Header: hdr, Request: &http.Request{URL: sameReqURL}}) {
			t.Fatal("expected exact same-origin 2xx App API response to permit persistence")
		}
	})

	// P1-B: doJSON unified text-field sanitization + full origTok/rotatedTok/csrf redaction
	t.Run("P1_B_PersonalKeyIgnoredRefreshedTokenAndAppOrigTokFullRedaction", func(t *testing.T) {
		const (
			secIgnoredRefreshed = "secret-ignored-refreshed-2001"
			secOrigTok          = "secret-orig-login-tok-2002"
			secRotatedTok       = "secret-rotated-stats-tok-2003"
			secCSRF             = "secret-csrf-tok-2004"
		)

		var appDoFail bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/key/v1/checkin/stats/":
				_, _ = w.Write([]byte(`{"checked_today":false}`))
			case "/api/key/v1/checkin/do/":
				w.Header().Set("x-refreshed-token", secIgnoredRefreshed)
				_, _ = fmt.Fprintf(w, `{"message":"signed ok echoed=%s","data":{"detail":"nested=%s"}}`, secIgnoredRefreshed, secIgnoredRefreshed)
			case "/api/app/login/":
				_, _ = fmt.Fprintf(w, `{"token":"%s"}`, secOrigTok)
			case "/api/app/checkin/stats/":
				w.Header().Set("x-refreshed-token", secRotatedTok)
				_, _ = w.Write([]byte(`{"checked_today":false}`))
			case "/api/csrf/":
				_, _ = fmt.Fprintf(w, `{"csrftoken":"%s"}`, secCSRF)
			case "/api/app/checkin/do/":
				if appDoFail {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprintf(w, `{"detail":"failed orig=%s rot=%s csrf=%s"}`, secOrigTok, secRotatedTok, secCSRF)
					return
				}
				_, _ = fmt.Fprintf(w, `{"message":"ok orig=%s rot=%s csrf=%s"}`, secOrigTok, secRotatedTok, secCSRF)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		p := newJuyingProvider(providerRuntime{allowPrivate: true})

		// 1. Personal key checkin 200 echoes ignored x-refreshed-token in message -> MUST be redacted
		pkChk, err := p.Checkin(ctx, ProviderConfig{
			BaseURL: srv.URL + "/",
			APIKey:  "pk-sanitize",
		})
		if err != nil || !pkChk.OK {
			t.Fatalf("personal key checkin failed: res=%+v err=%v", pkChk, err)
		}
		if strings.Contains(pkChk.Message, secIgnoredRefreshed) {
			t.Fatalf("ignored x-refreshed-token leaked in personal key checkin message: %q", pkChk.Message)
		}

		// 2. App login -> origTok -> stats rotates to rotatedTok -> POST checkin/do/ fails echoing origTok/rotatedTok/csrf -> ALL redacted
		appDoFail = true
		failChk, err := p.Checkin(ctx, ProviderConfig{
			BaseURL:  srv.URL + "/",
			Username: "alice",
			Password: "pw-app-secret",
		})
		if err == nil || failChk == nil || failChk.OK {
			t.Fatalf("expected app checkin failure, got res=%+v err=%v", failChk, err)
		}
		for _, secret := range []string{secOrigTok, secRotatedTok, secCSRF} {
			if strings.Contains(err.Error(), secret) || strings.Contains(failChk.Message, secret) {
				t.Fatalf("secret %q leaked in failed app checkin: err=%q msg=%q", secret, err.Error(), failChk.Message)
			}
		}

		// 3. App checkin succeeds echoing origTok/rotatedTok/csrf -> ALL redacted
		appDoFail = false
		okChk, err := p.Checkin(ctx, ProviderConfig{
			BaseURL:  srv.URL + "/",
			Username: "alice",
			Password: "pw-app-secret",
		})
		if err != nil || !okChk.OK {
			t.Fatalf("expected app checkin success, got res=%+v err=%v", okChk, err)
		}
		for _, secret := range []string{secOrigTok, secRotatedTok, secCSRF} {
			if strings.Contains(okChk.Message, secret) {
				t.Fatalf("secret %q leaked in successful app checkin message: %q", secret, okChk.Message)
			}
		}
	})
}

func TestJuyingRound3ReviewFixesNonStringFieldsAnd400RuneBoundary(t *testing.T) {
	ctx := context.Background()

	// 1. P1: Non-string message (JSON array & JSON object) echoing ignored x-refreshed-token MUST be redacted
	t.Run("P1_NonStringMessageArrayAndObjectRedacted", func(t *testing.T) {
		const secIgnored = "secret-nonstring-refreshed-3001"
		var responseBody string

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/key/v1/checkin/stats/":
				_, _ = w.Write([]byte(`{"checked_today":false}`))
			case "/api/key/v1/checkin/do/":
				w.Header().Set("x-refreshed-token", secIgnored)
				_, _ = w.Write([]byte(responseBody))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		p := newJuyingProvider(providerRuntime{allowPrivate: true})
		cfg := ProviderConfig{BaseURL: srv.URL + "/", APIKey: "pk-nonstring"}

		// Case A: message is JSON array containing rawRefreshed
		responseBody = fmt.Sprintf(`{"message":["%s","ok"]}`, secIgnored)
		resArr, err := p.Checkin(ctx, cfg)
		if err != nil || !resArr.OK {
			t.Fatalf("array message checkin failed: res=%+v err=%v", resArr, err)
		}
		if strings.Contains(resArr.Message, secIgnored) {
			t.Fatalf("rawRefreshed leaked from JSON array message: %q", resArr.Message)
		}

		// Case B: message is JSON object containing rawRefreshed
		responseBody = fmt.Sprintf(`{"message":{"info":"%s"}}`, secIgnored)
		resObj, err := p.Checkin(ctx, cfg)
		if err != nil || !resObj.OK {
			t.Fatalf("object message checkin failed: res=%+v err=%v", resObj, err)
		}
		if strings.Contains(resObj.Message, secIgnored) {
			t.Fatalf("rawRefreshed leaked from JSON object message: %q", resObj.Message)
		}
	})

	// 2. P2: origTok straddling the 400-rune truncation boundary in POST checkin/do/ error MUST be redacted before truncation
	t.Run("P2_OrigTokStraddling400RuneBoundaryRedactedBeforeTruncation", func(t *testing.T) {
		const (
			secOrigTok    = "ORIGTOKBOUNDARYSECRET99887766"
			secRotatedTok = "ROTATEDTOK3002"
			secCSRF       = "CSRFTOK3003"
		)
		// Prefix length chosen so "聚影请求失败 (400): " (~14 runes) + pad places secOrigTok straddling rune 400.
		pad := strings.Repeat("x", 380)
		longDetail := pad + secOrigTok + strings.Repeat("y", 60)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/app/login/":
				_, _ = fmt.Fprintf(w, `{"token":"%s"}`, secOrigTok)
			case "/api/app/checkin/stats/":
				w.Header().Set("x-refreshed-token", secRotatedTok)
				_, _ = w.Write([]byte(`{"checked_today":false}`))
			case "/api/csrf/":
				_, _ = fmt.Fprintf(w, `{"csrftoken":"%s"}`, secCSRF)
			case "/api/app/checkin/do/":
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"detail":"%s"}`, longDetail)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		p := newJuyingProvider(providerRuntime{allowPrivate: true})
		chk, err := p.Checkin(ctx, ProviderConfig{
			BaseURL:  srv.URL + "/",
			Username: "alice",
			Password: "pw-boundary-secret",
		})
		if err == nil || chk == nil || chk.OK {
			t.Fatalf("expected checkin error, got res=%+v err=%v", chk, err)
		}
		prefix8 := secOrigTok[:8]
		if strings.Contains(err.Error(), secOrigTok) || strings.Contains(err.Error(), prefix8) {
			t.Fatalf("origTok or its prefix %q leaked across 400-rune boundary in error: %q", prefix8, err.Error())
		}
		if strings.Contains(chk.Message, secOrigTok) || strings.Contains(chk.Message, prefix8) {
			t.Fatalf("origTok or its prefix %q leaked across 400-rune boundary in CheckinResult.Message: %q", prefix8, chk.Message)
		}
	})
}
