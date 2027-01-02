package subscription

import (
	"fmt"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// DefaultExcludeKeywords are applied by built-in preset templates:
// multi-file disc directory fragments + gambling spam keywords.
var DefaultExcludeKeywords = []string{
	"/BDMV/",
	"/VIDEO_TS/",
	".m2ts",
	".vob",
	"澳门新葡京",
	"博彩",
	"性感荷官",
}

const maxRegexPatternLength = 512

var (
	discFragmentExtRe       = regexp.MustCompile(`(?i)\.(m2ts|vob|mpls|clpi|bdmv|ifo|bup)(\s|$|[^a-z0-9])`)
	discStreamFragmentExtRe = regexp.MustCompile(`(?i)\.(m2ts|vob|mpls|clpi|ifo|bup)(\s|$|[^a-z0-9])`)
	defaultCAMTSExcludeRe   = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【（/+])(cam|camrip|hdcam|hd-cam|telesync|hdts|hd-ts|tsrip|telecine|hdtc|hd-tc|tc|ts|dvdscr|screener|r5|r6)(?:$|[\s._\-\]\)】）/+])|(?:枪版|抢先版|偷拍版|tc版|ts版|清晰抢先)`)
	trailingMediaExtRe      = regexp.MustCompile(`(?i)\.(mkv|mp4|ts|avi|mov|iso|m2ts|rmvb|wmv|flv|webm)$`)
	standaloneBDMVTagRe     = regexp.MustCompile(`(?i)(?:^|[\s._\-\[\(【（/+])bdmv(?:$|[\s._\-\]\)】）/+])`)
	sizeStringRe            = regexp.MustCompile(`(?i)([0-9]+(?:\.[0-9]+)?)\s*(tb|tib|gb|gib|mb|mib|kb|kib|b)\b`)
	score2160Re       = regexp.MustCompile(`(?i)(2160p|4k|uhd)`)
	score1080Re       = regexp.MustCompile(`(?i)(1080p|1080i)`)
	score720Re        = regexp.MustCompile(`(?i)(720p)`)
	scoreRemuxRe      = regexp.MustCompile(`(?i)\bremux\b`)
	scoreBluRayRe     = regexp.MustCompile(`(?i)(blu-?ray|bdrip)`)
	scoreWebDLRe      = regexp.MustCompile(`(?i)(web-?dl|webrip)`)
	scoreDoViRe       = regexp.MustCompile(`(?i)(dovi|dolby[\s._-]*vision|\bdv\b)`)
	scoreHDRRe        = regexp.MustCompile(`(?i)(hdr10\+|hdr10|\bhdr\b)`)
	scoreHEVCRe       = regexp.MustCompile(`(?i)(hevc|[hx]\.?265)`)
	scoreAV1Re        = regexp.MustCompile(`(?i)\bav1\b`)
	scoreH264Re       = regexp.MustCompile(`(?i)(avc|[hx]\.?264)`)
	scoreCNSubRe      = regexp.MustCompile(`(?i)(中字|简繁|双语|简体|繁体|中英|国粤|特效字幕|\bchs\b|\bcht\b)`)
)

// CompiledRuleSummary exposes a JSON-serializable summary of a compiled rule.
type CompiledRuleSummary struct {
	Resolutions        []string `json:"resolutions"`
	HDRPreferred       []string `json:"hdr_preferred"`
	HDRExcluded        []string `json:"hdr_excluded"`
	CodecsPreferred    []string `json:"codecs_preferred"`
	CodecsExcluded     []string `json:"codecs_excluded"`
	MustInclude        []string `json:"must_include"`
	MustExclude        []string `json:"must_exclude"`
	IncludeRegex       string   `json:"include_regex"`
	ExcludeRegex       string   `json:"exclude_regex"`
	MinSizeGB          float64  `json:"min_size_gb"`
	MaxSizeGB          float64  `json:"max_size_gb"`
	AllowSingleISO     bool     `json:"allow_single_iso"`
	BlockDiscFragments bool     `json:"block_disc_fragments"`
	Valid              bool     `json:"valid"`
}

// CompiledRule is a validated, executable rule evaluator and scorer.
type CompiledRule struct {
	Summary     CompiledRuleSummary
	includeRes  []*regexp.Regexp
	excludeRes  []*regexp.Regexp
	resPatterns []tagPattern
	hdrPref     []tagPattern
	hdrExcl     []tagPattern
	codecPref   []tagPattern
	codecExcl   []tagPattern
	mustInclude []string
	mustExclude []string
}

type tagPattern struct {
	label string
	re    *regexp.Regexp
}

// MergeRuleConfigs merges a base rule (e.g. template) with override rule (e.g. subscription),
// keeping include regex patterns separate (AND semantics) and exclude regex patterns separate (OR semantics).
func MergeRuleConfigs(base RuleConfig, baseInc, baseExc string, over RuleConfig, overInc, overExc string) (RuleConfig, []string, []string) {
	out := base
	if len(over.Resolutions) > 0 {
		out.Resolutions = append([]string(nil), over.Resolutions...)
	}
	if len(over.HDRPreferred) > 0 {
		out.HDRPreferred = append([]string(nil), over.HDRPreferred...)
	}
	if len(over.HDRExcluded) > 0 {
		out.HDRExcluded = append([]string(nil), over.HDRExcluded...)
	}
	if len(over.CodecsPreferred) > 0 {
		out.CodecsPreferred = append([]string(nil), over.CodecsPreferred...)
	}
	if len(over.CodecsExcluded) > 0 {
		out.CodecsExcluded = append([]string(nil), over.CodecsExcluded...)
	}
	if len(over.MustInclude) > 0 {
		out.MustInclude = mergeTokens(out.MustInclude, over.MustInclude)
	}
	if len(over.MustExclude) > 0 {
		out.MustExclude = mergeTokens(out.MustExclude, over.MustExclude)
	}
	if over.MinSizeGB > 0 {
		out.MinSizeGB = over.MinSizeGB
	}
	if over.MaxSizeGB > 0 {
		out.MaxSizeGB = over.MaxSizeGB
	}
	if over.AllowSingleISO != nil {
		v := *over.AllowSingleISO
		out.AllowSingleISO = &v
	}
	if over.BlockDiscFragments != nil {
		v := *over.BlockDiscFragments
		out.BlockDiscFragments = &v
	}

	incPatterns := collectRegexPatterns(baseInc, base.IncludeRegex, overInc, over.IncludeRegex)
	excPatterns := collectRegexPatterns(baseExc, base.ExcludeRegex, overExc, over.ExcludeRegex)
	out.IncludeRegex = ""
	out.ExcludeRegex = ""
	return out, incPatterns, excPatterns
}

// CompileRule validates and compiles structured RuleConfig + top-level regex overrides.
func CompileRule(cfg RuleConfig, includeRegex, excludeRegex string) (*CompiledRule, error) {
	return CompileRulePatterns(
		cfg,
		collectRegexPatterns(cfg.IncludeRegex, includeRegex),
		collectRegexPatterns(cfg.ExcludeRegex, excludeRegex),
	)
}

// CompileRulePatterns validates and compiles structured RuleConfig plus explicit lists of
// include patterns (AND semantics: all must match) and exclude patterns (OR semantics: any match rejects).
func CompileRulePatterns(cfg RuleConfig, includePatterns, excludePatterns []string) (*CompiledRule, error) {
	allowISO := true
	if cfg.AllowSingleISO != nil {
		allowISO = *cfg.AllowSingleISO
	}
	blockDisc := true
	if cfg.BlockDiscFragments != nil {
		blockDisc = *cfg.BlockDiscFragments
	}
	if cfg.MinSizeGB < 0 || cfg.MaxSizeGB < 0 {
		return nil, fmt.Errorf("%w: 文件体积范围不能为负数", ErrInvalidRule)
	}
	if cfg.MinSizeGB > 0 && cfg.MaxSizeGB > 0 && cfg.MinSizeGB > cfg.MaxSizeGB {
		return nil, fmt.Errorf("%w: 最小体积 (%.2f GB) 不能大于最大体积 (%.2f GB)", ErrInvalidRule, cfg.MinSizeGB, cfg.MaxSizeGB)
	}

	incList := collectRegexPatterns(append([]string{cfg.IncludeRegex}, includePatterns...)...)
	excList := collectRegexPatterns(append([]string{cfg.ExcludeRegex}, excludePatterns...)...)

	incRes := make([]*regexp.Regexp, 0, len(incList))
	for _, pat := range incList {
		re, err := compileUserRegex("include_regex", pat)
		if err != nil {
			return nil, err
		}
		if re != nil {
			incRes = append(incRes, re)
		}
	}
	excRes := make([]*regexp.Regexp, 0, len(excList))
	for _, pat := range excList {
		re, err := compileUserRegex("exclude_regex", pat)
		if err != nil {
			return nil, err
		}
		if re != nil {
			excRes = append(excRes, re)
		}
	}

	resolutions := cleanTokens(cfg.Resolutions)
	hdrPref := cleanTokens(cfg.HDRPreferred)
	hdrExcl := cleanTokens(cfg.HDRExcluded)
	codecPref := cleanTokens(cfg.CodecsPreferred)
	codecExcl := cleanTokens(cfg.CodecsExcluded)
	mustInc := cleanTokens(cfg.MustInclude)
	mustExc := cleanTokens(cfg.MustExclude)

	cr := &CompiledRule{
		Summary: CompiledRuleSummary{
			Resolutions:        resolutions,
			HDRPreferred:       hdrPref,
			HDRExcluded:        hdrExcl,
			CodecsPreferred:    codecPref,
			CodecsExcluded:     codecExcl,
			MustInclude:        mustInc,
			MustExclude:        mustExc,
			IncludeRegex:       strings.Join(incList, " && "),
			ExcludeRegex:       strings.Join(excList, " | "),
			MinSizeGB:          cfg.MinSizeGB,
			MaxSizeGB:          cfg.MaxSizeGB,
			AllowSingleISO:     allowISO,
			BlockDiscFragments: blockDisc,
			Valid:              true,
		},
		includeRes:  incRes,
		excludeRes:  excRes,
		resPatterns: buildTagPatterns(resolutions),
		hdrPref:     buildTagPatterns(hdrPref),
		hdrExcl:     buildTagPatterns(hdrExcl),
		codecPref:   buildTagPatterns(codecPref),
		codecExcl:   buildTagPatterns(codecExcl),
		mustInclude: mustInc,
		mustExclude: mustExc,
	}
	return cr, nil
}

// Evaluate checks one sample/candidate against the compiled rule and scores quality.
func (r *CompiledRule) Evaluate(sample RuleTestSample) RuleEvalResult {
	title := strings.TrimSpace(sample.Title)
	filename := strings.TrimSpace(sample.Filename)
	combined := title
	if filename != "" && !strings.Contains(strings.ToLower(combined), strings.ToLower(filename)) {
		if combined != "" {
			combined = combined + " " + filename
		} else {
			combined = filename
		}
	}
	sizeGB := sample.SizeGB
	if sizeGB <= 0 && sample.SizeBytes > 0 {
		sizeGB = float64(sample.SizeBytes) / (1024 * 1024 * 1024)
	}
	sizeGB = math.Round(sizeGB*100) / 100

	res := RuleEvalResult{
		Title:       title,
		Filename:    filename,
		SizeGB:      sizeGB,
		Matched:     false,
		MatchedTags: []string{},
		Score:       0,
	}
	if combined == "" {
		res.RejectReason = "候选标题与文件名为空"
		return res
	}

	lower := strings.ToLower(combined)
	normPath := strings.ReplaceAll(lower, "\\", "/")
	singleISO := isSingleISOFile(title, filename)

	// 1. Multi-file disc directory fragments protection (must NEVER falsely kill a single-file .iso like Movie.2024.2160p.UHD.BluRay.DIY.BDMV.iso).
	if r.Summary.BlockDiscFragments {
		if fragReason := detectDiscFragment(normPath, singleISO); fragReason != "" {
			res.RejectReason = fragReason
			return res
		}
	}

	// 2. Single-file .iso policy check.
	if singleISO {
		if !r.Summary.AllowSingleISO {
			res.RejectReason = "规则配置禁止单文件 ISO 原盘"
			return res
		}
		res.MatchedTags = append(res.MatchedTags, "SingleISO")
	}

	// 3. Must-exclude keywords (respecting single-file .iso exemption for /BDMV/ or /VIDEO_TS/ fragments).
	for _, kw := range r.mustExclude {
		kwLower := strings.ToLower(kw)
		if kwLower == "" {
			continue
		}
		if singleISO && isDiscDirKeyword(kwLower) && !strings.Contains(normPath, "/bdmv/") && !strings.Contains(normPath, "/video_ts/") {
			continue
		}
		if strings.Contains(normPath, kwLower) || strings.Contains(lower, kwLower) {
			res.RejectReason = fmt.Sprintf("命中排除词: %s", kw)
			return res
		}
	}

	// 4. Exclude regex (OR semantics: any match rejects).
	for _, re := range r.excludeRes {
		if re.MatchString(combined) {
			res.RejectReason = "命中排除正则 (exclude_regex)"
			return res
		}
	}

	// 5. Excluded HDR / Codec tags.
	for _, p := range r.hdrExcl {
		if p.re.MatchString(combined) {
			res.RejectReason = fmt.Sprintf("命中排除 HDR 标签: %s", p.label)
			return res
		}
	}
	for _, p := range r.codecExcl {
		if p.re.MatchString(combined) {
			res.RejectReason = fmt.Sprintf("命中排除编码标签: %s", p.label)
			return res
		}
	}

	// 6. Size range check (only enforced when candidate provides size > 0).
	if sizeGB > 0 {
		if r.Summary.MinSizeGB > 0 && sizeGB < r.Summary.MinSizeGB {
			res.RejectReason = fmt.Sprintf("体积 %.2f GB 小于最小限制 %.2f GB", sizeGB, r.Summary.MinSizeGB)
			return res
		}
		if r.Summary.MaxSizeGB > 0 && sizeGB > r.Summary.MaxSizeGB {
			res.RejectReason = fmt.Sprintf("体积 %.2f GB 超过最大限制 %.2f GB", sizeGB, r.Summary.MaxSizeGB)
			return res
		}
	}

	// 7. Must-include keywords (all required).
	for _, kw := range r.mustInclude {
		if !strings.Contains(lower, strings.ToLower(kw)) {
			res.RejectReason = fmt.Sprintf("缺少必含词: %s", kw)
			return res
		}
		res.MatchedTags = appendUniqueTag(res.MatchedTags, kw)
	}

	// 8. Include regex (AND semantics: every configured include regex must match).
	for _, re := range r.includeRes {
		if !re.MatchString(combined) {
			res.RejectReason = "未命中包含正则 (include_regex)"
			return res
		}
	}

	// 9. Target resolutions (at least one must match when configured).
	if len(r.resPatterns) > 0 {
		matchedRes := false
		for _, p := range r.resPatterns {
			if p.re.MatchString(combined) {
				matchedRes = true
				res.MatchedTags = appendUniqueTag(res.MatchedTags, p.label)
			}
		}
		if !matchedRes {
			res.RejectReason = fmt.Sprintf("未命中目标分辨率 (%s)", strings.Join(r.Summary.Resolutions, "/"))
			return res
		}
	}

	// 10. Passed all filters: detect quality tags and compute score.
	res.Matched = true
	score := 10

	// Resolution score
	switch {
	case score2160Re.MatchString(combined):
		score += 40
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "2160p")
	case score1080Re.MatchString(combined):
		score += 28
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "1080p")
	case score720Re.MatchString(combined):
		score += 12
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "720p")
	}

	// Source / container quality score
	switch {
	case singleISO:
		score += 32
	case scoreRemuxRe.MatchString(combined):
		score += 30
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "REMUX")
	case scoreBluRayRe.MatchString(combined):
		score += 22
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "BluRay")
	case scoreWebDLRe.MatchString(combined):
		score += 16
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "WEB-DL")
	}

	// HDR / DoVi score
	if scoreDoViRe.MatchString(combined) {
		score += 12
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "DoVi")
	}
	if scoreHDRRe.MatchString(combined) {
		score += 8
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "HDR")
	}

	// Codec score
	if scoreHEVCRe.MatchString(combined) {
		score += 6
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "HEVC")
	} else if scoreAV1Re.MatchString(combined) {
		score += 6
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "AV1")
	} else if scoreH264Re.MatchString(combined) {
		score += 3
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "H264")
	}

	// Chinese subtitle / audio bonus
	if scoreCNSubRe.MatchString(combined) {
		score += 10
		res.MatchedTags = appendUniqueTag(res.MatchedTags, "中字")
	}

	// Preferred HDR / Codec boosts from rule config
	for _, p := range r.hdrPref {
		if p.re.MatchString(combined) {
			score += 5
			res.MatchedTags = appendUniqueTag(res.MatchedTags, p.label)
		}
	}
	for _, p := range r.codecPref {
		if p.re.MatchString(combined) {
			score += 4
			res.MatchedTags = appendUniqueTag(res.MatchedTags, p.label)
		}
	}

	res.Score = score
	return res
}

// ParseSizeToGB parses human-readable sizes like "42.5 GB", "850 MB", "1.2 TB" into GB.
func ParseSizeToGB(raw string) float64 {
	m := sizeStringRe.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 3 {
		return 0
	}
	val, err := strconv.ParseFloat(m[1], 64)
	if err != nil || val <= 0 {
		return 0
	}
	switch strings.ToLower(m[2]) {
	case "tb", "tib":
		return math.Round(val*1024*100) / 100
	case "gb", "gib":
		return math.Round(val*100) / 100
	case "mb", "mib":
		return math.Round((val/1024)*100) / 100
	case "kb", "kib":
		return math.Round((val/(1024*1024))*100) / 100
	default:
		return math.Round((val/(1024*1024*1024))*100) / 100
	}
}

// IsCAMOrTSRelease reports whether a release title or filename indicates a CAM/TS/TC
// recording. Trailing container extensions (such as ".ts") are stripped first so
// transport-stream files are not mistaken for Telesync releases, and DTS is unaffected.
func IsCAMOrTSRelease(title, filename string) bool {
	check := func(raw string) bool {
		s := strings.TrimSpace(raw)
		if s == "" {
			return false
		}
		s = trailingMediaExtRe.ReplaceAllString(s, "")
		return defaultCAMTSExcludeRe.MatchString(s)
	}
	return check(filename) || check(title)
}

// IsGapQualityAllowed checks CAM/TS exclusion, disc fragment blocking (preserving
// single-file .iso releases), and an optional compiled subscription rule.
func IsGapQualityAllowed(title, filename string, compiled *CompiledRule) bool {
	if IsCAMOrTSRelease(title, filename) {
		return false
	}
	singleISO := isSingleISOFile(title, filename)
	norm := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(title+" "+filename), "\\", "/"))
	if detectDiscFragment(norm, singleISO) != "" {
		return false
	}
	if !singleISO && standaloneBDMVTagRe.MatchString(norm) {
		return false
	}
	if compiled != nil {
		eval := compiled.Evaluate(RuleTestSample{Title: title, Filename: filename})
		if !eval.Matched {
			return false
		}
	}
	return true
}

func isSingleISOFile(title, filename string) bool {
	isValidISOText := func(s string, strictFilename bool) bool {
		s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
		if s == "" {
			return false
		}
		lower := strings.ToLower(s)
		if strings.Contains(lower, "/bdmv/") || strings.HasPrefix(lower, "bdmv/") || strings.HasSuffix(lower, "/bdmv") {
			return false
		}
		if strings.Contains(lower, "/video_ts/") || strings.HasPrefix(lower, "video_ts/") || strings.HasSuffix(lower, "/video_ts") {
			return false
		}
		if discStreamFragmentExtRe.MatchString(lower) {
			return false
		}
		base := path.Base(lower)
		if strictFilename {
			return strings.HasSuffix(base, ".iso")
		}
		if strings.HasSuffix(lower, ".iso") || strings.HasSuffix(base, ".iso") {
			return true
		}
		return strings.Contains(lower, ".iso ") || strings.HasSuffix(strings.TrimRight(lower, ")]】）"), ".iso")
	}
	if strings.TrimSpace(filename) != "" {
		return isValidISOText(filename, true)
	}
	return isValidISOText(title, false)
}

func detectDiscFragment(normPath string, singleISO bool) string {
	// Always block explicit disc directory paths like /BDMV/ or /VIDEO_TS/.
	if strings.Contains(normPath, "/bdmv/") || strings.HasPrefix(normPath, "bdmv/") || strings.HasSuffix(normPath, "/bdmv") {
		return "命中多文件原盘目录碎片屏蔽规则 (/BDMV/)"
	}
	if strings.Contains(normPath, "/video_ts/") || strings.HasPrefix(normPath, "video_ts/") || strings.HasSuffix(normPath, "/video_ts") {
		return "命中多文件原盘目录碎片屏蔽规则 (/VIDEO_TS/)"
	}
	// Single-file .iso without disc directory separators is explicitly allowed even if "BDMV" appears in the filename.
	if singleISO {
		return ""
	}
	if m := discFragmentExtRe.FindStringSubmatch(normPath); len(m) >= 2 {
		return fmt.Sprintf("命中原盘碎片文件后缀屏蔽规则 (.%s)", strings.ToLower(m[1]))
	}
	return ""
}

func isDiscDirKeyword(kwLower string) bool {
	return kwLower == "/bdmv/" || kwLower == "/video_ts/" || kwLower == `\bdmv\` || kwLower == `\video_ts\`
}

func compileUserRegex(field, pattern string) (*regexp.Regexp, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil, nil
	}
	if len(pattern) > maxRegexPatternLength {
		return nil, fmt.Errorf("%w: %s 长度超过 %d 字符上限", ErrInvalidRule, field, maxRegexPatternLength)
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("%w: %s 正则表达式语法无效: %v", ErrInvalidRule, field, err)
	}
	return re, nil
}

func collectRegexPatterns(patterns ...string) []string {
	parts := make([]string, 0, len(patterns))
	seen := make(map[string]struct{}, len(patterns))
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		parts = append(parts, p)
	}
	return parts
}

func cleanTokens(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, item := range in {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func mergeTokens(base, extra []string) []string {
	combined := make([]string, 0, len(base)+len(extra))
	combined = append(combined, base...)
	combined = append(combined, extra...)
	return cleanTokens(combined)
}

func buildTagPatterns(tokens []string) []tagPattern {
	out := make([]tagPattern, 0, len(tokens))
	for _, tok := range tokens {
		pat := tokenToPattern(tok)
		if re, err := regexp.Compile(pat); err == nil {
			out = append(out, tagPattern{label: tok, re: re})
		}
	}
	return out
}

func tokenToPattern(tok string) string {
	switch strings.ToLower(strings.TrimSpace(tok)) {
	case "4k", "2160p", "uhd":
		return `(?i)(2160p|\b4k\b|\buhd\b)`
	case "1080p":
		return `(?i)(1080p|1080i)`
	case "720p":
		return `(?i)(720p)`
	case "dovi", "dv", "dolby vision", "dolbyvision":
		return `(?i)(dovi|dolby[\s._-]*vision|\bdv\b)`
	case "hdr10+":
		return `(?i)(hdr10\+)`
	case "hdr", "hdr10":
		return `(?i)(hdr10\+?|(?:\bhdr\b))`
	case "hevc", "h265", "h.265", "x265":
		return `(?i)(hevc|[hx]\.?265)`
	case "avc", "h264", "h.264", "x264":
		return `(?i)(avc|[hx]\.?264)`
	case "remux":
		return `(?i)\bremux\b`
	case "bluray", "blu-ray":
		return `(?i)(blu-?ray|bdrip)`
	case "web-dl", "webdl":
		return `(?i)(web-?dl|webrip)`
	default:
		return `(?i)` + regexp.QuoteMeta(tok)
	}
}

func appendUniqueTag(tags []string, tag string) []string {
	for _, existing := range tags {
		if strings.EqualFold(existing, tag) {
			return tags
		}
	}
	return append(tags, tag)
}
