package upload115

import (
	"errors"
	"math"
)

const (
	DomainName = "upload115"

	SQLiteTimeLayout = "2006-01-02T15:04:05.000000000Z"

	DefaultWatchDir            = "/media/待上传/"
	DefaultMovieTargetCID      = "3557633629712549451"
	DefaultTVTargetCID         = "3557633689993086216"
	DefaultMovieTargetPathBase = "/115转存/电影"
	DefaultTVTargetPathBase    = "/115转存/剧集"
	DefaultMaxConcurrency      = 1
	DefaultUploadDelaySeconds  = 3
	DefaultSpeedLimitKBPS      = 0
	DefaultSettleSeconds       = 60
	DefaultMaxRetries          = 3
	DefaultPollIntervalSeconds = 30
)

// Job and file status values.
const (
	StatusQueued    = "queued"
	StatusHashing   = "hashing"
	StatusUploading = "uploading"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusSkipped   = "skipped"
)

// Upload mode values.
const (
	ModeRapid     = "rapid"
	ModeMultipart = "multipart"
	ModeMixed     = "mixed"
	ModeSingle    = "single"
)

// Source type values.
const (
	SourceQB         = "qb"
	SourceStandalone = "standalone"
	SourceManual     = "manual"
)

var (
	ErrInvalidArgument = errors.New("upload115: invalid argument")
	ErrNotFound        = errors.New("upload115: not found")
	ErrConflict        = errors.New("upload115: conflict")
	ErrNotConfigured   = errors.New("upload115: 115 cookie not configured")
	ErrPathOutsideRoot = errors.New("upload115: path escapes watch_dir")
	ErrWatchDirRoot    = errors.New("upload115: refusing to delete watch_dir root")
	ErrCancelled       = errors.New("upload115: cancelled")
)

// Config holds the persistent settings for the native 115 local upload engine.
type Config struct {
	Enabled                  bool   `json:"enabled"`
	WatchDir                 string `json:"watch_dir"`
	MovieTargetCID           string `json:"movie_target_cid"`
	TVTargetCID              string `json:"tv_target_cid"`
	MaxConcurrency           int    `json:"max_concurrency"`
	UploadDelaySeconds       int    `json:"upload_delay_seconds"`
	SpeedLimitKBPS           int64  `json:"speed_limit_kbps"`
	ScanStandaloneFiles      bool   `json:"scan_standalone_files"`
	SettleSeconds            int    `json:"settle_seconds"`
	DeleteTorrentAfterUpload bool   `json:"delete_torrent_after_upload"`
	DeleteLocalAfterUpload   bool   `json:"delete_local_after_upload"`
	MaxRetries               int    `json:"max_retries"`
	PollIntervalSeconds      int    `json:"poll_interval_seconds"`
	UpdatedAt                string `json:"updated_at"`

	// Internal tracking for unified storage routing inheritance vs explicit custom CID override.
	CustomTargetOverride bool   `json:"-"`
	LastUnifiedMovieCID  string `json:"-"`
	LastUnifiedTVCID     string `json:"-"`
}

// ConfigView augments Config with read-only cookie readiness and unified storage routing metadata (never raw credentials).
type ConfigView struct {
	Config
	Has115Cookie        bool   `json:"has_115_cookie"`
	UnifiedMovieCID     string `json:"unified_movie_cid"`
	UnifiedMovieDirName string `json:"unified_movie_dir_name"`
	UnifiedTVCID        string `json:"unified_tv_cid"`
	UnifiedTVDirName    string `json:"unified_tv_dir_name"`
	InheritsUnifiedDirs bool   `json:"inherits_unified_dirs"`
}

// ConfigUpdateRequest supports partial updates on PUT /api/upload115/config.
type ConfigUpdateRequest struct {
	Enabled                  *bool   `json:"enabled"`
	WatchDir                 *string `json:"watch_dir"`
	UseUnifiedDirs           *bool   `json:"use_unified_dirs,omitempty"`
	MovieTargetCID           *string `json:"movie_target_cid"`
	TVTargetCID              *string `json:"tv_target_cid"`
	MaxConcurrency           *int    `json:"max_concurrency"`
	UploadDelaySeconds       *int    `json:"upload_delay_seconds"`
	SpeedLimitKBPS           *int64  `json:"speed_limit_kbps"`
	ScanStandaloneFiles      *bool   `json:"scan_standalone_files"`
	SettleSeconds            *int    `json:"settle_seconds"`
	DeleteTorrentAfterUpload *bool   `json:"delete_torrent_after_upload"`
	DeleteLocalAfterUpload   *bool   `json:"delete_local_after_upload"`
	MaxRetries               *int    `json:"max_retries"`
	PollIntervalSeconds      *int    `json:"poll_interval_seconds"`
}

