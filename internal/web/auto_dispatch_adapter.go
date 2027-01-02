package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/moviepilot"
)

var (
	// Strictly stop query matching at ASCII URL-safe query characters so adjacent
	// Chinese punctuation (e.g. "，" / "（提取码）") is never swallowed into passcode.
	tg115URLRe        = regexp.MustCompile(`https?://(?:www\.)?(?:115\.com|115cdn\.com|anxia\.com)/s/[A-Za-z0-9_-]+(?:\?[A-Za-z0-9_=&%-]+)?`)
	tgSeasonSRe       = regexp.MustCompile(`(?i)s0?(\d{1,2})`)
	tgSeasonWordRe    = regexp.MustCompile(`(?i)season[ ._-]*0?(\d{1,2})`)
	tgSeasonCNDigitRe = regexp.MustCompile(`第\s*0?(\d{1,2})\s*季`)
	tgSeasonCNWordRe  = regexp.MustCompile(`第\s*([一二三四五六七八九十]{1,3})\s*季`)
	titleSuffixRe     = regexp.MustCompile(`(?i)(?:[\(\[（【]\s*(?:19|20)\d{2}\s*[\)\]）】]|\s+(?:19|20)\d{2}$|\s*(?:S0?\d{1,2}|第\s*\d{1,2}\s*季)\s*$)`)
	singleEpRe      = regexp.MustCompile(`(?i)(?:S\d{1,2}E\d{1,3}|\bEP?\d{1,3}\b|第\s*\d{1,3}\s*集)`)
	packRangeHintRe = regexp.MustCompile(`(?i)(?:全\s*\d*\s*集|全集|合集|complete|pack|E\d{1,3}\s*[-~～]\s*E?\d{1,3}|第\s*\d+\s*[-~～]\s*\d+\s*集)`)
)

// BuildAutoDispatchDeps wires the unified request auto-dispatcher onto live
// plugins (HDHive / HHKan / TG Channel Monitor + studio_tg_items) and MoviePilot.
func BuildAutoDispatchDeps(
	dbReader *sql.DB,
	pluginsSvc *plugins.Service,
	mpClient moviepilot.Client,
	adminPublicBase string,
	buttonNotifier func(ctx context.Context, message string, buttons []map[string]string) error,
	plainNotifier func(ctx context.Context, message string) error,
) community.AutoDispatchDeps {
	adminBase := strings.TrimRight(strings.TrimSpace(adminPublicBase), "/")
	return community.AutoDispatchDeps{
		TransferHDHive: func(ctx context.Context, row map[string]any, mediaType string, dryRun bool) (map[string]any, error) {
			if pluginsSvc == nil {
				return nil, fmt.Errorf("plugins service unavailable")
			}
			return pluginsSvc.TransferHDHiveAuto(ctx, row, mediaType, dryRun)
		},
		SearchAndOfflineHHKan: func(ctx context.Context, mediaType, title, year string, season int, blocked []string, dryRun bool) (*community.AutoDispatchCloudHit, error) {
			return searchAndOfflineHHKan(ctx, pluginsSvc, mediaType, title, year, season, blocked, nil, dryRun)
		},
		SearchAndOfflineHHKanFollow: func(ctx context.Context, title, year string, season int, blocked []string, opts community.FollowDispatchOptions, dryRun bool) (*community.AutoDispatchCloudHit, error) {
			return searchAndOfflineHHKan(ctx, pluginsSvc, "tv", title, year, season, blocked, &opts, dryRun)
		},
		SearchAndTransferTG: func(ctx context.Context, tmdbID int64, mediaType, title, year string, season int, dryRun bool) (*community.AutoDispatchCloudHit, error) {
			return searchAndTransferTG(ctx, dbReader, pluginsSvc, tmdbID, mediaType, title, year, season, nil, dryRun)
		},
		SearchAndTransferTGFollow: func(ctx context.Context, tmdbID int64, title, year string, season int, opts community.FollowDispatchOptions, dryRun bool) (*community.AutoDispatchCloudHit, error) {
			return searchAndTransferTG(ctx, dbReader, pluginsSvc, tmdbID, "tv", title, year, season, &opts, dryRun)
		},
		PushMoviePilot: func(ctx context.Context, mediaType string, tmdbID int64, title, year string, season int) (string, error) {
			return pushMoviePilotIdempotent(ctx, mpClient, mediaType, tmdbID, title, year, season)
		},
		SendTransferNotice: func(ctx context.Context, providerLabel, displayTitle, searchTitle string, season int, ok bool, detail string) {
			sendAutoTransferNoticeAsync(ctx, adminBase, buttonNotifier, plainNotifier, providerLabel, displayTitle, searchTitle, season, ok, detail)
		},
	}
}

func pushMoviePilotIdempotent(ctx context.Context, mpClient moviepilot.Client, mediaType string, tmdbID int64, title, year string, season int) (string, error) {
	if mpClient == nil || !mpClient.Configured() {
		return "", fmt.Errorf("MoviePilot 未配置")
	}
	isMovie := strings.EqualFold(strings.TrimSpace(mediaType), "movie")
	mpType := "电视剧"
	mpSeason := season
	if isMovie {
		mpType = "电影"
		mpSeason = 0
	} else if mpSeason <= 0 {
		mpSeason = 1
	}
	// Check existing subscriptions first so re-running on an already-subscribed title succeeds idempotently.
	if subs, err := mpClient.ListSubscribes(ctx); err == nil {
		for _, sub := range subs {
			if sub.TMDBID != int(tmdbID) {
				continue
			}
			subMovie := strings.EqualFold(strings.TrimSpace(sub.Type), "movie") || strings.TrimSpace(sub.Type) == "电影"
			if subMovie != isMovie {
				continue
			}
			if !isMovie && sub.Season > 0 && sub.Season != mpSeason {
				continue
			}
			return "MoviePilot 已存在该订阅，已同步为自动下载中", nil
		}
	}
	res, err := mpClient.AddSubscribe(ctx, moviepilot.AddSubscribeRequest{
		Name:   strings.TrimSpace(title),
		Type:   mpType,
		Year:   strings.TrimSpace(year),
		TMDBID: int(tmdbID),
		Season: mpSeason,
	})
	if err != nil {
		lower := strings.ToLower(err.Error())
		if strings.Contains(lower, "已存在") || strings.Contains(lower, "already exist") || strings.Contains(lower, "duplicate") {
			return "MoviePilot 已存在该订阅，已同步为自动下载中", nil
		}
		return "", err
	}
	if res != nil && strings.TrimSpace(res.Message) != "" {
		return "已自动推送至 MoviePilot：" + strings.TrimSpace(res.Message), nil
	}
	return "网盘未命中，已自动推送至 MoviePilot 订阅", nil
}

