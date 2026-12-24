package library

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Movie dual-slot wash constants.
const (
	MovieSlot4K     = "2160p"
	MovieSlot1080p  = "1080p"
	MovieSlotSub1080p = "sub1080p"

	DefaultMovieWashMinDelta    = 20
	DefaultMovieWashRecycleRoot = "/冗余数据/wash_backup"
	DefaultMovieWashMaxBatch    = 20
	MaxMovieWashMaxBatch        = 100
)

// MovieWashConfig controls movie dual-slot quality evaluation and safe recycle paths.
type MovieWashConfig struct {
	MinUpgradeDelta int
	RecycleRoot     string
}

// DefaultMovieWashConfig returns the default Scheme 1 dual-slot wash configuration.
func DefaultMovieWashConfig() MovieWashConfig {
	return MovieWashConfig{
		MinUpgradeDelta: DefaultMovieWashMinDelta,
		RecycleRoot:     DefaultMovieWashRecycleRoot,
	}
}

// MovieWashScoreBreakdown records the per-dimension quality score for explainable decisions.
type MovieWashScoreBreakdown struct {
	SourceTier         string `json:"source_tier"`
	SourceScore        int    `json:"source_score"`
	PremiumWebBonus    int    `json:"premium_web_bonus,omitempty"`
	DynamicRange       string `json:"dynamic_range"`
	DynamicRangeScore  int    `json:"dynamic_range_score"`
	VideoCodec         string `json:"video_codec"`
	VideoCodecScore    int    `json:"video_codec_score"`
	BitDepthBonus      int    `json:"bit_depth_bonus,omitempty"`
	AudioTier          string `json:"audio_tier"`
	AudioScore         int    `json:"audio_score"`
	AudioChannelBonus  int    `json:"audio_channel_bonus,omitempty"`
	MultiAudioBonus    int    `json:"multi_audio_bonus,omitempty"`
	SubtitleDubScore   int    `json:"subtitle_dub_score"`
	ReleaseGroup       string `json:"release_group,omitempty"`
	ReleaseGroupScore  int    `json:"release_group_score,omitempty"`
	Total              int    `json:"total"`
}

// MovieWashCandidate represents a single version/file belonging to a movie.
type MovieWashCandidate struct {
	ItemID           string                  `json:"item_id"`
	SourceID         string                  `json:"source_id,omitempty"`
	Title            string                  `json:"title"`
	Year             int                     `json:"year,omitempty"`
	TMDBID           string                  `json:"tmdb_id,omitempty"`
	LibraryID        string                  `json:"library_id,omitempty"`
	LibraryName      string                  `json:"library_name,omitempty"`
	FileName         string                  `json:"file_name"`
	FilePath         string                  `json:"file_path"`
	DirPath          string                  `json:"dir_path"`
	IsSTRM           bool                    `json:"is_strm"`
	StorageType      string                  `json:"storage_type"`
	Cloud115FileID   string                  `json:"cloud115_file_id,omitempty"`
	Cloud115CID      string                  `json:"cloud115_cid,omitempty"`
	Width            int                     `json:"width,omitempty"`
	Height           int                     `json:"height,omitempty"`
	Resolution       string                  `json:"resolution"`
	Slot             string                  `json:"slot"` // 2160p, 1080p, sub1080p
	VideoCodec       string                  `json:"video_codec"`
	AudioCodec       string                  `json:"audio_codec"`
	Bitrate          int64                   `json:"bitrate"`
	SizeBytes        int64                   `json:"size_bytes"`
	HasHDR           bool                    `json:"has_hdr"`
	HasDoVi          bool                    `json:"has_dovi"`
	HasChiSub        bool                    `json:"has_chi_sub"`
	HasASSSub        bool                    `json:"has_ass_sub"`
	IsRemux          bool                    `json:"is_remux"`
	IsBluRayDisc     bool                    `json:"is_bluray_disc"`
	IsRemuxOrDisc    bool                    `json:"is_remux_or_disc"`
	HardGateRejected bool                    `json:"hard_gate_rejected,omitempty"`
	HardGateReason   string                  `json:"hard_gate_reason,omitempty"`
	Score            int                     `json:"score"`
	Breakdown        MovieWashScoreBreakdown `json:"score_breakdown"`
}

// MovieWashEviction describes a single file marked for safe recycle into /冗余数据/wash_backup/<movie_folder_name>/.
type MovieWashEviction struct {
	Candidate            MovieWashCandidate `json:"candidate"`
	KeptWinnerItemID     string             `json:"kept_winner_item_id"`
	KeptWinnerFileName   string             `json:"kept_winner_file_name"`
	KeptWinnerSlot       string             `json:"kept_winner_slot"`
	KeptWinnerScore      int                `json:"kept_winner_score"`
	ScoreDelta           int                `json:"score_delta"`
	BelowMinUpgradeDelta bool               `json:"below_min_upgrade_delta,omitempty"`
	Reason               string             `json:"reason"`
	RecyclePath          string             `json:"recycle_path"`
	MovieFolderName      string             `json:"movie_folder_name"`
}

// MovieDualWashEvaluation is the per-movie evaluation result of the dual-slot wash engine.
type MovieDualWashEvaluation struct {
	GroupKey         string              `json:"group_key"`
	TMDBID           string              `json:"tmdb_id,omitempty"`
	Title            string              `json:"title"`
	Year             int                 `json:"year,omitempty"`
	LibraryID        string              `json:"library_id,omitempty"`
	LibraryName      string              `json:"library_name,omitempty"`
	MovieFolderName  string              `json:"movie_folder_name"`
	TotalFiles       int                 `json:"total_files"`
	Winner4K         *MovieWashCandidate `json:"winner_4k,omitempty"`
	Winner1080p      *MovieWashCandidate `json:"winner_1080p,omitempty"`
	WinnerSub1080p   *MovieWashCandidate `json:"winner_sub_1080p,omitempty"`
	Kept             []MovieWashCandidate `json:"kept"`
	Evictions        []MovieWashEviction  `json:"evictions"`
	LegalDualVersion bool                `json:"legal_dual_version"`
}

// MovieDualWashPreviewRequest filters GET /api/library/movie-dual-wash/preview.
type MovieDualWashPreviewRequest struct {
	LibraryIDs      []string `json:"library_ids,omitempty"`
	LibraryNames    []string `json:"library_names,omitempty"`
	IncludeAdult    bool     `json:"include_adult,omitempty"`
	EvictionOnly    bool     `json:"eviction_only,omitempty"`
	MinUpgradeDelta int      `json:"min_upgrade_delta,omitempty"`
	RecycleRoot     string   `json:"recycle_root,omitempty"`
}

// MovieDualWashPreviewResponse is returned by GET /api/library/movie-dual-wash/preview.
type MovieDualWashPreviewResponse struct {
	Status                string                    `json:"status"`
	ScannedLibraries      []string                  `json:"scanned_libraries"`
	TotalMovies           int                       `json:"total_movies"`
	MultiVersionMovies    int                       `json:"multi_version_movies"`
	LegalDualVersionCount int                       `json:"legal_dual_version_count"`
	EvictionMovieCount    int                       `json:"eviction_movie_count"`
	EvictionFileCount     int                       `json:"eviction_file_count"`
	ReclaimableBytes      int64                     `json:"reclaimable_bytes"`
	MinUpgradeDelta       int                       `json:"min_upgrade_delta"`
	RecycleRoot           string                    `json:"recycle_root"`
	Movies                []MovieDualWashEvaluation `json:"movies"`
}

// MovieDualWashExecuteRequest configures POST /api/library/movie-dual-wash/execute.
type MovieDualWashExecuteRequest struct {
	DryRun          *bool    `json:"dry_run,omitempty"`
	Confirm         bool     `json:"confirm,omitempty"`
	LibraryIDs      []string `json:"library_ids,omitempty"`
	LibraryNames    []string `json:"library_names,omitempty"`
	MovieKeys       []string `json:"movie_keys,omitempty"`
	IncludeAdult    bool     `json:"include_adult,omitempty"`
	AllowTieBreak   bool     `json:"allow_tie_break,omitempty"`
	MaxBatch        int      `json:"max_batch,omitempty"`
	MinUpgradeDelta int      `json:"min_upgrade_delta,omitempty"`
	RecycleRoot     string   `json:"recycle_root,omitempty"`
	RefreshLibrary  bool     `json:"refresh_library,omitempty"`
}

