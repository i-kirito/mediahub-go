package coverstudio

import (
	"context"
	"errors"
)

const (
	// PluginID is the built-in MediaHub plugin identifier.
	PluginID = "cover_studio"

	// DefaultCanvasWidth and DefaultCanvasHeight are Design Schema v1 defaults (16:9 1080p).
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

// FBZStyleSpec defines one of the 8 built-in FBZ dynamic/static compositions.
type FBZStyleSpec struct {
	ID           string `json:"id"`
	Alias        string `json:"alias"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Slots        int    `json:"slots"`
	DefaultFPS   int    `json:"default_fps"`
	Frames       int    `json:"default_frames"`
	Accent       string `json:"accent"`
	PreferPoster bool   `json:"prefer_poster,omitempty"`
}

// SubXLayoutSpec defines one of the 8 built-in SubX Cover Studio layouts.
type SubXLayoutSpec struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	DefaultSlots int    `json:"default_slots"`
}

// CuratedThemeSpec defines one of the 16 curated SubX theme presets.
type CuratedThemeSpec struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	Category    string       `json:"category"`
	PreviewHex  []string     `json:"preview_hex"`
	Design      DesignSchema `json:"design"`
}

// FontPresetSpec defines one of the 9 typography presets.
type FontPresetSpec struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Description   string  `json:"description"`
	Weight        int     `json:"weight"`
	LetterSpacing float64 `json:"letter_spacing"`
	StyleHint     string  `json:"style_hint"` // sans, serif, bold, condensed, wide, brush, ink
}

// BackgroundConfig controls canvas background in Design Schema v1.
type BackgroundConfig struct {
	Color      string  `json:"color"`
	Color2     string  `json:"color2"`
	Direction  string  `json:"direction"` // horizontal, vertical, diagonal, radial
	AssetID    string  `json:"asset_id,omitempty"`
	Blur       int     `json:"blur"`
	Brightness float64 `json:"brightness"` // 0.2..2.0, default 1.0
}

// PostersConfig controls poster arrangement in Design Schema v1.
type PostersConfig struct {
	AssetIDs []string `json:"asset_ids,omitempty"`
	Columns  int      `json:"columns"`
	Rows     int      `json:"rows"`
	Gap      int      `json:"gap"`
	Radius   int      `json:"radius"`
	Rotation float64  `json:"rotation"` // degrees
	Scale    float64  `json:"scale"`    // 0.4..1.8, default 1.0
	OffsetX  int      `json:"offset_x"`
	OffsetY  int      `json:"offset_y"`
	Opacity  float64  `json:"opacity"` // 0..1, default 1.0
}

// OverlayConfig controls gradient scrim and vignette overlay.
type OverlayConfig struct {
	Color     string  `json:"color"`
	Opacity   float64 `json:"opacity"`   // 0..1
	Direction string  `json:"direction"` // left, right, bottom, top, full
	Vignette  float64 `json:"vignette"`  // 0..1
}

// TextLayerConfig controls title or subtitle typography.
type TextLayerConfig struct {
	Text          string  `json:"text"`
	Font          string  `json:"font"` // one of 9 presets or custom font ID
	Size          int     `json:"size"`
	X             float64 `json:"x"` // 0..1 normalized or pixels when > 1
	Y             float64 `json:"y"` // 0..1 normalized or pixels when > 1
	Color         string  `json:"color"`
	Weight        int     `json:"weight"` // 400..900
	LetterSpacing float64 `json:"letter_spacing"`
	Shadow        float64 `json:"shadow"` // 0..1
	StrokeColor   string  `json:"stroke_color,omitempty"`
	StrokeWidth   float64 `json:"stroke_width,omitempty"`
	Align         string  `json:"align,omitempty"` // left, center, right
	Visible       *bool   `json:"visible,omitempty"`
	Locked        bool    `json:"locked,omitempty"`
}

// BadgeConfig controls the library count / tag badge.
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
	Kind    string `json:"kind"` // background, posters, overlay, title, subtitle, badge
	Visible bool   `json:"visible"`
	Locked  bool   `json:"locked,omitempty"`
}

// DesignSchema is the unified Design Schema v1 covering both FBZ dynamic/static
// compositions and SubX Cover Studio layouts.
type DesignSchema struct {
	Version      int              `json:"version"`
	Mode         string           `json:"mode"`                     // "fbz" or "subx"
	FBZStyle     string           `json:"fbz_style,omitempty"`      // fbz_prologue..fbz_fan or animated_1..animated_8
	ThemeID      string           `json:"theme_id,omitempty"`       // curated:*
	Layout       string           `json:"layout"`                   // poster-wall, diagonal, fan, stack, minimal, filmstrip, spotlight, banner
	Width        int              `json:"width"`                    // default 1920
	Height       int              `json:"height"`                   // default 1080
	Format       string           `json:"format"`                   // png, jpeg, gif
	Animated     bool             `json:"animated"`                 // true -> GIF animation
	Resolution   string           `json:"resolution,omitempty"`     // "720p" or "540p" for GIF
	Frames       int              `json:"frames,omitempty"`         // 6..36
	FPS          int              `json:"fps,omitempty"`            // 4..18
	AnimDuration int              `json:"anim_duration,omitempty"`  // 4..20 seconds, default 12
	ReduceColors string           `json:"reduce_colors,omitempty"`  // off, medium, strong (default medium)
	ColorMode    string           `json:"color_mode,omitempty"`     // auto, image, custom (default auto)
	AccentColor  string           `json:"accent_color,omitempty"`   // hex accent when color_mode=custom
	ColorRatio   *float64         `json:"color_ratio,omitempty"`    // 0..1, default 0.8
	TitleOffsetY int              `json:"title_offset_y,omitempty"` // -160..160 vertical title offset (1080p px)
	Background   BackgroundConfig `json:"background"`
	Posters      PostersConfig    `json:"posters"`
	Overlay      OverlayConfig    `json:"overlay"`
	Title        TextLayerConfig  `json:"title"`
	Subtitle     TextLayerConfig  `json:"subtitle"`
	Badge        BadgeConfig      `json:"badge"`
	Layers       []LayerItem      `json:"layers,omitempty"`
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
	LibraryIDs    []string `json:"library_ids"` // empty = all libraries with projects or all libraries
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

// CatalogPayload bundles all built-in FBZ styles, SubX layouts, curated themes, and font presets.
type CatalogPayload struct {
	FBZStyles     []FBZStyleSpec     `json:"fbz_styles"`
	SubXLayouts   []SubXLayoutSpec   `json:"subx_layouts"`
	CuratedThemes []CuratedThemeSpec `json:"curated_themes"`
	FontPresets   []FontPresetSpec   `json:"font_presets"`
}

// RenderRequest drives POST /preview and internal generation.
type RenderRequest struct {
	LibraryID      string       `json:"library_id,omitempty"`
	LibraryName    string       `json:"library_name,omitempty"`
	ItemCount      int          `json:"item_count,omitempty"`
	Design         DesignSchema `json:"design"`
	PreviewMode    string       `json:"preview_mode,omitempty"`    // "" = full quality, "fast" = interactive preview
	RefreshPosters bool         `json:"refresh_posters,omitempty"` // bypass per-library poster cache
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
	PosterSource string // "custom", "assets", "media", "placeholder"
	PosterCount  int
}
