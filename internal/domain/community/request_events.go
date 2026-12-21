package community

// request_events.go ports the legacy app/services/request_event_service.py
// ticket-lifecycle event log (media_request_events). Event recording must
// never break the request/approval/download flows it annotates: failures are
// logged and swallowed, exactly like the legacy service.

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// RequestEvent is one row of media_request_events (legacy column-for-column).
type RequestEvent struct {
	ID         int64          `json:"id"`
	TMDBID     int64          `json:"tmdb_id"`
	Season     int            `json:"season"`
	EventType  string         `json:"event_type"`
	FromStatus *int           `json:"from_status"`
	ToStatus   *int           `json:"to_status"`
	Source     string         `json:"source"`
	ActorID    string         `json:"actor_id"`
	ActorName  string         `json:"actor_name"`
	Message    string         `json:"message"`
	Details    map[string]any `json:"details"`
	CreatedAt  string         `json:"created_at"`
}

// requestEventLabels mirrors the legacy EVENT_LABELS map (request_event_service.py).
var requestEventLabels = map[string]string{
	"submitted":              "用户提交求片",
	"update_submitted":       "用户提交追新",
	"request_joined":         "用户加入已有工单",
	"auto_queued":            "进入自动接单队列",
	"auto_mp_subscribed":     "自动推送 MoviePilot",
	"auto_resource_selected": "自动选择影巢资源",
	"auto_manual_required":   "自动接单转人工",
	"approve":                "推送自动下载",
	"manual":                 "管理员手动接单",
	"reject":                 "管理员拒绝工单",
	"finish":                 "工单标记已入库",
	"hdhive_done":            "影巢转存完成",
	"download_started":       "资源开始下载",
	"auto_finish":            "Webhook自动标记入库",
	"delete":                 "工单已删除",
	"assign":                 "工单分配负责人",
	"unassign":               "取消工单负责人",
	"sla_overdue":            "工单 SLA 超时",
	"status_changed":         "工单状态变更",
	// Quick-import lifecycle events (admin_quick_approval.py / request_quick_import_patch.py).
	"quick_import_requested":         "用户提交 115 分享",
	"quick_import_admin_approved":    "管理员通过审核",
	"quick_import_transferred":       "115 转存完成",
	"quick_import_transfer_accepted": "115 已接受转存",
	"quick_import_admin_reopened":    "审核失败退回待审批",
	"quick_import_admin_failed":      "快速审核转存失败",
	"transfer_tmdb_mismatch":         "疑似 TMDB 误识别入库",
	"transfer_failed":                "整理入库失败",
}

// RequestEventLabel returns the localized label for an event type (legacy EVENT_LABELS).
func RequestEventLabel(eventType string) string {
	if label, ok := requestEventLabels[eventType]; ok {
		return label
	}
	return "工单事件"
}

// Legacy field truncation limits (request_event_service.py record_request_event).
const (
	eventTypeMaxLen  = 80
	eventSourceMax   = 80
	eventActorMaxLen = 120
	eventMessageMax  = 1000
	eventDetailsMax  = 8000
)

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func eventDetailsJSON(details map[string]any) string {
	if details == nil {
		details = map[string]any{}
	}
	raw, err := json.Marshal(details)
	if err != nil {
		raw = []byte("{}")
	}
	return truncateRunes(string(raw), eventDetailsMax)
}

