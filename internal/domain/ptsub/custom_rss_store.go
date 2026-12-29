package ptsub

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
)

var customRSSSchemaEnsured sync.Map // *sql.DB -> struct{}

// EnsureCustomRSSSchema idempotently initializes pt_custom_rss_tasks,
// pt_custom_rss_records, and pt_custom_rss_history so upgrades never need manual SQL.
func (st *Store) EnsureCustomRSSSchema(ctx context.Context) error {
	if st == nil || st.writer == nil {
		return nil
	}
	if _, ok := customRSSSchemaEnsured.Load(st.writer); ok {
		return nil
	}
	st.schemaMu.Lock()
	defer st.schemaMu.Unlock()
	if _, ok := customRSSSchemaEnsured.Load(st.writer); ok {
		return nil
	}

	ddls := []string{
		`CREATE TABLE IF NOT EXISTS pt_custom_rss_tasks (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			mode TEXT NOT NULL DEFAULT 'quality_wash' CHECK(mode IN ('quality_wash', 'custom_subscribe')),
			enabled INTEGER NOT NULL DEFAULT 0,
			cron_expr TEXT NOT NULL DEFAULT '*/30 * * * *',
			rss_urls_enc TEXT NOT NULL DEFAULT '',
			rss_url_count INTEGER NOT NULL DEFAULT 0,
			rss_urls_masked TEXT NOT NULL DEFAULT '',
			site_id INTEGER DEFAULT NULL,
			include_regex TEXT NOT NULL DEFAULT '',
			exclude_regex TEXT NOT NULL DEFAULT '',
			size_range TEXT NOT NULL DEFAULT '',
			use_proxy INTEGER NOT NULL DEFAULT 0,
			notify_enabled INTEGER NOT NULL DEFAULT 1,
			use_filter INTEGER NOT NULL DEFAULT 1,
			action TEXT NOT NULL DEFAULT 'download' CHECK(action IN ('download', 'subscribe')),
			client_id INTEGER DEFAULT NULL,
			save_path TEXT NOT NULL DEFAULT '',
			category TEXT NOT NULL DEFAULT '',
			policy_json TEXT NOT NULL DEFAULT '{}',
			last_run_at TEXT NOT NULL DEFAULT '',
			last_status TEXT NOT NULL DEFAULT '',
			last_message TEXT NOT NULL DEFAULT '',
			last_downloaded_count INTEGER NOT NULL DEFAULT 0,
			last_skipped_count INTEGER NOT NULL DEFAULT 0,
			last_media_groups INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_custom_rss_tasks_enabled ON pt_custom_rss_tasks (enabled DESC, id ASC)`,
		`CREATE TABLE IF NOT EXISTS pt_custom_rss_records (
			task_id INTEGER NOT NULL,
			media_key TEXT NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			media_type TEXT NOT NULL DEFAULT '',
			season INTEGER NOT NULL DEFAULT 0,
			slot TEXT NOT NULL DEFAULT '',
			quality_score_version INTEGER NOT NULL DEFAULT 2,
			best_priority INTEGER NOT NULL DEFAULT -1,
			best_upgrade_priority INTEGER NOT NULL DEFAULT -1,
			best_torrent_title TEXT NOT NULL DEFAULT '',
			best_size_bytes INTEGER NOT NULL DEFAULT 0,
			last_action TEXT NOT NULL DEFAULT '',
			pending_json TEXT NOT NULL DEFAULT '',
			record_json TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (task_id, media_key),
			FOREIGN KEY (task_id) REFERENCES pt_custom_rss_tasks(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_custom_rss_records_task_updated ON pt_custom_rss_records (task_id, updated_at DESC)`,
		`CREATE TABLE IF NOT EXISTS pt_custom_rss_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id INTEGER NOT NULL,
			item_key TEXT NOT NULL,
			media_key TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			torrent_title TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT '',
			year INTEGER NOT NULL DEFAULT 0,
			season INTEGER NOT NULL DEFAULT 0,
			tmdb_id INTEGER NOT NULL DEFAULT 0,
			action TEXT NOT NULL DEFAULT '',
			priority INTEGER NOT NULL DEFAULT 0,
			message TEXT NOT NULL DEFAULT '',
			dry_run INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (task_id) REFERENCES pt_custom_rss_tasks(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_custom_rss_history_item ON pt_custom_rss_history (task_id, item_key)`,
		`CREATE INDEX IF NOT EXISTS idx_pt_custom_rss_history_task_time ON pt_custom_rss_history (task_id, created_at DESC, id DESC)`,
	}

	for _, ddl := range ddls {
		if _, err := st.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("ptsub ensure custom rss schema: %w", err)
		}
	}
	customRSSSchemaEnsured.Store(st.writer, struct{}{})
	return nil
}

