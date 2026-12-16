package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"mediahub-go/internal/gateway/emby"
)

const (
	defaultLibraryCardTemplate = "<b>✅ 入库完成 · {card_title}</b>\n{divider_line}\n{episode_line}\n{rating_line}\n{genre_line}\n{region_line}\n{meta_line}\n{quality_line}\n{file_line}\n\n{overview_block}\n\n{tags_line}"
	defaultPlaybackStartTpl    = "▶️ <b>{username}</b> 开始播放\n📺 <b>{title}</b> ({year}){ep_info}\n🎞 {type_cn} · ⭐ {rating}\n⏳ {progress}\n📍 {location}\n📱 {client} · {device}\n🕒 {time}"
	defaultPlaybackStopTpl     = "⏹️ <b>{username}</b> 播放结束\n📺 <b>{title}</b> ({year}){ep_info}\n⏳ 看到：{progress}\n🎞 {type_cn} · ⭐ {rating}\n📍 {location}\n📱 {client} · {device}\n🕒 {time}"
)

var (
	reTplToken        = regexp.MustCompile(`\{([A-Za-z0-9_]+)\}`)
	reHTMLBlockTags   = regexp.MustCompile(`(?i)</?(?:p|br|div|span|b|strong|i|em|a|ul|ol|li|blockquote)(?:\s[^>]*)?/?>`)
	reWhitespace      = regexp.MustCompile(`\s+`)
	reYear4           = regexp.MustCompile(`^(?:18|19|20|21)\d{2}$`)
	reReleaseGroup    = regexp.MustCompile(`(?i)-([A-Za-z][A-Za-z0-9]{1,19})(?:@[A-Za-z0-9_@+.-]{1,40})?\.(?:mkv|mp4|ts|strm)$`)
	reTagStrip        = regexp.MustCompile(`[^\p{L}\p{N}_]+`)
	reMultiBlank      = regexp.MustCompile(`\n{3,}`)
	reGapBeforeNonTag = regexp.MustCompile(`\n\n+([^<])`)
	reAnyHTMLTag      = regexp.MustCompile(`<[^>]*>`)
)

var countryCNMap = map[string]string{
	"CN":                       "中国",
	"China":                    "中国",
	"JP":                       "日本",
	"Japan":                    "日本",
	"KR":                       "韩国",
	"South Korea":              "韩国",
	"North Korea":              "朝鲜",
	"US":                       "美国",
	"USA":                      "美国",
	"United States":            "美国",
	"United States of America": "美国",
	"GB":                       "英国",
	"UK":                       "英国",
	"United Kingdom":           "英国",
	"HK":                       "中国香港",
	"Hong Kong":                "中国香港",
	"Hong Kong SAR China":      "中国香港",
	"Hong Kong SAR":            "中国香港",
	"TW":                       "中国台湾",
	"Taiwan":                   "中国台湾",
	"Taiwan, China":            "中国台湾",
	"MO":                       "中国澳门",
	"Macau":                    "中国澳门",
	"Macau SAR China":          "中国澳门",
	"FR":                       "法国",
	"France":                   "法国",
	"DE":                       "德国",
	"Germany":                  "德国",
	"IT":                       "意大利",
	"Italy":                    "意大利",
	"ES":                       "西班牙",
	"Spain":                    "西班牙",
	"CA":                       "加拿大",
	"Canada":                   "加拿大",
	"AU":                       "澳大利亚",
	"Australia":                "澳大利亚",
	"NZ":                       "新西兰",
	"New Zealand":              "新西兰",
	"IN":                       "印度",
	"India":                    "印度",
	"RU":                       "俄罗斯",
	"Russia":                   "俄罗斯",
	"TH":                       "泰国",
	"Thailand":                 "泰国",
	"SG":                       "新加坡",
	"Singapore":                "新加坡",
	"MY":                       "马来西亚",
	"Malaysia":                 "马来西亚",
	"BR":                       "巴西",
	"Brazil":                   "巴西",
	"MX":                       "墨西哥",
	"Mexico":                   "墨西哥",
	"SE":                       "瑞典",
	"Sweden":                   "瑞典",
	"DK":                       "丹麦",
	"Denmark":                  "丹麦",
	"NO":                       "挪威",
	"Norway":                   "挪威",
	"NL":                       "荷兰",
	"Netherlands":              "荷兰",
	"BE":                       "比利时",
	"Belgium":                  "比利时",
	"CH":                       "瑞士",
	"Switzerland":              "瑞士",
	"AT":                       "奥地利",
	"Austria":                  "奥地利",
	"PL":                       "波兰",
	"Poland":                   "波兰",
	"TR":                       "土耳其",
	"Turkey":                   "土耳其",
	"IE":                       "爱尔兰",
	"Ireland":                  "爱尔兰",
	"FI":                       "芬兰",
	"Finland":                  "芬兰",
	"PT":                       "葡萄牙",
	"Portugal":                 "葡萄牙",
	"GR":                       "希腊",
	"Greece":                   "希腊",
	"IL":                       "以色列",
	"Israel":                   "以色列",
	"PH":                       "菲律宾",
	"Philippines":              "菲律宾",
	"VN":                       "越南",
	"Vietnam":                  "越南",
	"ID":                       "印度尼西亚",
	"Indonesia":                "印度尼西亚",
}

