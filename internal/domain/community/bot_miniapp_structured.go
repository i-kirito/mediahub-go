package community

import (
	"context"
	"net/http"
	"strings"
	"time"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/gateway/emby"
)

type miniAppBindingInfo struct {
	EmbyUserID   string
	EmbyUsername string
	BoundAt      string
	TGUserID     string
	TGBound      bool
}

type miniAppServerLine struct {
	Name      string `json:"name"`
	URL       string `json:"url"`
	Status    string `json:"status"`
	LatencyMS int64  `json:"latency_ms"`
}

func (s *Service) resolveMiniAppBindingInfo(ctx context.Context, p *auth.Principal) miniAppBindingInfo {
	info := miniAppBindingInfo{}
	if p == nil {
		return info
	}
	info.EmbyUserID = strings.TrimSpace(p.UserID)
	info.EmbyUsername = strings.TrimSpace(p.Username)
	_, tgID, virtual := s.resolveMiniAppIdentity(ctx, p)
	info.TGUserID = tgID
	if virtual != nil {
		if v := strings.TrimSpace(virtual.EmbyUserID); v != "" {
			info.EmbyUserID = v
		}
		if v := strings.TrimSpace(virtual.EmbyUsername); v != "" {
			info.EmbyUsername = v
		}
		info.BoundAt = virtual.BoundAt
		return info
	}
	var real *TGBinding
	if b, _ := s.botFindBindingByEmbyUserID(ctx, p.UserID); b != nil {
		real = b
	} else if b, _ := s.botFindBindingByUsername(ctx, p.Username); b != nil {
		real = b
	}
	if real != nil {
		if v := strings.TrimSpace(real.EmbyUserID); v != "" {
			info.EmbyUserID = v
		}
		if v := strings.TrimSpace(real.EmbyUsername); v != "" {
			info.EmbyUsername = v
		}
		info.BoundAt = real.BoundAt
		if v := strings.TrimSpace(real.TGUserID); v != "" {
			info.TGUserID = v
			info.TGBound = true
		}
	}
	return info
}

func (s *Service) requireMiniAppAdmin(w http.ResponseWriter, r *http.Request) (*auth.Principal, bool) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return nil, false
	}
	if !p.IsAdmin() {
		writeErrorJSON(w, http.StatusForbidden, "forbidden", "administrator role required")
		return nil, false
	}
	return p, true
}

func miniAppExpiryStatus(expiry string, now time.Time) (daysLeft int, isExpired bool, status string) {
	daysLeft = -1
	status = "active"
	exp := parseBotDate(expiry)
	if exp.IsZero() {
		return daysLeft, false, status
	}
	if exp.Before(now) {
		return 0, true, "expired"
	}
	return int(exp.Sub(now).Hours() / 24), false, status
}

func probeMiniAppServerLine(ctx context.Context, rawURL string) (string, int64) {
	url := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if url == "" {
		return "offline", 0
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/System/Info/Public", nil)
	if err != nil {
		return "offline", 0
	}
	client := &http.Client{Timeout: 3 * time.Second}
	start := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return "offline", 0
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		return "online", latency
	}
	return "offline", latency
}

func miniAppHistoryItemJSON(it BotHistoryItem) map[string]any {
	return map[string]any{
		"item_name":     it.ItemName,
		"item_type":     it.ItemType,
		"client":        it.Client,
		"device":        it.Device,
		"date":          it.Date,
		"duration":      it.Duration,
		"duration_text": formatBotDuration(it.Duration),
		"plays":         it.Plays,
		"source":        it.Source,
	}
}

