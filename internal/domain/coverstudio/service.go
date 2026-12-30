package coverstudio

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/robfig/cron/v3"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/logx"
)

// Option configures a Cover Studio Service.
type Option func(*Service)

func WithDB(reader, writer *sql.DB) Option {
	return func(s *Service) {
		s.dbReader = reader
		s.dbWriter = writer
	}
}

func WithDataDir(dir string) Option {
	return func(s *Service) {
		s.dataDir = strings.TrimSpace(dir)
	}
}

func WithMediaGateway(gw MediaGateway) Option {
	return func(s *Service) {
		s.gateway = gw
	}
}

func WithClock(now func() time.Time) Option {
	return func(s *Service) {
		if now != nil {
			s.nowFn = now
		}
	}
}

func WithLogger(logger *logx.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// Service implements the MediaHub Cover Studio plugin domain.
type Service struct {
	dbReader *sql.DB
	dbWriter *sql.DB
	dataDir  string
	gateway  MediaGateway
	nowFn    func() time.Time
	logger   *logx.Logger

	store *Store
	fonts *FontManager

	jobsMu     sync.Mutex
	jobCancels map[string]context.CancelFunc
	jobsWG     sync.WaitGroup

	schedMu     sync.Mutex
	schedCron   *cron.Cron
	schedCtx    context.Context
	schedCancel context.CancelFunc
	schedLoc    *time.Location
	cronParser  cron.Parser

	posterCacheMu sync.Mutex
	posterCache   map[string]cachedLibraryPosters

	previewCacheMu    sync.Mutex
	previewCache      map[string]cachedPreviewArtifact
	previewCacheBytes int64

	fbzPreviewMu     sync.Mutex
	fbzPreviewCache  map[string][]byte
	fbzPreviewFlight map[string]*fbzPreviewCall

	typoPreviewMu     sync.Mutex
	typoPreviewCache  map[string][]byte
	typoPreviewFlight map[string]*fbzPreviewCall

	mpStateMu sync.Mutex
	thumbSeq  atomic.Uint64

	mpTaskMu      sync.Mutex
	mpTaskRunning bool
	mpTaskTotal   int
	mpTaskDone    int
	mpTaskCurrent string
	mpTaskJobID   string
	mpTaskCancel  context.CancelFunc
}

type fbzPreviewCall struct {
	done chan struct{}
	data []byte
	err  error
}

type cachedLibraryPosters struct {
	posters   [][]byte
	fetchedAt time.Time
}

type cachedPreviewArtifact struct {
	result    *RenderResult
	createdAt time.Time
}

const (
	libraryPosterCacheTTL   = 5 * time.Minute
	libraryPosterCacheMax   = 24
	previewArtifactCacheTTL = 5 * time.Minute
	previewArtifactCacheMax = 24
	previewArtifactMaxBytes = 32 << 20
)

// NewService constructs a Cover Studio Service.
func NewService(opts ...Option) *Service {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	s := &Service{
		nowFn:            func() time.Time { return time.Now().UTC() },
		jobCancels:       make(map[string]context.CancelFunc),
		schedLoc:         loc,
		cronParser:       cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow),
		posterCache:       make(map[string]cachedLibraryPosters),
		previewCache:      make(map[string]cachedPreviewArtifact),
		fbzPreviewCache:   make(map[string][]byte),
		fbzPreviewFlight:  make(map[string]*fbzPreviewCall),
		typoPreviewCache:  make(map[string][]byte),
		typoPreviewFlight: make(map[string]*fbzPreviewCall),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	s.store = NewStore(s.dbReader, s.dbWriter, s.dataDir, s.nowFn)
	fontDir := ""
	if s.dataDir != "" {
		fontDir = filepath.Join(filepath.Clean(s.dataDir), "cover_studio", "fonts")
	}
	s.fonts = NewFontManager(fontDir)
	return s
}

// EnsureSchema initializes SQLite tables, storage directories, and loads uploaded fonts into memory.
func (s *Service) EnsureSchema(ctx context.Context) error {
	if err := s.store.EnsureSchema(ctx); err != nil {
		return err
	}
	// Hydrate persisted user-uploaded fonts into FontManager.
	uploaded, err := s.store.ListUploadedFonts(ctx)
	if err == nil {
		for _, rec := range uploaded {
			raw, rErr := s.store.ReadBlob("fonts", rec.Filename)
			if rErr != nil {
				continue
			}
			if _, _, parsed, pErr := ValidateFontBytes(raw); pErr == nil && parsed != nil {
				s.fonts.RegisterUserFont(rec, parsed)
			}
		}
	}
	return nil
}

// Status returns plugin health, engine capabilities, font readiness, and counts.
func (s *Service) Status(ctx context.Context) map[string]any {
	projects, _ := s.store.ListProjects(ctx)
	templates, _ := s.store.ListTemplates(ctx)
	assets, _ := s.store.ListAssets(ctx, "")
	uploadedFonts, _ := s.store.ListUploadedFonts(ctx)
	schedules, _ := s.store.ListSchedules(ctx)
	history, _ := s.store.ListHistory(ctx, 100)
	backups, _ := s.store.ListBackups(ctx, 100)

	gatewayReady := s.gateway != nil && s.gateway.Configured()
	isFBZ := gatewayReady && s.gateway.IsFBZ(ctx)

	return map[string]any{
		"plugin_id":         PluginID,
		"ready":             true,
		"gateway_ready":     gatewayReady,
		"media_server_type": map[bool]string{true: "fbz", false: "emby"}[isFBZ],
		"has_cjk_font":      s.fonts.HasCJKFont(),
		"system_font_count": len(s.fonts.SystemFonts()),
		"upload_font_count": len(uploadedFonts),
		"fbz_style_count":   len(FBZStyles()),
		"font_preset_count": len(TypographyPresets()),
		"font_spec_count":   len(MPFontSpecs()),
		"project_count":     len(projects),
		"template_count":    len(templates),
		"asset_count":       len(assets),
		"schedule_count":    len(schedules),
		"history_count":     len(history),
		"backup_count":      len(backups),
		"max_cover_bytes":   MaxCoverBytes,
	}
}

// ---------------- Libraries & Projects ----------------

func (s *Service) ListLibraries(ctx context.Context) ([]MediaLibrary, error) {
	projects, _ := s.store.ListProjects(ctx)
	projMap := make(map[string]Project, len(projects))
	for _, p := range projects {
		projMap[p.LibraryID] = p
	}
	if s.gateway == nil || !s.gateway.Configured() {
		// Offline preview mode: return saved projects if any, or empty list cleanly.
		out := make([]MediaLibrary, 0, len(projects))
		for _, p := range projects {
			out = append(out, MediaLibrary{
				ID:         p.LibraryID,
				Name:       p.LibraryName,
				HasProject: true,
				UpdatedAt:  p.UpdatedAt,
			})
		}
		return out, nil
	}
	libs, err := s.gateway.ListLibraries(ctx)
	if err != nil {
		return nil, err
	}
	for i := range libs {
		if p, ok := projMap[libs[i].ID]; ok {
			libs[i].HasProject = true
			libs[i].UpdatedAt = p.UpdatedAt
		}
	}
	return libs, nil
}

func (s *Service) ListProjects(ctx context.Context) ([]Project, error) {
	return s.store.ListProjects(ctx)
}

func (s *Service) SaveProject(ctx context.Context, p Project) (Project, error) {
	return s.store.SaveProject(ctx, p)
}

func (s *Service) DeleteProject(ctx context.Context, libraryID string) error {
	return s.store.DeleteProject(ctx, libraryID)
}

// ---------------- Templates ----------------

func (s *Service) ListTemplates(ctx context.Context) ([]Template, error) {
	return s.store.ListTemplates(ctx)
}

func (s *Service) CreateTemplate(ctx context.Context, t Template) (Template, error) {
	t.ID = ""
	return s.store.SaveTemplate(ctx, t)
}

func (s *Service) UpdateTemplate(ctx context.Context, id string, t Template) (Template, error) {
	existing, err := s.store.GetTemplate(ctx, id)
	if err != nil {
		return Template{}, err
	}
	t.ID = existing.ID
	t.CreatedAt = existing.CreatedAt
	return s.store.SaveTemplate(ctx, t)
}

func (s *Service) DeleteTemplate(ctx context.Context, id string) error {
	return s.store.DeleteTemplate(ctx, id)
}

// TemplateExportEnvelope is the strict schema used for template JSON export/import.
type TemplateExportEnvelope struct {
	Schema      string       `json:"schema"`
	Version     int          `json:"version"`
	Name        string       `json:"name"`
	Description string       `json:"description,omitempty"`
	Tags        []string     `json:"tags,omitempty"`
	Design      DesignSchema `json:"design"`
	ExportedAt  string       `json:"exported_at,omitempty"`
}

func (s *Service) ExportTemplate(ctx context.Context, id string) (*TemplateExportEnvelope, error) {
	t, err := s.store.GetTemplate(ctx, id)
	if err != nil {
		return nil, err
	}
	return &TemplateExportEnvelope{
		Schema:      "mediahub.cover_studio.template",
		Version:     1,
		Name:        t.Name,
		Description: t.Description,
		Tags:        t.Tags,
		Design:      NormalizeDesign(t.Design),
		ExportedAt:  s.nowFn().UTC().Format(time.RFC3339),
	}, nil
}

func (s *Service) ImportTemplate(ctx context.Context, raw []byte) (Template, error) {
	if len(raw) == 0 || len(raw) > 512<<10 {
		return Template{}, fmt.Errorf("%w: invalid template payload size", ErrInvalidArgument)
	}
	var env TemplateExportEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Template{}, fmt.Errorf("%w: invalid template JSON: %v", ErrInvalidArgument, err)
	}
	if env.Schema != "" && env.Schema != "mediahub.cover_studio.template" {
		return Template{}, fmt.Errorf("%w: unsupported template schema %q", ErrInvalidArgument, env.Schema)
	}
	if env.Version != 0 && env.Version != 1 {
		return Template{}, fmt.Errorf("%w: unsupported template version %d", ErrInvalidArgument, env.Version)
	}
	name := strings.TrimSpace(env.Name)
	if name == "" || len([]rune(name)) > 80 {
		return Template{}, fmt.Errorf("%w: template name must be 1..80 characters", ErrInvalidArgument)
	}
	if env.Design.FBZStyle != "" {
		if _, ok := NormalizeFBZStyle(env.Design.FBZStyle); !ok {
			return Template{}, fmt.Errorf("%w: invalid fbz_style %q", ErrInvalidArgument, env.Design.FBZStyle)
		}
	}
	// Strip arbitrary asset IDs on import to avoid dangling cross-instance refs.
	cleanDesign := NormalizeDesign(env.Design)
	cleanDesign.Background.AssetID = ""
	cleanDesign.Posters.AssetIDs = nil

	return s.store.SaveTemplate(ctx, Template{
		Name:        name,
		Description: strings.TrimSpace(env.Description),
		Tags:        env.Tags,
		Design:      cleanDesign,
	})
}

