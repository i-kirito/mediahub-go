package coverstudio

import "strings"

func boolPtr(v bool) *bool        { return &v }
func floatPtr(v float64) *float64 { return &v }

// FBZStyles returns all 8 built-in FBZ dynamic/static cover compositions.
func FBZStyles() []FBZStyleSpec {
	return []FBZStyleSpec{
		{ID: "fbz_prologue", Alias: "animated_1", Name: "序幕", Description: "满屏 6 幅竖幅画廊，一幅展开配标题播放键；画幅舒展换位，标题淡出再升起", Slots: 6, DefaultFPS: 10, Frames: 18, Accent: "#58DDA3", PreferPoster: false},
		{ID: "fbz_imax", Alias: "animated_2", Name: "巨幕", Description: "满幅横版大图配左下粗标题与右下玻璃小窗；镜头推近叠化，小窗上滑换片", Slots: 4, DefaultFPS: 10, Frames: 16, Accent: "#58DDA3", PreferPoster: false},
		{ID: "fbz_404", Alias: "animated_3", Name: "404", Description: "暗底巨型 404 镂空透亮画面，下方居中标题；信号故障闪烁切完整全屏大图再闪回", Slots: 4, DefaultFPS: 10, Frames: 16, Accent: "#58DDA3", PreferPoster: false},
		{ID: "fbz_trailer", Alias: "animated_4", Name: "预告", Description: "左上薄荷斜角飘带与左下斜刻度编号，右侧平行四边形大图；5 条斜带错峰滑入", Slots: 4, DefaultFPS: 10, Frames: 16, Accent: "#58DDA3", PreferPoster: false},
		{ID: "fbz_surround", Alias: "animated_5", Name: "环幕", Description: "内凹弧形透视巨幕，两侧画面朝前包裹，底部居中标题；整圈弧幕按节拍平稳转动", Slots: 6, DefaultFPS: 10, Frames: 18, Accent: "#58DDA3", PreferPoster: false},
		{ID: "fbz_depth", Alias: "animated_6", Name: "景深", Description: "居中层叠后退圆角大卡，标题固定前卡；前卡在标题前方放大飞向镜头并淡出", Slots: 5, DefaultFPS: 10, Frames: 16, Accent: "#58DDA3", PreferPoster: false},
		{ID: "fbz_detail", Alias: "animated_7", Name: "详情", Description: "虚化背景左上横版主卡，右侧标题与白底播放键，底部 4 缩略图对齐；首图飞升成主卡", Slots: 6, DefaultFPS: 10, Frames: 18, Accent: "#58DDA3", PreferPoster: false},
		{ID: "fbz_fan", Alias: "animated_8", Name: "扇面", Description: "顶部居中标题配薄荷副标题，底部大圆弧 8 张竖版海报扇形转动带弹性回弹", Slots: 8, DefaultFPS: 10, Frames: 18, Accent: "#58DDA3", PreferPoster: true},
	}
}

// NormalizeFBZStyle resolves canonical IDs and legacy animated_1..animated_8 aliases.
func NormalizeFBZStyle(raw string) (FBZStyleSpec, bool) {
	key := strings.ToLower(strings.TrimSpace(raw))
	for _, st := range FBZStyles() {
		if st.ID == key || st.Alias == key {
			return st, true
		}
	}
	return FBZStyleSpec{}, false
}

