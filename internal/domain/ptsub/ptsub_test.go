package ptsub

import (
	"bytes"
	"context"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

type staticClientsProvider struct {
	clients []DownloadClientInfo
}

func (p *staticClientsProvider) ListDownloadClients(_ context.Context, enabledOnly bool) ([]DownloadClientInfo, error) {
	if !enabledOnly {
		return append([]DownloadClientInfo(nil), p.clients...), nil
	}
	var out []DownloadClientInfo
	for _, c := range p.clients {
		if c.Enabled {
			out = append(out, c)
		}
	}
	return out, nil
}

type fakeLibraryChecker struct {
	inLib map[int64]string
}

func (f *fakeLibraryChecker) IsInLibrary(_ context.Context, _ string, tmdbID int64, _ int) (bool, string, error) {
	if title, ok := f.inLib[tmdbID]; ok {
		return true, title, nil
	}
	return false, "", nil
}

func sampleBencodeTorrent(name string) []byte {
	// Valid minimal bencoded torrent dictionary containing an "info" dict.
	info := fmt.Sprintf("d6:lengthi1048576e4:name%d:%s12:piece lengthi16384e6:pieces20:01234567890123456789e", len(name), name)
	return []byte("d8:announce22:http://tracker.invalid4:info" + info + "e")
}

func openTestDB(t *testing.T) (*db.Manager, *subscription.Service) {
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

	subSvc := subscription.NewService(
		subscription.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
	)
	if err := subSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("subSvc.EnsureSchema: %v", err)
	}
	return mgr, subSvc
}

func TestMigration0006IdempotentAndSafeDefaults(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mhPath := filepath.Join(dir, "mediahub.db")
	telPath := filepath.Join(dir, "telemetry.db")

	mgr1, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      mhPath,
		TelemetryDBPath:     telPath,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("first db.Open: %v", err)
	}
	if err := mgr1.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}

	// Re-open and run EnsureSchema twice to prove strict idempotency.
	mgr2, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      mhPath,
		TelemetryDBPath:     telPath,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("second db.Open: %v", err)
	}
	defer mgr2.Close()

	svc := NewService(WithDB(mgr2.MediaHub.Reader, mgr2.MediaHub.Writer, []byte("test-encryption-key-32bytes-0001")))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema 1: %v", err)
	}
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema 2: %v", err)
	}

	cfg, err := svc.GetConfigView(ctx)
	if err != nil {
		t.Fatalf("GetConfigView: %v", err)
	}
	if cfg.RSSEnabled {
		t.Fatal("expected safe default rss_enabled=false")
	}
	if cfg.DryRunDefault {
		t.Fatal("expected default dry_run_default=false (real execution mode)")
	}
	if cfg.DefaultSavePath != "/media/待上传/" {
		t.Fatalf("unexpected default_save_path=%q", cfg.DefaultSavePath)
	}
	if cfg.DefaultCategory != "115" {
		t.Fatalf("unexpected default_category=%q", cfg.DefaultCategory)
	}
}

func TestSiteCredentialsEncryptedAtRestAndRedactedInAPI(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	// Fail closed when no encryption key is supplied.
	noKeySvc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, nil))
	if _, err := noKeySvc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:    "NoKey",
		SiteURL: "https://nokey.example",
		APIKey:  "PLAIN_API_KEY_SHOULD_FAIL",
	}); !errors.Is(err, ErrEncryptionKeyRequired) {
		t.Fatalf("expected ErrEncryptionKeyRequired without key, got %v", err)
	}

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("ptsub-unit-test-secret-key-0123456")))
	rssPlain := "https://tracker.example/torrentrss.php?rows=50&passkey=SUPER_SECRET_PASSKEY_987654"
	cookiePlain := "c_secure_uid=MTIzNA==; c_secure_pass=SUPER_SECRET_COOKIE_XYZ"
	apiKeyPlain := "MT_SUPER_SECRET_API_KEY_555666"

	created, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:        "TrackerOne",
		SiteURL:     "https://tracker.example",
		AdapterType: AdapterNexusPHP,
		RSSURL:      rssPlain,
		Cookie:      cookiePlain,
		APIKey:      apiKeyPlain,
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	if !created.HasRSSURL || !created.HasCookie || !created.HasAPIKey {
		t.Fatalf("expected all has_* booleans true, got %+v", created)
	}

	// Verify raw SQLite columns are encrypted with enc:v1: and contain zero plaintext.
	var rssEnc, cookieEnc, apiEnc string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT rss_url_enc, cookie_enc, api_key_enc FROM pt_sites WHERE id = ?`, created.ID).
		Scan(&rssEnc, &cookieEnc, &apiEnc); err != nil {
		t.Fatalf("query raw columns: %v", err)
	}
	for label, val := range map[string]string{"rss": rssEnc, "cookie": cookieEnc, "api_key": apiEnc} {
		if !strings.HasPrefix(val, "enc:v1:") {
			t.Fatalf("%s column is not enc:v1: encrypted: %q", label, val)
		}
	}
	for _, secret := range []string{"SUPER_SECRET_PASSKEY_987654", "SUPER_SECRET_COOKIE_XYZ", apiKeyPlain} {
		if strings.Contains(rssEnc+cookieEnc+apiEnc, secret) {
			t.Fatalf("raw DB columns leaked secret %q", secret)
		}
	}

	// Verify HTTP API GET /sites never echoes plaintext secrets.
	r := chi.NewRouter()
	svc.MountRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/subscription-center/pt/sites", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /sites = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{"SUPER_SECRET_PASSKEY_987654", "SUPER_SECRET_COOKIE_XYZ", apiKeyPlain, rssPlain, cookiePlain} {
		if strings.Contains(body, secret) {
			t.Fatalf("GET /sites leaked plaintext secret %q in body: %s", secret, body)
		}
	}

	// Updating with empty secret fields MUST preserve existing encrypted credentials.
	if _, err := svc.UpdateSite(ctx, created.ID, PTSiteUpsertRequest{Name: "TrackerOneRenamed"}); err != nil {
		t.Fatalf("UpdateSite: %v", err)
	}
	rawSite, err := svc.store.GetSite(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetSite: %v", err)
	}
	if rawSite.RSSURL != rssPlain || rawSite.Cookie != cookiePlain || rawSite.APIKey != apiKeyPlain {
		t.Fatalf("empty update unexpectedly altered stored credentials")
	}
}

func TestRSS2AndAtomParsingAndSeenDedupe(t *testing.T) {
	site := PTSite{ID: 1, Name: "MockRSS", Domain: "rss.example", AdapterType: AdapterRSSGeneric}

	rssXML := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <title>Mock PT Feed</title>
    <item>
      <title>[2xFree] Dune.Part.Two.2024.2160p.UHD.BluRay.DIY.BDMV.iso</title>
      <guid isPermaLink="false">guid-dune-iso-001</guid>
      <description>沙丘2 蓝光单文件ISO原盘 68.4 GB 免费</description>
      <enclosure url="https://rss.example/download.php?id=101&amp;passkey=SECRET_PK" length="73443940761" type="application/x-bittorrent" />
      <pubDate>Mon, 28 Dec 2026 08:00:00 +0800</pubDate>
    </item>
    <item>
      <title>Three.Body.2023.S01E05.1080p.WEB-DL.HEVC.中字</title>
      <link>magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567&amp;dn=ThreeBody</link>
      <description>三体 第5集 3.2 GB [Free]</description>
    </item>
  </channel>
</rss>`

	rssItems, err := ParseFeedXML([]byte(rssXML), site)
	if err != nil {
		t.Fatalf("ParseFeedXML RSS2: %v", err)
	}
	if len(rssItems) != 2 {
		t.Fatalf("want 2 RSS items, got %d", len(rssItems))
	}
	if !rssItems[0].Is2xFree || !rssItems[0].IsFree || rssItems[0].SizeBytes != 73443940761 {
		t.Fatalf("unexpected item[0]: %+v", rssItems[0])
	}
	if rssItems[1].Season != 1 || rssItems[1].Episode != 5 || rssItems[1].InfoHash != "0123456789abcdef0123456789abcdef01234567" || !rssItems[1].IsFree {
		t.Fatalf("unexpected item[1]: %+v", rssItems[1])
	}

	atomXML := `<?xml version="1.0" encoding="utf-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>Mock Atom PT</title>
  <entry>
    <id>urn:pt:atom:500</id>
    <title>Frieren.S01E12.1080p.WEB-DL.HEVC.双语.mkv</title>
    <summary>葬送的芙莉莲 第12集 1.8 GB Free</summary>
    <link rel="enclosure" href="https://rss.example/dl/500.torrent" length="1932735283" type="application/x-bittorrent"/>
    <updated>2026-12-28T04:00:00Z</updated>
  </entry>
</feed>`

	atomItems, err := ParseFeedXML([]byte(atomXML), site)
	if err != nil {
		t.Fatalf("ParseFeedXML Atom: %v", err)
	}
	if len(atomItems) != 1 || atomItems[0].Season != 1 || atomItems[0].Episode != 12 || atomItems[0].DownloadURL != "https://rss.example/dl/500.torrent" || !atomItems[0].IsFree {
		t.Fatalf("unexpected atom item: %+v", atomItems)
	}

	// Verify pt_rss_seen deduplication in SQLite.
	ctx := context.Background()
	mgr, _ := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")))
	created, err := svc.CreateSite(ctx, PTSiteUpsertRequest{Name: "MockRSS", SiteURL: "https://rss.example", AdapterType: AdapterRSSGeneric})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	key := ComputeRSSItemKey(rssItems[0])
	if strings.Contains(key, "SECRET_PK") {
		t.Fatalf("RSS seen key leaked passkey: %q", key)
	}
	seen, _ := svc.store.IsRSSSeen(ctx, created.ID, key)
	if seen {
		t.Fatal("expected unseen before MarkRSSSeen")
	}
	if err := svc.store.MarkRSSSeen(ctx, created.ID, key, rssItems[0].Title); err != nil {
		t.Fatalf("MarkRSSSeen: %v", err)
	}
	seen, _ = svc.store.IsRSSSeen(ctx, created.ID, key)
	if !seen {
		t.Fatal("expected seen after MarkRSSSeen")
	}
}

