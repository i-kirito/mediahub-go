package community

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/platform/logx"
)

// MountPortalRoutes registers user-facing portal endpoints for :10308 (behind AuthMiddleware).
func (s *Service) MountPortalRoutes(r chi.Router) {
	// Public read-only endpoints.
	r.Get("/api/announcements", s.handlePortalAnnouncements)
	r.Get("/api/requests/list", s.handlePortalRequestList)
	r.Get("/api/requests/search", s.handlePortalRequestSearch)
	r.Get("/api/requests/code-search", s.handleCodeSearch)

	// Authenticated user endpoints (strictly bound to Principal.UserID).
	r.Post("/api/requests/submit", s.handleSubmitRequest)
	r.Post("/api/requests/{id}/vote", s.handleVoteRequest)
	r.Post("/api/requests/ai-assist", s.handleAIAssist)

	r.Get("/api/messages/inbox", s.handleMessagesInbox)
	r.Post("/api/messages/{id}/read", s.handleMarkMessageRead)
	r.Post("/api/feedback/submit", s.handleSubmitFeedback)
	// Portal-allowlist (/api/user/) aliases so :10308 portal users can access inbox & feedback
	// without widening the 23-prefix PortalAllowlistMiddleware contract.
	r.Get("/api/user/messages/inbox", s.handleMessagesInbox)
	r.Post("/api/user/messages/{id}/read", s.handleMarkMessageRead)
	r.Post("/api/user/feedback/submit", s.handleSubmitFeedback)

	r.Get("/api/requests/code-search/unlock-state", s.handleCodeSearchUnlockState)
	r.Post("/api/requests/code-search/unlock", s.handleCodeSearchUnlock)
	r.Post("/api/requests/code-search/push", s.handleCodeSearchPush)

	// Points & lottery routes (strictly 404 when PrivateMode=true).
	r.Group(func(pts chi.Router) {
		pts.Use(s.privateModeNotFoundMiddleware())
		pts.Get("/api/points/balance", s.handlePointsBalance)
		pts.Post("/api/points/checkin", s.handlePointsCheckin)
		pts.HandleFunc("/api/points/*", s.handlePointsOrLotteryFallback)
		pts.HandleFunc("/api/lottery/*", s.handlePointsOrLotteryFallback)
		pts.HandleFunc("/api/wheel/*", s.handlePointsOrLotteryFallback)
		pts.HandleFunc("/api/scratch/*", s.handlePointsOrLotteryFallback)
		pts.HandleFunc("/api/slot/*", s.handlePointsOrLotteryFallback)
		pts.HandleFunc("/api/guess/*", s.handlePointsOrLotteryFallback)
	})

	// Phase 2C Portal / User compatibility endpoints (strictly isolated from Admin routes).
	s.mountPortalCompatRoutes(r)
}

// MountAdminRoutes registers admin management endpoints for :10307 (behind CSRF + RequireAdmin).
func (s *Service) MountAdminRoutes(r chi.Router) {
	r.Get("/api/manage/requests/badge", s.handleAdminRequestsBadge)
	r.Get("/api/manage/requests/list", s.handleAdminRequestList)
	r.Post("/api/manage/requests/{id}/status", s.handleAdminUpdateRequestStatus)
	r.Get("/api/manage/requests/hdhive-links", s.handleAdminListHDHiveLinks)
	r.Post("/api/manage/requests/hdhive-links", s.handleAdminSaveHDHiveLink)
	r.Get("/api/manage/requests/library-links", s.handleAdminListLibraryLinks)

	r.Post("/api/manage/announcements", s.handleAdminSaveAnnouncement)
	r.Delete("/api/manage/announcements/{id}", s.handleAdminDeleteAnnouncement)

	r.Get("/api/manage/feedback", s.handleAdminListFeedback)
	r.Post("/api/manage/feedback/{id}/reply", s.handleAdminReplyFeedback)

	// Phase 2C Admin compatibility endpoints (Main :10307 only; NEVER mounted on Portal :10308).
	s.mountRequestsAdminCompatRoutes(r)
	s.mountMessagesAdminCompatRoutes(r)
	s.mountBotAdminCompatRoutes(r)
	s.mountPointsAdminCompatRoutes(r)
}

