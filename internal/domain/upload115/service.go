package upload115

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mediahub-go/internal/platform/logx"
)

type liveJobProgress struct {
	jobID          int64
	status         string
	currentFile    string
	completedFiles int
	fileCount      int
	totalBytes     int64
	uploadedBytes  int64
	speedBPS       int64
	uploadMode     string
	lastSampleAt   time.Time
	lastSampleByte int64
}

type standaloneObservation struct {
	sizeBytes int64
	latestMod time.Time
	seenAt    time.Time
	changedAt time.Time
}

// UnifiedRoutingProvider resolves the unified FBZ 115 channel movie/TV directory IDs and names.
type UnifiedRoutingProvider func(ctx context.Context) (movieCID, movieName, tvCID, tvName string, ok bool)

// Service orchestrates local media monitoring, smart classification, pure Go 115 uploads,
// SQLite breakpoint resume, safe qB/local cleanup, and REST APIs.
type Service struct {
	store                  *Store
	proto                  ProtocolClient
	cookieProvider         CookieProvider
	unifiedRoutingProvider UnifiedRoutingProvider
	qb                     QBClient
	logger                 *logx.Logger
	nowFn                  func() time.Time
	retryBackoffBase       time.Duration
	limiter                *TokenBucket
	cfgMu                  sync.Mutex

	runMu       sync.Mutex
	runCancel   context.CancelFunc
	runDone     chan struct{}
	running     atomic.Bool
	workerWake  chan struct{}
	scanRunMu   sync.Mutex
	scanMu      sync.Mutex
	lastScanAt  time.Time
	lastScanErr string

	activeMu      sync.Mutex
	activeCancels map[int64]context.CancelFunc

	liveMu   sync.RWMutex
	liveJobs map[int64]*liveJobProgress

	obsMu   sync.Mutex
	obsSeen map[string]standaloneObservation
}

// Option configures a Service instance.
type Option func(*Service)

func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.store = NewStore(reader, writer, s.nowFn)
	}
}

func WithProtocolClient(client ProtocolClient) Option {
	return func(s *Service) {
		s.proto = client
	}
}

func WithCookieProvider(provider CookieProvider) Option {
	return func(s *Service) {
		s.cookieProvider = provider
	}
}

func WithUnifiedRoutingProvider(fn UnifiedRoutingProvider) Option {
	return func(s *Service) {
		s.unifiedRoutingProvider = fn
	}
}

func WithQBClient(client QBClient) Option {
	return func(s *Service) {
		s.qb = client
	}
}

func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

func WithNowFunc(fn func() time.Time) Option {
	return func(s *Service) {
		if fn != nil {
			s.nowFn = fn
			if s.store != nil {
				s.store.nowFn = fn
			}
		}
	}
}

func WithRetryBackoffBase(d time.Duration) Option {
	return func(s *Service) {
		s.retryBackoffBase = d
	}
}

// NewService constructs a native 115 local upload engine service.
func NewService(opts ...Option) *Service {
	svc := &Service{
		nowFn:            func() time.Time { return time.Now().UTC() },
		retryBackoffBase: 30 * time.Second,
		limiter:          NewTokenBucket(0),
		workerWake:       make(chan struct{}, 1),
		activeCancels:    make(map[int64]context.CancelFunc),
		liveJobs:         make(map[int64]*liveJobProgress),
		obsSeen:          make(map[string]standaloneObservation),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(svc)
		}
	}
	if svc.store != nil {
		svc.store.nowFn = svc.nowFn
	}
	if svc.proto == nil && svc.cookieProvider != nil {
		svc.proto = NewNativeClient(NativeClientOptions{
			CookieProvider: svc.cookieProvider,
			NowFunc:        svc.nowFn,
			Logger:         svc.logger,
		})
	}
	return svc
}

// EnsureSchema initializes the upload115 SQLite schema idempotently.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.EnsureSchema(ctx)
}

// Start launches the background monitor and single-queue worker goroutines.
// When config.enabled is false (the safe default), the monitor remains idle and never touches files.
func (s *Service) Start(ctx context.Context) {
	if s == nil || s.store == nil {
		return
	}
	s.runMu.Lock()
	if s.runCancel != nil {
		s.runMu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.runCancel = cancel
	s.runDone = done
	s.running.Store(true)
	s.runMu.Unlock()

	// Recover any jobs left hashing/uploading from a previous crash so they resume from SQLite checkpoints.
	if recovered, err := s.store.RecoverInterruptedJobs(runCtx); err == nil && recovered > 0 && s.logger != nil {
		s.logger.Info("upload115 recovered interrupted jobs", "count", recovered)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		s.monitorLoop(runCtx)
	}()
	go func() {
		defer wg.Done()
		s.workerLoop(runCtx)
	}()

	go func() {
		wg.Wait()
		s.running.Store(false)
		close(done)
	}()
}

// Stop gracefully terminates the monitor and worker loops and cancels any in-flight upload.
func (s *Service) Stop() {
	if s == nil {
		return
	}
	s.runMu.Lock()
	cancel := s.runCancel
	done := s.runDone
	s.runCancel = nil
	s.runDone = nil
	s.runMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Service) wakeWorker() {
	select {
	case s.workerWake <- struct{}{}:
	default:
	}
}

func (s *Service) monitorLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	var lastPoll time.Time

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			cfg, err := s.store.GetConfig(ctx)
			if err != nil || !cfg.Enabled {
				continue
			}
			interval := time.Duration(cfg.PollIntervalSeconds) * time.Second
			if interval < 5*time.Second {
				interval = 30 * time.Second
			}
			if !lastPoll.IsZero() && now.Sub(lastPoll) < interval {
				continue
			}
			lastPoll = now
			if _, sErr := s.ScanOnce(ctx); sErr != nil && s.logger != nil && ctx.Err() == nil {
				s.logger.Warn("upload115 periodic scan error", "error", redactUploadSecrets(sErr.Error()))
			}
		}
	}
}

func (s *Service) workerLoop(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	var jobWG sync.WaitGroup
	defer jobWG.Wait()

	var inFlight atomic.Int32

	for {
		select {
		case <-ctx.Done():
			return
		case <-s.workerWake:
		case <-ticker.C:
		}

		cfg, err := s.store.GetConfig(ctx)
		if err != nil {
			continue
		}
		s.limiter.SetLimitKBPS(cfg.SpeedLimitKBPS)
		if !cfg.Enabled {
			continue
		}
		maxConc := cfg.MaxConcurrency
		if maxConc < 1 {
			maxConc = 1
		}
		if maxConc > 3 {
			maxConc = 3
		}
		for int(inFlight.Load()) < maxConc {
			if ctx.Err() != nil {
				return
			}
			job, claimErr := s.store.ClaimNextQueuedJob(ctx)
			if claimErr != nil {
				if s.logger != nil && ctx.Err() == nil {
					s.logger.Warn("upload115 worker claim error", "error", redactUploadSecrets(claimErr.Error()))
				}
				break
			}
			if job == nil {
				break
			}
			inFlight.Add(1)
			jobWG.Add(1)
			go func(j *Job) {
				defer func() {
					inFlight.Add(-1)
					s.wakeWorker()
					jobWG.Done()
				}()
				if pErr := s.executeJob(ctx, j); pErr != nil && s.logger != nil && ctx.Err() == nil {
					s.logger.Warn("upload115 worker error", "error", redactUploadSecrets(pErr.Error()))
				}
			}(job)
		}
	}
}

// ---------------- Config & Status APIs ----------------

