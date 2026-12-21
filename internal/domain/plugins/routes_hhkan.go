package plugins

import (
	"context"
	"net/http"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// hhkan plugin routes
//   GET  /api/plugins/hhkan/status
//   GET  /api/plugins/hhkan/search?q=&limit=
//   GET  /api/plugins/hhkan/search_bt?q=&limit=&probe_max=      (search + probe BT availability)
//   GET  /api/plugins/hhkan/bt?i=                                (cloud/BT page of title i)
//   GET  /api/plugins/hhkan/magnet?j=                            (magnet of torrent j, after /bt)
//   POST /api/plugins/hhkan/offline  {magnet|info_hash, target_cid?, dry_run?}
//        -> submits the magnet to cloud115 offline download (reuses TransferCloud115Offline)
// ---------------------------------------------------------------------------

func (s *Service) handleHHKanStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.HHKanStatus(r.Context()))
}

func (s *Service) handleHHKanSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := strings.TrimSpace(firstNonEmpty(q.Get("q"), q.Get("query"), q.Get("keyword")))
	res, err := s.HHKanSearch(r.Context(), query, parseIntQuery(r, "limit", s.hhkanDefaultLimit(r.Context())))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleHHKanSearchBT(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	query := strings.TrimSpace(firstNonEmpty(q.Get("q"), q.Get("query"), q.Get("keyword")))
	res, err := s.HHKanSearchWithBT(r.Context(), query,
		parseIntQuery(r, "limit", s.hhkanDefaultLimit(r.Context())),
		parseIntQuery(r, "probe_max", s.hhkanProbeMax(r.Context())))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleHHKanBT(w http.ResponseWriter, r *http.Request) {
	ok, err := s.hhkanEnabled(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"status": "success", "has_bt": false, "count": 0,
			"bt_items": []HHKanBTItem{}, "message": "hhkan plugin is disabled or sidecar base_url is not configured"})
		return
	}
	q := r.URL.Query()
	vodID := strings.TrimSpace(firstNonEmpty(q.Get("vodId"), q.Get("id")))
	var bt *HHKanBTResult
	idx := -1
	if vodID != "" {
		bt, err = s.HHKanBTByVod(r.Context(), vodID)
	} else {
		idx, _ = strconv.Atoi(strings.TrimSpace(q.Get("i")))
		bt, err = s.HHKanBT(r.Context(), idx)
	}
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success", "plugin": "hhkan", "title_idx": idx, "vodId": vodID,
		"title": bt.Title, "has_bt": bt.HasBT, "count": bt.Count, "bt_items": bt.Items, "note": bt.Note,
	})
}

func (s *Service) handleHHKanMagnet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if mid := strings.TrimSpace(firstNonEmpty(q.Get("magnetId"), q.Get("id"))); mid != "" {
		res, err := s.HHKanMagnetByID(r.Context(), mid)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
		return
	}
	idx, _ := strconv.Atoi(strings.TrimSpace(q.Get("i")))
	j, _ := strconv.Atoi(strings.TrimSpace(firstNonEmpty(q.Get("j"), q.Get("bt_idx"))))
	res, err := s.HHKanMagnet(r.Context(), idx, j)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleHHKanOffline: POST {magnet | info_hash, target_cid?, dry_run?}
// Resolves to a magnet and hands it to the cloud115 plugin (dry_run defaults to config).
func (s *Service) handleHHKanOffline(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Magnet    string `json:"magnet"`
		MagnetID  string `json:"magnetId"`
		InfoHash  string `json:"info_hash"`
		J         *int   `json:"j"`
		I         *int   `json:"i"`
		TargetCID string `json:"target_cid,omitempty"`
		MediaType string `json:"media_type,omitempty"`
		TMDBID    int64  `json:"tmdb_id,omitempty"`
		Title     string `json:"title,omitempty"`
		Year      string `json:"year,omitempty"`
		DryRun    *bool  `json:"dry_run,omitempty"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	magnet := strings.TrimSpace(req.Magnet)
	if magnet == "" && strings.TrimSpace(req.InfoHash) != "" {
		ih := strings.ToLower(strings.TrimSpace(req.InfoHash))
		magnet = "magnet:?xt=urn:btih:" + ih
	}
	// The panel can pass magnetId directly (stateless).
	if magnet == "" && strings.TrimSpace(req.MagnetID) != "" {
		m, err := s.HHKanMagnetByID(r.Context(), strings.TrimSpace(req.MagnetID))
		if err != nil {
			writeDomainError(w, err)
			return
		}
		magnet, _ = m["magnet"].(string)
		if magnet == "" {
			writeErrorJSON(w, http.StatusBadGateway, "magnet_missing", "该磁力条目未返回可用链接")
			return
		}
	}
	// The panel can just pass the torrent index j (from /api/plugins/hhkan/bt) — resolve it here.
	if magnet == "" && req.J != nil {
		idx := -1
		if req.I != nil {
			idx = *req.I
		}
		m, err := s.HHKanMagnet(r.Context(), idx, *req.J)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		magnet, _ = m["magnet"].(string)
		if magnet == "" {
			writeErrorJSON(w, http.StatusBadGateway, "magnet_missing", "该磁力条目未返回可用链接")
			return
		}
		_ = idx
	}
	if magnet == "" {
		writeErrorJSON(w, http.StatusBadRequest, "magnet_required", "magnet / info_hash / j 至少给一个")
		return
	}
	cfg := s.hhkanConfig(r.Context())
	if strings.TrimSpace(req.TargetCID) == "" {
		if v, _ := cfg["offline_target_cid"].(string); strings.TrimSpace(v) != "" {
			req.TargetCID = strings.TrimSpace(v)
		}
	}
	if req.DryRun == nil {
		if v, ok := cfg["offline_dry_run"].(bool); ok && v {
			dv := true
			req.DryRun = &dv
		}
	}
	res, err := s.TransferCloud115Offline(r.Context(), Cloud115OfflineRequest{
		URL:       magnet,
		TargetCID: req.TargetCID,
		MediaType: req.MediaType,
		TMDBID:    req.TMDBID,
		Title:     req.Title,
		Year:      req.Year,
		DryRun:    req.DryRun,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	res["plugin"] = "hhkan"
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) hhkanDefaultLimit(ctx context.Context) int {
	if v, ok := s.hhkanConfig(ctx)["default_limit"].(float64); ok && v > 0 {
		return int(v)
	}
	return 20
}

func (s *Service) hhkanProbeMax(ctx context.Context) int {
	if v, ok := s.hhkanConfig(ctx)["probe_max"].(float64); ok && v > 0 {
		return int(v)
	}
	return 5
}
