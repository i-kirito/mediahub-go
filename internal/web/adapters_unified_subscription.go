package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resourcehub"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/hhkan"
	"mediahub-go/internal/gateway/tmdb"
)

// UnifiedManualTransferRequest aliases library.UnifiedManualTransferRequest so
// manual transfers from /requests_admin, /gaps, and /refine share one contract.
type UnifiedManualTransferRequest = library.UnifiedManualTransferRequest

func dynamicSourceTimeout(key string) time.Duration {
	switch key {
	case resources.HDHive:
		return 45 * time.Second
	case resources.HHKan:
		return 35 * time.Second
	case resources.TGMonitor:
		return 10 * time.Second
	default:
		return 25 * time.Second
	}
}

func legacySearcherForRouter(r *resources.MultiSourceRouter, key string) resources.Searcher {
	if r == nil {
		return nil
	}
	switch key {
	case resources.HDHive:
		return r.HDHive
	case resources.Aiying:
		return r.Aiying
	case resources.HHKan:
		return r.HHKan
	case resources.TGMonitor:
		return r.TG
	default:
		return nil
	}
}

// NewDynamicMultiSourceSearchAll builds the subscription-center-backed concurrent
// SearchAll dispatcher for MultiSourceRouter. When q.Providers is empty, strictly
// enabled sources from resourcehub.ListSources(ctx) are queried in priority order
// so disabled sources never appear as noise.
func NewDynamicMultiSourceSearchAll(
	router *resources.MultiSourceRouter,
	hub *resourcehub.Service,
	pluginsSvc *plugins.Service,
	librarySvc *library.Service,
	db *sql.DB,
) func(context.Context, resources.Query) resources.Result {
	p := unifiedSubscriptionAdapter{router: router, hub: hub, plugins: pluginsSvc, library: librarySvc, db: db}
	return func(ctx context.Context, q resources.Query) resources.Result {
		if hub == nil {
			if router == nil {
				return resources.Result{
					Items:              []map[string]any{},
					AttemptedProviders: []string{},
					ProviderLabels:     map[string]string{},
					ProviderCounts:     map[string]int{},
					Reasons:            map[string]resources.Code{},
				}
			}
			fallback := *router
			fallback.DynamicSearchAll = nil
			return fallback.SearchAll(ctx, q)
		}

		sources, err := hub.ListSources(ctx)
		if err != nil {
			return resources.Result{
				Items:              []map[string]any{},
				AttemptedProviders: []string{"sources"},
				ProviderLabels:     map[string]string{"sources": "资源源总控"},
				ProviderCounts:     map[string]int{"sources": 0},
				Reasons:            map[string]resources.Code{"sources": resources.Failed},
			}
		}

		type sourcePlan struct {
			key      string
			label    string
			src      resourcehub.SourceSettings
			enabled  bool
			found    bool
			items    []map[string]any
			hdRows   []map[string]any
			reason   resources.Code
		}

		byKey := make(map[string]resourcehub.SourceSettings, len(sources))
		for _, s := range sources {
			byKey[s.Key] = s
		}

		var plans []*sourcePlan
		if len(q.Providers) == 0 {
			for _, src := range sources {
				if !src.Enabled {
					continue
				}
				plans = append(plans, &sourcePlan{
					key:     src.Key,
					label:   firstNonEmptyStr(src.Name, src.Key),
					src:     src,
					enabled: true,
					found:   true,
				})
			}
		} else {
			seen := make(map[string]struct{}, len(q.Providers))
			for _, raw := range q.Providers {
				key := strings.ToLower(strings.TrimSpace(raw))
				if key == "" {
					continue
				}
				if key == "tg" {
					key = resources.TGMonitor
				}
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				if src, ok := byKey[key]; ok {
					plans = append(plans, &sourcePlan{
						key:     src.Key,
						label:   firstNonEmptyStr(src.Name, src.Key),
						src:     src,
						enabled: src.Enabled,
						found:   true,
					})
				} else {
					plans = append(plans, &sourcePlan{
						key:     key,
						label:   key,
						enabled: false,
						found:   false,
					})
				}
			}
		}

		out := resources.Result{
			Items:              []map[string]any{},
			AttemptedProviders: make([]string, 0, len(plans)),
			ProviderLabels:     make(map[string]string, len(plans)),
			ProviderCounts:     make(map[string]int, len(plans)),
			Reasons:            make(map[string]resources.Code, len(plans)),
		}
		if len(plans) == 0 {
			return out
		}

		sem := make(chan struct{}, 6)
		var wg sync.WaitGroup
		for _, plan := range plans {
			if !plan.found || !plan.enabled {
				plan.reason = resources.Disabled
				continue
			}
			wg.Add(1)
			go func(pl *sourcePlan) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					pl.reason = resources.Timeout
					return
				}

				timeout := dynamicSourceTimeout(pl.key)
				pCtx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()

				pq := q
				if pl.key == resources.HDHive && pq.Automatic && pq.MaxUnlockPoints == nil {
					pq.MaxUnlockPoints = p.resolveHDHiveMaxUnlockPoints(pCtx, pl.src)
				}

				if !pl.src.Legacy {
					rows, reason := p.searchSite(pCtx, pl.src, pq)
					if len(rows) > 0 {
						pl.items = rows
					}
					if reason != "" {
						pl.reason = reason
					}
					return
				}

				fn := legacySearcherForRouter(router, pl.key)
				if fn == nil {
					pl.reason = resources.Disabled
					return
				}
				rows, sErr := fn(pCtx, pq)
				if sErr != nil {
					pl.reason = resources.Reason(sErr)
					return
				}
				if pl.key == resources.HDHive {
					pl.hdRows = rows
					if router != nil && router.AcceptHDHive != nil {
						filtered := make([]map[string]any, 0, len(rows))
						for _, row := range rows {
							if router.AcceptHDHive(pq, row) {
								filtered = append(filtered, row)
							}
						}
						rows = filtered
					}
				}
				if pq.Limit > 0 && len(rows) > pq.Limit {
					rows = rows[:pq.Limit]
				}
				if len(rows) == 0 {
					pl.reason = resources.NoMatch
					return
				}
				tagged := make([]map[string]any, 0, len(rows))
				for _, row := range rows {
					item := make(map[string]any, len(row)+4)
					for k, v := range row {
						item[k] = v
					}
					item["provider"] = pl.key
					item["provider_label"] = pl.label
					item["matched_provider"] = pl.key
					item["fallback_used"] = false
					tagged = append(tagged, item)
				}
				pl.items = tagged
			}(plan)
		}
		wg.Wait()

		for _, pl := range plans {
			out.AttemptedProviders = append(out.AttemptedProviders, pl.key)
			out.ProviderLabels[pl.key] = pl.label
			out.ProviderCounts[pl.key] = len(pl.items)
			if pl.key == resources.HDHive && len(pl.hdRows) > 0 {
				out.HDHiveRows = pl.hdRows
			}
			if pl.reason != "" {
				out.Reasons[pl.key] = pl.reason
			}
			if len(pl.items) > 0 {
				if out.MatchedProvider == "" {
					out.MatchedProvider = pl.key
				}
				out.Items = append(out.Items, pl.items...)
			}
		}
		return out
	}
}

