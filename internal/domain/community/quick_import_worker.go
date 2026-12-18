package community

// quick_import_worker.go is the Go port of the legacy background executors:
//
//   - overlay/admin_quick_approval.py Worker/loop  (manual approval queue)
//   - overlay/request_quick_import_patch.py _process_quick (auto-job quick path)
//
// One worker goroutine consumes two queues every few seconds:
//
//  1. request_quick_approvals rows in queued/processing (manual "审核并转存").
//  2. request_auto_jobs rows in queued/dry_run whose details.source is a
//     user_quick_import submission (automatic ingestion of user shares).
//
// Both paths run the same safety contract: verify the share inventory before
// transferring, atomically mark transfer_started so a crash can never cause a
// duplicate transfer, record every stage into media_request_events, and fail
// closed (uncertain/failed/manual_required) instead of faking success when
// 115 credentials, dry-run mode, or upstream state block the transfer.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

// QuickImportWorkerInterval is the legacy worker loop period (3s).
const QuickImportWorkerInterval = 3 * time.Second

// QuickFolderChild is one entry (file or folder) under a 115 directory.
type QuickFolderChild struct {
	ID    string
	Name  string
	IsDir bool
}

// QuickTransferRequest asks the drive to receive a whole 115 share into a folder.
type QuickTransferRequest struct {
	ShareCode   string
	ReceiveCode string
	TargetCID   string
}

// QuickTransferResult reports whether 115 accepted the transfer.
type QuickTransferResult struct {
	OK      bool
	Message string
}

// QuickImportDrive is the 115 capability subset the quick-import worker needs.
// internal/web adapts the cloud115 gateway client onto this interface; tests
// inject fakes.
type QuickImportDrive interface {
	Configured() bool
	// SharePage reads one page of a share snapshot (legacy get_share_snap).
	SharePage(ctx context.Context, shareCode, receiveCode, cid string, offset, limit int) (QuickSharePage, error)
	// ListSubfolders lists child folders of a directory (folder resolution).
	ListSubfolders(ctx context.Context, cid string) ([]QuickFolderChild, error)
	// ListFolderFiles lists files in a directory (transfer visibility check).
	ListFolderFiles(ctx context.Context, cid string) ([]QuickFolderChild, error)
	// CreateFolder creates a folder and returns its cid.
	CreateFolder(ctx context.Context, name, parentCID string) (string, error)
	// TransferShare receives the whole share into the target folder.
	TransferShare(ctx context.Context, req QuickTransferRequest) (QuickTransferResult, error)
}

// SharePage implements QuickShareReader over the drive interface.
type driveShareReader struct{ drive QuickImportDrive }

func (r driveShareReader) SharePage(ctx context.Context, shareCode, receiveCode, cid string, offset, limit int) (QuickSharePage, error) {
	return r.drive.SharePage(ctx, shareCode, receiveCode, cid, offset, limit)
}

// TMDBSeasonCounter optionally supplies per-season episode counts so the
// automatic path can confirm whole-season completeness (legacy get_tv_details).
type TMDBSeasonCounter interface {
	SeasonEpisodeCounts(ctx context.Context, tmdbID int64) (map[int]int, error)
}

// ---------------- worker lifecycle ----------------

// QuickImportWorker consumes the quick-import queues in the background.
type QuickImportWorker struct {
	svc         *Service
	drive       QuickImportDrive
	interval    time.Duration
	retryDelays []time.Duration
	verifyDelay time.Duration
	logger      *logx.Logger

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// StartQuickImportWorker launches the background executor. It is a no-op when
// no 115 drive is wired or the worker is already running; Stop waits for an
// in-flight job to finish.
func (s *Service) StartQuickImportWorker() {
	if s == nil || s.quickDrive == nil {
		return
	}
	s.workerMu.Lock()
	if s.quickWorker != nil {
		s.workerMu.Unlock()
		return
	}
	w := &QuickImportWorker{
		svc:         s,
		drive:       s.quickDrive,
		interval:    s.quickWorkerInterval,
		retryDelays: s.quickShareRetryDelays,
		verifyDelay: s.quickVerifyDelay,
		logger:      s.logger,
		done:        make(chan struct{}),
	}
	if w.interval <= 0 {
		w.interval = QuickImportWorkerInterval
	}
	if w.retryDelays == nil {
		w.retryDelays = QuickShareRetryDelays
	}
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	s.quickWorker = w
	s.workerMu.Unlock()

	go w.run(ctx)
	if s.logger != nil {
		s.logger.Info("快速审核转存执行器已启动", "interval_seconds", int(w.interval.Seconds()))
	}
}

// RunQuickImportOnce processes one queue item synchronously (manual approval
// queue first, then user_quick_import auto jobs). Used by tests and by the
// approve handler to kick the executor without waiting for the next tick.
func (s *Service) RunQuickImportOnce(ctx context.Context) {
	if s == nil || s.quickDrive == nil {
		return
	}
	w := &QuickImportWorker{
		svc:         s,
		drive:       s.quickDrive,
		retryDelays: s.quickShareRetryDelays,
		verifyDelay: s.quickVerifyDelay,
		logger:      s.logger,
	}
	if w.retryDelays == nil {
		w.retryDelays = QuickShareRetryDelays
	}
	w.once(ctx)
}

// StopQuickImportWorker stops the background executor and waits for the
// current job (if any) to settle.
func (s *Service) StopQuickImportWorker() {
	s.workerMu.Lock()
	w := s.quickWorker
	s.quickWorker = nil
	s.workerMu.Unlock()
	if w == nil {
		return
	}
	w.mu.Lock()
	cancel := w.cancel
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	<-w.done
	if s.logger != nil {
		s.logger.Info("快速审核转存执行器已停止")
	}
}

func (w *QuickImportWorker) run(ctx context.Context) {
	defer close(w.done)
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.once(ctx)
		}
	}
}

