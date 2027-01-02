package plugins

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/aiying"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/hhkan"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/throttle"
)

// Option configures a plugins Service instance.
type Option func(*Service)

// WithDB wires reader and writer handles for mediahub.db persistence.
func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.dbReader = reader
		s.dbWriter = writer
	}
}

// WithSecretKey sets the explicit key used for AES-256-GCM encryption at rest of plugin secrets.
// When absent, saving any non-empty sensitive config field fails closed with ErrEncryptionKeyRequired.
func WithSecretKey(key []byte) Option {
	return func(s *Service) {
		if len(key) > 0 {
			s.secretKey = append([]byte(nil), key...)
		}
	}
}

// WithDryRun forces all plugin actions into non-mutating DryRun mode regardless of request flags.
func WithDryRun(dryRun bool) Option {
	return func(s *Service) {
		s.dryRun = dryRun
	}
}

// WithThrottle injects the shared single-point 115 anti-risk BatchThrottle.
func WithThrottle(bt *throttle.BatchThrottle) Option {
	return func(s *Service) {
		if bt != nil {
			s.throttle = bt
		}
	}
}

// WithBackupDir sets the root directory allowed for user_backup export, list, upload, download, and restore.
func WithBackupDir(dir string) Option {
	return func(s *Service) {
		s.backupDir = strings.TrimSpace(dir)
	}
}

// WithEmbyRestarter is a backward-compatible no-op stub kept so callers wiring
// EmbyRestarter continue to compile cleanly after emby_restart removal.
func WithEmbyRestarter(_ EmbyRestarter) Option {
	return func(*Service) {}
}

// WithCloud115Client injects the 115 Cloud Drive client.
func WithCloud115Client(c Cloud115Client) Option {
	return func(s *Service) { s.cloud115 = c }
}

// WithQuarkClient injects the Quark Pan client.
func WithQuarkClient(c QuarkClient) Option {
	return func(s *Service) { s.quark = c }
}

// WithCloud115CookieObserver registers a callback invoked when the 115 cookie is hydrated or updated.
func WithCloud115CookieObserver(fn func(cookie string)) Option {
	return func(s *Service) { s.cloud115CookieObserver = fn }
}

// WithQuarkCookieObserver registers a callback invoked when the Quark cookie is hydrated or updated.
func WithQuarkCookieObserver(fn func(cookie string)) Option {
	return func(s *Service) { s.quarkCookieObserver = fn }
}

// WithStorageRoutingObserver registers a callback invoked after FBZ default storage routing is saved.
func WithStorageRoutingObserver(fn func(ctx context.Context, cfg HDHiveFBZStorageRoutingConfig)) Option {
	return func(s *Service) { s.storageRoutingObserver = fn }
}

// WithEmbyRestartHTTPClient is a backward-compatible no-op stub kept after emby_restart removal.
func WithEmbyRestartHTTPClient(_ *http.Client) Option {
	return func(*Service) {}
}

// WithCMSClient injects the CMS .strm rebuild callback client.
func WithCMSClient(c CMSClient) Option {
	return func(s *Service) { s.cms = c }
}

// WithTelegramClient injects the Telegram channel reader client.
func WithTelegramClient(c TelegramClient) Option {
	return func(s *Service) { s.telegram = c }
}

// WithGapMatcher injects the gap/request matching provider for tg_channel_monitor.
func WithGapMatcher(m GapMatcher) Option {
	return func(s *Service) { s.gapMatcher = m }
}

// WithHDHiveClient injects the HDHive upstream client.
func WithHDHiveClient(c HDHiveClient) Option {
	return func(s *Service) { s.hdhive = c }
}

// WithNotifier injects the notification sender for view_report.
func WithNotifier(n Notifier) Option {
	return func(s *Service) { s.notifier = n }
}

// WithUserDirectory injects the user directory for user_backup.
func WithUserDirectory(d UserDirectory) Option {
	return func(s *Service) { s.users = d }
}

// WithCollectionSyncer is a backward-compatible no-op stub kept after smart_collections removal.
func WithCollectionSyncer(_ CollectionSyncer) Option {
	return func(*Service) {}
}

// WithReportProvider injects the viewing report analytics provider.
func WithReportProvider(p ReportProvider) Option {
	return func(s *Service) { s.reports = p }
}