func splitAndCleanRSSURLs(raw string) []string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	seen := make(map[string]struct{}, len(lines))
	for _, ln := range lines {
		u := strings.TrimSpace(ln)
		if u == "" {
			continue
		}
		if _, ok := seen[u]; ok {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	return out
}

func maskMultiRSSURLs(urls []string) string {
	if len(urls) == 0 {
		return ""
	}
	masked := make([]string, 0, len(urls))
	for _, u := range urls {
		if m := maskRSSURL(u); m != "" {
			masked = append(masked, m)
		}
	}
	return strings.Join(masked, "\n")
}

func extractDomainsFromMaskedURLs(masked string) []string {
	lines := splitAndCleanRSSURLs(masked)
	out := make([]string, 0, len(lines))
	seen := make(map[string]struct{}, len(lines))
	for _, ln := range lines {
		if u, err := url.Parse(ln); err == nil && u.Hostname() != "" {
			h := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
			if _, ok := seen[h]; !ok {
				seen[h] = struct{}{}
				out = append(out, h)
			}
		}
	}
	return out
}

const customRSSTaskSelectCols = `
	id, name, mode, enabled, cron_expr,
	rss_urls_enc, rss_url_count, rss_urls_masked,
	site_id, include_regex, exclude_regex, size_range,
	use_proxy, notify_enabled, use_filter, action,
	client_id, save_path, category, policy_json,
	last_run_at, last_status, last_message,
	last_downloaded_count, last_skipped_count, last_media_groups,
	created_at, updated_at
`

func (st *Store) scanCustomRSSTask(row rowScanner) (CustomRSSTask, error) {
	var t CustomRSSTask
	var enabledInt, proxyInt, notifyInt, filterInt int
	var rssEnc, policyJSON string
	var siteID, clientID sql.NullInt64

	err := row.Scan(
		&t.ID, &t.Name, &t.Mode, &enabledInt, &t.CronExpr,
		&rssEnc, &t.RSSURLCount, &t.RSSURLsMasked,
		&siteID, &t.IncludeRegex, &t.ExcludeRegex, &t.SizeRange,
		&proxyInt, &notifyInt, &filterInt, &t.Action,
		&clientID, &t.SavePath, &t.Category, &policyJSON,
		&t.LastRunAt, &t.LastStatus, &t.LastMessage,
		&t.LastDownloadedCount, &t.LastSkippedCount, &t.LastMediaGroups,
		&t.CreatedAt, &t.UpdatedAt,
	)
	if err != nil {
		return t, err
	}
	t.Enabled = enabledInt != 0
	t.UseProxy = proxyInt != 0
	t.NotifyEnabled = notifyInt != 0
	t.UseFilter = filterInt != 0
	if siteID.Valid && siteID.Int64 > 0 {
		v := siteID.Int64
		t.SiteID = &v
	}
	if clientID.Valid && clientID.Int64 > 0 {
		v := clientID.Int64
		t.ClientID = &v
	}
	t.Policy = ParseQualityWashPolicy(policyJSON)
	t.rawRSSURLsEnc = rssEnc
	if strings.TrimSpace(rssEnc) != "" {
		if plain, ok := st.cipher.decrypt(rssEnc); ok {
			t.RSSURLs = splitAndCleanRSSURLs(plain)
		} else {
			t.rssURLsDecryptErr = true
		}
	}
	return t, nil
}

func (st *Store) ListCustomRSSTasks(ctx context.Context) ([]CustomRSSTask, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `SELECT `+customRSSTaskSelectCols+` FROM pt_custom_rss_tasks ORDER BY enabled DESC, id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CustomRSSTask, 0)
	for rows.Next() {
		t, err := st.scanCustomRSSTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (st *Store) GetCustomRSSTask(ctx context.Context, id int64) (*CustomRSSTask, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	row := st.reader.QueryRowContext(ctx, `SELECT `+customRSSTaskSelectCols+` FROM pt_custom_rss_tasks WHERE id = ?`, id)
	t, err := st.scanCustomRSSTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (st *Store) CreateCustomRSSTask(ctx context.Context, task CustomRSSTask) (*CustomRSSTask, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	rssPlain := strings.Join(task.RSSURLs, "\n")
	rssEnc, err := st.cipher.encrypt(rssPlain)
	if err != nil {
		return nil, err
	}
	rssMasked := maskMultiRSSURLs(task.RSSURLs)
	policyBytes, err := json.Marshal(task.Policy.Normalized())
	if err != nil {
		return nil, err
	}
	var siteID, clientID any
	if task.SiteID != nil && *task.SiteID > 0 {
		siteID = *task.SiteID
	}
	if task.ClientID != nil && *task.ClientID > 0 {
		clientID = *task.ClientID
	}
	now := st.nowText()
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO pt_custom_rss_tasks (
			name, mode, enabled, cron_expr,
			rss_urls_enc, rss_url_count, rss_urls_masked,
			site_id, include_regex, exclude_regex, size_range,
			use_proxy, notify_enabled, use_filter, action,
			client_id, save_path, category, policy_json,
			last_run_at, last_status, last_message,
			last_downloaded_count, last_skipped_count, last_media_groups,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '', 0, 0, 0, ?, ?)
	`,
		task.Name, task.Mode, boolToInt(task.Enabled), task.CronExpr,
		rssEnc, len(task.RSSURLs), rssMasked,
		siteID, task.IncludeRegex, task.ExcludeRegex, task.SizeRange,
		boolToInt(task.UseProxy), boolToInt(task.NotifyEnabled), boolToInt(task.UseFilter), task.Action,
		clientID, task.SavePath, task.Category, string(policyBytes),
		now, now,
	)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return st.GetCustomRSSTask(ctx, id)
}

