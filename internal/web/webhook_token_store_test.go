package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/notify"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func openTestWebDB(t *testing.T) *db.Manager {
	t.Helper()
	mgr, err := db.Open(context.Background(), db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	t.Cleanup(func() {
		_ = mgr.Close()
	})
	return mgr
}

func TestWebhookTokenStoreAtomicPersistence(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	initialJSON := `{
  "emby_host": "http://127.0.0.1:8096",
  "webhook_token": "initial-secret-token-1",
  "nested": {"keep": true}
}
`
	if err := os.WriteFile(cfgPath, []byte(initialJSON), 0o644); err != nil {
		t.Fatalf("seed config.json: %v", err)
	}

	store := NewWebhookTokenStore("initial-secret-token-1", cfgPath, false)
	if got := store.Get(); got != "initial-secret-token-1" {
		t.Fatalf("initial Get() = %q, want initial-secret-token-1", got)
	}

	const newTok = "rotated-secret-token-20261231"
	if err := store.Update(newTok); err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if got := store.Get(); got != newTok {
		t.Fatalf("Get() after update = %q, want %q", got, newTok)
	}

	fi, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config.json: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config.json permissions = %o, want 0600", perm)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.json: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal updated config.json: %v", err)
	}
	if parsed["webhook_token"] != newTok {
		t.Fatalf("config.json webhook_token = %v, want %q", parsed["webhook_token"], newTok)
	}
	if parsed["emby_host"] != "http://127.0.0.1:8096" {
		t.Fatalf("config.json dropped emby_host: %v", parsed)
	}
	nested, ok := parsed["nested"].(map[string]any)
	if !ok || nested["keep"] != true {
		t.Fatalf("config.json dropped nested object: %v", parsed)
	}

	// Non-object JSON must be rejected without mutating memory.
	badPath := filepath.Join(dir, "array.json")
	_ = os.WriteFile(badPath, []byte(`["not-an-object"]`), 0o600)
	badStore := NewWebhookTokenStore("keep-me-token-99", badPath, false)
	if err := badStore.Update("another-valid-token-99"); err == nil {
		t.Fatalf("expected error on non-object JSON config file")
	}
	if got := badStore.Get(); got != "keep-me-token-99" {
		t.Fatalf("in-memory token mutated on failed write: %q", got)
	}
}

