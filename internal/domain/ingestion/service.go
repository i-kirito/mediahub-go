package ingestion

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/logx"
	"mediahub-go/internal/platform/throttle"
)

const (
	maxTasksLimit        = 500
	defaultTasksLimit    = 100
	maxHistoryLimit      = 200
	defaultHistoryLimit  = 50
	maxBodyBytes         = 1 << 20 // 1 MiB
	defaultStalledMinute = 30
	defaultIntervalMin   = 15
)

var suspiciousTrapExts = map[string]struct{}{
	".exe": {}, ".bat": {}, ".cmd": {}, ".scr": {}, ".lnk": {},
	".vbs": {}, ".msi": {}, ".hta": {}, ".ps1": {}, ".pif": {},
}

// Option configures an ingestion Service instance.
type Option func(*Service)

// WithDB wires reader and writer handles for mediahub.db.
func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.coreReader = reader
		s.coreWriter = writer
	}
}

// WithTelemetryDB wires reader and writer handles for telemetry.db (cleanup history & observations).
func WithTelemetryDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.telReader = reader
		s.telWriter = writer
	}
}

// WithSecretKey sets the key used for AES-256-GCM encryption at rest of transfer secrets in SQLite.
func WithSecretKey(key []byte) Option {
	return func(s *Service) {
		if len(key) > 0 {
			s.secretKey = append([]byte(nil), key...)
		}
	}
}

// WithLegacySecretKey sets the legacy Python SECRET_KEY used to decrypt migrated ENC2: secrets.
func WithLegacySecretKey(key string) Option {
	return func(s *Service) {
		s.legacySecretKey = strings.TrimSpace(key)
	}
}

// WithDownloader injects a DownloaderClient implementation.
func WithDownloader(client DownloaderClient) Option {
	return func(s *Service) {
		s.downloader = client
	}
}

// WithDownloadClients injects static download client configurations (merged with DB-configured clients).
func WithDownloadClients(clients ...DownloadClientConfig) Option {
	return func(s *Service) {
		s.staticClients = append(s.staticClients, clients...)
	}
}

// WithTransferTester injects a connectivity tester for transfer backends.
func WithTransferTester(tester TransferBackendTester) Option {
	return func(s *Service) {
		s.transferTester = tester
	}
}

// WithThrottle injects the shared 115 anti-risk BatchThrottle for status reporting.
func WithThrottle(bt *throttle.BatchThrottle) Option {
	return func(s *Service) {
		s.throttle = bt
	}
}

// WithCleanupPolicy overrides default fake-seed detection and cleanup policy.
func WithCleanupPolicy(policy CleanupPolicy) Option {
	return func(s *Service) {
		s.policy = normalizeCleanupPolicy(policy)
	}
}

// WithInitialTransferSettings provides fallback transfer defaults (e.g. from legacy config.json)
// used only before transfer settings are explicitly persisted in system_settings.
func WithInitialTransferSettings(cfg TransferSettings) Option {
	return func(s *Service) {
		s.initialTransfer = &cfg
	}
}

// WithLogger injects a structured logger.
func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// WithClock overrides the service clock (useful in deterministic tests).
func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.now = now
		}
	}
}

// WithDryRun forces all download cleanup runs into non-destructive DryRun mode.
func WithDryRun(dryRun bool) Option {
	return func(s *Service) {
		s.forceDryRun = dryRun
	}
}

// Service implements download center aggregation, fake-seed detection, download cleanup,
// and redacted unified transfer settings management.
type Service struct {
	coreReader      *sql.DB
	coreWriter      *sql.DB
	telReader       *sql.DB
	telWriter       *sql.DB
	secretKey       []byte
	legacySecretKey string

	store           *Store
	downloader      DownloaderClient
	staticClients   []DownloadClientConfig
	transferTester  TransferBackendTester
	throttle        *throttle.BatchThrottle
	policy          CleanupPolicy
	initialTransfer *TransferSettings
	logger          *logx.Logger
	now             func() time.Time
	forceDryRun     bool

	cleanupRunning atomic.Bool
	runSeq         atomic.Uint64
	transferMu     sync.Mutex
}

// NewService constructs an ingestion domain Service.
// Zero-argument invocation remains valid for lightweight/skeleton initialization.
func NewService(opts ...Option) *Service {
	s := &Service{
		policy: CleanupPolicy{
			Enabled:         true,
			DryRunDefault:   true,
			IntervalMinutes: defaultIntervalMin,
			StalledMinutes:  defaultStalledMinute,
		},
		now: func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.store = NewStore(s.coreReader, s.coreWriter, s.telReader, s.telWriter, s.secretKey)
	s.store.SetLegacySecretKey(s.legacySecretKey)
	return s
}

// EnsureSchema idempotently creates all ingestion tables and indexes.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.EnsureSchema(ctx)
}

// DryRun reports whether forced DryRun mode is enabled for ingestion cleanup actions.
func (s *Service) DryRun() bool {
	return s != nil && s.forceDryRun
}

// MountRoutes registers Stage 2 download center and unified transfer settings HTTP routes.
func (s *Service) MountRoutes(r chi.Router) {
	r.Get("/api/download-center/status", s.handleStatus)
	r.Get("/api/download-center/tasks", s.handleTasks)
	r.Get("/api/download-center/cleanup-status", s.handleCleanupStatus)
	r.Get("/api/download-center/cleanup-history", s.handleCleanupHistory)
	r.Post("/api/download-center/cleanup-run", s.handleCleanupRun)
	r.Get("/api/download-center/fake-seeds", s.handleFakeSeeds)
	s.MountDownloadCenterCompatRoutes(r)

	r.Get("/api/system/transfer-settings", s.handleGetTransferSettings)
	r.Post("/api/system/transfer-settings", s.handleSaveTransferSettings)
	r.Post("/api/system/transfer-settings/test", s.handleTestTransferSettings)
}

