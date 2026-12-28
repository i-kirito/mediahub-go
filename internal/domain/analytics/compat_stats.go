package analytics

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	validItemIDRe    = regexp.MustCompile(`^[a-zA-Z0-9_\-\.]+$`)
	seasonSuffixEnRe = regexp.MustCompile(`(?i)\s+S\d+.*$`)
	seasonSuffixZhRe = regexp.MustCompile(`\s*第\s*\d+\s*季.*$`)
)

// HistoryStatsData matches GET /api/history/stats consumed by templates/history.html.
type HistoryStatsData struct {
	TodayCount           int    `json:"today_count"`
	TodayDuration        string `json:"today_duration"`
	TodayDurationSeconds int64  `json:"today_duration_seconds"`
	ActiveUsers          int    `json:"active_users"`
	TotalCount           int    `json:"total_count"`
}

// UserBadgeItem matches each achievement entry in GET /api/stats/badges.
type UserBadgeItem struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Icon  string `json:"icon"`
	Color string `json:"color"`
	BG    string `json:"bg"`
	Desc  string `json:"desc"`
}

// UserDetailsOverview matches data.overview in GET /api/stats/user_details.
type UserDetailsOverview struct {
	TotalPlays     int   `json:"total_plays"`
	TotalDuration  int64 `json:"total_duration"`
	AvgDuration    int64 `json:"avg_duration"`
	AccountAgeDays int   `json:"account_age_days"`
}

// UserDetailsPreference matches data.preference in GET /api/stats/user_details.
type UserDetailsPreference struct {
	MoviePlays   int `json:"movie_plays"`
	EpisodePlays int `json:"episode_plays"`
}

// UserDetailsTopFav matches data.top_fav in GET /api/stats/user_details.
type UserDetailsTopFav struct {
	ItemName string `json:"ItemName"`
	ItemID   string `json:"ItemId"`
	PosterID string `json:"PosterId,omitempty"`
	Count    int    `json:"c"`
	Duration int64  `json:"d"`
}

// UserDetailsDeviceStat matches data.devices[] in GET /api/stats/user_details.
type UserDetailsDeviceStat struct {
	Device string `json:"Device"`
	Plays  int    `json:"Plays"`
}

// UserDetailsClientStat matches data.clients[] in GET /api/stats/user_details.
type UserDetailsClientStat struct {
	Client string `json:"Client"`
	Plays  int    `json:"Plays"`
}

// UserDetailsLogItem matches data.logs[] in GET /api/stats/user_details.
type UserDetailsLogItem struct {
	DateCreated  string `json:"DateCreated"`
	ItemName     string `json:"ItemName"`
	ItemID       string `json:"ItemId"`
	PosterID     string `json:"PosterId,omitempty"`
	ItemType     string `json:"ItemType"`
	PlayDuration int64  `json:"PlayDuration"`
	Device       string `json:"Device"`
	UserID       string `json:"UserId"`
	UserName     string `json:"UserName"`
	SmartPoster  string `json:"smart_poster"`
}

// UserDetailsData matches data in GET /api/stats/user_details.
type UserDetailsData struct {
	Hourly     map[string]int          `json:"hourly"`
	Devices    []UserDetailsDeviceStat `json:"devices"`
	Clients    []UserDetailsClientStat `json:"clients"`
	Logs       []UserDetailsLogItem    `json:"logs"`
	Overview   UserDetailsOverview     `json:"overview"`
	Preference UserDetailsPreference   `json:"preference"`
	TopFav     *UserDetailsTopFav      `json:"top_fav"`
}

// ItemDetailInfo matches data.ItemInfo in GET /api/stats/item_detail.
type ItemDetailInfo struct {
	ID              string   `json:"Id"`
	Name            string   `json:"Name"`
	Type            string   `json:"Type"`
	Overview        string   `json:"Overview"`
	ProductionYear  int      `json:"ProductionYear,omitempty"`
	CommunityRating float64  `json:"CommunityRating,omitempty"`
	Genres          []string `json:"Genres,omitempty"`
}

// ItemDetailStats matches data.Stats in GET /api/stats/item_detail.
type ItemDetailStats struct {
	TotalPlays     int     `json:"TotalPlays"`
	TotalTime      int64   `json:"TotalTime"`
	TotalTimeHours float64 `json:"TotalTimeHours"`
}

// ItemDetailTopUser matches data.TopUsers[] in GET /api/stats/item_detail.
type ItemDetailTopUser struct {
	UserID    string `json:"UserId"`
	UserName  string `json:"UserName"`
	PlayCount int    `json:"PlayCount"`
	TotalTime int64  `json:"TotalTime"`
}

// ItemDetailRecentPlay matches data.RecentPlays[] in GET /api/stats/item_detail.
type ItemDetailRecentPlay struct {
	UserName     string `json:"UserName"`
	PlayDuration int64  `json:"PlayDuration"`
	DateCreated  string `json:"DateCreated"`
}

// ItemDetailTimePoint matches data.TimeDistribution[] in GET /api/stats/item_detail.
type ItemDetailTimePoint struct {
	Date  string `json:"date"`
	Plays int    `json:"plays"`
	Time  int64  `json:"time"`
}

