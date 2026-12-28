package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/analytics"
	"mediahub-go/internal/platform/playback"
)

const (
	fbzPlaybackCacheTTL   = 30 * time.Second
	fbzPlaybackMaxPages   = 25
	fbzPlaybackPageLimit  = 200
	fbzPlaybackMaxPairGap = 6 * time.Hour
	fbzPlaybackMaxDurSec  = 6 * 3600
	fbzTicksPerSecond     = int64(10_000_000)
)

var fbzEpisodeMarkerRe = regexp.MustCompile(`(?i)\bS\d{1,2}E\d{1,3}\b|第\s*\d+\s*集`)

// fbzActivityLogEntry mirrors one row returned by FBZ GET /api/admin/activity-logs.
type fbzActivityLogEntry struct {
	ID           string                 `json:"id"`
	SeqID        int64                  `json:"seqId"`
	UserID       string                 `json:"userId"`
	Username     string                 `json:"username"`
	Action       string                 `json:"action"`
	Category     string                 `json:"category"`
	ResourceType string                 `json:"resourceType"`
	ResourceID   string                 `json:"resourceId"`
	ResourceName string                 `json:"resourceName"`
	RemoteAddr   string                 `json:"remoteAddr"`
	UserAgent    string                 `json:"userAgent"`
	Details      fbzActivityLogDetails  `json:"details"`
	CreatedAt    string                 `json:"createdAt"`
}

type fbzActivityLogDetails struct {
	ClientName    string `json:"clientName"`
	DeviceName    string `json:"deviceName"`
	DeviceID      string `json:"deviceId"`
	PlayMethod    string `json:"playMethod"`
	PositionTicks int64  `json:"positionTicks"`
}

// FBZPlaybackSource fetches live playback activity events from FBZ's
// /api/admin/activity-logs?category=playback endpoint and synthesizes them into
// normalized PlaybackHistoryItem rows (pairing playback.started / playback.stopped
// events so durations and device/client metadata match legacy PlaybackActivity).
type fbzFetchCall struct {
	done    chan struct{}
	records []analytics.PlaybackHistoryItem
	err     error
}

type FBZPlaybackSource struct {
	baseURL string
	token   string
	client  *http.Client
	nowFn   func() time.Time

	mu        sync.Mutex
	cached    []analytics.PlaybackHistoryItem
	fetchedAt time.Time
	inFlight  *fbzFetchCall
}

// NewFBZPlaybackSource builds an FBZ activity-log playback reader.
func NewFBZPlaybackSource(baseURL, token string) *FBZPlaybackSource {
	return &FBZPlaybackSource{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		token:   strings.TrimSpace(token),
		client:  &http.Client{Timeout: 10 * time.Second},
		nowFn:   time.Now,
	}
}

func (f *FBZPlaybackSource) configured() bool {
	return f != nil && f.baseURL != "" && f.token != ""
}

// Records returns cached FBZ playback sessions ordered newest-first.
// Concurrent callers share one in-flight upstream fetch to avoid stampedes.
func (f *FBZPlaybackSource) Records(ctx context.Context) ([]analytics.PlaybackHistoryItem, error) {
	if !f.configured() {
		return nil, nil
	}
	now := f.nowFn()
	f.mu.Lock()
	if f.cached != nil && now.Sub(f.fetchedAt) < fbzPlaybackCacheTTL {
		out := make([]analytics.PlaybackHistoryItem, len(f.cached))
		copy(out, f.cached)
		f.mu.Unlock()
		return out, nil
	}
	if call := f.inFlight; call != nil {
		f.mu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return nil, call.err
			}
			out := make([]analytics.PlaybackHistoryItem, len(call.records))
			copy(out, call.records)
			return out, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &fbzFetchCall{done: make(chan struct{})}
	f.inFlight = call
	f.mu.Unlock()

	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	rawEvents, err := f.fetchAllEvents(fetchCtx)
	cancel()

	if err != nil {
		f.mu.Lock()
		f.inFlight = nil
		if len(f.cached) > 0 {
			out := make([]analytics.PlaybackHistoryItem, len(f.cached))
			copy(out, f.cached)
			call.records = out
			close(call.done)
			f.mu.Unlock()
			return out, nil
		}
		call.err = err
		close(call.done)
		f.mu.Unlock()
		return nil, err
	}

	records := synthesizeFBZPlaybackSessions(rawEvents, f.nowFn().Location())
	f.mu.Lock()
	f.cached = records
	f.fetchedAt = f.nowFn()
	f.inFlight = nil
	call.records = records
	close(call.done)
	out := make([]analytics.PlaybackHistoryItem, len(records))
	copy(out, records)
	f.mu.Unlock()
	return out, nil
}

