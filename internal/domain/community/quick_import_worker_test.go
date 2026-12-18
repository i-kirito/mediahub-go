package community_test

// quick_import_worker_test.go drives the background executor (manual approval
// queue + user_quick_import auto jobs) against a fake 115 drive: the full
// verify→transfer→waiting_library pipeline, pre-transfer failure restore,
// missing-credential and dry-run honesty, restart uncertainty, transfer
// uncertainty, and the auto-job pipeline including retry/cancel semantics.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/platform/db"
)

// ---------------- fake 115 drive ----------------

type fakeDrive struct {
	configured   bool
	shareFiles   map[string][]community.QuickShareItem // by cid ("0" = share root)
	shareErr     error
	folders      map[string][]community.QuickFolderChild
	folderFiles  map[string][]string
	transferErr  error
	transferErr2 error // error for the second call onward
	calls        int
	createdNames []string
	nextFolderID int
}

func newFakeDrive() *fakeDrive {
	return &fakeDrive{
		configured:  true,
		shareFiles:  map[string][]community.QuickShareItem{},
		folders:     map[string][]community.QuickFolderChild{},
		folderFiles: map[string][]string{},
	}
}

func (f *fakeDrive) Configured() bool { return f.configured }

func (f *fakeDrive) SharePage(ctx context.Context, shareCode, receiveCode, cid string, offset, limit int) (community.QuickSharePage, error) {
	if f.shareErr != nil {
		return community.QuickSharePage{}, f.shareErr
	}
	if cid == "" {
		cid = "0"
	}
	items := f.shareFiles[cid]
	count := len(items)
	if offset >= count {
		return community.QuickSharePage{Items: []community.QuickShareItem{}, Count: count, Offset: offset}, nil
	}
	end := offset + limit
	if end > count {
		end = count
	}
	page := community.QuickSharePage{Items: items[offset:end], Count: count, Offset: offset}
	return page, nil
}

func (f *fakeDrive) ListSubfolders(ctx context.Context, cid string) ([]community.QuickFolderChild, error) {
	return f.folders[cid], nil
}

func (f *fakeDrive) ListFolderFiles(ctx context.Context, cid string) ([]community.QuickFolderChild, error) {
	out := make([]community.QuickFolderChild, 0, len(f.folderFiles[cid]))
	for _, name := range f.folderFiles[cid] {
		out = append(out, community.QuickFolderChild{ID: "f-" + name, Name: name})
	}
	return out, nil
}

func (f *fakeDrive) CreateFolder(ctx context.Context, name, parentCID string) (string, error) {
	f.nextFolderID++
	id := strings.TrimSpace(strings.Repeat("c", 6)) + itoa(f.nextFolderID)
	f.folders[parentCID] = append(f.folders[parentCID], community.QuickFolderChild{ID: id, Name: name, IsDir: true})
	f.createdNames = append(f.createdNames, name)
	return id, nil
}

func (f *fakeDrive) TransferShare(ctx context.Context, req community.QuickTransferRequest) (community.QuickTransferResult, error) {
	f.calls++
	if f.calls == 2 && f.transferErr2 != nil {
		return community.QuickTransferResult{}, f.transferErr2
	}
	if f.transferErr != nil {
		return community.QuickTransferResult{}, f.transferErr
	}
	// Simulate 115 landing the share's video files into the target folder.
	for _, item := range f.shareFiles["0"] {
		if !item.IsDir && strings.HasSuffix(strings.ToLower(item.Name), ".mkv") {
			f.folderFiles[req.TargetCID] = append(f.folderFiles[req.TargetCID], item.Name)
		}
	}
	return community.QuickTransferResult{OK: true}, nil
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	digits := ""
	for v > 0 {
		digits = string(rune('0'+v%10)) + digits
		v /= 10
	}
	return digits
}

type fakeSeasonCounter struct {
	counts map[int]int
	err    error
}

func (f fakeSeasonCounter) SeasonEpisodeCounts(ctx context.Context, tmdbID int64) (map[int]int, error) {
	return f.counts, f.err
}

