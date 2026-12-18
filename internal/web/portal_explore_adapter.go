package web

import (
	"context"
	"math"
	"math/rand"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/gateway/emby"
)

const portalHubCacheTTL = 5 * time.Minute

// PortalExploreAdapter supplies Emby/playback-backed shelves for the community
// portal home page. In a healthy deployment it is always wired; nil analytics or
// Emby clients simply yield empty shelves instead of fake request-table data.
type PortalExploreAdapter struct {
	analytics *analytics.Service
	emby      *emby.HTTPClient

	cacheMu     sync.Mutex
	hubCachedAt time.Time
	ratedCache  []community.PortalRatedItem
	genreCache  []community.PortalGenreStat
}

var _ community.PortalExploreProvider = (*PortalExploreAdapter)(nil)

// NewPortalExploreAdapter constructs a PortalExploreAdapter.
func NewPortalExploreAdapter(analyticsSvc *analytics.Service, embyClient *emby.HTTPClient) *PortalExploreAdapter {
	return &PortalExploreAdapter{analytics: analyticsSvc, emby: embyClient}
}

func (a *PortalExploreAdapter) LatestMedia(ctx context.Context, limit int) ([]community.PortalLatestMediaItem, error) {
	if a == nil || a.analytics == nil {
		return []community.PortalLatestMediaItem{}, nil
	}
	items, err := a.analytics.LatestMedia(ctx, limit)
	if err != nil {
		return nil, err
	}
	out := make([]community.PortalLatestMediaItem, 0, len(items))
	for _, it := range items {
		out = append(out, community.PortalLatestMediaItem{
			ID:           it.ID,
			Name:         it.Name,
			SeriesName:   it.SeriesName,
			Year:         it.Year,
			Type:         it.Type,
			Poster:       it.Poster,
			Overview:     it.Overview,
			TmdbID:       it.TmdbID,
			ImageTag:     it.ImageTag,
			SeasonIndex:  it.SeasonIndex,
			EpisodeCount: it.EpisodeCount,
			EpisodeMin:   it.EpisodeMin,
			EpisodeMax:   it.EpisodeMax,
		})
	}
	return out, nil
}

func (a *PortalExploreAdapter) TopRated(ctx context.Context) ([]community.PortalRatedItem, error) {
	rated, _ := a.loadHub(ctx)
	return rated, nil
}

func (a *PortalExploreAdapter) Genres(ctx context.Context) ([]community.PortalGenreStat, error) {
	_, genres := a.loadHub(ctx)
	return genres, nil
}

func (a *PortalExploreAdapter) loadHub(ctx context.Context) ([]community.PortalRatedItem, []community.PortalGenreStat) {
	if a == nil || a.emby == nil || !a.emby.Configured() {
		return []community.PortalRatedItem{}, []community.PortalGenreStat{}
	}
	a.cacheMu.Lock()
	if !a.hubCachedAt.IsZero() && time.Since(a.hubCachedAt) < portalHubCacheTTL {
		rated, genres := a.ratedCache, a.genreCache
		a.cacheMu.Unlock()
		return rated, genres
	}
	a.cacheMu.Unlock()

	rated := a.fetchTopRated(ctx)
	genres := a.fetchGenres(ctx)
	if len(rated) > 0 || len(genres) > 0 {
		a.cacheMu.Lock()
		a.ratedCache = rated
		a.genreCache = genres
		a.hubCachedAt = time.Now()
		a.cacheMu.Unlock()
	}
	return rated, genres
}

