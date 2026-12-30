package coverstudio

import (
	"fmt"
	"image/color"
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultMPSettings returns the exact MoviePilot default_form_model() settings.
func DefaultMPSettings() MPSettings {
	return MPSettings{
		Enabled:                      true,
		UpdateNow:                    false,
		TransferMonitor:              true,
		Notify:                       false,
		Cron:                         "",
		RotateStyle:                  false,
		Delay:                        60,
		SelectedServers:              []string{},
		IncludeLibraries:             []string{},
		SortBy:                       "Random",
		TitleConfig:                  "",
		CoverStyle:                   "animated_1",
		CoverStyleBase:               "static_1",
		CoverStyleVariant:            "animated",
		ZhFontPreset:                 "auto",
		EnFontPreset:                 "auto",
		ZhFontCustom:                 "",
		EnFontCustom:                 "",
		ZhFontSize:                   nil,
		EnFontSize:                   nil,
		ZhFontOffset:                 nil,
		TitleSpacing:                 nil,
		EnLineSpacing:                nil,
		ZhLetterSpacing:              nil,
		EnLetterSpacing:              nil,
		BlurSize:                     50,
		ColorRatio:                   0.8,
		TitleScale:                   1.0,
		UsePrimary:                   UsePrimaryAuto,
		Resolution:                   "720p",
		BgColorMode:                  "auto",
		CustomBgColor:                "",
		AnimationDuration:            12,
		AnimationFPS:                 15,
		AnimationResolution:          "400x225",
		AnimationReduceColors:        "medium",
		AnimationImageCount:          6,
		SaveRecentCovers:             true,
		CoversHistoryLimitPerLibrary: 10,
		CoversPageHistoryLimit:       50,
		CoversInput:                  "",
		CoversOutput:                 "",
	}
}

// NormalizeMPSettings sanitizes and bounds all MoviePilot settings fields.
func NormalizeMPSettings(in MPSettings) MPSettings {
	out := in
	if out.SelectedServers == nil {
		out.SelectedServers = []string{}
	}
	if out.IncludeLibraries == nil {
		out.IncludeLibraries = []string{}
	}
	if out.Delay < 0 {
		out.Delay = 0
	}
	if out.Delay > 3600 {
		out.Delay = 3600
	}
	out.Cron = strings.TrimSpace(out.Cron)

	switch out.SortBy {
	case "Random", "DateCreated", "PremiereDate":
	default:
		out.SortBy = "Random"
	}

	// Synchronize cover_style, cover_style_base, and cover_style_variant cleanly.
	variant := strings.ToLower(strings.TrimSpace(out.CoverStyleVariant))
	if variant != "static" && variant != "animated" {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(out.CoverStyle)), "static_") {
			variant = "static"
		} else {
			variant = "animated"
		}
	}
	styleIdx := 1
	if st, ok := NormalizeFBZStyle(out.CoverStyleBase); ok {
		styleIdx = st.Index
	} else if st, ok := NormalizeFBZStyle(out.CoverStyle); ok {
		styleIdx = st.Index
	}
	out.CoverStyleVariant = variant
	out.CoverStyleBase = fmt.Sprintf("static_%d", styleIdx)
	out.CoverStyle = fmt.Sprintf("%s_%d", variant, styleIdx)

	if !IsValidMPFontValue(out.ZhFontPreset) {
		out.ZhFontPreset = "auto"
	}
	if !IsValidMPFontValue(out.EnFontPreset) {
		out.EnFontPreset = "auto"
	}
	out.ZhFontCustom = strings.TrimSpace(out.ZhFontCustom)
	out.EnFontCustom = strings.TrimSpace(out.EnFontCustom)

	clampOptPos := func(p *float64, lo, hi float64) *float64 {
		if p == nil || math.IsNaN(*p) || math.IsInf(*p, 0) {
			return nil
		}
		v := clampFloat(*p, lo, hi)
		return &v
	}
	out.ZhFontSize = clampOptPos(out.ZhFontSize, 1, 800)
	out.EnFontSize = clampOptPos(out.EnFontSize, 1, 400)
	out.ZhFontOffset = clampOptPos(out.ZhFontOffset, -500, 500)
	out.TitleSpacing = clampOptPos(out.TitleSpacing, 0, 400)
	out.EnLineSpacing = clampOptPos(out.EnLineSpacing, 0, 200)
	out.ZhLetterSpacing = clampOptPos(out.ZhLetterSpacing, -50, 200)
	out.EnLetterSpacing = clampOptPos(out.EnLetterSpacing, -50, 200)

	if math.IsNaN(out.BlurSize) || out.BlurSize < 0 {
		out.BlurSize = 0
	} else if out.BlurSize > 200 {
		out.BlurSize = 200
	}

	if math.IsNaN(out.ColorRatio) {
		out.ColorRatio = 0.8
	} else {
		out.ColorRatio = clampFloat(out.ColorRatio, 0, 1)
	}

	if math.IsNaN(out.TitleScale) || out.TitleScale <= 0 {
		out.TitleScale = 1.0
	} else {
		out.TitleScale = clampFloat(out.TitleScale, 0.1, 4.0)
	}

	switch strings.ToLower(strings.TrimSpace(string(out.UsePrimary))) {
	case "true", "1", "poster":
		out.UsePrimary = UsePrimaryPoster
	case "false", "0", "backdrop":
		out.UsePrimary = UsePrimaryBackdrop
	default:
		out.UsePrimary = UsePrimaryAuto
	}

	switch strings.ToLower(strings.TrimSpace(out.Resolution)) {
	case "1080p", "720p", "480p":
		out.Resolution = strings.ToLower(strings.TrimSpace(out.Resolution))
	default:
		out.Resolution = "720p"
	}

	switch strings.ToLower(strings.TrimSpace(out.BgColorMode)) {
	case "auto", "image", "custom", "config":
		out.BgColorMode = strings.ToLower(strings.TrimSpace(out.BgColorMode))
	default:
		out.BgColorMode = "auto"
	}
	out.CustomBgColor = strings.TrimSpace(out.CustomBgColor)

	if out.AnimationDuration < 1 {
		out.AnimationDuration = 12
	} else if out.AnimationDuration > 60 {
		out.AnimationDuration = 60
	}
	if out.AnimationFPS < 1 {
		out.AnimationFPS = 15
	} else if out.AnimationFPS > 30 {
		out.AnimationFPS = 30
	}
	switch strings.ToLower(strings.TrimSpace(out.AnimationResolution)) {
	case "480x270", "400x225", "320x180":
		out.AnimationResolution = strings.ToLower(strings.TrimSpace(out.AnimationResolution))
	default:
		out.AnimationResolution = "400x225"
	}
	switch strings.ToLower(strings.TrimSpace(out.AnimationReduceColors)) {
	case "off", "medium", "strong":
		out.AnimationReduceColors = strings.ToLower(strings.TrimSpace(out.AnimationReduceColors))
	default:
		out.AnimationReduceColors = "medium"
	}
	if out.AnimationImageCount < 3 {
		out.AnimationImageCount = 6
	} else if out.AnimationImageCount > 12 {
		out.AnimationImageCount = 12
	}

	if out.CoversHistoryLimitPerLibrary < 1 {
		out.CoversHistoryLimitPerLibrary = 10
	} else if out.CoversHistoryLimitPerLibrary > 100 {
		out.CoversHistoryLimitPerLibrary = 100
	}
	if out.CoversPageHistoryLimit < 1 {
		out.CoversPageHistoryLimit = 50
	} else if out.CoversPageHistoryLimit > 500 {
		out.CoversPageHistoryLimit = 500
	}
	out.CoversInput = strings.TrimSpace(out.CoversInput)
	out.CoversOutput = strings.TrimSpace(out.CoversOutput)

	return out
}

