package sysops

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// compatState holds thread-safe runtime & in-memory fallback state for Phase 2B-2 + 2C endpoints.
type compatState struct {
	mu sync.RWMutex

	schemaEnsured bool

	// KV store fallback when mediahub SQLite is nil.
	kv map[string]string

	// In-memory ring buffer for recent system logs.
	logLines []string
	debugOn  bool

	// In-memory fallback tables when SQLite handles are nil.
	tags           map[string]UserTag
	tagNextID      int64
	frontendEvents map[string]*FrontendEvent
	feNextID       int64
	loginLocks     map[string]*LoginLockRecord
	lockNextID     int64
	notifications  map[int64]*NotificationDeliveryRecord
	notifNextID    int64
	webhooks       map[int64]*WebhookEventRecord
	webhookNextID  int64
	dispatches     map[int64][]WebhookDispatchRecord

	// Short-lived delete-verification cache keyed by actor identifier.
	deleteVerifiedUntil map[string]time.Time
}

func newCompatState() *compatState {
	return &compatState{
		kv:                  make(map[string]string),
		logLines:            make([]string, 0, 128),
		tags:                make(map[string]UserTag),
		frontendEvents:      make(map[string]*FrontendEvent),
		loginLocks:          make(map[string]*LoginLockRecord),
		notifications:       make(map[int64]*NotificationDeliveryRecord),
		webhooks:            make(map[int64]*WebhookEventRecord),
		dispatches:          make(map[int64][]WebhookDispatchRecord),
		deleteVerifiedUntil: make(map[string]time.Time),
	}
}

// ---------------- Compat Domain Records ----------------

// UserTag represents a row in user_tags.
type UserTag struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Color     string `json:"color"`
	CreatedAt string `json:"created_at"`
}

// FrontendEvent represents a deduplicated frontend error/telemetry event.
type FrontendEvent struct {
	ID          int64  `json:"id"`
	Fingerprint string `json:"fingerprint"`
	EventType   string `json:"event_type"`
	Message     string `json:"message"`
	Source      string `json:"source"`
	PageURL     string `json:"page_url"`
	Stack       string `json:"stack"`
	Context     string `json:"context"`
	SourceIP    string `json:"source_ip"`
	UserAgent   string `json:"user_agent"`
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	Occurrences int    `json:"occurrences"`
	FirstSeen   string `json:"first_seen"`
	LastSeen    string `json:"last_seen"`
}

// LoginLockRecord represents a row in login_failures.
type LoginLockRecord struct {
	ID           int64  `json:"id"`
	LockKey      string `json:"lock_key"`
	LockType     string `json:"lock_type"`
	FailureCount int    `json:"failure_count"`
	LockedUntil  string `json:"locked_until,omitempty"`
	IsLocked     bool   `json:"is_locked"`
	FirstFail    string `json:"first_fail_time,omitempty"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
}

// NotificationDeliveryRecord represents a row in telemetry.db notification_deliveries.
type NotificationDeliveryRecord struct {
	ID               int64  `json:"id"`
	Channel          string `json:"channel"`
	TargetMasked     string `json:"target_masked"`
	MessageType      string `json:"message_type"`
	Status           string `json:"status"`
	ContentPreview   string `json:"content_preview"`
	Error            string `json:"error,omitempty"`
	ResponseCode     string `json:"response_code,omitempty"`
	Retryable        bool   `json:"retryable"`
	Source           string `json:"source"`
	ParentDeliveryID *int64 `json:"parent_delivery_id,omitempty"`
	RetryCount       int    `json:"retry_count"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at,omitempty"`
	LastRetryAt      string `json:"last_retry_at,omitempty"`
}

// WebhookEventRecord represents a row in telemetry.db webhook_events.
type WebhookEventRecord struct {
	ID             int64  `json:"id"`
	EventUID       string `json:"event_uid"`
	EventName      string `json:"event_name"`
	Status         string `json:"status"`
	SourceIP       string `json:"source_ip"`
	ContentType    string `json:"content_type"`
	Payload        string `json:"payload"`
	PayloadSize    int    `json:"payload_size"`
	Message        string `json:"message,omitempty"`
	IsReplay       bool   `json:"is_replay"`
	ParentEventID  *int64 `json:"parent_event_id,omitempty"`
	ReplayCount    int    `json:"replay_count"`
	ReceivedAt     string `json:"received_at"`
	ProcessedAt    string `json:"processed_at,omitempty"`
	LastReplayedAt string `json:"last_replayed_at,omitempty"`
	CreatedAt      string `json:"created_at"`
}

// WebhookDispatchRecord represents a handler execution row in webhook_dispatches.
type WebhookDispatchRecord struct {
	EventKey   string  `json:"event_key"`
	HandlerKey string  `json:"handler_key"`
	EventType  string  `json:"event_type"`
	Status     string  `json:"status"`
	Error      string  `json:"error,omitempty"`
	CreatedAt  float64 `json:"created_at"`
	UpdatedAt  float64 `json:"updated_at"`
}

