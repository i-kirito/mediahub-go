package community

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/domain/subscription"
	"mediahub-go/internal/gateway/emby"
)

func (s *Service) AttachSubscriptionRequests(bridge *subscription.Service) {
	s.subscriptionRequests = bridge
}

func (s *Service) subscriptionOwnsRequest(ctx context.Context, tmdbID int64, mediaType string, season int) bool {
	if s.subscriptionRequests == nil {
		return false
	}
	exists, err := s.subscriptionRequests.OwnsRequest(ctx, tmdbID, mediaType, season)
	// Do not start a competing transfer while the ownership lookup is unavailable.
	return err != nil || exists
}

func (s *Service) bridgeFBZApproval(ctx context.Context, st fbzRequestState) error {
	if s.subscriptionRequests == nil {
		return nil
	}
	ref := "fbz:" + st.FBZRequestID
	if st.FBZStatus == "pending" || st.FBZStatus == "rejected" || st.FBZStatus == "cancelled" || fbzSubscriptionIsolated(st) {
		return s.subscriptionRequests.CancelRequestSubscription(ctx, ref)
	}
	if st.FBZStatus != "approved" && st.FBZStatus != "processing" || st.AdminIntent == "rejected" {
		return nil
	}
	req := st.Request
	seasons := req.SeasonNumbers
	if req.MediaType == "movie" {
		seasons = []int{0}
	} else if len(seasons) == 0 {
		seasons = []int{max(1, st.ticketSeason)}
	}
	entries := make([]subscription.RequestSubscription, 0, len(seasons))
	for _, season := range seasons {
		entries = append(entries, subscription.RequestSubscription{
			ExternalRef: ref, RequesterName: req.RequesterUsername, Title: req.Title,
			OriginalTitle: req.OriginalTitle, PosterPath: req.PosterURL, Overview: req.Overview,
			MediaType: req.MediaType, TMDBID: req.TMDBID, Season: season, Year: req.Year,
			Episodes: req.EpisodeTargets[strconv.Itoa(season)],
			Waiting:  st.FBZStatus == "processing" || st.LocalStatus == "waiting_library",
		})
	}
	return s.subscriptionRequests.BridgeRequestSubscriptions(ctx, entries)
}

func fbzSubscriptionIsolated(st fbzRequestState) bool {
	return st.MediaHubRequestID == 0 || st.ticketManual || st.LocalStatus == "manual_required"
}

