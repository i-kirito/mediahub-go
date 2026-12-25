package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
)

// RefinerProbeCacheEntry stores the last probed media quality for an item.
// Once probed, it remains valid across full-library rescans and restarts until
// a media-server webhook (library.new / item.deleted / wash replace) invalidates it.
type RefinerProbeCacheEntry struct {
	CacheKey       string `json:"cache_key"`
	ItemID         string `json:"item_id"`
	FilePath       string `json:"file_path"`
	PathKey        string `json:"path_key"`
	Cloud115FileID string `json:"cloud115_file_id,omitempty"`
	Cloud115CID    string `json:"cloud115_cid,omitempty"`
	PickCode       string `json:"pick_code,omitempty"`
	Resolution     string `json:"resolution"`
	VideoCodec     string `json:"video_codec"`
	AudioCodec     string `json:"audio_codec"`
	Bitrate        int64  `json:"bitrate"`
	SizeBytes      int64  `json:"size_bytes"`
	HasHDR         bool   `json:"has_hdr"`
	HasDoVi        bool   `json:"has_dovi"`
	Score          int    `json:"score"`
	ProbeSource    string `json:"probe_source"`
	ProbedAt       string `json:"probed_at"`
}

// normalizeProbePathKey normalizes a media path (lowercase, forward slashes,
// without trailing video/.strm extension) so probe cache survives .strm -> .mkv
// cloud migration on the same media file.
func normalizeProbePathKey(filePath string) string {
	norm := strings.ToLower(normalizeSlashPath(filePath))
	if norm == "" {
		return ""
	}
	norm = strings.TrimLeft(norm, "/")
	ext := path.Ext(norm)
	if ext == ".strm" || probeMediaExts[ext] {
		norm = strings.TrimSuffix(norm, ext)
	}
	return strings.TrimSpace(norm)
}

func probeCacheKeyFor(itemID, filePath string) string {
	if id := strings.TrimSpace(itemID); id != "" {
		return "id:" + id
	}
	if pk := normalizeProbePathKey(filePath); pk != "" {
		return "path:" + pk
	}
	return ""
}

// RefinerProbeCacheCleanRequest describes a safe, scoped probe cache cleanup action.
type RefinerProbeCacheCleanRequest struct {
	Scope   string   `json:"scope"`    // "invalid" (default), "anomaly", "items"
	ItemIDs []string `json:"item_ids"` // used when scope == "items"
}

// RefinerProbeCacheCleanResult reports counts of cleaned dirty/cross-matched cache records.
type RefinerProbeCacheCleanResult struct {
	Scope                  string `json:"scope"`
	RemovedInvalid         int64  `json:"removed_invalid"`
	RemovedCrossMatched    int64  `json:"removed_cross_matched"`
	RemovedAnomalyCache    int64  `json:"removed_anomaly_cache"`
	RemovedItems           int64  `json:"removed_items"`
	RemovedTotal           int64  `json:"removed_total"`
	ClampedItemScores      int64  `json:"clamped_item_scores"`
	ResetCrossMatchedItems int64  `json:"reset_cross_matched_items"`
	RemainingCache         int    `json:"remaining_cache"`
}

func isUnknownResolution(res string) bool {
	v := strings.ToLower(strings.TrimSpace(res))
	return v == "" || v == "unknown" || v == "0x0"
}

// isValidRefinerProbeCacheEntry returns true only when a persisted probe cache
// record contains a resolved (non-unknown) resolution and a valid [0, 100] score.
func isValidRefinerProbeCacheEntry(e RefinerProbeCacheEntry) bool {
	if isUnknownResolution(e.Resolution) {
		return false
	}
	if e.Score < 0 || e.Score > 100 {
		return false
	}
	return true
}

// mergeProbeCacheIntoItem fills missing or unknown quality fields on item from a
// persisted probe cache entry without overriding already-rich Emby/FBZ metadata.
func mergeProbeCacheIntoItem(item *RefinerItem, cached RefinerProbeCacheEntry, targetTier, minScore int) bool {
	if item == nil || !isValidRefinerProbeCacheEntry(cached) {
		return false
	}
	origRes := item.Resolution
	origVC := item.VideoCodec
	origAC := item.AudioCodec
	origSize := item.SizeBytes
	origBR := item.Bitrate
	origHDR := item.HasHDR
	origDV := item.HasDoVi
	origScore := item.Score
	origFID := item.Cloud115FileID
	origCID := item.Cloud115CID

	if isUnknownResolution(item.Resolution) && !isUnknownResolution(cached.Resolution) {
		item.Resolution = cached.Resolution
		item.CurrentQuality = cached.Resolution
	}
	if item.VideoCodec == "" && cached.VideoCodec != "" {
		item.VideoCodec = cached.VideoCodec
	}
	if item.AudioCodec == "" && cached.AudioCodec != "" {
		item.AudioCodec = cached.AudioCodec
	}
	// Preserve whole-season SizeBytes whenever already populated.
	if item.SizeBytes <= 0 && cached.SizeBytes > 0 {
		item.SizeBytes = cached.SizeBytes
	}
	if item.Bitrate <= 0 && cached.Bitrate > 0 {
		item.Bitrate = cached.Bitrate
	}
	if !item.HasHDR && cached.HasHDR {
		item.HasHDR = true
	}
	if !item.HasDoVi && cached.HasDoVi {
		item.HasDoVi = true
		item.HasHDR = true
	}
	if item.Cloud115FileID == "" && cached.Cloud115FileID != "" {
		item.Cloud115FileID = cached.Cloud115FileID
	}
	if item.Cloud115CID == "" && cached.Cloud115CID != "" {
		item.Cloud115CID = cached.Cloud115CID
	}

	tier := resolutionTier(item.Resolution)
	if tier == 0 {
		tier = 1
	}
	recomputed := scoreMediaQuality(tier, item.VideoCodec, item.AudioCodec, item.HasHDR, item.HasDoVi, false, false, item.Bitrate)
	nextScore := clampQualityScore(item.Score)
	if cachedScore := clampQualityScore(cached.Score); cachedScore > nextScore {
		nextScore = cachedScore
	}
	if recomputed > nextScore {
		nextScore = recomputed
	}
	item.Score = clampQualityScore(nextScore)

	if targetTier > 0 {
		item.UpgradeCandidate = isRefinerUpgradeCandidate(tier, targetTier, item.Score, minScore)
	}

	return item.Resolution != origRes ||
		item.VideoCodec != origVC ||
		item.AudioCodec != origAC ||
		item.SizeBytes != origSize ||
		item.Bitrate != origBR ||
		item.HasHDR != origHDR ||
		item.HasDoVi != origDV ||
		item.Score != origScore ||
		item.Cloud115FileID != origFID ||
		item.Cloud115CID != origCID
}

