package ptsub

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// DomainName identifies the native PT subscription engine slice.
const DomainName = "ptsub"

// Safe production defaults aligned with qBittorrent 115 upload pipeline
// (/media/待上传/ -> CD2 single queue -> 115 -> FBZ realtime organizer).
const (
	DefaultSavePath    = "/media/待上传/"
	DefaultCategory    = "115"
	DefaultRSSInterval = 15
	DefaultMaxPushTick = 10
	MaxTorrentBytes    = 20 << 20 // 20 MiB safety limit for downloaded .torrent files
)

// Supported PT site adapter types.
const (
	AdapterRSSGeneric = "rss_generic"
	AdapterNexusPHP   = "nexusphp"
	AdapterMTeamV2    = "mteam_v2"
	AdapterTorznab    = "torznab"
)

// Dispatch history statuses.
const (
	StatusWouldPush        = "would_push"
	StatusPushed           = "pushed"
	StatusSkippedDuplicate = "skipped_duplicate"
	StatusSkippedInLibrary = "skipped_in_library"
	StatusSkippedCloud     = "skipped_cloud"
	StatusFailed           = "failed"
)

var (
	ErrNotFound              = errors.New("ptsub: record not found")
	ErrDuplicate             = errors.New("ptsub: duplicate record")
	ErrInvalidArgument       = errors.New("ptsub: invalid argument")
	ErrEncryptionKeyRequired = errors.New("ptsub: encryption key is required to persist site credentials")
	ErrRSSRunInProgress      = errors.New("ptsub: RSS run already in progress")
	ErrAntiBotBlocked        = errors.New("ptsub: 站点触发反爬/Cloudflare 验证拦截")
	ErrSiteAuthRequired      = errors.New("ptsub: 站点返回登录页，Cookie 或 API Key 可能已失效")
)

// FlexInt64 unmarshals JSON numbers or numeric strings into int64.
type FlexInt64 int64

func (f *FlexInt64) UnmarshalJSON(data []byte) error {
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
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			*f = FlexInt64(n)
			return nil
		}
		fl, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return err
		}
		*f = FlexInt64(int64(fl))
		return nil
	}
	var fl float64
	if err := json.Unmarshal(data, &fl); err != nil {
		return err
	}
	*f = FlexInt64(int64(fl))
	return nil
}

// FlexFloat64 unmarshals JSON numbers or numeric strings into float64.
type FlexFloat64 float64

func (f *FlexFloat64) UnmarshalJSON(data []byte) error {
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
		s = strings.TrimSpace(strings.TrimSuffix(s, "%"))
		if s == "" || strings.EqualFold(s, "inf") || s == "∞" {
			*f = 0
			return nil
		}
		fl, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil
		}
		*f = FlexFloat64(fl)
		return nil
	}
	var fl float64
	if err := json.Unmarshal(data, &fl); err != nil {
		return err
	}
	*f = FlexFloat64(fl)
	return nil
}

// FlexBool unmarshals JSON booleans, integers (0/1), or "true"/"false" strings.
type FlexBool bool

func (f *FlexBool) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = false
		return nil
	}
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		*f = FlexBool(b)
		return nil
	}
	var n int
	if err := json.Unmarshal(data, &n); err == nil {
		*f = FlexBool(n != 0)
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "1", "true", "yes", "on":
			*f = true
		default:
			*f = false
		}
		return nil
	}
	return nil
}

// DownloadClientInfo holds internal downloader configuration (Password is never JSON-serialized).
type DownloadClientInfo struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	ClientType      string `json:"client_type"`
	BaseURL         string `json:"base_url"`
	Username        string `json:"username,omitempty"`
	Password        string `json:"-"`
	Enabled         bool   `json:"enabled"`
	IsDefault       bool   `json:"is_default"`
	VerifyTLS       bool   `json:"verify_tls"`
	DefaultCategory string `json:"default_category,omitempty"`
}

