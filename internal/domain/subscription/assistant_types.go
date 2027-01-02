package subscription

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Pause reason constants ordered by strict arbitration priority:
// external (500) > auto_source (400) > pre_air (300) > airing_gap (200) > no_download (100).
const (
	PauseReasonNone       = ""
	PauseReasonExternal   = "external"
	PauseReasonAutoSource = "auto_source"
	PauseReasonPreAir     = "pre_air"
	PauseReasonAiringGap  = "airing_gap"
	PauseReasonNoDownload = "no_download"
)

// Pending source constants stored inside subscription_lifecycle_states.pending_sources_json.
const (
	PendingSourceJudge    = "pending_judge"
	PendingSourceDownload = "download_pending"
	PendingSourceGuard    = "guard_veto"
)

// Completion guard modes.
const (
	GuardModeOff      = "off"
	GuardModeLoose    = "loose"
	GuardModeBalanced = "balanced"
	GuardModeStrict   = "strict"
)

// Recognition guard modes.
const (
	RecognitionModeOff      = "off"
	RecognitionModeAudit    = "audit"
	RecognitionModeLoose    = "loose"
	RecognitionModeBalanced = "balanced"
	RecognitionModeStrict   = "strict"
)

// Recognition audit decisions.
const (
	RecognitionDecisionAllow     = "allow"
	RecognitionDecisionAudit     = "audit"
	RecognitionDecisionBlock     = "block"
	RecognitionDecisionHardBlock = "hard_block"
)

// No-download policy actions.
const (
	NoDownloadActionPause    = "pause"
	NoDownloadActionComplete = "complete"
	NoDownloadActionArchive  = "archive"
)

// Management policy exclusion domain keys.
const (
	DomainPending          = "pending"
	DomainPause            = "pause"
	DomainPausedProbe      = "paused_probe"
	DomainCompletionGuard  = "completion_guard"
	DomainPostcheck        = "postcheck"
	DomainWashLifecycle    = "wash_lifecycle"
	DomainDownloadMonitor  = "download_monitor"
	DomainRecognitionGuard = "recognition_guard"
)

// ValidExclusionDomains returns the canonical list of policy exclusion domain keys.
var ValidExclusionDomains = []string{
	DomainPending,
	DomainPause,
	DomainPausedProbe,
	DomainCompletionGuard,
	DomainPostcheck,
	DomainWashLifecycle,
	DomainDownloadMonitor,
	DomainRecognitionGuard,
}

// Run scope constants for manual/scheduled assistant invocations.
const (
	AssistantScopeAll             = "all"
	AssistantScopeLifecycle       = "lifecycle"
	AssistantScopePostcheck       = "postcheck"
	AssistantScopeDownloadMonitor = "download_monitor"
	AssistantScopePausedProbe     = "paused_probe"
)

// Reset scope constants for POST /api/subscription-center/assistant/reset.
const (
	ResetScopeFingerprints     = "fingerprints"
	ResetScopeSnapshots        = "snapshots"
	ResetScopeAudits           = "audits"
	ResetScopeAllManagedStates = "all_managed_states"
)

// TMDB animation genre ID.
const TMDBGenreAnimationID = 16

