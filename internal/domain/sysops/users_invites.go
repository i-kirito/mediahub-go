package sysops

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const inviteAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

var inviteEncoding = base32.NewEncoding(inviteAlphabet).WithPadding(base32.NoPadding)

// ListUsers returns Emby users merged with mediahub users_meta governance records.
func (s *Service) ListUsers(ctx context.Context, f UserListFilter) (map[string]any, error) {
	limit, offset := normalizeLimitOffset(f.Limit, f.Offset)
	metaMap, err := s.store.ListUsersMeta(ctx)
	if err != nil {
		return nil, err
	}

	var warnings []string
	var embyUsers []EmbyUser
	// embyAuthoritative marks a successful listing from the active media server
	// (FBZ). In that case users_meta rows for IDs the server no longer knows are
	// leftovers from the previous Emby instance and must not be listed.
	var embyAuthoritative bool
	if s.emby != nil && s.emby.Configured() {
		embyUsers, err = s.emby.ListUsers(ctx)
		if err != nil {
			warnings = append(warnings, "emby_list_users: "+err.Error())
		} else {
			embyAuthoritative = true
		}
	} else {
		warnings = append(warnings, "emby provider not configured")
	}

	now := s.nowFn().UTC()
	merged := make(map[string]ManagedUser, len(metaMap)+len(embyUsers))

	for _, eu := range embyUsers {
		u := mergeUserRecord(&eu, nil, now)
		if m, ok := metaMap[eu.ID]; ok {
			u = mergeUserRecord(&eu, &m, now)
		}
		merged[eu.ID] = u
	}
	for uid, m := range metaMap {
		if _, exists := merged[uid]; !exists {
			if embyAuthoritative {
				// The 用户管理 page reads the active server; orphaned governance
				// records for retired users stay in the table but are not listed.
				continue
			}
			merged[uid] = mergeUserRecord(nil, &m, now)
		}
	}

	qLower := strings.ToLower(strings.TrimSpace(f.Query))
	statusFilter := strings.ToLower(strings.TrimSpace(f.Status))
	items := make([]ManagedUser, 0, len(merged))
	for _, u := range merged {
		if qLower != "" {
			haystack := strings.ToLower(u.UserID + " " + u.Username + " " + u.Note + " " + u.Remark + " " + u.Tags)
			if !strings.Contains(haystack, qLower) {
				continue
			}
		}
		switch statusFilter {
		case "", "all":
		case "disabled":
			if !u.IsDisabled && !u.AdminDisabled {
				continue
			}
		case "expired":
			if !u.IsExpired {
				continue
			}
		case "vip":
			if !u.IsVIP {
				continue
			}
		case "active":
			if u.IsDisabled || u.AdminDisabled || u.IsExpired {
				continue
			}
		}
		items = append(items, u)
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Username != items[j].Username {
			return items[i].Username < items[j].Username
		}
		return items[i].UserID < items[j].UserID
	})

	total := len(items)
	var page []ManagedUser
	if f.All {
		page = items
	} else if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = items[offset:end]
	} else {
		page = []ManagedUser{}
	}

	resp := map[string]any{
		"status": "success",
		"items":  page,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	}
	if f.All {
		resp["limit"] = total
		resp["offset"] = 0
	}
	if len(warnings) > 0 {
		resp["warnings"] = warnings
	}
	return resp, nil
}

// GetUser fetches a single merged ManagedUser by ID.
func (s *Service) GetUser(ctx context.Context, userID string) (ManagedUser, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return ManagedUser{}, fmt.Errorf("%w: user_id is required", ErrInvalidArgument)
	}
	var eu *EmbyUser
	if s.emby != nil && s.emby.Configured() {
		u, err := s.emby.GetUserByID(ctx, uid)
		if err == nil && u != nil {
			eu = u
		}
	}
	meta, hasMeta, err := s.store.GetUserMeta(ctx, uid)
	if err != nil {
		return ManagedUser{}, err
	}
	if eu == nil && !hasMeta {
		return ManagedUser{}, fmt.Errorf("%w: user %q not found", ErrNotFound, uid)
	}
	var mp *ManagedUser
	if hasMeta {
		mp = &meta
	}
	return mergeUserRecord(eu, mp, s.nowFn().UTC()), nil
}