// GetDownloadCenterStatus aggregates downloader health, task state counts, and aggregate throughput.
func (s *Service) GetDownloadCenterStatus(ctx context.Context) (DownloadCenterStatusResponse, error) {
	now := s.now().UTC()
	clients, err := s.resolveClients(ctx, false)
	if err != nil {
		return DownloadCenterStatusResponse{}, err
	}

	resp := DownloadCenterStatusResponse{
		Status:       "success",
		ClientsTotal: len(clients),
		Clients:      make([]DownloadClientStatus, 0, len(clients)),
		CheckedAt:    now.Format(SQLiteTimeLayout),
	}
	if s.throttle != nil {
		snap := s.throttle.Snapshot()
		resp.Throttle = &snap
	}

	for _, c := range clients {
		st := DownloadClientStatus{
			ID:         c.ID,
			Name:       c.Name,
			ClientType: c.ClientType,
			BaseURL:    sanitizeURL(c.BaseURL),
			Enabled:    c.Enabled,
			IsDefault:  c.IsDefault,
		}
		if !c.Enabled || s.downloader == nil {
			resp.Clients = append(resp.Clients, st)
			continue
		}
		if err := s.downloader.Ping(ctx, c); err != nil {
			msg := sanitizeErrorMessage(err, c.Password)
			st.Online = false
			st.Error = msg
			resp.Status = "degraded"
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("client %s ping failed: %s", c.Name, msg))
			resp.Clients = append(resp.Clients, st)
			continue
		}
		st.Online = true
		resp.ClientsOnline++

		tasks, err := s.downloader.ListTasks(ctx, c)
		if err != nil {
			msg := sanitizeErrorMessage(err, c.Password)
			st.Error = msg
			resp.Status = "degraded"
			resp.Warnings = append(resp.Warnings, fmt.Sprintf("client %s tasks failed: %s", c.Name, msg))
			resp.Clients = append(resp.Clients, st)
			continue
		}
		st.TaskCount = len(tasks)
		for _, t := range tasks {
			st.DownloadSpeed += t.DownloadSpeed
			st.UploadSpeed += t.UploadSpeed
			resp.TotalTasks++
			resp.TotalDownloadSpeed += t.DownloadSpeed
			resp.TotalUploadSpeed += t.UploadSpeed
			switch strings.ToLower(strings.TrimSpace(t.State)) {
			case "downloading", "forceddl", "metadl":
				resp.DownloadingCount++
			case "seeding", "uploading", "stalledup", "forcedup", "completed":
				resp.SeedingCount++
			case "paused", "pauseddl", "pausedup", "stopped":
				resp.PausedCount++
			case "stalled", "stalleddl":
				resp.StalledCount++
			case "error", "missingfiles":
				resp.ErrorCount++
			}
			obs, obsErr := s.store.UpsertObservation(ctx, c.ID, t, now)
			if obsErr == nil {
				if isFake, _ := s.evaluateFakeSeed(t, obs, now, s.policy.StalledMinutes); isFake {
					resp.FakeSeedCount++
				}
			}
		}
		resp.Clients = append(resp.Clients, st)
	}

	return resp, nil
}

// ListDownloadTasks aggregates and filters tasks across all enabled download clients.
func (s *Service) ListDownloadTasks(ctx context.Context, clientID int64, stateFilter, search string, fakeOnly bool, limit, offset int) (DownloadTasksResponse, error) {
	now := s.now().UTC()
	limit = clampInt(limit, defaultTasksLimit, 1, maxTasksLimit)
	if offset < 0 {
		offset = 0
	}

	clients, err := s.resolveClients(ctx, true)
	if err != nil {
		return DownloadTasksResponse{}, err
	}

	var all []DownloadTask
	var warnings []string
	qLower := strings.ToLower(strings.TrimSpace(search))
	stateLower := strings.ToLower(strings.TrimSpace(stateFilter))

	for _, c := range clients {
		if clientID > 0 && c.ID != clientID {
			continue
		}
		if s.downloader == nil {
			continue
		}
		tasks, err := s.downloader.ListTasks(ctx, c)
		if err != nil {
			msg := sanitizeErrorMessage(err, c.Password)
			warnings = append(warnings, fmt.Sprintf("client %s: %s", c.Name, msg))
			continue
		}
		for _, t := range tasks {
			t.ClientID = c.ID
			if t.ClientName == "" {
				t.ClientName = c.Name
			}
			if t.ClientType == "" {
				t.ClientType = c.ClientType
			}
			obs, obsErr := s.store.UpsertObservation(ctx, c.ID, t, now)
			if obsErr == nil {
				if isFake, reason := s.evaluateFakeSeed(t, obs, now, s.policy.StalledMinutes); isFake {
					t.IsFakeSeed = true
					t.FakeReason = reason
				}
			}
			if fakeOnly && !t.IsFakeSeed {
				continue
			}
			if stateLower != "" && !strings.EqualFold(strings.TrimSpace(t.State), stateLower) {
				continue
			}
			if qLower != "" {
				hay := strings.ToLower(t.Name + " " + t.Hash + " " + t.Category + " " + t.Tracker)
				if !strings.Contains(hay, qLower) {
					continue
				}
			}
			all = append(all, t)
		}
	}

	total := len(all)
	paged := slicePage(all, limit, offset)
	return DownloadTasksResponse{
		Status:    "success",
		Items:     paged,
		Total:     total,
		Limit:     limit,
		Offset:    offset,
		Warnings:  warnings,
		CheckedAt: now.Format(SQLiteTimeLayout),
	}, nil
}