// MovieDualWashActionResult reports the outcome for one evicted file.
type MovieDualWashActionResult struct {
	GroupKey        string `json:"group_key"`
	Title           string `json:"title"`
	ItemID          string `json:"item_id"`
	FileName        string `json:"file_name"`
	FilePath        string `json:"file_path"`
	Slot            string `json:"slot"`
	Score           int    `json:"score"`
	KeptWinnerScore int    `json:"kept_winner_score"`
	Cloud115FileID  string `json:"cloud115_file_id,omitempty"`
	RecyclePath     string `json:"recycle_path"`
	TargetCID       string `json:"target_cid,omitempty"`
	Status          string `json:"status"` // previewed, moved, skipped, failed
	Reason          string `json:"reason"`
	Error           string `json:"error,omitempty"`
}

// MovieDualWashExecuteResponse is returned by POST /api/library/movie-dual-wash/execute.
type MovieDualWashExecuteResponse struct {
	Status                string                      `json:"status"`
	DryRun                bool                        `json:"dry_run"`
	Confirmed             bool                        `json:"confirmed"`
	RecycleRoot           string                      `json:"recycle_root"`
	MaxBatch              int                         `json:"max_batch"`
	TotalMovies           int                         `json:"total_movies"`
	LegalDualVersionCount int                         `json:"legal_dual_version_count"`
	TotalEvictionFiles    int                         `json:"total_eviction_files"`
	Previewed             int                         `json:"previewed"`
	Moved                 int                         `json:"moved"`
	Skipped               int                         `json:"skipped"`
	Failed                int                         `json:"failed"`
	RemainingCount        int                         `json:"remaining_count"`
	RefreshedItems        int                         `json:"refreshed_items,omitempty"`
	STRMRebuilt           bool                        `json:"strm_rebuilt,omitempty"`
	Actions               []MovieDualWashActionResult `json:"actions"`
	ExecutedAt            string                      `json:"executed_at"`
}

// Regular expressions for movie dual-slot quality extraction (aligned with FBZ 4k_stream_balanced profile).
var (
	mwRes2160Re = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(2160p|4k|uhd)(?:[\s._\-\]\)]|$)`)
	mwRes1080Re = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(1080p|1080i|fhd)(?:[\s._\-\]\)]|$)`)
	mwRes720Re  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(720p)(?:[\s._\-\]\)]|$)`)

	mwHardGateCamRe   = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:hdcam|camrip|cam|hdts|telesync|telecine|tc|ts)(?:[\s._\-\]\)]|$)`)
	mwHardGateCamCNRe = regexp.MustCompile(`(?:枪版|抢先版|清晰抢先|TC版|TS版)`)
	mwBlockedGroupRe  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(@])minisd(?:[\s._\-\]\)]|$)`)

	mwRemuxRe      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])remux(?:[\s._\-\]\)]|$)`)
	mwBluRayDiscRe = regexp.MustCompile(`(?i)(?:\.iso$|/bdmv/|(?:\b|[\s._\-\[\(])(?:bdmv|bd-?iso|uhd[\s._-]*diy|bluray[\s._-]*diy)(?:[\s._\-\]\)]|$))`)
	mwBluRayEncRe  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:uhd[\s._-]*)?(?:blu[\s._-]*ray|bdrip|brrip)(?:[\s._\-\]\)]|$)`)
	mwWebDLRe      = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])web[\s._-]*dl(?:[\s._\-\]\)]|$)`)
	mwWebRipRe     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])web[\s._-]*rip(?:[\s._\-\]\)]|$)`)
	mwHDTVRe       = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])hdtv(?:[\s._\-\]\)]|$)`)
	mwDVDRipRe     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:dvdrip|dvd)(?:[\s._\-\]\)]|$)`)

	mwPremiumWebRe = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(@])(?:bravia[\s._-]*core|apple[\s._-]*tv\+?|atvp|itunes|netflix|nf|amazon|amzn|disney\+?|dsnp|hmax|max|baha)(?:[\s._\-\]\)]|$)`)

	mwDoViRe    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:dv|dovi|dolby[\s._-]*vision)(?:[\s._\-\]\)]|$)`)
	mwHDR10PRe  = regexp.MustCompile(`(?i)(?:hdr10\+|hdr10plus)`)
	mwHDRRe     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:hdr10|hdr|vivid[\s._-]*hdr|hdr[\s._-]*vivid)(?:[\s._\-\]\)]|$)`)
	mwHLGRe     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])hlg(?:[\s._\-\]\)]|$)`)

	mwAV1Re   = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])av1(?:[\s._\-\]\)]|$)`)
	mwHEVCRe  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:hevc|h[\s._-]?265|x265)(?:[\s._\-\]\)]|$)`)
	mwH264Re  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:h[\s._-]?264|x264|avc)(?:[\s._\-\]\)]|$)`)
	mw12BitRe = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:12[\s._-]?bit|hi12p)(?:[\s._\-\]\)]|$)`)
	mw10BitRe = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:10[\s._-]?bit|main[\s._-]?10|hi10p)(?:[\s._\-\]\)]|$)`)

	mwTrueHDRe  = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])truehd(?:[\s._\-\]\)]|$)`)
	mwAtmosRe   = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])atmos(?:[\s._\-\]\)]|$)`)
	mwDTSXRe    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])dts[\s._:\-]*x(?:[\s._\-\]\)]|$)`)
	mwLosslessRe = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:dts[\s._-]*hd(?:[\s._-]*ma)?|lpcm|pcm|mlp)(?:[\s._\-\]\)]|$)`)
	mwDDPRe     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:ddp|dd\+|eac[\s._-]?3|e-?ac-?3)(?:[\s._\-\]\)]|$)`)
	mwSurroundRe = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:dts|flac|ac[\s._-]?3|dd5\.1|av3a)(?:[\s._\-\]\)]|$)`)
	mwAACRe     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:aac|mp3)(?:[\s._\-\]\)]|$)`)
	mwCh71Re    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])7\.1(?:[\s._\-\]\)]|$)`)
	mwCh51Re    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])5\.1(?:[\s._\-\]\)]|$)`)
	mwMultiAudRe = regexp.MustCompile(`(?i)(?:[2-9]\s*audios?|多音轨|双语|国英|国粤|国日|国韩)`)

	mwSpecSubRe  = regexp.MustCompile(`(?i)(?:specsub|特效字幕|特效中字|特效双字|特效)`)
	mwCNSubRe    = regexp.MustCompile(`(?i)(?:cnsub|中字|中文字幕|简繁|中英|双字|内封中字|内嵌中字)`)
	mwCNDubRe    = regexp.MustCompile(`(?i)(?:国配|国语|官配|普通话|国粤|国英|\bmandarin\b)`)
	mwHKDubRe    = regexp.MustCompile(`(?i)(?:粤配|粤语|国粤|\bcantonese\b)`)
	mwRepackRe    = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:repack|proper)(?:[\s._\-\]\)]|$)`)
	mwSpecialEdRe = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(])(?:imax|extended|unrated|director'?s[\s._-]*cut|dc|导剪|加长版?|未删减)(?:[\s._\-\]\)]|$)`)
	mwYearTagRe   = regexp.MustCompile(`\((?:19|20)\d{2}\)`)
	mwTokenSepRe  = regexp.MustCompile(`[\s._\-\[\]\(\)@+]+`)
)

var movieWashBlockedKeywords = []string{
	"澳门新葡京",
	"博彩",
	"性感荷官",
	"威尼斯人赌场",
}

// Tier-S release groups aligned with FBZ's live 4k_stream_balanced profile.
var movieWashTierSGroups = []string{
	"FraMeSToR", "EPSiLON", "CtrlHD", "DON", "EbP", "BeyondHD", "FLUX", "NTb",
	"D-Z0N3", "HiFi", "HiDt", "c0kE", "playBD", "playWEB", "TEPES", "WiKi",
	"TTG", "NGB", "DoA", "FRDS", "cXcY", "Yumi", "CMCT", "CMCTV", "CHD",
	"CHDBits", "CHDWEB", "HDS", "HDSky", "HDSWEB", "PTer", "PTerWEB", "PTerDIY",
	"ADWeb", "Audies", "HHWEB", "OurBits", "FLTTH", "PbK", "iLoveHD", "MTeam",
	"MWeb", "beAst", "HDC", "HDChina", "VCB-Studio", "LoliHouse", "SweetSub",
	"Nekomoe kissaten", "喵萌奶茶屋", "Sakurato", "樱都字幕组", "桜都字幕组", "北宇治字幕组",
}

var movieWashTierSGroupSet = func() map[string]string {
	m := make(map[string]string, len(movieWashTierSGroups))
	for _, g := range movieWashTierSGroups {
		m[strings.ToLower(g)] = g
	}
	return m
}()

var movieWashAdultLibNames = map[string]struct{}{
	"cospuri": {},
	"合集":      {},
	"小姐姐":     {},
	"里番":      {},
	"麻豆":      {},
}

