package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// DomainName identifies the MediaHub plugin center and plugin business runtime domain.
const DomainName = "plugins"

// SQLiteTimeLayout is the fixed-width UTC timestamp layout required for all SQLite text columns.
const SQLiteTimeLayout = "2006-01-02T15:04:05.000000000Z"

var (
	// ErrNotFound indicates a requested plugin, job, rule, record, or backup file does not exist.
	ErrNotFound = errors.New("plugins: resource not found")
	// ErrInvalidArgument indicates invalid caller input or malformed payload.
	ErrInvalidArgument = errors.New("plugins: invalid argument")
	// ErrPluginRetired indicates an attempt to enable or execute a permanently retired plugin (e.g. re0_to_fcloudpan).
	ErrPluginRetired = errors.New("plugins: plugin is retired and cannot be enabled")
	// ErrPluginDisabled indicates an attempt to run a disabled plugin operation.
	ErrPluginDisabled = errors.New("plugins: plugin is disabled")
	// ErrEncryptionKeyRequired indicates an attempt to persist non-empty secret config without an explicit encryption key.
	ErrEncryptionKeyRequired = errors.New("plugins: encryption key is required to persist secret credentials")
	// ErrPathTraversal indicates a rejected path traversal or symlink escape attempt in user_backup.
	ErrPathTraversal = errors.New("plugins: path traversal or symlink escape forbidden")
	// ErrConfirmationRequired indicates a destructive or live mutation requires explicit confirm=true.
	ErrConfirmationRequired = errors.New("plugins: explicit confirm=true is required")
	// ErrInvalidStateTransition indicates a job or resource cannot transition from its current state.
	ErrInvalidStateTransition = errors.New("plugins: invalid state transition")
	// ErrDependencyNotConfigured indicates a required external gateway is not wired.
	ErrDependencyNotConfigured = errors.New("plugins: required external dependency is not configured")
)

func formatSQLiteTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(SQLiteTimeLayout)
}

func boolPtrVal(b *bool, fallback bool) bool {
	if b == nil {
		return fallback
	}
	return *b
}

// PluginDefinition describes the static metadata and runtime state of one of the 14 built-in plugins.
type PluginDefinition struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Version       string            `json:"version"`
	Description   string            `json:"description"`
	Stage         string            `json:"stage"`
	Category      string            `json:"category"`
	Enabled        bool              `json:"enabled"`
	Retired        bool              `json:"retired"`
	HiddenInCenter bool              `json:"-"`
	HasPanel       bool              `json:"has_panel"`
	Icon          string            `json:"icon"`
	IconColor     string            `json:"icon_color"`
	Author        string            `json:"author"`
	Compatibility string            `json:"compatibility"`
	Permissions   []string          `json:"permissions"`
	Panel         *PluginPanelMeta  `json:"panel,omitempty"`
	Runtime       PluginRuntimeMeta `json:"runtime"`
	MergedIDs     []string          `json:"merged_ids,omitempty"`
	Routes        []string          `json:"routes,omitempty"`
	SecretKeys    []string          `json:"secret_keys,omitempty"`
	UpdatedAt     string            `json:"updated_at,omitempty"`
}

// PluginPanelMeta mirrors the legacy PluginBase.get_panel_meta payload consumed by plugin-center.js.
type PluginPanelMeta struct {
	ButtonText  string `json:"button_text"`
	ButtonIcon  string `json:"button_icon"`
	ButtonColor string `json:"button_color"`
	HideConfig  bool   `json:"hide_config"`
	Style       string `json:"style,omitempty"`
	Script      string `json:"script,omitempty"`
}

// PluginRuntimeMeta mirrors the legacy runtime block rendered on plugin cards.
type PluginRuntimeMeta struct {
	LastRun    string `json:"last_run"`
	NextRun    string `json:"next_run"`
	Logs24h    int    `json:"logs_24h"`
	Errors24h  int    `json:"errors_24h"`
	RouteCount int    `json:"route_count"`
}

// PluginConfigView represents a strictly sanitized plugin configuration returned to HTTP callers.
// Sensitive fields are never returned in plaintext; only masked previews and has_<field> flags are included.
type PluginConfigView struct {
	PluginID  string         `json:"plugin_id"`
	Enabled   bool           `json:"enabled"`
	Retired   bool           `json:"retired"`
	Config    map[string]any `json:"config"`
	UpdatedBy string         `json:"updated_by,omitempty"`
	UpdatedAt string         `json:"updated_at,omitempty"`
}

