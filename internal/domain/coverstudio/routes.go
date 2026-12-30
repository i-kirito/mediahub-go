package coverstudio

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
)

const (
	maxJSONBodyBytes = 2 << 20 // 2 MiB for JSON requests
)

// MountRoutes registers all /api/plugins/cover_studio/* endpoints.
// The caller (internal/web/router.go) wraps this group with CSRFMiddleware,
// AuthMiddleware, and RequireAdmin.
func (s *Service) MountRoutes(r chi.Router) {
	// Exact 1:1 MoviePilot MediaCoverGenerator endpoints
	r.Get("/api/plugins/cover_studio/page-state", s.handlePageState)
	r.Get("/api/plugins/cover_studio/settings", s.handleGetSettings)
	r.Put("/api/plugins/cover_studio/settings", s.handlePutSettings)
	r.Post("/api/plugins/cover_studio/select-style", s.handleSelectStyle)
	r.Post("/api/plugins/cover_studio/set-variant", s.handleSetVariant)
	r.Post("/api/plugins/cover_studio/clear-library-style", s.handleClearLibraryStyle)
	r.Post("/api/plugins/cover_studio/generate-now", s.handleGenerateNow)
	r.Post("/api/plugins/cover_studio/stop-task", s.handleStopTask)
	r.Post("/api/plugins/cover_studio/generate-preview", s.handleGenerateLocalPreview)
	r.Post("/api/plugins/cover_studio/clear-preview", s.handleClearLocalPreview)
	r.Get("/api/plugins/cover_studio/fbz-previews/{style_id}", s.handleFBZStylePreview)
	r.Get("/api/plugins/cover_studio/typography-previews/{key}", s.handleTypographyPreview)
	r.Get("/api/plugins/cover_studio/libraries/{id}/thumb", s.handleGetLibraryThumb)
	r.Delete("/api/plugins/cover_studio/history/{id}", s.handleDeleteHistory)
	r.Post("/api/plugins/cover_studio/clean-images", s.handleCleanImages)
	r.Post("/api/plugins/cover_studio/clean-fonts", s.handleCleanFonts)

	// Core & compatibility endpoints
	r.Get("/api/plugins/cover_studio/status", s.handleStatus)
	r.Get("/api/plugins/cover_studio/catalog", s.handleCatalog)
	r.Get("/api/plugins/cover_studio/libraries", s.handleListLibraries)
	r.Get("/api/plugins/cover_studio/libraries/{library_id}/cover", s.handleGetLibraryCover)

	r.Get("/api/plugins/cover_studio/projects", s.handleListProjects)
	r.Put("/api/plugins/cover_studio/projects", s.handleSaveProject)
	r.Put("/api/plugins/cover_studio/projects/{library_id}", s.handleSaveProject)
	r.Delete("/api/plugins/cover_studio/projects", s.handleDeleteProject)
	r.Delete("/api/plugins/cover_studio/projects/{library_id}", s.handleDeleteProject)

	r.Get("/api/plugins/cover_studio/templates", s.handleListTemplates)
	r.Post("/api/plugins/cover_studio/templates", s.handleCreateTemplate)
	r.Put("/api/plugins/cover_studio/templates/{id}", s.handleUpdateTemplate)
	r.Delete("/api/plugins/cover_studio/templates/{id}", s.handleDeleteTemplate)
	r.Post("/api/plugins/cover_studio/templates/import", s.handleImportTemplate)
	r.Get("/api/plugins/cover_studio/templates/{id}/export", s.handleExportTemplate)

	r.Get("/api/plugins/cover_studio/assets", s.handleListAssets)
	r.Post("/api/plugins/cover_studio/assets", s.handleUploadAsset)
	r.Post("/api/plugins/cover_studio/assets/import-media", s.handleImportMediaAssets)
	r.Get("/api/plugins/cover_studio/assets/{id}", s.handleGetAsset)
	r.Delete("/api/plugins/cover_studio/assets/{id}", s.handleDeleteAsset)

	r.Get("/api/plugins/cover_studio/fonts", s.handleListFonts)
	r.Post("/api/plugins/cover_studio/fonts", s.handleUploadFont)
	r.Delete("/api/plugins/cover_studio/fonts/{id}", s.handleDeleteFont)

	r.Post("/api/plugins/cover_studio/preview", s.handlePreview)
	r.Get("/api/plugins/cover_studio/preview/{token}", s.handleGetPreviewArtifact)
	r.Post("/api/plugins/cover_studio/generate", s.handleGenerate)

	r.Get("/api/plugins/cover_studio/jobs", s.handleListJobs)
	r.Post("/api/plugins/cover_studio/jobs/{id}/cancel", s.handleCancelJob)
	r.Get("/api/plugins/cover_studio/jobs/{id}/download", s.handleDownloadJob)

	r.Get("/api/plugins/cover_studio/schedules", s.handleListSchedules)
	r.Post("/api/plugins/cover_studio/schedules", s.handleCreateSchedule)
	r.Put("/api/plugins/cover_studio/schedules/{id}", s.handleUpdateSchedule)
	r.Post("/api/plugins/cover_studio/schedules/{id}/run", s.handleRunSchedule)
	r.Delete("/api/plugins/cover_studio/schedules/{id}", s.handleDeleteSchedule)

	r.Get("/api/plugins/cover_studio/history", s.handleListHistory)
	r.Get("/api/plugins/cover_studio/history/{id}/image", s.handleGetHistoryImage)
	r.Get("/api/plugins/cover_studio/backups", s.handleListBackups)
	r.Get("/api/plugins/cover_studio/backups/{id}/image", s.handleGetBackupImage)
	r.Post("/api/plugins/cover_studio/backups/{id}/restore", s.handleRestoreBackup)
}

