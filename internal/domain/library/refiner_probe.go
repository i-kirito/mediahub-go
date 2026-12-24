package library

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

var (
	strmPickCodeRe = regexp.MustCompile(`(?i)(?:/d/|pick_?code=|pc=)([a-z0-9]{10,32})`)
	tmdbIDInTextRe = regexp.MustCompile(`(?i)tmdbid\s*=\s*(\d+)`)
	yearInTextRe   = regexp.MustCompile(`[\(（]((?:19|20)\d{2})[\)）]`)
	probeMediaExts = map[string]bool{
		".mkv": true, ".mp4": true, ".ts": true, ".m2ts": true,
		".avi": true, ".mov": true, ".wmv": true, ".flv": true,
		".rmvb": true, ".webm": true, ".iso": true, ".mpg": true, ".mpeg": true,
	}
	probeSearchRoots = []string{"/media", "/media/115/115影视", "/volume1/media", "/volume1/media/115/115影视"}
)

type refinerProbeState struct {
	running   bool
	startedAt time.Time
	finishedAt time.Time
	total     int
	processed int
	updated   int
	skipped   int
	failed    int
	lastError string
	lastItem  string
	cancel    context.CancelFunc
}

type refinerProbeItemResult struct {
	Item      RefinerItem `json:"item"`
	Probed    bool        `json:"probed"`
	CacheHit  bool        `json:"cache_hit,omitempty"`
	Source    string      `json:"source"` // "cache" | "115_video" | "115_search" | "emby_detail" | "filename"
	PickCode  string      `json:"pick_code,omitempty"`
	FileID    string      `json:"file_id,omitempty"`
	Message   string      `json:"message,omitempty"`
	RateLimit bool        `json:"rate_limited,omitempty"`
}

// RefinerWebhookEvent carries media-server webhook change signals that
// invalidate cached probe metadata and keep refiner_items in sync.
type RefinerWebhookEvent struct {
	EventType   string
	ItemID      string
	ItemType    string
	LibraryID   string
	LibraryName string
	Path        string
	OldFiles    []string
	IsWash      bool
}

// vdiToResolution maps 115's native video definition index (vdi / definition)
// to standard resolution strings and tiers.
// 115 vdi codes: 1=480p, 2=720p, 3=1080p, 4=1080p(orig), 5=2160p/4K, >=100=original/4K.
func vdiToResolution(vdi int) (string, int) {
	switch {
	case vdi >= 5:
		return "2160p", 4
	case vdi >= 3:
		return "1080p", 3
	case vdi == 2:
		return "720p", 2
	case vdi == 1:
		return "480p", 1
	default:
		return "", 0
	}
}

func extractPickCodeFromSTRMText(raw string) string {
	m := strmPickCodeRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) >= 2 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func (s *Service) readPickCodeFromLocalSTRM(filePath string) string {
	fp := normalizeSlashPath(filePath)
	if fp == "" || !isSTRMPath(fp) {
		return ""
	}
	var candidates []string
	if strings.HasPrefix(fp, "/") {
		candidates = append(candidates, fp)
	} else {
		for _, root := range probeSearchRoots {
			candidates = append(candidates, filepath.Join(root, filepath.FromSlash(fp)))
		}
	}
	for _, cand := range candidates {
		b, err := os.ReadFile(cand)
		if err != nil || len(b) == 0 {
			continue
		}
		if len(b) > 4096 {
			b = b[:4096]
		}
		if pc := extractPickCodeFromSTRMText(string(b)); pc != "" {
			return pc
		}
	}
	return ""
}

func stemFromMediaPath(filePath string) string {
	norm := normalizeSlashPath(filePath)
	base := strings.TrimSpace(path.Base(norm))
	if base == "" || base == "." || base == "/" {
		return ""
	}
	ext := path.Ext(base)
	if ext != "" {
		base = strings.TrimSuffix(base, ext)
	}
	return strings.TrimSpace(base)
}

func isVideoFileEntry(e Cloud115File) bool {
	if e.IsDir {
		return false
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(e.Name)))
	if probeMediaExts[ext] {
		return true
	}
	return e.VideoDefinition > 0 || e.PlayLong > 0
}

