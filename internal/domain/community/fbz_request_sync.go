package community

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
	"mediahub-go/internal/gateway/emby"
)

type FBZRequestsClient interface {
	ListFBZRequests(context.Context, string) ([]emby.FBZRequest, error)
	FBZRequestMissingSeasons(context.Context, emby.FBZRequest) ([]int, error)
	ApproveFBZRequest(context.Context, string, string) error
	MarkFBZRequestProcessing(context.Context, string, string) error
	RejectFBZRequest(context.Context, string, string) error
	FulfillFBZRequest(context.Context, string, string) error
}

type fbzSyncConfig struct {
	Enabled                bool `json:"enabled"`
	IntervalMinutes        int  `json:"interval_minutes"`
	AutoProcessApproved    bool `json:"auto_process_approved"`
	MaxRequestsPerRun      int  `json:"max_requests_per_run"`
	WaitingCooldownHours   int  `json:"waiting_cooldown_hours"`
	NoResourceBackoffHours int  `json:"no_resource_backoff_hours"`
	MaxRetries             int  `json:"max_retries"`
	NotifyEnabled          bool `json:"notify_enabled"`
}

const (
	fbzSyncConfigKey         = "fbz_request_sync_config"
	fbzPartialSearchCooldown = 20 * time.Minute
)

func (s *Service) fbzConfig(ctx context.Context) (fbzSyncConfig, error) {
	cfg := fbzSyncConfig{IntervalMinutes: 2, AutoProcessApproved: true, MaxRequestsPerRun: 5,
		WaitingCooldownHours: 6, NoResourceBackoffHours: 12, MaxRetries: 2, NotifyEnabled: true}
	_, err := s.getKVJSON(ctx, fbzSyncConfigKey, &cfg)
	// Built-in automatic sync & approval: always keep auto-processing enabled.
	cfg.Enabled = false
	cfg.AutoProcessApproved = true
	return cfg, err
}

func (c fbzSyncConfig) valid() bool {
	return c.IntervalMinutes >= 1 && c.IntervalMinutes <= 1440 &&
		c.MaxRequestsPerRun >= 1 && c.MaxRequestsPerRun <= 30 &&
		c.WaitingCooldownHours >= 1 && c.WaitingCooldownHours <= 8760 &&
		c.NoResourceBackoffHours >= 1 && c.NoResourceBackoffHours <= 8760 &&
		c.MaxRetries >= 1 && c.MaxRetries <= 30
}

type fbzSyncRun struct {
	hdhiveInsufficientPoints bool
	Trigger                  string                    `json:"trigger"`
	DryRun                   bool                      `json:"dry_run"`
	Started                  time.Time                 `json:"started_at"`
	Finished                 time.Time                 `json:"finished_at"`
	Synced                   int                       `json:"synced"`
	Eligible                 int                       `json:"eligible"`
	Transferred              int                       `json:"transferred"`
	Fulfilled                int                       `json:"fulfilled"`
	NoResource               int                       `json:"no_resource"`
	Manual                   int                       `json:"manual_required"`
	Errors                   int                       `json:"errors"`
	Limit                    string                    `json:"limit,omitempty"`
	Error                    string                    `json:"error,omitempty"`
	ProviderIssues           map[string]resources.Code `json:"provider_issues,omitempty"`
}

const fbzArrivalCapacity = 64

type fbzLibraryArrival struct {
	mediaType string
	tmdbID    int64
	title     string
}

type fbzSyncWorker struct {
	client      FBZRequestsClient
	transfer    func(context.Context, map[string]any) (map[string]any, error)
	cloudDryRun func(context.Context) bool
	hiveDryRun  func(context.Context) bool
	notify      func(context.Context, string) error

	runMu sync.Mutex
	mu    sync.Mutex
	// Cancellation and completion also cover runs initiated by handlers.
	ctx              context.Context
	cancel           context.CancelFunc
	done             chan struct{}
	wake             chan struct{}
	stopped          bool
	running          bool
	last             time.Time
	next             time.Time
	arrivals         chan fbzLibraryArrival
	arrivalsDone     chan struct{}
	pendingArrivals  map[fbzLibraryArrival]struct{}
	requestEvents    chan struct{}
	requestDone      chan struct{}
	pendingEvent     bool
	pendingEventType string
	recentMutations  map[string]time.Time
}

var errFBZSyncBusy = errors.New("FBZ 同步正在运行")

func (s *Service) AttachFBZRequestSync(client FBZRequestsClient,
	transferHDHive func(context.Context, map[string]any) (map[string]any, error),
	cloudDryRun, hiveDryRun func(context.Context) bool, notify func(context.Context, string) error) {
	s.fbzSync.client, s.fbzSync.transfer = client, transferHDHive
	s.fbzSync.cloudDryRun, s.fbzSync.hiveDryRun, s.fbzSync.notify = cloudDryRun, hiveDryRun, notify
}

func (s *Service) StartFBZRequestSync(parent context.Context) {
	w := &s.fbzSync
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done != nil || w.client == nil || !s.store.hasSQL() {
		return
	}
	w.ctx, w.cancel = context.WithCancel(parent)
	w.done, w.wake = make(chan struct{}), make(chan struct{}, 1)
	w.stopped = false
	w.arrivals, w.arrivalsDone = make(chan fbzLibraryArrival, fbzArrivalCapacity), make(chan struct{})
	w.pendingArrivals = make(map[fbzLibraryArrival]struct{})
	w.requestEvents, w.requestDone = make(chan struct{}, 1), make(chan struct{})
	w.pendingEvent = false
	w.pendingEventType = ""
	w.recentMutations = make(map[string]time.Time)
	go s.fbzSyncSchedule(w.ctx, w.done, w.wake)
	go s.consumeFBZLibraryArrivals(w.ctx, w.arrivals, w.arrivalsDone)
	go s.consumeFBZRequestEvents(w.ctx, w.requestEvents, w.requestDone)
}