func isValidUnifiedCID(cid string) bool {
	cid = strings.TrimSpace(cid)
	return cid != "" && cid != "0" && isASCIIDigits(cid)
}

func (s *Service) resolveUnifiedRouting(ctx context.Context) (movieCID, movieName, tvCID, tvName string, ok bool) {
	if s == nil || s.unifiedRoutingProvider == nil {
		return "", "", "", "", false
	}
	mCID, mName, tCID, tName, resolved := s.unifiedRoutingProvider(ctx)
	if !resolved {
		return "", "", "", "", false
	}
	mCID = strings.TrimSpace(mCID)
	if !isValidUnifiedCID(mCID) {
		mCID = ""
	}
	tCID = strings.TrimSpace(tCID)
	if !isValidUnifiedCID(tCID) {
		tCID = ""
	}
	if mCID == "" && tCID == "" {
		return "", "", "", "", false
	}
	return mCID, strings.TrimSpace(mName), tCID, strings.TrimSpace(tName), true
}

func (s *Service) buildConfigView(ctx context.Context, cfg *Config) *ConfigView {
	view := &ConfigView{
		Config:       *cfg,
		Has115Cookie: s.has115Cookie(ctx),
	}
	uMovieCID, uMovieName, uTVCID, uTVName, ok := s.resolveUnifiedRouting(ctx)
	if ok {
		view.UnifiedMovieCID = uMovieCID
		view.UnifiedMovieDirName = uMovieName
		view.UnifiedTVCID = uTVCID
		view.UnifiedTVDirName = uTVName
		movieMatch := uMovieCID == "" || strings.TrimSpace(cfg.MovieTargetCID) == "" || strings.TrimSpace(cfg.MovieTargetCID) == uMovieCID
		tvMatch := uTVCID == "" || strings.TrimSpace(cfg.TVTargetCID) == "" || strings.TrimSpace(cfg.TVTargetCID) == uTVCID
		view.InheritsUnifiedDirs = movieMatch && tvMatch
	}
	return view
}

// SyncInheritedTargetCIDs updates upload115 target CIDs when FBZ unified storage routing
// changes, preserving any explicit custom override CIDs configured by the admin.
func (s *Service) SyncInheritedTargetCIDs(ctx context.Context, movieCID, tvCID string) error {
	if s == nil || s.store == nil {
		return nil
	}
	mCID := strings.TrimSpace(movieCID)
	if !isValidUnifiedCID(mCID) {
		mCID = ""
	}
	tCID := strings.TrimSpace(tvCID)
	if !isValidUnifiedCID(tCID) {
		tCID = ""
	}
	if mCID == "" && tCID == "" {
		return nil
	}

	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	cur, err := s.store.GetConfig(ctx)
	if err != nil {
		return err
	}
	if cur.CustomTargetOverride {
		return nil
	}
	next := *cur
	changed := false
	canInherit := func(currentVal, defaultVal, lastUnified string) bool {
		c := strings.TrimSpace(currentVal)
		return c == "" || cur.UpdatedAt == "" || c == defaultVal || (lastUnified != "" && c == strings.TrimSpace(lastUnified))
	}
	if mCID != "" && canInherit(cur.MovieTargetCID, DefaultMovieTargetCID, cur.LastUnifiedMovieCID) {
		if next.MovieTargetCID != mCID || next.LastUnifiedMovieCID != mCID {
			next.MovieTargetCID = mCID
			next.LastUnifiedMovieCID = mCID
			changed = true
		}
	}
	if tCID != "" && canInherit(cur.TVTargetCID, DefaultTVTargetCID, cur.LastUnifiedTVCID) {
		if next.TVTargetCID != tCID || next.LastUnifiedTVCID != tCID {
			next.TVTargetCID = tCID
			next.LastUnifiedTVCID = tCID
			changed = true
		}
	}
	if !changed {
		return nil
	}
	_, err = s.store.SaveConfig(ctx, next)
	return err
}

func (s *Service) GetConfig(ctx context.Context) (*ConfigView, error) {
	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	return s.buildConfigView(ctx, cfg), nil
}

func (s *Service) UpdateConfig(ctx context.Context, req ConfigUpdateRequest) (*ConfigView, error) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()

	cur, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	next := *cur
	uMovieCID, _, uTVCID, _, hasUnified := s.resolveUnifiedRouting(ctx)
	wantUnified := req.UseUnifiedDirs != nil && *req.UseUnifiedDirs
	explicitCustom := req.UseUnifiedDirs != nil && !*req.UseUnifiedDirs

	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.WatchDir != nil {
		wd := strings.TrimSpace(*req.WatchDir)
		cleaned := filepath.Clean(wd)
		if wd == "" || !filepath.IsAbs(cleaned) || cleaned == "/" {
			return nil, fmt.Errorf("%w: watch_dir must be a non-root absolute path", ErrInvalidArgument)
		}
		next.WatchDir = cleaned
	}
	if wantUnified {
		next.CustomTargetOverride = false
		if uMovieCID != "" {
			next.MovieTargetCID = uMovieCID
			next.LastUnifiedMovieCID = uMovieCID
		}
		if uTVCID != "" {
			next.TVTargetCID = uTVCID
			next.LastUnifiedTVCID = uTVCID
		}
	} else {
		if req.MovieTargetCID != nil {
			cid := strings.TrimSpace(*req.MovieTargetCID)
			if cid == "" && !explicitCustom && uMovieCID != "" {
				next.MovieTargetCID = uMovieCID
				next.LastUnifiedMovieCID = uMovieCID
			} else if !isASCIIDigits(cid) {
				return nil, fmt.Errorf("%w: movie_target_cid must be a non-empty numeric CID", ErrInvalidArgument)
			} else {
				next.MovieTargetCID = cid
			}
		} else if !explicitCustom && !cur.CustomTargetOverride && uMovieCID != "" {
			if cur.MovieTargetCID == "" || cur.UpdatedAt == "" || cur.MovieTargetCID == DefaultMovieTargetCID || (cur.LastUnifiedMovieCID != "" && cur.MovieTargetCID == cur.LastUnifiedMovieCID) {
				next.MovieTargetCID = uMovieCID
				next.LastUnifiedMovieCID = uMovieCID
			}
		}
		if req.TVTargetCID != nil {
			cid := strings.TrimSpace(*req.TVTargetCID)
			if cid == "" && !explicitCustom && uTVCID != "" {
				next.TVTargetCID = uTVCID
				next.LastUnifiedTVCID = uTVCID
			} else if !isASCIIDigits(cid) {
				return nil, fmt.Errorf("%w: tv_target_cid must be a non-empty numeric CID", ErrInvalidArgument)
			} else {
				next.TVTargetCID = cid
			}
		} else if !explicitCustom && !cur.CustomTargetOverride && uTVCID != "" {
			if cur.TVTargetCID == "" || cur.UpdatedAt == "" || cur.TVTargetCID == DefaultTVTargetCID || (cur.LastUnifiedTVCID != "" && cur.TVTargetCID == cur.LastUnifiedTVCID) {
				next.TVTargetCID = uTVCID
				next.LastUnifiedTVCID = uTVCID
			}
		}
		if explicitCustom {
			next.CustomTargetOverride = true
		} else if req.MovieTargetCID != nil || req.TVTargetCID != nil {
			matchesUnified := hasUnified &&
				(uMovieCID == "" || next.MovieTargetCID == uMovieCID) &&
				(uTVCID == "" || next.TVTargetCID == uTVCID)
			next.CustomTargetOverride = !matchesUnified
			if matchesUnified {
				if uMovieCID != "" {
					next.LastUnifiedMovieCID = uMovieCID
				}
				if uTVCID != "" {
					next.LastUnifiedTVCID = uTVCID
				}
			}
		}
	}
	if req.MaxConcurrency != nil {
		if *req.MaxConcurrency < 1 || *req.MaxConcurrency > 3 {
			return nil, fmt.Errorf("%w: max_concurrency must be between 1 and 3", ErrInvalidArgument)
		}
		next.MaxConcurrency = *req.MaxConcurrency
	}
	if req.UploadDelaySeconds != nil {
		if *req.UploadDelaySeconds < 0 || *req.UploadDelaySeconds > 300 {
			return nil, fmt.Errorf("%w: upload_delay_seconds must be between 0 and 300", ErrInvalidArgument)
		}
		next.UploadDelaySeconds = *req.UploadDelaySeconds
	}
	if req.SpeedLimitKBPS != nil {
		if *req.SpeedLimitKBPS < 0 {
			return nil, fmt.Errorf("%w: speed_limit_kbps cannot be negative", ErrInvalidArgument)
		}
		next.SpeedLimitKBPS = *req.SpeedLimitKBPS
	}
	if req.ScanStandaloneFiles != nil {
		next.ScanStandaloneFiles = *req.ScanStandaloneFiles
	}
	if req.SettleSeconds != nil {
		if *req.SettleSeconds < 0 || *req.SettleSeconds > 3600 {
			return nil, fmt.Errorf("%w: settle_seconds must be between 0 and 3600", ErrInvalidArgument)
		}
		next.SettleSeconds = *req.SettleSeconds
	}
	if req.DeleteTorrentAfterUpload != nil {
		next.DeleteTorrentAfterUpload = *req.DeleteTorrentAfterUpload
	}
	if req.DeleteLocalAfterUpload != nil {
		next.DeleteLocalAfterUpload = *req.DeleteLocalAfterUpload
	}
	if req.MaxRetries != nil {
		if *req.MaxRetries < 0 || *req.MaxRetries > 10 {
			return nil, fmt.Errorf("%w: max_retries must be between 0 and 10", ErrInvalidArgument)
		}
		next.MaxRetries = *req.MaxRetries
	}
	if req.PollIntervalSeconds != nil {
		if *req.PollIntervalSeconds < 5 || *req.PollIntervalSeconds > 3600 {
			return nil, fmt.Errorf("%w: poll_interval_seconds must be between 5 and 3600", ErrInvalidArgument)
		}
		next.PollIntervalSeconds = *req.PollIntervalSeconds
	}

	saved, err := s.store.SaveConfig(ctx, next)
	if err != nil {
		return nil, err
	}
	s.limiter.SetLimitKBPS(saved.SpeedLimitKBPS)
	if saved.Enabled {
		s.wakeWorker()
	}
	return s.buildConfigView(ctx, saved), nil
}

