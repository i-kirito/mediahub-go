package automation

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/robfig/cron/v3"
)

// AlertFunc receives safety-stop and IP-change alerts (wired to MediaHub's notifySvc).
type AlertFunc func(ctx context.Context, eventType, message string) error

// Option configures automation.Service.
type Option func(*Service)

// Service orchestrates SubX Phase 2 clean-room automation:
// 1) Shared Telegram account lease & single-session MTProto coordination
// 2) Telegram scheduled bot/group/channel tasks
// 3) Telegram keyword / numeric threshold auto-reply rules
// 4) Pure-Go WeCom dynamic IP detector, CookieCloud verifier, and alerter/webhook
type Service struct {
	store          *store
	lease          *AccountLeaseStore
	logger         *slog.Logger
	alertFn        AlertFunc
	clientFactory  MTProtoClientFactory
	listenerFact   MTProtoClientFactory
	globalProxyURL string
	allowPrivate   bool
	baseHTTPClient *http.Client
	ipSources      []string
	taskSendGap    time.Duration
	listenerPoll   time.Duration
	listenerRetry  time.Duration
	nowFn          func() time.Time

	tgOpMu       sync.Mutex
	kwReserveMu  sync.Mutex
	wecomOpMu    sync.Mutex
	keywordQueue chan keywordDispatchJob

	regexMu    sync.RWMutex
	regexCache map[string]*regexp.Regexp

	listenerMu          sync.Mutex
	listenerClient      MTProtoClient
	listenerFingerprint string
	listenerCancel      context.CancelFunc
	listenerDone        chan struct{}
	configChangedCh     chan struct{}

	schedMu     sync.Mutex
	schedCancel context.CancelFunc
	schedWG     sync.WaitGroup
}

// WithDB injects SQLite reader/writer handles and the AES-256-GCM secret key material.
func WithDB(reader, writer *sql.DB, secretKey []byte) Option {
	return func(s *Service) {
		s.store = newStore(reader, writer, secretKey, s.nowFn)
		s.lease = NewAccountLeaseStore(writer, DefaultLeaseName, s.nowFn)
	}
}

// WithLogger injects a structured slog.Logger.
func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// WithAlertFunc connects MediaHub's notification engine for safety stops and IP changes.
func WithAlertFunc(fn AlertFunc) Option {
	return func(s *Service) {
		s.alertFn = fn
	}
}

// WithProxyURL sets the fallback proxy URL for MTProto connections (never used by WeCom direct IP detector or CookieCloud).
func WithProxyURL(proxyURL string) Option {
	return func(s *Service) {
		s.globalProxyURL = strings.TrimSpace(proxyURL)
	}
}

// WithMTProtoFactory overrides the default gogram client factory (for unit/integration tests).
func WithMTProtoFactory(fn MTProtoClientFactory) Option {
	return func(s *Service) {
		s.clientFactory = fn
		s.listenerFact = fn
	}
}

// WithHTTPClient injects a custom base http.Client (primarily for tests).
func WithHTTPClient(client *http.Client) Option {
	return func(s *Service) {
		s.baseHTTPClient = client
	}
}

// WithAllowPrivateNetworkForTest allows loopback/private endpoints ONLY for unit/integration tests.
func WithAllowPrivateNetworkForTest(allow bool) Option {
	return func(s *Service) {
		s.allowPrivate = allow
	}
}

// WithIPSourcesForTest overrides the 4 public IPv4 sources for tests.
func WithIPSourcesForTest(sources []string) Option {
	return func(s *Service) {
		s.ipSources = append([]string(nil), sources...)
	}
}

// WithNowFunc overrides the clock (for deterministic unit tests).
func WithNowFunc(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.nowFn = fn
		}
	}
}

// WithTaskSendGap overrides the 2s inter-task send delay (for fast tests).
func WithTaskSendGap(d time.Duration) Option {
	return func(s *Service) {
		s.taskSendGap = d
	}
}

// WithListenerIntervalsForTest overrides supervisor poll & reconnect delays for fast unit tests.
func WithListenerIntervalsForTest(poll, retry time.Duration) Option {
	return func(s *Service) {
		if poll > 0 {
			s.listenerPoll = poll
		}
		if retry > 0 {
			s.listenerRetry = retry
		}
	}
}

