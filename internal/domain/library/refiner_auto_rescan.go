package library

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	autoRescanFastPathLimit   = 25
	autoRescanFastPathTimeout = 5 * time.Second
	refinerFullScanTimeout    = 10 * time.Minute
)

// AutoRescanStatusSnapshot describes the live state of the auto-rescan coordinator
// for GET /api/refiner/scan/status.
type AutoRescanStatusSnapshot struct {
	Pending       bool   `json:"auto_rescan_pending"`
	PendingReason string `json:"auto_rescan_pending_reason,omitempty"`
	LastReason    string `json:"last_auto_rescan_reason"`
	LastAt        string `json:"last_auto_rescan_at"`
}

type refinerAutoRescanState struct {
	mu                  sync.Mutex
	stopped             bool
	pending             bool
	pendingReason       string
	timer               *time.Timer
	timerGen            uint64
	lastRescanAt        time.Time
	lastRescanReason    string
	lifecycleCtx        context.Context
	lifecycleCancel     context.CancelFunc
	stopWatch           chan struct{}
	wg                  sync.WaitGroup
	debounceOverride    time.Duration // test-only override
	minIntervalOverride time.Duration // test-only override
}

// StartRefinerAutoRescan binds the auto-rescan coordinator to the service's
// lifecycle context so cancellation automatically stops pending timers and
// cancels any in-flight auto-rescan without leaking goroutines.
func (s *Service) StartRefinerAutoRescan(ctx context.Context) {
	if s == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ar := &s.autoRescan
	ar.mu.Lock()
	if ar.stopWatch != nil {
		close(ar.stopWatch)
		ar.stopWatch = nil
	}
	if ar.lifecycleCancel != nil {
		ar.lifecycleCancel()
	}
	lCtx, lCancel := context.WithCancel(ctx)
	ar.lifecycleCtx = lCtx
	ar.lifecycleCancel = lCancel
	ar.stopped = false
	var stopWatch chan struct{}
	if ctx.Done() != nil {
		stopWatch = make(chan struct{})
		ar.stopWatch = stopWatch
	}
	ar.mu.Unlock()

	s.dedupeScan.mu.Lock()
	s.dedupeScan.stopped = false
	s.dedupeScan.mu.Unlock()

	if stopWatch != nil {
		go func() {
			select {
			case <-ctx.Done():
				s.StopRefinerAutoRescan()
			case <-stopWatch:
			}
		}()
	}
}

// StopRefinerAutoRescan cleanly stops any pending debounce timer, cancels any
// in-flight auto-rescan, and waits for active auto-rescan goroutines to exit.
func (s *Service) StopRefinerAutoRescan() {
	if s == nil {
		return
	}
	ar := &s.autoRescan
	ar.mu.Lock()
	ar.stopped = true
	ar.pending = false
	ar.pendingReason = ""
	ar.timerGen++
	if ar.timer != nil {
		ar.timer.Stop()
		ar.timer = nil
	}
	if ar.stopWatch != nil {
		close(ar.stopWatch)
		ar.stopWatch = nil
	}
	if ar.lifecycleCancel != nil {
		ar.lifecycleCancel()
		ar.lifecycleCancel = nil
	}
	ar.mu.Unlock()
	ar.wg.Wait()
	s.StopDedupeScan()
}

func (s *Service) cancelPendingAutoRescan() {
	if s == nil {
		return
	}
	ar := &s.autoRescan
	ar.mu.Lock()
	ar.pending = false
	ar.pendingReason = ""
	ar.timerGen++
	if ar.timer != nil {
		ar.timer.Stop()
		ar.timer = nil
	}
	ar.mu.Unlock()
}

