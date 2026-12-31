package web

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

// SubscriptionLibraryAdapter bridges EmbyCommunityAdapter to subscription.LibraryChecker.
type SubscriptionLibraryAdapter struct {
	emby *EmbyCommunityAdapter
}

// NewSubscriptionLibraryAdapter creates an Emby/FBZ in-library checker for Subscription Center.
func NewSubscriptionLibraryAdapter(emby *EmbyCommunityAdapter) *SubscriptionLibraryAdapter {
	return &SubscriptionLibraryAdapter{emby: emby}
}

func (a *SubscriptionLibraryAdapter) MovieInLibrary(ctx context.Context, tmdbID int64) (bool, error) {
	if a == nil || a.emby == nil || a.emby.client == nil || !a.emby.client.Configured() {
		return false, emby.ErrNotConfigured
	}
	exists, _, err := a.IsInLibrary(ctx, "movie", tmdbID, 0)
	return exists, err
}

func (a *SubscriptionLibraryAdapter) IsInLibrary(ctx context.Context, mediaType string, tmdbID int64, season int) (bool, string, error) {
	if a == nil || a.emby == nil || tmdbID <= 0 {
		return false, "", nil
	}
	link, err := a.emby.LookupByTMDB(ctx, mediaType, tmdbID, season)
	if err != nil {
		return false, "", err
	}
	if link == nil || !link.Exists {
		return false, "", nil
	}
	return true, strings.TrimSpace(link.Title), nil
}

// SubscriptionFBZRankingsAdapter bridges emby.HTTPClient to subscription.FBZRankingsClient.
type SubscriptionFBZRankingsAdapter struct {
	client *emby.HTTPClient
}

// NewSubscriptionFBZRankingsAdapter creates an FBZ external rankings adapter reusing EmbyHost + EmbyAPIKey.
func NewSubscriptionFBZRankingsAdapter(client *emby.HTTPClient) *SubscriptionFBZRankingsAdapter {
	return &SubscriptionFBZRankingsAdapter{client: client}
}

func (a *SubscriptionFBZRankingsAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func (a *SubscriptionFBZRankingsAdapter) ListExternalRankingCharts(ctx context.Context) ([]subscription.FBZRankingChart, error) {
	if !a.Configured() {
		return nil, subscription.ErrFBZNotConfigured
	}
	raw, err := a.client.ListExternalRankingCharts(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]subscription.FBZRankingChart, 0, len(raw))
	for _, ch := range raw {
		out = append(out, subscription.FBZRankingChart{
			ChartKey:     strings.TrimSpace(ch.ChartKey),
			Name:         strings.TrimSpace(ch.Name),
			SourcePlugin: strings.TrimSpace(ch.SourcePlugin),
			Description:  strings.TrimSpace(ch.Description),
			Kind:         strings.TrimSpace(ch.Kind),
			Icon:         strings.TrimSpace(ch.Icon),
			ItemCount:    ch.ItemCount,
			SyncedAt:     strings.TrimSpace(ch.SyncedAt),
		})
	}
	return out, nil
}