// TaskTraceRecord represents an operational task execution trace.
type TaskTraceRecord struct {
	TaskID         string `json:"task_id"`
	Source         string `json:"source"`
	Status         string `json:"status"`
	LastRunAt      string `json:"last_run_at,omitempty"`
	LastFinishedAt string `json:"last_finished_at,omitempty"`
	LastDurationMS int64  `json:"last_duration_ms"`
	RunCount       int    `json:"run_count"`
	FailCount      int    `json:"fail_count"`
	LastError      string `json:"last_error,omitempty"`
	LastSummary    string `json:"last_summary,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// ---------------- Schema & Logging Helpers ----------------

func (s *Service) compat() *compatState {
	if s.compatState == nil {
		s.compatState = newCompatState()
	}
	return s.compatState
}

func (s *Service) appendSystemLog(level, msg string) {
	cs := s.compat()
	now := s.nowFn().UTC().Format("2006-01-02 15:04:05")
	line := fmt.Sprintf("[%s] [%s] %s", now, strings.ToUpper(strings.TrimSpace(level)), SanitizeText(msg))
	cs.mu.Lock()
	cs.logLines = append(cs.logLines, line)
	if len(cs.logLines) > 500 {
		cs.logLines = cs.logLines[len(cs.logLines)-500:]
	}
	cs.mu.Unlock()
}

func (s *Service) ensureCompatSchema(ctx context.Context) error {
	cs := s.compat()
	cs.mu.RLock()
	ready := cs.schemaEnsured
	cs.mu.RUnlock()
	if ready {
		return nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}

	if s.store != nil && s.store.hasMediaHubSQL() {
		s.store.mhWriteMu.Lock()
		mhStmts := []string{
			`CREATE TABLE IF NOT EXISTS kv_state (
				key TEXT PRIMARY KEY,
				value_json TEXT NOT NULL,
				updated_at TEXT NOT NULL
			)`,
			`CREATE TABLE IF NOT EXISTS user_tags (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				name TEXT UNIQUE NOT NULL,
				color TEXT NOT NULL DEFAULT 'blue',
				created_at TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE TABLE IF NOT EXISTS frontend_events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				fingerprint TEXT NOT NULL UNIQUE,
				event_type TEXT NOT NULL DEFAULT 'frontend_error',
				message TEXT NOT NULL DEFAULT '',
				source TEXT NOT NULL DEFAULT '',
				page_url TEXT NOT NULL DEFAULT '',
				stack TEXT NOT NULL DEFAULT '',
				context TEXT NOT NULL DEFAULT '{}',
				source_ip TEXT NOT NULL DEFAULT '',
				user_agent TEXT NOT NULL DEFAULT '',
				user_id TEXT NOT NULL DEFAULT '',
				username TEXT NOT NULL DEFAULT '',
				occurrences INTEGER NOT NULL DEFAULT 1,
				first_seen TEXT NOT NULL DEFAULT '',
				last_seen TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE TABLE IF NOT EXISTS login_failures (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				lock_key TEXT NOT NULL UNIQUE,
				lock_type TEXT NOT NULL DEFAULT 'user',
				failure_count INTEGER NOT NULL DEFAULT 0,
				locked_until TEXT NOT NULL DEFAULT '',
				first_fail_time TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL DEFAULT '',
				updated_at TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE TABLE IF NOT EXISTS webhook_dispatches (
				event_key TEXT NOT NULL,
				handler_key TEXT NOT NULL,
				event_type TEXT NOT NULL DEFAULT '',
				payload TEXT NOT NULL DEFAULT '{}',
				status TEXT NOT NULL DEFAULT 'pending',
				error TEXT NOT NULL DEFAULT '',
				created_at REAL NOT NULL DEFAULT 0,
				updated_at REAL NOT NULL DEFAULT 0,
				PRIMARY KEY(event_key, handler_key)
			)`,
			`CREATE TABLE IF NOT EXISTS ops_task_states (
				task_id TEXT PRIMARY KEY,
				status TEXT NOT NULL DEFAULT 'idle',
				last_run_at TEXT NOT NULL DEFAULT '',
				last_finished_at TEXT NOT NULL DEFAULT '',
				last_duration_ms INTEGER NOT NULL DEFAULT 0,
				last_error TEXT NOT NULL DEFAULT '',
				last_summary TEXT NOT NULL DEFAULT '',
				run_count INTEGER NOT NULL DEFAULT 0,
				fail_count INTEGER NOT NULL DEFAULT 0,
				updated_at TEXT NOT NULL DEFAULT ''
			)`,
		}
		for _, stmt := range mhStmts {
			if _, err := s.store.mhWriter.ExecContext(ctx, stmt); err != nil {
				s.store.mhWriteMu.Unlock()
				return fmt.Errorf("sysops compat mediahub schema: %w", err)
			}
		}
		s.store.mhWriteMu.Unlock()
	}

	if s.store != nil && s.store.hasTelemetrySQL() {
		s.store.telWriteMu.Lock()
		telStmts := []string{
			`CREATE TABLE IF NOT EXISTS notification_deliveries (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				channel TEXT NOT NULL,
				target_masked TEXT NOT NULL DEFAULT '',
				message_type TEXT NOT NULL DEFAULT 'text',
				status TEXT NOT NULL DEFAULT 'success',
				content_preview TEXT NOT NULL DEFAULT '',
				error TEXT NOT NULL DEFAULT '',
				response_code TEXT NOT NULL DEFAULT '',
				retry_payload TEXT NOT NULL DEFAULT '',
				retryable INTEGER NOT NULL DEFAULT 0,
				source TEXT NOT NULL DEFAULT 'system',
				parent_delivery_id INTEGER,
				retry_count INTEGER NOT NULL DEFAULT 0,
				created_at TEXT NOT NULL,
				updated_at TEXT NOT NULL DEFAULT '',
				last_retry_at TEXT NOT NULL DEFAULT ''
			)`,
			`CREATE TABLE IF NOT EXISTS webhook_events (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				event_uid TEXT NOT NULL,
				event_name TEXT NOT NULL DEFAULT '',
				status TEXT NOT NULL DEFAULT 'received',
				source_ip TEXT NOT NULL DEFAULT '',
				content_type TEXT NOT NULL DEFAULT '',
				payload TEXT NOT NULL DEFAULT '{}',
				payload_size INTEGER NOT NULL DEFAULT 0,
				message TEXT NOT NULL DEFAULT '',
				is_replay INTEGER NOT NULL DEFAULT 0,
				parent_event_id INTEGER,
				replay_count INTEGER NOT NULL DEFAULT 0,
				received_at TEXT NOT NULL DEFAULT '',
				processed_at TEXT NOT NULL DEFAULT '',
				last_replayed_at TEXT NOT NULL DEFAULT '',
				created_at TEXT NOT NULL
			)`,
		}
		for _, stmt := range telStmts {
			if _, err := s.store.telWriter.ExecContext(ctx, stmt); err != nil {
				s.store.telWriteMu.Unlock()
				return fmt.Errorf("sysops compat telemetry schema: %w", err)
			}
		}
		s.store.telWriteMu.Unlock()
	}

	cs.mu.Lock()
	cs.schemaEnsured = true
	cs.mu.Unlock()
	return nil
}

// ---------------- KV State Helpers ----------------

func (s *Service) getKVJSON(ctx context.Context, key string, dst any) (bool, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return false, err
	}
	var raw string
	if s.store != nil && s.store.hasMediaHubSQL() {
		err := s.store.mhReader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = ?`, key).Scan(&raw)
		if err == sql.ErrNoRows {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	} else {
		cs := s.compat()
		cs.mu.RLock()
		v, ok := cs.kv[key]
		cs.mu.RUnlock()
		if !ok {
			return false, nil
		}
		raw = v
	}
	if strings.TrimSpace(raw) == "" {
		return false, nil
	}
	if err := json.Unmarshal([]byte(raw), dst); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Service) setKVJSON(ctx context.Context, key string, val any) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	b, err := json.Marshal(val)
	if err != nil {
		return err
	}
	nowStr := formatTimeUTC(s.nowFn().UTC())
	if s.store != nil && s.store.hasMediaHubSQL() {
		s.store.mhWriteMu.Lock()
		defer s.store.mhWriteMu.Unlock()
		_, err = s.store.mhWriter.ExecContext(ctx,
			`INSERT INTO kv_state (key, value_json, updated_at) VALUES (?, ?, ?)
			 ON CONFLICT(key) DO UPDATE SET value_json = excluded.value_json, updated_at = excluded.updated_at`,
			key, string(b), nowStr,
		)
		return err
	}
	cs := s.compat()
	cs.mu.Lock()
	cs.kv[key] = string(b)
	cs.mu.Unlock()
	return nil
}

