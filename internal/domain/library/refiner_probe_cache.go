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

// mergeProbeCacheIntoItem fills missing or unknown quality fields on item from a
// persisted probe cache entry without overriding already-rich Emby/FBZ metadata.
func mergeProbeCacheIntoItem(item *RefinerItem, cached RefinerProbeCacheEntry, targetTier, minScore int) bool {
	if item == nil {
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

	if (item.Resolution == "" || strings.EqualFold(item.Resolution, "unknown")) &&
		cached.Resolution != "" && !strings.EqualFold(cached.Resolution, "unknown") {
		item.Resolution = cached.Resolution
		item.CurrentQuality = cached.Resolution
	}
	if item.VideoCodec == "" && cached.VideoCodec != "" {
		item.VideoCodec = cached.VideoCodec
	}
	if item.AudioCodec == "" && cached.AudioCodec != "" {
		item.AudioCodec = cached.AudioCodec
	}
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

	if item.Score < cached.Score && cached.Score > 0 {
		item.Score = cached.Score
	} else {
		tier := resolutionTier(item.Resolution)
		if tier == 0 {
			tier = 1
		}
		recomputed := scoreMediaQuality(tier, item.VideoCodec, item.AudioCodec, item.HasHDR, item.HasDoVi, false, false, item.Bitrate)
		if recomputed > item.Score {
			item.Score = recomputed
		}
	}
	if targetTier > 0 {
		tier := resolutionTier(item.Resolution)
		if tier == 0 {
			tier = 1
		}
		item.UpgradeCandidate = tier < targetTier || item.Score < minScore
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
func (s *Store) SaveRefinerProbeCache(ctx context.Context, entry RefinerProbeCacheEntry) error {
	if err := s.EnsureSchema(ctx); err != nil {
		return err
	}
	entry.ItemID = strings.TrimSpace(entry.ItemID)
	entry.FilePath = normalizeSlashPath(entry.FilePath)
	entry.PathKey = normalizeProbePathKey(entry.FilePath)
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
			score = CASE WHEN excluded.score > refiner_probe_cache.score THEN excluded.score ELSE refiner_probe_cache.score END,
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

// LoadRefinerProbeCacheMap loads all persisted probe cache entries indexed by
// item_id and path_key so ReplaceRefinerItems can preserve probed metadata in O(1).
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
		if e.ItemID != "" {
			byID[e.ItemID] = e
		}
		if e.PathKey != "" {
			byPath[e.PathKey] = e
		}
	}
	return byID, byPath, rows.Err()
}

// CountRefinerProbeCache returns the total number of cached probe entries.
func (s *Store) CountRefinerProbeCache(ctx context.Context) int {
	if err := s.EnsureSchema(ctx); err != nil {
		return 0
	}
	if !s.hasSQL() {
		s.memMu.RLock()
		defer s.memMu.RUnlock()
		return len(s.memProbeCache)
	}
	var cnt int
	_ = s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM refiner_probe_cache`).Scan(&cnt)
	return cnt
}

// HandleRefinerWebhookEvent invalidates persisted probe cache records ONLY when
// a media-server webhook reports a real change (library.new / item.deleted / wash)
// and incrementally refreshes or removes the affected item in refiner_items.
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
		if itemID != "" && !ev.IsWash {
			_ = s.store.DeleteRefinerItem(ctx, itemID)
		}
	case "library.new", "item.added", "item.updated":
		_, _ = s.store.InvalidateRefinerProbeCache(ctx, itemID, paths...)
		if itemID == "" || s.emby == nil || !s.emby.Configured() {
			return
		}
		detail, err := s.emby.GetItemDetail(ctx, itemID)
		if err != nil || detail == nil || strings.TrimSpace(detail.ID) == "" {
			return
		}
		if !strings.EqualFold(detail.Type, "Movie") && !strings.EqualFold(detail.Type, "Episode") {
			return
		}
		cfg, _ := s.GetRefinerConfig(ctx)
		qa := analyzeMediaQuality(*detail, nil)
		storageType := qa.Storage
		fbzNativeActive := s.isFBZServer(ctx) && cfg.FBZNativeTakeover
		if !fbzNativeActive && strings.EqualFold(storageType, StorageCloud115Direct) {
			if qa.IsSTRM {
				storageType = StorageCloud115STRM
			} else if qa.FilePath != "" {
				storageType = StorageLocal
			} else {
				storageType = StorageUnknown
			}
		}
		tmdbStr := ""
		if n := extractTMDBID(detail.ProviderIDs); n > 0 {
			tmdbStr = fmt.Sprintf("%d", n)
		}
		targetTier := resolutionTier(cfg.TargetQuality)
		var refItem RefinerItem
		if strings.EqualFold(detail.Type, "Episode") {
			seasonNum := parseSeasonNumberFromItem(*detail, qa.FilePath)
			seriesID := strings.TrimSpace(detail.SeriesID)
			seriesName := fallbackString(strings.TrimSpace(detail.SeriesName), extractSeriesTitleFromPath(qa.FilePath, detail.Name))
			seriesKey := seriesID
			if seriesKey == "" {
				seriesKey = strings.ToLower(detail.LibraryName + "|" + seriesName)
			}
			seasonID := buildSeasonItemID(seriesID, seriesKey, seasonNum)
			// Also invalidate the whole-season probe cache key!
			_, _ = s.store.InvalidateRefinerProbeCache(ctx, seasonID, qa.FilePath)
			epCount := 1
			totalSize := qa.SizeBytes
			if prev, pErr := s.store.GetRefinerItem(ctx, seasonID); pErr == nil {
				if prev.EpisodeCount > 0 {
					epCount = prev.EpisodeCount
				}
				if prev.SizeBytes > totalSize {
					totalSize = prev.SizeBytes
				}
			}
			if n := parseTMDBIDFromText(qa.FilePath); n > 0 {
				tmdbStr = fmt.Sprintf("%d", n)
			}
			refItem = RefinerItem{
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
				UpgradeCandidate: qa.ResTier < targetTier || qa.Score < cfg.MinScoreThreshold,
				Status:           "indexed",
			}
		} else {
			refItem = RefinerItem{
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
				UpgradeCandidate: qa.ResTier < targetTier || qa.Score < cfg.MinScoreThreshold,
				Status:           "indexed",
			}
		}
		_ = s.store.UpsertRefinerItems(ctx, []RefinerItem{refItem})
		// If the refreshed item already has valid quality metadata, seed the probe cache.
		if !refinerItemIsAnomaly(refItem) {
			_ = s.store.SaveRefinerProbeCache(ctx, RefinerProbeCacheEntry{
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
				ProbeSource: "webhook_detail",
			})
		}
	}
}
