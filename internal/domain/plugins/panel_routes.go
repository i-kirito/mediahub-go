package plugins

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
)

var safePluginPanelIDRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// handleGetPluginPanel serves the bundled plugin panel HTML selected only from the
// trusted registry (legacy GET /api/plugin-center/panels/{plugin_id}).
func (s *Service) handleGetPluginPanel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(chi.URLParam(r, "id"))
	if !safePluginPanelIDRe.MatchString(id) {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "插件面板不存在")
		return
	}
	if _, ok := s.lookupDef(id); !ok {
		writeErrorJSON(w, http.StatusNotFound, "not_found", "插件面板不存在")
		return
	}
	if dir := strings.TrimSpace(s.templatesDir); dir != "" {
		raw, err := os.ReadFile(filepath.Join(dir, "plugin_panels", id+".html"))
		if err == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
			return
		}
	}
	// Compatibility fallback when templates dir is unavailable (e.g. unit tests).
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`<div data-plugin-panel-fallback="` + id + `"></div>`))
}