// ---------------- Portal Handlers ----------------

func (s *Service) handlePortalAnnouncements(w http.ResponseWriter, r *http.Request) {
	limit := parseIntQuery(r, "limit", defaultPageLimit)
	offset := parseIntQuery(r, "offset", 0)
	items, total, err := s.ListAnnouncements(r.Context(), true, limit, offset)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
		"total":  total,
	})
}

func (s *Service) handlePortalRequestList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var viewerID string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		viewerID = strings.TrimSpace(p.UserID)
	}

	var requestedBy string
	if parseBoolQuery(r, "mine") {
		if viewerID == "" {
			writeUnauthorized(w)
			return
		}
		requestedBy = viewerID
	}

	f := RequestFilter{
		Status:      parseOptionalIntQuery(q.Get("status")),
		MediaType:   strings.TrimSpace(q.Get("media_type")),
		Query:       firstNonEmptyStr(q.Get("q"), q.Get("search")),
		RequestedBy: requestedBy,
		ViewerID:    viewerID,
		Limit:       parseIntQuery(r, "limit", defaultPageLimit),
		Offset:      parseIntQuery(r, "offset", 0),
	}
	items, total, err := s.ListRequests(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  total,
	})
}

func (s *Service) handlePortalRequestSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := firstNonEmptyStr(q.Get("q"), q.Get("query"), q.Get("keyword"))
	mediaType := firstNonEmptyStr(q.Get("media_type"), q.Get("type"), "all")
	page := parseIntQuery(r, "page", 1)

	items, total, err := s.SearchMedia(r.Context(), query, mediaType, page)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
		"page":   page,
		"total":  total,
	})
}

func (s *Service) handleCodeSearch(w http.ResponseWriter, r *http.Request) {
	code := firstNonEmptyStr(r.URL.Query().Get("code"), r.URL.Query().Get("q"))
	var viewerID string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		viewerID = strings.TrimSpace(p.UserID)
	}
	res, err := s.SearchMomoCode(r.Context(), code, viewerID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleSubmitRequest(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var input SubmitRequestInput
	if err := decodeRequiredJSON(r, &input); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	item, created, err := s.SubmitRequest(r.Context(), input, p.UserID, p.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"created": created,
		"item":    item,
	})
}

func (s *Service) handleVoteRequest(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	rawID := chi.URLParam(r, "id")
	res, err := s.VoteRequest(r.Context(), rawID, p.UserID, p.Username)
	if err != nil {
		if errors.Is(err, ErrAlreadyVoted) && res != nil {
			writeJSON(w, http.StatusConflict, map[string]any{
				"status":        "error",
				"error":         "already_voted",
				"message":       "you have already voted for this request",
				"already_voted": true,
				"request_id":    res.RequestID,
				"vote_count":    res.VoteCount,
			})
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"request_id": res.RequestID,
		"tmdb_id":    res.TMDBID,
		"season":     res.Season,
		"vote_count": res.VoteCount,
		"voted":      res.Voted,
	})
}

func (s *Service) handleAIAssist(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requirePrincipal(w, r); !ok {
		return
	}
	var req AIAssistRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	resp, err := s.AIAssist(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleMessagesInbox(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	unreadOnly := parseBoolQuery(r, "unread_only")
	limit := parseIntQuery(r, "limit", defaultPageLimit)
	offset := parseIntQuery(r, "offset", 0)

	items, unread, total, err := s.ListInboxMessages(r.Context(), p.UserID, unreadOnly, limit, offset)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"items":        items,
		"unread_count": unread,
		"total":        total,
	})
}

func (s *Service) handleMarkMessageRead(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid message id")
		return
	}
	msg, err := s.MarkMessageRead(r.Context(), id, p.UserID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"item":   msg,
	})
}

func (s *Service) handleSubmitFeedback(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var input SubmitFeedbackInput
	if err := decodeRequiredJSON(r, &input); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	fb, err := s.SubmitFeedback(r.Context(), input, p.UserID, p.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"item":   fb,
	})
}

