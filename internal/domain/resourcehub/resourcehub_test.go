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

func TestDefaultDisabledAndDian115Unimplemented(t *testing.T) {
	ctx := context.Background()
	svc, _, _ := newTestEnv(t, []byte("test-key-1"))

	views, err := svc.ListProviders(ctx)
	if err != nil {
		t.Fatalf("ListProviders: %v", err)
	}
	if len(views) != 8 {
		t.Fatalf("expected 8 providers, got %d", len(views))
	}
	for _, v := range views {
		if v.Enabled {
			t.Fatalf("expected provider %s disabled by default", v.ProviderKey)
		}
		if v.ProviderKey == "dian115" {
			t.Fatal("dian115 must not be seeded or enabled")
		}
	}

	if _, err := svc.PingProvider(ctx, "dian115"); !errors.Is(err, ErrUnsupportedProvider) {
		t.Fatalf("expected ErrUnsupportedProvider for dian115, got %v", err)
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

	// Production service rejects private base_url and proxy_url on UpdateProvider
	ctx := context.Background()
	svcProd, _, _ := newTestEnv(t, []byte("k"), WithAllowPrivateNetworkForTest(false))
	badBase := "http://127.0.0.1:9999/"
	if _, err := svcProd.UpdateProvider(ctx, "mikan", ProviderConfigUpdateRequest{BaseURL: &badBase}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked for loopback base_url, got %v", err)
	}
	badProxy := "http://10.0.0.2:7890"
	if _, err := svcProd.UpdateProvider(ctx, "mikan", ProviderConfigUpdateRequest{ProxyURL: &badProxy}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked for private proxy_url, got %v", err)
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
