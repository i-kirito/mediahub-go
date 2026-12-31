package plugins

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

var (
	reSafeQRID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// mountCompatRoutes registers all 41 P1 legacy frontend compatibility endpoints for plugins.
func (s *Service) mountCompatRoutes(r chi.Router) {
	// hdhive (9)
	r.Get("/api/plugins/hdhive/dashboard", s.handleHDHiveDashboard)
	r.Post("/api/plugins/hdhive/dashboard/refresh", s.handleHDHiveDashboardRefresh)
	r.Get("/api/plugins/hdhive/oauth/authorize", s.handleHDHiveOAuthAuthorize)
	r.Get("/api/plugins/hdhive/oauth/callback", s.handleHDHiveOAuthCallback)
	r.Delete("/api/plugins/hdhive/accounts/{id}", s.handleHDHiveDeleteAccount)
	r.Post("/api/plugins/hdhive/accounts/{id}/options", s.handleHDHiveAccountOptions)
	r.Post("/api/plugins/hdhive/accounts/{id}/primary", s.handleHDHiveAccountPrimary)
	r.Get("/api/plugins/hdhive/unlock/jobs/{id}", s.handleHDHiveGetUnlockJob)
	r.Post("/api/plugins/hdhive/transfer", s.handleHDHiveTransfer)
	r.Post("/api/plugins/hdhive/transfer-folder", s.handleHDHiveTransferFolder)

	// fcloudpan (4)
	r.Get("/api/plugins/fcloudpan/account", s.handleFCloudPanAccount)
	r.Post("/api/plugins/fcloudpan/account/checkin", s.handleFCloudPanCheckin)
	r.Get("/api/plugins/fcloudpan/schedule", s.handleFCloudPanSchedule)
	r.Get("/api/plugins/fcloudpan/unlock-history", s.handleFCloudPanUnlockHistory)

	// quark115 (4)
	r.Post("/api/plugins/quark115/qr", s.handleQuarkQRCreate)
	r.Get("/api/plugins/quark115/qr/{token}", s.handleQuarkQRStatus)
	r.Get("/api/plugins/quark115/qr/{id}/image", s.handleQuarkQRImage)
	r.Get("/api/plugins/quark115/series", s.handleQuarkSeries)

	// re0-forwarder (6)
	r.Get("/api/plugins/re0-forwarder/rss/runs", s.handleRe0RSSRuns)
	r.Get("/api/plugins/re0-forwarder/rss/schedule", s.handleRe0RSSSchedule)
	r.Get("/api/plugins/re0-forwarder/rss/telegram/monitor", s.handleRe0RSSTelegramMonitor)
	r.Post("/api/plugins/re0-forwarder/rss/run", s.handleRe0RSSRun)
	r.Post("/api/plugins/re0-forwarder/rss/stop", s.handleRe0RSSStop)
	r.Post("/api/plugins/re0-forwarder/rss/telegram/preview", s.handleRe0RSSTelegramPreview)

	// user_backup (3)
	r.Get("/api/plugins/user_backup/webdav_list", s.handleUserBackupWebDAVList)
	r.Post("/api/plugins/user_backup/webdav_download", s.handleUserBackupWebDAVDownload)
	r.Post("/api/plugins/user_backup/webdav_test", s.handleUserBackupWebDAVTest)

	// view_report (3) — share {report_type} param with existing /preview/{report_type}
	r.Get("/api/plugins/view_report/preview/{report_type}/poster", s.handleViewReportPreviewPoster)
	r.Get("/api/plugins/view_report/report_config/{report_type}", s.handleViewReportGetReportConfig)
	r.Post("/api/plugins/view_report/report_config/{report_type}", s.handleViewReportSaveReportConfig)

}

// ---------------- Compat Store (SQLite + In-Memory Fallback) ----------------

type compatHDHiveAccount struct {
	ID                int64          `json:"id"`
	RemoteUserID      string         `json:"remote_user_id,omitempty"`
	Nickname          string         `json:"nickname"`
	AccountHint       string         `json:"account_hint,omitempty"`
	AccessToken       string         `json:"-"`
	RefreshToken      string         `json:"-"`
	HasAccessToken    bool           `json:"has_access_token"`
	HasRefreshToken   bool           `json:"has_refresh_token"`
	Authorized        bool           `json:"authorized"`
	Snapshots         map[string]any `json:"snapshots,omitempty"`
	IsPrimary         bool           `json:"is_primary"`
	CheckinEnabled    bool           `json:"checkin_enabled"`
	CheckinMode       string         `json:"checkin_mode"`
	LastCheckinDate   string         `json:"last_checkin_date,omitempty"`
	LastCheckinAt     string         `json:"last_checkin_at,omitempty"`
	LastCheckinStatus string         `json:"last_checkin_status,omitempty"`
	CreatedAt         string         `json:"created_at"`
	UpdatedAt         string         `json:"updated_at"`
}

type compatRe0RSSRun struct {
	ID          int64  `json:"id"`
	TriggerType string `json:"trigger_type"`
	Status      string `json:"status"`
	DryRun      bool   `json:"dry_run"`
	ItemsFound  int    `json:"items_found"`
	Message     string `json:"message"`
	StartedAt   string `json:"started_at"`
	FinishedAt  string `json:"finished_at,omitempty"`
}

type compatStore struct {
	reader *sql.DB
	writer *sql.DB
	nowFn  func() time.Time

	schemaMu      sync.Mutex
	schemaEnsured bool

	mu                     sync.RWMutex
	memHDHiveAccounts      map[int64]compatHDHiveAccount
	memNextHDHiveAccountID int64
	memOAuthStates         map[string]time.Time
	memRe0Runs             []compatRe0RSSRun
	memNextRe0RunID        int64
	memRe0Running          bool
	memReportConfigs       map[string]map[string]any
	memLastDashboardSync   string
	memNextMTJobID         int64
	memQuarkQRSessions     map[string]quarkQRSession
}

func newCompatStore(reader, writer *sql.DB, nowFn func() time.Time) *compatStore {
	if reader == nil && writer != nil {
		reader = writer
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &compatStore{
		reader:             reader,
		writer:             writer,
		nowFn:              nowFn,
		memHDHiveAccounts:  make(map[int64]compatHDHiveAccount),
		memOAuthStates:     make(map[string]time.Time),
		memReportConfigs:   make(map[string]map[string]any),
		memQuarkQRSessions: make(map[string]quarkQRSession),
	}
}

func (c *compatStore) ensureSchema(ctx context.Context) error {
	if c == nil || c.writer == nil {
		return nil
	}
	c.schemaMu.Lock()
	defer c.schemaMu.Unlock()
	if c.schemaEnsured {
		return nil
	}
	ddls := []string{
		`CREATE TABLE IF NOT EXISTS hdhive_accounts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			remote_user_id TEXT,
			nickname TEXT DEFAULT '',
			account_hint TEXT DEFAULT '',
			access_token TEXT DEFAULT '',
			refresh_token TEXT DEFAULT '',
			token_obtained_at REAL DEFAULT 0,
			access_expires_at REAL DEFAULT 0,
			refresh_expires_at REAL DEFAULT 0,
			is_primary INTEGER NOT NULL DEFAULT 0,
			checkin_enabled INTEGER NOT NULL DEFAULT 1,
			checkin_mode TEXT NOT NULL DEFAULT 'normal',
			last_checkin_date TEXT DEFAULT '',
			last_checkin_at TEXT DEFAULT '',
			last_checkin_status TEXT DEFAULT '',
			last_expiry_notice_at REAL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS hdhive_oauth_states (
			state_hash TEXT PRIMARY KEY,
			target_account_id INTEGER,
			created_at REAL NOT NULL,
			expires_at REAL NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS hdhive_unlock_jobs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL DEFAULT 0,
			slug TEXT NOT NULL,
			title TEXT DEFAULT '',
			points_cost INTEGER DEFAULT 0,
			folder_id TEXT DEFAULT '',
			origin TEXT NOT NULL DEFAULT 'panel',
			status TEXT NOT NULL DEFAULT 'queued',
			available_at REAL NOT NULL DEFAULT 0,
			started_at REAL NOT NULL DEFAULT 0,
			finished_at REAL NOT NULL DEFAULT 0,
			attempts INTEGER NOT NULL DEFAULT 0,
			request_data TEXT NOT NULL DEFAULT '{}',
			result_data TEXT NOT NULL DEFAULT '{}',
			error_message TEXT DEFAULT '',
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS re0_rss_runs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			trigger_type TEXT NOT NULL DEFAULT 'manual',
			status TEXT NOT NULL DEFAULT 'completed',
			dry_run INTEGER NOT NULL DEFAULT 1,
			items_found INTEGER NOT NULL DEFAULT 0,
			message TEXT NOT NULL DEFAULT '',
			started_at TEXT NOT NULL,
			finished_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS view_report_configs (
			report_type TEXT PRIMARY KEY,
			config_json TEXT NOT NULL DEFAULT '{}',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS quark115_qr_sessions (
			token TEXT PRIMARY KEY,
			status TEXT NOT NULL DEFAULT 'pending',
			nickname TEXT NOT NULL DEFAULT '',
			created_at REAL NOT NULL,
			expires_at REAL NOT NULL
		)`,
	}
	for _, ddl := range ddls {
		if _, err := c.writer.ExecContext(ctx, ddl); err != nil {
			return fmt.Errorf("plugins compat ensureSchema: %w", err)
		}
	}
	c.schemaEnsured = true
	return nil
}

// =========================================================================
// 1. hdhive compat handlers (9 endpoints)
// =========================================================================

func (s *Service) listHDHiveAccounts(ctx context.Context) ([]compatHDHiveAccount, error) {
	if err := s.compat.ensureSchema(ctx); err != nil {
		return nil, err
	}
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		out := make([]compatHDHiveAccount, 0, len(s.compat.memHDHiveAccounts))
		for _, acc := range s.compat.memHDHiveAccounts {
			acc.HasAccessToken = strings.TrimSpace(acc.AccessToken) != ""
			acc.HasRefreshToken = strings.TrimSpace(acc.RefreshToken) != ""
			acc.Authorized = acc.HasAccessToken || acc.HasRefreshToken
			acc.AccessToken = ""
			acc.RefreshToken = ""
			out = append(out, acc)
		}
		s.compat.mu.RUnlock()
		sort.Slice(out, func(i, j int) bool {
			if out[i].IsPrimary != out[j].IsPrimary {
				return out[i].IsPrimary
			}
			return out[i].ID < out[j].ID
		})
		return out, nil
	}

	rows, err := s.compat.reader.QueryContext(ctx, `
		SELECT id, COALESCE(remote_user_id, ''), COALESCE(nickname, ''), COALESCE(account_hint, ''),
		       COALESCE(access_token, ''), COALESCE(refresh_token, ''),
		       COALESCE(is_primary, 0), COALESCE(checkin_enabled, 1), COALESCE(checkin_mode, 'normal'),
		       COALESCE(last_checkin_date, ''), COALESCE(last_checkin_at, ''), COALESCE(last_checkin_status, ''),
		       COALESCE(created_at, ''), COALESCE(updated_at, '')
		FROM hdhive_accounts
		ORDER BY is_primary DESC, id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make([]compatHDHiveAccount, 0)
	for rows.Next() {
		var acc compatHDHiveAccount
		var at, rt string
		var isPrimary, checkinEnabled int
		if err := rows.Scan(
			&acc.ID, &acc.RemoteUserID, &acc.Nickname, &acc.AccountHint,
			&at, &rt,
			&isPrimary, &checkinEnabled, &acc.CheckinMode,
			&acc.LastCheckinDate, &acc.LastCheckinAt, &acc.LastCheckinStatus,
			&acc.CreatedAt, &acc.UpdatedAt,
		); err != nil {
			continue
		}
		acc.HasAccessToken = strings.TrimSpace(at) != ""
		acc.HasRefreshToken = strings.TrimSpace(rt) != ""
		acc.Authorized = acc.HasAccessToken || acc.HasRefreshToken
		acc.IsPrimary = isPrimary != 0
		acc.CheckinEnabled = checkinEnabled != 0
		out = append(out, acc)
	}
	return out, nil
}

func (s *Service) buildHDHiveDashboard(ctx context.Context, refreshed bool) (map[string]any, error) {
	def, err := s.GetPlugin(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	cfgView, err := s.GetPluginConfig(ctx, "hdhive")
	if err != nil {
		return nil, err
	}
	accounts, err := s.listHDHiveAccounts(ctx)
	if err != nil {
		return nil, err
	}
	unlocks, _ := s.ListHDHiveUnlockHistory(ctx, 20)

	// The selected provider owns the active RE0 credential and account snapshot.
	accountSource := s.HDHiveSource(ctx)
	providerLabel := "FBZ 插件"
	if accountSource == "direct" {
		providerLabel = "直连 Open API"
	}
	client := s.activeHDHiveClient(ctx)
	configured := client != nil && client.Configured()
	authorized := def.Enabled && configured
	var cmsAccount map[string]any
	var checkins []HDHiveCheckinRecord
	cmsAccountErr := ""
	if provider, ok := client.(HDHiveAccountProvider); ok {
		readAccount := provider.AccountInfo
		if refresher, ok := client.(HDHiveAccountRefresher); ok && refreshed {
			readAccount = refresher.RefreshAccountInfo
		}
		var info map[string]any
		var err error
		if upstream, ok := client.(HDHiveCheckinHistoryProvider); ok {
			info, checkins, err = upstream.AccountInfoWithCheckinHistory(ctx)
		} else {
			info, err = readAccount(ctx)
		}
		authorized = authorized && err == nil && hdhiveAccountAuthorized(info)
		if err == nil && len(info) > 0 {
			cmsAccount = info
			cmsAccount["authorized"] = authorized
			if _, ok := cmsAccount["source"]; !ok {
				cmsAccount["source"] = accountSource
			}
			if _, ok := cmsAccount["provider_label"]; !ok {
				cmsAccount["provider_label"] = providerLabel
			}
		} else if err != nil {
			cmsAccountErr = err.Error()
		}
	}
	var fbzSlots []HDHiveFBZSlot
	fbzSlotsSupported := false
	if accountSource == "fbz" && configured {
		if slotMgr, ok := client.(HDHiveFBZSlotManager); ok {
			if slots, supported, sErr := slotMgr.ListFBZSlots(ctx); sErr == nil {
				fbzSlots = slots
				fbzSlotsSupported = supported
			}
		}
	}
	if fbzSlots == nil {
		fbzSlots = []HDHiveFBZSlot{}
	}
	if accountSource == "fbz" && len(fbzSlots) > 0 {
		s.syncFBZSlotsCheckinHistory(ctx, fbzSlots)
		if s.syncPrimaryFBZSlotConfigToLocal(ctx, fbzSlots) {
			if refreshedCfg, cErr := s.GetPluginConfig(ctx, "hdhive"); cErr == nil {
				cfgView = refreshedCfg
			}
		}
		if cmsAccount != nil {
			if primarySlot := findPrimaryBoundFBZSlot(fbzSlots); primarySlot != nil && primarySlot.CheckedInToday {
				cmsAccount["checked_in_today"] = true
			}
		}
	}
	if checkins == nil {
		checkins, _ = s.listLocalHDHiveCheckinHistory(ctx, 20)
	} else {
		checkins = checkins[:min(len(checkins), 20)]
	}
	enrichHDHiveCheckinsWithFBZSlots(checkins, fbzSlots, cmsAccount)

	s.compat.mu.Lock()
	if refreshed || s.compat.memLastDashboardSync == "" {
		s.compat.memLastDashboardSync = formatSQLiteTime(s.nowFn())
	}
	refreshedAt := s.compat.memLastDashboardSync
	s.compat.mu.Unlock()

	var primary *compatHDHiveAccount
	for i := range accounts {
		if accounts[i].IsPrimary {
			cp := accounts[i]
			primary = &cp
			break
		}
	}
	if primary == nil && len(accounts) > 0 {
		cp := accounts[0]
		primary = &cp
	}

	payload := map[string]any{
		"plugin_id":           def.ID,
		"enabled":             def.Enabled,
		"dry_run":             s.resolveDryRun(nil) || s.configBool(ctx, "hdhive", "dry_run", true),
		"configured":          configured,
		"authorized":          authorized,
		"account_source":      accountSource,
		"account_provider":    providerLabel,
		"oauth_configured":    true,
		"accounts":            accounts,
		"primary_account":     primary,
		"cms_account":         cmsAccount,
		"cms_account_error":   cmsAccountErr,
		"fbz_slots":           fbzSlots,
		"fbz_slots_supported": fbzSlotsSupported,
		"checkins":            checkins,
		"recent_checkins":     checkins,
		"unlock_jobs":         unlocks,
		"recent_unlocks":      unlocks,
		"refreshing":          []any{},
		"settings":            cfgView.Config, // already sanitized: no plaintext tokens/cookies/secrets
		"config":              cfgView.Config,
		"refreshed_at":        refreshedAt,
	}
	return map[string]any{
		"status":              "success",
		"success":             true,
		"authorized":          authorized,
		"data":                payload,
		"accounts":            accounts,
		"primary_account":     primary,
		"cms_account":         cmsAccount,
		"cms_account_error":   cmsAccountErr,
		"fbz_slots":           fbzSlots,
		"fbz_slots_supported": fbzSlotsSupported,
		"checkins":            checkins,
		"unlock_jobs":         unlocks,
		"settings":            cfgView.Config,
		"config":              cfgView.Config,
		"dry_run":             payload["dry_run"],
		"refreshed_at":        refreshedAt,
	}, nil
}

// GET /api/plugins/hdhive/dashboard
func (s *Service) handleHDHiveDashboard(w http.ResponseWriter, r *http.Request) {
	res, err := s.buildHDHiveDashboard(r.Context(), false)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// POST /api/plugins/hdhive/dashboard/refresh
func (s *Service) handleHDHiveDashboardRefresh(w http.ResponseWriter, r *http.Request) {
	res, err := s.buildHDHiveDashboard(r.Context(), true)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.store.appendLog(r.Context(), "hdhive", "info", "dashboard refreshed")
	res["refreshed"] = true
	res["message"] = "已刷新账号数据"
	writeJSON(w, http.StatusOK, res)
}

// DELETE /api/plugins/hdhive/accounts/{id}
func (s *Service) handleHDHiveDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid account id")
		return
	}
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	if s.compat.writer == nil {
		s.compat.mu.Lock()
		_, ok := s.compat.memHDHiveAccounts[id]
		if ok {
			delete(s.compat.memHDHiveAccounts, id)
		}
		s.compat.mu.Unlock()
		if !ok {
			writeDomainError(w, ErrNotFound)
			return
		}
	} else {
		res, err := s.compat.writer.ExecContext(ctx, `DELETE FROM hdhive_accounts WHERE id = ?`, id)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			writeDomainError(w, ErrNotFound)
			return
		}
	}
	s.store.appendLog(ctx, "hdhive", "info", fmt.Sprintf("deleted account %d", id))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"deleted": id,
		"message": "账号已移除",
	})
}

// POST /api/plugins/hdhive/accounts/{id}/options
func (s *Service) handleHDHiveAccountOptions(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid account id")
		return
	}
	var req struct {
		CheckinEnabled *bool   `json:"checkin_enabled"`
		CheckinMode    *string `json:"checkin_mode"`
		Nickname       *string `json:"nickname"`
	}
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if req.CheckinMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*req.CheckinMode))
		if mode != "" && mode != "normal" && mode != "gambler" {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "checkin_mode must be normal or gambler")
			return
		}
	}

	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	nowStr := formatSQLiteTime(s.nowFn())

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		acc, ok := s.compat.memHDHiveAccounts[id]
		if !ok {
			s.compat.mu.Unlock()
			writeDomainError(w, ErrNotFound)
			return
		}
		if req.CheckinEnabled != nil {
			acc.CheckinEnabled = *req.CheckinEnabled
		}
		if req.CheckinMode != nil && strings.TrimSpace(*req.CheckinMode) != "" {
			acc.CheckinMode = strings.ToLower(strings.TrimSpace(*req.CheckinMode))
		}
		if req.Nickname != nil {
			acc.Nickname = strings.TrimSpace(*req.Nickname)
		}
		acc.UpdatedAt = nowStr
		s.compat.memHDHiveAccounts[id] = acc
		s.compat.mu.Unlock()

		acc.HasAccessToken = strings.TrimSpace(acc.AccessToken) != ""
		acc.HasRefreshToken = strings.TrimSpace(acc.RefreshToken) != ""
		acc.AccessToken = ""
		acc.RefreshToken = ""
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"success": true,
			"account": acc,
			"data":    acc,
		})
		return
	}

	var curEnabled int
	var curMode, curNick string
	if err := s.compat.reader.QueryRowContext(ctx, `
		SELECT COALESCE(checkin_enabled, 1), COALESCE(checkin_mode, 'normal'), COALESCE(nickname, '')
		FROM hdhive_accounts WHERE id = ?
	`, id).Scan(&curEnabled, &curMode, &curNick); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeDomainError(w, ErrNotFound)
			return
		}
		writeDomainError(w, err)
		return
	}
	if req.CheckinEnabled != nil {
		if *req.CheckinEnabled {
			curEnabled = 1
		} else {
			curEnabled = 0
		}
	}
	if req.CheckinMode != nil && strings.TrimSpace(*req.CheckinMode) != "" {
		curMode = strings.ToLower(strings.TrimSpace(*req.CheckinMode))
	}
	if req.Nickname != nil {
		curNick = strings.TrimSpace(*req.Nickname)
	}
	if _, err := s.compat.writer.ExecContext(ctx, `
		UPDATE hdhive_accounts
		SET checkin_enabled = ?, checkin_mode = ?, nickname = ?, updated_at = ?
		WHERE id = ?
	`, curEnabled, curMode, curNick, nowStr, id); err != nil {
		writeDomainError(w, err)
		return
	}

	accounts, _ := s.listHDHiveAccounts(ctx)
	var updated compatHDHiveAccount
	for _, a := range accounts {
		if a.ID == id {
			updated = a
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"account": updated,
		"data":    updated,
	})
}

// POST /api/plugins/hdhive/accounts/{id}/primary
func (s *Service) handleHDHiveAccountPrimary(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid account id")
		return
	}
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	nowStr := formatSQLiteTime(s.nowFn())

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		if _, ok := s.compat.memHDHiveAccounts[id]; !ok {
			s.compat.mu.Unlock()
			writeDomainError(w, ErrNotFound)
			return
		}
		for k, acc := range s.compat.memHDHiveAccounts {
			acc.IsPrimary = (k == id)
			acc.UpdatedAt = nowStr
			s.compat.memHDHiveAccounts[k] = acc
		}
		s.compat.mu.Unlock()
	} else {
		var exists int
		if err := s.compat.reader.QueryRowContext(ctx, `SELECT 1 FROM hdhive_accounts WHERE id = ?`, id).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeDomainError(w, ErrNotFound)
				return
			}
			writeDomainError(w, err)
			return
		}
		tx, err := s.compat.writer.BeginTx(ctx, nil)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		if _, err := tx.ExecContext(ctx, `UPDATE hdhive_accounts SET is_primary = 0, updated_at = ?`, nowStr); err != nil {
			_ = tx.Rollback()
			writeDomainError(w, err)
			return
		}
		if _, err := tx.ExecContext(ctx, `UPDATE hdhive_accounts SET is_primary = 1, updated_at = ? WHERE id = ?`, nowStr, id); err != nil {
			_ = tx.Rollback()
			writeDomainError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			writeDomainError(w, err)
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":             "success",
		"success":            true,
		"primary_account_id": id,
		"message":            "已设为主账号",
	})
}

// GET /api/plugins/hdhive/unlock/jobs/{id}
func (s *Service) handleHDHiveGetUnlockJob(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid unlock job id")
		return
	}
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	// First check hdhive_unlock_jobs table when DB is present.
	if s.compat.reader != nil {
		var job struct {
			ID           int64  `json:"id"`
			AccountID    int64  `json:"account_id"`
			Slug         string `json:"slug"`
			Title        string `json:"title"`
			PointsCost   int    `json:"points_cost"`
			FolderID     string `json:"folder_id"`
			Origin       string `json:"origin"`
			Status       string `json:"status"`
			Attempts     int    `json:"attempts"`
			ErrorMessage string `json:"error_message,omitempty"`
			CreatedAt    string `json:"created_at"`
			UpdatedAt    string `json:"updated_at"`
		}
		var resultRaw string
		qErr := s.compat.reader.QueryRowContext(ctx, `
			SELECT id, COALESCE(account_id, 0), COALESCE(slug, ''), COALESCE(title, ''),
			       COALESCE(points_cost, 0), COALESCE(folder_id, ''), COALESCE(origin, 'panel'),
			       COALESCE(status, 'queued'), COALESCE(attempts, 0), COALESCE(result_data, '{}'),
			       COALESCE(error_message, ''), COALESCE(created_at, ''), COALESCE(updated_at, '')
			FROM hdhive_unlock_jobs WHERE id = ?
		`, id).Scan(
			&job.ID, &job.AccountID, &job.Slug, &job.Title,
			&job.PointsCost, &job.FolderID, &job.Origin,
			&job.Status, &job.Attempts, &resultRaw,
			&job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt,
		)
		if qErr == nil {
			var resultData map[string]any
			_ = json.Unmarshal([]byte(resultRaw), &resultData)
			if resultData == nil {
				resultData = map[string]any{}
			}
			out := map[string]any{
				"id":            job.ID,
				"account_id":    job.AccountID,
				"slug":          job.Slug,
				"title":         job.Title,
				"points_cost":   job.PointsCost,
				"folder_id":     job.FolderID,
				"origin":        job.Origin,
				"status":        job.Status,
				"attempts":      job.Attempts,
				"result":        resultData,
				"error_message": logx.RedactInlineSecrets(job.ErrorMessage),
				"created_at":    job.CreatedAt,
				"updated_at":    job.UpdatedAt,
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "success",
				"success": true,
				"job":     out,
				"data":    out,
			})
			return
		}
	}

	// Fallback to hdhive_unlock_history (which powers GET /api/plugins/hdhive/unlock/jobs).
	items, err := s.ListHDHiveUnlockHistory(ctx, 200)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	for _, it := range items {
		if it.ID == id {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":  "success",
				"success": true,
				"job":     it,
				"data":    it,
			})
			return
		}
	}
	writeDomainError(w, ErrNotFound)
}

func classifyHDHiveShareTarget(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "magnet:") || strings.HasPrefix(lower, "ed2k:") {
		return "offline"
	}
	candidate := trimmed
	if !strings.Contains(candidate, "://") {
		candidate = "https://" + candidate
	}
	if u, err := url.Parse(candidate); err == nil {
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host == "quark.cn" || strings.HasSuffix(host, ".quark.cn") {
			return "quark"
		}
		if host == "115.com" || strings.HasSuffix(host, ".115.com") ||
			host == "115cdn.com" || strings.HasSuffix(host, ".115cdn.com") ||
			host == "anxia.com" || strings.HasSuffix(host, ".anxia.com") {
			return "cloud115"
		}
	}
	if strings.Contains(lower, "pan.quark.cn/") || strings.Contains(lower, "quark.cn/s/") {
		return "quark"
	}
	if strings.Contains(lower, "115.com/s/") || strings.Contains(lower, "115cdn.com/s/") || strings.Contains(lower, "anxia.com/s/") {
		return "cloud115"
	}
	return ""
}

func parseFlexibleTMDBID(raw json.RawMessage) int64 {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
			if n > 0 {
				return n
			}
		}
		return 0
	}
	var n int64
	if json.Unmarshal(raw, &n) == nil && n > 0 {
		return n
	}
	return 0
}

// POST /api/plugins/hdhive/transfer
func (s *Service) handleHDHiveTransfer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug            string          `json:"slug"`
		ResourceID      string          `json:"resource_id"`
		Title           string          `json:"title"`
		FolderID        string          `json:"folder_id"`
		TargetCID       string          `json:"target_cid"`
		MediaType       string          `json:"media_type"`
		TMDBID          json.RawMessage `json:"tmdb_id"`
		PanType         string          `json:"pan_type"`
		ExpectedPoints  *int            `json:"expected_points"`
		DryRun          *bool           `json:"dry_run"`
		RequireTransfer bool            `json:"require_transfer,omitempty"`
	}
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "slug is required")
		return
	}
	if def, err := s.GetPlugin(r.Context(), "hdhive"); err != nil {
		writeDomainError(w, err)
		return
	} else if !def.Enabled {
		writeDomainError(w, ErrPluginDisabled)
		return
	}

	effectiveDryRun := s.dryRun
	if req.DryRun != nil {
		effectiveDryRun = s.dryRun || *req.DryRun
	} else {
		effectiveDryRun = s.dryRun || s.configBool(r.Context(), "hdhive", "dry_run", true)
	}

	client := s.activeHDHiveClient(r.Context())
	fbzFallback := false
	if fulfiller, ok := client.(HDHiveFBZFulfiller); ok {
		folderID := firstNonEmpty(req.FolderID, req.TargetCID, s.configString(r.Context(), "hdhive", "default_folder_id", ""))
		if effectiveDryRun {
			rec := HDHiveUnlockRecord{
				Slug:       slug,
				Title:      strings.TrimSpace(req.Title),
				ResourceID: strings.TrimSpace(req.ResourceID),
				Status:     "dry_run_preview",
				DryRun:     true,
				Detail:     map[string]any{"message": "dry_run active: FBZ fulfill skipped"},
			}
			saved, sErr := s.store.addHDHiveUnlock(r.Context(), rec)
			if sErr != nil {
				writeDomainError(w, sErr)
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":    "success",
				"success":   true,
				"dry_run":   true,
				"slug":      slug,
				"folder_id": folderID,
				"unlock":    saved,
				"transfer":  nil,
				"message":   "dry_run 模式：已预览 FBZ 影巢解锁与入库",
			})
			return
		}
		if client == nil || !client.Configured() {
			writeDomainError(w, ErrDependencyNotConfigured)
			return
		}
		releaseSlot, slotErr := s.reserveGapUnlockSlot(r.Context(), slug, req.Title, false, false)
		if slotErr != nil {
			writeDomainError(w, fmt.Errorf("%w: 该影巢资源正在转存中，请稍后重试", ErrInvalidStateTransition))
			return
		}
		defer releaseSlot()
		outcome, fErr := fulfiller.FulfillHDHive(r.Context(), HDHiveFBZFulfillRequest{
			Slug:           slug,
			Title:          strings.TrimSpace(req.Title),
			ResourceTitle:  strings.TrimSpace(req.Title),
			MediaType:      strings.TrimSpace(req.MediaType),
			TMDBID:         parseFlexibleTMDBID(req.TMDBID),
			PanType:        strings.TrimSpace(req.PanType),
			ExpectedPoints: req.ExpectedPoints,
			TargetCID:      folderID,
		})
		if fErr == nil {
			summary := ""
			pointsCost := 0
			var transferRes map[string]any
			if outcome != nil {
				summary = logx.RedactInlineSecrets(strings.TrimSpace(outcome.Summary))
				pointsCost = outcome.PointsCost
				transferRes = map[string]any{
					"backend":       "fbz",
					"job_id":        outcome.JobID,
					"delivery_mode": outcome.DeliveryMode,
					"account_id":    outcome.AccountID,
					"account_name":  outcome.AccountName,
					"library_id":    outcome.LibraryID,
					"library_name":  outcome.LibraryName,
					"already_owned": outcome.AlreadyOwned,
					"summary":       summary,
				}
			}
			if summary == "" {
				summary = "已通过 FBZ 影巢插件完成解锁并提交入库"
			}
			rec := HDHiveUnlockRecord{
				Slug:       slug,
				Title:      strings.TrimSpace(req.Title),
				ResourceID: strings.TrimSpace(req.ResourceID),
				PointsCost: pointsCost,
				Status:     "unlocked",
				DryRun:     false,
				Detail: map[string]any{
					"message": summary,
					"backend": "fbz",
				},
			}
			if outcome != nil {
				rec.Detail["job_id"] = outcome.JobID
				rec.Detail["delivery_mode"] = outcome.DeliveryMode
				rec.Detail["library_id"] = outcome.LibraryID
				rec.Detail["library_name"] = outcome.LibraryName
			}
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			saved, _ := s.store.addHDHiveUnlock(writeCtx, rec)
			if s.onHDHiveIngestSuccess != nil {
				s.onHDHiveIngestSuccess("fbz_hdhive")
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":    "success",
				"success":   true,
				"dry_run":   false,
				"slug":      slug,
				"folder_id": folderID,
				"unlock":    saved,
				"transfer":  transferRes,
				"message":   summary,
			})
			return
		}
		if errors.Is(fErr, resources.ErrHDHiveInsufficientPoints) || errors.Is(fErr, resources.InsufficientPoints) || resources.IsInsufficientPointsError(fErr) {
			s.markHDHiveInsufficientPoints(r.Context())
			writeDomainError(w, fErr)
			return
		}
		if !shouldFallbackFBZFulfillToUnlock(fErr) {
			writeDomainError(w, fErr)
			return
		}
		cloud115Ready, quarkReady := s.hasLocalHDHiveTransferBackend(r.Context())
		if panErr := validateLocalHDHivePanSupport(req.PanType, cloud115Ready, quarkReady); panErr != nil {
			if errors.Is(panErr, ErrInvalidArgument) {
				writeDomainError(w, panErr)
				return
			}
			writeDomainError(w, fErr)
			return
		}
		fbzFallback = true
	}

	requireTransfer := req.RequireTransfer || fbzFallback
	if !effectiveDryRun && requireTransfer {
		cloud115Ready, quarkReady := s.hasLocalHDHiveTransferBackend(r.Context())
		if panErr := validateLocalHDHivePanSupport(req.PanType, cloud115Ready, quarkReady); panErr != nil {
			writeDomainError(w, panErr)
			return
		}
	}

	folderID := firstNonEmpty(req.FolderID, req.TargetCID, s.configString(r.Context(), "hdhive", "default_folder_id", "0"))

	unlockRec, unlockOut, err := s.unlockHDHiveDetail(r.Context(), HDHiveUnlockRequest{
		Slug:       slug,
		ResourceID: req.ResourceID,
		Title:      req.Title,
		DryRun:     req.DryRun,
	})
	if err != nil {
		if errors.Is(err, resources.ErrHDHiveInsufficientPoints) || errors.Is(err, resources.InsufficientPoints) || resources.IsInsufficientPointsError(err) {
			s.markHDHiveInsufficientPoints(r.Context())
		}
		writeDomainError(w, err)
		return
	}

	shareURL := ""
	accessCode := ""
	if unlockOut != nil {
		shareURL = strings.TrimSpace(unlockOut.ShareURL)
		accessCode = strings.TrimSpace(unlockOut.AccessCode)
	}

	dryRun := unlockRec.DryRun
	var transferRes map[string]any
	msg := "dry_run 模式：已预览解锁与转存"
	if !dryRun {
		msg = "已解锁资源"
		if shareURL != "" {
			cloud115Ready, quarkReady := s.hasLocalHDHiveTransferBackend(r.Context())
			liveDryRun := false
			switch classifyHDHiveShareTarget(shareURL) {
			case "offline":
				if cloud115Ready {
					tr, trErr := s.TransferCloud115Offline(r.Context(), Cloud115OfflineRequest{
						URL:       shareURL,
						TargetCID: folderID,
						MediaType: strings.TrimSpace(req.MediaType),
						TMDBID:    parseFlexibleTMDBID(req.TMDBID),
						Title:     strings.TrimSpace(req.Title),
						DryRun:    &liveDryRun,
					})
					if trErr != nil {
						writeDomainError(w, trErr)
						return
					}
					transferRes = tr
					msg = "已解锁并提交 115 离线下载任务"
				} else if requireTransfer {
					writeDomainError(w, fmt.Errorf("%w: 解锁链接为离线资源，但当前未配置 115 Cookie", ErrDependencyNotConfigured))
					return
				}
			case "quark":
				if quarkReady {
					job, trErr := s.SubmitQuark115Job(r.Context(), QuarkSubmitRequest{
						ShareURL:  shareURL,
						Passcode:  accessCode,
						TargetCID: folderID,
						DryRun:    &liveDryRun,
					})
					if trErr != nil {
						writeDomainError(w, trErr)
						return
					}
					if job.Status == "failed" {
						errMsg := strings.TrimSpace(job.LastError)
						if errMsg == "" {
							errMsg = "夸克转存任务执行失败"
						}
						writeDomainError(w, errors.New(errMsg))
						return
					}
					if !job.DryRun && (job.TotalItems == 0 || job.ProcessedItems == 0) {
						writeDomainError(w, errors.New("夸克分享未成功转存任何文件，请检查夸克 Cookie 与链接有效性"))
						return
					}
					transferRes = map[string]any{
						"backend": "quark115",
						"job":     job,
					}
					msg = "已解锁并提交夸克转存任务"
				} else if requireTransfer {
					writeDomainError(w, fmt.Errorf("%w: 解锁链接为夸克网盘，但当前未配置夸克 Cookie", ErrDependencyNotConfigured))
					return
				}
			case "cloud115":
				if cloud115Ready {
					tr, trErr := s.TransferCloud115Link(r.Context(), Cloud115TransferRequest{
						ShareURL:  shareURL,
						Passcode:  accessCode,
						TargetCID: folderID,
						MediaType: strings.TrimSpace(req.MediaType),
						DryRun:    &liveDryRun,
					})
					if trErr != nil {
						writeDomainError(w, trErr)
						return
					}
					transferRes = tr
					msg = "已解锁并转存到指定文件夹"
				} else if requireTransfer {
					writeDomainError(w, fmt.Errorf("%w: 解锁链接为 115 网盘，但当前未配置 115 Cookie", ErrDependencyNotConfigured))
					return
				}
			default:
				if requireTransfer {
					writeDomainError(w, fmt.Errorf("%w: 该影巢资源暂不支持自动转存（仅支持 115 分享、夸克分享及 magnet/ed2k 离线）", ErrInvalidArgument))
					return
				}
				msg = "已解锁资源（当前网盘类型暂不支持自动转存）"
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"dry_run":   dryRun,
		"slug":      slug,
		"folder_id": folderID,
		"unlock":    unlockRec,
		"transfer":  transferRes,
		"message":   msg,
	})
}

// POST /api/plugins/hdhive/transfer-folder
func (s *Service) handleHDHiveTransferFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FolderID   string `json:"folder_id"`
		CID        string `json:"cid"`
		FolderName string `json:"folder_name"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ctx := r.Context()
	folderID := firstNonEmpty(req.FolderID, req.CID)
	if folderID != "" {
		if _, err := s.SavePluginConfig(ctx, "hdhive", map[string]any{
			"default_folder_id":   folderID,
			"default_folder_name": strings.TrimSpace(req.FolderName),
		}, "admin"); err != nil {
			writeDomainError(w, err)
			return
		}
	} else {
		folderID = s.configString(ctx, "hdhive", "default_folder_id", "0")
	}

	folders, _ := s.ListCloud115Folders(ctx, "0")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"folder_id":   folderID,
		"folder_name": s.configString(ctx, "hdhive", "default_folder_name", ""),
		"folders":     folders,
		"message":     "转存目标目录已更新",
	})
}

