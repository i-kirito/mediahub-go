package resourcehub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/hhkan"
)

// Option configures resourcehub.Service.
type Option func(*Service)

// Service orchestrates the 9 clean-room resource site providers, 115 batch link checking,
// whitelisted external link expansion, Phase 1A rule gating & scoring, selection snapshots,
// and 115 transfer delegation + verification.
type Service struct {
	store                 *store
	legacyPluginSecretKey []byte
	subSvc                *subscription.Service
	hdhiveBridge          HDHiveBridge
	aiyingBridge          AiyingBridge
	transferer            subscription.ResourceTransferFunc
	unifiedTransfer       bool
	shareVerifier         *ShareTransferVerifier
	offlineVerify         *OfflineTransferVerifier
	checker115            *LinkChecker115
	expander              *LinkExpander
	logger                *slog.Logger
	globalProxyURL        string
	allowPrivate          bool
	baseHTTPClient        *http.Client
	powMinDuration        time.Duration
	nowFn                 func() time.Time

	mu           sync.RWMutex
	aiyingSyncMu sync.Mutex
	hdhiveSyncMu sync.Mutex
	providers    map[string]Provider
}

// AttachUnifiedTransferer shares transfer deduplication with the content
// subscriptions while keeping the provider console's existing HTTP contract.
func (s *Service) AttachUnifiedTransferer(fn subscription.ResourceTransferFunc) {
	s.transferer = fn
	s.unifiedTransfer = true
}

// WithDB injects SQLite reader/writer handles and the AES-256-GCM secret key material.
func WithDB(reader, writer *sql.DB, secretKey []byte) Option {
	return func(s *Service) {
		s.store = newStore(reader, writer, secretKey, s.nowFn)
	}
}

// WithLegacyPluginSecretKey injects the legacy plugins-config secret key so EnsureSchema
// can decrypt and re-encrypt historical hhkan enc:v1: tokens into resourcehub's own key.
func WithLegacyPluginSecretKey(key []byte) Option {
	return func(s *Service) {
		if len(key) > 0 {
			s.legacyPluginSecretKey = append([]byte(nil), key...)
		}
	}
}

// WithSubscriptionService connects Phase 1A Subscription Center for effective rule compilation & subscription metadata.
func WithSubscriptionService(sub *subscription.Service) Option {
	return func(s *Service) {
		s.subSvc = sub
	}
}

// WithHDHiveBridge injects the HDHive plugin bridge for unified enablement sync, ping, search, and unlock.
func WithHDHiveBridge(bridge HDHiveBridge) Option {
	return func(s *Service) {
		s.hdhiveBridge = bridge
	}
}

// WithAiyingBridge injects the Aiying plugin bridge for unified enablement sync, ping, and search.
func WithAiyingBridge(bridge AiyingBridge) Option {
	return func(s *Service) {
		s.aiyingBridge = bridge
	}
}

// WithResourceTransferer injects MediaHub's existing 115 transfer/offline pipeline.
func WithResourceTransferer(fn subscription.ResourceTransferFunc) Option {
	return func(s *Service) {
		s.transferer = fn
	}
}

// WithTransferVerifiers injects ShareTransferVerifier and OfflineTransferVerifier.
func WithTransferVerifiers(shareV *ShareTransferVerifier, offlineV *OfflineTransferVerifier) Option {
	return func(s *Service) {
		s.shareVerifier = shareV
		s.offlineVerify = offlineV
	}
}

// WithProxyURL sets the fallback proxy URL when a provider has no per-provider proxy_url.
func WithProxyURL(proxyURL string) Option {
	return func(s *Service) {
		s.globalProxyURL = strings.TrimSpace(proxyURL)
	}
}

