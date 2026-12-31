package community

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/emby"
)

const (
	autoDispatcherPollInterval = 3 * time.Second
	autoApproveSweepInterval   = 15 * time.Second
	autoDispatchModeCloudFirst = "cloud_first"
	autoDispatchModeMPFirst    = "mp_first"
	autoDispatchModeCloudOnly  = "cloud_only"
	autoDispatchModeMPOnly     = "mp_only"
)

var shareSizeRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(tb|t|gb|g|mb|m)\b`)

// AutoDispatchCloudHit describes a confirmed cloud/netdisk transfer or offline submission.
type AutoDispatchCloudHit struct {
	Provider        string // "hdhive" | "aiying" | "hhkan" | "tg_monitor"
	Slug            string
	AltSlug         string // optional secondary dedupe key (e.g. "hhkan:mid:<id>")
	Title           string
	TargetCID       string
	Category        string // "电影" | "剧集"
	Score           float64
	Detail          string
	MatchedEpisodes []int
}

// FollowDispatchOptions constrains cloud fallback selection during ongoing_follow
// so only resources proven to cover missing episodes (without re-dispatching prior
// slugs or downgrading already-present higher-resolution episodes) are selected.
type FollowDispatchOptions struct {
	TargetEpisodes        []int
	PresentEpisodes       []int
	PresentEpisodeHeights map[int]int
	SeriesEnded           bool
	SkipSlugs             map[string]struct{}
	SkipSlugEpisodes      map[string]map[int]struct{}
}

// AutoDispatchDeps injects the external capabilities consumed by the unified
// request auto-dispatcher (cloud netdisk first -> MoviePilot fallback).
type AutoDispatchDeps struct {
	// TransferHDHive unlocks & transfers a vetted HDHive candidate row into a categorized 115 folder,
	// enforcing configured points and unlock rate limits.
	TransferHDHive              func(ctx context.Context, row map[string]any, mediaType string, dryRun bool) (map[string]any, error)
	SearchAndOfflineHHKan       func(ctx context.Context, mediaType, title, year string, season int, blocked []string, dryRun bool) (*AutoDispatchCloudHit, error)
	SearchAndOfflineHHKanFollow func(ctx context.Context, title, year string, season int, blocked []string, opts FollowDispatchOptions, dryRun bool) (*AutoDispatchCloudHit, error)
	SearchAndTransferTG         func(ctx context.Context, tmdbID int64, mediaType, title, year string, season int, dryRun bool) (*AutoDispatchCloudHit, error)
	SearchAndTransferTGFollow   func(ctx context.Context, tmdbID int64, title, year string, season int, opts FollowDispatchOptions, dryRun bool) (*AutoDispatchCloudHit, error)
	SearchAndTransferUnified    func(ctx context.Context, tmdbID int64, mediaType, title, year string, season int, blocked []string, dryRun bool) (*AutoDispatchCloudHit, error)
	PushMoviePilot              func(ctx context.Context, mediaType string, tmdbID int64, title, year string, season int) (string, error)
	SendTransferNotice          func(ctx context.Context, providerLabel, displayTitle, searchTitle string, season int, ok bool, detail string)
}

type autoDispatcherRuntime struct {
	mu        sync.Mutex
	enqueueMu sync.Mutex
	deps      AutoDispatchDeps
	cancel    context.CancelFunc
	done      chan struct{}
	wake      chan struct{}
	running   bool
}

// AttachAutoDispatcher wires external providers for the request auto-dispatch worker.
func (s *Service) AttachAutoDispatcher(deps AutoDispatchDeps) {
	if s == nil {
		return
	}
	s.autoDisp.mu.Lock()
	s.autoDisp.deps = deps
	s.autoDisp.mu.Unlock()
}

// AttachUnifiedAutoDispatchFallback wires the optional subscription-center resourcehub
// site-source fallback onto an already-configured auto-dispatcher.
func (s *Service) AttachUnifiedAutoDispatchFallback(fn func(ctx context.Context, tmdbID int64, mediaType, title, year string, season int, blocked []string, dryRun bool) (*AutoDispatchCloudHit, error)) {
	if s == nil {
		return
	}
	s.autoDisp.mu.Lock()
	s.autoDisp.deps.SearchAndTransferUnified = fn
	s.autoDisp.mu.Unlock()
}

// StartAutoDispatcher launches the background auto-dispatch & auto-approve loop
// and recovers any orphaned general "processing" jobs left over from a prior crash.
func (s *Service) StartAutoDispatcher(parent context.Context) {
	if s == nil {
		return
	}
	s.autoDisp.mu.Lock()
	if s.autoDisp.running {
		s.autoDisp.mu.Unlock()
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	s.autoDisp.cancel = cancel
	s.autoDisp.done = done
	s.autoDisp.wake = wake
	s.autoDisp.running = true
	s.autoDisp.mu.Unlock()

	s.recoverStaleGeneralAutoJobs(ctx)

	go s.runAutoDispatcherLoop(ctx, done, wake)
	if s.logger != nil {
		s.logger.Info("求片自动接单与自动审批执行器已启动")
	}
}

// recoverStaleGeneralAutoJobs resets orphaned general "processing" jobs back to
// "queued" on startup so a mid-flight restart never permanently locks a ticket.
func (s *Service) recoverStaleGeneralAutoJobs(ctx context.Context) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		for _, j := range cs.autoJobs {
			if j.Status != "processing" {
				continue
			}
			src := anyToString(j.Details["source"])
			if strings.HasPrefix(src, QuickImportSourcePrefix+":") || j.Provider == "downloader" || j.RequestType == "episode_download" {
				continue
			}
			j.Status = "queued"
			j.UpdatedAt = nowStr
		}
		cs.mu.Unlock()
		return
	}
	s.store.writeMu.Lock()
	_, _ = s.store.writer.ExecContext(ctx, `
		UPDATE request_auto_jobs
		SET status = 'queued', updated_at = ?
		WHERE status = 'processing'
		  AND COALESCE(provider,'') != 'downloader'
		  AND COALESCE(request_type,'') != 'episode_download'
		  AND COALESCE(details,'') NOT LIKE '%"user_quick_import:%'`, nowStr)
	s.store.writeMu.Unlock()
}

// StopAutoDispatcher gracefully stops the background auto-dispatch loop.
func (s *Service) StopAutoDispatcher() {
	if s == nil {
		return
	}
	s.autoDisp.mu.Lock()
	if !s.autoDisp.running {
		s.autoDisp.mu.Unlock()
		return
	}
	cancel := s.autoDisp.cancel
	done := s.autoDisp.done
	s.autoDisp.running = false
	s.autoDisp.cancel = nil
	s.autoDisp.done = nil
	s.autoDisp.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// WakeAutoDispatcher signals the background dispatcher to check the queue immediately.
func (s *Service) WakeAutoDispatcher() {
	if s == nil {
		return
	}
	s.autoDisp.mu.Lock()
	wake := s.autoDisp.wake
	s.autoDisp.mu.Unlock()
	if wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (s *Service) autoDispatchDeps() AutoDispatchDeps {
	s.autoDisp.mu.Lock()
	defer s.autoDisp.mu.Unlock()
	return s.autoDisp.deps
}

func (s *Service) runAutoDispatcherLoop(ctx context.Context, done chan struct{}, wake <-chan struct{}) {
	defer close(done)
	jobTicker := time.NewTicker(autoDispatcherPollInterval)
	sweepTicker := time.NewTicker(autoApproveSweepInterval)
	libraryTicker := time.NewTicker(libraryArrivalSweepInterval)
	followTicker := time.NewTicker(followPatrolInterval)
	warmStatusTicker := time.NewTicker(autoStatusWarmInterval)
	defer jobTicker.Stop()
	defer sweepTicker.Stop()
	defer libraryTicker.Stop()
	defer followTicker.Stop()
	defer warmStatusTicker.Stop()

	s.setAutoStatusWorkerContext(ctx)
	s.reconcileActiveRequestsWithLibrary(ctx)
	s.patrolFollowingRequests(ctx)
	s.maybeSweepPendingAutoApprove(ctx)
	s.RunAutoDispatcherOnce(ctx)
	go s.warmActiveAutoStatuses(ctx)

	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			for ctx.Err() == nil && s.RunAutoDispatcherOnce(ctx) {
			}
		case <-jobTicker.C:
			s.RunAutoDispatcherOnce(ctx)
		case <-sweepTicker.C:
			s.maybeSweepPendingAutoApprove(ctx)
		case <-libraryTicker.C:
			s.reconcileActiveRequestsWithLibrary(ctx)
			s.patrolWaitingLibraryTransfers(ctx)
		case <-followTicker.C:
			s.patrolFollowingRequests(ctx)
		case <-warmStatusTicker.C:
			s.warmActiveAutoStatuses(ctx)
		}
	}
}

// RunAutoDispatcherOnce claims and executes at most one general (non-quick-import)
// queued job from request_auto_jobs. Returns true when a job was processed.
func (s *Service) RunAutoDispatcherOnce(ctx context.Context) bool {
	if s == nil || ctx.Err() != nil {
		return false
	}
	defer func() {
		if r := recover(); r != nil && s.logger != nil {
			s.logger.Error("自动接单任务发生异常", "panic", fmt.Sprint(r))
		}
	}()
	job, err := s.nextGeneralAutoJob(ctx)
	if err != nil || job == nil {
		return false
	}
	if !s.claimGeneralAutoJob(ctx, job.ID) {
		return false
	}
	s.processAutoDispatchJob(ctx, job)
	return true
}

// nextGeneralAutoJob selects the oldest queued general auto-dispatch job directly
// in SQL so non-general rows (user_quick_import / episode_download) can never
// cause head-of-line starvation.
func (s *Service) nextGeneralAutoJob(ctx context.Context) (*AutoRequestJob, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		var best *AutoRequestJob
		for _, j := range cs.autoJobs {
			if j.Status != "queued" {
				continue
			}
			source := anyToString(j.Details["source"])
			if strings.HasPrefix(source, QuickImportSourcePrefix+":") || j.RequestType == "episode_download" || j.Provider == "downloader" {
				continue
			}
			if best == nil || j.ID < best.ID {
				best = j
			}
		}
		if best == nil {
			return nil, nil
		}
		return cloneAutoRequestJob(best), nil
	}
	var j AutoRequestJob
	var detRaw string
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT id, dedupe_key, tmdb_id, season, media_type, title, year, request_type, episodes,
		       provider, status, selected_slug, selected_title, COALESCE(selected_score,0), attempts,
		       details, error_message, COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM request_auto_jobs
		WHERE status = 'queued'
		  AND COALESCE(provider,'') != 'downloader'
		  AND COALESCE(request_type,'') != 'episode_download'
		  AND COALESCE(details,'') NOT LIKE '%"user_quick_import:%'
		ORDER BY id ASC LIMIT 1`).Scan(
		&j.ID, &j.DedupeKey, &j.TMDBID, &j.Season, &j.MediaType, &j.Title, &j.Year,
		&j.RequestType, &j.Episodes, &j.Provider, &j.Status, &j.SelectedSlug, &j.SelectedTitle,
		&j.SelectedScore, &j.Attempts, &detRaw, &j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt)
	if err != nil {
		return nil, nil
	}
	j.Details = map[string]any{}
	_ = json.Unmarshal([]byte(detRaw), &j.Details)
	return &j, nil
}

