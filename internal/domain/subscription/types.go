package subscription

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// DomainName identifies the subscription center domain slice.
const DomainName = "subscription"

// Content subscription status values.
const (
	StatusActive      = "active"
	StatusPaused      = "paused"
	StatusWashPending = "wash_pending"
	StatusCompleted   = "completed"
)

// Wash source strategy values.
const (
	WashSourceCloud      = "cloud"
	WashSourcePT         = "pt"
	WashSourceCloudFirst = "cloud_first"
	WashSourcePTFirst    = "pt_first"
)

// Wash target quality / completion condition values.
const (
	WashQuality4K         = "4k"
	WashQuality4KRemux    = "4k_remux"
	WashQuality1080pRemux = "1080p_remux"
	WashQualityAnyHigher  = "any_higher"
	WashQualityDualRemux  = "dual_remux"  // 双版本 REMUX：同时具备 1080p REMUX 与 4K REMUX 后完成
	WashQualityDualBest   = "dual_best"   // 双版本最高画质：同时具备 1080p 最高画质与 4K 最高画质后完成
	WashQualityBest1080p  = "best_1080p"  // 1080p 最高画质：达 1080p BluRay/REMUX 后完成
	WashQualityBest4K     = "best_4k"     // 4K 最高画质：达 4K BluRay/REMUX 后完成
)

// Wash quality tier ladder (strictly ordered; REMUX is the absolute top tier).
const (
	WashTierNone   = 0
	WashTierWeb    = 1 // WEB-DL / WEBRip / generic encode
	WashTierBluRay = 2 // BluRay / Blu-Ray / BDRip (non-REMUX encode)
	WashTierRemux  = 3 // REMUX / BDRemux / 原盘 / single .iso — absolute top wash tier
)

// Wash item outcome actions.
const (
	WashActionAlreadySatisfied = "already_satisfied"
	WashActionWouldWash        = "would_wash"
	WashActionWashed           = "washed"
	WashActionSkipped          = "skipped"
	WashActionNoMatch          = "no_match"
	WashActionError            = "error"
)

// Content subscription sort keys (strictly whitelisted in store.go).
const (
	SortUpdatedDesc = "updated_desc"
	SortUpdatedAsc  = "updated_asc"
	SortCreatedDesc = "created_desc"
	SortCreatedAsc  = "created_asc"
	SortMatchedDesc = "matched_desc"
	SortTitleAsc    = "title_asc"
)

// NormalizeContentSort maps raw sort input to a whitelisted sort key,
// falling back to SortUpdatedDesc for empty or unrecognized values.
func NormalizeContentSort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", SortUpdatedDesc:
		return SortUpdatedDesc
	case SortUpdatedAsc:
		return SortUpdatedAsc
	case SortCreatedDesc:
		return SortCreatedDesc
	case SortCreatedAsc:
		return SortCreatedAsc
	case SortMatchedDesc:
		return SortMatchedDesc
	case SortTitleAsc:
		return SortTitleAsc
	default:
		return SortUpdatedDesc
	}
}

// IsValidContentStatus reports whether status is a recognized content subscription status.
func IsValidContentStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case StatusActive, StatusPaused, StatusWashPending, StatusCompleted:
		return true
	default:
		return false
	}
}

// Default 115 categorized save paths (download-center is permanently removed).
const (
	DefaultMovieSaveDir = "/115转存/电影"
	DefaultTVSaveDir    = "/115转存/剧集"
)

// Preset template names seeded idempotently when subscription_rule_templates is empty.
const (
	PresetTemplateDefaultHQ = "默认高质量 (4K/1080p 放行单文件ISO/防BDMV碎片)"
	PresetTemplateTVAnime   = "追剧/番剧优先 (1080p+ 中字优先)"
)

