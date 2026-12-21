package notify

import (
	"context"
	"fmt"
	"html"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/gateway/emby"
)

// WashCurrentFile describes the newly kept media file currently present in FBZ/Emby
// for a washed media item so the notification can show concrete before -> after quality.
type WashCurrentFile struct {
	Path         string
	BaseName     string
	SizeBytes    int64
	Bitrate      int64
	MediaStreams []emby.MediaStream
}

// WashQualityLookup is an optional capability on MediaLookup (implemented by
// *EmbyMediaLookup) that fetches the current retained file for a washed item.
type WashQualityLookup interface {
	LookupWashCurrentFile(ctx context.Context, title string, season, episode int, libraryName string) (*WashCurrentFile, error)
}

// MediaQualitySpec captures human-readable technical quality tags parsed from a
// media filename and/or Emby/FBZ MediaStreams.
type MediaQualitySpec struct {
	Resolution   string
	Source       string
	DynamicRange string
	VideoCodec   string
	AudioCodec   string
	SizeBytes    int64
}

func (q MediaQualitySpec) Summary() string {
	parts := make([]string, 0, 6)
	if q.Resolution != "" {
		parts = append(parts, q.Resolution)
	}
	if q.Source != "" {
		parts = append(parts, q.Source)
	}
	if q.DynamicRange != "" {
		parts = append(parts, q.DynamicRange)
	}
	if q.VideoCodec != "" {
		parts = append(parts, q.VideoCodec)
	}
	if q.AudioCodec != "" {
		parts = append(parts, q.AudioCodec)
	}
	base := strings.Join(parts, " · ")
	if q.SizeBytes > 0 {
		sizeStr := formatWashBytes(q.SizeBytes)
		if base != "" {
			return base + " (" + sizeStr + ")"
		}
		return sizeStr
	}
	return base
}

var (
	washResRe        = regexp.MustCompile(`(?i)\b(2160p|1080p|720p|480p|4k|8k)\b`)
	washSourceRemux  = regexp.MustCompile(`(?i)\bremux\b`)
	washSourceUHD    = regexp.MustCompile(`(?i)\buhd[\s._-]*blu[\s._-]*ray\b`)
	washSourceBluRay = regexp.MustCompile(`(?i)\b(?:blu[\s._-]*ray|bdrip|brrip)\b`)
	washSourceWebDL  = regexp.MustCompile(`(?i)\bweb[\s._-]*dl\b`)
	washSourceWebRip = regexp.MustCompile(`(?i)\bweb[\s._-]*rip\b`)
	washSourceHDTV   = regexp.MustCompile(`(?i)\bhdtv\b`)

	washDVRe      = regexp.MustCompile(`(?i)(?:^|[\s._\-\(\[])(?:dv|dovi|dolby[\s._-]*vision)(?:$|[\s._\-\)\]])`)
	washHDR10PRe  = regexp.MustCompile(`(?i)\bhdr10\+|hdr10plus\b`)
	washHDRRe     = regexp.MustCompile(`(?i)\bhdr(?:10)?\b`)
	washHLGRe     = regexp.MustCompile(`(?i)\bhlg\b`)
	washSDRRe     = regexp.MustCompile(`(?i)\bsdr\b`)
	washHEVCRe    = regexp.MustCompile(`(?i)\b(?:hevc|h[\s._-]?265|x265)\b`)
	washAVCRe     = regexp.MustCompile(`(?i)\b(?:avc|h[\s._-]?264|x264)\b`)
	washAV1Re     = regexp.MustCompile(`(?i)\bav1\b`)
	washAudioRe   = regexp.MustCompile(`(?i)\b(truehd[\s._-]*(?:atmos[\s._-]*)?(?:7\.1|5\.1)?(?:\s*atmos)?|dts[\s._-]*hd[\s._-]*ma(?:[\s._-]*(?:7\.1|5\.1))?|dts[\s._-]*x|ddp[\s._-]*(?:5\.1|7\.1|2\.0)?(?:[\s._-]*atmos)?|eac3(?:[\s._-]*(?:5\.1|7\.1|2\.0))?|ac3(?:[\s._-]*(?:5\.1|2\.0))?|flac(?:[\s._-]*(?:5\.1|2\.0))?|aac(?:[\s._-]*(?:5\.1|2\.0))?|dts(?:[\s._-]*(?:5\.1|2\.0))?)\b`)
	washEpFileRe  = regexp.MustCompile(`(?i)^(.+?)\s*[-–—]\s*S(\d{1,3})E(\d{1,4})(?:\s*[-–—]|$)`)
	washMovieRe   = regexp.MustCompile(`^(.+?)(?:\s*\((?:19|20)\d{2}\))?\s*[-–—]\s*`)
	washTitleTrim = regexp.MustCompile(`^\[洗版替换\]\s*|^洗版替换[:：]\s*`)
	washSERSuffix = regexp.MustCompile(`\s+S\d{1,3}E\d{1,4}.*$`)
)