// ---------------- Secret Masking Helpers ----------------

func isMaskedSecret(v string) bool {
	t := strings.TrimSpace(v)
	if t == "" {
		return true
	}
	if t == "***" || t == "****" || t == redactedValue {
		return true
	}
	if strings.HasPrefix(t, "***") || strings.HasSuffix(t, "***") || strings.Contains(t, "****") {
		return true
	}
	return false
}

func maskSecretValue(v string) string {
	if strings.TrimSpace(v) == "" {
		return ""
	}
	return "***"
}

func sanitizeURLCredentials(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	// Strip userinfo password if present: scheme://user:pass@host -> scheme://***@host
	idx := strings.Index(t, "://")
	if idx < 0 {
		return t
	}
	rest := t[idx+3:]
	at := strings.IndexByte(rest, '@')
	if at < 0 {
		return t
	}
	slash := strings.IndexByte(rest, '/')
	if slash >= 0 && slash < at {
		return t
	}
	return t[:idx+3] + "***@" + rest[at+1:]
}

// ---------------- User Tags Store ----------------

func (s *Service) listUserTags(ctx context.Context) ([]UserTag, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if s.store != nil && s.store.hasMediaHubSQL() {
		rows, err := s.store.mhReader.QueryContext(ctx, `SELECT id, name, COALESCE(color, 'blue'), COALESCE(created_at, '') FROM user_tags ORDER BY id ASC`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]UserTag, 0)
		for rows.Next() {
			var t UserTag
			if err := rows.Scan(&t.ID, &t.Name, &t.Color, &t.CreatedAt); err != nil {
				return nil, err
			}
			out = append(out, t)
		}
		return out, rows.Err()
	}
	cs := s.compat()
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	out := make([]UserTag, 0, len(cs.tags))
	for _, t := range cs.tags {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *Service) upsertUserTag(ctx context.Context, name, color string) (UserTag, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return UserTag{}, err
	}
	n := strings.TrimSpace(name)
	if n == "" {
		return UserTag{}, fmt.Errorf("%w: tag name is required", ErrInvalidArgument)
	}
	c := strings.TrimSpace(color)
	if c == "" {
		c = "blue"
	}
	nowStr := formatTimeUTC(s.nowFn().UTC())
	if s.store != nil && s.store.hasMediaHubSQL() {
		s.store.mhWriteMu.Lock()
		_, err := s.store.mhWriter.ExecContext(ctx,
			`INSERT INTO user_tags (name, color, created_at) VALUES (?, ?, ?)
			 ON CONFLICT(name) DO UPDATE SET color = excluded.color`,
			n, c, nowStr,
		)
		s.store.mhWriteMu.Unlock()
		if err != nil {
			return UserTag{}, err
		}
		var out UserTag
		if err := s.store.mhReader.QueryRowContext(ctx,
			`SELECT id, name, COALESCE(color, 'blue'), COALESCE(created_at, '') FROM user_tags WHERE name = ?`, n,
		).Scan(&out.ID, &out.Name, &out.Color, &out.CreatedAt); err != nil {
			return UserTag{}, err
		}
		return out, nil
	}
	cs := s.compat()
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if existing, ok := cs.tags[n]; ok {
		existing.Color = c
		cs.tags[n] = existing
		return existing, nil
	}
	cs.tagNextID++
	t := UserTag{ID: cs.tagNextID, Name: n, Color: c, CreatedAt: nowStr}
	cs.tags[n] = t
	return t, nil
}