func (f *FBZPlaybackSource) fetchAllEvents(ctx context.Context) ([]fbzActivityLogEntry, error) {
	all := make([]fbzActivityLogEntry, 0, fbzPlaybackPageLimit)
	cursor := ""
	seenCursor := make(map[string]struct{})

	for page := 0; page < fbzPlaybackMaxPages; page++ {
		q := url.Values{}
		q.Set("category", "playback")
		q.Set("limit", fmt.Sprintf("%d", fbzPlaybackPageLimit))
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		reqURL := f.baseURL + "/api/admin/activity-logs?" + q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", mediaHubUserAgent)
		req.Header.Set("X-Emby-Token", f.token)

		resp, err := f.client.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		hasMore := strings.EqualFold(strings.TrimSpace(resp.Header.Get("X-Fbz-Has-More")), "true")
		nextCursor := strings.TrimSpace(resp.Header.Get("X-Fbz-Next-Cursor"))
		_ = resp.Body.Close()

		if readErr != nil {
			return nil, readErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("fbz activity-logs: status %d", resp.StatusCode)
		}

		var batch []fbzActivityLogEntry
		if err := json.Unmarshal(body, &batch); err != nil {
			return nil, fmt.Errorf("fbz activity-logs: decode: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		all = append(all, batch...)
		if !hasMore || nextCursor == "" {
			break
		}
		if _, dup := seenCursor[nextCursor]; dup {
			break
		}
		seenCursor[nextCursor] = struct{}{}
		cursor = nextCursor
	}
	return all, nil
}

// synthesizeFBZPlaybackSessions pairs FBZ playback.started and playback.stopped
// events chronologically into single playback session rows sorted newest-first.
func synthesizeFBZPlaybackSessions(events []fbzActivityLogEntry, loc *time.Location) []analytics.PlaybackHistoryItem {
	if len(events) == 0 {
		return nil
	}
	if loc == nil {
		loc = time.Local
	}

	type parsedEvent struct {
		entry fbzActivityLogEntry
		ts    time.Time
	}
	parsed := make([]parsedEvent, 0, len(events))
	for _, ev := range events {
		act := strings.ToLower(strings.TrimSpace(ev.Action))
		if act != "playback.started" && act != "playback.stopped" {
			continue
		}
		ts, ok := parseFBZTimestamp(ev.CreatedAt)
		if !ok {
			continue
		}
		parsed = append(parsed, parsedEvent{entry: ev, ts: ts})
	}
	// Sort oldest -> newest so started pairs cleanly with its subsequent stopped.
	sort.Slice(parsed, func(i, j int) bool {
		if !parsed[i].ts.Equal(parsed[j].ts) {
			return parsed[i].ts.Before(parsed[j].ts)
		}
		return parsed[i].entry.SeqID < parsed[j].entry.SeqID
	})

	type sessionKey struct {
		userID     string
		resourceID string
		deviceID   string
	}
	type openStart struct {
		ev parsedEvent
	}
	open := make(map[sessionKey]openStart)
	type builtRow struct {
		ts   time.Time
		seq  int64
		item analytics.PlaybackHistoryItem
	}
	built := make([]builtRow, 0, len(parsed))

	makeItem := func(ev fbzActivityLogEntry, ts time.Time, durSec int64) analytics.PlaybackHistoryItem {
		if durSec < 0 {
			durSec = 0
		}
		if durSec > fbzPlaybackMaxDurSec {
			durSec = fbzPlaybackMaxDurSec
		}
		client := fbzClientName(ev)
		device := fbzDeviceName(ev, client)
		itemName := normalizeFBZResourceName(ev.ResourceName)
		itemType := inferFBZItemType(ev.ResourceName, ev.ResourceType, client)
		remote := strings.TrimSpace(ev.RemoteAddr)
		if remote == "127.0.0.1" || remote == "::1" {
			remote = ""
		}
		rowID := -ev.SeqID
		if rowID >= 0 {
			rowID = -1
		}
		return analytics.PlaybackHistoryItem{
			ID:             rowID,
			DateCreated:    ts.In(loc).Format("2006-01-02 15:04:05"),
			UserID:         strings.TrimSpace(ev.UserID),
			UserName:       strings.TrimSpace(ev.Username),
			ItemID:         strings.TrimSpace(ev.ResourceID),
			ItemName:       itemName,
			ItemType:       itemType,
			Client:         client,
			DeviceName:     device,
			PlaybackMethod: strings.TrimSpace(ev.Details.PlayMethod),
			PlayDuration:   durSec,
			RemoteEndPoint: remote,
		}
	}

	for _, pe := range parsed {
		ev := pe.entry
		act := strings.ToLower(strings.TrimSpace(ev.Action))
		key := sessionKey{
			userID:     strings.TrimSpace(ev.UserID),
			resourceID: strings.TrimSpace(ev.ResourceID),
			deviceID:   strings.TrimSpace(ev.Details.DeviceID),
		}
		if act == "playback.started" {
			// If a previous started event for the same user+item+device never
			// logged a stopped event, flush it as a standalone record.
			if prev, exists := open[key]; exists {
				built = append(built, builtRow{
					ts:   prev.ev.ts,
					seq:  prev.ev.entry.SeqID,
					item: makeItem(prev.ev.entry, prev.ev.ts, 0),
				})
			}
			open[key] = openStart{ev: pe}
			continue
		}

		// playback.stopped
		if prev, exists := open[key]; exists && pe.ts.Sub(prev.ev.ts) <= fbzPlaybackMaxPairGap {
			delete(open, key)
			wallSec := int64(pe.ts.Sub(prev.ev.ts).Seconds())
			tickSec := (ev.Details.PositionTicks - prev.ev.entry.Details.PositionTicks) / fbzTicksPerSecond
			dur := wallSec
			if tickSec > 0 && (dur <= 0 || tickSec < dur) {
				// Prefer actual playback progress when wall-clock time includes long pauses.
				if wallSec > tickSec+60 {
					dur = tickSec
				}
			}
			if dur < 0 {
				dur = 0
			}
			// Prefer the stop event timestamp so the newest activity reflects completion time,
			// while keeping richer metadata from either event.
			merged := ev
			if strings.TrimSpace(merged.Details.ClientName) == "" {
				merged.Details.ClientName = prev.ev.entry.Details.ClientName
			}
			if strings.TrimSpace(merged.UserAgent) == "" {
				merged.UserAgent = prev.ev.entry.UserAgent
			}
			if strings.TrimSpace(merged.RemoteAddr) == "" {
				merged.RemoteAddr = prev.ev.entry.RemoteAddr
			}
			built = append(built, builtRow{
				ts:   pe.ts,
				seq:  ev.SeqID,
				item: makeItem(merged, pe.ts, dur),
			})
			continue
		}

		// Orphan stop event (no matching start in fetched window): estimate from positionTicks if bounded.
		var estDur int64
		if ev.Details.PositionTicks > 0 {
			estDur = ev.Details.PositionTicks / fbzTicksPerSecond
			if estDur > fbzPlaybackMaxDurSec {
				estDur = 0
			}
		}
		built = append(built, builtRow{
			ts:   pe.ts,
			seq:  ev.SeqID,
			item: makeItem(ev, pe.ts, estDur),
		})
	}

	// Flush remaining open starts (currently playing or closed without stop event).
	for _, st := range open {
		built = append(built, builtRow{
			ts:   st.ev.ts,
			seq:  st.ev.entry.SeqID,
			item: makeItem(st.ev.entry, st.ev.ts, 0),
		})
	}

	// Sort newest-first.
	sort.Slice(built, func(i, j int) bool {
		if !built[i].ts.Equal(built[j].ts) {
			return built[i].ts.After(built[j].ts)
		}
		return built[i].seq > built[j].seq
	})

	out := make([]analytics.PlaybackHistoryItem, len(built))
	for i := range built {
		out[i] = built[i].item
	}
	return out
}

func parseFBZTimestamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999-07",
		"2006-01-02 15:04:05",
	} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func fbzClientName(ev fbzActivityLogEntry) string {
	if c := strings.TrimSpace(ev.Details.ClientName); c != "" {
		return c
	}
	ua := strings.TrimSpace(ev.UserAgent)
	if ua == "" {
		return "FBZ"
	}
	if slash := strings.IndexByte(ua, '/'); slash > 0 {
		return strings.TrimSpace(ua[:slash])
	}
	if space := strings.IndexByte(ua, ' '); space > 0 {
		return strings.TrimSpace(ua[:space])
	}
	return ua
}

func fbzDeviceName(ev fbzActivityLogEntry, client string) string {
	if d := strings.TrimSpace(ev.Details.DeviceName); d != "" {
		return d
	}
	ua := strings.ToLower(strings.TrimSpace(ev.UserAgent))
	switch {
	case strings.Contains(ua, "iphone"):
		return "iPhone"
	case strings.Contains(ua, "ipad"):
		return "iPad"
	case strings.Contains(ua, "apple tv") || strings.Contains(ua, "tvos"):
		return "Apple TV"
	case strings.Contains(ua, "android"):
		return "Android"
	case strings.Contains(ua, "windows"):
		return "Windows"
	case strings.Contains(ua, "macintosh") || strings.Contains(ua, "mac os") || strings.Contains(ua, "macos"):
		return "macOS"
	case strings.Contains(ua, "ios") || strings.Contains(strings.ToLower(client), "ios"):
		return "iOS"
	case strings.Contains(ua, "linux"):
		return "Linux"
	}
	if client != "" {
		return client
	}
	return "Unknown"
}

func normalizeFBZResourceName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Convert FBZ display format "沧元图 S01E95 · 来了…来了！" into the conventional
	// "沧元图 - S01E95 - 来了…来了！" so existing cleanMediaTitle / smartTitleKey
	// helpers extract "沧元图" cleanly for TopFav, ranking, and poster fallback.
	if loc := fbzEpisodeMarkerRe.FindStringIndex(s); loc != nil && loc[0] > 0 {
		series := strings.TrimSpace(strings.TrimRight(s[:loc[0]], "-· "))
		rest := strings.TrimSpace(s[loc[0]:])
		rest = strings.Replace(rest, " · ", " - ", 1)
		if series != "" {
			return series + " - " + rest
		}
	}
	return strings.ReplaceAll(s, " · ", " - ")
}