func cloneAutoRequestJob(src *AutoRequestJob) *AutoRequestJob {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Details = make(map[string]any, len(src.Details))
	for k, v := range src.Details {
		cp.Details[k] = v
	}
	return &cp
}

func (s *Service) claimGeneralAutoJob(ctx context.Context, id int64) bool {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return false
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		j := cs.autoJobs[id]
		if j == nil || j.Status != "queued" {
			return false
		}
		j.Status = "processing"
		j.Attempts++
		j.UpdatedAt = nowStr
		return true
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	res, err := s.store.writer.ExecContext(ctx, `
		UPDATE request_auto_jobs SET status = 'processing', attempts = attempts + 1, updated_at = ?
		WHERE id = ? AND status = 'queued'`, nowStr, id)
	if err != nil {
		return false
	}
	aff, _ := res.RowsAffected()
	return aff == 1
}

func (s *Service) updateAutoJobFull(ctx context.Context, job *AutoRequestJob) {
	if job == nil || s.ensureCompatSchema(ctx) != nil {
		return
	}
	nowStr := formatSQLiteTime(s.nowFn())
	job.UpdatedAt = nowStr
	if job.Details == nil {
		job.Details = map[string]any{}
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		if cur := cs.autoJobs[job.ID]; cur != nil {
			cs.autoJobs[job.ID] = cloneAutoRequestJob(job)
		}
		cs.mu.Unlock()
		return
	}
	detBytes, _ := json.Marshal(job.Details)
	s.store.writeMu.Lock()
	_, _ = s.store.writer.ExecContext(ctx, `
		UPDATE request_auto_jobs
		SET provider = ?, status = ?, selected_slug = ?, selected_title = ?, selected_score = ?,
		    details = ?, error_message = ?, updated_at = ?
		WHERE id = ?`,
		job.Provider, job.Status, job.SelectedSlug, job.SelectedTitle, job.SelectedScore,
		string(detBytes), job.ErrorMessage, nowStr, job.ID)
	s.store.writeMu.Unlock()
}

