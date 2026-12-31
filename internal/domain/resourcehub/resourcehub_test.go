package resourcehub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func newTestEnv(t *testing.T, secretKey []byte, extraOpts ...Option) (*Service, *db.Manager, *subscription.Service) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })

	subSvc := subscription.NewService(subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("subSvc.EnsureSchema: %v", err)
	}

	opts := []Option{
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, secretKey),
		WithSubscriptionService(subSvc),
		WithAllowPrivateNetworkForTest(true),
		WithPoWMinDuration(10 * time.Millisecond),
	}
	opts = append(opts, extraOpts...)
	svc := NewService(opts...)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("svc.EnsureSchema: %v", err)
	}
	return svc, mgr, subSvc
}

func TestDefaultSiteEnablementAndDian115Seed(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestEnv(t, []byte("test-key-1"))

	views, err := svc.ListProviders(ctx)
	if err != nil {
		t.Fatalf("ListProviders: %v", err)
	}
	if len(views) != 10 {
		t.Fatalf("expected 10 providers, got %d", len(views))
	}
	foundDian115 := false
	foundHHKan := false
	for _, v := range views {
		if v.Enabled != (v.ProviderKey == "sidhub") {
			t.Fatalf("provider %s has unexpected default enabled=%v", v.ProviderKey, v.Enabled)
		}
		if v.ProviderKey == "dian115" {
			foundDian115 = true
			if !v.Capabilities.RequiresCookie || !v.Capabilities.Search || !v.Capabilities.Ping || !v.Capabilities.Checkin || !v.Capabilities.Unlock {
				t.Fatalf("unexpected dian115 capabilities: %+v", v.Capabilities)
			}
		}
		if v.ProviderKey == "hhkan" {
			foundHHKan = true
			if v.BaseURL != "" || v.Priority != 50 || !v.Capabilities.Search || !v.Capabilities.Ping || !v.Capabilities.SupportsMagnet {
				t.Fatalf("unexpected hhkan seed view: %+v", v)
			}
		}
	}
	if !foundDian115 {
		t.Fatal("expected dian115 to be seeded disabled by default")
	}
	if !foundHHKan {
		t.Fatal("expected hhkan to be seeded disabled by default")
	}

	pingRes, err := svc.PingProvider(ctx, "dian115")
	if err != nil {
		t.Fatalf("PingProvider should return structured auth_required result without hard error, got err=%v", err)
	}
	if pingRes == nil || pingRes.OK || pingRes.Status != "auth_required" {
		t.Fatalf("expected auth_required for dian115 without cookie, got %+v", pingRes)
	}

	// Direct provider Ping must wrap ErrAuthRequired when Cookie is missing.
	p, err := svc.getProvider("dian115")
	if err != nil {
		t.Fatalf("getProvider(dian115): %v", err)
	}
	if _, err := p.Ping(ctx, ProviderConfig{}); !errors.Is(err, ErrAuthRequired) {
		t.Fatalf("expected ErrAuthRequired for dian115 Ping without cookie, got %v", err)
	}
}

func TestUnifiedSourcesShareProviderSettingsAndKeepExplicitDisable(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestEnv(t, []byte("synthetic-source-settings"))
	items, err := svc.ListSources(ctx)
	if err != nil || len(items) != 13 {
		t.Fatalf("unified sources: %d items, %v", len(items), err)
	}
	for i, key := range []string{"aiying", "hdhive", "tg_monitor", "sidhub"} {
		if items[i].Key != key || items[i].Priority != (i+1)*10 || !items[i].Enabled || items[i].MaxCredit != 0 {
			t.Fatalf("source %d: %+v", i, items[i])
		}
	}
	if items[4].Key != "hhkan" || items[4].Priority != 50 || items[4].Legacy || items[4].Enabled {
		t.Fatalf("source 4 (hhkan): %+v", items[4])
	}
	disabled := false
	priority := 7
	if err := svc.updateSources(ctx, []sourceUpdate{
		{Key: "sidhub", Enabled: &disabled},
		{Key: "mikan", Priority: &priority},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	items, err = svc.ListSources(ctx)
	if err != nil || items[0].Key != "mikan" || items[0].Priority != priority {
		t.Fatalf("sort update lost: %+v, %v", items, err)
	}
	cfg, err := svc.store.GetConfig(ctx, "sidhub")
	if err != nil || cfg.Enabled {
		t.Fatalf("SidHub disable was not persisted in provider configuration: %+v, %v", cfg, err)
	}
	enabled := true
	if err := svc.updateSources(ctx, []sourceUpdate{{Key: "sidhub", Enabled: &enabled}, {Key: "invalid"}}); err == nil {
		t.Fatal("invalid batch should fail")
	}
	cfg, err = svc.store.GetConfig(ctx, "sidhub")
	if err != nil || cfg.Enabled {
		t.Fatalf("invalid batch partially applied: %+v, %v", cfg, err)
	}
}

func TestDecryptFailurePreservesCiphertextAndRedactsView(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:     filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer mgr.Close()

	// 1. Save cookie with key A
	svcA := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("secret-key-A")))
	_ = svcA.EnsureSchema(ctx)
	secretCookie := "sid=super-secret-cookie-value-9988"
	if _, err := svcA.UpdateProvider(ctx, "mikan", ProviderConfigUpdateRequest{
		Cookie: secretCookie,
	}); err != nil {
		t.Fatalf("UpdateProvider key A: %v", err)
	}

	var rawBefore string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT cookie_enc FROM resource_provider_configs WHERE provider_key = 'mikan'`).Scan(&rawBefore); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rawBefore, encPrefix) || strings.Contains(rawBefore, "super-secret") {
		t.Fatalf("expected AES-256-GCM ciphertext, got %q", rawBefore)
	}

	// 2. Reopen with wrong key B: decryption fails, view MUST still report has_cookie=true with masked placeholder
	svcB := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("secret-key-B")))
	views, err := svcB.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var mikanView ProviderConfigView
	for _, v := range views {
		if v.ProviderKey == "mikan" {
			mikanView = v
		}
	}
	if !mikanView.HasCookie || mikanView.CookieMasked != "****" {
		t.Fatalf("expected has_cookie=true and masked placeholder on decrypt failure, got %+v", mikanView)
	}

	// 3. Update non-secret field (enabled=true) with wrong key B and empty/placeholder Cookie -> MUST preserve raw ciphertext!
	en := true
	if _, err := svcB.UpdateProvider(ctx, "mikan", ProviderConfigUpdateRequest{
		Enabled: &en,
		Cookie:  "****",
	}); err != nil {
		t.Fatalf("UpdateProvider key B: %v", err)
	}
	var rawAfter string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT cookie_enc FROM resource_provider_configs WHERE provider_key = 'mikan'`).Scan(&rawAfter); err != nil {
		t.Fatal(err)
	}
	if rawAfter != rawBefore {
		t.Fatalf("expected raw ciphertext preserved verbatim on decrypt failure: before=%q after=%q", rawBefore, rawAfter)
	}

	// 4. Reopen with original key A -> plaintext cookie still intact!
	cfgA, err := svcA.store.GetConfig(ctx, "mikan")
	if err != nil {
		t.Fatal(err)
	}
	if cfgA.Cookie != secretCookie {
		t.Fatalf("expected preserved cookie %q, got %q", secretCookie, cfgA.Cookie)
	}

	// 5. Explicit ClearCookie clears it even under key B.
	if _, err := svcB.UpdateProvider(ctx, "mikan", ProviderConfigUpdateRequest{ClearCookie: true}); err != nil {
		t.Fatal(err)
	}
	var rawCleared string
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT cookie_enc FROM resource_provider_configs WHERE provider_key = 'mikan'`).Scan(&rawCleared)
	if rawCleared != "" {
		t.Fatalf("expected cleared ciphertext, got %q", rawCleared)
	}
}

func TestSSRFAndCrossHostRedirectHeaderScrubbing(t *testing.T) {
	// 1. ValidateExternalURL blocks schemes and private/loopback IPs when allowPrivate=false
	badURLs := []string{
		"file:///etc/passwd",
		"ftp://example.com/a",
		"http://127.0.0.1:8080/",
		"http://localhost/admin",
		"http://10.0.0.1/",
		"http://172.16.0.1/",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]/",
		"http://100.64.0.1/",
	}
	for _, raw := range badURLs {
		if _, err := ValidateExternalURL(raw, false); err == nil {
			t.Fatalf("expected SSRF block for %q", raw)
		}
	}
	if _, err := ValidateExternalURL("https://mikanani.me/", false); err != nil {
		t.Fatalf("expected valid public https URL, got %v", err)
	}

	// Production service rejects private base URLs and permits LAN proxy URLs
	ctx := context.Background()
	svcProd, _, _ := newTestEnv(t, []byte("k"), WithAllowPrivateNetworkForTest(false))
	badBase := "http://127.0.0.1:9999/"
	if _, err := svcProd.UpdateProvider(ctx, "mikan", ProviderConfigUpdateRequest{BaseURL: &badBase}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked for loopback base_url, got %v", err)
	}
	badProxy := "http://10.0.0.2:7890"
	if _, err := svcProd.UpdateProvider(ctx, "mikan", ProviderConfigUpdateRequest{ProxyURL: &badProxy}); err != nil {
		t.Fatalf("private proxy_url rejected: %v", err)
	}

	// 2. Cross-host redirect strips Cookie, Authorization, x-api-key, x-app-key, x-app-user-token, X-CSRFToken
	var leakedHeaders http.Header
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakedHeaders = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer targetSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/dest", http.StatusFound)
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
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, originSrv.URL+"/start", nil)
	req.Header.Set("Cookie", "sid=secret")
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("x-api-key", "secret-api-key")
	req.Header.Set("x-app-key", "secret-app-key")
	req.Header.Set("x-app-user-token", "secret-user-token")
	req.Header.Set("X-CSRFToken", "secret-csrf")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatalf("redirect request failed: %v", err)
	}
	resp.Body.Close()

	for _, hdr := range sensitiveRedirectHeaders {
		if got := leakedHeaders.Get(hdr); got != "" {
			t.Fatalf("sensitive header %q leaked across host redirect: %q", hdr, got)
		}
	}

	// 3. Max redirects (> 10 hops) rejected
	loopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	defer loopSrv.Close()
	loopReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, loopSrv.URL+"/loop", nil)
	if _, err := hc.Do(loopReq); err == nil {
		t.Fatal("expected error when redirects exceed maxRedirectHops")
	}
}

func TestAdapterMikanLoginAndSearchWithDetailEnrich(t *testing.T) {
	ctx := context.Background()
	var loginPosted atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Account/Login" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<form id="loginForm" action="/Account/Login"><input name="__RequestVerificationToken" type="hidden" value="tok123"></form>`))
		case r.URL.Path == "/Account/Login" && r.Method == http.MethodPost:
			_ = r.ParseForm()
			if r.Form.Get("__RequestVerificationToken") != "tok123" || r.Form.Get("UserName") != "alice" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			loginPosted.Add(1)
			http.SetCookie(w, &http.Cookie{Name: ".AspNetCore.Identity", Value: "ok"})
			w.WriteHeader(http.StatusOK)
		case r.URL.Path == "/Home/MyBangumi":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<form id="logoutForm"></form>`))
		case r.URL.Path == "/Home/Search":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`
				<html><body>
				<a class="subgroup-longname" data-subgroupid="12">LoliHouse</a>
				<a class="subgroup-longname" data-subgroupid="0">显示全部</a>
				<table>
					<tr class="js-search-results-row">
						<td><input class="js-episode-select" data-magnet="magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"></td>
						<td><a class="magnet-link-wrap" href="/Home/Episode/abcdef0123456789abcdef0123456789">[LoliHouse] Frieren - 01 [1080p][简繁]</a></td>
						<td>680 MB</td>
						<td>2026-01-01</td>
					</tr>
					<tr class="js-search-results-row">
						<td></td>
						<td><a class="magnet-link-wrap" href="/Home/Episode/fedcba9876543210fedcba9876543210">Frieren - 02 [1080p]</a></td>
						<td>710 MB</td>
						<td>2026-01-08</td>
					</tr>
				</table></body></html>
			`))
		case r.URL.Path == "/Home/Episode/fedcba9876543210fedcba9876543210":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`
				<html><body>
				<p class="bangumi-info">字幕组：<a>ANi</a></p>
				<div class="leftbar-nav"><a href="magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa">磁力下载</a></div>
				<div class="bangumi-poster" style="background-image:url('/images/poster1.jpg')"></div>
				</body></html>
			`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	svc, _, _ := newTestEnv(t, []byte("mikan-key"))
	en := true
	base := srv.URL + "/"
	user := "alice"
	_, err := svc.UpdateProvider(ctx, "mikan", ProviderConfigUpdateRequest{
		Enabled:  &en,
		BaseURL:  &base,
		Username: &user,
		Password: "pw",
	})
	if err != nil {
		t.Fatal(err)
	}

	pingRes, err := svc.PingProvider(ctx, "mikan")
	if err != nil || !pingRes.OK || loginPosted.Load() != 1 {
		t.Fatalf("mikan ping failed: res=%+v err=%v", pingRes, err)
	}

	searchRes, err := svc.Search(ctx, SearchQuery{Keyword: "Frieren", Providers: []string{"mikan"}})
	if err != nil {
		t.Fatalf("mikan search: %v", err)
	}
	if len(searchRes.Candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(searchRes.Candidates))
	}
	foundANi := false
	for _, c := range searchRes.Candidates {
		if c.Subgroup == "ANi" && strings.Contains(c.Magnet, "aaaaaaa") && strings.HasSuffix(c.PosterURL, "/images/poster1.jpg") {
			foundANi = true
		}
	}
	if !foundANi {
		t.Fatalf("expected detail-enriched ANi magnet & poster, got %+v", searchRes.Candidates)
	}
}

func TestAdapterGuanyingPoWAndJSObjectParser(t *testing.T) {
	// Direct math/big PoW test: x=3, t=3 => (((3^2)^2)^2) = 3^8 = 6561; mod 0x64 (100) = 61 = 0x3d
	yHex, err := SolveGuanyingPoW("64", "3", 3)
	if err != nil || yHex != "3d" {
		t.Fatalf("SolveGuanyingPoW = (%q, %v), want (3d, nil)", yHex, err)
	}
	// Bracket-depth JS object extractor with escaped quotes & braces inside string
	sampleJS := `var x = 1; _obj.search = {"l":[{"title":"Movie {A} \"quote\"","url":"https://115.com/s/sw123","pw":"ab12"}]}; var z = 2;`
	obj, ok := ExtractJSObject(sampleJS, "_obj.search")
	if !ok || !strings.Contains(obj, `"pw":"ab12"`) {
		t.Fatalf("ExtractJSObject failed: ok=%v obj=%q", ok, obj)
	}

	ctx := context.Background()
	var powSolved atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/res/pow":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"N":"64","x":"3","t":3}`))
				return
			}
			_ = r.ParseForm()
			if r.Form.Get("y") == "3d" {
				powSolved.Store(true)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"success":true}`))
				return
			}
			w.WriteHeader(http.StatusForbidden)
		case "/search":
			if !powSolved.Load() {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<html><body>浏览器安全验证 /res/pow powSolve()</body></html>`))
				return
			}
			w.Header().Set("Content-Type", "text/html")
			if r.URL.Query().Get("type") == "5" {
				_, _ = w.Write([]byte(`<script>_obj.search = {"l":[{"title":"Dune 2024 4K REMUX 中字","url":"https://115.com/s/swgy01","pw":"1234","time":"2026-01-01"}]};</script>`))
				return
			}
			_, _ = w.Write([]byte(`<script>_obj.search = {"l":[{"title":"Dune 2024 1080p WEB-DL","size":"8.5 GB","seeds":"12","d":"/bt/detail1","i":"d1"}]};</script>`))
		case "/bt/detail1":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<script>_obj.bt = {"magnet":"magnet:?xt=urn:btih:1111111111111111111111111111111111111111"};</script>`))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<script>_obj.header = {"u":{"n":"tester","t":"VIP"}};</script>`))
		}
	}))
	defer srv.Close()

	svc, _, _ := newTestEnv(t, []byte("gy-key"))
	en := true
	base := srv.URL + "/"
	_, _ = svc.UpdateProvider(ctx, "guanying", ProviderConfigUpdateRequest{
		Enabled:    &en,
		BaseURL:    &base,
		MirrorURLs: []string{base},
	})

	ping, err := svc.PingProvider(ctx, "guanying")
	if err != nil || !ping.OK || ping.Username != "tester" {
		t.Fatalf("guanying ping failed: %+v err=%v", ping, err)
	}
	res, err := svc.Search(ctx, SearchQuery{Keyword: "Dune", Providers: []string{"guanying"}})
	if err != nil {
		t.Fatalf("guanying search: %v", err)
	}
	if !powSolved.Load() {
		t.Fatal("expected PoW solver to be invoked and verified")
	}
	if len(res.Candidates) != 2 {
		t.Fatalf("expected 2 candidates (115 + magnet), got %d", len(res.Candidates))
	}
	if res.Candidates[0].LinkType != "115" || !strings.Contains(res.Candidates[0].ShareURL, "password=1234") {
		t.Fatalf("expected top ranked 115 candidate with ?password=1234, got %+v", res.Candidates[0])
	}
}