// DefaultConfig returns the safe default engine configuration (enabled=false).
func DefaultConfig() Config {
	return Config{
		Enabled:                  false,
		WatchDir:                 DefaultWatchDir,
		MovieTargetCID:           DefaultMovieTargetCID,
		TVTargetCID:              DefaultTVTargetCID,
		MaxConcurrency:           DefaultMaxConcurrency,
		UploadDelaySeconds:       DefaultUploadDelaySeconds,
		SpeedLimitKBPS:           DefaultSpeedLimitKBPS,
		ScanStandaloneFiles:      true,
		SettleSeconds:            DefaultSettleSeconds,
		DeleteTorrentAfterUpload: true,
		DeleteLocalAfterUpload:   true,
		MaxRetries:               DefaultMaxRetries,
		PollIntervalSeconds:      DefaultPollIntervalSeconds,
	}
}

// Job represents a single upload task in upload115_jobs.
type Job struct {
	ID              int64   `json:"id"`
	SourceType      string  `json:"source_type"`
	SourceKey       string  `json:"source_key,omitempty"`
	InfoHash        string  `json:"info_hash,omitempty"`
	QBClientID      *int64  `json:"qb_client_id,omitempty"`
	Title           string  `json:"title"`
	LocalPath       string  `json:"local_path"`
	MediaType       string  `json:"media_type"`
	TargetCID       string  `json:"target_cid"`
	TargetPath      string  `json:"target_path"`
	FileCount       int     `json:"file_count"`
	CompletedFiles  int     `json:"completed_files"`
	TotalBytes      int64   `json:"total_bytes"`
	UploadedBytes   int64   `json:"uploaded_bytes"`
	ProgressPercent float64 `json:"progress_percent"`
	SpeedBPS        int64   `json:"speed_bps"`
	ETASeconds      int64   `json:"eta_seconds"`
	CurrentFile     string  `json:"current_file,omitempty"`
	UploadMode      string  `json:"upload_mode"`
	Status          string  `json:"status"`
	RetryCount      int     `json:"retry_count"`
	NextRetryAt     string  `json:"next_retry_at,omitempty"`
	ErrorMessage    string  `json:"error_message,omitempty"`
	DurationMS      int64   `json:"duration_ms"`
	TorrentDeleted  bool    `json:"torrent_deleted"`
	LocalDeleted    bool    `json:"local_deleted"`
	CreatedAt       string  `json:"created_at"`
	StartedAt       string  `json:"started_at,omitempty"`
	UpdatedAt       string  `json:"updated_at,omitempty"`
	FinishedAt      string  `json:"finished_at,omitempty"`
}

