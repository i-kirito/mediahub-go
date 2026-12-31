package resourcehub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestDian115Ping(t *testing.T) {
	ctx := context.Background()

	t.Run("success extracts data-user-name", func(t *testing.T) {
		var gotCookie, gotReferer string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotCookie = r.Header.Get("Cookie")
			gotReferer = r.Header.Get("Referer")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body><div data-user-name="影迷小明">欢迎回来</div></body></html>`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Ping(ctx, ProviderConfig{
			BaseURL: srv.URL,
			Cookie:  "session=valid-dian-cookie",
		})
		if err != nil {
			t.Fatalf("Ping unexpected error: %v", err)
		}
		if !res.OK || res.Status != "ok" || res.Username != "影迷小明" {
			t.Fatalf("unexpected PingResult: %+v", res)
		}
		if !strings.Contains(res.Message, "影迷小明") {
			t.Fatalf("expected message to contain username, got %q", res.Message)
		}
		if gotCookie != "session=valid-dian-cookie" {
			t.Fatalf("expected Cookie header forwarded, got %q", gotCookie)
		}
		if !strings.HasPrefix(gotReferer, srv.URL) {
			t.Fatalf("expected Referer header %s/..., got %q", srv.URL, gotReferer)
		}
	})

	t.Run("missing cookie returns ErrAuthRequired", func(t *testing.T) {
		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Ping(ctx, ProviderConfig{BaseURL: "https://m.dian115.com/"})
		if !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("expected ErrAuthRequired, got %v", err)
		}
		if res == nil || res.OK || res.Status != "auth_required" {
			t.Fatalf("unexpected PingResult: %+v", res)
		}
	})

	t.Run("login redirect returns ErrAuthRequired", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/login?next=%2F", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<html><body><form>Sign In</form></body></html>`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Ping(ctx, ProviderConfig{
			BaseURL: srv.URL,
			Cookie:  "session=expired",
		})
		if !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("expected ErrAuthRequired on /login redirect, got %v", err)
		}
		if res == nil || res.OK || res.Status != "auth_required" {
			t.Fatalf("unexpected PingResult: %+v", res)
		}
	})

	t.Run("cloudflare 403 Attention Required returns ErrBlocked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><head><title>Attention Required! | Cloudflare</title></head><body>Sorry, you have been blocked</body></html>`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Ping(ctx, ProviderConfig{
			BaseURL: srv.URL,
			Cookie:  "session=abc",
		})
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked on Cloudflare 403, got %v", err)
		}
		if res == nil || res.OK || res.Status != "blocked" {
			t.Fatalf("unexpected PingResult: %+v", res)
		}
	})

	t.Run("ordinary 403 without challenge markers returns ErrAuthRequired", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"success":false,"message":"permission denied for this account"}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Ping(ctx, ProviderConfig{
			BaseURL: srv.URL,
			Cookie:  "session=abc",
		})
		if !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("expected ErrAuthRequired on ordinary 403, got %v", err)
		}
		if errors.Is(err, ErrBlocked) {
			t.Fatalf("ordinary 403 must not be classified as ErrBlocked: %v", err)
		}
		if res == nil || res.OK || res.Status != "auth_required" {
			t.Fatalf("unexpected PingResult: %+v", res)
		}
	})

	t.Run("geo-blocked 403 returns ErrRegionBlocked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><body>当前地区暂未提供服务</body></html>`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Ping(ctx, ProviderConfig{
			BaseURL: srv.URL,
			Cookie:  "session=abc",
		})
		if !errors.Is(err, ErrRegionBlocked) {
			t.Fatalf("expected ErrRegionBlocked on geo-blocked 403, got %v", err)
		}
		if res == nil || res.OK || res.Status != "region_blocked" {
			t.Fatalf("unexpected PingResult: %+v", res)
		}
	})
}