// ItemDetailData matches data in GET /api/stats/item_detail.
type ItemDetailData struct {
	ItemInfo         ItemDetailInfo         `json:"ItemInfo"`
	Stats            ItemDetailStats        `json:"Stats"`
	TopUsers         []ItemDetailTopUser    `json:"TopUsers"`
	RecentPlays      []ItemDetailRecentPlay `json:"RecentPlays"`
	TimeDistribution []ItemDetailTimePoint  `json:"TimeDistribution"`
}

// LibraryDetailItem matches each entry in GET /api/stats/library_details.
type LibraryDetailItem struct {
	ID             string `json:"id"`
	LegacyID       string `json:"Id"`
	Name           string `json:"name"`
	LegacyName     string `json:"Name"`
	Type           string `json:"type"`
	CollectionType string `json:"CollectionType"`
	Count          int    `json:"count"`
	ItemCount      int    `json:"item_count"`
	LegacyCount    int    `json:"ItemCount"`
}

// PosterTopItem matches data.top_list[] in GET /api/stats/poster_data.
type PosterTopItem struct {
	ItemName    string `json:"ItemName"`
	ItemID      string `json:"ItemId"`
	PosterID    string `json:"PosterId,omitempty"`
	SmartPoster string `json:"smart_poster,omitempty"`
	Count       int    `json:"Count"`
	Duration    int64  `json:"Duration"`
}

// PosterDailyStat matches data.daily_stats[] in GET /api/stats/poster_data.
type PosterDailyStat struct {
	Date  string  `json:"date"`
	Hours float64 `json:"hours"`
}

// PosterBingeDay matches data.mood_data.binge_day in GET /api/stats/poster_data.
type PosterBingeDay struct {
	Date  string  `json:"date"`
	Hours float64 `json:"hours"`
}

// PosterLateNight matches data.mood_data.late_night in GET /api/stats/poster_data.
type PosterLateNight struct {
	Time string `json:"time"`
	Date string `json:"date"`
	Name string `json:"name"`
}

// PosterMoodData matches data.mood_data in GET /api/stats/poster_data.
type PosterMoodData struct {
	Genres    []string         `json:"genres"`
	BingeDay  *PosterBingeDay  `json:"binge_day"`
	LateNight *PosterLateNight `json:"late_night"`
}

// PosterDataPayload matches data in GET /api/stats/poster_data.
type PosterDataPayload struct {
	Plays        int               `json:"plays"`
	Hours        float64           `json:"hours"`
	ServerPlays  int               `json:"server_plays"`
	TopList      []PosterTopItem   `json:"top_list"`
	DailyStats   []PosterDailyStat `json:"daily_stats"`
	FavoriteType string            `json:"favorite_type"`
	StreakDays   int               `json:"streak_days"`
	MoodData     PosterMoodData    `json:"mood_data"`
}

// resolveScopedUserID normalizes ?user_id=... and enforces non-admin self-scoping when principalResolver is wired.
func (s *Service) resolveScopedUserID(w http.ResponseWriter, r *http.Request) (string, bool) {
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	if strings.EqualFold(userID, "all") {
		userID = ""
	}
	if s.principalResolver != nil {
		callerID, isAdmin := s.principalResolver(r)
		if !isAdmin {
			callerID = strings.TrimSpace(callerID)
			if callerID == "" {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"status":  "error",
					"error":   "forbidden",
					"message": "无权访问该用户统计数据",
				})
				return "", false
			}
			userID = callerID
		}
	}
	return userID, true
}

// playbackUserID maps a current media-server user ID (FBZ UUID) to the legacy
// Emby 32-hex ID used by playback_reporting rows when both identities share the
// same display name. Without this bridge the portal profile and trends query a
// UUID that never appears in PlaybackActivity and render zero data.
func (s *Service) playbackUserID(ctx context.Context, userID string) string {
	id := strings.TrimSpace(userID)
	if id == "" {
		return ""
	}
	dir := s.embyUserDirectory(ctx)
	name := ""
	for candidate, candidateName := range dir {
		if strings.EqualFold(strings.TrimSpace(candidate), id) {
			name = strings.TrimSpace(candidateName)
			break
		}
	}
	if name == "" {
		return id
	}
	legacy := make([]string, 0, 2)
	for candidate, candidateName := range dir {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" || strings.EqualFold(candidate, id) || !strings.EqualFold(strings.TrimSpace(candidateName), name) {
			continue
		}
		if isLegacyPlaybackUserID(candidate) {
			legacy = append(legacy, candidate)
		}
	}
	if len(legacy) == 0 {
		return id
	}
	sort.Strings(legacy)
	return legacy[0]
}

func isLegacyPlaybackUserID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, r := range id {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

// WithOriginalPlaybackUserID preserves the caller's original media-server user
// ID (e.g. an FBZ UUID) on ctx before playbackUserID maps it to a legacy Emby
// 32-hex ID, so hybrid playback adapters can match both IDs even if user lookup
// temporarily fails.
type originalPlaybackUserIDKey struct{}

func WithOriginalPlaybackUserID(ctx context.Context, userID string) context.Context {
	id := strings.TrimSpace(userID)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, originalPlaybackUserIDKey{}, id)
}

