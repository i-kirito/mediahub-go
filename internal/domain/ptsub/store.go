package ptsub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/subscription"
)

type Store struct {
	reader *sql.DB
	writer *sql.DB
	cipher secretCipher
	nowFn  func() time.Time

	schemaMu      sync.Mutex
	schemaEnsured bool
}

func NewStore(reader, writer *sql.DB, secretKey []byte, nowFn func() time.Time) *Store {
	if reader == nil && writer != nil {
		reader = writer
	}
	if writer == nil && reader != nil {
		writer = reader
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Store{
		reader: reader,
		writer: writer,
		cipher: newSecretCipher(secretKey),
		nowFn:  nowFn,
	}
}

func (st *Store) nowText() string {
	return st.nowFn().UTC().Format(time.RFC3339Nano)
}

// EnsureSchema idempotently initializes all PT subscription engine tables and default config row.
func (st *Store) EnsureSchema(ctx context.Context) error {
	if st == nil || st.writer == nil {
		return nil
	}
	st.schemaMu.Lock()
	defer st.schemaMu.Unlock()

	ddls := []string{
		`CREATE TABLE IF NOT EXISTS pt_sites (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			domain TEXT NOT NULL UNIQUE,
			site_url TEXT NOT NULL DEFAULT '',
			adapter_type TEXT NOT NULL DEFAULT 'nexusphp' CHECK(adapter_type IN ('rss_generic', 'nexusphp', 'mteam_v2', 'torznab')),
			rss_url_enc TEXT NOT NULL DEFAULT '',
			cookie_enc TEXT NOT NULL DEFAULT '',
			api_key_enc TEXT NOT NULL DEFAULT '',
			user_agent TEXT NOT NULL DEFAULT '',
			proxy_enabled INTEGER NOT NULL DEFAULT 0,
			rss_enabled INTEGER NOT NULL DEFAULT 1,
			search_enabled INTEGER NOT NULL DEFAULT 1,
			priority INTEGER NOT NULL DEFAULT 100,
			enabled INTEGER NOT NULL DEFAULT 1,
			mp_site_id INTEGER DEFAULT NULL,
			last_rss_at TEXT NOT NULL DEFAULT '',
			last_rss_status TEXT NOT NULL DEFAULT '',
			last_rss_error TEXT NOT NULL DEFAULT '',
			last_rss_count INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_sites_enabled_priority ON pt_sites (enabled DESC, priority ASC, id ASC)`,
		`CREATE TABLE IF NOT EXISTS pt_site_snapshots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			mp_site_id INTEGER NOT NULL UNIQUE,
			name TEXT NOT NULL DEFAULT '',
			domain TEXT NOT NULL DEFAULT '',
			site_url TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			username TEXT NOT NULL DEFAULT '',
			user_level TEXT NOT NULL DEFAULT '',
			upload_bytes INTEGER NOT NULL DEFAULT 0,
			download_bytes INTEGER NOT NULL DEFAULT 0,
			ratio REAL NOT NULL DEFAULT 0,
			ratio_infinite INTEGER NOT NULL DEFAULT 0,
			bonus REAL NOT NULL DEFAULT 0,
			seeding INTEGER NOT NULL DEFAULT 0,
			seeding_size_bytes INTEGER NOT NULL DEFAULT 0,
			leeching INTEGER NOT NULL DEFAULT 0,
			message_unread INTEGER NOT NULL DEFAULT 0,
			join_at TEXT NOT NULL DEFAULT '',
			updated_at_remote TEXT NOT NULL DEFAULT '',
			has_data INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT '',
			synced_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_site_snapshots_domain ON pt_site_snapshots (domain)`,
		`CREATE TABLE IF NOT EXISTS pt_site_icons (
			domain TEXT PRIMARY KEY,
			mp_site_id INTEGER NOT NULL DEFAULT 0,
			mime TEXT NOT NULL,
			data BLOB NOT NULL,
			sha256 TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_site_icons_mp_site_id ON pt_site_icons (mp_site_id) WHERE mp_site_id > 0`,
		`CREATE TABLE IF NOT EXISTS pt_rss_seen (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			site_id INTEGER NOT NULL,
			item_key TEXT NOT NULL,
			first_seen_at TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			UNIQUE(site_id, item_key),
			FOREIGN KEY (site_id) REFERENCES pt_sites(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_rss_seen_site_time ON pt_rss_seen (site_id, first_seen_at DESC)`,
		`CREATE TABLE IF NOT EXISTS pt_dispatch_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			subscription_id INTEGER DEFAULT NULL,
			site_id INTEGER DEFAULT NULL,
			site_name TEXT NOT NULL DEFAULT '',
			torrent_title TEXT NOT NULL DEFAULT '',
			torrent_guid TEXT NOT NULL DEFAULT '',
			info_hash TEXT NOT NULL DEFAULT '',
			size_bytes INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			episode INTEGER NOT NULL DEFAULT 0,
			rule_score INTEGER NOT NULL DEFAULT 0,
			target_client_id INTEGER DEFAULT NULL,
			target_save_path TEXT NOT NULL DEFAULT '',
			dry_run INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'would_push' CHECK(status IN ('would_push', 'pushed', 'skipped_duplicate', 'skipped_in_library', 'skipped_cloud', 'failed')),
			message TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_dispatch_history_created ON pt_dispatch_history (created_at DESC, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_dispatch_history_sub ON pt_dispatch_history (subscription_id, status, dry_run)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_pt_dispatch_pushed_hash ON pt_dispatch_history (info_hash) WHERE dry_run = 0 AND status = 'pushed' AND info_hash <> ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_pt_dispatch_pushed_guid ON pt_dispatch_history (torrent_guid) WHERE dry_run = 0 AND status = 'pushed' AND torrent_guid <> ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_pt_dispatch_pushed_sub_ep ON pt_dispatch_history (subscription_id, season, episode) WHERE dry_run = 0 AND status = 'pushed' AND subscription_id IS NOT NULL AND season > 0 AND episode > 0`,
		`CREATE TABLE IF NOT EXISTS pt_engine_config (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			rss_enabled INTEGER NOT NULL DEFAULT 0,
			rss_interval_minutes INTEGER NOT NULL DEFAULT 15,
			dry_run_default INTEGER NOT NULL DEFAULT 0,
			default_client_id INTEGER DEFAULT NULL,
			default_save_path TEXT NOT NULL DEFAULT '/media/待上传/',
			default_category TEXT NOT NULL DEFAULT '115',
			prefer_free_only INTEGER NOT NULL DEFAULT 0,
			max_push_per_tick INTEGER NOT NULL DEFAULT 10,
			skip_in_library INTEGER NOT NULL DEFAULT 1,
			cloud_first_enabled INTEGER NOT NULL DEFAULT 1,
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
	}
	for _, ddl := range ddls {
		if _, err := st.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("ptsub ensure schema: %w", err)
		}
	}
	if err := st.migrateDispatchHistoryAllowSkippedCloud(ctx); err != nil {
		return err
	}
	if err := st.migrateEngineConfigCloudFirstColumn(ctx); err != nil {
		return err
	}
	postDDLs := []string{
		`INSERT OR IGNORE INTO pt_engine_config (
			id, rss_enabled, rss_interval_minutes, dry_run_default,
			default_client_id, default_save_path, default_category,
			prefer_free_only, max_push_per_tick, skip_in_library, cloud_first_enabled, updated_at
		) VALUES (1, 0, 15, 0, NULL, '/media/待上传/', '115', 0, 10, 1, 1, '')`,
		`UPDATE pt_engine_config SET dry_run_default = 0 WHERE id = 1 AND dry_run_default != 0 AND updated_at = ''`,
	}
	for _, ddl := range postDDLs {
		if _, err := st.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("ptsub ensure schema seed: %w", err)
		}
	}
	st.schemaEnsured = true
	return nil
}

func (st *Store) migrateDispatchHistoryAllowSkippedCloud(ctx context.Context) error {
	var ddl string
	err := st.writer.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'pt_dispatch_history'`).Scan(&ddl)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ptsub inspect pt_dispatch_history schema: %w", err)
	}
	if strings.Contains(ddl, "'skipped_cloud'") {
		return nil
	}

	idxRows, err := st.writer.QueryContext(ctx, `
		SELECT sql FROM sqlite_master
		WHERE tbl_name = 'pt_dispatch_history' AND type IN ('index', 'trigger') AND sql IS NOT NULL
	`)
	if err != nil {
		return fmt.Errorf("ptsub inspect pt_dispatch_history indexes: %w", err)
	}
	var definitions []string
	for idxRows.Next() {
		var def string
		if scanErr := idxRows.Scan(&def); scanErr != nil {
			idxRows.Close()
			return scanErr
		}
		definitions = append(definitions, def)
	}
	if err := idxRows.Err(); err != nil {
		idxRows.Close()
		return err
	}
	if err := idxRows.Close(); err != nil {
		return err
	}

	var seq int64
	_ = st.writer.QueryRowContext(ctx, `SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'pt_dispatch_history'), 0)`).Scan(&seq)

	start := strings.IndexByte(ddl, '(')
	if start < 0 {
		return fmt.Errorf("ptsub pt_dispatch_history invalid ddl")
	}
	newBody := ddl[start:]
	switch {
	case strings.Contains(newBody, "'skipped_in_library', 'failed'"):
		newBody = strings.Replace(newBody, "'skipped_in_library', 'failed'", "'skipped_in_library', 'skipped_cloud', 'failed'", 1)
	case strings.Contains(newBody, "'failed'"):
		newBody = strings.Replace(newBody, "'failed'", "'skipped_cloud', 'failed'", 1)
	default:
		return fmt.Errorf("ptsub pt_dispatch_history unexpected status check constraint")
	}

	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("ptsub begin dispatch history migration tx: %w", err)
	}
	defer tx.Rollback()

	stmts := []string{
		"CREATE TABLE pt_dispatch_history_new " + newBody,
		"INSERT INTO pt_dispatch_history_new SELECT * FROM pt_dispatch_history",
		"DROP TABLE pt_dispatch_history",
		"ALTER TABLE pt_dispatch_history_new RENAME TO pt_dispatch_history",
	}
	for _, s := range append(stmts, definitions...) {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return fmt.Errorf("ptsub migrate pt_dispatch_history: %w", err)
		}
	}
	if seq > 0 {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sqlite_sequence(name, seq)
			SELECT 'pt_dispatch_history', ?
			WHERE NOT EXISTS (SELECT 1 FROM sqlite_sequence WHERE name = 'pt_dispatch_history')
		`, seq); err != nil {
			return fmt.Errorf("ptsub restore pt_dispatch_history sequence: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE sqlite_sequence SET seq = MAX(seq, ?) WHERE name = 'pt_dispatch_history'
		`, seq); err != nil {
			return fmt.Errorf("ptsub update pt_dispatch_history sequence: %w", err)
		}
	}
	return tx.Commit()
}

