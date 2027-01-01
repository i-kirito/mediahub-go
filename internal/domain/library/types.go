package library

import (
	"errors"
	"path"
	"strings"
	"time"
)

const (
	// sqliteTimeLayout is fixed-width 9-digit nanosecond UTC format for lexical ordering in SQLite.
	sqliteTimeLayout = "2006-01-02T15:04:05.000000000Z"

	defaultPageLimit = 50
	maxPageLimit     = 500
	maxBodyBytes     = 1 << 20 // 1 MiB
)

// Storage types for media files.
const (
	StorageCloud115Direct = "cloud115_direct"
	StorageCloud115STRM   = "cloud115_strm"
	StorageLocal          = "local"
	StorageUnknown        = "unknown"
)

// Dedupe group & item classifications.
const (
	DedupeClassSameDirDualVersion = "same_dir_dual_version"
	DedupeClassCrossDirDuplicate  = "cross_dir_duplicate"
	DedupeClassLocalWith115Exists = "local_with_115_exists"
	DedupeClassLocalOnlyNo115     = "local_only_no_115"
	DedupeClassMultiVersion       = "multi_version"
)

// Dedupe action hints & execution action types.
const (
	DedupeHintKeep                 = "keep"
	DedupeHintMergeSameDir         = "merge_same_dir"
	DedupeHintMove115ThenMerge     = "move_115_source_then_merge"
	DedupeHintCleanableLocal       = "cleanable_local"
	DedupeHintNeedBatchUpload115   = "need_batch_upload_115"
	DedupeHintDelete115RebuildSTRM = "delete_115_and_rebuild_strm"

	DedupeActionDeleteLocalOnly      = "delete_local_only"
	DedupeActionDelete115RebuildSTRM = "delete_115_and_rebuild_strm"
	DedupeActionMove115RebuildSTRM   = "move_115_and_rebuild_strm"
	DedupeActionMergeSameDir         = "merge_same_dir"
	DedupeActionCleanLocalWith115    = "clean_local_with_115"
	DedupeActionBatchUpload115       = "batch_upload_115"
)

// RefinerPlanStatus enumerates states in the Refiner upgrade plan state machine.
type RefinerPlanStatus string

const (
	PlanStatusPending        RefinerPlanStatus = "pending"
	PlanStatusApproved       RefinerPlanStatus = "approved"
	PlanStatusExecuting      RefinerPlanStatus = "executing"
	PlanStatusWaitingSource  RefinerPlanStatus = "waiting_source"
	PlanStatusReplacing      RefinerPlanStatus = "replacing"
	PlanStatusRebuildingSTRM RefinerPlanStatus = "rebuilding_strm"
	PlanStatusCompleted      RefinerPlanStatus = "completed"
	PlanStatusFailed         RefinerPlanStatus = "failed"
	PlanStatusCancelled      RefinerPlanStatus = "cancelled"
)

// Domain sentinel errors.
var (
	ErrConfirmationRequired       = errors.New("library: destructive operation requires dry_run=false and confirm=true")
	ErrSTRMDirectDeleteForbidden  = errors.New("library: direct local deletion of 115 .strm entry is forbidden; operate 115 source drive first and rebuild .strm")
	ErrCrossDirMergeForbidden     = errors.New("library: cross-directory movie merge is forbidden; move via 115 source directory first")
	ErrUniqueLocalDeleteForbidden = errors.New("library: direct deletion of unique local source without 115 backup is forbidden; batch upload to 115 first")
	ErrInvalidDedupeAction        = errors.New("library: invalid or tampered dedupe action")
	ErrMissingCloud115FileID      = errors.New("library: missing cloud115_file_id for 115 source operation")
	ErrSameSourceAndCandidate     = errors.New("library: replacement candidate cannot be the same as source")
	ErrLocalUploadNotSupported    = errors.New("library: direct local upload to 115 is not supported; please use manual or batch upload tool first")
	ErrInvalidPlanTransition      = errors.New("library: invalid refiner plan status transition")
	ErrNotFound                   = errors.New("library: resource not found")
	ErrInvalidArgument            = errors.New("library: invalid argument")
	ErrDependencyNotConfigured    = errors.New("library: required external dependency is not configured")
	ErrScanInProgress             = errors.New("library: scan already in progress")
)

