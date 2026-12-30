package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"mediahub-go/migrations"
)

func TestOpenDualWALAndMigrationsIdempotent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	mgr, err := Open(ctx, Options{
		DataDir:             dir,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	status := mgr.Status(ctx)
	if !status.MediaHub.Healthy || !status.Telemetry.Healthy {
		t.Fatalf("expected both DBs healthy: %+v", status)
	}
	if !strings.EqualFold(status.MediaHub.JournalMode, "wal") {
		t.Fatalf("expected mediahub WAL mode, got %q", status.MediaHub.JournalMode)
	}
	if !strings.EqualFold(status.Telemetry.JournalMode, "wal") {
		t.Fatalf("expected telemetry WAL mode, got %q", status.Telemetry.JournalMode)
	}
	if !status.MediaHub.ForeignKeys || !status.Telemetry.ForeignKeys {
		t.Fatalf("expected foreign_keys=ON on both DBs: %+v", status)
	}
	if status.MediaHub.BusyTimeoutMS != DefaultBusyTimeoutMS || status.Telemetry.BusyTimeoutMS != DefaultBusyTimeoutMS {
		t.Fatalf("expected busy_timeout=%d, got mh=%d tel=%d", DefaultBusyTimeoutMS, status.MediaHub.BusyTimeoutMS, status.Telemetry.BusyTimeoutMS)
	}
	if status.Telemetry.AutoVacuum != 2 {
		t.Fatalf("expected telemetry auto_vacuum=2 (INCREMENTAL), got %d", status.Telemetry.AutoVacuum)
	}
	if status.MediaHub.SchemaVersion != "0011" || status.Telemetry.SchemaVersion != "0002" {
		t.Fatalf("unexpected schema versions: mh=%q tel=%q (expected mh=0011 tel=0002)", status.MediaHub.SchemaVersion, status.Telemetry.SchemaVersion)
	}

	// Verify 0001 -> 0002 -> 0003 -> 0004 -> 0005 -> 0006 -> 0007 -> 0008 -> 0009 -> 0010 -> 0011 applied in order on mediahub and 0001 -> 0002 on telemetry.
	for _, pair := range []struct {
		name     string
		s        *SQLiteDB
		expected []string
	}{
		{"mediahub", mgr.MediaHub, []string{"0001", "0002", "0003", "0004", "0005", "0006", "0007", "0008", "0009", "0010", "0011"}},
		{"telemetry", mgr.Telemetry, []string{"0001", "0002"}},
	} {
		rows, err := pair.s.Reader.QueryContext(ctx, `SELECT version FROM schema_migrations ORDER BY version ASC`)
		if err != nil {
			t.Fatalf("query schema_migrations on %s: %v", pair.name, err)
		}
		var versions []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				rows.Close()
				t.Fatalf("scan version on %s: %v", pair.name, err)
			}
			versions = append(versions, v)
		}
		rows.Close()
		if len(versions) != len(pair.expected) {
			t.Fatalf("expected %v on %s, got %v", pair.expected, pair.name, versions)
		}
		for i := range pair.expected {
			if versions[i] != pair.expected[i] {
				t.Fatalf("expected %v on %s, got %v", pair.expected, pair.name, versions)
			}
		}
	}

	// Verify Stage 1 & Stage 2 tables exist in mediahub.db and telemetry.db.
	expectedMediaHubTables := []string{
		"jobs", "kv_state",
		"sessions", "api_tokens", "auth_totp_secrets",
		"notify_rules", "notify_delete_queue",
		"dashboard_layout", "system_settings",
		"gap_config", "gap_records", "gap_scan_meta", "gap_transfer_marks",
		"dedupe_config", "dedupe_results", "dedupe_whitelist", "dedupe_plans",
		"refiner_config", "refiner_items", "refiner_plans", "refiner_history",
		"download_clients", "download_task_links",
		"cloud115_user_bindings", "tv_calendar_cache", "ops_task_states",
		"media_requests", "media_request_votes", "hdhive_request_links", "announcements",
		"user_messages", "user_feedback", "user_points", "point_transactions", "momo_code_unlocks",
		"plugin_state", "plugin_configs", "risk_rules", "risk_events", "invite_codes", "user_expiries", "users_meta",
		"content_subscriptions", "subscription_rule_templates", "popular_subscription_configs", "popular_subscription_runs", "popular_subscription_items",
		"pt_sites", "pt_site_snapshots", "pt_rss_seen", "pt_dispatch_history", "pt_engine_config",
		"resource_provider_configs", "resource_selection_snapshots",
		"telegram_account_leases", "telegram_automation_config",
		"telegram_scheduled_tasks", "telegram_scheduled_task_history",
		"telegram_keyword_rules", "telegram_keyword_history",
		"wecom_ip_config", "wecom_ip_history",
	}
	for _, tbl := range expectedMediaHubTables {
		var count int
		if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, tbl).Scan(&count); err != nil || count != 1 {
			t.Fatalf("expected mediahub table %q to exist (count=%d, err=%v)", tbl, count, err)
		}
	}
	// Verify Phase 2 automation singleton rows are seeded disabled by default.
	var tgTasksEn, tgKwEn, wecomEn int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT tasks_enabled, keywords_enabled FROM telegram_automation_config WHERE id = 1`).Scan(&tgTasksEn, &tgKwEn); err != nil {
		t.Fatalf("query telegram_automation_config seed: %v", err)
	}
	if tgTasksEn != 0 || tgKwEn != 0 {
		t.Fatalf("expected telegram_automation_config disabled by default, got tasks=%d keywords=%d", tgTasksEn, tgKwEn)
	}
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT enabled FROM wecom_ip_config WHERE id = 1`).Scan(&wecomEn); err != nil {
		t.Fatalf("query wecom_ip_config seed: %v", err)
	}
	if wecomEn != 0 {
		t.Fatalf("expected wecom_ip_config disabled by default, got enabled=%d", wecomEn)
	}
	// Verify all 8 Phase 1B resource providers are seeded disabled by default.
	var totalProviders, enabledProviders int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(1), COALESCE(SUM(enabled), 0) FROM resource_provider_configs`).Scan(&totalProviders, &enabledProviders); err != nil {
		t.Fatalf("query resource_provider_configs seed: %v", err)
	}
	if totalProviders != 8 || enabledProviders != 0 {
		t.Fatalf("expected 8 seeded resource providers with 0 enabled, got total=%d enabled=%d", totalProviders, enabledProviders)
	}
	expectedTelemetryTables := []string{
		"telemetry_events", "webhook_delivery_logs",
		"audit_logs", "notification_deliveries", "webhook_events",
		"playback_stats_cache", "emby_scrape_events",
	}
	for _, tbl := range expectedTelemetryTables {
		var count int
		if err := mgr.Telemetry.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name = ?`, tbl).Scan(&count); err != nil || count != 1 {
			t.Fatalf("expected telemetry table %q to exist (count=%d, err=%v)", tbl, count, err)
		}
	}

	// Verify reader enforces read-only isolation (query_only=ON).
	if _, err := mgr.MediaHub.Reader.ExecContext(ctx, `INSERT INTO kv_state(key, value_json, updated_at) VALUES ('k', '{}', 'now')`); err == nil {
		t.Fatal("expected reader connection to reject writes")
	}

	// Verify writer max open conns is pinned to 1.
	if got := mgr.MediaHub.Writer.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("expected writer MaxOpenConnections=1, got %d", got)
	}

	if err := mgr.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Reopen and verify migrations are idempotent.
	mgr2, err := Open(ctx, Options{
		DataDir:             dir,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer mgr2.Close()

	if err := mgr2.Ping(ctx); err != nil {
		t.Fatalf("Ping after reopen failed: %v", err)
	}
}

func TestTelemetryTTLCleanupAndIncrementalVacuum(t *testing.T) {
	ctx := context.Background()
	mgr, err := Open(ctx, Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer mgr.Close()

	now := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	oldTS := now.AddDate(0, 0, -45).Format(time.RFC3339Nano)
	freshTS := now.AddDate(0, 0, -5).Format(time.RFC3339Nano)

	for i := 0; i < 5; i++ {
		if _, err := mgr.Telemetry.Writer.ExecContext(ctx,
			`INSERT INTO telemetry_events (category, event_key, severity, message, meta_json, created_at) VALUES ('emby', 'playback', 'error', 'old', '{}', ?)`,
			oldTS,
		); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mgr.Telemetry.Writer.ExecContext(ctx,
		`INSERT INTO telemetry_events (category, event_key, severity, message, meta_json, created_at) VALUES ('emby', 'playback', 'info', 'fresh', '{}', ?)`,
		freshTS,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Telemetry.Writer.ExecContext(ctx,
		`INSERT INTO webhook_delivery_logs (source, event_type, status_code, duration_ms, summary, created_at) VALUES ('emby', 'library.new', 200, 12, 'old', ?)`,
		oldTS,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Telemetry.Writer.ExecContext(ctx,
		`INSERT INTO audit_logs (timestamp, datetime, user_id, action, status, created_at) VALUES (1, ?, 'u1', 'login', 'success', ?)`,
		oldTS, oldTS,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Telemetry.Writer.ExecContext(ctx,
		`INSERT INTO notification_deliveries (channel, status, created_at) VALUES ('telegram', 'success', ?)`,
		oldTS,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Telemetry.Writer.ExecContext(ctx,
		`INSERT INTO webhook_events (event_uid, event_name, created_at) VALUES ('uid-1', 'library.new', ?)`,
		oldTS,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Telemetry.Writer.ExecContext(ctx,
		`INSERT INTO playback_stats_cache (cache_key, range_key, payload_json, created_at) VALUES ('k1', '7d', '{}', ?)`,
		oldTS,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Telemetry.Writer.ExecContext(ctx,
		`INSERT INTO emby_scrape_events (item_key, event_type, created_at) VALUES ('movie:1', 'scrape', ?)`,
		oldTS,
	); err != nil {
		t.Fatal(err)
	}

	res, err := mgr.CleanupTelemetry(ctx, now, 30, 128)
	if err != nil {
		t.Fatalf("CleanupTelemetry failed: %v", err)
	}
	if res.DeletedByTable["telemetry_events"] != 5 {
		t.Fatalf("expected 5 deleted telemetry_events, got %d", res.DeletedByTable["telemetry_events"])
	}
	if res.DeletedByTable["webhook_delivery_logs"] != 1 {
		t.Fatalf("expected 1 deleted webhook_delivery_logs, got %d", res.DeletedByTable["webhook_delivery_logs"])
	}
	for _, tbl := range []string{"audit_logs", "notification_deliveries", "webhook_events", "playback_stats_cache", "emby_scrape_events"} {
		if res.DeletedByTable[tbl] != 1 {
			t.Fatalf("expected 1 deleted row in %s, got %d", tbl, res.DeletedByTable[tbl])
		}
	}
	if res.TotalDeleted != 11 {
		t.Fatalf("expected TotalDeleted=11, got %d", res.TotalDeleted)
	}

	var remaining int
	if err := mgr.Telemetry.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM telemetry_events`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Fatalf("expected 1 fresh row remaining, got %d", remaining)
	}
}

func TestConcurrentReadWriteNoBusyError(t *testing.T) {
	ctx := context.Background()
	mgr, err := Open(ctx, Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	var wg sync.WaitGroup
	errCh := make(chan error, 64)

	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 15; i++ {
				_, err := mgr.Telemetry.Writer.ExecContext(ctx,
					`INSERT INTO telemetry_events (category, event_key, severity, message, meta_json, created_at) VALUES ('stress', 'rw', 'info', 'ok', '{}', ?)`,
					time.Now().UTC().Format(time.RFC3339Nano),
				)
				if err != nil {
					errCh <- err
					return
				}
			}
		}(w)
	}

	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				var c int
				if err := mgr.Telemetry.Reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM telemetry_events`).Scan(&c); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent read/write error: %v", err)
	}
}

func TestStatusReadsViaReaderWithoutBlockingOnWriterLock(t *testing.T) {
	ctx := context.Background()
	mgr, err := Open(ctx, Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	// Hold the single writer connection open inside a write transaction.
	tx, err := mgr.MediaHub.Writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin writer tx: %v", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO kv_state(key, value_json, updated_at) VALUES ('lock_test', '{}', '2026-12-15T00:00:00Z')`); err != nil {
		t.Fatalf("insert in tx: %v", err)
	}

	statusCtx, cancel := context.WithTimeout(ctx, 1*time.Second)
	defer cancel()
	st := mgr.Status(statusCtx)
	if !st.MediaHub.Healthy || !strings.EqualFold(st.MediaHub.JournalMode, "wal") {
		t.Fatalf("expected healthy WAL status via reader while writer is locked, got %+v", st.MediaHub)
	}
	if !st.MediaHub.ForeignKeys || st.MediaHub.BusyTimeoutMS != DefaultBusyTimeoutMS {
		t.Fatalf("unexpected reader PRAGMA values: %+v", st.MediaHub)
	}
}

func TestLegacyMediaHubDBUpgradeTo0003QuickCheckOK(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mhPath := filepath.Join(dir, "mediahub.db")

	// Seed legacy pre-Stage-2 schema tables matching the 133MB legacy mediahub.db.
	legacyConn, err := sql.Open("sqlite", mhPath)
	if err != nil {
		t.Fatalf("open legacy seed db: %v", err)
	}
	legacyDDLs := []string{
		`CREATE TABLE gap_config (key TEXT PRIMARY KEY, value TEXT, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE gap_records (id INTEGER PRIMARY KEY AUTOINCREMENT, series_id TEXT, series_name TEXT, season_number INTEGER, episode_number INTEGER, status INTEGER DEFAULT 0, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, UNIQUE(series_id, season_number, episode_number))`,
		`INSERT INTO gap_records (series_id, series_name, season_number, episode_number, status) VALUES ('s1', 'Legacy Show', 1, 2, 0)`,
		`CREATE TABLE dedupe_config (key TEXT PRIMARY KEY, value TEXT, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE dedupe_results (id INTEGER PRIMARY KEY AUTOINCREMENT, group_key TEXT, tmdb_id TEXT, media_type TEXT, title TEXT, season_num INTEGER, episode_num INTEGER, item_id TEXT, file_name TEXT, file_path TEXT, resolution TEXT, bitrate INTEGER, size_bytes REAL, video_codec TEXT, audio_codec TEXT, has_hdr INTEGER, has_dovi INTEGER, has_chi_sub INTEGER, has_ass_sub INTEGER, score INTEGER, is_recommended_del INTEGER DEFAULT 0, is_exempt INTEGER DEFAULT 0, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, library_name TEXT DEFAULT '')`,
		`CREATE TABLE dedupe_whitelist (group_key TEXT PRIMARY KEY, title TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE download_clients (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, client_type TEXT NOT NULL, base_url TEXT NOT NULL, username TEXT DEFAULT '', password_enc TEXT DEFAULT '', enabled INTEGER NOT NULL DEFAULT 1, is_default INTEGER NOT NULL DEFAULT 0, gap_intercept_enabled INTEGER NOT NULL DEFAULT 0, verify_tls INTEGER NOT NULL DEFAULT 1, default_category TEXT DEFAULT 'embypulse', created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`,
		`CREATE TABLE tv_calendar_cache (id TEXT PRIMARY KEY, series_id TEXT, season INTEGER, episode INTEGER, air_date TEXT, status TEXT, data_json TEXT)`,
	}
	for _, ddl := range legacyDDLs {
		if _, err := legacyConn.Exec(ddl); err != nil {
			_ = legacyConn.Close()
			t.Fatalf("seed legacy ddl %q: %v", ddl, err)
		}
	}
	_ = legacyConn.Close()

	mgr, err := Open(ctx, Options{
		DataDir:             dir,
		MediaHubDBPath:      mhPath,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("Open legacy upgrade failed: %v", err)
	}
	defer mgr.Close()

	st := mgr.Status(ctx)
	if st.MediaHub.SchemaVersion != "0011" || st.Telemetry.SchemaVersion != "0002" {
		t.Fatalf("unexpected schema versions after legacy upgrade: mh=%q tel=%q", st.MediaHub.SchemaVersion, st.Telemetry.SchemaVersion)
	}
	var qc string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&qc); err != nil || qc != "ok" {
		t.Fatalf("expected PRAGMA quick_check=ok, got %q (err=%v)", qc, err)
	}
}

func TestLegacyMediaHubDBUpgradeTo0004QuickCheckOK(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mhPath := filepath.Join(dir, "mediahub.db")

	// Seed legacy pre-Stage-3 schema tables matching the real 133MB mediahub.db.
	legacyConn, err := sql.Open("sqlite", mhPath)
	if err != nil {
		t.Fatalf("open legacy seed db: %v", err)
	}
	legacyDDLs := []string{
		`CREATE TABLE media_requests (tmdb_id INTEGER, media_type TEXT, title TEXT, year TEXT, poster_path TEXT, status INTEGER DEFAULT 0, season INTEGER DEFAULT 0, episodes TEXT DEFAULT '', request_type TEXT DEFAULT 'new', series_id TEXT DEFAULT '', reject_reason TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP, assignee_id TEXT DEFAULT '', assignee_name TEXT DEFAULT '', accepted_at DATETIME, sla_due_at DATETIME, sla_reminded_at DATETIME, PRIMARY KEY (tmdb_id, season))`,
		`INSERT INTO media_requests (tmdb_id, media_type, title, year, status, season) VALUES (157336, 'movie', 'Interstellar', '2014', 0, 0)`,
		`CREATE TABLE announcements (id INTEGER PRIMARY KEY AUTOINCREMENT, title TEXT NOT NULL, content TEXT NOT NULL, is_active INTEGER DEFAULT 1, priority INTEGER DEFAULT 0, view_count INTEGER DEFAULT 0, created_by TEXT, created_by_name TEXT, created_at TEXT DEFAULT CURRENT_TIMESTAMP, updated_at TEXT DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO announcements (title, content, is_active) VALUES ('Legacy Announcement', 'Notice body', 1)`,
		`CREATE TABLE plugin_state (plugin_id TEXT PRIMARY KEY, enabled INTEGER DEFAULT 0, config TEXT DEFAULT '{}')`,
		`INSERT INTO plugin_state (plugin_id, enabled, config) VALUES ('re0_to_fcloudpan', 1, '{}')`,
		`INSERT INTO plugin_state (plugin_id, enabled, config) VALUES ('emby_restart', 1, '{}')`,
		`CREATE TABLE users_meta (user_id TEXT PRIMARY KEY, expire_date TEXT, note TEXT, created_at TEXT, max_concurrent INTEGER, risk_level TEXT DEFAULT 'safe', is_vip INTEGER DEFAULT 0, points INTEGER DEFAULT 0, block_routes TEXT DEFAULT '', allow_routes TEXT DEFAULT '', remark TEXT DEFAULT '', admin_disabled INTEGER DEFAULT 0, req_free INTEGER DEFAULT 0, req_free_count INTEGER DEFAULT -1, tags TEXT DEFAULT '', admin_enabled_folders TEXT, hidden_libraries TEXT)`,
		`INSERT INTO users_meta (user_id, expire_date, note) VALUES ('u-legacy', '2027-01-01', 'legacy user')`,
		`CREATE TABLE hdhive_accounts (id INTEGER PRIMARY KEY AUTOINCREMENT, is_primary INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO hdhive_accounts (id, is_primary) VALUES (1, 1)`,
		`CREATE TABLE hdhive_checkin_history (id INTEGER PRIMARY KEY AUTOINCREMENT, account_id INTEGER NOT NULL, checkin_date TEXT NOT NULL, mode TEXT NOT NULL DEFAULT 'normal', status TEXT NOT NULL DEFAULT 'success', message TEXT DEFAULT '', created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP, UNIQUE(account_id, checkin_date), FOREIGN KEY(account_id) REFERENCES hdhive_accounts(id) ON DELETE CASCADE)`,
		`CREATE TABLE emby_restart_history (id INTEGER PRIMARY KEY AUTOINCREMENT, time TEXT NOT NULL, mode TEXT, success INTEGER, detail TEXT)`,
		`INSERT INTO emby_restart_history (time, mode, success, detail) VALUES ('2026-12-01T04:00:00Z', 'auto', 1, 'ok')`,
	}
	for _, ddl := range legacyDDLs {
		if _, err := legacyConn.Exec(ddl); err != nil {
			_ = legacyConn.Close()
			t.Fatalf("seed legacy ddl %q: %v", ddl, err)
		}
	}
	_ = legacyConn.Close()

	mgr, err := Open(ctx, Options{
		DataDir:             dir,
		MediaHubDBPath:      mhPath,
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("Open legacy Stage 3 upgrade failed: %v", err)
	}
	defer mgr.Close()

	st := mgr.Status(ctx)
	if st.MediaHub.SchemaVersion != "0011" || st.Telemetry.SchemaVersion != "0002" {
		t.Fatalf("expected mh=0011 tel=0002 after legacy upgrade, got mh=%q tel=%q", st.MediaHub.SchemaVersion, st.Telemetry.SchemaVersion)
	}
	var qc string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&qc); err != nil || qc != "ok" {
		t.Fatalf("expected PRAGMA quick_check=ok, got %q (err=%v)", qc, err)
	}
	var title string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT title FROM media_requests WHERE tmdb_id = 157336`).Scan(&title); err != nil || title != "Interstellar" {
		t.Fatalf("expected legacy media_requests row preserved, got title=%q err=%v", title, err)
	}
}