func (st *Store) migrateEngineConfigCloudFirstColumn(ctx context.Context) error {
	rows, err := st.writer.QueryContext(ctx, `PRAGMA table_info(pt_engine_config)`)
	if err != nil {
		return fmt.Errorf("ptsub inspect pt_engine_config columns: %w", err)
	}
	hasCol := false
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if scanErr := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); scanErr != nil {
			rows.Close()
			return scanErr
		}
		if strings.EqualFold(name, "cloud_first_enabled") {
			hasCol = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if !hasCol {
		if _, err := st.writer.ExecContext(ctx, `ALTER TABLE pt_engine_config ADD COLUMN cloud_first_enabled INTEGER NOT NULL DEFAULT 1`); err != nil {
			return fmt.Errorf("ptsub add cloud_first_enabled column: %w", err)
		}
	}
	return nil
}

func (st *Store) ensureSchemaIfNeeded(ctx context.Context) error {
	st.schemaMu.Lock()
	done := st.schemaEnsured
	st.schemaMu.Unlock()
	if done {
		return nil
	}
	return st.EnsureSchema(ctx)
}

// NormalizeDomain extracts a normalized lowercase host without scheme/path/port.
func NormalizeDomain(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err == nil && u.Hostname() != "" {
		return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	}
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	trimmed = strings.TrimPrefix(trimmed, "https://")
	trimmed = strings.TrimPrefix(trimmed, "http://")
	if idx := strings.IndexAny(trimmed, "/:?#"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	return strings.TrimSuffix(trimmed, ".")
}

func NormalizeAdapterType(raw, domain string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case AdapterRSSGeneric:
		return AdapterRSSGeneric
	case AdapterNexusPHP:
		return AdapterNexusPHP
	case AdapterMTeamV2, "mteam", "m-team":
		return AdapterMTeamV2
	case AdapterTorznab:
		return AdapterTorznab
	}
	d := strings.ToLower(strings.TrimSpace(domain))
	if strings.Contains(d, "m-team.") || strings.Contains(d, "mteam.") {
		return AdapterMTeamV2
	}
	return AdapterNexusPHP
}

