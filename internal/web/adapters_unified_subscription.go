package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

func NewUnifiedResourcePipeline(router *resources.MultiSourceRouter, hub *resourcehub.Service, pluginsSvc *plugins.Service, librarySvc *library.Service, db *sql.DB) subscription.UnifiedResourcePipeline {
	p := unifiedSubscriptionAdapter{router: router, hub: hub, plugins: pluginsSvc, library: librarySvc, db: db}
	return subscription.UnifiedResourcePipeline{Search: p.search, Transfer: p.transfer}
}

func NewGapResourcePipeline(router *resources.MultiSourceRouter, hub *resourcehub.Service, pluginsSvc *plugins.Service, librarySvc *library.Service, db *sql.DB) library.GapResourcePipeline {
	p := unifiedSubscriptionAdapter{router: router, hub: hub, plugins: pluginsSvc, library: librarySvc, db: db}
	return library.GapResourcePipeline{
		Sources: func(ctx context.Context) ([]string, error) {
			sources, err := p.hub.ListSources(ctx)
			var keys []string
			for _, src := range sources {
				if src.Enabled {
					keys = append(keys, src.Key)
				}
			}
			return keys, err
		},
		Search: func(ctx context.Context, q resources.Query, provider string) ([]map[string]any, resources.Code) {
			src, err := p.enabledSource(ctx, provider)
			if err != nil {
				return nil, resourceSourceReason(err)
			}
			if provider == resources.HHKan {
				return p.searchHHKanGap(ctx, q)
			}
			return p.searchSource(ctx, src, q)
		},
		Coverage: p.gapCoverage,
		Transfer: p.transferGap,
	}
}

func resourceSourceReason(err error) resources.Code {
	if errors.Is(err, resources.ErrTransferNotStarted) {
		return resources.Disabled
	}
	return resources.Reason(err)
}

func (p unifiedSubscriptionAdapter) searchHHKanGap(ctx context.Context, q resources.Query) ([]map[string]any, resources.Code) {
	search, err := p.plugins.HHKanGapSource(ctx)
	if err != nil {
		return nil, resources.Reason(err)
	}
	if search == nil {
		return nil, resources.Disabled
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	query := resources.HHKanGapQuery{Title: q.Title, Year: q.Year, Season: q.Season}
	catalog, err := search(ctx, query)
	if err != nil && len(catalog.Releases) == 0 {
		return nil, resources.Reason(err)
	}
	slices.SortStableFunc(catalog.Releases, func(a, b resources.HHKanGapRelease) int { return len(a.Episodes) - len(b.Episodes) })
	var rows []map[string]any
	probes := 0
	for _, release := range catalog.Releases {
		isPack := len(release.Episodes) > 1
		if release.Resolve == nil || release.Season != q.Season || len(release.Episodes) == 0 ||
			isPack && !catalog.AllowPack ||
			slices.ContainsFunc(release.Episodes, func(ep int) bool { return !slices.Contains(q.Episodes, ep) }) {
			continue
		}
		if p.hhkanReleaseMarked(ctx, q.SeriesID, q.Season, release.MagnetID, isPack) {
			continue
		}
		if probes >= catalog.ProbeMax {
			break
		}
		probes++
		name, link, detailErr := release.Resolve(ctx)
		if detailErr != nil {
			err = detailErr
			continue
		}
		if resources.HHKanOfflineKey(link) == "" || name != "" && !release.MatchesDetail(query, name) || !release.MatchesLinkName(query, link) {
			continue
		}
		rows = append(rows, map[string]any{"provider": resources.HHKan, "slug": resources.HHKanOfflineKey(link),
			"title": firstNonEmptyStr(name, q.Title), "magnet": link, "magnet_id": release.MagnetID, "episode_numbers": release.Episodes})
	}
	if err != nil && len(rows) == 0 {
		return nil, resources.Reason(err)
	}
	return rows, ""
}

func (p unifiedSubscriptionAdapter) hhkanReleaseMarked(ctx context.Context, seriesID string, season int, magnetID string, isPack bool) bool {
	if p.db == nil {
		return false
	}
	if strings.TrimSpace(magnetID) != "" {
		var cnt int
		if err := p.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_transfer_marks WHERE resource_key = ? AND status != 'failed'`, "hhkan:mid:"+strings.TrimSpace(magnetID)).Scan(&cnt); err == nil && cnt > 0 {
			return true
		}
	}
	if isPack && strings.TrimSpace(seriesID) != "" && season > 0 {
		var cnt int
		if err := p.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_hhkan_submissions WHERE series_id = ? AND season_number = ? AND is_pack = 1`, strings.TrimSpace(seriesID), season).Scan(&cnt); err == nil && cnt > 0 {
			return true
		}
	}
	return false
}

