package ingestion

import (
	"context"
	"errors"
	"time"

	"mediahub-go/internal/platform/throttle"
)

// ErrEncryptionKeyRequired indicates an attempt to persist non-empty credentials without a configured encryption key.
var ErrEncryptionKeyRequired = errors.New("ingestion: encryption key is required to persist secret credentials")

// DomainName identifies the media acquisition, transfer, and download center domain.
const DomainName = "ingestion"

// SQLiteTimeLayout is the fixed-width UTC timestamp layout required for all SQLite text columns
// so lexical comparisons and sorting remain strictly monotonic across boundaries.
const SQLiteTimeLayout = "2006-01-02T15:04:05.000000000Z"

// DownloadClientConfig describes a configured torrent/download client (qBittorrent / Transmission).
// Sensitive credentials are stored internally and never returned in status views.
type DownloadClientConfig struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	ClientType      string `json:"client_type"` // "qbittorrent" | "transmission"
	BaseURL         string `json:"base_url"`
	Username        string `json:"username,omitempty"`
	Password        string `json:"-"` // never serialized
	Enabled         bool   `json:"enabled"`
	IsDefault       bool   `json:"is_default"`
	VerifyTLS       bool   `json:"verify_tls"`
	DefaultCategory string `json:"default_category,omitempty"`
}