// DetectFakeSeeds scans enabled download clients and returns detected fake or permanently stalled seeds.
func (s *Service) DetectFakeSeeds(ctx context.Context, minStalledMinutes *int) (FakeSeedsResponse, error) {
	now := s.now().UTC()
	thresholdMin := s.policy.StalledMinutes
	if minStalledMinutes != nil && *minStalledMinutes >= 0 {
		thresholdMin = *minStalledMinutes
	}

	clients, err := s.resolveClients(ctx, true)
	if err != nil {
		return FakeSeedsResponse{}, err
	}

	items := make([]FakeSeedItem, 0)
	var warnings []string

	for _, c := range clients {
		if s.downloader == nil {
			continue
		}
		tasks, err := s.downloader.ListTasks(ctx, c)
		if err != nil {
			msg := sanitizeErrorMessage(err, c.Password)
			warnings = append(warnings, fmt.Sprintf("client %s: %s", c.Name, msg))
			continue
		}
		for _, t := range tasks {
			obs, obsErr := s.store.UpsertObservation(ctx, c.ID, t, now)
			if obsErr != nil {
				continue
			}
			isFake, reason := s.evaluateFakeSeed(t, obs, now, thresholdMin)
			if !isFake {
				continue
			}
			stalledSecs := int64(0)
			if !obs.StalledSince.IsZero() && now.After(obs.StalledSince) {
				stalledSecs = int64(now.Sub(obs.StalledSince).Seconds())
			}
			firstSeen := obs.LastSeenAt
			if !obs.AddedAt.IsZero() {
				firstSeen = obs.AddedAt
			}
			severity := "medium"
			if reason == "suspicious_executable_trap" || reason == "corrupt_excess_download" {
				severity = "high"
			}
			items = append(items, FakeSeedItem{
				ClientID:       c.ID,
				ClientName:     c.Name,
				Hash:           t.Hash,
				Name:           t.Name,
				State:          t.State,
				Progress:       t.Progress,
				SizeBytes:      t.SizeBytes,
				DownloadSpeed:  t.DownloadSpeed,
				Seeds:          t.Seeds,
				Peers:          t.Peers,
				Reason:         reason,
				Severity:       severity,
				StalledSeconds: stalledSecs,
				FirstSeenAt:    firstSeen.UTC().Format(SQLiteTimeLayout),
				LastSeenAt:     obs.LastSeenAt.UTC().Format(SQLiteTimeLayout),
			})
		}
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].Severity != items[j].Severity {
			return items[i].Severity == "high"
		}
		return items[i].StalledSeconds > items[j].StalledSeconds
	})

	policy := s.policy
	policy.StalledMinutes = thresholdMin
	return FakeSeedsResponse{
		Status:     "success",
		Items:      items,
		Total:      len(items),
		Thresholds: policy,
		Warnings:   warnings,
		CheckedAt:  now.Format(SQLiteTimeLayout),
	}, nil
}

// GetCleanupStatus returns current cleanup policy and execution summary.
func (s *Service) GetCleanupStatus(ctx context.Context) (CleanupStatusResponse, error) {
	now := s.now().UTC()
	lastRun, totalRuns, totalDeleted, observedTasks, err := s.store.GetCleanupStats(ctx)
	if err != nil {
		return CleanupStatusResponse{}, err
	}
	return CleanupStatusResponse{
		Status:        "success",
		Running:       s.cleanupRunning.Load(),
		Policy:        s.policy,
		LastRun:       lastRun,
		TotalRuns:     totalRuns,
		TotalDeleted:  totalDeleted,
		ObservedTasks: observedTasks,
		CheckedAt:     now.Format(SQLiteTimeLayout),
	}, nil
}

// GetCleanupHistory returns persisted cleanup runs and task-level history items.
func (s *Service) GetCleanupHistory(ctx context.Context, runID string, dryRunFilter *bool, limit, offset int) (CleanupHistoryResponse, error) {
	limit = clampInt(limit, defaultHistoryLimit, 1, maxHistoryLimit)
	if offset < 0 {
		offset = 0
	}
	runs, items, totalRuns, totalItems, err := s.store.ListCleanupHistory(ctx, runID, dryRunFilter, limit, offset)
	if err != nil {
		return CleanupHistoryResponse{}, err
	}
	return CleanupHistoryResponse{
		Status:     "success",
		Runs:       runs,
		Items:      items,
		TotalRuns:  totalRuns,
		TotalItems: totalItems,
		Limit:      limit,
		Offset:     offset,
	}, nil
}

// ErrCleanupAlreadyRunning indicates another cleanup run is actively executing.
var ErrCleanupAlreadyRunning = errors.New("ingestion: download cleanup already running")

