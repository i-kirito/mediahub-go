package community

// quick_approval.go ports the legacy overlay/admin_quick_approval.py manual
// review flow: strict 115 share parsing, the atomic multi-season reservation
// (approve), and the approval-queue bookkeeping helpers the background worker
// (quick_import_worker.go) drives. All queue state lives in the shared
// request_quick_approvals table (same table the AI approval flow uses; quick
// rows carry source "user_quick_import:<uuid>").

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// QuickImportSourcePrefix marks events/jobs produced by user-supplied 115
// share submissions (legacy request_quick_import_patch.SOURCE).
const QuickImportSourcePrefix = "user_quick_import"

// quickApprovalActiveStatuses are the in-flight approval states (legacy ACTIVE).
var quickApprovalActiveStatuses = map[string]struct{}{
	"queued":     {},
	"processing": {},
}

// quickApprovalBusyStatuses block a second approve() for the same source
// (legacy: ACTIVE ∪ waiting_library).
var quickApprovalBusyStatuses = map[string]struct{}{
	"queued":          {},
	"processing":      {},
	"waiting_library": {},
}

// quickApprovalTerminalStatuses stop the frontend polling loop.
var quickApprovalTerminalStatuses = map[string]struct{}{
	"waiting_library": {},
	"completed":       {},
	"failed":          {},
	"uncertain":       {},
	"conflict":        {},
}

// ErrQuickApprovalConflict carries the legacy HTTP 409 approve() failures.
var ErrQuickApprovalConflict = errors.New("quick approval conflict")

// QuickApprovalResult is the approve() outcome (legacy approve() return dict).
type QuickApprovalResult struct {
	JobID   int64  `json:"job_id"`
	Status  string `json:"status"`
	Created bool   `json:"created"`
	Message string `json:"message"`
}

// QuickApprovalView is the request_quick_approvals row shape the frontend
// consumes (annotate + approval_state).
type QuickApprovalView struct {
	ID              int64  `json:"id"`
	Status          string `json:"status"`
	Message         string `json:"message,omitempty"`
	TransferStarted bool   `json:"transfer_started"`
	CreatedAt       string `json:"created_at,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
}

// QuickSubmission is the parsed durable submission stored in the approval row
// and validated by the worker (legacy parse_submission output).
type QuickSubmission struct {
	ShareURL    string `json:"share_url"`
	ShareCode   string `json:"share_code"`
	ReceiveCode string `json:"receive_code,omitempty"`
	Scope       string `json:"scope"`
	Seasons     []int  `json:"seasons"`
	Episodes    []int  `json:"episodes,omitempty"`
	TMDBID      int64  `json:"tmdb_id"`
	MediaType   string `json:"media_type"`
	Title       string `json:"title,omitempty"`
}

// ---------------- share parsing (legacy parse_share) ----------------

var (
	quickShareURLRe  = regexp.MustCompile(`https?://[^\s<>"，。]+`)
	quickSharePathRe = regexp.MustCompile(`^/(?:s|sharing)/([a-zA-Z0-9]+)/?$`)
	quickShareCodeRe = regexp.MustCompile(`^[a-zA-Z0-9]{3,64}$`)
	quickCodeRe      = regexp.MustCompile(`^[a-zA-Z0-9]{1,16}$`)
	quickPastedCode  = regexp.MustCompile(`(?:提取码|访问码|密码)\s*[:：]?\s*([a-zA-Z0-9]{1,16})`)
)

var quickShareHosts = map[string]struct{}{
	"115.com": {}, "www.115.com": {}, "115cdn.com": {}, "www.115cdn.com": {},
}

// ParsedQuickShare is the normalized share tuple (legacy parse_share result).
type ParsedQuickShare struct {
	ShareURL    string `json:"share_url"`
	ShareCode   string `json:"share_code"`
	ReceiveCode string `json:"receive_code"`
}

// ParseQuickShare strictly validates a user-supplied 115 share link, mirroring
// the legacy parse_share: exactly one official 115 URL, official hosts only,
// no userinfo/port, share code 3-64 alphanumerics, optional receive code from
// query or pasted text (提取码/访问码/密码).
func ParseQuickShare(text, receiveCode string) (ParsedQuickShare, error) {
	invalid := func(msg string) (ParsedQuickShare, error) {
		return ParsedQuickShare{}, fmt.Errorf("%w: %s", ErrInvalidArgument, msg)
	}
	text = strings.TrimSpace(text)
	if text == "" || len([]rune(text)) > 2048 {
		return invalid("请填写有效的 115 分享链接")
	}
	urls := quickShareURLRe.FindAllString(text, -1)
	if len(urls) != 1 {
		return invalid("每次只能提交一个 115 分享链接")
	}
	parsed, err := url.Parse(urls[0])
	if err != nil || parsed.Hostname() == "" {
		return invalid("只接受 115 官方分享链接")
	}
	if _, ok := quickShareHosts[strings.ToLower(parsed.Hostname())]; !ok {
		return invalid("只接受 115 官方分享链接")
	}
	if parsed.User != nil && parsed.User.String() != "" {
		return invalid("只接受 115 官方分享链接")
	}
	if parsed.Port() != "" {
		return invalid("只接受 115 官方分享链接")
	}
	query := parsed.Query()
	share := ""
	if m := quickSharePathRe.FindStringSubmatch(parsed.Path); len(m) == 2 {
		share = m[1]
	} else {
		share = query.Get("share_code")
	}
	if !quickShareCodeRe.MatchString(share) {
		return invalid("115 分享码无效")
	}
	code := strings.TrimSpace(receiveCode)
	if code == "" {
		code = query.Get("password")
	}
	if code == "" {
		code = query.Get("receive_code")
	}
	if code == "" {
		if m := quickPastedCode.FindStringSubmatch(text); len(m) == 2 {
			code = m[1]
		}
	}
	if code != "" && !quickCodeRe.MatchString(code) {
		return invalid("115 提取码格式不正确")
	}
	return ParsedQuickShare{
		ShareURL:    "https://115.com/s/" + share,
		ShareCode:   share,
		ReceiveCode: code,
	}, nil
}