// WithLibraryLister injects an optional media-library lister used to populate
// view_report's exclude_libraries multiselect options dynamically.
func WithLibraryLister(fn func(ctx context.Context) ([]map[string]any, error)) Option {
	return func(s *Service) { s.libraryLister = fn }
}

// WithServerTypeProvider injects an optional provider returning the configured
// media server type ("emby", "jellyfin", or "fbz") for server-aware plugin UX.
func WithServerTypeProvider(fn func(ctx context.Context) string) Option {
	return func(s *Service) { s.serverTypeProvider = fn }
}

// WithClock overrides the clock for deterministic testing.
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.nowFn = now
		}
	}
}

// WithLogger injects a structured logger.
func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) { s.logger = logger }
}

// WithTemplatesDir configures the external templates directory used to serve bundled plugin panel HTML.
func WithTemplatesDir(dir string) Option {
	return func(s *Service) { s.templatesDir = strings.TrimSpace(dir) }
}

// HHKanRuntimeConfig supplies hhkan runtime configuration from resourcehub as the single source of truth.
type HHKanRuntimeConfig struct {
	Enabled          bool
	BaseURL          string
	Token            string
	DefaultLimit     int
	ProbeMax         int
	TimeoutSeconds   int
	OfflineTargetCID string
	OfflineDryRun    bool
	AllowWholeSeason bool
}

// HHKanConfigProvider returns hhkan's live configuration and enabled state.
type HHKanConfigProvider func(ctx context.Context) (HHKanRuntimeConfig, error)

// WithHHKanConfigProvider injects a resourcehub-backed hhkan config provider at construction time.
func WithHHKanConfigProvider(fn HHKanConfigProvider) Option {
	return func(s *Service) { s.hhkanConfigProvider = fn }
}

// SetHHKanConfigProvider wires or replaces the resourcehub-backed hhkan config provider at runtime.
func (s *Service) SetHHKanConfigProvider(fn HHKanConfigProvider) {
	if s == nil {
		return
	}
	s.hhkanProviderMu.Lock()
	s.hhkanConfigProvider = fn
	s.hhkanProviderMu.Unlock()
}

// SetHHKanMagnetCache wires shared persistent magnet cache callbacks onto the built-in hhkan client.
func (s *Service) SetHHKanMagnetCache(
	load func(ctx context.Context, magnetID string) (hhkan.MagnetResult, bool),
	save func(ctx context.Context, magnetID string, res hhkan.MagnetResult),
) {
	if s == nil || s.hhkanNative == nil {
		return
	}
	s.hhkanNative.SetMagnetCache(load, save)
}

func (s *Service) getHHKanConfigProvider() HHKanConfigProvider {
	if s == nil {
		return nil
	}
	s.hhkanProviderMu.RLock()
	fn := s.hhkanConfigProvider
	s.hhkanProviderMu.RUnlock()
	return fn
}

