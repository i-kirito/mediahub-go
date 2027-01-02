package ptsub

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/moviepilot"
	"mediahub-go/internal/platform/logx"
)

// EpisodeLibraryChecker optionally checks whether a specific TV episode already exists in the media library.
type EpisodeLibraryChecker interface {
	IsEpisodeInLibrary(ctx context.Context, tmdbID int64, season, episode int) (exists bool, itemTitle string, err error)
}

// UploadJobLookup batch-resolves the latest 115 upload job summaries by lowercase info_hash (single query, zero N+1).
type UploadJobLookup interface {
	BatchLatestUploadJobs(ctx context.Context, infoHashes []string) (map[string]UploadJobSummary, error)
}

// Service owns native PT site management, RSS/search subscription matching,
// MoviePilot PT migration/snapshot sync, and qBittorrent dispatch.
type Service struct {
	store                 *Store
	subSvc                *subscription.Service
	libraryChecker        subscription.LibraryChecker
	episodeLibraryChecker EpisodeLibraryChecker
	mediaRecognizer       MediaRecognizer
	libraryInspector      LibraryBaselineInspector
	customRSSNotifier     CustomRSSNotifier
	uploadJobLookup       UploadJobLookup
	clients               DownloadClientProvider
	moviepilot            moviepilot.Client
	mpHTTPClient          *http.Client
	httpClient            *http.Client
	qbPusher              *QBPusher
	proxyURL              string
	logger                *logx.Logger
	nowFn                 func() time.Time

	rssRunning        atomic.Bool
	dispatchMu        sync.Mutex
	schedMu           sync.Mutex
	schedCancel       context.CancelFunc
	schedDone         chan struct{}
	schedWG           sync.WaitGroup
	customTaskMu      sync.Mutex
	customTaskRunning map[int64]bool
	customTaskLastMin map[int64]string

	// Bounded in-memory cache mapping (siteID:guid) -> raw download/magnet URLs
	// so API search responses never leak passkeys while manual push still works.
	dlCacheMu sync.Mutex
	dlCache   map[string]cachedCandidateURLs
}

type cachedCandidateURLs struct {
	downloadURL    string
	downloadMethod string
	magnetURL      string
	expiresAt      time.Time
}

// Option configures a ptsub Service.
type Option func(*Service)

func WithDB(reader, writer *sql.DB, secretKey []byte) Option {
	return func(s *Service) {
		s.store = NewStore(reader, writer, secretKey, s.nowFn)
	}
}

func WithSubscriptionService(subSvc *subscription.Service) Option {
	return func(s *Service) { s.subSvc = subSvc }
}

func WithLibraryChecker(checker subscription.LibraryChecker) Option {
	return func(s *Service) { s.libraryChecker = checker }
}

func WithEpisodeLibraryChecker(checker EpisodeLibraryChecker) Option {
	return func(s *Service) { s.episodeLibraryChecker = checker }
}

func WithMediaRecognizer(recognizer MediaRecognizer) Option {
	return func(s *Service) { s.mediaRecognizer = recognizer }
}

func WithLibraryBaselineInspector(inspector LibraryBaselineInspector) Option {
	return func(s *Service) { s.libraryInspector = inspector }
}

func WithCustomRSSNotifier(notifier CustomRSSNotifier) Option {
	return func(s *Service) { s.customRSSNotifier = notifier }
}

func WithUploadJobLookup(lookup UploadJobLookup) Option {
	return func(s *Service) { s.uploadJobLookup = lookup }
}

func WithDownloadClientProvider(provider DownloadClientProvider) Option {
	return func(s *Service) { s.clients = provider }
}

func WithMoviePilotClient(client moviepilot.Client) Option {
	return func(s *Service) { s.moviepilot = client }
}

func WithMoviePilotHTTPClient(client *http.Client) Option {
	return func(s *Service) { s.mpHTTPClient = client }
}

func WithHTTPClient(client *http.Client) Option {
	return func(s *Service) { s.httpClient = client }
}

func WithQBHTTPClient(client *http.Client) Option {
	return func(s *Service) { s.qbPusher = NewQBPusher(client) }
}

func WithProxyURL(proxyURL string) Option {
	return func(s *Service) { s.proxyURL = strings.TrimSpace(proxyURL) }
}

func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) { s.logger = logger }
}

func WithNowFunc(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.nowFn = fn
			if s.store != nil {
				s.store.nowFn = fn
			}
		}
	}
}

// NewService constructs a PT Subscription Engine Service.
func NewService(opts ...Option) *Service {
	svc := &Service{
		nowFn:   func() time.Time { return time.Now().UTC() },
		dlCache: make(map[string]cachedCandidateURLs),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	if svc.qbPusher == nil {
		svc.qbPusher = NewQBPusher(nil)
	}
	return svc
}

// EnsureSchema initializes PT engine tables idempotently.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	if err := s.store.EnsureSchema(ctx); err != nil {
		return err
	}
	return s.store.EnsureCustomRSSSchema(ctx)
}

// ---------------- Engine Config ----------------

func (s *Service) GetConfigView(ctx context.Context) (*EngineConfigView, error) {
	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	var clients []DownloadClientInfo
	if s.clients != nil {
		if list, cErr := s.clients.ListDownloadClients(ctx, false); cErr == nil {
			clients = list
		}
	}
	if clients == nil {
		clients = []DownloadClientInfo{}
	}
	return &EngineConfigView{
		EngineConfig:    *cfg,
		DownloadClients: clients,
	}, nil
}

func (s *Service) UpdateConfig(ctx context.Context, cfg EngineConfig) (*EngineConfigView, error) {
	if _, err := s.store.UpdateConfig(ctx, cfg); err != nil {
		return nil, err
	}
	return s.GetConfigView(ctx)
}

// PatchConfig applies a partial configuration update, preserving any omitted fields.
func (s *Service) PatchConfig(ctx context.Context, req EngineConfigUpdateRequest) (*EngineConfigView, error) {
	current, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	merged := *current
	if req.RSSEnabled != nil {
		merged.RSSEnabled = *req.RSSEnabled
	}
	if req.RSSIntervalMinutes != nil {
		merged.RSSIntervalMinutes = *req.RSSIntervalMinutes
	}
	if req.DryRunDefault != nil {
		merged.DryRunDefault = *req.DryRunDefault
	}
	if req.DefaultClientID.Set {
		merged.DefaultClientID = req.DefaultClientID.Value
	}
	if req.DefaultSavePath != nil {
		merged.DefaultSavePath = strings.TrimSpace(*req.DefaultSavePath)
	}
	if req.DefaultCategory != nil {
		merged.DefaultCategory = strings.TrimSpace(*req.DefaultCategory)
	}
	if req.PreferFreeOnly != nil {
		merged.PreferFreeOnly = *req.PreferFreeOnly
	}
	if req.MaxPushPerTick != nil {
		merged.MaxPushPerTick = *req.MaxPushPerTick
	}
	if req.SkipInLibrary != nil {
		merged.SkipInLibrary = *req.SkipInLibrary
	}
	if req.CloudFirstEnabled != nil {
		merged.CloudFirstEnabled = *req.CloudFirstEnabled
	}
	return s.UpdateConfig(ctx, merged)
}

// ---------------- PT Site CRUD & Test ----------------

func snapshotToStatsView(sn PTSiteSnapshot) PTSiteStatsView {
	return PTSiteStatsView{
		HasData:          sn.HasData,
		UploadBytes:      sn.UploadBytes,
		DownloadBytes:    sn.DownloadBytes,
		Ratio:            sn.Ratio,
		RatioInfinite:    sn.RatioInfinite,
		Bonus:            sn.Bonus,
		Seeding:          sn.Seeding,
		SeedingSizeBytes: sn.SeedingSizeBytes,
		Leeching:         sn.Leeching,
		MessageUnread:    sn.MessageUnread,
		Username:         sn.Username,
		UserLevel:        sn.UserLevel,
		JoinAt:           sn.JoinAt,
		UpdatedAtRemote:  sn.UpdatedAtRemote,
		SyncedAt:         sn.SyncedAt,
		Error:            sn.Error,
	}
}

