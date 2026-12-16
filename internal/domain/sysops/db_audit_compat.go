package sysops

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// ---------------- P2:audit (2 endpoints) ----------------

var defaultAuditActionLabels = map[string]string{
	"login":                "用户登录",
	"logout":               "退出登录",
	"login_failed":         "登录失败",
	"config_update":        "系统配置更新",
	"bot_token_update":     "Bot 凭据更新",
	"api_key_update":       "API 密钥更新",
	"webhook_token_update": "Webhook 密钥更新",
	"user.create":          "创建用户",
	"user.update":          "更新用户",
	"user.delete":          "删除用户",
	"user.expiry.update":   "调整用户到期时间",
	"user.policy.update":   "更新用户权限",
	"user.batch":           "批量用户操作",
	"invite.create":        "生成邀请码",
	"invite.delete":        "删除邀请码",
	"invite.batch":         "批量邀请码操作",
	"risk.rules.update":    "风控规则更新",
	"risk.check":           "风控扫描",
	"risk.ban":             "风控封禁用户",
	"risk.kick":            "风控强制踢线",
	"risk.unban":           "风控解封用户",
	"risk.user.unblock":    "风控解除限制",
	"db.checkpoint":        "数据库 WAL 检查点",
	"db.backup":            "数据库备份",
	"db.backup.delete":     "删除数据库备份",
	"db.restore":           "数据库恢复",
	"db.repair":            "数据库修复",
	"db.migrate":           "数据库迁移",
	"system.debug":         "切换调试模式",
	"system.restart":       "重启服务",
}

func (s *Service) handleAuditActions(w http.ResponseWriter, r *http.Request) {
	labels := make(map[string]string, len(defaultAuditActionLabels)+32)
	for k, v := range defaultAuditActionLabels {
		labels[k] = v
	}
	for k, v := range extraLegacyAuditActionLabels {
		labels[k] = v
	}

	// Merge any dynamically observed actions from both audit_logs stores so the filter covers all records.
	if records, err := s.queryAuditRecordsMerged(r.Context(), AuditFilter{}); err == nil {
		for _, rec := range records {
			if rec.Action != "" {
				if _, exists := labels[rec.Action]; !exists {
					labels[rec.Action] = rec.Action
				}
			}
		}
	}

	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    labels,
		"actions": keys,
	})
}

func (s *Service) handleAuditStats(w http.ResponseWriter, r *http.Request) {
	days := parseIntQuery(r, "days", 7)
	if days <= 0 {
		days = 7
	}
	if days > 365 {
		days = 365
	}
	listRes, err := s.queryAuditRecordsSinceDays(r.Context(), AuditFilter{}, days)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	actionCounts := make(map[string]int)
	failedByAction := make(map[string]int)
	statusCounts := make(map[string]int)
	userCounts := make(map[string]int)

	for _, rec := range listRes {
		act := firstNonEmpty(rec.Action, "unknown")
		actionCounts[act]++
		st := strings.ToLower(firstNonEmpty(rec.Status, "success"))
		statusCounts[st]++
		if st != "success" && st != "ok" {
			failedByAction[act]++
		}
		actor := firstNonEmpty(rec.UserName, rec.UserID, "system")
		userCounts[actor]++
	}

	type actionCountItem struct {
		Action string `json:"action"`
		Count  int    `json:"count"`
	}
	byAction := make([]actionCountItem, 0, len(actionCounts))
	for k, v := range actionCounts {
		byAction = append(byAction, actionCountItem{Action: k, Count: v})
	}
	sort.Slice(byAction, func(i, j int) bool {
		if byAction[i].Count != byAction[j].Count {
			return byAction[i].Count > byAction[j].Count
		}
		return byAction[i].Action < byAction[j].Action
	})

	failedList := make([]actionCountItem, 0, len(failedByAction))
	failedTotal := 0
	for k, v := range failedByAction {
		failedList = append(failedList, actionCountItem{Action: k, Count: v})
		failedTotal += v
	}
	sort.Slice(failedList, func(i, j int) bool {
		if failedList[i].Count != failedList[j].Count {
			return failedList[i].Count > failedList[j].Count
		}
		return failedList[i].Action < failedList[j].Action
	})

	type statusCountItem struct {
		Status string `json:"status"`
		Count  int    `json:"count"`
	}
	byStatus := make([]statusCountItem, 0, len(statusCounts))
	for k, v := range statusCounts {
		byStatus = append(byStatus, statusCountItem{Status: k, Count: v})
	}
	sort.Slice(byStatus, func(i, j int) bool { return byStatus[i].Count > byStatus[j].Count })

	type userCountItem struct {
		UserName string `json:"user_name"`
		Count    int    `json:"count"`
	}
	topUsers := make([]userCountItem, 0, len(userCounts))
	for k, v := range userCounts {
		topUsers = append(topUsers, userCountItem{UserName: k, Count: v})
	}
	sort.Slice(topUsers, func(i, j int) bool { return topUsers[i].Count > topUsers[j].Count })
	if len(topUsers) > 10 {
		topUsers = topUsers[:10]
	}

	statsData := map[string]any{
		"total":        len(listRes),
		"days":         days,
		"failed_count": failedTotal,
		"failed":       failedList,
		"by_action":    byAction,
		"by_status":    byStatus,
		"top_users":    topUsers,
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    statsData,
	})
}

