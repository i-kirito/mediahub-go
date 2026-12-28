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

// Service owns native PT site management, RSS/search subscription matching,
// MoviePilot PT migration/snapshot sync, and qBittorrent dispatch.
type Service struct {
	store          *Store
	subSvc         *subscription.Service
	libraryChecker subscription.LibraryChecker
	clients        DownloadClientProvider
	moviepilot     moviepilot.Client
	mpHTTPClient   *http.Client
	httpClient     *http.Client
	qbPusher       *QBPusher
	proxyURL       string
	logger         *logx.Logger
	nowFn          func() time.Time

	rssRunning atomic.Bool
	dispatchMu sync.Mutex
	schedMu    sync.Mutex
	schedCancel context.CancelFunc
	schedDone  chan struct{}

	// Bounded in-memory cache mapping (siteID:guid) -> raw download/magnet URLs
	// so API search responses never leak passkeys while manual push still works.
	dlCacheMu sync.Mutex
	dlCache   map[string]cachedCandidateURLs
}

type cachedCandidateURLs struct {
	downloadURL string
	magnetURL   string
	expiresAt   time.Time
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
	return s.store.EnsureSchema(ctx)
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

// ---------------- PT Site CRUD & Test ----------------

func (s *Service) ListSiteViews(ctx context.Context) ([]PTSiteView, error) {
	sites, err := s.store.ListSites(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]PTSiteView, 0, len(sites))
	for _, site := range sites {
		views = append(views, site.ToView())
	}
	return views, nil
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
	view := created.ToView()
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
	view := updated.ToView()
	return &view, nil
}

func (s *Service) DeleteSite(ctx context.Context, id int64) error {
	return s.store.DeleteSite(ctx, id)
}