func (s *Service) enrichSiteViews(ctx context.Context, sites []PTSite) ([]PTSiteView, PTSiteListSummary) {
	snapByMPID := make(map[int64]PTSiteSnapshot)
	snapByDomain := make(map[string]PTSiteSnapshot)
	if snaps, err := s.store.ListSiteSnapshots(ctx); err == nil {
		for _, sn := range snaps {
			if sn.MPSiteID > 0 {
				snapByMPID[sn.MPSiteID] = sn
			}
			if d := NormalizeDomain(sn.Domain); d != "" {
				if existing, ok := snapByDomain[d]; !ok || (!existing.HasData && sn.HasData) || sn.SyncedAt > existing.SyncedAt {
					snapByDomain[d] = sn
				}
			}
		}
	}

	iconByDomain := make(map[string]PTSiteIconMeta)
	iconByMPID := make(map[int64]PTSiteIconMeta)
	if metas, err := s.store.ListSiteIconMeta(ctx); err == nil {
		for _, m := range metas {
			if !isAllowedSiteIconMIME(m.MIME) {
				continue
			}
			if d := NormalizeDomain(m.Domain); d != "" {
				iconByDomain[d] = m
			}
			if m.MPSiteID > 0 {
				if existing, ok := iconByMPID[m.MPSiteID]; !ok || m.UpdatedAt > existing.UpdatedAt {
					iconByMPID[m.MPSiteID] = m
				}
			}
		}
	}

	views := make([]PTSiteView, 0, len(sites))
	summary := PTSiteListSummary{
		TotalSites: len(sites),
	}

	for _, site := range sites {
		v := site.ToView()
		normDomain := NormalizeDomain(site.Domain)

		// Match snapshot by mp_site_id > 0 first, fallback to normalized domain.
		var matchedSnap PTSiteSnapshot
		hasSnap := false
		if site.MPSiteID != nil && *site.MPSiteID > 0 {
			if sn, ok := snapByMPID[*site.MPSiteID]; ok {
				matchedSnap = sn
				hasSnap = true
			}
		}
		if !hasSnap && normDomain != "" {
			if sn, ok := snapByDomain[normDomain]; ok {
				matchedSnap = sn
				hasSnap = true
			}
		}
		if hasSnap {
			v.Stats = snapshotToStatsView(matchedSnap)
		}

		// Match cached raster icon by normalized domain first, fallback to mp_site_id > 0.
		var matchedIcon PTSiteIconMeta
		hasIcon := false
		if normDomain != "" {
			if meta, ok := iconByDomain[normDomain]; ok {
				matchedIcon = meta
				hasIcon = true
			}
		}
		if !hasIcon && site.MPSiteID != nil && *site.MPSiteID > 0 {
			if meta, ok := iconByMPID[*site.MPSiteID]; ok {
				matchedIcon = meta
				hasIcon = true
			}
		}
		if hasIcon {
			v.HasIcon = true
			v.IconURL = fmt.Sprintf("/api/subscription-center/pt/sites/%d/icon?v=%s", site.ID, siteIconVersionSuffix(matchedIcon.SHA256))
		}

		if site.Enabled {
			summary.EnabledSites++
		} else {
			summary.DisabledSites++
		}
		if site.ProxyEnabled {
			summary.ProxySites++
		}
		summary.TotalUploadBytes += v.Stats.UploadBytes
		summary.TotalDownloadBytes += v.Stats.DownloadBytes
		summary.TotalSeeding += v.Stats.Seeding
		summary.TotalSeedingSizeBytes += v.Stats.SeedingSizeBytes
		if v.Stats.SyncedAt > summary.LastSyncedAt {
			summary.LastSyncedAt = v.Stats.SyncedAt
		}

		views = append(views, v)
	}
	return views, summary
}

func (s *Service) ListSiteViewsWithSummary(ctx context.Context) ([]PTSiteView, PTSiteListSummary, error) {
	sites, err := s.store.ListSites(ctx)
	if err != nil {
		return nil, PTSiteListSummary{}, err
	}
	views, summary := s.enrichSiteViews(ctx, sites)
	return views, summary, nil
}

func (s *Service) ListSiteViews(ctx context.Context) ([]PTSiteView, error) {
	views, _, err := s.ListSiteViewsWithSummary(ctx)
	return views, err
}

func (s *Service) CreateSite(ctx context.Context, req PTSiteUpsertRequest) (*PTSiteView, error) {
	site, err := buildSiteFromRequest(req, nil)
	if err != nil {
		return nil, err
	}
	created, err := s.store.CreateSite(ctx, site)
	if err != nil {
		return nil, err
	}
	views, _ := s.enrichSiteViews(ctx, []PTSite{*created})
	view := views[0]
	return &view, nil
}

func (s *Service) UpdateSite(ctx context.Context, id int64, req PTSiteUpsertRequest) (*PTSiteView, error) {
	existing, err := s.store.GetSite(ctx, id)
	if err != nil {
		return nil, err
	}
	site, err := buildSiteFromRequest(req, existing)
	if err != nil {
		return nil, err
	}
	updated, err := s.store.UpdateSite(ctx, id, site)
	if err != nil {
		return nil, err
	}
	views, _ := s.enrichSiteViews(ctx, []PTSite{*updated})
	view := views[0]
	return &view, nil
}

func (s *Service) DeleteSite(ctx context.Context, id int64) error {
	return s.store.DeleteSite(ctx, id)
}

func buildSiteFromRequest(req PTSiteUpsertRequest, existing *PTSite) (PTSite, error) {
	reqSiteURL := strings.TrimRight(strings.TrimSpace(req.SiteURL), "/")
	siteURL := reqSiteURL
	if siteURL == "" && existing != nil {
		siteURL = existing.SiteURL
	}
	reqDomain := strings.TrimSpace(req.Domain)
	var domain string
	if existing != nil {
		// Strictly preserve existing.Domain unless the caller explicitly passed req.Domain
		// or actually changed req.SiteURL relative to existing.SiteURL.
		switch {
		case reqDomain != "":
			domain = NormalizeDomain(reqDomain)
		case reqSiteURL != "" && !strings.EqualFold(reqSiteURL, strings.TrimRight(strings.TrimSpace(existing.SiteURL), "/")):
			domain = NormalizeDomain(reqSiteURL)
		default:
			domain = existing.Domain
		}
	} else {
		domain = NormalizeDomain(firstNonEmpty(reqDomain, siteURL))
	}
	name := strings.TrimSpace(req.Name)
	if name == "" && existing != nil {
		name = existing.Name
	}
	if name == "" {
		name = domain
	}
	if name == "" || domain == "" {
		return PTSite{}, fmt.Errorf("%w: 站点名称与域名（或站点 URL）不能为空", ErrInvalidArgument)
	}
	if siteURL == "" {
		siteURL = "https://" + domain
	}
	adapterRaw := strings.TrimSpace(req.AdapterType)
	if adapterRaw == "" && existing != nil {
		adapterRaw = existing.AdapterType
	}
	adapterType := NormalizeAdapterType(adapterRaw, domain)

	var rssURL, cookie, apiKey string
	var rawRSS, rawCookie, rawAPIKey string
	var rssDecErr, cookieDecErr, apiKeyDecErr bool
	if existing != nil {
		rssURL = existing.RSSURL
		cookie = existing.Cookie
		apiKey = existing.APIKey
		rawRSS = existing.rawRSSURLEnc
		rawCookie = existing.rawCookieEnc
		rawAPIKey = existing.rawAPIKeyEnc
		rssDecErr = existing.rssURLDecryptErr
		cookieDecErr = existing.cookieDecryptErr
		apiKeyDecErr = existing.apiKeyDecryptErr
	}
	if req.ClearRSSURL {
		rssURL = ""
		rawRSS = ""
		rssDecErr = false
	} else if !isPlaceholderSecret(req.RSSURL, rssURL) {
		rssURL = strings.TrimSpace(req.RSSURL)
		rawRSS = ""
		rssDecErr = false
	}
	if req.ClearCookie {
		cookie = ""
		rawCookie = ""
		cookieDecErr = false
	} else if !isPlaceholderSecret(req.Cookie, cookie) {
		cookie = strings.TrimSpace(req.Cookie)
		rawCookie = ""
		cookieDecErr = false
	}
	if req.ClearAPIKey {
		apiKey = ""
		rawAPIKey = ""
		apiKeyDecErr = false
	} else if !isPlaceholderSecret(req.APIKey, apiKey) {
		apiKey = strings.TrimSpace(req.APIKey)
		rawAPIKey = ""
		apiKeyDecErr = false
	}

	ua := strings.TrimSpace(req.UserAgent)
	if ua == "" && existing != nil {
		ua = existing.UserAgent
	}

	proxyEnabled := false
	rssEnabled := true
	searchEnabled := true
	priority := 100
	enabled := true
	var mpSiteID *int64
	if existing != nil {
		proxyEnabled = existing.ProxyEnabled
		rssEnabled = existing.RSSEnabled
		searchEnabled = existing.SearchEnabled
		priority = existing.Priority
		enabled = existing.Enabled
		mpSiteID = existing.MPSiteID
	}
	if req.ProxyEnabled != nil {
		proxyEnabled = *req.ProxyEnabled
	}
	if req.RSSEnabled != nil {
		rssEnabled = *req.RSSEnabled
	}
	if req.SearchEnabled != nil {
		searchEnabled = *req.SearchEnabled
	}
	if req.Priority != nil {
		priority = *req.Priority
	}
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	if req.MPSiteID != nil {
		mpSiteID = req.MPSiteID
	}

	return PTSite{
		Name:             name,
		Domain:           domain,
		SiteURL:          siteURL,
		AdapterType:      adapterType,
		RSSURL:           rssURL,
		Cookie:           cookie,
		APIKey:           apiKey,
		UserAgent:        ua,
		ProxyEnabled:     proxyEnabled,
		RSSEnabled:       rssEnabled,
		SearchEnabled:    searchEnabled,
		Priority:         priority,
		Enabled:          enabled,
		MPSiteID:         mpSiteID,
		rawRSSURLEnc:     rawRSS,
		rawCookieEnc:     rawCookie,
		rawAPIKeyEnc:     rawAPIKey,
		rssURLDecryptErr: rssDecErr,
		cookieDecryptErr: cookieDecErr,
		apiKeyDecryptErr: apiKeyDecErr,
	}, nil
}

