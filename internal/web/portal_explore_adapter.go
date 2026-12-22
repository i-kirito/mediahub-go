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

const (
	portalHubCacheTTL    = 5 * time.Minute
	portalLegacyCacheTTL = 10 * time.Minute
)

type legacyTopCheckEntry struct {
	posterID  string
	blocked   bool
	expiresAt time.Time
}

// PortalExploreAdapter supplies Emby/playback-backed shelves for the community
// portal home page. In a healthy deployment it is always wired; nil analytics or
// Emby clients simply yield empty shelves instead of fake request-table data.
type PortalExploreAdapter struct {
	analytics *analytics.Service
	emby      *emby.HTTPClient

	cacheMu             sync.Mutex
	hubCachedAt         time.Time
	ratedCache          []community.PortalRatedItem
	genreCache          []community.PortalGenreStat
	adultParentIDsCache map[string]struct{}
	adultParentCachedAt time.Time
	legacyTopCache      map[string]legacyTopCheckEntry
}

var _ community.PortalExploreProvider = (*PortalExploreAdapter)(nil)

// NewPortalExploreAdapter constructs a PortalExploreAdapter.
func NewPortalExploreAdapter(analyticsSvc *analytics.Service, embyClient *emby.HTTPClient) *PortalExploreAdapter {
	return &PortalExploreAdapter{
		analytics:      analyticsSvc,
		emby:           embyClient,
		legacyTopCache: make(map[string]legacyTopCheckEntry),
	}
}

func (a *PortalExploreAdapter) adultParentIDs(ctx context.Context) map[string]struct{} {
	a.cacheMu.Lock()
	if len(a.adultParentIDsCache) > 0 && time.Since(a.adultParentCachedAt) < portalHubCacheTTL {
		cached := a.adultParentIDsCache
		a.cacheMu.Unlock()
		return cached
	}
	a.cacheMu.Unlock()

	ids := defaultAdultParentIDs()
	if a != nil && a.emby != nil && a.emby.Configured() {
		if folders, err := a.emby.GetVirtualFolders(ctx); err == nil {
			for _, vf := range folders {
				if isAdultVirtualFolder(vf) {
					if id := strings.ToLower(strings.TrimSpace(vf.ItemID)); id != "" {
						ids[id] = struct{}{}
					}
				}
			}
		}
	}

	a.cacheMu.Lock()
	a.adultParentIDsCache = ids
	a.adultParentCachedAt = time.Now()
	a.cacheMu.Unlock()
	return ids
}

