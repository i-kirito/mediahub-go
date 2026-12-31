package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"mediahub-go/internal/platform/logx"
)

const (
	DefaultHost                     = "0.0.0.0"
	DefaultPort                     = 10317
	DefaultLegacyUpstream           = "http://127.0.0.1:10307"
	DefaultEdgeUpstream             = "127.0.0.1:10308"
	DefaultEdgeHeaderTimeout        = 5 * time.Second
	DefaultRoutesReloadInterval     = 2 * time.Second
	MinRoutesReloadInterval         = 1 * time.Second
	MaxRoutesReloadInterval         = 5 * time.Second
	DefaultDataDir                  = "./data"
	DefaultConfigDir                = "./config"
	DefaultLogLevel                 = "info"
	DefaultLogFormat                = "json"
	DefaultTelemetryRetentionDays   = 30
	DefaultQueueConcurrency         = 2
	DefaultCloud115BatchSize        = 5
	DefaultCloud115BatchCooldown    = 60 * time.Second
	DefaultCloud115CircuitBreak     = 10 * time.Minute
	DefaultEpisodeDebounceSeconds   = 300
	DefaultNotifyDeleteAfterSeconds = 1800
	DefaultPlaybackDBSource         = "/emby-data/playback_reporting.db"
	DefaultPlaybackSnapshotInterval = 30 * time.Second
)

// ErrInvalidEdgeConfig indicates missing or malformed Edge listener configuration
// (e.g. MH_EDGE_LISTEN enabled while MH_EDGE_TRUSTED is empty or invalid).
var ErrInvalidEdgeConfig = errors.New("invalid edge configuration")

// ErrInvalidWebhookBridgeConfig indicates malformed or non-loopback WebhookBridge listener configuration.
var ErrInvalidWebhookBridgeConfig = errors.New("invalid webhook bridge configuration")

// RoutesYAML defines an optional YAML file for dynamic Strangler Fig route takeover configuration.
type RoutesYAML struct {
	TakeoverPrefixes []string `yaml:"takeover_prefixes"`
}

// NotifyChannelConfig describes a configured Telegram/broadcast channel entry in config.json notify_channels.
type NotifyChannelConfig struct {
	ChatID      string   `json:"chat_id"`
	Name        string   `json:"name,omitempty"`
	Platform    string   `json:"platform,omitempty"`
	Enabled     bool     `json:"enabled"`
	NotifyTypes []string `json:"notify_types,omitempty"`
}

// Config holds the unified MediaHub-Go configuration, combining read-only legacy config.json
// compatibility with environment variable overrides.
type Config struct {
	// Server & 3-in-1 listeners
	Host                  string
	Port                  int
	PortalListen          string
	LegacyUpstream        string
	EdgeListen            string
	EdgeUpstream          string
	EdgeTrusted           []string
	EdgeHeaderTimeout     time.Duration
	WebhookBridgeListen   string
	WebhookBridgeUpstream string
	TakeoverPrefixes      []string
	RoutesFile            string
	RoutesReloadInterval  time.Duration
	StatusAllowRemote     bool
	PulseURL              string
	AppVersion            string
	Timezone              string

	// Directories, templates, static assets & database paths
	DataDir                  string
	ConfigDir                string
	ConfigFile               string
	SystemDBPath             string // EP_SYSTEM_DB compatibility
	PlaybackReportingDB      string // DB_PATH compatibility
	PlaybackDBSource         string // EP_PLAYBACK_DB_SOURCE (default /emby-data/playback_reporting.db)
	PlaybackSnapshotPath     string // EP_PLAYBACK_DB_SNAPSHOT (default <DataDir>/playback-reporting.snapshot.db)
	PlaybackSnapshotInterval time.Duration
	TelemetryRetentionDays   int
	TemplatesDir             string
	StaticDirs               []string
	ChangelogPath            string

	// Stage 1/2/3 notification, safety & webhook settings
	WebhookToken              string
	WebhookAllowQueryToken    bool
	NotifyDryRun              bool
	Stage2DryRun              bool
	Stage3DryRun              bool
	PrivateMode               bool
	BackupDir                 string
	EpisodeDebounceSeconds    int
	NotifyDeleteAfterSeconds  int
	LibraryNotifyBlockedIDs   []string
	PlaybackNotifyExcludedIDs []string
	LibraryNotifyMosaicIDs    []string
	NotifyChannels            []NotifyChannelConfig
	LibraryNotifyChannels     []string
	EnableNotify              bool
	EnableLibraryNotify       bool
	NotifyUserLogin           bool
	NotifyItemDeleted         bool

	// Outbound proxies
	ProxyURL      string
	WeComProxyURL string
	WeComToUser   string

	// Logging & concurrency
	LogLevel         string
	LogFormat        string
	QueueConcurrency int

	// 115 anti-risk batch throttling
	Cloud115BatchSize     int
	Cloud115BatchCooldown time.Duration
	Cloud115CircuitBreak  time.Duration

	// Legacy MediaHub / Emby-Pulse compatible fields (read-only compatible with config.json)
	EmbyHost       string
	EmbyAPIKey     string
	FBZHost        string
	FBZAPIKey      string
	FBZBridgeURL   string
	FBZBridgeToken string
	EmbyPublicURL  string
	// EmbyLinkStyle selects the media-server web UI that generated item/library
	// links target: "emby" (4.x hash router), "fbz" (history-mode SPA), or
	// "auto" (detect from /System/Info). Default "auto".
	EmbyLinkStyle string
	// LegacyEmbyUsersDB optionally points at the legacy Emby server's users.db
	// used to resolve pre-FBZ playback user IDs (32-hex) to display names. When
	// empty it is auto-detected next to PlaybackDBSource.
	LegacyEmbyUsersDB  string
	TMDBAPIKey         string
	MoviePilotURL      string
	MoviePilotToken    string
	CMSURL             string
	CMSToken           string
	CMSUsername        string
	CMSPassword        string
	Cloud115Cookie     string
	QuarkCookie        string
	TGBotToken         string
	TGChatID           string
	WeComCorpID        string
	WeComSecret        string
	WeComAgentID       string
	WeComWebhook       string
	JWTSecret          string
	LocalAuthEnabled   bool
	LocalAdminUsername string
	LocalAdminPassword string
	ExcludedLibraries  []string

	WeComCallbackEnabled bool
	WeComCallbackToken   string
	WeComCallbackAESKey  string
	WeComAdminUsers      string

	// Raw preserves every key loaded from legacy config.json (read-only compatibility).
	Raw map[string]any

	// ConfigLoaded reports whether config.json was found and parsed.
	ConfigLoaded bool
}