// UpdateUserExpiry sets or extends a user's expire_date in users_meta (DryRun-protected).
func (s *Service) UpdateUserExpiry(ctx context.Context, userID string, req UserExpiryUpdateRequest) (map[string]any, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", ErrInvalidArgument)
	}
	meta, _, err := s.store.GetUserMeta(ctx, uid)
	if err != nil {
		return nil, err
	}
	meta.UserID = uid

	now := s.nowFn().UTC()
	newExpiry, err := computeNewExpiry(meta.ExpireDate, req.ExpireDate, req.Days, now)
	if err != nil {
		return nil, err
	}

	effectiveDryRun := s.dryRun || (req.DryRun != nil && *req.DryRun)
	if effectiveDryRun {
		return map[string]any{
			"status":          "dry_run",
			"dry_run":         true,
			"executed":        false,
			"user_id":         uid,
			"previous_expiry": meta.ExpireDate,
			"new_expiry":      newExpiry,
		}, nil
	}

	prev := meta.ExpireDate
	meta.ExpireDate = newExpiry
	if strings.TrimSpace(req.Note) != "" {
		meta.Note = strings.TrimSpace(req.Note)
	}
	saved, err := s.store.UpsertUserMeta(ctx, meta)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status":          "success",
		"dry_run":         false,
		"executed":        true,
		"user_id":         uid,
		"previous_expiry": prev,
		"user":            saved,
	}, nil
}

// UpdateUserPolicy updates a user's Emby policy and/or users_meta governance flags (DryRun-protected).
func (s *Service) UpdateUserPolicy(ctx context.Context, userID string, req UserPolicyUpdateRequest) (map[string]any, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return nil, fmt.Errorf("%w: user_id is required", ErrInvalidArgument)
	}
	meta, _, err := s.store.GetUserMeta(ctx, uid)
	if err != nil {
		return nil, err
	}
	meta.UserID = uid

	var currentEmbyPolicy EmbyUserPolicy
	hasEmbyChanges := req.IsDisabled != nil || req.IsHidden != nil || req.EnableDownloading != nil ||
		req.EnableAllFolders != nil || req.EnabledFolders != nil || req.SimultaneousLimit != nil

	if s.emby != nil && s.emby.Configured() {
		if eu, gErr := s.emby.GetUserByID(ctx, uid); gErr == nil && eu != nil {
			currentEmbyPolicy = eu.Policy
		}
	}

	nextPolicy := currentEmbyPolicy
	if req.IsDisabled != nil {
		nextPolicy.IsDisabled = *req.IsDisabled
		meta.AdminDisabled = *req.IsDisabled
	}
	if req.IsHidden != nil {
		nextPolicy.IsHidden = *req.IsHidden
	}
	if req.EnableDownloading != nil {
		nextPolicy.EnableContentDownloading = *req.EnableDownloading
	}
	if req.EnableAllFolders != nil {
		nextPolicy.EnableAllFolders = *req.EnableAllFolders
	}
	if req.EnabledFolders != nil {
		nextPolicy.EnabledFolders = append([]string{}, req.EnabledFolders...)
	}
	if req.SimultaneousLimit != nil {
		if *req.SimultaneousLimit < 0 {
			return nil, fmt.Errorf("%w: simultaneous_stream_limit must be >= 0", ErrInvalidArgument)
		}
		nextPolicy.SimultaneousStreamLimit = *req.SimultaneousLimit
	}
	if req.MaxConcurrent != nil {
		if *req.MaxConcurrent < 0 {
			return nil, fmt.Errorf("%w: max_concurrent must be >= 0", ErrInvalidArgument)
		}
		meta.MaxConcurrent = *req.MaxConcurrent
	}
	if req.IsVIP != nil {
		meta.IsVIP = *req.IsVIP
	}
	if req.RiskLevel != nil {
		meta.RiskLevel = strings.TrimSpace(*req.RiskLevel)
	}
	if req.BlockRoutes != nil {
		meta.BlockRoutes = strings.TrimSpace(*req.BlockRoutes)
	}
	if req.AllowRoutes != nil {
		meta.AllowRoutes = strings.TrimSpace(*req.AllowRoutes)
	}
	if req.Remark != nil {
		meta.Remark = strings.TrimSpace(*req.Remark)
	}
	if req.Tags != nil {
		meta.Tags = strings.TrimSpace(*req.Tags)
	}
	if req.HiddenLibraries != nil {
		meta.HiddenLibraries = strings.TrimSpace(*req.HiddenLibraries)
	}

	effectiveDryRun := s.dryRun || (req.DryRun != nil && *req.DryRun)
	if effectiveDryRun {
		return map[string]any{
			"status":         "dry_run",
			"dry_run":        true,
			"executed":       false,
			"user_id":        uid,
			"emby_policy":    nextPolicy,
			"meta":           meta,
			"emby_will_sync": hasEmbyChanges && s.emby != nil && s.emby.Configured(),
		}, nil
	}

	if hasEmbyChanges && s.emby != nil && s.emby.Configured() {
		if err := s.emby.UpdateUserPolicy(ctx, uid, nextPolicy); err != nil {
			return nil, fmt.Errorf("update emby policy: %w", err)
		}
	}
	saved, err := s.store.UpsertUserMeta(ctx, meta)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"status":      "success",
		"dry_run":     false,
		"executed":    true,
		"user_id":     uid,
		"emby_policy": nextPolicy,
		"meta":        saved,
	}, nil
}