func (s *Service) has115Cookie(ctx context.Context) bool {
	return s != nil && s.proto != nil && s.proto.HasCookie(ctx)
}

func (s *Service) GetStatus(ctx context.Context) (*StatusResponse, error) {
	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	activeSummary, err := s.GetActiveSummary(ctx)
	if err != nil {
		return nil, err
	}
	total, completed, failed, _, err := s.store.JobCounts(ctx)
	if err != nil {
		return nil, err
	}

	watchExists := false
	if fi, sErr := os.Stat(cfg.WatchDir); sErr == nil && fi.IsDir() {
		watchExists = true
	}

	s.scanMu.Lock()
	lastScanAt := ""
	if !s.lastScanAt.IsZero() {
		lastScanAt = s.lastScanAt.UTC().Format(time.RFC3339)
	}
	lastScanErr := s.lastScanErr
	s.scanMu.Unlock()

	return &StatusResponse{
		Enabled:        cfg.Enabled,
		Running:        s.running.Load(),
		Has115Cookie:   s.has115Cookie(ctx),
		WatchDir:       cfg.WatchDir,
		WatchDirExists: watchExists,
		LastScanAt:     lastScanAt,
		LastScanError:  lastScanErr,
		TotalJobs:      total,
		CompletedJobs:  completed,
		FailedJobs:     failed,
		ActiveSummary:  activeSummary,
	}, nil
}

func (s *Service) GetActiveSummary(ctx context.Context) (ActiveSummary, error) {
	summary := ActiveSummary{
		ActiveJobs: make([]DispatchUploadJobSummary, 0),
	}
	active, queuedCount, err := s.store.ListActiveJobs(ctx)
	if err != nil {
		return summary, err
	}
	summary.QueuedCount = queuedCount
	for i := range active {
		s.applyLiveOverlay(&active[i])
		item := active[i].ToSummary()
		summary.ActiveJobs = append(summary.ActiveJobs, item)
		summary.TotalBytes += item.TotalBytes
		summary.UploadedBytes += item.UploadedBytes
		summary.SpeedBPS += item.SpeedBPS
		summary.FileCount += item.FileCount
		summary.CompletedFiles += item.CompletedFiles
	}
	summary.ActiveCount = len(summary.ActiveJobs)
	if summary.ActiveCount > 0 {
		summary.ProgressPercent = ComputeProgressPercent(StatusUploading, summary.UploadedBytes, summary.TotalBytes, summary.CompletedFiles, summary.FileCount)
		summary.ETASeconds = ComputeETASeconds(StatusUploading, summary.UploadedBytes, summary.TotalBytes, summary.SpeedBPS)
	}
	return summary, nil
}

func (s *Service) ListHistory(ctx context.Context, f HistoryFilter) (*HistoryResponse, error) {
	if f.Limit <= 0 {
		f.Limit = 30
	}
	if f.Limit > 200 {
		f.Limit = 200
	}
	if f.Offset < 0 {
		f.Offset = 0
	}
	if st := strings.TrimSpace(f.Status); st != "" {
		switch st {
		case StatusQueued, StatusHashing, StatusUploading, StatusCompleted, StatusFailed, StatusSkipped:
			f.Status = st
		default:
			return nil, fmt.Errorf("%w: invalid status filter %q", ErrInvalidArgument, st)
		}
	}

	items, total, err := s.store.ListHistory(ctx, f)
	if err != nil {
		return nil, err
	}
	for i := range items {
		s.applyLiveOverlay(&items[i])
	}
	activeSummary, err := s.GetActiveSummary(ctx)
	if err != nil {
		return nil, err
	}
	return &HistoryResponse{
		Items:         items,
		Total:         total,
		Limit:         f.Limit,
		Offset:        f.Offset,
		ActiveSummary: activeSummary,
	}, nil
}

// BatchLatestSummaryByInfoHashes performs ONE batch query for pt_dispatch_history enrichment
// and overlays real-time progress for active jobs.
func (s *Service) BatchLatestSummaryByInfoHashes(ctx context.Context, hashes []string) (map[string]DispatchUploadJobSummary, error) {
	out := make(map[string]DispatchUploadJobSummary)
	if s == nil || s.store == nil || len(hashes) == 0 {
		return out, nil
	}
	jobs, err := s.store.BatchLatestByInfoHashes(ctx, hashes)
	if err != nil {
		return nil, err
	}
	for k, j := range jobs {
		s.applyLiveOverlay(&j)
		out[k] = j.ToSummary()
	}
	return out, nil
}