// RecordRequestEvent writes one ticket event (legacy record_request_event).
// It never fails the caller: storage errors are logged and recorded as false,
// matching the legacy "事件记录失败不得影响现有流程" contract.
func (s *Service) RecordRequestEvent(ctx context.Context, ev RequestEvent) bool {
	if ev.TMDBID <= 0 {
		return false
	}
	if err := s.ensureCompatSchema(ctx); err != nil {
		if s.logger != nil {
			s.logger.Warn("[工单时间线] 事件表不可用: "+err.Error(), "tmdb_id", ev.TMDBID, "season", ev.Season, "event", ev.EventType)
		}
		return false
	}
	ev.EventType = truncateRunes(strings.TrimSpace(ev.EventType), eventTypeMaxLen)
	if ev.EventType == "" {
		ev.EventType = "status_changed"
	}
	ev.Source = truncateRunes(firstNonEmptyStr(strings.TrimSpace(ev.Source), "system"), eventSourceMax)
	ev.ActorID = truncateRunes(ev.ActorID, eventActorMaxLen)
	ev.ActorName = truncateRunes(ev.ActorName, eventActorMaxLen)
	ev.Message = truncateRunes(ev.Message, eventMessageMax)
	detailsJSON := eventDetailsJSON(ev.Details)
	nowStr := formatSQLiteTime(s.nowFn())

	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		cs.eventNextID++
		stored := ev
		stored.ID = cs.eventNextID
		stored.CreatedAt = nowStr
		stored.Details = map[string]any{}
		_ = json.Unmarshal([]byte(detailsJSON), &stored.Details)
		cs.events = append(cs.events, stored)
		cs.mu.Unlock()
		return true
	}

	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, `
		INSERT INTO media_request_events
			(tmdb_id, season, event_type, from_status, to_status, source,
			 actor_id, actor_name, message, details, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.TMDBID, ev.Season, ev.EventType, ev.FromStatus, ev.ToStatus, ev.Source,
		ev.ActorID, ev.ActorName, ev.Message, detailsJSON, nowStr)
	s.store.writeMu.Unlock()
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("[工单时间线] 记录失败", "tmdb_id", ev.TMDBID, "season", ev.Season, "event", ev.EventType, "error", err.Error())
		}
		return false
	}
	return true
}

// GetRequestEvents returns the ticket timeline newest first (legacy
// get_request_events: ORDER BY id DESC LIMIT ?).
func (s *Service) GetRequestEvents(ctx context.Context, tmdbID int64, season int, limit int) ([]RequestEvent, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		out := make([]RequestEvent, 0, 8)
		for i := len(cs.events) - 1; i >= 0 && len(out) < limit; i-- {
			ev := cs.events[i]
			if ev.TMDBID == tmdbID && ev.Season == season {
				out = append(out, ev)
			}
		}
		return out, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, tmdb_id, season, event_type, from_status, to_status,
		       source, actor_id, actor_name, message, details, COALESCE(created_at,'')
		FROM media_request_events
		WHERE tmdb_id = ? AND season = ?
		ORDER BY id DESC LIMIT ?`, tmdbID, season, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RequestEvent, 0, 8)
	for rows.Next() {
		var ev RequestEvent
		var detailsRaw string
		if err := rows.Scan(&ev.ID, &ev.TMDBID, &ev.Season, &ev.EventType, &ev.FromStatus, &ev.ToStatus,
			&ev.Source, &ev.ActorID, &ev.ActorName, &ev.Message, &detailsRaw, &ev.CreatedAt); err != nil {
			return nil, err
		}
		ev.Details = map[string]any{}
		if strings.TrimSpace(detailsRaw) != "" {
			_ = json.Unmarshal([]byte(detailsRaw), &ev.Details)
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// latestQuickSubmissionEvent returns the newest durable submission event for a
// ticket (legacy latest_submission: submitted / update_submitted /
// quick_import_requested, newest first).
func (s *Service) latestQuickSubmissionEvent(ctx context.Context, tmdbID int64, season int) (*RequestEvent, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		var best *RequestEvent
		for i := range cs.events {
			ev := &cs.events[i]
			if ev.TMDBID != tmdbID || ev.Season != season {
				continue
			}
			switch ev.EventType {
			case "submitted", "update_submitted", "quick_import_requested":
				if best == nil || ev.ID > best.ID {
					cp := *ev
					best = &cp
				}
			}
		}
		return best, nil
	}
	var ev RequestEvent
	var detailsRaw string
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT id, tmdb_id, season, event_type, from_status, to_status,
		       source, actor_id, actor_name, message, details, COALESCE(created_at,'')
		FROM media_request_events
		WHERE tmdb_id = ? AND season = ?
		  AND event_type IN ('submitted','update_submitted','quick_import_requested')
		ORDER BY id DESC LIMIT 1`, tmdbID, season).Scan(
		&ev.ID, &ev.TMDBID, &ev.Season, &ev.EventType, &ev.FromStatus, &ev.ToStatus,
		&ev.Source, &ev.ActorID, &ev.ActorName, &ev.Message, &detailsRaw, &ev.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	ev.Details = map[string]any{}
	if strings.TrimSpace(detailsRaw) != "" {
		_ = json.Unmarshal([]byte(detailsRaw), &ev.Details)
	}
	return &ev, nil
}

// quickSubmissionEventByID loads one exact submission event (legacy
// exact_submission): must be a quick_import_requested row matching all keys.
func (s *Service) quickSubmissionEventByID(ctx context.Context, eventID, tmdbID int64, season int) (*RequestEvent, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		for i := range cs.events {
			ev := &cs.events[i]
			if ev.ID == eventID && ev.EventType == "quick_import_requested" && ev.TMDBID == tmdbID && ev.Season == season {
				cp := *ev
				return &cp, nil
			}
		}
		return nil, nil
	}
	var ev RequestEvent
	var detailsRaw string
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT id, tmdb_id, season, event_type, from_status, to_status,
		       source, actor_id, actor_name, message, details, COALESCE(created_at,'')
		FROM media_request_events
		WHERE id = ? AND event_type = 'quick_import_requested'`, eventID).Scan(
		&ev.ID, &ev.TMDBID, &ev.Season, &ev.EventType, &ev.FromStatus, &ev.ToStatus,
		&ev.Source, &ev.ActorID, &ev.ActorName, &ev.Message, &detailsRaw, &ev.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if ev.TMDBID != tmdbID || ev.Season != season {
		return nil, nil
	}
	ev.Details = map[string]any{}
	if strings.TrimSpace(detailsRaw) != "" {
		_ = json.Unmarshal([]byte(detailsRaw), &ev.Details)
	}
	return &ev, nil
}

// sourceSubmissionEvent returns the submission that owns one transfer source
// for a target season (legacy source_submission).
func (s *Service) sourceSubmissionEvent(ctx context.Context, source string, tmdbID int64, season int) (*RequestEvent, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		var best *RequestEvent
		for i := range cs.events {
			ev := &cs.events[i]
			if ev.TMDBID == tmdbID && ev.Season == season && ev.Source == source && ev.EventType == "quick_import_requested" {
				if best == nil || ev.ID > best.ID {
					cp := *ev
					best = &cp
				}
			}
		}
		return best, nil
	}
	var ev RequestEvent
	var detailsRaw string
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT id, tmdb_id, season, event_type, from_status, to_status,
		       source, actor_id, actor_name, message, details, COALESCE(created_at,'')
		FROM media_request_events
		WHERE tmdb_id = ? AND season = ? AND source = ? AND event_type = 'quick_import_requested'
		ORDER BY id DESC LIMIT 1`, tmdbID, season, source).Scan(
		&ev.ID, &ev.TMDBID, &ev.Season, &ev.EventType, &ev.FromStatus, &ev.ToStatus,
		&ev.Source, &ev.ActorID, &ev.ActorName, &ev.Message, &detailsRaw, &ev.CreatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	ev.Details = map[string]any{}
	if strings.TrimSpace(detailsRaw) != "" {
		_ = json.Unmarshal([]byte(detailsRaw), &ev.Details)
	}
	return &ev, nil
}

// hasQuickSubmissionEvent reports whether a ticket carries any durable
// quick_import_requested submission (legacy _quick_submission_exists).
func (s *Service) hasQuickSubmissionEvent(ctx context.Context, tmdbID int64, season int) (bool, error) {
	events, err := s.GetRequestEvents(ctx, tmdbID, season, 200)
	if err != nil {
		return false, err
	}
	for _, ev := range events {
		if ev.EventType == "quick_import_requested" {
			return true, nil
		}
	}
	return false, nil
}

// latestSubmissionSourceFor returns the source of the newest submission-like
// event for a ticket (used by the worker's "upload link changed" guards).
func (s *Service) latestSubmissionSourceFor(ctx context.Context, tmdbID int64, season int) (string, error) {
	ev, err := s.latestQuickSubmissionEvent(ctx, tmdbID, season)
	if err != nil || ev == nil {
		return "", err
	}
	return ev.Source, nil
}

// hasQuickTransferEvent reports whether a submission source already produced a
// completed/accepted transfer for the ticket (duplicate-job guard: the worker
// must never transfer the same share twice).
func (s *Service) hasQuickTransferEvent(ctx context.Context, source string, tmdbID int64) (bool, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return false, err
	}
	if source == "" {
		return false, nil
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		for i := range cs.events {
			ev := &cs.events[i]
			if ev.TMDBID == tmdbID && ev.Source == source &&
				(ev.EventType == "quick_import_transferred" || ev.EventType == "quick_import_transfer_accepted") {
				return true, nil
			}
		}
		return false, nil
	}
	var one int
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT 1 FROM media_request_events
		WHERE tmdb_id = ? AND source = ?
		  AND event_type IN ('quick_import_transferred','quick_import_transfer_accepted')
		LIMIT 1`, tmdbID, source).Scan(&one)
	if err != nil {
		if err == sql.ErrNoRows {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