// TestSite verifies RSS parsing (when rss_url is set) or search connectivity, returning up to 5 sanitized samples.
func (s *Service) TestSite(ctx context.Context, siteID int64) (*SiteTestResult, error) {
	site, err := s.store.GetSite(ctx, siteID)
	if err != nil {
		return nil, err
	}
	start := s.nowFn()
	res := &SiteTestResult{
		SiteID:      site.ID,
		SiteName:    site.Name,
		AdapterType: site.AdapterType,
		Samples:     []SiteTestSample{},
	}

	var items []TorrentCandidate
	if strings.TrimSpace(site.RSSURL) != "" {
		res.Mode = "rss"
		items, err = s.FetchSiteRSS(ctx, *site)
		if err != nil {
			clean := redactSecretsText(err.Error(), site.RSSURL, site.Cookie, site.APIKey)
			_ = s.store.UpdateSiteRSSStatus(ctx, site.ID, "error", clean, 0)
			res.OK = false
			res.LatencyMS = s.nowFn().Sub(start).Milliseconds()
			res.Message = clean
			return res, nil
		}
		_ = s.store.UpdateSiteRSSStatus(ctx, site.ID, "ok", "", len(items))
	} else {
		res.Mode = "search"
		items, err = s.SearchSite(ctx, *site, "", "")
		if err != nil {
			clean := redactSecretsText(err.Error(), site.RSSURL, site.Cookie, site.APIKey)
			res.OK = false
			res.LatencyMS = s.nowFn().Sub(start).Milliseconds()
			res.Message = clean
			return res, nil
		}
	}

	res.OK = true
	res.ItemCount = len(items)
	res.LatencyMS = s.nowFn().Sub(start).Milliseconds()
	if res.Mode == "rss" {
		res.Message = fmt.Sprintf("RSS 连接与解析成功，共获取 %d 条种子", len(items))
	} else {
		res.Message = fmt.Sprintf("站点搜索连通性测试成功，共获取 %d 条结果", len(items))
	}
	limit := 5
	if len(items) < limit {
		limit = len(items)
	}
	for i := 0; i < limit; i++ {
		it := items[i]
		res.Samples = append(res.Samples, SiteTestSample{
			Title:     it.Title,
			Subtitle:  it.Subtitle,
			SizeBytes: it.SizeBytes,
			SizeGB:    it.SizeGB,
			Discount:  it.Discount,
			IsFree:    it.IsFree,
			Season:    it.Season,
			Episode:   it.Episode,
			PubDate:   it.PubDate,
		})
	}
	return res, nil
}

// ---------------- RSS Poll, Match & Dispatch ----------------