// OriginalPlaybackUserID extracts the pre-mapping user ID attached by
// WithOriginalPlaybackUserID, or "" when unset.
func OriginalPlaybackUserID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(originalPlaybackUserIDKey{}).(string)
	return strings.TrimSpace(v)
}

// fetchHistoryWindow paginates through s.playback.GetRecentHistory up to maxRows records.
func (s *Service) fetchHistoryWindow(ctx context.Context, userID string, maxRows int) []PlaybackHistoryItem {
	if s.playback == nil || maxRows <= 0 {
		return nil
	}
	ctx = WithOriginalPlaybackUserID(ctx, userID)
	userID = s.playbackUserID(ctx, userID)
	const pageSize = 500
	var out []PlaybackHistoryItem
	if maxRows < pageSize {
		items, _, err := s.playback.GetRecentHistory(ctx, maxRows, 0, userID, "")
		if err != nil {
			return nil
		}
		out = items
	} else {
		out = make([]PlaybackHistoryItem, 0, pageSize)
		for offset := 0; offset < maxRows; offset += pageSize {
			remaining := maxRows - offset
			lim := pageSize
			if remaining < lim {
				lim = remaining
			}
			batch, total, err := s.playback.GetRecentHistory(ctx, lim, offset, userID, "")
			if err != nil || len(batch) == 0 {
				break
			}
			out = append(out, batch...)
			if len(batch) < lim || (total > 0 && len(out) >= total) {
				break
			}
		}
	}
	// PlaybackActivity rows often carry only the Emby user ID; map them to
	// display names from the Emby user directory so user-facing surfaces never
	// show a raw 32-hex ID.
	if len(out) > 0 {
		dir := s.embyUserDirectory(ctx)
		for i := range out {
			out[i].UserName = displayUserName(out[i].UserID, out[i].UserName, dir, "")
		}
	}
	return out
}

// handleHistoryStats serves GET /api/history/stats.
func (s *Service) handleHistoryStats(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := s.now().In(time.Local)
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	stats := HistoryStatsData{
		TodayDuration: "0分钟",
	}

	if s.playback != nil {
		if todayTotals, err := s.playback.GetPlaybackTotals(ctx, todayStart); err == nil {
			stats.TodayCount = todayTotals.PlayCount
			stats.TodayDurationSeconds = todayTotals.DurationSeconds
			stats.TodayDuration = formatDurationCN(todayTotals.DurationSeconds)
			stats.ActiveUsers = todayTotals.UniqueUsers
		}
		allTime := 0
		if totals, err := s.playback.GetPlaybackTotals(ctx, now.AddDate(-20, 0, 0)); err == nil {
			allTime = totals.PlayCount
		}
		if _, total, err := s.playback.GetRecentHistory(ctx, 1, 0, "", ""); err == nil && total > allTime {
			allTime = total
		}
		if stats.TodayCount > allTime {
			allTime = stats.TodayCount
		}
		stats.TotalCount = allTime
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   stats,
	})
}