func TestAdapterWN4KBlockedAndTransferableFilter(t *testing.T) {
	ctx := context.Background()
	cfSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Just a moment...</title></head><body class="cf-chl-widget">Turnstile</body></html>`))
	}))
	defer cfSrv.Close()

	svc, _, _ := newTestEnv(t, []byte("wn-key"))
	en := true
	cfBase := cfSrv.URL
	_, _ = svc.UpdateProvider(ctx, "wn4k", ProviderConfigUpdateRequest{Enabled: &en, BaseURL: &cfBase, Cookie: "uid=1"})
	ping, err := svc.PingProvider(ctx, "wn4k")
	if err != nil {
		t.Fatalf("PingProvider should return structured result, got err=%v", err)
	}
	if ping.OK || ping.Status != "blocked" {
		t.Fatalf("expected wn4k CF blocked status, got %+v", ping)
	}

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/checkin.html":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":"1001","msg":"今日已签到"}`))
		case "/vodsearch/-------------/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<a class="video-card" href="/voddetail/101/">Dune</a>`))
		case "/voddetail/101/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`
				<h1 class="premium-title">沙丘2 2024 4K</h1>
				<div class="pan-link-item"><span class="pan-link-title">115原盘</span><div class="pan-link-actions"><a href="https://115.com/s/swwn4k1?password=abcd">打开</a></div></div>
				<div class="pan-link-item"><span class="pan-link-title">夸克网盘</span><div class="pan-link-actions"><a href="https://pan.quark.cn/s/quark123">打开</a></div></div>
			`))
		}
	}))
	defer okSrv.Close()

	okBase := okSrv.URL
	_, _ = svc.UpdateProvider(ctx, "wn4k", ProviderConfigUpdateRequest{BaseURL: &okBase})
	chk, err := svc.CheckinProvider(ctx, "wn4k")
	if err != nil || !chk.OK || !chk.AlreadyChecked {
		t.Fatalf("wn4k checkin failed: %+v err=%v", chk, err)
	}
	sr, err := svc.Search(ctx, SearchQuery{Keyword: "沙丘2", Providers: []string{"wn4k"}})
	if err != nil || len(sr.Candidates) != 2 {
		t.Fatalf("wn4k search failed: res=%+v err=%v", sr, err)
	}
	for _, c := range sr.Candidates {
		if c.LinkType == "115" && !c.Transferable {
			t.Fatal("expected 115 link to be transferable")
		}
		if strings.Contains(c.URL, "quark.cn") && c.Transferable {
			t.Fatal("expected non-115/magnet/ed2k link (quark) to NOT be transferable")
		}
	}
}

func TestAdapterFrameHDRCheckinSearchAndCSRFUnlock(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/checkin.php":
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"success":true,"data":{"has_checked_today":false,"csrf_token":"fh-csrf-1","points":100}}`))
				return
			}
			_ = r.ParseForm()
			if r.Form.Get("csrf_token") != "fh-csrf-1" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"message":"签到+5分","data":{"continuous_days":3,"total_days":10,"points":105}}`))
		case "/search.php":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<div class="resource-card" onclick="location.href='detail.php?id=88'"><h3 class="card-title">Interstellar 2014 4K REMUX</h3><span class="card-meta">2014</span></div>`))
		case "/detail.php":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`
				<script>var _csrfToken = 'detail-csrf-99';</script>
				<div class="disk-content" data-disk="115网盘">
					<div class="download-link"><span>已解锁</span><button onclick="copyToClipboard('https://115.com/s/swfh01', 'pw88', '101')">复制</button></div>
					<div class="download-link"><span>需积分</span><button onclick="purchaseLink(202, 15)">解锁</button></div>
				</div>
			`))
		case "/api/purchase_link.php":
			_ = r.ParseForm()
			if r.Form.Get("link_id") != "202" || r.Form.Get("csrf_token") != "detail-csrf-99" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"success":true,"data":{"url":"https://115.com/s/swfh202","password":"uk22"}}`))
		}
	}))
	defer srv.Close()

	svc, _, _ := newTestEnv(t, []byte("fh-key"))
	en := true
	base := srv.URL + "/"
	maxC := 20
	_, _ = svc.UpdateProvider(ctx, "framehdr", ProviderConfigUpdateRequest{
		Enabled:   &en,
		BaseURL:   &base,
		Cookie:    "PHPSESSID=ok",
		MaxCredit: &maxC,
	})

	chk, err := svc.CheckinProvider(ctx, "framehdr")
	if err != nil || !chk.OK || chk.Points != 105 {
		t.Fatalf("framehdr checkin failed: %+v err=%v", chk, err)
	}
	sr, err := svc.Search(ctx, SearchQuery{Keyword: "Interstellar", Providers: []string{"framehdr"}})
	if err != nil || len(sr.Candidates) != 2 {
		t.Fatalf("framehdr search failed: %+v err=%v", sr, err)
	}
	unlock, err := svc.UnlockCandidate(ctx, "framehdr", UnlockRequest{
		LinkID:       "202",
		DetailURL:    srv.URL + "/detail.php?id=88",
		ExpectedCost: 15,
	})
	if err != nil || !unlock.OK || !strings.Contains(unlock.ShareURL, "password=uk22") {
		t.Fatalf("framehdr unlock failed: %+v err=%v", unlock, err)
	}
}

func TestAdapterQuanyibaoNuxtRefPoolMaxCreditAndNoReplay(t *testing.T) {
	// 1. Pure-Go #__NUXT_DATA__ JSON reference-pool decoding test
	nuxtHTML := `<html><script id="__NUXT_DATA__" type="application/json">[["ShallowReactive",1],{"state":2},{"path":3,"renderVersion":4,"args":5,"reloadIds":6,"authContentModuleIds":7},"/account/checkin","v2026",{"tab":8},[9],[10],"daily","m1","a1"]</script></html>`
	decoded, err := DecodeNuxtData(nuxtHTML)
	if err != nil {
		t.Fatalf("DecodeNuxtData: %v", err)
	}
	args := extractPageDataArgsFromNuxt(decoded)
	if args == nil || stringifyAny(args["path"]) != "/account/checkin" || stringifyAny(args["renderVersion"]) != "v2026" {
		t.Fatalf("unexpected decoded Nuxt pageData args: %+v", args)
	}

	ctx := context.Background()
	var payCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/film/catalog":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"postId":"555","identityKey":"tmdb:movie:693134","title":"沙丘2"}]}`))
		case "/api/film/title/555":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"gqMetas":{"list":[{"title":"沙丘2 2160p REMUX","filmResourceStatus":"published","cost":50,"unlocked":false,"urls":[""]}]}}}`))
		case "/api/request":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["action"] == "mutates.pay" {
				payCalls.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":"upstream 500"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"viewer":{"databaseId":1}}}`))
		}
	}))
	defer srv.Close()

	svc, _, _ := newTestEnv(t, []byte("qyb-key"))
	en := true
	base := srv.URL
	maxC := 30
	_, _ = svc.UpdateProvider(ctx, "quanyibao", ProviderConfigUpdateRequest{
		Enabled:   &en,
		BaseURL:   &base,
		Cookie:    "qyb=ok",
		MaxCredit: &maxC,
	})

	sr, err := svc.Search(ctx, SearchQuery{Keyword: "沙丘2", TMDBID: 693134, MediaType: "movie", Providers: []string{"quanyibao"}})
	if err != nil || len(sr.Candidates) != 1 || !sr.Candidates[0].Locked || sr.Candidates[0].CreditCost != 50 {
		t.Fatalf("quanyibao search failed: %+v err=%v", sr, err)
	}

	// Exceeds max_credit (50 > 30) -> MUST refuse before sending mutates.pay!
	uRes, err := svc.UnlockCandidate(ctx, "quanyibao", UnlockRequest{PostID: "555", ExpectedCost: 50})
	if !errors.Is(err, ErrCreditLimitExceeded) || uRes.Status != "credit_exceeded" || payCalls.Load() != 0 {
		t.Fatalf("expected credit_exceeded with 0 pay calls, got res=%+v err=%v calls=%d", uRes, err, payCalls.Load())
	}

	// Within max_credit (20 <= 30), server returns 500 -> MUST mark uncertain with ZERO replay (calls == 1)!
	uRes2, err := svc.UnlockCandidate(ctx, "quanyibao", UnlockRequest{PostID: "555", ExpectedCost: 20})
	if !errors.Is(err, ErrOutcomeUncertain) || !uRes2.OutcomeUnknown || payCalls.Load() != 1 {
		t.Fatalf("expected ErrOutcomeUncertain with exact 1 call, got res=%+v err=%v calls=%d", uRes2, err, payCalls.Load())
	}
}