func (s *Service) handleMiniAppBotDashboard(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	cfg, _ := s.loadRawBotSettings(ctx)

	expiry := s.botUserExpiry(ctx, ident.EmbyUserID)
	if mediaExpiry, ok := s.botMediaServerExpiry(ctx, ident.EmbyUsername); ok {
		expiry = mediaExpiry
	}
	daysLeft, isExpired, status := miniAppExpiryStatus(expiry, s.nowFn().In(time.Local))

	watchedMovies, watchedEpisodes, _ := s.botWatchedCounts(ctx, ident.EmbyUsername)
	watchSeconds := int64(0)
	if mediaUID := s.botMediaServerUserID(ctx, ident.EmbyUsername); mediaUID != "" {
		watchSeconds = s.botWatchSeconds(ctx, mediaUID)
	}
	nowPlaying := s.botUserNowPlaying(ctx, ident.EmbyUsername)
	lastPlayed := ""
	totalPlays := 0
	if s.botAnalytics != nil {
		if items, total, err := s.botAnalytics.BotHistory(ctx, ident.EmbyUserID, ident.EmbyUsername, 1, 0); err == nil {
			totalPlays = total
			if len(items) > 0 {
				lastPlayed = items[0].ItemName
			}
		}
	}
	serverURL, _ := s.botMediaServerLink(cfg)

	libraryCounts := map[string]int{"movies": 0, "series": 0, "episodes": 0}
	if s.botEmby != nil && s.botEmby.Configured() {
		if counts, err := s.botEmby.GetItemCounts(ctx); err == nil && counts != nil {
			libraryCounts["movies"] = counts.MovieCount
			libraryCounts["series"] = counts.SeriesCount
			libraryCounts["episodes"] = counts.EpisodeCount
		}
	}

	bind115 := map[string]any{"bound": false, "exempt": false, "gate_state": ""}
	if s.store.hasSQL() {
		var bound, exempt int
		var gate string
		err := s.store.reader.QueryRowContext(ctx, `
			SELECT COALESCE(bound,0), COALESCE(exempt,0), COALESCE(gate_state,'')
			FROM cloud115_user_bindings WHERE user_id = ? OR lower(username) = lower(?) LIMIT 1`,
			ident.EmbyUserID, ident.EmbyUsername).Scan(&bound, &exempt, &gate)
		if err == nil {
			bind115["bound"] = bound != 0
			bind115["exempt"] = exempt != 0
			bind115["gate_state"] = gate
		}
	}

	probe := strings.TrimSpace(r.URL.Query().Get("probe")) == "1"
	rawLines := parseEmbyPublicLines(s.loadConfigFileMap())
	serverLines := make([]miniAppServerLine, 0, len(rawLines))
	if len(rawLines) == 0 {
		if probe && s.botEmby != nil && s.botEmby.Configured() {
			line := miniAppServerLine{Name: "FBZ 主服务", URL: serverURL, Status: "offline"}
			start := time.Now()
			if err := s.botEmby.Ping(ctx); err == nil {
				line.Status = "online"
				line.LatencyMS = time.Since(start).Milliseconds()
			}
			serverLines = append(serverLines, line)
		}
	} else {
		for _, raw := range rawLines {
			url := strings.TrimRight(strings.TrimSpace(raw["url"]), "/")
			line := miniAppServerLine{
				Name:   firstNonEmptyStr(raw["name"], url),
				URL:    url,
				Status: "unchecked",
			}
			if probe {
				line.Status, line.LatencyMS = probeMiniAppServerLine(ctx, url)
			}
			serverLines = append(serverLines, line)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"profile": map[string]any{
			"user_id":             ident.EmbyUserID,
			"username":            ident.EmbyUsername,
			"is_admin":            p.IsAdmin(),
			"bound_at":            ident.BoundAt,
			"tg_bound":            ident.TGBound,
			"status":              status,
			"is_expired":          isExpired,
			"expire_date":         expiry,
			"days_left":           daysLeft,
			"watched_movies":      watchedMovies,
			"watched_episodes":    watchedEpisodes,
			"watch_seconds":       watchSeconds,
			"watch_duration_text": formatBotDuration(watchSeconds),
			"now_playing":         nowPlaying,
			"last_played":         lastPlayed,
			"total_plays":         totalPlays,
			"server_url":          serverURL,
		},
		"library_counts": libraryCounts,
		"bind115":        bind115,
		"server_lines":   serverLines,
	})
}