// RunCleanup executes a download cleanup pass. DryRun defaults to true unless explicitly false.
func (s *Service) RunCleanup(ctx context.Context, req CleanupRunRequest, trigger string) (CleanupRunResponse, error) {
	if !s.cleanupRunning.CompareAndSwap(false, true) {
		return CleanupRunResponse{}, ErrCleanupAlreadyRunning
	}
	defer s.cleanupRunning.Store(false)

	dryRun := true // Mandatory safe default
	if req.DryRun != nil {
		dryRun = *req.DryRun
	}
	if s.forceDryRun {
		dryRun = true
	}
	deleteFiles := s.policy.DeleteFiles
	if req.DeleteFiles != nil {
		deleteFiles = *req.DeleteFiles
	}
	if strings.TrimSpace(trigger) == "" {
		trigger = "manual"
	}

	now := s.now().UTC()
	seq := s.runSeq.Add(1)
	runID := fmt.Sprintf("cleanup-%s-%d", now.Format("20060102T150405"), seq)
	startedAt := now.Format(SQLiteTimeLayout)

	clients, err := s.resolveClients(ctx, true)
	if err != nil {
		return CleanupRunResponse{}, err
	}

	explicitHashes := make(map[string]struct{}, len(req.Hashes))
	for _, h := range req.Hashes {
		if trimmed := strings.ToLower(strings.TrimSpace(h)); trimmed != "" {
			explicitHashes[trimmed] = struct{}{}
		}
	}

	type clientTarget struct {
		client  DownloadClientConfig
		tasks   []DownloadTask
		reasons map[string]string
	}
	var targets []clientTarget
	var historyItems []CleanupHistoryItem
	var warnings []string

	for _, c := range clients {
		if req.ClientID > 0 && c.ID != req.ClientID {
			continue
		}
		if s.downloader == nil {
			continue
		}
		tasks, err := s.downloader.ListTasks(ctx, c)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("client %s: %s", c.Name, sanitizeErrorMessage(err, c.Password)))
			continue
		}
		ct := clientTarget{
			client:  c,
			reasons: make(map[string]string),
		}
		for _, t := range tasks {
			if len(explicitHashes) > 0 {
				if _, ok := explicitHashes[strings.ToLower(strings.TrimSpace(t.Hash))]; !ok {
					continue
				}
				if s.isProtectedCategory(t.Category) && !req.Force {
					historyItems = append(historyItems, CleanupHistoryItem{
						RunID:      runID,
						ClientID:   c.ID,
						ClientName: c.Name,
						Hash:       t.Hash,
						Name:       t.Name,
						Reason:     "protected_category_skipped:" + t.Category,
						Progress:   t.Progress,
						SavePath:   t.SavePath,
						Action:     "skipped",
						DryRun:     dryRun,
						CreatedAt:  startedAt,
					})
					continue
				}
				reason := strings.TrimSpace(req.Reason)
				if reason == "" {
					reason = "manual_selected"
				}
				if req.Force {
					reason = "forced:" + reason
				}
				ct.tasks = append(ct.tasks, t)
				ct.reasons[t.Hash] = reason
				continue
			}

			if s.isProtectedCategory(t.Category) {
				continue
			}
			obs, obsErr := s.store.UpsertObservation(ctx, c.ID, t, now)
			if obsErr != nil {
				continue
			}
			isFake, reason := s.evaluateFakeSeed(t, obs, now, s.policy.StalledMinutes)
			if !isFake {
				continue
			}
			ct.tasks = append(ct.tasks, t)
			ct.reasons[t.Hash] = reason
		}
		if len(ct.tasks) > 0 {
			targets = append(targets, ct)
		}
	}

	matched := 0
	deleted := 0
	failed := 0
	for _, ct := range targets {
		matched += len(ct.tasks)
		if dryRun {
			for _, t := range ct.tasks {
				historyItems = append(historyItems, CleanupHistoryItem{
					RunID:      runID,
					ClientID:   ct.client.ID,
					ClientName: ct.client.Name,
					Hash:       t.Hash,
					Name:       t.Name,
					Reason:     ct.reasons[t.Hash],
					Progress:   t.Progress,
					SavePath:   t.SavePath,
					Action:     "would_delete",
					DryRun:     true,
					Forced:     req.Force,
					CreatedAt:  startedAt,
				})
			}
			continue
		}

		hashes := make([]string, 0, len(ct.tasks))
		for _, t := range ct.tasks {
			hashes = append(hashes, t.Hash)
		}
		delErr := s.downloader.DeleteTasks(ctx, ct.client, hashes, deleteFiles)
		if delErr != nil {
			failed += len(ct.tasks)
			errMsg := sanitizeErrorMessage(delErr, ct.client.Password)
			for _, t := range ct.tasks {
				historyItems = append(historyItems, CleanupHistoryItem{
					RunID:      runID,
					ClientID:   ct.client.ID,
					ClientName: ct.client.Name,
					Hash:       t.Hash,
					Name:       t.Name,
					Reason:     ct.reasons[t.Hash],
					Progress:   t.Progress,
					SavePath:   t.SavePath,
					Action:     "failed",
					DryRun:     false,
					Forced:     req.Force,
					Error:      errMsg,
					CreatedAt:  startedAt,
				})
			}
			continue
		}
		deleted += len(ct.tasks)
		for _, t := range ct.tasks {
			historyItems = append(historyItems, CleanupHistoryItem{
				RunID:      runID,
				ClientID:   ct.client.ID,
				ClientName: ct.client.Name,
				Hash:       t.Hash,
				Name:       t.Name,
				Reason:     ct.reasons[t.Hash],
				Progress:   t.Progress,
				SavePath:   t.SavePath,
				Action:     "deleted",
				DryRun:     false,
				Forced:     req.Force,
				CreatedAt:  startedAt,
			})
		}
	}

	finishedAt := s.now().UTC().Format(SQLiteTimeLayout)
	runStatus := "ok"
	if failed > 0 || len(warnings) > 0 {
		if deleted == 0 && failed > 0 {
			runStatus = "failed"
		} else {
			runStatus = "partial"
		}
	}
	msg := ""
	if len(warnings) > 0 {
		msg = strings.Join(warnings, "; ")
	}
	run := CleanupRun{
		RunID:        runID,
		Trigger:      trigger,
		DryRun:       dryRun,
		DeleteFiles:  deleteFiles,
		Status:       runStatus,
		MatchedCount: matched,
		DeletedCount: deleted,
		FailedCount:  failed,
		StartedAt:    startedAt,
		FinishedAt:   finishedAt,
		Message:      msg,
	}

	savedItems, err := s.store.SaveCleanupRun(ctx, run, historyItems)
	if err != nil {
		return CleanupRunResponse{}, err
	}
	if s.logger != nil {
		s.logger.Info("download cleanup run completed",
			"run_id", run.RunID,
			"dry_run", run.DryRun,
			"matched", run.MatchedCount,
			"deleted", run.DeletedCount,
			"failed", run.FailedCount,
		)
	}

	return CleanupRunResponse{
		Status: "success",
		DryRun: dryRun,
		Run:    run,
		Items:  savedItems,
	}, nil
}

// GetTransferSettings returns the redacted unified transfer configuration (never plaintext secrets).
func (s *Service) GetTransferSettings(ctx context.Context) (TransferSettingsView, error) {
	cfg, err := s.loadEffectiveTransferSettings(ctx)
	if err != nil {
		return TransferSettingsView{}, err
	}
	return buildTransferView(cfg), nil
}

