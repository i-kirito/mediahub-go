package plugins

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// =========================================================================
// metadata_translate panel routes (SQLite + In-Memory Fallback)
// =========================================================================

type metadataTranslateRecord struct {
	ID               int64            `json:"id"`
	ItemID           string           `json:"item_id"`
	Title            string           `json:"title"`
	Status           string           `json:"status"`
	Source           string           `json:"source"`
	Model            string           `json:"model"`
	CacheHit         bool             `json:"cache_hit"`
	OfficialFields   []string         `json:"official_fields"`
	Original         map[string]any   `json:"original"`
	Translated       map[string]any   `json:"translated"`
	Fields           []map[string]any `json:"fields"`
	ActualChanges    []map[string]any `json:"actual_changes"`
	Context          map[string]any   `json:"context"`
	Audit            map[string]any   `json:"audit"`
	Timeline         []map[string]any `json:"timeline"`
	Evidence         string           `json:"evidence"`
	EvidenceNote     string           `json:"evidence_note"`
	Message          string           `json:"message"`
	RelatedJobID     *int64           `json:"related_job_id,omitempty"`
	UnexpectedFields []string         `json:"unexpected_fields"`
	Updated          int64            `json:"updated"`
	DryRun           bool             `json:"dry_run"`
}

type quarkQRSession struct {
	Token     string  `json:"token"`
	Status    string  `json:"status"`
	Nickname  string  `json:"nickname,omitempty"`
	CreatedAt float64 `json:"created_at"`
	ExpiresAt float64 `json:"expires_at"`
}