func (s *Service) deleteUserTagByName(ctx context.Context, name string) (bool, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return false, err
	}
	n := strings.TrimSpace(name)
	if n == "" {
		return false, fmt.Errorf("%w: tag name is required", ErrInvalidArgument)
	}
	var deleted bool
	if s.store != nil && s.store.hasMediaHubSQL() {
		s.store.mhWriteMu.Lock()
		res, err := s.store.mhWriter.ExecContext(ctx, `DELETE FROM user_tags WHERE name = ?`, n)
		s.store.mhWriteMu.Unlock()
		if err != nil {
			return false, err
		}
		aff, _ := res.RowsAffected()
		deleted = aff > 0
	} else {
		cs := s.compat()
		cs.mu.Lock()
		_, deleted = cs.tags[n]
		delete(cs.tags, n)
		cs.mu.Unlock()
	}

	// Clean up removed tag from users_meta.tags CSV lists.
	if metaMap, err := s.store.ListUsersMeta(ctx); err == nil {
		for _, m := range metaMap {
			if strings.TrimSpace(m.Tags) == "" {
				continue
			}
			parts := strings.Split(m.Tags, ",")
			kept := make([]string, 0, len(parts))
			changed := false
			for _, p := range parts {
				pt := strings.TrimSpace(p)
				if pt == "" {
					continue
				}
				if pt == n {
					changed = true
					continue
				}
				kept = append(kept, pt)
			}
			if changed {
				m.Tags = strings.Join(kept, ",")
				_, _ = s.store.UpsertUserMeta(ctx, m)
			}
		}
	}
	return deleted, nil
}

// ---------------- Frontend Events Store ----------------

func computeFrontendFingerprint(eventType, message, source, pageURL string) string {
	h := sha256.Sum256([]byte(eventType + "|" + message + "|" + source + "|" + pageURL))
	return hex.EncodeToString(h[:16])
}

func (s *Service) recordFrontendEvent(ctx context.Context, ev FrontendEvent) (FrontendEvent, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return FrontendEvent{}, err
	}
	ev.EventType = firstNonEmpty(ev.EventType, "frontend_error")
	ev.Message = SanitizeText(ev.Message)
	ev.Source = SanitizeText(ev.Source)
	ev.PageURL = SanitizeText(ev.PageURL)
	ev.Stack = SanitizeText(ev.Stack)
	ev.Context = firstNonEmpty(SanitizeText(ev.Context), "{}")
	ev.UserAgent = SanitizeText(ev.UserAgent)
	if ev.Fingerprint == "" {
		ev.Fingerprint = computeFrontendFingerprint(ev.EventType, ev.Message, ev.Source, ev.PageURL)
	}
	nowStr := formatTimeUTC(s.nowFn().UTC())

	if s.store != nil && s.store.hasMediaHubSQL() {
		s.store.mhWriteMu.Lock()
		_, err := s.store.mhWriter.ExecContext(ctx,
			`INSERT INTO frontend_events
				(fingerprint, event_type, message, source, page_url, stack, context, source_ip, user_agent, user_id, username, occurrences, first_seen, last_seen)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
			 ON CONFLICT(fingerprint) DO UPDATE SET
				occurrences = occurrences + 1,
				last_seen = excluded.last_seen,
				source_ip = CASE WHEN excluded.source_ip <> '' THEN excluded.source_ip ELSE frontend_events.source_ip END,
				user_id = CASE WHEN excluded.user_id <> '' THEN excluded.user_id ELSE frontend_events.user_id END,
				username = CASE WHEN excluded.username <> '' THEN excluded.username ELSE frontend_events.username END`,
			ev.Fingerprint, ev.EventType, ev.Message, ev.Source, ev.PageURL, ev.Stack, ev.Context,
			ev.SourceIP, ev.UserAgent, ev.UserID, ev.Username, nowStr, nowStr,
		)
		s.store.mhWriteMu.Unlock()
		if err != nil {
			return FrontendEvent{}, err
		}
		var out FrontendEvent
		if err := s.store.mhReader.QueryRowContext(ctx,
			`SELECT id, fingerprint, event_type, message, source, page_url, stack, context, source_ip, user_agent, user_id, username, occurrences, first_seen, last_seen
			 FROM frontend_events WHERE fingerprint = ?`, ev.Fingerprint,
		).Scan(&out.ID, &out.Fingerprint, &out.EventType, &out.Message, &out.Source, &out.PageURL, &out.Stack, &out.Context,
			&out.SourceIP, &out.UserAgent, &out.UserID, &out.Username, &out.Occurrences, &out.FirstSeen, &out.LastSeen); err != nil {
			return FrontendEvent{}, err
		}
		return out, nil
	}

	cs := s.compat()
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if existing, ok := cs.frontendEvents[ev.Fingerprint]; ok {
		existing.Occurrences++
		existing.LastSeen = nowStr
		if ev.SourceIP != "" {
			existing.SourceIP = ev.SourceIP
		}
		return *existing, nil
	}
	cs.feNextID++
	ev.ID = cs.feNextID
	ev.Occurrences = 1
	ev.FirstSeen = nowStr
	ev.LastSeen = nowStr
	cp := ev
	cs.frontendEvents[ev.Fingerprint] = &cp
	return cp, nil
}

