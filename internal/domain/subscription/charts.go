package subscription

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

// ChartItem is a normalized item fetched from a ranking chart provider.
type ChartItem struct {
	Source        string
	MediaType     string // movie | tv
	TMDBID        int64
	Title         string
	OriginalTitle string
	Year          int
	Rating        float64
	PosterPath    string
	Overview      string
	Season        int
	InLibrary     bool
	IsAdult       bool
}

// ChartProvider is the pluggable interface for ranking chart sources.
type ChartProvider interface {
	Name() string
	Supports(sourceKey string) bool
	Fetch(ctx context.Context, sourceKey string, maxItems int) ([]ChartItem, error)
}

// FBZRankingsClient abstracts FBZ v0.2.64+ external rankings HTTP operations.
type FBZRankingsClient interface {
	Configured() bool
	ListExternalRankingCharts(ctx context.Context) ([]FBZRankingChart, error)
	FetchExternalRankingChart(ctx context.Context, chartKey string, limit int) (chartKind string, items []FBZRankingItem, err error)
	SyncExternalRankingCharts(ctx context.Context) (*FBZRankingSyncResult, error)
}

// TMDBMetadataMatch holds TMDB enrichment metadata for items lacking tmdb_id.
type TMDBMetadataMatch struct {
	TMDBID         int64
	MediaType      string
	Title          string
	OriginalTitle  string
	Year           int
	PosterPath     string
	Overview       string
	LatestSeason   int
	SeasonEpisodes map[int]int
}

// TMDBResolver optionally enriches chart items lacking tmdb_id by title & year.
type TMDBResolver interface {
	ResolveByTitle(ctx context.Context, title, mediaType string, year int) (*TMDBMetadataMatch, error)
}

// TMDBDetailResolver is an optional extension of TMDBResolver that fetches exact
// metadata (including TV latest season and episode counts) directly by TMDB ID.
type TMDBDetailResolver interface {
	ResolveByTMDBID(ctx context.Context, mediaType string, tmdbID int64) (*TMDBMetadataMatch, error)
}

// FBZChartProvider adapts an FBZRankingsClient into a ChartProvider.
type FBZChartProvider struct {
	Client FBZRankingsClient
}

func (p *FBZChartProvider) Name() string { return "fbz" }

func (p *FBZChartProvider) Supports(sourceKey string) bool {
	return strings.TrimSpace(sourceKey) != ""
}

func (p *FBZChartProvider) Fetch(ctx context.Context, sourceKey string, maxItems int) ([]ChartItem, error) {
	if p == nil || p.Client == nil || !p.Client.Configured() {
		return nil, ErrFBZNotConfigured
	}
	key := strings.TrimSpace(sourceKey)
	if key == "" {
		return nil, ErrInvalidArgument
	}
	limit := clampPopularMaxItems(maxItems)
	chartKind, rawItems, err := p.Client.FetchExternalRankingChart(ctx, key, limit)
	if err != nil {
		return nil, redactChartError(err, "")
	}

	out := make([]ChartItem, 0, len(rawItems))
	for _, raw := range rawItems {
		item, ok := ConvertFBZRankingItem(key, chartKind, raw)
		if !ok {
			continue
		}
		out = append(out, item)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// NormalizeFBZChartKind normalizes FBZ chart kind metadata into movie | tv | mixed.
func NormalizeFBZChartKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "movies", "film":
		return "movie"
	case "tv", "series", "show", "shows", "anime":
		return "tv"
	default:
		return "mixed"
	}
}

// NormalizeFBZItemMediaType resolves an FBZ item's media type into "movie" or "tv".
// Priority: detailType -> itemType -> chartKind -> "movie".
// Never force all items in a chart by chartKind alone because movie charts may contain occasional series.
func NormalizeFBZItemMediaType(detailType, itemType, chartKind string) string {
	for _, candidate := range []string{detailType, itemType, chartKind} {
		switch strings.ToLower(strings.TrimSpace(candidate)) {
		case "tv", "series", "show", "shows", "anime", "episode", "season", "电视剧", "剧集", "番剧", "动漫":
			return "tv"
		case "movie", "movies", "film", "电影":
			return "movie"
		}
	}
	return "movie"
}

var (
	safeFBZItemIDRe       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	fbzPrimaryImagePathRe = regexp.MustCompile(`(?i)^/Items/([A-Za-z0-9_-]{1,128})/Images/Primary(?:[/?].*)?$`)
	safeTMDBSingleFileRe  = regexp.MustCompile(`^/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp)$`)
)

