package sysops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const kvKeyRiskExtraConfig = "compat_risk_extra_config"

type riskExtraConfig struct {
	EnableSysNotification bool   `json:"enable_sys_notification"`
	ViolationAction       string `json:"violation_action"`
}

func (s *Service) loadRiskExtraConfig(ctx context.Context, rules RiskRules) riskExtraConfig {
	extra := riskExtraConfig{
		EnableSysNotification: true,
		ViolationAction:       "warn_only",
	}
	if rules.AutoDisableUser {
		extra.ViolationAction = "ban"
	}
	var saved riskExtraConfig
	if ok, _ := s.getKVJSON(ctx, kvKeyRiskExtraConfig, &saved); ok {
		extra.EnableSysNotification = saved.EnableSysNotification
		if strings.TrimSpace(saved.ViolationAction) != "" {
			extra.ViolationAction = strings.TrimSpace(saved.ViolationAction)
		}
	}
	return extra
}

// ---------------- P2:risk (9 endpoints) ----------------

func (s *Service) handleRiskGetConfig(w http.ResponseWriter, r *http.Request) {
	rules, err := s.GetRiskRules(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	extra := s.loadRiskExtraConfig(r.Context(), rules)
	cfg := map[string]any{
		"enable_risk_control":     rules.Enabled,
		"enable_sys_notification": extra.EnableSysNotification,
		"default_max_concurrent":  rules.MaxConcurrentStreams,
		"violation_action":        extra.ViolationAction,
		"dry_run":                 rules.DryRun,
		"max_concurrent_streams":  rules.MaxConcurrentStreams,
		"max_concurrent_devices":  rules.MaxConcurrentDevices,
		"max_concurrent_ips":      rules.MaxConcurrentIPs,
		"exempt_admins":           rules.ExemptAdmins,
		"auto_disable_user":       rules.AutoDisableUser,
		"playing_only":            rules.PlayingOnly,
		"cooldown_minutes":        rules.CooldownMinutes,
		"whitelist_user_ids":      rules.WhitelistUserIDs,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":                  "success",
		"success":                 true,
		"enable_risk_control":     rules.Enabled,
		"enable_sys_notification": extra.EnableSysNotification,
		"default_max_concurrent":  rules.MaxConcurrentStreams,
		"violation_action":        extra.ViolationAction,
		"dry_run":                 rules.DryRun,
		"rules":                   rules,
		"data":                    cfg,
	})
}