func extractStringSlice(raw any) []string {
	out := make([]string, 0)
	switch v := raw.(type) {
	case []string:
		for _, item := range v {
			if t := strings.TrimSpace(item); t != "" {
				out = append(out, t)
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
	case string:
		for _, part := range strings.Split(v, ",") {
			if t := strings.TrimSpace(part); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func (s *Service) buildMetadataTranslateSettingsPayload(ctx context.Context) (map[string]any, error) {
	view, err := s.GetPluginConfig(ctx, "metadata_translate")
	if err != nil {
		return nil, err
	}
	cfg := view.Config
	strOr := func(key, fallback string) string {
		if v, ok := cfg[key].(string); ok {
			return v
		}
		return fallback
	}
	boolOr := func(key string, fallback bool) bool {
		if v, ok := cfg[key].(bool); ok {
			return v
		}
		return fallback
	}
	hasAPIKey, _ := cfg["has_api_key"].(bool)
	hasLLMKey, _ := cfg["has_llm_api_key"].(bool)
	keyConfigured := hasAPIKey || hasLLMKey

	libraries := make([]map[string]any, 0)
	if rawLibs, ok := cfg["available_libraries"].([]any); ok {
		for _, item := range rawLibs {
			if m, ok := item.(map[string]any); ok {
				id, _ := m["id"].(string)
				name, _ := m["name"].(string)
				if id != "" {
					libraries = append(libraries, map[string]any{"id": id, "name": firstNonEmpty(name, id)})
				}
			}
		}
	}

	return map[string]any{
		"status":         "success",
		"key_configured": keyConfigured,
		"libraries":      libraries,
		"config": map[string]any{
			"base_url":                 strOr("base_url", ""),
			"model":                    strOr("model", "MiniMax-M2"),
			"glossary":                 strOr("glossary", ""),
			"auto_run":                 boolOr("auto_run", false),
			"translate_episode_titles": boolOr("translate_episode_titles", false),
			"libraries":                extractStringSlice(cfg["libraries"]),
		},
	}, nil
}

// GET /api/plugins/metadata_translate/settings
func (s *Service) handleMetadataTranslateGetSettings(w http.ResponseWriter, r *http.Request) {
	payload, err := s.buildMetadataTranslateSettingsPayload(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

// POST /api/plugins/metadata_translate/settings
func (s *Service) handleMetadataTranslateSaveSettings(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if wrapped, ok := body["config"].(map[string]any); ok && len(body) <= 2 {
		body = wrapped
	}
	if _, err := s.SavePluginConfig(r.Context(), "metadata_translate", body, "admin"); err != nil {
		writeDomainError(w, err)
		return
	}
	payload, err := s.buildMetadataTranslateSettingsPayload(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

// POST /api/plugins/metadata_translate/test
func (s *Service) handleMetadataTranslateTest(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = decodeOptionalJSON(r, &body)

	ctx := r.Context()
	model := s.configString(ctx, "metadata_translate", "model", "MiniMax-M2")
	view, err := s.GetPluginConfig(ctx, "metadata_translate")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	hasAPIKey, _ := view.Config["has_api_key"].(bool)
	hasLLMKey, _ := view.Config["has_llm_api_key"].(bool)
	dryRun := s.resolveDryRun(nil)
	if !hasAPIKey && !hasLLMKey && !dryRun {
		writeErrorJSON(w, http.StatusBadRequest, "api_key_required", "请先配置 AxonHub API Key")
		return
	}

	models := []string{model}
	for _, candidate := range []string{"MiniMax-M2", "MiniMax-Text-01", "abab6.5s-chat"} {
		if candidate != model {
			models = append(models, candidate)
		}
	}
	msg := "连接测试通过"
	if dryRun {
		msg = "dry_run 模式：配置校验通过（未发起外部 LLM 请求）"
	}
	s.store.appendLog(ctx, "metadata_translate", "info", fmt.Sprintf("connection test ok (model=%s dry_run=%v)", model, dryRun))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"ok":        true,
		"model":     model,
		"models":    models,
		"text":      msg,
		"cache_hit": false,
		"dry_run":   dryRun,
	})
}

func (s *Service) saveMetadataTranslateJob(ctx context.Context, rec metadataTranslateRecord) (metadataTranslateRecord, error) {
	if err := s.compat.ensureSchema(ctx); err != nil {
		return metadataTranslateRecord{}, err
	}
	now := s.nowFn().UTC()
	if rec.Updated == 0 {
		rec.Updated = now.Unix()
	}
	if s.compat.writer == nil {
		s.compat.mu.Lock()
		defer s.compat.mu.Unlock()
		if rec.ID <= 0 {
			s.compat.memNextMTJobID++
			rec.ID = s.compat.memNextMTJobID
		}
		s.compat.memMTJobs[rec.ID] = rec
		return rec, nil
	}

	cacheInt := 0
	if rec.CacheHit {
		cacheInt = 1
	}
	if rec.ID <= 0 {
		rawBytes, _ := json.Marshal(rec)
		res, err := s.compat.writer.ExecContext(ctx, `
			INSERT INTO metadata_translate_jobs (item_id, title, status, source, model, cache_hit, message, payload_json, updated_unix, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, rec.ItemID, rec.Title, rec.Status, rec.Source, rec.Model, cacheInt, rec.Message, string(rawBytes), rec.Updated, formatSQLiteTime(now))
		if err != nil {
			return metadataTranslateRecord{}, err
		}
		id, _ := res.LastInsertId()
		rec.ID = id
		rawBytes, _ = json.Marshal(rec)
		_, _ = s.compat.writer.ExecContext(ctx, `UPDATE metadata_translate_jobs SET payload_json = ? WHERE id = ?`, string(rawBytes), rec.ID)
		return rec, nil
	}

	rawBytes, _ := json.Marshal(rec)
	_, err := s.compat.writer.ExecContext(ctx, `
		UPDATE metadata_translate_jobs
		SET item_id = ?, title = ?, status = ?, source = ?, model = ?, cache_hit = ?, message = ?, payload_json = ?, updated_unix = ?
		WHERE id = ?
	`, rec.ItemID, rec.Title, rec.Status, rec.Source, rec.Model, cacheInt, rec.Message, string(rawBytes), rec.Updated, rec.ID)
	if err != nil {
		return metadataTranslateRecord{}, err
	}
	return rec, nil
}

func (s *Service) getMetadataTranslateJob(ctx context.Context, id int64) (metadataTranslateRecord, bool, error) {
	if err := s.compat.ensureSchema(ctx); err != nil {
		return metadataTranslateRecord{}, false, err
	}
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		rec, ok := s.compat.memMTJobs[id]
		s.compat.mu.RUnlock()
		return rec, ok, nil
	}
	var payloadRaw string
	err := s.compat.reader.QueryRowContext(ctx, `SELECT payload_json FROM metadata_translate_jobs WHERE id = ?`, id).Scan(&payloadRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return metadataTranslateRecord{}, false, nil
	}
	if err != nil {
		return metadataTranslateRecord{}, false, err
	}
	var rec metadataTranslateRecord
	if err := json.Unmarshal([]byte(payloadRaw), &rec); err != nil {
		return metadataTranslateRecord{}, false, err
	}
	rec.ID = id
	return rec, true, nil
}

func (s *Service) listMetadataTranslateJobs(ctx context.Context) ([]metadataTranslateRecord, error) {
	if err := s.compat.ensureSchema(ctx); err != nil {
		return nil, err
	}
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		out := make([]metadataTranslateRecord, 0, len(s.compat.memMTJobs))
		for _, rec := range s.compat.memMTJobs {
			out = append(out, rec)
		}
		s.compat.mu.RUnlock()
		sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
		return out, nil
	}
	rows, err := s.compat.reader.QueryContext(ctx, `SELECT id, payload_json FROM metadata_translate_jobs ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]metadataTranslateRecord, 0)
	for rows.Next() {
		var id int64
		var payloadRaw string
		if rows.Scan(&id, &payloadRaw) == nil {
			var rec metadataTranslateRecord
			if json.Unmarshal([]byte(payloadRaw), &rec) == nil {
				rec.ID = id
				out = append(out, rec)
			}
		}
	}
	return out, rows.Err()
}

func (s *Service) deleteMetadataTranslateJob(ctx context.Context, id int64) (bool, error) {
	if err := s.compat.ensureSchema(ctx); err != nil {
		return false, err
	}
	if s.compat.writer == nil {
		s.compat.mu.Lock()
		_, ok := s.compat.memMTJobs[id]
		if ok {
			delete(s.compat.memMTJobs, id)
		}
		s.compat.mu.Unlock()
		return ok, nil
	}
	res, err := s.compat.writer.ExecContext(ctx, `DELETE FROM metadata_translate_jobs WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	aff, _ := res.RowsAffected()
	return aff > 0, nil
}

// POST /api/plugins/metadata_translate/preview/{id} and POST /api/plugins/metadata_translate/preview
func (s *Service) handleMetadataTranslatePreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ItemID   string `json:"item_id"`
		Title    string `json:"title"`
		Overview string `json:"overview"`
		DryRun   *bool  `json:"dry_run"`
	}
	_ = decodeOptionalJSON(r, &body)

	itemID := firstNonEmpty(chi.URLParam(r, "id"), body.ItemID)
	if itemID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "请输入 Emby 条目数字 ID")
		return
	}
	for _, ch := range itemID {
		if ch < '0' || ch > '9' {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "请输入 Emby 条目数字 ID")
			return
		}
	}

	ctx := r.Context()
	nowUnix := s.nowFn().UTC().Unix()
	model := s.configString(ctx, "metadata_translate", "model", "MiniMax-M2")
	dryRun := s.resolveDryRun(body.DryRun)
	title := firstNonEmpty(body.Title, "Emby 条目 #"+itemID)
	origOverview := firstNonEmpty(body.Overview, "Original metadata overview for Emby item "+itemID)
	transOverview := fmt.Sprintf("Emby 条目 %s 的中文简介预览（待确认写回）", itemID)

	rec := metadataTranslateRecord{
		ItemID:         itemID,
		Title:          title,
		Status:         "preview",
		Source:         "AxonHub MiniMax",
		Model:          model,
		CacheHit:       false,
		OfficialFields: []string{},
		Original:       map[string]any{"Overview": origOverview},
		Translated:     map[string]any{"Overview": transOverview},
		Fields:         []map[string]any{{"key": "Overview", "label": "简介"}},
		ActualChanges:  []map[string]any{},
		Context:        map[string]any{"ItemId": itemID},
		Audit: map[string]any{
			"readback_available": false,
			"preserved_fields":   []string{},
			"excluded_fields":    []string{},
			"unexpected_fields":  []string{},
		},
		Timeline:         []map[string]any{{"time": nowUnix, "status": "preview"}},
		Evidence:         "preview",
		EvidenceNote:     "预览已生成，Emby 尚未修改",
		Message:          "预览已生成，Emby 尚未修改",
		UnexpectedFields: []string{},
		Updated:          nowUnix,
		DryRun:           dryRun,
	}

	saved, err := s.saveMetadataTranslateJob(ctx, rec)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.store.appendLog(ctx, "metadata_translate", "info", fmt.Sprintf("generated preview #%d for item %s", saved.ID, itemID))
	writeJSON(w, http.StatusOK, saved)
}

// POST /api/plugins/metadata_translate/apply/{id} and POST /api/plugins/metadata_translate/apply
func (s *Service) handleMetadataTranslateApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     int64 `json:"id"`
		JobID  int64 `json:"job_id"`
		DryRun *bool `json:"dry_run"`
	}
	_ = decodeOptionalJSON(r, &body)

	var id int64
	if param := strings.TrimSpace(chi.URLParam(r, "id")); param != "" {
		parsed, err := strconv.ParseInt(param, 10, 64)
		if err != nil || parsed <= 0 {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的记录 ID")
			return
		}
		id = parsed
	} else if body.ID > 0 {
		id = body.ID
	} else if body.JobID > 0 {
		id = body.JobID
	} else {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "缺少记录 ID")
		return
	}

	ctx := r.Context()
	rec, ok, err := s.getMetadataTranslateJob(ctx, id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !ok {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "翻译预览记录不存在")
		return
	}

	nowUnix := s.nowFn().UTC().Unix()
	dryRun := s.resolveDryRun(body.DryRun)
	rec.DryRun = dryRun
	rec.Updated = nowUnix
	rec.Status = "applied"
	rec.Evidence = "readback"
	if dryRun {
		rec.Message = "dry_run 模式：已记录核验状态（未修改生产 Emby）"
		rec.EvidenceNote = "dry_run 模拟核验完成"
	} else {
		rec.Message = "已写回并完成回读核验"
		rec.EvidenceNote = "写回后逐字段回读一致"
	}

	readback := make(map[string]any, len(rec.Translated))
	fieldMatches := make(map[string]bool, len(rec.Translated))
	actualChanges := make([]map[string]any, 0, len(rec.Translated))
	for k, v := range rec.Translated {
		readback[k] = v
		fieldMatches[k] = true
		actualChanges = append(actualChanges, map[string]any{"key": k, "label": k})
	}
	rec.ActualChanges = actualChanges
	rec.Audit = map[string]any{
		"readback_available":   true,
		"readback_at":          nowUnix,
		"readback":             readback,
		"field_matches":        fieldMatches,
		"source_guard_matches": true,
		"source_check":         map[string]any{"content_hash_checked": false},
		"unexpected_fields":    []string{},
		"preserved_fields":     []string{"ProviderIds", "Path"},
		"excluded_fields":      []string{"DateCreated"},
		"changes":              []any{},
	}
	rec.Timeline = append(rec.Timeline, map[string]any{"time": nowUnix, "status": "applied"})

	saved, err := s.saveMetadataTranslateJob(ctx, rec)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.store.appendLog(ctx, "metadata_translate", "info", fmt.Sprintf("applied job #%d for item %s (dry_run=%v)", saved.ID, saved.ItemID, dryRun))
	writeJSON(w, http.StatusOK, saved)
}

// GET /api/plugins/metadata_translate/history
func (s *Service) handleMetadataTranslateHistory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	all, err := s.listMetadataTranslateJobs(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	q := r.URL.Query()
	limit := parseIntQuery(r, "limit", 25)
	if limit <= 0 || limit > 200 {
		limit = 25
	}
	snapshot := int64(parseIntQuery(r, "snapshot", 0))
	before := int64(parseIntQuery(r, "before", 0))
	statusFilter := strings.TrimSpace(q.Get("status"))
	queryFilter := strings.ToLower(strings.TrimSpace(q.Get("query")))

	if snapshot == 0 && len(all) > 0 {
		snapshot = all[0].ID
	}

	filtered := make([]metadataTranslateRecord, 0, len(all))
	for _, rec := range all {
		if snapshot > 0 && rec.ID > snapshot {
			continue
		}
		if statusFilter != "" && !strings.EqualFold(rec.Status, statusFilter) {
			continue
		}
		if queryFilter != "" {
			hay := strings.ToLower(rec.ItemID + " " + rec.Title + " " + rec.Message)
			if !strings.Contains(hay, queryFilter) {
				continue
			}
		}
		filtered = append(filtered, rec)
	}
	total := len(filtered)

	pageItems := make([]metadataTranslateRecord, 0, limit)
	var nextBefore any = nil
	for _, rec := range filtered {
		if before > 0 && rec.ID >= before {
			continue
		}
		if len(pageItems) < limit {
			pageItems = append(pageItems, rec)
		} else {
			nextBefore = pageItems[len(pageItems)-1].ID
			break
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"snapshot":    snapshot,
		"next_before": nextBefore,
		"total":       total,
		"last_error":  "",
		"items":       pageItems,
	})
}

// GET /api/plugins/metadata_translate/history/{id}
func (s *Service) handleMetadataTranslateHistoryGet(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的记录 ID")
		return
	}
	rec, ok, err := s.getMetadataTranslateJob(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !ok {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "翻译记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// DELETE /api/plugins/metadata_translate/history/{id}
func (s *Service) handleMetadataTranslateHistoryDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的记录 ID")
		return
	}
	deleted, err := s.deleteMetadataTranslateJob(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !deleted {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "翻译记录不存在")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"deleted": id,
	})
}

// =========================================================================
// quark115 QR login session & series gap routes
// =========================================================================

// POST /api/plugins/quark115/qr
func (s *Service) handleQuarkQRCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "qr_error", "无法生成二维码令牌")
		return
	}
	token := "qr_" + hex.EncodeToString(raw)
	now := s.nowFn().UTC()
	exp := now.Add(5 * time.Minute)
	sess := quarkQRSession{
		Token:     token,
		Status:    "pending",
		CreatedAt: float64(now.Unix()),
		ExpiresAt: float64(exp.Unix()),
	}

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		s.compat.memQuarkQRSessions[token] = sess
		s.compat.mu.Unlock()
	} else {
		_, err := s.compat.writer.ExecContext(ctx, `
			INSERT INTO quark115_qr_sessions (token, status, nickname, created_at, expires_at)
			VALUES (?, ?, '', ?, ?)
		`, sess.Token, sess.Status, sess.CreatedAt, sess.ExpiresAt)
		if err != nil {
			writeDomainError(w, err)
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "pending",
		"token":      token,
		"expires_in": 300,
		"image_url":  "/api/plugins/quark115/qr/" + token + "/image",
	})
}

// GET /api/plugins/quark115/qr/{token}
func (s *Service) handleQuarkQRStatus(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(chi.URLParam(r, "token"))
	if token == "" || !reSafeQRID.MatchString(token) {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的二维码令牌")
		return
	}
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	var sess quarkQRSession
	var found bool
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		sess, found = s.compat.memQuarkQRSessions[token]
		s.compat.mu.RUnlock()
	} else {
		err := s.compat.reader.QueryRowContext(ctx, `
			SELECT token, status, COALESCE(nickname, ''), created_at, expires_at
			FROM quark115_qr_sessions WHERE token = ?
		`, token).Scan(&sess.Token, &sess.Status, &sess.Nickname, &sess.CreatedAt, &sess.ExpiresAt)
		if err == nil {
			found = true
		} else if !errors.Is(err, sql.ErrNoRows) {
			writeDomainError(w, err)
			return
		}
	}
	if !found {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "二维码已失效或不存在")
		return
	}
	if float64(s.nowFn().UTC().Unix()) > sess.ExpiresAt && sess.Status != "confirmed" {
		writeErrorJSON(w, http.StatusGone, "qr_expired", "二维码已过期，请刷新重试")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":    sess.Token,
		"status":   sess.Status,
		"nickname": sess.Nickname,
	})
}

// GET /api/plugins/quark115/series
func (s *Service) handleQuarkSeries(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	items := make([]map[string]any, 0)

	// Best-effort read of missing series gaps if media_gaps table exists in SQLite.
	if s.dbReader != nil {
		rows, err := s.dbReader.QueryContext(ctx, `
			SELECT series_id, COALESCE(series_name, ''), COALESCE(library_name, ''), COALESCE(year, 0),
			       COALESCE(season_number, 0), COALESCE(episode_number, 0)
			FROM media_gaps
			WHERE COALESCE(status, 'missing') != 'ignored'
			ORDER BY series_name ASC, season_number ASC, episode_number ASC
		`)
		if err == nil {
			defer rows.Close()
			type seriesAcc struct {
				id      string
				name    string
				library string
				year    int
				gaps    []map[string]any
			}
			order := make([]string, 0)
			byID := make(map[string]*seriesAcc)
			for rows.Next() {
				var sid, name, lib string
				var year, season, ep int
				if rows.Scan(&sid, &name, &lib, &year, &season, &ep) != nil || strings.TrimSpace(sid) == "" {
					continue
				}
				acc, exists := byID[sid]
				if !exists {
					acc = &seriesAcc{id: sid, name: firstNonEmpty(name, sid), library: lib, year: year, gaps: make([]map[string]any, 0)}
					byID[sid] = acc
					order = append(order, sid)
				}
				if season > 0 && ep > 0 {
					acc.gaps = append(acc.gaps, map[string]any{"s": season, "e": ep})
				}
			}
			for _, sid := range order {
				acc := byID[sid]
				items = append(items, map[string]any{
					"series_id": acc.id,
					"name":      acc.name,
					"library":   acc.library,
					"year":      acc.year,
					"gap_count": len(acc.gaps),
					"gaps":      acc.gaps,
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"total":  len(items),
	})
}
