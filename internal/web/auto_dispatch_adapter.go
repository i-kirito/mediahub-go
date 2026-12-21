package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/gateway/moviepilot"
)

var (
	// Strictly stop query matching at ASCII URL-safe query characters so adjacent
	// Chinese punctuation (e.g. "，" / "（提取码）") is never swallowed into passcode.
	tg115URLRe      = regexp.MustCompile(`https?://(?:www\.)?(?:115\.com|115cdn\.com|anxia\.com)/s/[A-Za-z0-9_-]+(?:\?[A-Za-z0-9_=&%-]+)?`)
	tgSeasonRe      = regexp.MustCompile(`(?i)(?:S0?(\d{1,2})|第\s*(\d{1,2})\s*季)`)
	titleSuffixRe   = regexp.MustCompile(`(?i)(?:[\(\[（【]\s*(?:19|20)\d{2}\s*[\)\]）】]|\s+(?:19|20)\d{2}$|\s*(?:S0?\d{1,2}|第\s*\d{1,2}\s*季)\s*$)`)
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
			return searchAndOfflineHHKan(ctx, pluginsSvc, mediaType, title, year, season, blocked, dryRun)
		},
		SearchAndTransferTG: func(ctx context.Context, tmdbID int64, mediaType, title, year string, season int, dryRun bool) (*community.AutoDispatchCloudHit, error) {
			return searchAndTransferTG(ctx, dbReader, pluginsSvc, tmdbID, mediaType, title, year, season, dryRun)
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

func searchAndOfflineHHKan(ctx context.Context, pluginsSvc *plugins.Service, mediaType, title, year string, season int, blocked []string, dryRun bool) (*community.AutoDispatchCloudHit, error) {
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
	for _, row := range probed {
		if row["has_bt"] != true {
			continue
		}
		rowTitle, _ := row["title"].(string)
		rowYear, _ := row["year"].(string)
		rowType, _ := row["type"].(string)
		if !hhkanTypeMatches(mediaType, rowType) {
			continue
		}
		if !titlesMatchAuto(wantNorm, normalizeBaseTitleKey(rowTitle)) {
			continue
		}
		if year != "" && rowYear != "" && year != rowYear {
			continue
		}
		btItems, _ := row["bt_items"].([]plugins.HHKanBTItem)
		if len(btItems) == 0 {
			continue
		}
		bestBT, ok := pickHHKanBTItem(btItems, mediaType, season, blocked)
		if !ok {
			continue
		}
		idx, _ := row["i"].(int)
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
		return &community.AutoDispatchCloudHit{
			Provider:  "hhkan",
			Slug:      fmt.Sprintf("hhkan:%d:%d", idx, bestBT.J),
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
		if isTV && isSingleEpisodeOnlyName(it.Name) {
			continue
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
	shareURL string
	passcode string
	title    string
	channel  string
	key      string
}

func searchAndTransferTG(ctx context.Context, dbReader *sql.DB, pluginsSvc *plugins.Service, tmdbID int64, mediaType, title, year string, season int, dryRun bool) (*community.AutoDispatchCloudHit, error) {
	if dbReader == nil || pluginsSvc == nil {
		return nil, nil
	}
	cand := findTGCloudCandidate(ctx, dbReader, tmdbID, mediaType, title, year, season)
	if cand == nil {
		return nil, nil
	}
	dr := dryRun
	tr, err := pluginsSvc.TransferCloud115Link(ctx, plugins.Cloud115TransferRequest{
		ShareURL:  cand.shareURL,
		Passcode:  cand.passcode,
		MediaType: mediaType,
		TMDBID:    tmdbID,
		Title:     title,
		Year:      year,
		DryRun:    &dr,
	})
	if err != nil {
		return nil, err
	}
	if !dryRun && tr["transferred"] != true {
		return nil, fmt.Errorf("TG 115 分享未确认转存")
	}
	cat := plugins.Cloud115CategoryLeaf(mediaType)
	targetCID, _ := tr["target_cid"].(string)
	return &community.AutoDispatchCloudHit{
		Provider:  "tg_monitor",
		Slug:      "tg:" + cand.key,
		Title:     firstNonEmptyWeb(cand.title, title),
		TargetCID: targetCID,
		Category:  cat,
		Score:     85,
		Detail:    fmt.Sprintf("TG 频道（%s）115 分享已转存%s，等待媒体入库", firstNonEmptyWeb(cand.channel, "监控"), categoryParen(cat)),
	}, nil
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

func extractSeasonFromText(s string) (int, bool) {
	m := tgSeasonRe.FindStringSubmatch(s)
	if len(m) < 3 {
		return 0, false
	}
	raw := firstNonEmptyWeb(m[1], m[2])
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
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