func (s *Service) handleRiskSaveConfig(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnableRiskControl     *bool    `json:"enable_risk_control"`
		Enabled               *bool    `json:"enabled"`
		EnableSysNotification *bool    `json:"enable_sys_notification"`
		DefaultMaxConcurrent  *int     `json:"default_max_concurrent"`
		ViolationAction       *string  `json:"violation_action"`
		DryRun                *bool    `json:"dry_run"`
		MaxConcurrentStreams  *int     `json:"max_concurrent_streams"`
		MaxConcurrentDevices  *int     `json:"max_concurrent_devices"`
		MaxConcurrentIPs      *int     `json:"max_concurrent_ips"`
		ExemptAdmins          *bool    `json:"exempt_admins"`
		AutoDisableUser       *bool    `json:"auto_disable_user"`
		PlayingOnly           *bool    `json:"playing_only"`
		CooldownMinutes       *int     `json:"cooldown_minutes"`
		WhitelistUserIDs      []string `json:"whitelist_user_ids"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	upd := RiskRulesUpdate{
		DryRun:               body.DryRun,
		MaxConcurrentDevices: body.MaxConcurrentDevices,
		MaxConcurrentIPs:     body.MaxConcurrentIPs,
		ExemptAdmins:         body.ExemptAdmins,
		AutoDisableUser:      body.AutoDisableUser,
		PlayingOnly:          body.PlayingOnly,
		CooldownMinutes:      body.CooldownMinutes,
		WhitelistUserIDs:     body.WhitelistUserIDs,
	}
	if body.EnableRiskControl != nil {
		upd.Enabled = body.EnableRiskControl
	} else if body.Enabled != nil {
		upd.Enabled = body.Enabled
	}
	if body.DefaultMaxConcurrent != nil {
		upd.MaxConcurrentStreams = body.DefaultMaxConcurrent
	} else if body.MaxConcurrentStreams != nil {
		upd.MaxConcurrentStreams = body.MaxConcurrentStreams
	}
	if body.ViolationAction != nil && upd.AutoDisableUser == nil {
		va := strings.ToLower(strings.TrimSpace(*body.ViolationAction))
		autoBan := va == "ban" || va == "auto_ban" || va == "disable"
		upd.AutoDisableUser = &autoBan
	}

	saved, err := s.UpdateRiskRules(r.Context(), upd)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	extra := s.loadRiskExtraConfig(r.Context(), saved)
	if body.EnableSysNotification != nil {
		extra.EnableSysNotification = *body.EnableSysNotification
	}
	if body.ViolationAction != nil && strings.TrimSpace(*body.ViolationAction) != "" {
		extra.ViolationAction = strings.TrimSpace(*body.ViolationAction)
	}
	_ = s.setKVJSON(r.Context(), kvKeyRiskExtraConfig, extra)

	s.recordAuditFromRequest(r.Context(), r, "risk.rules.update", "risk_config", "default", "success", map[string]any{
		"enable_risk_control":    saved.Enabled,
		"default_max_concurrent": saved.MaxConcurrentStreams,
		"violation_action":       extra.ViolationAction,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":                  "success",
		"success":                 true,
		"enable_risk_control":     saved.Enabled,
		"enable_sys_notification": extra.EnableSysNotification,
		"default_max_concurrent":  saved.MaxConcurrentStreams,
		"violation_action":        extra.ViolationAction,
		"rules":                   saved,
		"message":                 "风控配置已保存",
	})
}

func mapLegacyRiskAction(act string) string {
	switch strings.ToLower(strings.TrimSpace(act)) {
	case "blocked", "ban":
		return "ban"
	case "kick", "kicked":
		return "kick"
	case "unban", "unblocked":
		return "unban"
	default:
		return "warn"
	}
}

func (s *Service) handleRiskLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	uid := strings.TrimSpace(q.Get("user_id"))
	actionFilter := strings.ToLower(strings.TrimSpace(q.Get("action")))
	limit := parseIntQuery(r, "limit", 100)
	if limit <= 0 {
		limit = 100
	}
	if limit > maxPageLimit {
		limit = maxPageLimit
	}
	offset := parseIntQuery(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}

	merged := make([]map[string]any, 0, 16)
	if s.compatTableExists(r.Context(), "risk_logs") {
		legacy, err := s.queryLegacyRiskLogs(r.Context(), uid, actionFilter, maxPageLimit)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		merged = append(merged, legacy...)
	}

	events, _, err := s.ListRiskEvents(r.Context(), RiskEventFilter{UserID: uid, Limit: maxPageLimit})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	for _, ev := range events {
		legacyAction := mapLegacyRiskAction(ev.Action)
		if actionFilter != "" && actionFilter != "all" && actionFilter != legacyAction && actionFilter != strings.ToLower(ev.Action) {
			continue
		}
		merged = append(merged, map[string]any{
			"id":                 ev.ID,
			"user_id":            ev.UserID,
			"username":           firstNonEmpty(ev.Username, ev.UserID),
			"action":             legacyAction,
			"raw_action":         ev.Action,
			"rule_type":          ev.RuleType,
			"reason":             ev.Reason,
			"concurrent_streams": ev.ConcurrentStreams,
			"unique_devices":     ev.UniqueDevices,
			"unique_ips":         ev.UniqueIPs,
			"ips":                ev.IPs,
			"devices":            ev.Devices,
			"dry_run":            ev.DryRun,
			"resolved":           ev.Resolved,
			"created_at":         ev.CreatedAt,
		})
	}

	sort.SliceStable(merged, func(i, j int) bool {
		mi, _ := merged[i]["created_at"].(string)
		mj, _ := merged[j]["created_at"].(string)
		return mi > mj
	})
	total := len(merged)
	if offset >= total {
		merged = []map[string]any{}
	} else {
		end := offset + limit
		if end > total {
			end = total
		}
		merged = merged[offset:end]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    merged,
		"items":   merged,
		"total":   total,
	})
}

// compatTableExists reports whether a legacy table exists in mediahub.db.
func (s *Service) compatTableExists(ctx context.Context, table string) bool {
	if s == nil || s.store == nil || !s.store.hasMediaHubSQL() || strings.TrimSpace(table) == "" {
		return false
	}
	var count int
	if err := s.store.mhReader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&count); err != nil {
		return false
	}
	return count > 0
}

// queryLegacyRiskLogs reads the legacy Python risk_logs table with frontend-compatible fields.
func (s *Service) queryLegacyRiskLogs(ctx context.Context, userID, actionFilter string, limit int) ([]map[string]any, error) {
	if limit <= 0 || limit > maxPageLimit {
		limit = maxPageLimit
	}
	clauses := make([]string, 0, 2)
	args := make([]any, 0, 3)
	if userID != "" {
		clauses = append(clauses, "COALESCE(user_id,'') = ?")
		args = append(args, userID)
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}
	args = append(args, limit)
	rows, err := s.store.mhReader.QueryContext(ctx, `
		SELECT id, COALESCE(user_id,''), COALESCE(username,''), COALESCE(action,''),
		       COALESCE(reason,''), COALESCE(created_at,'')
		FROM risk_logs`+where+` ORDER BY created_at DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("query legacy risk_logs: %w", err)
	}
	defer rows.Close()

	out := make([]map[string]any, 0)
	for rows.Next() {
		var id int64
		var uid, username, action, reason, createdAt string
		if err := rows.Scan(&id, &uid, &username, &action, &reason, &createdAt); err != nil {
			return nil, fmt.Errorf("scan legacy risk_logs: %w", err)
		}
		legacyAction := mapLegacyRiskAction(action)
		if actionFilter != "" && actionFilter != "all" && actionFilter != legacyAction && actionFilter != strings.ToLower(action) {
			continue
		}
		out = append(out, map[string]any{
			"id":         id,
			"user_id":    uid,
			"username":   firstNonEmpty(username, uid),
			"action":     firstNonEmpty(legacyAction, "warn"),
			"raw_action": action,
			"reason":     reason,
			"created_at": createdAt,
			"source":     "risk_logs",
		})
	}
	return out, rows.Err()
}

