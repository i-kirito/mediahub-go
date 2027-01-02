package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
)

var (
	tgQuarkURLRe     = regexp.MustCompile(`https?://(?:www\.)?(?:pan\.quark\.cn|quark\.cn)/s/[A-Za-z0-9_-]+(?:\?[A-Za-z0-9_=&%-]+)?`)
	validSharePathRe = regexp.MustCompile(`^/s/[A-Za-z0-9_-]+/?$`)
)

// NewHHKanMultiSearcher exposes 好好看 (hhkan) BT resources as a resources.Searcher
// for concurrent multi-source search in /requests_admin.
func NewHHKanMultiSearcher(svc *plugins.Service) resources.Searcher {
	if svc == nil {
		return nil
	}
	return func(ctx context.Context, q resources.Query) ([]map[string]any, error) {
		title := strings.TrimSpace(q.Title)
		if title == "" {
			return nil, resources.NoMatch
		}
		enabled, err := svc.HHKanEnabled(ctx)
		if err != nil {
			return nil, resources.Failed
		}
		if !enabled {
			return nil, resources.Disabled
		}
		limit := q.Limit
		if limit <= 0 {
			limit = 20
		}
		res, err := svc.HHKanSearchWithBT(ctx, title, 8, 5)
		if err != nil {
			return nil, err
		}
		probed, _ := res["probed"].([]map[string]any)
		mediaType := strings.ToLower(strings.TrimSpace(q.MediaType))
		isTV := mediaType == "tv"
		wantSeason := q.Season
		target := resources.HHKanMatchTarget{
			Title:         title,
			OriginalTitle: strings.TrimSpace(q.OriginalTitle),
			Aliases:       q.Aliases,
			MediaType:     mediaType,
			TMDBID:        int64(q.TMDBID),
			Year:          q.Year,
			Season:        wantSeason,
		}
		if resources.IsUnreleasedFutureMovie(target) {
			return nil, resources.NoMatch
		}
		allowForeignCard := resources.TargetHasForeignAlias(target)
		out := make([]map[string]any, 0, limit)
		seenSlug := make(map[string]struct{}, limit)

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
			if !cardOK || (!cardTitleMatched && !allowForeignCard) {
				continue
			}
			idx, _ := row["i"].(int)
			vodID, _ := row["vodId"].(string)
			btItems, _ := row["bt_items"].([]plugins.HHKanBTItem)
			for _, b := range btItems {
				if isTV && wantSeason > 0 {
					if sNum, known := extractSeasonFromText(b.Name); known && sNum != wantSeason {
						continue
					}
				}
				displayTitle := strings.TrimSpace(fmt.Sprintf("%s%s", rowTitle, hhkanSuffix(b.Name, rowTitle)))
				if displayTitle == "" {
					displayTitle = firstNonEmptyWeb(b.Name, rowTitle, title)
				}
				candMeta := cardMeta
				candMeta.Title = displayTitle
				candMeta.Filename = b.Name
				candMeta.Year = rowYear
				if !resources.ValidateHHKanCandidate(target, candMeta).Matched {
					continue
				}
				slug := resources.HHKanStableSlug(vodID, b.MagnetID, "", rowTitle, b.Name)
				if _, dup := seenSlug[slug]; dup {
					continue
				}
				seenSlug[slug] = struct{}{}
				remarkParts := make([]string, 0, 4)
				if rowYear != "" {
					remarkParts = append(remarkParts, rowYear)
				}
				if rowType != "" {
					remarkParts = append(remarkParts, rowType)
				}
				if rowEpisodes != "" {
					remarkParts = append(remarkParts, rowEpisodes)
				}
				if b.Name != "" && b.Name != displayTitle {
					remarkParts = append(remarkParts, b.Name)
				}
				out = append(out, map[string]any{
					"provider":         resources.HHKan,
					"slug":             slug,
					"vod_id":           strings.TrimSpace(vodID),
					"idx":              idx,
					"j":                b.J,
					"magnet_id":        strings.TrimSpace(b.MagnetID),
					"title":            displayTitle,
					"filename":         b.Name,
					"year":             rowYear,
					"card_title":       rowTitle,
					"card_type":        rowType,
					"card_year":        rowYear,
					"card_episodes":    rowEpisodes,
					"share_size":       firstNonEmptyWeb(b.Size, "磁力资源"),
					"pan_type":         "magnet",
					"resource_kind":    "magnet",
					"remark":           strings.Join(remarkParts, " · "),
					"is_unlocked":      true,
					"unlock_points":    0,
					"validate_status":  "valid",
					"video_resolution": extractResolutionTags(b.Name),
				})
				if len(out) >= limit {
					return out, nil
				}
			}
		}
		if len(out) == 0 {
			return nil, resources.NoMatch
		}
		return out, nil
	}
}