func sendAutoTransferNoticeAsync(
	ctx context.Context,
	adminBase string,
	buttonNotifier func(ctx context.Context, message string, buttons []map[string]string) error,
	plainNotifier func(ctx context.Context, message string) error,
	providerLabel, displayTitle, searchTitle string,
	season int,
	ok bool,
	detail string,
) {
	if buttonNotifier == nil && plainNotifier == nil {
		return
	}
	heading := "<b>115 自动接单转存完成</b>"
	statusText := "已转存至 115，等待媒体入库"
	if !ok {
		heading = "<b>115 自动接单转存失败</b>"
		statusText = "转存失败"
	}
	lines := []string{
		heading,
		"来源：" + html.EscapeString(providerLabel),
		"标题：" + html.EscapeString(displayTitle),
	}
	if season > 0 {
		lines = append(lines, fmt.Sprintf("季数：S%02d", season))
	}
	lines = append(lines, "状态："+html.EscapeString(statusText))
	if d := strings.TrimSpace(detail); d != "" {
		lines = append(lines, "详情："+html.EscapeString(d))
	}
	msg := strings.Join(lines, "\n")

	go func() {
		notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		if buttonNotifier != nil && adminBase != "" {
			var buttons []map[string]string
			if ok {
				allURL := adminBase + "/requests_admin?filter=7"
				buttons = make([]map[string]string, 0, 2)
				if q := strings.TrimSpace(searchTitle); q != "" {
					buttons = append(buttons, map[string]string{
						"text": "查看该待入库工单",
						"url":  allURL + "&search=" + url.QueryEscape(q),
					})
				}
				buttons = append(buttons, map[string]string{
					"text": "全部待入库",
					"url":  allURL,
				})
			} else if q := strings.TrimSpace(searchTitle); q != "" {
				buttons = []map[string]string{
					{"text": "排查该工单", "url": adminBase + "/requests_admin?search=" + url.QueryEscape(q)},
					{"text": "前往工单大厅", "url": adminBase + "/requests_admin"},
				}
			} else {
				buttons = []map[string]string{
					{"text": "前往工单大厅排查", "url": adminBase + "/requests_admin"},
				}
			}
			_ = buttonNotifier(notifyCtx, msg, buttons)
			return
		}
		if plainNotifier != nil {
			_ = plainNotifier(notifyCtx, msg)
		}
	}()
}

type hhkanFollowCandidate struct {
	idx          int
	vodID        string
	rowTitle     string
	bt           plugins.HHKanBTItem
	cov          resources.EpisodeCoverage
	matched      []int
	candHeight   int
	overlapCount int
}

// effectiveHHKanCoverage determines episode coverage for an HHKan torrent row
// strictly from the torrent's own title (btName), never inferring episode ranges
// from VOD card status text (e.g. "更新至24集").
func effectiveHHKanCoverage(btName string, season int) resources.EpisodeCoverage {
	return resources.ParseEpisodeCoverage(btName, season)
}

func selectHHKanFollowCandidates(probed []map[string]any, wantNorm, year string, season int, blocked []string, opts community.FollowDispatchOptions) []hhkanFollowCandidate {
	if season <= 0 {
		season = 1
	}
	presentCount := len(opts.PresentEpisodes)
	candidates := make([]hhkanFollowCandidate, 0, 8)
	for _, row := range probed {
		if row["has_bt"] != true {
			continue
		}
		rowTitle, _ := row["title"].(string)
		rowYear, _ := row["year"].(string)
		rowType, _ := row["type"].(string)
		rowSourceType, _ := row["source_type"].(string)
		rowEpisodes, _ := row["episodes"].(string)
		rowTexts, _ := row["texts"].([]string)
		cardMeta := resources.HHKanMatchCandidate{
			CardTitle:      rowTitle,
			CardType:       rowType,
			CardSourceType: rowSourceType,
			CardYear:       rowYear,
			CardEpisodes:   rowEpisodes,
			CardTexts:      rowTexts,
		}
		if !hhkanTypeMatches("tv", rowType) || resources.CardHasMovieSignal(cardMeta) {
			continue
		}
		if !titlesMatchAuto(wantNorm, normalizeBaseTitleKey(rowTitle)) {
			continue
		}
		if year != "" && rowYear != "" && year != rowYear {
			continue
		}
		cardSeason, cardKnown := extractSeasonFromText(rowTitle)
		if cardKnown && cardSeason != season {
			continue
		}
		btItems, _ := row["bt_items"].([]plugins.HHKanBTItem)
		if len(btItems) == 0 {
			continue
		}
		idx, _ := row["i"].(int)
		vodID, _ := row["vodId"].(string)
		for _, bt := range btItems {
			if containsBlockedKeyword(bt.Name, blocked) {
				continue
			}
			if sNum, known := extractSeasonFromText(bt.Name); known {
				if sNum != season {
					continue
				}
			} else if season > 1 && !(cardKnown && cardSeason == season) {
				continue
			}
			effCov := effectiveHHKanCoverage(bt.Name, season)
			matched, ok := effCov.EvaluateFollowCoverage(opts.TargetEpisodes, presentCount, opts.SeriesEnded)
			if !ok {
				continue
			}
			yearInt, _ := strconv.Atoi(strings.TrimSpace(year))
			candMeta := cardMeta
			candMeta.Title = bt.Name
			candMeta.Filename = bt.Name
			candMeta.Year = rowYear
			// Follow tickets always have a TMDB ID; TMDB-backed short dramas are allowed per policy.
			if !resources.ValidateHHKanCandidate(resources.HHKanMatchTarget{
				Title:     rowTitle,
				MediaType: "tv",
				TMDBID:    1,
				Year:      yearInt,
				Season:    season,
			}, candMeta).Matched {
				continue
			}
			candHeight := resources.ParseResolutionHeight(bt.Name)
			if resources.WouldDowngradePresentEpisodes(effCov, candHeight, opts.PresentEpisodes, opts.PresentEpisodeHeights) {
				continue
			}
			if len(opts.SkipSlugs) > 0 {
				if mid := strings.TrimSpace(bt.MagnetID); mid != "" && mid != "0" {
					if _, skip := opts.SkipSlugs["hhkan:mid:"+mid]; skip {
						continue
					}
				}
				preSlug := resources.HHKanStableSlug(vodID, bt.MagnetID, "", rowTitle, bt.Name)
				if _, skip := opts.SkipSlugs[preSlug]; skip {
					continue
				}
			}
			overlap := effCov.OverlappingEpisodes(opts.PresentEpisodes)
			candidates = append(candidates, hhkanFollowCandidate{
				idx:          idx,
				vodID:        vodID,
				rowTitle:     rowTitle,
				bt:           bt,
				cov:          effCov,
				matched:      matched,
				candHeight:   candHeight,
				overlapCount: len(overlap),
			})
		}
	}
	slices.SortStableFunc(candidates, func(a, b hhkanFollowCandidate) int {
		if len(a.matched) != len(b.matched) {
			return len(b.matched) - len(a.matched)
		}
		if a.candHeight != b.candHeight {
			return b.candHeight - a.candHeight
		}
		if a.overlapCount != b.overlapCount {
			return a.overlapCount - b.overlapCount
		}
		return 0
	})
	return candidates
}