// ---------------- Engine Config ----------------

func (st *Store) GetConfig(ctx context.Context) (*EngineConfig, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	var cfg EngineConfig
	var rssEnabled, dryDefault, preferFree, skipLib, cloudFirst int
	var clientID sql.NullInt64
	err := st.reader.QueryRowContext(ctx, `
		SELECT rss_enabled, rss_interval_minutes, dry_run_default, default_client_id,
		       default_save_path, default_category, prefer_free_only, max_push_per_tick,
		       skip_in_library, cloud_first_enabled, updated_at
		FROM pt_engine_config
		WHERE id = 1
	`).Scan(
		&rssEnabled, &cfg.RSSIntervalMinutes, &dryDefault, &clientID,
		&cfg.DefaultSavePath, &cfg.DefaultCategory, &preferFree, &cfg.MaxPushPerTick,
		&skipLib, &cloudFirst, &cfg.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return &EngineConfig{
			RSSEnabled:         false,
			RSSIntervalMinutes: DefaultRSSInterval,
			DryRunDefault:      false,
			DefaultSavePath:    DefaultSavePath,
			DefaultCategory:    DefaultCategory,
			PreferFreeOnly:     false,
			MaxPushPerTick:     DefaultMaxPushTick,
			SkipInLibrary:      true,
			CloudFirstEnabled:  true,
		}, nil
	}
	if err != nil {
		return nil, err
	}
	cfg.RSSEnabled = rssEnabled != 0
	cfg.DryRunDefault = dryDefault != 0
	cfg.PreferFreeOnly = preferFree != 0
	cfg.SkipInLibrary = skipLib != 0
	cfg.CloudFirstEnabled = cloudFirst != 0
	if clientID.Valid && clientID.Int64 > 0 {
		v := clientID.Int64
		cfg.DefaultClientID = &v
	}
	if cfg.RSSIntervalMinutes <= 0 {
		cfg.RSSIntervalMinutes = DefaultRSSInterval
	}
	if strings.TrimSpace(cfg.DefaultSavePath) == "" {
		cfg.DefaultSavePath = DefaultSavePath
	}
	if strings.TrimSpace(cfg.DefaultCategory) == "" {
		cfg.DefaultCategory = DefaultCategory
	}
	if cfg.MaxPushPerTick <= 0 {
		cfg.MaxPushPerTick = DefaultMaxPushTick
	}
	return &cfg, nil
}

