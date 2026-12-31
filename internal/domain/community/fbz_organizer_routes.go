package community

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
)

func (s *Service) mountFBZOrganizerRoutes(r chi.Router) {
	r.Route("/api/manage/requests/fbz-organizer", func(r chi.Router) {
		r.Use(s.requireFBZAdmin)
		r.Get("/config", s.handleFBZOrganizerConfig)
		r.Post("/config", s.handleFBZOrganizerConfig)
		r.Get("/mappings", s.handleFBZOrganizerMappings)
		r.Post("/scan", s.handleFBZOrganizerScan)
	})
}

func (s *Service) handleFBZOrganizerConfig(w http.ResponseWriter, r *http.Request) {
	t := s.fbzOrganizer
	if t == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "fbz_organizer_unavailable", errOrganizerUnavailable.Error())
		return
	}
	if r.Method == http.MethodPost {
		t.configMu.Lock()
		defer t.configMu.Unlock()
		cfg, _ := t.snapshot()
		input := &cfg
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		if err := decodeRequiredJSON(r, &input); err != nil || input == nil || !cfg.valid() {
			writeErrorJSON(w, http.StatusBadRequest, "invalid_config", "FBZ 整理配置无效")
			return
		}
		if err := s.setKVJSON(r.Context(), fbzOrganizerConfigKey, cfg); err != nil {
			writeDomainError(w, err)
			return
		}
		t.setConfig(cfg)
	}
	cfg, status := t.snapshot()
	writeJSON(w, http.StatusOK, struct {
		Config fbzOrganizerConfig `json:"config"`
		fbzOrganizerStatus
	}{cfg, status})
}

func (s *Service) handleFBZOrganizerMappings(w http.ResponseWriter, r *http.Request) {
	t := s.fbzOrganizer
	if t == nil || t.client == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "fbz_organizer_unavailable", errOrganizerUnavailable.Error())
		return
	}
	mappings, err := t.client.ListFBZOrganizerMappings(r.Context())
	if err != nil {
		writeErrorJSON(w, http.StatusBadGateway, "fbz_organizer_mappings_failed", err.Error())
		return
	}
	type mappingOption struct {
		ID                  string `json:"id"`
		Name                string `json:"name"`
		SourceMode          string `json:"sourceMode"`
		Enabled             bool   `json:"enabled"`
		DedupeIdenticalSha1 bool   `json:"dedupeIdenticalSha1"`
	}
	items := make([]mappingOption, 0, len(mappings))
	for _, mapping := range mappings {
		items = append(items, mappingOption{string(mapping.ID), mapping.Name, mapping.SourceMode, mapping.Enabled, mapping.DedupeIdenticalSha1})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Service) handleFBZOrganizerScan(w http.ResponseWriter, r *http.Request) {
	t := s.fbzOrganizer
	if t == nil {
		writeErrorJSON(w, http.StatusServiceUnavailable, "fbz_organizer_unavailable", errOrganizerUnavailable.Error())
		return
	}
	result, err := t.scanNow(r.Context())
	switch {
	case errors.Is(err, errOrganizerBusy), errors.Is(err, errOrganizerDryRun):
		writeErrorJSON(w, http.StatusConflict, "fbz_organizer_blocked", err.Error())
	case err != nil:
		writeErrorJSON(w, http.StatusBadGateway, "fbz_organizer_scan_failed", err.Error())
	default:
		writeJSON(w, http.StatusOK, map[string]any{"job_id": result.JobID})
	}
}