// RunRSS polls enabled RSS sites under an in-process single-flight lock,
// matches candidates against active content_subscriptions, and pushes to qBittorrent (or simulates in dry_run).
func (s *Service) RunRSS(ctx context.Context, req RSSRunRequest) (*RSSRunResult, error) {
	if !s.rssRunning.CompareAndSwap(false, true) {
		return nil, ErrRSSRunInProgress
	}
	defer s.rssRunning.Store(false)

	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	dryRun := false
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	trigger := strings.TrimSpace(req.TriggerMode)
	if trigger == "" {
		trigger = "manual"
	}

	startedAt := s.nowFn().UTC().Format(time.RFC3339Nano)
	result := &RSSRunResult{
		TriggerMode:   trigger,
		DryRun:        dryRun,
		SiteSummaries: []RSSSiteSummary{},
		Matches:       []RSSMatchDetail{},
		StartedAt:     startedAt,
	}

	sites, err := s.selectSitesForRSS(ctx, req.SiteID)
	if err != nil {
		return nil, err
	}
	var activeSubs []subscription.ContentSubscription
	if s.subSvc != nil {
		activeSubs, err = s.subSvc.ListActiveContents(ctx)
		if err != nil {
			return nil, err
		}
	}
	result.ActiveSubs = len(activeSubs)

	compiledCache := make(map[int64]*subscription.CompiledRule, len(activeSubs))
	maxPush := cfg.MaxPushPerTick
	if maxPush <= 0 {
		maxPush = DefaultMaxPushTick
	}
	actionsThisTick := 0

	for _, site := range sites {
		result.SitesPolled++
		summary := RSSSiteSummary{
			SiteID:   site.ID,
			SiteName: site.Name,
		}
		items, fErr := s.FetchSiteRSS(ctx, site)
		if fErr != nil {
			clean := redactSecretsText(fErr.Error(), site.RSSURL, site.Cookie, site.APIKey)
			summary.Error = clean
			_ = s.store.UpdateSiteRSSStatus(ctx, site.ID, "error", clean, 0)
			result.SiteSummaries = append(result.SiteSummaries, summary)
			continue
		}
		summary.Fetched = len(items)
		result.FetchedTotal += len(items)
		_ = s.store.UpdateSiteRSSStatus(ctx, site.ID, "ok", "", len(items))

		for _, cand := range items {
			itemKey := ComputeRSSItemKey(cand)
			seen, sErr := s.store.IsRSSSeen(ctx, site.ID, itemKey)
			if sErr == nil && seen {
				summary.SeenSkipped++
				continue
			}

			match, _ := MatchCandidateToSubscriptions(ctx, s.subSvc, activeSubs, compiledCache, cand)
			if match == nil {
				// Only mark non-matching RSS entries as seen during real (non-dry-run) ticks
				// so dry-run previews never suppress a subsequent real run.
				if !dryRun {
					_ = s.store.MarkRSSSeen(ctx, site.ID, itemKey, cand.Title)
				}
				continue
			}

			// Optional prefer_free_only gate.
			if cfg.PreferFreeOnly && !cand.IsFree && !cand.Is2xFree {
				continue
			}

			summary.Matched++
			result.MatchedTotal++
			sub := match.Subscription
			subID := sub.ID
			siteID := site.ID

			// In-library check: movies use LibraryChecker; ongoing TV episodes NEVER rely on
			// season-level IsInLibrary (which only checks Series+Season existence and would skip S01E02+).
			if cfg.SkipInLibrary {
				if inLib, msg := s.isCandidateInLibrary(ctx, sub, cand); inLib {
					_, _ = s.store.RecordDispatch(ctx, DispatchHistoryItem{
						SubscriptionID: &subID,
						SiteID:         &siteID,
						SiteName:       site.Name,
						TorrentTitle:   cand.Title,
						TorrentGUID:    cand.GUID,
						InfoHash:       cand.InfoHash,
						SizeBytes:      cand.SizeBytes,
						Season:         cand.Season,
						Episode:        cand.Episode,
						RuleScore:      match.Eval.Score,
						TargetSavePath: cfg.DefaultSavePath,
						DryRun:         dryRun,
						Status:         StatusSkippedInLibrary,
						Message:        msg,
					})
					if !dryRun {
						_ = s.store.MarkRSSSeen(ctx, site.ID, itemKey, cand.Title)
					}
					result.SkippedLibrary++
					result.Matches = append(result.Matches, RSSMatchDetail{
						SiteID:            site.ID,
						SiteName:          site.Name,
						SubscriptionID:    sub.ID,
						SubscriptionTitle: sub.Title,
						TorrentTitle:      cand.Title,
						SizeBytes:         cand.SizeBytes,
						Season:            cand.Season,
						Episode:           cand.Episode,
						RuleScore:         match.Eval.Score,
						Status:            StatusSkippedInLibrary,
						Message:           msg,
						DryRun:            dryRun,
					})
					continue
				}
			}

			effSeason := cand.Season
			if effSeason <= 0 {
				effSeason = sub.Season
			}

			// 1. Check existing 115 cloud transfer reservation or FBZ fulfilled/in-flight guard (both dry-run and real).
			if s.subSvc != nil {
				if blocked, cloudReason := s.subSvc.CheckCloudFulfilledOrInFlight(ctx, sub, effSeason, cand.Episode, cand.EpisodeEnd); blocked {
					_, _ = s.store.RecordDispatch(ctx, DispatchHistoryItem{
						SubscriptionID: &subID,
						SiteID:         &siteID,
						SiteName:       site.Name,
						TorrentTitle:   cand.Title,
						TorrentGUID:    cand.GUID,
						InfoHash:       cand.InfoHash,
						SizeBytes:      cand.SizeBytes,
						Season:         cand.Season,
						Episode:        cand.Episode,
						RuleScore:      match.Eval.Score,
						TargetSavePath: cfg.DefaultSavePath,
						DryRun:         dryRun,
						Status:         StatusSkippedCloud,
						Message:        cloudReason,
					})
					if !dryRun {
						_ = s.store.MarkRSSSeen(ctx, site.ID, itemKey, cand.Title)
					}
					result.SkippedCloud++
					result.Matches = append(result.Matches, RSSMatchDetail{
						SiteID:            site.ID,
						SiteName:          site.Name,
						SubscriptionID:    sub.ID,
						SubscriptionTitle: sub.Title,
						TorrentTitle:      cand.Title,
						SizeBytes:         cand.SizeBytes,
						Season:            cand.Season,
						Episode:           cand.Episode,
						RuleScore:         match.Eval.Score,
						Status:            StatusSkippedCloud,
						Message:           cloudReason,
						DryRun:            dryRun,
					})
					continue
				}
			}

			// 2. Cloud-first priority transfer before falling back to PT qBittorrent dispatch (real runs only).
			if !dryRun && cfg.CloudFirstEnabled && s.subSvc != nil && s.subSvc.HasCloudTransferPipeline() {
				if handled, _, cloudReason := s.subSvc.TryCloudPriorityForPT(ctx, sub, effSeason, cand.Episode, cand.EpisodeEnd); handled {
					_, _ = s.store.RecordDispatch(ctx, DispatchHistoryItem{
						SubscriptionID: &subID,
						SiteID:         &siteID,
						SiteName:       site.Name,
						TorrentTitle:   cand.Title,
						TorrentGUID:    cand.GUID,
						InfoHash:       cand.InfoHash,
						SizeBytes:      cand.SizeBytes,
						Season:         cand.Season,
						Episode:        cand.Episode,
						RuleScore:      match.Eval.Score,
						TargetSavePath: cfg.DefaultSavePath,
						DryRun:         false,
						Status:         StatusSkippedCloud,
						Message:        cloudReason,
					})
					_ = s.store.MarkRSSSeen(ctx, site.ID, itemKey, cand.Title)
					result.SkippedCloud++
					result.Matches = append(result.Matches, RSSMatchDetail{
						SiteID:            site.ID,
						SiteName:          site.Name,
						SubscriptionID:    sub.ID,
						SubscriptionTitle: sub.Title,
						TorrentTitle:      cand.Title,
						SizeBytes:         cand.SizeBytes,
						Season:            cand.Season,
						Episode:           cand.Episode,
						RuleScore:         match.Eval.Score,
						Status:            StatusSkippedCloud,
						Message:           cloudReason,
						DryRun:            false,
					})
					continue
				}
			}

			if actionsThisTick >= maxPush {
				continue
			}

			pushRes, pErr := s.dispatchCandidate(ctx, cfg, &site, PushRequest{
				SiteID:         site.ID,
				SubscriptionID: &subID,
				TorrentID:      cand.TorrentID,
				Title:          cand.Title,
				DownloadURL:    cand.DownloadURL,
				DownloadMethod: cand.DownloadMethod,
				MagnetURL:      cand.MagnetURL,
				GUID:           cand.GUID,
				InfoHash:       cand.InfoHash,
				SizeBytes:      cand.SizeBytes,
				Season:         cand.Season,
				Episode:        cand.Episode,
				RuleScore:      match.Eval.Score,
				SavePath:       cfg.DefaultSavePath,
				Category:       cfg.DefaultCategory,
				DryRun:         &dryRun,
			})
			if pErr != nil {
				cleanMsg := redactSecretsText(pErr.Error(), site.RSSURL, site.Cookie, site.APIKey, cand.DownloadURL, cand.MagnetURL)
				result.FailedCount++
				result.Matches = append(result.Matches, RSSMatchDetail{
					SiteID:            site.ID,
					SiteName:          site.Name,
					SubscriptionID:    sub.ID,
					SubscriptionTitle: sub.Title,
					TorrentTitle:      cand.Title,
					SizeBytes:         cand.SizeBytes,
					Season:            cand.Season,
					Episode:           cand.Episode,
					RuleScore:         match.Eval.Score,
					Status:            StatusFailed,
					Message:           cleanMsg,
					DryRun:            dryRun,
				})
				continue
			}

			switch pushRes.Status {
			case StatusWouldPush:
				actionsThisTick++
				summary.WouldPush++
				result.WouldPushCount++
			case StatusPushed:
				actionsThisTick++
				summary.Pushed++
				result.PushedCount++
				_ = s.store.MarkRSSSeen(ctx, site.ID, itemKey, cand.Title)
				if s.subSvc != nil {
					_ = s.subSvc.RecordMatchOutcome(ctx, sub.ID, 1, "")
				}
			case StatusSkippedDuplicate:
				result.SkippedDup++
				if !dryRun {
					_ = s.store.MarkRSSSeen(ctx, site.ID, itemKey, cand.Title)
				}
			case StatusFailed:
				result.FailedCount++
			}
			result.Matches = append(result.Matches, RSSMatchDetail{
				SiteID:            site.ID,
				SiteName:          site.Name,
				SubscriptionID:    sub.ID,
				SubscriptionTitle: sub.Title,
				TorrentTitle:      cand.Title,
				SizeBytes:         cand.SizeBytes,
				Season:            cand.Season,
				Episode:           cand.Episode,
				RuleScore:         match.Eval.Score,
				Status:            pushRes.Status,
				Message:           pushRes.Message,
				DryRun:            dryRun,
			})
		}

		result.SiteSummaries = append(result.SiteSummaries, summary)
	}

	result.FinishedAt = s.nowFn().UTC().Format(time.RFC3339Nano)
	return result, nil
}