// GetDashboardSummary returns compact active + recent upload summary for /api/dashboard/downloads.
func (s *Service) GetDashboardSummary(ctx context.Context, recentLimit int) (*DashboardSummary, error) {
	if s == nil || s.store == nil {
		return nil, nil
	}
	if recentLimit <= 0 {
		recentLimit = 5
	}
	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	activeSummary, err := s.GetActiveSummary(ctx)
	if err != nil {
		return nil, err
	}
	recent, _, err := s.store.ListHistory(ctx, HistoryFilter{Limit: recentLimit, Offset: 0})
	if err != nil {
		return nil, err
	}
	for i := range recent {
		s.applyLiveOverlay(&recent[i])
	}
	total, _, _, recent24h, err := s.store.JobCounts(ctx)
	if err != nil {
		return nil, err
	}
	return &DashboardSummary{
		Enabled:     cfg.Enabled,
		ActiveCount: activeSummary.ActiveCount,
		QueuedCount: activeSummary.QueuedCount,
		SpeedBPS:    activeSummary.SpeedBPS,
		Total:       total,
		Recent24h:   recent24h,
		ActiveJobs:  activeSummary.ActiveJobs,
		RecentJobs:  recent,
	}, nil
}

// ---------------- Retry & Cancel ----------------

func (s *Service) RetryJob(ctx context.Context, id int64) (*Job, error) {
	job, err := s.store.ResetJobForRetry(ctx, id)
	if err != nil {
		return nil, err
	}
	s.wakeWorker()
	return job, nil
}

func (s *Service) CancelJob(ctx context.Context, id int64) (*Job, error) {
	job, err := s.store.MarkJobCancelled(ctx, id, "cancelled by admin")
	if err != nil {
		return nil, err
	}
	s.activeMu.Lock()
	cancelFn, isRunning := s.activeCancels[id]
	s.activeMu.Unlock()
	if isRunning && cancelFn != nil {
		cancelFn()
	}
	s.clearLiveProgress(id)
	return job, nil
}

// ---------------- Scanner (Primary qB + Secondary Standalone) ----------------

// ScanOnce runs one full discovery scan across completed qB torrents and (optionally) settled standalone files.
func (s *Service) ScanOnce(ctx context.Context) (*ScanResult, error) {
	s.scanRunMu.Lock()
	defer s.scanRunMu.Unlock()

	cfg, err := s.store.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	res := &ScanResult{}
	activeQBPaths := make(map[string]struct{})
	var scanErrs []string
	qbListFailed := false

	// 1. Primary Monitor: qBittorrent completed tasks inside watch_dir.
	if s.qb != nil {
		torrents, qErr := s.qb.ListTorrents(ctx)
		if qErr != nil {
			qbListFailed = true
			scanErrs = append(scanErrs, redactUploadSecrets(qErr.Error()))
		} else {
			for _, t := range torrents {
				localPath := ResolveQBTorrentLocalPath(t)
				if !IsPathInsideWatchDirOrRoot(cfg.WatchDir, t.SavePath) && !IsPathInsideWatchDirOrRoot(cfg.WatchDir, localPath) {
					continue
				}
				if localPath != "" {
					if abs, aErr := filepath.Abs(filepath.Clean(localPath)); aErr == nil {
						activeQBPaths[abs] = struct{}{}
						if resolved, rErr := resolveExistingPath(abs); rErr == nil {
							activeQBPaths[resolved] = struct{}{}
						}
					}
				}
				if !IsQBTorrentCompleted(t) {
					res.SkippedActive++
					continue
				}
				res.ScannedQB++
				enqueued, eErr := s.tryEnqueueCandidate(ctx, cfg, SourceQB, "qb:"+strings.ToLower(strings.TrimSpace(t.Hash)), t.Hash, &t.ClientID, t.Name, localPath)
				if eErr != nil {
					if s.logger != nil {
						s.logger.Warn("upload115 skip qb candidate", "title", t.Name, "error", redactUploadSecrets(eErr.Error()))
					}
					continue
				}
				if enqueued {
					res.EnqueuedQB++
				}
			}
		}
	}

	// 2. Secondary Monitor: Settled standalone local files/dirs inside watch_dir.
	if cfg.ScanStandaloneFiles && !qbListFailed {
		s.scanStandaloneDir(ctx, cfg, activeQBPaths, res)
	}

	s.scanMu.Lock()
	s.lastScanAt = s.nowFn().UTC()
	s.lastScanErr = strings.Join(scanErrs, "; ")
	s.scanMu.Unlock()

	if res.EnqueuedQB > 0 || res.EnqueuedStandalone > 0 {
		s.wakeWorker()
	}
	if len(scanErrs) > 0 {
		res.Message = strings.Join(scanErrs, "; ")
	}
	return res, nil
}

func (s *Service) scanStandaloneDir(ctx context.Context, cfg *Config, activeQBPaths map[string]struct{}, res *ScanResult) {
	entries, err := os.ReadDir(cfg.WatchDir)
	if err != nil {
		return
	}
	now := s.nowFn().UTC()
	settleDur := time.Duration(cfg.SettleSeconds) * time.Second
	seenPaths := make(map[string]struct{}, len(entries))

	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || isJunkDirName(name) || hasIncompleteMarker(name) {
			continue
		}
		fullPath := filepath.Join(cfg.WatchDir, name)
		realTarget, relPath, vErr := ValidatePathInsideWatchDir(cfg.WatchDir, fullPath)
		if vErr != nil {
			continue
		}
		seenPaths[realTarget] = struct{}{}
		if isCoveredByQB(realTarget, activeQBPaths) {
			res.SkippedActive++
			continue
		}
		res.ScannedStandalone++

		// Check size & mtime stability across settle_seconds.
		totalSize, latestMod, hasIncomplete, statErr := inspectStability(realTarget)
		if statErr != nil || hasIncomplete || totalSize <= 0 {
			res.SkippedUnsettled++
			continue
		}
		if !s.isSettled(realTarget, totalSize, latestMod, now, settleDur) {
			res.SkippedUnsettled++
			continue
		}

		sourceKey := "path:" + filepath.ToSlash(relPath)
		enqueued, eErr := s.tryEnqueueCandidate(ctx, cfg, SourceStandalone, sourceKey, "", nil, name, realTarget)
		if eErr != nil {
			continue
		}
		if enqueued {
			res.EnqueuedStandalone++
		}
	}

	s.obsMu.Lock()
	for p := range s.obsSeen {
		if _, ok := seenPaths[p]; !ok {
			delete(s.obsSeen, p)
		}
	}
	s.obsMu.Unlock()
}

func isCoveredByQB(realTarget string, activeQBPaths map[string]struct{}) bool {
	if len(activeQBPaths) == 0 {
		return false
	}
	cleanTarget := filepath.Clean(realTarget)
	for qbPath := range activeQBPaths {
		cleanQB := filepath.Clean(qbPath)
		if cleanTarget == cleanQB {
			return true
		}
		if rel, err := filepath.Rel(cleanQB, cleanTarget); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
		if rel, err := filepath.Rel(cleanTarget, cleanQB); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func inspectStability(root string) (totalSize int64, latestMod time.Time, hasIncomplete bool, err error) {
	info, err := os.Stat(root)
	if err != nil {
		return 0, time.Time{}, false, err
	}
	if !info.IsDir() {
		if hasIncompleteMarker(root) || hasIncompleteCompanion(root) {
			return 0, info.ModTime(), true, nil
		}
		return info.Size(), info.ModTime(), false, nil
	}
	latestMod = info.ModTime()
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if hasIncompleteMarker(p) {
			hasIncomplete = true
			return nil
		}
		fi, fErr := d.Info()
		if fErr != nil {
			return nil
		}
		if fi.ModTime().After(latestMod) {
			latestMod = fi.ModTime()
		}
		if !d.IsDir() {
			totalSize += fi.Size()
		}
		return nil
	})
	return totalSize, latestMod, hasIncomplete, err
}