func extractTechMetadata(info *EnrichedMediaInfo, item *emby.MediaItem) {
	if info == nil || item == nil {
		return
	}
	if info.FilePath == "" && strings.TrimSpace(item.Path) != "" {
		info.FilePath = strings.TrimSpace(item.Path)
	}
	streams := item.MediaStreams
	var sourceSize int64
	if len(item.MediaSources) > 0 {
		if len(streams) == 0 {
			streams = item.MediaSources[0].MediaStreams
		}
		sourceSize = item.MediaSources[0].Size
	}
	if sourceSize > 0 && info.FileSizeBytes == 0 {
		// Ignore tiny .strm pointer file sizes.
		if !(strings.HasSuffix(strings.ToLower(info.FilePath), ".strm") && sourceSize < 1024*1024) {
			info.FileSizeBytes = sourceSize
		}
	}
	for _, st := range streams {
		if strings.EqualFold(strings.TrimSpace(st.Type), "Video") {
			if info.Quality == "" {
				switch {
				case st.Height >= 2000 || st.Width >= 3800:
					info.Quality = "2160p"
				case st.Height >= 1000 || st.Width >= 1900:
					info.Quality = "1080p"
				case st.Height > 0:
					info.Quality = fmt.Sprintf("%dp", st.Height)
				}
			}
			if info.VideoCodec == "" && strings.TrimSpace(st.Codec) != "" {
				c := strings.ToUpper(strings.TrimSpace(st.Codec))
				switch c {
				case "HEVC", "H.265", "X265":
					c = "H265"
				case "H.264", "X264", "AVC":
					c = "H264"
				}
				info.VideoCodec = c
			}
			break
		}
	}
	if info.FilePath != "" {
		base := strings.ReplaceAll(info.FilePath, "\\", "/")
		if idx := strings.LastIndex(base, "/"); idx >= 0 {
			base = base[idx+1:]
		}
		if idx := strings.Index(base, "?"); idx >= 0 {
			base = base[:idx]
		}
		if base != "" {
			// Filename-derived fallback, useful for .strm items where Emby exposes no MediaStreams.
			upper := strings.ToUpper(base)
			if info.Quality == "" {
				switch {
				case strings.Contains(upper, "2160P") || strings.Contains(upper, "4K"):
					info.Quality = "2160p"
				case strings.Contains(upper, "1080P"):
					info.Quality = "1080p"
				case strings.Contains(upper, "720P"):
					info.Quality = "720p"
				}
			}
			if info.VideoCodec == "" {
				switch {
				case strings.Contains(upper, "HEVC") || strings.Contains(upper, "H.265") || strings.Contains(upper, "H265") || strings.Contains(upper, "X265"):
					info.VideoCodec = "H265"
				case strings.Contains(upper, "H.264") || strings.Contains(upper, "H264") || strings.Contains(upper, "X264") || strings.Contains(upper, "AVC"):
					info.VideoCodec = "H264"
				}
			}
			if info.ReleaseGroup == "" {
				if m := reReleaseGroup.FindStringSubmatch(base); len(m) == 2 {
					info.ReleaseGroup = m[1]
				}
			}
		}
	}
}

type notifyTemplateCache struct {
	templates map[string]string
	enabled   bool
	fetchedAt time.Time
}

