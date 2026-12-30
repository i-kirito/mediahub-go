package coverstudio

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

const (
	// PluginID is the built-in MediaHub plugin identifier.
	PluginID = "cover_studio"

	// DefaultCanvasWidth and DefaultCanvasHeight are 16:9 1080p baseline dimensions.
	DefaultCanvasWidth  = 1920
	DefaultCanvasHeight = 1080

	// MaxCoverBytes enforces the 8 MiB hard limit for FBZ/Emby cover uploads and GIF output.
	MaxCoverBytes = 8 << 20

	// MaxAssetUploadBytes limits uploaded poster/background assets (10 MiB).
	MaxAssetUploadBytes = 10 << 20

	// MaxFontUploadBytes limits uploaded TTF/OTF/TTC font files (16 MiB).
	MaxFontUploadBytes = 16 << 20

	// SQLiteTimeLayout matches MediaHub's canonical fixed-width UTC text timestamp layout.
	SQLiteTimeLayout = "2006-01-02T15:04:05.000000000Z"
)

var (
	ErrNotFound          = errors.New("coverstudio: resource not found")
	ErrInvalidArgument   = errors.New("coverstudio: invalid argument")
	ErrUnsupportedMedia  = errors.New("coverstudio: unsupported media type")
	ErrPayloadTooLarge   = errors.New("coverstudio: payload exceeds limit")
	ErrPathTraversal     = errors.New("coverstudio: path traversal forbidden")
	ErrGatewayNotReady   = errors.New("coverstudio: media server gateway not configured")
	ErrJobNotCancellable = errors.New("coverstudio: job cannot be cancelled")
)

// MediaLibrary describes one media server library exposed to Cover Studio.
type MediaLibrary struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	CollectionType string `json:"collection_type"`
	ItemCount      int    `json:"item_count"`
	HasCover       bool   `json:"has_cover"`
	HasProject     bool   `json:"has_project"`
	UpdatedAt      string `json:"updated_at,omitempty"`
}

// MediaPosterRef describes an item poster available for import from FBZ/Emby.
type MediaPosterRef struct {
	ItemID            string `json:"item_id"`
	Name              string `json:"name"`
	ImagePath         string `json:"image_path"`
	BackdropImagePath string `json:"backdrop_image_path,omitempty"`
}

// MediaGateway decouples coverstudio from the concrete emby.HTTPClient while
// reusing MediaHub's configured client and encrypted credentials.
type MediaGateway interface {
	Configured() bool
	IsFBZ(ctx context.Context) bool
	ListLibraries(ctx context.Context) ([]MediaLibrary, error)
	GetLibraryItemCount(ctx context.Context, libraryID string) (int, error)
	ListLibraryPosterRefs(ctx context.Context, libraryID string, limit int) ([]MediaPosterRef, error)
	FetchItemImage(ctx context.Context, itemID, imagePath string, maxWidth int) ([]byte, string, error)
	FetchLibraryCover(ctx context.Context, libraryID string) ([]byte, string, error)
	UploadLibraryCover(ctx context.Context, libraryID string, data []byte, mimeType string) (string, error)
}

// SortableMediaGateway is an optional MediaGateway extension supporting MP sort_by modes.
type SortableMediaGateway interface {
	ListLibraryPosterRefsSorted(ctx context.Context, libraryID string, limit int, sortBy string) ([]MediaPosterRef, error)
}

// TypeSpec replicates mp_ref/catalog.py TypeSpec (1080p baseline typography specification).
type TypeSpec struct {
	MainFont          string  `json:"main_font"`
	MainFontLatin     string  `json:"main_font_latin"`
	SubFont           string  `json:"sub_font"`
	MainSize          float64 `json:"main_size"`
	SubSize           float64 `json:"sub_size"`
	MainTracking      float64 `json:"main_tracking"`
	MainTrackingLatin float64 `json:"main_tracking_latin"`
	SubTracking       float64 `json:"sub_tracking"`
	Spacing           float64 `json:"spacing"`
	LineHeight        float64 `json:"line_height"`
	SubLineGap        float64 `json:"sub_line_gap"`
	OffsetY           float64 `json:"offset_y"`
	MainUpper         bool    `json:"main_upper,omitempty"`
	SubUpper          bool    `json:"sub_upper,omitempty"`
}

