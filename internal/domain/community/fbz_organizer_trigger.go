package community

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/logx"
)

const fbzOrganizerConfigKey = "fbz_organizer_config"

var (
	errOrganizerUnavailable = errors.New("FBZ 整理器未配置或已停止")
	errOrganizerBusy        = errors.New("FBZ 整理扫描正在提交")
	errOrganizerDryRun      = errors.New("115 正在预演，未触发 FBZ 整理")
)

type FBZOrganizerClient interface {
	ListFBZOrganizerMappings(context.Context) ([]emby.FBZOrganizerMapping, error)
	TriggerFBZOrganizerScan(context.Context, string) (emby.FBZOrganizerScanResult, error)
}

type fbzOrganizerConfig struct {
	Enabled            bool   `json:"enabled"`
	MappingID          string `json:"mapping_id"`
	DebounceSeconds    int    `json:"debounce_seconds"`
	MinIntervalSeconds int    `json:"min_interval_seconds"`
}

func defaultFBZOrganizerConfig() fbzOrganizerConfig {
	return fbzOrganizerConfig{DebounceSeconds: 30, MinIntervalSeconds: 60}
}

func (cfg fbzOrganizerConfig) valid() bool {
	return (cfg.MappingID == "" || emby.ValidFBZOrganizerMappingID(cfg.MappingID)) &&
		cfg.DebounceSeconds >= 5 && cfg.DebounceSeconds <= 300 &&
		cfg.MinIntervalSeconds >= 30 && cfg.MinIntervalSeconds <= 3600
}

type fbzOrganizerStatus struct {
	LastTriggeredAt string `json:"last_triggered_at"`
	LastJobID       string `json:"last_job_id"`
	LastSource      string `json:"last_source"`
	LastError       string `json:"last_error"`
	PendingEvents   int    `json:"pending_events"`
	NextTriggerAt   string `json:"next_trigger_at"`
}

type fbzOrganizerTrigger struct {
	client FBZOrganizerClient
	dryRun func(context.Context) bool
	logger *logx.Logger
	ctx    context.Context
	cancel context.CancelFunc
	wake   chan struct{}
	wg     sync.WaitGroup

	configMu sync.Mutex // serialize persisted config updates without blocking notifications
	mu       sync.Mutex
	cfg      fbzOrganizerConfig
	stopped  bool
	running  bool
	autoStop context.CancelFunc
	events   int
	lastIn   time.Time
	source   string
	lastOK   time.Time
	status   fbzOrganizerStatus
}

// StartFBZOrganizer loads persisted settings before transfer workers start.
// Invalid or unreadable settings leave automatic scanning disabled.
func (s *Service) StartFBZOrganizer(ctx context.Context, client FBZOrganizerClient, dryRun func(context.Context) bool) {
	cfg := defaultFBZOrganizerConfig()
	_, err := s.getKVJSON(ctx, fbzOrganizerConfigKey, &cfg)
	ctx, cancel := context.WithCancel(ctx)
	t := &fbzOrganizerTrigger{client: client, dryRun: dryRun, logger: s.logger, ctx: ctx, cancel: cancel,
		cfg: cfg, wake: make(chan struct{}, 1)}
	if err != nil || !cfg.valid() {
		t.cfg = defaultFBZOrganizerConfig()
		t.status.LastError = "FBZ 整理配置读取失败或格式无效"
		if t.logger != nil {
			t.logger.Warn(t.status.LastError)
		}
	}
	t.wg.Add(1)
	s.fbzOrganizer = t
	go t.loop()
}

func (s *Service) StopFBZOrganizer() {
	if t := s.fbzOrganizer; t != nil {
		t.mu.Lock()
		t.stopped = true
		t.events = 0
		t.cancel()
		t.mu.Unlock()
		t.wg.Wait()
	}
}

// NotifyCloud115TransferSuccess records a confirmed transfer using memory only.
func (s *Service) NotifyCloud115TransferSuccess(source string) {
	t := s.fbzOrganizer
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped || t.ctx.Err() != nil || !t.cfg.Enabled {
		return
	}
	t.events++
	t.lastIn, t.source = time.Now(), source
	t.signal()
}

func (t *fbzOrganizerTrigger) signal() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}

func (t *fbzOrganizerTrigger) nextLocked() time.Time {
	if t.events == 0 || t.running || t.stopped || t.ctx.Err() != nil {
		return time.Time{}
	}
	next := t.lastIn.Add(time.Duration(t.cfg.DebounceSeconds) * time.Second)
	if cool := t.lastOK.Add(time.Duration(t.cfg.MinIntervalSeconds) * time.Second); cool.After(next) {
		return cool
	}
	return next
}