func (s *Service) getNotifyTemplateConfig(ctx context.Context) (map[string]string, bool) {
	s.mu.Lock()
	if s.tplCache != nil && time.Since(s.tplCache.fetchedAt) < 15*time.Second {
		tpls := s.tplCache.templates
		en := s.tplCache.enabled
		s.mu.Unlock()
		return tpls, en
	}
	s.mu.Unlock()

	if s.mediahub == nil || s.mediahub.Reader == nil {
		return nil, false
	}

	qCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	merged := make(map[string]string)
	enabled := false

	// 1. Primary source: legacy plugin_state table (preserves owner's customized HTML templates).
	var enabledInt int
	var cfgRaw string
	err := s.mediahub.Reader.QueryRowContext(
		qCtx,
		`SELECT COALESCE(enabled, 0), COALESCE(config, '{}') FROM plugin_state WHERE plugin_id = 'notify_template' LIMIT 1`,
	).Scan(&enabledInt, &cfgRaw)
	if err == nil {
		enabled = enabledInt != 0
		var rawMap map[string]any
		if json.Unmarshal([]byte(cfgRaw), &rawMap) == nil {
			if b, ok := rawMap["notify_enabled"].(bool); ok && !b {
				enabled = false
			}
			for k, v := range rawMap {
				if str, ok := v.(string); ok && strings.TrimSpace(str) != "" {
					merged[k] = str
				}
			}
		}
	}

	// 2. Secondary fallback: plugin_configs (if edited via Go plugin UI and missing in plugin_state).
	var goCfgRaw string
	if err2 := s.mediahub.Reader.QueryRowContext(
		qCtx,
		`SELECT COALESCE(config_json, '{}') FROM plugin_configs WHERE plugin_id = 'notify_template' LIMIT 1`,
	).Scan(&goCfgRaw); err2 == nil {
		var rawMap map[string]any
		if json.Unmarshal([]byte(goCfgRaw), &rawMap) == nil {
			for k, v := range rawMap {
				if str, ok := v.(string); ok && strings.TrimSpace(str) != "" {
					if _, exists := merged[k]; !exists {
						merged[k] = str
					}
				}
			}
		}
	}

	s.mu.Lock()
	s.tplCache = &notifyTemplateCache{
		templates: merged,
		enabled:   enabled,
		fetchedAt: time.Now(),
	}
	s.mu.Unlock()
	return merged, enabled
}

func cleanCardText(raw string, limit int) string {
	s := reHTMLBlockTags.ReplaceAllString(raw, " ")
	s = html.UnescapeString(s)
	s = strings.TrimSpace(reWhitespace.ReplaceAllString(s, " "))
	r := []rune(s)
	if limit > 0 && len(r) > limit {
		return strings.TrimSpace(string(r[:limit-1])) + "…"
	}
	return s
}

func escCardText(raw string, limit int) string {
	return html.EscapeString(cleanCardText(raw, limit))
}

func joinNonEmpty(sep string, items ...string) string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s := strings.TrimSpace(it); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, sep)
}

func formatBytesHuman(n int64) string {
	if n <= 0 {
		return ""
	}
	val := float64(n)
	units := []string{"B", "K", "M", "G", "T"}
	idx := 0
	for val >= 1024 && idx < len(units)-1 {
		val /= 1024
		idx++
	}
	s := fmt.Sprintf("%.2f", val)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s + units[idx]
}

func utf16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

func stripHTMLTags(s string) string {
	return strings.TrimSpace(html.UnescapeString(reAnyHTMLTag.ReplaceAllString(s, "")))
}

func overviewBlockHTML(escapedOverview string) string {
	if strings.TrimSpace(escapedOverview) == "" {
		return ""
	}
	return "<b>📖 简介</b>\n<blockquote expandable>" + escapedOverview + "</blockquote>"
}