func (s *Service) selectSitesForRSS(ctx context.Context, siteID int64) ([]PTSite, error) {
	if siteID > 0 {
		site, err := s.store.GetSite(ctx, siteID)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(site.RSSURL) == "" {
			return nil, fmt.Errorf("%w: 站点 %s 未配置 RSS 地址", ErrInvalidArgument, site.Name)
		}
		return []PTSite{*site}, nil
	}
	all, err := s.store.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]PTSite, 0, len(all))
	for _, site := range all {
		if site.Enabled && site.RSSEnabled && strings.TrimSpace(site.RSSURL) != "" {
			out = append(out, site)
		}
	}
	return out, nil
}

// ---------------- Cross-Site PT Search ----------------

func (s *Service) Search(ctx context.Context, req SearchRequest) (*SearchResult, error) {
	keyword := strings.TrimSpace(req.Keyword)
	mediaType := strings.TrimSpace(req.MediaType)

	var sub *subscription.ContentSubscription
	var compiledRule *subscription.CompiledRule
	if req.SubscriptionID > 0 && s.subSvc != nil {
		loaded, err := s.subSvc.GetContent(ctx, req.SubscriptionID)
		if err != nil {
			return nil, err
		}
		sub = loaded
		if keyword == "" {
			keyword = strings.TrimSpace(sub.Title)
		}
		if mediaType == "" {
			mediaType = sub.MediaType
		}
		if r, rErr := s.subSvc.CompileEffectiveRuleForSubscription(ctx, *sub); rErr == nil {
			compiledRule = r
		}
	}
	if keyword == "" {
		return nil, fmt.Errorf("%w: 请输入搜索关键词或选择一个已有订阅", ErrInvalidArgument)
	}
	if compiledRule == nil && s.subSvc != nil {
		if tpls, err := s.subSvc.ListRuleTemplates(ctx); err == nil && len(tpls) > 0 {
			tplID := tpls[0].ID
			for _, t := range tpls {
				if t.IsDefault {
					tplID = t.ID
					break
				}
			}
			if r, rErr := s.subSvc.CompileRuleRequest(ctx, subscription.RuleCompileRequest{TemplateID: &tplID}); rErr == nil {
				compiledRule = r
			}
		}
	}

	// Distinguish omitted site_ids (nil -> all enabled searchable sites) from an explicit
	// empty selection site_ids: [] (non-nil empty slice -> search zero sites).
	if req.SiteIDs != nil && len(req.SiteIDs) == 0 {
		return &SearchResult{
			Keyword:        keyword,
			SubscriptionID: req.SubscriptionID,
			Total:          0,
			MatchedCount:   0,
			SiteStatuses:   []SiteSearchStatus{},
			Candidates:     []TorrentCandidate{},
		}, nil
	}

	allSites, err := s.store.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	siteFilter := make(map[int64]struct{}, len(req.SiteIDs))
	for _, id := range req.SiteIDs {
		if id > 0 {
			siteFilter[id] = struct{}{}
		}
	}
	targetSites := make([]PTSite, 0, len(allSites))
	for _, site := range allSites {
		if !site.Enabled || !site.SearchEnabled {
			continue
		}
		if req.SiteIDs != nil {
			if _, ok := siteFilter[site.ID]; !ok {
				continue
			}
		}
		targetSites = append(targetSites, site)
	}

	type siteResp struct {
		status     SiteSearchStatus
		candidates []TorrentCandidate
	}
	results := make([]siteResp, len(targetSites))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, site := range targetSites {
		wg.Add(1)
		go func(idx int, st PTSite) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			siteCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			cands, sErr := s.SearchSite(siteCtx, st, keyword, mediaType)
			status := SiteSearchStatus{
				SiteID:      st.ID,
				SiteName:    st.Name,
				AdapterType: st.AdapterType,
			}
			if sErr != nil {
				status.Error = redactSecretsText(sErr.Error(), st.RSSURL, st.Cookie, st.APIKey)
			} else {
				status.Count = len(cands)
			}
			results[idx] = siteResp{status: status, candidates: cands}
		}(i, site)
	}
	wg.Wait()

	out := &SearchResult{
		Keyword:        keyword,
		SubscriptionID: req.SubscriptionID,
		SiteStatuses:   make([]SiteSearchStatus, 0, len(results)),
		Candidates:     make([]TorrentCandidate, 0),
	}

	for _, r := range results {
		out.SiteStatuses = append(out.SiteStatuses, r.status)
		for _, cand := range r.candidates {
			if req.FreeOnly && !cand.IsFree && !cand.Is2xFree {
				continue
			}
			// Cache raw download/magnet URLs server-side before redacting for API response.
			if cand.DownloadURL != "" || cand.MagnetURL != "" {
				s.cacheCandidateURLs(cand.SiteID, cand.GUID, cand.DownloadURL, cand.DownloadMethod, cand.MagnetURL)
			}
			if sub != nil {
				sid := sub.ID
				cand.MatchedSubscriptionID = &sid
				cand.MatchedSubscriptionTitle = sub.Title
			}
			if compiledRule != nil {
				eval := compiledRule.Evaluate(subscription.RuleTestSample{
					Title:     strings.TrimSpace(cand.Title + " " + cand.Subtitle),
					Filename:  cand.Title,
					SizeBytes: cand.SizeBytes,
					SizeGB:    cand.SizeGB,
				})
				cand.RuleMatched = eval.Matched
				cand.RuleScore = eval.Score
				cand.MatchedTags = eval.MatchedTags
				cand.RejectReason = eval.RejectReason
			} else {
				cand.RuleMatched = true
			}
			if cand.RuleMatched && sub != nil && s.subSvc != nil {
				dec := s.subSvc.ReviewPTCandidate(ctx, *sub, subscription.RecognitionCandidate{
					Channel:    "pt",
					Provider:   cand.SiteName,
					Title:      cand.Title,
					Subtitle:   cand.Subtitle,
					InfoHash:   cand.InfoHash,
					GUID:       cand.GUID,
					Season:     cand.Season,
					Episode:    cand.Episode,
					EpisodeEnd: cand.EpisodeEnd,
				})
				if !dec.Allowed {
					cand.RuleMatched = false
					cand.RejectReason = dec.ReasonDetail
				}
			}
			if cand.RuleMatched {
				out.MatchedCount++
			}
			out.Candidates = append(out.Candidates, cand.SanitizedForAPI())
		}
	}

	sort.SliceStable(out.Candidates, func(i, j int) bool {
		a, b := out.Candidates[i], out.Candidates[j]
		if a.RuleMatched != b.RuleMatched {
			return a.RuleMatched
		}
		if a.RuleScore != b.RuleScore {
			return a.RuleScore > b.RuleScore
		}
		if a.IsFree != b.IsFree {
			return a.IsFree
		}
		return a.Seeders > b.Seeders
	})
	out.Total = len(out.Candidates)
	return out, nil
}

// ---------------- Manual & Automatic Push to qBittorrent ----------------

func (s *Service) PushCandidate(ctx context.Context, req PushRequest) (*PushResult, error) {
	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	var site *PTSite
	if req.SiteID > 0 {
		loaded, gErr := s.store.GetSite(ctx, req.SiteID)
		if gErr != nil && !errors.Is(gErr, ErrNotFound) {
			return nil, gErr
		}
		site = loaded
	}
	return s.dispatchCandidate(ctx, cfg, site, req)
}