func (s *Service) handleRiskOnline(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rules, err := s.GetRiskRules(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	metaMap, _ := s.store.ListUsersMeta(ctx)

	var sessions []EmbySession
	if s.emby != nil && s.emby.Configured() {
		if ss, sErr := s.emby.GetActiveSessions(ctx); sErr == nil {
			sessions = ss
		}
	}

	type onlineUserAgg struct {
		userID   string
		username string
		devices  []map[string]any
		ipSet    map[string]struct{}
	}
	byUser := make(map[string]*onlineUserAgg)
	for _, sess := range sessions {
		uid := strings.TrimSpace(sess.UserID)
		if uid == "" {
			continue
		}
		agg, ok := byUser[uid]
		if !ok {
			agg = &onlineUserAgg{
				userID:   uid,
				username: firstNonEmpty(sess.UserName, uid),
				devices:  make([]map[string]any, 0),
				ipSet:    make(map[string]struct{}),
			}
			byUser[uid] = agg
		}
		ip := normalizeSessionIP(sess.RemoteEndPoint)
		if ip != "" {
			agg.ipSet[ip] = struct{}{}
		}
		agg.devices = append(agg.devices, map[string]any{
			"session_id":  sess.SessionID,
			"device_id":   sess.DeviceID,
			"device_name": firstNonEmpty(sess.DeviceName, sess.Client, "Unknown"),
			"client":      sess.Client,
			"ip":          ip,
			"item_id":     sess.ItemID,
			"item_name":   sess.ItemName,
			"is_playing":  sess.IsPlaying,
			"is_paused":   sess.IsPaused,
		})
	}

	userIDs := make([]string, 0, len(byUser))
	for uid := range byUser {
		userIDs = append(userIDs, uid)
	}
	sort.Strings(userIDs)

	out := make([]map[string]any, 0, len(userIDs))
	for _, uid := range userIDs {
		agg := byUser[uid]
		meta := metaMap[uid]
		limit := rules.MaxConcurrentStreams
		if meta.MaxConcurrent > 0 {
			limit = meta.MaxConcurrent
		}
		isVIP := meta.IsVIP
		isWarning := !isVIP && limit > 0 && len(agg.devices) > limit
		out = append(out, map[string]any{
			"user_id":       agg.userID,
			"username":      agg.username,
			"current_count": len(agg.devices),
			"limit":         limit,
			"is_vip":        isVIP,
			"is_warning":    isWarning,
			"unique_ips":    len(agg.ipSet),
			"devices":       agg.devices,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    out,
		"items":   out,
		"total":   len(out),
	})
}

func (s *Service) handleRiskSummary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := s.GetRiskStatus(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	rules, err := s.GetRiskRules(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	events, _, err := s.ListRiskEvents(ctx, RiskEventFilter{Limit: maxPageLimit})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	globalLimit := rules.MaxConcurrentStreams
	if globalLimit <= 0 {
		globalLimit = 2
	}

	todayStats := map[string]int{"warn": 0, "kick": 0, "ban": 0}
	vipCount := 0
	if s.compatTableExists(ctx, "users_meta") {
		_ = s.store.mhReader.QueryRowContext(ctx, `SELECT COUNT(*) FROM users_meta WHERE is_vip = 1`).Scan(&vipCount)
	}
	if s.compatTableExists(ctx, "risk_logs") {
		tRows, qErr := s.store.mhReader.QueryContext(ctx, `SELECT action, COUNT(*) FROM risk_logs WHERE datetime(created_at) >= datetime('now', '-1 day') GROUP BY action`)
		if qErr == nil {
			for tRows.Next() {
				var act string
				var cnt int
				if tRows.Scan(&act, &cnt) == nil {
					todayStats[mapLegacyRiskAction(act)] += cnt
				}
			}
			_ = tRows.Close()
		}
	}

	type offenderAgg struct {
		UserID   string
		Username string
		Count    int
		LastAt   string
	}
	offMap := make(map[string]*offenderAgg)
	addOffender := func(userID, username string, count int, lastAt string) {
		username = strings.TrimSpace(username)
		if username == "" {
			username = firstNonEmpty(userID, "未知用户")
		}
		key := username
		o, ok := offMap[key]
		if !ok {
			o = &offenderAgg{UserID: userID, Username: username}
			offMap[key] = o
		}
		if o.UserID == "" && userID != "" {
			o.UserID = userID
		}
		o.Count += count
		if lastAt > o.LastAt {
			o.LastAt = lastAt
		}
	}

	// Legacy Python risk_logs aggregates (real production history).
	if s.compatTableExists(ctx, "risk_logs") {
		rows, qErr := s.store.mhReader.QueryContext(ctx, `
			SELECT COALESCE(NULLIF(username, ''), '未知用户') AS username,
			       COUNT(*) AS total_violations,
			       COALESCE(MAX(user_id), '') AS user_id,
			       COALESCE(MAX(created_at), '') AS last_at
			FROM risk_logs
			GROUP BY username
			ORDER BY total_violations DESC LIMIT 50`)
		if qErr == nil {
			for rows.Next() {
				var username, userID, lastAt string
				var cnt int
				if rows.Scan(&username, &cnt, &userID, &lastAt) == nil {
					addOffender(userID, username, cnt, lastAt)
				}
			}
			_ = rows.Close()
		}
	}

	cutoff := s.nowFn().UTC().Add(-24 * time.Hour)
	banCount, kickCount, warnCount := 0, 0, 0
	for _, ev := range events {
		act := mapLegacyRiskAction(ev.Action)
		switch act {
		case "ban":
			banCount++
		case "kick":
			kickCount++
		case "warn":
			warnCount++
		}
		if ts, ok := parseTimeFlexible(ev.CreatedAt); ok && !ts.Before(cutoff) {
			if _, exists := todayStats[act]; exists {
				todayStats[act]++
			}
		}
		if act == "unban" || strings.TrimSpace(ev.UserID) == "" {
			continue
		}
		addOffender(ev.UserID, firstNonEmpty(ev.Username, ev.UserID), 1, ev.CreatedAt)
	}

	if s.compatTableExists(ctx, "risk_logs") {
		if rows, qErr := s.store.mhReader.QueryContext(ctx, `SELECT action, COUNT(*) FROM risk_logs GROUP BY action`); qErr == nil {
			for rows.Next() {
				var act string
				var cnt int
				if rows.Scan(&act, &cnt) == nil {
					switch mapLegacyRiskAction(act) {
					case "ban":
						banCount += cnt
					case "kick":
						kickCount += cnt
					case "warn":
						warnCount += cnt
					}
				}
			}
			_ = rows.Close()
		}
	}

	topOffenders := make([]map[string]any, 0, len(offMap))
	for _, o := range offMap {
		topOffenders = append(topOffenders, map[string]any{
			"user_id":          o.UserID,
			"username":         o.Username,
			"total_violations": o.Count,
			"count":            o.Count,
			"last_at":          o.LastAt,
		})
	}
	sort.Slice(topOffenders, func(i, j int) bool {
		ci, _ := topOffenders[i]["count"].(int)
		cj, _ := topOffenders[j]["count"].(int)
		if ci != cj {
			return ci > cj
		}
		ui, _ := topOffenders[i]["username"].(string)
		uj, _ := topOffenders[j]["username"].(string)
		return ui < uj
	})
	if len(topOffenders) > 5 {
		topOffenders = topOffenders[:5]
	}

	summary := map[string]any{
		"enabled":             st.Enabled,
		"dry_run":             st.DryRun,
		"total_events":        st.TotalEvents,
		"open_events":         st.OpenEvents,
		"blocked_users_count": st.BlockedUsersCount,
		"ban_count":           banCount,
		"kick_count":          kickCount,
		"warn_count":          warnCount,
		"today_stats":         todayStats,
		"top_offenders":       topOffenders,
		"vip_count":           vipCount,
		"global_limit":        globalLimit,
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":              "success",
		"success":             true,
		"enabled":             st.Enabled,
		"dry_run":             st.DryRun,
		"total_events":        st.TotalEvents,
		"open_events":         st.OpenEvents,
		"blocked_users_count": st.BlockedUsersCount,
		"ban_count":           banCount,
		"kick_count":          kickCount,
		"warn_count":          warnCount,
		"today_stats":         todayStats,
		"top_offenders":       topOffenders,
		"vip_count":           vipCount,
		"global_limit":        globalLimit,
		"data":                summary,
	})
}

func (s *Service) handleRiskUserStatus(w http.ResponseWriter, r *http.Request) {
	uid := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}
	meta, _, err := s.store.GetUserMeta(r.Context(), uid)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	isBanned := meta.AdminDisabled || strings.EqualFold(meta.RiskLevel, "blocked")
	username := meta.Username
	if s.emby != nil && s.emby.Configured() {
		if eu, gErr := s.emby.GetUserByID(r.Context(), uid); gErr == nil && eu != nil {
			if eu.Policy.IsDisabled {
				isBanned = true
			}
			if eu.Name != "" {
				username = eu.Name
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"user_id":     uid,
		"username":    username,
		"is_banned":   isBanned,
		"is_disabled": isBanned,
		"risk_level":  firstNonEmpty(meta.RiskLevel, "safe"),
		"data": map[string]any{
			"user_id":    uid,
			"username":   username,
			"is_banned":  isBanned,
			"risk_level": firstNonEmpty(meta.RiskLevel, "safe"),
		},
	})
}

func (s *Service) handleRiskBan(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID   string `json:"user_id"`
		Username string `json:"username"`
		Reason   string `json:"reason"`
		DryRun   *bool  `json:"dry_run,omitempty"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uid := strings.TrimSpace(body.UserID)
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}
	reason := firstNonEmpty(body.Reason, "管理员手动风控封禁")
	rules, _, err := s.store.GetRiskRules(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	effectiveDryRun := s.dryRun || (body.DryRun != nil && *body.DryRun) || (body.DryRun == nil && rules.DryRun)

	if !effectiveDryRun {
		if s.emby != nil && s.emby.Configured() {
			if err := s.emby.SetUserDisabled(r.Context(), uid, true); err != nil {
				writeDomainError(w, fmt.Errorf("emby disable user: %w", err))
				return
			}
		}
		meta, _, _ := s.store.GetUserMeta(r.Context(), uid)
		meta.UserID = uid
		if body.Username != "" {
			meta.Username = strings.TrimSpace(body.Username)
		}
		meta.AdminDisabled = true
		meta.RiskLevel = "blocked"
		_, _ = s.store.UpsertUserMeta(r.Context(), meta)
	}

	evAction := "ban"
	if effectiveDryRun {
		evAction = "would_block"
	}
	_, _ = s.store.InsertRiskEvent(r.Context(), RiskEvent{
		UserID:    uid,
		Username:  firstNonEmpty(body.Username, uid),
		RuleType:  "manual_ban",
		Action:    evAction,
		Reason:    reason,
		DryRun:    effectiveDryRun,
		CreatedAt: formatTimeUTC(s.nowFn().UTC()),
	})
	s.recordAuditFromRequest(r.Context(), r, "risk.ban", "user", uid, "success", map[string]any{
		"username": body.Username,
		"reason":   reason,
		"dry_run":  effectiveDryRun,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"user_id": uid,
		"banned":  !effectiveDryRun,
		"dry_run": effectiveDryRun,
		"message": "账号已封禁",
	})
}

func (s *Service) handleRiskKick(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID    string `json:"user_id"`
		Username  string `json:"username"`
		SessionID string `json:"session_id"`
		DeviceID  string `json:"device_id"`
		Reason    string `json:"reason"`
		DryRun    *bool  `json:"dry_run,omitempty"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uid := strings.TrimSpace(body.UserID)
	if uid == "" && strings.TrimSpace(body.SessionID) == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id or session_id is required")
		return
	}
	effectiveDryRun := s.dryRun || (body.DryRun != nil && *body.DryRun)
	reason := firstNonEmpty(body.Reason, "管理员强制下线设备")

	var devices []string
	if strings.TrimSpace(body.DeviceID) != "" {
		devices = []string{strings.TrimSpace(body.DeviceID)}
	}
	_, _ = s.store.InsertRiskEvent(r.Context(), RiskEvent{
		UserID:        uid,
		Username:      firstNonEmpty(body.Username, uid),
		RuleType:      "manual_kick",
		Action:        "kick",
		Reason:        reason,
		UniqueDevices: len(devices),
		Devices:       devices,
		DryRun:        effectiveDryRun,
		CreatedAt:     formatTimeUTC(s.nowFn().UTC()),
	})
	s.recordAuditFromRequest(r.Context(), r, "risk.kick", "session", firstNonEmpty(body.SessionID, uid), "success", map[string]any{
		"user_id":    uid,
		"session_id": body.SessionID,
		"device_id":  body.DeviceID,
		"dry_run":    effectiveDryRun,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"user_id":    uid,
		"session_id": body.SessionID,
		"device_id":  body.DeviceID,
		"kicked":     !effectiveDryRun,
		"dry_run":    effectiveDryRun,
		"message":    "设备踢线指令已执行",
	})
}

func (s *Service) handleRiskUnban(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID   string `json:"user_id"`
		Username string `json:"username"`
		Reason   string `json:"reason"`
		DryRun   *bool  `json:"dry_run,omitempty"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	uid := strings.TrimSpace(body.UserID)
	if uid == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "user_id is required")
		return
	}
	_, actorName := s.resolveActor(r)
	effectiveDryRun := s.dryRun || (body.DryRun != nil && *body.DryRun)

	if !effectiveDryRun {
		if s.emby != nil && s.emby.Configured() {
			if err := s.emby.SetUserDisabled(r.Context(), uid, false); err != nil {
				writeDomainError(w, fmt.Errorf("emby enable user: %w", err))
				return
			}
		}
		meta, _, _ := s.store.GetUserMeta(r.Context(), uid)
		meta.UserID = uid
		if body.Username != "" {
			meta.Username = strings.TrimSpace(body.Username)
		}
		meta.AdminDisabled = false
		meta.RiskLevel = "safe"
		_, _ = s.store.UpsertUserMeta(r.Context(), meta)
		_ = s.store.ResolveRiskEventsForUser(r.Context(), uid, actorName)
	}

	_, _ = s.store.InsertRiskEvent(r.Context(), RiskEvent{
		UserID:    uid,
		Username:  firstNonEmpty(body.Username, uid),
		RuleType:  "manual_unban",
		Action:    "unban",
		Reason:    firstNonEmpty(body.Reason, "管理员解除风控封禁"),
		DryRun:    effectiveDryRun,
		Resolved:  true,
		CreatedAt: formatTimeUTC(s.nowFn().UTC()),
	})
	s.recordAuditFromRequest(r.Context(), r, "risk.unban", "user", uid, "success", map[string]any{
		"username": body.Username,
		"dry_run":  effectiveDryRun,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"user_id":  uid,
		"unbanned": !effectiveDryRun,
		"dry_run":  effectiveDryRun,
		"message":  "账号已解除封禁",
	})
}

// ---------------- P2:operations (17 endpoints) ----------------

func (s *Service) listTaskTraces(ctx context.Context, limit int) []TaskTraceRecord {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	traces := make([]TaskTraceRecord, 0)
	if s.store == nil || !s.store.hasMediaHubSQL() {
		return traces
	}
	if err := s.ensureCompatSchema(ctx); err != nil {
		return traces
	}

	// 1. Read ops_task_states
	rows, err := s.store.mhReader.QueryContext(ctx,
		`SELECT task_id, status, last_run_at, last_finished_at, last_duration_ms, run_count, fail_count, last_error, last_summary, updated_at
		 FROM ops_task_states ORDER BY updated_at DESC LIMIT ?`, limit,
	)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var t TaskTraceRecord
			t.Source = "ops_task_states"
			if err := rows.Scan(&t.TaskID, &t.Status, &t.LastRunAt, &t.LastFinishedAt, &t.LastDurationMS,
				&t.RunCount, &t.FailCount, &t.LastError, &t.LastSummary, &t.UpdatedAt); err == nil {
				traces = append(traces, t)
			}
		}
	}

	// 2. Supplement from jobs table if present
	if len(traces) < limit {
		rem := limit - len(traces)
		jRows, err := s.store.mhReader.QueryContext(ctx,
			`SELECT id, type, status, attempts, last_error, started_at, finished_at, updated_at
			 FROM jobs ORDER BY id DESC LIMIT ?`, rem,
		)
		if err == nil {
			defer jRows.Close()
			for jRows.Next() {
				var id int64
				var jType, status, lastErr, startedAt, finishedAt, updatedAt string
				var attempts int
				if err := jRows.Scan(&id, &jType, &status, &attempts, &lastErr, &startedAt, &finishedAt, &updatedAt); err == nil {
					failCnt := 0
					if status == "failed" {
						failCnt = 1
					}
					traces = append(traces, TaskTraceRecord{
						TaskID:         fmt.Sprintf("job:%d:%s", id, jType),
						Source:         "jobs",
						Status:         status,
						LastRunAt:      startedAt,
						LastFinishedAt: finishedAt,
						RunCount:       attempts,
						FailCount:      failCnt,
						LastError:      lastErr,
						UpdatedAt:      updatedAt,
					})
				}
			}
		}
	}
	return traces
}

func (s *Service) handleOperationsOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	dbHealth, _ := s.GetDBHealth(ctx)
	locks, _ := s.listLoginLocks(ctx)
	activeLocks := 0
	for _, l := range locks {
		if l.IsLocked {
			activeLocks++
		}
	}
	feEvents, feTotal, _ := s.listFrontendEvents(ctx, "", "", 10, 0)
	notifs, notifTotal, _ := s.listNotificationDeliveries(ctx, "", "", "", 10, 0)
	webhooks, whTotal, _ := s.listWebhookEvents(ctx, "", "", "", 10, 0)
	traces := s.listTaskTraces(ctx, 10)
	riskStatus, _ := s.GetRiskStatus(ctx)

	data := map[string]any{
		"db_healthy":            dbHealth.Healthy,
		"active_login_locks":    activeLocks,
		"login_locks_total":     len(locks),
		"frontend_events_total": feTotal,
		"notifications_total":   notifTotal,
		"webhooks_total":        whTotal,
		"task_traces_count":     len(traces),
		"open_risk_events":      riskStatus.OpenEvents,
		"recent_frontend":       feEvents,
		"recent_notifications":  notifs,
		"recent_webhooks":       webhooks,
		"recent_tasks":          traces,
		"generated_at":          formatTimeUTC(s.nowFn().UTC()),
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    data,
	})
}

func (s *Service) handleOperationsAnomalyDiagnosis(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	anomalies := make([]map[string]any, 0)

	if dbHealth, err := s.GetDBHealth(ctx); err == nil {
		if dbHealth.MediaHub.Configured && !dbHealth.MediaHub.Healthy {
			anomalies = append(anomalies, map[string]any{
				"category": "database",
				"severity": "critical",
				"title":    "mediahub.db 健康检查异常",
				"detail":   dbHealth.MediaHub.Error,
			})
		}
		if dbHealth.Telemetry.Configured && !dbHealth.Telemetry.Healthy {
			anomalies = append(anomalies, map[string]any{
				"category": "database",
				"severity": "warning",
				"title":    "telemetry.db 健康检查异常",
				"detail":   dbHealth.Telemetry.Error,
			})
		}
	}

	if failedNotifs, total, err := s.listNotificationDeliveries(ctx, "", "failed", "", 5, 0); err == nil && total > 0 {
		anomalies = append(anomalies, map[string]any{
			"category": "notifications",
			"severity": "warning",
			"title":    fmt.Sprintf("存在 %d 条失败通知投递", total),
			"detail":   failedNotifs[0].Error,
			"count":    total,
		})
	}

	if failedWH, total, err := s.listWebhookEvents(ctx, "", "failed", "", 5, 0); err == nil && total > 0 {
		anomalies = append(anomalies, map[string]any{
			"category": "webhooks",
			"severity": "warning",
			"title":    fmt.Sprintf("存在 %d 条失败 Webhook 事件", total),
			"detail":   failedWH[0].Message,
			"count":    total,
		})
	}

	if locks, err := s.listLoginLocks(ctx); err == nil {
		active := 0
		for _, l := range locks {
			if l.IsLocked {
				active++
			}
		}
		if active > 0 {
			anomalies = append(anomalies, map[string]any{
				"category": "security",
				"severity": "info",
				"title":    fmt.Sprintf("当前有 %d 个活跃登录锁定", active),
				"count":    active,
			})
		}
	}

	if riskSt, err := s.GetRiskStatus(ctx); err == nil && riskSt.OpenEvents > 0 {
		anomalies = append(anomalies, map[string]any{
			"category": "risk",
			"severity": "warning",
			"title":    fmt.Sprintf("存在 %d 条未处理并发风控告警", riskSt.OpenEvents),
			"count":    riskSt.OpenEvents,
		})
	}

	healthy := len(anomalies) == 0
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"healthy":   healthy,
		"anomalies": anomalies,
		"items":     anomalies,
		"total":     len(anomalies),
		"data": map[string]any{
			"healthy":      healthy,
			"anomalies":    anomalies,
			"total":        len(anomalies),
			"diagnosed_at": formatTimeUTC(s.nowFn().UTC()),
		},
	})
}

func (s *Service) handleOperationsDiagnostics(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	dbHealth, _ := s.GetDBHealth(ctx)
	backups, _ := s.ListBackups(ctx)

	data := map[string]any{
		"runtime": map[string]any{
			"go_version":    runtime.Version(),
			"goos":          runtime.GOOS,
			"goarch":        runtime.GOARCH,
			"num_cpu":       runtime.NumCPU(),
			"num_goroutine": runtime.NumGoroutine(),
			"alloc_bytes":   mem.Alloc,
			"sys_bytes":     mem.Sys,
			"heap_inuse":    mem.HeapInuse,
			"num_gc":        mem.NumGC,
		},
		"database":        dbHealth,
		"emby_configured": s.emby != nil && s.emby.Configured(),
		"backup_dir":      s.backupDir,
		"backups_count":   len(backups),
		"dry_run":         s.dryRun,
		"checked_at":      formatTimeUTC(s.nowFn().UTC()),
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    data,
	})
}

func (s *Service) handleOperationsListFrontendEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := parseIntQuery(r, "limit", defaultPageLimit)
	offset := parseIntQuery(r, "offset", 0)
	items, total, err := s.listFrontendEvents(r.Context(), q.Get("event_type"), firstNonEmpty(q.Get("q"), q.Get("search")), limit, offset)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    items,
		"items":   items,
		"total":   total,
		"limit":   limit,
		"offset":  offset,
	})
}

func (s *Service) handleOperationsCreateFrontendEvent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EventType   string         `json:"event_type"`
		Type        string         `json:"type"`
		Message     string         `json:"message"`
		Error       string         `json:"error"`
		Source      string         `json:"source"`
		PageURL     string         `json:"page_url"`
		URL         string         `json:"url"`
		Stack       string         `json:"stack"`
		Fingerprint string         `json:"fingerprint"`
		Context     map[string]any `json:"context"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ctxJSON := "{}"
	if len(body.Context) > 0 {
		if b, err := json.Marshal(SanitizeMap(body.Context)); err == nil {
			ctxJSON = string(b)
		}
	}
	actorID, actorName := s.resolveActor(r)
	saved, err := s.recordFrontendEvent(r.Context(), FrontendEvent{
		Fingerprint: strings.TrimSpace(body.Fingerprint),
		EventType:   firstNonEmpty(body.EventType, body.Type, "frontend_error"),
		Message:     firstNonEmpty(body.Message, body.Error, "unknown frontend event"),
		Source:      strings.TrimSpace(body.Source),
		PageURL:     firstNonEmpty(body.PageURL, body.URL),
		Stack:       body.Stack,
		Context:     ctxJSON,
		SourceIP:    extractClientIP(r),
		UserAgent:   extractUserAgent(r),
		UserID:      actorID,
		Username:    actorName,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    saved,
		"event":   saved,
	})
}

func (s *Service) handleOperationsLoginLocks(w http.ResponseWriter, r *http.Request) {
	items, err := s.listLoginLocks(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    items,
		"items":   items,
		"total":   len(items),
	})
}

