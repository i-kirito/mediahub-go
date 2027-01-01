package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/gateway/emby"
)

var (
	fbzUUIDRe        = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	fbzLegacyHexIDRe = regexp.MustCompile(`^(?:[0-9a-fA-F]{32}|\d+)$`)
)

const (
	fbzNative    = "fbz_native"
	selfScan     = "self_scan"
	fbzCacheTTL  = time.Minute
	fbzPageLimit = 100
	fbzMaxItems  = 20000

	fbzTMDBCacheCapacity = 2048
)

type FBZMissingClient interface {
	FBZMissingSummary(context.Context) (emby.FBZMissingSummary, error)
	FBZMissingPage(context.Context, string) (emby.FBZMissingPage, error)
}

type fbzMissingScanner interface {
	FBZTriggerMissingScan(context.Context) error
}

type fbzMissingSeasonIgnorer interface {
	FBZIgnoreMissingSeason(context.Context, string, int) error
}

type fbzGapCache struct {
	refreshMu sync.Mutex
	mu        sync.Mutex
	rows      []GapRecord
	summary   emby.FBZMissingSummary
	fetched   time.Time
}

func WithFBZMissingClient(client FBZMissingClient) Option {
	return func(s *Service) { s.fbz = client }
}

func (s *Service) gapSetting(ctx context.Context, key, fallback string) string {
	if s.dbReader == nil {
		return fallback
	}
	var raw string
	if err := s.dbReader.QueryRowContext(ctx, "SELECT value FROM gap_config WHERE key = ?", key).Scan(&raw); err != nil {
		return fallback
	}
	var value string
	if json.Unmarshal([]byte(raw), &value) != nil {
		value = raw
	}
	if value == "" {
		return fallback
	}
	return value
}

func (s *Service) fbzClientAvailable() bool {
	if s == nil || s.fbz == nil {
		return false
	}
	if c, ok := s.fbz.(interface{ Configured() bool }); ok {
		return c.Configured()
	}
	return true
}

func (s *Service) defaultGapDataSource(ctx context.Context) string {
	if !s.fbzClientAvailable() {
		return selfScan
	}
	if s.isFBZServer(ctx) {
		return fbzNative
	}
	// When no media server style was explicitly wired (e.g. direct FBZMissingClient
	// injection), default to fbz_native as long as the FBZ client is configured.
	if s.mediaServerStyleFn == nil && strings.TrimSpace(s.mediaServerStyle) == "" {
		return fbzNative
	}
	return selfScan
}

func (s *Service) effectiveGapDataSource(ctx context.Context) string {
	configured := strings.TrimSpace(s.gapSetting(ctx, "gap_data_source", ""))
	switch configured {
	case selfScan:
		return selfScan
	case fbzNative:
		if s.fbzClientAvailable() {
			return fbzNative
		}
		return selfScan
	default:
		return s.defaultGapDataSource(ctx)
	}
}

func (s *Service) nativeGaps(ctx context.Context) bool {
	return s.effectiveGapDataSource(ctx) == fbzNative
}

func (s *Service) invalidateFBZCache() {
	if s == nil {
		return
	}
	s.fbzCache.mu.Lock()
	s.fbzCache.rows = nil
	s.fbzCache.summary = emby.FBZMissingSummary{}
	s.fbzCache.fetched = time.Time{}
	s.fbzCache.mu.Unlock()
}

func (s *Service) triggerFBZMissingScan(ctx context.Context) error {
	scanner, ok := s.fbz.(fbzMissingScanner)
	if !ok || !s.fbzClientAvailable() {
		return nil
	}
	scanCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := scanner.FBZTriggerMissingScan(scanCtx)
	if err == nil {
		return nil
	}
	var upstream *emby.APIError
	if errors.As(err, &upstream) && (upstream.StatusCode == http.StatusNotFound || upstream.StatusCode == http.StatusMethodNotAllowed || upstream.StatusCode == http.StatusNotImplemented) {
		// Older FBZ builds may not expose POST /scan; fall through to cache-clear refresh
		// (if FBZ missing-episodes itself is 404, the subsequent summary fetch will surface it).
		return nil
	}
	return fbzError(err)
}

