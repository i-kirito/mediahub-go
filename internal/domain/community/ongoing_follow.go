package community

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

const (
	followPatrolInterval      = 30 * time.Minute
	followProgressCacheTTL    = 30 * time.Minute
	followIdleRecheckDelay    = 2 * time.Hour
	followNoMatchRetryDelay   = 4 * time.Hour
	followDispatchCooldown    = 6 * time.Hour
	followTableDDL            = `CREATE TABLE IF NOT EXISTS request_follow_state (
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
}

// OngoingTVProvider fetches TMDB series & season air-date progress.
type OngoingTVProvider interface {
	TVSeasonProgress(ctx context.Context, tmdbID int64, season int) (*TVSeasonProgress, error)
}

// OngoingEpisodeProvider inspects currently present episode numbers in Emby/FBZ.
type OngoingEpisodeProvider interface {
	PresentSeasonEpisodes(ctx context.Context, tmdbID int64, season int) ([]int, error)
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
	Progress     *TVSeasonProgress
	Present      []int
	MissingAired []int
	Ongoing      bool
	Known        bool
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
	present, pErr := epProvider.PresentSeasonEpisodes(ctx, tmdbID, querySeason)
	if pErr != nil {
		return ongoingEvaluation{}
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
	endedComplete := prog.IsEnded && len(missingAired) == 0 && (prog.TotalEpisodes == 0 || len(presentSet) >= prog.TotalEpisodes)
	ongoing := false
	if !seasonFull && !endedComplete {
		if !prog.IsEnded && (prog.HasFutureEpisodes || (prog.TotalEpisodes > 0 && len(presentSet) < prog.TotalEpisodes) || len(missingAired) > 0) {
			ongoing = true
		} else if prog.IsEnded && len(missingAired) > 0 {
			ongoing = true
		}
	}
	return ongoingEvaluation{
		Progress:     prog,
		Present:      present,
		MissingAired: missingAired,
		Ongoing:      ongoing,
		Known:        true,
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
		provider, slug, msg, dispatched := s.dispatchFollowingMissingEpisodes(ctx, req, ev.MissingAired, prev.LastDispatchedSlug, prev.LastDispatchedEpisodes)
		nextAt := now.Add(followNoMatchRetryDelay)
		dispatchedAt := ""
		dispatchedEps := ""
		if dispatched {
			nextAt = now.Add(followDispatchCooldown)
			dispatchedAt = nowStr
			dispatchedEps = formatEpisodeListCompact(ev.MissingAired)
			s.RecordRequestEvent(ctx, RequestEvent{
				TMDBID:    req.TMDBID,
				Season:    req.Season,
				EventType: "follow_dispatched",
				Source:    "ongoing_follow",
				ActorName: "自动追更",
				Message:   msg,
				Details: map[string]any{
					"provider": provider,
					"slug":     slug,
					"episodes": ev.MissingAired,
				},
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
			LastDispatchedSlug:     slug,
			LastProvider:           provider,
			LastMessage:            msg,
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

func (s *Service) dispatchFollowingMissingEpisodes(ctx context.Context, req MediaRequest, missingAired []int, lastSlug, lastEpisodes string) (provider, slug, message string, dispatched bool) {
	ctx = cloud115.WithTransferSource(ctx, "ongoing_follow")
	searchSeason := req.Season
	if searchSeason <= 0 {
		searchSeason = 1
	}
	epSummary := formatEpisodeListCompact(missingAired)
	deps := s.autoDispatchDeps()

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
				// Only suppress lastSlug when the exact same missing episode batch is still pending
				// (or legacy rows had empty lastEpisodes); once newly-aired episodes advance epSummary,
				// allow the same ongoing share slug so per-episode filtering can fetch just the new episodes.
				if candSlug != "" && candSlug == lastSlug && (lastEpisodes == "" || lastEpisodes == epSummary) {
					continue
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
					row["target_episodes"] = slices.Clone(missingAired)
					if deps.TransferHDHive != nil {
						receipt, tErr = deps.TransferHDHive(ctx, row, "tv", false)
					} else if s.fbzSync.transfer != nil {
						receipt, tErr = s.fbzSync.transfer(ctx, row)
					}
				}
				if tErr == nil && receipt != nil && receipt["dry_run"] != true &&
					(receipt["transferred"] == true || receipt["submitted"] == true || receipt["already_transferred"] == true) {
					label := fbzProviderName(prov)
					msg := fmt.Sprintf("自动追更已通过 %s 转存新集（S%02d %s），等待入库", label, searchSeason, epSummary)
					if deps.SendTransferNotice != nil {
						deps.SendTransferNotice(ctx, label+" 115 追更", req.Title, req.Title, searchSeason, true, msg)
					}
					return prov, candSlug, msg, true
				}
			}
		}
	}

	// 2. HHKan -> 115 offline.
	if deps.SearchAndOfflineHHKan != nil {
		settings, _ := s.getAutoSettingsCompat(ctx)
		blocked := collectBlockedTokens(settings)
		if hit, err := deps.SearchAndOfflineHHKan(ctx, "tv", req.Title, req.Year, searchSeason, blocked, false); err == nil && hit != nil {
			msg := fmt.Sprintf("自动追更已通过 好好看 离线新集（S%02d %s），等待入库", searchSeason, epSummary)
			if deps.SendTransferNotice != nil {
				deps.SendTransferNotice(ctx, "好好看 115 追更", hit.Title, req.Title, searchSeason, true, msg)
			}
			return resources.HHKan, hit.Slug, msg, true
		}
	}

	// 3. TG Channel Monitor -> 115 transfer.
	if deps.SearchAndTransferTG != nil {
		if hit, err := deps.SearchAndTransferTG(ctx, req.TMDBID, "tv", req.Title, req.Year, searchSeason, false); err == nil && hit != nil {
			msg := fmt.Sprintf("自动追更已通过 TG 频道转存新集（S%02d %s），等待入库", searchSeason, epSummary)
			if deps.SendTransferNotice != nil {
				deps.SendTransferNotice(ctx, "TG 115 追更", hit.Title, req.Title, searchSeason, true, msg)
			}
			return resources.TGMonitor, hit.Slug, msg, true
		}
	}

	// 4. MoviePilot subscription fallback.
	if deps.PushMoviePilot != nil {
		if mpMsg, err := deps.PushMoviePilot(ctx, "tv", req.TMDBID, req.Title, req.Year, searchSeason); err == nil {
			msg := fmt.Sprintf("网盘暂未命中新集（S%02d %s），已推送 MoviePilot 追更：%s", searchSeason, epSummary, firstNonEmptyStr(mpMsg, "已订阅"))
			return "moviepilot", "", msg, true
		}
	}

	return "", "", fmt.Sprintf("检测到新缺集（S%02d %s），暂未匹配到可用资源，稍后自动重试", searchSeason, epSummary), false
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