// enqueueAutoDispatchRequest atomically checks for an existing job and inserts a
// new queued auto-dispatch job under autoDisp.enqueueMu so concurrent triggers
// (submit / FBZ sync / 15s sweep / batch click) can never enqueue duplicates.
func (s *Service) enqueueAutoDispatchRequest(ctx context.Context, req MediaRequest, source, mode string, forceRequeue bool) (*AutoRequestJob, bool, error) {
	if req.TMDBID <= 0 {
		return nil, false, ErrInvalidArgument
	}
	if req.Status == RequestStatusCompleted || req.Status == RequestStatusRejected || req.Status == 7 {
		return nil, false, nil
	}
	if s.subscriptionRequests != nil && req.Status == 4 {
		return nil, false, nil
	}
	if s.subscriptionOwnsRequest(ctx, req.TMDBID, req.MediaType, req.Season) {
		s.subscriptionRequests.WakeRequestSubscriptions()
		return nil, false, nil
	}

	s.autoDisp.enqueueMu.Lock()
	defer s.autoDisp.enqueueMu.Unlock()

	if latest, found := s.findLatestAutoJob(ctx, req.TMDBID, req.Season); found {
		st := strings.ToLower(strings.TrimSpace(latest.Status))
		if st == "queued" || st == "processing" || st == "hdhive_queued" {
			return &latest, false, nil
		}
		if !forceRequeue {
			if st == "waiting_library" || st == "mp_subscribed" || st == "manual_required" || st == "cancelled" || st == "completed" {
				return &latest, false, nil
			}
		}
	}
	jobStatus := "queued"
	if s.dryRun {
		jobStatus = "dry_run"
	}
	mediaType := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mediaType != "movie" && mediaType != "tv" {
		if req.Season > 0 {
			mediaType = "tv"
		} else {
			mediaType = "movie"
		}
	}
	details := map[string]any{
		"source":        firstNonEmptyStr(source, "auto_dispatch"),
		"mode":          strings.TrimSpace(mode),
		"current_stage": "已加入自动接单队列，优先检索影巢 / 爱影 / 好好看 / TG 网盘资源",
	}
	job, err := s.createAutoJobCompat(ctx, AutoRequestJob{
		DedupeKey:   fmt.Sprintf("%s:%d:%d:%d", firstNonEmptyStr(source, "auto"), req.TMDBID, req.Season, s.nowFn().UnixNano()),
		TMDBID:      req.TMDBID,
		Season:      req.Season,
		MediaType:   mediaType,
		Title:       firstNonEmptyStr(req.Title, fmt.Sprintf("TMDB-%d", req.TMDBID)),
		Year:        req.Year,
		RequestType: firstNonEmptyStr(req.RequestType, "new"),
		Episodes:    req.Episodes,
		Provider:    "auto",
		Status:      jobStatus,
		Details:     details,
	})
	if err != nil {
		return nil, false, err
	}
	s.RecordRequestEvent(ctx, RequestEvent{
		TMDBID:    req.TMDBID,
		Season:    req.Season,
		EventType: "auto_queued",
		Source:    "auto_dispatcher",
		Message:   "已加入自动接单队列（优先查询网盘资源，无资源则推送 MoviePilot）",
		Details:   map[string]any{"job_id": job.ID, "trigger": source, "mode": details["mode"]},
	})
	return job, true, nil
}

func (s *Service) autoApproveEnabled(ctx context.Context) (bool, map[string]any) {
	settings, err := s.getAutoSettingsCompat(ctx)
	if err != nil {
		return false, nil
	}
	return anyToBool(settings["enabled"], false) && anyToBool(settings["auto_approve"], false), settings
}

func requestEligibleForAutoSettings(req MediaRequest, settings map[string]any) bool {
	if req.Status != RequestStatusPending {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(req.RequestType), "update") {
		if !anyToBool(settings["auto_updates"], true) {
			return false
		}
	}
	mt := strings.ToLower(strings.TrimSpace(req.MediaType))
	if mt == "movie" && !anyToBool(settings["auto_movies"], true) {
		return false
	}
	if mt == "tv" && !anyToBool(settings["auto_tv"], true) {
		return false
	}
	return true
}