func pickBestCloud115FileMatch(item RefinerItem, entries []Cloud115File) *Cloud115File {
	if len(entries) == 0 {
		return nil
	}
	wantStem := strings.ToLower(stemFromMediaPath(item.FilePath))
	wantTitle := strings.ToLower(strings.TrimSpace(item.Title))
	var best *Cloud115File
	bestScore := -1
	for i := range entries {
		e := entries[i]
		if !isVideoFileEntry(e) {
			continue
		}
		candStem := strings.ToLower(stemFromMediaPath(e.Name))
		score := 0
		if wantStem != "" && candStem == wantStem {
			score += 100
		} else if wantStem != "" && (strings.Contains(candStem, wantStem) || strings.Contains(wantStem, candStem)) {
			score += 60
		}
		if wantTitle != "" && strings.Contains(candStem, wantTitle) {
			score += 20
		}
		if e.VideoDefinition > 0 {
			score += 10
		}
		if e.SizeBytes > 0 {
			score += 5
		}
		if score > bestScore {
			bestScore = score
			cp := e
			best = &cp
		}
	}
	if bestScore <= 0 {
		return nil
	}
	return best
}

// probeSingleRefinerItem enriches one RefinerItem, reusing persisted probe cache
// whenever no webhook has invalidated the item.
func (s *Service) probeSingleRefinerItem(ctx context.Context, item RefinerItem, cfg RefinerConfig) (refinerProbeItemResult, error) {
	return s.probeSingleRefinerItemWithOptions(ctx, item, cfg, false)
}