// ---------------- Assets ----------------

func (s *Service) ListAssets(ctx context.Context, libraryID string) ([]Asset, error) {
	return s.store.ListAssets(ctx, libraryID)
}

func (s *Service) UploadAsset(ctx context.Context, name, category, libraryID string, data []byte) (Asset, error) {
	if len(data) == 0 {
		return Asset{}, fmt.Errorf("%w: empty file", ErrInvalidArgument)
	}
	if len(data) > MaxAssetUploadBytes {
		return Asset{}, ErrPayloadTooLarge
	}
	mime := emby.DetectImageMIME(data)
	ext := mimeToExt(mime)
	if ext == "" {
		return Asset{}, fmt.Errorf("%w: only PNG, JPEG, GIF, and WebP images are supported", ErrUnsupportedMedia)
	}
	img, _, err := DecodeImage(data)
	if err != nil {
		return Asset{}, err
	}
	cat := strings.ToLower(strings.TrimSpace(category))
	if cat != "background" {
		cat = "poster"
	}
	cleanName := sanitizeDisplayName(name, "asset."+ext)
	filename, err := s.store.WriteBlob("assets", ext, data)
	if err != nil {
		return Asset{}, err
	}
	a := Asset{
		ID:        uuid.NewString(),
		Name:      cleanName,
		Category:  cat,
		Source:    "upload",
		LibraryID: strings.TrimSpace(libraryID),
		MimeType:  mime,
		Width:     img.Bounds().Dx(),
		Height:    img.Bounds().Dy(),
		SizeBytes: int64(len(data)),
		Filename:  filename,
	}
	saved, err := s.store.InsertAsset(ctx, a)
	if err != nil {
		s.store.DeleteBlob("assets", filename)
		return Asset{}, err
	}
	return saved, nil
}

