package ptsub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

// MountRoutes registers all native PT subscription engine admin endpoints under /api/subscription-center/pt.
// Caller MUST wrap this router group with CSRF + Auth + Admin middleware.
func (s *Service) MountRoutes(r chi.Router) {
	r.Route("/api/subscription-center/pt", func(pt chi.Router) {
		pt.Get("/config", s.handleGetConfig)
		pt.Put("/config", s.handleUpdateConfig)

		pt.Get("/sites", s.handleListSites)
		pt.Post("/sites", s.handleCreateSite)
		pt.Put("/sites/{id}", s.handleUpdateSite)
		pt.Delete("/sites/{id}", s.handleDeleteSite)
		pt.Post("/sites/{id}/test", s.handleTestSite)
		pt.Get("/sites/{id}/icon", s.handleGetSiteIcon)

		pt.Post("/import-mp-sites", s.handleImportMPSites)
		pt.Get("/mp-snapshot", s.handleGetMPSnapshot)
		pt.Post("/mp-snapshot/sync", s.handleSyncMPSnapshot)

		pt.Post("/rss/run", s.handleRunRSS)
		pt.Post("/search", s.handleSearch)
		pt.Post("/push", s.handlePush)
		pt.Get("/history", s.handleListHistory)

		s.mountCustomRSSRoutes(pt)
	})
}

func (s *Service) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg, err := s.GetConfigView(r.Context())
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   cfg,
	})
}

func (s *Service) handleUpdateConfig(w http.ResponseWriter, r *http.Request) {
	var req EngineConfigUpdateRequest
	if err := decodePTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	updated, err := s.PatchConfig(r.Context(), req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    updated,
		"message": "PT 引擎配置已保存",
	})
}

func (s *Service) handleListSites(w http.ResponseWriter, r *http.Request) {
	items, summary, err := s.ListSiteViewsWithSummary(r.Context())
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    items,
		"items":   items,
		"summary": summary,
	})
}

func (s *Service) handleGetSiteIcon(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	icon, err := s.GetSiteIcon(r.Context(), id)
	if err != nil {
		writePTError(w, err)
		return
	}
	if icon == nil || len(icon.Data) == 0 || !isAllowedSiteIconMIME(icon.MIME) {
		writePTError(w, ErrNotFound)
		return
	}
	etag := `"` + icon.SHA256 + `"`
	w.Header().Set("Content-Type", icon.MIME)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(icon.Data)
}

func (s *Service) handleCreateSite(w http.ResponseWriter, r *http.Request) {
	var req PTSiteUpsertRequest
	if err := decodePTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	item, err := s.CreateSite(r.Context(), req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusCreated, map[string]any{
		"status":  "success",
		"data":    item,
		"message": "PT 站点已创建",
	})
}

func (s *Service) handleUpdateSite(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	var req PTSiteUpsertRequest
	if err := decodePTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	item, err := s.UpdateSite(r.Context(), id, req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    item,
		"message": "PT 站点已更新",
	})
}

func (s *Service) handleDeleteSite(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	if err := s.DeleteSite(r.Context(), id); err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "PT 站点已删除",
	})
}

func (s *Service) handleTestSite(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePTID(w, r, "id")
	if !ok {
		return
	}
	res, err := s.TestSite(r.Context(), id)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleImportMPSites(w http.ResponseWriter, r *http.Request) {
	var req MPImportSitesRequest
	if err := decodePTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	res, err := s.ImportMPSites(r.Context(), req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": "MoviePilot PT 站点导入完成",
	})
}

func (s *Service) handleGetMPSnapshot(w http.ResponseWriter, r *http.Request) {
	res, err := s.ListMPSnapshots(r.Context())
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
		"items":  res.Items,
	})
}

func (s *Service) handleSyncMPSnapshot(w http.ResponseWriter, r *http.Request) {
	var req MPSnapshotSyncRequest
	if err := decodeOptionalPTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	res, err := s.SyncMPSnapshot(r.Context(), req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"items":   res.Items,
		"message": "MoviePilot 站点只读快照同步完成",
	})
}

func (s *Service) handleRunRSS(w http.ResponseWriter, r *http.Request) {
	var req RSSRunRequest
	if err := decodeOptionalPTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	res, err := s.RunRSS(r.Context(), req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req SearchRequest
	if err := decodePTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	res, err := s.Search(r.Context(), req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   res,
	})
}

func (s *Service) handlePush(w http.ResponseWriter, r *http.Request) {
	var req PushRequest
	if err := decodePTJSON(r, &req); err != nil {
		writePTError(w, err)
		return
	}
	res, err := s.PushCandidate(r.Context(), req)
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"data":    res,
		"message": res.Message,
	})
}

func (s *Service) handleListHistory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var dryPtr *bool
	if raw := strings.TrimSpace(q.Get("dry_run")); raw != "" {
		switch strings.ToLower(raw) {
		case "true", "1":
			v := true
			dryPtr = &v
		case "false", "0":
			v := false
			dryPtr = &v
		}
	}
	siteID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("site_id")), 10, 64)
	subID, _ := strconv.ParseInt(strings.TrimSpace(q.Get("subscription_id")), 10, 64)
	page, _ := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	pageSize, _ := strconv.Atoi(strings.TrimSpace(q.Get("page_size")))

	res, err := s.ListHistory(r.Context(), HistoryFilter{
		Status:         q.Get("status"),
		DryRun:         dryPtr,
		SiteID:         siteID,
		SubscriptionID: subID,
		Page:           page,
		PageSize:       pageSize,
	})
	if err != nil {
		writePTError(w, err)
		return
	}
	writePTJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"data":      res,
		"items":     res.Items,
		"total":     res.Total,
		"page":      res.Page,
		"page_size": res.PageSize,
	})
}

func parsePTID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	raw := strings.TrimSpace(chi.URLParam(r, name))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writePTJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"error":   "invalid_id",
			"message": "无效的资源 ID",
		})
		return 0, false
	}
	return id, true
}

func decodePTJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return ErrInvalidArgument
	}
	defer r.Body.Close()
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(dst); err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	return nil
}

func decodeOptionalPTJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	if err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.Join(ErrInvalidArgument, err)
	}
	return nil
}

func writePTError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	errKey := "internal_error"
	switch {
	case errors.Is(err, ErrInvalidArgument):
		code = http.StatusBadRequest
		errKey = "invalid_argument"
	case errors.Is(err, ErrNotFound):
		code = http.StatusNotFound
		errKey = "not_found"
	case errors.Is(err, ErrDuplicate):
		code = http.StatusConflict
		errKey = "duplicate"
	case errors.Is(err, ErrRSSRunInProgress):
		code = http.StatusConflict
		errKey = "rss_run_in_progress"
	case errors.Is(err, ErrEncryptionKeyRequired):
		code = http.StatusPreconditionFailed
		errKey = "encryption_key_required"
	case errors.Is(err, ErrAntiBotBlocked):
		code = http.StatusBadGateway
		errKey = "anti_bot_blocked"
	case errors.Is(err, ErrSiteAuthRequired):
		code = http.StatusBadGateway
		errKey = "site_auth_required"
	}
	writePTJSON(w, code, map[string]any{
		"status":  "error",
		"error":   errKey,
		"message": err.Error(),
	})
}

func writePTJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