// once processes at most one queue item per tick (legacy Worker.once + 3s loop).
func (w *QuickImportWorker) once(ctx context.Context) {
	defer func() {
		if r := recover(); r != nil {
			if w.logger != nil {
				w.logger.Error("人工审核转存任务异常", "panic", fmt.Sprint(r))
			}
		}
	}()
	if w.processNextApproval(ctx) {
		return
	}
	w.processNextAutoQuickJob(ctx)
}

// ---------------- queue access ----------------

func (s *Service) nextQueuedQuickApproval(ctx context.Context) (*AIApproval, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		var best *AIApproval
		for _, a := range cs.approvals {
			st := strings.ToLower(strings.TrimSpace(a.Status))
			if st != "queued" && st != "processing" {
				continue
			}
			if best == nil || a.ID < best.ID {
				best = a
			}
		}
		if best == nil {
			return nil, nil
		}
		cp := *best
		return &cp, nil
	}
	var a AIApproval
	var subRaw string
	var ts int
	err := s.store.reader.QueryRowContext(ctx, `
		SELECT id, source, event_id, tmdb_id, season, status, submission,
		       COALESCE(actor_id,''), COALESCE(actor_name,''), COALESCE(message,''),
		       transfer_started, COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM request_quick_approvals
		WHERE status IN ('queued','processing')
		ORDER BY id LIMIT 1`).Scan(
		&a.ID, &a.Source, &a.EventID, &a.TMDBID, &a.Season, &a.Status, &subRaw,
		&a.ActorID, &a.ActorName, &a.Message, &ts, &a.CreatedAt, &a.UpdatedAt)
	if err != nil {
		return nil, nil
	}
	a.TransferStarted = ts != 0
	a.Submission = map[string]any{}
	_ = json.Unmarshal([]byte(subRaw), &a.Submission)
	return &a, nil
}

func (s *Service) updateQuickApprovalStatus(ctx context.Context, jid int64, status, message string) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		if a := cs.approvals[jid]; a != nil {
			a.Status = status
			a.Message = message
			a.UpdatedAt = nowStr
		}
		cs.mu.Unlock()
		return
	}
	s.store.writeMu.Lock()
	_, _ = s.store.writer.ExecContext(ctx, `
		UPDATE request_quick_approvals SET status = ?, message = ?, updated_at = ? WHERE id = ?`,
		status, message, nowStr, jid)
	s.store.writeMu.Unlock()
}

// markQuickApprovalTransferStarted atomically flips transfer_started for a
// processing approval after re-checking the submission is still current
// (legacy mark_transfer_started). Returns false when the state changed and the
// transfer must not be sent.
func (s *Service) markQuickApprovalTransferStarted(ctx context.Context, job *AIApproval, sub QuickSubmission, message string) (bool, error) {
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		a := cs.approvals[job.ID]
		if a == nil || a.Status != "processing" || a.TransferStarted {
			cs.mu.Unlock()
			return false, nil
		}
		a.TransferStarted = true
		a.Message = message
		a.UpdatedAt = formatSQLiteTime(s.nowFn())
		cs.mu.Unlock()
		return true, nil
	}
	currentOK, err := s.quickApprovalCurrent(ctx, job, sub)
	if err != nil {
		return false, err
	}
	if !currentOK {
		return false, nil
	}
	s.store.writeMu.Lock()
	defer s.store.writeMu.Unlock()
	res, err := s.store.writer.ExecContext(ctx, `
		UPDATE request_quick_approvals
		SET transfer_started = 1, message = ?, updated_at = ?
		WHERE id = ? AND status = 'processing' AND transfer_started = 0`,
		message, formatSQLiteTime(s.nowFn()), job.ID)
	if err != nil {
		return false, err
	}
	aff, _ := res.RowsAffected()
	return aff == 1, nil
}