// SaveTransferSettings validates and persists unified transfer settings while preserving unchanged secrets.
func (s *Service) SaveTransferSettings(ctx context.Context, upd TransferSettingsUpdate, updatedBy string) (TransferSettingsView, error) {
	s.transferMu.Lock()
	defer s.transferMu.Unlock()

	cur, err := s.loadEffectiveTransferSettings(ctx)
	if err != nil {
		return TransferSettingsView{}, err
	}
	next, err := applyTransferUpdate(cur, upd)
	if err != nil {
		return TransferSettingsView{}, err
	}
	saved, err := s.store.SaveTransferSettings(ctx, next, updatedBy, s.now().UTC())
	if err != nil {
		return TransferSettingsView{}, err
	}
	if s.logger != nil {
		s.logger.Info("unified transfer settings updated",
			"default_backend", saved.DefaultBackend,
			"cloud115_enabled", saved.Cloud115Enabled,
			"cd2_enabled", saved.CD2Enabled,
			"cms_enabled", saved.CMSEnabled,
			"moviepilot_enabled", saved.MoviePilotEnabled,
			"quark_enabled", saved.QuarkEnabled,
		)
	}
	return buildTransferView(saved), nil
}

// TestTransferSettings probes connectivity for one or all configured transfer backends.
func (s *Service) TestTransferSettings(ctx context.Context, req TransferTestRequest) (TransferTestResponse, error) {
	cur, err := s.loadEffectiveTransferSettings(ctx)
	if err != nil {
		return TransferTestResponse{}, err
	}
	effective := cur
	if req.Override != nil {
		effective, err = applyTransferUpdate(cur, *req.Override)
		if err != nil {
			return TransferTestResponse{}, err
		}
	}

	targets := resolveTestTargets(req.Target, effective)
	results := make([]TransferTestResult, 0, len(targets))
	allOK := true
	for _, target := range targets {
		start := s.now()
		var res TransferTestResult
		if s.transferTester != nil {
			res = s.transferTester.TestBackend(ctx, target, effective)
			if res.Backend == "" {
				res.Backend = target
			}
			if res.LatencyMS <= 0 {
				res.LatencyMS = maxInt64(s.now().Sub(start).Milliseconds(), 0)
			}
		} else {
			res = defaultTestBackend(target, effective)
		}
		res.Message = redactTransferMessage(res.Message, effective)
		if !res.OK {
			allOK = false
		}
		results = append(results, res)
	}

	return TransferTestResponse{
		Status:   "success",
		OK:       allOK,
		Results:  results,
		TestedAt: s.now().UTC().Format(SQLiteTimeLayout),
	}, nil
}

func (s *Service) loadEffectiveTransferSettings(ctx context.Context) (TransferSettings, error) {
	cfg, found, err := s.store.GetTransferSettings(ctx)
	if err != nil {
		return TransferSettings{}, err
	}
	if !found && s.initialTransfer != nil {
		cfg = *s.initialTransfer
		if cfg.DefaultBackend == "" {
			cfg.DefaultBackend = "115"
		}
	}
	return cfg, nil
}

// HTTP handlers

func (s *Service) handleStatus(w http.ResponseWriter, r *http.Request) {
	resp, err := s.GetDownloadCenterStatus(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status": "error",
			"error":  sanitizeErrorMessage(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleTasks(w http.ResponseWriter, r *http.Request) {
	clientID := parseInt64Param(r, "client_id", 0)
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	search := strings.TrimSpace(r.URL.Query().Get("q"))
	if search == "" {
		search = strings.TrimSpace(r.URL.Query().Get("search"))
	}
	fakeOnly := parseBoolParam(r, "fake_only")
	limit := parseIntParam(r, "limit", defaultTasksLimit)
	offset := parseIntParam(r, "offset", 0)

	resp, err := s.ListDownloadTasks(r.Context(), clientID, state, search, fakeOnly, limit, offset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status": "error",
			"error":  sanitizeErrorMessage(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleFakeSeeds(w http.ResponseWriter, r *http.Request) {
	var minStalled *int
	if raw := strings.TrimSpace(r.URL.Query().Get("min_stalled_minutes")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 0 {
			minStalled = &v
		}
	}
	resp, err := s.DetectFakeSeeds(r.Context(), minStalled)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status": "error",
			"error":  sanitizeErrorMessage(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleCleanupStatus(w http.ResponseWriter, r *http.Request) {
	resp, err := s.GetCleanupStatus(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status": "error",
			"error":  sanitizeErrorMessage(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleCleanupHistory(w http.ResponseWriter, r *http.Request) {
	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
	var dryFilter *bool
	if raw := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("dry_run"))); raw != "" {
		b := raw == "1" || raw == "true" || raw == "yes"
		dryFilter = &b
	}
	limit := parseIntParam(r, "limit", defaultHistoryLimit)
	offset := parseIntParam(r, "offset", 0)

	resp, err := s.GetCleanupHistory(r.Context(), runID, dryFilter, limit, offset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status": "error",
			"error":  sanitizeErrorMessage(err),
		})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleCleanupRun(w http.ResponseWriter, r *http.Request) {
	var req CleanupRunRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "failed to read request body"})
		return
	}
	if len(raw) > maxBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"status": "error", "error": "request body too large"})
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "invalid json payload"})
			return
		}
	}

	resp, err := s.RunCleanup(r.Context(), req, "manual")
	if err != nil {
		if errors.Is(err, ErrCleanupAlreadyRunning) {
			writeJSON(w, http.StatusConflict, map[string]any{"status": "error", "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleGetTransferSettings(w http.ResponseWriter, r *http.Request) {
	view, err := s.GetTransferSettings(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"status": "error",
			"error":  sanitizeErrorMessage(err),
		})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

func (s *Service) handleSaveTransferSettings(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "failed to read request body"})
		return
	}
	if len(raw) > maxBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"status": "error", "error": "request body too large"})
		return
	}
	var upd TransferSettingsUpdate
	if err := json.Unmarshal(raw, &upd); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "invalid json payload"})
		return
	}

	view, err := s.SaveTransferSettings(r.Context(), upd, "admin")
	if err != nil {
		var valErr *validationError
		if errors.As(err, &valErr) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": valErr.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

func (s *Service) handleTestTransferSettings(w http.ResponseWriter, r *http.Request) {
	var req TransferTestRequest
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "failed to read request body"})
		return
	}
	if len(raw) > maxBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"status": "error", "error": "request body too large"})
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": "invalid json payload"})
			return
		}
	}

	resp, err := s.TestTransferSettings(r.Context(), req)
	if err != nil {
		var valErr *validationError
		if errors.As(err, &valErr) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "error": valErr.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"status": "error", "error": sanitizeErrorMessage(err)})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// ListClientsForDispatch returns configured download clients with decrypted passwords