func (p unifiedSubscriptionAdapter) gapCoverage(q resources.Query, provider string, row map[string]any) ([]int, bool) {
	c := subscription.CandidateFromResource(row)
	if c.Slug == "" || q.Season <= 0 {
		return nil, false
	}
	switch provider {
	case resources.Aiying:
		actual, ok := p.plugins.AiyingCandidate(c.Slug)
		if !ok || actual.Season != q.Season {
			return nil, false
		}
		episodes := actual.Episodes
		if len(episodes) == 0 && actual.Through > 0 && actual.Kind != "ed2k" {
			episodes = slices.DeleteFunc(slices.Clone(q.Episodes), func(ep int) bool { return ep > actual.Through })
			return episodes, len(episodes) > 0
		}
		return episodes, actual.Kind != "ed2k" || allGapEpisodes(episodes, q.Episodes)
	case resources.HDHive:
		return community.HDHiveGapCoverage(q, row)
	case resources.HHKan:
		episodes, _ := row["episode_numbers"].([]int)
		return episodes, allGapEpisodes(episodes, q.Episodes)
	}
	if year, _ := strconv.Atoi(strVal(row["year"])); year > 0 && q.Year > 0 && q.Year != year {
		return nil, false
	}
	coverage := resources.ParseEpisodeCoverage(c.Title+" "+c.Remark, q.Season)
	if coverage.HasOtherSeasonOnly {
		return nil, false
	}
	if c.Magnet != "" {
		return coverage.Episodes, allGapEpisodes(coverage.Episodes, q.Episodes)
	}
	return coverage.Episodes, len(coverage.Episodes) > 0 || coverage.IsFullSeason
}

func allGapEpisodes(episodes, missing []int) bool {
	return len(episodes) > 0 && !slices.ContainsFunc(episodes, func(ep int) bool { return !slices.Contains(missing, ep) })
}

func (p unifiedSubscriptionAdapter) transferGap(ctx context.Context, q resources.Query, provider string, row map[string]any, episodes []int) (map[string]any, error) {
	c := subscription.CandidateFromResource(row)
	c.Provider, c.Episodes = provider, episodes
	out, err := p.transfer(ctx, subscription.TransferRequest{GapSeriesID: q.SeriesID, Automatic: true, Candidate: c,
		Subscription: subscription.ContentSubscription{TMDBID: int64(q.TMDBID), Title: q.Title, Year: q.Year,
			MediaType: "tv", Season: q.Season, SourceTag: "gap_autofill"}})
	if err != nil {
		return nil, err
	}
	return map[string]any{"transferred": out.Success && !out.DryRun, "dry_run": out.DryRun}, nil
}

type unifiedSubscriptionAdapter struct {
	router  *resources.MultiSourceRouter
	hub     *resourcehub.Service
	plugins *plugins.Service
	library *library.Service
	db      *sql.DB
}

func (p unifiedSubscriptionAdapter) search(ctx context.Context, q resources.Query) resources.Result {
	result := resources.Result{Reasons: make(map[string]resources.Code)}
	sources, err := p.hub.ListSources(ctx)
	if err != nil {
		result.AttemptedProviders = []string{"sources"}
		result.Reasons["sources"] = resources.Failed
		return result
	}
	type attemptedSource struct {
		source resourcehub.SourceSettings
		rows   []map[string]any
		reason resources.Code
	}
	var attempts []*attemptedSource
	for _, source := range sources {
		if !source.Enabled || len(q.Providers) > 0 && !slices.Contains(q.Providers, source.Key) {
			continue
		}
		attempts = append(attempts, &attemptedSource{source: source})
	}
	var group sync.WaitGroup
	limit := make(chan struct{}, 4)
	for _, attempt := range attempts {
		group.Add(1)
		go func(a *attemptedSource) {
			defer group.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
			case <-ctx.Done():
				a.reason = resources.Timeout
				return
			}
			a.rows, a.reason = p.searchSource(ctx, a.source, q)
		}(attempt)
	}
	group.Wait()
	for _, attempt := range attempts {
		source := attempt.source
		result.AttemptedProviders = append(result.AttemptedProviders, source.Key)
		result.Items = append(result.Items, attempt.rows...)
		if attempt.reason != "" {
			result.Reasons[source.Key] = attempt.reason
		}
	}
	return result
}