func formatSQLiteTime(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.UTC().Format(sqliteTimeLayout)
}

func boolPtrVal(v *bool, fallback bool) bool {
	if v == nil {
		return fallback
	}
	return *v
}

func isSTRMPath(p string) bool {
	return strings.EqualFold(path.Ext(normalizeSlashPath(strings.TrimSpace(p))), ".strm")
}

func isLocalVideoPath(p string) bool {
	ext := strings.ToLower(path.Ext(normalizeSlashPath(strings.TrimSpace(p))))
	switch ext {
	case ".mkv", ".mp4", ".ts", ".m2ts", ".avi", ".mov", ".wmv", ".flv", ".iso", ".webm":
		return true
	default:
		return false
	}
}

func normalizeSlashPath(p string) string {
	return strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
}

func normalizeDirPath(p string) string {
	norm := normalizeSlashPath(p)
	if norm == "" {
		return ""
	}
	dir := path.Dir(norm)
	if dir == "." {
		return ""
	}
	return strings.TrimRight(dir, "/")
}

func clampLimit(limit, def, max int) int {
	if limit <= 0 {
		return def
	}
	if limit > max {
		return max
	}
	return limit
}

// ---------------- Gaps DTOs ----------------

// GapRecord represents a single missing episode detected for a series.
type GapRecord struct {
	SeriesPosterTag string `json:"series_poster_tag,omitempty"`
	ID              int64  `json:"id"`
	SeriesID        string `json:"series_id"`
	SeriesName      string `json:"series_name"`
	SeriesStatus    string `json:"series_status,omitempty"`
	SeriesState     string `json:"series_state,omitempty"`
	TMDBID          string `json:"tmdb_id,omitempty"`
	LibraryID       string `json:"library_id,omitempty"`
	LibraryName     string `json:"library_name,omitempty"`
	SeasonNumber    int    `json:"season_number"`
	EpisodeNumber   int    `json:"episode_number"`
	EpisodeName     string `json:"episode_name,omitempty"`
	AirDate         string `json:"air_date,omitempty"`
	Status          int    `json:"status"` // 0=missing, 1=marked/transferring, 2=ignored
	CreatedAt       string `json:"created_at"`
	UpdatedAt       string `json:"updated_at"`
}