var (
	ErrNotFound             = errors.New("subscription: record not found")
	ErrDuplicate            = errors.New("subscription: duplicate record")
	ErrInvalidArgument      = errors.New("subscription: invalid argument")
	ErrInvalidRule          = errors.New("subscription: invalid rule")
	ErrPopularRunInProgress = errors.New("subscription: popular run already in progress")
	ErrAutoRunInProgress    = errors.New("115 巡检正在运行")
	ErrWashRunInProgress    = errors.New("洗版任务正在运行")
	ErrFBZNotConfigured            = errors.New("FBZ 尚未配置，请先在系统设置中配置媒体服地址与 API Key")
	ErrFBZUnavailable              = errors.New("FBZ 排行榜服务暂不可用")
	ErrFBZSubscriptionsUnsupported = errors.New("当前 FBZ 版本暂不支持资源源订阅接口")
	ErrFBZSubscriptionNotFound     = errors.New("FBZ 侧订阅不存在或已移除")
)

const (
	// PopularMaxFetchLimit matches FBZ /api/rankings hard upper bound (1..100).
	PopularMaxFetchLimit = 100
	// DefaultPopularChartMaxItems is the default per-chart fetch count when unspecified.
	DefaultPopularChartMaxItems = 20
)

// FlexInt parses either JSON numbers or numeric strings (e.g. "2024" or 2024) into an int.
type FlexInt int

func (f *FlexInt) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" || trimmed == `""` {
		*f = 0
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		if len(s) >= 4 {
			if y, err := strconv.Atoi(s[:4]); err == nil && len(s) >= 7 && (s[4] == '-' || s[4] == '/') {
				*f = FlexInt(y)
				return nil
			}
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			return err
		}
		*f = FlexInt(n)
		return nil
	}
	var num float64
	if err := json.Unmarshal(data, &num); err != nil {
		return err
	}
	*f = FlexInt(int(num))
	return nil
}

// RuleConfig holds structured matching, filtering, and quality scoring rules.
type RuleConfig struct {
	Resolutions        []string `json:"resolutions,omitempty"`
	HDRPreferred       []string `json:"hdr_preferred,omitempty"`
	HDRExcluded        []string `json:"hdr_excluded,omitempty"`
	CodecsPreferred    []string `json:"codecs_preferred,omitempty"`
	CodecsExcluded     []string `json:"codecs_excluded,omitempty"`
	MustInclude        []string `json:"must_include,omitempty"`
	MustExclude        []string `json:"must_exclude,omitempty"`
	IncludeRegex       string   `json:"include_regex,omitempty"`
	ExcludeRegex       string   `json:"exclude_regex,omitempty"`
	MinSizeGB          float64  `json:"min_size_gb,omitempty"`
	MaxSizeGB          float64  `json:"max_size_gb,omitempty"`
	AllowSingleISO     *bool    `json:"allow_single_iso,omitempty"`
	BlockDiscFragments *bool    `json:"block_disc_fragments,omitempty"`
}

// RuleTemplate represents a row in subscription_rule_templates.
type RuleTemplate struct {
	ID             int64      `json:"id"`
	Name           string     `json:"name"`
	Description    string     `json:"description"`
	IsDefault      bool       `json:"is_default"`
	MediaType      string     `json:"media_type"` // all | movie | tv
	RuleConfig     RuleConfig `json:"rule_config"`
	RuleConfigJSON string     `json:"rule_config_json,omitempty"`
	IncludeRegex   string     `json:"include_regex"`
	ExcludeRegex   string     `json:"exclude_regex"`
	CreatedAt      string     `json:"created_at"`
	UpdatedAt      string     `json:"updated_at"`
}