// EngineConfig represents the singleton pt_engine_config table.
type EngineConfig struct {
	RSSEnabled         bool   `json:"rss_enabled"`
	RSSIntervalMinutes int    `json:"rss_interval_minutes"`
	DryRunDefault      bool   `json:"dry_run_default"`
	DefaultClientID    *int64 `json:"default_client_id"`
	DefaultSavePath    string `json:"default_save_path"`
	DefaultCategory    string `json:"default_category"`
	PreferFreeOnly     bool   `json:"prefer_free_only"`
	MaxPushPerTick     int    `json:"max_push_per_tick"`
	SkipInLibrary      bool   `json:"skip_in_library"`
	CloudFirstEnabled  bool   `json:"cloud_first_enabled"`
	UpdatedAt          string `json:"updated_at"`
}

// EngineConfigView augments EngineConfig with available download_clients for UI dropdowns.
type EngineConfigView struct {
	EngineConfig
	DownloadClients []DownloadClientInfo `json:"download_clients"`
}

// OptionalInt64 distinguishes an omitted JSON field from an explicit null or integer value.
type OptionalInt64 struct {
	Set   bool
	Value *int64
}

func (o *OptionalInt64) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		o.Value = nil
		return nil
	}
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if v <= 0 {
		o.Value = nil
		return nil
	}
	o.Value = &v
	return nil
}

// EngineConfigUpdateRequest supports true partial updates on PUT /pt/config.
// Omitted fields preserve their currently persisted values.
type EngineConfigUpdateRequest struct {
	RSSEnabled         *bool         `json:"rss_enabled"`
	RSSIntervalMinutes *int          `json:"rss_interval_minutes"`
	DryRunDefault      *bool         `json:"dry_run_default"`
	DefaultClientID    OptionalInt64 `json:"default_client_id"`
	DefaultSavePath    *string       `json:"default_save_path"`
	DefaultCategory    *string       `json:"default_category"`
	PreferFreeOnly     *bool         `json:"prefer_free_only"`
	MaxPushPerTick     *int          `json:"max_push_per_tick"`
	SkipInLibrary      *bool         `json:"skip_in_library"`
	CloudFirstEnabled  *bool         `json:"cloud_first_enabled"`
}

// PTSite represents an internal pt_sites row with decrypted credentials (never serialized directly).
type PTSite struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Domain        string `json:"domain"`
	SiteURL       string `json:"site_url"`
	AdapterType   string `json:"adapter_type"`
	RSSURL        string `json:"-"`
	Cookie        string `json:"-"`
	APIKey        string `json:"-"`
	UserAgent     string `json:"user_agent"`
	ProxyEnabled  bool   `json:"proxy_enabled"`
	RSSEnabled    bool   `json:"rss_enabled"`
	SearchEnabled bool   `json:"search_enabled"`
	Priority      int    `json:"priority"`
	Enabled       bool   `json:"enabled"`
	MPSiteID      *int64 `json:"mp_site_id"`
	LastRSSAt     string `json:"last_rss_at"`
	LastRSSStatus string `json:"last_rss_status"`
	LastRSSError  string `json:"last_rss_error"`
	LastRSSCount  int    `json:"last_rss_count"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`

	// Unexported raw ciphertext and decrypt-failure flags preserved across partial updates.
	rawRSSURLEnc     string
	rawCookieEnc     string
	rawAPIKeyEnc     string
	rssURLDecryptErr bool
	cookieDecryptErr bool
	apiKeyDecryptErr bool
}

// PTSiteStatsView holds merged read-only MoviePilot userdata metrics for a PT site.
type PTSiteStatsView struct {
	HasData          bool    `json:"has_data"`
	UploadBytes      int64   `json:"upload_bytes"`
	DownloadBytes    int64   `json:"download_bytes"`
	Ratio            float64 `json:"ratio"`
	RatioInfinite    bool    `json:"ratio_infinite"`
	Bonus            float64 `json:"bonus"`
	Seeding          int     `json:"seeding"`
	SeedingSizeBytes int64   `json:"seeding_size_bytes"`
	Leeching         int     `json:"leeching"`
	MessageUnread    int     `json:"message_unread"`
	Username         string  `json:"username"`
	UserLevel        string  `json:"user_level"`
	JoinAt           string  `json:"join_at"`
	UpdatedAtRemote  string  `json:"updated_at_remote"`
	SyncedAt         string  `json:"synced_at"`
	Error            string  `json:"error"`
}