// AutoRescanStatusSnapshot returns a thread-safe snapshot of auto-rescan state.
func (s *Service) AutoRescanStatusSnapshot() AutoRescanStatusSnapshot {
	if s == nil {
		return AutoRescanStatusSnapshot{}
	}
	ar := &s.autoRescan
	ar.mu.Lock()
	defer ar.mu.Unlock()
	lastAt := ""
	if !ar.lastRescanAt.IsZero() {
		lastAt = formatSQLiteTime(ar.lastRescanAt)
	}
	return AutoRescanStatusSnapshot{
		Pending:       ar.pending,
		PendingReason: ar.pendingReason,
		LastReason:    ar.lastRescanReason,
		LastAt:        lastAt,
	}
}

func (s *Service) autoRescanBaseContext() context.Context {
	ar := &s.autoRescan
	ar.mu.Lock()
	ctx := ar.lifecycleCtx
	ar.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return context.Background()
}

func (s *Service) effectiveAutoRescanDurations(cfg RefinerConfig) (debounce, minInterval time.Duration) {
	debounce = time.Duration(clampRange(cfg.AutoRescanDebounceSec, MinAutoRescanDebounceSec, MaxAutoRescanDebounceSec)) * time.Second
	minInterval = time.Duration(clampRange(cfg.AutoRescanMinIntervalSec, MinAutoRescanMinIntervalSec, MaxAutoRescanMinIntervalSec)) * time.Second
	ar := &s.autoRescan
	ar.mu.Lock()
	if ar.debounceOverride > 0 {
		debounce = ar.debounceOverride
	}
	if ar.minIntervalOverride > 0 {
		minInterval = ar.minIntervalOverride
	}
	ar.mu.Unlock()
	return debounce, minInterval
}

// StartRefinerScan starts an asynchronous full refiner scan using the shared
// single-flight refinerScan state. Returns ErrDependencyNotConfigured when Emby
// is not configured or ErrScanInProgress when a scan is already running.
func (s *Service) StartRefinerScan(excludedOverride []string) error {
	if s == nil || s.emby == nil || !s.emby.Configured() {
		return ErrDependencyNotConfigured
	}
	st := &s.refinerScan
	st.mu.Lock()
	if st.scanning {
		st.mu.Unlock()
		return ErrScanInProgress
	}
	st.scanning = true
	st.startedAt = s.nowFn().UTC()
	st.finishedAt = time.Time{}
	st.scannedCount = 0
	st.totalCount = 0
	st.lastError = ""
	st.mu.Unlock()

	baseCtx := s.autoRescanBaseContext()
	excludedCopy := append([]string(nil), excludedOverride...)
	go func() {
		scanCtx, cancel := context.WithTimeout(baseCtx, refinerFullScanTimeout)
		defer cancel()
		s.executeLockedRefinerScan(scanCtx, excludedCopy)
	}()
	return nil
}

// runRefinerScanSync acquires the shared single-flight refinerScan lock and
// executes syncRefinerItemsFromEmbyEx synchronously. Returns ErrScanInProgress
// immediately if another scan is already running.
func (s *Service) runRefinerScanSync(ctx context.Context, excludedOverride []string) error {
	if s == nil || s.emby == nil || !s.emby.Configured() {
		return ErrDependencyNotConfigured
	}
	st := &s.refinerScan
	st.mu.Lock()
	if st.scanning {
		st.mu.Unlock()
		return ErrScanInProgress
	}
	st.scanning = true
	st.startedAt = s.nowFn().UTC()
	st.finishedAt = time.Time{}
	st.scannedCount = 0
	st.totalCount = 0
	st.lastError = ""
	st.mu.Unlock()

	return s.executeLockedRefinerScan(ctx, excludedOverride)
}

func (s *Service) executeLockedRefinerScan(ctx context.Context, excludedOverride []string) error {
	st := &s.refinerScan
	err := s.syncRefinerItemsFromEmbyEx(ctx, excludedOverride, func(scanned, total int) {
		st.mu.Lock()
		st.scannedCount = scanned
		st.totalCount = total
		st.mu.Unlock()
	})
	st.mu.Lock()
	st.scanning = false
	st.finishedAt = s.nowFn().UTC()
	if err != nil {
		st.lastError = err.Error()
		if s.logger != nil {
			s.logger.WarnRateLimited(context.Background(), "refiner_scan", "refiner quality scan failed", "error", err.Error())
		}
	}
	st.mu.Unlock()
	return err
}