// NewTGMultiSearcher exposes Telegram channel monitor & studio TG indexed shares
// (115 & Quark links) as a resources.Searcher for concurrent multi-source search.
func NewTGMultiSearcher(dbReader *sql.DB, svc *plugins.Service) resources.Searcher {
	if dbReader == nil {
		return nil
	}
	return func(ctx context.Context, q resources.Query) ([]map[string]any, error) {
		pluginDisabled := false
		if svc != nil {
			if def, err := svc.GetPlugin(ctx, "tg_channel_monitor"); err == nil && !def.Enabled {
				pluginDisabled = true
			}
		}
		items, err := searchTGMultiRows(ctx, dbReader, q)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			if pluginDisabled {
				return nil, resources.Disabled
			}
			return nil, resources.NoMatch
		}
		return items, nil
	}
}

func shareDedupeKey(panType, rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err == nil {
		cleanPath := strings.TrimRight(strings.TrimSpace(u.Path), "/")
		if cleanPath != "" {
			return panType + ":" + cleanPath
		}
	}
	return panType + ":" + strings.TrimSpace(rawURL)
}

func searchTGMultiRows(ctx context.Context, dbReader *sql.DB, q resources.Query) ([]map[string]any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 20
	}
	wantNorm := normalizeBaseTitleKey(q.Title)
	tmdbID := int64(q.TMDBID)
	tmdbStr := ""
	if tmdbID > 0 {
		tmdbStr = strconv.FormatInt(tmdbID, 10)
	}
	mediaType := strings.ToLower(strings.TrimSpace(q.MediaType))
	isTV := mediaType == "tv"
	wantSeason := q.Season

	seenIdx := make(map[string]map[string]any, limit)
	exact := make([]map[string]any, 0, limit)
	loose := make([]map[string]any, 0, limit)

	appendRow := func(isExact bool, shareURL, passcode, panType, title, channel, size, key, remark string) {
		shareURL = strings.TrimSpace(shareURL)
		passcode = strings.TrimSpace(passcode)
		if shareURL == "" {
			return
		}
		dKey := shareDedupeKey(panType, shareURL)
		if existing, dup := seenIdx[dKey]; dup {
			// Merge richer metadata (especially passcode / size from studio_tg_items) onto existing row.
			if passcode != "" && strVal(existing["passcode"]) == "" {
				existing["passcode"] = passcode
				if curRem := strVal(existing["remark"]); !strings.Contains(curRem, "含提取码") {
					if curRem != "" {
						existing["remark"] = curRem + " · 含提取码"
					} else {
						existing["remark"] = "含提取码"
					}
				}
			}
			if size != "" && (strVal(existing["share_size"]) == "" || strVal(existing["share_size"]) == "网盘分享") {
				existing["share_size"] = size
			}
			return
		}
		slug := "tg:" + firstNonEmptyWeb(key, dKey)
		row := map[string]any{
			"provider":         resources.TGMonitor,
			"slug":             slug,
			"title":            firstNonEmptyWeb(title, q.Title, "TG 网盘分享"),
			"share_url":        shareURL,
			"passcode":         passcode,
			"channel":          strings.TrimSpace(channel),
			"share_size":       firstNonEmptyWeb(size, "网盘分享"),
			"pan_type":         panType,
			"resource_kind":    panType,
			"remark":           remark,
			"is_unlocked":      true,
			"unlock_points":    0,
			"validate_status":  "valid",
			"video_resolution": extractResolutionTags(title + " " + remark),
		}
		if channel != "" {
			row["user"] = map[string]any{"username": "@" + strings.TrimPrefix(channel, "@")}
		}
		seenIdx[dKey] = row
		if isExact {
			exact = append(exact, row)
		} else {
			loose = append(loose, row)
		}
	}

	seasonCompatible := func(gotSeason int, rowTitle string) bool {
		if !isTV || wantSeason <= 0 {
			return true
		}
		if gotSeason <= 0 {
			if s2, ok := extractSeasonFromText(rowTitle); ok {
				gotSeason = s2
			}
		}
		if gotSeason > 0 && gotSeason != wantSeason {
			return false
		}
		if wantSeason > 1 && gotSeason == 0 {
			return false
		}
		return true
	}

	scanMonitor := func(query string, args []any) error {
		rows, err := dbReader.QueryContext(ctx, query, args...)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isMissingTableErr(err) {
				return nil
			}
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key, channel, rTitle, rTMDB, rMatchKind, shareURL string
			var rSeason, rEpisode int
			if rows.Scan(&key, &channel, &rTitle, &rTMDB, &rSeason, &rEpisode, &rMatchKind, &shareURL) != nil {
				continue
			}
			u, panType := extractTGShareURL(shareURL)
			if u == "" {
				continue
			}
			parsedSeason, hasSeasonTag := extractSeasonFromText(rTitle)
			if rSeason <= 0 && hasSeasonTag {
				rSeason = parsedSeason
			}
			if mediaType == "movie" {
				if rSeason > 0 || rEpisode > 0 || strings.EqualFold(rMatchKind, "gap") || isSingleEpisodeOnlyName(rTitle) {
					continue
				}
			} else if isTV {
				if !seasonCompatible(rSeason, rTitle) {
					continue
				}
			}
			rTMDB = strings.TrimSpace(rTMDB)
			gotNorm := normalizeBaseTitleKey(rTitle)
			if tmdbID > 0 && rTMDB != "" && rTMDB != "0" {
				if rTMDB != tmdbStr {
					continue
				}
				// Guard against Movie/TV TMDB ID namespace collisions when titles clearly diverge.
				if wantNorm != "" && gotNorm != "" && !titlesMatchManual(wantNorm, gotNorm) {
					continue
				}
				rem := buildTGRemark(channel, "", rSeason, rEpisode, "")
				appendRow(true, u, "", panType, rTitle, channel, "", key, rem)
				continue
			}
			if wantNorm != "" && gotNorm != "" && titlesMatchManual(wantNorm, gotNorm) {
				rem := buildTGRemark(channel, "", rSeason, rEpisode, "")
				appendRow(gotNorm == wantNorm, u, "", panType, rTitle, channel, "", key, rem)
			}
		}
		return rows.Err()
	}

	// 1a. Targeted TMDB lookup on tg_channel_monitor_state (no 400-row recency truncation)
	if tmdbID > 0 {
		if err := scanMonitor(`
			SELECT dedupe_key, channel, COALESCE(title,''), COALESCE(tmdb_id,''), COALESCE(season,0), COALESCE(episode,0), COALESCE(match_kind,''), COALESCE(share_url,'')
			FROM tg_channel_monitor_state
			WHERE share_url != '' AND tmdb_id = ?
			ORDER BY updated_at DESC, rowid DESC LIMIT 100`, []any{tmdbStr}); err != nil {
			return nil, err
		}
	}
	// 1b. Recent rows title pass
	if err := scanMonitor(`
		SELECT dedupe_key, channel, COALESCE(title,''), COALESCE(tmdb_id,''), COALESCE(season,0), COALESCE(episode,0), COALESCE(match_kind,''), COALESCE(share_url,'')
		FROM tg_channel_monitor_state
		WHERE share_url != ''
		ORDER BY updated_at DESC, rowid DESC LIMIT 400`, nil); err != nil {
		return nil, err
	}

	// 2. Query studio_tg_items (exact json_extract TMDB pass + recent 500 title pass)
	scanStudio := func(query string, args []any, tmdbOnly bool) error {
		rows, err := dbReader.QueryContext(ctx, query, args...)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if isMissingTableErr(err) {
				return nil
			}
			return err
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
			rawURL := firstNonEmptyWeb(
				nestedStr(p, "transfer", "full_url"),
				strVal(p["share_url"]),
			)
			u, panType := extractTGShareURL(rawURL)
			if u == "" {
				continue
			}
			passcode := firstNonEmptyWeb(
				nestedStr(p, "transfer", "access_code"),
				strVal(p["access_code"]),
			)
			pTitle := firstNonEmptyWeb(strVal(p["resource_name"]), strVal(p["title"]), nestedStr(p, "media", "title"))
			mediaTitle := firstNonEmptyWeb(nestedStr(p, "media", "title"), nestedStr(p, "tmdb_match", "matched_title"), pTitle)
			pType := strings.ToLower(firstNonEmptyWeb(nestedStr(p, "media", "media_type"), nestedStr(p, "tmdb_match", "type"), nestedStr(p, "parsed", "media_type")))
			if pType != "" && mediaType != "" && pType != mediaType {
				continue
			}
			pTMDB := int64Val(nestedAny(p, "media", "tmdb_id"))
			if pTMDB <= 0 {
				pTMDB = int64Val(nestedAny(p, "tmdb_match", "id"))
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
			if mediaType == "movie" && (pSeason > 0 || isSingleEpisodeOnlyName(pTitle)) {
				continue
			}
			if isTV && !seasonCompatible(pSeason, pTitle) {
				continue
			}
			pSize := firstNonEmptyWeb(strVal(p["size"]), nestedStr(p, "parsed", "size"))
			extra := firstNonEmptyWeb(strVal(p["remark"]), nestedStr(p, "parsed", "quality"))
			rem := buildTGRemark(channel, passcode, pSeason, 0, extra)

			if tmdbID > 0 && pTMDB > 0 {
				if pTMDB != tmdbID {
					continue
				}
				appendRow(true, u, passcode, panType, pTitle, channel, pSize, shareKey, rem)
				continue
			}
			if tmdbOnly {
				continue
			}
			gotNorm := normalizeBaseTitleKey(mediaTitle)
			if gotNorm == "" {
				gotNorm = normalizeBaseTitleKey(pTitle)
			}
			if wantNorm != "" && gotNorm != "" && titlesMatchManual(wantNorm, gotNorm) {
				appendRow(gotNorm == wantNorm, u, passcode, panType, pTitle, channel, pSize, shareKey, rem)
			}
		}
		return rows.Err()
	}

	if tmdbID > 0 {
		if err := scanStudio(`
			SELECT channel, COALESCE(share_key, id, ''), payload
			FROM studio_tg_items
			WHERE payload != ''
			  AND (
				CAST(json_extract(payload, '$.media.tmdb_id') AS TEXT) = ?
				OR CAST(json_extract(payload, '$.tmdb_match.id') AS TEXT) = ?
			  )
			ORDER BY updated_at DESC, created_at DESC LIMIT 120`,
			[]any{tmdbStr, tmdbStr}, true); err != nil {
			return nil, err
		}
	}
	if err := scanStudio(`
		SELECT channel, COALESCE(share_key, id, ''), payload
		FROM studio_tg_items
		WHERE payload != ''
		ORDER BY updated_at DESC, created_at DESC LIMIT 500`,
		nil, false); err != nil {
		return nil, err
	}

	merged := append(exact, loose...)
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged, nil
}

func isMissingTableErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "no such table")
}

func extractTGShareURL(raw string) (string, string) {
	if u := tg115URLRe.FindString(raw); u != "" {
		return u, "115"
	}
	if u := tgQuarkURLRe.FindString(raw); u != "" {
		return u, "quark"
	}
	return "", ""
}

func buildTGRemark(channel, passcode string, season, episode int, extra string) string {
	parts := make([]string, 0, 4)
	if ch := strings.TrimSpace(channel); ch != "" {
		parts = append(parts, "频道 "+ch)
	}
	if season > 0 && episode > 0 {
		parts = append(parts, fmt.Sprintf("S%02dE%02d", season, episode))
	} else if season > 0 {
		parts = append(parts, fmt.Sprintf("S%02d", season))
	}
	if strings.TrimSpace(passcode) != "" {
		parts = append(parts, "含提取码")
	}
	if strings.TrimSpace(extra) != "" {
		parts = append(parts, strings.TrimSpace(extra))
	}
	return strings.Join(parts, " · ")
}

// titlesMatchManual requires exact normalized equality, or allows a longer candidate
// title to contain a >=3-char target title (e.g. "沙丘2" matching "沙丘2 2160p" without
// matching "沙丘", and preventing short titles like "英雄" matching "射雕英雄传").
func titlesMatchManual(want, got string) bool {
	if want == "" || got == "" {
		return false
	}
	if want == got {
		return true
	}
	wantRunes := []rune(want)
	if len(wantRunes) >= 3 && strings.HasPrefix(got, want) {
		return true
	}
	return false
}