func (s *Service) handleMiniAppBotHistory(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)

	page := parseIntQuery(r, "page", 1)
	if page < 1 {
		page = 1
	}
	limit := parseIntQuery(r, "limit", 10)
	if limit <= 0 {
		limit = 10
	}
	if limit > 30 {
		limit = 30
	}

	items := make([]map[string]any, 0)
	total := 0
	if s.botAnalytics != nil {
		if list, t, err := s.botAnalytics.BotHistory(ctx, ident.EmbyUserID, ident.EmbyUsername, limit, (page-1)*limit); err == nil {
			total = t
			for _, it := range list {
				items = append(items, miniAppHistoryItemJSON(it))
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"page":        page,
		"limit":       limit,
		"total":       total,
		"total_pages": calcTotalPages(total, limit),
		"items":       items,
	})
}

func (s *Service) handleMiniAppBotPassword(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if len(strings.TrimSpace(body.NewPassword)) < 8 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "新密码至少 8 位，请检查后重试。")
		return
	}
	if s.botEmby == nil || !s.botEmby.Configured() {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置。")
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	authRes, cleanupSession, err := authenticateForTokenUse(ctx, s.botEmby, s.botEmby.AuthenticateByName, ident.EmbyUsername, body.CurrentPassword)
	defer cleanupSession()
	if err != nil || authRes == nil || strings.TrimSpace(authRes.User.ID) == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "当前密码错误，请检查后重试。")
		return
	}
	if err := s.botEmby.SetUserPasswordWithToken(ctx, authRes.User.ID, body.CurrentPassword, body.NewPassword, authRes.AccessToken); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "password_update_failed", "修改密码失败，请稍后重试。")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "密码修改成功，已同步到 FBZ",
	})
}

func (s *Service) handleMiniAppBotRenew(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	code := strings.TrimSpace(body.Code)
	if code == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "续期码不能为空")
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	days, expireDate, err := s.redeemCodeAtomicCompat(ctx, code, ident.EmbyUserID, ident.EmbyUsername)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if exp, expErr := s.botUpdateUserExpiry(ctx, ident.EmbyUserID, days); expErr == nil && exp != "" {
		expireDate = exp
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"message":     "续期成功",
		"days":        days,
		"expire_date": expireDate,
	})
}

