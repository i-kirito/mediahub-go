package resourcehub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func TestHHKanProviderMetadataAndExtraBounds(t *testing.T) {
	p := newHHKanProvider(providerRuntime{allowPrivate: true})
	if p.Key() != "hhkan" {
		t.Fatalf("Key() = %q, want hhkan", p.Key())
	}
	if p.DisplayName() != "好好看 (HHKan)" {
		t.Fatalf("DisplayName() = %q", p.DisplayName())
	}
	caps := p.Capabilities()
	if !caps.Search || !caps.Ping || caps.Checkin || caps.Unlock || !caps.SupportsMagnet || caps.Supports115 {
		t.Fatalf("unexpected hhkan capabilities: %+v", caps)
	}

	// Clamping bounds and fail-closed offline_dry_run on explicit nil
	ex := parseHHKanExtra(map[string]any{
		"default_limit":      999,
		"probe_max":          0,
		"timeout_seconds":    1,
		"offline_target_cid": "  123456  ",
		"offline_dry_run":    nil,
		"allow_whole_season": "1",
	})
	if ex.DefaultLimit != 50 || ex.ProbeMax != 1 || ex.TimeoutSeconds != 5 || ex.OfflineTargetCID != "123456" || !ex.OfflineDryRun || !ex.AllowWholeSeason {
		t.Fatalf("unexpected clamped extra: %+v", ex)
	}

	exHigh := parseHHKanExtra(map[string]any{
		"default_limit":   -5,
		"probe_max":       999,
		"timeout_seconds": 999,
	})
	if exHigh.DefaultLimit != 1 || exHigh.ProbeMax != 50 || exHigh.TimeoutSeconds != 120 || exHigh.OfflineDryRun || exHigh.AllowWholeSeason {
		t.Fatalf("unexpected high-clamped extra: %+v", exHigh)
	}
}

func TestHHKanUpdateProviderEmptyBaseURLAndSSRFValidation(t *testing.T) {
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

	// Production SSRF mode (allowPrivate = false)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("hhkan-secret-key")))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	// Empty base_url MUST be allowed for hhkan (built-in native Go protocol)
	empty := ""
	enabled := true
	view, err := svc.UpdateProvider(ctx, "hhkan", ProviderConfigUpdateRequest{
		Enabled:  &enabled,
		BaseURL:  &empty,
		AppToken: "tok-secret-123456",
		Extra: map[string]any{
			"default_limit":      25,
			"probe_max":          6,
			"timeout_seconds":    45,
			"offline_target_cid": "987654",
			"offline_dry_run":    true,
			"allow_whole_season": true,
		},
	})
	if err != nil {
		t.Fatalf("UpdateProvider empty base_url failed: %v", err)
	}
	if view.BaseURL != "" || !view.Enabled || !view.HasAppToken {
		t.Fatalf("unexpected view: %+v", view)
	}

	rc, err := svc.GetHHKanRuntimeConfig(ctx)
	if err != nil {
		t.Fatalf("GetHHKanRuntimeConfig: %v", err)
	}
	if !rc.Enabled || rc.BaseURL != "" || rc.Token != "tok-secret-123456" ||
		rc.DefaultLimit != 25 || rc.ProbeMax != 6 || rc.TimeoutSeconds != 45 ||
		rc.OfflineTargetCID != "987654" || !rc.OfflineDryRun || !rc.AllowWholeSeason {
		t.Fatalf("unexpected runtime config: %+v", rc)
	}

	// Non-empty SSRF loopback/private URL MUST be rejected
	loopback := "http://127.0.0.1:9000"
	if _, err := svc.UpdateProvider(ctx, "hhkan", ProviderConfigUpdateRequest{BaseURL: &loopback}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked for loopback base_url, got %v", err)
	}
	badScheme := "ftp://example.com/hhkan"
	if _, err := svc.UpdateProvider(ctx, "hhkan", ProviderConfigUpdateRequest{BaseURL: &badScheme}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked for non-http scheme, got %v", err)
	}
	// Public https URL MUST succeed
	pubURL := "https://hhkan-sidecar.example.com"
	view, err = svc.UpdateProvider(ctx, "hhkan", ProviderConfigUpdateRequest{BaseURL: &pubURL})
	if err != nil || view.BaseURL != pubURL {
		t.Fatalf("expected public https base_url to save, got view=%+v err=%v", view, err)
	}
}