// NewUnifiedManualTransferer builds the shared manual transfer entry point for
// all resourcehub site sources across /requests_admin, /gaps, and /refine.
func NewUnifiedManualTransferer(
	router *resources.MultiSourceRouter,
	hub *resourcehub.Service,
	pluginsSvc *plugins.Service,
	librarySvc *library.Service,
	db *sql.DB,
) func(context.Context, UnifiedManualTransferRequest) (map[string]any, error) {
	p := unifiedSubscriptionAdapter{router: router, hub: hub, plugins: pluginsSvc, library: librarySvc, db: db}
	return p.TransferUnifiedManual
}

// TransferUnifiedManual executes a compliant manual unlock/115 transfer/offline
// submission for any enabled resourcehub source, reusing unifiedSubscriptionAdapter.transfer
// safeguards (max_credit, SSRF protection, secret redaction, exact_target_cid, dry_run, idempotency).
func (p unifiedSubscriptionAdapter) TransferUnifiedManual(ctx context.Context, req UnifiedManualTransferRequest) (map[string]any, error) {
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	if provider == "" {
		return nil, fmt.Errorf("%w: 缺少资源源标识", resources.ErrTransferNotStarted)
	}
	if p.hub == nil || p.plugins == nil || p.library == nil {
		return nil, errors.New("多源统一转存依赖未初始化")
	}
	src, err := p.enabledSource(ctx, provider)
	if err != nil {
		return nil, err
	}
	providerLabel := firstNonEmptyStr(src.Name, provider)
	slug := strings.TrimSpace(req.Slug)
	if slug == "" {
		slug = provider + ":" + firstNonEmptyStr(req.ShareURL, req.Magnet, req.DetailURL, req.Title)
	}
	title := firstNonEmptyStr(req.Title, slug)
	mediaType := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mediaType == "" {
		if req.Season > 0 {
			mediaType = "tv"
		} else {
			mediaType = "movie"
		}
	}
	cand := subscription.SearchCandidate{
		Provider:     provider,
		Slug:         slug,
		Title:        title,
		ShareURL:     strings.TrimSpace(req.ShareURL),
		Passcode:     strings.TrimSpace(req.Passcode),
		Magnet:       strings.TrimSpace(req.Magnet),
		MagnetID:     strings.TrimSpace(req.MagnetID),
		PanType:      strings.TrimSpace(req.PanType),
		Locked:       req.Locked,
		IsUnlocked:   !req.Locked,
		UnlockPoints: req.UnlockPoints,
		UnlockMeta:   req.UnlockMeta,
		Episodes:     req.Episodes,
		ProviderData: map[string]any{
			"detail_url": strings.TrimSpace(req.DetailURL),
		},
	}
	sub := subscription.ContentSubscription{
		TMDBID:    req.TMDBID,
		Title:     title,
		Year:      req.Year,
		MediaType: mediaType,
		Season:    req.Season,
		SourceTag: firstNonEmptyStr(req.SourceTag, "manual"),
	}
	targetCID := strings.TrimSpace(req.TargetCID)
	if req.ExactTargetCID && targetCID != "" {
		sub.SaveDirOverride = targetCID
	}
	rebuildSTRM := !req.SkipSTRMRebuild && strings.EqualFold(req.SourceTag, "refiner")
	outcome, err := p.transferWithOptions(ctx, subscription.TransferRequest{
		Subscription: sub,
		Candidate:    cand,
		DryRun:       req.DryRun,
		Automatic:    false,
	}, targetCID, req.ExactTargetCID, rebuildSTRM)
	if err != nil {
		return nil, err
	}
	statusText := "transferred"
	if outcome.DryRun {
		statusText = "dry_run"
	}
	msg := firstNonEmptyStr(outcome.Message, fmt.Sprintf("%s资源已提交 115，等待媒体库入库", providerLabel))
	return map[string]any{
		"status":         "success",
		"provider":       provider,
		"provider_label": providerLabel,
		"transferred":    outcome.Success && !outcome.DryRun,
		"dry_run":        outcome.DryRun,
		"target_cid":     outcome.TargetCID,
		"target_path":    outcome.TargetPath,
		"message":        msg,
		"data": map[string]any{
			"status":      statusText,
			"provider":    provider,
			"target_cid":  outcome.TargetCID,
			"target_path": outcome.TargetPath,
			"details":     outcome.Details,
		},
	}, nil
}

