package web

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/tmdb"
)

var (
	tgPostEmojiPrefixRe = regexp.MustCompile(`^[\s🎬📺🎞🎥🔥⭐️🌟✨📌📢🆕\[\]【】()（）]+`)
	tgPostYearRe        = regexp.MustCompile(`[\(（\[]?\b((?:19|20)\d{2})\b[\)）\]]?`)
	tgPostTitleCutRe    = regexp.MustCompile(`(?i)(?:\s*[\(（\[]\s*(?:19|20)\d{2}\s*[\)）\]]|\s+(?:4K|2160p|1080p|720p|REMUX|WEB-DL|HDR|DV|内封|中字|国语|粤语|双语|简繁|全\s*\d+\s*集|更新至|第\s*\d+\s*季|\d+\s*季|S\d{1,2})|\s*[✨🌟📽🌍🗣👥📖🔗🙋#])`)
	tgPostSeasonRangeRe = regexp.MustCompile(`(?i)(?:S0?(\d{1,2})\s*[-~～]\s*S?0?(\d{1,2})|第\s*0?(\d{1,2})\s*[-~～]\s*0?(\d{1,2})\s*季|全\s*(\d{1,2})\s*季|(\d{1,2})\s*季(?:已刮削|全集|合集|完整))`)
	tgPostSingleSeasRe  = regexp.MustCompile(`(?i)(?:S0?(\d{1,2})(?:E0?(\d{1,4}))?|第\s*(\d{1,2})\s*季)`)
	tgPostTVHintRe      = regexp.MustCompile(`(?i)(?:S\d{1,2}E?\d*|第\s*\d+\s*[季集]|全\s*\d+\s*集|更新至|连载|\d+\s*季|Sci-Fi\s*&\s*Fantasy|剧集|美剧|韩剧|日剧|国剧|番剧|综艺)`)
)

// TGChannelGapMatcher matches public TG channel share posts against open
// MediaHub requests, episode gaps, and (when auto_new_enabled is on) TMDB +
// Emby/FBZ inventory with S01 incomplete-series protection.
type TGChannelGapMatcher struct {
	dbReader       *sql.DB
	tmdb           tmdb.Client
	emby           *emby.HTTPClient
	autoNewEnabled func(context.Context) bool
}

// NewTGChannelGapMatcher constructs a GapMatcher for tg_channel_monitor.
func NewTGChannelGapMatcher(
	dbReader *sql.DB,
	tmdbClient tmdb.Client,
	embyClient *emby.HTTPClient,
	autoNewEnabled func(context.Context) bool,
) *TGChannelGapMatcher {
	return &TGChannelGapMatcher{
		dbReader:       dbReader,
		tmdb:           tmdbClient,
		emby:           embyClient,
		autoNewEnabled: autoNewEnabled,
	}
}

type parsedTGPost struct {
	Title       string
	Year        string
	MediaType   string // "tv", "movie", or ""
	Season      int
	Episode     int
	IncludesS01 bool
}