func (s *Service) isSettled(path string, totalSize int64, latestMod, now time.Time, settleDur time.Duration) bool {
	s.obsMu.Lock()
	defer s.obsMu.Unlock()

	if prev, ok := s.obsSeen[path]; ok {
		if prev.sizeBytes != totalSize || !prev.latestMod.Equal(latestMod) {
			// File is still being written to; reset stability clock.
			s.obsSeen[path] = standaloneObservation{
				sizeBytes: totalSize,
				latestMod: latestMod,
				seenAt:    now,
				changedAt: now,
			}
			return false
		}
		if settleDur <= 0 {
			return true
		}
		// Must be untouched for >= settleDur since both latestMod and last observed change.
		return now.Sub(latestMod) >= settleDur && now.Sub(prev.changedAt) >= settleDur
	}

	s.obsSeen[path] = standaloneObservation{
		sizeBytes: totalSize,
		latestMod: latestMod,
		seenAt:    now,
		changedAt: latestMod,
	}
	if settleDur <= 0 {
		return true
	}
	return now.Sub(latestMod) >= settleDur
}

func (s *Service) tryEnqueueCandidate(
	ctx context.Context,
	cfg *Config,
	sourceType, sourceKey, infoHash string,
	qbClientID *int64,
	title, localPath string,
) (bool, error) {
	realTarget, _, err := ValidatePathInsideWatchDir(cfg.WatchDir, localPath)
	if err != nil {
		return false, err
	}
	if existing, err := s.store.FindExistingBySourceKey(ctx, sourceKey); err == nil && existing != nil {
		if sourceType == SourceStandalone && existing.Status == StatusCompleted && existing.LocalDeleted {
			// Previous standalone file at this path was uploaded and deleted locally; allow re-enqueuing a new file.
		} else {
			switch existing.Status {
			case StatusQueued, StatusHashing, StatusUploading, StatusCompleted, StatusFailed:
				return false, nil
			}
		}
	}

	files, totalBytes, incomplete, isBDMV, err := ScanLocalCandidate(cfg.WatchDir, realTarget)
	if err != nil || incomplete || len(files) == 0 {
		return false, err
	}

	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = filepath.Base(realTarget)
	}
	mediaType := ClassifyMediaType(ctx, s.store.reader, infoHash, cleanTitle, files, isBDMV)
	targetCID := cfg.MovieTargetCID
	targetBase := DefaultMovieTargetPathBase
	if mediaType == "tv" {
		targetCID = cfg.TVTargetCID
		targetBase = DefaultTVTargetPathBase
	}
	releaseDir := releaseFolderName(cleanTitle, realTarget)
	targetPath := targetBase + "/" + releaseDir

	job, err := s.store.CreateJob(ctx, Job{
		SourceType: sourceType,
		SourceKey:  sourceKey,
		InfoHash:   strings.ToLower(strings.TrimSpace(infoHash)),
		QBClientID: qbClientID,
		Title:      cleanTitle,
		LocalPath:  realTarget,
		MediaType:  mediaType,
		TargetCID:  targetCID,
		TargetPath: targetPath,
		FileCount:  len(files),
		TotalBytes: totalBytes,
		Status:     StatusQueued,
	})
	if err != nil {
		return false, err
	}
	if _, err := s.store.UpsertJobFiles(ctx, job.ID, files); err != nil {
		return false, err
	}
	return true, nil
}

func releaseFolderName(title, localPath string) string {
	info, err := os.Stat(localPath)
	if err == nil && info.IsDir() {
		return sanitize115DirName(filepath.Base(localPath))
	}
	base := strings.TrimSpace(title)
	if base == "" {
		base = filepath.Base(localPath)
	}
	ext := strings.ToLower(filepath.Ext(base))
	if isVideoExt(ext) || isSubtitleExt(ext) {
		base = strings.TrimSuffix(base, filepath.Ext(base))
	}
	return sanitize115DirName(base)
}

func sanitize115DirName(name string) string {
	s := strings.TrimSpace(name)
	s = strings.NewReplacer("/", "_", "\\", "_", "\x00", "").Replace(s)
	if s == "" || s == "." || s == ".." {
		return "media"
	}
	return s
}

// ---------------- Job Execution Engine ----------------

// ProcessNextQueuedJob claims and executes the next eligible queued upload job synchronously.
// Returns (true, nil/err) if a job was claimed and processed, or (false, nil) if the queue is empty.
func (s *Service) ProcessNextQueuedJob(ctx context.Context) (bool, error) {
	if s == nil || s.store == nil {
		return false, nil
	}
	job, err := s.store.ClaimNextQueuedJob(ctx)
	if err != nil || job == nil {
		return false, err
	}
	if err := s.executeJob(ctx, job); err != nil {
		return true, err
	}
	return true, nil
}

