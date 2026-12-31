package subscription

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Store encapsulates SQLite persistence for the Subscription Center.
type Store struct {
	reader *sql.DB
	writer *sql.DB
	nowFn  func() time.Time
}

// NewStore creates a Store backed by separate reader and writer pools.
func NewStore(reader, writer *sql.DB, nowFn func() time.Time) *Store {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	if reader == nil {
		reader = writer
	}
	return &Store{
		reader: reader,
		writer: writer,
		nowFn:  nowFn,
	}
}

func (st *Store) nowText() string {
	return st.nowFn().UTC().Format(time.RFC3339Nano)
}

// EnsureSchema idempotently creates the 5 Phase 1A tables, indexes, 2 preset
// rule templates (only when table is empty), and the singleton popular config.
func (st *Store) EnsureSchema(ctx context.Context) error {
	if st == nil || st.writer == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS subscription_rule_templates (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			description TEXT NOT NULL DEFAULT '',
			is_default INTEGER NOT NULL DEFAULT 0,
			media_type TEXT NOT NULL DEFAULT 'all' CHECK(media_type IN ('all', 'movie', 'tv')),
			rule_config_json TEXT NOT NULL DEFAULT '{}',
			include_regex TEXT NOT NULL DEFAULT '',
			exclude_regex TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_subscription_rule_templates_default
			ON subscription_rule_templates (is_default DESC, id ASC)`,
		`CREATE TABLE IF NOT EXISTS content_subscriptions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			title TEXT NOT NULL,
			original_title TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT 'movie' CHECK(media_type IN ('movie', 'tv')),
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			imdb_id TEXT NOT NULL DEFAULT '',
			year INTEGER NOT NULL DEFAULT 0,
			poster_path TEXT NOT NULL DEFAULT '',
			overview TEXT NOT NULL DEFAULT '',
			season INTEGER NOT NULL DEFAULT 0,
			start_episode INTEGER NOT NULL DEFAULT 0,
			total_episodes INTEGER NOT NULL DEFAULT 0,
			downloaded_episodes_json TEXT NOT NULL DEFAULT '[]',
			rule_template_id INTEGER DEFAULT NULL,
			include_regex TEXT NOT NULL DEFAULT '',
			exclude_regex TEXT NOT NULL DEFAULT '',
			rule_config_json TEXT NOT NULL DEFAULT '{}',
			save_dir_override TEXT NOT NULL DEFAULT '',
			source_tag TEXT NOT NULL DEFAULT 'manual' CHECK(source_tag IN ('manual', 'popular', 'mp_import', 'request', 'gap_autofill', 'fbz_subscription')),
			external_ref TEXT NOT NULL DEFAULT '',
			next_check_at TEXT NOT NULL DEFAULT '',
			last_provider TEXT NOT NULL DEFAULT '',
			requester_name TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active', 'paused', 'wash_pending', 'completed')),
			last_checked_at TEXT NOT NULL DEFAULT '',
			last_matched_at TEXT NOT NULL DEFAULT '',
			last_error TEXT NOT NULL DEFAULT '',
			match_count INTEGER NOT NULL DEFAULT 0,
			fail_count INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_content_subscriptions_tmdb_unique
			ON content_subscriptions (media_type, tmdb_id, season)
			WHERE tmdb_id > 0`,
		`CREATE INDEX IF NOT EXISTS idx_content_subscriptions_filter
			ON content_subscriptions (media_type, status, enabled, updated_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_content_subscriptions_source
			ON content_subscriptions (source_tag, updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS popular_subscription_configs (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			enabled INTEGER NOT NULL DEFAULT 0,
			cron_expr TEXT NOT NULL DEFAULT '0 */6 * * *',
			interval_minutes INTEGER NOT NULL DEFAULT 360,
			dry_run_default INTEGER NOT NULL DEFAULT 0,
			max_add_per_run INTEGER NOT NULL DEFAULT 10,
			default_movie_template_id INTEGER DEFAULT NULL,
			default_tv_template_id INTEGER DEFAULT NULL,
			skip_in_library INTEGER NOT NULL DEFAULT 1,
			skip_existing_subscription INTEGER NOT NULL DEFAULT 1,
			sources_json TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS popular_subscription_runs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			trigger_mode TEXT NOT NULL DEFAULT 'manual',
			dry_run INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'running',
			fetched_count INTEGER NOT NULL DEFAULT 0,
			added_count INTEGER NOT NULL DEFAULT 0,
			would_add_count INTEGER NOT NULL DEFAULT 0,
			skipped_library_count INTEGER NOT NULL DEFAULT 0,
			skipped_existing_count INTEGER NOT NULL DEFAULT 0,
			filtered_count INTEGER NOT NULL DEFAULT 0,
			failed_count INTEGER NOT NULL DEFAULT 0,
			error_message TEXT NOT NULL DEFAULT '',
			source_keys_json TEXT NOT NULL DEFAULT '[]',
			source_names_json TEXT NOT NULL DEFAULT '[]',
			started_at TEXT NOT NULL DEFAULT '',
			finished_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_popular_subscription_runs_started
			ON popular_subscription_runs (started_at DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS popular_subscription_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id INTEGER NOT NULL,
			source TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT 'movie',
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			title TEXT NOT NULL DEFAULT '',
			year INTEGER NOT NULL DEFAULT 0,
			rating REAL NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			decision TEXT NOT NULL DEFAULT 'filtered',
			reason TEXT NOT NULL DEFAULT '',
			subscription_id INTEGER DEFAULT NULL,
			created_at TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (run_id) REFERENCES popular_subscription_runs(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_popular_subscription_items_run
			ON popular_subscription_items (run_id, id ASC)`,
	}

	for _, stmt := range stmts {
		if _, err := st.writer.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("subscription schema exec: %w", err)
		}
	}

	if err := st.ensurePopularRunSourcesColumns(ctx); err != nil {
		return err
	}

	if err := st.ensureAutomationSchema(ctx); err != nil {
		return err
	}

	if err := st.seedPresetTemplatesIfEmpty(ctx); err != nil {
		return err
	}
	if err := st.ensurePopularConfigRow(ctx); err != nil {
		return err
	}
	if err := st.migrateLegacyPopularSources(ctx); err != nil {
		return err
	}
	return nil
}

// DefaultPresetRuleTemplates returns the 2 built-in clean-room preset templates.
func DefaultPresetRuleTemplates() []RuleTemplate {
	defaultHQCfg := RuleConfig{
		Resolutions:        []string{"2160p", "4K", "1080p"},
		HDRPreferred:       []string{"DoVi", "Dolby Vision", "HDR10+", "HDR"},
		CodecsPreferred:    []string{"HEVC", "H265", "x265", "REMUX", "BluRay"},
		MustExclude:        append([]string(nil), DefaultExcludeKeywords...),
		AllowSingleISO:     boolPtr(true),
		BlockDiscFragments: boolPtr(true),
	}
	tvAnimeCfg := RuleConfig{
		Resolutions:        []string{"2160p", "4K", "1080p"},
		CodecsPreferred:    []string{"HEVC", "H265", "x265", "WEB-DL", "BluRay"},
		MustInclude:        []string{},
		MustExclude:        append([]string(nil), DefaultExcludeKeywords...),
		IncludeRegex:       `(?i)(1080p|2160p|4k|中字|简繁|双语|简体|繁体|chs|cht|sub)`,
		AllowSingleISO:     boolPtr(true),
		BlockDiscFragments: boolPtr(true),
	}
	return []RuleTemplate{
		{
			Name:        PresetTemplateDefaultHQ,
			Description: "放行单文件 .iso 原盘与单文件 REMUX/BluRay MKV；默认屏蔽多文件原盘目录碎片（/BDMV/、/VIDEO_TS/、.m2ts、.vob）与赌博广告词。",
			IsDefault:   true,
			MediaType:   "all",
			RuleConfig:  defaultHQCfg,
		},
		{
			Name:         PresetTemplateTVAnime,
			Description:  "优先匹配 1080p/2160p 及中字/双语/简繁标签，同样默认屏蔽多文件原盘碎片与赌博广告词。",
			IsDefault:    false,
			MediaType:    "tv",
			RuleConfig:   tvAnimeCfg,
			IncludeRegex: tvAnimeCfg.IncludeRegex,
		},
	}
}

func (st *Store) seedPresetTemplatesIfEmpty(ctx context.Context) error {
	var count int
	if err := st.writer.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_rule_templates`).Scan(&count); err != nil {
		return fmt.Errorf("count rule templates: %w", err)
	}
	if count > 0 {
		return nil
	}
	now := st.nowText()
	for _, tpl := range DefaultPresetRuleTemplates() {
		rawCfg, err := json.Marshal(tpl.RuleConfig)
		if err != nil {
			return err
		}
		isDef := 0
		if tpl.IsDefault {
			isDef = 1
		}
		if _, err := st.writer.ExecContext(ctx, `
			INSERT OR IGNORE INTO subscription_rule_templates
				(name, description, is_default, media_type, rule_config_json, include_regex, exclude_regex, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, tpl.Name, tpl.Description, isDef, tpl.MediaType, string(rawCfg), tpl.IncludeRegex, tpl.ExcludeRegex, now, now); err != nil {
			return fmt.Errorf("seed preset template %q: %w", tpl.Name, err)
		}
	}
	return nil
}

func (st *Store) ensurePopularConfigRow(ctx context.Context) error {
	var count int
	if err := st.writer.QueryRowContext(ctx, `SELECT COUNT(1) FROM popular_subscription_configs WHERE id = 1`).Scan(&count); err != nil {
		return fmt.Errorf("check popular config: %w", err)
	}
	if count > 0 {
		return nil
	}
	sourcesBytes, err := json.Marshal(DefaultPopularSourcesConfig())
	if err != nil {
		return err
	}
	var movieTplID, tvTplID any
	var id int64
	if err := st.writer.QueryRowContext(ctx, `SELECT id FROM subscription_rule_templates WHERE is_default = 1 ORDER BY id ASC LIMIT 1`).Scan(&id); err == nil && id > 0 {
		movieTplID = id
	}
	if err := st.writer.QueryRowContext(ctx, `SELECT id FROM subscription_rule_templates WHERE media_type = 'tv' ORDER BY id ASC LIMIT 1`).Scan(&id); err == nil && id > 0 {
		tvTplID = id
	} else if movieTplID != nil {
		tvTplID = movieTplID
	}
	now := st.nowText()
	_, err = st.writer.ExecContext(ctx, `
		INSERT OR IGNORE INTO popular_subscription_configs
			(id, enabled, cron_expr, interval_minutes, dry_run_default, max_add_per_run,
			 default_movie_template_id, default_tv_template_id, skip_in_library, skip_existing_subscription, sources_json, updated_at)
		VALUES (1, 0, '0 */6 * * *', 360, 0, 10, ?, ?, 1, 1, ?, ?)
	`, movieTplID, tvTplID, string(sourcesBytes), now)
	if err != nil {
		return fmt.Errorf("seed popular config: %w", err)
	}
	return nil
}

// ---------------- Rule Templates ----------------

func (st *Store) ListRuleTemplates(ctx context.Context) ([]RuleTemplate, error) {
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, name, description, is_default, media_type, rule_config_json, include_regex, exclude_regex, created_at, updated_at
		FROM subscription_rule_templates
		ORDER BY is_default DESC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]RuleTemplate, 0)
	for rows.Next() {
		tpl, err := scanRuleTemplate(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tpl)
	}
	return out, rows.Err()
}

func (st *Store) GetRuleTemplate(ctx context.Context, id int64) (*RuleTemplate, error) {
	row := st.reader.QueryRowContext(ctx, `
		SELECT id, name, description, is_default, media_type, rule_config_json, include_regex, exclude_regex, created_at, updated_at
		FROM subscription_rule_templates
		WHERE id = ?
	`, id)
	tpl, err := scanRuleTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &tpl, nil
}

func (st *Store) GetDefaultRuleTemplate(ctx context.Context, mediaType string) (*RuleTemplate, error) {
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt != "movie" && mt != "tv" {
		mt = "all"
	}
	row := st.reader.QueryRowContext(ctx, `
		SELECT id, name, description, is_default, media_type, rule_config_json, include_regex, exclude_regex, created_at, updated_at
		FROM subscription_rule_templates
		WHERE media_type IN (?, 'all')
		ORDER BY is_default DESC, CASE WHEN media_type = ? THEN 0 ELSE 1 END, id ASC
		LIMIT 1
	`, mt, mt)
	tpl, err := scanRuleTemplate(row)
	if err == nil {
		return &tpl, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	// Fallback only when no media-type-compatible or 'all' template exists.
	fallbackRow := st.reader.QueryRowContext(ctx, `
		SELECT id, name, description, is_default, media_type, rule_config_json, include_regex, exclude_regex, created_at, updated_at
		FROM subscription_rule_templates
		WHERE is_default = 1
		ORDER BY id ASC
		LIMIT 1
	`)
	fallbackTpl, fErr := scanRuleTemplate(fallbackRow)
	if errors.Is(fErr, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if fErr != nil {
		return nil, fErr
	}
	return &fallbackTpl, nil
}

func (st *Store) CreateRuleTemplate(ctx context.Context, tpl RuleTemplate) (*RuleTemplate, error) {
	now := st.nowText()
	rawCfg, err := json.Marshal(tpl.RuleConfig)
	if err != nil {
		return nil, err
	}
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if tpl.IsDefault {
		if _, err := tx.ExecContext(ctx, `UPDATE subscription_rule_templates SET is_default = 0 WHERE is_default = 1`); err != nil {
			return nil, err
		}
	}
	isDef := 0
	if tpl.IsDefault {
		isDef = 1
	}
	res, err := tx.ExecContext(ctx, `
		INSERT INTO subscription_rule_templates
			(name, description, is_default, media_type, rule_config_json, include_regex, exclude_regex, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, tpl.Name, tpl.Description, isDef, tpl.MediaType, string(rawCfg), tpl.IncludeRegex, tpl.ExcludeRegex, now, now)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return nil, fmt.Errorf("%w: 规则模板名称已存在", ErrDuplicate)
		}
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return st.GetRuleTemplate(ctx, id)
}

func (st *Store) UpdateRuleTemplate(ctx context.Context, id int64, tpl RuleTemplate) (*RuleTemplate, error) {
	now := st.nowText()
	rawCfg, err := json.Marshal(tpl.RuleConfig)
	if err != nil {
		return nil, err
	}
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_rule_templates WHERE id = ?`, id).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, ErrNotFound
	}
	if tpl.IsDefault {
		if _, err := tx.ExecContext(ctx, `UPDATE subscription_rule_templates SET is_default = 0 WHERE id != ?`, id); err != nil {
			return nil, err
		}
	}
	isDef := 0
	if tpl.IsDefault {
		isDef = 1
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE subscription_rule_templates
		SET name = ?, description = ?, is_default = ?, media_type = ?, rule_config_json = ?, include_regex = ?, exclude_regex = ?, updated_at = ?
		WHERE id = ?
	`, tpl.Name, tpl.Description, isDef, tpl.MediaType, string(rawCfg), tpl.IncludeRegex, tpl.ExcludeRegex, now, id)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return nil, fmt.Errorf("%w: 规则模板名称已存在", ErrDuplicate)
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return st.GetRuleTemplate(ctx, id)
}

func (st *Store) DeleteRuleTemplate(ctx context.Context, id int64) error {
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE content_subscriptions SET rule_template_id = NULL WHERE rule_template_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE popular_subscription_configs SET default_movie_template_id = NULL WHERE default_movie_template_id = ?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE popular_subscription_configs SET default_tv_template_id = NULL WHERE default_tv_template_id = ?`, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM subscription_rule_templates WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRuleTemplate(row rowScanner) (RuleTemplate, error) {
	var tpl RuleTemplate
	var isDef int
	if err := row.Scan(
		&tpl.ID, &tpl.Name, &tpl.Description, &isDef, &tpl.MediaType,
		&tpl.RuleConfigJSON, &tpl.IncludeRegex, &tpl.ExcludeRegex,
		&tpl.CreatedAt, &tpl.UpdatedAt,
	); err != nil {
		return tpl, err
	}
	tpl.IsDefault = isDef != 0
	if strings.TrimSpace(tpl.RuleConfigJSON) != "" {
		_ = json.Unmarshal([]byte(tpl.RuleConfigJSON), &tpl.RuleConfig)
	}
	return tpl, nil
}

// ---------------- Content Subscriptions ----------------

// NormalizeTitleKey produces a canonical title key for deduplication when tmdb_id == 0.
func NormalizeTitleKey(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type sqlQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (st *Store) FindDuplicateContent(ctx context.Context, mediaType string, tmdbID int64, season int, title string, year int, excludeID int64) (*ContentSubscription, error) {
	return findDuplicateContentWithQueryer(ctx, st.reader, mediaType, tmdbID, season, title, year, excludeID)
}

func findDuplicateContentWithQueryer(ctx context.Context, q sqlQueryer, mediaType string, tmdbID int64, season int, title string, year int, excludeID int64) (*ContentSubscription, error) {
	mt := normalizeMediaType(mediaType)
	if mt == "movie" {
		season = 0
	}
	if tmdbID > 0 {
		row := q.QueryRowContext(ctx, `
			SELECT c.id, c.title, c.original_title, c.media_type, c.tmdb_id, c.imdb_id, c.year,
				c.poster_path, c.overview, c.season, c.start_episode, c.total_episodes, c.downloaded_episodes_json,
				c.rule_template_id, COALESCE(t.name, ''), c.include_regex, c.exclude_regex, c.rule_config_json,
				c.save_dir_override, c.source_tag, c.enabled, c.status, c.external_ref, c.next_check_at, c.last_provider, c.requester_name,
				EXISTS (SELECT 1 FROM subscription_fbz_links WHERE subscription_id = c.id),
				c.last_checked_at, c.last_matched_at, c.last_error, c.match_count, c.fail_count, c.created_at, c.updated_at
			FROM content_subscriptions c
			LEFT JOIN subscription_rule_templates t ON t.id = c.rule_template_id
			WHERE c.media_type = ? AND c.tmdb_id = ? AND c.season = ? AND c.id != ?
			LIMIT 1
		`, mt, tmdbID, season, excludeID)
		item, err := scanContentSubscription(row)
		if err == nil {
			return &item, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		return nil, nil
	}

	wantNorm := NormalizeTitleKey(title)
	if wantNorm == "" {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT c.id, c.title, c.original_title, c.media_type, c.tmdb_id, c.imdb_id, c.year,
			c.poster_path, c.overview, c.season, c.start_episode, c.total_episodes, c.downloaded_episodes_json,
			c.rule_template_id, COALESCE(t.name, ''), c.include_regex, c.exclude_regex, c.rule_config_json,
			c.save_dir_override, c.source_tag, c.enabled, c.status, c.external_ref, c.next_check_at, c.last_provider, c.requester_name,
			EXISTS (SELECT 1 FROM subscription_fbz_links WHERE subscription_id = c.id),
			c.last_checked_at, c.last_matched_at, c.last_error, c.match_count, c.fail_count, c.created_at, c.updated_at
		FROM content_subscriptions c
		LEFT JOIN subscription_rule_templates t ON t.id = c.rule_template_id
		WHERE c.media_type = ? AND c.season = ? AND c.year = ? AND c.id != ?
	`, mt, season, year, excludeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		item, err := scanContentSubscription(rows)
		if err != nil {
			return nil, err
		}
		if NormalizeTitleKey(item.Title) == wantNorm || (item.OriginalTitle != "" && NormalizeTitleKey(item.OriginalTitle) == wantNorm) {
			return &item, nil
		}
	}
	return nil, rows.Err()
}

func contentOrderByClause(sortKey string) string {
	switch NormalizeContentSort(sortKey) {
	case SortUpdatedAsc:
		return " ORDER BY c.updated_at ASC, c.id DESC"
	case SortCreatedDesc:
		return " ORDER BY c.created_at DESC, c.id DESC"
	case SortCreatedAsc:
		return " ORDER BY c.created_at ASC, c.id DESC"
	case SortMatchedDesc:
		return " ORDER BY c.last_matched_at DESC, c.updated_at DESC, c.id DESC"
	case SortTitleAsc:
		return " ORDER BY c.title COLLATE NOCASE ASC, c.id DESC"
	default:
		return " ORDER BY c.updated_at DESC, c.id DESC"
	}
}

func (st *Store) ListContents(ctx context.Context, f ContentFilter) (*ContentListResult, error) {
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PageSize <= 0 {
		f.PageSize = 50
	}
	if f.PageSize > 200 {
		f.PageSize = 200
	}

	where := make([]string, 0, 5)
	args := make([]any, 0, 6)
	if mt := strings.ToLower(strings.TrimSpace(f.MediaType)); mt == "movie" || mt == "tv" {
		where = append(where, "c.media_type = ?")
		args = append(args, mt)
	}
	if status := strings.ToLower(strings.TrimSpace(f.Status)); IsValidContentStatus(status) {
		where = append(where, "c.status = ?")
		args = append(args, status)
	}
	if f.Enabled != nil {
		if *f.Enabled {
			where = append(where, "c.enabled = 1")
		} else {
			where = append(where, "c.enabled = 0")
		}
	}
	if src := strings.ToLower(strings.TrimSpace(f.SourceTag)); validContentSource(src) {
		where = append(where, "c.source_tag = ?")
		args = append(args, src)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		like := "%" + kw + "%"
		where = append(where, "(c.title LIKE ? OR c.original_title LIKE ? OR CAST(c.tmdb_id AS TEXT) = ? OR c.imdb_id LIKE ?)")
		args = append(args, like, like, kw, like)
	}

	whereSQL := ""
	if len(where) > 0 {
		whereSQL = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	if err := st.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM content_subscriptions c`+whereSQL, args...).Scan(&total); err != nil {
		return nil, err
	}

	stats, err := st.ContentStats(ctx)
	if err != nil {
		return nil, err
	}

	sortKey := NormalizeContentSort(f.Sort)
	orderBySQL := contentOrderByClause(sortKey)
	offset := (f.Page - 1) * f.PageSize
	queryArgs := append(append([]any(nil), args...), f.PageSize, offset)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT c.id, c.title, c.original_title, c.media_type, c.tmdb_id, c.imdb_id, c.year,
			c.poster_path, c.overview, c.season, c.start_episode, c.total_episodes, c.downloaded_episodes_json,
			c.rule_template_id, COALESCE(t.name, ''), c.include_regex, c.exclude_regex, c.rule_config_json,
			c.save_dir_override, c.source_tag, c.enabled, c.status, c.external_ref, c.next_check_at, c.last_provider, c.requester_name,
			EXISTS (SELECT 1 FROM subscription_fbz_links WHERE subscription_id = c.id),
			c.last_checked_at, c.last_matched_at, c.last_error, c.match_count, c.fail_count, c.created_at, c.updated_at
		FROM content_subscriptions c
		LEFT JOIN subscription_rule_templates t ON t.id = c.rule_template_id
	`+whereSQL+orderBySQL+` LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]ContentSubscription, 0)
	for rows.Next() {
		item, err := scanContentSubscription(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return &ContentListResult{
		Items:    items,
		Total:    total,
		Page:     f.Page,
		PageSize: f.PageSize,
		Sort:     sortKey,
		Stats:    stats,
	}, nil
}

func (st *Store) ListAllContents(ctx context.Context) ([]ContentSubscription, error) {
	rows, err := st.reader.QueryContext(ctx, `
		SELECT c.id, c.title, c.original_title, c.media_type, c.tmdb_id, c.imdb_id, c.year,
			c.poster_path, c.overview, c.season, c.start_episode, c.total_episodes, c.downloaded_episodes_json,
			c.rule_template_id, COALESCE(t.name, ''), c.include_regex, c.exclude_regex, c.rule_config_json,
			c.save_dir_override, c.source_tag, c.enabled, c.status, c.external_ref, c.next_check_at, c.last_provider, c.requester_name,
			EXISTS (SELECT 1 FROM subscription_fbz_links WHERE subscription_id = c.id),
			c.last_checked_at, c.last_matched_at, c.last_error, c.match_count, c.fail_count, c.created_at, c.updated_at
		FROM content_subscriptions c
		LEFT JOIN subscription_rule_templates t ON t.id = c.rule_template_id
		ORDER BY c.id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ContentSubscription, 0)
	for rows.Next() {
		item, err := scanContentSubscription(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (st *Store) ContentStats(ctx context.Context) (ContentStats, error) {
	var stats ContentStats
	err := st.reader.QueryRowContext(ctx, `
		SELECT
			COUNT(1),
			COALESCE(SUM(CASE WHEN status = 'active' AND enabled = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'paused' OR (status = 'active' AND enabled = 0) THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'wash_pending' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'completed' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN media_type = 'movie' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN media_type = 'tv' THEN 1 ELSE 0 END), 0)
		FROM content_subscriptions
	`).Scan(&stats.Total, &stats.Active, &stats.Paused, &stats.WashPending, &stats.Completed, &stats.Movies, &stats.TVShows)
	return stats, err
}

func (st *Store) GetContent(ctx context.Context, id int64) (*ContentSubscription, error) {
	row := st.reader.QueryRowContext(ctx, `
		SELECT c.id, c.title, c.original_title, c.media_type, c.tmdb_id, c.imdb_id, c.year,
			c.poster_path, c.overview, c.season, c.start_episode, c.total_episodes, c.downloaded_episodes_json,
			c.rule_template_id, COALESCE(t.name, ''), c.include_regex, c.exclude_regex, c.rule_config_json,
			c.save_dir_override, c.source_tag, c.enabled, c.status, c.external_ref, c.next_check_at, c.last_provider, c.requester_name,
			EXISTS (SELECT 1 FROM subscription_fbz_links WHERE subscription_id = c.id),
			c.last_checked_at, c.last_matched_at, c.last_error, c.match_count, c.fail_count, c.created_at, c.updated_at
		FROM content_subscriptions c
		LEFT JOIN subscription_rule_templates t ON t.id = c.rule_template_id
		WHERE c.id = ?
	`, id)
	item, err := scanContentSubscription(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &item, nil
}

func (st *Store) CreateContent(ctx context.Context, sub ContentSubscription) (*ContentSubscription, error) {
	now := st.nowText()
	dlJSON, _ := json.Marshal(nonNilIntSlice(sub.DownloadedEpisodes))
	rcJSON, _ := json.Marshal(sub.RuleConfig)
	enabledInt := 0
	if sub.Enabled {
		enabledInt = 1
	}
	var tplID any
	if sub.RuleTemplateID != nil && *sub.RuleTemplateID > 0 {
		tplID = *sub.RuleTemplateID
	}

	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	if dup, dErr := findDuplicateContentWithQueryer(ctx, tx, sub.MediaType, sub.TMDBID, sub.Season, sub.Title, sub.Year, 0); dErr != nil {
		return nil, dErr
	} else if dup != nil {
		return nil, fmt.Errorf("%w: 订阅已存在 (id=%d, title=%s)", ErrDuplicate, dup.ID, dup.Title)
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO content_subscriptions (
			title, original_title, media_type, tmdb_id, imdb_id, year, poster_path, overview,
			season, start_episode, total_episodes, downloaded_episodes_json,
			rule_template_id, include_regex, exclude_regex, rule_config_json,
			save_dir_override, source_tag, enabled, status,
			last_checked_at, last_matched_at, last_error, match_count, fail_count, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '', 0, 0, ?, ?)
	`,
		sub.Title, sub.OriginalTitle, sub.MediaType, sub.TMDBID, sub.IMDBID, sub.Year, sub.PosterPath, sub.Overview,
		sub.Season, sub.StartEpisode, sub.TotalEpisodes, string(dlJSON),
		tplID, sub.IncludeRegex, sub.ExcludeRegex, string(rcJSON),
		sub.SaveDirOverride, sub.SourceTag, enabledInt, sub.Status, now, now,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return nil, fmt.Errorf("%w: 相同 TMDB ID 与季数的订阅已存在", ErrDuplicate)
		}
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return st.GetContent(ctx, id)
}

func (st *Store) UpdateContent(ctx context.Context, id int64, sub ContentSubscription) (*ContentSubscription, error) {
	now := st.nowText()
	dlJSON, _ := json.Marshal(nonNilIntSlice(sub.DownloadedEpisodes))
	rcJSON, _ := json.Marshal(sub.RuleConfig)
	enabledInt := 0
	if sub.Enabled {
		enabledInt = 1
	}
	var tplID any
	if sub.RuleTemplateID != nil && *sub.RuleTemplateID > 0 {
		tplID = *sub.RuleTemplateID
	}

	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM content_subscriptions WHERE id = ?`, id).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, ErrNotFound
	}
	if dup, dErr := findDuplicateContentWithQueryer(ctx, tx, sub.MediaType, sub.TMDBID, sub.Season, sub.Title, sub.Year, id); dErr != nil {
		return nil, dErr
	} else if dup != nil {
		return nil, fmt.Errorf("%w: 与已有订阅冲突 (id=%d, title=%s)", ErrDuplicate, dup.ID, dup.Title)
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE content_subscriptions
		SET title = ?, original_title = ?, media_type = ?, tmdb_id = ?, imdb_id = ?, year = ?,
			poster_path = ?, overview = ?, season = ?, start_episode = ?, total_episodes = ?,
			downloaded_episodes_json = ?, rule_template_id = ?, include_regex = ?, exclude_regex = ?,
			rule_config_json = ?, save_dir_override = ?, source_tag = ?, enabled = ?, status = ?,
			next_check_at = CASE WHEN ? = 'active' AND ? = 1 THEN next_check_at ELSE '' END,
			updated_at = ?
		WHERE id = ?
	`,
		sub.Title, sub.OriginalTitle, sub.MediaType, sub.TMDBID, sub.IMDBID, sub.Year,
		sub.PosterPath, sub.Overview, sub.Season, sub.StartEpisode, sub.TotalEpisodes,
		string(dlJSON), tplID, sub.IncludeRegex, sub.ExcludeRegex,
		string(rcJSON), sub.SaveDirOverride, sub.SourceTag, enabledInt, sub.Status,
		sub.Status, enabledInt, now, id,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return nil, fmt.Errorf("%w: 相同 TMDB ID 与季数的订阅已存在", ErrDuplicate)
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return st.GetContent(ctx, id)
}

func (st *Store) DeleteContent(ctx context.Context, id int64) error {
	res, err := st.writer.ExecContext(ctx, `DELETE FROM content_subscriptions WHERE id = ?`, id)
	if err != nil {
		return err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return ErrNotFound
	}
	_, _ = st.writer.ExecContext(ctx, `DELETE FROM subscription_fbz_links WHERE subscription_id = ?`, id)
	return nil
}

func (st *Store) RecordSearchOutcome(ctx context.Context, id int64, matchedCount int, lastErr string) error {
	now := st.nowText()
	if lastErr != "" {
		_, err := st.writer.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET last_checked_at = ?, last_error = ?, fail_count = fail_count + 1
			WHERE id = ?
		`, now, lastErr, id)
		return err
	}
	if matchedCount > 0 {
		_, err := st.writer.ExecContext(ctx, `
			UPDATE content_subscriptions
			SET last_checked_at = ?, last_matched_at = ?, last_error = '', match_count = match_count + ?, updated_at = ?
			WHERE id = ?
		`, now, now, matchedCount, now, id)
		return err
	}
	_, err := st.writer.ExecContext(ctx, `
		UPDATE content_subscriptions
		SET last_checked_at = ?, last_error = ''
		WHERE id = ?
	`, now, id)
	return err
}

func (st *Store) BatchContents(ctx context.Context, req BatchContentRequest) (*BatchContentResult, error) {
	if len(req.IDs) == 0 {
		return nil, fmt.Errorf("%w: ids 不能为空", ErrInvalidArgument)
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	placeholders := make([]string, len(req.IDs))
	idArgs := make([]any, len(req.IDs))
	for i, id := range req.IDs {
		placeholders[i] = "?"
		idArgs[i] = id
	}
	inClause := "(" + strings.Join(placeholders, ",") + ")"
	now := st.nowText()

	var res sql.Result
	var err error
	switch action {
	case "enable":
		args := append([]any{now}, idArgs...)
		res, err = st.writer.ExecContext(ctx, `UPDATE content_subscriptions SET enabled = 1, status = 'active', updated_at = ? WHERE id IN `+inClause, args...)
	case "pause":
		args := append([]any{now}, idArgs...)
		res, err = st.writer.ExecContext(ctx, `UPDATE content_subscriptions SET enabled = 0, status = CASE WHEN status = 'active' THEN 'paused' ELSE status END, next_check_at = '', updated_at = ? WHERE id IN `+inClause, args...)
	case StatusWashPending:
		args := append([]any{StatusWashPending, now}, idArgs...)
		res, err = st.writer.ExecContext(ctx, `UPDATE content_subscriptions SET enabled = 0, status = ?, next_check_at = '', updated_at = ? WHERE id IN `+inClause, args...)
	case "set_status":
		targetStatus := strings.ToLower(strings.TrimSpace(req.Status))
		if !IsValidContentStatus(targetStatus) {
			return nil, fmt.Errorf("%w: status 仅支持 active / paused / wash_pending / completed", ErrInvalidArgument)
		}
		if targetStatus == StatusActive {
			args := append([]any{StatusActive, now}, idArgs...)
			res, err = st.writer.ExecContext(ctx, `UPDATE content_subscriptions SET enabled = 1, status = ?, updated_at = ? WHERE id IN `+inClause, args...)
		} else {
			args := append([]any{targetStatus, now}, idArgs...)
			res, err = st.writer.ExecContext(ctx, `UPDATE content_subscriptions SET enabled = 0, status = ?, next_check_at = '', updated_at = ? WHERE id IN `+inClause, args...)
		}
	case "apply_template":
		var tplArg any
		if req.RuleTemplateID != nil && *req.RuleTemplateID > 0 {
			if _, tErr := st.GetRuleTemplate(ctx, *req.RuleTemplateID); tErr != nil {
				return nil, fmt.Errorf("%w: 指定的规则模板不存在", ErrInvalidArgument)
			}
			tplArg = *req.RuleTemplateID
		}
		args := append([]any{tplArg, now}, idArgs...)
		res, err = st.writer.ExecContext(ctx, `UPDATE content_subscriptions SET rule_template_id = ?, updated_at = ? WHERE id IN `+inClause, args...)
	case "delete":
		res, err = st.writer.ExecContext(ctx, `DELETE FROM content_subscriptions WHERE id IN `+inClause, idArgs...)
		if err == nil {
			_, _ = st.writer.ExecContext(ctx, `DELETE FROM subscription_fbz_links WHERE subscription_id IN `+inClause, idArgs...)
		}
	default:
		return nil, fmt.Errorf("%w: 不支持的批量操作 %q", ErrInvalidArgument, req.Action)
	}
	if err != nil {
		return nil, err
	}
	affected, _ := res.RowsAffected()
	return &BatchContentResult{Action: action, Affected: int(affected)}, nil
}

func scanContentSubscription(row rowScanner) (ContentSubscription, error) {
	var sub ContentSubscription
	var dlJSON, rcJSON string
	var tplID sql.NullInt64
	var enabledInt int
	var fbzLinkedInt int
	err := row.Scan(
		&sub.ID, &sub.Title, &sub.OriginalTitle, &sub.MediaType, &sub.TMDBID, &sub.IMDBID, &sub.Year,
		&sub.PosterPath, &sub.Overview, &sub.Season, &sub.StartEpisode, &sub.TotalEpisodes, &dlJSON,
		&tplID, &sub.RuleTemplateName, &sub.IncludeRegex, &sub.ExcludeRegex, &rcJSON,
		&sub.SaveDirOverride, &sub.SourceTag, &enabledInt, &sub.Status, &sub.ExternalRef, &sub.NextCheckAt, &sub.LastProvider, &sub.RequesterName,
		&fbzLinkedInt,
		&sub.LastCheckedAt, &sub.LastMatchedAt, &sub.LastError, &sub.MatchCount, &sub.FailCount,
		&sub.CreatedAt, &sub.UpdatedAt,
	)
	if err != nil {
		return sub, err
	}
	sub.Enabled = enabledInt != 0
	sub.FBZLinked = fbzLinkedInt != 0
	if tplID.Valid && tplID.Int64 > 0 {
		v := tplID.Int64
		sub.RuleTemplateID = &v
	}
	sub.DownloadedEpisodes = []int{}
	if strings.TrimSpace(dlJSON) != "" {
		_ = json.Unmarshal([]byte(dlJSON), &sub.DownloadedEpisodes)
	}
	if strings.TrimSpace(rcJSON) != "" {
		_ = json.Unmarshal([]byte(rcJSON), &sub.RuleConfig)
	}
	sub.EffectiveSaveDir = EffectiveSaveDirForMediaType(sub.MediaType, sub.SaveDirOverride)
	return sub, nil
}

// ---------------- Popular Config & Runs ----------------

const migrationPopularSourcesToFBZ = "202612_popular_sources_fbz_v1"

var legacyHardcodedPopularSourceKeys = map[string]struct{}{
	"tmdb_trending_movie": {},
	"tmdb_trending_tv":    {},
	"tmdb_popular_movie":  {},
	"tmdb_popular_tv":     {},
	"tmdb_on_the_air_tv":  {},
	"douban_movie":        {},
	"douban_tv":           {},
	"douban_animation":    {},
	"bangumi_calendar":    {},
}

func (st *Store) migrateLegacyPopularSources(ctx context.Context) error {
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var applied int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM subscription_migrations WHERE name = ?`, migrationPopularSourcesToFBZ).Scan(&applied); err != nil {
		return fmt.Errorf("check popular fbz migration: %w", err)
	}
	if applied > 0 {
		return nil
	}

	var rawSources string
	err = tx.QueryRowContext(ctx, `SELECT sources_json FROM popular_subscription_configs WHERE id = 1`).Scan(&rawSources)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read popular sources for migration: %w", err)
	}
	now := st.nowText()
	if err == nil {
		trimmed := strings.TrimSpace(rawSources)
		if trimmed != "" && trimmed != "{}" {
			parsed := make(map[string]PopularSourceConfig)
			cleaned := make(PopularSourcesConfig)
			if uErr := json.Unmarshal([]byte(trimmed), &parsed); uErr == nil {
				for k, v := range parsed {
					key := strings.TrimSpace(k)
					if key == "" {
						continue
					}
					if _, isLegacy := legacyHardcodedPopularSourceKeys[key]; isLegacy {
						continue
					}
					cleaned[key] = normalizeSinglePopularSource(v)
				}
			}
			encoded, mErr := json.Marshal(cleaned)
			if mErr != nil {
				return mErr
			}
			if _, uErr := tx.ExecContext(ctx, `
				UPDATE popular_subscription_configs
				SET sources_json = ?, updated_at = ?
				WHERE id = 1
			`, string(encoded), now); uErr != nil {
				return fmt.Errorf("migrate legacy popular sources: %w", uErr)
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO subscription_migrations (name, applied_at) VALUES (?, ?)
	`, migrationPopularSourcesToFBZ, now); err != nil {
		return fmt.Errorf("record popular fbz migration: %w", err)
	}
	return tx.Commit()
}

func normalizeSinglePopularSource(src PopularSourceConfig) PopularSourceConfig {
	if src.MinRating < 0 {
		src.MinRating = 0
	}
	if src.MinRating > 10 {
		src.MinRating = 10
	}
	if src.MinYear < 0 {
		src.MinYear = 0
	}
	if src.MinYear > 2100 {
		src.MinYear = 2100
	}
	src.MaxItems = clampPopularMaxItems(src.MaxItems)
	return src
}

func normalizePopularSources(in PopularSourcesConfig) PopularSourcesConfig {
	out := make(PopularSourcesConfig, len(in))
	for rawKey, src := range in {
		key := strings.TrimSpace(rawKey)
		if key == "" {
			continue
		}
		out[key] = normalizeSinglePopularSource(src)
	}
	return out
}

func (st *Store) GetPopularConfig(ctx context.Context) (*PopularConfig, error) {
	var cfg PopularConfig
	var enabledInt, dryInt, skipLibInt, skipExistInt int
	var movieTpl, tvTpl sql.NullInt64
	var sourcesJSON string
	err := st.reader.QueryRowContext(ctx, `
		SELECT enabled, cron_expr, interval_minutes, dry_run_default, max_add_per_run,
			default_movie_template_id, default_tv_template_id, skip_in_library, skip_existing_subscription,
			sources_json, updated_at
		FROM popular_subscription_configs
		WHERE id = 1
	`).Scan(
		&enabledInt, &cfg.CronExpr, &cfg.IntervalMinutes, &dryInt, &cfg.MaxAddPerRun,
		&movieTpl, &tvTpl, &skipLibInt, &skipExistInt, &sourcesJSON, &cfg.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		if eErr := st.ensurePopularConfigRow(ctx); eErr != nil {
			return nil, eErr
		}
		return st.GetPopularConfig(ctx)
	}
	if err != nil {
		return nil, err
	}
	cfg.Enabled = enabledInt != 0
	cfg.DryRunDefault = dryInt != 0
	cfg.SkipInLibrary = skipLibInt != 0
	cfg.SkipExistingSubscription = skipExistInt != 0
	if movieTpl.Valid && movieTpl.Int64 > 0 {
		v := movieTpl.Int64
		cfg.DefaultMovieTemplateID = &v
	}
	if tvTpl.Valid && tvTpl.Int64 > 0 {
		v := tvTpl.Int64
		cfg.DefaultTVTemplateID = &v
	}
	cfg.Sources = make(PopularSourcesConfig)
	if trimmed := strings.TrimSpace(sourcesJSON); trimmed != "" && trimmed != "{}" {
		raw := make(PopularSourcesConfig)
		if uErr := json.Unmarshal([]byte(trimmed), &raw); uErr == nil {
			cfg.Sources = normalizePopularSources(raw)
		}
	}
	return &cfg, nil
}

func (st *Store) SavePopularConfig(ctx context.Context, cfg PopularConfig) (*PopularConfig, error) {
	if cfg.IntervalMinutes <= 0 {
		cfg.IntervalMinutes = 360
	}
	if cfg.MaxAddPerRun <= 0 {
		cfg.MaxAddPerRun = 10
	}
	if cfg.MaxAddPerRun > 100 {
		cfg.MaxAddPerRun = 100
	}
	cfg.CronExpr = strings.TrimSpace(cfg.CronExpr)
	if cfg.CronExpr != "" {
		if err := ValidatePopularCronExpr(cfg.CronExpr); err != nil {
			return nil, err
		}
	}
	cfg.Sources = normalizePopularSources(cfg.Sources)
	sourcesBytes, err := json.Marshal(cfg.Sources)
	if err != nil {
		return nil, err
	}
	now := st.nowText()
	var movieTpl, tvTpl any
	if cfg.DefaultMovieTemplateID != nil && *cfg.DefaultMovieTemplateID > 0 {
		movieTpl = *cfg.DefaultMovieTemplateID
	}
	if cfg.DefaultTVTemplateID != nil && *cfg.DefaultTVTemplateID > 0 {
		tvTpl = *cfg.DefaultTVTemplateID
	}

	_, err = st.writer.ExecContext(ctx, `
		INSERT INTO popular_subscription_configs
			(id, enabled, cron_expr, interval_minutes, dry_run_default, max_add_per_run,
			 default_movie_template_id, default_tv_template_id, skip_in_library, skip_existing_subscription, sources_json, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			enabled = excluded.enabled,
			cron_expr = excluded.cron_expr,
			interval_minutes = excluded.interval_minutes,
			dry_run_default = excluded.dry_run_default,
			max_add_per_run = excluded.max_add_per_run,
			default_movie_template_id = excluded.default_movie_template_id,
			default_tv_template_id = excluded.default_tv_template_id,
			skip_in_library = excluded.skip_in_library,
			skip_existing_subscription = excluded.skip_existing_subscription,
			sources_json = excluded.sources_json,
			updated_at = excluded.updated_at
	`,
		boolToInt(cfg.Enabled), strings.TrimSpace(cfg.CronExpr), cfg.IntervalMinutes, boolToInt(cfg.DryRunDefault),
		cfg.MaxAddPerRun, movieTpl, tvTpl, boolToInt(cfg.SkipInLibrary), boolToInt(cfg.SkipExistingSubscription),
		string(sourcesBytes), now,
	)
	if err != nil {
		return nil, err
	}
	return st.GetPopularConfig(ctx)
}

func (st *Store) CreatePopularRun(ctx context.Context, triggerMode string, dryRun bool) (int64, string, error) {
	now := st.nowText()
	if strings.TrimSpace(triggerMode) == "" {
		triggerMode = "manual"
	}
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO popular_subscription_runs (trigger_mode, dry_run, status, started_at, finished_at)
		VALUES (?, ?, 'running', ?, '')
	`, triggerMode, boolToInt(dryRun), now)
	if err != nil {
		return 0, "", err
	}
	id, err := res.LastInsertId()
	return id, now, err
}

func (st *Store) ensurePopularRunSourcesColumns(ctx context.Context) error {
	infoRows, err := st.writer.QueryContext(ctx, `PRAGMA table_info(popular_subscription_runs)`)
	if err != nil {
		return fmt.Errorf("inspect popular_subscription_runs columns: %w", err)
	}
	hasSourceKeys := false
	hasSourceNames := false
	for infoRows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := infoRows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			infoRows.Close()
			return fmt.Errorf("scan popular_subscription_runs column info: %w", err)
		}
		if strings.EqualFold(name, "source_keys_json") {
			hasSourceKeys = true
		} else if strings.EqualFold(name, "source_names_json") {
			hasSourceNames = true
		}
	}
	if err := infoRows.Err(); err != nil {
		infoRows.Close()
		return fmt.Errorf("iterate popular_subscription_runs column info: %w", err)
	}
	if err := infoRows.Close(); err != nil {
		return fmt.Errorf("close popular_subscription_runs column info: %w", err)
	}
	if !hasSourceKeys {
		if _, err := st.writer.ExecContext(ctx, `ALTER TABLE popular_subscription_runs ADD COLUMN source_keys_json TEXT NOT NULL DEFAULT '[]'`); err != nil {
			return fmt.Errorf("add source_keys_json column: %w", err)
		}
	}
	if !hasSourceNames {
		if _, err := st.writer.ExecContext(ctx, `ALTER TABLE popular_subscription_runs ADD COLUMN source_names_json TEXT NOT NULL DEFAULT '[]'`); err != nil {
			return fmt.Errorf("add source_names_json column: %w", err)
		}
	}
	return nil
}

func (st *Store) FinishPopularRun(ctx context.Context, run PopularRun, items []PopularItem) error {
	now := st.nowText()
	sourceKeysBytes, err := json.Marshal(nonNilStringSlice(run.SourceKeys))
	if err != nil {
		return err
	}
	sourceNamesBytes, err := json.Marshal(nonNilStringSlice(run.SourceNames))
	if err != nil {
		return err
	}
	tx, err := st.writer.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		UPDATE popular_subscription_runs
		SET status = ?, fetched_count = ?, added_count = ?, would_add_count = ?,
			skipped_library_count = ?, skipped_existing_count = ?, filtered_count = ?,
			failed_count = ?, error_message = ?, source_keys_json = ?, source_names_json = ?, finished_at = ?
		WHERE id = ?
	`,
		run.Status, run.FetchedCount, run.AddedCount, run.WouldAddCount,
		run.SkippedLibraryCount, run.SkippedExistingCount, run.FilteredCount,
		run.FailedCount, run.ErrorMessage, string(sourceKeysBytes), string(sourceNamesBytes), now, run.ID,
	)
	if err != nil {
		return err
	}
	for _, it := range items {
		var subID any
		if it.SubscriptionID != nil && *it.SubscriptionID > 0 {
			subID = *it.SubscriptionID
		}
		createdAt := it.CreatedAt
		if createdAt == "" {
			createdAt = now
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO popular_subscription_items
				(run_id, source, media_type, tmdb_id, title, year, rating, season, decision, reason, subscription_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, run.ID, it.Source, it.MediaType, it.TMDBID, it.Title, it.Year, it.Rating, it.Season, it.Decision, it.Reason, subID, createdAt)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (st *Store) ListPopularRuns(ctx context.Context, limit int) ([]PopularRun, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, trigger_mode, dry_run, status, fetched_count, added_count, would_add_count,
			skipped_library_count, skipped_existing_count, filtered_count, failed_count, error_message,
			source_keys_json, source_names_json, started_at, finished_at
		FROM popular_subscription_runs
		ORDER BY id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]PopularRun, 0)
	missingIdxByID := make(map[int64]int)
	missingIDs := make([]any, 0)
	for rows.Next() {
		run, err := scanPopularRun(rows)
		if err != nil {
			return nil, err
		}
		if len(run.SourceKeys) == 0 {
			missingIdxByID[run.ID] = len(out)
			missingIDs = append(missingIDs, run.ID)
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if len(missingIDs) > 0 {
		placeholders := make([]string, len(missingIDs))
		for i := range missingIDs {
			placeholders[i] = "?"
		}
		srcRows, err := st.reader.QueryContext(ctx, `
			SELECT run_id, source
			FROM popular_subscription_items
			WHERE run_id IN (`+strings.Join(placeholders, ",")+`) AND TRIM(source) != ''
			GROUP BY run_id, source
			ORDER BY run_id ASC, MIN(id) ASC
		`, missingIDs...)
		if err != nil {
			return nil, err
		}
		defer srcRows.Close()

		seenByRun := make(map[int64]map[string]struct{}, len(missingIDs))
		for srcRows.Next() {
			var runID int64
			var rawSource string
			if err := srcRows.Scan(&runID, &rawSource); err != nil {
				return nil, err
			}
			src := strings.TrimSpace(rawSource)
			if src == "" {
				continue
			}
			idx, ok := missingIdxByID[runID]
			if !ok {
				continue
			}
			seen := seenByRun[runID]
			if seen == nil {
				seen = make(map[string]struct{})
				seenByRun[runID] = seen
			}
			if _, dup := seen[src]; dup {
				continue
			}
			seen[src] = struct{}{}
			out[idx].SourceKeys = append(out[idx].SourceKeys, src)
		}
		if err := srcRows.Err(); err != nil {
			return nil, err
		}
	}

	return out, nil
}

func (st *Store) GetPopularRun(ctx context.Context, id int64) (*PopularRun, error) {
	row := st.reader.QueryRowContext(ctx, `
		SELECT id, trigger_mode, dry_run, status, fetched_count, added_count, would_add_count,
			skipped_library_count, skipped_existing_count, filtered_count, failed_count, error_message,
			source_keys_json, source_names_json, started_at, finished_at
		FROM popular_subscription_runs
		WHERE id = ?
	`, id)
	run, err := scanPopularRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	itemRows, err := st.reader.QueryContext(ctx, `
		SELECT id, run_id, source, media_type, tmdb_id, title, year, rating, season, decision, reason, subscription_id, created_at
		FROM popular_subscription_items
		WHERE run_id = ?
		ORDER BY id ASC
	`, id)
	if err != nil {
		return nil, err
	}
	defer itemRows.Close()

	run.Items = make([]PopularItem, 0)
	for itemRows.Next() {
		var it PopularItem
		var subID sql.NullInt64
		if err := itemRows.Scan(
			&it.ID, &it.RunID, &it.Source, &it.MediaType, &it.TMDBID, &it.Title,
			&it.Year, &it.Rating, &it.Season, &it.Decision, &it.Reason, &subID, &it.CreatedAt,
		); err != nil {
			return nil, err
		}
		if subID.Valid && subID.Int64 > 0 {
			v := subID.Int64
			it.SubscriptionID = &v
		}
		run.Items = append(run.Items, it)
	}
	if err := itemRows.Err(); err != nil {
		return nil, err
	}
	if len(run.SourceKeys) == 0 && len(run.Items) > 0 {
		rawKeys := make([]string, 0, len(run.Items))
		for _, it := range run.Items {
			if s := strings.TrimSpace(it.Source); s != "" {
				rawKeys = append(rawKeys, s)
			}
		}
		if cleaned := dedupeNonEmptyStrings(rawKeys); len(cleaned) > 0 {
			run.SourceKeys = cleaned
		}
	}
	return &run, nil
}

func scanPopularRun(row rowScanner) (PopularRun, error) {
	var run PopularRun
	var dryInt int
	var sourceKeysJSON, sourceNamesJSON string
	err := row.Scan(
		&run.ID, &run.TriggerMode, &dryInt, &run.Status, &run.FetchedCount,
		&run.AddedCount, &run.WouldAddCount, &run.SkippedLibraryCount,
		&run.SkippedExistingCount, &run.FilteredCount, &run.FailedCount,
		&run.ErrorMessage, &sourceKeysJSON, &sourceNamesJSON, &run.StartedAt, &run.FinishedAt,
	)
	if err != nil {
		return run, err
	}
	run.DryRun = dryInt != 0
	if trimmed := strings.TrimSpace(sourceKeysJSON); trimmed != "" && trimmed != "[]" {
		var keys []string
		if uErr := json.Unmarshal([]byte(trimmed), &keys); uErr == nil {
			if cleaned := dedupeNonEmptyStrings(keys); len(cleaned) > 0 {
				run.SourceKeys = cleaned
			}
		}
	}
	if trimmed := strings.TrimSpace(sourceNamesJSON); trimmed != "" && trimmed != "[]" {
		var names []string
		if uErr := json.Unmarshal([]byte(trimmed), &names); uErr == nil {
			if cleaned := dedupeNonEmptyStrings(names); len(cleaned) > 0 {
				run.SourceNames = cleaned
			}
		}
	}
	return run, nil
}

func nonNilStringSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return in
}

func dedupeNonEmptyStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func nonNilIntSlice(in []int) []int {
	if in == nil {
		return []int{}
	}
	return in
}

func normalizeMediaType(mt string) string {
	switch strings.ToLower(strings.TrimSpace(mt)) {
	case "tv", "series", "show", "anime", "电视剧", "剧集", "番剧", "动漫":
		return "tv"
	default:
		return "movie"
	}
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "constraint failed")
}
