package web

import (
	"context"
	"strings"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/gateway/emby"
)

// BotAnalyticsAdapter adapts analytics.Service to community.BotAnalyticsProvider.
type BotAnalyticsAdapter struct {
	svc   *analytics.Service
	media emby.Client
}

// NewBotAnalyticsAdapter constructs a BotAnalyticsAdapter.
func NewBotAnalyticsAdapter(svc *analytics.Service) *BotAnalyticsAdapter {
	return &BotAnalyticsAdapter{svc: svc}
}

// WithMediaServer lets the bot read playback history straight from the live
// media server (FBZ) instead of the legacy playback database.
func (a *BotAnalyticsAdapter) WithMediaServer(client emby.Client) *BotAnalyticsAdapter {
	if a != nil {
		a.media = client
	}
	return a
}

var _ community.BotAnalyticsProvider = (*BotAnalyticsAdapter)(nil)

func (a *BotAnalyticsAdapter) BotOverview(ctx context.Context) (community.BotOverviewData, error) {
	if a == nil || a.svc == nil {
		return community.BotOverviewData{}, nil
	}
	ov, err := a.svc.GetOverview(ctx, false)
	if err != nil {
		return community.BotOverviewData{}, err
	}
	out := community.BotOverviewData{
		TotalPlays:    ov.Data.TotalPlays,
		ActiveUsers:   ov.Data.ActiveUsers,
		TotalDuration: ov.Data.TotalDuration,
		LibraryMovies: ov.Library.Movies,
		LibrarySeries: ov.Library.Series,
		LibraryEps:    ov.Library.Episodes,
	}
	for _, se := range ov.Operations.ActiveSessions {
		name := se.ItemName
		if se.SeriesName != "" {
			name = se.SeriesName + " - " + se.ItemName
		}
		out.Sessions = append(out.Sessions, community.BotSession{
			UserName:      se.UserName,
			ItemName:      name,
			SeriesName:    se.SeriesName,
			Client:        se.Client,
			DeviceName:    se.DeviceName,
			Paused:        se.IsPaused,
			PositionTicks: se.PositionTicks,
			RunTimeTicks:  se.RunTimeTicks,
		})
	}
	for _, it := range ov.RecentAdded {
		out.RecentAdded = append(out.RecentAdded, community.BotMediaSummary{
			ID:         it.ID,
			Name:       it.Name,
			Type:       it.Type,
			SeriesName: it.SeriesName,
			Year:       it.Year,
			Date:       it.DateAdded,
			Library:    it.Library,
			Overview:   it.Overview,
		})
	}
	return out, nil
}

