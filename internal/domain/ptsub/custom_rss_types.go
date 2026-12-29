package ptsub

import (
	"context"
	"encoding/json"
	"strings"
)

// Supported custom RSS task modes.
const (
	CustomRSSModeQualityWash     = "quality_wash"
	CustomRSSModeCustomSubscribe = "custom_subscribe"
)

// Supported custom RSS task actions.
const (
	CustomRSSActionDownload  = "download"
	CustomRSSActionSubscribe = "subscribe"
)

// Quality wash schema & algorithm version constants aligned with RssQualitySubscribe v1.2.0.
const (
	QualityScoreVersion       = 2
	PendingSchemaVersion      = 2
	DefaultCustomRSSCron      = "*/30 * * * *"
	DefaultHistoryLimit       = 300
	MinHistoryLimit           = 30
	DefaultPendingMaxCands    = 4
	DefaultPendingMaxItemKeys = 64
	DefaultPendingFallback    = 3
	DefaultQualityWashLabel   = "RSS择优洗版"
)

// Custom RSS record/history action constants.
const (
	CustomActionFirstDownload   = "first_download"
	CustomActionDownload        = "download"
	CustomActionSubscribe       = "subscribe"
	CustomActionUpgrade         = "upgrade"
	CustomActionDeferred        = "deferred"
	CustomActionSkipExists      = "skip_exists"
	CustomActionSkipLower       = "skip_lower"
	CustomActionSkipPolicy      = "skip_policy"
	CustomActionSkipPriorSeason = "skip_prior_season"
	CustomActionSkipDuplicate   = "skip_duplicate"
	CustomActionHit             = "hit"
	CustomActionHitGrouped      = "hit_grouped"
)

// RecognizedSeason holds TMDB season metadata used for year-season normalization (e.g. S2025 -> S01).
type RecognizedSeason struct {
	SeasonNumber int    `json:"season_number"`
	Name         string `json:"name,omitempty"`
	AirDate      string `json:"air_date,omitempty"`
	EpisodeCount int    `json:"episode_count,omitempty"`
}

// RecognizedMedia is the normalized metadata returned by MediaRecognizer (TMDB).
type RecognizedMedia struct {
	TMDBID          int64              `json:"tmdb_id"`
	MediaType       string             `json:"media_type"` // movie | tv
	Title           string             `json:"title"`
	OriginalTitle   string             `json:"original_title,omitempty"`
	Year            int                `json:"year,omitempty"`
	PosterPath      string             `json:"poster_path,omitempty"`
	Overview        string             `json:"overview,omitempty"`
	NumberOfSeasons int                `json:"number_of_seasons,omitempty"`
	Seasons         []RecognizedSeason `json:"seasons,omitempty"`
}

// MediaRecognizer resolves parsed release metadata against TMDB.
type MediaRecognizer interface {
	RecognizeMedia(ctx context.Context, title, mediaType string, year int) (*RecognizedMedia, error)
}