// ListenAddr returns the primary HTTP server listen address.
func (c *Config) ListenAddr() string {
	return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

// MediaHubDBPath returns the configured mediahub.db path, honoring EP_SYSTEM_DB when set.
func (c *Config) MediaHubDBPath() string {
	if p := strings.TrimSpace(c.SystemDBPath); p != "" {
		return p
	}
	return filepath.Join(c.DataDir, "mediahub.db")
}

// TelemetryDBPath returns the path to telemetry.db.
func (c *Config) TelemetryDBPath() string {
	return filepath.Join(c.DataDir, "telemetry.db")
}

// Load reads configuration from optional config.json, optional routes YAML, and environment variables.
// Precedence: Environment Variables > Routes YAML (for prefixes) > config.json > Defaults.
func Load() (*Config, error) {
	return LoadWithLookup(os.LookupEnv)
}

// LoadWithLookup loads configuration using a custom environment lookup function (useful for unit tests).
func LoadWithLookup(lookup func(string) (string, bool)) (*Config, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}

	cfg := &Config{
		Host:                     DefaultHost,
		Port:                     DefaultPort,
		LegacyUpstream:           DefaultLegacyUpstream,
		EdgeUpstream:             DefaultEdgeUpstream,
		EdgeHeaderTimeout:        DefaultEdgeHeaderTimeout,
		RoutesReloadInterval:     DefaultRoutesReloadInterval,
		DataDir:                  DefaultDataDir,
		ConfigDir:                DefaultConfigDir,
		LogLevel:                 DefaultLogLevel,
		LogFormat:                DefaultLogFormat,
		TelemetryRetentionDays:   DefaultTelemetryRetentionDays,
		QueueConcurrency:         DefaultQueueConcurrency,
		Cloud115BatchSize:        DefaultCloud115BatchSize,
		Cloud115BatchCooldown:    DefaultCloud115BatchCooldown,
		Cloud115CircuitBreak:     DefaultCloud115CircuitBreak,
		EpisodeDebounceSeconds:   DefaultEpisodeDebounceSeconds,
		NotifyDeleteAfterSeconds: DefaultNotifyDeleteAfterSeconds,
		PlaybackDBSource:         DefaultPlaybackDBSource,
		PlaybackSnapshotInterval: DefaultPlaybackSnapshotInterval,
		AppVersion:               "",
		Timezone:                 "Asia/Shanghai",
		EnableNotify:             true,
		EnableLibraryNotify:      true,
		Raw:                      make(map[string]any),
	}

	// Resolve config/data directories first so we know where config.json lives.
	if v, ok := lookupNonEmpty(lookup, "MH_DATA_DIR"); ok {
		cfg.DataDir = v
	}
	cfg.PlaybackSnapshotPath = filepath.Join(cfg.DataDir, "playback-reporting.snapshot.db")
	cfg.BackupDir = filepath.Join(cfg.DataDir, "backups")
	if v, ok := lookupNonEmpty(lookup, "MH_CONFIG_DIR"); ok {
		cfg.ConfigDir = v
	}
	cfg.ConfigFile = filepath.Join(cfg.ConfigDir, "config.json")
	if v, ok := lookupNonEmpty(lookup, "MH_CONFIG_FILE"); ok {
		cfg.ConfigFile = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_ROUTES_FILE"); ok {
		cfg.RoutesFile = v
	}

	// 1. Load legacy config.json if present (missing file is allowed in shadow/local dev).
	if err := cfg.loadLegacyJSON(cfg.ConfigFile); err != nil {
		return nil, err
	}
	// 1b. Load optional legacy cms-binding.json alongside config.json (read-only compatibility).
	cfg.loadCMSBindingJSON(filepath.Join(filepath.Dir(cfg.ConfigFile), "cms-binding.json"))

	// 2. Load optional YAML routes overlay if configured or present.
	if cfg.RoutesFile != "" {
		if err := cfg.loadRoutesYAML(cfg.RoutesFile); err != nil {
			return nil, err
		}
	}

	// 3. Apply environment variable overrides.
	if err := cfg.applyEnvOverrides(lookup); err != nil {
		return nil, err
	}

	// 4. Validate critical runtime settings.
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return cfg, nil
}

