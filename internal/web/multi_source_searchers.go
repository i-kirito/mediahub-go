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

var tgQuarkURLRe = regexp.MustCompile(`https?://(?:www\.)?(?:pan\.quark\.cn|quark\.cn)/s/[A-Za-z0-9_-]+(?:\?[A-Za-z0-9_=&%-]+)?`)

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
		wantNorm := normalizeBaseTitleKey(title)
		out := make([]map[string]any, 0, limit)
		seenSlug := make(map[string]struct{}, limit)

		for _, row := range probed {
			if row["has_bt"] != true {
				continue
			}
			rowTitle, _ := row["title"].(string)
			rowYear, _ := row["year"].(string)
			rowType, _ := row["type"].(string)
			rowEpisodes, _ := row["episodes"].(string)
			if q.MediaType != "" && !hhkanTypeMatches(q.MediaType, rowType) {
				continue
			}
			gotNorm := normalizeBaseTitleKey(rowTitle)
			if wantNorm != "" && gotNorm != "" && !titlesMatchLoose(wantNorm, gotNorm) {
				continue
			}
			idx, _ := row["i"].(int)
			btItems, _ := row["bt_items"].([]plugins.HHKanBTItem)
			for _, b := range btItems {
				slug := fmt.Sprintf("hhkan:%d:%d", idx, b.J)
				if _, dup := seenSlug[slug]; dup {
					continue
				}
				seenSlug[slug] = struct{}{}
				displayTitle := strings.TrimSpace(fmt.Sprintf("%s%s", rowTitle, hhkanSuffix(b.Name, rowTitle)))
				if displayTitle == "" {
					displayTitle = firstNonEmptyWeb(b.Name, rowTitle, title)
				}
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
					"provider":        resources.HHKan,
					"slug":            slug,
					"idx":             idx,
					"j":               b.J,
					"magnet_id":       strings.TrimSpace(b.MagnetID),
					"title":           displayTitle,
					"share_size":      firstNonEmptyWeb(b.Size, "磁力资源"),
					"pan_type":        "magnet",
					"resource_kind":   "magnet",
					"remark":          strings.Join(remarkParts, " · "),
					"is_unlocked":     true,
					"unlock_points":   0,
					"validate_status": "valid",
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
		if svc != nil {
			if def, err := svc.GetPlugin(ctx, "tg_channel_monitor"); err == nil && !def.Enabled {
				// Still allow searching studio_tg_items if populated, unless both tables empty;
				// fall through and return Disabled only when no rows exist.
				items := searchTGMultiRows(ctx, dbReader, q)
				if len(items) == 0 {
					return nil, resources.Disabled
				}
				return items, nil
			}
		}
		items := searchTGMultiRows(ctx, dbReader, q)
		if len(items) == 0 {
			return nil, resources.NoMatch
		}
		return items, nil
	}
}