// ClassifyMovieResolutionSlot maps a movie file into MovieSlot4K ("2160p"),
// MovieSlot1080p ("1080p"), or MovieSlotSub1080p ("sub1080p").
func ClassifyMovieResolutionSlot(width, height int, resolution, filePath, fileName string, sizeBytes int64) string {
	// Probed video dimensions are authoritative when present.
	// Includes letterboxed cinemascope frames (e.g. 3840x1608 -> 4K, 1920x800 -> 1080p).
	if width > 0 || height > 0 {
		if height >= 1600 || width >= 3000 {
			return MovieSlot4K
		}
		if height >= 900 || width >= 1600 {
			return MovieSlot1080p
		}
		return MovieSlotSub1080p
	}

	hint := strings.TrimSpace(resolution + " " + fileName + " " + filePath)
	lower := strings.ToLower(hint)
	if mwRes2160Re.MatchString(hint) {
		return MovieSlot4K
	}
	if mwRes1080Re.MatchString(hint) {
		return MovieSlot1080p
	}
	if strings.Contains(lower, ".iso") || strings.Contains(lower, "/bdmv/") || strings.Contains(lower, "bdmv") || strings.Contains(lower, "蓝光目录") {
		// Unprobed BD-66/BD-100 (>=55 GB) is UHD 4K; standard BD-25/BD-50 ISO is 1080p.
		if sizeBytes >= 55_000_000_000 {
			return MovieSlot4K
		}
		return MovieSlot1080p
	}
	return MovieSlotSub1080p
}

func detectMovieWashHardGate(filePath, fileName string) (bool, string) {
	stem := fileStem(fallbackString(fileName, filePath))
	full := stem + " " + filePath
	for _, kw := range movieWashBlockedKeywords {
		if strings.Contains(full, kw) {
			return true, "命中拦截关键词(" + kw + ")"
		}
	}
	if mwBlockedGroupRe.MatchString(stem) {
		return true, "命中拦截压制组(MiniSD)"
	}
	if mwHardGateCamRe.MatchString(stem) || mwHardGateCamCNRe.MatchString(stem) {
		return true, "命中低质枪版/CAM/TS规则"
	}
	return false, ""
}

func matchTierSReleaseGroup(fileName string) string {
	stem := fileStem(fileName)
	if stem == "" {
		return ""
	}
	// Restrict release-group scanning to the metadata suffix after " - " or "(year)"
	// when present, plus bracketed prefixes like "[VCB-Studio]", so ordinary movie titles
	// (e.g. "Don't Look Up") never false-match short group names like "DON".
	tagPart := stem
	if idx := strings.LastIndex(stem, " - "); idx >= 0 {
		tagPart = stem[idx+3:]
	} else if loc := mwYearTagRe.FindStringIndex(stem); loc != nil && loc[1] < len(stem) {
		tagPart = stem[loc[1]:]
	}

	// Check multi-word / CJK group names directly in stem (bracketed or anywhere for CJK).
	lowerStem := strings.ToLower(stem)
	for _, g := range []string{"Nekomoe kissaten", "VCB-Studio", "喵萌奶茶屋", "樱都字幕组", "桜都字幕组", "北宇治字幕组", "LoliHouse", "SweetSub", "Sakurato"} {
		if strings.Contains(lowerStem, strings.ToLower(g)) {
			return g
		}
	}

	// Tokenize tagPart by delimiters and inspect candidate group tokens.
	tokens := mwTokenSepRe.Split(tagPart, -1)
	for i := len(tokens) - 1; i >= 0; i-- {
		tok := strings.TrimSpace(tokens[i])
		if tok == "" {
			continue
		}
		if canonical, ok := movieWashTierSGroupSet[strings.ToLower(tok)]; ok {
			return canonical
		}
	}
	return ""
}