// AssistantConfig holds the full configuration for all 7 backend domains of the
// native Subscription Assistant Enhanced engine.
type AssistantConfig struct {
	Enabled         bool   `json:"enabled"`
	DryRun          bool   `json:"dry_run"`
	IntervalMinutes int    `json:"interval_minutes"`
	UpdatedAt       string `json:"updated_at,omitempty"`

	// Domain 2: Pending Judge
	AutoTVPendingDays        int  `json:"auto_tv_pending_days"`
	AutoTVPendingEpisodes    int  `json:"auto_tv_pending_episodes"`
	PendingUndatedSeason     bool `json:"pending_undated_season"`
	PendingConsumeVolatility bool `json:"pending_consume_volatility"`

	// Domain 3: Smart Pause & Paused Probe
	AutoPauseSourceTags     []string `json:"auto_pause_source_tags"`
	AutoPauseRequesters     []string `json:"auto_pause_requesters"`
	PreAirMovieDays         int      `json:"pre_air_movie_days"`
	PreAirTVDays            int      `json:"pre_air_tv_days"`
	AiringGapDays           int      `json:"airing_gap_days"`
	NoDownloadTVDays        int      `json:"no_download_tv_days"`
	NoDownloadMovieDays     int      `json:"no_download_movie_days"`
	NoDownloadAction        string   `json:"no_download_action"`
	PausedProbeAfterDays    int      `json:"paused_probe_after_days"`
	PausedProbeIntervalHours int     `json:"paused_probe_interval_hours"`
	PausedProbeReasons      []string `json:"paused_probe_reasons"`

	// Domain 4: Completion Guard & Postcheck
	CompletionGuardMode    string  `json:"completion_guard_mode"`
	VolatilityWindowDays   int     `json:"volatility_window_days"`
	CadenceMultiplier      float64 `json:"cadence_multiplier"`
	CadenceMinWindowDays   int     `json:"cadence_min_window_days"`
	CadenceMinEpisodes     int     `json:"cadence_min_episodes"`
	SeasonCooldownDays     int     `json:"season_cooldown_days"`
	GuardTimeoutDays       int     `json:"guard_timeout_days"`
	SnapshotRetentionDays  int     `json:"snapshot_retention_days"`
	PostcheckIntervalHours int     `json:"postcheck_interval_hours"`

	// Domain 5: Best Version Wash Lifecycle
	WashExpireMovieDays  int  `json:"wash_expire_movie_days"`
	WashExpireTVDays     int  `json:"wash_expire_tv_days"`
	WashBackfillEpisodes bool `json:"wash_backfill_episodes"`
	WashEpisodeToSeason  bool `json:"wash_episode_to_season"`

	// Domain 6: Download Monitor & Torrent Cleanup
	DownloadMonitorDryRun        bool     `json:"download_monitor_dry_run"`
	DownloadCheckIntervalMinutes int      `json:"download_check_interval_minutes"`
	StalledWindowMinutes         int      `json:"stalled_window_minutes"`
	StalledProgressThreshold     float64  `json:"stalled_progress_threshold"`
	QueueGraceMultiplier         float64  `json:"queue_grace_multiplier"`
	StalledRetryLimit            int      `json:"stalled_retry_limit"`
	FatalTrackerPatterns         []string `json:"fatal_tracker_patterns"`
	DetectManualDelete           bool     `json:"detect_manual_delete"`
	ExcludedTags                 []string `json:"excluded_tags"`
	FingerprintRetentionHours    int      `json:"fingerprint_retention_hours"`
	DeleteFilesOnCleanup         bool     `json:"delete_files_on_cleanup"`

	// Domain 7: Recognition Guard
	RecognitionMode                 string   `json:"recognition_mode"`
	RecognitionCheckMediaType       bool     `json:"recognition_check_media_type"`
	RecognitionCheckFormat          bool     `json:"recognition_check_format"`
	RecognitionCheckTMDB            bool     `json:"recognition_check_tmdb"`
	RecognitionCheckSeasonEpisode   bool     `json:"recognition_check_season_episode"`
	RecognitionAllowKeywords        []string `json:"recognition_allow_keywords"`
	RecognitionBlockKeywords        []string `json:"recognition_block_keywords"`
	RecognitionHardBlockKeywords    []string `json:"recognition_hard_block_keywords"`
	RecognitionAuditRetentionDays   int      `json:"recognition_audit_retention_days"`
	RecognitionNotifyCooldownMinutes int     `json:"recognition_notify_cooldown_minutes"`

	// Notifications
	NotifyEnabled bool `json:"notify_enabled"`
}

// DefaultAssistantConfig returns the safe default configuration.
// Upgrade defaults keep automation disabled and destructive actions in dry-run/audit mode.
func DefaultAssistantConfig() AssistantConfig {
	return AssistantConfig{
		Enabled:                          false,
		DryRun:                           true,
		IntervalMinutes:                  30,
		AutoTVPendingDays:                7,
		AutoTVPendingEpisodes:            3,
		PendingUndatedSeason:             true,
		PendingConsumeVolatility:         true,
		AutoPauseSourceTags:              []string{},
		AutoPauseRequesters:              []string{},
		PreAirMovieDays:                  7,
		PreAirTVDays:                     14,
		AiringGapDays:                    30,
		NoDownloadTVDays:                 180,
		NoDownloadMovieDays:              365,
		NoDownloadAction:                 NoDownloadActionPause,
		PausedProbeAfterDays:             30,
		PausedProbeIntervalHours:         144,
		PausedProbeReasons:               []string{PauseReasonNoDownload, PauseReasonAiringGap},
		CompletionGuardMode:              GuardModeBalanced,
		VolatilityWindowDays:             3,
		CadenceMultiplier:                2.5,
		CadenceMinWindowDays:             7,
		CadenceMinEpisodes:               3,
		SeasonCooldownDays:               14,
		GuardTimeoutDays:                 7,
		SnapshotRetentionDays:            180,
		PostcheckIntervalHours:           12,
		WashExpireMovieDays:              14,
		WashExpireTVDays:                 7,
		WashBackfillEpisodes:             true,
		WashEpisodeToSeason:              true,
		DownloadMonitorDryRun:            true,
		DownloadCheckIntervalMinutes:     30,
		StalledWindowMinutes:             720,
		StalledProgressThreshold:         10,
		QueueGraceMultiplier:             2,
		StalledRetryLimit:                3,
		FatalTrackerPatterns:             []string{`(?i)torrent not registered with this tracker`, `(?i)torrent banned`},
		DetectManualDelete:               true,
		ExcludedTags:                     []string{"H&R", "保种", "keep"},
		FingerprintRetentionHours:        24,
		DeleteFilesOnCleanup:             true,
		RecognitionMode:                  RecognitionModeAudit,
		RecognitionCheckMediaType:        true,
		RecognitionCheckFormat:           true,
		RecognitionCheckTMDB:             true,
		RecognitionCheckSeasonEpisode:    true,
		RecognitionAllowKeywords:         []string{},
		RecognitionBlockKeywords:         []string{},
		RecognitionHardBlockKeywords:     []string{},
		RecognitionAuditRetentionDays:    30,
		RecognitionNotifyCooldownMinutes: 15,
		NotifyEnabled:                    true,
	}
}