// resolveQuickTransferFolder ensures /115转存/电影|剧集 exists and returns the
// target folder (legacy hdhive_transfer_folders.resolve_hdhive_category_folder,
// cache removed).
func (w *QuickImportWorker) resolveQuickTransferFolder(ctx context.Context, mediaType string) (string, string, error) {
	leaf := "剧集"
	if normalizeQuickMediaType(mediaType) == "movie" {
		leaf = "电影"
	}
	rootID, err := w.ensureFolder(ctx, "0", "115转存")
	if err != nil {
		return "", "", err
	}
	folderID, err := w.ensureFolder(ctx, rootID, leaf)
	if err != nil {
		return "", "", err
	}
	return folderID, "/115转存/" + leaf, nil
}

func (w *QuickImportWorker) ensureFolder(ctx context.Context, parentCID, name string) (string, error) {
	children, err := w.drive.ListSubfolders(ctx, parentCID)
	if err != nil {
		return "", fmt.Errorf("115 目录读取失败: %w", err)
	}
	for _, child := range children {
		if !child.IsDir {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(child.Name), name) && child.ID != "" {
			return child.ID, nil
		}
	}
	folderID, err := w.drive.CreateFolder(ctx, name, parentCID)
	if err != nil {
		return "", fmt.Errorf("无法创建 115 %s 目录: %w", name, err)
	}
	if folderID == "" {
		return "", fmt.Errorf("无法创建 115 %s 目录", name)
	}
	return folderID, nil
}

func normalizeQuickMediaType(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "movie", "film", "影片", "电影":
		return "movie"
	default:
		return "tv"
	}
}

// ---------------- manual approval pipeline ----------------

func (w *QuickImportWorker) processNextApproval(ctx context.Context) bool {
	job, err := w.svc.nextQueuedQuickApproval(ctx)
	if err != nil || job == nil {
		return false
	}
	w.processApproval(ctx, job)
	return true
}

func (w *QuickImportWorker) processApproval(ctx context.Context, job *AIApproval) {
	jid := job.ID
	sub, err := quickSubmissionFromApprovalRow(job)
	if err != nil {
		w.svc.updateQuickApprovalStatus(ctx, jid, "failed", truncateRunes(err.Error(), 260))
		return
	}
	if job.TransferStarted {
		// The service restarted after the transfer was sent: never auto-resume.
		w.svc.updateQuickApprovalStatus(ctx, jid, "uncertain", "服务曾在转存阶段中断，请核验 115 目录；禁止重复转存")
		return
	}
	if w.svc.dryRun {
		w.failApprovalBeforeTransfer(ctx, job, sub, "当前为 dry-run 模式，未执行真实 115 转存核验；请关闭 dry-run 并配置 115 Cookie 后重试")
		return
	}
	if !w.drive.Configured() {
		w.failApprovalBeforeTransfer(ctx, job, sub, "115 转存凭据未配置（缺少 cloud115 cookie），无法核对并转存分享；请在系统设置或环境变量 CLOUD115_COOKIE 配置后重试")
		return
	}

	currentOK, err := w.svc.quickApprovalCurrent(ctx, job, sub)
	if err != nil || !currentOK {
		w.failApprovalBeforeTransfer(ctx, job, sub, "工单或上传链接已变化，本次未转存")
		return
	}

	w.svc.updateQuickApprovalStatus(ctx, jid, "processing", "正在核对用户分享文件")
	paths, err := ReadQuickShareInventory(ctx, driveShareReader{drive: w.drive}, sub.ShareCode, sub.ReceiveCode, w.retryDelays)
	if err != nil {
		w.failApprovalBeforeTransfer(ctx, job, sub, truncateRunes(err.Error(), 500))
		return
	}
	reason, err := VerifyApprovedQuickFiles(paths, sub)
	if err != nil {
		w.failApprovalBeforeTransfer(ctx, job, sub, truncateRunes(err.Error(), 500))
		return
	}

	folderID, folderPath, err := w.resolveQuickTransferFolder(ctx, sub.MediaType)
	if err != nil {
		w.failApprovalBeforeTransfer(ctx, job, sub, truncateRunes(err.Error(), 500))
		return
	}
	started, err := w.svc.markQuickApprovalTransferStarted(ctx, job, sub, "文件范围核验通过，正在转存")
	if err != nil {
		w.failApprovalBeforeTransfer(ctx, job, sub, truncateRunes(err.Error(), 500))
		return
	}
	if !started {
		w.failApprovalBeforeTransfer(ctx, job, sub, "任务状态已变化，已阻止重复转存")
		return
	}

	accepted, transferErr := w.sendTransfer(ctx, sub, folderID)
	verified := false
	if transferErr == nil && accepted {
		verified = w.waitForTransferVisible(ctx, folderID, sub.Title)
	} else if transferErr != nil {
		// 115 may reject a share that is already in the target folder (state
		// false / duplicate). Verify the destination before declaring failure.
		verified = w.waitForTransferVisible(ctx, folderID, sub.Title)
		if !verified {
			w.failApprovalAfterTransfer(ctx, job, truncateRunes("115 未确认转存成功；"+transferErr.Error(), 500))
			return
		}
	}
	if !verified && !accepted {
		w.failApprovalAfterTransfer(ctx, job, "115 未确认转存成功；已停止自动重试，请管理员核验")
		return
	}

	stage := "115 已接受转存，等待入库确认；文件落地待核验，请勿重复转存"
	if verified {
		stage = "115 文件落地已确认，等待媒体入库"
	}
	w.finalizeApprovalTransfer(ctx, job, sub, verified, folderID, folderPath, reason, stage)
}