// ScoreMovieWashCandidate evaluates and populates Slot, HardGate, IsRemux/IsBluRayDisc,
// Score, and Breakdown on a MovieWashCandidate from filename + optional MediaStreams.
func ScoreMovieWashCandidate(c *MovieWashCandidate, streams []EmbyMediaStream) {
	if c == nil {
		return
	}
	normPath := normalizeSlashPath(c.FilePath)
	c.FilePath = normPath
	if c.FileName == "" {
		c.FileName = path.Base(normPath)
		if c.FileName == "." || c.FileName == "/" {
			c.FileName = c.Title
		}
	}
	if c.DirPath == "" {
		c.DirPath = normalizeDirPath(normPath)
	}

	// Extract probed stream info when streams are provided.
	var (
		probedVideoCodec string
		probedAudioCodec string
		probedMaxCh      int
		probedAudioCount int
		probedHDR10Plus  bool
		probedHLG        bool
		probedBit10      bool
		probedBit12      bool
		probedAtmos      bool
		probedDTSX       bool
		probedLossless   bool
		probedDDP        bool
	)
	for _, st := range streams {
		switch strings.ToLower(strings.TrimSpace(st.Type)) {
		case "video":
			if st.Width > c.Width {
				c.Width = st.Width
			}
			if st.Height > c.Height {
				c.Height = st.Height
			}
			if c.Bitrate == 0 && st.BitRate > 0 {
				c.Bitrate = st.BitRate
			}
			if probedVideoCodec == "" && strings.TrimSpace(st.Codec) != "" {
				probedVideoCodec = strings.ToLower(strings.TrimSpace(st.Codec))
			}
			vr := strings.ToLower(st.VideoRange + " " + st.DisplayTitle + " " + st.Title)
			if strings.Contains(vr, "dovi") || strings.Contains(vr, "dolby vision") || strings.Contains(vr, "dolbyvision") || mwDoViRe.MatchString(vr) {
				c.HasDoVi = true
			}
			if strings.Contains(vr, "hdr10+") || strings.Contains(vr, "hdr10plus") {
				probedHDR10Plus = true
				c.HasHDR = true
			} else if strings.Contains(vr, "hdr") {
				c.HasHDR = true
			}
			if strings.Contains(vr, "hlg") {
				probedHLG = true
			}
			if strings.Contains(vr, "12-bit") || strings.Contains(vr, "12bit") {
				probedBit12 = true
			} else if strings.Contains(vr, "10-bit") || strings.Contains(vr, "10bit") || strings.Contains(vr, "main 10") {
				probedBit10 = true
			}
		case "audio":
			probedAudioCount++
			codec := strings.ToLower(strings.TrimSpace(st.Codec))
			if probedAudioCodec == "" && codec != "" {
				probedAudioCodec = codec
			}
			meta := strings.ToLower(st.Codec + " " + st.DisplayTitle + " " + st.Title)
			if strings.Contains(meta, "atmos") {
				probedAtmos = true
			}
			if strings.Contains(meta, "dts:x") || strings.Contains(meta, "dts-x") {
				probedDTSX = true
			}
			if strings.Contains(meta, "truehd") || strings.Contains(meta, "dts-hd") || strings.Contains(meta, "pcm") || strings.Contains(meta, "mlp") {
				probedLossless = true
			}
			if strings.Contains(meta, "eac3") || strings.Contains(meta, "ddp") || strings.Contains(meta, "dd+") {
				probedDDP = true
			}
			if strings.Contains(meta, "7.1") {
				if probedMaxCh < 8 {
					probedMaxCh = 8
				}
			} else if strings.Contains(meta, "5.1") {
				if probedMaxCh < 6 {
					probedMaxCh = 6
				}
			}
		case "subtitle":
			lang := strings.ToLower(st.Language + " " + st.DisplayTitle + " " + st.Title)
			if strings.Contains(lang, "chi") || strings.Contains(lang, "zho") || strings.Contains(lang, "chs") || strings.Contains(lang, "cht") || strings.Contains(lang, "中") {
				c.HasChiSub = true
			}
			if strings.EqualFold(st.Codec, "ass") || strings.EqualFold(st.Codec, "ssa") || strings.Contains(lang, "特效") {
				c.HasASSSub = true
			}
		}
	}

	// Slot bucketing.
	c.Slot = ClassifyMovieResolutionSlot(c.Width, c.Height, c.Resolution, c.FilePath, c.FileName, c.SizeBytes)
	if c.Resolution == "" || strings.EqualFold(c.Resolution, "unknown") {
		switch c.Slot {
		case MovieSlot4K:
			c.Resolution = "2160p"
		case MovieSlot1080p:
			c.Resolution = "1080p"
		default:
			if mwRes720Re.MatchString(c.FileName) || c.Height >= 680 {
				c.Resolution = "720p"
			} else {
				c.Resolution = "SD"
			}
		}
	}

	// Hard-gate rejection check.
	if rejected, reason := detectMovieWashHardGate(c.FilePath, c.FileName); rejected {
		c.HardGateRejected = true
		c.HardGateReason = reason
	}

	// Tag inspection text (prefer filename so folder name doesn't leak tags, except BDMV path check).
	tagText := c.FileName
	bd := MovieWashScoreBreakdown{}

	// 1. Source tier.
	switch {
	case mwBluRayDiscRe.MatchString(c.FilePath) || mwBluRayDiscRe.MatchString(tagText):
		bd.SourceTier = "BluRay Disc"
		bd.SourceScore = 350
		c.IsBluRayDisc = true
		c.IsRemuxOrDisc = true
	case mwRemuxRe.MatchString(tagText):
		bd.SourceTier = "REMUX"
		bd.SourceScore = 320
		c.IsRemux = true
		c.IsRemuxOrDisc = true
	case mwBluRayEncRe.MatchString(tagText):
		bd.SourceTier = "BluRay"
		bd.SourceScore = 260
	case mwWebDLRe.MatchString(tagText):
		bd.SourceTier = "WEB-DL"
		bd.SourceScore = 200
		if mwPremiumWebRe.MatchString(tagText) {
			bd.PremiumWebBonus = 25
		}
	case mwWebRipRe.MatchString(tagText):
		bd.SourceTier = "WEBRip"
		bd.SourceScore = 140
	case mwHDTVRe.MatchString(tagText):
		bd.SourceTier = "HDTV"
		bd.SourceScore = 80
	case mwDVDRipRe.MatchString(tagText):
		bd.SourceTier = "DVDRip"
		bd.SourceScore = 30
	default:
		bd.SourceTier = "Unknown"
		bd.SourceScore = 0
	}

	// 2. Dynamic range (combine probed stream + filename).
	nameDoVi := mwDoViRe.MatchString(tagText)
	nameHDR10P := mwHDR10PRe.MatchString(tagText)
	nameHDR := mwHDRRe.MatchString(tagText)
	nameHLG := mwHLGRe.MatchString(tagText)

	hasDoVi := c.HasDoVi || nameDoVi
	hasHDR10P := probedHDR10Plus || nameHDR10P
	hasHDR := c.HasHDR || hasHDR10P || nameHDR
	hasHLG := probedHLG || nameHLG
	c.HasDoVi = hasDoVi
	c.HasHDR = hasHDR

	switch {
	case hasDoVi && hasHDR:
		bd.DynamicRange = "DoVi+HDR"
		bd.DynamicRangeScore = 180
	case hasDoVi:
		bd.DynamicRange = "DoVi"
		bd.DynamicRangeScore = 150
	case hasHDR10P:
		bd.DynamicRange = "HDR10+"
		bd.DynamicRangeScore = 130
	case hasHDR:
		bd.DynamicRange = "HDR10"
		bd.DynamicRangeScore = 100
	case hasHLG:
		bd.DynamicRange = "HLG"
		bd.DynamicRangeScore = 70
	default:
		bd.DynamicRange = "SDR"
		bd.DynamicRangeScore = 0
	}

	// 3. Video codec & bit depth.
	vcodec := strings.ToLower(strings.TrimSpace(fallbackString(probedVideoCodec, c.VideoCodec)))
	if vcodec == "" {
		switch {
		case mwAV1Re.MatchString(tagText):
			vcodec = "av1"
		case mwHEVCRe.MatchString(tagText):
			vcodec = "hevc"
		case mwH264Re.MatchString(tagText):
			vcodec = "h264"
		}
	}
	c.VideoCodec = vcodec
	switch vcodec {
	case "av1":
		bd.VideoCodec = "AV1"
		bd.VideoCodecScore = 85
	case "hevc", "h265":
		bd.VideoCodec = "HEVC"
		bd.VideoCodecScore = 80
	case "h264", "avc":
		bd.VideoCodec = "H264"
		bd.VideoCodecScore = 40
	default:
		bd.VideoCodec = strings.ToUpper(vcodec)
	}
	if probedBit12 || mw12BitRe.MatchString(tagText) {
		bd.BitDepthBonus = 25
	} else if probedBit10 || mw10BitRe.MatchString(tagText) {
		bd.BitDepthBonus = 15
	}

	// 4. Audio tier & channels.
	acodec := strings.ToLower(strings.TrimSpace(fallbackString(probedAudioCodec, c.AudioCodec)))
	c.AudioCodec = acodec
	hasTrueHD := strings.Contains(acodec, "truehd") || mwTrueHDRe.MatchString(tagText)
	hasAtmos := probedAtmos || strings.Contains(acodec, "atmos") || mwAtmosRe.MatchString(tagText)
	hasDTSX := probedDTSX || strings.Contains(acodec, "dts:x") || mwDTSXRe.MatchString(tagText)
	hasLossless := probedLossless || hasTrueHD || strings.Contains(acodec, "dts-hd") || strings.Contains(acodec, "mlp") || mwLosslessRe.MatchString(tagText)
	hasDDP := probedDDP || strings.Contains(acodec, "eac3") || strings.Contains(acodec, "ddp") || mwDDPRe.MatchString(tagText)
	hasSurround := hasDDP || strings.Contains(acodec, "dts") || strings.Contains(acodec, "flac") || strings.Contains(acodec, "ac3") || mwSurroundRe.MatchString(tagText)
	hasStereo := strings.Contains(acodec, "aac") || strings.Contains(acodec, "mp3") || mwAACRe.MatchString(tagText)

	switch {
	case (hasTrueHD && hasAtmos) || hasDTSX:
		bd.AudioTier = "TrueHD Atmos / DTS:X"
		bd.AudioScore = 100
	case hasLossless:
		bd.AudioTier = "Lossless HD"
		bd.AudioScore = 80
	case hasDDP && hasAtmos:
		bd.AudioTier = "DDP Atmos"
		bd.AudioScore = 65
	case hasSurround:
		bd.AudioTier = "Surround"
		bd.AudioScore = 45
	case hasStereo:
		bd.AudioTier = "Stereo"
		bd.AudioScore = 20
	default:
		bd.AudioTier = "Unknown"
	}

	if probedMaxCh >= 8 || mwCh71Re.MatchString(tagText) {
		bd.AudioChannelBonus = 20
	} else if probedMaxCh >= 6 || mwCh51Re.MatchString(tagText) {
		bd.AudioChannelBonus = 10
	}
	if probedAudioCount >= 2 || mwMultiAudRe.MatchString(tagText) {
		bd.MultiAudioBonus = 15
	}

	// 5. Subtitle & dubbing & edition bonuses.
	if c.HasASSSub || mwSpecSubRe.MatchString(tagText) {
		c.HasASSSub = true
		bd.SubtitleDubScore += 120
	}
	if c.HasChiSub || mwCNSubRe.MatchString(tagText) {
		c.HasChiSub = true
		bd.SubtitleDubScore += 80
	}
	if mwCNDubRe.MatchString(tagText) {
		bd.SubtitleDubScore += 50
	}
	if mwHKDubRe.MatchString(tagText) {
		bd.SubtitleDubScore += 50
	}
	if mwRepackRe.MatchString(tagText) {
		bd.SubtitleDubScore += 25
	}
	if mwSpecialEdRe.MatchString(tagText) {
		bd.SubtitleDubScore += 30
	}

	// 6. Tier-S release group bonus.
	if grp := matchTierSReleaseGroup(c.FileName); grp != "" {
		bd.ReleaseGroup = grp
		bd.ReleaseGroupScore = 150
	}

	total := bd.SourceScore +
		bd.PremiumWebBonus +
		bd.DynamicRangeScore +
		bd.VideoCodecScore +
		bd.BitDepthBonus +
		bd.AudioScore +
		bd.AudioChannelBonus +
		bd.MultiAudioBonus +
		bd.SubtitleDubScore +
		bd.ReleaseGroupScore

	if c.HardGateRejected {
		total = -10000
	}
	bd.Total = total
	c.Score = total
	c.Breakdown = bd
}