func (t *fbzOrganizerTrigger) snapshot() (fbzOrganizerConfig, fbzOrganizerStatus) {
	t.mu.Lock()
	defer t.mu.Unlock()
	status := t.status
	status.PendingEvents = t.events
	status.NextTriggerAt = formatSQLiteTime(t.nextLocked())
	return t.cfg, status
}

func (t *fbzOrganizerTrigger) setConfig(cfg fbzOrganizerConfig) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cfg = cfg
	if !cfg.Enabled {
		t.events = 0
		if t.autoStop != nil {
			t.autoStop()
		}
	}
	t.signal()
}

func (t *fbzOrganizerTrigger) loop() {
	defer t.wg.Done()
	for {
		t.mu.Lock()
		next := t.nextLocked()
		if !next.IsZero() && !time.Now().Before(next) {
			ctx, cancel := context.WithTimeout(t.ctx, 20*time.Second)
			cfg, source := t.cfg, t.source
			t.events, t.running, t.autoStop = 0, true, cancel
			t.mu.Unlock()
			result, err := t.scan(ctx, cfg)
			cancel()
			t.finish(source, result, err)
			continue
		}
		t.mu.Unlock()

		var timer *time.Timer
		var due <-chan time.Time
		if !next.IsZero() {
			timer = time.NewTimer(time.Until(next))
			due = timer.C
		}
		select {
		case <-t.ctx.Done():
		case <-t.wake:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
		if t.ctx.Err() != nil {
			return
		}
	}
}

func (t *fbzOrganizerTrigger) scanNow(request context.Context) (emby.FBZOrganizerScanResult, error) {
	if err := request.Err(); err != nil {
		return emby.FBZOrganizerScanResult{}, err
	}
	t.mu.Lock()
	if t.stopped || t.ctx.Err() != nil {
		t.mu.Unlock()
		return emby.FBZOrganizerScanResult{}, errOrganizerUnavailable
	}
	if t.running {
		t.mu.Unlock()
		return emby.FBZOrganizerScanResult{}, errOrganizerBusy
	}
	cfg := t.cfg
	t.running = true
	t.wg.Add(1)
	t.mu.Unlock()
	defer t.wg.Done()

	ctx, cancel := context.WithTimeout(t.ctx, 20*time.Second)
	defer cancel()
	stop := context.AfterFunc(request, cancel)
	defer stop()
	result, err := t.scan(ctx, cfg)
	t.finish("admin", result, err)
	return result, err
}

func (t *fbzOrganizerTrigger) finish(source string, result emby.FBZOrganizerScanResult, err error) {
	t.mu.Lock()
	t.running, t.autoStop = false, nil
	t.status.LastSource = source
	if err != nil {
		t.status.LastError = err.Error()
	} else {
		t.lastOK = time.Now()
		t.status.LastTriggeredAt = formatSQLiteTime(t.lastOK)
		t.status.LastJobID = string(result.JobID)
		t.status.LastError = ""
	}
	t.mu.Unlock()
	t.signal()
	if err != nil && t.logger != nil {
		t.logger.Warn("FBZ 整理扫描未确认入队", "source", source, "error", err.Error())
	}
}

func (t *fbzOrganizerTrigger) scan(ctx context.Context, cfg fbzOrganizerConfig) (emby.FBZOrganizerScanResult, error) {
	var result emby.FBZOrganizerScanResult
	if t.client == nil {
		return result, errOrganizerUnavailable
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if t.dryRun != nil && t.dryRun(ctx) {
		return result, errOrganizerDryRun
	}
	mappingID := cfg.MappingID
	if mappingID == "" {
		items, err := t.client.ListFBZOrganizerMappings(ctx)
		if err != nil {
			return result, err
		}
		count := 0
		for _, item := range items {
			if item.Enabled && item.SourceMode == "cloud115" {
				mappingID = string(item.ID)
				count++
			}
		}
		if count != 1 {
			return result, fmt.Errorf("找到 %d 个已启用的 cloud115 整理映射，请在管理端指定映射", count)
		}
		if t.dryRun != nil && t.dryRun(ctx) {
			return result, errOrganizerDryRun
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	return t.client.TriggerFBZOrganizerScan(ctx, mappingID)
}