func (a *SubscriptionFBZRankingsAdapter) FetchExternalRankingChart(ctx context.Context, chartKey string, limit int) (string, []subscription.FBZRankingItem, error) {
	if !a.Configured() {
		return "", nil, subscription.ErrFBZNotConfigured
	}
	resp, err := a.client.FetchExternalRankings(ctx, chartKey, limit)
	if err != nil {
		return "", nil, err
	}
	chartKind := ""
	for _, ch := range resp.AvailableCharts {
		if strings.EqualFold(strings.TrimSpace(ch.ChartKey), strings.TrimSpace(chartKey)) {
			chartKind = strings.TrimSpace(ch.Kind)
			break
		}
	}
	items := make([]subscription.FBZRankingItem, 0, len(resp.Items))
	for _, it := range resp.Items {
		items = append(items, subscription.FBZRankingItem{
			Rank:           it.Rank,
			ChartRank:      it.ChartRank,
			ID:             strings.TrimSpace(string(it.ID)),
			LibraryID:      strings.TrimSpace(string(it.LibraryID)),
			ItemType:       strings.TrimSpace(it.ItemType),
			DetailType:     strings.TrimSpace(it.DetailType),
			Title:          strings.TrimSpace(it.Title),
			OriginalTitle:  strings.TrimSpace(it.OriginalTitle),
			Year:           int(it.Year),
			Rating:         float64(it.Rating),
			OfficialRating: strings.TrimSpace(it.OfficialRating),
			Poster:         strings.TrimSpace(it.Poster),
			Backdrop:       strings.TrimSpace(it.Backdrop),
			Genres:         append([]string(nil), it.Genres...),
			IsAdult:        it.IsAdult,
			InLibrary:      it.InLibrary,
			TMDBID:         it.ParsedTMDBID(),
			DoubanID:       strings.TrimSpace(string(it.DoubanID)),
		})
	}
	return chartKind, items, nil
}

func (a *SubscriptionFBZRankingsAdapter) SyncExternalRankingCharts(ctx context.Context) (*subscription.FBZRankingSyncResult, error) {
	if !a.Configured() {
		return nil, subscription.ErrFBZNotConfigured
	}
	res, err := a.client.SyncExternalRankingCharts(ctx)
	if err != nil {
		return nil, err
	}
	return &subscription.FBZRankingSyncResult{
		ChartsUpdated:  res.ChartsUpdated,
		EntriesWritten: res.EntriesWritten,
	}, nil
}

// SubscriptionFBZSubscriptionsAdapter bridges emby.HTTPClient to subscription.FBZSubscriptionsClient.
type SubscriptionFBZSubscriptionsAdapter struct {
	client *emby.HTTPClient
}

// NewSubscriptionFBZSubscriptionsAdapter creates an FBZ resource-source subscription adapter reusing EmbyHost + EmbyAPIKey.
func NewSubscriptionFBZSubscriptionsAdapter(embyClient *emby.HTTPClient) subscription.FBZSubscriptionsClient {
	return &SubscriptionFBZSubscriptionsAdapter{client: embyClient}
}

func (a *SubscriptionFBZSubscriptionsAdapter) Configured() bool {
	return a != nil && a.client != nil && a.client.Configured()
}

func convertEmbyFBZSubscription(it emby.FBZResourceSubscription) subscription.FBZSubscriptionItem {
	eps := make([]subscription.FBZTargetEpisode, 0, len(it.TargetEpisodes))
	for _, ep := range it.TargetEpisodes {
		eps = append(eps, subscription.FBZTargetEpisode{
			Season:  ep.Season,
			Episode: ep.Episode,
		})
	}
	return subscription.FBZSubscriptionItem{
		ID:                   strings.TrimSpace(string(it.ID)),
		PluginID:             strings.TrimSpace(it.PluginID),
		MediaType:            strings.TrimSpace(it.MediaType),
		TMDBID:               int64(it.TMDBID),
		SeriesID:             strings.TrimSpace(string(it.SeriesID)),
		RequestID:            strings.TrimSpace(string(it.RequestID)),
		Title:                strings.TrimSpace(it.Title),
		Enabled:              it.Enabled,
		AutoUnlock:           it.AutoUnlock,
		DeliveryMode:         strings.TrimSpace(it.DeliveryMode),
		LandingMode:          strings.TrimSpace(it.LandingMode),
		TargetDirID:          strings.TrimSpace(it.TargetDirID),
		TargetDirName:        strings.TrimSpace(it.TargetDirName),
		TargetLibraryID:      strings.TrimSpace(string(it.TargetLibraryID)),
		TargetSeasons:        append([]int(nil), it.TargetSeasons...),
		TargetEpisodes:       eps,
		PreferredPanTypes:    append([]string(nil), it.PreferredPanTypes...),
		CheckIntervalMinutes: it.CheckIntervalMinutes,
		LastStatus:           strings.TrimSpace(it.LastStatus),
		LastMessage:          strings.TrimSpace(it.LastMessage),
		LastCheckedAt:        strings.TrimSpace(it.LastCheckedAt),
		NextCheckAt:          strings.TrimSpace(it.NextCheckAt),
		CreatedAt:            strings.TrimSpace(it.CreatedAt),
	}
}