// ---------------- submission parsing (legacy parse_submission) ----------------

// parseQuickSubmission validates one durable quick_import_requested event
// against its media_requests row and returns the normalized submission.
func parseQuickSubmission(event *RequestEvent, item *MediaRequest) (QuickSubmission, error) {
	fail := func(msg string) (QuickSubmission, error) {
		return QuickSubmission{}, fmt.Errorf("%w: %s", ErrQuickApprovalConflict, msg)
	}
	if event == nil || event.EventType != "quick_import_requested" ||
		!strings.HasPrefix(event.Source, QuickImportSourcePrefix+":") {
		return fail("当前工单没有有效的用户上传分享")
	}
	var raw map[string]any
	if len(event.Details) > 0 {
		raw = event.Details
	} else {
		raw = map[string]any{}
	}
	share, err := ParseQuickShare(anyToString(raw["share_url"]), anyToString(raw["receive_code"]))
	if err != nil {
		return fail("工单中的分享信息不完整，请查看工单时间线")
	}
	kind := strings.ToLower(strings.TrimSpace(item.MediaType))
	if kind == "" {
		kind = "movie"
	}
	scope := anyToString(raw["scope"])
	mediaType := anyToString(raw["media_type"])
	if mediaType != "" {
		kind = strings.ToLower(strings.TrimSpace(mediaType))
	}
	switch kind {
	case "movie":
		if scope != "movie" {
			return fail("分享转存范围无效")
		}
	case "tv":
		if scope != "season" && scope != "episode" {
			return fail("分享转存范围无效")
		}
	default:
		return fail("分享转存范围无效")
	}
	seasonSet := map[int]struct{}{}
	if kind == "movie" {
		seasonSet[0] = struct{}{}
	} else {
		for _, v := range anyIntSlice(raw["seasons"]) {
			seasonSet[v] = struct{}{}
		}
		if len(seasonSet) == 0 {
			seasonSet[item.Season] = struct{}{}
		}
	}
	seasons := make([]int, 0, len(seasonSet))
	for s := range seasonSet {
		if kind == "tv" && (s < 1 || s > 100) {
			return fail("季数无效")
		}
		seasons = append(seasons, s)
	}
	sortInts(seasons)
	if kind == "tv" {
		inSeasons := false
		for _, s := range seasons {
			if s == item.Season {
				inSeasons = true
			}
		}
		if !inSeasons {
			return fail("工单季数与用户上传范围不符")
		}
	}
	episodes := anyIntSlice(raw["episodes"])
	if scope == "episode" {
		if kind != "tv" || len(seasons) != 1 || len(episodes) != 1 || episodes[0] < 1 || episodes[0] > 1000 {
			return fail("单集申请范围无效")
		}
	} else if len(episodes) > 0 {
		return fail("完整资源申请不应含单集参数")
	}
	title := item.Title
	if t := strings.TrimSpace(anyToString(raw["title"])); t != "" {
		title = t
	}
	return QuickSubmission{
		ShareURL:    share.ShareURL,
		ShareCode:   share.ShareCode,
		ReceiveCode: share.ReceiveCode,
		Scope:       scope,
		Seasons:     seasons,
		Episodes:    episodes,
		TMDBID:      item.TMDBID,
		MediaType:   kind,
		Title:       title,
	}, nil
}

func anyIntSlice(v any) []int {
	raw, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]int, 0, len(raw))
	for _, item := range raw {
		switch n := item.(type) {
		case float64:
			out = append(out, int(n))
		case int:
			out = append(out, n)
		case string:
			if parsed, err := strconv.Atoi(strings.TrimSpace(n)); err == nil {
				out = append(out, parsed)
			}
		}
	}
	return out
}

func sortInts(xs []int) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}

// ---------------- approval row helpers ----------------