func (c *Config) loadLegacyJSON(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read legacy config %q: %w", path, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}

	raw := make(map[string]any)
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("parse legacy config %q: %w", path, err)
	}
	c.Raw = raw
	c.ConfigLoaded = true

	// Map known MediaHub / Emby-Pulse config.json keys without failing on unknown keys.
	c.EmbyHost = firstString(raw, "emby_host", "emby_url", "EMBY_HOST")
	c.EmbyAPIKey = firstString(raw, "emby_api_key", "EMBY_API_KEY")
	c.FBZHost = firstString(raw, "fbz_host", "fbz_url", "FBZ_HOST")
	c.FBZAPIKey = firstString(raw, "fbz_api_key", "FBZ_API_KEY")
	c.FBZBridgeURL = firstString(raw, "fbz_bridge_url", "FBZ_BRIDGE_URL")
	c.FBZBridgeToken = firstString(raw, "fbz_bridge_token", "FBZ_BRIDGE_TOKEN")
	c.EmbyPublicURL = extractEmbyPublicURL(firstString(raw, "emby_public_url", "emby_public_host", "public_url"))
	c.EmbyLinkStyle = firstString(raw, "emby_link_style", "EP_EMBY_LINK_STYLE")
	c.LegacyEmbyUsersDB = firstString(raw, "legacy_emby_users_db", "EP_LEGACY_EMBY_USERS_DB")
	c.TMDBAPIKey = firstString(raw, "tmdb_api_key", "TMDB_API_KEY")
	c.MoviePilotURL = firstString(raw, "moviepilot_url", "mp_url")
	c.MoviePilotToken = firstString(raw, "moviepilot_token", "mp_token", "moviepilot_api_key")
	c.CMSURL = firstString(raw, "cms_url", "cms_host")
	c.CMSToken = firstString(raw, "cms_token", "cms_api_key")
	c.Cloud115Cookie = firstString(raw, "cloud115_cookie", "cookie_115", "115_cookie")
	c.QuarkCookie = firstString(raw, "quark_cookie")
	c.TGBotToken = firstString(raw, "tg_bot_token", "telegram_bot_token")
	c.TGChatID = firstString(raw, "tg_chat_id", "telegram_chat_id")
	c.WeComCorpID = firstString(raw, "wecom_corpid", "wecom_corp_id")
	c.WeComSecret = firstString(raw, "wecom_secret", "wecom_corpsecret")
	c.WeComAgentID = firstString(raw, "wecom_agentid", "wecom_agent_id")
	c.WeComToUser = firstString(raw, "wecom_touser", "wecom_to_user")
	c.WeComWebhook = firstString(raw, "wecom_webhook")
	c.WeComCallbackEnabled, _ = firstBool(raw, "wecom_callback_enabled")
	c.WeComCallbackToken = firstString(raw, "wecom_callback_token")
	c.WeComCallbackAESKey = firstString(raw, "wecom_callback_aes_key")
	c.WeComAdminUsers = firstString(raw, "wecom_admin_users")
	c.WebhookToken = firstString(raw, "webhook_token")
	c.ProxyURL = firstString(raw, "proxy_url")
	c.WeComProxyURL = firstString(raw, "wecom_proxy_url")
	c.JWTSecret = firstString(raw, "jwt_secret", "secret_key")
	c.LocalAdminUsername = firstString(raw, "local_admin_username", "admin_username")
	c.LocalAdminPassword = firstString(raw, "local_admin_password", "admin_password")
	if b, ok := firstBool(raw, "local_auth_enabled", "enable_local_auth"); ok {
		c.LocalAuthEnabled = b
	}
	if b, ok := firstBool(raw, "private_mode", "ep_private_mode"); ok {
		c.PrivateMode = b
	}
	if n, ok := firstInt(raw, "library_notify_episode_quiet_seconds"); ok && n != 0 {
		c.EpisodeDebounceSeconds = n
	}
	if n, ok := firstInt(raw, "library_notify_delete_after_seconds"); ok && n != 0 {
		c.NotifyDeleteAfterSeconds = n
	}
	if b, ok := firstBool(raw, "enable_notify"); ok {
		c.EnableNotify = b
	}
	if b, ok := firstBool(raw, "enable_library_notify"); ok {
		c.EnableLibraryNotify = b
	}
	if b, ok := firstBool(raw, "notify_user_login"); ok {
		c.NotifyUserLogin = b
	}
	if b, ok := firstBool(raw, "notify_item_deleted"); ok {
		c.NotifyItemDeleted = b
	}
	if list := parseStringSliceField(raw, "library_notify_channels"); len(list) > 0 {
		c.LibraryNotifyChannels = list
	}
	if chans := parseNotifyChannelsField(raw, "notify_channels"); len(chans) > 0 {
		c.NotifyChannels = chans
	}
	if list := firstStringSlice(raw, "library_notify_blocked_library_ids"); len(list) > 0 {
		c.LibraryNotifyBlockedIDs = list
	}
	if list := firstStringSlice(raw, "playback_notify_excluded_library_ids"); len(list) > 0 {
		c.PlaybackNotifyExcludedIDs = list
	}
	if list := firstStringSlice(raw, "library_notify_mosaic_library_ids"); len(list) > 0 {
		c.LibraryNotifyMosaicIDs = list
	}
	if list := firstStringSlice(raw, "go_takeover_prefixes", "takeover_prefixes"); len(list) > 0 {
		c.TakeoverPrefixes = normalizePrefixes(list)
	}
	if list := firstStringSlice(raw, "excluded_libraries", "notify_excluded_libraries"); len(list) > 0 {
		c.ExcludedLibraries = list
	}
	if upstream := firstString(raw, "legacy_upstream", "mh_legacy_upstream"); upstream != "" {
		c.LegacyUpstream = upstream
	}
	if pulseURL := firstString(raw, "pulse_url", "public_base_url"); pulseURL != "" {
		c.PulseURL = pulseURL
	}
	return nil
}

func (c *Config) loadCMSBindingJSON(path string) {
	data, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(data))) == 0 {
		return
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return
	}
	if c.CMSURL == "" {
		c.CMSURL = firstString(raw, "cms_base_url", "cms_url", "base_url", "url")
	}
	if c.CMSToken == "" {
		c.CMSToken = firstString(raw, "cms_token", "cms_api_key", "api_token", "token")
	}
	if c.CMSUsername == "" {
		c.CMSUsername = firstString(raw, "cms_username", "username")
	}
	if c.CMSPassword == "" {
		c.CMSPassword = firstString(raw, "cms_password", "password")
	}
}

func (c *Config) loadRoutesYAML(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read routes yaml %q: %w", path, err)
	}
	var doc RoutesYAML
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("parse routes yaml %q: %w", path, err)
	}
	if len(doc.TakeoverPrefixes) > 0 {
		c.TakeoverPrefixes = normalizePrefixes(doc.TakeoverPrefixes)
	}
	return nil
}