// PTSiteListSummary aggregates fleet-wide metrics for GET /api/subscription-center/pt/sites.
type PTSiteListSummary struct {
	TotalSites            int    `json:"total_sites"`
	EnabledSites          int    `json:"enabled_sites"`
	DisabledSites         int    `json:"disabled_sites"`
	ProxySites            int    `json:"proxy_sites"`
	TotalUploadBytes      int64  `json:"total_upload_bytes"`
	TotalDownloadBytes    int64  `json:"total_download_bytes"`
	TotalSeeding          int    `json:"total_seeding"`
	TotalSeedingSizeBytes int64  `json:"total_seeding_size_bytes"`
	LastSyncedAt          string `json:"last_synced_at"`
}

// PTSiteIcon represents a validated raster site icon stored in pt_site_icons.
type PTSiteIcon struct {
	Domain    string
	MPSiteID  int64
	MIME      string
	Data      []byte
	SHA256    string
	UpdatedAt string
}

// PTSiteIconMeta holds icon metadata without the binary payload for fast listing.
type PTSiteIconMeta struct {
	Domain    string
	MPSiteID  int64
	MIME      string
	SHA256    string
	UpdatedAt string
}

// PTSiteView is the redacted API response representation of a PT site.
// Plaintext rss_url (passkey), cookie, and api_key are NEVER included.
type PTSiteView struct {
	ID            int64           `json:"id"`
	Name          string          `json:"name"`
	Domain        string          `json:"domain"`
	SiteURL       string          `json:"site_url"`
	AdapterType   string          `json:"adapter_type"`
	HasRSSURL     bool            `json:"has_rss_url"`
	HasCookie     bool            `json:"has_cookie"`
	HasAPIKey     bool            `json:"has_api_key"`
	RSSURLMasked  string          `json:"rss_url_masked"`
	CookieMasked  string          `json:"cookie_masked"`
	APIKeyMasked  string          `json:"api_key_masked"`
	UserAgent     string          `json:"user_agent"`
	ProxyEnabled  bool            `json:"proxy_enabled"`
	RSSEnabled    bool            `json:"rss_enabled"`
	SearchEnabled bool            `json:"search_enabled"`
	Priority      int             `json:"priority"`
	Enabled       bool            `json:"enabled"`
	MPSiteID      *int64          `json:"mp_site_id,omitempty"`
	LastRSSAt     string          `json:"last_rss_at"`
	LastRSSStatus string          `json:"last_rss_status"`
	LastRSSError  string          `json:"last_rss_error"`
	LastRSSCount  int             `json:"last_rss_count"`
	HasIcon       bool            `json:"has_icon"`
	IconURL       string          `json:"icon_url"`
	Stats         PTSiteStatsView `json:"stats"`
	CreatedAt     string          `json:"created_at"`
	UpdatedAt     string          `json:"updated_at"`
}

// ToView converts an internal PTSite into a strictly redacted PTSiteView.
func (s PTSite) ToView() PTSiteView {
	hasRSS := strings.TrimSpace(s.RSSURL) != "" || strings.TrimSpace(s.rawRSSURLEnc) != ""
	hasCookie := strings.TrimSpace(s.Cookie) != "" || strings.TrimSpace(s.rawCookieEnc) != ""
	hasAPIKey := strings.TrimSpace(s.APIKey) != "" || strings.TrimSpace(s.rawAPIKeyEnc) != ""

	rssMasked := maskRSSURL(s.RSSURL)
	if rssMasked == "" && hasRSS {
		rssMasked = "****"
	}
	cookieMasked := maskSecret(s.Cookie)
	if cookieMasked == "" && hasCookie {
		cookieMasked = "****"
	}
	apiKeyMasked := maskSecret(s.APIKey)
	if apiKeyMasked == "" && hasAPIKey {
		apiKeyMasked = "****"
	}

	return PTSiteView{
		ID:            s.ID,
		Name:          s.Name,
		Domain:        s.Domain,
		SiteURL:       s.SiteURL,
		AdapterType:   s.AdapterType,
		HasRSSURL:     hasRSS,
		HasCookie:     hasCookie,
		HasAPIKey:     hasAPIKey,
		RSSURLMasked:  rssMasked,
		CookieMasked:  cookieMasked,
		APIKeyMasked:  apiKeyMasked,
		UserAgent:     s.UserAgent,
		ProxyEnabled:  s.ProxyEnabled,
		RSSEnabled:    s.RSSEnabled,
		SearchEnabled: s.SearchEnabled,
		Priority:      s.Priority,
		Enabled:       s.Enabled,
		MPSiteID:      s.MPSiteID,
		LastRSSAt:     s.LastRSSAt,
		LastRSSStatus: s.LastRSSStatus,
		LastRSSError:  s.LastRSSError,
		LastRSSCount:  s.LastRSSCount,
		CreatedAt:     s.CreatedAt,
		UpdatedAt:     s.UpdatedAt,
	}
}