// Service implements the 14-plugin registry, lifecycle management, and plugin domain operations.
type Service struct {
	dbReader *sql.DB
	dbWriter *sql.DB
	store    *Store

	secretKey    []byte
	cipher       secretCipher
	dryRun       bool
	backupDir    string
	templatesDir string

	throttle *throttle.BatchThrottle
	nowFn    func() time.Time
	logger   *logx.Logger

	cloud115               Cloud115Client
	quark                  QuarkClient
	cloud115CookieObserver func(cookie string)
	quarkCookieObserver    func(cookie string)
	storageRoutingObsMu    sync.RWMutex
	storageRoutingObserver func(ctx context.Context, cfg HDHiveFBZStorageRoutingConfig)
	cms                    CMSClient
	telegram               TelegramClient
	gapMatcher             GapMatcher
	tgScanMu               sync.Mutex
	tgWorkerMu             sync.Mutex
	tgWorkerStop           func()
	tgWorkerDone           <-chan struct{}
	tgGapProcessor         func(context.Context, resources.TGRelease, bool) (resources.TGGapStatus, error)
	gapUnlockMu            sync.Mutex
	gapUnlockInFlight      map[string]struct{}
	hdhivePointsMu         sync.Mutex
	hdhivePaidBlockedUntil time.Time
	hdhive                 HDHiveClient
	hdhiveDirect           HDHiveClient
	hdhiveOAuthHTTPClient  *http.Client
	notifier               Notifier
	users                  UserDirectory
	reports                ReportProvider
	libraryLister          func(ctx context.Context) ([]map[string]any, error)
	serverTypeProvider     func(ctx context.Context) string

	onHDHiveIngestSuccess func(string)

	registryOrder []string
	registryMap   map[string]PluginDefinition

	aiying              aiyingRuntime
	hhkanNative         *hhkan.NativeClient
	hhkanProviderMu     sync.RWMutex
	hhkanConfigProvider HHKanConfigProvider
	configMu            sync.Mutex
	fbzCheckinSyncMu    sync.Mutex
	compat              *compatStore

	hdhiveAutoMu      sync.Mutex
	hdhiveAutoCancel  context.CancelFunc
	catFolderMu       sync.Mutex
	catFolders        map[string]cloud115CatEntry
	catInflight       map[string]*cloud115CatCall
	hdhiveAutoWG      sync.WaitGroup
	hdhiveAutoLastDay string
	hdhiveAutoRunning bool

	cloud115RelayMu      sync.Mutex
	cloud115RelayDigest  string
	cloud115RelayClient  cloud115.RelayWorkerClient
	cloud115RelayFactory func(cookie string) cloud115.RelayWorkerClient

	relayBgMu               sync.Mutex
	relayBgStopped          bool
	relayBgActive           map[string]struct{}
	relayBgCtx              context.Context
	relayBgCancel           context.CancelFunc
	relayBgWG               sync.WaitGroup
	relayBgVerifyInterval   time.Duration
	relayBgVerifyTimeout    time.Duration
	relaySyncVerifyInterval time.Duration
	relaySyncVerifyTimeout  time.Duration
	relayShareSettleDelay   time.Duration
}

// NewService constructs a plugins Service. Zero-argument NewService() works in memory with safe DryRun defaults.
func NewService(opts ...Option) *Service {
	s := &Service{
		nowFn:         func() time.Time { return time.Now().UTC() },
		registryMap:   make(map[string]PluginDefinition),
		hhkanNative:   hhkan.NewNative(30 * time.Second),
		relayBgActive: make(map[string]struct{}),
	}
	s.relayBgCtx, s.relayBgCancel = context.WithCancel(context.Background())
	s.aiying.lifetime, s.aiying.stop = context.WithCancel(context.Background())
	s.aiying.engine = aiying.NewEngine(s.aiying.connections.Open)
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.aiying.engine.SetLogger(s.logger)
	if s.nowFn != nil && s.aiying.engine != nil {
		s.aiying.engine.SetClock(s.nowFn)
	}
	s.cipher = newSecretCipher(s.secretKey)
	s.store = NewStore(s.dbReader, s.dbWriter, s.nowFn)
	if s.dbWriter != nil {
		s.aiying.engine.SetQuotaRecorder(s.recordAiyingQuota)
	}
	s.compat = newCompatStore(s.dbReader, s.dbWriter, s.nowFn)
	if s.throttle == nil {
		s.throttle = throttle.NewBatchThrottle(throttle.Config{
			BatchSize:     5,
			BatchCooldown: 60 * time.Second,
			NowFunc:       s.nowFn,
		})
	}
	for _, def := range builtinRegistry() {
		s.registryOrder = append(s.registryOrder, def.ID)
		s.registryMap[def.ID] = def
	}
	return s
}

// EnsureSchema idempotently initializes all plugin SQLite tables and seeds the 14 plugins.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if err := s.store.EnsureSchema(ctx); err != nil {
		return err
	}
	if s.compat != nil {
		return s.compat.ensureSchema(ctx)
	}
	return nil
}

// GetCloud115Cookie returns the currently stored and decrypted 115 cookie from the cloud115 plugin.
// Intended solely for internal Go services (never serialized to HTTP responses or logs).
func (s *Service) GetCloud115Cookie(ctx context.Context) string {
	if s == nil || s.store == nil {
		return ""
	}
	row, err := s.store.getRawConfig(ctx, "cloud115")
	if err != nil {
		return ""
	}
	for _, key := range []string{"cookie", "cloud115_cookie", "115_cookie"} {
		if raw, ok := row.Config[key].(string); ok && strings.TrimSpace(raw) != "" {
			if plain := s.decryptCloud115Secret(raw); plain != "" {
				return plain
			}
		}
	}
	return ""
}