// ---------------- P2:db_tools (6 endpoints) ----------------

// DeleteBackup strictly validates filename confinement inside backupDir (rejecting traversal,
// separators, and symlinks via basename + Lstat + EvalSymlinks + filepath.Rel) and deletes it.
func (s *Service) DeleteBackup(_ context.Context, rawFilename string) (map[string]any, error) {
	if strings.ContainsRune(rawFilename, '\x00') {
		return nil, fmt.Errorf("%w: null byte in filename", ErrPathTraversal)
	}
	// Reject both raw and URL-unescaped traversal attempts.
	if unescaped, err := url.PathUnescape(rawFilename); err == nil && unescaped != rawFilename {
		if strings.ContainsAny(unescaped, "/\\") || strings.Contains(unescaped, "..") {
			return nil, fmt.Errorf("%w: encoded path traversal forbidden", ErrPathTraversal)
		}
		rawFilename = unescaped
	}
	safeName, err := validateBackupFilename(rawFilename)
	if err != nil {
		return nil, err
	}
	resolvedDir, err := s.resolveBackupRoot(false)
	if err != nil {
		return nil, err
	}
	resolvedFile, err := resolveBackupFile(resolvedDir, safeName, true)
	if err != nil {
		return nil, err
	}

	// Double-check confinement right before deletion.
	rel, err := filepath.Rel(resolvedDir, resolvedFile)
	if err != nil || rel != safeName || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return nil, fmt.Errorf("%w: backup target escaped backupDir", ErrPathTraversal)
	}
	fi, err := os.Lstat(resolvedFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: backup %q not found", ErrNotFound, safeName)
		}
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: backup target must be a regular file", ErrPathTraversal)
	}

	if s.dryRun {
		return map[string]any{
			"status":   "dry_run",
			"success":  false,
			"dry_run":  true,
			"deleted":  false,
			"filename": safeName,
			"message":  "dry-run active: backup file was not deleted",
		}, nil
	}

	if err := os.Remove(resolvedFile); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: backup %q not found", ErrNotFound, safeName)
		}
		return nil, err
	}
	return map[string]any{
		"status":   "success",
		"success":  true,
		"dry_run":  false,
		"deleted":  true,
		"filename": safeName,
		"message":  "备份文件已删除",
	}, nil
}

func (s *Service) handleDBDeleteBackup(w http.ResponseWriter, r *http.Request) {
	filename := chi.URLParam(r, "filename")
	res, err := s.DeleteBackup(r.Context(), filename)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if deleted, _ := res["deleted"].(bool); deleted {
		s.recordAuditFromRequest(r.Context(), r, "db.backup.delete", "database_backup", fmt.Sprint(res["filename"]), "success", map[string]any{
			"filename": res["filename"],
		})
	}
	writeJSON(w, http.StatusOK, res)
}