// ImportMediaAssets pulls poster images directly from the configured FBZ/Emby library.
func (s *Service) ImportMediaAssets(ctx context.Context, libraryID string, limit int) ([]Asset, error) {
	if s.gateway == nil || !s.gateway.Configured() {
		return nil, ErrGatewayNotReady
	}
	libID := strings.TrimSpace(libraryID)
	if libID == "" {
		return nil, fmt.Errorf("%w: library_id is required", ErrInvalidArgument)
	}
	if limit <= 0 || limit > 16 {
		limit = 8
	}
	refs, err := s.gateway.ListLibraryPosterRefs(ctx, libID, limit)
	if err != nil {
		return nil, err
	}
	imported := make([]Asset, 0, len(refs))
	for _, ref := range refs {
		raw, _, fErr := s.gateway.FetchItemImage(ctx, ref.ItemID, ref.ImagePath, 640)
		if fErr != nil || len(raw) == 0 {
			continue
		}
		mime := emby.DetectImageMIME(raw)
		ext := mimeToExt(mime)
		if ext == "" {
			continue
		}
		img, _, dErr := DecodeImage(raw)
		if dErr != nil {
			continue
		}
		fn, wErr := s.store.WriteBlob("assets", ext, raw)
		if wErr != nil {
			continue
		}
		a, iErr := s.store.InsertAsset(ctx, Asset{
			ID:        uuid.NewString(),
			Name:      sanitizeDisplayName(ref.Name, "poster."+ext),
			Category:  "poster",
			Source:    "media",
			LibraryID: libID,
			ItemID:    ref.ItemID,
			MimeType:  mime,
			Width:     img.Bounds().Dx(),
			Height:    img.Bounds().Dy(),
			SizeBytes: int64(len(raw)),
			Filename:  fn,
		})
		if iErr != nil {
			s.store.DeleteBlob("assets", fn)
			continue
		}
		imported = append(imported, a)
	}
	if len(imported) > 0 {
		s.invalidatePosterCache(libID)
	}
	return imported, nil
}

func (s *Service) GetAssetBytes(ctx context.Context, id string) ([]byte, Asset, error) {
	a, err := s.store.GetAsset(ctx, id)
	if err != nil {
		return nil, Asset{}, err
	}
	raw, err := s.store.ReadBlob("assets", a.Filename)
	if err != nil {
		return nil, Asset{}, err
	}
	return raw, *a, nil
}

func (s *Service) DeleteAsset(ctx context.Context, id string) error {
	_, err := s.store.DeleteAsset(ctx, id)
	return err
}

// ---------------- Fonts ----------------

func (s *Service) ListFonts(ctx context.Context) (map[string]any, error) {
	uploaded, err := s.store.ListUploadedFonts(ctx)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"presets": FontPresets(),
		"system":  s.fonts.SystemFonts(),
		"uploads": uploaded,
		"has_cjk": s.fonts.HasCJKFont(),
	}, nil
}

func (s *Service) UploadFont(ctx context.Context, name string, data []byte) (FontRecord, error) {
	format, hasCJK, parsed, err := ValidateFontBytes(data)
	if err != nil {
		return FontRecord{}, err
	}
	cleanName := sanitizeDisplayName(name, "custom."+format)
	family := strings.TrimSuffix(cleanName, filepath.Ext(cleanName))
	fn, err := s.store.WriteBlob("fonts", format, data)
	if err != nil {
		return FontRecord{}, err
	}
	rec := FontRecord{
		ID:        uuid.NewString(),
		Name:      cleanName,
		Family:    family,
		Source:    "upload",
		Format:    format,
		HasCJK:    hasCJK,
		SizeBytes: int64(len(data)),
		Filename:  fn,
	}
	saved, err := s.store.InsertFont(ctx, rec)
	if err != nil {
		s.store.DeleteBlob("fonts", fn)
		return FontRecord{}, err
	}
	s.fonts.RegisterUserFont(saved, parsed)
	return saved, nil
}

func (s *Service) DeleteFont(ctx context.Context, id string) error {
	rec, err := s.store.DeleteFont(ctx, id)
	if err != nil {
		return err
	}
	s.fonts.RemoveUserFontByFilename(rec.ID, rec.Filename)
	return nil
}

// ---------------- Rendering & Preview ----------------

func fbzStylePrefersBackdrop(styleID string) bool {
	spec, ok := NormalizeFBZStyle(styleID)
	if !ok {
		return true
	}
	return !spec.PreferPoster
}

func (s *Service) invalidatePosterCache(libraryID string) {
	if s == nil {
		return
	}
	key := strings.TrimSpace(libraryID)
	s.posterCacheMu.Lock()
	if key == "" {
		clear(s.posterCache)
	} else {
		prefix := key + "|"
		for k := range s.posterCache {
			if k == key || strings.HasPrefix(k, prefix) {
				delete(s.posterCache, k)
			}
		}
	}
	s.posterCacheMu.Unlock()
}

func (s *Service) fetchLibraryPostersCached(ctx context.Context, libraryID string, refresh bool, preferBackdrop bool) [][]byte {
	return s.fetchLibraryPostersWithOptions(ctx, libraryID, refresh, "auto", preferBackdrop, "DateCreated", 8)
}

func (s *Service) fetchLibraryPostersWithOptions(ctx context.Context, libraryID string, refresh bool, usePrimary string, preferBackdrop bool, sortBy string, limit int) [][]byte {
	key := strings.TrimSpace(libraryID)
	if key == "" || s.gateway == nil || !s.gateway.Configured() {
		return nil
	}
	if limit < 4 {
		limit = 8
	}
	if limit > 12 {
		limit = 12
	}
	if sortBy == "" {
		sortBy = "DateCreated"
	}
	modeTag := "auto_primary"
	switch usePrimary {
	case "true":
		modeTag = "only_primary"
	case "false":
		modeTag = "only_backdrop"
	default:
		if preferBackdrop {
			modeTag = "auto_backdrop"
		}
	}
	cacheKey := fmt.Sprintf("%s|%s|%s|%d", key, modeTag, sortBy, limit)
	now := s.nowFn()
	if !refresh && sortBy != "Random" {
		s.posterCacheMu.Lock()
		if entry, ok := s.posterCache[cacheKey]; ok && now.Sub(entry.fetchedAt) < libraryPosterCacheTTL {
			out := make([][]byte, len(entry.posters))
			copy(out, entry.posters)
			s.posterCacheMu.Unlock()
			return out
		}
		s.posterCacheMu.Unlock()
	}

	fetchCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var (
		refs []MediaPosterRef
		err  error
	)
	if sg, ok := s.gateway.(SortableMediaGateway); ok {
		refs, err = sg.ListLibraryPosterRefsSorted(fetchCtx, key, limit, sortBy)
	} else {
		refs, err = s.gateway.ListLibraryPosterRefs(fetchCtx, key, limit)
	}
	if err != nil || len(refs) == 0 {
		return nil
	}

	// Fetch item images concurrently (4 workers, bounded per-image timeout).
	results := make([][]byte, len(refs))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, ref := range refs {
		idx := i
		r := ref
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-fetchCtx.Done():
				return
			}
			itemCtx, itemCancel := context.WithTimeout(fetchCtx, 3500*time.Millisecond)
			defer itemCancel()
			tryBackdrop := func() bool {
				if strings.TrimSpace(r.BackdropImagePath) == "" {
					return false
				}
				if raw, _, fErr := s.gateway.FetchItemImage(itemCtx, r.ItemID, r.BackdropImagePath, 960); fErr == nil && len(raw) > 0 {
					results[idx] = raw
					return true
				}
				return false
			}
			tryPrimary := func() bool {
				if raw, _, fErr := s.gateway.FetchItemImage(itemCtx, r.ItemID, r.ImagePath, 600); fErr == nil && len(raw) > 0 {
					results[idx] = raw
					return true
				}
				return false
			}
			switch usePrimary {
			case "true":
				tryPrimary()
			case "false":
				if !tryBackdrop() {
					tryPrimary()
				}
			default:
				if preferBackdrop {
					if !tryBackdrop() {
						tryPrimary()
					}
				} else {
					if !tryPrimary() {
						tryBackdrop()
					}
				}
			}
		}()
	}
	wg.Wait()

	posters := make([][]byte, 0, len(results))
	for _, raw := range results {
		if len(raw) > 0 {
			posters = append(posters, raw)
		}
	}
	if len(posters) > 0 && sortBy != "Random" {
		s.posterCacheMu.Lock()
		if len(s.posterCache) >= libraryPosterCacheMax {
			var oldestKey string
			var oldestTime time.Time
			for k, v := range s.posterCache {
				if oldestKey == "" || v.fetchedAt.Before(oldestTime) {
					oldestKey = k
					oldestTime = v.fetchedAt
				}
			}
			if oldestKey != "" {
				delete(s.posterCache, oldestKey)
			}
		}
		cached := make([][]byte, len(posters))
		copy(cached, posters)
		s.posterCache[cacheKey] = cachedLibraryPosters{posters: cached, fetchedAt: now}
		s.posterCacheMu.Unlock()
	}
	return posters
}