// HydrateRuntimeCookies decrypts persisted cloud115/quark115 cookies (supporting enc:v1: and ENC2:)
// and pushes non-empty values to registered runtime observers without overwriting startup env values
// when the stored row is still an empty seed.
func (s *Service) HydrateRuntimeCookies(ctx context.Context) {
	if s == nil {
		return
	}
	if s.cloud115CookieObserver != nil {
		if row, err := s.store.getRawConfig(ctx, "cloud115"); err == nil {
			for _, key := range []string{"cookie", "cloud115_cookie", "115_cookie"} {
				if raw, ok := row.Config[key].(string); ok && strings.TrimSpace(raw) != "" {
					if plain := s.decryptCloud115Secret(raw); plain != "" {
						s.cloud115CookieObserver(plain)
						break
					}
				}
			}
		}
	}
	if s.quarkCookieObserver != nil {
		if row, err := s.store.getRawConfig(ctx, "quark115"); err == nil {
			for _, key := range []string{"quark_cookie", "cookie"} {
				if raw, ok := row.Config[key].(string); ok && strings.TrimSpace(raw) != "" {
					if plain := s.decryptCloud115Secret(raw); plain != "" {
						s.quarkCookieObserver(plain)
						break
					}
				}
			}
		}
	}
}

func incomingTouchesAnyKey(incoming map[string]any, keys ...string) bool {
	if len(incoming) == 0 {
		return false
	}
	for k := range incoming {
		lk := strings.ToLower(strings.TrimSpace(k))
		for _, target := range keys {
			if lk == target {
				return true
			}
		}
	}
	return false
}

// DryRun reports whether service-wide forced DryRun mode is enabled.
func (s *Service) DryRun() bool {
	return s != nil && s.dryRun
}

func (s *Service) mediaServerType(ctx context.Context) string {
	if s != nil && s.serverTypeProvider != nil {
		switch strings.ToLower(strings.TrimSpace(s.serverTypeProvider(ctx))) {
		case "fbz":
			return "fbz"
		case "jellyfin":
			return "jellyfin"
		case "emby":
			return "emby"
		}
	}
	return "emby"
}

func (s *Service) resolveDryRun(reqDryRun *bool) bool {
	if s.dryRun {
		return true
	}
	return boolPtrVal(reqDryRun, true)
}

func (s *Service) lookupDef(id string) (PluginDefinition, bool) {
	def, ok := s.registryMap[strings.TrimSpace(id)]
	return def, ok
}

// ListPlugins returns plugin-center visible plugins merged with persisted enable/retired states.
func (s *Service) ListPlugins(ctx context.Context) ([]PluginDefinition, error) {
	states, err := s.store.getAllStates(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PluginDefinition, 0, len(s.registryOrder))
	for _, id := range s.registryOrder {
		def := s.registryMap[id]
		if def.HiddenInCenter {
			continue
		}
		if st, ok := states[id]; ok {
			def.Enabled = st.Enabled && !def.Retired
			def.UpdatedAt = st.UpdatedAt
		}
		if def.Retired {
			def.Enabled = false
		}
		out = append(out, s.enrichPlugin(ctx, def))
	}
	return out, nil
}

// GetPlugin returns a single plugin definition with live state.
func (s *Service) GetPlugin(ctx context.Context, id string) (PluginDefinition, error) {
	def, ok := s.lookupDef(id)
	if !ok {
		return PluginDefinition{}, fmt.Errorf("%w: plugin %q", ErrNotFound, id)
	}
	states, err := s.store.getAllStates(ctx)
	if err != nil {
		return PluginDefinition{}, err
	}
	if st, exists := states[def.ID]; exists {
		def.Enabled = st.Enabled && !def.Retired
		def.UpdatedAt = st.UpdatedAt
	}
	if def.Retired {
		def.Enabled = false
	}
	return s.enrichPlugin(ctx, def), nil
}