func (s *Service) handleCodeSearchUnlockState(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	code := firstNonEmptyStr(r.URL.Query().Get("code"), r.URL.Query().Get("q"))
	res, err := s.GetMomoUnlockState(r.Context(), code, p.UserID, p.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleCodeSearchUnlock(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var req MomoUnlockRequest
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.UnlockMomoCode(r.Context(), req.Code, p.UserID, p.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleCodeSearchPush(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var req MomoPushInput
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.PushMomoCode(r.Context(), p.UserID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handlePointsBalance(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	res, err := s.GetPointsBalance(r.Context(), p.UserID, p.Username)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "success",
		"user_id":           res.UserID,
		"username":          res.Username,
		"balance":           res.Balance,
		"total_earned":      res.TotalEarned,
		"total_spent":       res.TotalSpent,
		"streak_count":      res.StreakCount,
		"last_checkin_date": res.LastCheckinDate,
		"checked_in_today":  res.CheckedInToday,
		"updated_at":        res.UpdatedAt,
	})
}

func (s *Service) handlePointsCheckin(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	res, err := s.CheckinPoints(r.Context(), p.UserID, p.Username)
	if err != nil {
		if errors.Is(err, ErrAlreadyCheckedIn) && res != nil {
			writeJSON(w, http.StatusConflict, map[string]any{
				"status":            "error",
				"error":             "already_checked_in",
				"message":           "already checked in today",
				"date":              res.Date,
				"streak_count":      res.StreakCount,
				"balance":           res.Balance,
				"last_checkin_date": res.LastCheckinDate,
			})
			return
		}
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handlePointsOrLotteryFallback(w http.ResponseWriter, _ *http.Request) {
	writeErrorJSON(w, http.StatusNotFound, "not_found", "endpoint not available")
}

// ---------------- Admin Handlers ----------------

func (s *Service) handleAdminRequestsBadge(w http.ResponseWriter, r *http.Request) {
	count, err := s.CountPendingRequests(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success",
			"count":  0,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"count":  count,
	})
}

func (s *Service) handleAdminRequestList(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	q := r.URL.Query()
	f := RequestFilter{
		Status:      parseOptionalIntQuery(q.Get("status")),
		MediaType:   strings.TrimSpace(q.Get("media_type")),
		Query:       firstNonEmptyStr(q.Get("q"), q.Get("search")),
		RequestedBy: strings.TrimSpace(q.Get("user_id")),
		Limit:       parseIntQuery(r, "limit", defaultPageLimit),
		Offset:      parseIntQuery(r, "offset", 0),
	}
	items, total, err := s.ListRequests(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	if links, lErr := s.ListHDHiveLinks(r.Context(), 0, nil); lErr == nil && len(links) > 0 {
		byKey := make(map[string][]HDHiveRequestLink, len(links))
		for _, l := range links {
			k := reqKey(l.TMDBID, l.Season)
			byKey[k] = append(byKey[k], l)
		}
		for i := range items {
			if matched, ok := byKey[reqKey(items[i].TMDBID, items[i].Season)]; ok {
				items[i].HDHiveLinks = matched
			}
		}
	}

	if s.emby != nil && len(items) > 0 {
		ids := make([]int64, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.TMDBID)
		}
		if libLinks, eErr := s.emby.ListLibraryLinks(r.Context(), ids); eErr == nil {
			byTMDB := make(map[int64]LibraryLink, len(libLinks))
			for _, l := range libLinks {
				byTMDB[l.TMDBID] = l
			}
			for i := range items {
				if l, ok := byTMDB[items[i].TMDBID]; ok {
					cp := l
					items[i].LibraryLink = &cp
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  total,
	})
}

func (s *Service) handleAdminUpdateRequestStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	rawID := chi.URLParam(r, "id")
	var input UpdateRequestStatusInput
	if err := decodeRequiredJSON(r, &input); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	updated, err := s.adminUpdateRequestStatus(r.Context(), rawID, input)
	if errors.Is(err, errFBZSyncBusy) || errors.Is(err, errFBZMirror) || (err != nil && updated != nil) {
		writeErrorJSON(w, http.StatusConflict, "fbz_sync_action", "工单状态或 FBZ 回写未完全更新，请查看同步记录")
		return
	}
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"item":   updated,
	})
}

func (s *Service) handleAdminListHDHiveLinks(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var tmdbID int64
	if raw := strings.TrimSpace(r.URL.Query().Get("tmdb_id")); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_tmdb_id", "invalid tmdb_id")
			return
		}
		tmdbID = v
	}
	season := parseOptionalIntQuery(r.URL.Query().Get("season"))
	items, err := s.ListHDHiveLinks(r.Context(), tmdbID, season)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  len(items),
	})
}

