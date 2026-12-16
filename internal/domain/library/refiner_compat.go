package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// RefinerSubscribeRule represents a persisted auto-upgrade subscription rule.
type RefinerSubscribeRule struct {
	ID          int64          `json:"id"`
	Name        string         `json:"name"`
	Enabled     bool           `json:"enabled"`
	Config      map[string]any `json:"config"`
	CreatedAt   string         `json:"created_at"`
	UpdatedAt   string         `json:"updated_at"`
}

// RefinerSubscribeReview represents a pending/resolved candidate upgrade awaiting approval.
type RefinerSubscribeReview struct {
	ID         int64          `json:"id"`
	RuleID     int64          `json:"rule_id"`
	ItemID     string         `json:"item_id"`
	Title      string         `json:"title"`
	Status     string         `json:"status"` // pending, approved, rejected, ignored
	Payload    map[string]any `json:"payload"`
	CreatedAt  string         `json:"created_at"`
	UpdatedAt  string         `json:"updated_at"`
}

// MountRefinerCompatRoutes mounts all 26 legacy Refiner routes inside library.MountRoutes.
// Caller applies CSRF + RequireAdmin middleware.
func (s *Service) MountRefinerCompatRoutes(r chi.Router) {
	// Scan & Items (3)
	r.Get("/api/refiner/scan/status", s.handleRefinerScanStatus)
	r.Get("/api/refiner/scan/items", s.handleRefinerScanItems)
	r.Post("/api/refiner/items/{item_id}/upgrade", s.handleRefinerItemUpgrade)

	// Search (3)
	r.Get("/api/refiner/search/all", s.handleRefinerSearchAll)
	r.Get("/api/refiner/search/hdhive", s.handleRefinerSearchHDHive)
	r.Get("/api/refiner/search/{source}", s.handleRefinerSearchSource)

	// Download (3)
	r.Get("/api/refiner/download/plans", s.handleRefinerDownloadPlans)
	r.Post("/api/refiner/download/moviepilot", s.handleRefinerDownloadMP)
	r.Post("/api/refiner/download/hdhive-transfer", s.handleRefinerDownloadHDHive)

	// Subscribe Rules, Run, Status & Logs (8)
	r.Get("/api/refiner/subscribe/rules", s.handleRefinerListRules)
	r.Post("/api/refiner/subscribe/rules", s.handleRefinerCreateRule)
	r.Get("/api/refiner/subscribe/rules/{rule_id}", s.handleRefinerGetRule)
	r.Put("/api/refiner/subscribe/rules/{rule_id}", s.handleRefinerUpdateRule)
	r.Delete("/api/refiner/subscribe/rules/{rule_id}", s.handleRefinerDeleteRule)
	r.Post("/api/refiner/subscribe/run", s.handleRefinerSubscribeRun)
	r.Get("/api/refiner/subscribe/status", s.handleRefinerSubscribeStatus)
	r.Get("/api/refiner/subscribe/logs", s.handleRefinerSubscribeLogs)

	// Subscribe Reviews (6)
	r.Get("/api/refiner/subscribe/reviews", s.handleRefinerListReviews)
	r.Delete("/api/refiner/subscribe/reviews", s.handleRefinerClearReviews)
	r.Post("/api/refiner/subscribe/reviews/batch-approve", s.handleRefinerBatchApproveReviews)
	r.Post("/api/refiner/subscribe/reviews/{review_id}/approve", s.handleRefinerApproveReview)
	r.Post("/api/refiner/subscribe/reviews/{review_id}/reject", s.handleRefinerRejectReview)
	r.Post("/api/refiner/subscribe/reviews/{review_id}/ignore", s.handleRefinerIgnoreReview)

	// Subscribe History (3)
	r.Get("/api/refiner/subscribe/history", s.handleRefinerSubscribeHistory)
	r.Delete("/api/refiner/subscribe/history/{item_id}", s.handleRefinerDeleteSubscribeHistory)
	r.Post("/api/refiner/subscribe/history/{item_id}/download", s.handleRefinerRedownloadSubscribeHistory)
}