func (st *Store) UpdateConfig(ctx context.Context, cfg EngineConfig) (*EngineConfig, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	if cfg.RSSIntervalMinutes < 1 {
		cfg.RSSIntervalMinutes = DefaultRSSInterval
	}
	if cfg.RSSIntervalMinutes > 1440 {
		cfg.RSSIntervalMinutes = 1440
	}
	if strings.TrimSpace(cfg.DefaultSavePath) == "" {
		cfg.DefaultSavePath = DefaultSavePath
	}
	if strings.TrimSpace(cfg.DefaultCategory) == "" {
		cfg.DefaultCategory = DefaultCategory
	}
	if cfg.MaxPushPerTick < 1 {
		cfg.MaxPushPerTick = DefaultMaxPushTick
	}
	if cfg.MaxPushPerTick > 200 {
		cfg.MaxPushPerTick = 200
	}
	var clientID any
	if cfg.DefaultClientID != nil && *cfg.DefaultClientID > 0 {
		clientID = *cfg.DefaultClientID
	}
	now := st.nowText()
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO pt_engine_config (
			id, rss_enabled, rss_interval_minutes, dry_run_default, default_client_id,
			default_save_path, default_category, prefer_free_only, max_push_per_tick,
			skip_in_library, cloud_first_enabled, updated_at
		) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			rss_enabled = excluded.rss_enabled,
			rss_interval_minutes = excluded.rss_interval_minutes,
			dry_run_default = excluded.dry_run_default,
			default_client_id = excluded.default_client_id,
			default_save_path = excluded.default_save_path,
			default_category = excluded.default_category,
			prefer_free_only = excluded.prefer_free_only,
			max_push_per_tick = excluded.max_push_per_tick,
			skip_in_library = excluded.skip_in_library,
			cloud_first_enabled = excluded.cloud_first_enabled,
			updated_at = excluded.updated_at
	`,
		boolToInt(cfg.RSSEnabled), cfg.RSSIntervalMinutes, boolToInt(cfg.DryRunDefault), clientID,
		strings.TrimSpace(cfg.DefaultSavePath), strings.TrimSpace(cfg.DefaultCategory),
		boolToInt(cfg.PreferFreeOnly), cfg.MaxPushPerTick, boolToInt(cfg.SkipInLibrary),
		boolToInt(cfg.CloudFirstEnabled), now,
	)
	if err != nil {
		return nil, err
	}
	return st.GetConfig(ctx)
}

// ---------------- PT Sites ----------------

type rowScanner interface {
	Scan(dest ...any) error
}

func (st *Store) scanSite(row rowScanner) (PTSite, error) {
	var s PTSite
	var rssEnc, cookieEnc, apiKeyEnc string
	var proxyInt, rssInt, searchInt, enabledInt int
	var mpID sql.NullInt64
	err := row.Scan(
		&s.ID, &s.Name, &s.Domain, &s.SiteURL, &s.AdapterType,
		&rssEnc, &cookieEnc, &apiKeyEnc, &s.UserAgent,
		&proxyInt, &rssInt, &searchInt, &s.Priority, &enabledInt, &mpID,
		&s.LastRSSAt, &s.LastRSSStatus, &s.LastRSSError, &s.LastRSSCount,
		&s.CreatedAt, &s.UpdatedAt,
	)
	if err != nil {
		return s, err
	}
	s.ProxyEnabled = proxyInt != 0
	s.RSSEnabled = rssInt != 0
	s.SearchEnabled = searchInt != 0
	s.Enabled = enabledInt != 0
	if mpID.Valid && mpID.Int64 > 0 {
		v := mpID.Int64
		s.MPSiteID = &v
	}
	s.rawRSSURLEnc = rssEnc
	s.rawCookieEnc = cookieEnc
	s.rawAPIKeyEnc = apiKeyEnc
	if strings.TrimSpace(rssEnc) != "" {
		if plain, ok := st.cipher.decrypt(rssEnc); ok {
			s.RSSURL = plain
		} else {
			s.rssURLDecryptErr = true
		}
	}
	if strings.TrimSpace(cookieEnc) != "" {
		if plain, ok := st.cipher.decrypt(cookieEnc); ok {
			s.Cookie = plain
		} else {
			s.cookieDecryptErr = true
		}
	}
	if strings.TrimSpace(apiKeyEnc) != "" {
		if plain, ok := st.cipher.decrypt(apiKeyEnc); ok {
			s.APIKey = plain
		} else {
			s.apiKeyDecryptErr = true
		}
	}
	return s, nil
}

const siteSelectCols = `
	id, name, domain, site_url, adapter_type,
	rss_url_enc, cookie_enc, api_key_enc, user_agent,
	proxy_enabled, rss_enabled, search_enabled, priority, enabled, mp_site_id,
	last_rss_at, last_rss_status, last_rss_error, last_rss_count,
	created_at, updated_at
`

func (st *Store) ListSites(ctx context.Context) ([]PTSite, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `SELECT `+siteSelectCols+` FROM pt_sites ORDER BY enabled DESC, priority ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PTSite, 0)
	for rows.Next() {
		s, err := st.scanSite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func (st *Store) GetSite(ctx context.Context, id int64) (*PTSite, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	row := st.reader.QueryRowContext(ctx, `SELECT `+siteSelectCols+` FROM pt_sites WHERE id = ?`, id)
	s, err := st.scanSite(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (st *Store) GetSiteByDomain(ctx context.Context, domain string) (*PTSite, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	norm := NormalizeDomain(domain)
	if norm == "" {
		return nil, ErrNotFound
	}
	row := st.reader.QueryRowContext(ctx, `SELECT `+siteSelectCols+` FROM pt_sites WHERE domain = ?`, norm)
	s, err := st.scanSite(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (st *Store) CreateSite(ctx context.Context, site PTSite) (*PTSite, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	rssEnc, err := st.cipher.encrypt(strings.TrimSpace(site.RSSURL))
	if err != nil {
		return nil, err
	}
	cookieEnc, err := st.cipher.encrypt(strings.TrimSpace(site.Cookie))
	if err != nil {
		return nil, err
	}
	apiKeyEnc, err := st.cipher.encrypt(strings.TrimSpace(site.APIKey))
	if err != nil {
		return nil, err
	}
	var mpID any
	if site.MPSiteID != nil && *site.MPSiteID > 0 {
		mpID = *site.MPSiteID
	}
	now := st.nowText()
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO pt_sites (
			name, domain, site_url, adapter_type,
			rss_url_enc, cookie_enc, api_key_enc, user_agent,
			proxy_enabled, rss_enabled, search_enabled, priority, enabled, mp_site_id,
			last_rss_at, last_rss_status, last_rss_error, last_rss_count,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '', 0, ?, ?)
	`,
		site.Name, site.Domain, site.SiteURL, site.AdapterType,
		rssEnc, cookieEnc, apiKeyEnc, site.UserAgent,
		boolToInt(site.ProxyEnabled), boolToInt(site.RSSEnabled), boolToInt(site.SearchEnabled),
		site.Priority, boolToInt(site.Enabled), mpID, now, now,
	)
	if err != nil {
		if isUniqueErr(err) {
			return nil, fmt.Errorf("%w: 域名 %s 已存在", ErrDuplicate, site.Domain)
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return st.GetSite(ctx, id)
}

func (st *Store) resolveEncColumn(plain, rawEnc string) (string, error) {
	if strings.TrimSpace(rawEnc) != "" {
		return rawEnc, nil
	}
	if trimmed := strings.TrimSpace(plain); trimmed != "" {
		return st.cipher.encrypt(trimmed)
	}
	return "", nil
}

func (st *Store) UpdateSite(ctx context.Context, id int64, site PTSite) (*PTSite, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	rssEnc, err := st.resolveEncColumn(site.RSSURL, site.rawRSSURLEnc)
	if err != nil {
		return nil, err
	}
	cookieEnc, err := st.resolveEncColumn(site.Cookie, site.rawCookieEnc)
	if err != nil {
		return nil, err
	}
	apiKeyEnc, err := st.resolveEncColumn(site.APIKey, site.rawAPIKeyEnc)
	if err != nil {
		return nil, err
	}
	var mpID any
	if site.MPSiteID != nil && *site.MPSiteID > 0 {
		mpID = *site.MPSiteID
	}
	now := st.nowText()
	res, err := st.writer.ExecContext(ctx, `
		UPDATE pt_sites
		SET name = ?, domain = ?, site_url = ?, adapter_type = ?,
		    rss_url_enc = ?, cookie_enc = ?, api_key_enc = ?, user_agent = ?,
		    proxy_enabled = ?, rss_enabled = ?, search_enabled = ?,
		    priority = ?, enabled = ?, mp_site_id = ?, updated_at = ?
		WHERE id = ?
	`,
		site.Name, site.Domain, site.SiteURL, site.AdapterType,
		rssEnc, cookieEnc, apiKeyEnc, site.UserAgent,
		boolToInt(site.ProxyEnabled), boolToInt(site.RSSEnabled), boolToInt(site.SearchEnabled),
		site.Priority, boolToInt(site.Enabled), mpID, now, id,
	)
	if err != nil {
		if isUniqueErr(err) {
			return nil, fmt.Errorf("%w: 域名 %s 已存在", ErrDuplicate, site.Domain)
		}
		return nil, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return nil, ErrNotFound
	}
	return st.GetSite(ctx, id)
}

func (st *Store) DeleteSite(ctx context.Context, id int64) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	res, err := st.writer.ExecContext(ctx, `DELETE FROM pt_sites WHERE id = ?`, id)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return ErrNotFound
	}
	return nil
}

func (st *Store) UpdateSiteRSSStatus(ctx context.Context, siteID int64, status, errMsg string, count int) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	now := st.nowText()
	_, err := st.writer.ExecContext(ctx, `
		UPDATE pt_sites
		SET last_rss_at = ?, last_rss_status = ?, last_rss_error = ?, last_rss_count = ?, updated_at = ?
		WHERE id = ?
	`, now, status, errMsg, count, now, siteID)
	return err
}

// ---------------- RSS Seen ----------------

func (st *Store) IsRSSSeen(ctx context.Context, siteID int64, itemKey string) (bool, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return false, err
	}
	if siteID <= 0 || strings.TrimSpace(itemKey) == "" {
		return false, nil
	}
	var c int
	err := st.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM pt_rss_seen WHERE site_id = ? AND item_key = ?`, siteID, itemKey).Scan(&c)
	return c > 0, err
}

func (st *Store) MarkRSSSeen(ctx context.Context, siteID int64, itemKey, title string) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	if siteID <= 0 || strings.TrimSpace(itemKey) == "" {
		return nil
	}
	_, err := st.writer.ExecContext(ctx, `
		INSERT OR IGNORE INTO pt_rss_seen (site_id, item_key, first_seen_at, title)
		VALUES (?, ?, ?, ?)
	`, siteID, itemKey, st.nowText(), strings.TrimSpace(title))
	return err
}

// ---------------- Dispatch History & Push Dedupe ----------------

// IsDuplicatePush checks whether an equivalent torrent or subscription episode has already been pushed (dry_run=0, status='pushed').
func (st *Store) IsDuplicatePush(ctx context.Context, subID *int64, infoHash, guid string, season, episode int) (bool, string, error) {
	return st.IsDuplicatePushWithOptions(ctx, subID, infoHash, guid, season, episode, false)
}

// IsDuplicatePushWithOptions checks whether an equivalent torrent or subscription episode has already been pushed (dry_run=0, status='pushed').
// When allowUpgrade is true, info_hash and torrent_guid deduplication still apply, while the (subscription_id, season, episode) check is bypassed to permit wash upgrades.
func (st *Store) IsDuplicatePushWithOptions(ctx context.Context, subID *int64, infoHash, guid string, season, episode int, allowUpgrade bool) (bool, string, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return false, "", err
	}
	ih := CanonicalizeInfoHash(infoHash)
	if ih != "" {
		var id int64
		err := st.reader.QueryRowContext(ctx, `
			SELECT id FROM pt_dispatch_history
			WHERE dry_run = 0 AND status = 'pushed' AND info_hash = ?
			LIMIT 1
		`, ih).Scan(&id)
		if err == nil {
			return true, fmt.Sprintf("info_hash 已推送 (#%d)", id), nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, "", err
		}
	}
	g := sanitizeGUID(guid)
	if g != "" {
		var id int64
		err := st.reader.QueryRowContext(ctx, `
			SELECT id FROM pt_dispatch_history
			WHERE dry_run = 0 AND status = 'pushed' AND torrent_guid = ?
			LIMIT 1
		`, g).Scan(&id)
		if err == nil {
			return true, fmt.Sprintf("torrent_guid 已推送 (#%d)", id), nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, "", err
		}
	}
	if !allowUpgrade && subID != nil && *subID > 0 {
		var id int64
		err := st.reader.QueryRowContext(ctx, `
			SELECT id FROM pt_dispatch_history
			WHERE dry_run = 0 AND status = 'pushed' AND subscription_id = ? AND season = ? AND episode = ?
			LIMIT 1
		`, *subID, season, episode).Scan(&id)
		if err == nil {
			if season > 0 && episode > 0 {
				return true, fmt.Sprintf("订阅 #%d S%02dE%02d 已推送 (#%d)", *subID, season, episode, id), nil
			}
			if season > 0 {
				return true, fmt.Sprintf("订阅 #%d 第 %d 季全季包已推送 (#%d)", *subID, season, id), nil
			}
			return true, fmt.Sprintf("订阅 #%d 已推送 (#%d)", *subID, id), nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, "", err
		}
	}
	return false, "", nil
}

func (st *Store) RecordDispatch(ctx context.Context, item DispatchHistoryItem) (DispatchHistoryItem, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return item, err
	}
	item.TorrentGUID = sanitizeGUID(item.TorrentGUID)
	item.InfoHash = CanonicalizeInfoHash(item.InfoHash)
	if item.CreatedAt == "" {
		item.CreatedAt = st.nowText()
	}
	var subID, siteID, clientID any
	if item.SubscriptionID != nil && *item.SubscriptionID > 0 {
		subID = *item.SubscriptionID
	}
	if item.SiteID != nil && *item.SiteID > 0 {
		siteID = *item.SiteID
	}
	if item.TargetClientID != nil && *item.TargetClientID > 0 {
		clientID = *item.TargetClientID
	}

	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO pt_dispatch_history (
			subscription_id, site_id, site_name, torrent_title, torrent_guid, info_hash,
			size_bytes, season, episode, rule_score, target_client_id, target_save_path,
			dry_run, status, message, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		subID, siteID, item.SiteName, item.TorrentTitle, item.TorrentGUID, item.InfoHash,
		item.SizeBytes, item.Season, item.Episode, item.RuleScore, clientID, item.TargetSavePath,
		boolToInt(item.DryRun), item.Status, item.Message, item.CreatedAt,
	)
	if err != nil {
		return item, err
	}
	id, _ := res.LastInsertId()
	item.ID = id
	return item, nil
}

func (st *Store) ListDispatchHistory(ctx context.Context, f HistoryFilter) (*HistoryListResult, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize <= 0 {
		f.PageSize = 30
	}
	if f.PageSize > 200 {
		f.PageSize = 200
	}

	where := make([]string, 0, 4)
	args := make([]any, 0, 6)
	if s := strings.TrimSpace(f.Status); s != "" {
		where = append(where, "status = ?")
		args = append(args, s)
	}
	if f.DryRun != nil {
		where = append(where, "dry_run = ?")
		args = append(args, boolToInt(*f.DryRun))
	}
	if f.SiteID > 0 {
		where = append(where, "site_id = ?")
		args = append(args, f.SiteID)
	}
	if f.SubscriptionID > 0 {
		where = append(where, "subscription_id = ?")
		args = append(args, f.SubscriptionID)
	}
	clause := ""
	if len(where) > 0 {
		clause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := st.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM pt_dispatch_history`+clause, args...).Scan(&total); err != nil {
		return nil, err
	}

	offset := (f.Page - 1) * f.PageSize
	qArgs := append(append([]any{}, args...), f.PageSize, offset)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, subscription_id, site_id, site_name, torrent_title, torrent_guid, info_hash,
		       size_bytes, season, episode, rule_score, target_client_id, target_save_path,
		       dry_run, status, message, created_at
		FROM pt_dispatch_history`+clause+`
		ORDER BY id DESC
		LIMIT ? OFFSET ?
	`, qArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]DispatchHistoryItem, 0)
	for rows.Next() {
		var it DispatchHistoryItem
		var subID, siteID, clientID sql.NullInt64
		var dryInt int
		if err := rows.Scan(
			&it.ID, &subID, &siteID, &it.SiteName, &it.TorrentTitle, &it.TorrentGUID, &it.InfoHash,
			&it.SizeBytes, &it.Season, &it.Episode, &it.RuleScore, &clientID, &it.TargetSavePath,
			&dryInt, &it.Status, &it.Message, &it.CreatedAt,
		); err != nil {
			return nil, err
		}
		it.DryRun = dryInt != 0
		if subID.Valid && subID.Int64 > 0 {
			v := subID.Int64
			it.SubscriptionID = &v
		}
		if siteID.Valid && siteID.Int64 > 0 {
			v := siteID.Int64
			it.SiteID = &v
		}
		if clientID.Valid && clientID.Int64 > 0 {
			v := clientID.Int64
			it.TargetClientID = &v
		}
		items = append(items, it)
	}
	return &HistoryListResult{
		Items:    items,
		Total:    total,
		Page:     f.Page,
		PageSize: f.PageSize,
	}, rows.Err()
}

