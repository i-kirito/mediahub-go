package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type FBZID string

func (id *FBZID) UnmarshalJSON(raw []byte) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '"' {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		*id = FBZID(value)
		return nil
	}
	// IDs can be JSON numbers. Preserve their spelling without a float conversion.
	if _, err := strconv.ParseUint(string(raw), 10, 64); err != nil {
		return errors.New("FBZ ID 格式无效")
	}
	*id = FBZID(raw)
	return nil
}

type FBZMissingLibrary struct {
	ID                  FBZID  `json:"id,omitempty"`
	LibraryID           FBZID  `json:"libraryId,omitempty"`
	Name                string `json:"name,omitempty"`
	LibraryName         string `json:"libraryName,omitempty"`
	LibraryType         string `json:"libraryType,omitempty"`
	MissingCount        int    `json:"missingCount,omitempty"`
	UnairedCount        int    `json:"unairedCount,omitempty"`
	IgnoredCount        int    `json:"ignoredCount,omitempty"`
	GraceCount          int    `json:"graceCount,omitempty"`
	PendingCount        int    `json:"pendingCount,omitempty"`
	MissingSeasonCount  int    `json:"missingSeasonCount,omitempty"`
	AffectedSeriesCount int    `json:"affectedSeriesCount,omitempty"`
	TotalSeriesCount    int    `json:"totalSeriesCount,omitempty"`
	LastDetectedAt      string `json:"lastDetectedAt,omitempty"`
}

type FBZMissingSummary struct {
	TotalMissing        int                 `json:"totalMissing"`
	TotalUnaired        int                 `json:"totalUnaired"`
	TotalIgnored        int                 `json:"totalIgnored"`
	TotalGrace          int                 `json:"totalGrace,omitempty"`
	TotalPending        int                 `json:"totalPending,omitempty"`
	TotalMissingSeason  int                 `json:"totalMissingSeason,omitempty"`
	AffectedSeriesCount int                 `json:"affectedSeriesCount"`
	Libraries           []FBZMissingLibrary `json:"libraries"`
}

type FBZMissingEpisode struct {
	ID              FBZID  `json:"id,omitempty"`
	SeriesID        FBZID  `json:"seriesId"`
	SeriesPosterTag string `json:"seriesPosterTag"`
	SeriesStatus    string `json:"seriesStatus,omitempty"`
	SeriesTitle     string `json:"seriesTitle"`
	Season          int    `json:"seasonNumber"`
	Episode         int    `json:"episodeNumber"`
	EpisodeName     string `json:"episodeName,omitempty"`
	Title           string `json:"episodeTitle,omitempty"`
	AirDate         string `json:"airDate"`
	Status          string `json:"status"`
	TMDBID          FBZID  `json:"tmdbId"`
	LibraryID       FBZID  `json:"libraryId"`
	LibraryName     string `json:"libraryName"`
	DetectedAt      string `json:"detectedAt,omitempty"`
	IgnoredAt       string `json:"ignoredAt,omitempty"`
	DetectionMode   string `json:"detectionMode,omitempty"`
}

type FBZMissingPage struct {
	Items      []FBZMissingEpisode `json:"items"`
	Episodes   []FBZMissingEpisode `json:"episodes"`
	NextCursor string              `json:"nextCursor"`
}

// FBZMissingPageOptions configures optional pagination and filtering for
// GET /api/admin/missing-episodes (FBZ v0.2.76+).
type FBZMissingPageOptions struct {
	Cursor      string
	SeriesState string // "", "all", "ended", "ongoing"
}

// NormalizeSeriesState maps a raw FBZ / TMDB seriesStatus string onto FBZ
// v0.2.76 canonical completion states: "ended", "ongoing", or "".
func NormalizeSeriesState(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ended", "canceled", "cancelled", "已完结", "完结":
		return "ended"
	case "returning series", "continuing", "returning", "in production", "planned", "pilot", "连载中", "播出中", "更新中":
		return "ongoing"
	default:
		return ""
	}
}

func (c *HTTPClient) FBZMissingSummary(ctx context.Context) (FBZMissingSummary, error) {
	var out FBZMissingSummary
	raw, err := c.fbzMissingRequest(ctx, "/summary", nil)
	if err != nil {
		return out, err
	}
	// A successful HTML login page or an unrelated JSON response must not
	// erase the previous snapshot by masquerading as an empty FBZ summary.
	var shape struct {
		TotalMissing *int `json:"totalMissing"`
	}
	if json.Unmarshal(raw, &shape) != nil || shape.TotalMissing == nil || json.Unmarshal(raw, &out) != nil {
		return out, errors.New("FBZ 原生缺集汇总响应格式无效")
	}
	return out, nil
}