// GapScanMeta tracks the latest or active gap scan execution metadata.
type GapScanMeta struct {
	ScanID        string `json:"scan_id"`
	Status        string `json:"status"` // idle, running, completed, failed
	TotalSeries   int    `json:"total_series"`
	ScannedSeries int    `json:"scanned_series"`
	GapSeries     int    `json:"gap_series"`
	TotalMissing  int    `json:"total_missing"`
	LastError     string `json:"last_error,omitempty"`
	StartedAt     string `json:"started_at,omitempty"`
	FinishedAt    string `json:"finished_at,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// GapSeriesSummary aggregates missing episodes per TV series.
type GapSeriesSummary struct {
	SeriesID     string `json:"series_id"`
	SeriesName   string `json:"series_name"`
	SeriesStatus string `json:"series_status,omitempty"`
	SeriesState  string `json:"series_state,omitempty"`
	TMDBID       string `json:"tmdb_id,omitempty"`
	LibraryName  string `json:"library_name,omitempty"`
	MissingCount int    `json:"missing_count"`
	Seasons      []int  `json:"seasons"`
}

// GapSummary aggregates high-level gap statistics for GET /api/gaps/summary.
type GapSummary struct {
	Status       string             `json:"status"`
	TotalMissing int                `json:"total_missing"`
	OpenMissing  int                `json:"open_missing"`
	MarkedCount  int                `json:"marked_count"`
	IgnoredCount int                `json:"ignored_count"`
	GapSeries    int                `json:"gap_series"`
	TopSeries    []GapSeriesSummary `json:"top_series"`
	ScanMeta     GapScanMeta        `json:"scan_meta"`
}

// GapListFilter filters GET /api/gaps/list.
type GapListFilter struct {
	SeriesID    string
	LibraryID   string
	LibraryName string
	SeriesState string
	Search      string
	Season      *int
	Status      *int
	Limit       int
	Offset      int
}

// GapListResponse wraps paginated gap records.
type GapListResponse struct {
	Status string      `json:"status"`
	Items  []GapRecord `json:"items"`
	Total  int         `json:"total"`
	Limit  int         `json:"limit"`
	Offset int         `json:"offset"`
}

// GapScanRequest configures POST /api/gaps/scan.
type GapScanRequest struct {
	SeriesID        string   `json:"series_id,omitempty"`
	LibraryIDs      []string `json:"library_ids,omitempty"`
	IncludeSpecials bool     `json:"include_specials,omitempty"`
	IncludeUnaired  bool     `json:"include_unaired,omitempty"`
	RefreshOnly     bool     `json:"refresh_only,omitempty"`
}

// GapScanResult summarizes the completed gap scan.
type GapScanResult struct {
	Status        string      `json:"status"`
	ScanID        string      `json:"scan_id"`
	TotalSeries   int         `json:"total_series"`
	ScannedSeries int         `json:"scanned_series"`
	GapSeries     int         `json:"gap_series"`
	TotalMissing  int         `json:"total_missing"`
	Warnings      []string    `json:"warnings,omitempty"`
	Meta          GapScanMeta `json:"meta"`
}

// GapTransferMark tracks a marked transfer/import resource for missing episodes.
type GapTransferMark struct {
	ID             string `json:"id"`
	ResourceKey    string `json:"resource_key"`
	ResourceTitle  string `json:"resource_title"`
	SeriesID       string `json:"series_id,omitempty"`
	SeriesName     string `json:"series_name"`
	SeasonNumber   int    `json:"season_number"`
	EpisodeNumbers []int  `json:"episode_numbers"`
	Status         string `json:"status"`
	ResponseJSON   string `json:"response_json,omitempty"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
}

// CreateTransferMarkRequest creates or updates a transfer mark.
type CreateTransferMarkRequest struct {
	ResourceKey    string `json:"resource_key"`
	ResourceTitle  string `json:"resource_title"`
	SeriesID       string `json:"series_id"`
	SeriesName     string `json:"series_name"`
	SeasonNumber   int    `json:"season_number"`
	EpisodeNumbers []int  `json:"episode_numbers"`
	Status         string `json:"status"`
	ResponseJSON   string `json:"response_json,omitempty"`
}

// QuickImportPreviewRequest configures POST /api/gaps/quick-import/preview.
type QuickImportPreviewRequest struct {
	SeriesID     string         `json:"series_id,omitempty"`
	SeriesName   string         `json:"series_name,omitempty"`
	TMDBID       int            `json:"tmdb_id"`
	SeasonNumber int            `json:"season_number"`
	FolderCID    string         `json:"folder_cid,omitempty"`
	TargetCID    string         `json:"target_cid,omitempty"`
	Files        []Cloud115File `json:"files,omitempty"`
}