// ListActivePushedDispatches returns pushed non-dry-run PT dispatches bound to subscriptions.
func (st *Store) ListActivePushedDispatches(ctx context.Context) ([]subscription.PTActiveDispatch, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, subscription_id, COALESCE(target_client_id, 0), site_name, torrent_title,
		       torrent_guid, info_hash, season, episode, created_at
		FROM pt_dispatch_history
		WHERE dry_run = 0 AND status = 'pushed' AND subscription_id IS NOT NULL AND info_hash <> ''
		ORDER BY id DESC
		LIMIT 500
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]subscription.PTActiveDispatch, 0)
	for rows.Next() {
		var d subscription.PTActiveDispatch
		var createdRaw string
		if sErr := rows.Scan(&d.ID, &d.SubscriptionID, &d.ClientID, &d.SiteName, &d.TorrentTitle,
			&d.TorrentGUID, &d.InfoHash, &d.Season, &d.Episode, &createdRaw); sErr != nil {
			return nil, sErr
		}
		if t, tErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(createdRaw)); tErr == nil {
			d.CreatedAt = t.UTC()
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// MarkDispatchReplaced transitions a pushed PT dispatch to status='failed' with a clear
// replacement prefix, safely releasing idx_pt_dispatch_pushed_* partial unique indexes
// without violating pt_dispatch_history CHECK(status IN (...)).
func (st *Store) MarkDispatchReplaced(ctx context.Context, subscriptionID int64, infoHash, reason string) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	ih := CanonicalizeInfoHash(infoHash)
	if ih == "" {
		return nil
	}
	msg := "[订阅助手已清理替换]"
	if r := strings.TrimSpace(reason); r != "" {
		msg += " " + r
	}
	if subscriptionID > 0 {
		_, err := st.writer.ExecContext(ctx, `
			UPDATE pt_dispatch_history
			SET status = 'failed', message = ?
			WHERE dry_run = 0 AND status = 'pushed' AND subscription_id = ? AND info_hash = ?
		`, msg, subscriptionID, ih)
		return err
	}
	_, err := st.writer.ExecContext(ctx, `
		UPDATE pt_dispatch_history
		SET status = 'failed', message = ?
		WHERE dry_run = 0 AND status = 'pushed' AND info_hash = ?
	`, msg, ih)
	return err
}

