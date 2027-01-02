package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/gateway/wecom"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
)

// DomainName identifies the notification channels (Telegram, WeCom, library alerts) domain.
const DomainName = "notify"

const (
	// DefaultEpisodeDebounceWindow aggregates multi-episode library.new bursts per series into 1 notice.
	DefaultEpisodeDebounceWindow = 300 * time.Second
	// DefaultLibraryNotifyDeleteAfter matches EP_LIBRARY_NOTIFY_DELETE_AFTER_SECONDS=1800.
	DefaultLibraryNotifyDeleteAfter = 1800 * time.Second
	// DefaultBlockedCospuriName guarantees Cospuri library-new notifications stay disabled by default.
	DefaultBlockedCospuriName = "Cospuri"
	maxDeliveryLogMemory      = 100
	sqliteTimeLayout          = "2006-01-02T15:04:05.000000000Z"
)

// Config configures the unified notification engine.
type Config struct {
	// DryRun runs full parsing, filtering, debounce aggregation, and delivery logging without
	// invoking any external Telegram or WeCom network endpoints (prevents shadow-mode double sends).
	DryRun bool

	// LibraryNotifyBlockedLibraryIDs blocks library.new notifications by Emby library ID or name
	// (maps to config.json library_notify_blocked_library_ids).
	LibraryNotifyBlockedLibraryIDs []string
	// LibraryNotifyBlockedLibraryNames blocks library.new notifications by library name / path match.
	// "Cospuri" is automatically included unless DisableDefaultCospuriBlock is true.
	LibraryNotifyBlockedLibraryNames []string
	// DisableDefaultCospuriBlock can explicitly opt out of the built-in Cospuri library.new block.
	DisableDefaultCospuriBlock bool

	// PlaybackNotifyExcludedLibraryIDs excludes libraries from playback.start/stop notifications
	// (maps to config.json playback_notify_excluded_library_ids).
	PlaybackNotifyExcludedLibraryIDs []string
	// PlaybackNotifyExcludedLibraryNames excludes libraries from playback notifications by name/path.
	PlaybackNotifyExcludedLibraryNames []string

	// EpisodeDebounceWindow sets the quiet-window duration for multi-episode library.new aggregation.
	// Defaults to 300s when zero. Set Negative (<0) to disable debouncing.
	EpisodeDebounceWindow time.Duration

	// LibraryNotifyDeleteAfter sets the delay before auto-deleting library.new Telegram notifications
	// (EP_LIBRARY_NOTIFY_DELETE_AFTER_SECONDS=1800). Defaults to 1800s when zero; set <0 to disable.
	LibraryNotifyDeleteAfter time.Duration

	// LibraryNotifyMosaicLibraryIDs marks matching libraries' posters with Telegram spoiler/mosaic overlay.
	LibraryNotifyMosaicLibraryIDs []string

	// LibraryNotifyChannels specifies which logical destinations receive library.new events
	// (e.g. ["tg_channel"], ["tg_group"], ["tg_bot"], ["wecom"]). When empty, falls back to default TG + WeCom.
	LibraryNotifyChannels []string
	// NotifyChannels lists configured Telegram broadcast channels (from config.json notify_channels).
	NotifyChannels []ChannelTarget
	// NotifyGroups lists configured Telegram broadcast groups (from config.json notify_groups).
	NotifyGroups []ChannelTarget
	// TGChatID optionally overrides the default Telegram chat ID(s) (comma-separated) at runtime.
	TGChatID string
	// EmbyLinkBase is the normalized public Emby URL for clickable links inside notifications.
	EmbyLinkBase string
	// EmbyLinkStyle selects the media-server web UI the notification links target
	// ("emby" hash router, "fbz" history-mode SPA, or "auto" to detect). Empty
	// defaults to auto-detection at construction time via the configured base.
	EmbyLinkStyle string

	// Feature toggles mirrored from config.json (nil defaults preserve legacy/test behavior).
	EnableNotify        *bool
	EnableLibraryNotify *bool
	NotifyItemDeleted   *bool
	NotifyUserLogin     *bool

	// WebhookAuth configures authentication for POST /api/v1/webhook when mounted on chi.Router.
	// When WebhookAuthEnabled is true, WebhookAuthMiddleware wraps /api/v1/webhook.
	WebhookAuthEnabled bool
	WebhookAuth        WebhookAuthConfig
}

// Dependencies injects external gateways, telemetry storage, and logger into Service.
type Dependencies struct {
	Telegram    telegram.Client
	WeCom       wecom.Client
	MediaLookup MediaLookup
	Telemetry   *db.SQLiteDB
	MediaHub    *db.SQLiteDB
	Logger      *logx.Logger
	NowFunc     func() time.Time
}

// DispatchOutcome describes how a single webhook event was handled.
type DispatchOutcome string

const (
	OutcomeSent       DispatchOutcome = "sent"
	OutcomeDryRun     DispatchOutcome = "dry_run"
	OutcomeBlocked    DispatchOutcome = "blocked"
	OutcomeAggregated DispatchOutcome = "aggregated"
	OutcomeIgnored    DispatchOutcome = "ignored"
	OutcomeError      DispatchOutcome = "error"
)

// DispatchResult reports the processing result of an event.
type DispatchResult struct {
	Outcome  DispatchOutcome `json:"outcome"`
	Reason   string          `json:"reason,omitempty"`
	Event    string          `json:"event"`
	Title    string          `json:"title,omitempty"`
	Message  string          `json:"message,omitempty"`
	Channels []string        `json:"channels,omitempty"`
	DryRun   bool            `json:"dry_run"`
}

// DeliveryRecord records a processed notification event for diagnostics and /api/notify/status.
type DeliveryRecord struct {
	Timestamp string          `json:"timestamp"`
	Source    string          `json:"source"`
	EventType string          `json:"event_type"`
	Outcome   DispatchOutcome `json:"outcome"`
	Reason    string          `json:"reason,omitempty"`
	Summary   string          `json:"summary"`
	Channels  []string        `json:"channels,omitempty"`
	DryRun    bool            `json:"dry_run"`
}

// Stats tracks thread-safe notification engine metrics.
type Stats struct {
	Received       int64 `json:"received"`
	Blocked        int64 `json:"blocked"`
	Aggregated     int64 `json:"aggregated"`
	FlushedBatches int64 `json:"flushed_batches"`
	Sent           int64 `json:"sent"`
	DryRunSent     int64 `json:"dry_run_sent"`
	Deleted        int64 `json:"deleted"`
	DryRunDeleted  int64 `json:"dry_run_deleted"`
	Errors         int64 `json:"errors"`
}

type episodeBatch struct {
	seriesKey   string
	seriesID    string
	seriesName  string
	itemID      string
	path        string
	libraryID   string
	libraryName string
	posterURL   string
	episodes    []*Event
	seenKeys    map[string]struct{}
	timer       *time.Timer
	firstSeen   time.Time
	lastSeen    time.Time
}

type pendingDeleteTask struct {
	id        uint64
	chatID    string
	messageID int64
	deleteAt  time.Time
	createdAt time.Time
	attempts  int
	timer     *time.Timer
}

// RuntimeBotConfigUpdate describes live-reloadable notification settings updated from
// /api/bot/settings or /api/bot/*-notify/libraries without restarting the service.
// Nil pointers or nil slices leave the corresponding setting unchanged; non-nil empty slices clear that list.
type RuntimeBotConfigUpdate struct {
	EnableNotify          *bool
	EnableLibraryNotify   *bool
	LibraryNotifyChannels []string
	NotifyChannels        []ChannelTarget
	NotifyGroups          []ChannelTarget
	TGChatID              *string
	LibraryBlockedIDs     []string
	LibraryMosaicIDs      []string
	PlaybackExcludedIDs   []string
}

// Service implements the unified notification engine with library blocklists,
// 300s episode debounce aggregation, auto-delete scheduling, DryRun shadow switch,
// and chi HTTP endpoints.
type Service struct {
	fbzRequestLibraryAdded func(string, int64, string)
	fbzRequestEvent        func(string, string, int64, string)
	gapEpisodeAdded        func(context.Context, string, int, int) error
	refinerWebhookHook     func(context.Context, RefinerWebhookSignal)
	cfgMu                  sync.RWMutex
	cfg                    Config
	tg                     telegram.Client
	unpinner               *channelForwardUnpinner
	wecom                  wecom.Client
	mediaLookup            MediaLookup
	telemetry              *db.SQLiteDB
	mediahub               *db.SQLiteDB
	inboxSchemaOnce        sync.Once
	compatOnce             sync.Once
	compatMem              *rulesCompatMemory
	logger                 *logx.Logger
	nowFn                  func() time.Time

	tgChatID         string
	libBlockedIDs    map[string]struct{}
	libBlockedNames  []string
	libMosaicIDs     map[string]struct{}
	pbExcludedIDs    map[string]struct{}
	pbExcludedNames  []string
	debounceWindow   time.Duration
	deleteAfter                time.Duration
	deleteRetryDelay           time.Duration
	systemNoticeAttemptTimeout time.Duration
	systemNoticeRetryDelays    []time.Duration
	embyLinkStyle              emby.EmbyLinkStyle

	mu             sync.Mutex
	closed         bool
	tplCache       *notifyTemplateCache
	batches        map[string]*episodeBatch
	pendingDeletes map[uint64]*pendingDeleteTask
	nextDeleteID   uint64
	stats          Stats
	recentLogs     []DeliveryRecord

	bgCtx    context.Context
	bgCancel context.CancelFunc
	bgWG     sync.WaitGroup
}

// NewService constructs a default Stage 0/1 compatible notify Service (DryRun disabled, Cospuri blocked by default).
func NewService() *Service {
	return NewEngine(Config{}, Dependencies{})
}