func TestMTeamV2AdapterSearchAndGenDlToken(t *testing.T) {
	ctx := context.Background()
	const testKey = "MT_TEST_API_KEY_ABC123"
	var gotSearchHeader, gotTokenHeader string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/torrent/search":
			gotSearchHeader = r.Header.Get("x-api-key")
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["keyword"] != "Dune" {
				t.Errorf("unexpected search keyword: %v", body["keyword"])
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "0",
				"data": map[string]any{
					"data": []map[string]any{
						{
							"id":          "998877",
							"name":        "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi.HEVC.mkv",
							"smallDescr":  "沙丘2 4K REMUX 杜比视界 中字",
							"size":        "68900000000",
							"createdDate": "2026-12-28 10:00:00",
							"status": map[string]any{
								"seeders":  "420",
								"leechers": "15",
								"discount": "_2X_FREE",
							},
						},
					},
				},
			})
		case "/api/torrent/genDlToken":
			gotTokenHeader = r.Header.Get("x-api-key")
			if r.URL.Query().Get("id") != "998877" {
				t.Errorf("unexpected genDlToken id: %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "0",
				"data": "https://dl.m-team.invalid/download/one-time-token.torrent",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	mgr, _ := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithHTTPClient(ts.Client()),
	)
	site := PTSite{
		ID:          1,
		Name:        "M-Team",
		Domain:      "m-team.cc",
		SiteURL:     ts.URL,
		AdapterType: AdapterMTeamV2,
		APIKey:      testKey,
	}

	cands, err := svc.SearchSite(ctx, site, "Dune", "movie")
	if err != nil {
		t.Fatalf("searchMTeamV2: %v", err)
	}
	if gotSearchHeader != testKey {
		t.Fatalf("expected x-api-key=%q, got %q", testKey, gotSearchHeader)
	}
	if len(cands) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(cands))
	}
	c := cands[0]
	if c.TorrentID != "998877" || !c.Is2xFree || !c.IsFree || c.Seeders != 420 || c.Leechers != 15 {
		t.Fatalf("unexpected mteam candidate: %+v", c)
	}

	dlURL, err := svc.GenMTeamDlToken(ctx, site, c.TorrentID)
	if err != nil {
		t.Fatalf("GenMTeamDlToken: %v", err)
	}
	if gotTokenHeader != testKey {
		t.Fatalf("expected genDlToken x-api-key=%q, got %q", testKey, gotTokenHeader)
	}
	if dlURL != "https://dl.m-team.invalid/download/one-time-token.torrent" {
		t.Fatalf("unexpected dlURL=%q", dlURL)
	}
}

func TestNexusPHPAdapterNormalAndAntiBotLoginErrors(t *testing.T) {
	ctx := context.Background()
	var mode string
	var gotCookie string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie = r.Header.Get("Cookie")
		switch mode {
		case "cf":
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<html><head><title>Just a moment...</title></head><body>cf-chl-bypass</body></html>`))
		case "login":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html><body><form action="takelogin.php"><input name="password"/></form></body></html>`))
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<html><body>
<table class="torrents">
  <tr><th>Type</th><th>Name</th><th>Time</th><th>Size</th><th>Seeders</th><th>Leechers</th></tr>
  <tr>
    <td>Movie</td>
    <td>
      <table class="torrentname"><tr><td>
        <a title="Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.HEVC.mkv" href="details.php?id=45678&amp;hit=1"><b>Dune.Part.Two...</b></a>
        <img class="pro_free2up" alt="2X Free" />
        <br/>沙丘2 杜比视界 中文字幕
      </td><td><a href="download.php?id=45678">DL</a></td></tr></table>
    </td>
    <td>1h</td>
    <td>64.20<br/>GB</td>
    <td>128</td>
    <td>9</td>
  </tr>
  <tr>
    <td>Movie</td>
    <td>
      <a href="details.php?id=45679">Oppenheimer.2023.1080p.BluRay.x264.mkv</a>
      <img class="pro_free" alt="Free" />
      <br/>奥本海默
      <a href="download.php?id=45679">DL</a>
    </td>
    <td>2h</td>
    <td>18.5 GB</td>
    <td>55</td>
    <td>3</td>
  </tr>