// FBZStyleSpec defines one of the 8 MoviePilot MediaCoverGenerator styles.
type FBZStyleSpec struct {
	Index        int      `json:"index"`
	ID           string   `json:"id"`
	Alias        string   `json:"alias"`
	StaticAlias  string   `json:"static_alias"`
	Name         string   `json:"name"`
	Desc         string   `json:"desc"`
	Description  string   `json:"description"`
	Motion       string   `json:"motion"`
	Slots        int      `json:"slots"`
	DefaultFPS   int      `json:"default_fps"`
	Frames       int      `json:"default_frames"`
	Accent       string   `json:"accent"`
	PreferPoster bool     `json:"prefer_poster"`
	Poster       bool     `json:"poster"`
	DisplayFont  string   `json:"display,omitempty"`
	Type         TypeSpec `json:"type"`
}

// TypographyPresetSpec replicates one of the 9 TYPOGRAPHY_PRESETS from mp_ref/ui_presets.py.
type TypographyPresetSpec struct {
	Key          string `json:"key"`
	Name         string `json:"name"`
	Desc         string `json:"desc"`
	Recommended  bool   `json:"recommended,omitempty"`
	ZhFontPreset string `json:"zh_font_preset"`
	EnFontPreset string `json:"en_font_preset"`
}

// MPFontSpec defines one of the 23 exact MoviePilot font dropdown items.
type MPFontSpec struct {
	Title string `json:"title"`
	Value string `json:"value"`
	CJK   bool   `json:"cjk"`
}

// FontPresetSpec defines one of the 9 typography presets (kept for internal font resolution & /fonts compat).
type FontPresetSpec struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Description   string  `json:"description"`
	Weight        int     `json:"weight"`
	LetterSpacing float64 `json:"letter_spacing"`
	StyleHint     string  `json:"style_hint"` // sans, serif, bold, condensed, wide, brush, ink
}

// UsePrimaryValue encodes/decodes MoviePilot's use_primary field: "auto", true, or false.
type UsePrimaryValue string

const (
	UsePrimaryAuto     UsePrimaryValue = "auto"
	UsePrimaryPoster   UsePrimaryValue = "true"
	UsePrimaryBackdrop UsePrimaryValue = "false"
)

func (u UsePrimaryValue) MarshalJSON() ([]byte, error) {
	switch strings.ToLower(strings.TrimSpace(string(u))) {
	case "true", "1", "poster":
		return []byte("true"), nil
	case "false", "0", "backdrop":
		return []byte("false"), nil
	default:
		return json.Marshal("auto")
	}
}

func (u *UsePrimaryValue) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	switch trimmed {
	case "true":
		*u = UsePrimaryPoster
		return nil
	case "false":
		*u = UsePrimaryBackdrop
		return nil
	case "null", `""`:
		*u = UsePrimaryAuto
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "1", "poster":
			*u = UsePrimaryPoster
		case "false", "0", "backdrop":
			*u = UsePrimaryBackdrop
		default:
			*u = UsePrimaryAuto
		}
		return nil
	}
	*u = UsePrimaryAuto
	return nil
}

// MPSettings replicates MoviePilot MediaCoverGenerator default_form_model() 1:1.
type MPSettings struct {
	Enabled                      bool            `json:"enabled"`
	UpdateNow                    bool            `json:"update_now"`
	TransferMonitor              bool            `json:"transfer_monitor"`
	Notify                       bool            `json:"notify"`
	Cron                         string          `json:"cron"`
	RotateStyle                  bool            `json:"rotate_style"`
	Delay                        int             `json:"delay"`
	SelectedServers              []string        `json:"selected_servers"`
	IncludeLibraries             []string        `json:"include_libraries"`
	SortBy                       string          `json:"sort_by"`
	TitleConfig                  string          `json:"title_config"`
	CoverStyle                   string          `json:"cover_style"`
	CoverStyleBase               string          `json:"cover_style_base"`
	CoverStyleVariant            string          `json:"cover_style_variant"`
	ZhFontPreset                 string          `json:"zh_font_preset"`
	EnFontPreset                 string          `json:"en_font_preset"`
	ZhFontCustom                 string          `json:"zh_font_custom"`
	EnFontCustom                 string          `json:"en_font_custom"`
	ZhFontSize                   *float64        `json:"zh_font_size"`
	EnFontSize                   *float64        `json:"en_font_size"`
	ZhFontOffset                 *float64        `json:"zh_font_offset"`
	TitleSpacing                 *float64        `json:"title_spacing"`
	EnLineSpacing                *float64        `json:"en_line_spacing"`
	ZhLetterSpacing              *float64        `json:"zh_letter_spacing"`
	EnLetterSpacing              *float64        `json:"en_letter_spacing"`
	BlurSize                     float64         `json:"blur_size"`
	ColorRatio                   float64         `json:"color_ratio"`
	TitleScale                   float64         `json:"title_scale"`
	UsePrimary                   UsePrimaryValue `json:"use_primary"`
	Resolution                   string          `json:"resolution"`
	BgColorMode                  string          `json:"bg_color_mode"`
	CustomBgColor                string          `json:"custom_bg_color"`
	AnimationDuration            int             `json:"animation_duration"`
	AnimationFPS                 int             `json:"animation_fps"`
	AnimationResolution          string          `json:"animation_resolution"`
	AnimationReduceColors        string          `json:"animation_reduce_colors"`
	AnimationImageCount          int             `json:"animation_image_count"`
	SaveRecentCovers             bool            `json:"save_recent_covers"`
	CoversHistoryLimitPerLibrary int             `json:"covers_history_limit_per_library"`
	CoversPageHistoryLimit       int             `json:"covers_page_history_limit"`
	CoversInput                  string          `json:"covers_input"`
	CoversOutput                 string          `json:"covers_output"`
}