func TestAdapterJuyingZeroHardcodedCredsLegacyRejectionAndNoRetry(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestEnv(t, []byte("jy-key"))

	// 1. Legacy domain share.huamucang.top MUST be rejected
	legacy := "https://share.huamucang.top/"
	if _, err := svc.UpdateProvider(ctx, "juying", ProviderConfigUpdateRequest{BaseURL: &legacy}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for legacy juying host, got %v", err)
	}

	// 2. Zero hardcoded credentials: Ping without user-configured api_id/api_key MUST fail auth_required
	pingUnset, err := svc.PingProvider(ctx, "juying")
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if pingUnset.OK || pingUnset.Status != "auth_required" {
		t.Fatalf("expected auth_required without user creds, got %+v", pingUnset)
	}

	// 3. Token rotation + CSRF + outcome_unknown NO-retry on mutating 5xx
	var checkinPostCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/dev/movies/":
			if r.Header.Get("x-app-id") != "user-app-id" || r.Header.Get("x-app-key") != "user-app-key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"id":77,"title":"Oppenheimer"}]}`))
		case "/api/dev/movie/77/resources/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"id":"r1","title":"Oppenheimer 2160p REMUX","url":"https://115.com/s/swjy77","password":"op77"}]}`))
		case "/api/app/checkin/stats/":
			w.Header().Set("x-refreshed-token", "rotated-token-v2")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"checked_in_today":false}`))
		case "/api/csrf/":
			http.SetCookie(w, &http.Cookie{Name: "csrftoken", Value: "jy-csrf-abc"})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"csrftoken":"jy-csrf-abc"}`))
		case "/api/app/checkin/do/":
			checkinPostCalls.Add(1)
			if r.Header.Get("X-CSRFToken") != "jy-csrf-abc" || r.Header.Get("x-app-user-token") != "rotated-token-v2" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusBadGateway) // 502 -> outcome_unknown, ZERO auto-retry!
			_, _ = w.Write([]byte(`bad gateway`))
		}
	}))
	defer srv.Close()

	en := true
	base := srv.URL + "/"
	_, err = svc.UpdateProvider(ctx, "juying", ProviderConfigUpdateRequest{
		Enabled:  &en,
		BaseURL:  &base,
		APIID:    "user-app-id",
		APIKey:   "user-app-key",
		AppToken: "initial-token-v1",
	})
	if err != nil {
		t.Fatal(err)
	}

	sr, err := svc.Search(ctx, SearchQuery{Keyword: "Oppenheimer", Providers: []string{"juying"}})
	if err != nil || len(sr.Candidates) != 1 || !strings.Contains(sr.Candidates[0].ShareURL, "password=op77") {
		t.Fatalf("juying search failed: %+v err=%v", sr, err)
	}

	// Switch to App-only credentials before verifying App API checkin token rotation + CSRF + 502 no-retry,
	// since Dev API credentials now take priority over App API for checkin.
	if _, err := svc.UpdateProvider(ctx, "juying", ProviderConfigUpdateRequest{
		ClearAPIID:  true,
		ClearAPIKey: true,
	}); err != nil {
		t.Fatal(err)
	}

	chk, err := svc.CheckinProvider(ctx, "juying")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if chk.OK || !chk.OutcomeUnknown || chk.Status != "uncertain" || checkinPostCalls.Load() != 1 {
		t.Fatalf("expected uncertain no-retry with 1 call, got res=%+v calls=%d", chk, checkinPostCalls.Load())
	}
	// Verify rotated token was persisted
	cfgAfter, _ := svc.store.GetConfig(ctx, "juying")
	if cfgAfter.AppToken != "rotated-token-v2" {
		t.Fatalf("expected rotated token persisted, got %q", cfgAfter.AppToken)
	}
}

func TestAdapterSidhubAndGimyCFBlockedAndDecoding(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestEnv(t, []byte("sg-key"))

	// SidHub ignores/rejects legacy seedhub.pro
	leg := "https://seedhub.pro/"
	if _, err := svc.UpdateProvider(ctx, "sidhub", ProviderConfigUpdateRequest{BaseURL: &leg}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected legacy sidhub domain rejection, got %v", err)
	}

	// SidHub CF blocked + base64 magnet decoding
	mag := "magnet:?xt=urn:btih:2222222222222222222222222222222222222222"
	b64Mag := base64.StdEncoding.EncodeToString([]byte(mag))
	shSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/cf":
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
		case strings.HasPrefix(r.URL.Path, "/s/"):
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<div class="cover"><a class="image" href="/movies/303/"><h2>Avatar</h2></a></div>`))
		case r.URL.Path == "/movies/303/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<ul class="seeds"><li><a href="/link_start/?seed_id=9">Avatar 2160p</a><code class="size">18.2 GB</code></li></ul>`))
		case r.URL.Path == "/link_start/":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(fmt.Sprintf(`<script>const link = window.atob('%s');</script>`, b64Mag)))
		}
	}))
	defer shSrv.Close()

	en := true
	shBase := shSrv.URL + "/"
	_, _ = svc.UpdateProvider(ctx, "sidhub", ProviderConfigUpdateRequest{Enabled: &en, BaseURL: &shBase, MirrorURLs: []string{shBase}})
	sr, err := svc.Search(ctx, SearchQuery{Keyword: "Avatar", Providers: []string{"sidhub"}})
	if err != nil || len(sr.Candidates) != 1 || sr.Candidates[0].Magnet != mag {
		t.Fatalf("sidhub base64 magnet decode failed: %+v err=%v", sr, err)
	}

	// Gimy CF blocked + suggest JSON + locked button + checkin probe
	gimySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.php/ajax/suggest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"list":[{"id":808,"name":"剧迷测试 1080p"}]}`))
		case "/index.php/vod/down/id/808/sid/1/nid/1.html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<div>https://115cdn.com/s/swgimy8?password=gm88</div><a class="down-unlock-btn" data-id="808" data-points="5">解锁</a>`))
		case "/user/ajax_sign.html":
			w.WriteHeader(http.StatusNotFound)
		case "/index.php/user/ajax_sign.html":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":1,"msg":"签到成功"}`))
		default:
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	defer gimySrv.Close()

	gBase := gimySrv.URL + "/"
	_, _ = svc.UpdateProvider(ctx, "gimy", ProviderConfigUpdateRequest{Enabled: &en, BaseURL: &gBase, Cookie: "gimy=ok"})
	gPing, _ := svc.PingProvider(ctx, "gimy")
	if gPing.OK || gPing.Status != "blocked" {
		t.Fatalf("expected gimy CF blocked on root, got %+v", gPing)
	}
	gChk, _ := svc.CheckinProvider(ctx, "gimy")
	if !gChk.OK {
		t.Fatalf("expected gimy checkin probe success, got %+v", gChk)
	}
	gSearch, err := svc.Search(ctx, SearchQuery{Keyword: "剧迷", Providers: []string{"gimy"}})
	if err != nil || len(gSearch.Candidates) != 2 {
		t.Fatalf("gimy search failed: %+v err=%v", gSearch, err)
	}
}