// handleMonthlyStats serves GET /api/stats/monthly_stats.
func (s *Service) handleMonthlyStats(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.resolveScopedUserID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	now := s.now().UTC()
	cutoff := now.AddDate(-1, 0, 0)

	monthly := make(map[string]int64)
	rows := s.fetchHistoryWindow(ctx, userID, 5000)
	for _, row := range rows {
		ts, parsed := parseRecentDate(row.DateCreated)
		if !parsed {
			if len(row.DateCreated) >= 7 {
				m := row.DateCreated[:7]
				monthly[m] += row.PlayDuration
			}
			continue
		}
		if ts.Before(cutoff) {
			continue
		}
		m := ts.Format("2006-01")
		monthly[m] += row.PlayDuration
	}

	// Fallback to daily trend aggregation if no individual history rows were returned for server-wide view.
	if len(monthly) == 0 && userID == "" && s.playback != nil {
		if pts, err := s.playback.GetPlaybackTrend(ctx, 365); err == nil {
			for _, pt := range pts {
				if len(pt.Date) >= 7 && pt.DurationSeconds > 0 {
					monthly[pt.Date[:7]] += pt.DurationSeconds
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   monthly,
	})
}

// handleUserDetails serves GET /api/stats/user_details.
func (s *Service) handleUserDetails(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.resolveScopedUserID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	now := s.now().UTC()
	rows := s.fetchHistoryWindow(ctx, userID, 5000)

	hourly := make(map[string]int, 24)
	for h := 0; h < 24; h++ {
		hourly[fmt.Sprintf("%02d", h)] = 0
	}
	userDir := s.embyUserDirectory(ctx)

	deviceCounts := make(map[string]int)
	clientCounts := make(map[string]int)
	pref := UserDetailsPreference{}

	type favAgg struct {
		name string
		id   string
		c    int
		d    int64
	}
	favMap := make(map[string]*favAgg)

	var totalDuration int64
	var earliest time.Time
	hasEarliest := false

	const maxLogs = 100
	logs := make([]UserDetailsLogItem, 0, minInt(len(rows), maxLogs))

	for _, row := range rows {
		dur := row.PlayDuration
		if dur < 0 {
			dur = 0
		}
		totalDuration += dur

		if ts, parsed := parseRecentDate(row.DateCreated); parsed {
			hKey := fmt.Sprintf("%02d", ts.Hour())
			hourly[hKey]++
			if !hasEarliest || ts.Before(earliest) {
				earliest = ts
				hasEarliest = true
			}
		}

		dev := strings.TrimSpace(row.DeviceName)
		if dev == "" {
			dev = "Unknown"
		}
		deviceCounts[dev]++

		cli := strings.TrimSpace(row.Client)
		if cli == "" {
			cli = "Unknown"
		}
		clientCounts[cli]++

		switch strings.ToLower(strings.TrimSpace(row.ItemType)) {
		case "movie":
			pref.MoviePlays++
		case "episode", "series":
			pref.EpisodePlays++
		}

		cleanName := cleanMediaTitle(row.ItemName)
		if cleanName == "" {
			cleanName = row.ItemID
		}
		if cleanName != "" {
			agg, exists := favMap[cleanName]
			if !exists {
				agg = &favAgg{name: cleanName, id: row.ItemID}
				favMap[cleanName] = agg
			}
			agg.c++
			agg.d += dur
			if agg.id == "" && row.ItemID != "" {
				agg.id = row.ItemID
			}
		}

		if len(logs) < maxLogs {
			uName := displayUserName(row.UserID, row.UserName, userDir, "未知用户")
			logs = append(logs, UserDetailsLogItem{
				DateCreated:  row.DateCreated,
				ItemName:     row.ItemName,
				ItemID:       row.ItemID,
				ItemType:     row.ItemType,
				PlayDuration: dur,
				Device:       dev,
				UserID:       row.UserID,
				UserName:     uName,
				SmartPoster:  fmt.Sprintf("/api/proxy/smart_image?item_id=%s&type=Primary", url.QueryEscape(row.ItemID)),
			})
		}
	}

	devices := make([]UserDetailsDeviceStat, 0, len(deviceCounts))
	for dev, cnt := range deviceCounts {
		devices = append(devices, UserDetailsDeviceStat{Device: dev, Plays: cnt})
	}
	sort.Slice(devices, func(i, j int) bool {
		if devices[i].Plays != devices[j].Plays {
			return devices[i].Plays > devices[j].Plays
		}
		return devices[i].Device < devices[j].Device
	})

	clients := make([]UserDetailsClientStat, 0, len(clientCounts))
	for cli, cnt := range clientCounts {
		clients = append(clients, UserDetailsClientStat{Client: cli, Plays: cnt})
	}
	sort.Slice(clients, func(i, j int) bool {
		if clients[i].Plays != clients[j].Plays {
			return clients[i].Plays > clients[j].Plays
		}
		return clients[i].Client < clients[j].Client
	})

	var topFav *UserDetailsTopFav
	for _, agg := range favMap {
		if topFav == nil || agg.c > topFav.Count || (agg.c == topFav.Count && agg.d > topFav.Duration) {
			topFav = &UserDetailsTopFav{
				ItemName: agg.name,
				ItemID:   agg.id,
				Count:    agg.c,
				Duration: agg.d,
			}
		}
	}

	// Episodes report their own 16:9 still as Primary image; details.html only
	// renders a poster for top_fav (not inside #logs-table-body), so resolve at
	// most topFav.ItemID under a bounded 2s child timeout instead of fanning out
	// across up to 100 playback log rows.
	if resolver, ok := s.emby.(RecentPosterResolver); ok && topFav != nil && strings.TrimSpace(topFav.ItemID) != "" {
		topFavID := strings.TrimSpace(topFav.ItemID)
		resolveCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		posters, resolveErr := resolver.ResolveRecentPosters(resolveCtx, []string{topFavID})
		cancel()
		if resolveErr == nil {
			if info, found := posters[topFavID]; found && strings.TrimSpace(info.PosterItemID) != "" {
				posterID := strings.TrimSpace(info.PosterItemID)
				topFav.PosterID = posterID
				smartPoster := fmt.Sprintf("/api/proxy/smart_image?item_id=%s&type=Primary", url.QueryEscape(posterID))
				for i := range logs {
					logID := strings.TrimSpace(logs[i].ItemID)
					if logID == topFavID || (topFav.ItemName != "" && cleanMediaTitle(logs[i].ItemName) == topFav.ItemName) {
						logs[i].PosterID = posterID
						logs[i].SmartPoster = smartPoster
					}
				}
			}
		}
	}

	totalPlays := len(rows)
	var avgDuration int64
	if totalPlays > 0 {
		avgDuration = totalDuration / int64(totalPlays)
	}
	accountAgeDays := 0
	if hasEarliest {
		days := int(now.Sub(earliest).Hours()/24) + 1
		if days < 1 {
			days = 1
		}
		accountAgeDays = days
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": UserDetailsData{
			Hourly:  hourly,
			Devices: devices,
			Clients: clients,
			Logs:    logs,
			Overview: UserDetailsOverview{
				TotalPlays:     totalPlays,
				TotalDuration:  totalDuration,
				AvgDuration:    avgDuration,
				AccountAgeDays: accountAgeDays,
			},
			Preference: pref,
			TopFav:     topFav,
		},
	})
}

