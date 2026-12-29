package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	fbzRankingsPath     = "/api/rankings"
	fbzRankingsSyncPath = "/api/rankings/charts/sync"

	// FBZRankingsMaxLimit is the upstream hard cap enforced by FBZ /api/rankings.
	FBZRankingsMaxLimit     = 100
	fbzRankingsFetchTimeout = 15 * time.Second
	fbzRankingsSyncTimeout  = 30 * time.Second
)

// FBZFlexInt parses JSON numbers or numeric strings (including YYYY-MM-DD dates) into an int.
type FBZFlexInt int

func (f *FBZFlexInt) UnmarshalJSON(raw []byte) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == `""` {
		*f = 0
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		if len(s) >= 4 {
			if y, err := strconv.Atoi(s[:4]); err == nil && len(s) >= 7 && (s[4] == '-' || s[4] == '/') {
				*f = FBZFlexInt(y)
				return nil
			}
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			if fl, fErr := strconv.ParseFloat(s, 64); fErr == nil {
				*f = FBZFlexInt(int(fl))
				return nil
			}
			*f = 0
			return nil
		}
		*f = FBZFlexInt(n)
		return nil
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err != nil {
		return err
	}
	*f = FBZFlexInt(int(num))
	return nil
}

// FBZFlexFloat parses JSON numbers or numeric strings into a float64.
type FBZFlexFloat float64

func (f *FBZFlexFloat) UnmarshalJSON(raw []byte) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == `""` {
		*f = 0
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			*f = 0
			return nil
		}
		*f = FBZFlexFloat(v)
		return nil
	}
	var num float64
	if err := json.Unmarshal(raw, &num); err != nil {
		return err
	}
	*f = FBZFlexFloat(num)
	return nil
}

// FBZRankingChartMeta describes one dynamically discovered external ranking chart from FBZ.
type FBZRankingChartMeta struct {
	ChartKey     string `json:"chartKey"`
	Name         string `json:"name"`
	SourcePlugin string `json:"sourcePlugin"`
	Description  string `json:"description"`
	Kind         string `json:"kind"`
	Icon         string `json:"icon"`
	ItemCount    int    `json:"itemCount"`
	SyncedAt     string `json:"syncedAt"`
}

// FBZRankingItem represents a single entry returned by FBZ GET /api/rankings?tab=external.
type FBZRankingItem struct {
	Rank           int          `json:"rank"`
	ChartRank      int          `json:"chartRank"`
	ID             FBZID        `json:"id"`
	LibraryID      FBZID        `json:"libraryId"`
	ItemType       string       `json:"itemType"`
	DetailType     string       `json:"detailType"`
	Title          string       `json:"title"`
	OriginalTitle  string       `json:"originalTitle"`
	Year           FBZFlexInt   `json:"year"`
	Rating         FBZFlexFloat `json:"rating"`
	OfficialRating string       `json:"officialRating"`
	Poster         string       `json:"poster"`
	Backdrop       string       `json:"backdrop"`
	Genres         []string     `json:"genres"`
	PlayCount      int          `json:"playCount"`
	FavoriteCount  int          `json:"favoriteCount"`
	CreatedAt      string       `json:"createdAt"`
	IsAdult        bool         `json:"isAdult"`
	InLibrary      bool         `json:"inLibrary"`
	TMDBID         FBZID        `json:"tmdbId"`
	DoubanID       FBZID        `json:"doubanId"`
}

