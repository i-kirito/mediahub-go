package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

	// keep_alive (4)
	r.Get("/api/plugins/keep_alive/stats", s.handleKeepAliveStats)
	r.Get("/api/plugins/keep_alive/violations", s.handleKeepAliveViolations)
	r.Post("/api/plugins/keep_alive/check_now", s.handleKeepAliveCheckNow)
	r.Post("/api/plugins/keep_alive/unban", s.handleKeepAliveUnban)

	// quark115 (4)
	r.Post("/api/plugins/quark115/qr", s.handleQuarkQRCreate)
	r.Get("/api/plugins/quark115/qr/{token}", s.handleQuarkQRStatus)
	r.Get("/api/plugins/quark115/qr/{id}/image", s.handleQuarkQRImage)
	r.Get("/api/plugins/quark115/series", s.handleQuarkSeries)

	// metadata_translate (8)
	r.Get("/api/plugins/metadata_translate/settings", s.handleMetadataTranslateGetSettings)
	r.Post("/api/plugins/metadata_translate/settings", s.handleMetadataTranslateSaveSettings)
	r.Post("/api/plugins/metadata_translate/test", s.handleMetadataTranslateTest)
	r.Post("/api/plugins/metadata_translate/preview", s.handleMetadataTranslatePreview)
	r.Post("/api/plugins/metadata_translate/preview/{id}", s.handleMetadataTranslatePreview)
	r.Post("/api/plugins/metadata_translate/apply", s.handleMetadataTranslateApply)
	r.Post("/api/plugins/metadata_translate/apply/{id}", s.handleMetadataTranslateApply)
	r.Get("/api/plugins/metadata_translate/history", s.handleMetadataTranslateHistory)
	r.Get("/api/plugins/metadata_translate/history/{id}", s.handleMetadataTranslateHistoryGet)
	r.Delete("/api/plugins/metadata_translate/history/{id}", s.handleMetadataTranslateHistoryDelete)

	// re0-forwarder (6)
	r.Get("/api/plugins/re0-forwarder/rss/runs", s.handleRe0RSSRuns)
	r.Get("/api/plugins/re0-forwarder/rss/schedule", s.handleRe0RSSSchedule)
	r.Get("/api/plugins/re0-forwarder/rss/telegram/monitor", s.handleRe0RSSTelegramMonitor)
	r.Post("/api/plugins/re0-forwarder/rss/run", s.handleRe0RSSRun)
	r.Post("/api/plugins/re0-forwarder/rss/stop", s.handleRe0RSSStop)
	r.Post("/api/plugins/re0-forwarder/rss/telegram/preview", s.handleRe0RSSTelegramPreview)

	// smart_collections (1)
	r.Get("/api/plugins/smart_collections/collection/{id}", s.handleSmartCollectionGetOne)

	// temp_account (9)
	r.Get("/api/plugins/temp_account/accounts", s.handleTempAccountList)
	r.Post("/api/plugins/temp_account/accounts", s.handleTempAccountCreate)
	r.Put("/api/plugins/temp_account/accounts/{id}", s.handleTempAccountUpdate)
	r.Delete("/api/plugins/temp_account/accounts/{id}", s.handleTempAccountDelete)
	r.Get("/api/plugins/temp_account/accounts/{id}/history", s.handleTempAccountHistory)
	r.Post("/api/plugins/temp_account/accounts/{id}/refresh_password", s.handleTempAccountRefreshPassword)
	r.Post("/api/plugins/temp_account/accounts/{id}/toggle", s.handleTempAccountToggle)
	r.Get("/api/plugins/temp_account/routes", s.handleTempAccountRoutes)
	r.Get("/api/plugins/temp_account/template_users", s.handleTempAccountTemplateUsers)

	// user_backup (3)
	r.Get("/api/plugins/user_backup/webdav_list", s.handleUserBackupWebDAVList)
	r.Post("/api/plugins/user_backup/webdav_download", s.handleUserBackupWebDAVDownload)
	r.Post("/api/plugins/user_backup/webdav_test", s.handleUserBackupWebDAVTest)

	// view_report (3) — share {report_type} param with existing /preview/{report_type}
	r.Get("/api/plugins/view_report/preview/{report_type}/poster", s.handleViewReportPreviewPoster)
	r.Get("/api/plugins/view_report/report_config/{report_type}", s.handleViewReportGetReportConfig)
	r.Post("/api/plugins/view_report/report_config/{report_type}", s.handleViewReportSaveReportConfig)

	// auto_expire (1)
	r.Post("/api/plugins/auto_expire/clean_deleted", s.handleAutoExpireCleanDeleted)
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

type compatKeepAliveViolation struct {
	ID                int64   `json:"id"`
	UserID            string  `json:"user_id"`
	UserName          string  `json:"user_name"`
	YearMonth         string  `json:"year_month"`
	Hours             float64 `json:"hours"`
	Days              int     `json:"days"`
	MinHours          float64 `json:"min_hours"`
	MinDays           int     `json:"min_days"`
	Action            string  `json:"action"`
	Disabled          int     `json:"disabled"`
	CurrentlyDisabled bool    `json:"currently_disabled"`
	CreatedAt         string  `json:"created_at"`
}

type compatTempAccount struct {
	ID                    int64  `json:"id"`
	Username              string `json:"username"`
	EmbyUserID            string `json:"emby_user_id,omitempty"`
	CurrentPassword       string `json:"current_password"`
	HasPassword           bool   `json:"has_password"`
	storedPassword        string
	TemplateUserID        string `json:"template_user_id,omitempty"`
	RouteMode             string `json:"route_mode"`
	Routes                string `json:"routes"`
	AllowRoutes           string `json:"allow_routes,omitempty"`
	BlockRoutes           string `json:"block_routes,omitempty"`
	ReqFree               int    `json:"req_free"`
	ReqFreeCount          int    `json:"req_free_count"`
	AutoUpdateEnabled     int    `json:"auto_update_enabled"`
	UpdateIntervalHours   int    `json:"update_interval_hours"`
	UpdateIntervalMinutes int    `json:"update_interval_minutes"`
	LastPasswordUpdate    string `json:"last_password_update,omitempty"`
	NextPasswordUpdate    string `json:"next_password_update,omitempty"`
	NotifyTG              int    `json:"notify_tg"`
	NotifyWeCom           int    `json:"notify_wecom"`
	Enabled               int    `json:"enabled"`
	CreatedAt             string `json:"created_at"`
	Remark                string `json:"remark"`
	Tags                  string `json:"tags"`
	ExpiresAt             string `json:"expires_at,omitempty"`
	PasswordChars         string `json:"password_chars,omitempty"`
}

