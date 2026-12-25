package sysops

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
)

const defaultLowQualityMaxScore = 75

type insightSnapshot struct {
	Source         string
	Items          []InsightItemSummary
	VideoCodecs    []InsightBucket
	AudioCodecs    []InsightBucket
	Resolutions    []InsightBucket
	BitrateBuckets []InsightBucket
	TotalItems     int
	TotalSizeBytes int64
	AverageScore   float64
	HDRCount       int
	DoViCount      int
	LowQuality     []InsightItemSummary
	UpgradeCount   int
	GeneratedAtUTC string
}

// InvalidateInsightCache clears cached quality insight aggregations.
func (s *Service) InvalidateInsightCache() {
	if s != nil && s.insightCache != nil {
		s.insightCache.InvalidateAll()
	}
}

func (s *Service) loadInsightSnapshot(ctx context.Context, mediaType, libraryName string, forceRefresh bool) (insightSnapshot, bool, error) {
	key := fmt.Sprintf("insight|%s|%s", strings.ToLower(strings.TrimSpace(mediaType)), strings.ToLower(strings.TrimSpace(libraryName)))
	raw, hit, err := s.insightCache.GetOrLoad(ctx, key, forceRefresh, func(loadCtx context.Context) (any, error) {
		return s.buildInsightSnapshot(loadCtx, mediaType, libraryName)
	})
	if err != nil {
		return insightSnapshot{}, false, err
	}
	return raw.(insightSnapshot), hit, nil
}

func (s *Service) buildInsightSnapshot(ctx context.Context, mediaType, libraryName string) (insightSnapshot, error) {
	nowStr := formatTimeUTC(s.nowFn().UTC())
	source := "refiner_items"

	rows, err := s.store.LoadRefinerItems(ctx, mediaType, libraryName)
	if err != nil {
		return insightSnapshot{}, err
	}

	items := make([]InsightItemSummary, 0, len(rows))
	upgradeCount := 0
	for _, r := range rows {
		if r.UpgradeCandidate {
			upgradeCount++
		}
		items = append(items, InsightItemSummary{
			ItemID:      r.ItemID,
			Title:       r.Title,
			MediaType:   r.MediaType,
			LibraryName: r.LibraryName,
			Resolution:  normalizeResolutionLabel(r.Resolution),
			VideoCodec:  normalizeCodecLabel(r.VideoCodec),
			AudioCodec:  normalizeCodecLabel(r.AudioCodec),
			Bitrate:     r.Bitrate,
			SizeBytes:   r.SizeBytes,
			HasHDR:      r.HasHDR,
			HasDoVi:     r.HasDoVi,
			Score:       r.Score,
		})
	}

	if len(items) == 0 && s.emby != nil && s.emby.Configured() {
		hasIndexed, hErr := s.store.HasRefinerItems(ctx)
		if hErr != nil {
			return insightSnapshot{}, hErr
		}
		if !hasIndexed {
			ignoredIDs, igErr := s.store.LoadIgnoredItemIDs(ctx)
			if igErr != nil {
				return insightSnapshot{}, igErr
			}
			embyItems, eErr := s.emby.ListMediaItems(ctx, 2000)
			if eErr != nil {
				// Emby unreachable: degrade to the (possibly empty) refiner_items
				// snapshot instead of failing the whole insight page with a 500.
				// The frontend renders zeros/empty states; a forced refresh
				// re-attempts the Emby build once the upstream recovers.
				embyItems = nil
			} else {
				source = "emby"
			}
			mtFilter := strings.ToLower(strings.TrimSpace(mediaType))
			lnFilter := strings.ToLower(strings.TrimSpace(libraryName))
			for _, ei := range embyItems {
				if _, ignored := ignoredIDs[strings.TrimSpace(ei.ID)]; ignored {
					continue
				}
				if mtFilter != "" && strings.ToLower(ei.Type) != mtFilter {
					continue
				}
				if lnFilter != "" && strings.ToLower(ei.LibraryName) != lnFilter {
					continue
				}
				parsed := summarizeEmbyMediaItem(ei)
				if parsed.Score < defaultLowQualityMaxScore {
					upgradeCount++
				}
				items = append(items, parsed)
			}
		}
	}

	total := len(items)
	var totalBytes int64
	var scoreSum int64
	var hdrCount, doviCount int

	vCodecCounts := make(map[string]int)
	vCodecBytes := make(map[string]int64)
	aCodecCounts := make(map[string]int)
	resCounts := make(map[string]int)
	resBytes := make(map[string]int64)
	bitrateCounts := make(map[string]int)
	lowQuality := make([]InsightItemSummary, 0)

	for _, it := range items {
		totalBytes += it.SizeBytes
		scoreSum += int64(it.Score)
		if it.HasHDR {
			hdrCount++
		}
		if it.HasDoVi {
			doviCount++
		}
		vCodecCounts[it.VideoCodec]++
		vCodecBytes[it.VideoCodec] += it.SizeBytes
		aCodecCounts[it.AudioCodec]++
		resCounts[it.Resolution]++
		resBytes[it.Resolution] += it.SizeBytes
		bitrateCounts[classifyBitrateBucket(it.Bitrate)]++

		if reason := lowQualityReason(it, defaultLowQualityMaxScore); reason != "" {
			cp := it
			cp.Reason = reason
			lowQuality = append(lowQuality, cp)
		}
	}

	sort.Slice(lowQuality, func(i, j int) bool {
		if lowQuality[i].Score != lowQuality[j].Score {
			return lowQuality[i].Score < lowQuality[j].Score
		}
		return lowQuality[i].ItemID < lowQuality[j].ItemID
	})

	avgScore := 0.0
	if total > 0 {
		avgScore = math.Round((float64(scoreSum)/float64(total))*100) / 100
	}

	return insightSnapshot{
		Source:         source,
		Items:          items,
		VideoCodecs:    buildInsightBuckets(vCodecCounts, vCodecBytes, total),
		AudioCodecs:    buildInsightBuckets(aCodecCounts, nil, total),
		Resolutions:    buildInsightBuckets(resCounts, resBytes, total),
		BitrateBuckets: buildOrderedBitrateBuckets(bitrateCounts, total),
		TotalItems:     total,
		TotalSizeBytes: totalBytes,
		AverageScore:   avgScore,
		HDRCount:       hdrCount,
		DoViCount:      doviCount,
		LowQuality:     lowQuality,
		UpgradeCount:   upgradeCount,
		GeneratedAtUTC: nowStr,
	}, nil
}