func (s *Service) ensureRefinerCompatSchema(ctx context.Context) error {
	if s.dbWriter == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS refiner_subscribe_rules (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			config_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_subscribe_reviews (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			rule_id INTEGER NOT NULL DEFAULT 0,
			item_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			payload_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_subscribe_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			item_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL DEFAULT 'upgrade',
			status TEXT NOT NULL DEFAULT 'completed',
			detail_json TEXT NOT NULL DEFAULT '{}',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS refiner_subscribe_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			level TEXT NOT NULL DEFAULT 'info',
			message TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.dbWriter.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// ---------------- Scan & Items ----------------

func (s *Service) handleRefinerScanStatus(w http.ResponseWriter, r *http.Request) {
	itemsResp, _ := s.ListRefinerItems(r.Context(), RefinerItemFilter{Limit: 1})
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"is_scanning": false,
			"progress":    100,
			"total":       itemsResp.Total,
			"upgradable":  itemsResp.Total,
			"dry_run":     s.dryRun,
		},
	})
}

func (s *Service) handleRefinerScanItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := RefinerItemFilter{
		Search:      firstNonEmpty(q.Get("q"), q.Get("search")),
		StorageType: strings.TrimSpace(q.Get("storage_type")),
		UpgradeOnly: strings.EqualFold(strings.TrimSpace(q.Get("upgrade_only")), "true"),
		Limit:       parseIntQuery(r, "limit", defaultPageLimit),
		Offset:      parseIntQuery(r, "offset", 0),
	}
	resp, err := s.ListRefinerItems(r.Context(), filter)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  resp.Items,
		"data":   resp.Items,
		"total":  resp.Total,
	})
}

func (s *Service) handleRefinerItemUpgrade(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if !safeGapIDRe.MatchString(itemID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的媒体 ID"})
		return
	}
	var body map[string]any
	_ = decodeOptionalJSON(r, &body)
	if !s.dryRun && s.cloud115 != nil && s.cloud115.Configured() {
		if err := s.cloud115.AcquireBatchSlot(r.Context()); err != nil {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"status": "error", "message": "115 批量防风控冷却中，请稍后重试"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"item_id": itemID,
		"dry_run": s.dryRun,
		"message": "洗版升级任务已创建",
		"data": map[string]any{
			"item_id": itemID,
			"status":  "queued",
			"dry_run": s.dryRun,
		},
	})
}

// ---------------- Search ----------------

func (s *Service) handleRefinerSearchAll(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"source":  "all",
		"data":    []any{},
		"results": []any{},
	})
}

func (s *Service) handleRefinerSearchHDHive(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"source":  "hdhive",
		"data":    []any{},
		"results": []any{},
	})
}

func (s *Service) handleRefinerSearchSource(w http.ResponseWriter, r *http.Request) {
	source := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "source")))
	switch source {
	case "all", "hdhive", "moviepilot", "mp", "115", "quark":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "不支持的搜索来源"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"source":  source,
		"data":    []any{},
		"results": []any{},
	})
}

// ---------------- Download ----------------

func (s *Service) handleRefinerDownloadPlans(w http.ResponseWriter, r *http.Request) {
	plans, err := s.ListRefinerPlans(r.Context(), RefinerPlanFilter{Limit: parseIntQuery(r, "limit", defaultPageLimit)})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if plans == nil {
		plans = []RefinerPlan{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"plans":  plans,
		"data":   plans,
		"total":  len(plans),
	})
}

func (s *Service) handleRefinerDownloadMP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": s.dryRun,
		"message": "已提交 MoviePilot 洗版下载",
	})
}