func (s *Service) maybeSweepPendingAutoApprove(ctx context.Context) int {
	ok, settings := s.autoApproveEnabled(ctx)
	if !ok {
		return 0
	}
	return s.sweepPendingForAutoApprove(ctx, settings)
}

func (s *Service) sweepPendingForAutoApprove(ctx context.Context, settings map[string]any) int {
	pending := RequestStatusPending
	reqs, _, err := s.ListRequests(ctx, RequestFilter{Status: &pending, Limit: maxPageLimit})
	if err != nil || len(reqs) == 0 {
		return 0
	}
	enqueued := 0
	for _, req := range reqs {
		if !requestEligibleForAutoSettings(req, settings) {
			continue
		}
		if _, created, jErr := s.enqueueAutoDispatchRequest(ctx, req, "auto_approve", "", false); jErr == nil && created {
			enqueued++
		}
	}
	if enqueued > 0 {
		s.WakeAutoDispatcher()
	}
	return enqueued
}

func (s *Service) maybeAutoApproveNewRequest(ctx context.Context, req *MediaRequest) {
	if req == nil || req.Status != RequestStatusPending {
		return
	}
	ok, settings := s.autoApproveEnabled(ctx)
	if !ok || !requestEligibleForAutoSettings(*req, settings) {
		return
	}
	if _, created, err := s.enqueueAutoDispatchRequest(ctx, *req, "auto_approve", "", false); err == nil && created {
		s.WakeAutoDispatcher()
	}
}

func resolveAutoDispatchMode(settingsMode, jobMode string) string {
	switch strings.ToLower(strings.TrimSpace(jobMode)) {
	case autoDispatchModeCloudFirst, "hdhive_first":
		return autoDispatchModeCloudFirst
	case autoDispatchModeMPFirst:
		return autoDispatchModeMPFirst
	case autoDispatchModeCloudOnly, "hdhive_only":
		return autoDispatchModeCloudOnly
	case autoDispatchModeMPOnly:
		return autoDispatchModeMPOnly
	}
	switch strings.ToLower(strings.TrimSpace(settingsMode)) {
	case "mp_first":
		return autoDispatchModeMPFirst
	case "hdhive_only", "cloud_only":
		return autoDispatchModeCloudOnly
	case "mp_only":
		return autoDispatchModeMPOnly
	default:
		return autoDispatchModeCloudFirst
	}
}

func (s *Service) processAutoDispatchJob(ctx context.Context, job *AutoRequestJob) {
	if job == nil {
		return
	}
	if job.Details == nil {
		job.Details = map[string]any{}
	}
	req, found := s.findRequestByTMDBSeason(ctx, job.TMDBID, job.Season)
	if !found {
		job.Status = "cancelled"
		job.ErrorMessage = "对应求片工单已不存在"
		job.Details["current_stage"] = job.ErrorMessage
		s.updateAutoJobFull(ctx, job)
		return
	}
	if req.Status == RequestStatusCompleted {
		job.Status = "completed"
		job.Details["current_stage"] = "工单已入库，无需重复接单"
		s.updateAutoJobFull(ctx, job)
		return
	}
	if req.Status == RequestStatusRejected {
		job.Status = "cancelled"
		job.Details["current_stage"] = "工单已拒绝，取消自动接单"
		s.updateAutoJobFull(ctx, job)
		return
	}
	if s.subscriptionRequests != nil && req.Status == 4 {
		job.Status = "manual_required"
		job.Details["current_stage"] = "工单已转人工，停止自动接单"
		s.updateAutoJobFull(ctx, job)
		return
	}
	if s.subscriptionRequests != nil && req.Status == RequestStatusPending && !s.dryRun && !boolFromAny(job.Details["dry_run"]) {
		updated, err := s.adminUpdateRequestStatus(ctx, strconv.FormatInt(req.ID, 10), UpdateRequestStatusInput{Status: RequestStatusApproved})
		if err == nil && updated != nil {
			req = updated
		} else {
			job.Status = "manual_required"
			job.ErrorMessage = "求片审批或订阅桥接暂未完成"
			s.updateAutoJobFull(ctx, job)
			return
		}
	}
	if s.subscriptionOwnsRequest(ctx, req.TMDBID, req.MediaType, req.Season) {
		job.Status = "subscription_managed"
		job.Details["current_stage"] = "已交由订阅中心巡检"
		s.updateAutoJobFull(ctx, job)
		s.subscriptionRequests.WakeRequestSubscriptions()
		return
	}
	if req.Status == 7 {
		job.Status = "waiting_library"
		job.Details["current_stage"] = "工单已处于待入库状态，跳过重复转存"
		s.updateAutoJobFull(ctx, job)
		return
	}

	settings, _ := s.getAutoSettingsCompat(ctx)
	mode := resolveAutoDispatchMode(anyToString(settings["provider_mode"]), anyToString(job.Details["mode"]))
	if job.Title == "" {
		job.Title = req.Title
	}
	if job.Year == "" {
		job.Year = req.Year
	}
	mediaType := normalizeQuickMediaType(firstNonEmptyStr(job.MediaType, req.MediaType))
	job.MediaType = mediaType
	dryRun := s.dryRun || boolFromAny(job.Details["dry_run"])

	var errs []string
	tryCloud := func() bool {
		job.Details["current_stage"] = "正在检索网盘资源（影巢 / 爱影 / 好好看 / TG）..."
		s.updateAutoJobFull(ctx, job)
		hit, cloudErrs := s.tryAutoDispatchCloud(ctx, job, settings, dryRun)
		errs = append(errs, cloudErrs...)
		if hit == nil {
			return false
		}
		s.finalizeAutoDispatchCloudHit(ctx, job, req, settings, hit, dryRun)
		return true
	}

	tryMP := func() bool {
		if dryRun {
			job.Provider = "moviepilot"
			job.Status = "dry_run"
			job.SelectedTitle = job.Title
			job.ErrorMessage = ""
			job.Details["current_stage"] = "dry-run: 网盘未命中，将推送至 MoviePilot 订阅"
			s.updateAutoJobFull(ctx, job)
			return true
		}
		job.Details["current_stage"] = "网盘未命中可用资源，正在推送 MoviePilot 订阅..."
		s.updateAutoJobFull(ctx, job)
		msg, err := s.tryAutoDispatchMoviePilot(ctx, job)
		if err != nil {
			errs = append(errs, "MoviePilot: "+err.Error())
			return false
		}
		s.finalizeAutoDispatchMoviePilot(ctx, job, req, msg)
		return true
	}

	var handled bool
	switch mode {
	case autoDispatchModeMPOnly:
		handled = tryMP()
	case autoDispatchModeCloudOnly:
		handled = tryCloud()
	case autoDispatchModeMPFirst:
		handled = tryMP()
		if !handled {
			handled = tryCloud()
		}
	default:
		handled = tryCloud()
		if !handled {
			handled = tryMP()
		}
	}

	if handled {
		return
	}

	reason := "未匹配到可用网盘资源且 MoviePilot 推送未成功，已转人工处理"
	if len(errs) > 0 {
		reason = truncateRunes(strings.Join(errs, "；"), 400)
	}
	job.Status = "manual_required"
	job.ErrorMessage = reason
	job.Details["current_stage"] = "自动接单未命中，已转人工队列"
	s.updateAutoJobFull(ctx, job)

	// When an auto-approve run falls back to manual_required, advance pending (0) -> manual (4)
	// so the ticket exits the "待审批" queue cleanly instead of lingering there.
	if !dryRun && req.Status == RequestStatusPending && anyToString(job.Details["source"]) == "auto_approve" {
		_, _ = s.UpdateRequestStatus(ctx, fmt.Sprintf("%d:%d", job.TMDBID, job.Season), UpdateRequestStatusInput{
			Status:       4,
			AssigneeName: "自动接单",
		})
	}

	s.RecordRequestEvent(ctx, RequestEvent{
		TMDBID:    job.TMDBID,
		Season:    job.Season,
		EventType: "auto_manual_required",
		Source:    "auto_dispatcher",
		Message:   reason,
		Details:   map[string]any{"job_id": job.ID, "mode": mode},
	})

	if !dryRun && anyToBool(settings["notify_admin"], true) {
		if deps := s.autoDispatchDeps(); deps.SendTransferNotice != nil {
			deps.SendTransferNotice(ctx, "自动接单", job.Title, job.Title, job.Season, false, reason)
		}
	}
}