func (s *Service) handleMiniAppBotAdminPanel(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireMiniAppAdmin(w, r); !ok {
		return
	}
	ctx := r.Context()
	days := parseIntQuery(r, "days", 7)
	if days != 7 && days != 30 && days != 365 {
		days = 7
	}
	cfg, _ := s.loadRawBotSettings(ctx)

	health := map[string]any{
		"emby_ok":      false,
		"emby_version": "",
		"emby_name":    "",
		"db_ok":        s.store.Ping(ctx),
		"bot_enabled":  anyToBool(cfg["enable_bot"], false),
		"latency_ms":   int64(0),
	}
	if s.botEmby != nil && s.botEmby.Configured() {
		start := time.Now()
		pingErr := s.botEmby.Ping(ctx)
		health["latency_ms"] = time.Since(start).Milliseconds()
		if pingErr == nil {
			health["emby_ok"] = true
		}
		if info, err := s.botEmby.GetSystemInfo(ctx); err == nil && info != nil {
			health["emby_version"] = info.Version
			health["emby_name"] = info.ServerName
			health["emby_ok"] = true
		}
	}

	nowPlaying := make([]map[string]any, 0)
	if s.botEmby != nil && s.botEmby.Configured() {
		if sessions, err := s.botEmby.GetActiveSessions(ctx); err == nil {
			for _, it := range sessions {
				if it.NowPlayingItem == nil {
					continue
				}
				paused := false
				progress := 0
				if it.PlayState != nil {
					paused = it.PlayState.IsPaused
					if it.NowPlayingItem.RunTimeTicks > 0 {
						progress = int(it.PlayState.PositionTicks * 100 / it.NowPlayingItem.RunTimeTicks)
						if progress < 0 {
							progress = 0
						}
						if progress > 100 {
							progress = 100
						}
					}
				}
				nowPlaying = append(nowPlaying, map[string]any{
					"user_name":    it.UserName,
					"item_name":    it.NowPlayingItem.Name,
					"series_name":  it.NowPlayingItem.SeriesName,
					"client":       it.Client,
					"device_name":  it.DeviceName,
					"paused":       paused,
					"progress_pct": progress,
				})
			}
		}
	}

	latest := make([]map[string]any, 0)
	if s.botAnalytics != nil {
		if ov, err := s.botAnalytics.BotOverview(ctx); err == nil {
			for i, it := range ov.RecentAdded {
				if i >= 10 {
					break
				}
				latest = append(latest, map[string]any{
					"id":   it.ID,
					"name": it.Name,
					"type": it.Type,
					"year": it.Year,
					"date": it.Date,
				})
			}
		}
	}
	if len(latest) == 0 && s.botEmby != nil && s.botEmby.Configured() {
		if raw, err := s.botEmby.QueryItems(ctx, emby.ItemQueryOptions{
			IncludeTypes: []string{"Movie", "Series"},
			Recursive:    true,
			Limit:        10,
			SortBy:       "DateCreated",
			SortOrder:    "Descending",
			Fields:       "ProductionYear,DateCreated,Overview",
		}); err == nil {
			for i, it := range raw {
				if i >= 10 {
					break
				}
				latest = append(latest, map[string]any{
					"id":   it.ID,
					"name": it.Name,
					"type": it.Type,
					"year": it.ProductionYear,
					"date": it.DateCreated,
				})
			}
		}
	}

	recent := make([]map[string]any, 0)
	if s.botAnalytics != nil {
		if list, _, err := s.botAnalytics.BotHistory(ctx, "", "", 10, 0); err == nil {
			for _, it := range list {
				entry := miniAppHistoryItemJSON(it)
				entry["user_name"] = it.UserName
				recent = append(recent, entry)
			}
		}
	}

	calendar := make([]map[string]any, 0)
	if s.botCalendar != nil {
		if list, err := s.botCalendar.BotTodayCalendar(ctx); err == nil {
			for _, e := range list {
				calendar = append(calendar, map[string]any{
					"series_name":   e.SeriesName,
					"episode_title": e.EpisodeTitle,
					"air_date":      e.AirDate,
					"status":        e.Status,
					"season":        e.Season,
					"episode":       e.Episode,
				})
			}
		}
	}
	if len(calendar) == 0 && s.botEmby != nil && s.botEmby.Configured() {
		today := s.nowFn().In(time.Local).Format("2006-01-02")
		if raw, err := s.botEmby.QueryItems(ctx, emby.ItemQueryOptions{
			IncludeTypes:    []string{"Episode"},
			Recursive:       true,
			MinPremiereDate: today + "T00:00:00Z",
			MaxPremiereDate: today + "T23:59:59Z",
			Limit:           30,
			Fields:          "Overview,PremiereDate",
		}); err == nil {
			for i, it := range raw {
				if i >= 20 {
					break
				}
				calendar = append(calendar, map[string]any{
					"series_name":   firstNonEmptyStr(it.SeriesName, it.Name),
					"episode_title": it.Name,
					"air_date":      today,
					"status":        "",
					"season":        it.ParentIndexNumber,
					"episode":       it.IndexNumber,
				})
			}
		}
	}

	period := map[string]any{
		"days":                days,
		"total_plays":         0,
		"active_users":        0,
		"total_duration_text": formatBotDuration(0),
		"top_items":           []map[string]any{},
		"top_users":           []map[string]any{},
	}
	if s.botAnalytics != nil {
		totalPlays := 0
		var totalDuration int64
		if trend, err := s.botAnalytics.BotTrend(ctx, days); err == nil {
			for _, pt := range trend {
				totalPlays += pt.Plays
				totalDuration += pt.Duration
			}
		}
		topItems := make([]map[string]any, 0)
		if list, err := s.botAnalytics.BotTopItems(ctx, days, 8); err == nil {
			for _, it := range list {
				topItems = append(topItems, map[string]any{
					"name":          it.Name,
					"type":          it.Type,
					"plays":         it.Plays,
					"duration_text": formatBotDuration(it.Duration),
				})
			}
		}
		topUsers := make([]map[string]any, 0)
		if list, err := s.botAnalytics.BotTopUsers(ctx, days, 8); err == nil {
			for _, u := range list {
				topUsers = append(topUsers, map[string]any{
					"name":          u.Name,
					"plays":         u.Plays,
					"duration_text": formatBotDuration(u.Duration),
				})
			}
		}
		period["total_plays"] = totalPlays
		period["active_users"] = len(topUsers)
		period["total_duration_text"] = formatBotDuration(totalDuration)
		period["top_items"] = topItems
		period["top_users"] = topUsers
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "success",
		"health":      health,
		"now_playing": nowPlaying,
		"latest":      latest,
		"recent":      recent,
		"calendar":    calendar,
		"period":      period,
	})
}

