package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/platform/logx"
)

const (
	defaultCalendarCacheTTL = time.Hour
	defaultSearchLimit      = 20
	maxSearchLimit          = 100
	defaultUsersLimit       = 50
	maxUsersLimit           = 200
	maxBodyBytes            = 1 << 20 // 1 MiB
)

var (
	ErrTaskNotFound       = errors.New("ops: task not found")
	ErrTaskAlreadyRunning = errors.New("ops: task is already running")
	ErrTaskNoHandler      = errors.New("ops: task has no executable handler")
)

type registeredTask struct {
	def     TaskDefinition
	handler TaskHandler
}

type namedSearchProvider struct {
	name     string
	provider MediaSearchProvider
}

// Option configures an ops Service instance.
type Option func(*Service)

// WithDB wires reader and writer handles for mediahub.db.
func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.dbReader = reader
		s.dbWriter = writer
	}
}

// WithEmbyUsers injects an Emby user directory provider.
func WithEmbyUsers(p EmbyUserProvider) Option {
	return func(s *Service) {
		s.embyUsers = p
	}
}

// WithEmbyTaskProvider injects an Emby scheduled-tasks provider for /api/tasks.
func WithEmbyTaskProvider(p EmbyTaskProvider) Option {
	return func(s *Service) { s.embyTasks = p }
}

// WithCalendarProvider injects a weekly TV calendar provider.
func WithCalendarProvider(p CalendarProvider) Option {
	return func(s *Service) {
		s.calendar = p
	}
}

// WithCalendarCacheTTL configures the TTL for GET /api/calendar/weekly caching.
func WithCalendarCacheTTL(ttl time.Duration) Option {
	return func(s *Service) {
		if ttl > 0 {
			s.calendarCacheTTL = ttl
		}
	}
}

// WithSearchProvider registers a named MediaSearchProvider (e.g. "emby", "tmdb", "local").
func WithSearchProvider(name string, p MediaSearchProvider) Option {
	return func(s *Service) {
		if p != nil {
			s.searchProviders = append(s.searchProviders, namedSearchProvider{
				name:     strings.ToLower(strings.TrimSpace(name)),
				provider: p,
			})
		}
	}
}

// WithTask registers a scheduled operational task definition and optional execution handler.
func WithTask(def TaskDefinition, handler TaskHandler) Option {
	return func(s *Service) {
		s.pendingTasks = append(s.pendingTasks, registeredTask{def: def, handler: handler})
	}
}

// WithDefaultTasks controls whether DefaultTaskDefinitions are pre-registered (default true).
func WithDefaultTasks(enabled bool) Option {
	return func(s *Service) {
		s.includeDefaultTasks = enabled
	}
}

// WithPrincipalResolver overrides how authenticated callers are resolved from HTTP requests.
// Defaults to auth.PrincipalFromContext(r.Context()).
func WithPrincipalResolver(fn func(*http.Request) (*auth.Principal, bool)) Option {
	return func(s *Service) {
		s.principalResolver = fn
	}
}

// WithLogger injects a structured logger.
func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// WithClock overrides the clock (useful in deterministic tests).
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// Service implements 115 forced binding gate controls, weekly TV calendar caching,
// global media search aggregation, and scheduled task management.
type Service struct {
	dbReader *sql.DB
	dbWriter *sql.DB

	store               *Store
	embyUsers           EmbyUserProvider
	embyTasks           EmbyTaskProvider
	calendar            CalendarProvider
	calendarCacheTTL    time.Duration
	calendarCache       *ttlCache
	searchProviders     []namedSearchProvider
	principalResolver   func(*http.Request) (*auth.Principal, bool)
	logger              *logx.Logger
	now                 func() time.Time
	includeDefaultTasks bool
	pendingTasks        []registeredTask

	gateMu      sync.Mutex
	tasksMu     sync.RWMutex
	tasks       map[string]*registeredTask
	taskOrder   []string
	runningTask map[string]bool
}

// NewService constructs an ops domain Service.
// Zero-argument invocation remains valid for lightweight/skeleton initialization.
func NewService(opts ...Option) *Service {
	s := &Service{
		calendarCacheTTL:    defaultCalendarCacheTTL,
		now:                 func() time.Time { return time.Now().UTC() },
		includeDefaultTasks: true,
		tasks:               make(map[string]*registeredTask),
		runningTask:         make(map[string]bool),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.store = NewStore(s.dbReader, s.dbWriter)
	s.calendarCache = newTTLCache(s.calendarCacheTTL, s.now)
	if s.includeDefaultTasks {
		for _, def := range DefaultTaskDefinitions() {
			s.RegisterTask(def, nil)
		}
	}
	for _, pt := range s.pendingTasks {
		s.RegisterTask(pt.def, pt.handler)
	}
	s.pendingTasks = nil
	return s
}

// EnsureSchema idempotently initializes all ops tables and indexes.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	if err := s.store.EnsureSchema(ctx); err != nil {
		return err
	}
	s.loadCalendarConfig(ctx)
	return nil
}

// loadCalendarConfig applies a persisted calendar_cache_ttl from kv_state when present.
func (s *Service) loadCalendarConfig(ctx context.Context) {
	if s == nil || s.dbReader == nil {
		return
	}
	var raw string
	if err := s.dbReader.QueryRowContext(ctx, `SELECT value_json FROM kv_state WHERE key = 'calendar_config'`).Scan(&raw); err != nil {
		return
	}
	var cfg struct {
		CalendarCacheTTL int `json:"calendar_cache_ttl"`
	}
	if json.Unmarshal([]byte(raw), &cfg) != nil || cfg.CalendarCacheTTL < 60 || cfg.CalendarCacheTTL > 86400 {
		return
	}
	s.calendarCacheTTL = time.Duration(cfg.CalendarCacheTTL) * time.Second
	if s.calendarCache != nil {
		s.calendarCache.SetTTL(s.calendarCacheTTL)
	}
}

// MountAdminRoutes registers admin/management endpoints intended for the main management listener.
// It strictly excludes user-portal-only routes unless mounted separately.
func (s *Service) MountAdminRoutes(r chi.Router) {
	r.Get("/api/115-playback-guard", s.handlePlaybackGuard)
	r.Get("/api/manage/115-binding/status", s.handleManage115Status)
	r.Get("/api/manage/115-binding/users", s.handleManage115Users)
	r.Get("/api/manage/115-binding/overview", s.handleManage115Overview)
	r.Post("/api/manage/115-binding/config", s.handleManage115Config)
	r.Post("/api/manage/115-binding/users/{user_id}/exempt", s.handleManage115Exempt)

	r.Get("/api/calendar/weekly", s.handleWeeklyCalendar)
	r.Get("/api/search", s.handleSearch)
	r.Get("/api/search/media", s.handleSearchMedia)

	r.Get("/api/tasks", s.handleListTasks)
	s.MountTasksCalendarCompatRoutes(r)
}

// MountUserBindingRoutes registers authenticated user-facing 115 binding endpoints without /api/calendar/weekly.
func (s *Service) MountUserBindingRoutes(r chi.Router) {
	r.Get("/api/user/115-binding/status", s.handleUser115Status)
	r.Get("/api/user/115-binding/login-reminder", s.handleUser115LoginReminder)
	r.Get("/api/user/115-binding/ui.js", s.handleUser115UIJS)
}

// MountUserRoutes registers user-facing routes safe for mounting on the isolated 10308 User Portal.
func (s *Service) MountUserRoutes(r chi.Router) {
	s.MountUserBindingRoutes(r)
	r.Get("/api/calendar/weekly", s.handleWeeklyCalendar)
}

// MountRoutes registers both admin and user routes on a unified router without duplicate route conflict.
func (s *Service) MountRoutes(r chi.Router) {
	s.MountAdminRoutes(r)
	s.MountUserBindingRoutes(r)
}

// RegisterTask registers or updates a scheduled task definition and optional execution handler.
func (s *Service) RegisterTask(def TaskDefinition, handler TaskHandler) {
	id := strings.TrimSpace(def.ID)
	if id == "" {
		id = strings.TrimSpace(def.Name)
	}
	if id == "" {
		return
	}
	def.ID = id
	if def.Name == "" {
		def.Name = id
	}
	if def.DisplayName == "" {
		def.DisplayName = def.Name
	}

	s.tasksMu.Lock()
	defer s.tasksMu.Unlock()
	if existing, ok := s.tasks[id]; ok {
		existing.def = def
		if handler != nil {
			existing.handler = handler
		}
		return
	}
	s.tasks[id] = &registeredTask{def: def, handler: handler}
	s.taskOrder = append(s.taskOrder, id)
}