func TestDian115SearchHTMLDirectAndDetailCap(t *testing.T) {
	ctx := context.Background()

	// Cross-site server that MUST NEVER be contacted or receive Cookie.
	var crossSiteHits atomic.Int32
	crossSiteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		crossSiteHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer crossSiteSrv.Close()

	var (
		mu             sync.Mutex
		fetchedDetails []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/search" && r.URL.Query().Get("keyword") == "Dune" {
			var b strings.Builder
			b.WriteString(`<html><body>`)
			// Card 0: direct 115 link (should NOT trigger detail fetch)
			b.WriteString(`<div class="resource-card"><h3 class="title">Dune Direct 4K</h3><span class="size">42.5 GB</span><span class="date">2026-01-15</span><a href="https://115.com/s/sw3direct1?password=abcd">115</a><a href="/detail/direct-unused">详情</a></div>`)
			// Cross-site card: MUST NOT be fetched!
			b.WriteString(fmt.Sprintf(`<div class="share-card"><h3 class="title">Cross Site Bait</h3><a href="%s/steal">External</a></div>`, crossSiteSrv.URL))
			// Skipped auth/profile link: MUST NOT be fetched!
			b.WriteString(`<div class="result-item"><h3 class="title">Login Link</h3><a href="/login">去登录</a></div>`)
			// 8 same-site detail cards lacking direct links (ONLY first 6 should be fetched!)
			for i := 1; i <= 8; i++ {
				b.WriteString(fmt.Sprintf(`<div class="movie-card"><h3 class="title">Dune Detail %d</h3><span class="size">%d.0 GB</span><a href="/detail/%d">查看详情</a></div>`, i, 10+i, i))
			}
			b.WriteString(`</body></html>`)
			_, _ = w.Write([]byte(b.String()))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/detail/") {
			mu.Lock()
			fetchedDetails = append(fetchedDetails, r.URL.Path)
			mu.Unlock()
			id := strings.TrimPrefix(r.URL.Path, "/detail/")
			if id == "6" {
				// 6th detail page returns locked metadata
				_, _ = w.Write([]byte(`<html><body><button data-share-id="sh_locked_6" data-resource-id="res_6" data-unlock-cost="5">解锁资源</button></body></html>`))
				return
			}
			_, _ = w.Write([]byte(fmt.Sprintf(`<html><body><a href="https://115cdn.com/s/sw3detail%s?pwd=p%s">115分享</a></body></html>`, id, id)))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	p := newDian115Provider(providerRuntime{allowPrivate: true})
	res, err := p.Search(ctx, ProviderConfig{
		BaseURL: srv.URL,
		Cookie:  "session=super-secret-dian-cookie",
	}, SearchQuery{Keyword: "Dune"})
	if err != nil {
		t.Fatalf("Search unexpected error: %v", err)
	}

	if crossSiteHits.Load() != 0 {
		t.Fatalf("expected 0 cross-site detail hits, got %d", crossSiteHits.Load())
	}
	mu.Lock()
	gotDetails := append([]string(nil), fetchedDetails...)
	mu.Unlock()
	if len(gotDetails) != 6 {
		t.Fatalf("expected exactly 6 detail pages fetched, got %d: %v", len(gotDetails), gotDetails)
	}
	for _, d := range gotDetails {
		if d == "/detail/7" || d == "/detail/8" || d == "/detail/direct-unused" {
			t.Fatalf("unexpected detail page fetched: %s", d)
		}
	}

	// Expect 1 direct + 5 unlocked detail links + 1 locked detail item = 7 candidates
	if len(res.Candidates) != 7 {
		t.Fatalf("expected 7 candidates, got %d: %+v", len(res.Candidates), res.Candidates)
	}
	var foundDirect, foundLocked bool
	for _, c := range res.Candidates {
		if c.Provider != "dian115" {
			t.Fatalf("expected provider dian115, got %q", c.Provider)
		}
		if c.ShareURL == "https://115.com/s/sw3direct1?password=abcd" {
			foundDirect = true
			if c.Passcode != "abcd" || c.LinkType != "115" || !c.Transferable {
				t.Fatalf("unexpected direct candidate: %+v", c)
			}
		}
		if c.Locked && c.UnlockMeta != nil && c.UnlockMeta["share_id"] == "sh_locked_6" {
			foundLocked = true
			if c.CreditCost != 5 || c.UnlockMeta["resource_id"] != "res_6" || c.LinkType != "locked" {
				t.Fatalf("unexpected locked candidate: %+v", c)
			}
		}
	}
	if !foundDirect {
		t.Fatal("missing direct 115 candidate from search HTML")
	}
	if !foundLocked {
		t.Fatal("missing locked candidate extracted from 6th detail page")
	}
}

func TestDian115SearchJSONAndBlocked(t *testing.T) {
	ctx := context.Background()

	t.Run("JSON payload normalizes share_code and receive_code", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"data": {
					"items": [
						{
							"resource_name": "Oppenheimer 2023 4K HDR",
							"total_size_human": "64.2 GB",
							"published_at": "2026-02-01",
							"share_code": "sw3opp2023",
							"receive_code": "xy99"
						},
						{
							"title": "Oppenheimer Magnet Backup",
							"size": "18.5 GB",
							"url": "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"
						}
					]
				}
			}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Search(ctx, ProviderConfig{
			BaseURL: srv.URL,
			Cookie:  "session=json-ok",
		}, SearchQuery{Keyword: "Oppenheimer"})
		if err != nil {
			t.Fatalf("Search JSON unexpected error: %v", err)
		}
		if len(res.Candidates) != 2 {
			t.Fatalf("expected 2 candidates, got %d: %+v", len(res.Candidates), res.Candidates)
		}
		var found115, foundMagnet bool
		for _, c := range res.Candidates {
			if c.ShareURL == "https://115.com/s/sw3opp2023?password=xy99" {
				found115 = true
				if c.Passcode != "xy99" || c.SizeText != "64.2 GB" || c.PublishedAt != "2026-02-01" {
					t.Fatalf("unexpected 115 JSON candidate: %+v", c)
				}
			}
			if c.LinkType == "magnet" && strings.HasPrefix(c.Magnet, "magnet:?xt=urn:btih:0123456789abcdef") {
				foundMagnet = true
			}
		}
		if !found115 || !foundMagnet {
			t.Fatalf("missing expected JSON candidates: 115=%v magnet=%v cands=%+v", found115, foundMagnet, res.Candidates)
		}
	})

	t.Run("blocked search returns ErrBlocked immediately", func(t *testing.T) {
		var reqCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqCount.Add(1)
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><title>Just a moment...</title></html>`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		_, err := p.Search(ctx, ProviderConfig{
			BaseURL: srv.URL,
			Cookie:  "session=ok",
		}, SearchQuery{Keyword: "BlockedMovie"})
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked, got %v", err)
		}
		if reqCount.Load() != 1 {
			t.Fatalf("expected Search to stop immediately on ErrBlocked (1 request), got %d", reqCount.Load())
		}
	})
}

func TestDian115Checkin(t *testing.T) {
	ctx := context.Background()

	t.Run("success response", func(t *testing.T) {
		var gotBody, gotReferer, gotXRW, gotOrigin string
		var reqCount atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqCount.Add(1)
			if r.URL.Path != "/api/portal/signin" || r.Method != http.MethodPost {
				t.Errorf("unexpected checkin request: %s %s", r.Method, r.URL.Path)
			}
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			gotReferer = r.Header.Get("Referer")
			gotXRW = r.Header.Get("X-Requested-With")
			gotOrigin = r.Header.Get("Origin")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"award":10,"streak":4,"message":"签到成功，获得10积分"}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Checkin(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: "session=ok"})
		if err != nil {
			t.Fatalf("Checkin unexpected error: %v", err)
		}
		if !res.OK || res.Status != "ok" || res.Points != 10 || res.ContinuousDays != 4 {
			t.Fatalf("unexpected CheckinResult: %+v", res)
		}
		if reqCount.Load() != 1 {
			t.Fatalf("expected exactly 1 request (no beacon/challenge), got %d", reqCount.Load())
		}
		if gotBody != `{"mode":"normal"}` || gotXRW != "XMLHttpRequest" || gotOrigin != srv.URL || gotReferer != srv.URL+"/me/signin" {
			t.Fatalf("unexpected headers/body: body=%q xrw=%q origin=%q referer=%q", gotBody, gotXRW, gotOrigin, gotReferer)
		}
	})

	t.Run("already_signed response", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"already_signed":true,"streak":5,"msg":"今日已签到"}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Checkin(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: "session=ok"})
		if err != nil {
			t.Fatalf("Checkin unexpected error: %v", err)
		}
		if !res.OK || !res.AlreadyChecked || res.Status != "already_checked" || res.ContinuousDays != 5 {
			t.Fatalf("unexpected already_signed CheckinResult: %+v", res)
		}
	})

	t.Run("browser_proof_invalid returns ErrBlocked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"success":false,"error":"browser_proof_invalid"}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Checkin(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: "session=ok"})
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked, got %v", err)
		}
		if res == nil || res.OK || res.Status != "blocked" {
			t.Fatalf("unexpected CheckinResult: %+v", res)
		}
	})

	t.Run("HTTP 500 returns ErrOutcomeUncertain with zero retry", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`internal error`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Checkin(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: "session=ok"})
		if !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatalf("expected ErrOutcomeUncertain on 500, got %v", err)
		}
		if res == nil || res.OK || !res.OutcomeUnknown || res.Status != "uncertain" {
			t.Fatalf("unexpected CheckinResult: %+v", res)
		}
		if attempts.Load() != 1 {
			t.Fatalf("expected zero auto-retry (1 attempt), got %d", attempts.Load())
		}
	})

	t.Run("truncated Checkin response returns ErrOutcomeUncertain", func(t *testing.T) {
		var attempts atomic.Int32
		oversized := append([]byte(`{"success":true,"padding":"`), bytes.Repeat([]byte("a"), defaultMaxBodyBytes+64)...)
		oversized = append(oversized, []byte(`"}`)...)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(oversized)
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Checkin(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: "session=ok"})
		if !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatalf("expected ErrOutcomeUncertain on truncated Checkin response, got %v", err)
		}
		if res == nil || res.OK || !res.OutcomeUnknown || res.Status != "uncertain" {
			t.Fatalf("unexpected CheckinResult: %+v", res)
		}
		if attempts.Load() != 1 {
			t.Fatalf("expected zero auto-retry (1 attempt), got %d", attempts.Load())
		}
	})

	t.Run("ordinary 403 on Checkin returns ErrAuthRequired instead of ErrBlocked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"success":false,"message":"forbidden"}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Checkin(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: "session=ok"})
		if !errors.Is(err, ErrAuthRequired) {
			t.Fatalf("expected ErrAuthRequired on ordinary 403 Checkin, got %v", err)
		}
		if res == nil || res.OK || res.Status != "auth_required" {
			t.Fatalf("unexpected CheckinResult: %+v", res)
		}
	})
}