// WithLogger injects a structured slog.Logger.
func WithLogger(logger *slog.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// WithHTTPClient injects a custom base http.Client (primarily for tests).
func WithHTTPClient(client *http.Client) Option {
	return func(s *Service) {
		s.baseHTTPClient = client
	}
}

// WithAllowPrivateNetworkForTest enables loopback/private network access ONLY for unit/integration tests using httptest.Server.
func WithAllowPrivateNetworkForTest(allow bool) Option {
	return func(s *Service) {
		s.allowPrivate = allow
	}
}

// WithPoWMinDuration overrides the 0.8s polite PoW floor wait (for fast unit tests).
func WithPoWMinDuration(d time.Duration) Option {
	return func(s *Service) {
		s.powMinDuration = d
	}
}

// With115SnapEndpointForTest overrides the 115 share/snap endpoint for httptest.Server tests.
func With115SnapEndpointForTest(endpoint string) Option {
	return func(s *Service) {
		if s.checker115 != nil {
			s.checker115.endpoint = endpoint
		}
	}
}

// NewService constructs a resourcehub Service with all 10 supported clean-room adapters registered.
func NewService(opts ...Option) *Service {
	s := &Service{
		nowFn:     func() time.Time { return time.Now().UTC() },
		providers: make(map[string]Provider, 10),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.logger == nil {
		s.logger = slog.Default()
	}
	s.checker115 = NewLinkChecker115(s.globalProxyURL, s.allowPrivate, s.baseHTTPClient)
	s.expander = NewLinkExpander(s.globalProxyURL, s.allowPrivate, s.baseHTTPClient)
	// Re-apply options that might configure checker115 (e.g. With115SnapEndpointForTest)
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	if s.store != nil {
		s.store.nowFn = s.nowFn
		if len(s.legacyPluginSecretKey) > 0 {
			s.store.legacyPluginCipher = newSecretCipher(s.legacyPluginSecretKey)
		}
	}

	rt := providerRuntime{
		allowPrivate:   s.allowPrivate,
		baseHTTPClient: s.baseHTTPClient,
		globalProxyURL: s.globalProxyURL,
		powMinDuration: s.powMinDuration,
		onTokenRefreshed: func(providerKey, newToken string) {
			if s.store != nil && strings.TrimSpace(newToken) != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = s.store.RotateAppToken(ctx, providerKey, newToken)
			}
		},
		loadHHKanMagnet: s.GetCachedHHKanMagnet,
		saveHHKanMagnet: s.SaveCachedHHKanMagnetResult,
	}

	builtIns := []Provider{
		newHHKanProvider(rt),
		newMikanProvider(rt),
		newGuanyingProvider(rt),
		newWN4KProvider(rt),
		newFrameHDRProvider(rt),
		newQuanyibaoProvider(rt),
		newJuyingProvider(rt),
		newSidhubProvider(rt),
		newGimyProvider(rt),
		newDian115Provider(rt),
	}
	for _, p := range builtIns {
		s.providers[p.Key()] = p
	}
	return s
}

// RegisterProvider allows plugging in future compliant providers (e.g. official public APIs).
func (s *Service) RegisterProvider(p Provider) {
	if s == nil || p == nil || strings.TrimSpace(p.Key()) == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers[strings.ToLower(strings.TrimSpace(p.Key()))] = p
}

func (s *Service) getProvider(key string) (Provider, error) {
	k := strings.ToLower(strings.TrimSpace(key))
	s.mu.RLock()
	p, ok := s.providers[k]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedProvider, key)
	}
	return p, nil
}

// EnsureSchema ensures Phase 1B tables and the 9 disabled-by-default provider rows exist.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.EnsureSchema(ctx)
}

// ListProviders returns masked API views of all configured providers in priority order.
func (s *Service) ListProviders(ctx context.Context) ([]ProviderConfigView, error) {
	if s == nil || s.store == nil {
		return []ProviderConfigView{}, nil
	}
	cfgs, err := s.store.ListConfigs(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ProviderConfigView, 0, len(cfgs))
	for _, cfg := range cfgs {
		var caps Capabilities
		if p, err := s.getProvider(cfg.ProviderKey); err == nil {
			caps = p.Capabilities()
		}
		out = append(out, toConfigView(cfg, caps))
	}
	return out, nil
}