// UpsertUser115Binding records or updates a user's 115 binding state (never storing cookies/secrets).
func (s *Service) UpsertUser115Binding(ctx context.Context, binding User115Binding) (User115Binding, error) {
	if strings.TrimSpace(binding.UserID) == "" {
		return User115Binding{}, errors.New("ops: user_id is required")
	}
	now := s.now().UTC()
	if binding.Bound && binding.BoundAt == "" {
		binding.BoundAt = now.Format(SQLiteTimeLayout)
	}
	if binding.GateState == "" {
		switch {
		case binding.Exempt:
			binding.GateState = "exempt"
		case binding.Bound:
			binding.GateState = "bound"
		default:
			binding.GateState = "pending_bind"
		}
	}
	return s.store.UpsertUserBinding(ctx, binding, now)
}

// EvaluatePlaybackGuard evaluates whether userID is permitted to play media under the 115 binding gate.
func (s *Service) EvaluatePlaybackGuard(ctx context.Context, userID string, callerIsAdmin bool) (PlaybackGuardResponse, error) {
	now := s.now().UTC()
	cfg, _, err := s.store.GetBindingGateConfig(ctx)
	if err != nil {
		return PlaybackGuardResponse{}, err
	}

	uid := strings.TrimSpace(userID)
	resp := PlaybackGuardResponse{
		Status:           "success",
		Enabled:          cfg.Enabled,
		UserID:           uid,
		EnforcementMode:  cfg.EnforcementMode,
		GracePeriodHours: cfg.GracePeriodHours,
		CheckedAt:        now.Format(SQLiteTimeLayout),
	}

	if !cfg.Enabled {
		resp.Allowed = true
		resp.Reason = "gate_disabled"
		return resp, nil
	}
	if uid == "" {
		resp.Allowed = false
		resp.Blocked = true
		resp.Reason = "missing_user_id"
		resp.Action = "bind_115"
		return resp, nil
	}

	rec, found, err := s.store.GetUserBinding(ctx, uid)
	if err != nil {
		return PlaybackGuardResponse{}, err
	}

	isAdmin := callerIsAdmin || rec.IsAdmin
	username := rec.Username
	if s.embyUsers != nil && (!isAdmin || username == "") {
		if eu, euErr := s.embyUsers.GetUser(ctx, uid); euErr == nil && eu != nil {
			if !isAdmin {
				isAdmin = eu.IsAdmin
			}
			if username == "" {
				username = eu.Name
			}
		}
	}
	if bind, ok := s.lookupRemoteUser115Binding(ctx, uid, username); ok {
		overlayRemoteBinding(&rec, bind)
	}

	resp.Bound = rec.Bound
	resp.Exempt = rec.Exempt

	if rec.Exempt {
		resp.Allowed = true
		resp.Reason = "exempt"
		return resp, nil
	}
	if cfg.ExemptAdmins && isAdmin {
		resp.Allowed = true
		resp.Exempt = true
		resp.Reason = "admin_exempt"
		return resp, nil
	}
	if rec.Bound {
		resp.Allowed = true
		resp.Reason = "bound"
		return resp, nil
	}

	if strings.EqualFold(cfg.EnforcementMode, "warn") {
		resp.Allowed = true
		resp.Warn = true
		resp.Reason = "binding_recommended"
		resp.Action = "bind_115"
		return resp, nil
	}

	if strings.EqualFold(cfg.EnforcementMode, "grace") && cfg.GracePeriodHours > 0 {
		firstSeen := now
		if found && rec.FirstSeenAt != "" {
			if parsed := parseFlexibleTime(rec.FirstSeenAt); !parsed.IsZero() {
				firstSeen = parsed
			}
		} else if !found {
			_, _ = s.store.UpsertUserBinding(ctx, User115Binding{
				UserID:      uid,
				GateState:   "pending_bind",
				FirstSeenAt: now.Format(SQLiteTimeLayout),
			}, now)
		}
		graceDeadline := firstSeen.Add(time.Duration(cfg.GracePeriodHours) * time.Hour)
		if now.Before(graceDeadline) {
			resp.Allowed = true
			resp.InGrace = true
			resp.Reason = "grace_period"
			resp.Action = "bind_115"
			return resp, nil
		}
	}

	resp.Allowed = false
	resp.Blocked = true
	resp.Reason = "115_binding_required"
	resp.Action = "bind_115"
	return resp, nil
}

// GetManage115Status returns global 115 gate config, user counts, and optional user guard check.
func (s *Service) GetManage115Status(ctx context.Context, userID string) (Manage115StatusResponse, error) {
	now := s.now().UTC()
	cfg, _, err := s.store.GetBindingGateConfig(ctx)
	if err != nil {
		return Manage115StatusResponse{}, err
	}
	users, _, err := s.collectMergedUsers(ctx, cfg, now)
	if err != nil {
		return Manage115StatusResponse{}, err
	}

	resp := Manage115StatusResponse{
		Status:     "success",
		Config:     cfg,
		TotalUsers: len(users),
		CheckedAt:  now.Format(SQLiteTimeLayout),
	}
	for _, u := range users {
		if u.Bound {
			resp.BoundUsers++
		} else {
			resp.UnboundUsers++
		}
		if u.Exempt {
			resp.ExemptUsers++
		}
		if u.Blocked {
			resp.BlockedUsers++
		}
	}
	if uid := strings.TrimSpace(userID); uid != "" {
		g, gErr := s.EvaluatePlaybackGuard(ctx, uid, false)
		if gErr == nil {
			resp.UserGuard = &g
		}
	}
	return resp, nil
}

// ListManage115Users returns paginated user binding statuses merged from Emby & SQLite.
func (s *Service) ListManage115Users(ctx context.Context, statusFilter, search string, limit, offset int) (Manage115UsersResponse, error) {
	now := s.now().UTC()
	limit = clampInt(limit, defaultUsersLimit, 1, maxUsersLimit)
	if offset < 0 {
		offset = 0
	}

	cfg, _, err := s.store.GetBindingGateConfig(ctx)
	if err != nil {
		return Manage115UsersResponse{}, err
	}
	users, warnings, err := s.collectMergedUsers(ctx, cfg, now)
	if err != nil {
		return Manage115UsersResponse{}, err
	}

	q := strings.ToLower(strings.TrimSpace(search))
	st := strings.ToLower(strings.TrimSpace(statusFilter))
	filtered := make([]User115Binding, 0, len(users))
	for _, u := range users {
		if q != "" {
			hay := strings.ToLower(u.UserID + " " + u.Username + " " + u.UID115)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		switch st {
		case "bound":
			if !u.Bound {
				continue
			}
		case "unbound":
			if u.Bound {
				continue
			}
		case "exempt":
			if !u.Exempt {
				continue
			}
		case "blocked":
			if !u.Blocked {
				continue
			}
		}
		filtered = append(filtered, u)
	}

	total := len(filtered)
	paged := slicePage(filtered, limit, offset)
	return Manage115UsersResponse{
		Status:   "success",
		Items:    paged,
		Total:    total,
		Limit:    limit,
		Offset:   offset,
		Warnings: warnings,
	}, nil
}

// UpdateBindingGateConfig validates and persists 115 binding gate configuration.
func (s *Service) UpdateBindingGateConfig(ctx context.Context, upd BindingGateConfigUpdate, updatedBy string) (BindingGateConfig, error) {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()

	cur, _, err := s.store.GetBindingGateConfig(ctx)
	if err != nil {
		return BindingGateConfig{}, err
	}
	next := cur
	if upd.Enabled != nil {
		next.Enabled = *upd.Enabled
	}
	if upd.EnforcementMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*upd.EnforcementMode))
		switch mode {
		case "block", "warn", "grace":
			next.EnforcementMode = mode
		default:
			return BindingGateConfig{}, &validationError{msg: fmt.Sprintf("invalid enforcement_mode %q", mode)}
		}
	}
	if upd.ExemptAdmins != nil {
		next.ExemptAdmins = *upd.ExemptAdmins
	}
	if upd.GracePeriodHours != nil {
		if *upd.GracePeriodHours < 0 {
			return BindingGateConfig{}, &validationError{msg: "grace_period_hours must be non-negative"}
		}
		next.GracePeriodHours = *upd.GracePeriodHours
	}
	if upd.LoginReminderEnabled != nil {
		next.LoginReminderEnabled = *upd.LoginReminderEnabled
	}
	if upd.ReminderTitle != nil {
		next.ReminderTitle = strings.TrimSpace(*upd.ReminderTitle)
	}
	if upd.ReminderMessage != nil {
		next.ReminderMessage = strings.TrimSpace(*upd.ReminderMessage)
	}

	saved, err := s.store.SaveBindingGateConfig(ctx, next, updatedBy, s.now().UTC())
	if err != nil {
		return BindingGateConfig{}, err
	}
	if s.logger != nil {
		s.logger.Info("115 binding gate config updated",
			"enabled", saved.Enabled,
			"enforcement_mode", saved.EnforcementMode,
			"exempt_admins", saved.ExemptAdmins,
		)
	}
	return saved, nil
}

