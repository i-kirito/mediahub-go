package library

import (
	"path"
	"strings"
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
	if src != nil {
		if strings.TrimSpace(src.Path) != "" {
			filePath = strings.TrimSpace(src.Path)
		}
		sizeBytes = src.Size
		bitrate = src.Bitrate
		streams = src.Streams
	} else if len(item.MediaSources) > 0 {
		s0 := item.MediaSources[0]
		if filePath == "" {
			filePath = strings.TrimSpace(s0.Path)
		}
		sizeBytes = s0.Size
		bitrate = s0.Bitrate
		streams = s0.Streams
	}

	normPath := normalizeSlashPath(filePath)
	fileName := path.Base(normPath)
	if fileName == "." || fileName == "/" {
		fileName = item.Name
	}
	dirPath := normalizeDirPath(normPath)
	isSTRM := isSTRMPath(normPath)
	storage := StorageLocal
	if isSTRM {
		storage = StorageCloud115STRM
	} else if normPath == "" {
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
	case strings.Contains(lower, "2160p") || strings.Contains(lower, "4k") || strings.Contains(lower, "uhd"):
		return "2160p", 4
	case strings.Contains(lower, "1080p") || strings.Contains(lower, "1080i") || strings.Contains(lower, "fhd"):
		return "1080p", 3
	case strings.Contains(lower, "720p") || strings.Contains(lower, "hd"):
		return "720p", 2
	default:
		if width > 0 || height > 0 {
			return "480p", 1
		}
		return "unknown", 1
	}
}

func resolutionTier(q string) int {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "2160p", "4k", "uhd":
		return 4
	case "1080p", "fhd":
		return 3
	case "720p", "hd":
		return 2
	case "480p", "sd":
		return 1
	default:
		return 0
	}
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
	return score
}