// syncFBZIgnoreSeason forwards whole-season ignores to FBZ v0.2.70+ when fbz_native is active.
// Older FBZ builds returning 404/405/501 (or transient errors) degrade gracefully to local ignore.
func (s *Service) syncFBZIgnoreSeason(ctx context.Context, seriesID string, seasonNumber int) bool {
	if s == nil || !s.nativeGaps(ctx) || !s.fbzClientAvailable() || seasonNumber < 0 {
		return false
	}
	ignorer, ok := s.fbz.(fbzMissingSeasonIgnorer)
	if !ok {
		return false
	}
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := ignorer.FBZIgnoreMissingSeason(callCtx, seriesID, seasonNumber)
	if err == nil {
		s.invalidateFBZCache()
		return true
	}
	var upstream *emby.APIError
	if errors.As(err, &upstream) && (upstream.StatusCode == http.StatusNotFound || upstream.StatusCode == http.StatusMethodNotAllowed || upstream.StatusCode == http.StatusNotImplemented) {
		// Older FBZ builds do not support /ignore-season: smoothly fall back to local ignore only.
		return false
	}
	if s.logger != nil {
		s.logger.WarnContext(ctx, "FBZ 整季忽略透传失败，已降级为仅本地忽略", "series_id", seriesID, "season", seasonNumber, "error", err.Error())
	}
	return false
}