func renderCardTemplate(tpl string, values map[string]string, maxUTF16 int) string {
	doRender := func(v map[string]string) string {
		res := reTplToken.ReplaceAllStringFunc(tpl, func(m string) string {
			key := m[1 : len(m)-1]
			if val, ok := v[key]; ok {
				return val
			}
			return m
		})
		lines := strings.Split(res, "\n")
		kept := make([]string, 0, len(lines))
		for _, line := range lines {
			trimmed := strings.TrimRight(line, " \t\r")
			if strings.TrimSpace(trimmed) != "" || line == "" {
				kept = append(kept, trimmed)
			}
		}
		joined := strings.TrimSpace(strings.Join(kept, "\n"))
		joined = reMultiBlank.ReplaceAllString(joined, "\n\n")
		// Collapse blank lines between optional metadata lines while preserving blank line before <blockquote...>.
		joined = reGapBeforeNonTag.ReplaceAllString(joined, "\n$1")
		return strings.TrimSpace(joined)
	}

	v := make(map[string]string, len(values))
	for k, val := range values {
		v[k] = val
	}
	result := doRender(v)
	if maxUTF16 <= 0 {
		return result
	}

	rawOverview := html.UnescapeString(v["overview"])
	for utf16Len(result) > maxUTF16 && rawOverview != "" {
		excess := utf16Len(result) - maxUTF16
		cut := excess
		if cut < 16 {
			cut = 16
		}
		runes := []rune(rawOverview)
		if len(runes) <= cut {
			rawOverview = ""
		} else {
			rawOverview = strings.TrimRight(string(runes[:len(runes)-cut]), "… ")
		}
		if rawOverview != "" {
			escOv := html.EscapeString(rawOverview + "…")
			v["overview"] = escOv
			v["overview_block"] = overviewBlockHTML(escOv)
		} else {
			v["overview"] = ""
			v["overview_block"] = ""
		}
		result = doRender(v)
	}
	if utf16Len(result) > maxUTF16 {
		plain := stripHTMLTags(result)
		runes := []rune(plain)
		for len(runes) > 0 && utf16Len(html.EscapeString(string(runes))+"…") > maxUTF16 {
			runes = runes[:len(runes)-1]
		}
		result = strings.TrimSpace(html.EscapeString(string(runes))) + "…"
	}
	return result
}

func (s *Service) localNowString() string {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	return s.nowFn().In(loc).Format("2006-01-02 15:04:05")
}