func (st *Store) UpdateCustomRSSTask(ctx context.Context, id int64, task CustomRSSTask) (*CustomRSSTask, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	var rssEnc string
	var err error
	rssCount := task.RSSURLCount
	rssMasked := task.RSSURLsMasked
	if len(task.RSSURLs) > 0 {
		rssEnc, err = st.cipher.encrypt(strings.Join(task.RSSURLs, "\n"))
		if err != nil {
			return nil, err
		}
		rssCount = len(task.RSSURLs)
		rssMasked = maskMultiRSSURLs(task.RSSURLs)
	} else if strings.TrimSpace(task.rawRSSURLsEnc) != "" {
		rssEnc = task.rawRSSURLsEnc
	} else {
		rssEnc = ""
		rssCount = 0
		rssMasked = ""
	}
	policyBytes, err := json.Marshal(task.Policy.Normalized())
	if err != nil {
		return nil, err
	}
	var siteID, clientID any
	if task.SiteID != nil && *task.SiteID > 0 {
		siteID = *task.SiteID
	}
	if task.ClientID != nil && *task.ClientID > 0 {
		clientID = *task.ClientID
	}
	now := st.nowText()
	res, err := st.writer.ExecContext(ctx, `
		UPDATE pt_custom_rss_tasks
		SET name = ?, mode = ?, enabled = ?, cron_expr = ?,
		    rss_urls_enc = ?, rss_url_count = ?, rss_urls_masked = ?,
		    site_id = ?, include_regex = ?, exclude_regex = ?, size_range = ?,
		    use_proxy = ?, notify_enabled = ?, use_filter = ?, action = ?,
		    client_id = ?, save_path = ?, category = ?, policy_json = ?,
		    updated_at = ?
		WHERE id = ?
	`,
		task.Name, task.Mode, boolToInt(task.Enabled), task.CronExpr,
		rssEnc, rssCount, rssMasked,
		siteID, task.IncludeRegex, task.ExcludeRegex, task.SizeRange,
		boolToInt(task.UseProxy), boolToInt(task.NotifyEnabled), boolToInt(task.UseFilter), task.Action,
		clientID, task.SavePath, task.Category, string(policyBytes),
		now, id,
	)
	if err != nil {
		return nil, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return nil, ErrNotFound
	}
	return st.GetCustomRSSTask(ctx, id)
}