func searchTGMultiRows(ctx context.Context, dbReader *sql.DB, q resources.Query) []map[string]any {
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
	seenURL := make(map[string]struct{}, limit)
	exact := make([]map[string]any, 0, limit)
	loose := make([]map[string]any, 0, limit)

	appendRow := func(isExact bool, shareURL, passcode, panType, title, channel, size, key, remark string) {
		shareURL = strings.TrimSpace(shareURL)
		if shareURL == "" {
			return
		}
		if _, dup := seenURL[shareURL]; dup {
			return
		}
		seenURL[shareURL] = struct{}{}
		slug := "tg:" + firstNonEmptyWeb(key, shareURL)
		row := map[string]any{
			"provider":         resources.TGMonitor,
			"slug":             slug,
			"title":            firstNonEmptyWeb(title, q.Title, "TG 网盘分享"),
			"share_url":        shareURL,
			"passcode":         strings.TrimSpace(passcode),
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
		if isExact {
			exact = append(exact, row)
		} else {
			loose = append(loose, row)
		}
	}

	// 1. Query tg_channel_monitor_state
	if rows, err := dbReader.QueryContext(ctx, `
		SELECT dedupe_key, channel, COALESCE(title,''), COALESCE(tmdb_id,''), COALESCE(season,0), COALESCE(episode,0), COALESCE(match_kind,''), COALESCE(share_url,'')
		FROM tg_channel_monitor_state
		WHERE share_url != ''
		ORDER BY updated_at DESC, rowid DESC LIMIT 400`); err == nil {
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
			if mediaType == "movie" && (rSeason > 0 || rEpisode > 0 || strings.EqualFold(rMatchKind, "gap")) {
				continue
			}
			rTMDB = strings.TrimSpace(rTMDB)
			if tmdbID > 0 && rTMDB != "" && rTMDB != "0" {
				if rTMDB != tmdbStr {
					continue
				}
				rem := buildTGRemark(channel, "", rSeason, rEpisode, "")
				appendRow(true, u, "", panType, rTitle, channel, "", key, rem)
				continue
			}
			gotNorm := normalizeBaseTitleKey(rTitle)
			if wantNorm != "" && gotNorm != "" && titlesMatchLoose(wantNorm, gotNorm) {
				rem := buildTGRemark(channel, "", rSeason, rEpisode, "")
				appendRow(gotNorm == wantNorm, u, "", panType, rTitle, channel, "", key, rem)
			}
		}
	}

	// 2. Query studio_tg_items (TMDB targeted pass + recent 500 title pass)
	scanStudio := func(query string, args []any, tmdbOnly bool) {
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
			if wantNorm != "" && gotNorm != "" && titlesMatchLoose(wantNorm, gotNorm) {
				appendRow(gotNorm == wantNorm, u, passcode, panType, pTitle, channel, pSize, shareKey, rem)
			}
		}
	}

	if tmdbID > 0 {
		scanStudio(`
			SELECT channel, COALESCE(share_key, id, ''), payload
			FROM studio_tg_items
			WHERE payload != '' AND payload LIKE ?
			ORDER BY updated_at DESC, created_at DESC LIMIT 120`,
			[]any{"%" + tmdbStr + "%"}, true)
	}
	scanStudio(`
		SELECT channel, COALESCE(share_key, id, ''), payload
		FROM studio_tg_items
		WHERE payload != ''
		ORDER BY updated_at DESC, created_at DESC LIMIT 500`,
		nil, false)

	merged := append(exact, loose...)
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged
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

func titlesMatchLoose(want, got string) bool {
	if want == "" || got == "" {
		return false
	}
	if want == got {
		return true
	}
	if len([]rune(want)) >= 2 && strings.Contains(got, want) {
		return true
	}
	if len([]rune(got)) >= 2 && strings.Contains(want, got) {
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
		if err != nil || u.User != nil || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "http") {
			return nil, errors.New("无效的网盘分享链接")
		}
		host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
		effectiveDry := dryRun || svc.IsCloud115DryRun(ctx)

		switch host {
		case "115.com", "115cdn.com", "anxia.com":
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
			if !effectiveDry && tr["transferred"] != true {
				return nil, errors.New("115 未确认转存成功")
			}
			cat := plugins.Cloud115CategoryLeaf(mediaType)
			msg := "TG 频道 115 分享已转存" + categoryParen(cat) + "，等待媒体入库"
			if effectiveDry {
				msg = "模拟执行，未提交 115"
			}
			return map[string]any{
				"status":      "success",
				"provider":    resources.TGMonitor,
				"pan_type":    "115",
				"transferred": !effectiveDry,
				"dry_run":     effectiveDry,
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
			targetPath := ""
			if cat != "" {
				targetPath = "/115转存/" + cat
			}
			job, qErr := svc.SubmitQuark115Job(ctx, plugins.QuarkSubmitRequest{
				ShareURL:   u.String(),
				Passcode:   pwd,
				TargetPath: targetPath,
				SeriesName: strings.TrimSpace(title),
				DryRun:     &effectiveDry,
			})
			if qErr != nil {
				if errors.Is(qErr, plugins.ErrPluginDisabled) {
					return nil, errors.New("夸克转存插件（quark115）未启用，请先在插件中心开启")
				}
				return nil, fmt.Errorf("TG 夸克转存失败：%w", qErr)
			}
			if job.Status == "failed" {
				return nil, fmt.Errorf("TG 夸克转存失败：%s", firstNonEmptyWeb(job.LastError, "请检查夸克 Cookie 与链接"))
			}
			msg := "TG 频道夸克分享已提交转存 115" + categoryParen(cat) + "，等待媒体入库"
			if effectiveDry {
				msg = "模拟执行，未提交夸克转存"
			}
			return map[string]any{
				"status":      "success",
				"provider":    resources.TGMonitor,
				"pan_type":    "quark",
				"transferred": !effectiveDry,
				"dry_run":     effectiveDry,
				"category":    cat,
				"data":        map[string]any{"status": "transferred", "quark_job": job},
				"message":     msg,
			}, nil

		default:
			return nil, errors.New("仅支持 115 与夸克网盘分享链接转存")
		}
	}
}