// CanChallengerWashInSlot enforces the strict anti-downgrade, REMUX-protection,
// hard-gate, and minimum upgrade delta rules when considering whether a new challenger
// may wash/evict an existing file in the SAME resolution slot.
func CanChallengerWashInSlot(existing, challenger MovieWashCandidate, cfg MovieWashConfig) (bool, string) {
	minDelta := cfg.MinUpgradeDelta
	if minDelta <= 0 {
		minDelta = DefaultMovieWashMinDelta
	}
	if challenger.HardGateRejected {
		return false, "硬性拦截拒绝洗版：" + challenger.HardGateReason
	}
	if existing.HardGateRejected {
		return true, "现有文件命中低质拦截规则，允许替换为合规版本"
	}
	if existing.Slot != "" && challenger.Slot != "" && existing.Slot != challenger.Slot {
		return false, fmt.Sprintf("跨分辨率槽位保护：%s 与 %s 双版本共存，禁止跨槽位洗版", existing.Slot, challenger.Slot)
	}
	if existing.IsRemuxOrDisc && !challenger.IsRemuxOrDisc {
		return false, "REMUX/原盘保护：禁止非 REMUX 版本洗版替换同槽位 REMUX/蓝光原盘"
	}
	if challenger.Score <= existing.Score {
		return false, fmt.Sprintf("防降级保护：候选评分(%d)未高于现有版本(%d)", challenger.Score, existing.Score)
	}
	delta := challenger.Score - existing.Score
	if delta < minDelta {
		return false, fmt.Sprintf("分差保护：候选分差(%d)低于最小洗版阈值(%d)", delta, minDelta)
	}
	return true, fmt.Sprintf("满足同槽位洗版条件：评分提升 +%d（%d -> %d）", delta, existing.Score, challenger.Score)
}

