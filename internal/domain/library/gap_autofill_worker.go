package library

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/cloud115"
)

type gapAutoFillConfig struct {
	Enabled              bool `json:"enabled"`
	EndedOnly            bool `json:"ended_only"`
	PTFallbackEnabled    bool `json:"pt_fallback_enabled"`
	MaxPTPushPerRun      int  `json:"max_pt_push_per_run"`
	IntervalMinutes      int  `json:"interval_minutes"`
	MaxSeriesPerRun      int  `json:"max_series_per_run"`
	WaitingCooldownHours int  `json:"waiting_cooldown_hours"`
	AiringBackoffHours   int  `json:"airing_backoff_hours"`
	EndedBackoffHours    int  `json:"ended_backoff_hours"`
	MaxRetries           int  `json:"max_retries"`
	NotifyEnabled        bool `json:"notify_enabled"`
}

func defaultGapAutoFillConfig() gapAutoFillConfig {
	return gapAutoFillConfig{
		EndedOnly:            true,
		PTFallbackEnabled:    true,
		MaxPTPushPerRun:      5,
		IntervalMinutes:      30,
		MaxSeriesPerRun:      10,
		WaitingCooldownHours: 6,
		AiringBackoffHours:   12,
		EndedBackoffHours:    72,
		MaxRetries:           2,
		NotifyEnabled:        true,
	}
}

func (c gapAutoFillConfig) validate() error {
	if c.IntervalMinutes < 10 || c.IntervalMinutes > 1440 || c.MaxSeriesPerRun < 1 || c.MaxSeriesPerRun > 50 ||
		c.WaitingCooldownHours < 1 || c.WaitingCooldownHours > 8760 || c.AiringBackoffHours < 1 || c.AiringBackoffHours > 8760 ||
		c.EndedBackoffHours < 1 || c.EndedBackoffHours > 8760 || c.MaxRetries < 0 || c.MaxRetries > 100 ||
		c.MaxPTPushPerRun < 0 || c.MaxPTPushPerRun > 50 {
		return errors.New("巡检间隔须为 10–1440 分钟，每轮 1–50 部，PT 推送上限 0–50，冷却 1–8760 小时，重试 0–100 次")
	}
	return nil
}

// applyGapAutoFillConfigJSON decodes partial JSON onto base while preserving
// default-on semantics when new fields (ended_only, pt_fallback_enabled,
// max_pt_push_per_run) are omitted or null in legacy persisted JSON.
func applyGapAutoFillConfigJSON(base gapAutoFillConfig, raw []byte) (gapAutoFillConfig, error) {
	var patch struct {
		Enabled              *bool `json:"enabled"`
		EndedOnly            *bool `json:"ended_only"`
		PTFallbackEnabled    *bool `json:"pt_fallback_enabled"`
		MaxPTPushPerRun      *int  `json:"max_pt_push_per_run"`
		IntervalMinutes      *int  `json:"interval_minutes"`
		MaxSeriesPerRun      *int  `json:"max_series_per_run"`
		WaitingCooldownHours *int  `json:"waiting_cooldown_hours"`
		AiringBackoffHours   *int  `json:"airing_backoff_hours"`
		EndedBackoffHours    *int  `json:"ended_backoff_hours"`
		MaxRetries           *int  `json:"max_retries"`
		NotifyEnabled        *bool `json:"notify_enabled"`
	}
	if err := json.Unmarshal(raw, &patch); err != nil {
		return base, err
	}
	if patch.Enabled != nil {
		base.Enabled = *patch.Enabled
	}
	if patch.EndedOnly != nil {
		base.EndedOnly = *patch.EndedOnly
	}
	if patch.PTFallbackEnabled != nil {
		base.PTFallbackEnabled = *patch.PTFallbackEnabled
	}
	if patch.MaxPTPushPerRun != nil {
		base.MaxPTPushPerRun = *patch.MaxPTPushPerRun
	}
	if patch.IntervalMinutes != nil {
		base.IntervalMinutes = *patch.IntervalMinutes
	}
	if patch.MaxSeriesPerRun != nil {
		base.MaxSeriesPerRun = *patch.MaxSeriesPerRun
	}
	if patch.WaitingCooldownHours != nil {
		base.WaitingCooldownHours = *patch.WaitingCooldownHours
	}
	if patch.AiringBackoffHours != nil {
		base.AiringBackoffHours = *patch.AiringBackoffHours
	}
	if patch.EndedBackoffHours != nil {
		base.EndedBackoffHours = *patch.EndedBackoffHours
	}
	if patch.MaxRetries != nil {
		base.MaxRetries = *patch.MaxRetries
	}
	if patch.NotifyEnabled != nil {
		base.NotifyEnabled = *patch.NotifyEnabled
	}
	return base, nil
}

type gapAutoFillLibraryCheckFailure struct {
	SeriesID string `json:"series_id"`
	Reason   string `json:"reason"`
}

type gapAutoFillRun struct {
	halt                     bool
	hdhiveInsufficientPoints bool
	tgSearch                 resources.Searcher
	tgAmbiguousTitles        map[string]bool
	fromTGMonitor            bool
	hhkan                    *hhkanGapRun
	Started                  time.Time `json:"started_at"`
	Finished                 time.Time `json:"finished_at"`
	DryRun                   bool      `json:"dry_run"`
	Series                   int       `json:"series"`
	Eligible                 int       `json:"eligible"`
	Completed                int       `json:"completed"`
	Aiying                   int       `json:"aiying"`
	HDHive                   int       `json:"hdhive"`
	TG                       int       `json:"tg"`
	HHKan                    int       `json:"hhkan"`
	Mikan                    int       `json:"mikan"`
	OtherSources             int       `json:"other_sources"`
	PT                       int       `json:"pt"`
	OngoingSkipped           int       `json:"ongoing_skipped"`
	SubscriptionSeasons      int       `json:"subscription_seasons_skipped"`
	Waiting                  int       `json:"waiting_library"`
	NoResource               int       `json:"no_resource"`
	Manual                   int       `json:"manual_required"`
	Limit                    string    `json:"limit_reason,omitempty"`
	Error                    string    `json:"error,omitempty"`
	NoticeError              bool      `json:"notice_error,omitempty"`

	ProviderIssues map[string]resources.Code `json:"provider_issues,omitempty"`

	LibraryCheckFailures []gapAutoFillLibraryCheckFailure `json:"library_check_failures,omitempty"`
}

type gapAutoFillWorker struct {
	mu                sync.Mutex
	root              context.Context
	stop              context.CancelFunc
	loopDone, runDone chan struct{}
	wake              chan struct{}
	next              time.Time
	cursor            string
	transferHDHive    func(context.Context, map[string]any) (map[string]any, error)
	hdhiveCoverage    func(resources.Query, map[string]any) ([]int, bool)
	hdhiveDryRun      func(context.Context) bool
	hdhivePointsLimit func(context.Context) *int
	tgSource          func(context.Context) (resources.Searcher, error)
	transferTG        func(context.Context, resources.TGRelease) (map[string]any, error)
	notify            func(context.Context, string) error
	hhkanSource       func(context.Context) (resources.HHKanGapSearch, error)
	transferHHKan     func(context.Context, string) (map[string]any, error)
	hhkanIngest       func(string)
	pipeline          *GapResourcePipeline
	ptFallback        *GapPTFallback
}

// GapPTCandidate represents a validated PT torrent candidate returned by the Tier 2 fallback.
type GapPTCandidate struct {
	SiteID         int64
	SiteName       string
	TorrentID      string
	Title          string
	Subtitle       string
	DownloadURL    string
	DownloadMethod string
	MagnetURL      string
	GUID           string
	InfoHash       string
	SizeBytes      int64
	Season         int
	Episodes       []int
	FullSeason     bool
	RuleScore      float64
	IsFree         bool
	Seeders        int
}

