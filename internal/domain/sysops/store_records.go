package sysops

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ---------------- Insight Store Operations ----------------

type refinerRow struct {
	ItemID           string
	Title            string
	MediaType        string
	LibraryName      string
	Resolution       string
	VideoCodec       string
	AudioCodec       string
	Bitrate          int64
	SizeBytes        int64
	HasHDR           bool
	HasDoVi          bool
	Score            int
	UpgradeCandidate bool
}

func (s *Store) LoadRefinerItems(ctx context.Context, mediaType, libraryName string) ([]refinerRow, error) {
	if !s.hasMediaHubSQL() {
		return nil, nil
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	var clauses []string
	var args []any
	if mt := strings.TrimSpace(mediaType); mt != "" {
		clauses = append(clauses, `LOWER(media_type) = LOWER(?)`)
		args = append(args, mt)
	}
	if ln := strings.TrimSpace(libraryName); ln != "" {
		clauses = append(clauses, `LOWER(library_name) = LOWER(?)`)
		args = append(args, ln)
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	rows, err := s.mhReader.QueryContext(ctx, `
		SELECT item_id, COALESCE(title,''), COALESCE(media_type,''), COALESCE(library_name,''),
			COALESCE(resolution,''), COALESCE(video_codec,''), COALESCE(audio_codec,''),
			COALESCE(bitrate,0), COALESCE(size_bytes,0), COALESCE(has_hdr,0), COALESCE(has_dovi,0),
			COALESCE(score,0), COALESCE(upgrade_candidate,0)
		FROM refiner_items`+where, args...)
	if err != nil {
		return nil, fmt.Errorf("query refiner_items: %w", err)
	}
	defer rows.Close()

	out := make([]refinerRow, 0)
	for rows.Next() {
		var r refinerRow
		var hdrInt, doviInt, upgInt int
		if err := rows.Scan(
			&r.ItemID, &r.Title, &r.MediaType, &r.LibraryName,
			&r.Resolution, &r.VideoCodec, &r.AudioCodec,
			&r.Bitrate, &r.SizeBytes, &hdrInt, &doviInt,
			&r.Score, &upgInt,
		); err != nil {
			return nil, fmt.Errorf("scan refiner_items: %w", err)
		}
		r.HasHDR = hdrInt != 0
		r.HasDoVi = doviInt != 0
		r.UpgradeCandidate = upgInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------------- Scrape History Store Operations ----------------

func (s *Store) InsertScrapeEvent(ctx context.Context, input ScrapeEventInput, retentionDays int) (ScrapeEvent, int64, error) {
	itemKey := strings.TrimSpace(input.ItemKey)
	if itemKey == "" {
		return ScrapeEvent{}, 0, fmt.Errorf("%w: item_key is required", ErrInvalidArgument)
	}
	eventType := strings.TrimSpace(input.EventType)
	if eventType == "" {
		eventType = "scrape"
	}

	now := input.CreatedAt
	if now.IsZero() {
		now = s.nowFn().UTC()
	} else {
		now = now.UTC()
	}
	createdAt := formatTimeUTC(now)
	occurredAt := input.OccurredAt
	if occurredAt <= 0 {
		occurredAt = float64(now.UnixNano()) / 1e9
	}

	var detailMap map[string]any
	detailJSON := "{}"
	if len(input.Detail) > 0 {
		detailMap = SanitizeMap(input.Detail)
		if b, err := json.Marshal(detailMap); err == nil {
			detailJSON = string(b)
		}
	} else if trimmed := strings.TrimSpace(input.DetailJSON); trimmed != "" {
		detailJSON = SanitizeText(trimmed)
		var parsed map[string]any
		if err := json.Unmarshal([]byte(detailJSON), &parsed); err == nil {
			detailMap = parsed
		}
	}

	ev := ScrapeEvent{
		ItemKey:    itemKey,
		EventType:  eventType,
		DetailJSON: detailJSON,
		Detail:     detailMap,
		OccurredAt: occurredAt,
		CreatedAt:  createdAt,
	}

	if retentionDays <= 0 {
		retentionDays = defaultScrapeTTLDays
	}
	cutoff := formatTimeUTC(s.nowFn().UTC().AddDate(0, 0, -retentionDays))

	if !s.hasTelemetrySQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		var pruned int64
		kept := make([]ScrapeEvent, 0, len(s.memScrapeEvents)+1)
		for _, old := range s.memScrapeEvents {
			if old.CreatedAt < cutoff {
				pruned++
				continue
			}
			kept = append(kept, old)
		}
		s.memScrapeNextID++
		ev.ID = s.memScrapeNextID
		kept = append(kept, ev)
		s.memScrapeEvents = kept
		return ev, pruned, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return ScrapeEvent{}, 0, err
	}
	s.telWriteMu.Lock()
	defer s.telWriteMu.Unlock()

	var pruned int64
	if delRes, err := s.telWriter.ExecContext(ctx, `DELETE FROM emby_scrape_events WHERE created_at < ?`, cutoff); err == nil {
		if n, err := delRes.RowsAffected(); err == nil {
			pruned = n
		}
	}

	res, err := s.telWriter.ExecContext(ctx, `
		INSERT INTO emby_scrape_events (item_key, event_type, detail_json, occurred_at, created_at)
		VALUES (?, ?, ?, ?, ?)
	`, ev.ItemKey, ev.EventType, ev.DetailJSON, ev.OccurredAt, ev.CreatedAt)
	if err != nil {
		return ScrapeEvent{}, pruned, fmt.Errorf("insert emby_scrape_events: %w", err)
	}
	if id, err := res.LastInsertId(); err == nil {
		ev.ID = id
	}
	return ev, pruned, nil
}

func (s *Store) PruneScrapeEvents(ctx context.Context, retentionDays int) (int64, error) {
	if retentionDays <= 0 {
		retentionDays = defaultScrapeTTLDays
	}
	cutoff := formatTimeUTC(s.nowFn().UTC().AddDate(0, 0, -retentionDays))

	if !s.hasTelemetrySQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		var pruned int64
		kept := make([]ScrapeEvent, 0, len(s.memScrapeEvents))
		for _, ev := range s.memScrapeEvents {
			if ev.CreatedAt < cutoff {
				pruned++
				continue
			}
			kept = append(kept, ev)
		}
		s.memScrapeEvents = kept
		return pruned, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return 0, err
	}
	s.telWriteMu.Lock()
	defer s.telWriteMu.Unlock()
	res, err := s.telWriter.ExecContext(ctx, `DELETE FROM emby_scrape_events WHERE created_at < ?`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("prune emby_scrape_events: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Store) ListScrapeEvents(ctx context.Context, f ScrapeHistoryFilter) (ScrapeHistoryListResponse, error) {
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
		qLower := strings.ToLower(strings.TrimSpace(f.Query))
		filtered := make([]ScrapeEvent, 0, len(s.memScrapeEvents))
		for i := len(s.memScrapeEvents) - 1; i >= 0; i-- {
			ev := s.memScrapeEvents[i]
			if f.ItemKey != "" && ev.ItemKey != f.ItemKey {
				continue
			}
			if f.EventType != "" && ev.EventType != f.EventType {
				continue
			}
			if sinceNorm != "" && ev.CreatedAt < sinceNorm {
				continue
			}
			if qLower != "" {
				haystack := strings.ToLower(ev.ItemKey + " " + ev.EventType + " " + ev.DetailJSON)
				if !strings.Contains(haystack, qLower) {
					continue
				}
			}
			filtered = append(filtered, ev)
		}
		total := len(filtered)
		if offset >= total {
			return ScrapeHistoryListResponse{Status: "success", Items: []ScrapeEvent{}, Total: total, Limit: limit, Offset: offset}, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return ScrapeHistoryListResponse{Status: "success", Items: filtered[offset:end], Total: total, Limit: limit, Offset: offset}, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return ScrapeHistoryListResponse{}, err
	}
	var clauses []string
	var args []any
	if ik := strings.TrimSpace(f.ItemKey); ik != "" {
		clauses = append(clauses, `item_key = ?`)
		args = append(args, ik)
	}
	if et := strings.TrimSpace(f.EventType); et != "" {
		clauses = append(clauses, `event_type = ?`)
		args = append(args, et)
	}
	if sinceNorm != "" {
		clauses = append(clauses, `created_at >= ?`)
		args = append(args, sinceNorm)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		pat := "%" + q + "%"
		clauses = append(clauses, `(item_key LIKE ? OR event_type LIKE ? OR detail_json LIKE ?)`)
		args = append(args, pat, pat, pat)
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}

	var total int
	if err := s.telReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM emby_scrape_events`+where, args...).Scan(&total); err != nil {
		return ScrapeHistoryListResponse{}, fmt.Errorf("count emby_scrape_events: %w", err)
	}
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.telReader.QueryContext(ctx, `
		SELECT id, item_key, event_type, COALESCE(detail_json,'{}'), occurred_at, created_at
		FROM emby_scrape_events`+where+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return ScrapeHistoryListResponse{}, fmt.Errorf("query emby_scrape_events: %w", err)
	}
	defer rows.Close()

	items := make([]ScrapeEvent, 0, limit)
	for rows.Next() {
		var ev ScrapeEvent
		if err := rows.Scan(&ev.ID, &ev.ItemKey, &ev.EventType, &ev.DetailJSON, &ev.OccurredAt, &ev.CreatedAt); err != nil {
			return ScrapeHistoryListResponse{}, err
		}
		var detail map[string]any
		if err := json.Unmarshal([]byte(ev.DetailJSON), &detail); err == nil {
			ev.Detail = detail
		}
		items = append(items, ev)
	}
	return ScrapeHistoryListResponse{Status: "success", Items: items, Total: total, Limit: limit, Offset: offset}, rows.Err()
}

func (s *Store) GetScrapeSummary(ctx context.Context) (ScrapeSummaryResponse, error) {
	now := s.nowFn().UTC()
	cutoff24h := formatTimeUTC(now.Add(-24 * time.Hour))
	resp := ScrapeSummaryResponse{
		Status:        "success",
		RetentionDays: defaultScrapeTTLDays,
		ByEventType:   []AuditCountBucket{},
	}

	if !s.hasTelemetrySQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		items := make(map[string]struct{})
		byType := make(map[string]int)
		for _, ev := range s.memScrapeEvents {
			resp.TotalEvents++
			items[ev.ItemKey] = struct{}{}
			if ev.CreatedAt >= cutoff24h {
				resp.Last24hEvents++
			}
			byType[ev.EventType]++
			if resp.OldestAt == "" || ev.CreatedAt < resp.OldestAt {
				resp.OldestAt = ev.CreatedAt
			}
			if resp.NewestAt == "" || ev.CreatedAt > resp.NewestAt {
				resp.NewestAt = ev.CreatedAt
			}
		}
		resp.UniqueItems = len(items)
		resp.ByEventType = mapToBuckets(byType, 20)
		return resp, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return ScrapeSummaryResponse{}, err
	}
	if err := s.telReader.QueryRowContext(ctx, `
		SELECT COUNT(1), COUNT(DISTINCT item_key), COALESCE(MIN(created_at),''), COALESCE(MAX(created_at),'')
		FROM emby_scrape_events
	`).Scan(&resp.TotalEvents, &resp.UniqueItems, &resp.OldestAt, &resp.NewestAt); err != nil {
		return ScrapeSummaryResponse{}, fmt.Errorf("scrape summary: %w", err)
	}
	if err := s.telReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM emby_scrape_events WHERE created_at >= ?`, cutoff24h).Scan(&resp.Last24hEvents); err != nil {
		return ScrapeSummaryResponse{}, err
	}
	var err error
	if resp.ByEventType, err = queryGroupedCounts(ctx, s.telReader, `SELECT event_type, COUNT(1) AS cnt FROM emby_scrape_events GROUP BY event_type ORDER BY cnt DESC LIMIT 20`); err != nil {
		return ScrapeSummaryResponse{}, err
	}
	return resp, nil
}

// ---------------- Users Meta Store Operations ----------------

func (s *Store) ListUsersMeta(ctx context.Context) (map[string]ManagedUser, error) {
	if !s.hasMediaHubSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make(map[string]ManagedUser, len(s.memUsersMeta))
		for k, v := range s.memUsersMeta {
			out[k] = v
		}
		return out, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := s.mhReader.QueryContext(ctx, `
		SELECT user_id, COALESCE(expire_date,''), COALESCE(note,''), COALESCE(max_concurrent,0),
			COALESCE(risk_level,'safe'), COALESCE(is_vip,0), COALESCE(points,0),
			COALESCE(block_routes,''), COALESCE(allow_routes,''), COALESCE(remark,''),
			COALESCE(admin_disabled,0), COALESCE(tags,''), COALESCE(hidden_libraries,''),
			COALESCE(updated_at,'')
		FROM users_meta
	`)
	if err != nil {
		return nil, fmt.Errorf("query users_meta: %w", err)
	}
	defer rows.Close()

	out := make(map[string]ManagedUser)
	for rows.Next() {
		var u ManagedUser
		var isVIP, admDis int
		if err := rows.Scan(
			&u.UserID, &u.ExpireDate, &u.Note, &u.MaxConcurrent,
			&u.RiskLevel, &isVIP, &u.Points,
			&u.BlockRoutes, &u.AllowRoutes, &u.Remark,
			&admDis, &u.Tags, &u.HiddenLibraries,
			&u.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan users_meta: %w", err)
		}
		u.IsVIP = isVIP != 0
		u.AdminDisabled = admDis != 0
		if u.RiskLevel == "" {
			u.RiskLevel = "safe"
		}
		out[u.UserID] = u
	}
	return out, rows.Err()
}

func (s *Store) GetUserMeta(ctx context.Context, userID string) (ManagedUser, bool, error) {
	if !s.hasMediaHubSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		u, ok := s.memUsersMeta[userID]
		return u, ok, nil
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return ManagedUser{}, false, err
	}
	var u ManagedUser
	var isVIP, admDis int
	err := s.mhReader.QueryRowContext(ctx, `
		SELECT user_id, COALESCE(expire_date,''), COALESCE(note,''), COALESCE(max_concurrent,0),
			COALESCE(risk_level,'safe'), COALESCE(is_vip,0), COALESCE(points,0),
			COALESCE(block_routes,''), COALESCE(allow_routes,''), COALESCE(remark,''),
			COALESCE(admin_disabled,0), COALESCE(tags,''), COALESCE(hidden_libraries,''),
			COALESCE(updated_at,'')
		FROM users_meta WHERE user_id = ?
	`, userID).Scan(
		&u.UserID, &u.ExpireDate, &u.Note, &u.MaxConcurrent,
		&u.RiskLevel, &isVIP, &u.Points,
		&u.BlockRoutes, &u.AllowRoutes, &u.Remark,
		&admDis, &u.Tags, &u.HiddenLibraries,
		&u.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return ManagedUser{}, false, nil
	}
	if err != nil {
		return ManagedUser{}, false, fmt.Errorf("query users_meta %s: %w", userID, err)
	}
	u.IsVIP = isVIP != 0
	u.AdminDisabled = admDis != 0
	if u.RiskLevel == "" {
		u.RiskLevel = "safe"
	}
	return u, true, nil
}

func (s *Store) UpsertUserMeta(ctx context.Context, u ManagedUser) (ManagedUser, error) {
	nowStr := formatTimeUTC(s.nowFn().UTC())
	if u.RiskLevel == "" {
		u.RiskLevel = "safe"
	}
	u.UpdatedAt = nowStr

	if !s.hasMediaHubSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memUsersMeta[u.UserID] = u
		return u, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return ManagedUser{}, err
	}
	isVIP := 0
	if u.IsVIP {
		isVIP = 1
	}
	admDis := 0
	if u.AdminDisabled {
		admDis = 1
	}

	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()
	_, err := s.mhWriter.ExecContext(ctx, `
		INSERT INTO users_meta (
			user_id, expire_date, note, created_at, max_concurrent, risk_level,
			is_vip, points, block_routes, allow_routes, remark, admin_disabled,
			tags, hidden_libraries, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			expire_date = excluded.expire_date,
			note = excluded.note,
			max_concurrent = excluded.max_concurrent,
			risk_level = excluded.risk_level,
			is_vip = excluded.is_vip,
			points = excluded.points,
			block_routes = excluded.block_routes,
			allow_routes = excluded.allow_routes,
			remark = excluded.remark,
			admin_disabled = excluded.admin_disabled,
			tags = excluded.tags,
			hidden_libraries = excluded.hidden_libraries,
			updated_at = excluded.updated_at
	`, u.UserID, u.ExpireDate, u.Note, nowStr, u.MaxConcurrent, u.RiskLevel,
		isVIP, u.Points, u.BlockRoutes, u.AllowRoutes, u.Remark, admDis,
		u.Tags, u.HiddenLibraries, u.UpdatedAt)
	if err != nil {
		return ManagedUser{}, fmt.Errorf("upsert users_meta: %w", err)
	}
	_, _ = s.mhWriter.ExecContext(ctx, `
		INSERT INTO user_expiries (
			user_id, username, expire_at, is_vip, admin_disabled, note, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			username = COALESCE(NULLIF(excluded.username,''), user_expiries.username),
			expire_at = excluded.expire_at,
			is_vip = excluded.is_vip,
			admin_disabled = excluded.admin_disabled,
			note = excluded.note,
			updated_at = excluded.updated_at
	`, u.UserID, u.Username, u.ExpireDate, isVIP, admDis, u.Note, nowStr, u.UpdatedAt)
	return u, nil
}

// ---------------- Invitations Store Operations ----------------

func (s *Store) InsertInvite(ctx context.Context, inv Invite) error {
	if !s.hasMediaHubSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		s.memInvites[inv.Code] = inv
		return nil
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()
	_, err := s.mhWriter.ExecContext(ctx, `
		INSERT INTO invite_codes (
			code, days, used_count, max_uses, status, template_user_id,
			invite_type, routes, route_mode, used_by, used_at, expires_at, created_at, updated_at, note
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, inv.Code, inv.Days, inv.UsedCount, inv.MaxUses, inv.Status, inv.TemplateUserID,
		inv.Type, inv.Routes, inv.RouteMode, inv.UsedBy, inv.UsedAt, inv.ExpiresAt, inv.CreatedAt, inv.CreatedAt, inv.Note)
	if err != nil {
		return fmt.Errorf("insert invite_codes: %w", err)
	}
	return nil
}

func (s *Store) ListInvites(ctx context.Context, f InviteFilter) ([]Invite, int, error) {
	limit, offset := normalizeLimitOffset(f.Limit, f.Offset)
	if !s.hasMediaHubSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]Invite, 0, len(s.memInvites))
		qLower := strings.ToLower(strings.TrimSpace(f.Query))
		for _, inv := range s.memInvites {
			if f.Type != "" && inv.Type != f.Type {
				continue
			}
			if f.Status != nil && inv.Status != *f.Status {
				continue
			}
			if qLower != "" && !strings.Contains(strings.ToLower(inv.Code+" "+inv.Note+" "+inv.UsedBy), qLower) {
				continue
			}
			out = append(out, inv)
		}
		// sort newest first
		for i := 0; i < len(out); i++ {
			for j := i + 1; j < len(out); j++ {
				if out[j].CreatedAt > out[i].CreatedAt {
					out[i], out[j] = out[j], out[i]
				}
			}
		}
		total := len(out)
		if offset >= total {
			return []Invite{}, total, nil
		}
		end := offset + limit
		if end > total {
			end = total
		}
		return out[offset:end], total, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return nil, 0, err
	}
	var clauses []string
	var args []any
	if t := strings.TrimSpace(f.Type); t != "" {
		clauses = append(clauses, `invite_type = ?`)
		args = append(args, t)
	}
	if f.Status != nil {
		clauses = append(clauses, `status = ?`)
		args = append(args, *f.Status)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		pat := "%" + q + "%"
		clauses = append(clauses, `(code LIKE ? OR COALESCE(note,'') LIKE ? OR COALESCE(used_by,'') LIKE ?)`)
		args = append(args, pat, pat, pat)
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}

	var total int
	if err := s.mhReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM invite_codes`+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count invite_codes: %w", err)
	}
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.mhReader.QueryContext(ctx, `
		SELECT code, COALESCE(days,30), COALESCE(used_count,0), COALESCE(max_uses,1),
			COALESCE(created_at,''), COALESCE(expires_at,''), COALESCE(used_at,''), COALESCE(used_by,''),
			COALESCE(status,0), COALESCE(template_user_id,''), COALESCE(invite_type,'register'),
			COALESCE(routes,''), COALESCE(route_mode,'block'), COALESCE(note,'')
		FROM invite_codes`+where+` ORDER BY created_at DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, fmt.Errorf("query invite_codes: %w", err)
	}
	defer rows.Close()

	items := make([]Invite, 0, limit)
	for rows.Next() {
		var inv Invite
		if err := rows.Scan(
			&inv.Code, &inv.Days, &inv.UsedCount, &inv.MaxUses,
			&inv.CreatedAt, &inv.ExpiresAt, &inv.UsedAt, &inv.UsedBy,
			&inv.Status, &inv.TemplateUserID, &inv.Type,
			&inv.Routes, &inv.RouteMode, &inv.Note,
		); err != nil {
			return nil, 0, err
		}
		items = append(items, inv)
	}
	return items, total, rows.Err()
}

func (s *Store) DeleteInvite(ctx context.Context, code string) (bool, error) {
	if !s.hasMediaHubSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if _, ok := s.memInvites[code]; !ok {
			return false, nil
		}
		delete(s.memInvites, code)
		return true, nil
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return false, err
	}
	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()
	res, err := s.mhWriter.ExecContext(ctx, `DELETE FROM invite_codes WHERE code = ?`, code)
	if err != nil {
		return false, fmt.Errorf("delete invite_codes: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) ConsumeInvite(ctx context.Context, code, usedBy string) (Invite, error) {
	now := s.nowFn().UTC()
	nowStr := formatTimeUTC(now)

	if !s.hasMediaHubSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		inv, ok := s.memInvites[code]
		if !ok {
			return Invite{}, ErrNotFound
		}
		if inv.ExpiresAt != "" {
			if exp, ok := parseTimeFlexible(inv.ExpiresAt); ok && !now.Before(exp) {
				return Invite{}, ErrInviteExpired
			}
		}
		if inv.UsedCount >= inv.MaxUses || inv.Status != 0 {
			return Invite{}, ErrInviteExhausted
		}
		inv.UsedCount++
		inv.UsedAt = nowStr
		inv.UsedBy = usedBy
		if inv.UsedCount >= inv.MaxUses {
			inv.Status = 1
		}
		s.memInvites[code] = inv
		return inv, nil
	}

	if err := s.EnsureSchema(ctx); err != nil {
		return Invite{}, err
	}
	s.mhWriteMu.Lock()
	defer s.mhWriteMu.Unlock()

	tx, err := s.mhWriter.BeginTx(ctx, nil)
	if err != nil {
		return Invite{}, err
	}
	defer tx.Rollback()

	var inv Invite
	err = tx.QueryRowContext(ctx, `
		SELECT code, COALESCE(days,30), COALESCE(used_count,0), COALESCE(max_uses,1),
			COALESCE(created_at,''), COALESCE(expires_at,''), COALESCE(used_at,''), COALESCE(used_by,''),
			COALESCE(status,0), COALESCE(template_user_id,''), COALESCE(invite_type,'register'),
			COALESCE(routes,''), COALESCE(route_mode,'block'), COALESCE(note,'')
		FROM invite_codes WHERE code = ?
	`, code).Scan(
		&inv.Code, &inv.Days, &inv.UsedCount, &inv.MaxUses,
		&inv.CreatedAt, &inv.ExpiresAt, &inv.UsedAt, &inv.UsedBy,
		&inv.Status, &inv.TemplateUserID, &inv.Type,
		&inv.Routes, &inv.RouteMode, &inv.Note,
	)
	if err == sql.ErrNoRows {
		return Invite{}, ErrNotFound
	}
	if err != nil {
		return Invite{}, err
	}
	if inv.ExpiresAt != "" {
		if exp, ok := parseTimeFlexible(inv.ExpiresAt); ok && !now.Before(exp) {
			return Invite{}, ErrInviteExpired
		}
	}
	if inv.UsedCount >= inv.MaxUses || inv.Status != 0 {
		return Invite{}, ErrInviteExhausted
	}
	inv.UsedCount++
	inv.UsedAt = nowStr
	inv.UsedBy = usedBy
	if inv.UsedCount >= inv.MaxUses {
		inv.Status = 1
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE invite_codes SET used_count = ?, used_at = ?, used_by = ?, status = ?, updated_at = ? WHERE code = ?
	`, inv.UsedCount, inv.UsedAt, inv.UsedBy, inv.Status, nowStr, inv.Code); err != nil {
		return Invite{}, err
	}
	if err := tx.Commit(); err != nil {
		return Invite{}, err
	}
	return inv, nil
}