// SetUserExempt sets or clears a user's 115 binding gate exemption.
func (s *Service) SetUserExempt(ctx context.Context, userID string, exempt bool, reason, actor string) (User115Binding, error) {
	uid := strings.TrimSpace(userID)
	if uid == "" {
		return User115Binding{}, &validationError{msg: "user_id is required"}
	}
	now := s.now().UTC()
	ts := now.Format(SQLiteTimeLayout)

	rec, found, err := s.store.GetUserBinding(ctx, uid)
	if err != nil {
		return User115Binding{}, err
	}
	if !found {
		rec = User115Binding{
			UserID:      uid,
			FirstSeenAt: ts,
		}
		if s.embyUsers != nil {
			if eu, euErr := s.embyUsers.GetUser(ctx, uid); euErr == nil && eu != nil {
				rec.Username = eu.Name
				rec.IsAdmin = eu.IsAdmin
			}
		}
	}

	rec.Exempt = exempt
	if exempt {
		rec.ExemptReason = strings.TrimSpace(reason)
		rec.ExemptBy = strings.TrimSpace(actor)
		rec.ExemptAt = ts
	} else {
		rec.ExemptReason = ""
		rec.ExemptBy = ""
		rec.ExemptAt = ""
	}
	switch {
	case rec.Exempt:
		rec.GateState = "exempt"
	case rec.Bound:
		rec.GateState = "bound"
	default:
		rec.GateState = "pending_bind"
	}

	saved, err := s.store.UpsertUserBinding(ctx, rec, now)
	if err != nil {
		return User115Binding{}, err
	}
	cfg, _, err := s.store.GetBindingGateConfig(ctx)
	if err == nil {
		saved = s.applyGateEvaluation(saved, cfg, now)
	}
	return saved, nil
}

// GetUser115Status returns the 115 binding status strictly for the authenticated Principal.
func (s *Service) GetUser115Status(ctx context.Context, p *auth.Principal) (User115StatusResponse, error) {
	now := s.now().UTC()
	cfg, _, err := s.store.GetBindingGateConfig(ctx)
	if err != nil {
		return User115StatusResponse{}, err
	}
	rec, found, err := s.store.GetUserBinding(ctx, p.UserID)
	if err != nil {
		return User115StatusResponse{}, err
	}
	if !found {
		rec = User115Binding{
			UserID:    p.UserID,
			Username:  p.Username,
			IsAdmin:   p.IsAdmin(),
			GateState: "pending_bind",
		}
	} else {
		if rec.Username == "" {
			rec.Username = p.Username
		}
		if p.IsAdmin() {
			rec.IsAdmin = true
		}
	}
	if bind, ok := s.lookupRemoteUser115Binding(ctx, p.UserID, rec.Username); ok {
		overlayRemoteBinding(&rec, bind)
	}
	rec = s.applyGateEvaluation(rec, cfg, now)
	return User115StatusResponse{
		Status:          "success",
		UserID:          p.UserID,
		Username:        rec.Username,
		GateEnabled:     cfg.Enabled,
		EnforcementMode: cfg.EnforcementMode,
		Bound:           rec.Bound,
		Exempt:          rec.Exempt,
		Allowed:         rec.Allowed,
		Blocked:         rec.Blocked,
		UID115:          rec.UID115,
		CID:             rec.CID,
		GateState:       rec.GateState,
		BoundAt:         rec.BoundAt,
		LastVerifiedAt:  rec.LastVerifiedAt,
		CheckedAt:       now.Format(SQLiteTimeLayout),
	}, nil
}

// GetUserLoginReminder evaluates whether the authenticated Principal should see a 115 binding reminder banner.
func (s *Service) GetUserLoginReminder(ctx context.Context, p *auth.Principal) (User115LoginReminderResponse, error) {
	st, err := s.GetUser115Status(ctx, p)
	if err != nil {
		return User115LoginReminderResponse{}, err
	}
	cfg, _, err := s.store.GetBindingGateConfig(ctx)
	if err != nil {
		return User115LoginReminderResponse{}, err
	}
	show := cfg.Enabled && cfg.LoginReminderEnabled && !st.Bound && !st.Exempt
	resp := User115LoginReminderResponse{
		Status:          "success",
		UserID:          p.UserID,
		ShowReminder:    show,
		GateEnabled:     cfg.Enabled,
		Bound:           st.Bound,
		Exempt:          st.Exempt,
		EnforcementMode: cfg.EnforcementMode,
		CheckedAt:       st.CheckedAt,
	}
	if show {
		resp.Title = cfg.ReminderTitle
		resp.Message = cfg.ReminderMessage
	}
	return resp, nil
}

// GetWeeklyCalendar returns the 7-day Monday..Sunday TV calendar with TTL caching and singleflight protection.
func (s *Service) GetWeeklyCalendar(ctx context.Context, weekStartParam string, forceRefresh bool) (WeeklyCalendarResponse, error) {
	return s.GetWeeklyCalendarWithOffset(ctx, weekStartParam, 0, forceRefresh)
}

// GetWeeklyCalendarWithOffset resolves the target week (optionally shifted by weekOffset)
// and returns the legacy + Go compatible weekly calendar payload.
func (s *Service) GetWeeklyCalendarWithOffset(ctx context.Context, weekStartParam string, weekOffset int, forceRefresh bool) (WeeklyCalendarResponse, error) {
	weekStart, weekEnd, err := resolveWeekBoundsWithOffset(weekStartParam, weekOffset, s.now())
	if err != nil {
		return WeeklyCalendarResponse{}, err
	}
	cacheKey := "calendar:" + weekStart
	raw, hit, err := s.calendarCache.GetOrLoad(ctx, cacheKey, forceRefresh, func(loadCtx context.Context) (any, error) {
		return s.buildWeeklyCalendar(loadCtx, weekStart, weekEnd), nil
	})
	if err != nil {
		return WeeklyCalendarResponse{}, err
	}
	resp := raw.(WeeklyCalendarResponse)
	resp.Cached = hit
	if meta, ok := s.calendar.(CalendarMetaProvider); ok && meta != nil {
		if strings.TrimSpace(resp.ServerID) == "" {
			if sid, sidErr := meta.ServerID(ctx); sidErr == nil {
				resp.ServerID = strings.TrimSpace(sid)
			}
		}
		if strings.TrimSpace(resp.EmbyURL) == "" {
			resp.EmbyURL = strings.TrimSpace(meta.EmbyURL())
		}
	}
	return resp, nil
}

// InvalidateCalendarCache clears the weekly calendar TTL cache.
func (s *Service) InvalidateCalendarCache() {
	if s.calendarCache != nil {
		s.calendarCache.InvalidateAll()
	}
}

var calendarWeekdayCN = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

func calendarEntryKey(e CalendarEntry) string {
	series := strings.TrimSpace(e.SeriesID)
	if series == "" {
		series = strings.TrimSpace(e.TMDBID)
	}
	if series == "" {
		series = normalizeCalendarSeriesNameKey(e.SeriesName)
	}
	return fmt.Sprintf("%s|%d|%d|%s", series, e.Season, e.Episode, strings.TrimSpace(e.AirDate))
}

func normalizeCalendarSeriesNameKey(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(name)), " "))
}

func calendarEntryNameKey(e CalendarEntry) string {
	name := normalizeCalendarSeriesNameKey(e.SeriesName)
	if name == "" {
		return ""
	}
	return fmt.Sprintf("%s|%d|%d|%s", name, e.Season, e.Episode, strings.TrimSpace(e.AirDate))
}

func isCalendarUUID(id string) bool {
	s := strings.TrimSpace(id)
	if len(s) != 36 {
		return false
	}
	return s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-'
}

func calendarSeriesIDsCompatible(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" || a == b {
		return true
	}
	// Legacy Emby numeric IDs and FBZ dashed UUIDs belong to different ID spaces;
	// allow cross-space matching by normalized series name.
	return isCalendarUUID(a) != isCalendarUUID(b)
}

func calendarEntryScore(e CalendarEntry) int {
	score := 0
	switch strings.ToLower(strings.TrimSpace(e.Status)) {
	case "ready", "missing", "today", "upcoming":
		score += 8
	}
	if strings.TrimSpace(e.PosterPath) != "" {
		score += 4
	}
	if strings.TrimSpace(e.SeriesOverview) != "" {
		score += 2
	}
	if strings.TrimSpace(e.EpName) != "" || strings.TrimSpace(e.EpisodeTitle) != "" {
		score += 1
	}
	if strings.Contains(e.ID, "_") {
		score += 1
	}
	if e.InLibrary {
		score += 1
	}
	return score
}

