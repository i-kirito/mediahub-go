package upload115

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	videoExtensions = map[string]struct{}{
		".mkv":  {},
		".mp4":  {},
		".ts":   {},
		".m2ts": {},
		".iso":  {},
		".avi":  {},
		".mov":  {},
		".rmvb": {},
		".flv":  {},
		".wmv":  {},
	}
	subtitleExtensions = map[string]struct{}{
		".srt": {},
		".ass": {},
		".ssa": {},
		".sup": {},
		".vtt": {},
		".sub": {},
		".idx": {},
	}
	bdmvStructExtensions = map[string]struct{}{
		".bdmv": {},
		".clpi": {},
		".mpls": {},
	}
	incompleteExtensions = map[string]struct{}{
		".!qb":        {},
		".parts":      {},
		".tmp":        {},
		".part":       {},
		".crdownload": {},
	}

	reTVSeasonEpisode = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])S\d{1,2}\s*E\d{1,3}(?:[\s._\-\]\)]|$)`)
	reTVSeasonOnly    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:Season\s*\d{1,2}|S\d{1,2}\s*(?:Complete|Pack|合集)?)(?:[\s._\-\]\)]|$)`)
	reTVChinese       = regexp.MustCompile(`第\s*\d{1,3}\s*[季集话話期]|全\s*\d{1,3}\s*[集话話]`)
	reTVEpisodeToken  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:EP?\d{2,3}|E\d{1,2}-E?\d{1,2})(?:[\s._\-\]\)]|$)`)
	reSampleToken     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(/\\])(?:sample|trailer|preview|rarbg\.com)(?:[\s._\-\]\)/\\]|$)`)
	reNonAlnumNorm    = regexp.MustCompile(`[^\p{L}\p{N}]+`)
)

// ScannedFile represents one vetted uploadable file inside a job root.
type ScannedFile struct {
	RelPath   string // slash-separated relative path under job root
	LocalPath string // absolute local path
	FileName  string
	SizeBytes int64
	IsVideo   bool
}

// ScanLocalCandidate scans a local file or directory under watchDir, rejecting incomplete downloads
// and returning vetted uploadable files while preserving BDMV directory structures.
func ScanLocalCandidate(watchDir, targetPath string) (files []ScannedFile, totalBytes int64, incomplete bool, isBDMV bool, err error) {
	realTarget, _, err := ValidatePathInsideWatchDir(watchDir, targetPath)
	if err != nil {
		return nil, 0, false, false, err
	}

	info, err := os.Stat(realTarget)
	if err != nil {
		return nil, 0, false, false, err
	}

	if !info.IsDir() {
		if hasIncompleteMarker(realTarget) || hasIncompleteCompanion(realTarget) {
			return nil, 0, true, false, nil
		}
		if !isUploadableFile(realTarget, info.Name(), info.Size(), false) {
			return nil, 0, false, false, nil
		}
		f := ScannedFile{
			RelPath:   filepath.Base(realTarget),
			LocalPath: realTarget,
			FileName:  filepath.Base(realTarget),
			SizeBytes: info.Size(),
			IsVideo:   isVideoExt(filepath.Ext(realTarget)),
		}
		return []ScannedFile{f}, f.SizeBytes, false, false, nil
	}

	// Detect BDMV disc directory (e.g. <release>/BDMV/index.bdmv or <release>/.../BDMV/index.bdmv).
	bdmvDetected := false
	_ = filepath.WalkDir(realTarget, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() && strings.EqualFold(d.Name(), "BDMV") {
			if _, sErr := os.Stat(filepath.Join(p, "index.bdmv")); sErr == nil {
				bdmvDetected = true
			}
			if _, sErr := os.Stat(filepath.Join(p, "STREAM")); sErr == nil {
				bdmvDetected = true
			}
		}
		return nil
	})

	err = filepath.WalkDir(realTarget, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			// Ensure symlinks never escape watchDir.
			if _, _, vErr := ValidatePathInsideWatchDir(watchDir, p); vErr != nil {
				return vErr
			}
		}
		if d.IsDir() {
			if !bdmvDetected && isJunkDirName(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if hasIncompleteMarker(p) {
			incomplete = true
			return nil
		}
		fi, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		if !isUploadableFile(p, d.Name(), fi.Size(), bdmvDetected) {
			return nil
		}
		rel, rErr := filepath.Rel(realTarget, p)
		if rErr != nil {
			return rErr
		}
		relSlash := filepath.ToSlash(rel)
		sf := ScannedFile{
			RelPath:   relSlash,
			LocalPath: p,
			FileName:  d.Name(),
			SizeBytes: fi.Size(),
			IsVideo:   isVideoExt(filepath.Ext(d.Name())),
		}
		files = append(files, sf)
		totalBytes += sf.SizeBytes
		return nil
	})
	if err != nil {
		return nil, 0, false, bdmvDetected, err
	}
	if incomplete {
		return nil, 0, true, bdmvDetected, nil
	}

	sort.Slice(files, func(i, j int) bool {
		return files[i].RelPath < files[j].RelPath
	})
	return files, totalBytes, false, bdmvDetected, nil
}