// ParseMediaQualitySpec extracts normalized quality badges from filename and optional MediaStreams.
func ParseMediaQualitySpec(name string, streams []emby.MediaStream, sizeBytes int64) MediaQualitySpec {
	spec := MediaQualitySpec{SizeBytes: sizeBytes}
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))

	if m := washResRe.FindStringSubmatch(base); len(m) == 2 {
		r := strings.ToLower(m[1])
		if r == "4k" {
			r = "2160p"
		}
		spec.Resolution = r
	}
	switch {
	case washSourceRemux.MatchString(base):
		spec.Source = "REMUX"
	case washSourceUHD.MatchString(base):
		spec.Source = "UHD BluRay"
	case washSourceBluRay.MatchString(base):
		spec.Source = "BluRay"
	case washSourceWebDL.MatchString(base):
		spec.Source = "WEB-DL"
	case washSourceWebRip.MatchString(base):
		spec.Source = "WEBRip"
	case washSourceHDTV.MatchString(base):
		spec.Source = "HDTV"
	}

	dr := make([]string, 0, 2)
	if washDVRe.MatchString(base) {
		dr = append(dr, "DV")
	}
	switch {
	case washHDR10PRe.MatchString(base):
		dr = append(dr, "HDR10+")
	case washHDRRe.MatchString(base):
		dr = append(dr, "HDR")
	case washHLGRe.MatchString(base):
		dr = append(dr, "HLG")
	case len(dr) == 0 && washSDRRe.MatchString(base):
		dr = append(dr, "SDR")
	}
	spec.DynamicRange = strings.Join(dr, "/")

	switch {
	case washHEVCRe.MatchString(base):
		spec.VideoCodec = "HEVC"
	case washAVCRe.MatchString(base):
		spec.VideoCodec = "AVC"
	case washAV1Re.MatchString(base):
		spec.VideoCodec = "AV1"
	}

	if m := washAudioRe.FindStringSubmatch(base); len(m) == 2 {
		spec.AudioCodec = normalizeWashAudioTag(m[1])
	}

	// Fill any missing fields from probed MediaStreams.
	for _, st := range streams {
		switch strings.ToLower(strings.TrimSpace(st.Type)) {
		case "video":
			if spec.Resolution == "" {
				spec.Resolution = resolutionFromDims(st.Width, st.Height)
			}
			if spec.VideoCodec == "" && st.Codec != "" {
				switch strings.ToLower(strings.TrimSpace(st.Codec)) {
				case "hevc", "h265":
					spec.VideoCodec = "HEVC"
				case "h264", "avc":
					spec.VideoCodec = "AVC"
				default:
					spec.VideoCodec = strings.ToUpper(strings.TrimSpace(st.Codec))
				}
			}
			if spec.DynamicRange == "" && strings.TrimSpace(st.VideoRange) != "" {
				vr := strings.TrimSpace(st.VideoRange)
				if !strings.EqualFold(vr, "SDR") {
					spec.DynamicRange = vr
				}
			}
		case "audio":
			if spec.AudioCodec == "" && st.Codec != "" {
				tag := strings.ToUpper(strings.TrimSpace(st.Codec))
				if tag == "EAC3" {
					tag = "DDP"
				}
				if st.Channels == 8 {
					tag += " 7.1"
				} else if st.Channels == 6 {
					tag += " 5.1"
				} else if st.Channels == 2 {
					tag += " 2.0"
				}
				spec.AudioCodec = tag
			}
		}
	}
	return spec
}