func buildSiteFromRequest(req PTSiteUpsertRequest, existing *PTSite) (PTSite, error) {
	siteURL := strings.TrimRight(strings.TrimSpace(req.SiteURL), "/")
	if siteURL == "" && existing != nil {
		siteURL = existing.SiteURL
	}
	domain := NormalizeDomain(firstNonEmpty(req.Domain, siteURL))
	if domain == "" && existing != nil {
		domain = existing.Domain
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
	if existing != nil {
		rssURL = existing.RSSURL
		cookie = existing.Cookie
		apiKey = existing.APIKey
	}
	if req.ClearRSSURL {
		rssURL = ""
	} else if !isPlaceholderSecret(req.RSSURL, rssURL) {
		rssURL = strings.TrimSpace(req.RSSURL)
	}
	if req.ClearCookie {
		cookie = ""
	} else if !isPlaceholderSecret(req.Cookie, cookie) {
		cookie = strings.TrimSpace(req.Cookie)
	}
	if req.ClearAPIKey {
		apiKey = ""
	} else if !isPlaceholderSecret(req.APIKey, apiKey) {
		apiKey = strings.TrimSpace(req.APIKey)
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
		Name:          name,
		Domain:        domain,
		SiteURL:       siteURL,
		AdapterType:   adapterType,
		RSSURL:        rssURL,
		Cookie:        cookie,
		APIKey:        apiKey,
		UserAgent:     ua,
		ProxyEnabled:  proxyEnabled,
		RSSEnabled:    rssEnabled,
		SearchEnabled: searchEnabled,
		Priority:      priority,
		Enabled:       enabled,
		MPSiteID:      mpSiteID,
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
	dryRun := cfg.DryRunDefault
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

			// In-library check (Emby / FBZ).
			if cfg.SkipInLibrary && s.libraryChecker != nil && sub.TMDBID > 0 {
				inLib, libTitle, lErr := s.libraryChecker.IsInLibrary(ctx, sub.MediaType, sub.TMDBID, sub.Season)
				if lErr == nil && inLib {
					msg := "媒体库已存在，跳过推送"
					if libTitle != "" {
						msg = fmt.Sprintf("媒体库已存在 (%s)，跳过推送", libTitle)
					}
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

			if actionsThisTick >= maxPush {
				continue
			}

			pushRes, pErr := s.dispatchCandidate(ctx, cfg, &site, PushRequest{
				SiteID:         site.ID,
				SubscriptionID: &subID,
				TorrentID:      cand.TorrentID,
				Title:          cand.Title,
				DownloadURL:    cand.DownloadURL,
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
					Message:           pErr.Error(),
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
		if len(siteFilter) > 0 {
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
				s.cacheCandidateURLs(cand.SiteID, cand.GUID, cand.DownloadURL, cand.MagnetURL)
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
	dryRun := cfg.DryRunDefault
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

	// Deduplication check before any network call or upload.
	if dup, reason, dErr := s.store.IsDuplicatePush(ctx, req.SubscriptionID, infoHash, guid, req.Season, req.Episode); dErr == nil && dup {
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
			return s.recordFailedPush(ctx, req, siteIDPtr, siteName, guid, infoHash, savePath, category, nil, "", fmt.Errorf("读取下载器配置失败: %w", cErr))
		}
		clients = list
	}
	targetClient, selErr := selectQBClient(clients, req.ClientID, cfg.DefaultClientID)
	if selErr != nil {
		return s.recordFailedPush(ctx, req, siteIDPtr, siteName, guid, infoHash, savePath, category, nil, "", selErr)
	}
	clientID := targetClient.ID

	// Resolve magnet vs HTTP .torrent download URL.
	magnetURL := strings.TrimSpace(req.MagnetURL)
	downloadURL := strings.TrimSpace(req.DownloadURL)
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
			if cached.magnetURL != "" && (magnetURL == "" || hasMaskedSecret(magnetURL) || magnetURL == maskMagnetURL(cached.magnetURL)) {
				magnetURL = cached.magnetURL
			}
		}
	}
	// For M-Team v2 search results (torrent_id only), obtain one-time download URL via genDlToken.
	if magnetURL == "" && downloadURL == "" && site != nil && site.AdapterType == AdapterMTeamV2 && strings.TrimSpace(req.TorrentID) != "" {
		dlTokenURL, tErr := s.GenMTeamDlToken(ctx, *site, req.TorrentID)
		if tErr != nil {
			return s.recordFailedPush(ctx, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, tErr)
		}
		downloadURL = dlTokenURL
	}

	if magnetURL == "" && downloadURL == "" {
		return s.recordFailedPush(ctx, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, errors.New("缺少有效的种子下载链接或磁力链接"))
	}

	uploadMode := "magnet"
	if magnetURL != "" && downloadURL == "" {
		if err := s.qbPusher.AddMagnet(ctx, *targetClient, magnetURL, savePath, category); err != nil {
			return s.recordFailedPush(ctx, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, err)
		}
	} else {
		uploadMode = "torrent_file"
		fetchSite := PTSite{}
		if site != nil {
			fetchSite = *site
		}
		torrentBytes, parsedHash, fErr := s.FetchTorrentFile(ctx, fetchSite, downloadURL)
		if fErr != nil {
			return s.recordFailedPush(ctx, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, fErr)
		}
		if infoHash == "" && parsedHash != "" {
			infoHash = parsedHash
			// Re-check dedupe now that we extracted the exact info_hash from the .torrent file!
			if dup, reason, dErr := s.store.IsDuplicatePush(ctx, req.SubscriptionID, infoHash, guid, req.Season, req.Episode); dErr == nil && dup {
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
					Message:        "防重拦截: " + reason,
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
			return s.recordFailedPush(ctx, req, siteIDPtr, siteName, guid, infoHash, savePath, category, &clientID, targetClient.Name, err)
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

func (s *Service) recordFailedPush(
	ctx context.Context,
	req PushRequest,
	siteID *int64,
	siteName, guid, infoHash, savePath, category string,
	clientID *int64,
	clientName string,
	pushErr error,
) (*PushResult, error) {
	msg := pushErr.Error()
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
	return s.store.ListDispatchHistory(ctx, f)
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
	s.schedCancel = cancel
	s.schedDone = make(chan struct{})
	go func() {
		defer close(s.schedDone)
		ticker := time.NewTicker(1 * time.Minute)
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

func (s *Service) cacheCandidateURLs(siteID int64, guid, downloadURL, magnetURL string) {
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
		downloadURL: downloadURL,
		magnetURL:   magnetURL,
		expiresAt:   now.Add(30 * time.Minute),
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
