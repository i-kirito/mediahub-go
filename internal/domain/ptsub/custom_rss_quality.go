package ptsub

import (
	"fmt"
	"math"
	"regexp"
	"strings"
)

// QualityProfile is the structured output of the unified v2 quality scorer,
// 1:1 aligned with MoviePilot RssQualitySubscribe v1.2.0 (FBZ 4k_stream_balanced).
type QualityProfile struct {
	Score           int    `json:"score"`
	ResolutionSlot  string `json:"resolution_slot"`  // "4k" | "1080p" | "sub1080" | ""
	ResolutionTier  int    `json:"resolution_tier"`  // 4=4k, 3=1080p, 2=720p, 1=SD, 0=unknown
	ResolutionLabel string `json:"resolution_label"` // "2160p" | "1080p" | "720p" | "SD" | ""
	SourceTier      string `json:"source_tier"`      // "disc" | "remux" | "bluray" | "webdl" | "webrip" | "hdtv" | "dvdrip" | "unknown"
	SourceRank      int    `json:"source_rank"`      // 7..1, 0=unknown
	IsRemuxOrDisc   bool   `json:"is_remux_or_disc"`
	IsRawDisc       bool   `json:"is_raw_disc"`
	IsSingleISOOnly bool   `json:"is_single_iso_only"` // true when raw disc matched ONLY via .iso extension (no BDMV/BD25/原盘 markers)
	HDRTier         int    `json:"hdr_tier"`           // 5=DoVi+HDR, 4=DoVi, 3=HDR10+, 2=HDR10, 1=HLG, 0=SDR
	HDRLabel        string `json:"hdr_label"`          // "DoVi+HDR" | "DoVi" | "HDR10+" | "HDR10" | "HLG" | "SDR"
	IsTierS         bool   `json:"is_tier_s"`
}

// RE2-safe boundary helpers replacing Python lookarounds (?<![a-z0-9]) / (?![a-z0-9])
// and (?<![0-9]) / (?![0-9]).

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

// hasAlphaNumBoundedMatch returns true if re matches text at least once with neither
// an ASCII [a-zA-Z0-9] immediately before the match nor immediately after the match.
func hasAlphaNumBoundedMatch(re *regexp.Regexp, text string) bool {
	if re == nil || text == "" {
		return false
	}
	spans := re.FindAllStringIndex(text, -1)
	for _, span := range spans {
		start, end := span[0], span[1]
		if start > 0 && isASCIIAlphaNum(text[start-1]) {
			continue
		}
		if end < len(text) && isASCIIAlphaNum(text[end]) {
			continue
		}
		return true
	}
	return false
}

// findAlphaNumBoundedSubmatch returns the first submatch of re in text whose full match has
// neither an ASCII [a-zA-Z0-9] immediately before nor immediately after it.
func findAlphaNumBoundedSubmatch(re *regexp.Regexp, text string) []string {
	if re == nil || text == "" {
		return nil
	}
	spans := re.FindAllStringSubmatchIndex(text, -1)
	for _, span := range spans {
		start, end := span[0], span[1]
		if start > 0 && isASCIIAlphaNum(text[start-1]) {
			continue
		}
		if end < len(text) && isASCIIAlphaNum(text[end]) {
			continue
		}
		out := make([]string, len(span)/2)
		for i := 0; i < len(span); i += 2 {
			if span[i] >= 0 && span[i+1] >= 0 {
				out[i/2] = text[span[i]:span[i+1]]
			}
		}
		return out
	}
	return nil
}

// hasLeftAlphaNumBoundedMatch returns true if re matches text with no ASCII [a-zA-Z0-9] before it.
func hasLeftAlphaNumBoundedMatch(re *regexp.Regexp, text string) bool {
	if re == nil || text == "" {
		return false
	}
	spans := re.FindAllStringIndex(text, -1)
	for _, span := range spans {
		start := span[0]
		if start > 0 && isASCIIAlphaNum(text[start-1]) {
			continue
		}
		return true
	}
	return false
}