// BatchLatestUploadJobsByInfoHashes loads the latest upload115_jobs row per lowercase info_hash
// in a single batch query (avoiding N+1) when no live lookup adapter is injected.
func (st *Store) BatchLatestUploadJobsByInfoHashes(ctx context.Context, hashes []string) (map[string]UploadJobSummary, error) {
	out := make(map[string]UploadJobSummary)
	if st == nil || st.reader == nil || len(hashes) == 0 {
		return out, nil
	}
	seen := make(map[string]struct{}, len(hashes))
	args := make([]any, 0, len(hashes))
	placeholders := make([]string, 0, len(hashes))
	for _, h := range hashes {
		norm := strings.ToLower(strings.TrimSpace(h))
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		args = append(args, norm)
		placeholders = append(placeholders, "?")
	}
	if len(args) == 0 {
		return out, nil
	}

	query := `
		SELECT id, LOWER(info_hash), status, upload_mode,
		       uploaded_bytes, total_bytes, speed_bps,
		       file_count, completed_files, current_file,
		       target_path, error_message, duration_ms, finished_at
		FROM upload115_jobs
		WHERE id IN (
			SELECT MAX(id)
			FROM upload115_jobs
			WHERE LOWER(info_hash) IN (` + strings.Join(placeholders, ",") + `)
			GROUP BY LOWER(info_hash)
		)
	`
	rows, err := st.reader.QueryContext(ctx, query, args...)
	if err != nil {
		// Gracefully degrade if upload115_jobs table has not been migrated in isolated test DBs.
		return out, nil
	}
	defer rows.Close()

	for rows.Next() {
		var (
			sum  UploadJobSummary
			hash string
		)
		if scanErr := rows.Scan(
			&sum.ID, &hash, &sum.Status, &sum.UploadMode,
			&sum.UploadedBytes, &sum.TotalBytes, &sum.SpeedBPS,
			&sum.FileCount, &sum.CompletedFiles, &sum.CurrentFile,
			&sum.TargetPath, &sum.ErrorMessage, &sum.DurationMS, &sum.FinishedAt,
		); scanErr != nil {
			return out, scanErr
		}
		if sum.Status == "completed" {
			sum.ProgressPercent = 100
		} else if sum.TotalBytes > 0 {
			pct := float64(sum.UploadedBytes) / float64(sum.TotalBytes) * 100
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			sum.ProgressPercent = float64(int64(pct*100+0.5)) / 100
		} else if sum.FileCount > 0 {
			pct := float64(sum.CompletedFiles) / float64(sum.FileCount) * 100
			if pct < 0 {
				pct = 0
			}
			if pct > 100 {
				pct = 100
			}
			sum.ProgressPercent = float64(int64(pct*100+0.5)) / 100
		}
		if sum.Status == "uploading" && sum.SpeedBPS > 0 && sum.TotalBytes > sum.UploadedBytes {
			eta := (sum.TotalBytes - sum.UploadedBytes) / sum.SpeedBPS
			if eta == 0 {
				eta = 1
			}
			sum.ETASeconds = eta
		}
		out[strings.ToLower(strings.TrimSpace(hash))] = sum
	}
	return out, rows.Err()
}