func (p unifiedSubscriptionAdapter) searchSource(ctx context.Context, source resourcehub.SourceSettings, q resources.Query) ([]map[string]any, resources.Code) {
	attempt, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if !source.Legacy {
		return p.searchSite(attempt, source, q)
	}
	if source.Key == resources.HDHive {
		q.MaxUnlockPoints = &source.MaxCredit
	}
	res := p.router.SearchProvider(attempt, q, source.Key)
	return res.Items, res.Reasons[source.Key]
}

func (p unifiedSubscriptionAdapter) searchSite(ctx context.Context, src resourcehub.SourceSettings, q resources.Query) ([]map[string]any, resources.Code) {
	search, err := p.hub.Search(ctx, resourcehub.SearchQuery{
		Keyword: q.Title, TMDBID: int64(q.TMDBID), MediaType: q.MediaType, Year: q.Year, Season: q.Season,
		Limit: q.Limit, Verify115: true, Providers: []string{src.Key},
	})
	if err != nil {
		return nil, resources.Reason(err)
	}
	var rows []map[string]any
	var reason resources.Code
	for _, c := range search.Candidates {
		if !c.Transferable && !c.Locked {
			continue
		}
		if c.Locked && (src.MaxCredit <= 0 || c.CreditCost < 0 || c.CreditCost > src.MaxCredit) {
			reason = resources.PointsExceeded
			continue
		}
		offline := firstNonEmptyStr(c.Magnet, c.ED2K)
		share := c.ShareURL
		switch c.LinkType {
		case "115":
			share = firstNonEmptyStr(share, c.URL)
		case "magnet", "ed2k":
			offline = firstNonEmptyStr(offline, c.URL)
		}
		rows = append(rows, map[string]any{
			"provider": src.Key, "slug": src.Key + ":" + c.ID, "title": c.Title, "remark": c.Filename,
			"year": c.Year,
			"share_url": share, "magnet": offline, "passcode": c.Passcode, "pan_type": c.LinkType,
			"size_gb": c.SizeGB, "share_size": c.SizeText, "locked": c.Locked, "is_unlocked": !c.Locked,
			"unlock_meta": c.UnlockMeta, "unlock_points": c.CreditCost, "detail_url": c.DetailURL,
			"check_115_status": c.Check115Status, "check_115_message": c.Check115Message,
		})
		if q.Limit > 0 && len(rows) >= q.Limit {
			break
		}
	}
	if len(rows) > 0 {
		return rows, ""
	}
	if reason != "" {
		return nil, reason
	}
	if len(search.ProviderStatuses) > 0 && search.ProviderStatuses[0].Status != "ok" {
		return nil, resources.Code(search.ProviderStatuses[0].Status)
	}
	return nil, resources.NoMatch
}