</table>
</body></html>`))
		}
	}))
	defer ts.Close()

	mgr, _ := openTestDB(t)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithHTTPClient(ts.Client()),
	)
	site := PTSite{
		ID:          2,
		Name:        "NexusDemo",
		Domain:      "nexus.example",
		SiteURL:     ts.URL,
		AdapterType: AdapterNexusPHP,
		Cookie:      "uid=123; pass=testcookie",
	}

	// 1. Normal HTML parsing.
	mode = "ok"
	cands, err := svc.SearchSite(ctx, site, "Dune", "movie")
	if err != nil {
		t.Fatalf("searchNexusPHP normal: %v", err)
	}
	if gotCookie != site.Cookie {
		t.Fatalf("expected Cookie header forwarded, got %q", gotCookie)
	}
	if len(cands) != 2 {
		t.Fatalf("expected 2 parsed torrents, got %d", len(cands))
	}
	if !cands[0].Is2xFree || !cands[0].IsFree || cands[0].Seeders != 128 || cands[0].Leechers != 9 || !strings.HasSuffix(cands[0].DownloadURL, "/download.php?id=45678") {
		t.Fatalf("unexpected candidate[0]: %+v", cands[0])
	}
	if !cands[1].IsFree || cands[1].Is2xFree || cands[1].Seeders != 55 || cands[1].Leechers != 3 {
		t.Fatalf("unexpected candidate[1]: %+v", cands[1])
	}

	// 2. Cloudflare challenge MUST return clear Chinese error (ErrAntiBotBlocked), never empty list.
	mode = "cf"
	if _, err := svc.SearchSite(ctx, site, "Dune", "movie"); !errors.Is(err, ErrAntiBotBlocked) {
		t.Fatalf("expected ErrAntiBotBlocked on CF challenge, got %v", err)
	}

	// 3. Login redirect/form MUST return clear Chinese error (ErrSiteAuthRequired).
	mode = "login"
	if _, err := svc.SearchSite(ctx, site, "Dune", "movie"); !errors.Is(err, ErrSiteAuthRequired) {
		t.Fatalf("expected ErrSiteAuthRequired on login page, got %v", err)
	}
}

func TestMPSiteImportJSONAndHTTPAndReadOnlySnapshot(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	const mpToken = "MP_TEMP_TOKEN_NEVER_ECHO_999"
	mpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("MP snapshot/import MUST be read-only GET, got %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-API-KEY") != mpToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/site/":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":        10,
					"name":      "M-Team",
					"domain":    "m-team.cc",
					"url":       "https://kp.m-team.cc",
					"rss":       "https://rss.m-team.cc/api/rss?passkey=MT_SECRET_PK",
					"apikey":    "MT_SECRET_KEY",
					"is_active": true,
					"proxy":     true,
					"pri":       1,
				},
				{
					"id":        11,
					"name":      "HDHome",
					"domain":    "hdhome.org",
					"url":       "https://hdhome.org",
					"cookie":    "c_secure_uid=abc; c_secure_pass=HDH_SECRET_CK",
					"is_active": true,
					"pri":       2,
				},
			})
		case "/api/v1/site/userdata/latest":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"domain":       "m-team.cc",
					"name":         "M-Team",
					"username":     "tester01",
					"user_level":   "Power User",
					"upload":       int64(1099511627776),
					"download":     int64(107374182400),
					"ratio":        10.24,
					"bonus":        88888.5,
					"seeding":      120,
					"seeding_size": int64(549755813888),
					"updated_day":  "2026-12-28",
					"updated_time": "12:00:00",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mpServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithMoviePilotHTTPClient(mpServer.Client()),
	)

	// 1. Offline JSON import.
	jsonRes, err := svc.ImportMPSites(ctx, MPImportSitesRequest{
		Mode:    "json",
		RawJSON: `[{"id":10,"name":"M-Team Offline","domain":"M-TEAM.CC","url":"https://kp.m-team.cc","apikey":"OFFLINE_KEY"}]`,
	})
	if err != nil {
		t.Fatalf("ImportMPSites json: %v", err)
	}
	if jsonRes.Added != 1 || jsonRes.Items[0].AdapterType != AdapterMTeamV2 || !jsonRes.Items[0].HasAPIKey {
		t.Fatalf("unexpected json import result: %+v", jsonRes)
	}
	rawJSONResp, _ := json.Marshal(jsonRes)
	if strings.Contains(string(rawJSONResp), "OFFLINE_KEY") {
		t.Fatalf("JSON import response leaked plaintext key: %s", rawJSONResp)
	}

	// 2. Live read-only MP HTTP import (idempotent upsert: m-team.cc updates, hdhome.org adds).
	apiRes, err := svc.ImportMPSites(ctx, MPImportSitesRequest{
		Mode:    "api",
		BaseURL: mpServer.URL,
		Token:   mpToken,
	})
	if err != nil {
		t.Fatalf("ImportMPSites api: %v", err)
	}
	if apiRes.Added != 1 || apiRes.Updated != 1 {
		t.Fatalf("expected added=1 updated=1 on idempotent upsert, got %+v", apiRes)
	}
	rawAPIResp, _ := json.Marshal(apiRes)
	for _, secret := range []string{mpToken, "MT_SECRET_PK", "MT_SECRET_KEY", "HDH_SECRET_CK"} {
		if strings.Contains(string(rawAPIResp), secret) {
			t.Fatalf("API import response leaked secret %q: %s", secret, rawAPIResp)
		}
	}

	// 3. Read-only MP snapshot sync.
	snapRes, err := svc.SyncMPSnapshot(ctx, MPSnapshotSyncRequest{
		BaseURL: mpServer.URL,
		Token:   mpToken,
	})
	if err != nil {
		t.Fatalf("SyncMPSnapshot: %v", err)
	}
	if snapRes.Total != 2 {
		t.Fatalf("expected 2 snapshots, got %d", snapRes.Total)
	}
	foundMT := false
	for _, sn := range snapRes.Items {
		if sn.Domain == "m-team.cc" && sn.Username == "tester01" && sn.Seeding == 120 && sn.HasData {
			foundMT = true
		}
	}
	if !foundMT {
		t.Fatalf("expected merged M-Team userdata snapshot, got %+v", snapRes.Items)
	}
}

func TestSubscriptionMatchingRulesAndQBPushPipeline(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	// Create movie + TV subscriptions in PR #35 content_subscriptions.
	duneSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:         "沙丘2",
		OriginalTitle: "Dune: Part Two",
		MediaType:     "movie",
		TMDBID:        693134,
		Year:          2024,
	})
	if err != nil {
		t.Fatalf("CreateContent dune: %v", err)
	}
	tvSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:         "三体",
		OriginalTitle: "Three-Body",
		MediaType:     "tv",
		TMDBID:        136283,
		Year:          2023,
		Season:        1,
	})
	if err != nil {
		t.Fatalf("CreateContent tv: %v", err)
	}

	// Mock PT RSS & .torrent server.
	torrentBytes := sampleBencodeTorrent("Dune.Part.Two.2024.2160p.UHD.BluRay.DIY.BDMV.iso")
	var ptServer *httptest.Server
	ptServer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rss.xml":
			xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Dune.Part.Two.2024.2160p.UHD.BluRay.DIY.BDMV.iso</title>
    <guid>guid-dune-iso</guid>
    <description>沙丘2 单文件ISO原盘 [Free]</description>
    <enclosure url="%s/download.php?id=1" length="68000000000" type="application/x-bittorrent" />
  </item>
  <item>
    <title>Dune.Part.Two.2024/BDMV/STREAM/00001.m2ts</title>
    <guid>guid-dune-bdmv-frag</guid>
    <description>原盘碎片应被规则拦截</description>
    <enclosure url="%s/download.php?id=2" length="30000000000" type="application/x-bittorrent" />
  </item>
  <item>
    <title>Dune.Part.Two.2024.1080p.澳门新葡京.博彩.mkv</title>
    <guid>guid-dune-spam</guid>
    <description>广告词应被拦截</description>
    <enclosure url="%s/download.php?id=3" length="4000000000" type="application/x-bittorrent" />
  </item>
  <item>
    <title>Three-Body.2023.S01E02.1080p.WEB-DL.HEVC.中字.mkv</title>
    <guid>guid-threebody-s01e02</guid>
    <link>magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa&amp;dn=ThreeBodyS01E02</link>
    <description>三体 第2集 2.5 GB</description>
  </item>
</channel></rss>`, ptServer.URL, ptServer.URL, ptServer.URL)
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(xmlBody))
		case "/download.php":
			if r.Header.Get("Cookie") != "uid=7; pass=sitecookie" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(torrentBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ptServer.Close()

	// Mock qBittorrent server recording logins & uploads.
	type qbUpload struct {
		mode      string
		savepath  string
		category  string
		magnetURL string
		fileBytes []byte
		fileName  string
	}
	var qbMu sync.Mutex
	var qbLogins int
	var qbUploads []qbUpload

	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			_ = r.ParseForm()
			if r.FormValue("username") != "admin" || r.FormValue("password") != "qbpass" {
				_, _ = w.Write([]byte("Fails."))
				return
			}
			qbMu.Lock()
			qbLogins++
			qbMu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "mock-sid", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			c, err := r.Cookie("SID")
			if err != nil || c.Value != "mock-sid" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			ct := r.Header.Get("Content-Type")
			if strings.HasPrefix(ct, "multipart/form-data") {
				if err := r.ParseMultipartForm(32 << 20); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				f, hdr, err := r.FormFile("torrents")
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				data, _ := io.ReadAll(f)
				_ = f.Close()
				qbMu.Lock()
				qbUploads = append(qbUploads, qbUpload{
					mode:      "torrent_file",
					savepath:  r.FormValue("savepath"),
					category:  r.FormValue("category"),
					fileBytes: data,
					fileName:  hdr.Filename,
				})
				qbMu.Unlock()
			} else {
				_ = r.ParseForm()
				qbMu.Lock()
				qbUploads = append(qbUploads, qbUpload{
					mode:      "magnet",
					savepath:  r.FormValue("savepath"),
					category:  r.FormValue("category"),
					magnetURL: r.FormValue("urls"),
				})
				qbMu.Unlock()
			}
			_, _ = w.Write([]byte("Ok."))
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{
				{
					ID:              1,
					Name:            "115-qB",
					ClientType:      "qbittorrent",
					BaseURL:         qbServer.URL,
					Username:        "admin",
					Password:        "qbpass",
					Enabled:         true,
					IsDefault:       true,
					VerifyTLS:       true,
					DefaultCategory: "115",
				},
			},
		}),
		WithHTTPClient(ptServer.Client()),
		WithQBHTTPClient(qbServer.Client()),
	)

	site, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:        "LocalMockPT",
		SiteURL:     ptServer.URL,
		AdapterType: AdapterNexusPHP,
		RSSURL:      ptServer.URL + "/rss.xml?passkey=TEST_PASSKEY_123",
		Cookie:      "uid=7; pass=sitecookie",
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	// 1. Dry-Run RSS: single-file .iso + S01E02 magnet match (BDMV fragment & gambling spam blocked), ZERO qBittorrent requests.
	dryTrue := true
	dryRes, err := svc.RunRSS(ctx, RSSRunRequest{DryRun: &dryTrue})
	if err != nil {
		t.Fatalf("RunRSS dry_run=true: %v", err)
	}
	if dryRes.WouldPushCount != 2 || dryRes.PushedCount != 0 {
		t.Fatalf("expected would_push=2 pushed=0, got %+v", dryRes)
	}
	if qbLogins != 0 || len(qbUploads) != 0 {
		t.Fatalf("dry_run MUST make zero qBittorrent calls, got logins=%d uploads=%d", qbLogins, len(qbUploads))
	}

	// 2. Real RSS push: qBittorrent receives multipart .torrent with savepath=/media/待上传/ & category=115 + magnet upload.
	dryFalse := false
	realRes, err := svc.RunRSS(ctx, RSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("RunRSS dry_run=false: %v", err)
	}
	if realRes.PushedCount != 2 || realRes.FailedCount != 0 {
		t.Fatalf("expected pushed=2 failed=0, got %+v", realRes)
	}
	if len(qbUploads) != 2 {
		t.Fatalf("expected 2 qB uploads, got %d", len(qbUploads))
	}
	if qbUploads[0].mode != "torrent_file" || qbUploads[0].savepath != "/media/待上传/" || qbUploads[0].category != "115" || !bytes.Equal(qbUploads[0].fileBytes, torrentBytes) {
		t.Fatalf("unexpected multipart torrent upload[0]: %+v", qbUploads[0])
	}
	if qbUploads[1].mode != "magnet" || qbUploads[1].savepath != "/media/待上传/" || qbUploads[1].category != "115" || !strings.HasPrefix(qbUploads[1].magnetURL, "magnet:?xt=urn:btih:aaaa") {
		t.Fatalf("unexpected magnet upload[1]: %+v", qbUploads[1])
	}

	// 3. Re-running RSS skips already seen items with zero new uploads.
	reRun, err := svc.RunRSS(ctx, RSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("RunRSS second pass: %v", err)
	}
	if reRun.PushedCount != 0 || len(qbUploads) != 2 {
		t.Fatalf("expected 0 new pushes on re-run, got %+v uploads=%d", reRun, len(qbUploads))
	}

	// 4. Direct duplicate push by same (subscription_id, season, episode) MUST be intercepted as skipped_duplicate.
	tvSubID := tvSub.ID
	dupEpRes, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:         site.ID,
		SubscriptionID: &tvSubID,
		Title:          "Three-Body.2023.S01E02.2160p.AnotherRelease.mkv",
		MagnetURL:      "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		GUID:           "guid-different-release-s01e02",
		Season:         1,
		Episode:        2,
		DryRun:         &dryFalse,
	})
	if err != nil {
		t.Fatalf("PushCandidate dup episode: %v", err)
	}
	if dupEpRes.Status != StatusSkippedDuplicate || len(qbUploads) != 2 {
		t.Fatalf("expected skipped_duplicate for same subscription S01E02, got %+v uploads=%d", dupEpRes, len(qbUploads))
	}

	// 5. Direct duplicate push by same info_hash MUST be intercepted as skipped_duplicate.
	duneID := duneSub.ID
	dupHashRes, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:         site.ID,
		SubscriptionID: &duneID,
		Title:          "Dune.Part.Two.2024.Clone.iso",
		DownloadURL:    ptServer.URL + "/download.php?id=1",
		GUID:           "guid-different-dune",
		DryRun:         &dryFalse,
	})
	if err != nil {
		t.Fatalf("PushCandidate dup hash: %v", err)
	}
	if dupHashRes.Status != StatusSkippedDuplicate || len(qbUploads) != 2 {
		t.Fatalf("expected skipped_duplicate by extracted bencode info_hash, got %+v uploads=%d", dupHashRes, len(qbUploads))
	}

	// 6. Verify skip_in_library behavior.
	libSvc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithLibraryChecker(&fakeLibraryChecker{inLib: map[int64]string{693134: "沙丘2"}}),
		WithHTTPClient(ptServer.Client()),
		WithQBHTTPClient(qbServer.Client()),
	)
	// Clear pt_rss_seen to re-evaluate RSS against in-library checker.
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `DELETE FROM pt_rss_seen`)
	libDry, err := libSvc.RunRSS(ctx, RSSRunRequest{DryRun: &dryTrue})
	if err != nil {
		t.Fatalf("RunRSS with library checker: %v", err)
	}
	if libDry.SkippedLibrary != 1 {
		t.Fatalf("expected skipped_in_library=1 for Dune, got %+v", libDry)
	}
}