// ---------------- Invitations ----------------

// ListInvites returns paginated invitation codes.
func (s *Service) ListInvites(ctx context.Context, f InviteFilter) ([]Invite, int, error) {
	return s.store.ListInvites(ctx, f)
}

// CreateInvite generates one or more cryptographically random invitation codes with expiry and usage limits.
func (s *Service) CreateInvite(ctx context.Context, req CreateInviteRequest) ([]Invite, error) {
	count := req.Count
	if count <= 0 {
		count = 1
	}
	if count > 50 {
		return nil, fmt.Errorf("%w: count must be between 1 and 50", ErrInvalidArgument)
	}
	days := req.Days
	if days < 0 {
		return nil, fmt.Errorf("%w: days must be >= 0", ErrInvalidArgument)
	}
	if days == 0 {
		days = 30
	}
	maxUses := req.MaxUses
	if maxUses <= 0 {
		maxUses = 1
	}
	now := s.nowFn().UTC()
	createdAt := formatTimeUTC(now)

	var expiresAt string
	if strings.TrimSpace(req.ExpiresAt) != "" {
		t, ok := parseTimeFlexible(req.ExpiresAt)
		if !ok {
			return nil, fmt.Errorf("%w: invalid expires_at timestamp", ErrInvalidArgument)
		}
		expiresAt = formatTimeUTC(t)
	} else if req.ExpiresInHours > 0 {
		expiresAt = formatTimeUTC(now.Add(time.Duration(req.ExpiresInHours) * time.Hour))
	}

	invType := strings.TrimSpace(req.Type)
	if invType == "" {
		invType = "register"
	}
	routeMode := strings.TrimSpace(req.RouteMode)
	if routeMode == "" {
		routeMode = "block"
	}

	created := make([]Invite, 0, count)
	for i := 0; i < count; i++ {
		code, err := generateCryptoInviteCode()
		if err != nil {
			return nil, fmt.Errorf("generate invite code: %w", err)
		}
		inv := Invite{
			Code:           code,
			Days:           days,
			UsedCount:      0,
			MaxUses:        maxUses,
			CreatedAt:      createdAt,
			ExpiresAt:      expiresAt,
			Status:         0,
			TemplateUserID: strings.TrimSpace(req.TemplateUserID),
			Type:           invType,
			Routes:         strings.TrimSpace(req.Routes),
			RouteMode:      routeMode,
			Note:           strings.TrimSpace(req.Note),
		}
		if req.DryRun == nil || !*req.DryRun {
			if err := s.store.InsertInvite(ctx, inv); err != nil {
				return nil, err
			}
		}
		created = append(created, inv)
	}
	return created, nil
}

// DeleteInvite revokes/deletes an invitation code.
func (s *Service) DeleteInvite(ctx context.Context, code string) error {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return fmt.Errorf("%w: invite code is required", ErrInvalidArgument)
	}
	deleted, err := s.store.DeleteInvite(ctx, trimmed)
	if err != nil {
		return err
	}
	if !deleted {
		return fmt.Errorf("%w: invite %q not found", ErrNotFound, trimmed)
	}
	return nil
}