// ProviderCapabilities returns the declared capabilities for a registered resourcehub provider.
func (s *Service) ProviderCapabilities(key string) (Capabilities, bool) {
	if s == nil {
		return Capabilities{}, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.providers[strings.ToLower(strings.TrimSpace(key))]
	if !ok || p == nil {
		return Capabilities{}, false
	}
	return p.Capabilities(), true
}

// UpdateProvider validates URLs/SSRF/redlines and updates one provider's persisted config.
func (s *Service) UpdateProvider(ctx context.Context, key string, req ProviderConfigUpdateRequest) (*ProviderConfigView, error) {
	p, err := s.getProvider(key)
	if err != nil {
		return nil, err
	}
	if s.store == nil {
		return nil, fmt.Errorf("%w: 存储未初始化", ErrInvalidArgument)
	}
	k := p.Key()

	// hhkan explicitly allows empty base_url (built-in native Go protocol); non-empty URLs still enforce scheme & SSRF validation.
	if req.BaseURL != nil && strings.TrimSpace(*req.BaseURL) != "" {
		u, err := ValidateExternalURL(*req.BaseURL, s.allowPrivate)
		if err != nil {
			return nil, fmt.Errorf("base_url 校验失败: %w", err)
		}
		if err := s.validateProviderSpecificURL(k, u); err != nil {
			return nil, err
		}
	}
	if k == "hhkan" && req.Extra != nil {
		req.Extra = normalizeHHKanExtraMap(req.Extra)
	}
	if req.HasMirrorURLs || req.MirrorURLs != nil {
		for _, m := range req.MirrorURLs {
			trimmed := strings.TrimSpace(m)
			if trimmed == "" {
				continue
			}
			u, err := ValidateExternalURL(trimmed, s.allowPrivate)
			if err != nil {
				return nil, fmt.Errorf("mirror_url (%s) 校验失败: %w", trimmed, err)
			}
			if err := s.validateProviderSpecificURL(k, u); err != nil {
				return nil, err
			}
		}
	}
	if req.ProxyURL != nil && strings.TrimSpace(*req.ProxyURL) != "" {
		if _, err := ValidateProxyURL(*req.ProxyURL); err != nil {
			return nil, fmt.Errorf("proxy_url 校验失败: %w", err)
		}
	}

	updated, err := s.store.UpdateConfig(ctx, k, req)
	if err != nil {
		return nil, err
	}
	view := toConfigView(*updated, p.Capabilities())
	return &view, nil
}

func (s *Service) validateProviderSpecificURL(key string, u *url.URL) error {
	host := strings.TrimPrefix(normalizeHost(u.Hostname()), "www.")
	switch key {
	case "juying":
		if host == legacyJuyingHost || strings.HasSuffix(host, "."+legacyJuyingHost) {
			return fmt.Errorf("%w: 聚影拒绝使用旧域名 %s", ErrInvalidArgument, legacyJuyingHost)
		}
	case "sidhub":
		if isLegacySidhubHost(host) {
			return fmt.Errorf("%w: SidHub 已忽略旧域名 %s，请使用 seedog.cc 或 seeduck.cc", ErrInvalidArgument, host)
		}
	case "wn4k":
		if !s.allowPrivate {
			defU, _ := url.Parse(defaultWN4KBaseURL)
			if !sameOriginURL(defU, u) {
				return fmt.Errorf("%w: 蜗牛4K 仅允许同源地址 %s", ErrInvalidArgument, defaultWN4KBaseURL)
			}
		}
	case "quanyibao":
		if !s.allowPrivate {
			defU, _ := url.Parse(defaultQuanyibaoBaseURL)
			if !sameOriginURL(defU, u) {
				return fmt.Errorf("%w: 权益宝仅允许同源地址 %s", ErrInvalidArgument, defaultQuanyibaoBaseURL)
			}
		}
	}
	return nil
}

// PingProvider executes connectivity & account state validation for one provider.
func (s *Service) PingProvider(ctx context.Context, key string) (*PingResult, error) {
	if strings.EqualFold(strings.TrimSpace(key), "aiying") {
		start := time.Now()
		if s.aiyingBridge == nil {
			return &PingResult{
				Provider:  "aiying",
				OK:        false,
				Status:    "error",
				LatencyMS: time.Since(start).Milliseconds(),
				Message:   "爱影桥接未配置",
			}, nil
		}
		status, msg, ok := s.aiyingBridge.Ping(ctx)
		if strings.TrimSpace(status) == "" {
			if ok {
				status = "ok"
			} else {
				status = "error"
			}
		}
		return &PingResult{
			Provider:  "aiying",
			OK:        ok,
			Status:    status,
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   msg,
		}, nil
	}
	if strings.EqualFold(strings.TrimSpace(key), "hdhive") {
		start := time.Now()
		if s.hdhiveBridge == nil {
			return &PingResult{
				Provider:  "hdhive",
				OK:        false,
				Status:    "error",
				LatencyMS: time.Since(start).Milliseconds(),
				Message:   "影巢桥接未配置",
			}, nil
		}
		status, msg, ok := s.hdhiveBridge.Ping(ctx)
		if strings.TrimSpace(status) == "" {
			if ok {
				status = "ok"
			} else {
				status = "error"
			}
		}
		return &PingResult{
			Provider:  "hdhive",
			OK:        ok,
			Status:    status,
			LatencyMS: time.Since(start).Milliseconds(),
			Message:   msg,
		}, nil
	}
	p, err := s.getProvider(key)
	if err != nil {
		return nil, err
	}
	cfg, err := s.store.GetConfig(ctx, p.Key())
	if err != nil {
		return nil, err
	}
	res, pingErr := p.Ping(ctx, *cfg)
	if res == nil {
		res = &PingResult{
			Provider: p.Key(),
			OK:       pingErr == nil,
			Status:   statusFromErr(pingErr),
		}
		if pingErr != nil {
			res.Message = pingErr.Error()
		}
	}
	if pingErr != nil {
		_ = s.store.RecordStatus(ctx, p.Key(), res.Status, res.Message)
	} else {
		_ = s.store.RecordStatus(ctx, p.Key(), "ok", "")
	}
	return res, nil
}

// CheckinProvider executes daily check-in for one provider.
func (s *Service) CheckinProvider(ctx context.Context, key string) (*CheckinResult, error) {
	p, err := s.getProvider(key)
	if err != nil {
		return nil, err
	}
	cfg, err := s.store.GetConfig(ctx, p.Key())
	if err != nil {
		return nil, err
	}
	res, chkErr := p.Checkin(ctx, *cfg)
	if res == nil {
		res = &CheckinResult{
			Provider: p.Key(),
			OK:       chkErr == nil,
			Status:   statusFromErr(chkErr),
		}
		if chkErr != nil {
			res.Message = chkErr.Error()
		}
	}
	if res.RefreshedToken != "" {
		_ = s.store.RotateAppToken(ctx, p.Key(), res.RefreshedToken)
	}
	if chkErr != nil {
		_ = s.store.RecordCheckin(ctx, p.Key(), res.Status, res.Message)
	} else {
		_ = s.store.RecordCheckin(ctx, p.Key(), res.Status, "")
	}
	return res, nil
}

// UnlockProvider aliases UnlockCandidate for callers referencing provider unlock.
func (s *Service) UnlockProvider(ctx context.Context, key string, req ProviderUnlockRequest) (*ProviderUnlockResult, error) {
	return s.UnlockCandidate(ctx, key, req)
}

// UnlockCandidate unlocks a locked resource on a provider with strict max_credit & no-replay guards.
func (s *Service) UnlockCandidate(ctx context.Context, key string, req UnlockRequest) (*UnlockResult, error) {
	if strings.EqualFold(strings.TrimSpace(key), "hdhive") {
		if s.hdhiveBridge == nil {
			return nil, fmt.Errorf("%w: hdhive", ErrUnsupportedProvider)
		}
		if s.store != nil {
			if src, sErr := s.getLegacySource(ctx, "hdhive"); sErr == nil && src != nil && src.MaxCredit > 0 {
				if req.MaxCredit <= 0 || src.MaxCredit < req.MaxCredit {
					req.MaxCredit = src.MaxCredit
				}
			}
		}
		res, unlockErr := s.hdhiveBridge.Unlock(ctx, req)
		if res != nil {
			if strings.TrimSpace(res.Provider) == "" {
				res.Provider = "hdhive"
			}
			return res, unlockErr
		}
		if unlockErr != nil {
			return &UnlockResult{
				Provider:       "hdhive",
				OK:             false,
				OutcomeUnknown: errors.Is(unlockErr, ErrOutcomeUncertain),
				Status:         statusFromErr(unlockErr),
				Message:        unlockErr.Error(),
			}, unlockErr
		}
		return &UnlockResult{Provider: "hdhive", OK: false, Status: "error", Message: "未知解锁状态"}, nil
	}
	p, err := s.getProvider(key)
	if err != nil {
		return nil, err
	}
	cfg, err := s.store.GetConfig(ctx, p.Key())
	if err != nil {
		return nil, err
	}
	res, unlockErr := p.Unlock(ctx, *cfg, req)
	if res != nil {
		return res, unlockErr
	}
	if unlockErr != nil {
		return &UnlockResult{
			Provider:       p.Key(),
			OK:             false,
			OutcomeUnknown: errors.Is(unlockErr, ErrOutcomeUncertain),
			Status:         statusFromErr(unlockErr),
			Message:        unlockErr.Error(),
		}, unlockErr
	}
	return &UnlockResult{Provider: p.Key(), OK: false, Status: "error", Message: "未知解锁状态"}, nil
}

// Search executes aggregated multi-provider search, optional whitelisted external link expansion,
// optional batch 115 validity checking, Phase 1A rule gating & scoring, and snapshot persistence.
func (s *Service) Search(ctx context.Context, q SearchQuery) (*AggregatedSearchResponse, error) {
	// Resolve optional bound subscription for keyword/TMDB/rule enrichment.
	var (
		boundSub     *subscription.ContentSubscription
		compiledRule *subscription.CompiledRule
	)
	if q.SubscriptionID > 0 && s.subSvc != nil {
		sub, err := s.subSvc.GetContent(ctx, q.SubscriptionID)
		if err != nil {
			return nil, fmt.Errorf("加载绑定订阅 #%d 失败: %w", q.SubscriptionID, err)
		}
		boundSub = sub
		q.StrictMatch = true
		if strings.TrimSpace(q.Keyword) == "" {
			q.Keyword = sub.Title
		}
		if strings.TrimSpace(q.OriginalTitle) == "" && strings.TrimSpace(sub.OriginalTitle) != "" {
			q.OriginalTitle = strings.TrimSpace(sub.OriginalTitle)
		}
		if q.TMDBID <= 0 && sub.TMDBID > 0 {
			q.TMDBID = sub.TMDBID
		}
		if strings.TrimSpace(q.MediaType) == "" {
			q.MediaType = sub.MediaType
		}
		if q.Year <= 0 && sub.Year > 0 {
			q.Year = sub.Year
		}
		if q.Season <= 0 && sub.Season > 0 {
			q.Season = sub.Season
		}
		if cr, cErr := s.subSvc.CompileEffectiveRuleForSubscription(ctx, *sub); cErr == nil {
			compiledRule = cr
		}
	}
	if strings.TrimSpace(q.Keyword) == "" && q.TMDBID <= 0 {
		return nil, fmt.Errorf("%w: 请输入搜索关键词或绑定有效订阅", ErrInvalidArgument)
	}
	if compiledRule == nil {
		compiledRule, _ = DefaultPhase1AGateRule()
	}

	cfgs, err := s.store.ListConfigs(ctx)
	if err != nil {
		return nil, err
	}
	wantProviders := map[string]bool{}
	for _, k := range q.Providers {
		if t := strings.ToLower(strings.TrimSpace(k)); t != "" {
			wantProviders[t] = true
		}
	}

	var targets []ProviderConfig
	for _, cfg := range cfgs {
		if len(wantProviders) > 0 {
			if wantProviders[cfg.ProviderKey] {
				targets = append(targets, cfg)
			}
		} else if cfg.Enabled {
			targets = append(targets, cfg)
		}
	}

	hdhiveSrc, _ := s.getLegacySource(ctx, "hdhive")
	wantHDHive := (len(wantProviders) > 0 && wantProviders["hdhive"]) || (len(wantProviders) == 0 && hdhiveSrc != nil && hdhiveSrc.Enabled)
	includeHDHive := wantHDHive && s.hdhiveBridge != nil

	aiyingSrc, _ := s.getLegacySource(ctx, "aiying")
	wantAiying := (len(wantProviders) > 0 && wantProviders["aiying"]) || (len(wantProviders) == 0 && aiyingSrc != nil && aiyingSrc.Enabled)
	includeAiying := wantAiying && s.aiyingBridge != nil

	totalJobs := len(targets)
	if includeHDHive {
		totalJobs++
	}
	if includeAiying {
		totalJobs++
	}

	resp := &AggregatedSearchResponse{
		Keyword:          strings.TrimSpace(q.Keyword),
		SubscriptionID:   q.SubscriptionID,
		ProviderStatuses: make([]ProviderSearchStatus, 0, totalJobs+2),
		Candidates:       []Candidate{},
		Subgroups:        []Subgroup{},
	}
	if wantHDHive && s.hdhiveBridge == nil {
		resp.ProviderStatuses = append(resp.ProviderStatuses, ProviderSearchStatus{
			Provider: "hdhive",
			Status:   "skipped",
			Message:  "影巢桥接未配置",
		})
	}
	if wantAiying && s.aiyingBridge == nil {
		resp.ProviderStatuses = append(resp.ProviderStatuses, ProviderSearchStatus{
			Provider: "aiying",
			Status:   "skipped",
			Message:  "爱影桥接未配置",
		})
	}
	if totalJobs == 0 {
		return resp, nil
	}

	type providerOut struct {
		status    ProviderSearchStatus
		cands     []Candidate
		subgroups []Subgroup
	}
	outs := make([]providerOut, totalJobs)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)

	for i, cfg := range targets {
		wg.Add(1)
		go func(idx int, pc ProviderConfig) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outs[idx] = providerOut{status: ProviderSearchStatus{Provider: pc.ProviderKey, Status: "error", Message: "搜索超时或已取消"}}
				return
			}

			start := time.Now()
			p, pErr := s.getProvider(pc.ProviderKey)
			if pErr != nil {
				outs[idx] = providerOut{status: ProviderSearchStatus{Provider: pc.ProviderKey, Status: "skipped", LatencyMS: time.Since(start).Milliseconds(), Message: pErr.Error()}}
				return
			}
			res, sErr := p.Search(ctx, pc, q)
			lat := time.Since(start).Milliseconds()
			if sErr != nil {
				st := statusFromErr(sErr)
				_ = s.store.RecordStatus(ctx, pc.ProviderKey, st, sErr.Error())
				outs[idx] = providerOut{status: ProviderSearchStatus{Provider: pc.ProviderKey, Status: st, LatencyMS: lat, Message: sErr.Error()}}
				return
			}
			_ = s.store.RecordStatus(ctx, pc.ProviderKey, "ok", "")
			var cands []Candidate
			var sgs []Subgroup
			msg := ""
			if res != nil {
				cands = res.Candidates
				sgs = res.Subgroups
				msg = res.Message
			}
			outs[idx] = providerOut{
				status: ProviderSearchStatus{
					Provider:  pc.ProviderKey,
					Status:    "ok",
					Count:     len(cands),
					LatencyMS: lat,
					Message:   msg,
				},
				cands:     cands,
				subgroups: sgs,
			}
		}(i, cfg)
	}
	nextIdx := len(targets)
	if includeHDHive {
		hdIdx := nextIdx
		nextIdx++
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outs[idx] = providerOut{status: ProviderSearchStatus{Provider: "hdhive", Status: "error", Message: "搜索超时或已取消"}}
				return
			}

			start := time.Now()
			hdCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
			defer cancel()
			cands, msg, sErr := s.hdhiveBridge.Search(hdCtx, q)
			lat := time.Since(start).Milliseconds()
			if sErr != nil {
				st := statusFromErr(sErr)
				outs[idx] = providerOut{status: ProviderSearchStatus{Provider: "hdhive", Status: st, LatencyMS: lat, Message: sErr.Error()}}
				return
			}
			for j := range cands {
				if strings.TrimSpace(cands[j].Provider) == "" {
					cands[j].Provider = "hdhive"
				}
			}
			outs[idx] = providerOut{
				status: ProviderSearchStatus{
					Provider:  "hdhive",
					Status:    "ok",
					Count:     len(cands),
					LatencyMS: lat,
					Message:   msg,
				},
				cands: cands,
			}
		}(hdIdx)
	}
	if includeAiying {
		ayIdx := nextIdx
		nextIdx++
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outs[idx] = providerOut{status: ProviderSearchStatus{Provider: "aiying", Status: "error", Message: "搜索超时或已取消"}}
				return
			}

			start := time.Now()
			ayCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			cands, msg, sErr := s.aiyingBridge.Search(ayCtx, q)
			lat := time.Since(start).Milliseconds()
			if sErr != nil {
				st := statusFromErr(sErr)
				outs[idx] = providerOut{status: ProviderSearchStatus{Provider: "aiying", Status: st, LatencyMS: lat, Message: sErr.Error()}}
				return
			}
			for j := range cands {
				if strings.TrimSpace(cands[j].Provider) == "" {
					cands[j].Provider = "aiying"
				}
			}
			outs[idx] = providerOut{
				status: ProviderSearchStatus{
					Provider:  "aiying",
					Status:    "ok",
					Count:     len(cands),
					LatencyMS: lat,
					Message:   msg,
				},
				cands: cands,
			}
		}(ayIdx)
	}
	wg.Wait()

	var allCands []Candidate
	var allSubgroups []Subgroup
	var externalSeeds []string
	for _, o := range outs {
		resp.ProviderStatuses = append(resp.ProviderStatuses, o.status)
		allCands = append(allCands, o.cands...)
		allSubgroups = append(allSubgroups, o.subgroups...)
		if q.ExpandExternalLinks {
			for _, c := range o.cands {
				if c.LinkType == "external" && IsWhitelistedExpandHost(c.URL) {
					externalSeeds = append(externalSeeds, c.URL)
				}
			}
		}
	}

	// Optional whitelisted external link expansion (telegra.ph / graph.org / tgraph.xyz ONLY)
	if q.ExpandExternalLinks && len(externalSeeds) > 0 && s.expander != nil {
		expanded := s.expander.ExpandURLs(ctx, externalSeeds)
		for idx, link := range expanded {
			lt, tr := classifyLinkType(link.URL)
			cand := Candidate{
				ID:           fmt.Sprintf("exp-%d", idx+1),
				Provider:     "whitelist_expand",
				Title:        firstNonEmpty(q.Keyword, link.URL),
				LinkType:     lt,
				URL:          link.URL,
				ExpandedFrom: link.ExpandedFrom,
				Transferable: tr,
			}
			switch lt {
			case "115":
				cand.ShareURL = link.URL
				cand.Passcode = link.Passcode
			case "magnet":
				cand.Magnet = link.URL
			case "ed2k":
				cand.ED2K = link.URL
			}
			allCands = append(allCands, cand)
		}
	}

	// Optional batch 115 share verification
	if q.Verify115 && s.checker115 != nil {
		var toCheck []string
		urlToIdxs := map[string][]int{}
		for i, c := range allCands {
			if share := firstNonEmpty(c.ShareURL, c.URL); c.LinkType == "115" && share != "" {
				target := ShareURLFor115Check(share, c.Passcode)
				if _, seen := urlToIdxs[target]; !seen {
					toCheck = append(toCheck, target)
				}
				urlToIdxs[target] = append(urlToIdxs[target], i)
			}
		}
		if len(toCheck) > 0 {
			checkRes := s.checker115.CheckBatch(ctx, toCheck)
			for _, cr := range checkRes {
				for _, idx := range urlToIdxs[cr.URL] {
					allCands[idx].Check115Status = cr.Status
					allCands[idx].Check115Message = cr.Message
				}
			}
		}
	}

	ranked, decisions := EvaluateAndRankCandidates(allCands, compiledRule)
	matchedCount := 0
	for _, c := range ranked {
		if c.RuleMatched {
			matchedCount++
		}
	}
	resp.Candidates = ranked
	resp.Subgroups = dedupeSubgroups(allSubgroups)
	resp.Total = len(ranked)
	resp.MatchedCount = matchedCount
	resp.Decisions = decisions

	// Persist selection snapshot when explicitly requested or bound to a subscription.
	if (q.SaveSnapshot || boundSub != nil) && s.store != nil {
		trigger := firstNonEmpty(q.TriggerMode, "manual")
		status := "ok"
		msg := fmt.Sprintf("关键词「%s」共检索 %d 条，规则命中 %d 条", resp.Keyword, resp.Total, resp.MatchedCount)
		if resp.MatchedCount == 0 {
			status = "empty"
		}
		if snap, sErr := s.store.SaveSnapshot(ctx, SelectionSnapshot{
			SubscriptionID: q.SubscriptionID,
			TriggerMode:    trigger,
			Status:         status,
			Message:        msg,
			Decisions:      decisions,
		}); sErr == nil && snap != nil {
			resp.SnapshotID = snap.ID
		}
	}

	return resp, nil
}