func (c *Config) applyEnvOverrides(lookup func(string) (string, bool)) error {
	if v, ok := lookupNonEmpty(lookup, "MH_HOST"); ok {
		c.Host = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_PORT"); ok {
		p, err := strconv.Atoi(v)
		if err != nil || p <= 0 || p > 65535 {
			return fmt.Errorf("invalid MH_PORT %q", v)
		}
		c.Port = p
	}
	if v, ok := lookup("MH_LEGACY_UPSTREAM"); ok {
		trimmed := strings.TrimSpace(v)
		switch strings.ToLower(trimmed) {
		case "none", "off", "disabled":
			c.LegacyUpstream = ""
		default:
			if trimmed != "" {
				c.LegacyUpstream = trimmed
			}
		}
	}
	if v, ok := lookupNonEmpty(lookup, "MH_PORTAL_LISTEN"); ok {
		c.PortalListen = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_EDGE_LISTEN"); ok {
		c.EdgeListen = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_EDGE_UPSTREAM"); ok {
		c.EdgeUpstream = v
	}
	if v, ok := lookup("MH_EDGE_TRUSTED"); ok {
		c.EdgeTrusted = splitCSV(v)
	}
	if v, ok := lookupNonEmpty(lookup, "MH_EDGE_HEADER_TIMEOUT"); ok {
		d, err := parseDurationOrSeconds(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("%w: invalid MH_EDGE_HEADER_TIMEOUT %q", ErrInvalidEdgeConfig, v)
		}
		c.EdgeHeaderTimeout = d
	}
	if v, ok := lookupNonEmpty(lookup, "MH_WEBHOOK_BRIDGE_LISTEN"); ok {
		c.WebhookBridgeListen = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_WEBHOOK_BRIDGE_UPSTREAM"); ok {
		c.WebhookBridgeUpstream = v
	} else if v, ok := lookupNonEmpty(lookup, "MH_BRIDGE_UPSTREAM"); ok {
		c.WebhookBridgeUpstream = v
	}
	if v, ok := lookup("MH_TAKEOVER_PREFIXES"); ok {
		c.TakeoverPrefixes = normalizePrefixes(strings.Split(v, ","))
	}
	if v, ok := lookup("MH_GO_TAKEOVER_PREFIXES"); ok {
		c.TakeoverPrefixes = normalizePrefixes(strings.Split(v, ","))
	}
	if v, ok := lookupNonEmpty(lookup, "MH_ROUTES_RELOAD_INTERVAL"); ok {
		d, err := parseDurationOrSeconds(v)
		if err != nil || d < MinRoutesReloadInterval || d > MaxRoutesReloadInterval {
			return fmt.Errorf("invalid MH_ROUTES_RELOAD_INTERVAL %q (must be between %s and %s)", v, MinRoutesReloadInterval, MaxRoutesReloadInterval)
		}
		c.RoutesReloadInterval = d
	}
	if v, ok := lookupNonEmpty(lookup, "MH_STATUS_ALLOW_REMOTE"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid MH_STATUS_ALLOW_REMOTE %q", v)
		}
		c.StatusAllowRemote = b
	}
	if v, ok := lookupNonEmpty(lookup, "EP_PUBLIC_BASE_URL"); ok {
		c.PulseURL = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_LOG_LEVEL"); ok {
		c.LogLevel = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_LOG_FORMAT"); ok {
		c.LogFormat = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_TELEMETRY_RETENTION_DAYS"); ok {
		days, err := strconv.Atoi(v)
		if err != nil || days <= 0 {
			return fmt.Errorf("invalid MH_TELEMETRY_RETENTION_DAYS %q", v)
		}
		c.TelemetryRetentionDays = days
	}
	if v, ok := lookupNonEmpty(lookup, "MH_QUEUE_CONCURRENCY"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return fmt.Errorf("invalid MH_QUEUE_CONCURRENCY %q", v)
		}
		c.QueueConcurrency = n
	}
	if v, ok := lookupNonEmpty(lookup, "MH_CLOUD115_BATCH_SIZE"); ok {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return fmt.Errorf("invalid MH_CLOUD115_BATCH_SIZE %q", v)
		}
		c.Cloud115BatchSize = n
	}
	if v, ok := lookupNonEmpty(lookup, "MH_CLOUD115_BATCH_COOLDOWN"); ok {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return fmt.Errorf("invalid MH_CLOUD115_BATCH_COOLDOWN %q", v)
		}
		c.Cloud115BatchCooldown = d
	}
	if v, ok := lookupNonEmpty(lookup, "MH_CLOUD115_CIRCUIT_BREAK"); ok {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid MH_CLOUD115_CIRCUIT_BREAK %q", v)
		}
		c.Cloud115CircuitBreak = d
	}

	// Legacy MediaHub / Emby-Pulse environment variable overrides
	if v, ok := lookupNonEmpty(lookup, "EP_SYSTEM_DB"); ok {
		c.SystemDBPath = v
	}
	if v, ok := lookupNonEmpty(lookup, "DB_PATH"); ok {
		c.PlaybackReportingDB = v
		c.PlaybackDBSource = v
	}
	if v, ok := lookupNonEmpty(lookup, "EP_PLAYBACK_DB_SOURCE"); ok {
		c.PlaybackDBSource = v
	}
	if v, ok := lookupNonEmpty(lookup, "EP_PLAYBACK_DB_SNAPSHOT"); ok {
		c.PlaybackSnapshotPath = v
	}
	if v, ok := lookupNonEmpty(lookup, "EP_PLAYBACK_DB_SNAPSHOT_INTERVAL"); ok {
		d, err := parseDurationOrSeconds(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid EP_PLAYBACK_DB_SNAPSHOT_INTERVAL %q", v)
		}
		c.PlaybackSnapshotInterval = d
	}
	if v, ok := lookupNonEmpty(lookup, "EP_WEBHOOK_TOKEN"); ok {
		c.WebhookToken = v
	}
	if v, ok := lookupNonEmpty(lookup, "EP_WEBHOOK_ALLOW_QUERY_TOKEN"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid EP_WEBHOOK_ALLOW_QUERY_TOKEN %q", v)
		}
		c.WebhookAllowQueryToken = b
	}
	if v, ok := lookupNonEmpty(lookup, "MH_NOTIFY_DRY_RUN"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid MH_NOTIFY_DRY_RUN %q", v)
		}
		c.NotifyDryRun = b
	}
	if v, ok := lookupNonEmpty(lookup, "MH_STAGE2_DRY_RUN"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid MH_STAGE2_DRY_RUN %q", v)
		}
		c.Stage2DryRun = b
	}
	if v, ok := lookupNonEmpty(lookup, "MH_STAGE3_DRY_RUN"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid MH_STAGE3_DRY_RUN %q", v)
		}
		c.Stage3DryRun = b
	} else {
		c.Stage3DryRun = c.Stage2DryRun || c.NotifyDryRun
	}
	if v, ok := lookupNonEmpty(lookup, "EP_PRIVATE_MODE"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid EP_PRIVATE_MODE %q", v)
		}
		c.PrivateMode = b
	}
	if v, ok := lookupNonEmpty(lookup, "MH_BACKUP_DIR"); ok {
		c.BackupDir = v
	}
	if v, ok := lookupNonEmpty(lookup, "EP_LIBRARY_NOTIFY_EPISODE_QUIET_SECONDS"); ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid EP_LIBRARY_NOTIFY_EPISODE_QUIET_SECONDS %q", v)
		}
		c.EpisodeDebounceSeconds = n
	}
	if v, ok := lookupNonEmpty(lookup, "EP_LIBRARY_NOTIFY_DELETE_AFTER_SECONDS"); ok {
		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid EP_LIBRARY_NOTIFY_DELETE_AFTER_SECONDS %q", v)
		}
		c.NotifyDeleteAfterSeconds = n
	}
	if v, ok := lookup("MH_LIBRARY_NOTIFY_BLOCKED_IDS"); ok {
		c.LibraryNotifyBlockedIDs = splitCSV(v)
	}
	if v, ok := lookup("MH_PLAYBACK_NOTIFY_EXCLUDED_IDS"); ok {
		c.PlaybackNotifyExcludedIDs = splitCSV(v)
	}
	if v, ok := lookup("MH_LIBRARY_NOTIFY_MOSAIC_IDS"); ok {
		c.LibraryNotifyMosaicIDs = splitCSV(v)
	}
	if v, ok := lookupNonEmpty(lookup, "MH_TEMPLATES_DIR"); ok {
		c.TemplatesDir = v
	}
	if v, ok := lookup("MH_STATIC_DIRS"); ok {
		c.StaticDirs = splitCSV(v)
	}
	if v, ok := lookupNonEmpty(lookup, "MH_CHANGELOG_PATH"); ok {
		c.ChangelogPath = v
	}
	if v, ok := lookupNonEmpty(lookup, "HTTP_PROXY"); ok {
		c.ProxyURL = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_PROXY_URL"); ok {
		c.ProxyURL = v
	}
	if v, ok := lookupNonEmpty(lookup, "WECOM_PROXY_URL"); ok {
		c.WeComProxyURL = v
	}
	if v, ok := lookupNonEmpty(lookup, "MH_WECOM_PROXY_URL"); ok {
		c.WeComProxyURL = v
	}
	if v, ok := lookupNonEmpty(lookup, "EMBY_HOST"); ok {
		c.EmbyHost = v
	}
	if v, ok := lookupNonEmpty(lookup, "EMBY_API_KEY"); ok {
		c.EmbyAPIKey = v
	}
	if v, ok := lookupNonEmpty(lookup, "FBZ_HOST"); ok {
		c.FBZHost = v
	}
	if v, ok := lookupNonEmpty(lookup, "FBZ_API_KEY"); ok {
		c.FBZAPIKey = v
	}
	if v, ok := lookupNonEmpty(lookup, "FBZ_BRIDGE_URL"); ok {
		c.FBZBridgeURL = v
	}
	if v, ok := lookupNonEmpty(lookup, "FBZ_BRIDGE_TOKEN"); ok {
		c.FBZBridgeToken = v
	}
	if v, ok := lookupNonEmpty(lookup, "EP_EMBY_LINK_STYLE"); ok {
		c.EmbyLinkStyle = v
	}
	if v, ok := lookupNonEmpty(lookup, "EP_LEGACY_EMBY_USERS_DB"); ok {
		c.LegacyEmbyUsersDB = v
	}
	if v, ok := lookupNonEmpty(lookup, "TMDB_API_KEY"); ok {
		c.TMDBAPIKey = v
	}
	if v, ok := lookupNonEmpty(lookup, "MOVIEPILOT_URL"); ok {
		c.MoviePilotURL = v
	}
	if v, ok := lookupNonEmpty(lookup, "MOVIEPILOT_TOKEN"); ok {
		c.MoviePilotToken = v
	}
	if v, ok := lookupNonEmpty(lookup, "CMS_URL"); ok {
		c.CMSURL = v
	} else if c.CMSURL == "" {
		if v, ok := lookupNonEmpty(lookup, "EP_115_STRM_BASE_URL"); ok {
			c.CMSURL = v
		}
	}
	if v, ok := lookupNonEmpty(lookup, "CMS_TOKEN"); ok {
		c.CMSToken = v
	} else if v, ok := lookupNonEmpty(lookup, "CMS_API_KEY"); ok {
		c.CMSToken = v
	}
	if v, ok := lookupNonEmpty(lookup, "CMS_USERNAME"); ok {
		c.CMSUsername = v
	}
	if v, ok := lookupNonEmpty(lookup, "CMS_PASSWORD"); ok {
		c.CMSPassword = v
	}
	if v, ok := lookupNonEmpty(lookup, "CLOUD115_COOKIE"); ok {
		c.Cloud115Cookie = v
	} else if v, ok := lookupNonEmpty(lookup, "COOKIE_115"); ok {
		c.Cloud115Cookie = v
	}
	if v, ok := lookupNonEmpty(lookup, "QUARK_COOKIE"); ok {
		c.QuarkCookie = v
	}
	if v, ok := lookupNonEmpty(lookup, "WECOM_CORPID"); ok {
		c.WeComCorpID = v
	}
	if v, ok := lookupNonEmpty(lookup, "WECOM_SECRET"); ok {
		c.WeComSecret = v
	}
	if v, ok := lookupNonEmpty(lookup, "WECOM_AGENTID"); ok {
		c.WeComAgentID = v
	}
	if v, ok := lookupNonEmpty(lookup, "WECOM_CALLBACK_ENABLED"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid WECOM_CALLBACK_ENABLED")
		}
		c.WeComCallbackEnabled = b
	}
	if v, ok := lookup("WECOM_CALLBACK_TOKEN"); ok {
		c.WeComCallbackToken = strings.TrimSpace(v)
	}
	if v, ok := lookup("WECOM_CALLBACK_AES_KEY"); ok {
		c.WeComCallbackAESKey = strings.TrimSpace(v)
	}
	if v, ok := lookup("WECOM_ADMIN_USERS"); ok {
		c.WeComAdminUsers = strings.TrimSpace(v)
	}
	if v, ok := lookupNonEmpty(lookup, "WECOM_WEBHOOK"); ok {
		c.WeComWebhook = v
	}
	if v, ok := lookupNonEmpty(lookup, "EP_EMBY_LINK_BASE"); ok {
		c.EmbyPublicURL = extractEmbyPublicURL(v)
	}
	if v, ok := lookupNonEmpty(lookup, "LOCAL_AUTH_ENABLED"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid LOCAL_AUTH_ENABLED %q", v)
		}
		c.LocalAuthEnabled = b
	}
	if v, ok := lookupNonEmpty(lookup, "LOCAL_ADMIN_USERNAME"); ok {
		c.LocalAdminUsername = v
	}
	if v, ok := lookupNonEmpty(lookup, "LOCAL_ADMIN_PASSWORD"); ok {
		c.LocalAdminPassword = v
	}
	if v, ok := lookupNonEmpty(lookup, "JWT_SECRET"); ok {
		c.JWTSecret = v
	}
	if v, ok := lookupNonEmpty(lookup, "APP_VERSION"); ok {
		c.AppVersion = v
	}
	if v, ok := lookupNonEmpty(lookup, "TZ"); ok {
		c.Timezone = v
	}

	return nil
}