func inferFBZItemType(resourceName, resourceType, client string) string {
	if fbzEpisodeMarkerRe.MatchString(resourceName) {
		return "Episode"
	}
	lc := strings.ToLower(client)
	if strings.Contains(lc, "music") || strings.Contains(lc, "audio") {
		return "Audio"
	}
	switch strings.ToLower(strings.TrimSpace(resourceType)) {
	case "episode", "series":
		return "Episode"
	case "audio", "track":
		return "Audio"
	}
	return "Movie"
}

// attachFBZSource enables live FBZ activity-log merging on PlaybackAnalyticsAdapter.
func (a *PlaybackAnalyticsAdapter) SetFBZPlaybackSource(src *FBZPlaybackSource) {
	if a == nil {
		return
	}
	a.fbz = src
}

// SetUserNameLookup provides a UUID/EmbyID -> displayName lookup so user-scoped
// queries match both FBZ UUID rows and legacy Emby 32-hex rows for the same user.
func (a *PlaybackAnalyticsAdapter) SetUserNameLookup(fn func(context.Context, string) string) {
	if a == nil {
		return
	}
	a.userNameLookup = fn
}

func (a *PlaybackAnalyticsAdapter) fbzRecords(ctx context.Context) []analytics.PlaybackHistoryItem {
	if a == nil || a.fbz == nil || !a.fbz.configured() {
		return nil
	}
	recs, err := a.fbz.Records(ctx)
	if err != nil {
		return nil
	}
	return recs
}

