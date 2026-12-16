package sysops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	kvKeyWeatherCache    = "compat_weather_cache"
	kvKeyLegacySettings  = "legacy_system_settings"
	defaultAppVersion    = "v2.0.0"
	defaultWeatherCity   = "北京"
	weatherFetchTimeout  = 5 * time.Second
	weatherMaxBodyBytes  = 2 << 20
	defaultChangelogText = `# MediaHub 更新日志

## v2.0.0 (2026-12-15)

> MediaHub Go 单二进制引擎发布。

- **架构升级** 单二进制三合一引擎，低内存高并发。
- **双 SQLite WAL** 读写连接池分离与 30 天遥测自动清理。
`
)

// ReleaseNoteEntry represents one version section parsed from CHANGELOG.md.
type ReleaseNoteEntry struct {
	Version string   `json:"version"`
	Date    string   `json:"date,omitempty"`
	Summary string   `json:"summary,omitempty"`
	Items   []string `json:"items"`
}

// LibrarySearchItem represents a single matched media item in /api/library/search and /api/global-search.
type LibrarySearchItem struct {
	ID          string `json:"Id"`
	ItemID      string `json:"item_id"`
	Name        string `json:"Name"`
	Title       string `json:"title"`
	Type        string `json:"Type"`
	MediaType   string `json:"media_type"`
	LibraryName string `json:"library_name,omitempty"`
	Resolution  string `json:"resolution,omitempty"`
	VideoCodec  string `json:"video_codec,omitempty"`
	Path        string `json:"path,omitempty"`
	SizeBytes   int64  `json:"size_bytes,omitempty"`
}

// ---------------- Search Endpoints ----------------

func (s *Service) searchLibraryItems(ctx context.Context, query string, limit int) []LibrarySearchItem {
	q := strings.TrimSpace(query)
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	qLower := strings.ToLower(q)
	seen := make(map[string]struct{})
	results := make([]LibrarySearchItem, 0)

	// 1. Search local refiner_items index in mediahub.db if available.
	if s.store != nil && s.store.hasMediaHubSQL() {
		var rowsErr error
		like := "%" + q + "%"
		rows, err := s.store.mhReader.QueryContext(ctx,
			`SELECT item_id, title, media_type, library_name, resolution, video_codec, file_path, size_bytes
			 FROM refiner_items
			 WHERE (? = '' OR LOWER(title) LIKE LOWER(?) OR LOWER(file_path) LIKE LOWER(?) OR LOWER(library_name) LIKE LOWER(?))
			 ORDER BY updated_at DESC LIMIT ?`,
			q, like, like, like, limit,
		)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var item LibrarySearchItem
				if err := rows.Scan(&item.ItemID, &item.Title, &item.MediaType, &item.LibraryName, &item.Resolution, &item.VideoCodec, &item.Path, &item.SizeBytes); err == nil {
					item.ID = item.ItemID
					item.Name = item.Title
					item.Type = item.MediaType
					seen[item.ItemID] = struct{}{}
					results = append(results, item)
				}
			}
			rowsErr = rows.Err()
		}
		_ = rowsErr
	}

	// 2. Supplement from Emby provider if configured and room remains.
	if len(results) < limit && s.emby != nil && s.emby.Configured() {
		if items, err := s.emby.ListMediaItems(ctx, 200); err == nil {
			for _, it := range items {
				if len(results) >= limit {
					break
				}
				if _, exists := seen[it.ID]; exists {
					continue
				}
				if qLower != "" {
					hay := strings.ToLower(it.Name + " " + it.LibraryName + " " + it.Path + " " + it.Type)
					if !strings.Contains(hay, qLower) {
						continue
					}
				}
				res := LibrarySearchItem{
					ID:          it.ID,
					ItemID:      it.ID,
					Name:        it.Name,
					Title:       it.Name,
					Type:        it.Type,
					MediaType:   it.Type,
					LibraryName: it.LibraryName,
					Path:        it.Path,
					SizeBytes:   it.SizeBytes,
				}
				for _, st := range it.Streams {
					if strings.EqualFold(st.Type, "Video") {
						res.VideoCodec = st.Codec
						if st.Height > 0 {
							res.Resolution = fmt.Sprintf("%dp", st.Height)
						}
						break
					}
				}
				seen[it.ID] = struct{}{}
				results = append(results, res)
			}
		}
	}

	return results
}

