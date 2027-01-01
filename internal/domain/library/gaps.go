package library

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	reSeasonEpisode = regexp.MustCompile(`(?i)S(\d{1,3})\s*[.\-_ ]?\s*E(\d{1,4})`)
	reXSeasonEp     = regexp.MustCompile(`(?i)\b(\d{1,2})x(\d{1,4})\b`)
	reEpOnly        = regexp.MustCompile(`(?i)(?:\bEP?|\bEpisode[\s._-]?|第\s*)(\d{1,4})(?:\s*集)?`)
)

// GetGapSummary aggregates current gap counts, top series, and last scan metadata.
func (s *Service) GetGapSummary(ctx context.Context) (GapSummary, error) {
	var items []GapRecord
	var meta GapScanMeta
	var err error
	if s.nativeGaps(ctx) {
		var stamp time.Time
		items, _, stamp, err = s.fbzGaps(ctx, false)
		meta = nativeGapMeta(items, stamp)
	} else {
		items, _, err = s.store.ListGapRecords(ctx, GapListFilter{Limit: maxPageLimit * 10, Offset: 0})
		if err == nil {
			meta, err = s.store.GetGapScanMeta(ctx)
		}
	}
	if err != nil {
		return GapSummary{}, err
	}

	type agg struct {
		summary GapSeriesSummary
		seasons map[int]struct{}
	}
	bySeries := make(map[string]*agg)
	var openCount, markedCount, ignoredCount int

	for _, it := range items {
		switch it.Status {
		case 0:
			openCount++
		case 1:
			markedCount++
		case 2:
			ignoredCount++
		}
		a, ok := bySeries[it.SeriesID]
		if !ok {
			a = &agg{
				summary: GapSeriesSummary{
					SeriesID:     it.SeriesID,
					SeriesName:   it.SeriesName,
					SeriesStatus: strings.TrimSpace(it.SeriesStatus),
					SeriesState:  effectiveGapSeriesState(it.SeriesState, it.SeriesStatus),
					TMDBID:       it.TMDBID,
					LibraryName:  it.LibraryName,
				},
				seasons: make(map[int]struct{}),
			}
			bySeries[it.SeriesID] = a
		} else {
			if a.summary.SeriesStatus == "" && strings.TrimSpace(it.SeriesStatus) != "" {
				a.summary.SeriesStatus = strings.TrimSpace(it.SeriesStatus)
			}
			if a.summary.SeriesState == "" {
				a.summary.SeriesState = effectiveGapSeriesState(it.SeriesState, it.SeriesStatus)
			}
		}
		a.summary.MissingCount++
		a.seasons[it.SeasonNumber] = struct{}{}
	}

	top := make([]GapSeriesSummary, 0, len(bySeries))
	for _, a := range bySeries {
		seasons := make([]int, 0, len(a.seasons))
		for sn := range a.seasons {
			seasons = append(seasons, sn)
		}
		sort.Ints(seasons)
		a.summary.Seasons = seasons
		top = append(top, a.summary)
	}
	sort.Slice(top, func(i, j int) bool {
		if top[i].MissingCount != top[j].MissingCount {
			return top[i].MissingCount > top[j].MissingCount
		}
		return top[i].SeriesName < top[j].SeriesName
	})
	if len(top) > 20 {
		top = top[:20]
	}

	return GapSummary{
		Status:       "success",
		TotalMissing: len(items),
		OpenMissing:  openCount,
		MarkedCount:  markedCount,
		IgnoredCount: ignoredCount,
		GapSeries:    len(bySeries),
		TopSeries:    top,
		ScanMeta:     meta,
	}, nil
}