func (s *Service) buildLibraryCardValues(
	isEpisode bool,
	title, libName, overview string,
	year int,
	episodes []*Event,
	info *EnrichedMediaInfo,
) map[string]string {
	name := strings.TrimSpace(title)
	if name == "" {
		if isEpisode {
			name = "未知剧集"
		} else {
			name = "未知条目"
		}
	}
	yearStr := ""
	if year > 0 && reYear4.MatchString(fmt.Sprintf("%d", year)) {
		yearStr = fmt.Sprintf("%d", year)
	}
	cardTitle := cleanCardText(name, 100)
	if yearStr != "" && !strings.Contains(cardTitle, "("+yearStr+")") && !strings.Contains(cardTitle, "（"+yearStr+"）") {
		cardTitle += " (" + yearStr + ")"
	}

	epCode := ""
	episodeLine := ""
	fileCount := 1
	if isEpisode {
		fileCount = len(episodes)
		epCode = formatEpisodeRanges(episodes)
		detail := fmt.Sprintf("本次入库 %d 集", maxInt(fileCount, 1))
		episodeLine = "📺 " + joinNonEmpty(" · ", epCode, detail)
	}

	ratingStr := ""
	region := ""
	quality := ""
	codec := ""
	group := ""
	sizeText := ""
	var genres []string
	if info != nil {
		if info.CommunityRating > 0 {
			ratingStr = fmt.Sprintf("%.1f", info.CommunityRating)
		}
		if len(info.ProductionLocations) > 0 {
			regParts := make([]string, 0, 3)
			for i, loc := range info.ProductionLocations {
				if i >= 3 {
					break
				}
				c := cleanCardText(loc, 40)
				if mapped, ok := countryCNMap[c]; ok {
					c = mapped
				}
				if c != "" {
					regParts = append(regParts, c)
				}
			}
			region = strings.Join(regParts, " / ")
		}
		quality = info.Quality
		codec = info.VideoCodec
		group = info.ReleaseGroup
		sizeText = formatBytesHuman(info.FileSizeBytes)
		genres = info.Genres
	}

	category := strings.TrimSpace(libName)
	if category == "" {
		if isEpisode {
			category = "剧集"
		} else {
			category = "电影"
		}
	}

	ratingLine := ""
	if ratingStr != "" {
		ratingLine = "⭐ 评分：" + ratingStr + " / 10"
	}
	regionLine := ""
	if region != "" {
		regionLine = "🌏 地区：" + region
	}
	genreLine := ""
	if len(genres) > 0 {
		g := make([]string, 0, 3)
		for i, item := range genres {
			if i >= 3 {
				break
			}
			if c := cleanCardText(item, 24); c != "" {
				g = append(g, c)
			}
		}
		if len(g) > 0 {
			genreLine = "🎭 类型：" + strings.Join(g, " / ")
		}
	}
	metaLine := "📚 媒体库：" + category

	qualHead := joinNonEmpty(" ", quality, codec)
	qualPieces := joinNonEmpty(" · ", qualHead, group, sizeText)
	qualityLine := ""
	if qualPieces != "" {
		qualityLine = "💿 画质：" + qualPieces
	}

	fileLine := ""
	if fileCount > 0 {
		fileLine = fmt.Sprintf("📦 文件：%d 个", fileCount)
	}

	tags := make([]string, 0, 5)
	seenTag := make(map[string]struct{})
	addTag := func(raw string) {
		t := strings.Trim(reTagStrip.ReplaceAllString(cleanCardText(raw, 32), "_"), "_")
		if t == "" {
			return
		}
		if _, dup := seenTag[t]; dup {
			return
		}
		seenTag[t] = struct{}{}
		tags = append(tags, "#"+t)
	}
	addTag(name)
	for i, g := range genres {
		if i >= 4 {
			break
		}
		addTag(g)
	}
	tagsLine := strings.Join(tags, " ")

	ov := cleanCardText(overview, 650)
	if ov == "暂无简介" || ov == "暂无简介..." || ov == "暂无剧情简介" {
		ov = ""
	}
	overviewBlock := ""
	if ov != "" {
		overviewBlock = overviewBlockHTML(html.EscapeString(ov))
	}

	typeCN := "电影"
	typeIcon := "🎬"
	if isEpisode {
		typeCN = "剧集"
		typeIcon = "📺"
	}
	dividerLine := "━━━━━━━━━━━━━━"

	return map[string]string{
		"card_title":     html.EscapeString(cardTitle),
		"divider_line":   dividerLine,
		"episode_line":   html.EscapeString(episodeLine),
		"rating_line":    html.EscapeString(ratingLine),
		"genre_line":     html.EscapeString(genreLine),
		"region_line":    html.EscapeString(regionLine),
		"meta_line":      html.EscapeString(metaLine),
		"quality_line":   html.EscapeString(qualityLine),
		"file_line":      html.EscapeString(fileLine),
		"tags_line":      html.EscapeString(tagsLine),
		"overview":       html.EscapeString(ov),
		"overview_block": overviewBlock,
		// Legacy placeholder aliases
		"series_name":  html.EscapeString(cleanCardText(name, 100)),
		"name":         html.EscapeString(cleanCardText(name, 100)),
		"title":        html.EscapeString(cleanCardText(name, 100)),
		"year":         html.EscapeString(yearStr),
		"rating":       html.EscapeString(fallbackStr(ratingStr, "暂无评分")),
		"episode_info": html.EscapeString(epCode),
		"quality":      html.EscapeString(quality),
		"quality_icon": typeIcon,
		"video_codec":  html.EscapeString(codec),
		"audio_codec":  "",
		"type_icon":    typeIcon,
		"type_cn":      typeCN,
		"library":      html.EscapeString(category),
		"time":         html.EscapeString(s.localNowString()),
	}
}

func (s *Service) formatLibraryMessageWithTemplate(
	ctx context.Context,
	isEpisode bool,
	title, libName, overview string,
	year int,
	episodes []*Event,
	info *EnrichedMediaInfo,
) (msg string, parseMode string) {
	tpls, enabled := s.getNotifyTemplateConfig(ctx)
	key := "library_new_item"
	if isEpisode {
		key = "library_new_episode"
	}
	if enabled && len(tpls) > 0 {
		tpl := strings.TrimSpace(tpls[key])
		if tpl == "" {
			tpl = defaultLibraryCardTemplate
		}
		vals := s.buildLibraryCardValues(isEpisode, title, libName, overview, year, episodes, info)
		return renderCardTemplate(tpl, vals, 1024), "HTML"
	}
	// Fallback when no DB/plugin_state exists (e.g. standalone unit tests without DB): keep concise legacy text.
	return "", ""
}

func formatTicksHMS(ticks int64) string {
	if ticks <= 0 {
		return "00:00"
	}
	totalSec := ticks / 10_000_000
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	sec := totalSec % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, sec)
	}
	return fmt.Sprintf("%02d:%02d", m, sec)
}