func mergeCalendarEntryFields(dst *CalendarEntry, src CalendarEntry) {
	if dst.SeriesID == "" {
		dst.SeriesID = src.SeriesID
	}
	if dst.SeriesName == "" {
		dst.SeriesName = src.SeriesName
	}
	if dst.TMDBID == "" {
		dst.TMDBID = src.TMDBID
	}
	if dst.EpisodeTitle == "" {
		dst.EpisodeTitle = firstNonEmptyCalendar(src.EpisodeTitle, src.EpName)
	}
	if dst.EpName == "" {
		dst.EpName = firstNonEmptyCalendar(src.EpName, src.EpisodeTitle)
	}
	if dst.PosterPath == "" {
		dst.PosterPath = src.PosterPath
	}
	if dst.PosterURL == "" {
		dst.PosterURL = src.PosterURL
	}
	if dst.Overview == "" {
		dst.Overview = src.Overview
	}
	if dst.SeriesOverview == "" {
		dst.SeriesOverview = src.SeriesOverview
	}
	if dst.AirDate == "" {
		dst.AirDate = src.AirDate
	}
	if dst.Season == 0 {
		dst.Season = src.Season
	}
	if dst.Episode == 0 {
		dst.Episode = src.Episode
	}
	if src.InLibrary {
		dst.InLibrary = true
	}
	if len(dst.CalendarEpisodes) == 0 && len(src.CalendarEpisodes) > 0 {
		dst.CalendarEpisodes = append([]int(nil), src.CalendarEpisodes...)
	}
}

func firstNonEmptyCalendar(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

var (
	safeCalendarSeriesIDRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
	safeCalendarTMDBPathRe    = regexp.MustCompile(`(?i)^/[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$`)
	safeCalendarTMDBSizeRe    = regexp.MustCompile(`^[A-Za-z0-9_]{1,24}$`)
	safeCalendarFBZImageRe    = regexp.MustCompile(`(?i)^/Items/([A-Za-z0-9_.-]{1,128})/Images/Primary(?:[/?].*)?$`)
	safeCalendarProxyImageRe  = regexp.MustCompile(`(?i)^/api/proxy/image/([A-Za-z0-9_.-]{1,128})/primary$`)
	safeCalendarStaticAssetRe = regexp.MustCompile(`(?i)^/static/[A-Za-z0-9_./-]+\.(png|jpg|jpeg|webp|svg|ico)$`)
	safeCalendarDoubanHost    = regexp.MustCompile(`^img[1-9]\.doubanio\.com$`)
	safeCalendarDoubanPath    = regexp.MustCompile(`(?i)^/view/photo/[A-Za-z0-9_-]{1,40}/public/p[0-9]{4,16}\.(jpg|jpeg|png|webp)$`)
	safeCalendarBangumiPath   = regexp.MustCompile(`(?i)^/pic/cover/[lcmsg]/[0-9a-f]{2}/[0-9a-f]{2}/[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$`)
)

func isSafeCalendarItemID(id string) bool {
	sid := strings.TrimSpace(id)
	if sid == "" || sid == "0" || sid == "." || sid == ".." || strings.Contains(sid, "..") {
		return false
	}
	return safeCalendarSeriesIDRe.MatchString(sid)
}

func hasEncodedPathTraversal(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "%2e") || strings.Contains(lower, "%2f")
}

func sanitizeSafeInternalPosterPath(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") {
		return "", false
	}
	if strings.Contains(s, "..") || strings.ContainsAny(s, " \t\r\n\\#") {
		return "", false
	}
	rawPathPart := s
	if qIdx := strings.IndexByte(s, '?'); qIdx >= 0 {
		rawPathPart = s[:qIdx]
	}
	if strings.Contains(rawPathPart, "..") || strings.Contains(rawPathPart, "//") || hasEncodedPathTraversal(rawPathPart) {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Fragment != "" {
		return "", false
	}
	if strings.Contains(u.Path, "..") || strings.Contains(u.Path, "//") || hasEncodedPathTraversal(u.Path) ||
		strings.Contains(u.RawPath, "..") || strings.Contains(u.RawPath, "//") || hasEncodedPathTraversal(u.RawPath) {
		return "", false
	}

	if m := safeCalendarProxyImageRe.FindStringSubmatch(u.Path); len(m) == 2 {
		if !isSafeCalendarItemID(m[1]) {
			return "", false
		}
		base := "/api/proxy/image/" + url.PathEscape(m[1]) + "/primary"
		if u.RawQuery == "" && !u.ForceQuery {
			return base, true
		}
		q, qErr := url.ParseQuery(u.RawQuery)
		if qErr != nil || len(q) != 1 {
			return "", false
		}
		vals, ok := q["v"]
		if !ok || len(vals) != 1 || !isSafeCalendarItemID(vals[0]) {
			return "", false
		}
		return base + "?v=" + url.QueryEscape(strings.TrimSpace(vals[0])), true
	}

	if u.Path == "/api/proxy/tmdb_poster" {
		q, qErr := url.ParseQuery(u.RawQuery)
		if qErr != nil {
			return "", false
		}
		p := strings.TrimSpace(q.Get("path"))
		if !safeCalendarTMDBPathRe.MatchString(p) {
			return "", false
		}
		size := strings.TrimSpace(q.Get("size"))
		if size != "w342" {
			size = "w185"
		}
		return "/api/proxy/tmdb_poster?path=" + url.QueryEscape(p) + "&size=" + size, true
	}

	if u.Path == "/api/proxy/external_poster" {
		q, qErr := url.ParseQuery(u.RawQuery)
		if qErr != nil {
			return "", false
		}
		ext, ok := normalizeCalendarExternalPosterURL(q.Get("url"))
		if !ok {
			return "", false
		}
		return "/api/proxy/external_poster?url=" + url.QueryEscape(ext), true
	}

	if strings.HasPrefix(u.Path, "/static/") {
		if u.RawQuery != "" || u.ForceQuery {
			return "", false
		}
		if !safeCalendarStaticAssetRe.MatchString(u.Path) {
			return "", false
		}
		return u.Path, true
	}

	return "", false
}

func normalizeCalendarExternalPosterURL(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, "?#\\@% \t\r\n") {
		return "", false
	}
	var isHTTP bool
	var afterScheme string
	switch {
	case strings.HasPrefix(s, "https://"):
		afterScheme = strings.TrimPrefix(s, "https://")
	case strings.HasPrefix(s, "http://"):
		afterScheme = strings.TrimPrefix(s, "http://")
		isHTTP = true
	default:
		return "", false
	}
	if afterScheme == "" || strings.Contains(afterScheme, "//") || strings.Contains(afterScheme, "..") {
		return "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return "", false
	}
	port := u.Port()
	host := strings.ToLower(u.Hostname())
	p := u.Path
	if host == "" || p == "" || strings.Contains(p, "..") || strings.Contains(p, "//") {
		return "", false
	}
	if isHTTP {
		if (port != "" && port != "80") || host != "lain.bgm.tv" || !safeCalendarBangumiPath.MatchString(p) {
			return "", false
		}
		return "https://" + host + p, true
	}
	if port != "" && port != "443" {
		return "", false
	}
	if safeCalendarDoubanHost.MatchString(host) && safeCalendarDoubanPath.MatchString(p) {
		return "https://" + host + p, true
	}
	if host == "lain.bgm.tv" && safeCalendarBangumiPath.MatchString(p) {
		return "https://" + host + p, true
	}
	return "", false
}

func sanitizeCalendarPosterPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if clean, ok := sanitizeSafeInternalPosterPath(s); ok {
		return clean
	}
	if m := safeCalendarFBZImageRe.FindStringSubmatch(s); len(m) == 2 {
		if !isSafeCalendarItemID(m[1]) {
			return ""
		}
		return "/api/proxy/image/" + url.PathEscape(m[1]) + "/primary"
	}
	if safeCalendarTMDBPathRe.MatchString(s) {
		return s
	}
	if ext, ok := normalizeCalendarExternalPosterURL(s); ok {
		return ext
	}
	if u, err := url.Parse(s); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.User == nil {
		if !hasEncodedPathTraversal(u.RawPath) {
			if m := safeCalendarFBZImageRe.FindStringSubmatch(u.Path); len(m) == 2 {
				if !isSafeCalendarItemID(m[1]) {
					return ""
				}
				return "/api/proxy/image/" + url.PathEscape(m[1]) + "/primary"
			}
		}
		host := strings.ToLower(u.Hostname())
		if (host == "image.tmdb.org") && strings.HasPrefix(u.Path, "/t/p/") && u.RawQuery == "" && u.Fragment == "" {
			rest := strings.TrimPrefix(u.Path, "/t/p/")
			if slash := strings.IndexByte(rest, '/'); slash > 0 && safeCalendarTMDBSizeRe.MatchString(rest[:slash]) {
				filePath := rest[slash:]
				if safeCalendarTMDBPathRe.MatchString(filePath) {
					return filePath
				}
			}
		}
	}
	return ""
}

func calendarSeriesProxyURL(seriesID string) string {
	sid := strings.TrimSpace(seriesID)
	if !isSafeCalendarItemID(sid) {
		return ""
	}
	return "/api/proxy/image/" + url.PathEscape(sid) + "/primary"
}

func calendarPosterPathToProxyURL(raw string) string {
	s := sanitizeCalendarPosterPath(raw)
	if s == "" {
		return ""
	}
	if clean, ok := sanitizeSafeInternalPosterPath(s); ok {
		return clean
	}
	if safeCalendarTMDBPathRe.MatchString(s) {
		return "/api/proxy/tmdb_poster?path=" + url.QueryEscape(s) + "&size=w185"
	}
	if ext, ok := normalizeCalendarExternalPosterURL(s); ok {
		return "/api/proxy/external_poster?url=" + url.QueryEscape(ext)
	}
	return ""
}

