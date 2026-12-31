package community

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

var followCompactEpRe = regexp.MustCompile(`(?i)\bE0*(\d{1,3})\b`)

const (
	followPatrolInterval    = 30 * time.Minute
	followProgressCacheTTL  = 30 * time.Minute
	followIdleRecheckDelay  = 2 * time.Hour
	followNoMatchRetryDelay = 4 * time.Hour
	followDispatchCooldown  = 6 * time.Hour
	// FollowAirDateGraceHour delays same-day TMDB air_date chase until 20:00 local time
	// (Asia/Shanghai by default) so midnight ticks do not prematurely chase unaired episodes.
	FollowAirDateGraceHour = 20
	followTableDDL         = `CREATE TABLE IF NOT EXISTS request_follow_state (
		tmdb_id INTEGER NOT NULL,
		season INTEGER NOT NULL DEFAULT 1,
		present_count INTEGER NOT NULL DEFAULT 0,
		total_episodes INTEGER NOT NULL DEFAULT 0,
		aired_count INTEGER NOT NULL DEFAULT 0,
		missing_aired_json TEXT NOT NULL DEFAULT '[]',
		series_status TEXT NOT NULL DEFAULT '',
		last_checked_at TEXT NOT NULL DEFAULT '',
		last_dispatched_at TEXT NOT NULL DEFAULT '',
		last_dispatched_episodes TEXT NOT NULL DEFAULT '',
		last_dispatched_slug TEXT NOT NULL DEFAULT '',
		last_provider TEXT NOT NULL DEFAULT '',
		last_message TEXT NOT NULL DEFAULT '',
		next_check_at TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (tmdb_id, season)
	)`
)

// TVSeasonProgress summarizes TMDB series status and season episode air dates
// for ongoing-series follow decisions.
type TVSeasonProgress struct {
	SeriesStatus      string
	SeasonNumber      int
	TotalEpisodes     int
	AiredEpisodes     []int
	HasFutureEpisodes bool
	IsEnded           bool
	IsLatestSeason    bool
}

// OngoingTVProvider fetches TMDB series & season air-date progress.
type OngoingTVProvider interface {
	TVSeasonProgress(ctx context.Context, tmdbID int64, season int) (*TVSeasonProgress, error)
}

// OngoingEpisodeProvider inspects currently present episode numbers in Emby/FBZ.
type OngoingEpisodeProvider interface {
	PresentSeasonEpisodes(ctx context.Context, tmdbID int64, season int) ([]int, error)
}

// OngoingEpisodeResolutionProvider optionally inspects the max video height
// (e.g., 2160, 1080) of currently present season episodes so follow fallbacks
// avoid downgrading already-present higher-resolution episodes.
type OngoingEpisodeResolutionProvider interface {
	PresentSeasonEpisodeHeights(ctx context.Context, tmdbID int64, season int) (map[int]int, error)
}

func defaultFollowLocation() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil && loc != nil {
		return loc
	}
	return time.FixedZone("Asia/Shanghai", 8*3600)
}

// EpisodeAirDateEligible reports whether an episode with the given TMDB airDate
// (typically YYYY-MM-DD, or RFC3339 timestamp) is past its chase-eligibility
// grace window at now in loc (defaults to Asia/Shanghai, 20:00 on air_date).
func EpisodeAirDateEligible(airDate string, now time.Time, loc *time.Location) bool {
	raw := strings.TrimSpace(airDate)
	if raw == "" {
		return false
	}
	if loc == nil {
		loc = defaultFollowLocation()
	}
	nowLocal := now.In(loc)
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return !nowLocal.Before(ts.In(loc))
	}
	d, err := time.ParseInLocation(time.DateOnly, raw, loc)
	if err != nil {
		return false
	}
	eligibleAt := time.Date(d.Year(), d.Month(), d.Day(), FollowAirDateGraceHour, 0, 0, 0, loc)
	return !nowLocal.Before(eligibleAt)
}

type cachedTVProgress struct {
	progress  *TVSeasonProgress
	fetchedAt time.Time
}

type ongoingFollowRuntime struct {
	mu          sync.Mutex
	schemaReady bool
	tv          OngoingTVProvider
	episodes    OngoingEpisodeProvider
	cache       map[string]cachedTVProgress
}

type followStateRecord struct {
	TMDBID                 int64
	Season                 int
	PresentCount           int
	TotalEpisodes          int
	AiredCount             int
	MissingAired           []int
	SeriesStatus           string
	LastCheckedAt          string
	LastDispatchedAt       string
	LastDispatchedEpisodes string
	LastDispatchedSlug     string
	LastProvider           string
	LastMessage            string
	NextCheckAt            string
	UpdatedAt              string
}

// AttachOngoingFollow wires TMDB season progress and Emby/FBZ episode inventory
// providers used to keep ongoing TV requests in RequestStatusFollowing (8) and
// automatically fetch newly aired episodes.
func (s *Service) AttachOngoingFollow(tv OngoingTVProvider, episodes OngoingEpisodeProvider) {
	if s == nil {
		return
	}
	s.ongoingFollow.mu.Lock()
	s.ongoingFollow.tv = tv
	s.ongoingFollow.episodes = episodes
	if s.ongoingFollow.cache == nil {
		s.ongoingFollow.cache = make(map[string]cachedTVProgress)
	}
	s.ongoingFollow.mu.Unlock()
}

func (s *Service) ongoingFollowProviders() (OngoingTVProvider, OngoingEpisodeProvider) {
	if s == nil {
		return nil, nil
	}
	s.ongoingFollow.mu.Lock()
	tv, ep := s.ongoingFollow.tv, s.ongoingFollow.episodes
	s.ongoingFollow.mu.Unlock()
	if tv == nil && s.tmdbSeasons != nil {
		if p, ok := s.tmdbSeasons.(OngoingTVProvider); ok {
			tv = p
		}
	}
	if ep == nil && s.fbzSync.client != nil {
		if p, ok := s.fbzSync.client.(OngoingEpisodeProvider); ok {
			ep = p
		}
	}
	return tv, ep
}

func (s *Service) ensureFollowSchema(ctx context.Context) error {
	if s == nil || !s.store.hasSQL() {
		return nil
	}
	s.ongoingFollow.mu.Lock()
	ready := s.ongoingFollow.schemaReady
	s.ongoingFollow.mu.Unlock()
	if ready {
		return nil
	}
	s.store.writeMu.Lock()
	_, err := s.store.writer.ExecContext(ctx, followTableDDL)
	s.store.writeMu.Unlock()
	if err != nil {
		return err
	}
	s.ongoingFollow.mu.Lock()
	s.ongoingFollow.schemaReady = true
	s.ongoingFollow.mu.Unlock()
	return nil
}