func extractResolutionTags(text string) []string {
	upper := strings.ToUpper(text)
	tags := make([]string, 0, 3)
	for _, token := range []string{"2160P", "4K", "1080P", "REMUX", "HDR", "DV"} {
		if strings.Contains(upper, token) {
			tags = append(tags, token)
		}
	}
	return tags
}

// NewHHKanMagnetByIDResolver resolves a magnet link via hhkan's stable magnet_id endpoint.
func NewHHKanMagnetByIDResolver(svc *plugins.Service) func(ctx context.Context, magnetID string) (string, error) {
	if svc == nil {
		return nil
	}
	return func(ctx context.Context, magnetID string) (string, error) {
		res, err := svc.HHKanMagnetByID(ctx, strings.TrimSpace(magnetID))
		if err != nil {
			return "", err
		}
		m, _ := res["magnet"].(string)
		m = strings.TrimSpace(m)
		if m == "" {
			return "", errors.New("未取到磁力链接")
		}
		return m, nil
	}
}

// NewTGShareTransferer handles manual 115 / Quark share transfer from TG search results.
func NewTGShareTransferer(svc *plugins.Service) func(ctx context.Context, shareURL, passcode, targetCID, mediaType, title string, dryRun bool) (map[string]any, error) {
	if svc == nil {
		return nil
	}
	return func(ctx context.Context, shareURL, passcode, targetCID, mediaType, title string, dryRun bool) (map[string]any, error) {
		raw := strings.TrimSpace(shareURL)
		if raw == "" {
			return nil, errors.New("缺少 TG 分享链接")
		}
		u, err := url.Parse(raw)
		if err != nil || u.User != nil || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "http") || !validSharePathRe.MatchString(u.Path) {
			return nil, errors.New("无效的网盘分享链接")
		}
		host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")

		switch host {
		case "115.com", "115cdn.com", "anxia.com":
			effectiveDry := dryRun || svc.IsCloud115DryRun(ctx)
			tr, tErr := svc.TransferCloud115Link(ctx, plugins.Cloud115TransferRequest{
				ShareURL:  u.String(),
				Passcode:  strings.TrimSpace(passcode),
				TargetCID: strings.TrimSpace(targetCID),
				MediaType: mediaType,
				DryRun:    &effectiveDry,
			})
			if tErr != nil {
				return nil, tErr
			}
			actualDry := effectiveDry || tr["dry_run"] == true
			if !actualDry && tr["transferred"] != true {
				return nil, errors.New("115 未确认转存成功")
			}
			cat := plugins.Cloud115CategoryLeaf(mediaType)
			msg := "TG 频道 115 分享已转存" + categoryParen(cat) + "，等待媒体入库"
			if actualDry {
				msg = "模拟执行，未提交 115"
			}
			return map[string]any{
				"status":      "success",
				"provider":    resources.TGMonitor,
				"pan_type":    "115",
				"transferred": !actualDry,
				"dry_run":     actualDry,
				"target_cid":  tr["target_cid"],
				"category":    cat,
				"data":        map[string]any{"status": "transferred", "transfer": tr},
				"message":     msg,
			}, nil

		case "pan.quark.cn", "quark.cn":
			pwd := strings.TrimSpace(passcode)
			if pwd == "" {
				pwd = firstNonEmptyWeb(strings.TrimSpace(u.Query().Get("password")), strings.TrimSpace(u.Query().Get("pwd")))
			}
			cat := plugins.Cloud115CategoryLeaf(mediaType)
			basePath := "/115转存"
			if cfg, cErr := svc.GetPluginConfig(ctx, "quark115"); cErr == nil {
				if v, ok := cfg.Config["target_path"].(string); ok && strings.TrimSpace(v) != "" {
					basePath = strings.TrimRight(strings.TrimSpace(v), "/")
				}
			}
			targetPath := basePath
			if cat != "" {
				targetPath = basePath + "/" + cat
			}
			qTargetCID := strings.TrimSpace(targetCID)
			if qTargetCID == "" && cat != "" {
				qTargetCID, _ = svc.ResolveCloud115CategoryCID(ctx, "", mediaType)
			}
			req := plugins.QuarkSubmitRequest{
				ShareURL:   u.String(),
				Passcode:   pwd,
				TargetCID:  qTargetCID,
				TargetPath: targetPath,
				SeriesName: strings.TrimSpace(title),
			}
			if dryRun {
				dr := true
				req.DryRun = &dr
			}
			job, qErr := svc.SubmitQuark115Job(ctx, req)
			if qErr != nil {
				if errors.Is(qErr, plugins.ErrPluginDisabled) {
					return nil, errors.New("夸克转存插件（quark115）未启用，请先在插件中心开启")
				}
				return nil, fmt.Errorf("TG 夸克转存失败：%w", qErr)
			}
			if job.Status == "failed" {
				return nil, fmt.Errorf("TG 夸克转存失败：%s", firstNonEmptyWeb(job.LastError, "请检查夸克 Cookie 与链接"))
			}
			if !job.DryRun && (job.TotalItems == 0 || job.ProcessedItems == 0) {
				return nil, errors.New("TG 夸克分享未成功转存任何文件，请检查夸克 Cookie 与提取码")
			}
			msg := "TG 频道夸克分享已提交转存 115" + categoryParen(cat) + "，等待媒体入库"
			if job.DryRun {
				msg = "模拟执行，未提交夸克转存"
			}
			return map[string]any{
				"status":      "success",
				"provider":    resources.TGMonitor,
				"pan_type":    "quark",
				"transferred": !job.DryRun,
				"dry_run":     job.DryRun,
				"target_cid":  job.TargetCID,
				"category":    cat,
				"data":        map[string]any{"status": "transferred", "quark_job": job},
				"message":     msg,
			}, nil

		default:
			return nil, errors.New("仅支持 115 与夸克网盘分享链接转存")
		}
	}
}