func (s *Service) probeSingleRefinerItemWithOptions(ctx context.Context, item RefinerItem, cfg RefinerConfig, force bool) (refinerProbeItemResult, error) {
	res := refinerProbeItemResult{Item: item}
	targetTier := resolutionTier(cfg.TargetQuality)
	if targetTier == 0 {
		targetTier = 4
	}
	// Check persistent probe cache first (stays valid until a webhook changes this item).
	if !force {
		if cached, ok, _ := s.store.GetRefinerProbeCache(ctx, item.ItemID, item.FilePath); ok && cached != nil {
			changed := mergeProbeCacheIntoItem(&item, *cached, targetTier, cfg.MinScoreThreshold)
			if changed {
				if err := s.store.UpsertRefinerItems(ctx, []RefinerItem{item}); err != nil {
					return res, err
				}
			}
			res.Item = item
			res.Probed = changed
			res.CacheHit = true
			res.Source = "cache"
			res.PickCode = cached.PickCode
			res.FileID = cached.Cloud115FileID
			res.Message = fmt.Sprintf("已命中持久探测缓存（Webhook 未变更 · %s · %d 分）", firstNonEmpty(item.Resolution, "unknown"), item.Score)
			return res, nil
		}
	}
	origScore := item.Score
	origRes := item.Resolution
	origCodec := item.VideoCodec
	origSize := item.SizeBytes
	origBitrate := item.Bitrate
	origHDR := item.HasHDR
	origDoVi := item.HasDoVi
	origFID := item.Cloud115FileID

	// Sanitize legacy rows where an audio codec (e.g. aac/eac3/ac3) was previously stored in video_codec.
	switch strings.ToLower(strings.TrimSpace(item.VideoCodec)) {
	case "aac", "eac3", "ac3", "dts", "flac", "truehd", "mp3", "opus", "pcm":
		if item.AudioCodec == "" {
			item.AudioCodec = strings.ToLower(strings.TrimSpace(item.VideoCodec))
		}
		item.VideoCodec = ""
	}

	// Step 1: Try live FBZ/Emby metadata first (zero 115 QPS cost, instant real MediaStreams).
	if s.emby != nil && s.emby.Configured() {
		if strings.EqualFold(item.MediaType, "Season") && strings.TrimSpace(item.SeriesID) != "" {
			if eps, err := s.emby.ListItems(ctx, EmbyItemQuery{
				SeriesID:     item.SeriesID,
				IncludeTypes: []string{"Episode"},
				Recursive:    true,
				Limit:        30,
			}); err == nil && len(eps) > 0 {
				for _, ep := range eps {
					if item.SeasonNumber > 0 && ep.ParentIndexNumber > 0 && ep.ParentIndexNumber != item.SeasonNumber {
						continue
					}
					qa := analyzeMediaQuality(ep, nil)
					if qa.Resolution != "" && qa.Resolution != "unknown" {
						item.Resolution = qa.Resolution
						item.CurrentQuality = qa.Resolution
						if qa.VideoCodec != "" {
							item.VideoCodec = qa.VideoCodec
						}
						if qa.AudioCodec != "" {
							item.AudioCodec = qa.AudioCodec
						}
						if qa.Bitrate > 0 {
							item.Bitrate = qa.Bitrate
						}
						if qa.HasHDR {
							item.HasHDR = true
						}
						if qa.HasDoVi {
							item.HasDoVi = true
							item.HasHDR = true
						}
						if qa.FilePath != "" {
							item.FilePath = qa.FilePath
							item.DirPath = qa.DirPath
							item.IsSTRM = qa.IsSTRM
						}
						res.Source = "emby_detail"
						break
					}
				}
			}
		} else if strings.TrimSpace(item.ItemID) != "" {
			if detail, err := s.emby.GetItemDetail(ctx, item.ItemID); err == nil && detail != nil {
				qa := analyzeMediaQuality(*detail, nil)
				if qa.Resolution != "" && qa.Resolution != "unknown" {
					item.Resolution = qa.Resolution
					item.CurrentQuality = qa.Resolution
				}
				if qa.VideoCodec != "" {
					item.VideoCodec = qa.VideoCodec
				}
				if qa.AudioCodec != "" {
					item.AudioCodec = qa.AudioCodec
				}
				if qa.SizeBytes > 0 {
					item.SizeBytes = qa.SizeBytes
				}
				if qa.Bitrate > 0 {
					item.Bitrate = qa.Bitrate
				}
				if qa.HasHDR {
					item.HasHDR = true
				}
				if qa.HasDoVi {
					item.HasDoVi = true
					item.HasHDR = true
				}
				if qa.FilePath != "" {
					item.FilePath = qa.FilePath
					item.DirPath = qa.DirPath
					item.IsSTRM = qa.IsSTRM
					st := qa.Storage
					if !(s.isFBZServer(ctx) && cfg.FBZNativeTakeover) && strings.EqualFold(st, StorageCloud115Direct) {
						if qa.IsSTRM {
							st = StorageCloud115STRM
						} else {
							st = StorageLocal
						}
					}
					item.StorageType = st
				}
				if !refinerItemIsAnomaly(item) {
					res.Source = "emby_detail"
				}
			}
		}
	}

	// Step 1b: Recognize Blu-ray ISO / BDMV / explicit filename resolution hints (e.g. 480p / .iso) immediately.
	if refinerItemIsAnomaly(item) {
		beforeRes := item.Resolution
		applyMediaHintsFromText(&item, item.FilePath+" "+item.Title)
		if item.Resolution != beforeRes && !refinerItemIsAnomaly(item) && res.Source == "" {
			res.Source = "filename"
		}
	}

	// Step 2: Native 115 probe when still missing resolution/codec/size/file_id.
	need115 := refinerItemIsAnomaly(item) || item.SizeBytes <= 0 || item.Cloud115FileID == ""
	if need115 && s.cloud115 != nil && s.cloud115.Configured() {
		pickCode := ""
		if item.IsSTRM || isSTRMPath(item.FilePath) {
			pickCode = s.readPickCodeFromLocalSTRM(item.FilePath)
		}
		var matchedFile *Cloud115File

		// Search 115 directly by exact filename stem (primary path for FBZ cloud115 libraries without .strm).
		if pickCode == "" || item.Cloud115FileID == "" || item.SizeBytes <= 0 {
			stem := stemFromMediaPath(item.FilePath)
			if stem == "" {
				stem = strings.TrimSpace(item.Title)
			}
			if stem != "" {
				entries, err := s.cloud115.SearchFiles(ctx, stem, "0")
				if err != nil {
					if isCloud115RiskErr(err) {
						res.RateLimit = true
						res.Message = "触发 115 防风控冷却，请稍后重试"
						return res, err
					}
				} else if m := pickBestCloud115FileMatch(item, entries); m != nil {
					matchedFile = m
					if m.FileID != "" {
						item.Cloud115FileID = m.FileID
						res.FileID = m.FileID
					}
					if m.ParentCID != "" {
						item.Cloud115CID = m.ParentCID
					} else if m.CID != "" {
						item.Cloud115CID = m.CID
					}
					if m.PickCode != "" && pickCode == "" {
						pickCode = m.PickCode
					}
					if m.SizeBytes > 0 && item.SizeBytes <= 0 {
						item.SizeBytes = m.SizeBytes
					}
					if m.PlayLong > 0 && item.SizeBytes > 0 && item.Bitrate <= 0 {
						item.Bitrate = int64(float64(item.SizeBytes*8) / m.PlayLong)
					}
					applyMediaHintsFromText(&item, m.Name)
					if item.Resolution == "" || item.Resolution == "unknown" {
						if rStr, _ := vdiToResolution(m.VideoDefinition); rStr != "" {
							item.Resolution = rStr
							item.CurrentQuality = rStr
						}
					}
					if res.Source == "" {
						res.Source = "115_search"
					}
				}
			}
		}

		// Step 2b: Call native 115 /files/video?pickcode=... for authoritative width/height/duration/vdi.
		if pickCode != "" {
			res.PickCode = pickCode
			if prober, ok := s.cloud115.(Cloud115VideoProber); ok {
				if vinfo, err := prober.GetVideoPlayInfo(ctx, pickCode); err != nil {
					if isCloud115RiskErr(err) {
						res.RateLimit = true
						res.Message = "触发 115 防风控冷却，请稍后重试"
						return res, err
					}
				} else if vinfo != nil {
					if vinfo.FileSize > 0 {
						item.SizeBytes = vinfo.FileSize
					}
					if vinfo.Width > 0 || vinfo.Height > 0 {
						if rStr, _ := detectResolution(vinfo.Width, vinfo.Height, vinfo.FileName); rStr != "" && rStr != "unknown" {
							item.Resolution = rStr
							item.CurrentQuality = rStr
						}
					} else if item.Resolution == "" || item.Resolution == "unknown" {
						if rStr, _ := vdiToResolution(vinfo.VideoDefinition); rStr != "" {
							item.Resolution = rStr
							item.CurrentQuality = rStr
						}
					}
					if vinfo.VideoCodec != "" && item.VideoCodec == "" {
						item.VideoCodec = vinfo.VideoCodec
					}
					if vinfo.HasDoVi {
						item.HasDoVi = true
						item.HasHDR = true
					} else if vinfo.HasHDR {
						item.HasHDR = true
					}
					if vinfo.FileName != "" {
						applyMediaHintsFromText(&item, vinfo.FileName)
					}
					if vinfo.PlayLong > 0 && item.SizeBytes > 0 {
						item.Bitrate = int64(float64(item.SizeBytes*8) / vinfo.PlayLong)
					}
					res.Source = "115_video"
				}
			}
		} else if matchedFile == nil && res.Source == "" {
			// Fallback: extract any resolution/codec hints embedded in path/title.
			applyMediaHintsFromText(&item, item.FilePath+" "+item.Title)
			if item.Resolution != origRes || item.VideoCodec != origCodec {
				res.Source = "filename"
			}
		}
	}

	// Recompute quality score & upgrade_candidate flag.
	tier := resolutionTier(item.Resolution)
	if tier == 0 {
		tier = 1
	}
	item.Score = scoreMediaQuality(tier, item.VideoCodec, item.AudioCodec, item.HasHDR, item.HasDoVi, false, false, item.Bitrate)
	if item.CurrentQuality == "" || item.CurrentQuality == "unknown" {
		item.CurrentQuality = item.Resolution
	}
	item.UpgradeCandidate = tier < targetTier || item.Score < cfg.MinScoreThreshold

	changed := item.Score != origScore ||
		item.Resolution != origRes ||
		item.VideoCodec != origCodec ||
		item.SizeBytes != origSize ||
		item.Bitrate != origBitrate ||
		item.HasHDR != origHDR ||
		item.HasDoVi != origDoVi ||
		item.Cloud115FileID != origFID

	if changed {
		if err := s.store.UpsertRefinerItems(ctx, []RefinerItem{item}); err != nil {
			return res, err
		}
		res.Probed = true
		res.Message = fmt.Sprintf("已通过 %s 补全画质（%s · %d 分）", probeSourceLabel(res.Source), firstNonEmpty(item.Resolution, "unknown"), item.Score)
	} else {
		res.Message = "未获取到更详细的画质信息"
	}
	// Persist probe record in refiner_probe_cache so subsequent probes and rescans
	// reuse it permanently until a media-server webhook notifies a change.
	_ = s.store.SaveRefinerProbeCache(ctx, RefinerProbeCacheEntry{
		ItemID:         item.ItemID,
		FilePath:       item.FilePath,
		Cloud115FileID: item.Cloud115FileID,
		Cloud115CID:    item.Cloud115CID,
		PickCode:       res.PickCode,
		Resolution:     item.Resolution,
		VideoCodec:     item.VideoCodec,
		AudioCodec:     item.AudioCodec,
		Bitrate:        item.Bitrate,
		SizeBytes:      item.SizeBytes,
		HasHDR:         item.HasHDR,
		HasDoVi:        item.HasDoVi,
		Score:          item.Score,
		ProbeSource:    firstNonEmpty(res.Source, "probed"),
	})
	res.Item = item
	return res, nil
}