func (s *Service) listFrontendEvents(ctx context.Context, eventType, q string, limit, offset int) ([]FrontendEvent, int, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, 0, err
	}
	limit, offset = normalizeLimitOffset(limit, offset)
	if s.store != nil && s.store.hasMediaHubSQL() {
		var where []string
		var args []any
		if strings.TrimSpace(eventType) != "" {
			where = append(where, "event_type = ?")
			args = append(args, strings.TrimSpace(eventType))
		}
		if strings.TrimSpace(q) != "" {
			like := "%" + strings.TrimSpace(q) + "%"
			where = append(where, "(message LIKE ? OR source LIKE ? OR page_url LIKE ?)")
			args = append(args, like, like, like)
		}
		clause := ""
		if len(where) > 0 {
			clause = " WHERE " + strings.Join(where, " AND ")
		}
		var total int
		if err := s.store.mhReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM frontend_events`+clause, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		qArgs := append(append([]any{}, args...), limit, offset)
		rows, err := s.store.mhReader.QueryContext(ctx,
			`SELECT id, fingerprint, event_type, message, source, page_url, stack, context, source_ip, user_agent, user_id, username, occurrences, first_seen, last_seen
			 FROM frontend_events`+clause+` ORDER BY last_seen DESC, id DESC LIMIT ? OFFSET ?`, qArgs...,
		)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		out := make([]FrontendEvent, 0)
		for rows.Next() {
			var ev FrontendEvent
			if err := rows.Scan(&ev.ID, &ev.Fingerprint, &ev.EventType, &ev.Message, &ev.Source, &ev.PageURL, &ev.Stack, &ev.Context,
				&ev.SourceIP, &ev.UserAgent, &ev.UserID, &ev.Username, &ev.Occurrences, &ev.FirstSeen, &ev.LastSeen); err != nil {
				return nil, 0, err
			}
			out = append(out, ev)
		}
		return out, total, rows.Err()
	}

	cs := s.compat()
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	qLower := strings.ToLower(strings.TrimSpace(q))
	et := strings.TrimSpace(eventType)
	all := make([]FrontendEvent, 0, len(cs.frontendEvents))
	for _, ev := range cs.frontendEvents {
		if et != "" && ev.EventType != et {
			continue
		}
		if qLower != "" {
			hay := strings.ToLower(ev.Message + " " + ev.Source + " " + ev.PageURL)
			if !strings.Contains(hay, qLower) {
				continue
			}
		}
		all = append(all, *ev)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].LastSeen != all[j].LastSeen {
			return all[i].LastSeen > all[j].LastSeen
		}
		return all[i].ID > all[j].ID
	})
	total := len(all)
	if offset >= total {
		return []FrontendEvent{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return all[offset:end], total, nil
}

// ---------------- Login Locks Store ----------------

func (s *Service) listLoginLocks(ctx context.Context) ([]LoginLockRecord, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	now := s.nowFn().UTC()
	if s.store != nil && s.store.hasMediaHubSQL() {
		rows, err := s.store.mhReader.QueryContext(ctx,
			`SELECT id, lock_key, COALESCE(lock_type, 'user'), COALESCE(failure_count, 0),
			        COALESCE(locked_until, ''), COALESCE(first_fail_time, ''), COALESCE(created_at, ''), COALESCE(updated_at, '')
			 FROM login_failures ORDER BY updated_at DESC, id DESC`,
		)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := make([]LoginLockRecord, 0)
		for rows.Next() {
			var r LoginLockRecord
			if err := rows.Scan(&r.ID, &r.LockKey, &r.LockType, &r.FailureCount, &r.LockedUntil, &r.FirstFail, &r.CreatedAt, &r.UpdatedAt); err != nil {
				return nil, err
			}
			if t, ok := parseTimeFlexible(r.LockedUntil); ok && t.After(now) {
				r.IsLocked = true
			}
			out = append(out, r)
		}
		return out, rows.Err()
	}

	cs := s.compat()
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	out := make([]LoginLockRecord, 0, len(cs.loginLocks))
	for _, rec := range cs.loginLocks {
		cp := *rec
		if t, ok := parseTimeFlexible(cp.LockedUntil); ok && t.After(now) {
			cp.IsLocked = true
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out, nil
}

func (s *Service) unlockLoginLock(ctx context.Context, lockKey string, id int64) (int64, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return 0, err
	}
	key := strings.TrimSpace(lockKey)
	if key == "" && id <= 0 {
		return 0, fmt.Errorf("%w: lock_key, username, or id is required", ErrInvalidArgument)
	}
	if s.store != nil && s.store.hasMediaHubSQL() {
		s.store.mhWriteMu.Lock()
		defer s.store.mhWriteMu.Unlock()
		var res sql.Result
		var err error
		if id > 0 {
			res, err = s.store.mhWriter.ExecContext(ctx, `DELETE FROM login_failures WHERE id = ?`, id)
		} else {
			res, err = s.store.mhWriter.ExecContext(ctx,
				`DELETE FROM login_failures WHERE lock_key = ? OR lock_key = ? OR lock_key = ?`,
				key, "user:"+key, "ip:"+key,
			)
		}
		if err != nil {
			return 0, err
		}
		aff, _ := res.RowsAffected()
		return aff, nil
	}
	cs := s.compat()
	cs.mu.Lock()
	defer cs.mu.Unlock()
	var count int64
	for k, rec := range cs.loginLocks {
		if (id > 0 && rec.ID == id) || (key != "" && (k == key || k == "user:"+key || k == "ip:"+key)) {
			delete(cs.loginLocks, k)
			count++
		}
	}
	return count, nil
}

func (s *Service) unlockLoginIP(ctx context.Context, ip string) (int64, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return 0, err
	}
	target := strings.TrimSpace(ip)
	if target == "" {
		return 0, fmt.Errorf("%w: ip is required", ErrInvalidArgument)
	}
	if s.store != nil && s.store.hasMediaHubSQL() {
		s.store.mhWriteMu.Lock()
		defer s.store.mhWriteMu.Unlock()
		res, err := s.store.mhWriter.ExecContext(ctx,
			`DELETE FROM login_failures WHERE lock_key = ? OR lock_key = ? OR (lock_type = 'ip' AND lock_key LIKE ?)`,
			target, "ip:"+target, "%"+target+"%",
		)
		if err != nil {
			return 0, err
		}
		aff, _ := res.RowsAffected()
		return aff, nil
	}
	cs := s.compat()
	cs.mu.Lock()
	defer cs.mu.Unlock()
	var count int64
	for k, rec := range cs.loginLocks {
		if k == target || k == "ip:"+target || (rec.LockType == "ip" && strings.Contains(k, target)) {
			delete(cs.loginLocks, k)
			count++
		}
	}
	return count, nil
}

// ---------------- Notification Deliveries Store ----------------

func (s *Service) listNotificationDeliveries(ctx context.Context, channel, status, q string, limit, offset int) ([]NotificationDeliveryRecord, int, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, 0, err
	}
	limit, offset = normalizeLimitOffset(limit, offset)
	if s.store != nil && s.store.hasTelemetrySQL() {
		var where []string
		var args []any
		if strings.TrimSpace(channel) != "" {
			where = append(where, "channel = ?")
			args = append(args, strings.TrimSpace(channel))
		}
		if strings.TrimSpace(status) != "" {
			where = append(where, "status = ?")
			args = append(args, strings.TrimSpace(status))
		}
		if strings.TrimSpace(q) != "" {
			like := "%" + strings.TrimSpace(q) + "%"
			where = append(where, "(content_preview LIKE ? OR error LIKE ? OR target_masked LIKE ?)")
			args = append(args, like, like, like)
		}
		clause := ""
		if len(where) > 0 {
			clause = " WHERE " + strings.Join(where, " AND ")
		}
		var total int
		if err := s.store.telReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM notification_deliveries`+clause, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		qArgs := append(append([]any{}, args...), limit, offset)
		rows, err := s.store.telReader.QueryContext(ctx,
			`SELECT id, channel, target_masked, message_type, status, content_preview, error, response_code,
			        retryable, source, parent_delivery_id, retry_count, created_at, updated_at, last_retry_at
			 FROM notification_deliveries`+clause+` ORDER BY id DESC LIMIT ? OFFSET ?`, qArgs...,
		)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		out := make([]NotificationDeliveryRecord, 0)
		for rows.Next() {
			var r NotificationDeliveryRecord
			var retryableInt int
			var parent sql.NullInt64
			if err := rows.Scan(&r.ID, &r.Channel, &r.TargetMasked, &r.MessageType, &r.Status, &r.ContentPreview,
				&r.Error, &r.ResponseCode, &retryableInt, &r.Source, &parent, &r.RetryCount,
				&r.CreatedAt, &r.UpdatedAt, &r.LastRetryAt); err != nil {
				return nil, 0, err
			}
			r.Retryable = retryableInt != 0
			if parent.Valid {
				p := parent.Int64
				r.ParentDeliveryID = &p
			}
			out = append(out, r)
		}
		return out, total, rows.Err()
	}

	cs := s.compat()
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	all := make([]NotificationDeliveryRecord, 0, len(cs.notifications))
	qLower := strings.ToLower(strings.TrimSpace(q))
	for _, n := range cs.notifications {
		if channel != "" && n.Channel != channel {
			continue
		}
		if status != "" && n.Status != status {
			continue
		}
		if qLower != "" && !strings.Contains(strings.ToLower(n.ContentPreview+" "+n.Error), qLower) {
			continue
		}
		all = append(all, *n)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID > all[j].ID })
	total := len(all)
	if offset >= total {
		return []NotificationDeliveryRecord{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return all[offset:end], total, nil
}

func (s *Service) getNotificationDelivery(ctx context.Context, id int64) (*NotificationDeliveryRecord, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if s.store != nil && s.store.hasTelemetrySQL() {
		var r NotificationDeliveryRecord
		var retryableInt int
		var parent sql.NullInt64
		err := s.store.telReader.QueryRowContext(ctx,
			`SELECT id, channel, target_masked, message_type, status, content_preview, error, response_code,
			        retryable, source, parent_delivery_id, retry_count, created_at, updated_at, last_retry_at
			 FROM notification_deliveries WHERE id = ?`, id,
		).Scan(&r.ID, &r.Channel, &r.TargetMasked, &r.MessageType, &r.Status, &r.ContentPreview,
			&r.Error, &r.ResponseCode, &retryableInt, &r.Source, &parent, &r.RetryCount,
			&r.CreatedAt, &r.UpdatedAt, &r.LastRetryAt)
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("%w: notification delivery %d not found", ErrNotFound, id)
		}
		if err != nil {
			return nil, err
		}
		r.Retryable = retryableInt != 0
		if parent.Valid {
			p := parent.Int64
			r.ParentDeliveryID = &p
		}
		return &r, nil
	}
	cs := s.compat()
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	rec, ok := cs.notifications[id]
	if !ok {
		return nil, fmt.Errorf("%w: notification delivery %d not found", ErrNotFound, id)
	}
	cp := *rec
	return &cp, nil
}

