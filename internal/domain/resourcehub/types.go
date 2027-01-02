package resourcehub

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors for structured API responses and safety redlines.
var (
	ErrInvalidArgument       = errors.New("参数无效")
	ErrNotFound              = errors.New("记录不存在")
	ErrBlocked               = errors.New("站点触发 Cloudflare 或人机验证拦截，暂不支持自动绕过")
	ErrAuthRequired          = errors.New("站点需要登录或有效 Cookie/凭据")
	ErrRegionBlocked         = errors.New("当前地区暂未提供服务，请配置合适代理后重试")
	ErrCreditLimitExceeded   = errors.New("解锁所需积分超过配置的 max_credit 安全上限")
	ErrOutcomeUncertain      = errors.New("写操作结果未知（超时或服务端 5xx），已禁止自动重试，请人工核对后再操作")
	ErrUnsupportedProvider   = errors.New("不支持或未实现的资源站适配器")
	ErrEncryptionKeyRequired = errors.New("未配置凭据加密密钥，无法保存敏感凭据")
	ErrSSRFBlocked           = errors.New("目标地址触发 SSRF 安全策略拦截（禁止内网/回环地址或非 http/https 协议）")
)

// SupportedProviderKeys lists the 10 clean-room resourcehub providers in display order.
// Note: dian115 runs in pure-Go Cookie-only compliant mode without closed SDKs or anti-bot TLS spoofing.
var SupportedProviderKeys = []string{
	"hhkan",
	"mikan",
	"guanying",
	"wn4k",
	"framehdr",
	"quanyibao",
	"juying",
	"sidhub",
	"gimy",
	"dian115",
}

// Capabilities describes what actions a resource provider supports.
type Capabilities struct {
	Search         bool `json:"search"`
	Ping           bool `json:"ping"`
	Checkin        bool `json:"checkin"`
	Unlock         bool `json:"unlock"`
	RequiresTMDB   bool `json:"requires_tmdb,omitempty"`
	RequiresCookie bool `json:"requires_cookie,omitempty"`
	RequiresAPIKey bool `json:"requires_api_key,omitempty"`
	SupportsLogin  bool `json:"supports_login,omitempty"`
	SupportsMagnet bool `json:"supports_magnet,omitempty"`
	Supports115    bool `json:"supports_115,omitempty"`
}

// ProviderUnlockRequest aliases UnlockRequest for bridge/caller convenience.
type ProviderUnlockRequest = UnlockRequest

// ProviderUnlockResult aliases UnlockResult for bridge/caller convenience.
type ProviderUnlockResult = UnlockResult

// ProviderPingResult aliases PingResult for bridge/caller convenience.
type ProviderPingResult = PingResult

// HDHiveBridge connects resourcehub to the built-in HDHive plugin runtime for
// unified enable/disable synchronization, zero-cost ping, aggregated search, and unlock.
type HDHiveBridge interface {
	SyncEnabled(ctx context.Context, enabled bool) error
	Ping(ctx context.Context) (status string, msg string, ok bool)
	Search(ctx context.Context, q SearchQuery) ([]Candidate, string, error)
	Unlock(ctx context.Context, req ProviderUnlockRequest) (*ProviderUnlockResult, error)
}

// AiyingBridge connects resourcehub to the built-in Aiying plugin runtime for
// unified enable/disable synchronization, zero-cost ping, and aggregated search.
type AiyingBridge interface {
	SyncEnabled(ctx context.Context, enabled bool) error
	Ping(ctx context.Context) (status string, msg string, ok bool)
	Search(ctx context.Context, q SearchQuery) ([]Candidate, string, error)
}

// Provider is the pluggable interface implemented by every resource site adapter.
// Future compliant providers (e.g. an official public API) can register via Service.RegisterProvider.
type Provider interface {
	Key() string
	DisplayName() string
	Capabilities() Capabilities
	Search(ctx context.Context, cfg ProviderConfig, q SearchQuery) (*SearchResult, error)
	Ping(ctx context.Context, cfg ProviderConfig) (*PingResult, error)
	Checkin(ctx context.Context, cfg ProviderConfig) (*CheckinResult, error)
	Unlock(ctx context.Context, cfg ProviderConfig, req UnlockRequest) (*UnlockResult, error)
}