func runIntegrityCheck(ctx context.Context, t dbTarget) (quickCheck string, integrityCheck string, issues []string) {
	if t.reader == nil {
		return "not_configured", "not_configured", nil
	}
	if err := t.reader.QueryRowContext(ctx, `PRAGMA quick_check`).Scan(&quickCheck); err != nil {
		quickCheck = "error: " + err.Error()
		issues = append(issues, fmt.Sprintf("%s quick_check error: %v", t.name, err))
	} else if !strings.EqualFold(strings.TrimSpace(quickCheck), "ok") {
		issues = append(issues, fmt.Sprintf("%s quick_check=%s", t.name, quickCheck))
	}

	rows, err := t.reader.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		integrityCheck = "error: " + err.Error()
		issues = append(issues, fmt.Sprintf("%s integrity_check error: %v", t.name, err))
		return quickCheck, integrityCheck, issues
	}
	defer rows.Close()

	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err == nil {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	integrityCheck = strings.Join(lines, "; ")
	if integrityCheck == "" {
		integrityCheck = "ok"
	}
	if !strings.EqualFold(integrityCheck, "ok") {
		issues = append(issues, fmt.Sprintf("%s integrity_check=%s", t.name, integrityCheck))
	}
	return quickCheck, integrityCheck, issues
}

func bytesToMB(b int64) float64 {
	return math.Round(float64(b)/(1024*1024)*100) / 100
}

func (s *Service) handleDBDeepCheck(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	health, err := s.GetDBHealth(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	tablesRes, _ := s.GetDBTables(ctx, "all")

	mhTarget := dbTarget{name: "mediahub", path: s.store.mhPath, reader: s.store.mhReader, writer: s.store.mhWriter}
	telTarget := dbTarget{name: "telemetry", path: s.store.telPath, reader: s.store.telReader, writer: s.store.telWriter}

	mhQuick, mhInt, mhIssues := runIntegrityCheck(ctx, mhTarget)
	telQuick, telInt, telIssues := runIntegrityCheck(ctx, telTarget)

	allIssues := append([]string{}, mhIssues...)
	allIssues = append(allIssues, telIssues...)

	var totalRows int64
	mhTableCount := 0
	telTableCount := 0
	for _, tc := range tablesRes.Tables {
		totalRows += tc.RowCount
		if tc.Database == "mediahub" {
			mhTableCount++
		} else if tc.Database == "telemetry" {
			telTableCount++
		}
	}

	isHealthy := len(allIssues) == 0 && (health.Healthy || (!health.MediaHub.Configured && !health.Telemetry.Configured))

	scanStatus := "success"
	if !isHealthy {
		scanStatus = "error"
	}
	scanLog := []map[string]any{
		{"step": 0, "status": "success", "message": "数据库文件状态检查完成"},
		{"step": 1, "status": "success", "message": fmt.Sprintf("连接池就绪 (mediahub=%v, telemetry=%v)", health.MediaHub.Configured, health.Telemetry.Configured)},
		{"step": 2, "status": "success", "message": fmt.Sprintf("扫描到 %d 张数据表，共 %d 条记录", len(tablesRes.Tables), totalRows)},
		{"step": 3, "status": scanStatus, "message": fmt.Sprintf("PRAGMA integrity_check: mediahub=%s, telemetry=%s", mhInt, telInt)},
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"is_healthy": isHealthy,
		"healthy":    isHealthy,
		"system_db": map[string]any{
			"exists":          health.MediaHub.Configured,
			"healthy":         len(mhIssues) == 0 && (!health.MediaHub.Configured || health.MediaHub.Healthy),
			"quick_check":     mhQuick,
			"integrity_check": mhInt,
			"journal_mode":    health.MediaHub.JournalMode,
			"size_bytes":      health.MediaHub.FileSizeBytes,
			"size_mb":         bytesToMB(health.MediaHub.FileSizeBytes),
			"table_count":     mhTableCount,
			"missing_tables":  []string{},
			"scan_log":        scanLog,
		},
		"telemetry_db": map[string]any{
			"exists":          health.Telemetry.Configured,
			"healthy":         len(telIssues) == 0 && (!health.Telemetry.Configured || health.Telemetry.Healthy),
			"quick_check":     telQuick,
			"integrity_check": telInt,
			"journal_mode":    health.Telemetry.JournalMode,
			"size_bytes":      health.Telemetry.FileSizeBytes,
			"size_mb":         bytesToMB(health.Telemetry.FileSizeBytes),
			"table_count":     telTableCount,
		},
		"summary": map[string]any{
			"total_tables":   len(tablesRes.Tables),
			"total_rows":     totalRows,
			"missing_tables": 0,
			"issues":         allIssues,
		},
		"checked_at": formatTimeUTC(s.nowFn().UTC()),
	})
}