// NewService constructs a clean-room automation.Service with safe defaults (nothing connects on startup).
func NewService(opts ...Option) *Service {
	s := &Service{
		nowFn:           func() time.Time { return time.Now().UTC() },
		clientFactory:   NewGogramClient,
		listenerFact:    NewGogramListenerClient,
		taskSendGap:     TaskSendGap,
		listenerPoll:    2 * time.Second,
		listenerRetry:   30 * time.Second,
		keywordQueue:    make(chan keywordDispatchJob, KeywordQueueLimit),
		regexCache:      make(map[string]*regexp.Regexp),
		configChangedCh: make(chan struct{}, 1),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	if s.store != nil {
		s.store.nowFn = s.nowFn
	}
	if s.lease != nil {
		s.lease.nowFn = s.nowFn
	}
	return s
}

// EnsureSchema ensures all Phase 2 automation tables exist and singleton rows are disabled by default.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.EnsureSchema(ctx)
}

func (s *Service) notifyConfigChanged() {
	if s == nil || s.configChangedCh == nil {
		return
	}
	select {
	case s.configChangedCh <- struct{}{}:
	default:
	}
}

func (s *Service) effectiveProxyURL(cfg *TelegramAutomationConfig) string {
	if cfg != nil && strings.TrimSpace(cfg.ProxyURL) != "" {
		return strings.TrimSpace(cfg.ProxyURL)
	}
	return strings.TrimSpace(s.globalProxyURL)
}