func TestP2_1_MagnetTrackerPasskeyRedactedInSearchAndRestoredOnPush(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	const trackerPasskey = "SECRET_TRACKER_PASSKEY_778899"
	const pathSecret = "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"
	rawMagnet := "magnet:?xt=urn:btih:1111222233334444555566667777888899990000&dn=Dune.2024.2160p&tr=" +
		url.QueryEscape("https://tracker.private.example/announce/"+pathSecret+"?passkey="+trackerPasskey)

	ptServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Dune.Part.Two.2024.2160p.REMUX.mkv</title>
    <guid>guid-magnet-tracker-secret</guid>
    <link>%s</link>
    <description>沙丘2 64 GB Free</description>
  </item>
</channel></rss>`, strings.ReplaceAll(rawMagnet, "&", "&amp;"))
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(xmlBody))
	}))
	defer ptServer.Close()

	var pushedMagnet string
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-p2-1", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
			return
		}
		if r.URL.Path == "/api/v2/torrents/add" {
			_ = r.ParseForm()
			pushedMagnet = r.FormValue("urls")
			_, _ = w.Write([]byte("Ok."))
			return
		}
		http.NotFound(w, r)
	}))
	defer qbServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "115-qB", ClientType: "qbittorrent", BaseURL: qbServer.URL,
				Username: "admin", Password: "pw", Enabled: true, IsDefault: true,
			}},
		}),
		WithHTTPClient(ptServer.Client()),
		WithQBHTTPClient(qbServer.Client()),
	)
	site, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:        "MagnetPT",
		SiteURL:     ptServer.URL,
		AdapterType: AdapterRSSGeneric,
		RSSURL:      ptServer.URL + "/rss.xml",
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	// 1. /pt/search HTTP response MUST NOT contain tracker passkey or path token.
	r := chi.NewRouter()
	svc.MountRoutes(r)
	searchBody, _ := json.Marshal(SearchRequest{Keyword: "Dune"})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/subscription-center/pt/search", bytes.NewReader(searchBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /pt/search = %d: %s", rec.Code, rec.Body.String())
	}
	respStr := rec.Body.String()
	for _, secret := range []string{trackerPasskey, pathSecret} {
		if strings.Contains(respStr, secret) {
			t.Fatalf("/pt/search leaked magnet tracker credential %q in response: %s", secret, respStr)
		}
	}

	var parsed struct {
		Data SearchResult `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal search result: %v", err)
	}
	if len(parsed.Data.Candidates) != 1 {
		t.Fatalf("expected 1 search candidate, got %d", len(parsed.Data.Candidates))
	}
	cand := parsed.Data.Candidates[0]

	// 2. Pushing the masked candidate returned to the UI MUST restore the raw tracker URL from server cache.
	dryFalse := false
	pushRes, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:    site.ID,
		Title:     cand.Title,
		MagnetURL: cand.MagnetURL,
		GUID:      cand.GUID,
		InfoHash:  cand.InfoHash,
		DryRun:    &dryFalse,
	})
	if err != nil {
		t.Fatalf("PushCandidate: %v", err)
	}
	if pushRes.Status != StatusPushed {
		t.Fatalf("expected status=pushed, got %+v", pushRes)
	}
	if pushedMagnet != rawMagnet {
		t.Fatalf("expected qBittorrent to receive original raw magnet with tracker passkey, got %q want %q", pushedMagnet, rawMagnet)
	}
}

func TestP2_2_ConcurrentDuplicateDispatchesSerializedToSingleQBUpload(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var qbAddCount atomic.Int32
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-p2-2", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/torrents/add":
			// Slight delay to widen the TOCTOU window if serialization were missing.
			time.Sleep(40 * time.Millisecond)
			qbAddCount.Add(1)
			_, _ = w.Write([]byte("Ok."))
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "115-qB", ClientType: "qbittorrent", BaseURL: qbServer.URL,
				Username: "admin", Password: "pw", Enabled: true, IsDefault: true,
			}},
		}),
		WithQBHTTPClient(qbServer.Client()),
	)

	dryFalse := false
	req := PushRequest{
		SiteID:    1,
		Title:     "Dune.Part.Two.2024.2160p.REMUX.mkv",
		MagnetURL: "magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc",
		GUID:      "guid-concurrent-dup",
		DryRun:    &dryFalse,
	}

	var wg sync.WaitGroup
	results := make([]*PushResult, 2)
	errs := make([]error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = svc.PushCandidate(ctx, req)
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < 2; i++ {
		if errs[i] != nil {
			t.Fatalf("goroutine %d error: %v", i, errs[i])
		}
	}
	if got := qbAddCount.Load(); got != 1 {
		t.Fatalf("expected exactly 1 qBittorrent add call under concurrency, got %d (results=%+v, %+v)", got, results[0], results[1])
	}
	pushed, skipped := 0, 0
	for _, r := range results {
		switch r.Status {
		case StatusPushed:
			pushed++
		case StatusSkippedDuplicate:
			skipped++
		}
	}
	if pushed != 1 || skipped != 1 {
		t.Fatalf("expected 1 pushed + 1 skipped_duplicate, got pushed=%d skipped=%d", pushed, skipped)
	}
}

func TestP2_3_PreserveLastMPSnapshotOnUserdataFailureOrMalformedJSON(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	var udMode atomic.Value
	udMode.Store("ok")
	const mpToken = "MP_SNAP_TEST_TOKEN"

	mpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-KEY") != mpToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/v1/site/":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 10, "name": "M-Team", "domain": "m-team.cc", "url": "https://kp.m-team.cc", "is_active": true},
			})
		case "/api/v1/site/userdata/latest":
			switch udMode.Load().(string) {
			case "ok":
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"domain": "m-team.cc", "name": "M-Team", "username": "alice", "user_level": "Elite",
						"upload": int64(2199023255552), "download": int64(107374182400), "ratio": 20.48,
						"bonus": 123456.0, "seeding": 88, "seeding_size": int64(429496729600),
					},
				})
			case "fail":
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte("upstream timeout"))
			case "malformed":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data": [not valid json`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer mpServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithMoviePilotHTTPClient(mpServer.Client()),
	)

	// 1. Initial good sync persists non-zero metrics.
	snap1, err := svc.SyncMPSnapshot(ctx, MPSnapshotSyncRequest{BaseURL: mpServer.URL, Token: mpToken})
	if err != nil {
		t.Fatalf("initial SyncMPSnapshot: %v", err)
	}
	if len(snap1.Items) != 1 || snap1.Items[0].UploadBytes != 2199023255552 || snap1.Items[0].Seeding != 88 {
		t.Fatalf("unexpected initial snapshot: %+v", snap1.Items)
	}

	// 2. HTTP 502 on userdata/latest MUST fail sync and preserve prior metrics untouched.
	udMode.Store("fail")
	if _, err := svc.SyncMPSnapshot(ctx, MPSnapshotSyncRequest{BaseURL: mpServer.URL, Token: mpToken}); err == nil {
		t.Fatal("expected error when userdata/latest returns 502")
	}
	afterFail, err := svc.ListMPSnapshots(ctx)
	if err != nil {
		t.Fatalf("ListMPSnapshots after fail: %v", err)
	}
	if len(afterFail.Items) != 1 || afterFail.Items[0].UploadBytes != 2199023255552 || afterFail.Items[0].Seeding != 88 || afterFail.Items[0].Username != "alice" {
		t.Fatalf("prior good snapshot was clobbered on HTTP failure: %+v", afterFail.Items)
	}

	// 3. Malformed JSON on userdata/latest MUST fail sync and preserve prior metrics untouched.
	udMode.Store("malformed")
	if _, err := svc.SyncMPSnapshot(ctx, MPSnapshotSyncRequest{BaseURL: mpServer.URL, Token: mpToken}); err == nil {
		t.Fatal("expected error when userdata/latest returns malformed JSON")
	}
	afterMalformed, err := svc.ListMPSnapshots(ctx)
	if err != nil {
		t.Fatalf("ListMPSnapshots after malformed: %v", err)
	}
	if len(afterMalformed.Items) != 1 || afterMalformed.Items[0].UploadBytes != 2199023255552 || afterMalformed.Items[0].Bonus != 123456.0 {
		t.Fatalf("prior good snapshot was clobbered on malformed JSON: %+v", afterMalformed.Items)
	}
}

func TestP2_4_CanonicalizeBase32BTIHForDeduplication(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	rawHashBytes := []byte{
		0x01, 0x23, 0x45, 0x67, 0x89, 0xab, 0xcd, 0xef, 0x10, 0x20,
		0x30, 0x40, 0x50, 0x60, 0x70, 0x80, 0x90, 0xa0, 0xb0, 0xc0,
	}
	hexHash := hex.EncodeToString(rawHashBytes)
	base32Hash := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(rawHashBytes)

	if got := ExtractInfoHash("magnet:?xt=urn:btih:" + base32Hash); got != hexHash {
		t.Fatalf("ExtractInfoHash(base32) = %q want canonical hex %q", got, hexHash)
	}

	var qbUploads atomic.Int32
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-p2-4", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
			return
		}
		if r.URL.Path == "/api/v2/torrents/add" {
			qbUploads.Add(1)
			_, _ = w.Write([]byte("Ok."))
			return
		}
		http.NotFound(w, r)
	}))
	defer qbServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "115-qB", ClientType: "qbittorrent", BaseURL: qbServer.URL,
				Username: "admin", Password: "pw", Enabled: true, IsDefault: true,
			}},
		}),
		WithQBHTTPClient(qbServer.Client()),
	)

	dryFalse := false
	// Push 1: base32 magnet hash.
	res1, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:    1,
		Title:     "Movie.Base32.2024.2160p.mkv",
		MagnetURL: "magnet:?xt=urn:btih:" + base32Hash,
		GUID:      "guid-base32",
		DryRun:    &dryFalse,
	})
	if err != nil || res1.Status != StatusPushed || res1.InfoHash != hexHash {
		t.Fatalf("first push failed or non-canonical hash: res=%+v err=%v", res1, err)
	}

	// Push 2: same torrent represented as 40-char hex hash with a different GUID MUST dedupe.
	res2, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:    1,
		Title:     "Movie.Hex.2024.2160p.mkv",
		MagnetURL: "magnet:?xt=urn:btih:" + hexHash,
		GUID:      "guid-hex-other",
		DryRun:    &dryFalse,
	})
	if err != nil {
		t.Fatalf("second push err: %v", err)
	}
	if res2.Status != StatusSkippedDuplicate || qbUploads.Load() != 1 {
		t.Fatalf("expected base32 vs hex duplicate to be skipped, got res2=%+v uploads=%d", res2, qbUploads.Load())
	}
}