// Check115Links runs batch 115 share validity verification.
func (s *Service) Check115Links(ctx context.Context, urls []string) []Check115Result {
	if s == nil || s.checker115 == nil {
		return []Check115Result{}
	}
	if len(urls) > 100 {
		urls = urls[:100]
	}
	return s.checker115.CheckBatch(ctx, urls)
}

// TransferCandidate submits a transferable (115 / magnet / ed2k) candidate through MediaHub's existing transfer flow.
func (s *Service) TransferCandidate(ctx context.Context, req ProviderTransferRequest) (*ProviderTransferResult, error) {
	c := req.Candidate
	if c.Locked {
		return nil, fmt.Errorf("%w: 该资源处于锁定状态，请先解锁后再转存", ErrInvalidArgument)
	}
	targetLink := firstNonEmpty(c.ShareURL, c.Magnet, c.ED2K, c.URL)
	lt, transferable := classifyLinkType(targetLink)
	lazyMagnetID := ""
	if strings.EqualFold(strings.TrimSpace(c.Provider), "hhkan") && targetLink == "" {
		if mid, ok := c.UnlockMeta["magnet_id"].(string); ok {
			lazyMagnetID = strings.TrimSpace(mid)
		}
	}
	if lazyMagnetID != "" {
		lt = "magnet"
		transferable = true
	}
	if !transferable || (lt != "115" && lt != "magnet" && lt != "ed2k") {
		return nil, fmt.Errorf("%w: 仅支持 115 分享链接、磁力 (magnet) 或电驴 (ed2k) 转存", ErrInvalidArgument)
	}
	if s.transferer == nil {
		return nil, fmt.Errorf("115 转存服务未配置")
	}
	if lazyMagnetID != "" && !s.unifiedTransfer && !req.DryRun {
		resolved, err := s.ResolveHHKanMagnet(ctx, lazyMagnetID)
		if err != nil {
			return nil, err
		}
		if resolved == nil || strings.TrimSpace(resolved.Magnet) == "" {
			return nil, fmt.Errorf("该资源未包含可用的磁力或离线链接")
		}
		targetLink = strings.TrimSpace(resolved.Magnet)
		clt, ok := classifyLinkType(targetLink)
		if !ok || (clt != "magnet" && clt != "ed2k") {
			return nil, fmt.Errorf("%w: 好好看返回的离线链接无效", ErrInvalidArgument)
		}
		lt = clt
	}

	sub := subscription.ContentSubscription{
		ID:              req.SubscriptionID,
		Title:           firstNonEmpty(req.Title, c.Title),
		MediaType:       firstNonEmpty(req.MediaType, "movie"),
		TMDBID:          req.TMDBID,
		Year:            req.Year,
		Season:          req.Season,
		SaveDirOverride: strings.TrimSpace(req.SaveDir),
	}
	if req.SubscriptionID > 0 && s.subSvc != nil {
		if existing, err := s.subSvc.GetContent(ctx, req.SubscriptionID); err == nil && existing != nil {
			sub = *existing
			if strings.TrimSpace(req.SaveDir) != "" {
				sub.SaveDirOverride = strings.TrimSpace(req.SaveDir)
			}
		}
	}

	// Route cleanly into existing NewSubscriptionResourceTransferer / NewRefinerNativeTransferer:
	// - 115 share links use the native 115 share transfer pipeline ("tg_monitor" branch)
	// - magnet / ed2k links use the native 115 offline pipeline ("hhkan" branch)
	subCand := subscription.SearchCandidate{
		Slug:       firstNonEmpty(c.ID, targetLink),
		Title:      firstNonEmpty(c.Title, sub.Title),
		ShareURL:   c.ShareURL,
		Passcode:   c.Passcode,
		Magnet:     c.Magnet,
		MagnetID:   lazyMagnetID,
		UnlockMeta: c.UnlockMeta,
		SizeGB:     c.SizeGB,
	}
	if subCand.MagnetID == "" {
		if mid, ok := c.UnlockMeta["magnet_id"].(string); ok {
			subCand.MagnetID = strings.TrimSpace(mid)
		}
	}
	if lt == "115" {
		subCand.Provider = "tg_monitor"
		subCand.PanType = "115"
		subCand.ShareURL = targetLink
		subCand.Magnet = ""
		if subCand.Passcode == "" {
			_, subCand.Passcode = parse115CodeFromURL(targetLink)
		}
	} else {
		subCand.Provider = "hhkan"
		subCand.Magnet = targetLink
		subCand.ShareURL = ""
	}
	if s.unifiedTransfer {
		subCand.Provider = firstNonEmpty(c.Provider, subCand.Provider)
	}

	targetPath := subscription.EffectiveSaveDirForMediaType(sub.MediaType, sub.SaveDirOverride)
	outcome, err := s.transferer(ctx, subscription.TransferRequest{
		Subscription:    sub,
		Candidate:       subCand,
		TargetPath:      targetPath,
		DryRun:          req.DryRun,
		ProviderConsole: s.unifiedTransfer,
	})
	if err != nil {
		return &ProviderTransferResult{
			Triggered:  true,
			Success:    false,
			DryRun:     req.DryRun,
			Provider:   c.Provider,
			Candidate:  c.Title,
			TargetPath: targetPath,
			Error:      err.Error(),
		}, err
	}
	res := &ProviderTransferResult{
		Triggered:  true,
		Success:    true,
		DryRun:     req.DryRun || outcome.DryRun,
		Provider:   firstNonEmpty(c.Provider, outcome.Provider),
		Candidate:  firstNonEmpty(c.Title, outcome.Candidate),
		TargetPath: firstNonEmpty(outcome.TargetPath, targetPath),
		TargetCID:  outcome.TargetCID,
		Message:    outcome.Message,
		Details:    outcome.Details,
	}
	if !res.DryRun && res.Success && strings.TrimSpace(res.TargetCID) != "" {
		if lt == "115" && s.shareVerifier != nil {
			var expectedNames []string
			for _, n := range []string{c.Filename, c.Title} {
				if t := strings.TrimSpace(n); t != "" {
					expectedNames = append(expectedNames, t)
				}
			}
			var selectedIDs []string
			if outcome.Details != nil {
				for _, k := range []string{"selected_file_ids", "file_ids"} {
					if ids, ok := outcome.Details[k].([]string); ok && len(ids) > 0 {
						selectedIDs = append(selectedIDs, ids...)
						break
					}
				}
			}
			vRes := s.shareVerifier.Verify(ctx, ShareVerifyRequest{
				TargetCID:       res.TargetCID,
				SelectedFileIDs: selectedIDs,
				ExpectedNames:   expectedNames,
				Season:          sub.Season,
				ShowTitle:       sub.Title,
			})
			res.Verified = &vRes
		} else if (lt == "magnet" || lt == "ed2k") && s.offlineVerify != nil {
			sourceURL := targetLink
			if sourceURL == "" && outcome.Details != nil {
				if resolvedURL, ok := outcome.Details["offline_url"].(string); ok && strings.TrimSpace(resolvedURL) != "" {
					sourceURL = strings.TrimSpace(resolvedURL)
				}
			}
			vRes := s.offlineVerify.Verify(ctx, OfflineVerifyRequest{
				TargetCID:    res.TargetCID,
				SourceURL:    sourceURL,
				DisplayTitle: firstNonEmpty(c.Filename, c.Title, sub.Title),
				Season:       sub.Season,
			})
			res.Verified = &vRes
		}
	}
	return res, nil
}

