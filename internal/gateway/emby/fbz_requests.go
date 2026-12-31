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

var (
	fbzRequestID  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
	pathRes2160Re = regexp.MustCompile(`(?i)(?:2160p|4k|uhd)`)
	pathRes1080Re = regexp.MustCompile(`(?i)(?:1080[pi]|fhd)`)
	pathRes720Re  = regexp.MustCompile(`(?i)720p`)
)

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
	VoteAverage          float64          `json:"voteAverage"`
	SeasonNumbers        []int            `json:"seasonNumbers"`
	EpisodeTargets       map[string][]int `json:"episodeTargets,omitempty"`
	Status               string           `json:"status"`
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
	if len(r.EpisodeTargets) > 100 {
		return errors.New("FBZ 求片目标集季数超限")
	}
	for rawSeason, eps := range r.EpisodeTargets {
		sNum, err := strconv.Atoi(strings.TrimSpace(rawSeason))
		if err != nil || sNum < 0 || sNum > 9999 {
			return errors.New("FBZ 求片目标集季号无效")
		}
		if len(eps) > 500 {
			return errors.New("FBZ 求片目标集数量超限")
		}
		for _, ep := range eps {
			if ep <= 0 || ep > 9999 {
				return errors.New("FBZ 求片目标集号无效")
			}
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
	Episode *int `json:"IndexNumber"`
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
	want := slices.Clone(req.SeasonNumbers)
	targetEpsBySeason := make(map[int][]int, len(req.EpisodeTargets))
	for rawSeason, eps := range req.EpisodeTargets {
		if len(eps) == 0 {
			continue
		}
		sNum, parseErr := strconv.Atoi(strings.TrimSpace(rawSeason))
		if parseErr != nil || sNum < 0 {
			continue
		}
		cleaned := make([]int, 0, len(eps))
		for _, ep := range eps {
			if ep > 0 {
				cleaned = append(cleaned, ep)
			}
		}
		if len(cleaned) == 0 {
			continue
		}
		slices.Sort(cleaned)
		cleaned = slices.Compact(cleaned)
		targetEpsBySeason[sNum] = cleaned
		if !slices.Contains(want, sNum) {
			want = append(want, sNum)
		}
	}
	slices.Sort(want)
	want = slices.Compact(want)
	if len(want) == 0 || kind == "Movie" {
		want = []int{0}
	}
	found := make(map[int]bool)
	presentEps := make(map[int]map[int]bool)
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
			if len(req.SeasonNumbers) == 0 && len(targetEpsBySeason) == 0 {
				return nil, nil
			}
			if episode.Season == nil {
				return nil, errors.New("FBZ 媒体库剧集缺少季号")
			}
			sNum := *episode.Season
			found[sNum] = true
			if episode.Episode != nil && *episode.Episode > 0 {
				if presentEps[sNum] == nil {
					presentEps[sNum] = make(map[int]bool)
				}
				presentEps[sNum][*episode.Episode] = true
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(want), func(season int) bool {
		if targets := targetEpsBySeason[season]; len(targets) > 0 {
			epSet := presentEps[season]
			for _, ep := range targets {
				if !epSet[ep] {
					return false
				}
			}
			return true
		}
		return found[season]
	}), nil
}

// EpisodeMediaVariant captures one playable source/variant for an episode in Emby/FBZ.
type EpisodeMediaVariant struct {
	Episode int
	Height  int
	Label   string
}

// PresentSeasonEpisodes returns sorted, deduplicated non-virtual episode numbers
// currently present in Emby/FBZ for the given TV series TMDB ID and season.
func (c *HTTPClient) PresentSeasonEpisodes(ctx context.Context, tmdbID int64, season int) ([]int, error) {
	heights, _, err := c.presentSeasonEpisodesWithDetails(ctx, tmdbID, season, false)
	if err != nil {
		return nil, err
	}
	out := make([]int, 0, len(heights))
	for ep := range heights {
		out = append(out, ep)
	}
	slices.Sort(out)
	return out, nil
}

// PresentSeasonEpisodeHeights returns a map of present episode number -> max video
// height (e.g. 2160, 1080, 720, or 0 when unknown) for the given TV series season.
func (c *HTTPClient) PresentSeasonEpisodeHeights(ctx context.Context, tmdbID int64, season int) (map[int]int, error) {
	heights, _, err := c.presentSeasonEpisodesWithDetails(ctx, tmdbID, season, true)
	return heights, err
}

// PresentSeasonEpisodeDetails returns both episode max heights and per-episode
// media source variants in a single Emby/FBZ query pass.
func (c *HTTPClient) PresentSeasonEpisodeDetails(ctx context.Context, tmdbID int64, season int) (map[int]int, map[int][]EpisodeMediaVariant, error) {
	return c.presentSeasonEpisodesWithDetails(ctx, tmdbID, season, true)
}

func (c *HTTPClient) presentSeasonEpisodesWithDetails(ctx context.Context, tmdbID int64, season int, includeStreams bool) (map[int]int, map[int][]EpisodeMediaVariant, error) {
	if !c.Configured() {
		return nil, nil, ErrNotConfigured
	}
	if tmdbID <= 0 {
		return nil, nil, nil
	}
	if season <= 0 {
		season = 1
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := c.fbzNoRedirect(c.baseURL)
	id := strconv.FormatInt(tmdbID, 10)
	items, err := client.fbzInventory(ctx, url.Values{
		"Recursive": {"true"}, "IncludeItemTypes": {"Series"},
		"AnyProviderIdEquals": {"tmdb." + id}, "Fields": {"ProviderIds"},
	})
	if err != nil {
		return nil, nil, err
	}
	present := make(map[int]int)
	var variants map[int][]EpisodeMediaVariant
	if includeStreams {
		variants = make(map[int][]EpisodeMediaVariant)
	}
	for _, item := range items {
		if item.ID == "" || !strings.EqualFold(item.Type, "Series") || item.Missing || strings.EqualFold(item.LocationType, "Virtual") {
			continue
		}
		matched := false
		for provider, value := range item.ProviderIDs {
			if strings.EqualFold(provider, "tmdb") && value == id {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		epQuery := url.Values{
			"Recursive": {"true"}, "ParentId": {item.ID}, "IncludeItemTypes": {"Episode"}, "IsMissing": {"false"},
		}
		if includeStreams {
			epQuery.Set("Fields", "MediaStreams,MediaSources,Path")
		}
		episodes, err := client.fbzInventory(ctx, epQuery)
		if err != nil {
			return nil, nil, err
		}
		for _, ep := range episodes {
			if ep.Missing || !strings.EqualFold(ep.Type, "Episode") || strings.EqualFold(ep.LocationType, "Virtual") {
				continue
			}
			if ep.SeriesID != "" && ep.SeriesID != item.ID {
				continue
			}
			if ep.Season == nil || *ep.Season != season || ep.Episode == nil || *ep.Episode <= 0 {
				continue
			}
			epNum := *ep.Episode
			h := 0
			if includeStreams {
				var epVars []EpisodeMediaVariant
				h, epVars = inventoryItemVariants(epNum, ep.MediaItem)
				if len(epVars) > 0 {
					variants[epNum] = append(variants[epNum], epVars...)
				}
			}
			if prev, exists := present[epNum]; !exists || h > prev {
				present[epNum] = h
			}
		}
	}
	return present, variants, nil
}

func streamsVideoHeight(streams []MediaStream) int {
	best := 0
	for _, st := range streams {
		if !strings.EqualFold(st.Type, "Video") {
			continue
		}
		if h := normalizeVideoHeight(st.Width, st.Height); h > best {
			best = h
		}
	}
	return best
}

func pathVideoHeight(s string) int {
	if s == "" {
		return 0
	}
	switch {
	case hasBoundedPathMatch(s, pathRes2160Re):
		return 2160
	case hasBoundedPathMatch(s, pathRes1080Re):
		return 1080
	case hasBoundedPathMatch(s, pathRes720Re):
		return 720
	default:
		return 0
	}
}

func inventoryItemVariants(epNum int, item MediaItem) (int, []EpisodeMediaVariant) {
	itemBest := streamsVideoHeight(item.MediaStreams)
	fallbackLabel := strings.TrimSpace(item.Path + " " + item.Name)
	if len(item.MediaSources) > 0 {
		out := make([]EpisodeMediaVariant, 0, len(item.MediaSources))
		for _, src := range item.MediaSources {
			srcH := streamsVideoHeight(src.MediaStreams)
			label := strings.TrimSpace(src.Path + " " + src.Name)
			if label == "" {
				label = fallbackLabel
			}
			if srcH == 0 {
				srcH = pathVideoHeight(label)
			}
			if srcH == 0 && len(item.MediaSources) == 1 {
				srcH = itemBest
			}
			if srcH > itemBest {
				itemBest = srcH
			}
			out = append(out, EpisodeMediaVariant{
				Episode: epNum,
				Height:  srcH,
				Label:   label,
			})
		}
		if itemBest == 0 && item.Path != "" {
			itemBest = pathVideoHeight(item.Path)
		}
		return itemBest, out
	}
	if itemBest == 0 && item.Path != "" {
		itemBest = pathVideoHeight(item.Path)
	}
	return itemBest, []EpisodeMediaVariant{{
		Episode: epNum,
		Height:  itemBest,
		Label:   fallbackLabel,
	}}
}

func inventoryItemVideoHeight(item MediaItem) int {
	h, _ := inventoryItemVariants(0, item)
	return h
}

func hasBoundedPathMatch(s string, re *regexp.Regexp) bool {
	for _, loc := range re.FindAllStringIndex(s, -1) {
		if (loc[0] == 0 || !isASCIIAlphaNumByte(s[loc[0]-1])) &&
			(loc[1] == len(s) || !isASCIIAlphaNumByte(s[loc[1]])) {
			return true
		}
	}
	return false
}

func isASCIIAlphaNumByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func normalizeVideoHeight(width, height int) int {
	switch {
	case height >= 2000 || width >= 3800:
		return 2160
	case height >= 1000 || width >= 1900:
		return 1080
	case height >= 700 || width >= 1200:
		return 720
	case height > 0:
		return height
	default:
		return 0
	}
}
