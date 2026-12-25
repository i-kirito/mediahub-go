package library

import (
	"path"
	"strings"
	"unicode"
)

type mediaQualityAnalysis struct {
	FileName   string
	FilePath   string
	DirPath    string
	IsSTRM     bool
	Storage    string
	Resolution string
	ResTier    int // 4=2160p, 3=1080p, 2=720p, 1=SD
	VideoCodec string
	AudioCodec string
	Bitrate    int64
	SizeBytes  int64
	HasHDR     bool
	HasDoVi    bool
	HasChiSub  bool
	HasASSSub  bool
	Score      int
}

func analyzeMediaQuality(item EmbyMediaItem, src *EmbyMediaSource) mediaQualityAnalysis {
	filePath := strings.TrimSpace(item.Path)
	var sizeBytes, bitrate int64
	var streams []EmbyMediaStream
	var storageProvider string
	if src != nil {
		if strings.TrimSpace(src.Path) != "" {
			filePath = strings.TrimSpace(src.Path)
		}
		sizeBytes = src.Size
		bitrate = src.Bitrate
		streams = src.Streams
		storageProvider = strings.ToLower(strings.TrimSpace(src.StorageProvider))
	} else if len(item.MediaSources) > 0 {
		s0 := item.MediaSources[0]
		if filePath == "" {
			filePath = strings.TrimSpace(s0.Path)
		}
		sizeBytes = s0.Size
		bitrate = s0.Bitrate
		streams = s0.Streams
		storageProvider = strings.ToLower(strings.TrimSpace(s0.StorageProvider))
	}

	normPath := normalizeSlashPath(filePath)
	fileName := path.Base(normPath)
	if fileName == "." || fileName == "/" {
		fileName = item.Name
	}
	dirPath := normalizeDirPath(normPath)
	isSTRM := isSTRMPath(normPath)
	storage := StorageLocal
	switch {
	case isSTRM:
		storage = StorageCloud115STRM
	case strings.Contains(storageProvider, "115"):
		storage = StorageCloud115Direct
	case normPath == "":
		storage = StorageUnknown
	}

	var videoCodec, audioCodec string
	var width, height int
	var hasHDR, hasDoVi, hasChi, hasASS bool

	for _, st := range streams {
		switch strings.ToLower(strings.TrimSpace(st.Type)) {
		case "video":
			if videoCodec == "" {
				videoCodec = strings.ToLower(strings.TrimSpace(st.Codec))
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
			vr := strings.ToLower(st.VideoRange + " " + st.DisplayTitle + " " + st.Title)
			if strings.Contains(vr, "dovi") || strings.Contains(vr, "dolby vision") || strings.Contains(vr, "dv") {
				hasDoVi = true
				hasHDR = true
			} else if strings.Contains(vr, "hdr") {
				hasHDR = true
			}
		case "audio":
			if audioCodec == "" {
				audioCodec = strings.ToLower(strings.TrimSpace(st.Codec))
			}
		case "subtitle":
			lang := strings.ToLower(st.Language + " " + st.DisplayTitle + " " + st.Title)
			if strings.Contains(lang, "chi") || strings.Contains(lang, "zho") || strings.Contains(lang, "chs") || strings.Contains(lang, "cht") || strings.Contains(lang, "中") {
				hasChi = true
			}
			if strings.EqualFold(st.Codec, "ass") || strings.EqualFold(st.Codec, "ssa") {
				hasASS = true
			}
		}
	}

	res, tier := detectResolution(width, height, normPath+" "+item.Name)
	if res == "蓝光目录" && sizeBytes > 0 && sizeBytes < 25_000_000_000 {
		tier = 3
	}
	lowerName := strings.ToLower(normPath + " " + item.Name)
	if !hasDoVi && (strings.Contains(lowerName, "dovi") || strings.Contains(lowerName, ".dv.")) {
		hasDoVi = true
		hasHDR = true
	}
	if !hasHDR && strings.Contains(lowerName, "hdr") {
		hasHDR = true
	}
	if videoCodec == "" {
		switch {
		case strings.Contains(lowerName, "av1"):
			videoCodec = "av1"
		case strings.Contains(lowerName, "hevc") || strings.Contains(lowerName, "x265") || strings.Contains(lowerName, "h265"):
			videoCodec = "hevc"
		case strings.Contains(lowerName, "h264") || strings.Contains(lowerName, "x264") || strings.Contains(lowerName, "avc"):
			videoCodec = "h264"
		}
	}

	score := scoreMediaQuality(tier, videoCodec, audioCodec, hasHDR, hasDoVi, hasChi, hasASS, bitrate)

	return mediaQualityAnalysis{
		FileName:   fileName,
		FilePath:   normPath,
		DirPath:    dirPath,
		IsSTRM:     isSTRM,
		Storage:    storage,
		Resolution: res,
		ResTier:    tier,
		VideoCodec: videoCodec,
		AudioCodec: audioCodec,
		Bitrate:    bitrate,
		SizeBytes:  sizeBytes,
		HasHDR:     hasHDR,
		HasDoVi:    hasDoVi,
		HasChiSub:  hasChi,
		HasASSSub:  hasASS,
		Score:      score,
	}
}

func detectResolution(width, height int, hint string) (string, int) {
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
	case strings.Contains(lower, ".iso") || strings.Contains(lower, "/bdmv/") || strings.Contains(lower, "bdmv"):
		return "蓝光目录", 4
	case strings.Contains(lower, "2160p") || strings.Contains(lower, "4k") || strings.Contains(lower, "uhd"):
		return "2160p", 4
	case strings.Contains(lower, "1080p") || strings.Contains(lower, "1080i") || strings.Contains(lower, "fhd"):
		return "1080p", 3
	case strings.Contains(lower, "720p") || strings.Contains(lower, "720i") || hasStandaloneHDHint(lower):
		return "720p", 2
	case strings.Contains(lower, "576p") || strings.Contains(lower, "540p") || strings.Contains(lower, "480p") || strings.Contains(lower, "dvd"):
		return "480p", 1
	default:
		if width > 0 || height > 0 {
			return "480p", 1
		}
		return "unknown", 1
	}
}

