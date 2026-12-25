package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	refinerSeasonDirRe       = regexp.MustCompile(`(?i)(?:^|/)(?:season\s*(\d+)|s(\d{1,2})|第\s*(\d+)\s*季)(?:/|$)`)
	refinerSeasonEpRe        = regexp.MustCompile(`(?i)\bS(\d{1,2})E\d{1,3}\b`)
	refinerBraceTagRe        = regexp.MustCompile(`\{[^}]*\}`)
	refinerBracketMetaTagRe  = regexp.MustCompile(`(?i)\[\s*(?:tmdb(?:id)?|imdb(?:id)?|tvdb(?:id)?)\s*[=:\-]\s*[^\]]*\]`)
	refinerParenYearRe       = regexp.MustCompile(`[\(（]\s*\d{4}\s*[\)）]`)
	refinerBracketYearRe     = regexp.MustCompile(`[\[【]\s*\d{4}\s*[\]】]`)
	refinerNonWorkSubdirRe   = regexp.MustCompile(`(?i)^(?:season\s*\d+|s\d{1,2}|第\s*(?:\d+|[零〇一二两三四五六七八九十]{1,3})\s*季|\d{1,2}(?:st|nd|rd|th)\s+season|specials?|sp|ova|oad|extras?|featurettes?|bdmv|stream|backup|clipinf|playlist|certificate|video_ts|audio_ts|(?:cd|disc|disk|dvd)\s*\d+)$`)
)

func isNonWorkContainerSubdir(seg string) bool {
	s := strings.TrimSpace(seg)
	return s == "" || refinerNonWorkSubdirRe.MatchString(s)
}

func stripMediaDirectoryMetaTags(raw string) string {
	s := refinerBraceTagRe.ReplaceAllString(raw, "")
	s = refinerBracketMetaTagRe.ReplaceAllString(s, "")
	s = refinerParenYearRe.ReplaceAllString(s, "")
	s = refinerBracketYearRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func parseSeasonNumberFromItem(it EmbyMediaItem, filePath string) int {
	if it.ParentIndexNumber > 0 {
		return it.ParentIndexNumber
	}
	norm := normalizeSlashPath(filePath)
	if m := refinerSeasonDirRe.FindStringSubmatch(norm); len(m) >= 4 {
		for _, g := range m[1:4] {
			if g != "" {
				if n, err := strconv.Atoi(g); err == nil && n >= 0 {
					return n
				}
			}
		}
	}
	if m := refinerSeasonEpRe.FindStringSubmatch(norm + " " + it.Name); len(m) >= 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n >= 0 {
			return n
		}
	}
	low := strings.ToLower(norm)
	if strings.Contains(low, "/specials/") ||
		strings.Contains(low, "/season 0/") ||
		strings.Contains(low, "/特别篇/") ||
		strings.Contains(low, "/sp/") ||
		strings.Contains(low, "/ova/") ||
		strings.Contains(low, "/extras/") {
		return 0
	}
	return 1
}

func extractSeriesTitleFromPath(filePath, fallback string) string {
	if cleaned := extractWorkTitleFromPath(filePath); cleaned != "" {
		return cleaned
	}
	return strings.TrimSpace(fallback)
}

var knownLibraryOrMountRootSegments = map[string]bool{
	"media":    true,
	"mnt":      true,
	"volumes":  true,
	"volume1":  true,
	"volume2":  true,
	"cloud115": true,
	"115":      true,
	"115影视":    true,
	"data":     true,
	"video":    true,
	"videos":   true,
	"movies":   true,
	"movie":    true,
	"tv":       true,
	"tvshows":  true,
	"shows":    true,
	"series":   true,
	"anime":    true,
	"music":    true,
	"电影":       true,
	"电视剧":      true,
	"剧集":       true,
	"动漫":       true,
	"动画":       true,
	"番剧":       true,
	"国产剧":      true,
	"日韩剧":      true,
	"日剧":       true,
	"韩剧":       true,
	"欧美剧":      true,
	"美剧":       true,
	"英剧":       true,
	"港台剧":      true,
	"外语电影":     true,
	"华语电影":     true,
	"国产电影":     true,
	"动画电影":     true,
	"纪录片":      true,
	"综艺":       true,
	"演唱会":      true,
}

func isKnownLibraryOrMountRootSegment(seg string) bool {
	return knownLibraryOrMountRootSegments[strings.ToLower(strings.TrimSpace(seg))]
}

// extractWorkTitleFromPath walks upward from a media file or directory path,
// skipping intermediate non-work layers (Season X, Specials, BDMV, STREAM, CD1, etc.)
// and preferring nested work folders beneath category/mount prefixes before falling back
// to parts[0] when it is not a known library or mount root segment.
func extractWorkTitleFromPath(filePath string) string {
	norm := normalizeSlashPath(filePath)
	if norm == "" {
		return ""
	}
	parts := strings.Split(strings.Trim(norm, "/"), "/")
	if len(parts) == 0 {
		return ""
	}
	// Determine whether the last segment is a media/strm file or a directory segment.
	startIdx := len(parts) - 1
	lastExt := strings.ToLower(path.Ext(strings.TrimSpace(parts[startIdx])))
	if lastExt == ".strm" || probeMediaExts[lastExt] {
		startIdx--
	}
	if startIdx < 0 {
		return ""
	}
	for i := startIdx; i >= 1; i-- {
		seg := strings.TrimSpace(parts[i])
		if isNonWorkContainerSubdir(seg) {
			continue
		}
		if cleaned := stripMediaDirectoryMetaTags(seg); cleaned != "" {
			return cleaned
		}
	}
	seg0 := strings.TrimSpace(parts[0])
	if !isNonWorkContainerSubdir(seg0) && !isKnownLibraryOrMountRootSegment(seg0) {
		return stripMediaDirectoryMetaTags(seg0)
	}
	return ""
}

