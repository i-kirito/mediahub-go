package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPluginCenterListConfigLogsAndPanelShape(t *testing.T) {
	mgr := openTestDB(t)
	tplDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tplDir, "plugin_panels"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, "plugin_panels", "quark115.html"), []byte(`<div id="quark115-panel-modal">panel-html</div>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, "plugin_panels", "hdhive.html"), []byte(`<div id="hdhive-panel-modal">hdhive-panel-html</div>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, "plugin_panels", "aiying.html"), []byte(`<div id="aiying-panel-modal">aiying-panel-html</div>`), 0o644); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTemplatesDir(tplDir),
		WithClock(func() time.Time { return now }),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	// Seed a recent plugin log so runtime counters are populated.
	if _, err := mgr.MediaHub.Writer.Exec(`INSERT INTO plugin_logs (plugin_id, level, message, created_at) VALUES ('quark115','error','boom',?), ('quark115','info','ok',?)`,
		now.Add(-time.Hour).Format(SQLiteTimeLayout), now.Add(-2*time.Hour).Format(SQLiteTimeLayout)); err != nil {
		t.Fatalf("seed plugin_logs: %v", err)
	}
	router := svc.Routes()

	rec := doJSONReq(t, router, http.MethodGet, "/api/plugins", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/plugins status=%d body=%s", rec.Code, rec.Body.String())
	}
	var list struct {
		Status  string             `json:"status"`
		Data    []PluginDefinition `json:"data"`
		Plugins []PluginDefinition `json:"plugins"`
		Total   int                `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode plugins: %v", err)
	}
	if list.Status != "success" || len(list.Data) != 7 || len(list.Plugins) != 7 || list.Total != 7 {
		t.Fatalf("unexpected plugin list envelope: status=%s data=%d plugins=%d total=%d", list.Status, len(list.Data), len(list.Plugins), list.Total)
	}
	removedIDs := map[string]bool{
		"emby_restart":      true,
		"smart_collections": true,
		"re0_to_fcloudpan":  true,
		"hhkan":             true,
		"hdhive":            true,
		"aiying":            true,
		"cloud115":          true,
	}
	var quark *PluginDefinition
	for i := range list.Data {
		if removedIDs[list.Data[i].ID] {
			t.Fatalf("removed plugin %q must not appear in GET /api/plugins", list.Data[i].ID)
		}
		if list.Data[i].Retired {
			t.Fatalf("plugin %q unexpectedly marked retired", list.Data[i].ID)
		}
		if list.Data[i].ID == "quark115" {
			quark = &list.Data[i]
		}
	}
	if quark == nil {
		t.Fatalf("quark115 missing from list")
	}
	if quark.Icon == "" || quark.IconColor == "" || quark.Author == "" || quark.Compatibility == "" || len(quark.Permissions) == 0 {
		t.Fatalf("plugin metadata incomplete: %+v", quark)
	}
	if quark.Panel == nil || quark.Panel.ButtonText == "" || quark.Panel.ButtonIcon == "" || quark.Panel.ButtonColor == "" || quark.Panel.Script != "/static/js/plugin-panels/quark115.js" {
		t.Fatalf("quark115 panel metadata incomplete: %+v", quark.Panel)
	}
	if quark.Runtime.Logs24h != 2 || quark.Runtime.Errors24h != 1 || quark.Runtime.LastRun == "" || quark.Runtime.NextRun == "" || quark.Runtime.RouteCount == 0 {
		t.Fatalf("quark115 runtime incomplete: %+v", quark.Runtime)
	}
	// Plugins without bundled panel assets must not advertise a panel.
	var coverStudio *PluginDefinition
	var subAssistant *PluginDefinition
	for i := range list.Data {
		p := list.Data[i]
		if p.ID == "cloud115" && p.Panel != nil {
			t.Fatalf("cloud115 should not expose panel metadata without template assets: %+v", p.Panel)
		}
		if p.ID == "cover_studio" {
			coverStudio = &list.Data[i]
		}
		if p.ID == "subscription_assistant" {
			subAssistant = &list.Data[i]
		}
	}
	if coverStudio == nil || coverStudio.Panel == nil || coverStudio.Panel.Script != "/static/js/cover-studio.js" || coverStudio.Panel.Style != "/static/css/cover-studio.css" {
		t.Fatalf("cover_studio panel metadata incomplete: %+v", coverStudio)
	}
	if subAssistant == nil || !subAssistant.HasPanel || subAssistant.Panel == nil || !subAssistant.Panel.HideConfig || subAssistant.Panel.ButtonText != "订阅助手" || subAssistant.Panel.Script != "/static/js/plugin-panels/subscription_assistant.js" || subAssistant.Panel.Style != "/static/css/plugin-panels/subscription_assistant.css" {
		t.Fatalf("subscription_assistant panel metadata incomplete: %+v", subAssistant)
	}

	// Config endpoint provides legacy data.schema + data.values.
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugins/quark115/config", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET config status=%d body=%s", rec.Code, rec.Body.String())
	}
	var cfg struct {
		Status string `json:"status"`
		Data   struct {
			Schema []map[string]any `json:"schema"`
			Values map[string]any   `json:"values"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if cfg.Status != "success" || len(cfg.Data.Schema) == 0 || cfg.Data.Values == nil {
		t.Fatalf("unexpected config response: %s", rec.Body.String())
	}

	// Logs endpoint returns data array for plugin-center.js.
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugins/quark115/logs", nil)
	var logsResp struct {
		Status string           `json:"status"`
		Data   []map[string]any `json:"data"`
		Logs   []map[string]any `json:"logs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &logsResp); err != nil {
		t.Fatalf("decode logs: %v", err)
	}
	if logsResp.Status != "success" || len(logsResp.Data) != 2 || len(logsResp.Logs) != 2 {
		t.Fatalf("unexpected logs response: %s", rec.Body.String())
	}

	// Hidden-in-center cloud115, hdhive & aiying plugins remain fully addressable via GetPlugin and their routes.
	cloud115Def, err := svc.GetPlugin(context.Background(), "cloud115")
	if err != nil || cloud115Def.ID != "cloud115" || !cloud115Def.HiddenInCenter {
		t.Fatalf("GetPlugin(cloud115) failed: def=%+v err=%v", cloud115Def, err)
	}
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugins/cloud115/status", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"plugin_id":"cloud115"`) {
		t.Fatalf("GET /api/plugins/cloud115/status failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, router, http.MethodPut, "/api/plugins/cloud115/config", map[string]any{"dry_run": false})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"dry_run":false`) {
		t.Fatalf("PUT /api/plugins/cloud115/config failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	hdhiveDef, err := svc.GetPlugin(context.Background(), "hdhive")
	if err != nil || hdhiveDef.ID != "hdhive" || !hdhiveDef.HiddenInCenter {
		t.Fatalf("GetPlugin(hdhive) failed: def=%+v err=%v", hdhiveDef, err)
	}
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugin-center/panels/hdhive", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "hdhive-panel-modal") {
		t.Fatalf("hdhive panel route failed: code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	aiyingDef, err := svc.GetPlugin(context.Background(), "aiying")
	if err != nil || aiyingDef.ID != "aiying" || !aiyingDef.HiddenInCenter {
		t.Fatalf("GetPlugin(aiying) failed: def=%+v err=%v", aiyingDef, err)
	}
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugin-center/panels/aiying", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "aiying-panel-modal") {
		t.Fatalf("aiying panel route failed: code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}

	// Panel HTML route serves the bundled template.
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugin-center/panels/quark115", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "quark115-panel-modal") {
		t.Fatalf("panel route failed: code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugin-center/panels/does_not_exist", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown panel route = %d, want 404", rec.Code)
	}
	// Removed plugins and their panels/endpoints must cleanly return 404.
	for _, removedPanel := range []string{"emby_restart", "smart_collections", "re0_to_fcloudpan"} {
		rec = doJSONReq(t, router, http.MethodGet, "/api/plugin-center/panels/"+removedPanel, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("removed panel %q = %d, want 404", removedPanel, rec.Code)
		}
	}
	for _, removedEp := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/plugins/emby_restart/status"},
		{http.MethodGet, "/api/plugins/emby_restart/config"},
		{http.MethodPost, "/api/plugins/emby_restart/trigger"},
		{http.MethodGet, "/api/plugins/smart_collections/list"},
		{http.MethodGet, "/api/plugins/smart_collections/collection/1"},
		{http.MethodPost, "/api/plugins/smart_collections/sync"},
		{http.MethodPost, "/api/plugins/re0_to_fcloudpan/enable"},
	} {
		rec = doJSONReq(t, router, removedEp.method, removedEp.path, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("removed endpoint %s %s = %d, want 404 (body=%s)", removedEp.method, removedEp.path, rec.Code, rec.Body.String())
		}
	}
}

func TestPluginCenterIconColorsExistInCompiledTailwind(t *testing.T) {
	cssBytes, err := os.ReadFile(filepath.Join("..", "..", "..", "frontend", "static", "css", "tailwind.min.css"))
	if err != nil {
		t.Fatalf("read tailwind.min.css: %v", err)
	}
	css := string(cssBytes)
	for id, meta := range pluginCenterCatalog {
		for _, cls := range strings.Fields(meta.iconColor) {
			if !strings.Contains(css, "."+cls+"{") {
				t.Errorf("plugin %q iconColor class %q is missing from frontend/static/css/tailwind.min.css", id, cls)
			}
		}
	}
}