func (s *Service) handleOperationsUnlockLoginLock(w http.ResponseWriter, r *http.Request) {
	var body struct {
		LockKey  string `json:"lock_key"`
		Username string `json:"username"`
		Key      string `json:"key"`
		ID       int64  `json:"id"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	key := firstNonEmpty(body.LockKey, body.Username, body.Key)
	affected, err := s.unlockLoginLock(r.Context(), key, body.ID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "operations.login_lock.unlock", "login_lock", firstNonEmpty(key, strconv.FormatInt(body.ID, 10)), "success", map[string]any{
		"affected": affected,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"unlocked": true,
		"affected": affected,
		"lock_key": key,
		"message":  "登录锁定已解除",
	})
}

func (s *Service) handleOperationsUnlockLoginIP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		IP      string `json:"ip"`
		LockKey string `json:"lock_key"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ip := firstNonEmpty(body.IP, body.LockKey)
	affected, err := s.unlockLoginIP(r.Context(), ip)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "operations.login_lock.unlock_ip", "login_lock_ip", ip, "success", map[string]any{
		"affected": affected,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"unlocked": true,
		"affected": affected,
		"ip":       ip,
		"message":  "IP 登录锁定已解除",
	})
}

func (s *Service) handleOperationsListNotifications(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := parseIntQuery(r, "limit", defaultPageLimit)
	offset := parseIntQuery(r, "offset", 0)
	items, total, err := s.listNotificationDeliveries(r.Context(), q.Get("channel"), q.Get("status"), firstNonEmpty(q.Get("q"), q.Get("search")), limit, offset)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    items,
		"items":   items,
		"total":   total,
		"limit":   limit,
		"offset":  offset,
	})
}