// NotifyMediaIngest notifies the refiner subsystem that media has been ingested
// or washed. When AutoRescanOnIngest is enabled:
//  1. Fast Path: best-effort fetches the provided Emby/FBZ itemIDs (or parent
//     Season for an Episode) and immediately upserts their updated quality into
//     refiner_items, skipping excluded/adult libraries.
//  2. Debounced Coalesced Rescan: resets a single debounce timer
//     (AutoRescanDebounceSec) while enforcing AutoRescanMinIntervalSec so burst
//     ingests coalesce into a single background full rescan.
func (s *Service) NotifyMediaIngest(ctx context.Context, reason string, itemIDs ...string) {
	if s == nil || s.store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}

	ar := &s.autoRescan
	ar.mu.Lock()
	stopped := ar.stopped
	ar.mu.Unlock()
	if stopped {
		return
	}

	cfg, err := s.GetRefinerConfig(ctx)
	if err != nil {
		cfg = DefaultRefinerConfig()
	}
	if !cfg.AutoRescanEnabled() {
		return
	}
	if s.emby == nil || !s.emby.Configured() {
		return
	}

	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "ingest"
	}

	// 1. Fast Path: immediate single-item / parent-season sync.
	_, allExcluded := s.syncRefinerItemsFastPath(ctx, cfg, itemIDs)
	if allExcluded {
		return
	}

	// 2. Debounced coalesced full rescan.
	debounce, minInterval := s.effectiveAutoRescanDurations(cfg)
	ar.mu.Lock()
	defer ar.mu.Unlock()
	if ar.stopped {
		return
	}

	delay := debounce
	now := s.nowFn().UTC()
	if !ar.lastRescanAt.IsZero() {
		if waitForInterval := ar.lastRescanAt.Add(minInterval).Sub(now); waitForInterval > delay {
			delay = waitForInterval
		}
	}
	if delay < 0 {
		delay = 0
	}
	s.scheduleAutoRescanLocked(cleanReason, delay)
}

func (s *Service) scheduleAutoRescanLocked(reason string, delay time.Duration) {
	ar := &s.autoRescan
	if ar.stopped {
		return
	}
	if ar.timer != nil {
		ar.timer.Stop()
	}
	ar.timerGen++
	gen := ar.timerGen
	ar.pending = true
	ar.pendingReason = reason
	ar.timer = time.AfterFunc(delay, func() {
		s.onAutoRescanTimer(gen, reason)
	})
}

func (s *Service) onAutoRescanTimer(gen uint64, reason string) {
	ar := &s.autoRescan
	ar.mu.Lock()
	if ar.stopped || gen != ar.timerGen {
		ar.mu.Unlock()
		return
	}
	baseCtx := ar.lifecycleCtx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if baseCtx.Err() != nil {
		ar.pending = false
		ar.pendingReason = ""
		ar.timer = nil
		ar.mu.Unlock()
		return
	}
	ar.wg.Add(1)
	ar.mu.Unlock()
	defer ar.wg.Done()

	cfg, err := s.GetRefinerConfig(baseCtx)
	if err != nil {
		cfg = DefaultRefinerConfig()
	}
	if !cfg.AutoRescanEnabled() {
		ar.mu.Lock()
		if gen == ar.timerGen {
			ar.pending = false
			ar.pendingReason = ""
			ar.timer = nil
		}
		ar.mu.Unlock()
		return
	}

	debounce, minInterval := s.effectiveAutoRescanDurations(cfg)

	ar.mu.Lock()
	if ar.stopped || gen != ar.timerGen {
		ar.mu.Unlock()
		return
	}
	now := s.nowFn().UTC()
	if !ar.lastRescanAt.IsZero() {
		if remaining := ar.lastRescanAt.Add(minInterval).Sub(now); remaining > 0 {
			s.scheduleAutoRescanLocked(reason, remaining)
			ar.mu.Unlock()
			return
		}
	}
	ar.pending = false
	ar.pendingReason = ""
	ar.timer = nil
	ar.mu.Unlock()

	scanCtx, cancel := context.WithTimeout(baseCtx, refinerFullScanTimeout)
	defer cancel()

	scanErr := s.runRefinerScanSync(scanCtx, nil)
	if errors.Is(scanErr, ErrScanInProgress) {
		ar.mu.Lock()
		if !ar.stopped && !ar.pending {
			s.scheduleAutoRescanLocked(reason, debounce)
		}
		ar.mu.Unlock()
		return
	}
	if errors.Is(scanErr, ErrDependencyNotConfigured) {
		return
	}

	ar.mu.Lock()
	ar.lastRescanAt = s.nowFn().UTC()
	ar.lastRescanReason = reason
	ar.mu.Unlock()

	if s.logger != nil {
		if scanErr != nil {
			s.logger.WarnRateLimited(context.Background(), "refiner_auto_rescan", "refiner auto-rescan failed", "reason", reason, "error", scanErr.Error())
		} else {
			s.logger.Info("refiner auto-rescan completed", "reason", reason)
		}
	}
}