func (a *SubscriptionFBZSubscriptionsAdapter) ListSubscriptions(ctx context.Context) ([]subscription.FBZSubscriptionItem, error) {
	if !a.Configured() {
		return nil, subscription.ErrFBZNotConfigured
	}
	raw, err := a.client.FBZResourceSourceListSubscriptions(ctx)
	if err != nil {
		if emby.IsFBZResourceSourceNotFound(err) {
			return nil, subscription.ErrFBZSubscriptionsUnsupported
		}
		return nil, err
	}
	out := make([]subscription.FBZSubscriptionItem, 0, len(raw))
	for _, it := range raw {
		out = append(out, convertEmbyFBZSubscription(it))
	}
	return out, nil
}

func (a *SubscriptionFBZSubscriptionsAdapter) PatchSubscription(ctx context.Context, subID string, patch subscription.FBZSubscriptionPatch) (*subscription.FBZSubscriptionItem, error) {
	if !a.Configured() {
		return nil, subscription.ErrFBZNotConfigured
	}
	res, err := a.client.FBZResourceSourcePatchSubscription(ctx, subID, emby.FBZResourceSubscriptionPatch{
		Enabled:    patch.Enabled,
		AutoUnlock: patch.AutoUnlock,
	})
	if err != nil {
		if emby.IsFBZResourceSourceNotFound(err) {
			return nil, subscription.ErrFBZSubscriptionNotFound
		}
		return nil, err
	}
	if res == nil {
		return nil, nil
	}
	converted := convertEmbyFBZSubscription(*res)
	return &converted, nil
}

func (a *SubscriptionFBZSubscriptionsAdapter) DeleteSubscription(ctx context.Context, subID string) error {
	if !a.Configured() {
		return subscription.ErrFBZNotConfigured
	}
	if err := a.client.FBZResourceSourceDeleteSubscription(ctx, subID); err != nil {
		if emby.IsFBZResourceSourceNotFound(err) {
			return subscription.ErrFBZSubscriptionNotFound
		}
		return err
	}
	return nil
}

// SubscriptionTMDBAdapter bridges tmdb.Client to subscription.TMDBResolver for Bangumi/Douban enrichment.
type SubscriptionTMDBAdapter struct {
	client tmdb.Client
}

// NewSubscriptionTMDBAdapter constructs a TMDB resolver adapter.
func NewSubscriptionTMDBAdapter(client tmdb.Client) *SubscriptionTMDBAdapter {
	return &SubscriptionTMDBAdapter{client: client}
}