// EnablePlugin enables a non-retired plugin. Attempting to enable a retired plugin (e.g. re0_to_fcloudpan)
// fails with ErrPluginRetired.
func (s *Service) EnablePlugin(ctx context.Context, id string) (PluginDefinition, error) {
	def, ok := s.lookupDef(id)
	if !ok {
		return PluginDefinition{}, fmt.Errorf("%w: plugin %q", ErrNotFound, id)
	}
	if def.Retired {
		s.store.appendLog(ctx, def.ID, "warn", "blocked attempt to enable retired plugin")
		return PluginDefinition{}, fmt.Errorf("%w: %s", ErrPluginRetired, def.ID)
	}
	if def.ID == aiyingID {
		s.aiying.mu.Lock()
		defer s.aiying.mu.Unlock()
	}
	st, err := s.store.setPluginEnabled(ctx, def.ID, true)
	if err != nil {
		return PluginDefinition{}, err
	}
	def.Enabled = st.Enabled
	def.UpdatedAt = st.UpdatedAt
	s.store.appendLog(ctx, def.ID, "info", "plugin enabled")
	return def, nil
}

// DisablePlugin disables an existing plugin.
func (s *Service) DisablePlugin(ctx context.Context, id string) (PluginDefinition, error) {
	def, ok := s.lookupDef(id)
	if !ok {
		return PluginDefinition{}, fmt.Errorf("%w: plugin %q", ErrNotFound, id)
	}
	if def.Retired {
		def.Enabled = false
		return def, nil
	}
	if def.ID == aiyingID {
		s.aiying.engine.Cancel()
		s.aiying.mu.Lock()
		defer s.aiying.mu.Unlock()
		s.aiying.pending = nil
		s.clearAiyingCache()
	}
	st, err := s.store.setPluginEnabled(ctx, def.ID, false)
	if err != nil {
		return PluginDefinition{}, err
	}
	def.Enabled = st.Enabled
	def.UpdatedAt = st.UpdatedAt
	if def.ID == aiyingID {
		s.aiying.connections.Reset()
	}
	s.store.appendLog(ctx, def.ID, "info", "plugin disabled")
	return def, nil
}

// TogglePlugin flips a plugin's enabled state; enabling a retired plugin is rejected with ErrPluginRetired.
func (s *Service) TogglePlugin(ctx context.Context, id string, explicitEnable *bool) (PluginDefinition, error) {
	cur, err := s.GetPlugin(ctx, id)
	if err != nil {
		return PluginDefinition{}, err
	}
	target := !cur.Enabled
	if explicitEnable != nil {
		target = *explicitEnable
	}
	if target {
		return s.EnablePlugin(ctx, id)
	}
	return s.DisablePlugin(ctx, id)
}

// Quark115Enabled reports whether the quark115 bridge and cloud115 plugin are both
// enabled and the Quark client is configured.
func (s *Service) Quark115Enabled(ctx context.Context) bool {
	if s == nil || s.quark == nil || !s.quark.Configured() {
		return false
	}
	quarkDef, err := s.GetPlugin(ctx, "quark115")
	if err != nil || !quarkDef.Enabled {
		return false
	}
	cloudDef, err := s.GetPlugin(ctx, "cloud115")
	return err == nil && cloudDef.Enabled
}

// GetPluginConfig returns the strictly sanitized plugin configuration (secrets redacted to has_<field> + mask).
func (s *Service) GetPluginConfig(ctx context.Context, id string) (PluginConfigView, error) {
	def, err := s.GetPlugin(ctx, id)
	if err != nil {
		return PluginConfigView{}, err
	}
	row, err := s.store.getRawConfig(ctx, def.ID)
	if err != nil {
		return PluginConfigView{}, err
	}
	config := sanitizeConfigMap(row.Config, s.cipher)
	if def.ID == aiyingID {
		config = s.aiyingConfigView(row.Config, def.Enabled)
	}
	if def.ID == "hdhive" {
		normalizeHDHiveSanitizedConfig(config)
	}
	return PluginConfigView{
		PluginID:  def.ID,
		Enabled:   def.Enabled,
		Retired:   def.Retired,
		Config:    config,
		UpdatedBy: row.UpdatedBy,
		UpdatedAt: row.UpdatedAt,
	}, nil
}