func (s *Service) dispatchCandidate(ctx context.Context, cfg *EngineConfig, site *PTSite, req PushRequest) (*PushResult, error) {
	title := strings.TrimSpace(req.Title)
	if title == "" {
		return nil, fmt.Errorf("%w: 种子标题不能为空", ErrInvalidArgument)
	}
	dryRun := false
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	savePath := strings.TrimSpace(req.SavePath)
	if savePath == "" {
		savePath = cfg.DefaultSavePath
	}
	if savePath == "" {
		savePath = DefaultSavePath
	}
	category := strings.TrimSpace(req.Category)
	if category == "" {
		category = cfg.DefaultCategory
	}
	if category == "" {
		category = DefaultCategory
	}

	var siteIDPtr *int64
	siteName := ""
	if site != nil {
		id := site.ID
		siteIDPtr = &id
		siteName = site.Name
	} else if req.SiteID > 0 {
		id := req.SiteID
		siteIDPtr = &id
	}

	guid := sanitizeGUID(req.GUID)
	infoHash := CanonicalizeInfoHash(req.InfoHash)
	if infoHash == "" {
		infoHash = ExtractInfoHash(req.MagnetURL, req.DownloadURL, req.GUID)
	}

	// Serialize real (non-dry-run) dispatches before checking duplicates and calling
	// qBittorrent so overlapping manual pushes and RSS ticks cannot submit duplicate tasks.
	if !dryRun {
		s.dispatchMu.Lock()
		defer s.dispatchMu.Unlock()
	}

	// Deduplication check before any network call or upload (fail closed on DB errors).
	dup, reason, dErr := s.store.IsDuplicatePushWithOptions(ctx, req.SubscriptionID, infoHash, guid, req.Season, req.Episode, req.AllowUpgrade)
	if dErr != nil {
		return nil, fmt.Errorf("防重查询失败，已中止推送以避免重复下载: %w", dErr)
	}
	if dup {
		hist, _ := s.store.RecordDispatch(ctx, DispatchHistoryItem{
			SubscriptionID: req.SubscriptionID,
			SiteID:         siteIDPtr,
			SiteName:       siteName,
			TorrentTitle:   title,
			TorrentGUID:    guid,
			InfoHash:       infoHash,
			SizeBytes:      req.SizeBytes,
			Season:         req.Season,
			Episode:        req.Episode,
			RuleScore:      req.RuleScore,
			TargetSavePath: savePath,
			DryRun:         dryRun,
			Status:         StatusSkippedDuplicate,
			Message:        "防重拦截: " + reason,
		})
		return &PushResult{
			DryRun:   dryRun,
			Status:   StatusSkippedDuplicate,
			Message:  hist.Message,
			SavePath: savePath,
			Category: category,
			InfoHash: infoHash,
			History:  hist,
		}, nil
	}

	// Dry-Run MUST NEVER contact qBittorrent or download torrents.
	if dryRun {
		hist, err := s.store.RecordDispatch(ctx, DispatchHistoryItem{
			SubscriptionID: req.SubscriptionID,
			SiteID:         siteIDPtr,
			SiteName:       siteName,
			TorrentTitle:   title,
			TorrentGUID:    guid,
			InfoHash:       infoHash,
			SizeBytes:      req.SizeBytes,
			Season:         req.Season,
			Episode:        req.Episode,
			RuleScore:      req.RuleScore,
			TargetClientID: req.ClientID,
			TargetSavePath: savePath,
			DryRun:         true,
			Status:         StatusWouldPush,
			Message:        fmt.Sprintf("Dry-Run 演练命中（目标路径 %s，分类 %s）", savePath, category),
		})
		if err != nil {
			return nil, err
		}
		return &PushResult{
			DryRun:         true,
			Status:         StatusWouldPush,
			Message:        hist.Message,
			TargetClientID: req.ClientID,
			SavePath:       savePath,
			Category:       category,
			UploadMode:     "dry_run",
			InfoHash:       infoHash,
			History:        hist,
		}, nil
	}

	// Resolve target qBittorrent client.
	var clients []DownloadClientInfo
	if s.clients != nil {
		list, cErr := s.clients.ListDownloadClients(ctx, false)
		if cErr != nil {
			return s.recordFailedPush(ctx, site, req, siteIDPtr, siteName, guid, infoHash, savePath, category, nil, "", "", fmt.Errorf("读取下载器配置失败: %w", cErr))
		}
		clients = list
	}
	targetClient, selErr := selectQBClient(clients, req.ClientID, cfg.DefaultClientID)
	if selErr != nil {
		return s.recordFailedPush(ctx, site, req, siteIDPtr, siteName, guid, infoHash, savePath, category, nil, "", "", selErr)
	}
	clientID := targetClient.ID

	// Resolve magnet vs HTTP .torrent download URL.
	magnetURL := strings.TrimSpace(req.MagnetURL)
	downloadURL := strings.TrimSpace(req.DownloadURL)
	downloadMethod := strings.TrimSpace(req.DownloadMethod)
	if strings.HasPrefix(strings.ToLower(downloadURL), "magnet:") {
		if magnetURL == "" {
			magnetURL = downloadURL
		}
		downloadURL = ""
	}
	// Restore unmasked download/magnet URLs from server-side search cache when UI passes masked values.
	if req.SiteID > 0 && req.GUID != "" {
		if cached, ok := s.lookupCandidateURLs(req.SiteID, req.GUID); ok {
			if cached.downloadURL != "" && (downloadURL == "" || hasMaskedSecret(downloadURL) || downloadURL == maskRSSURL(cached.downloadURL)) {
				if strings.HasPrefix(strings.ToLower(cached.downloadURL), "magnet:") {
					if magnetURL == "" || hasMaskedSecret(magnetURL) || magnetURL == maskMagnetURL(cached.downloadURL) {
						magnetURL = cached.downloadURL
					}
					downloadURL = ""
				} else {
					downloadURL = cached.downloadURL
				}
			}
			if downloadMethod == "" && cached.downloadMethod != "" && downloadURL != "" && downloadURL == cached.downloadURL {
				downloadMethod = cached.downloadMethod
			}
			if cached.magnetURL != "" && (magnetURL == "" || hasMaskedSecret(magnetURL) || magnetURL == maskMagnetURL(cached.magnetURL)) {
				magnetURL = cached.magnetURL
			}
		}
	}
	// For M-Team v2 search results (torrent_id only), obtain one-time download URL via genDlToken.
	if magnetURL == "" && downloadURL == "" && site != nil && site.AdapterType == AdapterMTeamV2 && strings.TrimSpace(req.TorrentID) != "" {
		dlTokenURL, tErr := s.GenMTeamDlToken(ctx, *site, req.TorrentID)
		if tErr != nil {
			return s.recordFailedPush(ctx, site, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, targetClient.Password, tErr)
		}
		downloadURL = dlTokenURL
	}

	if magnetURL == "" && downloadURL == "" {
		return s.recordFailedPush(ctx, site, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, targetClient.Password, errors.New("缺少有效的种子下载链接或磁力链接"))
	}

	uploadMode := "magnet"
	if magnetURL != "" && downloadURL == "" {
		if infoHash == "" {
			infoHash = extractMagnetInfoHash(magnetURL)
		}
		if err := s.qbPusher.AddMagnet(ctx, *targetClient, magnetURL, savePath, category); err != nil {
			if errors.Is(err, ErrTorrentAlreadyInClient) {
				return s.recordClientDuplicatePush(ctx, req, siteIDPtr, siteName, title, guid, infoHash, savePath, category, uploadMode, &clientID, targetClient.Name)
			}
			return s.recordFailedPush(ctx, site, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, targetClient.Password, err)
		}
	} else {
		uploadMode = "torrent_file"
		fetchSite := PTSite{}
		if site != nil {
			fetchSite = *site
		}
		torrentBytes, parsedHash, fErr := s.FetchTorrentFileWithMethod(ctx, fetchSite, downloadURL, downloadMethod)
		if fErr != nil {
			return s.recordFailedPush(ctx, site, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, targetClient.Password, fErr)
		}
		if infoHash == "" && parsedHash != "" {
			infoHash = parsedHash
			// Re-check dedupe now that we extracted the exact info_hash from the .torrent file (fail closed on DB errors).
			dup2, reason2, dErr2 := s.store.IsDuplicatePushWithOptions(ctx, req.SubscriptionID, infoHash, guid, req.Season, req.Episode, req.AllowUpgrade)
			if dErr2 != nil {
				return nil, fmt.Errorf("防重二次查询失败，已中止推送以避免重复下载: %w", dErr2)
			}
			if dup2 {
				hist, _ := s.store.RecordDispatch(ctx, DispatchHistoryItem{
					SubscriptionID: req.SubscriptionID,
					SiteID:         siteIDPtr,
					SiteName:       siteName,
					TorrentTitle:   title,
					TorrentGUID:    guid,
					InfoHash:       infoHash,
					SizeBytes:      req.SizeBytes,
					Season:         req.Season,
					Episode:        req.Episode,
					RuleScore:      req.RuleScore,
					TargetClientID: &clientID,
					TargetSavePath: savePath,
					DryRun:         false,
					Status:         StatusSkippedDuplicate,
					Message:        "防重拦截: " + reason2,
				})
				return &PushResult{
					DryRun:         false,
					Status:         StatusSkippedDuplicate,
					Message:        hist.Message,
					TargetClientID: &clientID,
					TargetClient:   targetClient.Name,
					SavePath:       savePath,
					Category:       category,
					InfoHash:       infoHash,
					History:        hist,
				}, nil
			}
		}
		if err := s.qbPusher.AddTorrentFile(ctx, *targetClient, title, torrentBytes, savePath, category); err != nil {
			if errors.Is(err, ErrTorrentAlreadyInClient) {
				return s.recordClientDuplicatePush(ctx, req, siteIDPtr, siteName, title, guid, infoHash, savePath, category, uploadMode, &clientID, targetClient.Name)
			}
			return s.recordFailedPush(ctx, site, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, targetClient.Password, err)
		}
	}

	hist, err := s.store.RecordDispatch(ctx, DispatchHistoryItem{
		SubscriptionID: req.SubscriptionID,
		SiteID:         siteIDPtr,
		SiteName:       siteName,
		TorrentTitle:   title,
		TorrentGUID:    guid,
		InfoHash:       infoHash,
		SizeBytes:      req.SizeBytes,
		Season:         req.Season,
		Episode:        req.Episode,
		RuleScore:      req.RuleScore,
		TargetClientID: &clientID,
		TargetSavePath: savePath,
		DryRun:         false,
		Status:         StatusPushed,
		Message:        fmt.Sprintf("已推送至 %s（%s，分类 %s）", targetClient.Name, savePath, category),
	})
	if err != nil && isUniqueErr(err) {
		hist, _ = s.store.RecordDispatch(ctx, DispatchHistoryItem{
			SubscriptionID: req.SubscriptionID,
			SiteID:         siteIDPtr,
			SiteName:       siteName,
			TorrentTitle:   title,
			TorrentGUID:    guid,
			InfoHash:       infoHash,
			SizeBytes:      req.SizeBytes,
			Season:         req.Season,
			Episode:        req.Episode,
			RuleScore:      req.RuleScore,
			TargetClientID: &clientID,
			TargetSavePath: savePath,
			DryRun:         false,
			Status:         StatusSkippedDuplicate,
			Message:        "防重约束命中，已跳过重复记录",
		})
		return &PushResult{
			DryRun:         false,
			Status:         StatusSkippedDuplicate,
			Message:        hist.Message,
			TargetClientID: &clientID,
			TargetClient:   targetClient.Name,
			SavePath:       savePath,
			Category:       category,
			InfoHash:       infoHash,
			History:        hist,
		}, nil
	}
	if err != nil {
		return nil, err
	}
	return &PushResult{
		DryRun:         false,
		Status:         StatusPushed,
		Message:        hist.Message,
		TargetClientID: &clientID,
		TargetClient:   targetClient.Name,
		SavePath:       savePath,
		Category:       category,
		UploadMode:     uploadMode,
		InfoHash:       infoHash,
		History:        hist,
	}, nil
}