// ---------------- test scaffolding ----------------

func setupWorkerService(t *testing.T, drive community.QuickImportDrive) (*community.Service, *db.Manager) {
	t.Helper()
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithQuickImportDrive(drive),
		community.WithQuickImportTiming(nil, 0),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return svc, mgr
}

func seedWorkerRequest(t *testing.T, mgr *db.Manager, tmdbID int64, season int, status int, mediaType, title string) {
	t.Helper()
	ctx := context.Background()
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO media_requests (tmdb_id, media_type, title, status, season, episodes, request_type, series_id, requested_by, requested_by_name, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, '', 'new', '', 'u-1', 'Alice', '2030-01-01 08:00:00', '2030-01-01 08:00:00')`,
		tmdbID, mediaType, title, status, season); err != nil {
		t.Fatalf("seed request: %v", err)
	}
}

func queryRequestStatus(t *testing.T, mgr *db.Manager, tmdbID int64, season int) int {
	t.Helper()
	var status int
	err := mgr.MediaHub.Reader.QueryRowContext(context.Background(),
		`SELECT status FROM media_requests WHERE tmdb_id=? AND season=?`, tmdbID, season).Scan(&status)
	if err != nil {
		t.Fatalf("query status: %v", err)
	}
	return status
}

func queryApproval(t *testing.T, mgr *db.Manager, source string) (status string, message string, started bool) {
	t.Helper()
	err := mgr.MediaHub.Reader.QueryRowContext(context.Background(),
		`SELECT status, COALESCE(message,''), transfer_started FROM request_quick_approvals WHERE source=?`, source).
		Scan(&status, &message, &started)
	if err != nil {
		t.Fatalf("query approval: %v", err)
	}
	return status, message, started
}

func seedWorkerSubmission(t *testing.T, svc *community.Service, tmdbID int64, season int, source string, details map[string]any) int64 {
	t.Helper()
	return seedSubmission(t, svc, tmdbID, season, source, details)
}

// ---------------- manual approval pipeline ----------------

func TestQuickImportWorkerFullPipeline(t *testing.T) {
	drive := newFakeDrive()
	drive.shareFiles["0"] = []community.QuickShareItem{
		{Name: "Severance.S01E01.mkv", FileID: "1"},
		{Name: "Severance.S01E02.mkv", FileID: "2"},
	}
	svc, mgr := setupWorkerService(t, drive)
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7101, 1, 0, "tv", "Severance")
	source := "user_quick_import:pipe-1"
	eventID := seedWorkerSubmission(t, svc, 7101, 1, source, seasonDetails([]int{1}, "season"))
	if _, err := svc.ApproveQuickImport(ctx, 7101, 1, eventID, "admin-1", "root"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	svc.RunQuickImportOnce(ctx)

	status, message, started := queryApproval(t, mgr, source)
	if status != "waiting_library" {
		t.Fatalf("expected waiting_library, got %q (%s)", status, message)
	}
	if !started {
		t.Fatalf("expected transfer_started=1")
	}
	if drive.calls != 1 {
		t.Fatalf("expected exactly one transfer call, got %d", drive.calls)
	}
	if got := queryRequestStatus(t, mgr, 7101, 1); got != 7 {
		t.Fatalf("expected ticket status 7 (待入库), got %d", got)
	}
	// Target folders /115转存/剧集 were created.
	joined := strings.Join(drive.createdNames, ",")
	if !strings.Contains(joined, "115转存") || !strings.Contains(joined, "剧集") {
		t.Fatalf("expected 115转存/剧集 folder creation, got %v", drive.createdNames)
	}
	// Event trail: transferred + verified.
	events, _ := svc.GetRequestEvents(ctx, 7101, 1, 20)
	var transferred *community.RequestEvent
	for i := range events {
		if events[i].EventType == "quick_import_transferred" {
			transferred = &events[i]
		}
	}
	if transferred == nil {
		t.Fatalf("expected quick_import_transferred event: %+v", events)
	}
	if transferred.Details["transfer_verified"] != true {
		t.Fatalf("expected transfer_verified=true, got %v", transferred.Details["transfer_verified"])
	}
	if !strings.Contains(transferred.Message, "115 文件落地已确认") {
		t.Fatalf("unexpected stage message: %s", transferred.Message)
	}
}

func TestQuickImportWorkerVerificationFailureRestores(t *testing.T) {
	drive := newFakeDrive()
	// Share contains no verifiable video => worker must fail before transfer
	// and restore the reservation.
	drive.shareFiles["0"] = []community.QuickShareItem{
		{Name: "readme.txt"},
	}
	svc, mgr := setupWorkerService(t, drive)
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7102, 1, 0, "tv", "Silo")
	source := "user_quick_import:pipe-2"
	eventID := seedWorkerSubmission(t, svc, 7102, 1, source, seasonDetails([]int{1}, "season"))
	if _, err := svc.ApproveQuickImport(ctx, 7102, 1, eventID, "admin-1", "root"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	svc.RunQuickImportOnce(ctx)

	status, message, started := queryApproval(t, mgr, source)
	if status != "failed" {
		t.Fatalf("expected failed approval, got %q (%s)", status, message)
	}
	if started {
		t.Fatalf("transfer must not have started")
	}
	if drive.calls != 0 {
		t.Fatalf("no transfer expected, got %d calls", drive.calls)
	}
	if got := queryRequestStatus(t, mgr, 7102, 1); got != 0 {
		t.Fatalf("expected ticket restored to 0, got %d", got)
	}
	events, _ := svc.GetRequestEvents(ctx, 7102, 1, 20)
	var hasReopened, hasFailed bool
	for _, ev := range events {
		if ev.EventType == "quick_import_admin_reopened" {
			hasReopened = true
		}
		if ev.EventType == "quick_import_admin_failed" {
			hasFailed = true
		}
	}
	if !hasReopened || !hasFailed {
		t.Fatalf("expected reopened+failed events: %+v", events)
	}
}

func TestQuickImportWorkerNotConfiguredFailsHonest(t *testing.T) {
	drive := newFakeDrive()
	drive.configured = false
	svc, mgr := setupWorkerService(t, drive)
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7103, 0, 0, "movie", "It")
	source := "user_quick_import:nocred"
	eventID := seedWorkerSubmission(t, svc, 7103, 0, source, map[string]any{
		"share_url": "https://115.com/s/abc123XYZ", "scope": "movie", "seasons": []int{0}, "episodes": []int{},
	})
	if _, err := svc.ApproveQuickImport(ctx, 7103, 0, eventID, "admin-1", "root"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	svc.RunQuickImportOnce(ctx)

	status, message, _ := queryApproval(t, mgr, source)
	if status != "failed" {
		t.Fatalf("expected failed, got %q", status)
	}
	if !strings.Contains(message, "115 转存凭据未配置") {
		t.Fatalf("expected explicit credential message, got %q", message)
	}
	if got := queryRequestStatus(t, mgr, 7103, 0); got != 0 {
		t.Fatalf("expected restored ticket, got %d", got)
	}
}

func TestQuickImportWorkerDryRunFailsHonest(t *testing.T) {
	drive := newFakeDrive()
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithQuickImportDrive(drive),
		community.WithQuickImportTiming(nil, 0),
		community.WithDryRun(true),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7104, 0, 0, "movie", "Dune")
	source := "user_quick_import:dryrun"
	eventID := seedWorkerSubmission(t, svc, 7104, 0, source, map[string]any{
		"share_url": "https://115.com/s/abc123XYZ", "scope": "movie", "seasons": []int{0}, "episodes": []int{},
	})
	if _, err := svc.ApproveQuickImport(ctx, 7104, 0, eventID, "admin-1", "root"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	svc.RunQuickImportOnce(ctx)

	status, message, _ := queryApproval(t, mgr, source)
	if status != "failed" || !strings.Contains(message, "dry-run") {
		t.Fatalf("expected honest dry-run failure, got %q (%s)", status, message)
	}
	if drive.calls != 0 {
		t.Fatalf("dry-run must not call 115, got %d", drive.calls)
	}
}

func TestQuickImportWorkerUncertainOnRestart(t *testing.T) {
	drive := newFakeDrive()
	drive.shareFiles["0"] = []community.QuickShareItem{{Name: "Severance.S01E01.mkv", FileID: "1"}}
	svc, mgr := setupWorkerService(t, drive)
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7105, 1, 4, "tv", "Severance")
	source := "user_quick_import:restart"
	eventID := seedWorkerSubmission(t, svc, 7105, 1, source, seasonDetails([]int{1}, "season"))
	if _, err := svc.ApproveQuickImport(ctx, 7105, 1, eventID, "admin-1", "root"); err != nil {
		t.Fatalf("approve: %v", err)
	}
	// Simulate a crash after the transfer was sent: processing + transfer_started.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`UPDATE request_quick_approvals SET status='processing', transfer_started=1 WHERE source=?`, source); err != nil {
		t.Fatalf("simulate crash: %v", err)
	}

	svc.RunQuickImportOnce(ctx)

	status, message, _ := queryApproval(t, mgr, source)
	if status != "uncertain" {
		t.Fatalf("expected uncertain, got %q (%s)", status, message)
	}
	if !strings.Contains(message, "禁止重复转存") {
		t.Fatalf("expected no-repeat message, got %q", message)
	}
	if drive.calls != 0 {
		t.Fatalf("must not re-transfer, got %d calls", drive.calls)
	}
}

func TestQuickImportWorkerTransferUncertain(t *testing.T) {
	drive := newFakeDrive()
	drive.shareFiles["0"] = []community.QuickShareItem{{Name: "Severance.S01E01.mkv", FileID: "1"}}
	drive.transferErr = errFake115{"115 风控：请稍后再试"}
	svc, mgr := setupWorkerService(t, drive)
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7106, 1, 0, "tv", "Severance")
	source := "user_quick_import:uncertain"
	eventID := seedWorkerSubmission(t, svc, 7106, 1, source, seasonDetails([]int{1}, "season"))
	if _, err := svc.ApproveQuickImport(ctx, 7106, 1, eventID, "admin-1", "root"); err != nil {
		t.Fatalf("approve: %v", err)
	}

	svc.RunQuickImportOnce(ctx)

	status, message, started := queryApproval(t, mgr, source)
	if status != "uncertain" {
		t.Fatalf("expected uncertain after transfer error, got %q (%s)", status, message)
	}
	if !started {
		t.Fatalf("expected transfer_started=1")
	}
	// Ticket stays reserved (4): the transfer may have landed; only manual
	// verification can move it.
	if got := queryRequestStatus(t, mgr, 7106, 1); got != 4 {
		t.Fatalf("expected ticket to stay at 4, got %d", got)
	}
	events, _ := svc.GetRequestEvents(ctx, 7106, 1, 20)
	var hasFailed bool
	for _, ev := range events {
		if ev.EventType == "quick_import_admin_failed" && ev.Details["transfer_started"] == true {
			hasFailed = true
		}
	}
	if !hasFailed {
		t.Fatalf("expected transfer_started failure event: %+v", events)
	}
}

type errFake115 struct{ msg string }

func (e errFake115) Error() string { return e.msg }

// ---------------- auto-job quick pipeline ----------------

func TestQuickAutoJobWorkerPipeline(t *testing.T) {
	drive := newFakeDrive()
	drive.shareFiles["0"] = []community.QuickShareItem{
		{Name: "Silo.S01E01.mkv", FileID: "1"},
		{Name: "Silo.S01E02.mkv", FileID: "2"},
	}
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithQuickImportDrive(drive),
		community.WithQuickImportTiming(nil, 0),
		community.WithTMDBSeasonCounter(fakeSeasonCounter{counts: map[int]int{1: 2}}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7201, 1, 0, "tv", "Silo")
	source := "user_quick_import:auto-1"
	seedWorkerSubmission(t, svc, 7201, 1, source, seasonDetails([]int{1}, "season"))
	// Enqueue the auto job like the portal quick-transfer does.
	seedAutoJobSQL(t, mgr, 7201, 1, source)

	svc.RunQuickImportOnce(ctx)

	var jobStatus string
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT status FROM request_auto_jobs WHERE tmdb_id=7201 AND season=1`).Scan(&jobStatus)
	if jobStatus != "waiting_library" {
		t.Fatalf("expected job waiting_library, got %q", jobStatus)
	}
	if got := queryRequestStatus(t, mgr, 7201, 1); got != 7 {
		t.Fatalf("expected ticket status 7, got %d", got)
	}
	events, _ := svc.GetRequestEvents(ctx, 7201, 1, 20)
	var hasTransferred bool
	for _, ev := range events {
		if ev.EventType == "quick_import_transferred" {
			hasTransferred = true
		}
	}
	if !hasTransferred {
		t.Fatalf("expected transferred event: %+v", events)
	}
}