// StyleIndex returns the active default style index (1..8).
func (m MPSettings) StyleIndex() int {
	if st, ok := NormalizeFBZStyle(m.CoverStyleBase); ok {
		return st.Index
	}
	if st, ok := NormalizeFBZStyle(m.CoverStyle); ok {
		return st.Index
	}
	return 1
}

// ParseTitleConfig parses MoviePilot's YAML title_config supporting:
//
//	库名:
//	  - 主标题
//	  - 副标题
//	  - "#B5845C" # optional accent color
func ParseTitleConfig(raw string) (map[string]TitleConfigEntry, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]TitleConfigEntry{}, nil
	}
	var doc any
	if err := yaml.Unmarshal([]byte(trimmed), &doc); err != nil {
		return nil, fmt.Errorf("YAML 格式错误: %v", err)
	}
	if doc == nil {
		return map[string]TitleConfigEntry{}, nil
	}
	rootMap, ok := doc.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("标题配置根节点必须是 媒体库名: [主标题, 副标题] 映射")
	}
	out := make(map[string]TitleConfigEntry, len(rootMap))
	for k, v := range rootMap {
		libName := strings.TrimSpace(k)
		if libName == "" {
			continue
		}
		var entry TitleConfigEntry
		switch val := v.(type) {
		case string:
			entry.Title = strings.TrimSpace(val)
		case []any:
			if len(val) > 0 && val[0] != nil {
				entry.Title = strings.TrimSpace(fmt.Sprint(val[0]))
			}
			if len(val) > 1 && val[1] != nil {
				entry.Subtitle = strings.TrimSpace(fmt.Sprint(val[1]))
			}
			if len(val) > 2 && val[2] != nil {
				entry.AccentColor = strings.TrimSpace(fmt.Sprint(val[2]))
			}
		case nil:
			entry.Title = libName
		default:
			return nil, fmt.Errorf("媒体库「%s」的标题配置应为列表 [主标题, 副标题, 可选点缀色]", libName)
		}
		if entry.Title == "" {
			entry.Title = libName
		}
		out[libName] = entry
	}
	return out, nil
}