// GetRefinerProbeCache retrieves a persisted probe record by item_id or normalized path_key.
func (s *Store) GetRefinerProbeCache(ctx context.Context, itemID, filePath string) (*RefinerProbeCacheEntry, bool, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, false, err
	}
	id := strings.TrimSpace(itemID)
	pk := normalizeProbePathKey(filePath)
	if id == "" && pk == "" {
		return nil, false, nil
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		if id != "" {
			if e, ok := s.memProbeCache["id:"+id]; ok {
				cp := e
				return &cp, true, nil
			}
		}
		if pk != "" {
			for _, e := range s.memProbeCache {
				if e.PathKey == pk {
					cp := e
					return &cp, true, nil
				}
			}
		}
		return nil, false, nil
	}

	scanOne := func(query string, arg any) (*RefinerProbeCacheEntry, bool, error) {
		var e RefinerProbeCacheEntry
		var hdr, dovi int
		err := s.reader.QueryRowContext(ctx, query, arg).Scan(
			&e.CacheKey, &e.ItemID, &e.FilePath, &e.PathKey,
			&e.Cloud115FileID, &e.Cloud115CID, &e.PickCode,
			&e.Resolution, &e.VideoCodec, &e.AudioCodec,
			&e.Bitrate, &e.SizeBytes, &hdr, &dovi, &e.Score,
			&e.ProbeSource, &e.ProbedAt,
		)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		e.HasHDR = hdr == 1
		e.HasDoVi = dovi == 1
		return &e, true, nil
	}

	const selectCols = `SELECT cache_key, item_id, file_path, path_key,
		cloud115_file_id, cloud115_cid, pick_code,
		resolution, video_codec, audio_codec,
		bitrate, size_bytes, has_hdr, has_dovi, score,
		probe_source, probed_at
		FROM refiner_probe_cache`

	if id != "" {
		if e, ok, err := scanOne(selectCols+` WHERE item_id = ? LIMIT 1`, id); err != nil || ok {
			return e, ok, err
		}
	}
	if pk != "" {
		return scanOne(selectCols+` WHERE path_key = ? ORDER BY probed_at DESC LIMIT 1`, pk)
	}
	return nil, false, nil
}