func TestQuickAutoJobWorkerManualRequiredOnIncompleteSeason(t *testing.T) {
	drive := newFakeDrive()
	// Share has only E01 but TMDB expects 2 episodes => manual review.
	drive.shareFiles["0"] = []community.QuickShareItem{
		{Name: "Silo.S01E01.mkv", FileID: "1"},
	}
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithQuickImportDrive(drive),
		community.WithQuickImportTiming(nil, 0),
		community.WithTMDBSeasonCounter(fakeSeasonCounter{counts: map[int]int{1: 2}}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7202, 1, 0, "tv", "Silo")
	source := "user_quick_import:auto-2"
	seedWorkerSubmission(t, svc, 7202, 1, source, seasonDetails([]int{1}, "season"))
	seedAutoJobSQL(t, mgr, 7202, 1, source)

	svc.RunQuickImportOnce(ctx)

	var jobStatus, jobErr string
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx,
		`SELECT status, COALESCE(error_message,'') FROM request_auto_jobs WHERE tmdb_id=7202 AND season=1`).Scan(&jobStatus, &jobErr)
	if jobStatus != "manual_required" {
		t.Fatalf("expected manual_required, got %q (%s)", jobStatus, jobErr)
	}
	if !strings.Contains(jobErr, "未完整覆盖") {
		t.Fatalf("expected coverage message, got %q", jobErr)
	}
	if drive.calls != 0 {
		t.Fatalf("must not transfer incomplete season, got %d", drive.calls)
	}
	events, _ := svc.GetRequestEvents(ctx, 7202, 1, 20)
	var hasManual bool
	for _, ev := range events {
		if ev.EventType == "auto_manual_required" {
			hasManual = true
		}
	}
	if !hasManual {
		t.Fatalf("expected auto_manual_required event: %+v", events)
	}
}