// BuildTitleFromLibraries generates starter YAML title_config from the user's current media libraries.
func BuildTitleFromLibraries(libs []MediaLibrary) string {
	if len(libs) == 0 {
		return TitleExample
	}
	var b strings.Builder
	b.WriteString("# 按媒体库名称配置封面标题，名称需与媒体库完全一致\n")
	b.WriteString("# 第三行点缀色可选，仅在「点缀色」选择「从标题配置读取」时生效\n")
	for _, lib := range libs {
		name := strings.TrimSpace(lib.Name)
		if name == "" {
			continue
		}
		sub := defaultSubtitleForLibrary(lib)
		b.WriteString(yamlQuoteKey(name))
		b.WriteString(":\n")
		b.WriteString("  - ")
		b.WriteString(yamlQuoteScalar(name))
		b.WriteString("\n")
		b.WriteString("  - ")
		b.WriteString(yamlQuoteScalar(sub))
		b.WriteString("\n")
	}
	return b.String()
}

func defaultSubtitleForLibrary(lib MediaLibrary) string {
	ct := strings.ToLower(strings.TrimSpace(lib.CollectionType))
	switch ct {
	case "movies":
		return "MOVIES"
	case "tvshows":
		return "TV SHOWS"
	case "music":
		return "MUSIC"
	case "musicvideos":
		return "MUSIC VIDEOS"
	case "boxsets":
		return "COLLECTIONS"
	case "homevideos", "photos":
		return "MEMORIES"
	case "books":
		return "BOOKS"
	case "livetv":
		return "LIVE TV"
	}
	lname := strings.ToLower(strings.TrimSpace(lib.Name))
	switch {
	case strings.Contains(lname, "电影") || strings.Contains(lname, "movie"):
		return "MOVIES"
	case strings.Contains(lname, "剧") || strings.Contains(lname, "tv") || strings.Contains(lname, "series"):
		return "TV SHOWS"
	case strings.Contains(lname, "动漫") || strings.Contains(lname, "番") || strings.Contains(lname, "anime"):
		return "ANIME"
	case strings.Contains(lname, "纪录") || strings.Contains(lname, "doc"):
		return "DOCUMENTARY"
	case strings.Contains(lname, "综艺") || strings.Contains(lname, "show"):
		return "VARIETY"
	case strings.Contains(lname, "音乐") || strings.Contains(lname, "music"):
		return "MUSIC"
	default:
		return ""
	}
}

func yamlQuoteKey(s string) string {
	if strings.ContainsAny(s, ":#{}[],&*!|>'\"%@`") || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
		return strconv.Quote(s)
	}
	return s
}

func yamlQuoteScalar(s string) string {
	if s == "" || strings.ContainsAny(s, ":#{}[],&*!|>'\"%@`") || strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") {
		return strconv.Quote(s)
	}
	return s
}

// StaticResolutionDims maps "1080p" / "720p" / "480p" to exact pixel dimensions.
func StaticResolutionDims(res string) (int, int) {
	switch strings.ToLower(strings.TrimSpace(res)) {
	case "1080p":
		return 1920, 1080
	case "480p":
		return 854, 480
	default:
		return 1280, 720
	}
}

