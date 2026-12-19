package web

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/gateway/moviepilot"
)

// AutoStatusAdapter implements community.AutoStatusProvider by bridging the
// MoviePilot subscription list and HDHive search into the per-item
// {mp, hdhive, checked_at} payload consumed by the admin request cards.
//
// Legacy contract (overlay/request_admin_auto_status_patch.py):
//   - MoviePilot keyed by "media_type:tmdb_id:season" (media_type movie => season 0)
//   - HDHive searched by exact TMDB id, validated with coverage/episode rules
type AutoStatusAdapter struct {
	moviePilot interface {
		ListSubscribes(ctx context.Context) ([]moviepilot.SubscribeItem, error)
	}
	hdhive interface {
		SearchHDHive(ctx context.Context, req plugins.HDHiveSearchRequest) (map[string]any, error)
	}
	capMu         sync.RWMutex
	capCached     map[string]bool
	capCachedAt   time.Time
	capRefreshing bool

	mpMu         sync.RWMutex
	mpCached     map[string]map[string]any
	mpCachedAt   time.Time
	mpRefreshing bool
}

var _ community.AutoStatusProvider = (*AutoStatusAdapter)(nil)

// NewAutoStatusAdapter constructs an AutoStatusAdapter with the given
// MoviePilot and HDHive providers. Either may be nil; a nil provider makes the
// corresponding status degrade to the legacy error placeholder.
func NewAutoStatusAdapter(mp any, hd any) *AutoStatusAdapter {
	a := &AutoStatusAdapter{}
	if p, ok := mp.(interface {
		ListSubscribes(ctx context.Context) ([]moviepilot.SubscribeItem, error)
	}); ok {
		a.moviePilot = p
	}
	if p, ok := hd.(interface {
		SearchHDHive(ctx context.Context, req plugins.HDHiveSearchRequest) (map[string]any, error)
	}); ok {
		a.hdhive = p
	}
	return a
}

const autoCapabilitiesCacheTTL = 30 * time.Second