func TestP2_5_RejectAllDisabledQBittorrentClientsWithoutHTTPRequest(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	var httpCalls atomic.Int32
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls.Add(1)
		_, _ = w.Write([]byte("Ok."))
	}))
	defer qbServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{
				{ID: 1, Name: "Disabled-qB-1", ClientType: "qbittorrent", BaseURL: qbServer.URL, Enabled: false, IsDefault: true},
				{ID: 2, Name: "Disabled-qB-2", ClientType: "qbittorrent", BaseURL: qbServer.URL, Enabled: false, IsDefault: false},
			},
		}),
		WithQBHTTPClient(qbServer.Client()),
	)

	dryFalse := false
	res, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:    1,
		Title:     "ShouldNotPush.2024.mkv",
		MagnetURL: "magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd",
		GUID:      "guid-disabled-qb",
		DryRun:    &dryFalse,
	})
	if err != nil {
		t.Fatalf("unexpected hard error: %v", err)
	}
	if res.Status != StatusFailed || !strings.Contains(res.Message, "禁用") {
		t.Fatalf("expected failed push citing disabled clients, got %+v", res)
	}

	// Explicit ClientID pointing at a disabled client MUST also be rejected.
	explicitID := int64(1)
	res2, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:    1,
		ClientID:  &explicitID,
		Title:     "ShouldNotPushExplicit.2024.mkv",
		MagnetURL: "magnet:?xt=urn:btih:eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
		GUID:      "guid-disabled-qb-explicit",
		DryRun:    &dryFalse,
	})
	if err != nil {
		t.Fatalf("unexpected hard error explicit: %v", err)
	}
	if res2.Status != StatusFailed || !strings.Contains(res2.Message, "禁用") {
		t.Fatalf("expected failed push for disabled explicit client, got %+v", res2)
	}
	if httpCalls.Load() != 0 {
		t.Fatalf("disabled qBittorrent client MUST receive 0 HTTP calls, got %d", httpCalls.Load())
	}
}

func TestP2_6_IndependentMoviePilotFallbackAndTemporaryURLSecurity(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	const cfgToken = "CONFIGURED_MP_SECRET_TOKEN_111"
	const tempToken = "TEMP_OVERRIDE_MP_TOKEN_222"

	// Configured MP server (used when only temp token is supplied).
	var cfgServerGotToken string
	cfgMPServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfgServerGotToken = r.Header.Get("X-API-KEY")
		if r.URL.Path == "/api/v1/site/" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "name": "CfgSite", "domain": "cfgsite.example", "url": "https://cfgsite.example", "is_active": true},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer cfgMPServer.Close()

	// Temporary MP server (used when only temp base_url is supplied, reusing configured token).
	var tempServerGotToken string
	tempMPServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tempServerGotToken = r.Header.Get("X-API-KEY")
		if r.URL.Path == "/api/v1/site/" {
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 2, "name": "TempSite", "domain": "tempsite.example", "url": "https://tempsite.example", "is_active": true},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer tempMPServer.Close()

	// Redirecting server to prove temporary MP requests NEVER follow 302 and leak X-API-KEY.
	var leakTargetHits atomic.Int32
	leakTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakTargetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer leakTarget.Close()

	redirServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, leakTarget.URL+"/steal", http.StatusFound)
	}))
	defer redirServer.Close()

	configuredMP, err := moviepilot.NewClientWithOptions(moviepilot.Options{
		BaseURL:    cfgMPServer.URL,
		Token:      cfgToken,
		HTTPClient: cfgMPServer.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithMoviePilotClient(configuredMP),
		WithMoviePilotHTTPClient(tempMPServer.Client()),
	)

	// 1. Only temporary base_url provided -> reuses configured token.
	res1, err := svc.ImportMPSites(ctx, MPImportSitesRequest{
		Mode:    "api",
		BaseURL: tempMPServer.URL,
	})
	if err != nil {
		t.Fatalf("temp BaseURL + configured token failed: %v", err)
	}
	if res1.Added != 1 || tempServerGotToken != cfgToken {
		t.Fatalf("expected temp server to receive configured token, got added=%d token=%q", res1.Added, tempServerGotToken)
	}

	// 2. Only temporary token provided -> reuses configured base_url.
	res2, err := svc.ImportMPSites(ctx, MPImportSitesRequest{
		Mode:  "api",
		Token: tempToken,
	})
	if err != nil {
		t.Fatalf("configured BaseURL + temp token failed: %v", err)
	}
	if res2.Added != 1 || cfgServerGotToken != tempToken {
		t.Fatalf("expected configured server to receive temp token, got added=%d token=%q", res2.Added, cfgServerGotToken)
	}

	// 3. Invalid / SSRF / metadata temporary URLs MUST be rejected.
	badURLs := []string{
		"file:///etc/passwd",
		"http://user:pass@moviepilot:3000",
		"http://moviepilot:3000?foo=bar",
		"http://moviepilot:3000#frag",
		"http://169.254.169.254/latest/meta-data",
		"http://[fe80::1]:3000",
		"http://[fd00:ec2::254]:3000",
		"http://metadata.google.internal",
	}
	for _, bad := range badURLs {
		if _, err := svc.ImportMPSites(ctx, MPImportSitesRequest{
			Mode:    "api",
			BaseURL: bad,
			Token:   tempToken,
		}); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for unsafe temporary URL %q, got %v", bad, err)
		}
	}

	// 4. 302 redirect MUST NOT be followed so X-API-KEY is never leaked.
	if _, err := svc.ImportMPSites(ctx, MPImportSitesRequest{
		Mode:    "api",
		BaseURL: redirServer.URL,
		Token:   tempToken,
	}); err == nil {
		t.Fatal("expected error on 302 redirect from temporary MP server")
	}
	if leakTargetHits.Load() != 0 {
		t.Fatalf("redirect target MUST receive 0 hits (X-API-KEY leak prevention), got %d", leakTargetHits.Load())
	}
}

type fakeEpisodeLibraryChecker struct {
	episodes map[string]string // "tmdbID:season:episode" -> title
}

func (f *fakeEpisodeLibraryChecker) IsEpisodeInLibrary(_ context.Context, tmdbID int64, season, episode int) (bool, string, error) {
	if title, ok := f.episodes[fmt.Sprintf("%d:%d:%d", tmdbID, season, episode)]; ok {
		return true, title, nil
	}
	return false, "", nil
}

func TestP1_2_SameSiteCredentialsRedirectScrubbingAndSchemeValidation(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	torrentBytes := sampleBencodeTorrent("CrossSite.2024.2160p.mkv")
	var externalGotCookie, externalGotAPIKey, externalGotAuth string
	externalServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalGotCookie = r.Header.Get("Cookie")
		externalGotAPIKey = r.Header.Get("x-api-key")
		externalGotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(torrentBytes)
	}))
	defer externalServer.Close()

	var sameSiteGotCookie, sameSiteGotAPIKey string
	siteServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same.torrent":
			sameSiteGotCookie = r.Header.Get("Cookie")
			sameSiteGotAPIKey = r.Header.Get("x-api-key")
			w.Header().Set("Content-Type", "application/x-bittorrent")
			_, _ = w.Write(torrentBytes)
		case "/redirect-cross":
			http.Redirect(w, r, externalServer.URL+"/file.torrent", http.StatusFound)
		case "/redirect-bad-scheme":
			w.Header().Set("Location", "file:///etc/passwd")
			w.WriteHeader(http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer siteServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithHTTPClient(siteServer.Client()),
	)
	site := PTSite{
		ID:          1,
		Name:        "SiteA",
		Domain:      NormalizeDomain(siteServer.URL),
		SiteURL:     siteServer.URL,
		AdapterType: AdapterMTeamV2,
		Cookie:      "uid=1; pass=SITE_A_COOKIE_SECRET",
		APIKey:      "SITE_A_API_KEY_SECRET",
	}

	// 1. Same-site download attaches Cookie and x-api-key.
	if _, _, err := svc.FetchTorrentFile(ctx, site, siteServer.URL+"/same.torrent"); err != nil {
		t.Fatalf("same-site FetchTorrentFile: %v", err)
	}
	if sameSiteGotCookie != site.Cookie || sameSiteGotAPIKey != site.APIKey {
		t.Fatalf("expected same-site credentials attached, got cookie=%q apikey=%q", sameSiteGotCookie, sameSiteGotAPIKey)
	}

	// 2. Direct cross-site download MUST NOT attach Cookie or x-api-key.
	externalGotCookie, externalGotAPIKey, externalGotAuth = "", "", ""
	if _, _, err := svc.FetchTorrentFile(ctx, site, externalServer.URL+"/direct.torrent"); err != nil {
		t.Fatalf("direct cross-site FetchTorrentFile: %v", err)
	}
	if externalGotCookie != "" || externalGotAPIKey != "" || externalGotAuth != "" {
		t.Fatalf("direct cross-site request leaked credentials: cookie=%q apikey=%q auth=%q", externalGotCookie, externalGotAPIKey, externalGotAuth)
	}

	// 3. Cross-site 302 redirect MUST strip Cookie, Authorization, and x-api-key.
	externalGotCookie, externalGotAPIKey, externalGotAuth = "", "", ""
	if _, _, err := svc.FetchTorrentFile(ctx, site, siteServer.URL+"/redirect-cross"); err != nil {
		t.Fatalf("cross-site redirect FetchTorrentFile: %v", err)
	}
	if externalGotCookie != "" || externalGotAPIKey != "" || externalGotAuth != "" {
		t.Fatalf("cross-site redirect leaked credentials: cookie=%q apikey=%q auth=%q", externalGotCookie, externalGotAPIKey, externalGotAuth)
	}

	// 4. Non-http/https direct URLs and redirects MUST be rejected.
	if _, _, err := svc.FetchTorrentFile(ctx, site, "file:///etc/passwd"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for file:// download URL, got %v", err)
	}
	badRSSSite := site
	badRSSSite.RSSURL = "ftp://example.org/rss.xml"
	if _, err := svc.FetchSiteRSS(ctx, badRSSSite); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for ftp:// RSS URL, got %v", err)
	}
	if _, _, err := svc.FetchTorrentFile(ctx, site, siteServer.URL+"/redirect-bad-scheme"); err == nil {
		t.Fatal("expected error when redirecting to file:// scheme")
	}

	// 5. Subdomain matching for DNS domains: kp.m-team.cc belongs to m-team.cc, evil-m-team.cc does NOT.
	dnsSite := PTSite{Domain: "m-team.cc", SiteURL: "https://kp.m-team.cc"}
	uSub, _ := url.Parse("https://api.m-team.cc/api/torrent/search")
	uEvil, _ := url.Parse("https://evil-m-team.cc/steal")
	if !urlBelongsToSite(uSub, dnsSite) {
		t.Fatal("expected subdomain api.m-team.cc to belong to m-team.cc")
	}
	if urlBelongsToSite(uEvil, dnsSite) {
		t.Fatal("evil-m-team.cc MUST NOT match m-team.cc")
	}
}