func applyMediaHintsFromText(item *RefinerItem, text string) {
	if item == nil || strings.TrimSpace(text) == "" {
		return
	}
	lower := strings.ToLower(text)
	if item.Resolution == "" || item.Resolution == "unknown" {
		if r, _ := detectResolution(0, 0, text); r != "" && r != "unknown" {
			item.Resolution = r
			item.CurrentQuality = r
		}
	}
	if item.VideoCodec == "" {
		switch {
		case strings.Contains(lower, "av1"):
			item.VideoCodec = "av1"
		case strings.Contains(lower, "hevc") || strings.Contains(lower, "x265") || strings.Contains(lower, "h265") || strings.Contains(lower, "h.265"):
			item.VideoCodec = "hevc"
		case strings.Contains(lower, "h264") || strings.Contains(lower, "x264") || strings.Contains(lower, "h.264") || strings.Contains(lower, "avc"):
			item.VideoCodec = "h264"
		}
	}
	if !item.HasDoVi && (strings.Contains(lower, "dovi") || strings.Contains(lower, ".dv.") || strings.Contains(lower, "dolby vision") || strings.Contains(lower, "dolby.vision")) {
		item.HasDoVi = true
		item.HasHDR = true
	}
	if !item.HasHDR && strings.Contains(lower, "hdr") {
		item.HasHDR = true
	}
}