// =========================================================================
// 2. fcloudpan compat handlers (4 endpoints — retired plugin graceful shim)
// =========================================================================

// GET /api/plugins/fcloudpan/account
func (s *Service) handleFCloudPanAccount(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"retired":    true,
		"configured": false,
		"account": map[string]any{
			"connected": false,
			"retired":   true,
			"message":   "FCloudPan 插件已归档停用",
		},
		"data": map[string]any{
			"connected": false,
			"retired":   true,
		},
	})
}

// POST /api/plugins/fcloudpan/account/checkin
func (s *Service) handleFCloudPanCheckin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DryRun *bool `json:"dry_run"`
	}
	_ = decodeOptionalJSON(r, &req)
	dryRun := s.resolveDryRun(req.DryRun)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"retired": true,
		"dry_run": dryRun,
		"checked": false,
		"message": "FCloudPan 已下线归档，未执行上游签到",
	})
}

// GET /api/plugins/fcloudpan/schedule
func (s *Service) handleFCloudPanSchedule(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"retired": true,
		"schedule": map[string]any{
			"enabled":  false,
			"cron":     "",
			"next_run": "",
			"retired":  true,
		},
		"data": map[string]any{
			"enabled":  false,
			"cron":     "",
			"next_run": "",
			"retired":  true,
		},
	})
}