// NormalizeAssistantConfig fills missing slice fields with empty slices and trims tokens.
func NormalizeAssistantConfig(cfg AssistantConfig) AssistantConfig {
	cfg.CompletionGuardMode = strings.ToLower(strings.TrimSpace(cfg.CompletionGuardMode))
	cfg.RecognitionMode = strings.ToLower(strings.TrimSpace(cfg.RecognitionMode))
	cfg.NoDownloadAction = strings.ToLower(strings.TrimSpace(cfg.NoDownloadAction))
	cfg.AutoPauseSourceTags = cleanLowerTokens(cfg.AutoPauseSourceTags)
	cfg.AutoPauseRequesters = cleanTrimmedTokens(cfg.AutoPauseRequesters)
	cfg.PausedProbeReasons = cleanLowerTokens(cfg.PausedProbeReasons)
	cfg.FatalTrackerPatterns = cleanTrimmedTokens(cfg.FatalTrackerPatterns)
	cfg.ExcludedTags = cleanTrimmedTokens(cfg.ExcludedTags)
	cfg.RecognitionAllowKeywords = cleanTrimmedTokens(cfg.RecognitionAllowKeywords)
	cfg.RecognitionBlockKeywords = cleanTrimmedTokens(cfg.RecognitionBlockKeywords)
	cfg.RecognitionHardBlockKeywords = cleanTrimmedTokens(cfg.RecognitionHardBlockKeywords)
	return cfg
}

