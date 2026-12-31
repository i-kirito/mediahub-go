package ops

import (
	"context"
	"time"
)

// DomainName identifies the system operations, scheduler, backup, and plugin orchestration domain.
const DomainName = "ops"

// SQLiteTimeLayout is the fixed-width UTC timestamp layout required for all SQLite text columns
// so lexical comparisons and sorting remain strictly monotonic across boundaries.
const SQLiteTimeLayout = "2006-01-02T15:04:05.000000000Z"

// EmbyUserSummary represents basic Emby user metadata needed for 115 binding gate evaluation.
type EmbyUserSummary struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IsAdmin    bool   `json:"is_admin"`
	IsDisabled bool   `json:"is_disabled"`
}

// EmbyUserProvider abstracts Emby user directory lookups without coupling ops to concrete HTTP clients.
type EmbyUserProvider interface {
	ListUsers(ctx context.Context) ([]EmbyUserSummary, error)
	GetUser(ctx context.Context, userID string) (*EmbyUserSummary, error)
}

// CalendarEntry represents one scheduled TV episode or air-date item in the weekly calendar.
type CalendarEntry struct {
	ID               string `json:"id"`
	SeriesID         string `json:"series_id"`
	SeriesName       string `json:"series_name"`
	TMDBID           string `json:"tmdb_id,omitempty"`
	Season           int    `json:"season"`
	Episode          int    `json:"episode"`
	EpisodeTitle     string `json:"episode_title,omitempty"`
	EpName           string `json:"ep_name,omitempty"`
	AirDate          string `json:"air_date"`         // YYYY-MM-DD
	Status           string `json:"status,omitempty"` // ready | missing | today | upcoming
	InLibrary        bool   `json:"in_library"`
	PosterPath       string `json:"poster_path,omitempty"`
	PosterURL        string `json:"poster_url,omitempty"`
	Overview         string `json:"overview,omitempty"`
	SeriesOverview   string `json:"series_overview,omitempty"`
	CalendarEpisodes []int  `json:"calendar_episodes,omitempty"`
}

// EmbyTaskProvider abstracts Emby /ScheduledTasks operations for the legacy task center.
type EmbyTaskProvider interface {
	ListScheduledTasks(ctx context.Context) ([]map[string]any, error)
	GetScheduledTask(ctx context.Context, taskID string) (map[string]any, error)
	StartScheduledTask(ctx context.Context, taskID string) error
	StopScheduledTask(ctx context.Context, taskID string) error
	UpdateScheduledTask(ctx context.Context, taskID string, task map[string]any) error
}

// CalendarProvider fetches weekly airing schedules from TMDB/Emby/Sonarr integrations.
type CalendarProvider interface {
	GetWeeklyCalendar(ctx context.Context, weekStart, weekEnd string) ([]CalendarEntry, error)
}

// CalendarMetaProvider is optionally implemented by CalendarProvider adapters
// to expose Emby server metadata for GET /api/calendar/weekly.
type CalendarMetaProvider interface {
	ServerID(ctx context.Context) (string, error)
	EmbyURL() string
}

// SearchQuery defines normalized parameters for global/media search.
type SearchQuery struct {
	Query     string `json:"query"`
	MediaType string `json:"media_type"` // all | movie | series | episode | person
	Source    string `json:"source"`     // all | emby | tmdb | local
	Limit     int    `json:"limit"`
	Offset    int    `json:"offset"`
}

// SearchResultItem represents a unified search result entry across Emby/TMDB/local indexes.
type SearchResultItem struct {
	ID         string  `json:"id"`
	Source     string  `json:"source"` // emby | tmdb | local
	MediaType  string  `json:"media_type"`
	Title      string  `json:"title"`
	OrigTitle  string  `json:"original_title,omitempty"`
	Year       int     `json:"year,omitempty"`
	Overview   string  `json:"overview,omitempty"`
	PosterPath string  `json:"poster_path,omitempty"`
	TMDBID     string  `json:"tmdb_id,omitempty"`
	EmbyID     string  `json:"emby_id,omitempty"`
	InLibrary  bool    `json:"in_library"`
	Score      float64 `json:"score,omitempty"`
}

// MediaSearchProvider searches a specific backend (Emby, TMDB, etc.) for media/global items.
type MediaSearchProvider interface {
	SearchMedia(ctx context.Context, query SearchQuery) ([]SearchResultItem, error)
}

// BindingGateConfig configures the 115 forced binding playback gate and reminder banner.
type BindingGateConfig struct {
	Enabled              bool   `json:"enabled"`
	EnforcementMode      string `json:"enforcement_mode"` // "block" | "warn" | "grace"
	ExemptAdmins         bool   `json:"exempt_admins"`
	GracePeriodHours     int    `json:"grace_period_hours"`
	LoginReminderEnabled bool   `json:"login_reminder_enabled"`
	ReminderTitle        string `json:"reminder_title"`
	ReminderMessage      string `json:"reminder_message"`
	UpdatedAt            string `json:"updated_at,omitempty"`
}

