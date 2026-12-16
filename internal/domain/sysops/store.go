package sysops

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

type columnDef struct {
	name string
	ddl  string
}

// Store persists sysops governance state across mediahub.db and telemetry.db
// using strict Reader/Writer separation with an in-memory fallback when DB handles are nil.
type Store struct {
	mhReader  *sql.DB
	mhWriter  *sql.DB
	mhPath    string
	telReader *sql.DB
	telWriter *sql.DB
	telPath   string
	nowFn     func() time.Time

	schemaMu    sync.Mutex
	schemaReady bool

	mhWriteMu  sync.Mutex
	telWriteMu sync.Mutex

	memMu            sync.RWMutex
	memAuditLogs     []AuditRecord
	memAuditNextID   int64
	memScrapeEvents  []ScrapeEvent
	memScrapeNextID  int64
	memRiskRules     *RiskRules
	memRiskEvents    []RiskEvent
	memRiskNextID    int64
	memLastRiskCheck string
	memUsersMeta     map[string]ManagedUser
	memInvites       map[string]Invite
}

// NewStore creates a sysops Store. Any nil DB pair gracefully falls back to in-memory storage.
func NewStore(mhReader, mhWriter *sql.DB, mhPath string, telReader, telWriter *sql.DB, telPath string, nowFn func() time.Time) *Store {
	if mhReader == nil && mhWriter != nil {
		mhReader = mhWriter
	}
	if telReader == nil && telWriter != nil {
		telReader = telWriter
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &Store{
		mhReader:     mhReader,
		mhWriter:     mhWriter,
		mhPath:       strings.TrimSpace(mhPath),
		telReader:    telReader,
		telWriter:    telWriter,
		telPath:      strings.TrimSpace(telPath),
		nowFn:        nowFn,
		memUsersMeta: make(map[string]ManagedUser),
		memInvites:   make(map[string]Invite),
	}
}

func (s *Store) hasMediaHubSQL() bool {
	return s != nil && s.mhWriter != nil && s.mhReader != nil
}

func (s *Store) hasTelemetrySQL() bool {
	return s != nil && s.telWriter != nil && s.telReader != nil
}

// EnsureSchema idempotently ensures all sysops tables, columns, and indexes exist
// in both telemetry.db and mediahub.db.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.schemaMu.Lock()
	defer s.schemaMu.Unlock()
	if s.schemaReady {
		return nil
	}

	if s.hasTelemetrySQL() {
		if err := s.ensureTelemetrySchema(ctx); err != nil {
			return err
		}
	}
	if s.hasMediaHubSQL() {
		if err := s.ensureMediaHubSchema(ctx); err != nil {
			return err
		}
	}

	s.schemaReady = true
	return nil
}