func (p unifiedSubscriptionAdapter) transfer(ctx context.Context, req subscription.TransferRequest) (*subscription.TransferOutcome, error) {
	ctx = cloud115.WithTransferSource(ctx, "subscription_center")
	if req.Subscription.SourceTag == "request" {
		ctx = cloud115.WithTransferSource(ctx, "subscription_request")
	}
	if req.GapSeriesID != "" {
		ctx = cloud115.WithTransferSource(ctx, "gap_autofill")
	}
	c := req.Candidate
	sub := req.Subscription
	src := resourcehub.SourceSettings{Key: c.Provider}
	var err error
	if !req.ProviderConsole {
		src, err = p.enabledSource(ctx, c.Provider)
		if err != nil {
			return nil, err
		}
	}
	if req.DryRun || p.plugins.IsCloud115DryRun(ctx) {
		return &subscription.TransferOutcome{Triggered: true, Success: true, DryRun: true, Provider: c.Provider, Candidate: c.Title, TargetPath: req.TargetPath, Message: "模拟执行"}, nil
	}
	strictGap := req.Automatic && sub.SourceTag == "gap_autofill" && sub.MediaType == "tv"
	if c.Locked && c.Provider != resources.HDHive && (src.MaxCredit <= 0 || c.UnlockPoints < 0 || c.UnlockPoints > src.MaxCredit) {
		return nil, resources.PointsExceeded
	}
	if req.Automatic && (c.Provider == resources.HHKan || c.ProviderData["resource_kind"] == "ed2k") &&
		p.plugins.IsAutomaticSourceOfflineDryRun(ctx, c.Provider) {
		return nil, fmt.Errorf("%w: 资源源的自动离线设置为模拟执行", resources.ErrTransferNotStarted)
	}
	share, offline, passcode := c.ShareURL, c.Magnet, c.Passcode
	if c.Provider == resources.Aiying {
		actual, ok := p.plugins.AiyingCandidate(c.Slug)
		if !ok {
			return nil, fmt.Errorf("%w: 爱影候选已过期", resources.ErrTransferNotStarted)
		}
		if actual.Kind == "ed2k" {
			offline = actual.URL
		} else {
			share, passcode = actual.URL, actual.Password
		}
	}
	if c.Provider == resources.HHKan && offline == "" && c.MagnetID != "" {
		resolve := NewHHKanMagnetByIDResolver(p.plugins)
		offline, err = resolve(ctx, c.MagnetID)
		if err != nil {
			return nil, fmt.Errorf("%w: 无法读取好好看离线链接", resources.ErrTransferNotStarted)
		}
	}
	if c.Provider == resources.HDHive && resources.TG115ShareCode(share) == "" {
		share = ""
	}
	if req.Automatic && sub.MediaType == "tv" && isQuarkCandidate(c.PanType, share) {
		return nil, fmt.Errorf("%w: 夸克桥接暂不支持按缺集自动筛选文件", resources.ErrTransferNotStarted)
	}
	if strictGap && (sub.Season <= 0 || len(c.Episodes) == 0) {
		return nil, resources.ErrTransferNotStarted
	}
	if strictGap && c.Provider != resources.HDHive && share != "" && !p.validShare(ctx, share, passcode) {
		return nil, fmt.Errorf("%w: 115 分享暂未确认有效", resources.ErrTransferNotStarted)
	}
	key, aliases := subscriptionResourceKeys(c, share, offline, sub.Season)
	if key == "" {
		return nil, fmt.Errorf("%w: 未找到可用 115 分享或离线链接", resources.ErrTransferNotStarted)
	}
	mark := library.GapTransferMark{ResourceKey: key, ResourceTitle: c.Title, SeriesID: req.GapSeriesID, SeriesName: sub.Title,
		SeasonNumber: sub.Season, EpisodeNumbers: c.Episodes}
	var result map[string]any
	targetPath := req.TargetPath
	err = p.library.WithSubscriptionTransfer(ctx, mark, sub.TMDBID, aliases, func(ctx context.Context, reserveResolved func(string, []string) error) (bool, bool, error) {
		resolveTarget := func(ctx context.Context) (string, error) {
			cid, path, err := p.target(ctx, sub, offline != "")
			if err != nil {
				return "", fmt.Errorf("%w: %v", resources.ErrTransferNotStarted, err)
			}
			targetPath = path
			return cid, nil
		}
		paid := false
		if c.Locked && c.Provider != resources.HDHive {
			unlocked, unlockErr := p.unlock(ctx, c, src.MaxCredit)
			if unlockErr != nil {
				return false, false, unlockErr
			}
			paid = true
			switch {
			case strings.HasPrefix(unlocked.URL, "magnet:"), strings.HasPrefix(unlocked.URL, "ed2k:"):
				offline = unlocked.URL
			default:
				share, passcode = firstNonEmptyStr(unlocked.ShareURL, unlocked.URL), unlocked.Passcode
				if !p.validShare(ctx, share, passcode) {
					return false, false, errors.New("资源已解锁，115 分享暂未确认有效")
				}
			}
			resolved := c
			resolved.Locked = false
			resolvedKey, resolvedAliases := subscriptionResourceKeys(resolved, share, offline, sub.Season)
			if resolvedKey == "" {
				return false, false, errors.New("资源已解锁，未返回可用的 115 或离线链接")
			}
			if err := reserveResolved(resolvedKey, resolvedAliases); err != nil {
				return false, false, err
			}
		}
		result, err = p.send(ctx, req, src, share, offline, passcode, resolveTarget)
		if err != nil {
			reason := resources.Reason(err)
			unsent := errors.Is(err, resources.ErrTransferNotStarted) || errors.Is(err, resources.ErrTransferRejected) ||
				errors.Is(err, cloud115.ErrOfflineRequestNotSent) || errors.Is(err, cloud115.ErrOfflineNotSubmitted) ||
				errors.Is(err, plugins.ErrPluginDisabled) || errors.Is(err, plugins.ErrDependencyNotConfigured) ||
				reason == resources.PointsExceeded || reason == resources.InsufficientPoints
			if unsent && !paid {
				return false, true, fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, err)
			}
			return false, false, errors.New("115 提交结果待核验")
		}
		if result["dry_run"] == true {
			return false, !paid, nil
		}
		if result["transferred"] != true && result["submitted"] != true {
			return false, false, errors.New("115 未返回明确提交回执")
		}
		return true, false, nil
	})
	if err != nil {
		return nil, err
	}
	targetCID, _ := result["target_cid"].(string)
	isDry, _ := result["dry_run"].(bool)
	details := make(map[string]any)
	for _, name := range []string{"matched_episodes", "selected_file_ids", "file_ids"} {
		if val := result[name]; val != nil {
			details[name] = val
		}
	}
	return &subscription.TransferOutcome{
		Triggered: true, Success: true, DryRun: isDry, Provider: c.Provider, Candidate: c.Title,
		TargetPath: targetPath, TargetCID: targetCID, Details: details, Message: "已提交 115，等待媒体库入库",
	}, nil
}