func TestQuickAutoJobCancelStopsExecution(t *testing.T) {
	drive := newFakeDrive()
	drive.shareFiles["0"] = []community.QuickShareItem{{Name: "Silo.S01E01.mkv", FileID: "1"}}
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithQuickImportDrive(drive),
		community.WithQuickImportTiming(nil, 0),
		community.WithTMDBSeasonCounter(fakeSeasonCounter{counts: map[int]int{1: 1}}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7203, 1, 0, "tv", "Silo")
	source := "user_quick_import:auto-3"
	seedWorkerSubmission(t, svc, 7203, 1, source, seasonDetails([]int{1}, "season"))
	seedAutoJobSQL(t, mgr, 7203, 1, source)

	// Admin cancels before the worker picks it up.
	cancelAutoJobSQL(t, mgr, 7203, 1)
	svc.RunQuickImportOnce(ctx)

	var jobStatus string
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT status FROM request_auto_jobs WHERE tmdb_id=7203 AND season=1`).Scan(&jobStatus)
	if jobStatus != "cancelled" {
		t.Fatalf("cancelled job must stay cancelled, got %q", jobStatus)
	}
	if drive.calls != 0 {
		t.Fatalf("cancelled job must not transfer, got %d", drive.calls)
	}

	// Re-queue (auto-retry semantics) and let the worker run it.
	requeueAutoJobSQL(t, mgr, 7203, 1)
	svc.RunQuickImportOnce(ctx)
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT status FROM request_auto_jobs WHERE tmdb_id=7203 AND season=1`).Scan(&jobStatus)
	if jobStatus != "waiting_library" {
		t.Fatalf("expected requeued job to complete, got %q", jobStatus)
	}
}