func resolveCalendarPosterURL(e CalendarEntry) string {
	fromSeries := calendarSeriesProxyURL(e.SeriesID)
	fromPath := calendarPosterPathToProxyURL(e.PosterPath)
	explicit := calendarPosterPathToProxyURL(e.PosterURL)
	isInLibrary := e.InLibrary || strings.EqualFold(strings.TrimSpace(e.Status), "ready") || strings.EqualFold(strings.TrimSpace(e.Status), "in_library")
	if isInLibrary {
		return firstNonEmptyCalendar(fromSeries, explicit, fromPath)
	}
	return firstNonEmptyCalendar(fromPath, explicit, fromSeries)
}

func normalizeCalendarEntry(e *CalendarEntry, today string) {
	status := strings.ToLower(strings.TrimSpace(e.Status))
	switch status {
	case "ready", "missing", "today", "upcoming":
		e.Status = status
	case "in_library":
		e.Status = "ready"
	default:
		switch {
		case e.InLibrary:
			e.Status = "ready"
		case e.AirDate == today:
			e.Status = "today"
		case e.AirDate != "" && e.AirDate < today:
			e.Status = "missing"
		case e.AirDate != "" && e.AirDate > today:
			e.Status = "upcoming"
		case status == "aired":
			e.Status = "missing"
		default:
			e.Status = "upcoming"
		}
	}
	if e.Episode > 0 && len(e.CalendarEpisodes) == 0 {
		e.CalendarEpisodes = []int{e.Episode}
	}
	if strings.TrimSpace(e.EpisodeTitle) == "" {
		e.EpisodeTitle = e.EpName
	}
	if strings.TrimSpace(e.EpName) == "" {
		e.EpName = e.EpisodeTitle
	}
	if strings.TrimSpace(e.PosterPath) != "" {
		e.PosterPath = sanitizeCalendarPosterPath(e.PosterPath)
	}
	e.PosterURL = resolveCalendarPosterURL(*e)
}

func (s *Service) buildWeeklyCalendar(ctx context.Context, weekStart, weekEnd string) WeeklyCalendarResponse {
	nowLocal := s.now().In(time.Local)
	today := nowLocal.Format("2006-01-02")
	warnings := make([]string, 0)

	cachedEntries, cacheErr := s.store.LoadCalendarRange(ctx, weekStart, weekEnd)
	if cacheErr != nil {
		warnings = append(warnings, "calendar_cache: "+sanitizeErrorMessage(cacheErr))
	}

	var providerEntries []CalendarEntry
	if s.calendar != nil {
		fetched, err := s.calendar.GetWeeklyCalendar(ctx, weekStart, weekEnd)
		if err != nil {
			warnings = append(warnings, "calendar_provider: "+sanitizeErrorMessage(err))
		} else {
			providerEntries = fetched
			// Only populate an empty cache; never overwrite rich legacy tmdb metadata rows.
			if len(cachedEntries) == 0 && len(providerEntries) > 0 {
				_ = s.store.SaveCalendarEntries(ctx, providerEntries)
			}
		}
	}

	metaBySeries := make(map[string]CalendarEntry)
	metaByTMDB := make(map[string]CalendarEntry)
	metaByName := make(map[string]CalendarEntry)
	for _, e := range cachedEntries {
		if sid := strings.TrimSpace(e.SeriesID); sid != "" {
			if prev, ok := metaBySeries[sid]; !ok || calendarEntryScore(e) > calendarEntryScore(prev) {
				metaBySeries[sid] = e
			}
		}
		if tid := strings.TrimSpace(e.TMDBID); tid != "" {
			if prev, ok := metaByTMDB[tid]; !ok || calendarEntryScore(e) > calendarEntryScore(prev) {
				metaByTMDB[tid] = e
			}
		}
		if nameKey := normalizeCalendarSeriesNameKey(e.SeriesName); nameKey != "" {
			if prev, ok := metaByName[nameKey]; !ok || calendarEntryScore(e) > calendarEntryScore(prev) {
				metaByName[nameKey] = e
			}
		}
	}

	merged := make([]CalendarEntry, 0, len(cachedEntries)+len(providerEntries))
	byKey := make(map[string]int, len(cachedEntries)+len(providerEntries))
	byNameKey := make(map[string]int, len(cachedEntries)+len(providerEntries))
	addEntry := func(e CalendarEntry, preferScore bool) {
		if strings.TrimSpace(e.AirDate) == "" || e.AirDate < weekStart || e.AirDate > weekEnd {
			return
		}
		key := calendarEntryKey(e)
		if idx, ok := byKey[key]; ok {
			cur := &merged[idx]
			if preferScore && calendarEntryScore(e) > calendarEntryScore(*cur) {
				score := calendarEntryScore(e)
				// Keep merged metadata from both, but let the richer row drive fields.
				mergedEntry := e
				mergeCalendarEntryFields(&mergedEntry, *cur)
				if mergedEntry.Status == "" || score > 0 {
					mergedEntry.InLibrary = mergedEntry.InLibrary || cur.InLibrary
				}
				*cur = mergedEntry
			} else {
				mergeCalendarEntryFields(cur, e)
			}
			return
		}
		idx := len(merged)
		byKey[key] = idx
		if nk := calendarEntryNameKey(e); nk != "" {
			if _, exists := byNameKey[nk]; !exists {
				byNameKey[nk] = idx
			}
		}
		merged = append(merged, e)
	}

	for _, e := range cachedEntries {
		addEntry(e, true)
	}
	for _, e := range providerEntries {
		if strings.TrimSpace(e.SeriesName) == "" || strings.TrimSpace(e.PosterPath) == "" || strings.TrimSpace(e.SeriesOverview) == "" || strings.TrimSpace(e.TMDBID) == "" {
			if meta, ok := metaBySeries[strings.TrimSpace(e.SeriesID)]; ok {
				mergeCalendarEntryFields(&e, meta)
			} else if meta, ok := metaByTMDB[strings.TrimSpace(e.TMDBID)]; ok {
				mergeCalendarEntryFields(&e, meta)
			} else if meta, ok := metaByName[normalizeCalendarSeriesNameKey(e.SeriesName)]; ok && calendarSeriesIDsCompatible(e.SeriesID, meta.SeriesID) {
				mergeCalendarEntryFields(&e, meta)
			}
		}
		matchIdx := -1
		if idx, ok := byKey[calendarEntryKey(e)]; ok {
			matchIdx = idx
		} else if nk := calendarEntryNameKey(e); nk != "" {
			if idx, ok := byNameKey[nk]; ok && calendarSeriesIDsCompatible(merged[idx].SeriesID, e.SeriesID) {
				curTMDB := strings.TrimSpace(merged[idx].TMDBID)
				inTMDB := strings.TrimSpace(e.TMDBID)
				if curTMDB == "" || inTMDB == "" || curTMDB == inTMDB {
					matchIdx = idx
				}
			}
		}
		if matchIdx >= 0 {
			cur := &merged[matchIdx]
			cur.InLibrary = cur.InLibrary || e.InLibrary
			if isCalendarUUID(e.SeriesID) && !isCalendarUUID(cur.SeriesID) {
				cur.SeriesID = strings.TrimSpace(e.SeriesID)
				byKey[calendarEntryKey(*cur)] = matchIdx
			}
			mergeCalendarEntryFields(cur, e)
			if e.InLibrary {
				cur.Status = "ready"
			}
			continue
		}
		addEntry(e, false)
	}

	needPosterBackfill := false
	for i := range merged {
		merged[i].PosterPath = sanitizeCalendarPosterPath(merged[i].PosterPath)
		if strings.TrimSpace(merged[i].PosterPath) == "" {
			needPosterBackfill = true
		}
	}
	if needPosterBackfill && s.store != nil {
		backfill := s.store.LoadCalendarPosterBackfill(ctx)
		for i := range merged {
			cur := &merged[i]
			if strings.TrimSpace(cur.PosterPath) != "" {
				continue
			}
			var meta CalendarPosterMeta
			var found bool
			if sid := strings.TrimSpace(cur.SeriesID); sid != "" {
				if m, ok := backfill.BySeriesID[sid]; ok {
					meta, found = m, true
				}
			}
			if !found {
				if tid := strings.TrimSpace(cur.TMDBID); tid != "" {
					if m, ok := backfill.ByTMDBID[tid]; ok {
						meta, found = m, true
					}
				}
			}
			if !found {
				if nk := normalizeCalendarSeriesNameKey(cur.SeriesName); nk != "" {
					if m, ok := backfill.ByName[nk]; ok && calendarSeriesIDsCompatible(cur.SeriesID, m.SeriesID) {
						meta, found = m, true
					}
				}
			}
			if !found {
				continue
			}
			if strings.TrimSpace(cur.PosterPath) == "" && meta.PosterPath != "" {
				cur.PosterPath = meta.PosterPath
			}
			if strings.TrimSpace(cur.TMDBID) == "" && meta.TMDBID != "" {
				cur.TMDBID = meta.TMDBID
			}
			if strings.TrimSpace(cur.SeriesOverview) == "" && meta.SeriesOverview != "" {
				cur.SeriesOverview = meta.SeriesOverview
			}
		}
	}

	for i := range merged {
		normalizeCalendarEntry(&merged[i], today)
	}

	byDate := make(map[string][]CalendarEntry, 7)
	for _, e := range merged {
		byDate[e.AirDate] = append(byDate[e.AirDate], e)
	}

	startTime, startErr := time.Parse("2006-01-02", weekStart)
	endTime, endErr := time.Parse("2006-01-02", weekEnd)
	dateRange := weekStart + " - " + weekEnd
	if startErr == nil && endErr == nil {
		dateRange = startTime.Format("01/02") + " - " + endTime.Format("01/02")
	}
	days := make([]CalendarDay, 0, 7)
	for i := 0; i < 7; i++ {
		d := startTime.AddDate(0, 0, i)
		ds := d.Format("2006-01-02")
		eps := byDate[ds]
		if eps == nil {
			eps = []CalendarEntry{}
		}
		days = append(days, CalendarDay{
			Date:      ds,
			Weekday:   d.Weekday().String(),
			WeekdayCN: calendarWeekdayCN[int(d.Weekday())],
			IsToday:   ds == today,
			Episodes:  eps,
			Items:     eps,
		})
	}

	serverID := ""
	embyURL := ""
	if meta, ok := s.calendar.(CalendarMetaProvider); ok && meta != nil {
		if sid, sidErr := meta.ServerID(ctx); sidErr == nil {
			serverID = strings.TrimSpace(sid)
		}
		embyURL = strings.TrimSpace(meta.EmbyURL())
	}

	items := merged
	if items == nil {
		items = []CalendarEntry{}
	}
	total := len(items)
	resp := WeeklyCalendarResponse{
		Status:      "success",
		WeekStart:   weekStart,
		WeekEnd:     weekEnd,
		DateRange:   dateRange,
		CurrentTTL:  int(s.calendarCacheTTL.Seconds()),
		ServerID:    serverID,
		EmbyURL:     embyURL,
		Days:        days,
		Items:       items,
		Total:       total,
		Warnings:    warnings,
		GeneratedAt: s.now().UTC().Format(SQLiteTimeLayout),
	}
	if total == 0 && len(warnings) == 0 {
		resp.EmptyReason = "当前媒体库剧集在该周暂无已公布排期；未来播出日期可能尚未公布。"
	}
	return resp
}