func formatPlaybackProgress(ev *Event) string {
	if ev == nil {
		return "0%"
	}
	if ev.PlayedToCompletion {
		return "已看完 (100%)"
	}
	if ev.PositionTicks > 0 && ev.RunTimeTicks > 0 {
		pct := int(float64(ev.PositionTicks) * 100.0 / float64(ev.RunTimeTicks))
		if pct > 100 {
			pct = 100
		}
		return fmt.Sprintf("%s / %s (%d%%)", formatTicksHMS(ev.PositionTicks), formatTicksHMS(ev.RunTimeTicks), pct)
	}
	if ev.PositionTicks > 0 {
		return formatTicksHMS(ev.PositionTicks)
	}
	if ev.EventType == EventPlaybackStart {
		return "刚开始 (0%)"
	}
	return "未知进度"
}

func formatIPAddressLocation(ip string) string {
	raw := strings.TrimSpace(ip)
	if raw == "" {
		return "未知"
	}
	parsed := net.ParseIP(raw)
	if parsed != nil && (parsed.IsLoopback() || parsed.IsPrivate() || parsed.IsLinkLocalUnicast()) {
		return fmt.Sprintf("局域网 (%s)", raw)
	}
	return raw
}

func (s *Service) formatPlaybackMessageWithTemplate(ctx context.Context, ev *Event) (msg string, parseMode string) {
	tpls, enabled := s.getNotifyTemplateConfig(ctx)
	if !enabled || len(tpls) == 0 {
		return formatPlaybackMessage(ev), ""
	}
	key := "playback_start"
	defaultTpl := defaultPlaybackStartTpl
	if ev.EventType == EventPlaybackStop {
		key = "playback_stop"
		defaultTpl = defaultPlaybackStopTpl
	}
	tpl := strings.TrimSpace(tpls[key])
	if tpl == "" {
		tpl = defaultTpl
	}

	// Best-effort Emby detail lookup for rating/year when missing from webhook payload.
	year := ev.ProductionYear
	rating := ev.CommunityRating
	if s.mediaLookup != nil && !s.cfg.DryRun && (year == 0 || rating <= 0) {
		if info, err := s.mediaLookup.EnrichLibraryEvent(ctx, ev.ItemID, ev.SeriesID, ev.ItemType, ev.Path); err == nil && info != nil {
			if year == 0 && info.Year > 0 {
				year = info.Year
			}
			if rating <= 0 && info.CommunityRating > 0 {
				rating = info.CommunityRating
			}
		}
	}

	title := fallbackStr(ev.ItemName, ev.Title)
	epInfo := ""
	typeCN := "电影"
	if ev.IsEpisode() {
		typeCN = "剧集"
		if ev.SeriesName != "" {
			title = ev.SeriesName
		}
		if code := strings.TrimSpace(ev.EpisodeCode()); code != "" {
			epInfo = " " + code
		}
	} else if strings.EqualFold(ev.ItemType, "Series") {
		typeCN = "剧集"
	} else if strings.EqualFold(ev.ItemType, "Audio") {
		typeCN = "音乐"
	}

	yearStr := ""
	if year > 0 {
		yearStr = fmt.Sprintf("%d", year)
	}
	ratingStr := "暂无评分"
	if rating > 0 {
		ratingStr = fmt.Sprintf("%.1f", rating)
	}

	vals := map[string]string{
		"username": html.EscapeString(fallbackStr(ev.UserName, "未知用户")),
		"user":     html.EscapeString(fallbackStr(ev.UserName, "未知用户")),
		"title":    html.EscapeString(title),
		"year":     html.EscapeString(yearStr),
		"ep_info":  html.EscapeString(epInfo),
		"type_cn":  html.EscapeString(typeCN),
		"rating":   html.EscapeString(ratingStr),
		"progress": html.EscapeString(formatPlaybackProgress(ev)),
		"location": html.EscapeString(formatIPAddressLocation(ev.IPAddress)),
		"client":   html.EscapeString(fallbackStr(ev.ClientName, "未知客户端")),
		"device":   html.EscapeString(fallbackStr(ev.DeviceName, "未知设备")),
		"time":     html.EscapeString(s.localNowString()),
	}

	rendered := renderCardTemplate(tpl, vals, 0)
	// Clean empty year parentheses like " ()" when year is unknown.
	rendered = strings.ReplaceAll(rendered, " ()", "")
	return rendered, "HTML"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