// SubXLayouts returns all 8 built-in SubX Cover Studio layouts.
func SubXLayouts() []SubXLayoutSpec {
	return []SubXLayoutSpec{
		{ID: "poster-wall", Name: "海报墙", Description: "多列倾斜海报网格配渐变文字区", DefaultSlots: 6},
		{ID: "diagonal", Name: "斜切", Description: "斜向切割几何分屏与大字排版", DefaultSlots: 4},
		{ID: "fan", Name: "扇形", Description: "右侧弧面扇形展开海报簇", DefaultSlots: 5},
		{ID: "stack", Name: "层叠", Description: "前后景深卡片错落堆叠", DefaultSlots: 4},
		{ID: "minimal", Name: "极简", Description: "留白画廊配单张主海报与精致排版", DefaultSlots: 3},
		{ID: "filmstrip", Name: "胶片", Description: "复古齿孔胶片条幅滚动展示", DefaultSlots: 5},
		{ID: "spotlight", Name: "聚焦", Description: "光束聚焦主视觉海报与暗角衬托", DefaultSlots: 3},
		{ID: "banner", Name: "横幅", Description: "宽银幕横幅构图与底栏信息条", DefaultSlots: 4},
	}
}

// NormalizeSubXLayout validates a SubX layout identifier.
func NormalizeSubXLayout(raw string) (string, bool) {
	key := strings.ToLower(strings.TrimSpace(raw))
	for _, l := range SubXLayouts() {
		if l.ID == key {
			return l.ID, true
		}
	}
	return "", false
}