// GET /api/plugins/fcloudpan/unlock-history
func (s *Service) handleFCloudPanUnlockHistory(w http.ResponseWriter, r *http.Request) {
	empty := []map[string]any{}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"retired": true,
		"history": empty,
		"items":   empty,
		"data":    empty,
		"total":   0,
	})
}

// =========================================================================
// 4. quark115 QR image compat handler (1 endpoint)
// =========================================================================

// GET /api/plugins/quark115/qr/{id}/image
func (s *Service) handleQuarkQRImage(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(chi.URLParam(r, "id"))
	if rawID == "" || strings.Contains(rawID, "..") || strings.ContainsAny(rawID, `/\`) || !reSafeQRID.MatchString(rawID) {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid qr id")
		return
	}
	pngBytes, err := renderDeterministicQRPNG(rawID, 200)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "image_error", "failed to render qr image")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(pngBytes)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pngBytes)
}

func renderDeterministicQRPNG(seed string, size int) ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	black := color.RGBA{R: 20, G: 24, B: 32, A: 255}

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.SetRGBA(x, y, white)
		}
	}

	const grid = 21
	const margin = 2
	cell := size / (grid + margin*2)
	if cell < 2 {
		cell = 2
	}
	offset := (size - cell*grid) / 2

	fillModule := func(gx, gy int) {
		for dy := 0; dy < cell; dy++ {
			for dx := 0; dx < cell; dx++ {
				px, py := offset+gx*cell+dx, offset+gy*cell+dy
				if px >= 0 && px < size && py >= 0 && py < size {
					img.SetRGBA(px, py, black)
				}
			}
		}
	}

	drawFinder := func(ox, oy int) {
		for y := 0; y < 7; y++ {
			for x := 0; x < 7; x++ {
				border := x == 0 || x == 6 || y == 0 || y == 6
				center := x >= 2 && x <= 4 && y >= 2 && y <= 4
				if border || center {
					fillModule(ox+x, oy+y)
				}
			}
		}
	}
	drawFinder(0, 0)
	drawFinder(grid-7, 0)
	drawFinder(0, grid-7)

	digest := sha256.Sum256([]byte("quark115-qr:" + seed))
	bitIdx := 0
	for gy := 0; gy < grid; gy++ {
		for gx := 0; gx < grid; gx++ {
			inFinder := (gx < 8 && gy < 8) || (gx >= grid-8 && gy < 8) || (gx < 8 && gy >= grid-8)
			if inFinder {
				continue
			}
			b := digest[(bitIdx/8)%len(digest)]
			if (b>>(uint(bitIdx)%8))&1 == 1 {
				fillModule(gx, gy)
			}
			bitIdx++
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// =========================================================================
// 5. re0-forwarder RSS compat handlers (6 endpoints)
// =========================================================================

// GET /api/plugins/re0-forwarder/rss/runs
func (s *Service) handleRe0RSSRuns(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	limit := parseIntQuery(r, "limit", 50)
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	runs := make([]compatRe0RSSRun, 0)
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		for i := len(s.compat.memRe0Runs) - 1; i >= 0 && len(runs) < limit; i-- {
			runs = append(runs, s.compat.memRe0Runs[i])
		}
		s.compat.mu.RUnlock()
	} else {
		rows, err := s.compat.reader.QueryContext(ctx, `
			SELECT id, trigger_type, status, dry_run, items_found, message, started_at, finished_at
			FROM re0_rss_runs ORDER BY id DESC LIMIT ?
		`, limit)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var run compatRe0RSSRun
			var dr int
			if rows.Scan(&run.ID, &run.TriggerType, &run.Status, &dr, &run.ItemsFound, &run.Message, &run.StartedAt, &run.FinishedAt) == nil {
				run.DryRun = dr != 0
				runs = append(runs, run)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"retired": true,
		"runs":    runs,
		"items":   runs,
		"data":    runs,
		"total":   len(runs),
	})
}

// GET /api/plugins/re0-forwarder/rss/schedule
func (s *Service) handleRe0RSSSchedule(w http.ResponseWriter, r *http.Request) {
	s.compat.mu.RLock()
	running := s.compat.memRe0Running
	s.compat.mu.RUnlock()
	sched := map[string]any{
		"enabled":  false,
		"running":  running,
		"cron":     "",
		"next_run": "",
		"retired":  true,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"retired":  true,
		"schedule": sched,
		"data":     sched,
	})
}

// GET /api/plugins/re0-forwarder/rss/telegram/monitor
func (s *Service) handleRe0RSSTelegramMonitor(w http.ResponseWriter, r *http.Request) {
	monitor := map[string]any{
		"enabled":  false,
		"running":  false,
		"channels": []any{},
		"retired":  true,
		"message":  "re0-forwarder 已下线归档，请改用 tg_channel_monitor 插件",
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"retired": true,
		"monitor": monitor,
		"data":    monitor,
	})
}

// POST /api/plugins/re0-forwarder/rss/run
func (s *Service) handleRe0RSSRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DryRun *bool `json:"dry_run"`
	}
	_ = decodeOptionalJSON(r, &req)
	dryRun := s.resolveDryRun(req.DryRun)
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	nowStr := formatSQLiteTime(s.nowFn())
	run := compatRe0RSSRun{
		TriggerType: "manual",
		Status:      "skipped_retired",
		DryRun:      dryRun,
		ItemsFound:  0,
		Message:     "re0-forwarder 已归档停用，未执行外部转发",
		StartedAt:   nowStr,
		FinishedAt:  nowStr,
	}

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		s.compat.memNextRe0RunID++
		run.ID = s.compat.memNextRe0RunID
		s.compat.memRe0Runs = append(s.compat.memRe0Runs, run)
		s.compat.mu.Unlock()
	} else {
		dr := 0
		if dryRun {
			dr = 1
		}
		res, err := s.compat.writer.ExecContext(ctx, `
			INSERT INTO re0_rss_runs (trigger_type, status, dry_run, items_found, message, started_at, finished_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
		`, run.TriggerType, run.Status, dr, run.ItemsFound, run.Message, run.StartedAt, run.FinishedAt)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		run.ID, _ = res.LastInsertId()
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"retired": true,
		"dry_run": dryRun,
		"run":     run,
		"data":    run,
		"message": run.Message,
	})
}

// POST /api/plugins/re0-forwarder/rss/stop
func (s *Service) handleRe0RSSStop(w http.ResponseWriter, r *http.Request) {
	s.compat.mu.Lock()
	s.compat.memRe0Running = false
	s.compat.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"stopped": true,
		"running": false,
		"message": "RSS 任务已停止",
	})
}

// POST /api/plugins/re0-forwarder/rss/telegram/preview
func (s *Service) handleRe0RSSTelegramPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Channel string `json:"channel"`
		Limit   int    `json:"limit"`
	}
	_ = decodeOptionalJSON(r, &req)
	empty := []map[string]any{}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"retired": true,
		"channel": strings.TrimSpace(req.Channel),
		"items":   empty,
		"data":    empty,
		"total":   0,
		"message": "re0-forwarder 已下线归档，预览返回空列表",
	})
}

// =========================================================================
// 8. user_backup WebDAV compat handlers (3 endpoints)
// =========================================================================

// GET /api/plugins/user_backup/webdav_list
func (s *Service) handleUserBackupWebDAVList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	enabled := s.configBool(ctx, "user_backup", "webdav_enabled", false)
	rawURL := s.configString(ctx, "user_backup", "webdav_url", "")
	empty := []map[string]any{}

	if !enabled || rawURL == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"success": true,
			"enabled": enabled,
			"backups": empty,
			"files":   empty,
			"data":    empty,
			"total":   0,
			"message": "WebDAV 未启用",
		})
		return
	}
	if err := validateExternalWebDAVURL(rawURL); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_url", err.Error())
		return
	}
	// In dry-run or without live WebDAV server calls, return safe empty list.
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"enabled": true,
		"dry_run": s.resolveDryRun(nil),
		"backups": empty,
		"files":   empty,
		"data":    empty,
		"total":   0,
	})
}

// POST /api/plugins/user_backup/webdav_download
func (s *Service) handleUserBackupWebDAVDownload(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Filename string `json:"filename"`
		DryRun   *bool  `json:"dry_run"`
	}
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	rawName := strings.TrimSpace(req.Filename)
	if rawName == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "缺少文件名")
		return
	}
	if strings.Contains(rawName, "..") || strings.Contains(rawName, "/") || strings.Contains(rawName, `\`) || strings.ContainsRune(rawName, 0) {
		writeDomainError(w, ErrPathTraversal)
		return
	}
	ext := strings.ToLower(filepath.Ext(rawName))
	if !allowedBackupExt[ext] {
		writeDomainError(w, ErrPathTraversal)
		return
	}

	ctx := r.Context()
	if strings.TrimSpace(s.backupDir) != "" {
		if _, _, err := s.resolveSafeBackupPath(rawName, false); err != nil {
			writeDomainError(w, err)
			return
		}
	}

	rawURL := s.configString(ctx, "user_backup", "webdav_url", "")
	if rawURL != "" {
		if err := validateExternalWebDAVURL(rawURL); err != nil {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_url", err.Error())
			return
		}
	}

	dryRun := s.resolveDryRun(req.DryRun)
	if dryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "success",
			"success":  true,
			"dry_run":  true,
			"filename": rawName,
			"data": map[string]any{
				"filename":   rawName,
				"local_path": rawName,
			},
			"message": "dry_run 模式：已校验文件名与 WebDAV 路径",
		})
		return
	}

	if !s.configBool(ctx, "user_backup", "webdav_enabled", false) || rawURL == "" {
		writeErrorJSON(w, http.StatusBadRequest, "webdav_not_enabled", "WebDAV 未启用")
		return
	}

	// If local backup exists already in backupDir, report metadata safely.
	if targetPath, cleanName, err := s.resolveSafeBackupPath(rawName, true); err == nil {
		if info, sErr := os.Stat(targetPath); sErr == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"status":     "success",
				"success":    true,
				"filename":   cleanName,
				"size_bytes": info.Size(),
				"data": map[string]any{
					"filename":   cleanName,
					"local_path": cleanName,
					"size":       info.Size(),
				},
				"message": fmt.Sprintf("备份文件 %s 已就绪", cleanName),
			})
			return
		}
	}
	writeErrorJSON(w, http.StatusServiceUnavailable, "webdav_unavailable", "远程 WebDAV 下载不可用")
}

// POST /api/plugins/user_backup/webdav_test
func (s *Service) handleUserBackupWebDAVTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL      string `json:"url"`
		User     string `json:"user"`
		Username string `json:"username"`
		Password string `json:"password"`
		DryRun   *bool  `json:"dry_run"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	ctx := r.Context()
	rawURL := firstNonEmpty(req.URL, s.configString(ctx, "user_backup", "webdav_url", ""))
	if rawURL == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "请输入 WebDAV 地址")
		return
	}
	if err := validateExternalWebDAVURL(rawURL); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_url", err.Error())
		return
	}
	dryRun := s.resolveDryRun(req.DryRun)
	if dryRun {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"success": true,
			"dry_run": true,
			"ok":      true,
			"message": "dry_run 模式：WebDAV 地址格式与安全校验通过",
		})
		return
	}

	// Never leak password in responses; perform a safe short-timeout PROPFIND/OPTIONS probe.
	client := &http.Client{Timeout: 5 * time.Second}
	probeReq, err := http.NewRequestWithContext(ctx, http.MethodOptions, rawURL, nil)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_url", "无效的 WebDAV 地址")
		return
	}
	user := firstNonEmpty(
		req.User,
		req.Username,
		s.configString(ctx, "user_backup", "webdav_user", ""),
		s.configString(ctx, "user_backup", "webdav_username", ""),
	)
	pwd := strings.TrimSpace(req.Password)
	if isPlaceholderValue(pwd, "") {
		// Preserve stored encrypted secret without exposing it.
		if row, gErr := s.store.getRawConfig(ctx, "user_backup"); gErr == nil {
			if storedPwd, ok := row.Config["webdav_password"].(string); ok {
				if plain, ok := s.cipher.decrypt(storedPwd); ok {
					pwd = plain
				}
			}
		}
	}
	if user != "" {
		probeReq.SetBasicAuth(user, pwd)
	}
	resp, err := client.Do(probeReq)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"success": false,
			"ok":      false,
			"message": "连接失败: " + logx.RedactInlineSecrets(err.Error()),
		})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"success": false,
			"ok":      false,
			"message": "认证失败，请检查用户名密码",
		})
		return
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"success": true,
			"ok":      true,
			"message": "WebDAV 连接成功",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "error",
		"success": false,
		"ok":      false,
		"message": fmt.Sprintf("连接失败: HTTP %d", resp.StatusCode),
	})
}

func validateExternalWebDAVURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("WebDAV URL 必须是合法的 http/https 地址")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || host == "metadata.google.internal" {
		return errors.New("禁止访问本地或元数据地址")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsPrivate() {
			return errors.New("禁止访问内网或回环地址")
		}
	}
	return nil
}

// =========================================================================
// 9. view_report compat handlers (3 endpoints)
// =========================================================================

func validateReportType(raw string) (string, bool) {
	rt := strings.ToLower(strings.TrimSpace(raw))
	switch rt {
	case "daily", "weekly", "monthly", "yearly":
		return rt, true
	default:
		return "", false
	}
}

func defaultReportTypeConfig(rt string) map[string]any {
	period := "yesterday"
	cronExpr := "0 9 * * *"
	switch rt {
	case "weekly":
		period = "last_week"
		cronExpr = "0 9 * * 1"
	case "monthly":
		period = "last_month"
		cronExpr = "0 9 1 * *"
	case "yearly":
		period = "last_year"
		cronExpr = "0 9 1 1 *"
	}
	cfg := map[string]any{
		"report_type":       rt,
		"enabled":           false,
		"period":            period,
		"cron":              cronExpr,
		"theme":             "cinema",
		"style":             "poster",
		"poster":            true,
		"channels":          "telegram,wecom",
		"push_channels":     false,
		"push_groups":       false,
		"show_stats":        true,
		"show_top_users":    true,
		"show_top_tv":       true,
		"show_top_movies":   true,
		"show_avg_daily":    true,
		"exclude_libraries": []string{},
		"top_users_limit":   5,
		"top_content_limit": 10,
	}
	syncReportPrefixedKeys(rt, cfg)
	return cfg
}