// PTSiteUpsertRequest creates or updates a PT site.
// Leaving secret fields empty on update preserves the stored encrypted secret unless Clear* is true.
type PTSiteUpsertRequest struct {
	Name          string `json:"name"`
	Domain        string `json:"domain"`
	SiteURL       string `json:"site_url"`
	AdapterType   string `json:"adapter_type"`
	RSSURL        string `json:"rss_url"`
	Cookie        string `json:"cookie"`
	APIKey        string `json:"api_key"`
	ClearRSSURL   bool   `json:"clear_rss_url"`
	ClearCookie   bool   `json:"clear_cookie"`
	ClearAPIKey   bool   `json:"clear_api_key"`
	UserAgent     string `json:"user_agent"`
	ProxyEnabled  *bool  `json:"proxy_enabled"`
	RSSEnabled    *bool  `json:"rss_enabled"`
	SearchEnabled *bool  `json:"search_enabled"`
	Priority      *int   `json:"priority"`
	Enabled       *bool  `json:"enabled"`
	MPSiteID      *int64 `json:"mp_site_id"`
}

// PTSiteSnapshot represents a read-only MoviePilot site userdata snapshot in pt_site_snapshots.
type PTSiteSnapshot struct {
	ID               int64   `json:"id"`
	MPSiteID         int64   `json:"mp_site_id"`
	Name             string  `json:"name"`
	Domain           string  `json:"domain"`
	SiteURL          string  `json:"site_url"`
	Enabled          bool    `json:"enabled"`
	Username         string  `json:"username"`
	UserLevel        string  `json:"user_level"`
	UploadBytes      int64   `json:"upload_bytes"`
	DownloadBytes    int64   `json:"download_bytes"`
	Ratio            float64 `json:"ratio"`
	RatioInfinite    bool    `json:"ratio_infinite"`
	Bonus            float64 `json:"bonus"`
	Seeding          int     `json:"seeding"`
	SeedingSizeBytes int64   `json:"seeding_size_bytes"`
	Leeching         int     `json:"leeching"`
	MessageUnread    int     `json:"message_unread"`
	JoinAt           string  `json:"join_at"`
	UpdatedAtRemote  string  `json:"updated_at_remote"`
	HasData          bool    `json:"has_data"`
	Error            string  `json:"error"`
	SyncedAt         string  `json:"synced_at"`
}

// TorrentCandidate is a normalized torrent entry from RSS or cross-site search.
// DownloadURL is kept internal for server-side fetching unless explicitly safe/sanitized.
type TorrentCandidate struct {
	SiteID                   int64    `json:"site_id"`
	SiteName                 string   `json:"site_name"`
	SiteDomain               string   `json:"site_domain,omitempty"`
	AdapterType              string   `json:"adapter_type,omitempty"`
	TorrentID                string   `json:"torrent_id,omitempty"`
	Title                    string   `json:"title"`
	Subtitle                 string   `json:"subtitle,omitempty"`
	DownloadURL              string   `json:"download_url,omitempty"`
	DownloadMethod           string   `json:"download_method,omitempty"`
	MagnetURL                string   `json:"magnet_url,omitempty"`
	GUID                     string   `json:"guid,omitempty"`
	InfoHash                 string   `json:"info_hash,omitempty"`
	SizeBytes                int64    `json:"size_bytes"`
	SizeGB                   float64  `json:"size_gb"`
	Seeders                  int      `json:"seeders"`
	Leechers                 int      `json:"leechers"`
	Discount                 string   `json:"discount,omitempty"`
	IsFree                   bool     `json:"is_free"`
	Is2xFree                 bool     `json:"is_2x_free"`
	PubDate                  string   `json:"pub_date,omitempty"`
	Season                   int      `json:"season"`
	Episode                  int      `json:"episode"`
	EpisodeEnd               int      `json:"episode_end,omitempty"`
	MatchedSubscriptionID    *int64   `json:"matched_subscription_id,omitempty"`
	MatchedSubscriptionTitle string   `json:"matched_subscription_title,omitempty"`
	RuleMatched              bool     `json:"rule_matched"`
	RuleScore                int      `json:"rule_score"`
	MatchedTags              []string `json:"matched_tags"`
	RejectReason             string   `json:"reject_reason,omitempty"`
}