// StorePreviewArtifact saves a rendered preview in a bounded in-memory TTL cache
// and returns an unguessable token served via GET /api/plugins/cover_studio/preview/{token}.
func (s *Service) StorePreviewArtifact(res *RenderResult) string {
	if s == nil || res == nil || len(res.Data) == 0 {
		return ""
	}
	now := s.nowFn()
	token := strings.ReplaceAll(uuid.NewString(), "-", "")
	s.previewCacheMu.Lock()
	defer s.previewCacheMu.Unlock()

	for k, v := range s.previewCache {
		if now.Sub(v.createdAt) >= previewArtifactCacheTTL {
			s.previewCacheBytes -= int64(len(v.result.Data))
			delete(s.previewCache, k)
		}
	}
	for len(s.previewCache) >= previewArtifactCacheMax ||
		(len(s.previewCache) > 0 && s.previewCacheBytes+int64(len(res.Data)) > previewArtifactMaxBytes) {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range s.previewCache {
			if oldestKey == "" || v.createdAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.createdAt
			}
		}
		if oldestKey == "" {
			break
		}
		s.previewCacheBytes -= int64(len(s.previewCache[oldestKey].result.Data))
		delete(s.previewCache, oldestKey)
	}
	s.previewCache[token] = cachedPreviewArtifact{
		result:    res,
		createdAt: now,
	}
	s.previewCacheBytes += int64(len(res.Data))
	return token
}

// GetPreviewArtifact retrieves a previously rendered preview by token.
func (s *Service) GetPreviewArtifact(token string) (*RenderResult, bool) {
	if s == nil {
		return nil, false
	}
	key := strings.TrimSpace(token)
	if key == "" {
		return nil, false
	}
	now := s.nowFn()
	s.previewCacheMu.Lock()
	defer s.previewCacheMu.Unlock()
	entry, ok := s.previewCache[key]
	if !ok {
		return nil, false
	}
	if now.Sub(entry.createdAt) >= previewArtifactCacheTTL {
		s.previewCacheBytes -= int64(len(entry.result.Data))
		delete(s.previewCache, key)
		return nil, false
	}
	return entry.result, true
}

func fbzStylePreviewSubtitle(styleID string) string {
	switch styleID {
	case "fbz_prologue":
		return "PROLOGUE"
	case "fbz_imax":
		return "IMAX CINEMA"
	case "fbz_404":
		return "NOT FOUND"
	case "fbz_trailer":
		return "TRAILER"
	case "fbz_surround":
		return "SURROUND"
	case "fbz_depth":
		return "DEPTH"
	case "fbz_detail":
		return "DETAIL"
	case "fbz_fan":
		return "FAN GALLERY"
	default:
		return "CINEMA"
	}
}

// GetFBZStylePreview returns a cached animated GIF preview for one of the 8 MP styles.
func (s *Service) GetFBZStylePreview(ctx context.Context, styleID string) ([]byte, error) {
	data, _, err := s.GetFBZStylePreviewVariant(ctx, styleID, "animated", false)
	return data, err
}