func (s *Service) StopFBZRequestSync() {
	w := &s.fbzSync
	w.mu.Lock()
	w.stopped = true
	done, arrivalsDone, requestDone := w.done, w.arrivalsDone, w.requestDone
	if w.cancel != nil {
		w.cancel()
	}
	w.mu.Unlock()
	if done != nil {
		<-done
	}
	if arrivalsDone != nil {
		<-arrivalsDone
	}
	if requestDone != nil {
		<-requestDone
	}
	w.runMu.Lock()
	w.runMu.Unlock()
}

// fbzSyncSchedule performs zero blind polling: it sleeps indefinitely unless
// active FBZ requests have a scheduled cooldown_until timestamp, in which case
// it arms a single exact-expiry timer for MIN(cooldown_until).
func (s *Service) fbzSyncSchedule(ctx context.Context, done chan struct{}, wake <-chan struct{}) {
	defer close(done)
	for ctx.Err() == nil {
		nextAt := s.nextFBZRetryAt(ctx)
		var timer *time.Timer
		var tick <-chan time.Time
		w := &s.fbzSync
		w.mu.Lock()
		w.next = nextAt
		if !nextAt.IsZero() {
			delay := nextAt.Sub(s.nowFn())
			if delay < 2*time.Second {
				delay = 2 * time.Second
			}
			timer = time.NewTimer(delay)
			tick = timer.C
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-wake:
		case <-tick:
			_, _ = s.runFBZSync(ctx, false, "cooldown_retry", fbzLibraryArrival{})
		}
		if timer != nil {
			timer.Stop()
		}
	}
	s.fbzSync.mu.Lock()
	s.fbzSync.next = time.Time{}
	s.fbzSync.mu.Unlock()
}