func (s *Service) executeJob(parentCtx context.Context, job *Job) error {
	jobCtx, cancel := context.WithCancel(parentCtx)
	s.activeMu.Lock()
	s.activeCancels[job.ID] = cancel
	s.activeMu.Unlock()
	defer func() {
		cancel()
		s.activeMu.Lock()
		delete(s.activeCancels, job.ID)
		s.activeMu.Unlock()
		s.clearLiveProgress(job.ID)
	}()

	if isCancelledInDB(parentCtx, s.store, job.ID) {
		return ErrCancelled
	}

	startTime := s.nowFn().UTC()
	cfg, err := s.store.GetConfig(jobCtx)
	if err != nil {
		return s.handleJobFailure(parentCtx, job, cfg, startTime, err)
	}
	s.limiter.SetLimitKBPS(cfg.SpeedLimitKBPS)

	if s.proto == nil || !s.proto.HasCookie(jobCtx) {
		return s.handleJobFailure(parentCtx, job, cfg, startTime, ErrNotConfigured)
	}

	// Validate path containment before touching anything on disk.
	realTarget, _, err := ValidatePathInsideWatchDir(cfg.WatchDir, job.LocalPath)
	if err != nil {
		return s.handleJobFailure(parentCtx, job, cfg, startTime, err)
	}
	job.LocalPath = realTarget

	// Refresh or load persisted job_files (preserving completed files & OSS multipart checkpoints!).
	jobFiles, err := s.store.ListJobFiles(jobCtx, job.ID)
	if err != nil {
		return s.handleJobFailure(parentCtx, job, cfg, startTime, err)
	}
	if len(jobFiles) == 0 {
		scanned, totalBytes, incomplete, _, sErr := ScanLocalCandidate(cfg.WatchDir, realTarget)
		if sErr != nil {
			return s.handleJobFailure(parentCtx, job, cfg, startTime, sErr)
		}
		if incomplete {
			return s.handleJobFailure(parentCtx, job, cfg, startTime, errors.New("directory contains incomplete download markers"))
		}
		if len(scanned) == 0 {
			job.Status = StatusSkipped
			job.FinishedAt = s.nowFn().UTC().Format(SQLiteTimeLayout)
			job.ErrorMessage = "no uploadable media or subtitle files found"
			_ = s.store.UpdateJob(parentCtx, job)
			return nil
		}
		job.FileCount = len(scanned)
		job.TotalBytes = totalBytes
		jobFiles, err = s.store.UpsertJobFiles(jobCtx, job.ID, scanned)
		if err != nil {
			return s.handleJobFailure(parentCtx, job, cfg, startTime, err)
		}
	}

	// Recompute baseline counts from persisted files (critical for accurate resume progress).
	var totalBytes, completedBytes int64
	completedCount := 0
	for _, f := range jobFiles {
		totalBytes += f.SizeBytes
		if f.Status == StatusCompleted && (f.RemoteFileID != "" || f.RemotePickCode != "") {
			completedCount++
			completedBytes += f.SizeBytes
		}
	}
	job.FileCount = len(jobFiles)
	job.TotalBytes = totalBytes
	job.CompletedFiles = completedCount
	job.UploadedBytes = completedBytes
	_ = s.store.UpdateJob(jobCtx, job)
	s.setLiveProgress(job)

	// Ensure release root directory on 115: /115转存/{电影,剧集}/<release-dir>
	releaseDir := releaseFolderName(job.Title, job.LocalPath)
	releaseCID, err := s.proto.EnsureDir(jobCtx, job.TargetCID, releaseDir)
	if err != nil {
		return s.handleJobFailure(parentCtx, job, cfg, startTime, fmt.Errorf("ensure release dir %q: %w", releaseDir, err))
	}

	var sts *OSSToken
	var uploadInfo *UploadInfo

	for i := range jobFiles {
		if err := jobCtx.Err(); err != nil {
			if isCancelledInDB(parentCtx, s.store, job.ID) {
				return ErrCancelled
			}
			return s.handleJobFailure(parentCtx, job, cfg, startTime, err)
		}

		jf := &jobFiles[i]
		if jf.Status == StatusCompleted && (jf.RemoteFileID != "" || jf.RemotePickCode != "") {
			continue
		}

		fileBaseUploaded := completedBytes
		if err := s.uploadOneFile(jobCtx, cfg, job, jf, releaseCID, &uploadInfo, &sts, fileBaseUploaded); err != nil {
			jf.Status = StatusFailed
			jf.ErrorMessage = redactUploadSecrets(err.Error())
			_ = s.store.UpdateJobFile(parentCtx, jf)
			if isCancelledInDB(parentCtx, s.store, job.ID) {
				return ErrCancelled
			}
			return s.handleJobFailure(parentCtx, job, cfg, startTime, fmt.Errorf("file %s: %w", jf.RelPath, err))
		}

		completedCount++
		completedBytes += jf.SizeBytes
		job.CompletedFiles = completedCount
		job.UploadedBytes = completedBytes
		_ = s.store.UpdateJob(jobCtx, job)
		s.updateLiveTotals(job.ID, completedCount, completedBytes, 0)

		// Inter-file anti-risk pacing delay (skip after last file).
		if cfg.UploadDelaySeconds > 0 && i < len(jobFiles)-1 {
			timer := time.NewTimer(time.Duration(cfg.UploadDelaySeconds) * time.Second)
			select {
			case <-jobCtx.Done():
				timer.Stop()
				if isCancelledInDB(parentCtx, s.store, job.ID) {
					return ErrCancelled
				}
				return s.handleJobFailure(parentCtx, job, cfg, startTime, jobCtx.Err())
			case <-timer.C:
			}
		}
	}

	// STRICT VERIFICATION GATE: Reload all job files from SQLite and verify every single one is 115-confirmed.
	finalFiles, err := s.store.ListJobFiles(jobCtx, job.ID)
	if err != nil {
		return s.handleJobFailure(parentCtx, job, cfg, startTime, err)
	}
	if len(finalFiles) == 0 {
		return s.handleJobFailure(parentCtx, job, cfg, startTime, errors.New("no files verified in job"))
	}
	rapidCount := 0
	ossCount := 0
	for _, f := range finalFiles {
		if f.Status != StatusCompleted || (f.RemoteFileID == "" && f.RemotePickCode == "") {
			return s.handleJobFailure(parentCtx, job, cfg, startTime, fmt.Errorf("file %s lacks 115 upload confirmation", f.RelPath))
		}
		if f.UploadMode == ModeRapid {
			rapidCount++
		} else {
			ossCount++
		}
	}
	switch {
	case rapidCount > 0 && ossCount == 0:
		job.UploadMode = ModeRapid
	case rapidCount == 0 && ossCount > 0:
		job.UploadMode = ModeMultipart
	default:
		job.UploadMode = ModeMixed
	}

	// Post-upload cleanup: ONLY after 100% of files are confirmed on 115.
	if jobCtx.Err() != nil || isCancelledInDB(parentCtx, s.store, job.ID) {
		return ErrCancelled
	}
	qbDeleteOK := true
	if job.SourceType == SourceQB && cfg.DeleteTorrentAfterUpload && s.qb != nil && strings.TrimSpace(job.InfoHash) != "" {
		if dErr := s.qb.DeleteTorrent(jobCtx, job.QBClientID, job.InfoHash, false); dErr != nil {
			qbDeleteOK = false
			if s.logger != nil {
				s.logger.Warn("upload115 qb torrent delete failed after upload", "job_id", job.ID, "error", redactUploadSecrets(dErr.Error()))
			}
		} else {
			job.TorrentDeleted = true
		}
	}

	if jobCtx.Err() != nil || isCancelledInDB(parentCtx, s.store, job.ID) {
		return ErrCancelled
	}
	if cfg.DeleteLocalAfterUpload && qbDeleteOK {
		if lErr := SafeDeleteInsideWatchDir(cfg.WatchDir, job.LocalPath); lErr != nil {
			if s.logger != nil {
				s.logger.Warn("upload115 safe local delete failed after upload", "job_id", job.ID, "error", redactUploadSecrets(lErr.Error()))
			}
		} else {
			job.LocalDeleted = true
		}
	}

	now := s.nowFn().UTC()
	job.Status = StatusCompleted
	job.CompletedFiles = len(finalFiles)
	job.UploadedBytes = job.TotalBytes
	job.SpeedBPS = 0
	job.CurrentFile = ""
	job.ErrorMessage = ""
	job.NextRetryAt = ""
	job.FinishedAt = now.Format(SQLiteTimeLayout)
	job.DurationMS = now.Sub(startTime).Milliseconds()
	if job.DurationMS < 0 {
		job.DurationMS = 0
	}
	return s.store.UpdateJob(parentCtx, job)
}