// GetFBZStylePreviewVariant returns a static JPEG or animated GIF preview for one
// of the 8 MP styles, optionally serving a generated local library preview when useLocal is true.
func (s *Service) GetFBZStylePreviewVariant(ctx context.Context, styleID, variant string, useLocal bool) ([]byte, string, error) {
	spec, ok := NormalizeFBZStyle(styleID)
	if !ok {
		return nil, "", fmt.Errorf("%w: unknown style %q", ErrInvalidArgument, styleID)
	}
	v := strings.ToLower(strings.TrimSpace(variant))
	if v == "" {
		v = "animated"
	}
	if v != "animated" && v != "static" {
		return nil, "", fmt.Errorf("%w: invalid variant %q", ErrInvalidArgument, variant)
	}
	mime := "image/gif"
	ext := "gif"
	if v == "static" {
		mime = "image/jpeg"
		ext = "jpg"
	}
	if useLocal {
		fn := fmt.Sprintf("style_%d_%s.%s", spec.Index, v, ext)
		if full, pErr := s.store.LocalPreviewPath(fn); pErr == nil {
			if raw, rErr := readFileBounded(full, MaxCoverBytes); rErr == nil && len(raw) > 0 {
				return raw, mime, nil
			}
		}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	cacheKey := spec.ID + ":" + v
	s.fbzPreviewMu.Lock()
	if cached, found := s.fbzPreviewCache[cacheKey]; found && len(cached) > 0 {
		out := append([]byte(nil), cached...)
		s.fbzPreviewMu.Unlock()
		return out, mime, nil
	}
	if inflight, busy := s.fbzPreviewFlight[cacheKey]; busy {
		s.fbzPreviewMu.Unlock()
		select {
		case <-inflight.done:
			if inflight.err != nil {
				return nil, "", inflight.err
			}
			return append([]byte(nil), inflight.data...), mime, nil
		case <-ctx.Done():
			return nil, "", ctx.Err()
		}
	}
	call := &fbzPreviewCall{done: make(chan struct{})}
	s.fbzPreviewFlight[cacheKey] = call
	s.fbzPreviewMu.Unlock()

	var (
		data []byte
		err  error
	)
	defer func() {
		s.fbzPreviewMu.Lock()
		delete(s.fbzPreviewFlight, cacheKey)
		if err == nil && len(data) > 0 {
			s.fbzPreviewCache[cacheKey] = append([]byte(nil), data...)
		}
		s.fbzPreviewMu.Unlock()
		call.data = data
		call.err = err
		close(call.done)
	}()

	pw, ph := 360, 203
	if spec.PreferPoster {
		pw, ph = 220, 330
	}
	posterBytes := make([][]byte, 0, max(spec.Slots, 6))
	for i := 0; i < max(spec.Slots, 6); i++ {
		img := GeneratePlaceholderPoster(nil, pw, ph, i+1, "")
		raw, _, encErr := EncodeStatic(img, "jpeg")
		if encErr == nil && len(raw) > 0 {
			posterBytes = append(posterBytes, raw)
		}
	}

	d := DefaultDesign()
	d.Mode = "fbz"
	d.FBZStyle = spec.ID
	d.Animated = v == "animated"
	if d.Animated {
		d.Format = "gif"
		d.Frames = 12
		d.FPS = 10
	} else {
		d.Format = "jpeg"
		d.Frames = 1
	}
	d.AnimDuration = 12
	d.ReduceColors = "medium"
	d.Title.Text = spec.Name
	d.Subtitle.Text = fbzStylePreviewSubtitle(spec.ID)
	d.Badge.Visible = boolPtr(false)

	renderCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, rErr := RenderFBZContext(renderCtx, s.fonts, RenderRequest{
		Design:      d,
		PreviewMode: "card",
		PosterBytes: posterBytes,
	})
	if rErr != nil {
		err = rErr
		return nil, "", err
	}
	data = res.Data
	return append([]byte(nil), data...), mime, nil
}

// FetchCurrentLibraryCover retrieves the library's current live cover from FBZ/Emby.
func (s *Service) FetchCurrentLibraryCover(ctx context.Context, libraryID string) ([]byte, string, error) {
	if s.gateway == nil || !s.gateway.Configured() {
		return nil, "", ErrGatewayNotReady
	}
	libID := strings.TrimSpace(libraryID)
	if libID == "" {
		return nil, "", fmt.Errorf("%w: library_id is required", ErrInvalidArgument)
	}
	raw, mimeType, err := s.gateway.FetchLibraryCover(ctx, libID)
	if err != nil {
		return nil, "", err
	}
	if len(raw) == 0 {
		return nil, "", ErrNotFound
	}
	return raw, mimeType, nil
}

// RenderPreview renders a cover synchronously using uploaded/imported assets,
// live media server posters (when available), or geometric placeholder posters.
func (s *Service) RenderPreview(ctx context.Context, req RenderRequest) (*RenderResult, error) {
	d := NormalizeDesign(req.Design)
	req.Design = d

	// Resolve item count if badge.auto_count is requested and not supplied.
	if req.ItemCount <= 0 && d.Badge.AutoCount && req.LibraryID != "" && s.gateway != nil && s.gateway.Configured() {
		cntCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		if cnt, err := s.gateway.GetLibraryItemCount(cntCtx, req.LibraryID); err == nil && cnt > 0 {
			req.ItemCount = cnt
		}
		cancel()
	}

	// Load custom background asset if configured.
	if len(req.BgBytes) == 0 && strings.TrimSpace(d.Background.AssetID) != "" {
		if raw, _, err := s.GetAssetBytes(ctx, d.Background.AssetID); err == nil {
			req.BgBytes = raw
		}
	}

	// Gather posters: explicit PosterBytes -> covers_input custom folder -> explicit asset_ids -> live media -> library assets -> placeholders.
	posterSource := "placeholder"
	if len(req.PosterBytes) > 0 {
		posterSource = "custom"
	}
	if len(req.PosterBytes) == 0 && strings.TrimSpace(req.CoversInputDir) != "" && strings.TrimSpace(req.LibraryName) != "" {
		if folderPosters := loadCustomFolderPosters(req.CoversInputDir, req.LibraryName, max(d.AnimImageCount, 8)); len(folderPosters) > 0 {
			req.PosterBytes = folderPosters
			posterSource = "folder"
		}
	}
	if len(req.PosterBytes) == 0 && len(d.Posters.AssetIDs) > 0 {
		for _, aid := range d.Posters.AssetIDs {
			if raw, _, err := s.GetAssetBytes(ctx, aid); err == nil {
				req.PosterBytes = append(req.PosterBytes, raw)
			}
		}
		if len(req.PosterBytes) > 0 {
			posterSource = "custom"
		}
	}
	preferBackdrop := fbzStylePrefersBackdrop(d.FBZStyle)
	wantLimit := max(d.AnimImageCount, 8)
	if len(req.PosterBytes) == 0 && req.RefreshPosters && req.LibraryID != "" && s.gateway != nil && s.gateway.Configured() {
		if fetched := s.fetchLibraryPostersWithOptions(ctx, req.LibraryID, true, d.UsePrimary, preferBackdrop, req.SortBy, wantLimit); len(fetched) > 0 {
			req.PosterBytes = fetched
			posterSource = "media"
		}
	}
	if len(req.PosterBytes) == 0 && req.LibraryID != "" {
		if assets, err := s.store.ListAssets(ctx, req.LibraryID); err == nil {
			for _, a := range assets {
				if a.Category != "poster" {
					continue
				}
				if raw, err := s.store.ReadBlob("assets", a.Filename); err == nil {
					req.PosterBytes = append(req.PosterBytes, raw)
				}
				if len(req.PosterBytes) >= wantLimit {
					break
				}
			}
		}
		if len(req.PosterBytes) > 0 {
			posterSource = "assets"
		}
	}
	if len(req.PosterBytes) == 0 && !req.RefreshPosters && req.LibraryID != "" && s.gateway != nil && s.gateway.Configured() {
		if fetched := s.fetchLibraryPostersWithOptions(ctx, req.LibraryID, false, d.UsePrimary, preferBackdrop, req.SortBy, wantLimit); len(fetched) > 0 {
			req.PosterBytes = fetched
			posterSource = "media"
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	res, err := RenderFBZContext(ctx, s.fonts, req)
	if err != nil {
		return nil, err
	}
	res.PosterSource = posterSource
	res.PosterCount = len(req.PosterBytes)
	return res, nil
}

// ---------------- Async Generation Jobs, History & Backups ----------------

// GenerateRequest triggers single-library or batch generation (optionally applying to FBZ/Emby).
type GenerateRequest struct {
	LibraryID     string        `json:"library_id,omitempty"`
	LibraryName   string        `json:"library_name,omitempty"`
	LibraryIDs    []string      `json:"library_ids,omitempty"`
	Design        *DesignSchema `json:"design,omitempty"`
	TemplateID    string        `json:"template_id,omitempty"`
	ApplyToServer bool          `json:"apply_to_server"`
}

func (s *Service) StartGenerateJob(ctx context.Context, req GenerateRequest, kind string) (Job, error) {
	libIDs := make([]string, 0, len(req.LibraryIDs)+1)
	seen := make(map[string]bool)
	addLib := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			libIDs = append(libIDs, id)
		}
	}
	addLib(req.LibraryID)
	for _, id := range req.LibraryIDs {
		addLib(id)
	}
	if len(libIDs) == 0 {
		// If empty, attempt to pull all libraries from media server or saved projects.
		if libs, err := s.ListLibraries(ctx); err == nil {
			for _, l := range libs {
				addLib(l.ID)
			}
		}
	}
	if len(libIDs) == 0 {
		addLib("preview-offline")
	}
	if kind == "" {
		if len(libIDs) > 1 {
			kind = "batch"
		} else {
			kind = "single"
		}
	}

	job, err := s.store.SaveJob(ctx, Job{
		ID:            uuid.NewString(),
		Kind:          kind,
		Status:        "pending",
		LibraryIDs:    libIDs,
		ApplyToServer: req.ApplyToServer,
		TotalCount:    len(libIDs),
	})
	if err != nil {
		return Job{}, err
	}

	jobCtx, cancel := context.WithCancel(context.Background())
	s.jobsMu.Lock()
	s.jobCancels[job.ID] = cancel
	s.jobsMu.Unlock()

	s.jobsWG.Add(1)
	go func() {
		defer s.jobsWG.Done()
		defer func() {
			s.jobsMu.Lock()
			delete(s.jobCancels, job.ID)
			s.jobsMu.Unlock()
			cancel()
		}()
		s.runGenerateJob(jobCtx, job, req)
	}()

	return job, nil
}

func (s *Service) runGenerateJob(ctx context.Context, job Job, req GenerateRequest) {
	markCancelled := func() {
		job.Status = "cancelled"
		job.FinishedAt = s.nowFn().UTC().Format(SQLiteTimeLayout)
		_, _ = s.store.SaveJob(context.Background(), job)
	}
	if ctx.Err() != nil {
		markCancelled()
		return
	}
	job.Status = "running"
	_, _ = s.store.SaveJob(context.Background(), job)

	// Build library name + item count lookup if gateway is configured.
	libMeta := make(map[string]MediaLibrary)
	if libs, err := s.ListLibraries(ctx); err == nil {
		for _, l := range libs {
			libMeta[l.ID] = l
		}
	}

	var tplDesign *DesignSchema
	if strings.TrimSpace(req.TemplateID) != "" {
		if tpl, err := s.store.GetTemplate(ctx, req.TemplateID); err == nil {
			d := tpl.Design
			tplDesign = &d
		}
	}

	for _, libID := range job.LibraryIDs {
		if ctx.Err() != nil {
			markCancelled()
			return
		}

		libName := req.LibraryName
		itemCount := 0
		if meta, ok := libMeta[libID]; ok {
			if meta.Name != "" {
				libName = meta.Name
			}
			itemCount = meta.ItemCount
		}

		design := DefaultDesign()
		usedDefault := false
		fromTemplate := false
		if req.Design != nil {
			design = NormalizeDesign(*req.Design)
		} else if tplDesign != nil {
			design = NormalizeDesign(*tplDesign)
			fromTemplate = true
		} else if proj, err := s.store.GetProject(ctx, libID); err == nil {
			design = NormalizeDesign(proj.Design)
			if libName == "" {
				libName = proj.LibraryName
			}
		} else {
			usedDefault = true
		}
		if (usedDefault || (fromTemplate && len(job.LibraryIDs) > 1)) && libName != "" {
			design.Title.Text = libName
		} else if strings.TrimSpace(design.Title.Text) == "" && libName != "" {
			design.Title.Text = libName
		}

		res, err := s.RenderPreview(ctx, RenderRequest{
			LibraryID:   libID,
			LibraryName: libName,
			ItemCount:   itemCount,
			Design:      design,
		})
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				markCancelled()
				return
			}
			job.DoneCount++
			job.FailedCount++
			job.LastError = err.Error()
			_, _ = s.store.SaveJob(context.Background(), job)
			continue
		}
		if ctx.Err() != nil {
			markCancelled()
			return
		}

		uploadTarget := ""
		applied := false
		if req.ApplyToServer {
			if s.gateway == nil || !s.gateway.Configured() {
				job.DoneCount++
				job.FailedCount++
				job.LastError = ErrGatewayNotReady.Error()
				_, _ = s.store.SaveJob(context.Background(), job)
				continue
			}
			// Backup existing library cover BEFORE overwriting.
			if oldBytes, oldMime, bErr := s.gateway.FetchLibraryCover(ctx, libID); bErr == nil && len(oldBytes) > 0 {
				if ext := mimeToExt(oldMime); ext != "" {
					if bFn, wErr := s.store.WriteBlob("backups", ext, oldBytes); wErr == nil {
						_, _ = s.store.InsertBackup(ctx, BackupRecord{
							ID:          uuid.NewString(),
							LibraryID:   libID,
							LibraryName: libName,
							MimeType:    oldMime,
							SizeBytes:   int64(len(oldBytes)),
							Filename:    bFn,
						})
					}
				}
			}
			if ctx.Err() != nil {
				markCancelled()
				return
			}
			target, uErr := s.gateway.UploadLibraryCover(ctx, libID, res.Data, res.MimeType)
			if uErr != nil {
				if ctx.Err() != nil || errors.Is(uErr, context.Canceled) || errors.Is(uErr, context.DeadlineExceeded) {
					markCancelled()
					return
				}
				job.DoneCount++
				job.FailedCount++
				job.LastError = uErr.Error()
				_, _ = s.store.SaveJob(context.Background(), job)
				continue
			}
			applied = true
			uploadTarget = target
			s.bumpLibraryThumbVersion(libID)
		}

		ext := mimeToExt(res.MimeType)
		if ext == "" {
			ext = "png"
		}
		hFn, wErr := s.store.WriteBlob("history", ext, res.Data)
		if wErr == nil {
			styleOrLayout := design.FBZStyle
			hist, iErr := s.store.InsertHistory(ctx, HistoryRecord{
				ID:            uuid.NewString(),
				JobID:         job.ID,
				LibraryID:     libID,
				LibraryName:   libName,
				Mode:          design.Mode,
				StyleOrLayout: styleOrLayout,
				Format:        res.Format,
				MimeType:      res.MimeType,
				Width:         res.Width,
				Height:        res.Height,
				SizeBytes:     int64(len(res.Data)),
				Applied:       applied,
				UploadTarget:  uploadTarget,
				Filename:      hFn,
			})
			if iErr == nil {
				job.OutputHistoryID = hist.ID
				job.OutputMime = res.MimeType
			}
		}

		job.DoneCount++
		job.SuccessCount++
		_, _ = s.store.SaveJob(context.Background(), job)
	}

	if ctx.Err() != nil {
		markCancelled()
		return
	}
	if job.FailedCount > 0 && job.SuccessCount == 0 {
		job.Status = "failed"
	} else {
		job.Status = "succeeded"
	}
	job.FinishedAt = s.nowFn().UTC().Format(SQLiteTimeLayout)
	_, _ = s.store.SaveJob(context.Background(), job)
}

