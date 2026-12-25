package analytics

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

// AttentionItem represents one actionable item in GET /api/dashboard/attention.
type AttentionItem struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Count  int    `json:"count"`
	Detail string `json:"detail"`
}

// LegacyLatestMediaItem matches each entry in GET /api/stats/latest consumed by dashboard/widgets.js.
type LegacyLatestMediaItem struct {
	ID           string `json:"Id"`
	Name         string `json:"Name"`
	SeriesName   string `json:"SeriesName,omitempty"`
	Year         int    `json:"Year,omitempty"`
	Type         string `json:"Type"`
	Poster       string `json:"Poster"`
	Overview     string `json:"Overview"`
	TmdbID       string `json:"TmdbId"`
	ImageTag     string `json:"ImageTag"`
	SeasonIndex  *int   `json:"SeasonIndex,omitempty"`
	EpisodeCount int    `json:"EpisodeCount,omitempty"`
	EpisodeMin     *int     `json:"EpisodeMin,omitempty"`
	EpisodeMax     *int     `json:"EpisodeMax,omitempty"`
	IsAdult        bool     `json:"-"`
	OfficialRating string   `json:"-"`
	Path           string   `json:"-"`
	LibraryID      string   `json:"-"`
	Genres         []string `json:"-"`
}

// LegacyRecentActivityItem matches each entry in GET /api/stats/recent consumed by dashboard/widgets.js.
type LegacyRecentActivityItem struct {
	DateCreated  string `json:"DateCreated"`
	UserID       string `json:"UserId"`
	User         string `json:"User"`
	UserName     string `json:"UserName"`
	ItemID       string `json:"ItemId"`
	PosterItemID string `json:"PosterItemId,omitempty"`
	ItemName     string `json:"ItemName"`
	DisplayName  string `json:"DisplayName"`
	ItemType     string `json:"ItemType"`
	ImageTag     string `json:"ImageTag"`
	// SeriesID/SeriesName carry the resolved series identity for episode rows
	// (FBZ-era UUIDs); widgets.js groups consecutive episodes of one series via
	// SeriesId. ItemUrl is the ready-made jump URL for the current media server
	// (FBZ history-mode route or Emby hash route); empty when the row could not
	// be mapped to a current item, so the frontend renders no dead link.
	SeriesID   string `json:"SeriesId,omitempty"`
	SeriesName string `json:"SeriesName,omitempty"`
	ItemUrl    string `json:"ItemUrl,omitempty"`
}