// ListGaps returns paginated missing episodes matching filter.
func (s *Service) ListGaps(ctx context.Context, filter GapListFilter) (GapListResponse, error) {
	seriesState, ok := parseGapSeriesStateFilter(filter.SeriesState)
	if !ok {
		return GapListResponse{}, fmt.Errorf("%w: series_state must be one of: all, ended, ongoing", ErrInvalidArgument)
	}
	filter.SeriesState = seriesState
	limit := clampLimit(filter.Limit, defaultPageLimit, maxPageLimit)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	filter.Limit = limit
	filter.Offset = offset

	var items []GapRecord
	var total int
	var err error
	if s.nativeGaps(ctx) {
		items, _, _, err = s.fbzGaps(ctx, false)
		items, total = filterNativeGaps(items, filter)
	} else {
		items, total, err = s.store.ListGapRecords(ctx, filter)
	}
	if err != nil {
		return GapListResponse{}, err
	}
	return GapListResponse{
		Status: "success",
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

// GetGapScanMeta returns the latest gap scan progress and summary metadata.
func (s *Service) GetGapScanMeta(ctx context.Context) (GapScanMeta, error) {
	if s.nativeGaps(ctx) {
		rows, _, stamp, err := s.fbzGaps(ctx, false)
		if err != nil {
			return GapScanMeta{}, err
		}
		return nativeGapMeta(rows, stamp), nil
	}
	return s.store.GetGapScanMeta(ctx)
}

// ScanGaps compares Emby TV series episodes against TMDB metadata and persists missing episodes.
func (s *Service) ScanGaps(ctx context.Context, req GapScanRequest) (GapScanResult, error) {
	if s.nativeGaps(ctx) {
		if !req.RefreshOnly {
			if err := s.triggerFBZMissingScan(ctx); err != nil {
				return GapScanResult{}, err
			}
		}
		s.invalidateFBZCache()
		rows, _, stamp, err := s.fbzGaps(ctx, true)
		if err != nil {
			return GapScanResult{}, err
		}
		meta := nativeGapMeta(rows, stamp)
		return GapScanResult{Status: "success", ScanID: meta.ScanID, TotalSeries: meta.TotalSeries,
			ScannedSeries: meta.ScannedSeries, GapSeries: meta.GapSeries, TotalMissing: meta.TotalMissing, Meta: meta}, nil
	}
	if s.emby == nil || !s.emby.Configured() {
		return GapScanResult{}, fmt.Errorf("%w: emby client is required for gap scan", ErrDependencyNotConfigured)
	}
	if s.tmdb == nil || !s.tmdb.Configured() {
		return GapScanResult{}, fmt.Errorf("%w: tmdb client is required for gap scan", ErrDependencyNotConfigured)
	}
	if !s.gapScanActive.CompareAndSwap(false, true) {
		return GapScanResult{}, ErrScanInProgress
	}
	defer s.gapScanActive.Store(false)

	now := s.nowFn().UTC()
	scanID := fmt.Sprintf("gap-%d", now.UnixNano())
	todayDate := now.Format("2006-01-02")

	meta := GapScanMeta{
		ScanID:    scanID,
		Status:    "running",
		StartedAt: formatSQLiteTime(now),
	}
	_ = s.store.SaveGapScanMeta(ctx, meta)

	libFilter := make(map[string]struct{}, len(req.LibraryIDs))
	for _, id := range req.LibraryIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			libFilter[trimmed] = struct{}{}
		}
	}

	// Full-library scan: explicit Limit/StartIndex paging (see emby_paging.go).
	seriesList, err := s.listAllEmbyItems(ctx, EmbyItemQuery{
		IncludeTypes: []string{"Series"},
		Recursive:    true,
	})
	if err != nil {
		meta.Status = "failed"
		meta.LastError = err.Error()
		meta.FinishedAt = formatSQLiteTime(s.nowFn())
		_ = s.store.SaveGapScanMeta(ctx, meta)
		return GapScanResult{}, fmt.Errorf("list emby series: %w", err)
	}

	var targets []EmbyMediaItem
	for _, ser := range seriesList {
		if req.SeriesID != "" && ser.ID != req.SeriesID {
			continue
		}
		if len(libFilter) > 0 {
			if _, ok := libFilter[ser.LibraryID]; !ok {
				continue
			}
		}
		targets = append(targets, ser)
	}

	meta.TotalSeries = len(targets)
	var records []GapRecord
	var warnings []string
	gapSeriesSet := make(map[string]struct{})

	for _, ser := range targets {
		tmdbID := extractTMDBID(ser.ProviderIDs)
		if tmdbID <= 0 {
			warnings = append(warnings, fmt.Sprintf("series %q (%s) missing tmdb id", ser.Name, ser.ID))
			meta.ScannedSeries++
			continue
		}

		tmdbSeries, err := s.tmdb.GetSeriesDetail(ctx, tmdbID)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("tmdb series %d (%s): %v", tmdbID, ser.Name, err))
			meta.ScannedSeries++
			continue
		}

		existingEps, err := s.listAllEmbyItems(ctx, EmbyItemQuery{
			SeriesID:     ser.ID,
			IncludeTypes: []string{"Episode"},
			Recursive:    true,
		})
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("emby episodes %s (%s): %v", ser.ID, ser.Name, err))
			meta.ScannedSeries++
			continue
		}

		have := make(map[int]map[int]struct{})
		for _, ep := range existingEps {
			if _, ok := have[ep.ParentIndexNumber]; !ok {
				have[ep.ParentIndexNumber] = make(map[int]struct{})
			}
			have[ep.ParentIndexNumber][ep.IndexNumber] = struct{}{}
		}

		for _, season := range tmdbSeries.Seasons {
			if season.SeasonNumber == 0 && !req.IncludeSpecials {
				continue
			}
			if season.EpisodeCount <= 0 {
				continue
			}
			eps, err := s.tmdb.GetSeasonEpisodes(ctx, tmdbID, season.SeasonNumber)
			if err != nil {
				warnings = append(warnings, fmt.Sprintf("tmdb season %d S%02d: %v", tmdbID, season.SeasonNumber, err))
				continue
			}
			seasonHave := have[season.SeasonNumber]
			for _, ep := range eps {
				if ep.EpisodeNumber <= 0 {
					continue
				}
				if !req.IncludeUnaired && isFutureAirDate(ep.AirDate, todayDate) {
					continue
				}
				if seasonHave != nil {
					if _, exists := seasonHave[ep.EpisodeNumber]; exists {
						continue
					}
				}
				gapSeriesSet[ser.ID] = struct{}{}
				seriesStatus := strings.TrimSpace(tmdbSeries.Status)
				records = append(records, GapRecord{
					SeriesID:      ser.ID,
					SeriesName:    fallbackString(ser.Name, tmdbSeries.Name),
					SeriesStatus:  seriesStatus,
					SeriesState:   NormalizeSeriesState(seriesStatus),
					TMDBID:        strconv.Itoa(tmdbID),
					LibraryID:     ser.LibraryID,
					LibraryName:   ser.LibraryName,
					SeasonNumber:  season.SeasonNumber,
					EpisodeNumber: ep.EpisodeNumber,
					EpisodeName:   ep.Name,
					AirDate:       ep.AirDate,
					Status:        0,
				})
			}
		}
		meta.ScannedSeries++
	}

	if err := s.store.ReplaceGapRecords(ctx, records); err != nil {
		meta.Status = "failed"
		meta.LastError = err.Error()
		meta.FinishedAt = formatSQLiteTime(s.nowFn())
		_ = s.store.SaveGapScanMeta(ctx, meta)
		return GapScanResult{}, err
	}

	meta.Status = "completed"
	meta.GapSeries = len(gapSeriesSet)
	meta.TotalMissing = len(records)
	meta.FinishedAt = formatSQLiteTime(s.nowFn())
	if err := s.store.SaveGapScanMeta(ctx, meta); err != nil {
		return GapScanResult{}, err
	}

	return GapScanResult{
		Status:        "success",
		ScanID:        scanID,
		TotalSeries:   meta.TotalSeries,
		ScannedSeries: meta.ScannedSeries,
		GapSeries:     meta.GapSeries,
		TotalMissing:  meta.TotalMissing,
		Warnings:      warnings,
		Meta:          meta,
	}, nil
}