func (st *Store) DeleteCustomRSSTask(ctx context.Context, id int64) error {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return err
	}
	_, _ = st.writer.ExecContext(ctx, `DELETE FROM pt_custom_rss_history WHERE task_id = ?`, id)
	_, _ = st.writer.ExecContext(ctx, `DELETE FROM pt_custom_rss_records WHERE task_id = ?`, id)
	res, err := st.writer.ExecContext(ctx, `DELETE FROM pt_custom_rss_tasks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return ErrNotFound
	}
	return nil
}

func (st *Store) UpdateCustomRSSTaskRunStats(ctx context.Context, id int64, status, msg string, downloaded, skipped, groups int) error {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return err
	}
	now := st.nowText()
	_, err := st.writer.ExecContext(ctx, `
		UPDATE pt_custom_rss_tasks
		SET last_run_at = ?, last_status = ?, last_message = ?,
		    last_downloaded_count = ?, last_skipped_count = ?, last_media_groups = ?,
		    updated_at = ?
		WHERE id = ?
	`, now, status, msg, downloaded, skipped, groups, now, id)
	return err
}

// GetCustomRSSTaskCounts returns map[task_id][3]int{recordCount, pendingCount, historyCount}.
func (st *Store) GetCustomRSSTaskCounts(ctx context.Context) (map[int64][3]int, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	out := make(map[int64][3]int)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT task_id, COUNT(1), SUM(CASE WHEN pending_json <> '' AND pending_json <> '{}' THEN 1 ELSE 0 END)
		FROM pt_custom_rss_records
		GROUP BY task_id
	`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var tid int64
		var total, pending int
		if err := rows.Scan(&tid, &total, &pending); err != nil {
			rows.Close()
			return nil, err
		}
		c := out[tid]
		c[0] = total
		c[1] = pending
		out[tid] = c
	}
	rows.Close()

	hRows, err := st.reader.QueryContext(ctx, `
		SELECT task_id, COUNT(1)
		FROM pt_custom_rss_history
		GROUP BY task_id
	`)
	if err != nil {
		return nil, err
	}
	for hRows.Next() {
		var tid int64
		var hCount int
		if err := hRows.Scan(&tid, &hCount); err != nil {
			hRows.Close()
			return nil, err
		}
		c := out[tid]
		c[2] = hCount
		out[tid] = c
	}
	hRows.Close()
	return out, nil
}

// ---------------- Pending Pool Encryption Helpers ----------------

func (st *Store) encodePendingJSON(p *PendingPool) (string, error) {
	if p == nil || len(p.Candidates) == 0 {
		return "", nil
	}
	cp := *p
	cp.Candidates = make([]PendingCandidateSnapshot, len(p.Candidates))
	for i, c := range p.Candidates {
		sc := c
		if sc.Enclosure != "" && !strings.HasPrefix(sc.Enclosure, encPrefix) {
			enc, err := st.cipher.encrypt(sc.Enclosure)
			if err != nil {
				return "", err
			}
			sc.Enclosure = enc
		}
		if sc.Link != "" && !strings.HasPrefix(sc.Link, encPrefix) {
			enc, err := st.cipher.encrypt(sc.Link)
			if err != nil {
				return "", err
			}
			sc.Link = enc
		}
		cp.Candidates[i] = sc
	}
	b, err := json.Marshal(&cp)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func (st *Store) decodePendingJSON(raw string) *PendingPool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return nil
	}
	var p PendingPool
	if err := json.Unmarshal([]byte(trimmed), &p); err != nil {
		return nil
	}
	if len(p.Candidates) == 0 {
		return nil
	}
	for i := range p.Candidates {
		if strings.HasPrefix(p.Candidates[i].Enclosure, encPrefix) {
			if plain, ok := st.cipher.decrypt(p.Candidates[i].Enclosure); ok {
				p.Candidates[i].Enclosure = plain
			} else {
				p.Candidates[i].Enclosure = ""
			}
		}
		if strings.HasPrefix(p.Candidates[i].Link, encPrefix) {
			if plain, ok := st.cipher.decrypt(p.Candidates[i].Link); ok {
				p.Candidates[i].Link = plain
			} else {
				p.Candidates[i].Link = ""
			}
		}
	}
	return &p
}

func isSensitiveRecordKey(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	if lk == "" {
		return false
	}
	for _, needle := range []string{"enclosure", "link", "url", "passkey", "rsskey", "cookie", "token", "secret", "auth"} {
		if strings.Contains(lk, needle) {
			return true
		}
	}
	return false
}

func sanitizeRecordValue(key string, v any) any {
	switch val := v.(type) {
	case string:
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return val
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "magnet:") {
			return maskRSSURL(val)
		}
		if isSensitiveRecordKey(key) {
			return maskSecret(val)
		}
		return val
	case map[string]any:
		return sanitizeRecordExtra(val)
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = sanitizeRecordValue(key, elem)
		}
		return out
	default:
		return v
	}
}