// GapPTFallback connects Tier 2 PT search and downloader push to gap autofill.
type GapPTFallback struct {
	EffectiveMaxPush func(ctx context.Context, cfgMax int) int
	Search           func(ctx context.Context, q resources.Query, existingMarkKeys map[string]bool) ([]GapPTCandidate, resources.Code)
	Push             func(ctx context.Context, q resources.Query, cand GapPTCandidate, coverage []int) (pushed bool, duplicate bool, err error)
}

// GapResourcePipeline uses the subscription center's source order and transfer path.
type GapResourcePipeline struct {
	Sources  func(context.Context) ([]string, error)
	Search   func(context.Context, resources.Query, string) ([]map[string]any, resources.Code)
	Coverage func(resources.Query, string, map[string]any) ([]int, bool)
	Transfer func(context.Context, resources.Query, string, map[string]any, []int) (map[string]any, error)
}

func (s *Service) AttachGapResourcePipeline(p GapResourcePipeline) {
	s.autoFill.mu.Lock()
	s.autoFill.pipeline = &p
	s.autoFill.mu.Unlock()
}

func (s *Service) AttachGapPTFallback(fb GapPTFallback) {
	s.autoFill.mu.Lock()
	s.autoFill.ptFallback = &fb
	s.autoFill.mu.Unlock()
}

func (s *Service) gapPipeline() *GapResourcePipeline {
	s.autoFill.mu.Lock()
	p := s.autoFill.pipeline
	s.autoFill.mu.Unlock()
	return p
}

func (s *Service) gapPTFallback() *GapPTFallback {
	s.autoFill.mu.Lock()
	fb := s.autoFill.ptFallback
	s.autoFill.mu.Unlock()
	return fb
}

// AttachGapAutoFill wires the provider and notification adapters before startup.
func (s *Service) AttachGapAutoFill(transfer func(context.Context, map[string]any) (map[string]any, error),
	coverage func(resources.Query, map[string]any) ([]int, bool), hdhiveDryRun func(context.Context) bool,
	hdhivePointsLimit func(context.Context) *int, notice func(context.Context, string) error) {
	s.autoFill.transferHDHive, s.autoFill.hdhiveCoverage = transfer, coverage
	s.autoFill.hdhiveDryRun, s.autoFill.hdhivePointsLimit, s.autoFill.notify = hdhiveDryRun, hdhivePointsLimit, notice
}

func (s *Service) StartGapAutoFillWorker(ctx context.Context) {
	w := &s.autoFill
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.root != nil {
		return
	}
	w.root, w.stop = context.WithCancel(ctx)
	w.loopDone, w.wake = make(chan struct{}), make(chan struct{}, 1)
	go s.gapAutoFillLoop(w.root, w.loopDone, w.wake)
}

func (s *Service) StopGapAutoFillWorker() {
	w := &s.autoFill
	w.mu.Lock()
	if w.stop == nil {
		w.mu.Unlock()
		return
	}
	w.stop()
	loop, run := w.loopDone, w.runDone
	w.mu.Unlock()
	<-loop
	if run != nil {
		<-run
	}
}

func (s *Service) gapAutoFillLoop(ctx context.Context, done chan struct{}, wake <-chan struct{}) {
	w := &s.autoFill
	defer close(done)
	defer func() { w.mu.Lock(); w.next = time.Time{}; w.mu.Unlock() }()
	for ctx.Err() == nil {
		cfg, err := s.loadGapAutoFillConfig(ctx)
		var next time.Time
		delay := time.Minute
		if err == nil && cfg.Enabled {
			delay = time.Duration(cfg.IntervalMinutes) * time.Minute
			next = s.nowFn().Add(delay)
		}
		w.mu.Lock()
		w.next = next
		w.mu.Unlock()
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
		case <-wake:
		case <-timer.C:
			if !next.IsZero() {
				w.mu.Lock()
				w.next = time.Time{}
				w.mu.Unlock()
				_ = s.WithGapRunSlot(ctx, func(runCtx context.Context) {
					if cfg, err := s.loadGapAutoFillConfig(runCtx); err == nil && cfg.Enabled {
						s.executeGapAutoFill(runCtx, cfg, false)
					}
				})
			}
		}
		timer.Stop()
	}
}

var errGapAutoFillBusy = errors.New("已有一轮缺集巡检正在运行")

type gapRunSlotKey struct{}

func (s *Service) beginGapAutoFillRun() (context.Context, func(), error) {
	w := &s.autoFill
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.root == nil || w.root.Err() != nil || s.dbWriter == nil {
		return nil, nil, ErrDependencyNotConfigured
	}
	if w.runDone != nil {
		return nil, nil, errGapAutoFillBusy
	}
	w.runDone = make(chan struct{})
	return context.WithValue(w.root, gapRunSlotKey{}, gapRunSlotOwner{svc: s, done: w.runDone}), func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		close(w.runDone)
		w.runDone = nil
	}, nil
}

type gapRunSlotOwner struct {
	svc  *Service
	done chan struct{}
}

func (s *Service) ownsGapRunSlot(ctx context.Context) bool {
	if s == nil || ctx == nil {
		return false
	}
	owner, ok := ctx.Value(gapRunSlotKey{}).(gapRunSlotOwner)
	if !ok || owner.svc != s || owner.done == nil {
		return false
	}
	s.autoFill.mu.Lock()
	owns := owner.done == s.autoFill.runDone
	s.autoFill.mu.Unlock()
	return owns
}