func parseHistoryTimestamp(raw string, loc *time.Location) (time.Time, bool) {
	if loc == nil {
		loc = time.Local
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
	} {
		if strings.Contains(layout, "Z") || strings.Contains(layout, "-07") {
			if ts, err := time.Parse(layout, s); err == nil {
				return ts.In(loc), true
			}
		} else {
			if ts, err := time.ParseInLocation(layout, s, loc); err == nil {
				return ts, true
			}
		}
	}
	return time.Time{}, false
}

func (a *PlaybackAnalyticsAdapter) matchesUserFilter(row analytics.PlaybackHistoryItem, filterUserID, origUserID, filterUserName string) bool {
	if filterUserID == "" && origUserID == "" {
		return true
	}
	rowUID := strings.TrimSpace(row.UserID)
	if filterUserID != "" && strings.EqualFold(rowUID, filterUserID) {
		return true
	}
	if origUserID != "" && strings.EqualFold(rowUID, origUserID) {
		return true
	}
	if filterUserName != "" && strings.EqualFold(strings.TrimSpace(row.UserName), filterUserName) {
		return true
	}
	return false
}

func (a *PlaybackAnalyticsAdapter) resolveFilterUserName(ctx context.Context, userID, origUserID string) string {
	if a == nil || a.userNameLookup == nil {
		return ""
	}
	if uid := strings.TrimSpace(userID); uid != "" {
		if name := strings.TrimSpace(a.userNameLookup(ctx, uid)); name != "" {
			return name
		}
	}
	if orig := strings.TrimSpace(origUserID); orig != "" && !strings.EqualFold(orig, strings.TrimSpace(userID)) {
		if name := strings.TrimSpace(a.userNameLookup(ctx, orig)); name != "" {
			return name
		}
	}
	return ""
}