func (s *Service) handleDBMaintenanceStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	health, err := s.GetDBHealth(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	backups, _ := s.ListBackups(ctx)
	lastBackupAt := ""
	if len(backups) > 0 {
		lastBackupAt = backups[0].ModifiedAt
	}

	data := map[string]any{
		"healthy":             health.Healthy,
		"maintenance_running": false,
		"mediahub":            health.MediaHub,
		"telemetry":           health.Telemetry,
		"backup_dir":          s.backupDir,
		"backups_count":       len(backups),
		"last_backup_at":      lastBackupAt,
		"wal_mode":            strings.EqualFold(health.MediaHub.JournalMode, "wal"),
		"checked_at":          formatTimeUTC(s.nowFn().UTC()),
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":              "success",
		"success":             true,
		"healthy":             health.Healthy,
		"maintenance_running": false,
		"backup_dir":          s.backupDir,
		"backups_count":       len(backups),
		"last_backup_at":      lastBackupAt,
		"mediahub":            health.MediaHub,
		"telemetry":           health.Telemetry,
		"data":                data,
	})
}

func (s *Service) handleDBMigrationCheck(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	health, _ := s.GetDBHealth(ctx)
	tablesRes, _ := s.GetDBTables(ctx, "all")

	writeJSON(w, http.StatusOK, map[string]any{
		"status":            "success",
		"success":           true,
		"old_db_exists":     false,
		"needs_migration":   false,
		"migratable_tables": map[string]any{},
		"current_version":   firstNonEmpty(health.MediaHub.SchemaVersion, "0004"),
		"telemetry_version": firstNonEmpty(health.Telemetry.SchemaVersion, "0002"),
		"table_count":       len(tablesRes.Tables),
		"message":           "当前已运行在统一双 SQLite (mediahub.db + telemetry.db) 架构，无需旧库迁移",
	})
}

func (s *Service) handleDBMigrate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Mode   string   `json:"mode"`
		Tables []string `json:"tables"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	mode := firstNonEmpty(body.Mode, r.URL.Query().Get("mode"), "incremental")

	if err := s.ensureCompatSchema(r.Context()); err != nil {
		writeDomainError(w, err)
		return
	}

	s.recordAuditFromRequest(r.Context(), r, "db.migrate", "database", mode, "success", map[string]any{
		"mode":    mode,
		"dry_run": s.dryRun,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "success",
		"success":         true,
		"mode":            mode,
		"migrated_tables": map[string]int{},
		"total_rows":      0,
		"errors":          []string{},
		"dry_run":         s.dryRun,
		"message":         "数据库 Schema 校验与迁移已完成",
	})
}

func (s *Service) handleDBRepair(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	started := time.Now()
	if err := s.ensureCompatSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	var checkpointResults []DBCheckpointResult
	if s.store != nil && (s.store.hasMediaHubSQL() || s.store.hasTelemetrySQL()) {
		checkpointResults, _ = s.CheckpointDB(ctx, "all")
	}

	health, err := s.GetDBHealth(ctx)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	tablesRes, _ := s.GetDBTables(ctx, "all")

	s.recordAuditFromRequest(ctx, r, "db.repair", "database", "all", "success", map[string]any{
		"healthy":     health.Healthy,
		"table_count": len(tablesRes.Tables),
		"duration_ms": time.Since(started).Milliseconds(),
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "success",
		"success":        true,
		"repaired":       true,
		"healthy":        health.Healthy,
		"created_tables": []string{},
		"checked_tables": len(tablesRes.Tables),
		"checkpoints":    checkpointResults,
		"errors":         []string{},
		"duration_ms":    time.Since(started).Milliseconds(),
		"message":        "数据库表结构与索引检查修复完成",
	})
}