func hasStandaloneHDHint(lower string) bool {
	tokens := strings.FieldsFunc(lower, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for i, tok := range tokens {
		if tok != "hd" {
			continue
		}
		if i > 0 && tokens[i-1] == "dts" {
			continue
		}
		if i+1 < len(tokens) {
			switch tokens[i+1] {
			case "ma", "hra", "audio", "remaster", "dvd":
				continue
			}
		}
		return true
	}
	return false
}

func resolutionTier(q string) int {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "2160p", "4k", "uhd", "蓝光目录":
		return 4
	case "1080p", "fhd":
		return 3
	case "720p", "hd":
		return 2
	case "480p", "540p", "576p", "sd":
		return 1
	default:
		return 0
	}
}

func clampQualityScore(score int) int {
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

func isRefinerUpgradeCandidate(resTier, targetTier, score, minScore int) bool {
	if targetTier > 0 && resTier < targetTier {
		return true
	}
	if minScore > 100 {
		minScore = 100
	}
	return clampQualityScore(score) < minScore
}

func scoreMediaQuality(resTier int, videoCodec, audioCodec string, hasHDR, hasDoVi, hasChi, hasASS bool, bitrate int64) int {
	score := resTier * 25 // 2160p=100, 1080p=75, 720p=50, SD=25
	switch strings.ToLower(videoCodec) {
	case "av1", "hevc", "h265":
		score += 15
	case "h264", "avc":
		score += 8
	}
	switch strings.ToLower(audioCodec) {
	case "truehd", "dts-hd", "atmos", "mlp":
		score += 10
	case "eac3", "dts", "flac":
		score += 6
	case "ac3", "aac":
		score += 3
	}
	if hasDoVi {
		score += 12
	} else if hasHDR {
		score += 8
	}
	if hasChi {
		score += 5
	}
	if hasASS {
		score += 3
	}
	if bitrate > 0 {
		mbps := int(bitrate / 1_000_000)
		if mbps > 20 {
			mbps = 20
		}
		score += mbps
	}
	return clampQualityScore(score)
}