func TestBatch115LinkCheckerNormalizationCacheAndStatuses(t *testing.T) {
	ctx := context.Background()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		code := r.URL.Query().Get("share_code")
		if r.Header.Get("Referer") != "https://115.com/s/"+code {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch code {
		case "valid01":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":true,"data":{"list":[{"n":"ok.mkv"}]}}`))
		case "dead02":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"state":false,"error":"该分享链接已失效"}`))
		case "redir03":
			http.Redirect(w, r, "https://example.com/", http.StatusFound)
		default:
			w.WriteHeader(http.StatusBadGateway)
		}
	}))
	defer srv.Close()

	checker := NewLinkChecker115("", true, nil)
	checker.endpoint = srv.URL

	urls := []string{
		"https://www.115cdn.com/s/valid01?pwd=ab12",
		"https://115.com/s/dead02",
		"https://115.com/s/redir03",
		"https://115.com/s/err04",
		"115://file.mkv|123|abc",
		"magnet:?xt=urn:btih:3333333333333333333333333333333333333333",
		"ed2k://|file|test.mkv|100|0123456789abcdef0123456789abcdef|/",
	}
	res := checker.CheckBatch(ctx, urls)
	want := []string{"valid", "invalid", "unknown", "unknown", "unsupported", "unsupported", "unsupported"}
	for i, wStatus := range want {
		if res[i].Status != wStatus {
			t.Fatalf("url[%d]=%q got status=%q want=%q (msg=%q)", i, urls[i], res[i].Status, wStatus, res[i].Message)
		}
	}
	if res[0].ReceiveCode != "ab12" || res[0].NormalizedURL != "https://115.com/s/valid01?password=ab12" {
		t.Fatalf("unexpected normalization: %+v", res[0])
	}

	// Second call for valid01 MUST hit cache (server hits unchanged)
	beforeHits := hits.Load()
	cached := checker.CheckOne(ctx, "https://115.com/s/valid01?password=ab12")
	if !cached.Cached || cached.Status != "valid" || hits.Load() != beforeHits {
		t.Fatalf("expected cache hit for valid01, got %+v hits=%d->%d", cached, beforeHits, hits.Load())
	}
}

func TestWhitelistExternalLinkExpander(t *testing.T) {
	// Strict production whitelist check
	for _, okURL := range []string{"https://telegra.ph/page-1", "https://graph.org/p", "https://tgraph.xyz/x"} {
		if !IsWhitelistedExpandHost(okURL) {
			t.Fatalf("expected whitelisted: %s", okURL)
		}
	}
	for _, badURL := range []string{"https://evil.example.com/a", "https://telegra.ph.evil.com/a", "http://127.0.0.1/a"} {
		if IsWhitelistedExpandHost(badURL) {
			t.Fatalf("expected rejected by whitelist: %s", badURL)
		}
	}

	var depth3Hit atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/p1":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(fmt.Sprintf(`<p>https://115.com/s/swexp1</p><a href="%s/p2">next</a><a href="%s/bin">bin</a>`, srv.URL, srv.URL)))
		case "/p2":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(fmt.Sprintf(`magnet:?xt=urn:btih:4444444444444444444444444444444444444444 %s/p3`, srv.URL)))
		case "/p3":
			depth3Hit.Add(1)
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(`https://115.com/s/swdepth3`))
		case "/bin":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte(`https://115.com/s/swbinary`))
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	exp := NewLinkExpander("", true, nil)
	exp.extraAllowedHosts = map[string]struct{}{u.Host: {}}
	links := exp.ExpandURLs(context.Background(), []string{srv.URL + "/p1", "https://not-whitelisted.example/p"})

	found1, found2, foundBin := false, false, false
	for _, l := range links {
		if l.URL == "https://115.com/s/swexp1" {
			found1 = true
		}
		if strings.HasPrefix(l.URL, "magnet:?xt=urn:btih:4444") {
			found2 = true
		}
		if strings.Contains(l.URL, "swbinary") {
			foundBin = true
		}
	}
	if !found1 || !found2 || foundBin || depth3Hit.Load() != 0 {
		t.Fatalf("unexpected expansion results: links=%+v depth3Hits=%d", links, depth3Hit.Load())
	}
}

func TestScorerPhase1ARuleGateSnapshotsAndVerifiers(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestEnv(t, []byte("score-key"))

	cands := []Candidate{
		{ID: "1", Provider: "guanying", Title: "Movie.2024.2160p.UHD.BluRay.DIY.BDMV.iso", Filename: "Movie.2024.2160p.UHD.BluRay.DIY.BDMV.iso", LinkType: "115", ShareURL: "https://115.com/s/swiso1", Transferable: true},
		{ID: "2", Provider: "guanying", Title: "Movie/BDMV/STREAM/00001.m2ts", Filename: "Movie/BDMV/STREAM/00001.m2ts", LinkType: "115", ShareURL: "https://115.com/s/swm2ts", Transferable: true},
		{ID: "3", Provider: "mikan", Title: "Movie.2024.1080p.澳门新葡京.博彩.mkv", LinkType: "magnet", Magnet: "magnet:?xt=urn:btih:5555555555555555555555555555555555555555", Transferable: true},
		{ID: "4", Provider: "framehdr", Title: "Movie.2024.2160p.REMUX.Dolby.Vision.Atmos.中字.mkv", LinkType: "115", ShareURL: "https://115.com/s/swbest", UseCount: 40, Transferable: true},
		{ID: "5", Provider: "mikan", Title: "Movie.2024.2160p.REMUX.Dolby.Vision.Atmos.中字.mkv", LinkType: "magnet", Magnet: "magnet:?xt=urn:btih:6666666666666666666666666666666666666666", UseCount: 40, Transferable: true},
	}

	ranked, decisions := EvaluateAndRankCandidates(cands, nil)
	// Candidate 4 (unlocked 115) MUST outrank Candidate 5 (magnet) at identical title/use_count
	if ranked[0].ID != "4" || !ranked[0].RuleMatched {
		t.Fatalf("expected unlocked 115 REMUX DoVi Atmos 中字 first, got %+v", ranked[0])
	}
	if ranked[0].Score <= ranked[1].Score {
		t.Fatalf("expected 115 direct link (%d) > magnet (%d)", ranked[0].Score, ranked[1].Score)
	}
	// Single-file .iso MUST be allowed, while /BDMV/ .m2ts and gambling spam MUST be blocked
	byID := map[string]Candidate{}
	for _, c := range ranked {
		byID[c.ID] = c
	}
	if !byID["1"].RuleMatched {
		t.Fatalf("single-file .iso MUST be allowed, reject=%q", byID["1"].RuleReject)
	}
	if byID["2"].RuleMatched || byID["3"].RuleMatched {
		t.Fatalf("expected /BDMV/ .m2ts and gambling spam blocked, got 2=%+v 3=%+v", byID["2"], byID["3"])
	}

	snap, err := svc.store.SaveSnapshot(ctx, SelectionSnapshot{
		SubscriptionID: 42,
		TriggerMode:    "manual",
		Status:         "ok",
		Message:        "test snapshot",
		Decisions:      decisions,
	})
	if err != nil || snap.ID <= 0 {
		t.Fatalf("SaveSnapshot failed: %v", err)
	}
	listed, err := svc.ListSnapshots(ctx, 42, 10)
	if err != nil || len(listed) != 1 || len(listed[0].Decisions) != 5 {
		t.Fatalf("ListSnapshots failed: %+v err=%v", listed, err)
	}

	// ShareTransferVerifier: English filename verified by selected_file_ids & (season, episode) under Chinese title!
	lister := &stubCloudLister{
		pages: [][]CloudFileEntry{
			{}, // attempt 1 empty -> triggers retry
			{{FileID: "fid-99", Name: "Dune.Prophecy.S01E03.2160p.WEB-DL.mkv", Size: 4096}},
		},
	}
	shareV := NewShareTransferVerifier(lister, 3, 5*time.Millisecond)
	vRes := shareV.Verify(ctx, ShareVerifyRequest{
		TargetCID:       "cid-1",
		SelectedFileIDs: []string{"fid-99"},
		ExpectedSizes:   map[string]int64{"fid-99": 4096},
		ShowTitle:       "沙丘：预言",
	})
	if !vRes.Verified || vRes.Method != "selected_file_ids" || vRes.Attempts != 2 {
		t.Fatalf("expected selected_file_ids verified on attempt 2, got %+v", vRes)
	}

	// Season/Episode fallback when file IDs changed on transfer
	listerSE := &stubCloudLister{
		pages: [][]CloudFileEntry{
			{{FileID: "new-fid", Name: "The.Last.of.Us.S02E04.2160p.mkv", Size: 5555}},
		},
	}
	vResSE := NewShareTransferVerifier(listerSE, 3, 5*time.Millisecond).Verify(ctx, ShareVerifyRequest{
		TargetCID: "cid-1",
		Season:    2,
		Episode:   4,
		ShowTitle: "最后生还者",
	})
	if !vResSE.Verified || vResSE.Method != "season_episode" {
		t.Fatalf("expected season_episode match, got %+v", vResSE)
	}

	// OfflineTransferVerifier: exact ED2K filename & offline task fallback
	ed2k := "ed2k://|file|Interstellar.2014.2160p.REMUX.mkv|64000000000|0123456789abcdef0123456789abcdef|/"
	offFiles := &stubCloudLister{pages: [][]CloudFileEntry{{{FileID: "of1", Name: "Interstellar.2014.2160p.REMUX.mkv"}}}}
	offV := NewOfflineTransferVerifier(offFiles, nil, 3, 5*time.Millisecond)
	oRes := offV.Verify(ctx, OfflineVerifyRequest{TargetCID: "cid-2", SourceURL: ed2k})
	if !oRes.Verified || oRes.Method != "exact_filename" {
		t.Fatalf("expected exact_filename offline verify, got %+v", oRes)
	}
}

type stubCloudLister struct {
	pages [][]CloudFileEntry
	calls int
}

func (s *stubCloudLister) ListTargetFiles(_ context.Context, _ string, _ int) ([]CloudFileEntry, error) {
	if len(s.pages) == 0 {
		return nil, nil
	}
	idx := s.calls
	if idx >= len(s.pages) {
		idx = len(s.pages) - 1
	}
	s.calls++
	return s.pages[idx], nil
}

func TestHTTPHandlersEndToEnd(t *testing.T) {
	ctx := context.Background()
	var transferred subscription.TransferRequest
	svc, _, _ := newTestEnv(t, []byte("http-key"), WithResourceTransferer(func(_ context.Context, req subscription.TransferRequest) (*subscription.TransferOutcome, error) {
		transferred = req
		return &subscription.TransferOutcome{
			Triggered:  true,
			Success:    true,
			DryRun:     req.DryRun,
			Provider:   req.Candidate.Provider,
			Candidate:  req.Candidate.Title,
			TargetPath: req.TargetPath,
			Message:    "mock transferred",
		}, nil
	}))

	r := chi.NewRouter()
	svc.MountRoutes(r)

	// GET /api/subscription-center/providers
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/subscription-center/providers", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET providers = %d: %s", rec.Code, rec.Body.String())
	}

	// POST /api/subscription-center/providers/transfer
	body, _ := json.Marshal(ProviderTransferRequest{
		Title:     "Dune 2",
		MediaType: "movie",
		DryRun:    true,
		Candidate: Candidate{
			ID:           "c1",
			Provider:     "guanying",
			Title:        "Dune 2 4K",
			LinkType:     "115",
			ShareURL:     "https://115.com/s/swtx01?password=tx11",
			Transferable: true,
		},
	})
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/subscription-center/providers/transfer", bytes.NewReader(body)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST transfer = %d: %s", rec2.Code, rec2.Body.String())
	}
	if transferred.Candidate.ShareURL != "https://115.com/s/swtx01?password=tx11" || transferred.Candidate.Passcode != "tx11" {
		t.Fatalf("unexpected transfer delegation: %+v", transferred)
	}

	// GET /api/subscription-center/providers/snapshots
	_, _ = svc.store.SaveSnapshot(ctx, SelectionSnapshot{SubscriptionID: 1, TriggerMode: "manual", Status: "ok", Message: "m"})
	rec3 := httptest.NewRecorder()
	r.ServeHTTP(rec3, httptest.NewRequest(http.MethodGet, "/api/subscription-center/providers/snapshots", nil))
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Body.String(), `"message":"m"`) {
		t.Fatalf("GET snapshots = %d: %s", rec3.Code, rec3.Body.String())
	}
}

