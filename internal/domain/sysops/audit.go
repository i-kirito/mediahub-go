package sysops

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// RecordAudit persists an audit log entry into telemetry.db after scrubbing all sensitive fields
// (token, cookie, password, secret, api_key, authorization, etc.). Safe for concurrent callers.
func (s *Service) RecordAudit(ctx context.Context, entry AuditEntry) error {
	if s == nil || s.store == nil {
		return nil
	}
	_, err := s.store.InsertAudit(ctx, entry)
	return err
}

// recordAuditFromRequest is a best-effort internal helper for recording admin mutations.
func (s *Service) recordAuditFromRequest(ctx context.Context, r *http.Request, action, resourceType, resourceID, status string, details map[string]any) {
	actorID, actorName := s.resolveActor(r)
	entry := AuditEntry{
		UserID:       actorID,
		UserName:     actorName,
		Action:       action,
		ResourceType: resourceType,
		ResourceID:   resourceID,
		IPAddress:    extractClientIP(r),
		UserAgent:    extractUserAgent(r),
		DetailsMap:   details,
		Status:       status,
	}
	_ = s.RecordAudit(ctx, entry)
}

// QueryAuditLogs queries paginated audit logs merged from legacy mediahub.db
// audit_logs and Go telemetry.db audit_logs.
func (s *Service) QueryAuditLogs(ctx context.Context, filter AuditFilter) (AuditListResponse, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	records, err := s.queryAuditRecordsMerged(ctx, filter)
	if err != nil {
		return AuditListResponse{}, err
	}
	total := len(records)
	if offset >= total {
		records = []AuditRecord{}
	} else {
		end := offset + limit
		if end > total {
			end = total
		}
		records = records[offset:end]
	}
	return AuditListResponse{
		Status: "success",
		Items:  records,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

// GetAuditSummary returns aggregated audit statistics across both audit stores.
func (s *Service) GetAuditSummary(ctx context.Context) (AuditSummaryResponse, error) {
	now := s.nowFn().UTC()
	cutoff24h := now.Add(-24 * time.Hour)
	records, err := s.queryAuditRecordsMerged(ctx, AuditFilter{})
	if err != nil {
		return AuditSummaryResponse{}, err
	}
	resp := AuditSummaryResponse{
		Status:         "success",
		ByAction:       []AuditCountBucket{},
		ByStatus:       []AuditCountBucket{},
		TopActors:      []AuditCountBucket{},
		GeneratedAtUTC: formatTimeUTC(now),
	}
	actionMap := make(map[string]int)
	statusMap := make(map[string]int)
	actorMap := make(map[string]int)
	for _, r := range records {
		resp.Total++
		if ts, ok := parseTimeFlexible(r.CreatedAt); ok {
			if !ts.Before(cutoff24h) {
				resp.Last24h++
			}
		} else if r.Timestamp > 0 && r.Timestamp >= float64(cutoff24h.Unix()) {
			resp.Last24h++
		}
		actionMap[r.Action]++
		statusMap[firstNonEmpty(r.Status, "success")]++
		actor := firstNonEmpty(r.UserName, r.UserID, "system")
		actorMap[actor]++
	}
	resp.ByAction = mapToBuckets(actionMap, 20)
	resp.ByStatus = mapToBuckets(statusMap, 10)
	resp.TopActors = mapToBuckets(actorMap, 10)
	return resp, nil
}

func (s *Service) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	days := parseIntQuery(r, "days", 7)
	if r.URL.Query().Get("days") == "" {
		days = 7
	}
	if days > 365 {
		days = 365
	}
	filter := AuditFilter{
		Actor:        firstNonEmpty(q.Get("actor"), q.Get("user"), q.Get("user_id")),
		Action:       strings.TrimSpace(q.Get("action")),
		Status:       strings.TrimSpace(q.Get("status")),
		ResourceType: strings.TrimSpace(q.Get("resource_type")),
		Since:        strings.TrimSpace(q.Get("since")),
		Query:        firstNonEmpty(q.Get("q"), q.Get("search")),
		Limit:        parseIntQuery(r, "limit", defaultPageLimit),
		Offset:       parseIntQuery(r, "offset", 0),
	}
	records, err := s.queryAuditRecordsSinceDays(r.Context(), filter, days)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	total := len(records)
	limit := filter.Limit
	if limit <= 0 {
		limit = defaultPageLimit
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	if offset >= total {
		records = []AuditRecord{}
	} else {
		end := offset + limit
		if end > total {
			end = total
		}
		records = records[offset:end]
	}
	legacyRows := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		legacyRows = append(legacyRows, auditRecordToLegacyMap(rec))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    legacyRows,
		"items":   records,
		"total":   total,
		"limit":   limit,
		"offset":  offset,
	})
}

func (s *Service) handleAuditSummary(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetAuditSummary(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