// handleBadges serves GET /api/stats/badges.
func (s *Service) handleBadges(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.resolveScopedUserID(w, r)
	if !ok {
		return
	}
	rows := s.fetchHistoryWindow(r.Context(), userID, 5000)

	total := len(rows)
	var durTotal int64
	nightC, morningC, weekendC, fishC, movies, eps := 0, 0, 0, 0, 0, 0
	deviceSet := make(map[string]struct{})
	itemCounts := make(map[string]int)
	itemNames := make(map[string]string)

	for _, row := range rows {
		if row.PlayDuration > 0 {
			durTotal += row.PlayDuration
		}
		if ts, parsed := parseRecentDate(row.DateCreated); parsed {
			h := ts.Hour()
			wd := ts.Weekday()
			if h >= 2 && h <= 5 {
				nightC++
			}
			if h >= 5 && h <= 8 {
				morningC++
			}
			if wd == time.Saturday || wd == time.Sunday {
				weekendC++
			} else if h >= 9 && h <= 17 {
				fishC++
			}
		}
		switch strings.ToLower(strings.TrimSpace(row.ItemType)) {
		case "movie":
			movies++
		case "episode", "series":
			eps++
		}
		devKey := strings.TrimSpace(row.Client)
		if devKey == "" {
			devKey = strings.TrimSpace(row.DeviceName)
		}
		if devKey != "" {
			deviceSet[devKey] = struct{}{}
		}
		key := strings.TrimSpace(row.ItemID)
		if key == "" {
			key = cleanMediaTitle(row.ItemName)
		}
		if key != "" {
			itemCounts[key]++
			if _, ok := itemNames[key]; !ok {
				itemNames[key] = cleanMediaTitle(row.ItemName)
			}
		}
	}

	loyalName := ""
	loyalC := 0
	for k, c := range itemCounts {
		if c > loyalC {
			loyalC = c
			loyalName = itemNames[k]
		}
	}

	badges := make([]UserBadgeItem, 0, 9)
	if nightC >= 5 {
		badges = append(badges, UserBadgeItem{
			ID: "night", Name: "深夜修仙", Icon: "fa-moon",
			Color: "text-indigo-500", BG: "bg-indigo-100",
			Desc: "深夜是灵魂最自由的时刻",
		})
	}
	if weekendC >= 10 || (total > 0 && weekendC >= 3 && weekendC*100/total >= 40) {
		badges = append(badges, UserBadgeItem{
			ID: "weekend", Name: "周末狂欢", Icon: "fa-champagne-glasses",
			Color: "text-pink-500", BG: "bg-pink-100",
			Desc: "工作日唯唯诺诺，周末重拳出击",
		})
	}
	if durTotal >= 100*3600 || total >= 100 {
		badges = append(badges, UserBadgeItem{
			ID: "liver", Name: "核心肝帝", Icon: "fa-fire",
			Color: "text-red-500", BG: "bg-red-100",
			Desc: "阅片无数，肝度爆表",
		})
	}
	if fishC >= 10 {
		badges = append(badges, UserBadgeItem{
			ID: "fish", Name: "带薪观影", Icon: "fa-fish",
			Color: "text-cyan-500", BG: "bg-cyan-100",
			Desc: "工作是老板的，快乐是自己的",
		})
	}
	if morningC >= 5 {
		badges = append(badges, UserBadgeItem{
			ID: "morning", Name: "晨练追剧", Icon: "fa-sun",
			Color: "text-amber-500", BG: "bg-amber-100",
			Desc: "比你优秀的人，连看片都比你早",
		})
	}
	if len(deviceSet) >= 3 {
		badges = append(badges, UserBadgeItem{
			ID: "device", Name: "全平台制霸", Icon: "fa-gamepad",
			Color: "text-emerald-500", BG: "bg-emerald-100",
			Desc: "手机、平板、电视，哪里都能看",
		})
	}
	if loyalC >= 3 {
		safeName := loyalName
		if safeName == "" {
			safeName = "未知"
		}
		badges = append(badges, UserBadgeItem{
			ID: "loyal", Name: "N刷狂魔", Icon: "fa-repeat",
			Color: "text-teal-500", BG: "bg-teal-100",
			Desc: fmt.Sprintf("对《%s》爱得深沉", safeName),
		})
	}
	if movies >= 10 && movies >= eps {
		badges = append(badges, UserBadgeItem{
			ID: "movie_lover", Name: "电影鉴赏家", Icon: "fa-film",
			Color: "text-blue-500", BG: "bg-blue-100",
			Desc: "沉浸在两小时的艺术光影世界",
		})
	}
	if eps >= 20 && eps > movies {
		badges = append(badges, UserBadgeItem{
			ID: "tv_lover", Name: "追剧狂魔", Icon: "fa-tv",
			Color: "text-purple-500", BG: "bg-purple-100",
			Desc: "一集接一集，根本停不下来",
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   badges,
	})
}

// handleItemDetail serves GET /api/stats/item_detail.
func (s *Service) handleItemDetail(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(r.URL.Query().Get("item_id"))
	itemName := strings.TrimSpace(r.URL.Query().Get("item_name"))

	if itemID == "" && itemName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "无效的 item_id",
		})
		return
	}
	if itemID != "" && !validItemIDRe.MatchString(itemID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "无效的 item_id",
		})
		return
	}

	ctx := r.Context()
	searchBase := cleanMediaTitle(itemName)

	var matched []PlaybackHistoryItem
	if s.playback != nil {
		// Try searching by clean title first (captures multi-episode series history), then filter/merge exact item_id.
		seen := make(map[string]struct{})
		if searchBase != "" {
			if rows, _, err := s.playback.GetRecentHistory(ctx, 500, 0, "", searchBase); err == nil {
				lowerBase := strings.ToLower(searchBase)
				for _, row := range rows {
					if strings.Contains(strings.ToLower(row.ItemName), lowerBase) || (itemID != "" && row.ItemID == itemID) {
						k := fmt.Sprintf("%d|%s|%s|%s", row.ID, row.DateCreated, row.UserID, row.ItemID)
						if _, dup := seen[k]; !dup {
							seen[k] = struct{}{}
							matched = append(matched, row)
						}
					}
				}
			}
		}
		if itemID != "" && len(matched) == 0 {
			for _, row := range s.fetchHistoryWindow(ctx, "", 2000) {
				if row.ItemID == itemID || (searchBase != "" && strings.Contains(strings.ToLower(row.ItemName), strings.ToLower(searchBase))) {
					k := fmt.Sprintf("%d|%s|%s|%s", row.ID, row.DateCreated, row.UserID, row.ItemID)
					if _, dup := seen[k]; !dup {
						seen[k] = struct{}{}
						matched = append(matched, row)
					}
				}
			}
		}
	}

	info := ItemDetailInfo{
		ID:   itemID,
		Name: itemName,
		Type: "Movie",
	}

	// PlaybackActivity rows often carry only the Emby user ID; map them to
	// display names so TopUsers / RecentPlays never show a raw ID.
	if len(matched) > 0 {
		dir := s.embyUserDirectory(ctx)
		for i := range matched {
			matched[i].UserName = displayUserName(matched[i].UserID, matched[i].UserName, dir, "未知用户")
		}
	}

	// Enrich metadata from Emby recently added if present.
	if s.emby != nil {
		if recent, err := s.emby.GetRecentlyAdded(ctx, 100); err == nil {
			for _, it := range recent {
				if (itemID != "" && it.ID == itemID) || (itemName != "" && strings.EqualFold(it.Name, itemName)) {
					if info.ID == "" {
						info.ID = it.ID
					}
					if info.Name == "" {
						info.Name = it.Name
					}
					if it.Type != "" {
						info.Type = it.Type
					}
					if it.Year > 0 {
						info.ProductionYear = it.Year
					}
					break
				}
			}
		}
	}

	var totalTime int64
	userMap := make(map[string]*ItemDetailTopUser)
	recentPlays := make([]ItemDetailRecentPlay, 0, minInt(len(matched), 20))
	dayMap := make(map[string]*ItemDetailTimePoint)

	for _, row := range matched {
		if info.Name == "" && row.ItemName != "" {
			info.Name = row.ItemName
		}
		if row.ItemType != "" && info.Type == "Movie" {
			info.Type = row.ItemType
		}
		dur := row.PlayDuration
		if dur < 0 {
			dur = 0
		}
		totalTime += dur

		uid := strings.TrimSpace(row.UserID)
		if uid == "" {
			uid = "unknown"
		}
		uName := strings.TrimSpace(row.UserName)
		if uName == "" {
			uName = "未知用户"
		}
		us, exists := userMap[uid]
		if !exists {
			us = &ItemDetailTopUser{UserID: uid, UserName: uName}
			userMap[uid] = us
		}
		us.PlayCount++
		us.TotalTime += dur

		if len(recentPlays) < 20 {
			recentPlays = append(recentPlays, ItemDetailRecentPlay{
				UserName:     uName,
				PlayDuration: dur,
				DateCreated:  row.DateCreated,
			})
		}

		day := ""
		if ts, parsed := parseRecentDate(row.DateCreated); parsed {
			day = ts.Format("2006-01-02")
		} else if len(row.DateCreated) >= 10 {
			day = row.DateCreated[:10]
		}
		if day != "" {
			dp, ok := dayMap[day]
			if !ok {
				dp = &ItemDetailTimePoint{Date: day}
				dayMap[day] = dp
			}
			dp.Plays++
			dp.Time += dur
		}
	}

	if info.Name == "" {
		info.Name = "未知"
	}

	topUsers := make([]ItemDetailTopUser, 0, len(userMap))
	for _, u := range userMap {
		topUsers = append(topUsers, *u)
	}
	sort.Slice(topUsers, func(i, j int) bool {
		if topUsers[i].PlayCount != topUsers[j].PlayCount {
			return topUsers[i].PlayCount > topUsers[j].PlayCount
		}
		return topUsers[i].TotalTime > topUsers[j].TotalTime
	})

	timeDist := make([]ItemDetailTimePoint, 0, len(dayMap))
	for _, dp := range dayMap {
		timeDist = append(timeDist, *dp)
	}
	sort.Slice(timeDist, func(i, j int) bool {
		return timeDist[i].Date < timeDist[j].Date
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": ItemDetailData{
			ItemInfo: info,
			Stats: ItemDetailStats{
				TotalPlays:     len(matched),
				TotalTime:      totalTime,
				TotalTimeHours: round2(float64(totalTime) / 3600.0),
			},
			TopUsers:         topUsers,
			RecentPlays:      recentPlays,
			TimeDistribution: timeDist,
		},
	})
}