func (a *SubscriptionTMDBAdapter) ResolveByTitle(ctx context.Context, title, mediaType string, year int) (*subscription.TMDBMetadataMatch, error) {
	if a == nil || a.client == nil || !a.client.Configured() {
		return nil, nil
	}
	q := strings.TrimSpace(title)
	if q == "" {
		return nil, nil
	}
	var opts []tmdb.SearchOption
	if year > 0 {
		opts = append(opts, tmdb.WithYear(year))
	}
	var res *tmdb.SearchResponse
	var err error
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	switch mt {
	case "movie":
		res, err = a.client.SearchMovie(ctx, q, 1, opts...)
	case "tv":
		res, err = a.client.SearchTV(ctx, q, 1, opts...)
	default:
		res, err = a.client.SearchMulti(ctx, q, 1, opts...)
	}
	if err != nil || res == nil || len(res.Results) == 0 {
		return nil, err
	}
	for _, item := range res.Results {
		if item.ID <= 0 {
			continue
		}
		itemMT := strings.ToLower(strings.TrimSpace(item.MediaType))
		if itemMT == "person" {
			continue
		}
		if itemMT == "" {
			if mt == "tv" {
				itemMT = "tv"
			} else {
				itemMT = "movie"
			}
		}
		y := 0
		dateStr := strings.TrimSpace(item.ReleaseDate)
		if dateStr == "" {
			dateStr = strings.TrimSpace(item.FirstAirDate)
		}
		if len(dateStr) >= 4 {
			y, _ = strconv.Atoi(dateStr[:4])
		}
		orig := strings.TrimSpace(item.OriginalTitle)
		if orig == "" {
			orig = strings.TrimSpace(item.OriginalName)
		}
		return &subscription.TMDBMetadataMatch{
			TMDBID:        int64(item.ID),
			MediaType:     itemMT,
			Title:         item.DisplayTitle(),
			OriginalTitle: orig,
			Year:          y,
			PosterPath:    strings.TrimSpace(item.PosterPath),
			Overview:      strings.TrimSpace(item.Overview),
		}, nil
	}
	return nil, nil
}

func (a *SubscriptionTMDBAdapter) ResolveByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*subscription.TMDBMetadataMatch, error) {
	if a == nil || a.client == nil || !a.client.Configured() || tmdbID <= 0 {
		return nil, nil
	}
	mt := strings.ToLower(strings.TrimSpace(mediaType))
	if mt == "tv" {
		detail, err := a.client.GetTV(ctx, int(tmdbID))
		if err != nil || detail == nil {
			return nil, err
		}
		year := 0
		if len(strings.TrimSpace(detail.FirstAirDate)) >= 4 {
			year, _ = strconv.Atoi(strings.TrimSpace(detail.FirstAirDate)[:4])
		}
		latestSeason := 0
		seasonEpisodes := make(map[int]int, len(detail.Seasons))
		for _, sn := range detail.Seasons {
			if sn.SeasonNumber <= 0 {
				continue
			}
			if sn.EpisodeCount > 0 {
				seasonEpisodes[sn.SeasonNumber] = sn.EpisodeCount
			}
			if sn.SeasonNumber > latestSeason {
				latestSeason = sn.SeasonNumber
			}
		}
		if latestSeason == 0 && detail.NumberOfSeasons > 0 {
			latestSeason = detail.NumberOfSeasons
		}
		return &subscription.TMDBMetadataMatch{
			TMDBID:         tmdbID,
			MediaType:      "tv",
			Title:          strings.TrimSpace(detail.Name),
			OriginalTitle:  strings.TrimSpace(detail.OriginalName),
			Year:           year,
			PosterPath:     strings.TrimSpace(detail.PosterPath),
			Overview:       strings.TrimSpace(detail.Overview),
			LatestSeason:   latestSeason,
			SeasonEpisodes: seasonEpisodes,
		}, nil
	}
	detail, err := a.client.GetMovie(ctx, int(tmdbID))
	if err != nil || detail == nil {
		return nil, err
	}
	year := 0
	if len(strings.TrimSpace(detail.ReleaseDate)) >= 4 {
		year, _ = strconv.Atoi(strings.TrimSpace(detail.ReleaseDate)[:4])
	}
	return &subscription.TMDBMetadataMatch{
		TMDBID:        tmdbID,
		MediaType:     "movie",
		Title:         strings.TrimSpace(detail.Title),
		OriginalTitle: strings.TrimSpace(detail.OriginalTitle),
		Year:          year,
		PosterPath:    strings.TrimSpace(detail.PosterPath),
		Overview:      strings.TrimSpace(detail.Overview),
	}, nil
}

// NewSubscriptionResourceSearcher wraps the existing 4-source MultiSourceRouter.
func NewSubscriptionResourceSearcher(router *resources.MultiSourceRouter) subscription.ResourceSearchFunc {
	if router == nil {
		return nil
	}
	return func(ctx context.Context, q resources.Query) resources.Result {
		return router.SearchAll(ctx, q)
	}
}