func formatSeasonDisplayTitle(seriesName string, seasonNum int) string {
	base := strings.TrimSpace(seriesName)
	if base == "" {
		base = "未命名剧集"
	}
	if seasonNum <= 0 {
		return base + " · 特别篇"
	}
	return fmt.Sprintf("%s · S%02d", base, seasonNum)
}

func buildSeasonItemID(seriesID, seriesKey string, seasonNum int) string {
	if id := strings.TrimSpace(seriesID); id != "" && safeGapIDRe.MatchString(id) {
		return fmt.Sprintf("%s_s%d", id, seasonNum)
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(strings.TrimSpace(seriesKey))))
	return fmt.Sprintf("season_%08x_s%d", h.Sum32(), seasonNum)
}

// DefaultRefinerConfig returns safe default quality refinement settings.
func DefaultRefinerConfig() RefinerConfig {
	autoRescan := true
	return RefinerConfig{
		TargetQuality:            "2160p",
		PreferredVideoCodecs:     []string{"hevc", "av1"},
		PreferHDR:                true,
		PreferDoVi:               true,
		MinScoreThreshold:        110,
		DefaultDryRun:            true,
		BatchSize115:             5,
		AutoRescanOnIngest:       &autoRescan,
		AutoRescanDebounceSec:    DefaultAutoRescanDebounceSec,
		AutoRescanMinIntervalSec: DefaultAutoRescanMinIntervalSec,
	}
}

// CanTransitionPlanStatus enforces the Refiner upgrade plan state machine.
func CanTransitionPlanStatus(from, to RefinerPlanStatus) bool {
	if from == to {
		return false
	}
	switch from {
	case PlanStatusPending:
		return to == PlanStatusApproved || to == PlanStatusExecuting || to == PlanStatusWaitingSource || to == PlanStatusCancelled
	case PlanStatusApproved:
		return to == PlanStatusExecuting || to == PlanStatusWaitingSource || to == PlanStatusCancelled
	case PlanStatusExecuting:
		return to == PlanStatusWaitingSource || to == PlanStatusReplacing || to == PlanStatusRebuildingSTRM || to == PlanStatusCompleted || to == PlanStatusFailed || to == PlanStatusCancelled
	case PlanStatusWaitingSource:
		return to == PlanStatusExecuting || to == PlanStatusReplacing || to == PlanStatusFailed || to == PlanStatusCancelled
	case PlanStatusReplacing:
		return to == PlanStatusRebuildingSTRM || to == PlanStatusCompleted || to == PlanStatusFailed
	case PlanStatusRebuildingSTRM:
		return to == PlanStatusCompleted || to == PlanStatusFailed
	case PlanStatusFailed:
		return to == PlanStatusPending || to == PlanStatusExecuting || to == PlanStatusCancelled
	case PlanStatusCompleted, PlanStatusCancelled:
		return false
	default:
		return false
	}
}

// GetRefinerHealth returns subsystem dependency readiness and refiner counts.
func (s *Service) GetRefinerHealth(ctx context.Context) (RefinerHealth, error) {
	cfg, err := s.GetRefinerConfig(ctx)
	if err != nil {
		return RefinerHealth{}, err
	}
	itemsIndexed, upgradeCandidates, plansByStatus, historyCount, err := s.store.RefinerStats(ctx)
	if err != nil {
		return RefinerHealth{}, err
	}
	dbHealthy := s.store.Ping(ctx)
	embyConfigured := s.emby != nil && s.emby.Configured()
	c115Configured := s.cloud115 != nil && s.cloud115.Configured()
	cmsConfigured := s.cms != nil && s.cms.Configured()
	tmdbConfigured := s.tmdb != nil && s.tmdb.Configured()

	status := "ok"
	if !dbHealthy {
		status = "degraded"
	}
	serverStyle := s.currentMediaServerStyle(ctx)
	fbzSelected := serverStyle == "fbz"
	fbzNativeActive := fbzSelected && cfg.FBZNativeTakeover

	return RefinerHealth{
		Status:             status,
		DBHealthy:          dbHealthy,
		EmbyConfigured:     embyConfigured,
		Cloud115Configured: c115Configured,
		CMSConfigured:      cmsConfigured,
		TMDBConfigured:     tmdbConfigured,
		DefaultDryRun:      cfg.DefaultDryRun,
		MediaServerStyle:   serverStyle,
		FBZServerSelected:  fbzSelected,
		FBZNativeTakeover:  cfg.FBZNativeTakeover,
		FBZNativeActive:    fbzNativeActive,
		ItemsIndexed:       itemsIndexed,
		UpgradeCandidates:  upgradeCandidates,
		PlansByStatus:      plansByStatus,
		HistoryCount:       historyCount,
		CheckedAt:          formatSQLiteTime(s.nowFn()),
	}, nil
}

// GetRefinerConfig returns persisted refiner configuration or safe defaults.
func (s *Service) GetRefinerConfig(ctx context.Context) (RefinerConfig, error) {
	cfg, found, err := s.store.GetRefinerConfig(ctx)
	if err != nil {
		return RefinerConfig{}, err
	}
	if !found {
		return DefaultRefinerConfig(), nil
	}
	if cfg.TargetQuality == "" {
		cfg.TargetQuality = "2160p"
	}
	if cfg.BatchSize115 <= 0 {
		cfg.BatchSize115 = 5
	}
	if len(cfg.PreferredVideoCodecs) == 0 {
		cfg.PreferredVideoCodecs = []string{"hevc", "av1"}
	}
	normalizeAutoRescanConfig(&cfg, nil)
	return cfg, nil
}