func (s *Service) handleMiniAppBotAdminSearch(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireMiniAppAdmin(w, r); !ok {
		return
	}
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "q is required")
		return
	}
	ctx := r.Context()

	libraryItems := make([]map[string]any, 0)
	if s.botEmby != nil && s.botEmby.Configured() {
		if items, err := s.botEmby.QueryItems(ctx, emby.ItemQueryOptions{
			IncludeTypes: []string{"Movie", "Series"},
			Recursive:    true,
			Limit:        8,
			SearchTerm:   query,
			Fields:       "ProductionYear,ProviderIds,Overview",
		}); err == nil {
			for _, it := range items {
				libraryItems = append(libraryItems, map[string]any{
					"id":   it.ID,
					"name": it.Name,
					"type": it.Type,
					"year": it.ProductionYear,
				})
			}
		}
	}

	tmdbItems := make([]map[string]any, 0)
	if items, _, err := s.SearchMedia(ctx, query, "all", 1); err == nil {
		for i, it := range items {
			if i >= 8 {
				break
			}
			tmdbItems = append(tmdbItems, map[string]any{
				"tmdb_id":     it.TMDBID,
				"title":       it.Title,
				"year":        it.Year,
				"media_type":  it.MediaType,
				"in_library":  it.InLibrary,
				"requested":   it.Requested,
				"poster_path": it.PosterPath,
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "success",
		"query":         query,
		"library_items": libraryItems,
		"tmdb_items":    tmdbItems,
	})
}

func (s *Service) handleMiniAppBotAdminWhois(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireMiniAppAdmin(w, r); !ok {
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("username"))
	if name == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "username is required")
		return
	}
	ctx := r.Context()

	var embyUser *emby.User
	if s.botEmby != nil && s.botEmby.Configured() {
		if users, err := s.botUsers(ctx); err == nil {
			for i := range users {
				if strings.EqualFold(strings.TrimSpace(users[i].Name), name) {
					u := users[i]
					embyUser = &u
					break
				}
			}
		}
	}
	uid := ""
	uname := name
	if embyUser != nil {
		uid = embyUser.ID
		uname = embyUser.Name
	}
	if uid == "" {
		if id, resolved := s.botFindMediaUserByName(ctx, name); id != "" {
			uid = id
			uname = firstNonEmptyStr(resolved, name)
		}
	}
	if uid == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"status": "success",
			"found":  false,
			"user":   nil,
		})
		return
	}

	expiry := s.botUserExpiry(ctx, uid)
	if mediaExpiry, ok := s.botMediaServerExpiry(ctx, uname); ok {
		expiry = mediaExpiry
	}
	daysLeft, _, _ := miniAppExpiryStatus(expiry, s.nowFn().In(time.Local))

	tgBound := false
	tgDisplay := ""
	tgUsername := ""
	if b, _ := s.botFindBindingByEmbyUserID(ctx, uid); b != nil {
		tgBound = true
		tgDisplay = firstNonEmptyStr(b.TGDisplayName, b.TGUsername, b.TGUserID)
		tgUsername = b.TGUsername
	}

	watchedMovies, watchedEpisodes, _ := s.botWatchedCounts(ctx, uname)
	nowPlaying := s.botUserNowPlaying(ctx, uname)

	user := map[string]any{
		"id":               uid,
		"username":         uname,
		"is_admin":         embyUser != nil && embyUser.Policy.IsAdministrator,
		"is_disabled":      embyUser != nil && embyUser.Policy.IsDisabled,
		"last_login":       "",
		"last_activity":    "",
		"expire_date":      expiry,
		"days_left":        daysLeft,
		"points":           s.botUserPoints(ctx, uid),
		"tg_bound":         tgBound,
		"tg_display":       tgDisplay,
		"tg_username":      tgUsername,
		"watched_movies":   watchedMovies,
		"watched_episodes": watchedEpisodes,
		"now_playing":      nowPlaying,
	}
	if embyUser != nil {
		user["last_login"] = embyUser.LastLoginDate
		user["last_activity"] = embyUser.LastActivityDate
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"found":  true,
		"user":   user,
	})
}