func searchAndOfflineHHKan(ctx context.Context, pluginsSvc *plugins.Service, mediaType, title, year string, season int, blocked []string, followOpts *community.FollowDispatchOptions, dryRun bool) (*community.AutoDispatchCloudHit, error) {
	if pluginsSvc == nil || strings.TrimSpace(title) == "" {
		return nil, nil
	}
	enabled, err := pluginsSvc.HHKanEnabled(ctx)
	if err != nil || !enabled {
		return nil, nil
	}
	res, err := pluginsSvc.HHKanSearchWithBT(ctx, title, 8, 4)
	if err != nil {
		return nil, err
	}
	probed, _ := res["probed"].([]map[string]any)
	wantNorm := normalizeBaseTitleKey(title)
	if wantNorm == "" {
		return nil, nil
	}

	if followOpts != nil {
		if season <= 0 {
			season = 1
		}
		candidates := selectHHKanFollowCandidates(probed, wantNorm, year, season, blocked, *followOpts)
		var lastErr error
		for _, cand := range candidates {
			var magRes map[string]any
			if strings.TrimSpace(cand.bt.MagnetID) != "" {
				magRes, err = pluginsSvc.HHKanMagnetByID(ctx, cand.bt.MagnetID)
			} else {
				magRes, err = pluginsSvc.HHKanMagnet(ctx, cand.idx, cand.bt.J)
			}
			if err != nil {
				lastErr = err
				continue
			}
			magnet, _ := magRes["magnet"].(string)
			magnet = strings.TrimSpace(magnet)
			if magnet == "" {
				continue
			}
			matched := cand.matched
			if magName, _ := magRes["name"].(string); strings.TrimSpace(magName) != "" {
				if containsBlockedKeyword(magName, blocked) {
					continue
				}
				detailCov := resources.ParseEpisodeCoverage(magName, season)
				if detailCov.HasOtherSeasonOnly {
					continue
				}
				effCov := cand.cov
				if len(detailCov.Episodes) > 0 {
					detailMatched := detailCov.MatchedEpisodes(followOpts.TargetEpisodes)
					if len(detailMatched) == 0 {
						continue
					}
					matched = detailMatched
					effCov = detailCov
				} else if detailCov.IsPartialIndicator && len(cand.cov.Episodes) == 0 {
					continue
				}
				effHeight := resources.ParseResolutionHeight(magName)
				if effHeight == 0 {
					effHeight = cand.candHeight
				}
				if resources.WouldDowngradePresentEpisodes(effCov, effHeight, followOpts.PresentEpisodes, followOpts.PresentEpisodeHeights) {
					continue
				}
			}
			slug := resources.HHKanStableSlug(cand.vodID, cand.bt.MagnetID, magnet, cand.rowTitle, cand.bt.Name)
			altSlug := ""
			if mid := strings.TrimSpace(cand.bt.MagnetID); mid != "" && mid != "0" {
				if mKey := "hhkan:mid:" + mid; mKey != slug {
					altSlug = mKey
				}
			}
			if len(followOpts.SkipSlugs) > 0 {
				if _, skip := followOpts.SkipSlugs[slug]; skip {
					continue
				}
				if altSlug != "" {
					if _, skip := followOpts.SkipSlugs[altSlug]; skip {
						continue
					}
				}
			}
			dr := dryRun
			offRes, err := pluginsSvc.TransferCloud115Offline(ctx, plugins.Cloud115OfflineRequest{
				URL:       magnet,
				MediaType: "tv",
				DryRun:    &dr,
			})
			if err != nil {
				return nil, err
			}
			if !dryRun && offRes["submitted"] != true {
				return nil, fmt.Errorf("115 未确认离线任务")
			}
			cat := plugins.Cloud115CategoryLeaf("tv")
			targetCID, _ := offRes["target_cid"].(string)
			return &community.AutoDispatchCloudHit{
				Provider:        "hhkan",
				Slug:            slug,
				AltSlug:         altSlug,
				Title:           firstNonEmptyWeb(cand.bt.Name, cand.rowTitle, title),
				TargetCID:       targetCID,
				Category:        cat,
				Score:           80,
				MatchedEpisodes: matched,
				Detail:          fmt.Sprintf("好好看磁力已提交 115 离线下载%s，等待媒体入库", categoryParen(cat)),
			}, nil
		}
		return nil, lastErr
	}

	yearInt, _ := strconv.Atoi(strings.TrimSpace(year))
	target := resources.HHKanMatchTarget{
		Title:     title,
		MediaType: mediaType,
		TMDBID:    1, // auto-dispatch tickets always carry a resolved TMDB ID
		Year:      yearInt,
		Season:    season,
	}
	if resources.IsUnreleasedFutureMovie(target) {
		return nil, nil
	}

	for _, row := range probed {
		if row["has_bt"] != true {
			continue
		}
		rowTitle, _ := row["title"].(string)
		rowYear, _ := row["year"].(string)
		rowType, _ := row["type"].(string)
		rowSourceType, _ := row["source_type"].(string)
		rowEpisodes, _ := row["episodes"].(string)
		rowTexts, _ := row["texts"].([]string)
		cardMeta := resources.HHKanMatchCandidate{
			CardTitle:      rowTitle,
			CardType:       rowType,
			CardSourceType: rowSourceType,
			CardYear:       rowYear,
			CardEpisodes:   rowEpisodes,
			CardTexts:      rowTexts,
		}
		cardOK, cardTitleMatched, _ := resources.ValidateHHKanCard(target, cardMeta)
		if !cardOK || !cardTitleMatched {
			continue
		}
		if !hhkanTypeMatches(mediaType, rowType) {
			continue
		}
		if !titlesMatchAuto(wantNorm, normalizeBaseTitleKey(rowTitle)) {
			continue
		}
		btItems, _ := row["bt_items"].([]plugins.HHKanBTItem)
		if len(btItems) == 0 {
			continue
		}
		strictBT := make([]plugins.HHKanBTItem, 0, len(btItems))
		for _, bt := range btItems {
			candMeta := cardMeta
			candMeta.Title = bt.Name
			candMeta.Filename = bt.Name
			candMeta.Year = rowYear
			if resources.ValidateHHKanCandidate(target, candMeta).Matched {
				strictBT = append(strictBT, bt)
			}
		}
		bestBT, ok := pickHHKanBTItem(strictBT, mediaType, season, blocked)
		if !ok {
			continue
		}
		idx, _ := row["i"].(int)
		vodID, _ := row["vodId"].(string)
		var magRes map[string]any
		if strings.TrimSpace(bestBT.MagnetID) != "" {
			magRes, err = pluginsSvc.HHKanMagnetByID(ctx, bestBT.MagnetID)
		} else {
			magRes, err = pluginsSvc.HHKanMagnet(ctx, idx, bestBT.J)
		}
		if err != nil {
			return nil, err
		}
		magnet, _ := magRes["magnet"].(string)
		magnet = strings.TrimSpace(magnet)
		if magnet == "" {
			continue
		}
		if magName, _ := magRes["name"].(string); strings.TrimSpace(magName) != "" {
			if containsBlockedKeyword(magName, blocked) {
				continue
			}
			magMeta := cardMeta
			magMeta.Title = magName
			magMeta.Filename = magName
			magMeta.Year = rowYear
			if !resources.ValidateHHKanCandidate(target, magMeta).Matched {
				continue
			}
		}
		dr := dryRun
		offRes, err := pluginsSvc.TransferCloud115Offline(ctx, plugins.Cloud115OfflineRequest{
			URL:       magnet,
			MediaType: mediaType,
			DryRun:    &dr,
		})
		if err != nil {
			return nil, err
		}
		if !dryRun && offRes["submitted"] != true {
			return nil, fmt.Errorf("115 未确认离线任务")
		}
		cat := plugins.Cloud115CategoryLeaf(mediaType)
		targetCID, _ := offRes["target_cid"].(string)
		slug := resources.HHKanStableSlug(vodID, bestBT.MagnetID, magnet, rowTitle, bestBT.Name)
		altSlug := ""
		if mid := strings.TrimSpace(bestBT.MagnetID); mid != "" && mid != "0" {
			if mKey := "hhkan:mid:" + mid; mKey != slug {
				altSlug = mKey
			}
		}
		return &community.AutoDispatchCloudHit{
			Provider:  "hhkan",
			Slug:      slug,
			AltSlug:   altSlug,
			Title:     firstNonEmptyWeb(bestBT.Name, rowTitle, title),
			TargetCID: targetCID,
			Category:  cat,
			Score:     80,
			Detail:    fmt.Sprintf("好好看磁力已提交 115 离线下载%s，等待媒体入库", categoryParen(cat)),
		}, nil
	}
	return nil, nil
}