func (s *Service) approvalBySource(ctx context.Context, source string) (*AIApproval, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		for _, a := range cs.approvals {
			if a.Source == source {
				cp := *a
				return &cp, nil
			}
		}
		return nil, nil
	}
	var a AIApproval
	var subRaw string
	var ts int
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT id, source, event_id, tmdb_id, season, status, submission,
		       COALESCE(actor_id,''), COALESCE(actor_name,''), COALESCE(message,''),
		       transfer_started, COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM request_quick_approvals WHERE source = ? LIMIT 1`, source).Scan(
		&a.ID, &a.Source, &a.EventID, &a.TMDBID, &a.Season, &a.Status, &subRaw,
		&a.ActorID, &a.ActorName, &a.Message, &ts, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	a.TransferStarted = ts != 0
	a.Submission = map[string]any{}
	_ = json.Unmarshal([]byte(subRaw), &a.Submission)
	return &a, nil
}

func (a *AIApproval) view() QuickApprovalView {
	return QuickApprovalView{
		ID:              a.ID,
		Status:          strings.ToLower(strings.TrimSpace(a.Status)),
		Message:         a.Message,
		TransferStarted: a.TransferStarted,
		CreatedAt:       a.CreatedAt,
		UpdatedAt:       a.UpdatedAt,
	}
}

// quickSubmissionFromApprovalRow decodes the stored submission JSON.
func quickSubmissionFromApprovalRow(a *AIApproval) (QuickSubmission, error) {
	var sub QuickSubmission
	if a == nil || len(a.Submission) == 0 {
		return sub, fmt.Errorf("%w: 审核记录缺少提交信息", ErrQuickApprovalConflict)
	}
	raw, err := json.Marshal(a.Submission)
	if err != nil {
		return sub, err
	}
	if err := json.Unmarshal(raw, &sub); err != nil {
		return sub, err
	}
	if sub.ShareCode == "" || len(sub.Seasons) == 0 {
		return sub, fmt.Errorf("%w: 审核记录提交信息不完整", ErrQuickApprovalConflict)
	}
	return sub, nil
}

// ---------------- approve(): atomic multi-season reservation ----------------

// ApproveQuickImport is the manual "通过审核并转存" reservation (legacy
// approve()). It runs as one SQLite transaction (writer pool is
// MaxOpenConns(1), serialized by writeMu): validates the ticket, the exact
// submission event and every target season, then reserves all seasons
// atomically (status → 4) and queues the approval (status → queued). No
// network calls happen inside the transaction.
func (s *Service) ApproveQuickImport(ctx context.Context, tmdbID int64, season int, eventID int64, actorID, actorName string) (QuickApprovalResult, error) {
	var result QuickApprovalResult
	if err := s.ensureCompatSchema(ctx); err != nil {
		return result, err
	}
	if tmdbID <= 0 || season < 0 || eventID <= 0 {
		return result, fmt.Errorf("%w: 工单参数无效", ErrInvalidArgument)
	}
	if !s.store.hasSQL() {
		return s.approveQuickImportMem(ctx, tmdbID, season, eventID, actorID, actorName)
	}

	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	w := s.store.writer
	if _, err := w.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return result, err
	}
	rollback := func(reason string) error {
		_, _ = w.ExecContext(ctx, "ROLLBACK")
		return fmt.Errorf("%w: %s", ErrQuickApprovalConflict, reason)
	}
	commit := func() {
		_, _ = w.ExecContext(ctx, "COMMIT")
	}

	// 1. The ticket row must exist.
	var item MediaRequest
	err := w.QueryRowContext(ctx, `
		SELECT tmdb_id, COALESCE(media_type,'movie'), COALESCE(title,''), COALESCE(status,0), COALESCE(season,0)
		FROM media_requests WHERE tmdb_id = ? AND season = ? LIMIT 1`, tmdbID, season).Scan(
		&item.TMDBID, &item.MediaType, &item.Title, &item.Status, &item.Season)
	if err != nil {
		if err == sql.ErrNoRows {
			return result, rollback("工单不存在")
		}
		return result, rollback(err.Error())
	}

	// 2. The exact submission event must exist and match the ticket.
	event, err := s.quickSubmissionEventByID(ctx, eventID, tmdbID, season)
	if err != nil {
		return result, rollback(err.Error())
	}
	if event == nil {
		return result, rollback("本条用户提交不存在或与工单不一致，请刷新后重新审核")
	}
	sub, err := parseQuickSubmission(event, &item)
	if err != nil {
		return result, rollback(strings.TrimPrefix(err.Error(), ErrQuickApprovalConflict.Error()+": "))
	}
	source := event.Source

	// 3. Existing approval for this source: idempotent while busy, rejected
	//    once a transfer has been sent.
	old, err := s.approvalBySource(ctx, source)
	if err != nil {
		return result, rollback(err.Error())
	}
	if old != nil {
		st := strings.ToLower(strings.TrimSpace(old.Status))
		if _, busy := quickApprovalBusyStatuses[st]; busy {
			commit()
			msg := old.Message
			if msg == "" {
				msg = "该分享已在处理，请勿重复提交"
			}
			return QuickApprovalResult{JobID: old.ID, Status: st, Created: false, Message: msg}, nil
		}
		if old.TransferStarted {
			return result, rollback("上次转存已发出，结果需要人工核验，禁止重复转存")
		}
	}

	// 4. Every target season must still be reservable and attached to this
	//    submission source, with no competing auto job or earlier transfer.
	for _, target := range sub.Seasons {
		var tStatus int
		var tType string
		err := w.QueryRowContext(ctx, `
			SELECT COALESCE(status,0), COALESCE(media_type,'movie') FROM media_requests
			WHERE tmdb_id = ? AND season = ? LIMIT 1`, tmdbID, target).Scan(&tStatus, &tType)
		if err != nil {
			if err == sql.ErrNoRows {
				return result, rollback("工单已处理或状态发生变化，请刷新")
			}
			return result, rollback(err.Error())
		}
		allowed := tStatus == 0 || tStatus == 4
		if sub.Scope == "episode" {
			allowed = allowed || tStatus == 7
		}
		if !strings.EqualFold(tType, sub.MediaType) || !allowed {
			return result, rollback("工单已处理或状态发生变化，请刷新")
		}
		targetEvent, err := s.sourceSubmissionEvent(ctx, source, tmdbID, target)
		if err != nil {
			return result, rollback(err.Error())
		}
		if targetEvent == nil {
			return result, rollback("多季工单的上传链接已变化，请重新审核")
		}
		if sub.Scope != "episode" {
			latest, err := s.latestSubmissionSourceFor(ctx, tmdbID, target)
			if err != nil {
				return result, rollback(err.Error())
			}
			if latest != source {
				return result, rollback("工单的上传链接已变化，请重新审核")
			}
		}
		jobs, err := s.listAutoJobsForTicket(ctx, tmdbID, target)
		if err != nil {
			return result, rollback(err.Error())
		}
		for _, job := range jobs {
			st := strings.ToLower(strings.TrimSpace(job.Status))
			switch st {
			case "queued", "processing", "waiting_library", "mp_subscribed", "hdhive_queued":
				return result, rollback("该工单已有执行任务，请等待当前任务完成")
			}
			src := anyToString(job.Details["source"])
			previous, _ := job.Details["submission"].(map[string]any)
			sameShare := src == source || anyToString(previous["share_code"]) == sub.ShareCode
			if boolFromAny(job.Details["transfer_started"]) && sameShare {
				return result, rollback("该链接已发出过转存，需先核验结果")
			}
		}
	}

	// 5. Queue (or re-queue) the approval row.
	nowStr := formatSQLiteTime(s.nowFn())
	submissionJSON, _ := json.Marshal(sub)
	var jid int64
	if old != nil {
		jid = old.ID
		if _, err := w.ExecContext(ctx, `
			UPDATE request_quick_approvals
			SET status = 'queued', actor_id = ?, actor_name = ?, message = '人工审核通过，等待转存', updated_at = ?
			WHERE id = ?`, actorID, actorName, nowStr, jid); err != nil {
			return result, rollback(err.Error())
		}
	} else {
		res, err := w.ExecContext(ctx, `
			INSERT INTO request_quick_approvals
				(source, event_id, tmdb_id, season, status, submission, actor_id, actor_name, message, transfer_started, created_at, updated_at)
			VALUES (?, ?, ?, ?, 'queued', ?, ?, ?, '人工审核通过，等待转存', 0, ?, ?)`,
			source, eventID, tmdbID, season, string(submissionJSON), actorID, actorName, nowStr, nowStr)
		if err != nil {
			return result, rollback(err.Error())
		}
		jid, _ = res.LastInsertId()
	}

	// 6. Reserve every season atomically (status → 4) and record the event.
	for _, target := range sub.Seasons {
		var before int
		if err := w.QueryRowContext(ctx, `SELECT COALESCE(status,0) FROM media_requests WHERE tmdb_id = ? AND season = ?`, tmdbID, target).Scan(&before); err != nil {
			return result, rollback(err.Error())
		}
		allowed := "0,4"
		if sub.Scope == "episode" {
			allowed = "0,4,7"
		}
		if _, err := w.ExecContext(ctx, fmt.Sprintf(`
			UPDATE media_requests SET status = 4, updated_at = ?
			WHERE tmdb_id = ? AND season = ? AND status IN (%s)`, allowed), nowStr, tmdbID, target); err != nil {
			return result, rollback(err.Error())
		}
		s.recordRequestEventTx(ctx, w, RequestEvent{
			TMDBID:     tmdbID,
			Season:     target,
			EventType:  "quick_import_admin_approved",
			FromStatus: &before,
			ToStatus:   ptrInt(4),
			Source:     source,
			ActorID:    actorID,
			ActorName:  actorName,
			Message:    "管理员通过审核，使用用户提供的 115 分享转存",
			Details: map[string]any{
				"approval_id":         jid,
				"submission_event_id": eventID,
				"seasons":             sub.Seasons,
				"episodes":            sub.Episodes,
			},
		}, nowStr)
	}

	commit()
	return QuickApprovalResult{
		JobID:   jid,
		Status:  "queued",
		Created: true,
		Message: "审核已通过，已加入 115 转存队列",
	}, nil
}

// recordRequestEventTx inserts an event inside an already-open transaction
// (the legacy record(..., conn=c) pattern). Failures are swallowed like the
// legacy record_request_event, but the caller owns commit/rollback.
func (s *Service) recordRequestEventTx(ctx context.Context, w *sql.DB, ev RequestEvent, nowStr string) {
	if ev.TMDBID <= 0 {
		return
	}
	ev.EventType = truncateRunes(strings.TrimSpace(ev.EventType), eventTypeMaxLen)
	if ev.EventType == "" {
		ev.EventType = "status_changed"
	}
	ev.Source = truncateRunes(firstNonEmptyStr(strings.TrimSpace(ev.Source), "system"), eventSourceMax)
	ev.ActorID = truncateRunes(ev.ActorID, eventActorMaxLen)
	ev.ActorName = truncateRunes(ev.ActorName, eventActorMaxLen)
	ev.Message = truncateRunes(ev.Message, eventMessageMax)
	_, _ = w.ExecContext(ctx, `
		INSERT INTO media_request_events
			(tmdb_id, season, event_type, from_status, to_status, source,
			 actor_id, actor_name, message, details, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.TMDBID, ev.Season, ev.EventType, ev.FromStatus, ev.ToStatus, ev.Source,
		ev.ActorID, ev.ActorName, ev.Message, eventDetailsJSON(ev.Details), nowStr)
}