func TestP1_3_PreserveDomainAndCiphertextOnPartialUpdateAndDecryptFailure(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	key1 := []byte("ptsub-original-key-0123456789abcdef")
	svc1 := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, key1))

	created, err := svc1.CreateSite(ctx, PTSiteUpsertRequest{
		Name:        "M-Team",
		Domain:      "m-team.cc",
		SiteURL:     "https://kp.m-team.cc",
		AdapterType: AdapterMTeamV2,
		RSSURL:      "https://rss.m-team.cc/feed?passkey=ORIG_PK_123456",
		Cookie:      "uid=1; pass=ORIG_COOKIE_123",
		APIKey:      "ORIG_API_KEY_999",
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	if created.Domain != "m-team.cc" {
		t.Fatalf("expected domain=m-team.cc, got %q", created.Domain)
	}

	// 1. Partial update {enabled: false} MUST preserve domain="m-team.cc" (not overwrite to "kp.m-team.cc").
	disabled := false
	updated, err := svc1.UpdateSite(ctx, created.ID, PTSiteUpsertRequest{Enabled: &disabled})
	if err != nil {
		t.Fatalf("UpdateSite partial enabled=false: %v", err)
	}
	if updated.Domain != "m-team.cc" || updated.Enabled {
		t.Fatalf("expected preserved domain=m-team.cc and enabled=false, got domain=%q enabled=%v", updated.Domain, updated.Enabled)
	}

	// Capture original raw encrypted columns from SQLite.
	var origRSSEnc, origCookieEnc, origAPIKeyEnc string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx,
		`SELECT rss_url_enc, cookie_enc, api_key_enc FROM pt_sites WHERE id = ?`, created.ID,
	).Scan(&origRSSEnc, &origCookieEnc, &origAPIKeyEnc); err != nil {
		t.Fatalf("read original ciphertext: %v", err)
	}

	// 2. Open service with a DIFFERENT key (simulating decrypt failure):
	//    - ToView() MUST still report has_*=true with masked placeholder.
	//    - Partial update MUST preserve raw *_enc ciphertext verbatim in SQLite!
	key2 := []byte("ptsub-rotated-wrong-key-9876543210")
	svcWrongKey := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, key2))

	views, err := svcWrongKey.ListSiteViews(ctx)
	if err != nil || len(views) != 1 {
		t.Fatalf("ListSiteViews under wrong key: len=%d err=%v", len(views), err)
	}
	if !views[0].HasRSSURL || !views[0].HasCookie || !views[0].HasAPIKey {
		t.Fatalf("expected has_*=true even on decrypt failure, got %+v", views[0])
	}
	if views[0].RSSURLMasked != "****" || views[0].CookieMasked != "****" || views[0].APIKeyMasked != "****" {
		t.Fatalf("expected masked placeholders on decrypt failure, got %+v", views[0])
	}

	enabledTrue := true
	if _, err := svcWrongKey.UpdateSite(ctx, created.ID, PTSiteUpsertRequest{Name: "M-Team Renamed", Enabled: &enabledTrue}); err != nil {
		t.Fatalf("UpdateSite under decrypt failure: %v", err)
	}
	var afterRSSEnc, afterCookieEnc, afterAPIKeyEnc string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx,
		`SELECT rss_url_enc, cookie_enc, api_key_enc FROM pt_sites WHERE id = ?`, created.ID,
	).Scan(&afterRSSEnc, &afterCookieEnc, &afterAPIKeyEnc); err != nil {
		t.Fatalf("read after ciphertext: %v", err)
	}
	if afterRSSEnc != origRSSEnc || afterCookieEnc != origCookieEnc || afterAPIKeyEnc != origAPIKeyEnc {
		t.Fatalf("decrypt-failure partial update clobbered stored ciphertext!")
	}
}

func TestP1_4_TVOngoingEpisodesNotBlockedBySeasonLibraryCheck(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	// Ongoing TV subscription with S01E01 already downloaded, 30 total episodes.
	startEp := subscription.FlexInt(1)
	totalEp := subscription.FlexInt(30)
	_, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title:              "三体",
		OriginalTitle:      "Three-Body",
		MediaType:          "tv",
		TMDBID:             136283,
		Year:               2023,
		Season:             1,
		StartEpisode:       &startEp,
		TotalEpisodes:      &totalEp,
		DownloadedEpisodes: []int{1},
	})
	if err != nil {
		t.Fatalf("CreateContent tv: %v", err)
	}

	ptServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		xmlBody := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Three-Body.2023.S01E01.1080p.WEB-DL.HEVC.中字.mkv</title>
    <guid>guid-tb-s01e01</guid>
    <link>magnet:?xt=urn:btih:1010101010101010101010101010101010101010</link>
  </item>
  <item>
    <title>Three-Body.2023.S01E02.1080p.WEB-DL.HEVC.中字.mkv</title>
    <guid>guid-tb-s01e02</guid>
    <link>magnet:?xt=urn:btih:2020202020202020202020202020202020202020</link>
  </item>
  <item>
    <title>Three-Body.2023.S01E03.1080p.WEB-DL.HEVC.中字.mkv</title>
    <guid>guid-tb-s01e03</guid>
    <link>magnet:?xt=urn:btih:3030303030303030303030303030303030303030</link>
  </item>