// NewUnifiedAutoDispatchFallback builds an optional fallback handler for
// community.AutoDispatchDeps.SearchAndTransferUnified so request auto-dispatch
// can also search enabled resourcehub site sources when legacy sources miss.
func NewUnifiedAutoDispatchFallback(
	router *resources.MultiSourceRouter,
	hub *resourcehub.Service,
	pluginsSvc *plugins.Service,
	librarySvc *library.Service,
	db *sql.DB,
) func(ctx context.Context, tmdbID int64, mediaType, title, year string, season int, blocked []string, dryRun bool) (*community.AutoDispatchCloudHit, error) {
	p := unifiedSubscriptionAdapter{router: router, hub: hub, plugins: pluginsSvc, library: librarySvc, db: db}
	return func(ctx context.Context, tmdbID int64, mediaType, title, year string, season int, blocked []string, dryRun bool) (*community.AutoDispatchCloudHit, error) {
		if hub == nil || strings.TrimSpace(title) == "" {
			return nil, nil
		}
		sources, err := hub.ListSources(ctx)
		if err != nil {
			return nil, err
		}
		yearInt, _ := strconv.Atoi(strings.TrimSpace(year))
		q := resources.Query{
			Automatic: true,
			AllowPack: true,
			Title:     strings.TrimSpace(title),
			MediaType: strings.ToLower(strings.TrimSpace(mediaType)),
			TMDBID:    int(tmdbID),
			Year:      yearInt,
			Season:    season,
			Limit:     10,
		}
		for _, src := range sources {
			if !src.Enabled || src.Legacy || src.Key == resources.HHKan {
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			sCtx, cancel := context.WithTimeout(ctx, dynamicSourceTimeout(src.Key))
			rows, _ := p.searchSite(sCtx, src, q)
			cancel()
			for _, row := range rows {
				rowTitle := strVal(row["title"])
				rowRemark := strVal(row["remark"])
				if !gapCandidateMatchesTarget(q, row, rowTitle, rowRemark) {
					continue
				}
				if containsBlockedKeyword(rowTitle+" "+rowRemark, blocked) {
					continue
				}
				if q.MediaType == "tv" && season > 0 {
					cov := resources.ParseEpisodeCoverage(rowTitle+" "+rowRemark, season)
					if cov.HasOtherSeasonOnly {
						continue
					}
				}
				if strVal(row["check_115_status"]) == "invalid" {
					continue
				}
				cand := subscription.CandidateFromResource(row)
				sub := subscription.ContentSubscription{
					TMDBID:    tmdbID,
					Title:     strings.TrimSpace(title),
					Year:      yearInt,
					MediaType: firstNonEmptyStr(q.MediaType, "movie"),
					Season:    season,
					SourceTag: "request",
				}
				out, tErr := p.transfer(ctx, subscription.TransferRequest{
					Subscription: sub,
					Candidate:    cand,
					DryRun:       dryRun,
					Automatic:    true,
				})
				if tErr != nil {
					if errors.Is(tErr, resources.ErrTransferNotStarted) ||
						errors.Is(tErr, library.ErrSubscriptionTransferReserved) ||
						errors.Is(tErr, resources.PointsExceeded) ||
						errors.Is(tErr, resources.Disabled) ||
						errors.Is(tErr, resources.QuotaExhausted) {
						continue
					}
					return nil, tErr
				}
				if out == nil || !out.Success {
					continue
				}
				cat := plugins.Cloud115CategoryLeaf(sub.MediaType)
				label := firstNonEmptyStr(src.Name, src.Key)
				return &community.AutoDispatchCloudHit{
					Provider:  src.Key,
					Slug:      cand.Slug,
					Title:     firstNonEmptyStr(cand.Title, title),
					TargetCID: out.TargetCID,
					Category:  cat,
					Score:     80,
					Detail:    fmt.Sprintf("%s资源已提交 115%s，等待媒体入库", label, categoryParen(cat)),
				}, nil
			}
		}
		return nil, nil
	}
}

func NewUnifiedResourcePipeline(router *resources.MultiSourceRouter, hub *resourcehub.Service, pluginsSvc *plugins.Service, librarySvc *library.Service, db *sql.DB) subscription.UnifiedResourcePipeline {
	p := unifiedSubscriptionAdapter{router: router, hub: hub, plugins: pluginsSvc, library: librarySvc, db: db}
	return subscription.UnifiedResourcePipeline{Search: p.search, Transfer: p.transfer}
}

func NewGapResourcePipeline(router *resources.MultiSourceRouter, hub *resourcehub.Service, pluginsSvc *plugins.Service, librarySvc *library.Service, db *sql.DB) library.GapResourcePipeline {
	p := unifiedSubscriptionAdapter{router: router, hub: hub, plugins: pluginsSvc, library: librarySvc, db: db}
	return library.GapResourcePipeline{
		Sources: func(ctx context.Context) ([]string, error) {
			sources, err := p.hub.ListSources(ctx)
			var cloudKeys, magnetKeys []string
			for _, src := range sources {
				if !src.Enabled {
					continue
				}
				if isGapCloudSource(p.hub, src) {
					cloudKeys = append(cloudKeys, src.Key)
				} else {
					magnetKeys = append(magnetKeys, src.Key)
				}
			}
			return append(cloudKeys, magnetKeys...), err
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

func isGapCloudSource(hub *resourcehub.Service, src resourcehub.SourceSettings) bool {
	if src.Legacy {
		return true
	}
	if src.Key == resources.HHKan || src.Key == resources.Mikan {
		return false
	}
	if hub != nil {
		if caps, ok := hub.ProviderCapabilities(src.Key); ok {
			return caps.Supports115 || !caps.SupportsMagnet
		}
	}
	return true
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
	query := resources.HHKanGapQuery{Title: q.Title, OriginalTitle: q.OriginalTitle, TMDBID: q.TMDBID, Year: q.Year, Season: q.Season}
	catalog, err := search(ctx, query)
	if err != nil && len(catalog.Releases) == 0 {
		return nil, resources.Reason(err)
	}
	return p.collectHHKanGapRows(ctx, q, query, catalog, err)
}

func (p unifiedSubscriptionAdapter) collectHHKanGapRows(ctx context.Context, q resources.Query, query resources.HHKanGapQuery, catalog resources.HHKanGapCatalog, err error) ([]map[string]any, resources.Code) {
	slices.SortStableFunc(catalog.Releases, func(a, b resources.HHKanGapRelease) int { return len(a.Episodes) - len(b.Episodes) })
	var rows []map[string]any
	seenMID := make(map[string]struct{})
	seenOfflineKey := make(map[string]struct{})
	probes := 0
	for _, release := range catalog.Releases {
		isPack := len(release.Episodes) > 1
		if release.Resolve == nil || release.Season != q.Season || len(release.Episodes) == 0 ||
			isPack && !catalog.AllowPack ||
			slices.ContainsFunc(release.Episodes, func(ep int) bool { return !slices.Contains(q.Episodes, ep) }) {
			continue
		}
		mid := strings.TrimSpace(release.MagnetID)
		if mid != "" {
			if _, dup := seenMID[mid]; dup {
				continue
			}
		}
		if p.hhkanReleaseMarked(ctx, q.SeriesID, q.Season, mid, isPack) {
			continue
		}
		if q.DryRun {
			if !subscription.IsGapQualityAllowed(release.Name, release.Name, nil) {
				continue
			}
			rows = append(rows, map[string]any{
				"provider":        resources.HHKan,
				"slug":            "hhkan:dry:" + mid,
				"title":           firstNonEmptyStr(release.Name, q.Title),
				"magnet":          "magnet:?xt=urn:btih:0000000000000000000000000000000000000000",
				"magnet_id":       mid,
				"pan_type":        "magnet",
				"episode_numbers": release.Episodes,
				"dry_run_only":    true,
			})
			continue
		}
		if probes >= catalog.ProbeMax {
			break
		}
		if mid != "" {
			seenMID[mid] = struct{}{}
		}
		probes++
		name, link, detailErr := release.Resolve(ctx)
		if detailErr != nil {
			err = detailErr
			continue
		}
		if !subscription.IsGapQualityAllowed(firstNonEmptyStr(name, release.Name), name, nil) {
			continue
		}
		offlineKey := resources.HHKanOfflineKey(link)
		if offlineKey == "" || name != "" && !release.MatchesDetail(query, name) || !release.MatchesLinkName(query, link) {
			continue
		}
		if _, dup := seenOfflineKey[offlineKey]; dup {
			continue
		}
		seenOfflineKey[offlineKey] = struct{}{}
		rows = append(rows, map[string]any{"provider": resources.HHKan, "slug": offlineKey,
			"title": firstNonEmptyStr(name, q.Title), "magnet": link, "magnet_id": mid, "episode_numbers": release.Episodes})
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
	if !subscription.IsGapQualityAllowed(strings.TrimSpace(c.Title+" "+c.Remark), strVal(row["filename"]), nil) {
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
	if !gapCandidateMatchesTarget(q, row, c.Title, c.Remark) {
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

func extractPositiveTMDBID(raw any) int {
	switch v := raw.(type) {
	case int:
		if v > 0 {
			return v
		}
	case int64:
		if v > 0 {
			return int(v)
		}
	case float64:
		if v > 0 && v == float64(int(v)) {
			return int(v)
		}
	case json.Number:
		if n, err := v.Int64(); err == nil && n > 0 {
			return int(n)
		}
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func gapCandidateMatchesTarget(q resources.Query, row map[string]any, title, remark string) bool {
	candTMDBID := extractPositiveTMDBID(row["tmdb_id"])
	if candTMDBID == 0 {
		if meta, ok := row["unlock_meta"].(map[string]any); ok {
			candTMDBID = extractPositiveTMDBID(meta["tmdb_id"])
		}
	}
	if candTMDBID > 0 {
		if q.TMDBID > 0 {
			return candTMDBID == q.TMDBID
		}
	}
	targets := make([]string, 0, 2+len(q.Aliases))
	if t := strings.TrimSpace(q.Title); t != "" {
		targets = append(targets, t)
	}
	if ot := strings.TrimSpace(q.OriginalTitle); ot != "" {
		targets = append(targets, ot)
	}
	for _, a := range q.Aliases {
		if trimmed := strings.TrimSpace(a); trimmed != "" {
			targets = append(targets, trimmed)
		}
	}
	if len(targets) == 0 {
		return false
	}
	candTexts := make([]string, 0, 2)
	if t := strings.TrimSpace(title); t != "" {
		candTexts = append(candTexts, t)
	}
	if r := strings.TrimSpace(remark); r != "" {
		candTexts = append(candTexts, r)
	}
	if len(candTexts) == 0 {
		return false
	}
	for _, target := range targets {
		for _, cand := range candTexts {
			if gapTitleMatchesCandidate(target, cand) {
				return true
			}
		}
	}
	return false
}

func normalizeGapTitleTokens(raw string) []string {
	var tokens []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return true
		}
	}
	return false
}

func isASCIILetterOrDigit(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

func isCJKRune(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

var (
	gapLeadingTagRe      = regexp.MustCompile(`^(?:\s*(?:\[[^\]]*\]|【[^】]*】|\([^)]*\)|（[^）]*）))+\s*`)
	gapReleaseCutRe      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【（/])(?:s\d{1,2}(?:\s*[-~]\s*s?\d{1,2})?(?:e\d{1,4}(?:\s*[-~]\s*e?\d{1,4})?)?|season\s*\d{1,2}|ep?\d{1,4}|(?:19|20)\d{2}|2160p|1080[pi]|720p|480p|4k|uhd|hdr10\+?|hdr|sdr|dovi|dv|web-?dl|webdl|webrip|bluray|blu-ray|bdrip|bdmv|remux|hdtv|hevc|x265|h\.?265|x264|h\.?264|av1|aac|ddp|dts|atmos|flac|10bit|8bit|complete|mkv|mp4|iso)(?:$|[\s._\-\]\)】）/])|第[一二三四五六七八九十百0-9]+[季部集话話]|全\s*\d+\s*[集话話]|[\[\(【（]\s*(?:19|20)\d{2}\s*[\]\)】）]|[\[\(【（]\s*(?:中字|中文字幕|双语|国语|粤语|简繁|内封|外挂|高码|完结|连载|合集|全集|4k|2160p|1080p|720p)`)
	gapCJKSeasonCutRe    = regexp.MustCompile(`(?i)[\p{Han}\p{Hiragana}\p{Katakana}\p{Hangul}](s\d{1,2}(?:e\d{1,4})?|ep?\d{1,4}|2160p|1080p|720p|4k)(?:$|[\s._\-\]\)】）/])`)
	gapTrailingBracketRe = regexp.MustCompile(`(?:\s*(?:\[[^\]]*\]|【[^】]*】|\([^)]*\)|（[^）]*）))+\s*$`)
)

func normalizeGapExactKey(raw string) string {
	tokens := normalizeGapTitleTokens(raw)
	if len(tokens) == 0 {
		return ""
	}
	return strings.Join(tokens, " ")
}

func extractGapBaseTitles(candidate string) []string {
	s := strings.TrimSpace(candidate)
	if s == "" {
		return nil
	}
	// Strip leading fansub/group bracket tags such as "[SubGroup]" or "【字幕组】".
	s = gapLeadingTagRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	// Strip file extension if present.
	for _, ext := range []string{".mkv", ".mp4", ".avi", ".ts", ".m2ts", ".iso", ".rmvb", ".mov"} {
		if strings.HasSuffix(strings.ToLower(s), ext) {
			s = strings.TrimSpace(s[:len(s)-len(ext)])
		}
	}
	// Truncate at earliest release/season/year/quality suffix boundary.
	cut := len(s)
	if loc := gapReleaseCutRe.FindStringIndex(s); loc != nil {
		if loc[0] > 0 {
			if loc[0] < cut {
				cut = loc[0]
			}
		} else if loc[1] < len(s) {
			next := loc[1]
			if r, size := utf8.DecodeLastRuneInString(s[:loc[1]]); size > 0 && (unicode.IsSpace(r) || strings.ContainsRune("._-/", r)) {
				next = loc[1] - size
			}
			if next > 0 && next < len(s) {
				if loc2 := gapReleaseCutRe.FindStringIndex(s[next:]); loc2 != nil {
					if absCut := next + loc2[0]; absCut > 0 && absCut < cut {
						cut = absCut
					}
				}
			}
		}
	}
	if loc := gapCJKSeasonCutRe.FindStringSubmatchIndex(s); loc != nil && len(loc) >= 4 && loc[2] > 0 && loc[2] < cut {
		cut = loc[2]
	}
	base := strings.TrimSpace(s[:cut])
	base = strings.TrimRight(base, " ._-[([【（:/|-")
	base = gapTrailingBracketRe.ReplaceAllString(base, "")
	base = strings.TrimSpace(strings.TrimRight(base, " ._-[([【（:/|-"))
	if base == "" {
		return nil
	}
	out := []string{base}
	// Explicit bilingual delimiters ("黑镜 / Black Mirror", "黑镜 | Black Mirror").
	for _, sep := range []string{" / ", "/", " | ", "|"} {
		if strings.Contains(base, sep) {
			for _, part := range strings.Split(base, sep) {
				if p := strings.TrimSpace(part); p != "" {
					out = append(out, p)
				}
			}
		}
	}
	// Bilingual space-separated "中文名 English Title" (split only at CJK <-> ASCII script boundary).
	runes := []rune(base)
	splitIdx := -1
	for i := 0; i < len(runes)-1; i++ {
		if isCJKRune(runes[i]) && (unicode.IsSpace(runes[i+1]) || runes[i+1] == '.' || runes[i+1] == '_') {
			j := i + 1
			for j < len(runes) && (unicode.IsSpace(runes[j]) || runes[j] == '.' || runes[j] == '_') {
				j++
			}
			if j < len(runes) && isASCIILetterOrDigit(runes[j]) {
				restHasCJK := false
				for _, r := range runes[j:] {
					if isCJKRune(r) {
						restHasCJK = true
						break
					}
				}
				if !restHasCJK {
					splitIdx = i + 1
					break
				}
			}
		}
	}
	if splitIdx > 0 {
		left := strings.TrimSpace(string(runes[:splitIdx]))
		right := strings.TrimSpace(strings.TrimLeft(string(runes[splitIdx:]), " ._"))
		if left != "" {
			out = append(out, left)
		}
		if right != "" {
			out = append(out, right)
		}
	}
	return out
}

func gapTitleMatchesCandidate(target, candidate string) bool {
	targetKey := normalizeGapExactKey(target)
	if targetKey == "" {
		return false
	}
	targetCompact := strings.ReplaceAll(targetKey, " ", "")
	targetHasNonASCII := hasNonASCII(targetCompact)
	for _, base := range extractGapBaseTitles(candidate) {
		candKey := normalizeGapExactKey(base)
		if candKey == "" {
			continue
		}
		if candKey == targetKey {
			return true
		}
		if targetHasNonASCII && hasNonASCII(candKey) && strings.ReplaceAll(candKey, " ", "") == targetCompact {
			return true
		}
	}
	return false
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

func (p unifiedSubscriptionAdapter) resolveHDHiveMaxUnlockPoints(ctx context.Context, src resourcehub.SourceSettings) *int {
	if p.plugins != nil && p.plugins.HDHiveGapPointsLimit(ctx) == nil && src.MaxCredit <= 0 {
		return nil
	}
	mc := src.MaxCredit
	return &mc
}

func (p unifiedSubscriptionAdapter) searchSource(ctx context.Context, source resourcehub.SourceSettings, q resources.Query) ([]map[string]any, resources.Code) {
	attempt, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if !source.Legacy {
		return p.searchSite(attempt, source, q)
	}
	if source.Key == resources.HDHive {
		q.MaxUnlockPoints = p.resolveHDHiveMaxUnlockPoints(attempt, source)
	}
	res := p.router.SearchProvider(attempt, q, source.Key)
	return res.Items, res.Reasons[source.Key]
}

func (p unifiedSubscriptionAdapter) searchSite(ctx context.Context, src resourcehub.SourceSettings, q resources.Query) ([]map[string]any, resources.Code) {
	search, err := p.hub.Search(ctx, resourcehub.SearchQuery{
		Keyword: q.Title, OriginalTitle: q.OriginalTitle, Aliases: q.Aliases, StrictMatch: true,
		TMDBID: int64(q.TMDBID), MediaType: q.MediaType, Year: q.Year, Season: q.Season,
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
		if !c.RuleMatched || strings.EqualFold(strings.TrimSpace(c.Check115Status), "invalid") {
			continue
		}
		if !subscription.IsGapQualityAllowed(strings.TrimSpace(c.Title+" "+c.Filename), c.Filename, nil) {
			continue
		}
		if c.Locked && (src.MaxCredit <= 0 || c.CreditCost < 0 || c.CreditCost > src.MaxCredit) {
			reason = resources.PointsExceeded
			continue
		}
		offline := firstNonEmptyStr(c.Magnet, c.ED2K)
		share := c.ShareURL
		switch strings.ToLower(strings.TrimSpace(c.LinkType)) {
		case "115", "quark":
			share = firstNonEmptyStr(share, c.URL)
		case "magnet", "ed2k":
			offline = firstNonEmptyStr(offline, c.URL)
		}
		panType := strings.ToLower(strings.TrimSpace(c.LinkType))
		if panType == "" {
			switch {
			case strings.Contains(strings.ToLower(share), "pan.quark.cn"):
				panType = "quark"
			case share != "":
				panType = "115"
			case strings.HasPrefix(strings.ToLower(offline), "ed2k:"):
				panType = "ed2k"
			case offline != "":
				panType = "magnet"
			default:
				panType = "115"
			}
		}
		remark := firstNonEmptyStr(c.Filename, c.Subgroup, strings.Join(c.Tags, " · "))
		providerLabel := firstNonEmptyStr(src.Name, src.Key)
		row := map[string]any{
			"provider":          src.Key,
			"provider_label":    providerLabel,
			"matched_provider":  src.Key,
			"fallback_used":     false,
			"slug":              src.Key + ":" + c.ID,
			"title":             c.Title,
			"remark":            remark,
			"year":              c.Year,
			"share_url":         share,
			"magnet":            offline,
			"passcode":          c.Passcode,
			"pan_type":          panType,
			"size_gb":           c.SizeGB,
			"share_size":        c.SizeText,
			"locked":            c.Locked,
			"is_unlocked":       !c.Locked,
			"unlock_meta":       c.UnlockMeta,
			"unlock_points":     c.CreditCost,
			"detail_url":        c.DetailURL,
			"video_resolution":  extractResolutionTags(c.Title + " " + remark),
			"check_115_status":  c.Check115Status,
			"check_115_message": c.Check115Message,
		}
		if c.Filename != "" {
			row["filename"] = c.Filename
		}
		for _, metaKey := range []string{"card_title", "card_type", "card_year", "card_episodes"} {
			if mv := strings.TrimSpace(strVal(c.UnlockMeta[metaKey])); mv != "" {
				row[metaKey] = mv
			}
		}
		if tid := extractPositiveTMDBID(c.UnlockMeta["tmdb_id"]); tid > 0 {
			row["tmdb_id"] = tid
		}
		if mid := strings.TrimSpace(strVal(c.UnlockMeta["magnet_id"])); mid != "" {
			row["magnet_id"] = mid
		}
		if vid := strings.TrimSpace(strVal(c.UnlockMeta["vod_id"])); vid != "" {
			row["vod_id"] = vid
		}
		if lazy, ok := c.UnlockMeta["lazy_magnet"].(bool); ok && lazy {
			row["lazy_magnet"] = true
		}
		rows = append(rows, row)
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
	return p.transferWithOptions(ctx, req, "", false, false)
}

func (p unifiedSubscriptionAdapter) transferWithOptions(ctx context.Context, req subscription.TransferRequest, targetCIDOverride string, exactTargetCID bool, rebuildSTRM bool) (*subscription.TransferOutcome, error) {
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
	c.MagnetID = strings.TrimSpace(c.MagnetID)
	if c.MagnetID == "" && c.UnlockMeta != nil {
		c.MagnetID = strings.TrimSpace(strVal(c.UnlockMeta["magnet_id"]))
	}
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
	if c.Provider == resources.HDHive && resources.TG115ShareCode(share) == "" {
		share = ""
	}
	if req.Automatic && sub.MediaType == "tv" && isQuarkCandidate(c.PanType, share) {
		if p.plugins == nil || !p.plugins.Quark115Enabled(ctx) {
			return nil, fmt.Errorf("%w: 夸克跨盘转存插件未启用或未配置", resources.ErrTransferNotStarted)
		}
	}
	if strictGap && (sub.Season <= 0 || len(c.Episodes) == 0) {
		return nil, resources.ErrTransferNotStarted
	}
	if strictGap && c.Provider != resources.HDHive && share != "" && !isQuarkCandidate(c.PanType, share) && !p.validShare(ctx, share, passcode) {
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
		// Validate and pin target CID configuration BEFORE any paid unlock or lazy hhkan magnet
		// resolution so an invalid CID can never consume site credits, HDHive points, or hhkan quota.
		var shareBase, offlineBase validatedTargetBase
		needsUnlock := c.Locked && c.Provider != resources.HDHive
		needsLazyHHKan := c.Provider == resources.HHKan && offline == "" && strings.TrimSpace(c.MagnetID) != ""
		if needsUnlock {
			var preErr error
			shareBase, preErr = p.validateTargetBaseStructWithOverride(ctx, sub, false, targetCIDOverride, exactTargetCID)
			if preErr != nil {
				return false, true, fmt.Errorf("%w: %v", resources.ErrTransferNotStarted, preErr)
			}
			offlineBase, preErr = p.validateTargetBaseStructWithOverride(ctx, sub, true, targetCIDOverride, exactTargetCID)
			if preErr != nil {
				return false, true, fmt.Errorf("%w: %v", resources.ErrTransferNotStarted, preErr)
			}
		} else {
			base, preErr := p.validateTargetBaseStructWithOverride(ctx, sub, offline != "" || needsLazyHHKan, targetCIDOverride, exactTargetCID)
			if preErr != nil {
				return false, true, fmt.Errorf("%w: %v", resources.ErrTransferNotStarted, preErr)
			}
			if offline != "" || needsLazyHHKan {
				offlineBase = base
			} else {
				shareBase = base
			}
		}
		var createdAnchorParent, createdAnchorCID string
		resolveTarget := func(ctx context.Context) (string, error) {
			pinned := shareBase
			if offline != "" {
				pinned = offlineBase
			}
			cid, path, anchorParent, anchorCID, err := p.targetWithPinnedBase(ctx, sub, pinned)
			if err != nil {
				return "", fmt.Errorf("%w: %v", resources.ErrTransferNotStarted, err)
			}
			targetPath = path
			if anchorCID != "" {
				createdAnchorParent, createdAnchorCID = anchorParent, anchorCID
			}
			return cid, nil
		}
		cleanupCreatedAnchor := func() {
			if createdAnchorCID != "" && p.plugins != nil {
				p.plugins.CleanupEmptyCloud115Folder(ctx, createdAnchorParent, createdAnchorCID)
				createdAnchorParent, createdAnchorCID = "", ""
			}
		}
		paid := false
		if needsLazyHHKan {
			if p.plugins != nil {
				if def, pErr := p.plugins.GetPlugin(ctx, "cloud115"); pErr != nil || !def.Enabled {
					return false, true, fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, plugins.ErrPluginDisabled)
				}
			}
			resolvedOffline, magErr := p.resolveHHKanMagnet(ctx, c.MagnetID)
			if magErr != nil {
				return false, true, wrapLazyHHKanResolveError(magErr)
			}
			if resources.HHKanOfflineKey(resolvedOffline) == "" {
				return false, true, fmt.Errorf("%w: 该资源未包含可用的磁力或离线链接", resources.ErrTransferNotStarted)
			}
			offline = resolvedOffline
			resolvedKey, resolvedAliases := subscriptionResourceKeys(c, share, offline, sub.Season)
			if resolvedKey == "" {
				return false, true, fmt.Errorf("%w: 该资源未包含可用的磁力或离线链接", resources.ErrTransferNotStarted)
			}
			if err := reserveResolved(resolvedKey, resolvedAliases); err != nil {
				return false, true, err
			}
		}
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
		result, err = p.sendWithOptions(ctx, req, src, share, offline, passcode, resolveTarget, rebuildSTRM)
		if err != nil {
			unsent := plugins.IsDefinitePreSubmitTransferError(err)
			if unsent {
				cleanupCreatedAnchor()
			}
			if unsent && !paid {
				return false, true, fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, err)
			}
			return false, false, errors.New("115 提交结果待核验")
		}
		if result["dry_run"] == true {
			cleanupCreatedAnchor()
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
	if offline != "" {
		details["offline_url"] = offline
	}
	return &subscription.TransferOutcome{
		Triggered: true, Success: true, DryRun: isDry, Provider: c.Provider, Candidate: c.Title,
		TargetPath: targetPath, TargetCID: targetCID, Details: details, Message: "已提交 115，等待媒体库入库",
	}, nil
}

func (p unifiedSubscriptionAdapter) resolveHHKanMagnet(ctx context.Context, magnetID string) (string, error) {
	magnetID = strings.TrimSpace(magnetID)
	if magnetID == "" {
		return "", errors.New("缺少好好看 magnet_id")
	}
	if p.hub != nil {
		res, err := p.hub.ResolveHHKanMagnet(ctx, magnetID)
		if err == nil {
			if res == nil || strings.TrimSpace(res.Magnet) == "" {
				return "", errors.New("该资源未包含可用的磁力或离线链接")
			}
			return strings.TrimSpace(res.Magnet), nil
		}
		if !errors.Is(err, resourcehub.ErrInvalidArgument) || p.plugins == nil {
			return "", err
		}
	}
	if p.plugins != nil {
		resolve := NewHHKanMagnetByIDResolver(p.plugins)
		return resolve(ctx, magnetID)
	}
	return "", errors.New("好好看磁力解析服务未配置")
}

func wrapLazyHHKanResolveError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, resources.QuotaExhausted) {
		return fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, err)
	}
	if errors.Is(err, hhkan.ErrDailyQuotaExceeded) {
		return fmt.Errorf("%w: %w: %w", resources.ErrTransferNotStarted, resources.QuotaExhausted, err)
	}
	return fmt.Errorf("%w: %w", resources.ErrTransferNotStarted, err)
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
	if mid := strings.TrimSpace(c.MagnetID); c.Provider == resources.HHKan && mid != "" {
		aliases = append(aliases, "hhkan:mid:"+mid)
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
	if share != "" && isQuarkCandidate(c.PanType, share) {
		return fmt.Sprintf("quark:%x", sha256.Sum256([]byte(shareDedupeKey("quark", share)))), aliases
	}
	if c.Provider == resources.HDHive {
		return aliases[0], aliases[1:]
	}
	if c.Provider == resources.HHKan && strings.TrimSpace(c.MagnetID) != "" {
		return fmt.Sprintf("unlock:hhkan:%x", sha256.Sum256([]byte("mid:"+strings.TrimSpace(c.MagnetID)))), aliases
	}
	if c.Locked && c.Slug != "" {
		return fmt.Sprintf("unlock:%s:%x", c.Provider, sha256.Sum256([]byte(c.Slug))), nil
	}
	return "", nil
}

var strictDigitsOnlyRe = regexp.MustCompile(`^[0-9]+$`)

// parseStrictPositiveCID decodes a value stored in gap_config/request_auto_settings
// (JSON string/number/null or legacy unquoted string) and requires the entire
// trimmed string to match ^[0-9]+$ with a positive uint64 value.
// Returns (cid, set, err): empty string, null, and "0" normalize to ("", false, nil).
func parseStrictPositiveCID(raw string) (string, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return "", false, nil
	}
	if strings.HasPrefix(trimmed, "\"") {
		var decoded string
		if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
			return "", false, errors.New("配置的 115 转存目录 CID 无效")
		}
		trimmed = strings.TrimSpace(decoded)
	}
	if trimmed == "" || trimmed == "0" {
		return "", false, nil
	}
	if !strictDigitsOnlyRe.MatchString(trimmed) {
		return "", false, errors.New("配置的 115 转存目录 CID 无效")
	}
	val, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil || val == 0 {
		return "", false, errors.New("配置的 115 转存目录 CID 无效")
	}
	return trimmed, true, nil
}

func (p unifiedSubscriptionAdapter) validateTargetBase(ctx context.Context, sub subscription.ContentSubscription, offline bool) (string, string, bool, error) {
	if path := strings.TrimSpace(sub.SaveDirOverride); path != "" {
		normalized := strings.ReplaceAll(path, "\\", "/")
		if strictDigitsOnlyRe.MatchString(path) {
			cid, set, err := parseStrictPositiveCID(path)
			if err != nil || !set {
				return "", "", false, errors.New("无效的 115 目录 CID: 0")
			}
			return cid, cid, false, nil
		}
		segments := 0
		for _, seg := range strings.Split(normalized, "/") {
			seg = strings.TrimSpace(seg)
			if seg == "" {
				continue
			}
			if seg == "." || seg == ".." {
				return "", "", false, fmt.Errorf("非法 115 路径段: %q", seg)
			}
			segments++
		}
		if segments == 0 {
			return "", "", false, fmt.Errorf("无效的 115 保存路径: %q", path)
		}
		return "", path, false, nil
	}
	isTV := strings.EqualFold(strings.TrimSpace(sub.MediaType), "tv")
	var rawGapCID, rawRequestCID string
	if p.db != nil {
		var gapErr error
		if isTV {
			gapErr = p.db.QueryRowContext(ctx, "SELECT value FROM gap_config WHERE key = 'cloud115_target_cid'").Scan(&rawGapCID)
		}
		requestErr := p.db.QueryRowContext(ctx, "SELECT COALESCE(json_extract(config, '$.target_cid'), '') FROM request_auto_settings WHERE id = 1").Scan(&rawRequestCID)
		for _, err := range []error{gapErr, requestErr} {
			if err != nil && !errors.Is(err, sql.ErrNoRows) && !strings.Contains(err.Error(), "no such table") {
				return "", "", false, err
			}
		}
	}
	gapCID, hasGapCID, gapParseErr := parseStrictPositiveCID(rawGapCID)
	requestCID, hasRequestCID, reqParseErr := parseStrictPositiveCID(rawRequestCID)

	var cid string
	var fromGapCID bool
	if sub.SourceTag == "request" {
		if reqParseErr != nil {
			return "", "", false, reqParseErr
		}
		if hasRequestCID {
			cid = requestCID
		} else {
			if gapParseErr != nil {
				return "", "", false, gapParseErr
			}
			if hasGapCID {
				cid = gapCID
				fromGapCID = true
			}
		}
	} else {
		if gapParseErr != nil {
			return "", "", false, gapParseErr
		}
		if hasGapCID {
			cid = gapCID
			fromGapCID = true
		} else {
			if reqParseErr != nil {
				return "", "", false, reqParseErr
			}
			if hasRequestCID {
				cid = requestCID
			}
		}
	}
	if cid != "" {
		return cid, "115 CID " + cid, fromGapCID, nil
	}
	var path string
	var err error
	cid, path, err = p.plugins.Cloud115CallbackTarget(ctx, offline)
	if offline && ((err != nil && errors.Is(err, plugins.ErrInvalidArgument) && strings.Contains(err.Error(), "自动离线下载未开启")) || (err == nil && (strings.TrimSpace(cid) == "" || strings.TrimSpace(cid) == "0"))) {
		cid, path, err = p.plugins.Cloud115CallbackTarget(ctx, false)
	}
	if err != nil {
		return "", "", false, errors.New("未配置有效的 115 转存目录")
	}
	validCID, set, parseErr := parseStrictPositiveCID(cid)
	if parseErr != nil || !set {
		return "", "", false, errors.New("未配置有效的 115 转存目录")
	}
	path = firstNonEmptyStr(path, "115 CID "+validCID)
	return validCID, path, false, nil
}

type validatedTargetBase struct {
	cid        string
	path       string
	fromGapCID bool
}

func (p unifiedSubscriptionAdapter) validateTargetBaseStruct(ctx context.Context, sub subscription.ContentSubscription, offline bool) (validatedTargetBase, error) {
	return p.validateTargetBaseStructWithOverride(ctx, sub, offline, "", false)
}

func (p unifiedSubscriptionAdapter) validateTargetBaseStructWithOverride(ctx context.Context, sub subscription.ContentSubscription, offline bool, targetCIDOverride string, exactTargetCID bool) (validatedTargetBase, error) {
	if override := strings.TrimSpace(targetCIDOverride); override != "" && !exactTargetCID && strings.TrimSpace(sub.SaveDirOverride) == "" {
		cid, set, err := parseStrictPositiveCID(override)
		if err != nil || !set {
			return validatedTargetBase{}, errors.New("配置的 115 转存目录 CID 无效")
		}
		return validatedTargetBase{cid: cid, path: "115 CID " + cid, fromGapCID: false}, nil
	}
	cid, path, fromGapCID, err := p.validateTargetBase(ctx, sub, offline)
	if err != nil {
		return validatedTargetBase{}, err
	}
	return validatedTargetBase{cid: cid, path: path, fromGapCID: fromGapCID}, nil
}

func (p unifiedSubscriptionAdapter) target(ctx context.Context, sub subscription.ContentSubscription, offline bool) (string, string, error) {
	cid, path, _, _, err := p.targetWithCreated(ctx, sub, offline)
	return cid, path, err
}

func (p unifiedSubscriptionAdapter) targetWithCreated(ctx context.Context, sub subscription.ContentSubscription, offline bool) (string, string, string, string, error) {
	base, err := p.validateTargetBaseStruct(ctx, sub, offline)
	if err != nil {
		return "", "", "", "", err
	}
	return p.targetWithPinnedBase(ctx, sub, base)
}

func (p unifiedSubscriptionAdapter) targetWithPinnedBase(ctx context.Context, sub subscription.ContentSubscription, base validatedTargetBase) (string, string, string, string, error) {
	if path := strings.TrimSpace(sub.SaveDirOverride); path != "" {
		cid, resolvedPath, err := p.plugins.ResolveCloud115PathCID(ctx, path)
		return cid, resolvedPath, "", "", err
	}
	cid, path, fromGapCID := base.cid, base.path, base.fromGapCID
	if !fromGapCID {
		if categoryCID, name := p.plugins.ResolveCloud115CategoryCID(ctx, cid, sub.MediaType); name != "" {
			cid = categoryCID
			path = path + " / " + name
		}
	}
	var createdAnchorParent, createdAnchorCID string
	if sub.TMDBID > 0 && strings.TrimSpace(sub.Title) != "" {
		year := ""
		if sub.Year > 0 {
			year = strconv.Itoa(sub.Year)
		}
		parentCID := cid
		if tmdbCID, folder, created := p.plugins.ResolveCloud115TMDBFolderCIDWithCreated(ctx, parentCID, sub.Title, year, sub.TMDBID); folder != "" {
			cid = tmdbCID
			path = path + " / " + folder
			if created {
				createdAnchorParent, createdAnchorCID = parentCID, tmdbCID
			}
		}
	}
	return cid, path, createdAnchorParent, createdAnchorCID, nil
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
	return p.sendWithOptions(ctx, req, src, share, offline, passcode, resolveTarget, false)
}

func (p unifiedSubscriptionAdapter) sendWithOptions(ctx context.Context, req subscription.TransferRequest, src resourcehub.SourceSettings, share, offline, passcode string, resolveTarget func(context.Context) (string, error), rebuildSTRM bool) (map[string]any, error) {
	c, sub := req.Candidate, req.Subscription
	strictGap := req.Automatic && sub.SourceTag == "gap_autofill" && sub.MediaType == "tv"
	if offline != "" {
		if resources.HHKanOfflineKey(offline) == "" {
			return nil, resources.ErrTransferNotStarted
		}
		if def, pErr := p.plugins.GetPlugin(ctx, "cloud115"); pErr != nil || !def.Enabled {
			return nil, plugins.ErrPluginDisabled
		}
		cid, err := resolveTarget(ctx)
		if err != nil {
			return nil, err
		}
		return p.plugins.TransferCloud115Offline(ctx, plugins.Cloud115OfflineRequest{URL: offline, TargetCID: cid})
	}
	if share != "" && !(strictGap && c.Provider == resources.HDHive) {
		if isQuarkCandidate(c.PanType, share) {
			cid, err := resolveTarget(ctx)
			if err != nil {
				return nil, err
			}
			return NewTGShareTransferer(p.plugins)(ctx, share, passcode, cid, sub.MediaType, sub.Title, req.DryRun)
		}
		rebuild := rebuildSTRM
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
		maxUnlockPoints := p.resolveHDHiveMaxUnlockPoints(ctx, src)
		if strictGap {
			if share != "" {
				row["share_url"], row["access_code"] = share, passcode
			}
			return p.plugins.TransferHDHiveSubscriptionToWithLimit(ctx, row, maxUnlockPoints, resolveTarget)
		}
		cid, err := resolveTarget(ctx)
		if err != nil {
			return nil, err
		}
		return p.plugins.TransferHDHiveSubscriptionWithLimit(ctx, row, cid, maxUnlockPoints, req.Automatic)
	}
	return nil, resources.ErrTransferNotStarted
}

func applyMediaVariantQualitySlot(out *subscription.LibraryQuality, height int, label string) {
	if out == nil {
		return
	}
	if height <= 0 {
		height = resources.ParseResolutionHeight(label)
	}
	if height <= 0 {
		return
	}
	tier := subscription.WashQualityTier(label)
	if tier == subscription.WashTierNone {
		tier = subscription.WashTierWeb
	}
	if height >= 1080 && height < 2160 {
		out.Has1080p = true
		if tier > out.Max1080pTier {
			out.Max1080pTier = tier
		}
		if out.Max1080pTier >= subscription.WashTierBluRay {
			out.Has1080pBest = true
		}
		if out.Max1080pTier >= subscription.WashTierRemux {
			out.Has1080pRemux = true
			out.IsRemux = true
		}
	} else if height >= 2160 {
		out.Has4K = true
		if tier > out.Max4KTier {
			out.Max4KTier = tier
		}
		if out.Max4KTier >= subscription.WashTierBluRay {
			out.Has4KBest = true
		}
		if out.Max4KTier >= subscription.WashTierRemux {
			out.Has4KRemux = true
			out.IsRemux = true
		}
	}
}

func NewSubscriptionSeasonInventory(tv *TMDBSeasonCounterAdapter, embyClient *emby.HTTPClient) func(context.Context, int64, int) (subscription.SeasonInventory, error) {
	return func(ctx context.Context, tmdbID int64, season int) (subscription.SeasonInventory, error) {
		if embyClient == nil || !embyClient.Configured() {
			return subscription.SeasonInventory{}, emby.ErrNotConfigured
		}
		if tv == nil || tv.client == nil || !tv.client.Configured() {
			return subscription.SeasonInventory{}, tmdb.ErrNotConfigured
		}
		heights, variants, err := embyClient.PresentSeasonEpisodeDetails(ctx, tmdbID, season)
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
		episodeQualities := make(map[int]subscription.LibraryQuality, len(heights))
		for ep, h := range heights {
			eq := subscription.LibraryQuality{
				Exists:    true,
				MinHeight: h,
				MaxHeight: h,
			}
			for _, v := range variants[ep] {
				applyMediaVariantQualitySlot(&eq, v.Height, v.Label)
			}
			episodeQualities[ep] = eq
		}
		out := subscription.SeasonInventory{
			Heights:          heights,
			EpisodeQualities: episodeQualities,
			Aired:            progress.AiredEpisodes,
			Total:            progress.TotalEpisodes,
			Ended:            progress.IsEnded && !progress.HasFutureEpisodes,
			Ongoing:          progress.HasFutureEpisodes || (!progress.IsEnded && progress.IsLatestSeason),
		}
		for episode := range heights {
			out.Present = append(out.Present, episode)
		}
		return out, nil
	}
}

func normalizeSubscriptionVideoHeight(width, height int) int {
	switch {
	case width >= 3500 || height >= 1600:
		return 2160
	case width >= 1700 || height >= 800:
		return 1080
	case width >= 1100 || height >= 550:
		return 720
	case width > 0 || height > 0:
		return 480
	default:
		return 0
	}
}

// NewSubscriptionMovieQuality inspects Emby/FBZ movie video streams and paths to
// report known resolution heights and per-slot quality tiers for wash-upgrade decisions.
func NewSubscriptionMovieQuality(embyClient *emby.HTTPClient) func(context.Context, int64) (subscription.LibraryQuality, error) {
	return func(ctx context.Context, tmdbID int64) (subscription.LibraryQuality, error) {
		if embyClient == nil || !embyClient.Configured() {
			return subscription.LibraryQuality{}, emby.ErrNotConfigured
		}
		if tmdbID <= 0 {
			return subscription.LibraryQuality{}, nil
		}
		wantID := strconv.FormatInt(tmdbID, 10)
		queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		items, err := embyClient.QueryItems(queryCtx, emby.ItemQueryOptions{
			IncludeTypes:        []string{"Movie"},
			Recursive:           true,
			AnyProviderIdEquals: "tmdb." + wantID,
			Limit:               20,
			Fields:              "ProviderIds,Path,MediaSources,MediaStreams",
		})
		if err != nil {
			return subscription.LibraryQuality{}, err
		}
		var out subscription.LibraryQuality
		checkStreams := func(streams []emby.MediaStream) int {
			best := 0
			for _, st := range streams {
				if !strings.EqualFold(st.Type, "Video") {
					continue
				}
				if h := normalizeSubscriptionVideoHeight(st.Width, st.Height); h > best {
					best = h
				}
			}
			return best
		}
		for _, mv := range items {
			if strings.EqualFold(mv.LocationType, "Virtual") || extractEmbyTMDBID(mv.ProviderIDs) != wantID {
				continue
			}
			out.Exists = true
			mvLabel := strings.TrimSpace(mv.Path + " " + mv.Name)
			best := checkStreams(mv.MediaStreams)
			if len(mv.MediaSources) > 0 {
				for _, src := range mv.MediaSources {
					srcLabel := strings.TrimSpace(src.Path + " " + src.Name)
					if srcLabel == "" {
						srcLabel = mvLabel
					}
					srcH := checkStreams(src.MediaStreams)
					if srcH == 0 {
						srcH = resources.ParseResolutionHeight(srcLabel)
					}
					if srcH == 0 && len(mv.MediaSources) == 1 {
						srcH = best
					}
					if srcH > best {
						best = srcH
					}
					applyMediaVariantQualitySlot(&out, srcH, srcLabel)
				}
			} else {
				if best == 0 {
					best = resources.ParseResolutionHeight(mvLabel)
				}
				applyMediaVariantQualitySlot(&out, best, mvLabel)
			}
			if best == 0 {
				best = resources.ParseResolutionHeight(mvLabel)
			}
			if best > 0 {
				if out.MinHeight == 0 || best < out.MinHeight {
					out.MinHeight = best
				}
				if best > out.MaxHeight {
					out.MaxHeight = best
				}
			}
		}
		return out, nil
	}
}