func (s *Service) ListJobs(ctx context.Context) ([]Job, error) {
	return s.store.ListJobs(ctx, 50)
}

func (s *Service) GetJob(ctx context.Context, id string) (*Job, error) {
	return s.store.GetJob(ctx, id)
}

func (s *Service) CancelJob(ctx context.Context, id string) (Job, error) {
	job, err := s.store.GetJob(ctx, id)
	if err != nil {
		return Job{}, err
	}
	if job.Status != "pending" && job.Status != "running" {
		return Job{}, ErrJobNotCancellable
	}
	s.jobsMu.Lock()
	cancel, ok := s.jobCancels[id]
	s.jobsMu.Unlock()
	if ok && cancel != nil {
		cancel()
	}
	job.Status = "cancelled"
	job.FinishedAt = s.nowFn().UTC().Format(SQLiteTimeLayout)
	return s.store.SaveJob(ctx, *job)
}

func (s *Service) DownloadJobOutput(ctx context.Context, id string) ([]byte, HistoryRecord, error) {
	job, err := s.store.GetJob(ctx, id)
	if err != nil {
		return nil, HistoryRecord{}, err
	}
	if job.OutputHistoryID == "" {
		return nil, HistoryRecord{}, ErrNotFound
	}
	return s.GetHistoryImage(ctx, job.OutputHistoryID)
}