func isVideoExt(ext string) bool {
	_, ok := videoExtensions[strings.ToLower(strings.TrimSpace(ext))]
	return ok
}

func isSubtitleExt(ext string) bool {
	_, ok := subtitleExtensions[strings.ToLower(strings.TrimSpace(ext))]
	return ok
}

func isBDMVStructExt(ext string) bool {
	_, ok := bdmvStructExtensions[strings.ToLower(strings.TrimSpace(ext))]
	return ok
}

func hasIncompleteMarker(path string) bool {
	lower := strings.ToLower(filepath.Base(path))
	for ext := range incompleteExtensions {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func hasIncompleteCompanion(path string) bool {
	for _, suffix := range []string{".!qB", ".!qb", ".parts", ".tmp", ".part"} {
		if _, err := os.Stat(path + suffix); err == nil {
			return true
		}
	}
	return false
}

func isJunkDirName(name string) bool {
	l := strings.ToLower(strings.TrimSpace(name))
	switch l {
	case "sample", "samples", "extras", "featurettes", "trailer", "trailers", "@eadir", "#recycle", ".trashes":
		return true
	}
	return false
}

func isUploadableFile(fullPath, name string, sizeBytes int64, isBDMV bool) bool {
	if sizeBytes <= 0 {
		return false
	}
	lowerName := strings.ToLower(strings.TrimSpace(name))
	if lowerName == "" || strings.HasPrefix(lowerName, ".") || lowerName == "thumbs.db" || lowerName == "desktop.ini" {
		return false
	}
	if hasIncompleteMarker(fullPath) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(lowerName))

	// Preserve BDMV structural metadata files inside BDMV/CERTIFICATE so disc structure remains valid.
	if isBDMV {
		slash := strings.ToUpper(filepath.ToSlash(fullPath))
		if strings.Contains(slash, "/BDMV/") || strings.Contains(slash, "/CERTIFICATE/") {
			if isVideoExt(ext) || isBDMVStructExt(ext) || strings.HasSuffix(lowerName, ".cer") || strings.HasSuffix(lowerName, ".crt") {
				return true
			}
		}
	}

	if isSubtitleExt(ext) {
		return true
	}
	if !isVideoExt(ext) {
		return false
	}

	// Filter sample / trailer clips (never filter BDMV STREAM .m2ts files).
	if !isBDMV && reSampleToken.MatchString(name) && sizeBytes < 150*1024*1024 {
		return false
	}
	return true
}

// ClassifyMediaType determines "tv" vs "movie" for an upload candidate.
// Priority:
// 1. Database lookup by info_hash (case-insensitive) or normalized title in
//    pt_dispatch_history (+ content_subscriptions), pt_custom_rss_history, and download_task_links.
// 2. Fallback to filename/directory regex and multi-episode video count heuristic.
func ClassifyMediaType(ctx context.Context, reader *sql.DB, infoHash, title string, files []ScannedFile, isBDMV bool) string {
	if reader != nil {
		if mt := lookupMediaTypeFromDB(ctx, reader, infoHash, title); mt == "tv" || mt == "movie" {
			return mt
		}
	}
	return classifyMediaTypeByHeuristics(title, files, isBDMV)
}

func lookupMediaTypeFromDB(ctx context.Context, reader *sql.DB, infoHash, title string) string {
	hash := strings.ToLower(strings.TrimSpace(infoHash))
	normTitle := normalizeTitleForMatch(title)

	// 1. pt_dispatch_history -> content_subscriptions (or season/episode columns).
	if hash != "" {
		var subMediaType string
		var season, episode int
		err := reader.QueryRowContext(ctx, `
			SELECT COALESCE(cs.media_type, ''), COALESCE(h.season, 0), COALESCE(h.episode, 0)
			FROM pt_dispatch_history h
			LEFT JOIN content_subscriptions cs ON cs.id = h.subscription_id
			WHERE LOWER(h.info_hash) = ?
			ORDER BY h.id DESC
			LIMIT 1
		`, hash).Scan(&subMediaType, &season, &episode)
		if err == nil {
			if mt := normalizeMediaTypeValue(subMediaType); mt != "" {
				return mt
			}
			if season > 0 || episode > 0 {
				return "tv"
			}
		}
	}

	// 2. download_task_links by task_id (hash) or title.
	if hash != "" {
		var season int
		var linkTitle string
		err := reader.QueryRowContext(ctx, `
			SELECT COALESCE(season, 0), COALESCE(title, '')
			FROM download_task_links
			WHERE LOWER(task_id) = ?
			ORDER BY id DESC
			LIMIT 1
		`, hash).Scan(&season, &linkTitle)
		if err == nil {
			if season > 0 {
				return "tv"
			}
			if mt := matchMediaTypeInCustomRSSOrSub(ctx, reader, linkTitle); mt != "" {
				return mt
			}
		}
	}

	// 3. Title match in pt_dispatch_history, pt_custom_rss_history, and download_task_links.
	if normTitle != "" {
		if mt := lookupByNormalizedTitle(ctx, reader, title, normTitle); mt != "" {
			return mt
		}
	}

	return ""
}

func lookupByNormalizedTitle(ctx context.Context, reader *sql.DB, rawTitle, normTitle string) string {
	// Exact or recent match in pt_dispatch_history
	rows, err := reader.QueryContext(ctx, `
		SELECT COALESCE(h.torrent_title, ''), COALESCE(cs.media_type, ''), COALESCE(h.season, 0), COALESCE(h.episode, 0)
		FROM pt_dispatch_history h
		LEFT JOIN content_subscriptions cs ON cs.id = h.subscription_id
		WHERE h.torrent_title <> ''
		ORDER BY h.id DESC
		LIMIT 200
	`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var tt, mt string
			var season, episode int
			if scanErr := rows.Scan(&tt, &mt, &season, &episode); scanErr == nil {
				if titlesEquivalent(tt, rawTitle, normTitle) {
					if normMT := normalizeMediaTypeValue(mt); normMT != "" {
						return normMT
					}
					if season > 0 || episode > 0 {
						return "tv"
					}
				}
			}
		}
	}

	// Match in pt_custom_rss_history
	rssRows, err := reader.QueryContext(ctx, `
		SELECT COALESCE(torrent_title, ''), COALESCE(title, ''), COALESCE(media_type, ''), COALESCE(season, 0)
		FROM pt_custom_rss_history
		ORDER BY id DESC
		LIMIT 200
	`)
	if err == nil {
		defer rssRows.Close()
		for rssRows.Next() {
			var tt, t, mt string
			var season int
			if scanErr := rssRows.Scan(&tt, &t, &mt, &season); scanErr == nil {
				if titlesEquivalent(tt, rawTitle, normTitle) || titlesEquivalent(t, rawTitle, normTitle) {
					if normMT := normalizeMediaTypeValue(mt); normMT != "" {
						return normMT
					}
					if season > 0 {
						return "tv"
					}
				}
			}
		}
	}

	// Match in download_task_links
	dlRows, err := reader.QueryContext(ctx, `
		SELECT COALESCE(title, ''), COALESCE(season, 0)
		FROM download_task_links
		WHERE title <> ''
		ORDER BY id DESC
		LIMIT 200
	`)
	if err == nil {
		defer dlRows.Close()
		for dlRows.Next() {
			var t string
			var season int
			if scanErr := dlRows.Scan(&t, &season); scanErr == nil {
				if titlesEquivalent(t, rawTitle, normTitle) {
					if season > 0 {
						return "tv"
					}
				}
			}
		}
	}
	return ""
}

