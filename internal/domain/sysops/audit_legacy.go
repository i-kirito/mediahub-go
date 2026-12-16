package sysops

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

var extraLegacyAuditActionLabels = map[string]string{
	"user_create":                "创建用户",
	"user_update":                "更新用户",
	"user_management":            "用户管理",
	"password_change":            "修改密码",
	"backup_create":              "创建备份",
	"ep115_self_session_created": "自建 115 会话",
	"ep115_session_created":      "创建 115 会话",
	"ep115_bound":                "绑定 115 账号",
	"ep115_qr_started":           "启动 115 扫码",
	"ep115_cid_updated":          "更新 115 目录",
}

// queryAuditRecordsMerged merges the legacy mediahub.db audit_logs table with the
// Go telemetry.db audit_logs table (and in-memory fallback), applying legacy filters.
func (s *Service) queryAuditRecordsMerged(ctx context.Context, f AuditFilter) ([]AuditRecord, error) {
	out := make([]AuditRecord, 0, 64)

	// 1. Legacy Python audit_logs table in mediahub.db (source of historical rows).
	if s.compatTableExists(ctx, "audit_logs") && s.store != nil && s.store.mhReader != nil {
		legacy, err := s.queryLegacyAuditTable(ctx, f)
		if err != nil {
			return nil, err
		}
		out = append(out, legacy...)
	}

	// 2. Go-native audit_logs in telemetry.db (new writes after cutover).
	if s.store != nil && s.store.hasTelemetrySQL() {
		telemetry, err := s.queryTelemetryAuditTable(ctx, f)
		if err != nil {
			return nil, err
		}
		out = append(out, telemetry...)
	} else if s.store != nil && len(s.store.memAuditLogs) > 0 {
		s.store.memMu.RLock()
		mem := append([]AuditRecord(nil), s.store.memAuditLogs...)
		s.store.memMu.RUnlock()
		for _, rec := range mem {
			if auditRecordMatchesFilter(rec, f) {
				out = append(out, rec)
			}
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Timestamp != out[j].Timestamp {
			return out[i].Timestamp > out[j].Timestamp
		}
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func auditRecordMatchesFilter(rec AuditRecord, f AuditFilter) bool {
	actor := strings.ToLower(strings.TrimSpace(f.Actor))
	if actor != "" && strings.ToLower(rec.UserID) != actor && strings.ToLower(rec.UserName) != actor {
		return false
	}
	if action := strings.TrimSpace(f.Action); action != "" && rec.Action != action {
		return false
	}
	if status := strings.TrimSpace(f.Status); status != "" && rec.Status != status {
		return false
	}
	if rt := strings.TrimSpace(f.ResourceType); rt != "" && rec.ResourceType != rt {
		return false
	}
	if since := strings.TrimSpace(f.Since); since != "" {
		if cutoff, ok := parseTimeFlexible(since); ok {
			if rec.Timestamp > 0 {
				if rec.Timestamp < float64(cutoff.Unix()) {
					return false
				}
			} else if ts, ok := parseTimeFlexible(rec.CreatedAt); ok && ts.Before(cutoff) {
				return false
			} else if ts, ok := parseTimeFlexible(rec.Datetime); ok && ts.Before(cutoff) {
				return false
			}
		}
	}
	if q := strings.ToLower(strings.TrimSpace(f.Query)); q != "" {
		haystack := strings.ToLower(strings.Join([]string{
			rec.UserID, rec.UserName, rec.Action, rec.ResourceType, rec.ResourceID, rec.Details, rec.IPAddress,
		}, " "))
		if !strings.Contains(haystack, q) {
			return false
		}
	}
	return true
}

func auditSinceUnix(f AuditFilter) (int64, bool) {
	since := strings.TrimSpace(f.Since)
	if since == "" {
		return 0, false
	}
	if t, ok := parseTimeFlexible(since); ok {
		return t.UTC().Unix(), true
	}
	return 0, false
}

func (s *Service) queryLegacyAuditTable(ctx context.Context, f AuditFilter) ([]AuditRecord, error) {
	where, args := buildAuditWhere(f, "") // filters built below with legacy time handling
	// Build legacy where using timestamp seconds for the days/since cutoff.
	clauses := make([]string, 0, 6)
	legacyArgs := make([]any, 0, 8)
	if actor := strings.TrimSpace(f.Actor); actor != "" {
		clauses = append(clauses, `(LOWER(COALESCE(user_id,'')) = LOWER(?) OR LOWER(COALESCE(user_name,'')) = LOWER(?))`)
		legacyArgs = append(legacyArgs, actor, actor)
	}
	if action := strings.TrimSpace(f.Action); action != "" {
		clauses = append(clauses, `action = ?`)
		legacyArgs = append(legacyArgs, action)
	}
	if status := strings.TrimSpace(f.Status); status != "" {
		clauses = append(clauses, `status = ?`)
		legacyArgs = append(legacyArgs, status)
	}
	if rt := strings.TrimSpace(f.ResourceType); rt != "" {
		clauses = append(clauses, `resource_type = ?`)
		legacyArgs = append(legacyArgs, rt)
	}
	if cutoff, ok := auditSinceUnix(f); ok {
		clauses = append(clauses, `COALESCE(timestamp, 0) >= ?`)
		legacyArgs = append(legacyArgs, float64(cutoff))
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		pat := "%" + q + "%"
		clauses = append(clauses, `(COALESCE(user_id,'') LIKE ? OR COALESCE(user_name,'') LIKE ? OR action LIKE ? OR COALESCE(resource_type,'') LIKE ? OR COALESCE(resource_id,'') LIKE ? OR COALESCE(details,'') LIKE ? OR COALESCE(ip_address,'') LIKE ?)`)
		legacyArgs = append(legacyArgs, pat, pat, pat, pat, pat, pat, pat)
	}
	_ = where
	_ = args
	whereSQL := ""
	if len(clauses) > 0 {
		whereSQL = " WHERE " + strings.Join(clauses, " AND ")
	}
	rows, err := s.store.mhReader.QueryContext(ctx, `
		SELECT COALESCE(id,0), COALESCE(timestamp,0), COALESCE(datetime,''),
		       COALESCE(user_id,''), COALESCE(user_name,''), COALESCE(action,''),
		       COALESCE(resource_type,''), COALESCE(resource_id,''), COALESCE(ip_address,''),
		       COALESCE(user_agent,''), COALESCE(details,''), COALESCE(status,'success'),
		       COALESCE(created_at,'')
		FROM audit_logs`+whereSQL+` ORDER BY COALESCE(timestamp,0) DESC, id DESC`, legacyArgs...)
	if err != nil {
		return nil, nil // legacy table schema variant: do not break the API
	}
	defer rows.Close()
	out := make([]AuditRecord, 0, 64)
	for rows.Next() {
		var r AuditRecord
		if err := rows.Scan(&r.ID, &r.Timestamp, &r.Datetime, &r.UserID, &r.UserName, &r.Action,
			&r.ResourceType, &r.ResourceID, &r.IPAddress, &r.UserAgent, &r.Details, &r.Status, &r.CreatedAt); err != nil {
			continue
		}
		if strings.TrimSpace(r.Status) == "" {
			r.Status = "success"
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) queryTelemetryAuditTable(ctx context.Context, f AuditFilter) ([]AuditRecord, error) {
	clauses := make([]string, 0, 6)
	args := make([]any, 0, 8)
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
	if since := strings.TrimSpace(f.Since); since != "" {
		if t, ok := parseTimeFlexible(since); ok {
			clauses = append(clauses, `created_at >= ?`)
			args = append(args, formatTimeUTC(t))
		} else {
			clauses = append(clauses, `created_at >= ?`)
			args = append(args, since)
		}
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		pat := "%" + q + "%"
		clauses = append(clauses, `(COALESCE(user_id,'') LIKE ? OR COALESCE(user_name,'') LIKE ? OR action LIKE ? OR COALESCE(resource_type,'') LIKE ? OR COALESCE(resource_id,'') LIKE ? OR COALESCE(details,'') LIKE ? OR COALESCE(ip_address,'') LIKE ?)`)
		args = append(args, pat, pat, pat, pat, pat, pat, pat)
	}
	whereSQL := ""
	if len(clauses) > 0 {
		whereSQL = " WHERE " + strings.Join(clauses, " AND ")
	}
	rows, err := s.store.telReader.QueryContext(ctx, `
		SELECT id, timestamp, COALESCE(datetime,''), COALESCE(user_id,''), COALESCE(user_name,''),
		       COALESCE(action,''), COALESCE(resource_type,''), COALESCE(resource_id,''),
		       COALESCE(ip_address,''), COALESCE(user_agent,''), COALESCE(details,''),
		       COALESCE(status,'success'), COALESCE(created_at,'')
		FROM audit_logs`+whereSQL+` ORDER BY COALESCE(created_at,'') DESC, id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("query telemetry audit_logs: %w", err)
	}
	defer rows.Close()
	out := make([]AuditRecord, 0, 16)
	for rows.Next() {
		var r AuditRecord
		if err := rows.Scan(&r.ID, &r.Timestamp, &r.Datetime, &r.UserID, &r.UserName, &r.Action,
			&r.ResourceType, &r.ResourceID, &r.IPAddress, &r.UserAgent, &r.Details, &r.Status, &r.CreatedAt); err != nil {
			return nil, err
		}
		if strings.TrimSpace(r.Status) == "" {
			r.Status = "success"
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func auditRecordToLegacyMap(rec AuditRecord) map[string]any {
	details := any(nil)
	raw := strings.TrimSpace(rec.Details)
	if raw != "" {
		var parsed any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			details = parsed
		} else {
			details = raw
		}
	}
	return map[string]any{
		"id":            rec.ID,
		"timestamp":     rec.Timestamp,
		"datetime":      rec.Datetime,
		"user_id":       rec.UserID,
		"user_name":     rec.UserName,
		"action":        rec.Action,
		"resource_type": rec.ResourceType,
		"resource_id":   rec.ResourceID,
		"ip_address":    rec.IPAddress,
		"user_agent":    rec.UserAgent,
		"details":       details,
		"status":        rec.Status,
		"created_at":    rec.CreatedAt,
	}
}

func (s *Service) auditSinceForDays(days int) time.Time {
	if days <= 0 {
		return time.Time{}
	}
	return s.nowFn().UTC().Add(-time.Duration(days) * 24 * time.Hour)
}

func (s *Service) queryAuditRecordsSinceDays(ctx context.Context, f AuditFilter, days int) ([]AuditRecord, error) {
	if days > 0 {
		f.Since = s.auditSinceForDays(days).Format(time.RFC3339Nano)
	}
	return s.queryAuditRecordsMerged(ctx, f)
}

var _ = sql.ErrNoRows