func (s *Service) handleDashboardAttention(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	reqPending := 0
	reqOverdue := 0
	autoPending := 0
	downloadsErr := 0
	notiUnread := 0

	if s.dbReader != nil {
		_ = s.dbReader.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_requests WHERE status IN (0, 4)`).Scan(&reqPending)
		_ = s.dbReader.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_requests WHERE status IN (0, 4) AND created_at <= datetime('now', '-24 hours')`).Scan(&reqOverdue)
		_ = s.dbReader.QueryRowContext(ctx, `SELECT COUNT(*) FROM media_requests WHERE status = 4`).Scan(&autoPending)
		_ = s.dbReader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys_notifications WHERE COALESCE(is_read, 0) = 0 AND COALESCE(is_cleared, 0) = 0 AND COALESCE(type, '') IN ('risk', 'download')`).Scan(&notiUnread)
	}

	reqDetail := "暂无待处理工单"
	if reqPending > 0 {
		if reqOverdue > 0 {
			reqDetail = fmt.Sprintf("其中 %d 条已超过 24 小时", reqOverdue)
		} else {
			reqDetail = "等待管理员审核或处理"
		}
	}

	items := []AttentionItem{
		{Key: "requests", Label: "待处理工单", Count: reqPending, Detail: reqDetail},
		{Key: "automation", Label: "自动处理待介入", Count: autoPending, Detail: "失败或已转人工"},
		{Key: "downloads", Label: "下载任务异常", Count: downloadsErr, Detail: "错误、停滞或长时间未更新"},
		{Key: "notifications", Label: "告警通知未读", Count: notiUnread, Detail: "最近 24 小时"},
	}
	total := reqPending + autoPending + downloadsErr + notiUnread

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"total": total,
			"items": items,
		},
	})
}

func (s *Service) handleLibraries(w http.ResponseWriter, r *http.Request) {
	overview, err := s.GetOverview(r.Context(), parseRefreshParam(r))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "获取媒体库列表失败",
		})
		return
	}
	libs := make([]LegacyLibraryBrief, 0, len(overview.Library.Libraries))
	for _, lib := range overview.Library.Libraries {
		colType := lib.Type
		if colType == "" {
			colType = "unknown"
		}
		libs = append(libs, LegacyLibraryBrief{
			ID:             lib.ID,
			Name:           lib.Name,
			CollectionType: colType,
			ImageTag:       "",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   libs,
	})
}

func (s *Service) handleLatestMedia(w http.ResponseWriter, r *http.Request) {
	limit := clampInt(parseIntParam(r, "limit", 30), 30, 1, 100)
	out := make([]LegacyLatestMediaItem, 0)
	if s.emby != nil {
		if items, err := s.cachedRecentlyAdded(r.Context()); err == nil {
			out = aggregateLatestMediaItems(items, limit)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   out,
	})
}

func aggregateLatestMediaItems(items []RecentMediaItem, limit int) []LegacyLatestMediaItem {
	type groupState struct {
		idx         int
		seenEpKeys  map[string]struct{}
		seasonBound int
		hasSeason   bool
	}
	out := make([]LegacyLatestMediaItem, 0, min(len(items), limit))
	groups := make(map[string]*groupState, len(items))

	for _, it := range items {
		rawType := strings.TrimSpace(it.Type)
		isEpisode := strings.EqualFold(rawType, "Episode")
		isSeries := strings.EqualFold(rawType, "Series")

		if isEpisode || isSeries {
			seriesID := strings.TrimSpace(it.SeriesID)
			seriesName := strings.TrimSpace(it.SeriesName)
			if isSeries {
				if seriesID == "" {
					seriesID = strings.TrimSpace(it.ID)
				}
				if seriesName == "" {
					seriesName = strings.TrimSpace(it.Name)
				}
			}
			displayName := seriesName
			if displayName == "" {
				displayName = strings.TrimSpace(it.Name)
			}
			cardID := seriesID
			if cardID == "" {
				cardID = strings.TrimSpace(it.ID)
			}

			var key string
			if seriesID != "" {
				key = "series:" + seriesID
			} else if seriesName != "" {
				key = "series-name:" + strings.ToLower(seriesName)
			} else {
				key = "item:" + strings.TrimSpace(it.ID)
			}

			// Always prefer the Series poster tag, never an Episode's horizontal thumbnail tag.
			posterTag := ""
			if isSeries {
				posterTag = strings.TrimSpace(it.ImageTag)
			} else {
				posterTag = strings.TrimSpace(it.SeriesPrimaryImageTag)
			}

			gs, exists := groups[key]
			if !exists {
				if len(out) >= limit {
					continue
				}
				entry := LegacyLatestMediaItem{
					ID:             cardID,
					Name:           displayName,
					SeriesName:     displayName,
					Year:           it.Year,
					Type:           "Series",
					Poster:         "",
					Overview:       strings.TrimSpace(it.Overview),
					TmdbID:         strings.TrimSpace(it.TmdbID),
					ImageTag:       posterTag,
					IsAdult:        it.IsAdult,
					OfficialRating: strings.TrimSpace(it.OfficialRating),
					Path:           strings.TrimSpace(it.Path),
					LibraryID:      strings.TrimSpace(it.LibraryID),
					Genres:         append([]string(nil), it.Genres...),
				}
				gs = &groupState{
					idx:        len(out),
					seenEpKeys: make(map[string]struct{}),
				}
				groups[key] = gs
				out = append(out, entry)
			} else {
				entry := &out[gs.idx]
				if entry.ID == "" && cardID != "" {
					entry.ID = cardID
				}
				if entry.Name == "" && displayName != "" {
					entry.Name = displayName
					entry.SeriesName = displayName
				}
				if entry.ImageTag == "" && posterTag != "" {
					entry.ImageTag = posterTag
				}
				if entry.Year == 0 && it.Year > 0 {
					entry.Year = it.Year
				}
				if entry.Overview == "" && strings.TrimSpace(it.Overview) != "" {
					entry.Overview = strings.TrimSpace(it.Overview)
				}
				if entry.TmdbID == "" && strings.TrimSpace(it.TmdbID) != "" {
					entry.TmdbID = strings.TrimSpace(it.TmdbID)
				}
				if it.IsAdult {
					entry.IsAdult = true
				}
				if entry.OfficialRating == "" && strings.TrimSpace(it.OfficialRating) != "" {
					entry.OfficialRating = strings.TrimSpace(it.OfficialRating)
				}
				if entry.Path == "" && strings.TrimSpace(it.Path) != "" {
					entry.Path = strings.TrimSpace(it.Path)
				}
				if entry.LibraryID == "" && strings.TrimSpace(it.LibraryID) != "" {
					entry.LibraryID = strings.TrimSpace(it.LibraryID)
				}
				if len(entry.Genres) == 0 && len(it.Genres) > 0 {
					entry.Genres = append([]string(nil), it.Genres...)
				}
			}

			if isEpisode {
				entry := &out[gs.idx]
				epKey := strings.TrimSpace(it.ID)
				if epKey == "" {
					epKey = fmt.Sprintf("s%de%d", it.SeasonIndex, it.EpisodeIndex)
				}
				if _, dup := gs.seenEpKeys[epKey]; dup {
					continue
				}
				gs.seenEpKeys[epKey] = struct{}{}

				// Track the newest episode's season and aggregate episode range within that season.
				if !gs.hasSeason && (it.SeasonIndex > 0 || it.EpisodeIndex > 0) {
					gs.hasSeason = true
					gs.seasonBound = it.SeasonIndex
					sIdx := it.SeasonIndex
					entry.SeasonIndex = &sIdx
				}
				if gs.hasSeason && it.SeasonIndex == gs.seasonBound {
					entry.EpisodeCount++
					if it.EpisodeIndex > 0 {
						ep := it.EpisodeIndex
						if entry.EpisodeMin == nil || ep < *entry.EpisodeMin {
							v := ep
							entry.EpisodeMin = &v
						}
						if entry.EpisodeMax == nil || ep > *entry.EpisodeMax {
							v := ep
							entry.EpisodeMax = &v
						}
					}
				} else if !gs.hasSeason {
					entry.EpisodeCount++
				}
			}
			continue
		}

		// Non-series item (Movie, MusicVideo, etc.) — deduplicate by item ID.
		itemID := strings.TrimSpace(it.ID)
		key := "item:" + itemID
		if itemID != "" {
			if _, exists := groups[key]; exists {
				continue
			}
		}
		if len(out) >= limit {
			continue
		}
		itemType := rawType
		if itemType == "" {
			itemType = "Movie"
		}
		if itemID != "" {
			groups[key] = &groupState{idx: len(out)}
		}
		out = append(out, LegacyLatestMediaItem{
			ID:             itemID,
			Name:           strings.TrimSpace(it.Name),
			Year:           it.Year,
			Type:           itemType,
			Poster:         "",
			Overview:       strings.TrimSpace(it.Overview),
			TmdbID:         strings.TrimSpace(it.TmdbID),
			ImageTag:       strings.TrimSpace(it.ImageTag),
			IsAdult:        it.IsAdult,
			OfficialRating: strings.TrimSpace(it.OfficialRating),
			Path:           strings.TrimSpace(it.Path),
			LibraryID:      strings.TrimSpace(it.LibraryID),
			Genres:         append([]string(nil), it.Genres...),
		})
	}
	return out
}

func (s *Service) handleRecentActivity(w http.ResponseWriter, r *http.Request) {
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	if strings.EqualFold(userID, "all") {
		userID = ""
	}
	limit := clampInt(parseIntParam(r, "limit", 30), 30, 1, 100)
	resp, err := s.GetRecentHistory(r.Context(), limit, 0, userID, "")
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success",
			"data":   []LegacyRecentActivityItem{},
		})
		return
	}

	// FBZ switch compatibility: playback rows written during the Emby era carry
	// old Emby numeric item IDs (and 32-hex user IDs). Resolve those legacy item
	// IDs to current FBZ items by title search so posters, jump links and
	// episode grouping all key off the same current-server ID. Unmappable rows
	// keep their original ID but get no jump URL (safe degradation instead of a
	// dead 404 link).
	legacyRows := make([]LegacyItemRow, 0, len(resp.Items))
	for _, it := range resp.Items {
		id := strings.TrimSpace(it.ItemID)
		if id == "" || isCurrentServerItemID(id) {
			continue
		}
		legacyRows = append(legacyRows, LegacyItemRow{ItemID: id, ItemName: it.ItemName, ItemType: it.ItemType})
	}
	resolutions := map[string]LegacyItemResolution{}
	if len(legacyRows) > 0 {
		if resolver, ok := s.emby.(LegacyItemResolver); ok && resolver != nil {
			if resolved, resolveErr := resolver.ResolveLegacyItems(r.Context(), legacyRows); resolveErr == nil {
				resolutions = resolved
			}
		}
	}

	// Effective item ID per row: resolved FBZ ID for mapped legacy rows,
	// otherwise the original ID. Posters are resolved against these effective IDs.
	// rowLinkType carries the type used to build the jump URL (the resolved
	// current type for mapped rows); the response keeps the row's original type.
	effectiveIDs := make([]string, 0, len(resp.Items))
	rowEffective := make([]string, len(resp.Items))
	rowSeriesID := make([]string, len(resp.Items))
	rowSeriesName := make([]string, len(resp.Items))
	rowItemType := make([]string, len(resp.Items))
	rowLinkType := make([]string, len(resp.Items))
	seenIDs := make(map[string]struct{}, len(resp.Items))
	for i, it := range resp.Items {
		id := strings.TrimSpace(it.ItemID)
		itemType := strings.TrimSpace(it.ItemType)
		linkType := itemType
		seriesID := ""
		seriesName := ""
		if res, ok := resolutions[id]; ok && res.Mapped && strings.TrimSpace(res.ItemID) != "" {
			id = strings.TrimSpace(res.ItemID)
			if resolvedType := strings.TrimSpace(res.ItemType); resolvedType != "" {
				linkType = resolvedType
			}
			seriesID = strings.TrimSpace(res.SeriesID)
			seriesName = strings.TrimSpace(res.SeriesName)
		}
		rowEffective[i] = id
		rowItemType[i] = itemType
		rowLinkType[i] = linkType
		rowSeriesID[i] = seriesID
		rowSeriesName[i] = seriesName
		if id != "" {
			if _, ok := seenIDs[id]; !ok {
				seenIDs[id] = struct{}{}
				effectiveIDs = append(effectiveIDs, id)
			}
		}
	}

	posters := map[string]ItemPosterInfo{}
	if resolver, ok := s.emby.(RecentPosterResolver); ok && len(effectiveIDs) > 0 {
		if resolved, resolveErr := resolver.ResolveRecentPosters(r.Context(), effectiveIDs); resolveErr == nil {
			posters = resolved
		}
	}
	out := make([]LegacyRecentActivityItem, 0, len(resp.Items))
	for i, it := range resp.Items {
		name := strings.TrimSpace(it.ItemName)
		if name == "" {
			name = "未知记录"
		}
		// PlaybackActivity often stores only the Emby user ID (UserName column
		// empty / UserList lookup misses), so the history reader falls back to
		// the raw ID. Resolve the display name from the Emby user directory and
		// only keep a neutral label if the ID truly cannot be resolved.
		userName := s.resolveUserDisplayName(r.Context(), it.UserID, it.UserName, "未知用户")
		if strings.TrimSpace(userName) == "" {
			userName = "未知用户"
		}
		poster := posters[rowEffective[i]]
		if rowSeriesID[i] == "" {
			rowSeriesID[i] = strings.TrimSpace(poster.SeriesID)
		}
		if rowSeriesName[i] == "" {
			rowSeriesName[i] = strings.TrimSpace(poster.SeriesName)
		}
		if posterType := strings.TrimSpace(poster.ItemType); posterType != "" {
			if rowItemType[i] == "" || (strings.EqualFold(posterType, "Episode") && !strings.EqualFold(rowItemType[i], "Episode")) {
				rowItemType[i] = posterType
			}
			if rowLinkType[i] == "" || (strings.EqualFold(posterType, "Episode") && !strings.EqualFold(rowLinkType[i], "Series")) {
				rowLinkType[i] = posterType
			}
		}
		posterItemID := strings.TrimSpace(poster.PosterItemID)
		if posterItemID == "" && strings.EqualFold(rowItemType[i], "Episode") && rowSeriesID[i] != "" {
			posterItemID = rowSeriesID[i]
		}
		linkID := rowEffective[i]
		linkType := rowLinkType[i]
		if strings.EqualFold(linkType, "Episode") && rowSeriesID[i] != "" && isCurrentServerItemID(rowSeriesID[i]) {
			linkID = rowSeriesID[i]
			linkType = "Series"
		}
		itemURL := ""
		if linkID != "" && isCurrentServerItemID(linkID) && s.itemLinker != nil {
			itemURL = s.itemLinker.BuildItemURL(linkID, linkType)
		}
		out = append(out, LegacyRecentActivityItem{
			DateCreated:  it.DateCreated,
			UserID:       it.UserID,
			User:         userName,
			UserName:     userName,
			ItemID:       rowEffective[i],
			PosterItemID: posterItemID,
			ItemName:     name,
			DisplayName:  name,
			ItemType:     rowItemType[i],
			ImageTag:     poster.ImageTag,
			SeriesID:     rowSeriesID[i],
			SeriesName:   rowSeriesName[i],
			ItemUrl:      itemURL,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   out,
	})
}

// isCurrentServerItemID reports whether an item ID belongs to the current
// media server's ID space. FBZ (and Emby 4.8+) use dashed UUIDs; legacy Emby
// item IDs are numeric and legacy Emby user IDs are 32-hex without dashes.
func isCurrentServerItemID(id string) bool {
	s := strings.TrimSpace(id)
	if len(s) != 36 {
		return false
	}
	if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	for _, seg := range []struct{ lo, hi int }{{0, 8}, {9, 13}, {14, 18}, {19, 23}, {24, 36}} {
		for j := seg.lo; j < seg.hi; j++ {
			c := s[j]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

func (s *Service) handleRecentAdded(w http.ResponseWriter, r *http.Request) {
	// charts.js validates: trend is 7 non-negative integers (Mon..Sun of current week)
	// and sum(trend) === total_this_week.
	now := s.now().UTC()
	weekday := int(now.Weekday()) // Sun=0..Sat=6
	offsetMon := (weekday + 6) % 7
	weekStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -offsetMon)
	weekEnd := weekStart.AddDate(0, 0, 7)

	trend := make([]int, 7)
	total := 0
	if s.emby != nil {
		if items, err := s.cachedRecentlyAdded(r.Context()); err == nil {
			if len(items) > 100 {
				items = items[:100]
			}
			for _, it := range items {
				if ts, ok := parseRecentDate(it.DateAdded); ok {
					if !ts.Before(weekStart) && ts.Before(weekEnd) {
						idx := int(ts.Sub(weekStart).Hours() / 24)
						if idx >= 0 && idx < 7 {
							trend[idx]++
							total++
						}
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"total_this_week": total,
			"trend":           trend,
			"state":           "ready",
		},
	})
}

func parseRecentDate(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