// ValidateAssistantConfig normalizes and validates every field, range, enum, and regex pattern.
func ValidateAssistantConfig(cfg AssistantConfig) (AssistantConfig, error) {
	cfg = NormalizeAssistantConfig(cfg)
	if cfg.IntervalMinutes < 5 || cfg.IntervalMinutes > 1440 {
		return cfg, fmt.Errorf("%w: interval_minutes 必须在 5..1440 分钟范围内", ErrInvalidArgument)
	}
	if cfg.AutoTVPendingDays < 0 || cfg.AutoTVPendingDays > 180 {
		return cfg, fmt.Errorf("%w: auto_tv_pending_days 必须在 0..180 范围内", ErrInvalidArgument)
	}
	if cfg.AutoTVPendingEpisodes < 0 || cfg.AutoTVPendingEpisodes > 100 {
		return cfg, fmt.Errorf("%w: auto_tv_pending_episodes 必须在 0..100 范围内", ErrInvalidArgument)
	}
	if cfg.PreAirMovieDays < 0 || cfg.PreAirMovieDays > 365 || cfg.PreAirTVDays < 0 || cfg.PreAirTVDays > 365 {
		return cfg, fmt.Errorf("%w: 开播前休眠天数必须在 0..365 范围内", ErrInvalidArgument)
	}
	if cfg.AiringGapDays < 1 || cfg.AiringGapDays > 365 {
		return cfg, fmt.Errorf("%w: airing_gap_days 必须在 1..365 范围内", ErrInvalidArgument)
	}
	if cfg.NoDownloadTVDays < 7 || cfg.NoDownloadTVDays > 1825 || cfg.NoDownloadMovieDays < 7 || cfg.NoDownloadMovieDays > 1825 {
		return cfg, fmt.Errorf("%w: 无下载处置天数必须在 7..1825 范围内", ErrInvalidArgument)
	}
	switch cfg.NoDownloadAction {
	case NoDownloadActionPause, NoDownloadActionComplete, NoDownloadActionArchive:
	default:
		return cfg, fmt.Errorf("%w: no_download_action 仅支持 pause / complete / archive", ErrInvalidArgument)
	}
	for _, src := range cfg.AutoPauseSourceTags {
		if !validContentSource(src) {
			return cfg, fmt.Errorf("%w: auto_pause_source_tags 包含无效来源 %q", ErrInvalidArgument, src)
		}
	}
	if cfg.PausedProbeAfterDays < 1 || cfg.PausedProbeAfterDays > 365 {
		return cfg, fmt.Errorf("%w: paused_probe_after_days 必须在 1..365 范围内", ErrInvalidArgument)
	}
	if cfg.PausedProbeIntervalHours < 1 || cfg.PausedProbeIntervalHours > 720 {
		return cfg, fmt.Errorf("%w: paused_probe_interval_hours 必须在 1..720 范围内", ErrInvalidArgument)
	}
	for _, reason := range cfg.PausedProbeReasons {
		switch reason {
		case PauseReasonAutoSource, PauseReasonPreAir, PauseReasonAiringGap, PauseReasonNoDownload:
		case PauseReasonExternal:
			return cfg, fmt.Errorf("%w: paused_probe_reasons 严禁包含 external 手动暂停", ErrInvalidArgument)
		default:
			return cfg, fmt.Errorf("%w: paused_probe_reasons 包含无效原因 %q", ErrInvalidArgument, reason)
		}
	}
	switch cfg.CompletionGuardMode {
	case GuardModeOff, GuardModeLoose, GuardModeBalanced, GuardModeStrict:
	default:
		return cfg, fmt.Errorf("%w: completion_guard_mode 仅支持 off / loose / balanced / strict", ErrInvalidArgument)
	}
	if cfg.VolatilityWindowDays < 1 || cfg.VolatilityWindowDays > 30 {
		return cfg, fmt.Errorf("%w: volatility_window_days 必须在 1..30 范围内", ErrInvalidArgument)
	}
	if cfg.CadenceMultiplier < 1 || cfg.CadenceMultiplier > 10 {
		return cfg, fmt.Errorf("%w: cadence_multiplier 必须在 1..10 范围内", ErrInvalidArgument)
	}
	if cfg.CadenceMinWindowDays < 1 || cfg.CadenceMinWindowDays > 60 {
		return cfg, fmt.Errorf("%w: cadence_min_window_days 必须在 1..60 范围内", ErrInvalidArgument)
	}
	if cfg.CadenceMinEpisodes < 2 || cfg.CadenceMinEpisodes > 50 {
		return cfg, fmt.Errorf("%w: cadence_min_episodes 必须在 2..50 范围内", ErrInvalidArgument)
	}
	if cfg.SeasonCooldownDays < 0 || cfg.SeasonCooldownDays > 90 {
		return cfg, fmt.Errorf("%w: season_cooldown_days 必须在 0..90 范围内", ErrInvalidArgument)
	}
	if cfg.GuardTimeoutDays < 1 || cfg.GuardTimeoutDays > 60 {
		return cfg, fmt.Errorf("%w: guard_timeout_days 必须在 1..60 范围内", ErrInvalidArgument)
	}
	if cfg.SnapshotRetentionDays < 7 || cfg.SnapshotRetentionDays > 730 {
		return cfg, fmt.Errorf("%w: snapshot_retention_days 必须在 7..730 范围内", ErrInvalidArgument)
	}
	if cfg.PostcheckIntervalHours < 1 || cfg.PostcheckIntervalHours > 168 {
		return cfg, fmt.Errorf("%w: postcheck_interval_hours 必须在 1..168 范围内", ErrInvalidArgument)
	}
	if cfg.WashExpireMovieDays < 1 || cfg.WashExpireMovieDays > 365 || cfg.WashExpireTVDays < 1 || cfg.WashExpireTVDays > 365 {
		return cfg, fmt.Errorf("%w: 洗版超时天数必须在 1..365 范围内", ErrInvalidArgument)
	}
	if cfg.DownloadCheckIntervalMinutes < 5 || cfg.DownloadCheckIntervalMinutes > 1440 {
		return cfg, fmt.Errorf("%w: download_check_interval_minutes 必须在 5..1440 范围内", ErrInvalidArgument)
	}
	if cfg.StalledWindowMinutes < 10 || cfg.StalledWindowMinutes > 20160 {
		return cfg, fmt.Errorf("%w: stalled_window_minutes 必须在 10..20160 范围内", ErrInvalidArgument)
	}
	if cfg.StalledProgressThreshold < 0 || cfg.StalledProgressThreshold > 100 {
		return cfg, fmt.Errorf("%w: stalled_progress_threshold 必须在 0..100 范围内", ErrInvalidArgument)
	}
	if cfg.QueueGraceMultiplier < 1 || cfg.QueueGraceMultiplier > 10 {
		return cfg, fmt.Errorf("%w: queue_grace_multiplier 必须在 1..10 范围内", ErrInvalidArgument)
	}
	if cfg.StalledRetryLimit < 1 || cfg.StalledRetryLimit > 20 {
		return cfg, fmt.Errorf("%w: stalled_retry_limit 必须在 1..20 范围内", ErrInvalidArgument)
	}
	if cfg.FingerprintRetentionHours < 1 || cfg.FingerprintRetentionHours > 720 {
		return cfg, fmt.Errorf("%w: fingerprint_retention_hours 必须在 1..720 范围内", ErrInvalidArgument)
	}
	for _, pat := range cfg.FatalTrackerPatterns {
		if _, err := regexp.Compile(pat); err != nil {
			return cfg, fmt.Errorf("%w: Tracker 错误正则无效 %q: %v", ErrInvalidArgument, pat, err)
		}
	}
	switch cfg.RecognitionMode {
	case RecognitionModeOff, RecognitionModeAudit, RecognitionModeLoose, RecognitionModeBalanced, RecognitionModeStrict:
	default:
		return cfg, fmt.Errorf("%w: recognition_mode 仅支持 off / audit / loose / balanced / strict", ErrInvalidArgument)
	}
	if cfg.RecognitionAuditRetentionDays < 1 || cfg.RecognitionAuditRetentionDays > 365 {
		return cfg, fmt.Errorf("%w: recognition_audit_retention_days 必须在 1..365 范围内", ErrInvalidArgument)
	}
	if cfg.RecognitionNotifyCooldownMinutes < 1 || cfg.RecognitionNotifyCooldownMinutes > 1440 {
		return cfg, fmt.Errorf("%w: recognition_notify_cooldown_minutes 必须在 1..1440 范围内", ErrInvalidArgument)
	}
	return cfg, nil
}