func (s *Service) handleAdminSaveHDHiveLink(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var link HDHiveRequestLink
	if err := decodeRequiredJSON(r, &link); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	saved, err := s.SaveHDHiveLink(r.Context(), link)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"item":   saved,
	})
}

func (s *Service) handleAdminListLibraryLinks(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var tmdbIDs []int64
	seenReqID := make(map[int64]bool)
	reqMediaTypes := make(map[int64][]string)
	addTMDB := func(id int64) {
		if id > 0 && !seenReqID[id] {
			seenReqID[id] = true
			tmdbIDs = append(tmdbIDs, id)
		}
	}
	if rawItems := strings.TrimSpace(r.URL.Query().Get("items")); rawItems != "" {
		var reqItems []struct {
			TMDBID    int64  `json:"tmdb_id"`
			MediaType string `json:"media_type"`
			Title     string `json:"title"`
		}
		if err := json.Unmarshal([]byte(rawItems), &reqItems); err == nil {
			for _, it := range reqItems {
				addTMDB(it.TMDBID)
				if mt := strings.ToLower(strings.TrimSpace(it.MediaType)); it.TMDBID > 0 && mt != "" {
					reqMediaTypes[it.TMDBID] = append(reqMediaTypes[it.TMDBID], mt)
				}
			}
		}
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("tmdb_ids")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil {
				addTMDB(id)
			}
		}
	} else if raw := strings.TrimSpace(r.URL.Query().Get("tmdb_id")); raw != "" {
		if id, err := strconv.ParseInt(raw, 10, 64); err == nil {
			addTMDB(id)
		}
	}
	items, err := s.ListLibraryLinks(r.Context(), tmdbIDs)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	dataMap := make(map[string]string, len(items))
	for _, link := range items {
		itemID := strings.TrimSpace(link.ItemID)
		if link.TMDBID <= 0 || itemID == "" {
			continue
		}
		mt := strings.ToLower(strings.TrimSpace(link.MediaType))
		switch mt {
		case "series", "tv", "season", "episode":
			mt = "tv"
		case "movie":
			mt = "movie"
		}
		idStr := strconv.FormatInt(link.TMDBID, 10)
		if mt != "" {
			dataMap[mt+":"+idStr] = itemID
		} else {
			for _, reqMT := range reqMediaTypes[link.TMDBID] {
				dataMap[reqMT+":"+idStr] = itemID
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   dataMap,
		"items":  items,
		"total":  len(items),
	})
}

func (s *Service) handleAdminSaveAnnouncement(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	var input SaveAnnouncementInput
	if err := decodeRequiredJSON(r, &input); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	var actorID, actorName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		actorID = p.UserID
		actorName = p.Username
	}
	ann, err := s.SaveAnnouncement(r.Context(), input, actorID, actorName)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"item":   ann,
	})
}

func (s *Service) handleAdminDeleteAnnouncement(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid announcement id")
		return
	}
	if err := s.DeleteAnnouncement(r.Context(), id); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"deleted": id,
	})
}

func (s *Service) handleAdminListFeedback(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	q := r.URL.Query()
	items, total, err := s.ListFeedback(
		r.Context(),
		strings.TrimSpace(q.Get("status")),
		firstNonEmptyStr(q.Get("q"), q.Get("search")),
		parseIntQuery(r, "limit", defaultPageLimit),
		parseIntQuery(r, "offset", 0),
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   items,
		"items":  items,
		"total":  total,
	})
}