func (s *Service) uploadOneFile(
	ctx context.Context,
	cfg *Config,
	job *Job,
	jf *JobFile,
	releaseCID string,
	uploadInfo **UploadInfo,
	sts **OSSToken,
	jobBytesBeforeFile int64,
) error {
	// 1. Hashing phase (single streaming pass).
	job.Status = StatusHashing
	job.CurrentFile = jf.RelPath
	job.SpeedBPS = 0
	_ = s.store.UpdateJob(ctx, job)
	s.setLiveState(job.ID, StatusHashing, jf.RelPath)

	if jf.PreSHA1 == "" || jf.FullSHA1 == "" {
		jf.Status = StatusHashing
		_ = s.store.UpdateJobFile(ctx, jf)
		digest, err := ComputeFileDigest(ctx, jf.LocalPath)
		if err != nil {
			return err
		}
		jf.SizeBytes = digest.Size
		jf.PreSHA1 = digest.PreID
		jf.FullSHA1 = digest.FileID
		_ = s.store.UpdateJobFile(ctx, jf)
	}

	// 2. Ensure nested subdirectory structure under releaseCID (preserves BDMV/STREAM, Subs, etc.).
	targetCID := jf.TargetCID
	if targetCID == "" {
		cid, err := s.ensureNestedDirs(ctx, releaseCID, jf.RelPath)
		if err != nil {
			return err
		}
		targetCID = cid
		jf.TargetCID = cid
		_ = s.store.UpdateJobFile(ctx, jf)
	}

	// 3. Check if we have a resumable OSS multipart session persisted in SQLite!
	if jf.OSSUploadID != "" && jf.OSSBucket != "" && jf.OSSObject != "" && jf.PartSize > 0 {
		resumedInit := &InitUploadResult{
			Status: 1,
			Bucket: jf.OSSBucket,
			Object: jf.OSSObject,
			Callback: OSSCallbackParams{
				Callback:    jf.OSSCallback,
				CallbackVar: jf.OSSCallbackVar,
			},
		}
		confirm, resumeErr := s.uploadMultipartWithResume(ctx, job, jf, resumedInit, sts, jobBytesBeforeFile)
		if resumeErr == nil {
			jf.UploadMode = ModeMultipart
			jf.UploadedBytes = jf.SizeBytes
			jf.RemoteFileID = confirm.FileID
			jf.RemotePickCode = confirm.PickCode
			jf.Status = StatusCompleted
			jf.ErrorMessage = ""
			return s.store.UpdateJobFile(ctx, jf)
		}
		// If the old OSS uploadId expired (404 / NoSuchUpload), clear checkpoint and fall back to fresh initupload.
		if isOSSUploadExpiredErr(resumeErr) {
			_ = s.store.ClearFileParts(ctx, jf.ID)
			jf.OSSUploadID = ""
			jf.OSSBucket = ""
			jf.OSSObject = ""
			jf.PartSize = 0
			_ = s.store.UpdateJobFile(ctx, jf)
		} else {
			return resumeErr
		}
	}

	// 4. Fresh InitUpload (prioritizes rapid upload / status=2 and handles sign_check / status=7).
	if *uploadInfo == nil {
		info, err := s.proto.GetUploadInfo(ctx)
		if err != nil {
			return err
		}
		*uploadInfo = info
	}
	if !(*uploadInfo).UploadAllowed {
		return errors.New("115 account upload is not allowed (upload_allowed=false)")
	}
	if (*uploadInfo).SizeLimit > 0 && jf.SizeBytes > (*uploadInfo).SizeLimit {
		return fmt.Errorf("file size %d exceeds 115 upload size limit %d", jf.SizeBytes, (*uploadInfo).SizeLimit)
	}
	initRes, err := s.proto.InitUpload(ctx, *uploadInfo, InitUploadRequest{
		ParentCID: targetCID,
		FileName:  jf.FileName,
		FileSize:  jf.SizeBytes,
		PreID:     jf.PreSHA1,
		FileID:    jf.FullSHA1,
		FilePath:  jf.LocalPath,
	})
	if err != nil {
		return err
	}

	// 4a. Rapid Upload Hit (status == 2): 0 bytes uploaded!
	if initRes.Status == 2 {
		jf.UploadMode = ModeRapid
		jf.UploadedBytes = jf.SizeBytes
		jf.RemoteFileID = initRes.FileID
		jf.RemotePickCode = initRes.PickCode
		if jf.RemoteFileID == "" && jf.RemotePickCode == "" {
			jf.RemoteFileID = "rapid:" + jf.FullSHA1
		}
		jf.Status = StatusCompleted
		jf.ErrorMessage = ""
		return s.store.UpdateJobFile(ctx, jf)
	}

	// 4b. Standard OSS Upload (status == 1).
	job.Status = StatusUploading
	job.CurrentFile = jf.RelPath
	_ = s.store.UpdateJob(ctx, job)
	s.setLiveState(job.ID, StatusUploading, jf.RelPath)

	if err := s.ensureFreshSTS(ctx, sts); err != nil {
		return err
	}

	// Small file -> single OSS PUT.
	if jf.SizeBytes <= s.proto.MultipartThreshold() {
		jf.Status = StatusUploading
		jf.UploadMode = ModeSingle
		jf.OSSBucket = initRes.Bucket
		jf.OSSObject = initRes.Object
		_ = s.store.UpdateJobFile(ctx, jf)

		var sent int64
		confirm, err := s.proto.UploadOSSSingle(ctx, initRes, *sts, jf.LocalPath, jf.SizeBytes, s.limiter, func(delta int64) {
			sent += delta
			s.recordLiveBytes(job.ID, jobBytesBeforeFile+sent)
		})
		if err != nil {
			return err
		}
		jf.UploadedBytes = jf.SizeBytes
		jf.RemoteFileID = confirm.FileID
		jf.RemotePickCode = confirm.PickCode
		jf.Status = StatusCompleted
		jf.ErrorMessage = ""
		return s.store.UpdateJobFile(ctx, jf)
	}

	// Large file -> OSS Multipart Upload with SQLite breakpoint persistence.
	partSize := s.proto.PartSizeFor(jf.SizeBytes)
	uploadID, err := s.proto.InitiateOSSMultipart(ctx, initRes, *sts)
	if err != nil {
		return err
	}
	jf.Status = StatusUploading
	jf.UploadMode = ModeMultipart
	jf.OSSBucket = initRes.Bucket
	jf.OSSObject = initRes.Object
	jf.OSSUploadID = uploadID
	jf.OSSCallback = initRes.Callback.Callback
	jf.OSSCallbackVar = initRes.Callback.CallbackVar
	jf.PartSize = partSize
	_ = s.store.ClearFileParts(ctx, jf.ID)
	if err := s.store.UpdateJobFile(ctx, jf); err != nil {
		return err
	}

	confirm, err := s.uploadMultipartWithResume(ctx, job, jf, initRes, sts, jobBytesBeforeFile)
	if err != nil {
		return err
	}
	jf.UploadedBytes = jf.SizeBytes
	jf.RemoteFileID = confirm.FileID
	jf.RemotePickCode = confirm.PickCode
	jf.Status = StatusCompleted
	jf.ErrorMessage = ""
	return s.store.UpdateJobFile(ctx, jf)
}

func (s *Service) uploadMultipartWithResume(
	ctx context.Context,
	job *Job,
	jf *JobFile,
	initRes *InitUploadResult,
	sts **OSSToken,
	jobBytesBeforeFile int64,
) (*UploadConfirmResult, error) {
	job.Status = StatusUploading
	job.CurrentFile = jf.RelPath
	_ = s.store.UpdateJob(ctx, job)
	s.setLiveState(job.ID, StatusUploading, jf.RelPath)

	existingParts, err := s.store.ListFileParts(ctx, jf.ID)
	if err != nil {
		return nil, err
	}
	doneMap := make(map[int]string, len(existingParts))
	var resumedBytes int64
	for _, p := range existingParts {
		if p.ETag != "" {
			doneMap[p.PartNumber] = p.ETag
			resumedBytes += p.SizeBytes
		}
	}
	if resumedBytes > 0 {
		s.recordLiveBytes(job.ID, jobBytesBeforeFile+resumedBytes)
	}

	partSize := jf.PartSize
	if partSize <= 0 {
		partSize = s.proto.PartSizeFor(jf.SizeBytes)
	}
	numParts := int((jf.SizeBytes + partSize - 1) / partSize)
	if numParts <= 0 {
		numParts = 1
	}

	allParts := make([]MultipartPart, 0, numParts)
	uploadedForFile := resumedBytes
	for partNum := 1; partNum <= numParts; partNum++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if etag, ok := doneMap[partNum]; ok {
			allParts = append(allParts, MultipartPart{PartNumber: partNum, ETag: etag})
			continue
		}

		// Refresh STS proactively before each part if near expiration.
		if err := s.ensureFreshSTS(ctx, sts); err != nil {
			return nil, err
		}

		offset := int64(partNum-1) * partSize
		chunkLen := partSize
		if offset+chunkLen > jf.SizeBytes {
			chunkLen = jf.SizeBytes - offset
		}

		var partSent int64
		etag, err := s.proto.UploadOSSPart(ctx, initRes, *sts, jf.OSSUploadID, partNum, jf.LocalPath, offset, chunkLen, s.limiter, func(delta int64) {
			partSent += delta
			s.recordLiveBytes(job.ID, jobBytesBeforeFile+uploadedForFile+partSent)
		})
		if err != nil {
			return nil, err
		}
		if err := s.store.SaveFilePart(ctx, jf.ID, partNum, etag, chunkLen); err != nil {
			return nil, err
		}
		uploadedForFile += chunkLen
		jf.UploadedBytes = uploadedForFile
		_ = s.store.UpdateJobFile(ctx, jf)

		job.UploadedBytes = jobBytesBeforeFile + uploadedForFile
		job.SpeedBPS = s.currentLiveSpeed(job.ID)
		_ = s.store.UpdateJob(ctx, job)

		allParts = append(allParts, MultipartPart{PartNumber: partNum, ETag: etag})
	}

	if err := s.ensureFreshSTS(ctx, sts); err != nil {
		return nil, err
	}
	return s.proto.CompleteOSSMultipart(ctx, initRes, *sts, jf.OSSUploadID, allParts)
}