// NewEngine constructs a fully configured unified notification Service.
func NewEngine(cfg Config, deps Dependencies) *Service {
	nowFn := deps.NowFunc
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	debounce := cfg.EpisodeDebounceWindow
	if debounce == 0 {
		debounce = DefaultEpisodeDebounceWindow
	}
	deleteAfter := cfg.LibraryNotifyDeleteAfter
	if deleteAfter == 0 {
		deleteAfter = DefaultLibraryNotifyDeleteAfter
	}

	libBlockedIDs := make(map[string]struct{}, len(cfg.LibraryNotifyBlockedLibraryIDs))
	for _, id := range cfg.LibraryNotifyBlockedLibraryIDs {
		if norm := strings.ToLower(strings.TrimSpace(id)); norm != "" {
			libBlockedIDs[norm] = struct{}{}
		}
	}

	libBlockedNames := make([]string, 0, len(cfg.LibraryNotifyBlockedLibraryNames)+1)
	seenBlockedName := make(map[string]struct{})
	addBlockedName := func(name string) {
		norm := strings.ToLower(strings.TrimSpace(name))
		if norm == "" {
			return
		}
		if _, exists := seenBlockedName[norm]; !exists {
			seenBlockedName[norm] = struct{}{}
			libBlockedNames = append(libBlockedNames, norm)
		}
	}
	for _, n := range cfg.LibraryNotifyBlockedLibraryNames {
		addBlockedName(n)
	}
	if !cfg.DisableDefaultCospuriBlock {
		addBlockedName(DefaultBlockedCospuriName)
	}

	libMosaicIDs := make(map[string]struct{}, len(cfg.LibraryNotifyMosaicLibraryIDs))
	for _, id := range cfg.LibraryNotifyMosaicLibraryIDs {
		if norm := strings.ToLower(strings.TrimSpace(id)); norm != "" {
			libMosaicIDs[norm] = struct{}{}
		}
	}

	pbExcludedIDs := make(map[string]struct{}, len(cfg.PlaybackNotifyExcludedLibraryIDs))
	for _, id := range cfg.PlaybackNotifyExcludedLibraryIDs {
		if norm := strings.ToLower(strings.TrimSpace(id)); norm != "" {
			pbExcludedIDs[norm] = struct{}{}
		}
	}
	pbExcludedNames := make([]string, 0, len(cfg.PlaybackNotifyExcludedLibraryNames))
	for _, n := range cfg.PlaybackNotifyExcludedLibraryNames {
		if norm := strings.ToLower(strings.TrimSpace(n)); norm != "" {
			pbExcludedNames = append(pbExcludedNames, norm)
		}
	}

	cfgCopy := cfg
	if cfg.LibraryNotifyChannels != nil {
		cfgCopy.LibraryNotifyChannels = append([]string(nil), cfg.LibraryNotifyChannels...)
	}
	if cfg.NotifyChannels != nil {
		cfgCopy.NotifyChannels = cloneChannelTargets(cfg.NotifyChannels)
	}
	if cfg.NotifyGroups != nil {
		cfgCopy.NotifyGroups = cloneChannelTargets(cfg.NotifyGroups)
	}
	cfgCopy.TGChatID = strings.TrimSpace(cfg.TGChatID)
	// Resolve the notification link style once. "auto" cannot be detected here
	// (no server client); main.go resolves the concrete style from /System/Info
	// and passes it in, so auto degrades to the Emby hash-router style.
	linkStyle := emby.NormalizeEmbyLinkStyle(cfg.EmbyLinkStyle)
	if linkStyle == emby.EmbyLinkStyleAuto {
		linkStyle = emby.EmbyLinkStyleEmby
	}

	bgCtx, bgCancel := context.WithCancel(context.Background())

	svc := &Service{
		cfg:              cfgCopy,
		tg:               deps.Telegram,
		wecom:            deps.WeCom,
		mediaLookup:      deps.MediaLookup,
		telemetry:        deps.Telemetry,
		mediahub:         deps.MediaHub,
		logger:           deps.Logger,
		nowFn:            nowFn,
		tgChatID:         cfgCopy.TGChatID,
		libBlockedIDs:    libBlockedIDs,
		libBlockedNames:  libBlockedNames,
		libMosaicIDs:     libMosaicIDs,
		pbExcludedIDs:    pbExcludedIDs,
		pbExcludedNames:  pbExcludedNames,
		debounceWindow:   debounce,
		deleteAfter:      deleteAfter,
		deleteRetryDelay: 30 * time.Second,
		embyLinkStyle:    linkStyle,
		batches:          make(map[string]*episodeBatch),
		pendingDeletes:   make(map[uint64]*pendingDeleteTask),
		bgCtx:            bgCtx,
		bgCancel:         bgCancel,
	}
	if !cfg.DryRun && deps.Telegram != nil && deps.Telegram.Configured() {
		if unpinClient, ok := deps.Telegram.(telegram.LinkedGroupUnpinClient); ok {
			svc.unpinner = newChannelForwardUnpinner(unpinClient, svc.logger, svc.nowFn, deps.MediaHub)
			svc.unpinner.fallbackMatcher = func(originChatID string, msg *telegram.IncomingMessage) bool {
				return svc.isConfiguredNotifyChannel(originChatID) && isMediaHubLibraryNotification(msg)
			}
			svc.unpinner.initPersistence()
		}
	}
	svc.initDeleteQueue()
	return svc
}

// StartLinkedGroupUnpinner starts the background poller that unpins auto-forwarded
// MediaHub channel posts in linked discussion groups. When the unified bot
// runtime is the sole getUpdates poller, use HandleTelegramUpdate instead.
func (s *Service) StartLinkedGroupUnpinner(ctx context.Context) {
	if s == nil || s.unpinner == nil {
		return
	}
	s.unpinner.Start(ctx)
}

// HandleTelegramUpdate feeds an update received by the unified bot runtime to
// the linked-group forward unpinner without starting a second getUpdates poller.
func (s *Service) HandleTelegramUpdate(ctx context.Context, upd telegram.Update) {
	if s == nil || s.unpinner == nil {
		return
	}
	s.unpinner.HandleUpdate(ctx, upd)
}

func (s *Service) trackChannelMessageForUnpin(chatID string, messageID int64) {
	if s == nil || s.unpinner == nil {
		return
	}
	if strings.TrimSpace(chatID) == "" || messageID <= 0 {
		return
	}
	s.unpinner.Track(chatID, messageID)
}

func normalizeIDSet(ids []string) map[string]struct{} {
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if norm := strings.ToLower(strings.TrimSpace(id)); norm != "" {
			out[norm] = struct{}{}
		}
	}
	return out
}

func cloneChannelTargets(in []ChannelTarget) []ChannelTarget {
	out := make([]ChannelTarget, len(in))
	for i, t := range in {
		t.ChatID = strings.TrimSpace(t.ChatID)
		t.Name = strings.TrimSpace(t.Name)
		t.Platform = strings.TrimSpace(t.Platform)
		if t.NotifyTypes != nil {
			t.NotifyTypes = append([]string(nil), t.NotifyTypes...)
		}
		out[i] = t
	}
	return out
}