// ---------------- SQL helpers for auto-job tests ----------------

func seedAutoJobSQL(t *testing.T, mgr *db.Manager, tmdbID int64, season int, source string) {
	t.Helper()
	details := `{"source":"` + source + `"}`
	if _, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `
		INSERT INTO request_auto_jobs (dedupe_key, tmdb_id, season, media_type, title, provider, status, details, created_at, updated_at)
		VALUES (?, ?, ?, 'tv', 'Silo', 'auto', 'queued', ?, '2030-01-01 08:00:00', '2030-01-01 08:00:00')`,
		fmt.Sprintf("quick:%d:%d", tmdbID, season), tmdbID, season, details); err != nil {
		t.Fatalf("seed auto job: %v", err)
	}
}

func cancelAutoJobSQL(t *testing.T, mgr *db.Manager, tmdbID int64, season int) {
	t.Helper()
	if _, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `
		UPDATE request_auto_jobs SET status='cancelled', error_message='管理员已停止自动接单'
		WHERE tmdb_id=? AND season=? AND status IN ('queued','dry_run')`, tmdbID, season); err != nil {
		t.Fatalf("cancel auto job: %v", err)
	}
}

func requeueAutoJobSQL(t *testing.T, mgr *db.Manager, tmdbID int64, season int) {
	t.Helper()
	if _, err := mgr.MediaHub.Writer.ExecContext(context.Background(), `
		UPDATE request_auto_jobs SET status='queued', error_message=''
		WHERE tmdb_id=? AND season=? AND status='cancelled'`, tmdbID, season); err != nil {
		t.Fatalf("requeue auto job: %v", err)
	}
}