func (p unifiedSubscriptionAdapter) validShare(ctx context.Context, share, passcode string) bool {
	results := p.hub.Check115Links(ctx, []string{resourcehub.ShareURLFor115Check(share, passcode)})
	return len(results) == 1 && results[0].Status == "valid"
}

func (p unifiedSubscriptionAdapter) enabledSource(ctx context.Context, key string) (resourcehub.SourceSettings, error) {
	sources, err := p.hub.ListSources(ctx)
	if err != nil {
		return resourcehub.SourceSettings{}, err
	}
	for _, source := range sources {
		if source.Key == key && source.Enabled {
			return source, nil
		}
	}
	return resourcehub.SourceSettings{}, fmt.Errorf("%w: 资源源未启用", resources.ErrTransferNotStarted)
}

func subscriptionResourceKeys(c subscription.SearchCandidate, share, offline string, season int) (string, []string) {
	var aliases []string
	if c.Provider == resources.HDHive {
		aliases = append(aliases, fmt.Sprintf("autofill:hdhive:%x", sha256.Sum256([]byte(c.Slug))))
	}
	if c.Provider == resources.TGMonitor {
		code := resources.TG115ShareCode(share)
		for _, episode := range c.Episodes {
			identity := fmt.Sprintf("%s:%d:%d", code, season, episode)
			aliases = append(aliases, fmt.Sprintf("autofill:tg:%x", sha256.Sum256([]byte(identity))))
		}
	}
	if c.Provider == resources.HHKan && c.MagnetID != "" {
		aliases = append(aliases, "hhkan:mid:"+c.MagnetID)
	}
	if !strings.HasPrefix(c.Slug, "aiying:") {
		aliases = append(aliases, c.Slug)
	}
	if key := resources.HHKanOfflineKey(offline); key != "" {
		if strings.HasPrefix(key, "hhkan:ed2k:") {
			aliases = append(aliases, fmt.Sprintf("aiying:%x", sha256.Sum256([]byte("ed2k\x00"+strings.TrimPrefix(key, "hhkan:ed2k:")))))
		}
		return key, aliases
	}
	if code := resources.TG115ShareCode(share); code != "" {
		if _, rawCode, ok := strings.Cut(share, "/s/"); ok && rawCode != code {
			aliases = append(aliases, fmt.Sprintf("aiying:%x", sha256.Sum256([]byte("115\x00"+rawCode))))
		}
		// Match the existing Aiying identity (kind + NUL + share code).
		return fmt.Sprintf("aiying:%x", sha256.Sum256([]byte("115\x00"+code))), aliases
	}
	if c.Provider == resources.TGMonitor && share != "" && isQuarkCandidate(c.PanType, share) {
		return fmt.Sprintf("quark:%x", sha256.Sum256([]byte(shareDedupeKey("quark", share)))), aliases
	}
	if c.Provider == resources.HDHive {
		return aliases[0], aliases[1:]
	}
	if c.Locked && c.Slug != "" {
		return fmt.Sprintf("unlock:%s:%x", c.Provider, sha256.Sum256([]byte(c.Slug))), nil
	}
	return "", nil
}