func (s *Service) ListHistory(ctx context.Context) ([]HistoryRecord, error) {
	return s.store.ListHistory(ctx, 60)
}

func (s *Service) GetHistoryImage(ctx context.Context, id string) ([]byte, HistoryRecord, error) {
	h, err := s.store.GetHistory(ctx, id)
	if err != nil {
		return nil, HistoryRecord{}, err
	}
	raw, err := s.store.ReadBlob("history", h.Filename)
	if err != nil {
		return nil, HistoryRecord{}, err
	}
	return raw, *h, nil
}

func (s *Service) ListBackups(ctx context.Context) ([]BackupRecord, error) {
	return s.store.ListBackups(ctx, 60)
}

func (s *Service) GetBackupImage(ctx context.Context, id string) ([]byte, BackupRecord, error) {
	b, err := s.store.GetBackup(ctx, id)
	if err != nil {
		return nil, BackupRecord{}, err
	}
	raw, err := s.store.ReadBlob("backups", b.Filename)
	if err != nil {
		return nil, BackupRecord{}, err
	}
	return raw, *b, nil
}

// RestoreBackup writes a previously backed-up cover back to FBZ/Emby.
func (s *Service) RestoreBackup(ctx context.Context, id string) (BackupRecord, string, error) {
	if s.gateway == nil || !s.gateway.Configured() {
		return BackupRecord{}, "", ErrGatewayNotReady
	}
	b, err := s.store.GetBackup(ctx, id)
	if err != nil {
		return BackupRecord{}, "", err
	}
	raw, err := s.store.ReadBlob("backups", b.Filename)
	if err != nil {
		return BackupRecord{}, "", err
	}
	uploadBytes := raw
	uploadMime := strings.ToLower(strings.TrimSpace(b.MimeType))
	if idx := strings.Index(uploadMime, ";"); idx >= 0 {
		uploadMime = strings.TrimSpace(uploadMime[:idx])
	}
	switch uploadMime {
	case "image/png", "image/jpeg", "image/jpg", "image/gif":
		// Supported directly by FBZ/Emby cover upload APIs.
	default:
		img, _, dErr := DecodeImage(raw)
		if dErr != nil {
			return BackupRecord{}, "", dErr
		}
		encBytes, encMime, eErr := EncodeStatic(img, "png")
		if eErr != nil {
			return BackupRecord{}, "", eErr
		}
		if len(encBytes) > MaxCoverBytes {
			encBytes, encMime, eErr = EncodeStatic(img, "jpeg")
			if eErr != nil {
				return BackupRecord{}, "", eErr
			}
		}
		uploadBytes = encBytes
		uploadMime = encMime
	}
	target, err := s.gateway.UploadLibraryCover(ctx, b.LibraryID, uploadBytes, uploadMime)
	if err != nil {
		return BackupRecord{}, "", err
	}
	s.bumpLibraryThumbVersion(b.LibraryID)
	_ = s.store.MarkBackupRestored(ctx, b.ID)
	b.RestoredAt = s.nowFn().UTC().Format(SQLiteTimeLayout)
	return *b, target, nil
}

// ---------------- Schedules (5-field Asia/Shanghai Cron) ----------------

// ValidateCron validates a standard 5-field cron expression and returns its next Asia/Shanghai run time.
func (s *Service) ValidateCron(expr string) (time.Time, error) {
	clean := strings.TrimSpace(expr)
	fields := strings.Fields(clean)
	if len(fields) != 5 {
		return time.Time{}, fmt.Errorf("%w: cron expression must have exactly 5 fields (min hour dom month dow)", ErrInvalidArgument)
	}
	sched, err := s.cronParser.Parse(clean)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: invalid cron expression: %v", ErrInvalidArgument, err)
	}
	now := s.nowFn().In(s.schedLoc)
	return sched.Next(now), nil
}

func (s *Service) ListSchedules(ctx context.Context) ([]Schedule, error) {
	items, err := s.store.ListSchedules(ctx)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].Enabled {
			if next, vErr := s.ValidateCron(items[i].CronExpr); vErr == nil {
				items[i].NextRunAt = next.Format(time.RFC3339)
			}
		}
	}
	return items, nil
}

