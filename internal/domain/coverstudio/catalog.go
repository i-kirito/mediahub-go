package coverstudio

import (
	"fmt"
	"strconv"
	"strings"
)

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }

// TitleExample is the exact TITLE_EXAMPLE YAML string from MoviePilot ui.py.
const TitleExample = `# 按媒体库名称配置封面标题，名称需与媒体库完全一致
# 第三行点缀色可选，仅在「点缀色」选择「从标题配置读取」时生效
电影:
  - 电影
  - MOVIES
  - "#B5845C"
电视剧:
  - 电视剧
  - TV SHOWS
`

// FBZStyles returns all 8 exact MoviePilot MediaCoverGenerator styles from mp_ref/catalog.py.
func FBZStyles() []FBZStyleSpec {
	return []FBZStyleSpec{
		{
			Index: 1, ID: "fbz_prologue", Alias: "animated_1", StaticAlias: "static_1",
			Name:        "序幕",
			Desc:        "满屏竖幅画廊，一幅展开，标题和标签落在展开的画面里",
			Description: "满屏竖幅画廊，一幅展开，标题和标签落在展开的画面里",
			Motion:      "画幅舒展换位，标题淡出再升起",
			Slots:       6, DefaultFPS: 15, Frames: 18, Accent: "#58DDA3", PreferPoster: false, Poster: false,
			Type: TypeSpec{
				MainFont: "glowbold", MainFontLatin: "interbold", SubFont: "intersemi",
				MainSize: 192, SubSize: 60, MainTracking: 0.01, MainTrackingLatin: -0.02,
				SubTracking: 0.01, Spacing: 34, LineHeight: 1.08, SubLineGap: 12,
			},
		},
		{
			Index: 2, ID: "fbz_imax", Alias: "animated_2", StaticAlias: "static_2",
			Name:        "巨幕",
			Desc:        "满幅大图配粗宋体片名，角落的玻璃小窗预告下一张",
			Description: "满幅大图配粗宋体片名，角落的玻璃小窗预告下一张",
			Motion:      "镜头推近叠化，小窗上滑换片",
			Slots:       4, DefaultFPS: 15, Frames: 16, Accent: "#58DDA3", PreferPoster: false, Poster: false,
			Type: TypeSpec{
				MainFont: "serifblack", MainFontLatin: "dmserif", SubFont: "intersemi",
				MainSize: 240, SubSize: 60, MainTracking: 0.03, MainTrackingLatin: -0.005,
				SubTracking: 0.01, Spacing: 40, LineHeight: 1.08, SubLineGap: 12,
			},
		},
		{
			Index: 3, ID: "fbz_404", Alias: "animated_3", StaticAlias: "static_3",
			Name:        "404",
			Desc:        "黑底上巨大的 404 透出一整幅图，主副标题清楚地写在下面",
			Description: "黑底上巨大的 404 透出一整幅图，主副标题清楚地写在下面",
			Motion:      "一阵信号不良的闪烁后变成完整大图，再闪回下一张的 404",
			Slots:       4, DefaultFPS: 15, Frames: 16, Accent: "#58DDA3", PreferPoster: false, Poster: false,
			DisplayFont: "interblack",
			Type: TypeSpec{
				MainFont: "glowbold", MainFontLatin: "interbold", SubFont: "intersemi",
				MainSize: 150, SubSize: 58, MainTracking: 0.02, MainTrackingLatin: -0.02,
				SubTracking: 0.04, Spacing: 22, LineHeight: 1.08, SubLineGap: 12,
			},
		},
		{
			Index: 4, ID: "fbz_trailer", Alias: "animated_4", StaticAlias: "static_4",
			Name:        "预告",
			Desc:        "右侧平行四边形的大图，左下角一排同样斜度的细刻度和编号",
			Description: "右侧平行四边形的大图，左下角一排同样斜度的细刻度和编号",
			Motion:      "斜切成条错开滑入，刻度点亮下一根",
			Slots:       4, DefaultFPS: 15, Frames: 16, Accent: "#58DDA3", PreferPoster: false, Poster: false,
			Type: TypeSpec{
				MainFont: "glowbold", MainFontLatin: "interbold", SubFont: "intersemi",
				MainSize: 250, SubSize: 60, MainTracking: 0.01, MainTrackingLatin: -0.02,
				SubTracking: 0.01, Spacing: 38, LineHeight: 1.08, SubLineGap: 12,
			},
		},
		{
			Index: 5, ID: "fbz_surround", Alias: "animated_5", StaticAlias: "static_5",
			Name:        "环幕",
			Desc:        "站在弧形巨幕中间，两侧画面朝你包过来，标题居中",
			Description: "站在弧形巨幕中间，两侧画面朝你包过来，标题居中",
			Motion:      "整圈弧幕平稳转动",
			Slots:       6, DefaultFPS: 15, Frames: 18, Accent: "#58DDA3", PreferPoster: false, Poster: false,
			Type: TypeSpec{
				MainFont: "glowheavy", MainFontLatin: "interblack", SubFont: "intersemi",
				MainSize: 214, SubSize: 60, MainTracking: 0.02, MainTrackingLatin: -0.025,
				SubTracking: 0.01, Spacing: 30, LineHeight: 1.08, SubLineGap: 12,
			},
		},
		{
			Index: 6, ID: "fbz_depth", Alias: "animated_6", StaticAlias: "static_6",
			Name:        "景深",
			Desc:        "大卡后面层层后退的卡片，标题落在最前面一张上",
			Description: "大卡后面层层后退的卡片，标题落在最前面一张上",
			Motion:      "前卡飞向镜头，后卡依次上前",
			Slots:       5, DefaultFPS: 15, Frames: 16, Accent: "#58DDA3", PreferPoster: false, Poster: false,
			Type: TypeSpec{
				MainFont: "glowbold", MainFontLatin: "interbold", SubFont: "intersemi",
				MainSize: 186, SubSize: 60, MainTracking: 0.01, MainTrackingLatin: -0.02,
				SubTracking: 0.01, Spacing: 30, LineHeight: 1.08, SubLineGap: 12,
			},
		},
		{
			Index: 7, ID: "fbz_detail", Alias: "animated_7", StaticAlias: "static_7",
			Name:        "详情",
			Desc:        "虚化背景上的预告大卡，右侧标题和播放键，下方露出同系列",
			Description: "虚化背景上的预告大卡，右侧标题和播放键，下方露出同系列",
			Motion:      "缩略图放大成主卡，其余左移补位",
			Slots:       6, DefaultFPS: 15, Frames: 18, Accent: "#58DDA3", PreferPoster: false, Poster: false,
			Type: TypeSpec{
				MainFont: "glowbold", MainFontLatin: "interbold", SubFont: "intersemi",
				MainSize: 186, SubSize: 60, MainTracking: 0.01, MainTrackingLatin: -0.02,
				SubTracking: 0.01, Spacing: 30, LineHeight: 1.08, SubLineGap: 12,
			},
		},
		{
			Index: 8, ID: "fbz_fan", Alias: "animated_8", StaticAlias: "static_8",
			Name:        "扇面",
			Desc:        "海报沿大圆弧排成扇形，粗宋体标题居中在上方",
			Description: "海报沿大圆弧排成扇形，粗宋体标题居中在上方",
			Motion:      "扇面转动一格，带一点回弹",
			Slots:       8, DefaultFPS: 15, Frames: 18, Accent: "#58DDA3", PreferPoster: true, Poster: true,
			Type: TypeSpec{
				MainFont: "serifblack", MainFontLatin: "dmserif", SubFont: "intersemi",
				MainSize: 196, SubSize: 58, MainTracking: 0.03, MainTrackingLatin: -0.005,
				SubTracking: 0.01, Spacing: 18, LineHeight: 1.08, SubLineGap: 12,
			},
		},
	}
}