// NewSubscriptionResourceTransferer reuses MediaHub's existing 115 transfer/offline
// capabilities and routes files to save_dir_override when configured, or to
// /115转存/电影 and /115转存/剧集 by media type otherwise.
func NewSubscriptionResourceTransferer(
	pluginsSvc *plugins.Service,
	librarySvc *library.Service,
	hhkanMagnetResolver func(ctx context.Context, magnetID string) (string, error),
) subscription.ResourceTransferFunc {
	if pluginsSvc == nil {
		return nil
	}
	native := NewRefinerNativeTransferer(pluginsSvc, librarySvc, hhkanMagnetResolver)
	tgShareTransfer := NewTGShareTransferer(pluginsSvc)
	return func(ctx context.Context, req subscription.TransferRequest) (*subscription.TransferOutcome, error) {
		yearStr := ""
		if req.Subscription.Year > 0 {
			yearStr = strconv.Itoa(req.Subscription.Year)
		}
		defaultPath := subscription.EffectiveSaveDirForMediaType(req.Subscription.MediaType, "")
		override := strings.TrimSpace(req.Subscription.SaveDirOverride)
		if override == "" {
			if tp := strings.TrimSpace(req.TargetPath); tp != "" && tp != defaultPath {
				override = tp
			}
		}

		targetPath := defaultPath
		targetCID := ""
		exactTargetCID := false
		effectiveMediaType := strings.TrimSpace(req.Subscription.MediaType)

		provider := strings.ToLower(strings.TrimSpace(req.Candidate.Provider))
		if override != "" {
			if provider == "aiying" {
				return nil, fmt.Errorf("爱影资源暂不支持自定义 115 保存目录覆盖 (%s)，请清空 save_dir_override 或选择其他搜索源", override)
			}
			resolvedCID, resolvedPath, err := pluginsSvc.ResolveCloud115PathCID(ctx, override)
			if err != nil {
				return nil, fmt.Errorf("解析自定义 115 保存目录 %q 失败: %w", override, err)
			}
			targetCID = resolvedCID
			targetPath = resolvedPath
			exactTargetCID = true
			effectiveMediaType = ""
		}

		// Route TG Quark shares through the dedicated quark115 bridge instead of 115-only native link transfer.
		shareURL := strings.TrimSpace(firstNonEmptyStr(req.Candidate.ShareURL, req.Candidate.Slug))
		if (provider == "tg_monitor" || provider == "tg") && isQuarkCandidate(req.Candidate.PanType, shareURL) && tgShareTransfer != nil {
			out, err := tgShareTransfer(
				ctx,
				shareURL,
				strings.TrimSpace(req.Candidate.Passcode),
				targetCID,
				effectiveMediaType,
				strings.TrimSpace(req.Subscription.Title),
				req.DryRun,
			)
			if err != nil {
				return nil, fmt.Errorf("TG 夸克转存提交失败: %w", err)
			}
			dry, _ := out["dry_run"].(bool)
			msg, _ := out["message"].(string)
			gotCID, _ := out["target_cid"].(string)
			catLeaf, _ := out["category"].(string)
			return &subscription.TransferOutcome{
				Triggered:  true,
				Success:    true,
				DryRun:     dry,
				Provider:   "tg_monitor",
				Candidate:  req.Candidate.Title,
				TargetPath: targetPath,
				TargetCID:  firstNonEmptyStr(gotCID, targetCID),
				Message:    firstNonEmptyStr(msg, "TG 夸克资源已提交转存"),
				Details: map[string]any{
					"pan_type":                  "quark",
					"category_leaf":             catLeaf,
					"save_dir_override_applied": exactTargetCID,
				},
			}, nil
		}

		res, err := native(ctx, library.RefinerNativeTransferRequest{
			Provider:       strings.TrimSpace(req.Candidate.Provider),
			ResourceID:     strings.TrimSpace(req.Candidate.Slug),
			Title:          strings.TrimSpace(req.Subscription.Title),
			Year:           yearStr,
			MediaType:      effectiveMediaType,
			TMDBID:         req.Subscription.TMDBID,
			ShareURL:       strings.TrimSpace(req.Candidate.ShareURL),
			Passcode:       strings.TrimSpace(req.Candidate.Passcode),
			Magnet:         strings.TrimSpace(req.Candidate.Magnet),
			MagnetID:       strings.TrimSpace(req.Candidate.MagnetID),
			TargetCID:      targetCID,
			ExactTargetCID: exactTargetCID,
			DryRun:         req.DryRun,
		})
		if err != nil {
			return nil, fmt.Errorf("115 转存提交失败: %w", err)
		}
		actualCID := firstNonEmptyStr(res.TargetCID, targetCID)
		return &subscription.TransferOutcome{
			Triggered:  true,
			Success:    true,
			DryRun:     res.DryRun,
			Provider:   res.Provider,
			Candidate:  req.Candidate.Title,
			TargetPath: targetPath,
			TargetCID:  actualCID,
			Message:    res.Message,
			Details: map[string]any{
				"category_leaf":             res.CategoryLeaf,
				"tmdb_folder":               res.TMDBFolder,
				"strm_rebuilt":              res.StrmRebuilt,
				"save_dir_override_applied": exactTargetCID,
			},
		}, nil
	}
}