// Routes returns a standalone chi.Router mounted with all Cover Studio routes (for unit tests).
func (s *Service) Routes() chi.Router {
	r := chi.NewRouter()
	s.MountRoutes(r)
	return r
}

func (s *Service) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeOK(w, s.Status(r.Context()))
}

func (s *Service) handleCatalog(w http.ResponseWriter, _ *http.Request) {
	writeOK(w, Catalog())
}

func (s *Service) handleListLibraries(w http.ResponseWriter, r *http.Request) {
	libs, err := s.ListLibraries(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, libs)
}

func (s *Service) handleGetLibraryCover(w http.ResponseWriter, r *http.Request) {
	libID := strings.TrimSpace(chi.URLParam(r, "library_id"))
	raw, mimeType, err := s.FetchCurrentLibraryCover(r.Context(), libID)
	if err != nil {
		writeErr(w, err)
		return
	}
	etag := computeETag(raw)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Service) handleListProjects(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListProjects(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, items)
}

func (s *Service) handleSaveProject(w http.ResponseWriter, r *http.Request) {
	var p Project
	if err := decodeJSON(w, r, &p, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	if paramID := strings.TrimSpace(chi.URLParam(r, "library_id")); paramID != "" {
		p.LibraryID = paramID
	}
	saved, err := s.SaveProject(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	libID := strings.TrimSpace(chi.URLParam(r, "library_id"))
	if libID == "" {
		libID = strings.TrimSpace(r.URL.Query().Get("library_id"))
	}
	if err := s.DeleteProject(r.Context(), libID); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{"deleted": true, "library_id": libID})
}

func (s *Service) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListTemplates(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, items)
}

func (s *Service) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	var t Template
	if err := decodeJSON(w, r, &t, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	saved, err := s.CreateTemplate(r.Context(), t)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleUpdateTemplate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var t Template
	if err := decodeJSON(w, r, &t, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	saved, err := s.UpdateTemplate(r.Context(), id, t)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleDeleteTemplate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if err := s.DeleteTemplate(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{"deleted": true, "id": id})
}

func (s *Service) handleImportTemplate(w http.ResponseWriter, r *http.Request) {
	body := http.MaxBytesReader(w, r.Body, 512<<10)
	defer body.Close()
	raw, err := io.ReadAll(body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, ErrPayloadTooLarge)
		} else {
			writeErr(w, ErrInvalidArgument)
		}
		return
	}
	saved, err := s.ImportTemplate(r.Context(), raw)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleExportTemplate(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	env, err := s.ExportTemplate(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="cover-template-`+sanitizeHeaderFilename(id, "export")+`.json"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(env)
}

func (s *Service) handleListAssets(w http.ResponseWriter, r *http.Request) {
	libID := strings.TrimSpace(r.URL.Query().Get("library_id"))
	items, err := s.ListAssets(r.Context(), libID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, items)
}

func (s *Service) handleUploadAsset(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxAssetUploadBytes+512<<10)
	err := r.ParseMultipartForm(MaxAssetUploadBytes)
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, ErrPayloadTooLarge)
		} else {
			writeErr(w, ErrInvalidArgument)
		}
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, ErrInvalidArgument)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxAssetUploadBytes+1))
	if err != nil {
		writeErr(w, err)
		return
	}
	if len(data) > MaxAssetUploadBytes {
		writeErr(w, ErrPayloadTooLarge)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" && header != nil {
		name = header.Filename
	}
	category := r.FormValue("category")
	libraryID := r.FormValue("library_id")
	saved, err := s.UploadAsset(r.Context(), name, category, libraryID, data)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleImportMediaAssets(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryID string `json:"library_id"`
		Limit     int    `json:"limit"`
	}
	if err := decodeJSON(w, r, &req, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	items, err := s.ImportMediaAssets(r.Context(), req.LibraryID, req.Limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, items)
}