// Search aggregates search results across all registered MediaSearchProviders.
func (s *Service) Search(ctx context.Context, q SearchQuery) (SearchResponse, error) {
	start := s.now()
	q.Query = strings.TrimSpace(q.Query)
	q.MediaType = strings.ToLower(strings.TrimSpace(q.MediaType))
	if q.MediaType == "" {
		q.MediaType = "all"
	}
	q.Source = strings.ToLower(strings.TrimSpace(q.Source))
	if q.Source == "" {
		q.Source = "all"
	}
	q.Limit = clampInt(q.Limit, defaultSearchLimit, 1, maxSearchLimit)
	if q.Offset < 0 {
		q.Offset = 0
	}

	if q.Query == "" {
		return SearchResponse{
			Status: "success",
			Query:  "",
			Type:   q.MediaType,
			Source: q.Source,
			Items:  []SearchResultItem{},
			Total:  0,
			Limit:  q.Limit,
			Offset: q.Offset,
		}, nil
	}

	type providerOut struct {
		items []SearchResultItem
		warn  string
	}

	active := make([]namedSearchProvider, 0, len(s.searchProviders))
	for _, sp := range s.searchProviders {
		if q.Source != "all" && sp.name != "" && sp.name != q.Source {
			continue
		}
		active = append(active, sp)
	}

	resultsCh := make(chan providerOut, len(active))
	var wg sync.WaitGroup
	for _, sp := range active {
		wg.Add(1)
		go func(p namedSearchProvider) {
			defer wg.Done()
			items, err := p.provider.SearchMedia(ctx, q)
			if err != nil {
				resultsCh <- providerOut{warn: fmt.Sprintf("%s: %s", p.name, sanitizeErrorMessage(err))}
				return
			}
			for i := range items {
				if items[i].Source == "" {
					items[i].Source = p.name
				}
			}
			resultsCh <- providerOut{items: items}
		}(sp)
	}
	wg.Wait()
	close(resultsCh)

	var merged []SearchResultItem
	var warnings []string
	seen := make(map[string]struct{})
	for out := range resultsCh {
		if out.warn != "" {
			warnings = append(warnings, out.warn)
			continue
		}
		for _, it := range out.items {
			if q.MediaType != "all" {
				if q.MediaType == "media" {
					mt := strings.ToLower(it.MediaType)
					if mt != "movie" && mt != "series" && mt != "tv" && mt != "episode" {
						continue
					}
				} else if !strings.EqualFold(it.MediaType, q.MediaType) {
					continue
				}
			}
			key := strings.ToLower(it.Source + "|" + it.MediaType + "|" + it.ID + "|" + it.Title)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			merged = append(merged, it)
		}
	}

	sort.Slice(merged, func(i, j int) bool {
		if merged[i].Score != merged[j].Score {
			return merged[i].Score > merged[j].Score
		}
		if merged[i].InLibrary != merged[j].InLibrary {
			return merged[i].InLibrary
		}
		return merged[i].Title < merged[j].Title
	})

	total := len(merged)
	paged := slicePage(merged, q.Limit, q.Offset)
	return SearchResponse{
		Status:   "success",
		Query:    q.Query,
		Type:     q.MediaType,
		Source:   q.Source,
		Items:    paged,
		Total:    total,
		Limit:    q.Limit,
		Offset:   q.Offset,
		TookMS:   maxInt64(s.now().Sub(start).Milliseconds(), 0),
		Warnings: warnings,
	}, nil
}

// ListTasks returns all registered tasks combined with their latest persisted execution state.
func (s *Service) ListTasks(ctx context.Context) (TasksListResponse, error) {
	states, err := s.store.LoadTaskStates(ctx)
	if err != nil {
		return TasksListResponse{}, err
	}

	s.tasksMu.RLock()
	defer s.tasksMu.RUnlock()

	tasks := make([]TaskStatus, 0, len(s.taskOrder))
	for _, id := range s.taskOrder {
		rt := s.tasks[id]
		tasks = append(tasks, buildTaskStatus(rt.def, states[id], s.runningTask[id]))
	}
	return TasksListResponse{
		Status: "success",
		Tasks:  tasks,
		Total:  len(tasks),
	}, nil
}

// RunTask manually triggers a registered task by ID, tracking execution state and preventing concurrent runs.
func (s *Service) RunTask(ctx context.Context, taskID string, async bool) (TaskRunResponse, error) {
	id := strings.TrimSpace(taskID)

	s.tasksMu.Lock()
	rt, ok := s.tasks[id]
	if !ok {
		s.tasksMu.Unlock()
		return TaskRunResponse{}, ErrTaskNotFound
	}
	if rt.handler == nil {
		s.tasksMu.Unlock()
		return TaskRunResponse{}, ErrTaskNoHandler
	}
	if s.runningTask[id] {
		s.tasksMu.Unlock()
		return TaskRunResponse{}, ErrTaskAlreadyRunning
	}
	s.runningTask[id] = true
	def := rt.def
	handler := rt.handler
	s.tasksMu.Unlock()

	states, err := s.store.LoadTaskStates(ctx)
	if err != nil {
		s.clearRunningTask(id)
		return TaskRunResponse{}, err
	}
	prev := states[id]

	start := s.now().UTC()
	rec := taskStateRecord{
		TaskID:      id,
		Status:      "running",
		LastRunAt:   start.Format(SQLiteTimeLayout),
		LastSummary: prev.LastSummary,
		RunCount:    prev.RunCount + 1,
		FailCount:   prev.FailCount,
	}
	_ = s.store.SaveTaskState(ctx, rec, start)

	if async {
		go func() {
			defer s.clearRunningTask(id)
			s.executeTaskAndPersist(context.Background(), def, handler, rec, start)
		}()
		return TaskRunResponse{
			Status: "success",
			Async:  true,
			Task:   buildTaskStatus(def, rec, true),
		}, nil
	}

	defer s.clearRunningTask(id)
	finalRec, res, runErr := s.executeTaskAndPersist(ctx, def, handler, rec, start)
	resp := TaskRunResponse{
		Status: "success",
		Task:   buildTaskStatus(def, finalRec, false),
		Result: res,
	}
	if runErr != nil {
		resp.Status = "error"
		resp.Error = finalRec.LastError
	}
	return resp, nil
}

func (s *Service) clearRunningTask(id string) {
	s.tasksMu.Lock()
	delete(s.runningTask, id)
	s.tasksMu.Unlock()
}

