package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const fbzRequestsPath = "/api/admin/requests"

var fbzRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)

type FBZRequest struct {
	ID                   string  `json:"id"`
	MediaType            string  `json:"mediaType"`
	TMDBID               int64   `json:"tmdbId"`
	Title                string  `json:"title"`
	OriginalTitle        string  `json:"originalTitle"`
	Year                 int     `json:"year"`
	ReleaseDate          string  `json:"releaseDate"`
	PosterURL            string  `json:"posterUrl"`
	Overview             string  `json:"overview"`
	VoteAverage          float64 `json:"voteAverage"`
	SeasonNumbers        []int   `json:"seasonNumbers"`
	Status               string  `json:"status"`
	VoteCount            int     `json:"voteCount"`
	RequesterUsername    string  `json:"requesterUsername"`
	UserNote             string  `json:"userNote"`
	AdminNote            string  `json:"adminNote"`
	RejectReason         string  `json:"rejectReason"`
	FulfilledMediaItemID FBZID   `json:"fulfilledMediaItemId"`
	CreatedAt            string  `json:"createdAt"`
	UpdatedAt            string  `json:"updatedAt"`
}

func (r FBZRequest) ValidID() bool {
	return fbzRequestID.MatchString(r.ID)
}

func (r FBZRequest) ValidateMediaScope() error {
	if r.TMDBID <= 0 || int64(int(r.TMDBID)) != r.TMDBID || (r.MediaType != "movie" && r.MediaType != "tv") {
		return errors.New("FBZ 求片媒体类型或 TMDB ID 无效")
	}
	if len(r.SeasonNumbers) > 100 {
		return errors.New("FBZ 求片季数超限")
	}
	for _, season := range r.SeasonNumbers {
		if season < 0 || season > 9999 {
			return errors.New("FBZ 求片季号无效")
		}
	}
	return nil
}

func (c *HTTPClient) fbzNoRedirect(baseURL string) *HTTPClient {
	client := *c.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &HTTPClient{baseURL: baseURL, apiKey: c.apiKey, httpClient: &client,
		clientName: c.clientName, deviceName: c.deviceName, deviceID: c.deviceID, clientVersion: c.clientVersion}
}

func (c *HTTPClient) fbzRequestsCall(ctx context.Context, method, path string, query url.Values, body any) ([]byte, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby")).doRaw(ctx, method, path, query, body, true)
}

func (c *HTTPClient) ListFBZRequests(ctx context.Context, statusFilter string) ([]FBZRequest, error) {
	query := make(url.Values)
	if statusFilter != "" {
		query.Set("status", statusFilter)
	}
	raw, err := c.fbzRequestsCall(ctx, http.MethodGet, fbzRequestsPath, query, nil)
	if err != nil {
		return nil, err
	}
	var requests []FBZRequest
	if json.Unmarshal(raw, &requests) != nil || requests == nil {
		return nil, errors.New("FBZ 求片列表响应格式无效")
	}
	ids := make(map[string]bool, len(requests))
	for i := range requests {
		req := &requests[i]
		if !req.ValidID() || ids[req.ID] {
			return nil, errors.New("FBZ 求片 ID 格式无效或重复")
		}
		ids[req.ID] = true
		if req.SeasonNumbers == nil {
			req.SeasonNumbers = []int{}
		}
	}
	return requests, nil
}

func (c *HTTPClient) updateFBZRequest(ctx context.Context, id, action string, body map[string]string) error {
	if !fbzRequestID.MatchString(id) {
		return errors.New("FBZ 求片 ID 格式无效")
	}
	raw, err := c.fbzRequestsCall(ctx, http.MethodPost, fbzRequestsPath+"/"+url.PathEscape(id)+"/"+action, nil, body)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return err
	}
	var receipt struct {
		Success *bool `json:"success"`
		OK      *bool `json:"ok"`
	}
	if json.Unmarshal(raw, &receipt) != nil || (receipt.Success != nil && !*receipt.Success) ||
		(receipt.OK != nil && !*receipt.OK) {
		return errors.New("FBZ 求片状态响应未确认成功")
	}
	return nil
}

