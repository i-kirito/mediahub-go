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
	if err := os.WriteFile(filepath.Join(tplDir, "plugin_panels", "auto_expire.html"), []byte(`<div id="autoexpire-panel-modal">panel-html</div>`), 0o644); err != nil {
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
	if _, err := mgr.MediaHub.Writer.Exec(`INSERT INTO plugin_logs (plugin_id, level, message, created_at) VALUES ('auto_expire','error','boom',?), ('auto_expire','info','ok',?)`,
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
	if list.Status != "success" || len(list.Data) != 14 || len(list.Plugins) != 14 || list.Total != 14 {
		t.Fatalf("unexpected plugin list envelope: status=%s data=%d plugins=%d total=%d", list.Status, len(list.Data), len(list.Plugins), list.Total)
	}
	var autoExpire *PluginDefinition
	for i := range list.Data {
		if list.Data[i].ID == "auto_expire" {
			autoExpire = &list.Data[i]
		}
	}
	if autoExpire == nil {
		t.Fatalf("auto_expire missing from list")
	}
	if autoExpire.Icon == "" || autoExpire.IconColor == "" || autoExpire.Author == "" || autoExpire.Compatibility == "" || len(autoExpire.Permissions) == 0 {
		t.Fatalf("plugin metadata incomplete: %+v", autoExpire)
	}
	if autoExpire.Panel == nil || autoExpire.Panel.ButtonText == "" || autoExpire.Panel.ButtonIcon == "" || autoExpire.Panel.ButtonColor == "" || autoExpire.Panel.Script != "/static/js/plugin-panels/auto_expire.js" {
		t.Fatalf("auto_expire panel metadata incomplete: %+v", autoExpire.Panel)
	}
	if autoExpire.Runtime.Logs24h != 2 || autoExpire.Runtime.Errors24h != 1 || autoExpire.Runtime.LastRun == "" || autoExpire.Runtime.NextRun == "" || autoExpire.Runtime.RouteCount == 0 {
		t.Fatalf("auto_expire runtime incomplete: %+v", autoExpire.Runtime)
	}
	// Plugins without bundled panel assets must not advertise a panel.
	for _, p := range list.Data {
		if p.ID == "cloud115" && p.Panel != nil {
			t.Fatalf("cloud115 should not expose panel metadata without template assets: %+v", p.Panel)
		}
	}

	// Config endpoint provides legacy data.schema + data.values.
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugins/auto_expire/config", nil)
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
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugins/auto_expire/logs", nil)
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

	// Panel HTML route serves the bundled template.
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugin-center/panels/auto_expire", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "autoexpire-panel-modal") {
		t.Fatalf("panel route failed: code=%d ct=%q body=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	rec = doJSONReq(t, router, http.MethodGet, "/api/plugin-center/panels/does_not_exist", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown panel route = %d, want 404", rec.Code)
	}
}