// AnimResolutionDims maps "480x270" / "400x225" / "320x180" to exact pixel dimensions.
func AnimResolutionDims(res string) (int, int) {
	switch strings.ToLower(strings.TrimSpace(res)) {
	case "480x270":
		return 480, 270
	case "320x180":
		return 320, 180
	default:
		return 400, 225
	}
}

// MPSettingsToDesign converts MPSettings + per-library override + title_config into a DesignSchema.
func MPSettingsToDesign(cfg MPSettings, libName string, override *LibraryStyleOverride, titles map[string]TitleConfigEntry) DesignSchema {
	cfg = NormalizeMPSettings(cfg)
	styleIdx := cfg.StyleIndex()
	variant := cfg.CoverStyleVariant
	if override != nil {
		if override.Index >= 1 && override.Index <= 8 {
			styleIdx = override.Index
		}
		if override.Variant == "static" || override.Variant == "animated" {
			variant = override.Variant
		}
	}
	spec := StyleInfoByIndex(styleIdx)
	animated := variant == "animated"

	d := DefaultDesign()
	d.Mode = "fbz"
	d.FBZStyle = spec.ID
	d.Animated = animated
	if animated {
		d.Format = "gif"
		w, h := AnimResolutionDims(cfg.AnimationResolution)
		d.Width, d.Height = w, h
	} else {
		d.Format = "jpeg"
		w, h := StaticResolutionDims(cfg.Resolution)
		d.Width, d.Height = w, h
	}
	d.Resolution = cfg.Resolution
	d.AnimResolution = cfg.AnimationResolution
	d.AnimImageCount = cfg.AnimationImageCount
	d.AnimDuration = cfg.AnimationDuration
	d.FPS = cfg.AnimationFPS
	d.ReduceColors = cfg.AnimationReduceColors
	d.ColorMode = cfg.BgColorMode
	d.AccentColor = cfg.CustomBgColor
	d.ColorRatio = floatPtr(cfg.ColorRatio)
	d.UsePrimary = string(cfg.UsePrimary)
	d.TitleScale = cfg.TitleScale
	d.ZhFontSize = cfg.ZhFontSize
	d.EnFontSize = cfg.EnFontSize
	d.ZhLetterSpacing = cfg.ZhLetterSpacing
	d.EnLetterSpacing = cfg.EnLetterSpacing
	d.TitleSpacing = cfg.TitleSpacing
	d.EnLineSpacing = cfg.EnLineSpacing
	if cfg.ZhFontOffset != nil {
		d.TitleOffsetY = int(math.Round(*cfg.ZhFontOffset))
	}
	blur := cfg.BlurSize
	d.BlurSize = &blur
	d.Background.Blur = int(math.Round(blur))
	d.Title.Font = cfg.ZhFontPreset
	d.Subtitle.Font = cfg.EnFontPreset
	d.ZhFontCustom = cfg.ZhFontCustom
	d.EnFontCustom = cfg.EnFontCustom

	// Resolve title, subtitle, and optional config accent color.
	entry, found := titles[strings.TrimSpace(libName)]
	if found {
		d.Title.Text = entry.Title
		d.Subtitle.Text = entry.Subtitle
		d.ConfigAccentColor = entry.AccentColor
	} else {
		d.Title.Text = strings.TrimSpace(libName)
		d.Subtitle.Text = ""
	}
	if d.Title.Text == "" {
		d.Title.Text = spec.Name
	}
	d.Badge.Visible = boolPtr(false)
	return NormalizeDesign(d)
}

var (
	mpRGBRe  = regexp.MustCompile(`^rgb\s*\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*\)$`)
	mpRGBARe = regexp.MustCompile(`^rgba\s*\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)\s*,\s*([01]?(?:\.\d+)?)\s*\)$`)
)

var mpNamedColors = map[string]color.NRGBA{
	"red":     {255, 0, 0, 255},
	"green":   {0, 255, 0, 255},
	"blue":    {0, 0, 255, 255},
	"yellow":  {255, 255, 0, 255},
	"orange":  {255, 165, 0, 255},
	"purple":  {128, 0, 128, 255},
	"pink":    {255, 192, 203, 255},
	"cyan":    {0, 255, 255, 255},
	"magenta": {255, 0, 255, 255},
	"lime":    {0, 255, 0, 255},
	"navy":    {0, 0, 128, 255},
	"teal":    {0, 128, 128, 255},
	"silver":  {192, 192, 192, 255},
	"gray":    {128, 128, 128, 255},
	"grey":    {128, 128, 128, 255},
	"maroon":  {128, 0, 0, 255},
	"olive":   {128, 128, 0, 255},
	"aqua":    {0, 255, 255, 255},
	"fuchsia": {255, 0, 255, 255},
	"white":   {255, 255, 255, 255},
	"black":   {0, 0, 0, 255},
}