func (a *PortalExploreAdapter) LatestMedia(ctx context.Context, limit int) ([]community.PortalLatestMediaItem, error) {
	if a == nil || a.analytics == nil {
		return []community.PortalLatestMediaItem{}, nil
	}
	if limit <= 0 {
		limit = 15
	}
	fetchLimit := limit * 3
	if fetchLimit < 45 {
		fetchLimit = 45
	}
	if fetchLimit > 100 {
		fetchLimit = 100
	}
	items, err := a.analytics.LatestMedia(ctx, fetchLimit)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return []community.PortalLatestMediaItem{}, nil
	}

	adultParents := a.adultParentIDs(ctx)
	candidates := make([]analytics.LegacyLatestMediaItem, 0, len(items))
	ids := make([]string, 0, len(items))
	seenID := make(map[string]struct{}, len(items))
	for _, it := range items {
		if isAdultTitleOrCode(it.Name) || isAdultTitleOrCode(it.SeriesName) || isAdultLatestItem(it, adultParents) {
			continue
		}
		candidates = append(candidates, it)
		if id := strings.TrimSpace(it.ID); id != "" {
			if _, dup := seenID[id]; !dup {
				seenID[id] = struct{}{}
				ids = append(ids, id)
			}
		}
	}

	blockedByID := make(map[string]struct{})
	if a.emby != nil && a.emby.Configured() && len(ids) > 0 {
		if embyItems, err := a.emby.GetItemsByIDs(ctx, ids); err == nil {
			for _, it := range embyItems {
				if isAdultEmbyItem(it, adultParents) {
					blockedByID[strings.TrimSpace(it.ID)] = struct{}{}
				}
			}
		}
	}

	out := make([]community.PortalLatestMediaItem, 0, min(len(candidates), limit))
	for _, it := range candidates {
		if _, blocked := blockedByID[strings.TrimSpace(it.ID)]; blocked {
			continue
		}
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
		if len(out) >= limit {
			break
		}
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
		Fields:       "CommunityRating,OfficialRating,Genres,Path,ParentId,IsAdult",
		SortBy:       "CommunityRating",
		SortOrder:    "Descending",
	})
	if err != nil {
		return []community.PortalRatedItem{}
	}
	adultParents := a.adultParentIDs(ctx)
	candidates := make([]community.PortalRatedItem, 0, len(items))
	fallback := make([]community.PortalRatedItem, 0, 10)
	for _, it := range items {
		if it.CommunityRating <= 0 || strings.TrimSpace(it.ID) == "" {
			continue
		}
		if isAdultEmbyItem(it, adultParents) {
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
		Fields:       "CommunityRating,OfficialRating,Genres,Path,ParentId,IsAdult",
		SortBy:       "DateCreated",
		SortOrder:    "Descending",
	})
	if err != nil {
		return []community.PortalGenreStat{}
	}
	adultParents := a.adultParentIDs(ctx)
	counts := make(map[string]int)
	total := 0
	for _, it := range items {
		if len(it.Genres) == 0 || isAdultEmbyItem(it, adultParents) {
			continue
		}
		counted := false
		for _, g := range it.Genres {
			g = strings.TrimSpace(g)
			if g == "" || isAdultGenre(g) {
				continue
			}
			counts[g]++
			counted = true
		}
		if counted {
			total++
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
	if limit <= 0 {
		limit = 10
	}
	fetchLimit := limit * 5
	if fetchLimit < 50 {
		fetchLimit = 50
	}
	if fetchLimit > 100 {
		fetchLimit = 100
	}
	stats, err := a.analytics.TopPlayed(ctx, category, fetchLimit)
	if err != nil {
		return nil, err
	}
	if len(stats) == 0 {
		return []community.PortalPlayedItem{}, nil
	}

	candidates := make([]analytics.TopItemStat, 0, len(stats))
	ids := make([]string, 0, len(stats))
	seen := make(map[string]struct{}, len(stats))
	for _, it := range stats {
		if isAdultTitleOrCode(it.ItemName) {
			continue
		}
		candidates = append(candidates, it)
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
	if len(candidates) == 0 {
		return []community.PortalPlayedItem{}, nil
	}

	adultParents := a.adultParentIDs(ctx)
	embyByID := make(map[string]emby.MediaItem, len(ids))
	embyActive := a.emby != nil && a.emby.Configured()
	if embyActive && len(ids) > 0 {
		if items, err := a.emby.GetItemsByIDs(ctx, ids); err == nil {
			for _, it := range items {
				if id := strings.TrimSpace(it.ID); id != "" {
					embyByID[id] = it
				}
			}
		}
	}

	out := make([]community.PortalPlayedItem, 0, min(len(candidates), limit))
	for _, it := range candidates {
		itemID := strings.TrimSpace(it.ItemID)
		posterID := itemID
		if embyActive {
			if found, ok := embyByID[itemID]; ok {
				if isAdultEmbyItem(found, adultParents) {
					continue
				}
				posterID = resolvePortalPosterID(found, itemID)
			} else {
				resolvedID, blocked := a.verifyLegacyTopItem(ctx, it, adultParents)
				if blocked {
					continue
				}
				if resolvedID != "" {
					posterID = resolvedID
				}
			}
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
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func resolvePortalPosterID(it emby.MediaItem, fallback string) string {
	posterID := strings.TrimSpace(it.ID)
	if strings.EqualFold(it.Type, "Episode") {
		if seriesID := strings.TrimSpace(it.SeriesID); seriesID != "" {
			posterID = seriesID
		}
	}
	if posterID == "" {
		return fallback
	}
	return posterID
}

func (a *PortalExploreAdapter) verifyLegacyTopItem(ctx context.Context, stat analytics.TopItemStat, adultParents map[string]struct{}) (posterID string, blocked bool) {
	if a == nil || a.emby == nil || !a.emby.Configured() {
		return "", false
	}
	searchTerm := strings.TrimSpace(stat.ItemName)
	includeTypes := []string{"Movie", "Series", "Episode"}
	switch strings.ToLower(strings.TrimSpace(stat.ItemType)) {
	case "movie":
		includeTypes = []string{"Movie"}
	case "episode", "series":
		includeTypes = []string{"Series", "Episode"}
		if clean := smartTitleKey(searchTerm); clean != "" {
			searchTerm = clean
		}
	}
	if searchTerm == "" {
		return "", false
	}

	cacheKey := strings.ToLower(strings.TrimSpace(stat.ItemType)) + "|" + strings.ToLower(searchTerm)
	a.cacheMu.Lock()
	if ent, ok := a.legacyTopCache[cacheKey]; ok && time.Now().Before(ent.expiresAt) {
		a.cacheMu.Unlock()
		return ent.posterID, ent.blocked
	}
	a.cacheMu.Unlock()

	items, err := a.emby.QueryItems(ctx, emby.ItemQueryOptions{
		SearchTerm:   searchTerm,
		IncludeTypes: includeTypes,
		Recursive:    true,
		Limit:        5,
		Fields:       "Path,ParentId,OfficialRating,Genres,IsAdult,SeriesId,SeriesName",
	})
	if err != nil {
		return "", false
	}

	matched := make([]emby.MediaItem, 0, len(items))
	for _, cand := range items {
		if matchesPortalTitle(searchTerm, cand) {
			matched = append(matched, cand)
		}
	}

	if len(matched) > 0 {
		for _, m := range matched {
			if !isAdultEmbyItem(m, adultParents) {
				pid := resolvePortalPosterID(m, "")
				a.storeLegacyTopCheck(cacheKey, pid, false)
				return pid, false
			}
		}
		a.storeLegacyTopCheck(cacheKey, "", true)
		return "", true
	}

	a.storeLegacyTopCheck(cacheKey, "", false)
	return "", false
}

func (a *PortalExploreAdapter) storeLegacyTopCheck(key, posterID string, blocked bool) {
	a.cacheMu.Lock()
	defer a.cacheMu.Unlock()
	if a.legacyTopCache == nil {
		a.legacyTopCache = make(map[string]legacyTopCheckEntry)
	}
	if len(a.legacyTopCache) >= 1024 {
		a.legacyTopCache = make(map[string]legacyTopCheckEntry)
	}
	a.legacyTopCache[key] = legacyTopCheckEntry{
		posterID:  posterID,
		blocked:   blocked,
		expiresAt: time.Now().Add(portalLegacyCacheTTL),
	}
}