// StyleInfoByIndex returns the StyleSpec for 1..8 (defaulting to style 1).
func StyleInfoByIndex(index int) FBZStyleSpec {
	styles := FBZStyles()
	for _, st := range styles {
		if st.Index == index {
			return st
		}
	}
	return styles[0]
}

// StyleLabel formats "风格名 · 动态/静态" matching MoviePilot ui.py style_label().
func StyleLabel(index int, variant string) string {
	v := "静态"
	if strings.EqualFold(strings.TrimSpace(variant), "animated") {
		v = "动态"
	}
	return fmt.Sprintf("%s · %s", StyleInfoByIndex(index).Name, v)
}

// NormalizeFBZStyle resolves canonical IDs (fbz_*), animated_1..8, static_1..8, or "1".."8".
func NormalizeFBZStyle(raw string) (FBZStyleSpec, bool) {
	key := strings.ToLower(strings.TrimSpace(raw))
	if key == "" {
		return FBZStyleSpec{}, false
	}
	if n, err := strconv.Atoi(key); err == nil && n >= 1 && n <= 8 {
		return StyleInfoByIndex(n), true
	}
	for _, st := range FBZStyles() {
		if st.ID == key || st.Alias == key || st.StaticAlias == key {
			return st, true
		}
	}
	return FBZStyleSpec{}, false
}