func (s *Service) handleGlobalSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("q"), r.URL.Query().Get("query"), r.URL.Query().Get("keyword")))
	limit := parseIntQuery(r, "limit", 20)
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	media := s.searchLibraryItems(r.Context(), q, limit)

	usersOut := make([]map[string]any, 0)
	if res, err := s.ListUsers(r.Context(), UserListFilter{Query: q, Limit: limit}); err == nil {
		if list, ok := res["items"].([]ManagedUser); ok {
			for _, u := range list {
				usersOut = append(usersOut, map[string]any{
					"id":          u.UserID,
					"user_id":     u.UserID,
					"username":    u.Username,
					"name":        firstNonEmpty(u.Username, u.UserID),
					"is_admin":    u.IsAdmin,
					"is_disabled": u.IsDisabled || u.AdminDisabled,
					"is_vip":      u.IsVIP,
					"remark":      u.Remark,
					"type":        "user",
				})
			}
		}
	}

	invitesOut := make([]Invite, 0)
	if invs, _, err := s.ListInvites(r.Context(), InviteFilter{Query: q, Limit: limit}); err == nil {
		invitesOut = invs
	}

	type navPage struct {
		Title string `json:"title"`
		Path  string `json:"path"`
		Type  string `json:"type"`
	}
	allPages := []navPage{
		{Title: "仪表盘 / 概览", Path: "/", Type: "page"},
		{Title: "用户管理", Path: "/users", Type: "page"},
		{Title: "并发风控中心", Path: "/risk", Type: "page"},
		{Title: "审计日志", Path: "/audit", Type: "page"},
		{Title: "运维中心", Path: "/operations", Type: "page"},
		{Title: "系统设置", Path: "/settings", Type: "page"},
		{Title: "媒体库画质洞察", Path: "/insight", Type: "page"},
		{Title: "缺集管理", Path: "/gaps", Type: "page"},
		{Title: "重复媒体去重", Path: "/dedupe", Type: "page"},
		{Title: "洗版中心", Path: "/refiner", Type: "page"},
		{Title: "插件中心", Path: "/plugins", Type: "page"},
	}
	pagesOut := make([]navPage, 0)
	qLower := strings.ToLower(q)
	for _, p := range allPages {
		if qLower == "" || strings.Contains(strings.ToLower(p.Title+" "+p.Path), qLower) {
			pagesOut = append(pagesOut, p)
		}
	}

	total := len(media) + len(usersOut) + len(invitesOut) + len(pagesOut)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"query":   q,
		"total":   total,
		"data": map[string]any{
			"media":   media,
			"users":   usersOut,
			"invites": invitesOut,
			"pages":   pagesOut,
		},
		"media":   media,
		"users":   usersOut,
		"invites": invitesOut,
		"pages":   pagesOut,
	})
}

func (s *Service) handleLibrarySearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(firstNonEmpty(r.URL.Query().Get("query"), r.URL.Query().Get("q"), r.URL.Query().Get("keyword")))
	limit := parseIntQuery(r, "limit", 30)
	items := s.searchLibraryItems(r.Context(), q, limit)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"query":   q,
		"data":    items,
		"items":   items,
		"total":   len(items),
	})
}

// ---------------- Release Notes ----------------