// hasDigitBoundedMatch returns true if re matches text with no ASCII [0-9] immediately before or after.
func hasDigitBoundedMatch(re *regexp.Regexp, text string) bool {
	if re == nil || text == "" {
		return false
	}
	spans := re.FindAllStringIndex(text, -1)
	for _, span := range spans {
		start, end := span[0], span[1]
		if start > 0 && isASCIIDigit(text[start-1]) {
			continue
		}
		if end < len(text) && isASCIIDigit(text[end]) {
			continue
		}
		return true
	}
	return false
}

// Compiled RE2 patterns (all lookarounds rewritten into boundary-checked helpers above).
var (
	qRes4KRe    = regexp.MustCompile(`(?i)(?:2160p|4k|uhd)`)
	qRes1080pRe = regexp.MustCompile(`(?i)(?:1080p|1080i|fhd)`)
	qRes720pRe  = regexp.MustCompile(`(?i)(?:720p|720i)`)
	qResSDRe    = regexp.MustCompile(`(?i)(?:576p|576i|540p|480p|480i|sd|dvdrip|vcd)`)

	qSrcRemuxRe       = regexp.MustCompile(`(?i)remux`)
	qSrcDiscTokenRe   = regexp.MustCompile(`(?i)(?:bdmv|bd-?iso|full[\s._-]*bd|bd25|bd50|bd66|bd100|blu-?ray[\s._-]*disc|uhd[\s._-]*blu-?ray[\s._-]*disc)`)
	qSrcDiscISOExtRe  = regexp.MustCompile(`(?i)\.iso(?:$|[\s\]\)\},])`)
	qSrcDiscCNRe      = regexp.MustCompile(`蓝光原盘|原盘`)
	qSrcBluRayRe      = regexp.MustCompile(`(?i)(?:blu-?ray|bdrip|brrip|uhdrip)`)
	qSrcWebDLRe       = regexp.MustCompile(`(?i)(?:web-?dl|webdl|(?:atvp|aptv|nf|netflix|amzn|amazon|dsnp|disney\+?|hmax|hbomax|bcore|bravia[\s._-]*core|cr|crunchyroll)[\s._-]+web)`)
	qSrcWebGroupRe    = regexp.MustCompile(`(?i)(?:UBWEB|HHWEB|PTerWEB|ADWeb|HDSWEB|HDHWEB|FROGWeb|MWeb|(?-i:friDay)|Viu|KKTV|MyVideo|LineTV|B-Global)`)
	qPremiumWebTokRe  = regexp.MustCompile(`(?i)(?:atvp|aptv|apple[\s._-]*tv\+?|nf|netflix|amzn|amazon|dsnp|disney\+?|hmax|hbomax|bcore|bravia[\s._-]*core)`)
	qPremiumWebMaxRe  = regexp.MustCompile(`(?i)max[\s._-]+web`)
	qSrcWebRipRe      = regexp.MustCompile(`(?i)web-?rip`)
	qSrcHDTVRe        = regexp.MustCompile(`(?i)(?:hdtv|hdtvrip)`)
	qSrcDVDRipRe      = regexp.MustCompile(`(?i)(?:dvdrip|dvd)`)

	qHDRDoViTokRe   = regexp.MustCompile(`(?i)(?:dovi|dolby[\s._-]*vision|dv)`)
	qHDRDoViCNRe    = regexp.MustCompile(`杜比视界`)
	qHDR10PlusRe    = regexp.MustCompile(`(?i)(?:hdr10\+|hdr10plus)`)
	qHDR10TokRe     = regexp.MustCompile(`(?i)(?:hdr10|hdr|hdr[\s._-]*vivid|vivid|pq10)`)
	qHDR10CNRe      = regexp.MustCompile(`(?i)菁彩hdr`)
	qHDRHLGRe       = regexp.MustCompile(`(?i)hlg`)

	qCodecAV1Re  = regexp.MustCompile(`(?i)av1`)
	qCodecHEVCRe = regexp.MustCompile(`(?i)(?:hevc|h\.?265|x265)`)
	qCodecAVCRe  = regexp.MustCompile(`(?i)(?:avc|h\.?264|x264)`)
	qBit12Re     = regexp.MustCompile(`(?i)12[\s._-]*bit`)
	qBit10Re     = regexp.MustCompile(`(?i)(?:10[\s._-]*bit|hi10p|main10)`)

	qAudioTrueHDAtmosPlainRe = regexp.MustCompile(`(?i)(?:truehd.*atmos|atmos.*truehd)`)
	qAudioDTSXRe             = regexp.MustCompile(`(?i)dts[\s._:-]*x`)
	qAudioLosslessRe         = regexp.MustCompile(`(?i)(?:truehd|dts[\s._-]*hd[\s._-]*ma|dts[\s._-]*hd|lpcm|pcm)`)
	qAudioDDPAtmosPlainRe    = regexp.MustCompile(`(?i)(?:(?:ddp|dd\+|e-?ac-?3).*atmos|atmos.*(?:ddp|dd\+|e-?ac-?3))`)
	qAudioAtmosTokRe         = regexp.MustCompile(`(?i)atmos`)
	qAudioSurroundRe         = regexp.MustCompile(`(?i)(?:ddp|dd\+|e-?ac-?3|dts|flac|ac-?3|dd5\.?1)`)
	qAudioStereoTokRe        = regexp.MustCompile(`(?i)(?:aac|mp3|opus|dd2\.?0)`)
	qAudioStereo20Re         = regexp.MustCompile(`2\.0`)
	qChan71Re                = regexp.MustCompile(`7\.1`)
	qChan51Re                = regexp.MustCompile(`5\.1`)
	qMultiAudioTokRe         = regexp.MustCompile(`(?i)(?:dual[\s._-]*audio|multi[\s._-]*audio|[2-9]audio)`)
	qMultiAudioCNRe          = regexp.MustCompile(`双语|多音轨|国粤|国英|国日`)

	qSpecSubTokRe = regexp.MustCompile(`(?i)specsub`)
	qSpecSubCNRe  = regexp.MustCompile(`特效字幕|特效简|特效繁|特效双语`)
	qCNSubTokRe   = regexp.MustCompile(`(?i)(?:cnsub|chs|cht|zh-?cn)`)
	qCNSubCNRe    = regexp.MustCompile(`中字|中英|简繁|简中|繁中`)
	qMandarinRe   = regexp.MustCompile(`国配|国语|台配|国粤`)
	qCantoneseRe  = regexp.MustCompile(`粤配|粤语|港配|国粤`)
	qRepackRe     = regexp.MustCompile(`(?i)(?:repack|proper|rerip)`)
	qEditionTokRe = regexp.MustCompile(`(?i)(?:imax|extended|director'?s[\s._-]*cut|unrated|ultimate[\s._-]*cut|final[\s._-]*cut)`)
	qEditionCNRe  = regexp.MustCompile(`加长版|导演剪辑`)

	qTierSLongRe = regexp.MustCompile(
		`(?i)(?:FraMeSToR|EPSiLON|CtrlHD|WiKi|TTG|CMCT|CHDBits|HDSky|` +
			`HDSWEB|HDSTV|PTerWEB|PTerMV|PTer|ADWeb|Audies|Audiences|HHWEB|` +
			`OurBits|OurTV|MTeam|MWeb|HDChina|VCB-Studio|LoliHouse|FRDS|FROGWeb|` +
			`UBWEB|UBits|NukeHD|FLUX|MZABI|Cinefeel|TayTO|decibeL|CiNEPHiLES|` +
			`KRaLiMaRKo|DreamHD|HDHome|HDHWEB)`,
	)
	qTierSShortRe = regexp.MustCompile(`(?i)[-@](?:DON|CHD|HDS|HDC|ADE|HDH|SbR|NTb)(?:$|[\s\[\(\.\]@,])`)

	qJunkGamblingRe  = regexp.MustCompile(`(?i)澳门新葡京|博彩|性感荷官|威尼斯人|太阳城|葡京赌场|线上娱乐城|棋牌赌博`)
	qJunkCamStrongEn = regexp.MustCompile(`(?i)(?:hdcam|camrip|hdts|telesync|hdtc|telecine)`)
	qJunkCamStrongCN = regexp.MustCompile(`(?i)抢先版|枪版|清晰版tc|韩版抢先`)
	qJunkCamBareRe   = regexp.MustCompile(`(?i)cam`)
	qJunkTSRe        = regexp.MustCompile(`(?i)ts`)
	qJunkTCRe        = regexp.MustCompile(`(?i)tc`)
	qTCSubCtxEn      = regexp.MustCompile(`(?i)(?:sc|chs|cht|gb|big5)`)
	qTCSubCtxCN      = regexp.MustCompile(`简|繁|字幕`)
	qJunkMiniSDRe    = regexp.MustCompile(`(?i)minisd`)
	qJunk3DRe        = regexp.MustCompile(`(?i)(?:3d|hsbs|half[\s._-]*sbs|half[\s._-]*ou|half[\s._-]*tab|3d[\s._-]*hou|hou[\s._-]*3d|3d[\s._-]*mvc|mvc[\s._-]*3d)`)
	qTrailingTSExtRe = regexp.MustCompile(`(?i)\.ts$`)
)