func (s *Service) executeTaskAndPersist(ctx context.Context, def TaskDefinition, handler TaskHandler, rec taskStateRecord, start time.Time) (taskStateRecord, *TaskRunResult, error) {
	res, err := handler(ctx)
	finish := s.now().UTC()
	rec.LastFinishedAt = finish.Format(SQLiteTimeLayout)
	rec.LastDurationMS = maxInt64(finish.Sub(start).Milliseconds(), 0)
	if err != nil {
		rec.Status = "failed"
		rec.FailCount++
		rec.LastError = sanitizeErrorMessage(err)
		_ = s.store.SaveTaskState(ctx, rec, finish)
		if s.logger != nil {
			s.logger.ErrorRateLimited(ctx, "ops:task:"+def.ID, "scheduled task failed",
				"task_id", def.ID,
				"duration_ms", rec.LastDurationMS,
				"error", rec.LastError,
			)
		}
		return rec, nil, err
	}

	rec.Status = "succeeded"
	rec.LastError = ""
	rec.LastSummary = logx.RedactInlineSecrets(res.Summary)
	_ = s.store.SaveTaskState(ctx, rec, finish)
	if s.logger != nil {
		s.logger.Info("scheduled task succeeded",
			"task_id", def.ID,
			"duration_ms", rec.LastDurationMS,
			"summary", rec.LastSummary,
		)
	}
	return rec, &res, nil
}

// HTTP handlers

func (s *Service) handlePlaybackGuard(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	if userID == "" {
		userID = strings.TrimSpace(r.URL.Query().Get("emby_user_id"))
	}
	callerIsAdmin := false
	if p, ok := s.resolvePrincipal(r); ok && p != nil {
		if userID == "" {
			userID = strings.TrimSpace(p.UserID)
			callerIsAdmin = p.IsAdmin()
		} else {
			// Only treat the caller as the subject when they query their own
			// account; an admin inspecting another user must get that user's
			// real gate result instead of admin_exempt.
			callerIsAdmin = p.IsAdmin() && userID == strings.TrimSpace(p.UserID)
		}
	}
	resp, err := s.EvaluatePlaybackGuard(r.Context(), userID, callerIsAdmin)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleManage115Status(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	resp, err := s.GetManage115Status(r.Context(), userID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleManage115Users(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	statusFilter := strings.TrimSpace(r.URL.Query().Get("status"))
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	if search == "" {
		search = strings.TrimSpace(r.URL.Query().Get("search"))
	}
	limit := parseIntParam(r, "limit", defaultUsersLimit)
	offset := parseIntParam(r, "offset", 0)

	resp, err := s.ListManage115Users(r.Context(), statusFilter, search, limit, offset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleManage115Config(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "failed to read request body"})
		return
	}
	if len(raw) > maxBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"status": "error", "error": "request body too large"})
		return
	}
	var upd BindingGateConfigUpdate
	if err := json.Unmarshal(raw, &upd); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "invalid json payload"})
		return
	}

	actor := "admin"
	if p, ok := s.resolvePrincipal(r); ok && p != nil && strings.TrimSpace(p.UserID) != "" {
		actor = p.UserID
	}
	saved, err := s.UpdateBindingGateConfig(r.Context(), upd, actor)
	if err != nil {
		var valErr *validationError
		if errors.As(err, &valErr) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": valErr.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "config": saved})
}

func (s *Service) handleManage115Exempt(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	userID := strings.TrimSpace(chi.URLParam(r, "user_id"))
	if userID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "user_id is required"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "failed to read request body"})
		return
	}
	if len(raw) > maxBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"status": "error", "error": "request body too large"})
		return
	}

	var req ExemptUserRequest
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "invalid json payload"})
			return
		}
	}
	exempt := true
	if req.Exempt != nil {
		exempt = *req.Exempt
	}
	actor := "admin"
	if p, ok := s.resolvePrincipal(r); ok && p != nil && strings.TrimSpace(p.UserID) != "" {
		actor = p.UserID
	}

	updated, err := s.SetUserExempt(r.Context(), userID, exempt, req.Reason, actor)
	if err != nil {
		var valErr *validationError
		if errors.As(err, &valErr) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": valErr.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "user": updated})
}

func (s *Service) handleUser115Status(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	resp, err := s.GetUser115Status(r.Context(), p)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleUser115LoginReminder(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	resp, err := s.GetUserLoginReminder(r.Context(), p)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleWeeklyCalendar(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	weekParam := strings.TrimSpace(firstNonEmptyCalendar(q.Get("week"), q.Get("week_start")))
	refresh := parseBoolParam(r, "refresh") || parseBoolParam(r, "force_refresh")
	weekOffset := 0
	for _, key := range []string{"offset", "week_offset"} {
		if raw := strings.TrimSpace(q.Get(key)); raw != "" {
			if v, convErr := strconv.Atoi(raw); convErr == nil {
				weekOffset = v
				break
			}
		}
	}

	resp, err := s.GetWeeklyCalendarWithOffset(r.Context(), weekParam, weekOffset, refresh)
	if err != nil {
		var valErr *validationError
		if errors.As(err, &valErr) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": valErr.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	if parseBoolParam(r, "compact") || parseBoolParam(r, "summary") {
		writeJSON(w, http.StatusOK, buildCompactWeeklyCalendar(resp))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func buildCompactWeeklyCalendar(resp WeeklyCalendarResponse) WeeklyCalendarCompactResponse {
	compact := WeeklyCalendarCompactResponse{
		Status:      resp.Status,
		WeekStart:   resp.WeekStart,
		WeekEnd:     resp.WeekEnd,
		DateRange:   resp.DateRange,
		CurrentTTL:  resp.CurrentTTL,
		Days:        make([]CalendarCompactDay, 0, 1),
		Cached:      resp.Cached,
		Stale:       resp.Stale,
		EmptyReason: resp.EmptyReason,
		GeneratedAt: resp.GeneratedAt,
	}
	for _, day := range resp.Days {
		if !day.IsToday {
			continue
		}
		source := day.Items
		if source == nil {
			source = day.Episodes
		}
		items := make([]CalendarCompactEntry, 0, len(source))
		for _, item := range source {
			items = append(items, CalendarCompactEntry{
				SeriesID:   item.SeriesID,
				SeriesName: item.SeriesName,
				Season:     item.Season,
				Episode:    item.Episode,
				Status:     item.Status,
				InLibrary:  item.InLibrary,
				PosterPath: item.PosterPath,
				PosterURL:  item.PosterURL,
			})
		}
		compact.Days = append(compact.Days, CalendarCompactDay{
			Date:      day.Date,
			Weekday:   day.Weekday,
			WeekdayCN: day.WeekdayCN,
			IsToday:   true,
			Items:     items,
		})
		compact.Total = len(items)
		break
	}
	return compact
}

func (s *Service) handleSearch(w http.ResponseWriter, r *http.Request) {
	s.handleSearchWithDefaultType(w, r, "all")
}

func (s *Service) handleSearchMedia(w http.ResponseWriter, r *http.Request) {
	s.handleSearchWithDefaultType(w, r, "media")
}

func (s *Service) handleSearchWithDefaultType(w http.ResponseWriter, r *http.Request, defaultType string) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		q = strings.TrimSpace(r.URL.Query().Get("query"))
	}
	if q == "" {
		q = strings.TrimSpace(r.URL.Query().Get("keyword"))
	}
	mediaType := strings.TrimSpace(r.URL.Query().Get("type"))
	if mediaType == "" {
		mediaType = defaultType
	}
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	limit := parseIntParam(r, "limit", defaultSearchLimit)
	offset := parseIntParam(r, "offset", 0)

	resp, err := s.Search(r.Context(), SearchQuery{
		Query:     q,
		MediaType: mediaType,
		Source:    source,
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleListTasks(w http.ResponseWriter, r *http.Request) {
	if !s.requireAdminIfPresent(w, r) {
		return
	}
	if s.embyTasks != nil {
		s.handleEmbyScheduledTasks(w, r)
		return
	}
	// Fallback for deployments/tests without an Emby task provider.
	resp, err := s.ListTasks(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, resp)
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
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"status":  "error",
			"error":   "unauthorized",
			"message": "authentication required",
		})
		return nil, false
	}
	return p, true
}

func (s *Service) requireAdminIfPresent(w http.ResponseWriter, r *http.Request) bool {
	p, ok := s.resolvePrincipal(r)
	if ok && p != nil && !auth.SubAdminCanAccessRequest(r, p) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"status":  "error",
			"error":   "forbidden",
			"message": "administrator role required",
		})
		return false
	}
	return true
}