// TypographyPresets returns all 9 exact TYPOGRAPHY_PRESETS from mp_ref/ui_presets.py.
func TypographyPresets() []TypographyPresetSpec {
	return []TypographyPresetSpec{
		{Key: "auto", Name: "跟随风格", Desc: "每款风格用设计好的字体和字号", Recommended: true, ZhFontPreset: "auto", EnFontPreset: "auto"},
		{Key: "stream", Name: "清爽", Desc: "未来荧黑配 Inter，流媒体界面的干净感", ZhFontPreset: "glowbold", EnFontPreset: "intersemi"},
		{Key: "cinema", Name: "影院", Desc: "思源宋体配 DM Serif，电影片名的厚重感", ZhFontPreset: "serifblack", EnFontPreset: "dmserif"},
		{Key: "poster", Name: "海报", Desc: "未来荧黑长体配 Anton，紧凑有力", ZhFontPreset: "glowcond", EnFontPreset: "anton"},
		{Key: "heavy", Name: "重磅", Desc: "未来荧黑 Heavy 配 Inter Black，分量最足", ZhFontPreset: "glowheavy", EnFontPreset: "interblack"},
		{Key: "smiley", Name: "得意", Desc: "得意黑配 Inter，轻快的动漫感", ZhFontPreset: "smiley", EnFontPreset: "intersemi"},
		{Key: "wide", Name: "细宽", Desc: "细体配超宽字母，科幻片头感", ZhFontPreset: "notolight", EnFontPreset: "michroma"},
		{Key: "brush", Name: "笔墨", Desc: "庞门正道粗书体配笔刷字母", ZhFontPreset: "pangmen", EnFontPreset: "CaveatBrush"},
		{Key: "ink", Name: "墨韵", Desc: "粗书体配细长无衬线，刚柔对比", ZhFontPreset: "pangmen", EnFontPreset: "JosefinSans"},
	}
}

// LookupTypographyPreset looks up one of the 9 exact typography presets by key.
func LookupTypographyPreset(key string) (TypographyPresetSpec, bool) {
	k := strings.ToLower(strings.TrimSpace(key))
	for _, p := range TypographyPresets() {
		if p.Key == k {
			return p, true
		}
	}
	return TypographyPresetSpec{}, false
}