// handleLibraryDetails serves GET /api/stats/library_details.
func (s *Service) handleLibraryDetails(w http.ResponseWriter, r *http.Request) {
	filterID := strings.TrimSpace(r.URL.Query().Get("library_id"))
	if filterID == "" {
		filterID = strings.TrimSpace(r.URL.Query().Get("parent_id"))
	}

	overview, err := s.GetOverview(r.Context(), parseRefreshParam(r))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "error",
			"message": "获取媒体库详情失败",
		})
		return
	}

	items := make([]LibraryDetailItem, 0, len(overview.Library.Libraries))
	for _, lib := range overview.Library.Libraries {
		if filterID != "" && lib.ID != filterID {
			continue
		}
		colType := lib.Type
		if colType == "" {
			colType = "unknown"
		}
		items = append(items, LibraryDetailItem{
			ID:             lib.ID,
			LegacyID:       lib.ID,
			Name:           lib.Name,
			LegacyName:     lib.Name,
			Type:           colType,
			CollectionType: colType,
			Count:          lib.ItemCount,
			ItemCount:      lib.ItemCount,
			LegacyCount:    lib.ItemCount,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"data":      items,
		"libraries": items,
		"summary": map[string]any{
			"movie":   overview.Library.Movies,
			"series":  overview.Library.Series,
			"episode": overview.Library.Episodes,
			"total":   overview.Library.TotalItems,
		},
	})
}