func sanitizeRecordExtra(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = sanitizeRecordValue(k, v)
	}
	return out
}

// ---------------- Records CRUD ----------------

func (st *Store) scanCustomRSSRecord(row rowScanner) (CustomRSSRecord, error) {
	var r CustomRSSRecord
	var pendingRaw, recRaw string
	err := row.Scan(
		&r.TaskID, &r.MediaKey, &r.Title, &r.TMDBID, &r.MediaType, &r.Season, &r.Slot,
		&r.QualityScoreVersion, &r.BestPriority, &r.BestUpgradePriority,
		&r.BestTorrentTitle, &r.BestSizeBytes, &r.LastAction,
		&pendingRaw, &recRaw, &r.UpdatedAt,
	)
	if err != nil {
		return r, err
	}
	r.Pending = st.decodePendingJSON(pendingRaw)
	if trimmed := strings.TrimSpace(recRaw); trimmed != "" && trimmed != "{}" {
		var extra map[string]any
		if json.Unmarshal([]byte(trimmed), &extra) == nil && extra != nil {
			r.Extra = extra
			if v, ok := extra["hit_count"]; ok {
				r.HitCount = anyToInt(v, 0)
			}
			if v, ok := extra["download_count"]; ok {
				r.DownloadCount = anyToInt(v, 0)
			}
			if v, ok := extra["last_reason"].(string); ok {
				r.LastReason = v
			}
		}
	}
	if r.BestTorrentTitle != "" {
		r.ShortQuality = ShortQualityLabel(r.BestTorrentTitle, r.BestSizeBytes)
	}
	return r, nil
}

const customRSSRecordSelectCols = `
	task_id, media_key, title, tmdb_id, media_type, season, slot,
	quality_score_version, best_priority, best_upgrade_priority,
	best_torrent_title, best_size_bytes, last_action,
	pending_json, record_json, updated_at
`

func (st *Store) LoadAllCustomRSSRecordsMap(ctx context.Context, taskID int64) (map[string]CustomRSSRecord, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `SELECT `+customRSSRecordSelectCols+` FROM pt_custom_rss_records WHERE task_id = ?`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]CustomRSSRecord)
	for rows.Next() {
		r, err := st.scanCustomRSSRecord(rows)
		if err != nil {
			return nil, err
		}
		out[r.MediaKey] = r
	}
	return out, rows.Err()
}