// MPFontSpecs returns the exact 23 MoviePilot font dropdown specs with `（仅英文）` suffix when cjk == false.
func MPFontSpecs() []MPFontSpec {
	raw := []MPFontSpec{
		{Title: "跟随风格", Value: "auto", CJK: true},
		{Title: "未来荧黑 Bold", Value: "glowbold", CJK: true},
		{Title: "未来荧黑 Heavy", Value: "glowheavy", CJK: true},
		{Title: "未来荧黑长体 Heavy", Value: "glowcond", CJK: true},
		{Title: "思源宋体 Black", Value: "serifblack", CJK: true},
		{Title: "思源黑体 Black", Value: "notoblack", CJK: true},
		{Title: "思源黑体 Light", Value: "notolight", CJK: true},
		{Title: "得意黑", Value: "smiley", CJK: true},
		{Title: "庞门正道粗书体", Value: "pangmen", CJK: true},
		{Title: "Inter Bold", Value: "interbold", CJK: false},
		{Title: "Inter Black", Value: "interblack", CJK: false},
		{Title: "Inter SemiBold", Value: "intersemi", CJK: false},
		{Title: "Anton", Value: "anton", CJK: false},
		{Title: "DM Serif Display", Value: "dmserif", CJK: false},
		{Title: "Poppins ExtraBold", Value: "poppinsxb", CJK: false},
		{Title: "Poppins SemiBold", Value: "poppinssemi", CJK: false},
		{Title: "Krona One", Value: "kronaone", CJK: false},
		{Title: "Michroma", Value: "michroma", CJK: false},
		{Title: "CaveatBrush", Value: "CaveatBrush", CJK: false},
		{Title: "EmblemaOne", Value: "EmblemaOne", CJK: false},
		{Title: "Melete", Value: "Melete", CJK: false},
		{Title: "JosefinSans", Value: "JosefinSans", CJK: false},
		{Title: "LilitaOne", Value: "LilitaOne", CJK: false},
	}
	out := make([]MPFontSpec, len(raw))
	for i, item := range raw {
		if !item.CJK {
			item.Title += "（仅英文）"
		}
		out[i] = item
	}
	return out
}

// IsValidMPFontValue validates a font preset value against the 23 MP font specs.
func IsValidMPFontValue(v string) bool {
	s := strings.TrimSpace(v)
	for _, item := range MPFontSpecs() {
		if item.Value == s {
			return true
		}
	}
	return false
}

// FontPresets returns the 9 typography preset descriptors for internal font resolution.
func FontPresets() []FontPresetSpec {
	return []FontPresetSpec{
		{ID: "auto", Name: "跟随风格", Description: "每款风格用设计好的字体和字号", Weight: 700, LetterSpacing: 1.0, StyleHint: "sans"},
		{ID: "stream", Name: "清爽", Description: "未来荧黑配 Inter，流媒体界面的干净感", Weight: 600, LetterSpacing: 1.5, StyleHint: "sans"},
		{ID: "cinema", Name: "影院", Description: "思源宋体配 DM Serif，电影片名的厚重感", Weight: 600, LetterSpacing: 3.5, StyleHint: "serif"},
		{ID: "poster", Name: "海报", Description: "未来荧黑长体配 Anton，紧凑有力", Weight: 800, LetterSpacing: 0.5, StyleHint: "condensed"},
		{ID: "heavy", Name: "重磅", Description: "未来荧黑 Heavy 配 Inter Black，分量最足", Weight: 900, LetterSpacing: 1.2, StyleHint: "bold"},
		{ID: "smiley", Name: "得意", Description: "得意黑配 Inter，轻快的动漫感", Weight: 700, LetterSpacing: 1.5, StyleHint: "italic"},
		{ID: "wide", Name: "细宽", Description: "细体配超宽字母，科幻片头感", Weight: 600, LetterSpacing: 6.5, StyleHint: "wide"},
		{ID: "brush", Name: "笔墨", Description: "庞门正道粗书体配笔刷字母", Weight: 800, LetterSpacing: 2.5, StyleHint: "brush"},
		{ID: "ink", Name: "墨韵", Description: "粗书体配细长无衬线，刚柔对比", Weight: 500, LetterSpacing: 4.0, StyleHint: "ink"},
	}
}

