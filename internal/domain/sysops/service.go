package sysops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/platform/logx"
)

// Option configures a sysops Service instance.
type Option func(*Service)

// WithMediaHubDB wires reader, writer, and optional filesystem path for mediahub.db.
func WithMediaHubDB(reader, writer *sql.DB, path string) Option {
	return func(s *Service) {
		s.mhReader = reader
		s.mhWriter = writer
		s.mhPath = path
	}
}

// WithTelemetryDB wires reader, writer, and optional filesystem path for telemetry.db.
func WithTelemetryDB(reader, writer *sql.DB, path string) Option {
	return func(s *Service) {
		s.telReader = reader
		s.telWriter = writer
		s.telPath = path
	}
}

// WithDBManager wires both mediahub.db and telemetry.db via DBManagerProvider.
func WithDBManager(mgr DBManagerProvider) Option {
	return func(s *Service) {
		if mgr == nil {
			return
		}
		mh := mgr.MediaHubDB()
		tel := mgr.TelemetryDB()
		s.mhReader, s.mhWriter, s.mhPath = mh.Reader, mh.Writer, mh.Path
		s.telReader, s.telWriter, s.telPath = tel.Reader, tel.Writer, tel.Path
	}
}

// WithEmbyProvider injects an Emby gateway provider.
func WithEmbyProvider(p EmbyProvider) Option {
	return func(s *Service) { s.emby = p }
}

// WithPlaybackProvider injects a read-only playback provider.
func WithPlaybackProvider(p PlaybackProvider) Option {
	return func(s *Service) { s.playback = p }
}

// WeatherFetcher resolves current weather + forecast for a city in legacy wttr-compatible shape.
type WeatherFetcher func(ctx context.Context, city string) (map[string]any, error)

// WithWeatherFetcher overrides the outbound weather source (primarily for tests/offline envs).
func WithWeatherFetcher(fn WeatherFetcher) Option {
	return func(s *Service) { s.weatherFetcher = fn }
}

// WithBackupDir sets the confined root directory for SQLite hot backups and restores.
func WithBackupDir(dir string) Option {
	return func(s *Service) { s.backupDir = strings.TrimSpace(dir) }
}

// WithDBRestoreHook injects a custom restore execution callback (e.g. close-replace-reopen).
func WithDBRestoreHook(hook DBRestoreHook) Option {
	return func(s *Service) { s.dbRestoreHook = hook }
}

// WithDryRun forces non-mutating DryRun protection across risk enforcement, DB restore,
// user policy/expiry mutations, and batch operations.
func WithDryRun(dryRun bool) Option {
	return func(s *Service) { s.dryRun = dryRun }
}

// WithResourceSearchers registers external resource search providers (e.g. hhkan plugin)
// that /api/global-search fans out to as a separate "resources" group.
func WithResourceSearchers(rs ...ResourceSearcher) Option {
	return func(s *Service) { s.resourceSearchers = append(s.resourceSearchers, rs...) }
}

// AttachResourceSearchers registers providers after construction (sysops.Service is built before
// plugins.Service in main).
func (s *Service) AttachResourceSearchers(rs ...ResourceSearcher) {
	s.resourceSearchers = append(s.resourceSearchers, rs...)
}

// WithInsightCacheTTL configures the TTL for /api/insight/* singleflight caching.
func WithInsightCacheTTL(ttl time.Duration) Option {
	return func(s *Service) {
		if ttl > 0 {
			s.insightCacheTTL = ttl
		}
	}
}

// WithClock overrides the UTC clock for deterministic testing.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.nowFn = now
		}
	}
}

// WithPrincipalResolver overrides how authenticated callers are extracted from requests.
func WithPrincipalResolver(fn func(*http.Request) (*auth.Principal, bool)) Option {
	return func(s *Service) { s.principalResolver = fn }
}

// WithLogger injects a structured logger.
func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) { s.logger = logger }
}

// WithChangelogPath configures an explicit CHANGELOG.md path for GET /api/release-notes.
func WithChangelogPath(path string) Option {
	return func(s *Service) { s.changelogPath = strings.TrimSpace(path) }
}

// WithConfigDir configures the config directory for legacy JSON config fallbacks (e.g. gaps-ai-llm.json).
func WithConfigDir(dir string) Option {
	return func(s *Service) { s.configDir = strings.TrimSpace(dir) }
}