func (a *BotAnalyticsAdapter) BotHistory(ctx context.Context, userID, username string, limit, offset int) ([]community.BotHistoryItem, int, error) {
	if a == nil || a.svc == nil {
		return nil, 0, nil
	}
	if items, total, ok := a.mediaServerHistory(ctx, username, limit, offset); ok {
		return items, total, nil
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	if strings.TrimSpace(userID) != "" {
		resp, err := a.svc.GetRecentHistory(ctx, limit, offset, strings.TrimSpace(userID), "")
		if err != nil {
			return nil, 0, err
		}
		if len(resp.Items) > 0 || resp.Total > 0 || strings.TrimSpace(username) == "" {
			return mapBotHistory(resp.Items), resp.Total, nil
		}
	}
	if strings.TrimSpace(username) == "" {
		resp, err := a.svc.GetRecentHistory(ctx, limit, offset, "", "")
		if err != nil {
			return nil, 0, err
		}
		return mapBotHistory(resp.Items), resp.Total, nil
	}
	// Fallback: FBZ UUIDs and legacy Emby IDs differ, so match recent rows by
	// display name when the bound ID returns no history.
	resp, err := a.svc.GetRecentHistory(ctx, 200, 0, "", "")
	if err != nil {
		return nil, 0, err
	}
	filtered := make([]analytics.PlaybackHistoryItem, 0)
	for _, it := range resp.Items {
		if strings.EqualFold(strings.TrimSpace(it.UserName), strings.TrimSpace(username)) {
			filtered = append(filtered, it)
		}
	}
	total := len(filtered)
	if offset >= total {
		return []community.BotHistoryItem{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return mapBotHistory(filtered[offset:end]), total, nil
}

// mediaServerHistory reads the user's played items from the live media server.
// It returns ok=false when the server is unavailable so callers can fall back to
// the legacy playback database.
func (a *BotAnalyticsAdapter) mediaServerHistory(ctx context.Context, username string, limit, offset int) ([]community.BotHistoryItem, int, bool) {
	if a == nil || a.media == nil || !a.media.Configured() {
		return nil, 0, false
	}
	name := strings.TrimSpace(username)
	if name == "" {
		return nil, 0, false
	}
	var users []emby.User
	var err error
	if cached, ok := a.media.(interface {
		GetUsersCached(ctx context.Context) ([]emby.User, error)
	}); ok {
		users, err = cached.GetUsersCached(ctx)
	} else {
		users, err = a.media.GetUsers(ctx)
	}
	if err != nil {
		return nil, 0, false
	}
	userID := ""
	for _, u := range users {
		if strings.EqualFold(strings.TrimSpace(u.Name), name) {
			userID = u.ID
			break
		}
	}
	if userID == "" {
		return nil, 0, false
	}
	reader, ok := a.media.(interface {
		GetPlayedItems(ctx context.Context, userID string, limit int) ([]emby.PlayedItem, int, error)
	})
	if !ok {
		return nil, 0, false
	}
	// The provider contract pages by offset; fetch enough rows to slice locally.
	items, total, err := reader.GetPlayedItems(ctx, userID, limit+offset)
	if err != nil {
		return nil, 0, false
	}
	if offset >= len(items) {
		return []community.BotHistoryItem{}, total, true
	}
	end := offset + limit
	if end > len(items) {
		end = len(items)
	}
	out := make([]community.BotHistoryItem, 0, end-offset)
	for _, it := range items[offset:end] {
		itemName := it.Name
		if strings.TrimSpace(it.SeriesName) != "" {
			itemName = it.SeriesName + " - " + it.Name
		}
		out = append(out, community.BotHistoryItem{
			UserName: name,
			ItemName: itemName,
			ItemType: it.Type,
			Date:     it.UserData.LastPlayedDate,
			Plays:    it.UserData.PlayCount,
			Source:   "fbz",
		})
	}
	return out, total, true
}

func mapBotHistory(items []analytics.PlaybackHistoryItem) []community.BotHistoryItem {
	out := make([]community.BotHistoryItem, 0, len(items))
	for _, it := range items {
		out = append(out, community.BotHistoryItem{
			UserName: it.UserName,
			ItemName: it.ItemName,
			ItemType: it.ItemType,
			Client:   it.Client,
			Device:   it.DeviceName,
			Date:     it.DateCreated,
			Duration: it.PlayDuration,
		})
	}
	return out
}

func (a *BotAnalyticsAdapter) BotTopItems(ctx context.Context, days, limit int) ([]community.BotTopItem, error) {
	if a == nil || a.svc == nil {
		return nil, nil
	}
	resp, err := a.svc.GetTopMovies(ctx, days, limit, false)
	if err != nil {
		return nil, err
	}
	out := make([]community.BotTopItem, 0, len(resp.Items))
	for _, it := range resp.Items {
		out = append(out, community.BotTopItem{
			Name:     it.ItemName,
			Type:     it.ItemType,
			Plays:    it.PlayCount,
			Duration: it.DurationSeconds,
		})
	}
	return out, nil
}

func (a *BotAnalyticsAdapter) BotTopUsers(ctx context.Context, days, limit int) ([]community.BotTopUser, error) {
	if a == nil || a.svc == nil {
		return nil, nil
	}
	resp, err := a.svc.GetTopUsers(ctx, days, limit, false)
	if err != nil {
		return nil, err
	}
	out := make([]community.BotTopUser, 0, len(resp.Users))
	for _, u := range resp.Users {
		out = append(out, community.BotTopUser{
			Name:     u.UserName,
			Plays:    u.PlayCount,
			Duration: u.DurationSeconds,
		})
	}
	return out, nil
}

func (a *BotAnalyticsAdapter) BotTrend(ctx context.Context, days int) ([]community.BotTrendPoint, error) {
	if a == nil || a.svc == nil {
		return nil, nil
	}
	resp, err := a.svc.GetTrend(ctx, days, false)
	if err != nil {
		return nil, err
	}
	out := make([]community.BotTrendPoint, 0, len(resp.Points))
	for _, p := range resp.Points {
		out = append(out, community.BotTrendPoint{
			Date:     p.Date,
			Plays:    p.PlayCount,
			Duration: p.DurationSeconds,
		})
	}
	return out, nil
}

// BotCalendarAdapter adapts ops.Service to community.BotCalendarProvider.
type BotCalendarAdapter struct {
	svc *ops.Service
}

// NewBotCalendarAdapter constructs a BotCalendarAdapter.
func NewBotCalendarAdapter(svc *ops.Service) *BotCalendarAdapter {
	return &BotCalendarAdapter{svc: svc}
}

var _ community.BotCalendarProvider = (*BotCalendarAdapter)(nil)

func (a *BotCalendarAdapter) BotTodayCalendar(ctx context.Context) ([]community.BotCalendarEntry, error) {
	if a == nil || a.svc == nil {
		return nil, nil
	}
	resp, err := a.svc.GetWeeklyCalendar(ctx, "", false)
	if err != nil {
		return nil, err
	}
	today := time.Now().In(time.Local).Format("2006-01-02")
	out := make([]community.BotCalendarEntry, 0)
	for _, e := range resp.Items {
		if strings.TrimSpace(e.AirDate) != today {
			continue
		}
		out = append(out, community.BotCalendarEntry{
			SeriesName:   e.SeriesName,
			EpisodeTitle: firstNonEmptyWeb(e.EpisodeTitle, e.EpName),
			AirDate:      e.AirDate,
			Status:       e.Status,
			Season:       e.Season,
			Episode:      e.Episode,
		})
	}
	return out, nil
}

func firstNonEmptyWeb(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