// AnalyzeQuality computes the unified v2 QualityProfile and composite score.
// All weights, ordering, and resolution/source/HDR/codec/audio/sub/group rules match
// MoviePilot RssQualitySubscribe v1.2.0 (L3188-L3336) 1:1.
func AnalyzeQuality(title string, sizeBytes int64) QualityProfile {
	_ = sizeBytes // reserved for parity with Python signature
	text := title
	score := 0

	// 1) Resolution tier & slot
	var resSlot, resLabel string
	resTier := 0
	switch {
	case hasAlphaNumBoundedMatch(qRes4KRe, text):
		resSlot = "4k"
		resTier = 4
		resLabel = "2160p"
		score += 1000
	case hasAlphaNumBoundedMatch(qRes1080pRe, text):
		resSlot = "1080p"
		resTier = 3
		resLabel = "1080p"
		score += 600
	case hasAlphaNumBoundedMatch(qRes720pRe, text):
		resSlot = "sub1080"
		resTier = 2
		resLabel = "720p"
		score += 200
	case hasAlphaNumBoundedMatch(qResSDRe, text):
		resSlot = "sub1080"
		resTier = 1
		resLabel = "SD"
		score += 50
	}

	// 2) Source tier (REMUX before disc so "UHD BluRay REMUX" is never misclassified as raw disc)
	sourceTier := "unknown"
	sourceRank := 0
	isRemuxOrDisc := false
	isRawDisc := false
	isSingleISOOnly := false

	discByToken := hasAlphaNumBoundedMatch(qSrcDiscTokenRe, text) || qSrcDiscCNRe.MatchString(text)
	discByISO := qSrcDiscISOExtRe.MatchString(text)

	switch {
	case hasAlphaNumBoundedMatch(qSrcRemuxRe, text):
		sourceTier = "remux"
		sourceRank = 6
		isRemuxOrDisc = true
		score += 320
	case discByToken || discByISO:
		sourceTier = "disc"
		sourceRank = 7
		isRemuxOrDisc = true
		isRawDisc = true
		isSingleISOOnly = discByISO && !discByToken
		score += 350
	case hasAlphaNumBoundedMatch(qSrcBluRayRe, text):
		sourceTier = "bluray"
		sourceRank = 5
		score += 260
	case hasAlphaNumBoundedMatch(qSrcWebDLRe, text):
		sourceTier = "webdl"
		sourceRank = 4
		score += 200
		if hasAlphaNumBoundedMatch(qPremiumWebTokRe, text) || hasLeftAlphaNumBoundedMatch(qPremiumWebMaxRe, text) {
			score += 25
		}
	case hasAlphaNumBoundedMatch(qSrcWebRipRe, text):
		sourceTier = "webrip"
		sourceRank = 3
		score += 140
	case hasAlphaNumBoundedMatch(qSrcHDTVRe, text):
		sourceTier = "hdtv"
		sourceRank = 2
		score += 80
	case hasAlphaNumBoundedMatch(qSrcDVDRipRe, text):
		sourceTier = "dvdrip"
		sourceRank = 1
		score += 30
	case hasAlphaNumBoundedMatch(qSrcWebGroupRe, text):
		sourceTier = "webdl"
		sourceRank = 4
		score += 200
		if hasAlphaNumBoundedMatch(qPremiumWebTokRe, text) || hasLeftAlphaNumBoundedMatch(qPremiumWebMaxRe, text) {
			score += 25
		}
	}

	// 3) Dynamic range (DoVi+HDR > DoVi > HDR10+ > HDR10/Vivid > HLG > SDR)
	hasDoVi := hasAlphaNumBoundedMatch(qHDRDoViTokRe, text) || qHDRDoViCNRe.MatchString(text)
	hasHDR10Plus := hasAlphaNumBoundedMatch(qHDR10PlusRe, text)
	hasHDR10 := hasAlphaNumBoundedMatch(qHDR10TokRe, text) || qHDR10CNRe.MatchString(text)
	hasHLG := hasAlphaNumBoundedMatch(qHDRHLGRe, text)

	hdrTier := 0
	hdrLabel := "SDR"
	switch {
	case hasDoVi && (hasHDR10Plus || hasHDR10):
		hdrTier = 5
		hdrLabel = "DoVi+HDR"
		score += 180
	case hasDoVi:
		hdrTier = 4
		hdrLabel = "DoVi"
		score += 150
	case hasHDR10Plus:
		hdrTier = 3
		hdrLabel = "HDR10+"
		score += 130
	case hasHDR10:
		hdrTier = 2
		hdrLabel = "HDR10"
		score += 100
	case hasHLG:
		hdrTier = 1
		hdrLabel = "HLG"
		score += 70
	}

	// 4) Video codec & bit depth
	switch {
	case hasAlphaNumBoundedMatch(qCodecAV1Re, text):
		score += 85
	case hasAlphaNumBoundedMatch(qCodecHEVCRe, text):
		score += 80
	case hasAlphaNumBoundedMatch(qCodecAVCRe, text):
		score += 40
	}

	switch {
	case hasAlphaNumBoundedMatch(qBit12Re, text):
		score += 25
	case hasAlphaNumBoundedMatch(qBit10Re, text):
		score += 15
	}

	// 5) Audio, channels & multi-audio
	switch {
	case qAudioTrueHDAtmosPlainRe.MatchString(text) || hasAlphaNumBoundedMatch(qAudioDTSXRe, text):
		score += 100
	case hasAlphaNumBoundedMatch(qAudioLosslessRe, text):
		score += 80
	case qAudioDDPAtmosPlainRe.MatchString(text) || hasAlphaNumBoundedMatch(qAudioAtmosTokRe, text):
		score += 65
	case hasAlphaNumBoundedMatch(qAudioSurroundRe, text):
		score += 45
	case hasAlphaNumBoundedMatch(qAudioStereoTokRe, text) || hasDigitBoundedMatch(qAudioStereo20Re, text):
		score += 20
	}

	switch {
	case hasDigitBoundedMatch(qChan71Re, text):
		score += 20
	case hasDigitBoundedMatch(qChan51Re, text):
		score += 10
	}

	if hasAlphaNumBoundedMatch(qMultiAudioTokRe, text) || qMultiAudioCNRe.MatchString(text) {
		score += 15
	}

	// 6) Subtitles, dubs, repack & special editions
	switch {
	case hasAlphaNumBoundedMatch(qSpecSubTokRe, text) || qSpecSubCNRe.MatchString(text):
		score += 120
	case hasAlphaNumBoundedMatch(qCNSubTokRe, text) || qCNSubCNRe.MatchString(text):
		score += 80
	}

	if qMandarinRe.MatchString(text) {
		score += 50
	}
	if qCantoneseRe.MatchString(text) {
		score += 50
	}
	if hasAlphaNumBoundedMatch(qRepackRe, text) {
		score += 25
	}
	if hasAlphaNumBoundedMatch(qEditionTokRe, text) || qEditionCNRe.MatchString(text) {
		score += 30
	}

	// 7) Tier-S release group bonus
	isTierS := hasAlphaNumBoundedMatch(qTierSLongRe, text) || qTierSShortRe.MatchString(text)
	if isTierS {
		score += 150
	}

	return QualityProfile{
		Score:           score,
		ResolutionSlot:  resSlot,
		ResolutionTier:  resTier,
		ResolutionLabel: resLabel,
		SourceTier:      sourceTier,
		SourceRank:      sourceRank,
		IsRemuxOrDisc:   isRemuxOrDisc,
		IsRawDisc:       isRawDisc,
		IsSingleISOOnly: isSingleISOOnly,
		HDRTier:         hdrTier,
		HDRLabel:        hdrLabel,
		IsTierS:         isTierS,
	}
}

