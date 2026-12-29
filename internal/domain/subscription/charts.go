package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

// ChartItem is a normalized item fetched from any popular chart provider.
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
}

// ChartProvider is the pluggable interface for popular chart sources.
type ChartProvider interface {
	Name() string
	Supports(sourceKey string) bool
	Fetch(ctx context.Context, sourceKey string, maxItems int) ([]ChartItem, error)
}

// TMDBMetadataMatch holds TMDB enrichment metadata for items lacking tmdb_id (e.g. Douban/Bangumi).
type TMDBMetadataMatch struct {
	TMDBID        int64
	MediaType     string
	Title         string
	OriginalTitle string
	Year          int
	PosterPath    string
	Overview      string
}

// TMDBResolver optionally enriches chart items lacking tmdb_id by title & year.
type TMDBResolver interface {
	ResolveByTitle(ctx context.Context, title, mediaType string, year int) (*TMDBMetadataMatch, error)
}

const (
	defaultTMDBChartBaseURL    = "https://api.themoviedb.org/3"
	defaultDoubanChartBaseURL  = "https://movie.douban.com"
	defaultBangumiChartBaseURL = "https://api.bgm.tv"
	maxChartBodyBytes          = 4 << 20
)

// TMDBChartProvider fetches TMDB Trending / Popular / On-The-Air charts.
type TMDBChartProvider struct {
	APIKey     string
	BaseURL    string
	Language   string
	HTTPClient *http.Client
}

func (p *TMDBChartProvider) Name() string { return "tmdb" }

func (p *TMDBChartProvider) Supports(sourceKey string) bool {
	switch sourceKey {
	case "tmdb_trending_movie", "tmdb_trending_tv", "tmdb_popular_movie", "tmdb_popular_tv", "tmdb_on_the_air_tv":
		return true
	default:
		return false
	}
}

func (p *TMDBChartProvider) Fetch(ctx context.Context, sourceKey string, maxItems int) ([]ChartItem, error) {
	if p == nil || strings.TrimSpace(p.APIKey) == "" {
		return nil, errors.New("TMDB API Key 未配置，跳过 TMDB 榜单抓取")
	}
	endpoint := ""
	mediaType := "movie"
	switch sourceKey {
	case "tmdb_trending_movie":
		endpoint = "/trending/movie/week"
		mediaType = "movie"
	case "tmdb_trending_tv":
		endpoint = "/trending/tv/week"
		mediaType = "tv"
	case "tmdb_popular_movie":
		endpoint = "/movie/popular"
		mediaType = "movie"
	case "tmdb_popular_tv":
		endpoint = "/tv/popular"
		mediaType = "tv"
	case "tmdb_on_the_air_tv":
		endpoint = "/tv/on_the_air"
		mediaType = "tv"
	default:
		return nil, fmt.Errorf("unsupported tmdb chart source: %s", sourceKey)
	}

	baseURL := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultTMDBChartBaseURL
	}
	lang := strings.TrimSpace(p.Language)
	if lang == "" {
		lang = "zh-CN"
	}
	q := url.Values{}
	q.Set("api_key", strings.TrimSpace(p.APIKey))
	q.Set("language", lang)
	q.Set("page", "1")
	reqURL := baseURL + endpoint + "?" + q.Encode()

	client := p.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 12 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, redactChartError(err, p.APIKey)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, redactChartError(err, p.APIKey)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxChartBodyBytes))
	if err != nil {
		return nil, redactChartError(err, p.APIKey)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("tmdb chart %s HTTP %d", sourceKey, resp.StatusCode)
	}

	var parsed struct {
		Results []struct {
			ID            int64   `json:"id"`
			Title         string  `json:"title"`
			OriginalTitle string  `json:"original_title"`
			Name          string  `json:"name"`
			OriginalName  string  `json:"original_name"`
			ReleaseDate   string  `json:"release_date"`
			FirstAirDate  string  `json:"first_air_date"`
			VoteAverage   float64 `json:"vote_average"`
			PosterPath    string  `json:"poster_path"`
			Overview      string  `json:"overview"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("tmdb chart decode failed: %w", err)
	}

	out := make([]ChartItem, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		title := firstNonEmpty(r.Title, r.Name, r.OriginalTitle, r.OriginalName)
		if title == "" {
			continue
		}
		origTitle := firstNonEmpty(r.OriginalTitle, r.OriginalName)
		year := parseYearFromDate(firstNonEmpty(r.ReleaseDate, r.FirstAirDate))
		season := 0
		if mediaType == "tv" {
			season = 1
		}
		out = append(out, ChartItem{
			Source:        sourceKey,
			MediaType:     mediaType,
			TMDBID:        r.ID,
			Title:         title,
			OriginalTitle: origTitle,
			Year:          year,
			Rating:        r.VoteAverage,
			PosterPath:    strings.TrimSpace(r.PosterPath),
			Overview:      strings.TrimSpace(r.Overview),
			Season:        season,
		})
		if maxItems > 0 && len(out) >= maxItems {
			break
		}
	}
	return out, nil
}

// DoubanChartProvider fetches Douban popular movie/tv/animation charts with
// graceful handling of 403/anti-bot/timeout responses.
type DoubanChartProvider struct {
	BaseURL    string
	HTTPClient *http.Client
}

func (p *DoubanChartProvider) Name() string { return "douban" }

func (p *DoubanChartProvider) Supports(sourceKey string) bool {
	switch sourceKey {
	case "douban_movie", "douban_tv", "douban_animation":
		return true
	default:
		return false
	}
}

func (p *DoubanChartProvider) Fetch(ctx context.Context, sourceKey string, maxItems int) ([]ChartItem, error) {
	if maxItems <= 0 {
		maxItems = 20
	}
	q := url.Values{}
	q.Set("sort", "recommend")
	q.Set("page_limit", strconv.Itoa(maxItems))
	q.Set("page_start", "0")
	mediaType := "movie"
	switch sourceKey {
	case "douban_movie":
		q.Set("type", "movie")
		q.Set("tag", "热门")
		mediaType = "movie"
	case "douban_tv":
		q.Set("type", "tv")
		q.Set("tag", "热门")
		mediaType = "tv"
	case "douban_animation":
		q.Set("type", "tv")
		q.Set("tag", "日本动画")
		mediaType = "tv"
	default:
		return nil, fmt.Errorf("unsupported douban chart source: %s", sourceKey)
	}

	baseURL := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultDoubanChartBaseURL
	}
	reqURL := baseURL + "/j/search_subjects?" + q.Encode()

	client := p.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36")
	req.Header.Set("Referer", "https://movie.douban.com/")
	req.Header.Set("Accept", "application/json, text/plain, */*")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("豆瓣榜单请求失败 (%s): %w", sourceKey, redactChartError(err, ""))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxChartBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("豆瓣榜单读取失败 (%s): %w", sourceKey, redactChartError(err, ""))
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return nil, fmt.Errorf("豆瓣榜单触发反爬/限流 HTTP %d (%s)", resp.StatusCode, sourceKey)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("豆瓣榜单 HTTP %d (%s)", resp.StatusCode, sourceKey)
	}

	var parsed struct {
		Subjects []struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Rate        string `json:"rate"`
			Cover       string `json:"cover"`
			Year        string `json:"year"`
			ReleaseDate string `json:"release_date"`
			PubDate     string `json:"pubdate"`
		} `json:"subjects"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("豆瓣榜单返回非预期 JSON (%s): %w", sourceKey, err)
	}

	out := make([]ChartItem, 0, len(parsed.Subjects))
	for _, s := range parsed.Subjects {
		title := strings.TrimSpace(s.Title)
		if title == "" {
			continue
		}
		rating, _ := strconv.ParseFloat(strings.TrimSpace(s.Rate), 64)
		year := parseYearFromDate(firstNonEmpty(s.Year, s.ReleaseDate, s.PubDate))
		if year == 0 {
			year = extractYearFromTitle(title)
		}
		season := 0
		if mediaType == "tv" {
			season = 1
		}
		out = append(out, ChartItem{
			Source:     sourceKey,
			MediaType:  mediaType,
			Title:      title,
			Year:       year,
			Rating:     rating,
			PosterPath: strings.TrimSpace(s.Cover),
			Season:     season,
		})
		if maxItems > 0 && len(out) >= maxItems {
			break
		}
	}
	return out, nil
}