func (s *Service) gapExcludedLibraryIDs(ctx context.Context) []string {
	if s == nil || s.dbReader == nil {
		return nil
	}
	var raw string
	if err := s.dbReader.QueryRowContext(ctx, "SELECT value FROM gap_config WHERE key = ?", "excluded_libraries").Scan(&raw); err != nil {
		return nil
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// fbzExcludedLibrarySet returns normalized lowercase FBZ library UUIDs from
// gap_config.excluded_libraries, ignoring legacy non-FBZ Emby hex/numeric IDs
// so migrating from Emby to FBZ never accidentally filters out valid FBZ libraries.
func (s *Service) fbzExcludedLibrarySet(ctx context.Context) map[string]bool {
	raw := s.gapExcludedLibraryIDs(ctx)
	if len(raw) == 0 {
		return nil
	}
	set := make(map[string]bool, len(raw))
	for _, entry := range raw {
		norm := strings.ToLower(strings.TrimSpace(entry))
		if norm == "" || fbzLegacyHexIDRe.MatchString(norm) {
			continue
		}
		if fbzUUIDRe.MatchString(norm) {
			set[norm] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

func (s *Service) filterFBZExcludedLibraries(ctx context.Context, rows []GapRecord) []GapRecord {
	excluded := s.fbzExcludedLibrarySet(ctx)
	if len(excluded) == 0 || len(rows) == 0 {
		return rows
	}
	filtered := make([]GapRecord, 0, len(rows))
	for _, row := range rows {
		libID := strings.ToLower(strings.TrimSpace(row.LibraryID))
		if libID != "" && excluded[libID] {
			continue
		}
		filtered = append(filtered, row)
	}
	return filtered
}

func (s *Service) rawFBZGaps(ctx context.Context, refresh bool) ([]GapRecord, emby.FBZMissingSummary, time.Time, error) {
	if s.fbz == nil {
		return nil, emby.FBZMissingSummary{}, time.Time{}, errors.New("FBZ 未配置，请检查 EMBY_HOST 和 EMBY_API_KEY")
	}
	cache := &s.fbzCache
	snapshot := func() ([]GapRecord, emby.FBZMissingSummary, time.Time) {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		return slices.Clone(cache.rows), cache.summary, cache.fetched
	}
	rows, summary, fetched := snapshot()
	if !refresh && rows != nil && s.nowFn().Sub(fetched) < fbzCacheTTL {
		return rows, summary, fetched, nil
	}
	cache.refreshMu.Lock()
	defer cache.refreshMu.Unlock()
	if !refresh {
		rows, summary, fetched = snapshot()
		if rows != nil && s.nowFn().Sub(fetched) < fbzCacheTTL {
			return rows, summary, fetched, nil
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rows, summary, err := fetchFBZGaps(ctx, s.fbz)
	if err != nil {
		return nil, summary, time.Time{}, err
	}
	fetched = s.nowFn().UTC()
	cache.mu.Lock()
	cache.rows, cache.summary, cache.fetched = slices.Clone(rows), summary, fetched
	cache.mu.Unlock()
	return rows, summary, fetched, nil
}

func (s *Service) fbzGaps(ctx context.Context, refresh bool) ([]GapRecord, emby.FBZMissingSummary, time.Time, error) {
	rows, summary, fetched, err := s.rawFBZGaps(ctx, refresh)
	if err != nil {
		return nil, summary, fetched, err
	}
	rows = s.filterFBZExcludedLibraries(ctx, rows)
	rows = s.filterFBZIgnored(ctx, rows)
	marks, err := s.ListTransferMarks(ctx)
	if err != nil {
		return nil, summary, fetched, errors.New("无法读取本地转存标记")
	}
	if s.dbReader != nil {
		states, err := s.gapAutoFillStates(ctx)
		if err != nil {
			return nil, summary, fetched, err
		}
		rows = slices.DeleteFunc(rows, func(r GapRecord) bool { return states[episodeKey(r)].status == gapCompleted })
		for i, row := range rows {
			if states[episodeKey(row)].status == gapWaiting {
				rows[i].Status = 1
			}
		}
	}
	type markKey struct {
		series string
		season int
	}
	type coverage struct {
		all      bool
		episodes map[int]bool
	}
	marked := map[markKey]coverage{}
	for _, m := range marks {
		if m.SeriesID == "" || (m.Status != "marked" && m.Status != "transferred" && m.Status != "submitted" && m.Status != "waiting") {
			continue
		}
		key := markKey{m.SeriesID, m.SeasonNumber}
		entry := marked[key]
		if entry.episodes == nil {
			entry.episodes = map[int]bool{}
		}
		entry.all = entry.all || len(m.EpisodeNumbers) == 0
		for _, ep := range m.EpisodeNumbers {
			entry.episodes[ep] = true
		}
		marked[key] = entry
	}
	for i, item := range rows {
		coverage := marked[markKey{item.SeriesID, item.SeasonNumber}]
		if coverage.all || coverage.episodes[item.EpisodeNumber] {
			rows[i].Status = 1
		}
	}
	return rows, summary, fetched, nil
}

func (s *Service) filterFBZIgnored(ctx context.Context, rows []GapRecord) []GapRecord {
	if s.dbReader == nil || len(rows) == 0 {
		return rows
	}
	type epKey struct {
		series          string
		season, episode int
	}
	type seasonKey struct {
		series string
		season int
	}
	ignoredSeries := map[string]bool{}
	ignoredSeasons := map[seasonKey]bool{}
	ignoredEpisodes := map[epKey]bool{}
	if qRows, err := s.dbReader.QueryContext(ctx, `SELECT COALESCE(series_id, ''), COALESCE(season_number, 0), COALESCE(episode_number, 0) FROM gap_records WHERE status IN (1, 2)`); err == nil {
		for qRows.Next() {
			var sid string
			var season, episode int
			if qRows.Scan(&sid, &season, &episode) == nil {
				sid = strings.TrimSpace(sid)
				if sid == "" {
					continue
				}
				if season < 0 || episode < 0 {
					ignoredSeries[sid] = true
				} else if episode == 0 {
					ignoredSeasons[seasonKey{sid, season}] = true
				} else {
					ignoredEpisodes[epKey{sid, season, episode}] = true
				}
			}
		}
		_ = qRows.Close()
	}
	if qRows, err := s.dbReader.QueryContext(ctx, `SELECT COALESCE(series_id, '') FROM gap_perfect_series`); err == nil {
		for qRows.Next() {
			var sid string
			if qRows.Scan(&sid) == nil {
				if sid = strings.TrimSpace(sid); sid != "" {
					ignoredSeries[sid] = true
				}
			}
		}
		_ = qRows.Close()
	}
	if len(ignoredSeries) == 0 && len(ignoredSeasons) == 0 && len(ignoredEpisodes) == 0 {
		return rows
	}
	filtered := make([]GapRecord, 0, len(rows))
	for _, item := range rows {
		if ignoredSeries[item.SeriesID] || ignoredSeasons[seasonKey{item.SeriesID, item.SeasonNumber}] || ignoredEpisodes[epKey{item.SeriesID, item.SeasonNumber, item.EpisodeNumber}] {
			continue
		}
		filtered = append(filtered, item)
	}
	return filtered
}

// NormalizeSeriesState maps a raw FBZ / TMDB seriesStatus string onto canonical
// completion states ("ended", "ongoing", or "").
func NormalizeSeriesState(raw string) string {
	return emby.NormalizeSeriesState(raw)
}

func parseGapSeriesStateFilter(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return "", true
	case "ended":
		return "ended", true
	case "ongoing":
		return "ongoing", true
	default:
		return "", false
	}
}

func effectiveGapSeriesState(seriesState, seriesStatus string) string {
	switch strings.ToLower(strings.TrimSpace(seriesState)) {
	case "ended":
		return "ended"
	case "ongoing":
		return "ongoing"
	default:
		return NormalizeSeriesState(seriesStatus)
	}
}

func fetchFBZGaps(ctx context.Context, client FBZMissingClient) ([]GapRecord, emby.FBZMissingSummary, error) {
	summary, err := client.FBZMissingSummary(ctx)
	if err != nil {
		return nil, summary, fbzError(err)
	}
	byLibrary := map[string]string{}
	for _, lib := range summary.Libraries {
		libID := strings.TrimSpace(firstNonEmptyString(string(lib.LibraryID), string(lib.ID)))
		if libID != "" {
			byLibrary[libID] = firstNonEmptyString(lib.LibraryName, lib.Name)
		}
	}
	rows := []GapRecord{}
	cursors := map[string]bool{}
	type episodeKey struct {
		series          string
		season, episode int
	}
	seen := map[episodeKey]bool{}
	cursor := ""
	for range fbzPageLimit {
		page, err := client.FBZMissingPage(ctx, cursor)
		if err != nil {
			return nil, summary, fbzError(err)
		}
		for _, item := range page.Items {
			id := strings.TrimSpace(string(item.SeriesID))
			if item.Status != "missing" || !safeGapIDRe.MatchString(id) || item.Season < 0 || item.Episode <= 0 {
				continue
			}
			key := episodeKey{id, item.Season, item.Episode}
			if seen[key] {
				continue
			}
			if len(rows) >= fbzMaxItems {
				return nil, summary, errors.New("FBZ 原生缺集数量超过安全上限")
			}
			seen[key] = true
			libID := strings.TrimSpace(string(item.LibraryID))
			seriesStatus := strings.TrimSpace(item.SeriesStatus)
			rows = append(rows, GapRecord{
				ID:              int64(len(rows) + 1),
				SeriesPosterTag: strings.TrimSpace(item.SeriesPosterTag),
				SeriesID:        id,
				SeriesName:      strings.TrimSpace(item.SeriesTitle),
				SeriesStatus:    seriesStatus,
				SeriesState:     NormalizeSeriesState(seriesStatus),
				SeasonNumber:    item.Season,
				EpisodeNumber:   item.Episode,
				EpisodeName:     firstNonEmptyString(item.EpisodeName, item.Title),
				AirDate:         strings.TrimSpace(item.AirDate),
				TMDBID:          strings.TrimSpace(string(item.TMDBID)),
				LibraryID:       libID,
				LibraryName:     firstNonEmptyString(item.LibraryName, byLibrary[libID]),
			})
		}
		next := strings.TrimSpace(page.NextCursor)
		if next == "" {
			return rows, summary, nil
		}
		if next == cursor || cursors[next] || len(next) > 2048 {
			return nil, summary, errors.New("FBZ 原生缺集返回无效分页游标")
		}
		cursors[next] = true
		cursor = next
	}
	return nil, summary, errors.New("FBZ 原生缺集页数超过安全上限")
}

func fbzError(err error) error {
	var upstream *emby.APIError
	if errors.As(err, &upstream) {
		if upstream.StatusCode == http.StatusNotFound {
			return errors.New("当前媒体服务器未提供 FBZ 原生缺集接口，请选择 MediaHub 自扫描或检查 FBZ 地址")
		}
		return fmt.Errorf("FBZ 原生缺集请求失败（HTTP %d），请检查地址和管理员 API Key", upstream.StatusCode)
	}
	return errors.New("无法读取 FBZ 原生缺集，请检查服务器连接和接口响应")
}

func nativeGapMeta(rows []GapRecord, stamp time.Time) GapScanMeta {
	series := map[string]bool{}
	for _, row := range rows {
		series[row.SeriesID] = true
	}
	return GapScanMeta{
		ScanID: fmt.Sprintf("fbz-%d", stamp.UnixNano()), Status: "completed", TotalSeries: len(series),
		ScannedSeries: len(series), GapSeries: len(series), TotalMissing: len(rows),
		FinishedAt: stamp.Format(time.RFC3339Nano), UpdatedAt: stamp.Format(time.RFC3339Nano),
	}
}

func filterNativeGaps(rows []GapRecord, filter GapListFilter) ([]GapRecord, int) {
	items := make([]GapRecord, 0)
	search := strings.ToLower(strings.TrimSpace(filter.Search))
	seriesState, _ := parseGapSeriesStateFilter(filter.SeriesState)
	for _, row := range rows {
		if (filter.SeriesID != "" && row.SeriesID != filter.SeriesID) ||
			(filter.LibraryID != "" && row.LibraryID != filter.LibraryID) ||
			(filter.LibraryName != "" && row.LibraryName != filter.LibraryName) ||
			(seriesState != "" && effectiveGapSeriesState(row.SeriesState, row.SeriesStatus) != seriesState) ||
			(filter.Season != nil && row.SeasonNumber != *filter.Season) ||
			(filter.Status != nil && row.Status != *filter.Status) ||
			(search != "" && !strings.Contains(strings.ToLower(row.SeriesName), search)) {
			continue
		}
		items = append(items, row)
	}
	total := len(items)
	start := min(total, filter.Offset)
	return items[start : start+min(total-start, filter.Limit)], total
}

func (s *Service) fbzProgress(w http.ResponseWriter, r *http.Request) {
	seriesState, ok := parseGapSeriesStateFilter(firstNonEmpty(r.URL.Query().Get("series_state"), r.URL.Query().Get("seriesState")))
	if !ok {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "series_state must be one of: all, ended, ongoing")
		return
	}
	rows, summary, stamp, err := s.fbzGaps(r.Context(), r.URL.Query().Get("refresh") == "1")
	if err != nil {
		s.writeFBZError(w, err)
		return
	}
	if seriesState != "" {
		filtered := make([]GapRecord, 0, len(rows))
		for _, row := range rows {
			if effectiveGapSeriesState(row.SeriesState, row.SeriesStatus) == seriesState {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	results := groupGapRecordsForFrontend(rows)
	autoFill := s.readKVMap(r.Context(), "gaps_auto_fill")
	for _, item := range results {
		id, _ := item["series_id"].(string)
		enabled, configured := autoFill[id].(bool)
		if !configured {
			enabled, _ = autoFill["_all"].(bool)
		}
		item["auto_fill"] = enabled
	}
	meta := nativeGapMeta(rows, stamp)
	excluded := s.fbzExcludedLibrarySet(r.Context())
	activeLibCount := 0
	for _, lib := range summary.Libraries {
		libID := strings.ToLower(strings.TrimSpace(firstNonEmptyString(string(lib.LibraryID), string(lib.ID))))
		if libID != "" && excluded[libID] {
			continue
		}
		activeLibCount++
	}
	if activeLibCount == 0 && len(results) > 0 {
		libNames := map[string]struct{}{}
		for _, item := range results {
			if name, _ := item["library_name"].(string); strings.TrimSpace(name) != "" {
				libNames[strings.TrimSpace(name)] = struct{}{}
			}
		}
		activeLibCount = len(libNames)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "success", "data": map[string]any{
		"is_scanning": false, "progress": 100, "processed": len(results), "total": len(results),
		"results": results, "results_count": len(results), "current_item": "", "meta": meta,
		"gap_data_source":      fbzNative,
		"fbz_native_available": s.fbzClientAvailable(),
		"summary": map[string]any{
			"series_count": len(results), "gap_count": len(rows), "processed": len(results),
			"library_count": activeLibCount, "cache_revision": meta.ScanID, "pipeline_pending_count": 0,
			"fbz_native": summary,
		},
	}})
}

func (s *Service) writeFBZError(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadGateway, map[string]any{"status": "error", "message": err.Error()})
}

func (s *Service) saveGapSettings(ctx context.Context, values map[string]any) error {
	if s.dbWriter == nil {
		return nil
	}
	if err := s.ensureGapsCompatSchema(ctx); err != nil {
		return err
	}
	tx, err := s.dbWriter.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var hasUpdatedAt bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_table_info('gap_config') WHERE name='updated_at')").Scan(&hasUpdatedAt); err != nil {
		return err
	}
	now := formatSQLiteTime(s.nowFn())
	query := "INSERT INTO gap_config(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value"
	if hasUpdatedAt {
		query = "INSERT INTO gap_config(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at"
	}
	for key, value := range values {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		args := []any{key, string(raw)}
		if hasUpdatedAt {
			args = append(args, now)
		}
		if _, err = tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type fbzSeriesTMDBEntry struct {
	id      int
	expires time.Time
}

func (s *Service) fbzSeriesTMDBID(ctx context.Context, seriesID string) int {
	client, ok := s.fbz.(interface {
		FBZSeriesTMDBID(context.Context, string) (int, error)
	})
	if !ok || !safeGapIDRe.MatchString(seriesID) {
		return 0
	}
	s.fbzTMDBMu.Lock()
	entry, found := s.fbzTMDB[seriesID]
	s.fbzTMDBMu.Unlock()
	if found && s.nowFn().Before(entry.expires) {
		return entry.id
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	id, err := client.FBZSeriesTMDBID(ctx, seriesID)
	if err != nil {
		return 0
	}
	s.fbzTMDBMu.Lock()
	defer s.fbzTMDBMu.Unlock()
	if s.fbzTMDB == nil {
		s.fbzTMDB = make(map[string]fbzSeriesTMDBEntry)
	}
	if _, exists := s.fbzTMDB[seriesID]; !exists && len(s.fbzTMDB) >= fbzTMDBCacheCapacity {
		var oldestKey string
		var oldestExpiry time.Time
		for key, item := range s.fbzTMDB {
			if oldestKey == "" || item.expires.Before(oldestExpiry) {
				oldestKey, oldestExpiry = key, item.expires
			}
		}
		delete(s.fbzTMDB, oldestKey)
	}
	s.fbzTMDB[seriesID] = fbzSeriesTMDBEntry{id, s.nowFn().Add(6 * time.Hour)}
	return id
}