func (s *Service) tgConfigFingerprint(cfg *TelegramAutomationConfig) string {
	if cfg == nil {
		return ""
	}
	raw := strings.Join([]string{
		strings.TrimSpace(cfg.APIID),
		strings.TrimSpace(cfg.APIHash),
		strings.TrimSpace(cfg.SessionString),
		s.effectiveProxyURL(cfg),
	}, "\x00")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func (s *Service) redactTGError(err error, cfg *TelegramAutomationConfig) error {
	if err == nil {
		return nil
	}
	if cfg == nil {
		return redactError(err, s.globalProxyURL)
	}
	return redactError(err, cfg.APIID, cfg.APIHash, cfg.SessionString, cfg.ProxyURL, s.globalProxyURL)
}

func (s *Service) handleTasksSafetyStop(ctx context.Context, err error, cfg *TelegramAutomationConfig) bool {
	if err == nil {
		return false
	}
	cleanErr := s.redactTGError(err, cfg)
	errText := truncateRunes(cleanErr.Error(), 240)
	if errors.Is(err, ErrFloodWait) {
		stopMsg := fmt.Sprintf("触发 Telegram FloodWait 风控，已自动熔断停用定时任务：%s", errText)
		_ = s.store.SetTasksSafetyStop(ctx, "flood_wait", stopMsg)
		s.notifyConfigChanged()
		s.emitAlert(ctx, "telegram_task_safety_stop", "[MediaHub TG 定时任务安全停机]\n"+stopMsg)
		return true
	}
	if errors.Is(err, ErrSessionInvalid) {
		stopMsg := fmt.Sprintf("Telegram 会话失效，已自动停用定时任务，请重新配置会话：%s", errText)
		_ = s.store.SetTasksSafetyStop(ctx, "session_invalid", stopMsg)
		s.notifyConfigChanged()
		s.emitAlert(ctx, "telegram_task_safety_stop", "[MediaHub TG 定时任务安全停机]\n"+stopMsg)
		return true
	}
	return false
}

func (s *Service) handleKeywordsSafetyStop(ctx context.Context, err error, cfg *TelegramAutomationConfig) bool {
	if err == nil {
		return false
	}
	cleanErr := s.redactTGError(err, cfg)
	errText := truncateRunes(cleanErr.Error(), 240)
	switch {
	case errors.Is(err, ErrPermissionDenied):
		stopMsg := fmt.Sprintf("群组/对话禁言或无发言权限，已自动停用关键词触发：%s", errText)
		_ = s.store.SetKeywordsSafetyStop(ctx, "permission_denied", stopMsg)
		s.notifyConfigChanged()
		s.emitAlert(ctx, "telegram_keyword_safety_stop", "[MediaHub TG 关键词触发安全停机]\n"+stopMsg)
		return true
	case errors.Is(err, ErrFloodWait):
		stopMsg := fmt.Sprintf("触发 Telegram FloodWait 风控，已自动熔断停用关键词触发：%s", errText)
		_ = s.store.SetKeywordsSafetyStop(ctx, "flood_wait", stopMsg)
		s.notifyConfigChanged()
		s.emitAlert(ctx, "telegram_keyword_safety_stop", "[MediaHub TG 关键词触发安全停机]\n"+stopMsg)
		return true
	case errors.Is(err, ErrSessionInvalid):
		stopMsg := fmt.Sprintf("Telegram 会话失效，已自动停用关键词触发：%s", errText)
		_ = s.store.SetKeywordsSafetyStop(ctx, "session_invalid", stopMsg)
		s.notifyConfigChanged()
		s.emitAlert(ctx, "telegram_keyword_safety_stop", "[MediaHub TG 关键词触发安全停机]\n"+stopMsg)
		return true
	}
	return false
}

// GetTelegramConfig returns the redacted API view of the shared Telegram automation configuration.
func (s *Service) GetTelegramConfig(ctx context.Context) (*TelegramConfigView, error) {
	cfg, err := s.store.GetTelegramConfig(ctx)
	if err != nil {
		return nil, err
	}
	v := toTelegramConfigView(*cfg)
	return &v, nil
}

// UpdateTelegramConfig validates and persists Telegram automation settings & encrypted credentials.
func (s *Service) UpdateTelegramConfig(ctx context.Context, req TelegramConfigUpdateRequest) (*TelegramConfigView, error) {
	existing, err := s.store.GetTelegramConfig(ctx)
	if err != nil {
		return nil, err
	}
	if !req.ClearProxyURL && !isPlaceholderProxyURL(req.ProxyURL, existing.ProxyURL) {
		if err := ValidateProxyURL(req.ProxyURL); err != nil {
			return nil, redactError(err, req.ProxyURL)
		}
	}
	if !req.ClearAPIID && !isPlaceholderSecret(req.APIID, existing.APIID) {
		if n, err := strconv.ParseInt(strings.TrimSpace(req.APIID), 10, 32); err != nil || n <= 0 {
			return nil, fmt.Errorf("%w: api_id 须为正整数", ErrInvalidArgument)
		}
	}
	updated, err := s.store.UpdateTelegramConfig(ctx, req)
	if err != nil {
		return nil, redactError(err, req.APIID, req.APIHash, req.SessionString, req.ProxyURL)
	}
	s.notifyConfigChanged()
	v := toTelegramConfigView(*updated)
	return &v, nil
}

func (s *Service) openMTProtoClient(ctx context.Context, forListener bool) (MTProtoClient, *TelegramAutomationConfig, error) {
	cfg, err := s.store.GetTelegramConfig(ctx)
	if err != nil {
		return nil, nil, err
	}
	apiIDInt, err := strconv.ParseInt(strings.TrimSpace(cfg.APIID), 10, 32)
	if err != nil || apiIDInt <= 0 || strings.TrimSpace(cfg.APIHash) == "" || strings.TrimSpace(cfg.SessionString) == "" {
		return nil, cfg, ErrNotConfigured
	}
	proxy := s.effectiveProxyURL(cfg)
	mtCfg := MTProtoConfig{
		APIID:         int32(apiIDInt),
		APIHash:       strings.TrimSpace(cfg.APIHash),
		SessionString: strings.TrimSpace(cfg.SessionString),
		ProxyURL:      proxy,
	}
	factory := s.clientFactory
	if forListener && s.listenerFact != nil {
		factory = s.listenerFact
	}
	if factory == nil {
		return nil, cfg, ErrNotConfigured
	}
	client, err := factory(ctx, mtCfg)
	if err != nil {
		return nil, cfg, s.redactTGError(err, cfg)
	}
	return client, cfg, nil
}

// withMTProtoClient coordinates single-session access under s.tgOpMu and AccountLeaseStore.
// If the active keyword listener already holds a live MTProtoClient with the exact same
// credentials fingerprint (and owns the DB lease), callers reuse that single connection
// directly to prevent concurrent dual-connection AUTH_KEY_DUPLICATED revocations.
func (s *Service) withMTProtoClient(ctx context.Context, purpose string, waitLease time.Duration, fn func(MTProtoClient, *TelegramAutomationConfig) error) error {
	const maxStaleWaitAttempts = 4
	for attempt := 0; attempt < maxStaleWaitAttempts; attempt++ {
		s.tgOpMu.Lock()

		cfg, err := s.store.GetTelegramConfig(ctx)
		if err != nil {
			s.tgOpMu.Unlock()
			return err
		}
		fp := s.tgConfigFingerprint(cfg)

		// Reuse the active listener connection when its credential fingerprint matches.
		s.listenerMu.Lock()
		if s.listenerClient != nil && s.listenerFingerprint == fp {
			shared := s.listenerClient
			s.listenerMu.Unlock()
			callErr := s.redactTGError(fn(shared, cfg), cfg)
			s.tgOpMu.Unlock()
			return callErr
		}
		// If an outdated listener exists with stale credentials, capture its cancel/done handles.
		var staleCancel context.CancelFunc
		var staleDone chan struct{}
		if s.listenerClient != nil && s.listenerFingerprint != fp {
			staleCancel = s.listenerCancel
			staleDone = s.listenerDone
		}
		s.listenerMu.Unlock()

		if staleCancel == nil {
			// No stale listener exists; hold s.tgOpMu for lease + short-lived client call.
			break
		}

		// Release s.tgOpMu BEFORE signaling staleCancel and waiting on staleDone so
		// runKeywordListenerSupervisor can acquire s.tgOpMu to close the old client,
		// release the DB lease, and close staleDone without an AB-BA deadlock.
		s.tgOpMu.Unlock()
		staleCancel()
		if staleDone != nil {
			timer := time.NewTimer(3 * time.Second)
			select {
			case <-staleDone:
				timer.Stop()
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
				return ErrLeaseBusy
			}
		}
		if attempt == maxStaleWaitAttempts-1 {
			return ErrLeaseBusy
		}
	}
	defer s.tgOpMu.Unlock()

	var (
		owner string
		err   error
	)
	if waitLease > 0 {
		owner, err = s.acquireLeaseWithWait(ctx, waitLease)
		if err != nil {
			return err
		}
	} else {
		var ok bool
		owner, ok, err = s.lease.Acquire(ctx, DefaultLeaseTTL)
		if err != nil {
			return err
		}
		if !ok {
			return ErrLeaseBusy
		}
	}
	defer func() {
		relCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.lease.Release(relCtx, owner)
	}()

	client, openCfg, err := s.openMTProtoClient(ctx, false)
	if err != nil {
		switch purpose {
		case "tasks":
			s.handleTasksSafetyStop(ctx, err, openCfg)
		case "keywords":
			s.handleKeywordsSafetyStop(ctx, err, openCfg)
		}
		return err
	}
	defer func() { _ = client.Close() }()

	return s.redactTGError(fn(client, openCfg), openCfg)
}

// DiscoverDialogs discovers usable Telegram targets via the configured MTProto user session.
// If keywordsOnly is true, broadcast channels are filtered out (only group & bot returned).
func (s *Service) DiscoverDialogs(ctx context.Context, keywordsOnly bool) ([]Dialog, error) {
	var dialogs []Dialog
	err := s.withMTProtoClient(ctx, "discover", 0, func(client MTProtoClient, cfg *TelegramAutomationConfig) error {
		var dErr error
		dialogs, dErr = client.DiscoverDialogs(ctx)
		return s.redactTGError(dErr, cfg)
	})
	if err != nil {
		return nil, err
	}
	if !keywordsOnly {
		return dialogs, nil
	}
	filtered := make([]Dialog, 0, len(dialogs))
	for _, d := range dialogs {
		if d.Type == "group" || d.Type == "bot" {
			filtered = append(filtered, d)
		}
	}
	return filtered, nil
}

func (s *Service) emitAlert(ctx context.Context, eventType, msg string) {
	if s.alertFn == nil || strings.TrimSpace(msg) == "" {
		return
	}
	alertCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := s.alertFn(alertCtx, eventType, msg); err != nil && s.logger != nil {
		s.logger.Warn("automation alert delivery failed", "event", eventType, "error", err.Error())
	}
}

// StartScheduler starts lightweight background loops for TG scheduled tasks, keyword queue/listener,
// and WeCom IP cron checks. When toggles are disabled (default 0), ZERO outbound connections are made!
func (s *Service) StartScheduler(parent context.Context) {
	if s == nil || s.store == nil {
		return
	}
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	if s.schedCancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	s.schedCancel = cancel

	// 1. Scheduled TG tasks ticker (every 30s; no-op when tasks_enabled=0).
	s.schedWG.Add(1)
	go func() {
		defer s.schedWG.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				tickCtx, cancelTick := context.WithTimeout(ctx, 2*time.Minute)
				_, err := s.RunScheduledTasksTick(tickCtx)
				cancelTick()
				if err != nil && ctx.Err() == nil && s.logger != nil {
					s.logger.Warn("automation scheduled tasks tick error", "error", err.Error())
				}
			}
		}
	}()

	// 2. Bounded keyword dispatch worker.
	s.schedWG.Add(1)
	go func() {
		defer s.schedWG.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case job := <-s.keywordQueue:
				jobCtx, cancelJob := context.WithTimeout(ctx, 30*time.Second)
				_ = s.executeKeywordDispatch(jobCtx, job)
				cancelJob()
			}
		}
	}()

	// 3. Keyword real-time MTProto listener supervisor (NEVER connects when keywords_enabled=0).
	s.schedWG.Add(1)
	go s.runKeywordListenerSupervisor(ctx)

	// 4. WeCom IP periodic cron loop (checks DB config every 20s, runs only when enabled=1 and cron matches).
	s.schedWG.Add(1)
	go s.runWeComCronLoop(ctx)
}