func (st *Store) ListCustomRSSRecords(ctx context.Context, taskID int64, f CustomRSSRecordsFilter) ([]CustomRSSRecord, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	where := []string{"task_id = ?"}
	args := []any{taskID}
	if f.PendingOnly {
		where = append(where, "pending_json <> '' AND pending_json <> '{}'")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + q + "%"
		where = append(where, "(title LIKE ? OR media_key LIKE ? OR best_torrent_title LIKE ?)")
		args = append(args, like, like, like)
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 300
	}
	args = append(args, limit)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT `+customRSSRecordSelectCols+`
		FROM pt_custom_rss_records
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY (CASE WHEN pending_json <> '' AND pending_json <> '{}' THEN 1 ELSE 0 END) DESC,
		         updated_at DESC, best_upgrade_priority DESC
		LIMIT ?
	`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CustomRSSRecord, 0)
	for rows.Next() {
		r, err := st.scanCustomRSSRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (st *Store) UpsertCustomRSSRecord(ctx context.Context, rec CustomRSSRecord) error {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return err
	}
	pendingStr, err := st.encodePendingJSON(rec.Pending)
	if err != nil {
		return err
	}
	extra := sanitizeRecordExtra(rec.Extra)
	if extra == nil {
		extra = make(map[string]any, 4)
	}
	extra["hit_count"] = rec.HitCount
	extra["download_count"] = rec.DownloadCount
	if rec.LastReason != "" {
		extra["last_reason"] = rec.LastReason
	}
	extraBytes, err := json.Marshal(extra)
	if err != nil {
		return err
	}
	updatedAt := strings.TrimSpace(rec.UpdatedAt)
	if updatedAt == "" {
		updatedAt = st.nowText()
	}
	if rec.QualityScoreVersion == 0 {
		rec.QualityScoreVersion = QualityScoreVersion
	}
	_, err = st.writer.ExecContext(ctx, `
		INSERT INTO pt_custom_rss_records (
			task_id, media_key, title, tmdb_id, media_type, season, slot,
			quality_score_version, best_priority, best_upgrade_priority,
			best_torrent_title, best_size_bytes, last_action,
			pending_json, record_json, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(task_id, media_key) DO UPDATE SET
			title = excluded.title,
			tmdb_id = excluded.tmdb_id,
			media_type = excluded.media_type,
			season = excluded.season,
			slot = excluded.slot,
			quality_score_version = excluded.quality_score_version,
			best_priority = excluded.best_priority,
			best_upgrade_priority = excluded.best_upgrade_priority,
			best_torrent_title = excluded.best_torrent_title,
			best_size_bytes = excluded.best_size_bytes,
			last_action = excluded.last_action,
			pending_json = excluded.pending_json,
			record_json = excluded.record_json,
			updated_at = excluded.updated_at
	`,
		rec.TaskID, rec.MediaKey, rec.Title, rec.TMDBID, rec.MediaType, rec.Season, rec.Slot,
		rec.QualityScoreVersion, rec.BestPriority, rec.BestUpgradePriority,
		rec.BestTorrentTitle, rec.BestSizeBytes, rec.LastAction,
		pendingStr, string(extraBytes), updatedAt,
	)
	return err
}

func (st *Store) DeleteCustomRSSRecord(ctx context.Context, taskID int64, mediaKey string) error {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return err
	}
	res, err := st.writer.ExecContext(ctx, `DELETE FROM pt_custom_rss_records WHERE task_id = ? AND media_key = ?`, taskID, mediaKey)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return ErrNotFound
	}
	return nil
}

func (st *Store) ClearPendingRecordsForTask(ctx context.Context, taskID int64) error {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return err
	}
	_, err := st.writer.ExecContext(ctx, `
		UPDATE pt_custom_rss_records
		SET pending_json = '',
		    last_action = CASE WHEN last_action = 'deferred' THEN '' ELSE last_action END
		WHERE task_id = ? AND pending_json <> ''
	`, taskID)
	return err
}

// ---------------- History CRUD ----------------

func (st *Store) InsertCustomRSSHistory(ctx context.Context, item CustomRSSHistoryItem) (CustomRSSHistoryItem, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return item, err
	}
	if strings.TrimSpace(item.CreatedAt) == "" {
		item.CreatedAt = st.nowText()
	}
	res, err := st.writer.ExecContext(ctx, `
		INSERT INTO pt_custom_rss_history (
			task_id, item_key, media_key, title, torrent_title,
			media_type, year, season, tmdb_id, action, priority,
			message, dry_run, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		item.TaskID, item.ItemKey, item.MediaKey, item.Title, item.TorrentTitle,
		item.MediaType, item.Year, item.Season, item.TMDBID, item.Action, item.Priority,
		item.Message, boolToInt(item.DryRun), item.CreatedAt,
	)
	if err != nil {
		return item, err
	}
	id, _ := res.LastInsertId()
	item.ID = id
	return item, nil
}

func (st *Store) LoadNonDryRunHistory(ctx context.Context, taskID int64) ([]CustomRSSHistoryItem, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, task_id, item_key, media_key, title, torrent_title,
		       media_type, year, season, tmdb_id, action, priority,
		       message, dry_run, created_at
		FROM pt_custom_rss_history
		WHERE task_id = ? AND dry_run = 0
		ORDER BY created_at DESC, id DESC
	`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CustomRSSHistoryItem, 0)
	for rows.Next() {
		var h CustomRSSHistoryItem
		var dryInt int
		if err := rows.Scan(
			&h.ID, &h.TaskID, &h.ItemKey, &h.MediaKey, &h.Title, &h.TorrentTitle,
			&h.MediaType, &h.Year, &h.Season, &h.TMDBID, &h.Action, &h.Priority,
			&h.Message, &dryInt, &h.CreatedAt,
		); err != nil {
			return nil, err
		}
		h.DryRun = dryInt != 0
		out = append(out, h)
	}
	return out, rows.Err()
}

func (st *Store) HasCustomRSSHistoryItemKey(ctx context.Context, taskID int64, itemKey string) (bool, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return false, err
	}
	if strings.TrimSpace(itemKey) == "" {
		return false, nil
	}
	var cnt int
	err := st.reader.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM pt_custom_rss_history
		WHERE task_id = ? AND item_key = ? AND dry_run = 0
	`, taskID, itemKey).Scan(&cnt)
	return cnt > 0, err
}