// Validate checks configuration invariants.
func (c *Config) Validate() error {
	if c.Port <= 0 || c.Port > 65535 {
		return fmt.Errorf("port out of range: %d", c.Port)
	}
	if c.LegacyUpstream != "" {
		u, err := url.Parse(c.LegacyUpstream)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("invalid legacy upstream URL %q", c.LegacyUpstream)
		}
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("data dir must not be empty")
	}
	if c.RoutesReloadInterval < MinRoutesReloadInterval || c.RoutesReloadInterval > MaxRoutesReloadInterval {
		return fmt.Errorf("routes reload interval %s out of range [%s, %s]", c.RoutesReloadInterval, MinRoutesReloadInterval, MaxRoutesReloadInterval)
	}
	if strings.TrimSpace(c.EdgeListen) != "" {
		if len(c.EdgeTrusted) == 0 {
			return fmt.Errorf("%w: MH_EDGE_TRUSTED must not be empty when MH_EDGE_LISTEN is enabled", ErrInvalidEdgeConfig)
		}
		if strings.TrimSpace(c.EdgeUpstream) == "" {
			return fmt.Errorf("%w: MH_EDGE_UPSTREAM must not be empty when MH_EDGE_LISTEN is enabled", ErrInvalidEdgeConfig)
		}
		if c.EdgeHeaderTimeout <= 0 {
			return fmt.Errorf("%w: MH_EDGE_HEADER_TIMEOUT must be positive", ErrInvalidEdgeConfig)
		}
		for _, entry := range c.EdgeTrusted {
			if err := validateIPOrCIDR(entry); err != nil {
				return fmt.Errorf("%w: invalid MH_EDGE_TRUSTED entry %q: %v", ErrInvalidEdgeConfig, entry, err)
			}
		}
	}
	if strings.TrimSpace(c.WebhookBridgeListen) != "" {
		if err := validateLoopbackListenAddr(c.WebhookBridgeListen); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidWebhookBridgeConfig, err)
		}
	}
	if c.PlaybackSnapshotInterval <= 0 {
		return fmt.Errorf("playback snapshot interval must be positive: %s", c.PlaybackSnapshotInterval)
	}
	return nil
}