func (c *HTTPClient) FBZMissingPage(ctx context.Context, cursor string) (FBZMissingPage, error) {
	return c.FBZMissingPageWithOptions(ctx, FBZMissingPageOptions{Cursor: cursor})
}

// FBZMissingPageWithOptions fetches one page of missing episodes from FBZ,
// forwarding seriesState only when explicitly "ended" or "ongoing" (omitting it
// for empty or "all" to stay compatible with both FBZ v0.2.76 and earlier).
func (c *HTTPClient) FBZMissingPageWithOptions(ctx context.Context, opts FBZMissingPageOptions) (FBZMissingPage, error) {
	var page FBZMissingPage
	query := url.Values{
		"status": {"missing"},
		"limit":  {"200"},
	}
	if opts.Cursor != "" {
		query.Set("cursor", opts.Cursor)
	}
	switch state := strings.ToLower(strings.TrimSpace(opts.SeriesState)); state {
	case "", "all":
	case "ended", "ongoing":
		query.Set("seriesState", state)
	default:
		return page, fmt.Errorf("%w: seriesState must be one of: all, ended, ongoing", ErrInvalidArgument)
	}
	raw, err := c.fbzMissingRequest(ctx, "", query)
	if err != nil {
		return page, err
	}
	if json.Unmarshal(raw, &page) != nil || (page.Items == nil && page.Episodes == nil) {
		return page, errors.New("FBZ 原生缺集列表响应格式无效")
	}
	if page.Items == nil {
		page.Items = page.Episodes
	}
	return page, nil
}

// FBZTriggerMissingScan explicitly triggers an upstream FBZ native missing-episode scan.
func (c *HTTPClient) FBZTriggerMissingScan(ctx context.Context) error {
	if !c.Configured() {
		return errors.New("请配置 EMBY_HOST 和 EMBY_API_KEY 后使用 FBZ 原生缺集")
	}
	root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	_, err := root.doRaw(ctx, http.MethodPost, "/api/admin/missing-episodes/scan", nil, map[string]any{}, true)
	return err
}

// FBZIgnoreMissingSeason ignores an entire season of missing episodes on FBZ v0.2.70+.
func (c *HTTPClient) FBZIgnoreMissingSeason(ctx context.Context, seriesID string, seasonNumber int) error {
	if !c.Configured() {
		return errors.New("请配置 EMBY_HOST 和 EMBY_API_KEY 后使用 FBZ 原生缺集")
	}
	sid := strings.TrimSpace(seriesID)
	if sid == "" || sid == "." || sid == ".." || strings.Contains(sid, "/") || strings.Contains(sid, "\\") || strings.Contains(sid, "..") || seasonNumber < 0 {
		return ErrInvalidArgument
	}
	root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	path := "/api/admin/missing-episodes/series/" + url.PathEscape(sid) + "/ignore-season"
	body := struct {
		SeasonNumber int `json:"seasonNumber"`
	}{SeasonNumber: seasonNumber}
	_, err := root.doRaw(ctx, http.MethodPost, path, nil, body, true)
	return err
}

func (c *HTTPClient) fbzMissingRequest(ctx context.Context, suffix string, query url.Values) ([]byte, error) {
	if !c.Configured() {
		return nil, errors.New("请配置 EMBY_HOST 和 EMBY_API_KEY 后使用 FBZ 原生缺集")
	}
	// The FBZ API lives at the native application root. Prevent redirect
	// responses from forwarding X-Emby-Token to another origin.
	root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	return root.doRaw(ctx, http.MethodGet, "/api/admin/missing-episodes"+suffix, query, nil, true)
}

// FBZSeriesTMDBID reads only the provider identifiers of the requested series.
func (c *HTTPClient) FBZSeriesTMDBID(ctx context.Context, seriesID string) (int, error) {
	items, err := c.QueryItems(ctx, ItemQueryOptions{IDs: []string{seriesID}, Fields: "ProviderIds"})
	if err != nil {
		return 0, err
	}
	for _, item := range items {
		if item.ID != seriesID {
			continue
		}
		for provider, value := range item.ProviderIDs {
			if strings.EqualFold(provider, "Tmdb") {
				id, _ := strconv.Atoi(strings.TrimSpace(value))
				return max(0, id), nil
			}
		}
	}
	return 0, nil
}