func (s *Service) nextFBZRetryAt(ctx context.Context) time.Time {
	if s == nil || !s.store.hasSQL() {
		return time.Time{}
	}
	var raw string
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT COALESCE(MIN(cooldown_until), '')
		FROM fbz_request_sync_state
		WHERE cooldown_until != ''
		  AND admin_intent = ''
		  AND fbz_status IN ('approved', 'processing')
		  AND local_status IN ('waiting_library', 'no_resource', 'synced')
		  AND `+fbzAutomaticTicket).Scan(&raw)
	if err != nil || strings.TrimSpace(raw) == "" {
		return time.Time{}
	}
	parsed, parseErr := time.Parse(SQLiteTimeLayout, strings.TrimSpace(raw))
	if parseErr != nil {
		if parsedRFC, rErr := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw)); rErr == nil {
			return parsedRFC.UTC()
		}
		return time.Time{}
	}
	return parsed.UTC()
}

func (s *Service) wakeFBZScheduler() {
	if s == nil {
		return
	}
	w := &s.fbzSync
	w.mu.Lock()
	ch := w.wake
	w.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *Service) recordFBZSelfMutation(reqID, status string) {
	reqID = strings.TrimSpace(reqID)
	status = strings.ToLower(strings.TrimSpace(status))
	if s == nil || reqID == "" || status == "" {
		return
	}
	now := s.nowFn()
	w := &s.fbzSync
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.recentMutations == nil {
		w.recentMutations = make(map[string]time.Time)
	}
	for k, ts := range w.recentMutations {
		if now.Sub(ts) > 30*time.Second {
			delete(w.recentMutations, k)
		}
	}
	w.recentMutations[reqID+":"+status] = now
}

func (s *Service) isRecentFBZSelfMutation(reqID, status string) bool {
	reqID = strings.TrimSpace(reqID)
	status = strings.ToLower(strings.TrimSpace(status))
	if s == nil || reqID == "" || status == "" {
		return false
	}
	now := s.nowFn()
	w := &s.fbzSync
	w.mu.Lock()
	defer w.mu.Unlock()
	ts, ok := w.recentMutations[reqID+":"+status]
	if !ok {
		return false
	}
	if now.Sub(ts) > 30*time.Second {
		delete(w.recentMutations, reqID+":"+status)
		return false
	}
	return true
}

func (s *Service) beginFBZOperationTimeout(ctx context.Context, maxWait time.Duration) (context.Context, func(), error) {
	deadline := time.Now().Add(maxWait)
	for {
		opCtx, end, err := s.beginFBZOperation(ctx, false)
		if !errors.Is(err, errFBZSyncBusy) {
			return opCtx, end, err
		}
		if time.Now().After(deadline) {
			return ctx, nil, errFBZSyncBusy
		}
		select {
		case <-ctx.Done():
			return ctx, nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *Service) fbzHDHiveOnlyDryRun(ctx context.Context) bool {
	return s.resourceRouter != nil && s.resourceRouter.Order != nil &&
		s.resourceRouter.Order(ctx) == "hdhive_only" && s.fbzSync.hiveDryRun != nil && s.fbzSync.hiveDryRun(ctx)
}

func (s *Service) fbzDryRun(ctx context.Context) bool {
	w := &s.fbzSync
	return s.dryRun || (w.cloudDryRun != nil && w.cloudDryRun(ctx))
}

func (s *Service) beginFBZOperation(ctx context.Context, wait bool) (context.Context, func(), error) {
	w := &s.fbzSync
	if wait {
		w.runMu.Lock()
	} else if !w.runMu.TryLock() {
		return ctx, nil, errFBZSyncBusy
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || ctx.Err() != nil {
		w.runMu.Unlock()
		return ctx, nil, ErrServiceUnavailable
	}
	operation, cancel := context.WithCancel(ctx)
	stop := func() bool { return false }
	if w.ctx != nil {
		stop = context.AfterFunc(w.ctx, cancel)
	}
	return operation, func() {
		stop()
		cancel()
		w.runMu.Unlock()
	}, nil
}

func (s *Service) runFBZSync(ctx context.Context, dry bool, trigger string, arrival fbzLibraryArrival) (run fbzSyncRun, err error) {
	var pendingAutoApprove []MediaRequest
	defer func() {
		if len(pendingAutoApprove) == 0 {
			return
		}
		for i := range pendingAutoApprove {
			s.maybeAutoApproveNewRequest(context.WithoutCancel(ctx), &pendingAutoApprove[i])
		}
	}()
	ctx, end, err := s.beginFBZOperation(ctx, trigger == "webhook" || trigger == "request_webhook" || trigger == "cooldown_retry")
	if err != nil {
		return run, err
	}
	defer end()
	cfg, err := s.fbzConfig(ctx)
	if err != nil || !cfg.valid() {
		return run, ErrInvalidArgument
	}
	w := &s.fbzSync
	dry = dry || s.fbzDryRun(ctx) || s.fbzHDHiveOnlyDryRun(ctx)
	run = fbzSyncRun{Trigger: trigger, DryRun: dry, Started: s.nowFn().UTC()}
	if trigger == "scheduled" && (!cfg.Enabled || dry) {
		return run, nil
	}
	if (trigger == "webhook" || trigger == "request_webhook" || trigger == "cooldown_retry") && dry {
		return run, nil
	}
	if !dry && (w.client == nil || !s.store.hasSQL()) {
		return run, ErrServiceUnavailable
	}
	var webhookTargets []fbzRequestState
	if trigger == "webhook" {
		webhookTargets, err = s.readFBZRequests(ctx, `WHERE
			`+fbzAutomaticTicket+` AND admin_intent='' AND (fbz_status='processing' OR (fbz_status='approved' AND local_status='waiting_library'))
			AND (?='' OR media_type=?) AND ((? > 0 AND tmdb_id=?) OR (?=0 AND title=? COLLATE NOCASE))
			ORDER BY fbz_request_id LIMIT ?`, arrival.mediaType, arrival.mediaType,
			arrival.tmdbID, arrival.tmdbID, arrival.tmdbID, arrival.title, cfg.MaxRequestsPerRun)
		if err != nil || len(webhookTargets) == 0 {
			return run, err
		}
	}
	w.mu.Lock()
	w.running = true
	w.mu.Unlock()
	defer func() {
		run.Finished = s.nowFn().UTC()
		if err != nil && run.Error == "" {
			run.Error = "FBZ 同步中断，未完成全部工单"
		}
		w.mu.Lock()
		w.running = false
		if !dry {
			w.last = run.Finished
		}
		w.mu.Unlock()
		if !dry {
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if historyErr := s.appendFBZHistory(writeCtx, run); historyErr != nil && err == nil {
				err = historyErr
			}
		}
	}()
	if dry {
		states, readErr := s.readFBZRequests(ctx, "ORDER BY fbz_request_id")
		if readErr != nil {
			return run, readErr
		}
		eligible, readErr := s.readFBZRequests(ctx, "WHERE "+fbzAutomaticTicket)
		for _, st := range eligible {
			if fbzSearchAllowed(cfg, st, s.nowFn()) {
				run.Eligible++
			}
		}
		run.Synced = len(states)
		run.Eligible = min(run.Eligible, cfg.MaxRequestsPerRun)
		return run, readErr
	}
	if trigger == "webhook" {
		var liveByID map[string]emby.FBZRequest
		for i := range webhookTargets {
			st := &webhookTargets[i]
			if s.subscriptionOwnsRequest(ctx, st.Request.TMDBID, st.Request.MediaType, st.ticketSeason) {
				continue
			}
			if err := s.checkFBZInventoryAndFulfill(ctx, cfg, &webhookTargets[i], &run, &liveByID); err != nil {
				return run, err
			}
		}
		return run, nil
	}
	pendingAutoApprove, err = s.syncFBZRequests(ctx, cfg, &run)
	if !dry {
		s.patrolWaitingLibraryTransfers(ctx)
		s.wakeFBZScheduler()
	}
	return run, err
}

func (s *Service) checkFBZInventoryAndFulfill(ctx context.Context, cfg fbzSyncConfig, st *fbzRequestState, run *fbzSyncRun, liveCache *map[string]emby.FBZRequest) error {
	missing, err := s.fbzSync.client.FBZRequestMissingSeasons(ctx, st.Request)
	if err != nil {
		return s.recordFBZInventoryError(ctx, st, run, err)
	}
	if len(missing) == 0 {
		return s.fulfillFBZ(ctx, cfg, st, run, liveCache)
	}
	return nil
}

func (s *Service) recordFBZInventoryError(ctx context.Context, st *fbzRequestState, run *fbzSyncRun, err error) error {
	st.LastError = fbzStatusError("核对 FBZ 媒体库", err)
	run.Errors++
	return s.saveFBZRequest(ctx, st)
}

func fbzSearchAllowed(cfg fbzSyncConfig, st fbzRequestState, now time.Time) bool {
	if st.AdminIntent != "" || !cfg.AutoProcessApproved || st.cooling(now) || st.LocalStatus == "manual_required" || st.LocalStatus == "processing" || st.LocalStatus == "mp_subscribed" {
		return false
	}
	// A processing request is eligible only as a retry of our own confirmed transfer.
	return st.FBZStatus == "approved" ||
		(st.FBZStatus == "processing" && st.TransferTarget != "" &&
			(st.LocalStatus == "waiting_library" || st.LocalStatus == "no_resource"))
}

func fbzStatusError(operation string, err error) string {
	var api *emby.APIError
	if errors.As(err, &api) {
		if api.StatusCode == http.StatusNotFound {
			return operation + "失败：FBZ 接口或求片不存在（HTTP 404）"
		}
		return fmt.Sprintf("%s失败（HTTP %d）", operation, api.StatusCode)
	}
	return operation + "失败"
}

func (s *Service) syncFBZRequests(ctx context.Context, cfg fbzSyncConfig, run *fbzSyncRun) ([]MediaRequest, error) {
	w := &s.fbzSync
	requests, err := w.client.ListFBZRequests(ctx, "")
	if err != nil {
		run.Error = fbzStatusError("读取 FBZ 求片", err)
		return nil, errors.New(run.Error)
	}
	states, err := s.readFBZRequests(ctx, "")
	if err != nil {
		return nil, err
	}
	byID := make(map[string]fbzRequestState, len(states))
	for _, st := range states {
		byID[st.FBZRequestID] = st
	}
	active := make([]fbzRequestState, 0, len(requests))
	var pendingAutoApprove []MediaRequest
	now := s.nowFn()
	for _, incoming := range requests {
		req, valid := normalizeFBZRequest(incoming)
		if !valid {
			run.Errors++
			continue
		}
		st, known := byID[req.ID]
		if !known {
			st = fbzRequestState{FBZRequestID: req.ID, LocalStatus: "synced"}
			if len(req.SeasonNumbers) > 0 {
				st.ticketSeason = req.SeasonNumbers[0]
			}
		} else if st.Request.TMDBID != req.TMDBID || st.Request.MediaType != req.MediaType {
			run.Errors++
			continue
		}
		if st.AdminIntent == req.Status || (st.AdminIntent == "approved" && req.Status == "processing") {
			st.AdminIntent, st.LastError = "", ""
		}
		if st.AdminIntent == "rejected" && req.Status != "rejected" {
			req.RejectReason = st.Request.RejectReason
		}
		st.Request, st.FBZStatus, st.LastSyncedAt = req, req.Status, formatSQLiteTime(now)
		switch req.Status {
		case "fulfilled", "rejected", "cancelled":
			st.LocalStatus, st.CooldownUntil, st.LastError, st.AdminIntent = req.Status, "", "", ""
		case "pending":
			if st.TransferTarget == "" && st.LocalStatus != "processing" && st.LocalStatus != "manual_required" {
				st.LocalStatus, st.CooldownUntil = "synced", ""
			}
		default:
			if slices.Contains([]string{"fulfilled", "rejected", "cancelled"}, st.LocalStatus) {
				st.LocalStatus, st.Attempts, st.MatchedProvider, st.TransferTarget = "synced", 0, "", ""
			}
		}
		previousError := st.LastError
		wasFulfilled := known && byID[req.ID].FBZStatus == "fulfilled"
		if err := s.saveFBZRequest(ctx, &st); err != nil {
			return nil, err
		}
		run.Synced++
		if st.MediaHubRequestID == 0 {
			run.Errors++
			if st.LocalStatus == "manual_required" && previousError != st.LastError {
				run.Manual++
				s.notifyFBZ(ctx, cfg, run, "求片需人工处理：《"+st.Request.Title+"》 "+st.LastError)
			}
		}
		if s.subscriptionRequests != nil && fbzSubscriptionIsolated(st) {
			if err := s.subscriptionRequests.CancelRequestSubscription(ctx, "fbz:"+st.FBZRequestID); err != nil {
				return nil, err
			}
			continue
		}
		if st.MediaHubRequestID == 0 {
			continue
		}
		if err := s.bridgeFBZApproval(ctx, st); err != nil {
			return nil, err
		}
		if req.MediaType == "tv" && req.Status == "fulfilled" && !wasFulfilled {
			s.maybeKeepTVRequestFollowing(ctx, req.TMDBID, st.ticketSeason, req.Title, "fbz_fulfilled")
		}
		if !st.ticketManual && st.AdminIntent == "" && (st.FBZStatus == "approved" || st.FBZStatus == "processing") {
			active = append(active, st)
		} else if !st.ticketManual && st.AdminIntent == "" && st.FBZStatus == "pending" {
			if mhReq, found := s.findRequestByTMDBSeason(ctx, st.Request.TMDBID, st.ticketSeason); found {
				pendingAutoApprove = append(pendingAutoApprove, *mhReq)
			}
		}
	}

	var liveByID map[string]emby.FBZRequest
	for i := range active {
		st := &active[i]
		if s.subscriptionOwnsRequest(ctx, st.Request.TMDBID, st.Request.MediaType, st.ticketSeason) {
			if st.TransferTarget != "" && st.LocalStatus == "waiting_library" && st.FBZStatus == "approved" {
				if err := s.markFBZProcessing(ctx, st, run); err != nil {
					return nil, err
				}
			}
			continue
		}
		missing, err := w.client.FBZRequestMissingSeasons(ctx, st.Request)
		if err != nil {
			if err := s.recordFBZInventoryError(ctx, st, run, err); err != nil {
				return nil, err
			}
			continue
		}
		if len(missing) == 0 {
			if err := s.fulfillFBZ(ctx, cfg, st, run, &liveByID); err != nil {
				return nil, err
			}
			continue
		}
		if st.LocalStatus == "processing" {
			if err := s.flagFBZManual(ctx, cfg, st, run, "上次转存结果待核验"); err != nil {
				return nil, err
			}
			continue
		}
		if st.TransferTarget != "" && st.LocalStatus == "waiting_library" && st.FBZStatus == "approved" {
			if err := s.markFBZProcessing(ctx, st, run); err != nil {
				return nil, err
			}
			if st.FBZStatus != "processing" {
				continue
			}
		}
		// A search limit must not skip inventory checks for later requests.
		if run.Limit != "" || !fbzSearchAllowed(cfg, *st, now) || run.Eligible >= cfg.MaxRequestsPerRun ||
			s.fbzTransferAlreadyWaiting(active, *st, missing) {
			continue
		}
		run.Eligible++
		if st.TransferTarget != "" && st.Attempts+1 >= cfg.MaxRetries {
			st.Attempts++
			if err := s.flagFBZManual(ctx, cfg, st, run, "转存后仍未入库，已达重试上限"); err != nil {
				return nil, err
			}
			continue
		}
		if err := s.searchAndTransferFBZ(ctx, cfg, st, missing, run); err != nil {
			return nil, err
		}
	}
	return pendingAutoApprove, nil
}

func (s *Service) fbzTransferAlreadyWaiting(active []fbzRequestState, st fbzRequestState, missing []int) bool {
	for _, other := range active {
		if other.FBZRequestID == st.FBZRequestID || other.Request.TMDBID != st.Request.TMDBID ||
			other.Request.MediaType != st.Request.MediaType {
			continue
		}
		held := other.LocalStatus == "processing" || other.LocalStatus == "manual_required" ||
			(other.LocalStatus == "waiting_library" && other.cooling(s.nowFn()))
		if held && (len(other.Request.SeasonNumbers) == 0 || slices.Contains(missing, 0) ||
			slices.ContainsFunc(missing, func(n int) bool { return slices.Contains(other.Request.SeasonNumbers, n) })) {
			return true
		}
	}
	return false
}

func (s *Service) fetchLiveFBZRequestStatuses(ctx context.Context) (map[string]emby.FBZRequest, error) {
	requests, err := s.fbzSync.client.ListFBZRequests(ctx, "")
	if err != nil {
		return nil, err
	}
	byID := make(map[string]emby.FBZRequest, len(requests))
	for _, incoming := range requests {
		if req, ok := normalizeFBZRequest(incoming); ok {
			byID[req.ID] = req
		}
	}
	return byID, nil
}

func (s *Service) convergeFBZTerminalState(ctx context.Context, st *fbzRequestState, liveReq emby.FBZRequest) error {
	if liveReq.TMDBID == st.Request.TMDBID && liveReq.MediaType == st.Request.MediaType {
		st.Request = liveReq
	}
	st.FBZStatus = liveReq.Status
	st.LocalStatus = liveReq.Status
	st.AdminIntent = ""
	st.CooldownUntil = ""
	st.LastError = ""
	st.LastSyncedAt = formatSQLiteTime(s.nowFn())
	if err := s.saveFBZResult(ctx, st); err != nil {
		return err
	}
	if st.MediaHubRequestID != 0 && st.Request.MediaType == "tv" && liveReq.Status == "fulfilled" {
		s.maybeKeepTVRequestFollowing(ctx, st.Request.TMDBID, st.ticketSeason, st.Request.Title, "fbz_fulfilled")
	}
	return nil
}

func (s *Service) fulfillFBZ(ctx context.Context, cfg fbzSyncConfig, st *fbzRequestState, run *fbzSyncRun, liveCache *map[string]emby.FBZRequest) error {
	var liveByID map[string]emby.FBZRequest
	if liveCache != nil && *liveCache != nil {
		liveByID = *liveCache
	} else {
		fetched, err := s.fetchLiveFBZRequestStatuses(ctx)
		if err != nil {
			st.LastError = fbzStatusError("核对 FBZ 工单状态", err)
			run.Errors++
			return s.saveFBZRequest(ctx, st)
		}
		liveByID = fetched
		if liveCache != nil {
			*liveCache = fetched
		}
	}
	if liveReq, ok := liveByID[st.FBZRequestID]; ok {
		if fbzTerminalStatus(liveReq.Status) {
			if err := s.convergeFBZTerminalState(ctx, st, liveReq); err != nil {
				return err
			}
			run.Synced++
			return nil
		}
		if liveReq.TMDBID == st.Request.TMDBID && liveReq.MediaType == st.Request.MediaType {
			st.Request = liveReq
		}
		st.FBZStatus = liveReq.Status
		st.LastSyncedAt = formatSQLiteTime(s.nowFn())
	}
	if err := s.fbzSync.client.FulfillFBZRequest(ctx, st.FBZRequestID, "MediaHub 已核对 FBZ 媒体库"); err != nil {
		st.LastError = fbzStatusError("回写 FBZ 已入库", err)
		run.Errors++
		return s.saveFBZRequest(ctx, st)
	}
	s.recordFBZSelfMutation(st.FBZRequestID, "fulfilled")
	st.FBZStatus, st.LocalStatus, st.AdminIntent, st.CooldownUntil, st.LastError = "fulfilled", "fulfilled", "", "", ""
	if err := s.saveFBZResult(ctx, st); err != nil {
		return err
	}
	if st.MediaHubRequestID != 0 && st.Request.MediaType == "tv" {
		s.maybeKeepTVRequestFollowing(ctx, st.Request.TMDBID, st.ticketSeason, st.Request.Title, "fbz_fulfilled")
	}
	run.Fulfilled++
	s.notifyFBZ(ctx, cfg, run, "求片已入库：《"+st.Request.Title+"》")
	return nil
}

func (s *Service) saveFBZResult(ctx context.Context, st *fbzRequestState) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return s.saveFBZRequest(writeCtx, st)
}

func (s *Service) markFBZProcessing(ctx context.Context, st *fbzRequestState, run *fbzSyncRun) error {
	if err := s.fbzSync.client.MarkFBZRequestProcessing(ctx, st.FBZRequestID,
		"MediaHub 已通过 "+fbzProviderName(st.MatchedProvider)+" 转存至 115，等待 FBZ 整理入库"); err != nil {
		st.LastError = fbzStatusError("回写 FBZ 处理中", err)
		run.Errors++
	} else {
		st.FBZStatus, st.LastError = "processing", ""
		s.recordFBZSelfMutation(st.FBZRequestID, "processing")
	}
	return s.saveFBZResult(ctx, st)
}

func fbzProviderName(provider string) string {
	if provider == resources.Aiying {
		return "爱影"
	}
	return "影巢"
}

func (s *Service) flagFBZManual(ctx context.Context, cfg fbzSyncConfig, st *fbzRequestState, run *fbzSyncRun, reason string) error {
	st.LocalStatus, st.CooldownUntil, st.LastError = "manual_required", "", reason
	if err := s.saveFBZResult(ctx, st); err != nil {
		return err
	}
	run.Manual++
	s.notifyFBZ(ctx, cfg, run, "求片需人工处理：《"+st.Request.Title+"》 "+reason)
	return nil
}

func (s *Service) notifyFBZ(ctx context.Context, cfg fbzSyncConfig, run *fbzSyncRun, message string) {
	if cfg.NotifyEnabled && s.fbzSync.notify != nil {
		if err := s.fbzSync.notify(ctx, message); err != nil {
			run.Errors++
		}
	}
}

func (s *Service) searchAndTransferFBZ(ctx context.Context, cfg fbzSyncConfig, st *fbzRequestState, missing []int, run *fbzSyncRun) error {
	if s.resourceRouter == nil {
		return nil
	}
	router := *s.resourceRouter
	accept := router.AcceptHDHive
	router.AcceptHDHive = func(q resources.Query, item map[string]any) bool {
		return hdhive115Resource(item) && (accept == nil || accept(q, item))
	}
	if s.fbzSync.hiveDryRun != nil && s.fbzSync.hiveDryRun(ctx) {
		router.HDHive = nil
	}
	original := *st
	matched, noMatch, unavailable, insufficientPoints, freeUnavailable := false, false, false, false, false
	providers := router.OrderedProviders(ctx)
	for _, season := range missing {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		req := st.Request
		searchSeason := season
		if req.MediaType == "tv" && searchSeason == 0 {
			if len(req.SeasonNumbers) != 0 {
				return s.flagFBZManual(ctx, cfg, st, run, "特别篇需要人工核对资源")
			}
			searchSeason = 1
		}
		query := resources.Query{Automatic: true, AllowPack: true,
			TMDBID: int(req.TMDBID), MediaType: req.MediaType, Title: req.Title, Season: searchSeason,
			Episodes: slices.Clone(req.EpisodeTargets[strconv.Itoa(searchSeason)]),
			SeriesID: "fbz-request:" + strconv.FormatInt(req.TMDBID, 10), Limit: 1}
		var limit resources.Code
		allBlocked := true
		for _, provider := range providers {
			providerQuery := query
			if provider == resources.HDHive {
				providerQuery.Limit = 20
			}
			result := router.SearchProvider(ctx, providerQuery, provider)
			if err := ctx.Err(); err != nil {
				return err
			}
			reason := result.Reasons[provider]
			if len(result.Items) > 0 {
				attempts := original.Attempts
				if original.TransferTarget != "" {
					attempts++
				}
				skippedPaid := false
				providerMatched := false
				providerFreeUnavailable := false
				for _, item := range result.Items {
					if provider == resources.HDHive && run.hdhiveInsufficientPoints && !resources.HDHiveCandidateFreeOrDirect(item) {
						skippedPaid = true
						continue
					}
					isFreeHDHive := provider == resources.HDHive && resources.HDHiveCandidateFreeOrDirect(item)
					confirmed, err := s.transferFBZCandidate(ctx, cfg, st, provider, item, query.Season, query.Episodes, attempts, run)
					if st.LocalStatus == "manual_required" {
						return err
					}
					if provider == resources.HDHive && (errors.Is(err, resources.ErrHDHiveInsufficientPoints) || errors.Is(err, resources.InsufficientPoints)) {
						run.hdhiveInsufficientPoints = true
						skippedPaid = true
						if reason == "" || reason == resources.NoMatch {
							reason = resources.InsufficientPoints
						}
						continue
					}
					if err != nil {
						reason = resources.Reason(err)
						if confirmed || !reason.IsThrottle() {
							return err
						}
						if isFreeHDHive {
							providerFreeUnavailable = true
						}
						break
					}
					if confirmed {
						allBlocked, matched, providerMatched = false, true, true
						break
					}
					if isFreeHDHive {
						providerFreeUnavailable = true
						if reason == "" || reason == resources.NoMatch || reason == resources.InsufficientPoints {
							reason = resources.Failed
						}
					}
					if backoff, _ := item["provider_backoff"].(resources.Code); backoff.IsThrottle() && reason == "" {
						reason = backoff
					}
					if provider != resources.HDHive {
						break
					}
				}
				if providerMatched {
					if skippedPaid && provider == resources.HDHive {
						if run.ProviderIssues == nil {
							run.ProviderIssues = make(map[string]resources.Code)
						}
						run.ProviderIssues[provider] = resources.InsufficientPoints
					}
					break
				}
				if providerFreeUnavailable {
					freeUnavailable = true
				}
				if skippedPaid && !providerFreeUnavailable && (reason == "" || reason == resources.NoMatch) {
					reason = resources.InsufficientPoints
				}
			}
			if reason == resources.InsufficientPoints {
				if provider == resources.HDHive {
					run.hdhiveInsufficientPoints = true
				}
				insufficientPoints = true
			}
			if reason != "" && reason != resources.NoMatch {
				if run.ProviderIssues == nil {
					run.ProviderIssues = make(map[string]resources.Code)
				}
				run.ProviderIssues[provider] = reason
			}
			if reason.IsThrottle() && limit == "" {
				limit = reason
			}
			// A failed lookup or balance shortage can be title-specific. Only provider-wide blocks pause the batch.
			allBlocked = allBlocked && (reason.IsThrottle() || reason == resources.Disabled || reason == resources.Unauthorized)
			noMatch = noMatch || reason == resources.NoMatch
			unavailable = unavailable || (reason != resources.NoMatch && reason != resources.Disabled && reason != resources.Unauthorized && reason != resources.InsufficientPoints)
		}
		if allBlocked && limit != "" {
			run.Limit = string(limit)
		}
		if run.Limit != "" {
			previous := st.LastError
			st.LastError = run.Limit
			if freeUnavailable && !matched && st.LocalStatus != "waiting_library" {
				st.CooldownUntil = formatSQLiteTime(s.nowFn().Add(fbzPartialSearchCooldown))
			}
			if err := s.saveFBZResult(ctx, st); err != nil {
				return err
			}
			if previous != st.LastError {
				s.notifyFBZ(ctx, cfg, run, "求片自动转存暂停：资源配额已耗尽或触发限流")
			}
			return nil
		}
	}
	if !matched && unavailable && (noMatch || insufficientPoints || freeUnavailable) {
		// Retry incomplete searches soon and leave room for other requests in the next run.
		st.CooldownUntil = formatSQLiteTime(s.nowFn().Add(fbzPartialSearchCooldown))
		st.LastError = "部分资源源暂不可用，稍后重试"
		return s.saveFBZResult(ctx, st)
	}
	if !matched && unavailable {
		if handedOff, err := s.handoffFBZToAutoDispatch(ctx, cfg, st, "影巢/爱影暂不可用，已转交多源自动接单（好好看/TG/MP）"); handedOff || err != nil {
			return err
		}
		st.CooldownUntil = formatSQLiteTime(s.nowFn().Add(fbzPartialSearchCooldown))
		st.LastError = "部分资源源暂不可用，稍后重试"
		return s.saveFBZResult(ctx, st)
	}
	if !matched && insufficientPoints {
		cooldownHours := min(cfg.NoResourceBackoffHours, 4)
		if cooldownHours <= 0 {
			cooldownHours = 4
		}
		st.CooldownUntil = formatSQLiteTime(s.nowFn().Add(time.Duration(cooldownHours) * time.Hour))
		st.LastError = "影巢积分不足，已跳过付费资源"
		return s.saveFBZResult(ctx, st)
	}
	if !matched && noMatch {
		if handedOff, err := s.handoffFBZToAutoDispatch(ctx, cfg, st, "影巢/爱影未命中，已转交多源自动接单（好好看/TG/MP）"); handedOff || err != nil {
			return err
		}
		st.LocalStatus = "no_resource"
		st.CooldownUntil = formatSQLiteTime(s.nowFn().Add(time.Duration(cfg.NoResourceBackoffHours) * time.Hour))
		st.LastError = "未找到可转存资源"
		run.NoResource++
		if original.TransferTarget != "" {
			st.Attempts++
		}
		return s.saveFBZResult(ctx, st)
	}
	return nil
}

// handoffFBZToAutoDispatch delegates an FBZ-approved request to the unified
// multi-source auto-dispatcher (HHKan / TG / MoviePilot) when wired.
func (s *Service) handoffFBZToAutoDispatch(ctx context.Context, cfg fbzSyncConfig, st *fbzRequestState, note string) (bool, error) {
	deps := s.autoDispatchDeps()
	if deps.SearchAndOfflineHHKan == nil && deps.SearchAndTransferTG == nil && deps.PushMoviePilot == nil {
		return false, nil
	}
	mhReq, found := s.findRequestByTMDBSeason(ctx, st.Request.TMDBID, st.ticketSeason)
	if !found {
		return false, nil
	}
	if job, hasJob := s.findLatestAutoJob(ctx, mhReq.TMDBID, mhReq.Season); hasJob &&
		(job.Status == "queued" || job.Status == "processing" || job.Status == "waiting_library" || job.Status == "mp_subscribed" || job.Status == "completed") {
		return false, nil
	}
	if _, _, enqErr := s.enqueueAutoDispatchRequest(ctx, *mhReq, "fbz_approved", "", false); enqErr != nil {
		return false, nil
	}
	s.WakeAutoDispatcher()
	st.LocalStatus = "synced"
	st.CooldownUntil = formatSQLiteTime(s.nowFn().Add(time.Duration(cfg.WaitingCooldownHours) * time.Hour))
	st.LastError = note
	return true, s.saveFBZResult(ctx, st)
}

func (s *Service) transferFBZCandidate(ctx context.Context, cfg fbzSyncConfig, st *fbzRequestState,
	provider string, item map[string]any, targetSeason int, targetEpisodes []int, attempts int, run *fbzSyncRun) (bool, error) {
	ctx = cloud115.WithTransferSource(ctx, "fbz_request")
	var transfer func() (map[string]any, error)
	switch provider {
	case resources.Aiying:
		slug, _ := item["slug"].(string)
		if s.transferAiying != nil && slug != "" {
			transfer = func() (map[string]any, error) { return s.transferAiying(ctx, slug, false) }
		}
	case resources.HDHive:
		if s.fbzSync.transfer != nil && (s.fbzSync.hiveDryRun == nil || !s.fbzSync.hiveDryRun(ctx)) {
			row := make(map[string]any, len(item)+5)
			for k, v := range item {
				row[k] = v
			}
			if st.Request.MediaType != "" {
				row["media_type"] = st.Request.MediaType
			}
			if strings.EqualFold(st.Request.MediaType, "tv") && targetSeason > 0 && len(targetEpisodes) > 0 {
				if st.Request.TMDBID > 0 && row["tmdb_id"] == nil {
					row["tmdb_id"] = st.Request.TMDBID
				}
				if st.Request.Title != "" && row["media_title"] == nil {
					row["media_title"] = st.Request.Title
				}
				row["target_season"] = targetSeason
				row["target_episodes"] = slices.Clone(targetEpisodes)
			}
			transfer = func() (map[string]any, error) { return s.fbzSync.transfer(ctx, row) }
		}
	}
	if transfer == nil || ctx.Err() != nil || s.fbzDryRun(ctx) {
		return false, nil
	}
	before := *st
	st.LocalStatus, st.MatchedProvider, st.Attempts = "processing", provider, attempts
	if err := s.saveFBZRequest(ctx, st); err != nil {
		return false, err
	}
	receipt, err := transfer()
	switch {
	case provider == resources.HDHive && (errors.Is(err, resources.ErrHDHiveInsufficientPoints) || errors.Is(err, resources.InsufficientPoints)):
		*st = before
		if restoreErr := s.saveFBZResult(ctx, st); restoreErr != nil {
			return false, restoreErr
		}
		return false, resources.ErrHDHiveInsufficientPoints
	case resources.Reason(err).IsThrottle():
		*st = before
		if restoreErr := s.saveFBZResult(ctx, st); restoreErr != nil {
			return false, restoreErr
		}
		return false, err
	case errors.Is(err, resources.ErrTransferNotStarted), errors.Is(err, resources.PointsExceeded), receipt["dry_run"] == true:
		*st = before
		return false, s.saveFBZResult(ctx, st)
	case err != nil || (receipt["transferred"] != true && receipt["submitted"] != true && receipt["already_transferred"] != true):
		return false, s.flagFBZManual(ctx, cfg, st, run, "115 未返回明确回执，需核验提交结果")
	}
	target, _ := receipt["target_cid"].(string)
	if target == "" {
		target = "/影视库/转存目录"
	}
	st.TransferTarget = target
	st.LocalStatus, st.LastError = "waiting_library", ""
	st.CooldownUntil = formatSQLiteTime(s.nowFn().Add(time.Duration(cfg.WaitingCooldownHours) * time.Hour))
	if err := s.saveFBZResult(ctx, st); err != nil {
		return false, err
	}
	run.Transferred++
	if st.FBZStatus != "processing" {
		if err := s.markFBZProcessing(ctx, st, run); err != nil {
			return true, err
		}
	}
	if receipt["already_transferred"] != true {
		s.notifyFBZ(ctx, cfg, run, "求片已通过"+fbzProviderName(provider)+"转存至 115，等待入库：《"+st.Request.Title+"》")
	}
	return true, nil
}

// FBZRequestLibraryAdded queues a library reconciliation without using the webhook request context.
func (s *Service) FBZRequestLibraryAdded(mediaType string, tmdbID int64, title string) {
	key := fbzLibraryArrival{mediaType: mediaType, tmdbID: max(0, tmdbID)}
	if key.tmdbID == 0 {
		key.title = strings.TrimSpace(title)
		if key.title == "" || len(key.title) > maxFBZTitleBytes {
			return
		}
	}
	w := &s.fbzSync
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.ctx == nil || w.ctx.Err() != nil || len(w.pendingArrivals) >= fbzArrivalCapacity {
		return
	}
	if _, pending := w.pendingArrivals[key]; pending {
		return
	}
	select {
	case w.arrivals <- key:
		w.pendingArrivals[key] = struct{}{}
	default:
		// Periodic sync will check requests missed by a full queue.
	}
}

func (s *Service) consumeFBZLibraryArrivals(ctx context.Context, arrivals <-chan fbzLibraryArrival, done chan<- struct{}) {
	defer close(done)
	defer func() {
		s.fbzSync.mu.Lock()
		s.fbzSync.pendingArrivals, s.fbzSync.arrivals = nil, nil
		s.fbzSync.mu.Unlock()
	}()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case key := <-arrivals:
			s.reconcileLibraryArrivalRequests(ctx, key.mediaType, key.tmdbID, key.title)
			_, err := s.runFBZSync(ctx, false, "webhook", key)
			s.fbzSync.mu.Lock()
			delete(s.fbzSync.pendingArrivals, key)
			s.fbzSync.mu.Unlock()
			if err != nil && ctx.Err() == nil && !errors.Is(err, ErrServiceUnavailable) && s.logger != nil {
				s.logger.Warn("FBZ 求片入库对账失败")
			}
		}
	}
}

// FBZRequestWebhookEvent triggers an immediate event-driven FBZ request sync
// when FBZ pushes a hosting.request.* webhook (created/approved/fulfilled/rejected),
// suppressing self-echo callbacks and coalescing bursts via a dirty flag so no
// trailing update is ever dropped.
func (s *Service) FBZRequestWebhookEvent(eventType, requestID string, _ int64, _ string) {
	evType := strings.ToLower(strings.TrimSpace(eventType))
	var echoStatus string
	switch evType {
	case "hosting.request.approved":
		echoStatus = "approved"
	case "hosting.request.fulfilled":
		echoStatus = "fulfilled"
	case "hosting.request.rejected":
		echoStatus = "rejected"
	}
	if echoStatus != "" && requestID != "" && s.isRecentFBZSelfMutation(requestID, echoStatus) {
		return
	}
	w := &s.fbzSync
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.ctx == nil || w.ctx.Err() != nil || w.requestEvents == nil {
		return
	}
	w.pendingEvent = true
	w.pendingEventType = evType
	select {
	case w.requestEvents <- struct{}{}:
	default:
	}
}

func (s *Service) consumeFBZRequestEvents(ctx context.Context, events <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	defer func() {
		s.fbzSync.mu.Lock()
		s.fbzSync.requestEvents = nil
		s.fbzSync.pendingEvent = false
		s.fbzSync.mu.Unlock()
	}()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-events:
			for ctx.Err() == nil {
				s.fbzSync.mu.Lock()
				if !s.fbzSync.pendingEvent {
					s.fbzSync.mu.Unlock()
					break
				}
				evType := s.fbzSync.pendingEventType
				s.fbzSync.pendingEvent = false
				s.fbzSync.mu.Unlock()
				_, err := s.runFBZSync(ctx, false, "request_webhook", fbzLibraryArrival{})
				if err != nil && ctx.Err() == nil && !errors.Is(err, ErrServiceUnavailable) && s.logger != nil {
					s.logger.Warn("FBZ 求片实时回调处理失败", "event", evType, "error", err.Error())
				}
			}
		}
	}
}