// ==================== PR #40 Blind Audit Regression Tests (4 P1 + 4 P2) ====================

func TestP1_1_RedirectScrubsAppIDAndHTTPSDowngradeAndPortChange(t *testing.T) {
	ctx := context.Background()

	// 1. Cross-host redirect MUST scrub x-app-id in addition to all other sensitive headers
	var captured http.Header
	destSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer destSrv.Close()

	origSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destSrv.URL+"/land", http.StatusFound)
	}))
	defer origSrv.Close()

	origURL, _ := url.Parse(origSrv.URL)
	hc, err := buildSafeHTTPClient(httpClientOptions{
		Timeout:      5 * time.Second,
		AllowedURLs:  []*url.URL{origURL},
		AllowPrivate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origSrv.URL+"/go", nil)
	for _, h := range sensitiveRedirectHeaders {
		req.Header.Set(h, "secret-"+h)
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatalf("cross-port/host redirect failed: %v", err)
	}
	resp.Body.Close()

	if captured.Get("x-app-id") != "" {
		t.Fatalf("x-app-id leaked across redirect: %q", captured.Get("x-app-id"))
	}
	for _, h := range sensitiveRedirectHeaders {
		if got := captured.Get(h); got != "" {
			t.Fatalf("sensitive header %q leaked across redirect: %q", h, got)
		}
	}

	// 2. HTTPS -> HTTP downgrade on the EXACT SAME hostname MUST strip all credential headers
	var downgradeCaptured http.Header
	httpDest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		downgradeCaptured = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	defer httpDest.Close()

	httpsOrig := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, httpDest.URL+"/downgraded", http.StatusFound)
	}))
	defer httpsOrig.Close()

	httpsOrigURL, _ := url.Parse(httpsOrig.URL)
	hcTLS, err := buildSafeHTTPClient(httpClientOptions{
		Timeout:        5 * time.Second,
		AllowedURLs:    []*url.URL{httpsOrigURL},
		AllowPrivate:   true,
		BaseHTTPClient: httpsOrig.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Also directly invoke CheckRedirect with same host/default-port HTTPS -> HTTP downgrade
	viaReq, _ := http.NewRequest(http.MethodGet, "https://example.com/start", nil)
	downReq, _ := http.NewRequest(http.MethodGet, "http://example.com/down", nil)
	for _, h := range sensitiveRedirectHeaders {
		downReq.Header.Set(h, "secret-"+h)
	}
	if err := hcTLS.CheckRedirect(downReq, []*http.Request{viaReq}); err != nil {
		t.Fatalf("CheckRedirect returned unexpected error: %v", err)
	}
	for _, h := range sensitiveRedirectHeaders {
		if got := downReq.Header.Get(h); got != "" {
			t.Fatalf("HTTPS->HTTP downgrade leaked header %q: %q", h, got)
		}
	}

	// End-to-end TLS -> HTTP redirect on 127.0.0.1 (different scheme & port)
	req2, _ := http.NewRequestWithContext(ctx, http.MethodGet, httpsOrig.URL+"/tls", nil)
	for _, h := range sensitiveRedirectHeaders {
		req2.Header.Set(h, "secret-"+h)
	}
	resp2, err := hcTLS.Do(req2)
	if err != nil {
		t.Fatalf("TLS->HTTP redirect failed: %v", err)
	}
	resp2.Body.Close()
	for _, h := range sensitiveRedirectHeaders {
		if got := downgradeCaptured.Get(h); got != "" {
			t.Fatalf("TLS->HTTP redirect leaked header %q: %q", h, got)
		}
	}
}

func TestP1_2_MaxCreditZeroDefaultMetaFallbackAndCeilingGuard(t *testing.T) {
	ctx := context.Background()
	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true,"code":1}`))
	}))
	defer srv.Close()

	// Helper unit checks for effectiveMaxCredit
	if got := effectiveMaxCredit(ProviderConfig{MaxCredit: 0}, UnlockRequest{MaxCredit: 100}); got != 0 {
		t.Fatalf("cfg.MaxCredit=0 must never be raised by req.MaxCredit, got %d", got)
	}
	if got := effectiveMaxCredit(ProviderConfig{MaxCredit: 10}, UnlockRequest{MaxCredit: 50}); got != 10 {
		t.Fatalf("req.MaxCredit must not exceed cfg.MaxCredit=10, got %d", got)
	}
	if got := effectiveMaxCredit(ProviderConfig{MaxCredit: 20}, UnlockRequest{MaxCredit: 5}); got != 5 {
		t.Fatalf("req.MaxCredit=5 should lower cfg.MaxCredit=20 to 5, got %d", got)
	}

	svc, _, _ := newTestEnv(t, []byte("mc-key"))
	en := true
	base := srv.URL + "/"
	// Leave MaxCredit at default 0 for framehdr, gimy, and quanyibao
	for _, key := range []string{"framehdr", "gimy", "quanyibao"} {
		_, err := svc.UpdateProvider(ctx, key, ProviderConfigUpdateRequest{
			Enabled: &en,
			BaseURL: &base,
			Cookie:  "sid=ok",
		})
		if err != nil {
			t.Fatalf("update %s: %v", key, err)
		}
	}

	// 1. FrameHDR: default max_credit=0 blocks paid unlock via ExpectedCost, via Meta["points"], and ignores req.MaxCredit=999
	for _, req := range []UnlockRequest{
		{LinkID: "1", ExpectedCost: 5},
		{LinkID: "1", Meta: map[string]any{"points": 8}},
		{LinkID: "1", ExpectedCost: 5, MaxCredit: 999},
	} {
		res, err := svc.UnlockCandidate(ctx, "framehdr", req)
		if !errors.Is(err, ErrCreditLimitExceeded) || res.Status != "credit_exceeded" {
			t.Fatalf("framehdr expected ErrCreditLimitExceeded for %+v, got res=%+v err=%v", req, res, err)
		}
	}

	// 2. Gimy: default max_credit=0 blocks paid unlock via ExpectedCost, via Meta["points"], and ignores req.MaxCredit=999
	for _, req := range []UnlockRequest{
		{LinkID: "1", ExpectedCost: 5},
		{LinkID: "1", Meta: map[string]any{"points": 6}},
		{LinkID: "1", ExpectedCost: 5, MaxCredit: 999},
	} {
		res, err := svc.UnlockCandidate(ctx, "gimy", req)
		if !errors.Is(err, ErrCreditLimitExceeded) || res.Status != "credit_exceeded" {
			t.Fatalf("gimy expected ErrCreditLimitExceeded for %+v, got res=%+v err=%v", req, res, err)
		}
	}

	// 3. Quanyibao: default max_credit=0 blocks paid unlock even when req.MaxCredit=999
	resQ, errQ := svc.UnlockCandidate(ctx, "quanyibao", UnlockRequest{PostID: "555", ExpectedCost: 10, MaxCredit: 999})
	if !errors.Is(errQ, ErrCreditLimitExceeded) || resQ.Status != "credit_exceeded" {
		t.Fatalf("quanyibao expected ErrCreditLimitExceeded, got res=%+v err=%v", resQ, errQ)
	}

	if upstreamHits.Load() != 0 {
		t.Fatalf("expected 0 upstream calls when max_credit guard rejects unlock, got %d", upstreamHits.Load())
	}
}

func TestP1_3_GuanyingPoWBoundsCancellationAndJSObjectDoSGuard(t *testing.T) {
	// 1. Oversized hex rejected
	hugeHex := strings.Repeat("a", guanyingMaxPoWHexLen+1)
	if _, err := SolveGuanyingPoWContext(context.Background(), hugeHex, "3", 10); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for oversized N hex, got %v", err)
	}
	if _, err := SolveGuanyingPoWContext(context.Background(), "64", hugeHex, 10); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for oversized x hex, got %v", err)
	}

	// 2. Excessive iteration count (> 2_000_000) rejected
	if _, err := SolveGuanyingPoWContext(context.Background(), "64", "3", guanyingMaxPoWIter+1); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for excessive t, got %v", err)
	}

	// 3. Context cancellation honored promptly
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := SolveGuanyingPoWContext(cctx, "ffffffffffffffffffffffffffffffff", "3", 1_000_000); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// 4. Pathological repeated `_obj.search={` body terminates rapidly (no O(N^2) hang)
	pathological := strings.Repeat("_obj.search={", 5000)
	start := time.Now()
	if _, ok := ExtractJSObject(pathological, "_obj.search"); ok {
		t.Fatal("expected unclosed pathological body to return ok=false")
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("ExtractJSObject took too long on pathological input: %v", elapsed)
	}

	// 5. Deeply nested brackets (> 128) rejected
	deep := "_obj.search=" + strings.Repeat("{", guanyingJSObjMaxDepth+5) + strings.Repeat("}", guanyingJSObjMaxDepth+5)
	if _, ok := ExtractJSObject(deep, "_obj.search"); ok {
		t.Fatal("expected deeply nested JS object (>128) to be rejected")
	}
}

func TestP1_4_NuxtPayloadExponentialDAGBounded(t *testing.T) {
	// Construct exponential DAG: [[1,1],[2,2],...,[30,30],"x"] -> 2^30 expanded leaves if unbounded!
	pool := make([]any, 31)
	for i := 0; i < 30; i++ {
		pool[i] = []int{i + 1, i + 1}
	}
	pool[30] = "x"
	raw, err := json.Marshal(pool)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, decErr := DecodeNuxtPayloadJSON(raw)
	if decErr == nil {
		t.Fatal("expected DecodeNuxtPayloadJSON to reject exponential DAG payload")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("DecodeNuxtPayloadJSON took too long on exponential DAG: %v", elapsed)
	}
}

func TestP2_1_TransferCandidateInvokesVerifiersWhenNotDryRun(t *testing.T) {
	ctx := context.Background()
	shareLister := &stubCloudLister{
		pages: [][]CloudFileEntry{
			{{FileID: "fid-share-1", Name: "Dune.2.2024.2160p.REMUX.mkv", Size: 64000}},
		},
	}
	offlineLister := &stubCloudLister{
		pages: [][]CloudFileEntry{
			{{FileID: "fid-off-1", Name: "Oppenheimer.2023.2160p.mkv", Size: 42000}},
		},
	}

	svc, _, _ := newTestEnv(t, []byte("ver-key"),
		WithResourceTransferer(func(_ context.Context, req subscription.TransferRequest) (*subscription.TransferOutcome, error) {
			return &subscription.TransferOutcome{
				Triggered:  true,
				Success:    true,
				DryRun:     req.DryRun,
				Provider:   req.Candidate.Provider,
				Candidate:  req.Candidate.Title,
				TargetPath: req.TargetPath,
				TargetCID:  "cid-target-99",
				Message:    "transferred",
				Details:    map[string]any{"selected_file_ids": []string{"fid-share-1"}},
			}, nil
		}),
		WithTransferVerifiers(
			NewShareTransferVerifier(shareLister, 2, 5*time.Millisecond),
			NewOfflineTransferVerifier(offlineLister, nil, 2, 5*time.Millisecond),
		),
	)

	// 1. Live 115 share transfer -> ShareTransferVerifier MUST run and populate Verified
	res115, err := svc.TransferCandidate(ctx, ProviderTransferRequest{
		Title:     "沙丘2",
		MediaType: "movie",
		DryRun:    false,
		Candidate: Candidate{
			ID:           "c1",
			Provider:     "guanying",
			Title:        "Dune.2.2024.2160p.REMUX.mkv",
			LinkType:     "115",
			ShareURL:     "https://115.com/s/swver01?password=abcd",
			Transferable: true,
		},
	})
	if err != nil || res115.Verified == nil || !res115.Verified.Verified || res115.Verified.Method != "selected_file_ids" {
		t.Fatalf("expected share transfer verified via selected_file_ids, got res=%+v err=%v", res115, err)
	}

	// 2. Live offline ed2k transfer -> OfflineTransferVerifier MUST run and populate Verified
	ed2k := "ed2k://|file|Oppenheimer.2023.2160p.mkv|42000|0123456789abcdef0123456789abcdef|/"
	resOff, err := svc.TransferCandidate(ctx, ProviderTransferRequest{
		Title:     "奥本海默",
		MediaType: "movie",
		DryRun:    false,
		Candidate: Candidate{
			ID:           "c2",
			Provider:     "mikan",
			Title:        "Oppenheimer.2023.2160p.mkv",
			LinkType:     "ed2k",
			ED2K:         ed2k,
			Transferable: true,
		},
	})
	if err != nil || resOff.Verified == nil || !resOff.Verified.Verified || resOff.Verified.Method != "exact_filename" {
		t.Fatalf("expected offline transfer verified via exact_filename, got res=%+v err=%v", resOff, err)
	}

	// 3. DryRun=true MUST NOT invoke verifiers
	resDry, err := svc.TransferCandidate(ctx, ProviderTransferRequest{
		Title:  "DryRun",
		DryRun: true,
		Candidate: Candidate{
			ID:           "c3",
			Provider:     "guanying",
			Title:        "DryRun.mkv",
			LinkType:     "115",
			ShareURL:     "https://115.com/s/swdry01",
			Transferable: true,
		},
	})
	if err != nil || resDry.Verified != nil {
		t.Fatalf("expected DryRun transfer to skip verifier, got res=%+v err=%v", resDry, err)
	}
}

func TestP2_2_And_P2_4_Check115TransientUncachedAndProxyRedaction(t *testing.T) {
	ctx := context.Background()
	var transientHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("share_code")
		w.Header().Set("Content-Type", "application/json")
		if code == "busy01" {
			transientHits.Add(1)
			_, _ = w.Write([]byte(`{"state":false,"error":"系统繁忙，请稍后再试"}`))
			return
		}
		_, _ = w.Write([]byte(`{"state":false,"error":"该分享已失效"}`))
	}))
	defer srv.Close()

	checker := NewLinkChecker115("", true, nil)
	checker.endpoint = srv.URL

	// Transient state=false error -> MUST return "unknown" and MUST NOT cache!
	r1 := checker.CheckOne(ctx, "https://115.com/s/busy01")
	r2 := checker.CheckOne(ctx, "https://115.com/s/busy01")
	if r1.Status != "unknown" || r2.Status != "unknown" || r2.Cached || transientHits.Load() != 2 {
		t.Fatalf("expected uncached unknown on transient state=false, got r1=%+v r2=%+v hits=%d", r1, r2, transientHits.Load())
	}

	// Definitive invalid error -> cached as invalid
	d1 := checker.CheckOne(ctx, "https://115.com/s/dead99")
	d2 := checker.CheckOne(ctx, "https://115.com/s/dead99")
	if d1.Status != "invalid" || !d2.Cached || d2.Status != "invalid" {
		t.Fatalf("expected definitive invalid to be cached, got d1=%+v d2=%+v", d1, d2)
	}

	// P2-4: Proxy user:pass MUST be redacted from network error messages
	proxySecret := "http://proxyuser:SuperSecretProxyPass99@127.0.0.1:1"
	checkerProxy := NewLinkChecker115(proxySecret, true, nil)
	checkerProxy.endpoint = "http://127.0.0.1:1/share/snap"
	errRes := checkerProxy.CheckOne(ctx, "https://115.com/s/neterr01")
	if errRes.Status != "unknown" {
		t.Fatalf("expected unknown on network error, got %+v", errRes)
	}
	if strings.Contains(errRes.Message, "SuperSecretProxyPass99") || strings.Contains(errRes.Message, "proxyuser:SuperSecretProxyPass99") {
		t.Fatalf("proxy credentials leaked in check115 error message: %q", errRes.Message)
	}
}

func TestP2_3_ExpandURLsRejectsMissingContentTypeAndCapsPageFanOut(t *testing.T) {
	var fetchedPages atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/no-ct":
			// Explicitly suppress Go's automatic Content-Type sniffing so header is absent
			w.Header()["Content-Type"] = nil
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`https://115.com/s/swnoct01`))
		case r.URL.Path == "/fanout":
			fetchedPages.Add(1)
			w.Header().Set("Content-Type", "text/html")
			var b strings.Builder
			for i := 1; i <= 40; i++ {
				fmt.Fprintf(&b, "<a href=\"%s/leaf/%d\">leaf %d</a>\n", srv.URL, i, i)
			}
			_, _ = w.Write([]byte(b.String()))
		case strings.HasPrefix(r.URL.Path, "/leaf/"):
			fetchedPages.Add(1)
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("https://115.com/s/swleaf" + strings.TrimPrefix(r.URL.Path, "/leaf/")))
		}
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	exp := NewLinkExpander("", true, nil)
	exp.extraAllowedHosts = map[string]struct{}{u.Host: {}}

	// 1. Missing Content-Type MUST be rejected
	noCTLinks := exp.ExpandURLs(context.Background(), []string{srv.URL + "/no-ct"})
	if len(noCTLinks) != 0 {
		t.Fatalf("expected missing Content-Type page to be rejected, got %+v", noCTLinks)
	}

	// 2. Depth-2 fan-out capped at maxExpandedPages (20) total pages (1 root + 19 leaves = 20)
	fanLinks := exp.ExpandURLs(context.Background(), []string{srv.URL + "/fanout"})
	if got := fetchedPages.Load(); got > maxExpandedPages {
		t.Fatalf("expected fetched pages <= %d, got %d", maxExpandedPages, got)
	}
	if len(fanLinks) == 0 || len(fanLinks) >= 40 {
		t.Fatalf("expected bounded fan-out links (1..19), got %d", len(fanLinks))
	}
}