// FontPresets returns all 9 built-in typography presets.
func FontPresets() []FontPresetSpec {
	return []FontPresetSpec{
		{ID: "auto", Name: "智能自动", Description: "根据系统自动优选高清晰中英混排字体", Weight: 700, LetterSpacing: 1.0, StyleHint: "sans"},
		{ID: "stream", Name: "流媒现代", Description: "干净利落的现代无衬线流媒体标题风格", Weight: 600, LetterSpacing: 1.5, StyleHint: "sans"},
		{ID: "cinema", Name: "影院典雅", Description: "高对比衬线/宋体质感，适合院线大片", Weight: 600, LetterSpacing: 3.5, StyleHint: "serif"},
		{ID: "poster", Name: "海报张力", Description: "紧凑大字号海报标题，视觉冲击力强", Weight: 800, LetterSpacing: 0.5, StyleHint: "condensed"},
		{ID: "heavy", Name: "厚重黑体", Description: "超粗加厚描边质感，适合巨幕与 404", Weight: 900, LetterSpacing: 1.2, StyleHint: "bold"},
		{ID: "smiley", Name: "得意斜体", Description: "轻快微斜风格，适合动画、综艺与青春片", Weight: 700, LetterSpacing: 1.5, StyleHint: "italic"},
		{ID: "wide", Name: "宽银幕", Description: "宽字距科幻大片排版，高级留白", Weight: 600, LetterSpacing: 6.5, StyleHint: "wide"},
		{ID: "brush", Name: "豪放行书", Description: "粗壮笔触与阴影，适合武侠/古风/国剧", Weight: 800, LetterSpacing: 2.5, StyleHint: "brush"},
		{ID: "ink", Name: "水墨书卷", Description: "东方宋楷韵味，适合纪录片与东方美学", Weight: 500, LetterSpacing: 4.0, StyleHint: "ink"},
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

// DefaultDesign returns a complete, normalized Design Schema v1 payload.
func DefaultDesign() DesignSchema {
	return DesignSchema{
		Version:      1,
		Mode:         "fbz",
		FBZStyle:     "fbz_imax",
		ThemeID:      "curated:cinema-gold",
		Layout:       "poster-wall",
		Width:        DefaultCanvasWidth,
		Height:       DefaultCanvasHeight,
		Format:       "gif",
		Animated:     true,
		Resolution:   "720p",
		Frames:       16,
		FPS:          10,
		AnimDuration: 12,
		ReduceColors: "medium",
		ColorMode:    "auto",
		AccentColor:  "#58DDA3",
		ColorRatio:   floatPtr(0.8),
		TitleOffsetY: 0,
		Background: BackgroundConfig{
			Color:      "#0F172A",
			Color2:     "#1E1B4B",
			Direction:  "diagonal",
			Blur:       12,
			Brightness: 1.0,
		},
		Posters: PostersConfig{
			Columns:  3,
			Rows:     2,
			Gap:      22,
			Radius:   20,
			Rotation: -10,
			Scale:    1.0,
			OffsetX:  0,
			OffsetY:  0,
			Opacity:  0.96,
		},
		Overlay: OverlayConfig{
			Color:     "#090B14",
			Opacity:   0.62,
			Direction: "left",
			Vignette:  0.42,
		},
		Title: TextLayerConfig{
			Text:          "精选影库",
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
			Text:          "CINEMA COLLECTION",
			Font:          "wide",
			Size:          38,
			X:             0.072,
			Y:             0.59,
			Color:         "#CBD5E1",
			Weight:        600,
			LetterSpacing: 6,
			Shadow:        0.5,
			Align:         "left",
			Visible:       boolPtr(true),
		},
		Badge: BadgeConfig{
			Text:      "MEDIAHUB",
			AutoCount: true,
			Font:      "stream",
			Size:      28,
			Color:     "#FFFFFF",
			BgColor:   "#6366F1",
			Radius:    999,
			Visible:   boolPtr(true),
		},
		Layers: []LayerItem{
			{ID: "background", Kind: "background", Visible: true},
			{ID: "posters", Kind: "posters", Visible: true},
			{ID: "overlay", Kind: "overlay", Visible: true},
			{ID: "badge", Kind: "badge", Visible: true},
			{ID: "title", Kind: "title", Visible: true},
			{ID: "subtitle", Kind: "subtitle", Visible: true},
		},
	}
}

func makeCuratedTheme(
	slug, name, desc, category, layout string,
	bg1, bg2, bgDir string,
	overlayHex string, overlayOp, vignette float64, overlayDir string,
	titleColor, subColor, badgeBg, badgeFg, font, subFont string,
	rot float64,
) CuratedThemeSpec {
	d := DefaultDesign()
	d.Mode = "subx"
	d.Animated = false
	d.Format = "png"
	d.ThemeID = "curated:" + slug
	d.Layout = layout
	d.Background = BackgroundConfig{
		Color:      bg1,
		Color2:     bg2,
		Direction:  bgDir,
		Blur:       10,
		Brightness: 1.0,
	}
	d.Posters.Rotation = rot
	d.Overlay = OverlayConfig{
		Color:     overlayHex,
		Opacity:   overlayOp,
		Direction: overlayDir,
		Vignette:  vignette,
	}
	d.Title.Color = titleColor
	d.Title.Font = font
	d.Subtitle.Color = subColor
	d.Subtitle.Font = subFont
	d.Badge.BgColor = badgeBg
	d.Badge.Color = badgeFg
	return CuratedThemeSpec{
		ID:          "curated:" + slug,
		Name:        name,
		Description: desc,
		Category:    category,
		PreviewHex:  []string{bg1, bg2, badgeBg},
		Design:      d,
	}
}

// CuratedThemes returns all 16 SubX curated theme presets (curated:*).
func CuratedThemes() []CuratedThemeSpec {
	return []CuratedThemeSpec{
		makeCuratedTheme("cinema-gold", "鎏金影院", "黑金奢华院线氛围，适合 4K 电影与高分经典", "dark", "spotlight",
			"#0B090A", "#2A1F14", "diagonal", "#0A0705", 0.65, 0.55, "left",
			"#FEF3C7", "#F59E0B", "#D97706", "#0F0A06", "cinema", "wide", -8),
		makeCuratedTheme("neon-series", "霓虹剧场", "赛博紫蓝流光，适合热门剧集与美剧专区", "dark", "poster-wall",
			"#0C0A24", "#31104F", "diagonal", "#0A0820", 0.62, 0.45, "left",
			"#F8FAFC", "#38BDF8", "#7C3AED", "#FFFFFF", "stream", "wide", -12),
		makeCuratedTheme("anime-sky", "晴空物语", "清澈天蓝渐变，适合番剧、动画电影与日漫", "light", "fan",
			"#0EA5E9", "#38BDF8", "diagonal", "#0369A1", 0.38, 0.22, "left",
			"#FFFFFF", "#E0F2FE", "#0284C7", "#FFFFFF", "smiley", "stream", -6),
		makeCuratedTheme("wild-earth", "荒野纪实", "森绿大地色调，适合自然地理与探索纪录片", "dark", "banner",
			"#0B1F17", "#1F3B2C", "horizontal", "#07150F", 0.58, 0.48, "bottom",
			"#ECFDF5", "#6EE7B7", "#059669", "#FFFFFF", "cinema", "wide", 0),
		makeCuratedTheme("oriental-ink", "东方水墨", "宣纸墨韵留白，适合国风、武侠与华语经典", "light", "minimal",
			"#F4F1EA", "#DDD6C7", "vertical", "#1C1917", 0.16, 0.18, "left",
			"#1C1917", "#57534E", "#991B1B", "#FAF7F2", "ink", "brush", 0),
		makeCuratedTheme("cosmic-voyage", "星际远航", "深空蓝紫星云，适合科幻大片与宇宙探索", "dark", "diagonal",
			"#050816", "#172554", "diagonal", "#030712", 0.64, 0.58, "left",
			"#F0F9FF", "#93C5FD", "#2563EB", "#FFFFFF", "wide", "stream", -10),
		makeCuratedTheme("live-stage", "璀璨现场", "洋红舞台聚光，适合演唱会、音乐与综艺", "dark", "filmstrip",
			"#1C0826", "#581C87", "horizontal", "#14061B", 0.56, 0.5, "bottom",
			"#FDF4FF", "#F472B6", "#DB2777", "#FFFFFF", "heavy", "stream", -4),
		makeCuratedTheme("storybook-forest", "森林绘本", "柔和松绿暖米，适合亲子、合家欢与儿童动画", "light", "stack",
			"#ECFDF5", "#D1FAE5", "diagonal", "#064E3B", 0.18, 0.14, "left",
			"#064E3B", "#047857", "#10B981", "#FFFFFF", "smiley", "stream", -5),
		makeCuratedTheme("ivory-gallery", "晨光艺廊", "温润象牙白策展风，适合高分艺术与文艺片", "light", "minimal",
			"#FAF8F5", "#ECE6DC", "horizontal", "#292524", 0.12, 0.12, "left",
			"#1C1917", "#78716C", "#1C1917", "#FAF8F5", "cinema", "wide", 0),
		makeCuratedTheme("jade-editorial", "青玉书页", "清雅青瓷刊物风，适合人文、历史与剧场版", "light", "diagonal",
			"#E6F4F1", "#C6E7DF", "diagonal", "#134E4A", 0.16, 0.15, "left",
			"#115E59", "#0F766E", "#0D9488", "#FFFFFF", "ink", "cinema", -6),
		makeCuratedTheme("scarlet-premiere", "绯红序章", "首映红毯炽烈氛围，适合动作、惊悚与热映", "dark", "poster-wall",
			"#1B0609", "#5C0A17", "diagonal", "#120306", 0.66, 0.55, "left",
			"#FFF1F2", "#FDA4AF", "#E11D48", "#FFFFFF", "poster", "wide", -11),
		makeCuratedTheme("silver-orbit", "银雾环廊", "金属银灰极简风，适合科技、极客与冷峻悬疑", "light", "fan",
			"#E2E8F0", "#CBD5E1", "diagonal", "#0F172A", 0.18, 0.16, "left",
			"#0F172A", "#475569", "#334155", "#F8FAFC", "wide", "stream", -7),
		makeCuratedTheme("amber-travel", "琥珀旅程", "暖阳琥珀旅拍风，适合旅行、美食与生活志", "dark", "filmstrip",
			"#271608", "#78350F", "diagonal", "#1A0E04", 0.56, 0.45, "left",
			"#FFFBEB", "#FCD34D", "#D97706", "#FFFFFF", "cinema", "stream", -5),
		makeCuratedTheme("monochrome-museum", "静黑陈列", "极致黑白美术馆陈列，耐看克制零干扰", "dark", "stack",
			"#09090B", "#27272A", "vertical", "#000000", 0.62, 0.55, "left",
			"#FAFAFA", "#A1A1AA", "#F4F4F5", "#09090B", "wide", "cinema", -4),
		makeCuratedTheme("peach-dream", "桃光剧场", "蜜桃珊瑚梦幻光晕，适合爱情、韩剧与治愈番", "light", "banner",
			"#FFF1F2", "#FDE2E4", "diagonal", "#881337", 0.14, 0.14, "left",
			"#881337", "#BE123C", "#F43F5E", "#FFFFFF", "smiley", "stream", -6),
		makeCuratedTheme("ocean-atlas", "潮汐档案", "深海蔚蓝图谱，适合海洋纪录、冒险与大合集", "dark", "spotlight",
			"#061826", "#0E4D64", "diagonal", "#04111C", 0.6, 0.5, "left",
			"#ECFEFF", "#67E8F9", "#0891B2", "#FFFFFF", "stream", "wide", -8),
	}
}

// LookupCuratedTheme looks up a curated theme by ID (with or without curated: prefix).
func LookupCuratedTheme(id string) (CuratedThemeSpec, bool) {
	key := strings.ToLower(strings.TrimSpace(id))
	if key == "" {
		return CuratedThemeSpec{}, false
	}
	if !strings.HasPrefix(key, "curated:") {
		key = "curated:" + key
	}
	for _, t := range CuratedThemes() {
		if t.ID == key {
			return t, true
		}
	}
	return CuratedThemeSpec{}, false
}

// Catalog returns the complete catalog payload for GET /api/plugins/cover_studio/catalog.
func Catalog() CatalogPayload {
	return CatalogPayload{
		FBZStyles:     FBZStyles(),
		SubXLayouts:   SubXLayouts(),
		CuratedThemes: CuratedThemes(),
		FontPresets:   FontPresets(),
	}
}

// NormalizeDesign validates and fills safe defaults on a DesignSchema.
func NormalizeDesign(in DesignSchema) DesignSchema {
	def := DefaultDesign()
	out := in
	if out.Version <= 0 {
		out.Version = 1
	}
	out.Mode = strings.ToLower(strings.TrimSpace(out.Mode))
	if out.Mode != "fbz" && out.Mode != "subx" {
		if out.FBZStyle != "" {
			out.Mode = "fbz"
		} else {
			out.Mode = "subx"
		}
	}
	if st, ok := NormalizeFBZStyle(out.FBZStyle); ok {
		out.FBZStyle = st.ID
	} else {
		out.FBZStyle = def.FBZStyle
	}
	if l, ok := NormalizeSubXLayout(out.Layout); ok {
		out.Layout = l
	} else {
		out.Layout = def.Layout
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
			out.Format = "png"
		}
	}
	if out.Format == "gif" {
		out.Animated = true
	}
	if out.Animated && out.Format != "gif" {
		out.Format = "gif"
	}
	out.Resolution = strings.ToLower(strings.TrimSpace(out.Resolution))
	if out.Resolution != "540p" && out.Resolution != "720p" {
		out.Resolution = "720p"
	}
	if out.Frames <= 0 {
		if st, ok := NormalizeFBZStyle(out.FBZStyle); ok && out.Mode == "fbz" {
			out.Frames = st.Frames
		} else {
			out.Frames = 14
		}
	}
	if out.Frames < 4 {
		out.Frames = 4
	}
	if out.Frames > 30 {
		out.Frames = 30
	}
	if out.FPS <= 0 {
		out.FPS = 10
	}
	if out.FPS < 4 {
		out.FPS = 4
	}
	if out.FPS > 20 {
		out.FPS = 20
	}
	if out.AnimDuration <= 0 {
		out.AnimDuration = 12
	}
	if out.AnimDuration < 4 {
		out.AnimDuration = 4
	}
	if out.AnimDuration > 20 {
		out.AnimDuration = 20
	}
	out.ReduceColors = strings.ToLower(strings.TrimSpace(out.ReduceColors))
	switch out.ReduceColors {
	case "off", "medium", "strong":
	default:
		out.ReduceColors = "medium"
	}
	out.ColorMode = strings.ToLower(strings.TrimSpace(out.ColorMode))
	switch out.ColorMode {
	case "auto", "image", "custom":
	default:
		out.ColorMode = "auto"
	}
	out.AccentColor = strings.TrimSpace(out.AccentColor)
	if out.ColorRatio == nil {
		out.ColorRatio = floatPtr(0.8)
	} else {
		v := clampFloat(*out.ColorRatio, 0, 1)
		out.ColorRatio = floatPtr(v)
	}
	if out.TitleOffsetY < -160 {
		out.TitleOffsetY = -160
	}
	if out.TitleOffsetY > 160 {
		out.TitleOffsetY = 160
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
	if out.Background.Brightness < 0.2 {
		out.Background.Brightness = 0.2
	}
	if out.Background.Brightness > 2.0 {
		out.Background.Brightness = 2.0
	}
	if out.Background.Blur < 0 {
		out.Background.Blur = 0
	}
	if out.Background.Blur > 60 {
		out.Background.Blur = 60
	}

	if out.Posters.Columns <= 0 {
		out.Posters.Columns = def.Posters.Columns
	}
	if out.Posters.Columns > 6 {
		out.Posters.Columns = 6
	}
	if out.Posters.Rows <= 0 {
		out.Posters.Rows = def.Posters.Rows
	}
	if out.Posters.Rows > 4 {
		out.Posters.Rows = 4
	}
	if out.Posters.Gap < 0 {
		out.Posters.Gap = 0
	}
	if out.Posters.Gap > 80 {
		out.Posters.Gap = 80
	}
	if out.Posters.Radius < 0 {
		out.Posters.Radius = 0
	}
	if out.Posters.Radius > 80 {
		out.Posters.Radius = 80
	}
	if out.Posters.Scale <= 0 {
		out.Posters.Scale = 1.0
	}
	if out.Posters.Scale < 0.4 {
		out.Posters.Scale = 0.4
	}
	if out.Posters.Scale > 1.8 {
		out.Posters.Scale = 1.8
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
	if out.Overlay.Opacity < 0 {
		out.Overlay.Opacity = 0
	}
	if out.Overlay.Opacity > 1 {
		out.Overlay.Opacity = 1
	}
	if strings.TrimSpace(out.Overlay.Direction) == "" {
		out.Overlay.Direction = "left"
	}
	if out.Overlay.Vignette < 0 {
		out.Overlay.Vignette = 0
	}
	if out.Overlay.Vignette > 1 {
		out.Overlay.Vignette = 1
	}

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
	if out.Title.X == 0 {
		out.Title.X = def.Title.X
	}
	if out.Title.Y == 0 {
		out.Title.Y = def.Title.Y
	}
	if out.Title.Align == "" {
		out.Title.Align = "left"
	}

	if strings.TrimSpace(out.Subtitle.Font) == "" {
		out.Subtitle.Font = "wide"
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
	if out.Subtitle.X == 0 {
		out.Subtitle.X = def.Subtitle.X
	}
	if out.Subtitle.Y == 0 {
		out.Subtitle.Y = def.Subtitle.Y
	}
	if out.Subtitle.Align == "" {
		out.Subtitle.Align = out.Title.Align
	}

	if strings.TrimSpace(out.Badge.Font) == "" {
		out.Badge.Font = "stream"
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
	if out.Badge.Radius < 0 {
		out.Badge.Radius = 0
	}
	if out.Badge.Visible == nil {
		out.Badge.Visible = boolPtr(true)
	}

	if len(out.Layers) == 0 {
		out.Layers = def.Layers
	}
	return out
}