// ParsedTMDBID safely parses the string/numeric tmdbId into a positive int64 (0 when absent/invalid).
func (it FBZRankingItem) ParsedTMDBID() int64 {
	raw := strings.TrimSpace(string(it.TMDBID))
	if raw == "" {
		return 0
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// FBZExternalRankingsResponse mirrors FBZ GET /api/rankings?tab=external.
type FBZExternalRankingsResponse struct {
	Tab             string                `json:"tab"`
	Window          string                `json:"window"`
	ChartKey        string                `json:"chartKey"`
	ChartName       string                `json:"chartName"`
	TotalCount      int                   `json:"totalCount"`
	MatchedCount    int                   `json:"matchedCount"`
	MissingCount    int                   `json:"missingCount"`
	AvailableCharts []FBZRankingChartMeta `json:"availableCharts"`
	Items           []FBZRankingItem      `json:"items"`
}

// FBZRankingChartsSyncResult mirrors FBZ POST /api/rankings/charts/sync.
type FBZRankingChartsSyncResult struct {
	ChartsUpdated  int `json:"chartsUpdated"`
	EntriesWritten int `json:"entriesWritten"`
}

// ClampFBZRankingsLimit normalizes a requested chart limit into [1, FBZRankingsMaxLimit].
func ClampFBZRankingsLimit(limit, defaultLimit int) int {
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit <= 0 {
		limit = 1
	}
	if limit > FBZRankingsMaxLimit {
		limit = FBZRankingsMaxLimit
	}
	return limit
}

func (c *HTTPClient) fbzRankingsCall(ctx context.Context, timeout time.Duration, method, path string, query url.Values, body any) ([]byte, error) {
	if c == nil || !c.Configured() {
		return nil, ErrNotConfigured
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// FBZ native API lives at application root (outside /emby) and must never
	// follow redirects that could forward X-Emby-Token to another origin.
	root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	if root.httpClient != nil {
		root.httpClient.Timeout = 0
	}
	return root.doRaw(callCtx, method, path, query, body, true)
}

// FetchExternalRankings fetches the external ranking chart catalog and optional chart entries
// from FBZ GET /api/rankings?tab=external&limit=<1..100>[&chart=<chartKey>].
func (c *HTTPClient) FetchExternalRankings(ctx context.Context, chartKey string, limit int) (*FBZExternalRankingsResponse, error) {
	key := strings.TrimSpace(chartKey)
	defaultLimit := 20
	if key == "" {
		defaultLimit = 1
	}
	clamped := ClampFBZRankingsLimit(limit, defaultLimit)

	query := url.Values{
		"tab":   {"external"},
		"limit": {strconv.Itoa(clamped)},
	}
	if key != "" {
		query.Set("chart", key)
	}

	raw, err := c.fbzRankingsCall(ctx, fbzRankingsFetchTimeout, http.MethodGet, fbzRankingsPath, query, nil)
	if err != nil {
		return nil, err
	}

	// Guard against HTML login pages or unrelated JSON masquerading as empty charts.
	var shape struct {
		AvailableCharts *json.RawMessage `json:"availableCharts"`
		Items           *json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil || (shape.AvailableCharts == nil && shape.Items == nil) {
		return nil, errors.New("FBZ 排行榜响应格式无效")
	}

	var resp FBZExternalRankingsResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("解析 FBZ 排行榜响应失败: %w", err)
	}
	if key != "" && strings.TrimSpace(resp.ChartKey) != "" && !strings.EqualFold(strings.TrimSpace(resp.ChartKey), key) {
		return nil, fmt.Errorf("FBZ 排行榜 %q 不存在或已变更（上游返回 %q）", key, strings.TrimSpace(resp.ChartKey))
	}
	if resp.AvailableCharts == nil {
		resp.AvailableCharts = []FBZRankingChartMeta{}
	}
	if resp.Items == nil {
		resp.Items = []FBZRankingItem{}
	}
	return &resp, nil
}

// ListExternalRankingCharts fetches the live dynamic external chart catalog from FBZ.
func (c *HTTPClient) ListExternalRankingCharts(ctx context.Context) ([]FBZRankingChartMeta, error) {
	resp, err := c.FetchExternalRankings(ctx, "", 1)
	if err != nil {
		return nil, err
	}
	return resp.AvailableCharts, nil
}

// SyncExternalRankingCharts triggers FBZ POST /api/rankings/charts/sync to refresh external charts upstream.
func (c *HTTPClient) SyncExternalRankingCharts(ctx context.Context) (*FBZRankingChartsSyncResult, error) {
	raw, err := c.fbzRankingsCall(ctx, fbzRankingsSyncTimeout, http.MethodPost, fbzRankingsSyncPath, nil, map[string]any{})
	if err != nil {
		return nil, err
	}
	var out FBZRankingChartsSyncResult
	if len(bytes.TrimSpace(raw)) == 0 {
		return &out, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("解析 FBZ 榜单同步响应失败: %w", err)
	}
	return &out, nil
}