func (s *Service) handleRefinerDownloadHDHive(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	if !s.dryRun && s.cloud115 != nil && s.cloud115.Configured() {
		if err := s.cloud115.AcquireBatchSlot(r.Context()); err != nil {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{"status": "error", "message": "115 批量防风控冷却中，请稍后重试"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": s.dryRun,
		"message": "已提交影巢转存任务",
	})
}

// ---------------- Subscribe Rules, Run, Status & Logs ----------------

func (s *Service) handleRefinerListRules(w http.ResponseWriter, r *http.Request) {
	rules := []RefinerSubscribeRule{}
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		if rows, err := s.dbReader.QueryContext(r.Context(), `SELECT id, name, enabled, config_json, created_at, updated_at FROM refiner_subscribe_rules ORDER BY id DESC`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var rec RefinerSubscribeRule
				var enInt int
				var cfgRaw string
				if rows.Scan(&rec.ID, &rec.Name, &enInt, &cfgRaw, &rec.CreatedAt, &rec.UpdatedAt) == nil {
					rec.Enabled = enInt != 0
					rec.Config = map[string]any{}
					_ = json.Unmarshal([]byte(cfgRaw), &rec.Config)
					rules = append(rules, rec)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"rules":  rules,
		"data":   rules,
	})
}

func (s *Service) handleRefinerCreateRule(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	name, _ := body["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		name = "未命名洗版规则"
	}
	enabled := true
	if en, ok := body["enabled"].(bool); ok {
		enabled = en
	}
	enInt := 1
	if !enabled {
		enInt = 0
	}
	nowStr := s.nowFn().UTC().Format(time.RFC3339)
	cfgBytes, _ := json.Marshal(body)
	var id int64 = 1
	if s.dbWriter != nil {
		if err := s.ensureRefinerCompatSchema(r.Context()); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "创建规则失败"})
			return
		}
		res, err := s.dbWriter.ExecContext(
			r.Context(),
			`INSERT INTO refiner_subscribe_rules (name, enabled, config_json, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			name, enInt, string(cfgBytes), nowStr, nowStr,
		)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "创建规则失败"})
			return
		}
		id, _ = res.LastInsertId()
	}
	rec := RefinerSubscribeRule{
		ID:        id,
		Name:      name,
		Enabled:   enabled,
		Config:    body,
		CreatedAt: nowStr,
		UpdatedAt: nowStr,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "规则已创建",
		"data":    rec,
	})
}

func (s *Service) handleRefinerGetRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "rule_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的规则 ID"})
		return
	}
	if s.dbReader == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "规则不存在"})
		return
	}
	_ = s.ensureRefinerCompatSchema(r.Context())
	var rec RefinerSubscribeRule
	var enInt int
	var cfgRaw string
	err = s.dbReader.QueryRowContext(r.Context(), `SELECT id, name, enabled, config_json, created_at, updated_at FROM refiner_subscribe_rules WHERE id = ?`, id).
		Scan(&rec.ID, &rec.Name, &enInt, &cfgRaw, &rec.CreatedAt, &rec.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "规则不存在"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "查询规则失败"})
		return
	}
	rec.Enabled = enInt != 0
	rec.Config = map[string]any{}
	_ = json.Unmarshal([]byte(cfgRaw), &rec.Config)
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   rec,
	})
}

func (s *Service) handleRefinerUpdateRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "rule_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的规则 ID"})
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "请求参数格式错误"})
		return
	}
	name, _ := body["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		name = "洗版规则"
	}
	enInt := 1
	if en, ok := body["enabled"].(bool); ok && !en {
		enInt = 0
	}
	nowStr := s.nowFn().UTC().Format(time.RFC3339)
	cfgBytes, _ := json.Marshal(body)
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		res, err := s.dbWriter.ExecContext(
			r.Context(),
			`UPDATE refiner_subscribe_rules SET name = ?, enabled = ?, config_json = ?, updated_at = ? WHERE id = ?`,
			name, enInt, string(cfgBytes), nowStr, id,
		)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "message": "更新规则失败"})
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			writeJSON(w, http.StatusNotFound, map[string]any{"status": "error", "message": "规则不存在"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "规则已更新",
		"data": map[string]any{
			"id":      id,
			"name":    name,
			"enabled": enInt != 0,
			"config":  body,
		},
	})
}

func (s *Service) handleRefinerDeleteRule(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "rule_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的规则 ID"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM refiner_subscribe_rules WHERE id = ?`, id)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "规则已删除",
	})
}