func isQuarkCandidate(panType, rawURL string) bool {
	if strings.EqualFold(strings.TrimSpace(panType), "quark") {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	return host == "pan.quark.cn" || host == "quark.cn"
}

// PTDownloadClientAdapter bridges ingestion.Service download_clients to ptsub.DownloadClientProvider.
type PTDownloadClientAdapter struct {
	ingestion *ingestion.Service
}

// NewPTDownloadClientAdapter wraps ingestion.Service so ptsub reuses download_clients decryption & defaults.
func NewPTDownloadClientAdapter(ing *ingestion.Service) *PTDownloadClientAdapter {
	return &PTDownloadClientAdapter{ingestion: ing}
}

func (a *PTDownloadClientAdapter) ListDownloadClients(ctx context.Context, enabledOnly bool) ([]ptsub.DownloadClientInfo, error) {
	if a == nil || a.ingestion == nil {
		return []ptsub.DownloadClientInfo{}, nil
	}
	raw, err := a.ingestion.ListClientsForDispatch(ctx, enabledOnly)
	if err != nil {
		return nil, err
	}
	out := make([]ptsub.DownloadClientInfo, 0, len(raw))
	for _, c := range raw {
		out = append(out, ptsub.DownloadClientInfo{
			ID:              c.ID,
			Name:            c.Name,
			ClientType:      c.ClientType,
			BaseURL:         c.BaseURL,
			Username:        c.Username,
			Password:        c.Password,
			Enabled:         c.Enabled,
			IsDefault:       c.IsDefault,
			VerifyTLS:       c.VerifyTLS,
			DefaultCategory: c.DefaultCategory,
		})
	}
	return out, nil
}

// ResourceHubCloud115Lister bridges cloud115.Client.ListFiles to resourcehub.CloudFileLister
// for post-transfer ShareTransferVerifier / OfflineTransferVerifier checks.
type ResourceHubCloud115Lister struct {
	client cloud115.Client
}

// NewResourceHubCloud115Lister wraps cloud115.Client for Phase 1B transfer verification.
func NewResourceHubCloud115Lister(client cloud115.Client) *ResourceHubCloud115Lister {
	if client == nil {
		return nil
	}
	return &ResourceHubCloud115Lister{client: client}
}

func (l *ResourceHubCloud115Lister) ListTargetFiles(ctx context.Context, targetCID string, limit int) ([]resourcehub.CloudFileEntry, error) {
	if l == nil || l.client == nil || !l.client.Configured() {
		return nil, nil
	}
	entries, err := l.client.ListFiles(ctx, targetCID, limit)
	if err != nil {
		return nil, err
	}
	out := make([]resourcehub.CloudFileEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, resourcehub.CloudFileEntry{
			FileID:   e.FileID,
			Name:     e.Name,
			Size:     e.Size,
			PickCode: e.PickCode,
			IsDir:    e.IsDir,
		})
	}
	return out, nil
}