// ProviderConfig holds persisted and decrypted runtime config for one provider.
// Raw *_enc fields are unexported and preserved verbatim when decryption fails and no overwrite/clear is requested.
type ProviderConfig struct {
	ProviderKey       string         `json:"provider_key"`
	DisplayName       string         `json:"display_name"`
	Enabled           bool           `json:"enabled"`
	BaseURL           string         `json:"base_url"`
	MirrorURLs        []string       `json:"mirror_urls"`
	ProxyURL          string         `json:"proxy_url"`
	Cookie            string         `json:"-"`
	Username          string         `json:"username"`
	Password          string         `json:"-"`
	APIID             string         `json:"-"`
	APIKey            string         `json:"-"`
	AppToken          string         `json:"-"`
	Priority          int            `json:"priority"`
	MaxCredit         int            `json:"max_credit"`
	Extra             map[string]any `json:"extra"`
	LastCheckinAt     string         `json:"last_checkin_at"`
	LastCheckinStatus string         `json:"last_checkin_status"`
	LastStatus        string         `json:"last_status"`
	LastError         string         `json:"last_error"`
	CreatedAt         string         `json:"created_at"`
	UpdatedAt         string         `json:"updated_at"`

	rawCookieEnc    string
	rawPasswordEnc  string
	rawAPIIDEnc     string
	rawAPIKeyEnc    string
	rawAppTokenEnc  string
	cookieDecErr    bool
	passwordDecErr  bool
	apiIDDecErr     bool
	apiKeyDecErr    bool
	appTokenDecErr  bool
}

// ProviderConfigView is the redacted API projection of ProviderConfig (never leaks plaintext secrets).
type ProviderConfigView struct {
	ProviderKey       string         `json:"provider_key"`
	DisplayName       string         `json:"display_name"`
	Enabled           bool           `json:"enabled"`
	BaseURL           string         `json:"base_url"`
	MirrorURLs        []string       `json:"mirror_urls"`
	ProxyURL          string         `json:"proxy_url"`
	Username          string         `json:"username"`
	HasCookie         bool           `json:"has_cookie"`
	CookieMasked      string         `json:"cookie_masked"`
	HasPassword       bool           `json:"has_password"`
	PasswordMasked    string         `json:"password_masked"`
	HasAPIID          bool           `json:"has_api_id"`
	APIIDMasked       string         `json:"api_id_masked"`
	HasAPIKey         bool           `json:"has_api_key"`
	APIKeyMasked      string         `json:"api_key_masked"`
	HasAppToken       bool           `json:"has_app_token"`
	AppTokenMasked    string         `json:"app_token_masked"`
	Priority          int            `json:"priority"`
	MaxCredit         int            `json:"max_credit"`
	Extra             map[string]any `json:"extra"`
	Capabilities      Capabilities   `json:"capabilities"`
	LastCheckinAt     string         `json:"last_checkin_at"`
	LastCheckinStatus string         `json:"last_checkin_status"`
	LastStatus        string         `json:"last_status"`
	LastError         string         `json:"last_error"`
	CreatedAt         string         `json:"created_at"`
	UpdatedAt         string         `json:"updated_at"`
}