func (s *Service) cancelManualSubscriptionLinks(ctx context.Context, req MediaRequest) error {
	if s.subscriptionRequests == nil || !s.store.hasSQL() || req.ID <= 0 {
		return nil
	}
	if err := s.subscriptionRequests.CancelRequestSubscription(ctx, fmt.Sprintf("portal:%d", req.ID)); err != nil {
		return err
	}
	states, err := s.readFBZRequests(ctx, "WHERE mediahub_request_id=? AND "+fbzOwnedTicket, req.ID)
	if err != nil {
		return err
	}
	for _, st := range states {
		if err := s.subscriptionRequests.CancelRequestSubscription(ctx, "fbz:"+st.FBZRequestID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) bridgePortalApproval(ctx context.Context, req MediaRequest) error {
	if s.subscriptionRequests == nil || !s.store.hasSQL() || req.ID <= 0 {
		return nil
	}
	if req.Status == 4 || req.Status == RequestStatusPending || req.Status == RequestStatusCompleted {
		return s.cancelManualSubscriptionLinks(ctx, req)
	}
	var native bool
	if err := s.store.reader.QueryRowContext(ctx, "SELECT COALESCE(fbz_native, 0) FROM media_requests WHERE rowid = ?", req.ID).Scan(&native); err != nil {
		return err
	}
	if native {
		return nil
	}
	ref := fmt.Sprintf("portal:%d", req.ID)
	if req.Status == RequestStatusRejected {
		return s.subscriptionRequests.CancelRequestSubscription(ctx, ref)
	}
	if req.Status != RequestStatusApproved && req.Status != RequestStatusFollowing && req.Status != 7 {
		return nil
	}
	// Quick-import submissions carry a user-provided share and keep their existing approval flow.
	if req.IsQuickImport || strings.EqualFold(req.RequestType, "quick_import") {
		return nil
	}
	var hasQuickSubmission bool
	if err := s.store.reader.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM media_request_events
		WHERE tmdb_id = ? AND season = ? AND event_type = 'quick_import_requested')`,
		req.TMDBID, req.Season).Scan(&hasQuickSubmission); err != nil {
		return err
	}
	if hasQuickSubmission {
		return nil
	}
	year, _ := strconv.Atoi(req.Year)
	mediaType, season := subscription.NormalizeRequestMediaType(req.MediaType, req.Season)
	episodes := resources.ParseEpisodeCoverage(req.Episodes, season).Episodes
	if len(episodes) == 0 && req.Episodes != "" {
		for _, field := range strings.FieldsFunc(req.Episodes, func(r rune) bool { return r == ',' || r == '，' || r == ' ' }) {
			if number, err := strconv.Atoi(field); err == nil && number > 0 {
				episodes = append(episodes, number)
			}
		}
	}
	return s.subscriptionRequests.BridgeRequestSubscriptions(ctx, []subscription.RequestSubscription{{
		ExternalRef: ref, RequesterName: req.RequestedByName, Title: firstNonEmptyStr(req.Title, fmt.Sprintf("TMDB-%d", req.TMDBID)), MediaType: mediaType,
		PosterPath: req.PosterPath, Overview: req.Overview,
		TMDBID: req.TMDBID, Season: season, Year: year, Episodes: episodes, Waiting: req.Status == 7,
	}})
}

func (s *Service) BridgeExistingSubscriptionRequests(ctx context.Context) error {
	if s.subscriptionRequests == nil {
		return nil
	}
	if err := s.cancelIsolatedSubscriptionLinks(ctx); err != nil {
		return err
	}
	states, err := s.readFBZRequests(ctx, "WHERE fbz_status IN ('approved','processing') AND "+fbzAutomaticTicket+" AND local_status != 'manual_required'")
	if err != nil {
		return err
	}
	for _, st := range states {
		if err := s.bridgeFBZApproval(ctx, st); err != nil {
			return err
		}
	}
	rows, err := s.store.reader.QueryContext(ctx, `SELECT rowid, tmdb_id, season FROM media_requests
		WHERE COALESCE(fbz_native, 0) = 0 AND tmdb_id > 0 AND status IN (1,7,8)`)
	if err != nil {
		return err
	}
	type target struct {
		id     int64
		tmdbID int64
		season int
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.id, &t.tmdbID, &t.season); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, t := range targets {
		req, err := s.store.getRequestByTarget(ctx, t.tmdbID, t.season, "")
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return err
		}
		if req.ID == t.id {
			if err := s.bridgePortalApproval(ctx, *req); err != nil {
				return err
			}
		}
	}
	return nil
}

// Remove links persisted before the manual-isolation rules were applied or
// whose backing portal/FBZ request was deleted, reset, or cancelled.
func (s *Service) cancelIsolatedSubscriptionLinks(ctx context.Context) error {
	rows, err := s.store.reader.QueryContext(ctx, `SELECT DISTINCT l.external_ref FROM subscription_request_links l
		WHERE l.external_ref IN (SELECT 'portal:' || rowid FROM media_requests WHERE status = 4)
		   OR l.external_ref IN (SELECT 'fbz:' || fbz_request_id FROM fbz_request_sync_state
			WHERE local_status = 'manual_required' OR NOT `+fbzAutomaticTicket+`)
		   OR (l.fulfilled = 0 AND l.external_ref LIKE 'portal:%' AND NOT EXISTS (
			SELECT 1 FROM media_requests m WHERE 'portal:' || m.rowid = l.external_ref AND m.status IN (1, 7, 8)
		   ))
		   OR (l.fulfilled = 0 AND l.external_ref LIKE 'fbz:%' AND (
			NOT EXISTS (SELECT 1 FROM fbz_request_sync_state f WHERE 'fbz:' || f.fbz_request_id = l.external_ref)
			OR EXISTS (SELECT 1 FROM fbz_request_sync_state f WHERE 'fbz:' || f.fbz_request_id = l.external_ref AND f.fbz_status IN ('pending', 'rejected', 'cancelled'))
		   ))`)
	if err != nil {
		return err
	}
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			rows.Close()
			return err
		}
		refs = append(refs, ref)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ref := range refs {
		if err := s.subscriptionRequests.CancelRequestSubscription(ctx, ref); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) FulfillSubscriptionRequest(ctx context.Context, ref string) error {
	if id, ok := strings.CutPrefix(ref, "fbz:"); ok {
		if s.fbzSync.client == nil || s.dryRun {
			return ErrServiceUnavailable
		}
		ctx, end, err := s.beginFBZOperationTimeout(ctx, 5*time.Second)
		if err != nil {
			return err
		}
		defer end()
		states, err := s.readFBZRequests(ctx, "WHERE fbz_request_id = ? AND "+fbzAutomaticTicket+" AND local_status != 'manual_required'", id)
		if err != nil {
			return err
		}
		if len(states) == 0 {
			return nil
		}
		st := &states[0]
		cfg, err := s.fbzConfig(ctx)
		if err != nil {
			return err
		}
		run := fbzSyncRun{Trigger: "subscription", Started: s.nowFn().UTC()}
		var cache map[string]emby.FBZRequest
		if err := s.fulfillFBZ(ctx, cfg, st, &run, &cache); err != nil {
			return err
		}
		if !fbzTerminalStatus(st.FBZStatus) {
			return errors.New("FBZ 求片完成状态尚未确认")
		}
		return s.updateSubscriptionAutoJobs(ctx, st.Request.TMDBID, st.ticketSeason, "completed", "", "")
	}
	idRaw, ok := strings.CutPrefix(ref, "portal:")
	if !ok {
		return ErrInvalidArgument
	}
	id, err := strconv.ParseInt(idRaw, 10, 64)
	if err != nil {
		return err
	}
	var status, season int
	var tmdbID int64
	err = s.store.reader.QueryRowContext(ctx, "SELECT status, tmdb_id, season FROM media_requests WHERE rowid = ?", id).Scan(&status, &tmdbID, &season)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || status == RequestStatusRejected || status == 4 {
		return err
	}
	if status != RequestStatusCompleted {
		if _, err := s.updateRequestStatus(ctx, idRaw, UpdateRequestStatusInput{Status: RequestStatusCompleted, AssigneeName: "订阅中心入库核销"}, false); err != nil {
			return err
		}
	}
	return s.updateSubscriptionAutoJobs(ctx, tmdbID, season, "completed", "", "")
}

func (s *Service) MarkSubscriptionRequestTransferred(ctx context.Context, sub subscription.ContentSubscription, hit subscription.TransferOutcome) error {
	if !s.subscriptionOwnsRequest(ctx, sub.TMDBID, sub.MediaType, sub.Season) {
		return nil
	}
	if err := s.markRequestWaitingLibrary(ctx, sub.TMDBID, sub.Season, false); err != nil {
		return err
	}
	s.mirrorFBZAutoDispatch(ctx, sub.TMDBID, sub.Season, hit.Provider, hit.TargetCID, true)
	if sub.ExternalRef != "" && strings.HasPrefix(sub.ExternalRef, "fbz:") {
		// For a multiseason native request, the hall ticket may live under
		// another season even when this season supplied the transfer.
		states, err := s.readFBZRequests(ctx, "WHERE fbz_request_id = ?", strings.TrimPrefix(sub.ExternalRef, "fbz:"))
		if err != nil {
			return err
		}
		for _, st := range states {
			if st.ticketSeason != sub.Season && !fbzTerminalStatus(st.FBZStatus) {
				s.mirrorFBZAutoDispatch(ctx, sub.TMDBID, st.ticketSeason, hit.Provider, hit.TargetCID, true)
			}
		}
	}
	if err := s.updateSubscriptionAutoJobs(ctx, sub.TMDBID, sub.Season, "waiting_library", hit.Provider, hit.TargetCID); err != nil {
		return err
	}
	if deps := s.autoDispatchDeps(); deps.SendTransferNotice != nil {
		deps.SendTransferNotice(ctx, autoProviderDisplayName(hit.Provider)+" 115", hit.Candidate, sub.Title, sub.Season, true, hit.Message)
	}
	return nil
}

func (s *Service) updateSubscriptionAutoJobs(ctx context.Context, tmdbID int64, season int, status, provider, target string) error {
	_, err := s.store.writer.ExecContext(ctx, `UPDATE request_auto_jobs SET status = ?, error_message = '',
		provider = CASE WHEN ? = '' THEN provider ELSE ? END,
		details = json_set(CASE WHEN json_valid(details) THEN details ELSE '{}' END, '$.current_stage', ?, '$.target_cid', ?),
		updated_at = ? WHERE tmdb_id = ? AND season = ? AND status NOT IN ('cancelled','completed')`,
		status, provider, provider, "订阅中心 · "+RequestStatusLabel(map[string]int{"waiting_library": 7, "completed": 2}[status]),
		target, formatSQLiteTime(s.nowFn()), tmdbID, season)
	return err
}