// ContentSubscription represents a row in content_subscriptions.
type ContentSubscription struct {
	ID                 int64      `json:"id"`
	Title              string     `json:"title"`
	OriginalTitle      string     `json:"original_title"`
	MediaType          string     `json:"media_type"` // movie | tv
	TMDBID             int64      `json:"tmdb_id"`
	IMDBID             string     `json:"imdb_id"`
	Year               int        `json:"year"`
	PosterPath         string     `json:"poster_path"`
	Overview           string     `json:"overview"`
	Season             int        `json:"season"`
	StartEpisode       int        `json:"start_episode"`
	TotalEpisodes      int        `json:"total_episodes"`
	DownloadedEpisodes []int      `json:"downloaded_episodes"`
	RuleTemplateID     *int64     `json:"rule_template_id"`
	RuleTemplateName   string     `json:"rule_template_name,omitempty"`
	IncludeRegex       string     `json:"include_regex"`
	ExcludeRegex       string     `json:"exclude_regex"`
	RuleConfig         RuleConfig `json:"rule_config"`
	SaveDirOverride    string     `json:"save_dir_override"`
	EffectiveSaveDir   string     `json:"effective_save_dir,omitempty"`
	SourceTag          string     `json:"source_tag"`
	ExternalRef        string     `json:"external_ref,omitempty"`
	NextCheckAt        string     `json:"next_check_at,omitempty"`
	LastProvider       string     `json:"last_provider,omitempty"`
	RequesterName      string     `json:"requester_name,omitempty"`
	FBZLinked          bool       `json:"fbz_linked,omitempty"`
	Enabled            bool       `json:"enabled"`
	enabledSet         bool
	Status             string `json:"status"` // active | paused | wash_pending | completed
	LastCheckedAt      string `json:"last_checked_at"`
	LastMatchedAt      string `json:"last_matched_at"`
	LastError          string `json:"last_error"`
	MatchCount         int    `json:"match_count"`
	FailCount          int    `json:"fail_count"`
	CreatedAt          string `json:"created_at"`
	UpdatedAt          string `json:"updated_at"`
}

// UnmarshalJSON tracks whether "enabled" was explicitly supplied in JSON payloads
// so backup imports can distinguish omitted "enabled" from explicit false.
func (c *ContentSubscription) UnmarshalJSON(data []byte) error {
	type alias ContentSubscription
	var aux struct {
		*alias
		Enabled *bool `json:"enabled"`
	}
	aux.alias = (*alias)(c)
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	if aux.Enabled != nil {
		c.Enabled = *aux.Enabled
		c.enabledSet = true
	} else {
		c.Enabled = false
		c.enabledSet = false
	}
	return nil
}

// ContentFilter filters GET /contents queries.
type ContentFilter struct {
	MediaType string
	Status    string
	Enabled   *bool
	SourceTag string
	Keyword   string
	Sort      string
	Page      int
	PageSize  int
}

// ContentListResult holds paginated subscription results.
type ContentListResult struct {
	Items    []ContentSubscription `json:"items"`
	Total    int                   `json:"total"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"page_size"`
	Sort     string                `json:"sort,omitempty"`
	Stats    ContentStats          `json:"stats"`
}

// ContentStats summarizes subscription counts for dashboard chips.
type ContentStats struct {
	Total       int `json:"total"`
	Active      int `json:"active"`
	Paused      int `json:"paused"`
	WashPending int `json:"wash_pending"`
	Completed   int `json:"completed"`
	Movies      int `json:"movies"`
	TVShows     int `json:"tv_shows"`
}

// ContentUpsertRequest creates or updates a content subscription.
type ContentUpsertRequest struct {
	Title              string      `json:"title"`
	OriginalTitle      string      `json:"original_title"`
	MediaType          string      `json:"media_type"`
	TMDBID             FlexInt     `json:"tmdb_id"`
	IMDBID             string      `json:"imdb_id"`
	Year               FlexInt     `json:"year"`
	PosterPath         string      `json:"poster_path"`
	Overview           string      `json:"overview"`
	Season             FlexInt     `json:"season"`
	StartEpisode       *FlexInt    `json:"start_episode,omitempty"`
	TotalEpisodes      *FlexInt    `json:"total_episodes,omitempty"`
	DownloadedEpisodes []int       `json:"downloaded_episodes,omitempty"`
	RuleTemplateID     *int64      `json:"rule_template_id"`
	IncludeRegex       string      `json:"include_regex"`
	ExcludeRegex       string      `json:"exclude_regex"`
	RuleConfig         *RuleConfig `json:"rule_config,omitempty"`
	SaveDirOverride    string      `json:"save_dir_override"`
	SourceTag          string      `json:"source_tag"`
	Enabled            *bool       `json:"enabled"`
	Status             string      `json:"status"`
}

// BatchContentRequest operates on multiple content subscriptions at once.
type BatchContentRequest struct {
	Action         string  `json:"action"` // enable | pause | wash_pending | set_status | apply_template | delete
	Status         string  `json:"status,omitempty"`
	IDs            []int64 `json:"ids"`
	RuleTemplateID *int64  `json:"rule_template_id,omitempty"`
}