func isCloud115RiskErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "risk") || strings.Contains(low, "429") || strings.Contains(low, "风控") || strings.Contains(low, "cooldown") || strings.Contains(low, "rate")
}

func probeSourceLabel(src string) string {
	switch src {
	case "cache":
		return "持久探测缓存"
	case "115_video":
		return "115 原生视频接口"
	case "115_search":
		return "115 原生文件检索"
	case "emby_detail":
		return "FBZ/Emby 媒体库详情"
	case "filename":
		return "文件名解析"
	default:
		return "原生探测"
	}
}

// ---------------- HTTP Handlers for 115 Native Probe ----------------

func (s *Service) handleRefinerProbeItem(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(chi.URLParam(r, "item_id"))
	if !safeGapIDRe.MatchString(itemID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"status": "error", "message": "无效的媒体 ID"})
		return
	}
	item, err := s.store.GetRefinerItem(r.Context(), itemID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	_ = decodeOptionalJSON(r, &body)
	force := body.Force || strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("force")), "true") || r.URL.Query().Get("force") == "1"

	cfg, _ := s.GetRefinerConfig(r.Context())
	out, err := s.probeSingleRefinerItemWithOptions(r.Context(), item, cfg, force)
	if err != nil {
		status := http.StatusBadGateway
		if out.RateLimit {
			status = http.StatusTooManyRequests
		}
		writeJSON(w, status, map[string]any{"status": "error", "message": err.Error(), "data": out})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": out.Message,
		"data": map[string]any{
			"probed":        out.Probed,
			"cache_hit":     out.CacheHit,
			"source":        out.Source,
			"source_label":  probeSourceLabel(out.Source),
			"pick_code":     out.PickCode,
			"file_id":       out.FileID,
			"emby_id":       out.Item.ItemID,
			"resolution":    out.Item.Resolution,
			"video_codec":   out.Item.VideoCodec,
			"video_range":   refinerVideoRangeLabel(out.Item),
			"size_bytes":    out.Item.SizeBytes,
			"bitrate":       out.Item.Bitrate,
			"quality_score": out.Item.Score,
			"is_anomaly":    refinerItemIsAnomaly(out.Item),
		},
	})
}