func (s *Service) tryAutoDispatchCloud(ctx context.Context, job *AutoRequestJob, settings map[string]any, dryRun bool) (*AutoDispatchCloudHit, []string) {
	deps := s.autoDispatchDeps()
	var notes []string
	ctx = cloud115.WithTransferSource(ctx, "request_auto_dispatch")
	blockedTokens := collectBlockedTokens(settings)
	searchSeason := job.Season
	if job.MediaType == "tv" && searchSeason <= 0 {
		searchSeason = 1
	}

	// 1. 影巢 (HDHive) / 爱影 (Aiying)
	if s.resourceRouter != nil {
		hit, note := s.tryAutoDispatchRouter(ctx, job, searchSeason, settings, blockedTokens, deps, dryRun)
		if hit != nil {
			return hit, notes
		}
		if note != "" {
			notes = append(notes, note)
		}
	}

	// 2. 好好看 (HHKan) -> 115 离线下载
	if deps.SearchAndOfflineHHKan != nil {
		job.Details["current_stage"] = "正在检索好好看资源..."
		s.updateAutoJobFull(ctx, job)
		hit, err := deps.SearchAndOfflineHHKan(ctx, job.MediaType, job.Title, job.Year, searchSeason, blockedTokens, dryRun)
		if err != nil {
			notes = append(notes, "好好看: "+err.Error())
		} else if hit != nil {
			return hit, notes
		}
	}

	// 3. TG 频道监控资源 (tg_channel_monitor_state + studio_tg_items) -> 115 转存
	if deps.SearchAndTransferTG != nil {
		job.Details["current_stage"] = "正在检索 TG 频道监控资源..."
		s.updateAutoJobFull(ctx, job)
		hit, err := deps.SearchAndTransferTG(ctx, job.TMDBID, job.MediaType, job.Title, job.Year, searchSeason, dryRun)
		if err != nil {
			notes = append(notes, "TG监控: "+err.Error())
		} else if hit != nil {
			return hit, notes
		}
	}

	// 4. 订阅中心已开启的其他站点源兜底寻源与合规转存
	if deps.SearchAndTransferUnified != nil {
		job.Details["current_stage"] = "正在检索订阅中心已开启的其他资源源..."
		s.updateAutoJobFull(ctx, job)
		hit, err := deps.SearchAndTransferUnified(ctx, job.TMDBID, job.MediaType, job.Title, job.Year, searchSeason, blockedTokens, dryRun)
		if err != nil {
			notes = append(notes, "订阅中心资源源: "+err.Error())
		} else if hit != nil {
			return hit, notes
		}
	}

	return nil, notes
}