// SavePluginConfig updates a plugin's configuration, preserving omitted/placeholder secrets
// and encrypting new secrets with AES-256-GCM (fail-closed if no encryption key is configured).
func (s *Service) SavePluginConfig(ctx context.Context, id string, incoming map[string]any, actor string) (PluginConfigView, error) {
	if strings.EqualFold(strings.TrimSpace(id), aiyingID) {
		s.aiying.mu.Lock()
		defer s.aiying.mu.Unlock()
		return s.saveAiyingConfigLocked(ctx, incoming, actor)
	}
	def, err := s.GetPlugin(ctx, id)
	if err != nil {
		return PluginConfigView{}, err
	}
	if def.Retired {
		return PluginConfigView{}, fmt.Errorf("%w: %s config is read-only", ErrPluginRetired, def.ID)
	}
	if incoming == nil {
		return PluginConfigView{}, fmt.Errorf("%w: config object is required", ErrInvalidArgument)
	}

	s.configMu.Lock()

	existingRow, err := s.store.getRawConfig(ctx, def.ID)
	if err != nil {
		s.configMu.Unlock()
		return PluginConfigView{}, err
	}
	prevConfig := cloneMap(existingRow.Config)
	effectiveIncoming := incoming
	if def.ID == "hdhive" {
		effectiveIncoming = sanitizeIncomingHDHiveConfig(incoming)
	}
	merged, err := mergeAndEncryptConfigMap(existingRow.Config, effectiveIncoming, s.cipher)
	if err != nil {
		s.configMu.Unlock()
		return PluginConfigView{}, err
	}
	if def.ID == "hdhive" {
		stripLegacyHDHiveConfigKeys(merged)
		normalizeHDHiveAccountSource(merged)
	}
	if def.ID == "cloud115" {
		if rawTimeout, exists := merged["relay_offline_poll_timeout_sec"]; exists && rawTimeout != nil {
			merged["relay_offline_poll_timeout_sec"] = clampCloud115RelayPollTimeoutSec(rawTimeout)
		}
	}
	if def.ID == "view_report" {
		for _, multiKey := range []string{"exclude_types", "exclude_libraries"} {
			if rawCSV, ok := merged[multiKey].(string); ok {
				parts := make([]any, 0)
				for _, seg := range strings.Split(rawCSV, ",") {
					if trimmed := strings.TrimSpace(seg); trimmed != "" {
						parts = append(parts, trimmed)
					}
				}
				merged[multiKey] = parts
			}
		}
	}
	saved, err := s.store.saveRawConfig(ctx, def.ID, merged, strings.TrimSpace(actor))
	if err != nil {
		s.configMu.Unlock()
		return PluginConfigView{}, err
	}
	if def.ID == "cloud115" {
		s.invalidateCloud115RelayClient()
		if s.cloud115CookieObserver != nil && incomingTouchesAnyKey(incoming, "cookie", "clear_cookie", "clear_secrets") {
			rawCookie, _ := saved.Config["cookie"].(string)
			s.cloud115CookieObserver(s.decryptCloud115Secret(rawCookie))
		}
	}
	if def.ID == "quark115" {
		if s.quarkCookieObserver != nil && incomingTouchesAnyKey(incoming, "quark_cookie", "clear_quark_cookie", "clear_secrets") {
			rawCookie, _ := saved.Config["quark_cookie"].(string)
			s.quarkCookieObserver(s.decryptCloud115Secret(rawCookie))
		}
	}
	if def.ID == "hdhive" {
		s.clearHDHiveInsufficientPoints()
	}
	s.configMu.Unlock()

	if def.ID == "hdhive" {
		s.syncLocalHDHiveConfigToFBZPrimarySlot(ctx, prevConfig, effectiveIncoming, saved.Config)
	}
	s.store.appendLog(ctx, def.ID, "info", "configuration updated")
	config := sanitizeConfigMap(saved.Config, s.cipher)
	if def.ID == "hdhive" {
		normalizeHDHiveSanitizedConfig(config)
	}
	return PluginConfigView{
		PluginID:  def.ID,
		Enabled:   def.Enabled,
		Retired:   def.Retired,
		Config:    config,
		UpdatedBy: saved.UpdatedBy,
		UpdatedAt: saved.UpdatedAt,
	}, nil
}