func normalizeWashAudioTag(raw string) string {
	s := strings.Join(strings.Fields(strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(strings.TrimSpace(raw))), " ")
	// Restore channel decimals like "5 1" -> "5.1", "7 1" -> "7.1", "2 0" -> "2.0"
	s = strings.NewReplacer("7 1", "7.1", "5 1", "5.1", "2 0", "2.0").Replace(s)
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "truehd"):
		s = "TrueHD" + s[len("truehd"):]
	case strings.HasPrefix(lower, "dts hd ma"):
		s = "DTS-HD MA" + s[len("dts hd ma"):]
	case strings.HasPrefix(lower, "dts x"):
		s = "DTS:X" + s[len("dts x"):]
	case strings.HasPrefix(lower, "ddp"):
		s = "DDP" + s[len("ddp"):]
	case strings.HasPrefix(lower, "eac3"):
		s = "EAC3" + s[len("eac3"):]
	case strings.HasPrefix(lower, "ac3"):
		s = "AC3" + s[len("ac3"):]
	case strings.HasPrefix(lower, "flac"):
		s = "FLAC" + s[len("flac"):]
	case strings.HasPrefix(lower, "aac"):
		s = "AAC" + s[len("aac"):]
	case strings.HasPrefix(lower, "dts"):
		s = "DTS" + s[len("dts"):]
	}
	// Preserve "Atmos" capitalization
	s = regexp.MustCompile(`(?i)\batmos\b`).ReplaceAllString(s, "Atmos")
	return strings.TrimSpace(s)
}

func resolutionFromDims(w, h int) string {
	switch {
	case w >= 3800 || h >= 2000:
		return "2160p"
	case w >= 1900 || h >= 1000:
		return "1080p"
	case w >= 1200 || h >= 700:
		return "720p"
	case h > 0:
		return fmt.Sprintf("%dp", h)
	default:
		return ""
	}
}

func formatWashBytes(n int64) string {
	const (
		gib = 1024 * 1024 * 1024
		mib = 1024 * 1024
	)
	if n >= gib {
		return fmt.Sprintf("%.2f GB", float64(n)/float64(gib))
	}
	if n >= mib {
		return fmt.Sprintf("%.0f MB", float64(n)/float64(mib))
	}
	return fmt.Sprintf("%d B", n)
}

func parseFBZDeletedBulletFiles(msg string) []string {
	if strings.TrimSpace(msg) == "" {
		return nil
	}
	out := make([]string, 0, 8)
	for _, line := range strings.Split(msg, "\n") {
		l := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(l, "•"):
			l = strings.TrimSpace(strings.TrimPrefix(l, "•"))
		case strings.HasPrefix(l, "- "):
			l = strings.TrimSpace(strings.TrimPrefix(l, "- "))
		default:
			continue
		}
		if l == "" || strings.HasPrefix(l, "...") || strings.HasPrefix(l, "…") {
			continue
		}
		out = append(out, l)
	}
	return out
}

type washItemTarget struct {
	title   string
	season  int
	episode int
	oldFile string
}

func extractWashTargets(ev *Event) []washItemTarget {
	seen := make(map[string]struct{})
	targets := make([]washItemTarget, 0, 3)

	for _, f := range ev.OldFiles {
		var t washItemTarget
		t.oldFile = f
		if m := washEpFileRe.FindStringSubmatch(f); len(m) == 4 {
			t.title = strings.TrimSpace(m[1])
			t.season, _ = strconv.Atoi(m[2])
			t.episode, _ = strconv.Atoi(m[3])
		} else if m := washMovieRe.FindStringSubmatch(f); len(m) == 2 {
			t.title = strings.TrimSpace(m[1])
		}
		if t.title == "" {
			continue
		}
		key := strings.ToLower(t.title)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		targets = append(targets, t)
		if len(targets) >= 3 {
			break
		}
	}

	if len(targets) == 0 {
		raw := strings.TrimSpace(washTitleTrim.ReplaceAllString(fallbackStr(ev.ItemName, ev.Title), ""))
		raw = strings.Trim(raw, "《》")
		raw = strings.TrimSpace(washSERSuffix.ReplaceAllString(raw, ""))
		if raw != "" {
			targets = append(targets, washItemTarget{title: raw})
		}
	}
	return targets
}