func parseTGChannelPost(msg plugins.TGChannelMessage) parsedTGPost {
	var out parsedTGPost
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		out.Title = strings.TrimSpace(msg.Title)
		out.Year = strings.TrimSpace(msg.Year)
		out.MediaType = strings.TrimSpace(msg.MediaType)
		out.Season = msg.Season
		out.Episode = msg.Episode
		return out
	}

	// Extract title from first meaningful line (or explicit 名称：/片名： line)
	rawTitle := strings.TrimSpace(msg.Title)
	if rawTitle == "" {
		lines := strings.Split(text, "\n")
		for _, line := range lines {
			l := strings.TrimSpace(line)
			if l == "" {
				continue
			}
			for _, prefix := range []string{"名称：", "名称:", "片名：", "片名:", "剧名：", "剧名:", "标题：", "标题:"} {
				if strings.HasPrefix(l, prefix) {
					rawTitle = strings.TrimSpace(strings.TrimPrefix(l, prefix))
					break
				}
			}
			if rawTitle != "" {
				break
			}
		}
		if rawTitle == "" {
			for _, line := range lines {
				l := strings.TrimSpace(line)
				if l != "" {
					rawTitle = l
					break
				}
			}
		}
	}

	if m := tgPostYearRe.FindStringSubmatch(rawTitle); len(m) == 2 {
		out.Year = m[1]
	} else if m := tgPostYearRe.FindStringSubmatch(text); len(m) == 2 {
		out.Year = m[1]
	}

	clean := strings.TrimSpace(tgPostEmojiPrefixRe.ReplaceAllString(rawTitle, ""))
	if loc := tgPostTitleCutRe.FindStringIndex(clean); loc != nil && loc[0] > 0 {
		clean = strings.TrimSpace(clean[:loc[0]])
	}
	clean = strings.Trim(clean, "《》【】[]()（）-—:： ")
	out.Title = clean

	// Season / episode / full-pack detection
	if m := tgPostSeasonRangeRe.FindStringSubmatch(text); len(m) > 0 {
		out.MediaType = "tv"
		switch {
		case m[1] != "":
			s1, _ := strconv.Atoi(m[1])
			out.Season = s1
			out.IncludesS01 = s1 <= 1
		case m[3] != "":
			s1, _ := strconv.Atoi(m[3])
			out.Season = s1
			out.IncludesS01 = s1 <= 1
		default:
			// "全7季" / "7季已刮削"
			out.Season = 1
			out.IncludesS01 = true
		}
	} else if m := tgPostSingleSeasRe.FindStringSubmatch(text); len(m) > 0 {
		out.MediaType = "tv"
		if m[1] != "" {
			out.Season, _ = strconv.Atoi(m[1])
			if m[2] != "" {
				out.Episode, _ = strconv.Atoi(m[2])
			}
		} else if m[3] != "" {
			out.Season, _ = strconv.Atoi(m[3])
		}
		out.IncludesS01 = out.Season <= 1
	} else if tgPostTVHintRe.MatchString(text) {
		out.MediaType = "tv"
		out.Season = 1
		out.IncludesS01 = true
	} else if strings.HasPrefix(strings.TrimSpace(rawTitle), "🎥") {
		out.MediaType = "movie"
	}
	return out
}

// FindMatchingTarget resolves whether a TG channel post matches an open request,
// an episode gap, or a missing Emby/FBZ library item (when auto_new_enabled is on).
func (m *TGChannelGapMatcher) FindMatchingTarget(ctx context.Context, msg plugins.TGChannelMessage) (*plugins.GapMatchTarget, error) {
	parsed := parseTGChannelPost(msg)
	if parsed.Title == "" {
		return &plugins.GapMatchTarget{
			MatchKind:  "skip",
			Skip:       true,
			ReasonCode: "parse_failed",
			Reason:     "未能从消息正文解析出有效片名",
		}, nil
	}

	// 1. Match open MediaHub requests (status 0=pending, 1=approved, 4=manual, 7=waiting_library)
	if hit := m.matchOpenRequest(ctx, parsed); hit != nil {
		return hit, nil
	}

	// 2. Match open episode gaps (gap_records status=0)
	if hit := m.matchOpenGap(ctx, parsed); hit != nil {
		return hit, nil
	}

	// 3. Resolve via TMDB and check FBZ/Emby inventory
	tmdbHit := m.resolveTMDB(ctx, parsed)
	if tmdbHit == nil {
		return &plugins.GapMatchTarget{
			MatchKind:  "skip",
			Title:      parsed.Title,
			Year:       parsed.Year,
			MediaType:  parsed.MediaType,
			Season:     parsed.Season,
			Episode:    parsed.Episode,
			Skip:       true,
			ReasonCode: "parse_failed",
			Reason:     "TMDB 未匹配到对应影视条目",
		}, nil
	}

	mediaType := tmdbHit.MediaType
	if mediaType == "" {
		mediaType = parsed.MediaType
	}
	if mediaType == "" {
		mediaType = "movie"
	}

	// Re-check open requests by resolved TMDB ID (in case Chinese/English alias differed)
	if hit := m.matchOpenRequestByTMDB(ctx, tmdbHit.ID, mediaType, parsed); hit != nil {
		return hit, nil
	}

	// Check if already in FBZ/Emby library
	if m.existsInEmby(ctx, tmdbHit.ID, mediaType) {
		return &plugins.GapMatchTarget{
			MatchKind:  "skip",
			Title:      tmdbHit.Title,
			Year:       tmdbHit.Year,
			MediaType:  mediaType,
			TMDBID:     strconv.Itoa(tmdbHit.ID),
			Season:     parsed.Season,
			Episode:    parsed.Episode,
			Skip:       true,
			ReasonCode: "emby_exists",
			Reason:     "媒体库已存在该 TMDB 条目",
		}, nil
	}

	autoNew := m.autoNewEnabled == nil || m.autoNewEnabled(ctx)
	if !autoNew {
		return &plugins.GapMatchTarget{
			MatchKind:  "skip",
			Title:      tmdbHit.Title,
			Year:       tmdbHit.Year,
			MediaType:  mediaType,
			TMDBID:     strconv.Itoa(tmdbHit.ID),
			Season:     parsed.Season,
			Episode:    parsed.Episode,
			Skip:       true,
			ReasonCode: "no_match",
			Reason:     "未命中求片/缺口且已关闭无库自动入库",
		}, nil
	}

	// S01 guard for TV shows not yet in library
	if mediaType == "tv" && parsed.Season >= 2 && !parsed.IncludesS01 {
		return &plugins.GapMatchTarget{
			MatchKind:  "skip",
			Title:      tmdbHit.Title,
			Year:       tmdbHit.Year,
			MediaType:  mediaType,
			TMDBID:     strconv.Itoa(tmdbHit.ID),
			Season:     parsed.Season,
			Episode:    parsed.Episode,
			Skip:       true,
			ReasonCode: "missing_s01",
			Reason:     fmt.Sprintf("库内缺少 S01，跳过 S%02d 防止残缺入库", parsed.Season),
		}, nil
	}

	return &plugins.GapMatchTarget{
		MatchKind: "new",
		Title:     tmdbHit.Title,
		Year:      tmdbHit.Year,
		MediaType: mediaType,
		TMDBID:    strconv.Itoa(tmdbHit.ID),
		Season:    parsed.Season,
		Episode:   parsed.Episode,
	}, nil
}