// SanitizedForAPI returns a copy with any embedded passkey/token stripped from DownloadURL, MagnetURL, and GUID.
func (c TorrentCandidate) SanitizedForAPI() TorrentCandidate {
	out := c
	if out.DownloadURL != "" {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(out.DownloadURL)), "magnet:") {
			out.DownloadURL = maskMagnetURL(out.DownloadURL)
		} else {
			out.DownloadURL = maskRSSURL(out.DownloadURL)
		}
	}
	if out.MagnetURL != "" {
		out.MagnetURL = maskMagnetURL(out.MagnetURL)
	}
	if out.GUID != "" {
		out.GUID = sanitizeGUID(out.GUID)
	}
	return out
}

// SiteTestSample is a sanitized sample item returned by POST /sites/{id}/test.
type SiteTestSample struct {
	Title     string  `json:"title"`
	Subtitle  string  `json:"subtitle,omitempty"`
	SizeBytes int64   `json:"size_bytes"`
	SizeGB    float64 `json:"size_gb"`
	Discount  string  `json:"discount,omitempty"`
	IsFree    bool    `json:"is_free"`
	Season    int     `json:"season"`
	Episode   int     `json:"episode"`
	PubDate   string  `json:"pub_date,omitempty"`
}

// SiteTestResult summarizes connectivity/RSS parsing verification for one site.
type SiteTestResult struct {
	SiteID      int64            `json:"site_id"`
	SiteName    string           `json:"site_name"`
	AdapterType string           `json:"adapter_type"`
	Mode        string           `json:"mode"` // rss | search
	OK          bool             `json:"ok"`
	ItemCount   int              `json:"item_count"`
	LatencyMS   int64            `json:"latency_ms"`
	Message     string           `json:"message"`
	Samples     []SiteTestSample `json:"samples"`
}