// ---------------- MoviePilot Site Snapshots ----------------

func (st *Store) UpsertSiteSnapshots(ctx context.Context, snaps []PTSiteSnapshot) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := st.nowText()
	for _, sn := range snaps {
		syncedAt := sn.SyncedAt
		if syncedAt == "" {
			syncedAt = now
		}
		_, err := tx.ExecContext(ctx, `
			INSERT INTO pt_site_snapshots (
				mp_site_id, name, domain, site_url, enabled,
				username, user_level, upload_bytes, download_bytes,
				ratio, ratio_infinite, bonus, seeding, seeding_size_bytes,
				leeching, message_unread, join_at, updated_at_remote,
				has_data, error, synced_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(mp_site_id) DO UPDATE SET
				name = excluded.name,
				domain = excluded.domain,
				site_url = excluded.site_url,
				enabled = excluded.enabled,
				username = excluded.username,
				user_level = excluded.user_level,
				upload_bytes = excluded.upload_bytes,
				download_bytes = excluded.download_bytes,
				ratio = excluded.ratio,
				ratio_infinite = excluded.ratio_infinite,
				bonus = excluded.bonus,
				seeding = excluded.seeding,
				seeding_size_bytes = excluded.seeding_size_bytes,
				leeching = excluded.leeching,
				message_unread = excluded.message_unread,
				join_at = excluded.join_at,
				updated_at_remote = excluded.updated_at_remote,
				has_data = excluded.has_data,
				error = excluded.error,
				synced_at = excluded.synced_at
		`,
			sn.MPSiteID, sn.Name, NormalizeDomain(sn.Domain), sn.SiteURL, boolToInt(sn.Enabled),
			sn.Username, sn.UserLevel, sn.UploadBytes, sn.DownloadBytes,
			sn.Ratio, boolToInt(sn.RatioInfinite), sn.Bonus, sn.Seeding, sn.SeedingSizeBytes,
			sn.Leeching, sn.MessageUnread, sn.JoinAt, sn.UpdatedAtRemote,
			boolToInt(sn.HasData), sn.Error, syncedAt,
		)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (st *Store) ListSiteSnapshots(ctx context.Context) ([]PTSiteSnapshot, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, mp_site_id, name, domain, site_url, enabled,
		       username, user_level, upload_bytes, download_bytes,
		       ratio, ratio_infinite, bonus, seeding, seeding_size_bytes,
		       leeching, message_unread, join_at, updated_at_remote,
		       has_data, error, synced_at
		FROM pt_site_snapshots
		ORDER BY enabled DESC, upload_bytes DESC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]PTSiteSnapshot, 0)
	for rows.Next() {
		var sn PTSiteSnapshot
		var enabledInt, ratioInfInt, hasDataInt int
		if err := rows.Scan(
			&sn.ID, &sn.MPSiteID, &sn.Name, &sn.Domain, &sn.SiteURL, &enabledInt,
			&sn.Username, &sn.UserLevel, &sn.UploadBytes, &sn.DownloadBytes,
			&sn.Ratio, &ratioInfInt, &sn.Bonus, &sn.Seeding, &sn.SeedingSizeBytes,
			&sn.Leeching, &sn.MessageUnread, &sn.JoinAt, &sn.UpdatedAtRemote,
			&hasDataInt, &sn.Error, &sn.SyncedAt,
		); err != nil {
			return nil, err
		}
		sn.Enabled = enabledInt != 0
		sn.RatioInfinite = ratioInfInt != 0
		sn.HasData = hasDataInt != 0
		out = append(out, sn)
	}
	return out, rows.Err()
}