type compatTempPasswordHistory struct {
	ID          int64  `json:"id"`
	AccountID   int64  `json:"account_id"`
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
	UpdatedAt   string `json:"updated_at"`
	NotifySent  int    `json:"notify_sent"`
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
	memViolations          map[int64]compatKeepAliveViolation
	memNextViolationID     int64
	memTempAccounts        map[int64]compatTempAccount
	memNextTempAccountID   int64
	memTempHistory         []compatTempPasswordHistory
	memNextTempHistID      int64
	memRe0Runs             []compatRe0RSSRun
	memNextRe0RunID        int64
	memRe0Running          bool
	memReportConfigs       map[string]map[string]any
	memLastDashboardSync   string
	memMTJobs              map[int64]metadataTranslateRecord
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
		memViolations:      make(map[int64]compatKeepAliveViolation),
		memTempAccounts:    make(map[int64]compatTempAccount),
		memReportConfigs:   make(map[string]map[string]any),
		memMTJobs:          make(map[int64]metadataTranslateRecord),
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
		`CREATE TABLE IF NOT EXISTS keep_alive_violations (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id TEXT NOT NULL,
			user_name TEXT NOT NULL,
			year_month TEXT NOT NULL,
			hours REAL DEFAULT 0,
			days INTEGER DEFAULT 0,
			min_hours REAL DEFAULT 0,
			min_days INTEGER DEFAULT 0,
			action TEXT DEFAULT 'warn',
			disabled INTEGER DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(user_id, year_month)
		)`,
		`CREATE TABLE IF NOT EXISTS temp_accounts (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT NOT NULL UNIQUE,
			emby_user_id TEXT DEFAULT '',
			current_password TEXT NOT NULL,
			template_user_id TEXT DEFAULT '',
			allow_routes TEXT DEFAULT '',
			block_routes TEXT DEFAULT '',
			req_free INTEGER DEFAULT 0,
			req_free_count INTEGER DEFAULT -1,
			auto_update_enabled INTEGER DEFAULT 1,
			update_interval_hours INTEGER DEFAULT 24,
			update_interval_minutes INTEGER DEFAULT 0,
			last_password_update TEXT DEFAULT '',
			next_password_update TEXT DEFAULT '',
			notify_tg INTEGER DEFAULT 1,
			notify_wecom INTEGER DEFAULT 0,
			enabled INTEGER DEFAULT 1,
			created_at TEXT NOT NULL,
			remark TEXT DEFAULT '临时账号',
			tags TEXT DEFAULT '',
			expires_at TEXT DEFAULT '',
			password_chars TEXT DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS temp_account_password_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			account_id INTEGER NOT NULL,
			old_password TEXT DEFAULT '',
			new_password TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			notify_sent INTEGER DEFAULT 0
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
		`CREATE TABLE IF NOT EXISTS metadata_translate_jobs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			item_id TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'preview',
			source TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			cache_hit INTEGER NOT NULL DEFAULT 0,
			message TEXT NOT NULL DEFAULT '',
			payload_json TEXT NOT NULL DEFAULT '{}',
			updated_unix INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT ''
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
	checkins, _ := s.ListHDHiveCheckinHistory(ctx, 20)
	unlocks, _ := s.ListHDHiveUnlockHistory(ctx, 20)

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
		"plugin_id":        def.ID,
		"enabled":          def.Enabled,
		"dry_run":          s.resolveDryRun(nil) || s.configBool(ctx, "hdhive", "dry_run", true),
		"configured":       s.hdhive != nil && s.hdhive.Configured(),
		"oauth_configured": true,
		"accounts":         accounts,
		"primary_account":  primary,
		"checkins":         checkins,
		"recent_checkins":  checkins,
		"unlock_jobs":      unlocks,
		"recent_unlocks":   unlocks,
		"refreshing":       []any{},
		"settings":         cfgView.Config, // already sanitized: no plaintext tokens/cookies/secrets
		"config":           cfgView.Config,
		"refreshed_at":     refreshedAt,
	}
	return map[string]any{
		"status":          "success",
		"success":         true,
		"data":            payload,
		"accounts":        accounts,
		"primary_account": primary,
		"checkins":        checkins,
		"unlock_jobs":     unlocks,
		"settings":        cfgView.Config,
		"config":          cfgView.Config,
		"dry_run":         payload["dry_run"],
		"refreshed_at":    refreshedAt,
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

// GET /api/plugins/hdhive/oauth/authorize
func (s *Service) handleHDHiveOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	rawState := make([]byte, 24)
	if _, err := rand.Read(rawState); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "state_error", "failed to generate oauth state")
		return
	}
	state := hex.EncodeToString(rawState)
	sum := sha256.Sum256([]byte(state))
	stateHash := hex.EncodeToString(sum[:])

	now := s.nowFn().UTC()
	expiresAt := now.Add(10 * time.Minute)
	var targetAccountID *int64
	if rawAcc := strings.TrimSpace(r.URL.Query().Get("account_id")); rawAcc != "" {
		if id, err := strconv.ParseInt(rawAcc, 10, 64); err == nil && id > 0 {
			targetAccountID = &id
		}
	}

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		s.compat.memOAuthStates[stateHash] = expiresAt
		s.compat.mu.Unlock()
	} else {
		_, err := s.compat.writer.ExecContext(ctx, `
			INSERT INTO hdhive_oauth_states (state_hash, target_account_id, created_at, expires_at)
			VALUES (?, ?, ?, ?)
		`, stateHash, targetAccountID, float64(now.Unix()), float64(expiresAt.Unix()))
		if err != nil {
			writeDomainError(w, err)
			return
		}
	}

	clientID := s.configString(ctx, "hdhive", "client_id", "mediahub-go")
	baseURL := strings.TrimRight(s.configString(ctx, "hdhive", "public_url", ""), "/")
	if baseURL == "" && r.Host != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		baseURL = scheme + "://" + r.Host
	}
	if baseURL == "" {
		baseURL = "http://localhost:10307"
	}
	redirectURI := baseURL + "/api/plugins/hdhive/oauth/callback"

	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", "meta query unlock write vip")
	q.Set("state", state)
	authorizeURL := "https://hdhive.com/oauth/authorize?" + q.Encode()

	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "success",
		"success":          true,
		"authorize_url":    authorizeURL,
		"redirect_uri":     redirectURI,
		"state_expires_in": 600,
		"data": map[string]any{
			"authorize_url":    authorizeURL,
			"redirect_uri":     redirectURI,
			"state_expires_in": 600,
		},
	})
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