func (a *PortalExploreAdapter) fetchTopRated(ctx context.Context) []community.PortalRatedItem {
	items, err := a.emby.QueryItems(ctx, emby.ItemQueryOptions{
		IncludeTypes: []string{"Movie", "Series"},
		Recursive:    true,
		Limit:        100,
		Fields:       "CommunityRating",
		SortBy:       "CommunityRating",
		SortOrder:    "Descending",
	})
	if err != nil {
		return []community.PortalRatedItem{}
	}
	candidates := make([]community.PortalRatedItem, 0, len(items))
	fallback := make([]community.PortalRatedItem, 0, 10)
	for _, it := range items {
		if it.CommunityRating <= 0 || strings.TrimSpace(it.ID) == "" {
			continue
		}
		entry := community.PortalRatedItem{
			ID:              it.ID,
			Name:            it.Name,
			Type:            it.Type,
			CommunityRating: math.Round(it.CommunityRating*10) / 10,
		}
		if it.CommunityRating >= 8.0 && it.CommunityRating <= 9.8 {
			candidates = append(candidates, entry)
		}
		if len(fallback) < 10 {
			fallback = append(fallback, entry)
		}
	}
	if len(candidates) > 0 {
		rand.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })
		if len(candidates) > 10 {
			candidates = candidates[:10]
		}
		return candidates
	}
	return fallback
}

func (a *PortalExploreAdapter) fetchGenres(ctx context.Context) []community.PortalGenreStat {
	items, err := a.emby.QueryItems(ctx, emby.ItemQueryOptions{
		IncludeTypes: []string{"Movie", "Series"},
		Recursive:    true,
		Limit:        50,
		Fields:       "Genres",
		SortBy:       "DateCreated",
		SortOrder:    "Descending",
	})
	if err != nil {
		return []community.PortalGenreStat{}
	}
	counts := make(map[string]int)
	total := 0
	for _, it := range items {
		if len(it.Genres) == 0 {
			continue
		}
		total++
		for _, g := range it.Genres {
			g = strings.TrimSpace(g)
			if g == "" {
				continue
			}
			counts[g]++
		}
	}
	if total == 0 || len(counts) == 0 {
		return []community.PortalGenreStat{}
	}
	type genreCount struct {
		name  string
		count int
	}
	list := make([]genreCount, 0, len(counts))
	for name, count := range counts {
		list = append(list, genreCount{name: name, count: count})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].name < list[j].name
	})
	if len(list) > 6 {
		list = list[:6]
	}
	out := make([]community.PortalGenreStat, 0, len(list))
	for _, gc := range list {
		out = append(out, community.PortalGenreStat{
			Name:  gc.name,
			Count: gc.count,
			Pct:   math.Round(float64(gc.count)/float64(total)*1000) / 10,
		})
	}
	return out
}

func (a *PortalExploreAdapter) TopPlayed(ctx context.Context, category string, limit int) ([]community.PortalPlayedItem, error) {
	if a == nil || a.analytics == nil {
		return []community.PortalPlayedItem{}, nil
	}
	stats, err := a.analytics.TopPlayed(ctx, category, limit)
	if err != nil {
		return nil, err
	}
	if len(stats) == 0 {
		return []community.PortalPlayedItem{}, nil
	}
	ids := make([]string, 0, len(stats))
	seen := make(map[string]struct{}, len(stats))
	for _, it := range stats {
		id := strings.TrimSpace(it.ItemID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	posterByID := make(map[string]string, len(ids))
	if a.emby != nil && a.emby.Configured() && len(ids) > 0 {
		if items, err := a.emby.GetItemsByIDs(ctx, ids); err == nil {
			for _, it := range items {
				posterID := strings.TrimSpace(it.ID)
				if strings.EqualFold(it.Type, "Episode") {
					if seriesID := strings.TrimSpace(it.SeriesID); seriesID != "" {
						posterID = seriesID
					}
				}
				if posterID != "" {
					posterByID[it.ID] = posterID
				}
			}
		}
	}
	out := make([]community.PortalPlayedItem, 0, len(stats))
	for _, it := range stats {
		posterID := posterByID[it.ItemID]
		if posterID == "" {
			posterID = it.ItemID
		}
		smartPoster := ""
		if posterID != "" {
			smartPoster = "/api/proxy/smart_image?item_id=" + url.QueryEscape(posterID) + "&type=Primary"
			if name := strings.TrimSpace(it.ItemName); name != "" {
				smartPoster += "&name=" + url.QueryEscape(name)
			}
		}
		out = append(out, community.PortalPlayedItem{
			ItemID:      it.ItemID,
			ItemName:    it.ItemName,
			ItemType:    it.ItemType,
			PosterID:    posterID,
			SmartPoster: smartPoster,
			PlayCount:   it.PlayCount,
		})
	}
	return out, nil
}