// WithGapRunSlot queues subscription work behind the current gap or subscription
// run. Same-owner re-entrant calls run immediately without waiting on themselves,
// and the channel signals completion without holding the mutex during I/O.
func (s *Service) WithGapRunSlot(ctx context.Context, run func(context.Context)) error {
	if s.ownsGapRunSlot(ctx) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		run(ctx)
		return ctx.Err()
	}
	for {
		root, finish, err := s.beginGapAutoFillRun()
		if err == nil {
			defer finish()
			runCtx, cancel := context.WithCancel(context.WithValue(ctx, gapRunSlotKey{}, root.Value(gapRunSlotKey{})))
			defer cancel()
			stop := context.AfterFunc(root, cancel)
			defer stop()
			if runCtx.Err() != nil {
				return runCtx.Err()
			}
			run(runCtx)
			return runCtx.Err()
		}
		if !errors.Is(err, errGapAutoFillBusy) {
			return err
		}
		s.autoFill.mu.Lock()
		done := s.autoFill.runDone
		s.autoFill.mu.Unlock()
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func (s *Service) gapAutoFillDryRun(ctx context.Context, requested bool) bool {
	if requested || s.dryRun || (s.aiyingTransfers != nil && s.aiyingTransfers.IsCloud115DryRun(ctx)) {
		return true
	}
	if s.gapPipeline() != nil {
		return false
	}
	router := s.resourceRouter
	if router == nil || s.autoFill.hdhiveDryRun == nil || !s.autoFill.hdhiveDryRun(ctx) {
		return false
	}
	if s.autoFill.tgSource != nil && s.autoFill.transferTG != nil {
		if search, err := s.autoFill.tgSource(ctx); err == nil && search != nil {
			return false
		}
	}
	if s.autoFill.hhkanSource != nil && s.autoFill.transferHHKan != nil {
		if search, err := s.autoFill.hhkanSource(ctx); err == nil && search != nil {
			return false
		}
	}
	order := resources.DefaultOrder
	if router.Order != nil {
		order = router.Order(ctx)
	}
	switch order {
	case "hdhive_only":
		return true
	case "aiying_only":
		return false
	default:
		return router.Aiying == nil || s.aiyingTransfers == nil || !s.aiyingTransfers.AiyingReady(ctx)
	}
}

func (s *Service) executeGapAutoFill(ctx context.Context, cfg gapAutoFillConfig, dry bool) gapAutoFillRun {
	return s.executeGapAutoFillSelection(ctx, cfg, dry, "", nil)
}

func (s *Service) executeGapAutoFillSelection(ctx context.Context, cfg gapAutoFillConfig, dry bool, seriesID string, season *int) gapAutoFillRun {
	dry = s.gapAutoFillDryRun(ctx, dry)
	run := gapAutoFillRun{Started: s.nowFn().UTC(), DryRun: dry}
	if err := s.inspectGapAutoFillSelection(ctx, cfg, &run, seriesID, season); err != nil {
		run.Error = "巡检未完成，请检查缺集数据、服务器连接与数据库"
		if errors.Is(err, errGapCacheEmpty) {
			run.Error = errGapCacheEmpty.Error()
		}
		if ctx.Err() != nil {
			run.Error = "巡检已取消"
		}
		if s.logger != nil {
			s.logger.Warn("gap autofill stopped", "error", run.Error)
		}
	}
	run.Finished = s.nowFn().UTC()
	if dry {
		return run
	}

	s.notifyGapAutoFill(ctx, cfg, &run)

	writeCtx, cancel := gapDBContext(ctx)
	defer cancel()
	if err := s.recordGapAutoFillRun(writeCtx, run); err != nil {
		run.Error = "巡检历史保存失败"
		if s.logger != nil {
			s.logger.Warn("gap autofill history write failed")
		}
	}
	s.logHHKanGapSummary(&run)
	return run
}

// The scheduled and manual paths hold the run slot through notification and history writes.
func (s *Service) notifyGapAutoFill(ctx context.Context, cfg gapAutoFillConfig, run *gapAutoFillRun) {
	progress := run.Aiying+run.HDHive+run.TG+run.HHKan+run.Mikan+run.OtherSources+run.PT+run.Waiting+run.Manual > 0
	notify := cfg.NotifyEnabled && s.autoFill.notify != nil
	if !progress && (!notify || run.Limit == "") {
		return
	}
	stateCtx, cancel := gapDBContext(ctx)
	defer cancel()
	var window gapAutoFillLimitNotice
	if progress {
		if err := s.clearGapAutoFillLimitNotice(stateCtx); err != nil {
			run.NoticeError = true
			if s.logger != nil {
				s.logger.Warn("gap autofill limit notice state clear failed")
			}
		}
	} else {
		deadline := s.gapAutoFillLimitDeadline(run.Limit, run.Finished)
		if !deadline.IsZero() {
			window = gapAutoFillLimitNotice{
				Reason: run.Limit, SuppressUntil: deadline.UTC(),
			}
			var previous gapAutoFillLimitNotice
			if err := s.readGapAutoFillKV(stateCtx, gapAutoFillLimitNoticeKey, &previous); err != nil {
				run.NoticeError = true
				if s.logger != nil {
					s.logger.Warn("gap autofill limit notice state read failed")
				}
				return
			}
			if previous.Reason == window.Reason && previous.SuppressUntil.Equal(window.SuppressUntil) {
				return
			}
		}
	}
	if !notify {
		return
	}
	noticeCtx, cancelNotice := gapDBContext(ctx)
	defer cancelNotice()
	message := fmt.Sprintf("缺集巡检：检查 %d 部，爱影转存 %d 次，影巢转存 %d 次，TG 转存 %d 次，好好看离线 %d 次，%d 集待入库，%d 集需人工核对。",
		run.Series, run.Aiying, run.HDHive, run.TG, run.HHKan, run.Waiting, run.Manual)
	if run.Mikan > 0 {
		message += fmt.Sprintf("蜜柑离线 %d 次。", run.Mikan)
	}
	if run.OtherSources > 0 {
		message += fmt.Sprintf("其他资源源转存 %d 次。", run.OtherSources)
	}
	if run.PT > 0 {
		message += fmt.Sprintf("PT 推送 %d 次。", run.PT)
	}
	if run.OngoingSkipped > 0 {
		message += fmt.Sprintf("跳过连载 %d 部。", run.OngoingSkipped)
	}
	if run.Limit == resources.HDHive+":"+string(resources.InsufficientPoints) {
		message += "部分资源因影巢积分不足已跳过付费解锁（仅尝试免费资源）。"
	} else if run.Limit != "" {
		message += "部分搜索因配额、限流或积分限制而跳过。"
	}
	if err := s.autoFill.notify(noticeCtx, message); err != nil {
		run.NoticeError = true
		return
	}
	if !progress && !window.SuppressUntil.IsZero() {
		writeCtx, cancelWrite := gapDBContext(ctx)
		defer cancelWrite()
		if err := s.writeKVMap(writeCtx, gapAutoFillLimitNoticeKey, window); err != nil {
			run.NoticeError = true
			if s.logger != nil {
				s.logger.Warn("gap autofill limit notice state write failed")
			}
		}
	}
}

func (s *Service) gapAutoFillLimitDeadline(reason string, now time.Time) time.Time {
	if source, ok := s.aiyingTransfers.(interface {
		AiyingBackoff() (resources.Code, time.Time)
	}); ok && strings.HasPrefix(reason, resources.Aiying+":") {
		code, until := source.AiyingBackoff()
		if (code == resources.RateLimited || code == resources.MonthlyQuotaExhausted) && reason == resources.Aiying+":"+string(code) && until.After(now) {
			return until
		}
	}
	// Transient rate-limits that already expired before the run finished should
	// not fall through to the daily midnight suppression window.
	if strings.HasSuffix(reason, ":"+string(resources.RateLimited)) {
		return time.Time{}
	}
	// Keep quota/points notices deduplicated per day, independently of provider retry timing.
	local := now.In(time.FixedZone("Asia/Shanghai", 8*3600))
	return time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, local.Location())
}

type gapAutoFillSeries struct {
	seasons map[int][]GapRecord
}

func (s *Service) inspectGapAutoFill(ctx context.Context, cfg gapAutoFillConfig, run *gapAutoFillRun) error {
	return s.inspectGapAutoFillSelection(ctx, cfg, run, "", nil)
}

func gapSeriesStateFromRows(rows []GapRecord) string {
	hasEnded := false
	for _, row := range rows {
		switch effectiveGapSeriesState(row.SeriesState, row.SeriesStatus) {
		case "ongoing":
			return "ongoing"
		case "ended":
			hasEnded = true
		}
	}
	if hasEnded {
		return "ended"
	}
	return ""
}

func isGapSeriesEnded(rows []GapRecord) bool {
	return gapSeriesStateFromRows(rows) == "ended"
}