func splitCSVChatIDs(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// ApplyBotConfigUpdate atomically hot-reloads runtime notification switches, target channels/groups,
// default Telegram chat ID, and library filter sets without restarting the service.
func (s *Service) ApplyBotConfigUpdate(update RuntimeBotConfigUpdate) {
	if s == nil {
		return
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	if update.EnableNotify != nil {
		v := *update.EnableNotify
		s.cfg.EnableNotify = &v
	}
	if update.EnableLibraryNotify != nil {
		v := *update.EnableLibraryNotify
		s.cfg.EnableLibraryNotify = &v
	}
	if update.LibraryNotifyChannels != nil {
		chs := make([]string, 0, len(update.LibraryNotifyChannels))
		for _, ch := range update.LibraryNotifyChannels {
			if trimmed := strings.TrimSpace(ch); trimmed != "" {
				chs = append(chs, trimmed)
			}
		}
		s.cfg.LibraryNotifyChannels = chs
	}
	if update.NotifyChannels != nil {
		s.cfg.NotifyChannels = cloneChannelTargets(update.NotifyChannels)
	}
	if update.NotifyGroups != nil {
		s.cfg.NotifyGroups = cloneChannelTargets(update.NotifyGroups)
	}
	if update.TGChatID != nil {
		s.tgChatID = strings.TrimSpace(*update.TGChatID)
		s.cfg.TGChatID = s.tgChatID
	}
	if update.LibraryBlockedIDs != nil {
		s.cfg.LibraryNotifyBlockedLibraryIDs = append([]string(nil), update.LibraryBlockedIDs...)
		s.libBlockedIDs = normalizeIDSet(update.LibraryBlockedIDs)
	}
	if update.LibraryMosaicIDs != nil {
		s.cfg.LibraryNotifyMosaicLibraryIDs = append([]string(nil), update.LibraryMosaicIDs...)
		s.libMosaicIDs = normalizeIDSet(update.LibraryMosaicIDs)
	}
	if update.PlaybackExcludedIDs != nil {
		s.cfg.PlaybackNotifyExcludedLibraryIDs = append([]string(nil), update.PlaybackExcludedIDs...)
		s.pbExcludedIDs = normalizeIDSet(update.PlaybackExcludedIDs)
	}
}

func (s *Service) effectiveTGChatID() string {
	s.cfgMu.RLock()
	chatID := strings.TrimSpace(s.tgChatID)
	s.cfgMu.RUnlock()
	if chatID != "" {
		return chatID
	}
	if s.tg != nil {
		return strings.TrimSpace(s.tg.DefaultChatID())
	}
	return ""
}

// isConfiguredNotifyChannel reports whether chatID is one of MediaHub's own
// Telegram destinations. It is used only as a restart-safe fallback signal.
func (s *Service) isConfiguredNotifyChannel(chatID string) bool {
	if s == nil {
		return false
	}
	target := strings.TrimSpace(chatID)
	if target == "" {
		return false
	}

	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()

	candidates := []string{s.tgChatID, s.cfg.TGChatID}
	if s.tg != nil {
		candidates = append(candidates, s.tg.DefaultChatID())
	}
	for _, candidate := range candidates {
		for _, id := range splitCSVChatIDs(candidate) {
			if strings.TrimSpace(id) == target {
				return true
			}
		}
	}
	for _, entry := range s.cfg.LibraryNotifyChannels {
		if strings.TrimSpace(entry) == target {
			return true
		}
	}
	for _, entry := range s.cfg.NotifyChannels {
		if !entry.Enabled {
			continue
		}
		platform := strings.TrimSpace(entry.Platform)
		if platform != "" && !strings.EqualFold(platform, "telegram") {
			continue
		}
		if strings.TrimSpace(entry.ChatID) == target {
			return true
		}
	}
	return false
}

// isMediaHubLibraryNotification recognizes only MediaHub-generated library
// cards. Manual owner/admin channel announcements must remain pinned.
func isMediaHubLibraryNotification(msg *telegram.IncomingMessage) bool {
	if msg == nil {
		return false
	}
	text := strings.TrimSpace(msg.Caption)
	if text == "" {
		text = strings.TrimSpace(msg.Text)
	}
	for _, prefix := range []string{
		"✅ 入库完成",
		"✅ 新片入库",
		"🎬 新片入库",
		"📺 剧集更新",
	} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

func (s *Service) configuredTGChatID() string {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return strings.TrimSpace(s.tgChatID)
}

func (s *Service) embyLinkBase() string {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg.EmbyLinkBase
}

func (s *Service) isLibraryNotifyDisabled() bool {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg.EnableLibraryNotify != nil && !*s.cfg.EnableLibraryNotify
}

func (s *Service) isNotifyDisabled() bool {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg.EnableNotify != nil && !*s.cfg.EnableNotify
}

// HasActiveChannel reports whether notifications are globally enabled and at least
// one downstream channel (Telegram or WeCom) is configured.
func (s *Service) HasActiveChannel() bool {
	if s == nil || s.isNotifyDisabled() {
		return false
	}
	return (s.tg != nil && s.tg.Configured()) || (s.wecom != nil && s.wecom.Configured())
}

// IsDryRun reports whether the notification engine is running in DryRun shadow mode.
func (s *Service) IsDryRun() bool {
	if s == nil {
		return false
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg.DryRun
}

func (s *Service) isItemDeletedNotifyDisabled() bool {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg.NotifyItemDeleted != nil && !*s.cfg.NotifyItemDeleted
}

func (s *Service) isUserLoginNotifyDisabled() bool {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()
	return s.cfg.NotifyUserLogin == nil || !*s.cfg.NotifyUserLogin
}

// MountWebhookRoute attaches POST /api/v1/webhook protected by WebhookAuthMiddleware.
func (s *Service) MountWebhookRoute(r chi.Router) {
	webhookHandler := http.Handler(http.HandlerFunc(s.handleWebhookHTTP))
	if s.cfg.WebhookAuthEnabled {
		webhookHandler = WebhookAuthMiddleware(s.cfg.WebhookAuth)(webhookHandler)
	}
	r.Method(http.MethodPost, "/api/v1/webhook", webhookHandler)
}

// MountStatusRoute attaches GET /api/notify/status (should be mounted behind authentication middleware).
func (s *Service) MountStatusRoute(r chi.Router) {
	r.Get("/api/notify/status", s.handleStatusHTTP)
}

// MountTestRoute attaches POST /api/notify/test (should be mounted behind CSRF + admin middleware).
func (s *Service) MountTestRoute(r chi.Router) {
	r.Post("/api/notify/test", s.handleTestHTTP)
}

// MountRoutes attaches /api/v1/webhook, /api/notify/status, and /api/notify/test to a chi.Router.
func (s *Service) MountRoutes(r chi.Router) {
	s.MountWebhookRoute(r)
	s.MountStatusRoute(r)
	s.MountTestRoute(r)
}

// Routes returns a standalone chi.Router mounted with all notify endpoints.
func (s *Service) Routes() chi.Router {
	r := chi.NewRouter()
	s.MountRoutes(r)
	return r
}

// ShouldBlockLibraryNew reports whether a library.new event matches the blocked library IDs,
// blocked library names (default including Cospuri), or blocked path segments.
func (s *Service) ShouldBlockLibraryNew(ev *Event) (bool, string) {
	if ev == nil {
		return false, ""
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()

	if id := strings.ToLower(strings.TrimSpace(ev.LibraryID)); id != "" {
		if _, blocked := s.libBlockedIDs[id]; blocked {
			return true, "blocked_library_id:" + ev.LibraryID
		}
	}
	// Also allow blocking by library name placed into library_notify_blocked_library_ids.
	if name := strings.ToLower(strings.TrimSpace(ev.LibraryName)); name != "" {
		if _, blocked := s.libBlockedIDs[name]; blocked {
			return true, "blocked_library_name:" + ev.LibraryName
		}
	}
	for _, blocked := range s.libBlockedNames {
		if matchesLibraryTarget(ev, blocked) {
			return true, "blocked_library:" + blocked
		}
	}
	return false, ""
}

// ShouldBlockPlayback reports whether a playback.start/stop event matches excluded libraries.
func (s *Service) ShouldBlockPlayback(ev *Event) (bool, string) {
	if ev == nil {
		return false, ""
	}
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()

	if id := strings.ToLower(strings.TrimSpace(ev.LibraryID)); id != "" {
		if _, blocked := s.pbExcludedIDs[id]; blocked {
			return true, "excluded_playback_library_id:" + ev.LibraryID
		}
	}
	if name := strings.ToLower(strings.TrimSpace(ev.LibraryName)); name != "" {
		if _, blocked := s.pbExcludedIDs[name]; blocked {
			return true, "excluded_playback_library_name:" + ev.LibraryName
		}
	}
	for _, excluded := range s.pbExcludedNames {
		if matchesLibraryTarget(ev, excluded) {
			return true, "excluded_playback_library:" + excluded
		}
	}
	return false, ""
}

func matchesLibraryTarget(ev *Event, targetLower string) bool {
	if targetLower == "" {
		return false
	}
	if strings.Contains(strings.ToLower(ev.LibraryName), targetLower) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(ev.LibraryID), targetLower) {
		return true
	}
	if ev.Path != "" {
		normalizedPath := strings.ReplaceAll(strings.ToLower(ev.Path), "\\", "/")
		for _, seg := range strings.Split(normalizedPath, "/") {
			if seg == targetLower || strings.Contains(seg, targetLower) {
				return true
			}
		}
	}
	return false
}

func (s *Service) isMosaicLibrary(libraryID, libraryName string) bool {
	s.cfgMu.RLock()
	defer s.cfgMu.RUnlock()

	if len(s.libMosaicIDs) == 0 {
		return false
	}
	if id := strings.ToLower(strings.TrimSpace(libraryID)); id != "" {
		if _, ok := s.libMosaicIDs[id]; ok {
			return true
		}
	}
	if name := strings.ToLower(strings.TrimSpace(libraryName)); name != "" {
		if _, ok := s.libMosaicIDs[name]; ok {
			return true
		}
	}
	return false
}

func (s *Service) resolveEventLibrary(ctx context.Context, ev *Event) {
	if ev == nil || s.mediaLookup == nil {
		return
	}
	if strings.TrimSpace(ev.LibraryID) != "" && strings.TrimSpace(ev.LibraryName) != "" {
		return
	}
	libID, libName := s.mediaLookup.ResolveLibrary(ctx, ev.ItemID, ev.SeriesID, ev.Path)
	if strings.TrimSpace(ev.LibraryID) == "" && libID != "" {
		ev.LibraryID = libID
	}
	if strings.TrimSpace(ev.LibraryName) == "" && libName != "" {
		ev.LibraryName = libName
	}
}

func isIgnoredNoiseEvent(eventType string) bool {
	switch strings.ToLower(strings.TrimSpace(eventType)) {
	case "playback.pause",
		"playback.unpause",
		"playback.progress",
		"playback.scrobble",
		"item.markplayed",
		"item.markunplayed",
		"item.rate",
		"library.subtitlesdownloaded",
		"system.serverrestarting",
		"system.serverrestartrequired",
		"system.updateavailable",
		"plugins.plugininstalled",
		"plugins.pluginupdated",
		"plugins.pluginuninstalled",
		EventFBZSeriesBatchDigest,
		EventFBZLibraryDigest,
		"library.scan.started",
		"library.scan.completed",
		"library.scan.digest",
		"library.scan.failed",
		"metadata.refresh.failed",
		"security.login.locked":
		return true
	default:
		return false
	}
}

// HandleEvent processes a parsed webhook/system Event through filtering, episode debounce aggregation,
// DryRun gating, channel dispatch, and auto-delete scheduling.
func (s *Service) HandleEvent(ctx context.Context, ev *Event) DispatchResult {
	return s.handleEvent(ctx, ev, nil)
}

func (s *Service) handleEvent(ctx context.Context, ev *Event, arrivals map[fbzArrivalKey]struct{}) DispatchResult {
	if ev == nil {
		return DispatchResult{Outcome: OutcomeIgnored, Reason: "nil_event", DryRun: s.cfg.DryRun}
	}

	s.mu.Lock()
	s.stats.Received++
	s.mu.Unlock()

	if isIgnoredNoiseEvent(ev.EventType) {
		return DispatchResult{
			Outcome: OutcomeIgnored,
			Reason:  "ignored_event_type:" + ev.EventType,
			Event:   ev.EventType,
			Title:   ev.Title,
			DryRun:  s.cfg.DryRun,
		}
	}

	switch ev.EventType {
	case EventFBZRequestCreated, EventFBZRequestApproved, EventFBZRequestFulfilled, EventFBZRequestRejected:
		s.cfgMu.RLock()
		cb, dryRun := s.fbzRequestEvent, s.cfg.DryRun
		s.cfgMu.RUnlock()
		title := strings.TrimSpace(firstNonEmpty(ev.ItemName, ev.Title))
		if cb != nil && !dryRun {
			cb(ev.EventType, strings.TrimSpace(ev.ItemID), max(0, ev.TMDBID), title)
		}
		return DispatchResult{
			Outcome: OutcomeSent,
			Reason:  "fbz_request_webhook_dispatched",
			Event:   ev.EventType,
			Title:   title,
			DryRun:  dryRun,
		}

	case EventLibraryNew:
		if ev.Source == SourceEmby {
			s.queueFBZLibraryArrival(ev, arrivals)
		}
		s.invokeRefinerWebhookHook(ctx, ev)
		if s.gapEpisodeAdded != nil && ev.SeriesID != "" && ev.EpisodeNumber > 0 &&
			(ev.SeasonNumber > 0 || ev.SeasonKnown) {
			if err := s.gapEpisodeAdded(ctx, ev.SeriesID, ev.SeasonNumber, ev.EpisodeNumber); err != nil {
				if s.logger != nil {
					s.logger.Warn("could not reconcile gaps from library event")
				}
			}
		}
		if s.isLibraryNotifyDisabled() {
			return DispatchResult{
				Outcome: OutcomeIgnored,
				Reason:  "library_notify_disabled",
				Event:   ev.EventType,
				Title:   ev.Title,
				DryRun:  s.cfg.DryRun,
			}
		}

		// Resolve Emby virtual library ID/Name from path or ancestors before blocklist check.
		s.resolveEventLibrary(ctx, ev)

		if blocked, reason := s.ShouldBlockLibraryNew(ev); blocked {
			s.mu.Lock()
			s.stats.Blocked++
			s.mu.Unlock()
			res := DispatchResult{
				Outcome: OutcomeBlocked,
				Reason:  reason,
				Event:   ev.EventType,
				Title:   ev.Title,
				DryRun:  s.cfg.DryRun,
			}
			s.recordDelivery(ctx, ev.Source, ev.EventType, res.Outcome, reason, "blocked: "+ev.Title, nil)
			return res
		}

		// Episode library.new events enter the 300s quiet-window debounce aggregator.
		if ev.IsEpisode() && s.debounceWindow > 0 && ev.SeriesAggregationKey() != "" {
			s.enqueueEpisodeDebounce(ev)
			res := DispatchResult{
				Outcome: OutcomeAggregated,
				Reason:  "episode_debounce_queued",
				Event:   ev.EventType,
				Title:   ev.Title,
				DryRun:  s.cfg.DryRun,
			}
			s.recordDelivery(ctx, ev.Source, ev.EventType, res.Outcome, res.Reason, "buffered episode: "+ev.Title, nil)
			return res
		}

		return s.deliverSingleLibraryNew(ctx, ev)

	case EventPlaybackStart, EventPlaybackStop:
		if s.isNotifyDisabled() {
			return DispatchResult{
				Outcome: OutcomeIgnored,
				Reason:  "notify_disabled",
				Event:   ev.EventType,
				Title:   ev.Title,
				DryRun:  s.cfg.DryRun,
			}
		}
		s.resolveEventLibrary(ctx, ev)
		if blocked, reason := s.ShouldBlockPlayback(ev); blocked {
			s.mu.Lock()
			s.stats.Blocked++
			s.mu.Unlock()
			res := DispatchResult{
				Outcome: OutcomeBlocked,
				Reason:  reason,
				Event:   ev.EventType,
				Title:   ev.Title,
				DryRun:  s.cfg.DryRun,
			}
			s.recordDelivery(ctx, ev.Source, ev.EventType, res.Outcome, reason, "blocked playback: "+ev.Title, nil)
			return res
		}
		msg, parseMode := s.formatPlaybackMessageWithTemplate(ctx, ev)
		return s.dispatchMessageWithMode(ctx, ev.Source, ev.EventType, ev.Title, msg, "", parseMode, false)

	case EventSystemNotificationTest:
		msg := fmt.Sprintf("🔔 MediaHub 测试通知\n服务器: %s\n标题: %s", fallbackStr(ev.ServerName, "MediaHub"), ev.Title)
		return s.dispatchMessage(ctx, ev.Source, ev.EventType, ev.Title, msg, "", false)

	case EventItemDeleted:
		s.invokeRefinerWebhookHook(ctx, ev)
		if ev.IsWash {
			msg := s.formatWashDeletedMessage(ctx, ev)
			return s.dispatchMessageWithMode(ctx, ev.Source, "media.washed", ev.Title, msg, "", "HTML", false)
		}
		if ev.FBZDelete {
			msg := formatFBZDeletedMessage(ev)
			return s.dispatchMessageWithMode(ctx, ev.Source, ev.EventType, ev.Title, msg, "", "HTML", false)
		}
		if s.isItemDeletedNotifyDisabled() {
			return DispatchResult{
				Outcome: OutcomeIgnored,
				Reason:  "item_deleted_notify_disabled",
				Event:   ev.EventType,
				Title:   ev.Title,
				DryRun:  s.cfg.DryRun,
			}
		}
		msg := fmt.Sprintf("🗑️ 媒体已删除: %s", fallbackStr(ev.ItemName, ev.Title))
		return s.dispatchMessage(ctx, ev.Source, ev.EventType, ev.Title, msg, "", false)

	case "user.authenticated", "user.authenticationfailed":
		if s.isUserLoginNotifyDisabled() {
			return DispatchResult{
				Outcome: OutcomeIgnored,
				Reason:  "user_login_notify_disabled",
				Event:   ev.EventType,
				Title:   ev.Title,
				DryRun:  s.cfg.DryRun,
			}
		}
		msg := formatGenericMessage(ev)
		return s.dispatchMessage(ctx, ev.Source, ev.EventType, ev.Title, msg, ev.PosterURL, false)

	default:
		switch strings.ToLower(strings.TrimSpace(ev.EventType)) {
		case "item.updated", "media.washed":
			s.invokeRefinerWebhookHook(ctx, ev)
		}
		msg := formatGenericMessage(ev)
		return s.dispatchMessage(ctx, ev.Source, ev.EventType, ev.Title, msg, ev.PosterURL, false)
	}
}

func (s *Service) enqueueEpisodeDebounce(ev *Event) {
	key := ev.SeriesAggregationKey()
	epDedupKey := strings.TrimSpace(ev.ItemID)
	if epDedupKey == "" {
		epDedupKey = fmt.Sprintf("S%dE%d:%s", ev.SeasonNumber, ev.EpisodeNumber, ev.ItemName)
	}
	now := s.nowFn().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return
	}
	s.stats.Aggregated++

	batch, exists := s.batches[key]
	if !exists {
		batch = &episodeBatch{
			seriesKey:   key,
			seriesID:    strings.TrimSpace(ev.SeriesID),
			seriesName:  fallbackStr(ev.SeriesName, ev.Title),
			itemID:      strings.TrimSpace(ev.ItemID),
			path:        strings.TrimSpace(ev.Path),
			libraryID:   ev.LibraryID,
			libraryName: ev.LibraryName,
			posterURL:   ev.PosterURL,
			seenKeys:    make(map[string]struct{}),
			firstSeen:   now,
		}
		s.batches[key] = batch
	}
	batch.lastSeen = now
	if batch.seriesID == "" && strings.TrimSpace(ev.SeriesID) != "" {
		batch.seriesID = strings.TrimSpace(ev.SeriesID)
	}
	if batch.itemID == "" && strings.TrimSpace(ev.ItemID) != "" {
		batch.itemID = strings.TrimSpace(ev.ItemID)
	}
	if batch.path == "" && strings.TrimSpace(ev.Path) != "" {
		batch.path = strings.TrimSpace(ev.Path)
	}
	if batch.libraryID == "" && ev.LibraryID != "" {
		batch.libraryID = ev.LibraryID
	}
	if batch.libraryName == "" && ev.LibraryName != "" {
		batch.libraryName = ev.LibraryName
	}
	if batch.posterURL == "" && ev.PosterURL != "" {
		batch.posterURL = ev.PosterURL
	}
	if _, dup := batch.seenKeys[epDedupKey]; !dup {
		batch.seenKeys[epDedupKey] = struct{}{}
		batch.episodes = append(batch.episodes, ev)
	}

	// Reset quiet-window timer on every incoming episode in the same series.
	if batch.timer != nil {
		batch.timer.Stop()
	}
	batch.timer = time.AfterFunc(s.debounceWindow, func() {
		s.flushSeriesKey(key)
	})
}

func (s *Service) flushSeriesKey(key string) {
	s.mu.Lock()
	batch, ok := s.batches[key]
	if !ok {
		s.mu.Unlock()
		return
	}
	delete(s.batches, key)
	if batch.timer != nil {
		batch.timer.Stop()
	}
	s.stats.FlushedBatches++
	s.bgWG.Add(1)
	s.mu.Unlock()

	defer s.bgWG.Done()
	s.deliverEpisodeBatch(s.bgCtx, batch)
}

// Flush immediately dispatches all currently buffered episode debounce batches.
func (s *Service) Flush(ctx context.Context) error {
	s.mu.Lock()
	pending := make([]*episodeBatch, 0, len(s.batches))
	for k, batch := range s.batches {
		if batch.timer != nil {
			batch.timer.Stop()
		}
		pending = append(pending, batch)
		delete(s.batches, k)
	}
	s.stats.FlushedBatches += int64(len(pending))
	s.mu.Unlock()

	for _, batch := range pending {
		s.deliverEpisodeBatch(ctx, batch)
	}
	return nil
}

// Close flushes all pending episode aggregation batches, cancels pending auto-delete timers,
// and waits for all background goroutines to exit cleanly.
func (s *Service) Close(ctx context.Context) error {
	_ = s.Flush(ctx)

	s.mu.Lock()
	s.closed = true
	for id, task := range s.pendingDeletes {
		if task.timer != nil {
			task.timer.Stop()
		}
		delete(s.pendingDeletes, id)
	}
	s.mu.Unlock()

	s.bgCancel()

	var unpinnerErr error
	if s.unpinner != nil {
		unpinnerErr = s.unpinner.Close(ctx)
	}

	done := make(chan struct{})
	go func() {
		s.bgWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		return unpinnerErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) deliverSingleLibraryNew(ctx context.Context, ev *Event) DispatchResult {
	var enriched *EnrichedMediaInfo
	if s.mediaLookup != nil && !s.cfg.DryRun {
		if info, err := s.mediaLookup.EnrichLibraryEvent(ctx, ev.ItemID, ev.SeriesID, ev.ItemType, ev.Path); err == nil && info != nil {
			enriched = info
			if ev.LibraryID == "" && info.LibraryID != "" {
				ev.LibraryID = info.LibraryID
			}
			if ev.LibraryName == "" && info.LibraryName != "" {
				ev.LibraryName = info.LibraryName
			}
		}
	}
	// Re-check blocklist if library was resolved during enrichment.
	if blocked, reason := s.ShouldBlockLibraryNew(ev); blocked {
		s.mu.Lock()
		s.stats.Blocked++
		s.mu.Unlock()
		res := DispatchResult{
			Outcome: OutcomeBlocked,
			Reason:  reason,
			Event:   ev.EventType,
			Title:   ev.Title,
			DryRun:  s.cfg.DryRun,
		}
		s.recordDelivery(ctx, ev.Source, ev.EventType, res.Outcome, reason, "blocked: "+ev.Title, nil)
		return res
	}

	mediaKind := strings.ToLower(strings.TrimSpace(ev.ItemType))
	if mediaKind == "" {
		mediaKind = "movie"
	}
	title := fallbackStr(ev.ItemName, ev.Title)
	year := ev.ProductionYear
	libName := ev.LibraryName
	overview := ev.Overview
	if enriched != nil {
		if title == "" && enriched.Title != "" {
			title = enriched.Title
		}
		if year == 0 && enriched.Year > 0 {
			year = enriched.Year
		}
		if libName == "" && enriched.LibraryName != "" {
			libName = enriched.LibraryName
		}
		if overview == "" && enriched.Overview != "" {
			overview = enriched.Overview
		}
	}
	msg, parseMode := s.formatLibraryMessageWithTemplate(ctx, false, title, libName, overview, year, nil, enriched)
	if msg == "" {
		msg = s.formatRichLibraryNewMessage(ev, enriched)
		parseMode = "HTML"
	}
	linkID := strings.TrimSpace(ev.ItemID)
	linkType := strings.TrimSpace(ev.ItemType)
	if strings.EqualFold(ev.ItemType, "Episode") && strings.TrimSpace(ev.SeriesID) != "" {
		linkID = strings.TrimSpace(ev.SeriesID)
		linkType = "Series"
	}
	if enriched != nil && enriched.SeriesID != "" && (strings.EqualFold(ev.ItemType, "Episode") || strings.EqualFold(ev.ItemType, "Series")) {
		linkID = enriched.SeriesID
		linkType = "Series"
	}
	replyMarkup := s.buildEmbyInlineButtonMarkup(linkID, linkType)
	var posterBytes []byte
	posterFilename := ""
	if enriched != nil && len(enriched.PosterBytes) > 0 {
		posterBytes = enriched.PosterBytes
		posterFilename = enriched.PosterFilename
	}
	hasSpoiler := s.isMosaicLibrary(ev.LibraryID, ev.LibraryName)
	return s.dispatchLibraryMessage(ctx, ev.Source, ev.EventType, ev.Title, msg, parseMode, mediaKind, ev.PosterURL, posterBytes, posterFilename, hasSpoiler, replyMarkup)
}

func (s *Service) deliverEpisodeBatch(ctx context.Context, batch *episodeBatch) {
	if batch == nil || len(batch.episodes) == 0 {
		return
	}
	var enriched *EnrichedMediaInfo
	if s.mediaLookup != nil && !s.cfg.DryRun {
		if info, err := s.mediaLookup.EnrichLibraryEvent(ctx, batch.itemID, batch.seriesID, "Episode", batch.path); err == nil && info != nil {
			enriched = info
			if batch.libraryID == "" && info.LibraryID != "" {
				batch.libraryID = info.LibraryID
			}
			if batch.libraryName == "" && info.LibraryName != "" {
				batch.libraryName = info.LibraryName
			}
			if batch.seriesID == "" && info.SeriesID != "" {
				batch.seriesID = info.SeriesID
			}
		}
	}
	checkEv := &Event{
		LibraryID:   batch.libraryID,
		LibraryName: batch.libraryName,
		Path:        batch.path,
		Title:       batch.seriesName,
	}
	if blocked, reason := s.ShouldBlockLibraryNew(checkEv); blocked {
		s.mu.Lock()
		s.stats.Blocked++
		s.mu.Unlock()
		s.recordDelivery(ctx, SourceEmby, EventLibraryNew, OutcomeBlocked, reason, "blocked batch: "+batch.seriesName, nil)
		return
	}

	seriesName := batch.seriesName
	year := 0
	overview := ""
	if enriched != nil {
		if enriched.SeriesName != "" {
			seriesName = enriched.SeriesName
		}
		year = enriched.Year
		overview = enriched.Overview
	}
	msg, parseMode := s.formatLibraryMessageWithTemplate(ctx, true, seriesName, batch.libraryName, overview, year, batch.episodes, enriched)
	if msg == "" {
		msg = s.formatRichEpisodeBatchMessage(batch, enriched)
		parseMode = "HTML"
	}
	linkID := strings.TrimSpace(batch.seriesID)
	linkType := "Series"
	if linkID == "" {
		linkID = strings.TrimSpace(batch.itemID)
		linkType = "Episode"
	}
	if enriched != nil && enriched.SeriesID != "" {
		linkID = enriched.SeriesID
		linkType = "Series"
	}
	replyMarkup := s.buildEmbyInlineButtonMarkup(linkID, linkType)
	var posterBytes []byte
	posterFilename := ""
	if enriched != nil && len(enriched.PosterBytes) > 0 {
		posterBytes = enriched.PosterBytes
		posterFilename = enriched.PosterFilename
	}
	hasSpoiler := s.isMosaicLibrary(batch.libraryID, batch.libraryName)
	s.dispatchLibraryMessage(ctx, SourceEmby, EventLibraryNew, batch.seriesName, msg, parseMode, "episode", batch.posterURL, posterBytes, posterFilename, hasSpoiler, replyMarkup)
}

func (s *Service) buildEmbyInlineButtonMarkup(itemID, itemType string) map[string]any {
	link := buildEmbyItemLink(s.embyLinkBase(), itemID, itemType, s.embyLinkStyle)
	if link == "" {
		return nil
	}
	return map[string]any{
		"inline_keyboard": [][]map[string]any{
			{
				{
					"text": "🔗 跳转详情",
					"url":  link,
				},
			},
		},
	}
}

func (s *Service) resolveLibraryTargets(mediaKind string) (tgChatIDs []string, useWeCom bool) {
	s.cfgMu.RLock()
	libChannels := append([]string(nil), s.cfg.LibraryNotifyChannels...)
	notifyChannels := cloneChannelTargets(s.cfg.NotifyChannels)
	notifyGroups := cloneChannelTargets(s.cfg.NotifyGroups)
	tgChatIDOverride := strings.TrimSpace(s.tgChatID)
	s.cfgMu.RUnlock()

	seenChat := make(map[string]struct{})
	addChat := func(id string) {
		key := strings.TrimSpace(id)
		if _, dup := seenChat[key]; dup {
			return
		}
		seenChat[key] = struct{}{}
		tgChatIDs = append(tgChatIDs, key)
	}

	if len(libChannels) == 0 {
		// Backward-compatible default when library_notify_channels is not explicitly configured.
		if s.tg != nil && s.tg.Configured() {
			if ids := splitCSVChatIDs(tgChatIDOverride); len(ids) > 0 {
				for _, id := range ids {
					addChat(id)
				}
			} else {
				addChat("")
			}
		}
		if s.wecom != nil && s.wecom.Configured() {
			useWeCom = true
		}
		return tgChatIDs, useWeCom
	}

	for _, ch := range libChannels {
		switch strings.ToLower(strings.TrimSpace(ch)) {
		case "tg_channel":
			for _, target := range notifyChannels {
				if target.AllowsMediaType(mediaKind) {
					addChat(target.ChatID)
				}
			}
		case "tg_group":
			for _, target := range notifyGroups {
				if target.AllowsMediaType(mediaKind) {
					addChat(target.ChatID)
				}
			}
		case "tg_bot", "telegram":
			if s.tg != nil && s.tg.Configured() {
				if ids := splitCSVChatIDs(tgChatIDOverride); len(ids) > 0 {
					for _, id := range ids {
						addChat(id)
					}
				} else {
					addChat(s.tg.DefaultChatID())
				}
			}
		case "wecom":
			if s.wecom != nil && s.wecom.Configured() {
				useWeCom = true
			}
		}
	}
	return tgChatIDs, useWeCom
}

func (s *Service) dispatchLibraryMessage(
	ctx context.Context,
	source, eventType, title, msg, parseMode, mediaKind, posterURL string,
	posterBytes []byte,
	posterFilename string,
	hasSpoiler bool,
	replyMarkup any,
) DispatchResult {
	if s.cfg.DryRun {
		s.mu.Lock()
		s.stats.DryRunSent++
		s.mu.Unlock()
		if s.deleteAfter > 0 {
			s.scheduleDryRunDelete(title)
		}
		res := DispatchResult{
			Outcome:  OutcomeDryRun,
			Reason:   "dry_run_shadow_mode",
			Event:    eventType,
			Title:    title,
			Message:  msg,
			Channels: []string{"dry_run"},
			DryRun:   true,
		}
		s.recordDelivery(ctx, source, eventType, OutcomeDryRun, res.Reason, msg, res.Channels)
		return res
	}

	tgTargets, useWeCom := s.resolveLibraryTargets(mediaKind)
	var channels []string
	var errs []string

	if useWeCom && s.wecom != nil && s.wecom.Configured() {
		wecomMsg := msg
		if parseMode == "HTML" {
			wecomMsg = stripHTMLTags(msg)
		}
		if err := s.wecom.SendText(ctx, wecomMsg); err != nil {
			errs = append(errs, "wecom: "+err.Error())
		} else {
			channels = append(channels, "wecom")
		}
	}

	if s.tg != nil && s.tg.Configured() && len(tgTargets) > 0 {
		caption := msg
		if parseMode == "" {
			caption = truncateStr(msg, 1000)
		}
		plainFallback := msg
		if parseMode == "HTML" {
			plainFallback = stripHTMLTags(msg)
		}
		for _, chatID := range tgTargets {
			var tgRes *telegram.MessageResult
			var err error
			if len(posterBytes) > 0 {
				tgRes, err = s.tg.SendPhoto(ctx, telegram.SendPhotoRequest{
					ChatID:      chatID,
					PhotoBytes:  posterBytes,
					Filename:    posterFilename,
					Caption:     caption,
					ParseMode:   parseMode,
					ReplyMarkup: replyMarkup,
					HasSpoiler:  hasSpoiler,
				})
				if err != nil && parseMode != "" {
					tgRes, err = s.tg.SendPhoto(ctx, telegram.SendPhotoRequest{
						ChatID:      chatID,
						PhotoBytes:  posterBytes,
						Filename:    posterFilename,
						Caption:     truncateStr(plainFallback, 1000),
						ReplyMarkup: replyMarkup,
						HasSpoiler:  hasSpoiler,
					})
				}
				if err != nil {
					tgRes, err = s.tg.SendMessage(ctx, telegram.SendMessageRequest{
						ChatID:      chatID,
						Text:        msg,
						ParseMode:   parseMode,
						ReplyMarkup: replyMarkup,
					})
				}
			} else if posterURL != "" {
				tgRes, err = s.tg.SendPhoto(ctx, telegram.SendPhotoRequest{
					ChatID:      chatID,
					Photo:       posterURL,
					Caption:     caption,
					ParseMode:   parseMode,
					ReplyMarkup: replyMarkup,
					HasSpoiler:  hasSpoiler,
				})
				if err != nil {
					tgRes, err = s.tg.SendMessage(ctx, telegram.SendMessageRequest{
						ChatID:      chatID,
						Text:        msg,
						ParseMode:   parseMode,
						ReplyMarkup: replyMarkup,
					})
				}
			} else {
				tgRes, err = s.tg.SendMessage(ctx, telegram.SendMessageRequest{
					ChatID:      chatID,
					Text:        msg,
					ParseMode:   parseMode,
					ReplyMarkup: replyMarkup,
				})
			}
			if err != nil && parseMode != "" {
				tgRes, err = s.tg.SendMessage(ctx, telegram.SendMessageRequest{
					ChatID:      chatID,
					Text:        plainFallback,
					ReplyMarkup: replyMarkup,
				})
			}

			if err != nil {
				errs = append(errs, "telegram("+fallbackStr(chatID, "default")+"): "+err.Error())
			} else {
				if tgRes != nil && tgRes.MessageID > 0 {
					sentChat := tgRes.ChatID
					if sentChat == "" {
						sentChat = chatID
					}
					if sentChat == "" {
						sentChat = s.effectiveTGChatID()
					}
					s.trackChannelMessageForUnpin(sentChat, tgRes.MessageID)
				}
				defaultChat := s.effectiveTGChatID()
				label := "telegram"
				if chatID != "" && chatID != defaultChat {
					label = "tg_channel:" + chatID
				}
				channels = append(channels, label)
				if s.deleteAfter > 0 && tgRes != nil && tgRes.MessageID > 0 {
					delChat := tgRes.ChatID
					if delChat == "" {
						delChat = chatID
					}
					if delChat == "" {
						delChat = defaultChat
					}
					s.scheduleTelegramDelete(delChat, tgRes.MessageID)
				}
			}
		}
	}

	outcome := OutcomeSent
	reason := ""
	if len(errs) > 0 {
		s.mu.Lock()
		s.stats.Errors += int64(len(errs))
		s.mu.Unlock()
		reason = strings.Join(errs, "; ")
		if len(channels) == 0 {
			outcome = OutcomeError
		}
	}
	if len(channels) > 0 {
		s.mu.Lock()
		s.stats.Sent++
		s.mu.Unlock()
	} else if len(errs) == 0 {
		outcome = OutcomeIgnored
		reason = "no_channels_configured"
	}

	res := DispatchResult{
		Outcome:  outcome,
		Reason:   reason,
		Event:    eventType,
		Title:    title,
		Message:  msg,
		Channels: channels,
		DryRun:   false,
	}
	s.recordDelivery(ctx, source, eventType, outcome, reason, msg, channels)
	return res
}

func (s *Service) dispatchMessage(ctx context.Context, source, eventType, title, msg, posterURL string, autoDeleteLibrary bool) DispatchResult {
	return s.dispatchMessageWithMode(ctx, source, eventType, title, msg, posterURL, "", autoDeleteLibrary)
}

func (s *Service) dispatchMessageWithMode(ctx context.Context, source, eventType, title, msg, posterURL, parseMode string, autoDeleteLibrary bool) DispatchResult {
	// DryRun shadow switch: execute full formatting & logging pipeline, NEVER call external TG/WeCom!
	if s.cfg.DryRun {
		s.mu.Lock()
		s.stats.DryRunSent++
		s.mu.Unlock()

		if autoDeleteLibrary && s.deleteAfter > 0 {
			s.scheduleDryRunDelete(title)
		}

		res := DispatchResult{
			Outcome:  OutcomeDryRun,
			Reason:   "dry_run_shadow_mode",
			Event:    eventType,
			Title:    title,
			Message:  msg,
			Channels: []string{"dry_run"},
			DryRun:   true,
		}
		s.recordDelivery(ctx, source, eventType, OutcomeDryRun, res.Reason, msg, res.Channels)
		return res
	}

	var channels []string
	var errs []string

	if s.tg != nil && s.tg.Configured() {
		targetChatIDs := splitCSVChatIDs(s.configuredTGChatID())
		if len(targetChatIDs) == 0 {
			targetChatIDs = []string{""}
		}
		tgSent := false
		for _, targetChatID := range targetChatIDs {
			var tgRes *telegram.MessageResult
			var err error
			if posterURL != "" {
				tgRes, err = s.tg.SendPhoto(ctx, telegram.SendPhotoRequest{
					ChatID:    targetChatID,
					Photo:     posterURL,
					Caption:   msg,
					ParseMode: parseMode,
				})
			} else {
				tgRes, err = s.tg.SendMessage(ctx, telegram.SendMessageRequest{
					ChatID:    targetChatID,
					Text:      msg,
					ParseMode: parseMode,
				})
			}
			if err != nil && parseMode != "" {
				tgRes, err = s.tg.SendMessage(ctx, telegram.SendMessageRequest{
					ChatID: targetChatID,
					Text:   stripHTMLTags(msg),
				})
			}
			if err != nil {
				errs = append(errs, "telegram: "+err.Error())
			} else {
				tgSent = true
				if tgRes != nil && tgRes.MessageID > 0 {
					sentChat := tgRes.ChatID
					if sentChat == "" {
						sentChat = targetChatID
					}
					if sentChat == "" {
						sentChat = s.effectiveTGChatID()
					}
					s.trackChannelMessageForUnpin(sentChat, tgRes.MessageID)
				}
				if autoDeleteLibrary && s.deleteAfter > 0 && tgRes != nil && tgRes.MessageID > 0 {
					chatID := tgRes.ChatID
					if chatID == "" {
						chatID = targetChatID
					}
					if chatID == "" {
						chatID = s.effectiveTGChatID()
					}
					s.scheduleTelegramDelete(chatID, tgRes.MessageID)
				}
			}
		}
		if tgSent {
			channels = append(channels, "telegram")
		}
	}

	if s.wecom != nil && s.wecom.Configured() {
		wecomMsg := msg
		if parseMode == "HTML" {
			wecomMsg = stripHTMLTags(msg)
		}
		if err := s.wecom.SendText(ctx, wecomMsg); err != nil {
			errs = append(errs, "wecom: "+err.Error())
		} else {
			channels = append(channels, "wecom")
		}
	}

	outcome := OutcomeSent
	reason := ""
	if len(errs) > 0 {
		s.mu.Lock()
		s.stats.Errors += int64(len(errs))
		s.mu.Unlock()
		reason = strings.Join(errs, "; ")
		if len(channels) == 0 {
			outcome = OutcomeError
		}
	}
	if len(channels) > 0 {
		s.mu.Lock()
		s.stats.Sent++
		s.mu.Unlock()
	} else if len(errs) == 0 {
		outcome = OutcomeIgnored
		reason = "no_channels_configured"
	}

	res := DispatchResult{
		Outcome:  outcome,
		Reason:   reason,
		Event:    eventType,
		Title:    title,
		Message:  msg,
		Channels: channels,
		DryRun:   false,
	}
	s.recordDelivery(ctx, source, eventType, outcome, reason, msg, channels)
	return res
}

func (s *Service) scheduleTelegramDelete(chatID string, messageID int64) {
	now := s.nowFn().UTC()
	deleteAt := now.Add(s.deleteAfter)
	s.persistPendingDelete(chatID, messageID, deleteAt, now)
	s.schedulePendingDelete(chatID, messageID, deleteAt, now, 0, s.deleteAfter)
}

func (s *Service) schedulePendingDelete(chatID string, messageID int64, deleteAt, createdAt time.Time, attempts int, delay time.Duration) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.nextDeleteID++
	taskID := s.nextDeleteID
	task := &pendingDeleteTask{
		id:        taskID,
		chatID:    chatID,
		messageID: messageID,
		deleteAt:  deleteAt,
		createdAt: createdAt,
		attempts:  attempts,
	}
	if delay < 0 {
		delay = 0
	}
	task.timer = time.AfterFunc(delay, func() {
		s.executeTelegramDelete(taskID)
	})
	s.pendingDeletes[taskID] = task
	s.mu.Unlock()
}

func (s *Service) executeTelegramDelete(taskID uint64) {
	s.mu.Lock()
	task, ok := s.pendingDeletes[taskID]
	if !ok || s.closed {
		s.mu.Unlock()
		return
	}
	delete(s.pendingDeletes, taskID)
	s.bgWG.Add(1)
	s.mu.Unlock()

	defer s.bgWG.Done()

	if s.cfg.DryRun || s.tg == nil || !s.tg.Configured() {
		return
	}

	delCtx, cancel := context.WithTimeout(s.bgCtx, 10*time.Second)
	defer cancel()
	if err := s.tg.DeleteMessage(delCtx, task.chatID, task.messageID); err != nil {
		s.mu.Lock()
		s.stats.Errors++
		s.mu.Unlock()
		if s.logger != nil {
			s.logger.Warn("notify auto-delete telegram message failed",
				"message_id", task.messageID,
				"error", err.Error(),
			)
		}
		s.handleTelegramDeleteFailure(task, err)
		return
	}
	s.removePendingDeleteRow(task.chatID, task.messageID)
	s.mu.Lock()
	s.stats.Deleted++
	s.mu.Unlock()
	if s.logger != nil {
		s.logger.Info("notify auto-deleted telegram message",
			"message_id", task.messageID,
		)
	}
}

func (s *Service) handleTelegramDeleteFailure(task *pendingDeleteTask, err error) {
	if isPermanentTelegramDeleteError(err) || s.nowFn().UTC().Sub(task.createdAt) > pendingDeleteRetention {
		s.removePendingDeleteRow(task.chatID, task.messageID)
		return
	}

	attempts := task.attempts + 1
	s.updatePendingDeleteAttempts(task.chatID, task.messageID, attempts)
	if attempts >= pendingDeleteMaxAttempts {
		if s.logger != nil {
			s.logger.Warn("notify auto-delete giving up after retries",
				"message_id", task.messageID,
				"attempts", attempts,
			)
		}
		s.removePendingDeleteRow(task.chatID, task.messageID)
		return
	}

	s.schedulePendingDelete(task.chatID, task.messageID, task.deleteAt, task.createdAt, attempts, s.deleteRetryDelay)
}

func (s *Service) scheduleDryRunDelete(title string) {
	s.mu.Lock()
	s.stats.DryRunDeleted++
	s.mu.Unlock()
	if s.logger != nil {
		s.logger.Info("notify dry-run auto-delete scheduled (no external call)",
			"title", title,
			"delete_after_seconds", int64(s.deleteAfter.Seconds()),
		)
	}
}

func (s *Service) recordDelivery(ctx context.Context, source, eventType string, outcome DispatchOutcome, reason, summary string, channels []string) {
	now := s.nowFn().UTC()
	rec := DeliveryRecord{
		Timestamp: now.Format(time.RFC3339),
		Source:    source,
		EventType: eventType,
		Outcome:   outcome,
		Reason:    reason,
		Summary:   truncateStr(summary, 240),
		Channels:  append([]string(nil), channels...),
		DryRun:    s.cfg.DryRun,
	}

	s.mu.Lock()
	s.recentLogs = append(s.recentLogs, rec)
	if len(s.recentLogs) > maxDeliveryLogMemory {
		s.recentLogs = s.recentLogs[len(s.recentLogs)-maxDeliveryLogMemory:]
	}
	s.mu.Unlock()

	if s.logger != nil {
		s.logger.Info("notify event processed",
			"source", source,
			"event_type", eventType,
			"outcome", string(outcome),
			"reason", reason,
			"channels", channels,
			"dry_run", s.cfg.DryRun,
		)
	}

	if s.telemetry != nil && s.telemetry.Writer != nil {
		statusCode := 200
		if outcome == OutcomeError {
			statusCode = 502
		}
		writeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = s.telemetry.Writer.ExecContext(writeCtx, `
			INSERT INTO webhook_delivery_logs (source, event_type, status_code, duration_ms, summary, created_at)
			VALUES (?, ?, ?, 0, ?, ?)
		`, source, eventType, statusCode, rec.Summary, now.UTC().Format(sqliteTimeLayout))
	}
}

// StatusSnapshot returns a thread-safe snapshot of notification engine state and metrics.
func (s *Service) StatusSnapshot() map[string]any {
	s.mu.Lock()
	stats := s.stats
	pendingBatches := len(s.batches)
	pendingDeletes := len(s.pendingDeletes)
	recent := make([]DeliveryRecord, len(s.recentLogs))
	copy(recent, s.recentLogs)
	s.mu.Unlock()

	s.cfgMu.RLock()
	blockedIDs := make([]string, 0, len(s.libBlockedIDs))
	for k := range s.libBlockedIDs {
		blockedIDs = append(blockedIDs, k)
	}
	sort.Strings(blockedIDs)

	blockedNames := append([]string(nil), s.libBlockedNames...)

	mosaicIDs := make([]string, 0, len(s.libMosaicIDs))
	for k := range s.libMosaicIDs {
		mosaicIDs = append(mosaicIDs, k)
	}
	sort.Strings(mosaicIDs)

	pbExcludedIDs := make([]string, 0, len(s.pbExcludedIDs))
	for k := range s.pbExcludedIDs {
		pbExcludedIDs = append(pbExcludedIDs, k)
	}
	sort.Strings(pbExcludedIDs)
	s.cfgMu.RUnlock()

	return map[string]any{
		"domain":                   DomainName,
		"dry_run":                  s.cfg.DryRun,
		"episode_debounce_seconds": int64(s.debounceWindow.Seconds()),
		"delete_after_seconds":     int64(s.deleteAfter.Seconds()),
		"blocked_library_ids":      blockedIDs,
		"blocked_library_names":    blockedNames,
		"mosaic_library_ids":       mosaicIDs,
		"playback_excluded_ids":    pbExcludedIDs,
		"pending_episode_batches":  pendingBatches,
		"pending_auto_deletes":     pendingDeletes,
		"telegram_configured":      s.tg != nil && s.tg.Configured(),
		"wecom_configured":         s.wecom != nil && s.wecom.Configured(),
		"stats":                    stats,
		"recent_deliveries":        recent,
	}
}

// Stats returns a copy of current counters.
func (s *Service) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

// RecentDeliveries returns a copy of the in-memory recent delivery log buffer.
func (s *Service) RecentDeliveries() []DeliveryRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DeliveryRecord, len(s.recentLogs))
	copy(out, s.recentLogs)
	return out
}

func (s *Service) handleWebhookHTTP(w http.ResponseWriter, r *http.Request) {
	events, err := ParseHTTPWebhookEvents(r, DefaultWebhookMaxBodyBytes)
	if err != nil {
		writeNotifyJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": err.Error(),
		})
		return
	}

	res := DispatchResult{Outcome: OutcomeIgnored, Reason: "empty_event_list", DryRun: s.cfg.DryRun}
	var arrivals map[fbzArrivalKey]struct{}
	if len(events) > 1 {
		arrivals = make(map[fbzArrivalKey]struct{})
	}
	for _, ev := range events {
		res = s.handleEvent(r.Context(), ev, arrivals)
	}
	code := http.StatusOK
	if res.Outcome == OutcomeError {
		code = http.StatusBadGateway
	}
	writeNotifyJSON(w, code, map[string]any{
		"status": "ok",
		"result": res,
	})
}