// GetInsightSummary returns overall quality insight metrics using singleflight TTL caching.
func (s *Service) GetInsightSummary(ctx context.Context, mediaType, libraryName string, refresh bool) (InsightSummaryResponse, error) {
	snap, hit, err := s.loadInsightSnapshot(ctx, mediaType, libraryName, refresh)
	if err != nil {
		return InsightSummaryResponse{}, err
	}
	return InsightSummaryResponse{
		Status:                "success",
		Source:                snap.Source,
		Cached:                hit,
		TotalItems:            snap.TotalItems,
		TotalSizeBytes:        snap.TotalSizeBytes,
		AverageScore:          snap.AverageScore,
		HDRCount:              snap.HDRCount,
		DoViCount:             snap.DoViCount,
		LowQualityCount:       len(snap.LowQuality),
		UpgradeCandidateCount: snap.UpgradeCount,
		BitrateBuckets:        snap.BitrateBuckets,
		TopCodecs:             snap.VideoCodecs,
		Resolutions:           snap.Resolutions,
		GeneratedAtUTC:        snap.GeneratedAtUTC,
	}, nil
}

// GetInsightCodecs returns video & audio codec distributions.
func (s *Service) GetInsightCodecs(ctx context.Context, mediaType, libraryName string, refresh bool) (InsightDistributionResponse, error) {
	snap, hit, err := s.loadInsightSnapshot(ctx, mediaType, libraryName, refresh)
	if err != nil {
		return InsightDistributionResponse{}, err
	}
	return InsightDistributionResponse{
		Status:         "success",
		Source:         snap.Source,
		Cached:         hit,
		TotalItems:     snap.TotalItems,
		Buckets:        snap.VideoCodecs,
		AudioBuckets:   snap.AudioCodecs,
		GeneratedAtUTC: snap.GeneratedAtUTC,
	}, nil
}

// GetInsightResolutions returns resolution & HDR/DoVi distributions.
func (s *Service) GetInsightResolutions(ctx context.Context, mediaType, libraryName string, refresh bool) (InsightDistributionResponse, error) {
	snap, hit, err := s.loadInsightSnapshot(ctx, mediaType, libraryName, refresh)
	if err != nil {
		return InsightDistributionResponse{}, err
	}
	return InsightDistributionResponse{
		Status:         "success",
		Source:         snap.Source,
		Cached:         hit,
		TotalItems:     snap.TotalItems,
		Buckets:        snap.Resolutions,
		HDRCount:       snap.HDRCount,
		DoViCount:      snap.DoViCount,
		GeneratedAtUTC: snap.GeneratedAtUTC,
	}, nil
}

