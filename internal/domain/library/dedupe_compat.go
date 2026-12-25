package library

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

const maxDedupePreviewItems = 500

// MountDedupeCompatRoutes mounts the 7 legacy Dedupe routes (plus config) inside library.MountRoutes.
// Caller applies CSRF + RequireAdmin middleware.
func (s *Service) MountDedupeCompatRoutes(r chi.Router) {
	r.Get("/api/dedupe/libraries", s.handleDedupeLibraries)
	r.Get("/api/dedupe/status", s.handleDedupeStatus)
	r.Get("/api/dedupe/whitelist", s.handleDedupeWhitelist)
	r.Post("/api/dedupe/ignore", s.handleDedupeIgnore)
	r.Post("/api/dedupe/whitelist/remove", s.handleDedupeWhitelistRemove)
	r.Post("/api/dedupe/delete/preview", s.handleDedupeDeletePreview)
	r.Post("/api/dedupe/delete", s.handleDedupeDelete)
	r.Get("/api/dedupe/config", s.handleDedupeGetConfig)
	r.Post("/api/dedupe/config", s.handleDedupeSaveConfig)
}

func (s *Service) ensureDedupeCompatSchema(ctx context.Context) error {
	if s.dbWriter == nil {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS dedupe_whitelist (
			group_key TEXT PRIMARY KEY,
			title TEXT DEFAULT '',
			created_at TEXT DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS dedupe_config (
			key TEXT PRIMARY KEY,
			value TEXT DEFAULT '',
			updated_at TEXT DEFAULT CURRENT_TIMESTAMP
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.dbWriter.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) handleDedupeLibraries(w http.ResponseWriter, r *http.Request) {
	libs := []map[string]any{}
	if s.emby != nil && s.emby.Configured() {
		if vfs, err := s.emby.GetVirtualFolders(r.Context()); err == nil {
			pagedClient, hasPaged := s.emby.(EmbyPagedClient)
			totalCountCtx, totalCancel := context.WithTimeout(r.Context(), 6*time.Second)
			defer totalCancel()
			for _, vf := range vfs {
				itemCount := vf.ItemCount
				if itemCount < 0 {
					itemCount = 0
				}
				if itemCount == 0 && strings.TrimSpace(vf.ID) != "" && totalCountCtx.Err() == nil {
					countCtx, cancel := context.WithTimeout(totalCountCtx, 2*time.Second)
					q := EmbyItemQuery{
						ParentID:     vf.ID,
						IncludeTypes: []string{"Movie", "Episode"},
						Recursive:    true,
						Limit:        1,
					}
					if hasPaged {
						if items, total, cErr := pagedClient.ListItemsPage(countCtx, q); cErr == nil {
							if total > 0 {
								itemCount = total
							} else if len(items) > 0 {
								itemCount = len(items)
							}
						}
					} else if items, cErr := s.emby.ListItems(countCtx, q); cErr == nil {
						itemCount = len(items)
					}
					cancel()
				}
				libs = append(libs, map[string]any{
					"id":              vf.ID,
					"name":            vf.Name,
					"collection_type": vf.CollectionType,
					"item_count":      itemCount,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"data":    libs,
	})
}

func (s *Service) handleDedupeStatus(w http.ResponseWriter, r *http.Request) {
	st := s.GetDedupeScanStatus(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"data":    st,
	})
}

func (s *Service) handleDedupeWhitelist(w http.ResponseWriter, r *http.Request) {
	entries, err := s.store.ListDedupeWhitelistEntries(r.Context())
	if err != nil {
		entries = []DedupeWhitelistEntry{}
	}
	items := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		items = append(items, map[string]any{
			"group_key":  e.GroupKey,
			"title":      e.Title,
			"created_at": e.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"data":    items,
	})
}

func (s *Service) handleDedupeIgnore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Items []struct {
			GroupKey string `json:"group_key"`
			Title    string `json:"title"`
		} `json:"items"`
		GroupKey  string   `json:"group_key"`
		Title     string   `json:"title"`
		GroupKeys []string `json:"group_keys"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "请求参数格式错误"})
		return
	}

	entries := make([]DedupeWhitelistEntry, 0, len(body.Items)+len(body.GroupKeys)+1)
	for _, it := range body.Items {
		if gk := strings.TrimSpace(it.GroupKey); gk != "" {
			entries = append(entries, DedupeWhitelistEntry{
				GroupKey: gk,
				Title:    strings.TrimSpace(fallbackString(it.Title, body.Title)),
			})
		}
	}
	for _, k := range body.GroupKeys {
		if gk := strings.TrimSpace(k); gk != "" {
			entries = append(entries, DedupeWhitelistEntry{
				GroupKey: gk,
				Title:    strings.TrimSpace(body.Title),
			})
		}
	}
	if gk := strings.TrimSpace(body.GroupKey); gk != "" {
		entries = append(entries, DedupeWhitelistEntry{
			GroupKey: gk,
			Title:    strings.TrimSpace(body.Title),
		})
	}
	if len(entries) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "缺少 group_key 参数"})
		return
	}
	if err := s.store.AddDedupeWhitelist(r.Context(), entries); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "保存白名单失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"msg":     "已加入永久白名单",
	})
}

func (s *Service) handleDedupeWhitelistRemove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GroupKey  string   `json:"group_key"`
		GroupKeys []string `json:"group_keys"`
		Items     []struct {
			GroupKey string `json:"group_key"`
		} `json:"items"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "请求参数格式错误"})
		return
	}
	keys := make([]string, 0, len(body.GroupKeys)+len(body.Items)+1)
	if gk := strings.TrimSpace(body.GroupKey); gk != "" {
		keys = append(keys, gk)
	}
	for _, k := range body.GroupKeys {
		if gk := strings.TrimSpace(k); gk != "" {
			keys = append(keys, gk)
		}
	}
	for _, it := range body.Items {
		if gk := strings.TrimSpace(it.GroupKey); gk != "" {
			keys = append(keys, gk)
		}
	}
	if len(keys) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "缺少 group_key 参数"})
		return
	}
	if err := s.store.RemoveDedupeWhitelist(r.Context(), keys); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "status": "error", "msg": "移出白名单失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"msg":     "已移出白名单",
	})
}