// GetCachedHHKanMagnet looks up a persisted hhkan magnet result from SQLite (0 network requests).
func (s *Service) GetCachedHHKanMagnet(ctx context.Context, magnetID string) (hhkan.MagnetResult, bool) {
	if s == nil || s.store == nil {
		return hhkan.MagnetResult{}, false
	}
	return s.store.GetHHKanMagnetCache(ctx, magnetID)
}

// SaveCachedHHKanMagnet persists a resolved hhkan magnet entry into SQLite for cross-restart reuse.
func (s *Service) SaveCachedHHKanMagnet(ctx context.Context, magnetID, name, size, magnet string) {
	if s == nil || s.store == nil {
		return
	}
	_ = s.store.SaveHHKanMagnetCache(ctx, magnetID, name, size, magnet)
}

// SaveCachedHHKanMagnetResult adapts SaveCachedHHKanMagnet to hhkan.NativeClient's callback signature.
func (s *Service) SaveCachedHHKanMagnetResult(ctx context.Context, magnetID string, res hhkan.MagnetResult) {
	s.SaveCachedHHKanMagnet(ctx, magnetID, res.Name, res.Size, res.Magnet)
}

// ResolveHHKanMagnet lazily resolves one hhkan magnetId via memory cache, SQLite cache,
// daily quota circuit breaker, and upstream hhkan client.
func (s *Service) ResolveHHKanMagnet(ctx context.Context, magnetID string) (*hhkan.MagnetResult, error) {
	if s == nil || s.store == nil {
		return nil, fmt.Errorf("%w: 存储未初始化", ErrInvalidArgument)
	}
	p, err := s.getProvider("hhkan")
	if err != nil {
		return nil, err
	}
	hp, ok := p.(*hhkanProvider)
	if !ok {
		return nil, fmt.Errorf("%w: hhkan", ErrUnsupportedProvider)
	}
	cfg, err := s.store.GetConfig(ctx, "hhkan")
	if err != nil {
		return nil, err
	}
	return hp.ResolveMagnet(ctx, *cfg, magnetID)
}