type fakeHDHiveBridge struct {
	syncCalls   []bool
	syncErr     error
	pingStatus  string
	pingMsg     string
	pingOK      bool
	searchCands []Candidate
	searchMsg   string
	searchErr   error
	unlockRes   *ProviderUnlockResult
	unlockErr   error
	lastUnlock  ProviderUnlockRequest
}

func (f *fakeHDHiveBridge) SyncEnabled(_ context.Context, enabled bool) error {
	f.syncCalls = append(f.syncCalls, enabled)
	return f.syncErr
}

func (f *fakeHDHiveBridge) Ping(_ context.Context) (string, string, bool) {
	return f.pingStatus, f.pingMsg, f.pingOK
}

func (f *fakeHDHiveBridge) Search(_ context.Context, _ SearchQuery) ([]Candidate, string, error) {
	return append([]Candidate(nil), f.searchCands...), f.searchMsg, f.searchErr
}

func (f *fakeHDHiveBridge) Unlock(_ context.Context, req ProviderUnlockRequest) (*ProviderUnlockResult, error) {
	f.lastUnlock = req
	return f.unlockRes, f.unlockErr
}

func TestHDHiveBridgeSyncPingSearchSnapshotAndUnlock(t *testing.T) {
	ctx := context.Background()
	bridge := &fakeHDHiveBridge{
		pingStatus: "ok",
		pingMsg:    "影巢账号已授权就绪（FBZ 托管）",
		pingOK:     true,
		searchCands: []Candidate{
			{
				ID:           "hd-slug-1",
				Provider:     "hdhive",
				Title:        "三体 2024 2160p WEB-DL 115分享",
				LinkType:     "115",
				URL:          "https://115.com/s/hd115ok01",
				ShareURL:     "https://115.com/s/hd115ok01",
				Transferable: true,
				SizeGB:       18.5,
			},
			{
				ID:         "hd-slug-locked",
				Provider:   "hdhive",
				Title:      "三体 2024 4K HDR 需解锁",
				LinkType:   "locked",
				Locked:     true,
				CreditCost: 5,
				UnlockMeta: map[string]any{"slug": "hd-slug-locked", "title": "三体 2024 4K HDR"},
			},
		},
		unlockRes: &ProviderUnlockResult{
			Provider: "hdhive",
			OK:       true,
			Status:   "ok",
			URL:      "https://115.com/s/hdunlocked99?password=abcd",
			ShareURL: "https://115.com/s/hdunlocked99?password=abcd",
			Passcode: "abcd",
			Cost:     5,
			Message:  "解锁成功",
		},
	}

	svc, _, _ := newTestEnv(t, []byte("test-hdhive-bridge-key"), WithHDHiveBridge(bridge))

	// 1. ListProviders still returns 10 site providers and ListSources returns 13 items.
	views, err := svc.ListProviders(ctx)
	if err != nil || len(views) != 10 {
		t.Fatalf("ListProviders: len=%d err=%v", len(views), err)
	}
	sources, err := svc.ListSources(ctx)
	if err != nil || len(sources) != 13 {
		t.Fatalf("ListSources: len=%d err=%v", len(sources), err)
	}

	// 2. SyncEnabled succeeds and updates subscription_legacy_sources.
	disabled := false
	if err := svc.updateSources(ctx, []sourceUpdate{{Key: "hdhive", Enabled: &disabled}}); err != nil {
		t.Fatalf("updateSources(hdhive=false): %v", err)
	}
	if len(bridge.syncCalls) != 1 || bridge.syncCalls[0] != false {
		t.Fatalf("expected SyncEnabled(false), got %+v", bridge.syncCalls)
	}
	src, err := svc.getLegacySource(ctx, "hdhive")
	if err != nil || src.Enabled {
		t.Fatalf("expected hdhive disabled in legacy sources, got %+v err=%v", src, err)
	}

	// 3. SyncEnabled failure rolls back subscription_legacy_sources.enabled and returns error!
	bridge.syncErr = errors.New("simulated plugin sync failure")
	enabled := true
	if err := svc.updateSources(ctx, []sourceUpdate{{Key: "hdhive", Enabled: &enabled}}); err == nil {
		t.Fatal("expected error when hdhiveBridge.SyncEnabled fails")
	}
	src, err = svc.getLegacySource(ctx, "hdhive")
	if err != nil || src.Enabled {
		t.Fatalf("expected hdhive enabled rolled back to false on sync failure, got %+v err=%v", src, err)
	}

	// Restore enabled=true cleanly.
	bridge.syncErr = nil
	if err := svc.updateSources(ctx, []sourceUpdate{{Key: "hdhive", Enabled: &enabled}}); err != nil {
		t.Fatalf("updateSources(hdhive=true): %v", err)
	}

	// 4. PingProvider("hdhive") delegates to bridge.Ping.
	pingRes, err := svc.PingProvider(ctx, "hdhive")
	if err != nil || pingRes == nil || !pingRes.OK || pingRes.Status != "ok" || pingRes.Provider != "hdhive" {
		t.Fatalf("PingProvider(hdhive) unexpected: res=%+v err=%v", pingRes, err)
	}

	// 5. Aggregated Search includes hdhive candidates and writes a Selection Snapshot.
	searchRes, err := svc.Search(ctx, SearchQuery{
		Keyword:      "三体",
		Providers:    []string{"hdhive"},
		SaveSnapshot: true,
	})
	if err != nil {
		t.Fatalf("Search(hdhive): %v", err)
	}
	if len(searchRes.ProviderStatuses) != 1 || searchRes.ProviderStatuses[0].Provider != "hdhive" || searchRes.ProviderStatuses[0].Status != "ok" || searchRes.ProviderStatuses[0].Count != 2 {
		t.Fatalf("unexpected provider statuses: %+v", searchRes.ProviderStatuses)
	}
	if searchRes.Total != 2 || searchRes.SnapshotID <= 0 {
		t.Fatalf("expected 2 candidates and saved snapshot, got total=%d snapshot_id=%d", searchRes.Total, searchRes.SnapshotID)
	}
	snap, err := svc.GetSnapshot(ctx, searchRes.SnapshotID)
	if err != nil || snap == nil || len(snap.Decisions) != 2 {
		t.Fatalf("expected persisted snapshot with 2 decisions, got %+v err=%v", snap, err)
	}

	// 6. UnlockProvider("hdhive") delegates to bridge.Unlock.
	unlockRes, err := svc.UnlockProvider(ctx, "hdhive", ProviderUnlockRequest{
		LinkID:       "hd-slug-locked",
		ExpectedCost: 5,
		Meta:         map[string]any{"slug": "hd-slug-locked", "title": "三体"},
	})
	if err != nil || unlockRes == nil || !unlockRes.OK || unlockRes.Passcode != "abcd" {
		t.Fatalf("UnlockProvider(hdhive) unexpected: res=%+v err=%v", unlockRes, err)
	}
	if bridge.lastUnlock.LinkID != "hd-slug-locked" {
		t.Fatalf("expected bridge.Unlock called with slug, got %+v", bridge.lastUnlock)
	}
}