// SaveRefinerConfig validates and persists refiner configuration.
func (s *Service) SaveRefinerConfig(ctx context.Context, cfg RefinerConfig) (RefinerConfig, error) {
	cfg.TargetQuality = strings.TrimSpace(cfg.TargetQuality)
	if cfg.TargetQuality == "" {
		cfg.TargetQuality = "2160p"
	}
	if resolutionTier(cfg.TargetQuality) == 0 {
		return RefinerConfig{}, fmt.Errorf("%w: unsupported target_quality %q", ErrInvalidArgument, cfg.TargetQuality)
	}
	if cfg.BatchSize115 <= 0 {
		cfg.BatchSize115 = 5
	}
	if cfg.MinScoreThreshold < 0 {
		return RefinerConfig{}, fmt.Errorf("%w: min_score_threshold must be non-negative", ErrInvalidArgument)
	}
	if len(cfg.PreferredVideoCodecs) == 0 {
		cfg.PreferredVideoCodecs = []string{"hevc", "av1"}
	}
	var existingPtr *RefinerConfig
	if existing, found, err := s.store.GetRefinerConfig(ctx); err == nil && found {
		existingPtr = &existing
	}
	normalizeAutoRescanConfig(&cfg, existingPtr)
	saved, err := s.store.SaveRefinerConfig(ctx, cfg)
	if err != nil {
		return RefinerConfig{}, err
	}
	if !saved.AutoRescanEnabled() {
		s.cancelPendingAutoRescan()
	}
	return saved, nil
}