func (st *Store) ListCustomRSSHistory(ctx context.Context, taskID int64, f CustomRSSHistoryFilter) (*CustomRSSHistoryResult, error) {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return nil, err
	}
	if f.Page < 1 {
		f.Page = 1
	}
	if f.PageSize <= 0 {
		f.PageSize = 50
	}
	if f.PageSize > 200 {
		f.PageSize = 200
	}

	where := []string{"task_id = ?"}
	args := []any{taskID}
	if act := strings.TrimSpace(f.Action); act != "" {
		where = append(where, "action = ?")
		args = append(args, act)
	}
	if f.DryRun != nil {
		where = append(where, "dry_run = ?")
		args = append(args, boolToInt(*f.DryRun))
	}
	clause := " WHERE " + strings.Join(where, " AND ")

	var total int
	if err := st.reader.QueryRowContext(ctx, `SELECT COUNT(1) FROM pt_custom_rss_history`+clause, args...).Scan(&total); err != nil {
		return nil, err
	}
	offset := (f.Page - 1) * f.PageSize
	qArgs := append(append([]any{}, args...), f.PageSize, offset)
	rows, err := st.reader.QueryContext(ctx, `
		SELECT id, task_id, item_key, media_key, title, torrent_title,
		       media_type, year, season, tmdb_id, action, priority,
		       message, dry_run, created_at
		FROM pt_custom_rss_history`+clause+`
		ORDER BY created_at DESC, id DESC
		LIMIT ? OFFSET ?
	`, qArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]CustomRSSHistoryItem, 0)
	for rows.Next() {
		var h CustomRSSHistoryItem
		var dryInt int
		if err := rows.Scan(
			&h.ID, &h.TaskID, &h.ItemKey, &h.MediaKey, &h.Title, &h.TorrentTitle,
			&h.MediaType, &h.Year, &h.Season, &h.TMDBID, &h.Action, &h.Priority,
			&h.Message, &dryInt, &h.CreatedAt,
		); err != nil {
			return nil, err
		}
		h.DryRun = dryInt != 0
		items = append(items, h)
	}
	return &CustomRSSHistoryResult{
		Items:    items,
		Total:    total,
		Page:     f.Page,
		PageSize: f.PageSize,
	}, rows.Err()
}

func (st *Store) DeleteCustomRSSHistory(ctx context.Context, taskID, historyID int64) error {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return err
	}
	res, err := st.writer.ExecContext(ctx, `DELETE FROM pt_custom_rss_history WHERE task_id = ? AND id = ?`, taskID, historyID)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return ErrNotFound
	}
	return nil
}

func (st *Store) PruneCustomRSSDryRunHistory(ctx context.Context, taskID int64, limit int) error {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return err
	}
	if limit <= 0 {
		limit = 100
	}
	_, err := st.writer.ExecContext(ctx, `
		DELETE FROM pt_custom_rss_history
		WHERE task_id = ? AND dry_run = 1 AND id NOT IN (
			SELECT id FROM pt_custom_rss_history
			WHERE task_id = ? AND dry_run = 1
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		)
	`, taskID, taskID, limit)
	return err
}

func (st *Store) PruneCustomRSSHistory(ctx context.Context, taskID int64, limit int) error {
	if err := st.EnsureCustomRSSSchema(ctx); err != nil {
		return err
	}
	if limit < MinHistoryLimit {
		limit = MinHistoryLimit
	}
	// Never keep download_failed rows in history (1:1 parity with RssQualitySubscribe).
	_, _ = st.writer.ExecContext(ctx, `DELETE FROM pt_custom_rss_history WHERE task_id = ? AND action = 'download_failed'`, taskID)
	if _, err := st.writer.ExecContext(ctx, `
		DELETE FROM pt_custom_rss_history
		WHERE task_id = ? AND dry_run = 0 AND id NOT IN (
			SELECT id FROM pt_custom_rss_history
			WHERE task_id = ? AND dry_run = 0
			ORDER BY created_at DESC, id DESC
			LIMIT ?
		)
	`, taskID, taskID, limit); err != nil {
		return err
	}
	dryLimit := 100
	if limit < dryLimit {
		dryLimit = limit
	}
	return st.PruneCustomRSSDryRunHistory(ctx, taskID, dryLimit)
}

func anyToInt(v any, def int) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	}
	return def
}