// for internal dispatchers (such as the PT subscription engine). Never serialize Password in HTTP responses.
func (s *Service) ListClientsForDispatch(ctx context.Context, enabledOnly bool) ([]DownloadClientConfig, error) {
	if s == nil {
		return nil, nil
	}
	return s.resolveClients(ctx, enabledOnly)
}

// Internal helpers

func (s *Service) resolveClients(ctx context.Context, enabledOnly bool) ([]DownloadClientConfig, error) {
	dbClients, err := s.store.ListDownloadClients(ctx, enabledOnly)
	if err != nil {
		return nil, err
	}
	if len(dbClients) > 0 || len(s.staticClients) == 0 {
		return dbClients, nil
	}
	out := make([]DownloadClientConfig, 0, len(s.staticClients))
	for _, c := range s.staticClients {
		if enabledOnly && !c.Enabled {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

func (s *Service) isProtectedCategory(category string) bool {
	cat := strings.ToLower(strings.TrimSpace(category))
	if cat == "" {
		return false
	}
	for _, p := range s.policy.ProtectCategories {
		if strings.EqualFold(strings.TrimSpace(p), cat) {
			return true
		}
	}
	return false
}

func (s *Service) evaluateFakeSeed(t DownloadTask, obs taskObservation, now time.Time, stalledMinutes int) (bool, string) {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(t.Name)))
	if _, bad := suspiciousTrapExts[ext]; bad {
		return true, "suspicious_executable_trap"
	}

	if t.Progress < 100 && t.SizeBytes > 0 && t.DownloadedBytes > t.SizeBytes*2 {
		return true, "corrupt_excess_download"
	}

	state := strings.ToLower(strings.TrimSpace(t.State))
	if state == "error" || state == "missingfiles" {
		return true, "tracker_or_file_error"
	}

	if isStalledCandidate(t) {
		threshold := time.Duration(stalledMinutes) * time.Minute
		if threshold <= 0 {
			return true, "stalled_no_progress"
		}
		if !obs.StalledSince.IsZero() && now.Sub(obs.StalledSince) >= threshold {
			if t.Seeds == 0 && t.Peers == 0 {
				return true, "no_seeds_stalled"
			}
			return true, "stalled_no_progress"
		}
	}

	return false, ""
}

func isStalledCandidate(t DownloadTask) bool {
	if t.Progress >= 100 {
		return false
	}
	if t.DownloadSpeed > 0 {
		return false
	}
	state := strings.ToLower(strings.TrimSpace(t.State))
	if state == "paused" || state == "pauseddl" || state == "pausedup" || state == "stopped" {
		return false
	}
	return state == "stalled" || state == "stalleddl" || (t.Seeds == 0 && t.Peers == 0)
}

type validationError struct {
	msg string
}

func (e *validationError) Error() string { return e.msg }

func applyTransferUpdate(cur TransferSettings, upd TransferSettingsUpdate) (TransferSettings, error) {
	next := cur

	if upd.DefaultBackend != nil {
		b := strings.ToLower(strings.TrimSpace(*upd.DefaultBackend))
		switch b {
		case "115", "cloud115":
			next.DefaultBackend = "115"
		case "cd2", "cms", "moviepilot", "quark":
			next.DefaultBackend = b
		case "":
			// keep existing
		default:
			return TransferSettings{}, &validationError{msg: fmt.Sprintf("unsupported default_backend %q", b)}
		}
	}
	if upd.AutoTransfer != nil {
		next.AutoTransfer = *upd.AutoTransfer
	}
	if upd.FallbackEnabled != nil {
		next.FallbackEnabled = *upd.FallbackEnabled
	}

	if upd.Cloud115 != nil {
		if upd.Cloud115.Enabled != nil {
			next.Cloud115Enabled = *upd.Cloud115.Enabled
		}
		next.Cloud115Cookie = mergeSecret(cur.Cloud115Cookie, upd.Cloud115.Cookie, upd.Cloud115.ClearCookie)
		if upd.Cloud115.TargetCID != nil {
			next.Cloud115TargetCID = strings.TrimSpace(*upd.Cloud115.TargetCID)
		}
		if upd.Cloud115.BatchSize != nil {
			if *upd.Cloud115.BatchSize < 0 {
				return TransferSettings{}, &validationError{msg: "cloud115.batch_size must be non-negative"}
			}
			next.Cloud115BatchSize = *upd.Cloud115.BatchSize
		}
		if upd.Cloud115.BatchCooldownMS != nil {
			if *upd.Cloud115.BatchCooldownMS < 0 {
				return TransferSettings{}, &validationError{msg: "cloud115.batch_cooldown_ms must be non-negative"}
			}
			next.Cloud115BatchCooldownMS = *upd.Cloud115.BatchCooldownMS
		}
	} else if upd.Cloud115Cookie != nil {
		next.Cloud115Cookie = mergeSecret(cur.Cloud115Cookie, upd.Cloud115Cookie, false)
	}

	if upd.CD2 != nil {
		if upd.CD2.Enabled != nil {
			next.CD2Enabled = *upd.CD2.Enabled
		}
		if upd.CD2.BaseURL != nil {
			u, err := validateOptionalURL(*upd.CD2.BaseURL, "cd2.base_url")
			if err != nil {
				return TransferSettings{}, err
			}
			next.CD2BaseURL = u
		}
		if upd.CD2.Username != nil {
			next.CD2Username = strings.TrimSpace(*upd.CD2.Username)
		}
		next.CD2Password = mergeSecret(cur.CD2Password, upd.CD2.Password, upd.CD2.ClearPassword)
		next.CD2APIToken = mergeSecret(cur.CD2APIToken, upd.CD2.APIToken, upd.CD2.ClearAPIToken)
		if upd.CD2.MountPath != nil {
			next.CD2MountPath = strings.TrimSpace(*upd.CD2.MountPath)
		}
	} else {
		if upd.CD2BaseURL != nil {
			u, err := validateOptionalURL(*upd.CD2BaseURL, "cd2_base_url")
			if err != nil {
				return TransferSettings{}, err
			}
			next.CD2BaseURL = u
		}
		if upd.CD2Password != nil {
			next.CD2Password = mergeSecret(cur.CD2Password, upd.CD2Password, false)
		}
		if upd.CD2APIToken != nil {
			next.CD2APIToken = mergeSecret(cur.CD2APIToken, upd.CD2APIToken, false)
		}
	}

	if upd.CMS != nil {
		if upd.CMS.Enabled != nil {
			next.CMSEnabled = *upd.CMS.Enabled
		}
		if upd.CMS.BaseURL != nil {
			u, err := validateOptionalURL(*upd.CMS.BaseURL, "cms.base_url")
			if err != nil {
				return TransferSettings{}, err
			}
			next.CMSBaseURL = u
		}
		next.CMSAPIToken = mergeSecret(cur.CMSAPIToken, upd.CMS.APIToken, upd.CMS.ClearAPIToken)
	} else {
		if upd.CMSBaseURL != nil {
			u, err := validateOptionalURL(*upd.CMSBaseURL, "cms_base_url")
			if err != nil {
				return TransferSettings{}, err
			}
			next.CMSBaseURL = u
		}
		if upd.CMSAPIToken != nil {
			next.CMSAPIToken = mergeSecret(cur.CMSAPIToken, upd.CMSAPIToken, false)
		}
	}

	if upd.MoviePilot != nil {
		if upd.MoviePilot.Enabled != nil {
			next.MoviePilotEnabled = *upd.MoviePilot.Enabled
		}
		if upd.MoviePilot.BaseURL != nil {
			u, err := validateOptionalURL(*upd.MoviePilot.BaseURL, "moviepilot.base_url")
			if err != nil {
				return TransferSettings{}, err
			}
			next.MoviePilotBaseURL = u
		}
		tokPtr := upd.MoviePilot.Token
		if tokPtr == nil {
			tokPtr = upd.MoviePilot.APIKey
		}
		next.MoviePilotToken = mergeSecret(cur.MoviePilotToken, tokPtr, upd.MoviePilot.ClearToken)
	} else {
		if upd.MoviePilotBaseURL != nil {
			u, err := validateOptionalURL(*upd.MoviePilotBaseURL, "moviepilot_base_url")
			if err != nil {
				return TransferSettings{}, err
			}
			next.MoviePilotBaseURL = u
		}
		if upd.MoviePilotToken != nil {
			next.MoviePilotToken = mergeSecret(cur.MoviePilotToken, upd.MoviePilotToken, false)
		}
	}

	if upd.Quark != nil {
		if upd.Quark.Enabled != nil {
			next.QuarkEnabled = *upd.Quark.Enabled
		}
		next.QuarkCookie = mergeSecret(cur.QuarkCookie, upd.Quark.Cookie, upd.Quark.ClearCookie)
		if upd.Quark.TargetDirFID != nil {
			next.QuarkTargetDirFID = strings.TrimSpace(*upd.Quark.TargetDirFID)
		}
	} else if upd.QuarkCookie != nil {
		next.QuarkCookie = mergeSecret(cur.QuarkCookie, upd.QuarkCookie, false)
	}

	if next.DefaultBackend == "" {
		next.DefaultBackend = "115"
	}
	return next, nil
}

func buildTransferView(cfg TransferSettings) TransferSettingsView {
	backend := cfg.DefaultBackend
	if backend == "" {
		backend = "115"
	}
	return TransferSettingsView{
		Status:          "success",
		DefaultBackend:  backend,
		AutoTransfer:    cfg.AutoTransfer,
		FallbackEnabled: cfg.FallbackEnabled,
		Cloud115: Cloud115TransferView{
			Enabled:         cfg.Cloud115Enabled,
			HasCookie:       cfg.Cloud115Cookie != "",
			CookieMasked:    maskSecret(cfg.Cloud115Cookie),
			TargetCID:       cfg.Cloud115TargetCID,
			BatchSize:       cfg.Cloud115BatchSize,
			BatchCooldownMS: cfg.Cloud115BatchCooldownMS,
		},
		CD2: CD2TransferView{
			Enabled:        cfg.CD2Enabled,
			BaseURL:        sanitizeURL(cfg.CD2BaseURL),
			Username:       cfg.CD2Username,
			HasPassword:    cfg.CD2Password != "",
			PasswordMasked: maskSecret(cfg.CD2Password),
			HasAPIToken:    cfg.CD2APIToken != "",
			APITokenMasked: maskSecret(cfg.CD2APIToken),
			MountPath:      cfg.CD2MountPath,
		},
		CMS: CMSTransferView{
			Enabled:        cfg.CMSEnabled,
			BaseURL:        sanitizeURL(cfg.CMSBaseURL),
			HasAPIToken:    cfg.CMSAPIToken != "",
			APITokenMasked: maskSecret(cfg.CMSAPIToken),
		},
		MoviePilot: MoviePilotTransferView{
			Enabled:     cfg.MoviePilotEnabled,
			BaseURL:     sanitizeURL(cfg.MoviePilotBaseURL),
			HasToken:    cfg.MoviePilotToken != "",
			TokenMasked: maskSecret(cfg.MoviePilotToken),
		},
		Quark: QuarkTransferView{
			Enabled:      cfg.QuarkEnabled,
			HasCookie:    cfg.QuarkCookie != "",
			CookieMasked: maskSecret(cfg.QuarkCookie),
			TargetDirFID: cfg.QuarkTargetDirFID,
		},
		UpdatedAt: cfg.UpdatedAt,
	}
}

func resolveTestTargets(target string, cfg TransferSettings) []string {
	t := strings.ToLower(strings.TrimSpace(target))
	if t != "" && t != "all" {
		if t == "cloud115" {
			t = "115"
		}
		return []string{t}
	}
	var out []string
	if cfg.Cloud115Enabled || cfg.Cloud115Cookie != "" {
		out = append(out, "115")
	}
	if cfg.CD2Enabled || cfg.CD2BaseURL != "" {
		out = append(out, "cd2")
	}
	if cfg.CMSEnabled || cfg.CMSBaseURL != "" {
		out = append(out, "cms")
	}
	if cfg.MoviePilotEnabled || cfg.MoviePilotBaseURL != "" {
		out = append(out, "moviepilot")
	}
	if cfg.QuarkEnabled || cfg.QuarkCookie != "" {
		out = append(out, "quark")
	}
	if len(out) == 0 {
		out = []string{"115", "cd2", "cms", "moviepilot", "quark"}
	}
	return out
}

func defaultTestBackend(backend string, cfg TransferSettings) TransferTestResult {
	switch backend {
	case "115":
		ok := cfg.Cloud115Cookie != ""
		msg := "115 cookie configured"
		if !ok {
			msg = "115 cookie not configured"
		}
		return TransferTestResult{Backend: "115", Configured: ok, OK: ok, Message: msg}
	case "cd2":
		ok := cfg.CD2BaseURL != "" && (cfg.CD2APIToken != "" || (cfg.CD2Username != "" && cfg.CD2Password != ""))
		msg := "cd2 credentials configured"
		if !ok {
			msg = "cd2 url or credentials missing"
		}
		return TransferTestResult{Backend: "cd2", Configured: ok, OK: ok, Message: msg}
	case "cms":
		ok := cfg.CMSBaseURL != "" && cfg.CMSAPIToken != ""
		msg := "cms configured"
		if !ok {
			msg = "cms url or token missing"
		}
		return TransferTestResult{Backend: "cms", Configured: ok, OK: ok, Message: msg}
	case "moviepilot":
		ok := cfg.MoviePilotBaseURL != "" && cfg.MoviePilotToken != ""
		msg := "moviepilot configured"
		if !ok {
			msg = "moviepilot url or token missing"
		}
		return TransferTestResult{Backend: "moviepilot", Configured: ok, OK: ok, Message: msg}
	case "quark":
		ok := cfg.QuarkCookie != ""
		msg := "quark cookie configured"
		if !ok {
			msg = "quark cookie not configured"
		}
		return TransferTestResult{Backend: "quark", Configured: ok, OK: ok, Message: msg}
	default:
		return TransferTestResult{Backend: backend, Configured: false, OK: false, Message: "unknown transfer backend"}
	}
}

func maskSecret(secret string) string {
	s := strings.TrimSpace(secret)
	if s == "" {
		return ""
	}
	n := len(s)
	if n <= 4 {
		return "****"
	}
	if n <= 8 {
		return s[:1] + "****" + s[n-1:]
	}
	return s[:2] + "****" + s[n-2:]
}

func mergeSecret(existing string, incoming *string, clearFlag bool) string {
	if clearFlag {
		return ""
	}
	if incoming == nil {
		return existing
	}
	trimmed := strings.TrimSpace(*incoming)
	if trimmed == "" || trimmed == "***" || trimmed == "****" || trimmed == logx.RedactedValue {
		return existing
	}
	if existing != "" && trimmed == maskSecret(existing) {
		return existing
	}
	return trimmed
}

func validateOptionalURL(raw, field string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", &validationError{msg: fmt.Sprintf("%s must be a valid http/https URL", field)}
	}
	if u.User != nil {
		return "", &validationError{msg: fmt.Sprintf("%s must not embed credentials in URL", field)}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func sanitizeURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return logx.RedactedValue
	}
	if u.User != nil {
		u.User = url.User(logx.RedactedValue)
	}
	if u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			if logx.IsSensitiveKey(k) {
				q.Set(k, logx.RedactedValue)
			}
		}
		u.RawQuery = q.Encode()
	}
	return u.String()
}