func (s *Service) inspectGapAutoFillSelection(ctx context.Context, cfg gapAutoFillConfig, run *gapAutoFillRun, seriesID string, selectedSeason *int) error {
	pipeline := s.gapPipeline()
	ptFallback := s.gapPTFallback()
	var providers []string
	if pipeline != nil {
		var err error
		providers, err = pipeline.Sources(ctx)
		if err != nil {
			return err
		}
	}
	if pipeline == nil && !run.DryRun && s.autoFill.tgSource != nil && s.autoFill.transferTG != nil {
		search, err := s.autoFill.tgSource(ctx)
		if err != nil {
			search = func(context.Context, resources.Query) ([]map[string]any, error) { return nil, resources.Failed }
		}
		run.tgSearch = search
	}
	enabled := map[string]bool{}
	if err := s.readGapAutoFillKV(ctx, "gaps_auto_fill", &enabled); err != nil {
		return err
	}
	native := s.nativeGaps(ctx)
	rows, err := s.gapAutoFillRows(ctx, native, run.DryRun)
	if err != nil {
		return err
	}
	if run.tgSearch != nil || pipeline != nil {
		run.tgAmbiguousTitles = map[string]bool{}
		idsByTitle := map[string]string{}
		for _, row := range rows {
			title := resources.TGTitleKey(row.SeriesName)
			if previous, ok := idsByTitle[title]; ok && previous != row.SeriesID {
				run.tgAmbiguousTitles[title] = true
			}
			idsByTitle[title] = row.SeriesID
		}
	}
	if pipeline == nil {
		s.prepareHHKanGapRun(ctx, run, rows)
	}
	owned, err := s.activeGapSubscriptions(ctx)
	if err != nil {
		return err
	}
	states, err := s.gapAutoFillStates(ctx)
	if err != nil {
		return err
	}
	marks, err := s.ListTransferMarks(ctx)
	if err != nil {
		return err
	}
	markKeys := make(map[string]bool, len(marks))
	hdhiveMarks := make(map[string]GapTransferMark)
	for _, mark := range marks {
		if strings.HasPrefix(mark.ResourceKey, "autofill:hdhive:") {
			hdhiveMarks[mark.ResourceKey] = mark
			if len(mark.EpisodeNumbers) == 0 {
				markKeys[mark.ResourceKey] = true
			}
			continue
		}
		markKeys[mark.ResourceKey] = true
		if run.hhkan != nil && mark.Status != "failed" {
			if key := resources.HHKanOfflineKey(strings.TrimPrefix(mark.ResourceKey, "hhkan:mag:")); key != "" {
				markKeys[key] = true
			}
		}
	}
	seriesEnded := map[string]bool{}
	if seriesID == "" && cfg.EndedOnly {
		rowsBySeries := make(map[string][]GapRecord)
		for _, row := range rows {
			if !safeGapIDRe.MatchString(row.SeriesID) || row.SeasonNumber < 0 || row.EpisodeNumber < 1 {
				continue
			}
			rowsBySeries[row.SeriesID] = append(rowsBySeries[row.SeriesID], row)
		}
		for sid, sRows := range rowsBySeries {
			seriesEnded[sid] = isGapSeriesEnded(sRows)
		}
	}
	skippedOngoing := map[string]bool{}
	series := make(map[string]*gapAutoFillSeries)
	seen := make(map[gapEpisodeKey]bool, len(rows))
	for _, row := range rows {
		active, explicit := enabled[row.SeriesID]
		if !explicit {
			active = enabled["_all"]
		}
		if seriesID != "" && (row.SeriesID != seriesID || selectedSeason != nil && row.SeasonNumber != *selectedSeason) {
			continue
		}
		if (!active && seriesID == "") || !safeGapIDRe.MatchString(row.SeriesID) || row.SeasonNumber < 0 || row.EpisodeNumber < 1 {
			continue
		}
		if seriesID == "" && cfg.EndedOnly && !seriesEnded[row.SeriesID] {
			if row.Status == 0 && states[episodeKey(row)].status != gapCompleted && !skippedOngoing[row.SeriesID] {
				skippedOngoing[row.SeriesID] = true
				run.OngoingSkipped++
			}
			continue
		}
		if series[row.SeriesID] == nil {
			series[row.SeriesID] = &gapAutoFillSeries{seasons: map[int][]GapRecord{}}
		}
		series[row.SeriesID].seasons[row.SeasonNumber] = append(series[row.SeriesID].seasons[row.SeasonNumber], row)
		seen[episodeKey(row)] = true
	}

	if !run.DryRun {
		for key, state := range states {
			if seriesID != "" && (key.series != seriesID || selectedSeason != nil && key.season != *selectedSeason) {
				continue
			}
			if seen[key] || (state.status != gapWaiting && state.status != gapManual && state.status != gapHHKanPending) {
				continue
			}
			if seriesID == "" && cfg.EndedOnly {
				if isEnded, present := seriesEnded[key.series]; present && !isEnded {
					continue
				}
			}
			if series[key.series] == nil {
				series[key.series] = &gapAutoFillSeries{seasons: map[int][]GapRecord{}}
			}
			pending := series[key.series]
			pending.seasons[key.season] = append(pending.seasons[key.season], GapRecord{SeriesID: key.series, SeasonNumber: key.season, EpisodeNumber: key.episode, Status: 1})
		}
	}
	ids := make([]string, 0, len(series))
	for id := range series {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if !run.DryRun && seriesID == "" {
		start, _ := slices.BinarySearch(ids, s.autoFill.cursor)
		if start < len(ids) && ids[start] == s.autoFill.cursor {
			start++
		}
		ids = append(slices.Clone(ids[start:]), ids[:start]...)
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !run.halt && run.Series >= cfg.MaxSeriesPerRun {
			break
		}
		show := series[id]
		var seasons []int
		idsBySeason := make(map[int]int, len(show.seasons))
		var nativeID int
		for season, seasonRows := range show.seasons {
			if slices.ContainsFunc(seasonRows, func(row GapRecord) bool {
				st := states[episodeKey(row)]
				// Expired waits and manual states can be reconciled against the live library.
				if !run.DryRun && (st.status == gapWaiting || st.status == gapManual || st.status == gapHHKanPending) {
					return true
				}
				if run.halt {
					return false
				}
				return gapCandidate(row, run.Started) && !gapManualMark(marks, row) && st.status != gapCompleted &&
					(st.status == gapManual || st.until <= run.Started.Unix())
			}) {
				tmdbID := gapRowsTMDBID(seasonRows)
				if tmdbID == 0 && native && len(owned) > 0 {
					if nativeID == 0 {
						nativeID = s.fbzSeriesTMDBID(ctx, id)
					}
					tmdbID = nativeID
				}
				if isGapSeasonOwned(owned, tmdbID, season) {
					run.SubscriptionSeasons++
					continue
				}
				idsBySeason[season] = tmdbID
				seasons = append(seasons, season)
			}
		}
		if len(seasons) == 0 {
			continue
		}
		if !run.halt {
			if !run.DryRun && seriesID == "" {
				s.autoFill.cursor = id
			}
			run.Series++
		}
		slices.Sort(seasons)

		present := map[gapEpisodeKey]bool{}
		if !run.DryRun {
			checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			err = s.forEachEmbyItemPage(checkCtx, EmbyItemQuery{ParentID: id, SeriesID: id, IncludeTypes: []string{"Episode"}, Recursive: true},
				func(items []EmbyMediaItem) error {
					for _, item := range items {
						if item.SeriesID == id && !strings.EqualFold(item.LocationType, "Virtual") && strings.EqualFold(item.Type, "Episode") && item.IndexNumber > 0 {
							present[gapEpisodeKey{id, item.ParentIndexNumber, item.IndexNumber}] = true
						}
					}
					return nil
				})
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				reason := "inventory_check_failed"
				switch {
				case errors.Is(err, context.DeadlineExceeded):
					reason = "inventory_check_timeout"
				case errors.Is(err, ErrDependencyNotConfigured):
					reason = "media_server_unconfigured"
				}
				run.LibraryCheckFailures = append(run.LibraryCheckFailures, gapAutoFillLibraryCheckFailure{SeriesID: id, Reason: reason})
				if s.logger != nil {
					s.logger.Warn("gap autofill skipped series", "series_id", id, "reason", reason)
				}
				continue
			}
		}
		var year int
		var originalTitle string
		if (pipeline != nil || ptFallback != nil) && s.emby != nil {
			detailCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if item, err := s.emby.GetItemDetail(detailCtx, id); err == nil && item != nil {
				year = item.ProductionYear
				originalTitle = strings.TrimSpace(item.OriginalTitle)
				for _, season := range seasons {
					if idsBySeason[season] == 0 {
						idsBySeason[season] = extractTMDBID(item.ProviderIDs)
					}
				}
			}
			cancel()
		}
		for _, season := range seasons {
			if isGapSeasonOwned(owned, idsBySeason[season], season) {
				run.SubscriptionSeasons++
				continue
			}
			if err := s.fillGapSeason(ctx, cfg, run, show.seasons[season], native, present, states, marks, markKeys, hdhiveMarks, providers, idsBySeason[season], year, originalTitle); err != nil {
				return err
			}
		}
	}
	return nil
}