// BatchContentResult summarizes a batch mutation.
type BatchContentResult struct {
	Action   string `json:"action"`
	Affected int    `json:"affected"`
}

// BackupPayload is the secret-free JSON backup format for subscriptions and custom templates.
type BackupPayload struct {
	SchemaVersion int                   `json:"schema_version"`
	ExportedAt    string                `json:"exported_at"`
	Templates     []RuleTemplate        `json:"templates,omitempty"`
	Subscriptions []ContentSubscription `json:"subscriptions"`
}

// BackupImportRequest imports subscriptions and optional rule templates from a BackupPayload.
type BackupImportRequest struct {
	Mode          string                `json:"mode"` // skip_existing | upsert
	Templates     []RuleTemplate        `json:"templates,omitempty"`
	Subscriptions []ContentSubscription `json:"subscriptions,omitempty"`
	Items         []ContentSubscription `json:"items,omitempty"`
	Backup        *BackupPayload        `json:"backup,omitempty"`
}

// BackupImportResult reports import counts and per-item outcomes.
type BackupImportResult struct {
	Mode             string             `json:"mode"`
	TemplatesAdded   int                `json:"templates_added,omitempty"`
	TemplatesUpdated int                `json:"templates_updated,omitempty"`
	Added            int                `json:"added"`
	Updated          int                `json:"updated"`
	Skipped          int                `json:"skipped"`
	Failed           int                `json:"failed"`
	Errors           []string           `json:"errors,omitempty"`
	Items            []ImportItemResult `json:"items,omitempty"`
}

// ImportItemResult describes the outcome for a single imported subscription.
type ImportItemResult struct {
	Title          string `json:"title"`
	MediaType      string `json:"media_type"`
	TMDBID         int64  `json:"tmdb_id"`
	Season         int    `json:"season"`
	Action         string `json:"action"` // added | updated | skipped | failed
	Reason         string `json:"reason,omitempty"`
	SubscriptionID int64  `json:"subscription_id,omitempty"`
}

// RuleTemplateRequest creates or updates a rule template.
type RuleTemplateRequest struct {
	Name         string      `json:"name"`
	Description  string      `json:"description"`
	IsDefault    *bool       `json:"is_default,omitempty"`
	MediaType    string      `json:"media_type"`
	RuleConfig   *RuleConfig `json:"rule_config,omitempty"`
	IncludeRegex string      `json:"include_regex"`
	ExcludeRegex string      `json:"exclude_regex"`
}

// RuleCompileRequest compiles either an inline rule config or an existing template.
type RuleCompileRequest struct {
	TemplateID   *int64      `json:"template_id,omitempty"`
	RuleConfig   *RuleConfig `json:"rule_config,omitempty"`
	IncludeRegex string      `json:"include_regex,omitempty"`
	ExcludeRegex string      `json:"exclude_regex,omitempty"`
}

// RuleTestSample is one candidate line to evaluate in the rule sandbox.
type RuleTestSample struct {
	Title     string  `json:"title"`
	Filename  string  `json:"filename,omitempty"`
	SizeBytes int64   `json:"size_bytes,omitempty"`
	SizeGB    float64 `json:"size_gb,omitempty"`
}

// RuleTestRequest tests multiple samples against a rule config or template.
type RuleTestRequest struct {
	TemplateID   *int64           `json:"template_id,omitempty"`
	RuleConfig   *RuleConfig      `json:"rule_config,omitempty"`
	IncludeRegex string           `json:"include_regex,omitempty"`
	ExcludeRegex string           `json:"exclude_regex,omitempty"`
	Samples      []RuleTestSample `json:"samples"`
}

// RuleEvalResult is the evaluation outcome for a single candidate or sandbox sample.
type RuleEvalResult struct {
	Title        string   `json:"title"`
	Filename     string   `json:"filename,omitempty"`
	SizeGB       float64  `json:"size_gb,omitempty"`
	Matched      bool     `json:"matched"`
	MatchedTags  []string `json:"matched_tags"`
	RejectReason string   `json:"reject_reason,omitempty"`
	Score        int      `json:"score"`
}