func (p unifiedSubscriptionAdapter) target(ctx context.Context, sub subscription.ContentSubscription, offline bool) (string, string, error) {
	if path := strings.TrimSpace(sub.SaveDirOverride); path != "" {
		return p.plugins.ResolveCloud115PathCID(ctx, path)
	}
	isTV := strings.EqualFold(strings.TrimSpace(sub.MediaType), "tv")
	var gapCID, requestCID string
	if p.db != nil {
		var gapErr error
		if isTV {
			gapErr = p.db.QueryRowContext(ctx, "SELECT value FROM gap_config WHERE key = 'cloud115_target_cid'").Scan(&gapCID)
		}
		requestErr := p.db.QueryRowContext(ctx, "SELECT COALESCE(json_extract(config, '$.target_cid'), '') FROM request_auto_settings WHERE id = 1").Scan(&requestCID)
		for _, err := range []error{gapErr, requestErr} {
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", "", err
			}
		}
	}
	gapCID, requestCID = strings.TrimSpace(gapCID), strings.TrimSpace(requestCID)
	if gapCID == "0" {
		gapCID = ""
	}
	if requestCID == "0" {
		requestCID = ""
	}
	cid := firstNonEmptyStr(gapCID, requestCID)
	fromGapCID := gapCID != ""
	if sub.SourceTag == "request" {
		cid = firstNonEmptyStr(requestCID, gapCID)
		fromGapCID = requestCID == "" && gapCID != ""
	}
	var path string
	if cid != "" && cid != "0" {
		if _, err := strconv.ParseUint(cid, 10, 64); err != nil {
			return "", "", errors.New("配置的 115 转存目录 CID 无效")
		}
		path = "115 CID " + cid
	} else {
		var err error
		cid, path, err = p.plugins.Cloud115CallbackTarget(ctx, offline)
		if err != nil || cid == "" || cid == "0" {
			cid, path, err = p.plugins.Cloud115CallbackTarget(ctx, false)
		}
		if err != nil || cid == "" || cid == "0" {
			return "", "", errors.New("未配置有效的 115 转存目录")
		}
		path = firstNonEmptyStr(path, "115 CID "+cid)
	}
	if !fromGapCID {
		if categoryCID, name := p.plugins.ResolveCloud115CategoryCID(ctx, cid, sub.MediaType); name != "" {
			cid = categoryCID
			path = path + " / " + name
		}
	}
	if sub.TMDBID > 0 && strings.TrimSpace(sub.Title) != "" {
		year := ""
		if sub.Year > 0 {
			year = strconv.Itoa(sub.Year)
		}
		if tmdbCID, folder := p.plugins.ResolveCloud115TMDBFolderCID(ctx, cid, sub.Title, year, sub.TMDBID); folder != "" {
			cid = tmdbCID
			path = path + " / " + folder
		}
	}
	return cid, path, nil
}

func (p unifiedSubscriptionAdapter) unlock(ctx context.Context, c subscription.SearchCandidate, cap int) (*resourcehub.UnlockResult, error) {
	payload, err := json.Marshal(c.UnlockMeta)
	if err != nil {
		return nil, err
	}
	var req resourcehub.UnlockRequest
	_ = json.Unmarshal(payload, &req)
	detail, _ := c.ProviderData["detail_url"].(string)
	req.DetailURL = firstNonEmptyStr(req.DetailURL, detail)
	req.ExpectedCost, req.MaxCredit, req.Meta = c.UnlockPoints, cap, c.UnlockMeta
	unlocked, err := p.hub.UnlockCandidate(ctx, c.Provider, req)
	if err != nil || unlocked == nil || !unlocked.OK || unlocked.OutcomeUnknown {
		return nil, errors.New("资源站解锁未确认，保留去重记录")
	}
	return unlocked, nil
}