</channel></rss>`
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(xmlBody))
	}))
	defer ptServer.Close()

	var pushedMagnets []string
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-p1-4", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
			return
		}
		if r.URL.Path == "/api/v2/torrents/add" {
			_ = r.ParseForm()
			pushedMagnets = append(pushedMagnets, r.FormValue("urls"))
			_, _ = w.Write([]byte("Ok."))
			return
		}
		http.NotFound(w, r)
	}))
	defer qbServer.Close()

	// Season-level libraryChecker says TMDB 136283 Season 1 IS in library (because S01E01 landed),
	// while EpisodeLibraryChecker reports only S01E03 is in library.
	// Expected: S01E01 skipped (in DownloadedEpisodes), S01E03 skipped (in EpisodeLibraryChecker),
	// S01E02 MUST NOT be blocked by season-level IsInLibrary and MUST be pushed!
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithLibraryChecker(&fakeLibraryChecker{inLib: map[int64]string{136283: "三体 S01"}}),
		WithEpisodeLibraryChecker(&fakeEpisodeLibraryChecker{episodes: map[string]string{"136283:1:3": "三体 S01E03"}}),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "115-qB", ClientType: "qbittorrent", BaseURL: qbServer.URL,
				Username: "admin", Password: "pw", Enabled: true, IsDefault: true,
			}},
		}),
		WithHTTPClient(ptServer.Client()),
		WithQBHTTPClient(qbServer.Client()),
	)
	if _, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "TVRSS", SiteURL: ptServer.URL, AdapterType: AdapterRSSGeneric, RSSURL: ptServer.URL + "/rss.xml",
	}); err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	dryFalse := false
	res, err := svc.RunRSS(ctx, RSSRunRequest{DryRun: &dryFalse})
	if err != nil {
		t.Fatalf("RunRSS: %v", err)
	}
	if res.SkippedLibrary != 2 || res.PushedCount != 1 {
		t.Fatalf("expected skipped_in_library=2 (E01+E03) and pushed=1 (E02), got %+v", res)
	}
	if len(pushedMagnets) != 1 || !strings.Contains(pushedMagnets[0], "2020202020202020202020202020202020202020") {
		t.Fatalf("expected only S01E02 pushed, got %v", pushedMagnets)
	}
}

func TestP1_5_MovieAndSeasonPackCrossSiteDedupeAndFailedPushRedaction(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	movieSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title: "沙丘2", OriginalTitle: "Dune: Part Two", MediaType: "movie", TMDBID: 693134, Year: 2024,
	})
	if err != nil {
		t.Fatalf("CreateContent movie: %v", err)
	}
	tvSub, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title: "三体", OriginalTitle: "Three-Body", MediaType: "tv", TMDBID: 136283, Year: 2023, Season: 1,
	})
	if err != nil {
		t.Fatalf("CreateContent tv: %v", err)
	}

	var qbUploads atomic.Int32
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-p1-5", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
			return
		}
		if r.URL.Path == "/api/v2/torrents/add" {
			qbUploads.Add(1)
			_, _ = w.Write([]byte("Ok."))
			return
		}
		http.NotFound(w, r)
	}))
	defer qbServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "115-qB", ClientType: "qbittorrent", BaseURL: qbServer.URL,
				Username: "admin", Password: "QB_SECRET_PASSWORD_999", Enabled: true, IsDefault: true,
			}},
		}),
		WithQBHTTPClient(qbServer.Client()),
	)

	dryFalse := false
	// 1. Movie cross-site dedupe: Site 1 pushes movieSub (S0E0), Site 2 pushes different hash/guid for same movieSub -> skipped_duplicate!
	mID := movieSub.ID
	r1, err := svc.PushCandidate(ctx, PushRequest{
		SiteID: 1, SubscriptionID: &mID, Title: "Dune.Part.Two.2024.2160p.Site1.mkv",
		MagnetURL: "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", GUID: "site1-dune", DryRun: &dryFalse,
	})
	if err != nil || r1.Status != StatusPushed {
		t.Fatalf("site1 movie push failed: %+v err=%v", r1, err)
	}
	r2, err := svc.PushCandidate(ctx, PushRequest{
		SiteID: 2, SubscriptionID: &mID, Title: "Dune.Part.Two.2024.2160p.Site2.mkv",
		MagnetURL: "magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", GUID: "site2-dune", DryRun: &dryFalse,
	})
	if err != nil || r2.Status != StatusSkippedDuplicate {
		t.Fatalf("site2 movie cross-site push MUST be skipped_duplicate, got %+v err=%v", r2, err)
	}

	// 2. Full-season pack cross-site dedupe: Site 1 pushes tvSub (S1E0), Site 2 pushes different S1E0 pack -> skipped_duplicate!
	tID := tvSub.ID
	p1, err := svc.PushCandidate(ctx, PushRequest{
		SiteID: 1, SubscriptionID: &tID, Title: "Three-Body.2023.S01.Complete.2160p",
		MagnetURL: "magnet:?xt=urn:btih:cccccccccccccccccccccccccccccccccccccccc", GUID: "site1-pack", Season: 1, Episode: 0, DryRun: &dryFalse,
	})
	if err != nil || p1.Status != StatusPushed {
		t.Fatalf("site1 season pack push failed: %+v err=%v", p1, err)
	}
	p2, err := svc.PushCandidate(ctx, PushRequest{
		SiteID: 2, SubscriptionID: &tID, Title: "Three-Body.2023.S01.Complete.1080p",
		MagnetURL: "magnet:?xt=urn:btih:dddddddddddddddddddddddddddddddddddddddd", GUID: "site2-pack", Season: 1, Episode: 0, DryRun: &dryFalse,
	})
	if err != nil || p2.Status != StatusSkippedDuplicate {
		t.Fatalf("site2 season pack cross-site push MUST be skipped_duplicate, got %+v err=%v", p2, err)
	}
	if qbUploads.Load() != 2 {
		t.Fatalf("expected exactly 2 qB uploads total, got %d", qbUploads.Load())
	}

	// 3. recordFailedPush MUST redact site passkey/cookie/api_key and download URL secrets.
	siteWithSecrets := &PTSite{
		ID: 9, Name: "SecretPT",
		RSSURL: "https://secret.pt/rss?passkey=FAIL_RSS_PASSKEY_111",
		Cookie: "pass=FAIL_COOKIE_SECRET_222",
		APIKey: "FAIL_APIKEY_SECRET_333",
	}
	failRes, err := svc.recordFailedPush(
		ctx, siteWithSecrets,
		PushRequest{Title: "FailItem", DownloadURL: "https://secret.pt/dl.php?passkey=FAIL_DL_PASSKEY_444"},
		&siteWithSecrets.ID, siteWithSecrets.Name, "guid-fail", "", "/media/待上传/", "115", nil, "", "QB_PASS_555",
		errors.New("upstream error with FAIL_RSS_PASSKEY_111 FAIL_COOKIE_SECRET_222 FAIL_APIKEY_SECRET_333 FAIL_DL_PASSKEY_444 QB_PASS_555"),
	)
	if err != nil {
		t.Fatalf("recordFailedPush: %v", err)
	}
	for _, secret := range []string{"FAIL_RSS_PASSKEY_111", "FAIL_COOKIE_SECRET_222", "FAIL_APIKEY_SECRET_333", "FAIL_DL_PASSKEY_444", "QB_PASS_555"} {
		if strings.Contains(failRes.Message, secret) || strings.Contains(failRes.History.Message, secret) {
			t.Fatalf("recordFailedPush leaked secret %q in message: %q", secret, failRes.Message)
		}
	}
}

func TestP1_6_RSSDateNoFalsePositiveAndUTF8Truncation(t *testing.T) {
	site := PTSite{ID: 1, Name: "MovieRSS", Domain: "movie.example", AdapterType: AdapterRSSGeneric}
	longCN := strings.Repeat("中文简介测试内容", 70) // 560 runes (> 400)
	rssXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.mkv</title>
    <guid>guid-movie-date</guid>
    <description>上映日期 03-08 与 12-28 特别版 [01-02] %s</description>
    <enclosure url="https://movie.example/dl/1.torrent" length="64000000000" type="application/x-bittorrent" />
  </item>
  <item>
    <title>Anime.Show [01-12] 1080p.HEVC</title>
    <guid>guid-anime-range</guid>
    <description>完结合集</description>
    <enclosure url="https://movie.example/dl/2.torrent" length="12000000000" type="application/x-bittorrent" />
  </item>
</channel></rss>`, longCN)

	items, err := ParseFeedXML([]byte(rssXML), site)
	if err != nil {
		t.Fatalf("ParseFeedXML: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(items))
	}
	// Movie with dates " 03-08 " / " 12-28 " and bracketed text in description MUST NOT be parsed as TV episode!
	if items[0].Season != 0 || items[0].Episode != 0 || items[0].EpisodeEnd != 0 {
		t.Fatalf("movie description dates falsely parsed as episode: S%dE%d-%d", items[0].Season, items[0].Episode, items[0].EpisodeEnd)
	}
	if !utf8.ValidString(items[0].Subtitle) || len([]rune(items[0].Subtitle)) > 400 {
		t.Fatalf("cleanDescription corrupted UTF-8 or exceeded 400 runes: valid=%v runes=%d", utf8.ValidString(items[0].Subtitle), len([]rune(items[0].Subtitle)))
	}
	// Explicit bracketed range in title still parses properly.
	if items[1].Season != 1 || items[1].Episode != 1 || items[1].EpisodeEnd != 12 {
		t.Fatalf("expected title [01-12] -> S1E1-12, got S%dE%d-%d", items[1].Season, items[1].Episode, items[1].EpisodeEnd)
	}
}

func TestP1_6_PureASCIIWordBoundaryMatching(t *testing.T) {
	cases := []struct {
		needle   string
		haystack string
		want     bool
	}{
		{"Heat", "Cheaters.2024.1080p.WEB-DL.mkv", false},
		{"Flow", "Overflow.2024.1080p.WEB-DL.mkv", false},
		{"Dark", "Afterdark.2024.2160p.REMUX.mkv", false},
		{"Heat", "Heat.1995.2160p.UHD.BluRay.REMUX.mkv", true},
		{"Flow", "Flow (2024) 2160p.WEB-DL.mkv", true},
		{"Dark", "Dark.S01E01.2160p.NF.WEB-DL.mkv", true},
		{"Three-Body", "Three.Body.2023.S01E02.1080p.mkv", true},
		{"Three-Body", "Three Body 2023 S01E02 1080p.mkv", true},
		{"Three-Body", "ThreeBody.2023.S01E02.1080p.mkv", true},
		{"ThreeBody", "Three-Body.2023.S01E02.1080p.mkv", true},
		{"Dune: Part Two", "Dune.Part.Two.2024.2160p.REMUX.mkv", true},
		{"沙丘2", "沙丘2.2024.2160p.UHD.BluRay.mkv", true},
	}
	for _, tc := range cases {
		if got := matchTitleInText(tc.needle, tc.haystack); got != tc.want {
			t.Errorf("matchTitleInText(%q, %q) = %v want %v", tc.needle, tc.haystack, got, tc.want)
		}
	}
}

func TestP1_6_AntiBotMachinePayloadsAndBencodeSafety(t *testing.T) {
	// 1. Valid 2xx JSON/XML/bencode payloads mentioning "not logged in" or "请先登录" MUST NOT false-positive.
	jsonHeaders := http.Header{"Content-Type": []string{"application/json"}}
	if err := detectAntiBotOrLogin(http.StatusOK, jsonHeaders, `{"code":"0","data":{"title":"Just a moment... 请先登录 not logged in"}}`, ""); err != nil {
		t.Fatalf("valid 2xx JSON falsely flagged by detectAntiBotOrLogin: %v", err)
	}
	xmlHeaders := http.Header{"Content-Type": []string{"application/rss+xml"}}
	if err := detectAntiBotOrLogin(http.StatusOK, xmlHeaders, `<?xml version="1.0"?><rss><channel><item><title>Just a moment... not logged in</title></item></channel></rss>`, ""); err != nil {
		t.Fatalf("valid 2xx XML falsely flagged by detectAntiBotOrLogin: %v", err)
	}
	bencodeHeaders := http.Header{"Content-Type": []string{"application/x-bittorrent"}}
	if err := detectAntiBotOrLogin(http.StatusOK, bencodeHeaders, string(sampleBencodeTorrent("Just a moment... 请先登录")), ""); err != nil {
		t.Fatalf("valid 2xx bencode falsely flagged by detectAntiBotOrLogin: %v", err)
	}

	// 2. Integer-overflow bencode string length MUST NOT panic.
	if _, _, ok := readBencodeString([]byte("9223372036854775807:abc"), 0); ok {
		t.Fatal("expected readBencodeString to reject overflowing length")
	}
	if h := ExtractTorrentInfoHash([]byte("d4:info9223372036854775807:abce")); h != "" {
		t.Fatalf("expected empty info_hash for malformed overflowing bencode, got %q", h)
	}

	// 3. Deeply nested bencode (> 64 levels) MUST be rejected safely without stack overflow.
	deep := strings.Repeat("l", 80) + "i1e" + strings.Repeat("e", 80)
	if _, ok := skipBencodeValue([]byte(deep), 0); ok {
		t.Fatal("expected skipBencodeValue to reject nesting depth > 64")
	}
}

