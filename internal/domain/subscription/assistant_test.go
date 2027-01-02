package subscription

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/resources"
)

type fakeAssistantTMDB struct {
	mu       sync.Mutex
	metadata map[string]*TMDBMediaMetadata
	recheck  map[string]int64
}

func (f *fakeAssistantTMDB) GetMediaMetadata(_ context.Context, mediaType string, tmdbID int64, season int) (*TMDBMediaMetadata, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fmt.Sprintf("%s:%d:%d", mediaType, tmdbID, season)
	if m, ok := f.metadata[key]; ok {
		return m, nil
	}
	return nil, nil
}

func (f *fakeAssistantTMDB) RecheckTitleTMDBID(_ context.Context, title, mediaType string, _ int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := fmt.Sprintf("%s:%s", mediaType, strings.ToLower(strings.TrimSpace(title)))
	return f.recheck[key], nil
}

type fakeAssistantDownloader struct {
	mu            sync.Mutex
	tasks         []AssistantDownloadTask
	reachable     map[int64]bool
	trackerErrors map[string]string
	deleted       []string
}

func (f *fakeAssistantDownloader) ListAllTasks(_ context.Context) ([]AssistantDownloadTask, map[int64]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reach := make(map[int64]bool, len(f.reachable))
	for k, v := range f.reachable {
		reach[k] = v
	}
	return append([]AssistantDownloadTask(nil), f.tasks...), reach, nil
}

func (f *fakeAssistantDownloader) FetchTrackerError(_ context.Context, _ int64, hash string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.trackerErrors[strings.ToLower(hash)], nil
}

func (f *fakeAssistantDownloader) DeleteTask(_ context.Context, _ int64, hash string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, strings.ToLower(hash))
	return nil
}

type fakeAssistantPTBridge struct {
	mu         sync.Mutex
	dispatches []PTActiveDispatch
	replaced   []string
}

func (f *fakeAssistantPTBridge) ListActivePushedDispatches(_ context.Context) ([]PTActiveDispatch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]PTActiveDispatch(nil), f.dispatches...), nil
}

func (f *fakeAssistantPTBridge) MarkDispatchReplaced(_ context.Context, subID int64, infoHash, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replaced = append(f.replaced, fmt.Sprintf("%d:%s", subID, strings.ToLower(infoHash)))
	return nil
}

type fakeUpload115Checker struct {
	uploading map[string]bool
}

func (f *fakeUpload115Checker) IsInfoHashUploading(_ context.Context, infoHash string) (bool, error) {
	return f.uploading[strings.ToLower(infoHash)], nil
}

func flexIntPtr(v int) *FlexInt {
	f := FlexInt(v)
	return &f
}

func newAssistantTestEnv(t *testing.T, startNow time.Time) (*Service, *sql.DB, *time.Time) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "sae_test.db")
	db, err := sql.Open("sqlite", dbPath+"?_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	clock := startNow.UTC()
	var mu sync.Mutex
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	svc := NewService(WithDB(db, db), WithNowFunc(nowFn))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	return svc, db, &clock
}

func mustEnableAssistant(t *testing.T, svc *Service, mutate func(*AssistantConfig)) AssistantConfig {
	t.Helper()
	cfg := DefaultAssistantConfig()
	cfg.Enabled = true
	cfg.DryRun = false
	cfg.DownloadMonitorDryRun = false
	if mutate != nil {
		mutate(&cfg)
	}
	updated, err := svc.store.UpdateAssistantConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("update assistant config: %v", err)
	}
	return updated
}