func (s *Service) tryAutoDispatchRouter(ctx context.Context, job *AutoRequestJob, searchSeason int, settings map[string]any, blockedTokens []string, deps AutoDispatchDeps, dryRun bool) (*AutoDispatchCloudHit, string) {
	router := *s.resourceRouter
	accept := router.AcceptHDHive
	allowUnknownSeason := anyToBool(settings["allow_unknown_season"], false)
	router.AcceptHDHive = func(q resources.Query, item map[string]any) bool {
		if !hdhive115Resource(item) {
			return false
		}
		if allowUnknownSeason || accept == nil {
			return true
		}
		return accept(q, item)
	}

	res := router.Search(ctx, resources.Query{
		Automatic: true,
		AllowPack: true,
		TMDBID:    int(job.TMDBID),
		MediaType: job.MediaType,
		Title:     job.Title,
		Season:    searchSeason,
		Limit:     20,
	})
	if len(res.Items) == 0 {
		return nil, "影巢/爱影未找到匹配资源"
	}

	qualityProfile := strings.ToLower(strings.TrimSpace(anyToString(settings["quality_profile"])))
	minScore := float64(anyToInt(settings["minimum_score"], 60))
	if minScore < 0 {
		minScore = 0
	}
	if minScore > 100 {
		minScore = 100
	}
	maxSizeGB := float64(anyToInt(settings["max_movie_size_gb"], 0))
	if job.MediaType == "tv" {
		maxSizeGB = float64(anyToInt(settings["max_tv_size_gb"], 0))
	}

	type scoredCandidate struct {
		item     map[string]any
		score    float64
		features []string
		title    string
		size     string
		points   any
	}
	candidates := make([]scoredCandidate, 0, len(res.Items))
	filteredDiag := make([]map[string]any, 0, 5)
	appendFiltered := func(title, size string, points any, reason string) {
		if len(filteredDiag) < 5 {
			filteredDiag = append(filteredDiag, map[string]any{
				"title":   title,
				"size":    size,
				"points":  points,
				"reasons": []string{reason},
			})
		}
	}

	for _, item := range res.Items {
		title := firstNonEmptyStr(anyToString(item["title"]), anyToString(item["name"]), job.Title)
		remark := anyToString(item["remark"])
		size := firstNonEmptyStr(anyToString(item["share_size"]), anyToString(item["size"]))
		haystack := strings.ToLower(title + " " + remark + " " + joinAnyStrings(item["video_resolution"]) + " " + joinAnyStrings(item["source"]))

		if hit := firstMatchedToken(haystack, blockedTokens); hit != "" {
			appendFiltered(title, size, item["unlock_points"], "命中屏蔽词: "+hit)
			continue
		}
		if maxSizeGB > 0 {
			if gb, ok := parseShareSizeGB(size); ok && gb > maxSizeGB {
				appendFiltered(title, size, item["unlock_points"], fmt.Sprintf("体积超限 (%.1fGB > %.0fGB)", gb, maxSizeGB))
				continue
			}
		}

		score, features := scoreCloudCandidate(item, haystack, qualityProfile)
		if score < minScore {
			appendFiltered(title, size, item["unlock_points"], fmt.Sprintf("低于最低评分 (%.0f < %.0f)", score, minScore))
			continue
		}
		candidates = append(candidates, scoredCandidate{
			item:     item,
			score:    score,
			features: features,
			title:    title,
			size:     size,
			points:   item["unlock_points"],
		})
	}

	slices.SortFunc(candidates, func(a, b scoredCandidate) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		return 0
	})

	candDiag := make([]map[string]any, 0, min(5, len(candidates)))
	for i := 0; i < len(candidates) && i < 5; i++ {
		c := candidates[i]
		candDiag = append(candDiag, map[string]any{
			"title":    c.title,
			"score":    c.score,
			"size":     c.size,
			"points":   c.points,
			"features": c.features,
		})
	}
	job.Details["hdhive_diagnostics"] = map[string]any{
		"candidate_count": len(candidates),
		"filtered_count":  len(filteredDiag),
		"minimum_score":   minScore,
		"candidates":      candDiag,
		"filtered":        filteredDiag,
	}

	if len(candidates) == 0 {
		return nil, "影巢/爱影候选资源全部被安全规则或最低评分过滤"
	}

	maxAttempts := min(3, len(candidates))
	var lastNote string
	for i := 0; i < maxAttempts; i++ {
		best := candidates[i]
		slug := strings.TrimSpace(anyToString(best.item["slug"]))
		provider := firstNonEmptyStr(anyToString(best.item["provider"]), res.MatchedProvider, resources.HDHive)
		if slug == "" {
			lastNote = "影巢/爱影候选资源缺少 slug"
			continue
		}

		var receipt map[string]any
		var err error
		if provider == resources.Aiying || strings.HasPrefix(slug, "aiying:") {
			if s.transferAiying == nil {
				lastNote = "爱影转存未配置"
				continue
			}
			receipt, err = s.transferAiying(ctx, slug, dryRun)
		} else {
			if deps.TransferHDHive == nil {
				lastNote = "影巢转存未配置"
				continue
			}
			transferRow := make(map[string]any, len(best.item)+3)
			for k, v := range best.item {
				transferRow[k] = v
			}
			if job.TMDBID > 0 {
				transferRow["tmdb_id"] = job.TMDBID
			}
			if strings.TrimSpace(job.Title) != "" {
				transferRow["media_title"] = job.Title
			}
			if strings.TrimSpace(job.Year) != "" {
				transferRow["year"] = job.Year
			}
			receipt, err = deps.TransferHDHive(ctx, transferRow, job.MediaType, dryRun)
		}
		if err != nil {
			lastNote = fmt.Sprintf("%s转存失败: %s", autoProviderDisplayName(provider), err.Error())
			if errors.Is(err, resources.RateLimited) || errors.Is(err, resources.QuotaExhausted) {
				break
			}
			continue
		}
		if !dryRun && receipt["transferred"] != true && receipt["submitted"] != true && receipt["already_transferred"] != true {
			lastNote = fmt.Sprintf("%s未返回转存确认回执", autoProviderDisplayName(provider))
			continue
		}

		return &AutoDispatchCloudHit{
			Provider:  provider,
			Slug:      slug,
			Title:     best.title,
			TargetCID: anyToString(receipt["target_cid"]),
			Category:  anyToString(receipt["category"]),
			Score:     best.score,
			Detail:    firstNonEmptyStr(anyToString(receipt["message"]), autoProviderDisplayName(provider)+"资源已转存至 115，等待媒体入库"),
		}, ""
	}
	return nil, firstNonEmptyStr(lastNote, "影巢/爱影候选资源转存均未成功")
}