// LookupWashCurrentFile queries FBZ/Emby for the retained file corresponding to
// a washed series episode or movie.
func (m *EmbyMediaLookup) LookupWashCurrentFile(ctx context.Context, title string, season, episode int, libraryName string) (*WashCurrentFile, error) {
	if m == nil || m.emby == nil || !m.emby.Configured() || strings.TrimSpace(title) == "" {
		return nil, nil
	}
	qCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	// TV Series / Episode path
	if season > 0 || episode > 0 {
		seriesList, err := m.emby.QueryItems(qCtx, emby.ItemQueryOptions{
			SearchTerm:   title,
			IncludeTypes: []string{"Series"},
			Recursive:    true,
			Limit:        10,
			Fields:       "Path",
		})
		if err != nil || len(seriesList) == 0 {
			return nil, err
		}
		bestSeries := pickBestNamedItem(seriesList, title)
		eps, err := m.emby.QueryItems(qCtx, emby.ItemQueryOptions{
			ParentID:     bestSeries.ID,
			IncludeTypes: []string{"Episode"},
			Recursive:    true,
			Limit:        300,
			Fields:       "Path,MediaSources,MediaStreams",
		})
		if err != nil || len(eps) == 0 {
			return nil, err
		}
		chosen := pickBestWashEpisode(eps, season, episode)
		return mediaItemToWashCurrentFile(chosen), nil
	}

	// Movie path (or unknown media type fallback)
	movies, err := m.emby.QueryItems(qCtx, emby.ItemQueryOptions{
		SearchTerm:   title,
		IncludeTypes: []string{"Movie"},
		Recursive:    true,
		Limit:        10,
		Fields:       "Path,MediaSources,MediaStreams",
	})
	if err == nil && len(movies) > 0 {
		return mediaItemToWashCurrentFile(pickBestNamedItem(movies, title)), nil
	}
	// Fallback to Series if movie query returned nothing
	seriesList, err := m.emby.QueryItems(qCtx, emby.ItemQueryOptions{
		SearchTerm:   title,
		IncludeTypes: []string{"Series"},
		Recursive:    true,
		Limit:        5,
		Fields:       "Path",
	})
	if err != nil || len(seriesList) == 0 {
		return nil, err
	}
	eps, err := m.emby.QueryItems(qCtx, emby.ItemQueryOptions{
		ParentID:     pickBestNamedItem(seriesList, title).ID,
		IncludeTypes: []string{"Episode"},
		Recursive:    true,
		Limit:        5,
		Fields:       "Path,MediaSources,MediaStreams",
	})
	if err != nil || len(eps) == 0 {
		return nil, err
	}
	return mediaItemToWashCurrentFile(eps[0]), nil
}

func pickBestNamedItem(items []emby.MediaItem, want string) emby.MediaItem {
	wantLower := strings.ToLower(strings.TrimSpace(want))
	for _, it := range items {
		if strings.EqualFold(strings.TrimSpace(it.Name), wantLower) {
			return it
		}
	}
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Name), wantLower) {
			return it
		}
	}
	return items[0]
}

func pickBestWashEpisode(eps []emby.MediaItem, season, episode int) emby.MediaItem {
	for _, ep := range eps {
		if ep.ParentIndexNumber == season && ep.IndexNumber == episode {
			return ep
		}
	}
	for _, ep := range eps {
		if season > 0 && ep.ParentIndexNumber == season {
			return ep
		}
	}
	return eps[0]
}

func mediaItemToWashCurrentFile(it emby.MediaItem) *WashCurrentFile {
	var size int64
	var bitrate int64
	streams := it.MediaStreams
	filePath := strings.TrimSpace(it.Path)
	if len(it.MediaSources) > 0 {
		ms := it.MediaSources[0]
		size = ms.Size
		bitrate = ms.Bitrate
		if len(streams) == 0 && len(ms.MediaStreams) > 0 {
			streams = ms.MediaStreams
		}
		if filePath == "" && strings.TrimSpace(ms.Path) != "" {
			filePath = strings.TrimSpace(ms.Path)
		}
	}
	base := path.Base(strings.ReplaceAll(filePath, "\\", "/"))
	if base == "." || base == "/" {
		base = it.Name
	}
	return &WashCurrentFile{
		Path:         filePath,
		BaseName:     base,
		SizeBytes:    size,
		Bitrate:      bitrate,
		MediaStreams: streams,
	}
}