func (m *TGChannelGapMatcher) matchOpenRequest(ctx context.Context, parsed parsedTGPost) *plugins.GapMatchTarget {
	if m.dbReader == nil {
		return nil
	}
	wantNorm := normalizeTGMatchKey(parsed.Title)
	if len([]rune(wantNorm)) < 2 {
		return nil
	}
	rows, err := m.dbReader.QueryContext(ctx, `
		SELECT tmdb_id, media_type, title, year, season
		FROM media_requests
		WHERE status IN (0, 1, 4, 7)
		ORDER BY updated_at DESC
		LIMIT 200`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var (
			tmdbID    int64
			mediaType string
			title     string
			year      string
			season    int
		)
		if err := rows.Scan(&tmdbID, &mediaType, &title, &year, &season); err != nil {
			continue
		}
		if normalizeTGMatchKey(title) != wantNorm {
			continue
		}
		if parsed.Year != "" && year != "" && parsed.Year != year {
			continue
		}
		if season > 0 && parsed.Season > 0 && !parsed.IncludesS01 && parsed.Season != season {
			continue
		}
		return &plugins.GapMatchTarget{
			MatchKind: "request",
			Title:     title,
			Year:      year,
			MediaType: strings.ToLower(strings.TrimSpace(mediaType)),
			TMDBID:    strconv.FormatInt(tmdbID, 10),
			Season:    season,
			Episode:   parsed.Episode,
		}
	}
	return nil
}

func (m *TGChannelGapMatcher) matchOpenRequestByTMDB(ctx context.Context, tmdbID int, mediaType string, parsed parsedTGPost) *plugins.GapMatchTarget {
	if m.dbReader == nil || tmdbID <= 0 {
		return nil
	}
	var (
		title  string
		year   string
		season int
	)
	err := m.dbReader.QueryRowContext(ctx, `
		SELECT title, year, season
		FROM media_requests
		WHERE tmdb_id = ? AND status IN (0, 1, 4, 7)
		ORDER BY updated_at DESC
		LIMIT 1`, tmdbID).Scan(&title, &year, &season)
	if err != nil {
		return nil
	}
	return &plugins.GapMatchTarget{
		MatchKind: "request",
		Title:     title,
		Year:      year,
		MediaType: mediaType,
		TMDBID:    strconv.Itoa(tmdbID),
		Season:    season,
		Episode:   parsed.Episode,
	}
}