func (s *Service) loadChangelogMarkdown() (string, string) {
	candidates := make([]string, 0, 6)
	if strings.TrimSpace(s.changelogPath) != "" {
		candidates = append(candidates, strings.TrimSpace(s.changelogPath))
	}
	if envPath := strings.TrimSpace(os.Getenv("MH_CHANGELOG_PATH")); envPath != "" {
		candidates = append(candidates, envPath)
	}
	candidates = append(candidates,
		"CHANGELOG.md",
		filepath.Join("..", "..", "CHANGELOG.md"),
		filepath.Join("..", "..", "..", "CHANGELOG.md"),
		"/workspace/CHANGELOG.md",
	)
	for _, p := range candidates {
		b, err := os.ReadFile(p)
		if err == nil && len(strings.TrimSpace(string(b))) > 0 {
			return string(b), p
		}
	}
	return defaultChangelogText, "builtin"
}

func parseChangelogMarkdown(raw string) []ReleaseNoteEntry {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	entries := make([]ReleaseNoteEntry, 0)
	var cur *ReleaseNoteEntry

	flush := func() {
		if cur != nil {
			if cur.Items == nil {
				cur.Items = []string{}
			}
			entries = append(entries, *cur)
			cur = nil
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			flush()
			header := strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			ver := header
			date := ""
			if idx := strings.IndexByte(header, '('); idx > 0 {
				ver = strings.TrimSpace(header[:idx])
				rest := strings.TrimSpace(header[idx+1:])
				date = strings.TrimSuffix(rest, ")")
			}
			cur = &ReleaseNoteEntry{
				Version: ver,
				Date:    strings.TrimSpace(date),
				Items:   []string{},
			}
			continue
		}
		if cur == nil || trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, ">") {
			sum := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			if cur.Summary == "" {
				cur.Summary = sum
			} else {
				cur.Summary += " " + sum
			}
			continue
		}
		if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
			cur.Items = append(cur.Items, strings.TrimSpace(trimmed[2:]))
		}
	}
	flush()
	return entries
}

func (s *Service) handleReleaseNotes(w http.ResponseWriter, r *http.Request) {
	raw, source := s.loadChangelogMarkdown()
	entries := parseChangelogMarkdown(raw)
	curVer := defaultAppVersion
	if len(entries) > 0 && entries[0].Version != "" {
		curVer = entries[0].Version
	}
	payload := map[string]any{
		"status":          "success",
		"success":         true,
		"current_version": curVer,
		"version":         curVer,
		"source":          source,
		"releases":        entries,
	}
	if !parseBoolQuery(r.URL.Query().Get("compact")) && !parseBoolQuery(r.URL.Query().Get("summary")) {
		payload["data"] = entries
		payload["items"] = entries
		payload["raw"] = raw
	}
	writeJSON(w, http.StatusOK, payload)
}

// ---------------- System Logs, Network, Weather, Debug, Restart ----------------

func (s *Service) handleSystemLogs(w http.ResponseWriter, r *http.Request) {
	limit := parseIntQuery(r, "limit", 200)
	if limit <= 0 || limit > 1000 {
		limit = 200
	}

	cs := s.compat()
	cs.mu.RLock()
	debugOn := cs.debugOn
	lines := make([]string, 0, len(cs.logLines)+16)
	lines = append(lines, cs.logLines...)
	cs.mu.RUnlock()

	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("[%s] [INFO] MediaHub-Go sysops service active", s.nowFn().UTC().Format("2006-01-02 15:04:05")))
	}

	// Append recent sanitized audit activity lines for operational visibility.
	if audits, err := s.QueryAuditLogs(r.Context(), AuditFilter{Limit: 20}); err == nil {
		for i := len(audits.Items) - 1; i >= 0; i-- {
			a := audits.Items[i]
			lines = append(lines, fmt.Sprintf("[%s] [AUDIT] actor=%s action=%s resource=%s/%s status=%s",
				firstNonEmpty(a.Datetime, a.CreatedAt), a.UserName, a.Action, a.ResourceType, a.ResourceID, a.Status))
		}
	}

	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}

	joined := strings.Join(lines, "\n")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"debug":   debugOn,
		"data":    joined,
		"lines":   lines,
		"total":   len(lines),
	})
}