// sendTransfer performs the 115 share receive call.
func (w *QuickImportWorker) sendTransfer(ctx context.Context, sub QuickSubmission, folderID string) (bool, error) {
	result, err := w.drive.TransferShare(ctx, QuickTransferRequest{
		ShareCode:   sub.ShareCode,
		ReceiveCode: sub.ReceiveCode,
		TargetCID:   folderID,
	})
	if err != nil {
		return false, err
	}
	return result.OK, nil
}

// waitForTransferVisible polls the destination folder for the transferred title
// (legacy verify_hdhive_transfer_visible: 3 attempts, 2s delay).
func (w *QuickImportWorker) waitForTransferVisible(ctx context.Context, folderID, title string) bool {
	for attempt := 0; attempt < 3; attempt++ {
		children, err := w.drive.ListFolderFiles(ctx, folderID)
		if err == nil {
			names := make([]string, 0, len(children))
			for _, child := range children {
				names = append(names, child.Name)
			}
			if QuickTransferVisible([]string{title}, names) {
				return true
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(w.verifyDelay):
		}
	}
	return false
}

// finalizeApprovalTransfer applies the post-transfer state: tickets 4→7, events,
// and the terminal approval status (legacy Worker.process final transaction).
func (w *QuickImportWorker) finalizeApprovalTransfer(ctx context.Context, job *AIApproval, sub QuickSubmission, verified bool, folderID, folderPath, reason, stage string) {
	unchanged, err := w.svc.quickApprovalCurrent(ctx, job, sub)
	if err != nil {
		unchanged = false
	}
	eventType := "quick_import_transfer_accepted"
	if verified {
		eventType = "quick_import_transferred"
	}
	nowStr := formatSQLiteTime(w.svc.nowFn())

	if w.svc.store.hasSQL() {
		w.svc.store.writeMu.Lock()
		w2 := w.svc.store.writer
		_, _ = w2.ExecContext(ctx, "BEGIN IMMEDIATE")
		for _, season := range sub.Seasons {
			if unchanged {
				if _, err := w2.ExecContext(ctx, `
					UPDATE media_requests SET status = 7, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status = 4`,
					nowStr, job.TMDBID, season); err != nil {
					continue
				}
			}
			toStatus := 7
			if !unchanged {
				toStatus = 0
			}
			w.svc.recordRequestEventTx(ctx, w2, RequestEvent{
				TMDBID:     job.TMDBID,
				Season:     season,
				EventType:  eventType,
				FromStatus: ptrInt(4),
				ToStatus:   &toStatus,
				Source:     job.Source,
				ActorName:  firstNonEmptyStr(job.ActorName, "115 自动审核"),
				Message:    stage + "；" + reason,
				Details: map[string]any{
					"approval_id":       job.ID,
					"folder_id":         folderID,
					"folder_path":       folderPath,
					"seasons":           sub.Seasons,
					"episodes":          sub.Episodes,
					"transfer_accepted": true,
					"transfer_verified": verified,
				},
			}, nowStr)
		}
		finalStatus := "conflict"
		finalMessage := "115 已接受转存，但工单状态已变化；请管理员核验"
		if unchanged {
			finalStatus = "waiting_library"
			finalMessage = stage
		}
		_, _ = w2.ExecContext(ctx, `
			UPDATE request_quick_approvals SET status = ?, message = ?, updated_at = ? WHERE id = ?`,
			finalStatus, finalMessage, nowStr, job.ID)
		_, _ = w2.ExecContext(ctx, "COMMIT")
		w.svc.store.writeMu.Unlock()
		return
	}

	// In-memory path. Lock order rule: store.memMu before cs.mu.
	w.svc.store.memMu.Lock()
	if unchanged {
		for _, season := range sub.Seasons {
			if rec, ok := w.svc.findMemRequestLocked(job.TMDBID, season); ok && rec.Status == 4 {
				rec.Status = 7
				rec.UpdatedAt = nowStr
			}
		}
	}
	w.svc.store.memMu.Unlock()
	cs := w.svc.compatState()
	cs.mu.Lock()
	if a := cs.approvals[job.ID]; a != nil {
		if unchanged {
			a.Status = "waiting_library"
			a.Message = stage
		} else {
			a.Status = "conflict"
			a.Message = "115 已接受转存，但工单状态已变化；请管理员核验"
		}
		a.TransferStarted = true
		a.UpdatedAt = nowStr
	}
	for _, season := range sub.Seasons {
		cs.eventNextID++
		toStatus := 0
		if unchanged {
			toStatus = 7
		}
		cs.events = append(cs.events, RequestEvent{
			ID:         cs.eventNextID,
			TMDBID:     job.TMDBID,
			Season:     season,
			EventType:  eventType,
			FromStatus: ptrInt(4),
			ToStatus:   &toStatus,
			Source:     job.Source,
			ActorName:  firstNonEmptyStr(job.ActorName, "115 自动审核"),
			Message:    stage + "；" + reason,
			Details: map[string]any{
				"approval_id":       job.ID,
				"folder_id":         folderID,
				"seasons":           sub.Seasons,
				"transfer_accepted": true,
				"transfer_verified": verified,
			},
			CreatedAt: nowStr,
		})
	}
	cs.mu.Unlock()
}

// failApprovalBeforeTransfer fails an approval whose transfer never started,
// restoring reservations (legacy mark_failed_before_transfer).
func (w *QuickImportWorker) failApprovalBeforeTransfer(ctx context.Context, job *AIApproval, sub QuickSubmission, message string) {
	message = strings.TrimSpace(message)
	if message == "" {
		message = "115 分享审核失败，等待管理员处理"
	}
	if _, err := w.svc.markQuickApprovalFailedBeforeTransfer(ctx, job, sub, job.ID, message); err != nil && w.svc.logger != nil {
		w.svc.logger.Warn("快速审核失败状态写入失败", "approval_id", job.ID, "error", err.Error())
	}
}

// failApprovalAfterTransfer marks an approval uncertain after the transfer was
// sent (legacy: update uncertain + quick_import_admin_failed event).
func (w *QuickImportWorker) failApprovalAfterTransfer(ctx context.Context, job *AIApproval, message string) {
	message = strings.TrimSpace(message)
	if message == "" {
		message = "115 转存已开始，结果待人工核验"
	}
	w.svc.updateQuickApprovalStatus(ctx, job.ID, "uncertain", message)
	w.svc.RecordRequestEvent(ctx, RequestEvent{
		TMDBID:    job.TMDBID,
		Season:    job.Season,
		EventType: "quick_import_admin_failed",
		Source:    job.Source,
		ActorName: job.ActorName,
		Message:   message,
		Details:   map[string]any{"approval_id": job.ID, "transfer_started": true},
	})
}

// ---------------- auto-job quick pipeline (legacy _process_quick) ----------------

// nextQuickAutoJob returns the oldest queued/dry_run auto job whose details
// carry a user_quick_import source.
func (s *Service) nextQuickAutoJob(ctx context.Context) (*AutoRequestJob, error) {
	jobs, err := s.listAutoJobsByStatus(ctx, []string{"queued", "dry_run"}, 50)
	if err != nil {
		return nil, err
	}
	for i := range jobs {
		source := anyToString(jobs[i].Details["source"])
		if strings.HasPrefix(source, QuickImportSourcePrefix+":") {
			cp := jobs[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *Service) listAutoJobsByStatus(ctx context.Context, statuses []string, limit int) ([]AutoRequestJob, error) {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return nil, err
	}
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.RLock()
		defer cs.mu.RUnlock()
		out := make([]AutoRequestJob, 0, 8)
		for _, j := range cs.autoJobs {
			for _, st := range statuses {
				if j.Status == st {
					out = append(out, *j)
					break
				}
			}
		}
		sortAutoJobsByID(out)
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(statuses)), ",")
	q := fmt.Sprintf(`
		SELECT id, dedupe_key, tmdb_id, season, media_type, title, year, request_type, episodes,
		       provider, status, selected_slug, selected_title, COALESCE(selected_score,0), attempts,
		       details, error_message, COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM request_auto_jobs WHERE status IN (%s) ORDER BY id LIMIT ?`, placeholders)
	args := make([]any, 0, len(statuses)+1)
	for _, st := range statuses {
		args = append(args, st)
	}
	args = append(args, limit)
	rows, err := s.store.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AutoRequestJob, 0, 8)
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

func sortAutoJobsByID(xs []AutoRequestJob) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j].ID < xs[j-1].ID; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}