func (s *Service) waitConfigOrDelay(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		d = time.Second
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.configChangedCh:
		return true
	case <-t.C:
		return true
	}
}

func (s *Service) runKeywordListenerSupervisor(ctx context.Context) {
	defer s.schedWG.Done()
	pollInterval := s.listenerPoll
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	retryDelay := s.listenerRetry
	if retryDelay <= 0 {
		retryDelay = 30 * time.Second
	}

	for {
		if ctx.Err() != nil {
			return
		}
		cfg, err := s.store.GetTelegramConfig(ctx)
		if err != nil || !cfg.KeywordsEnabled || strings.TrimSpace(cfg.KeywordsStopState) != "" ||
			strings.TrimSpace(cfg.APIID) == "" || strings.TrimSpace(cfg.APIHash) == "" || strings.TrimSpace(cfg.SessionString) == "" {
			if !s.waitConfigOrDelay(ctx, pollInterval) {
				return
			}
			continue
		}

		// Serialize lease acquisition, client connection, and listener registration under tgOpMu
		// so concurrent callers after a rotation either run before reconnect or immediately reuse
		// the newly published listener without hitting a transient ErrLeaseBusy window.
		s.tgOpMu.Lock()
		owner, ok, lErr := s.lease.Acquire(ctx, DefaultLeaseTTL)
		if lErr != nil || !ok {
			s.tgOpMu.Unlock()
			if !s.waitConfigOrDelay(ctx, pollInterval) {
				return
			}
			continue
		}

		listenCtx, cancelListen := context.WithCancel(ctx)
		client, openCfg, err := s.openMTProtoClient(listenCtx, true)
		if err != nil {
			cancelListen()
			relCtx, relCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = s.lease.Release(relCtx, owner)
			relCancel()
			s.tgOpMu.Unlock()

			// Apply safety stop immediately on ErrSessionInvalid / ErrFloodWait during Connect!
			if s.handleKeywordsSafetyStop(ctx, err, openCfg) {
				if !s.waitConfigOrDelay(ctx, pollInterval) {
					return
				}
				continue
			}
			if s.logger != nil && ctx.Err() == nil {
				s.logger.Warn("automation keyword listener connect failed", "error", err.Error())
			}
			if !s.waitConfigOrDelay(ctx, retryDelay) {
				return
			}
			continue
		}

		fp := s.tgConfigFingerprint(openCfg)
		doneCh := make(chan struct{})
		s.listenerMu.Lock()
		s.listenerClient = client
		s.listenerFingerprint = fp
		s.listenerCancel = cancelListen
		s.listenerDone = doneCh
		s.listenerMu.Unlock()
		s.tgOpMu.Unlock()

		// Run listening session and guarantee teardown + lease release + close(doneCh) on every exit path.
		listenErr := func() error {
			watchDone := make(chan struct{})
			defer func() {
				cancelListen()
				<-watchDone

				// Serialize teardown with any in-flight shared RPC under tgOpMu before closing client.
				s.tgOpMu.Lock()
				s.listenerMu.Lock()
				if s.listenerClient == client {
					s.listenerClient = nil
					s.listenerFingerprint = ""
					s.listenerCancel = nil
					s.listenerDone = nil
				}
				s.listenerMu.Unlock()
				_ = client.Close()
				s.tgOpMu.Unlock()

				relCtx, relCancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = s.lease.Release(relCtx, owner)
				relCancel()
				close(doneCh)
			}()

			// Watch for config toggle/credential changes and periodically renew the DB lease.
			go func() {
				defer close(watchDone)
				pollTicker := time.NewTicker(pollInterval)
				defer pollTicker.Stop()
				renewTicker := time.NewTicker(DefaultLeaseTTL / 3)
				defer renewTicker.Stop()
				for {
					select {
					case <-listenCtx.Done():
						return
					case <-renewTicker.C:
						rCtx, rCancel := context.WithTimeout(listenCtx, 3*time.Second)
						renewed, _ := s.lease.Renew(rCtx, owner, DefaultLeaseTTL)
						rCancel()
						if !renewed {
							cancelListen()
							return
						}
					case <-s.configChangedCh:
						c, cErr := s.store.GetTelegramConfig(listenCtx)
						if cErr == nil && (!c.KeywordsEnabled || strings.TrimSpace(c.KeywordsStopState) != "" || s.tgConfigFingerprint(c) != fp) {
							cancelListen()
							return
						}
					case <-pollTicker.C:
						c, cErr := s.store.GetTelegramConfig(listenCtx)
						if cErr == nil && (!c.KeywordsEnabled || strings.TrimSpace(c.KeywordsStopState) != "" || s.tgConfigFingerprint(c) != fp) {
							cancelListen()
							return
						}
					}
				}
			}()

			return client.ListenMessages(listenCtx, func(msg IncomingMessage) {
				_, _ = s.HandleIncomingMessage(listenCtx, msg)
			})
		}()

		if listenErr != nil && !errors.Is(listenErr, context.Canceled) && ctx.Err() == nil {
			if s.handleKeywordsSafetyStop(ctx, listenErr, openCfg) {
				continue
			}
			if s.logger != nil {
				s.logger.Warn("automation keyword listener exited, scheduling reconnect", "error", s.redactTGError(listenErr, openCfg).Error())
			}
		}

		// If config changed or keywords disabled, immediately loop to reconnect/idle;
		// otherwise wait backoff delay before reconnecting.
		cAfter, cErr := s.store.GetTelegramConfig(ctx)
		if cErr == nil && (!cAfter.KeywordsEnabled || strings.TrimSpace(cAfter.KeywordsStopState) != "" || s.tgConfigFingerprint(cAfter) != fp) {
			continue
		}
		if !s.waitConfigOrDelay(ctx, retryDelay) {
			return
		}
	}
}