// QualityPriority returns the unified v2 composite quality score.
func QualityPriority(title string, sizeBytes int64) int {
	return AnalyzeQuality(title, sizeBytes).Score
}

// FallbackPriority computes a fallback score when use_filter is disabled (score + min(seeders, 50)).
func FallbackPriority(title, description string, seeders int) int {
	score := QualityPriority(strings.TrimSpace(title+" "+description), 0)
	if seeders < 0 {
		seeders = 0
	}
	if seeders > 50 {
		seeders = 50
	}
	return score + seeders
}

// HardGateCheck applies RssQualitySubscribe v1.2.0 hard-gate exclusions before recognition/pooling.
// Note on single-file .iso: by default (policy.AllowSingleISO == false), .iso matches is_raw_disc
// and is blocked as "蓝光原盘(!BLU)" for 1:1 fidelity with MoviePilot RssQualitySubscribe v1.2.0.
// When policy.AllowSingleISO == true, single-file .iso without BDMV/BD25/BD50/蓝光原盘 markers is allowed.
func HardGateCheck(policy QualityWashPolicy, title, description string) string {
	titleStr := strings.TrimSpace(title)
	combined := titleStr
	if desc := strings.TrimSpace(description); desc != "" {
		combined = titleStr + " " + desc
	}
	profile := AnalyzeQuality(titleStr, 0)

	if policy.StrictWashPolicy {
		if qJunkGamblingRe.MatchString(combined) {
			return "不符合洗版策略：命中赌博广告关键词"
		}
		if hasAlphaNumBoundedMatch(qJunkCamStrongEn, combined) || qJunkCamStrongCN.MatchString(combined) {
			return "不符合洗版策略：枪版/抢先版低质源"
		}
		hasRetailSource := false
		switch profile.SourceTier {
		case "disc", "remux", "bluray", "webdl", "webrip", "hdtv":
			hasRetailSource = true
		}
		if !hasRetailSource {
			if hasAlphaNumBoundedMatch(qJunkCamBareRe, titleStr) {
				return "不符合洗版策略：枪版/CAM低质源"
			}
			// Strip trailing .ts container extension to avoid false-blocking valid .ts transport streams.
			titleNoTSExt := qTrailingTSExtRe.ReplaceAllString(titleStr, "")
			if hasAlphaNumBoundedMatch(qJunkTSRe, titleNoTSExt) {
				return "不符合洗版策略：枪版/TS低质源"
			}
			if hasAlphaNumBoundedMatch(qJunkTCRe, titleStr) &&
				!(hasAlphaNumBoundedMatch(qTCSubCtxEn, titleStr) || qTCSubCtxCN.MatchString(titleStr)) {
				return "不符合洗版策略：枪版/TC低质源"
			}
		}
		if hasAlphaNumBoundedMatch(qJunkMiniSDRe, titleStr) {
			return "不符合洗版策略：MiniSD压制"
		}
		if hasAlphaNumBoundedMatch(qJunk3DRe, titleStr) {
			return "不符合洗版策略：3D资源"
		}
		if profile.IsRawDisc && !(policy.AllowSingleISO && profile.IsSingleISOOnly) {
			return "不符合洗版策略：蓝光原盘(!BLU)"
		}
	}

	if policy.RejectSub1080p {
		if profile.ResolutionSlot == "sub1080" || profile.SourceTier == "dvdrip" {
			label := profile.ResolutionLabel
			if label == "" {
				label = "DVDRip"
			}
			return fmt.Sprintf("不符合洗版策略：低于1080p(%s)", label)
		}
	}

	return ""
}