func (p unifiedSubscriptionAdapter) send(ctx context.Context, req subscription.TransferRequest, src resourcehub.SourceSettings, share, offline, passcode string, resolveTarget func(context.Context) (string, error)) (map[string]any, error) {
	c, sub := req.Candidate, req.Subscription
	strictGap := req.Automatic && sub.SourceTag == "gap_autofill" && sub.MediaType == "tv"
	if offline != "" {
		if resources.HHKanOfflineKey(offline) == "" {
			return nil, resources.ErrTransferNotStarted
		}
		cid, err := resolveTarget(ctx)
		if err != nil {
			return nil, err
		}
		return p.plugins.TransferCloud115Offline(ctx, plugins.Cloud115OfflineRequest{URL: offline, TargetCID: cid})
	}
	if share != "" && !(strictGap && c.Provider == resources.HDHive) {
		if c.Provider == resources.TGMonitor && isQuarkCandidate(c.PanType, share) {
			cid, err := resolveTarget(ctx)
			if err != nil {
				return nil, err
			}
			return NewTGShareTransferer(p.plugins)(ctx, share, passcode, cid, sub.MediaType, sub.Title, req.DryRun)
		}
		rebuild := false
		shareReq := plugins.Cloud115TransferRequest{ShareURL: share, Passcode: passcode, MediaType: sub.MediaType,
			RebuildSTRM: &rebuild, ResolveTarget: resolveTarget, RequireTargetEpisodes: strictGap}
		if req.Automatic && sub.MediaType == "tv" {
			shareReq.TargetSeason, shareReq.TargetEpisodes = sub.Season, c.Episodes
		}
		return p.plugins.TransferCloud115Link(ctx, shareReq)
	}
	if c.Provider == resources.HDHive {
		row := make(map[string]any, len(c.ProviderData)+9)
		for k, v := range c.ProviderData {
			row[k] = v
		}
		year := ""
		if sub.Year > 0 {
			year = strconv.Itoa(sub.Year)
		}
		row["slug"], row["title"], row["media_title"] = c.Slug, c.Title, sub.Title
		row["media_type"], row["tmdb_id"], row["year"] = sub.MediaType, sub.TMDBID, year
		row["target_season"], row["target_episodes"] = sub.Season, c.Episodes
		if c.IsUnlocked {
			row["is_unlocked"] = true
		}
		if _, hasPoints := row["unlock_points"]; !hasPoints && c.UnlockPoints > 0 {
			row["unlock_points"] = c.UnlockPoints
		}
		if strictGap {
			if share != "" {
				row["share_url"], row["access_code"] = share, passcode
			}
			return p.plugins.TransferHDHiveSubscriptionTo(ctx, row, src.MaxCredit, resolveTarget)
		}
		cid, err := resolveTarget(ctx)
		if err != nil {
			return nil, err
		}
		return p.plugins.TransferHDHiveSubscription(ctx, row, cid, src.MaxCredit, req.Automatic)
	}
	return nil, resources.ErrTransferNotStarted
}

func NewSubscriptionSeasonInventory(tv *TMDBSeasonCounterAdapter, embyClient *emby.HTTPClient) func(context.Context, int64, int) (subscription.SeasonInventory, error) {
	return func(ctx context.Context, tmdbID int64, season int) (subscription.SeasonInventory, error) {
		if embyClient == nil || !embyClient.Configured() {
			return subscription.SeasonInventory{}, emby.ErrNotConfigured
		}
		if tv == nil || tv.client == nil || !tv.client.Configured() {
			return subscription.SeasonInventory{}, tmdb.ErrNotConfigured
		}
		heights, err := embyClient.PresentSeasonEpisodeHeights(ctx, tmdbID, season)
		if err != nil {
			return subscription.SeasonInventory{}, err
		}
		progress, err := tv.tvSeasonProgress(ctx, tmdbID, season, true)
		if err != nil {
			return subscription.SeasonInventory{}, err
		}
		if progress == nil {
			return subscription.SeasonInventory{}, errors.New("TMDB 未返回剧集进度")
		}
		out := subscription.SeasonInventory{Heights: heights, Aired: progress.AiredEpisodes, Total: progress.TotalEpisodes,
			Ended: progress.IsEnded && !progress.HasFutureEpisodes}
		for episode := range heights {
			out.Present = append(out.Present, episode)
		}
		return out, nil
	}
}