func (l *ResourceHubCloud115Lister) ListOfflineTasks(ctx context.Context) ([]resourcehub.OfflineTaskEntry, error) {
	if l == nil {
		return nil, nil
	}
	client, ok := l.client.(interface {
		ListOfflineTasks(context.Context, int) ([]cloud115.OfflineTask, error)
	})
	if !ok || !l.client.Configured() {
		return nil, nil
	}
	var out []resourcehub.OfflineTaskEntry
	for page := 1; page <= 3; page++ {
		items, err := client.ListOfflineTasks(ctx, page)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			break
		}
		for _, row := range items {
			out = append(out, resourcehub.OfflineTaskEntry{
				InfoHash: row.InfoHash, Name: row.Name, URL: row.URL, Status: row.Status, Percent: row.PercentDone, FileID: row.FileID,
			})
		}
	}
	return out, nil
}

// NewSubscriptionWashPTHandler bridges subscription wash execution to ptsub.Service
// Search & PushCandidate, returning a clean skipped outcome when no PT site or
// download client is configured.
func NewSubscriptionWashPTHandler(ptSvc *ptsub.Service) func(context.Context, subscription.ContentSubscription, int, int, *subscription.SeasonInventory, string, bool) (subscription.WashChannelOutcome, error) {
	return func(ctx context.Context, sub subscription.ContentSubscription, minHeight, maxPresentHeight int, tvInv *subscription.SeasonInventory, targetQuality string, dryRun bool) (subscription.WashChannelOutcome, error) {
		if ptSvc == nil {
			return subscription.WashChannelOutcome{
				Skipped: true,
				Message: "未配置可用 PT 站点或下载器",
			}, nil
		}
		sites, err := ptSvc.ListSiteViews(ctx)
		if err != nil {
			return subscription.WashChannelOutcome{}, err
		}
		hasSearchSite := false
		for _, st := range sites {
			if st.Enabled && st.SearchEnabled {
				hasSearchSite = true
				break
			}
		}
		if !hasSearchSite {
			return subscription.WashChannelOutcome{
				Skipped: true,
				Message: "未配置可用 PT 站点或下载器",
			}, nil
		}
		if !dryRun {
			cfgView, cfgErr := ptSvc.GetConfigView(ctx)
			if cfgErr != nil {
				return subscription.WashChannelOutcome{}, cfgErr
			}
			hasEnabledClient := false
			if cfgView != nil {
				for _, c := range cfgView.DownloadClients {
					if c.Enabled {
						hasEnabledClient = true
						break
					}
				}
			}
			if !hasEnabledClient {
				return subscription.WashChannelOutcome{
					Skipped: true,
					Message: "未配置可用 PT 站点或下载器",
				}, nil
			}
		}

		res, err := ptSvc.Search(ctx, ptsub.SearchRequest{
			Keyword:        strings.TrimSpace(sub.Title),
			SubscriptionID: sub.ID,
			MediaType:      sub.MediaType,
		})
		if err != nil {
			return subscription.WashChannelOutcome{}, err
		}
		libQuality, hasQuality := subscription.WashLibraryQualityFromContext(ctx)
		var qualified []*ptsub.TorrentCandidate
		for i := range res.Candidates {
			cand := &res.Candidates[i]
			if !cand.RuleMatched {
				continue
			}
			if !ptsub.CandidateMatchesSubscriptionMeta(*cand, sub) {
				continue
			}
			evalText := strings.TrimSpace(cand.Title + " " + cand.Subtitle)
			if hasQuality {
				if !subscription.WashCandidateQualifiesForLibrary(evalText, libQuality, minHeight, maxPresentHeight, targetQuality) {
					continue
				}
			} else {
				if !subscription.WashCandidateQualifiesWithMax(evalText, minHeight, maxPresentHeight, targetQuality) {
					continue
				}
			}
			if sub.MediaType == "tv" && sub.Season > 0 {
				cov := resources.ParseEpisodeCoverage(evalText, sub.Season)
				if cov.HasOtherSeasonOnly {
					continue
				}
				if cand.Episode > 0 || cov.IsPartialIndicator || (len(cov.Episodes) == 1 && !cov.IsFullSeason) {
					continue
				}
				candHeight := resources.ParseResolutionHeight(evalText)
				if tvInv != nil && !(hasQuality && subscription.AllowDual1080pSlotBackfill(targetQuality, libQuality, candHeight)) &&
					resources.WouldDowngradePresentEpisodes(cov, candHeight, tvInv.Present, tvInv.Heights) {
					continue
				}
			}
			qualified = append(qualified, cand)
		}
		sort.SliceStable(qualified, func(i, j int) bool {
			ti := subscription.WashQualityTier(strings.TrimSpace(qualified[i].Title + " " + qualified[i].Subtitle))
			tj := subscription.WashQualityTier(strings.TrimSpace(qualified[j].Title + " " + qualified[j].Subtitle))
			return ti > tj
		})
		if len(qualified) == 0 {
			return subscription.WashChannelOutcome{
				Matched: false,
				Message: "PT 未找到高于当前画质的候选种子",
			}, nil
		}
		if dryRun {
			first := qualified[0]
			return subscription.WashChannelOutcome{
				Matched:        true,
				WouldWash:      true,
				Provider:       firstNonEmptyStr(first.SiteName, "PT"),
				CandidateTitle: first.Title,
				Message:        fmt.Sprintf("预演命中 PT 洗版候选 (%s)", firstNonEmptyStr(first.SiteName, "PT")),
			}, nil
		}

		subID := sub.ID
		dryFalse := false
		var lastDup *subscription.WashChannelOutcome
		for _, cand := range qualified {
			pushRes, err := ptSvc.PushCandidate(ctx, ptsub.PushRequest{
				SiteID:         cand.SiteID,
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
				RuleScore:      cand.RuleScore,
				DryRun:         &dryFalse,
				AllowUpgrade:   true,
			})
			if err != nil {
				return subscription.WashChannelOutcome{}, err
			}
			if pushRes == nil {
				return subscription.WashChannelOutcome{}, fmt.Errorf("PT 推送未返回结果")
			}
			switch pushRes.Status {
			case ptsub.StatusPushed:
				return subscription.WashChannelOutcome{
					Matched:        true,
					Washed:         true,
					Provider:       firstNonEmptyStr(cand.SiteName, "PT"),
					CandidateTitle: cand.Title,
					Message:        firstNonEmptyStr(pushRes.Message, "已推送 PT 洗版种子至下载器"),
				}, nil
			case ptsub.StatusSkippedDuplicate:
				dupOutcome := subscription.WashChannelOutcome{
					Skipped:        true,
					Provider:       firstNonEmptyStr(cand.SiteName, "PT"),
					CandidateTitle: cand.Title,
					Message:        firstNonEmptyStr(pushRes.Message, "该 PT 种子已推送过，已跳过"),
				}
				lastDup = &dupOutcome
				continue
			default:
				return subscription.WashChannelOutcome{}, fmt.Errorf("%s", firstNonEmptyStr(pushRes.Message, "PT 洗版推送失败"))
			}
		}
		if lastDup != nil {
			return *lastDup, nil
		}
		return subscription.WashChannelOutcome{
			Matched: false,
			Message: "PT 未找到高于当前画质的候选种子",
		}, nil
	}
}