type dedupeResolvedTarget struct {
	ItemID        string `json:"item_id"`
	Title         string `json:"title"`
	FileName      string `json:"file_name"`
	FilePath      string `json:"file_path"`
	SizeBytes     int64  `json:"size_bytes"`
	IsSTRM        bool   `json:"is_strm"`
	STRMProtected bool   `json:"strm_protected"`
}

func (s *Service) resolveDedupeTargets(ctx context.Context, itemIDs []string) []dedupeResolvedTarget {
	out := make([]dedupeResolvedTarget, 0, len(itemIDs))
	if s.dbReader == nil {
		return out
	}
	seen := make(map[string]struct{}, len(itemIDs))
	for _, rawID := range itemIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}

		var title, fileName, filePath string
		var sizeBytes int64
		err := s.dbReader.QueryRowContext(
			ctx,
			`SELECT COALESCE(title, ''), COALESCE(file_name, ''), COALESCE(file_path, ''), CAST(COALESCE(size_bytes, 0) AS INTEGER)
			 FROM dedupe_results WHERE item_id = ? LIMIT 1`,
			id,
		).Scan(&title, &fileName, &filePath, &sizeBytes)
		if err != nil {
			continue
		}
		isSTRM := strings.EqualFold(filepath.Ext(filePath), ".strm") || strings.EqualFold(filepath.Ext(fileName), ".strm")
		out = append(out, dedupeResolvedTarget{
			ItemID:        id,
			Title:         title,
			FileName:      fileName,
			FilePath:      filePath,
			SizeBytes:     sizeBytes,
			IsSTRM:        isSTRM,
			STRMProtected: isSTRM,
		})
	}
	return out
}