// RedeemInvite validates expiry and max_uses and increments usage atomically.
func (s *Service) RedeemInvite(ctx context.Context, code, usedBy string) (Invite, error) {
	trimmed := strings.TrimSpace(code)
	if trimmed == "" {
		return Invite{}, fmt.Errorf("%w: invite code is required", ErrInvalidArgument)
	}
	return s.store.ConsumeInvite(ctx, trimmed, strings.TrimSpace(usedBy))
}

func generateCryptoInviteCode() (string, error) {
	var raw [15]byte // 120 bits -> 24 base32 chars
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	enc := inviteEncoding.EncodeToString(raw[:])
	return fmt.Sprintf("MH-%s-%s-%s", enc[:8], enc[8:16], enc[16:24]), nil
}

// ---------------- Batch Operations ----------------

// BatchRenewUsers extends expiry for multiple users with a strict dual gate:
// 1) dry_run defaults to true when omitted (or forced by Service.DryRun).
// 2) Live execution requires dry_run=false AND confirm=true.
func (s *Service) BatchRenewUsers(ctx context.Context, req BatchRenewRequest) (BatchOperationResponse, error) {
	userIDs := dedupeTrimmedIDs(req.UserIDs)
	if len(userIDs) == 0 {
		return BatchOperationResponse{}, fmt.Errorf("%w: user_ids must not be empty", ErrInvalidArgument)
	}
	if req.Days <= 0 || req.Days > 3650 {
		return BatchOperationResponse{}, fmt.Errorf("%w: days must be between 1 and 3650", ErrInvalidArgument)
	}

	// Default DryRun=true unless caller explicitly sends dry_run=false (and service-level dryRun is false).
	effectiveDryRun := s.dryRun || req.DryRun == nil || *req.DryRun
	if !effectiveDryRun && !req.Confirm {
		return BatchOperationResponse{}, ErrConfirmationRequired
	}

	now := s.nowFn().UTC()
	metaMap, err := s.store.ListUsersMeta(ctx)
	if err != nil {
		return BatchOperationResponse{}, err
	}

	items := make([]BatchOperationItem, 0, len(userIDs))
	failed := 0
	for _, uid := range userIDs {
		meta := metaMap[uid]
		meta.UserID = uid
		prev := meta.ExpireDate
		nextExp, err := computeNewExpiry(prev, "", &req.Days, now)
		if err != nil {
			failed++
			items = append(items, BatchOperationItem{
				UserID:        uid,
				PreviousValue: prev,
				Status:        "failed",
				Error:         err.Error(),
			})
			continue
		}
		if effectiveDryRun {
			items = append(items, BatchOperationItem{
				UserID:        uid,
				PreviousValue: prev,
				NewValue:      nextExp,
				Status:        "preview",
			})
			continue
		}

		meta.ExpireDate = nextExp
		if strings.TrimSpace(req.Note) != "" {
			meta.Note = strings.TrimSpace(req.Note)
		}
		if _, err := s.store.UpsertUserMeta(ctx, meta); err != nil {
			failed++
			items = append(items, BatchOperationItem{
				UserID:        uid,
				PreviousValue: prev,
				Status:        "failed",
				Error:         err.Error(),
			})
			continue
		}
		items = append(items, BatchOperationItem{
			UserID:        uid,
			PreviousValue: prev,
			NewValue:      nextExp,
			Status:        "updated",
		})
	}

	return BatchOperationResponse{
		Status:        batchStatusString(effectiveDryRun),
		Operation:     "batch_renew",
		DryRun:        effectiveDryRun,
		Executed:      !effectiveDryRun,
		AffectedCount: len(items) - failed,
		FailedCount:   failed,
		Items:         items,
	}, nil
}