// Service implements Stage 3C system operations and governance:
// audit, risk, insight, db_tools, users, invites, and batch operations.
type Service struct {
	mhReader  *sql.DB
	mhWriter  *sql.DB
	mhPath    string
	telReader *sql.DB
	telWriter *sql.DB
	telPath   string

	emby              EmbyProvider
	playback          PlaybackProvider
	weatherFetcher    WeatherFetcher
	backupDir         string
	dbRestoreHook     DBRestoreHook
	dryRun            bool
	resourceSearchers []ResourceSearcher
	insightCacheTTL   time.Duration
	insightCache      *ttlCache
	nowFn             func() time.Time
	principalResolver func(*http.Request) (*auth.Principal, bool)
	logger            *logx.Logger
	changelogPath     string
	configDir         string

	updateCheckProxy       string
	updateCheckRepo        string
	updateCheckImage       string
	updateCheckGitHubToken string
	updateCheckMu          sync.Mutex
	updateCheckResult      map[string]any
	updateCheckAt          time.Time

	libCatalogMu        sync.Mutex
	libCatalogCache     []EmbyLibraryInfo
	libCatalogExpiresAt time.Time

	store       *Store
	compatState *compatState
}

// NewService constructs a sysops Service. Zero-argument invocation remains valid.
func NewService(opts ...Option) *Service {
	s := &Service{
		insightCacheTTL: defaultInsightCacheTTL,
		nowFn:           func() time.Time { return time.Now().UTC() },
		compatState:     newCompatState(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.store = NewStore(s.mhReader, s.mhWriter, s.mhPath, s.telReader, s.telWriter, s.telPath, s.nowFn)
	s.insightCache = newTTLCache(s.insightCacheTTL, s.nowFn)
	return s
}

// EnsureSchema idempotently initializes all sysops tables and indexes in mediahub.db and telemetry.db.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.EnsureSchema(ctx)
}

// DryRun reports whether service-wide forced DryRun mode is enabled.
func (s *Service) DryRun() bool {
	return s != nil && s.dryRun
}

// MountRoutes registers all sysops governance HTTP endpoints on the given chi.Router.
// Caller (main admin router) wraps this group with CSRF + RequireAdmin middleware.
func (s *Service) MountRoutes(r chi.Router) {
	// 1. Audit Logs
	r.Get("/api/audit/logs", s.handleAuditLogs)
	r.Get("/api/audit/summary", s.handleAuditSummary)

	// 2. Concurrent Playback Risk Control
	r.Get("/api/risk/status", s.handleRiskStatus)
	r.Get("/api/risk/rules", s.handleGetRiskRules)
	r.Post("/api/risk/rules", s.handleUpdateRiskRules)
	r.Get("/api/risk/events", s.handleListRiskEvents)
	r.Post("/api/risk/check", s.handleCheckRisk)
	r.Post("/api/risk/users/{user_id}/unblock", s.handleUnblockRiskUser)

	// 3. Quality Insight
	r.Get("/api/insight/summary", s.handleInsightSummary)
	r.Get("/api/insight/codecs", s.handleInsightCodecs)
	r.Get("/api/insight/resolutions", s.handleInsightResolutions)
	r.Get("/api/insight/low-quality", s.handleInsightLowQuality)

	// 5. SQLite DB Maintenance & Hot Backup/Restore
	r.Get("/api/db/health", s.handleDBHealth)
	r.Get("/api/db/tables", s.handleDBTables)
	r.Post("/api/db/checkpoint", s.handleDBCheckpoint)
	r.Get("/api/db/backups", s.handleDBBackups)
	r.Post("/api/db/backup", s.handleDBBackup)
	r.Post("/api/db/restore", s.handleDBRestore)

	// 6. Users, Invites & Batch Operations
	r.Get("/api/users/list", s.handleListUsers)
	// Legacy frontend (static/js/messages.js) calls these literal paths; without explicit
	// routes chi matches them to /api/users/{id} and answers "user not found" (404).
	r.Get("/api/users/all", s.handleCompatUsersList)
	r.Get("/api/users/search", s.handleCompatUsersList)
	// Minimal user picker (id + display name + avatar tag) for pages that lack
	// the "users" permission. Registered before /api/users/{id}.
	r.Get("/api/users/directory", s.handleUserDirectory)
	r.Get("/api/users/{id}", s.handleGetUser)
	r.Post("/api/users/{id}/expiry", s.handleUpdateUserExpiry)
	r.Post("/api/users/{id}/policy", s.handleUpdateUserPolicy)

	r.Get("/api/invites/list", s.handleListInvites)
	r.Post("/api/invites/create", s.handleCreateInvite)
	r.Delete("/api/invites/{code}", s.handleDeleteInvite)

	r.Post("/api/operations/batch-renew", s.handleBatchRenew)
	r.Post("/api/operations/batch-disable", s.handleBatchDisable)

	// 7. Phase 2B-2 + 2C Frontend Compatibility Routes
	s.mountCompatRoutes(r)
}

func (s *Service) mountCompatRoutes(r chi.Router) {
	// P1:system_search (10)
	r.Get("/api/global-search", s.handleGlobalSearch)
	r.Get("/api/library/search", s.handleLibrarySearch)
	r.Get("/api/release-notes", s.handleReleaseNotes)
	r.Get("/api/system/version_check", s.handleSystemVersionCheck)
	r.Get("/api/system/logs", s.handleSystemLogs)
	r.Get("/api/system/network_check", s.handleSystemNetworkCheck)
	r.Get("/api/system/network_summary", s.handleSystemNetworkSummary)
	r.Get("/api/system/weather", s.handleSystemWeather)
	r.Post("/api/system/weather/refresh", s.handleSystemWeatherRefresh)
	r.Post("/api/system/debug", s.handleSystemDebug)
	r.Post("/api/system/restart", s.handleSystemRestart)

	// P2:audit (2)
	r.Get("/api/audit/actions", s.handleAuditActions)
	r.Get("/api/audit/stats", s.handleAuditStats)

	// P2:db_tools (6)
	r.Delete("/api/db/backup/{filename}", s.handleDBDeleteBackup)
	r.Get("/api/db/deep_check", s.handleDBDeepCheck)
	r.Get("/api/db/maintenance/status", s.handleDBMaintenanceStatus)
	r.Get("/api/db/migration/check", s.handleDBMigrationCheck)
	r.Post("/api/db/migrate", s.handleDBMigrate)
	r.Post("/api/db/repair", s.handleDBRepair)

	// P2:risk (9)
	r.Get("/api/risk/config", s.handleRiskGetConfig)
	r.Post("/api/risk/config", s.handleRiskSaveConfig)
	r.Get("/api/risk/logs", s.handleRiskLogs)
	r.Get("/api/risk/online", s.handleRiskOnline)
	r.Get("/api/risk/summary", s.handleRiskSummary)
	r.Get("/api/risk/user_status/{user_id}", s.handleRiskUserStatus)
	r.Post("/api/risk/ban", s.handleRiskBan)
	r.Post("/api/risk/kick", s.handleRiskKick)
	r.Post("/api/risk/unban", s.handleRiskUnban)

	// P2:operations (17)
	r.Get("/api/operations", s.handleOperationsOverview)
	r.Get("/api/operations/anomaly-diagnosis", s.handleOperationsAnomalyDiagnosis)
	r.Get("/api/operations/diagnostics", s.handleOperationsDiagnostics)
	r.Get("/api/operations/frontend-events", s.handleOperationsListFrontendEvents)
	r.Post("/api/operations/frontend-events", s.handleOperationsCreateFrontendEvent)
	r.Get("/api/operations/login-locks", s.handleOperationsLoginLocks)
	r.Post("/api/operations/login-locks/unlock", s.handleOperationsUnlockLoginLock)
	r.Post("/api/operations/login-locks/unlock-ip", s.handleOperationsUnlockLoginIP)
	r.Get("/api/operations/notifications", s.handleOperationsListNotifications)
	r.Get("/api/operations/notifications/{id}", s.handleOperationsGetNotification)
	r.Post("/api/operations/notifications/{id}/retry", s.handleOperationsRetryNotification)
	r.Get("/api/operations/proxy-diagnostics", s.handleOperationsProxyDiagnostics)
	r.Get("/api/operations/task-traces", s.handleOperationsTaskTraces)
	r.Get("/api/operations/webhooks", s.handleOperationsListWebhooks)
	r.Get("/api/operations/webhooks/{id}", s.handleOperationsGetWebhook)
	r.Post("/api/operations/webhooks/{id}/handler-retry", s.handleOperationsWebhookHandlerRetry)
	r.Post("/api/operations/webhooks/{id}/replay", s.handleOperationsWebhookReplay)

	// P2:other Admin subset + GET /api/users (34)
	r.Get("/api/users", s.handleCompatUsersList)
	r.Get("/api/routes", s.handleCompatRoutes)
	r.Get("/api/settings/ai-llm", s.handleGetAILLMSettings)
	r.Post("/api/settings/ai-llm", s.handleSaveAILLMSettings)
	r.Post("/api/settings/ai-llm/test", s.handleTestAILLMSettings)
	r.Post("/api/settings/fix_db", s.handleSettingsFixDB)
	r.Post("/api/settings/test_mp", s.handleSettingsTestMP)
	r.Post("/api/settings/test_proxy", s.handleSettingsTestProxy)
	r.Post("/api/settings/test_tmdb", s.handleSettingsTestTMDB)
	r.Get("/api/manage/audit_logs", s.handleManageAuditLogs)
	r.Get("/api/manage/invites", s.handleManageInvitesList)
	r.Get("/api/manage/invites/export", s.handleManageInvitesExport)
	r.Post("/api/manage/invite/gen", s.handleManageInviteGen)
	r.Post("/api/manage/invites/batch", s.handleManageInvitesBatch)
	r.Get("/api/manage/libraries", s.handleManageLibraries)
	r.Get("/api/manage/tags", s.handleManageListTags)
	r.Post("/api/manage/tags", s.handleManageCreateTag)
	r.Delete("/api/manage/tags/name/{name}", s.handleManageDeleteTagByName)
	r.Get("/api/manage/template/default", s.handleManageGetDefaultTemplate)
	r.Post("/api/manage/template/default", s.handleManageSetDefaultTemplate)
	r.Get("/api/manage/users", s.handleManageUsersList)
	r.Get("/api/manage/user/admin_list", s.handleManageAdminList)
	r.Get("/api/manage/user/{user_id}", s.handleManageGetUser)
	r.Delete("/api/manage/user/{user_id}", s.handleManageDeleteUser)
	r.Get("/api/manage/user/{user_id}/lifecycle", s.handleManageUserLifecycle)
	r.Post("/api/manage/user/check_delete_verified", s.handleManageCheckDeleteVerified)
	r.Post("/api/manage/user/image", s.handleManageUserImage)
	r.Post("/api/manage/user/library", s.handleManageUserLibrary)
	r.Post("/api/manage/user/new", s.handleManageUserNew)
	r.Post("/api/manage/user/pin", s.handleManageUserPin)
	r.Post("/api/manage/user/update", s.handleManageUserUpdate)
	r.Post("/api/manage/user/verify_password", s.handleManageVerifyPassword)
	r.Post("/api/manage/users/batch", s.handleManageUsersBatch)
	r.Post("/api/manage/users/batch/preview", s.handleManageUsersBatchPreview)
}

// Routes returns a standalone chi.Router mounted with all sysops routes.
func (s *Service) Routes() chi.Router {
	r := chi.NewRouter()
	s.MountRoutes(r)
	return r
}

// ---------------- Actor & HTTP Helpers ----------------

func (s *Service) resolveActor(r *http.Request) (userID, userName string) {
	if r == nil {
		return "system", "system"
	}
	var p *auth.Principal
	var ok bool
	if s != nil && s.principalResolver != nil {
		p, ok = s.principalResolver(r)
	} else {
		p, ok = auth.PrincipalFromContext(r.Context())
	}
	if ok && p != nil {
		return strings.TrimSpace(p.UserID), firstNonEmpty(p.Username, p.UserID, "admin")
	}
	return "system", "system"
}

func extractClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx > 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return xff
	}
	addr := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(addr); err == nil && host != "" {
		return host
	}
	return addr
}

