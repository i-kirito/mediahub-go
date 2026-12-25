package library

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const dedupeAsyncScanTimeout = 30 * time.Minute

var (
	dedupeURLRedactRe    = regexp.MustCompile(`(?i)https?://[^\s"'<>]+`)
	dedupeBearerRedactRe = regexp.MustCompile(`(?i)\bbearer\s+[^\s,;"'<>]+`)
	dedupeSecretRedactRe = regexp.MustCompile(`(?i)\b(api[_-]?key|token|cookie|password|secret|seid|uid|cid)\s*[:=]\s*[^\s&;,"']+`)
	dedupeIPv4RedactRe   = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b`)
)

func sanitizeDedupeScanError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		return "未知错误"
	}
	msg = dedupeURLRedactRe.ReplaceAllString(msg, "<redacted-url>")
	msg = dedupeBearerRedactRe.ReplaceAllString(msg, "Bearer <redacted>")
	msg = dedupeSecretRedactRe.ReplaceAllString(msg, "$1=<redacted>")
	msg = dedupeIPv4RedactRe.ReplaceAllString(msg, "<redacted-host>")
	if runes := []rune(msg); len(runes) > 240 {
		msg = string(runes[:240]) + "..."
	}
	return msg
}

// DedupeLibraryFacet reports duplicate group count per library for GET /api/dedupe/results.
type DedupeLibraryFacet struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// DedupeResultsFacets carries cross-library and cross-media-type group counts for dedupe.html.
type DedupeResultsFacets struct {
	Response       DedupeResultsResponse
	Libraries      []DedupeLibraryFacet
	TotalAllGroups int
	TypeCounts     map[string]int
}

// GetDedupeResults queries persisted duplicate items and groups them by group_key.
func (s *Service) GetDedupeResults(ctx context.Context, filter DedupeFilter) (DedupeResultsResponse, error) {
	facets, err := s.GetDedupeResultsWithFacets(ctx, filter)
	if err != nil {
		return DedupeResultsResponse{}, err
	}
	return facets.Response, nil
}

// GetDedupeResultsWithFacets queries persisted duplicate groups while preserving complete
// multi-version groups under library/search filters and computing library & media-type counts.
func (s *Service) GetDedupeResultsWithFacets(ctx context.Context, filter DedupeFilter) (DedupeResultsFacets, error) {
	limit := clampLimit(filter.Limit, defaultPageLimit, maxPageLimit)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	// Load all items matching IncludeExempt so cross-library / single-file-match groups
	// stay intact with all duplicate versions attached.
	rawItems, err := s.store.ListDedupeResults(ctx, DedupeFilter{
		IncludeExempt: filter.IncludeExempt,
	})
	if err != nil {
		return DedupeResultsFacets{}, err
	}

	allGroups := groupDedupeItems(rawItems)
	classFilter := strings.TrimSpace(filter.Classification)
	searchLower := strings.ToLower(strings.TrimSpace(filter.Search))

	baseGroups := make([]DedupeGroup, 0, len(allGroups))
	for _, g := range allGroups {
		if classFilter != "" {
			matchedClass := g.Classification == classFilter
			if !matchedClass {
				for _, it := range g.Items {
					if it.Classification == classFilter {
						matchedClass = true
						break
					}
				}
			}
			if !matchedClass {
				continue
			}
		}
		if searchLower != "" {
			matchedSearch := false
			for _, it := range g.Items {
				if strings.Contains(strings.ToLower(it.Title), searchLower) ||
					strings.Contains(strings.ToLower(it.FileName), searchLower) ||
					strings.Contains(strings.ToLower(it.FilePath), searchLower) {
					matchedSearch = true
					break
				}
			}
			if !matchedSearch {
				continue
			}
		}
		baseGroups = append(baseGroups, g)
	}

	libCounts := make(map[string]int)
	for _, g := range baseGroups {
		seenLibs := make(map[string]struct{}, 2)
		for _, it := range g.Items {
			ln := strings.TrimSpace(it.LibraryName)
			if ln == "" {
				continue
			}
			if _, dup := seenLibs[ln]; dup {
				continue
			}
			seenLibs[ln] = struct{}{}
			libCounts[ln]++
		}
	}
	libraries := make([]DedupeLibraryFacet, 0, len(libCounts))
	for name, cnt := range libCounts {
		libraries = append(libraries, DedupeLibraryFacet{Name: name, Count: cnt})
	}
	sort.Slice(libraries, func(i, j int) bool {
		if libraries[i].Count != libraries[j].Count {
			return libraries[i].Count > libraries[j].Count
		}
		return libraries[i].Name < libraries[j].Name
	})

	libFilter := strings.TrimSpace(filter.LibraryName)
	libGroups := make([]DedupeGroup, 0, len(baseGroups))
	for _, g := range baseGroups {
		if libFilter == "" {
			libGroups = append(libGroups, g)
			continue
		}
		matchedLib := false
		for _, it := range g.Items {
			if strings.EqualFold(strings.TrimSpace(it.LibraryName), libFilter) {
				matchedLib = true
				break
			}
		}
		if matchedLib {
			libGroups = append(libGroups, g)
		}
	}

	typeCounts := map[string]int{
		"Movie":   0,
		"Episode": 0,
	}
	for _, g := range libGroups {
		if strings.EqualFold(g.MediaType, "Episode") {
			typeCounts["Episode"]++
		} else {
			typeCounts["Movie"]++
		}
	}

	typeFilter := strings.TrimSpace(filter.MediaType)
	groups := make([]DedupeGroup, 0, len(libGroups))
	for _, g := range libGroups {
		if typeFilter != "" && !strings.EqualFold(g.MediaType, typeFilter) {
			continue
		}
		groups = append(groups, g)
	}

	total := len(groups)
	if offset >= total {
		return DedupeResultsFacets{
			Response: DedupeResultsResponse{
				Status: "success",
				Groups: []DedupeGroup{},
				Items:  []DedupeItem{},
				Total:  total,
				Limit:  limit,
				Offset: offset,
			},
			Libraries:      libraries,
			TotalAllGroups: len(baseGroups),
			TypeCounts:     typeCounts,
		}, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	pagedGroups := groups[offset:end]
	pagedItems := make([]DedupeItem, 0)
	for _, g := range pagedGroups {
		pagedItems = append(pagedItems, g.Items...)
	}

	return DedupeResultsFacets{
		Response: DedupeResultsResponse{
			Status: "success",
			Groups: pagedGroups,
			Items:  pagedItems,
			Total:  total,
			Limit:  limit,
			Offset: offset,
		},
		Libraries:      libraries,
		TotalAllGroups: len(baseGroups),
		TypeCounts:     typeCounts,
	}, nil
}

// StopDedupeScan cancels any in-flight dedupe scan (sync or async), prevents
// new scans from starting after shutdown, and waits for the active scan to exit
// cleanly so database handles and temporary directories can close safely.
func (s *Service) StopDedupeScan() {
	if s == nil {
		return
	}
	st := &s.dedupeScan
	st.mu.Lock()
	st.stopped = true
	cancel := st.cancelFn
	done := st.done
	st.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// GetDedupeScanStatus returns a concurrency-safe snapshot of the current or latest
// dedupe scan state, guaranteeing a non-empty message string.
func (s *Service) GetDedupeScanStatus(ctx context.Context) DedupeScanStatus {
	st := &s.dedupeScan
	st.mu.Lock()
	scanning := st.scanning
	hasRun := st.hasRun
	progress := st.progress
	msg := st.message
	scannedItems := st.scannedItems
	groupsFound := st.groupsFound
	lastErr := st.lastError
	startedAt := st.startedAt
	updatedAt := st.updatedAt
	st.mu.Unlock()

	if progress < 0 {
		progress = 0
	} else if progress > 100 {
		progress = 100
	}

	if !scanning {
		if res, err := s.GetDedupeResults(ctx, DedupeFilter{Limit: 1}); err == nil {
			if !hasRun || lastErr == "" {
				groupsFound = res.Total
			}
		}
		if !hasRun {
			progress = 100
			if strings.TrimSpace(msg) == "" {
				msg = "准备就绪"
			}
		} else if strings.TrimSpace(msg) == "" {
			if lastErr != "" {
				msg = "❌ 扫描失败: " + lastErr
			} else {
				progress = 100
				msg = fmt.Sprintf("✅ 扫描完成，共扫描 %d 项，发现 %d 组重复", scannedItems, groupsFound)
			}
		}
	} else if strings.TrimSpace(msg) == "" {
		msg = "正在执行智能全库扫描..."
	}

	startedStr := ""
	if !startedAt.IsZero() {
		startedStr = formatSQLiteTime(startedAt)
	}
	updatedStr := ""
	if !updatedAt.IsZero() {
		updatedStr = formatSQLiteTime(updatedAt)
	}

	return DedupeScanStatus{
		IsScanning:   scanning,
		Progress:     progress,
		Message:      msg,
		ScannedItems: scannedItems,
		GroupsFound:  groupsFound,
		LastError:    lastErr,
		StartedAt:    startedStr,
		UpdatedAt:    updatedStr,
		DryRun:       s.dryRun,
	}
}

func (s *Service) updateDedupeScanProgress(progress, scannedItems, groupsFound int, message string) {
	if progress < 0 {
		progress = 0
	} else if progress > 99 {
		progress = 99
	}
	now := s.nowFn().UTC()
	st := &s.dedupeScan
	st.mu.Lock()
	st.progress = progress
	st.scannedItems = scannedItems
	if groupsFound >= 0 {
		st.groupsFound = groupsFound
	}
	if strings.TrimSpace(message) != "" {
		st.message = message
	}
	st.updatedAt = now
	st.mu.Unlock()
}

func (s *Service) finishDedupeScanState(scannedItems, groupsFound int, scanErr error) {
	now := s.nowFn().UTC()
	st := &s.dedupeScan
	st.mu.Lock()
	st.scanning = false
	st.cancelFn = nil
	done := st.done
	st.done = nil
	st.scannedItems = scannedItems
	st.groupsFound = groupsFound
	st.updatedAt = now
	if scanErr != nil {
		safeErr := sanitizeDedupeScanError(scanErr)
		st.lastError = safeErr
		st.message = "❌ 扫描失败: " + safeErr
	} else {
		st.progress = 100
		st.lastError = ""
		st.message = fmt.Sprintf("✅ 扫描完成，共扫描 %d 项，发现 %d 组重复", scannedItems, groupsFound)
	}
	s.dedupeScanActive.Store(false)
	if done != nil {
		close(done)
	}
	st.mu.Unlock()
}

type dedupeScoringPolicy struct {
	strategy      string
	hasCustom     bool
	weightRes     int
	weightCodec   int
	weightHDR     int
	weightChiSub  int
	weightASSSub  int
}

func buildDedupeScoringPolicy(req DedupeScanRequest) dedupeScoringPolicy {
	strat := strings.ToLower(strings.TrimSpace(req.Strategy))
	p := dedupeScoringPolicy{
		strategy:     strat,
		weightRes:    40,
		weightCodec:  5,
		weightHDR:    15,
		weightChiSub: 15,
		weightASSSub: 25,
	}
	if len(req.CustomWeights) > 0 {
		p.hasCustom = true
		if v, ok := req.CustomWeights["res"]; ok {
			p.weightRes = clampRange(v, 0, 100)
		}
		if v, ok := req.CustomWeights["codec"]; ok {
			p.weightCodec = clampRange(v, 0, 100)
		}
		if v, ok := req.CustomWeights["hdr"]; ok {
			p.weightHDR = clampRange(v, 0, 100)
		}
		if v, ok := req.CustomWeights["sub"]; ok {
			clamped := clampRange(v, 0, 100)
			p.weightASSSub = clamped
			p.weightChiSub = clampRange(clamped-10, 0, 100)
		}
		if v, ok := req.CustomWeights["chi"]; ok {
			p.weightChiSub = clampRange(v, 0, 100)
		}
		if v, ok := req.CustomWeights["ass"]; ok {
			p.weightASSSub = clampRange(v, 0, 100)
		}
	}
	return p
}

func (p dedupeScoringPolicy) isCustomOrNonDefault() bool {
	if p.strategy == "custom" || p.hasCustom {
		return true
	}
	return p.strategy == "subs" || p.strategy == "size"
}

func (p dedupeScoringPolicy) scoreItem(di DedupeItem) int {
	if !p.isCustomOrNonDefault() {
		return di.Score
	}
	tier := itemResolutionTier(di.Resolution, di.FilePath, di.Title)
	if tier <= 0 {
		tier = 1
	}
	vcodec := strings.ToLower(strings.TrimSpace(di.VideoCodec))
	acodec := strings.ToLower(strings.TrimSpace(di.AudioCodec))
	mbps := 0
	if di.Bitrate > 0 {
		mbps = clampRange(int(di.Bitrate/1_000_000), 0, 40)
	}

	if p.strategy == "custom" || p.hasCustom {
		resScore := (p.weightRes * tier) / 4
		if mbps > 0 && p.weightRes > 0 {
			resScore += (mbps * p.weightRes) / 80
		}
		codecScore := 0
		switch vcodec {
		case "av1":
			codecScore = p.weightCodec
		case "hevc", "h265":
			codecScore = (p.weightCodec * 9) / 10
		case "h264", "avc":
			codecScore = (p.weightCodec * 4) / 10
		}
		hdrScore := 0
		if di.HasDoVi {
			hdrScore = p.weightHDR
		} else if di.HasHDR {
			hdrScore = (p.weightHDR * 7) / 10
		}
		subScore := 0
		if di.HasChiSub {
			subScore += p.weightChiSub
		}
		if di.HasASSSub {
			subScore += p.weightASSSub
		}
		return clampRange(resScore+codecScore+hdrScore+subScore, 0, 500)
	}

	switch p.strategy {
	case "subs":
		score := tier * 18
		switch vcodec {
		case "av1", "hevc", "h265":
			score += 12
		case "h264", "avc":
			score += 6
		}
		switch acodec {
		case "truehd", "dts-hd", "atmos", "mlp":
			score += 8
		case "eac3", "dts", "flac":
			score += 5
		}
		if di.HasDoVi {
			score += 10
		} else if di.HasHDR {
			score += 6
		}
		if di.HasChiSub {
			score += 45
		}
		if di.HasASSSub {
			score += 65
		}
		score += clampRange(mbps/2, 0, 10)
		return clampRange(score, 0, 500)

	case "size":
		score := tier*15 + 80
		switch vcodec {
		case "av1":
			score += 38
		case "hevc", "h265":
			score += 30
		case "h264", "avc":
			score += 6
		}
		if di.HasChiSub {
			score += 8
		}
		if di.HasASSSub {
			score += 6
		}
		if di.SizeBytes > 0 {
			sizeGiB := int(di.SizeBytes / (1024 * 1024 * 1024))
			penalty := clampRange(sizeGiB*4, 0, 100)
			score -= penalty
		}
		return clampRange(score, 0, 500)

	default:
		return di.Score
	}
}

func cloneDedupeScanRequest(req DedupeScanRequest) DedupeScanRequest {
	cp := req
	if len(req.LibraryIDs) > 0 {
		cp.LibraryIDs = append([]string(nil), req.LibraryIDs...)
	}
	if len(req.ExcludedLibraries) > 0 {
		cp.ExcludedLibraries = append([]string(nil), req.ExcludedLibraries...)
	}
	if len(req.CustomWeights) > 0 {
		cp.CustomWeights = make(map[string]int, len(req.CustomWeights))
		for k, v := range req.CustomWeights {
			cp.CustomWeights[k] = v
		}
	}
	return cp
}

// ScanDedupe scans Emby items, detects duplicates, scores quality, and classifies them
// strictly according to 115 media library iron rules. When req.Async is true, it
// atomically claims the single-flight scan lock, launches the scan in a managed
// background goroutine, and returns immediately with IsScanning=true.
func (s *Service) ScanDedupe(ctx context.Context, req DedupeScanRequest) (DedupeScanResult, error) {
	if s.emby == nil || !s.emby.Configured() {
		return DedupeScanResult{}, fmt.Errorf("%w: emby client is required for dedupe scan", ErrDependencyNotConfigured)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	now := s.nowFn().UTC()
	scanID := fmt.Sprintf("dedupe-%d", now.UnixNano())

	st := &s.dedupeScan
	st.mu.Lock()
	if st.stopped {
		st.mu.Unlock()
		return DedupeScanResult{}, context.Canceled
	}
	if st.scanning {
		st.mu.Unlock()
		return DedupeScanResult{}, ErrScanInProgress
	}
	done := make(chan struct{})
	var (
		scanCtx context.Context
		cancel  context.CancelFunc
	)
	if req.Async {
		scanCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), dedupeAsyncScanTimeout)
	} else {
		scanCtx, cancel = context.WithCancel(ctx)
	}
	st.scanning = true
	st.hasRun = true
	st.scanID = scanID
	st.progress = 1
	st.message = "正在启动智能全库扫描..."
	st.scannedItems = 0
	st.groupsFound = 0
	st.lastError = ""
	st.startedAt = now
	st.updatedAt = now
	st.cancelFn = cancel
	st.done = done
	s.dedupeScanActive.Store(true)
	st.mu.Unlock()

	lifecycleCtx := s.autoRescanBaseContext()
	if req.Async {
		reqCopy := cloneDedupeScanRequest(req)
		reqCopy.Async = false
		go func() {
			defer cancel()
			if lifecycleCtx.Done() != nil {
				stopAfter := context.AfterFunc(lifecycleCtx, cancel)
				defer stopAfter()
			}
			_, _ = s.executeLockedDedupeScan(scanCtx, scanID, reqCopy)
		}()

		return DedupeScanResult{
			Success:    true,
			Status:     "success",
			IsScanning: true,
			Msg:        "智能全库扫描已启动",
			ScanID:     scanID,
		}, nil
	}

	defer cancel()
	if lifecycleCtx.Done() != nil {
		stopAfter := context.AfterFunc(lifecycleCtx, cancel)
		defer stopAfter()
	}
	return s.executeLockedDedupeScan(scanCtx, scanID, req)
}

func (s *Service) executeLockedDedupeScan(ctx context.Context, scanID string, req DedupeScanRequest) (res DedupeScanResult, retErr error) {
	totalScanned := 0
	activeGroupCount := 0
	defer func() {
		s.finishDedupeScanState(totalScanned, activeGroupCount, retErr)
	}()

	includeTypes := []string{"Movie", "Episode"}
	if mt := strings.TrimSpace(req.MediaType); mt != "" {
		includeTypes = []string{mt}
	}

	libFilter := make(map[string]struct{}, len(req.LibraryIDs))
	for _, id := range req.LibraryIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			libFilter[trimmed] = struct{}{}
		}
	}

	s.updateDedupeScanProgress(5, 0, 0, "正在读取媒体库列表...")

	// Build case-insensitive excluded library set matching both IDs and Names.
	excludedSet := make(map[string]struct{}, len(req.ExcludedLibraries)*2)
	for _, raw := range req.ExcludedLibraries {
		if norm := strings.ToLower(strings.TrimSpace(raw)); norm != "" {
			excludedSet[norm] = struct{}{}
		}
	}

	folders, foldersErr := s.emby.GetVirtualFolders(ctx)
	if foldersErr == nil && len(folders) > 0 {
		for _, vf := range folders {
			lowID := strings.ToLower(strings.TrimSpace(vf.ID))
			lowName := strings.ToLower(strings.TrimSpace(vf.Name))
			_, idHit := excludedSet[lowID]
			_, nameHit := excludedSet[lowName]
			if idHit || nameHit {
				if lowID != "" {
					excludedSet[lowID] = struct{}{}
				}
				if lowName != "" {
					excludedSet[lowName] = struct{}{}
				}
			}
		}
	}

	policy := buildDedupeScoringPolicy(req)
	grouped := make(map[string][]DedupeItem)
	seenItemIDs := make(map[string]struct{})

	isItemExcluded := func(it EmbyMediaItem, lib EmbyLibrary) bool {
		if len(excludedSet) == 0 {
			return false
		}
		for _, candidate := range []string{it.LibraryID, it.LibraryName, lib.ID, lib.Name} {
			if low := strings.ToLower(strings.TrimSpace(candidate)); low != "" {
				if _, skip := excludedSet[low]; skip {
					return true
				}
			}
		}
		return false
	}

	addItem := func(groupKey string, di DedupeItem) {
		if idKey := strings.TrimSpace(di.ItemID); idKey != "" {
			if _, dup := seenItemIDs[idKey]; dup {
				return
			}
			seenItemIDs[idKey] = struct{}{}
		}
		grouped[groupKey] = append(grouped[groupKey], di)
		totalScanned++
	}

	consumePage := func(lib EmbyLibrary, page []EmbyMediaItem) {
		for i := range page {
			it := page[i]
			if it.LibraryID == "" {
				it.LibraryID = lib.ID
			}
			if it.LibraryName == "" {
				it.LibraryName = lib.Name
			}
			if len(libFilter) > 0 {
				if _, ok := libFilter[it.LibraryID]; !ok {
					continue
				}
			}
			if isItemExcluded(it, lib) {
				continue
			}
			if strings.EqualFold(it.Type, "Series") {
				continue
			}

			groupKey := buildDedupeGroupKey(it)
			if groupKey == "" {
				continue
			}

			sources := it.MediaSources
			if len(sources) <= 1 {
				var srcPtr *EmbyMediaSource
				if len(sources) == 1 {
					srcPtr = &sources[0]
				}
				di := buildDedupeItem(scanID, groupKey, it, srcPtr)
				di.Score = policy.scoreItem(di)
				addItem(groupKey, di)
			} else {
				for idx := range sources {
					src := sources[idx]
					di := buildDedupeItem(scanID, groupKey, it, &src)
					di.Score = policy.scoreItem(di)
					if src.ID != "" {
						di.ItemID = it.ID + "#" + src.ID
					} else {
						di.ItemID = fmt.Sprintf("%s#src%d", it.ID, idx)
					}
					addItem(groupKey, di)
				}
			}
		}
	}

	// Full-library scan: iterate included virtual folders and page each library with
	// Limit/StartIndex, converting every page into compact DedupeItems immediately.
	var scanErr error
	runGlobalFallback := func() error {
		pagesDone := 0
		s.updateDedupeScanProgress(10, 0, 0, "正在扫描媒体库条目...")
		return s.forEachEmbyItemPage(ctx, EmbyItemQuery{
			IncludeTypes: includeTypes,
			Recursive:    true,
		}, func(page []EmbyMediaItem) error {
			consumePage(EmbyLibrary{}, page)
			pagesDone++
			pct := clampRange(10+pagesDone*8, 10, 80)
			s.updateDedupeScanProgress(pct, totalScanned, -1, fmt.Sprintf("正在扫描媒体库条目，已读取 %d 项...", totalScanned))
			return nil
		})
	}
	if foldersErr != nil || len(folders) == 0 {
		scanErr = runGlobalFallback()
	} else {
		candidateLibs := make([]EmbyLibrary, 0, len(folders))
		for _, lib := range folders {
			libID := strings.TrimSpace(lib.ID)
			libName := strings.TrimSpace(lib.Name)
			if len(libFilter) > 0 {
				if _, ok := libFilter[libID]; !ok {
					continue
				}
			}
			if libName != "" {
				if _, skip := excludedSet[strings.ToLower(libName)]; skip {
					continue
				}
			}
			if libID != "" {
				if _, skip := excludedSet[strings.ToLower(libID)]; skip {
					continue
				}
			}
			candidateLibs = append(candidateLibs, lib)
		}

		if len(candidateLibs) > 0 {
			includedLibs := make([]EmbyLibrary, 0, len(candidateLibs))
			for _, lib := range candidateLibs {
				if strings.TrimSpace(lib.ID) != "" {
					includedLibs = append(includedLibs, lib)
				}
			}
			if len(includedLibs) == 0 {
				// All non-excluded virtual folders lack an ID: perform a single
				// global fallback scan filtered by LibraryName inside consumePage.
				scanErr = runGlobalFallback()
			} else {
				totalLibs := len(includedLibs)
				for libIdx, lib := range includedLibs {
					basePct := 5 + (libIdx*75)/totalLibs
					nextPct := 5 + ((libIdx+1)*75)/totalLibs
					libLabel := fallbackString(lib.Name, lib.ID)
					s.updateDedupeScanProgress(
						basePct,
						totalScanned,
						-1,
						fmt.Sprintf("正在扫描媒体库 %s (%d/%d)，已读取 %d 项...", libLabel, libIdx+1, totalLibs, totalScanned),
					)
					pagesInLib := 0
					q := EmbyItemQuery{
						ParentID:     strings.TrimSpace(lib.ID),
						IncludeTypes: includeTypes,
						Recursive:    true,
					}
					if err := s.forEachEmbyItemPage(ctx, q, func(page []EmbyMediaItem) error {
						consumePage(lib, page)
						pagesInLib++
						pct := basePct + pagesInLib*2
						if pct >= nextPct {
							pct = nextPct - 1
						}
						if pct < basePct {
							pct = basePct
						}
						s.updateDedupeScanProgress(
							pct,
							totalScanned,
							-1,
							fmt.Sprintf("正在扫描媒体库 %s (%d/%d)，已读取 %d 项...", libLabel, libIdx+1, totalLibs, totalScanned),
						)
						return nil
					}); err != nil {
						scanErr = err
						break
					}
				}
			}
		}
	}
	if scanErr != nil {
		return DedupeScanResult{}, fmt.Errorf("list emby items for dedupe: %w", scanErr)
	}

	whitelist, err := s.store.ListDedupeWhitelist(ctx)
	if err != nil {
		return DedupeScanResult{}, err
	}

	var allPersisted []DedupeItem
	var resultGroups []DedupeGroup
	var sameDirDual, crossDirDup, cleanableLocal, needUpload115 int

	keys := make([]string, 0, len(grouped))
	for k, v := range grouped {
		if len(v) >= 2 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	totalCandidateGroups := len(keys)
	s.updateDedupeScanProgress(82, totalScanned, 0, fmt.Sprintf("正在分析重复媒体组 (0/%d)...", totalCandidateGroups))

	for idx, gk := range keys {
		if err := ctx.Err(); err != nil {
			return DedupeScanResult{}, err
		}
		members := grouped[gk]
		_, isExempt := whitelist[gk]
		classified, groupClass := s.classifyDedupeGroupWithPolicy(ctx, members, isExempt, req.Check115Cloud, policy)
		if !isExempt {
			activeGroupCount++
		}

		switch groupClass {
		case DedupeClassSameDirDualVersion:
			sameDirDual++
		case DedupeClassCrossDirDuplicate:
			crossDirDup++
		}
		for _, m := range classified {
			switch m.ActionHint {
			case DedupeHintCleanableLocal:
				cleanableLocal++
			case DedupeHintNeedBatchUpload115:
				needUpload115++
			}
		}

		allPersisted = append(allPersisted, classified...)
		resultGroups = append(resultGroups, DedupeGroup{
			GroupKey:       gk,
			TMDBID:         classified[0].TMDBID,
			MediaType:      classified[0].MediaType,
			Title:          classified[0].Title,
			Classification: groupClass,
			IsExempt:       isExempt,
			Items:          classified,
		})

		if totalCandidateGroups > 0 && ((idx+1)%10 == 0 || idx+1 == totalCandidateGroups) {
			pct := 82 + ((idx+1)*10)/totalCandidateGroups
			s.updateDedupeScanProgress(pct, totalScanned, activeGroupCount, fmt.Sprintf("正在分析重复媒体组 (%d/%d)...", idx+1, totalCandidateGroups))
		}
	}

	s.updateDedupeScanProgress(95, totalScanned, activeGroupCount, fmt.Sprintf("正在保存 %d 组去重分析结果...", activeGroupCount))

	if err := s.store.ReplaceDedupeResults(ctx, allPersisted); err != nil {
		return DedupeScanResult{}, err
	}

	if latestWhitelist, wlErr := s.store.ListDedupeWhitelist(ctx); wlErr == nil {
		activeGroupCount = 0
		for gi := range resultGroups {
			_, isExempt := latestWhitelist[resultGroups[gi].GroupKey]
			resultGroups[gi].IsExempt = isExempt
			for ii := range resultGroups[gi].Items {
				if isExempt {
					resultGroups[gi].Items[ii].IsExempt = true
					resultGroups[gi].Items[ii].IsRecommendedDel = false
				} else {
					resultGroups[gi].Items[ii].IsExempt = false
					if isRecommendedDelActionHint(resultGroups[gi].Items[ii].ActionHint) {
						resultGroups[gi].Items[ii].IsRecommendedDel = true
					}
				}
			}
			if !isExempt {
				activeGroupCount++
			}
		}
	}

	doneMsg := fmt.Sprintf("✅ 扫描完成，共扫描 %d 项，发现 %d 组重复", totalScanned, activeGroupCount)
	return DedupeScanResult{
		Success:             true,
		Status:              "success",
		IsScanning:          false,
		Msg:                 doneMsg,
		ScanID:              scanID,
		TotalItemsScanned:   totalScanned,
		DuplicateGroups:     len(resultGroups),
		DuplicateItems:      len(allPersisted),
		SameDirDualCount:    sameDirDual,
		CrossDirDupCount:    crossDirDup,
		CleanableLocalCount: cleanableLocal,
		NeedUpload115Count:  needUpload115,
		Groups:              resultGroups,
	}, nil
}

func (s *Service) classifyDedupeGroup(ctx context.Context, members []DedupeItem, isExempt bool, check115Cloud bool) ([]DedupeItem, string) {
	return s.classifyDedupeGroupWithPolicy(ctx, members, isExempt, check115Cloud, dedupeScoringPolicy{})
}

func (s *Service) classifyDedupeGroupWithPolicy(ctx context.Context, members []DedupeItem, isExempt bool, check115Cloud bool, policy dedupeScoringPolicy) ([]DedupeItem, string) {
	// Sort highest quality score first, preferring 115 .strm on tie so cloud copy is kept.
	sort.SliceStable(members, func(i, j int) bool {
		if members[i].Score != members[j].Score {
			return members[i].Score > members[j].Score
		}
		if members[i].IsSTRM != members[j].IsSTRM {
			return members[i].IsSTRM
		}
		return members[i].ItemID < members[j].ItemID
	})

	var strmItems []int
	var localItems []int
	uniqueDirs := make(map[string]struct{})
	best115Tier := 0
	bestLocalTier := 0

	for i := range members {
		members[i].IsExempt = isExempt
		if members[i].DirPath != "" {
			uniqueDirs[members[i].DirPath] = struct{}{}
		}
		tier := resolutionTier(members[i].Resolution)
		if members[i].IsSTRM {
			strmItems = append(strmItems, i)
			if tier > best115Tier {
				best115Tier = tier
			}
		} else {
			localItems = append(localItems, i)
			if tier > bestLocalTier {
				bestLocalTier = tier
			}
		}
	}

	// Lookup 115 Cloud files to populate missing Cloud115FileID/CID on .strm items
	// and/or verify cloud coverage when local files exist.
	var cloud115Matches []Cloud115File
	needs115Lookup := check115Cloud && len(localItems) > 0
	if !needs115Lookup {
		for _, idx := range strmItems {
			if strings.TrimSpace(members[idx].Cloud115FileID) == "" || strings.TrimSpace(members[idx].Cloud115CID) == "" {
				needs115Lookup = true
				break
			}
		}
	}
	if needs115Lookup && s.cloud115 != nil && s.cloud115.Configured() {
		searchQuery := fallbackString(members[0].Title, fileStem(members[0].FileName))
		if found, err := s.cloud115.SearchFiles(ctx, searchQuery, ""); err == nil {
			for _, idx := range strmItems {
				if cf, matched := matchCloud115FileForSTRM(members[idx], found); matched {
					if strings.TrimSpace(members[idx].Cloud115FileID) == "" {
						members[idx].Cloud115FileID = cf.FileID
					}
					if strings.TrimSpace(members[idx].Cloud115CID) == "" {
						members[idx].Cloud115CID = fallbackString(cf.CID, cf.ParentCID)
					}
				}
			}
			if check115Cloud {
				cloud115Matches = found
				for _, cf := range found {
					if cf.IsDir {
						continue
					}
					_, cTier := detectResolution(0, 0, cf.Name+" "+cf.Resolution)
					if cTier > best115Tier {
						best115Tier = cTier
					}
				}
			}
		}
	}

	has115 := len(strmItems) > 0 || len(cloud115Matches) > 0
	hasLocal := len(localItems) > 0
	isMovie := strings.EqualFold(members[0].MediaType, "Movie")
	groupClass := DedupeClassMultiVersion

	// Rule 3: Local mkv/mp4 coexisting with 115 (.strm or 115 cloud).
	// Between 1080p and 4K, keep only 1 copy:
	// - If 115 already has equal/higher version -> local is cleanable_local.
	// - If 115 does NOT have this version (e.g., local 4K vs 115 1080p) -> local is need_batch_upload_115 (NEVER bare delete!).
	if hasLocal && has115 {
		groupClass = DedupeClassLocalWith115Exists
		for _, idx := range localItems {
			localTier := resolutionTier(members[idx].Resolution)
			if best115Tier >= localTier {
				members[idx].Classification = DedupeClassLocalWith115Exists
				members[idx].ActionHint = DedupeHintCleanableLocal
				members[idx].IsRecommendedDel = !isExempt
			} else {
				members[idx].Classification = DedupeClassLocalOnlyNo115
				members[idx].ActionHint = DedupeHintNeedBatchUpload115
				members[idx].IsRecommendedDel = false
				groupClass = DedupeClassLocalOnlyNo115
			}
		}
		// Keep the highest-scoring 115 .strm if it covers the best local tier; otherwise lower 115 .strm can be replaced after upload.
		keptBest115 := false
		for _, idx := range strmItems {
			if !keptBest115 && resolutionTier(members[idx].Resolution) >= bestLocalTier {
				members[idx].Classification = DedupeClassLocalWith115Exists
				members[idx].ActionHint = DedupeHintKeep
				members[idx].IsRecommendedDel = false
				keptBest115 = true
			} else if !keptBest115 && best115Tier >= bestLocalTier {
				members[idx].Classification = DedupeClassLocalWith115Exists
				members[idx].ActionHint = DedupeHintKeep
				members[idx].IsRecommendedDel = false
				keptBest115 = true
			} else {
				members[idx].Classification = DedupeClassMultiVersion
				members[idx].ActionHint = DedupeHintDelete115RebuildSTRM
				members[idx].IsRecommendedDel = !isExempt
			}
		}
		return members, groupClass
	}

	// Rule 2: Movie same-directory dual version vs cross-directory duplicate.
	// Scheme 1: Same-directory movies allow 1080p + 4K dual-slot coexistence.
	// Best 4K AND best 1080p are BOTH marked DedupeHintKeep (IsRecommendedDel = false);
	// only extra same-slot duplicates or <=720p alongside 1080p/4K are marked for cleanup.
	if isMovie {
		if len(uniqueDirs) <= 1 {
			groupClass = DedupeClassSameDirDualVersion
			candidates := make([]MovieWashCandidate, len(members))
			for i, m := range members {
				cand := MovieWashCandidate{
					ItemID:         m.ItemID,
					Title:          m.Title,
					TMDBID:         m.TMDBID,
					LibraryName:    m.LibraryName,
					FileName:       m.FileName,
					FilePath:       m.FilePath,
					DirPath:        m.DirPath,
					IsSTRM:         m.IsSTRM,
					StorageType:    m.StorageType,
					Cloud115FileID: m.Cloud115FileID,
					Cloud115CID:    m.Cloud115CID,
					Resolution:     m.Resolution,
					VideoCodec:     m.VideoCodec,
					AudioCodec:     m.AudioCodec,
					Bitrate:        m.Bitrate,
					SizeBytes:      int64(m.SizeBytes),
					HasHDR:         m.HasHDR,
					HasDoVi:        m.HasDoVi,
					HasChiSub:      m.HasChiSub,
					HasASSSub:      m.HasASSSub,
				}
				ScoreMovieWashCandidate(&cand, nil)
				if policy.isCustomOrNonDefault() && !cand.HardGateRejected {
					cand.Score = policy.scoreItem(m)
				}
				candidates[i] = cand
			}

			eval := EvaluateMovieDualSlotWash(members[0].GroupKey, candidates, DefaultMovieWashConfig())
			keptIDs := make(map[string]struct{}, len(eval.Kept))
			for _, w := range eval.Kept {
				keptIDs[w.ItemID] = struct{}{}
			}
			scoreByID := make(map[string]int, len(candidates))
			for _, c := range candidates {
				scoreByID[c.ItemID] = c.Score
			}

			for i := range members {
				members[i].Classification = DedupeClassSameDirDualVersion
				if sc, ok := scoreByID[members[i].ItemID]; ok {
					members[i].Score = sc
				}
				if _, keep := keptIDs[members[i].ItemID]; keep {
					members[i].ActionHint = DedupeHintKeep
					members[i].IsRecommendedDel = false
				} else {
					if members[i].IsSTRM {
						members[i].ActionHint = DedupeHintDelete115RebuildSTRM
					} else {
						members[i].ActionHint = DedupeHintMergeSameDir
					}
					members[i].IsRecommendedDel = !isExempt
				}
			}
			// Keep winners ordered before evicted duplicates for predictable UI & test output.
			sort.SliceStable(members, func(i, j int) bool {
				iKeep := members[i].ActionHint == DedupeHintKeep
				jKeep := members[j].ActionHint == DedupeHintKeep
				if iKeep != jKeep {
					return iKeep
				}
				if resolutionTier(members[i].Resolution) != resolutionTier(members[j].Resolution) {
					return resolutionTier(members[i].Resolution) > resolutionTier(members[j].Resolution)
				}
				return members[i].Score > members[j].Score
			})
			return members, groupClass
		}

		groupClass = DedupeClassCrossDirDuplicate
		for i := range members {
			members[i].Classification = DedupeClassCrossDirDuplicate
			if i == 0 {
				if !members[i].IsSTRM && !has115 {
					members[i].ActionHint = DedupeHintNeedBatchUpload115
				} else {
					members[i].ActionHint = DedupeHintKeep
				}
				members[i].IsRecommendedDel = false
			} else if members[i].IsSTRM {
				members[i].ActionHint = DedupeHintMove115ThenMerge
				members[i].IsRecommendedDel = !isExempt
			} else {
				members[i].ActionHint = DedupeHintNeedBatchUpload115
				members[i].IsRecommendedDel = false
			}
		}
		return members, groupClass
	}

	// Non-movie (Episode) duplicates without mixed local+115:
	if len(uniqueDirs) > 1 {
		groupClass = DedupeClassCrossDirDuplicate
	}
	for i := range members {
		members[i].Classification = groupClass
		if i == 0 {
			if !members[i].IsSTRM && !has115 {
				members[i].ActionHint = DedupeHintNeedBatchUpload115
			} else {
				members[i].ActionHint = DedupeHintKeep
			}
			members[i].IsRecommendedDel = false
		} else if members[i].IsSTRM {
			members[i].ActionHint = DedupeHintDelete115RebuildSTRM
			members[i].IsRecommendedDel = !isExempt
		} else {
			// Pure local duplicate: only lower-quality redundant local copy is cleanable once best local exists; never bare-delete unique best.
			members[i].ActionHint = DedupeHintNeedBatchUpload115
			members[i].IsRecommendedDel = false
		}
	}
	return members, groupClass
}

// CreateDedupePlan builds a DryRun-default remediation plan respecting all 115 iron rules.
func (s *Service) CreateDedupePlan(ctx context.Context, req DedupePlanRequest) (DedupePlan, error) {
	items, err := s.store.ListDedupeResults(ctx, DedupeFilter{IncludeExempt: false})
	if err != nil {
		return DedupePlan{}, err
	}

	groupFilter := make(map[string]struct{}, len(req.GroupKeys))
	for _, k := range req.GroupKeys {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			groupFilter[trimmed] = struct{}{}
		}
	}
	itemFilter := make(map[string]struct{}, len(req.ItemIDs))
	for _, id := range req.ItemIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			itemFilter[trimmed] = struct{}{}
		}
	}

	actions, summary := buildDedupePlanActions(items, groupFilter, itemFilter, strings.TrimSpace(req.Target115CID))

	dryRun := boolPtrVal(req.DryRun, true)
	now := s.nowFn().UTC()
	plan := DedupePlan{
		ID:        fmt.Sprintf("dplan-%d", now.UnixNano()),
		Status:    "planned",
		DryRun:    dryRun,
		Summary:   summary,
		Actions:   actions,
		CreatedAt: formatSQLiteTime(now),
		UpdatedAt: formatSQLiteTime(now),
	}
	if err := s.store.SaveDedupePlan(ctx, plan); err != nil {
		return DedupePlan{}, err
	}
	return plan, nil
}

func buildDedupePlanActions(items []DedupeItem, groupFilter, itemFilter map[string]struct{}, target115CID string) ([]DedupePlanAction, map[string]int) {
	groups := groupDedupeItems(items)
	var actions []DedupePlanAction
	summary := map[string]int{
		"total_actions":           0,
		"merge_same_dir":          0,
		"move_115_and_rebuild":    0,
		"delete_115_and_rebuild":  0,
		"clean_local_with_115":    0,
		"batch_upload_115":        0,
		"blocked_cross_dir_merge": 0,
	}

	seq := 0
	for _, g := range groups {
		if g.IsExempt {
			continue
		}
		if len(groupFilter) > 0 {
			if _, ok := groupFilter[g.GroupKey]; !ok {
				continue
			}
		}

		// Determine primary target directory in case cross-dir 115 move is needed.
		primaryCID := strings.TrimSpace(target115CID)
		if primaryCID == "" && len(g.Items) > 0 {
			for _, gi := range g.Items {
				if strings.TrimSpace(gi.Cloud115CID) != "" {
					primaryCID = strings.TrimSpace(gi.Cloud115CID)
					break
				}
			}
		}

		for _, it := range g.Items {
			if len(itemFilter) > 0 {
				if _, ok := itemFilter[it.ItemID]; !ok {
					continue
				}
			}
			if it.ActionHint == DedupeHintKeep || it.ActionHint == "" {
				continue
			}

			seq++
			act := DedupePlanAction{
				ActionID:       fmt.Sprintf("act-%d", seq),
				GroupKey:       g.GroupKey,
				Title:          it.Title,
				ItemID:         it.ItemID,
				FilePath:       it.FilePath,
				DirPath:        it.DirPath,
				IsSTRM:         it.IsSTRM,
				StorageType:    it.StorageType,
				Cloud115FileID: it.Cloud115FileID,
				TargetCID:      primaryCID,
				Classification: g.Classification,
			}

			switch it.ActionHint {
			case DedupeHintMergeSameDir:
				if g.Classification == DedupeClassCrossDirDuplicate {
					act.ActionType = DedupeActionMove115RebuildSTRM
					act.Requires115 = it.IsSTRM
					act.RequiresSTRM = it.IsSTRM
					act.Blocked = true
					act.BlockReason = ErrCrossDirMergeForbidden.Error()
					summary["blocked_cross_dir_merge"]++
				} else {
					act.ActionType = DedupeActionMergeSameDir
					act.Requires115 = it.IsSTRM
					act.RequiresSTRM = it.IsSTRM
					act.Reason = "same-directory dual version eligible for merge"
					summary["merge_same_dir"]++
				}
			case DedupeHintMove115ThenMerge:
				act.ActionType = DedupeActionMove115RebuildSTRM
				act.Requires115 = true
				act.RequiresSTRM = true
				act.Reason = "cross-directory duplicate: move on 115 source drive first then rebuild .strm"
				summary["move_115_and_rebuild"]++
			case DedupeHintDelete115RebuildSTRM:
				act.ActionType = DedupeActionDelete115RebuildSTRM
				act.Requires115 = true
				act.RequiresSTRM = true
				act.Reason = "115 .strm duplicate: delete on 115 source drive first then rebuild .strm"
				summary["delete_115_and_rebuild"]++
			case DedupeHintCleanableLocal:
				act.ActionType = DedupeActionCleanLocalWith115
				act.Requires115 = false
				act.RequiresSTRM = false
				act.Reason = "115 already holds covered version; safe to clean redundant local file"
				summary["clean_local_with_115"]++
			case DedupeHintNeedBatchUpload115:
				act.ActionType = DedupeActionBatchUpload115
				act.Requires115 = true
				act.RequiresSTRM = true
				act.Reason = "unique local source not yet on 115; batch upload to 115 with throttle and rebuild .strm"
				summary["batch_upload_115"]++
			default:
				continue
			}

			summary["total_actions"]++
			actions = append(actions, act)
		}
	}
	return actions, summary
}

// ExecuteDedupe validates safety gates and either previews (DryRun=true) or executes (DryRun=false && Confirm=true).
// Authoritative actions are always loaded from the persisted DedupePlan or regenerated from persisted dedupe_results;
// client-supplied req.Actions are NEVER executed directly and may only act as a strictly verified subset filter.
func (s *Service) ExecuteDedupe(ctx context.Context, req DedupeExecuteRequest) (DedupeExecutionResult, error) {
	dryRun := boolPtrVal(req.DryRun, true)
	if !dryRun && !req.Confirm {
		return DedupeExecutionResult{}, ErrConfirmationRequired
	}
	if s.dryRun {
		dryRun = true
	}

	// Build group index from persisted results to verify cross-dir, resolution-tier, and 115-existence gates.
	allResults, err := s.store.ListDedupeResults(ctx, DedupeFilter{IncludeExempt: true})
	if err != nil {
		return DedupeExecutionResult{}, err
	}
	groupMap := make(map[string]DedupeGroup)
	for _, g := range groupDedupeItems(allResults) {
		groupMap[g.GroupKey] = g
	}

	var plan *DedupePlan
	var actions []DedupePlanAction
	planID := strings.TrimSpace(req.PlanID)

	if planID != "" {
		loaded, err := s.store.GetDedupePlan(ctx, planID)
		if err != nil {
			return DedupeExecutionResult{}, err
		}
		plan = &loaded
		if len(req.Actions) == 0 {
			actions = loaded.Actions
		} else {
			matched, err := verifyClientSubsetActions(req.Actions, loaded.Actions)
			if err != nil {
				return DedupeExecutionResult{}, err
			}
			actions = matched
		}
	} else {
		nonExempt := make([]DedupeItem, 0, len(allResults))
		for _, it := range allResults {
			if !it.IsExempt {
				nonExempt = append(nonExempt, it)
			}
		}
		serverActions, _ := buildDedupePlanActions(nonExempt, nil, nil, "")
		if len(req.Actions) == 0 {
			actions = serverActions
		} else {
			// Enforce iron-rule gates on explicitly requested actions first so direct violations
			// surface their specific 422 domain error, then strictly match against server-regenerated actions.
			for _, cAct := range req.Actions {
				if err := s.validateDedupeActionGate(cAct, groupMap, dryRun); err != nil {
					return DedupeExecutionResult{}, err
				}
			}
			matched, err := verifyClientSubsetActions(req.Actions, serverActions)
			if err != nil {
				return DedupeExecutionResult{}, err
			}
			actions = matched
		}
	}

	if len(actions) == 0 {
		return DedupeExecutionResult{}, fmt.Errorf("%w: no dedupe actions provided", ErrInvalidArgument)
	}

	// Pre-flight safety gates on ALL actions BEFORE any write occurs.
	for _, act := range actions {
		if err := s.validateDedupeActionGate(act, groupMap, dryRun); err != nil {
			return DedupeExecutionResult{}, err
		}
	}

	outcomes := make([]DedupeActionOutcome, 0, len(actions))
	var executedCount, previewedCount, skippedCount int

	for _, act := range actions {
		if act.Blocked {
			skippedCount++
			outcomes = append(outcomes, DedupeActionOutcome{
				ActionID:   act.ActionID,
				ItemID:     act.ItemID,
				ActionType: act.ActionType,
				Status:     "skipped",
				Steps:      []string{"blocked: " + act.BlockReason},
			})
			continue
		}

		if dryRun {
			previewedCount++
			outcomes = append(outcomes, DedupeActionOutcome{
				ActionID:    act.ActionID,
				ItemID:      act.ItemID,
				ActionType:  act.ActionType,
				Status:      "previewed",
				Steps:       describeDedupeActionSteps(act),
				STRMRebuilt: false,
			})
			continue
		}

		steps, strmRebuilt, execErr := s.executeSingleDedupeAction(ctx, act, groupMap)
		if execErr != nil {
			if plan != nil {
				plan.Status = "failed"
				plan.LastError = execErr.Error()
				_ = s.store.SaveDedupePlan(ctx, *plan)
			}
			return DedupeExecutionResult{}, execErr
		}
		executedCount++
		outcomes = append(outcomes, DedupeActionOutcome{
			ActionID:    act.ActionID,
			ItemID:      act.ItemID,
			ActionType:  act.ActionType,
			Status:      "executed",
			Steps:       steps,
			STRMRebuilt: strmRebuilt,
		})
	}

	nowStr := formatSQLiteTime(s.nowFn())
	res := DedupeExecutionResult{
		Status:     "success",
		PlanID:     req.PlanID,
		DryRun:     dryRun,
		Confirmed:  req.Confirm,
		Executed:   executedCount,
		Previewed:  previewedCount,
		Skipped:    skippedCount,
		Outcomes:   outcomes,
		ExecutedAt: nowStr,
	}

	if plan != nil {
		if dryRun {
			plan.Status = "dry_run_ok"
		} else {
			plan.Status = "completed"
			plan.DryRun = false
			plan.ExecutedAt = nowStr
		}
		if raw, err := json.Marshal(res); err == nil {
			plan.ExecutionJSON = string(raw)
		}
		_ = s.store.SaveDedupePlan(ctx, *plan)
	}

	return res, nil
}

func verifyClientSubsetActions(clientActions []DedupePlanAction, authoritative []DedupePlanAction) ([]DedupePlanAction, error) {
	byActionID := make(map[string]DedupePlanAction, len(authoritative))
	byItemID := make(map[string][]DedupePlanAction, len(authoritative))
	for _, pAct := range authoritative {
		if pAct.ActionID != "" {
			byActionID[pAct.ActionID] = pAct
		}
		if pAct.ItemID != "" {
			byItemID[pAct.ItemID] = append(byItemID[pAct.ItemID], pAct)
		}
	}

	seen := make(map[string]struct{}, len(clientActions))
	out := make([]DedupePlanAction, 0, len(clientActions))
	for _, cAct := range clientActions {
		var matched DedupePlanAction
		var found bool

		aid := strings.TrimSpace(cAct.ActionID)
		iid := strings.TrimSpace(cAct.ItemID)
		if aid != "" {
			if pAct, ok := byActionID[aid]; ok {
				matched = pAct
				found = true
			}
		} else if iid != "" {
			if candidates := byItemID[iid]; len(candidates) == 1 {
				matched = candidates[0]
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("%w: action_id=%q item_id=%q not present in authoritative dedupe plan", ErrInvalidDedupeAction, cAct.ActionID, cAct.ItemID)
		}
		if cAct.GroupKey != matched.GroupKey ||
			cAct.ItemID != matched.ItemID ||
			normalizeSlashPath(cAct.FilePath) != normalizeSlashPath(matched.FilePath) ||
			cAct.ActionType != matched.ActionType {
			return nil, fmt.Errorf("%w: action %q fields do not match authoritative dedupe plan", ErrInvalidDedupeAction, fallbackString(cAct.ActionID, cAct.ItemID))
		}
		if cAct.Cloud115FileID != "" && matched.Cloud115FileID != "" && cAct.Cloud115FileID != matched.Cloud115FileID {
			return nil, fmt.Errorf("%w: action %q cloud115_file_id mismatch", ErrInvalidDedupeAction, fallbackString(cAct.ActionID, cAct.ItemID))
		}
		dedupKey := matched.ActionID + "|" + matched.ItemID
		if _, dup := seen[dedupKey]; dup {
			continue
		}
		seen[dedupKey] = struct{}{}
		out = append(out, matched)
	}
	return out, nil
}

func (s *Service) validateDedupeActionGate(act DedupePlanAction, groupMap map[string]DedupeGroup, dryRun bool) error {
	isSTRM := act.IsSTRM || isSTRMPath(act.FilePath) || strings.EqualFold(act.StorageType, StorageCloud115STRM)
	action := strings.ToLower(strings.TrimSpace(act.ActionType))

	// Gate 1: NEVER allow direct local deletion of 115 .strm entries.
	if isSTRM && (action == DedupeActionDeleteLocalOnly || action == "direct_local_delete" || action == "delete_local") {
		return ErrSTRMDirectDeleteForbidden
	}

	// Gate 2: Movie merging is ONLY allowed for same-directory dual versions; reject cross-dir merge.
	if action == DedupeActionMergeSameDir {
		if act.Classification == DedupeClassCrossDirDuplicate {
			return ErrCrossDirMergeForbidden
		}
		if g, ok := groupMap[act.GroupKey]; ok {
			if g.Classification == DedupeClassCrossDirDuplicate {
				return ErrCrossDirMergeForbidden
			}
			dirs := make(map[string]struct{})
			for _, m := range g.Items {
				if m.DirPath != "" {
					dirs[m.DirPath] = struct{}{}
				}
			}
			if len(dirs) > 1 {
				return ErrCrossDirMergeForbidden
			}
		}
	}

	// Gate 3: NEVER bare-delete a unique local source file without equal-or-higher 115 backup.
	if !isSTRM && (action == DedupeActionDeleteLocalOnly || action == DedupeActionCleanLocalWith115) {
		if act.Classification == DedupeClassLocalOnlyNo115 {
			return ErrUniqueLocalDeleteForbidden
		}
		if action == DedupeActionDeleteLocalOnly {
			return ErrUniqueLocalDeleteForbidden
		}
		// For clean_local_with_115, ensure a 115 .strm copy with >= resolution tier exists in the persisted group.
		g, ok := groupMap[act.GroupKey]
		if !ok || !groupHasCovered115Copy(g, act) {
			return ErrUniqueLocalDeleteForbidden
		}
	}

	// Gate 4: 115 mutations MUST have a real Cloud115FileID (never fallback to Emby ItemID) and TargetCID for move.
	if !dryRun && !act.Blocked {
		switch action {
		case DedupeActionDelete115RebuildSTRM:
			if strings.TrimSpace(act.Cloud115FileID) == "" {
				return ErrMissingCloud115FileID
			}
		case DedupeActionMove115RebuildSTRM:
			if strings.TrimSpace(act.Cloud115FileID) == "" {
				return ErrMissingCloud115FileID
			}
			if strings.TrimSpace(act.TargetCID) == "" {
				return fmt.Errorf("%w: target_cid is required for 115 move", ErrInvalidArgument)
			}
		}
	}

	return nil
}

func (s *Service) executeSingleDedupeAction(ctx context.Context, act DedupePlanAction, groupMap map[string]DedupeGroup) ([]string, bool, error) {
	switch act.ActionType {
	case DedupeActionDelete115RebuildSTRM:
		if s.cloud115 == nil || !s.cloud115.Configured() {
			return nil, false, fmt.Errorf("%w: cloud115 client is required to delete 115 source", ErrDependencyNotConfigured)
		}
		if s.cms == nil || !s.cms.Configured() {
			return nil, false, fmt.Errorf("%w: cms client is required to rebuild .strm", ErrDependencyNotConfigured)
		}
		fileID := strings.TrimSpace(act.Cloud115FileID)
		if fileID == "" {
			return nil, false, ErrMissingCloud115FileID
		}
		if err := s.cloud115.DeleteFile(ctx, fileID); err != nil {
			return nil, false, fmt.Errorf("delete 115 source %s: %w", fileID, err)
		}
		if _, err := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
			TargetPath: act.DirPath,
			Paths:      []string{act.FilePath},
			Reason:     "dedupe_delete_115",
		}); err != nil {
			return nil, false, fmt.Errorf("cms rebuild strm after 115 delete: %w", err)
		}
		return []string{
			"cloud115.DeleteFile:" + fileID,
			"cms.RebuildSTRM:" + act.DirPath,
		}, true, nil

	case DedupeActionMove115RebuildSTRM:
		if s.cloud115 == nil || !s.cloud115.Configured() {
			return nil, false, fmt.Errorf("%w: cloud115 client is required to move 115 source", ErrDependencyNotConfigured)
		}
		if s.cms == nil || !s.cms.Configured() {
			return nil, false, fmt.Errorf("%w: cms client is required to rebuild .strm", ErrDependencyNotConfigured)
		}
		if strings.TrimSpace(act.TargetCID) == "" {
			return nil, false, fmt.Errorf("%w: target_cid is required for 115 move", ErrInvalidArgument)
		}
		fileID := strings.TrimSpace(act.Cloud115FileID)
		if fileID == "" {
			return nil, false, ErrMissingCloud115FileID
		}
		if err := s.cloud115.MoveFile(ctx, fileID, act.TargetCID); err != nil {
			return nil, false, fmt.Errorf("move 115 source %s -> %s: %w", fileID, act.TargetCID, err)
		}
		if _, err := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
			CID:        act.TargetCID,
			TargetPath: act.DirPath,
			Paths:      []string{act.FilePath},
			Reason:     "dedupe_move_115",
		}); err != nil {
			return nil, false, fmt.Errorf("cms rebuild strm after 115 move: %w", err)
		}
		return []string{
			fmt.Sprintf("cloud115.MoveFile:%s->%s", fileID, act.TargetCID),
			"cms.RebuildSTRM:" + act.TargetCID,
		}, true, nil

	case DedupeActionBatchUpload115:
		if s.cloud115 == nil || !s.cloud115.Configured() {
			return nil, false, fmt.Errorf("%w: cloud115 client is required to batch upload local file", ErrDependencyNotConfigured)
		}
		if s.cms == nil || !s.cms.Configured() {
			return nil, false, fmt.Errorf("%w: cms client is required to rebuild .strm after upload", ErrDependencyNotConfigured)
		}
		if checker, ok := s.cloud115.(interface{ SupportsUpload() bool }); ok && !checker.SupportsUpload() {
			return nil, false, ErrLocalUploadNotSupported
		}
		upRes, err := s.cloud115.UploadFile(ctx, Cloud115UploadRequest{
			LocalPath: act.FilePath,
			TargetCID: act.TargetCID,
			FileName:  path.Base(normalizeSlashPath(act.FilePath)),
		})
		if err != nil {
			return nil, false, fmt.Errorf("upload local file %s to 115: %w", act.FilePath, err)
		}
		if upRes == nil || strings.TrimSpace(upRes.FileID) == "" {
			return nil, false, ErrLocalUploadNotSupported
		}
		if _, err := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
			CID:        act.TargetCID,
			TargetPath: act.DirPath,
			Reason:     "dedupe_batch_upload_115",
		}); err != nil {
			return nil, false, fmt.Errorf("cms rebuild strm after upload: %w", err)
		}
		return []string{
			"cloud115.UploadFile:" + upRes.FileID,
			"cms.RebuildSTRM",
		}, true, nil

	case DedupeActionCleanLocalWith115:
		// Re-verify 115 equal/higher tier coverage via persisted group before deleting local file.
		if g, ok := groupMap[act.GroupKey]; !ok || !groupHasCovered115Copy(g, act) {
			return nil, false, ErrUniqueLocalDeleteForbidden
		}
		if err := s.localFiles.RemoveFile(ctx, act.FilePath); err != nil {
			return nil, false, fmt.Errorf("remove redundant local file %s: %w", act.FilePath, err)
		}
		return []string{
			"verify_115_copy_exists",
			"local.RemoveFile:" + act.FilePath,
		}, false, nil

	case DedupeActionMergeSameDir:
		if s.emby != nil && s.emby.Configured() && act.ItemID != "" {
			_ = s.emby.RefreshItem(ctx, strings.Split(act.ItemID, "#")[0])
		}
		return []string{
			"verify_same_directory_dual_version",
			"emby.RefreshItem:" + act.ItemID,
		}, false, nil

	default:
		return nil, false, fmt.Errorf("%w: unsupported dedupe action %q", ErrInvalidArgument, act.ActionType)
	}
}

func describeDedupeActionSteps(act DedupePlanAction) []string {
	switch act.ActionType {
	case DedupeActionDelete115RebuildSTRM:
		return []string{"cloud115.DeleteFile", "cms.RebuildSTRM"}
	case DedupeActionMove115RebuildSTRM:
		return []string{"cloud115.MoveFile", "cms.RebuildSTRM"}
	case DedupeActionBatchUpload115:
		return []string{"cloud115.UploadFile", "cms.RebuildSTRM"}
	case DedupeActionCleanLocalWith115:
		return []string{"verify_115_copy_exists", "local.RemoveFile"}
	case DedupeActionMergeSameDir:
		return []string{"verify_same_directory_dual_version", "emby.RefreshItem"}
	default:
		return []string{act.ActionType}
	}
}

func itemResolutionTier(resolution, filePath, title string) int {
	if t := resolutionTier(resolution); t > 0 {
		return t
	}
	_, t := detectResolution(0, 0, filePath+" "+title)
	return t
}

func groupHasCovered115Copy(g DedupeGroup, act DedupePlanAction) bool {
	localTier := 0
	normActPath := normalizeSlashPath(act.FilePath)
	for _, it := range g.Items {
		if (act.ItemID != "" && it.ItemID == act.ItemID) ||
			(normActPath != "" && normalizeSlashPath(it.FilePath) == normActPath) {
			localTier = itemResolutionTier(it.Resolution, it.FilePath, it.Title)
			break
		}
	}
	if localTier == 0 {
		localTier = itemResolutionTier("", act.FilePath, act.Title)
	}

	best115Tier := 0
	has115 := false
	for _, it := range g.Items {
		if it.IsSTRM || isSTRMPath(it.FilePath) || strings.EqualFold(it.StorageType, StorageCloud115STRM) {
			has115 = true
			if t := itemResolutionTier(it.Resolution, it.FilePath, it.Title); t > best115Tier {
				best115Tier = t
			}
		}
	}
	return has115 && best115Tier >= localTier
}

func groupDedupeItems(items []DedupeItem) []DedupeGroup {
	if len(items) == 0 {
		return []DedupeGroup{}
	}
	byKey := make(map[string]*DedupeGroup)
	var keys []string
	for _, it := range items {
		g, ok := byKey[it.GroupKey]
		if !ok {
			g = &DedupeGroup{
				GroupKey:       it.GroupKey,
				TMDBID:         it.TMDBID,
				MediaType:      it.MediaType,
				Title:          it.Title,
				Classification: it.Classification,
				IsExempt:       it.IsExempt,
			}
			byKey[it.GroupKey] = g
			keys = append(keys, it.GroupKey)
		}
		if g.Classification == "" || g.Classification == DedupeClassMultiVersion {
			if it.Classification != "" {
				g.Classification = it.Classification
			}
		}
		if it.Classification == DedupeClassLocalOnlyNo115 {
			g.Classification = DedupeClassLocalOnlyNo115
		}
		g.Items = append(g.Items, it)
	}
	sort.Strings(keys)
	out := make([]DedupeGroup, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byKey[k])
	}
	return out
}

func buildDedupeGroupKey(it EmbyMediaItem) string {
	tmdbID := extractTMDBID(it.ProviderIDs)
	mtype := strings.ToLower(strings.TrimSpace(it.Type))
	if mtype == "" {
		mtype = "movie"
	}
	if mtype == "episode" {
		if tmdbID > 0 {
			return fmt.Sprintf("episode:tmdb:%d:S%02dE%02d", tmdbID, it.ParentIndexNumber, it.IndexNumber)
		}
		series := strings.ToLower(strings.TrimSpace(fallbackString(it.SeriesName, it.Name)))
		if series == "" {
			return ""
		}
		return fmt.Sprintf("episode:title:%s:S%02dE%02d", series, it.ParentIndexNumber, it.IndexNumber)
	}
	if tmdbID > 0 {
		return fmt.Sprintf("movie:tmdb:%d", tmdbID)
	}
	title := strings.ToLower(strings.TrimSpace(it.Name))
	if title == "" {
		return ""
	}
	return fmt.Sprintf("movie:title:%s:%d", title, it.ProductionYear)
}

func buildDedupeItem(scanID, groupKey string, it EmbyMediaItem, src *EmbyMediaSource) DedupeItem {
	qa := analyzeMediaQuality(it, src)
	tmdbID := extractTMDBID(it.ProviderIDs)
	tmdbStr := ""
	if tmdbID > 0 {
		tmdbStr = strconv.Itoa(tmdbID)
	}
	var c115FileID, c115CID string
	if qa.IsSTRM && qa.FilePath != "" {
		c115FileID, c115CID = parse115MetadataFromSTRM(qa.FilePath)
	}
	return DedupeItem{
		ScanID:         scanID,
		GroupKey:       groupKey,
		TMDBID:         tmdbStr,
		MediaType:      fallbackString(it.Type, "Movie"),
		Title:          it.Name,
		SeasonNum:      it.ParentIndexNumber,
		EpisodeNum:     it.IndexNumber,
		ItemID:         it.ID,
		FileName:       qa.FileName,
		FilePath:       qa.FilePath,
		DirPath:        qa.DirPath,
		IsSTRM:         qa.IsSTRM,
		StorageType:    qa.Storage,
		Cloud115FileID: c115FileID,
		Cloud115CID:    c115CID,
		Resolution:     qa.Resolution,
		Bitrate:        qa.Bitrate,
		SizeBytes:      float64(qa.SizeBytes),
		VideoCodec:     qa.VideoCodec,
		AudioCodec:     qa.AudioCodec,
		HasHDR:         qa.HasHDR,
		HasDoVi:        qa.HasDoVi,
		HasChiSub:      qa.HasChiSub,
		HasASSSub:      qa.HasASSSub,
		Score:          qa.Score,
		LibraryName:    it.LibraryName,
	}
}

func fileStem(name string) string {
	base := path.Base(normalizeSlashPath(strings.TrimSpace(name)))
	ext := path.Ext(base)
	if ext != "" && len(base) > len(ext) {
		return strings.TrimSuffix(base, ext)
	}
	return base
}

func parse115MetadataFromSTRM(strmPath string) (fileID string, cid string) {
	f, err := os.Open(strmPath)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", ""
	}
	content := strings.TrimSpace(string(raw))
	if content == "" {
		return "", ""
	}
	u, err := url.Parse(content)
	if err != nil {
		return "", ""
	}
	q := u.Query()
	fileID = firstNonEmpty(q.Get("file_id"), q.Get("fid"))
	cid = firstNonEmpty(q.Get("cid"), q.Get("pid"), q.Get("parent_cid"))
	return fileID, cid
}

func matchCloud115FileForSTRM(m DedupeItem, files []Cloud115File) (Cloud115File, bool) {
	strmStem := strings.ToLower(fileStem(m.FileName))
	if strmStem == "" {
		strmStem = strings.ToLower(fileStem(m.FilePath))
	}
	var tierMatches []Cloud115File
	mTier := itemResolutionTier(m.Resolution, m.FilePath, m.Title)
	for _, cf := range files {
		if cf.IsDir || strings.TrimSpace(cf.FileID) == "" {
			continue
		}
		cfStem := strings.ToLower(fileStem(cf.Name))
		if strmStem != "" && cfStem == strmStem {
			return cf, true
		}
		_, cTier := detectResolution(0, 0, cf.Name+" "+cf.Resolution)
		if mTier > 0 && cTier == mTier {
			tierMatches = append(tierMatches, cf)
		}
	}
	if len(tierMatches) == 1 {
		return tierMatches[0], true
	}
	return Cloud115File{}, false
}