func TestPR126_HDHiveUnlockAppliesLegacyMaxCredit(t *testing.T) {
	ctx := context.Background()
	bridge := &fakeHDHiveBridge{
		unlockRes: &ProviderUnlockResult{
			Provider: "hdhive",
			OK:       true,
			Status:   "ok",
			URL:      "https://115.com/s/hdmaxcredit",
			ShareURL: "https://115.com/s/hdmaxcredit",
		},
	}
	svc, _, _ := newTestEnv(t, []byte("test-hdhive-max-credit"), WithHDHiveBridge(bridge))

	// Configure subscription_legacy_sources('hdhive').max_credit = 3
	maxCredit := 3
	if err := svc.updateSources(ctx, []sourceUpdate{{Key: "hdhive", MaxCredit: &maxCredit}}); err != nil {
		t.Fatalf("updateSources(max_credit=3): %v", err)
	}

	// 1. req.MaxCredit == 0 -> capped to legacy source max_credit = 3
	_, err := svc.UnlockCandidate(ctx, "hdhive", UnlockRequest{
		LinkID:       "slug-mc-1",
		ExpectedCost: 2,
		MaxCredit:    0,
	})
	if err != nil {
		t.Fatalf("UnlockCandidate(req.MaxCredit=0): %v", err)
	}
	if bridge.lastUnlock.MaxCredit != 3 {
		t.Fatalf("expected bridge.Unlock req.MaxCredit=3 when legacy max_credit=3 and req.MaxCredit=0, got %d", bridge.lastUnlock.MaxCredit)
	}

	// 2. req.MaxCredit == 10 (> 3) -> capped to 3
	_, err = svc.UnlockCandidate(ctx, "hdhive", UnlockRequest{
		LinkID:       "slug-mc-2",
		ExpectedCost: 2,
		MaxCredit:    10,
	})
	if err != nil {
		t.Fatalf("UnlockCandidate(req.MaxCredit=10): %v", err)
	}
	if bridge.lastUnlock.MaxCredit != 3 {
		t.Fatalf("expected bridge.Unlock req.MaxCredit=3 when req.MaxCredit=10 > 3, got %d", bridge.lastUnlock.MaxCredit)
	}

	// 3. req.MaxCredit == 2 (< 3) -> stays 2
	_, err = svc.UnlockCandidate(ctx, "hdhive", UnlockRequest{
		LinkID:       "slug-mc-3",
		ExpectedCost: 1,
		MaxCredit:    2,
	})
	if err != nil {
		t.Fatalf("UnlockCandidate(req.MaxCredit=2): %v", err)
	}
	if bridge.lastUnlock.MaxCredit != 2 {
		t.Fatalf("expected bridge.Unlock req.MaxCredit=2 when req.MaxCredit=2 < 3, got %d", bridge.lastUnlock.MaxCredit)
	}

	// 4. legacy max_credit == 0 -> does NOT force-block manual unlock (req.MaxCredit stays 0)
	zeroCredit := 0
	if err := svc.updateSources(ctx, []sourceUpdate{{Key: "hdhive", MaxCredit: &zeroCredit}}); err != nil {
		t.Fatalf("updateSources(max_credit=0): %v", err)
	}
	_, err = svc.UnlockCandidate(ctx, "hdhive", UnlockRequest{
		LinkID:       "slug-mc-4",
		ExpectedCost: 5,
		MaxCredit:    0,
	})
	if err != nil {
		t.Fatalf("UnlockCandidate(legacy max_credit=0): %v", err)
	}
	if bridge.lastUnlock.MaxCredit != 0 {
		t.Fatalf("expected bridge.Unlock req.MaxCredit=0 when legacy max_credit=0, got %d", bridge.lastUnlock.MaxCredit)
	}
}

type concurrentHDHiveSyncBridge struct {
	mu          sync.Mutex
	pluginState bool
}

func (b *concurrentHDHiveSyncBridge) SyncEnabled(_ context.Context, enabled bool) error {
	// Small yield to maximize AB/BA interleaving opportunity if unserialized.
	time.Sleep(time.Millisecond)
	b.mu.Lock()
	b.pluginState = enabled
	b.mu.Unlock()
	return nil
}

func (b *concurrentHDHiveSyncBridge) Ping(_ context.Context) (string, string, bool) {
	return "ok", "ok", true
}

func (b *concurrentHDHiveSyncBridge) Search(_ context.Context, _ SearchQuery) ([]Candidate, string, error) {
	return nil, "", nil
}

func (b *concurrentHDHiveSyncBridge) Unlock(_ context.Context, _ ProviderUnlockRequest) (*ProviderUnlockResult, error) {
	return &ProviderUnlockResult{Provider: "hdhive", OK: true, Status: "ok"}, nil
}

func TestPR126_ConcurrentHDHiveToggleSerialized(t *testing.T) {
	ctx := context.Background()
	bridge := &concurrentHDHiveSyncBridge{pluginState: true}
	svc, _, _ := newTestEnv(t, []byte("test-hdhive-race"), WithHDHiveBridge(bridge))

	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		want := i%2 == 0
		wg.Add(1)
		go func(v bool) {
			defer wg.Done()
			en := v
			if err := svc.updateSources(ctx, []sourceUpdate{{Key: "hdhive", Enabled: &en}}); err != nil {
				errCh <- err
			}
		}(want)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent updateSources failed: %v", err)
	}

	src, err := svc.getLegacySource(ctx, "hdhive")
	if err != nil {
		t.Fatalf("getLegacySource(hdhive): %v", err)
	}
	bridge.mu.Lock()
	gotPlugin := bridge.pluginState
	bridge.mu.Unlock()
	if src.Enabled != gotPlugin {
		t.Fatalf("state drift after concurrent toggles: db enabled=%v != plugin enabled=%v", src.Enabled, gotPlugin)
	}
}

type fakeAiyingBridge struct {
	syncCalls   []bool
	syncErr     error
	pingStatus  string
	pingMsg     string
	pingOK      bool
	searchCands []Candidate
	searchMsg   string
	searchErr   error
}

func (f *fakeAiyingBridge) SyncEnabled(_ context.Context, enabled bool) error {
	f.syncCalls = append(f.syncCalls, enabled)
	return f.syncErr
}

func (f *fakeAiyingBridge) Ping(_ context.Context) (string, string, bool) {
	return f.pingStatus, f.pingMsg, f.pingOK
}

func (f *fakeAiyingBridge) Search(_ context.Context, _ SearchQuery) ([]Candidate, string, error) {
	return append([]Candidate(nil), f.searchCands...), f.searchMsg, f.searchErr
}

func TestAiyingBridgeSyncReconcilePingAndSearchSnapshot(t *testing.T) {
	ctx := context.Background()
	bridge := &fakeAiyingBridge{
		pingStatus: "ok",
		pingMsg:    "已配置 Telegram 会话，可参与聚合检索",
		pingOK:     true,
		searchCands: []Candidate{
			{
				ID:           "aiying:slug115",
				Provider:     "aiying",
				Title:        "三体 2024 2160p 115分享",
				LinkType:     "115",
				URL:          "https://115.com/s/ay115ok01",
				ShareURL:     "https://115.com/s/ay115ok01",
				Passcode:     "6688",
				Transferable: true,
				SizeGB:       21.4,
			},
			{
				ID:           "aiying:sluged2k",
				Provider:     "aiying",
				Title:        "三体 2024 1080p ED2K",
				LinkType:     "ed2k",
				URL:          "ed2k://|file|ThreeBody.2024.1080p.mkv|5368709120|ABCDEF0123456789ABCDEF0123456789|/",
				ED2K:         "ed2k://|file|ThreeBody.2024.1080p.mkv|5368709120|ABCDEF0123456789ABCDEF0123456789|/",
				Transferable: true,
				SizeGB:       5.0,
			},
		},
	}

	svc, _, _ := newTestEnv(t, []byte("test-aiying-bridge-key"), WithAiyingBridge(bridge))

	// 1. Contract preserved: 10 site providers and 13 unified sources.
	views, err := svc.ListProviders(ctx)
	if err != nil || len(views) != 10 {
		t.Fatalf("ListProviders: len=%d err=%v", len(views), err)
	}
	sources, err := svc.ListSources(ctx)
	if err != nil || len(sources) != 13 {
		t.Fatalf("ListSources: len=%d err=%v", len(sources), err)
	}

	// 2. ReconcileAiyingEnabled(false) tightens default enabled=1 down to enabled=0.
	if err := svc.ReconcileAiyingEnabled(ctx, false); err != nil {
		t.Fatalf("ReconcileAiyingEnabled(false): %v", err)
	}
	src, err := svc.getLegacySource(ctx, "aiying")
	if err != nil || src.Enabled {
		t.Fatalf("expected aiying tightened to disabled, got %+v err=%v", src, err)
	}

	// 3. ReconcileAiyingEnabled(true) when source is disabled calls bridge.SyncEnabled(false).
	if err := svc.ReconcileAiyingEnabled(ctx, true); err != nil {
		t.Fatalf("ReconcileAiyingEnabled(true): %v", err)
	}
	if len(bridge.syncCalls) != 1 || bridge.syncCalls[0] != false {
		t.Fatalf("expected SyncEnabled(false) during reconcile, got %+v", bridge.syncCalls)
	}
	bridge.syncCalls = nil

	// 4. SyncEnabled failure rolls back subscription_legacy_sources('aiying').enabled and returns error.
	bridge.syncErr = errors.New("simulated aiying sync failure")
	enabled := true
	if err := svc.updateSources(ctx, []sourceUpdate{{Key: "aiying", Enabled: &enabled}}); err == nil {
		t.Fatal("expected error when aiyingBridge.SyncEnabled fails")
	}
	src, err = svc.getLegacySource(ctx, "aiying")
	if err != nil || src.Enabled {
		t.Fatalf("expected aiying rolled back to false on sync failure, got %+v err=%v", src, err)
	}

	// 5. Enable succeeds cleanly and syncs to plugin bridge.
	bridge.syncErr = nil
	if err := svc.updateSources(ctx, []sourceUpdate{{Key: "aiying", Enabled: &enabled}}); err != nil {
		t.Fatalf("updateSources(aiying=true): %v", err)
	}
	if len(bridge.syncCalls) < 1 || bridge.syncCalls[len(bridge.syncCalls)-1] != true {
		t.Fatalf("expected SyncEnabled(true), got %+v", bridge.syncCalls)
	}

	// 6. PingProvider("aiying") delegates to bridge.Ping.
	pingRes, err := svc.PingProvider(ctx, "aiying")
	if err != nil || pingRes == nil || !pingRes.OK || pingRes.Status != "ok" || pingRes.Provider != "aiying" {
		t.Fatalf("PingProvider(aiying) unexpected: res=%+v err=%v", pingRes, err)
	}

	// 7. Aggregated Search includes aiying candidates and writes a Selection Snapshot.
	searchRes, err := svc.Search(ctx, SearchQuery{
		Keyword:      "三体",
		Providers:    []string{"aiying"},
		SaveSnapshot: true,
	})
	if err != nil {
		t.Fatalf("Search(aiying): %v", err)
	}
	if len(searchRes.ProviderStatuses) != 1 || searchRes.ProviderStatuses[0].Provider != "aiying" || searchRes.ProviderStatuses[0].Status != "ok" || searchRes.ProviderStatuses[0].Count != 2 {
		t.Fatalf("unexpected provider statuses: %+v", searchRes.ProviderStatuses)
	}
	if searchRes.Total != 2 || searchRes.SnapshotID <= 0 {
		t.Fatalf("expected 2 candidates and saved snapshot, got total=%d snapshot_id=%d", searchRes.Total, searchRes.SnapshotID)
	}
	snap, err := svc.GetSnapshot(ctx, searchRes.SnapshotID)
	if err != nil || snap == nil || len(snap.Decisions) != 2 {
		t.Fatalf("expected persisted snapshot with 2 decisions, got %+v err=%v", snap, err)
	}
}