// UploadJobSummary holds read-only 115 upload progress metadata joined onto pt_dispatch_history rows.
type UploadJobSummary struct {
	ID              int64   `json:"id"`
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

// DispatchHistoryItem represents a row in pt_dispatch_history.
type DispatchHistoryItem struct {
	ID             int64             `json:"id"`
	SubscriptionID *int64            `json:"subscription_id,omitempty"`
	SiteID         *int64            `json:"site_id,omitempty"`
	SiteName       string            `json:"site_name"`
	TorrentTitle   string            `json:"torrent_title"`
	TorrentGUID    string            `json:"torrent_guid"`
	InfoHash       string            `json:"info_hash"`
	SizeBytes      int64             `json:"size_bytes"`
	Season         int               `json:"season"`
	Episode        int               `json:"episode"`
	RuleScore      int               `json:"rule_score"`
	TargetClientID *int64            `json:"target_client_id,omitempty"`
	TargetSavePath string            `json:"target_save_path"`
	DryRun         bool              `json:"dry_run"`
	Status         string            `json:"status"`
	Message        string            `json:"message"`
	CreatedAt      string            `json:"created_at"`
	UploadJob      *UploadJobSummary `json:"upload_job,omitempty"`
}

// HistoryFilter filters GET /pt/history queries.
type HistoryFilter struct {
	Status         string
	DryRun         *bool
	SiteID         int64
	SubscriptionID int64
	Page           int
	PageSize       int
}

// HistoryListResult holds paginated dispatch history rows.
type HistoryListResult struct {
	Items    []DispatchHistoryItem `json:"items"`
	Total    int                   `json:"total"`
	Page     int                   `json:"page"`
	PageSize int                   `json:"page_size"`
}

// RSSRunRequest triggers a manual or scheduled RSS poll cycle.
type RSSRunRequest struct {
	DryRun      *bool  `json:"dry_run,omitempty"`
	SiteID      int64  `json:"site_id,omitempty"`
	TriggerMode string `json:"trigger_mode,omitempty"`
}

// RSSSiteSummary summarizes one site's outcome during an RSS run.
type RSSSiteSummary struct {
	SiteID      int64  `json:"site_id"`
	SiteName    string `json:"site_name"`
	Fetched     int    `json:"fetched"`
	SeenSkipped int    `json:"seen_skipped"`
	Matched     int    `json:"matched"`
	Pushed      int    `json:"pushed"`
	WouldPush   int    `json:"would_push"`
	Error       string `json:"error,omitempty"`
}

// RSSMatchDetail describes a matched candidate action during an RSS run.
type RSSMatchDetail struct {
	SiteID            int64  `json:"site_id"`
	SiteName          string `json:"site_name"`
	SubscriptionID    int64  `json:"subscription_id"`
	SubscriptionTitle string `json:"subscription_title"`
	TorrentTitle      string `json:"torrent_title"`
	SizeBytes         int64  `json:"size_bytes"`
	Season            int    `json:"season"`
	Episode           int    `json:"episode"`
	RuleScore         int    `json:"rule_score"`
	Status            string `json:"status"`
	Message           string `json:"message"`
	DryRun            bool   `json:"dry_run"`
}

// RSSRunResult summarizes an RSS poll run.
type RSSRunResult struct {
	TriggerMode    string           `json:"trigger_mode"`
	DryRun         bool             `json:"dry_run"`
	SitesPolled    int              `json:"sites_polled"`
	ActiveSubs     int              `json:"active_subscriptions"`
	FetchedTotal   int              `json:"fetched_total"`
	MatchedTotal   int              `json:"matched_total"`
	PushedCount    int              `json:"pushed_count"`
	WouldPushCount int              `json:"would_push_count"`
	SkippedDup     int              `json:"skipped_duplicate"`
	SkippedLibrary int              `json:"skipped_in_library"`
	SkippedCloud   int              `json:"skipped_cloud"`
	FailedCount    int              `json:"failed_count"`
	SiteSummaries  []RSSSiteSummary `json:"site_summaries"`
	Matches        []RSSMatchDetail `json:"matches"`
	StartedAt      string           `json:"started_at"`
	FinishedAt     string           `json:"finished_at"`
}

// SearchRequest triggers cross-site PT torrent search.
type SearchRequest struct {
	Keyword        string  `json:"keyword"`
	SubscriptionID int64   `json:"subscription_id,omitempty"`
	MediaType      string  `json:"media_type,omitempty"`
	SiteIDs        []int64 `json:"site_ids,omitempty"`
	FreeOnly       bool    `json:"free_only,omitempty"`
}

// SiteSearchStatus records one site's search status.
type SiteSearchStatus struct {
	SiteID      int64  `json:"site_id"`
	SiteName    string `json:"site_name"`
	AdapterType string `json:"adapter_type"`
	Count       int    `json:"count"`
	Error       string `json:"error,omitempty"`
}

// SearchResult aggregates scored PT candidates from concurrent site searches.
type SearchResult struct {
	Keyword        string             `json:"keyword"`
	SubscriptionID int64              `json:"subscription_id,omitempty"`
	Total          int                `json:"total"`
	MatchedCount   int                `json:"matched_count"`
	SiteStatuses   []SiteSearchStatus `json:"site_statuses"`
	Candidates     []TorrentCandidate `json:"candidates"`
}

// PushRequest pushes one torrent candidate to qBittorrent.
type PushRequest struct {
	SiteID         int64  `json:"site_id"`
	SubscriptionID *int64 `json:"subscription_id,omitempty"`
	TorrentID      string `json:"torrent_id,omitempty"`
	Title          string `json:"title"`
	DownloadURL    string `json:"download_url,omitempty"`
	DownloadMethod string `json:"download_method,omitempty"`
	MagnetURL      string `json:"magnet_url,omitempty"`
	GUID           string `json:"guid,omitempty"`
	InfoHash       string `json:"info_hash,omitempty"`
	SizeBytes      int64  `json:"size_bytes,omitempty"`
	Season         int    `json:"season,omitempty"`
	Episode        int    `json:"episode,omitempty"`
	RuleScore      int    `json:"rule_score,omitempty"`
	ClientID       *int64 `json:"client_id,omitempty"`
	SavePath       string `json:"save_path,omitempty"`
	Category       string `json:"category,omitempty"`
	DryRun         *bool  `json:"dry_run,omitempty"`
	AllowUpgrade   bool   `json:"allow_upgrade,omitempty"`
}

// PushResult describes the outcome of a push operation.
type PushResult struct {
	DryRun         bool                `json:"dry_run"`
	Status         string              `json:"status"`
	Message        string              `json:"message"`
	TargetClientID *int64              `json:"target_client_id,omitempty"`
	TargetClient   string              `json:"target_client,omitempty"`
	SavePath       string              `json:"save_path"`
	Category       string              `json:"category"`
	UploadMode     string              `json:"upload_mode,omitempty"` // torrent_file | magnet | dry_run
	InfoHash       string              `json:"info_hash,omitempty"`
	History        DispatchHistoryItem `json:"history"`
}

// MPImportSitesRequest imports PT sites from offline JSON or read-only MoviePilot API.
type MPImportSitesRequest struct {
	Mode            string            `json:"mode,omitempty"` // json | api
	RawJSON         string            `json:"raw_json,omitempty"`
	Sites           []json.RawMessage `json:"sites,omitempty"`
	Items           []json.RawMessage `json:"items,omitempty"`
	BaseURL         string            `json:"base_url,omitempty"`
	Token           string            `json:"token,omitempty"`
	UseConfigured   bool              `json:"use_configured,omitempty"`
	IncludeInactive bool              `json:"include_inactive,omitempty"`
	SyncStats       bool              `json:"sync_stats,omitempty"`
	SyncIcons       bool              `json:"sync_icons,omitempty"`
	ForceIcons      bool              `json:"force_icons,omitempty"`
}

// MPImportedSiteSummary is a strictly redacted summary of one imported PT site.
type MPImportedSiteSummary struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Domain      string `json:"domain"`
	AdapterType string `json:"adapter_type"`
	Action      string `json:"action"` // added | updated | skipped
	HasRSSURL   bool   `json:"has_rss_url"`
	HasCookie   bool   `json:"has_cookie"`
	HasAPIKey   bool   `json:"has_api_key"`
}