var viewReportBaseKeys = []string{
	"enabled", "period", "cron", "poster", "theme", "channels",
	"push_channels", "push_groups", "show_stats", "show_top_users",
	"show_top_tv", "show_top_movies", "show_avg_daily",
}

func syncReportPrefixedKeys(rt string, cfg map[string]any) {
	prefix := rt + "_"
	for _, k := range viewReportBaseKeys {
		pk := prefix + k
		if v, ok := cfg[pk]; ok {
			cfg[k] = v
		} else if v, ok := cfg[k]; ok {
			cfg[pk] = v
		}
	}
}

func normalizeIncomingReportKeys(rt string, body map[string]any) map[string]any {
	out := cloneMap(body)
	prefix := rt + "_"
	for _, k := range viewReportBaseKeys {
		pk := prefix + k
		if v, ok := out[pk]; ok {
			out[k] = v
		} else if v, ok := out[k]; ok {
			out[pk] = v
		}
	}
	return out
}

// GET /api/plugins/view_report/preview/{report_type}/poster
func (s *Service) handleViewReportPreviewPoster(w http.ResponseWriter, r *http.Request) {
	rt, ok := validateReportType(chi.URLParam(r, "report_type"))
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的报告类型")
		return
	}
	theme := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("theme")))
	switch theme {
	case "aurora", "editorial", "theater", "ticket", "cinema", "waterfall", "grid", "list", "poster", "neon", "sunset", "ocean", "forest":
	default:
		theme = "cinema"
	}

	pngBytes, err := renderReportPosterPNG(rt, theme)
	if err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "poster_error", "海报生成失败")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(pngBytes)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pngBytes)
}