// PluginLogEntry represents one persisted log line in plugin_logs.
type PluginLogEntry struct {
	ID        int64  `json:"id"`
	PluginID  string `json:"plugin_id"`
	Level     string `json:"level"`
	Message   string `json:"message"`
	CreatedAt string `json:"created_at"`
}

// ---------------- tg_channel_monitor ----------------

// TGChannelConfig configures one monitored Telegram public channel.
type TGChannelConfig struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`
	Proxy   string `json:"-"`
}

// TGChannelState represents persisted scan state for one monitored Telegram channel.
type TGChannelState struct {
	Name          string `json:"name"`
	URL           string `json:"url"`
	Enabled       bool   `json:"enabled"`
	LastMessageID int64  `json:"last_message_id"`
	LastScanAt    string `json:"last_scan_at,omitempty"`
	LastStatus    string `json:"last_status,omitempty"`
	LastError     string `json:"last_error,omitempty"`
	ScannedTotal  int64  `json:"scanned_total"`
	MatchedTotal  int64  `json:"matched_total"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// TGMatchRecord represents one deduplicated match record in tg_channel_monitor_state.
type TGMatchRecord struct {
	DedupeKey string         `json:"dedupe_key"`
	Channel   string         `json:"channel"`
	MessageID int64          `json:"message_id"`
	Title     string         `json:"title"`
	TMDBID    string         `json:"tmdb_id,omitempty"`
	Season    int            `json:"season,omitempty"`
	Episode   int            `json:"episode,omitempty"`
	ShareURL  string         `json:"share_url,omitempty"`
	MatchKind string         `json:"match_kind,omitempty"` // gap, request, missing
	Status    string         `json:"status"`
	DryRun    bool           `json:"dry_run"`
	Detail    map[string]any `json:"detail,omitempty"`
	CreatedAt string         `json:"created_at"`
	UpdatedAt string         `json:"updated_at"`
}