// LookupFontPreset returns a font preset by ID (defaulting to auto).
func LookupFontPreset(id string) FontPresetSpec {
	key := strings.ToLower(strings.TrimSpace(id))
	for _, p := range FontPresets() {
		if p.ID == key {
			return p
		}
	}
	return FontPresets()[0]
}

// DefaultDesign returns a complete, normalized MoviePilot DesignSchema payload.
func DefaultDesign() DesignSchema {
	return DesignSchema{
		Version:        1,
		Mode:           "fbz",
		FBZStyle:       "fbz_prologue",
		Width:          1280,
		Height:         720,
		Format:         "gif",
		Animated:       true,
		Resolution:     "720p",
		AnimResolution: "400x225",
		AnimImageCount: 6,
		Frames:         16,
		FPS:            15,
		AnimDuration:   12,
		ReduceColors:   "medium",
		ColorMode:      "auto",
		AccentColor:    "#58DDA3",
		ColorRatio:     floatPtr(0.8),
		UsePrimary:     "auto",
		TitleScale:     1.0,
		TitleOffsetY:   0,
		BlurSize:       floatPtr(50),
		Background: BackgroundConfig{
			Color:      "#0F172A",
			Color2:     "#1E1B4B",
			Direction:  "diagonal",
			Blur:       50,
			Brightness: 1.0,
		},
		Posters: PostersConfig{
			Columns:  3,
			Rows:     2,
			Gap:      22,
			Radius:   20,
			Rotation: 0,
			Scale:    1.0,
			Opacity:  0.96,
		},
		Overlay: OverlayConfig{
			Color:     "#090B14",
			Opacity:   0.62,
			Direction: "left",
			Vignette:  0.42,
		},
		Title: TextLayerConfig{
			Text:          "",
			Font:          "auto",
			Size:          124,
			X:             0.07,
			Y:             0.46,
			Color:         "#FFFFFF",
			Weight:        800,
			LetterSpacing: 2,
			Shadow:        0.75,
			Align:         "left",
			Visible:       boolPtr(true),
		},
		Subtitle: TextLayerConfig{
			Text:          "",
			Font:          "auto",
			Size:          38,
			X:             0.072,
			Y:             0.59,
			Color:         "#CBD5E1",
			Weight:        600,
			LetterSpacing: 2,
			Shadow:        0.5,
			Align:         "left",
			Visible:       boolPtr(true),
		},
		Badge: BadgeConfig{
			Text:      "",
			AutoCount: false,
			Font:      "auto",
			Size:      28,
			Color:     "#FFFFFF",
			BgColor:   "#6366F1",
			Radius:    999,
			Visible:   boolPtr(false),
		},
		Layers: []LayerItem{
			{ID: "background", Kind: "background", Visible: true},
			{ID: "posters", Kind: "posters", Visible: true},
			{ID: "overlay", Kind: "overlay", Visible: true},
			{ID: "title", Kind: "title", Visible: true},
			{ID: "subtitle", Kind: "subtitle", Visible: true},
		},
	}
}

// Catalog returns the complete catalog payload for GET /api/plugins/cover_studio/catalog.
func Catalog() CatalogPayload {
	return CatalogPayload{
		FBZStyles:         FBZStyles(),
		TypographyPresets: TypographyPresets(),
		FontSpecs:         MPFontSpecs(),
		FontPresets:       FontPresets(),
	}
}