// ListPluginLogs returns persisted logs for a plugin.
func (s *Service) ListPluginLogs(ctx context.Context, id, level string, limit int) ([]PluginLogEntry, error) {
	if _, ok := s.lookupDef(id); !ok {
		return nil, fmt.Errorf("%w: plugin %q", ErrNotFound, id)
	}
	return s.store.listLogs(ctx, id, level, limit)
}

// ClearPluginLogs deletes persisted logs for a plugin.
func (s *Service) ClearPluginLogs(ctx context.Context, id string) error {
	if _, ok := s.lookupDef(id); !ok {
		return fmt.Errorf("%w: plugin %q", ErrNotFound, id)
	}
	return s.store.clearLogs(ctx, id)
}

func (s *Service) configBool(ctx context.Context, pluginID, key string, fallback bool) bool {
	row, err := s.store.getRawConfig(ctx, pluginID)
	if err != nil {
		return fallback
	}
	if v, ok := row.Config[key].(bool); ok {
		return v
	}
	return fallback
}

func (s *Service) configInt(ctx context.Context, pluginID, key string, fallback int) int {
	row, err := s.store.getRawConfig(ctx, pluginID)
	if err != nil {
		return fallback
	}
	switch v := row.Config[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return fallback
	}
}

func (s *Service) configString(ctx context.Context, pluginID, key, fallback string) string {
	row, err := s.store.getRawConfig(ctx, pluginID)
	if err != nil {
		return fallback
	}
	if v, ok := row.Config[key].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

// HDHiveSource reports the configured HDHive credential/account reuse source:
// "fbz" (default, including legacy "cms", legacy "symedia", or empty) or "direct".
func (s *Service) HDHiveSource(ctx context.Context) string {
	switch strings.ToLower(s.configString(ctx, "hdhive", "account_source", "fbz")) {
	case "direct", "re0":
		return "direct"
	default:
		return "fbz"
	}
}

func isLegacyHDHiveSymediaKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	return strings.HasPrefix(lower, "symedia_") ||
		strings.HasPrefix(lower, "has_symedia_") ||
		strings.HasPrefix(lower, "clear_symedia_")
}

func sanitizeIncomingHDHiveConfig(incoming map[string]any) map[string]any {
	cleaned := make(map[string]any, len(incoming))
	for k, v := range incoming {
		if isLegacyHDHiveSymediaKey(k) {
			continue
		}
		cleaned[k] = v
	}
	if _, exists := cleaned["account_source"]; exists {
		normalizeHDHiveAccountSource(cleaned)
	}
	return cleaned
}

func stripLegacyHDHiveConfigKeys(config map[string]any) {
	if config == nil {
		return
	}
	for k := range config {
		if isLegacyHDHiveSymediaKey(k) {
			delete(config, k)
		}
	}
}

func normalizeHDHiveAccountSource(config map[string]any) {
	if config == nil {
		return
	}
	raw, _ := config["account_source"].(string)
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "direct", "re0":
		config["account_source"] = "direct"
	default:
		config["account_source"] = "fbz"
	}
}

func normalizeHDHiveSanitizedConfig(config map[string]any) {
	if config == nil {
		return
	}
	stripLegacyHDHiveConfigKeys(config)
	normalizeHDHiveAccountSource(config)
}

// DirectHDHiveSettings holds decrypted settings for native re0.me Open API & OAuth 2.0.
type DirectHDHiveSettings struct {
	BaseURL      string
	RelayURL     string
	RelayToken   string
	ClientID     string
	APIKey       string
	AccessToken  string
	RefreshToken string
	Proxy        string
}