func (s *Service) handleGetAsset(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	raw, a, err := s.GetAssetBytes(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", a.MimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Service) handleDeleteAsset(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if err := s.DeleteAsset(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{"deleted": true, "id": id})
}

func (s *Service) handleListFonts(w http.ResponseWriter, r *http.Request) {
	data, err := s.ListFonts(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, data)
}

func (s *Service) handleUploadFont(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxFontUploadBytes+512<<10)
	err := r.ParseMultipartForm(MaxFontUploadBytes)
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, ErrPayloadTooLarge)
		} else {
			writeErr(w, ErrInvalidArgument)
		}
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeErr(w, ErrInvalidArgument)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, MaxFontUploadBytes+1))
	if err != nil {
		writeErr(w, err)
		return
	}
	if len(data) > MaxFontUploadBytes {
		writeErr(w, ErrPayloadTooLarge)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" && header != nil {
		name = header.Filename
	}
	saved, err := s.UploadFont(r.Context(), name, data)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleDeleteFont(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if err := s.DeleteFont(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{"deleted": true, "id": id})
}

func (s *Service) handlePreview(w http.ResponseWriter, r *http.Request) {
	var req RenderRequest
	if err := decodeJSON(w, r, &req, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	res, err := s.RenderPreview(r.Context(), req)
	if err != nil {
		writeErr(w, err)
		return
	}
	token := s.StorePreviewArtifact(res)
	previewURL := ""
	if token != "" {
		previewURL = "/api/plugins/cover_studio/preview/" + token
	}
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("delivery")), "url") && previewURL != "" {
		writeOK(w, map[string]any{
			"preview_url":   previewURL,
			"mime_type":     res.MimeType,
			"format":        res.Format,
			"width":         res.Width,
			"height":        res.Height,
			"frames":        res.Frames,
			"size_bytes":    len(res.Data),
			"downgraded":    res.Downgraded,
			"poster_source": res.PosterSource,
			"poster_count":  res.PosterCount,
		})
		return
	}
	w.Header().Set("Content-Type", res.MimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(res.Data)))
	w.Header().Set("X-Cover-Width", strconv.Itoa(res.Width))
	w.Header().Set("X-Cover-Height", strconv.Itoa(res.Height))
	w.Header().Set("X-Cover-Frames", strconv.Itoa(res.Frames))
	w.Header().Set("X-Cover-Poster-Source", res.PosterSource)
	w.Header().Set("X-Cover-Poster-Count", strconv.Itoa(res.PosterCount))
	w.Header().Set("X-Cover-Downgraded", strconv.FormatBool(res.Downgraded))
	if previewURL != "" {
		w.Header().Set("X-Cover-Preview-URL", previewURL)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res.Data)
}

func (s *Service) handleGetPreviewArtifact(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(chi.URLParam(r, "token"))
	res, ok := s.GetPreviewArtifact(token)
	if !ok || res == nil || len(res.Data) == 0 {
		writeErr(w, ErrNotFound)
		return
	}
	w.Header().Set("Content-Type", res.MimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(res.Data)))
	if r.URL.Query().Get("download") == "1" {
		ext := mimeToExt(res.MimeType)
		if ext == "" {
			ext = "png"
		}
		w.Header().Set("Content-Disposition", `attachment; filename="cover-preview.`+ext+`"`)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(res.Data)
}