// LibraryStyleOverride stores a per-library style override (index 1..8 + variant).
type LibraryStyleOverride struct {
	Index   int    `json:"index"`
	Variant string `json:"variant"` // "animated" or "static"
}

// LibraryRunStatus stores the latest generation status for one library.
type LibraryRunStatus struct {
	OK           bool   `json:"ok"`
	Time         string `json:"time"`
	Style        string `json:"style"`
	Message      string `json:"message,omitempty"`
	ThumbVersion string `json:"thumb_version,omitempty"`
}

// LocalPreviewState records metadata about the latest local library preview set.
type LocalPreviewState struct {
	LibraryID   string `json:"library_id"`
	LibraryName string `json:"library"`
	Time        string `json:"time"`
	Version     string `json:"v"`
}

// LastRunState records the latest plugin generation summary.
type LastRunState struct {
	Time        string `json:"time"`
	Result      string `json:"result"`
	RotateIndex int    `json:"rotate_index,omitempty"`
}

// TitleConfigEntry holds one parsed library entry from YAML title_config.
type TitleConfigEntry struct {
	Title       string
	Subtitle    string
	AccentColor string
}

// BackgroundConfig controls canvas background in DesignSchema.
type BackgroundConfig struct {
	Color      string  `json:"color"`
	Color2     string  `json:"color2"`
	Direction  string  `json:"direction"`
	AssetID    string  `json:"asset_id,omitempty"`
	Blur       int     `json:"blur"`
	Brightness float64 `json:"brightness"`
}

// PostersConfig controls poster arrangement in DesignSchema.
type PostersConfig struct {
	AssetIDs []string `json:"asset_ids,omitempty"`
	Columns  int      `json:"columns"`
	Rows     int      `json:"rows"`
	Gap      int      `json:"gap"`
	Radius   int      `json:"radius"`
	Rotation float64  `json:"rotation"`
	Scale    float64  `json:"scale"`
	OffsetX  int      `json:"offset_x"`
	OffsetY  int      `json:"offset_y"`
	Opacity  float64  `json:"opacity"`
}

// OverlayConfig controls gradient scrim and vignette overlay.
type OverlayConfig struct {
	Color     string  `json:"color"`
	Opacity   float64 `json:"opacity"`
	Direction string  `json:"direction"`
	Vignette  float64 `json:"vignette"`
}

// TextLayerConfig controls title or subtitle typography.
type TextLayerConfig struct {
	Text          string  `json:"text"`
	Font          string  `json:"font"`
	Size          int     `json:"size"`
	X             float64 `json:"x"`
	Y             float64 `json:"y"`
	Color         string  `json:"color"`
	Weight        int     `json:"weight"`
	LetterSpacing float64 `json:"letter_spacing"`
	Shadow        float64 `json:"shadow"`
	StrokeColor   string  `json:"stroke_color,omitempty"`
	StrokeWidth   float64 `json:"stroke_width,omitempty"`
	Align         string  `json:"align,omitempty"`
	Visible       *bool   `json:"visible,omitempty"`
	Locked        bool    `json:"locked,omitempty"`
}

// BadgeConfig controls the optional library count / tag badge.
type BadgeConfig struct {
	Text      string `json:"text"`
	AutoCount bool   `json:"auto_count"`
	Font      string `json:"font"`
	Size      int    `json:"size"`
	Color     string `json:"color"`
	BgColor   string `json:"bg_color"`
	Radius    int    `json:"radius"`
	Visible   *bool  `json:"visible,omitempty"`
}