func (s *Service) tryAutoDispatchMoviePilot(ctx context.Context, job *AutoRequestJob) (string, error) {
	deps := s.autoDispatchDeps()
	if deps.PushMoviePilot == nil {
		return "", fmt.Errorf("MoviePilot 未配置")
	}
	return deps.PushMoviePilot(ctx, job.MediaType, job.TMDBID, job.Title, job.Year, job.Season)
}

func (s *Service) finalizeAutoDispatchCloudHit(ctx context.Context, job *AutoRequestJob, req *MediaRequest, settings map[string]any, hit *AutoDispatchCloudHit, dryRun bool) {
	providerLabel := autoProviderDisplayName(hit.Provider)
	stage := fmt.Sprintf("已通过 %s 转存至 115", providerLabel)
	if hit.Category != "" {
		stage += "（" + hit.Category + "）"
	}
	stage += "，等待媒体入库"
	if dryRun {
		stage = "dry-run: " + stage
	}

	if !dryRun {
		_ = s.MarkRequestWaitingLibrary(ctx, job.TMDBID, job.Season)
		s.mirrorFBZAutoDispatch(ctx, job.TMDBID, job.Season, hit.Provider, hit.TargetCID, true)
	}

	job.Provider = hit.Provider
	job.Status = ternaryStr(dryRun, "dry_run", "waiting_library")
	job.SelectedSlug = hit.Slug
	job.SelectedTitle = hit.Title
	job.SelectedScore = int(hit.Score)
	job.ErrorMessage = ""
	job.Details["current_stage"] = stage
	job.Details["target_cid"] = hit.TargetCID
	job.Details["category"] = hit.Category
	s.updateAutoJobFull(ctx, job)

	toStatus := 7
	fromStatus := req.Status
	s.RecordRequestEvent(ctx, RequestEvent{
		TMDBID:     job.TMDBID,
		Season:     job.Season,
		EventType:  "auto_resource_selected",
		FromStatus: &fromStatus,
		ToStatus:   &toStatus,
		Source:     "auto_dispatcher",
		ActorName:  "自动接单",
		Message:    stage + "：" + hit.Title,
		Details: map[string]any{
			"job_id":     job.ID,
			"provider":   hit.Provider,
			"slug":       hit.Slug,
			"target_cid": hit.TargetCID,
			"category":   hit.Category,
		},
	})

	if !dryRun && anyToBool(settings["notify_admin"], true) {
		if deps := s.autoDispatchDeps(); deps.SendTransferNotice != nil {
			deps.SendTransferNotice(ctx, providerLabel+" 115", hit.Title, job.Title, job.Season, true, hit.Detail)
		}
	}
}

func (s *Service) finalizeAutoDispatchMoviePilot(ctx context.Context, job *AutoRequestJob, req *MediaRequest, detail string) {
	if _, err := s.UpdateRequestStatus(ctx, fmt.Sprintf("%d:%d", job.TMDBID, job.Season), UpdateRequestStatusInput{
		Status:       RequestStatusApproved,
		AssigneeName: "自动接单",
	}); err != nil && s.logger != nil {
		s.logger.Warn("自动接单更新 MP 订阅状态失败", "tmdb_id", job.TMDBID, "season", job.Season, "error", err.Error())
	}
	s.mirrorFBZAutoDispatch(ctx, job.TMDBID, job.Season, "moviepilot", "", false)

	stage := firstNonEmptyStr(detail, "网盘未命中，已自动推送至 MoviePilot 订阅")
	job.Provider = "moviepilot"
	job.Status = "mp_subscribed"
	job.SelectedTitle = job.Title
	job.ErrorMessage = ""
	job.Details["current_stage"] = stage
	s.updateAutoJobFull(ctx, job)

	toStatus := RequestStatusApproved
	fromStatus := req.Status
	s.RecordRequestEvent(ctx, RequestEvent{
		TMDBID:     job.TMDBID,
		Season:     job.Season,
		EventType:  "auto_mp_subscribed",
		FromStatus: &fromStatus,
		ToStatus:   &toStatus,
		Source:     "auto_dispatcher",
		ActorName:  "自动接单",
		Message:    stage,
		Details:    map[string]any{"job_id": job.ID, "provider": "moviepilot"},
	})
}