func TestAssistantSafeDefaults(t *testing.T) {
	svc, _, _ := newAssistantTestEnv(t, time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
	cfg, err := svc.store.GetAssistantConfig(context.Background())
	if err != nil {
		t.Fatalf("get default config: %v", err)
	}
	if cfg.Enabled || !cfg.DryRun || !cfg.DownloadMonitorDryRun || cfg.RecognitionMode != RecognitionModeAudit {
		t.Fatalf("unsafe defaults: %+v", cfg)
	}
	if cfg.CompletionGuardMode != GuardModeBalanced || cfg.PreAirMovieDays != 7 || cfg.PreAirTVDays != 14 ||
		cfg.AiringGapDays != 30 || cfg.NoDownloadTVDays != 180 || cfg.NoDownloadMovieDays != 365 ||
		cfg.PausedProbeAfterDays != 30 || cfg.PausedProbeIntervalHours != 144 ||
		cfg.VolatilityWindowDays != 3 || cfg.CadenceMultiplier != 2.5 || cfg.CadenceMinWindowDays != 7 ||
		cfg.CadenceMinEpisodes != 3 || cfg.SeasonCooldownDays != 14 || cfg.GuardTimeoutDays != 7 ||
		cfg.SnapshotRetentionDays != 180 || cfg.PostcheckIntervalHours != 12 ||
		cfg.WashExpireMovieDays != 14 || cfg.WashExpireTVDays != 7 ||
		cfg.DownloadCheckIntervalMinutes != 30 || cfg.StalledWindowMinutes != 720 ||
		cfg.StalledProgressThreshold != 10 || cfg.QueueGraceMultiplier != 2 || cfg.StalledRetryLimit != 3 ||
		cfg.FingerprintRetentionHours != 24 {
		t.Fatalf("defaults mismatch: %+v", cfg)
	}
	if !slices.Contains(cfg.ExcludedTags, "H&R") {
		t.Fatalf("expected H&R in excluded_tags: %+v", cfg.ExcludedTags)
	}
}

func TestAssistantPausePriorityAndExternalLock(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc, _, clock := newAssistantTestEnv(t, now)
	ctx := context.Background()

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Future Movie",
		MediaType: "movie",
		TMDBID:    1001,
		Year:      2027,
		SourceTag: "manual",
		Enabled:   boolPtr(true),
		Status:    StatusActive,
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}
	tmdb := &fakeAssistantTMDB{
		metadata: map[string]*TMDBMediaMetadata{
			"movie:1001:0": {
				MediaType:   "movie",
				TMDBID:      1001,
				ReleaseDate: "2027-02-01",
			},
		},
	}
	svc.AttachAssistantDeps(AssistantDeps{TMDB: tmdb})
	mustEnableAssistant(t, svc, nil)

	// Run lifecycle -> should pre_air sleep (release 2027-02-01, wake 2027-01-25).
	if _, err := svc.Assistant().RunOnce(ctx, AssistantRunRequest{Scope: AssistantScopeLifecycle}, "test"); err != nil {
		t.Fatalf("run lifecycle: %v", err)
	}
	got, _ := svc.GetContent(ctx, sub.ID)
	if got.Status != StatusPaused || got.Lifecycle == nil || got.Lifecycle.PauseReason != PauseReasonPreAir || !got.Lifecycle.ManagedPaused {
		t.Fatalf("expected pre_air managed pause, got status=%s lifecycle=%+v", got.Status, got.Lifecycle)
	}

	// Advance clock past wake date (2027-01-26) -> should auto-wake!
	*clock = time.Date(2027, 1, 26, 12, 0, 0, 0, time.UTC)
	if _, err := svc.Assistant().RunOnce(ctx, AssistantRunRequest{Scope: AssistantScopeLifecycle}, "test"); err != nil {
		t.Fatalf("run wake lifecycle: %v", err)
	}
	got, _ = svc.GetContent(ctx, sub.ID)
	if got.Status != StatusActive || !got.Enabled {
		t.Fatalf("expected auto-wake to active, got %s enabled=%v", got.Status, got.Enabled)
	}

	// Now user manually pauses -> external lock must NEVER be overridden.
	if _, err := svc.UpdateContent(ctx, sub.ID, ContentUpsertRequest{
		Title:     sub.Title,
		MediaType: "movie",
		TMDBID:    1001,
		Year:      2027,
		Enabled:   boolPtr(false),
		Status:    StatusPaused,
	}); err != nil {
		t.Fatalf("manual pause: %v", err)
	}
	*clock = time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	if _, err := svc.Assistant().RunOnce(ctx, AssistantRunRequest{Scope: AssistantScopeAll}, "test"); err != nil {
		t.Fatalf("run after manual pause: %v", err)
	}
	got, _ = svc.GetContent(ctx, sub.ID)
	if got.Status != StatusPaused || got.Lifecycle == nil || got.Lifecycle.PauseReason != PauseReasonExternal || got.Lifecycle.ManagedPaused {
		t.Fatalf("external pause must remain untouched, got status=%s lifecycle=%+v", got.Status, got.Lifecycle)
	}
}