func (s *Store) ensureTelemetrySchema(ctx context.Context) error {
	s.telWriteMu.Lock()
	defer s.telWriteMu.Unlock()

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS audit_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp REAL NOT NULL DEFAULT 0,
			datetime TEXT NOT NULL DEFAULT '',
			user_id TEXT NOT NULL DEFAULT '',
			user_name TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			resource_type TEXT NOT NULL DEFAULT '',
			resource_id TEXT NOT NULL DEFAULT '',
			ip_address TEXT NOT NULL DEFAULT '',
			user_agent TEXT NOT NULL DEFAULT '',
			details TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'success',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_logs_created_at ON audit_logs (created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_logs_action ON audit_logs (action, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_logs_user_id ON audit_logs (user_id, created_at)`,
		`CREATE TABLE IF NOT EXISTS emby_scrape_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			item_key TEXT NOT NULL,
			event_type TEXT NOT NULL DEFAULT '',
			detail_json TEXT NOT NULL DEFAULT '{}',
			occurred_at REAL NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_emby_scrape_events_created_at ON emby_scrape_events (created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_emby_scrape_events_item_key ON emby_scrape_events (item_key, id)`,
	}
	for _, stmt := range stmts {
		if _, err := s.telWriter.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("sysops ensure telemetry schema: %w", err)
		}
	}
	return nil
}

func (s *Store) ensureMediaHubSchema(ctx context.Context) error {
	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()

	stmts := []string{
		`CREATE TABLE IF NOT EXISTS risk_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			rule_key TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			max_concurrent INTEGER NOT NULL DEFAULT 3,
			action TEXT NOT NULL DEFAULT 'warn',
			enabled INTEGER NOT NULL DEFAULT 1,
			config_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_risk_rules_enabled ON risk_rules (enabled)`,
		`CREATE TABLE IF NOT EXISTS risk_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			rule_key TEXT NOT NULL DEFAULT '',
			user_id TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL DEFAULT '',
			severity TEXT NOT NULL DEFAULT 'warn',
			reason TEXT NOT NULL DEFAULT '',
			details_json TEXT NOT NULL DEFAULT '{}',
			resolved INTEGER NOT NULL DEFAULT 0,
			resolved_by TEXT NOT NULL DEFAULT '',
			resolved_at TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_risk_events_user ON risk_events (user_id, id DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_risk_events_created ON risk_events (created_at DESC)`,
		`CREATE TABLE IF NOT EXISTS refiner_items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT 'Movie',
			library_id TEXT NOT NULL DEFAULT '',
			library_name TEXT NOT NULL DEFAULT '',
			tmdb_id TEXT NOT NULL DEFAULT '',
			file_path TEXT NOT NULL DEFAULT '',
			dir_path TEXT NOT NULL DEFAULT '',
			is_strm INTEGER NOT NULL DEFAULT 0,
			storage_type TEXT NOT NULL DEFAULT '',
			cloud115_file_id TEXT NOT NULL DEFAULT '',
			cloud115_cid TEXT NOT NULL DEFAULT '',
			resolution TEXT NOT NULL DEFAULT '',
			video_codec TEXT NOT NULL DEFAULT '',
			audio_codec TEXT NOT NULL DEFAULT '',
			bitrate INTEGER NOT NULL DEFAULT 0,
			size_bytes INTEGER NOT NULL DEFAULT 0,
			has_hdr INTEGER NOT NULL DEFAULT 0,
			has_dovi INTEGER NOT NULL DEFAULT 0,
			current_quality TEXT NOT NULL DEFAULT '',
			target_quality TEXT NOT NULL DEFAULT '',
			score INTEGER NOT NULL DEFAULT 0,
			upgrade_candidate INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT 'indexed',
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_refiner_items_candidate ON refiner_items (upgrade_candidate, score)`,
		`CREATE TABLE IF NOT EXISTS user_expiries (
			user_id TEXT PRIMARY KEY,
			username TEXT NOT NULL DEFAULT '',
			expire_at TEXT NOT NULL DEFAULT '',
			is_vip INTEGER NOT NULL DEFAULT 0,
			admin_disabled INTEGER NOT NULL DEFAULT 0,
			grace_days INTEGER NOT NULL DEFAULT 0,
			last_notified_at TEXT NOT NULL DEFAULT '',
			note TEXT NOT NULL DEFAULT '',
			updated_by TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_user_expiries_expire_at ON user_expiries (expire_at)`,
		`CREATE TABLE IF NOT EXISTS users_meta (
			user_id TEXT PRIMARY KEY,
			expire_date TEXT NOT NULL DEFAULT '',
			note TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			max_concurrent INTEGER NOT NULL DEFAULT 0,
			risk_level TEXT NOT NULL DEFAULT 'safe',
			is_vip INTEGER NOT NULL DEFAULT 0,
			points INTEGER NOT NULL DEFAULT 0,
			block_routes TEXT NOT NULL DEFAULT '',
			allow_routes TEXT NOT NULL DEFAULT '',
			remark TEXT NOT NULL DEFAULT '',
			admin_disabled INTEGER NOT NULL DEFAULT 0,
			req_free INTEGER NOT NULL DEFAULT 0,
			req_free_count INTEGER NOT NULL DEFAULT -1,
			tags TEXT NOT NULL DEFAULT '',
			admin_enabled_folders TEXT NOT NULL DEFAULT '',
			hidden_libraries TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS invite_codes (
			code TEXT PRIMARY KEY,
			days INTEGER NOT NULL DEFAULT 0,
			used_count INTEGER NOT NULL DEFAULT 0,
			max_uses INTEGER NOT NULL DEFAULT 1,
			status INTEGER NOT NULL DEFAULT 0,
			template_user_id TEXT NOT NULL DEFAULT '',
			invite_type TEXT NOT NULL DEFAULT 'register',
			routes TEXT NOT NULL DEFAULT '',
			route_mode TEXT NOT NULL DEFAULT 'block',
			req_free INTEGER NOT NULL DEFAULT 0,
			req_free_count INTEGER NOT NULL DEFAULT -1,
			used_by TEXT NOT NULL DEFAULT '',
			used_at TEXT NOT NULL DEFAULT '',
			created_by TEXT NOT NULL DEFAULT '',
			expires_at TEXT NOT NULL DEFAULT '',
			note TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_invite_codes_status ON invite_codes (status, created_at DESC)`,
	}
	for _, stmt := range stmts {
		if _, err := s.mhWriter.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("sysops ensure mediahub schema: %w", err)
		}
	}

	if err := ensureTableColumns(ctx, s.mhWriter, "users_meta", []columnDef{
		{name: "expire_date", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "note", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "created_at", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "max_concurrent", ddl: "INTEGER NOT NULL DEFAULT 0"},
		{name: "risk_level", ddl: "TEXT NOT NULL DEFAULT 'safe'"},
		{name: "is_vip", ddl: "INTEGER NOT NULL DEFAULT 0"},
		{name: "points", ddl: "INTEGER NOT NULL DEFAULT 0"},
		{name: "block_routes", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "allow_routes", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "remark", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "admin_disabled", ddl: "INTEGER NOT NULL DEFAULT 0"},
		{name: "req_free", ddl: "INTEGER NOT NULL DEFAULT 0"},
		{name: "req_free_count", ddl: "INTEGER NOT NULL DEFAULT -1"},
		{name: "tags", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "admin_enabled_folders", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "hidden_libraries", ddl: "TEXT NOT NULL DEFAULT ''"},
		{name: "updated_at", ddl: "TEXT NOT NULL DEFAULT ''"},
	}); err != nil {
		return err
	}

	if err := ensureTableColumns(ctx, s.mhWriter, "invite_codes", []columnDef{
		{name: "note", ddl: "TEXT NOT NULL DEFAULT ''"},
	}); err != nil {
		return err
	}

	return nil
}

func ensureTableColumns(ctx context.Context, writer *sql.DB, table string, cols []columnDef) error {
	rows, err := writer.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info(%s)`, quoteIdent(table)))
	if err != nil {
		return fmt.Errorf("pragma table_info(%s): %w", table, err)
	}
	existing := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, ctype string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan table_info(%s): %w", table, err)
		}
		existing[strings.ToLower(name)] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	for _, c := range cols {
		if existing[strings.ToLower(c.name)] {
			continue
		}
		alter := fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, quoteIdent(table), quoteIdent(c.name), c.ddl)
		if _, err := writer.ExecContext(ctx, alter); err != nil {
			return fmt.Errorf("alter table %s add column %s: %w", table, c.name, err)
		}
	}
	return nil
}

func quoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}

func formatTimeUTC(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.UTC().Format(SQLiteTimeLayout)
}

func parseTimeFlexible(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, false
	}
	layouts := []string{
		SQLiteTimeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, trimmed); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func normalizeLimitOffset(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// ---------------- Audit Store Operations ----------------

func (s *Store) InsertAudit(ctx context.Context, entry AuditEntry) (AuditRecord, error) {
	cleaned := SanitizeAuditEntry(entry)
	if cleaned.Action == "" {
		return AuditRecord{}, fmt.Errorf("%w: audit action is required", ErrInvalidArgument)
	}
	now := cleaned.CreatedAt
	if now.IsZero() {
		now = s.nowFn().UTC()
	} else {
		now = now.UTC()
	}
	createdAt := formatTimeUTC(now)
	ts := float64(now.UnixNano()) / 1e9

	rec := AuditRecord{
		Timestamp:    ts,
		Datetime:     createdAt,
		UserID:       cleaned.UserID,
		UserName:     cleaned.UserName,
		Action:       cleaned.Action,
		ResourceType: cleaned.ResourceType,
		ResourceID:   cleaned.ResourceID,
		IPAddress:    cleaned.IPAddress,
		UserAgent:    cleaned.UserAgent,
		Details:      cleaned.Details,
		Status:       cleaned.Status,
		CreatedAt:    createdAt,
	}

	if !s.hasTelemetrySQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memAuditNextID++
		rec.ID = s.memAuditNextID
		s.memAuditLogs = append(s.memAuditLogs, rec)
		return rec, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return AuditRecord{}, err
	}
	s.telWriteMu.Lock()
	defer s.telWriteMu.Unlock()

	res, err := s.telWriter.ExecContext(ctx, `
		INSERT INTO audit_logs (
			timestamp, datetime, user_id, user_name, action,
			resource_type, resource_id, ip_address, user_agent, details, status, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.Timestamp, rec.Datetime, rec.UserID, rec.UserName, rec.Action,
		rec.ResourceType, rec.ResourceID, rec.IPAddress, rec.UserAgent, rec.Details, rec.Status, rec.CreatedAt)
	if err != nil {
		return AuditRecord{}, fmt.Errorf("insert audit_logs: %w", err)
	}
	if id, err := res.LastInsertId(); err == nil {
		rec.ID = id
	}
	return rec, nil
}

func (s *Store) QueryAuditLogs(ctx context.Context, f AuditFilter) (AuditListResponse, error) {
	limit, offset := normalizeLimitOffset(f.Limit, f.Offset)
	sinceNorm := ""
	if f.Since != "" {
		if t, ok := parseTimeFlexible(f.Since); ok {
			sinceNorm = formatTimeUTC(t)
		} else {
			sinceNorm = strings.TrimSpace(f.Since)
		}
	}

	if !s.hasTelemetrySQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		filtered := make([]AuditRecord, 0, len(s.memAuditLogs))
		actorLower := strings.ToLower(strings.TrimSpace(f.Actor))
		actionTrim := strings.TrimSpace(f.Action)
		statusTrim := strings.TrimSpace(f.Status)
		resTypeTrim := strings.TrimSpace(f.ResourceType)
		qLower := strings.ToLower(strings.TrimSpace(f.Query))

		for i := len(s.memAuditLogs) - 1; i >= 0; i-- {
			row := s.memAuditLogs[i]
			if actorLower != "" && strings.ToLower(row.UserID) != actorLower && strings.ToLower(row.UserName) != actorLower {
				continue
			}
			if actionTrim != "" && row.Action != actionTrim {
				continue
			}
			if statusTrim != "" && row.Status != statusTrim {
				continue
			}
			if resTypeTrim != "" && row.ResourceType != resTypeTrim {
				continue
			}
			if sinceNorm != "" && row.CreatedAt < sinceNorm {
				continue
			}
			if qLower != "" {
				haystack := strings.ToLower(strings.Join([]string{
					row.UserID, row.UserName, row.Action, row.ResourceType, row.ResourceID, row.Details, row.IPAddress,
				}, " "))
				if !strings.Contains(haystack, qLower) {
					continue
				}
			}
			filtered = append(filtered, row)
		}
		total := len(filtered)
		if offset >= total {
			return AuditListResponse{Status: "success", Items: []AuditRecord{}, Total: total, Limit: limit, Offset: offset}, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return AuditListResponse{
			Status: "success",
			Items:  filtered[offset:end],
			Total:  total,
			Limit:  limit,
			Offset: offset,
		}, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return AuditListResponse{}, err
	}

	where, args := buildAuditWhere(f, sinceNorm)
	var total int
	countQ := `SELECT COUNT(1) FROM audit_logs` + where
	if err := s.telReader.QueryRowContext(ctx, countQ, args...).Scan(&total); err != nil {
		return AuditListResponse{}, fmt.Errorf("count audit_logs: %w", err)
	}

	query := `SELECT id, timestamp, datetime, COALESCE(user_id,''), COALESCE(user_name,''), action,
		COALESCE(resource_type,''), COALESCE(resource_id,''), COALESCE(ip_address,''),
		COALESCE(user_agent,''), COALESCE(details,''), COALESCE(status,'success'), created_at
		FROM audit_logs` + where + ` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.telReader.QueryContext(ctx, query, qArgs...)
	if err != nil {
		return AuditListResponse{}, fmt.Errorf("query audit_logs: %w", err)
	}
	defer rows.Close()

	items := make([]AuditRecord, 0, limit)
	for rows.Next() {
		var r AuditRecord
		if err := rows.Scan(
			&r.ID, &r.Timestamp, &r.Datetime, &r.UserID, &r.UserName, &r.Action,
			&r.ResourceType, &r.ResourceID, &r.IPAddress, &r.UserAgent, &r.Details, &r.Status, &r.CreatedAt,
		); err != nil {
			return AuditListResponse{}, fmt.Errorf("scan audit_logs: %w", err)
		}
		items = append(items, r)
	}
	if err := rows.Err(); err != nil {
		return AuditListResponse{}, err
	}
	return AuditListResponse{
		Status: "success",
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

func buildAuditWhere(f AuditFilter, sinceNorm string) (string, []any) {
	var clauses []string
	var args []any

	if actor := strings.TrimSpace(f.Actor); actor != "" {
		clauses = append(clauses, `(LOWER(COALESCE(user_id,'')) = LOWER(?) OR LOWER(COALESCE(user_name,'')) = LOWER(?))`)
		args = append(args, actor, actor)
	}
	if action := strings.TrimSpace(f.Action); action != "" {
		clauses = append(clauses, `action = ?`)
		args = append(args, action)
	}
	if status := strings.TrimSpace(f.Status); status != "" {
		clauses = append(clauses, `status = ?`)
		args = append(args, status)
	}
	if rt := strings.TrimSpace(f.ResourceType); rt != "" {
		clauses = append(clauses, `resource_type = ?`)
		args = append(args, rt)
	}
	if sinceNorm != "" {
		clauses = append(clauses, `created_at >= ?`)
		args = append(args, sinceNorm)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		pat := "%" + q + "%"
		clauses = append(clauses, `(COALESCE(user_id,'') LIKE ? OR COALESCE(user_name,'') LIKE ? OR action LIKE ? OR COALESCE(resource_type,'') LIKE ? OR COALESCE(resource_id,'') LIKE ? OR COALESCE(details,'') LIKE ? OR COALESCE(ip_address,'') LIKE ?)`)
		args = append(args, pat, pat, pat, pat, pat, pat, pat)
	}
	if len(clauses) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (s *Store) GetAuditSummary(ctx context.Context) (AuditSummaryResponse, error) {
	now := s.nowFn().UTC()
	cutoff24h := formatTimeUTC(now.Add(-24 * time.Hour))
	resp := AuditSummaryResponse{
		Status:         "success",
		ByAction:       []AuditCountBucket{},
		ByStatus:       []AuditCountBucket{},
		TopActors:      []AuditCountBucket{},
		GeneratedAtUTC: formatTimeUTC(now),
	}

	if !s.hasTelemetrySQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		actionMap := make(map[string]int)
		statusMap := make(map[string]int)
		actorMap := make(map[string]int)
		for _, r := range s.memAuditLogs {
			resp.Total++
			if r.CreatedAt >= cutoff24h {
				resp.Last24h++
			}
			actionMap[r.Action]++
			statusMap[r.Status]++
			actor := r.UserName
			if actor == "" {
				actor = r.UserID
			}
			if actor == "" {
				actor = "system"
			}
			actorMap[actor]++
		}
		resp.ByAction = mapToBuckets(actionMap, 20)
		resp.ByStatus = mapToBuckets(statusMap, 10)
		resp.TopActors = mapToBuckets(actorMap, 10)
		return resp, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return AuditSummaryResponse{}, err
	}

	if err := s.telReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM audit_logs`).Scan(&resp.Total); err != nil {
		return AuditSummaryResponse{}, fmt.Errorf("count audit_logs: %w", err)
	}
	if err := s.telReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM audit_logs WHERE created_at >= ?`, cutoff24h).Scan(&resp.Last24h); err != nil {
		return AuditSummaryResponse{}, fmt.Errorf("count recent audit_logs: %w", err)
	}

	var err error
	if resp.ByAction, err = queryGroupedCounts(ctx, s.telReader, `SELECT action, COUNT(1) AS cnt FROM audit_logs GROUP BY action ORDER BY cnt DESC, action ASC LIMIT 20`); err != nil {
		return AuditSummaryResponse{}, err
	}
	if resp.ByStatus, err = queryGroupedCounts(ctx, s.telReader, `SELECT COALESCE(NULLIF(status,''),'success'), COUNT(1) AS cnt FROM audit_logs GROUP BY 1 ORDER BY cnt DESC LIMIT 10`); err != nil {
		return AuditSummaryResponse{}, err
	}
	if resp.TopActors, err = queryGroupedCounts(ctx, s.telReader, `SELECT COALESCE(NULLIF(user_name,''), NULLIF(user_id,''), 'system'), COUNT(1) AS cnt FROM audit_logs GROUP BY 1 ORDER BY cnt DESC LIMIT 10`); err != nil {
		return AuditSummaryResponse{}, err
	}
	return resp, nil
}

func queryGroupedCounts(ctx context.Context, db *sql.DB, query string, args ...any) ([]AuditCountBucket, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuditCountBucket, 0)
	for rows.Next() {
		var b AuditCountBucket
		if err := rows.Scan(&b.Key, &b.Count); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func mapToBuckets(m map[string]int, limit int) []AuditCountBucket {
	out := make([]AuditCountBucket, 0, len(m))
	for k, v := range m {
		out = append(out, AuditCountBucket{Key: k, Count: v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ---------------- Risk Store Operations ----------------

func defaultRiskRules() RiskRules {
	return RiskRules{
		Enabled:              true,
		DryRun:               false,
		MaxConcurrentStreams: 2,
		MaxConcurrentDevices: 2,
		MaxConcurrentIPs:     2,
		ExemptAdmins:         true,
		AutoDisableUser:      true,
		PlayingOnly:          true,
		CooldownMinutes:      30,
		WhitelistUserIDs:     []string{},
	}
}

type riskRulesConfigEnvelope struct {
	RiskRules
	LastCheckedAt string `json:"last_checked_at,omitempty"`
}

func (s *Store) GetRiskRules(ctx context.Context) (RiskRules, string, error) {
	if !s.hasMediaHubSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		if s.memRiskRules == nil {
			return defaultRiskRules(), s.memLastRiskCheck, nil
		}
		cp := *s.memRiskRules
		cp.WhitelistUserIDs = append([]string{}, s.memRiskRules.WhitelistUserIDs...)
		return cp, s.memLastRiskCheck, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return RiskRules{}, "", err
	}
	var raw string
	var enabledInt, maxConcurrent int
	err := s.mhReader.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}'), COALESCE(enabled,1), COALESCE(max_concurrent,3) FROM risk_rules WHERE rule_key = 'default'`).Scan(&raw, &enabledInt, &maxConcurrent)
	if err == sql.ErrNoRows {
		return defaultRiskRules(), "", nil
	}
	if err != nil {
		return RiskRules{}, "", fmt.Errorf("query risk_rules: %w", err)
	}
	env := riskRulesConfigEnvelope{RiskRules: defaultRiskRules()}
	if strings.TrimSpace(raw) != "" && strings.TrimSpace(raw) != "{}" {
		if err := json.Unmarshal([]byte(raw), &env); err != nil {
			return RiskRules{}, "", fmt.Errorf("decode risk_rules: %w", err)
		}
	} else {
		env.Enabled = enabledInt != 0
		env.MaxConcurrentStreams = maxConcurrent
	}
	if env.WhitelistUserIDs == nil {
		env.WhitelistUserIDs = []string{}
	}
	return env.RiskRules, env.LastCheckedAt, nil
}

func (s *Store) SaveRiskRules(ctx context.Context, rules RiskRules) (RiskRules, error) {
	if rules.WhitelistUserIDs == nil {
		rules.WhitelistUserIDs = []string{}
	}
	nowStr := formatTimeUTC(s.nowFn().UTC())
	rules.UpdatedAt = nowStr

	if !s.hasMediaHubSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		cp := rules
		cp.WhitelistUserIDs = append([]string{}, rules.WhitelistUserIDs...)
		s.memRiskRules = &cp
		return cp, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return RiskRules{}, err
	}
	_, prevChecked, _ := s.GetRiskRules(ctx)
	env := riskRulesConfigEnvelope{
		RiskRules:     rules,
		LastCheckedAt: prevChecked,
	}
	encoded, err := json.Marshal(env)
	if err != nil {
		return RiskRules{}, err
	}
	enabledInt := 0
	if rules.Enabled {
		enabledInt = 1
	}
	action := "warn"
	if rules.AutoDisableUser && !rules.DryRun {
		action = "block"
	}

	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()
	_, err = s.mhWriter.ExecContext(ctx, `
		INSERT INTO risk_rules (rule_key, name, description, max_concurrent, action, enabled, config_json, created_at, updated_at)
		VALUES ('default', 'Concurrent Playback Risk', 'Multi-device and multi-IP concurrency policy', ?, ?, ?, ?, ?, ?)
		ON CONFLICT(rule_key) DO UPDATE SET
			max_concurrent = excluded.max_concurrent,
			action = excluded.action,
			enabled = excluded.enabled,
			config_json = excluded.config_json,
			updated_at = excluded.updated_at
	`, rules.MaxConcurrentStreams, action, enabledInt, string(encoded), nowStr, nowStr)
	if err != nil {
		return RiskRules{}, fmt.Errorf("save risk_rules: %w", err)
	}
	return rules, nil
}

func (s *Store) SetLastRiskCheck(ctx context.Context, checkedAt string) error {
	if !s.hasMediaHubSQL() {
		s.memMu.Lock()
		s.memLastRiskCheck = checkedAt
		s.memMu.Unlock()
		return nil
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	rules, _, err := s.GetRiskRules(ctx)
	if err != nil {
		return err
	}
	nowStr := formatTimeUTC(s.nowFn().UTC())
	env := riskRulesConfigEnvelope{
		RiskRules:     rules,
		LastCheckedAt: checkedAt,
	}
	encoded, _ := json.Marshal(env)
	enabledInt := 0
	if rules.Enabled {
		enabledInt = 1
	}
	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()
	_, err = s.mhWriter.ExecContext(ctx, `
		INSERT INTO risk_rules (rule_key, name, description, max_concurrent, action, enabled, config_json, created_at, updated_at)
		VALUES ('default', 'Concurrent Playback Risk', 'Multi-device and multi-IP concurrency policy', ?, 'warn', ?, ?, ?, ?)
		ON CONFLICT(rule_key) DO UPDATE SET config_json = excluded.config_json, updated_at = excluded.updated_at
	`, rules.MaxConcurrentStreams, enabledInt, string(encoded), nowStr, nowStr)
	return err
}

type riskEventDetails struct {
	ConcurrentStreams int      `json:"concurrent_streams"`
	UniqueDevices     int      `json:"unique_devices"`
	UniqueIPs         int      `json:"unique_ips"`
	IPs               []string `json:"ips"`
	Devices           []string `json:"devices"`
	DryRun            bool     `json:"dry_run"`
}

func (s *Store) InsertRiskEvent(ctx context.Context, ev RiskEvent) (RiskEvent, error) {
	if ev.CreatedAt == "" {
		ev.CreatedAt = formatTimeUTC(s.nowFn().UTC())
	}
	if ev.IPs == nil {
		ev.IPs = []string{}
	}
	if ev.Devices == nil {
		ev.Devices = []string{}
	}

	if !s.hasMediaHubSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memRiskNextID++
		ev.ID = s.memRiskNextID
		s.memRiskEvents = append(s.memRiskEvents, ev)
		return ev, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return RiskEvent{}, err
	}
	detailsJSON, _ := json.Marshal(riskEventDetails{
		ConcurrentStreams: ev.ConcurrentStreams,
		UniqueDevices:     ev.UniqueDevices,
		UniqueIPs:         ev.UniqueIPs,
		IPs:               ev.IPs,
		Devices:           ev.Devices,
		DryRun:            ev.DryRun,
	})
	severity := "warn"
	if ev.Action == "blocked" {
		severity = "high"
	} else if ev.DryRun {
		severity = "dry_run"
	}
	resInt := 0
	if ev.Resolved {
		resInt = 1
	}

	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()
	res, err := s.mhWriter.ExecContext(ctx, `
		INSERT INTO risk_events (
			rule_key, user_id, username, action, severity, reason,
			details_json, resolved, resolved_by, resolved_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, ev.RuleType, ev.UserID, ev.Username, ev.Action, severity, ev.Reason,
		string(detailsJSON), resInt, ev.ResolvedBy, ev.ResolvedAt, ev.CreatedAt)
	if err != nil {
		return RiskEvent{}, fmt.Errorf("insert risk_events: %w", err)
	}
	if id, err := res.LastInsertId(); err == nil {
		ev.ID = id
	}
	return ev, nil
}

func (s *Store) ListRiskEvents(ctx context.Context, f RiskEventFilter) ([]RiskEvent, int, error) {
	limit, offset := normalizeLimitOffset(f.Limit, f.Offset)
	if !s.hasMediaHubSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		filtered := make([]RiskEvent, 0, len(s.memRiskEvents))
		for i := len(s.memRiskEvents) - 1; i >= 0; i-- {
			ev := s.memRiskEvents[i]
			if f.UserID != "" && ev.UserID != f.UserID {
				continue
			}
			if f.Action != "" && ev.Action != f.Action {
				continue
			}
			if f.Resolved != nil && ev.Resolved != *f.Resolved {
				continue
			}
			filtered = append(filtered, ev)
		}
		total := len(filtered)
		if offset >= total {
			return []RiskEvent{}, total, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return filtered[offset:end], total, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return nil, 0, err
	}
	var clauses []string
	var args []any
	if uid := strings.TrimSpace(f.UserID); uid != "" {
		clauses = append(clauses, `user_id = ?`)
		args = append(args, uid)
	}
	if act := strings.TrimSpace(f.Action); act != "" {
		clauses = append(clauses, `action = ?`)
		args = append(args, act)
	}
	if f.Resolved != nil {
		val := 0
		if *f.Resolved {
			val = 1
		}
		clauses = append(clauses, `resolved = ?`)
		args = append(args, val)
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}

	var total int
	if err := s.mhReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM risk_events`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count risk_events: %w", err)
	}
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.mhReader.QueryContext(ctx, `
		SELECT id, COALESCE(rule_key,''), COALESCE(user_id,''), COALESCE(username,''),
			COALESCE(action,''), COALESCE(reason,''), COALESCE(details_json,'{}'),
			COALESCE(resolved,0), COALESCE(resolved_at,''), COALESCE(resolved_by,''), COALESCE(created_at,'')
		FROM risk_events`+where+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query risk_events: %w", err)
	}
	defer rows.Close()

	items := make([]RiskEvent, 0, limit)
	for rows.Next() {
		var ev RiskEvent
		var detailsJSON string
		var resInt int
		if err := rows.Scan(
			&ev.ID, &ev.RuleType, &ev.UserID, &ev.Username,
			&ev.Action, &ev.Reason, &detailsJSON,
			&resInt, &ev.ResolvedAt, &ev.ResolvedBy, &ev.CreatedAt,
		); err != nil {
			return nil, 0, err
		}
		ev.Resolved = resInt != 0
		var det riskEventDetails
		_ = json.Unmarshal([]byte(detailsJSON), &det)
		ev.ConcurrentStreams = det.ConcurrentStreams
		ev.UniqueDevices = det.UniqueDevices
		ev.UniqueIPs = det.UniqueIPs
		ev.IPs = det.IPs
		ev.Devices = det.Devices
		ev.DryRun = det.DryRun
		if ev.IPs == nil {
			ev.IPs = []string{}
		}
		if ev.Devices == nil {
			ev.Devices = []string{}
		}
		items = append(items, ev)
	}
	return items, total, rows.Err()
}

func (s *Store) ResolveRiskEventsForUser(ctx context.Context, userID, actor string) error {
	nowStr := formatTimeUTC(s.nowFn().UTC())
	if !s.hasMediaHubSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		for i := range s.memRiskEvents {
			if s.memRiskEvents[i].UserID == userID && !s.memRiskEvents[i].Resolved {
				s.memRiskEvents[i].Resolved = true
				s.memRiskEvents[i].ResolvedAt = nowStr
				s.memRiskEvents[i].ResolvedBy = actor
			}
		}
		if meta, ok := s.memUsersMeta[userID]; ok {
			meta.RiskLevel = "safe"
			meta.AdminDisabled = false
			meta.UpdatedAt = nowStr
			s.memUsersMeta[userID] = meta
		}
		return nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()
	if _, err := s.mhWriter.ExecContext(ctx, `
		UPDATE risk_events SET resolved = 1, resolved_at = ?, resolved_by = ?
		WHERE user_id = ? AND resolved = 0
	`, nowStr, actor, userID); err != nil {
		return fmt.Errorf("resolve risk_events: %w", err)
	}
	_, _ = s.mhWriter.ExecContext(ctx, `
		UPDATE users_meta SET risk_level = 'safe', admin_disabled = 0, updated_at = ? WHERE user_id = ?
	`, nowStr, userID)
	return nil
}

func (s *Store) RiskStats(ctx context.Context) (openEvents, totalEvents, blockedUsers int, err error) {
	if !s.hasMediaHubSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		blockedSet := make(map[string]struct{})
		for _, ev := range s.memRiskEvents {
			totalEvents++
			if !ev.Resolved {
				openEvents++
				if ev.Action == "blocked" {
					blockedSet[ev.UserID] = struct{}{}
				}
			}
		}
		return openEvents, totalEvents, len(blockedSet), nil
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return 0, 0, 0, err
	}
	if err := s.mhReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM risk_events`).Scan(&totalEvents); err != nil {
		return 0, 0, 0, err
	}
	if err := s.mhReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM risk_events WHERE resolved = 0`).Scan(&openEvents); err != nil {
		return 0, 0, 0, err
	}
	if err := s.mhReader.QueryRowContext(ctx, `SELECT COUNT(DISTINCT user_id) FROM risk_events WHERE resolved = 0 AND action = 'blocked'`).Scan(&blockedUsers); err != nil {
		return 0, 0, 0, err
	}
	return openEvents, totalEvents, blockedUsers, nil
}