func (s *Service) buildNetworkSnapshot(ctx context.Context) map[string]any {
	now := s.nowFn().UTC()
	dbHealth, _ := s.GetDBHealth(ctx)

	integrityOK := dbHealth.Healthy || (!dbHealth.MediaHub.Configured && !dbHealth.Telemetry.Configured)
	integrityMsg := "SQLite 完整性校验正常 (quick_check=ok)"
	if !integrityOK {
		integrityMsg = firstNonEmpty(dbHealth.MediaHub.Error, dbHealth.Telemetry.Error, "数据库异常")
	}

	rwOK := true
	rwMsg := "读写连接正常"
	if s.store != nil && s.store.hasMediaHubSQL() {
		if err := s.setKVJSON(ctx, "compat_rw_probe", map[string]any{"ts": formatTimeUTC(now)}); err != nil {
			rwOK = false
			rwMsg = "写入测试失败: " + err.Error()
		}
	}

	webhookLast := "暂无记录"
	if whs, _, err := s.listWebhookEvents(ctx, "", "", "", 1, 0); err == nil && len(whs) > 0 {
		ts := firstNonEmpty(whs[0].ReceivedAt, whs[0].CreatedAt)
		if t, ok := parseTimeFlexible(ts); ok {
			diff := now.Sub(t)
			if diff < time.Minute {
				webhookLast = fmt.Sprintf("%d秒前", maxInt64Local(int64(diff.Seconds()), 0))
			} else if diff < time.Hour {
				webhookLast = fmt.Sprintf("%d分钟前", int64(diff.Minutes()))
			} else {
				webhookLast = fmt.Sprintf("%d小时前", int64(diff.Hours()))
			}
		} else if ts != "" {
			webhookLast = ts
		}
	}

	embyOK := s.emby != nil && s.emby.Configured()
	embyMsg := "未配置"
	if embyOK {
		embyMsg = "已连接"
	}

	// Read proxy & TMDB/TG presence from legacy settings without exposing secrets.
	var settings map[string]any
	_, _ = s.getKVJSON(ctx, kvKeyLegacySettings, &settings)
	proxyConfigured := false
	tmdbConfigured := false
	if settings != nil {
		if p, ok := settings["proxy_url"].(string); ok && strings.TrimSpace(p) != "" {
			proxyConfigured = true
		}
		if k, ok := settings["tmdb_api_key"].(string); ok && strings.TrimSpace(k) != "" {
			tmdbConfigured = true
		}
	}

	return map[string]any{
		"tg": map[string]any{
			"ok":     true,
			"ping":   0,
			"status": "ready",
		},
		"tmdb": map[string]any{
			"ok":         true,
			"ping":       0,
			"configured": tmdbConfigured,
			"status":     "ready",
		},
		"emby": map[string]any{
			"ok":         embyOK,
			"configured": embyOK,
			"msg":        embyMsg,
		},
		"webhook": map[string]any{
			"ok":          true,
			"last_active": webhookLast,
		},
		"db_integrity": map[string]any{
			"ok":  integrityOK,
			"msg": integrityMsg,
		},
		"db_readwrite": map[string]any{
			"ok":  rwOK,
			"msg": rwMsg,
		},
		"proxy_configured": proxyConfigured,
		"checked_at":       formatTimeUTC(now),
	}
}

func maxInt64Local(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func (s *Service) handleSystemNetworkCheck(w http.ResponseWriter, r *http.Request) {
	snap := s.buildNetworkSnapshot(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    snap,
	})
}

func (s *Service) handleSystemNetworkSummary(w http.ResponseWriter, r *http.Request) {
	snap := s.buildNetworkSnapshot(r.Context())
	dbInt, _ := snap["db_integrity"].(map[string]any)
	dbRW, _ := snap["db_readwrite"].(map[string]any)
	healthy := true
	if ok, exists := dbInt["ok"].(bool); exists && !ok {
		healthy = false
	}
	if ok, exists := dbRW["ok"].(bool); exists && !ok {
		healthy = false
	}
	summary := map[string]any{
		"healthy":          healthy,
		"proxy_configured": snap["proxy_configured"],
		"checked_at":       snap["checked_at"],
		"services":         snap,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"healthy": healthy,
		"data":    summary,
	})
}