func renderReportPosterPNG(reportType, theme string) ([]byte, error) {
	const width, height = 360, 480
	img := image.NewRGBA(image.Rect(0, 0, width, height))

	var topC, botC, accent color.RGBA
	switch theme {
	case "aurora":
		topC = color.RGBA{R: 76, G: 29, B: 149, A: 255}
		botC = color.RGBA{R: 13, G: 148, B: 136, A: 255}
		accent = color.RGBA{R: 94, G: 234, B: 212, A: 255}
	case "editorial":
		topC = color.RGBA{R: 245, G: 242, B: 235, A: 255}
		botC = color.RGBA{R: 254, G: 226, B: 226, A: 255}
		accent = color.RGBA{R: 220, G: 38, B: 38, A: 255}
	case "theater":
		topC = color.RGBA{R: 15, G: 15, B: 18, A: 255}
		botC = color.RGBA{R: 68, G: 47, B: 20, A: 255}
		accent = color.RGBA{R: 251, G: 191, B: 36, A: 255}
	case "ticket":
		topC = color.RGBA{R: 254, G: 243, B: 199, A: 255}
		botC = color.RGBA{R: 253, G: 164, B: 175, A: 255}
		accent = color.RGBA{R: 225, G: 29, B: 72, A: 255}
	case "neon":
		topC = color.RGBA{R: 26, G: 11, B: 46, A: 255}
		botC = color.RGBA{R: 74, G: 20, B: 140, A: 255}
		accent = color.RGBA{R: 0, G: 229, B: 255, A: 255}
	case "sunset":
		topC = color.RGBA{R: 67, G: 20, B: 7, A: 255}
		botC = color.RGBA{R: 194, G: 65, B: 12, A: 255}
		accent = color.RGBA{R: 253, G: 186, B: 116, A: 255}
	case "ocean":
		topC = color.RGBA{R: 12, G: 36, B: 68, A: 255}
		botC = color.RGBA{R: 14, G: 116, B: 144, A: 255}
		accent = color.RGBA{R: 103, G: 232, B: 249, A: 255}
	case "forest":
		topC = color.RGBA{R: 14, G: 47, B: 32, A: 255}
		botC = color.RGBA{R: 22, G: 101, B: 52, A: 255}
		accent = color.RGBA{R: 134, G: 239, B: 172, A: 255}
	case "waterfall", "grid", "list", "poster":
		topC = color.RGBA{R: 30, G: 41, B: 59, A: 255}
		botC = color.RGBA{R: 51, G: 65, B: 85, A: 255}
		accent = color.RGBA{R: 56, G: 189, B: 248, A: 255}
	default: // cinema
		topC = color.RGBA{R: 18, G: 20, B: 30, A: 255}
		botC = color.RGBA{R: 42, G: 46, B: 68, A: 255}
		accent = color.RGBA{R: 245, G: 158, B: 11, A: 255}
	}

	for y := 0; y < height; y++ {
		t := float64(y) / float64(height-1)
		c := color.RGBA{
			R: uint8(float64(topC.R)*(1-t) + float64(botC.R)*t),
			G: uint8(float64(topC.G)*(1-t) + float64(botC.G)*t),
			B: uint8(float64(topC.B)*(1-t) + float64(botC.B)*t),
			A: 255,
		}
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, c)
		}
	}

	// Draw decorative header bar & report card blocks.
	for y := 28; y < 36; y++ {
		for x := 28; x < width-28; x++ {
			img.SetRGBA(x, y, accent)
		}
	}
	cardColor := color.RGBA{R: 255, G: 255, B: 255, A: 35}
	_ = reportType
	for _, bandY := range []int{90, 210, 330} {
		for y := bandY; y < bandY+90; y++ {
			for x := 28; x < width-28; x++ {
				bg := img.RGBAAt(x, y)
				alpha := float64(cardColor.A) / 255.0
				img.SetRGBA(x, y, color.RGBA{
					R: uint8(float64(bg.R)*(1-alpha) + float64(cardColor.R)*alpha),
					G: uint8(float64(bg.G)*(1-alpha) + float64(cardColor.G)*alpha),
					B: uint8(float64(bg.B)*(1-alpha) + float64(cardColor.B)*alpha),
					A: 255,
				})
			}
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// GET /api/plugins/view_report/report_config/{report_type}
func (s *Service) handleViewReportGetReportConfig(w http.ResponseWriter, r *http.Request) {
	rt, ok := validateReportType(chi.URLParam(r, "report_type"))
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的报告类型")
		return
	}
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	cfg := defaultReportTypeConfig(rt)
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		if saved, exists := s.compat.memReportConfigs[rt]; exists {
			for k, v := range saved {
				cfg[k] = v
			}
		}
		s.compat.mu.RUnlock()
	} else {
		var raw string
		if err := s.compat.reader.QueryRowContext(ctx, `SELECT config_json FROM view_report_configs WHERE report_type = ?`, rt).Scan(&raw); err == nil {
			var saved map[string]any
			if json.Unmarshal([]byte(raw), &saved) == nil {
				for k, v := range saved {
					cfg[k] = v
				}
			}
		}
	}

	syncReportPrefixedKeys(rt, cfg)
	sanitized := sanitizeConfigMap(cfg, s.cipher)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"report_type": rt,
		"config":      sanitized,
		"data": map[string]any{
			"report_type": rt,
			"values":      sanitized,
		},
	})
}