func (s *Service) formatWashDeletedMessage(ctx context.Context, ev *Event) string {
	display := strings.TrimSpace(washTitleTrim.ReplaceAllString(fallbackStr(ev.ItemName, ev.Title), ""))
	display = strings.Trim(display, "《》")
	if display == "" {
		display = "未知媒体"
	}

	var lookup WashQualityLookup
	if s != nil && s.mediaLookup != nil && !s.cfg.DryRun {
		if wl, ok := s.mediaLookup.(WashQualityLookup); ok {
			lookup = wl
		}
	}

	targets := extractWashTargets(ev)
	lines := []string{
		fmt.Sprintf("🔄 <b>洗版替换：《%s》</b>", html.EscapeString(display)),
		"",
	}
	if actor := strings.TrimSpace(ev.UserName); actor != "" {
		lines = append(lines, "👤 操作人："+html.EscapeString(actor))
	}
	if lib := strings.TrimSpace(ev.LibraryName); lib != "" {
		lines = append(lines, "📚 媒体库："+html.EscapeString(lib))
	}

	if len(targets) == 1 {
		t := targets[0]
		oldSpec := ParseMediaQualitySpec(t.oldFile, nil, 0).Summary()
		if oldSpec == "" {
			oldSpec = "未从旧文件名识别"
		}
		newSpec := "暂未查到新版文件"
		newBase := ""
		if lookup != nil {
			if cur, err := lookup.LookupWashCurrentFile(ctx, t.title, t.season, t.episode, ev.LibraryName); err == nil && cur != nil {
				if sum := ParseMediaQualitySpec(cur.BaseName, cur.MediaStreams, cur.SizeBytes).Summary(); sum != "" {
					newSpec = sum
				}
				newBase = cur.BaseName
			}
		}
		lines = append(lines, "🎞 洗版前："+html.EscapeString(oldSpec))
		lines = append(lines, "✨ 洗版后："+html.EscapeString(newSpec))
		if t.oldFile != "" {
			lines = append(lines, "📄 旧版示例：<code>"+html.EscapeString(t.oldFile)+"</code>")
		}
		if newBase != "" {
			lines = append(lines, "📄 新版示例：<code>"+html.EscapeString(newBase)+"</code>")
		}
	} else if len(targets) > 1 {
		lines = append(lines, "🎞 <b>画质对比（部分示例）</b>：")
		for _, t := range targets {
			oldSpec := fallbackStr(ParseMediaQualitySpec(t.oldFile, nil, 0).Summary(), "未知")
			newSpec := "暂未查到"
			if lookup != nil {
				if cur, err := lookup.LookupWashCurrentFile(ctx, t.title, t.season, t.episode, ev.LibraryName); err == nil && cur != nil {
					if sum := ParseMediaQualitySpec(cur.BaseName, cur.MediaStreams, cur.SizeBytes).Summary(); sum != "" {
						newSpec = sum
					}
				}
			}
			lines = append(lines, fmt.Sprintf("• %s：%s → %s",
				html.EscapeString(t.title), html.EscapeString(oldSpec), html.EscapeString(newSpec)))
		}
	}

	if sum := strings.TrimSpace(ev.DeleteSummary); sum != "" {
		lines = append(lines, "🧹 清理结果："+html.EscapeString(sum))
	}
	timeStr := strings.TrimSpace(ev.EventTimeText)
	if timeStr == "" && !ev.Timestamp.IsZero() {
		timeStr = ev.Timestamp.In(time.Local).Format("2006-01-02 15:04:05")
	}
	if timeStr != "" {
		lines = append(lines, "🕒 时间："+html.EscapeString(timeStr))
	}
	return strings.Join(lines, "\n")
}

func formatFBZDeletedMessage(ev *Event) string {
	display := strings.TrimSpace(fallbackStr(ev.ItemName, ev.Title))
	if display == "" {
		display = "未知媒体"
	}
	lines := []string{
		fmt.Sprintf("🗑️ <b>媒体已删除：%s</b>", html.EscapeString(display)),
		"",
	}
	if actor := strings.TrimSpace(ev.UserName); actor != "" {
		lines = append(lines, "👤 操作人："+html.EscapeString(actor))
	}
	if lib := strings.TrimSpace(ev.LibraryName); lib != "" {
		lines = append(lines, "📚 媒体库："+html.EscapeString(lib))
	}
	if sum := strings.TrimSpace(ev.DeleteSummary); sum != "" {
		lines = append(lines, "🧹 清理结果："+html.EscapeString(sum))
	}
	timeStr := strings.TrimSpace(ev.EventTimeText)
	if timeStr == "" && !ev.Timestamp.IsZero() {
		timeStr = ev.Timestamp.In(time.Local).Format("2006-01-02 15:04:05")
	}
	if timeStr != "" {
		lines = append(lines, "🕒 时间："+html.EscapeString(timeStr))
	}
	return strings.Join(lines, "\n")
}