func (s *Service) handleMiniAppBotAdminRestart(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireMiniAppAdmin(w, r); !ok {
		return
	}
	var body struct {
		Confirm bool `json:"confirm"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	if !body.Confirm {
		writeErrorJSON(w, http.StatusBadRequest, "confirm_required", "请确认是否重启媒体服务器")
		return
	}
	if s.botEmby == nil || !s.botEmby.Configured() {
		writeErrorJSON(w, http.StatusServiceUnavailable, "service_unavailable", "媒体服务器尚未配置。")
		return
	}
	if err := s.botEmby.RestartServer(r.Context()); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "restart_failed", "重启失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已发送重启指令，媒体服务器将在稍后恢复",
	})
}

// handleMiniAppBotLeaderboard serves period playback rankings (top items & top users)
// for any authenticated FBZ user (both regular members and admins).
func (s *Service) handleMiniAppBotLeaderboard(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	ident := s.resolveMiniAppBindingInfo(ctx, p)
	days := parseIntQuery(r, "days", 7)
	if days != 7 && days != 30 && days != 365 {
		days = 7
	}

	totalPlays := 0
	var totalDuration int64
	topItems := make([]map[string]any, 0)
	topUsers := make([]map[string]any, 0)

	if s.botAnalytics != nil {
		if trend, err := s.botAnalytics.BotTrend(ctx, days); err == nil {
			for _, pt := range trend {
				totalPlays += pt.Plays
				totalDuration += pt.Duration
			}
		}
		if list, err := s.botAnalytics.BotTopItems(ctx, days, 10); err == nil {
			maxPlays := 1
			if len(list) > 0 && list[0].Plays > 0 {
				maxPlays = list[0].Plays
			}
			for i, it := range list {
				ratio := it.Plays * 100 / maxPlays
				if ratio < 12 {
					ratio = 12
				}
				if ratio > 100 {
					ratio = 100
				}
				topItems = append(topItems, map[string]any{
					"rank":          i + 1,
					"name":          it.Name,
					"type":          it.Type,
					"plays":         it.Plays,
					"duration":      it.Duration,
					"duration_text": formatBotDuration(it.Duration),
					"ratio":         ratio,
				})
			}
		}
		if list, err := s.botAnalytics.BotTopUsers(ctx, days, 10); err == nil {
			maxPlays := 1
			if len(list) > 0 && list[0].Plays > 0 {
				maxPlays = list[0].Plays
			}
			for i, u := range list {
				ratio := u.Plays * 100 / maxPlays
				if ratio < 12 {
					ratio = 12
				}
				if ratio > 100 {
					ratio = 100
				}
				topUsers = append(topUsers, map[string]any{
					"rank":          i + 1,
					"name":          u.Name,
					"plays":         u.Plays,
					"duration":      u.Duration,
					"duration_text": formatBotDuration(u.Duration),
					"ratio":         ratio,
					"is_me":         strings.EqualFold(strings.TrimSpace(u.Name), strings.TrimSpace(ident.EmbyUsername)),
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":              "success",
		"days":                days,
		"total_plays":         totalPlays,
		"active_users":        len(topUsers),
		"total_duration_text": formatBotDuration(totalDuration),
		"top_items":           topItems,
		"top_users":           topUsers,
	})
}