// RedactedSummary returns a safe, secret-free summary map suitable for structured logs and /api/go/status.
// It guarantees no secret/token/password/cookie/webhook values are ever returned.
func (c *Config) RedactedSummary() map[string]any {
	legacyKeys := make([]string, 0, len(c.Raw))
	sensitiveKeyCount := 0
	redactedRaw := make(map[string]any, len(c.Raw))
	for k, v := range c.Raw {
		if logx.IsSensitiveKey(k) {
			sensitiveKeyCount++
			continue
		}
		legacyKeys = append(legacyKeys, k)
		redactedRaw[k] = redactValue(k, v)
	}
	sort.Strings(legacyKeys)

	return map[string]any{
		"listen_addr":                        c.ListenAddr(),
		"portal_listen":                      c.PortalListen,
		"legacy_upstream":                    sanitizeURL(c.LegacyUpstream),
		"edge_listen":                        c.EdgeListen,
		"edge_upstream":                      c.EdgeUpstream,
		"edge_trusted":                       append([]string(nil), c.EdgeTrusted...),
		"edge_header_timeout":                c.EdgeHeaderTimeout.String(),
		"webhook_bridge_listen":              c.WebhookBridgeListen,
		"webhook_bridge_upstream":            sanitizeURL(c.WebhookBridgeUpstream),
		"takeover_prefixes":                  append([]string(nil), c.TakeoverPrefixes...),
		"routes_file":                        c.RoutesFile,
		"routes_reload_interval":             c.RoutesReloadInterval.String(),
		"status_allow_remote":                c.StatusAllowRemote,
		"pulse_url":                          sanitizeURL(c.PulseURL),
		"data_dir":                           c.DataDir,
		"config_dir":                         c.ConfigDir,
		"config_file":                        c.ConfigFile,
		"config_loaded":                      c.ConfigLoaded,
		"system_db_path":                     c.SystemDBPath,
		"playback_reporting_db":              c.PlaybackReportingDB,
		"playback_db_source":                 c.PlaybackDBSource,
		"playback_snapshot_path":             c.PlaybackSnapshotPath,
		"playback_snapshot_interval":         c.PlaybackSnapshotInterval.String(),
		"telemetry_retention_days":           c.TelemetryRetentionDays,
		"templates_dir":                      c.TemplatesDir,
		"static_dirs":                        append([]string(nil), c.StaticDirs...),
		"changelog_path":                     c.ChangelogPath,
		"notify_dry_run":                     c.NotifyDryRun,
		"stage2_dry_run":                     c.Stage2DryRun,
		"stage3_dry_run":                     c.Stage3DryRun,
		"private_mode":                       c.PrivateMode,
		"backup_dir":                         c.BackupDir,
		"webhook_allow_query_token":          c.WebhookAllowQueryToken,
		"episode_debounce_seconds":           c.EpisodeDebounceSeconds,
		"notify_delete_after_seconds":        c.NotifyDeleteAfterSeconds,
		"library_notify_blocked_ids_count":   len(c.LibraryNotifyBlockedIDs),
		"playback_notify_excluded_ids_count": len(c.PlaybackNotifyExcludedIDs),
		"library_notify_mosaic_ids_count":    len(c.LibraryNotifyMosaicIDs),
		"notify_channels_count":              len(c.NotifyChannels),
		"library_notify_channels":            append([]string(nil), c.LibraryNotifyChannels...),
		"enable_notify":                      c.EnableNotify,
		"enable_library_notify":              c.EnableLibraryNotify,
		"notify_user_login":                  c.NotifyUserLogin,
		"notify_item_deleted":                c.NotifyItemDeleted,
		"proxy_url":                          sanitizeURL(c.ProxyURL),
		"wecom_proxy_url":                    sanitizeURL(c.WeComProxyURL),
		"queue_concurrency":                  c.QueueConcurrency,
		"cloud115_batch_size":                c.Cloud115BatchSize,
		"cloud115_batch_cooldown":            c.Cloud115BatchCooldown.String(),
		"cloud115_circuit_break":             c.Cloud115CircuitBreak.String(),
		"log_level":                          c.LogLevel,
		"log_format":                         c.LogFormat,
		"app_version":                        c.AppVersion,
		"timezone":                           c.Timezone,
		"emby_host":                          sanitizeURL(c.EmbyHost),
		"emby_public_url":                    sanitizeURL(c.EmbyPublicURL),
		"fbz_bridge_configured":              strings.TrimSpace(c.FBZBridgeURL) != "",
		"moviepilot_url":                     sanitizeURL(c.MoviePilotURL),
		"cms_url":                            sanitizeURL(c.CMSURL),
		"local_auth_enabled":                 c.LocalAuthEnabled,
		"local_admin_username":               c.LocalAdminUsername,
		"excluded_libraries_count":           len(c.ExcludedLibraries),
		"secrets_present": map[string]bool{
			"emby_api_key":         c.EmbyAPIKey != "",
			"fbz_bridge_token":     c.FBZBridgeToken != "",
			"tmdb_api_key":         c.TMDBAPIKey != "",
			"moviepilot_token":     c.MoviePilotToken != "",
			"cms_token":            c.CMSToken != "",
			"cms_password":         c.CMSPassword != "",
			"cms_credentials":      c.CMSToken != "" || (c.CMSUsername != "" && c.CMSPassword != ""),
			"cloud115_cookie":      c.Cloud115Cookie != "",
			"quark_cookie":         c.QuarkCookie != "",
			"tg_bot_token":         c.TGBotToken != "",
			"wecom_secret":         c.WeComSecret != "",
			"wecom_webhook":        c.WeComWebhook != "",
			"webhook_token":        c.WebhookToken != "",
			"jwt_secret":           c.JWTSecret != "",
			"local_admin_password": c.LocalAdminPassword != "",

			"wecom_callback_token":   c.WeComCallbackToken != "",
			"wecom_callback_aes_key": c.WeComCallbackAESKey != "",
		},
		"legacy_config_key_count":           len(c.Raw),
		"legacy_config_sensitive_key_count": sensitiveKeyCount,
		"legacy_config_keys":                legacyKeys,
		"legacy_config_redacted":            redactedRaw,
	}
}