func (s *Service) handleRefinerProbeStatus(w http.ResponseWriter, r *http.Request) {
	s.refinerProbeMu.Lock()
	st := s.refinerProbe
	s.refinerProbeMu.Unlock()

	elapsed := 0
	if !st.startedAt.IsZero() {
		end := s.nowFn()
		if !st.running && !st.finishedAt.IsZero() {
			end = st.finishedAt
		}
		if secs := int(end.Sub(st.startedAt).Seconds()); secs > 0 {
			elapsed = secs
		}
	}
	progress := 0
	if st.total > 0 {
		progress = st.processed * 100 / st.total
		if progress > 100 {
			progress = 100
		}
	} else if !st.running && st.processed > 0 {
		progress = 100
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"data": map[string]any{
			"is_probing":      st.running,
			"progress":        progress,
			"total":           st.total,
			"processed":       st.processed,
			"updated":         st.updated,
			"skipped":         st.skipped,
			"failed":          st.failed,
			"elapsed_seconds": elapsed,
			"last_item":       st.lastItem,
			"last_error":      st.lastError,
			"cached_count":    s.store.CountRefinerProbeCache(r.Context()),
			"cloud115_ready":  s.cloud115 != nil && s.cloud115.Configured(),
		},
	})
}

func (s *Service) handleRefinerProbeStop(w http.ResponseWriter, r *http.Request) {
	s.refinerProbeMu.Lock()
	cancel := s.refinerProbe.cancel
	running := s.refinerProbe.running
	s.refinerProbeMu.Unlock()
	if running && cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已发送停止 115 原生探测信号",
	})
}