// NormalizeDesign validates and fills safe defaults on a DesignSchema.
// Legacy SubX records from existing databases are transparently upgraded to MP fbz mode
// (defaulting to animated_2 / fbz_imax when fbz_style is unset) without failing.
func NormalizeDesign(in DesignSchema) DesignSchema {
	def := DefaultDesign()
	out := in
	if out.Version <= 0 {
		out.Version = 1
	}
	legacyWasSubX := strings.EqualFold(strings.TrimSpace(out.Mode), "subx")
	out.Mode = "fbz"

	if st, ok := NormalizeFBZStyle(out.FBZStyle); ok {
		out.FBZStyle = st.ID
	} else if legacyWasSubX {
		out.FBZStyle = "fbz_imax" // animated_2 fallback for legacy SubX DB rows
	} else {
		out.FBZStyle = def.FBZStyle
	}

	if out.Width < 320 || out.Width > 3840 {
		out.Width = def.Width
	}
	if out.Height < 180 || out.Height > 2160 {
		out.Height = def.Height
	}
	out.Format = strings.ToLower(strings.TrimSpace(out.Format))
	if out.Format == "jpg" {
		out.Format = "jpeg"
	}
	if out.Format != "png" && out.Format != "jpeg" && out.Format != "gif" {
		if out.Animated {
			out.Format = "gif"
		} else {
			out.Format = "jpeg"
		}
	}
	if out.Format == "gif" {
		out.Animated = true
	}
	if out.Animated && out.Format != "gif" {
		out.Format = "gif"
	}

	out.Resolution = strings.ToLower(strings.TrimSpace(out.Resolution))
	switch out.Resolution {
	case "1080p", "720p", "480p", "540p":
	default:
		out.Resolution = "720p"
	}

	out.AnimResolution = strings.ToLower(strings.TrimSpace(out.AnimResolution))
	switch out.AnimResolution {
	case "480x270", "400x225", "320x180":
	default:
		out.AnimResolution = "400x225"
	}

	if out.AnimImageCount <= 0 {
		out.AnimImageCount = 6
	}
	if out.AnimImageCount < 3 {
		out.AnimImageCount = 3
	}
	if out.AnimImageCount > 12 {
		out.AnimImageCount = 12
	}

	if out.Frames <= 0 {
		if st, ok := NormalizeFBZStyle(out.FBZStyle); ok {
			out.Frames = st.Frames
		} else {
			out.Frames = 16
		}
	}
	if out.Frames < 4 {
		out.Frames = 4
	}
	if out.Frames > 30 {
		out.Frames = 30
	}
	if out.FPS <= 0 {
		out.FPS = 15
	}
	if out.FPS < 1 {
		out.FPS = 1
	}
	if out.FPS > 30 {
		out.FPS = 30
	}
	if out.AnimDuration <= 0 {
		out.AnimDuration = 12
	}
	if out.AnimDuration < 1 {
		out.AnimDuration = 1
	}
	if out.AnimDuration > 60 {
		out.AnimDuration = 60
	}

	out.ReduceColors = strings.ToLower(strings.TrimSpace(out.ReduceColors))
	switch out.ReduceColors {
	case "off", "medium", "strong":
	default:
		out.ReduceColors = "medium"
	}

	out.ColorMode = strings.ToLower(strings.TrimSpace(out.ColorMode))
	switch out.ColorMode {
	case "auto", "image", "custom", "config":
	default:
		out.ColorMode = "auto"
	}
	out.AccentColor = strings.TrimSpace(out.AccentColor)
	out.ConfigAccentColor = strings.TrimSpace(out.ConfigAccentColor)

	if out.ColorRatio == nil {
		out.ColorRatio = floatPtr(0.8)
	} else {
		v := clampFloat(*out.ColorRatio, 0, 1)
		out.ColorRatio = floatPtr(v)
	}

	switch strings.ToLower(strings.TrimSpace(out.UsePrimary)) {
	case "true", "poster":
		out.UsePrimary = "true"
	case "false", "backdrop":
		out.UsePrimary = "false"
	default:
		out.UsePrimary = "auto"
	}

	if out.TitleScale <= 0 {
		out.TitleScale = 1.0
	} else {
		out.TitleScale = clampFloat(out.TitleScale, 0.1, 4.0)
	}

	if out.BlurSize == nil {
		out.BlurSize = floatPtr(50)
	} else if *out.BlurSize < 0 {
		out.BlurSize = floatPtr(0)
	} else if *out.BlurSize > 200 {
		out.BlurSize = floatPtr(200)
	}

	if out.TitleOffsetY < -500 {
		out.TitleOffsetY = -500
	}
	if out.TitleOffsetY > 500 {
		out.TitleOffsetY = 500
	}

	if strings.TrimSpace(out.Background.Color) == "" {
		out.Background.Color = def.Background.Color
	}
	if strings.TrimSpace(out.Background.Color2) == "" {
		out.Background.Color2 = def.Background.Color2
	}
	if strings.TrimSpace(out.Background.Direction) == "" {
		out.Background.Direction = def.Background.Direction
	}
	if out.Background.Brightness <= 0 {
		out.Background.Brightness = 1.0
	}
	out.Background.Brightness = clampFloat(out.Background.Brightness, 0.2, 2.0)
	if out.Background.Blur < 0 {
		out.Background.Blur = 0
	}
	if out.Background.Blur > 200 {
		out.Background.Blur = 200
	}

	if out.Posters.Radius < 0 {
		out.Posters.Radius = 0
	}
	if out.Posters.Radius > 80 {
		out.Posters.Radius = 80
	}
	if out.Posters.Opacity <= 0 {
		out.Posters.Opacity = 0.96
	}
	if out.Posters.Opacity > 1.0 {
		out.Posters.Opacity = 1.0
	}

	if strings.TrimSpace(out.Overlay.Color) == "" {
		out.Overlay.Color = def.Overlay.Color
	}
	out.Overlay.Opacity = clampFloat(out.Overlay.Opacity, 0, 1)
	if strings.TrimSpace(out.Overlay.Direction) == "" {
		out.Overlay.Direction = "left"
	}
	out.Overlay.Vignette = clampFloat(out.Overlay.Vignette, 0, 1)

	if strings.TrimSpace(out.Title.Font) == "" {
		out.Title.Font = "auto"
	}
	if out.Title.Size <= 0 {
		out.Title.Size = def.Title.Size
	}
	if strings.TrimSpace(out.Title.Color) == "" {
		out.Title.Color = def.Title.Color
	}
	if out.Title.Visible == nil {
		out.Title.Visible = boolPtr(true)
	}
	if out.Title.Align == "" {
		out.Title.Align = "left"
	}

	if strings.TrimSpace(out.Subtitle.Font) == "" {
		out.Subtitle.Font = "auto"
	}
	if out.Subtitle.Size <= 0 {
		out.Subtitle.Size = def.Subtitle.Size
	}
	if strings.TrimSpace(out.Subtitle.Color) == "" {
		out.Subtitle.Color = def.Subtitle.Color
	}
	if out.Subtitle.Visible == nil {
		out.Subtitle.Visible = boolPtr(true)
	}
	if out.Subtitle.Align == "" {
		out.Subtitle.Align = out.Title.Align
	}

	if strings.TrimSpace(out.Badge.Font) == "" {
		out.Badge.Font = "auto"
	}
	if out.Badge.Size <= 0 {
		out.Badge.Size = def.Badge.Size
	}
	if strings.TrimSpace(out.Badge.Color) == "" {
		out.Badge.Color = def.Badge.Color
	}
	if strings.TrimSpace(out.Badge.BgColor) == "" {
		out.Badge.BgColor = def.Badge.BgColor
	}
	if out.Badge.Visible == nil {
		out.Badge.Visible = boolPtr(false)
	}

	if len(out.Layers) == 0 {
		out.Layers = def.Layers
	}
	return out
}