// TGScanRequest triggers a Telegram channel monitor scan.
type TGScanRequest struct {
	Channel   string `json:"channel,omitempty"`
	DryRun    *bool  `json:"dry_run,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	scheduled bool
}

// TGScanResult summarizes a Telegram channel monitor scan run.
type TGScanResult struct {
	Status         string          `json:"status"`
	DryRun         bool            `json:"dry_run"`
	ScannedMsgs    int             `json:"scanned_messages"`
	MatchedCount   int             `json:"matched_count"`
	SkippedDupes   int             `json:"skipped_duplicates"`
	Transferred    int             `json:"transferred"`
	FailedChannels int             `json:"failed_channels"`
	Matches        []TGMatchRecord `json:"matches"`
	Message        string          `json:"message,omitempty"`
	ExecutedAt     string          `json:"executed_at"`
}

// ---------------- quark115 ----------------

// QuarkParseRequest asks to parse a Quark share link.
type QuarkParseRequest struct {
	ShareURL string `json:"share_url"`
	Share    string `json:"share,omitempty"`
	Passcode string `json:"passcode,omitempty"`
}

// QuarkSubmitRequest submits a Quark-to-115 transfer job.
type QuarkSubmitRequest struct {
	ShareURL    string           `json:"share_url"`
	Passcode    string           `json:"passcode,omitempty"`
	TargetCID   string           `json:"target_cid,omitempty"`
	TargetPath  string           `json:"target_path,omitempty"`
	SeriesID    string           `json:"series_id,omitempty"`
	SeriesName  string           `json:"series_name,omitempty"`
	Items       []map[string]any `json:"items,omitempty"`
	RebuildSTRM *bool            `json:"rebuild_strm,omitempty"`
	DryRun      *bool            `json:"dry_run,omitempty"`
}

// QuarkJobItem describes one file inside a quark115 job.
type QuarkJobItem struct {
	Index     int    `json:"index"`
	FileID    string `json:"file_id"`
	FileName  string `json:"file_name"`
	Size      int64  `json:"size"`
	Season    int    `json:"season,omitempty"`
	Episode   int    `json:"episode,omitempty"`
	Status    string `json:"status"`
	FileID115 string `json:"file_id_115,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Quark115Job represents a persisted job in quark115_jobs.
type Quark115Job struct {
	ID             string         `json:"id"`
	ShareURL       string         `json:"share_url"`
	ShareCode      string         `json:"share_code"`
	HasPasscode    bool           `json:"has_passcode"`
	TargetCID      string         `json:"target_cid"`
	TargetPath     string         `json:"target_path,omitempty"`
	SeriesID       string         `json:"series_id,omitempty"`
	SeriesName     string         `json:"series_name,omitempty"`
	Status         string         `json:"status"`
	DryRun         bool           `json:"dry_run"`
	TotalItems     int            `json:"total_items"`
	ProcessedItems int            `json:"processed_items"`
	Items          []QuarkJobItem `json:"items"`
	STRMRebuilt    bool           `json:"strm_rebuilt"`
	LastError      string         `json:"last_error,omitempty"`
	CreatedAt      string         `json:"created_at"`
	UpdatedAt      string         `json:"updated_at"`
	FinishedAt     string         `json:"finished_at,omitempty"`
}

// ---------------- hdhive ----------------

// HDHiveSearchRequest queries HDHive resources.
type HDHiveSearchRequest struct {
	Query     string `json:"query"`
	MediaType string `json:"media_type,omitempty"`
	TMDBID    string `json:"tmdb_id,omitempty"`
	Page      int    `json:"page,omitempty"`
}

// UnmarshalJSON tolerates a numeric tmdb_id (the web UI passes Number(id)) and
// the legacy `keyword` field name, so the search endpoint never 400s on shape.
func (r *HDHiveSearchRequest) UnmarshalJSON(data []byte) error {
	var raw struct {
		Query     string          `json:"query"`
		Keyword   string          `json:"keyword"`
		MediaType string          `json:"media_type"`
		Type      string          `json:"type"`
		TMDBID    json.RawMessage `json:"tmdb_id"`
		Page      int             `json:"page"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	r.Query = strings.TrimSpace(raw.Query)
	if r.Query == "" {
		r.Query = strings.TrimSpace(raw.Keyword)
	}
	r.MediaType = strings.TrimSpace(raw.MediaType)
	if r.MediaType == "" {
		r.MediaType = strings.TrimSpace(raw.Type)
	}
	r.Page = raw.Page
	r.TMDBID = decodeJSONID(raw.TMDBID)
	return nil
}

// decodeJSONID accepts either a JSON string or a JSON number and returns its
// string form (empty when absent).
func decodeJSONID(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return strings.TrimSpace(s)
		}
		return ""
	}
	return strings.Trim(strings.TrimSpace(trimmed), `"`)
}

// HDHiveCheckinRequest triggers a daily HDHive checkin.
type HDHiveCheckinRequest struct {
	AccountID   string `json:"account_id,omitempty"`
	Mode        string `json:"mode,omitempty"`
	DryRun      *bool  `json:"dry_run,omitempty"`
	TriggerType string `json:"trigger_type,omitempty"`
}

// HDHiveUnlockRequest unlocks an HDHive resource.
type HDHiveUnlockRequest struct {
	Slug       string `json:"slug"`
	ResourceID string `json:"resource_id,omitempty"`
	Title      string `json:"title,omitempty"`
	DryRun     *bool  `json:"dry_run,omitempty"`
}

// HDHiveUnlockRecord represents a persisted unlock history item.
type HDHiveUnlockRecord struct {
	ID         int64          `json:"id"`
	Slug       string         `json:"slug"`
	Title      string         `json:"title"`
	ResourceID string         `json:"resource_id,omitempty"`
	ShareURL   string         `json:"share_url,omitempty"`
	PointsCost int            `json:"points_cost"`
	Origin     string         `json:"origin,omitempty"`
	Status     string         `json:"status"`
	DryRun     bool           `json:"dry_run"`
	Detail     map[string]any `json:"detail,omitempty"`
	ResultData map[string]any `json:"result_data,omitempty"`
	CreatedAt  string         `json:"created_at"`
}

// HDHiveCheckinRecord represents a persisted checkin history item.
type HDHiveCheckinRecord struct {
	ID           int64  `json:"id"`
	AccountID    string `json:"account_id"`
	AccountName  string `json:"account_name,omitempty"`
	Nickname     string `json:"nickname,omitempty"`
	Source       string `json:"source,omitempty"`
	CheckinDate  string `json:"checkin_date,omitempty"`
	TriggerType  string `json:"trigger_type,omitempty"`
	Mode         string `json:"mode"`
	PointsEarned int    `json:"points_earned"`
	PointsDelta  int    `json:"points_delta"`
	Status       string `json:"status"`
	DryRun       bool   `json:"dry_run"`
	Message      string `json:"message"`
	CreatedAt    string `json:"created_at"`
}

// HDHiveFBZSlot mirrors an FBZ v0.2.70+ HDHive multi-account slot.
type HDHiveFBZSlot struct {
	ID                 string `json:"id"`
	PluginID           string `json:"pluginId,omitempty"`
	SlotKey            string `json:"slotKey,omitempty"`
	Label              string `json:"label"`
	IsPrimary          bool   `json:"isPrimary"`
	Priority           int    `json:"priority"`
	AutoCheckinMode    string `json:"autoCheckinMode"`
	CheckinHour        int    `json:"checkinHour"`
	CheckinMinute      int    `json:"checkinMinute"`
	NotifyCheckin      bool   `json:"notifyCheckin"`
	Bound              bool   `json:"bound"`
	LastNickname       string `json:"lastNickname,omitempty"`
	LastUsername       string `json:"lastUsername,omitempty"`
	LastPoints         *int   `json:"lastPoints,omitempty"`
	IsVIP              bool   `json:"isVip"`
	CheckedInToday     bool   `json:"checkedInToday"`
	LastCheckinDate    string `json:"lastCheckinDate,omitempty"`
	LastCheckinSummary string `json:"lastCheckinSummary,omitempty"`
	LastCheckinAt      string `json:"lastCheckinAt,omitempty"`
}

// HDHiveFBZCreateSlotRequest creates a new FBZ multi-account slot.
type HDHiveFBZCreateSlotRequest struct {
	Label           string `json:"label"`
	AutoCheckinMode string `json:"autoCheckinMode,omitempty"`
	NotifyCheckin   *bool  `json:"notifyCheckin,omitempty"`
}

// HDHiveFBZUpdateSlotRequest partially patches an FBZ multi-account slot.
type HDHiveFBZUpdateSlotRequest struct {
	Label           *string `json:"label,omitempty"`
	IsPrimary       *bool   `json:"isPrimary,omitempty"`
	Priority        *int    `json:"priority,omitempty"`
	AutoCheckinMode *string `json:"autoCheckinMode,omitempty"`
	CheckinHour     *int    `json:"checkinHour,omitempty"`
	CheckinMinute   *int    `json:"checkinMinute,omitempty"`
	NotifyCheckin   *bool   `json:"notifyCheckin,omitempty"`
}

// HDHiveFBZCheckinAllOutcome summarizes a multi-slot check-in run on FBZ.
type HDHiveFBZCheckinAllOutcome struct {
	CheckedCount int             `json:"checkedCount"`
	Summary      string          `json:"summary"`
	Items        []HDHiveFBZSlot `json:"items"`
}

// HDHiveFBZAuthStartOutcome holds OAuth start state for a slot.
type HDHiveFBZAuthStartOutcome struct {
	SessionID    string         `json:"sessionId"`
	AuthorizeURL string         `json:"authorizeUrl"`
	ExpiresAt    string         `json:"expiresAt,omitempty"`
	Status       string         `json:"status,omitempty"`
	Data         map[string]any `json:"data,omitempty"`
}

// HDHiveFBZAuthPollOutcome holds OAuth poll state for a slot.
type HDHiveFBZAuthPollOutcome struct {
	Status    string         `json:"status"`
	Completed bool           `json:"completed"`
	Bound     bool           `json:"bound"`
	Connected bool           `json:"connected"`
	Message   string         `json:"message,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// HDHiveFBZStorageRoutingChannel describes one channel routing target.
type HDHiveFBZStorageRoutingChannel struct {
	AccountRefKind  string `json:"accountRefKind,omitempty"`
	AccountID       string `json:"accountId,omitempty"`
	AccountProvider string `json:"accountProvider,omitempty"`
	AccountName     string `json:"accountName,omitempty"`
	MovieDirID      string `json:"movieDirId,omitempty"`
	MovieDirName    string `json:"movieDirName,omitempty"`
	TVDirID         string `json:"tvDirId,omitempty"`
	TVDirName       string `json:"tvDirName,omitempty"`
	CreateSubfolder bool   `json:"createSubfolder"`
}

// HDHiveFBZStorageRoutingConfig holds FBZ storage routing settings.
type HDHiveFBZStorageRoutingConfig struct {
	DefaultDeliveryAction     string                                    `json:"defaultDeliveryAction"`
	DefaultMovieLibraryID     string                                    `json:"defaultMovieLibraryId,omitempty"`
	DefaultTVLibraryID        string                                    `json:"defaultTvLibraryId,omitempty"`
	AutoWakeOrganizer         bool                                      `json:"autoWakeOrganizer"`
	PreferSeriesDirForMissing bool                                      `json:"preferSeriesDirForMissing"`
	Channels                  map[string]HDHiveFBZStorageRoutingChannel `json:"channels,omitempty"`
}

// HDHiveFBZStorageRouting bundles config and monitorHints returned by FBZ.
type HDHiveFBZStorageRouting struct {
	Config       HDHiveFBZStorageRoutingConfig `json:"config"`
	MonitorHints []any                         `json:"monitorHints"`
}

// HDHiveFBZStorageAccount describes a sanitized FBZ storage account for UI selection.
type HDHiveFBZStorageAccount struct {
	RefKind                string `json:"refKind"`
	ID                     string `json:"id"`
	PanType                string `json:"panType"`
	Provider               string `json:"provider"`
	Name                   string `json:"name"`
	Status                 string `json:"status"`
	Ownership              string `json:"ownership,omitempty"`
	SupportsTransfer       bool   `json:"supportsTransfer"`
	SupportsUnpackTransfer bool   `json:"supportsUnpackTransfer"`
	SupportsDirectShare    bool   `json:"supportsDirectShare"`
	SupportsEd2kOffline    bool   `json:"supportsEd2kOffline"`
}

// HDHiveFBZCloudDir describes one cloud directory entry returned by FBZ.
type HDHiveFBZCloudDir struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path,omitempty"`
	ParentID string `json:"parentId,omitempty"`
	IsDir    *bool  `json:"isDir,omitempty"`
}

// HDHivePreviewFilesRequest requests a 0-point file list preview for an HDHive resource.
type HDHivePreviewFilesRequest struct {
	Slug            string   `json:"slug"`
	Refresh         bool     `json:"refresh,omitempty"`
	MissingEpisodes []string `json:"missing_episodes,omitempty"`
}

// HDHivePreviewFile describes one file inside a 0-point file preview response.
type HDHivePreviewFile struct {
	FileID   string   `json:"fileId"`
	Name     string   `json:"name"`
	Path     string   `json:"path,omitempty"`
	Size     int64    `json:"size"`
	SizeText string   `json:"sizeText,omitempty"`
	SHA1     string   `json:"sha1,omitempty"`
	Episodes []string `json:"episodes,omitempty"`
}

// HDHivePreviewFilesOutcome holds the 0-point file list preview returned by FBZ.
type HDHivePreviewFilesOutcome struct {
	Files               []HDHivePreviewFile `json:"files"`
	MatchedMissingCount int                 `json:"matchedMissingCount"`
	TotalFiles          int                 `json:"totalFiles"`
	PanType             string              `json:"panType,omitempty"`
	Message             string              `json:"message,omitempty"`
}

// ---------------- emby_restart ----------------

// EmbyRestartTriggerRequest triggers a manual or scheduled Emby restart.
type EmbyRestartTriggerRequest struct {
	ServerID string `json:"server_id,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Index    *int   `json:"index,omitempty"`
	DryRun   *bool  `json:"dry_run,omitempty"`
}

// EmbyRestartRecord represents one row in emby_restart_history.
type EmbyRestartRecord struct {
	ID        int64  `json:"id"`
	Time      string `json:"time"`
	ServerID  string `json:"server_id"`
	Mode      string `json:"mode"`
	Success   bool   `json:"success"`
	DryRun    bool   `json:"dry_run"`
	Detail    string `json:"detail"`
	CreatedAt string `json:"created_at"`
}

// ---------------- notify_template ----------------

// NotifyTemplatePreviewRequest renders a notification template safely with sample variables.
type NotifyTemplatePreviewRequest struct {
	TemplateKey  string            `json:"template_key"`
	Template     string            `json:"template,omitempty"`
	TemplateText string            `json:"template_text,omitempty"`
	Variables    map[string]string `json:"variables,omitempty"`
}

// NotifyTemplatePreviewResult contains the rendered preview output.
type NotifyTemplatePreviewResult struct {
	Status      string   `json:"status"`
	Success     bool     `json:"success"`
	TemplateKey string   `json:"template_key"`
	Rendered    string   `json:"rendered"`
	Preview     string   `json:"preview"`
	Variables   []string `json:"variables_used,omitempty"`
}

// ---------------- smart_collections ----------------

// SmartCollectionRule represents a persisted rule in smart_collection_rules.
type SmartCollectionRule struct {
	ID           int64          `json:"id"`
	Name         string         `json:"name"`
	SourceType   string         `json:"source_type"`
	SourceConfig map[string]any `json:"source_config"`
	MinRating    float64        `json:"min_rating"`
	UpdateMode   string         `json:"update_mode"`
	Enabled      bool           `json:"enabled"`
	LastSyncAt   string         `json:"last_sync_at,omitempty"`
	LastCount    int            `json:"last_count"`
	CreatedAt    string         `json:"created_at"`
	UpdatedAt    string         `json:"updated_at"`
}

// SmartCollectionSyncRequest triggers collection synchronization.
type SmartCollectionSyncRequest struct {
	RuleID int64 `json:"rule_id,omitempty"`
	DryRun *bool `json:"dry_run,omitempty"`
}

// SmartCollectionSyncResult reports sync results.
type SmartCollectionSyncResult struct {
	Status     string           `json:"status"`
	DryRun     bool             `json:"dry_run"`
	Synced     int              `json:"synced"`
	TotalItems int              `json:"total_items"`
	Details    []map[string]any `json:"details"`
	ExecutedAt string           `json:"executed_at"`
}

// ---------------- user_backup ----------------

// BackupFileInfo describes one backup artifact inside backupDir.
type BackupFileInfo struct {
	Filename  string `json:"filename"`
	Size      int64  `json:"size"`
	SizeBytes int64  `json:"size_bytes"`
	CreatedAt string `json:"created_at"`
}

// BackupExportRequest configures an export of Emby users to backupDir.
type BackupExportRequest struct {
	Filename string `json:"filename,omitempty"`
	Format   string `json:"format,omitempty"` // json (default) or csv
}

// BackupRestoreRequest configures restoring users from a backup file inside backupDir.
type BackupRestoreRequest struct {
	Filename string `json:"filename"`
	Mode     string `json:"mode,omitempty"` // incremental (default) or overwrite
	Confirm  bool   `json:"confirm"`
	DryRun   *bool  `json:"dry_run,omitempty"`
}

// BackupRestoreResult reports restore or dry-run preview results.
type BackupRestoreResult struct {
	Status     string `json:"status"`
	Filename   string `json:"filename"`
	Mode       string `json:"mode"`
	DryRun     bool   `json:"dry_run"`
	Confirmed  bool   `json:"confirmed"`
	UserCount  int    `json:"user_count"`
	Restored   int    `json:"restored"`
	ExecutedAt string `json:"executed_at"`
}

// ---------------- view_report ----------------

// ViewReportSendRequest triggers generating and optionally sending a viewing report.
type ViewReportSendRequest struct {
	ReportType string `json:"report_type,omitempty"` // daily, weekly, monthly, yearly
	Target     string `json:"target,omitempty"`
	DryRun     *bool  `json:"dry_run,omitempty"`
}

// ViewReportPayload holds a generated viewing report preview.
type ViewReportPayload struct {
	ReportType   string           `json:"report_type"`
	PeriodLabel  string           `json:"period_label"`
	TotalPlays   int              `json:"total_plays"`
	TotalMinutes int              `json:"total_minutes"`
	ActiveUsers  int              `json:"active_users"`
	TopItems     []map[string]any `json:"top_items"`
	SummaryText  string           `json:"summary_text"`
	GeneratedAt  string           `json:"generated_at"`
}

// ---------------- cloud115 ----------------

// Cloud115TransferRequest transfers a 115 share link to a destination CID.
type Cloud115TransferRequest struct {
	ResolveTarget         func(context.Context) (string, error) `json:"-"`
	RequireTargetEpisodes bool                                  `json:"-"`
	ShareURL       string   `json:"share_url"`
	Passcode       string   `json:"passcode,omitempty"`
	TargetCID      string   `json:"target_cid"`
	FileIDs        []string `json:"file_ids,omitempty"`        // optional explicit 115 share file_ids for selective /share/receive
	TargetSeason   int      `json:"target_season,omitempty"`   // optional TV gap-autofill target season (>= 1)
	TargetEpisodes []int    `json:"target_episodes,omitempty"` // optional TV gap-autofill missing episodes; filters share to matching file_ids
	MediaType      string   `json:"media_type,omitempty"`      // optional "movie"/"tv" -> auto-route to 电影/剧集 subfolder when target_cid is default
	TMDBID         int64    `json:"tmdb_id,omitempty"`         // optional TMDB ID -> auto-create "{Title} ({Year}) {tmdbid=X}" anchor subfolder
	Title          string   `json:"title,omitempty"`
	Year           string   `json:"year,omitempty"`
	RebuildSTRM    *bool    `json:"rebuild_strm,omitempty"`
	DryRun         *bool    `json:"dry_run,omitempty"`
}