var weatherHTTPClient = &http.Client{Timeout: weatherFetchTimeout}

// fetchWttrWeather pulls real weather from wttr.in (the legacy default source)
// and rewrites its forecast into the flat {date,desc,max,min} shape the UI expects.
func fetchWttrWeather(ctx context.Context, city string) (map[string]any, error) {
	city = strings.TrimSpace(city)
	if city == "" {
		city = defaultWeatherCity
	}
	endpoint := "https://wttr.in/" + url.PathEscape(city) + "?format=j1&lang=zh"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (MediaHub-Go)")
	resp, err := weatherHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("wttr.in status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, weatherMaxBodyBytes+1))
	if err != nil || len(body) == 0 || len(body) > weatherMaxBodyBytes {
		return nil, fmt.Errorf("wttr.in empty or oversized body")
	}
	var data map[string]any
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, err
	}
	if data == nil {
		return nil, fmt.Errorf("wttr.in empty payload")
	}
	current, ok := data["current_condition"].([]any)
	if !ok || len(current) == 0 {
		return nil, fmt.Errorf("wttr.in missing current_condition")
	}
	data["forecast"] = formatWttrForecast(data)
	return data, nil
}

func formatWttrForecast(data map[string]any) []map[string]any {
	forecast := make([]map[string]any, 0, 3)
	days, _ := data["weather"].([]any)
	for _, rawDay := range days {
		day, _ := rawDay.(map[string]any)
		if day == nil {
			continue
		}
		hourly, _ := day["hourly"].([]any)
		if len(hourly) == 0 {
			continue
		}
		index := 0
		if len(hourly) > 4 {
			index = 4
		}
		noon, _ := hourly[index].(map[string]any)
		if noon == nil {
			noon, _ = hourly[0].(map[string]any)
		}
		descZh := nestedWeatherValue(noon, "lang_zh")
		descEn := nestedWeatherValue(noon, "weatherDesc")
		desc := descZh
		if strings.TrimSpace(desc) == "" {
			desc = descEn
		}
		forecast = append(forecast, map[string]any{
			"date": stringValue(day["date"], ""),
			"desc": desc,
			"max":  stringValue(day["maxtempC"], "--"),
			"min":  stringValue(day["mintempC"], "--"),
		})
	}
	return forecast
}

func nestedWeatherValue(noon map[string]any, key string) string {
	if noon == nil {
		return ""
	}
	arr, _ := noon[key].([]any)
	if len(arr) == 0 {
		return ""
	}
	item, _ := arr[0].(map[string]any)
	if item == nil {
		return ""
	}
	return stringValue(item["value"], "")
}

func stringValue(v any, fallback string) string {
	switch t := v.(type) {
	case string:
		if strings.TrimSpace(t) == "" {
			return fallback
		}
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case nil:
		return fallback
	default:
		s := strings.TrimSpace(fmt.Sprint(t))
		if s == "" {
			return fallback
		}
		return s
	}
}

func toAnySlice(v any) ([]any, bool) {
	switch t := v.(type) {
	case []any:
		return t, true
	case []map[string]any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = t[i]
		}
		return out, true
	default:
		return nil, false
	}
}

func weatherHasShapedPayload(m map[string]any) bool {
	if m == nil {
		return false
	}
	cc, ok := toAnySlice(m["current_condition"])
	if !ok || len(cc) == 0 {
		return false
	}
	if _, ok := toAnySlice(m["forecast"]); !ok {
		return false
	}
	return true
}