func TestAssistantPendingCoordination(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc, _, _ := newAssistantTestEnv(t, now)
	ctx := context.Background()

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:         "Ongoing Show",
		MediaType:     "tv",
		TMDBID:        2002,
		Season:        1,
		TotalEpisodes: flexIntPtr(2),
		Enabled:       boolPtr(true),
		Status:        StatusActive,
	})
	if err != nil {
		t.Fatalf("create tv sub: %v", err)
	}
	tmdb := &fakeAssistantTMDB{
		metadata: map[string]*TMDBMediaMetadata{
			"tv:2002:1": {
				MediaType: "tv",
				TMDBID:    2002,
				Season:    1,
				Status:    "Returning Series",
				Episodes: []TMDBEpisodeInfo{
					{EpisodeNumber: 1, AirDate: "2027-01-01"},
					{EpisodeNumber: 2, AirDate: ""},
				},
			},
		},
	}
	svc.AttachAssistantDeps(AssistantDeps{TMDB: tmdb})
	cfg := mustEnableAssistant(t, svc, nil)

	// Record an in-flight 115 cloud transfer reservation.
	if err := svc.store.RecordCloudTransfer(ctx, *sub, 1, []int{1}, false, "hdhive", "ep1", 24*time.Hour); err != nil {
		t.Fatalf("record cloud transfer: %v", err)
	}
	// Mark guard_veto active.
	if err := svc.Assistant().setPendingSource(ctx, sub.ID, PendingSourceGuard, true, now.Format(time.RFC3339Nano), now.Add(7*24*time.Hour).Format(time.RFC3339Nano), "veto"); err != nil {
		t.Fatalf("set guard_veto: %v", err)
	}
	sources, err := svc.Assistant().ReconcilePendingSources(ctx, *sub, cfg, tmdb.metadata["tv:2002:1"], false, nil, false)
	if err != nil {
		t.Fatalf("reconcile pending: %v", err)
	}
	for _, want := range []string{PendingSourceJudge, PendingSourceDownload, PendingSourceGuard} {
		if !slices.Contains(sources, want) {
			t.Fatalf("missing pending source %q in %v", want, sources)
		}
	}
	// Completion must be blocked while download_pending/guard_veto remain.
	if err := svc.completeSubscription(ctx, sub.ID); err != nil {
		t.Fatalf("completeSubscription: %v", err)
	}
	got, _ := svc.GetContent(ctx, sub.ID)
	if got.Status != StatusActive {
		t.Fatalf("expected status active while pending, got %s", got.Status)
	}

	// Clear ONLY download_pending -> guard_veto & pending_judge still keep it pending.
	_ = svc.store.ClearCloudTransfersForSubscription(ctx, sub.ID)
	sources, _ = svc.Assistant().ReconcilePendingSources(ctx, *sub, cfg, tmdb.metadata["tv:2002:1"], false, nil, false)
	if len(sources) != 2 {
		t.Fatalf("expected 2 remaining pending sources, got %v", sources)
	}

	// Clear remaining sources -> returns cleanly to empty pending set.
	_ = svc.Assistant().setPendingSource(ctx, sub.ID, PendingSourceGuard, false, "", "", "")
	endedMeta := &TMDBMediaMetadata{
		MediaType: "tv", TMDBID: 2002, Season: 1, Status: "Ended",
		Episodes: []TMDBEpisodeInfo{{EpisodeNumber: 1, AirDate: "2026-10-01"}, {EpisodeNumber: 2, AirDate: "2026-10-08"}},
	}
	sources, _ = svc.Assistant().ReconcilePendingSources(ctx, *sub, cfg, endedMeta, false, nil, false)
	if len(sources) != 0 {
		t.Fatalf("expected all pending sources cleared, got %v", sources)
	}
}