// NormalizeFBZPosterPath converts FBZ dual-form poster paths into safe MediaHub paths/URLs:
//   - FBZ relative item paths (/Items/<id>/Images/Primary) -> MediaHub proxy /api/proxy/image/<id>/primary (never exposing api_key)
//   - http://lain.bgm.tv/... -> https://lain.bgm.tv/... (for /api/proxy/external_poster)
//   - TMDB / Douban / Bangumi HTTPS URLs preserved without leaking any credential query parameters.
func NormalizeFBZPosterPath(poster, itemID string, inLibrary bool) string {
	raw := strings.TrimSpace(poster)
	if raw == "" {
		if inLibrary && safeFBZItemIDRe.MatchString(strings.TrimSpace(itemID)) {
			return "/api/proxy/image/" + strings.TrimSpace(itemID) + "/primary"
		}
		return ""
	}
	if m := fbzPrimaryImagePathRe.FindStringSubmatch(raw); len(m) == 2 {
		return "/api/proxy/image/" + m[1] + "/primary"
	}
	if strings.HasPrefix(raw, "/") {
		if safeTMDBSingleFileRe.MatchString(raw) {
			return raw
		}
		cleanID := strings.TrimSpace(itemID)
		if (inLibrary || strings.HasPrefix(strings.ToLower(raw), "/items/")) && safeFBZItemIDRe.MatchString(cleanID) {
			return "/api/proxy/image/" + cleanID + "/primary"
		}
		return ""
	}
	normalized := normalizeBangumiPosterURL(raw)
	if u, err := url.Parse(normalized); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
		if m := fbzPrimaryImagePathRe.FindStringSubmatch(u.Path); len(m) == 2 {
			return "/api/proxy/image/" + m[1] + "/primary"
		}
		if u.RawQuery != "" {
			q := u.Query()
			for k := range q {
				switch strings.ToLower(k) {
				case "api_key", "apikey", "x-emby-token", "token", "access_token":
					q.Del(k)
				}
			}
			u.RawQuery = q.Encode()
			normalized = u.String()
		}
		return normalized
	}
	return ""
}

// ConvertFBZRankingItem transforms a raw FBZ ranking item into a normalized ChartItem.
// Note: DoubanID is intentionally never used to query Douban (e.g. bangumi_today stores Bangumi subject IDs in doubanId).
func ConvertFBZRankingItem(chartKey, chartKind string, raw FBZRankingItem) (ChartItem, bool) {
	title := firstNonEmpty(raw.Title, raw.OriginalTitle)
	if title == "" {
		return ChartItem{}, false
	}
	mt := NormalizeFBZItemMediaType(raw.DetailType, raw.ItemType, chartKind)
	year := raw.Year
	if year <= 0 {
		year = extractYearFromTitle(title)
	}
	season := 0
	if mt == "tv" {
		season = 1
	}
	return ChartItem{
		Source:        strings.TrimSpace(chartKey),
		MediaType:     mt,
		TMDBID:        raw.TMDBID,
		Title:         title,
		OriginalTitle: strings.TrimSpace(raw.OriginalTitle),
		Year:          year,
		Rating:        raw.Rating,
		PosterPath:    NormalizeFBZPosterPath(raw.Poster, raw.ID, raw.InLibrary),
		Season:        season,
		InLibrary:     raw.InLibrary,
		IsAdult:       raw.IsAdult,
	}, true
}

func clampPopularMaxItems(n int) int {
	if n <= 0 {
		return DefaultPopularChartMaxItems
	}
	if n > PopularMaxFetchLimit {
		return PopularMaxFetchLimit
	}
	return n
}

func normalizeBangumiPosterURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	if u.Scheme != "http" || u.User != nil || !strings.EqualFold(u.Hostname(), "lain.bgm.tv") {
		return s
	}
	if strings.HasSuffix(u.Host, ":") {
		return s
	}
	if port := u.Port(); port != "" && port != "80" {
		return s
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Path == "" {
		return s
	}
	return "https://lain.bgm.tv" + u.Path
}

// BuildExternalHTTPClient creates an HTTP client using optional forward proxyURL.
func BuildExternalHTTPClient(proxyURL string, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 12 * time.Second
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if raw := strings.TrimSpace(proxyURL); raw != "" {
		if parsed, err := url.Parse(raw); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			tr.Proxy = http.ProxyURL(parsed)
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
}

var titleYearRe = regexp.MustCompile(`[\(\[（]((?:19|20)\d{2})[\)\]）]`)

func extractYearFromTitle(title string) int {
	m := titleYearRe.FindStringSubmatch(strings.TrimSpace(title))
	if len(m) != 2 {
		return 0
	}
	return parseYearFromDate(m[1])
}

func parseYearFromDate(raw string) int {
	s := strings.TrimSpace(raw)
	if len(s) < 4 {
		return 0
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil || y < 1900 || y > 2100 {
		return 0
	}
	return y
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

var proxyCredsRe = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)([^/\s@]+)@`)

func redactChartError(err error, secret string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if s := strings.TrimSpace(secret); s != "" {
		msg = strings.ReplaceAll(msg, s, logx.RedactedValue)
		msg = strings.ReplaceAll(msg, url.QueryEscape(s), logx.RedactedValue)
	}
	msg = proxyCredsRe.ReplaceAllString(msg, "${1}"+logx.RedactedValue+"@")
	msg = logx.RedactInlineSecrets(msg)
	return errors.New(msg)
}