func (s *Service) handleAdminReplyFeedback(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_id", "invalid feedback id")
		return
	}
	var input ReplyFeedbackInput
	if err := decodeRequiredJSON(r, &input); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	var adminID, adminName string
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		adminID = p.UserID
		adminName = p.Username
	}
	fb, err := s.ReplyFeedback(r.Context(), id, input, adminID, adminName)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"item":   fb,
	})
}

// ---------------- Auth, Middleware & HTTP Helpers ----------------

func (s *Service) privateModeNotFoundMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.privateMode {
				writeErrorJSON(w, http.StatusNotFound, "not_found", "points and lottery routes are disabled in private mode")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func (s *Service) resolvePrincipal(r *http.Request) (*auth.Principal, bool) {
	if s.principalResolver != nil {
		return s.principalResolver(r)
	}
	return auth.PrincipalFromContext(r.Context())
}

func (s *Service) requirePrincipal(w http.ResponseWriter, r *http.Request) (*auth.Principal, bool) {
	p, ok := s.resolvePrincipal(r)
	if !ok || p == nil || strings.TrimSpace(p.UserID) == "" {
		writeUnauthorized(w)
		return nil, false
	}
	return p, true
}

func (s *Service) requireAdminIfPresent(w http.ResponseWriter, r *http.Request) bool {
	p, ok := s.resolvePrincipal(r)
	if ok && p != nil && !auth.SubAdminCanAccessRequest(r, p) {
		writeErrorJSON(w, http.StatusForbidden, "forbidden", "administrator role required")
		return false
	}
	return true
}

func decodeRequiredJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return errors.New("request body is required")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return errors.New("failed to read request body")
	}
	if len(raw) > maxBodyBytes {
		return errors.New("request body too large")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return errors.New("empty json body")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return errors.New("invalid json payload")
	}
	return nil
}

func parseIntQuery(r *http.Request, name string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func parseOptionalIntQuery(raw string) *int {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return nil
	}
	return &v
}

func parseBoolQuery(r *http.Request, name string) bool {
	v := strings.TrimSpace(strings.ToLower(r.URL.Query().Get(name)))
	return v == "1" || v == "true" || v == "yes"
}

func writeUnauthorized(w http.ResponseWriter) {
	writeErrorJSON(w, http.StatusUnauthorized, "unauthorized", "authentication required")
}

func writeDomainError(w http.ResponseWriter, err error) {
	msg := logx.RedactInlineSecrets(err.Error())
	switch {
	case errors.Is(err, ErrUnauthorized):
		writeErrorJSON(w, http.StatusUnauthorized, "unauthorized", msg)
	case errors.Is(err, ErrForbidden):
		writeErrorJSON(w, http.StatusForbidden, "forbidden", msg)
	case errors.Is(err, ErrCodeNotUnlocked):
		writeErrorJSON(w, http.StatusForbidden, "code_not_unlocked", msg)
	case errors.Is(err, ErrPrivateModeDisabled), errors.Is(err, ErrNotFound):
		writeErrorJSON(w, http.StatusNotFound, "not_found", msg)
	case errors.Is(err, ErrAlreadyVoted):
		writeErrorJSON(w, http.StatusConflict, "already_voted", msg)
	case errors.Is(err, ErrAlreadyCheckedIn):
		writeErrorJSON(w, http.StatusConflict, "already_checked_in", msg)
	case errors.Is(err, ErrInsufficientPoints):
		writeErrorJSON(w, http.StatusBadRequest, "insufficient_points", msg)
	case errors.Is(err, ErrInvalidArgument):
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", msg)
	case errors.Is(err, ErrServiceUnavailable):
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", msg)
	default:
		writeErrorJSON(w, http.StatusInternalServerError, "internal_error", msg)
	}
}

func writeErrorJSON(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"status":  "error",
		"error":   code,
		"message": message,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