func (s *Service) SaveSchedule(ctx context.Context, sc Schedule) (Schedule, error) {
	sc.Name = strings.TrimSpace(sc.Name)
	if sc.Name == "" {
		return Schedule{}, fmt.Errorf("%w: schedule name is required", ErrInvalidArgument)
	}
	next, err := s.ValidateCron(sc.CronExpr)
	if err != nil {
		return Schedule{}, err
	}
	sc.Timezone = "Asia/Shanghai"
	saved, err := s.store.SaveSchedule(ctx, sc)
	if err != nil {
		return Schedule{}, err
	}
	if saved.Enabled {
		saved.NextRunAt = next.Format(time.RFC3339)
	}
	s.reloadScheduler()
	return saved, nil
}

func (s *Service) DeleteSchedule(ctx context.Context, id string) error {
	if err := s.store.DeleteSchedule(ctx, id); err != nil {
		return err
	}
	s.reloadScheduler()
	return nil
}

// RunScheduleNow immediately executes a saved schedule and returns the created Job.
func (s *Service) RunScheduleNow(ctx context.Context, id string) (Job, error) {
	schedules, err := s.store.ListSchedules(ctx)
	if err != nil {
		return Job{}, err
	}
	var target *Schedule
	for i := range schedules {
		if schedules[i].ID == strings.TrimSpace(id) {
			sc := schedules[i]
			target = &sc
			break
		}
	}
	if target == nil {
		return Job{}, ErrNotFound
	}
	job, err := s.StartGenerateJob(ctx, GenerateRequest{
		LibraryIDs:    target.LibraryIDs,
		TemplateID:    target.TemplateID,
		ApplyToServer: target.ApplyToServer,
	}, "schedule")
	lastRunAt := s.nowFn().UTC().Format(SQLiteTimeLayout)
	if err != nil {
		_ = s.store.UpdateScheduleRunStatus(context.Background(), target.ID, lastRunAt, "failed", err.Error())
		return Job{}, err
	}
	_ = s.store.UpdateScheduleRunStatus(context.Background(), target.ID, lastRunAt, "triggered:"+job.ID, "")
	return job, nil
}

// StartScheduler starts the Asia/Shanghai robfig/cron scheduler and loads persisted schedules.
func (s *Service) StartScheduler(ctx context.Context) {
	s.schedMu.Lock()
	if s.schedCtx != nil {
		s.schedMu.Unlock()
		return
	}
	s.schedCtx, s.schedCancel = context.WithCancel(ctx)
	s.schedMu.Unlock()
	s.reloadScheduler()
}

// StopScheduler cleanly stops the cron scheduler and waits for running jobs to finish.
func (s *Service) StopScheduler() {
	s.schedMu.Lock()
	if s.schedCancel != nil {
		s.schedCancel()
		s.schedCancel = nil
	}
	c := s.schedCron
	s.schedCron = nil
	s.schedCtx = nil
	s.schedMu.Unlock()

	if c != nil {
		stopCtx := c.Stop()
		select {
		case <-stopCtx.Done():
		case <-time.After(3 * time.Second):
		}
	}
	// Cancel any in-flight generation jobs cleanly.
	s.jobsMu.Lock()
	for _, cancel := range s.jobCancels {
		if cancel != nil {
			cancel()
		}
	}
	s.jobsMu.Unlock()
	s.mpTaskMu.Lock()
	if s.mpTaskCancel != nil {
		s.mpTaskCancel()
	}
	s.mpTaskMu.Unlock()
	s.jobsWG.Wait()
}

func (s *Service) reloadScheduler() {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	if s.schedCtx == nil {
		return
	}
	if s.schedCron != nil {
		s.schedCron.Stop()
	}
	c := cron.New(cron.WithLocation(s.schedLoc), cron.WithParser(s.cronParser))
	schedules, err := s.store.ListSchedules(context.Background())
	if err == nil {
		for _, item := range schedules {
			if !item.Enabled {
				continue
			}
			sc := item
			_, _ = c.AddFunc(sc.CronExpr, func() {
				s.executeSchedule(sc)
			})
		}
	}
	// Also register MP settings cron schedule when enabled & valid.
	mpCfg := s.GetMPSettings(context.Background())
	if mpCfg.Enabled && strings.TrimSpace(mpCfg.Cron) != "" {
		if _, vErr := s.ValidateCron(mpCfg.Cron); vErr == nil {
			_, _ = c.AddFunc(mpCfg.Cron, func() {
				_, _ = s.StartMPGenerateNow(context.Background(), "", true)
			})
		}
	}
	c.Start()
	s.schedCron = c
}

func (s *Service) executeSchedule(sc Schedule) {
	runCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	job, err := s.StartGenerateJob(runCtx, GenerateRequest{
		LibraryIDs:    sc.LibraryIDs,
		TemplateID:    sc.TemplateID,
		ApplyToServer: sc.ApplyToServer,
	}, "schedule")
	lastRunAt := s.nowFn().UTC().Format(SQLiteTimeLayout)
	lastStatus := ""
	lastError := ""
	if err != nil {
		lastStatus = "failed"
		lastError = err.Error()
	} else {
		lastStatus = "triggered:" + job.ID
	}
	_ = s.store.UpdateScheduleRunStatus(context.Background(), sc.ID, lastRunAt, lastStatus, lastError)
}

func (s *Service) nextThumbVersion() string {
	return fmt.Sprintf("%d-%d", s.nowFn().UnixNano(), s.thumbSeq.Add(1))
}

func (s *Service) bumpLibraryThumbVersion(libID string) {
	s.mpStateMu.Lock()
	defer s.mpStateMu.Unlock()
	statuses := s.getLibraryStatuses(context.Background())
	st, ok := statuses[libID]
	if !ok {
		st = LibraryRunStatus{
			OK:   true,
			Time: s.nowFn().In(s.schedLoc).Format("01-02 15:04"),
		}
	}
	st.ThumbVersion = s.nextThumbVersion()
	statuses[libID] = st
	_ = s.saveLibraryStatuses(context.Background(), statuses)
}

func mimeToExt(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return "png"
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	default:
		return ""
	}
}

func sanitizeDisplayName(raw, fallback string) string {
	base := filepath.Base(strings.TrimSpace(raw))
	base = strings.NewReplacer("\r", "", "\n", "", "/", "_", "\\", "_", "..", "_").Replace(base)
	if base == "" || base == "." {
		return fallback
	}
	if len([]rune(base)) > 80 {
		base = string([]rune(base)[:80])
	}
	return base
}

func sanitizeHeaderFilename(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	out := strings.Trim(b.String(), ".")
	if len(out) > 64 {
		out = strings.Trim(out[:64], ".")
	}
	if out == "" {
		return fallback
	}
	return out
}