func (s *Service) ensureFreshSTS(ctx context.Context, sts **OSSToken) error {
	margin := s.proto.STSRefreshMargin()
	if *sts != nil && s.nowFn().UTC().Add(margin).Before((*sts).Expiration) {
		return nil
	}
	tok, err := s.proto.GetOSSToken(ctx)
	if err != nil {
		return err
	}
	*sts = tok
	return nil
}

func (s *Service) ensureNestedDirs(ctx context.Context, releaseCID, relPath string) (string, error) {
	dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(relPath)))
	if dir == "." || dir == "/" || dir == "" {
		return releaseCID, nil
	}
	curCID := releaseCID
	for _, seg := range strings.Split(dir, "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." {
			continue
		}
		nextCID, err := s.proto.EnsureDir(ctx, curCID, seg)
		if err != nil {
			return "", err
		}
		curCID = nextCID
	}
	return curCID, nil
}

func (s *Service) handleJobFailure(ctx context.Context, job *Job, cfg *Config, startTime time.Time, cause error) error {
	if isCancelledInDB(ctx, s.store, job.ID) {
		return ErrCancelled
	}
	// STRICT GUARDRAIL: On ANY failure, NEVER delete torrent and NEVER delete local files.
	maxRetries := DefaultMaxRetries
	if cfg != nil {
		maxRetries = cfg.MaxRetries
	}
	now := s.nowFn().UTC()
	redacted := redactUploadSecrets(cause.Error())

	job.RetryCount++
	job.SpeedBPS = 0
	job.ErrorMessage = redacted
	job.DurationMS = now.Sub(startTime).Milliseconds()
	if job.DurationMS < 0 {
		job.DurationMS = 0
	}

	if job.RetryCount < maxRetries {
		// Schedule exponential backoff retry while keeping status=queued.
		backoff := s.retryBackoffBase << uint(minInt(job.RetryCount-1, 5))
		job.Status = StatusQueued
		job.NextRetryAt = now.Add(backoff).Format(SQLiteTimeLayout)
		job.FinishedAt = ""
	} else {
		job.Status = StatusFailed
		job.NextRetryAt = ""
		job.FinishedAt = now.Format(SQLiteTimeLayout)
	}
	_ = s.store.UpdateJob(ctx, job)
	return errors.New(redacted)
}

func isCancelledInDB(ctx context.Context, st *Store, jobID int64) bool {
	j, err := st.GetJob(ctx, jobID)
	return err == nil && j.Status == StatusSkipped
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isOSSUploadExpiredErr(err error) bool {
	if err == nil {
		return false
	}
	l := strings.ToLower(err.Error())
	return strings.Contains(l, "nosuchupload") || strings.Contains(l, "http 404")
}

// ---------------- Live Progress Overlay ----------------

func (s *Service) setLiveProgress(j *Job) {
	now := s.nowFn().UTC()
	s.liveMu.Lock()
	s.liveJobs[j.ID] = &liveJobProgress{
		jobID:          j.ID,
		status:         j.Status,
		currentFile:    j.CurrentFile,
		completedFiles: j.CompletedFiles,
		fileCount:      j.FileCount,
		totalBytes:     j.TotalBytes,
		uploadedBytes:  j.UploadedBytes,
		speedBPS:       j.SpeedBPS,
		uploadMode:     j.UploadMode,
		lastSampleAt:   now,
		lastSampleByte: j.UploadedBytes,
	}
	s.liveMu.Unlock()
}

func (s *Service) setLiveState(jobID int64, status, currentFile string) {
	s.liveMu.Lock()
	if lp, ok := s.liveJobs[jobID]; ok {
		lp.status = status
		lp.currentFile = currentFile
		if status != StatusUploading {
			lp.speedBPS = 0
		}
	}
	s.liveMu.Unlock()
}

func (s *Service) recordLiveBytes(jobID, totalUploaded int64) {
	now := s.nowFn().UTC()
	s.liveMu.Lock()
	if lp, ok := s.liveJobs[jobID]; ok {
		lp.uploadedBytes = totalUploaded
		if dt := now.Sub(lp.lastSampleAt).Seconds(); dt >= 0.2 {
			delta := totalUploaded - lp.lastSampleByte
			if delta >= 0 {
				lp.speedBPS = int64(float64(delta) / dt)
			}
			lp.lastSampleAt = now
			lp.lastSampleByte = totalUploaded
		}
	}
	s.liveMu.Unlock()
}

func (s *Service) updateLiveTotals(jobID int64, completedFiles int, uploadedBytes, speedBPS int64) {
	s.liveMu.Lock()
	if lp, ok := s.liveJobs[jobID]; ok {
		lp.completedFiles = completedFiles
		lp.uploadedBytes = uploadedBytes
		lp.speedBPS = speedBPS
	}
	s.liveMu.Unlock()
}

func (s *Service) currentLiveSpeed(jobID int64) int64 {
	s.liveMu.RLock()
	defer s.liveMu.RUnlock()
	if lp, ok := s.liveJobs[jobID]; ok {
		return lp.speedBPS
	}
	return 0
}

func (s *Service) clearLiveProgress(jobID int64) {
	s.liveMu.Lock()
	delete(s.liveJobs, jobID)
	s.liveMu.Unlock()
}

func (s *Service) applyLiveOverlay(j *Job) {
	if s == nil || j == nil {
		return
	}
	s.liveMu.RLock()
	lp, ok := s.liveJobs[j.ID]
	if ok && lp != nil {
		j.Status = lp.status
		j.CurrentFile = lp.currentFile
		j.CompletedFiles = lp.completedFiles
		if lp.uploadedBytes > j.UploadedBytes {
			j.UploadedBytes = lp.uploadedBytes
		}
		j.SpeedBPS = lp.speedBPS
		j.ProgressPercent = ComputeProgressPercent(j.Status, j.UploadedBytes, j.TotalBytes, j.CompletedFiles, j.FileCount)
		j.ETASeconds = ComputeETASeconds(j.Status, j.UploadedBytes, j.TotalBytes, j.SpeedBPS)
	}
	s.liveMu.RUnlock()
}