func (s *Service) collectMergedUsers(ctx context.Context, cfg BindingGateConfig, now time.Time) ([]User115Binding, []string, error) {
	records, err := s.store.ListUserBindings(ctx)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]User115Binding, len(records))
	for _, rec := range records {
		byID[rec.UserID] = rec
	}

	var warnings []string
	if s.embyUsers != nil {
		embyList, euErr := s.embyUsers.ListUsers(ctx)
		if euErr != nil {
			warnings = append(warnings, "emby_users: "+sanitizeErrorMessage(euErr))
		} else {
			for _, eu := range embyList {
				rec, exists := byID[eu.ID]
				if !exists {
					rec = User115Binding{
						UserID:    eu.ID,
						Username:  eu.Name,
						IsAdmin:   eu.IsAdmin,
						GateState: "pending_bind",
					}
				} else {
					if rec.Username == "" {
						rec.Username = eu.Name
					}
					rec.IsAdmin = eu.IsAdmin
				}
				byID[eu.ID] = rec
			}
		}
	}

	// FBZ owns the real 115 binding (personal storage accounts + preferredCloud115AccountId).
	// When available it overrides the local table, which is only a cache now.
	if provider, ok := s.embyUsers.(User115BindingProvider); ok && provider != nil {
		remote, rErr := provider.ListUser115Bindings(ctx)
		if rErr != nil {
			warnings = append(warnings, "emby_115_bindings: "+sanitizeErrorMessage(rErr))
		} else {
			compactToKey := make(map[string]string, len(byID))
			nameToKey := make(map[string]string, len(byID))
			for key, rec := range byID {
				if cid := normalizeCompactUUID(key); cid != "" {
					compactToKey[cid] = key
				}
				if uname := strings.ToLower(strings.TrimSpace(rec.Username)); uname != "" {
					nameToKey[uname] = key
				}
			}
			for id, bind := range remote {
				targetKey := ""
				if _, exists := byID[id]; exists {
					targetKey = id
				} else if cid := normalizeCompactUUID(id); cid != "" && compactToKey[cid] != "" {
					targetKey = compactToKey[cid]
				} else if cid := normalizeCompactUUID(bind.UserID); cid != "" && compactToKey[cid] != "" {
					targetKey = compactToKey[cid]
				} else if uname := strings.ToLower(strings.TrimSpace(bind.Username)); uname != "" && nameToKey[uname] != "" {
					targetKey = nameToKey[uname]
				}
				if targetKey == "" {
					continue
				}
				rec := byID[targetKey]
				overlayRemoteBinding(&rec, bind)
				byID[targetKey] = rec
			}
		}
	}

	out := make([]User115Binding, 0, len(byID))
	for _, rec := range byID {
		out = append(out, s.applyGateEvaluation(rec, cfg, now))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Username != out[j].Username {
			return out[i].Username < out[j].Username
		}
		return out[i].UserID < out[j].UserID
	})
	return out, warnings, nil
}

func normalizeCompactUUID(id string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(id), "-", ""))
}

func overlayRemoteBinding(rec *User115Binding, bind User115Binding) {
	if rec == nil {
		return
	}
	rec.Bound = bind.Bound
	rec.RequirePersonal115 = bind.RequirePersonal115
	rec.UID115 = bind.UID115
	rec.BindingMode = bind.BindingMode
	rec.AccountStatus = bind.AccountStatus
	rec.PersonalAccountName = bind.PersonalAccountName
	rec.AssignedAccountName = bind.AssignedAccountName
	rec.AuthMode = bind.AuthMode
	if rec.Username == "" && strings.TrimSpace(bind.Username) != "" {
		rec.Username = strings.TrimSpace(bind.Username)
	}
}

func (s *Service) lookupRemoteUser115Binding(ctx context.Context, userID, username string) (User115Binding, bool) {
	if s == nil || s.embyUsers == nil {
		return User115Binding{}, false
	}
	provider, ok := s.embyUsers.(User115BindingProvider)
	if !ok || provider == nil {
		return User115Binding{}, false
	}
	remote, err := provider.ListUser115Bindings(ctx)
	if err != nil || len(remote) == 0 {
		return User115Binding{}, false
	}
	uid := strings.TrimSpace(userID)
	if uid != "" {
		if bind, exists := remote[uid]; exists {
			return bind, true
		}
	}
	wantCompact := normalizeCompactUUID(uid)
	wantName := strings.ToLower(strings.TrimSpace(username))
	if wantCompact != "" {
		for k, bind := range remote {
			if normalizeCompactUUID(k) == wantCompact || normalizeCompactUUID(bind.UserID) == wantCompact {
				return bind, true
			}
		}
	}
	if wantName != "" {
		for _, bind := range remote {
			if strings.ToLower(strings.TrimSpace(bind.Username)) == wantName {
				return bind, true
			}
		}
	}
	return User115Binding{}, false
}

func (s *Service) applyGateEvaluation(rec User115Binding, cfg BindingGateConfig, now time.Time) User115Binding {
	if !cfg.Enabled {
		rec.Allowed = true
		rec.Blocked = false
		if rec.Bound {
			rec.GateState = "bound"
		} else if rec.Exempt {
			rec.GateState = "exempt"
		} else {
			rec.GateState = "disabled"
		}
		return rec
	}
	if rec.Exempt {
		rec.Allowed = true
		rec.Blocked = false
		rec.GateState = "exempt"
		return rec
	}
	if cfg.ExemptAdmins && rec.IsAdmin {
		rec.Exempt = true
		rec.Allowed = true
		rec.Blocked = false
		rec.GateState = "exempt"
		return rec
	}
	if rec.Bound {
		rec.Allowed = true
		rec.Blocked = false
		rec.GateState = "bound"
		return rec
	}
	if strings.EqualFold(cfg.EnforcementMode, "warn") {
		rec.Allowed = true
		rec.Blocked = false
		rec.GateState = "pending_bind"
		return rec
	}
	if strings.EqualFold(cfg.EnforcementMode, "grace") && cfg.GracePeriodHours > 0 {
		firstSeen := parseFlexibleTime(rec.FirstSeenAt)
		if firstSeen.IsZero() || now.Before(firstSeen.Add(time.Duration(cfg.GracePeriodHours)*time.Hour)) {
			rec.Allowed = true
			rec.Blocked = false
			rec.GateState = "pending_bind"
			return rec
		}
	}
	rec.Allowed = false
	rec.Blocked = true
	rec.GateState = "pending_bind"
	return rec
}

func buildTaskStatus(def TaskDefinition, rec taskStateRecord, running bool) TaskStatus {
	status := rec.Status
	if status == "" {
		status = "idle"
	}
	if running {
		status = "running"
	}
	return TaskStatus{
		ID:             def.ID,
		Name:           def.Name,
		DisplayName:    def.DisplayName,
		Description:    def.Description,
		Category:       def.Category,
		CronExpr:       def.CronExpr,
		IntervalSec:    def.IntervalSec,
		Enabled:        def.Enabled,
		Status:         status,
		Running:        running,
		LastRunAt:      rec.LastRunAt,
		LastFinishedAt: rec.LastFinishedAt,
		LastDurationMS: rec.LastDurationMS,
		LastError:      rec.LastError,
		LastSummary:    rec.LastSummary,
		RunCount:       rec.RunCount,
		FailCount:      rec.FailCount,
		UpdatedAt:      rec.UpdatedAt,
	}
}

func resolveWeekBounds(weekParam string, now time.Time) (string, string, error) {
	return resolveWeekBoundsWithOffset(weekParam, 0, now)
}

func resolveWeekBoundsWithOffset(weekParam string, weekOffset int, now time.Time) (string, string, error) {
	var ref time.Time
	if strings.TrimSpace(weekParam) == "" {
		local := now.In(time.Local)
		ref = time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
	} else {
		parsed, err := time.Parse("2006-01-02", strings.TrimSpace(weekParam))
		if err != nil {
			return "", "", &validationError{msg: "week must be formatted as YYYY-MM-DD"}
		}
		ref = parsed.UTC()
	}
	offsetFromMonday := (int(ref.Weekday()) + 6) % 7
	monday := ref.AddDate(0, 0, -offsetFromMonday)
	if strings.TrimSpace(weekParam) == "" && weekOffset != 0 {
		monday = monday.AddDate(0, 0, weekOffset*7)
	}
	sunday := monday.AddDate(0, 0, 6)
	return monday.Format("2006-01-02"), sunday.Format("2006-01-02"), nil
}

type validationError struct {
	msg string
}

func (e *validationError) Error() string { return e.msg }

func sanitizeErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	return logx.RedactInlineSecrets(err.Error())
}

func parseFlexibleTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		SQLiteTimeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func parseIntParam(r *http.Request, name string, fallback int) int {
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

func parseBoolParam(r *http.Request, name string) bool {
	v := strings.TrimSpace(strings.ToLower(r.URL.Query().Get(name)))
	return v == "1" || v == "true" || v == "yes"
}

func clampInt(val, def, minVal, maxVal int) int {
	if val <= 0 {
		val = def
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func slicePage[T any](in []T, limit, offset int) []T {
	if offset >= len(in) {
		return []T{}
	}
	end := offset + limit
	if end > len(in) {
		end = len(in)
	}
	out := make([]T, end-offset)
	copy(out, in[offset:end])
	return out
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