func (s *Service) handleFBZStylePreview(w http.ResponseWriter, r *http.Request) {
	styleID := strings.TrimSpace(chi.URLParam(r, "style_id"))
	variant := strings.TrimSpace(r.URL.Query().Get("variant"))
	if variant == "" {
		variant = "animated"
	}
	useLocal := r.URL.Query().Get("local") == "1" || strings.EqualFold(r.URL.Query().Get("local"), "true")
	data, mime, err := s.GetFBZStylePreviewVariant(r.Context(), styleID, variant, useLocal)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if useLocal {
		w.Header().Set("Cache-Control", "private, no-cache")
	} else {
		w.Header().Set("Cache-Control", "private, max-age=86400")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Service) handleTypographyPreview(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(chi.URLParam(r, "key"))
	data, err := s.GetTypographyPreview(r.Context(), key)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Service) handlePageState(w http.ResponseWriter, r *http.Request) {
	writeOK(w, s.GetPageState(r.Context()))
}

func (s *Service) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeOK(w, s.GetMPSettings(r.Context()))
}

func (s *Service) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	in := s.GetMPSettings(r.Context())
	if err := decodeJSON(w, r, &in, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	saved, err := s.SaveMPSettings(r.Context(), in)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleSelectStyle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index     int    `json:"index"`
		StyleID   string `json:"style_id"`
		LibraryID string `json:"library_id"`
	}
	if err := decodeJSON(w, r, &req, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	idx := req.Index
	if idx == 0 && req.StyleID != "" {
		if st, ok := NormalizeFBZStyle(req.StyleID); ok {
			idx = st.Index
		}
	}
	if _, err := s.SelectStyle(r.Context(), idx, req.LibraryID); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, s.GetPageState(r.Context()))
}

func (s *Service) handleSetVariant(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Variant   string `json:"variant"`
		LibraryID string `json:"library_id"`
	}
	if err := decodeJSON(w, r, &req, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := s.SetVariant(r.Context(), req.Variant, req.LibraryID); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, s.GetPageState(r.Context()))
}

func (s *Service) handleClearLibraryStyle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryID string `json:"library_id"`
	}
	if err := decodeJSON(w, r, &req, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	if err := s.ClearLibraryStyle(r.Context(), req.LibraryID); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, s.GetPageState(r.Context()))
}

func (s *Service) handleGenerateNow(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryID string `json:"library_id"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(w, r, &req, maxJSONBodyBytes); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, err)
			return
		}
	}
	task, err := s.StartMPGenerateNow(r.Context(), req.LibraryID, false)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{
		"task":  task,
		"state": s.GetPageState(r.Context()),
	})
}

func (s *Service) handleStopTask(w http.ResponseWriter, r *http.Request) {
	task := s.StopMPTask()
	writeOK(w, map[string]any{
		"task":  task,
		"state": s.GetPageState(r.Context()),
	})
}

func (s *Service) handleGenerateLocalPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		LibraryID string `json:"library_id"`
	}
	if err := decodeJSON(w, r, &req, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	lp, err := s.GenerateLocalPreview(r.Context(), req.LibraryID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{
		"local_preview": lp,
		"state":         s.GetPageState(r.Context()),
	})
}

func (s *Service) handleClearLocalPreview(w http.ResponseWriter, r *http.Request) {
	if err := s.ClearLocalPreview(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, s.GetPageState(r.Context()))
}

func (s *Service) handleGetLibraryThumb(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	raw, mime, err := s.GetLibraryThumb(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	etag := computeETag(raw)
	w.Header().Set("ETag", etag)
	if strings.TrimSpace(r.URL.Query().Get("v")) != "" && strings.TrimSpace(r.URL.Query().Get("rt")) == "" {
		w.Header().Set("Cache-Control", "private, max-age=300")
	} else {
		w.Header().Set("Cache-Control", "private, no-cache")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Service) handleDeleteHistory(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if err := s.DeleteHistory(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{"deleted": true, "id": id})
}

func (s *Service) handleCleanImages(w http.ResponseWriter, r *http.Request) {
	res, err := s.CleanImages(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, res)
}

func (s *Service) handleCleanFonts(w http.ResponseWriter, r *http.Request) {
	res, err := s.CleanFonts(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, res)
}

func (s *Service) handleGenerate(w http.ResponseWriter, r *http.Request) {
	var req GenerateRequest
	if err := decodeJSON(w, r, &req, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	job, err := s.StartGenerateJob(r.Context(), req, "")
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, job)
}

func (s *Service) handleListJobs(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListJobs(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, items)
}

func (s *Service) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	job, err := s.CancelJob(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, job)
}

func (s *Service) handleDownloadJob(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	raw, hist, err := s.DownloadJobOutput(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	ext := mimeToExt(hist.MimeType)
	if ext == "" {
		ext = "png"
	}
	w.Header().Set("Content-Type", hist.MimeType)
	w.Header().Set("Content-Disposition", `attachment; filename="cover-`+sanitizeHeaderFilename(hist.LibraryID, "output")+`.`+ext+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Service) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListSchedules(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, items)
}