// mirrorFBZAutoDispatch serializes via beginFBZOperation (fbzSync.runMu) and
// mirrors an auto-dispatch outcome onto any linked FBZ native request without
// overwriting MP-subscribed tickets to status=7 or triggering duplicate FBZ sync searches.
func (s *Service) mirrorFBZAutoDispatch(ctx context.Context, tmdbID int64, season int, provider, targetCID string, isCloud bool) {
	if s.fbzSync.client == nil || !s.store.hasSQL() || s.fbzDryRun(ctx) {
		return
	}
	opCtx, end, err := s.beginFBZOperation(ctx, true)
	if err != nil {
		return
	}
	defer end()

	ticketFilter := fbzOwnedTicket
	if s.subscriptionRequests != nil {
		ticketFilter = fbzAutomaticTicket + " AND local_status != 'manual_required'"
	}
	states, err := s.readFBZRequests(opCtx, "WHERE tmdb_id=? AND ticket_season=? AND "+ticketFilter, tmdbID, season)
	if err != nil || len(states) == 0 {
		return
	}
	cfg, _ := s.fbzConfig(opCtx)
	var liveByID map[string]emby.FBZRequest
	liveLoaded := false
	for i := range states {
		st := &states[i]
		if fbzTerminalStatus(st.FBZStatus) {
			continue
		}
		if !liveLoaded {
			if live, liveErr := s.fetchLiveFBZRequestStatuses(opCtx); liveErr == nil {
				liveByID = live
			}
			liveLoaded = true
		}
		if liveReq, ok := liveByID[st.FBZRequestID]; ok {
			if fbzTerminalStatus(liveReq.Status) {
				_ = s.convergeFBZTerminalState(opCtx, st, liveReq)
				continue
			}
			if liveReq.TMDBID == st.Request.TMDBID && liveReq.MediaType == st.Request.MediaType {
				st.Request = liveReq
			}
			st.FBZStatus = liveReq.Status
			st.LastSyncedAt = formatSQLiteTime(s.nowFn())
		}
		if st.FBZStatus == "pending" {
			if err := s.fbzSync.client.ApproveFBZRequest(opCtx, st.FBZRequestID, "MediaHub 自动审批通过"); err == nil {
				st.FBZStatus = "approved"
			}
		}
		st.AdminIntent = ""
		st.LastError = ""
		st.MatchedProvider = provider
		if isCloud {
			if st.FBZStatus == "approved" {
				note := "MediaHub 自动接单已通过 " + autoProviderDisplayName(provider) + " 转存至 115，等待入库"
				if err := s.fbzSync.client.MarkFBZRequestProcessing(opCtx, st.FBZRequestID, note); err == nil {
					st.FBZStatus = "processing"
				}
			}
			st.LocalStatus = "waiting_library"
			st.TransferTarget = firstNonEmptyStr(targetCID, "/115转存")
			cooldown := max(1, cfg.WaitingCooldownHours)
			st.CooldownUntil = formatSQLiteTime(s.nowFn().Add(time.Duration(cooldown) * time.Hour))
		} else {
			// MP subscription: keep FBZ status as approved and local_status as mp_subscribed
			// so projectFBZTicket keeps media_requests.status = 1 and fbzSearchAllowed skips it.
			st.LocalStatus = "mp_subscribed"
		}
		_ = s.saveFBZResult(opCtx, st)
	}
}

func autoProviderDisplayName(provider string) string {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "hdhive":
		return "影巢"
	case "aiying":
		return "爱影"
	case "hhkan":
		return "好好看"
	case "tg_monitor", "tg":
		return "TG 频道"
	case "moviepilot":
		return "MoviePilot"
	default:
		return "网盘"
	}
}

func collectBlockedTokens(settings map[string]any) []string {
	var out []string
	for _, key := range []string{"blocked_keywords", "blocked_video_tags", "blocked_audio_tags"} {
		for _, tok := range stringSliceFromAny(settings[key]) {
			if t := strings.ToLower(strings.TrimSpace(tok)); t != "" {
				out = append(out, t)
			}
		}
	}
	return out
}

func stringSliceFromAny(v any) []string {
	switch xs := v.(type) {
	case []string:
		return xs
	case []any:
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			if s := strings.TrimSpace(anyToString(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if strings.TrimSpace(xs) == "" {
			return nil
		}
		return strings.FieldsFunc(xs, func(r rune) bool { return r == ',' || r == '，' || r == '\n' })
	default:
		return nil
	}
}

func joinAnyStrings(v any) string {
	return strings.Join(stringSliceFromAny(v), " ")
}

func firstMatchedToken(haystack string, tokens []string) string {
	for _, tok := range tokens {
		if tok != "" && strings.Contains(haystack, tok) {
			return tok
		}
	}
	return ""
}

func parseShareSizeGB(raw string) (float64, bool) {
	m := shareSizeRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 3 {
		return 0, false
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val <= 0 {
		return 0, false
	}
	switch strings.ToLower(m[2]) {
	case "tb", "t":
		return val * 1024, true
	case "gb", "g":
		return val, true
	case "mb", "m":
		return val / 1024, true
	default:
		return 0, false
	}
}

func scoreCloudCandidate(item map[string]any, haystack, profile string) (float64, []string) {
	score := 70.0
	features := make([]string, 0, 5)
	if boolFromAny(item["is_unlocked"]) {
		score += 18
		features = append(features, "已解锁")
	} else {
		pts := anyToInt(item["unlock_points"], 0)
		if pts <= 0 {
			score += 12
			features = append(features, "免费")
		} else if pts <= 5 {
			score += 4
		} else if pts > 15 {
			score -= 10
		}
	}
	if boolFromAny(item["is_official"]) {
		score += 6
		features = append(features, "官方")
	}
	if strings.EqualFold(anyToString(item["validate_status"]), "valid") {
		score += 4
	}
	is4K := strings.Contains(haystack, "2160p") || strings.Contains(haystack, "4k")
	is1080 := strings.Contains(haystack, "1080p")
	isRemux := strings.Contains(haystack, "remux")
	switch profile {
	case "space":
		if isRemux {
			score += 10
			features = append(features, "Remux")
		}
		if is4K {
			score += 8
			features = append(features, "4K")
		}
	case "quality":
		if is4K {
			score += 10
			features = append(features, "4K")
		} else if is1080 {
			score += 4
		}
	default:
		if is1080 {
			score += 8
			features = append(features, "1080P")
		} else if is4K {
			score += 4
			features = append(features, "4K")
		}
	}
	if strings.Contains(haystack, "中字") || strings.Contains(haystack, "简中") || strings.Contains(haystack, "简繁") {
		score += 4
		features = append(features, "中字")
	}
	if score > 100 {
		score = 100
	}
	return score, features
}

func (s *Service) findRequestByID(ctx context.Context, id int64) (*MediaRequest, bool) {
	if id <= 0 {
		return nil, false
	}
	reqs, _, err := s.ListRequests(ctx, RequestFilter{Limit: maxPageLimit})
	if err != nil {
		return nil, false
	}
	for i := range reqs {
		if reqs[i].ID == id {
			cp := reqs[i]
			return &cp, true
		}
	}
	return nil, false
}