func TestAssistantCompletionGuardAndPostcheckReopen(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc, _, clock := newAssistantTestEnv(t, now)
	ctx := context.Background()

	var notices []string
	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:              "Weekly Anime",
		MediaType:          "tv",
		TMDBID:             3003,
		Season:             1,
		TotalEpisodes:      flexIntPtr(3),
		DownloadedEpisodes: []int{1, 2},
		Enabled:            boolPtr(true),
		Status:             StatusActive,
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}
	tmdb := &fakeAssistantTMDB{
		metadata: map[string]*TMDBMediaMetadata{
			"tv:3003:1": {
				MediaType: "tv",
				TMDBID:    3003,
				Season:    1,
				Status:    "Returning Series",
				Episodes: []TMDBEpisodeInfo{
					{EpisodeNumber: 1, AirDate: "2026-12-01"},
					{EpisodeNumber: 2, AirDate: "2026-12-08"},
					{EpisodeNumber: 3, AirDate: "2026-12-15"},
				},
			},
		},
	}
	svc.AttachAssistantDeps(AssistantDeps{
		TMDB: tmdb,
		Notifier: func(_ context.Context, _, msg string) error {
			notices = append(notices, msg)
			return nil
		},
	})
	cfg := mustEnableAssistant(t, svc, nil)

	// Cadence check: 7d gap * 2.5 = 17.5d window from 2026-12-15 -> expires 2027-01-01 12:00 UTC.
	est := EstimateCadence(tmdb.metadata["tv:3003:1"], cfg, now)
	if est.MedianGapDays != 7 || est.WindowDays != 17.5 || !est.Expired {
		t.Fatalf("unexpected cadence estimate: %+v", est)
	}

	// Simulate volatility within 3d window -> guard must veto completion.
	_ = svc.store.RecordEpisodeVolatility(ctx, EpisodeVolatilityRecord{
		SubscriptionID: sub.ID, TMDBID: 3003, Season: 1, TotalEpisodes: 2, AiredEpisodes: 2,
		ObservedAt: now.Add(-24 * time.Hour).Format(time.RFC3339Nano),
	})
	allow, reason := svc.Assistant().EvaluateCompletionGate(ctx, *sub)
	if allow || !strings.Contains(reason, "波动") {
		t.Fatalf("expected volatility veto, got allow=%v reason=%s", allow, reason)
	}

	// When volatility clears & cadence expired, verify timeout halves from 7d to 3.5d.
	*clock = now.Add(4 * 24 * time.Hour)
	_ = svc.store.UpsertLifecycleState(ctx, SubscriptionLifecycleState{
		SubscriptionID:  sub.ID,
		PendingSources:  []string{PendingSourceGuard},
		GuardStartedAt:  now.Format(time.RFC3339Nano),
		GuardDeadlineAt: now.Add(84 * time.Hour).Format(time.RFC3339Nano),
	})
	allow, _ = svc.Assistant().EvaluateCompletionGate(ctx, *sub)
	if !allow {
		t.Fatalf("expected guard release after halved 3.5d timeout when cadence expired")
	}

	// Enter wash_pending -> snapshot recorded (180d retention).
	if err := svc.Assistant().OnEnteredWashPending(ctx, sub.ID); err != nil {
		t.Fatalf("OnEnteredWashPending: %v", err)
	}
	_, _ = svc.store.writer.ExecContext(ctx, `UPDATE content_subscriptions SET status = 'completed', enabled = 0 WHERE id = ?`, sub.ID)
	snaps, err := svc.store.ListCompletionSnapshots(ctx, sub.ID, true)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("expected 1 active snapshot, got %d err=%v", len(snaps), err)
	}

	// Advance 13h and add Episode 4 to TMDB -> postcheck must reopen and notify.
	*clock = clock.Add(13 * time.Hour)
	tmdb.mu.Lock()
	tmdb.metadata["tv:3003:1"].Episodes = append(tmdb.metadata["tv:3003:1"].Episodes, TMDBEpisodeInfo{EpisodeNumber: 4, AirDate: "2027-01-10"})
	tmdb.mu.Unlock()

	checked, reopened, _, err := svc.Assistant().RunPostcheck(ctx, cfg, false, sub.ID)
	if err != nil || checked != 1 || reopened != 1 {
		t.Fatalf("postcheck expected checked=1 reopened=1, got checked=%d reopened=%d err=%v", checked, reopened, err)
	}
	got, _ := svc.GetContent(ctx, sub.ID)
	if got.Status != StatusActive || !got.Enabled || got.TotalEpisodes != 4 {
		t.Fatalf("expected reopened active sub with 4 episodes, got %+v", got)
	}
	if len(notices) == 0 {
		t.Fatalf("expected reopen notification")
	}
}