// ListTransferMarks returns recorded gap transfer marks ordered by most recently updated.
func (s *Service) ListTransferMarks(ctx context.Context) ([]GapTransferMark, error) {
	return s.store.ListTransferMarks(ctx)
}

// CreateTransferMark creates or updates a transfer mark for missing episodes.
func (s *Service) CreateTransferMark(ctx context.Context, req CreateTransferMarkRequest) (GapTransferMark, error) {
	key := strings.TrimSpace(req.ResourceKey)
	if key == "" {
		if req.SeriesName != "" && req.SeasonNumber > 0 {
			key = fmt.Sprintf("%s|S%02d|%s", strings.TrimSpace(req.SeriesName), req.SeasonNumber, strings.TrimSpace(req.ResourceTitle))
		}
	}
	if key == "" {
		return GapTransferMark{}, fmt.Errorf("%w: resource_key is required", ErrInvalidArgument)
	}
	status := strings.TrimSpace(req.Status)
	if status == "" {
		status = "marked"
	}
	return s.store.UpsertTransferMark(ctx, GapTransferMark{
		ID:             key,
		ResourceKey:    key,
		ResourceTitle:  strings.TrimSpace(req.ResourceTitle),
		SeriesID:       strings.TrimSpace(req.SeriesID),
		SeriesName:     strings.TrimSpace(req.SeriesName),
		SeasonNumber:   req.SeasonNumber,
		EpisodeNumbers: req.EpisodeNumbers,
		Status:         status,
		ResponseJSON:   req.ResponseJSON,
	})
}