func (s *Service) runWeComCronLoop(ctx context.Context) {
	defer s.schedWG.Done()
	var lastRunMinute string
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cfg, err := s.store.GetWeComIPConfig(ctx)
			if err != nil || !cfg.Enabled {
				continue
			}
			sched, err := cron.ParseStandard(cfg.CronExpr)
			if err != nil {
				continue
			}
			now := s.nowFn().In(shanghaiZone)
			minuteKey := now.Format("2006-01-02 15:04")
			if minuteKey == lastRunMinute {
				continue
			}
			prevMinute := now.Truncate(time.Minute).Add(-time.Second)
			nextFire := sched.Next(prevMinute)
			if !nextFire.After(now.Truncate(time.Minute)) {
				lastRunMinute = minuteKey
				runCtx, cancelRun := context.WithTimeout(ctx, 30*time.Second)
				_, _ = s.RunWeComIPCheck(runCtx, "cron")
				cancelRun()
			}
		}
	}
}

// StopScheduler cleanly stops all background automation goroutines and marks any
// residual buffered keywordQueue jobs canceled so rows never stay stuck in "queued".
func (s *Service) StopScheduler() {
	if s == nil {
		return
	}
	s.schedMu.Lock()
	cancel := s.schedCancel
	s.schedCancel = nil
	s.schedMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.schedWG.Wait()
	s.drainResidualKeywordQueue("调度器停止，已取消待发送任务")
}

func (s *Service) drainResidualKeywordQueue(reason string) {
	if s == nil || s.store == nil {
		return
	}
	drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		select {
		case job := <-s.keywordQueue:
			doneStr := s.nowFn().UTC().Format(time.RFC3339Nano)
			_ = s.store.UpdateKeywordHistoryStatus(drainCtx, job.historyID, "skipped", reason, "", doneStr)
			s.kwReserveMu.Lock()
			_ = s.store.RollbackKeywordReservation(drainCtx, job.rule.ID, job.disarmReserved, job.reservedTriggeredAt, job.prevTriggeredAt, "skipped", reason)
			s.kwReserveMu.Unlock()
		default:
			return
		}
	}
}