func sanitizeErrorMessage(err error, extras ...string) string {
	if err == nil {
		return ""
	}
	msg := logx.RedactInlineSecrets(err.Error())
	for _, secret := range extras {
		if len(secret) >= 4 {
			msg = strings.ReplaceAll(msg, secret, logx.RedactedValue)
		}
	}
	return msg
}

func redactTransferMessage(msg string, cfg TransferSettings) string {
	out := logx.RedactInlineSecrets(msg)
	for _, secret := range []string{
		cfg.Cloud115Cookie,
		cfg.CD2Password,
		cfg.CD2APIToken,
		cfg.CMSAPIToken,
		cfg.MoviePilotToken,
		cfg.QuarkCookie,
	} {
		if len(secret) >= 4 {
			out = strings.ReplaceAll(out, secret, logx.RedactedValue)
		}
	}
	return out
}

func normalizeCleanupPolicy(p CleanupPolicy) CleanupPolicy {
	if p.IntervalMinutes <= 0 {
		p.IntervalMinutes = defaultIntervalMin
	}
	if p.StalledMinutes < 0 {
		p.StalledMinutes = defaultStalledMinute
	}
	p.DryRunDefault = true
	return p
}

func parseFlexibleTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{
		SQLiteTimeLayout,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func parseIntParam(r *http.Request, name string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return v
}

func parseInt64Param(r *http.Request, name string, fallback int64) int64 {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return fallback
	}
	return v
}

func parseBoolParam(r *http.Request, name string) bool {
	v := strings.TrimSpace(strings.ToLower(r.URL.Query().Get(name)))
	return v == "1" || v == "true" || v == "yes"
}

func clampInt(val, def, minVal, maxVal int) int {
	if val <= 0 {
		val = def
	}
	if val < minVal {
		return minVal
	}
	if val > maxVal {
		return maxVal
	}
	return val
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