func extractUserAgent(r *http.Request) string {
	if r == nil {
		return ""
	}
	return strings.TrimSpace(r.UserAgent())
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxBodyBytes {
		return errors.New("request body too large")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, dst)
}

func decodeRequiredJSON(r *http.Request, dst any) error {
	if r == nil || r.Body == nil {
		return errors.New("request body is required")
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return err
	}
	if len(raw) > maxBodyBytes {
		return errors.New("request body too large")
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return errors.New("request body is empty")
	}
	return json.Unmarshal(raw, dst)
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrConfirmationRequired):
		writeErrorJSON(w, http.StatusBadRequest, "confirmation_required", err.Error())
	case errors.Is(err, ErrDryRunBlocked):
		writeErrorJSON(w, http.StatusConflict, "dry_run_blocked", err.Error())
	case errors.Is(err, ErrPathTraversal):
		writeErrorJSON(w, http.StatusBadRequest, "invalid_path", err.Error())
	case errors.Is(err, ErrCorruptBackup):
		writeErrorJSON(w, http.StatusUnprocessableEntity, "corrupt_backup", err.Error())
	case errors.Is(err, ErrInviteExpired):
		writeErrorJSON(w, http.StatusGone, "invite_expired", err.Error())
	case errors.Is(err, ErrInviteExhausted):
		writeErrorJSON(w, http.StatusConflict, "invite_exhausted", err.Error())
	case errors.Is(err, ErrNotFound):
		writeErrorJSON(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, ErrInvalidArgument):
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
	case errors.Is(err, ErrDependencyNotConfigured):
		writeErrorJSON(w, http.StatusServiceUnavailable, "dependency_not_configured", err.Error())
	default:
		writeErrorJSON(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}

func writeErrorJSON(w http.ResponseWriter, code int, errCode, msg string) {
	writeJSON(w, code, map[string]any{
		"status": "error",
		"code":   errCode,
		"error":  msg,
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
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

func parseOptionalInt(raw string) *int {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	v, err := strconv.Atoi(trimmed)
	if err != nil {
		return nil
	}
	return &v
}

func parseBoolQuery(raw string) bool {
	v := strings.TrimSpace(strings.ToLower(raw))
	return v == "1" || v == "true" || v == "yes"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}