func (s *Service) handleStatusHTTP(w http.ResponseWriter, r *http.Request) {
	writeNotifyJSON(w, http.StatusOK, s.StatusSnapshot())
}

func (s *Service) handleTestHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Title   string `json:"title"`
		Message string `json:"message"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	title := strings.TrimSpace(body.Title)
	if title == "" {
		title = "MediaHub 通知连通性测试"
	}
	ev := &Event{
		Source:      SourceSystem,
		EventType:   EventSystemNotificationTest,
		Title:       title,
		Description: strings.TrimSpace(body.Message),
		ServerName:  "MediaHub-Go",
		Timestamp:   s.nowFn().UTC(),
	}
	res := s.HandleEvent(r.Context(), ev)
	writeNotifyJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"result": res,
	})
}

func (s *Service) formatRichLibraryNewMessage(ev *Event, info *EnrichedMediaInfo) string {
	title := fallbackStr(ev.ItemName, ev.Title)
	year := ev.ProductionYear
	libName := strings.TrimSpace(ev.LibraryName)
	overview := strings.TrimSpace(ev.Overview)
	var rating float64
	var genres []string

	if info != nil {
		if title == "" && info.Title != "" {
			title = info.Title
		}
		if year == 0 && info.Year > 0 {
			year = info.Year
		}
		if libName == "" && info.LibraryName != "" {
			libName = info.LibraryName
		}
		if overview == "" && info.Overview != "" {
			overview = info.Overview
		}
		rating = info.CommunityRating
		genres = info.Genres
	}

	var b strings.Builder
	b.WriteString("<b>✅ 入库完成 · ")
	b.WriteString(escCardText(title, 100))
	if year > 0 {
		fmt.Fprintf(&b, " (%d)", year)
	}
	b.WriteString("</b>")
	if libName != "" {
		fmt.Fprintf(&b, "\n📚 媒体库: %s", escCardText(libName, 80))
	}
	if rating > 0 || len(genres) > 0 {
		b.WriteString("\n")
		parts := make([]string, 0, 2)
		if rating > 0 {
			parts = append(parts, fmt.Sprintf("⭐ %.1f", rating))
		}
		if len(genres) > 0 {
			maxG := genres
			if len(maxG) > 3 {
				maxG = maxG[:3]
			}
			parts = append(parts, "🏷️ "+escCardText(strings.Join(maxG, " / "), 80))
		}
		b.WriteString(strings.Join(parts, " | "))
	}
	if ov := cleanCardText(overview, 650); ov != "" {
		fmt.Fprintf(&b, "\n\n<blockquote expandable>%s</blockquote>", escCardText(ov, 650))
	}
	return b.String()
}

func (s *Service) formatRichEpisodeBatchMessage(batch *episodeBatch, info *EnrichedMediaInfo) string {
	seriesName := batch.seriesName
	year := 0
	libName := strings.TrimSpace(batch.libraryName)
	overview := ""
	var rating float64
	var genres []string
	if info != nil {
		if info.SeriesName != "" {
			seriesName = info.SeriesName
		}
		year = info.Year
		if libName == "" && info.LibraryName != "" {
			libName = info.LibraryName
		}
		overview = info.Overview
		rating = info.CommunityRating
		genres = info.Genres
	}

	rangeStr := formatEpisodeRanges(batch.episodes)
	var b strings.Builder
	fmt.Fprintf(&b, "<b>✅ 入库完成 · %s", escCardText(seriesName, 100))
	if year > 0 {
		fmt.Fprintf(&b, " (%d)", year)
	}
	b.WriteString("</b>")
	if len(batch.episodes) == 1 {
		fmt.Fprintf(&b, "\n📺 %s · 本次入库 1 集", escCardText(rangeStr, 100))
	} else {
		fmt.Fprintf(&b, "\n📺 %s · 共 %d 集", escCardText(rangeStr, 100), len(batch.episodes))
	}
	if libName != "" {
		fmt.Fprintf(&b, "\n📚 媒体库: %s", escCardText(libName, 80))
	}
	if rating > 0 || len(genres) > 0 {
		b.WriteString("\n")
		parts := make([]string, 0, 2)
		if rating > 0 {
			parts = append(parts, fmt.Sprintf("⭐ %.1f", rating))
		}
		if len(genres) > 0 {
			maxG := genres
			if len(maxG) > 3 {
				maxG = maxG[:3]
			}
			parts = append(parts, "🏷️ "+escCardText(strings.Join(maxG, " / "), 80))
		}
		b.WriteString(strings.Join(parts, " | "))
	}
	if ov := cleanCardText(overview, 650); ov != "" {
		fmt.Fprintf(&b, "\n\n<blockquote expandable>%s</blockquote>", escCardText(ov, 650))
	}
	return b.String()
}

func formatPlaybackMessage(ev *Event) string {
	action := "▶️ 开始播放"
	if ev.EventType == EventPlaybackStop {
		action = "⏹️ 停止播放"
		if ev.PlayedToCompletion {
			action = "✅ 观看完成"
		}
	}
	user := fallbackStr(ev.UserName, "未知用户")
	title := fallbackStr(ev.ItemName, ev.Title)
	if ev.IsEpisode() && ev.SeriesName != "" {
		title = fmt.Sprintf("%s %s", ev.SeriesName, ev.EpisodeCode())
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s | %s\n影片: %s", action, user, title)
	if ev.DeviceName != "" || ev.ClientName != "" {
		fmt.Fprintf(&b, "\n设备: %s (%s)", fallbackStr(ev.DeviceName, "-"), fallbackStr(ev.ClientName, "-"))
	}
	return b.String()
}

func formatGenericMessage(ev *Event) string {
	var b strings.Builder
	fmt.Fprintf(&b, "📢 [%s] %s", fallbackStr(ev.Source, SourceSystem), fallbackStr(ev.Title, ev.EventType))
	if ev.Description != "" {
		fmt.Fprintf(&b, "\n%s", truncateStr(ev.Description, 200))
	}
	return b.String()
}

func fallbackStr(v, def string) string {
	if strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func truncateStr(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "..."
}

// AttachGapEpisodeAdded registers the reconciliation callback before serving webhooks.
func (s *Service) AttachGapEpisodeAdded(fn func(context.Context, string, int, int) error) {
	s.gapEpisodeAdded = fn
}

// RefinerWebhookSignal carries normalized media-change fields from incoming
// Emby/FBZ webhooks for refiner cache invalidation and auto-rescan.
type RefinerWebhookSignal struct {
	EventType   string
	ItemID      string
	ItemType    string
	LibraryID   string
	LibraryName string
	Path        string
	OldFiles    []string
	IsWash      bool
}

// AttachRefinerWebhookSignalHook registers a full-signal callback invoked
// non-blockingly on library.new / item.added / item.updated / item.deleted /
// wash webhooks.
func (s *Service) AttachRefinerWebhookSignalHook(fn func(ctx context.Context, sig RefinerWebhookSignal)) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.refinerWebhookHook = fn
}

// AttachRefinerWebhookHook registers a callback invoked on library.new and
// item.deleted webhooks so the refiner probe cache invalidates ONLY changed items.
func (s *Service) AttachRefinerWebhookHook(fn func(ctx context.Context, eventType, itemID, path string, oldFiles []string, isWash bool)) {
	if fn == nil {
		s.AttachRefinerWebhookSignalHook(nil)
		return
	}
	s.AttachRefinerWebhookSignalHook(func(ctx context.Context, sig RefinerWebhookSignal) {
		fn(ctx, sig.EventType, sig.ItemID, sig.Path, sig.OldFiles, sig.IsWash)
	})
}

var refinerAdultLibraryNames = []string{"cospuri", "合集", "小姐姐", "里番", "麻豆"}

func isRefinerEligibleWebhookEvent(ev *Event) bool {
	if ev == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(ev.ItemType)) {
	case "", "movie", "episode", "season", "series":
	default:
		return false
	}
	for _, adult := range refinerAdultLibraryNames {
		if matchesLibraryTarget(ev, adult) {
			return false
		}
	}
	return true
}

func (s *Service) invokeRefinerWebhookHook(ctx context.Context, ev *Event) {
	if s == nil || ev == nil || !isRefinerEligibleWebhookEvent(ev) {
		return
	}
	s.cfgMu.RLock()
	hook := s.refinerWebhookHook
	s.cfgMu.RUnlock()
	if hook == nil {
		return
	}
	sig := RefinerWebhookSignal{
		EventType:   ev.EventType,
		ItemID:      ev.ItemID,
		ItemType:    ev.ItemType,
		LibraryID:   ev.LibraryID,
		LibraryName: ev.LibraryName,
		Path:        ev.Path,
		OldFiles:    append([]string(nil), ev.OldFiles...),
		IsWash:      ev.IsWash,
	}
	hookCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
	go func() {
		defer cancel()
		hook(hookCtx, sig)
	}()
}

func (s *Service) AttachFBZRequestLibraryAdded(fn func(string, int64, string)) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.fbzRequestLibraryAdded = fn
}

// AttachFBZRequestEvent registers a real-time callback invoked when FBZ pushes
// hosting.request.* webhooks (created/approved/fulfilled/rejected).
func (s *Service) AttachFBZRequestEvent(fn func(string, string, int64, string)) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	s.fbzRequestEvent = fn
}

type fbzArrivalKey struct {
	mediaType string
	tmdbID    int64
	title     string
}

func (s *Service) queueFBZLibraryArrival(ev *Event, arrivals map[fbzArrivalKey]struct{}) {
	s.cfgMu.RLock()
	queue, dryRun := s.fbzRequestLibraryAdded, s.cfg.DryRun
	s.cfgMu.RUnlock()
	if queue == nil || dryRun {
		return
	}
	var mediaType string
	switch {
	case strings.EqualFold(ev.ItemType, "Movie"):
		mediaType = "movie"
	case ev.IsEpisode(), strings.EqualFold(ev.ItemType, "Series"), strings.EqualFold(ev.ItemType, "Season"):
		mediaType = "tv"
	}
	title := strings.TrimSpace(firstNonEmpty(ev.SeriesName, ev.ItemName, ev.Title))
	id := max(0, ev.TMDBID)
	if arrivals != nil {
		key := fbzArrivalKey{mediaType: mediaType, tmdbID: id}
		if id == 0 {
			key.title = title
		}
		if _, seen := arrivals[key]; seen {
			return
		}
		arrivals[key] = struct{}{}
	}
	queue(mediaType, id, title)
}

// SendGapAutoFillSummary sends the inspection summary through configured Telegram and WeCom clients.
func (s *Service) SendGapAutoFillSummary(ctx context.Context, message string) error {
	return s.sendSystemNotice(ctx, "gap.autofill", message, nil)
}

func (s *Service) SendFBZRequestSyncNotice(ctx context.Context, message string) error {
	return s.sendSystemNotice(ctx, "fbz.request.sync", message, nil)
}

// SendTransferNotice sends a 115/HDHive/Aiying transfer outcome alert to configured Telegram and WeCom targets.
func (s *Service) SendTransferNotice(ctx context.Context, message string) error {
	return s.sendSystemNotice(ctx, "transfer.notice", message, nil)
}

// SendSubscriptionAssistantNotice sends a throttled Subscription Assistant Enhanced notice.
func (s *Service) SendSubscriptionAssistantNotice(ctx context.Context, eventKey, message string) error {
	event := "subscription.assistant"
	if k := strings.TrimSpace(eventKey); k != "" {
		event = "subscription.assistant." + k
	}
	return s.sendSystemNotice(ctx, event, message, nil)
}

// SendTransferNoticeWithButtons sends a transfer alert with optional Telegram inline URL buttons
// (each entry is a {text, url} map).
func (s *Service) SendTransferNoticeWithButtons(ctx context.Context, message string, buttons []map[string]string) error {
	var markup any
	row := make([]map[string]string, 0, len(buttons))
	for _, b := range buttons {
		text := strings.TrimSpace(b["text"])
		u := strings.TrimSpace(b["url"])
		if text != "" && (strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")) {
			row = append(row, map[string]string{"text": text, "url": u})
		}
	}
	if len(row) > 0 {
		markup = map[string]any{"inline_keyboard": [][]map[string]string{row}}
	}
	return s.sendSystemNotice(ctx, "transfer.notice", message, markup)
}

const defaultSystemNoticeAttemptTimeout = 15 * time.Second

var defaultSystemNoticeRetryDelays = []time.Duration{
	1 * time.Second,
	3 * time.Second,
}

func isTelegramHTMLParseError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "can't parse entities") ||
		strings.Contains(lower, "unsupported start tag") ||
		strings.Contains(lower, "can't find end of the entity") {
		return true
	}
	return strings.Contains(lower, "http=400") &&
		(strings.Contains(lower, "parse") || strings.Contains(lower, "entit") || strings.Contains(lower, "tag") || strings.Contains(lower, "utf-8"))
}

func isTelegramMarkupError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "inline keyboard") ||
		strings.Contains(lower, "button_url_invalid") ||
		strings.Contains(lower, "reply_markup") {
		return true
	}
	return strings.Contains(lower, "http=400") &&
		(strings.Contains(lower, "button") || strings.Contains(lower, "url") || strings.Contains(lower, "markup"))
}

func isTransientTelegramError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	lower := strings.ToLower(err.Error())
	for _, token := range []string{
		"context deadline exceeded",
		"timeout",
		"tls handshake",
		"eof",
		"connection reset",
		"connection refused",
		"broken pipe",
		"temporary failure",
		"http=429",
		"error_code=429",
		"too many requests",
		"http=500",
		"http=502",
		"http=503",
		"http=504",
		"bad gateway",
		"service unavailable",
		"gateway timeout",
	} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func (s *Service) systemNoticeTiming() (time.Duration, []time.Duration) {
	perAttempt := s.systemNoticeAttemptTimeout
	if perAttempt <= 0 {
		perAttempt = defaultSystemNoticeAttemptTimeout
	}
	delays := s.systemNoticeRetryDelays
	if delays == nil {
		delays = defaultSystemNoticeRetryDelays
	}
	return perAttempt, delays
}

func (s *Service) sendTelegramSystemNoticeToChat(ctx context.Context, targetChatID, msg string, replyMarkup any) error {
	perAttempt, retryDelays := s.systemNoticeTiming()
	sendOnce := func(req telegram.SendMessageRequest) error {
		attemptCtx, cancel := context.WithTimeout(ctx, perAttempt)
		defer cancel()
		_, err := s.tg.SendMessage(attemptCtx, req)
		return err
	}

	var lastErr error
	for attempt := 0; attempt <= len(retryDelays); attempt++ {
		err := sendOnce(telegram.SendMessageRequest{
			ChatID:                targetChatID,
			Text:                  msg,
			ParseMode:             "HTML",
			ReplyMarkup:           replyMarkup,
			DisableWebPagePreview: true,
		})
		if err == nil {
			return nil
		}
		if isTelegramHTMLParseError(err) {
			return sendOnce(telegram.SendMessageRequest{
				ChatID:                targetChatID,
				Text:                  stripHTMLTags(msg),
				ReplyMarkup:           replyMarkup,
				DisableWebPagePreview: true,
			})
		}
		if replyMarkup != nil && isTelegramMarkupError(err) {
			return sendOnce(telegram.SendMessageRequest{
				ChatID:                targetChatID,
				Text:                  msg,
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
			})
		}
		lastErr = err
		if !isTransientTelegramError(err) || attempt >= len(retryDelays) || ctx.Err() != nil {
			return lastErr
		}
		delay := retryDelays[attempt]
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return lastErr
			case <-timer.C:
			}
		}
	}
	return lastErr
}

func (s *Service) sendSystemNotice(ctx context.Context, event, message string, replyMarkup any) error {
	if s.cfg.DryRun || s.isNotifyDisabled() {
		return nil
	}
	msg := strings.TrimSpace(message)
	if msg == "" {
		return nil
	}
	perAttempt, _ := s.systemNoticeTiming()
	var channels []string
	var errs []string
	if s.tg != nil && s.tg.Configured() {
		targetChatIDs := splitCSVChatIDs(s.configuredTGChatID())
		if len(targetChatIDs) == 0 {
			targetChatIDs = []string{""}
		}
		chatErrs := make([]error, len(targetChatIDs))
		if len(targetChatIDs) == 1 {
			chatErrs[0] = s.sendTelegramSystemNoticeToChat(ctx, targetChatIDs[0], msg, replyMarkup)
		} else {
			var wg sync.WaitGroup
			for i, targetChatID := range targetChatIDs {
				wg.Add(1)
				go func(idx int, cid string) {
					defer wg.Done()
					chatErrs[idx] = s.sendTelegramSystemNoticeToChat(ctx, cid, msg, replyMarkup)
				}(i, targetChatID)
			}
			wg.Wait()
		}
		tgSent := false
		for _, err := range chatErrs {
			if err != nil {
				errs = append(errs, "telegram: "+err.Error())
			} else {
				tgSent = true
			}
		}
		if tgSent {
			channels = append(channels, "telegram")
		}
	}
	if s.wecom != nil && s.wecom.Configured() {
		wecomCtx, cancel := context.WithTimeout(ctx, perAttempt)
		err := s.wecom.SendText(wecomCtx, stripHTMLTags(msg))
		cancel()
		if err != nil {
			errs = append(errs, "wecom: "+err.Error())
		} else {
			channels = append(channels, "wecom")
		}
	}
	recCtx, recCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer recCancel()
	if len(channels) == 0 {
		reason := "no_channel_configured"
		if len(errs) > 0 {
			reason = strings.Join(errs, "; ")
		}
		s.recordDelivery(recCtx, "system", event, OutcomeError, reason, stripHTMLTags(msg), nil)
		if len(errs) > 0 {
			return errors.New(reason)
		}
		return errors.New("未配置 Telegram 或企业微信通知渠道")
	}
	s.recordDelivery(recCtx, "system", event, OutcomeSent, strings.Join(errs, "; "), stripHTMLTags(msg), channels)
	return nil
}
