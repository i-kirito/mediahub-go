package analytics

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// MountPortalUserStatsRoutes registers the user-scoped analytics endpoints used by
// the community portal profile page. Admin site-wide analytics routes stay on the main listener.
func (s *Service) MountPortalUserStatsRoutes(r chi.Router) {
	r.Get("/api/stats/dashboard", s.handlePortalDashboard)
	r.Get("/api/stats/badges", s.handleBadges)
	r.Get("/api/stats/poster_data", s.handlePosterData)
	r.Get("/api/stats/trend", s.handlePortalUserTrend)
	r.Get("/api/stats/user_details", s.handleUserDetails)
}

// handlePortalDashboard serves the compact dashboard payload consumed by the
// portal explore tab (library counts + 30-day playback totals).
func (s *Service) handlePortalDashboard(w http.ResponseWriter, r *http.Request) {
	resp, err := s.GetOverview(r.Context(), parseRefreshParam(r))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "error",
			"error":  err.Error(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   resp.Data,
	})
}

// LatestMedia returns aggregated recently-added cards for the community portal.
func (s *Service) LatestMedia(ctx context.Context, limit int) ([]LegacyLatestMediaItem, error) {
	limit = clampInt(limit, 15, 1, 100)
	items, err := s.cachedRecentlyAdded(ctx)
	if err != nil {
		return nil, err
	}
	return aggregateLatestMediaItems(items, limit), nil
}

// TopPlayed returns all-time most-played items filtered by category ("movie" or "episode")
// for the community portal rankings.
func (s *Service) TopPlayed(ctx context.Context, category string, limit int) ([]TopItemStat, error) {
	limit = clampInt(limit, 10, 1, 100)
	if s.playback == nil {
		return []TopItemStat{}, nil
	}
	items, err := s.playback.GetTopMovies(ctx, 0, 500)
	if err != nil {
		return nil, err
	}
	want := strings.ToLower(strings.TrimSpace(category))
	merged := make(map[string]int, len(items))
	out := make([]TopItemStat, 0, limit)
	for _, it := range items {
		if IsAdultTitleOrCode(it.ItemName) {
			continue
		}
		switch want {
		case "movie":
			if !strings.EqualFold(it.ItemType, "Movie") {
				continue
			}
		case "episode", "tv", "series":
			if !strings.EqualFold(it.ItemType, "Episode") {
				continue
			}
		}
		itemID := strings.TrimSpace(it.ItemID)
		if itemID == "" {
			out = append(out, it)
			continue
		}
		if idx, ok := merged[itemID]; ok {
			out[idx].PlayCount += it.PlayCount
			out[idx].DurationSeconds += it.DurationSeconds
			out[idx].DurationHours = round2(float64(out[idx].DurationSeconds) / 3600.0)
			if it.UniqueUsers > out[idx].UniqueUsers {
				out[idx].UniqueUsers = it.UniqueUsers
			}
			continue
		}
		merged[itemID] = len(out)
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].PlayCount != out[j].PlayCount {
			return out[i].PlayCount > out[j].PlayCount
		}
		return out[i].DurationSeconds > out[j].DurationSeconds
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Service) handlePortalUserTrend(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.resolveScopedUserID(w, r)
	if !ok {
		return
	}

	dimension := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("dimension")))
	days := 30
	switch dimension {
	case "week":
		days = 120
	case "month":
		days = 365
	default:
		dimension = "day"
	}

	now := s.now().In(time.Local)
	cutoff := now.AddDate(0, 0, -days).Format("2006-01-02")
	rows := s.fetchHistoryWindow(r.Context(), userID, 20000)
	data := make(map[string]int64)

	for _, row := range rows {
		ts, parsed := parsePlaybackTimestamp(row.DateCreated)
		if !parsed {
			continue
		}
		dateKey := ts.Format("2006-01-02")
		if dateKey < cutoff {
			continue
		}
		dur := row.PlayDuration
		if dur < 0 {
			dur = 0
		}
		switch dimension {
		case "week":
			data[fmt.Sprintf("%04d-%02d", ts.Year(), sqliteWeekNumber(ts))] += dur
		case "month":
			data[ts.Format("2006-01")] += dur
		default:
			data[dateKey] += dur
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   data,
	})
}

func parsePlaybackTimestamp(raw string) (time.Time, bool) {
	if ts, ok := parseRecentDate(raw); ok {
		return ts, true
	}
	normalized := strings.TrimSpace(strings.ReplaceAll(raw, "T", " "))
	if len(normalized) < 10 {
		return time.Time{}, false
	}
	ts, err := time.Parse("2006-01-02", normalized[:10])
	if err != nil {
		return time.Time{}, false
	}
	return ts, true
}

func sqliteWeekNumber(t time.Time) int {
	yday := t.YearDay()
	mondayBased := (int(t.Weekday()) + 6) % 7
	return (yday + 6 - mondayBased) / 7
}