func ptrInt(v int) *int { return &v }

func boolFromAny(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case int:
		return t != 0
	case string:
		return t == "true" || t == "1"
	}
	return false
}

// listAutoJobsForTicket returns all auto jobs for one ticket (approve guard).
func (s *Service) listAutoJobsForTicket(ctx context.Context, tmdbID int64, season int) ([]AutoRequestJob, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		out := make([]AutoRequestJob, 0, 2)
		for _, j := range cs.autoJobs {
			if j.TMDBID == tmdbID && j.Season == season {
				out = append(out, *j)
			}
		}
		return out, nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, dedupe_key, tmdb_id, season, media_type, title, year, request_type, episodes,
		       provider, status, selected_slug, selected_title, COALESCE(selected_score,0), attempts,
		       details, error_message, COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM request_auto_jobs WHERE tmdb_id = ? AND season = ?`, tmdbID, season)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AutoRequestJob, 0, 2)
	for rows.Next() {
		var j AutoRequestJob
		var subRaw string
		if err := rows.Scan(&j.ID, &j.DedupeKey, &j.TMDBID, &j.Season, &j.MediaType, &j.Title, &j.Year,
			&j.RequestType, &j.Episodes, &j.Provider, &j.Status, &j.SelectedSlug, &j.SelectedTitle,
			&j.SelectedScore, &j.Attempts, &subRaw, &j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		j.Details = map[string]any{}
		_ = json.Unmarshal([]byte(subRaw), &j.Details)
		out = append(out, j)
	}
	return out, rows.Err()
}

// ---------------- worker state guards (legacy current / mark_failed) ----------------

// quickApprovalCurrent reports whether every season of a submission is still
// in a state the worker may act on (legacy current()): ticket status 4/7,
// the submission source still attached, and (for exact-event jobs) the event
// itself unchanged.
func (s *Service) quickApprovalCurrent(ctx context.Context, job *AIApproval, sub QuickSubmission) (bool, error) {
	if !s.store.hasSQL() {
		// Lock order rule for the in-memory store: store.memMu before cs.mu.
		s.store.memMu.RLock()
		defer s.store.memMu.RUnlock()
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		for _, season := range sub.Seasons {
			rec, ok := s.findMemRequestLocked(job.TMDBID, season)
			if !ok || (rec.Status != 4 && rec.Status != 7) {
				return false, nil
			}
			hasSource := false
			latestSource := ""
			latestID := int64(0)
			for i := range cs.events {
				ev := &cs.events[i]
				if ev.TMDBID != job.TMDBID || ev.Season != season {
					continue
				}
				if ev.Source == job.Source && ev.EventType == "quick_import_requested" {
					hasSource = true
				}
				switch ev.EventType {
				case "submitted", "update_submitted", "quick_import_requested":
					if ev.ID > latestID {
						latestID = ev.ID
						latestSource = ev.Source
					}
				}
			}
			if !hasSource {
				return false, nil
			}
			if sub.Scope != "episode" && latestSource != job.Source {
				return false, nil
			}
			if job.EventID > 0 && season == job.Season {
				found := false
				for i := range cs.events {
					ev := &cs.events[i]
					if ev.ID == job.EventID && ev.EventType == "quick_import_requested" &&
						ev.TMDBID == job.TMDBID && ev.Season == season && ev.Source == job.Source {
						found = true
						break
					}
				}
				if !found {
					return false, nil
				}
			}
		}
		return true, nil
	}
	for _, season := range sub.Seasons {
		var status int
		err := s.store.reader.QueryRowContext(ctx, `
			SELECT COALESCE(status,0) FROM media_requests WHERE tmdb_id = ? AND season = ? LIMIT 1`,
			job.TMDBID, season).Scan(&status)
		if err != nil {
			return false, nil
		}
		if status != 4 && status != 7 {
			return false, nil
		}
		event, err := s.sourceSubmissionEvent(ctx, job.Source, job.TMDBID, season)
		if err != nil || event == nil {
			return false, nil
		}
		if sub.Scope != "episode" {
			latest, err := s.latestSubmissionSourceFor(ctx, job.TMDBID, season)
			if err != nil || latest != job.Source {
				return false, nil
			}
		}
		if job.EventID > 0 && season == job.Season {
			exact, err := s.quickSubmissionEventByID(ctx, job.EventID, job.TMDBID, season)
			if err != nil || exact == nil || exact.Source != job.Source {
				return false, nil
			}
		}
	}
	return true, nil
}

// markQuickApprovalFailedBeforeTransfer restores reservations and fails an
// approval whose transfer never started (legacy mark_failed_before_transfer).
// Returns the seasons restored to pending.
func (s *Service) markQuickApprovalFailedBeforeTransfer(ctx context.Context, job *AIApproval, sub QuickSubmission, jid int64, message string) ([]int, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	restored := make([]int, 0, len(sub.Seasons))

	if !s.store.hasSQL() {
		cs := s.compatState()
		// 1. Decide restorability (approvals live under the compat lock).
		cs.mu.RLock()
		a := cs.approvals[jid]
		restorable := a != nil && !a.TransferStarted && (a.Status == "queued" || a.Status == "processing")
		cs.mu.RUnlock()
		// 2. Restore ticket rows (store memory lock).
		s.store.memMu.Lock()
		if restorable {
			for _, season := range sub.Seasons {
				for _, rec := range s.store.memRequests {
					if rec.TMDBID == job.TMDBID && rec.Season == season && rec.Status == 4 {
						rec.Status = RequestStatusPending
						rec.UpdatedAt = nowStr
						restored = append(restored, season)
					}
				}
			}
		}
		s.store.memMu.Unlock()
		// 3. Update the approval row and append events (compat lock).
		cs.mu.Lock()
		if cur := cs.approvals[jid]; cur != nil {
			cur.Status = "failed"
			cur.Message = message
			cur.UpdatedAt = nowStr
		}
		for _, season := range restored {
			cs.eventNextID++
			cs.events = append(cs.events, RequestEvent{
				ID:         cs.eventNextID,
				TMDBID:     job.TMDBID,
				Season:     season,
				EventType:  "quick_import_admin_reopened",
				FromStatus: ptrInt(4),
				ToStatus:   ptrInt(0),
				Source:     job.Source,
				ActorName:  job.ActorName,
				Message:    "审核在转存前失败，工单已退回待审批",
				Details:    map[string]any{"approval_id": jid, "reason": message},
				CreatedAt:  nowStr,
			})
		}
		cs.eventNextID++
		cs.events = append(cs.events, RequestEvent{
			ID:        cs.eventNextID,
			TMDBID:    job.TMDBID,
			Season:    job.Season,
			EventType: "quick_import_admin_failed",
			Source:    job.Source,
			ActorName: job.ActorName,
			Message:   message,
			Details: map[string]any{
				"approval_id":             jid,
				"transfer_started":        false,
				"request_status_restored": restorable,
				"restored_seasons":        restored,
			},
			CreatedAt: nowStr,
		})
		cs.mu.Unlock()
		return restored, nil
	}

	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	w := s.store.writer
	if _, err := w.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, err
	}

	var aStatus string
	var aStarted int
	err := w.QueryRowContext(ctx, `SELECT status, transfer_started FROM request_quick_approvals WHERE id = ?`, jid).Scan(&aStatus, &aStarted)
	if err != nil && err != sql.ErrNoRows {
		_, _ = w.ExecContext(ctx, "ROLLBACK")
		return nil, err
	}
	restorable := err == nil && aStarted == 0 && (aStatus == "queued" || aStatus == "processing")
	if restorable {
		currentOK := true
		for _, season := range sub.Seasons {
			var status int
			if err := w.QueryRowContext(ctx, `SELECT COALESCE(status,0) FROM media_requests WHERE tmdb_id = ? AND season = ?`, job.TMDBID, season).Scan(&status); err != nil || status != 4 {
				currentOK = false
				break
			}
		}
		if currentOK {
			for _, season := range sub.Seasons {
				res, err := w.ExecContext(ctx, `
					UPDATE media_requests SET status = 0, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status = 4`,
					nowStr, job.TMDBID, season)
				if err != nil {
					continue
				}
				if aff, _ := res.RowsAffected(); aff > 0 {
					restored = append(restored, season)
					s.recordRequestEventTx(ctx, w, RequestEvent{
						TMDBID:     job.TMDBID,
						Season:     season,
						EventType:  "quick_import_admin_reopened",
						FromStatus: ptrInt(4),
						ToStatus:   ptrInt(0),
						Source:     job.Source,
						ActorName:  job.ActorName,
						Message:    "审核在转存前失败，工单已退回待审批",
						Details:    map[string]any{"approval_id": jid, "reason": message},
					}, nowStr)
				}
			}
		}
	}
	if _, err := w.ExecContext(ctx, `
		UPDATE request_quick_approvals SET status = 'failed', message = ?, updated_at = ? WHERE id = ?`,
		message, nowStr, jid); err != nil {
		_, _ = w.ExecContext(ctx, "ROLLBACK")
		return nil, err
	}
	var fromStatus *int
	if restorable {
		fromStatus = ptrInt(4)
	}
	s.recordRequestEventTx(ctx, w, RequestEvent{
		TMDBID:     job.TMDBID,
		Season:     job.Season,
		EventType:  "quick_import_admin_failed",
		FromStatus: fromStatus,
		Source:     job.Source,
		ActorName:  job.ActorName,
		Message:    message,
		Details: map[string]any{
			"approval_id":             jid,
			"transfer_started":        false,
			"request_status_restored": restorable,
			"restored_seasons":        restored,
		},
	}, nowStr)
	if _, err := w.ExecContext(ctx, "COMMIT"); err != nil {
		return nil, err
	}
	return restored, nil
}

// SyncQuickApprovalStatuses keeps the queue aligned with ticket completion
// (legacy _sync_quick_approval_statuses) and repairs stale pre-transfer
// failures (legacy repair_failed_before_transfer). Best effort: errors are
// swallowed so the request list stays available.
func (s *Service) SyncQuickApprovalStatuses(ctx context.Context) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return
	}
	if s.store.hasSQL() {
		s.store.writeMu.Lock()
		_, err := s.store.writer.ExecContext(ctx, `
			UPDATE request_quick_approvals
			SET status = 'completed', message = '115 已入库', updated_at = ?
			WHERE status = 'waiting_library'
			  AND EXISTS (
			      SELECT 1 FROM media_requests r
			      WHERE r.tmdb_id = request_quick_approvals.tmdb_id
			        AND r.season = request_quick_approvals.season
			        AND r.status = 2
			  )`, formatSQLiteTime(s.nowFn()))
		s.store.writeMu.Unlock()
		if err != nil {
			return
		}
	}
	_ = s.repairFailedQuickApprovals(ctx)
}

// repairFailedQuickApprovals restores tickets whose approval failed before any
// transfer was sent (legacy repair_failed_before_transfer).
func (s *Service) repairFailedQuickApprovals(ctx context.Context) error {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return err
	}
	if !s.store.hasSQL() {
		return nil
	}
	rows, err := s.store.reader.QueryContext(ctx, `
		SELECT id, source, event_id, tmdb_id, season, submission,
		       COALESCE(actor_id,''), COALESCE(actor_name,''), COALESCE(message,'')
		FROM request_quick_approvals WHERE status = 'failed' AND transfer_started = 0 ORDER BY id`)
	if err != nil {
		return err
	}
	type failedRow struct {
		id, eventID, tmdbID int64
		season              int
		source              string
		submission          map[string]any
		actorID, actorName  string
		message             string
	}
	var failed []failedRow
	for rows.Next() {
		var fr failedRow
		var subRaw string
		if err := rows.Scan(&fr.id, &fr.source, &fr.eventID, &fr.tmdbID, &fr.season, &subRaw,
			&fr.actorID, &fr.actorName, &fr.message); err != nil {
			rows.Close()
			return err
		}
		fr.submission = map[string]any{}
		_ = json.Unmarshal([]byte(subRaw), &fr.submission)
		failed = append(failed, fr)
	}
	rows.Close()
	if len(failed) == 0 {
		return nil
	}

	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	w := s.store.writer
	if _, err := w.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	nowStr := formatSQLiteTime(s.nowFn())
	for _, fr := range failed {
		var sub QuickSubmission
		raw, _ := json.Marshal(fr.submission)
		if err := json.Unmarshal(raw, &sub); err != nil || sub.ShareCode == "" {
			continue
		}
		if len(sub.Seasons) == 0 {
			sub.Seasons = []int{fr.season}
		}
		currentOK := true
		for _, season := range sub.Seasons {
			var status int
			if err := w.QueryRowContext(ctx, `SELECT COALESCE(status,0) FROM media_requests WHERE tmdb_id = ? AND season = ?`, fr.tmdbID, season).Scan(&status); err != nil || status != 4 {
				currentOK = false
				break
			}
		}
		if !currentOK {
			continue
		}
		for _, season := range sub.Seasons {
			res, err := w.ExecContext(ctx, `
				UPDATE media_requests SET status = 0, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status = 4`,
				nowStr, fr.tmdbID, season)
			if err != nil {
				continue
			}
			if aff, _ := res.RowsAffected(); aff > 0 {
				s.recordRequestEventTx(ctx, w, RequestEvent{
					TMDBID:     fr.tmdbID,
					Season:     season,
					EventType:  "quick_import_admin_reopened",
					FromStatus: ptrInt(4),
					ToStatus:   ptrInt(0),
					Source:     fr.source,
					ActorName:  fr.actorName,
					Message:    "审核在转存前失败，工单已恢复为待审批",
					Details:    map[string]any{"approval_id": fr.id, "reason": fr.message, "legacy_repair": true},
				}, nowStr)
			}
		}
	}
	if _, err := w.ExecContext(ctx, "COMMIT"); err != nil {
		return err
	}
	return nil
}

// approveQuickImportMem is the in-memory-store variant of ApproveQuickImport
// (no SQLite): same validation order and atomic reservation semantics, using
// the coarse compat/store locks.
func (s *Service) approveQuickImportMem(ctx context.Context, tmdbID int64, season int, eventID int64, actorID, actorName string) (QuickApprovalResult, error) {
	fail := func(msg string) (QuickApprovalResult, error) {
		return QuickApprovalResult{}, fmt.Errorf("%w: %s", ErrQuickApprovalConflict, msg)
	}

	s.store.memMu.Lock()
	cs := s.compatState()
	cs.mu.Lock()

	item, ok := s.findMemRequestLocked(tmdbID, season)
	if !ok {
		cs.mu.Unlock()
		s.store.memMu.Unlock()
		return fail("工单不存在")
	}
	var event *RequestEvent
	for i := range cs.events {
		ev := &cs.events[i]
		if ev.ID == eventID && ev.EventType == "quick_import_requested" && ev.TMDBID == tmdbID && ev.Season == season {
			event = ev
			break
		}
	}
	if event == nil {
		cs.mu.Unlock()
		s.store.memMu.Unlock()
		return fail("本条用户提交不存在或与工单不一致，请刷新后重新审核")
	}
	sub, err := parseQuickSubmission(event, item)
	if err != nil {
		cs.mu.Unlock()
		s.store.memMu.Unlock()
		return fail(strings.TrimPrefix(err.Error(), ErrQuickApprovalConflict.Error()+": "))
	}
	source := event.Source

	var old *AIApproval
	for _, a := range cs.approvals {
		if a.Source == source {
			old = a
			break
		}
	}
	if old != nil {
		st := strings.ToLower(strings.TrimSpace(old.Status))
		if _, busy := quickApprovalBusyStatuses[st]; busy {
			msg := old.Message
			if msg == "" {
				msg = "该分享已在处理，请勿重复提交"
			}
			cs.mu.Unlock()
			s.store.memMu.Unlock()
			return QuickApprovalResult{JobID: old.ID, Status: st, Created: false, Message: msg}, nil
		}
		if old.TransferStarted {
			cs.mu.Unlock()
			s.store.memMu.Unlock()
			return fail("上次转存已发出，结果需要人工核验，禁止重复转存")
		}
	}

	for _, target := range sub.Seasons {
		tItem, ok := s.findMemRequestLocked(tmdbID, target)
		if !ok {
			cs.mu.Unlock()
			s.store.memMu.Unlock()
			return fail("工单已处理或状态发生变化，请刷新")
		}
		allowed := tItem.Status == 0 || tItem.Status == 4
		if sub.Scope == "episode" {
			allowed = allowed || tItem.Status == 7
		}
		if !strings.EqualFold(tItem.MediaType, sub.MediaType) || !allowed {
			cs.mu.Unlock()
			s.store.memMu.Unlock()
			return fail("工单已处理或状态发生变化，请刷新")
		}
		hasSourceEvent := false
		for i := range cs.events {
			ev := &cs.events[i]
			if ev.TMDBID == tmdbID && ev.Season == target && ev.Source == source && ev.EventType == "quick_import_requested" {
				hasSourceEvent = true
				break
			}
		}
		if !hasSourceEvent {
			cs.mu.Unlock()
			s.store.memMu.Unlock()
			return fail("多季工单的上传链接已变化，请重新审核")
		}
		if sub.Scope != "episode" {
			var latestSource string
			var latestID int64
			for i := range cs.events {
				ev := &cs.events[i]
				if ev.TMDBID == tmdbID && ev.Season == target {
					switch ev.EventType {
					case "submitted", "update_submitted", "quick_import_requested":
						if ev.ID > latestID {
							latestID = ev.ID
							latestSource = ev.Source
						}
					}
				}
			}
			if latestSource != source {
				cs.mu.Unlock()
				s.store.memMu.Unlock()
				return fail("工单的上传链接已变化，请重新审核")
			}
		}
		for _, j := range cs.autoJobs {
			if j.TMDBID != tmdbID || j.Season != target {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(j.Status)) {
			case "queued", "processing", "waiting_library", "mp_subscribed", "hdhive_queued":
				cs.mu.Unlock()
				s.store.memMu.Unlock()
				return fail("该工单已有执行任务，请等待当前任务完成")
			}
			src := anyToString(j.Details["source"])
			previous, _ := j.Details["submission"].(map[string]any)
			sameShare := src == source || anyToString(previous["share_code"]) == sub.ShareCode
			if boolFromAny(j.Details["transfer_started"]) && sameShare {
				cs.mu.Unlock()
				s.store.memMu.Unlock()
				return fail("该链接已发出过转存，需先核验结果")
			}
		}
	}

	nowStr := formatSQLiteTime(s.nowFn())
	submissionMap, _ := json.Marshal(sub)
	var subMap map[string]any
	_ = json.Unmarshal(submissionMap, &subMap)
	var jid int64
	if old != nil {
		jid = old.ID
		old.Status = "queued"
		old.ActorID = actorID
		old.ActorName = actorName
		old.Message = "人工审核通过，等待转存"
		old.Submission = subMap
		old.UpdatedAt = nowStr
	} else {
		cs.approvalNextID++
		jid = cs.approvalNextID
		cs.approvals[jid] = &AIApproval{
			ID:         jid,
			Source:     source,
			EventID:    eventID,
			TMDBID:     tmdbID,
			Season:     season,
			Status:     "queued",
			Submission: subMap,
			ActorID:    actorID,
			ActorName:  actorName,
			Message:    "人工审核通过，等待转存",
			CreatedAt:  nowStr,
			UpdatedAt:  nowStr,
		}
	}

	for _, target := range sub.Seasons {
		tItem, ok := s.findMemRequestLocked(tmdbID, target)
		if !ok {
			continue
		}
		before := tItem.Status
		allowed := before == 0 || before == 4
		if sub.Scope == "episode" {
			allowed = allowed || before == 7
		}
		if !allowed {
			continue
		}
		tItem.Status = 4
		tItem.UpdatedAt = nowStr
		cs.eventNextID++
		cs.events = append(cs.events, RequestEvent{
			ID:         cs.eventNextID,
			TMDBID:     tmdbID,
			Season:     target,
			EventType:  "quick_import_admin_approved",
			FromStatus: &before,
			ToStatus:   ptrInt(4),
			Source:     source,
			ActorID:    actorID,
			ActorName:  actorName,
			Message:    "管理员通过审核，使用用户提供的 115 分享转存",
			Details: map[string]any{
				"approval_id":         jid,
				"submission_event_id": eventID,
				"seasons":             sub.Seasons,
				"episodes":            sub.Episodes,
			},
			CreatedAt: nowStr,
		})
	}

	cs.mu.Unlock()
	s.store.memMu.Unlock()
	return QuickApprovalResult{
		JobID:   jid,
		Status:  "queued",
		Created: true,
		Message: "审核已通过，已加入 115 转存队列",
	}, nil
}

// findMemRequestLocked looks up a ticket in the in-memory store; callers must
// hold store.memMu (and cs.mu when touching compat state).
func (s *Service) findMemRequestLocked(tmdbID int64, season int) (*MediaRequest, bool) {
	for _, rec := range s.store.memRequests {
		if rec.TMDBID == tmdbID && rec.Season == season {
			return rec, true
		}
	}
	return nil, false
}