// handlePosterData serves GET /api/stats/poster_data.
func (s *Service) handlePosterData(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.resolveScopedUserID(w, r)
	if !ok {
		return
	}
	period := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("period")))
	now := s.now().UTC()

	var cutoff time.Time
	hasCutoff := false
	switch period {
	case "day":
		cutoff = now.AddDate(0, 0, -1)
		hasCutoff = true
	case "week":
		cutoff = now.AddDate(0, 0, -7)
		hasCutoff = true
	case "month":
		cutoff = now.AddDate(0, 0, -30)
		hasCutoff = true
	case "year":
		cutoff = now.AddDate(-1, 0, 0)
		hasCutoff = true
	default:
		// "all" or empty: no cutoff
	}

	ctx := r.Context()
	rows := s.fetchHistoryWindow(ctx, userID, 5000)

	// Calculate server-wide plays in the same period.
	serverPlays := 0
	if userID == "" {
		// Computed from filtered rows below.
	} else if s.playback != nil {
		since := cutoff
		if !hasCutoff {
			since = now.AddDate(-20, 0, 0)
		}
		if t, err := s.playback.GetPlaybackTotals(ctx, since); err == nil {
			serverPlays = t.PlayCount
		}
	}

	totalPlays := 0
	var totalDuration int64
	movieCount, epCount := 0, 0

	type itemAgg struct {
		name     string
		id       string
		count    int
		duration int64
	}
	aggMap := make(map[string]*itemAgg)
	dailyDur := make(map[string]int64)
	var lateNight *PosterLateNight
	lateNightRank := -1

	for _, row := range rows {
		ts, parsed := parseRecentDate(row.DateCreated)
		if hasCutoff && parsed && ts.Before(cutoff) {
			continue
		}
		totalPlays++
		dur := row.PlayDuration
		if dur < 0 {
			dur = 0
		}
		totalDuration += dur

		switch strings.ToLower(strings.TrimSpace(row.ItemType)) {
		case "movie":
			movieCount++
		case "episode", "series":
			epCount++
		}

		cleanName := cleanMediaTitle(row.ItemName)
		if cleanName == "" {
			cleanName = row.ItemID
		}
		if cleanName != "" {
			a, exists := aggMap[cleanName]
			if !exists {
				a = &itemAgg{name: cleanName, id: row.ItemID}
				aggMap[cleanName] = a
			}
			a.count++
			a.duration += dur
			if a.id == "" && row.ItemID != "" {
				a.id = row.ItemID
			}
		}

		if parsed {
			dayStr := ts.Format("2006-01-02")
			dailyDur[dayStr] += dur
			h := ts.Hour()
			if h >= 0 && h < 5 {
				// Prefer the deepest late-night hour (closest to 04:59 -> 00:00..04:59)
				score := h*60 + ts.Minute()
				if lateNight == nil || score > lateNightRank {
					lateNightRank = score
					lateNight = &PosterLateNight{
						Time: ts.Format("15:04"),
						Date: fmt.Sprintf("%02d月%02d日", ts.Month(), ts.Day()),
						Name: cleanName,
					}
				}
			}
		}
	}

	if userID == "" || serverPlays < totalPlays {
		serverPlays = totalPlays
	}

	// Build top_list (top 10)
	topList := make([]PosterTopItem, 0, len(aggMap))
	for _, a := range aggMap {
		topList = append(topList, PosterTopItem{
			ItemName: a.name,
			ItemID:   a.id,
			Count:    a.count,
			Duration: a.duration,
		})
	}
	sort.Slice(topList, func(i, j int) bool {
		if topList[i].Duration != topList[j].Duration {
			return topList[i].Duration > topList[j].Duration
		}
		if topList[i].Count != topList[j].Count {
			return topList[i].Count > topList[j].Count
		}
		return topList[i].ItemName < topList[j].ItemName
	})
	if len(topList) > 10 {
		topList = topList[:10]
	}
	// Playback rows may still carry pre-FBZ numeric item IDs. Resolve those to
	// current server IDs first, then map episodes to their series poster.
	posterIDs := make([]string, len(topList))
	legacyRows := make([]LegacyItemRow, 0, len(topList))
	for i := range topList {
		posterIDs[i] = strings.TrimSpace(topList[i].ItemID)
		if posterIDs[i] != "" && !isCurrentServerItemID(posterIDs[i]) {
			legacyRows = append(legacyRows, LegacyItemRow{
				ItemID:   posterIDs[i],
				ItemName: topList[i].ItemName,
				ItemType: "Episode",
			})
		}
	}
	if resolver, ok := s.emby.(LegacyItemResolver); ok && len(legacyRows) > 0 {
		if resolved, resolveErr := resolver.ResolveLegacyItems(ctx, legacyRows); resolveErr == nil {
			for i := range topList {
				if res, found := resolved[posterIDs[i]]; found && res.Mapped {
					if res.SeriesID != "" {
						posterIDs[i] = res.SeriesID
					} else if res.ItemID != "" {
						posterIDs[i] = res.ItemID
					}
				}
			}
		}
	}
	if resolver, ok := s.emby.(RecentPosterResolver); ok && len(posterIDs) > 0 {
		posters, resolveErr := resolver.ResolveRecentPosters(ctx, posterIDs)
		if resolveErr == nil {
			for i := range topList {
				posterID := posterIDs[i]
				if info, found := posters[posterID]; found && strings.TrimSpace(info.PosterItemID) != "" {
					posterID = info.PosterItemID
				}
				if posterID != "" {
					topList[i].PosterID = posterID
					topList[i].SmartPoster = "/api/proxy/smart_image?item_id=" + url.QueryEscape(posterID) + "&type=Primary"
				}
			}
		}
	}

	// Build daily_stats, binge_day, and streak_days
	days := make([]string, 0, len(dailyDur))
	for d := range dailyDur {
		days = append(days, d)
	}
	sort.Strings(days)

	dailyStats := make([]PosterDailyStat, 0, len(days))
	var bingeDay *PosterBingeDay
	var maxDayDur int64
	for _, d := range days {
		sec := dailyDur[d]
		hrs := round1(float64(sec) / 3600.0)
		dailyStats = append(dailyStats, PosterDailyStat{Date: d, Hours: hrs})
		if sec > maxDayDur {
			maxDayDur = sec
			label := d
			if dt, err := time.Parse("2006-01-02", d); err == nil {
				label = fmt.Sprintf("%02d月%02d日", dt.Month(), dt.Day())
			}
			bingeDay = &PosterBingeDay{
				Date:  label,
				Hours: hrs,
			}
		}
	}

	streakDays := computeLongestStreak(days)

	favType := "综合"
	if movieCount > epCount {
		favType = "电影"
	} else if epCount > movieCount {
		favType = "剧集"
	}

	payload := PosterDataPayload{
		Plays:        totalPlays,
		Hours:        round1(float64(totalDuration) / 3600.0),
		ServerPlays:  serverPlays,
		TopList:      topList,
		DailyStats:   dailyStats,
		FavoriteType: favType,
		StreakDays:   streakDays,
		MoodData: PosterMoodData{
			Genres:    []string{},
			BingeDay:  bingeDay,
			LateNight: lateNight,
		},
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data":   payload,
	})
}

func formatDurationCN(sec int64) string {
	if sec <= 0 {
		return "0分钟"
	}
	if sec < 60 {
		return fmt.Sprintf("%d秒", sec)
	}
	if sec < 3600 {
		return fmt.Sprintf("%d分钟", sec/60)
	}
	return fmt.Sprintf("%.1f小时", float64(sec)/3600.0)
}

func cleanMediaTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, " - "); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	s = strings.TrimSpace(seasonSuffixEnRe.ReplaceAllString(s, ""))
	s = strings.TrimSpace(seasonSuffixZhRe.ReplaceAllString(s, ""))
	return s
}

func computeLongestStreak(sortedDays []string) int {
	if len(sortedDays) == 0 {
		return 0
	}
	best := 1
	curr := 1
	prev, prevErr := time.Parse("2006-01-02", sortedDays[0])
	for i := 1; i < len(sortedDays); i++ {
		dt, err := time.Parse("2006-01-02", sortedDays[i])
		if err != nil {
			continue
		}
		if prevErr == nil && int(dt.Sub(prev).Hours()/24) == 1 {
			curr++
			if curr > best {
				best = curr
			}
		} else {
			curr = 1
		}
		prev = dt
		prevErr = nil
	}
	return best
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