// HDHiveDirectFullSettings resolves the full decrypted native Open API / OAuth config.
func (s *Service) HDHiveDirectFullSettings(ctx context.Context) DirectHDHiveSettings {
	row, err := s.store.getRawConfig(ctx, "hdhive")
	if err != nil {
		return DirectHDHiveSettings{}
	}
	baseURL, _ := row.Config["direct_base_url"].(string)
	relayURL, _ := row.Config["direct_relay_url"].(string)
	relayTokEnc, _ := row.Config["direct_relay_token"].(string)
	clientID, _ := row.Config["direct_client_id"].(string)
	if strings.TrimSpace(clientID) == "" {
		clientID, _ = row.Config["client_id"].(string)
	}
	key, _ := row.Config["direct_api_key"].(string)
	token, _ := row.Config["direct_access_token"].(string)
	refresh, _ := row.Config["direct_refresh_token"].(string)
	proxy, _ := row.Config["direct_proxy"].(string)
	apiKey, _ := s.cipher.decrypt(key)
	accessToken, _ := s.cipher.decrypt(token)
	refreshToken, _ := s.cipher.decrypt(refresh)
	proxyPlain, _ := s.cipher.decrypt(proxy)
	relayToken, _ := s.cipher.decrypt(relayTokEnc)
	relayURL = strings.TrimSpace(relayURL)
	relayToken = strings.TrimSpace(relayToken)
	if relayURL == "" && strings.TrimSpace(apiKey) == "" {
		if envRelay := strings.TrimSpace(os.Getenv("EP_HDHIVE_RELAY_URL")); envRelay != "" {
			relayURL = envRelay
			if relayToken == "" {
				relayToken = strings.TrimSpace(os.Getenv("EP_HDHIVE_RELAY_TOKEN"))
			}
		}
	}
	return DirectHDHiveSettings{
		BaseURL:      strings.TrimSpace(baseURL),
		RelayURL:     relayURL,
		RelayToken:   relayToken,
		ClientID:     strings.TrimSpace(clientID),
		APIKey:       strings.TrimSpace(apiKey),
		AccessToken:  strings.TrimSpace(accessToken),
		RefreshToken: strings.TrimSpace(refreshToken),
		Proxy:        strings.TrimSpace(proxyPlain),
	}
}

// HDHiveDirectRelaySettings resolves the optional RE0 relay gateway URL and shared token.
func (s *Service) HDHiveDirectRelaySettings(ctx context.Context) (relayURL, relayToken string) {
	cfg := s.HDHiveDirectFullSettings(ctx)
	return cfg.RelayURL, cfg.RelayToken
}

// HDHiveDirectSettings resolves the native Open API URL and decrypted credentials.
func (s *Service) HDHiveDirectSettings(ctx context.Context) (baseURL, apiKey, accessToken string) {
	cfg := s.HDHiveDirectFullSettings(ctx)
	return cfg.BaseURL, cfg.APIKey, cfg.AccessToken
}

// HDHiveDirectProxy resolves the optional decrypted proxy URL for native re0.me requests.
func (s *Service) HDHiveDirectProxy(ctx context.Context) string {
	return s.HDHiveDirectFullSettings(ctx).Proxy
}

// SaveHDHiveDirectTokens encrypts and persists OAuth access/refresh tokens for native re0.me mode.
func (s *Service) SaveHDHiveDirectTokens(ctx context.Context, accessToken, refreshToken string, expiresAt time.Time) error {
	patch := map[string]any{}
	if strings.TrimSpace(accessToken) != "" {
		patch["direct_access_token"] = strings.TrimSpace(accessToken)
	}
	if strings.TrimSpace(refreshToken) != "" {
		patch["direct_refresh_token"] = strings.TrimSpace(refreshToken)
	}
	if !expiresAt.IsZero() {
		patch["direct_token_expires_at"] = expiresAt.UTC().Format(time.RFC3339)
	}
	if len(patch) == 0 {
		return nil
	}
	_, err := s.SavePluginConfig(ctx, "hdhive", patch, "oauth")
	return err
}

// SetHDHiveDirectClient wires the local Open API adapter during startup.
func (s *Service) SetHDHiveDirectClient(c HDHiveClient) {
	s.hdhiveDirect = c
}

// SetHDHiveIngestSuccessObserver wires the organizer before ingest callers start.
func (s *Service) SetHDHiveIngestSuccessObserver(observer func(string)) {
	s.onHDHiveIngestSuccess = observer
}

// activeHDHiveClient resolves the HDHive client for the configured reuse source.
func (s *Service) activeHDHiveClient(ctx context.Context) HDHiveClient {
	if s == nil {
		return nil
	}
	return s.hdhiveClientForSource(s.HDHiveSource(ctx))
}

func (s *Service) hdhiveClientForSource(source string) HDHiveClient {
	switch source {
	case "direct":
		return s.hdhiveDirect
	default:
		return s.hdhive
	}
}
