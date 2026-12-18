package web

import (
	"context"
	"strconv"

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

// AutoCapabilities implements community.AutoCapabilityProvider. MoviePilot is
// ready when the client is configured; HDHive is ready when the plugin service
// reports a usable credential (CMS RE0 account when using the CMS gateway).
func (a *AutoStatusAdapter) AutoCapabilities(ctx context.Context) map[string]bool {
	out := map[string]bool{"moviepilot": false, "hdhive": false, "aiying": false}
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
	return out
}

// MoviePilotStatuses returns MoviePilot subscription state keyed by
// "media_type:tmdb_id:season", mirroring legacy _subscription_key().
func (a *AutoStatusAdapter) MoviePilotStatuses(ctx context.Context) (map[string]map[string]any, error) {
	out := make(map[string]map[string]any)
	if a == nil || a.moviePilot == nil {
		return out, nil
	}
	subs, err := a.moviePilot.ListSubscribes(ctx)
	if err != nil {
		return nil, err
	}
	for _, sub := range subs {
		key := moviePilotSubscriptionKey(sub)
		if key == "" {
			continue
		}
		if _, exists := out[key]; !exists {
			out[key] = subscriptionToMap(sub)
		}
	}
	return out, nil
}

func moviePilotSubscriptionKey(sub moviepilot.SubscribeItem) string {
	tmdbID := sub.TMDBID
	mediaType := "tv"
	if sub.Type == "movie" {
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