// SearchContentRequest triggers a manual or auto-transfer search for a subscription.
type SearchContentRequest struct {
	AutoTransfer      bool     `json:"auto_transfer"`
	DryRun            bool     `json:"dry_run"`
	Providers         []string `json:"providers,omitempty"`
	Limit             int      `json:"limit,omitempty"`
	CandidateSlug     string   `json:"candidate_slug,omitempty"`
	inspection        *libraryInspection
	skipRecordOutcome bool
}

// SearchCandidate represents a single scored search candidate returned for a subscription.
type SearchCandidate struct {
	Provider         string         `json:"provider"`
	Slug             string         `json:"slug"`
	Title            string         `json:"title"`
	Remark           string         `json:"remark,omitempty"`
	Description      string         `json:"description,omitempty"`
	VideoResolution  []string       `json:"video_resolution,omitempty"`
	Source           []string       `json:"source,omitempty"`
	VideoCodec       []string       `json:"video_codec,omitempty"`
	SubtitleLanguage []string       `json:"subtitle_language,omitempty"`
	PanType          string         `json:"pan_type,omitempty"`
	ShareURL         string         `json:"share_url,omitempty"`
	Passcode         string         `json:"passcode,omitempty"`
	Magnet           string         `json:"magnet,omitempty"`
	MagnetID         string         `json:"magnet_id,omitempty"`
	Check115Status   string         `json:"check_115_status,omitempty"`
	Check115Message  string         `json:"check_115_message,omitempty"`
	Locked           bool           `json:"locked,omitempty"`
	UnlockMeta       map[string]any `json:"-"`
	ProviderData     map[string]any `json:"-"`
	Episodes         []int          `json:"-"`
	ShareSize        string         `json:"share_size,omitempty"`
	SizeGB           float64        `json:"size_gb,omitempty"`
	IsUnlocked       bool           `json:"is_unlocked"`
	UnlockPoints     int            `json:"unlock_points,omitempty"`
	Matched          bool           `json:"matched"`
	MatchedTags      []string       `json:"matched_tags"`
	RejectReason     string         `json:"reject_reason,omitempty"`
	Score            int            `json:"score"`
	Raw              map[string]any `json:"raw,omitempty"`
}

