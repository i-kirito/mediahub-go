package resourcehub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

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