// SubscriptionLifecycleState represents a raw row in subscription_lifecycle_states.
type SubscriptionLifecycleState struct {
	SubscriptionID         int64    `json:"subscription_id"`
	PendingSources         []string `json:"pending_sources"`
	PauseReason            string   `json:"pause_reason"`
	ManagedPaused          bool     `json:"managed_paused"`
	PausedSinceAt          string   `json:"paused_since_at,omitempty"`
	WakeAt                 string   `json:"wake_at,omitempty"`
	LastProbeAt            string   `json:"last_probe_at,omitempty"`
	NextProbeAt            string   `json:"next_probe_at,omitempty"`
	WashEnteredAt          string   `json:"wash_entered_at,omitempty"`
	GuardStartedAt         string   `json:"guard_started_at,omitempty"`
	GuardDeadlineAt        string   `json:"guard_deadline_at,omitempty"`
	LastDownloadActivityAt string   `json:"last_download_activity_at,omitempty"`
	LastReason             string   `json:"last_reason,omitempty"`
	Archived               bool     `json:"archived,omitempty"`
	UpdatedAt              string   `json:"updated_at,omitempty"`
}

// SubscriptionLifecycleView is the optional backward-compatible lifecycle projection
// attached to ContentSubscription responses.
type SubscriptionLifecycleView struct {
	PendingSources  []string `json:"pending_sources,omitempty"`
	PauseReason     string   `json:"pause_reason,omitempty"`
	ManagedPaused   bool     `json:"managed_paused,omitempty"`
	BadgeKey        string   `json:"badge_key,omitempty"`
	BadgeLabel      string   `json:"badge_label,omitempty"`
	PolicyExempt    bool     `json:"policy_exempt,omitempty"`
	PolicyName      string   `json:"policy_name,omitempty"`
	ExcludedDomains []string `json:"excluded_domains,omitempty"`
	PausedSinceAt   string   `json:"paused_since_at,omitempty"`
	WakeAt          string   `json:"wake_at,omitempty"`
	NextProbeAt     string   `json:"next_probe_at,omitempty"`
	WashEnteredAt   string   `json:"wash_entered_at,omitempty"`
	WashExpireAt    string   `json:"wash_expire_at,omitempty"`
	GuardDeadlineAt string   `json:"guard_deadline_at,omitempty"`
	LastReason      string   `json:"last_reason,omitempty"`
	Archived        bool     `json:"archived,omitempty"`
}

// LifecycleSummary aggregates ownership counts for ContentStats and AssistantSummary.
type LifecycleSummary struct {
	PendingJudge    int `json:"pending_judge"`
	DownloadPending int `json:"download_pending"`
	GuardVeto       int `json:"guard_veto"`
	ManagedPaused   int `json:"managed_paused"`
	PreAir          int `json:"pre_air"`
	AiringGap       int `json:"airing_gap"`
	NoDownload      int `json:"no_download"`
	AutoSource      int `json:"auto_source"`
	ExternalPaused  int `json:"external_paused"`
	Archived        int `json:"archived"`
}

// CompletionSnapshot mirrors subscription_completion_snapshots.
type CompletionSnapshot struct {
	ID                     int64  `json:"id"`
	SubscriptionID         int64  `json:"subscription_id"`
	TMDBID                 int64  `json:"tmdb_id"`
	MediaType              string `json:"media_type"`
	Season                 int    `json:"season"`
	SnapshotTotalEpisodes  int    `json:"snapshot_total_episodes"`
	SnapshotAiredEpisodes  int    `json:"snapshot_aired_episodes"`
	SnapshotDownloaded     []int  `json:"snapshot_downloaded"`
	TMDBStatus             string `json:"tmdb_status"`
	ReopenedCount          int    `json:"reopened_count"`
	LastRecheckedAt        string `json:"last_rechecked_at,omitempty"`
	NextRecheckAt          string `json:"next_recheck_at,omitempty"`
	CompletedAt            string `json:"completed_at"`
	ExpiresAt              string `json:"expires_at"`
}

// EpisodeVolatilityRecord mirrors subscription_episode_volatility.
type EpisodeVolatilityRecord struct {
	ID              int64  `json:"id"`
	SubscriptionID  int64  `json:"subscription_id"`
	TMDBID          int64  `json:"tmdb_id"`
	Season          int    `json:"season"`
	TotalEpisodes   int    `json:"total_episodes"`
	AiredEpisodes   int    `json:"aired_episodes"`
	UndatedEpisodes int    `json:"undated_episodes"`
	ObservedAt      string `json:"observed_at"`
}