func (s *Service) isCandidateInLibrary(ctx context.Context, sub subscription.ContentSubscription, cand TorrentCandidate) (bool, string) {
	mt := strings.ToLower(strings.TrimSpace(sub.MediaType))
	if mt != "tv" {
		if s.libraryChecker == nil || sub.TMDBID <= 0 {
			return false, ""
		}
		inLib, libTitle, err := s.libraryChecker.IsInLibrary(ctx, sub.MediaType, sub.TMDBID, 0)
		if err != nil || !inLib {
			return false, ""
		}
		if libTitle != "" {
			return true, fmt.Sprintf("媒体库已存在 (%s)，跳过推送", libTitle)
		}
		return true, "媒体库已存在，跳过推送"
	}

	effSeason := cand.Season
	if effSeason <= 0 {
		effSeason = sub.Season
	}
	if effSeason <= 0 {
		effSeason = 1
	}

	downloaded := make(map[int]struct{}, len(sub.DownloadedEpisodes))
	for _, ep := range sub.DownloadedEpisodes {
		if ep > 0 {
			downloaded[ep] = struct{}{}
		}
	}
	epChecker := s.episodeLibraryChecker
	if epChecker == nil && s.libraryChecker != nil {
		if c, ok := s.libraryChecker.(EpisodeLibraryChecker); ok {
			epChecker = c
		}
	}

	// TV single episode: NEVER use season-level IsInLibrary (would falsely skip S01E02+ after S01E01 lands).
	if cand.Episode > 0 && (cand.EpisodeEnd <= 0 || cand.EpisodeEnd <= cand.Episode) {
		if _, ok := downloaded[cand.Episode]; ok {
			return true, fmt.Sprintf("订阅已记录包含 S%02dE%02d，跳过推送", effSeason, cand.Episode)
		}
		if epChecker != nil && sub.TMDBID > 0 {
			if exists, libTitle, err := epChecker.IsEpisodeInLibrary(ctx, sub.TMDBID, effSeason, cand.Episode); err == nil && exists {
				if libTitle != "" {
					return true, fmt.Sprintf("媒体库已存在 S%02dE%02d (%s)，跳过推送", effSeason, cand.Episode, libTitle)
				}
				return true, fmt.Sprintf("媒体库已存在 S%02dE%02d，跳过推送", effSeason, cand.Episode)
			}
		}
		return false, ""
	}

	// TV multi-episode range: only skip if every episode in the range is already present.
	if cand.Episode > 0 && cand.EpisodeEnd > cand.Episode {
		for ep := cand.Episode; ep <= cand.EpisodeEnd; ep++ {
			if _, ok := downloaded[ep]; ok {
				continue
			}
			if epChecker != nil && sub.TMDBID > 0 {
				if exists, _, err := epChecker.IsEpisodeInLibrary(ctx, sub.TMDBID, effSeason, ep); err == nil && exists {
					continue
				}
			}
			return false, ""
		}
		return true, fmt.Sprintf("媒体库已包含 S%02dE%02d-E%02d 全部集数，跳过推送", effSeason, cand.Episode, cand.EpisodeEnd)
	}

	// TV full-season pack: do not skip based on season-level IsInLibrary while episodes are still missing.
	isCompleted := strings.EqualFold(strings.TrimSpace(sub.Status), "completed") ||
		(sub.TotalEpisodes > 0 && len(downloaded) >= sub.TotalEpisodes)
	if !isCompleted {
		return false, ""
	}
	if s.libraryChecker != nil && sub.TMDBID > 0 {
		if inLib, libTitle, err := s.libraryChecker.IsInLibrary(ctx, "tv", sub.TMDBID, effSeason); err == nil && inLib {
			if libTitle != "" {
				return true, fmt.Sprintf("媒体库已完整收录 (%s)，跳过推送", libTitle)
			}
			return true, "媒体库已完整收录，跳过推送"
		}
	}
	return false, ""
}

func (s *Service) recordClientDuplicatePush(
	ctx context.Context,
	req PushRequest,
	siteID *int64,
	siteName, title, guid, infoHash, savePath, category, uploadMode string,
	clientID *int64,
	clientName string,
) (*PushResult, error) {
	const dupMsg = "qBittorrent 中已存在相同种子，已跳过重复推送"
	infoHash = CanonicalizeInfoHash(infoHash)
	hist, err := s.store.RecordDispatch(ctx, DispatchHistoryItem{
		SubscriptionID: req.SubscriptionID,
		SiteID:         siteID,
		SiteName:       siteName,
		TorrentTitle:   title,
		TorrentGUID:    guid,
		InfoHash:       infoHash,
		SizeBytes:      req.SizeBytes,
		Season:         req.Season,
		Episode:        req.Episode,
		RuleScore:      req.RuleScore,
		TargetClientID: clientID,
		TargetSavePath: savePath,
		DryRun:         false,
		Status:         StatusSkippedDuplicate,
		Message:        dupMsg,
	})
	if err != nil && !isUniqueErr(err) {
		return nil, err
	}
	msg := hist.Message
	if msg == "" {
		msg = dupMsg
	}
	return &PushResult{
		DryRun:         false,
		Status:         StatusSkippedDuplicate,
		Message:        msg,
		TargetClientID: clientID,
		TargetClient:   clientName,
		SavePath:       savePath,
		Category:       category,
		UploadMode:     uploadMode,
		InfoHash:       infoHash,
		History:        hist,
	}, nil
}

