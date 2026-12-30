package coverstudio

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	mpStateKeySettings     = "mp_settings"
	mpStateKeyLibStyles    = "mp_library_styles"
	mpStateKeyLibStatus    = "mp_library_status"
	mpStateKeyLastRun      = "mp_last_run"
	mpStateKeyLocalPreview = "mp_local_preview"
)

var safeLibraryIDRe = regexp.MustCompile(`^[A-Za-z0-9._:@-]{1,128}$`)

func validateSafeID(id string) (string, error) {
	s := strings.TrimSpace(id)
	if s == "" {
		return "", ErrInvalidArgument
	}
	if strings.Contains(s, "..") || strings.ContainsAny(s, "/\\\x00") || !safeLibraryIDRe.MatchString(s) {
		return "", ErrPathTraversal
	}
	return s, nil
}

// ---------------- MP Settings & Persisted State ----------------

func (s *Service) getMPSettingsLocked(ctx context.Context) MPSettings {
	cfg := DefaultMPSettings()
	if s == nil || s.store == nil {
		return cfg
	}
	saved := DefaultMPSettings()
	if ok, err := s.store.GetMPState(ctx, mpStateKeySettings, &saved); err == nil && ok {
		return NormalizeMPSettings(saved)
	}
	return cfg
}

func (s *Service) GetMPSettings(ctx context.Context) MPSettings {
	if s == nil {
		return DefaultMPSettings()
	}
	s.mpStateMu.Lock()
	defer s.mpStateMu.Unlock()
	return s.getMPSettingsLocked(ctx)
}