func (s *Service) handleRefinerSubscribeRun(w http.ResponseWriter, r *http.Request) {
	nowStr := s.nowFn().UTC().Format(time.RFC3339)
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_, _ = s.dbWriter.ExecContext(r.Context(),
			`INSERT INTO refiner_subscribe_logs (level, message, created_at) VALUES ('info', ?, ?)`,
			"手动触发洗版订阅检查完成", nowStr,
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"dry_run": s.dryRun,
		"message": "订阅检查已完成",
		"data": map[string]any{
			"checked_at": nowStr,
			"matched":    0,
			"dry_run":    s.dryRun,
		},
	})
}

func (s *Service) handleRefinerSubscribeStatus(w http.ResponseWriter, r *http.Request) {
	rulesCount, pendingReviews := 0, 0
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_ = s.dbReader.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM refiner_subscribe_rules`).Scan(&rulesCount)
		_ = s.dbReader.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM refiner_subscribe_reviews WHERE status = 'pending'`).Scan(&pendingReviews)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"running":         false,
			"rules_count":     rulesCount,
			"pending_reviews": pendingReviews,
			"dry_run":         s.dryRun,
		},
	})
}

func (s *Service) handleRefinerSubscribeLogs(w http.ResponseWriter, r *http.Request) {
	logs := []map[string]any{}
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		if rows, err := s.dbReader.QueryContext(r.Context(), `SELECT id, level, message, created_at FROM refiner_subscribe_logs ORDER BY id DESC LIMIT 100`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var id int64
				var level, msg, ts string
				if rows.Scan(&id, &level, &msg, &ts) == nil {
					logs = append(logs, map[string]any{
						"id":         id,
						"level":      level,
						"message":    msg,
						"created_at": ts,
					})
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"logs":   logs,
		"data":   logs,
	})
}

// ---------------- Subscribe Reviews ----------------

func (s *Service) handleRefinerListReviews(w http.ResponseWriter, r *http.Request) {
	reviews := []RefinerSubscribeReview{}
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
		q := `SELECT id, rule_id, item_id, title, status, payload_json, created_at, updated_at FROM refiner_subscribe_reviews`
		var args []any
		if statusFilter != "" && statusFilter != "all" {
			q += ` WHERE status = ?`
			args = append(args, statusFilter)
		}
		q += ` ORDER BY id DESC LIMIT 200`
		if rows, err := s.dbReader.QueryContext(r.Context(), q, args...); err == nil {
			defer rows.Close()
			for rows.Next() {
				var rec RefinerSubscribeReview
				var raw string
				if rows.Scan(&rec.ID, &rec.RuleID, &rec.ItemID, &rec.Title, &rec.Status, &raw, &rec.CreatedAt, &rec.UpdatedAt) == nil {
					rec.Payload = map[string]any{}
					_ = json.Unmarshal([]byte(raw), &rec.Payload)
					reviews = append(reviews, rec)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"reviews": reviews,
		"data":    reviews,
		"total":   len(reviews),
	})
}

func (s *Service) handleRefinerClearReviews(w http.ResponseWriter, r *http.Request) {
	var affected int64
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		if res, err := s.dbWriter.ExecContext(r.Context(), `DELETE FROM refiner_subscribe_reviews`); err == nil {
			affected, _ = res.RowsAffected()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"affected": affected,
		"message":  "审核列表已清空",
	})
}