func (s *Service) recordFailedPush(
	ctx context.Context,
	site *PTSite,
	req PushRequest,
	siteID *int64,
	siteName, guid, infoHash, savePath, category string,
	clientID *int64,
	clientName string,
	clientPassword string,
	pushErr error,
) (*PushResult, error) {
	secrets := []string{req.DownloadURL, req.MagnetURL, req.GUID, clientPassword}
	if site != nil {
		secrets = append(secrets, site.RSSURL, site.Cookie, site.APIKey)
	}
	msg := redactSecretsText(pushErr.Error(), secrets...)
	hist, _ := s.store.RecordDispatch(ctx, DispatchHistoryItem{
		SubscriptionID: req.SubscriptionID,
		SiteID:         siteID,
		SiteName:       siteName,
		TorrentTitle:   strings.TrimSpace(req.Title),
		TorrentGUID:    guid,
		InfoHash:       infoHash,
		SizeBytes:      req.SizeBytes,
		Season:         req.Season,
		Episode:        req.Episode,
		RuleScore:      req.RuleScore,
		TargetClientID: clientID,
		TargetSavePath: savePath,
		DryRun:         false,
		Status:         StatusFailed,
		Message:        msg,
	})
	return &PushResult{
		DryRun:         false,
		Status:         StatusFailed,
		Message:        msg,
		TargetClientID: clientID,
		TargetClient:   clientName,
		SavePath:       savePath,
		Category:       category,
		InfoHash:       infoHash,
		History:        hist,
	}, nil
}

// ---------------- History ----------------

func (s *Service) ListHistory(ctx context.Context, f HistoryFilter) (*HistoryListResult, error) {
	res, err := s.store.ListDispatchHistory(ctx, f)
	if err != nil || res == nil || len(res.Items) == 0 {
		return res, err
	}

	hashes := make([]string, 0, len(res.Items))
	for _, it := range res.Items {
		if h := strings.ToLower(strings.TrimSpace(it.InfoHash)); h != "" {
			hashes = append(hashes, h)
		}
	}
	if len(hashes) == 0 {
		return res, nil
	}

	var byHash map[string]UploadJobSummary
	if s.uploadJobLookup != nil {
		if m, lErr := s.uploadJobLookup.BatchLatestUploadJobs(ctx, hashes); lErr == nil {
			byHash = m
		}
	} else {
		if m, lErr := s.store.BatchLatestUploadJobsByInfoHashes(ctx, hashes); lErr == nil {
			byHash = m
		}
	}
	if len(byHash) == 0 {
		return res, nil
	}
	for i := range res.Items {
		h := strings.ToLower(strings.TrimSpace(res.Items[i].InfoHash))
		if h == "" {
			continue
		}
		if summary, ok := byHash[h]; ok {
			cp := summary
			res.Items[i].UploadJob = &cp
		}
	}
	return res, nil
}

// ListActivePushedDispatches exposes pushed PT dispatches for Subscription Assistant DownloadMonitor.
func (s *Service) ListActivePushedDispatches(ctx context.Context) ([]subscription.PTActiveDispatch, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	return s.store.ListActivePushedDispatches(ctx)
}

// MarkDispatchReplaced releases the pushed unique lock after DownloadMonitor cleans a bad torrent.
func (s *Service) MarkDispatchReplaced(ctx context.Context, subscriptionID int64, infoHash, reason string) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.MarkDispatchReplaced(ctx, subscriptionID, infoHash, reason)
}

// ---------------- Background Scheduler ----------------

// StartScheduler starts the background PT RSS polling loop.
// When pt_engine_config.rss_enabled is false (the safe default), no ticks execute.
func (s *Service) StartScheduler(ctx context.Context) {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	if s.schedCancel != nil {
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.schedCancel = cancel
	s.schedDone = done
	go func() {
		defer func() {
			s.schedWG.Wait()
			close(done)
		}()
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		var lastRunAt time.Time
		for {
			select {
			case <-runCtx.Done():
				return
			case now := <-ticker.C:
				s.tickRSSScheduler(runCtx, now.UTC(), &lastRunAt)
			}
		}
	}()
}

// StopScheduler gracefully terminates the PT RSS background scheduler.
func (s *Service) StopScheduler() {
	s.schedMu.Lock()
	cancel := s.schedCancel
	done := s.schedDone
	s.schedCancel = nil
	s.schedDone = nil
	s.schedMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Service) tickRSSScheduler(ctx context.Context, now time.Time, lastRunAt *time.Time) {
	// Dispatch independently enabled custom RSS & quality-wash tasks asynchronously on their 5-field Asia/Shanghai cron.
	for _, task := range s.collectDueCustomRSSTasks(ctx, now) {
		t := task
		s.schedWG.Add(1)
		go func() {
			defer s.schedWG.Done()
			runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			dry := false
			if _, err := s.RunCustomRSSTask(runCtx, t.ID, CustomRSSRunRequest{
				DryRun:      &dry,
				TriggerMode: "scheduled",
			}); err != nil && !errors.Is(err, ErrRSSRunInProgress) && s.logger != nil {
				s.logger.Warn("scheduled custom RSS task failed", "task_id", t.ID, "name", t.Name, "error", err.Error())
			}
		}()
	}

	cfg, err := s.store.GetConfig(ctx)
	if err != nil || cfg == nil || !cfg.RSSEnabled {
		return
	}
	interval := time.Duration(cfg.RSSIntervalMinutes) * time.Minute
	if interval <= 0 {
		interval = DefaultRSSInterval * time.Minute
	}
	if !lastRunAt.IsZero() && now.Sub(*lastRunAt) < interval {
		return
	}
	*lastRunAt = now
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := s.RunRSS(runCtx, RSSRunRequest{TriggerMode: "scheduled"}); err != nil && s.logger != nil {
		s.logger.Warn("scheduled PT RSS run failed", "error", err.Error())
	}
}

// ---------------- Server-Side Candidate URL Cache ----------------

func hasMaskedSecret(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.Contains(lower, "****") ||
		strings.Contains(lower, "%2a%2a%2a%2a") ||
		strings.Contains(lower, "%252a%252a%252a%252a")
}

func (s *Service) cacheCandidateURLs(siteID int64, guid, downloadURL, downloadMethod, magnetURL string) {
	if siteID <= 0 || guid == "" || (downloadURL == "" && magnetURL == "") {
		return
	}
	key := fmt.Sprintf("%d:%s", siteID, sanitizeGUID(guid))
	s.dlCacheMu.Lock()
	defer s.dlCacheMu.Unlock()
	now := s.nowFn()
	if len(s.dlCache) > 512 {
		for k, v := range s.dlCache {
			if now.After(v.expiresAt) {
				delete(s.dlCache, k)
			}
		}
		if len(s.dlCache) > 512 {
			s.dlCache = make(map[string]cachedCandidateURLs)
		}
	}
	s.dlCache[key] = cachedCandidateURLs{
		downloadURL:    downloadURL,
		downloadMethod: strings.TrimSpace(downloadMethod),
		magnetURL:      magnetURL,
		expiresAt:      now.Add(30 * time.Minute),
	}
}

func (s *Service) lookupCandidateURLs(siteID int64, guid string) (cachedCandidateURLs, bool) {
	key := fmt.Sprintf("%d:%s", siteID, sanitizeGUID(guid))
	s.dlCacheMu.Lock()
	defer s.dlCacheMu.Unlock()
	entry, ok := s.dlCache[key]
	if !ok {
		return cachedCandidateURLs{}, false
	}
	if s.nowFn().After(entry.expiresAt) {
		delete(s.dlCache, key)
		return cachedCandidateURLs{}, false
	}
	return entry, true
}