func TestAssistantWashExpiryAndProbeMediaInfoFalse(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc, _, clock := newAssistantTestEnv(t, now)
	ctx := context.Background()
	mustEnableAssistant(t, svc, nil)

	// Movie wash_pending aged 15d (> 14d limit) with currentHeight==0 (probeMediaInfo=false STRM).
	movie, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Old STRM Movie",
		MediaType: "movie",
		TMDBID:    4001,
		Status:    StatusWashPending,
		Enabled:   boolPtr(false),
	})
	if err != nil {
		t.Fatalf("create movie: %v", err)
	}
	_ = svc.store.UpsertLifecycleState(ctx, SubscriptionLifecycleState{
		SubscriptionID: movie.ID,
		WashEnteredAt:  now.Add(-15 * 24 * time.Hour).Format(time.RFC3339Nano),
	})
	tv, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title:     "Recent TV",
		MediaType: "tv",
		TMDBID:    4002,
		Season:    1,
		Status:    StatusWashPending,
		Enabled:   boolPtr(false),
	})
	if err != nil {
		t.Fatalf("create tv: %v", err)
	}
	_ = svc.store.UpsertLifecycleState(ctx, SubscriptionLifecycleState{
		SubscriptionID: tv.ID,
		WashEnteredAt:  now.Add(-5 * 24 * time.Hour).Format(time.RFC3339Nano),
	})

	// Run wash expiry check: movie expires (15d >= 14d), TV stays (5d < 7d).
	if exp, _, _ := svc.Assistant().CheckAndExpireWash(ctx, *movie, false); !exp {
		t.Fatalf("expected movie wash_pending to expire after 15d")
	}
	if exp, _, _ := svc.Assistant().CheckAndExpireWash(ctx, *tv, false); exp {
		t.Fatalf("did not expect tv wash_pending to expire after 5d")
	}
	gotMovie, _ := svc.GetContent(ctx, movie.ID)
	if gotMovie.Status != StatusCompleted {
		t.Fatalf("expected expired movie completed, got %s", gotMovie.Status)
	}

	// Verify episode backfill + full-season hint while keeping height==0 fail-closed.
	inv := &SeasonInventory{Present: []int{1, 2}, Total: 2, Heights: map[int]int{1: 1080, 2: 1080}}
	if err := svc.Assistant().BackfillTVEpisodes(ctx, tv, inv); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	if !svc.Assistant().ShouldPreferFullSeasonWash(ctx, *tv, inv, 1080) {
		t.Fatalf("expected prefer full season when all episodes present and height known")
	}
	if svc.Assistant().ShouldPreferFullSeasonWash(ctx, *tv, inv, 0) {
		t.Fatalf("height==0 (probeMediaInfo=false) must stay fail-closed")
	}
	*clock = now.Add(3 * 24 * time.Hour)
	if exp, _, _ := svc.Assistant().CheckAndExpireWash(ctx, *tv, false); !exp {
		t.Fatalf("expected tv wash_pending to expire after 8d total")
	}
}