func (s *Service) handleOperationsGetNotification(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "valid numeric notification id is required")
		return
	}
	rec, err := s.getNotificationDelivery(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    rec,
		"item":    rec,
	})
}

func (s *Service) handleOperationsRetryNotification(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "valid numeric notification id is required")
		return
	}
	rec, err := s.retryNotificationDelivery(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "operations.notification.retry", "notification_delivery", strconv.FormatInt(id, 10), "success", map[string]any{
		"dry_run":     s.dryRun,
		"retry_count": rec.RetryCount,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"id":      id,
		"retried": !s.dryRun,
		"dry_run": s.dryRun,
		"data":    rec,
		"message": "通知投递重试已记录",
	})
}

func (s *Service) handleOperationsProxyDiagnostics(w http.ResponseWriter, r *http.Request) {
	var settings map[string]any
	_, _ = s.getKVJSON(r.Context(), kvKeyLegacySettings, &settings)
	rawProxy := ""
	if settings != nil {
		if p, ok := settings["proxy_url"].(string); ok {
			rawProxy = strings.TrimSpace(p)
		}
	}

	configured := rawProxy != ""
	valid := true
	scheme := ""
	host := ""
	hasAuth := false
	errMsg := ""
	if configured {
		u, err := url.Parse(rawProxy)
		if err != nil || u.Host == "" {
			valid = false
			errMsg = "代理 URL 格式无效"
		} else {
			scheme = strings.ToLower(u.Scheme)
			host = u.Host
			hasAuth = u.User != nil
			switch scheme {
			case "http", "https", "socks5", "socks5h":
			default:
				valid = false
				errMsg = "不支持的代理协议: " + scheme
			}
		}
	}

	data := map[string]any{
		"configured":       configured,
		"valid":            valid,
		"proxy_url_masked": sanitizeURLCredentials(rawProxy),
		"scheme":           scheme,
		"host":             host,
		"has_auth":         hasAuth,
		"error":            errMsg,
		"checked_at":       formatTimeUTC(s.nowFn().UTC()),
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    data,
	})
}