// SaveRefinerProbeCache upserts a persistent probe record so subsequent probes
// and full-library rescans reuse it until a webhook invalidates the item.
// Unresolved ("unknown" / empty) entries are never persisted so failed probes
// cannot permanently lock out future retries.
func (s *Store) SaveRefinerProbeCache(ctx context.Context, entry RefinerProbeCacheEntry) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	if isUnknownResolution(entry.Resolution) {
		return nil
	}
	entry.ItemID = strings.TrimSpace(entry.ItemID)
	entry.FilePath = normalizeSlashPath(entry.FilePath)
	entry.PathKey = normalizeProbePathKey(entry.FilePath)
	entry.Score = clampQualityScore(entry.Score)
	if entry.CacheKey == "" {
		entry.CacheKey = probeCacheKeyFor(entry.ItemID, entry.FilePath)
	}
	if entry.CacheKey == "" {
		return nil
	}
	if entry.ProbedAt == "" {
		entry.ProbedAt = formatSQLiteTime(s.nowFn())
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		if entry.ItemID != "" {
			if _, liveExists := s.memRefinerItems[entry.ItemID]; liveExists {
				for k, old := range s.memProbeCache {
					if k == entry.CacheKey || old.ItemID == "" || old.ItemID == entry.ItemID {
						continue
					}
					if _, stillLive := s.memRefinerItems[old.ItemID]; stillLive {
						continue
					}
					sameFID := entry.Cloud115FileID != "" && old.Cloud115FileID == entry.Cloud115FileID
					samePC := entry.PickCode != "" && old.PickCode == entry.PickCode
					if sameFID || samePC {
						delete(s.memProbeCache, k)
					}
				}
			}
		}
		s.memProbeCache[entry.CacheKey] = entry
		s.memMu.Unlock()
		return nil
	}

	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO refiner_probe_cache (
			cache_key, item_id, file_path, path_key,
			cloud115_file_id, cloud115_cid, pick_code,
			resolution, video_codec, audio_codec,
			bitrate, size_bytes, has_hdr, has_dovi, score,
			probe_source, probed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(cache_key) DO UPDATE SET
			item_id = CASE WHEN excluded.item_id <> '' THEN excluded.item_id ELSE refiner_probe_cache.item_id END,
			file_path = CASE WHEN excluded.file_path <> '' THEN excluded.file_path ELSE refiner_probe_cache.file_path END,
			path_key = CASE WHEN excluded.path_key <> '' THEN excluded.path_key ELSE refiner_probe_cache.path_key END,
			cloud115_file_id = CASE WHEN excluded.cloud115_file_id <> '' THEN excluded.cloud115_file_id ELSE refiner_probe_cache.cloud115_file_id END,
			cloud115_cid = CASE WHEN excluded.cloud115_cid <> '' THEN excluded.cloud115_cid ELSE refiner_probe_cache.cloud115_cid END,
			pick_code = CASE WHEN excluded.pick_code <> '' THEN excluded.pick_code ELSE refiner_probe_cache.pick_code END,
			resolution = CASE WHEN excluded.resolution <> '' AND LOWER(excluded.resolution) <> 'unknown' THEN excluded.resolution ELSE refiner_probe_cache.resolution END,
			video_codec = CASE WHEN excluded.video_codec <> '' THEN excluded.video_codec ELSE refiner_probe_cache.video_codec END,
			audio_codec = CASE WHEN excluded.audio_codec <> '' THEN excluded.audio_codec ELSE refiner_probe_cache.audio_codec END,
			bitrate = CASE WHEN excluded.bitrate > 0 THEN excluded.bitrate ELSE refiner_probe_cache.bitrate END,
			size_bytes = CASE WHEN excluded.size_bytes > 0 THEN excluded.size_bytes ELSE refiner_probe_cache.size_bytes END,
			has_hdr = CASE WHEN excluded.has_hdr = 1 THEN 1 ELSE refiner_probe_cache.has_hdr END,
			has_dovi = CASE WHEN excluded.has_dovi = 1 THEN 1 ELSE refiner_probe_cache.has_dovi END,
			score = excluded.score,
			probe_source = CASE WHEN excluded.probe_source <> '' THEN excluded.probe_source ELSE refiner_probe_cache.probe_source END,
			probed_at = excluded.probed_at
	`,
		entry.CacheKey, entry.ItemID, entry.FilePath, entry.PathKey,
		entry.Cloud115FileID, entry.Cloud115CID, entry.PickCode,
		entry.Resolution, entry.VideoCodec, entry.AudioCodec,
		entry.Bitrate, entry.SizeBytes, boolToInt(entry.HasHDR), boolToInt(entry.HasDoVi), entry.Score,
		entry.ProbeSource, entry.ProbedAt,
	)
	if err != nil {
		return fmt.Errorf("save refiner_probe_cache: %w", err)
	}
	// Prune stale orphan cache rows (from renamed/re-ID'd items no longer in refiner_items)
	// that carried the exact same 115 file_id or pick_code so they cannot trigger false cross_matched_count.
	if entry.ItemID != "" && (entry.Cloud115FileID != "" || entry.PickCode != "") {
		_, _ = s.writer.ExecContext(ctx, `
			DELETE FROM refiner_probe_cache
			WHERE cache_key <> ?
			  AND TRIM(COALESCE(item_id, '')) <> ''
			  AND item_id <> ?
			  AND (
				(? <> '' AND cloud115_file_id = ?)
				OR (? <> '' AND pick_code = ?)
			  )
			  AND EXISTS (SELECT 1 FROM refiner_items WHERE item_id = ?)
			  AND NOT EXISTS (SELECT 1 FROM refiner_items WHERE item_id = refiner_probe_cache.item_id)
		`,
			entry.CacheKey,
			entry.ItemID,
			entry.Cloud115FileID, entry.Cloud115FileID,
			entry.PickCode, entry.PickCode,
			entry.ItemID,
		)
	}
	return nil
}

// InvalidateRefinerProbeCache deletes cached probe entries matching itemID or any
// provided file paths (normalized via path_key). Invoked when a webhook reports
// library.new / item.deleted / wash file replacement.
func (s *Store) InvalidateRefinerProbeCache(ctx context.Context, itemID string, filePaths ...string) (int64, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return 0, err
	}
	id := strings.TrimSpace(itemID)
	pathKeys := make([]string, 0, len(filePaths))
	rawPaths := make([]string, 0, len(filePaths))
	seenPK := make(map[string]struct{})
	for _, fp := range filePaths {
		norm := normalizeSlashPath(fp)
		if norm == "" {
			continue
		}
		rawPaths = append(rawPaths, norm)
		if pk := normalizeProbePathKey(norm); pk != "" {
			if _, dup := seenPK[pk]; !dup {
				seenPK[pk] = struct{}{}
				pathKeys = append(pathKeys, pk)
			}
		}
	}
	if id == "" && len(pathKeys) == 0 {
		return 0, nil
	}

	if !s.hasSQL() {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		var removed int64
		for k, e := range s.memProbeCache {
			match := id != "" && e.ItemID == id
			if !match && e.PathKey != "" {
				if _, ok := seenPK[e.PathKey]; ok {
					match = true
				}
			}
			if match {
				delete(s.memProbeCache, k)
				removed++
			}
		}
		return removed, nil
	}

	var conds []string
	var args []any
	if id != "" {
		conds = append(conds, "item_id = ?", "cache_key = ?")
		args = append(args, id, "id:"+id)
	}
	for _, pk := range pathKeys {
		conds = append(conds, "path_key = ?", "cache_key = ?")
		args = append(args, pk, "path:"+pk)
	}
	for _, rp := range rawPaths {
		conds = append(conds, "file_path = ?")
		args = append(args, rp)
	}
	res, err := s.writer.ExecContext(ctx, `DELETE FROM refiner_probe_cache WHERE `+strings.Join(conds, " OR "), args...)
	if err != nil {
		return 0, fmt.Errorf("invalidate refiner_probe_cache: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// DeleteRefinerItem removes a deleted item from refiner_items and clears cached counts.
func (s *Store) DeleteRefinerItem(ctx context.Context, itemID string) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	id := strings.TrimSpace(itemID)
	if id == "" {
		return nil
	}
	if !s.hasSQL() {
		s.memMu.Lock()
		delete(s.memRefinerItems, id)
		s.memMu.Unlock()
		s.invalidateRefinerCache()
		return nil
	}
	if _, err := s.writer.ExecContext(ctx, `DELETE FROM refiner_items WHERE item_id = ?`, id); err != nil {
		return fmt.Errorf("delete refiner_item %s: %w", id, err)
	}
	s.invalidateRefinerCache()
	return nil
}

// LoadRefinerProbeCacheMap loads all valid persisted probe cache entries indexed by
// item_id and path_key so ReplaceRefinerItems and batch probe skip dirty rows
// (unknown resolution or out-of-range score) automatically.
func (s *Store) LoadRefinerProbeCacheMap(ctx context.Context) (map[string]RefinerProbeCacheEntry, map[string]RefinerProbeCacheEntry, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return nil, nil, err
	}
	byID := make(map[string]RefinerProbeCacheEntry)
	byPath := make(map[string]RefinerProbeCacheEntry)
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		for _, e := range s.memProbeCache {
			if !isValidRefinerProbeCacheEntry(e) {
				continue
			}
			if e.ItemID != "" {
				byID[e.ItemID] = e
			}
			if e.PathKey != "" {
				byPath[e.PathKey] = e
			}
		}
		return byID, byPath, nil
	}

	rows, err := s.reader.QueryContext(ctx, `
		SELECT cache_key, item_id, file_path, path_key,
		       cloud115_file_id, cloud115_cid, pick_code,
		       resolution, video_codec, audio_codec,
		       bitrate, size_bytes, has_hdr, has_dovi, score,
		       probe_source, probed_at
		FROM refiner_probe_cache
	`)
	if err != nil {
		return nil, nil, fmt.Errorf("load refiner_probe_cache: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e RefinerProbeCacheEntry
		var hdr, dovi int
		if err := rows.Scan(
			&e.CacheKey, &e.ItemID, &e.FilePath, &e.PathKey,
			&e.Cloud115FileID, &e.Cloud115CID, &e.PickCode,
			&e.Resolution, &e.VideoCodec, &e.AudioCodec,
			&e.Bitrate, &e.SizeBytes, &hdr, &dovi, &e.Score,
			&e.ProbeSource, &e.ProbedAt,
		); err != nil {
			continue
		}
		e.HasHDR = hdr == 1
		e.HasDoVi = dovi == 1
		if !isValidRefinerProbeCacheEntry(e) {
			continue
		}
		if e.ItemID != "" {
			byID[e.ItemID] = e
		}
		if e.PathKey != "" {
			byPath[e.PathKey] = e
		}
	}
	return byID, byPath, rows.Err()
}

// CountRefinerProbeCache returns the number of valid cached probe entries.
func (s *Store) CountRefinerProbeCache(ctx context.Context) int {
	if err := s.EnsureSchema(ctx); err != nil {
		return 0
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		cnt := 0
		for _, e := range s.memProbeCache {
			if isValidRefinerProbeCacheEntry(e) {
				cnt++
			}
		}
		return cnt
	}
	var cnt int
	_ = s.reader.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM refiner_probe_cache
		WHERE LOWER(TRIM(COALESCE(resolution, ''))) NOT IN ('', 'unknown', '0x0')
		  AND score >= 0 AND score <= 100
	`).Scan(&cnt)
	return cnt
}