// BangumiChartProvider fetches the official Bangumi daily/seasonal broadcast calendar.
type BangumiChartProvider struct {
	BaseURL    string
	UserAgent  string
	HTTPClient *http.Client
}

func (p *BangumiChartProvider) Name() string { return "bangumi" }

func (p *BangumiChartProvider) Supports(sourceKey string) bool {
	return sourceKey == "bangumi_calendar"
}

func (p *BangumiChartProvider) Fetch(ctx context.Context, sourceKey string, maxItems int) ([]ChartItem, error) {
	if sourceKey != "bangumi_calendar" {
		return nil, fmt.Errorf("unsupported bangumi chart source: %s", sourceKey)
	}
	baseURL := strings.TrimRight(strings.TrimSpace(p.BaseURL), "/")
	if baseURL == "" {
		baseURL = defaultBangumiChartBaseURL
	}
	reqURL := baseURL + "/calendar"

	client := p.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return nil, err
	}
	ua := strings.TrimSpace(p.UserAgent)
	if ua == "" {
		ua = "MediaHub-Go/2.1 (+https://github.com/i-kirito/mediahub-go)"
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Bangumi 放送表请求失败: %w", redactChartError(err, ""))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxChartBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("Bangumi 放送表读取失败: %w", redactChartError(err, ""))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Bangumi 放送表 HTTP %d", resp.StatusCode)
	}

	var days []struct {
		Items []struct {
			ID      int    `json:"id"`
			Name    string `json:"name"`
			NameCN  string `json:"name_cn"`
			AirDate string `json:"air_date"`
			Summary string `json:"summary"`
			Rating  struct {
				Score float64 `json:"score"`
			} `json:"rating"`
			Images struct {
				Large  string `json:"large"`
				Common string `json:"common"`
				Medium string `json:"medium"`
			} `json:"images"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &days); err != nil {
		return nil, fmt.Errorf("Bangumi 放送表 JSON 解析失败: %w", err)
	}

	out := make([]ChartItem, 0)
	seen := make(map[string]struct{})
	for _, day := range days {
		for _, it := range day.Items {
			title := firstNonEmpty(it.NameCN, it.Name)
			if title == "" {
				continue
			}
			key := NormalizeTitleKey(title)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, ChartItem{
				Source:        sourceKey,
				MediaType:     "tv",
				Title:         title,
				OriginalTitle: strings.TrimSpace(it.Name),
				Year:          parseYearFromDate(it.AirDate),
				Rating:        it.Rating.Score,
				PosterPath:    normalizeBangumiPosterURL(firstNonEmpty(it.Images.Large, it.Images.Common, it.Images.Medium)),
				Overview:      strings.TrimSpace(it.Summary),
				Season:        1,
			})
			if maxItems > 0 && len(out) >= maxItems {
				return out, nil
			}
		}
	}
	return out, nil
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

// BuildExternalHTTPClient creates an HTTP client using optional forward proxyURL (for TMDB/Bangumi).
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