// QuickImportMatchedFile represents a single 115 file matched to a missing episode.
type QuickImportMatchedFile struct {
	FileID        string `json:"file_id"`
	FileName      string `json:"file_name"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	EpisodeName   string `json:"episode_name,omitempty"`
	IsMissing     bool   `json:"is_missing"`
	Action        string `json:"action"` // import_missing, skip_existing
}

// QuickImportPreviewResult reports the non-destructive preview of a quick import.
type QuickImportPreviewResult struct {
	Status              string                   `json:"status"`
	DryRun              bool                     `json:"dry_run"`
	SeriesID            string                   `json:"series_id,omitempty"`
	SeriesName          string                   `json:"series_name"`
	TMDBID              int                      `json:"tmdb_id"`
	SeasonNumber        int                      `json:"season_number"`
	FolderCID           string                   `json:"folder_cid,omitempty"`
	TargetCID           string                   `json:"target_cid,omitempty"`
	Matched             []QuickImportMatchedFile `json:"matched"`
	UnmatchedFiles      []string                 `json:"unmatched_files"`
	MissingEpisodes     []int                    `json:"missing_episodes"`
	RequiresSTRMRebuild bool                     `json:"requires_strm_rebuild"`
}

// ---------------- Dedupe DTOs ----------------

// DedupeItem represents one media item inside a duplicate group.
type DedupeItem struct {
	ID               int64   `json:"id"`
	ScanID           string  `json:"scan_id,omitempty"`
	GroupKey         string  `json:"group_key"`
	TMDBID           string  `json:"tmdb_id,omitempty"`
	MediaType        string  `json:"media_type"`
	Title            string  `json:"title"`
	SeasonNum        int     `json:"season_num,omitempty"`
	EpisodeNum       int     `json:"episode_num,omitempty"`
	ItemID           string  `json:"item_id"`
	FileName         string  `json:"file_name"`
	FilePath         string  `json:"file_path"`
	DirPath          string  `json:"dir_path"`
	IsSTRM           bool    `json:"is_strm"`
	StorageType      string  `json:"storage_type"` // cloud115_strm, local
	Cloud115FileID   string  `json:"cloud115_file_id,omitempty"`
	Cloud115CID      string  `json:"cloud115_cid,omitempty"`
	Resolution       string  `json:"resolution"`
	Bitrate          int64   `json:"bitrate"`
	SizeBytes        float64 `json:"size_bytes"`
	VideoCodec       string  `json:"video_codec"`
	AudioCodec       string  `json:"audio_codec"`
	HasHDR           bool    `json:"has_hdr"`
	HasDoVi          bool    `json:"has_dovi"`
	HasChiSub        bool    `json:"has_chi_sub"`
	HasASSSub        bool    `json:"has_ass_sub"`
	Score            int     `json:"score"`
	Classification   string  `json:"classification"`
	ActionHint       string  `json:"action_hint"`
	IsRecommendedDel bool    `json:"is_recommended_del"`
	IsExempt         bool    `json:"is_exempt"`
	LibraryName      string  `json:"library_name"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
}

// DedupeGroup aggregates duplicate items sharing a media identity.
type DedupeGroup struct {
	GroupKey       string       `json:"group_key"`
	TMDBID         string       `json:"tmdb_id,omitempty"`
	MediaType      string       `json:"media_type"`
	Title          string       `json:"title"`
	Classification string       `json:"classification"`
	IsExempt       bool         `json:"is_exempt"`
	Items          []DedupeItem `json:"items"`
}

// DedupeFilter filters GET /api/dedupe/results.
type DedupeFilter struct {
	MediaType      string
	Classification string
	LibraryName    string
	Search         string
	IncludeExempt  bool
	Limit          int
	Offset         int
}