// findCrossMatchedCacheKeys identifies cache keys sharing the same non-empty
// cloud115_file_id or pick_code across >=2 distinct media targets (path_key or cache_key),
// which indicates historical Bug 1 cross-item mismatch pollution.
func findCrossMatchedCacheKeys(entries []RefinerProbeCacheEntry) map[string]struct{} {
	bad, _ := classifyCrossMatchedCacheEntries(entries, nil)
	return bad
}

func classifyCrossMatchedCacheEntries(entries []RefinerProbeCacheEntry, liveItems map[string]string) (badCacheKeys map[string]struct{}, badLiveItemIDs map[string]struct{}) {
	fidTargets := make(map[string]map[string]struct{})
	pcTargets := make(map[string]map[string]struct{})
	fidLiveTargets := make(map[string]map[string]struct{})
	pcLiveTargets := make(map[string]map[string]struct{})

	isEntryLive := func(e RefinerProbeCacheEntry) bool {
		if len(liveItems) == 0 {
			return true
		}
		id := strings.TrimSpace(e.ItemID)
		if id == "" {
			return true
		}
		_, ok := liveItems[id]
		return ok
	}

	for _, e := range entries {
		target := strings.TrimSpace(e.PathKey)
		if target == "" {
			target = strings.TrimSpace(e.CacheKey)
		}
		live := isEntryLive(e)
		if fid := strings.TrimSpace(e.Cloud115FileID); fid != "" {
			if fidTargets[fid] == nil {
				fidTargets[fid] = make(map[string]struct{})
			}
			fidTargets[fid][target] = struct{}{}
			if live {
				if fidLiveTargets[fid] == nil {
					fidLiveTargets[fid] = make(map[string]struct{})
				}
				fidLiveTargets[fid][target] = struct{}{}
			}
		}
		if pc := strings.TrimSpace(e.PickCode); pc != "" {
			if pcTargets[pc] == nil {
				pcTargets[pc] = make(map[string]struct{})
			}
			pcTargets[pc][target] = struct{}{}
			if live {
				if pcLiveTargets[pc] == nil {
					pcLiveTargets[pc] = make(map[string]struct{})
				}
				pcLiveTargets[pc][target] = struct{}{}
			}
		}
	}

	badCacheKeys = make(map[string]struct{})
	badLiveItemIDs = make(map[string]struct{})
	for _, e := range entries {
		live := isEntryLive(e)
		fid := strings.TrimSpace(e.Cloud115FileID)
		pc := strings.TrimSpace(e.PickCode)

		if fid != "" && len(fidTargets[fid]) >= 2 {
			liveCnt := len(fidLiveTargets[fid])
			if len(liveItems) > 0 && liveCnt == 1 {
				// Only 1 live item owns this file_id; only dead orphan cache rows are dirty.
				if !live {
					badCacheKeys[e.CacheKey] = struct{}{}
				}
			} else {
				badCacheKeys[e.CacheKey] = struct{}{}
				if live && strings.TrimSpace(e.ItemID) != "" {
					badLiveItemIDs[strings.TrimSpace(e.ItemID)] = struct{}{}
				}
			}
		}
		if pc != "" && len(pcTargets[pc]) >= 2 {
			liveCnt := len(pcLiveTargets[pc])
			if len(liveItems) > 0 && liveCnt == 1 {
				if !live {
					badCacheKeys[e.CacheKey] = struct{}{}
				}
			} else {
				badCacheKeys[e.CacheKey] = struct{}{}
				if live && strings.TrimSpace(e.ItemID) != "" {
					badLiveItemIDs[strings.TrimSpace(e.ItemID)] = struct{}{}
				}
			}
		}
	}
	return badCacheKeys, badLiveItemIDs
}