// EffectiveBaselineProfile merges media-library and historical downloaded quality profiles,
// taking the strongest upper bound across resolution, REMUX flag, and HDR tier.
func EffectiveBaselineProfile(
	libraryProfile *QualityProfile,
	libraryBestTitle string,
	libraryBestSize int64,
	libraryHasRemux bool,
	recordBestTitle string,
	recordBestSize int64,
) (*QualityProfile, bool) {
	profiles := make([]QualityProfile, 0, 2)
	if libraryProfile != nil {
		profiles = append(profiles, *libraryProfile)
	} else if strings.TrimSpace(libraryBestTitle) != "" {
		profiles = append(profiles, AnalyzeQuality(libraryBestTitle, libraryBestSize))
	}
	if strings.TrimSpace(recordBestTitle) != "" {
		profiles = append(profiles, AnalyzeQuality(recordBestTitle, recordBestSize))
	}
	if len(profiles) == 0 {
		return nil, libraryHasRemux
	}

	primary := profiles[0]
	for _, p := range profiles[1:] {
		if profileGreater(p, primary) {
			primary = p
		}
	}
	merged := primary
	hasRemux := libraryHasRemux
	maxRes := 0
	for _, p := range profiles {
		if p.IsRemuxOrDisc {
			hasRemux = true
		}
		if p.ResolutionTier > maxRes {
			maxRes = p.ResolutionTier
		}
	}
	merged.IsRemuxOrDisc = hasRemux

	bestHDRTier := -1
	bestHDRLabel := "SDR"
	for _, p := range profiles {
		if p.ResolutionTier == maxRes && p.HDRTier > bestHDRTier {
			bestHDRTier = p.HDRTier
			bestHDRLabel = p.HDRLabel
		}
	}
	if bestHDRTier >= 0 {
		merged.HDRTier = bestHDRTier
		merged.HDRLabel = bestHDRLabel
	}
	return &merged, hasRemux
}