func gapCandidate(row GapRecord, now time.Time) bool {
	air := gapAirDate(row.AirDate)
	return row.Status == 0 && !strings.EqualFold(strings.TrimSpace(row.AirDate), "unaired") && (air.IsZero() || !air.After(now))
}

func gapAirDate(raw string) time.Time {
	if stamp, err := time.Parse(time.RFC3339, raw); err == nil {
		return stamp
	}
	stamp, _ := time.ParseInLocation(time.DateOnly, raw, time.FixedZone("Asia/Shanghai", 8*3600))
	return stamp
}

func gapManualMark(marks []GapTransferMark, row GapRecord) bool {
	for _, m := range marks {
		switch m.Status {
		case "marked", "transferred", "submitted", "waiting", "aiying_pending", "autofill_tg_pending", "subscription_pending", "subscription_waiting":
		default:
			continue
		}
		if m.SeriesID == row.SeriesID && (m.SeasonNumber == row.SeasonNumber || m.SeasonNumber < 0) &&
			(len(m.EpisodeNumbers) == 0 || slices.Contains(m.EpisodeNumbers, row.EpisodeNumber)) {
			return true
		}
	}
	return false
}

func isGapMagnetOnlyProvider(provider string) bool {
	return provider == resources.HHKan || provider == resources.Mikan
}

func isGapOfflineCandidate(provider string, item map[string]any) bool {
	if isGapMagnetOnlyProvider(provider) {
		return true
	}
	panType, _ := item["pan_type"].(string)
	if panType == "" {
		panType, _ = item["resource_kind"].(string)
	}
	switch strings.ToLower(strings.TrimSpace(panType)) {
	case "magnet", "ed2k":
		return true
	}
	share, _ := item["share_url"].(string)
	magnet, _ := item["magnet"].(string)
	return strings.TrimSpace(share) == "" && strings.TrimSpace(magnet) != ""
}

func (s *Service) recordGapProviderHit(run *gapAutoFillRun, provider string) {
	switch provider {
	case resources.Aiying:
		run.Aiying++
	case resources.HDHive:
		run.HDHive++
	case resources.HHKan:
		run.HHKan++
	case resources.Mikan:
		run.Mikan++
	case resources.TGMonitor, resources.TG:
		run.TG++
	case resources.PT:
		run.PT++
	default:
		run.OtherSources++
	}
}

