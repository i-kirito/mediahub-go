package sysops

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
)

// GetRiskStatus returns risk engine state, active rules, and event counters.
func (s *Service) GetRiskStatus(ctx context.Context) (RiskStatusResponse, error) {
	rules, lastChecked, err := s.store.GetRiskRules(ctx)
	if err != nil {
		return RiskStatusResponse{}, err
	}
	openEv, totalEv, blockedUsers, err := s.store.RiskStats(ctx)
	if err != nil {
		return RiskStatusResponse{}, err
	}
	effectiveDryRun := s.dryRun || rules.DryRun
	return RiskStatusResponse{
		Status:            "success",
		Enabled:           rules.Enabled,
		DryRun:            effectiveDryRun,
		Rules:             rules,
		OpenEvents:        openEv,
		TotalEvents:       totalEv,
		BlockedUsersCount: blockedUsers,
		LastCheckedAt:     lastChecked,
	}, nil
}

// GetRiskRules returns the persisted concurrent playback risk rules.
func (s *Service) GetRiskRules(ctx context.Context) (RiskRules, error) {
	rules, _, err := s.store.GetRiskRules(ctx)
	if err != nil {
		return RiskRules{}, err
	}
	if s.dryRun {
		rules.DryRun = true
	}
	return rules, nil
}

// UpdateRiskRules validates and persists partial or full risk rule updates.
func (s *Service) UpdateRiskRules(ctx context.Context, upd RiskRulesUpdate) (RiskRules, error) {
	rules, _, err := s.store.GetRiskRules(ctx)
	if err != nil {
		return RiskRules{}, err
	}
	if upd.Enabled != nil {
		rules.Enabled = *upd.Enabled
	}
	if upd.DryRun != nil {
		rules.DryRun = *upd.DryRun
	}
	if upd.MaxConcurrentStreams != nil {
		if *upd.MaxConcurrentStreams < 0 {
			return RiskRules{}, fmt.Errorf("%w: max_concurrent_streams must be >= 0", ErrInvalidArgument)
		}
		rules.MaxConcurrentStreams = *upd.MaxConcurrentStreams
	}
	if upd.MaxConcurrentDevices != nil {
		if *upd.MaxConcurrentDevices < 0 {
			return RiskRules{}, fmt.Errorf("%w: max_concurrent_devices must be >= 0", ErrInvalidArgument)
		}
		rules.MaxConcurrentDevices = *upd.MaxConcurrentDevices
	}
	if upd.MaxConcurrentIPs != nil {
		if *upd.MaxConcurrentIPs < 0 {
			return RiskRules{}, fmt.Errorf("%w: max_concurrent_ips must be >= 0", ErrInvalidArgument)
		}
		rules.MaxConcurrentIPs = *upd.MaxConcurrentIPs
	}
	if upd.ExemptAdmins != nil {
		rules.ExemptAdmins = *upd.ExemptAdmins
	}
	if upd.AutoDisableUser != nil {
		rules.AutoDisableUser = *upd.AutoDisableUser
	}
	if upd.PlayingOnly != nil {
		rules.PlayingOnly = *upd.PlayingOnly
	}
	if upd.CooldownMinutes != nil {
		if *upd.CooldownMinutes < 0 {
			return RiskRules{}, fmt.Errorf("%w: cooldown_minutes must be >= 0", ErrInvalidArgument)
		}
		rules.CooldownMinutes = *upd.CooldownMinutes
	}
	if upd.WhitelistUserIDs != nil {
		cleaned := make([]string, 0, len(upd.WhitelistUserIDs))
		seen := make(map[string]struct{}, len(upd.WhitelistUserIDs))
		for _, id := range upd.WhitelistUserIDs {
			t := strings.TrimSpace(id)
			if t == "" {
				continue
			}
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				cleaned = append(cleaned, t)
			}
		}
		rules.WhitelistUserIDs = cleaned
	}
	saved, err := s.store.SaveRiskRules(ctx, rules)
	if err != nil {
		return RiskRules{}, err
	}
	if s.dryRun {
		saved.DryRun = true
	}
	return saved, nil
}

// ListRiskEvents lists persisted concurrent playback risk events.
func (s *Service) ListRiskEvents(ctx context.Context, filter RiskEventFilter) ([]RiskEvent, int, error) {
	return s.store.ListRiskEvents(ctx, filter)
}