func (s *Service) SaveMPSettings(ctx context.Context, in MPSettings) (MPSettings, error) {
	cfg := NormalizeMPSettings(in)
	if cfg.Cron != "" {
		if _, err := s.ValidateCron(cfg.Cron); err != nil {
			return MPSettings{}, err
		}
	}
	if cfg.TitleConfig != "" {
		if _, err := ParseTitleConfig(cfg.TitleConfig); err != nil {
			return MPSettings{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
		}
	}
	if err := validateCustomDirPath(cfg.CoversInput); err != nil {
		return MPSettings{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	if err := validateCustomDirPath(cfg.CoversOutput); err != nil {
		return MPSettings{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	if err := validateCustomFontPath(cfg.ZhFontCustom); err != nil {
		return MPSettings{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	if err := validateCustomFontPath(cfg.EnFontCustom); err != nil {
		return MPSettings{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
	}
	triggerNow := cfg.UpdateNow
	cfg.UpdateNow = false
	s.mpStateMu.Lock()
	err := s.store.SaveMPState(ctx, mpStateKeySettings, cfg)
	s.mpStateMu.Unlock()
	if err != nil {
		return MPSettings{}, err
	}
	s.reloadScheduler()
	if triggerNow {
		_, _ = s.StartMPGenerateNow(ctx, "", false)
	}
	return cfg, nil
}

func (s *Service) getLibraryStyles(ctx context.Context) map[string]LibraryStyleOverride {
	out := make(map[string]LibraryStyleOverride)
	if s == nil || s.store == nil {
		return out
	}
	_, _ = s.store.GetMPState(ctx, mpStateKeyLibStyles, &out)
	return out
}

func (s *Service) saveLibraryStyles(ctx context.Context, m map[string]LibraryStyleOverride) error {
	if m == nil {
		m = make(map[string]LibraryStyleOverride)
	}
	return s.store.SaveMPState(ctx, mpStateKeyLibStyles, m)
}

func (s *Service) getLibraryStatuses(ctx context.Context) map[string]LibraryRunStatus {
	out := make(map[string]LibraryRunStatus)
	if s == nil || s.store == nil {
		return out
	}
	_, _ = s.store.GetMPState(ctx, mpStateKeyLibStatus, &out)
	return out
}

func (s *Service) saveLibraryStatuses(ctx context.Context, m map[string]LibraryRunStatus) error {
	if m == nil {
		m = make(map[string]LibraryRunStatus)
	}
	return s.store.SaveMPState(ctx, mpStateKeyLibStatus, m)
}

func (s *Service) getLastRun(ctx context.Context) LastRunState {
	var st LastRunState
	if s != nil && s.store != nil {
		_, _ = s.store.GetMPState(ctx, mpStateKeyLastRun, &st)
	}
	return st
}

func (s *Service) saveLastRun(ctx context.Context, st LastRunState) error {
	return s.store.SaveMPState(ctx, mpStateKeyLastRun, st)
}

func (s *Service) getLocalPreview(ctx context.Context) *LocalPreviewState {
	var st LocalPreviewState
	if s == nil || s.store == nil {
		return nil
	}
	ok, err := s.store.GetMPState(ctx, mpStateKeyLocalPreview, &st)
	if err != nil || !ok || st.LibraryID == "" {
		return nil
	}
	return &st
}

// ---------------- MP Style / Variant Selection ----------------

func (s *Service) SelectStyle(ctx context.Context, index int, libraryID string) (MPSettings, error) {
	if index < 1 || index > 8 {
		return MPSettings{}, fmt.Errorf("%w: style index must be 1..8", ErrInvalidArgument)
	}
	libID := strings.TrimSpace(libraryID)
	if libID != "" {
		if _, err := validateSafeID(libID); err != nil {
			return MPSettings{}, err
		}
	}
	s.mpStateMu.Lock()
	defer s.mpStateMu.Unlock()
	cfg := s.getMPSettingsLocked(ctx)
	if libID == "" {
		cfg.CoverStyleBase = fmt.Sprintf("static_%d", index)
		cfg.CoverStyle = fmt.Sprintf("%s_%d", cfg.CoverStyleVariant, index)
		if err := s.store.SaveMPState(ctx, mpStateKeySettings, cfg); err != nil {
			return MPSettings{}, err
		}
		return cfg, nil
	}
	styles := s.getLibraryStyles(ctx)
	variant := cfg.CoverStyleVariant
	if existing, ok := styles[libID]; ok && (existing.Variant == "animated" || existing.Variant == "static") {
		variant = existing.Variant
	}
	styles[libID] = LibraryStyleOverride{Index: index, Variant: variant}
	if err := s.saveLibraryStyles(ctx, styles); err != nil {
		return MPSettings{}, err
	}
	return cfg, nil
}

func (s *Service) SetVariant(ctx context.Context, variant string, libraryID string) (MPSettings, error) {
	v := strings.ToLower(strings.TrimSpace(variant))
	if v != "animated" && v != "static" {
		return MPSettings{}, fmt.Errorf("%w: variant must be animated or static", ErrInvalidArgument)
	}
	libID := strings.TrimSpace(libraryID)
	if libID != "" {
		if _, err := validateSafeID(libID); err != nil {
			return MPSettings{}, err
		}
	}
	s.mpStateMu.Lock()
	defer s.mpStateMu.Unlock()
	cfg := s.getMPSettingsLocked(ctx)
	if libID == "" {
		cfg.CoverStyleVariant = v
		cfg.CoverStyle = fmt.Sprintf("%s_%d", v, cfg.StyleIndex())
		if err := s.store.SaveMPState(ctx, mpStateKeySettings, cfg); err != nil {
			return MPSettings{}, err
		}
		return cfg, nil
	}
	styles := s.getLibraryStyles(ctx)
	idx := cfg.StyleIndex()
	if existing, ok := styles[libID]; ok && existing.Index >= 1 && existing.Index <= 8 {
		idx = existing.Index
	}
	styles[libID] = LibraryStyleOverride{Index: idx, Variant: v}
	if err := s.saveLibraryStyles(ctx, styles); err != nil {
		return MPSettings{}, err
	}
	return cfg, nil
}

func (s *Service) ClearLibraryStyle(ctx context.Context, libraryID string) error {
	libID, err := validateSafeID(libraryID)
	if err != nil {
		return err
	}
	s.mpStateMu.Lock()
	defer s.mpStateMu.Unlock()
	styles := s.getLibraryStyles(ctx)
	delete(styles, libID)
	return s.saveLibraryStyles(ctx, styles)
}

func (s *Service) updateLibraryStatus(libID string, st LibraryRunStatus) {
	s.mpStateMu.Lock()
	statuses := s.getLibraryStatuses(context.Background())
	if st.ThumbVersion == "" {
		if prev, ok := statuses[libID]; ok && prev.ThumbVersion != "" {
			st.ThumbVersion = prev.ThumbVersion
		}
	}
	statuses[libID] = st
	_ = s.saveLibraryStatuses(context.Background(), statuses)
	s.mpStateMu.Unlock()
}

// ---------------- MP Generation Task & Stop ----------------

func (s *Service) mpTaskSnapshot() map[string]any {
	s.mpTaskMu.Lock()
	defer s.mpTaskMu.Unlock()
	return map[string]any{
		"running": s.mpTaskRunning,
		"total":   s.mpTaskTotal,
		"done":    s.mpTaskDone,
		"current": s.mpTaskCurrent,
		"job_id":  s.mpTaskJobID,
	}
}

func isLibraryActive(lib MediaLibrary, include []string) bool {
	if len(include) > 0 {
		for _, item := range include {
			trimmed := strings.TrimSpace(item)
			if trimmed == lib.ID || trimmed == lib.Name {
				return true
			}
		}
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(lib.CollectionType), "livetv")
}

// StartMPGenerateNow starts an asynchronous MP cover generation task for all active
// libraries (or a single library when libraryID is non-empty).
func (s *Service) StartMPGenerateNow(ctx context.Context, libraryID string, fromCron bool) (map[string]any, error) {
	libID := strings.TrimSpace(libraryID)
	if libID != "" {
		if _, err := validateSafeID(libID); err != nil {
			return nil, err
		}
	}

	s.mpTaskMu.Lock()
	if s.mpTaskRunning {
		snap := map[string]any{
			"running": true,
			"total":   s.mpTaskTotal,
			"done":    s.mpTaskDone,
			"current": s.mpTaskCurrent,
			"job_id":  s.mpTaskJobID,
		}
		s.mpTaskMu.Unlock()
		return snap, nil
	}
	s.mpTaskMu.Unlock()

	cfg := s.GetMPSettings(ctx)
	libs, _ := s.ListLibraries(ctx)
	var targets []MediaLibrary
	if libID != "" {
		found := false
		for _, l := range libs {
			if l.ID == libID {
				targets = append(targets, l)
				found = true
				break
			}
		}
		if !found {
			targets = append(targets, MediaLibrary{ID: libID, Name: libID})
		}
	} else {
		for _, l := range libs {
			if isLibraryActive(l, cfg.IncludeLibraries) {
				targets = append(targets, l)
			}
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("%w: 没有可生成的媒体库", ErrInvalidArgument)
	}

	s.mpTaskMu.Lock()
	if s.mpTaskRunning {
		snap := map[string]any{
			"running": true,
			"total":   s.mpTaskTotal,
			"done":    s.mpTaskDone,
			"current": s.mpTaskCurrent,
			"job_id":  s.mpTaskJobID,
		}
		s.mpTaskMu.Unlock()
		return snap, nil
	}

	jobID := uuid.NewString()
	taskCtx, cancel := context.WithCancel(context.Background())
	s.mpTaskRunning = true
	s.mpTaskTotal = len(targets)
	s.mpTaskDone = 0
	s.mpTaskCurrent = targets[0].Name
	s.mpTaskJobID = jobID
	s.mpTaskCancel = cancel
	snap := map[string]any{
		"running": s.mpTaskRunning,
		"total":   s.mpTaskTotal,
		"done":    s.mpTaskDone,
		"current": s.mpTaskCurrent,
		"job_id":  s.mpTaskJobID,
	}
	s.mpTaskMu.Unlock()

	s.jobsWG.Add(1)
	go func() {
		defer s.jobsWG.Done()
		defer func() {
			s.mpTaskMu.Lock()
			s.mpTaskRunning = false
			s.mpTaskCurrent = ""
			s.mpTaskCancel = nil
			s.mpTaskMu.Unlock()
			cancel()
		}()
		s.runMPGenerateTask(taskCtx, jobID, cfg, targets, fromCron)
	}()

	return snap, nil
}

func (s *Service) StopMPTask() map[string]any {
	s.mpTaskMu.Lock()
	cancel := s.mpTaskCancel
	s.mpTaskMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return s.mpTaskSnapshot()
}

func (s *Service) runMPGenerateTask(ctx context.Context, jobID string, cfg MPSettings, targets []MediaLibrary, fromCron bool) {
	s.mpStateMu.Lock()
	libStyles := s.getLibraryStyles(ctx)
	effectiveCfg := cfg
	rotateIdx := 0
	if fromCron && cfg.RotateStyle {
		latestCfg := s.getMPSettingsLocked(context.Background())
		nextIdx := (latestCfg.StyleIndex() % 8) + 1
		effectiveCfg = latestCfg
		effectiveCfg.CoverStyleBase = fmt.Sprintf("static_%d", nextIdx)
		effectiveCfg.CoverStyle = fmt.Sprintf("%s_%d", effectiveCfg.CoverStyleVariant, nextIdx)
		_ = s.store.SaveMPState(context.Background(), mpStateKeySettings, effectiveCfg)
		rotateIdx = nextIdx
	}
	s.mpStateMu.Unlock()
	titles, _ := ParseTitleConfig(effectiveCfg.TitleConfig)

	okCount := 0
	failCount := 0
	cancelled := false

	for i, lib := range targets {
		if ctx.Err() != nil {
			cancelled = true
			break
		}
		s.mpTaskMu.Lock()
		s.mpTaskDone = i
		s.mpTaskCurrent = lib.Name
		s.mpTaskMu.Unlock()

		var override *LibraryStyleOverride
		if ov, ok := libStyles[lib.ID]; ok {
			copyOv := ov
			override = &copyOv
		}
		styleIdx := effectiveCfg.StyleIndex()
		variant := effectiveCfg.CoverStyleVariant
		if override != nil {
			styleIdx = override.Index
			variant = override.Variant
		}
		design := MPSettingsToDesign(effectiveCfg, lib.Name, override, titles)
		res, err := s.RenderPreview(ctx, RenderRequest{
			LibraryID:      lib.ID,
			LibraryName:    lib.Name,
			ItemCount:      lib.ItemCount,
			Design:         design,
			SortBy:         effectiveCfg.SortBy,
			CoversInputDir: effectiveCfg.CoversInput,
		})
		nowDisplay := s.nowFn().In(s.schedLoc).Format("01-02 15:04")
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				cancelled = true
				break
			}
			failCount++
			s.updateLibraryStatus(lib.ID, LibraryRunStatus{
				OK:      false,
				Time:    nowDisplay,
				Style:   StyleLabel(styleIdx, variant),
				Message: err.Error(),
			})
			continue
		}

		applied := false
		uploadTarget := ""
		if s.gateway != nil && s.gateway.Configured() {
			if oldBytes, oldMime, bErr := s.gateway.FetchLibraryCover(ctx, lib.ID); bErr == nil && len(oldBytes) > 0 {
				if bExt := mimeToExt(oldMime); bExt != "" {
					if bFn, wErr := s.store.WriteBlob("backups", bExt, oldBytes); wErr == nil {
						_, _ = s.store.InsertBackup(context.Background(), BackupRecord{
							ID:          uuid.NewString(),
							LibraryID:   lib.ID,
							LibraryName: lib.Name,
							MimeType:    oldMime,
							SizeBytes:   int64(len(oldBytes)),
							Filename:    bFn,
						})
					}
				}
			}
			if ctx.Err() != nil {
				cancelled = true
				break
			}
			target, uErr := s.gateway.UploadLibraryCover(ctx, lib.ID, res.Data, res.MimeType)
			if uErr != nil {
				if ctx.Err() != nil || errors.Is(uErr, context.Canceled) {
					cancelled = true
					break
				}
				failCount++
				s.updateLibraryStatus(lib.ID, LibraryRunStatus{
					OK:      false,
					Time:    nowDisplay,
					Style:   StyleLabel(styleIdx, variant),
					Message: uErr.Error(),
				})
				continue
			}
			applied = true
			uploadTarget = target
		}

		if effectiveCfg.SaveRecentCovers {
			ext := mimeToExt(res.MimeType)
			if ext == "" {
				ext = "jpg"
			}
			if hFn, wErr := s.store.WriteBlob("history", ext, res.Data); wErr == nil {
				_, _ = s.store.InsertHistoryPerLibrary(context.Background(), HistoryRecord{
					ID:            uuid.NewString(),
					JobID:         jobID,
					LibraryID:     lib.ID,
					LibraryName:   lib.Name,
					Mode:          "fbz",
					StyleOrLayout: design.FBZStyle,
					Format:        res.Format,
					MimeType:      res.MimeType,
					Width:         res.Width,
					Height:        res.Height,
					SizeBytes:     int64(len(res.Data)),
					Applied:       applied,
					UploadTarget:  uploadTarget,
					Filename:      hFn,
				}, effectiveCfg.CoversHistoryLimitPerLibrary)
			}
			if effectiveCfg.CoversOutput != "" {
				writeCustomCoverOutput(effectiveCfg.CoversOutput, lib.Name, ext, res.Data, s.nowFn().In(s.schedLoc))
			}
		}

		okCount++
		s.updateLibraryStatus(lib.ID, LibraryRunStatus{
			OK:           true,
			Time:         nowDisplay,
			Style:        StyleLabel(styleIdx, variant),
			ThumbVersion: s.nextThumbVersion(),
		})

		s.mpTaskMu.Lock()
		s.mpTaskDone = i + 1
		s.mpTaskMu.Unlock()
	}

	nowDisplay := s.nowFn().In(s.schedLoc).Format("01-02 15:04")
	var resultMsg string
	if cancelled {
		resultMsg = fmt.Sprintf("已停止：已完成 %d 个，失败 %d 个", okCount, failCount)
	} else if failCount == 0 {
		resultMsg = fmt.Sprintf("上次结果：成功生成 %d 个媒体库封面", okCount)
	} else {
		resultMsg = fmt.Sprintf("上次结果：成功 %d 个，失败 %d 个", okCount, failCount)
	}
	s.mpStateMu.Lock()
	lastRun := s.getLastRun(context.Background())
	if rotateIdx > 0 {
		lastRun.RotateIndex = rotateIdx
	}
	lastRun.Time = nowDisplay
	lastRun.Result = resultMsg
	_ = s.saveLastRun(context.Background(), lastRun)
	s.mpStateMu.Unlock()
}

// ---------------- Local Library Preview (All 8 Styles) ----------------

// GenerateLocalPreview renders all 8 styles (static JPEG + animated GIF) using the
// target library's real media posters into <data_dir>/cover_studio/local_preview/
// without modifying the library's live cover.
func (s *Service) GenerateLocalPreview(ctx context.Context, libraryID string) (*LocalPreviewState, error) {
	libID, err := validateSafeID(libraryID)
	if err != nil {
		return nil, err
	}
	cfg := s.GetMPSettings(ctx)
	libs, _ := s.ListLibraries(ctx)
	libName := libID
	for _, l := range libs {
		if l.ID == libID {
			libName = l.Name
			break
		}
	}
	titles, _ := ParseTitleConfig(cfg.TitleConfig)

	// Fetch real posters once (landscape + portrait sets) so all 8 styles render rapidly.
	var landscapePosters, portraitPosters [][]byte
	if cfg.CoversInput != "" {
		landscapePosters = loadCustomFolderPosters(cfg.CoversInput, libName, 8)
		portraitPosters = landscapePosters
	}
	if len(landscapePosters) == 0 && s.gateway != nil && s.gateway.Configured() {
		landscapePosters = s.fetchLibraryPostersWithOptions(ctx, libID, false, string(cfg.UsePrimary), true, cfg.SortBy, 8)
		portraitPosters = s.fetchLibraryPostersWithOptions(ctx, libID, false, string(cfg.UsePrimary), false, cfg.SortBy, 8)
	}

	styles := FBZStyles()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	var firstErr error
	var errMu sync.Mutex

	for _, st := range styles {
		spec := st
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			posters := landscapePosters
			if spec.PreferPoster && len(portraitPosters) > 0 {
				posters = portraitPosters
			}
			for _, variant := range []string{"static", "animated"} {
				if ctx.Err() != nil {
					return
				}
				ov := &LibraryStyleOverride{Index: spec.Index, Variant: variant}
				d := MPSettingsToDesign(cfg, libName, ov, titles)
				if variant == "animated" {
					d.Frames = 10
					d.FPS = 10
					d.AnimResolution = "320x180"
				} else {
					d.Format = "jpeg"
				}
				res, rErr := RenderFBZContext(ctx, s.fonts, RenderRequest{
					LibraryID:   libID,
					LibraryName: libName,
					Design:      d,
					PreviewMode: "card",
					PosterBytes: posters,
				})
				if rErr != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = rErr
					}
					errMu.Unlock()
					return
				}
				ext := "gif"
				if variant == "static" {
					ext = "jpg"
				}
				full, pErr := s.store.LocalPreviewPath(fmt.Sprintf("style_%d_%s.%s", spec.Index, variant, ext))
				if pErr == nil {
					if wErr := writeFileAtomic(full, res.Data, 0o640); wErr != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = wErr
						}
						errMu.Unlock()
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	now := s.nowFn().In(s.schedLoc)
	state := &LocalPreviewState{
		LibraryID:   libID,
		LibraryName: libName,
		Time:        now.Format("15:04"),
		Version:     fmt.Sprintf("%d", now.Unix()),
	}
	if err := s.store.SaveMPState(ctx, mpStateKeyLocalPreview, state); err != nil {
		return nil, err
	}
	return state, nil
}

func (s *Service) ClearLocalPreview(ctx context.Context) error {
	s.store.cleanSubDirFiles("local_preview")
	return s.store.SaveMPState(ctx, mpStateKeyLocalPreview, LocalPreviewState{})
}

// ---------------- Typography Preset Preview (9 Presets) ----------------

// GetTypographyPreview renders & caches a 480x270 PNG sample card for one of the 9 TYPOGRAPHY_PRESETS.
func (s *Service) GetTypographyPreview(ctx context.Context, key string) ([]byte, error) {
	preset, ok := LookupTypographyPreset(key)
	if !ok {
		return nil, fmt.Errorf("%w: unknown typography preset %q", ErrInvalidArgument, key)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.typoPreviewMu.Lock()
	if cached, found := s.typoPreviewCache[preset.Key]; found && len(cached) > 0 {
		out := append([]byte(nil), cached...)
		s.typoPreviewMu.Unlock()
		return out, nil
	}
	if inflight, busy := s.typoPreviewFlight[preset.Key]; busy {
		s.typoPreviewMu.Unlock()
		select {
		case <-inflight.done:
			if inflight.err != nil {
				return nil, inflight.err
			}
			return append([]byte(nil), inflight.data...), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &fbzPreviewCall{done: make(chan struct{})}
	s.typoPreviewFlight[preset.Key] = call
	s.typoPreviewMu.Unlock()

	var (
		data []byte
		err  error
	)
	defer func() {
		s.typoPreviewMu.Lock()
		delete(s.typoPreviewFlight, preset.Key)
		if err == nil && len(data) > 0 {
			s.typoPreviewCache[preset.Key] = append([]byte(nil), data...)
		}
		s.typoPreviewMu.Unlock()
		call.data = data
		call.err = err
		close(call.done)
	}()

	data, err = renderTypographyPresetCard(s.fonts, preset)
	if err != nil {
		return nil, err
	}
	return append([]byte(nil), data...), nil
}

func renderTypographyPresetCard(fm *FontManager, preset TypographyPresetSpec) ([]byte, error) {
	const w, h = 480, 270
	canvas := image.NewRGBA(image.Rect(0, 0, w, h))

	// Warm obsidian-gold studio backdrop matching MoviePilot's dark card aesthetics.
	FillGradient(canvas, color.NRGBA{23, 19, 15, 255}, color.NRGBA{34, 27, 20, 255}, "diagonal")
	// Subtle gold radial highlight on top-right.
	for y := 0; y < h; y++ {
		dy := (float64(y)/float64(h) - 0.18) * 1.6
		row := y * canvas.Stride
		for x := 0; x < w; x++ {
			dx := (float64(x)/float64(w) - 0.82) * 1.6
			d := dx*dx + dy*dy
			if d < 1.0 {
				glow := (1.0 - d) * (1.0 - d) * 0.16
				o := row + x*4
				canvas.Pix[o+0] = clampUint8(float64(canvas.Pix[o+0]) + 196.0*glow)
				canvas.Pix[o+1] = clampUint8(float64(canvas.Pix[o+1]) + 154.0*glow)
				canvas.Pix[o+2] = clampUint8(float64(canvas.Pix[o+2]) + 92.0*glow)
			}
		}
	}
	// Thin decorative gold accent rule at left.
	draw.Draw(canvas, image.Rect(34, 72, 38, 198), image.NewUniform(color.NRGBA{196, 154, 92, 255}), image.Point{}, draw.Src)

	mainFont := preset.ZhFontPreset
	subFont := preset.EnFontPreset
	if mainFont == "auto" {
		mainFont = "glowbold"
	}
	if subFont == "auto" {
		subFont = "intersemi"
	}

	mainWeight := 800
	mainSpacing := 3.0
	subSpacing := 3.0
	switch preset.Key {
	case "cinema":
		mainWeight = 700
		mainSpacing = 5.0
	case "poster":
		mainWeight = 900
		mainSpacing = 1.0
	case "heavy":
		mainWeight = 900
		mainSpacing = 2.0
	case "wide":
		mainWeight = 500
		mainSpacing = 7.0
		subSpacing = 6.0
	case "brush", "ink":
		mainWeight = 800
		mainSpacing = 4.0
	}

	if fm != nil {
		fm.DrawText(canvas, "精选电影", 56, 146, textDrawOptions{
			FontKey:       mainFont,
			Size:          66,
			Color:         color.NRGBA{251, 247, 239, 255},
			Weight:        mainWeight,
			LetterSpacing: mainSpacing,
			ShadowAlpha:   0.55,
			Align:         "left",
			MaxWidth:      390,
		})
		fm.DrawText(canvas, "CINEMA · 4K HDR", 58, 192, textDrawOptions{
			FontKey:       subFont,
			Size:          22,
			Color:         color.NRGBA{196, 154, 92, 255},
			Weight:        600,
			LetterSpacing: subSpacing,
			ShadowAlpha:   0.35,
			Align:         "left",
			MaxWidth:      390,
		})
	}
	raw, _, err := EncodeStatic(canvas, "png")
	return raw, err
}

// ---------------- Library Thumb, History Delete & Maintenance Cleanup ----------------

func (s *Service) GetLibraryThumb(ctx context.Context, libraryID string) ([]byte, string, error) {
	libID, err := validateSafeID(libraryID)
	if err != nil {
		return nil, "", err
	}
	if s.gateway != nil && s.gateway.Configured() {
		if raw, mime, gErr := s.gateway.FetchLibraryCover(ctx, libID); gErr == nil && len(raw) > 0 {
			return raw, mime, nil
		}
	}
	// Fallback to latest saved history image for this library so thumbs still render cleanly.
	if histList, err := s.store.ListHistory(ctx, 100); err == nil {
		for _, h := range histList {
			if h.LibraryID == libID {
				if raw, rErr := s.store.ReadBlob("history", h.Filename); rErr == nil && len(raw) > 0 {
					return raw, h.MimeType, nil
				}
			}
		}
	}
	return nil, "", ErrNotFound
}

func (s *Service) DeleteHistory(ctx context.Context, id string) error {
	cleanID, err := validateSafeID(id)
	if err != nil {
		return err
	}
	_, err = s.store.DeleteHistory(ctx, cleanID)
	return err
}

// CleanImages deletes cached assets, history covers, and local previews strictly inside plugin data dir.
func (s *Service) CleanImages(ctx context.Context) (map[string]any, error) {
	if err := s.store.ClearHistoryAndAssets(ctx); err != nil {
		return nil, err
	}
	s.invalidatePosterCache("")
	_ = s.store.SaveMPState(ctx, mpStateKeyLocalPreview, LocalPreviewState{})

	// If custom covers_output is set, ONLY remove plugin-generated mcg_* files inside it.
	cfg := s.GetMPSettings(ctx)
	if outDir := strings.TrimSpace(cfg.CoversOutput); outDir != "" {
		cleanCustomOutputDir(outDir)
	}
	cnt, sz := s.store.DirStats("history", "assets", "local_preview")
	return map[string]any{
		"cleaned":      true,
		"cache_images": formatByteSize(sz, cnt),
	}, nil
}

// CleanFonts deletes ONLY user-uploaded fonts inside <data_dir>/cover_studio/fonts/.
// System fonts are never modified or deleted.
func (s *Service) CleanFonts(ctx context.Context) (map[string]any, error) {
	if err := s.store.ClearUploadedFonts(ctx); err != nil {
		return nil, err
	}
	s.fonts.ClearUserFonts()
	cnt, sz := s.store.DirStats("fonts")
	return map[string]any{
		"cleaned":     true,
		"cache_fonts": formatByteSize(sz, cnt),
	}, nil
}

// ---------------- MP Page State (1:1 ui.py build_page ctx) ----------------

func (s *Service) GetPageState(ctx context.Context) map[string]any {
	s.mpStateMu.Lock()
	cfg := s.getMPSettingsLocked(ctx)
	libStyles := s.getLibraryStyles(ctx)
	libStatuses := s.getLibraryStatuses(ctx)
	lastRun := s.getLastRun(ctx)
	s.mpStateMu.Unlock()
	localPreview := s.getLocalPreview(ctx)
	libs, libErr := s.ListLibraries(ctx)
	gatewayReady := s.gateway != nil && s.gateway.Configured()
	isFBZ := gatewayReady && s.gateway.IsFBZ(ctx)
	serverLabel := "Emby"
	if isFBZ {
		serverLabel = "FBZ"
	}

	// Query and sort history newest first upfront so both library thumb fallback versions
	// and the history tab share one consistent snapshot.
	allHistory, _ := s.store.ListHistory(ctx, cfg.CoversPageHistoryLimit)
	sort.SliceStable(allHistory, func(i, j int) bool {
		return allHistory[i].CreatedAt > allHistory[j].CreatedAt
	})
	latestHistByLib := make(map[string]string, len(allHistory))
	for _, h := range allHistory {
		if _, exists := latestHistByLib[h.LibraryID]; !exists && h.LibraryID != "" && h.ID != "" {
			latestHistByLib[h.LibraryID] = h.ID
		}
	}

	activeCount := 0
	libRows := make([]map[string]any, 0, len(libs))
	for _, l := range libs {
		active := isLibraryActive(l, cfg.IncludeLibraries)
		if active {
			activeCount++
		}
		ov, hasOwn := libStyles[l.ID]
		st, hasStatus := libStatuses[l.ID]
		thumbVer := ""
		if hasStatus && strings.TrimSpace(st.ThumbVersion) != "" {
			thumbVer = strings.TrimSpace(st.ThumbVersion)
		} else if hid := strings.TrimSpace(latestHistByLib[l.ID]); hid != "" {
			thumbVer = hid
		} else if hasStatus && strings.TrimSpace(st.Time) != "" {
			thumbVer = strings.TrimSpace(st.Time)
		}
		thumbURL := fmt.Sprintf("/api/plugins/cover_studio/libraries/%s/thumb", l.ID)
		if thumbVer != "" {
			thumbURL += "?v=" + url.QueryEscape(thumbVer)
		}
		row := map[string]any{
			"id":            l.ID,
			"key":           l.ID,
			"name":          l.Name,
			"server":        serverLabel,
			"item_count":    l.ItemCount,
			"active":        active,
			"own_style":     hasOwn,
			"own_index":     ov.Index,
			"own_variant":   ov.Variant,
			"thumb":         thumbURL,
			"thumb_version": thumbVer,
		}
		if hasStatus {
			row["status"] = st
		}
		libRows = append(libRows, row)
	}

	// Build 8 style descriptors with exact preview URLs.
	styles := FBZStyles()
	styleItems := make([]map[string]any, 0, len(styles))
	localQ := ""
	if localPreview != nil {
		localQ = "&local=1&v=" + localPreview.Version
	}
	for _, st := range styles {
		styleItems = append(styleItems, map[string]any{
			"index":            st.Index,
			"id":               st.ID,
			"alias":            st.Alias,
			"static_alias":     st.StaticAlias,
			"name":             st.Name,
			"desc":             st.Desc,
			"motion":           st.Motion,
			"slots":            st.Slots,
			"poster":           st.Poster,
			"preview_static":   fmt.Sprintf("/api/plugins/cover_studio/fbz-previews/%s?variant=static%s", st.ID, localQ),
			"preview_animated": fmt.Sprintf("/api/plugins/cover_studio/fbz-previews/%s?variant=animated%s", st.ID, localQ),
		})
	}

	// Build history items from the sorted snapshot above, bounded by CoversPageHistoryLimit.
	historyItems := make([]map[string]any, 0, len(allHistory))
	for _, h := range allHistory {
		mtime := h.CreatedAt
		if parsed, err := time.Parse(SQLiteTimeLayout, h.CreatedAt); err == nil {
			mtime = parsed.In(s.schedLoc).Format("01-02 15:04")
		}
		title := strings.TrimSpace(h.LibraryName)
		if title == "" {
			title = h.LibraryID
		}
		historyItems = append(historyItems, map[string]any{
			"id":         h.ID,
			"title":      title,
			"library_id": h.LibraryID,
			"mtime":      mtime,
			"size":       formatByteCount(h.SizeBytes),
			"size_bytes": h.SizeBytes,
			"format":     h.Format,
			"src":        fmt.Sprintf("/api/plugins/cover_studio/history/%s/image", h.ID),
		})
	}

	// Runtime checks (5 exact checks for 维护 tab).
	_, titleErr := ParseTitleConfig(cfg.TitleConfig)
	checks := []map[string]any{
		{
			"title": "插件已启用",
			"ok":    cfg.Enabled,
			"note":  map[bool]string{true: "定时更新与入库自动刷新处于允许状态", false: "插件当前处于关闭状态，请在设置页「基础」中开启"}[cfg.Enabled],
		},
		{
			"title": "媒体服务器已连接",
			"ok":    gatewayReady && libErr == nil,
			"note": func() string {
				if !gatewayReady {
					return "尚未配置 Emby / FBZ 媒体服务器连接"
				}
				if libErr != nil {
					return libErr.Error()
				}
				return fmt.Sprintf("已连接 %s（共 %d 个媒体库）", serverLabel, len(libs))
			}(),
		},
		{
			"title": "标题配置有效",
			"ok":    titleErr == nil,
			"note": func() string {
				if titleErr != nil {
					return titleErr.Error()
				}
				if strings.TrimSpace(cfg.TitleConfig) == "" {
					return "未自定义标题配置，将自动使用媒体库名称"
				}
				return "YAML 标题配置解析正常"
			}(),
		},
		{
			"title": "字体已就绪",
			"ok":    s.fonts.HasCJKFont(),
			"note": func() string {
				sysCnt := len(s.fonts.SystemFonts())
				if s.fonts.HasCJKFont() {
					return fmt.Sprintf("已加载中文字体（系统字体 %d 个）", sysCnt)
				}
				return "未检测到中文字体，中文标题可能显示异常"
			}(),
		},
		{
			"title": "原生动图引擎就绪",
			"ok":    true,
			"note":  "MediaHub 内置纯 Go 原生 GIF 动图渲染引擎，无需外部 ffmpeg",
		},
	}

	warnings := make([]string, 0)
	if !gatewayReady {
		warnings = append(warnings, "尚未配置媒体服务器，预览将使用示例素材")
	}
	if titleErr != nil {
		warnings = append(warnings, "标题配置 YAML 格式有误，请在设置页「标题」检查")
	}

	imgCnt, imgBytes := s.store.DirStats("history", "assets", "local_preview")
	fontCnt, fontBytes := s.store.DirStats("fonts")

	serverItems := []map[string]string{}
	if gatewayReady {
		serverItems = append(serverItems, map[string]string{"title": serverLabel + " 媒体服务器", "value": strings.ToLower(serverLabel)})
	} else {
		serverItems = append(serverItems, map[string]string{"title": "默认媒体服务器（未连接）", "value": "default"})
	}

	heroStyle := StyleInfoByIndex(cfg.StyleIndex())
	return map[string]any{
		"enabled":              cfg.Enabled,
		"style_index":          cfg.StyleIndex(),
		"style_variant":        cfg.CoverStyleVariant,
		"style_label":          StyleLabel(cfg.StyleIndex(), cfg.CoverStyleVariant),
		"hero_image":           fmt.Sprintf("/api/plugins/cover_studio/fbz-previews/%s?variant=static%s", heroStyle.ID, localQ),
		"warnings":             warnings,
		"task":                 s.mpTaskSnapshot(),
		"last_run_text":        lastRun.Time,
		"last_result":          lastRun.Result,
		"library_active":       activeCount,
		"libraries":            libRows,
		"styles":               styleItems,
		"local_preview":        localPreview,
		"history":              historyItems,
		"history_total":        len(historyItems),
		"history_limit":        cfg.CoversHistoryLimitPerLibrary,
		"history_page_limit":   cfg.CoversPageHistoryLimit,
		"checks":               checks,
		"cache_images":         formatByteSize(imgBytes, imgCnt),
		"cache_fonts":          formatByteSize(fontBytes, fontCnt),
		"title_from_libraries": BuildTitleFromLibraries(libs),
		"title_example":        TitleExample,
		"typography_presets":   TypographyPresets(),
		"font_items":           MPFontSpecs(),
		"server_items":         serverItems,
		"settings":             cfg,
	}
}

// ---------------- Safe Local Folder & File Helpers ----------------

func writeFileAtomic(dst string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func loadCustomFolderPosters(baseDir, libraryName string, limit int) [][]byte {
	base := strings.TrimSpace(baseDir)
	name := strings.TrimSpace(libraryName)
	if base == "" || name == "" || strings.Contains(name, "..") || strings.ContainsAny(name, "/\\\x00") {
		return nil
	}
	if err := validateCustomDirPath(base); err != nil {
		return nil
	}
	cleanBase := filepath.Clean(base)
	if fi, err := os.Lstat(cleanBase); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil
	}
	subDir := filepath.Clean(filepath.Join(cleanBase, name))
	if !strings.HasPrefix(subDir, cleanBase+string(os.PathSeparator)) {
		return nil
	}
	if fi, err := os.Lstat(subDir); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil
	}
	entries, err := os.ReadDir(subDir)
	if err != nil {
		return nil
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		switch ext {
		case ".jpg", ".jpeg", ".png", ".webp", ".bmp":
			paths = append(paths, filepath.Join(subDir, e.Name()))
		}
	}
	sort.Strings(paths)
	if limit <= 0 {
		limit = 8
	}
	out := make([][]byte, 0, min(len(paths), limit))
	for _, p := range paths {
		if len(out) >= limit {
			break
		}
		if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.IsDir() {
			continue
		}
		if raw, err := readFileBounded(p, MaxAssetUploadBytes); err == nil && len(raw) > 0 {
			out = append(out, raw)
		}
	}
	return out
}

func writeCustomCoverOutput(baseDir, libraryName, ext string, data []byte, now time.Time) {
	base := strings.TrimSpace(baseDir)
	if base == "" || len(data) == 0 {
		return
	}
	if err := validateCustomDirPath(base); err != nil {
		return
	}
	cleanBase := filepath.Clean(base)
	if fi, err := os.Lstat(cleanBase); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return
		}
	}
	if err := os.MkdirAll(cleanBase, 0o755); err != nil {
		return
	}
	if fi, err := os.Lstat(cleanBase); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return
	}
	safeLib := sanitizeHeaderFilename(libraryName, "library")
	fn := fmt.Sprintf("mcg_%s_%s.%s", safeLib, now.Format("20060102_150405"), ext)
	full := filepath.Clean(filepath.Join(cleanBase, fn))
	if !strings.HasPrefix(full, cleanBase+string(os.PathSeparator)) {
		return
	}
	if fi, err := os.Lstat(full); err == nil && (fi.Mode()&os.ModeSymlink != 0 || fi.IsDir()) {
		return
	}
	_ = os.WriteFile(full, data, 0o640)
}

func cleanCustomOutputDir(baseDir string) {
	base := strings.TrimSpace(baseDir)
	if base == "" {
		return
	}
	if err := validateCustomDirPath(base); err != nil {
		return
	}
	cleanBase := filepath.Clean(base)
	if fi, err := os.Lstat(cleanBase); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return
	}
	entries, err := os.ReadDir(cleanBase)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		// Only remove files generated by this plugin (mcg_* prefix).
		if !strings.HasPrefix(e.Name(), "mcg_") {
			continue
		}
		full := filepath.Clean(filepath.Join(cleanBase, e.Name()))
		if strings.HasPrefix(full, cleanBase+string(os.PathSeparator)) {
			if fi, err := os.Lstat(full); err != nil || fi.Mode()&os.ModeSymlink != 0 || fi.IsDir() {
				continue
			}
			_ = os.Remove(full)
		}
	}
}

func readFileBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() || fi.Size() > maxBytes {
		return nil, ErrInvalidArgument
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func formatByteCount(bytes int64) string {
	switch {
	case bytes >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(bytes)/float64(1<<20))
	case bytes >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(bytes)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

func formatByteSize(bytes int64, count int) string {
	if count == 0 {
		return "0 B"
	}
	return fmt.Sprintf("%d 个文件 · %s", count, formatByteCount(bytes))
}
