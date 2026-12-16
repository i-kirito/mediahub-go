package sysops

import (
	"errors"
	"time"
)

// DomainName identifies the system operations, governance, audit, risk, insight, DB tools,
// user/invite management, and batch operations domain.
const DomainName = "sysops"

// SQLiteTimeLayout is the fixed-width UTC timestamp layout required for all SQLite text columns
// so lexical comparisons and sorting remain strictly monotonic across boundaries.
const SQLiteTimeLayout = "2006-01-02T15:04:05.000000000Z"

const (
	defaultPageLimit       = 50
	maxPageLimit           = 200
	defaultInsightCacheTTL = 2 * time.Minute
	defaultScrapeTTLDays   = 30
	maxBodyBytes           = 1 << 20 // 1 MiB
)

var (
	// ErrInvalidArgument indicates malformed input or missing required fields.
	ErrInvalidArgument = errors.New("sysops: invalid argument")
	// ErrNotFound indicates a requested entity or backup file does not exist.
	ErrNotFound = errors.New("sysops: not found")
	// ErrConfirmationRequired indicates a destructive/batch operation lacks confirm=true.
	ErrConfirmationRequired = errors.New("sysops: confirmation is required (confirm=true)")
	// ErrDryRunBlocked indicates an operation was intercepted by DryRun mode.
	ErrDryRunBlocked = errors.New("sysops: blocked by dry-run mode")
	// ErrPathTraversal indicates an unsafe path, traversal segment, or symlink escape attempt.
	ErrPathTraversal = errors.New("sysops: invalid or unsafe path")
	// ErrCorruptBackup indicates a backup file failed SQLite PRAGMA quick_check.
	ErrCorruptBackup = errors.New("sysops: backup failed integrity check")
	// ErrDependencyNotConfigured indicates a required gateway/DB dependency is missing.
	ErrDependencyNotConfigured = errors.New("sysops: required dependency not configured")
	// ErrInviteExpired indicates an invitation code has expired.
	ErrInviteExpired = errors.New("sysops: invite expired")
	// ErrInviteExhausted indicates an invitation code has reached max_uses.
	ErrInviteExhausted = errors.New("sysops: invite max uses reached")
)

// ---------------- Audit Types ----------------

// AuditEntry is the input payload for RecordAudit.
type AuditEntry struct {
	UserID       string         `json:"user_id"`
	UserName     string         `json:"user_name"`
	Action       string         `json:"action"`
	ResourceType string         `json:"resource_type,omitempty"`
	ResourceID   string         `json:"resource_id,omitempty"`
	IPAddress    string         `json:"ip_address,omitempty"`
	UserAgent    string         `json:"user_agent,omitempty"`
	Details      string         `json:"details,omitempty"`
	DetailsMap   map[string]any `json:"details_map,omitempty"`
	Status       string         `json:"status,omitempty"`
	CreatedAt    time.Time      `json:"-"`
}

// AuditRecord represents a persisted row in telemetry.db audit_logs.
type AuditRecord struct {
	ID           int64   `json:"id"`
	Timestamp    float64 `json:"timestamp"`
	Datetime     string  `json:"datetime"`
	UserID       string  `json:"user_id"`
	UserName     string  `json:"user_name"`
	Action       string  `json:"action"`
	ResourceType string  `json:"resource_type"`
	ResourceID   string  `json:"resource_id"`
	IPAddress    string  `json:"ip_address"`
	UserAgent    string  `json:"user_agent"`
	Details      string  `json:"details"`
	Status       string  `json:"status"`
	CreatedAt    string  `json:"created_at"`
}

// AuditFilter specifies query filters for GET /api/audit/logs.
type AuditFilter struct {
	Actor        string
	Action       string
	Status       string
	ResourceType string
	Since        string
	Query        string
	Limit        int
	Offset       int
}