// BindingGateConfigUpdate is the partial update payload for POST /api/manage/115-binding/config.
type BindingGateConfigUpdate struct {
	Enabled              *bool   `json:"enabled,omitempty"`
	EnforcementMode      *string `json:"enforcement_mode,omitempty"`
	ExemptAdmins         *bool   `json:"exempt_admins,omitempty"`
	GracePeriodHours     *int    `json:"grace_period_hours,omitempty"`
	LoginReminderEnabled *bool   `json:"login_reminder_enabled,omitempty"`
	ReminderTitle        *string `json:"reminder_title,omitempty"`
	ReminderMessage      *string `json:"reminder_message,omitempty"`
}

// User115BindingProvider exposes the media server's own 115 binding state
// (FBZ stores it on the user as preferredCloud115AccountId). Optional: when the
// provider is absent the local binding table stays the only source.
type User115BindingProvider interface {
	ListUser115Bindings(ctx context.Context) (map[string]User115Binding, error)
}

// User115Binding represents one user's 115 binding and gate exemption state (never holds secrets).
type User115Binding struct {
	UserID         string `json:"user_id"`
	Username       string `json:"username"`
	IsAdmin        bool   `json:"is_admin"`
	Bound          bool   `json:"bound"`
	UID115         string `json:"uid_115,omitempty"`
	CID            string `json:"cid,omitempty"`
	Exempt         bool   `json:"exempt"`
	ExemptReason   string `json:"exempt_reason,omitempty"`
	ExemptBy       string `json:"exempt_by,omitempty"`
	ExemptAt       string `json:"exempt_at,omitempty"`
	BoundAt        string `json:"bound_at,omitempty"`
	FirstSeenAt    string `json:"first_seen_at,omitempty"`
	LastVerifiedAt string `json:"last_verified_at,omitempty"`
	GateState      string `json:"gate_state"` // bound | exempt | pending_bind | disabled
	Allowed        bool   `json:"allowed"`
	Blocked        bool   `json:"blocked"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	// RequirePersonal115 mirrors FBZ requirePersonalCloud115 (user must bind own 115).
	RequirePersonal115  bool   `json:"require_personal_115,omitempty"`
	BindingMode         string `json:"binding_mode,omitempty"`
	AccountStatus       string `json:"account_status,omitempty"`
	PersonalAccountName string `json:"personal_account_name,omitempty"`
	AssignedAccountName string `json:"assigned_account_name,omitempty"`
	AuthMode            string `json:"auth_mode,omitempty"`
}

// PlaybackGuardResponse is returned by GET /api/115-playback-guard.
type PlaybackGuardResponse struct {
	Status           string `json:"status"`
	Enabled          bool   `json:"enabled"`
	UserID           string `json:"user_id"`
	Allowed          bool   `json:"allowed"`
	Blocked          bool   `json:"blocked"`
	Bound            bool   `json:"bound"`
	Exempt           bool   `json:"exempt"`
	InGrace          bool   `json:"in_grace,omitempty"`
	Warn             bool   `json:"warn,omitempty"`
	Reason           string `json:"reason"`
	Action           string `json:"action,omitempty"`
	EnforcementMode  string `json:"enforcement_mode"`
	GracePeriodHours int    `json:"grace_period_hours"`
	CheckedAt        string `json:"checked_at"`
}

// Manage115StatusResponse is returned by GET /api/manage/115-binding/status.
type Manage115StatusResponse struct {
	Status       string                 `json:"status"`
	Config       BindingGateConfig      `json:"config"`
	TotalUsers   int                    `json:"total_users"`
	BoundUsers   int                    `json:"bound_users"`
	UnboundUsers int                    `json:"unbound_users"`
	ExemptUsers  int                    `json:"exempt_users"`
	BlockedUsers int                    `json:"blocked_users"`
	UserGuard    *PlaybackGuardResponse `json:"user_guard,omitempty"`
	CheckedAt    string                 `json:"checked_at"`
}

// Manage115UsersResponse is returned by GET /api/manage/115-binding/users.
type Manage115UsersResponse struct {
	Status   string           `json:"status"`
	Items    []User115Binding `json:"items"`
	Total    int              `json:"total"`
	Limit    int              `json:"limit"`
	Offset   int              `json:"offset"`
	Warnings []string         `json:"warnings,omitempty"`
}

// ExemptUserRequest is the body for POST /api/manage/115-binding/users/{user_id}/exempt.
type ExemptUserRequest struct {
	Exempt *bool  `json:"exempt,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// User115StatusResponse is returned by GET /api/user/115-binding/status.
type User115StatusResponse struct {
	Status          string `json:"status"`
	UserID          string `json:"user_id"`
	Username        string `json:"username"`
	GateEnabled     bool   `json:"gate_enabled"`
	EnforcementMode string `json:"enforcement_mode"`
	Bound           bool   `json:"bound"`
	Exempt          bool   `json:"exempt"`
	Allowed         bool   `json:"allowed"`
	Blocked         bool   `json:"blocked"`
	UID115          string `json:"uid_115,omitempty"`
	CID             string `json:"cid,omitempty"`
	GateState       string `json:"gate_state"`
	BoundAt         string `json:"bound_at,omitempty"`
	LastVerifiedAt  string `json:"last_verified_at,omitempty"`
	CheckedAt       string `json:"checked_at"`
}

// User115LoginReminderResponse is returned by GET /api/user/115-binding/login-reminder.
type User115LoginReminderResponse struct {
	Status          string `json:"status"`
	UserID          string `json:"user_id"`
	ShowReminder    bool   `json:"show_reminder"`
	GateEnabled     bool   `json:"gate_enabled"`
	Bound           bool   `json:"bound"`
	Exempt          bool   `json:"exempt"`
	EnforcementMode string `json:"enforcement_mode"`
	Title           string `json:"title,omitempty"`
	Message         string `json:"message,omitempty"`
	CheckedAt       string `json:"checked_at"`
}

// CalendarDay groups episodes airing on a single YYYY-MM-DD date.
type CalendarDay struct {
	Date      string          `json:"date"`
	Weekday   string          `json:"weekday,omitempty"`
	WeekdayCN string          `json:"weekday_cn"`
	IsToday   bool            `json:"is_today"`
	Episodes  []CalendarEntry `json:"episodes"`
	Items     []CalendarEntry `json:"items"`
}

// WeeklyCalendarResponse is returned by GET /api/calendar/weekly.
type WeeklyCalendarResponse struct {
	Status      string          `json:"status"`
	WeekStart   string          `json:"week_start"`
	WeekEnd     string          `json:"week_end"`
	DateRange   string          `json:"date_range"`
	CurrentTTL  int             `json:"current_ttl"`
	ServerID    string          `json:"server_id"`
	EmbyURL     string          `json:"emby_url,omitempty"`
	Days        []CalendarDay   `json:"days"`
	Items       []CalendarEntry `json:"items"`
	Total       int             `json:"total"`
	Cached      bool            `json:"cached"`
	Stale       bool            `json:"stale,omitempty"`
	Warnings    []string        `json:"warnings,omitempty"`
	EmptyReason string          `json:"empty_reason,omitempty"`
	GeneratedAt string          `json:"generated_at"`
}

// CalendarCompactEntry carries only the fields needed by the dashboard today card.
type CalendarCompactEntry struct {
	SeriesID   string `json:"series_id"`
	SeriesName string `json:"series_name"`
	Season     int    `json:"season"`
	Episode    int    `json:"episode"`
	Status     string `json:"status,omitempty"`
	InLibrary  bool   `json:"in_library,omitempty"`
	PosterPath string `json:"poster_path,omitempty"`
	PosterURL  string `json:"poster_url,omitempty"`
}

// CalendarCompactDay is the lightweight today-only day used by /api/calendar/weekly?compact=1.
type CalendarCompactDay struct {
	Date      string                 `json:"date"`
	Weekday   string                 `json:"weekday,omitempty"`
	WeekdayCN string                 `json:"weekday_cn,omitempty"`
	IsToday   bool                   `json:"is_today"`
	Items     []CalendarCompactEntry `json:"items"`
}

// WeeklyCalendarCompactResponse is the dashboard-friendly projection of the weekly calendar.
type WeeklyCalendarCompactResponse struct {
	Status      string               `json:"status"`
	WeekStart   string               `json:"week_start"`
	WeekEnd     string               `json:"week_end"`
	DateRange   string               `json:"date_range"`
	CurrentTTL  int                  `json:"current_ttl"`
	Days        []CalendarCompactDay `json:"days"`
	Total       int                  `json:"total"`
	Cached      bool                 `json:"cached"`
	Stale       bool                 `json:"stale,omitempty"`
	EmptyReason string               `json:"empty_reason,omitempty"`
	GeneratedAt string               `json:"generated_at"`
}

// SearchResponse is returned by GET /api/search and GET /api/search/media.
type SearchResponse struct {
	Status   string             `json:"status"`
	Query    string             `json:"query"`
	Type     string             `json:"type"`
	Source   string             `json:"source"`
	Items    []SearchResultItem `json:"items"`
	Total    int                `json:"total"`
	Limit    int                `json:"limit"`
	Offset   int                `json:"offset"`
	TookMS   int64              `json:"took_ms"`
	Warnings []string           `json:"warnings,omitempty"`
}

// TaskDefinition describes a scheduled operational task.
type TaskDefinition struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Description string `json:"description"`
	Category    string `json:"category"`
	CronExpr    string `json:"cron_expr,omitempty"`
	IntervalSec int    `json:"interval_sec,omitempty"`
	Enabled     bool   `json:"enabled"`
}