// DeleteTransferMark removes a transfer mark by resource_key or rowid.
func (s *Service) DeleteTransferMark(ctx context.Context, id string) error {
	return s.store.DeleteTransferMark(ctx, id)
}

// List115Folders lists sub-folders in 115 Cloud Drive under parentCID (defaults to "0").
func (s *Service) List115Folders(ctx context.Context, parentCID string) ([]Cloud115Folder, error) {
	if s.cloud115 == nil || !s.cloud115.Configured() {
		return nil, fmt.Errorf("%w: cloud115 client is not configured", ErrDependencyNotConfigured)
	}
	cid := strings.TrimSpace(parentCID)
	if cid == "" {
		cid = "0"
	}
	folders, err := s.cloud115.ListFolders(ctx, cid)
	if err != nil {
		return nil, fmt.Errorf("list 115 folders: %w", err)
	}
	if folders == nil {
		folders = []Cloud115Folder{}
	}
	return folders, nil
}

// PreviewQuickImport performs a strictly non-destructive dry-run preview mapping 115 files to missing episodes.
func (s *Service) PreviewQuickImport(ctx context.Context, req QuickImportPreviewRequest) (QuickImportPreviewResult, error) {
	if req.SeasonNumber < 0 {
		return QuickImportPreviewResult{}, fmt.Errorf("%w: season_number must be non-negative", ErrInvalidArgument)
	}
	if req.TMDBID <= 0 && strings.TrimSpace(req.SeriesID) == "" {
		return QuickImportPreviewResult{}, fmt.Errorf("%w: tmdb_id or series_id is required", ErrInvalidArgument)
	}

	files := req.Files
	if len(files) == 0 && strings.TrimSpace(req.FolderCID) != "" {
		if s.cloud115 == nil || !s.cloud115.Configured() {
			return QuickImportPreviewResult{}, fmt.Errorf("%w: cloud115 client is required to inspect folder_cid", ErrDependencyNotConfigured)
		}
		found, err := s.cloud115.SearchFiles(ctx, "", strings.TrimSpace(req.FolderCID))
		if err != nil {
			return QuickImportPreviewResult{}, fmt.Errorf("search 115 folder files: %w", err)
		}
		files = found
	}

	// Build missing episodes set from stored gap_records if SeriesID is provided.
	missingSet := make(map[int]GapRecord)
	if req.SeriesID != "" {
		season := req.SeasonNumber
		recs, _, err := s.store.ListGapRecords(ctx, GapListFilter{
			SeriesID: req.SeriesID,
			Season:   &season,
			Limit:    maxPageLimit,
		})
		if err == nil {
			for _, r := range recs {
				missingSet[r.EpisodeNumber] = r
			}
		}
	}
	hasGapRecords := len(missingSet) > 0

	// Fetch TMDB season episodes when TMDB client is available for canonical episode titles.
	tmdbEpMap := make(map[int]TMDBEpisode)
	if req.TMDBID > 0 && s.tmdb != nil && s.tmdb.Configured() {
		if eps, err := s.tmdb.GetSeasonEpisodes(ctx, req.TMDBID, req.SeasonNumber); err == nil {
			for _, ep := range eps {
				tmdbEpMap[ep.EpisodeNumber] = ep
				if !hasGapRecords {
					missingSet[ep.EpisodeNumber] = GapRecord{
						SeriesID:      req.SeriesID,
						SeriesName:    req.SeriesName,
						SeasonNumber:  req.SeasonNumber,
						EpisodeNumber: ep.EpisodeNumber,
						EpisodeName:   ep.Name,
					}
				}
			}
		}
	}

	matched := make([]QuickImportMatchedFile, 0)
	unmatched := make([]string, 0)
	for _, f := range files {
		if f.IsDir {
			continue
		}
		if !isQuickImportCandidateFile(f.Name) {
			unmatched = append(unmatched, f.Name)
			continue
		}
		sn, en, ok := parseSeasonEpisode(f.Name, req.SeasonNumber)
		if !ok || (req.SeasonNumber > 0 && sn != req.SeasonNumber) {
			unmatched = append(unmatched, f.Name)
			continue
		}
		epName := ""
		if te, found := tmdbEpMap[en]; found {
			epName = te.Name
		} else if mr, found := missingSet[en]; found {
			epName = mr.EpisodeName
		}
		var isMissing bool
		if !hasGapRecords {
			isMissing = true
			if _, exists := missingSet[en]; !exists {
				missingSet[en] = GapRecord{
					SeriesID:      req.SeriesID,
					SeriesName:    req.SeriesName,
					SeasonNumber:  sn,
					EpisodeNumber: en,
					EpisodeName:   epName,
				}
			}
		} else {
			_, isMissing = missingSet[en]
		}
		action := "skip_existing"
		if isMissing {
			action = "import_missing"
		}
		matched = append(matched, QuickImportMatchedFile{
			FileID:        f.FileID,
			FileName:      f.Name,
			SeasonNumber:  sn,
			EpisodeNumber: en,
			EpisodeName:   epName,
			IsMissing:     isMissing,
			Action:        action,
		})
	}

	missingList := make([]int, 0, len(missingSet))
	for epNum := range missingSet {
		missingList = append(missingList, epNum)
	}
	sort.Ints(missingList)

	sort.Slice(matched, func(i, j int) bool {
		return matched[i].EpisodeNumber < matched[j].EpisodeNumber
	})

	return QuickImportPreviewResult{
		Status:              "success",
		DryRun:              true,
		SeriesID:            req.SeriesID,
		SeriesName:          req.SeriesName,
		TMDBID:              req.TMDBID,
		SeasonNumber:        req.SeasonNumber,
		FolderCID:           req.FolderCID,
		TargetCID:           req.TargetCID,
		Matched:             matched,
		UnmatchedFiles:      unmatched,
		MissingEpisodes:     missingList,
		RequiresSTRMRebuild: len(matched) > 0,
	}, nil
}