func (s *Service) handleRefinerProbeStart(w http.ResponseWriter, r *http.Request) {
	if (s.cloud115 == nil || !s.cloud115.Configured()) && (s.emby == nil || !s.emby.Configured()) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "115 网盘与媒体服务器均未配置，无法执行原生探测",
		})
		return
	}

	var body struct {
		Limit int  `json:"limit"`
		Force bool `json:"force"`
	}
	_ = decodeOptionalJSON(r, &body)
	limit := body.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}

	s.refinerProbeMu.Lock()
	if s.refinerProbe.running {
		s.refinerProbeMu.Unlock()
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"status":  "error",
			"message": "115 原生探测正在进行中，请等待当前批次完成",
		})
		return
	}
	// Mark running before releasing the mutex so concurrent start requests are
	// rejected while status/stop endpoints never block on Emby/SQLite I/O.
	s.refinerProbe = refinerProbeState{
		running:   true,
		startedAt: s.nowFn().UTC(),
	}
	s.refinerProbeMu.Unlock()

	resetProbeState := func() {
		s.refinerProbeMu.Lock()
		s.refinerProbe.running = false
		s.refinerProbe.finishedAt = s.nowFn().UTC()
		s.refinerProbe.cancel = nil
		s.refinerProbeMu.Unlock()
	}

	cfg, _ := s.GetRefinerConfig(r.Context())
	excludedTokens := s.resolveExcludedLibraryTokens(r.Context(), cfg.ExcludedLibraries)
	var cacheByID map[string]RefinerProbeCacheEntry
	var cacheByPath map[string]RefinerProbeCacheEntry
	if !body.Force {
		cacheByID, cacheByPath, _ = s.store.LoadRefinerProbeCacheMap(r.Context())
	}
	// Collect up to `limit` uncached anomaly items (skipping entries whose probe
	// cache is still valid because no webhook has modified them).
	items := make([]RefinerItem, 0, limit)
	const pageChunk = 250
	for offset := 0; len(items) < limit && offset < 25000; offset += pageChunk {
		pageItems, _, err := s.store.ListRefinerScanItems(r.Context(), RefinerScanQuery{
			Anomaly:           "yes",
			Limit:             pageChunk,
			Offset:            offset,
			ExcludedLibraries: excludedTokens,
		})
		if err != nil {
			resetProbeState()
			writeDomainError(w, err)
			return
		}
		if len(pageItems) == 0 {
			break
		}
		for _, it := range pageItems {
			if !body.Force {
				if _, ok := cacheByID[strings.TrimSpace(it.ItemID)]; ok {
					continue
				}
				if pk := normalizeProbePathKey(it.FilePath); pk != "" {
					if _, ok := cacheByPath[pk]; ok {
						continue
					}
				}
			}
			items = append(items, it)
			if len(items) >= limit {
				break
			}
		}
		if len(pageItems) < pageChunk {
			break
		}
	}
	if len(items) == 0 {
		resetProbeState()
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "所有异常条目均已命中持久探测缓存（等待 Webhook 变更后再重新探测）",
			"data":    map[string]any{"is_probing": false, "total": 0},
		})
		return
	}

	probeCtx, cancel := context.WithTimeout(s.autoRescanBaseContext(), 20*time.Minute)
	s.refinerProbeMu.Lock()
	s.refinerProbe.total = len(items)
	s.refinerProbe.cancel = cancel
	s.refinerProbeMu.Unlock()

	go func(batch []RefinerItem, batchCfg RefinerConfig, forceBatch bool) {
		defer cancel()
		delay := 450 * time.Millisecond
	probeLoop:
		for idx, it := range batch {
			if probeCtx.Err() != nil {
				break
			}
			s.refinerProbeMu.Lock()
			s.refinerProbe.lastItem = it.Title
			s.refinerProbeMu.Unlock()

			out, pErr := s.probeSingleRefinerItemWithOptions(probeCtx, it, batchCfg, forceBatch)
			s.refinerProbeMu.Lock()
			s.refinerProbe.processed = idx + 1
			if pErr != nil {
				s.refinerProbe.failed++
				s.refinerProbe.lastError = pErr.Error()
				if out.RateLimit {
					s.refinerProbe.lastError = "触发 115 防风控，自动暂停本批探测: " + pErr.Error()
					s.refinerProbeMu.Unlock()
					break
				}
			} else if out.Probed {
				s.refinerProbe.updated++
			} else {
				s.refinerProbe.skipped++
			}
			s.refinerProbeMu.Unlock()

			// Gentle pacing between 115 native probes to avoid rate limits.
			if idx+1 < len(batch) && (out.Source == "115_video" || out.Source == "115_search") {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-probeCtx.Done():
					timer.Stop()
					break probeLoop
				}
			}
		}
		resetProbeState()
	}(items, cfg, body.Force)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": fmt.Sprintf("已启动 115 原生探测（本批 %d 条）", len(items)),
		"data": map[string]any{
			"is_probing": true,
			"total":      len(items),
		},
	})
}

func parseTMDBIDFromText(raw string) int {
	if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
		return n
	}
	if m := tmdbIDInTextRe.FindStringSubmatch(raw); len(m) >= 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func parseYearFromText(raw string) string {
	if m := yearInTextRe.FindStringSubmatch(raw); len(m) >= 2 {
		return m[1]
	}
	return ""
}

func parseRefinerTransferBody(r *http.Request) (map[string]any, error) {
	var body map[string]any
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if body == nil {
		body = map[string]any{}
	}
	return body, nil
}