// GetInsightLowQuality returns paginated low-quality items below maxScore (or low resolution).
func (s *Service) GetInsightLowQuality(ctx context.Context, f InsightLowQualityFilter) (InsightLowQualityResponse, error) {
	snap, hit, err := s.loadInsightSnapshot(ctx, f.MediaType, f.LibraryName, f.Refresh)
	if err != nil {
		return InsightLowQualityResponse{}, err
	}
	maxScore := f.MaxScore
	if maxScore <= 0 {
		maxScore = defaultLowQualityMaxScore
	}
	limit, offset := normalizeLimitOffset(f.Limit, f.Offset)

	filtered := make([]InsightItemSummary, 0)
	for _, it := range snap.Items {
		if reason := lowQualityReason(it, maxScore); reason != "" {
			cp := it
			cp.Reason = reason
			filtered = append(filtered, cp)
		}
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].Score != filtered[j].Score {
			return filtered[i].Score < filtered[j].Score
		}
		return filtered[i].ItemID < filtered[j].ItemID
	})

	total := len(filtered)
	var page []InsightItemSummary
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		page = filtered[offset:end]
	} else {
		page = []InsightItemSummary{}
	}

	return InsightLowQualityResponse{
		Status:         "success",
		Source:         snap.Source,
		Cached:         hit,
		MaxScore:       maxScore,
		Items:          page,
		Total:          total,
		Limit:          limit,
		Offset:         offset,
		GeneratedAtUTC: snap.GeneratedAtUTC,
	}, nil
}

func summarizeEmbyMediaItem(ei EmbyMediaItem) InsightItemSummary {
	var vCodec, aCodec string
	var width, height int
	var bitrate = ei.Bitrate
	var hasHDR, hasDoVi bool

	for _, st := range ei.Streams {
		switch strings.ToLower(strings.TrimSpace(st.Type)) {
		case "video":
			if vCodec == "" {
				vCodec = st.Codec
			}
			if st.Width > width {
				width = st.Width
			}
			if st.Height > height {
				height = st.Height
			}
			if bitrate == 0 && st.BitRate > 0 {
				bitrate = st.BitRate
			}
			vr := strings.ToLower(st.VideoRange + " " + st.DisplayTitle)
			if strings.Contains(vr, "dovi") || strings.Contains(vr, "dolby vision") {
				hasDoVi = true
				hasHDR = true
			} else if strings.Contains(vr, "hdr") {
				hasHDR = true
			}
		case "audio":
			if aCodec == "" {
				aCodec = st.Codec
			}
		}
	}

	res, tier := inferResolution(width, height, ei.Path+" "+ei.Name)
	vNorm := normalizeCodecLabel(vCodec)
	aNorm := normalizeCodecLabel(aCodec)
	score := tier * 25
	switch vNorm {
	case "av1", "hevc":
		score += 15
	case "h264":
		score += 8
	}
	if hasHDR {
		score += 5
	}
	if hasDoVi {
		score += 5
	}
	if bitrate >= 10_000_000 {
		score += 5
	}

	return InsightItemSummary{
		ItemID:      ei.ID,
		Title:       ei.Name,
		MediaType:   ei.Type,
		LibraryName: ei.LibraryName,
		Resolution:  res,
		VideoCodec:  vNorm,
		AudioCodec:  aNorm,
		Bitrate:     bitrate,
		SizeBytes:   ei.SizeBytes,
		HasHDR:      hasHDR,
		HasDoVi:     hasDoVi,
		Score:       score,
	}
}

func inferResolution(width, height int, hint string) (string, int) {
	if width >= 3800 || height >= 2100 {
		return "2160p", 4
	}
	if width >= 1900 || height >= 1000 {
		return "1080p", 3
	}
	if width >= 1200 || height >= 700 {
		return "720p", 2
	}
	lower := strings.ToLower(hint)
	switch {
	case strings.Contains(lower, "2160p") || strings.Contains(lower, "4k") || strings.Contains(lower, "uhd"):
		return "2160p", 4
	case strings.Contains(lower, "1080p") || strings.Contains(lower, "fhd"):
		return "1080p", 3
	case strings.Contains(lower, "720p"):
		return "720p", 2
	case width > 0 || height > 0:
		return "480p", 1
	default:
		return "unknown", 1
	}
}