// ParseMPColor ports mp_ref/color_helper.py parse_color_string supporting
// #RGB, #RGBA, #RRGGBB, #RRGGBBAA, rgb(...), rgba(...), and named colors.
func ParseMPColor(raw string) (color.NRGBA, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return color.NRGBA{}, false
	}
	if strings.HasPrefix(s, "#") {
		h := s[1:]
		if len(h) == 3 || len(h) == 4 {
			var b strings.Builder
			for i := 0; i < 3; i++ {
				b.WriteByte(h[i])
				b.WriteByte(h[i])
			}
			h = b.String()
		} else if len(h) == 8 {
			h = h[:6]
		}
		if len(h) == 6 {
			r, err1 := strconv.ParseUint(h[0:2], 16, 8)
			g, err2 := strconv.ParseUint(h[2:4], 16, 8)
			bl, err3 := strconv.ParseUint(h[4:6], 16, 8)
			if err1 == nil && err2 == nil && err3 == nil {
				return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(bl), A: 255}, true
			}
		}
		return color.NRGBA{}, false
	}
	if m := mpRGBRe.FindStringSubmatch(s); len(m) == 4 {
		r, e1 := strconv.Atoi(m[1])
		g, e2 := strconv.Atoi(m[2])
		b, e3 := strconv.Atoi(m[3])
		if e1 == nil && e2 == nil && e3 == nil && r <= 255 && g <= 255 && b <= 255 {
			return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255}, true
		}
	}
	if m := mpRGBARe.FindStringSubmatch(s); len(m) == 5 {
		r, e1 := strconv.Atoi(m[1])
		g, e2 := strconv.Atoi(m[2])
		b, e3 := strconv.Atoi(m[3])
		if e1 == nil && e2 == nil && e3 == nil && r <= 255 && g <= 255 && b <= 255 {
			return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255}, true
		}
	}
	if col, ok := mpNamedColors[s]; ok {
		return col, true
	}
	return color.NRGBA{}, false
}

var blockedCustomDirRoots = []string{
	"/", "/etc", "/proc", "/sys", "/dev", "/bin", "/sbin",
	"/usr", "/lib", "/lib64", "/boot", "/root", "/run", "/app",
}

var blockedCustomFontRoots = []string{
	"/etc", "/proc", "/sys", "/dev", "/root", "/app",
}

func hasDotDotPathSegment(raw string) bool {
	for _, seg := range strings.FieldsFunc(raw, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isUnderBlockedRoot(clean string, blocked []string) bool {
	for _, root := range blocked {
		if root == "/" {
			if clean == "/" {
				return true
			}
			continue
		}
		if clean == root || strings.HasPrefix(clean, root+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func validateCustomDirPath(raw string) error {
	p := strings.TrimSpace(raw)
	if p == "" {
		return nil
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("目录路径包含非法空字节")
	}
	if hasDotDotPathSegment(p) {
		return fmt.Errorf("目录路径不能包含 .. 路径段")
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("目录路径必须是绝对路径")
	}
	clean := filepath.Clean(p)
	if isUnderBlockedRoot(clean, blockedCustomDirRoots) {
		return fmt.Errorf("目录路径不允许指向系统或应用根目录: %s", clean)
	}
	return nil
}

func validateCustomFontPath(raw string) error {
	p := strings.TrimSpace(raw)
	if p == "" {
		return nil
	}
	lower := strings.ToLower(p)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return nil
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("字体路径包含非法空字节")
	}
	if hasDotDotPathSegment(p) {
		return fmt.Errorf("字体路径不能包含 .. 路径段")
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("本地字体路径必须是绝对路径")
	}
	clean := filepath.Clean(p)
	ext := strings.ToLower(filepath.Ext(clean))
	if ext != ".ttf" && ext != ".otf" && ext != ".ttc" && ext != ".otc" {
		return fmt.Errorf("仅支持 .ttf/.otf/.ttc/.otc 字体文件")
	}
	if isUnderBlockedRoot(clean, blockedCustomFontRoots) {
		return fmt.Errorf("字体路径不允许位于敏感系统或应用目录: %s", clean)
	}
	return nil
}