// BatchDisableUsers disables or enables multiple users with the same strict dual gate:
// dry_run defaults to true; live execution requires dry_run=false AND confirm=true.
func (s *Service) BatchDisableUsers(ctx context.Context, req BatchDisableRequest) (BatchOperationResponse, error) {
	userIDs := dedupeTrimmedIDs(req.UserIDs)
	if len(userIDs) == 0 {
		return BatchOperationResponse{}, fmt.Errorf("%w: user_ids must not be empty", ErrInvalidArgument)
	}
	disable := true
	if req.Disable != nil {
		disable = *req.Disable
	}

	effectiveDryRun := s.dryRun || req.DryRun == nil || *req.DryRun
	if !effectiveDryRun && !req.Confirm {
		return BatchOperationResponse{}, ErrConfirmationRequired
	}

	metaMap, err := s.store.ListUsersMeta(ctx)
	if err != nil {
		return BatchOperationResponse{}, err
	}

	targetState := "disabled"
	if !disable {
		targetState = "enabled"
	}

	items := make([]BatchOperationItem, 0, len(userIDs))
	failed := 0
	for _, uid := range userIDs {
		meta := metaMap[uid]
		meta.UserID = uid
		prevState := "enabled"
		if meta.AdminDisabled {
			prevState = "disabled"
		}

		if effectiveDryRun {
			items = append(items, BatchOperationItem{
				UserID:        uid,
				PreviousValue: prevState,
				NewValue:      targetState,
				Status:        "preview",
			})
			continue
		}

		if s.emby != nil && s.emby.Configured() {
			if err := s.emby.SetUserDisabled(ctx, uid, disable); err != nil {
				failed++
				items = append(items, BatchOperationItem{
					UserID:        uid,
					PreviousValue: prevState,
					Status:        "failed",
					Error:         err.Error(),
				})
				continue
			}
		}

		meta.AdminDisabled = disable
		if disable && strings.TrimSpace(req.Reason) != "" {
			meta.Remark = strings.TrimSpace(req.Reason)
		}
		if _, err := s.store.UpsertUserMeta(ctx, meta); err != nil {
			failed++
			items = append(items, BatchOperationItem{
				UserID:        uid,
				PreviousValue: prevState,
				Status:        "failed",
				Error:         err.Error(),
			})
			continue
		}
		items = append(items, BatchOperationItem{
			UserID:        uid,
			PreviousValue: prevState,
			NewValue:      targetState,
			Status:        "updated",
		})
	}

	return BatchOperationResponse{
		Status:        batchStatusString(effectiveDryRun),
		Operation:     "batch_disable",
		DryRun:        effectiveDryRun,
		Executed:      !effectiveDryRun,
		AffectedCount: len(items) - failed,
		FailedCount:   failed,
		Items:         items,
	}, nil
}

func batchStatusString(dryRun bool) string {
	if dryRun {
		return "dry_run"
	}
	return "ok"
}

func mergeUserRecord(eu *EmbyUser, meta *ManagedUser, now time.Time) ManagedUser {
	var out ManagedUser
	out.RiskLevel = "safe"
	if meta != nil {
		out = *meta
		if out.RiskLevel == "" {
			out.RiskLevel = "safe"
		}
	}
	if eu != nil {
		out.UserID = eu.ID
		out.Username = eu.Name
		out.IsAdmin = eu.Policy.IsAdministrator
		out.IsDisabled = eu.Policy.IsDisabled
		out.IsHidden = eu.Policy.IsHidden
		out.EnableDownloading = eu.Policy.EnableContentDownloading
		out.EnableAllFolders = eu.Policy.EnableAllFolders
		out.EnabledFolders = append([]string{}, eu.Policy.EnabledFolders...)
		out.SimultaneousLimit = eu.Policy.SimultaneousStreamLimit
		out.LastLoginDate = eu.LastLoginDate
		out.LastActivityDate = eu.LastActivityDate
	}
	if out.ExpireDate != "" {
		if exp, ok := parseTimeFlexible(out.ExpireDate); ok && !now.Before(exp) {
			out.IsExpired = true
		}
	}
	return out
}

func computeNewExpiry(currentExpire, explicitExpire string, days *int, now time.Time) (string, error) {
	if days != nil {
		if *days <= 0 {
			return "", fmt.Errorf("%w: days must be > 0", ErrInvalidArgument)
		}
		base := now
		if cur, ok := parseTimeFlexible(currentExpire); ok && cur.After(now) {
			base = cur
		}
		return formatTimeUTC(base.AddDate(0, 0, *days)), nil
	}
	trimmed := strings.TrimSpace(explicitExpire)
	if trimmed == "" {
		return "", nil
	}
	parsed, ok := parseTimeFlexible(trimmed)
	if !ok {
		return "", fmt.Errorf("%w: invalid expire_date %q", ErrInvalidArgument, explicitExpire)
	}
	return formatTimeUTC(parsed), nil
}

func dedupeTrimmedIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		t := strings.TrimSpace(id)
		if t == "" {
			continue
		}
		if _, ok := seen[t]; !ok {
			seen[t] = struct{}{}
			out = append(out, t)
		}
	}
	return out
}

// ---------------- HTTP Handlers ----------------

func (s *Service) handleListUsers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := UserListFilter{
		Query:  firstNonEmpty(q.Get("q"), q.Get("search")),
		Status: strings.TrimSpace(q.Get("status")),
		Limit:  parseIntQuery(r, "limit", defaultPageLimit),
		Offset: parseIntQuery(r, "offset", 0),
	}
	res, err := s.ListUsers(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleGetUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	user, err := s.GetUser(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"user":   user,
	})
}

func (s *Service) handleUpdateUserExpiry(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req UserExpiryUpdateRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.UpdateUserExpiry(r.Context(), id, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if executed, _ := res["executed"].(bool); executed {
		s.recordAuditFromRequest(r.Context(), r, "user.expiry.update", "user", id, "success", map[string]any{
			"days":            req.Days,
			"expire_date":     req.ExpireDate,
			"previous_expiry": res["previous_expiry"],
		})
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleUpdateUserPolicy(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var req UserPolicyUpdateRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.UpdateUserPolicy(r.Context(), id, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if executed, _ := res["executed"].(bool); executed {
		s.recordAuditFromRequest(r.Context(), r, "user.policy.update", "user", id, "success", map[string]any{
			"is_disabled": req.IsDisabled,
			"is_vip":      req.IsVIP,
		})
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleListInvites(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var statusPtr *int
	if raw := strings.TrimSpace(q.Get("status")); raw != "" {
		statusPtr = parseOptionalInt(raw)
	}
	f := InviteFilter{
		Type:   strings.TrimSpace(q.Get("type")),
		Status: statusPtr,
		Query:  firstNonEmpty(q.Get("q"), q.Get("search")),
		Limit:  parseIntQuery(r, "limit", defaultPageLimit),
		Offset: parseIntQuery(r, "offset", 0),
	}
	items, total, err := s.ListInvites(r.Context(), f)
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

func (s *Service) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	var req CreateInviteRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	items, err := s.CreateInvite(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if req.DryRun == nil || !*req.DryRun {
		s.recordAuditFromRequest(r.Context(), r, "invite.create", "invite", items[0].Code, "success", map[string]any{
			"count":    len(items),
			"days":     items[0].Days,
			"max_uses": items[0].MaxUses,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"invite": items[0],
		"items":  items,
	})
}

func (s *Service) handleDeleteInvite(w http.ResponseWriter, r *http.Request) {
	code := chi.URLParam(r, "code")
	if err := s.DeleteInvite(r.Context(), code); err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "invite.delete", "invite", code, "success", nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"deleted": code,
	})
}

func (s *Service) handleBatchRenew(w http.ResponseWriter, r *http.Request) {
	var req BatchRenewRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.BatchRenewUsers(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "operations.batch_renew", "users", fmt.Sprintf("%d_users", len(req.UserIDs)), "success", map[string]any{
		"dry_run":        res.DryRun,
		"executed":       res.Executed,
		"days":           req.Days,
		"affected_count": res.AffectedCount,
		"failed_count":   res.FailedCount,
	})
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleBatchDisable(w http.ResponseWriter, r *http.Request) {
	var req BatchDisableRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.BatchDisableUsers(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.recordAuditFromRequest(r.Context(), r, "operations.batch_disable", "users", fmt.Sprintf("%d_users", len(req.UserIDs)), "success", map[string]any{
		"dry_run":        res.DryRun,
		"executed":       res.Executed,
		"affected_count": res.AffectedCount,
		"failed_count":   res.FailedCount,
		"reason":         req.Reason,
	})
	writeJSON(w, http.StatusOK, res)
}