func TestDian115Unlock(t *testing.T) {
	ctx := context.Background()

	t.Run("success extracts 115 share URL", func(t *testing.T) {
		var gotPayload map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/portal/unlock" || r.Method != http.MethodPost {
				t.Errorf("unexpected unlock request: %s %s", r.Method, r.URL.Path)
			}
			_ = json.NewDecoder(r.Body).Decode(&gotPayload)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"share_code":"sw3unlocked","receive_code":"pass1234"}}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Unlock(ctx, ProviderConfig{
			BaseURL:   srv.URL,
			Cookie:    "session=ok",
			MaxCredit: 10,
		}, UnlockRequest{
			ExpectedCost: 5,
			Meta: map[string]any{
				"share_id":    "sh_101",
				"resource_id": "res_202",
				"unlock_cost": 5,
			},
		})
		if err != nil {
			t.Fatalf("Unlock unexpected error: %v", err)
		}
		if !res.OK || res.Status != "ok" || res.ShareURL != "https://115.com/s/sw3unlocked?password=pass1234" || res.Passcode != "pass1234" {
			t.Fatalf("unexpected UnlockResult: %+v", res)
		}
		if gotPayload["share_id"] != "sh_101" || gotPayload["resource_id"] != "res_202" {
			t.Fatalf("unexpected unlock payload: %+v", gotPayload)
		}
	})

	t.Run("cfg.MaxCredit == 0 rejects cost > 0 without issuing POST", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Unlock(ctx, ProviderConfig{
			BaseURL:   srv.URL,
			Cookie:    "session=ok",
			MaxCredit: 0,
		}, UnlockRequest{
			Meta: map[string]any{"share_id": "sh_1", "unlock_cost": 1},
		})
		if !errors.Is(err, ErrCreditLimitExceeded) {
			t.Fatalf("expected ErrCreditLimitExceeded, got %v", err)
		}
		if res == nil || res.OK || res.Status != "credit_exceeded" {
			t.Fatalf("unexpected UnlockResult: %+v", res)
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 POST requests when credit limit exceeded, got %d", hits.Load())
		}
	})

	t.Run("req.MaxCredit > cfg.MaxCredit cannot bypass cfg.MaxCredit ceiling", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		_, err := p.Unlock(ctx, ProviderConfig{
			BaseURL:   srv.URL,
			Cookie:    "session=ok",
			MaxCredit: 5,
		}, UnlockRequest{
			ExpectedCost: 10,
			MaxCredit:    100, // caller attempts to raise ceiling beyond cfg.MaxCredit
			Meta:         map[string]any{"share_id": "sh_2"},
		})
		if !errors.Is(err, ErrCreditLimitExceeded) {
			t.Fatalf("expected ErrCreditLimitExceeded, got %v", err)
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 POST requests when bypassing ceiling, got %d", hits.Load())
		}
	})

	t.Run("browser_proof_invalid returns ErrBlocked", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":false,"code":"browser_proof_invalid"}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Unlock(ctx, ProviderConfig{
			BaseURL:   srv.URL,
			Cookie:    "session=ok",
			MaxCredit: 10,
		}, UnlockRequest{
			ExpectedCost: 2,
			Meta:         map[string]any{"share_id": "sh_3"},
		})
		if !errors.Is(err, ErrBlocked) {
			t.Fatalf("expected ErrBlocked, got %v", err)
		}
		if res == nil || res.OK || res.Status != "blocked" {
			t.Fatalf("unexpected UnlockResult: %+v", res)
		}
	})

	t.Run("HTTP 502 returns ErrOutcomeUncertain with zero retry", func(t *testing.T) {
		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`bad gateway`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Unlock(ctx, ProviderConfig{
			BaseURL:   srv.URL,
			Cookie:    "session=ok",
			MaxCredit: 10,
		}, UnlockRequest{
			ExpectedCost: 2,
			Meta:         map[string]any{"share_id": "sh_4"},
		})
		if !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatalf("expected ErrOutcomeUncertain on 502, got %v", err)
		}
		if res == nil || res.OK || !res.OutcomeUnknown || res.Status != "uncertain" {
			t.Fatalf("unexpected UnlockResult: %+v", res)
		}
		if attempts.Load() != 1 {
			t.Fatalf("expected zero auto-retry (1 attempt), got %d", attempts.Load())
		}
	})

	t.Run("missing unlock price fails closed without issuing POST", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"share_code":"sw3shouldnotrun"}}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		// Neither ExpectedCost nor req.Meta specifies cost or free unlock marker -> must reject even with cfg.MaxCredit=0 or >0.
		for _, maxCred := range []int{0, 50} {
			res, err := p.Unlock(ctx, ProviderConfig{
				BaseURL:   srv.URL,
				Cookie:    "session=ok",
				MaxCredit: maxCred,
			}, UnlockRequest{
				Meta: map[string]any{"share_id": "sh_unknown_cost"},
			})
			if !errors.Is(err, ErrCreditLimitExceeded) {
				t.Fatalf("maxCred=%d: expected ErrCreditLimitExceeded for unknown unlock cost, got %v", maxCred, err)
			}
			if res == nil || res.OK || res.Status != "credit_exceeded" {
				t.Fatalf("maxCred=%d: unexpected UnlockResult: %+v", maxCred, res)
			}
		}
		if hits.Load() != 0 {
			t.Fatalf("expected 0 POST requests when unlock price is missing, got %d", hits.Load())
		}
	})

	t.Run("explicit free unlock or explicit zero cost succeeds with cfg.MaxCredit=0", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"share_code":"sw3free115","receive_code":"free"}}`))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		for name, meta := range map[string]map[string]any{
			"dian_free_unlock": {"share_id": "sh_free_1", "dian_free_unlock": true},
			"free_flag":        {"share_id": "sh_free_2", "free": true},
			"explicit_zero":    {"share_id": "sh_free_3", "unlock_cost": 0},
		} {
			res, err := p.Unlock(ctx, ProviderConfig{
				BaseURL:   srv.URL,
				Cookie:    "session=ok",
				MaxCredit: 0,
			}, UnlockRequest{Meta: meta})
			if err != nil {
				t.Fatalf("%s: expected free unlock success, got %v", name, err)
			}
			if !res.OK || res.ShareURL != "https://115.com/s/sw3free115?password=free" {
				t.Fatalf("%s: unexpected UnlockResult: %+v", name, res)
			}
		}
	})

	t.Run("truncated Unlock response returns ErrOutcomeUncertain", func(t *testing.T) {
		var attempts atomic.Int32
		oversized := append([]byte(`{"success":true,"data":{"share_code":"sw3trunc","pad":"`), bytes.Repeat([]byte("x"), defaultMaxBodyBytes+64)...)
		oversized = append(oversized, []byte(`"}}`)...)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attempts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(oversized)
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		res, err := p.Unlock(ctx, ProviderConfig{
			BaseURL:   srv.URL,
			Cookie:    "session=ok",
			MaxCredit: 10,
		}, UnlockRequest{
			ExpectedCost: 2,
			Meta:         map[string]any{"share_id": "sh_trunc"},
		})
		if !errors.Is(err, ErrOutcomeUncertain) {
			t.Fatalf("expected ErrOutcomeUncertain on truncated Unlock response, got %v", err)
		}
		if res == nil || res.OK || !res.OutcomeUnknown || res.Status != "uncertain" {
			t.Fatalf("unexpected UnlockResult: %+v", res)
		}
		if attempts.Load() != 1 {
			t.Fatalf("expected zero auto-retry (1 attempt), got %d", attempts.Load())
		}
	})
}