// CheckPlaybackRisk scans active Emby sessions, detects multi-device / multi-IP / stream
// concurrency threshold violations, persists risk events, and disables offending Emby users
// ONLY when not in DryRun mode.
func (s *Service) CheckPlaybackRisk(ctx context.Context, req RiskCheckRequest) (RiskCheckResponse, error) {
	if s.emby == nil || !s.emby.Configured() {
		return RiskCheckResponse{}, fmt.Errorf("%w: emby provider is not configured", ErrDependencyNotConfigured)
	}

	rules, _, err := s.store.GetRiskRules(ctx)
	if err != nil {
		return RiskCheckResponse{}, err
	}
	effectiveDryRun := s.dryRun || rules.DryRun || (req.DryRun != nil && *req.DryRun)

	sessions, err := s.emby.GetActiveSessions(ctx)
	if err != nil {
		return RiskCheckResponse{}, fmt.Errorf("fetch emby sessions: %w", err)
	}

	adminSet := make(map[string]bool)
	if rules.ExemptAdmins {
		if users, uErr := s.emby.ListUsers(ctx); uErr == nil {
			for _, u := range users {
				if u.Policy.IsAdministrator {
					adminSet[u.ID] = true
				}
			}
		}
	}
	userMetaMap, _ := s.store.ListUsersMeta(ctx)

	whitelist := make(map[string]bool, len(rules.WhitelistUserIDs))
	for _, uid := range rules.WhitelistUserIDs {
		whitelist[uid] = true
	}

	type userSessionAgg struct {
		userID   string
		username string
		streams  int
		devices  map[string]struct{}
		ips      map[string]struct{}
	}
	aggByUser := make(map[string]*userSessionAgg)
	scanned := 0

	for _, sess := range sessions {
		if rules.PlayingOnly && !sess.IsPlaying && strings.TrimSpace(sess.ItemID) == "" {
			continue
		}
		uid := strings.TrimSpace(sess.UserID)
		if uid == "" {
			continue
		}
		scanned++
		agg, ok := aggByUser[uid]
		if !ok {
			agg = &userSessionAgg{
				userID:   uid,
				username: strings.TrimSpace(sess.UserName),
				devices:  make(map[string]struct{}),
				ips:      make(map[string]struct{}),
			}
			aggByUser[uid] = agg
		}
		if agg.username == "" && strings.TrimSpace(sess.UserName) != "" {
			agg.username = strings.TrimSpace(sess.UserName)
		}
		agg.streams++

		devKey := firstNonEmpty(sess.DeviceID, sess.DeviceName, sess.SessionID)
		if devKey != "" {
			agg.devices[devKey] = struct{}{}
		}
		if ip := normalizeSessionIP(sess.RemoteEndPoint); ip != "" {
			agg.ips[ip] = struct{}{}
		}
	}

	nowStr := formatTimeUTC(s.nowFn().UTC())
	events := make([]RiskEvent, 0)
	disabledCount := 0

	// Evaluate deterministically sorted by userID.
	userIDs := make([]string, 0, len(aggByUser))
	for uid := range aggByUser {
		userIDs = append(userIDs, uid)
	}
	sort.Strings(userIDs)

	for _, uid := range userIDs {
		agg := aggByUser[uid]
		if whitelist[uid] {
			continue
		}
		if rules.ExemptAdmins && adminSet[uid] {
			continue
		}

		maxStreams := rules.MaxConcurrentStreams
		if meta, ok := userMetaMap[uid]; ok && meta.MaxConcurrent > 0 {
			maxStreams = meta.MaxConcurrent
		}

		var reasons []string
		var ruleTypes []string
		if maxStreams > 0 && agg.streams > maxStreams {
			ruleTypes = append(ruleTypes, "streams")
			reasons = append(reasons, fmt.Sprintf("streams=%d > limit=%d", agg.streams, maxStreams))
		}
		if rules.MaxConcurrentDevices > 0 && len(agg.devices) > rules.MaxConcurrentDevices {
			ruleTypes = append(ruleTypes, "devices")
			reasons = append(reasons, fmt.Sprintf("devices=%d > limit=%d", len(agg.devices), rules.MaxConcurrentDevices))
		}
		if rules.MaxConcurrentIPs > 0 && len(agg.ips) > rules.MaxConcurrentIPs {
			ruleTypes = append(ruleTypes, "ips")
			reasons = append(reasons, fmt.Sprintf("ips=%d > limit=%d", len(agg.ips), rules.MaxConcurrentIPs))
		}
		if len(reasons) == 0 {
			continue
		}

		ips := sortedKeys(agg.ips)
		devices := sortedKeys(agg.devices)
		action := "alert"
		if rules.AutoDisableUser {
			if effectiveDryRun {
				action = "would_block"
			} else {
				if err := s.emby.SetUserDisabled(ctx, uid, true); err != nil {
					action = "disable_failed"
					reasons = append(reasons, "emby_disable_error="+err.Error())
				} else {
					action = "blocked"
					disabledCount++
					meta, ok := userMetaMap[uid]
					if !ok {
						meta = ManagedUser{UserID: uid}
					}
					meta.RiskLevel = "blocked"
					meta.AdminDisabled = true
					_, _ = s.store.UpsertUserMeta(ctx, meta)
				}
			}
		}

		ev := RiskEvent{
			UserID:            uid,
			Username:          agg.username,
			RuleType:          strings.Join(ruleTypes, "+"),
			Action:            action,
			Reason:            strings.Join(reasons, "; "),
			ConcurrentStreams: agg.streams,
			UniqueDevices:     len(devices),
			UniqueIPs:         len(ips),
			IPs:               ips,
			Devices:           devices,
			DryRun:            effectiveDryRun,
			CreatedAt:         nowStr,
		}
		saved, err := s.store.InsertRiskEvent(ctx, ev)
		if err != nil {
			return RiskCheckResponse{}, err
		}
		events = append(events, saved)
	}

	_ = s.store.SetLastRiskCheck(ctx, nowStr)

	return RiskCheckResponse{
		Status:          "success",
		DryRun:          effectiveDryRun,
		SessionsScanned: scanned,
		UsersEvaluated:  len(aggByUser),
		ViolationsFound: len(events),
		UsersDisabled:   disabledCount,
		Events:          events,
		CheckedAtUTC:    nowStr,
	}, nil
}