func profileGreater(a, b QualityProfile) bool {
	if a.ResolutionTier != b.ResolutionTier {
		return a.ResolutionTier > b.ResolutionTier
	}
	if a.IsRemuxOrDisc != b.IsRemuxOrDisc {
		return a.IsRemuxOrDisc
	}
	if a.HDRTier != b.HDRTier {
		return a.HDRTier > b.HDRTier
	}
	return a.Score > b.Score
}

// WashPolicyBlockReason checks whether a candidate violates REMUX protection or strict no-downgrade rules.
// Returns a Chinese rejection reason, or "" when allowed.
func WashPolicyBlockReason(
	policy QualityWashPolicy,
	cand QualityProfile,
	newUpgradePriority int,
	baseline *QualityProfile,
	baselineHasRemux bool,
	effectiveUpgradeBest int,
) string {
	delta := policy.MinUpgradeDelta
	if delta < 1 {
		delta = 1
	}

	baseIsRemux := baselineHasRemux || (baseline != nil && baseline.IsRemuxOrDisc)
	if policy.ProtectRemux && baseIsRemux && !cand.IsRemuxOrDisc {
		return "不符合洗版策略：非REMUX不可反洗REMUX"
	}

	if !policy.StrictNoDowngrade {
		return ""
	}

	var baseRes, baseHDR, baseSrc int
	var baseResLabel, baseHDRLabel string
	if baseline != nil {
		baseRes = baseline.ResolutionTier
		baseHDR = baseline.HDRTier
		baseSrc = baseline.SourceRank
		baseResLabel = baseline.ResolutionLabel
		baseHDRLabel = baseline.HDRLabel
	}

	// 2) Resolution no-downgrade (e.g. 2160p cannot be washed by 1080p)
	if cand.ResolutionTier > 0 && baseRes > 0 && cand.ResolutionTier < baseRes {
		bLabel := baseResLabel
		if bLabel == "" {
			bLabel = fmt.Sprintf("%d", baseRes)
		}
		cLabel := cand.ResolutionLabel
		if cLabel == "" {
			cLabel = fmt.Sprintf("%d", cand.ResolutionTier)
		}
		return fmt.Sprintf("不符合洗版策略：分辨率低于库内现有版本(%s > %s)", bLabel, cLabel)
	}

	// 3) Same-resolution dynamic-range no-downgrade
	if cand.ResolutionTier > 0 && cand.ResolutionTier == baseRes {
		if baseHDR >= 4 && cand.HDRTier < 4 && !(cand.IsRemuxOrDisc && !baselineHasRemux) {
			bLabel := baseHDRLabel
			if bLabel == "" {
				bLabel = "DoVi"
			}
			cLabel := cand.HDRLabel
			if cLabel == "" {
				cLabel = "SDR"
			}
			return fmt.Sprintf("不符合洗版策略：画质低于库内现有版本(%s > %s)", bLabel, cLabel)
		}
		if baseHDR > 0 && cand.HDRTier == 0 && cand.SourceRank <= baseSrc {
			bLabel := baseHDRLabel
			if bLabel == "" {
				bLabel = "HDR"
			}
			return fmt.Sprintf("不符合洗版策略：画质低于库内现有版本(%s > SDR)", bLabel)
		}
	}

	// 3b) Same-resolution unknown-source lateral wash guard:
	// when library item has known resolution but unknown source (SourceRank==0, e.g. FBZ-organized filename
	// without literal WEB-DL), block lateral same-resolution non-BluRay/non-REMUX re-downloads unless HDR improves.
	if baseline != nil && baseRes > 0 && baseSrc == 0 {
		if cand.ResolutionTier == baseRes && cand.HDRTier <= baseHDR && cand.SourceRank <= 4 {
			return "不符合洗版策略：同分辨率库内来源未知，非更高分辨率/HDR或BluRay/REMUX不重复洗版"
		}
	}

	// 4) Score must strictly beat baseline by at least delta
	if effectiveUpgradeBest >= 0 && newUpgradePriority < effectiveUpgradeBest+delta {
		return fmt.Sprintf("不符合洗版策略：画质未超过库内现有版本(%d >= %d)", effectiveUpgradeBest, newUpgradePriority)
	}

	return ""
}