// ProviderConfigUpdateRequest updates a provider's settings.
// Omitting or sending empty/placeholder secret values preserves existing ciphertext (even if undecryptable);
// explicit Clear* flags clear the corresponding secret.
type ProviderConfigUpdateRequest struct {
	DisplayName   *string        `json:"display_name,omitempty"`
	Enabled       *bool          `json:"enabled,omitempty"`
	BaseURL       *string        `json:"base_url,omitempty"`
	MirrorURLs    []string       `json:"mirror_urls,omitempty"`
	HasMirrorURLs bool           `json:"-"`
	ProxyURL      *string        `json:"proxy_url,omitempty"`
	Username      *string        `json:"username,omitempty"`
	Cookie        string         `json:"cookie,omitempty"`
	ClearCookie   bool           `json:"clear_cookie,omitempty"`
	Password      string         `json:"password,omitempty"`
	ClearPassword bool           `json:"clear_password,omitempty"`
	APIID         string         `json:"api_id,omitempty"`
	ClearAPIID    bool           `json:"clear_api_id,omitempty"`
	APIKey        string         `json:"api_key,omitempty"`
	ClearAPIKey   bool           `json:"clear_api_key,omitempty"`
	AppToken      string         `json:"app_token,omitempty"`
	ClearAppToken bool           `json:"clear_app_token,omitempty"`
	Priority      *int           `json:"priority,omitempty"`
	MaxCredit     *int           `json:"max_credit,omitempty"`
	Extra         map[string]any `json:"extra,omitempty"`
}

// SearchQuery specifies parameters for a single-provider or aggregated search.
type SearchQuery struct {
	Keyword             string   `json:"keyword"`
	OriginalTitle       string   `json:"original_title,omitempty"`
	Aliases             []string `json:"aliases,omitempty"`
	PremiereDate        string   `json:"premiere_date,omitempty"`
	StrictMatch         bool     `json:"strict_match,omitempty"`
	SubscriptionID      int64    `json:"subscription_id,omitempty"`
	TMDBID              int64    `json:"tmdb_id,omitempty"`
	MediaType           string   `json:"media_type,omitempty"` // movie | tv
	Year                int      `json:"year,omitempty"`
	Season              int      `json:"season,omitempty"`
	Limit               int      `json:"limit,omitempty"`
	Providers           []string `json:"providers,omitempty"`
	ExpandExternalLinks bool     `json:"expand_external_links,omitempty"`
	Verify115           bool     `json:"verify_115,omitempty"`
	SaveSnapshot        bool     `json:"save_snapshot,omitempty"`
	TriggerMode         string   `json:"trigger_mode,omitempty"`
}

// Subgroup represents a fansub/release group extracted by providers like Mikan.
type Subgroup struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// Candidate represents one normalized resource link returned by a provider.
type Candidate struct {
	ID              string         `json:"id"`
	Provider        string         `json:"provider"`
	Title           string         `json:"title"`
	Filename        string         `json:"filename,omitempty"`
	Subgroup        string         `json:"subgroup,omitempty"`
	LinkType        string         `json:"link_type"` // 115 | magnet | ed2k | external | locked | other
	URL             string         `json:"url,omitempty"`
	ShareURL        string         `json:"share_url,omitempty"`
	Passcode        string         `json:"passcode,omitempty"`
	Magnet          string         `json:"magnet,omitempty"`
	ED2K            string         `json:"ed2k,omitempty"`
	DetailURL       string         `json:"detail_url,omitempty"`
	PosterURL       string         `json:"poster_url,omitempty"`
	SizeText        string         `json:"size_text,omitempty"`
	SizeGB          float64        `json:"size_gb,omitempty"`
	Seeders         int            `json:"seeders,omitempty"`
	UseCount        int            `json:"use_count,omitempty"`
	PublishedAt     string         `json:"published_at,omitempty"`
	Year            string         `json:"year,omitempty"`
	Tags            []string       `json:"tags,omitempty"`
	Transferable    bool           `json:"transferable"`
	Locked          bool           `json:"locked"`
	CreditCost      int            `json:"credit_cost,omitempty"`
	UnlockMeta      map[string]any `json:"unlock_meta,omitempty"`
	ExpandedFrom    string         `json:"expanded_from,omitempty"`
	Score           int            `json:"score"`
	ScoreTags       []string       `json:"score_tags,omitempty"`
	RuleMatched     bool           `json:"rule_matched"`
	RuleReject      string         `json:"rule_reject,omitempty"`
	Check115Status  string         `json:"check_115_status,omitempty"` // valid | invalid | unknown | unsupported
	Check115Message string         `json:"check_115_message,omitempty"`
}