// DeletedFingerprint mirrors subscription_deleted_fingerprints.
type DeletedFingerprint struct {
	ID               int64  `json:"id"`
	SubscriptionID   int64  `json:"subscription_id"`
	InfoHash         string `json:"info_hash,omitempty"`
	TorrentGUID      string `json:"torrent_guid,omitempty"`
	TitleFingerprint string `json:"title_fingerprint,omitempty"`
	Provider         string `json:"provider,omitempty"`
	Reason           string `json:"reason,omitempty"`
	RetryCount       int    `json:"retry_count"`
	CreatedAt        string `json:"created_at"`
	ExpiresAt        string `json:"expires_at"`
}

// ManagementPolicy mirrors subscription_management_policies.
type ManagementPolicy struct {
	ID                 int64    `json:"id"`
	Name               string   `json:"name"`
	Enabled            bool     `json:"enabled"`
	Priority           int      `json:"priority"`
	MatchTMDBID        int64    `json:"match_tmdb_id"`
	MatchMediaType     string   `json:"match_media_type"`
	MatchSeason        int      `json:"match_season"`
	MatchSourceTag     string   `json:"match_source_tag,omitempty"`
	MatchRequesterName string   `json:"match_requester_name,omitempty"`
	MatchTitlePattern  string   `json:"match_title_pattern,omitempty"`
	ExcludeAll         bool     `json:"exclude_all"`
	ExcludedDomains    []string `json:"excluded_domains"`
	Note               string   `json:"note,omitempty"`
	CreatedAt          string   `json:"created_at"`
	UpdatedAt          string   `json:"updated_at"`
}

// ManagementPolicyRequest is the payload for creating, updating, or previewing policies.
// SubscriptionID is present solely so bare DB-ID policies are explicitly rejected with HTTP 400.
type ManagementPolicyRequest struct {
	SubscriptionID     *int64   `json:"subscription_id,omitempty"`
	IDOnly             *int64   `json:"id_only,omitempty"`
	Name               string   `json:"name"`
	Enabled            *bool    `json:"enabled,omitempty"`
	Priority           *int     `json:"priority,omitempty"`
	MatchTMDBID        int64    `json:"match_tmdb_id"`
	MatchMediaType     string   `json:"match_media_type"`
	MatchSeason        *int     `json:"match_season,omitempty"`
	MatchSourceTag     string   `json:"match_source_tag,omitempty"`
	MatchRequesterName string   `json:"match_requester_name,omitempty"`
	MatchTitlePattern  string   `json:"match_title_pattern,omitempty"`
	ExcludeAll         *bool    `json:"exclude_all,omitempty"`
	ExcludedDomains    []string `json:"excluded_domains,omitempty"`
	Note               string   `json:"note,omitempty"`
}

// ManagementPolicyPreviewRequest accepts either a single draft policy or a draft policy list.
type ManagementPolicyPreviewRequest struct {
	Policy   *ManagementPolicyRequest  `json:"policy,omitempty"`
	Policies []ManagementPolicyRequest `json:"policies,omitempty"`
}

// ManagementPolicyPreviewItem represents one subscription matched during live policy preview.
type ManagementPolicyPreviewItem struct {
	SubscriptionID  int64    `json:"subscription_id"`
	Title           string   `json:"title"`
	MediaType       string   `json:"media_type"`
	TMDBID          int64    `json:"tmdb_id"`
	Season          int      `json:"season"`
	SourceTag       string   `json:"source_tag"`
	RequesterName   string   `json:"requester_name,omitempty"`
	PolicyName      string   `json:"policy_name"`
	ExcludeAll      bool     `json:"exclude_all"`
	ExcludedDomains []string `json:"excluded_domains"`
}

// ManagementPolicyPreviewResult is returned by POST /api/subscription-center/assistant/policies/preview.
type ManagementPolicyPreviewResult struct {
	MatchedTotal int                           `json:"matched_total"`
	Items        []ManagementPolicyPreviewItem `json:"items"`
}

// RecognitionAudit mirrors subscription_recognition_audits.
type RecognitionAudit struct {
	ID             int64  `json:"id"`
	SubscriptionID *int64 `json:"subscription_id,omitempty"`
	TMDBID         int64  `json:"tmdb_id"`
	MediaType      string `json:"media_type"`
	Season         int    `json:"season"`
	Provider       string `json:"provider"`
	Channel        string `json:"channel"`
	Mode           string `json:"mode"`
	Decision       string `json:"decision"`
	ReasonCode     string `json:"reason_code"`
	ReasonDetail   string `json:"reason_detail"`
	CandidateTitle string `json:"candidate_title"`
	CandidateYear  string `json:"candidate_year,omitempty"`
	MatchedRule    string `json:"matched_rule,omitempty"`
	CreatedAt      string `json:"created_at"`
}

