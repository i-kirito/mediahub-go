package emby

import (
	"context"
	"encoding/json"
	"errors"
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
	ID          FBZID  `json:"id"`
	LibraryID   FBZID  `json:"libraryId"`
	Name        string `json:"name"`
	LibraryName string `json:"libraryName"`
}

type FBZMissingSummary struct {
	TotalMissing        int                 `json:"totalMissing"`
	TotalUnaired        int                 `json:"totalUnaired"`
	TotalIgnored        int                 `json:"totalIgnored"`
	AffectedSeriesCount int                 `json:"affectedSeriesCount"`
	Libraries           []FBZMissingLibrary `json:"libraries"`
}

type FBZMissingEpisode struct {
	SeriesID        FBZID  `json:"seriesId"`
	SeriesPosterTag string `json:"seriesPosterTag"`
	SeriesTitle     string `json:"seriesTitle"`
	Season          int    `json:"seasonNumber"`
	Episode         int    `json:"episodeNumber"`
	Title           string `json:"episodeTitle"`
	AirDate         string `json:"airDate"`
	Status          string `json:"status"`
	TMDBID          FBZID  `json:"tmdbId"`
	LibraryID       FBZID  `json:"libraryId"`
	LibraryName     string `json:"libraryName"`
}

type FBZMissingPage struct {
	Items      []FBZMissingEpisode `json:"items"`
	Episodes   []FBZMissingEpisode `json:"episodes"`
	NextCursor string              `json:"nextCursor"`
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
	var page FBZMissingPage
	query := url.Values{"limit": {"200"}}
	if cursor != "" {
		query.Set("cursor", cursor)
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

func (c *HTTPClient) fbzMissingRequest(ctx context.Context, suffix string, query url.Values) ([]byte, error) {
	if !c.Configured() {
		return nil, errors.New("请配置 EMBY_HOST 和 EMBY_API_KEY 后使用 FBZ 原生缺集")
	}
	// The FBZ API lives at the native application root. Prevent redirect
	// responses from forwarding X-Emby-Token to another origin.
	httpClient := *c.httpClient
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	root := &HTTPClient{baseURL: strings.TrimSuffix(c.baseURL, "/emby"), apiKey: c.apiKey, httpClient: &httpClient,
		clientName: c.clientName, deviceName: c.deviceName, deviceID: c.deviceID, clientVersion: c.clientVersion}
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