// GetHHKanRuntimeConfig exposes hhkan's decrypted, clamped runtime config from resource_provider_configs
// as the single source of truth for plugins.Service (global search, gap autofill, multi-source search).
func (s *Service) GetHHKanRuntimeConfig(ctx context.Context) (HHKanRuntimeConfig, error) {
	if s == nil || s.store == nil {
		return HHKanRuntimeConfig{OfflineDryRun: true}, ErrInvalidArgument
	}
	cfg, err := s.store.GetConfig(ctx, "hhkan")
	if err != nil {
		return HHKanRuntimeConfig{OfflineDryRun: true}, err
	}
	extra := parseHHKanExtra(cfg.Extra)
	return HHKanRuntimeConfig{
		Enabled:          cfg.Enabled,
		BaseURL:          strings.TrimSpace(cfg.BaseURL),
		Token:            cfg.AppToken,
		DefaultLimit:     extra.DefaultLimit,
		ProbeMax:         extra.ProbeMax,
		TimeoutSeconds:   extra.TimeoutSeconds,
		OfflineTargetCID: extra.OfflineTargetCID,
		OfflineDryRun:    extra.OfflineDryRun,
		AllowWholeSeason: extra.AllowWholeSeason,
	}, nil
}

// ListSnapshots lists persisted selection snapshots.
func (s *Service) ListSnapshots(ctx context.Context, subscriptionID int64, limit int) ([]SelectionSnapshot, error) {
	if s == nil || s.store == nil {
		return []SelectionSnapshot{}, nil
	}
	return s.store.ListSnapshots(ctx, subscriptionID, limit)
}