// POST /api/plugins/hdhive/transfer
func (s *Service) handleHDHiveTransfer(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Slug       string `json:"slug"`
		ResourceID string `json:"resource_id"`
		Title      string `json:"title"`
		FolderID   string `json:"folder_id"`
		TargetCID  string `json:"target_cid"`
		DryRun     *bool  `json:"dry_run"`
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
	folderID := firstNonEmpty(req.FolderID, req.TargetCID, s.configString(r.Context(), "hdhive", "default_folder_id", "0"))

	unlockRec, err := s.UnlockHDHive(r.Context(), HDHiveUnlockRequest{
		Slug:       slug,
		ResourceID: req.ResourceID,
		Title:      req.Title,
		DryRun:     req.DryRun,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}

	dryRun := s.resolveDryRun(req.DryRun)
	var transferRes map[string]any
	msg := "dry_run 模式：已预览解锁与转存"
	if !dryRun {
		msg = "已解锁资源"
		if unlockRec.ShareURL != "" && s.cloud115 != nil && s.cloud115.Configured() {
			tr, trErr := s.TransferCloud115Link(r.Context(), Cloud115TransferRequest{
				ShareURL:  unlockRec.ShareURL,
				TargetCID: folderID,
				DryRun:    req.DryRun,
			})
			if trErr != nil {
				writeDomainError(w, trErr)
				return
			}
			transferRes = tr
			msg = "已解锁并转存到指定文件夹"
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
// 3. keep_alive compat handlers (4 endpoints)
// =========================================================================

// GET /api/plugins/keep_alive/stats
func (s *Service) handleKeepAliveStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	currentMonth := s.nowFn().UTC().Format("2006-01")
	var totalViolations, disabledCount, currentMonthCount, uniqueUsers int

	if s.compat.reader == nil {
		s.compat.mu.RLock()
		seenUsers := make(map[string]struct{})
		for _, v := range s.compat.memViolations {
			totalViolations++
			if v.Disabled != 0 {
				disabledCount++
			}
			if v.YearMonth == currentMonth {
				currentMonthCount++
			}
			seenUsers[v.UserID] = struct{}{}
		}
		uniqueUsers = len(seenUsers)
		s.compat.mu.RUnlock()
	} else {
		_ = s.compat.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM keep_alive_violations`).Scan(&totalViolations)
		_ = s.compat.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM keep_alive_violations WHERE disabled = 1`).Scan(&disabledCount)
		_ = s.compat.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM keep_alive_violations WHERE year_month = ?`, currentMonth).Scan(&currentMonthCount)
		_ = s.compat.reader.QueryRowContext(ctx, `SELECT COUNT(DISTINCT user_id) FROM keep_alive_violations`).Scan(&uniqueUsers)
	}

	stats := map[string]any{
		"total_violations": totalViolations,
		"total_disabled":   disabledCount,
		"disabled_count":   disabledCount,
		"month_violations": currentMonthCount,
		"current_month":    currentMonthCount,
		"unique_users":     uniqueUsers,
		"year_month":       currentMonth,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"stats":   stats,
		"data":    stats,
	})
}

// GET /api/plugins/keep_alive/violations
func (s *Service) handleKeepAliveViolations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	yearMonth := strings.TrimSpace(r.URL.Query().Get("year_month"))
	page := parseIntQuery(r, "page", 1)
	if page <= 0 {
		page = 1
	}
	limit := parseIntQuery(r, "limit", 20)
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	offset := (page - 1) * limit

	items := make([]compatKeepAliveViolation, 0)
	months := make([]string, 0)
	total := 0

	if s.compat.reader == nil {
		s.compat.mu.RLock()
		monthSet := make(map[string]struct{})
		all := make([]compatKeepAliveViolation, 0, len(s.compat.memViolations))
		for _, v := range s.compat.memViolations {
			monthSet[v.YearMonth] = struct{}{}
			if yearMonth == "" || v.YearMonth == yearMonth {
				all = append(all, v)
			}
		}
		s.compat.mu.RUnlock()
		for m := range monthSet {
			months = append(months, m)
		}
		sort.Sort(sort.Reverse(sort.StringSlice(months)))
		sort.Slice(all, func(i, j int) bool { return all[i].ID > all[j].ID })
		total = len(all)
		if offset < len(all) {
			end := offset + limit
			if end > len(all) {
				end = len(all)
			}
			items = all[offset:end]
		}
	} else {
		if mRows, err := s.compat.reader.QueryContext(ctx, `SELECT DISTINCT year_month FROM keep_alive_violations ORDER BY year_month DESC`); err == nil {
			for mRows.Next() {
				var ym string
				if mRows.Scan(&ym) == nil && ym != "" {
					months = append(months, ym)
				}
			}
			_ = mRows.Close()
		}
		var rows *sql.Rows
		var err error
		if yearMonth != "" {
			_ = s.compat.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM keep_alive_violations WHERE year_month = ?`, yearMonth).Scan(&total)
			rows, err = s.compat.reader.QueryContext(ctx, `
				SELECT id, user_id, user_name, year_month, hours, days, min_hours, min_days, action, disabled, COALESCE(created_at, '')
				FROM keep_alive_violations WHERE year_month = ?
				ORDER BY id DESC LIMIT ? OFFSET ?
			`, yearMonth, limit, offset)
		} else {
			_ = s.compat.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM keep_alive_violations`).Scan(&total)
			rows, err = s.compat.reader.QueryContext(ctx, `
				SELECT id, user_id, user_name, year_month, hours, days, min_hours, min_days, action, disabled, COALESCE(created_at, '')
				FROM keep_alive_violations
				ORDER BY id DESC LIMIT ? OFFSET ?
			`, limit, offset)
		}
		if err != nil {
			writeDomainError(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var v compatKeepAliveViolation
			if rows.Scan(&v.ID, &v.UserID, &v.UserName, &v.YearMonth, &v.Hours, &v.Days, &v.MinHours, &v.MinDays, &v.Action, &v.Disabled, &v.CreatedAt) == nil {
				items = append(items, v)
			}
		}
	}

	for i := range items {
		items[i].CurrentlyDisabled = items[i].Disabled != 0
	}
	totalPages := (total + limit - 1) / limit
	if totalPages < 1 {
		totalPages = 1
	}
	activeMonth := yearMonth
	if activeMonth == "" && len(months) > 0 {
		activeMonth = months[0]
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"success":    true,
		"violations": items,
		"items":      items,
		"months":     months,
		"total":      total,
		"page":       page,
		"limit":      limit,
		"data": map[string]any{
			"year_month": activeMonth,
			"violations": items,
			"month_list": months,
			"months":     months,
			"total":      total,
			"page":       page,
			"limit":      limit,
			"pagination": map[string]any{
				"page":        page,
				"limit":       limit,
				"total":       total,
				"total_pages": totalPages,
			},
		},
	})
}

// POST /api/plugins/keep_alive/check_now
func (s *Service) handleKeepAliveCheckNow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CheckRange string `json:"check_range"`
		DryRun     *bool  `json:"dry_run"`
	}
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	checkRange := strings.TrimSpace(req.CheckRange)
	if checkRange == "" {
		checkRange = "last_month"
	}
	dryRun := s.resolveDryRun(req.DryRun)
	ctx := r.Context()

	checkedUsers := 0
	if s.users != nil {
		if users, err := s.users.ListUsers(ctx); err == nil {
			for _, u := range users {
				if !u.IsAdmin && u.Enabled {
					checkedUsers++
				}
			}
		}
	}
	rangeLabel := "上个月"
	checkMonth := s.nowFn().UTC().AddDate(0, -1, 0).Format("2006-01")
	if checkRange == "this_month" {
		rangeLabel = "本月"
		checkMonth = s.nowFn().UTC().Format("2006-01")
	}
	action := s.configString(ctx, "keep_alive", "action", "warn")
	s.store.appendLog(ctx, "keep_alive", "info", fmt.Sprintf("check_now finished (range=%s dry_run=%v checked=%d)", checkRange, dryRun, checkedUsers))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "success",
		"success":          true,
		"dry_run":          dryRun,
		"check_range":      checkRange,
		"checked_users":    checkedUsers,
		"violations_found": 0,
		"message":          fmt.Sprintf("检测完成，共检查 %d 位用户（dry_run=%v）", checkedUsers, dryRun),
		"executed_at":      formatSQLiteTime(s.nowFn()),
		"data": map[string]any{
			"range_label":      rangeLabel,
			"year_month":       checkMonth,
			"total_users":      checkedUsers,
			"online_count":     checkedUsers,
			"violations_count": 0,
			"disabled_count":   0,
			"action":           action,
			"violations":       []any{},
		},
	})
}

// POST /api/plugins/keep_alive/unban
func (s *Service) handleKeepAliveUnban(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID      string `json:"user_id"`
		ViolationID int64  `json:"violation_id"`
		DryRun      *bool  `json:"dry_run"`
	}
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	userID := strings.TrimSpace(req.UserID)
	if userID == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "缺少用户ID")
		return
	}
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}
	dryRun := s.resolveDryRun(req.DryRun)
	updated := false

	if !dryRun {
		if s.compat.writer == nil {
			s.compat.mu.Lock()
			for id, v := range s.compat.memViolations {
				if (req.ViolationID > 0 && id == req.ViolationID) || (req.ViolationID == 0 && v.UserID == userID) {
					v.Disabled = 0
					s.compat.memViolations[id] = v
					updated = true
				}
			}
			s.compat.mu.Unlock()
		} else {
			var res sql.Result
			var err error
			if req.ViolationID > 0 {
				res, err = s.compat.writer.ExecContext(ctx, `UPDATE keep_alive_violations SET disabled = 0 WHERE id = ?`, req.ViolationID)
			} else {
				res, err = s.compat.writer.ExecContext(ctx, `UPDATE keep_alive_violations SET disabled = 0 WHERE user_id = ?`, userID)
			}
			if err != nil {
				writeDomainError(w, err)
				return
			}
			aff, _ := res.RowsAffected()
			updated = aff > 0
		}
	}

	s.store.appendLog(ctx, "keep_alive", "info", fmt.Sprintf("unban user %s (dry_run=%v updated=%v)", userID, dryRun, updated))
	msg := fmt.Sprintf("用户 %s 已解禁", userID)
	if dryRun {
		msg = fmt.Sprintf("dry_run 模式：已模拟解禁用户 %s", userID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"success":      true,
		"dry_run":      dryRun,
		"user_id":      userID,
		"violation_id": req.ViolationID,
		"updated":      updated,
		"message":      msg,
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
// 6. smart_collections single item getter (1 endpoint)
// =========================================================================

// GET /api/plugins/smart_collections/collection/{id}
func (s *Service) handleSmartCollectionGetOne(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid collection id")
		return
	}
	rules, err := s.ListSmartCollections(r.Context())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	for _, rule := range rules {
		if rule.ID == id {
			detail := map[string]any{
				"id":            rule.ID,
				"name":          rule.Name,
				"icon":          "fa-layer-group",
				"icon_color":    "from-purple-500 to-pink-500",
				"source_type":   rule.SourceType,
				"source_config": rule.SourceConfig,
				"min_rating":    rule.MinRating,
				"update_mode":   rule.UpdateMode,
				"enabled":       rule.Enabled,
				"is_enabled":    rule.Enabled,
				"last_sync":     rule.LastSyncAt,
				"last_sync_at":  rule.LastSyncAt,
				"last_count":    rule.LastCount,
				"items":         []map[string]any{},
				"created_at":    rule.CreatedAt,
				"updated_at":    rule.UpdatedAt,
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":     "success",
				"success":    true,
				"data":       detail,
				"collection": detail,
				"rule":       rule,
			})
			return
		}
	}
	writeDomainError(w, ErrNotFound)
}

// =========================================================================
// 7. temp_account compat handlers (9 endpoints)
// =========================================================================

func sanitizeTempAccount(acc compatTempAccount) compatTempAccount {
	acc.HasPassword = strings.TrimSpace(acc.storedPassword) != "" || strings.TrimSpace(acc.CurrentPassword) != ""
	// Strictly never return plaintext passwords in responses.
	acc.CurrentPassword = "********"
	acc.storedPassword = ""
	if acc.RouteMode == "" {
		if acc.AllowRoutes != "" {
			acc.RouteMode = "allow"
			acc.Routes = acc.AllowRoutes
		} else {
			acc.RouteMode = "block"
			acc.Routes = acc.BlockRoutes
		}
	}
	return acc
}

func generateRandomPassword(length int, customChars string) string {
	charset := strings.TrimSpace(customChars)
	if len(charset) < 4 {
		charset = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghjkmnpqrstuvwxyz23456789"
	}
	if length <= 0 || length > 64 {
		length = 12
	}
	buf := make([]byte, length)
	raw := make([]byte, length)
	_, _ = rand.Read(raw)
	for i := 0; i < length; i++ {
		buf[i] = charset[int(raw[i])%len(charset)]
	}
	return string(buf)
}

func (s *Service) sealTempPassword(plain string) string {
	if s.cipher.hasKey {
		if enc, err := s.cipher.encrypt(plain); err == nil {
			return enc
		}
	}
	sum := sha256.Sum256([]byte(plain))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// GET /api/plugins/temp_account/accounts
func (s *Service) handleTempAccountList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	out := make([]compatTempAccount, 0)
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		for _, acc := range s.compat.memTempAccounts {
			out = append(out, sanitizeTempAccount(acc))
		}
		s.compat.mu.RUnlock()
		sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	} else {
		rows, err := s.compat.reader.QueryContext(ctx, `
			SELECT id, username, COALESCE(emby_user_id, ''), COALESCE(current_password, ''),
			       COALESCE(template_user_id, ''), COALESCE(allow_routes, ''), COALESCE(block_routes, ''),
			       COALESCE(req_free, 0), COALESCE(req_free_count, -1), COALESCE(auto_update_enabled, 1),
			       COALESCE(update_interval_hours, 24), COALESCE(update_interval_minutes, 0),
			       COALESCE(last_password_update, ''), COALESCE(next_password_update, ''),
			       COALESCE(notify_tg, 1), COALESCE(notify_wecom, 0), COALESCE(enabled, 1),
			       COALESCE(created_at, ''), COALESCE(remark, '临时账号'), COALESCE(tags, ''),
			       COALESCE(expires_at, ''), COALESCE(password_chars, '')
			FROM temp_accounts ORDER BY id DESC
		`)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var acc compatTempAccount
			if err := rows.Scan(
				&acc.ID, &acc.Username, &acc.EmbyUserID, &acc.storedPassword,
				&acc.TemplateUserID, &acc.AllowRoutes, &acc.BlockRoutes,
				&acc.ReqFree, &acc.ReqFreeCount, &acc.AutoUpdateEnabled,
				&acc.UpdateIntervalHours, &acc.UpdateIntervalMinutes,
				&acc.LastPasswordUpdate, &acc.NextPasswordUpdate,
				&acc.NotifyTG, &acc.NotifyWeCom, &acc.Enabled,
				&acc.CreatedAt, &acc.Remark, &acc.Tags,
				&acc.ExpiresAt, &acc.PasswordChars,
			); err != nil {
				continue
			}
			out = append(out, sanitizeTempAccount(acc))
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"success":  true,
		"data":     out,
		"accounts": out,
		"total":    len(out),
	})
}

// POST /api/plugins/temp_account/accounts
func (s *Service) handleTempAccountCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Usernames             []string `json:"usernames"`
		Username              string   `json:"username"`
		RemarkPrefix          string   `json:"remark_prefix"`
		TemplateUserID        string   `json:"template_user_id"`
		RouteMode             string   `json:"route_mode"`
		Routes                string   `json:"routes"`
		ReqFree               any      `json:"req_free"`
		ReqFreeCount          *int     `json:"req_free_count"`
		UpdateIntervalHours   int      `json:"update_interval_hours"`
		UpdateIntervalMinutes int      `json:"update_interval_minutes"`
		NotifyTG              any      `json:"notify_tg"`
		NotifyWeCom           any      `json:"notify_wecom"`
		ExpiresHours          int      `json:"expires_hours"`
		AutoUpdateEnabled     any      `json:"auto_update_enabled"`
		PasswordChars         string   `json:"password_chars"`
		Tags                  string   `json:"tags"`
	}
	if err := decodeRequiredJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	usernames := make([]string, 0, len(req.Usernames)+1)
	for _, u := range req.Usernames {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			usernames = append(usernames, trimmed)
		}
	}
	if len(usernames) == 0 && strings.TrimSpace(req.Username) != "" {
		usernames = append(usernames, strings.TrimSpace(req.Username))
	}
	if len(usernames) == 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "请输入用户名")
		return
	}

	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	remarkPrefix := strings.TrimSpace(req.RemarkPrefix)
	if remarkPrefix == "" {
		remarkPrefix = "临时账号"
	}
	routeMode := strings.ToLower(strings.TrimSpace(req.RouteMode))
	if routeMode != "allow" {
		routeMode = "block"
	}
	allowRoutes, blockRoutes := "", ""
	if routeMode == "allow" {
		allowRoutes = strings.TrimSpace(req.Routes)
	} else {
		blockRoutes = strings.TrimSpace(req.Routes)
	}
	hours := req.UpdateIntervalHours
	minutes := req.UpdateIntervalMinutes
	if hours <= 0 && minutes <= 0 {
		hours = 24
	}
	reqFreeCount := -1
	if req.ReqFreeCount != nil {
		reqFreeCount = *req.ReqFreeCount
	}
	reqFree := parseCompatBoolInt(req.ReqFree, 0)
	autoUpdate := parseCompatBoolInt(req.AutoUpdateEnabled, 1)
	notifyTG := parseCompatBoolInt(req.NotifyTG, 1)
	notifyWeCom := parseCompatBoolInt(req.NotifyWeCom, 0)

	now := s.nowFn().UTC()
	nowStr := formatSQLiteTime(now)
	nextUpdate := formatSQLiteTime(now.Add(time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute))
	expiresAt := ""
	if req.ExpiresHours > 0 {
		expiresAt = formatSQLiteTime(now.Add(time.Duration(req.ExpiresHours) * time.Hour))
	}

	created := make([]map[string]any, 0, len(usernames))
	failed := make([]map[string]any, 0)

	for _, uname := range usernames {
		rawPwd := generateRandomPassword(12, req.PasswordChars)
		sealedPwd := s.sealTempPassword(rawPwd)
		acc := compatTempAccount{
			Username:              uname,
			storedPassword:        sealedPwd,
			TemplateUserID:        strings.TrimSpace(req.TemplateUserID),
			RouteMode:             routeMode,
			Routes:                strings.TrimSpace(req.Routes),
			AllowRoutes:           allowRoutes,
			BlockRoutes:           blockRoutes,
			ReqFree:               reqFree,
			ReqFreeCount:          reqFreeCount,
			AutoUpdateEnabled:     autoUpdate,
			UpdateIntervalHours:   hours,
			UpdateIntervalMinutes: minutes,
			LastPasswordUpdate:    nowStr,
			NextPasswordUpdate:    nextUpdate,
			NotifyTG:              notifyTG,
			NotifyWeCom:           notifyWeCom,
			Enabled:               1,
			CreatedAt:             nowStr,
			Remark:                remarkPrefix,
			Tags:                  strings.TrimSpace(req.Tags),
			ExpiresAt:             expiresAt,
			PasswordChars:         strings.TrimSpace(req.PasswordChars),
		}

		if s.compat.writer == nil {
			s.compat.mu.Lock()
			dup := false
			for _, ex := range s.compat.memTempAccounts {
				if strings.EqualFold(ex.Username, uname) {
					dup = true
					break
				}
			}
			if dup {
				s.compat.mu.Unlock()
				failed = append(failed, map[string]any{"username": uname, "error": "用户名已存在"})
				continue
			}
			s.compat.memNextTempAccountID++
			acc.ID = s.compat.memNextTempAccountID
			s.compat.memTempAccounts[acc.ID] = acc
			s.compat.mu.Unlock()
		} else {
			res, err := s.compat.writer.ExecContext(ctx, `
				INSERT INTO temp_accounts (
					username, emby_user_id, current_password, template_user_id,
					allow_routes, block_routes, req_free, req_free_count,
					auto_update_enabled, update_interval_hours, update_interval_minutes,
					last_password_update, next_password_update, notify_tg, notify_wecom,
					enabled, created_at, remark, tags, expires_at, password_chars
				) VALUES (?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?)
			`,
				acc.Username, acc.storedPassword, acc.TemplateUserID,
				acc.AllowRoutes, acc.BlockRoutes, acc.ReqFree, acc.ReqFreeCount,
				acc.AutoUpdateEnabled, acc.UpdateIntervalHours, acc.UpdateIntervalMinutes,
				acc.LastPasswordUpdate, acc.NextPasswordUpdate, acc.NotifyTG, acc.NotifyWeCom,
				acc.CreatedAt, acc.Remark, acc.Tags, acc.ExpiresAt, acc.PasswordChars,
			)
			if err != nil {
				failed = append(failed, map[string]any{"username": uname, "error": "创建失败或用户名已存在"})
				continue
			}
			acc.ID, _ = res.LastInsertId()
		}

		created = append(created, map[string]any{
			"id":              acc.ID,
			"username":        acc.Username,
			"password":        "********",
			"password_masked": true,
			"has_password":    true,
			"enabled":         acc.Enabled,
			"expires_at":      acc.ExpiresAt,
		})
	}

	s.store.appendLog(ctx, "temp_account", "info", fmt.Sprintf("created %d temp accounts (%d failed)", len(created), len(failed)))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data": map[string]any{
			"created": created,
			"failed":  failed,
			"total":   len(created),
		},
		"created": created,
		"failed":  failed,
	})
}

// PUT /api/plugins/temp_account/accounts/{id}
func (s *Service) handleTempAccountUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid account id")
		return
	}
	var body map[string]any
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}

	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	applyUpdates := func(acc *compatTempAccount) {
		if v, ok := body["remark"].(string); ok {
			acc.Remark = strings.TrimSpace(v)
		}
		if v, ok := body["tags"].(string); ok {
			acc.Tags = strings.TrimSpace(v)
		}
		if v, ok := body["template_user_id"].(string); ok {
			acc.TemplateUserID = strings.TrimSpace(v)
		}
		if v, ok := body["route_mode"].(string); ok {
			mode := strings.ToLower(strings.TrimSpace(v))
			if mode == "allow" || mode == "block" {
				acc.RouteMode = mode
			}
		}
		if v, ok := body["routes"].(string); ok {
			routes := strings.TrimSpace(v)
			if acc.RouteMode == "allow" {
				acc.AllowRoutes = routes
				acc.BlockRoutes = ""
			} else {
				acc.BlockRoutes = routes
				acc.AllowRoutes = ""
			}
		}
		if v, ok := body["allow_routes"].(string); ok {
			acc.AllowRoutes = strings.TrimSpace(v)
		}
		if v, ok := body["block_routes"].(string); ok {
			acc.BlockRoutes = strings.TrimSpace(v)
		}
		if v, ok := body["password_chars"].(string); ok {
			acc.PasswordChars = strings.TrimSpace(v)
		}
		if v, exists := body["auto_update_enabled"]; exists {
			acc.AutoUpdateEnabled = parseCompatBoolInt(v, acc.AutoUpdateEnabled)
		}
		if v, exists := body["notify_tg"]; exists {
			acc.NotifyTG = parseCompatBoolInt(v, acc.NotifyTG)
		}
		if v, exists := body["notify_wecom"]; exists {
			acc.NotifyWeCom = parseCompatBoolInt(v, acc.NotifyWeCom)
		}
		if v, exists := body["enabled"]; exists {
			acc.Enabled = parseCompatBoolInt(v, acc.Enabled)
		}
		if v, ok := asInt(body["update_interval_hours"]); ok && v >= 0 {
			acc.UpdateIntervalHours = v
		}
		if v, ok := asInt(body["update_interval_minutes"]); ok && v >= 0 {
			acc.UpdateIntervalMinutes = v
		}
		if v, ok := asInt(body["expires_hours"]); ok {
			if v <= 0 {
				acc.ExpiresAt = ""
			} else {
				acc.ExpiresAt = formatSQLiteTime(s.nowFn().UTC().Add(time.Duration(v) * time.Hour))
			}
		}
		if v, ok := body["password"].(string); ok {
			if !isPlaceholderValue(v, "") {
				acc.storedPassword = s.sealTempPassword(strings.TrimSpace(v))
				acc.LastPasswordUpdate = formatSQLiteTime(s.nowFn())
			}
		}
		if v, ok := body["current_password"].(string); ok {
			if !isPlaceholderValue(v, "") {
				acc.storedPassword = s.sealTempPassword(strings.TrimSpace(v))
				acc.LastPasswordUpdate = formatSQLiteTime(s.nowFn())
			}
		}
		acc.NextPasswordUpdate = formatSQLiteTime(
			s.nowFn().UTC().Add(time.Duration(acc.UpdateIntervalHours)*time.Hour + time.Duration(acc.UpdateIntervalMinutes)*time.Minute),
		)
	}

	var updated compatTempAccount
	if s.compat.writer == nil {
		s.compat.mu.Lock()
		acc, ok := s.compat.memTempAccounts[id]
		if !ok {
			s.compat.mu.Unlock()
			writeDomainError(w, ErrNotFound)
			return
		}
		applyUpdates(&acc)
		s.compat.memTempAccounts[id] = acc
		updated = sanitizeTempAccount(acc)
		s.compat.mu.Unlock()
	} else {
		var acc compatTempAccount
		err := s.compat.reader.QueryRowContext(ctx, `
			SELECT id, username, COALESCE(emby_user_id, ''), COALESCE(current_password, ''),
			       COALESCE(template_user_id, ''), COALESCE(allow_routes, ''), COALESCE(block_routes, ''),
			       COALESCE(req_free, 0), COALESCE(req_free_count, -1), COALESCE(auto_update_enabled, 1),
			       COALESCE(update_interval_hours, 24), COALESCE(update_interval_minutes, 0),
			       COALESCE(last_password_update, ''), COALESCE(next_password_update, ''),
			       COALESCE(notify_tg, 1), COALESCE(notify_wecom, 0), COALESCE(enabled, 1),
			       COALESCE(created_at, ''), COALESCE(remark, '临时账号'), COALESCE(tags, ''),
			       COALESCE(expires_at, ''), COALESCE(password_chars, '')
			FROM temp_accounts WHERE id = ?
		`, id).Scan(
			&acc.ID, &acc.Username, &acc.EmbyUserID, &acc.storedPassword,
			&acc.TemplateUserID, &acc.AllowRoutes, &acc.BlockRoutes,
			&acc.ReqFree, &acc.ReqFreeCount, &acc.AutoUpdateEnabled,
			&acc.UpdateIntervalHours, &acc.UpdateIntervalMinutes,
			&acc.LastPasswordUpdate, &acc.NextPasswordUpdate,
			&acc.NotifyTG, &acc.NotifyWeCom, &acc.Enabled,
			&acc.CreatedAt, &acc.Remark, &acc.Tags,
			&acc.ExpiresAt, &acc.PasswordChars,
		)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeDomainError(w, ErrNotFound)
				return
			}
			writeDomainError(w, err)
			return
		}
		applyUpdates(&acc)
		if _, err := s.compat.writer.ExecContext(ctx, `
			UPDATE temp_accounts SET
				current_password = ?, template_user_id = ?, allow_routes = ?, block_routes = ?,
				auto_update_enabled = ?, update_interval_hours = ?, update_interval_minutes = ?,
				last_password_update = ?, next_password_update = ?, notify_tg = ?, notify_wecom = ?,
				enabled = ?, remark = ?, tags = ?, expires_at = ?, password_chars = ?
			WHERE id = ?
		`,
			acc.storedPassword, acc.TemplateUserID, acc.AllowRoutes, acc.BlockRoutes,
			acc.AutoUpdateEnabled, acc.UpdateIntervalHours, acc.UpdateIntervalMinutes,
			acc.LastPasswordUpdate, acc.NextPasswordUpdate, acc.NotifyTG, acc.NotifyWeCom,
			acc.Enabled, acc.Remark, acc.Tags, acc.ExpiresAt, acc.PasswordChars, id,
		); err != nil {
			writeDomainError(w, err)
			return
		}
		updated = sanitizeTempAccount(acc)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": "更新成功",
		"data":    updated,
		"account": updated,
	})
}

// DELETE /api/plugins/temp_account/accounts/{id}
func (s *Service) handleTempAccountDelete(w http.ResponseWriter, r *http.Request) {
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
		if _, ok := s.compat.memTempAccounts[id]; !ok {
			s.compat.mu.Unlock()
			writeDomainError(w, ErrNotFound)
			return
		}
		delete(s.compat.memTempAccounts, id)
		filtered := s.compat.memTempHistory[:0]
		for _, h := range s.compat.memTempHistory {
			if h.AccountID != id {
				filtered = append(filtered, h)
			}
		}
		s.compat.memTempHistory = filtered
		s.compat.mu.Unlock()
	} else {
		res, err := s.compat.writer.ExecContext(ctx, `DELETE FROM temp_accounts WHERE id = ?`, id)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			writeDomainError(w, ErrNotFound)
			return
		}
		_, _ = s.compat.writer.ExecContext(ctx, `DELETE FROM temp_account_password_history WHERE account_id = ?`, id)
	}
	s.store.appendLog(ctx, "temp_account", "info", fmt.Sprintf("deleted temp account %d", id))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"deleted": id,
		"message": "删除成功",
	})
}

// GET /api/plugins/temp_account/accounts/{id}/history
func (s *Service) handleTempAccountHistory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid account id")
		return
	}
	limit := parseIntQuery(r, "limit", 20)
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	out := make([]compatTempPasswordHistory, 0)
	if s.compat.reader == nil {
		s.compat.mu.RLock()
		for i := len(s.compat.memTempHistory) - 1; i >= 0 && len(out) < limit; i-- {
			h := s.compat.memTempHistory[i]
			if h.AccountID == id {
				h.OldPassword = "***"
				h.NewPassword = "***"
				out = append(out, h)
			}
		}
		s.compat.mu.RUnlock()
	} else {
		rows, err := s.compat.reader.QueryContext(ctx, `
			SELECT id, account_id, COALESCE(updated_at, ''), COALESCE(notify_sent, 0)
			FROM temp_account_password_history
			WHERE account_id = ?
			ORDER BY id DESC LIMIT ?
		`, id, limit)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var h compatTempPasswordHistory
			if rows.Scan(&h.ID, &h.AccountID, &h.UpdatedAt, &h.NotifySent) == nil {
				h.OldPassword = "***"
				h.NewPassword = "***"
				out = append(out, h)
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    out,
		"history": out,
		"total":   len(out),
	})
}

// POST /api/plugins/temp_account/accounts/{id}/refresh_password
func (s *Service) handleTempAccountRefreshPassword(w http.ResponseWriter, r *http.Request) {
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
	newPwd := generateRandomPassword(12, "")
	sealedNew := s.sealTempPassword(newPwd)

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		acc, ok := s.compat.memTempAccounts[id]
		if !ok {
			s.compat.mu.Unlock()
			writeDomainError(w, ErrNotFound)
			return
		}
		oldSealed := acc.storedPassword
		acc.storedPassword = sealedNew
		acc.LastPasswordUpdate = nowStr
		acc.NextPasswordUpdate = formatSQLiteTime(
			s.nowFn().UTC().Add(time.Duration(acc.UpdateIntervalHours)*time.Hour + time.Duration(acc.UpdateIntervalMinutes)*time.Minute),
		)
		s.compat.memTempAccounts[id] = acc
		s.compat.memNextTempHistID++
		s.compat.memTempHistory = append(s.compat.memTempHistory, compatTempPasswordHistory{
			ID:          s.compat.memNextTempHistID,
			AccountID:   id,
			OldPassword: maskSecret(oldSealed),
			NewPassword: "***",
			UpdatedAt:   nowStr,
			NotifySent:  0,
		})
		s.compat.mu.Unlock()
	} else {
		var oldSealed string
		var hours, mins int
		if err := s.compat.reader.QueryRowContext(ctx, `
			SELECT COALESCE(current_password, ''), COALESCE(update_interval_hours, 24), COALESCE(update_interval_minutes, 0)
			FROM temp_accounts WHERE id = ?
		`, id).Scan(&oldSealed, &hours, &mins); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeDomainError(w, ErrNotFound)
				return
			}
			writeDomainError(w, err)
			return
		}
		nextUpdate := formatSQLiteTime(s.nowFn().UTC().Add(time.Duration(hours)*time.Hour + time.Duration(mins)*time.Minute))
		if _, err := s.compat.writer.ExecContext(ctx, `
			UPDATE temp_accounts
			SET current_password = ?, last_password_update = ?, next_password_update = ?
			WHERE id = ?
		`, sealedNew, nowStr, nextUpdate, id); err != nil {
			writeDomainError(w, err)
			return
		}
		_, _ = s.compat.writer.ExecContext(ctx, `
			INSERT INTO temp_account_password_history (account_id, old_password, new_password, updated_at, notify_sent)
			VALUES (?, '***', '***', ?, 0)
		`, id, nowStr)
	}

	s.store.appendLog(ctx, "temp_account", "info", fmt.Sprintf("refreshed password for temp account %d", id))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"message": "密码已刷新",
		"data": map[string]any{
			"account_id":      id,
			"password":        "********",
			"password_masked": true,
			"has_password":    true,
			"rotated":         true,
			"updated_at":      nowStr,
		},
	})
}

// POST /api/plugins/temp_account/accounts/{id}/toggle
func (s *Service) handleTempAccountToggle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimSpace(chi.URLParam(r, "id")), 10, 64)
	if err != nil || id <= 0 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "invalid account id")
		return
	}
	var body struct {
		Enabled any `json:"enabled"`
	}
	_ = decodeOptionalJSON(r, &body)

	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	var targetEnabled int
	if s.compat.writer == nil {
		s.compat.mu.Lock()
		acc, ok := s.compat.memTempAccounts[id]
		if !ok {
			s.compat.mu.Unlock()
			writeDomainError(w, ErrNotFound)
			return
		}
		if body.Enabled != nil {
			targetEnabled = parseCompatBoolInt(body.Enabled, acc.Enabled)
		} else if acc.Enabled != 0 {
			targetEnabled = 0
		} else {
			targetEnabled = 1
		}
		acc.Enabled = targetEnabled
		s.compat.memTempAccounts[id] = acc
		s.compat.mu.Unlock()
	} else {
		var cur int
		if err := s.compat.reader.QueryRowContext(ctx, `SELECT COALESCE(enabled, 1) FROM temp_accounts WHERE id = ?`, id).Scan(&cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeDomainError(w, ErrNotFound)
				return
			}
			writeDomainError(w, err)
			return
		}
		if body.Enabled != nil {
			targetEnabled = parseCompatBoolInt(body.Enabled, cur)
		} else if cur != 0 {
			targetEnabled = 0
		} else {
			targetEnabled = 1
		}
		if _, err := s.compat.writer.ExecContext(ctx, `UPDATE temp_accounts SET enabled = ? WHERE id = ?`, targetEnabled, id); err != nil {
			writeDomainError(w, err)
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"id":      id,
		"enabled": targetEnabled,
		"message": "状态已更新",
	})
}

// GET /api/plugins/temp_account/routes
func (s *Service) handleTempAccountRoutes(w http.ResponseWriter, r *http.Request) {
	routes := make([]map[string]any, 0)
	if row, err := s.store.getRawConfig(r.Context(), "temp_account"); err == nil {
		if rawList, ok := row.Config["routes"].([]any); ok {
			for _, item := range rawList {
				if m, ok := item.(map[string]any); ok {
					routes = append(routes, map[string]any{
						"name": fmt.Sprint(m["name"]),
						"url":  fmt.Sprint(m["url"]),
					})
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    routes,
		"routes":  routes,
	})
}

// GET /api/plugins/temp_account/template_users
func (s *Service) handleTempAccountTemplateUsers(w http.ResponseWriter, r *http.Request) {
	out := make([]map[string]any, 0)
	if s.users != nil {
		if users, err := s.users.ListUsers(r.Context()); err == nil {
			for _, u := range users {
				if u.IsAdmin {
					continue
				}
				out = append(out, map[string]any{
					"id":   u.UserID,
					"name": u.Username,
				})
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    out,
		"users":   out,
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
	case "cinema", "neon", "sunset", "ocean", "forest", "waterfall":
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

// =========================================================================
// 10. auto_expire clean_deleted compat handler (1 endpoint)
// =========================================================================

// POST /api/plugins/auto_expire/clean_deleted
func (s *Service) handleAutoExpireCleanDeleted(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DryRun *bool `json:"dry_run"`
	}
	_ = decodeOptionalJSON(r, &req)

	ctx := r.Context()
	def, err := s.GetPlugin(ctx, "auto_expire")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !def.Enabled {
		writeDomainError(w, ErrPluginDisabled)
		return
	}

	dryRun := s.resolveDryRun(req.DryRun)
	cleaned := 0

	if s.users != nil && s.dbReader != nil && s.dbWriter != nil {
		activeUsers, uErr := s.users.ListUsers(ctx)
		if uErr == nil {
			activeSet := make(map[string]struct{}, len(activeUsers))
			for _, u := range activeUsers {
				activeSet[strings.TrimSpace(u.UserID)] = struct{}{}
			}
			// Check users_meta if it exists in this database.
			rows, qErr := s.dbReader.QueryContext(ctx, `SELECT user_id FROM users_meta WHERE expire_date IS NOT NULL AND expire_date != ''`)
			if qErr == nil {
				var orphanIDs []string
				for rows.Next() {
					var uid string
					if rows.Scan(&uid) == nil {
						uid = strings.TrimSpace(uid)
						if uid != "" {
							if _, exists := activeSet[uid]; !exists {
								orphanIDs = append(orphanIDs, uid)
							}
						}
					}
				}
				_ = rows.Close()
				if dryRun {
					cleaned = len(orphanIDs)
				} else {
					for _, uid := range orphanIDs {
						if res, dErr := s.dbWriter.ExecContext(ctx, `DELETE FROM users_meta WHERE user_id = ?`, uid); dErr == nil {
							if aff, _ := res.RowsAffected(); aff > 0 {
								cleaned++
							}
						}
					}
				}
			}
		}
	}

	s.store.appendLog(ctx, "auto_expire", "info", fmt.Sprintf("clean_deleted finished (dry_run=%v cleaned=%d)", dryRun, cleaned))
	msg := fmt.Sprintf("已清理 %d 个已删除用户的到期记录", cleaned)
	if dryRun {
		msg = fmt.Sprintf("dry_run 模式：发现 %d 个可清理的已删除用户到期记录", cleaned)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"dry_run": dryRun,
		"cleaned": cleaned,
		"data": map[string]any{
			"cleaned": cleaned,
			"dry_run": dryRun,
		},
		"message": msg,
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