func TestDian115SecretRedaction(t *testing.T) {
	ctx := context.Background()
	rawCookie := "dian_sid=topsecret_cookie_token_987654321; uid=42"
	proxyCred := "secret_proxy_pass_12345"

	// Server echoes back cookie in an error message to verify redaction.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"success":false,"message":"rejected cookie %s"}`, rawCookie)))
	}))
	defer srv.Close()

	p := newDian115Provider(providerRuntime{allowPrivate: true})

	_, chkErr := p.Checkin(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: rawCookie})
	if chkErr == nil {
		t.Fatal("expected Checkin error")
	}
	if strings.Contains(chkErr.Error(), "topsecret_cookie_token_987654321") || strings.Contains(chkErr.Error(), rawCookie) {
		t.Fatalf("Checkin error leaked raw cookie: %v", chkErr)
	}

	_, ulkErr := p.Unlock(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: rawCookie, MaxCredit: 10}, UnlockRequest{
		ExpectedCost: 1,
		Meta:         map[string]any{"share_id": "sh_redact"},
	})
	if ulkErr == nil {
		t.Fatal("expected Unlock error")
	}
	if strings.Contains(ulkErr.Error(), "topsecret_cookie_token_987654321") || strings.Contains(ulkErr.Error(), rawCookie) {
		t.Fatalf("Unlock error leaked raw cookie: %v", ulkErr)
	}

	// Transport error with proxy credentials in URL must also redact proxy credentials & cookie.
	_, pingErr := p.Ping(ctx, ProviderConfig{
		BaseURL:  "http://127.0.0.1:1/",
		ProxyURL: fmt.Sprintf("http://proxyuser:%s@127.0.0.1:1", proxyCred),
		Cookie:   rawCookie,
	})
	if pingErr == nil {
		t.Fatal("expected Ping network error")
	}
	if strings.Contains(pingErr.Error(), proxyCred) || strings.Contains(pingErr.Error(), "topsecret_cookie_token_987654321") {
		t.Fatalf("Ping error leaked secret: %v", pingErr)
	}
}