// RecognitionAuditFilter filters GET /api/subscription-center/assistant/audits.
type RecognitionAuditFilter struct {
	Page           int
	PageSize       int
	Decision       string
	Channel        string
	Provider       string
	SubscriptionID int64
	Query          string
}

// RecognitionCandidate carries normalized metadata from cloud or PT providers for guard review.
type RecognitionCandidate struct {
	Channel      string
	Provider     string
	Title        string
	Subtitle     string
	Filename     string
	Remark       string
	CardTitle    string
	CardType     string
	CardYear     string
	CardEpisodes string
	Year         string
	InfoHash     string
	GUID         string
	Season       int
	Episode      int
	EpisodeEnd   int
}

// RecognitionDecision reports the outcome of RecognitionGuard review.
type RecognitionDecision struct {
	Allowed      bool   `json:"allowed"`
	Decision     string `json:"decision"`
	ReasonCode   string `json:"reason_code,omitempty"`
	ReasonDetail string `json:"reason_detail,omitempty"`
	MatchedRule  string `json:"matched_rule,omitempty"`
	AuditOnly    bool   `json:"audit_only,omitempty"`
}

// AssistantRun mirrors subscription_assistant_runs.
type AssistantRun struct {
	ID                   int64          `json:"id"`
	TriggerMode          string         `json:"trigger_mode"`
	DomainScope          string         `json:"domain_scope"`
	DryRun               bool           `json:"dry_run"`
	Status               string         `json:"status"`
	ScannedCount         int            `json:"scanned_count"`
	PendingCount         int            `json:"pending_count"`
	PausedCount          int            `json:"paused_count"`
	ResumedCount         int            `json:"resumed_count"`
	GuardVetoedCount     int            `json:"guard_vetoed_count"`
	ReopenedCount        int            `json:"reopened_count"`
	WashExpiredCount     int            `json:"wash_expired_count"`
	TorrentsCleanedCount int            `json:"torrents_cleaned_count"`
	Summary              map[string]any `json:"summary,omitempty"`
	ErrorMessage         string         `json:"error_message,omitempty"`
	StartedAt            string         `json:"started_at"`
	FinishedAt           string         `json:"finished_at,omitempty"`
}

// AssistantRunRequest configures POST /api/subscription-center/assistant/run.
type AssistantRunRequest struct {
	Scope          string `json:"scope,omitempty"`
	DryRun         *bool  `json:"dry_run,omitempty"`
	SubscriptionID int64  `json:"subscription_id,omitempty"`
}

// AssistantRunResult summarizes an assistant run.
type AssistantRunResult struct {
	Run   AssistantRun `json:"run"`
	Notes []string     `json:"notes,omitempty"`
}

// AssistantSummary is returned by GET /api/subscription-center/assistant/summary.
type AssistantSummary struct {
	Enabled            bool             `json:"enabled"`
	DryRun             bool             `json:"dry_run"`
	Running            bool             `json:"running"`
	RecognitionMode    string           `json:"recognition_mode"`
	CompletionMode     string           `json:"completion_guard_mode"`
	DownloadDryRun     bool             `json:"download_monitor_dry_run"`
	LastRun            *AssistantRun    `json:"last_run,omitempty"`
	LifecycleCounts    LifecycleSummary `json:"lifecycle_counts"`
	Recognition24h     map[string]int   `json:"recognition_24h"`
	ActiveFingerprints int              `json:"active_fingerprints"`
	ActiveSnapshots    int              `json:"active_snapshots"`
	PoliciesCount      int              `json:"policies_count"`
}

// AssistantStateResetRequest configures POST /api/subscription-center/assistant/states/{id}/reset.
type AssistantStateResetRequest struct {
	ClearPauseLock    bool `json:"clear_pause_lock,omitempty"`
	ClearPending      bool `json:"clear_pending,omitempty"`
	ClearFingerprints bool `json:"clear_fingerprints,omitempty"`
	ClearSnapshot     bool `json:"clear_snapshot,omitempty"`
}

// AssistantResetRequest configures POST /api/subscription-center/assistant/reset.
type AssistantResetRequest struct {
	Scope string `json:"scope"`
}

// ---------------- Narrow External Dependency Interfaces ----------------

// TMDBEpisodeInfo holds minimal per-episode air-date metadata.
type TMDBEpisodeInfo struct {
	EpisodeNumber int    `json:"episode_number"`
	AirDate       string `json:"air_date"`
}

// TMDBMediaMetadata carries cached TMDB lifecycle metadata for movie and TV items.
type TMDBMediaMetadata struct {
	MediaType     string            `json:"media_type"`
	TMDBID        int64             `json:"tmdb_id"`
	Season        int               `json:"season"`
	Status        string            `json:"status"`
	ReleaseDate   string            `json:"release_date"`
	Genres        []int             `json:"genres"`
	SeasonAirDate string            `json:"season_air_date"`
	Episodes      []TMDBEpisodeInfo `json:"episodes"`
	FetchedAt     string            `json:"fetched_at"`
	ExpiresAt     string            `json:"expires_at"`
}