// SearchResult is returned by a single Provider.Search call.
type SearchResult struct {
	Provider   string      `json:"provider"`
	Candidates []Candidate `json:"candidates"`
	Subgroups  []Subgroup  `json:"subgroups,omitempty"`
	Message    string      `json:"message,omitempty"`
}

// ProviderSearchStatus summarizes one provider's status in an aggregated search.
type ProviderSearchStatus struct {
	Provider  string `json:"provider"`
	Status    string `json:"status"` // ok | blocked | auth_required | region_blocked | skipped | error
	Count     int    `json:"count"`
	LatencyMS int64  `json:"latency_ms"`
	Message   string `json:"message,omitempty"`
}

// AggregatedSearchResponse is the response of POST /api/subscription-center/providers/search.
type AggregatedSearchResponse struct {
	Keyword          string                 `json:"keyword"`
	SubscriptionID   int64                  `json:"subscription_id,omitempty"`
	ProviderStatuses []ProviderSearchStatus `json:"provider_statuses"`
	Candidates       []Candidate            `json:"candidates"`
	Subgroups        []Subgroup             `json:"subgroups,omitempty"`
	Total            int                    `json:"total"`
	MatchedCount     int                    `json:"matched_count"`
	SnapshotID       int64                  `json:"snapshot_id,omitempty"`
	Decisions        []SelectionDecision    `json:"decisions,omitempty"`
}