// LibraryMediaFile represents a media file or STRM entry discovered in FBZ/Emby.
type LibraryMediaFile struct {
	Path      string `json:"path,omitempty"`
	Name      string `json:"name,omitempty"`
	Label     string `json:"label,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	IsSTRM    bool   `json:"is_strm,omitempty"`
	Season    int    `json:"season,omitempty"`
	Episode   int    `json:"episode,omitempty"`
}

// LibraryInventory summarizes existing library files and TV season/episode counts for one TMDB media.
type LibraryInventory struct {
	Exists         bool               `json:"exists"`
	Title          string             `json:"title,omitempty"`
	Files          []LibraryMediaFile `json:"files,omitempty"`
	SeasonEpisodes map[int][]int      `json:"season_episodes,omitempty"`
}

// LibraryBaselineInspector queries FBZ/Emby for existing files & season/episode coverage.
type LibraryBaselineInspector interface {
	InspectLibraryMedia(ctx context.Context, mediaType string, tmdbID int64) (*LibraryInventory, error)
}

// CustomRSSNotifier sends notifications for quality_wash and custom_subscribe events.
type CustomRSSNotifier interface {
	SendCustomRSSNotice(ctx context.Context, title, body string, downloaded bool) error
}

// QualityWashPolicy holds all configurable RssQualitySubscribe v1.2.0 switches and limits.
type QualityWashPolicy struct {
	MinUpgradeDelta       int    `json:"min_upgrade_delta"`
	SkipExists            bool   `json:"skip_exists"`
	WaitNextHit           bool   `json:"wait_next_hit"`
	SameReleaseFallback   bool   `json:"same_release_fallback"`
	MovieDualVersion      bool   `json:"movie_dual_version"`
	RejectSub1080p        bool   `json:"reject_sub_1080p"`
	ProtectRemux          bool   `json:"protect_remux"`
	StrictNoDowngrade     bool   `json:"strict_no_downgrade"`
	StrictWashPolicy      bool   `json:"strict_wash_policy"`
	AllowSingleISO        bool   `json:"allow_single_iso,omitempty"` // default false (1:1 MP !BLU); set true to allow single-file .iso
	HistoryLimit          int    `json:"history_limit"`
	PriorSeasonGate       bool   `json:"prior_season_gate"`
	PendingFallbackRounds int    `json:"pending_fallback_rounds"`
	PendingMaxCandidates  int    `json:"pending_max_candidates"`
	PendingMaxItemKeys    int    `json:"pending_max_item_keys"`
	Label                 string `json:"label"`
}

// DefaultQualityWashPolicy returns the default RssQualitySubscribe v1.2.0 policy.
func DefaultQualityWashPolicy() QualityWashPolicy {
	return QualityWashPolicy{
		MinUpgradeDelta:       1,
		SkipExists:            true,
		WaitNextHit:           true,
		SameReleaseFallback:   true,
		MovieDualVersion:      true,
		RejectSub1080p:        true,
		ProtectRemux:          true,
		StrictNoDowngrade:     true,
		StrictWashPolicy:      true,
		AllowSingleISO:        false,
		HistoryLimit:          DefaultHistoryLimit,
		PriorSeasonGate:       true,
		PendingFallbackRounds: DefaultPendingFallback,
		PendingMaxCandidates:  DefaultPendingMaxCands,
		PendingMaxItemKeys:    DefaultPendingMaxItemKeys,
		Label:                 DefaultQualityWashLabel,
	}
}

// Normalized clamps policy numeric thresholds to safe bounds.
func (p QualityWashPolicy) Normalized() QualityWashPolicy {
	if p.MinUpgradeDelta < 1 {
		p.MinUpgradeDelta = 1
	}
	if p.HistoryLimit < MinHistoryLimit {
		p.HistoryLimit = MinHistoryLimit
	}
	if p.PendingFallbackRounds < 2 {
		p.PendingFallbackRounds = DefaultPendingFallback
	}
	if p.PendingMaxCandidates < 1 {
		p.PendingMaxCandidates = DefaultPendingMaxCands
	}
	if p.PendingMaxCandidates > 20 {
		p.PendingMaxCandidates = 20
	}
	if p.PendingMaxItemKeys < 8 {
		p.PendingMaxItemKeys = DefaultPendingMaxItemKeys
	}
	if p.PendingMaxItemKeys > 256 {
		p.PendingMaxItemKeys = 256
	}
	p.Label = strings.TrimSpace(p.Label)
	if p.Label == "" {
		p.Label = DefaultQualityWashLabel
	}
	return p
}

// ParseQualityWashPolicy merges JSON into DefaultQualityWashPolicy so omitted fields keep safe defaults.
func ParseQualityWashPolicy(raw string) QualityWashPolicy {
	def := DefaultQualityWashPolicy()
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return def
	}
	var merged QualityWashPolicy = def
	if err := json.Unmarshal([]byte(trimmed), &merged); err != nil {
		return def
	}
	return merged.Normalized()
}

// CustomRSSTask is the internal persisted representation (RSSURLs decrypted, never serialized directly).
type CustomRSSTask struct {
	ID                  int64             `json:"id"`
	Name                string            `json:"name"`
	Mode                string            `json:"mode"`
	Enabled             bool              `json:"enabled"`
	CronExpr            string            `json:"cron_expr"`
	RSSURLs             []string          `json:"-"`
	RSSURLCount         int               `json:"rss_url_count"`
	RSSURLsMasked       string            `json:"rss_urls_masked"`
	SiteID              *int64            `json:"site_id,omitempty"`
	IncludeRegex        string            `json:"include_regex"`
	ExcludeRegex        string            `json:"exclude_regex"`
	SizeRange           string            `json:"size_range"`
	UseProxy            bool              `json:"use_proxy"`
	NotifyEnabled       bool              `json:"notify_enabled"`
	UseFilter           bool              `json:"use_filter"`
	Action              string            `json:"action"`
	ClientID            *int64            `json:"client_id,omitempty"`
	SavePath            string            `json:"save_path"`
	Category            string            `json:"category"`
	Policy              QualityWashPolicy `json:"policy"`
	LastRunAt           string            `json:"last_run_at"`
	LastStatus          string            `json:"last_status"`
	LastMessage         string            `json:"last_message"`
	LastDownloadedCount int               `json:"last_downloaded_count"`
	LastSkippedCount    int               `json:"last_skipped_count"`
	LastMediaGroups     int               `json:"last_media_groups"`
	CreatedAt           string            `json:"created_at"`
	UpdatedAt           string            `json:"updated_at"`

	rawRSSURLsEnc     string
	rssURLsDecryptErr bool
}

// CustomRSSTaskView is the strictly redacted API representation returned to clients.
type CustomRSSTaskView struct {
	ID                  int64             `json:"id"`
	Name                string            `json:"name"`
	Mode                string            `json:"mode"`
	Enabled             bool              `json:"enabled"`
	CronExpr            string            `json:"cron_expr"`
	HasRSSURLs          bool              `json:"has_rss_urls"`
	RSSURLCount         int               `json:"rss_url_count"`
	RSSURLsMasked       string            `json:"rss_urls_masked"`
	RSSDomains          []string          `json:"rss_domains"`
	SiteID              *int64            `json:"site_id,omitempty"`
	IncludeRegex        string            `json:"include_regex"`
	ExcludeRegex        string            `json:"exclude_regex"`
	SizeRange           string            `json:"size_range"`
	UseProxy            bool              `json:"use_proxy"`
	NotifyEnabled       bool              `json:"notify_enabled"`
	UseFilter           bool              `json:"use_filter"`
	Action              string            `json:"action"`
	ClientID            *int64            `json:"client_id,omitempty"`
	SavePath            string            `json:"save_path"`
	Category            string            `json:"category"`
	Policy              QualityWashPolicy `json:"policy"`
	LastRunAt           string            `json:"last_run_at"`
	LastStatus          string            `json:"last_status"`
	LastMessage         string            `json:"last_message"`
	LastDownloadedCount int               `json:"last_downloaded_count"`
	LastSkippedCount    int               `json:"last_skipped_count"`
	LastMediaGroups     int               `json:"last_media_groups"`
	RecordCount         int               `json:"record_count"`
	PendingCount        int               `json:"pending_count"`
	HistoryCount        int               `json:"history_count"`
	CreatedAt           string            `json:"created_at"`
	UpdatedAt           string            `json:"updated_at"`
}

// ToView returns a strictly redacted CustomRSSTaskView with no plaintext URLs or passkeys.
func (t CustomRSSTask) ToView(recordCount, pendingCount, historyCount int) CustomRSSTaskView {
	hasURLs := len(t.RSSURLs) > 0 || strings.TrimSpace(t.rawRSSURLsEnc) != "" || t.RSSURLCount > 0
	masked := t.RSSURLsMasked
	if masked == "" && len(t.RSSURLs) > 0 {
		masked = maskMultiRSSURLs(t.RSSURLs)
	}
	if masked == "" && hasURLs {
		masked = "****"
	}
	domains := extractDomainsFromMaskedURLs(masked)
	count := t.RSSURLCount
	if count == 0 && len(t.RSSURLs) > 0 {
		count = len(t.RSSURLs)
	}
	return CustomRSSTaskView{
		ID:                  t.ID,
		Name:                t.Name,
		Mode:                t.Mode,
		Enabled:             t.Enabled,
		CronExpr:            t.CronExpr,
		HasRSSURLs:          hasURLs,
		RSSURLCount:         count,
		RSSURLsMasked:       masked,
		RSSDomains:          domains,
		SiteID:              t.SiteID,
		IncludeRegex:        t.IncludeRegex,
		ExcludeRegex:        t.ExcludeRegex,
		SizeRange:           t.SizeRange,
		UseProxy:            t.UseProxy,
		NotifyEnabled:       t.NotifyEnabled,
		UseFilter:           t.UseFilter,
		Action:              t.Action,
		ClientID:            t.ClientID,
		SavePath:            t.SavePath,
		Category:            t.Category,
		Policy:              t.Policy.Normalized(),
		LastRunAt:           t.LastRunAt,
		LastStatus:          t.LastStatus,
		LastMessage:         t.LastMessage,
		LastDownloadedCount: t.LastDownloadedCount,
		LastSkippedCount:    t.LastSkippedCount,
		LastMediaGroups:     t.LastMediaGroups,
		RecordCount:         recordCount,
		PendingCount:        pendingCount,
		HistoryCount:        historyCount,
		CreatedAt:           t.CreatedAt,
		UpdatedAt:           t.UpdatedAt,
	}
}

// CustomRSSTaskUpsertRequest creates or updates a custom RSS task.
// Leaving rss_urls empty on update preserves existing encrypted RSS URLs unless clear_rss_urls is true.
type CustomRSSTaskUpsertRequest struct {
	Name          string             `json:"name"`
	Mode          string             `json:"mode"`
	Enabled       *bool              `json:"enabled"`
	CronExpr      *string            `json:"cron_expr"`
	RSSURLs       *string            `json:"rss_urls"`
	ClearRSSURLs  bool               `json:"clear_rss_urls"`
	SiteID        OptionalInt64      `json:"site_id"`
	IncludeRegex  *string            `json:"include_regex"`
	ExcludeRegex  *string            `json:"exclude_regex"`
	SizeRange     *string            `json:"size_range"`
	UseProxy      *bool              `json:"use_proxy"`
	NotifyEnabled *bool              `json:"notify_enabled"`
	UseFilter     *bool              `json:"use_filter"`
	Action        *string            `json:"action"`
	ClientID      OptionalInt64      `json:"client_id"`
	SavePath      *string            `json:"save_path"`
	Category      *string            `json:"category"`
	Policy        *QualityWashPolicy `json:"policy"`
}

// PendingCandidateSnapshot stores a JSON-serializable candidate inside pending_json.
// Sensitive download/link URLs are encrypted or stripped when exported via API views.
type PendingCandidateSnapshot struct {
	ItemKey             string `json:"item_key"`
	ReleaseKey          string `json:"release_key"`
	TorrentTitle        string `json:"torrent_title"`
	Description         string `json:"description,omitempty"`
	Enclosure           string `json:"enclosure,omitempty"`
	Link                string `json:"link,omitempty"`
	Priority            int    `json:"priority"`
	UpgradePriority     int    `json:"upgrade_priority"`
	QualityScoreVersion int    `json:"quality_score_version,omitempty"`
	SizeBytes           int64  `json:"size,omitempty"`
	PubDate             string `json:"pubdate,omitempty"`
	Seeders             int    `json:"seeders,omitempty"`
	FilterMatched       bool   `json:"filter_matched,omitempty"`
	UpgradeOverride     bool   `json:"upgrade_override,omitempty"`
	FirstSeen           string `json:"first_seen,omitempty"`
	LastSeen            string `json:"last_seen,omitempty"`
}

// SanitizedForAPI masks passkeys/tokens from Enclosure and Link before API serialization.
func (s PendingCandidateSnapshot) SanitizedForAPI() PendingCandidateSnapshot {
	out := s
	if out.Enclosure != "" {
		out.Enclosure = maskRSSURL(out.Enclosure)
	}
	if out.Link != "" {
		out.Link = maskRSSURL(out.Link)
	}
	return out
}

// PendingPool tracks deferred first-hit candidates awaiting a second distinct release
// or Nth same-release fallback round (schema_version=2).
type PendingPool struct {
	SchemaVersion     int                        `json:"schema_version"`
	MediaKey          string                     `json:"media_key"`
	State             string                     `json:"state"` // waiting | ready
	Missed            int                        `json:"missed"`
	SeenItemKeys      []string                   `json:"seen_item_keys"`
	InitialReleaseKey string                     `json:"initial_release_key,omitempty"`
	FirstSeen         string                     `json:"first_seen,omitempty"`
	UpdatedAt         string                     `json:"updated_at,omitempty"`
	Candidates        []PendingCandidateSnapshot `json:"candidates"`
}

// SanitizedForAPI masks credentials on all pending candidate snapshots.
func (p *PendingPool) SanitizedForAPI() *PendingPool {
	if p == nil {
		return nil
	}
	cp := *p
	cp.SeenItemKeys = append([]string(nil), p.SeenItemKeys...)
	cp.Candidates = make([]PendingCandidateSnapshot, 0, len(p.Candidates))
	for _, c := range p.Candidates {
		cp.Candidates = append(cp.Candidates, c.SanitizedForAPI())
	}
	return &cp
}

// CustomRSSRecord represents a persisted row in pt_custom_rss_records.
type CustomRSSRecord struct {
	TaskID              int64          `json:"task_id"`
	MediaKey            string         `json:"media_key"`
	Title               string         `json:"title"`
	TMDBID              int64          `json:"tmdb_id"`
	MediaType           string         `json:"media_type"`
	Season              int            `json:"season"`
	Slot                string         `json:"slot"`
	QualityScoreVersion int            `json:"quality_score_version"`
	BestPriority        int            `json:"best_priority"`
	BestUpgradePriority int            `json:"best_upgrade_priority"`
	BestTorrentTitle    string         `json:"best_torrent_title"`
	BestSizeBytes       int64          `json:"best_size_bytes"`
	LastAction          string         `json:"last_action"`
	Pending             *PendingPool   `json:"pending,omitempty"`
	Extra               map[string]any `json:"extra,omitempty"`
	HitCount            int            `json:"hit_count"`
	DownloadCount       int            `json:"download_count"`
	LastReason          string         `json:"last_reason,omitempty"`
	ShortQuality        string         `json:"short_quality,omitempty"`
	UpdatedAt           string         `json:"updated_at"`
}

// SanitizedForAPI redacts any passkey/URL in pending snapshots or extra record metadata.
func (r CustomRSSRecord) SanitizedForAPI() CustomRSSRecord {
	out := r
	out.Pending = r.Pending.SanitizedForAPI()
	if out.ShortQuality == "" && out.BestTorrentTitle != "" {
		out.ShortQuality = ShortQualityLabel(out.BestTorrentTitle, out.BestSizeBytes)
	}
	if len(r.Extra) > 0 {
		clean := make(map[string]any, len(r.Extra))
		for k, v := range r.Extra {
			lk := strings.ToLower(k)
			if lk == "best_enclosure" || lk == "enclosure" || lk == "link" {
				if s, ok := v.(string); ok && s != "" {
					clean[k] = maskRSSURL(s)
					continue
				}
			}
			clean[k] = v
		}
		out.Extra = clean
	}
	return out
}

// CustomRSSHistoryItem represents a row in pt_custom_rss_history.
type CustomRSSHistoryItem struct {
	ID           int64  `json:"id"`
	TaskID       int64  `json:"task_id"`
	ItemKey      string `json:"item_key"`
	MediaKey     string `json:"media_key"`
	Title        string `json:"title"`
	TorrentTitle string `json:"torrent_title"`
	MediaType    string `json:"media_type"`
	Year         int    `json:"year"`
	Season       int    `json:"season"`
	TMDBID       int64  `json:"tmdb_id"`
	Action       string `json:"action"`
	Priority     int    `json:"priority"`
	Message      string `json:"message"`
	DryRun       bool   `json:"dry_run"`
	CreatedAt    string `json:"created_at"`
}

// CustomRSSRunRequest triggers a manual or dry-run execution of a custom RSS task.
type CustomRSSRunRequest struct {
	DryRun      *bool  `json:"dry_run,omitempty"`
	TriggerMode string `json:"trigger_mode,omitempty"`
}

// CustomRSSDecision describes the decision for one RSS item / media group during a run.
type CustomRSSDecision struct {
	MediaKey        string `json:"media_key"`
	Title           string `json:"title"`
	TorrentTitle    string `json:"torrent_title"`
	Action          string `json:"action"`
	Priority        int    `json:"priority"`
	UpgradePriority int    `json:"upgrade_priority"`
	ShortQuality    string `json:"short_quality,omitempty"`
	Message         string `json:"message"`
	Downloaded      bool   `json:"downloaded"`
	Subscribed      bool   `json:"subscribed,omitempty"`
	DryRun          bool   `json:"dry_run"`
}

// CustomRSSRunResult summarizes one execution of a custom RSS task.
type CustomRSSRunResult struct {
	TaskID          int64               `json:"task_id"`
	TaskName        string              `json:"task_name"`
	Mode            string              `json:"mode"`
	TriggerMode     string              `json:"trigger_mode"`
	DryRun          bool                `json:"dry_run"`
	FeedsPolled     int                 `json:"feeds_polled"`
	ItemsFetched    int                 `json:"items_fetched"`
	MediaGroups     int                 `json:"media_groups"`
	DownloadedCount int                 `json:"downloaded_count"`
	SubscribedCount int                 `json:"subscribed_count"`
	DeferredCount   int                 `json:"deferred_count"`
	SkippedCount    int                 `json:"skipped_count"`
	FailedCount     int                 `json:"failed_count"`
	FeedErrors      []string            `json:"feed_errors,omitempty"`
	Decisions       []CustomRSSDecision `json:"decisions"`
	StartedAt       string              `json:"started_at"`
	FinishedAt      string              `json:"finished_at"`
}

// CustomRSSImportMPStateRequest accepts MoviePilot plugindata records & history JSON.
type CustomRSSImportMPStateRequest struct {
	Records map[string]json.RawMessage `json:"records,omitempty"`
	History []json.RawMessage          `json:"history,omitempty"`
}

// CustomRSSImportMPStateResult summarizes imported vs skipped MP state rows.
type CustomRSSImportMPStateResult struct {
	TaskID          int64 `json:"task_id"`
	RecordsImported int   `json:"records_imported"`
	RecordsSkipped  int   `json:"records_skipped"`
	HistoryImported int   `json:"history_imported"`
	HistorySkipped  int   `json:"history_skipped"`
}

// CustomRSSRecordsFilter filters GET /rss-tasks/{id}/records.
type CustomRSSRecordsFilter struct {
	PendingOnly bool
	Query       string
	Limit       int
}

// CustomRSSHistoryFilter filters GET /rss-tasks/{id}/history.
type CustomRSSHistoryFilter struct {
	Action   string
	DryRun   *bool
	Page     int
	PageSize int
}

// CustomRSSHistoryResult holds paginated history rows for a custom RSS task.
type CustomRSSHistoryResult struct {
	Items    []CustomRSSHistoryItem `json:"items"`
	Total    int                    `json:"total"`
	Page     int                    `json:"page"`
	PageSize int                    `json:"page_size"`
}
