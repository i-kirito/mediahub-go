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
	tags      map[string]UserTag
	tagNextID int64
	webhooks  map[int64]*WebhookEventRecord

	// Short-lived delete-verification cache keyed by actor identifier.
	deleteVerifiedUntil map[string]time.Time
}

func newCompatState() *compatState {
	return &compatState{
		kv:                  make(map[string]string),
		logLines:            make([]string, 0, 128),
		tags:                make(map[string]UserTag),
		webhooks:            make(map[int64]*WebhookEventRecord),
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

// WebhookEventRecord represents a row in telemetry.db webhook_events (shared with /api/system/network_summary).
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
		_, err := s.store.telWriter.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS webhook_events (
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
		)`)
		s.store.telWriteMu.Unlock()
		if err != nil {
			return fmt.Errorf("sysops compat telemetry schema: %w", err)
		}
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

// ---------------- Shared Webhook Events Reader ----------------

// listWebhookEvents reads recent webhook events from telemetry.db (used by /api/system/network_summary).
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