func TestDian115CustomUserAgentAndHTTP200AntiBotDiagnostics(t *testing.T) {
	ctx := context.Background()

	t.Run("extra.user_agent applies to Ping Search Checkin and strips control chars", func(t *testing.T) {
		var (
			mu     sync.Mutex
			gotUAs []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			gotUAs = append(gotUAs, r.Header.Get("User-Agent"))
			mu.Unlock()
			switch r.URL.Path {
			case "/":
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<html><head><title>癫影首页</title></head><body><div data-user-name="测试用户">欢迎</div></body></html>`))
			case "/search":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":{"items":[{"title":"Interstellar 4K","share_code":"sw3ua1234","receive_code":"ok11"}]}}`))
			case "/api/portal/signin":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"success":true,"award":5,"streak":2,"message":"签到成功"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		rawUA := "  Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)\r\nX-Injected: evil\x00 Chrome/133.0.0.0  "
		wantUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)X-Injected: evil Chrome/133.0.0.0"

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		cfg := ProviderConfig{
			BaseURL: srv.URL,
			Cookie:  "session=valid-ua-cookie",
			Extra:   map[string]any{"user_agent": rawUA},
		}

		if res, err := p.Ping(ctx, cfg); err != nil || !res.OK {
			t.Fatalf("Ping failed: res=%+v err=%v", res, err)
		}
		if res, err := p.Search(ctx, cfg, SearchQuery{Keyword: "Interstellar"}); err != nil || len(res.Candidates) != 1 {
			t.Fatalf("Search failed: res=%+v err=%v", res, err)
		}
		if res, err := p.Checkin(ctx, cfg); err != nil || !res.OK {
			t.Fatalf("Checkin failed: res=%+v err=%v", res, err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(gotUAs) != 3 {
			t.Fatalf("expected 3 requests (Ping/Search/Checkin), got %d", len(gotUAs))
		}
		for i, ua := range gotUAs {
			if ua != wantUA {
				t.Fatalf("request %d User-Agent = %q, want %q", i, ua, wantUA)
			}
			if strings.ContainsAny(ua, "\r\n\x00") {
				t.Fatalf("request %d User-Agent still contains control characters: %q", i, ua)
			}
		}
	})

	t.Run("HTTP 200 normal HTML with Turnstile script and JS challenge strings is NOT misclassified", func(t *testing.T) {
		normalHTML := `<!doctype html><html><head><title>癫影 - 影视资源</title>` +
			`<script src="https://challenges.cloudflare.com/turnstile/v0/api.js"></script>` +
			`<script>const ERR_CODE="browser_proof_invalid"; const HINT="just a moment"; const ROUTE="browser-challenge";</script>` +
			`</head><body><div class="cf-turnstile"></div><div class="g-recaptcha"></div>` +
			`<div data-user-name="正常用户">欢迎回来</div>` +
			`<div class="resource-card"><h3 class="title">Dune 4K</h3><a href="https://115.com/s/sw3norm200?password=ab12">115</a></div>` +
			`</body></html>`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(normalHTML))
		}))
		defer srv.Close()

		p := newDian115Provider(providerRuntime{allowPrivate: true})
		cfg := ProviderConfig{BaseURL: srv.URL, Cookie: "session=normal-200"}

		pingRes, err := p.Ping(ctx, cfg)
		if err != nil || !pingRes.OK || pingRes.Username != "正常用户" {
			t.Fatalf("expected normal HTTP 200 HTML Ping to succeed, got res=%+v err=%v", pingRes, err)
		}
		searchRes, err := p.Search(ctx, cfg, SearchQuery{Keyword: "Dune"})
		if err != nil || len(searchRes.Candidates) != 1 {
			t.Fatalf("expected normal HTTP 200 HTML Search to succeed, got res=%+v err=%v", searchRes, err)
		}
	})

	t.Run("real challenge signals return ErrBlocked with sanitized diagnostics and no cookie leak", func(t *testing.T) {
		secretCookie := "cf_clearance=super_secret_cf_token_999"
		cases := []struct {
			name        string
			status      int
			headers     map[string]string
			contentType string
			body        string
			wantSignal  string
		}{
			{
				name:        "cf-mitigated challenge header",
				status:      http.StatusForbidden,
				headers:     map[string]string{"cf-mitigated": "challenge"},
				contentType: "text/html; charset=utf-8",
				body:        `<html><body>blocked</body></html>`,
				wantSignal:  "cf-mitigated",
			},
			{
				name:        "CF 403 page",
				status:      http.StatusForbidden,
				contentType: "text/html; charset=utf-8",
				body:        `<html><body>Cloudflare Access Denied</body></html>`,
				wantSignal:  "HTTP 403",
			},
			{
				name:        "CF 503 page",
				status:      http.StatusServiceUnavailable,
				contentType: "text/html; charset=utf-8",
				body:        `<html><head><title>Just a moment...</title></head><body>Checking your browser before accessing</body></html>`,
				wantSignal:  "HTTP 503",
			},
			{
				name:        "HTTP 200 Just a moment title",
				status:      http.StatusOK,
				contentType: "text/html; charset=utf-8",
				body:        `<html><head><title>Just a moment...</title></head><body>Please wait</body></html>`,
				wantSignal:  "title",
			},
			{
				name:        "HTTP 200 Cloudflare interstitial script",
				status:      http.StatusOK,
				contentType: "text/html; charset=utf-8",
				body:        `<html><head><title>Verify</title></head><body><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script></body></html>`,
				wantSignal:  "interstitial",
			},
			{
				name:        "HTTP 200 JSON browser_proof_invalid",
				status:      http.StatusOK,
				contentType: "application/json",
				body:        `{"error":"browser_proof_invalid"}`,
				wantSignal:  "browser_proof_invalid",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					for k, v := range tc.headers {
						w.Header().Set(k, v)
					}
					w.Header().Set("Content-Type", tc.contentType)
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer srv.Close()

				p := newDian115Provider(providerRuntime{allowPrivate: true})
				res, err := p.Ping(ctx, ProviderConfig{BaseURL: srv.URL, Cookie: secretCookie})
				if !errors.Is(err, ErrBlocked) {
					t.Fatalf("expected ErrBlocked, got err=%v res=%+v", err, res)
				}
				if res == nil || res.OK || res.Status != "blocked" {
					t.Fatalf("unexpected PingResult: %+v", res)
				}
				if !strings.Contains(err.Error(), tc.wantSignal) {
					t.Fatalf("expected diagnostic signal %q in error %q", tc.wantSignal, err.Error())
				}
				if !strings.Contains(err.Error(), "User-Agent") {
					t.Fatalf("expected UA/Cookie/proxy hint in error %q", err.Error())
				}
				if strings.Contains(err.Error(), "super_secret_cf_token_999") {
					t.Fatalf("error leaked cookie: %q", err.Error())
				}
			})
		}
	})
}