// TMDBLifecycleProvider fetches cached or live TMDB metadata for lifecycle domains.
type TMDBLifecycleProvider interface {
	GetMediaMetadata(ctx context.Context, mediaType string, tmdbID int64, season int) (*TMDBMediaMetadata, error)
	RecheckTitleTMDBID(ctx context.Context, title, mediaType string, year int) (int64, error)
}

// AssistantDownloadTask is a downloader-agnostic snapshot of one torrent task.
type AssistantDownloadTask struct {
	ClientID       int64
	ClientName     string
	ClientType     string
	Hash           string
	Name           string
	State          string
	Progress       float64
	DownloadSpeed  int64
	Seeds          int
	Tags           []string
	TrackerMessage string
	QueuePosition  int
	IsQueued       bool
	AddedAt        time.Time
}

// DownloaderMonitorGateway abstracts live downloader task inspection and deletion.
type DownloaderMonitorGateway interface {
	ListAllTasks(ctx context.Context) ([]AssistantDownloadTask, map[int64]bool, error)
	FetchTrackerError(ctx context.Context, clientID int64, hash string) (string, error)
	DeleteTask(ctx context.Context, clientID int64, hash string, deleteFiles bool) error
}

// PTActiveDispatch represents a pushed PT torrent currently tracked for a subscription.
type PTActiveDispatch struct {
	ID             int64
	SubscriptionID int64
	ClientID       int64
	SiteName       string
	TorrentTitle   string
	TorrentGUID    string
	InfoHash       string
	Season         int
	Episode        int
	CreatedAt      time.Time
}

// PTDispatchBridge abstracts reading/releasing pt_dispatch_history records.
type PTDispatchBridge interface {
	ListActivePushedDispatches(ctx context.Context) ([]PTActiveDispatch, error)
	MarkDispatchReplaced(ctx context.Context, subscriptionID int64, infoHash, reason string) error
}

// Upload115ProtectionChecker reports whether an info_hash is actively queued/hashing/uploading to 115.
type Upload115ProtectionChecker interface {
	IsInfoHashUploading(ctx context.Context, infoHash string) (bool, error)
}

// AssistantDeps wires optional runtime gateways into AssistantService.
type AssistantDeps struct {
	TMDB             TMDBLifecycleProvider
	Downloader       DownloaderMonitorGateway
	PTBridge         PTDispatchBridge
	Upload115Checker Upload115ProtectionChecker
	Notifier         func(ctx context.Context, eventKey, message string) error
	WithRunSlot      func(ctx context.Context, fn func(context.Context)) error
}

// PauseReasonPriority maps each pause reason to its strict arbitration priority.
func PauseReasonPriority(reason string) int {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case PauseReasonExternal:
		return 500
	case PauseReasonAutoSource:
		return 400
	case PauseReasonPreAir:
		return 300
	case PauseReasonAiringGap:
		return 200
	case PauseReasonNoDownload:
		return 100
	default:
		return 0
	}
}

// LifecycleBadgeForState returns a stable badge key and Chinese label for UI projection.
func LifecycleBadgeForState(sub ContentSubscription, st *SubscriptionLifecycleState) (string, string) {
	if st != nil {
		if st.Archived {
			return "archived", "已归档"
		}
		if sub.Status == StatusPaused || !sub.Enabled {
			switch st.PauseReason {
			case PauseReasonExternal:
				return PauseReasonExternal, "手动暂停"
			case PauseReasonAutoSource:
				return PauseReasonAutoSource, "来源休眠"
			case PauseReasonPreAir:
				return PauseReasonPreAir, "开播前休眠"
			case PauseReasonAiringGap:
				return PauseReasonAiringGap, "停播休眠"
			case PauseReasonNoDownload:
				return PauseReasonNoDownload, "无源休眠"
			}
		}
		if sub.Status == StatusActive {
			if slices.Contains(st.PendingSources, PendingSourceGuard) {
				return PendingSourceGuard, "完结观察"
			}
			if slices.Contains(st.PendingSources, PendingSourceDownload) {
				return PendingSourceDownload, "下载在途"
			}
			if slices.Contains(st.PendingSources, PendingSourceJudge) {
				return PendingSourceJudge, "待定观察"
			}
		}
	}
	if sub.Status == StatusPaused {
		return PauseReasonExternal, "手动暂停"
	}
	return "", ""
}

func isValidExclusionDomain(d string) bool {
	return slices.Contains(ValidExclusionDomains, strings.ToLower(strings.TrimSpace(d)))
}

func cleanTrimmedTokens(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func cleanLowerTokens(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func decodeStringSliceJSON(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return []string{}
	}
	var out []string
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return []string{}
	}
	return cleanTrimmedTokens(out)
}

func encodeJSONOr(v any, fallback string) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fallback
	}
	return string(b)
}