func TestHHKanProviderPingAndSearchWithSidecar(t *testing.T) {
	ctx := context.Background()
	const wantToken = "sidecar-bearer-token-xyz"
	var btProbes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+wantToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"ok":true,"pid":"sidecar-42"}`))
		case "/search":
			_, _ = w.Write([]byte(`{"items":[
				{"i":0,"vodId":"v1","title":"沙丘2","year":"2024","type":"电影","rating":"8.5","texts":["电影","8.5分","沙丘2","2024"]},
				{"i":1,"vodId":"v2","title":"沙丘2 花絮","year":"2024","type":"电影","texts":["电影","沙丘2 花絮","2024"]},
				{"i":2,"vodId":"v3","title":"沙丘2 第三条","year":"2024","type":"电影","texts":["电影","沙丘2 第三条","2024"]}
			]}`))
		case "/bt":
			btProbes.Add(1)
			if r.URL.Query().Get("vodId") == "v1" {
				_, _ = w.Write([]byte(`{"title":"沙丘2","has_bt":true,"count":2,"bt_items":[
					{"j":0,"magnetId":"m1","name":"Dune.Part.Two.2024.2160p.WEB-DL.HDR.中字.mkv","size":"18.5 GB"},
					{"j":1,"magnetId":"m2","name":"Dune.Part.Two.2024.1080p.BluRay.mkv","size":"9.2 GB"}
				]}`))
				return
			}
			_, _ = w.Write([]byte(`{"title":"沙丘2 花絮","has_bt":false,"count":0,"bt_items":[]}`))
		case "/magnet":
			switch r.URL.Query().Get("magnetId") {
			case "m1":
				_, _ = w.Write([]byte(`{"name":"Dune.Part.Two.2024.2160p.WEB-DL.HDR.中字.mkv","magnet":"magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","size":"18.5 GB"}`))
			case "m2":
				_, _ = w.Write([]byte(`{"name":"Dune.Part.Two.2024.1080p.BluRay.mkv","magnet":"magnet:?xt=urn:btih:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","size":"9.2 GB"}`))
			default:
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	svc, _, _ := newTestEnv(t, []byte("hhkan-test-key"))
	enabled := true
	baseURL := srv.URL
	if _, err := svc.UpdateProvider(ctx, "hhkan", ProviderConfigUpdateRequest{
		Enabled:  &enabled,
		BaseURL:  &baseURL,
		AppToken: wantToken,
		Extra: map[string]any{
			"default_limit":   20,
			"probe_max":       2,
			"timeout_seconds": 15,
		},
	}); err != nil {
		t.Fatalf("UpdateProvider: %v", err)
	}

	pingRes, err := svc.PingProvider(ctx, "hhkan")
	if err != nil {
		t.Fatalf("PingProvider: %v", err)
	}
	if !pingRes.OK || pingRes.Status != "ok" || !strings.Contains(pingRes.Message, "sidecar-42") {
		t.Fatalf("unexpected pingRes: %+v", pingRes)
	}

	searchRes, err := svc.Search(ctx, SearchQuery{
		Keyword:   "沙丘2",
		Providers: []string{"hhkan"},
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if btProbes.Load() != 2 {
		t.Fatalf("probe_max=2 should probe 2 items, probed %d", btProbes.Load())
	}
	if len(searchRes.Candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d: %+v", len(searchRes.Candidates), searchRes.Candidates)
	}
	top := searchRes.Candidates[0]
	if top.Provider != "hhkan" || top.ID != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ||
		top.LinkType != "magnet" || !top.Transferable || !top.RuleMatched || top.SizeGB < 18.0 || top.Score <= 0 {
		t.Fatalf("unexpected top candidate: %+v", top)
	}
}

func TestMigrateLegacyHHKanIdempotentAndSafeTokenHandling(t *testing.T) {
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

	// Pre-seed legacy tables as they existed before migration
	legacyDDLs := []string{
		`CREATE TABLE IF NOT EXISTS subscription_legacy_sources (
			source_key TEXT PRIMARY KEY,
			enabled INTEGER NOT NULL DEFAULT 1,
			priority INTEGER NOT NULL,
			max_credit INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS plugin_state (
			plugin_id TEXT PRIMARY KEY,
			enabled INTEGER NOT NULL DEFAULT 0,
			config TEXT NOT NULL DEFAULT '{}',
			retired INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS plugin_configs (
			plugin_id TEXT PRIMARY KEY,
			config_json TEXT NOT NULL DEFAULT '{}',
			updated_by TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, ddl := range legacyDDLs {
		if _, err := mgr.MediaHub.Writer.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("create legacy table: %v", err)
		}
	}

	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO subscription_legacy_sources (source_key, enabled, priority, max_credit)
		VALUES ('aiying', 1, 10, 0), ('hdhive', 1, 20, 0), ('tg_monitor', 1, 30, 0), ('hhkan', 1, 35, 0)
	`); err != nil {
		t.Fatalf("seed legacy sources: %v", err)
	}
	cfgBytes, _ := json.Marshal(map[string]any{
		"base_url":           "http://127.0.0.1:8899",
		"token":              "plain-hhkan-tok-999",
		"default_limit":      32,
		"probe_max":          7,
		"timeout_seconds":    60,
		"offline_target_cid": "115888",
		"offline_dry_run":    true,
		"allow_whole_season": true,
	})
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO plugin_state (plugin_id, enabled, config)
		VALUES ('hhkan', 1, ?)
	`, string(cfgBytes)); err != nil {
		t.Fatalf("seed plugin_state: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO plugin_configs (plugin_id, config_json, updated_by, updated_at)
		VALUES ('hhkan', ?, 'admin', '2026-01-01 00:00:00')
	`, string(cfgBytes)); err != nil {
		t.Fatalf("seed plugin_configs: %v", err)
	}

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("rh-migration-key")))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema migration: %v", err)
	}

	// Verify migrated runtime config
	rc, err := svc.GetHHKanRuntimeConfig(ctx)
	if err != nil {
		t.Fatalf("GetHHKanRuntimeConfig: %v", err)
	}
	if !rc.Enabled || rc.BaseURL != "" || rc.Token != "plain-hhkan-tok-999" ||
		rc.DefaultLimit != 32 || rc.ProbeMax != 7 || rc.TimeoutSeconds != 60 ||
		rc.OfflineTargetCID != "115888" || !rc.OfflineDryRun || !rc.AllowWholeSeason {
		t.Fatalf("unexpected migrated runtime config: %+v", rc)
	}

	// Verify subscription_legacy_sources no longer contains hhkan and ListSources has 13 unique sources
	sources, err := svc.ListSources(ctx)
	if err != nil {
		t.Fatalf("ListSources: %v", err)
	}
	if len(sources) != 13 {
		t.Fatalf("expected 13 sources, got %d", len(sources))
	}
	hhkanCount := 0
	for _, s := range sources {
		if s.Key == "hhkan" {
			hhkanCount++
			if s.Legacy || !s.Enabled || s.Priority != 35 {
				t.Fatalf("unexpected migrated hhkan source: %+v", s)
			}
		}
	}
	if hhkanCount != 1 {
		t.Fatalf("expected exactly 1 hhkan source, got %d", hhkanCount)
	}

	// Modify hhkan via UpdateProvider, then re-run EnsureSchema: user edits must NOT be overwritten
	disabled := false
	if _, err := svc.UpdateProvider(ctx, "hhkan", ProviderConfigUpdateRequest{
		Enabled: &disabled,
		Extra: map[string]any{
			"default_limit":      12,
			"probe_max":          3,
			"timeout_seconds":    20,
			"offline_target_cid": "",
			"offline_dry_run":    false,
			"allow_whole_season": false,
		},
	}); err != nil {
		t.Fatalf("UpdateProvider after migration: %v", err)
	}
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
	rc2, err := svc.GetHHKanRuntimeConfig(ctx)
	if err != nil {
		t.Fatalf("GetHHKanRuntimeConfig after second EnsureSchema: %v", err)
	}
	if rc2.Enabled || rc2.DefaultLimit != 12 || rc2.ProbeMax != 3 || rc2.OfflineDryRun {
		t.Fatalf("idempotent EnsureSchema overwrote user edits: %+v", rc2)
	}

	// Verify historical plugin_state and plugin_configs rows were NOT deleted
	var psCount, pcCount int
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_state WHERE plugin_id = 'hhkan'`).Scan(&psCount)
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM plugin_configs WHERE plugin_id = 'hhkan'`).Scan(&pcCount)
	if psCount != 1 || pcCount != 1 {
		t.Fatalf("historical plugin tables must not be deleted: ps=%d pc=%d", psCount, pcCount)
	}
}

func TestMigrateLegacyHHKanUndecryptableEncV1TokenDoesNotBlockStartup(t *testing.T) {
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

	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS plugin_state (plugin_id TEXT PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 0, config TEXT NOT NULL DEFAULT '{}', retired INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL DEFAULT '')`)
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS plugin_configs (plugin_id TEXT PRIMARY KEY, config_json TEXT NOT NULL DEFAULT '{}', updated_by TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '')`)
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO plugin_state (plugin_id, enabled, config) VALUES ('hhkan', 1, '{}')`)
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO plugin_configs (plugin_id, config_json, updated_by) VALUES ('hhkan', '{"token":"enc:v1:not-decryptable-by-rh-key","default_limit":15}', 'admin')`)

	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, []byte("different-rh-key")))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema must not fail on undecryptable enc:v1: token: %v", err)
	}
	rc, err := svc.GetHHKanRuntimeConfig(ctx)
	if err != nil {
		t.Fatalf("GetHHKanRuntimeConfig: %v", err)
	}
	if !rc.Enabled || rc.Token != "" || rc.DefaultLimit != 15 {
		t.Fatalf("unexpected runtime config after undecryptable token skip: %+v", rc)
	}
}

type hhkanRoundTripFunc func(*http.Request) (*http.Response, error)

func (f hhkanRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestHHKanSidecarRedirectSSRFAndProxyValidation(t *testing.T) {
	ctx := context.Background()

	// 1) Production SSRF mode (allowPrivate=false) MUST block 302 redirects to loopback/private hosts.
	redirectClient := &http.Client{
		Transport: hhkanRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://127.0.0.1:9999/secret"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		}),
	}
	pRedirect := newHHKanProvider(providerRuntime{
		allowPrivate:   false,
		baseHTTPClient: redirectClient,
	})
	_, err := pRedirect.Search(ctx, ProviderConfig{
		ProviderKey: "hhkan",
		BaseURL:     "https://hhkan-sidecar.example.com",
		AppToken:    "secret-tok",
	}, SearchQuery{Keyword: "沙丘"})
	if !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected ErrSSRFBlocked on 302 to 127.0.0.1, got %v", err)
	}

	// 2) Invalid proxy_url (provider or global) MUST be rejected via buildSafeHTTPClient.
	pInvalidProxy := newHHKanProvider(providerRuntime{allowPrivate: false})
	for _, badProxy := range []string{"http://169.254.169.254:8080", "ftp://proxy.local:8080"} {
		_, err := pInvalidProxy.Search(ctx, ProviderConfig{
			ProviderKey: "hhkan",
			BaseURL:     "https://hhkan-sidecar.example.com",
			ProxyURL:    badProxy,
		}, SearchQuery{Keyword: "沙丘"})
		if !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("bad proxy %q: expected ErrSSRFBlocked, got %v", badProxy, err)
		}
	}

	// 3) Valid proxy_url routes external sidecar traffic through proxy and still blocks SSRF redirects.
	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		switch r.URL.Path {
		case "/healthz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"pid":"via-proxy"}`))
		case "/search":
			http.Redirect(w, r, "http://127.0.0.1:8080/internal", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer proxySrv.Close()

	pProxied := newHHKanProvider(providerRuntime{
		allowPrivate:   false,
		globalProxyURL: proxySrv.URL,
	})
	pingRes, err := pProxied.Ping(ctx, ProviderConfig{
		ProviderKey: "hhkan",
		BaseURL:     "http://192.0.2.1",
	})
	if err != nil || !pingRes.OK || !strings.Contains(pingRes.Message, "via-proxy") {
		t.Fatalf("expected proxied ping to succeed, got res=%+v err=%v", pingRes, err)
	}
	if _, err := pProxied.Search(ctx, ProviderConfig{
		ProviderKey: "hhkan",
		BaseURL:     "http://192.0.2.1",
	}, SearchQuery{Keyword: "沙丘"}); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("expected proxied 302 redirect to loopback to be blocked with ErrSSRFBlocked, got %v", err)
	}
	if proxyHits.Load() != 2 {
		t.Fatalf("expected 2 requests via proxy, got %d", proxyHits.Load())
	}
}