func TestQuickAutoJobDuplicateTransferGuard(t *testing.T) {
	drive := newFakeDrive()
	drive.shareFiles["0"] = []community.QuickShareItem{{Name: "Silo.S01E01.mkv", FileID: "1"}}
	mgr := openTestDB(t)
	svc := community.NewService(
		community.WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		community.WithQuickImportDrive(drive),
		community.WithQuickImportTiming(nil, 0),
		community.WithTMDBSeasonCounter(fakeSeasonCounter{counts: map[int]int{1: 1}}),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	ctx := context.Background()

	seedWorkerRequest(t, mgr, 7204, 1, 0, "tv", "Silo")
	source := "user_quick_import:auto-dup"
	seedWorkerSubmission(t, svc, 7204, 1, source, seasonDetails([]int{1}, "season"))
	// A previous run of this submission already transferred.
	if !svc.RecordRequestEvent(ctx, community.RequestEvent{
		TMDBID: 7204, Season: 1, EventType: "quick_import_transferred",
		Source: source, Message: "已转存",
	}) {
		t.Fatalf("seed transfer event")
	}
	seedAutoJobSQL(t, mgr, 7204, 1, source)

	svc.RunQuickImportOnce(ctx)

	var jobStatus string
	_ = mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT status FROM request_auto_jobs WHERE tmdb_id=7204 AND season=1`).Scan(&jobStatus)
	if jobStatus != "completed" {
		t.Fatalf("duplicate job must close as completed, got %q", jobStatus)
	}
	if drive.calls != 0 {
		t.Fatalf("must not transfer the same share twice, got %d calls", drive.calls)
	}
}