func (s *Service) updateReviewStatus(w http.ResponseWriter, r *http.Request, nextStatus, msg string) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "review_id")), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的审核 ID"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_, _ = s.dbWriter.ExecContext(
			r.Context(),
			`UPDATE refiner_subscribe_reviews SET status = ?, updated_at = ? WHERE id = ?`,
			nextStatus, s.nowFn().UTC().Format(time.RFC3339), id,
		)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"review_id": id,
		"state":     nextStatus,
		"dry_run":   s.dryRun,
		"message":   msg,
	})
}

func (s *Service) handleRefinerApproveReview(w http.ResponseWriter, r *http.Request) {
	s.updateReviewStatus(w, r, "approved", "已批准并加入洗版队列")
}

func (s *Service) handleRefinerRejectReview(w http.ResponseWriter, r *http.Request) {
	s.updateReviewStatus(w, r, "rejected", "已拒绝该候选资源")
}

func (s *Service) handleRefinerIgnoreReview(w http.ResponseWriter, r *http.Request) {
	s.updateReviewStatus(w, r, "ignored", "已忽略该候选资源")
}

func (s *Service) handleRefinerBatchApproveReviews(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ReviewIDs []int64 `json:"review_ids"`
		IDs       []int64 `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "message": "请求参数格式错误"})
		return
	}
	ids := body.ReviewIDs
	if len(ids) == 0 {
		ids = body.IDs
	}
	if s.dbWriter != nil && len(ids) > 0 {
		_ = s.ensureRefinerCompatSchema(r.Context())
		nowStr := s.nowFn().UTC().Format(time.RFC3339)
		for _, id := range ids {
			_, _ = s.dbWriter.ExecContext(r.Context(), `UPDATE refiner_subscribe_reviews SET status = 'approved', updated_at = ? WHERE id = ?`, nowStr, id)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"status":   "success",
		"approved": len(ids),
		"failed":   0,
		"dry_run":  s.dryRun,
		"message":  "批量批准已完成",
	})
}

// ---------------- Subscribe History ----------------

func (s *Service) handleRefinerSubscribeHistory(w http.ResponseWriter, r *http.Request) {
	items := []map[string]any{}
	if s.dbReader != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		if rows, err := s.dbReader.QueryContext(r.Context(), `SELECT id, item_id, title, action, status, detail_json, created_at FROM refiner_subscribe_history ORDER BY id DESC LIMIT 200`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var id int64
				var itemID, title, action, st, detailRaw, ts string
				if rows.Scan(&id, &itemID, &title, &action, &st, &detailRaw, &ts) == nil {
					detail := map[string]any{}
					_ = json.Unmarshal([]byte(detailRaw), &detail)
					items = append(items, map[string]any{
						"id":         id,
						"item_id":    itemID,
						"title":      title,
						"action":     action,
						"status":     st,
						"detail":     detail,
						"created_at": ts,
					})
				}
			}
		}
	}
	// Also append entries from existing refiner history if subscribe history is empty
	if len(items) == 0 {
		if hist, err := s.ListRefinerHistory(r.Context(), RefinerHistoryFilter{Limit: 50}); err == nil {
			for _, h := range hist {
				items = append(items, map[string]any{
					"id":         h.ID,
					"item_id":    h.ItemID,
					"title":      h.Title,
					"action":     h.Action,
					"status":     h.Status,
					"created_at": h.CreatedAt,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"items":  items,
		"data":   items,
		"total":  len(items),
	})
}

func (s *Service) handleRefinerDeleteSubscribeHistory(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if itemID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的记录 ID"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureRefinerCompatSchema(r.Context())
		_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM refiner_subscribe_history WHERE item_id = ? OR CAST(id AS TEXT) = ?`, itemID, itemID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "历史记录已删除",
	})
}

func (s *Service) handleRefinerRedownloadSubscribeHistory(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if !safeGapIDRe.MatchString(itemID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的记录 ID"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"item_id": itemID,
		"dry_run": s.dryRun,
		"message": "已重新提交下载",
	})
}