func redactValue(key string, v any) any {
	if logx.IsSensitiveKey(key) {
		return logx.RedactedValue
	}
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for mk, mv := range val {
			out[mk] = redactValue(mk, mv)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactValue(key, item)
		}
		return out
	case string:
		if strings.HasPrefix(val, "http://") || strings.HasPrefix(val, "https://") {
			return sanitizeURL(val)
		}
		return val
	default:
		return v
	}
}

func sanitizeURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return logx.RedactedValue
	}
	if u.User != nil {
		u.User = url.User(logx.RedactedValue)
	}
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			if logx.IsSensitiveKey(k) {
				q.Set(k, logx.RedactedValue)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func lookupNonEmpty(lookup func(string) (string, bool), key string) (string, bool) {
	v, ok := lookup(key)
	if !ok {
		return "", false
	}
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

func extractEmbyPublicURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Legacy MediaHub config.json may store emby_public_url as a JSON array of line objects:
	// [{"name":"主","url":"https://emby.example.com","is_main":true}, ...]
	if strings.HasPrefix(s, "[") {
		var lines []struct {
			URL    string `json:"url"`
			IsMain bool   `json:"is_main"`
		}
		if err := json.Unmarshal([]byte(s), &lines); err == nil && len(lines) > 0 {
			for _, item := range lines {
				if item.IsMain && strings.TrimSpace(item.URL) != "" {
					return strings.TrimSpace(item.URL)
				}
			}
			for _, item := range lines {
				if strings.TrimSpace(item.URL) != "" {
					return strings.TrimSpace(item.URL)
				}
			}
		}
	}
	return s
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if raw, ok := m[k]; ok && raw != nil {
			switch v := raw.(type) {
			case string:
				if strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			case float64:
				return strconv.FormatInt(int64(v), 10)
			}
		}
	}
	return ""
}