// MPImportSitesResult summarizes MP site import without exposing any plaintext credential.
type MPImportSitesResult struct {
	Source       string                  `json:"source"`
	Added        int                     `json:"added"`
	Updated      int                     `json:"updated"`
	Skipped      int                     `json:"skipped"`
	StatsSynced  int                     `json:"stats_synced,omitempty"`
	StatsError   string                  `json:"stats_error,omitempty"`
	IconsSynced  int                     `json:"icons_synced,omitempty"`
	IconsSkipped int                     `json:"icons_skipped,omitempty"`
	IconsFailed  int                     `json:"icons_failed,omitempty"`
	Items        []MPImportedSiteSummary `json:"items"`
}

// MPSnapshotSyncRequest triggers read-only MoviePilot site userdata snapshot sync.
type MPSnapshotSyncRequest struct {
	BaseURL    string `json:"base_url,omitempty"`
	Token      string `json:"token,omitempty"`
	SiteID     int64  `json:"site_id,omitempty"`
	SyncIcons  *bool  `json:"sync_icons,omitempty"`
	ForceIcons bool   `json:"force_icons,omitempty"`
}

// MPSnapshotResponse returns cached read-only MoviePilot PT site snapshots.
type MPSnapshotResponse struct {
	SyncedAt     string           `json:"synced_at,omitempty"`
	Total        int              `json:"total"`
	IconsSynced  int              `json:"icons_synced,omitempty"`
	IconsSkipped int              `json:"icons_skipped,omitempty"`
	IconsFailed  int              `json:"icons_failed,omitempty"`
	Items        []PTSiteSnapshot `json:"items"`
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