func TestAssistantDownloadMonitorProtectionsAndCleanup(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc, _, _ := newAssistantTestEnv(t, now)
	ctx := context.Background()
	cfg := mustEnableAssistant(t, svc, nil)

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "Bad Torrent Show", MediaType: "tv", TMDBID: 5001, Season: 1,
		Status: StatusActive, Enabled: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}

	dl := &fakeAssistantDownloader{
		reachable: map[int64]bool{1: true},
		tasks: []AssistantDownloadTask{
			{ClientID: 1, Hash: "hash_hr", Name: "HR Torrent", State: "stalledDL", Progress: 1, Tags: []string{"H&R"}, AddedAt: now.Add(-20 * time.Hour)},
			{ClientID: 1, Hash: "hash_u115", Name: "Uploading 115", State: "stalledDL", Progress: 2, AddedAt: now.Add(-20 * time.Hour)},
			{ClientID: 1, Hash: "hash_queued", Name: "Queued Grace", State: "queuedDL", IsQueued: true, Progress: 1, AddedAt: now.Add(-15 * time.Hour)},
			{ClientID: 1, Hash: "hash_tracker", Name: "Unregistered", State: "error", Progress: 0, Seeds: 0, AddedAt: now.Add(-1 * time.Hour)},
			{ClientID: 1, Hash: "hash_stalled", Name: "Stalled Bad", State: "stalledDL", Progress: 5, AddedAt: now.Add(-13 * time.Hour)},
		},
		trackerErrors: map[string]string{
			"hash_tracker": "torrent not registered with this tracker",
		},
	}
	pt := &fakeAssistantPTBridge{
		dispatches: []PTActiveDispatch{
			{SubscriptionID: sub.ID, ClientID: 1, InfoHash: "hash_hr", TorrentTitle: "HR Torrent"},
			{SubscriptionID: sub.ID, ClientID: 1, InfoHash: "hash_u115", TorrentTitle: "Uploading 115"},
			{SubscriptionID: sub.ID, ClientID: 1, InfoHash: "hash_queued", TorrentTitle: "Queued Grace"},
			{SubscriptionID: sub.ID, ClientID: 1, InfoHash: "hash_tracker", TorrentTitle: "Unregistered"},
			{SubscriptionID: sub.ID, ClientID: 1, InfoHash: "hash_stalled", TorrentTitle: "Stalled Bad"},
			{SubscriptionID: sub.ID, ClientID: 1, InfoHash: "hash_manual_gone", TorrentTitle: "Manually Deleted"},
		},
	}
	u115 := &fakeUpload115Checker{uploading: map[string]bool{"hash_u115": true}}
	svc.AttachAssistantDeps(AssistantDeps{Downloader: dl, PTBridge: pt, Upload115Checker: u115})

	cleaned, _, err := svc.Assistant().RunDownloadMonitor(ctx, cfg, false, sub.ID)
	if err != nil {
		t.Fatalf("RunDownloadMonitor: %v", err)
	}
	if cleaned != 3 {
		t.Fatalf("expected 3 actions (tracker + stalled + manual delete), got %d deleted=%v replaced=%v", cleaned, dl.deleted, pt.replaced)
	}
	if slices.Contains(dl.deleted, "hash_hr") {
		t.Fatalf("H&R tagged torrent must never be deleted")
	}
	if slices.Contains(dl.deleted, "hash_u115") {
		t.Fatalf("uploading 115 torrent must never be deleted")
	}
	if slices.Contains(dl.deleted, "hash_queued") {
		t.Fatalf("queued torrent within 2x grace window (24h) must not be deleted at 15h")
	}
	if !slices.Contains(dl.deleted, "hash_tracker") || !slices.Contains(dl.deleted, "hash_stalled") {
		t.Fatalf("expected tracker & stalled deletions, got %v", dl.deleted)
	}
	if !slices.Contains(pt.replaced, fmt.Sprintf("%d:hash_manual_gone", sub.ID)) {
		t.Fatalf("expected manual delete dispatch replaced, got %v", pt.replaced)
	}

	// Verify 24h deleted fingerprint blocks re-selection.
	fpHit, _, err := svc.store.IsCandidateFingerprinted(ctx, sub.ID, "hash_tracker", "", "Unregistered", now)
	if err != nil || !fpHit {
		t.Fatalf("expected deleted fingerprint hit for hash_tracker")
	}
}