func TestMigrateLegacyHHKanReencryptsWithLegacyPluginKey(t *testing.T) {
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

	legacyKey := []byte("legacy-plugins-config-secret-key")
	rhKey := []byte("resourcehub-provider-credentials-key")
	const wantPlainToken = "sidecar-prod-token-987654"
	legacyEnc, err := newSecretCipher(legacyKey).encrypt(wantPlainToken)
	if err != nil {
		t.Fatalf("encrypt legacy token: %v", err)
	}

	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS plugin_state (plugin_id TEXT PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 0, config TEXT NOT NULL DEFAULT '{}', retired INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL DEFAULT '')`)
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS plugin_configs (plugin_id TEXT PRIMARY KEY, config_json TEXT NOT NULL DEFAULT '{}', updated_by TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL DEFAULT '')`)
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO plugin_state (plugin_id, enabled, config) VALUES ('hhkan', 1, '{}')`)
	cfgJSON, _ := json.Marshal(map[string]any{
		"base_url":      "https://hhkan-prod.example.com",
		"token":         legacyEnc,
		"default_limit": 24,
	})
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO plugin_configs (plugin_id, config_json, updated_by) VALUES ('hhkan', ?, 'admin')`, string(cfgJSON))

	// Pass WithLegacyPluginSecretKey BEFORE WithDB to verify option-order independence.
	svc := NewService(
		WithLegacyPluginSecretKey(legacyKey),
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer, rhKey),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	rc, err := svc.GetHHKanRuntimeConfig(ctx)
	if err != nil {
		t.Fatalf("GetHHKanRuntimeConfig: %v", err)
	}
	if !rc.Enabled || rc.BaseURL != "https://hhkan-prod.example.com" || rc.Token != wantPlainToken || rc.DefaultLimit != 24 {
		t.Fatalf("unexpected migrated runtime config: %+v", rc)
	}

	// Verify DB stores re-encrypted ciphertext under rhKey (not legacyEnc).
	var storedEnc string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT app_token_enc FROM resource_provider_configs WHERE provider_key = 'hhkan'`).Scan(&storedEnc); err != nil {
		t.Fatalf("read app_token_enc: %v", err)
	}
	if storedEnc == "" || storedEnc == legacyEnc || !strings.HasPrefix(storedEnc, encPrefix) {
		t.Fatalf("expected re-encrypted app_token_enc distinct from legacy ciphertext, got %q", storedEnc)
	}
	if plain, ok := newSecretCipher(rhKey).decrypt(storedEnc); !ok || plain != wantPlainToken {
		t.Fatalf("rhKey decrypt failed: ok=%v plain=%q", ok, plain)
	}
	if _, ok := newSecretCipher(legacyKey).decrypt(storedEnc); ok {
		t.Fatalf("stored ciphertext should not decrypt with legacyKey")
	}
}

func TestHHKanSearchMediaTypeFilterAndProbeBudget(t *testing.T) {
	ctx := context.Background()
	var (
		mu       sync.Mutex
		probed   []string
		onlyFilm atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			if onlyFilm.Load() {
				_, _ = w.Write([]byte(`{"items":[{"i":0,"vodId":"film-only","title":"沙丘","type":"电影","year":"2024"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[
				{"i":0,"vodId":"tv1","title":"剧集甲","type":"剧集","year":"2024"},
				{"i":1,"vodId":"short1","title":"短剧乙","type":"短剧","year":"2024"},
				{"i":2,"vodId":"var1","title":"综艺丙","type":"综艺纪录","year":"2024"},
				{"i":3,"vodId":"mov1","title":"电影丁","type":"电影","year":"2024"}
			]}`))
		case "/bt":
			vid := r.URL.Query().Get("vodId")
			mu.Lock()
			probed = append(probed, vid)
			mu.Unlock()
			_, _ = w.Write([]byte(fmt.Sprintf(`{"title":"%s","has_bt":true,"count":1,"bt_items":[{"j":0,"magnetId":"m-%s","name":"%s.1080p.mkv"}]}`, vid, vid, vid)))
		case "/magnet":
			mid := r.URL.Query().Get("magnetId")
			hash := fmt.Sprintf("%040x", len(mid)+100)
			if mid == "m-mov1" {
				hash = strings.Repeat("a", 40)
			} else if mid == "m-tv1" {
				hash = strings.Repeat("b", 40)
			}
			_, _ = w.Write([]byte(fmt.Sprintf(`{"name":"%s.mkv","magnet":"magnet:?xt=urn:btih:%s"}`, mid, hash)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newHHKanProvider(providerRuntime{allowPrivate: true})
	cfg := ProviderConfig{
		ProviderKey: "hhkan",
		BaseURL:     srv.URL,
		Extra:       map[string]any{"probe_max": 1, "default_limit": 20, "timeout_seconds": 15},
	}

	// Movie search must skip 剧集/短剧/综艺纪录 without wasting probe_max=1 and probe mov1.
	res, err := p.Search(ctx, cfg, SearchQuery{Keyword: "测试", MediaType: "movie"})
	if err != nil {
		t.Fatalf("movie Search: %v", err)
	}
	if !slices.Equal(probed, []string{"mov1"}) || len(res.Candidates) != 1 || res.Candidates[0].ID != strings.Repeat("a", 40) {
		t.Fatalf("movie filter failed: probed=%v cands=%+v", probed, res.Candidates)
	}

	// TV search must skip 电影 when all items are 电影 and return empty result without error (probedCount == 0).
	probed = nil
	onlyFilm.Store(true)
	res, err = p.Search(ctx, cfg, SearchQuery{Keyword: "沙丘", MediaType: "tv"})
	if err != nil || len(probed) != 0 || len(res.Candidates) != 0 {
		t.Fatalf("tv all-filtered failed: err=%v probed=%v cands=%+v", err, probed, res.Candidates)
	}

	// TV search with mixed list probes tv1 and skips 电影.
	onlyFilm.Store(false)
	res, err = p.Search(ctx, cfg, SearchQuery{Keyword: "测试", MediaType: "tv"})
	if err != nil {
		t.Fatalf("tv Search: %v", err)
	}
	if !slices.Equal(probed, []string{"tv1"}) || len(res.Candidates) != 1 || res.Candidates[0].ID != strings.Repeat("b", 40) {
		t.Fatalf("tv filter failed: probed=%v cands=%+v", probed, res.Candidates)
	}
}

func TestHHKanSearchConcurrentMagnetResolutionPreservesOrderAndLimit(t *testing.T) {
	ctx := context.Background()
	var (
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
		twoRunning  = make(chan struct{})
		closeOnce   sync.Once
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`{"items":[{"i":0,"vodId":"v1","title":"长剧","type":"剧集","year":"2024"}]}`))
		case "/bt":
			_, _ = w.Write([]byte(`{"title":"长剧","has_bt":true,"count":6,"bt_items":[
				{"j":0,"magnetId":"m1","name":"Ep01.mkv","size":"1 GB"},
				{"j":1,"magnetId":"m2","name":"Ep02.mkv","size":"1 GB"},
				{"j":2,"magnetId":"m3","name":"Ep03.mkv","size":"1 GB"},
				{"j":3,"magnetId":"m4","name":"Ep04.mkv","size":"1 GB"},
				{"j":4,"magnetId":"m5","name":"Ep05.mkv","size":"1 GB"},
				{"j":5,"magnetId":"m6","name":"Ep06.mkv","size":"1 GB"}
			]}`))
		case "/magnet":
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			if cur >= 2 {
				closeOnce.Do(func() { close(twoRunning) })
			}
			select {
			case <-twoRunning:
			case <-time.After(150 * time.Millisecond):
			}
			mid := r.URL.Query().Get("magnetId")
			if mid == "m1" {
				// Finish m1 slower than m2..m4 to verify original bt.Items order is still preserved.
				time.Sleep(25 * time.Millisecond)
			}
			var idx int
			_, _ = fmt.Sscanf(mid, "m%d", &idx)
			hash := fmt.Sprintf("%040x", idx)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"name":"Ep%02d.mkv","magnet":"magnet:?xt=urn:btih:%s","size":"1 GB"}`, idx, hash)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := newHHKanProvider(providerRuntime{allowPrivate: true})
	cfg := ProviderConfig{
		ProviderKey: "hhkan",
		BaseURL:     srv.URL,
		Extra:       map[string]any{"probe_max": 2, "default_limit": 20, "timeout_seconds": 15},
	}

	res, err := p.Search(ctx, cfg, SearchQuery{Keyword: "长剧", Limit: 6})
	if err != nil {
		t.Fatalf("Search(Limit=6): %v", err)
	}
	if gotMax := maxInFlight.Load(); gotMax < 2 || gotMax > hhkanMagnetConcurrency {
		t.Fatalf("expected bounded concurrency in [2..%d], got maxInFlight=%d", hhkanMagnetConcurrency, gotMax)
	}
	wantIDs := []string{
		fmt.Sprintf("%040x", 1),
		fmt.Sprintf("%040x", 2),
		fmt.Sprintf("%040x", 3),
		fmt.Sprintf("%040x", 4),
		fmt.Sprintf("%040x", 5),
		fmt.Sprintf("%040x", 6),
	}
	gotIDs := make([]string, 0, len(res.Candidates))
	for _, c := range res.Candidates {
		gotIDs = append(gotIDs, c.ID)
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("candidate order mismatch: got=%v want=%v", gotIDs, wantIDs)
	}

	// Verify Limit truncation keeps exact prefix order.
	res3, err := p.Search(ctx, cfg, SearchQuery{Keyword: "长剧", Limit: 3})
	if err != nil {
		t.Fatalf("Search(Limit=3): %v", err)
	}
	got3 := make([]string, 0, len(res3.Candidates))
	for _, c := range res3.Candidates {
		got3 = append(got3, c.ID)
	}
	if !slices.Equal(got3, wantIDs[:3]) {
		t.Fatalf("limit=3 truncation mismatch: got=%v want=%v", got3, wantIDs[:3])
	}
}