func matchMediaTypeInCustomRSSOrSub(ctx context.Context, reader *sql.DB, title string) string {
	norm := normalizeTitleForMatch(title)
	if norm == "" {
		return ""
	}
	var mt string
	var season int
	err := reader.QueryRowContext(ctx, `
		SELECT COALESCE(media_type, ''), COALESCE(season, 0)
		FROM pt_custom_rss_history
		WHERE LOWER(title) = LOWER(?) OR LOWER(torrent_title) = LOWER(?)
		ORDER BY id DESC
		LIMIT 1
	`, strings.TrimSpace(title), strings.TrimSpace(title)).Scan(&mt, &season)
	if err == nil {
		if n := normalizeMediaTypeValue(mt); n != "" {
			return n
		}
		if season > 0 {
			return "tv"
		}
	}
	return ""
}

func classifyMediaTypeByHeuristics(title string, files []ScannedFile, isBDMV bool) string {
	if matchesTVPattern(title) {
		return "tv"
	}
	videoCount := 0
	for _, f := range files {
		if matchesTVPattern(f.RelPath) || matchesTVPattern(f.FileName) {
			return "tv"
		}
		if f.IsVideo {
			videoCount++
		}
	}
	// Multiple non-BDMV video files in a release folder almost always indicates a TV season pack.
	if !isBDMV && videoCount >= 2 {
		return "tv"
	}
	return "movie"
}

func matchesTVPattern(name string) bool {
	s := strings.TrimSpace(name)
	if s == "" {
		return false
	}
	return reTVSeasonEpisode.MatchString(s) ||
		reTVSeasonOnly.MatchString(s) ||
		reTVChinese.MatchString(s) ||
		reTVEpisodeToken.MatchString(s)
}

func normalizeMediaTypeValue(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "tv", "series", "show", "drama", "anime", "电视剧", "剧集":
		return "tv"
	case "movie", "film", "电影":
		return "movie"
	default:
		return ""
	}
}

func normalizeTitleForMatch(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// Strip video extension if present.
	ext := strings.ToLower(filepath.Ext(s))
	if isVideoExt(ext) {
		s = strings.TrimSuffix(s, filepath.Ext(s))
	}
	s = strings.ToLower(s)
	s = reNonAlnumNorm.ReplaceAllString(s, "")
	return s
}

func titlesEquivalent(candidate, rawTarget, normTarget string) bool {
	if strings.TrimSpace(candidate) == "" || normTarget == "" {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(candidate), strings.TrimSpace(rawTarget)) {
		return true
	}
	return normalizeTitleForMatch(candidate) == normTarget
}