func (a *PlaybackAnalyticsAdapter) mergedRecentHistory(ctx context.Context, limit, offset int, userID, search string) ([]analytics.PlaybackHistoryItem, int, bool, error) {
	fbzRows := a.fbzRecords(ctx)
	if len(fbzRows) == 0 {
		return nil, 0, false, nil
	}

	uid := strings.TrimSpace(userID)
	origUID := analytics.OriginalPlaybackUserID(ctx)
	uname := a.resolveFilterUserName(ctx, uid, origUID)
	q := strings.ToLower(strings.TrimSpace(search))

	filterFBZ := make([]analytics.PlaybackHistoryItem, 0, len(fbzRows))
	for _, row := range fbzRows {
		if !a.matchesUserFilter(row, uid, origUID, uname) {
			continue
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(row.ItemName), q) &&
			!strings.Contains(strings.ToLower(row.UserName), q) &&
			!strings.Contains(strings.ToLower(row.Client), q) &&
			!strings.Contains(strings.ToLower(row.DeviceName), q) {
			continue
		}
		filterFBZ = append(filterFBZ, row)
	}

	// Fetch legacy SQLite rows when available so historical pre-FBZ rows remain accessible after FBZ rows.
	var legacyRows []analytics.PlaybackHistoryItem
	legacyTotal := 0
	if a.reader != nil {
		if q == "" {
			if offset >= len(filterFBZ) && offset+limit > 5000 {
				legacyOffset := offset - len(filterFBZ)
				if raw, err := a.reader.GetRecentActivity(ctx, limit, legacyOffset, uid); err == nil {
					page := convertActivityRecords(raw, legacyOffset)
					legacyTotal = legacyOffset + len(page)
					if uid == "" {
						if sum, sErr := a.reader.GetSummary(ctx, 0); sErr == nil && int(sum.TotalPlays) > legacyTotal {
							legacyTotal = int(sum.TotalPlays)
						}
					}
					return page, len(filterFBZ) + legacyTotal, true, nil
				}
			}
			fetchCap := offset + limit
			if fetchCap < 500 {
				fetchCap = 500
			}
			if fetchCap > 5000 {
				fetchCap = 5000
			}
			if raw, err := a.reader.GetRecentActivity(ctx, fetchCap, 0, uid); err == nil {
				legacyRows = convertActivityRecords(raw, 0)
				legacyTotal = len(legacyRows)
				if uid == "" {
					if sum, sErr := a.reader.GetSummary(ctx, 0); sErr == nil && int(sum.TotalPlays) > legacyTotal {
						legacyTotal = int(sum.TotalPlays)
					}
				}
			}
		} else {
			if raw, err := a.reader.GetRecentActivity(ctx, 2000, 0, uid); err == nil {
				for _, r := range raw {
					if strings.Contains(strings.ToLower(r.ItemName), q) ||
						strings.Contains(strings.ToLower(r.UserName), q) ||
						strings.Contains(strings.ToLower(r.ClientName), q) ||
						strings.Contains(strings.ToLower(r.DeviceName), q) {
						legacyRows = append(legacyRows, convertActivityRecords([]playback.ActivityRecord{r}, 0)...)
					}
				}
				legacyTotal = len(legacyRows)
			}
		}
	}

	// Merge newest-first by timestamp (FBZ rows are already sorted newest-first, legacy rows too).
	loc := a.nowFn().Location()
	merged := make([]analytics.PlaybackHistoryItem, 0, len(filterFBZ)+len(legacyRows))
	i, j := 0, 0
	for i < len(filterFBZ) && j < len(legacyRows) {
		ti, _ := parseHistoryTimestamp(filterFBZ[i].DateCreated, loc)
		tj, _ := parseHistoryTimestamp(legacyRows[j].DateCreated, loc)
		if !ti.Before(tj) {
			merged = append(merged, filterFBZ[i])
			i++
		} else {
			merged = append(merged, legacyRows[j])
			j++
		}
	}
	merged = append(merged, filterFBZ[i:]...)
	merged = append(merged, legacyRows[j:]...)

	total := len(filterFBZ) + legacyTotal
	if len(merged) > total {
		total = len(merged)
	}
	if offset >= len(merged) {
		return []analytics.PlaybackHistoryItem{}, total, true, nil
	}
	end := offset + limit
	if end > len(merged) {
		end = len(merged)
	}
	page := make([]analytics.PlaybackHistoryItem, end-offset)
	copy(page, merged[offset:end])
	return page, total, true, nil
}