// TransferOutcome records the result of an explicit 115 transfer/offline submission.
type TransferOutcome struct {
	Triggered  bool           `json:"triggered"`
	Success    bool           `json:"success"`
	DryRun     bool           `json:"dry_run"`
	Provider   string         `json:"provider,omitempty"`
	Candidate  string         `json:"candidate,omitempty"`
	TargetPath string         `json:"target_path,omitempty"`
	TargetCID  string         `json:"target_cid,omitempty"`
	Message    string         `json:"message,omitempty"`
	Error      string         `json:"error,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
}

// SearchContentResponse returns scored candidates and optional transfer outcome.
type SearchContentResponse struct {
	SubscriptionID     int64             `json:"subscription_id"`
	Title              string            `json:"title"`
	MediaType          string            `json:"media_type"`
	SaveDir            string            `json:"save_dir"`
	AutoTransfer       bool              `json:"auto_transfer"`
	AttemptedProviders []string          `json:"attempted_providers"`
	ProviderReasons    map[string]string `json:"provider_reasons,omitempty"`
	TotalCandidates    int               `json:"total_candidates"`
	MatchedCount       int               `json:"matched_count"`
	Candidates         []SearchCandidate `json:"candidates"`
	Transfer           *TransferOutcome  `json:"transfer,omitempty"`
}

// PopularSourceConfig defines per-chart source thresholds and enablement.
type PopularSourceConfig struct {
	Enabled   bool    `json:"enabled"`
	MinRating float64 `json:"min_rating"`
	MinYear   int     `json:"min_year"`
	MaxItems  int     `json:"max_items"`
}

// PopularSourcesConfig maps dynamic FBZ chartKey -> per-chart thresholds & enablement.
type PopularSourcesConfig map[string]PopularSourceConfig

// FBZRankingChart represents one dynamically discovered external ranking chart from FBZ.
type FBZRankingChart struct {
	ChartKey     string `json:"chart_key"`
	Name         string `json:"name"`
	SourcePlugin string `json:"source_plugin"`
	Description  string `json:"description"`
	Kind         string `json:"kind"` // movie | tv | mixed
	RawKind      string `json:"raw_kind,omitempty"`
	Icon         string `json:"icon"`
	ItemCount    int    `json:"item_count"`
	SyncedAt     string `json:"synced_at"`
}

// FBZRankingItem represents a single entry fetched from an FBZ external ranking chart.
type FBZRankingItem struct {
	Rank           int
	ChartRank      int
	ID             string
	LibraryID      string
	ItemType       string
	DetailType     string
	Title          string
	OriginalTitle  string
	Year           int
	Rating         float64
	OfficialRating string
	Poster         string
	Backdrop       string
	Genres         []string
	IsAdult        bool
	InLibrary      bool
	TMDBID         int64
	DoubanID       string
}

// FBZRankingSyncResult mirrors FBZ POST /api/rankings/charts/sync.
type FBZRankingSyncResult struct {
	ChartsUpdated  int `json:"charts_updated"`
	EntriesWritten int `json:"entries_written"`
}

// PopularChartEntry merges live FBZ chart metadata with saved MediaHub auto-subscription settings.
type PopularChartEntry struct {
	FBZRankingChart
	Config PopularSourceConfig `json:"config"`
}

// PopularChartsCatalog is returned by GET /api/subscription-center/popular/charts.
type PopularChartsCatalog struct {
	FBZConfigured bool                `json:"fbz_configured"`
	FBZAvailable  bool                `json:"fbz_available"`
	FBZError      string              `json:"fbz_error,omitempty"`
	Cached        bool                `json:"cached"`
	FetchedAt     string              `json:"fetched_at,omitempty"`
	LimitMax      int                 `json:"limit_max"`
	Charts        []PopularChartEntry `json:"charts"`
	Config        *PopularConfig      `json:"config"`
}

// PopularChartToggleRequest persists a single FBZ chart toggle and optional thresholds.
type PopularChartToggleRequest struct {
	ChartKey            string   `json:"chart_key"`
	Enabled             bool     `json:"enabled"`
	MinRating           *float64 `json:"min_rating,omitempty"`
	MinYear             *int     `json:"min_year,omitempty"`
	MaxItems            *int     `json:"max_items,omitempty"`
	AutoEnableScheduler *bool    `json:"auto_enable_scheduler,omitempty"`
}

// PopularChartToggleResponse reports the persisted chart toggle and updated global config.
type PopularChartToggleResponse struct {
	ChartKey             string              `json:"chart_key"`
	Source               PopularSourceConfig `json:"source"`
	Config               *PopularConfig      `json:"config"`
	AutoEnabledScheduler bool                `json:"auto_enabled_scheduler"`
}

// PopularChartsSyncResponse returns upstream FBZ sync counts along with the refreshed catalog.
type PopularChartsSyncResponse struct {
	Sync    *FBZRankingSyncResult `json:"sync"`
	Catalog *PopularChartsCatalog `json:"catalog"`
}

// PopularConfig represents the singleton popular_subscription_configs row.
type PopularConfig struct {
	Enabled                  bool                 `json:"enabled"`
	CronExpr                 string               `json:"cron_expr"`
	IntervalMinutes          int                  `json:"interval_minutes"`
	DryRunDefault            bool                 `json:"dry_run_default"`
	MaxAddPerRun             int                  `json:"max_add_per_run"`
	DefaultMovieTemplateID   *int64               `json:"default_movie_template_id"`
	DefaultTVTemplateID      *int64               `json:"default_tv_template_id"`
	SkipInLibrary            bool                 `json:"skip_in_library"`
	SkipExistingSubscription bool                 `json:"skip_existing_subscription"`
	Sources                  PopularSourcesConfig `json:"sources"`
	UpdatedAt                string               `json:"updated_at"`
}

// PopularRunRequest triggers an immediate popular chart evaluation run.
type PopularRunRequest struct {
	DryRun      *bool  `json:"dry_run,omitempty"`
	TriggerMode string `json:"trigger_mode,omitempty"`
}

// PopularRun represents one execution in popular_subscription_runs.
type PopularRun struct {
	ID                   int64         `json:"id"`
	TriggerMode          string        `json:"trigger_mode"`
	DryRun               bool          `json:"dry_run"`
	Status               string        `json:"status"` // running | completed | partial | failed
	FetchedCount         int           `json:"fetched_count"`
	AddedCount           int           `json:"added_count"`
	WouldAddCount        int           `json:"would_add_count"`
	SkippedLibraryCount  int           `json:"skipped_library_count"`
	SkippedExistingCount int           `json:"skipped_existing_count"`
	FilteredCount        int           `json:"filtered_count"`
	FailedCount          int           `json:"failed_count"`
	ErrorMessage         string        `json:"error_message,omitempty"`
	Warnings             []string      `json:"warnings,omitempty"`
	SourceKeys           []string      `json:"source_keys,omitempty"`
	SourceNames          []string      `json:"source_names,omitempty"`
	StartedAt            string        `json:"started_at"`
	FinishedAt           string        `json:"finished_at"`
	Items                []PopularItem `json:"items,omitempty"`
}

// PopularItem represents a single chart item decision in popular_subscription_items.
type PopularItem struct {
	ID             int64   `json:"id"`
	RunID          int64   `json:"run_id"`
	Source         string  `json:"source"`
	MediaType      string  `json:"media_type"`
	TMDBID         int64   `json:"tmdb_id"`
	Title          string  `json:"title"`
	Year           int     `json:"year"`
	Rating         float64 `json:"rating"`
	Season         int     `json:"season"`
	Decision       string  `json:"decision"` // added | would_add | skipped_in_library | skipped_existing | filtered | failed
	Reason         string  `json:"reason"`
	SubscriptionID *int64  `json:"subscription_id,omitempty"`
	CreatedAt      string  `json:"created_at"`
}

// MPImportPreviewRequest supports offline JSON parsing or live read-only MoviePilot query.
type MPImportPreviewRequest struct {
	Mode          string            `json:"mode,omitempty"` // json | api
	RawJSON       string            `json:"raw_json,omitempty"`
	Items         []json.RawMessage `json:"items,omitempty"`
	BaseURL       string            `json:"base_url,omitempty"`
	Token         string            `json:"token,omitempty"`
	UseConfigured bool              `json:"use_configured,omitempty"`
}

// MPPreviewItem is a normalized MoviePilot subscription preview row.
type MPPreviewItem struct {
	Key               string `json:"key"`
	MPID              int    `json:"mp_id,omitempty"`
	Title             string `json:"title"`
	OriginalTitle     string `json:"original_title,omitempty"`
	MediaType         string `json:"media_type"`
	TMDBID            int64  `json:"tmdb_id"`
	IMDBID            string `json:"imdb_id,omitempty"`
	Year              int    `json:"year"`
	Season             int    `json:"season"`
	StartEpisode       int    `json:"start_episode"`
	TotalEpisodes      int    `json:"total_episodes"`
	DownloadedEpisodes []int  `json:"downloaded_episodes,omitempty"`
	PosterPath         string `json:"poster_path,omitempty"`
	Overview          string `json:"overview,omitempty"`
	IncludeRegex      string `json:"include_regex,omitempty"`
	ExcludeRegex      string `json:"exclude_regex,omitempty"`
	SaveDirOverride   string `json:"save_dir_override,omitempty"`
	MPState           string `json:"mp_state,omitempty"`
	AlreadyInMediaHub bool   `json:"already_in_mediahub"`
	AlreadyInLibrary  bool   `json:"already_in_library"`
}

// MPImportPreviewResponse returns annotated MoviePilot preview items (never echoing tokens).
type MPImportPreviewResponse struct {
	Source               string          `json:"source"` // json | moviepilot_api
	BaseURL              string          `json:"base_url,omitempty"`
	Total                int             `json:"total"`
	AlreadyInMediaHubNum int             `json:"already_in_mediahub_count"`
	AlreadyInLibraryNum  int             `json:"already_in_library_count"`
	Warnings             []string        `json:"warnings,omitempty"`
	Items                []MPPreviewItem `json:"items"`
}

// MPImportExecuteRequest selectively imports chosen MP preview items.
type MPImportExecuteRequest struct {
	Items          []MPPreviewItem `json:"items"`
	RuleTemplateID *int64          `json:"rule_template_id,omitempty"`
	Enabled        *bool           `json:"enabled,omitempty"`
}

// MPImportExecuteResponse returns the selective batch import summary.
type MPImportExecuteResponse struct {
	Added   int                `json:"added"`
	Skipped int                `json:"skipped"`
	Failed  int                `json:"failed"`
	Items   []ImportItemResult `json:"items"`
}

func boolPtr(v bool) *bool { return &v }

// EffectiveSaveDirForMediaType returns the effective categorized 115 save directory.
func EffectiveSaveDirForMediaType(mediaType, override string) string {
	if s := strings.TrimSpace(override); s != "" {
		return s
	}
	if strings.EqualFold(strings.TrimSpace(mediaType), "tv") {
		return DefaultTVSaveDir
	}
	return DefaultMovieSaveDir
}

// DefaultPopularSourcesConfig returns an empty map; charts are loaded dynamically from FBZ.
func DefaultPopularSourcesConfig() PopularSourcesConfig {
	return PopularSourcesConfig{}
}

// WashConfig holds the singleton wash-upgrade strategy stored in subscription_wash_config.
type WashConfig struct {
	Enabled         bool   `json:"enabled"`
	Source          string `json:"source"`
	TargetQuality   string `json:"target_quality"`
	IntervalMinutes int    `json:"interval_minutes"`
	MaxPerRun       int    `json:"max_per_run"`
	UpdatedAt       string `json:"updated_at"`
}

// LibraryQuality reports inspected video quality of a movie or episode in Emby/FBZ.
type LibraryQuality struct {
	Exists        bool
	MinHeight     int
	MaxHeight     int
	IsRemux       bool
	Label         string
	Has1080p      bool
	Has1080pRemux bool // Max1080pTier >= WashTierRemux (3)
	Has1080pBest  bool // Max1080pTier >= WashTierBluRay (2)
	Max1080pTier  int
	Has4K         bool
	Has4KRemux    bool // Max4KTier >= WashTierRemux (3)
	Has4KBest     bool // Max4KTier >= WashTierBluRay (2)
	Max4KTier     int
}

// WashChannelOutcome reports a single channel (cloud or pt) wash attempt result.
type WashChannelOutcome struct {
	Matched        bool
	Washed         bool
	WouldWash      bool
	Skipped        bool
	Provider       string
	CandidateTitle string
	Message        string
}

// WashRunRequest triggers a manual or single-item wash run.
type WashRunRequest struct {
	SubscriptionID int64  `json:"subscription_id,omitempty"`
	SourceOverride string `json:"source_override,omitempty"`
	DryRun         bool   `json:"dry_run,omitempty"`
	automatic      bool
}

// WashItemResult describes the outcome for a single wash_pending subscription.
type WashItemResult struct {
	SubscriptionID int64  `json:"subscription_id"`
	Title          string `json:"title"`
	Action         string `json:"action"` // already_satisfied | would_wash | washed | skipped | no_match | error
	Provider       string `json:"provider,omitempty"`
	Source         string `json:"source,omitempty"`
	CandidateTitle string `json:"candidate_title,omitempty"`
	Message        string `json:"message,omitempty"`
}

// WashRunResult summarizes a wash execution run.
type WashRunResult struct {
	DryRun         bool             `json:"dry_run"`
	Source         string           `json:"source"`
	TargetQuality  string           `json:"target_quality"`
	Processed      int              `json:"processed"`
	WashedCount    int              `json:"washed_count"`
	WouldWashCount int              `json:"would_wash_count"`
	SatisfiedCount int              `json:"satisfied_count"`
	NoMatchCount   int              `json:"no_match_count"`
	SkippedCount   int              `json:"skipped_count"`
	ErrorCount     int              `json:"error_count"`
	Items          []WashItemResult `json:"items"`
}