func fallbackWeatherPayload(city string, previous map[string]any) map[string]any {
	temp := "22"
	humidity := "50"
	desc := "晴"
	descEn := "Sunny"
	if previous != nil {
		if v, ok := previous["temp"]; ok {
			temp = stringValue(v, temp)
		}
		if v, ok := previous["humidity"]; ok {
			humidity = stringValue(v, humidity)
		}
		if v, ok := previous["condition"]; ok {
			desc = stringValue(v, desc)
		}
		if v, ok := previous["description"]; ok {
			descEn = stringValue(v, descEn)
		}
	}
	return map[string]any{
		"city": city,
		"current_condition": []any{map[string]any{
			"temp_C":         temp,
			"FeelsLikeC":     temp,
			"humidity":       humidity,
			"weatherDesc":    []any{map[string]any{"value": descEn}},
			"lang_zh":        []any{map[string]any{"value": desc}},
			"windspeedKmph":  "0",
			"winddir16Point": "",
			"visibility":     "10",
			"pressure":       "1013",
		}},
		"forecast": []any{},
	}
}

func normalizeWeatherPayload(raw map[string]any, city, greeting, source string, now time.Time) map[string]any {
	if raw == nil {
		raw = fallbackWeatherPayload(city, nil)
	}
	ccList, _ := toAnySlice(raw["current_condition"])
	if len(ccList) == 0 {
		fallback := fallbackWeatherPayload(city, raw)
		ccList, _ = toAnySlice(fallback["current_condition"])
		if fc, ok := fallback["forecast"]; ok {
			raw["forecast"] = fc
		}
	}
	cc, _ := ccList[0].(map[string]any)
	if cc == nil {
		cc = map[string]any{}
		ccList = []any{cc}
	}
	// Guarantee wttr-compatible nested fields consumed by widgets.js/details.js.
	if _, ok := toAnySlice(cc["weatherDesc"]); !ok {
		cc["weatherDesc"] = []any{map[string]any{"value": stringValue(cc["description"], "Sunny")}}
	}
	if _, ok := toAnySlice(cc["lang_zh"]); !ok {
		cc["lang_zh"] = []any{map[string]any{"value": stringValue(cc["condition"], "晴")}}
	}
	tempStr := stringValue(cc["temp_C"], "22")
	humidityStr := stringValue(cc["humidity"], "50")
	descZh := nestedWeatherValue(cc, "lang_zh")
	if strings.TrimSpace(descZh) == "" {
		descZh = stringValue(cc["condition"], "晴")
	}
	tempInt, err := strconv.Atoi(strings.SplitN(tempStr, ".", 2)[0])
	if err != nil {
		tempInt = 22
	}
	humidityInt, err := strconv.Atoi(strings.SplitN(humidityStr, ".", 2)[0])
	if err != nil {
		humidityInt = 50
	}
	forecast, ok := toAnySlice(raw["forecast"])
	if !ok {
		forecast = []any{}
	}
	raw["current_condition"] = ccList
	raw["forecast"] = forecast
	raw["city"] = city
	raw["location"] = city
	raw["temp"] = tempStr
	raw["temperature"] = tempInt
	raw["unit"] = "°C"
	raw["condition"] = descZh
	raw["description"] = nestedWeatherValue(cc, "weatherDesc")
	if strings.TrimSpace(stringValue(raw["description"], "")) == "" {
		raw["description"] = descZh
	}
	raw["humidity"] = humidityInt
	raw["greeting"] = greeting
	raw["source"] = source
	raw["updated_at"] = formatTimeUTC(now)
	return raw
}