func TestAssistantRecognitionGuardAndPolicies(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc, _, _ := newAssistantTestEnv(t, now)
	ctx := context.Background()

	mustEnableAssistant(t, svc, func(c *AssistantConfig) {
		c.RecognitionMode = RecognitionModeStrict
		c.RecognitionAllowKeywords = []string{"允许放行词"}
		c.RecognitionBlockKeywords = []string{"枪版"}
		c.RecognitionHardBlockKeywords = []string{"硬阻断"}
	})
	tmdb := &fakeAssistantTMDB{
		metadata: map[string]*TMDBMediaMetadata{
			"tv:6001:1": {MediaType: "tv", TMDBID: 6001, Season: 1, Genres: []int{TMDBGenreAnimationID}},
		},
		recheck: map[string]int64{
			"tv:wrongshow": 9999,
		},
	}
	svc.AttachAssistantDeps(AssistantDeps{TMDB: tmdb})

	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "Attack Anime", MediaType: "tv", TMDBID: 6001, Season: 1, Year: 2025,
		SourceTag: "request", Status: StatusActive, Enabled: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}

	// hard_block overrides allow.
	dec := svc.Assistant().ReviewCandidate(ctx, *sub, RecognitionCandidate{Channel: "cloud", Provider: "hdhive", Title: "Attack Anime 允许放行词 硬阻断"})
	if dec.Allowed || dec.Decision != RecognitionDecisionHardBlock {
		t.Fatalf("expected hard_block to override allow, got %+v", dec)
	}
	// allow overrides regular block.
	dec = svc.Assistant().ReviewCandidate(ctx, *sub, RecognitionCandidate{Channel: "pt", Provider: "pt1", Title: "Attack Anime 允许放行词 枪版"})
	if !dec.Allowed {
		t.Fatalf("expected allow keyword to override block, got %+v", dec)
	}
	// Animation vs Live-Action mismatch.
	dec = svc.Assistant().ReviewCandidate(ctx, *sub, RecognitionCandidate{Channel: "pt", Provider: "pt1", Title: "Attack Anime S01 真人版 1080p"})
	if dec.Allowed || dec.ReasonCode != "format_mismatch" {
		t.Fatalf("expected format_mismatch, got %+v", dec)
	}
	// Bare DB ID policy must be rejected.
	badID := sub.ID
	if _, err := ValidateManagementPolicyRequest(ManagementPolicyRequest{Name: "Bad", SubscriptionID: &badID}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected bare subscription_id policy rejected, got %v", err)
	}
	// Stable identity policy + preview matches runtime 100%.
	season := 1
	exAll := false
	draft := ManagementPolicyRequest{
		Name:            "Exclude Recog",
		MatchTMDBID:     6001,
		MatchMediaType:  "tv",
		MatchSeason:     &season,
		ExcludeAll:      &exAll,
		ExcludedDomains: []string{DomainRecognitionGuard},
	}
	preview, err := svc.Assistant().PreviewManagementPolicies(ctx, ManagementPolicyPreviewRequest{Policy: &draft})
	if err != nil || preview.MatchedTotal != 1 || preview.Items[0].SubscriptionID != sub.ID {
		t.Fatalf("unexpected policy preview: %+v err=%v", preview, err)
	}
	pol, _ := ValidateManagementPolicyRequest(draft)
	if _, err := svc.store.CreateManagementPolicy(ctx, pol); err != nil {
		t.Fatalf("create policy: %v", err)
	}
	dec = svc.Assistant().ReviewCandidate(ctx, *sub, RecognitionCandidate{Channel: "pt", Provider: "pt1", Title: "Attack Anime S01 真人版 1080p"})
	if !dec.Allowed {
		t.Fatalf("expected policy exclusion to bypass recognition guard, got %+v", dec)
	}

	// Verify hhkan helper reuse sanity (no panic / clean interoperability).
	if !resources.HasTVEpisodicSignal("Show S01E01") {
		t.Fatalf("expected resources.HasTVEpisodicSignal to detect S01E01")
	}
}