func (s *Service) fillGapSeason(ctx context.Context, cfg gapAutoFillConfig, run *gapAutoFillRun, rows []GapRecord, native bool,
	present map[gapEpisodeKey]bool, states map[gapEpisodeKey]gapAutoFillState, marks []GapTransferMark, markKeys map[string]bool,
	hdhiveMarks map[string]GapTransferMark, unifiedProviders []string, tmdbID, year int, originalTitle string) error {
	now := s.nowFn()
	ready := map[int]GapRecord{}
	updates := map[gapEpisodeKey]gapAutoFillState{}
	blockPack := false
	var latest time.Time
	for _, row := range rows {
		k := episodeKey(row)
		st := states[k]
		if present[k] {
			if st.status != gapCompleted {
				st.status, st.detail, st.until = gapCompleted, "", 0
				updates[k] = st
				run.Completed++
			}
			continue
		}
		if run.halt {
			continue
		}
		if !gapCandidate(row, now) || gapManualMark(marks, row) || st.status == gapManual || st.status == gapHHKanPending || st.status == gapCompleted || st.until > now.Unix() {
			blockPack = true
			continue
		}
		if st.status == gapWaiting || (st.status == gapNoResource && st.provider != "") {
			st.attempts++
			if st.attempts > cfg.MaxRetries {
				st.status, st.detail, st.until = gapManual, "超过待入库重试上限", 0
				updates[k] = st
				run.Manual++
				blockPack = true
				continue
			}
		}
		states[k] = st
		ready[row.EpisodeNumber] = row
		if air := gapAirDate(row.AirDate); air.After(latest) {
			latest = air
		}
		if tmdbID <= 0 {
			tmdbID, _ = strconv.Atoi(row.TMDBID)
		}
	}
	run.Eligible += len(ready)
	pipeline := s.gapPipeline()
	ptFallback := s.gapPTFallback()
	// Legacy router-only unit tests expect dry-run to return before searching.
	if run.DryRun && pipeline == nil && ptFallback == nil {
		return nil
	}
	if !run.DryRun {
		if _, err := s.setGapAutoFillStates(ctx, updates, false); err != nil {
			return err
		}
	}
	if len(ready) == 0 || run.halt {
		return nil
	}
	if pipeline == nil && s.resourceRouter == nil && ptFallback == nil {
		return ErrDependencyNotConfigured
	}
	base := rows[0]
	if native && tmdbID <= 0 {
		tmdbID = s.fbzSeriesTMDBID(ctx, base.SeriesID)
	}
	q := resources.Query{Automatic: true, DryRun: run.DryRun, Title: base.SeriesName, OriginalTitle: originalTitle, TMDBID: tmdbID, Year: year, SeriesID: base.SeriesID, MediaType: "tv",
		Season: base.SeasonNumber, Limit: 20}
	if pipeline == nil && s.autoFill.hdhivePointsLimit != nil {
		q.MaxUnlockPoints = s.autoFill.hdhivePointsLimit(ctx)
	}

	var router resources.MultiSourceRouter
	if pipeline == nil && s.resourceRouter != nil {
		router = *s.resourceRouter
	}
	if !run.DryRun && (s.autoFill.transferHDHive == nil || s.autoFill.hdhiveCoverage == nil || (s.autoFill.hdhiveDryRun != nil && s.autoFill.hdhiveDryRun(ctx))) {
		router.HDHive = nil
	}
	// A transfer uses the whole resource. Recheck its coverage after each submission
	// so neither explicit overlaps nor unbounded packs can duplicate a held episode.
	coverage := func(provider string, query resources.Query, item map[string]any) []int {
		if pipeline != nil {
			explicit, ok := pipeline.Coverage(query, provider, item)
			if !ok {
				return nil
			}
			return gapCoverage(explicit, ready, query.Episodes, present, query, blockPack)
		}
		if provider == resources.TG {
			release, ok := item["tg_release"].(resources.TGRelease)
			if !ok || !release.Matches(q.Title, q.Season, release.Episode) || tgGapKey(release) == "" ||
				markKeys[tgGapKey(release)] || !slices.Contains(query.Episodes, release.Episode) {
				return nil
			}
			return []int{release.Episode}
		}
		slug, _ := item["slug"].(string)
		if slug == "" {
			return nil
		}
		if provider == resources.Aiying {
			if s.aiyingTransfers == nil {
				return nil
			}
			candidate, ok := s.aiyingTransfers.AiyingCandidate(slug)
			if !ok || candidate.Season != q.Season || markKeys[aiyingTransferKey(candidate)] {
				return nil
			}
			covers := gapCoverage(candidate.Episodes, ready, query.Episodes, present, query, blockPack)
			if candidate.Through > 0 && len(candidate.Episodes) == 0 {
				covers = slices.DeleteFunc(slices.Clone(covers), func(ep int) bool { return ep > candidate.Through })
			}
			return covers
		}
		hKey := hdhiveGapKey(slug)
		if markKeys[hKey] {
			return nil
		}
		explicit, ok := s.autoFill.hdhiveCoverage(query, item)
		if !ok {
			return nil
		}
		covers := gapCoverage(explicit, ready, query.Episodes, present, query, blockPack)
		if prevMark, exists := hdhiveMarks[hKey]; exists && len(prevMark.EpisodeNumbers) > 0 {
			covers = slices.DeleteFunc(slices.Clone(covers), func(ep int) bool {
				return slices.Contains(prevMark.EpisodeNumbers, ep)
			})
		}
		return covers
	}
	accept := router.AcceptHDHive
	router.AcceptHDHive = func(query resources.Query, item map[string]any) bool {
		return (accept == nil || accept(query, item)) && len(coverage(resources.HDHive, query, item)) != 0
	}

	type deferredItem struct {
		provider string
		item     map[string]any
	}
	var deferredMagnets []deferredItem
	ranDeferredMagnets := false
	tier1Hit := false
	searched, usable, transient, searchFailed, allBlocked := false, false, false, false, true
	var limit string
	var noResourceDetail string
	var providers []string
	if pipeline != nil {
		providers = unifiedProviders
	} else if s.resourceRouter != nil {
		providers = router.OrderedProviders(ctx)
	}
	if !run.DryRun && run.tgSearch != nil && !run.tgAmbiguousTitles[resources.TGTitleKey(q.Title)] {
		providers = append(providers, resources.TG)
	}

	tryCandidate := func(provider string, item map[string]any) (held bool, issue resources.Code, err error) {
		q.Episodes = gapReadyEpisodes(ready)
		covers := coverage(provider, q, item)
		if len(covers) == 0 {
			return false, "", nil
		}
		if provider == resources.HDHive && run.hdhiveInsufficientPoints && !resources.HDHiveCandidateFreeOrDirect(item) {
			return false, resources.InsufficientPoints, nil
		}
		if run.DryRun {
			for _, episode := range covers {
				delete(ready, episode)
			}
			blockPack = true
			tier1Hit = true
			s.recordGapProviderHit(run, provider)
			return true, "", nil
		}
		held, issue, err = s.submitGapAutoFill(ctx, cfg, run, q, provider, item, covers, ready, states, markKeys, hdhiveMarks)
		if err != nil {
			return false, "", err
		}
		if held {
			for _, episode := range covers {
				delete(ready, episode)
			}
			blockPack = true
			tier1Hit = true
		}
		return held, issue, nil
	}

	drainDeferredMagnets := func() error {
		if ranDeferredMagnets || len(deferredMagnets) == 0 || len(ready) == 0 {
			return nil
		}
		ranDeferredMagnets = true
		for _, entry := range deferredMagnets {
			if len(ready) == 0 {
				break
			}
			_, issue, err := tryCandidate(entry.provider, entry.item)
			if err != nil {
				return err
			}
			if issue != "" && issue != resources.TGShareInvalid {
				if run.ProviderIssues == nil {
					run.ProviderIssues = make(map[string]resources.Code)
				}
				run.ProviderIssues[entry.provider] = issue
				if issue.IsThrottle() {
					transient = true
					if limit == "" {
						limit = entry.provider + ":" + string(issue)
					}
					break
				}
			}
		}
		return nil
	}

	for _, provider := range providers {
		if isGapMagnetOnlyProvider(provider) && !ranDeferredMagnets {
			if err := drainDeferredMagnets(); err != nil {
				return err
			}
			if len(ready) == 0 {
				return nil
			}
		}
		if (provider == resources.TGMonitor || provider == resources.HHKan) && run.tgAmbiguousTitles[resources.TGTitleKey(q.Title)] {
			continue
		}
		q.Episodes = gapReadyEpisodes(ready)
		var items []map[string]any
		var reason resources.Code
		if pipeline != nil {
			items, reason = pipeline.Search(ctx, q, provider)
		} else if provider == resources.TG {
			var err error
			items, err = run.tgSearch(ctx, q)
			if err != nil {
				reason = resources.Reason(err)
			}
		} else {
			result := router.SearchProvider(ctx, q, provider)
			items, reason = result.Items, result.Reasons[provider]
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(items) > 0 || reason == "" {
			reason = resources.NoMatch
		}
		skippedPaid := false
		for _, item := range items {
			backoff, _ := item["provider_backoff"].(resources.Code)
			if backoff.IsThrottle() {
				reason = backoff
			}
			if !isGapMagnetOnlyProvider(provider) && isGapOfflineCandidate(provider, item) {
				deferredMagnets = append(deferredMagnets, deferredItem{provider: provider, item: item})
				continue
			}
			_, issue, err := tryCandidate(provider, item)
			if err != nil {
				return err
			}
			if issue == resources.InsufficientPoints && provider == resources.HDHive {
				run.hdhiveInsufficientPoints = true
				skippedPaid = true
			}
			if issue == resources.TGShareInvalid {
				continue
			}
			if issue != "" && !reason.IsThrottle() {
				reason = issue
			}
			if len(ready) == 0 || issue.IsThrottle() {
				break
			}
		}
		if len(ready) > 0 && skippedPaid && reason == resources.NoMatch {
			reason = resources.InsufficientPoints
		}
		if reason == resources.InsufficientPoints && provider == resources.HDHive {
			run.hdhiveInsufficientPoints = true
		}
		if reason != resources.NoMatch {
			if run.ProviderIssues == nil {
				run.ProviderIssues = make(map[string]resources.Code)
			}
			run.ProviderIssues[provider] = reason
		}
		if limit == "" && (reason.IsThrottle() || reason == resources.PointsExceeded || reason == resources.InsufficientPoints) {
			limit = provider + ":" + string(reason)
		}
		switch reason {
		case resources.NoMatch:
			allBlocked = false
			if provider != resources.TG {
				searched, usable = true, true
			}
		case resources.PointsExceeded:
			// The cost of the next title can differ.
			searched, allBlocked = true, false
		case resources.InsufficientPoints:
			// Paid unlocks failed due to balance, but other titles may still have free candidates.
			searched, allBlocked = true, false
			if noResourceDetail == "" {
				noResourceDetail = "影巢积分不足"
			}
		case resources.Disabled, resources.Unauthorized, resources.AuthRequired, resources.Blocked, resources.RegionBlocked, resources.Skipped:
		case resources.QuotaExhausted, resources.MonthlyQuotaExhausted, resources.RateLimited:
			transient = true
		default:
			transient, searchFailed, allBlocked = true, true, false
		}
		if len(ready) == 0 {
			// The next series still needs to try any fallback left untested here.
			if len(providers) == 1 && limit != "" {
				run.Limit, run.halt = limit, allBlocked
			}
			return nil
		}
	}
	if err := drainDeferredMagnets(); err != nil {
		return err
	}
	if len(ready) == 0 {
		return nil
	}
	if !run.DryRun && run.hhkan != nil && run.hhkan.canSearch() {
		allBlocked = false // The supplemental source can still find a later title.
		reason, err := s.fillHHKanGap(ctx, cfg, run, q, ready, states, markKeys)
		if err != nil {
			return err
		}
		if run.hhkan.seriesHeld {
			tier1Hit = true
		}
		// A partial HHKan transfer can leave other episodes unprobed when the series budget runs out.
		transient = transient || (run.hhkan.seriesHeld && run.hhkan.probeCapped)
		if reason != "" && reason != resources.NoMatch {
			run.setHHKanIssue(reason)
			transient = true
			if reason.IsThrottle() && (limit == "" || usable) && run.Limit == "" {
				run.Limit = resources.HHKan + ":" + string(reason)
			}
		}
	}

	// Tier 2: PT Fallback runs ONLY when ALL Tier 1 cloud & magnet sources yielded zero deliverable resources.
	if !tier1Hit && len(ready) > 0 && cfg.PTFallbackEnabled && ptFallback != nil && !run.halt {
		maxPT := cfg.MaxPTPushPerRun
		if ptFallback.EffectiveMaxPush != nil {
			maxPT = ptFallback.EffectiveMaxPush(ctx, maxPT)
		}
		if maxPT > 0 && run.PT < maxPT {
			q.Episodes = gapReadyEpisodes(ready)
			ptCands, ptReason := ptFallback.Search(ctx, q, markKeys)
			if err := ctx.Err(); err != nil {
				return err
			}
			seenPTKeys := map[string]bool{}
			for _, cand := range ptCands {
				if len(ready) == 0 || run.PT >= maxPT {
					break
				}
				q.Episodes = gapReadyEpisodes(ready)
				var covers []int
				if len(cand.Episodes) > 0 {
					covers = gapCoverage(cand.Episodes, ready, q.Episodes, present, q, blockPack)
				} else if cand.FullSeason {
					covers = gapCoverage(nil, ready, q.Episodes, present, q, blockPack)
				} else {
					continue
				}
				if len(covers) == 0 {
					continue
				}
				ih := strings.ToLower(strings.TrimSpace(cand.InfoHash))
				guid := strings.TrimSpace(cand.GUID)
				normTitle := strings.ToLower(strings.TrimSpace(cand.Title))
				if (ih != "" && seenPTKeys["h:"+ih]) || (guid != "" && seenPTKeys["g:"+guid]) || (normTitle != "" && seenPTKeys["t:"+normTitle]) {
					continue
				}
				if ih != "" {
					seenPTKeys["h:"+ih] = true
				}
				if guid != "" {
					seenPTKeys["g:"+guid] = true
				}
				if normTitle != "" {
					seenPTKeys["t:"+normTitle] = true
				}
				if run.DryRun {
					for _, ep := range covers {
						delete(ready, ep)
					}
					blockPack = true
					run.PT++
					searched, usable, allBlocked = true, true, false
					continue
				}
				ptUpdates := map[gapEpisodeKey]gapAutoFillState{}
				for _, ep := range covers {
					k := episodeKey(ready[ep])
					prev := states[k]
					ptUpdates[k] = gapAutoFillState{status: gapManual, provider: resources.PT, attempts: prev.attempts, detail: gapSubmitting}
				}
				if _, err := s.setGapAutoFillStates(ctx, ptUpdates, true); err != nil {
					if errors.Is(err, errGapReservationBlocked) {
						continue
					}
					return err
				}
				pushed, dup, pushErr := ptFallback.Push(ctx, q, cand, covers)
				writeCtx, cancelWrite := gapDBContext(ctx)
				if pushErr != nil {
					for k := range ptUpdates {
						prev := states[k]
						if prev.status == gapWaiting || (prev.status == gapNoResource && prev.provider != "") {
							prev.attempts--
						}
						ptUpdates[k] = prev
					}
					_, _ = s.setGapAutoFillStates(writeCtx, ptUpdates, false)
					cancelWrite()
					if run.ProviderIssues == nil {
						run.ProviderIssues = make(map[string]resources.Code)
					}
					run.ProviderIssues[resources.PT] = resources.Reason(pushErr)
					transient = true
					continue
				}
				until := s.nowFn().Add(time.Duration(cfg.WaitingCooldownHours) * time.Hour).Unix()
				for k, st := range ptUpdates {
					st.status, st.provider, st.detail, st.until = gapWaiting, resources.PT, "", until
					ptUpdates[k] = st
				}
				affected, stateErr := s.setGapAutoFillStates(writeCtx, ptUpdates, false)
				cancelWrite()
				if stateErr != nil {
					run.Manual += len(ptUpdates)
					return stateErr
				}
				for _, ep := range covers {
					delete(ready, ep)
				}
				blockPack = true
				if ih != "" {
					markKeys["pt:hash:"+ih] = true
				}
				if guid != "" {
					markKeys["pt:guid:"+guid] = true
				}
				if pushed && !dup {
					run.PT++
					run.Waiting += affected
					run.Completed += len(ptUpdates) - affected
					searched, usable, allBlocked = true, true, false
				}
			}
			switch ptReason {
			case "", resources.NoMatch:
				searched, usable, allBlocked = true, true, false
			case resources.Disabled, resources.Unauthorized, resources.AuthRequired, resources.Blocked, resources.RegionBlocked, resources.Skipped:
			default:
				if run.ProviderIssues == nil {
					run.ProviderIssues = make(map[string]resources.Code)
				}
				run.ProviderIssues[resources.PT] = ptReason
				transient = true
			}
		}
	}

	if run.DryRun {
		return nil
	}
	if !usable && limit != "" {
		run.Limit, run.halt = limit, allBlocked
	}
	if !usable && searchFailed {
		run.Error = "部分缺集资源搜索暂不可用"
	}
	// Recheck promptly when a source was temporarily unavailable, even if another found no match.
	if !searched || transient || (run.hhkan != nil && !run.hhkan.canSearch()) {
		return nil
	}
	hours := gapSeriesBackoffHours(cfg, rows, latest, now)
	if noResourceDetail == "影巢积分不足" {
		hours = min(hours, 4)
	}
	updates = map[gapEpisodeKey]gapAutoFillState{}
	for _, row := range ready {
		k := episodeKey(row)
		st := states[k]
		st.status, st.detail, st.until = gapNoResource, noResourceDetail, now.Add(time.Duration(hours)*time.Hour).Unix()
		updates[k] = st
	}
	if _, err := s.setGapAutoFillStates(ctx, updates, false); err != nil {
		return err
	}
	run.NoResource += len(ready)
	return nil
}

// gapSeriesBackoffHours prioritizes the authoritative series_state (FBZ v0.2.76+
// or normalized series_status) when choosing airing vs ended no-resource backoff,
// falling back to the 14-day recent-air-date heuristic when unavailable.
func gapSeriesBackoffHours(cfg gapAutoFillConfig, rows []GapRecord, latest, now time.Time) int {
	for _, row := range rows {
		switch effectiveGapSeriesState(row.SeriesState, row.SeriesStatus) {
		case "ended":
			return cfg.EndedBackoffHours
		case "ongoing":
			return cfg.AiringBackoffHours
		}
	}
	if !latest.IsZero() && !latest.Before(now.AddDate(0, 0, -14)) {
		return cfg.AiringBackoffHours
	}
	return cfg.EndedBackoffHours
}

func gapReadyEpisodes(ready map[int]GapRecord) []int {
	episodes := make([]int, 0, len(ready))
	for episode := range ready {
		episodes = append(episodes, episode)
	}
	slices.Sort(episodes)
	return episodes
}

func gapCoverage(explicit []int, ready map[int]GapRecord, episodes []int, present map[gapEpisodeKey]bool, q resources.Query, blockPack bool) []int {
	if len(explicit) == 0 {
		if blockPack {
			return nil
		}
		return episodes
	}
	var covers []int
	for _, ep := range explicit {
		if _, ok := ready[ep]; ok {
			covers = append(covers, ep)
			continue
		}
		if !present[gapEpisodeKey{q.SeriesID, q.Season, ep}] {
			return nil
		}
	}
	return covers
}

func (s *Service) submitGapAutoFill(ctx context.Context, cfg gapAutoFillConfig, run *gapAutoFillRun, q resources.Query,
	provider string, item map[string]any, coverage []int, ready map[int]GapRecord, states map[gapEpisodeKey]gapAutoFillState,
	markKeys map[string]bool, hdhiveMarks map[string]GapTransferMark) (bool, resources.Code, error) {
	if len(coverage) == 0 {
		return false, "", errors.New("无法确认转存覆盖范围")
	}
	slug, _ := item["slug"].(string)
	updates := map[gapEpisodeKey]gapAutoFillState{}
	for _, episode := range coverage {
		key := episodeKey(ready[episode])
		prev := states[key]
		updates[key] = gapAutoFillState{status: gapManual, provider: provider, attempts: prev.attempts, detail: gapSubmitting}
	}
	if _, err := s.setGapAutoFillStates(ctx, updates, true); err != nil {
		if errors.Is(err, errGapReservationBlocked) {
			return true, "", nil
		}
		return false, "", err
	}

	var receipt map[string]any
	var err error
	var tgMark CreateTransferMarkRequest
	var prevHDHiveMark GapTransferMark
	var hadPrevHDHiveMark bool
	if !run.fromTGMonitor {
		ctx = cloud115.WithTransferSource(ctx, "gap_autofill")
	}
	unified := s.gapPipeline() != nil
	switch {
	case unified:
		receipt, err = s.autoFill.pipeline.Transfer(ctx, q, provider, item, coverage)
	case provider == resources.Aiying:
		if c, ok := s.aiyingTransfers.AiyingCandidate(slug); ok {
			markKeys[aiyingTransferKey(c)] = true
		}
		receipt, err = s.transferAiyingResource(ctx, slug, false, true)
	case provider == resources.HDHive:
		key := hdhiveGapKey(slug)
		if hdhiveMarks != nil {
			prevHDHiveMark, hadPrevHDHiveMark = hdhiveMarks[key]
		}
		mergedEps := mergeGapEpisodeNumbers(prevHDHiveMark.EpisodeNumbers, coverage)
		markReq := CreateTransferMarkRequest{ResourceKey: key, ResourceTitle: "影巢自动补集",
			SeriesID: q.SeriesID, SeriesName: q.Title, SeasonNumber: q.Season, EpisodeNumbers: mergedEps, Status: "autofill_pending"}
		// A durable resource mark prevents re-unlocking the same episodes while still allowing newly-aired episodes later.
		savedMark, mErr := s.CreateTransferMark(ctx, markReq)
		err = mErr
		if err == nil {
			if hdhiveMarks != nil {
				hdhiveMarks[key] = savedMark
			}
			reqItem := make(map[string]any, len(item)+5)
			for k, v := range item {
				reqItem[k] = v
			}
			reqItem["media_type"] = "tv"
			if q.TMDBID > 0 && reqItem["tmdb_id"] == nil {
				reqItem["tmdb_id"] = q.TMDBID
			}
			if q.Title != "" && reqItem["media_title"] == nil {
				reqItem["media_title"] = q.Title
			}
			if q.Season > 0 {
				reqItem["target_season"] = q.Season
			}
			reqItem["target_episodes"] = slices.Clone(coverage)
			receipt, err = s.autoFill.transferHDHive(ctx, reqItem)
		}
	case provider == resources.TG:
		release := item["tg_release"].(resources.TGRelease)
		tgMark = CreateTransferMarkRequest{ResourceKey: tgGapKey(release), ResourceTitle: "TG 自动补集",
			SeriesID: q.SeriesID, SeriesName: q.Title, SeasonNumber: q.Season, EpisodeNumbers: coverage, Status: "autofill_tg_pending"}
		markKeys[tgMark.ResourceKey] = true
		if _, err = s.CreateTransferMark(ctx, tgMark); err == nil {
			receipt, err = s.autoFill.transferTG(ctx, release)
		}
	}
	writeCtx, cancel := gapDBContext(ctx)
	defer cancel()
	var reason resources.Code
	if err != nil {
		reason = resources.Reason(err)
	}
	insufficientPoints := provider == resources.HDHive && reason == resources.InsufficientPoints
	if errors.Is(err, ErrSubscriptionTransferReserved) {
		// The shared journal owns the transfer. Leave the episodes eligible for library reconciliation.
		err = resources.ErrTransferNotStarted
		reason = resources.NoMatch
	}
	if errors.Is(err, resources.ErrTransferNotStarted) || reason == resources.PointsExceeded || insufficientPoints || reason.IsThrottle() || receipt["dry_run"] == true {
		if !unified && provider == resources.HDHive {
			key := hdhiveGapKey(slug)
			if hadPrevHDHiveMark {
				restored, rErr := s.CreateTransferMark(writeCtx, CreateTransferMarkRequest{
					ResourceKey: prevHDHiveMark.ResourceKey, ResourceTitle: prevHDHiveMark.ResourceTitle,
					SeriesID: prevHDHiveMark.SeriesID, SeriesName: prevHDHiveMark.SeriesName,
					SeasonNumber: prevHDHiveMark.SeasonNumber, EpisodeNumbers: prevHDHiveMark.EpisodeNumbers,
					Status: prevHDHiveMark.Status,
				})
				if rErr != nil {
					return false, "", rErr
				}
				if hdhiveMarks != nil {
					hdhiveMarks[key] = restored
				}
			} else {
				if err := s.DeleteTransferMark(writeCtx, key); err != nil {
					return false, "", err
				}
				if hdhiveMarks != nil {
					delete(hdhiveMarks, key)
				}
			}
		}
		if !unified && provider == resources.TG {
			if err := s.DeleteTransferMark(writeCtx, tgMark.ResourceKey); err != nil {
				return false, "", err
			}
			delete(markKeys, tgMark.ResourceKey)
		}
		for key := range updates {
			state := states[key]
			if state.status == gapWaiting || (state.status == gapNoResource && state.provider != "") {
				state.attempts--
			}
			updates[key] = state
		}
		_, err := s.setGapAutoFillStates(writeCtx, updates, false)
		if reason == "" {
			reason = resources.Failed
		}
		return false, reason, err
	}
	if err != nil || receipt["transferred"] != true {
		run.Manual += len(updates)
		return true, "", nil
	}
	until := s.nowFn().Add(time.Duration(cfg.WaitingCooldownHours) * time.Hour).Unix()
	for key, state := range updates {
		state.status, state.detail, state.until = gapWaiting, "", until
		updates[key] = state
	}
	switch provider {
	case resources.Aiying:
		run.Aiying++
	case resources.HDHive:
		run.HDHive++
	case resources.HHKan:
		run.HHKan++
	case resources.TGMonitor:
		run.TG++
	case resources.Mikan:
		run.Mikan++
	case resources.PT:
		run.PT++
	case resources.TG:
		tgMark.Status = "autofill_transferred"
		if _, err := s.CreateTransferMark(writeCtx, tgMark); err != nil {
			return true, "", err
		}
		run.TG++
	default:
		run.OtherSources++
	}
	affected, err := s.setGapAutoFillStates(writeCtx, updates, false)
	if err != nil {
		run.Manual += len(updates)
		return true, "", err
	}
	run.Waiting += affected
	run.Completed += len(updates) - affected
	return true, "", nil
}

func hdhiveGapKey(slug string) string {
	return fmt.Sprintf("autofill:hdhive:%x", sha256.Sum256([]byte(slug)))
}

func mergeGapEpisodeNumbers(a, b []int) []int {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	merged := make([]int, 0, len(a)+len(b))
	for _, ep := range a {
		if ep > 0 {
			merged = append(merged, ep)
		}
	}
	for _, ep := range b {
		if ep > 0 {
			merged = append(merged, ep)
		}
	}
	slices.Sort(merged)
	return slices.Compact(merged)
}