func (s *Service) handleOperationsTaskTraces(w http.ResponseWriter, r *http.Request) {
	limit := parseIntQuery(r, "limit", 50)
	items := s.listTaskTraces(r.Context(), limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    items,
		"items":   items,
		"total":   len(items),
	})
}

func (s *Service) handleOperationsListWebhooks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := parseIntQuery(r, "limit", defaultPageLimit)
	offset := parseIntQuery(r, "offset", 0)
	items, total, err := s.listWebhookEvents(r.Context(), q.Get("event_name"), q.Get("status"), firstNonEmpty(q.Get("q"), q.Get("search")), limit, offset)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    items,
		"items":   items,
		"total":   total,
		"limit":   limit,
		"offset":  offset,
	})
}

func (s *Service) handleOperationsGetWebhook(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "valid numeric webhook event id is required")
		return
	}
	rec, dispatches, err := s.getWebhookEvent(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"data":       rec,
		"item":       rec,
		"dispatches": dispatches,
	})
}

func (s *Service) handleOperationsWebhookHandlerRetry(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "valid numeric webhook event id is required")
		return
	}
	var body struct {
		HandlerKey string `json:"handler_key"`
		Handler    string `json:"handler"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	handlerKey := firstNonEmpty(body.HandlerKey, body.Handler, "default")
	rec, err := s.replayWebhookEvent(r.Context(), id, handlerKey)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "operations.webhook.handler_retry", "webhook_event", strconv.FormatInt(id, 10), "success", map[string]any{
		"handler_key": handlerKey,
		"dry_run":     s.dryRun,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"id":          id,
		"handler_key": handlerKey,
		"retried":     !s.dryRun,
		"dry_run":     s.dryRun,
		"data":        rec,
		"message":     "Webhook 处理器重试已触发",
	})
}

func (s *Service) handleOperationsWebhookReplay(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "valid numeric webhook event id is required")
		return
	}
	rec, err := s.replayWebhookEvent(r.Context(), id, "")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "operations.webhook.replay", "webhook_event", strconv.FormatInt(id, 10), "success", map[string]any{
		"replay_count": rec.ReplayCount,
		"dry_run":      s.dryRun,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"success":      true,
		"id":           id,
		"replayed":     !s.dryRun,
		"replay_count": rec.ReplayCount,
		"dry_run":      s.dryRun,
		"data":         rec,
		"message":      "Webhook 事件重放已触发",
	})
}