// ListRefinerItems returns indexed library items for quality refinement, optionally refreshing from Emby.
func (s *Service) ListRefinerItems(ctx context.Context, filter RefinerItemFilter) (RefinerItemsResponse, error) {
	limit := clampLimit(filter.Limit, defaultPageLimit, maxPageLimit)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	filter.Limit = limit
	filter.Offset = offset

	if filter.Refresh {
		if err := s.syncRefinerItemsFromEmby(ctx); err != nil {
			return RefinerItemsResponse{}, err
		}
	}

	items, total, err := s.store.ListRefinerItems(ctx, filter)
	if err != nil {
		return RefinerItemsResponse{}, err
	}
	return RefinerItemsResponse{
		Status: "success",
		Items:  items,
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

const virtualFoldersCacheTTL = 5 * time.Minute

func (s *Service) getCachedVirtualFolders(ctx context.Context) ([]EmbyLibrary, error) {
	if s.emby == nil || !s.emby.Configured() {
		return nil, nil
	}
	now := s.nowFn()
	s.virtualFoldersMu.Lock()
	if len(s.virtualFoldersCache) > 0 && now.Before(s.virtualFoldersExpiresAt) {
		out := append([]EmbyLibrary(nil), s.virtualFoldersCache...)
		s.virtualFoldersMu.Unlock()
		return out, nil
	}
	s.virtualFoldersMu.Unlock()

	folders, err := s.emby.GetVirtualFolders(ctx)
	if err != nil {
		return nil, err
	}
	s.virtualFoldersMu.Lock()
	s.virtualFoldersCache = append([]EmbyLibrary(nil), folders...)
	s.virtualFoldersExpiresAt = s.nowFn().Add(virtualFoldersCacheTTL)
	s.virtualFoldersMu.Unlock()
	return folders, nil
}

// resolveExcludedLibraryTokens expands configured excluded library entries (IDs or names)
// with both their virtual-folder ID and Name so query-time filtering works even on legacy
// rows where library_name was blank and only file_path carries the library prefix.
func (s *Service) resolveExcludedLibraryTokens(ctx context.Context, excluded []string) []string {
	tokens := normalizeExcludedTokens(excluded)
	if len(tokens) == 0 {
		return nil
	}
	if s.emby == nil || !s.emby.Configured() {
		return tokens
	}
	folders, err := s.getCachedVirtualFolders(ctx)
	if err != nil || len(folders) == 0 {
		return tokens
	}
	tokenSet := make(map[string]struct{}, len(tokens)*2)
	for _, t := range tokens {
		tokenSet[t] = struct{}{}
	}
	expanded := append([]string(nil), tokens...)
	for _, lib := range folders {
		id := strings.ToLower(strings.TrimSpace(lib.ID))
		name := strings.ToLower(strings.TrimSpace(lib.Name))
		_, idHit := tokenSet[id]
		_, nameHit := tokenSet[name]
		if idHit || nameHit {
			if id != "" {
				if _, ok := tokenSet[id]; !ok {
					tokenSet[id] = struct{}{}
					expanded = append(expanded, id)
				}
			}
			if name != "" {
				if _, ok := tokenSet[name]; !ok {
					tokenSet[name] = struct{}{}
					expanded = append(expanded, name)
				}
			}
		}
	}
	return expanded
}

func (s *Service) syncRefinerItemsFromEmby(ctx context.Context) error {
	return s.syncRefinerItemsFromEmbyEx(ctx, nil, nil)
}

// syncRefinerItemsFromEmbyEx rebuilds the refiner_items table from Emby.
// excludedOverride, when non-empty, replaces the configured excluded library
// list for this run (POST /api/refiner/scan/start carries per-request
// exclusions). progress, when non-nil, receives (scanned, total) checkpoints
// so the scan-status endpoint can report counts to the frontend.
func (s *Service) syncRefinerItemsFromEmbyEx(ctx context.Context, excludedOverride []string, progress func(scanned, total int)) error {
	if s.emby == nil || !s.emby.Configured() {
		return fmt.Errorf("%w: emby client is required to refresh refiner items", ErrDependencyNotConfigured)
	}
	cfg, err := s.GetRefinerConfig(ctx)
	if err != nil {
		return err
	}
	excludedSource := cfg.ExcludedLibraries
	if len(excludedOverride) > 0 {
		excludedSource = excludedOverride
	}
	excluded := make(map[string]struct{}, len(excludedSource))
	for _, lib := range excludedSource {
		if norm := strings.ToLower(strings.TrimSpace(lib)); norm != "" {
			excluded[norm] = struct{}{}
		}
	}

	// Full-library scan: page through Emby explicitly so libraries larger
	// than the server's default single-page cap (~10k) are not truncated.
	// Full-library scan: iterate virtual folders and page each library with
	// Limit/StartIndex, converting every page into compact RefinerItems
	// immediately so raw Emby payloads are never accumulated whole (see
	// emby_paging.go). Excluded libraries are skipped before any fetch.
	targetTier := resolutionTier(cfg.TargetQuality)
	fbzNativeActive := s.isFBZServer(ctx) && cfg.FBZNativeTakeover
	var out []RefinerItem
	seasonAgg := make(map[string]*RefinerItem)
	seasonOrder := make([]string, 0)
	scanned := 0
	scanErr := s.scanEmbyLibraries(ctx, excluded, nil, []string{"Movie", "Episode"}, func(lib EmbyLibrary, q EmbyItemQuery) error {
		return s.forEachEmbyItemPage(ctx, q, func(page []EmbyMediaItem) error {
			for i := range page {
				it := page[i]
				libName := fallbackString(it.LibraryName, lib.Name)
				libID := fallbackString(lib.ID, it.LibraryID)
				if _, skip := excluded[strings.ToLower(strings.TrimSpace(libName))]; skip {
					continue
				}
				if _, skip := excluded[strings.ToLower(strings.TrimSpace(libID))]; skip {
					continue
				}
				if _, skip := excluded[strings.ToLower(strings.TrimSpace(it.LibraryID))]; skip {
					continue
				}
				scanned++
				qa := analyzeMediaQuality(it, nil)
				// For multi-version Movies (e.g. legal 1080p + 4K coexistence), evaluate all
				// MediaSources and pick the highest resolution/quality source so a movie that
				// already has a 4K slot is not falsely flagged for upgrade just because
				// MediaSources[0] happened to be the 1080p slot.
				if strings.EqualFold(it.Type, "Movie") && len(it.MediaSources) > 1 {
					for srcIdx := range it.MediaSources {
						candQA := analyzeMediaQuality(it, &it.MediaSources[srcIdx])
						if candQA.ResTier > qa.ResTier || (candQA.ResTier == qa.ResTier && candQA.Score > qa.Score) {
							qa = candQA
						}
					}
				}
				storageType := qa.Storage
				if fbzNativeActive && !qa.IsSTRM && (lib.IsCloudLibrary || strings.EqualFold(storageType, StorageCloud115Direct)) {
					storageType = StorageCloud115Direct
				} else if !fbzNativeActive && strings.EqualFold(storageType, StorageCloud115Direct) {
					if qa.IsSTRM {
						storageType = StorageCloud115STRM
					} else if qa.FilePath != "" {
						storageType = StorageLocal
					} else {
						storageType = StorageUnknown
					}
				}
				upgradeCand := isRefinerUpgradeCandidate(qa.ResTier, targetTier, qa.Score, cfg.MinScoreThreshold)

				// TV Episodes are ALWAYS aggregated into whole-season (MediaType="Season") entries
				// so washing operates strictly at the season level rather than per individual episode.
				if strings.EqualFold(it.Type, "Episode") {
					seasonNum := parseSeasonNumberFromItem(it, qa.FilePath)
					seriesID := strings.TrimSpace(it.SeriesID)
					seriesName := fallbackString(strings.TrimSpace(it.SeriesName), extractSeriesTitleFromPath(qa.FilePath, it.Name))
					seriesKey := seriesID
					if seriesKey == "" {
						seriesKey = strings.ToLower(libName + "|" + seriesName)
					}
					aggKey := fmt.Sprintf("%s::s%d", seriesKey, seasonNum)
					// Prefer series-level {tmdbid=...} from folder path over episode-level ProviderIds.
					tmdbStr := ""
					if n := parseTMDBIDFromText(qa.FilePath); n > 0 {
						tmdbStr = strconv.Itoa(n)
					} else if n := extractTMDBID(it.ProviderIDs); n > 0 {
						tmdbStr = strconv.Itoa(n)
					}
					if existing, ok := seasonAgg[aggKey]; ok {
						existing.EpisodeCount++
						if qa.SizeBytes > 0 {
							existing.SizeBytes += qa.SizeBytes
						}
						if existing.TMDBID == "" && tmdbStr != "" {
							existing.TMDBID = tmdbStr
						}
						if existing.SeriesID == "" && seriesID != "" {
							existing.SeriesID = seriesID
						}
						existingUnknown := existing.Resolution == "" || strings.EqualFold(existing.Resolution, "unknown")
						candUnknown := qa.Resolution == "" || strings.EqualFold(qa.Resolution, "unknown")
						// Adopt a known-quality episode over unknown, or a lower-scoring known episode
						// as the season's quality bottleneck for whole-season upgrading.
						if (existingUnknown && !candUnknown) || (!existingUnknown && !candUnknown && qa.Score < existing.Score) {
							existing.FilePath = qa.FilePath
							existing.DirPath = qa.DirPath
							existing.IsSTRM = qa.IsSTRM
							existing.StorageType = storageType
							existing.Resolution = qa.Resolution
							existing.VideoCodec = qa.VideoCodec
							existing.AudioCodec = qa.AudioCodec
							existing.Bitrate = qa.Bitrate
							existing.HasHDR = qa.HasHDR
							existing.HasDoVi = qa.HasDoVi
							existing.CurrentQuality = qa.Resolution
							existing.Score = qa.Score
							existing.UpgradeCandidate = upgradeCand
						}
					} else {
						rec := &RefinerItem{
							ItemID:           buildSeasonItemID(seriesID, seriesKey, seasonNum),
							Title:            formatSeasonDisplayTitle(seriesName, seasonNum),
							MediaType:        "Season",
							LibraryID:        libID,
							LibraryName:      libName,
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
						seasonAgg[aggKey] = rec
						seasonOrder = append(seasonOrder, aggKey)
					}
					continue
				}

				tmdbID := extractTMDBID(it.ProviderIDs)
				tmdbStr := ""
				if tmdbID > 0 {
					tmdbStr = strconv.Itoa(tmdbID)
				}
				out = append(out, RefinerItem{
					ItemID:           it.ID,
					Title:            it.Name,
					MediaType:        fallbackString(it.Type, "Movie"),
					LibraryID:        libID,
					LibraryName:      libName,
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
				})
			}
			if progress != nil {
				progress(scanned, 0)
			}
			return nil
		})
	})
	if scanErr != nil {
		return fmt.Errorf("list emby items for refiner: %w", scanErr)
	}
	for _, k := range seasonOrder {
		if rec := seasonAgg[k]; rec != nil {
			out = append(out, *rec)
		}
	}
	if err := s.store.ReplaceRefinerItems(ctx, out); err != nil {
		return err
	}
	if progress != nil {
		progress(len(out), len(out))
	}
	return nil
}

// ListRefinerPlans lists upgrade plans matching filter.
func (s *Service) ListRefinerPlans(ctx context.Context, filter RefinerPlanFilter) ([]RefinerPlan, error) {
	return s.store.ListRefinerPlans(ctx, filter)
}

// CreateRefinerPlan creates a new upgrade plan in pending state enforcing 115 .strm vs local rules.
func (s *Service) CreateRefinerPlan(ctx context.Context, req CreateRefinerPlanRequest) (RefinerPlan, error) {
	itemID := strings.TrimSpace(req.ItemID)
	if itemID == "" {
		return RefinerPlan{}, fmt.Errorf("%w: item_id is required", ErrInvalidArgument)
	}
	cfg, err := s.GetRefinerConfig(ctx)
	if err != nil {
		return RefinerPlan{}, err
	}

	var item RefinerItem
	loaded, err := s.store.GetRefinerItem(ctx, itemID)
	if err == nil {
		item = loaded
	} else if !errors.Is(err, ErrNotFound) {
		return RefinerPlan{}, err
	} else if s.emby != nil && s.emby.Configured() {
		if embyIt, gErr := s.emby.GetItemDetail(ctx, itemID); gErr == nil && embyIt != nil {
			qa := analyzeMediaQuality(*embyIt, nil)
			item = RefinerItem{
				ItemID:         embyIt.ID,
				Title:          embyIt.Name,
				MediaType:      fallbackString(embyIt.Type, "Movie"),
				LibraryID:      embyIt.LibraryID,
				LibraryName:    embyIt.LibraryName,
				FilePath:       qa.FilePath,
				DirPath:        qa.DirPath,
				IsSTRM:         qa.IsSTRM,
				StorageType:    qa.Storage,
				CurrentQuality: qa.Resolution,
				Score:          qa.Score,
			}
		}
	}

	title := fallbackString(req.Title, item.Title)
	if title == "" {
		title = itemID
	}
	sourcePath := fallbackString(req.SourcePath, item.FilePath)
	isSTRM := item.IsSTRM || isSTRMPath(sourcePath)
	storageType := item.StorageType
	if storageType == "" {
		if isSTRM {
			storageType = StorageCloud115STRM
		} else if sourcePath != "" {
			storageType = StorageLocal
		} else {
			storageType = StorageUnknown
		}
	}
	targetQuality := fallbackString(req.TargetQuality, cfg.TargetQuality)
	if resolutionTier(targetQuality) == 0 {
		return RefinerPlan{}, fmt.Errorf("%w: unsupported target_quality %q", ErrInvalidArgument, targetQuality)
	}
	currentQuality := fallbackString(req.CurrentQuality, item.CurrentQuality)
	cloud115FileID := fallbackString(req.Cloud115FileID, item.Cloud115FileID)
	cloud115CID := fallbackString(req.Cloud115CID, fallbackString(item.Cloud115CID, cfg.Target115CID))

	var steps []string
	fbzNativeActive := s.isFBZServer(ctx) && cfg.FBZNativeTakeover
	isDirectCloud115 := fbzNativeActive && !isSTRM && strings.EqualFold(storageType, StorageCloud115Direct)
	useSTRMFallback := isSTRM || (!fbzNativeActive && strings.EqualFold(storageType, StorageCloud115Direct))
	if isDirectCloud115 {
		steps = []string{
			"cloud115.AcquireBatchSlot",
			"cloud115.PlaceReplacementSource",
			"cloud115.DeleteOldSource",
			"fbz.RefreshLibraryItem",
		}
	} else if useSTRMFallback {
		steps = []string{
			"cloud115.AcquireBatchSlot",
			"cloud115.PlaceReplacementSource",
			"cloud115.DeleteOldSource",
			"cms.RebuildSTRM",
			"emby.RefreshItem",
		}
	} else {
		steps = []string{
			"cloud115.AcquireBatchSlot",
			"cloud115.UploadReplacementTo115",
			"cms.RebuildSTRM",
			"local.CleanReplacedFileAfter115Verify",
		}
	}

	now := s.nowFn().UTC()
	nowStr := formatSQLiteTime(now)
	plan := RefinerPlan{
		ID:             fmt.Sprintf("rplan-%d", now.UnixNano()),
		ItemID:         itemID,
		Title:          title,
		CurrentQuality: currentQuality,
		TargetQuality:  targetQuality,
		SourcePath:     normalizeSlashPath(sourcePath),
		IsSTRM:         isSTRM,
		StorageType:    storageType,
		Cloud115FileID: cloud115FileID,
		Cloud115CID:    cloud115CID,
		Status:         PlanStatusPending,
		Candidate:      req.Candidate,
		Steps:          steps,
		CreatedAt:      nowStr,
		UpdatedAt:      nowStr,
	}

	if err := s.store.SaveRefinerPlan(ctx, plan); err != nil {
		return RefinerPlan{}, err
	}
	_, _ = s.store.AppendRefinerHistory(ctx, RefinerHistoryEntry{
		PlanID:  plan.ID,
		ItemID:  plan.ItemID,
		Title:   plan.Title,
		Action:  "plan_created",
		Status:  string(plan.Status),
		DryRun:  true,
		Message: fmt.Sprintf("created upgrade plan %s -> %s (%s)", plan.CurrentQuality, plan.TargetQuality, plan.StorageType),
	})
	return plan, nil
}

// ExecuteRefinerPlan previews (DryRun=true) or executes (DryRun=false && Confirm=true) an upgrade plan
// while enforcing the state machine and 115 .strm / local source safety gates.
func (s *Service) ExecuteRefinerPlan(ctx context.Context, planID string, req RefinerExecuteRequest) (RefinerExecuteResult, error) {
	id := strings.TrimSpace(planID)
	if id == "" {
		return RefinerExecuteResult{}, fmt.Errorf("%w: plan id is required", ErrInvalidArgument)
	}

	dryRun := boolPtrVal(req.DryRun, true)
	if !dryRun && !req.Confirm {
		return RefinerExecuteResult{}, ErrConfirmationRequired
	}
	if s.dryRun {
		dryRun = true
	}

	plan, err := s.store.GetRefinerPlan(ctx, id)
	if err != nil {
		return RefinerExecuteResult{}, err
	}

	if req.Candidate != nil {
		plan.Candidate = req.Candidate
	}

	if plan.Candidate != nil {
		if candFID := strings.TrimSpace(plan.Candidate.Cloud115FileID); candFID != "" &&
			strings.TrimSpace(plan.Cloud115FileID) != "" &&
			candFID == strings.TrimSpace(plan.Cloud115FileID) {
			return RefinerExecuteResult{}, ErrSameSourceAndCandidate
		}
		if candPath := strings.TrimSpace(plan.Candidate.FilePath); candPath != "" &&
			strings.TrimSpace(plan.SourcePath) != "" &&
			filepath.Clean(normalizeSlashPath(candPath)) == filepath.Clean(normalizeSlashPath(plan.SourcePath)) {
			return RefinerExecuteResult{}, ErrSameSourceAndCandidate
		}
	}

	fbzNativeActive := s.isFBZNativeTakeoverActive(ctx)
	isSTRM := plan.IsSTRM || isSTRMPath(plan.SourcePath) || strings.EqualFold(plan.StorageType, StorageCloud115STRM)
	isDirectCloud115 := fbzNativeActive && !isSTRM && strings.EqualFold(plan.StorageType, StorageCloud115Direct)
	useSTRMFallback := isSTRM || (!fbzNativeActive && strings.EqualFold(plan.StorageType, StorageCloud115Direct))
	if (useSTRMFallback || isDirectCloud115) && (req.DeleteLocalOnly || req.Skip115) {
		return RefinerExecuteResult{}, ErrSTRMDirectDeleteForbidden
	}

	if !CanTransitionPlanStatus(plan.Status, PlanStatusExecuting) {
		return RefinerExecuteResult{}, fmt.Errorf("%w: cannot execute plan in status %q", ErrInvalidPlanTransition, plan.Status)
	}

	if dryRun {
		histID, _ := s.store.AppendRefinerHistory(ctx, RefinerHistoryEntry{
			PlanID:  plan.ID,
			ItemID:  plan.ItemID,
			Title:   plan.Title,
			Action:  "plan_dry_run",
			Status:  string(plan.Status),
			DryRun:  true,
			Message: "dry-run preview validated state machine and 115 safety gates",
		})
		return RefinerExecuteResult{
			Status:      "success",
			Plan:        plan,
			DryRun:      true,
			Confirmed:   req.Confirm,
			Steps:       plan.Steps,
			STRMRebuilt: false,
			HistoryID:   histID,
		}, nil
	}

	// Lock plan into executing state before external calls.
	if err := s.transitionPlan(ctx, &plan, PlanStatusExecuting, ""); err != nil {
		return RefinerExecuteResult{}, err
	}

	var executedSteps []string
	var strmRebuilt bool

	failPlan := func(execErr error) (RefinerExecuteResult, error) {
		_ = s.transitionPlan(ctx, &plan, PlanStatusFailed, execErr.Error())
		_, _ = s.store.AppendRefinerHistory(ctx, RefinerHistoryEntry{
			PlanID:  plan.ID,
			ItemID:  plan.ItemID,
			Title:   plan.Title,
			Action:  "plan_failed",
			Status:  string(PlanStatusFailed),
			DryRun:  false,
			Message: execErr.Error(),
		})
		return RefinerExecuteResult{}, execErr
	}

	if isDirectCloud115 {
		// FBZ native cloud115 library upgrade: operate directly on 115 + refresh FBZ (zero CMS / STRM dependency).
		if s.cloud115 == nil || !s.cloud115.Configured() {
			return failPlan(fmt.Errorf("%w: cloud115 client is required for FBZ cloud115 upgrade", ErrDependencyNotConfigured))
		}
		if plan.Candidate == nil {
			_ = s.transitionPlan(ctx, &plan, PlanStatusWaitingSource, "waiting for replacement candidate")
			return RefinerExecuteResult{}, fmt.Errorf("%w: candidate source is required to execute 115 upgrade", ErrInvalidArgument)
		}
		if err := s.transitionPlan(ctx, &plan, PlanStatusReplacing, ""); err != nil {
			return failPlan(err)
		}
		targetCID := fallbackString(plan.Candidate.TargetCID, plan.Cloud115CID)
		var replacementVerified bool
		if strings.TrimSpace(plan.Candidate.Cloud115FileID) != "" {
			if targetCID == "" {
				return failPlan(fmt.Errorf("%w: target_cid is required for 115 replacement move", ErrInvalidArgument))
			}
			if err := s.cloud115.MoveFile(ctx, plan.Candidate.Cloud115FileID, targetCID); err != nil {
				return failPlan(fmt.Errorf("move replacement 115 source: %w", err))
			}
			executedSteps = append(executedSteps, "cloud115.MoveFile:"+plan.Candidate.Cloud115FileID)
			replacementVerified = true
		} else {
			return failPlan(fmt.Errorf("%w: candidate must provide cloud115_file_id for FBZ cloud115 upgrade", ErrInvalidArgument))
		}
		if !req.PreserveDualVersion && replacementVerified && strings.TrimSpace(plan.Cloud115FileID) != "" && strings.TrimSpace(plan.Cloud115FileID) != strings.TrimSpace(plan.Candidate.Cloud115FileID) {
			if err := s.cloud115.DeleteFile(ctx, plan.Cloud115FileID); err != nil {
				return failPlan(fmt.Errorf("delete old 115 source %s: %w", plan.Cloud115FileID, err))
			}
			executedSteps = append(executedSteps, "cloud115.DeleteFile:"+plan.Cloud115FileID)
		}
		if s.emby != nil && s.emby.Configured() {
			_ = s.emby.RefreshItem(ctx, plan.ItemID)
			executedSteps = append(executedSteps, "fbz.RefreshItem")
		}
	} else if useSTRMFallback {
		if s.cloud115 == nil || !s.cloud115.Configured() {
			return failPlan(fmt.Errorf("%w: cloud115 client is required for 115 .strm upgrade", ErrDependencyNotConfigured))
		}
		if s.cms == nil || !s.cms.Configured() {
			return failPlan(fmt.Errorf("%w: cms client is required to rebuild .strm", ErrDependencyNotConfigured))
		}
		if plan.Candidate == nil {
			_ = s.transitionPlan(ctx, &plan, PlanStatusWaitingSource, "waiting for replacement candidate")
			return RefinerExecuteResult{}, fmt.Errorf("%w: candidate source is required to execute 115 upgrade", ErrInvalidArgument)
		}

		if err := s.transitionPlan(ctx, &plan, PlanStatusReplacing, ""); err != nil {
			return failPlan(err)
		}

		targetCID := fallbackString(plan.Candidate.TargetCID, plan.Cloud115CID)
		var replacementVerified bool
		if strings.TrimSpace(plan.Candidate.Cloud115FileID) != "" {
			if targetCID == "" {
				return failPlan(fmt.Errorf("%w: target_cid is required for 115 replacement move", ErrInvalidArgument))
			}
			if err := s.cloud115.MoveFile(ctx, plan.Candidate.Cloud115FileID, targetCID); err != nil {
				return failPlan(fmt.Errorf("move replacement 115 source: %w", err))
			}
			executedSteps = append(executedSteps, "cloud115.MoveFile:"+plan.Candidate.Cloud115FileID)
			replacementVerified = true
		} else if strings.TrimSpace(plan.Candidate.FilePath) != "" {
			if checker, ok := s.cloud115.(interface{ SupportsUpload() bool }); ok && !checker.SupportsUpload() {
				return failPlan(ErrLocalUploadNotSupported)
			}
			upRes, err := s.cloud115.UploadFile(ctx, Cloud115UploadRequest{
				LocalPath: plan.Candidate.FilePath,
				TargetCID: targetCID,
				FileName:  path.Base(normalizeSlashPath(plan.Candidate.FilePath)),
			})
			if err != nil {
				return failPlan(fmt.Errorf("upload replacement to 115: %w", err))
			}
			if upRes == nil || strings.TrimSpace(upRes.FileID) == "" {
				return failPlan(ErrLocalUploadNotSupported)
			}
			executedSteps = append(executedSteps, "cloud115.UploadFile:"+upRes.FileID)
			replacementVerified = true
		} else {
			return failPlan(fmt.Errorf("%w: candidate must provide cloud115_file_id or file_path", ErrInvalidArgument))
		}

		// Delete old 115 source file ONLY after replacement is confirmed in place and distinct from source.
		if !req.PreserveDualVersion && replacementVerified && strings.TrimSpace(plan.Cloud115FileID) != "" && strings.TrimSpace(plan.Cloud115FileID) != strings.TrimSpace(plan.Candidate.Cloud115FileID) {
			if err := s.cloud115.DeleteFile(ctx, plan.Cloud115FileID); err != nil {
				return failPlan(fmt.Errorf("delete old 115 source %s: %w", plan.Cloud115FileID, err))
			}
			executedSteps = append(executedSteps, "cloud115.DeleteFile:"+plan.Cloud115FileID)
		}

		if err := s.transitionPlan(ctx, &plan, PlanStatusRebuildingSTRM, ""); err != nil {
			return failPlan(err)
		}
		if _, err := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
			CID:        targetCID,
			TargetPath: normalizeDirPath(plan.SourcePath),
			Paths:      []string{plan.SourcePath},
			Reason:     "refiner_upgrade_115",
		}); err != nil {
			return failPlan(fmt.Errorf("cms rebuild strm: %w", err))
		}
		strmRebuilt = true
		executedSteps = append(executedSteps, "cms.RebuildSTRM")

		if s.emby != nil && s.emby.Configured() {
			_ = s.emby.RefreshItem(ctx, plan.ItemID)
			executedSteps = append(executedSteps, "emby.RefreshItem")
		}
	} else {
		// Local file upgrade: NEVER bare-delete unique local source or fall back to uploading plan.SourcePath!
		if plan.Candidate == nil || (strings.TrimSpace(plan.Candidate.FilePath) == "" && strings.TrimSpace(plan.Candidate.Cloud115FileID) == "") {
			return failPlan(ErrUniqueLocalDeleteForbidden)
		}
		if err := s.transitionPlan(ctx, &plan, PlanStatusReplacing, ""); err != nil {
			return failPlan(err)
		}
		targetCID := fallbackString(plan.Candidate.TargetCID, plan.Cloud115CID)
		if strings.TrimSpace(plan.Candidate.Cloud115FileID) != "" {
			if s.cloud115 == nil || !s.cloud115.Configured() {
				return failPlan(fmt.Errorf("%w: cloud115 client is required for 115 replacement", ErrDependencyNotConfigured))
			}
			if s.cms == nil || !s.cms.Configured() {
				return failPlan(fmt.Errorf("%w: cms client is required after 115 move", ErrDependencyNotConfigured))
			}
			if targetCID == "" {
				return failPlan(fmt.Errorf("%w: target_cid is required for 115 replacement move", ErrInvalidArgument))
			}
			if err := s.cloud115.MoveFile(ctx, plan.Candidate.Cloud115FileID, targetCID); err != nil {
				return failPlan(fmt.Errorf("move 115 replacement %s: %w", plan.Candidate.Cloud115FileID, err))
			}
			executedSteps = append(executedSteps, "cloud115.MoveFile:"+plan.Candidate.Cloud115FileID)

			if err := s.transitionPlan(ctx, &plan, PlanStatusRebuildingSTRM, ""); err != nil {
				return failPlan(err)
			}
			if _, err := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
				CID:        targetCID,
				TargetPath: normalizeDirPath(plan.SourcePath),
				Reason:     "refiner_move_115_replace_local",
			}); err != nil {
				return failPlan(fmt.Errorf("cms rebuild strm: %w", err))
			}
			strmRebuilt = true
			executedSteps = append(executedSteps, "cms.RebuildSTRM")
		} else if s.cloud115 != nil && s.cloud115.Configured() {
			if s.cms == nil || !s.cms.Configured() {
				return failPlan(fmt.Errorf("%w: cms client is required after 115 upload", ErrDependencyNotConfigured))
			}
			uploadPath := strings.TrimSpace(plan.Candidate.FilePath)
			if uploadPath == "" {
				return failPlan(ErrUniqueLocalDeleteForbidden)
			}
			if checker, ok := s.cloud115.(interface{ SupportsUpload() bool }); ok && !checker.SupportsUpload() {
				return failPlan(ErrLocalUploadNotSupported)
			}

			upRes, err := s.cloud115.UploadFile(ctx, Cloud115UploadRequest{
				LocalPath: uploadPath,
				TargetCID: targetCID,
				FileName:  path.Base(normalizeSlashPath(uploadPath)),
			})
			if err != nil {
				return failPlan(fmt.Errorf("upload local replacement to 115: %w", err))
			}
			if upRes == nil || strings.TrimSpace(upRes.FileID) == "" {
				return failPlan(ErrLocalUploadNotSupported)
			}
			executedSteps = append(executedSteps, "cloud115.UploadFile:"+upRes.FileID)

			if err := s.transitionPlan(ctx, &plan, PlanStatusRebuildingSTRM, ""); err != nil {
				return failPlan(err)
			}
			if _, err := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
				CID:        targetCID,
				TargetPath: normalizeDirPath(plan.SourcePath),
				Reason:     "refiner_upload_local_to_115",
			}); err != nil {
				return failPlan(fmt.Errorf("cms rebuild strm: %w", err))
			}
			strmRebuilt = true
			executedSteps = append(executedSteps, "cms.RebuildSTRM")
		} else {
			// Local-only replacement: replacement path MUST exist before removing old source.
			exists, err := s.localFiles.FileExists(ctx, plan.Candidate.FilePath)
			if err != nil || !exists {
				return failPlan(ErrUniqueLocalDeleteForbidden)
			}
			executedSteps = append(executedSteps, "verify_replacement_exists:"+plan.Candidate.FilePath)
		}

		if plan.SourcePath != "" && (plan.Candidate.FilePath == "" || filepath.Clean(normalizeSlashPath(plan.SourcePath)) != filepath.Clean(normalizeSlashPath(plan.Candidate.FilePath))) {
			if err := s.localFiles.RemoveFile(ctx, plan.SourcePath); err != nil {
				return failPlan(fmt.Errorf("remove replaced local source %s: %w", plan.SourcePath, err))
			}
			executedSteps = append(executedSteps, "local.RemoveFile:"+plan.SourcePath)
		}
	}

	plan.Steps = executedSteps
	plan.ExecutedAt = formatSQLiteTime(s.nowFn())
	if err := s.transitionPlan(ctx, &plan, PlanStatusCompleted, ""); err != nil {
		return failPlan(err)
	}

	detailsBytes, _ := json.Marshal(map[string]any{
		"steps":        executedSteps,
		"strm_rebuilt": strmRebuilt,
	})
	histID, _ := s.store.AppendRefinerHistory(ctx, RefinerHistoryEntry{
		PlanID:      plan.ID,
		ItemID:      plan.ItemID,
		Title:       plan.Title,
		Action:      "plan_executed",
		Status:      string(plan.Status),
		DryRun:      false,
		Message:     fmt.Sprintf("upgrade %s -> %s completed", plan.CurrentQuality, plan.TargetQuality),
		DetailsJSON: string(detailsBytes),
	})

	s.NotifyMediaIngest(context.WithoutCancel(ctx), "refiner_plan", plan.ItemID)

	return RefinerExecuteResult{
		Status:      "success",
		Plan:        plan,
		DryRun:      false,
		Confirmed:   true,
		Steps:       executedSteps,
		STRMRebuilt: strmRebuilt,
		HistoryID:   histID,
	}, nil
}

func (s *Service) transitionPlan(ctx context.Context, plan *RefinerPlan, next RefinerPlanStatus, lastErr string) error {
	if !CanTransitionPlanStatus(plan.Status, next) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidPlanTransition, plan.Status, next)
	}
	plan.Status = next
	plan.LastError = lastErr
	return s.store.SaveRefinerPlan(ctx, *plan)
}

// ListRefinerHistory queries persisted refiner execution & preview history.
func (s *Service) ListRefinerHistory(ctx context.Context, filter RefinerHistoryFilter) ([]RefinerHistoryEntry, error) {
	return s.store.ListRefinerHistory(ctx, filter)
}
