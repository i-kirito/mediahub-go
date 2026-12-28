package ptsub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/subscription"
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
	if !cfg.DryRunDefault {
		t.Fatal("expected safe default dry_run_default=true")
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