// JobFile represents one uploadable file inside a Job (with resumable OSS state).
type JobFile struct {
	ID             int64  `json:"id"`
	JobID          int64  `json:"job_id"`
	RelPath        string `json:"rel_path"`
	LocalPath      string `json:"local_path"`
	FileName       string `json:"file_name"`
	SizeBytes      int64  `json:"size_bytes"`
	PreSHA1        string `json:"pre_sha1,omitempty"`
	FullSHA1       string `json:"full_sha1,omitempty"`
	TargetCID      string `json:"target_cid,omitempty"`
	UploadMode     string `json:"upload_mode,omitempty"`
	OSSBucket      string `json:"-"`
	OSSObject      string `json:"-"`
	OSSUploadID    string `json:"-"`
	OSSCallback    string `json:"-"`
	OSSCallbackVar string `json:"-"`
	PartSize       int64  `json:"part_size,omitempty"`
	UploadedBytes  int64  `json:"uploaded_bytes"`
	RemoteFileID   string `json:"remote_file_id,omitempty"`
	RemotePickCode string `json:"remote_pick_code,omitempty"`
	Status         string `json:"status"`
	ErrorMessage   string `json:"error_message,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// FilePart records a completed OSS multipart upload part for breakpoint resume.
type FilePart struct {
	FileID     int64  `json:"file_id"`
	PartNumber int    `json:"part_number"`
	ETag       string `json:"etag"`
	SizeBytes  int64  `json:"size_bytes"`
	CreatedAt  string `json:"created_at"`
}

// DispatchUploadJobSummary is the read-only summary attached to pt_dispatch_history rows
// and active progress views.
type DispatchUploadJobSummary struct {
	ID              int64   `json:"id"`
	Title           string  `json:"title,omitempty"`
	SourceType      string  `json:"source_type,omitempty"`
	MediaType       string  `json:"media_type,omitempty"`
	Status          string  `json:"status"`
	UploadMode      string  `json:"upload_mode"`
	ProgressPercent float64 `json:"progress_percent"`
	UploadedBytes   int64   `json:"uploaded_bytes"`
	TotalBytes      int64   `json:"total_bytes"`
	SpeedBPS        int64   `json:"speed_bps"`
	ETASeconds      int64   `json:"eta_seconds"`
	FileCount       int     `json:"file_count"`
	CompletedFiles  int     `json:"completed_files"`
	CurrentFile     string  `json:"current_file"`
	TargetPath      string  `json:"target_path"`
	ErrorMessage    string  `json:"error_message"`
	DurationMS      int64   `json:"duration_ms"`
	FinishedAt      string  `json:"finished_at"`
}

// ActiveSummary summarizes currently active (hashing/uploading) and queued upload jobs.
type ActiveSummary struct {
	ActiveCount     int                        `json:"active_count"`
	QueuedCount     int                        `json:"queued_count"`
	TotalBytes      int64                      `json:"total_bytes"`
	UploadedBytes   int64                      `json:"uploaded_bytes"`
	ProgressPercent float64                    `json:"progress_percent"`
	SpeedBPS        int64                      `json:"speed_bps"`
	ETASeconds      int64                      `json:"eta_seconds"`
	FileCount       int                        `json:"file_count"`
	CompletedFiles  int                        `json:"completed_files"`
	ActiveJobs      []DispatchUploadJobSummary `json:"active_jobs"`
}

// StatusResponse is returned by GET /api/upload115/status.
type StatusResponse struct {
	Enabled         bool          `json:"enabled"`
	Running         bool          `json:"running"`
	Has115Cookie    bool          `json:"has_115_cookie"`
	WatchDir        string        `json:"watch_dir"`
	WatchDirExists  bool          `json:"watch_dir_exists"`
	LastScanAt      string        `json:"last_scan_at,omitempty"`
	LastScanError   string        `json:"last_scan_error,omitempty"`
	TotalJobs       int           `json:"total_jobs"`
	CompletedJobs   int           `json:"completed_jobs"`
	FailedJobs      int           `json:"failed_jobs"`
	ActiveSummary   ActiveSummary `json:"active_summary"`
}

// HistoryFilter filters GET /api/upload115/history.
type HistoryFilter struct {
	Status string
	Limit  int
	Offset int
}

// HistoryResponse is returned by GET /api/upload115/history.
type HistoryResponse struct {
	Items         []Job         `json:"items"`
	Total         int           `json:"total"`
	Limit         int           `json:"limit"`
	Offset        int           `json:"offset"`
	ActiveSummary ActiveSummary `json:"active_summary"`
}

// ScanResult summarizes a manual or periodic scan tick.
type ScanResult struct {
	ScannedQB         int    `json:"scanned_qb"`
	EnqueuedQB        int    `json:"enqueued_qb"`
	ScannedStandalone int    `json:"scanned_standalone"`
	EnqueuedStandalone int   `json:"enqueued_standalone"`
	SkippedActive     int    `json:"skipped_active"`
	SkippedUnsettled  int    `json:"skipped_unsettled"`
	Message           string `json:"message,omitempty"`
}

// DashboardSummary provides backward-compatible incremental data for /api/dashboard/downloads.
type DashboardSummary struct {
	Enabled       bool                       `json:"enabled"`
	ActiveCount   int                        `json:"active_count"`
	QueuedCount   int                        `json:"queued_count"`
	SpeedBPS      int64                      `json:"speed_bps"`
	Total         int                        `json:"total"`
	Recent24h     int                        `json:"recent_24h"`
	ActiveJobs    []DispatchUploadJobSummary `json:"active_jobs"`
	RecentJobs    []Job                      `json:"recent_jobs"`
}

// ComputeProgressPercent returns a bounded [0, 100] percentage rounded to 2 decimals.
func ComputeProgressPercent(status string, uploadedBytes, totalBytes int64, completedFiles, fileCount int) float64 {
	if status == StatusCompleted {
		return 100
	}
	if totalBytes > 0 {
		pct := float64(uploadedBytes) / float64(totalBytes) * 100
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		return math.Round(pct*100) / 100
	}
	if fileCount > 0 {
		pct := float64(completedFiles) / float64(fileCount) * 100
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		return math.Round(pct*100) / 100
	}
	return 0
}

// ComputeETASeconds estimates remaining seconds for an active upload.
func ComputeETASeconds(status string, uploadedBytes, totalBytes, speedBPS int64) int64 {
	if status != StatusUploading || speedBPS <= 0 || totalBytes <= uploadedBytes {
		return 0
	}
	rem := totalBytes - uploadedBytes
	eta := rem / speedBPS
	if eta == 0 && rem > 0 {
		eta = 1
	}
	return eta
}

// ToSummary converts a Job to DispatchUploadJobSummary.
func (j Job) ToSummary() DispatchUploadJobSummary {
	pct := ComputeProgressPercent(j.Status, j.UploadedBytes, j.TotalBytes, j.CompletedFiles, j.FileCount)
	eta := ComputeETASeconds(j.Status, j.UploadedBytes, j.TotalBytes, j.SpeedBPS)
	return DispatchUploadJobSummary{
		ID:              j.ID,
		Title:           j.Title,
		SourceType:      j.SourceType,
		MediaType:       j.MediaType,
		Status:          j.Status,
		UploadMode:      j.UploadMode,
		ProgressPercent: pct,
		UploadedBytes:   j.UploadedBytes,
		TotalBytes:      j.TotalBytes,
		SpeedBPS:        j.SpeedBPS,
		ETASeconds:      eta,
		FileCount:       j.FileCount,
		CompletedFiles:  j.CompletedFiles,
		CurrentFile:     j.CurrentFile,
		TargetPath:      j.TargetPath,
		ErrorMessage:    j.ErrorMessage,
		DurationMS:      j.DurationMS,
		FinishedAt:      j.FinishedAt,
	}
}