func (s *Service) retryNotificationDelivery(ctx context.Context, id int64) (*NotificationDeliveryRecord, error) {
	rec, err := s.getNotificationDelivery(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.dryRun {
		return rec, nil
	}
	nowStr := formatTimeUTC(s.nowFn().UTC())
	if s.store != nil && s.store.hasTelemetrySQL() {
		s.store.telWriteMu.Lock()
		_, err = s.store.telWriter.ExecContext(ctx,
			`UPDATE notification_deliveries SET retry_count = retry_count + 1, status = 'retried', last_retry_at = ?, updated_at = ? WHERE id = ?`,
			nowStr, nowStr, id,
		)
		s.store.telWriteMu.Unlock()
		if err != nil {
			return nil, err
		}
		return s.getNotificationDelivery(ctx, id)
	}
	cs := s.compat()
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cur, ok := cs.notifications[id]; ok {
		cur.RetryCount++
		cur.Status = "retried"
		cur.LastRetryAt = nowStr
		cur.UpdatedAt = nowStr
		cp := *cur
		return &cp, nil
	}
	return nil, fmt.Errorf("%w: notification delivery %d not found", ErrNotFound, id)
}

// ---------------- Webhook Events Store ----------------

func (s *Service) listWebhookEvents(ctx context.Context, eventName, status, q string, limit, offset int) ([]WebhookEventRecord, int, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, 0, err
	}
	limit, offset = normalizeLimitOffset(limit, offset)
	if s.store != nil && s.store.hasTelemetrySQL() {
		var where []string
		var args []any
		if strings.TrimSpace(eventName) != "" {
			where = append(where, "event_name = ?")
			args = append(args, strings.TrimSpace(eventName))
		}
		if strings.TrimSpace(status) != "" {
			where = append(where, "status = ?")
			args = append(args, strings.TrimSpace(status))
		}
		if strings.TrimSpace(q) != "" {
			like := "%" + strings.TrimSpace(q) + "%"
			where = append(where, "(event_uid LIKE ? OR event_name LIKE ? OR message LIKE ?)")
			args = append(args, like, like, like)
		}
		clause := ""
		if len(where) > 0 {
			clause = " WHERE " + strings.Join(where, " AND ")
		}
		var total int
		if err := s.store.telReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM webhook_events`+clause, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
		qArgs := append(append([]any{}, args...), limit, offset)
		rows, err := s.store.telReader.QueryContext(ctx,
			`SELECT id, event_uid, event_name, status, source_ip, content_type, payload, payload_size,
			        message, is_replay, parent_event_id, replay_count, received_at, processed_at, last_replayed_at, created_at
			 FROM webhook_events`+clause+` ORDER BY id DESC LIMIT ? OFFSET ?`, qArgs...,
		)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		out := make([]WebhookEventRecord, 0)
		for rows.Next() {
			var r WebhookEventRecord
			var isReplay int
			var parent sql.NullInt64
			if err := rows.Scan(&r.ID, &r.EventUID, &r.EventName, &r.Status, &r.SourceIP, &r.ContentType,
				&r.Payload, &r.PayloadSize, &r.Message, &isReplay, &parent, &r.ReplayCount,
				&r.ReceivedAt, &r.ProcessedAt, &r.LastReplayedAt, &r.CreatedAt); err != nil {
				return nil, 0, err
			}
			r.IsReplay = isReplay != 0
			if parent.Valid {
				p := parent.Int64
				r.ParentEventID = &p
			}
			out = append(out, r)
		}
		return out, total, rows.Err()
	}

	cs := s.compat()
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	all := make([]WebhookEventRecord, 0, len(cs.webhooks))
	qLower := strings.ToLower(strings.TrimSpace(q))
	for _, w := range cs.webhooks {
		if eventName != "" && w.EventName != eventName {
			continue
		}
		if status != "" && w.Status != status {
			continue
		}
		if qLower != "" && !strings.Contains(strings.ToLower(w.EventUID+" "+w.EventName+" "+w.Message), qLower) {
			continue
		}
		all = append(all, *w)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID > all[j].ID })
	total := len(all)
	if offset >= total {
		return []WebhookEventRecord{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return all[offset:end], total, nil
}

func (s *Service) getWebhookEvent(ctx context.Context, id int64) (*WebhookEventRecord, []WebhookDispatchRecord, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, nil, err
	}
	var rec *WebhookEventRecord
	if s.store != nil && s.store.hasTelemetrySQL() {
		var r WebhookEventRecord
		var isReplay int
		var parent sql.NullInt64
		err := s.store.telReader.QueryRowContext(ctx,
			`SELECT id, event_uid, event_name, status, source_ip, content_type, payload, payload_size,
			        message, is_replay, parent_event_id, replay_count, received_at, processed_at, last_replayed_at, created_at
			 FROM webhook_events WHERE id = ?`, id,
		).Scan(&r.ID, &r.EventUID, &r.EventName, &r.Status, &r.SourceIP, &r.ContentType,
			&r.Payload, &r.PayloadSize, &r.Message, &isReplay, &parent, &r.ReplayCount,
			&r.ReceivedAt, &r.ProcessedAt, &r.LastReplayedAt, &r.CreatedAt)
		if err == sql.ErrNoRows {
			return nil, nil, fmt.Errorf("%w: webhook event %d not found", ErrNotFound, id)
		}
		if err != nil {
			return nil, nil, err
		}
		r.IsReplay = isReplay != 0
		if parent.Valid {
			p := parent.Int64
			r.ParentEventID = &p
		}
		rec = &r
	} else {
		cs := s.compat()
		cs.mu.RLock()
		cur, ok := cs.webhooks[id]
		if ok {
			cp := *cur
			rec = &cp
		}
		cs.mu.RUnlock()
		if rec == nil {
			return nil, nil, fmt.Errorf("%w: webhook event %d not found", ErrNotFound, id)
		}
	}

	dispatches := make([]WebhookDispatchRecord, 0)
	if s.store != nil && s.store.hasMediaHubSQL() && rec.EventUID != "" {
		rows, err := s.store.mhReader.QueryContext(ctx,
			`SELECT event_key, handler_key, event_type, status, error, created_at, updated_at
			 FROM webhook_dispatches WHERE event_key = ? ORDER BY updated_at DESC`, rec.EventUID,
		)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var d WebhookDispatchRecord
				if err := rows.Scan(&d.EventKey, &d.HandlerKey, &d.EventType, &d.Status, &d.Error, &d.CreatedAt, &d.UpdatedAt); err == nil {
					dispatches = append(dispatches, d)
				}
			}
		}
	} else {
		cs := s.compat()
		cs.mu.RLock()
		if ds, ok := cs.dispatches[id]; ok {
			dispatches = append(dispatches, ds...)
		}
		cs.mu.RUnlock()
	}
	return rec, dispatches, nil
}

func (s *Service) replayWebhookEvent(ctx context.Context, id int64, handlerKey string) (*WebhookEventRecord, error) {
	rec, _, err := s.getWebhookEvent(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.dryRun {
		return rec, nil
	}
	now := s.nowFn().UTC()
	nowStr := formatTimeUTC(now)
	if s.store != nil && s.store.hasTelemetrySQL() {
		s.store.telWriteMu.Lock()
		_, err = s.store.telWriter.ExecContext(ctx,
			`UPDATE webhook_events SET replay_count = replay_count + 1, status = 'replayed', last_replayed_at = ?, processed_at = ? WHERE id = ?`,
			nowStr, nowStr, id,
		)
		s.store.telWriteMu.Unlock()
		if err != nil {
			return nil, err
		}
		if handlerKey != "" && s.store.hasMediaHubSQL() && rec.EventUID != "" {
			s.store.mhWriteMu.Lock()
			_, _ = s.store.mhWriter.ExecContext(ctx,
				`UPDATE webhook_dispatches SET status = 'retried', error = '', updated_at = ? WHERE event_key = ? AND handler_key = ?`,
				float64(now.Unix()), rec.EventUID, handlerKey,
			)
			s.store.mhWriteMu.Unlock()
		}
		updated, _, err := s.getWebhookEvent(ctx, id)
		return updated, err
	}

	cs := s.compat()
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cur, ok := cs.webhooks[id]; ok {
		cur.ReplayCount++
		cur.Status = "replayed"
		cur.LastReplayedAt = nowStr
		cur.ProcessedAt = nowStr
		cp := *cur
		return &cp, nil
	}
	return nil, fmt.Errorf("%w: webhook event %d not found", ErrNotFound, id)
}