// LayerItem declares layer ordering and lock/visibility state.
type LayerItem struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Visible bool   `json:"visible"`
	Locked  bool   `json:"locked,omitempty"`
}

// DesignSchema holds the normalized MoviePilot cover render parameters.
// Legacy SubX rows in SQLite are gracefully upgraded to MP fbz mode on load.
type DesignSchema struct {
	Version           int              `json:"version"`
	Mode              string           `json:"mode"`                                // always normalized to "fbz"
	FBZStyle          string           `json:"fbz_style,omitempty"`                 // fbz_prologue..fbz_fan or animated_1..8
	Width             int              `json:"width"`                               // default 1280 (720p) or 1920 (1080p)
	Height            int              `json:"height"`                              // default 720 or 1080
	Format            string           `json:"format"`                              // jpeg, png, gif
	Animated          bool             `json:"animated"`                            // true -> GIF animation
	Resolution        string           `json:"resolution,omitempty"`                // static: 1080p, 720p, 480p
	AnimResolution    string           `json:"animation_resolution,omitempty"`      // 480x270, 400x225, 320x180
	AnimImageCount    int              `json:"animation_image_count,omitempty"`     // 3..12
	Frames            int              `json:"frames,omitempty"`                    // transition steps hint
	FPS               int              `json:"fps,omitempty"`                       // 1..30, default 15
	AnimDuration      int              `json:"anim_duration,omitempty"`             // 1..60 seconds, default 12
	ReduceColors      string           `json:"reduce_colors,omitempty"`             // off, medium, strong (default medium)
	ColorMode         string           `json:"color_mode,omitempty"`                // auto, image, custom, config
	AccentColor       string           `json:"accent_color,omitempty"`              // custom accent color string
	ConfigAccentColor string           `json:"config_accent_color,omitempty"`       // title_config 3rd item color
	ColorRatio        *float64         `json:"color_ratio,omitempty"`               // 0..1, default 0.8
	UsePrimary        string           `json:"use_primary,omitempty"`               // auto, true, false
	TitleScale        float64          `json:"title_scale,omitempty"`               // default 1.0
	ZhFontSize        *float64         `json:"zh_font_size,omitempty"`              // 1080p baseline override
	EnFontSize        *float64         `json:"en_font_size,omitempty"`              // 1080p baseline override
	ZhLetterSpacing   *float64         `json:"zh_letter_spacing,omitempty"`         // % of font size
	EnLetterSpacing   *float64         `json:"en_letter_spacing,omitempty"`         // % of font size
	TitleSpacing      *float64         `json:"title_spacing,omitempty"`             // 1080p baseline override
	EnLineSpacing     *float64         `json:"en_line_spacing,omitempty"`           // 1080p baseline override
	TitleOffsetY      int              `json:"title_offset_y,omitempty"`            // vertical offset (1080p px)
	BlurSize          *float64         `json:"blur_size,omitempty"`                 // default 50
	ZhFontCustom      string           `json:"zh_font_custom,omitempty"`            // optional local font path
	EnFontCustom      string           `json:"en_font_custom,omitempty"`            // optional local font path
	Background        BackgroundConfig `json:"background"`
	Posters           PostersConfig    `json:"posters"`
	Overlay           OverlayConfig    `json:"overlay"`
	Title             TextLayerConfig  `json:"title"`
	Subtitle          TextLayerConfig  `json:"subtitle"`
	Badge             BadgeConfig      `json:"badge"`
	Layers            []LayerItem      `json:"layers,omitempty"`
}

// Project persists per-library cover design and overrides.
type Project struct {
	LibraryID   string       `json:"library_id"`
	LibraryName string       `json:"library_name"`
	Design      DesignSchema `json:"design"`
	UpdatedAt   string       `json:"updated_at"`
}

// Template is a reusable saved cover design template.
type Template struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Mode        string       `json:"mode"`
	Tags        []string     `json:"tags,omitempty"`
	Design      DesignSchema `json:"design"`
	CreatedAt   string       `json:"created_at"`
	UpdatedAt   string       `json:"updated_at"`
}