// UnblockRiskUser re-enables a risk-blocked user and resolves open risk events.
// Respects DryRun protection.
func (s *Service) UnblockRiskUser(ctx context.Context, userID, actor string, req RiskUnblockRequest) (map[string]any, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", ErrInvalidArgument)
	}
	rules, _, err := s.store.GetRiskRules(ctx)
	if err != nil {
		return nil, err
	}
	effectiveDryRun := s.dryRun || rules.DryRun || (req.DryRun != nil && *req.DryRun)
	if effectiveDryRun {
		return map[string]any{
			"status":   "dry_run",
			"dry_run":  true,
			"user_id":  uid,
			"unblocked": false,
			"message":  "dry-run active: Emby user was not modified",
		}, nil
	}

	if s.emby != nil && s.emby.Configured() {
		if err := s.emby.SetUserDisabled(ctx, uid, false); err != nil {
			return nil, fmt.Errorf("emby enable user %s: %w", uid, err)
		}
	}
	if err := s.store.ResolveRiskEventsForUser(ctx, uid, actor); err != nil {
		return nil, err
	}
	return map[string]any{
		"status":    "success",
		"dry_run":   false,
		"user_id":   uid,
		"unblocked": true,
	}, nil
}

func normalizeSessionIP(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(trimmed); err == nil && host != "" {
		return host
	}
	return trimmed
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *Service) handleRiskStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.GetRiskStatus(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleGetRiskRules(w http.ResponseWriter, r *http.Request) {
	rules, err := s.GetRiskRules(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"rules":  rules,
	})
}

func (s *Service) handleUpdateRiskRules(w http.ResponseWriter, r *http.Request) {
	var req RiskRulesUpdate
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	saved, err := s.UpdateRiskRules(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "risk.rules.update", "risk_rules", "default", "success", map[string]any{
		"max_concurrent_streams": saved.MaxConcurrentStreams,
		"max_concurrent_devices": saved.MaxConcurrentDevices,
		"max_concurrent_ips":     saved.MaxConcurrentIPs,
		"dry_run":                saved.DryRun,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"rules":  saved,
	})
}

func (s *Service) handleListRiskEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var resolved *bool
	if raw := strings.TrimSpace(q.Get("resolved")); raw != "" {
		b := parseBoolQuery(raw)
		resolved = &b
	}
	f := RiskEventFilter{
		UserID:   strings.TrimSpace(q.Get("user_id")),
		Action:   strings.TrimSpace(q.Get("action")),
		Resolved: resolved,
		Limit:    parseIntQuery(r, "limit", defaultPageLimit),
		Offset:   parseIntQuery(r, "offset", 0),
	}
	items, total, err := s.ListRiskEvents(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  total,
		"limit":  f.Limit,
		"offset": f.Offset,
	})
}

func (s *Service) handleCheckRisk(w http.ResponseWriter, r *http.Request) {
	var req RiskCheckRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.CheckPlaybackRisk(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "risk.check", "risk", "sessions", "success", map[string]any{
		"dry_run":          res.DryRun,
		"violations_found": res.ViolationsFound,
		"users_disabled":   res.UsersDisabled,
	})
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleUnblockRiskUser(w http.ResponseWriter, r *http.Request) {
	userID := chi.URLParam(r, "user_id")
	var req RiskUnblockRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	_, actorName := s.resolveActor(r)
	res, err := s.UnblockRiskUser(r.Context(), userID, actorName, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "risk.user.unblock", "user", userID, "success", map[string]any{
		"dry_run": res["dry_run"],
		"reason":  req.Reason,
	})
	writeJSON(w, http.StatusOK, res)
}