// DedupeResultsResponse wraps grouped and flat dedupe scan results.
type DedupeResultsResponse struct {
	Status string        `json:"status"`
	Groups []DedupeGroup `json:"groups"`
	Items  []DedupeItem  `json:"items"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}

// DedupeScanRequest configures POST /api/dedupe/scan.
type DedupeScanRequest struct {
	LibraryIDs        []string       `json:"library_ids,omitempty"`
	ExcludedLibraries []string       `json:"excluded_libraries,omitempty"`
	MediaType         string         `json:"media_type,omitempty"` // Movie, Episode, or empty for both
	Check115Cloud     bool           `json:"check_115_cloud,omitempty"`
	Async             bool           `json:"async,omitempty"`
	Strategy          string         `json:"strategy,omitempty"`
	CustomWeights     map[string]int `json:"custom_weights,omitempty"`
}

// DedupeScanResult summarizes a completed or asynchronously started duplicate scan.
type DedupeScanResult struct {
	Success             bool          `json:"success"`
	Status              string        `json:"status"`
	IsScanning          bool          `json:"is_scanning,omitempty"`
	Msg                 string        `json:"msg,omitempty"`
	ScanID              string        `json:"scan_id"`
	TotalItemsScanned   int           `json:"total_items_scanned"`
	DuplicateGroups     int           `json:"duplicate_groups"`
	DuplicateItems      int           `json:"duplicate_items"`
	SameDirDualCount    int           `json:"same_dir_dual_count"`
	CrossDirDupCount    int           `json:"cross_dir_dup_count"`
	CleanableLocalCount int           `json:"cleanable_local_count"`
	NeedUpload115Count  int           `json:"need_upload_115_count"`
	Groups              []DedupeGroup `json:"groups"`
}

// DedupeScanStatus reports live or most-recent dedupe scan state for GET /api/dedupe/status.
type DedupeScanStatus struct {
	IsScanning   bool   `json:"is_scanning"`
	Progress     int    `json:"progress"`
	Message      string `json:"message"`
	ScannedItems int    `json:"scanned_items"`
	GroupsFound  int    `json:"groups_found"`
	LastError    string `json:"last_error"`
	StartedAt    string `json:"started_at"`
	UpdatedAt    string `json:"updated_at"`
	DryRun       bool   `json:"dry_run"`
}

// DedupeWhitelistEntry represents an exempted duplicate group stored in dedupe_whitelist.
type DedupeWhitelistEntry struct {
	GroupKey  string `json:"group_key"`
	Title     string `json:"title"`
	CreatedAt string `json:"created_at"`
}

// DedupePlanAction describes a single planned remediation action obeying 115 iron rules.
type DedupePlanAction struct {
	ActionID       string `json:"action_id"`
	GroupKey       string `json:"group_key"`
	Title          string `json:"title"`
	ItemID         string `json:"item_id"`
	FilePath       string `json:"file_path"`
	DirPath        string `json:"dir_path"`
	IsSTRM         bool   `json:"is_strm"`
	StorageType    string `json:"storage_type"`
	Cloud115FileID string `json:"cloud115_file_id,omitempty"`
	TargetCID      string `json:"target_cid,omitempty"`
	Classification string `json:"classification"`
	ActionType     string `json:"action_type"`
	Reason         string `json:"reason"`
	Requires115    bool   `json:"requires_115"`
	RequiresSTRM   bool   `json:"requires_strm_rebuild"`
	Blocked        bool   `json:"blocked,omitempty"`
	BlockReason    string `json:"block_reason,omitempty"`
}

// DedupePlanRequest configures POST /api/dedupe/plan.
type DedupePlanRequest struct {
	GroupKeys    []string `json:"group_keys,omitempty"`
	ItemIDs      []string `json:"item_ids,omitempty"`
	Target115CID string   `json:"target_115_cid,omitempty"`
	DryRun       *bool    `json:"dry_run,omitempty"`
}

// DedupePlan represents a persisted dedupe execution plan.
type DedupePlan struct {
	ID            string             `json:"id"`
	ScanID        string             `json:"scan_id,omitempty"`
	Status        string             `json:"status"` // planned, dry_run_ok, completed, failed
	DryRun        bool               `json:"dry_run"`
	Summary       map[string]int     `json:"summary"`
	Actions       []DedupePlanAction `json:"actions"`
	ExecutionJSON string             `json:"execution_json,omitempty"`
	LastError     string             `json:"last_error,omitempty"`
	CreatedAt     string             `json:"created_at"`
	UpdatedAt     string             `json:"updated_at"`
	ExecutedAt    string             `json:"executed_at,omitempty"`
}

// DedupeExecuteRequest configures POST /api/dedupe/execute.
type DedupeExecuteRequest struct {
	PlanID  string             `json:"plan_id,omitempty"`
	Actions []DedupePlanAction `json:"actions,omitempty"`
	DryRun  *bool              `json:"dry_run,omitempty"`
	Confirm bool               `json:"confirm,omitempty"`
}

// DedupeActionOutcome records the result of evaluating or executing one DedupePlanAction.
type DedupeActionOutcome struct {
	ActionID    string   `json:"action_id"`
	ItemID      string   `json:"item_id"`
	ActionType  string   `json:"action_type"`
	Status      string   `json:"status"` // previewed, executed, skipped, failed
	Steps       []string `json:"steps"`
	STRMRebuilt bool     `json:"strm_rebuilt"`
	Error       string   `json:"error,omitempty"`
}

// DedupeExecutionResult reports the outcome of POST /api/dedupe/execute.
type DedupeExecutionResult struct {
	Status     string                `json:"status"`
	PlanID     string                `json:"plan_id,omitempty"`
	DryRun     bool                  `json:"dry_run"`
	Confirmed  bool                  `json:"confirmed"`
	Executed   int                   `json:"executed"`
	Previewed  int                   `json:"previewed"`
	Skipped    int                   `json:"skipped"`
	Outcomes   []DedupeActionOutcome `json:"outcomes"`
	ExecutedAt string                `json:"executed_at"`
}

// ---------------- Refiner DTOs ----------------

// Auto-rescan defaults and bounds for RefinerConfig.
const (
	DefaultAutoRescanDebounceSec    = 90
	MinAutoRescanDebounceSec        = 15
	MaxAutoRescanDebounceSec        = 600
	DefaultAutoRescanMinIntervalSec = 300
	MinAutoRescanMinIntervalSec     = 60
	MaxAutoRescanMinIntervalSec     = 3600
)

// RefinerConfig configures media quality refinement & upgrade policies.
type RefinerConfig struct {
	TargetQuality            string   `json:"target_quality"` // e.g. "2160p", "1080p"
	PreferredVideoCodecs     []string `json:"preferred_video_codecs"`
	PreferHDR                bool     `json:"prefer_hdr"`
	PreferDoVi               bool     `json:"prefer_dovi"`
	MinScoreThreshold        int      `json:"min_score_threshold"`
	DefaultDryRun            bool     `json:"default_dry_run"`
	FBZNativeTakeover        bool     `json:"fbz_native_takeover"`
	BatchSize115             int      `json:"batch_size_115"`
	Target115CID             string   `json:"target_115_cid,omitempty"`
	ExcludedLibraries        []string `json:"excluded_libraries,omitempty"`
	AutoRescanOnIngest       *bool    `json:"auto_rescan_on_ingest,omitempty"`
	AutoRescanDebounceSec    int      `json:"auto_rescan_debounce_sec,omitempty"`
	AutoRescanMinIntervalSec int      `json:"auto_rescan_min_interval_sec,omitempty"`
	UpdatedAt                string   `json:"updated_at,omitempty"`
}

// AutoRescanEnabled reports whether automatic refiner rescanning on ingest/wash
// is enabled (defaults to true when missing from persisted legacy configs).
func (c RefinerConfig) AutoRescanEnabled() bool {
	return boolPtrVal(c.AutoRescanOnIngest, true)
}

func clampRange(v, minV, maxV int) int {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

func normalizeAutoRescanConfig(cfg *RefinerConfig, existing *RefinerConfig) {
	if cfg == nil {
		return
	}
	if cfg.AutoRescanOnIngest == nil {
		enabled := true
		if existing != nil && existing.AutoRescanOnIngest != nil {
			enabled = *existing.AutoRescanOnIngest
		}
		cfg.AutoRescanOnIngest = &enabled
	} else {
		enabled := *cfg.AutoRescanOnIngest
		cfg.AutoRescanOnIngest = &enabled
	}

	if cfg.AutoRescanDebounceSec <= 0 {
		if existing != nil && existing.AutoRescanDebounceSec > 0 {
			cfg.AutoRescanDebounceSec = existing.AutoRescanDebounceSec
		} else {
			cfg.AutoRescanDebounceSec = DefaultAutoRescanDebounceSec
		}
	}
	cfg.AutoRescanDebounceSec = clampRange(cfg.AutoRescanDebounceSec, MinAutoRescanDebounceSec, MaxAutoRescanDebounceSec)

	if cfg.AutoRescanMinIntervalSec <= 0 {
		if existing != nil && existing.AutoRescanMinIntervalSec > 0 {
			cfg.AutoRescanMinIntervalSec = existing.AutoRescanMinIntervalSec
		} else {
			cfg.AutoRescanMinIntervalSec = DefaultAutoRescanMinIntervalSec
		}
	}
	cfg.AutoRescanMinIntervalSec = clampRange(cfg.AutoRescanMinIntervalSec, MinAutoRescanMinIntervalSec, MaxAutoRescanMinIntervalSec)
}

// RefinerItem represents a library item (Movie or whole-Season TV) tracked for quality upgrading.
type RefinerItem struct {
	ItemID           string `json:"item_id"`
	Title            string `json:"title"`
	MediaType        string `json:"media_type"`
	LibraryID        string `json:"library_id,omitempty"`
	LibraryName      string `json:"library_name,omitempty"`
	SeriesID         string `json:"series_id,omitempty"`
	SeasonNumber     int    `json:"season_number,omitempty"`
	EpisodeCount     int    `json:"episode_count,omitempty"`
	TMDBID           string `json:"tmdb_id,omitempty"`
	FilePath         string `json:"file_path"`
	DirPath          string `json:"dir_path"`
	IsSTRM           bool   `json:"is_strm"`
	StorageType      string `json:"storage_type"`
	Cloud115FileID   string `json:"cloud115_file_id,omitempty"`
	Cloud115CID      string `json:"cloud115_cid,omitempty"`
	Resolution       string `json:"resolution"`
	VideoCodec       string `json:"video_codec"`
	AudioCodec       string `json:"audio_codec"`
	Bitrate          int64  `json:"bitrate"`
	SizeBytes        int64  `json:"size_bytes"`
	HasHDR           bool   `json:"has_hdr"`
	HasDoVi          bool   `json:"has_dovi"`
	CurrentQuality   string `json:"current_quality"`
	TargetQuality    string `json:"target_quality"`
	Score            int    `json:"score"`
	UpgradeCandidate bool   `json:"upgrade_candidate"`
	Status           string `json:"status"`
	UpdatedAt        string `json:"updated_at"`
}

// RefinerItemFilter filters GET /api/refiner/items.
type RefinerItemFilter struct {
	MediaType   string
	LibraryName string
	StorageType string
	Search      string
	UpgradeOnly bool
	Refresh     bool
	Limit       int
	Offset      int
}

// RefinerItemsResponse wraps paginated refiner items.
type RefinerItemsResponse struct {
	Status string        `json:"status"`
	Items  []RefinerItem `json:"items"`
	Total  int           `json:"total"`
	Limit  int           `json:"limit"`
	Offset int           `json:"offset"`
}

// RefinerCandidate describes the replacement source for an upgrade plan.
type RefinerCandidate struct {
	Title          string `json:"title"`
	Source         string `json:"source"` // cloud115, local, hdhive, moviepilot
	Quality        string `json:"quality"`
	VideoCodec     string `json:"video_codec,omitempty"`
	FilePath       string `json:"file_path,omitempty"`
	Cloud115FileID string `json:"cloud115_file_id,omitempty"`
	TargetCID      string `json:"target_cid,omitempty"`
	SizeBytes      int64  `json:"size_bytes,omitempty"`
	Score          int    `json:"score,omitempty"`
}

// RefinerPlan represents an upgrade execution plan with explicit state transitions.
type RefinerPlan struct {
	ID             string            `json:"id"`
	ItemID         string            `json:"item_id"`
	Title          string            `json:"title"`
	CurrentQuality string            `json:"current_quality"`
	TargetQuality  string            `json:"target_quality"`
	SourcePath     string            `json:"source_path"`
	TargetPath     string            `json:"target_path,omitempty"`
	IsSTRM         bool              `json:"is_strm"`
	StorageType    string            `json:"storage_type"`
	Cloud115FileID string            `json:"cloud115_file_id,omitempty"`
	Cloud115CID    string            `json:"cloud115_cid,omitempty"`
	Status         RefinerPlanStatus `json:"status"`
	Candidate      *RefinerCandidate `json:"candidate,omitempty"`
	Steps          []string          `json:"steps"`
	LastError      string            `json:"last_error,omitempty"`
	CreatedAt      string            `json:"created_at"`
	UpdatedAt      string            `json:"updated_at"`
	ExecutedAt     string            `json:"executed_at,omitempty"`
}

// CreateRefinerPlanRequest configures POST /api/refiner/plans.
type CreateRefinerPlanRequest struct {
	ItemID         string            `json:"item_id"`
	Title          string            `json:"title,omitempty"`
	SourcePath     string            `json:"source_path,omitempty"`
	CurrentQuality string            `json:"current_quality,omitempty"`
	TargetQuality  string            `json:"target_quality,omitempty"`
	Cloud115FileID string            `json:"cloud115_file_id,omitempty"`
	Cloud115CID    string            `json:"cloud115_cid,omitempty"`
	Candidate      *RefinerCandidate `json:"candidate,omitempty"`
}

// RefinerPlanFilter filters GET /api/refiner/plans.
type RefinerPlanFilter struct {
	ItemID string
	Status RefinerPlanStatus
	Limit  int
	Offset int
}

// RefinerExecuteRequest configures POST /api/refiner/plans/{id}/execute.
type RefinerExecuteRequest struct {
	DryRun              *bool             `json:"dry_run,omitempty"`
	Confirm             bool              `json:"confirm,omitempty"`
	DeleteLocalOnly     bool              `json:"delete_local_only,omitempty"`
	Skip115             bool              `json:"skip_115,omitempty"`
	PreserveDualVersion bool              `json:"preserve_dual_version,omitempty"`
	Candidate           *RefinerCandidate `json:"candidate,omitempty"`
}

// RefinerExecuteResult reports the execution or preview result of a RefinerPlan.
type RefinerExecuteResult struct {
	Status      string      `json:"status"`
	Plan        RefinerPlan `json:"plan"`
	DryRun      bool        `json:"dry_run"`
	Confirmed   bool        `json:"confirmed"`
	Steps       []string    `json:"steps"`
	STRMRebuilt bool        `json:"strm_rebuilt"`
	HistoryID   int64       `json:"history_id,omitempty"`
}

// RefinerHistoryEntry records an immutable audit/history event for refiner actions.
type RefinerHistoryEntry struct {
	ID          int64  `json:"id"`
	PlanID      string `json:"plan_id"`
	ItemID      string `json:"item_id"`
	Title       string `json:"title"`
	Action      string `json:"action"`
	Status      string `json:"status"`
	DryRun      bool   `json:"dry_run"`
	Message     string `json:"message"`
	DetailsJSON string `json:"details_json,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// RefinerHistoryFilter filters GET /api/refiner/history.
type RefinerHistoryFilter struct {
	PlanID string
	ItemID string
	Limit  int
	Offset int
}

// RefinerHealth reports subsystem readiness and counts for GET /api/refiner/health.
type RefinerHealth struct {
	Status             string         `json:"status"`
	DBHealthy          bool           `json:"db_healthy"`
	EmbyConfigured     bool           `json:"emby_configured"`
	Cloud115Configured bool           `json:"cloud115_configured"`
	CMSConfigured      bool           `json:"cms_configured"`
	TMDBConfigured     bool           `json:"tmdb_configured"`
	DefaultDryRun      bool           `json:"default_dry_run"`
	MediaServerStyle   string         `json:"media_server_style"`
	FBZServerSelected  bool           `json:"fbz_server_selected"`
	FBZNativeTakeover  bool           `json:"fbz_native_takeover"`
	FBZNativeActive    bool           `json:"fbz_native_active"`
	ItemsIndexed       int            `json:"items_indexed"`
	UpgradeCandidates  int            `json:"upgrade_candidates"`
	PlansByStatus      map[string]int `json:"plans_by_status"`
	HistoryCount       int            `json:"history_count"`
	CheckedAt          string         `json:"checked_at"`
}