func hhkanTypeMatches(wantMediaType, gotRowType string) bool {
	got := strings.ToLower(strings.TrimSpace(gotRowType))
	if got == "" {
		return true
	}
	isMovieRow := strings.Contains(got, "电影") || strings.Contains(got, "movie") || strings.Contains(got, "影片")
	isTVRow := strings.Contains(got, "剧") || strings.Contains(got, "动漫") || strings.Contains(got, "番") || strings.Contains(got, "综艺") || strings.Contains(got, "tv") || strings.Contains(got, "series")
	if strings.EqualFold(wantMediaType, "movie") {
		return !isTVRow || isMovieRow
	}
	if strings.EqualFold(wantMediaType, "tv") {
		return !isMovieRow || isTVRow
	}
	return true
}

func isSingleEpisodeOnlyName(name string) bool {
	return singleEpRe.MatchString(name) && !packRangeHintRe.MatchString(name)
}

func containsBlockedKeyword(name string, blocked []string) bool {
	if len(blocked) == 0 {
		return false
	}
	lower := strings.ToLower(name)
	for _, tok := range blocked {
		if tok != "" && strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

func pickHHKanBTItem(items []plugins.HHKanBTItem, mediaType string, season int, blocked []string) (plugins.HHKanBTItem, bool) {
	if len(items) == 0 {
		return plugins.HHKanBTItem{}, false
	}
	isTV := strings.EqualFold(mediaType, "tv")
	if isTV && season <= 0 {
		season = 1
	}
	filtered := make([]plugins.HHKanBTItem, 0, len(items))
	for _, it := range items {
		if containsBlockedKeyword(it.Name, blocked) {
			continue
		}
		if isTV {
			if isSingleEpisodeOnlyName(it.Name) {
				continue
			}
		} else {
			if resources.HasTVEpisodicSignal(it.Name) || resources.HasShortDramaSignal(it.Name) {
				continue
			}
		}
		filtered = append(filtered, it)
	}
	if len(filtered) == 0 {
		return plugins.HHKanBTItem{}, false
	}
	if isTV {
		for _, it := range filtered {
			if matched, known := extractSeasonFromText(it.Name); known && matched == season {
				return it, true
			}
		}
		// Only allow season-unmarked pack for Season 1; Season > 1 requires explicit season tag.
		if season == 1 {
			for _, it := range filtered {
				if _, known := extractSeasonFromText(it.Name); !known {
					return it, true
				}
			}
		}
		return plugins.HHKanBTItem{}, false
	}
	return filtered[0], true
}

type tgCloudCandidate struct {
	shareURL        string
	passcode        string
	title           string
	channel         string
	key             string
	matchedEpisodes []int
	candHeight      int
	overlapCount    int
	exactTMDB       bool
}

func searchAndTransferTG(ctx context.Context, dbReader *sql.DB, pluginsSvc *plugins.Service, tmdbID int64, mediaType, title, year string, season int, followOpts *community.FollowDispatchOptions, dryRun bool) (*community.AutoDispatchCloudHit, error) {
	if dbReader == nil || pluginsSvc == nil {
		return nil, nil
	}
	if followOpts != nil {
		if season <= 0 {
			season = 1
		}
		candidates := selectTGFollowCandidates(ctx, dbReader, tmdbID, title, year, season, *followOpts)
		var lastErr error
		for _, cand := range candidates {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			dr := dryRun
			trReq := plugins.Cloud115TransferRequest{
				ShareURL:       cand.shareURL,
				Passcode:       cand.passcode,
				MediaType:      mediaType,
				TMDBID:         tmdbID,
				Title:          title,
				Year:           year,
				TargetSeason:   season,
				TargetEpisodes: slices.Clone(cand.matchedEpisodes),
				DryRun:         &dr,
			}
			tr, err := pluginsSvc.TransferCloud115Link(ctx, trReq)
			if err != nil {
				lastErr = err
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				continue
			}
			if !dryRun && tr["transferred"] != true {
				lastErr = fmt.Errorf("TG 115 分享未确认转存")
				continue
			}
			cat := plugins.Cloud115CategoryLeaf(mediaType)
			targetCID, _ := tr["target_cid"].(string)
			matched := cand.matchedEpisodes
			if m, ok := tr["matched_episodes"].([]int); ok && len(m) > 0 {
				matched = m
			}
			urlKey := shareDedupeKey("115", cand.shareURL)
			slugKey := firstNonEmptyWeb(cand.key, urlKey)
			slug := "tg:" + slugKey
			altSlug := ""
			if urlKey != "" {
				if uSlug := "tg:" + urlKey; uSlug != slug {
					altSlug = uSlug
				}
			}
			return &community.AutoDispatchCloudHit{
				Provider:        "tg_monitor",
				Slug:            slug,
				AltSlug:         altSlug,
				Title:           firstNonEmptyWeb(cand.title, title),
				TargetCID:       targetCID,
				Category:        cat,
				Score:           85,
				MatchedEpisodes: matched,
				Detail:          fmt.Sprintf("TG 频道（%s）115 分享已转存%s，等待媒体入库", firstNonEmptyWeb(cand.channel, "监控"), categoryParen(cat)),
			}, nil
		}
		return nil, lastErr
	}

	cand := findTGCloudCandidate(ctx, dbReader, tmdbID, mediaType, title, year, season)
	if cand == nil {
		return nil, nil
	}
	dr := dryRun
	trReq := plugins.Cloud115TransferRequest{
		ShareURL:  cand.shareURL,
		Passcode:  cand.passcode,
		MediaType: mediaType,
		TMDBID:    tmdbID,
		Title:     title,
		Year:      year,
		DryRun:    &dr,
	}
	tr, err := pluginsSvc.TransferCloud115Link(ctx, trReq)
	if err != nil {
		return nil, err
	}
	if !dryRun && tr["transferred"] != true {
		return nil, fmt.Errorf("TG 115 分享未确认转存")
	}
	cat := plugins.Cloud115CategoryLeaf(mediaType)
	targetCID, _ := tr["target_cid"].(string)
	slugKey := firstNonEmptyWeb(cand.key, shareDedupeKey("115", cand.shareURL))
	return &community.AutoDispatchCloudHit{
		Provider:  "tg_monitor",
		Slug:      "tg:" + slugKey,
		Title:     firstNonEmptyWeb(cand.title, title),
		TargetCID: targetCID,
		Category:  cat,
		Score:     85,
		Detail:    fmt.Sprintf("TG 频道（%s）115 分享已转存%s，等待媒体入库", firstNonEmptyWeb(cand.channel, "监控"), categoryParen(cat)),
	}, nil
}

func findTGFollowCandidate(ctx context.Context, dbReader *sql.DB, tmdbID int64, title, year string, season int, opts community.FollowDispatchOptions) *tgCloudCandidate {
	cands := selectTGFollowCandidates(ctx, dbReader, tmdbID, title, year, season, opts)
	if len(cands) == 0 {
		return nil
	}
	return cands[0]
}

func selectTGFollowCandidates(ctx context.Context, dbReader *sql.DB, tmdbID int64, title, year string, season int, opts community.FollowDispatchOptions) []*tgCloudCandidate {
	wantNorm := normalizeBaseTitleKey(title)
	tmdbStr := strconv.FormatInt(tmdbID, 10)
	if season <= 0 {
		season = 1
	}
	presentCount := len(opts.PresentEpisodes)

	candidates := make([]*tgCloudCandidate, 0, 8)
	consider := func(exact bool, cand *tgCloudCandidate) {
		cand.exactTMDB = exact
		candidates = append(candidates, cand)
	}

	skipCandidate := func(key, u115 string) bool {
		if len(opts.SkipSlugs) == 0 {
			return false
		}
		urlKey := shareDedupeKey("115", u115)
		slugKey := firstNonEmptyWeb(key, urlKey)
		if _, skip := opts.SkipSlugs["tg:"+slugKey]; skip {
			return true
		}
		if _, skip := opts.SkipSlugs["tg:"+urlKey]; skip {
			return true
		}
		return false
	}

	filterRemainingEpisodes := func(key, u115 string, matched []int) []int {
		if len(matched) == 0 || len(opts.SkipSlugEpisodes) == 0 {
			return matched
		}
		urlKey := shareDedupeKey("115", u115)
		slugKey := firstNonEmptyWeb(key, urlKey)
		skipBySlug := opts.SkipSlugEpisodes["tg:"+slugKey]
		skipByURL := opts.SkipSlugEpisodes["tg:"+urlKey]
		if len(skipBySlug) == 0 && len(skipByURL) == 0 {
			return matched
		}
		out := make([]int, 0, len(matched))
		for _, ep := range matched {
			if _, ok := skipBySlug[ep]; ok {
				continue
			}
			if _, ok := skipByURL[ep]; ok {
				continue
			}
			out = append(out, ep)
		}
		return out
	}

	// 1. Check tg_channel_monitor_state (allowing single-episode AND covered packs).
	if rows, err := dbReader.QueryContext(ctx, `
		SELECT dedupe_key, channel, COALESCE(title,''), COALESCE(tmdb_id,''), COALESCE(season,0), COALESCE(episode,0), COALESCE(match_kind,''), COALESCE(share_url,'')
		FROM tg_channel_monitor_state
		WHERE share_url != ''
		ORDER BY updated_at DESC, rowid DESC LIMIT 300`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var key, channel, rTitle, rTMDB, rMatchKind, shareURL string
			var rSeason, rEpisode int
			if rows.Scan(&key, &channel, &rTitle, &rTMDB, &rSeason, &rEpisode, &rMatchKind, &shareURL) != nil {
				continue
			}
			u115 := tg115URLRe.FindString(shareURL)
			if u115 == "" || skipCandidate(key, u115) {
				continue
			}
			if rSeason == 0 {
				if parsed, ok := extractSeasonFromText(rTitle); ok {
					rSeason = parsed
				}
			}
			if (season > 1 && rSeason != season) || (rSeason > 0 && rSeason != season) {
				continue
			}
			var cov resources.EpisodeCoverage
			if rEpisode > 0 {
				cov = resources.EpisodeCoverage{Episodes: []int{rEpisode}, MaxEpisode: rEpisode}
			} else {
				cov = resources.ParseEpisodeCoverage(rTitle, season)
			}
			matched, ok := cov.EvaluateFollowCoverage(opts.TargetEpisodes, presentCount, opts.SeriesEnded)
			if !ok {
				continue
			}
			matched = filterRemainingEpisodes(key, u115, matched)
			if len(matched) == 0 {
				continue
			}
			candHeight := resources.ParseResolutionHeight(rTitle)
			if resources.WouldDowngradePresentEpisodes(cov, candHeight, opts.PresentEpisodes, opts.PresentEpisodeHeights) {
				continue
			}
			cand := &tgCloudCandidate{
				shareURL:        u115,
				title:           rTitle,
				channel:         channel,
				key:             key,
				matchedEpisodes: matched,
				candHeight:      candHeight,
				overlapCount:    len(cov.OverlappingEpisodes(opts.PresentEpisodes)),
			}
			rTMDB = strings.TrimSpace(rTMDB)
			if tmdbID > 0 && rTMDB != "" && rTMDB != "0" {
				if rTMDB == tmdbStr {
					consider(true, cand)
				}
				continue
			}
			if wantNorm != "" && titlesMatchAuto(wantNorm, normalizeBaseTitleKey(rTitle)) {
				consider(false, cand)
			}
		}
	}

	// 2. Check studio_tg_items.
	scanStudioFollow := func(query string, args []any, tmdbOnly bool) {
		rows, err := dbReader.QueryContext(ctx, query, args...)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var channel, shareKey, payloadRaw string
			if rows.Scan(&channel, &shareKey, &payloadRaw) != nil {
				continue
			}
			var p map[string]any
			if json.Unmarshal([]byte(payloadRaw), &p) != nil {
				continue
			}
			rawURL := firstNonEmptyWeb(nestedStr(p, "transfer", "full_url"), strVal(p["share_url"]))
			u115 := tg115URLRe.FindString(rawURL)
			if u115 == "" || skipCandidate(shareKey, u115) {
				continue
			}
			passcode := firstNonEmptyWeb(nestedStr(p, "transfer", "access_code"), strVal(p["access_code"]))
			pTitle := firstNonEmptyWeb(strVal(p["resource_name"]), strVal(p["title"]), nestedStr(p, "media", "title"))
			mediaTitle := firstNonEmptyWeb(nestedStr(p, "media", "title"), nestedStr(p, "tmdb_match", "matched_title"), pTitle)
			pType := strings.ToLower(firstNonEmptyWeb(nestedStr(p, "media", "media_type"), nestedStr(p, "tmdb_match", "type"), nestedStr(p, "parsed", "media_type")))
			if pType != "" && pType != "tv" {
				continue
			}
			pSeason := int(int64Val(nestedAny(p, "tmdb_match", "season")))
			if pSeason <= 0 {
				pSeason = int(int64Val(nestedAny(p, "parsed", "season")))
			}
			if pSeason <= 0 {
				if s2, ok := extractSeasonFromText(pTitle); ok {
					pSeason = s2
				}
			}
			if (season > 1 && pSeason != season) || (pSeason > 0 && pSeason != season) {
				continue
			}
			var cov resources.EpisodeCoverage
			if epNum := int(int64Val(nestedAny(p, "parsed", "episode"))); epNum > 0 {
				cov = resources.EpisodeCoverage{Episodes: []int{epNum}, MaxEpisode: epNum}
			} else {
				cov = resources.ParseEpisodeCoverage(pTitle+" "+strVal(p["remark"]), season)
			}
			matched, ok := cov.EvaluateFollowCoverage(opts.TargetEpisodes, presentCount, opts.SeriesEnded)
			if !ok {
				continue
			}
			matched = filterRemainingEpisodes(shareKey, u115, matched)
			if len(matched) == 0 {
				continue
			}
			candHeight := resources.ParseResolutionHeight(pTitle + " " + nestedStr(p, "parsed", "quality") + " " + strVal(p["remark"]))
			if resources.WouldDowngradePresentEpisodes(cov, candHeight, opts.PresentEpisodes, opts.PresentEpisodeHeights) {
				continue
			}
			cand := &tgCloudCandidate{
				shareURL:        u115,
				passcode:        passcode,
				title:           pTitle,
				channel:         channel,
				key:             shareKey,
				matchedEpisodes: matched,
				candHeight:      candHeight,
				overlapCount:    len(cov.OverlappingEpisodes(opts.PresentEpisodes)),
			}
			pTMDB := int64Val(nestedAny(p, "media", "tmdb_id"))
			if pTMDB <= 0 {
				pTMDB = int64Val(nestedAny(p, "tmdb_match", "id"))
			}
			if tmdbID > 0 && pTMDB > 0 {
				if pTMDB == tmdbID {
					consider(true, cand)
				}
				continue
			}
			if tmdbOnly {
				continue
			}
			if wantNorm != "" && titlesMatchAuto(wantNorm, normalizeBaseTitleKey(mediaTitle)) {
				pYear := firstNonEmptyWeb(nestedStr(p, "media", "year"), nestedStr(p, "parsed", "year"))
				if year == "" || pYear == "" || year == pYear {
					consider(false, cand)
				}
			}
		}
	}

	if tmdbID > 0 {
		scanStudioFollow(`
			SELECT channel, COALESCE(share_key, id, ''), payload
			FROM studio_tg_items
			WHERE payload != '' AND payload LIKE ?
			ORDER BY updated_at DESC, created_at DESC LIMIT 100`, []any{"%" + tmdbStr + "%"}, true)
	}
	scanStudioFollow(`
		SELECT channel, COALESCE(share_key, id, ''), payload
		FROM studio_tg_items
		WHERE payload != ''
		ORDER BY updated_at DESC, created_at DESC LIMIT 500`, nil, false)

	slices.SortStableFunc(candidates, func(a, b *tgCloudCandidate) int {
		if a.exactTMDB != b.exactTMDB {
			if a.exactTMDB {
				return -1
			}
			return 1
		}
		if len(a.matchedEpisodes) != len(b.matchedEpisodes) {
			return len(b.matchedEpisodes) - len(a.matchedEpisodes)
		}
		if a.candHeight != b.candHeight {
			return b.candHeight - a.candHeight
		}
		if a.overlapCount != b.overlapCount {
			return a.overlapCount - b.overlapCount
		}
		return 0
	})

	deduped := make([]*tgCloudCandidate, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, cand := range candidates {
		shareKey := firstNonEmptyWeb(shareDedupeKey("115", cand.shareURL), cand.key)
		if shareKey != "" {
			if _, exists := seen[shareKey]; exists {
				continue
			}
			seen[shareKey] = struct{}{}
		}
		deduped = append(deduped, cand)
	}
	return deduped
}

func findTGCloudCandidate(ctx context.Context, dbReader *sql.DB, tmdbID int64, mediaType, title, year string, season int) *tgCloudCandidate {
	wantNorm := normalizeBaseTitleKey(title)
	tmdbStr := strconv.FormatInt(tmdbID, 10)
	isTV := strings.EqualFold(mediaType, "tv")
	if isTV && season <= 0 {
		season = 1
	}

	// 1. Check tg_channel_monitor_state using real schema (PK is dedupe_key, no id column).
	if rows, err := dbReader.QueryContext(ctx, `
		SELECT dedupe_key, channel, COALESCE(title,''), COALESCE(tmdb_id,''), COALESCE(season,0), COALESCE(episode,0), COALESCE(match_kind,''), COALESCE(share_url,'')
		FROM tg_channel_monitor_state
		WHERE share_url != ''
		ORDER BY updated_at DESC, rowid DESC LIMIT 300`); err == nil {
		defer rows.Close()
		var titleFallback *tgCloudCandidate
		for rows.Next() {
			var key, channel, rTitle, rTMDB, rMatchKind, shareURL string
			var rSeason, rEpisode int
			if rows.Scan(&key, &channel, &rTitle, &rTMDB, &rSeason, &rEpisode, &rMatchKind, &shareURL) != nil {
				continue
			}
			u115 := tg115URLRe.FindString(shareURL)
			if u115 == "" {
				continue
			}
			// Exclude single-episode monitor records when fulfilling a movie or full-season request.
			if rEpisode > 0 {
				continue
			}
			if !isTV {
				// Prevent TMDB movie/tv namespace collisions: movies must not match TV gap or season-tagged rows.
				if rSeason > 0 || strings.EqualFold(rMatchKind, "gap") || isSingleEpisodeOnlyName(rTitle) {
					continue
				}
			} else {
				if isSingleEpisodeOnlyName(rTitle) {
					continue
				}
				if rSeason == 0 {
					if parsed, ok := extractSeasonFromText(rTitle); ok {
						rSeason = parsed
					}
				}
				if season > 1 && rSeason != season {
					continue
				}
				if rSeason > 0 && rSeason != season {
					continue
				}
			}
			rTMDB = strings.TrimSpace(rTMDB)
			if tmdbID > 0 && rTMDB != "" && rTMDB != "0" {
				if rTMDB == tmdbStr {
					return &tgCloudCandidate{shareURL: u115, title: rTitle, channel: channel, key: key}
				}
				// Candidate has an explicit different TMDB ID: never fall through to title fallback!
				continue
			}
			if titleFallback == nil && wantNorm != "" && titlesMatchAuto(wantNorm, normalizeBaseTitleKey(rTitle)) {
				titleFallback = &tgCloudCandidate{shareURL: u115, title: rTitle, channel: channel, key: key}
			}
		}
		if titleFallback != nil {
			return titleFallback
		}
	}

	// 2. Check studio_tg_items (targeted TMDB LIKE pass first so older rows beyond 500 aren't missed,
	//    then recent 500 pass for title fallback).
	if tmdbID > 0 {
		if cand := scanStudioTGItems(ctx, dbReader, `
			SELECT channel, COALESCE(share_key, id, ''), payload
			FROM studio_tg_items
			WHERE payload != '' AND payload LIKE ?
			ORDER BY updated_at DESC, created_at DESC LIMIT 100`,
			[]any{"%" + tmdbStr + "%"}, tmdbID, isTV, mediaType, wantNorm, year, season, true); cand != nil {
			return cand
		}
	}
	return scanStudioTGItems(ctx, dbReader, `
		SELECT channel, COALESCE(share_key, id, ''), payload
		FROM studio_tg_items
		WHERE payload != ''
		ORDER BY updated_at DESC, created_at DESC LIMIT 500`,
		nil, tmdbID, isTV, mediaType, wantNorm, year, season, false)
}

func scanStudioTGItems(ctx context.Context, dbReader *sql.DB, query string, args []any, tmdbID int64, isTV bool, mediaType, wantNorm, year string, season int, tmdbOnly bool) *tgCloudCandidate {
	rows, err := dbReader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var titleFallback *tgCloudCandidate
	for rows.Next() {
		var channel, shareKey, payloadRaw string
		if rows.Scan(&channel, &shareKey, &payloadRaw) != nil {
			continue
		}
		var p map[string]any
		if json.Unmarshal([]byte(payloadRaw), &p) != nil {
			continue
		}
		rawURL := firstNonEmptyWeb(
			nestedStr(p, "transfer", "full_url"),
			strVal(p["share_url"]),
		)
		u115 := tg115URLRe.FindString(rawURL)
		if u115 == "" {
			continue
		}
		passcode := firstNonEmptyWeb(
			nestedStr(p, "transfer", "access_code"),
			strVal(p["access_code"]),
		)
		pTitle := firstNonEmptyWeb(strVal(p["resource_name"]), strVal(p["title"]), nestedStr(p, "media", "title"))
		mediaTitle := firstNonEmptyWeb(nestedStr(p, "media", "title"), nestedStr(p, "tmdb_match", "matched_title"), pTitle)
		pType := strings.ToLower(firstNonEmptyWeb(nestedStr(p, "media", "media_type"), nestedStr(p, "tmdb_match", "type"), nestedStr(p, "parsed", "media_type")))
		if pType != "" && mediaType != "" && pType != strings.ToLower(mediaType) {
			continue
		}
		if strings.TrimSpace(nestedStr(p, "parsed", "episode")) != "" || (isTV && isSingleEpisodeOnlyName(pTitle)) {
			continue
		}
		if isTV {
			pSeason := int(int64Val(nestedAny(p, "tmdb_match", "season")))
			if pSeason <= 0 {
				pSeason = int(int64Val(nestedAny(p, "parsed", "season")))
			}
			if pSeason <= 0 {
				if s2, ok := extractSeasonFromText(pTitle); ok {
					pSeason = s2
				}
			}
			if season > 1 && pSeason != season {
				continue
			}
			if pSeason > 0 && pSeason != season {
				continue
			}
		}
		pTMDB := int64Val(nestedAny(p, "media", "tmdb_id"))
		if pTMDB <= 0 {
			pTMDB = int64Val(nestedAny(p, "tmdb_match", "id"))
		}
		cand := &tgCloudCandidate{
			shareURL: u115,
			passcode: passcode,
			title:    pTitle,
			channel:  channel,
			key:      shareKey,
		}
		if tmdbID > 0 && pTMDB > 0 {
			if pTMDB == tmdbID {
				return cand
			}
			// Explicit conflicting TMDB ID: never fall through to title matching.
			continue
		}
		if tmdbOnly {
			continue
		}
		if titleFallback == nil && wantNorm != "" && titlesMatchAuto(wantNorm, normalizeBaseTitleKey(mediaTitle)) {
			pYear := firstNonEmptyWeb(nestedStr(p, "media", "year"), nestedStr(p, "parsed", "year"))
			if year == "" || pYear == "" || year == pYear {
				titleFallback = cand
			}
		}
	}
	return titleFallback
}

// normalizeBaseTitleKey strips trailing year/season markers then keeps only lowercase letters & digits.
func normalizeBaseTitleKey(s string) string {
	trimmed := strings.TrimSpace(s)
	for i := 0; i < 3; i++ {
		next := strings.TrimSpace(titleSuffixRe.ReplaceAllString(trimmed, ""))
		if next == trimmed {
			break
		}
		trimmed = next
	}
	var b strings.Builder
	for _, r := range strings.ToLower(trimmed) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// titlesMatchAuto requires exact normalized title equality in unattended auto-dispatch
// to eliminate false-positive substring transfers (e.g. "英雄" matching "射雕英雄传").
func titlesMatchAuto(want, got string) bool {
	return want != "" && got != "" && want == got
}

func isASCIIAlphaNumWeb(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func parseChineseSeasonNumWeb(value string) int {
	for i, name := range []string{
		"一", "二", "三", "四", "五", "六", "七", "八", "九", "十",
		"十一", "十二", "十三", "十四", "十五", "十六", "十七", "十八", "十九", "二十",
	} {
		if value == name {
			return i + 1
		}
	}
	return 0
}

func extractSeasonFromText(s string) (int, bool) {
	for _, loc := range tgSeasonSRe.FindAllStringSubmatchIndex(s, -1) {
		if loc[0] > 0 && isASCIIAlphaNumWeb(s[loc[0]-1]) {
			continue
		}
		if loc[1] < len(s) && isASCIIAlphaNumWeb(s[loc[1]]) {
			if !((s[loc[1]] == 'E' || s[loc[1]] == 'e') && loc[1]+1 < len(s) && s[loc[1]+1] >= '0' && s[loc[1]+1] <= '9') {
				continue
			}
		}
		if n, err := strconv.Atoi(s[loc[2]:loc[3]]); err == nil && n > 0 {
			return n, true
		}
	}
	for _, loc := range tgSeasonWordRe.FindAllStringSubmatchIndex(s, -1) {
		if loc[0] > 0 && isASCIIAlphaNumWeb(s[loc[0]-1]) {
			continue
		}
		if loc[1] < len(s) && isASCIIAlphaNumWeb(s[loc[1]]) {
			continue
		}
		if n, err := strconv.Atoi(s[loc[2]:loc[3]]); err == nil && n > 0 {
			return n, true
		}
	}
	if m := tgSeasonCNDigitRe.FindStringSubmatch(s); len(m) >= 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n, true
		}
	}
	if m := tgSeasonCNWordRe.FindStringSubmatch(s); len(m) >= 2 {
		if n := parseChineseSeasonNumWeb(m[1]); n > 0 {
			return n, true
		}
	}
	return 0, false
}

func categoryParen(cat string) string {
	if cat == "" {
		return ""
	}
	return "（" + cat + "）"
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	s, ok := v.(string)
	if ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func nestedAny(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func nestedStr(m map[string]any, keys ...string) string {
	return strVal(nestedAny(m, keys...))
}

func int64Val(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	default:
		return 0
	}
}