func TestP1_6_QBittorrentHTMLRejectionAndUTF8Filename(t *testing.T) {
	ctx := context.Background()

	// 1. sanitizeTorrentFilename preserves valid Chinese UTF-8 and .torrent suffix.
	longTitle := strings.Repeat("沙丘第二部杜比视界蓝光原盘", 15) + ".torrent"
	safe := sanitizeTorrentFilename(longTitle)
	if !utf8.ValidString(safe) || !strings.HasSuffix(safe, ".torrent") {
		t.Fatalf("invalid sanitized filename: valid=%v name=%q", utf8.ValidString(safe), safe)
	}
	if len([]rune(safe)) > 120 {
		t.Fatalf("sanitized filename exceeded 120 runes: %d", len([]rune(safe)))
	}

	// 2. Reverse-proxy HTTP 200 text/html MUST be rejected on login, magnet, and torrent upload.
	var loginHTML bool
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			if loginHTML {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Reverse Proxy Login</body></html>"))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-ok", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
			return
		}
		if r.URL.Path == "/api/v2/torrents/add" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("<html><body>Nginx 200 Login Page</body></html>"))
			return
		}
		http.NotFound(w, r)
	}))
	defer qbServer.Close()

	pusher := NewQBPusher(qbServer.Client())
	client := DownloadClientInfo{
		ID: 1, Name: "ProxyQB", ClientType: "qbittorrent", BaseURL: qbServer.URL,
		Username: "admin", Password: "pw", Enabled: true,
	}

	loginHTML = true
	if err := pusher.AddMagnet(ctx, client, "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/media/待上传/", "115"); err == nil || !strings.Contains(err.Error(), "HTML") {
		t.Fatalf("expected HTML rejection on login, got %v", err)
	}

	loginHTML = false
	if err := pusher.AddMagnet(ctx, client, "magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "/media/待上传/", "115"); err == nil || !strings.Contains(err.Error(), "HTML") {
		t.Fatalf("expected HTML rejection on AddMagnet, got %v", err)
	}
	if err := pusher.AddTorrentFile(ctx, client, "test.torrent", sampleBencodeTorrent("test"), "/media/待上传/", "115"); err == nil || !strings.Contains(err.Error(), "HTML") {
		t.Fatalf("expected HTML rejection on AddTorrentFile, got %v", err)
	}
}

func TestP1_6_ConfigPartialPatchAndAuthError502(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")))
	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1. PUT /pt/config with partial body {"rss_enabled": true} MUST preserve dry_run_default=false and skip_in_library=true!
	req := httptest.NewRequest(http.MethodPut, "/api/subscription-center/pt/config", strings.NewReader(`{"rss_enabled": true}`))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /pt/config = %d: %s", rec.Code, rec.Body.String())
	}
	cfg, err := svc.GetConfigView(ctx)
	if err != nil {
		t.Fatalf("GetConfigView: %v", err)
	}
	if !cfg.RSSEnabled || cfg.DryRunDefault || !cfg.SkipInLibrary || cfg.DefaultSavePath != "/media/待上传/" || cfg.DefaultCategory != "115" {
		t.Fatalf("partial PUT /pt/config reset omitted defaults: %+v", cfg.EngineConfig)
	}

	// 2. ErrSiteAuthRequired MUST map to HTTP 502 Bad Gateway (never 401 Unauthorized).
	errRec := httptest.NewRecorder()
	writePTError(errRec, fmt.Errorf("%w: cookie expired", ErrSiteAuthRequired))
	if errRec.Code != http.StatusBadGateway {
		t.Fatalf("ErrSiteAuthRequired mapped to HTTP %d, want 502 Bad Gateway", errRec.Code)
	}
}

func TestCodexP1_ConfiguredMPClientDisablesRedirects(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	var leakHits atomic.Int32
	leakTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leakHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer leakTarget.Close()

	cfgRedirServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, leakTarget.URL+"/steal", http.StatusFound)
	}))
	defer cfgRedirServer.Close()

	cfgMP, err := moviepilot.NewClientWithOptions(moviepilot.Options{
		BaseURL:    cfgRedirServer.URL,
		Token:      "CFG_SECRET_TOKEN_NO_LEAK",
		HTTPClient: cfgRedirServer.Client(),
	})
	if err != nil {
		t.Fatalf("NewClientWithOptions: %v", err)
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithMoviePilotClient(cfgMP),
	)

	// No temporary base_url or token passed: MUST still disable redirects when reusing configured client!
	if _, err := svc.ImportMPSites(ctx, MPImportSitesRequest{Mode: "api"}); err == nil {
		t.Fatal("expected error when configured MoviePilot server returns 302 redirect")
	}
	if leakHits.Load() != 0 {
		t.Fatalf("configured MP client leaked X-API-KEY via redirect (%d hits)", leakHits.Load())
	}
}

func TestCodexP2_DuplicateLookupErrorFailsClosed(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	var qbCalls atomic.Int32
	qbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		qbCalls.Add(1)
		_, _ = w.Write([]byte("Ok."))
	}))
	defer qbServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{{
				ID: 1, Name: "115-qB", ClientType: "qbittorrent", BaseURL: qbServer.URL, Enabled: true, IsDefault: true,
			}},
		}),
		WithQBHTTPClient(qbServer.Client()),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Simulate DB failure on pt_dispatch_history lookup by dropping the table after EnsureSchema.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `DROP TABLE pt_dispatch_history`); err != nil {
		t.Fatalf("drop pt_dispatch_history: %v", err)
	}

	dryFalse := false
	if _, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:    1,
		Title:     "FailClosed.2024.mkv",
		MagnetURL: "magnet:?xt=urn:btih:ffffffffffffffffffffffffffffffffffffffff",
		GUID:      "guid-fail-closed",
		DryRun:    &dryFalse,
	}); err == nil {
		t.Fatal("expected PushCandidate to fail closed when IsDuplicatePush returns a DB error")
	}
	if qbCalls.Load() != 0 {
		t.Fatalf("PushCandidate MUST NOT contact qBittorrent when duplicate check errors, got %d calls", qbCalls.Load())
	}
}

func TestCodexP2_ExplicitEmptySiteIDsSearchesZeroSites(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	var siteHits atomic.Int32
	ptServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		siteHits.Add(1)
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><rss version="2.0"><channel><item><title>Dune.2024.2160p.mkv</title><guid>g1</guid></item></channel></rss>`))
	}))
	defer ptServer.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithHTTPClient(ptServer.Client()),
	)
	if _, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "SearchSite", SiteURL: ptServer.URL, AdapterType: AdapterRSSGeneric, RSSURL: ptServer.URL + "/rss.xml",
	}); err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	// 1. Explicit empty site_ids: [] MUST search 0 sites.
	r := chi.NewRouter()
	svc.MountRoutes(r)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/subscription-center/pt/search", strings.NewReader(`{"keyword":"Dune","site_ids":[]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /pt/search explicit empty = %d: %s", rec.Code, rec.Body.String())
	}
	if siteHits.Load() != 0 {
		t.Fatalf("explicit site_ids:[] MUST search 0 sites, got %d hits", siteHits.Load())
	}

	// 2. Omitted site_ids MUST search all enabled searchable sites.
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, httptest.NewRequest(http.MethodPost, "/api/subscription-center/pt/search", strings.NewReader(`{"keyword":"Dune"}`)))
	if rec2.Code != http.StatusOK {
		t.Fatalf("POST /pt/search omitted site_ids = %d: %s", rec2.Code, rec2.Body.String())
	}
	if siteHits.Load() != 1 {
		t.Fatalf("omitted site_ids expected 1 hit, got %d", siteHits.Load())
	}
}

func TestDefaultRealExecutionAndAutoSelectDefaultQB(t *testing.T) {
	ctx := context.Background()
	mgr, subSvc := openTestDB(t)

	if _, err := subSvc.CreateContent(ctx, subscription.ContentUpsertRequest{
		Title: "沙丘2", OriginalTitle: "Dune: Part Two", MediaType: "movie", TMDBID: 693134, Year: 2024,
	}); err != nil {
		t.Fatalf("CreateContent: %v", err)
	}

	ptServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel>
  <item>
    <title>Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.mkv</title>
    <guid>guid-real-default-rss</guid>
    <link>magnet:?xt=urn:btih:1234567890abcdef1234567890abcdef12345678</link>
  </item>
</channel></rss>`))
	}))
	defer ptServer.Close()

	var defaultQBAdds atomic.Int32
	var secondaryQBAdds atomic.Int32
	defaultQB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-def", Path: "/"})
			_, _ = w.Write([]byte("Ok."))
			return
		}
		if r.URL.Path == "/api/v2/torrents/add" {
			defaultQBAdds.Add(1)
			_, _ = w.Write([]byte("Ok."))
			return
		}
		http.NotFound(w, r)
	}))
	defer defaultQB.Close()

	secondaryQB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/torrents/add" {
			secondaryQBAdds.Add(1)
		}
		_, _ = w.Write([]byte("Ok."))
	}))
	defer secondaryQB.Close()

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithSubscriptionService(subSvc),
		WithDownloadClientProvider(&staticClientsProvider{
			clients: []DownloadClientInfo{
				{ID: 1, Name: "Secondary-qB", ClientType: "qbittorrent", BaseURL: secondaryQB.URL, Username: "admin", Password: "pw", Enabled: true, IsDefault: false},
				{ID: 2, Name: "Default-qB", ClientType: "qbittorrent", BaseURL: defaultQB.URL, Username: "admin", Password: "pw", Enabled: true, IsDefault: true},
			},
		}),
		WithHTTPClient(ptServer.Client()),
		WithQBHTTPClient(defaultQB.Client()),
	)
	if _, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name: "RealModePT", SiteURL: ptServer.URL, AdapterType: AdapterRSSGeneric, RSSURL: ptServer.URL + "/rss.xml",
	}); err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	// 1. RunRSS with DryRun == nil defaults to real execution (dry_run=false) and auto-selects Default-qB.
	rssRes, err := svc.RunRSS(ctx, RSSRunRequest{})
	if err != nil {
		t.Fatalf("RunRSS default nil dry_run: %v", err)
	}
	if rssRes.DryRun || rssRes.PushedCount != 1 || defaultQBAdds.Load() != 1 || secondaryQBAdds.Load() != 0 {
		t.Fatalf("expected real execution pushing to default qB, got res=%+v defAdds=%d secAdds=%d", rssRes, defaultQBAdds.Load(), secondaryQBAdds.Load())
	}

	// 2. PushCandidate with DryRun == nil also defaults to real execution (dry_run=false).
	pushRes, err := svc.PushCandidate(ctx, PushRequest{
		SiteID:    1,
		Title:     "Manual.Real.2024.2160p.mkv",
		MagnetURL: "magnet:?xt=urn:btih:abcdef1234567890abcdef1234567890abcdef12",
		GUID:      "guid-real-default-push",
	})
	if err != nil {
		t.Fatalf("PushCandidate default nil dry_run: %v", err)
	}
	if pushRes.DryRun || pushRes.Status != StatusPushed || pushRes.TargetClient != "Default-qB" || defaultQBAdds.Load() != 2 {
		t.Fatalf("expected real push to Default-qB, got %+v defAdds=%d", pushRes, defaultQBAdds.Load())
	}
}