// TaskRunResult summarizes the outcome of a single task execution.
type TaskRunResult struct {
	Summary string         `json:"summary"`
	Details map[string]any `json:"details,omitempty"`
}

// TaskHandler executes a scheduled task synchronously within ctx.
type TaskHandler func(ctx context.Context) (TaskRunResult, error)

// TaskStatus represents the combined definition and persisted runtime state of a task.
type TaskStatus struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	DisplayName    string `json:"display_name"`
	Description    string `json:"description"`
	Category       string `json:"category"`
	CronExpr       string `json:"cron_expr,omitempty"`
	IntervalSec    int    `json:"interval_sec,omitempty"`
	Enabled        bool   `json:"enabled"`
	Status         string `json:"status"` // idle | running | succeeded | failed
	Running        bool   `json:"running"`
	LastRunAt      string `json:"last_run_at,omitempty"`
	LastFinishedAt string `json:"last_finished_at,omitempty"`
	LastDurationMS int64  `json:"last_duration_ms"`
	LastError      string `json:"last_error,omitempty"`
	LastSummary    string `json:"last_summary,omitempty"`
	RunCount       int64  `json:"run_count"`
	FailCount      int64  `json:"fail_count"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// TasksListResponse is returned by GET /api/tasks.
type TasksListResponse struct {
	Status string       `json:"status"`
	Tasks  []TaskStatus `json:"tasks"`
	Total  int          `json:"total"`
}

// TaskRunRequest is the optional body for POST /api/tasks/{id}/run.
type TaskRunRequest struct {
	Async bool `json:"async,omitempty"`
}

// TaskRunResponse is returned by POST /api/tasks/{id}/run.
type TaskRunResponse struct {
	Status string         `json:"status"`
	Task   TaskStatus     `json:"task"`
	Result *TaskRunResult `json:"result,omitempty"`
	Async  bool           `json:"async,omitempty"`
	Error  string         `json:"error,omitempty"`
}

// DefaultBindingGateConfig returns safe defaults for the 115 binding gate.
func DefaultBindingGateConfig() BindingGateConfig {
	return BindingGateConfig{
		Enabled:              false,
		EnforcementMode:      "block",
		ExemptAdmins:         true,
		GracePeriodHours:     0,
		LoginReminderEnabled: true,
		ReminderTitle:        "请绑定 115 账号",
		ReminderMessage:      "为保障正常观影与转存服务，请先完成 115 账号绑定。",
	}
}

// DefaultTaskDefinitions returns standard operational task metadata.
func DefaultTaskDefinitions() []TaskDefinition {
	return []TaskDefinition{
		{
			ID:          "playback_snapshot_sync",
			Name:        "playback_snapshot_sync",
			DisplayName: "播放记录快照同步",
			Description: "同步 Emby playback_reporting.db 到本地只读快照库",
			Category:    "analytics",
			IntervalSec: 30,
			Enabled:     true,
		},
		{
			ID:          "telemetry_cleanup",
			Name:        "telemetry_cleanup",
			DisplayName: "遥测日志 TTL 清理",
			Description: "按保留周期清理 telemetry.db 过期事件并执行增量回收",
			Category:    "maintenance",
			CronExpr:    "0 3 * * *",
			Enabled:     true,
		},
		{
			ID:          "download_cleanup",
			Name:        "download_cleanup",
			DisplayName: "下载假种与死种巡检",
			Description: "检测下载器中的卡死任务与假种陷阱并记录清理历史",
			Category:    "ingestion",
			IntervalSec: 900,
			Enabled:     true,
		},
		{
			ID:          "calendar_weekly_sync",
			Name:        "calendar_weekly_sync",
			DisplayName: "追剧日历周表刷新",
			Description: "刷新本周追剧日历与入库状态缓存",
			Category:    "media",
			IntervalSec: 1800,
			Enabled:     true,
		},
	}
}

type taskStateRecord struct {
	TaskID         string
	Status         string
	LastRunAt      string
	LastFinishedAt string
	LastDurationMS int64
	LastError      string
	LastSummary    string
	RunCount       int64
	FailCount      int64
	UpdatedAt      string
}

// suppress unused import lint if time isn't directly in types
var _ = time.UTC