type concurrentAiyingSyncBridge struct {
	mu          sync.Mutex
	pluginState bool
}

func (b *concurrentAiyingSyncBridge) SyncEnabled(_ context.Context, enabled bool) error {
	time.Sleep(time.Millisecond)
	b.mu.Lock()
	b.pluginState = enabled
	b.mu.Unlock()
	return nil
}

func (b *concurrentAiyingSyncBridge) Ping(_ context.Context) (string, string, bool) {
	return "ok", "ok", true
}

func (b *concurrentAiyingSyncBridge) Search(_ context.Context, _ SearchQuery) ([]Candidate, string, error) {
	return nil, "", nil
}

func TestConcurrentAiyingAndHDHiveToggleSerialized(t *testing.T) {
	ctx := context.Background()
	ayBridge := &concurrentAiyingSyncBridge{pluginState: true}
	hdBridge := &concurrentHDHiveSyncBridge{pluginState: true}
	svc, _, _ := newTestEnv(t, []byte("test-aiying-race"), WithAiyingBridge(ayBridge), WithHDHiveBridge(hdBridge))

	const workers = 16
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		want := i%2 == 0
		wg.Add(1)
		go func(v bool) {
			defer wg.Done()
			enAy := v
			enHD := !v
			if err := svc.updateSources(ctx, []sourceUpdate{
				{Key: "aiying", Enabled: &enAy},
				{Key: "hdhive", Enabled: &enHD},
			}); err != nil {
				errCh <- err
			}
		}(want)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent updateSources failed: %v", err)
	}

	aySrc, err := svc.getLegacySource(ctx, "aiying")
	if err != nil {
		t.Fatalf("getLegacySource(aiying): %v", err)
	}
	ayBridge.mu.Lock()
	gotAy := ayBridge.pluginState
	ayBridge.mu.Unlock()
	if aySrc.Enabled != gotAy {
		t.Fatalf("aiying state drift after concurrent toggles: db=%v != plugin=%v", aySrc.Enabled, gotAy)
	}

	hdSrc, err := svc.getLegacySource(ctx, "hdhive")
	if err != nil {
		t.Fatalf("getLegacySource(hdhive): %v", err)
	}
	hdBridge.mu.Lock()
	gotHD := hdBridge.pluginState
	hdBridge.mu.Unlock()
	if hdSrc.Enabled != gotHD {
		t.Fatalf("hdhive state drift after concurrent toggles: db=%v != plugin=%v", hdSrc.Enabled, gotHD)
	}
}

func TestEffectiveUserAgentSanitizationAndCap(t *testing.T) {
	if got := effectiveUserAgent(ProviderConfig{}); got != defaultUserAgent {
		t.Fatalf("empty config should fallback to defaultUserAgent, got %q", got)
	}
	if got := effectiveUserAgent(ProviderConfig{Extra: map[string]any{"user_agent": "  \r\n\t  "}}); got != defaultUserAgent {
		t.Fatalf("whitespace/control-only UA should fallback to defaultUserAgent, got %q", got)
	}
	injected := "  Mozilla/5.0\r\nX-Test: 1\x07\x7f Safari/537.36  "
	wantSanitized := "Mozilla/5.0X-Test: 1 Safari/537.36"
	if got := effectiveUserAgent(ProviderConfig{Extra: map[string]any{"user_agent": injected}}); got != wantSanitized {
		t.Fatalf("sanitized UA = %q, want %q", got, wantSanitized)
	}
	longUA := strings.Repeat("A", 600)
	gotLong := effectiveUserAgent(ProviderConfig{Extra: map[string]any{"user_agent": longUA}})
	if len(gotLong) != maxCustomUserAgentBytes {
		t.Fatalf("capped UA length = %d, want %d", len(gotLong), maxCustomUserAgentBytes)
	}
}

func TestDetectAntiBotHTTP200TightenedAndRealSignals(t *testing.T) {
	htmlHdr := http.Header{"Content-Type": []string{"text/html; charset=utf-8"}}
	jsonHdr := http.Header{"Content-Type": []string{"application/json"}}

	// Normal HTTP 200 HTML containing Turnstile widget & JS strings mentioning challenge words must NOT trigger ErrBlocked.
	normalHTML := `<!doctype html><html><head><title>站内搜索</title>` +
		`<script src="https://challenges.cloudflare.com/turnstile/v0/api.js"></script>` +
		`<script>window.ERR = { a: "browser_proof_invalid", b: "just a moment", c: "browser-challenge" };</script>` +
		`</head><body><div class="cf-turnstile"></div><div class="g-recaptcha"></div><main>正常影片列表</main></body></html>`
	if err := detectAntiBot(http.StatusOK, htmlHdr, normalHTML, "https://example.com/"); err != nil {
		t.Fatalf("normal HTTP 200 HTML should not be blocked, got: %v", err)
	}

	// Normal HTTP 200 JSON must not be blocked.
	if err := detectAntiBot(http.StatusOK, jsonHdr, `{"ok":true,"data":{"items":[{"title":"Just a moment"}]}}`, "https://example.com/api"); err != nil {
		t.Fatalf("normal HTTP 200 JSON should not be blocked, got: %v", err)
	}

	blockedCases := []struct {
		name       string
		status     int
		headers    http.Header
		body       string
		wantSignal string
	}{
		{
			name:       "cf-mitigated challenge header",
			status:     http.StatusForbidden,
			headers:    http.Header{"Cf-Mitigated": []string{"challenge"}},
			body:       `<html><body>blocked</body></html>`,
			wantSignal: "cf-mitigated",
		},
		{
			name:       "HTTP 429 rate limit",
			status:     http.StatusTooManyRequests,
			headers:    jsonHdr,
			body:       `{"error":"too many requests"}`,
			wantSignal: "HTTP 429",
		},
		{
			name:       "CF 403",
			status:     http.StatusForbidden,
			headers:    htmlHdr,
			body:       `<html><body>Access Denied by Cloudflare</body></html>`,
			wantSignal: "HTTP 403",
		},
		{
			name:       "CF 503",
			status:     http.StatusServiceUnavailable,
			headers:    htmlHdr,
			body:       `<html><body>Checking your browser before accessing - Cloudflare</body></html>`,
			wantSignal: "HTTP 503",
		},
		{
			name:       "HTTP 200 challenge title",
			status:     http.StatusOK,
			headers:    htmlHdr,
			body:       `<html><head><title>Just a moment...</title></head><body>Wait</body></html>`,
			wantSignal: "title",
		},
		{
			name:       "HTTP 200 interstitial window._cf_chl_opt",
			status:     http.StatusOK,
			headers:    htmlHdr,
			body:       `<html><head><title>Loading</title></head><body><script>window._cf_chl_opt={cvId:'3'};</script></body></html>`,
			wantSignal: "interstitial",
		},
		{
			name:       "HTTP 200 JSON browser_proof_invalid",
			status:     http.StatusOK,
			headers:    jsonHdr,
			body:       `{"error":"browser_proof_invalid"}`,
			wantSignal: "browser_proof_invalid",
		},
		{
			name:       "HTTP 200 short plain browser-challenge",
			status:     http.StatusOK,
			headers:    http.Header{"Content-Type": []string{"text/plain"}},
			body:       `browser-challenge`,
			wantSignal: "browser-challenge",
		},
	}
	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			err := detectAntiBot(tc.status, tc.headers, tc.body, "https://example.com/")
			if !errors.Is(err, ErrBlocked) {
				t.Fatalf("expected ErrBlocked, got %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantSignal) {
				t.Fatalf("expected signal %q in %q", tc.wantSignal, err.Error())
			}
			if !strings.Contains(err.Error(), "User-Agent") {
				t.Fatalf("expected UA/Cookie/proxy diagnostic hint in %q", err.Error())
			}
		})
	}
}

func TestCustomUserAgentPropagationAcrossProviders(t *testing.T) {
	ctx := context.Background()
	customUA := "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) CustomTestUA/1.0"

	var gotSidhubUA string
	shSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSidhubUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>SeedHub</title></head><body>OK</body></html>`))
	}))
	defer shSrv.Close()

	svc, _, _ := newTestEnv(t, []byte("ua-prop-key"))
	en := true
	base := shSrv.URL + "/"
	_, err := svc.UpdateProvider(ctx, "sidhub", ProviderConfigUpdateRequest{
		Enabled:    &en,
		BaseURL:    &base,
		MirrorURLs: []string{base},
		Extra:      map[string]any{"user_agent": customUA},
	})
	if err != nil {
		t.Fatalf("UpdateProvider(sidhub): %v", err)
	}
	ping, err := svc.PingProvider(ctx, "sidhub")
	if err != nil || !ping.OK {
		t.Fatalf("PingProvider(sidhub) failed: res=%+v err=%v", ping, err)
	}
	if gotSidhubUA != customUA {
		t.Fatalf("sidhub User-Agent = %q, want %q", gotSidhubUA, customUA)
	}
}