func (c *HTTPClient) ApproveFBZRequest(ctx context.Context, id, note string) error {
	return c.updateFBZRequest(ctx, id, "approve", map[string]string{"note": note})
}

func (c *HTTPClient) MarkFBZRequestProcessing(ctx context.Context, id, note string) error {
	return c.updateFBZRequest(ctx, id, "processing", map[string]string{"note": note})
}

func (c *HTTPClient) RejectFBZRequest(ctx context.Context, id, reason string) error {
	return c.updateFBZRequest(ctx, id, "reject", map[string]string{"reason": reason})
}

func (c *HTTPClient) FulfillFBZRequest(ctx context.Context, id, note string) error {
	body := map[string]string{}
	if note != "" {
		body["note"] = note
	}
	return c.updateFBZRequest(ctx, id, "fulfill", body)
}

type fbzInventoryItem struct {
	MediaItem
	Season  *int `json:"ParentIndexNumber"`
	Missing bool `json:"IsMissing"`
}

func (c *HTTPClient) fbzInventory(ctx context.Context, q url.Values) ([]fbzInventoryItem, error) {
	var response struct{ Items []fbzInventoryItem }
	if err := c.doJSON(ctx, http.MethodGet, "/Items", q, nil, true, &response); err != nil {
		return nil, err
	}
	if response.Items == nil {
		return nil, errors.New("FBZ 媒体库响应格式无效")
	}
	return response.Items, nil
}

// FBZRequestMissingSeasons returns [0] for a missing movie or an unscoped TV
// request with no episodes. An empty slice confirms every requested scope.
func (c *HTTPClient) FBZRequestMissingSeasons(ctx context.Context, req FBZRequest) ([]int, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	if err := req.ValidateMediaScope(); err != nil {
		return nil, err
	}
	kind := "Movie"
	if req.MediaType == "tv" {
		kind = "Series"
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := c.fbzNoRedirect(c.baseURL)
	id := strconv.FormatInt(req.TMDBID, 10)
	items, err := client.fbzInventory(ctx, url.Values{
		"Recursive": {"true"}, "IncludeItemTypes": {kind},
		"AnyProviderIdEquals": {"tmdb." + id}, "Fields": {"ProviderIds"},
	})
	if err != nil {
		return nil, err
	}
	want := req.SeasonNumbers
	if len(want) == 0 || kind == "Movie" {
		want = []int{0}
	}
	found := make(map[int]bool)
	for _, item := range items {
		if item.ID == "" || item.Type == "" {
			return nil, errors.New("FBZ 媒体库缺少项目标识")
		}
		if !strings.EqualFold(item.Type, kind) || item.Missing || strings.EqualFold(item.LocationType, "Virtual") {
			continue
		}
		if item.ProviderIDs == nil {
			return nil, errors.New("FBZ 媒体库缺少来源 ID")
		}
		matched := false
		for provider, value := range item.ProviderIDs {
			matched = matched || (strings.EqualFold(provider, "tmdb") && value == id)
		}
		if !matched {
			continue
		}
		if kind == "Movie" {
			return nil, nil
		}
		episodes, err := client.fbzInventory(ctx, url.Values{
			"Recursive": {"true"}, "ParentId": {item.ID}, "IncludeItemTypes": {"Episode"}, "IsMissing": {"false"},
		})
		if err != nil {
			return nil, err
		}
		for _, episode := range episodes {
			if episode.ID == "" || episode.Type == "" {
				return nil, errors.New("FBZ 媒体库缺少剧集标识")
			}
			if episode.Missing || !strings.EqualFold(episode.Type, "Episode") ||
				strings.EqualFold(episode.LocationType, "Virtual") || (episode.SeriesID != "" && episode.SeriesID != item.ID) {
				continue
			}
			if len(req.SeasonNumbers) == 0 {
				return nil, nil
			}
			if episode.Season == nil {
				return nil, errors.New("FBZ 媒体库剧集缺少季号")
			}
			found[*episode.Season] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(want), func(season int) bool { return found[season] }), nil
}