func firstBool(m map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		if raw, ok := m[k]; ok && raw != nil {
			switch v := raw.(type) {
			case bool:
				return v, true
			case string:
				if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
					return b, true
				}
			}
		}
	}
	return false, false
}

func firstInt(m map[string]any, keys ...string) (int, bool) {
	for _, k := range keys {
		if raw, ok := m[k]; ok && raw != nil {
			switch v := raw.(type) {
			case float64:
				return int(v), true
			case int:
				return v, true
			case string:
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
					return n, true
				}
			}
		}
	}
	return 0, false
}

func firstStringSlice(m map[string]any, keys ...string) []string {
	for _, k := range keys {
		raw, ok := m[k]
		if !ok || raw == nil {
			continue
		}
		switch v := raw.(type) {
		case []any:
			out := make([]string, 0, len(v))
			for _, item := range v {
				switch iv := item.(type) {
				case string:
					if strings.TrimSpace(iv) != "" {
						out = append(out, strings.TrimSpace(iv))
					}
				case float64:
					out = append(out, strconv.FormatInt(int64(iv), 10))
				}
			}
			if len(out) > 0 {
				return out
			}
		case string:
			if strings.TrimSpace(v) != "" {
				return splitCSV(v)
			}
		}
	}
	return nil
}

func normalizePrefixes(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		p := strings.TrimSpace(item)
		if p == "" {
			continue
		}
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		if _, exists := seen[p]; !exists {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	return out
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseDurationOrSeconds(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if secs, err := strconv.ParseFloat(s, 64); err == nil {
		return time.Duration(secs * float64(time.Second)), nil
	}
	return time.ParseDuration(s)
}

func validateIPOrCIDR(entry string) error {
	s := strings.TrimSpace(entry)
	if s == "" {
		return errors.New("empty entry")
	}
	if strings.Contains(s, "/") {
		_, err := netip.ParsePrefix(s)
		return err
	}
	_, err := netip.ParseAddr(s)
	return err
}

// validateLoopbackListenAddr verifies that addr is host:port bound strictly to 127.0.0.1, ::1, or localhost.
func validateLoopbackListenAddr(addr string) error {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return errors.New("empty listen address")
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return fmt.Errorf("invalid host:port %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("invalid port %q", portStr)
	}
	h := strings.ToLower(strings.TrimSpace(strings.Trim(host, "[]")))
	if h == "" {
		return fmt.Errorf("host must be loopback (127.0.0.1, ::1, or localhost), got wildcard %q", addr)
	}
	if h == "localhost" {
		return nil
	}
	ip, err := netip.ParseAddr(h)
	if err != nil {
		return fmt.Errorf("host %q must be loopback (127.0.0.1, ::1, or localhost)", host)
	}
	ip = ip.Unmap()
	if ip == netip.MustParseAddr("127.0.0.1") || ip == netip.MustParseAddr("::1") {
		return nil
	}
	return fmt.Errorf("host %q is not a loopback address (must be 127.0.0.1, ::1, or localhost)", host)
}

func parseStringSliceField(raw map[string]any, key string) []string {
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	switch val := v.(type) {
	case string:
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return nil
		}
		if strings.HasPrefix(trimmed, "[") {
			var parsed []string
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				out := make([]string, 0, len(parsed))
				for _, item := range parsed {
					if s := strings.TrimSpace(item); s != "" {
						out = append(out, s)
					}
				}
				return out
			}
		}
		return splitCSV(trimmed)
	case []any:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	case []string:
		out := make([]string, 0, len(val))
		for _, item := range val {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	default:
		return nil
	}
}

func parseNotifyChannelsField(raw map[string]any, key string) []NotifyChannelConfig {
	v, ok := raw[key]
	if !ok || v == nil {
		return nil
	}
	var payload []byte
	switch val := v.(type) {
	case string:
		trimmed := strings.TrimSpace(val)
		if trimmed == "" {
			return nil
		}
		payload = []byte(trimmed)
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return nil
		}
		payload = b
	}
	var rawEntries []map[string]any
	if err := json.Unmarshal(payload, &rawEntries); err != nil {
		return nil
	}
	out := make([]NotifyChannelConfig, 0, len(rawEntries))
	for _, entry := range rawEntries {
		chatID := strings.TrimSpace(firstString(entry, "chat_id"))
		if chatID == "" {
			continue
		}
		enabled := true
		if b, ok := firstBool(entry, "enabled"); ok {
			enabled = b
		}
		notifyTypes := parseStringSliceField(entry, "notify_types")
		out = append(out, NotifyChannelConfig{
			ChatID:      chatID,
			Name:        strings.TrimSpace(firstString(entry, "name")),
			Platform:    strings.TrimSpace(firstString(entry, "platform")),
			Enabled:     enabled,
			NotifyTypes: notifyTypes,
		})
	}
	return out
}