// POST /api/plugins/view_report/report_config/{report_type}
func (s *Service) handleViewReportSaveReportConfig(w http.ResponseWriter, r *http.Request) {
	rt, ok := validateReportType(chi.URLParam(r, "report_type"))
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "无效的报告类型")
		return
	}
	var body map[string]any
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", "无效的请求数据")
		return
	}
	if wrapped, ok := body["config"].(map[string]any); ok && len(body) <= 2 {
		body = wrapped
	}

	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	existing := defaultReportTypeConfig(rt)
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		if saved, exists := s.compat.memReportConfigs[rt]; exists {
			existing = cloneMap(saved)
		}
		s.compat.mu.RUnlock()
	} else {
		var raw string
		if err := s.compat.reader.QueryRowContext(ctx, `SELECT config_json FROM view_report_configs WHERE report_type = ?`, rt).Scan(&raw); err == nil {
			var saved map[string]any
			if json.Unmarshal([]byte(raw), &saved) == nil {
				for k, v := range saved {
					existing[k] = v
				}
			}
		}
	}

	merged, err := mergeAndEncryptConfigMap(existing, normalizeIncomingReportKeys(rt, body), s.cipher)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	merged["report_type"] = rt
	syncReportPrefixedKeys(rt, merged)
	nowStr := formatSQLiteTime(s.nowFn())

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		s.compat.memReportConfigs[rt] = merged
		s.compat.mu.Unlock()
	} else {
		rawBytes, _ := json.Marshal(merged)
		if _, err := s.compat.writer.ExecContext(ctx, `
			INSERT INTO view_report_configs (report_type, config_json, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(report_type) DO UPDATE SET
				config_json = excluded.config_json,
				updated_at = excluded.updated_at
		`, rt, string(rawBytes), nowStr); err != nil {
			writeDomainError(w, err)
			return
		}
	}

	s.store.appendLog(ctx, "view_report", "info", fmt.Sprintf("updated report_config for %s", rt))
	sanitized := sanitizeConfigMap(merged, s.cipher)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"success":     true,
		"report_type": rt,
		"message":     "配置已更新",
		"config":      sanitized,
		"data": map[string]any{
			"report_type": rt,
			"values":      sanitized,
		},
	})
}

// ---------------- Compat Helpers ----------------

func parseCompatBoolInt(v any, fallback int) int {
	switch val := v.(type) {
	case bool:
		if val {
			return 1
		}
		return 0
	case float64:
		if val != 0 {
			return 1
		}
		return 0
	case int:
		if val != 0 {
			return 1
		}
		return 0
	case int64:
		if val != 0 {
			return 1
		}
		return 0
	case string:
		low := strings.ToLower(strings.TrimSpace(val))
		if low == "1" || low == "true" || low == "yes" {
			return 1
		}
		if low == "0" || low == "false" || low == "no" {
			return 0
		}
		return fallback
	default:
		return fallback
	}
}

func asInt(v any) (int, bool) {
	switch val := v.(type) {
	case float64:
		return int(val), true
	case int:
		return val, true
	case int64:
		return int(val), true
	case string:
		i, err := strconv.Atoi(strings.TrimSpace(val))
		return i, err == nil
	default:
		return 0, false
	}
}