// AuditListResponse is returned by GET /api/audit/logs.
type AuditListResponse struct {
	Status string        `json:"status"`
	Items  []AuditRecord `json:"items"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}

// AuditCountBucket represents a grouped count bucket for audit summary.
type AuditCountBucket struct {
	Key   string `json:"key"`
	Count int    `json:"count"`
}

// AuditSummaryResponse is returned by GET /api/audit/summary.
type AuditSummaryResponse struct {
	Status         string             `json:"status"`
	Total          int                `json:"total"`
	Last24h        int                `json:"last_24h"`
	ByAction       []AuditCountBucket `json:"by_action"`
	ByStatus       []AuditCountBucket `json:"by_status"`
	TopActors      []AuditCountBucket `json:"top_actors"`
	GeneratedAtUTC string             `json:"generated_at_utc"`
}

// ---------------- Risk Control Types ----------------

// RiskRules configures concurrent playback detection and enforcement.
type RiskRules struct {
	Enabled              bool     `json:"enabled"`
	DryRun               bool     `json:"dry_run"`
	MaxConcurrentStreams int      `json:"max_concurrent_streams"`
	MaxConcurrentDevices int      `json:"max_concurrent_devices"`
	MaxConcurrentIPs     int      `json:"max_concurrent_ips"`
	ExemptAdmins         bool     `json:"exempt_admins"`
	AutoDisableUser      bool     `json:"auto_disable_user"`
	PlayingOnly          bool     `json:"playing_only"`
	CooldownMinutes      int      `json:"cooldown_minutes"`
	WhitelistUserIDs     []string `json:"whitelist_user_ids"`
	UpdatedAt            string   `json:"updated_at,omitempty"`
}

// RiskRulesUpdate allows partial updates via POST /api/risk/rules.
type RiskRulesUpdate struct {
	Enabled              *bool    `json:"enabled,omitempty"`
	DryRun               *bool    `json:"dry_run,omitempty"`
	MaxConcurrentStreams *int     `json:"max_concurrent_streams,omitempty"`
	MaxConcurrentDevices *int     `json:"max_concurrent_devices,omitempty"`
	MaxConcurrentIPs     *int     `json:"max_concurrent_ips,omitempty"`
	ExemptAdmins         *bool    `json:"exempt_admins,omitempty"`
	AutoDisableUser      *bool    `json:"auto_disable_user,omitempty"`
	PlayingOnly          *bool    `json:"playing_only,omitempty"`
	CooldownMinutes      *int     `json:"cooldown_minutes,omitempty"`
	WhitelistUserIDs     []string `json:"whitelist_user_ids,omitempty"`
}

// RiskEvent represents a detected concurrent playback violation.
type RiskEvent struct {
	ID                int64    `json:"id"`
	UserID            string   `json:"user_id"`
	Username          string   `json:"username"`
	RuleType          string   `json:"rule_type"`
	Action            string   `json:"action"` // alert | blocked | would_block | unblocked
	Reason            string   `json:"reason"`
	ConcurrentStreams int      `json:"concurrent_streams"`
	UniqueDevices     int      `json:"unique_devices"`
	UniqueIPs         int      `json:"unique_ips"`
	IPs               []string `json:"ips"`
	Devices           []string `json:"devices"`
	DryRun            bool     `json:"dry_run"`
	Resolved          bool     `json:"resolved"`
	ResolvedAt        string   `json:"resolved_at,omitempty"`
	ResolvedBy        string   `json:"resolved_by,omitempty"`
	CreatedAt         string   `json:"created_at"`
}

// RiskEventFilter filters GET /api/risk/events.
type RiskEventFilter struct {
	UserID   string
	Action   string
	Resolved *bool
	Limit    int
	Offset   int
}

// RiskCheckRequest configures an on-demand risk scan via POST /api/risk/check.
type RiskCheckRequest struct {
	DryRun *bool `json:"dry_run,omitempty"`
}

// RiskCheckResponse summarizes the outcome of POST /api/risk/check.
type RiskCheckResponse struct {
	Status          string      `json:"status"`
	DryRun          bool        `json:"dry_run"`
	SessionsScanned int         `json:"sessions_scanned"`
	UsersEvaluated  int         `json:"users_evaluated"`
	ViolationsFound int         `json:"violations_found"`
	UsersDisabled   int         `json:"users_disabled"`
	Events          []RiskEvent `json:"events"`
	CheckedAtUTC    string      `json:"checked_at_utc"`
}

// RiskStatusResponse is returned by GET /api/risk/status.
type RiskStatusResponse struct {
	Status            string    `json:"status"`
	Enabled           bool      `json:"enabled"`
	DryRun            bool      `json:"dry_run"`
	Rules             RiskRules `json:"rules"`
	OpenEvents        int       `json:"open_events"`
	TotalEvents       int       `json:"total_events"`
	BlockedUsersCount int       `json:"blocked_users_count"`
	LastCheckedAt     string    `json:"last_checked_at,omitempty"`
}

// RiskUnblockRequest is the body for POST /api/risk/users/{user_id}/unblock.
type RiskUnblockRequest struct {
	DryRun *bool  `json:"dry_run,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ---------------- Quality Insight Types ----------------

// InsightBucket holds aggregated distribution metrics for a codec, resolution, or bitrate band.
type InsightBucket struct {
	Key        string  `json:"key"`
	Count      int     `json:"count"`
	Percentage float64 `json:"percentage"`
	TotalBytes int64   `json:"total_bytes,omitempty"`
}

// InsightItemSummary represents a media item inspected for quality insight.
type InsightItemSummary struct {
	ItemID      string `json:"item_id"`
	Title       string `json:"title"`
	MediaType   string `json:"media_type"`
	LibraryName string `json:"library_name"`
	Resolution  string `json:"resolution"`
	VideoCodec  string `json:"video_codec"`
	AudioCodec  string `json:"audio_codec"`
	Bitrate     int64  `json:"bitrate"`
	SizeBytes   int64  `json:"size_bytes"`
	HasHDR      bool   `json:"has_hdr"`
	HasDoVi     bool   `json:"has_dovi"`
	Score       int    `json:"score"`
	Reason      string `json:"reason,omitempty"`
}

// InsightSummaryResponse is returned by GET /api/insight/summary.
type InsightSummaryResponse struct {
	Status               string          `json:"status"`
	Source               string          `json:"source"`
	Cached               bool            `json:"cached"`
	TotalItems           int             `json:"total_items"`
	TotalSizeBytes       int64           `json:"total_size_bytes"`
	AverageScore         float64         `json:"average_score"`
	HDRCount             int             `json:"hdr_count"`
	DoViCount            int             `json:"dovi_count"`
	LowQualityCount      int             `json:"low_quality_count"`
	UpgradeCandidateCount int            `json:"upgrade_candidate_count"`
	BitrateBuckets       []InsightBucket `json:"bitrate_buckets"`
	TopCodecs            []InsightBucket `json:"top_codecs"`
	Resolutions          []InsightBucket `json:"resolutions"`
	GeneratedAtUTC       string          `json:"generated_at_utc"`
}

// InsightDistributionResponse is returned by /api/insight/codecs and /api/insight/resolutions.
type InsightDistributionResponse struct {
	Status         string          `json:"status"`
	Source         string          `json:"source"`
	Cached         bool            `json:"cached"`
	TotalItems     int             `json:"total_items"`
	Buckets        []InsightBucket `json:"buckets"`
	AudioBuckets   []InsightBucket `json:"audio_buckets,omitempty"`
	HDRCount       int             `json:"hdr_count,omitempty"`
	DoViCount      int             `json:"dovi_count,omitempty"`
	GeneratedAtUTC string          `json:"generated_at_utc"`
}

// InsightLowQualityFilter filters GET /api/insight/low-quality.
type InsightLowQualityFilter struct {
	LibraryName string
	MediaType   string
	MaxScore    int
	Refresh     bool
	Limit       int
	Offset      int
}

// InsightLowQualityResponse is returned by GET /api/insight/low-quality.
type InsightLowQualityResponse struct {
	Status         string               `json:"status"`
	Source         string               `json:"source"`
	Cached         bool                 `json:"cached"`
	MaxScore       int                  `json:"max_score"`
	Items          []InsightItemSummary `json:"items"`
	Total          int                  `json:"total"`
	Limit          int                  `json:"limit"`
	Offset         int                  `json:"offset"`
	GeneratedAtUTC string               `json:"generated_at_utc"`
}

// ---------------- Scrape History Types ----------------

// ScrapeEventInput is the payload for POST /api/scrape-history/record.
type ScrapeEventInput struct {
	ItemKey    string         `json:"item_key"`
	EventType  string         `json:"event_type"`
	Detail     map[string]any `json:"detail,omitempty"`
	DetailJSON string         `json:"detail_json,omitempty"`
	OccurredAt float64        `json:"occurred_at,omitempty"`
	CreatedAt  time.Time      `json:"-"`
}

// ScrapeEvent represents a persisted row in telemetry.db emby_scrape_events.
type ScrapeEvent struct {
	ID         int64          `json:"id"`
	ItemKey    string         `json:"item_key"`
	EventType  string         `json:"event_type"`
	DetailJSON string         `json:"detail_json"`
	Detail     map[string]any `json:"detail,omitempty"`
	OccurredAt float64        `json:"occurred_at"`
	CreatedAt  string         `json:"created_at"`
}

// ScrapeHistoryFilter filters GET /api/scrape-history/events.
type ScrapeHistoryFilter struct {
	ItemKey   string
	EventType string
	Since     string
	Query     string
	Limit     int
	Offset    int
}

// ScrapeHistoryListResponse is returned by GET /api/scrape-history/events.
type ScrapeHistoryListResponse struct {
	Status string        `json:"status"`
	Items  []ScrapeEvent `json:"items"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}

// ScrapeSummaryResponse is returned by GET /api/scrape-history/summary.
type ScrapeSummaryResponse struct {
	Status        string             `json:"status"`
	TotalEvents   int                `json:"total_events"`
	UniqueItems   int                `json:"unique_items"`
	Last24hEvents int                `json:"last_24h_events"`
	RetentionDays int                `json:"retention_days"`
	ByEventType   []AuditCountBucket `json:"by_event_type"`
	OldestAt      string             `json:"oldest_at,omitempty"`
	NewestAt      string             `json:"newest_at,omitempty"`
}

// ---------------- SQLite DB Tools Types ----------------

// DBHealthDetail describes runtime PRAGMA & file health for one SQLite database.
type DBHealthDetail struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	Configured    bool   `json:"configured"`
	Healthy       bool   `json:"healthy"`
	QuickCheck    string `json:"quick_check"`
	JournalMode   string `json:"journal_mode"`
	PageSize      int64  `json:"page_size"`
	PageCount     int64  `json:"page_count"`
	FreelistCount int64  `json:"freelist_count"`
	FileSizeBytes int64  `json:"file_size_bytes"`
	WALSizeBytes  int64  `json:"wal_size_bytes"`
	SHMSizeBytes  int64  `json:"shm_size_bytes"`
	SchemaVersion string `json:"schema_version,omitempty"`
	Error         string `json:"error,omitempty"`
}

// DBHealthResponse is returned by GET /api/db/health.
type DBHealthResponse struct {
	Status    string         `json:"status"`
	Healthy   bool           `json:"healthy"`
	MediaHub  DBHealthDetail `json:"mediahub"`
	Telemetry DBHealthDetail `json:"telemetry"`
}

// DBTableCount represents row count statistics for one SQLite table.
type DBTableCount struct {
	Database string `json:"database"`
	Table    string `json:"table"`
	RowCount int64  `json:"row_count"`
}

// DBTablesResponse is returned by GET /api/db/tables.
type DBTablesResponse struct {
	Status string         `json:"status"`
	Tables []DBTableCount `json:"tables"`
}

// DBCheckpointResult holds the result of PRAGMA wal_checkpoint(PASSIVE) for one DB.
type DBCheckpointResult struct {
	Database          string `json:"database"`
	Busy              int    `json:"busy"`
	LogFrames         int    `json:"log_frames"`
	CheckpointedFrame int    `json:"checkpointed_frames"`
	Error             string `json:"error,omitempty"`
}

// DBBackupInfo describes a validated backup file inside backupDir.
type DBBackupInfo struct {
	Filename   string `json:"filename"`
	Database   string `json:"database,omitempty"`
	SizeBytes  int64  `json:"size_bytes"`
	ModifiedAt string `json:"modified_at"`
}

// DBBackupRequest configures POST /api/db/backup.
type DBBackupRequest struct {
	DB       string `json:"db,omitempty"` // "mediahub" (default), "telemetry", "all"
	Filename string `json:"filename,omitempty"`
}

// DBRestoreRequest configures POST /api/db/restore.
type DBRestoreRequest struct {
	DB       string `json:"db,omitempty"` // "mediahub" (default) or "telemetry"
	Filename string `json:"filename"`
	Confirm  bool   `json:"confirm"`
	DryRun   *bool  `json:"dry_run,omitempty"`
}

// DBRestoreResponse summarizes POST /api/db/restore.
type DBRestoreResponse struct {
	Status     string `json:"status"`
	Database   string `json:"database"`
	Filename   string `json:"filename"`
	QuickCheck string `json:"quick_check"`
	DryRun     bool   `json:"dry_run"`
	Restored   bool   `json:"restored"`
	Message    string `json:"message"`
}

// ---------------- Users, Invites & Batch Operations Types ----------------

// ManagedUser represents a merged Emby user + mediahub users_meta record.
type ManagedUser struct {
	UserID                string   `json:"user_id"`
	Username              string   `json:"username"`
	IsAdmin               bool     `json:"is_admin"`
	IsDisabled            bool     `json:"is_disabled"`
	IsHidden              bool     `json:"is_hidden"`
	EnableDownloading     bool     `json:"enable_content_downloading"`
	EnableAllFolders      bool     `json:"enable_all_folders"`
	EnabledFolders        []string `json:"enabled_folders,omitempty"`
	SimultaneousLimit     int      `json:"simultaneous_stream_limit"`
	LastLoginDate         string   `json:"last_login_date,omitempty"`
	LastActivityDate      string   `json:"last_activity_date,omitempty"`
	ExpireDate            string   `json:"expire_date,omitempty"`
	IsExpired             bool     `json:"is_expired"`
	Note                  string   `json:"note,omitempty"`
	Remark                string   `json:"remark,omitempty"`
	MaxConcurrent         int      `json:"max_concurrent"`
	RiskLevel             string   `json:"risk_level"`
	IsVIP                 bool     `json:"is_vip"`
	Points                int      `json:"points"`
	BlockRoutes           string   `json:"block_routes,omitempty"`
	AllowRoutes           string   `json:"allow_routes,omitempty"`
	AdminDisabled         bool     `json:"admin_disabled"`
	Tags                  string   `json:"tags,omitempty"`
	HiddenLibraries       string   `json:"hidden_libraries,omitempty"`
	UpdatedAt             string   `json:"updated_at,omitempty"`
}

// UserListFilter filters GET /api/users/list.
type UserListFilter struct {
	Query  string
	Status string // all | active | disabled | expired | vip
	Limit  int
	Offset int
}

// UserExpiryUpdateRequest configures POST /api/users/{id}/expiry.
type UserExpiryUpdateRequest struct {
	ExpireDate string `json:"expire_date,omitempty"` // RFC3339 or YYYY-MM-DD or "" to clear
	Days       *int   `json:"days,omitempty"`        // extend by N days
	Note       string `json:"note,omitempty"`
	DryRun     *bool  `json:"dry_run,omitempty"`
}

// UserPolicyUpdateRequest configures POST /api/users/{id}/policy.
type UserPolicyUpdateRequest struct {
	IsDisabled            *bool    `json:"is_disabled,omitempty"`
	IsHidden              *bool    `json:"is_hidden,omitempty"`
	EnableDownloading     *bool    `json:"enable_content_downloading,omitempty"`
	EnableAllFolders      *bool    `json:"enable_all_folders,omitempty"`
	EnabledFolders        []string `json:"enabled_folders,omitempty"`
	SimultaneousLimit     *int     `json:"simultaneous_stream_limit,omitempty"`
	MaxConcurrent         *int     `json:"max_concurrent,omitempty"`
	IsVIP                 *bool    `json:"is_vip,omitempty"`
	RiskLevel             *string  `json:"risk_level,omitempty"`
	BlockRoutes           *string  `json:"block_routes,omitempty"`
	AllowRoutes           *string  `json:"allow_routes,omitempty"`
	Remark                *string  `json:"remark,omitempty"`
	Tags                  *string  `json:"tags,omitempty"`
	HiddenLibraries       *string  `json:"hidden_libraries,omitempty"`
	DryRun                *bool    `json:"dry_run,omitempty"`
}

// Invite represents a persisted registration/trial invitation code.
type Invite struct {
	Code           string `json:"code"`
	Days           int    `json:"days"`
	UsedCount      int    `json:"used_count"`
	MaxUses        int    `json:"max_uses"`
	CreatedAt      string `json:"created_at"`
	ExpiresAt      string `json:"expires_at,omitempty"`
	UsedAt         string `json:"used_at,omitempty"`
	UsedBy         string `json:"used_by,omitempty"`
	Status         int    `json:"status"` // 0=active, 1=exhausted/used, 2=disabled/revoked
	TemplateUserID string `json:"template_user_id,omitempty"`
	Type           string `json:"type"`
	Routes         string `json:"routes,omitempty"`
	RouteMode      string `json:"route_mode"`
	Note           string `json:"note,omitempty"`
}

// CreateInviteRequest configures POST /api/invites/create.
type CreateInviteRequest struct {
	Days           int    `json:"days"`
	MaxUses        int    `json:"max_uses"`
	ExpiresInHours int    `json:"expires_in_hours,omitempty"`
	ExpiresAt      string `json:"expires_at,omitempty"`
	Type           string `json:"type,omitempty"`
	TemplateUserID string `json:"template_user_id,omitempty"`
	Routes         string `json:"routes,omitempty"`
	RouteMode      string `json:"route_mode,omitempty"`
	Note           string `json:"note,omitempty"`
	Count          int    `json:"count,omitempty"`
	DryRun         *bool  `json:"dry_run,omitempty"`
}

// InviteFilter filters GET /api/invites/list.
type InviteFilter struct {
	Type   string
	Status *int
	Query  string
	Limit  int
	Offset int
}

// BatchRenewRequest configures POST /api/operations/batch-renew.
type BatchRenewRequest struct {
	UserIDs []string `json:"user_ids"`
	Days    int      `json:"days"`
	DryRun  *bool    `json:"dry_run,omitempty"` // defaults to true
	Confirm bool     `json:"confirm"`
	Note    string   `json:"note,omitempty"`
}

// BatchDisableRequest configures POST /api/operations/batch-disable.
type BatchDisableRequest struct {
	UserIDs []string `json:"user_ids"`
	Disable *bool    `json:"disable,omitempty"` // defaults to true
	Reason  string   `json:"reason,omitempty"`
	DryRun  *bool    `json:"dry_run,omitempty"` // defaults to true
	Confirm bool     `json:"confirm"`
}

// BatchOperationItem describes one affected user in a batch operation preview or execution.
type BatchOperationItem struct {
	UserID        string `json:"user_id"`
	Username      string `json:"username,omitempty"`
	PreviousValue string `json:"previous_value,omitempty"`
	NewValue      string `json:"new_value,omitempty"`
	Status        string `json:"status"` // preview | updated | failed
	Error         string `json:"error,omitempty"`
}

// BatchOperationResponse is returned by /api/operations/batch-renew and /api/operations/batch-disable.
type BatchOperationResponse struct {
	Status        string               `json:"status"`
	Operation     string               `json:"operation"`
	DryRun        bool                 `json:"dry_run"`
	Executed      bool                 `json:"executed"`
	AffectedCount int                  `json:"affected_count"`
	FailedCount   int                  `json:"failed_count"`
	Items         []BatchOperationItem `json:"items"`
}