// ShortQualityLabel formats a concise quality summary tag matching RssQualitySubscribe.__short_quality.
func ShortQualityLabel(torrentTitle string, sizeBytes int64) string {
	profile := AnalyzeQuality(torrentTitle, sizeBytes)
	tags := make([]string, 0, 5)
	add := func(t string) {
		if t == "" {
			return
		}
		for _, existing := range tags {
			if existing == t {
				return
			}
		}
		tags = append(tags, t)
	}

	if profile.ResolutionLabel != "" {
		add(profile.ResolutionLabel)
	}
	switch profile.SourceTier {
	case "disc":
		add("BluRay Disc")
	case "remux":
		add("Remux")
	case "bluray":
		add("BluRay")
	case "webdl":
		add("WEB-DL")
	case "webrip":
		add("WEBRip")
	case "hdtv":
		add("HDTV")
	case "dvdrip":
		add("DVDRip")
	}
	if profile.HDRTier > 0 {
		add(profile.HDRLabel)
	}
	if strings.Contains(strings.ToLower(torrentTitle), "60fps") {
		add("60FPS")
	}
	if sizeBytes > 0 {
		gb := float64(sizeBytes) / math.Pow(1024, 3)
		switch {
		case gb >= 100:
			add(fmt.Sprintf("%.0fGB", gb))
		case gb >= 10:
			add(fmt.Sprintf("%.1fGB", gb))
		case gb >= 1:
			add(fmt.Sprintf("%.2fGB", gb))
		default:
			add(fmt.Sprintf("%.0fMB", float64(sizeBytes)/math.Pow(1024, 2)))
		}
	}
	if len(tags) > 5 {
		tags = tags[:5]
	}
	if len(tags) == 0 {
		return "未知质量"
	}
	return strings.Join(tags, " / ")
}