// Asset represents an uploaded or media-imported image asset.
type Asset struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Category  string `json:"category"` // poster, background
	Source    string `json:"source"`   // upload, media
	LibraryID string `json:"library_id,omitempty"`
	ItemID    string `json:"item_id,omitempty"`
	MimeType  string `json:"mime_type"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	SizeBytes int64  `json:"size_bytes"`
	Filename  string `json:"-"`
	CreatedAt string `json:"created_at"`
}

// FontRecord describes either a discovered system font or a user-uploaded font.
type FontRecord struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Family    string `json:"family"`
	Source    string `json:"source"` // system, upload
	Format    string `json:"format"` // ttf, otf, ttc
	HasCJK    bool   `json:"has_cjk"`
	SizeBytes int64  `json:"size_bytes"`
	Filename  string `json:"-"`
	Path      string `json:"-"`
	CreatedAt string `json:"created_at,omitempty"`
}

// Job tracks a single-library or batch asynchronous cover generation/apply task.
type Job struct {
	ID              string   `json:"id"`
	Kind            string   `json:"kind"`   // single, batch, schedule
	Status          string   `json:"status"` // pending, running, succeeded, failed, cancelled
	LibraryIDs      []string `json:"library_ids"`
	ApplyToServer   bool     `json:"apply_to_server"`
	TotalCount      int      `json:"total_count"`
	DoneCount       int      `json:"done_count"`
	SuccessCount    int      `json:"success_count"`
	FailedCount     int      `json:"failed_count"`
	LastError       string   `json:"last_error,omitempty"`
	OutputMime      string   `json:"output_mime,omitempty"`
	OutputHistoryID string   `json:"output_history_id,omitempty"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
	FinishedAt      string   `json:"finished_at,omitempty"`
}

// Schedule configures a 5-field Asia/Shanghai cron task for automatic cover refresh.
type Schedule struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	CronExpr      string   `json:"cron_expr"`
	Timezone      string   `json:"timezone"`
	LibraryIDs    []string `json:"library_ids"`
	TemplateID    string   `json:"template_id,omitempty"`
	ApplyToServer bool     `json:"apply_to_server"`
	Enabled       bool     `json:"enabled"`
	LastRunAt     string   `json:"last_run_at,omitempty"`
	LastStatus    string   `json:"last_status,omitempty"`
	LastError     string   `json:"last_error,omitempty"`
	NextRunAt     string   `json:"next_run_at,omitempty"`
	CreatedAt     string   `json:"created_at"`
	UpdatedAt     string   `json:"updated_at"`
}

// HistoryRecord stores metadata for a rendered cover artifact.
type HistoryRecord struct {
	ID            string `json:"id"`
	JobID         string `json:"job_id,omitempty"`
	LibraryID     string `json:"library_id"`
	LibraryName   string `json:"library_name"`
	Mode          string `json:"mode"`
	StyleOrLayout string `json:"style_or_layout"`
	Format        string `json:"format"`
	MimeType      string `json:"mime_type"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	SizeBytes     int64  `json:"size_bytes"`
	Applied       bool   `json:"applied"`
	UploadTarget  string `json:"upload_target,omitempty"`
	Filename      string `json:"-"`
	CreatedAt     string `json:"created_at"`
}

// BackupRecord stores a pre-overwrite snapshot of a library's previous cover.
type BackupRecord struct {
	ID          string `json:"id"`
	LibraryID   string `json:"library_id"`
	LibraryName string `json:"library_name"`
	MimeType    string `json:"mime_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Filename    string `json:"-"`
	RestoredAt  string `json:"restored_at,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// CatalogPayload bundles all built-in MP styles, typography presets, and 23 MP fonts.
type CatalogPayload struct {
	FBZStyles         []FBZStyleSpec         `json:"fbz_styles"`
	TypographyPresets []TypographyPresetSpec `json:"typography_presets"`
	FontSpecs         []MPFontSpec           `json:"font_specs"`
	FontPresets       []FontPresetSpec       `json:"font_presets"`
}

// RenderRequest drives preview and cover generation.
type RenderRequest struct {
	LibraryID      string       `json:"library_id,omitempty"`
	LibraryName    string       `json:"library_name,omitempty"`
	ItemCount      int          `json:"item_count,omitempty"`
	Design         DesignSchema `json:"design"`
	PreviewMode    string       `json:"preview_mode,omitempty"`
	RefreshPosters bool         `json:"refresh_posters,omitempty"`
	SortBy         string       `json:"sort_by,omitempty"`
	CoversInputDir string       `json:"-"`
	PosterBytes    [][]byte     `json:"-"`
	BgBytes        []byte       `json:"-"`
}

// RenderResult is the encoded binary output of a render pass.
type RenderResult struct {
	Data         []byte
	MimeType     string
	Format       string
	Width        int
	Height       int
	Frames       int
	Downgraded   bool
	PosterSource string // "custom", "folder", "assets", "media", "placeholder"
	PosterCount  int
}