func normalizeResolutionLabel(raw string) string {
	r := strings.ToLower(strings.TrimSpace(raw))
	switch r {
	case "2160p", "4k", "uhd":
		return "2160p"
	case "1080p", "1080i", "fhd":
		return "1080p"
	case "720p", "hd":
		return "720p"
	case "480p", "sd":
		return "480p"
	case "":
		return "unknown"
	default:
		return r
	}
}

func normalizeCodecLabel(raw string) string {
	c := strings.ToLower(strings.TrimSpace(raw))
	switch c {
	case "h265", "x265", "hevc":
		return "hevc"
	case "h264", "x264", "avc":
		return "h264"
	case "":
		return "unknown"
	default:
		return c
	}
}

func classifyBitrateBucket(bps int64) string {
	switch {
	case bps <= 0:
		return "unknown"
	case bps < 2_000_000:
		return "<2Mbps"
	case bps < 5_000_000:
		return "2-5Mbps"
	case bps < 15_000_000:
		return "5-15Mbps"
	case bps < 40_000_000:
		return "15-40Mbps"
	default:
		return ">40Mbps"
	}
}

func lowQualityReason(it InsightItemSummary, maxScore int) string {
	if it.Resolution == "720p" || it.Resolution == "480p" || it.Resolution == "unknown" {
		return "low_resolution:" + it.Resolution
	}
	if it.Score > 0 && it.Score < maxScore {
		return fmt.Sprintf("low_score:%d<%d", it.Score, maxScore)
	}
	if it.Bitrate > 0 && it.Bitrate < 2_000_000 {
		return "low_bitrate"
	}
	return ""
}

func buildInsightBuckets(counts map[string]int, bytesMap map[string]int64, total int) []InsightBucket {
	out := make([]InsightBucket, 0, len(counts))
	for k, c := range counts {
		pct := 0.0
		if total > 0 {
			pct = math.Round((float64(c)*100.0/float64(total))*100) / 100
		}
		var b int64
		if bytesMap != nil {
			b = bytesMap[k]
		}
		out = append(out, InsightBucket{
			Key:        k,
			Count:      c,
			Percentage: pct,
			TotalBytes: b,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func buildOrderedBitrateBuckets(counts map[string]int, total int) []InsightBucket {
	order := []string{"<2Mbps", "2-5Mbps", "5-15Mbps", "15-40Mbps", ">40Mbps", "unknown"}
	out := make([]InsightBucket, 0, len(order))
	for _, k := range order {
		c := counts[k]
		if c == 0 {
			continue
		}
		pct := 0.0
		if total > 0 {
			pct = math.Round((float64(c)*100.0/float64(total))*100) / 100
		}
		out = append(out, InsightBucket{Key: k, Count: c, Percentage: pct})
	}
	return out
}

func (s *Service) handleInsightSummary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := s.GetInsightSummary(
		r.Context(),
		strings.TrimSpace(q.Get("media_type")),
		strings.TrimSpace(q.Get("library_name")),
		parseBoolQuery(q.Get("refresh")),
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleInsightCodecs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := s.GetInsightCodecs(
		r.Context(),
		strings.TrimSpace(q.Get("media_type")),
		strings.TrimSpace(q.Get("library_name")),
		parseBoolQuery(q.Get("refresh")),
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleInsightResolutions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	res, err := s.GetInsightResolutions(
		r.Context(),
		strings.TrimSpace(q.Get("media_type")),
		strings.TrimSpace(q.Get("library_name")),
		parseBoolQuery(q.Get("refresh")),
	)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleInsightLowQuality(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := InsightLowQualityFilter{
		LibraryName: strings.TrimSpace(q.Get("library_name")),
		MediaType:   strings.TrimSpace(q.Get("media_type")),
		MaxScore:    parseIntQuery(r, "max_score", defaultLowQualityMaxScore),
		Refresh:     parseBoolQuery(q.Get("refresh")),
		Limit:       parseIntQuery(r, "limit", defaultPageLimit),
		Offset:      parseIntQuery(r, "offset", 0),
	}
	res, err := s.GetInsightLowQuality(r.Context(), f)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