func (s *Service) getCachedTVProgress(ctx context.Context, tv OngoingTVProvider, tmdbID int64, season int, bypassCache bool) (*TVSeasonProgress, error) {
	if tv == nil || tmdbID <= 0 {
		return nil, nil
	}
	key := fmt.Sprintf("%d:%d", tmdbID, season)
	now := s.nowFn()
	if !bypassCache {
		s.ongoingFollow.mu.Lock()
		if entry, ok := s.ongoingFollow.cache[key]; ok && now.Sub(entry.fetchedAt) < followProgressCacheTTL {
			s.ongoingFollow.mu.Unlock()
			return entry.progress, nil
		}
		s.ongoingFollow.mu.Unlock()
	}
	prog, err := tv.TVSeasonProgress(ctx, tmdbID, season)
	if err != nil || prog == nil {
		return nil, err
	}
	s.ongoingFollow.mu.Lock()
	if s.ongoingFollow.cache == nil {
		s.ongoingFollow.cache = make(map[string]cachedTVProgress)
	}
	if len(s.ongoingFollow.cache) > 512 {
		for k, v := range s.ongoingFollow.cache {
			if now.Sub(v.fetchedAt) >= followProgressCacheTTL {
				delete(s.ongoingFollow.cache, k)
			}
		}
	}
	s.ongoingFollow.cache[key] = cachedTVProgress{progress: prog, fetchedAt: now}
	s.ongoingFollow.mu.Unlock()
	return prog, nil
}

type ongoingEvaluation struct {
	Progress       *TVSeasonProgress
	Present        []int
	PresentHeights map[int]int
	MissingAired   []int
	Ongoing        bool
	Known          bool
}

func (s *Service) evaluateOngoingTVSeason(ctx context.Context, tmdbID int64, season int, bypassCache bool) ongoingEvaluation {
	tv, epProvider := s.ongoingFollowProviders()
	if tv == nil || epProvider == nil || tmdbID <= 0 {
		return ongoingEvaluation{}
	}
	querySeason := season
	if querySeason <= 0 {
		querySeason = 1
	}
	prog, err := s.getCachedTVProgress(ctx, tv, tmdbID, querySeason, bypassCache)
	if err != nil || prog == nil {
		return ongoingEvaluation{}
	}
	var present []int
	var presentHeights map[int]int
	if resProvider, ok := epProvider.(OngoingEpisodeResolutionProvider); ok {
		heights, hErr := resProvider.PresentSeasonEpisodeHeights(ctx, tmdbID, querySeason)
		if hErr == nil {
			presentHeights = heights
			present = make([]int, 0, len(heights))
			for ep := range heights {
				if ep > 0 {
					present = append(present, ep)
				}
			}
			slices.Sort(present)
		}
	}
	if presentHeights == nil {
		var pErr error
		present, pErr = epProvider.PresentSeasonEpisodes(ctx, tmdbID, querySeason)
		if pErr != nil {
			return ongoingEvaluation{}
		}
	}
	presentSet := make(map[int]struct{}, len(present))
	for _, ep := range present {
		if ep > 0 {
			presentSet[ep] = struct{}{}
		}
	}
	missingAired := make([]int, 0)
	for _, ep := range prog.AiredEpisodes {
		if ep > 0 {
			if _, ok := presentSet[ep]; !ok {
				missingAired = append(missingAired, ep)
			}
		}
	}
	slices.Sort(missingAired)
	missingAired = slices.Compact(missingAired)

	seasonFull := prog.TotalEpisodes > 0 && len(presentSet) >= prog.TotalEpisodes && !prog.HasFutureEpisodes
	endedComplete := prog.IsEnded && !prog.HasFutureEpisodes && len(missingAired) == 0 && (prog.TotalEpisodes == 0 || len(presentSet) >= prog.TotalEpisodes)
	ongoing := false
	if !seasonFull && !endedComplete {
		if !prog.IsEnded && (prog.HasFutureEpisodes || (prog.TotalEpisodes > 0 && len(presentSet) < prog.TotalEpisodes) || len(missingAired) > 0) {
			ongoing = true
		} else if prog.IsEnded && (len(missingAired) > 0 || prog.HasFutureEpisodes) {
			ongoing = true
		}
	}
	return ongoingEvaluation{
		Progress:       prog,
		Present:        present,
		PresentHeights: presentHeights,
		MissingAired:   missingAired,
		Ongoing:        ongoing,
		Known:          true,
	}
}