// ---------------- PT Site Icons ----------------

func (st *Store) UpsertSiteIcon(ctx context.Context, icon PTSiteIcon) error {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return err
	}
	domain := NormalizeDomain(icon.Domain)
	if domain == "" || len(icon.Data) == 0 || strings.TrimSpace(icon.MIME) == "" || strings.TrimSpace(icon.SHA256) == "" {
		return fmt.Errorf("%w: invalid site icon payload", ErrInvalidArgument)
	}
	updatedAt := strings.TrimSpace(icon.UpdatedAt)
	if updatedAt == "" {
		updatedAt = st.nowText()
	}
	_, err := st.writer.ExecContext(ctx, `
		INSERT INTO pt_site_icons (domain, mp_site_id, mime, data, sha256, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(domain) DO UPDATE SET
			mp_site_id = excluded.mp_site_id,
			mime = excluded.mime,
			data = excluded.data,
			sha256 = excluded.sha256,
			updated_at = excluded.updated_at
	`, domain, icon.MPSiteID, strings.TrimSpace(icon.MIME), icon.Data, strings.TrimSpace(icon.SHA256), updatedAt)
	return err
}

func (st *Store) GetSiteIconByDomain(ctx context.Context, domain string) (*PTSiteIcon, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	norm := NormalizeDomain(domain)
	if norm == "" {
		return nil, ErrNotFound
	}
	var icon PTSiteIcon
	err := st.reader.QueryRowContext(ctx, `
		SELECT domain, mp_site_id, mime, data, sha256, updated_at
		FROM pt_site_icons
		WHERE domain = ?
	`, norm).Scan(&icon.Domain, &icon.MPSiteID, &icon.MIME, &icon.Data, &icon.SHA256, &icon.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &icon, nil
}

func (st *Store) GetSiteIconByMPSiteID(ctx context.Context, mpSiteID int64) (*PTSiteIcon, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	if mpSiteID <= 0 {
		return nil, ErrNotFound
	}
	var icon PTSiteIcon
	err := st.reader.QueryRowContext(ctx, `
		SELECT domain, mp_site_id, mime, data, sha256, updated_at
		FROM pt_site_icons
		WHERE mp_site_id = ?
		ORDER BY updated_at DESC
		LIMIT 1
	`, mpSiteID).Scan(&icon.Domain, &icon.MPSiteID, &icon.MIME, &icon.Data, &icon.SHA256, &icon.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &icon, nil
}

func (st *Store) ListSiteIconMeta(ctx context.Context) ([]PTSiteIconMeta, error) {
	if err := st.ensureSchemaIfNeeded(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT domain, mp_site_id, mime, sha256, updated_at
		FROM pt_site_icons
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PTSiteIconMeta, 0)
	for rows.Next() {
		var m PTSiteIconMeta
		if err := rows.Scan(&m.Domain, &m.MPSiteID, &m.MIME, &m.SHA256, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func isUniqueErr(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "unique constraint") || strings.Contains(m, "constraint failed")
}