func (a *PlaybackAnalyticsAdapter) mergeTopUsers(snapshotUsers []playback.TopUserStat, fbzRows []analytics.PlaybackHistoryItem, days int) []analytics.TopUserStat {
	now := time.Now().UTC()
	if a != nil && a.nowFn != nil {
		now = a.nowFn()
	}
	loc := now.Location()
	cutoff := time.Time{}
	if days > 0 && days < 365 {
		cutoff = now.In(loc).AddDate(0, 0, -days)
	}

	merged := make(map[string]*analytics.TopUserStat, len(snapshotUsers))
	for _, u := range snapshotUsers {
		uid := strings.TrimSpace(u.UserID)
		key := strings.ToLower(uid)
		dur := u.TotalDurationSeconds
		if dur < 0 {
			dur = 0
		}
		uname := strings.TrimSpace(u.UserName)
		lastAt := strings.TrimSpace(u.LastPlayedAt)
		if cur, ok := merged[key]; ok {
			cur.PlayCount += int(u.PlayCount)
			cur.DurationSeconds += dur
			if strings.TrimSpace(cur.UserName) == "" && uname != "" {
				cur.UserName = uname
			}
			cur.LastPlayedAt = newerPlayedAt(cur.LastPlayedAt, lastAt, loc)
		} else {
			merged[key] = &analytics.TopUserStat{
				UserID:          uid,
				UserName:        uname,
				PlayCount:       int(u.PlayCount),
				DurationSeconds: dur,
				LastPlayedAt:    lastAt,
			}
		}
	}

	for _, row := range fbzRows {
		uid := strings.TrimSpace(row.UserID)
		if uid == "" {
			continue
		}
		if !cutoff.IsZero() {
			ts, ok := parseHistoryTimestamp(row.DateCreated, loc)
			if !ok || ts.Before(cutoff) {
				continue
			}
		}
		key := strings.ToLower(uid)
		dur := row.PlayDuration
		if dur < 0 {
			dur = 0
		}
		uname := strings.TrimSpace(row.UserName)
		tsStr := strings.TrimSpace(row.DateCreated)
		if cur, ok := merged[key]; ok {
			cur.PlayCount++
			cur.DurationSeconds += dur
			curName := strings.TrimSpace(cur.UserName)
			if uname != "" && (curName == "" || (strings.EqualFold(curName, cur.UserID) && !strings.EqualFold(uname, uid))) {
				cur.UserName = uname
			}
			cur.LastPlayedAt = newerPlayedAt(cur.LastPlayedAt, tsStr, loc)
		} else {
			merged[key] = &analytics.TopUserStat{
				UserID:          uid,
				UserName:        uname,
				PlayCount:       1,
				DurationSeconds: dur,
				LastPlayedAt:    tsStr,
			}
		}
	}

	out := make([]analytics.TopUserStat, 0, len(merged))
	for _, u := range merged {
		u.DurationHours = roundHours2(u.DurationSeconds)
		out = append(out, *u)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DurationSeconds != out[j].DurationSeconds {
			return out[i].DurationSeconds > out[j].DurationSeconds
		}
		if out[i].PlayCount != out[j].PlayCount {
			return out[i].PlayCount > out[j].PlayCount
		}
		if out[i].UserName != out[j].UserName {
			return out[i].UserName < out[j].UserName
		}
		return out[i].UserID < out[j].UserID
	})
	return out
}

func newerPlayedAt(a, b string, loc *time.Location) string {
	sa := strings.TrimSpace(a)
	sb := strings.TrimSpace(b)
	if sa == "" {
		return sb
	}
	if sb == "" {
		return sa
	}
	ta, okA := parseHistoryTimestamp(sa, loc)
	tb, okB := parseHistoryTimestamp(sb, loc)
	if okA && okB {
		if tb.After(ta) {
			return sb
		}
		return sa
	}
	if sb > sa {
		return sb
	}
	return sa
}