func (s *Service) upsertFollowState(ctx context.Context, rec followStateRecord) {
	if s == nil || !s.store.hasSQL() || rec.TMDBID <= 0 {
		return
	}
	if err := s.ensureFollowSchema(ctx); err != nil {
		return
	}
	missingRaw, _ := json.Marshal(rec.MissingAired)
	if len(rec.MissingAired) == 0 {
		missingRaw = []byte("[]")
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if rec.UpdatedAt == "" {
		rec.UpdatedAt = nowStr
	}
	s.store.writeMu.Lock()
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO request_follow_state (
			tmdb_id, season, present_count, total_episodes, aired_count,
			missing_aired_json, series_status, last_checked_at, last_dispatched_at,
			last_dispatched_episodes, last_dispatched_slug, last_provider,
			last_message, next_check_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(tmdb_id, season) DO UPDATE SET
			present_count = excluded.present_count,
			total_episodes = excluded.total_episodes,
			aired_count = excluded.aired_count,
			missing_aired_json = excluded.missing_aired_json,
			series_status = excluded.series_status,
			last_checked_at = excluded.last_checked_at,
			last_dispatched_at = CASE WHEN excluded.last_dispatched_at != '' THEN excluded.last_dispatched_at ELSE request_follow_state.last_dispatched_at END,
			last_dispatched_episodes = CASE WHEN excluded.last_dispatched_episodes != '' THEN excluded.last_dispatched_episodes ELSE request_follow_state.last_dispatched_episodes END,
			last_dispatched_slug = CASE WHEN excluded.last_dispatched_slug != '' THEN excluded.last_dispatched_slug ELSE request_follow_state.last_dispatched_slug END,
			last_provider = CASE WHEN excluded.last_provider != '' THEN excluded.last_provider ELSE request_follow_state.last_provider END,
			last_message = excluded.last_message,
			next_check_at = excluded.next_check_at,
			updated_at = excluded.updated_at`,
		rec.TMDBID, rec.Season, rec.PresentCount, rec.TotalEpisodes, rec.AiredCount,
		string(missingRaw), rec.SeriesStatus, rec.LastCheckedAt, rec.LastDispatchedAt,
		rec.LastDispatchedEpisodes, rec.LastDispatchedSlug, rec.LastProvider,
		rec.LastMessage, rec.NextCheckAt, rec.UpdatedAt,
	)
	s.store.writeMu.Unlock()
}

func (s *Service) getFollowState(ctx context.Context, tmdbID int64, season int) (followStateRecord, bool) {
	if s == nil || !s.store.hasSQL() || tmdbID <= 0 {
		return followStateRecord{}, false
	}
	if err := s.ensureFollowSchema(ctx); err != nil {
		return followStateRecord{}, false
	}
	var rec followStateRecord
	var missingRaw string
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT tmdb_id, season, present_count, total_episodes, aired_count,
		       missing_aired_json, series_status, last_checked_at, last_dispatched_at,
		       last_dispatched_episodes, last_dispatched_slug, last_provider,
		       last_message, next_check_at, updated_at
		FROM request_follow_state
		WHERE tmdb_id = ? AND season = ?`, tmdbID, season).Scan(
		&rec.TMDBID, &rec.Season, &rec.PresentCount, &rec.TotalEpisodes, &rec.AiredCount,
		&missingRaw, &rec.SeriesStatus, &rec.LastCheckedAt, &rec.LastDispatchedAt,
		&rec.LastDispatchedEpisodes, &rec.LastDispatchedSlug, &rec.LastProvider,
		&rec.LastMessage, &rec.NextCheckAt, &rec.UpdatedAt,
	)
	if err != nil {
		return followStateRecord{}, false
	}
	_ = json.Unmarshal([]byte(missingRaw), &rec.MissingAired)
	return rec, true
}

func (s *Service) annotateFollowInfo(ctx context.Context, items []MediaRequest) {
	if s == nil || !s.store.hasSQL() || len(items) == 0 {
		return
	}
	hasFollowing := false
	for _, it := range items {
		if it.Status == RequestStatusFollowing {
			hasFollowing = true
			break
		}
	}
	if !hasFollowing {
		return
	}
	if err := s.ensureFollowSchema(ctx); err != nil {
		return
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT tmdb_id, season, present_count, total_episodes, aired_count,
		       missing_aired_json, series_status, last_checked_at, last_dispatched_at,
		       last_provider, last_message
		FROM request_follow_state`)
	if err != nil {
		return
	}
	defer rows.Close()
	byKey := make(map[string]*RequestFollowInfo)
	for rows.Next() {
		var tmdbID int64
		var season int
		var missingRaw string
		info := &RequestFollowInfo{}
		if err := rows.Scan(&tmdbID, &season, &info.PresentCount, &info.TotalEpisodes, &info.AiredCount,
			&missingRaw, &info.SeriesStatus, &info.LastCheckedAt, &info.LastDispatched,
			&info.LastProvider, &info.LastMessage); err == nil {
			_ = json.Unmarshal([]byte(missingRaw), &info.MissingAired)
			byKey[reqKey(tmdbID, season)] = info
		}
	}
	for i := range items {
		if items[i].Status == RequestStatusFollowing {
			if info, ok := byKey[reqKey(items[i].TMDBID, items[i].Season)]; ok {
				cp := *info
				items[i].FollowInfo = &cp
			}
		}
	}
}

func formatFollowProgressMessage(presentCount, totalEpisodes int, missingAired []int) string {
	progress := fmt.Sprintf("已入 %d 集", presentCount)
	if totalEpisodes > 0 {
		progress = fmt.Sprintf("已入 %d/%d 集", presentCount, totalEpisodes)
	}
	if len(missingAired) > 0 {
		return progress + "，检测到新缺集 " + formatEpisodeListCompact(missingAired) + "，待自动追更"
	}
	return progress + "，已播集数已齐，等待后续更新"
}

func formatEpisodeListCompact(eps []int) string {
	if len(eps) == 0 {
		return ""
	}
	parts := make([]string, 0, len(eps))
	for _, ep := range eps {
		parts = append(parts, fmt.Sprintf("E%02d", ep))
	}
	if len(parts) > 6 {
		return strings.Join(parts[:5], ",") + fmt.Sprintf(" 等 %d 集", len(parts))
	}
	return strings.Join(parts, ",")
}

// transitionRequestToFollowingIfOngoing checks whether a TV request whose current
// batch just arrived is still airing/incomplete on TMDB. When ongoing, it moves
// the MediaHub ticket into RequestStatusFollowing (8) instead of closing it to
// RequestStatusCompleted (2).
func (s *Service) transitionRequestToFollowingIfOngoing(ctx context.Context, req MediaRequest, source string) bool {
	if s == nil || !s.store.hasSQL() || !strings.EqualFold(req.MediaType, "tv") || req.TMDBID <= 0 {
		return false
	}
	ev := s.evaluateOngoingTVSeason(ctx, req.TMDBID, req.Season, false)
	if !ev.Known || !ev.Ongoing {
		return false
	}
	now := s.nowFn()
	nowStr := formatSQLiteTime(now)
	s.store.writeMu.Lock()
	res, err := s.store.writer.ExecContext(ctx,
		`UPDATE media_requests SET status = ?, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status IN (0, 1, 2, 4, 7)`,
		RequestStatusFollowing, nowStr, req.TMDBID, req.Season,
	)
	var affected int64
	if err == nil && res != nil {
		affected, _ = res.RowsAffected()
	}
	if affected > 0 {
		_, _ = s.store.writer.ExecContext(ctx,
			`UPDATE request_auto_jobs SET status = 'completed', error_message = '', updated_at = ?
			 WHERE tmdb_id = ? AND season = ? AND status IN ('queued','processing','hdhive_queued','mp_subscribed','waiting_library','manual_required')`,
			nowStr, req.TMDBID, req.Season,
		)
	}
	s.store.writeMu.Unlock()
	if err != nil {
		return false
	}

	nextAt := now.Add(followIdleRecheckDelay)
	if len(ev.MissingAired) > 0 {
		nextAt = now
	}
	msg := formatFollowProgressMessage(len(ev.Present), ev.Progress.TotalEpisodes, ev.MissingAired)
	s.upsertFollowState(ctx, followStateRecord{
		TMDBID:        req.TMDBID,
		Season:        req.Season,
		PresentCount:  len(ev.Present),
		TotalEpisodes: ev.Progress.TotalEpisodes,
		AiredCount:    len(ev.Progress.AiredEpisodes),
		MissingAired:  ev.MissingAired,
		SeriesStatus:  ev.Progress.SeriesStatus,
		LastCheckedAt: nowStr,
		LastMessage:   msg,
		NextCheckAt:   formatSQLiteTime(nextAt),
		UpdatedAt:     nowStr,
	})

	if affected > 0 && req.Status != RequestStatusFollowing {
		fromStatus := req.Status
		toStatus := RequestStatusFollowing
		s.RecordRequestEvent(ctx, RequestEvent{
			TMDBID:     req.TMDBID,
			Season:     req.Season,
			EventType:  "follow_started",
			FromStatus: &fromStatus,
			ToStatus:   &toStatus,
			Source:     firstNonEmptyStr(source, "ongoing_follow"),
			ActorName:  "自动追更",
			Message:    "本季尚未完结，已自动转入追更中：" + msg,
			Details: map[string]any{
				"present_count":  len(ev.Present),
				"total_episodes": ev.Progress.TotalEpisodes,
				"aired_count":    len(ev.Progress.AiredEpisodes),
				"series_status":  ev.Progress.SeriesStatus,
			},
		})
	}
	return true
}

// maybeKeepTVRequestFollowing keeps an FBZ-native TV ticket in RequestStatusFollowing (8)
// after FBZ marks a single episode-batch request fulfilled while the season is still airing.
func (s *Service) maybeKeepTVRequestFollowing(ctx context.Context, tmdbID int64, season int, title, source string) {
	if s.subscriptionOwnsRequest(ctx, tmdbID, "tv", season) {
		return
	}
	if s == nil || !s.store.hasSQL() || tmdbID <= 0 {
		return
	}
	req, found := s.findRequestByTMDBSeason(ctx, tmdbID, season)
	if !found || req == nil || !strings.EqualFold(req.MediaType, "tv") {
		return
	}
	if req.Status == RequestStatusRejected || req.Status == 4 {
		return
	}
	if req.Title == "" {
		req.Title = title
	}
	_ = s.transitionRequestToFollowingIfOngoing(ctx, *req, source)
}

// patrolFollowingRequests periodically checks all RequestStatusFollowing (8) TV
// tickets against TMDB + Emby/FBZ:
// - closes ended & complete seasons to RequestStatusCompleted (2),
// - dispatches newly aired missing episodes via cloud-first (HDHive/Aiying -> HHKan -> TG -> MP).
func (s *Service) patrolFollowingRequests(ctx context.Context) int {
	if s == nil || !s.store.hasSQL() || ctx.Err() != nil {
		return 0
	}
	tv, ep := s.ongoingFollowProviders()
	if tv == nil || ep == nil {
		return 0
	}
	if err := s.ensureFollowSchema(ctx); err != nil {
		return 0
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT rowid, tmdb_id, season, COALESCE(media_type,'tv'), COALESCE(title,''), COALESCE(year,''),
		       COALESCE(status,8), COALESCE(requested_by,''), COALESCE(requested_by_name,'')
		FROM media_requests
		WHERE status = ? AND LOWER(COALESCE(media_type,'')) = 'tv' AND tmdb_id > 0
		ORDER BY updated_at ASC
		LIMIT 50`, RequestStatusFollowing)
	if err != nil {
		return 0
	}
	var candidates []MediaRequest
	for rows.Next() {
		var r MediaRequest
		if rows.Scan(&r.ID, &r.TMDBID, &r.Season, &r.MediaType, &r.Title, &r.Year, &r.Status, &r.RequestedBy, &r.RequestedByName) == nil {
			candidates = append(candidates, r)
		}
	}
	_ = rows.Close()

	checked := 0
	for _, req := range candidates {
		if ctx.Err() != nil {
			break
		}
		if s.processFollowingRequest(ctx, req, false) {
			checked++
		}
	}
	return checked
}

// checkFollowingRequestNow performs an immediate forced check for a single
// RequestStatusFollowing ticket (e.g., admin clicking the refresh icon).
func (s *Service) checkFollowingRequestNow(ctx context.Context, tmdbID int64, season int) (string, int) {
	req, found := s.findRequestByTMDBSeason(ctx, tmdbID, season)
	if !found || req == nil {
		return "未找到该追更工单", RequestStatusFollowing
	}
	s.processFollowingRequest(ctx, *req, true)
	updated, ok := s.findRequestByTMDBSeason(ctx, tmdbID, season)
	if ok && updated != nil && updated.Status == RequestStatusCompleted {
		return "本季已完结且全集齐备，已自动更新为已入库", RequestStatusCompleted
	}
	if st, has := s.getFollowState(ctx, tmdbID, season); has && st.LastMessage != "" {
		return "追更已刷新：" + st.LastMessage, RequestStatusFollowing
	}
	return "已刷新连载进度检查", RequestStatusFollowing
}

func (s *Service) processFollowingRequest(ctx context.Context, req MediaRequest, force bool) bool {
	if s.subscriptionOwnsRequest(ctx, req.TMDBID, req.MediaType, req.Season) {
		return false
	}
	now := s.nowFn()
	nowStr := formatSQLiteTime(now)
	prev, hasPrev := s.getFollowState(ctx, req.TMDBID, req.Season)
	if !force && hasPrev && prev.NextCheckAt != "" && prev.NextCheckAt > nowStr {
		return false
	}

	ev := s.evaluateOngoingTVSeason(ctx, req.TMDBID, req.Season, force)
	if !ev.Known {
		return false
	}

	// Case 1: season is complete & ended -> close to RequestStatusCompleted (2).
	if !ev.Ongoing && len(ev.MissingAired) == 0 {
		s.store.writeMu.Lock()
		res, err := s.store.writer.ExecContext(ctx,
			`UPDATE media_requests SET status = ?, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status = ?`,
			RequestStatusCompleted, nowStr, req.TMDBID, req.Season, RequestStatusFollowing,
		)
		var affected int64
		if err == nil && res != nil {
			affected, _ = res.RowsAffected()
		}
		s.store.writeMu.Unlock()
		if err == nil && affected > 0 {
			doneMsg := fmt.Sprintf("本季已完结且全集入库（%d/%d 集），自动结束追更", len(ev.Present), max(len(ev.Present), ev.Progress.TotalEpisodes))
			s.upsertFollowState(ctx, followStateRecord{
				TMDBID:        req.TMDBID,
				Season:        req.Season,
				PresentCount:  len(ev.Present),
				TotalEpisodes: ev.Progress.TotalEpisodes,
				AiredCount:    len(ev.Progress.AiredEpisodes),
				MissingAired:  nil,
				SeriesStatus:  ev.Progress.SeriesStatus,
				LastCheckedAt: nowStr,
				LastMessage:   doneMsg,
				NextCheckAt:   "",
				UpdatedAt:     nowStr,
			})
			fromStatus := RequestStatusFollowing
			toStatus := RequestStatusCompleted
			s.RecordRequestEvent(ctx, RequestEvent{
				TMDBID:     req.TMDBID,
				Season:     req.Season,
				EventType:  "follow_completed",
				FromStatus: &fromStatus,
				ToStatus:   &toStatus,
				Source:     "ongoing_follow",
				ActorName:  "自动追更",
				Message:    doneMsg,
			})
			if req.RequestedBy != "" {
				_, _ = s.store.CreateMessage(ctx, UserMessage{
					UserID:   req.RequestedBy,
					Username: req.RequestedByName,
					Category: "request",
					Title:    fmt.Sprintf("追更已完结：%s", firstNonEmptyStr(req.Title, fmt.Sprintf("TMDB-%d", req.TMDBID))),
					Content:  fmt.Sprintf("您求片的《%s》本季已完结且全集入库，追更自动完成。", firstNonEmptyStr(req.Title, fmt.Sprintf("TMDB-%d", req.TMDBID))),
					RefType:  "media_request",
					RefID:    fmt.Sprintf("%d:%d", req.TMDBID, req.Season),
				})
			}
		}
		return true
	}

	// Case 2: newly aired episodes are missing from library -> cloud-first dispatch!
	if len(ev.MissingAired) > 0 && !s.dryRun {
		res := s.dispatchFollowingMissingEpisodes(ctx, req, ev, prev.LastDispatchedSlug, prev.LastDispatchedEpisodes)
		nextAt := now.Add(followNoMatchRetryDelay)
		dispatchedAt := ""
		dispatchedEps := ""
		if res.Dispatched {
			nextAt = now.Add(followDispatchCooldown)
			dispatchedAt = nowStr
			reportedEps := res.MatchedEpisodes
			if len(reportedEps) == 0 {
				reportedEps = ev.MissingAired
			}
			dispatchedEps = formatEpisodeListCompact(reportedEps)
			eventDetails := map[string]any{
				"provider": res.Provider,
				"slug":     res.Slug,
				"episodes": reportedEps,
			}
			if alt := strings.TrimSpace(res.AltSlug); alt != "" && alt != res.Slug {
				eventDetails["alt_slug"] = alt
			}
			s.RecordRequestEvent(ctx, RequestEvent{
				TMDBID:    req.TMDBID,
				Season:    req.Season,
				EventType: "follow_dispatched",
				Source:    "ongoing_follow",
				ActorName: "自动追更",
				Message:   res.Message,
				Details:   eventDetails,
			})
		}
		s.upsertFollowState(ctx, followStateRecord{
			TMDBID:                 req.TMDBID,
			Season:                 req.Season,
			PresentCount:           len(ev.Present),
			TotalEpisodes:          ev.Progress.TotalEpisodes,
			AiredCount:             len(ev.Progress.AiredEpisodes),
			MissingAired:           ev.MissingAired,
			SeriesStatus:           ev.Progress.SeriesStatus,
			LastCheckedAt:          nowStr,
			LastDispatchedAt:       dispatchedAt,
			LastDispatchedEpisodes: dispatchedEps,
			LastDispatchedSlug:     res.Slug,
			LastProvider:           res.Provider,
			LastMessage:            res.Message,
			NextCheckAt:            formatSQLiteTime(nextAt),
			UpdatedAt:              nowStr,
		})
		return true
	}

	// Case 3: all currently aired episodes exist, waiting for future episodes.
	msg := formatFollowProgressMessage(len(ev.Present), ev.Progress.TotalEpisodes, ev.MissingAired)
	s.upsertFollowState(ctx, followStateRecord{
		TMDBID:        req.TMDBID,
		Season:        req.Season,
		PresentCount:  len(ev.Present),
		TotalEpisodes: ev.Progress.TotalEpisodes,
		AiredCount:    len(ev.Progress.AiredEpisodes),
		MissingAired:  ev.MissingAired,
		SeriesStatus:  ev.Progress.SeriesStatus,
		LastCheckedAt: nowStr,
		LastMessage:   msg,
		NextCheckAt:   formatSQLiteTime(now.Add(followIdleRecheckDelay)),
		UpdatedAt:     nowStr,
	})
	return true
}

type followDispatchResult struct {
	Provider        string
	Slug            string
	AltSlug         string
	MatchedEpisodes []int
	Message         string
	Dispatched      bool
}

func compactPositiveFollowEpisodes(in []int) []int {
	if len(in) == 0 {
		return nil
	}
	out := make([]int, 0, len(in))
	for _, ep := range in {
		if ep > 0 {
			out = append(out, ep)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func subtractEpisodeSet(episodes []int, skip map[int]struct{}) []int {
	if len(episodes) == 0 {
		return nil
	}
	if len(skip) == 0 {
		return slices.Clone(episodes)
	}
	out := make([]int, 0, len(episodes))
	for _, ep := range episodes {
		if _, excluded := skip[ep]; !excluded {
			out = append(out, ep)
		}
	}
	return out
}

func parseCompactEpisodeNumbers(raw string) []int {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	matches := followCompactEpRe.FindAllStringSubmatch(raw, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]int, 0, len(matches))
	for _, m := range matches {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return compactPositiveFollowEpisodes(out)
}

func parseEventDetailsEpisodes(v any) []int {
	if v == nil {
		return nil
	}
	var out []int
	switch x := v.(type) {
	case []int:
		out = x
	case []any:
		for _, item := range x {
			if n := anyToInt(item, 0); n > 0 {
				out = append(out, n)
			}
		}
	}
	return compactPositiveFollowEpisodes(out)
}

func (s *Service) loadFollowSkipSlugs(ctx context.Context, tmdbID int64, season int, lastSlug, lastEpisodes, epSummary string) (map[string]struct{}, map[string]map[int]struct{}) {
	skipSlugs := make(map[string]struct{})
	skipSlugEps := make(map[string]map[int]struct{})
	addSkip := func(raw string) {
		k := strings.TrimSpace(raw)
		if k == "" || k == "hhkan:0:0" {
			return
		}
		skipSlugs[k] = struct{}{}
		if strings.HasPrefix(k, "hhkan:mag:") {
			if canon := resources.HHKanOfflineKey(strings.TrimPrefix(k, "hhkan:mag:")); canon != "" {
				skipSlugs[canon] = struct{}{}
			}
		}
	}
	addSkipEps := func(raw string, eps []int) {
		k := strings.TrimSpace(raw)
		if k == "" || k == "hhkan:0:0" || len(eps) == 0 {
			return
		}
		set := skipSlugEps[k]
		if set == nil {
			set = make(map[int]struct{}, len(eps))
			skipSlugEps[k] = set
		}
		for _, ep := range eps {
			if ep > 0 {
				set[ep] = struct{}{}
			}
		}
	}

	// Immutable magnet/torrent slugs (hhkan:*) must never be re-dispatched once sent.
	// Mutable share slugs (HDHive/Aiying/TG) record dispatched episodes per slug, and
	// suppress the whole slug when lastEpisodes is empty or identical to epSummary.
	if ls := strings.TrimSpace(lastSlug); ls != "" && ls != "hhkan:0:0" {
		if strings.HasPrefix(ls, "hhkan:") {
			addSkip(ls)
		} else {
			if lastEps := parseCompactEpisodeNumbers(lastEpisodes); len(lastEps) > 0 {
				addSkipEps(ls, lastEps)
			}
			if lastEpisodes == "" || lastEpisodes == epSummary {
				addSkip(ls)
			}
		}
	}

	if s == nil || !s.store.hasSQL() {
		return skipSlugs, skipSlugEps
	}

	// 1. Cross-subsystem dedupe via gap_transfer_marks (ignore missing table in minimal fixtures).
	if rows, err := s.store.reader.QueryContext(ctx, `
		SELECT resource_key, COALESCE(status, ''), COALESCE(episode_numbers_json, '[]')
		FROM gap_transfer_marks
		WHERE LOWER(COALESCE(status, '')) != 'failed'`); err == nil {
		for rows.Next() {
			var key, status, epsRaw string
			if rows.Scan(&key, &status, &epsRaw) != nil {
				continue
			}
			key = strings.TrimSpace(key)
			if key == "" {
				continue
			}
			if strings.HasPrefix(key, "hhkan:") {
				addSkip(key)
				continue
			}
			keys := []string{key}
			if rawSlug, ok := strings.CutPrefix(key, "autofill:hdhive:"); ok {
				if rawSlug = strings.TrimSpace(rawSlug); rawSlug != "" {
					keys = append(keys, rawSlug)
				}
			}
			var markedEps []int
			_ = json.Unmarshal([]byte(epsRaw), &markedEps)
			markedEps = compactPositiveFollowEpisodes(markedEps)
			if len(markedEps) == 0 {
				for _, k := range keys {
					addSkip(k)
				}
			} else {
				for _, k := range keys {
					addSkipEps(k, markedEps)
				}
			}
		}
		_ = rows.Close()
	}

	// 2. Prior follow_dispatched events for this (tmdb_id, season):
	//    - immutable hhkan:* slug and alt_slug -> permanently in skipSlugs
	//    - mutable slugs -> merge details.episodes into skipSlugEps[slug]
	if tmdbID > 0 {
		if rows, err := s.store.reader.QueryContext(ctx, `
			SELECT COALESCE(details, '{}')
			FROM media_request_events
			WHERE tmdb_id = ? AND season = ? AND event_type = 'follow_dispatched'
			ORDER BY id DESC LIMIT 50`, tmdbID, season); err == nil {
			for rows.Next() {
				var detRaw string
				if rows.Scan(&detRaw) != nil {
					continue
				}
				var det map[string]any
				if json.Unmarshal([]byte(detRaw), &det) != nil {
					continue
				}
				sl := strings.TrimSpace(anyToString(det["slug"]))
				altSl := strings.TrimSpace(anyToString(det["alt_slug"]))
				eps := parseEventDetailsEpisodes(det["episodes"])
				if altSl != "" && altSl != "hhkan:0:0" {
					if strings.HasPrefix(altSl, "hhkan:") {
						addSkip(altSl)
					} else if len(eps) > 0 {
						addSkipEps(altSl, eps)
					}
				}
				if sl == "" || sl == "hhkan:0:0" {
					continue
				}
				if strings.HasPrefix(sl, "hhkan:") {
					addSkip(sl)
					continue
				}
				if len(eps) > 0 {
					addSkipEps(sl, eps)
				}
			}
			_ = rows.Close()
		}
	}
	return skipSlugs, skipSlugEps
}

func (s *Service) recordFollowTransferMark(ctx context.Context, resourceKey, title string, req MediaRequest, season int, episodes []int) {
	key := strings.TrimSpace(resourceKey)
	if s == nil || !s.store.hasSQL() || key == "" || key == "hhkan:0:0" {
		return
	}
	newEps := compactPositiveFollowEpisodes(episodes)
	nowStr := formatSQLiteTime(s.nowFn())
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	merged := newEps
	var prevRaw string
	if err := s.store.writer.QueryRowContext(ctx, `
		SELECT COALESCE(episode_numbers_json, '[]')
		FROM gap_transfer_marks
		WHERE resource_key = ? AND LOWER(COALESCE(status, '')) != 'failed'`, key).Scan(&prevRaw); err == nil && prevRaw != "" {
		var prevEps []int
		if json.Unmarshal([]byte(prevRaw), &prevEps) == nil && len(prevEps) > 0 {
			merged = compactPositiveFollowEpisodes(append(prevEps, merged...))
		}
	}
	epsJSON, _ := json.Marshal(merged)
	if len(merged) == 0 {
		epsJSON = []byte("[]")
	}
	_, _ = s.store.writer.ExecContext(ctx, `
		INSERT INTO gap_transfer_marks (
			resource_key, resource_title, series_id, series_name, season_number,
			episode_numbers_json, status, response_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, 'follow_dispatched', '{}', ?, ?)
		ON CONFLICT(resource_key) DO UPDATE SET
			episode_numbers_json = excluded.episode_numbers_json,
			status = excluded.status,
			updated_at = excluded.updated_at`,
		key, firstNonEmptyStr(title, req.Title), "ongoing-follow:"+strconv.FormatInt(req.TMDBID, 10),
		req.Title, season, string(epsJSON), nowStr, nowStr,
	)
}

func extractReceiptMatchedEpisodes(receipt map[string]any, missingAired []int) []int {
	if len(receipt) == 0 {
		return nil
	}
	var raw []int
	switch v := receipt["matched_episodes"].(type) {
	case []int:
		raw = v
	case []any:
		for _, item := range v {
			if n := anyToInt(item, 0); n > 0 {
				raw = append(raw, n)
			}
		}
	}
	if len(raw) == 0 {
		return nil
	}
	targetSet := make(map[int]struct{}, len(missingAired))
	for _, ep := range missingAired {
		targetSet[ep] = struct{}{}
	}
	out := make([]int, 0, len(raw))
	for _, ep := range raw {
		if _, ok := targetSet[ep]; ok {
			out = append(out, ep)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func intersectFollowEpisodes(candidateEps, missingAired []int) []int {
	if len(candidateEps) == 0 || len(missingAired) == 0 {
		return nil
	}
	targetSet := make(map[int]struct{}, len(missingAired))
	for _, ep := range missingAired {
		targetSet[ep] = struct{}{}
	}
	out := make([]int, 0, len(candidateEps))
	for _, ep := range candidateEps {
		if _, ok := targetSet[ep]; ok {
			out = append(out, ep)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (s *Service) dispatchFollowingMissingEpisodes(ctx context.Context, req MediaRequest, ev ongoingEvaluation, lastSlug, lastEpisodes string) followDispatchResult {
	ctx = cloud115.WithTransferSource(ctx, "ongoing_follow")
	searchSeason := req.Season
	if searchSeason <= 0 {
		searchSeason = 1
	}
	missingAired := ev.MissingAired
	epSummary := formatEpisodeListCompact(missingAired)
	deps := s.autoDispatchDeps()
	skipSlugs, skipSlugEps := s.loadFollowSkipSlugs(ctx, req.TMDBID, searchSeason, lastSlug, lastEpisodes, epSummary)
	seriesEnded := ev.Progress != nil && ev.Progress.IsEnded
	presentCount := len(ev.Present)

	// 1. Cloud-first: HDHive / Aiying via resourceRouter.
	if s.resourceRouter != nil && !s.fbzDryRun(ctx) {
		router := *s.resourceRouter
		accept := router.AcceptHDHive
		router.AcceptHDHive = func(q resources.Query, item map[string]any) bool {
			return hdhive115Resource(item) && (accept == nil || accept(q, item))
		}
		if s.fbzSync.hiveDryRun != nil && s.fbzSync.hiveDryRun(ctx) {
			router.HDHive = nil
		}
		query := resources.Query{
			Automatic: true,
			AllowPack: true,
			TMDBID:    int(req.TMDBID),
			MediaType: "tv",
			Title:     req.Title,
			Season:    searchSeason,
			Episodes:  slices.Clone(missingAired),
			SeriesID:  "ongoing-follow:" + strconv.FormatInt(req.TMDBID, 10),
			Limit:     20,
		}
		for _, prov := range router.OrderedProviders(ctx) {
			res := router.SearchProvider(ctx, query, prov)
			for _, item := range res.Items {
				candSlug := strings.TrimSpace(anyToString(item["slug"]))
				// Suppress already-dispatched slugs for the same pending episode batch.
				if candSlug != "" {
					if _, skip := skipSlugs[candSlug]; skip {
						continue
					}
					if candSlug == lastSlug && (lastEpisodes == "" || lastEpisodes == epSummary) {
						continue
					}
				}
				candText := coverageText(item)
				candCov := resources.ParseEpisodeCoverage(candText, searchSeason)
				var preMatched []int
				targetEps := missingAired
				if prov == resources.Aiying {
					// Aiying does not support per-file 115 share inspection; enforce strict
					// episode-coverage, per-slug dispatched-episode dedupe, and resolution-downgrade gates.
					var ok bool
					preMatched, ok = candCov.EvaluateFollowCoverage(missingAired, presentCount, seriesEnded)
					if !ok {
						continue
					}
					if candSlug != "" {
						preMatched = subtractEpisodeSet(preMatched, skipSlugEps[candSlug])
						if len(preMatched) == 0 {
							continue
						}
					}
					if resources.WouldDowngradePresentEpisodes(candCov, resources.ParseResolutionHeight(candText), ev.Present, ev.PresentHeights) {
						continue
					}
				} else {
					// For HDHive, subtract episodes already dispatched for this share slug and
					// enforce strict episode-coverage and resolution-downgrade gates before
					// unlocking/transferring to reject ambiguous packs and downgrades.
					if candSlug != "" {
						targetEps = subtractEpisodeSet(missingAired, skipSlugEps[candSlug])
						if len(targetEps) == 0 {
							continue
						}
					}
					var ok bool
					preMatched, ok = candCov.EvaluateFollowCoverage(targetEps, presentCount, seriesEnded)
					if !ok {
						continue
					}
					if resources.WouldDowngradePresentEpisodes(candCov, resources.ParseResolutionHeight(candText), ev.Present, ev.PresentHeights) {
						continue
					}
				}
				var receipt map[string]any
				var tErr error
				switch prov {
				case resources.Aiying:
					if s.transferAiying != nil && candSlug != "" {
						receipt, tErr = s.transferAiying(ctx, candSlug, false)
					}
				case resources.HDHive:
					row := make(map[string]any, len(item)+6)
					for k, v := range item {
						row[k] = v
					}
					row["media_type"] = "tv"
					row["tmdb_id"] = req.TMDBID
					if req.Title != "" && row["media_title"] == nil {
						row["media_title"] = req.Title
					}
					if req.Year != "" && row["year"] == nil {
						row["year"] = req.Year
					}
					row["target_season"] = searchSeason
					row["target_episodes"] = slices.Clone(targetEps)
					if deps.TransferHDHive != nil {
						receipt, tErr = deps.TransferHDHive(ctx, row, "tv", false)
					} else if s.fbzSync.transfer != nil {
						receipt, tErr = s.fbzSync.transfer(ctx, row)
					}
				}
				if tErr == nil && receipt != nil && receipt["dry_run"] != true &&
					(receipt["transferred"] == true || receipt["submitted"] == true || receipt["already_transferred"] == true) {
					evalTargets := missingAired
					if prov == resources.HDHive {
						evalTargets = targetEps
					}
					coveredEps := extractReceiptMatchedEpisodes(receipt, evalTargets)
					if len(coveredEps) == 0 && len(preMatched) > 0 {
						coveredEps = preMatched
					}
					if len(coveredEps) == 0 {
						coveredEps = slices.Clone(evalTargets)
					}
					if prov == resources.Aiying && candSlug != "" {
						s.recordFollowTransferMark(ctx, candSlug, firstNonEmptyStr(anyToString(item["title"]), req.Title), req, searchSeason, coveredEps)
					}
					coveredSummary := formatEpisodeListCompact(coveredEps)
					label := fbzProviderName(prov)
					msg := fmt.Sprintf("自动追更已通过 %s 转存新集（S%02d %s），等待入库", label, searchSeason, coveredSummary)
					if deps.SendTransferNotice != nil {
						deps.SendTransferNotice(ctx, label+" 115 追更", firstNonEmptyStr(anyToString(item["title"]), req.Title), req.Title, searchSeason, true, msg)
					}
					return followDispatchResult{
						Provider:        prov,
						Slug:            candSlug,
						MatchedEpisodes: coveredEps,
						Message:         msg,
						Dispatched:      true,
					}
				}
			}
		}
	}

	followOpts := FollowDispatchOptions{
		TargetEpisodes:        slices.Clone(missingAired),
		PresentEpisodes:       slices.Clone(ev.Present),
		PresentEpisodeHeights: ev.PresentHeights,
		SeriesEnded:           seriesEnded,
		SkipSlugs:             skipSlugs,
		SkipSlugEpisodes:      skipSlugEps,
	}

	// 2. HHKan -> 115 offline (strictly gated by episode coverage, resolution, and dedupe).
	if deps.SearchAndOfflineHHKanFollow != nil {
		settings, _ := s.getAutoSettingsCompat(ctx)
		blocked := collectBlockedTokens(settings)
		if hit, err := deps.SearchAndOfflineHHKanFollow(ctx, req.Title, req.Year, searchSeason, blocked, followOpts, false); err == nil && hit != nil {
			slug := strings.TrimSpace(hit.Slug)
			if resources.IsInvalidHHKanSlug(slug) {
				slug = resources.HHKanStableSlug("", "", "", req.Title, hit.Title)
			}
			coveredEps := intersectFollowEpisodes(hit.MatchedEpisodes, missingAired)
			if len(coveredEps) == 0 {
				titleCov := resources.ParseEpisodeCoverage(hit.Title, searchSeason)
				if matched, ok := titleCov.EvaluateFollowCoverage(missingAired, presentCount, seriesEnded); ok {
					coveredEps = matched
				}
			}
			if len(coveredEps) > 0 {
				alt := strings.TrimSpace(hit.AltSlug)
				if alt == slug {
					alt = ""
				}
				s.recordFollowTransferMark(ctx, slug, hit.Title, req, searchSeason, coveredEps)
				if alt != "" {
					s.recordFollowTransferMark(ctx, alt, hit.Title, req, searchSeason, coveredEps)
				}
				coveredSummary := formatEpisodeListCompact(coveredEps)
				msg := fmt.Sprintf("自动追更已通过 好好看 离线新集（S%02d %s），等待入库", searchSeason, coveredSummary)
				if deps.SendTransferNotice != nil {
					deps.SendTransferNotice(ctx, "好好看 115 追更", hit.Title, req.Title, searchSeason, true, msg)
				}
				return followDispatchResult{
					Provider:        resources.HHKan,
					Slug:            slug,
					AltSlug:         alt,
					MatchedEpisodes: coveredEps,
					Message:         msg,
					Dispatched:      true,
				}
			}
		}
	}

	// 3. TG Channel Monitor -> 115 transfer (strictly gated by episode coverage and dedupe).
	if deps.SearchAndTransferTGFollow != nil {
		if hit, err := deps.SearchAndTransferTGFollow(ctx, req.TMDBID, req.Title, req.Year, searchSeason, followOpts, false); err == nil && hit != nil {
			slug := strings.TrimSpace(hit.Slug)
			coveredEps := intersectFollowEpisodes(hit.MatchedEpisodes, missingAired)
			if len(coveredEps) == 0 {
				titleCov := resources.ParseEpisodeCoverage(hit.Title, searchSeason)
				if matched, ok := titleCov.EvaluateFollowCoverage(missingAired, presentCount, seriesEnded); ok {
					coveredEps = matched
				}
			}
			if len(coveredEps) > 0 {
				alt := strings.TrimSpace(hit.AltSlug)
				if alt == slug {
					alt = ""
				}
				if slug != "" {
					s.recordFollowTransferMark(ctx, slug, hit.Title, req, searchSeason, coveredEps)
				}
				if alt != "" {
					s.recordFollowTransferMark(ctx, alt, hit.Title, req, searchSeason, coveredEps)
				}
				coveredSummary := formatEpisodeListCompact(coveredEps)
				msg := fmt.Sprintf("自动追更已通过 TG 频道转存新集（S%02d %s），等待入库", searchSeason, coveredSummary)
				if deps.SendTransferNotice != nil {
					deps.SendTransferNotice(ctx, "TG 115 追更", hit.Title, req.Title, searchSeason, true, msg)
				}
				return followDispatchResult{
					Provider:        resources.TGMonitor,
					Slug:            slug,
					AltSlug:         alt,
					MatchedEpisodes: coveredEps,
					Message:         msg,
					Dispatched:      true,
				}
			}
		}
	}

	// 4. MoviePilot subscription fallback.
	if deps.PushMoviePilot != nil {
		if mpMsg, err := deps.PushMoviePilot(ctx, "tv", req.TMDBID, req.Title, req.Year, searchSeason); err == nil {
			msg := fmt.Sprintf("网盘暂未命中新集（S%02d %s），已推送 MoviePilot 追更：%s", searchSeason, epSummary, firstNonEmptyStr(mpMsg, "已订阅"))
			return followDispatchResult{
				Provider:        "moviepilot",
				Slug:            "",
				MatchedEpisodes: slices.Clone(missingAired),
				Message:         msg,
				Dispatched:      true,
			}
		}
	}

	return followDispatchResult{
		Message: fmt.Sprintf("检测到新缺集（S%02d %s），暂未匹配到可用资源，稍后自动重试", searchSeason, epSummary),
	}
}

// isSQLFollowingStatus checks whether a media_requests row currently holds
// RequestStatusFollowing (8) inside a transaction.
func isSQLFollowingStatus(ctx context.Context, tx *sql.Tx, rowID int64) bool {
	var cur int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(status, 0) FROM media_requests WHERE rowid = ?`, rowID).Scan(&cur); err != nil {
		return false
	}
	return cur == RequestStatusFollowing
}