func (m *TGChannelGapMatcher) matchOpenGap(ctx context.Context, parsed parsedTGPost) *plugins.GapMatchTarget {
	if m.dbReader == nil {
		return nil
	}
	wantNorm := normalizeTGMatchKey(parsed.Title)
	if len([]rune(wantNorm)) < 2 {
		return nil
	}
	rows, err := m.dbReader.QueryContext(ctx, `
		SELECT series_name, season_number, episode_number
		FROM gap_records
		WHERE status = 0
		ORDER BY id DESC
		LIMIT 500`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	for rows.Next() {
		var (
			seriesName string
			season     int
			episode    int
		)
		if err := rows.Scan(&seriesName, &season, &episode); err != nil {
			continue
		}
		if normalizeTGMatchKey(seriesName) != wantNorm {
			continue
		}
		if parsed.Season > 0 && !parsed.IncludesS01 && season != parsed.Season {
			continue
		}
		tmdbID := ""
		year := parsed.Year
		if hit := m.resolveTMDB(ctx, parsedTGPost{Title: seriesName, Year: parsed.Year, MediaType: "tv"}); hit != nil {
			tmdbID = strconv.Itoa(hit.ID)
			if year == "" {
				year = hit.Year
			}
		}
		return &plugins.GapMatchTarget{
			MatchKind: "gap",
			Title:     seriesName,
			Year:      year,
			MediaType: "tv",
			TMDBID:    tmdbID,
			Season:    season,
			Episode:   episode,
		}
	}
	return nil
}

type resolvedTMDB struct {
	ID        int
	Title     string
	Year      string
	MediaType string
}

func (m *TGChannelGapMatcher) resolveTMDB(ctx context.Context, parsed parsedTGPost) *resolvedTMDB {
	if m.tmdb == nil || !m.tmdb.Configured() || strings.TrimSpace(parsed.Title) == "" {
		return nil
	}
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	var (
		resp *tmdb.SearchResponse
		err  error
	)
	switch parsed.MediaType {
	case "tv":
		resp, err = m.tmdb.SearchTV(qCtx, parsed.Title, 1)
	case "movie":
		resp, err = m.tmdb.SearchMovie(qCtx, parsed.Title, 1)
	default:
		resp, err = m.tmdb.SearchMulti(qCtx, parsed.Title, 1)
	}
	if err != nil || resp == nil || len(resp.Results) == 0 {
		if parsed.MediaType != "" {
			resp, err = m.tmdb.SearchMulti(qCtx, parsed.Title, 1)
		}
		if err != nil || resp == nil || len(resp.Results) == 0 {
			return nil
		}
	}

	wantNorm := normalizeTGMatchKey(parsed.Title)
	var best *resolvedTMDB
	bestScore := -1
	for _, it := range resp.Results {
		mt := strings.ToLower(strings.TrimSpace(it.MediaType))
		if mt == "" {
			mt = parsed.MediaType
		}
		if mt != "movie" && mt != "tv" {
			continue
		}
		disp := it.DisplayTitle()
		itemYear := extract4DigitYear(firstNonEmptyWeb(it.ReleaseDate, it.FirstAirDate))
		score := 0
		if normalizeTGMatchKey(disp) == wantNorm || normalizeTGMatchKey(it.OriginalTitle) == wantNorm || normalizeTGMatchKey(it.OriginalName) == wantNorm {
			score += 100
		} else if strings.Contains(normalizeTGMatchKey(disp), wantNorm) || strings.Contains(wantNorm, normalizeTGMatchKey(disp)) {
			score += 40
		}
		if parsed.Year != "" && itemYear != "" {
			if parsed.Year == itemYear {
				score += 50
			} else {
				score -= 30
			}
		}
		if score > bestScore {
			bestScore = score
			best = &resolvedTMDB{
				ID:        it.ID,
				Title:     disp,
				Year:      itemYear,
				MediaType: mt,
			}
		}
	}
	if best == nil || bestScore < 40 {
		return nil
	}
	return best
}

func (m *TGChannelGapMatcher) existsInEmby(ctx context.Context, tmdbID int, mediaType string) bool {
	if m.emby == nil || !m.emby.Configured() || tmdbID <= 0 {
		return false
	}
	qCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	incType := "Movie"
	if mediaType == "tv" {
		incType = "Series"
	}
	items, err := m.emby.QueryItems(qCtx, emby.ItemQueryOptions{
		AnyProviderIdEquals: fmt.Sprintf("tmdb.%d", tmdbID),
		IncludeTypes:        []string{incType},
		Recursive:           true,
		Limit:               1,
	})
	return err == nil && len(items) > 0
}

func extract4DigitYear(dateStr string) string {
	s := strings.TrimSpace(dateStr)
	if len(s) >= 4 {
		return s[:4]
	}
	return ""
}

func normalizeTGMatchKey(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