// GetSnapshot returns a single persisted selection snapshot.
func (s *Service) GetSnapshot(ctx context.Context, id int64) (*SelectionSnapshot, error) {
	if s == nil || s.store == nil {
		return nil, ErrNotFound
	}
	return s.store.GetSnapshot(ctx, id)
}

func statusFromErr(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, ErrBlocked):
		return "blocked"
	case errors.Is(err, ErrAuthRequired):
		return "auth_required"
	case errors.Is(err, ErrRegionBlocked):
		return "region_blocked"
	case errors.Is(err, ErrCreditLimitExceeded):
		return "credit_exceeded"
	case errors.Is(err, ErrOutcomeUncertain):
		return "uncertain"
	default:
		return "error"
	}
}

func errorsIsAuthOrBlocked(err error) bool {
	return errors.Is(err, ErrBlocked) || errors.Is(err, ErrAuthRequired) || errors.Is(err, ErrRegionBlocked)
}

func dedupeSubgroups(in []Subgroup) []Subgroup {
	if len(in) == 0 {
		return nil
	}
	byName := map[string]*Subgroup{}
	for _, sg := range in {
		k := strings.ToLower(strings.TrimSpace(sg.Name))
		if k == "" {
			continue
		}
		if cur, ok := byName[k]; ok {
			cur.Count += sg.Count
			if cur.ID == "" {
				cur.ID = sg.ID
			}
		} else {
			cp := sg
			byName[k] = &cp
		}
	}
	out := make([]Subgroup, 0, len(byName))
	for _, sg := range byName {
		out = append(out, *sg)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}