// compareSameSlotCandidates orders candidates in the same resolution slot best-first.
// Priority:
//  1. Non-rejected beats hard-gate rejected.
//  2. REMUX / BluRay Disc ALWAYS beats non-REMUX within the same slot (hard protection).
//  3. Higher quality Score.
//  4. Higher Bitrate (when both > 0 and distinct) / larger SizeBytes tie-breaker.
//  5. Deterministic ItemID / FilePath.
func compareSameSlotCandidates(a, b MovieWashCandidate) bool {
	if a.HardGateRejected != b.HardGateRejected {
		return !a.HardGateRejected
	}
	if a.IsRemuxOrDisc != b.IsRemuxOrDisc {
		return a.IsRemuxOrDisc
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.Bitrate > 0 && b.Bitrate > 0 && a.Bitrate != b.Bitrate {
		return a.Bitrate > b.Bitrate
	}
	if a.SizeBytes != b.SizeBytes {
		return a.SizeBytes > b.SizeBytes
	}
	if a.Bitrate != b.Bitrate {
		return a.Bitrate > b.Bitrate
	}
	if a.ItemID != b.ItemID {
		return a.ItemID < b.ItemID
	}
	return a.FilePath < b.FilePath
}

// ExtractMovieFolderName extracts the movie folder name (e.g. "爱宠大机密2 (2019) {tmdbid=412117}")
// used under /冗余数据/wash_backup/<movie_folder_name>/.
func ExtractMovieFolderName(filePath, title string, year int) string {
	dir := normalizeDirPath(filePath)
	if dir != "" {
		base := strings.TrimSpace(path.Base(dir))
		lower := strings.ToLower(base)
		if base != "" && base != "." && base != "/" &&
			lower != "movies" && lower != "movie" &&
			base != "电影" && base != "动画电影" && base != "华语电影" && base != "国产电影" && base != "外语电影" && base != "日韩电影" {
			return sanitizeRecycleFolderSegment(base)
		}
	}
	fallback := strings.TrimSpace(title)
	if fallback == "" {
		fallback = "unknown_movie"
	}
	if year > 0 && !strings.Contains(fallback, strconv.Itoa(year)) {
		fallback = fmt.Sprintf("%s (%d)", fallback, year)
	}
	return sanitizeRecycleFolderSegment(fallback)
}

func sanitizeRecycleFolderSegment(seg string) string {
	s := strings.TrimSpace(seg)
	s = strings.ReplaceAll(s, "\\", "_")
	s = strings.ReplaceAll(s, "/", "_")
	s = strings.ReplaceAll(s, "..", "_")
	if s == "" || s == "." {
		return "unknown_movie"
	}
	return s
}

// BuildMovieWashRecyclePath builds the safe recycle path /冗余数据/wash_backup/<movie_folder_name>/.
func BuildMovieWashRecyclePath(recycleRoot, movieFolderName string) string {
	root := normalizeSlashPath(strings.TrimSpace(recycleRoot))
	if root == "" {
		root = DefaultMovieWashRecycleRoot
	}
	root = "/" + strings.Trim(root, "/")
	folder := sanitizeRecycleFolderSegment(movieFolderName)
	return root + "/" + folder + "/"
}

// EvaluateMovieDualSlotWash evaluates all candidate files for a single Movie under Scheme 1:
//   - Keep at most 1 winner in the 4K slot (2160p) AND 1 winner in the 1080p slot.
//   - A movie with 1 best 4K + 1 best 1080p has 0 eviction candidates (LegalDualVersion = true).
//   - Any 2nd+ file in 4K, 2nd+ file in 1080p, or <=720p alongside 1080p/4K is marked for safe recycle.
//   - If ONLY <=720p files exist, keep the single best <=720p so the movie is never emptied.
func EvaluateMovieDualSlotWash(groupKey string, candidates []MovieWashCandidate, cfg MovieWashConfig) MovieDualWashEvaluation {
	minDelta := cfg.MinUpgradeDelta
	if minDelta <= 0 {
		minDelta = DefaultMovieWashMinDelta
	}
	recycleRoot := strings.TrimSpace(cfg.RecycleRoot)
	if recycleRoot == "" {
		recycleRoot = DefaultMovieWashRecycleRoot
	}

	eval := MovieDualWashEvaluation{
		GroupKey:   groupKey,
		TotalFiles: len(candidates),
		Kept:       make([]MovieWashCandidate, 0, 2),
		Evictions:  make([]MovieWashEviction, 0),
	}
	if len(candidates) == 0 {
		return eval
	}

	// Copy and ensure every candidate is scored/bucketed.
	items := make([]MovieWashCandidate, len(candidates))
	copy(items, candidates)
	for i := range items {
		if items[i].Slot == "" || (items[i].Score == 0 && items[i].Breakdown.SourceTier == "" && !items[i].HardGateRejected) {
			ScoreMovieWashCandidate(&items[i], nil)
		}
	}

	eval.TMDBID = items[0].TMDBID
	eval.Title = items[0].Title
	eval.Year = items[0].Year
	eval.LibraryID = items[0].LibraryID
	eval.LibraryName = items[0].LibraryName
	eval.MovieFolderName = ExtractMovieFolderName(items[0].FilePath, items[0].Title, items[0].Year)

	var slot4K, slot1080p, slotSub []MovieWashCandidate
	for _, c := range items {
		switch c.Slot {
		case MovieSlot4K:
			slot4K = append(slot4K, c)
		case MovieSlot1080p:
			slot1080p = append(slot1080p, c)
		default:
			slotSub = append(slotSub, c)
		}
	}

	addEviction := func(loser, winner MovieWashCandidate, reason string, belowDelta bool) {
		folderName := ExtractMovieFolderName(loser.FilePath, eval.Title, eval.Year)
		eval.Evictions = append(eval.Evictions, MovieWashEviction{
			Candidate:            loser,
			KeptWinnerItemID:     winner.ItemID,
			KeptWinnerFileName:   winner.FileName,
			KeptWinnerSlot:       winner.Slot,
			KeptWinnerScore:      winner.Score,
			ScoreDelta:           winner.Score - loser.Score,
			BelowMinUpgradeDelta: belowDelta,
			Reason:               reason,
			RecyclePath:          BuildMovieWashRecyclePath(recycleRoot, folderName),
			MovieFolderName:      folderName,
		})
	}

	evalSlot := func(slotName string, list []MovieWashCandidate) *MovieWashCandidate {
		if len(list) == 0 {
			return nil
		}
		sort.SliceStable(list, func(i, j int) bool {
			return compareSameSlotCandidates(list[i], list[j])
		})
		winner := list[0]
		eval.Kept = append(eval.Kept, winner)
		for _, loser := range list[1:] {
			delta := winner.Score - loser.Score
			var reason string
			var belowDelta bool
			switch {
			case loser.HardGateRejected:
				reason = fmt.Sprintf("%s 槽位淘汰低质拦截文件（%s），保留《%s》", slotName, loser.HardGateReason, winner.FileName)
			case winner.IsRemuxOrDisc && !loser.IsRemuxOrDisc:
				reason = fmt.Sprintf("REMUX/原盘保护：%s 槽位保留 %s（%d 分），同槽位非 REMUX 副本（%d 分）移入回收目录", slotName, winner.Breakdown.SourceTier, winner.Score, loser.Score)
			case delta >= minDelta:
				reason = fmt.Sprintf("同槽位画质洗版：%s 槽位保留更优版本（%d 分 vs %d 分，分差 +%d）", slotName, winner.Score, loser.Score, delta)
			case delta > 0:
				belowDelta = true
				reason = fmt.Sprintf("同槽位冗余副本（分差 +%d 低于阈值 %d）：%s 槽位保留评分更高版本（%d 分 vs %d 分）", delta, minDelta, slotName, winner.Score, loser.Score)
			default:
				belowDelta = true
				reason = fmt.Sprintf("同槽位同分冗余副本（%d 分 vs %d 分，建议核对音轨/版本差异）：按码率/体积保留更优版本", winner.Score, loser.Score)
			}
			addEviction(loser, winner, reason, belowDelta)
		}
		return &winner
	}

	eval.Winner4K = evalSlot(MovieSlot4K, slot4K)
	eval.Winner1080p = evalSlot(MovieSlot1080p, slot1080p)

	if len(slotSub) > 0 {
		if eval.Winner4K != nil || eval.Winner1080p != nil {
			// Whenever a valid 1080p OR 4K file exists, all <=720p files are evicted.
			ref := eval.Winner1080p
			if eval.Winner4K != nil {
				ref = eval.Winner4K
			}
			sort.SliceStable(slotSub, func(i, j int) bool {
				return compareSameSlotCandidates(slotSub[i], slotSub[j])
			})
			for _, sub := range slotSub {
				reason := fmt.Sprintf("低清淘汰：已存在 %s 高清槽位版本（%s），淘汰 <=720p/低清副本", ref.Slot, ref.FileName)
				addEviction(sub, *ref, reason, false)
			}
		} else {
			// Only sub-1080p files exist: keep single best so movie is never emptied.
			eval.WinnerSub1080p = evalSlot(MovieSlotSub1080p, slotSub)
		}
	}

	eval.LegalDualVersion = eval.Winner4K != nil && eval.Winner1080p != nil && len(eval.Evictions) == 0
	return eval
}

// buildMovieWashCandidateFromEmby converts an EmbyMediaItem (+ specific EmbyMediaSource)
// into a fully scored MovieWashCandidate.
func buildMovieWashCandidateFromEmby(it EmbyMediaItem, src *EmbyMediaSource) MovieWashCandidate {
	filePath := strings.TrimSpace(it.Path)
	var (
		sourceID        string
		sizeBytes       int64
		bitrate         int64
		streams         []EmbyMediaStream
		storageProvider string
	)
	if src != nil {
		sourceID = strings.TrimSpace(src.ID)
		if strings.TrimSpace(src.Path) != "" {
			filePath = strings.TrimSpace(src.Path)
		}
		sizeBytes = src.Size
		bitrate = src.Bitrate
		streams = src.Streams
		storageProvider = strings.ToLower(strings.TrimSpace(src.StorageProvider))
	} else if len(it.MediaSources) > 0 {
		s0 := it.MediaSources[0]
		sourceID = strings.TrimSpace(s0.ID)
		if filePath == "" {
			filePath = strings.TrimSpace(s0.Path)
		}
		sizeBytes = s0.Size
		bitrate = s0.Bitrate
		streams = s0.Streams
		storageProvider = strings.ToLower(strings.TrimSpace(s0.StorageProvider))
	}

	normPath := normalizeSlashPath(filePath)
	isSTRM := isSTRMPath(normPath)
	storage := StorageLocal
	switch {
	case isSTRM:
		storage = StorageCloud115STRM
	case strings.Contains(storageProvider, "115") || (src != nil && src.IsRemote):
		storage = StorageCloud115Direct
	case normPath == "":
		storage = StorageUnknown
	}

	itemID := it.ID
	if sourceID != "" && len(it.MediaSources) > 1 {
		itemID = it.ID + "#" + sourceID
	}

	var c115FileID, c115CID string
	if isSTRM && normPath != "" {
		c115FileID, c115CID = parse115MetadataFromSTRM(normPath)
	}

	tmdbStr := ""
	if n := parseTMDBIDFromText(normPath); n > 0 {
		tmdbStr = strconv.Itoa(n)
	} else if n := extractTMDBID(it.ProviderIDs); n > 0 {
		tmdbStr = strconv.Itoa(n)
	}

	cand := MovieWashCandidate{
		ItemID:         itemID,
		SourceID:       sourceID,
		Title:          it.Name,
		Year:           it.ProductionYear,
		TMDBID:         tmdbStr,
		LibraryID:      it.LibraryID,
		LibraryName:    it.LibraryName,
		FileName:       path.Base(normPath),
		FilePath:       normPath,
		DirPath:        normalizeDirPath(normPath),
		IsSTRM:         isSTRM,
		StorageType:    storage,
		Cloud115FileID: c115FileID,
		Cloud115CID:    c115CID,
		Bitrate:        bitrate,
		SizeBytes:      sizeBytes,
	}
	ScoreMovieWashCandidate(&cand, streams)
	return cand
}

// buildMovieWashGroupKey prefers explicit {tmdbid=...} in the folder path so two
// distinct movies mis-scraped to the same ProviderId are never erroneously merged.
func buildMovieWashGroupKey(it EmbyMediaItem, filePath string) string {
	if n := parseTMDBIDFromText(filePath); n > 0 {
		return fmt.Sprintf("movie:tmdb:%d", n)
	}
	if n := extractTMDBID(it.ProviderIDs); n > 0 {
		return fmt.Sprintf("movie:tmdb:%d", n)
	}
	title := strings.ToLower(strings.TrimSpace(it.Name))
	if title == "" {
		return ""
	}
	return fmt.Sprintf("movie:title:%s:%d", title, it.ProductionYear)
}

// EvaluateMovieItemsDualSlotWash runs the dual-slot evaluator over a slice of EmbyMediaItems
// (strictly Movies; non-Movie items are ignored). Useful for both live FBZ scans and offline
// dry-run verification against exported snapshots.
func EvaluateMovieItemsDualSlotWash(items []EmbyMediaItem, cfg MovieWashConfig, evictionOnly bool) MovieDualWashPreviewResponse {
	minDelta := cfg.MinUpgradeDelta
	if minDelta <= 0 {
		minDelta = DefaultMovieWashMinDelta
	}
	recycleRoot := strings.TrimSpace(cfg.RecycleRoot)
	if recycleRoot == "" {
		recycleRoot = DefaultMovieWashRecycleRoot
	}
	cfg.MinUpgradeDelta = minDelta
	cfg.RecycleRoot = recycleRoot

	grouped := make(map[string][]MovieWashCandidate)
	libSet := make(map[string]struct{})

	for i := range items {
		it := items[i]
		if !strings.EqualFold(strings.TrimSpace(it.Type), "Movie") {
			continue
		}
		if strings.TrimSpace(it.LibraryName) != "" {
			libSet[it.LibraryName] = struct{}{}
		}
		if len(it.MediaSources) <= 1 {
			var srcPtr *EmbyMediaSource
			if len(it.MediaSources) == 1 {
				srcPtr = &it.MediaSources[0]
			}
			cand := buildMovieWashCandidateFromEmby(it, srcPtr)
			gk := buildMovieWashGroupKey(it, cand.FilePath)
			if gk == "" {
				continue
			}
			grouped[gk] = append(grouped[gk], cand)
			continue
		}
		for idx := range it.MediaSources {
			src := it.MediaSources[idx]
			cand := buildMovieWashCandidateFromEmby(it, &src)
			if src.ID == "" {
				cand.ItemID = fmt.Sprintf("%s#src%d", it.ID, idx)
			}
			gk := buildMovieWashGroupKey(it, cand.FilePath)
			if gk == "" {
				continue
			}
			grouped[gk] = append(grouped[gk], cand)
		}
	}

	scannedLibs := make([]string, 0, len(libSet))
	for name := range libSet {
		scannedLibs = append(scannedLibs, name)
	}
	sort.Strings(scannedLibs)

	keys := make([]string, 0, len(grouped))
	for k := range grouped {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	resp := MovieDualWashPreviewResponse{
		Status:           "success",
		ScannedLibraries: scannedLibs,
		TotalMovies:      len(keys),
		MinUpgradeDelta:  minDelta,
		RecycleRoot:      recycleRoot,
		Movies:           make([]MovieDualWashEvaluation, 0),
	}

	for _, gk := range keys {
		cands := grouped[gk]
		if len(cands) < 2 {
			continue
		}
		resp.MultiVersionMovies++
		eval := EvaluateMovieDualSlotWash(gk, cands, cfg)
		if eval.LegalDualVersion {
			resp.LegalDualVersionCount++
		}
		if len(eval.Evictions) > 0 {
			resp.EvictionMovieCount++
			resp.EvictionFileCount += len(eval.Evictions)
			for _, ev := range eval.Evictions {
				resp.ReclaimableBytes += ev.Candidate.SizeBytes
			}
		}
		if !evictionOnly || len(eval.Evictions) > 0 {
			resp.Movies = append(resp.Movies, eval)
		}
	}

	return resp
}

func isMovieLibraryFolder(lib EmbyLibrary, includeAdult bool) bool {
	if !includeAdult {
		if lib.IsAdult {
			return false
		}
		if _, adult := movieWashAdultLibNames[strings.ToLower(strings.TrimSpace(lib.Name))]; adult {
			return false
		}
	}
	ct := strings.ToLower(strings.TrimSpace(lib.CollectionType))
	if ct != "" && ct != "movies" && ct != "movie" {
		return false
	}
	return true
}

// PreviewMovieDualWash scans FBZ/Emby movie libraries strictly read-only and evaluates
// 1080p + 4K dual-slot coexistence and per-tier wash evictions.
func (s *Service) PreviewMovieDualWash(ctx context.Context, req MovieDualWashPreviewRequest) (MovieDualWashPreviewResponse, error) {
	if s.emby == nil || !s.emby.Configured() {
		return MovieDualWashPreviewResponse{}, fmt.Errorf("%w: emby/fbz client is required for movie dual wash preview", ErrDependencyNotConfigured)
	}

	cfg := DefaultMovieWashConfig()
	if req.MinUpgradeDelta > 0 {
		cfg.MinUpgradeDelta = req.MinUpgradeDelta
	}
	if strings.TrimSpace(req.RecycleRoot) != "" {
		cfg.RecycleRoot = strings.TrimSpace(req.RecycleRoot)
	}

	idFilter := make(map[string]struct{}, len(req.LibraryIDs))
	for _, id := range req.LibraryIDs {
		if t := strings.TrimSpace(id); t != "" {
			idFilter[t] = struct{}{}
		}
	}
	nameFilter := make(map[string]struct{}, len(req.LibraryNames))
	for _, name := range req.LibraryNames {
		if t := strings.ToLower(strings.TrimSpace(name)); t != "" {
			nameFilter[t] = struct{}{}
		}
	}

	folders, fErr := s.emby.GetVirtualFolders(ctx)
	var targetLibs []EmbyLibrary
	if fErr == nil && len(folders) > 0 {
		for _, vf := range folders {
			if len(idFilter) > 0 {
				if _, ok := idFilter[vf.ID]; !ok {
					continue
				}
			}
			if len(nameFilter) > 0 {
				if _, ok := nameFilter[strings.ToLower(strings.TrimSpace(vf.Name))]; !ok {
					continue
				}
			}
			if len(idFilter) == 0 && len(nameFilter) == 0 && !isMovieLibraryFolder(vf, req.IncludeAdult) {
				continue
			}
			targetLibs = append(targetLibs, vf)
		}
	}

	var (
		allMovies   []EmbyMediaItem
		scannedLibs []string
	)
	if len(targetLibs) == 0 && (fErr != nil || len(folders) == 0) {
		q := EmbyItemQuery{IncludeTypes: []string{"Movie"}, Recursive: true}
		if err := s.forEachEmbyItemPage(ctx, q, func(page []EmbyMediaItem) error {
			allMovies = append(allMovies, page...)
			return nil
		}); err != nil {
			return MovieDualWashPreviewResponse{}, fmt.Errorf("list movies for dual wash: %w", err)
		}
	} else {
		for _, lib := range targetLibs {
			if lib.Name != "" {
				scannedLibs = append(scannedLibs, lib.Name)
			}
			q := EmbyItemQuery{
				ParentID:     lib.ID,
				IncludeTypes: []string{"Movie"},
				Recursive:    true,
			}
			if err := s.forEachEmbyItemPage(ctx, q, func(page []EmbyMediaItem) error {
				for i := range page {
					if page[i].LibraryID == "" {
						page[i].LibraryID = lib.ID
					}
					if page[i].LibraryName == "" {
						page[i].LibraryName = lib.Name
					}
					allMovies = append(allMovies, page[i])
				}
				return nil
			}); err != nil {
				return MovieDualWashPreviewResponse{}, fmt.Errorf("list movies in library %s: %w", lib.Name, err)
			}
		}
	}

	res := EvaluateMovieItemsDualSlotWash(allMovies, cfg, req.EvictionOnly)
	if len(scannedLibs) > 0 {
		sort.Strings(scannedLibs)
		res.ScannedLibraries = scannedLibs
	}
	return res, nil
}

// ExecuteMovieDualWash previews (dry_run=true by default) or safely recycles evicted
// 115 movie files into /冗余数据/wash_backup/<movie_folder_name>/ via MoveFile.
// It NEVER permanently deletes any file (never calls DeleteFile).
func (s *Service) ExecuteMovieDualWash(ctx context.Context, req MovieDualWashExecuteRequest) (MovieDualWashExecuteResponse, error) {
	dryRun := boolPtrVal(req.DryRun, true)
	if !dryRun && !req.Confirm {
		return MovieDualWashExecuteResponse{}, ErrConfirmationRequired
	}
	if s.dryRun {
		dryRun = true
	}

	recycleRoot := strings.TrimSpace(req.RecycleRoot)
	if recycleRoot == "" {
		recycleRoot = DefaultMovieWashRecycleRoot
	}
	recycleRoot = "/" + strings.Trim(normalizeSlashPath(recycleRoot), "/")
	if !strings.HasPrefix(recycleRoot, "/冗余数据/") && recycleRoot != "/冗余数据" {
		return MovieDualWashExecuteResponse{}, fmt.Errorf("%w: recycle_root must stay under /冗余数据/", ErrInvalidArgument)
	}

	maxBatch := req.MaxBatch
	if maxBatch <= 0 {
		maxBatch = DefaultMovieWashMaxBatch
	}
	if maxBatch > MaxMovieWashMaxBatch {
		maxBatch = MaxMovieWashMaxBatch
	}

	preview, err := s.PreviewMovieDualWash(ctx, MovieDualWashPreviewRequest{
		LibraryIDs:      req.LibraryIDs,
		LibraryNames:    req.LibraryNames,
		IncludeAdult:    req.IncludeAdult,
		EvictionOnly:    true,
		MinUpgradeDelta: req.MinUpgradeDelta,
		RecycleRoot:     recycleRoot,
	})
	if err != nil {
		return MovieDualWashExecuteResponse{}, err
	}

	movieFilter := make(map[string]struct{}, len(req.MovieKeys))
	for _, k := range req.MovieKeys {
		if t := strings.TrimSpace(k); t != "" {
			movieFilter[t] = struct{}{}
		}
	}

	type pendingEviction struct {
		eval MovieDualWashEvaluation
		ev   MovieWashEviction
	}
	var pending []pendingEviction
	for _, eval := range preview.Movies {
		if len(movieFilter) > 0 {
			if _, ok := movieFilter[eval.GroupKey]; !ok {
				continue
			}
		}
		for _, ev := range eval.Evictions {
			pending = append(pending, pendingEviction{eval: eval, ev: ev})
		}
	}

	if !dryRun && len(pending) > 0 && (s.cloud115 == nil || !s.cloud115.Configured()) {
		return MovieDualWashExecuteResponse{}, fmt.Errorf("%w: cloud115 client is required to recycle evicted 115 files", ErrDependencyNotConfigured)
	}

	resp := MovieDualWashExecuteResponse{
		Status:                "success",
		DryRun:                dryRun,
		Confirmed:             req.Confirm,
		RecycleRoot:           recycleRoot,
		MaxBatch:              maxBatch,
		TotalMovies:           preview.TotalMovies,
		LegalDualVersionCount: preview.LegalDualVersionCount,
		TotalEvictionFiles:    len(pending),
		Actions:               make([]MovieDualWashActionResult, 0, min(len(pending), maxBatch)),
		ExecutedAt:            formatSQLiteTime(s.nowFn()),
	}

	folderCIDCache := make(map[string]string)
	refreshedItemIDs := make(map[string]struct{})
	var movedSTRMPaths []string

	for idx, item := range pending {
		if idx >= maxBatch {
			resp.RemainingCount = len(pending) - idx
			break
		}
		cand := item.ev.Candidate
		act := MovieDualWashActionResult{
			GroupKey:        item.eval.GroupKey,
			Title:           item.eval.Title,
			ItemID:          cand.ItemID,
			FileName:        cand.FileName,
			FilePath:        cand.FilePath,
			Slot:            cand.Slot,
			Score:           cand.Score,
			KeptWinnerScore: item.ev.KeptWinnerScore,
			Cloud115FileID:  cand.Cloud115FileID,
			RecyclePath:     item.ev.RecyclePath,
			Reason:          item.ev.Reason,
		}

		// Anti-downgrade / below-delta tie-break safety guard (applied in both dry-run and live execution
		// so dry-run preview mirrors live behavior 1:1).
		if item.ev.BelowMinUpgradeDelta && !req.AllowTieBreak {
			act.Status = "skipped"
			act.Reason = "已跳过（分差低于最小洗版阈值，需显式设置 allow_tie_break=true 才执行同分清理）：" + item.ev.Reason
			resp.Skipped++
			resp.Actions = append(resp.Actions, act)
			continue
		}

		if dryRun {
			act.Status = "previewed"
			resp.Previewed++
			resp.Actions = append(resp.Actions, act)
			continue
		}

		// Resolve real 115 file_id safely (exact filename match, never fall back to Emby item ID).
		fileID := strings.TrimSpace(cand.Cloud115FileID)
		if fileID == "" {
			resolvedID, rErr := s.resolve115FileIDForMovieWash(ctx, cand)
			if rErr != nil {
				act.Status = "failed"
				act.Error = rErr.Error()
				resp.Failed++
				resp.Actions = append(resp.Actions, act)
				continue
			}
			fileID = resolvedID
			act.Cloud115FileID = fileID
		}
		if fileID == "" {
			act.Status = "skipped"
			act.Error = ErrMissingCloud115FileID.Error()
			resp.Skipped++
			resp.Actions = append(resp.Actions, act)
			continue
		}

		// Ensure /冗余数据/wash_backup/<movie_folder_name> exists on 115.
		targetCID, cErr := s.ensure115PathCID(ctx, item.ev.RecyclePath, folderCIDCache)
		if cErr != nil {
			act.Status = "failed"
			act.Error = fmt.Sprintf("prepare recycle folder %s: %v", item.ev.RecyclePath, cErr)
			resp.Failed++
			resp.Actions = append(resp.Actions, act)
			continue
		}
		act.TargetCID = targetCID

		// Safe recycle ONLY via MoveFile (never DeleteFile!).
		if err := s.cloud115.MoveFile(ctx, fileID, targetCID); err != nil {
			act.Status = "failed"
			act.Error = fmt.Sprintf("move 115 file %s -> %s: %v", fileID, targetCID, err)
			resp.Failed++
			resp.Actions = append(resp.Actions, act)
			continue
		}

		act.Status = "moved"
		resp.Moved++
		resp.Actions = append(resp.Actions, act)

		baseItemID := strings.Split(cand.ItemID, "#")[0]
		if baseItemID != "" {
			refreshedItemIDs[baseItemID] = struct{}{}
		}
		if cand.IsSTRM && cand.FilePath != "" {
			movedSTRMPaths = append(movedSTRMPaths, cand.FilePath)
		}
	}

	if !dryRun && req.RefreshLibrary && resp.Moved > 0 {
		if s.emby != nil && s.emby.Configured() {
			for itemID := range refreshedItemIDs {
				if err := s.emby.RefreshItem(ctx, itemID); err == nil {
					resp.RefreshedItems++
				}
			}
		}
		if len(movedSTRMPaths) > 0 && s.cms != nil && s.cms.Configured() {
			if _, err := s.cms.RebuildSTRM(ctx, STRMRebuildRequest{
				Paths:  movedSTRMPaths,
				Reason: "movie_dual_wash_recycle",
			}); err == nil {
				resp.STRMRebuilt = true
			}
		}
	}

	if !dryRun && resp.Moved > 0 {
		affectedItemIDs := make([]string, 0, len(refreshedItemIDs))
		for itemID := range refreshedItemIDs {
			affectedItemIDs = append(affectedItemIDs, itemID)
		}
		sort.Strings(affectedItemIDs)
		s.NotifyMediaIngest(context.WithoutCancel(ctx), "movie_dual_wash", affectedItemIDs...)
	}

	return resp, nil
}

func (s *Service) resolve115FileIDForMovieWash(ctx context.Context, cand MovieWashCandidate) (string, error) {
	if s.cloud115 == nil || !s.cloud115.Configured() {
		return "", ErrDependencyNotConfigured
	}
	wantName := strings.ToLower(strings.TrimSpace(cand.FileName))
	wantStem := strings.ToLower(fileStem(cand.FileName))
	if wantName == "" {
		return "", ErrMissingCloud115FileID
	}

	queries := make([]string, 0, 3)
	addQuery := func(q string) {
		q = strings.TrimSpace(q)
		if q == "" {
			return
		}
		for _, existing := range queries {
			if strings.EqualFold(existing, q) {
				return
			}
		}
		queries = append(queries, q)
	}
	addQuery(fileStem(cand.FileName))
	addQuery(cand.Title)
	if runes := []rune(fileStem(cand.FileName)); len(runes) > 30 {
		addQuery(string(runes[:30]))
	}

	var lastErr error
	for _, query := range queries {
		files, err := s.cloud115.SearchFiles(ctx, query, "")
		if err != nil {
			lastErr = err
			continue
		}
		var exactMatches []Cloud115File
		for _, f := range files {
			if f.IsDir || strings.TrimSpace(f.FileID) == "" {
				continue
			}
			fname := strings.ToLower(strings.TrimSpace(f.Name))
			if fname == wantName || (cand.IsSTRM && strings.ToLower(fileStem(f.Name)) == wantStem) {
				exactMatches = append(exactMatches, f)
			}
		}
		if len(exactMatches) == 1 {
			return exactMatches[0].FileID, nil
		}
		if len(exactMatches) > 1 && cand.SizeBytes > 0 {
			var sizeMatched []Cloud115File
			for _, f := range exactMatches {
				if f.SizeBytes == cand.SizeBytes {
					sizeMatched = append(sizeMatched, f)
				}
			}
			if len(sizeMatched) == 1 {
				return sizeMatched[0].FileID, nil
			}
		}
	}
	if lastErr != nil {
		return "", fmt.Errorf("search 115 file %q: %w", cand.FileName, lastErr)
	}
	return "", fmt.Errorf("%w: could not uniquely match 115 file for %q", ErrMissingCloud115FileID, cand.FileName)
}

func (s *Service) ensure115PathCID(ctx context.Context, targetPath string, cache map[string]string) (string, error) {
	clean := strings.Trim(normalizeSlashPath(targetPath), "/")
	if clean == "" {
		return "0", nil
	}
	if cid, ok := cache[clean]; ok && cid != "" {
		return cid, nil
	}
	segments := strings.Split(clean, "/")
	currentCID := "0"
	prefix := ""
	creator, hasCreator := s.cloud115.(Cloud115FolderCreator)

	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		if prefix == "" {
			prefix = seg
		} else {
			prefix += "/" + seg
		}
		if cid, ok := cache[prefix]; ok && cid != "" {
			currentCID = cid
			continue
		}
		folders, err := s.cloud115.ListFolders(ctx, currentCID)
		if err != nil {
			return "", fmt.Errorf("list 115 folders under %s: %w", currentCID, err)
		}
		foundCID := ""
		for _, f := range folders {
			if strings.EqualFold(strings.TrimSpace(f.Name), seg) && strings.TrimSpace(f.CID) != "" {
				foundCID = strings.TrimSpace(f.CID)
				break
			}
		}
		if foundCID == "" {
			if !hasCreator {
				return "", fmt.Errorf("%w: 115 folder %q missing and client does not support CreateFolder", ErrDependencyNotConfigured, prefix)
			}
			createdCID, err := creator.CreateFolder(ctx, seg, currentCID)
			if err != nil {
				return "", fmt.Errorf("create 115 folder %q under %s: %w", seg, currentCID, err)
			}
			foundCID = strings.TrimSpace(createdCID)
		}
		if foundCID == "" {
			return "", fmt.Errorf("empty CID resolved for 115 folder %q", prefix)
		}
		cache[prefix] = foundCID
		currentCID = foundCID
	}
	return currentCID, nil
}

// ---------------- Movie Dual-Slot Wash HTTP Handlers ----------------

func (s *Service) handleMovieDualWashPreview(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	req := MovieDualWashPreviewRequest{
		LibraryIDs:      splitCSVQuery(q.Get("library_ids")),
		LibraryNames:    splitCSVQuery(q.Get("library_names")),
		IncludeAdult:    parseBoolQuery(q.Get("include_adult")),
		EvictionOnly:    parseBoolQuery(q.Get("eviction_only")),
		MinUpgradeDelta: parseIntQuery(r, "min_upgrade_delta", DefaultMovieWashMinDelta),
		RecycleRoot:     strings.TrimSpace(q.Get("recycle_root")),
	}
	res, err := s.PreviewMovieDualWash(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleMovieDualWashExecute(w http.ResponseWriter, r *http.Request) {
	var req MovieDualWashExecuteRequest
	if err := decodeOptionalJSON(r, &req); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := s.ExecuteMovieDualWash(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func splitCSVQuery(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