func (s *Store) loadLiveRefinerItemMediaTypes(ctx context.Context) map[string]string {
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		if len(s.memRefinerItems) == 0 {
			return nil
		}
		out := make(map[string]string, len(s.memRefinerItems))
		for id, it := range s.memRefinerItems {
			out[strings.TrimSpace(id)] = it.MediaType
		}
		return out
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT item_id, media_type FROM refiner_items`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var id, mt string
		if rows.Scan(&id, &mt) == nil && strings.TrimSpace(id) != "" {
			out[strings.TrimSpace(id)] = mt
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// CountDirtyRefinerProbeCache returns counts of invalid (unknown resolution / out-of-range score)
// and suspected cross-matched (duplicate 115 file_id/pick_code) cache entries.
func (s *Store) CountDirtyRefinerProbeCache(ctx context.Context) (invalid int, crossMatched int) {
	if err := s.EnsureSchema(ctx); err != nil {
		return 0, 0
	}
	all, err := s.listAllRefinerProbeCache(ctx)
	if err != nil {
		return 0, 0
	}
	validEntries := make([]RefinerProbeCacheEntry, 0, len(all))
	for _, e := range all {
		if !isValidRefinerProbeCacheEntry(e) {
			invalid++
		} else {
			validEntries = append(validEntries, e)
		}
	}
	liveItems := s.loadLiveRefinerItemMediaTypes(ctx)
	badKeys, _ := classifyCrossMatchedCacheEntries(validEntries, liveItems)
	crossMatched = len(badKeys)
	return invalid, crossMatched
}

func (s *Store) listAllRefinerProbeCache(ctx context.Context) ([]RefinerProbeCacheEntry, error) {
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		out := make([]RefinerProbeCacheEntry, 0, len(s.memProbeCache))
		for _, e := range s.memProbeCache {
			out = append(out, e)
		}
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT cache_key, item_id, file_path, path_key,
		       cloud115_file_id, cloud115_cid, pick_code,
		       resolution, video_codec, audio_codec,
		       bitrate, size_bytes, has_hdr, has_dovi, score,
		       probe_source, probed_at
		FROM refiner_probe_cache
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RefinerProbeCacheEntry
	for rows.Next() {
		var e RefinerProbeCacheEntry
		var hdr, dovi int
		if err := rows.Scan(
			&e.CacheKey, &e.ItemID, &e.FilePath, &e.PathKey,
			&e.Cloud115FileID, &e.Cloud115CID, &e.PickCode,
			&e.Resolution, &e.VideoCodec, &e.AudioCodec,
			&e.Bitrate, &e.SizeBytes, &hdr, &dovi, &e.Score,
			&e.ProbeSource, &e.ProbedAt,
		); err != nil {
			continue
		}
		e.HasHDR = hdr == 1
		e.HasDoVi = dovi == 1
		out = append(out, e)
	}
	return out, rows.Err()
}

// PurgeInvalidRefinerProbeCache removes dirty (unknown/illegal-score) and cross-matched
// probe cache entries and clamps illegal scores in refiner_items without disturbing
// valid verified records.
func (s *Store) PurgeInvalidRefinerProbeCache(ctx context.Context) (RefinerProbeCacheCleanResult, error) {
	return s.CleanRefinerProbeCache(ctx, RefinerProbeCacheCleanRequest{Scope: "invalid"})
}

// CleanRefinerProbeCache safely removes dirty, cross-matched, or scoped probe cache
// records without deleting normal verified probe data.
func (s *Store) CleanRefinerProbeCache(ctx context.Context, req RefinerProbeCacheCleanRequest) (RefinerProbeCacheCleanResult, error) {
	if err := s.EnsureSchema(ctx); err != nil {
		return RefinerProbeCacheCleanResult{}, err
	}
	scope := strings.ToLower(strings.TrimSpace(req.Scope))
	if scope == "" {
		scope = "invalid"
	}
	res := RefinerProbeCacheCleanResult{Scope: scope}

	switch scope {
	case "items":
		for _, id := range req.ItemIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" {
				continue
			}
			n, err := s.InvalidateRefinerProbeCache(ctx, trimmed)
			if err != nil {
				return res, err
			}
			res.RemovedItems += n
		}
		res.RemovedTotal = res.RemovedItems
		res.RemainingCache = s.CountRefinerProbeCache(ctx)
		return res, nil
	case "invalid", "anomaly":
	default:
		return res, fmt.Errorf("%w: unsupported cache clean scope %q", ErrInvalidArgument, scope)
	}

	allCache, err := s.listAllRefinerProbeCache(ctx)
	if err != nil {
		return res, err
	}
	invalidKeys := make([]string, 0)
	validCache := make([]RefinerProbeCacheEntry, 0, len(allCache))
	for _, e := range allCache {
		if !isValidRefinerProbeCacheEntry(e) {
			invalidKeys = append(invalidKeys, e.CacheKey)
		} else {
			validCache = append(validCache, e)
		}
	}
	liveItems := s.loadLiveRefinerItemMediaTypes(ctx)
	crossKeySet, crossLiveItemIDs := classifyCrossMatchedCacheEntries(validCache, liveItems)
	crossKeys := make([]string, 0, len(crossKeySet))
	for k := range crossKeySet {
		crossKeys = append(crossKeys, k)
	}

	deleteCacheKeys := func(keys []string) (int64, error) {
		if len(keys) == 0 {
			return 0, nil
		}
		if !s.hasSQL() {
			s.memMu.Lock()
			defer s.memMu.Unlock()
			var removed int64
			for _, k := range keys {
				if _, ok := s.memProbeCache[k]; ok {
					delete(s.memProbeCache, k)
					removed++
				}
			}
			return removed, nil
		}
		var removed int64
		const chunkSize = 200
		for start := 0; start < len(keys); start += chunkSize {
			end := start + chunkSize
			if end > len(keys) {
				end = len(keys)
			}
			chunk := keys[start:end]
			ph := strings.Repeat("?,", len(chunk))
			ph = ph[:len(ph)-1]
			args := make([]any, len(chunk))
			for i, k := range chunk {
				args[i] = k
			}
			execRes, err := s.writer.ExecContext(ctx, `DELETE FROM refiner_probe_cache WHERE cache_key IN (`+ph+`)`, args...)
			if err != nil {
				return removed, fmt.Errorf("delete dirty refiner_probe_cache: %w", err)
			}
			if n, err := execRes.RowsAffected(); err == nil {
				removed += n
			}
		}
		return removed, nil
	}

	if n, err := deleteCacheKeys(invalidKeys); err != nil {
		return res, err
	} else {
		res.RemovedInvalid = n
	}
	if n, err := deleteCacheKeys(crossKeys); err != nil {
		return res, err
	} else {
		res.RemovedCrossMatched = n
	}

	// Clamp legacy out-of-range item scores (>100 or <0) and reset cross-matched
	// refiner_items sharing the same non-empty cloud115_file_id across distinct items.
	if !s.hasSQL() {
		s.memMu.Lock()
		fidToTargets := make(map[string]map[string]struct{})
		for _, it := range s.memRefinerItems {
			if fid := strings.TrimSpace(it.Cloud115FileID); fid != "" {
				pk := firstNonEmpty(normalizeProbePathKey(it.FilePath), it.ItemID)
				if fidToTargets[fid] == nil {
					fidToTargets[fid] = make(map[string]struct{})
				}
				fidToTargets[fid][pk] = struct{}{}
			}
		}
		var crossItemIDs []string
		for id, it := range s.memRefinerItems {
			modified := false
			if clamped := clampQualityScore(it.Score); clamped != it.Score {
				it.Score = clamped
				res.ClampedItemScores++
				modified = true
			}
			fid := strings.TrimSpace(it.Cloud115FileID)
			_, isCrossLiveFromCache := crossLiveItemIDs[strings.TrimSpace(id)]
			if (fid != "" && len(fidToTargets[fid]) >= 2) || isCrossLiveFromCache {
				it.Cloud115FileID = ""
				it.Cloud115CID = ""
				it.Resolution = "unknown"
				it.CurrentQuality = "unknown"
				it.VideoCodec = ""
				it.Bitrate = 0
				it.HasHDR = false
				it.HasDoVi = false
				if !strings.EqualFold(it.MediaType, "Season") {
					it.SizeBytes = 0
				}
				it.Score = 25
				it.UpgradeCandidate = true
				res.ResetCrossMatchedItems++
				crossItemIDs = append(crossItemIDs, id)
				modified = true
			}
			if modified {
				s.memRefinerItems[id] = it
			}
		}
		if scope == "anomaly" {
			anomalyIDs := make(map[string]struct{})
			anomalyPKs := make(map[string]struct{})
			for _, it := range s.memRefinerItems {
				if refinerItemIsAnomaly(it) {
					anomalyIDs[strings.TrimSpace(it.ItemID)] = struct{}{}
					if pk := normalizeProbePathKey(it.FilePath); pk != "" {
						anomalyPKs[pk] = struct{}{}
					}
				}
			}
			for k, e := range s.memProbeCache {
				_, idHit := anomalyIDs[strings.TrimSpace(e.ItemID)]
				_, pkHit := anomalyPKs[strings.TrimSpace(e.PathKey)]
				if idHit || pkHit {
					delete(s.memProbeCache, k)
					res.RemovedAnomalyCache++
				}
			}
		}
		s.memMu.Unlock()
		for _, id := range crossItemIDs {
			_, _ = s.InvalidateRefinerProbeCache(ctx, id)
		}
		if res.ClampedItemScores > 0 || res.ResetCrossMatchedItems > 0 {
			s.invalidateRefinerCache()
		}
	} else {
		if r1, err := s.writer.ExecContext(ctx, `UPDATE refiner_items SET score = 100 WHERE score > 100`); err == nil {
			if n, _ := r1.RowsAffected(); n > 0 {
				res.ClampedItemScores += n
			}
		}
		if r2, err := s.writer.ExecContext(ctx, `UPDATE refiner_items SET score = 0 WHERE score < 0`); err == nil {
			if n, _ := r2.RowsAffected(); n > 0 {
				res.ClampedItemScores += n
			}
		}

		resetAlready := make(map[string]struct{})
		resetOneSQLItem := func(itemID, mediaType, filePath string) {
			id := strings.TrimSpace(itemID)
			if id == "" {
				return
			}
			if _, done := resetAlready[id]; done {
				return
			}
			var updErr error
			if strings.EqualFold(mediaType, "Season") {
				_, updErr = s.writer.ExecContext(ctx, `
					UPDATE refiner_items
					SET cloud115_file_id = '', cloud115_cid = '',
					    resolution = 'unknown', current_quality = 'unknown',
					    video_codec = '', bitrate = 0, has_hdr = 0, has_dovi = 0,
					    score = 25, upgrade_candidate = 1
					WHERE item_id = ?
				`, id)
			} else {
				_, updErr = s.writer.ExecContext(ctx, `
					UPDATE refiner_items
					SET cloud115_file_id = '', cloud115_cid = '',
					    resolution = 'unknown', current_quality = 'unknown',
					    video_codec = '', bitrate = 0, size_bytes = 0, has_hdr = 0, has_dovi = 0,
					    score = 25, upgrade_candidate = 1
					WHERE item_id = ?
				`, id)
			}
			if updErr == nil {
				resetAlready[id] = struct{}{}
				res.ResetCrossMatchedItems++
				if filePath != "" {
					_, _ = s.InvalidateRefinerProbeCache(ctx, id, filePath)
				} else {
					_, _ = s.InvalidateRefinerProbeCache(ctx, id)
				}
			}
		}

		// Find distinct refiner_items polluted by the exact same cloud115_file_id.
		dupRows, err := s.reader.QueryContext(ctx, `
			SELECT item_id, media_type, file_path, cloud115_file_id
			FROM refiner_items
			WHERE TRIM(COALESCE(cloud115_file_id, '')) <> ''
			  AND cloud115_file_id IN (
				SELECT cloud115_file_id FROM refiner_items
				WHERE TRIM(COALESCE(cloud115_file_id, '')) <> ''
				GROUP BY cloud115_file_id
				HAVING COUNT(DISTINCT item_id) >= 2
			  )
		`)
		if err == nil {
			type dupRow struct {
				itemID    string
				mediaType string
				filePath  string
				fileID    string
			}
			var candidates []dupRow
			fidTargets := make(map[string]map[string]struct{})
			for dupRows.Next() {
				var dr dupRow
				if scanErr := dupRows.Scan(&dr.itemID, &dr.mediaType, &dr.filePath, &dr.fileID); scanErr == nil {
					candidates = append(candidates, dr)
					pk := firstNonEmpty(normalizeProbePathKey(dr.filePath), dr.itemID)
					if fidTargets[dr.fileID] == nil {
						fidTargets[dr.fileID] = make(map[string]struct{})
					}
					fidTargets[dr.fileID][pk] = struct{}{}
				}
			}
			dupRows.Close()
			for _, dr := range candidates {
				if len(fidTargets[dr.fileID]) < 2 {
					continue
				}
				resetOneSQLItem(dr.itemID, dr.mediaType, dr.filePath)
			}
		}
		// Also reset any live items cross-matched via pick_code in refiner_probe_cache.
		for crossID := range crossLiveItemIDs {
			resetOneSQLItem(crossID, liveItems[crossID], "")
		}

		if scope == "anomaly" {
			anomRes, err := s.writer.ExecContext(ctx, `
				DELETE FROM refiner_probe_cache
				WHERE item_id IN (SELECT item_id FROM refiner_items WHERE `+refinerAnomalySQL+`)
			`)
			if err == nil {
				if n, _ := anomRes.RowsAffected(); n > 0 {
					res.RemovedAnomalyCache += n
				}
			}
			// Also remove cache entries keyed by normalized path_key for anomaly items
			// (e.g. items whose Emby/FBZ item_id changed after .strm -> .mkv migration).
			if fpRows, fErr := s.reader.QueryContext(ctx, `SELECT file_path FROM refiner_items WHERE `+refinerAnomalySQL); fErr == nil {
				var pks []string
				seenPK := make(map[string]struct{})
				for fpRows.Next() {
					var fp string
					if fpRows.Scan(&fp) == nil {
						if pk := normalizeProbePathKey(fp); pk != "" {
							if _, dup := seenPK[pk]; !dup {
								seenPK[pk] = struct{}{}
								pks = append(pks, pk)
							}
						}
					}
				}
				fpRows.Close()
				const chunkSize = 200
				for start := 0; start < len(pks); start += chunkSize {
					end := start + chunkSize
					if end > len(pks) {
						end = len(pks)
					}
					chunk := pks[start:end]
					ph := strings.Repeat("?,", len(chunk))
					ph = ph[:len(ph)-1]
					args := make([]any, len(chunk))
					for i, pk := range chunk {
						args[i] = pk
					}
					if pkRes, pkErr := s.writer.ExecContext(ctx, `DELETE FROM refiner_probe_cache WHERE path_key IN (`+ph+`)`, args...); pkErr == nil {
						if n, _ := pkRes.RowsAffected(); n > 0 {
							res.RemovedAnomalyCache += n
						}
					}
				}
			}
		}
		if res.ClampedItemScores > 0 || res.ResetCrossMatchedItems > 0 {
			s.invalidateRefinerCache()
		}
	}

	res.RemovedTotal = res.RemovedInvalid + res.RemovedCrossMatched + res.RemovedAnomalyCache + res.RemovedItems
	res.RemainingCache = s.CountRefinerProbeCache(ctx)
	return res, nil
}

// HandleRefinerWebhookEvent invalidates persisted probe cache records when a
// media-server webhook reports a real change (library.new / item.deleted / wash)
// and triggers fast-path single-item refresh + debounced auto-rescan via
// NotifyMediaIngest for non-adult Movie/Episode/Season ingest or wash events.
func (s *Service) HandleRefinerWebhookEvent(ctx context.Context, ev RefinerWebhookEvent) {
	if s == nil || s.store == nil {
		return
	}
	eventType := strings.ToLower(strings.TrimSpace(ev.EventType))
	itemID := strings.TrimSpace(ev.ItemID)
	paths := make([]string, 0, 1+len(ev.OldFiles))
	if strings.TrimSpace(ev.Path) != "" {
		paths = append(paths, strings.TrimSpace(ev.Path))
	}
	for _, oldPath := range ev.OldFiles {
		if p := strings.TrimSpace(oldPath); p != "" {
			paths = append(paths, p)
		}
	}

	switch eventType {
	case "item.deleted", "library.deleted":
		_, _ = s.store.InvalidateRefinerProbeCache(ctx, itemID, paths...)
		if !ev.IsWash {
			if itemID != "" {
				_ = s.store.DeleteRefinerItem(ctx, itemID)
			}
			return
		}
		if !isRefinerWebhookMediaType(ev.ItemType) {
			return
		}
		cfg, _ := s.GetRefinerConfig(ctx)
		if s.isWebhookEventExcludedOrAdult(ctx, cfg, ev) {
			return
		}
		if itemID != "" {
			s.NotifyMediaIngest(ctx, "webhook:"+eventType, itemID)
		} else {
			s.NotifyMediaIngest(ctx, "webhook:"+eventType)
		}
	case "library.new", "item.added", "item.updated", "media.washed":
		_, _ = s.store.InvalidateRefinerProbeCache(ctx, itemID, paths...)
		if !isRefinerWebhookMediaType(ev.ItemType) {
			return
		}
		cfg, _ := s.GetRefinerConfig(ctx)
		if s.isWebhookEventExcludedOrAdult(ctx, cfg, ev) {
			return
		}
		if itemID != "" {
			s.NotifyMediaIngest(ctx, "webhook:"+eventType, itemID)
		} else {
			s.NotifyMediaIngest(ctx, "webhook:"+eventType)
		}
	}
}

func isRefinerWebhookMediaType(itemType string) bool {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "", "movie", "episode", "season", "series":
		return true
	default:
		return false
	}
}