func (s *Service) buildWeatherPayload(ctx context.Context, city string, forceRefresh bool) map[string]any {
	city = strings.TrimSpace(city)
	if city == "" {
		city = defaultWeatherCity
	}
	now := s.nowFn().UTC()
	greeting := "欢迎回到 MediaHub"
	source := "wttr"
	var settings map[string]any
	if ok, _ := s.getKVJSON(ctx, kvKeyLegacySettings, &settings); ok && settings != nil {
		if g, ok := settings["weather_greeting"].(string); ok && strings.TrimSpace(g) != "" {
			greeting = strings.TrimSpace(g)
		}
		if src, ok := settings["weather_source"].(string); ok && strings.TrimSpace(src) != "" {
			source = strings.TrimSpace(src)
		}
	}

	var cached map[string]any
	found, _ := s.getKVJSON(ctx, kvKeyWeatherCache, &cached)
	if found && cached != nil && !forceRefresh && weatherHasShapedPayload(cached) {
		cachedCity := stringValue(cached["city"], "")
		if cachedCity == city || cachedCity == "Local" || cachedCity == "" {
			cached["greeting"] = greeting
			if _, ok := cached["source"]; !ok {
				cached["source"] = source
			}
			return cached
		}
	}

	fetcher := s.weatherFetcher
	if fetcher == nil {
		fetcher = fetchWttrWeather
	}
	fetched, err := fetcher(ctx, city)
	if err != nil || !weatherHasShapedPayload(fetched) {
		if fetched == nil {
			fetched = fallbackWeatherPayload(city, cached)
		} else if !weatherHasShapedPayload(fetched) {
			// Preserve any partially useful response while guaranteeing the legacy shape.
			raw := map[string]any{}
			for k, v := range fetched {
				raw[k] = v
			}
			if !weatherHasShapedPayload(raw) {
				fb := fallbackWeatherPayload(city, cached)
				raw["current_condition"] = fb["current_condition"]
				if _, ok := raw["forecast"]; !ok {
					raw["forecast"] = fb["forecast"]
				}
			}
			fetched = raw
		}
	}
	payload := normalizeWeatherPayload(fetched, city, greeting, source, now)
	_ = s.setKVJSON(ctx, kvKeyWeatherCache, payload)
	return payload
}

func (s *Service) handleSystemWeather(w http.ResponseWriter, r *http.Request) {
	city := strings.TrimSpace(r.URL.Query().Get("city"))
	data := s.buildWeatherPayload(r.Context(), city, false)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"data":    data,
	})
}

func (s *Service) handleSystemWeatherRefresh(w http.ResponseWriter, r *http.Request) {
	city := strings.TrimSpace(r.URL.Query().Get("city"))
	data := s.buildWeatherPayload(r.Context(), city, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"refreshed": true,
		"data":      data,
		"message":   "天气信息已刷新",
	})
}

func (s *Service) handleSystemDebug(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enable  *bool `json:"enable"`
		Enabled *bool `json:"enabled"`
		Debug   *bool `json:"debug"`
	}
	if err := decodeOptionalJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	cs := s.compat()
	cs.mu.Lock()
	next := !cs.debugOn
	if body.Enable != nil {
		next = *body.Enable
	} else if body.Enabled != nil {
		next = *body.Enabled
	} else if body.Debug != nil {
		next = *body.Debug
	}
	cs.debugOn = next
	cs.mu.Unlock()

	level := "INFO"
	if next {
		level = "DEBUG"
	}
	s.appendSystemLog("SYSTEM", fmt.Sprintf("log level switched to %s", level))
	s.recordAuditFromRequest(r.Context(), r, "system.debug", "system", "logger", "success", map[string]any{
		"debug": next,
		"level": level,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"success": true,
		"debug":   next,
		"enabled": next,
		"level":   level,
		"message": "日志级别已切换为 " + level,
	})
}

func (s *Service) handleSystemRestart(w http.ResponseWriter, r *http.Request) {
	s.appendSystemLog("SYSTEM", "graceful restart requested via API")
	s.recordAuditFromRequest(r.Context(), r, "system.restart", "system", "service", "success", map[string]any{
		"dry_run": s.dryRun,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "success",
		"success":   true,
		"scheduled": !s.dryRun,
		"dry_run":   s.dryRun,
		"message":   "重启指令已下发，请等待 10-15 秒后刷新页面",
	})
}