func (s *Service) collectExcludedAndAdultLibraryTokens(ctx context.Context, cfg RefinerConfig) ([]string, map[string]EmbyLibrary) {
	tokens := s.resolveExcludedLibraryTokens(ctx, cfg.ExcludedLibraries)
	seen := make(map[string]struct{}, len(tokens)+len(movieWashAdultLibNames)+4)
	out := make([]string, 0, len(tokens)+len(movieWashAdultLibNames)+4)
	addToken := func(raw string) {
		norm := strings.ToLower(strings.TrimSpace(raw))
		if norm == "" {
			return
		}
		if _, ok := seen[norm]; ok {
			return
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	for _, t := range tokens {
		addToken(t)
	}
	for name := range movieWashAdultLibNames {
		addToken(name)
	}
	foldersByKey := make(map[string]EmbyLibrary)
	if folders, err := s.getCachedVirtualFolders(ctx); err == nil {
		for _, f := range folders {
			if id := strings.ToLower(strings.TrimSpace(f.ID)); id != "" {
				foldersByKey[id] = f
			}
			if name := strings.ToLower(strings.TrimSpace(f.Name)); name != "" {
				foldersByKey[name] = f
			}
			if f.IsAdult {
				addToken(f.ID)
				addToken(f.Name)
			}
		}
	}
	return out, foldersByKey
}

func isPathOrLibExcluded(libID, libName, filePath string, excludedTokens []string) bool {
	return refinerItemExcluded(RefinerItem{
		LibraryID:   libID,
		LibraryName: libName,
		FilePath:    filePath,
	}, excludedTokens)
}

func (s *Service) isWebhookEventExcludedOrAdult(ctx context.Context, cfg RefinerConfig, ev RefinerWebhookEvent) bool {
	excludedTokens, _ := s.collectExcludedAndAdultLibraryTokens(ctx, cfg)
	return isPathOrLibExcluded(ev.LibraryID, ev.LibraryName, ev.Path, excludedTokens)
}

func (s *Service) syncRefinerItemsFastPath(ctx context.Context, cfg RefinerConfig, itemIDs []string) (synced int, allExcluded bool) {
	if s == nil || s.store == nil || s.emby == nil || !s.emby.Configured() || len(itemIDs) == 0 {
		return 0, false
	}
	cleanIDs := make([]string, 0, len(itemIDs))
	seen := make(map[string]struct{}, len(itemIDs))
	for _, raw := range itemIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		cleanIDs = append(cleanIDs, id)
		if len(cleanIDs) >= autoRescanFastPathLimit {
			break
		}
	}
	if len(cleanIDs) == 0 {
		return 0, false
	}

	fastCtx, cancel := context.WithTimeout(ctx, autoRescanFastPathTimeout)
	defer cancel()

	excludedTokens, foldersByKey := s.collectExcludedAndAdultLibraryTokens(fastCtx, cfg)
	targetTier := resolutionTier(cfg.TargetQuality)
	fbzNativeActive := s.isFBZServer(fastCtx) && cfg.FBZNativeTakeover

	resolved := 0
	excluded := 0
	for _, id := range cleanIDs {
		detail, err := s.emby.GetItemDetail(fastCtx, id)
		if err != nil || detail == nil || strings.TrimSpace(detail.ID) == "" {
			continue
		}
		resolved++

		itemPath := strings.TrimSpace(detail.Path)
		if itemPath == "" && len(detail.MediaSources) > 0 {
			itemPath = strings.TrimSpace(detail.MediaSources[0].Path)
		}
		if isPathOrLibExcluded(detail.LibraryID, detail.LibraryName, itemPath, excludedTokens) {
			excluded++
			continue
		}

		isCloudLib := false
		if vf, ok := foldersByKey[strings.ToLower(strings.TrimSpace(detail.LibraryID))]; ok {
			isCloudLib = vf.IsCloudLibrary
		} else if vf, ok := foldersByKey[strings.ToLower(strings.TrimSpace(detail.LibraryName))]; ok {
			isCloudLib = vf.IsCloudLibrary
		}

		var refItem *RefinerItem
		switch strings.ToLower(strings.TrimSpace(detail.Type)) {
		case "movie", "":
			it := buildMovieRefinerItem(*detail, cfg, targetTier, fbzNativeActive, isCloudLib)
			refItem = &it
		case "episode":
			it := s.buildEpisodeSeasonRefinerItem(fastCtx, *detail, cfg, targetTier, fbzNativeActive, isCloudLib)
			refItem = &it
		case "season":
			refItem = s.buildSeasonRefinerItemFromSeasonDetail(fastCtx, *detail, cfg, targetTier, fbzNativeActive, isCloudLib)
		default:
			continue
		}
		if refItem == nil || strings.TrimSpace(refItem.ItemID) == "" {
			continue
		}
		if refinerItemExcluded(*refItem, excludedTokens) {
			excluded++
			continue
		}

		_, _ = s.store.InvalidateRefinerProbeCache(fastCtx, refItem.ItemID, refItem.FilePath)
		if refItem.ItemID != detail.ID {
			_, _ = s.store.InvalidateRefinerProbeCache(fastCtx, detail.ID, itemPath)
		}
		if err := s.store.UpsertRefinerItems(fastCtx, []RefinerItem{*refItem}); err != nil {
			continue
		}
		if !refinerItemIsAnomaly(*refItem) {
			_ = s.store.SaveRefinerProbeCache(fastCtx, RefinerProbeCacheEntry{
				ItemID:      refItem.ItemID,
				FilePath:    refItem.FilePath,
				Resolution:  refItem.Resolution,
				VideoCodec:  refItem.VideoCodec,
				AudioCodec:  refItem.AudioCodec,
				Bitrate:     refItem.Bitrate,
				SizeBytes:   refItem.SizeBytes,
				HasHDR:      refItem.HasHDR,
				HasDoVi:     refItem.HasDoVi,
				Score:       refItem.Score,
				ProbeSource: "auto_rescan_fast",
			})
		}
		synced++
	}
	return synced, resolved > 0 && excluded == resolved
}

func resolveRefinerStorageType(qa mediaQualityAnalysis, fbzNativeActive, isCloudLib bool) string {
	storageType := qa.Storage
	if fbzNativeActive && !qa.IsSTRM && (isCloudLib || strings.EqualFold(storageType, StorageCloud115Direct)) {
		return StorageCloud115Direct
	}
	if !fbzNativeActive && strings.EqualFold(storageType, StorageCloud115Direct) {
		if qa.IsSTRM {
			return StorageCloud115STRM
		}
		if qa.FilePath != "" {
			return StorageLocal
		}
		return StorageUnknown
	}
	return storageType
}

func buildMovieRefinerItem(detail EmbyMediaItem, cfg RefinerConfig, targetTier int, fbzNativeActive, isCloudLib bool) RefinerItem {
	qa := analyzeMediaQuality(detail, nil)
	if len(detail.MediaSources) > 1 {
		for srcIdx := range detail.MediaSources {
			candQA := analyzeMediaQuality(detail, &detail.MediaSources[srcIdx])
			if candQA.ResTier > qa.ResTier || (candQA.ResTier == qa.ResTier && candQA.Score > qa.Score) {
				qa = candQA
			}
		}
	}
	storageType := resolveRefinerStorageType(qa, fbzNativeActive, isCloudLib)
	tmdbStr := ""
	if n := extractTMDBID(detail.ProviderIDs); n > 0 {
		tmdbStr = strconv.Itoa(n)
	} else if n := parseTMDBIDFromText(qa.FilePath); n > 0 {
		tmdbStr = strconv.Itoa(n)
	}
	return RefinerItem{
		ItemID:           detail.ID,
		Title:            detail.Name,
		MediaType:        fallbackString(detail.Type, "Movie"),
		LibraryID:        detail.LibraryID,
		LibraryName:      detail.LibraryName,
		TMDBID:           tmdbStr,
		FilePath:         qa.FilePath,
		DirPath:          qa.DirPath,
		IsSTRM:           qa.IsSTRM,
		StorageType:      storageType,
		Resolution:       qa.Resolution,
		VideoCodec:       qa.VideoCodec,
		AudioCodec:       qa.AudioCodec,
		Bitrate:          qa.Bitrate,
		SizeBytes:        qa.SizeBytes,
		HasHDR:           qa.HasHDR,
		HasDoVi:          qa.HasDoVi,
		CurrentQuality:   qa.Resolution,
		TargetQuality:    cfg.TargetQuality,
		Score:            qa.Score,
		UpgradeCandidate: isRefinerUpgradeCandidate(qa.ResTier, targetTier, qa.Score, cfg.MinScoreThreshold),
		Status:           "indexed",
	}
}

func (s *Service) buildEpisodeSeasonRefinerItem(ctx context.Context, detail EmbyMediaItem, cfg RefinerConfig, targetTier int, fbzNativeActive, isCloudLib bool) RefinerItem {
	qa := analyzeMediaQuality(detail, nil)
	seasonNum := parseSeasonNumberFromItem(detail, qa.FilePath)
	seriesID := strings.TrimSpace(detail.SeriesID)
	seriesName := fallbackString(strings.TrimSpace(detail.SeriesName), extractSeriesTitleFromPath(qa.FilePath, detail.Name))
	seriesKey := seriesID
	if seriesKey == "" {
		seriesKey = strings.ToLower(detail.LibraryName + "|" + seriesName)
	}
	seasonID := buildSeasonItemID(seriesID, seriesKey, seasonNum)

	// Try to aggregate across all episodes in this season for accurate whole-season bottleneck.
	if seriesID != "" {
		if eps, err := s.listAllEmbyItems(ctx, EmbyItemQuery{
			ParentID:     seriesID,
			SeriesID:     seriesID,
			IncludeTypes: []string{"Episode"},
			Recursive:    true,
		}); err == nil && len(eps) > 0 {
			seasonEps := make([]EmbyMediaItem, 0, len(eps)+1)
			replaced := false
			for _, ep := range eps {
				if epSeries := strings.TrimSpace(ep.SeriesID); epSeries != "" && !strings.EqualFold(epSeries, seriesID) {
					continue
				}
				epQA := analyzeMediaQuality(ep, nil)
				if parseSeasonNumberFromItem(ep, epQA.FilePath) != seasonNum {
					continue
				}
				if ep.ID == detail.ID {
					seasonEps = append(seasonEps, detail)
					replaced = true
				} else {
					seasonEps = append(seasonEps, ep)
				}
			}
			if !replaced {
				seasonEps = append(seasonEps, detail)
			}
			if agg := aggregateSeasonEpisodes(seasonEps, seriesID, seriesName, detail.LibraryID, detail.LibraryName, seasonNum, cfg, targetTier, fbzNativeActive, isCloudLib); agg != nil {
				return *agg
			}
		}
	}

	// Fallback when series episode listing is unavailable: update from the single episode detail.
	storageType := resolveRefinerStorageType(qa, fbzNativeActive, isCloudLib)
	tmdbStr := ""
	if n := parseTMDBIDFromText(qa.FilePath); n > 0 {
		tmdbStr = strconv.Itoa(n)
	} else if n := extractTMDBID(detail.ProviderIDs); n > 0 {
		tmdbStr = strconv.Itoa(n)
	}
	epCount := 1
	totalSize := qa.SizeBytes
	if prev, pErr := s.store.GetRefinerItem(ctx, seasonID); pErr == nil {
		if prev.EpisodeCount > 0 {
			epCount = prev.EpisodeCount
		}
		if prev.SizeBytes > totalSize {
			totalSize = prev.SizeBytes
		}
		if tmdbStr == "" {
			tmdbStr = prev.TMDBID
		}
	}
	return RefinerItem{
		ItemID:           seasonID,
		Title:            formatSeasonDisplayTitle(seriesName, seasonNum),
		MediaType:        "Season",
		LibraryID:        detail.LibraryID,
		LibraryName:      detail.LibraryName,
		SeriesID:         seriesID,
		SeasonNumber:     seasonNum,
		EpisodeCount:     epCount,
		TMDBID:           tmdbStr,
		FilePath:         qa.FilePath,
		DirPath:          qa.DirPath,
		IsSTRM:           qa.IsSTRM,
		StorageType:      storageType,
		Resolution:       qa.Resolution,
		VideoCodec:       qa.VideoCodec,
		AudioCodec:       qa.AudioCodec,
		Bitrate:          qa.Bitrate,
		SizeBytes:        totalSize,
		HasHDR:           qa.HasHDR,
		HasDoVi:          qa.HasDoVi,
		CurrentQuality:   qa.Resolution,
		TargetQuality:    cfg.TargetQuality,
		Score:            qa.Score,
		UpgradeCandidate: isRefinerUpgradeCandidate(qa.ResTier, targetTier, qa.Score, cfg.MinScoreThreshold),
		Status:           "indexed",
	}
}

func (s *Service) buildSeasonRefinerItemFromSeasonDetail(ctx context.Context, detail EmbyMediaItem, cfg RefinerConfig, targetTier int, fbzNativeActive, isCloudLib bool) *RefinerItem {
	seriesID := strings.TrimSpace(detail.SeriesID)
	if seriesID == "" {
		return nil
	}
	seasonNum := detail.IndexNumber
	if seasonNum <= 0 {
		seasonNum = parseSeasonNumberFromItem(detail, detail.Path)
	}
	eps, err := s.listAllEmbyItems(ctx, EmbyItemQuery{
		ParentID:     seriesID,
		SeriesID:     seriesID,
		IncludeTypes: []string{"Episode"},
		Recursive:    true,
	})
	if err != nil || len(eps) == 0 {
		return nil
	}
	var seasonEps []EmbyMediaItem
	for _, ep := range eps {
		if epSeries := strings.TrimSpace(ep.SeriesID); epSeries != "" && !strings.EqualFold(epSeries, seriesID) {
			continue
		}
		epQA := analyzeMediaQuality(ep, nil)
		if parseSeasonNumberFromItem(ep, epQA.FilePath) == seasonNum {
			seasonEps = append(seasonEps, ep)
		}
	}
	seriesName := fallbackString(strings.TrimSpace(detail.SeriesName), extractSeriesTitleFromPath(detail.Path, detail.Name))
	return aggregateSeasonEpisodes(seasonEps, seriesID, seriesName, detail.LibraryID, detail.LibraryName, seasonNum, cfg, targetTier, fbzNativeActive, isCloudLib)
}

func aggregateSeasonEpisodes(eps []EmbyMediaItem, seriesID, seriesName, libID, libName string, seasonNum int, cfg RefinerConfig, targetTier int, fbzNativeActive, isCloudLib bool) *RefinerItem {
	if len(eps) == 0 {
		return nil
	}
	seriesKey := strings.TrimSpace(seriesID)
	if seriesKey == "" {
		seriesKey = strings.ToLower(libName + "|" + seriesName)
	}
	var rec *RefinerItem
	for _, ep := range eps {
		qa := analyzeMediaQuality(ep, nil)
		storageType := resolveRefinerStorageType(qa, fbzNativeActive, isCloudLib)
		upgradeCand := isRefinerUpgradeCandidate(qa.ResTier, targetTier, qa.Score, cfg.MinScoreThreshold)
		tmdbStr := ""
		if n := parseTMDBIDFromText(qa.FilePath); n > 0 {
			tmdbStr = strconv.Itoa(n)
		} else if n := extractTMDBID(ep.ProviderIDs); n > 0 {
			tmdbStr = strconv.Itoa(n)
		}
		epLibID := fallbackString(ep.LibraryID, libID)
		epLibName := fallbackString(ep.LibraryName, libName)
		epSeriesName := fallbackString(strings.TrimSpace(ep.SeriesName), fallbackString(seriesName, extractSeriesTitleFromPath(qa.FilePath, ep.Name)))

		if rec == nil {
			rec = &RefinerItem{
				ItemID:           buildSeasonItemID(seriesID, seriesKey, seasonNum),
				Title:            formatSeasonDisplayTitle(epSeriesName, seasonNum),
				MediaType:        "Season",
				LibraryID:        epLibID,
				LibraryName:      epLibName,
				SeriesID:         seriesID,
				SeasonNumber:     seasonNum,
				EpisodeCount:     1,
				TMDBID:           tmdbStr,
				FilePath:         qa.FilePath,
				DirPath:          qa.DirPath,
				IsSTRM:           qa.IsSTRM,
				StorageType:      storageType,
				Resolution:       qa.Resolution,
				VideoCodec:       qa.VideoCodec,
				AudioCodec:       qa.AudioCodec,
				Bitrate:          qa.Bitrate,
				SizeBytes:        qa.SizeBytes,
				HasHDR:           qa.HasHDR,
				HasDoVi:          qa.HasDoVi,
				CurrentQuality:   qa.Resolution,
				TargetQuality:    cfg.TargetQuality,
				Score:            qa.Score,
				UpgradeCandidate: upgradeCand,
				Status:           "indexed",
			}
			continue
		}

		rec.EpisodeCount++
		if qa.SizeBytes > 0 {
			rec.SizeBytes += qa.SizeBytes
		}
		if rec.TMDBID == "" && tmdbStr != "" {
			rec.TMDBID = tmdbStr
		}
		existingUnknown := rec.Resolution == "" || strings.EqualFold(rec.Resolution, "unknown")
		candUnknown := qa.Resolution == "" || strings.EqualFold(qa.Resolution, "unknown")
		if (existingUnknown && !candUnknown) || (!existingUnknown && !candUnknown && qa.Score < rec.Score) {
			rec.FilePath = qa.FilePath
			rec.DirPath = qa.DirPath
			rec.IsSTRM = qa.IsSTRM
			rec.StorageType = storageType
			rec.Resolution = qa.Resolution
			rec.VideoCodec = qa.VideoCodec
			rec.AudioCodec = qa.AudioCodec
			rec.Bitrate = qa.Bitrate
			rec.HasHDR = qa.HasHDR
			rec.HasDoVi = qa.HasDoVi
			rec.CurrentQuality = qa.Resolution
			rec.Score = qa.Score
			rec.UpgradeCandidate = upgradeCand
		}
	}
	if rec != nil && rec.Title == "" {
		rec.Title = fmt.Sprintf("%s · S%02d", seriesName, seasonNum)
	}
	return rec
}