// claimQuickAutoJob flips a queued job to processing (single worker; the status
// guard makes a double claim impossible).
func (s *Service) claimQuickAutoJob(ctx context.Context, id int64) bool {
	if err := s.ensureCompatSchema(ctx); err != nil {
		return false
	}
	nowStr := formatSQLiteTime(s.nowFn())
	if !s.store.hasSQL() {
		cs := s.compatState()
		cs.mu.Lock()
		defer cs.mu.Unlock()
		j := cs.autoJobs[id]
		if j == nil || (j.Status != "queued" && j.Status != "dry_run") {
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
		WHERE id = ? AND status IN ('queued','dry_run')`, nowStr, id)
	if err != nil {
		return false
	}
	aff, _ := res.RowsAffected()
	return aff == 1
}

func (w *QuickImportWorker) processNextAutoQuickJob(ctx context.Context) {
	job, err := w.svc.nextQuickAutoJob(ctx)
	if err != nil || job == nil {
		return
	}
	if !w.svc.claimQuickAutoJob(ctx, job.ID) {
		return
	}
	w.processQuickAutoJob(ctx, job)
}

func (w *QuickImportWorker) processQuickAutoJob(ctx context.Context, job *AutoRequestJob) {
	source := anyToString(job.Details["source"])
	if boolFromAny(job.Details["transfer_started"]) && !boolFromAny(job.Details["transfer_accepted"]) {
		w.markAutoJobManualRequired(ctx, job, "上次 115 转存结果待核验，禁止重复自动转存")
		return
	}
	event, err := w.svc.sourceSubmissionEvent(ctx, source, job.TMDBID, job.Season)
	if err != nil {
		event = nil
	}
	if event == nil {
		// The generic admin retry may have rewritten the job source; fall back
		// to the latest submission for this ticket (legacy _process_quick).
		event, _ = w.svc.latestQuickSubmissionEvent(ctx, job.TMDBID, job.Season)
		if event == nil || event.EventType != "quick_import_requested" {
			event = nil
		}
	}
	if event == nil {
		w.markAutoJobManualRequired(ctx, job, "缺少用户提供的 115 分享，等待管理员处理")
		return
	}
	req, found := w.svc.findRequestByTMDBSeason(ctx, job.TMDBID, job.Season)
	if !found {
		w.markAutoJobManualRequired(ctx, job, "工单不存在，等待管理员处理")
		return
	}
	sub, err := parseQuickSubmission(event, req)
	if err != nil {
		w.markAutoJobManualRequired(ctx, job, truncateRunes(strings.TrimPrefix(err.Error(), ErrQuickApprovalConflict.Error()+": "), 500))
		return
	}
	if sub.Scope == "episode" {
		w.markAutoJobManualRequired(ctx, job, "单集转存已进入工单，等待管理员处理")
		return
	}
	// Duplicate-job guard: this submission source already transferred (e.g. a
	// retry created a second job). Never transfer the same share twice.
	if transferred, terr := w.svc.hasQuickTransferEvent(ctx, event.Source, job.TMDBID); terr == nil && transferred {
		if err := w.svc.setAutoJobStatusCompat(ctx, job.ID, "completed", "该分享已完成转存，任务关闭"); err != nil && w.svc.logger != nil {
			w.svc.logger.Warn("自动接单任务关闭失败", "job_id", job.ID, "error", err.Error())
		}
		return
	}
	if w.svc.dryRun {
		w.markAutoJobManualRequired(ctx, job, "当前为 dry-run 模式，未执行真实 115 转存；请关闭 dry-run 并配置 115 Cookie 后重试")
		return
	}
	if !w.drive.Configured() {
		w.markAutoJobManualRequired(ctx, job, "115 转存凭据未配置（缺少 cloud115 cookie），无法自动转存；请配置后重试")
		return
	}

	paths, err := ReadQuickShareInventory(ctx, driveShareReader{drive: w.drive}, sub.ShareCode, sub.ReceiveCode, w.retryDelays)
	if err != nil {
		w.markAutoJobManualRequired(ctx, job, truncateRunes(err.Error(), 500))
		return
	}
	reason, err := VerifyApprovedQuickFiles(paths, sub)
	if err != nil {
		w.markAutoJobManualRequired(ctx, job, truncateRunes(err.Error(), 500))
		return
	}
	// Whole-season shares must cover every episode of each target season
	// (legacy verify_inventory with TMDB expected counts). Fail closed when
	// the episode counts are unknown.
	if normalizeQuickMediaType(sub.MediaType) == "tv" && len(sub.Seasons) > 0 {
		counts := map[int]int{}
		if w.svc.tmdbSeasons != nil {
			counts, err = w.svc.tmdbSeasons.SeasonEpisodeCounts(ctx, sub.TMDBID)
			if err != nil {
				counts = nil
			}
		}
		if len(counts) == 0 {
			w.markAutoJobManualRequired(ctx, job, "目标季总集数未知，等待管理员核验")
			return
		}
		for _, season := range sub.Seasons {
			expected := counts[season]
			ok, why := VerifyQuickInventoryCompleteness(paths, season, expected)
			if !ok {
				w.markAutoJobManualRequired(ctx, job, why+"，交给管理员处理")
				return
			}
			reason = reason + "；" + why
		}
	}

	folderID, folderPath, err := w.resolveQuickTransferFolder(ctx, sub.MediaType)
	if err != nil {
		w.markAutoJobManualRequired(ctx, job, truncateRunes(err.Error(), 500))
		return
	}
	w.mergeAutoJobDetails(ctx, job.ID, map[string]any{
		"transfer_started": true,
		"submission": map[string]any{
			"share_code": sub.ShareCode,
			"share_url":  sub.ShareURL,
			"seasons":    sub.Seasons,
			"source":     source,
		},
		"current_stage": "115 分享核验通过，正在转存",
	})
	accepted, transferErr := w.sendTransfer(ctx, sub, folderID)
	verified := false
	if transferErr == nil && accepted {
		verified = w.waitForTransferVisible(ctx, folderID, sub.Title)
	} else if transferErr != nil {
		verified = w.waitForTransferVisible(ctx, folderID, sub.Title)
		if !verified {
			w.finishQuickAutoJobFailed(ctx, job, sub, "115 未确认转存成功；"+transferErr.Error())
			return
		}
	}
	if !verified && !accepted {
		w.finishQuickAutoJobFailed(ctx, job, sub, "115 未确认转存成功；已停止自动重试，请管理员核验")
		return
	}

	stage := "115 已接受转存，等待入库确认；文件落地待核验，请勿重复转存"
	if verified {
		stage = "115 文件落地已确认，等待媒体入库"
	}
	w.finalizeAutoQuickTransfer(ctx, job, sub, event, verified, folderID, folderPath, reason, stage)
}

// finalizeAutoQuickTransfer applies the post-transfer state for the auto path:
// tickets → 7, events, job → waiting_library (legacy _process_quick final block).
func (w *QuickImportWorker) finalizeAutoQuickTransfer(ctx context.Context, job *AutoRequestJob, sub QuickSubmission, event *RequestEvent, verified bool, folderID, folderPath, reason, stage string) {
	eventType := "quick_import_transfer_accepted"
	if verified {
		eventType = "quick_import_transferred"
	}
	nowStr := formatSQLiteTime(w.svc.nowFn())

	if w.svc.store.hasSQL() {
		w.svc.store.writeMu.Lock()
		w2 := w.svc.store.writer
		_, _ = w2.ExecContext(ctx, "BEGIN IMMEDIATE")
		blocking := false
		for _, season := range sub.Seasons {
			var status int
			if err := w2.QueryRowContext(ctx, `SELECT COALESCE(status,0) FROM media_requests WHERE tmdb_id = ? AND season = ?`, job.TMDBID, season).Scan(&status); err != nil {
				blocking = true
				break
			}
			latestSource, _ := w.svc.latestSubmissionSourceFor(ctx, job.TMDBID, season)
			if (status != 0 && status != 7) || latestSource != event.Source {
				blocking = true
				break
			}
		}
		if blocking {
			_, _ = w2.ExecContext(ctx, "ROLLBACK")
			w.svc.store.writeMu.Unlock()
			w.markAutoJobManualRequired(ctx, job, "115 已接受转存，但工单或上传链接已变化，请管理员核验")
			return
		}
		for _, season := range sub.Seasons {
			res, err := w2.ExecContext(ctx, `
				UPDATE media_requests SET status = 7, updated_at = ? WHERE tmdb_id = ? AND season = ? AND status = 0`,
				nowStr, job.TMDBID, season)
			if err != nil {
				continue
			}
			if aff, _ := res.RowsAffected(); aff == 0 {
				continue
			}
			fromStatus := 0
			toStatus := 7
			w.svc.recordRequestEventTx(ctx, w2, RequestEvent{
				TMDBID:     job.TMDBID,
				Season:     season,
				EventType:  eventType,
				FromStatus: &fromStatus,
				ToStatus:   &toStatus,
				Source:     event.Source,
				ActorName:  "115 自动审核",
				Message:    stage + "；" + reason,
				Details: map[string]any{
					"job_id":            job.ID,
					"folder_id":         folderID,
					"folder_path":       folderPath,
					"seasons":           sub.Seasons,
					"transfer_accepted": true,
					"transfer_verified": verified,
				},
			}, nowStr)
		}
		_, _ = w2.ExecContext(ctx, `
			UPDATE request_auto_jobs SET status = 'waiting_library', error_message = '', updated_at = ? WHERE id = ?`,
			nowStr, job.ID)
		_, _ = w2.ExecContext(ctx, "COMMIT")
		w.svc.store.writeMu.Unlock()
		return
	}

	cs := w.svc.compatState()
	cs.mu.Lock()
	if j := cs.autoJobs[job.ID]; j != nil {
		j.Status = "waiting_library"
		j.ErrorMessage = ""
		j.UpdatedAt = nowStr
	}
	cs.mu.Unlock()
}

// finishQuickAutoJobFailed records a post-transfer uncertainty for the auto path.
func (w *QuickImportWorker) finishQuickAutoJobFailed(ctx context.Context, job *AutoRequestJob, sub QuickSubmission, message string) {
	w.mergeAutoJobDetails(ctx, job.ID, map[string]any{"transfer_started": true, "current_stage": "115 转存已开始，结果待人工核验"})
	w.markAutoJobManualRequired(ctx, job, message)
}

// markAutoJobManualRequired moves a job to manual_required and records the
// auto_manual_required event (legacy _mark_manual_required).
func (w *QuickImportWorker) markAutoJobManualRequired(ctx context.Context, job *AutoRequestJob, message string) {
	message = strings.TrimSpace(message)
	if message == "" {
		message = "自动接单转人工"
	}
	message = truncateRunes(message, 500)
	if err := w.svc.setAutoJobStatusCompat(ctx, job.ID, "manual_required", message); err != nil {
		if w.svc.logger != nil {
			w.svc.logger.Warn("自动接单任务状态更新失败", "job_id", job.ID, "error", err.Error())
		}
	}
	w.svc.RecordRequestEvent(ctx, RequestEvent{
		TMDBID:    job.TMDBID,
		Season:    job.Season,
		EventType: "auto_manual_required",
		Source:    firstNonEmptyStr(anyToString(job.Details["source"]), "auto_dispatcher"),
		ActorName: "自动接单",
		Message:   message,
		Details:   map[string]any{"job_id": job.ID},
	})
	if w.svc.logger != nil {
		w.svc.logger.Warn("[REQUEST-AUTO] 任务转人工", "job_id", job.ID, "tmdb_id", job.TMDBID, "season", job.Season, "reason", message)
	}
}

// mergeAutoJobDetails merges keys into a job's details JSON.
func (w *QuickImportWorker) mergeAutoJobDetails(ctx context.Context, jobID int64, patch map[string]any) {
	if err := w.svc.ensureCompatSchema(ctx); err != nil {
		return
	}
	nowStr := formatSQLiteTime(w.svc.nowFn())
	if !w.svc.store.hasSQL() {
		cs := w.svc.compatState()
		cs.mu.Lock()
		if j := cs.autoJobs[jobID]; j != nil {
			if j.Details == nil {
				j.Details = map[string]any{}
			}
			for k, v := range patch {
				j.Details[k] = v
			}
			j.UpdatedAt = nowStr
		}
		cs.mu.Unlock()
		return
	}
	w.svc.store.writeMu.Lock()
	defer w.svc.store.writeMu.Unlock()
	var raw string
	if err := w.svc.store.writer.QueryRowContext(ctx, `SELECT details FROM request_auto_jobs WHERE id = ?`, jobID).Scan(&raw); err != nil {
		return
	}
	details := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &details)
	for k, v := range patch {
		details[k] = v
	}
	merged, _ := json.Marshal(details)
	_, _ = w.svc.store.writer.ExecContext(ctx, `UPDATE request_auto_jobs SET details = ?, updated_at = ? WHERE id = ?`, string(merged), nowStr, jobID)
}