func parseSeasonEpisode(filename string, defaultSeason int) (season int, episode int, ok bool) {
	if m := reSeasonEpisode.FindStringSubmatch(filename); len(m) == 3 {
		sn, _ := strconv.Atoi(m[1])
		en, _ := strconv.Atoi(m[2])
		if en > 0 {
			return sn, en, true
		}
	}
	if m := reXSeasonEp.FindStringSubmatch(filename); len(m) == 3 {
		sn, _ := strconv.Atoi(m[1])
		en, _ := strconv.Atoi(m[2])
		if en > 0 {
			return sn, en, true
		}
	}
	if defaultSeason > 0 {
		if m := reEpOnly.FindStringSubmatch(filename); len(m) == 2 {
			en, _ := strconv.Atoi(m[1])
			if en > 0 {
				return defaultSeason, en, true
			}
		}
	}
	return 0, 0, false
}

func extractTMDBID(ids map[string]string) int {
	if len(ids) == 0 {
		return 0
	}
	for _, key := range []string{"Tmdb", "tmdb", "TMDB", "tmdb_id"} {
		if v := strings.TrimSpace(ids[key]); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

func isFutureAirDate(airDate, todayYYYYMMDD string) bool {
	ad := strings.TrimSpace(airDate)
	if len(ad) < 10 {
		return false
	}
	ad = ad[:10]
	return ad > todayYYYYMMDD
}

func fallbackString(primary, fallback string) string {
	if strings.TrimSpace(primary) != "" {
		return strings.TrimSpace(primary)
	}
	return strings.TrimSpace(fallback)
}

func isQuickImportCandidateFile(name string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	if ext == "" {
		return true
	}
	if isLocalVideoPath(name) || isSTRMPath(name) {
		return true
	}
	switch ext {
	case ".rmvb", ".m4v", ".mpg", ".mpeg", ".vob", ".ogm", ".divx":
		return true
	default:
		return false
	}
}