// PingResult reports provider connectivity and account state.
type PingResult struct {
	Provider  string         `json:"provider"`
	OK        bool           `json:"ok"`
	Status    string         `json:"status"` // ok | blocked | auth_required | region_blocked | error
	Username  string         `json:"username,omitempty"`
	Level     string         `json:"level,omitempty"`
	Points    int            `json:"points,omitempty"`
	LatencyMS int64          `json:"latency_ms"`
	Message   string         `json:"message,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
}

// CheckinResult reports provider daily check-in result.
type CheckinResult struct {
	Provider        string         `json:"provider"`
	OK              bool           `json:"ok"`
	AlreadyChecked  bool           `json:"already_checked,omitempty"`
	OutcomeUnknown  bool           `json:"outcome_unknown,omitempty"`
	Status          string         `json:"status"` // ok | already_checked | blocked | auth_required | uncertain | unsupported | error
	ContinuousDays  int            `json:"continuous_days,omitempty"`
	TotalDays       int            `json:"total_days,omitempty"`
	Points          int            `json:"points,omitempty"`
	Message         string         `json:"message,omitempty"`
	RefreshedToken  string         `json:"-"`
	Details         map[string]any `json:"details,omitempty"`
}

// UnlockRequest unlocks a locked candidate (e.g. FrameHDR, Quanyibao, Gimy).
type UnlockRequest struct {
	LinkID          string         `json:"link_id,omitempty"`
	DetailURL       string         `json:"detail_url,omitempty"`
	PostID          string         `json:"post_id,omitempty"`
	ResourceIndex   int            `json:"resource_index,omitempty"`
	URLIndex        int            `json:"url_index,omitempty"`
	RoleIndex       int            `json:"role_index,omitempty"`
	ExpectedCost    int            `json:"expected_cost,omitempty"`
	MaxCredit       int            `json:"max_credit,omitempty"`
	UseDailyFree    bool           `json:"use_daily_free,omitempty"`
	ResourceVersion string         `json:"resource_version,omitempty"`
	MediaID         string         `json:"mid,omitempty"`
	SID             string         `json:"sid,omitempty"`
	NID             string         `json:"nid,omitempty"`
	Meta            map[string]any `json:"meta,omitempty"`
}

// UnlockResult returns the unlocked share link or an explicit uncertain/error outcome.
type UnlockResult struct {
	Provider       string `json:"provider"`
	OK             bool   `json:"ok"`
	OutcomeUnknown bool   `json:"outcome_unknown,omitempty"`
	Status         string `json:"status"` // ok | blocked | credit_exceeded | uncertain | error
	URL            string `json:"url,omitempty"`
	ShareURL       string `json:"share_url,omitempty"`
	Passcode       string `json:"passcode,omitempty"`
	Cost           int    `json:"cost,omitempty"`
	Message        string `json:"message,omitempty"`
}

// Check115Request checks a batch of URLs for 115 share validity.
type Check115Request struct {
	URLs []string `json:"urls"`
}

// Check115Result describes the verification state of one URL.
type Check115Result struct {
	URL           string `json:"url"`
	NormalizedURL string `json:"normalized_url,omitempty"`
	ShareCode     string `json:"share_code,omitempty"`
	ReceiveCode   string `json:"receive_code,omitempty"`
	Status        string `json:"status"` // valid | invalid | unknown | unsupported
	Message       string `json:"message,omitempty"`
	Cached        bool   `json:"cached,omitempty"`
}

// SelectionDecision records why a candidate was selected or skipped.
type SelectionDecision struct {
	Title      string `json:"title"`
	Source     string `json:"source"`
	Outcome    string `json:"outcome"` // selected | skipped
	Reason     string `json:"reason"`
	Priority   int    `json:"priority"`
	Score      int    `json:"score"`
	LinkType   string `json:"link_type,omitempty"`
	Episodes   []int  `json:"episodes,omitempty"`
	Collection bool   `json:"collection,omitempty"`
}

// SelectionSnapshot stores one persisted resource selection run in resource_selection_snapshots.
type SelectionSnapshot struct {
	ID             int64               `json:"id"`
	SubscriptionID int64               `json:"subscription_id"`
	TriggerMode    string              `json:"trigger_mode"`
	Status         string              `json:"status"`
	Message        string              `json:"message"`
	Decisions      []SelectionDecision `json:"decisions"`
	CreatedAt      string              `json:"created_at"`
	UpdatedAt      string              `json:"updated_at"`
}

// ProviderTransferRequest submits a chosen resourcehub candidate into MediaHub's existing 115 transfer flow.
type ProviderTransferRequest struct {
	SubscriptionID int64     `json:"subscription_id,omitempty"`
	Title          string    `json:"title,omitempty"`
	MediaType      string    `json:"media_type,omitempty"`
	TMDBID         int64     `json:"tmdb_id,omitempty"`
	Year           int       `json:"year,omitempty"`
	Season         int       `json:"season,omitempty"`
	SaveDir        string    `json:"save_dir,omitempty"`
	DryRun         bool      `json:"dry_run,omitempty"`
	Candidate      Candidate `json:"candidate"`
}

// ProviderTransferResult wraps the transfer outcome and optional post-transfer verification.
type ProviderTransferResult struct {
	Triggered  bool                `json:"triggered"`
	Success    bool                `json:"success"`
	DryRun     bool                `json:"dry_run"`
	Provider   string              `json:"provider"`
	Candidate  string              `json:"candidate"`
	TargetPath string              `json:"target_path,omitempty"`
	TargetCID  string              `json:"target_cid,omitempty"`
	Message    string              `json:"message,omitempty"`
	Error      string              `json:"error,omitempty"`
	Verified   *VerificationResult `json:"verified,omitempty"`
	Details    map[string]any      `json:"details,omitempty"`
}

// VerificationResult reports the result of ShareTransferVerifier or OfflineTransferVerifier.
type VerificationResult struct {
	Verified     bool          `json:"verified"`
	Method       string        `json:"method"` // selected_file_ids | season_episode | exact_filename | offline_task | size_match | not_found
	Attempts     int           `json:"attempts"`
	MatchedFiles []string      `json:"matched_files,omitempty"`
	Message      string        `json:"message,omitempty"`
	Elapsed      time.Duration `json:"elapsed_ns,omitempty"`
}
