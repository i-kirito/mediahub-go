package sysops

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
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
	clauses := []string{
		`NOT EXISTS (SELECT 1 FROM insight_ignores ig WHERE ig.item_id = refiner_items.item_id)`,
	}
	var args []any
	if mt := strings.TrimSpace(mediaType); mt != "" {
		clauses = append(clauses, `LOWER(media_type) = LOWER(?)`)
		args = append(args, mt)
	}
	if ln := strings.TrimSpace(libraryName); ln != "" {
		clauses = append(clauses, `LOWER(library_name) = LOWER(?)`)
		args = append(args, ln)
	}
	where := " WHERE " + strings.Join(clauses, " AND ")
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

// HasRefinerItems reports whether refiner_items contains at least one indexed row
// (regardless of insight_ignores or active filters).
func (s *Store) HasRefinerItems(ctx context.Context) (bool, error) {
	if !s.hasMediaHubSQL() {
		return false, nil
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return false, err
	}
	var count int
	if err := s.mhReader.QueryRowContext(ctx, `SELECT COUNT(1) FROM refiner_items`).Scan(&count); err != nil {
		return false, fmt.Errorf("count refiner_items: %w", err)
	}
	return count > 0, nil
}

// LoadIgnoredItemIDs returns the set of item IDs recorded in insight_ignores.
func (s *Store) LoadIgnoredItemIDs(ctx context.Context) (map[string]struct{}, error) {
	if !s.hasMediaHubSQL() {
		return nil, nil
	}
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, err
	}
	rows, err := s.mhReader.QueryContext(ctx, `SELECT item_id FROM insight_ignores`)
	if err != nil {
		return nil, fmt.Errorf("query insight_ignores: %w", err)
	}
	defer rows.Close()

	out := make(map[string]struct{})
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan insight_ignores: %w", err)
		}
		if id = strings.TrimSpace(id); id != "" {
			out[id] = struct{}{}
		}
	}
	return out, rows.Err()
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
