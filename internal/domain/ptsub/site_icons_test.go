package ptsub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func makeValidPNGBytes(t *testing.T, r, g, b uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	c := color.RGBA{R: r, G: g, B: b, A: 255}
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	return buf.Bytes()
}

func makeValidICOBytes() []byte {
	// Minimal valid ICO header (ICONDIR: reserved=0, type=1, count=1) + 16-byte entry + 1x1 stub
	return []byte{
		0x00, 0x00, 0x01, 0x00, 0x01, 0x00,
		0x01, 0x01, 0x00, 0x00, 0x01, 0x00, 0x20, 0x00,
		0x10, 0x00, 0x00, 0x00, 0x16, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
	}
}

func TestMigration0010PTSiteIconsIdempotent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "mediahub.db")
	telPath := filepath.Join(dir, "telemetry.db")

	mgr, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      dbPath,
		TelemetryDBPath:     telPath,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("first db.Open: %v", err)
	}

	var tblName string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name='pt_site_icons'`).Scan(&tblName); err != nil {
		t.Fatalf("pt_site_icons table missing after migration 0010: %v", err)
	}
	_ = mgr.Close()

	// Re-open with migrations and EnsureSchema to prove full idempotency.
	mgr2, err := db.Open(ctx, db.Options{
		MediaHubDBPath:      dbPath,
		TelemetryDBPath:     telPath,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("second db.Open: %v", err)
	}
	defer mgr2.Close()

	svc := NewService(WithDB(mgr2.MediaHub.Reader, mgr2.MediaHub.Writer, []byte("test-key-0123456789")))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema idempotent call failed: %v", err)
	}
}

func TestSiteIconValidationRejectsNonRasterAndOversized(t *testing.T) {
	validPNG := makeValidPNGBytes(t, 14, 165, 233)
	validICO := makeValidICOBytes()

	// 1. Valid PNG with data URI prefix
	data, mime, sha, err := parseAndValidateSiteIconPayload("data:image/png;base64," + base64.StdEncoding.EncodeToString(validPNG))
	if err != nil {
		t.Fatalf("expected valid PNG data URI, got err: %v", err)
	}
	if mime != "image/png" || len(data) != len(validPNG) || len(sha) != 64 {
		t.Fatalf("unexpected PNG validation result: mime=%q len=%d sha=%q", mime, len(data), sha)
	}

	// 2. Valid raw base64 ICO (no data URI prefix)
	icoData, icoMime, _, err := parseAndValidateSiteIconPayload(base64.StdEncoding.EncodeToString(validICO))
	if err != nil {
		t.Fatalf("expected valid raw ICO base64, got err: %v", err)
	}
	if icoMime != "image/x-icon" || len(icoData) != len(validICO) {
		t.Fatalf("unexpected ICO validation result: mime=%q len=%d", icoMime, len(icoData))
	}

	// 3. Reject SVG, HTML, XML, JavaScript, text — INCLUDING spoofed data:image/png;base64 prefix!
	maliciousPayloads := []struct {
		name string
		raw  string
	}{
		{"svg_raw", base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))},
		{"svg_spoofed_png", "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`))},
		{"html_spoofed_png", "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(`<!DOCTYPE html><html><body><script>alert(1)</script></body></html>`))},
		{"xml_spoofed_jpeg", "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString([]byte(`<?xml version="1.0"?><svg></svg>`))},
		{"js_text", "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(`alert('xss')`))},
		{"non_base64_data_uri", "data:image/svg+xml,<svg/>"},
	}
	for _, tc := range maliciousPayloads {
		if _, mime, _, err := parseAndValidateSiteIconPayload(tc.raw); err == nil {
			t.Fatalf("case %s: expected rejection, but accepted as mime=%q", tc.name, mime)
		}
	}

	// 4. Reject > 256 KiB payload even with PNG magic header
	oversized := append(append([]byte{}, validPNG...), bytes.Repeat([]byte{0x00}, MaxSiteIconBytes+1)...)
	if _, _, _, err := parseAndValidateSiteIconPayload("data:image/png;base64," + base64.StdEncoding.EncodeToString(oversized)); err == nil {
		t.Fatal("expected >256 KiB icon payload to be rejected")
	}
}

func TestSiteIconsSyncCachingHTTPHeadersAndEnrichedSitesList(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	validPNG := makeValidPNGBytes(t, 56, 189, 248)
	validICO := makeValidICOBytes()
	spoofedSVG := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))

	var iconCalls atomic.Int32
	mpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/site/":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":        101,
					"name":      "Audiences",
					"domain":    "audiences.me",
					"url":       "https://audiences.me/",
					"rss":       "https://audiences.me/torrentrss.php?passkey=AUD_SECRET_PK",
					"cookie":    "c_secure_uid=1; c_secure_pass=AUD_SECRET_CK",
					"is_active": true,
					"proxy":     true,
					"pri":       1,
				},
				{
					"id":        102,
					"name":      "HDHome",
					"domain":    "hdhome.org",
					"url":       "https://hdhome.org/",
					"is_active": false,
					"proxy":     false,
					"pri":       2,
				},
				{
					"id":        103,
					"name":      "BadIconSite",
					"domain":    "badicon.example",
					"url":       "https://badicon.example/",
					"is_active": true,
					"proxy":     false,
					"pri":       3,
				},
			})
		case "/api/v1/site/userdata/latest":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"domain":         "audiences.me",
					"site_id":        101,
					"username":       "fufu_aud",
					"user_level":     "Nexus Master",
					"upload":         int64(74876750000000), // ~68.10 TB
					"download":       int64(712910000000),   // ~663.95 GB
					"ratio":          105.03,
					"bonus":          123456.5,
					"seeding":        210,
					"seeding_size":   int64(8796093022208),
					"leeching":       2,
					"message_unread": 3,
					"join_at":        "2021-01-01",
					"updated_day":    "2026-12-29",
					"updated_time":   "10:00:00",
				},
				{
					"domain":       "hdhome.org",
					"site_id":      102,
					"username":     "fufu_hdh",
					"user_level":   "Power User",
					"upload":       int64(5134719000000),
					"download":     int64(2100000000000),
					"ratio":        2.44,
					"bonus":        5000,
					"seeding":      18,
					"seeding_size": int64(536870912000),
					"updated_day":  "2026-12-29",
					"updated_time": "10:00:00",
				},
			})
		case "/api/v1/site/icon/101":
			iconCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"icon": "data:image/png;base64," + base64.StdEncoding.EncodeToString(validPNG)},
			})
		case "/api/v1/site/icon/102":
			iconCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"icon": base64.StdEncoding.EncodeToString(validICO)},
			})
		case "/api/v1/site/icon/103":
			iconCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"icon": spoofedSVG},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mpServer.Close()

	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")),
		WithMoviePilotHTTPClient(mpServer.Client()),
		WithNowFunc(func() time.Time { return now }),
	)

	// 1. Default include_inactive=false skips HDHome (is_active=false).
	res1, err := svc.SyncFromMoviePilot(ctx, MPImportSitesRequest{
		BaseURL:   mpServer.URL,
		Token:     "TEMP_TOK",
		SyncStats: true,
		SyncIcons: true,
	})
	if err != nil {
		t.Fatalf("SyncFromMoviePilot default: %v", err)
	}
	if res1.Added != 2 || res1.Skipped != 1 {
		t.Fatalf("expected added=2 skipped=1 with include_inactive=false, got %+v", res1)
	}
	if res1.IconsSynced != 1 || res1.IconsFailed != 1 {
		t.Fatalf("expected 1 valid icon synced and 1 spoofed SVG failed, got synced=%d skipped=%d failed=%d", res1.IconsSynced, res1.IconsSkipped, res1.IconsFailed)
	}

	// Pre-seed local credential for hdhome.org before include_inactive=true sync to prove non-clobbering.
	if _, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:    "Local HDHome",
		Domain:  "hdhome.org",
		SiteURL: "https://hdhome.org",
		Cookie:  "LOCAL_HDHOME_COOKIE_KEEP",
		RSSURL:  "https://hdhome.org/rss.php?passkey=LOCAL_HDH_RSS_KEEP",
		APIKey:  "LOCAL_HDH_KEY_KEEP",
	}); err != nil {
		t.Fatalf("CreateSite hdhome: %v", err)
	}

	// 2. Sync again with include_inactive=true: HDHome updated to enabled=false while keeping local credentials,
	// Audiences icon skipped by 7d TTL cache, HDHome ICO icon synced.
	callsBefore := iconCalls.Load()
	res2, err := svc.SyncFromMoviePilot(ctx, MPImportSitesRequest{
		BaseURL:         mpServer.URL,
		Token:           "TEMP_TOK",
		IncludeInactive: true,
		SyncStats:       true,
		SyncIcons:       true,
	})
	if err != nil {
		t.Fatalf("SyncFromMoviePilot include_inactive=true: %v", err)
	}
	if res2.Updated != 3 {
		t.Fatalf("expected 3 updated sites with include_inactive=true, got %+v", res2)
	}
	if res2.IconsSkipped != 1 || res2.IconsSynced != 1 {
		t.Fatalf("expected 1 cached icon skipped (<7d) and 1 ICO synced, got synced=%d skipped=%d failed=%d", res2.IconsSynced, res2.IconsSkipped, res2.IconsFailed)
	}
	if iconCalls.Load()-callsBefore != 2 { // 102 + 103 (101 skipped by 7d cache)
		t.Fatalf("expected 2 icon HTTP calls (101 cached), got %d", iconCalls.Load()-callsBefore)
	}

	// Verify HDHome is disabled AND still has all its local credentials intact.
	hdhRaw, err := svc.store.GetSiteByDomain(ctx, "hdhome.org")
	if err != nil {
		t.Fatalf("GetSiteByDomain hdhome: %v", err)
	}
	if hdhRaw.Enabled {
		t.Fatal("expected hdhome.org to be imported with enabled=false")
	}
	if hdhRaw.Cookie != "LOCAL_HDHOME_COOKIE_KEEP" || hdhRaw.RSSURL != "https://hdhome.org/rss.php?passkey=LOCAL_HDH_RSS_KEEP" || hdhRaw.APIKey != "LOCAL_HDH_KEY_KEEP" {
		t.Fatalf("include_inactive sync clobbered local credentials: cookie=%q rss=%q key=%q", hdhRaw.Cookie, hdhRaw.RSSURL, hdhRaw.APIKey)
	}

	// 3. ForceIcons=true bypasses 7d TTL cache and refetches 101 as well.
	callsBeforeForce := iconCalls.Load()
	res3, err := svc.SyncFromMoviePilot(ctx, MPImportSitesRequest{
		BaseURL:         mpServer.URL,
		Token:           "TEMP_TOK",
		IncludeInactive: true,
		SyncIcons:       true,
		ForceIcons:      true,
	})
	if err != nil {
		t.Fatalf("SyncFromMoviePilot force_icons=true: %v", err)
	}
	if res3.IconsSkipped != 0 || res3.IconsSynced != 2 || iconCalls.Load()-callsBeforeForce != 3 {
		t.Fatalf("expected force_icons=true to refetch all 3 sites (2 valid, 0 skipped), got res=%+v calls=%d", res3, iconCalls.Load()-callsBeforeForce)
	}

	// 4. Mount HTTP routes and verify GET /sites enriched stats + summary + zero secret leaks,
	//    and GET /sites/{id}/icon headers, ETag/304, nosniff, 404.
	r := chi.NewRouter()
	svc.MountRoutes(r)

	listRec := httptest.NewRecorder()
	r.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/subscription-center/pt/sites", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /sites = %d: %s", listRec.Code, listRec.Body.String())
	}
	rawBody := listRec.Body.String()
	for _, secret := range []string{"AUD_SECRET_PK", "AUD_SECRET_CK", "LOCAL_HDHOME_COOKIE_KEEP", "LOCAL_HDH_RSS_KEEP", "LOCAL_HDH_KEY_KEEP", "cookie_enc", "rss_url_enc", "api_key_enc"} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("GET /sites leaked sensitive token/column %q", secret)
		}
	}

	var listResp struct {
		Status  string            `json:"status"`
		Data    []PTSiteView      `json:"data"`
		Summary PTSiteListSummary `json:"summary"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode /sites response: %v", err)
	}
	if listResp.Summary.TotalSites != 3 || listResp.Summary.EnabledSites != 2 || listResp.Summary.DisabledSites != 1 || listResp.Summary.ProxySites != 1 {
		t.Fatalf("unexpected summary counts: %+v", listResp.Summary)
	}
	if listResp.Summary.TotalSeeding != 228 || listResp.Summary.TotalUploadBytes <= 0 || listResp.Summary.TotalDownloadBytes <= 0 {
		t.Fatalf("unexpected summary traffic totals: %+v", listResp.Summary)
	}

	var audView, hdhView, badView PTSiteView
	for _, item := range listResp.Data {
		switch item.Domain {
		case "audiences.me":
			audView = item
		case "hdhome.org":
			hdhView = item
		case "badicon.example":
			badView = item
		}
	}
	if !audView.HasIcon || !strings.HasPrefix(audView.IconURL, "/api/subscription-center/pt/sites/") || !strings.Contains(audView.IconURL, "/icon?v=") {
		t.Fatalf("expected Audiences to have icon_url, got %+v", audView)
	}
	if !audView.Stats.HasData || audView.Stats.MessageUnread != 3 || audView.Stats.Seeding != 210 || audView.Stats.Username != "fufu_aud" {
		t.Fatalf("expected merged Audiences stats, got %+v", audView.Stats)
	}
	if !hdhView.HasIcon || !hdhView.Stats.HasData || hdhView.Stats.Seeding != 18 {
		t.Fatalf("expected HDHome ICO icon + merged stats, got %+v", hdhView)
	}
	if badView.HasIcon || badView.IconURL != "" {
		t.Fatalf("spoofed SVG site must NOT have icon, got %+v", badView)
	}

	// GET valid PNG icon -> 200 with strict headers
	iconRec := httptest.NewRecorder()
	r.ServeHTTP(iconRec, httptest.NewRequest(http.MethodGet, audView.IconURL, nil))
	if iconRec.Code != http.StatusOK {
		t.Fatalf("GET icon = %d: %s", iconRec.Code, iconRec.Body.String())
	}
	if got := iconRec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q want image/png", got)
	}
	if got := iconRec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q want nosniff", got)
	}
	if got := iconRec.Header().Get("Cache-Control"); got != "private, max-age=86400" {
		t.Fatalf("Cache-Control = %q want private, max-age=86400", got)
	}
	etag := iconRec.Header().Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("missing quoted ETag header: %q", etag)
	}
	if !bytes.Equal(iconRec.Body.Bytes(), validPNG) {
		t.Fatal("returned PNG bytes do not match cached bytes")
	}

	// Conditional GET with If-None-Match -> 304 Not Modified
	condReq := httptest.NewRequest(http.MethodGet, audView.IconURL, nil)
	condReq.Header.Set("If-None-Match", etag)
	condRec := httptest.NewRecorder()
	r.ServeHTTP(condRec, condReq)
	if condRec.Code != http.StatusNotModified {
		t.Fatalf("conditional GET icon = %d want 304", condRec.Code)
	}
	if condRec.Body.Len() != 0 {
		t.Fatalf("expected empty body on 304, got %d bytes", condRec.Body.Len())
	}

	// GET absent icon (badView) -> 404
	missRec := httptest.NewRecorder()
	r.ServeHTTP(missRec, httptest.NewRequest(http.MethodGet, "/api/subscription-center/pt/sites/"+strconv.FormatInt(badView.ID, 10)+"/icon", nil))
	if missRec.Code != http.StatusNotFound {
		t.Fatalf("GET absent icon = %d want 404", missRec.Code)
	}
}

func TestQuickToggleProxyAndEnabledStrictlyPreservesEncryptedCredentials(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("test-key-0123456789")))

	created, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:        "Audiences",
		Domain:      "audiences.me",
		SiteURL:     "https://audiences.me",
		AdapterType: AdapterNexusPHP,
		RSSURL:      "https://audiences.me/torrentrss.php?passkey=KEEP_RSS_PASSKEY_999",
		Cookie:      "c_secure_uid=77; c_secure_pass=KEEP_COOKIE_SECRET_888",
		APIKey:      "KEEP_API_KEY_777",
	})
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	var origRSS, origCookie, origAPI string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT rss_url_enc, cookie_enc, api_key_enc FROM pt_sites WHERE id = ?`, created.ID).Scan(&origRSS, &origCookie, &origAPI); err != nil {
		t.Fatalf("read original ciphertexts: %v", err)
	}
	if origRSS == "" || origCookie == "" || origAPI == "" {
		t.Fatal("expected non-empty encrypted columns after CreateSite")
	}

	r := chi.NewRouter()
	svc.MountRoutes(r)

	// 1. Quick-toggle proxy_enabled=true (omitting all secrets)
	req1 := httptest.NewRequest(http.MethodPut, "/api/subscription-center/pt/sites/"+strconv.FormatInt(created.ID, 10), bytes.NewBufferString(`{"proxy_enabled":true}`))
	req1.Header.Set("Content-Type", "application/json")
	rec1 := httptest.NewRecorder()
	r.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("PUT proxy_enabled = %d: %s", rec1.Code, rec1.Body.String())
	}

	// 2. Quick-toggle enabled=false with explicit blank secret strings
	req2 := httptest.NewRequest(http.MethodPut, "/api/subscription-center/pt/sites/"+strconv.FormatInt(created.ID, 10), bytes.NewBufferString(`{"enabled":false,"cookie":"","rss_url":"","api_key":""}`))
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	r.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("PUT enabled = %d: %s", rec2.Code, rec2.Body.String())
	}

	// Verify exact encrypted columns AND decrypted plaintexts are 100% preserved.
	var afterRSS, afterCookie, afterAPI string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT rss_url_enc, cookie_enc, api_key_enc FROM pt_sites WHERE id = ?`, created.ID).Scan(&afterRSS, &afterCookie, &afterAPI); err != nil {
		t.Fatalf("read post-toggle ciphertexts: %v", err)
	}
	if afterRSS != origRSS || afterCookie != origCookie || afterAPI != origAPI {
		t.Fatal("quick-toggle modified or cleared encrypted credential columns")
	}

	stored, err := svc.store.GetSite(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetSite: %v", err)
	}
	if !stored.ProxyEnabled || stored.Enabled {
		t.Fatalf("expected proxy_enabled=true enabled=false, got proxy=%v enabled=%v", stored.ProxyEnabled, stored.Enabled)
	}
	if stored.RSSURL != "https://audiences.me/torrentrss.php?passkey=KEEP_RSS_PASSKEY_999" ||
		stored.Cookie != "c_secure_uid=77; c_secure_pass=KEEP_COOKIE_SECRET_888" ||
		stored.APIKey != "KEEP_API_KEY_777" {
		t.Fatalf("decrypted credentials altered after quick toggle: rss=%q cookie=%q key=%q", stored.RSSURL, stored.Cookie, stored.APIKey)
	}
}

func TestListSiteViewsIconFallbackByMPSiteIDPicksLatestUpdatedAt(t *testing.T) {
	ctx := context.Background()
	mgr, _ := openTestDB(t)

	newPNG := makeValidPNGBytes(t, 16, 185, 129)
	oldPNG := makeValidPNGBytes(t, 239, 68, 68)
	_, _, newSHA, err := parseAndValidateSiteIconPayload("data:image/png;base64," + base64.StdEncoding.EncodeToString(newPNG))
	if err != nil {
		t.Fatalf("parse newPNG: %v", err)
	}
	_, _, oldSHA, err := parseAndValidateSiteIconPayload("data:image/png;base64," + base64.StdEncoding.EncodeToString(oldPNG))
	if err != nil {
		t.Fatalf("parse oldPNG: %v", err)
	}
	if newSHA == oldSHA {
		t.Fatal("expected distinct SHA-256 hashes for old and new PNGs")
	}

	// Serve the newer icon first (so its rowid is smaller) and the older icon second (larger rowid)
	// under the same mp_site_id with different domains, reproducing non-deterministic map overwrite.
	var phase atomic.Int32
	mpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/site/":
			domain := "new-migrated.example"
			if phase.Load() == 2 {
				domain = "old-migrated.example"
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"id":        501,
					"name":      "MigratedPT",
					"domain":    domain,
					"url":       "https://" + domain + "/",
					"is_active": true,
					"pri":       1,
				},
			})
		case "/api/v1/site/icon/501":
			raw := newPNG
			if phase.Load() == 2 {
				raw = oldPNG
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"success": true,
				"data":    map[string]any{"icon": "data:image/png;base64," + base64.StdEncoding.EncodeToString(raw)},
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

	phase.Store(1)
	if _, err := svc.SyncFromMoviePilot(ctx, MPImportSitesRequest{
		BaseURL:    mpServer.URL,
		Token:      "TEMP_TOK",
		SyncIcons:  true,
		ForceIcons: true,
	}); err != nil {
		t.Fatalf("sync phase 1: %v", err)
	}

	phase.Store(2)
	if _, err := svc.SyncFromMoviePilot(ctx, MPImportSitesRequest{
		BaseURL:    mpServer.URL,
		Token:      "TEMP_TOK",
		SyncIcons:  true,
		ForceIcons: true,
	}); err != nil {
		t.Fatalf("sync phase 2: %v", err)
	}

	// Ensure deterministic timestamps: earlier-inserted row is newer, later-inserted row is older.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE pt_site_icons SET updated_at = ? WHERE domain = ?`, "2026-12-29T10:00:00Z", "new-migrated.example"); err != nil {
		t.Fatalf("update new icon timestamp: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE pt_site_icons SET updated_at = ? WHERE domain = ?`, "2026-12-20T10:00:00Z", "old-migrated.example"); err != nil {
		t.Fatalf("update old icon timestamp: %v", err)
	}

	var iconRows int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM pt_site_icons WHERE mp_site_id = 501`).Scan(&iconRows); err != nil {
		t.Fatalf("count pt_site_icons: %v", err)
	}
	if iconRows != 2 {
		t.Fatalf("expected 2 cached icon rows for mp_site_id=501, got %d", iconRows)
	}

	// Create a site whose current domain has no direct icon entry, forcing mp_site_id fallback.
	mpID := int64(501)
	fallbackSite, err := svc.CreateSite(ctx, PTSiteUpsertRequest{
		Name:     "FallbackMPIDSite",
		Domain:   "third-domain.example",
		SiteURL:  "https://third-domain.example",
		MPSiteID: &mpID,
	})
	if err != nil {
		t.Fatalf("CreateSite fallback: %v", err)
	}

	views, err := svc.ListSiteViews(ctx)
	if err != nil {
		t.Fatalf("ListSiteViews: %v", err)
	}
	var gotView PTSiteView
	found := false
	for _, v := range views {
		if v.ID == fallbackSite.ID {
			gotView = v
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("fallback site id=%d not found in ListSiteViews", fallbackSite.ID)
	}

	icon, err := svc.GetSiteIcon(ctx, fallbackSite.ID)
	if err != nil {
		t.Fatalf("GetSiteIcon: %v", err)
	}
	if icon.SHA256 != newSHA || !bytes.Equal(icon.Data, newPNG) {
		t.Fatalf("GetSiteIcon returned sha=%q want newer sha=%q", icon.SHA256, newSHA)
	}

	wantIconURL := "/api/subscription-center/pt/sites/" + strconv.FormatInt(fallbackSite.ID, 10) + "/icon?v=" + siteIconVersionSuffix(icon.SHA256)
	if !gotView.HasIcon || gotView.IconURL != wantIconURL {
		t.Fatalf("ListSiteViews icon mismatch: has_icon=%v icon_url=%q want %q", gotView.HasIcon, gotView.IconURL, wantIconURL)
	}
}