func TestAssistantFBZEchoAndStartupMigrationSafety(t *testing.T) {
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	svc, _, _ := newAssistantTestEnv(t, now)
	ctx := context.Background()

	// 1. guard_veto prevents migrateCompleteTVActiveToWashPendingTx from hijacking active TV sub.
	sub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "Complete Pending Guard", MediaType: "tv", TMDBID: 7001, Season: 1,
		TotalEpisodes: flexIntPtr(2), DownloadedEpisodes: []int{1}, Status: StatusActive, Enabled: boolPtr(true),
	})
	if err != nil {
		t.Fatalf("create sub: %v", err)
	}
	_, _ = svc.store.writer.ExecContext(ctx, `UPDATE content_subscriptions SET downloaded_episodes_json = '[1,2]' WHERE id = ?`, sub.ID)
	_ = svc.store.UpsertLifecycleState(ctx, SubscriptionLifecycleState{
		SubscriptionID: sub.ID,
		PendingSources: []string{PendingSourceGuard},
	})
	tx, err := svc.store.writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	if err := svc.store.migrateCompleteTVActiveToWashPendingTx(ctx, tx); err != nil {
		t.Fatalf("migration: %v", err)
	}
	_ = tx.Commit()
	got, _ := svc.GetContent(ctx, sub.ID)
	if got.Status != StatusActive {
		t.Fatalf("migration bypassed guard_veto! status=%s", got.Status)
	}

	// 2. FBZ echo of managed_paused=1 must not become external pause.
	fbzSub, err := svc.CreateContent(ctx, ContentUpsertRequest{
		Title: "FBZ Managed Show", MediaType: "tv", TMDBID: 7002, Season: 1,
		SourceTag: "fbz_subscription", Status: StatusPaused, Enabled: boolPtr(false),
	})
	if err != nil {
		t.Fatalf("create fbz sub: %v", err)
	}
	_ = svc.store.UpsertLifecycleState(ctx, SubscriptionLifecycleState{
		SubscriptionID: fbzSub.ID,
		PauseReason:    PauseReasonPreAir,
		ManagedPaused:  true,
	})
	_, resumed, err := svc.updateExistingFBZLink(ctx, *fbzSub, fbzLinkSnapshot{
		FBZSubID: "fbz-1", SubscriptionID: fbzSub.ID, FBZEnabled: false,
	}, "fbz-1", "hdhive", true, "idle", "", now.Format(time.RFC3339Nano))
	if err != nil || resumed {
		t.Fatalf("expected managed_paused FBZ sub not auto-resumed by FBZ echo, resumed=%v err=%v", resumed, err)
	}
	ls, _ := svc.store.GetLifecycleState(ctx, fbzSub.ID)
	if ls == nil || !ls.ManagedPaused || ls.PauseReason != PauseReasonPreAir {
		t.Fatalf("managed_paused state corrupted: %+v", ls)
	}
}