func TestWebhookTokenHotReloadAndSettingsAPI(t *testing.T) {
	mgr := openTestWebDB(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"emby_host":"http://127.0.0.1:8096","webhook_token":"old-token-123456"}`), 0o600); err != nil {
		t.Fatalf("seed config.json: %v", err)
	}

	store := NewWebhookTokenStore("old-token-123456", cfgPath, false)
	cfg := &config.Config{
		ConfigFile:             cfgPath,
		WebhookToken:           "old-token-123456",
		WebhookAllowQueryToken: true,
		WebhookBridgeListen:    "127.0.0.1:10309",
	}
	h := newSettingsCompatHandler(Dependencies{
		Config:            cfg,
		DB:                mgr,
		WebhookTokenStore: store,
	})
	router := chi.NewRouter()
	h.mountAdminRoutes(router)

	// Wire notify.WebhookAuthMiddleware to store.Get for real-time hot-reload verification.
	mw := notify.WebhookAuthMiddleware(notify.WebhookAuthConfig{
		Token:         cfg.WebhookToken,
		TokenProvider: store.Get,
	})
	webhookHandler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	callWebhook := func(tok string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhook", strings.NewReader(`{"Event":"system.webhooktest"}`))
		req.Header.Set("X-Webhook-Token", tok)
		rr := httptest.NewRecorder()
		webhookHandler.ServeHTTP(rr, req)
		return rr.Code
	}

	if code := callWebhook("old-token-123456"); code != http.StatusOK {
		t.Fatalf("old token should succeed before rotation, got %d", code)
	}
	const rotatedToken = "new-hot-token-9876543210"
	if code := callWebhook(rotatedToken); code != http.StatusForbidden {
		t.Fatalf("new token should be rejected before rotation, got %d", code)
	}

	// 1. GET /api/settings must mask token and return metadata fields.
	rrGet := httptest.NewRecorder()
	router.ServeHTTP(rrGet, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if rrGet.Code != http.StatusOK {
		t.Fatalf("GET /api/settings code=%d body=%s", rrGet.Code, rrGet.Body.String())
	}
	if strings.Contains(rrGet.Body.String(), "old-token-123456") {
		t.Fatalf("GET /api/settings leaked plaintext webhook token")
	}
	var getResp struct {
		Status string         `json:"status"`
		Data   map[string]any `json:"data"`
	}
	_ = json.Unmarshal(rrGet.Body.Bytes(), &getResp)
	if getResp.Data["webhook_token"] != "****" ||
		getResp.Data["webhook_token_configured"] != true ||
		getResp.Data["webhook_token_readonly"] != false ||
		getResp.Data["webhook_token_source"] != "config" ||
		getResp.Data["webhook_allow_query_token"] != true ||
		getResp.Data["webhook_bridge_enabled"] != true {
		t.Fatalf("unexpected GET /api/settings webhook fields: %+v", getResp.Data)
	}

	// 2. Submitting "****" or "" must preserve existing token.
	for _, preservedVal := range []string{"****", ""} {
		body, _ := json.Marshal(map[string]any{
			"pulse_url":     "https://hub.example.com",
			"webhook_token": preservedVal,
		})
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewReader(body)))
		if rr.Code != http.StatusOK {
			t.Fatalf("POST /api/settings with %q status=%d body=%s", preservedVal, rr.Code, rr.Body.String())
		}
		if store.Get() != "old-token-123456" {
			t.Fatalf("submitting %q unexpectedly changed token to %q", preservedVal, store.Get())
		}
	}

	// 3. Invalid tokens must return 400 and never echo plaintext.
	badTokens := []string{
		"short77",
		strings.Repeat("a", 257),
		"space token 1234",
		"line1\nline2345",
		"tab\ttoken1234",
		"ctrl\x00token123",
		"del\x7ftoken1234",
	}
	for _, bad := range badTokens {
		body, _ := json.Marshal(map[string]any{"webhook_token": bad})
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewReader(body)))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid token len=%d, got %d body=%s", len(bad), rr.Code, rr.Body.String())
		}
		if strings.Contains(rr.Body.String(), bad) {
			t.Fatalf("error response echoed plaintext invalid token")
		}
	}

	// 4. Valid rotation via POST /api/settings takes effect immediately without restart and stays out of kv_state.
	postBody, _ := json.Marshal(map[string]any{
		"pulse_url":     "https://pulse.example.com",
		"webhook_token": rotatedToken,
	})
	rrPost := httptest.NewRecorder()
	router.ServeHTTP(rrPost, httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewReader(postBody)))
	if rrPost.Code != http.StatusOK {
		t.Fatalf("POST /api/settings rotation failed: code=%d body=%s", rrPost.Code, rrPost.Body.String())
	}

	if code := callWebhook(rotatedToken); code != http.StatusOK {
		t.Fatalf("rotated token must be accepted immediately without restart, got %d", code)
	}
	if code := callWebhook("old-token-123456"); code != http.StatusForbidden {
		t.Fatalf("old token must be rejected immediately after rotation, got %d", code)
	}

	// Verify kv_state legacy_system_settings NEVER contains webhook_token or plaintext secret.
	var kvRaw string
	if err := mgr.MediaHub.Reader.QueryRowContext(context.Background(), `SELECT value_json FROM kv_state WHERE key = ?`, legacySettingsKVKey).Scan(&kvRaw); err != nil {
		t.Fatalf("query kv_state failed: %v", err)
	}
	if strings.Contains(kvRaw, "webhook_token") || strings.Contains(kvRaw, rotatedToken) {
		t.Fatalf("webhook_token must NEVER be persisted in kv_state legacy_system_settings, got: %s", kvRaw)
	}

	// Verify GET /api/settings still never returns plaintext.
	rrGet2 := httptest.NewRecorder()
	router.ServeHTTP(rrGet2, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if strings.Contains(rrGet2.Body.String(), rotatedToken) {
		t.Fatalf("GET /api/settings leaked rotated plaintext token")
	}
}

func TestWebhookTokenEnvLockedReadonly(t *testing.T) {
	mgr := openTestWebDB(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"webhook_token":"file-token-12345"}`), 0o600); err != nil {
		t.Fatalf("seed config.json: %v", err)
	}

	const envTok = "env-locked-token-99999"
	store := NewWebhookTokenStore(envTok, cfgPath, true)
	h := newSettingsCompatHandler(Dependencies{
		Config:            &config.Config{ConfigFile: cfgPath, WebhookToken: envTok},
		DB:                mgr,
		WebhookTokenStore: store,
	})
	router := chi.NewRouter()
	h.mountAdminRoutes(router)

	// GET /api/settings reports readonly + source="env" and masks token.
	rrGet := httptest.NewRecorder()
	router.ServeHTTP(rrGet, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if rrGet.Code != http.StatusOK {
		t.Fatalf("GET /api/settings status=%d", rrGet.Code)
	}
	if strings.Contains(rrGet.Body.String(), envTok) {
		t.Fatalf("GET /api/settings leaked env token")
	}
	var getResp struct {
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(rrGet.Body.Bytes(), &getResp)
	if getResp.Data["webhook_token_readonly"] != true || getResp.Data["webhook_token_source"] != "env" || getResp.Data["webhook_token_configured"] != true || getResp.Data["webhook_token"] != "****" {
		t.Fatalf("unexpected env-locked GET /api/settings payload: %+v", getResp.Data)
	}

	// POST /api/settings trying to change webhook_token must return 400.
	body, _ := json.Marshal(map[string]any{"webhook_token": "attempt-override-12345"})
	rrPost := httptest.NewRecorder()
	router.ServeHTTP(rrPost, httptest.NewRequest(http.MethodPost, "/api/settings", bytes.NewReader(body)))
	if rrPost.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when env-locked, got %d body=%s", rrPost.Code, rrPost.Body.String())
	}
	if !strings.Contains(rrPost.Body.String(), "EP_WEBHOOK_TOKEN") {
		t.Fatalf("expected EP_WEBHOOK_TOKEN in error message, got %s", rrPost.Body.String())
	}
	if store.Get() != envTok {
		t.Fatalf("env-locked store token changed: %q", store.Get())
	}
	raw, _ := os.ReadFile(cfgPath)
	if !strings.Contains(string(raw), "file-token-12345") {
		t.Fatalf("env-locked rejection should not modify config.json: %s", string(raw))
	}
}