func (s *Service) handleDedupeDeletePreview(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ItemIDs []string `json:"item_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "请求参数格式错误"})
		return
	}
	if len(body.ItemIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "请先选择需要清理的文件"})
		return
	}
	if len(body.ItemIDs) > maxDedupePreviewItems {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "单次最多预览 500 个文件，请分批操作"})
		return
	}

	// Strictly resolve paths from server-authoritative dedupe_results (never trust client file paths).
	targets := s.resolveDedupeTargets(r.Context(), body.ItemIDs)
	var totalSize int64
	for _, t := range targets {
		totalSize += t.SizeBytes
	}
	var rnd [12]byte
	_, _ = rand.Read(rnd[:])
	token := hex.EncodeToString(rnd[:])

	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"data": map[string]any{
			"files":           targets,
			"count":           len(targets),
			"requested_count": len(body.ItemIDs),
			"total_size":      totalSize,
			"irreversible":    true,
			"preview_token":   token,
			"dry_run":         s.dryRun,
		},
	})
}

func (s *Service) handleDedupeDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ItemIDs      []string `json:"item_ids"`
		PreviewToken string   `json:"preview_token"`
		DryRun       *bool    `json:"dry_run"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "请求参数格式错误"})
		return
	}
	if len(body.ItemIDs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "请先选择需要清理的文件"})
		return
	}
	if len(body.ItemIDs) > maxDedupePreviewItems {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "单次最多清理 500 个文件，请分批操作"})
		return
	}

	effectiveDryRun := s.dryRun
	if body.DryRun != nil && *body.DryRun {
		effectiveDryRun = true
	}

	// Strictly resolve paths server-side; NEVER delete .strm files directly on local disk.
	targets := s.resolveDedupeTargets(r.Context(), body.ItemIDs)
	deleted := 0
	skippedSTRM := 0
	errorsList := []string{}

	for _, t := range targets {
		if t.IsSTRM {
			// Enforce 115 media library invariant: .strm entries must only be deleted via 115 source + CMS rebuild.
			skippedSTRM++
			continue
		}
		if effectiveDryRun {
			deleted++
			continue
		}
		if strings.TrimSpace(t.FilePath) != "" && s.localFiles != nil {
			if err := s.localFiles.RemoveFile(r.Context(), t.FilePath); err != nil {
				errorsList = append(errorsList, t.ItemID+": "+err.Error())
				continue
			}
			if s.dbWriter != nil {
				_, _ = s.dbWriter.ExecContext(r.Context(), `DELETE FROM dedupe_results WHERE item_id = ?`, t.ItemID)
			}
			deleted++
		}
	}

	msg := "清理完成"
	if effectiveDryRun {
		msg = "演练模式：已模拟清理（未删除本地文件）"
	} else if skippedSTRM > 0 {
		msg = "清理完成（已自动跳过 .strm 文件，请通过 115 源盘操作）"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"msg":     msg,
		"data": map[string]any{
			"deleted":      deleted,
			"skipped_strm": skippedSTRM,
			"errors":       errorsList,
			"dry_run":      effectiveDryRun,
		},
	})
}

func (s *Service) handleDedupeGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg := map[string]string{}
	if s.dbReader != nil {
		_ = s.ensureDedupeCompatSchema(r.Context())
		if rows, err := s.dbReader.QueryContext(r.Context(), `SELECT key, COALESCE(value, '') FROM dedupe_config`); err == nil {
			defer rows.Close()
			for rows.Next() {
				var k, v string
				if rows.Scan(&k, &v) == nil {
					cfg[k] = v
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"data":    cfg,
	})
}

func (s *Service) handleDedupeSaveConfig(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "status": "error", "msg": "无有效的配置项"})
		return
	}
	if s.dbWriter != nil {
		_ = s.ensureDedupeCompatSchema(r.Context())
		nowStr := s.nowFn().UTC().Format(time.RFC3339)
		for k, v := range body {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			valBytes, _ := json.Marshal(v)
			valStr := strings.Trim(string(valBytes), `"`)
			_, _ = s.dbWriter.ExecContext(r.Context(), `INSERT OR REPLACE INTO dedupe_config (key, value, updated_at) VALUES (?, ?, ?)`, k, valStr, nowStr)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"status":  "success",
		"msg":     "配置已保存",
	})
}