func (a *AutoStatusAdapter) computeAutoCapabilities(ctx context.Context) map[string]bool {
	out := map[string]bool{"moviepilot": false, "hdhive": false, "aiying": false, "hhkan": false, "tg_monitor": false}
	if a == nil {
		return out
	}
	if a.moviePilot != nil {
		if c, ok := a.moviePilot.(interface{ Configured() bool }); ok {
			out["moviepilot"] = c.Configured()
		} else {
			out["moviepilot"] = true
		}
	}
	if p, ok := a.hdhive.(interface{ AiyingReady(context.Context) bool }); ok {
		out["aiying"] = p.AiyingReady(ctx)
	}
	if p, ok := a.hdhive.(interface {
		HHKanEnabled(context.Context) (bool, error)
	}); ok {
		if okHH, err := p.HHKanEnabled(ctx); err == nil && okHH {
			out["hhkan"] = true
		}
	}
	if p, ok := a.hdhive.(interface {
		GetPlugin(context.Context, string) (plugins.PluginDefinition, error)
	}); ok {
		if def, err := p.GetPlugin(ctx, "tg_channel_monitor"); err == nil && def.Enabled {
			out["tg_monitor"] = true
		}
	}
	if a.hdhive != nil {
		if c, ok := a.hdhive.(interface {
			HDHiveAuthorized(context.Context) bool
		}); ok {
			out["hdhive"] = c.HDHiveAuthorized(ctx)
		} else if c, ok := a.hdhive.(interface{ Configured() bool }); ok {
			out["hdhive"] = c.Configured()
		} else {
			out["hdhive"] = true
		}
	}
	a.capMu.Lock()
	a.capCached = out
	a.capCachedAt = time.Now()
	a.capMu.Unlock()
	return out
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	dst := make(map[string]bool, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// AutoCapabilities implements community.AutoCapabilityProvider. MoviePilot is
// ready when the client is configured; HDHive is ready when the plugin service
// reports a usable credential (CMS RE0 account when using the CMS gateway).
func (a *AutoStatusAdapter) AutoCapabilities(ctx context.Context) map[string]bool {
	if a == nil {
		return map[string]bool{"moviepilot": false, "hdhive": false, "aiying": false}
	}
	a.capMu.RLock()
	cached := a.capCached
	cachedAt := a.capCachedAt
	a.capMu.RUnlock()
	if cached != nil {
		if time.Since(cachedAt) >= autoCapabilitiesCacheTTL {
			a.capMu.Lock()
			if !a.capRefreshing {
				a.capRefreshing = true
				go func() {
					defer func() {
						a.capMu.Lock()
						a.capRefreshing = false
						a.capMu.Unlock()
					}()
					bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					a.computeAutoCapabilities(bgCtx)
				}()
			}
			a.capMu.Unlock()
		}
		return cloneBoolMap(cached)
	}
	return cloneBoolMap(a.computeAutoCapabilities(ctx))
}

const moviePilotStatusesCacheTTL = 30 * time.Second

func (a *AutoStatusAdapter) fetchMoviePilotStatuses(ctx context.Context) (map[string]map[string]any, error) {
	subs, err := a.moviePilot.ListSubscribes(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]any, len(subs))
	for _, sub := range subs {
		key := moviePilotSubscriptionKey(sub)
		if key == "" {
			continue
		}
		if _, exists := out[key]; !exists {
			out[key] = subscriptionToMap(sub)
		}
	}
	a.mpMu.Lock()
	a.mpCached = out
	a.mpCachedAt = time.Now()
	a.mpMu.Unlock()
	return out, nil
}

// MoviePilotStatuses returns MoviePilot subscription state keyed by
// "media_type:tmdb_id:season", mirroring legacy _subscription_key().
func (a *AutoStatusAdapter) MoviePilotStatuses(ctx context.Context) (map[string]map[string]any, error) {
	if a == nil || a.moviePilot == nil {
		return make(map[string]map[string]any), nil
	}
	a.mpMu.RLock()
	cached := a.mpCached
	cachedAt := a.mpCachedAt
	a.mpMu.RUnlock()
	if cached != nil {
		if time.Since(cachedAt) >= moviePilotStatusesCacheTTL {
			a.mpMu.Lock()
			if !a.mpRefreshing {
				a.mpRefreshing = true
				go func() {
					defer func() {
						a.mpMu.Lock()
						a.mpRefreshing = false
						a.mpMu.Unlock()
					}()
					bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					_, _ = a.fetchMoviePilotStatuses(bgCtx)
				}()
			}
			a.mpMu.Unlock()
		}
		return cached, nil
	}
	return a.fetchMoviePilotStatuses(ctx)
}

func moviePilotSubscriptionKey(sub moviepilot.SubscribeItem) string {
	tmdbID := sub.TMDBID
	mediaType := "tv"
	rawType := strings.ToLower(strings.TrimSpace(sub.Type))
	if rawType == "movie" || rawType == "电影" {
		mediaType = "movie"
	}
	season := 0
	if mediaType == "tv" && sub.Season > 0 {
		season = sub.Season
	}
	if tmdbID <= 0 {
		return ""
	}
	return mediaType + ":" + strconv.FormatInt(int64(tmdbID), 10) + ":" + strconv.Itoa(season)
}

func subscriptionToMap(sub moviepilot.SubscribeItem) map[string]any {
	// MoviePilot's subscribe list exposes total/lack episode counts but no
	// completed counter; derive completed = total - lack so the admin card's
	// progress ("completed/total，缺 N 集") reflects real subscription state.
	completed := sub.TotalEpisode - sub.LackEpisode
	if completed < 0 {
		completed = 0
	}
	return map[string]any{
		"state":             sub.State,
		"total_episode":     sub.TotalEpisode,
		"completed_episode": completed,
		"lack_episode":      sub.LackEpisode,
	}
}

// HDHiveResults returns HDHive search rows for one requested item. Each row is
// a map with validate_status plus the title/name/remark fields the legacy
// coverage parser reads, so hdhiveStatus() can classify season/episode matches.
func (a *AutoStatusAdapter) HDHiveResults(ctx context.Context, item community.AutoStatusItem) ([]map[string]any, error) {
	if a == nil || a.hdhive == nil {
		return nil, nil
	}
	resp, err := a.hdhive.SearchHDHive(ctx, plugins.HDHiveSearchRequest{
		TMDBID:    strconv.FormatInt(item.TMDBID, 10),
		MediaType: item.MediaType,
		Page:      1,
	})
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, nil
	}
	out := make([]map[string]any, 0, 8)
	// SearchHDHive returns a typed []HDHiveSearchItem, while other callers may
	// hand back generic maps; unwrap both shapes.
	switch items := resp["items"].(type) {
	case []plugins.HDHiveSearchItem:
		for _, it := range items {
			out = append(out, hdhiveItemToMap(it))
		}
	case []any:
		for _, raw := range items {
			switch it := raw.(type) {
			case plugins.HDHiveSearchItem:
				out = append(out, hdhiveItemToMap(it))
			case map[string]any:
				out = append(out, it)
			}
		}
	}
	return out, nil
}

func hdhiveItemToMap(it plugins.HDHiveSearchItem) map[string]any {
	return map[string]any{
		"validate_status": "valid",
		"title":           it.Title,
		"name":            it.Title,
		"remark":          it.Quality,
		"description":     it.SourceGroup,
		"subtitle":        it.Title,
	}
}