// DownloadTask represents a normalized download item returned by a DownloaderClient.
type DownloadTask struct {
	ID              string  `json:"id"`
	ClientID        int64   `json:"client_id"`
	ClientName      string  `json:"client_name"`
	ClientType      string  `json:"client_type"`
	Hash            string  `json:"hash"`
	Name            string  `json:"name"`
	State           string  `json:"state"`           // downloading, seeding, paused, stalled, error, completed, queued
	Progress        float64 `json:"progress"`        // 0..100
	SizeBytes       int64   `json:"size_bytes"`
	DownloadedBytes int64   `json:"downloaded_bytes"`
	UploadedBytes   int64   `json:"uploaded_bytes"`
	DownloadSpeed   int64   `json:"download_speed"`
	UploadSpeed     int64   `json:"upload_speed"`
	ETA             int64   `json:"eta"`
	Ratio           float64 `json:"ratio"`
	Seeds           int     `json:"seeds"`
	Peers           int     `json:"peers"`
	Category        string   `json:"category,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	SavePath        string   `json:"save_path,omitempty"`
	Tracker         string   `json:"tracker,omitempty"`
	TrackerMessage  string   `json:"tracker_message,omitempty"`
	QueuePosition   int      `json:"queue_position,omitempty"`
	IsQueued        bool     `json:"is_queued,omitempty"`
	AddedAt         string   `json:"added_at,omitempty"`
	CompletedAt     string  `json:"completed_at,omitempty"`
	IsFakeSeed      bool    `json:"is_fake_seed,omitempty"`
	FakeReason      string  `json:"fake_reason,omitempty"`
}

// DownloaderClient decouples download center orchestration from concrete qBittorrent/Transmission clients.
type DownloaderClient interface {
	Ping(ctx context.Context, client DownloadClientConfig) error
	ListTasks(ctx context.Context, client DownloadClientConfig) ([]DownloadTask, error)
	DeleteTasks(ctx context.Context, client DownloadClientConfig, hashes []string, deleteFiles bool) error
}

// TransferBackendTester decouples unified transfer settings connectivity probing from concrete gateways.
type TransferBackendTester interface {
	TestBackend(ctx context.Context, backend string, cfg TransferSettings) TransferTestResult
}

// DownloadClientStatus summarizes runtime reachability and throughput for one downloader client.
type DownloadClientStatus struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	ClientType    string `json:"client_type"`
	BaseURL       string `json:"base_url"`
	Enabled       bool   `json:"enabled"`
	IsDefault     bool   `json:"is_default"`
	Online        bool   `json:"online"`
	Error         string `json:"error,omitempty"`
	TaskCount     int    `json:"task_count"`
	DownloadSpeed int64  `json:"download_speed"`
	UploadSpeed   int64  `json:"upload_speed"`
}

// DownloadCenterStatusResponse is returned by GET /api/download-center/status.
type DownloadCenterStatusResponse struct {
	Status             string                 `json:"status"`
	ClientsTotal       int                    `json:"clients_total"`
	ClientsOnline      int                    `json:"clients_online"`
	Clients            []DownloadClientStatus `json:"clients"`
	TotalTasks         int                    `json:"total_tasks"`
	DownloadingCount   int                    `json:"downloading_count"`
	SeedingCount       int                    `json:"seeding_count"`
	PausedCount        int                    `json:"paused_count"`
	StalledCount       int                    `json:"stalled_count"`
	ErrorCount         int                    `json:"error_count"`
	FakeSeedCount      int                    `json:"fake_seed_count"`
	TotalDownloadSpeed int64                  `json:"total_download_speed"`
	TotalUploadSpeed   int64                  `json:"total_upload_speed"`
	Throttle           *throttle.Stats        `json:"throttle,omitempty"`
	Warnings           []string               `json:"warnings,omitempty"`
	CheckedAt          string                 `json:"checked_at"`
}

// DownloadTasksResponse is returned by GET /api/download-center/tasks.
type DownloadTasksResponse struct {
	Status    string         `json:"status"`
	Items     []DownloadTask `json:"items"`
	Total     int            `json:"total"`
	Limit     int            `json:"limit"`
	Offset    int            `json:"offset"`
	Warnings  []string       `json:"warnings,omitempty"`
	CheckedAt string         `json:"checked_at"`
}

// CleanupPolicy defines thresholds for fake-seed detection and download cleanup.
type CleanupPolicy struct {
	Enabled           bool     `json:"enabled"`
	DryRunDefault     bool     `json:"dry_run_default"`
	IntervalMinutes   int      `json:"interval_minutes"`
	StalledMinutes    int      `json:"stalled_minutes"`
	DeleteFiles       bool     `json:"delete_files"`
	ProtectCategories []string `json:"protect_categories,omitempty"`
}

// FakeSeedItem describes a detected fake, corrupt, or permanently stalled torrent.
type FakeSeedItem struct {
	ClientID       int64   `json:"client_id"`
	ClientName     string  `json:"client_name"`
	Hash           string  `json:"hash"`
	Name           string  `json:"name"`
	State          string  `json:"state"`
	Progress       float64 `json:"progress"`
	SizeBytes      int64   `json:"size_bytes"`
	DownloadSpeed  int64   `json:"download_speed"`
	Seeds          int     `json:"seeds"`
	Peers          int     `json:"peers"`
	Reason         string  `json:"reason"`
	Severity       string  `json:"severity"`
	StalledSeconds int64   `json:"stalled_seconds"`
	FirstSeenAt    string  `json:"first_seen_at"`
	LastSeenAt     string  `json:"last_seen_at"`
}

// FakeSeedsResponse is returned by GET /api/download-center/fake-seeds.
type FakeSeedsResponse struct {
	Status     string         `json:"status"`
	Items      []FakeSeedItem `json:"items"`
	Total      int            `json:"total"`
	Thresholds CleanupPolicy  `json:"thresholds"`
	Warnings   []string       `json:"warnings,omitempty"`
	CheckedAt  string         `json:"checked_at"`
}

// CleanupRun records one execution of the download cleanup engine.
type CleanupRun struct {
	RunID        string `json:"run_id"`
	Trigger      string `json:"trigger"`
	DryRun       bool   `json:"dry_run"`
	DeleteFiles  bool   `json:"delete_files"`
	Status       string `json:"status"`
	MatchedCount int    `json:"matched_count"`
	DeletedCount int    `json:"deleted_count"`
	FailedCount  int    `json:"failed_count"`
	StartedAt    string `json:"started_at"`
	FinishedAt   string `json:"finished_at"`
	Message      string `json:"message,omitempty"`
}

// CleanupHistoryItem records a per-task decision within a cleanup run.
type CleanupHistoryItem struct {
	ID         int64   `json:"id"`
	RunID      string  `json:"run_id"`
	ClientID   int64   `json:"client_id"`
	ClientName string  `json:"client_name"`
	Hash       string  `json:"hash"`
	Name       string  `json:"name"`
	Reason     string  `json:"reason"`
	Progress   float64 `json:"progress"`
	SavePath   string  `json:"save_path,omitempty"`
	Action     string  `json:"action"` // would_delete | deleted | skipped | failed
	DryRun     bool    `json:"dry_run"`
	Forced     bool    `json:"forced,omitempty"`
	Error      string  `json:"error,omitempty"`
	CreatedAt  string  `json:"created_at"`
}

// CleanupStatusResponse is returned by GET /api/download-center/cleanup-status.
type CleanupStatusResponse struct {
	Status           string        `json:"status"`
	Running          bool          `json:"running"`
	Policy           CleanupPolicy `json:"policy"`
	LastRun          *CleanupRun   `json:"last_run,omitempty"`
	TotalRuns        int64         `json:"total_runs"`
	TotalDeleted     int64         `json:"total_deleted"`
	ObservedTasks    int64         `json:"observed_tasks"`
	CheckedAt        string        `json:"checked_at"`
}

// CleanupHistoryResponse is returned by GET /api/download-center/cleanup-history.
type CleanupHistoryResponse struct {
	Status     string               `json:"status"`
	Runs       []CleanupRun         `json:"runs"`
	Items      []CleanupHistoryItem `json:"items"`
	TotalRuns  int                  `json:"total_runs"`
	TotalItems int                  `json:"total_items"`
	Limit      int                  `json:"limit"`
	Offset     int                  `json:"offset"`
}

// CleanupRunRequest is the optional payload for POST /api/download-center/cleanup-run.
type CleanupRunRequest struct {
	DryRun      *bool    `json:"dry_run,omitempty"`
	DeleteFiles *bool    `json:"delete_files,omitempty"`
	Hashes      []string `json:"hashes,omitempty"`
	ClientID    int64    `json:"client_id,omitempty"`
	Reason      string   `json:"reason,omitempty"`
	Force       bool     `json:"force,omitempty"`
}

// CleanupRunResponse is returned by POST /api/download-center/cleanup-run.
type CleanupRunResponse struct {
	Status string               `json:"status"`
	DryRun bool                 `json:"dry_run"`
	Run    CleanupRun           `json:"run"`
	Items  []CleanupHistoryItem `json:"items"`
}

// TransferSettings holds the persisted internal unified transfer configuration (including secrets).
// It MUST NEVER be serialized directly into HTTP responses.
type TransferSettings struct {
	DefaultBackend  string `json:"default_backend"`
	AutoTransfer    bool   `json:"auto_transfer"`
	FallbackEnabled bool   `json:"fallback_enabled"`

	Cloud115Enabled         bool   `json:"cloud115_enabled"`
	Cloud115Cookie          string `json:"cloud115_cookie,omitempty"`
	Cloud115TargetCID       string `json:"cloud115_target_cid,omitempty"`
	Cloud115BatchSize       int    `json:"cloud115_batch_size,omitempty"`
	Cloud115BatchCooldownMS int64  `json:"cloud115_batch_cooldown_ms,omitempty"`

	CD2Enabled   bool   `json:"cd2_enabled"`
	CD2BaseURL   string `json:"cd2_base_url,omitempty"`
	CD2Username  string `json:"cd2_username,omitempty"`
	CD2Password  string `json:"cd2_password,omitempty"`
	CD2APIToken  string `json:"cd2_api_token,omitempty"`
	CD2MountPath string `json:"cd2_mount_path,omitempty"`

	CMSEnabled  bool   `json:"cms_enabled"`
	CMSBaseURL  string `json:"cms_base_url,omitempty"`
	CMSAPIToken string `json:"cms_api_token,omitempty"`

	MoviePilotEnabled bool   `json:"moviepilot_enabled"`
	MoviePilotBaseURL string `json:"moviepilot_base_url,omitempty"`
	MoviePilotToken   string `json:"moviepilot_token,omitempty"`

	QuarkEnabled      bool   `json:"quark_enabled"`
	QuarkCookie       string `json:"quark_cookie,omitempty"`
	QuarkTargetDirFID string `json:"quark_target_dir_fid,omitempty"`

	UpdatedAt string `json:"updated_at,omitempty"`
}

// Cloud115TransferView is the sanitized, secret-free view for 115 transfer settings.
type Cloud115TransferView struct {
	Enabled         bool   `json:"enabled"`
	HasCookie       bool   `json:"has_cookie"`
	CookieMasked    string `json:"cookie_masked,omitempty"`
	TargetCID       string `json:"target_cid,omitempty"`
	BatchSize       int    `json:"batch_size"`
	BatchCooldownMS int64  `json:"batch_cooldown_ms"`
}

// CD2TransferView is the sanitized, secret-free view for CloudDrive2 settings.
type CD2TransferView struct {
	Enabled        bool   `json:"enabled"`
	BaseURL        string `json:"base_url,omitempty"`
	Username       string `json:"username,omitempty"`
	HasPassword    bool   `json:"has_password"`
	PasswordMasked string `json:"password_masked,omitempty"`
	HasAPIToken    bool   `json:"has_api_token"`
	APITokenMasked string `json:"api_token_masked,omitempty"`
	MountPath      string `json:"mount_path,omitempty"`
}

// CMSTransferView is the sanitized, secret-free view for CMS settings.
type CMSTransferView struct {
	Enabled        bool   `json:"enabled"`
	BaseURL        string `json:"base_url,omitempty"`
	HasAPIToken    bool   `json:"has_api_token"`
	APITokenMasked string `json:"api_token_masked,omitempty"`
}

// MoviePilotTransferView is the sanitized, secret-free view for MoviePilot settings.
type MoviePilotTransferView struct {
	Enabled     bool   `json:"enabled"`
	BaseURL     string `json:"base_url,omitempty"`
	HasToken    bool   `json:"has_token"`
	TokenMasked string `json:"token_masked,omitempty"`
}

// QuarkTransferView is the sanitized, secret-free view for Quark transfer settings.
type QuarkTransferView struct {
	Enabled      bool   `json:"enabled"`
	HasCookie    bool   `json:"has_cookie"`
	CookieMasked string `json:"cookie_masked,omitempty"`
	TargetDirFID string `json:"target_dir_fid,omitempty"`
}

// TransferSettingsView is the strictly redacted response returned by GET/POST /api/system/transfer-settings.
// It contains zero plaintext secret fields.
type TransferSettingsView struct {
	Status          string                 `json:"status"`
	DefaultBackend  string                 `json:"default_backend"`
	AutoTransfer    bool                   `json:"auto_transfer"`
	FallbackEnabled bool                   `json:"fallback_enabled"`
	Cloud115        Cloud115TransferView   `json:"cloud115"`
	CD2             CD2TransferView        `json:"cd2"`
	CMS             CMSTransferView        `json:"cms"`
	MoviePilot      MoviePilotTransferView `json:"moviepilot"`
	Quark           QuarkTransferView      `json:"quark"`
	UpdatedAt       string                 `json:"updated_at,omitempty"`
}

// TransferSettingsUpdate is the partial/full update payload accepted by POST /api/system/transfer-settings.
// Omitted, empty, or masked secret fields preserve the previously saved secret unless clear_* is true.
type TransferSettingsUpdate struct {
	DefaultBackend  *string `json:"default_backend,omitempty"`
	AutoTransfer    *bool   `json:"auto_transfer,omitempty"`
	FallbackEnabled *bool   `json:"fallback_enabled,omitempty"`

	Cloud115 *struct {
		Enabled         *bool   `json:"enabled,omitempty"`
		Cookie          *string `json:"cookie,omitempty"`
		ClearCookie     bool    `json:"clear_cookie,omitempty"`
		TargetCID       *string `json:"target_cid,omitempty"`
		BatchSize       *int    `json:"batch_size,omitempty"`
		BatchCooldownMS *int64  `json:"batch_cooldown_ms,omitempty"`
	} `json:"cloud115,omitempty"`

	CD2 *struct {
		Enabled       *bool   `json:"enabled,omitempty"`
		BaseURL       *string `json:"base_url,omitempty"`
		Username      *string `json:"username,omitempty"`
		Password      *string `json:"password,omitempty"`
		ClearPassword bool    `json:"clear_password,omitempty"`
		APIToken      *string `json:"api_token,omitempty"`
		ClearAPIToken bool    `json:"clear_api_token,omitempty"`
		MountPath     *string `json:"mount_path,omitempty"`
	} `json:"cd2,omitempty"`

	CMS *struct {
		Enabled       *bool   `json:"enabled,omitempty"`
		BaseURL       *string `json:"base_url,omitempty"`
		APIToken      *string `json:"api_token,omitempty"`
		ClearAPIToken bool    `json:"clear_api_token,omitempty"`
	} `json:"cms,omitempty"`

	MoviePilot *struct {
		Enabled    *bool   `json:"enabled,omitempty"`
		BaseURL    *string `json:"base_url,omitempty"`
		Token      *string `json:"token,omitempty"`
		APIKey     *string `json:"api_key,omitempty"`
		ClearToken bool    `json:"clear_token,omitempty"`
	} `json:"moviepilot,omitempty"`

	Quark *struct {
		Enabled      *bool   `json:"enabled,omitempty"`
		Cookie       *string `json:"cookie,omitempty"`
		ClearCookie  bool    `json:"clear_cookie,omitempty"`
		TargetDirFID *string `json:"target_dir_fid,omitempty"`
	} `json:"quark,omitempty"`

	// Optional flat fields for legacy client compatibility
	Cloud115Cookie    *string `json:"cloud115_cookie,omitempty"`
	CD2BaseURL        *string `json:"cd2_base_url,omitempty"`
	CD2Password       *string `json:"cd2_password,omitempty"`
	CD2APIToken       *string `json:"cd2_api_token,omitempty"`
	CMSBaseURL        *string `json:"cms_base_url,omitempty"`
	CMSAPIToken       *string `json:"cms_api_token,omitempty"`
	MoviePilotBaseURL *string `json:"moviepilot_base_url,omitempty"`
	MoviePilotToken   *string `json:"moviepilot_token,omitempty"`
	QuarkCookie       *string `json:"quark_cookie,omitempty"`
}

// TransferTestRequest configures a connectivity test via POST /api/system/transfer-settings/test.
type TransferTestRequest struct {
	Target   string                  `json:"target,omitempty"`   // "all" | "115" | "cd2" | "cms" | "moviepilot" | "quark"
	Override *TransferSettingsUpdate `json:"override,omitempty"` // optional unsaved values to probe without persisting
}

// TransferTestResult reports connectivity test results for one transfer backend.
type TransferTestResult struct {
	Backend    string `json:"backend"`
	Configured bool   `json:"configured"`
	OK         bool   `json:"ok"`
	LatencyMS  int64  `json:"latency_ms"`
	Message    string `json:"message"`
}

// TransferTestResponse is returned by POST /api/system/transfer-settings/test.
type TransferTestResponse struct {
	Status    string               `json:"status"`
	OK        bool                 `json:"ok"`
	Results   []TransferTestResult `json:"results"`
	TestedAt  string               `json:"tested_at"`
}

type taskObservation struct {
	Hash          string
	AddedAt       time.Time
	CompletedAt   time.Time
	Downloaded    int64
	LastProgress  float64
	StalledSince  time.Time
	LastSeenAt    time.Time
}