func (s *Service) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	var sc Schedule
	if err := decodeJSON(w, r, &sc, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	sc.ID = ""
	saved, err := s.SaveSchedule(r.Context(), sc)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleUpdateSchedule(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	var sc Schedule
	if err := decodeJSON(w, r, &sc, maxJSONBodyBytes); err != nil {
		writeErr(w, err)
		return
	}
	sc.ID = id
	saved, err := s.SaveSchedule(r.Context(), sc)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, saved)
}

func (s *Service) handleRunSchedule(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	job, err := s.RunScheduleNow(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, job)
}

func (s *Service) handleDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if err := s.DeleteSchedule(r.Context(), id); err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{"deleted": true, "id": id})
}

func (s *Service) handleListHistory(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListHistory(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, items)
}

func (s *Service) handleGetHistoryImage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	raw, hist, err := s.GetHistoryImage(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", hist.MimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	if r.URL.Query().Get("download") == "1" {
		ext := mimeToExt(hist.MimeType)
		if ext == "" {
			ext = "png"
		}
		w.Header().Set("Content-Disposition", `attachment; filename="cover-`+sanitizeHeaderFilename(hist.LibraryID, "history")+`.`+ext+`"`)
	}
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Service) handleListBackups(w http.ResponseWriter, r *http.Request) {
	items, err := s.ListBackups(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, items)
}

func (s *Service) handleGetBackupImage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	raw, b, err := s.GetBackupImage(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", b.MimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *Service) handleRestoreBackup(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	b, target, err := s.RestoreBackup(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeOK(w, map[string]any{
		"backup":        b,
		"upload_target": target,
		"restored":      true,
	})
}

// ---------------- HTTP Helpers ----------------

func computeETag(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("\"%x\"", sum[:8])
}

func etagMatches(ifNoneMatch, etag string) bool {
	header := strings.TrimSpace(ifNoneMatch)
	if header == "" || etag == "" {
		return false
	}
	if header == "*" {
		return true
	}
	norm := func(tag string) string {
		t := strings.TrimSpace(tag)
		if strings.HasPrefix(t, "W/") || strings.HasPrefix(t, "w/") {
			t = strings.TrimSpace(t[2:])
		}
		return t
	}
	target := norm(etag)
	for _, part := range strings.Split(header, ",") {
		p := strings.TrimSpace(part)
		if p == "*" || norm(p) == target {
			return true
		}
	}
	return false
}

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	body := http.MaxBytesReader(w, r.Body, maxBytes)
	defer body.Close()
	dec := json.NewDecoder(body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return ErrPayloadTooLarge
		}
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%w: %w", ErrInvalidArgument, io.EOF)
		}
		return ErrInvalidArgument
	}
	return nil
}

func writeOK(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "success",
		"success": true,
		"data":    data,
	})
}

func writeErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	errCode := "internal_error"
	switch {
	case errors.Is(err, ErrNotFound):
		code = http.StatusNotFound
		errCode = "not_found"
	case errors.Is(err, ErrInvalidArgument), errors.Is(err, ErrJobNotCancellable):
		code = http.StatusBadRequest
		errCode = "invalid_argument"
	case errors.Is(err, ErrUnsupportedMedia):
		code = http.StatusUnsupportedMediaType
		errCode = "unsupported_media_type"
	case errors.Is(err, ErrPayloadTooLarge):
		code = http.StatusRequestEntityTooLarge
		errCode = "payload_too_large"
	case errors.Is(err, ErrPathTraversal):
		code = http.StatusForbidden
		errCode = "path_traversal"
	case errors.Is(err, ErrGatewayNotReady):
		code = http.StatusServiceUnavailable
		errCode = "gateway_not_configured"
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "error",
		"success": false,
		"code":    errCode,
		"message": err.Error(),
	})
}
