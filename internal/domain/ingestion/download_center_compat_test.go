package ingestion

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
)

type recordingPingDownloader struct {
	mu           sync.Mutex
	pingedConfig DownloadClientConfig
	pingCalls    int
	pingErr      error
}

func (d *recordingPingDownloader) Ping(_ context.Context, client DownloadClientConfig) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.pingCalls++
	d.pingedConfig = client
	return d.pingErr
}

func (d *recordingPingDownloader) ListTasks(_ context.Context, _ DownloadClientConfig) ([]DownloadTask, error) {
	return nil, nil
}

func (d *recordingPingDownloader) DeleteTasks(_ context.Context, _ DownloadClientConfig, _ []string, _ bool) error {
	return nil
}

func newDownloadClientCompatTestRouter(t *testing.T, dl DownloaderClient, forceDryRun bool) (*Service, chi.Router) {
	t.Helper()
	mgr := openTestDB(t)
	now := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)

	opts := []Option{
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithTelemetryDB(mgr.Telemetry.Reader, mgr.Telemetry.Writer),
		WithSecretKey([]byte("download-client-compat-test-key!")),
		WithClock(func() time.Time { return now }),
		WithDryRun(forceDryRun),
	}
	if dl != nil {
		opts = append(opts, WithDownloader(dl))
	}
	svc := NewService(opts...)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}

	r := chi.NewRouter()
	svc.MountDownloadCenterCompatRoutes(r)
	return svc, r
}

func TestHandleTestClientHydratesStoredPasswordWhenURLMatches(t *testing.T) {
	dl := &recordingPingDownloader{}
	_, r := newDownloadClientCompatTestRouter(t, dl, false)

	// Seed a client with a secret password via POST /api/download-center/clients.
	savePayload := `{
		"name": "qb-primary",
		"client_type": "qbittorrent",
		"base_url": "http://qbittorrent.local:8080/",
		"username": "qbadmin",
		"password": "StoredSecretPassword123!",
		"enabled": true,
		"is_default": true,
		"verify_tls": false,
		"default_category": "movies"
	}`
	saveReq := httptest.NewRequest(http.MethodPost, "/api/download-center/clients", bytes.NewBufferString(savePayload))
	saveRec := httptest.NewRecorder()
	r.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save client failed: code=%d body=%s", saveRec.Code, saveRec.Body.String())
	}

	var saveResp struct {
		Client struct {
			ID int64 `json:"id"`
		} `json:"client"`
	}
	if err := json.Unmarshal(saveRec.Body.Bytes(), &saveResp); err != nil || saveResp.Client.ID <= 0 {
		t.Fatalf("unexpected save response: %s", saveRec.Body.String())
	}

	// Test with blank password and equivalent base_url (with trailing slash and mixed case host).
	testPayload, _ := json.Marshal(map[string]any{
		"id":          saveResp.Client.ID,
		"name":        "qb-primary",
		"client_type": "qbittorrent",
		"base_url":    "HTTP://QBITTORRENT.LOCAL:8080/",
		"username":    "qbadmin",
		"password":    "",
		"verify_tls":  false,
	})
	testReq := httptest.NewRequest(http.MethodPost, "/api/download-center/clients/test", bytes.NewReader(testPayload))
	testRec := httptest.NewRecorder()
	r.ServeHTTP(testRec, testReq)
	if testRec.Code != http.StatusOK {
		t.Fatalf("test client failed: code=%d body=%s", testRec.Code, testRec.Body.String())
	}
	if !strings.Contains(testRec.Body.String(), `"ok":true`) {
		t.Fatalf("expected ok:true, got: %s", testRec.Body.String())
	}
	if dl.pingCalls != 1 {
		t.Fatalf("expected 1 ping call, got %d", dl.pingCalls)
	}
	if dl.pingedConfig.Password != "StoredSecretPassword123!" {
		t.Fatalf("expected hydrated stored password, got %q", dl.pingedConfig.Password)
	}

	// Also verify masked placeholder "****" hydrates stored password when URL matches.
	maskedPayload, _ := json.Marshal(map[string]any{
		"id":          saveResp.Client.ID,
		"client_type": "",
		"base_url":    "http://qbittorrent.local:8080",
		"username":    "qbadmin",
		"password":    "********",
	})
	maskedReq := httptest.NewRequest(http.MethodPost, "/api/download-center/clients/test", bytes.NewReader(maskedPayload))
	maskedRec := httptest.NewRecorder()
	r.ServeHTTP(maskedRec, maskedReq)
	if maskedRec.Code != http.StatusOK {
		t.Fatalf("masked test client failed: code=%d body=%s", maskedRec.Code, maskedRec.Body.String())
	}
	if dl.pingedConfig.ClientType != "qbittorrent" {
		t.Fatalf("expected default client_type qbittorrent, got %q", dl.pingedConfig.ClientType)
	}
	if dl.pingedConfig.Password != "StoredSecretPassword123!" {
		t.Fatalf("expected hydrated stored password for masked input, got %q", dl.pingedConfig.Password)
	}
}

func TestHandleTestClientRefusesStoredPasswordWhenURLChanged(t *testing.T) {
	dl := &recordingPingDownloader{}
	_, r := newDownloadClientCompatTestRouter(t, dl, false)

	savePayload := `{
		"name": "qb-primary",
		"client_type": "qbittorrent",
		"base_url": "http://qbittorrent.local:8080",
		"username": "qbadmin",
		"password": "TopSecretCredential999!"
	}`
	saveReq := httptest.NewRequest(http.MethodPost, "/api/download-center/clients", bytes.NewBufferString(savePayload))
	saveRec := httptest.NewRecorder()
	r.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save client failed: code=%d body=%s", saveRec.Code, saveRec.Body.String())
	}
	var saveResp struct {
		Client struct {
			ID int64 `json:"id"`
		} `json:"client"`
	}
	_ = json.Unmarshal(saveRec.Body.Bytes(), &saveResp)

	// Attacker/user changes base_url while keeping ID and blank password.
	changedURLCases := []string{
		"http://attacker.example.com:8080",
		"https://qbittorrent.local:8080",
		"http://qbittorrent.local:9090",
		"http://qbittorrent.local:8080/subpath",
	}
	for _, targetURL := range changedURLCases {
		dl.mu.Lock()
		dl.pingedConfig = DownloadClientConfig{}
		dl.mu.Unlock()

		payload, _ := json.Marshal(map[string]any{
			"id":          saveResp.Client.ID,
			"client_type": "qbittorrent",
			"base_url":    targetURL,
			"username":    "qbadmin",
			"password":    "",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/download-center/clients/test", bytes.NewReader(payload))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("test client for %s failed: code=%d body=%s", targetURL, rec.Code, rec.Body.String())
		}
		if dl.pingedConfig.Password != "" {
			t.Fatalf("SECURITY VIOLATION: stored password was sent to changed URL %s", targetURL)
		}
	}

	// Unsupported client_type must be rejected with 400.
	badTypeReq := httptest.NewRequest(
		http.MethodPost,
		"/api/download-center/clients/test",
		bytes.NewBufferString(`{"client_type":"aria2","base_url":"http://qbittorrent.local:8080"}`),
	)
	badTypeRec := httptest.NewRecorder()
	r.ServeHTTP(badTypeRec, badTypeReq)
	if badTypeRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unsupported client_type, got %d body=%s", badTypeRec.Code, badTypeRec.Body.String())
	}
}

func TestHandleTestClientRefusesStoredPasswordOnEncodedSlashVariant(t *testing.T) {
	dl := &recordingPingDownloader{}
	_, r := newDownloadClientCompatTestRouter(t, dl, false)

	saveClient := func(name, baseURL, secret string) int64 {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"name":        name,
			"client_type": "qbittorrent",
			"base_url":    baseURL,
			"username":    "qbadmin",
			"password":    secret,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/download-center/clients", bytes.NewReader(raw))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("save client %s failed: code=%d body=%s", name, rec.Code, rec.Body.String())
		}
		var resp struct {
			Client struct {
				ID int64 `json:"id"`
			} `json:"client"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Client.ID <= 0 {
			t.Fatalf("unexpected save response for %s: %s", name, rec.Body.String())
		}
		return resp.Client.ID
	}

	decodedID := saveClient("qb-decoded", "http://qbittorrent.local:8080/a/b", "DecodedPathSecret!")
	encodedID := saveClient("qb-encoded", "http://qbittorrent.local:8080/a%2Fb", "EncodedPathSecret!")

	// Encoded slash variants must NOT hydrate password stored for decoded slash path.
	for _, variant := range []string{
		"http://qbittorrent.local:8080/a%2Fb",
		"http://qbittorrent.local:8080/a%2fb",
		"http://qbittorrent.local:8080/a%2Fb/",
	} {
		dl.mu.Lock()
		dl.pingedConfig = DownloadClientConfig{}
		dl.mu.Unlock()

		payload, _ := json.Marshal(map[string]any{
			"id":          decodedID,
			"client_type": "qbittorrent",
			"base_url":    variant,
			"username":    "qbadmin",
			"password":    "",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/download-center/clients/test", bytes.NewReader(payload))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("test client for %s failed: code=%d body=%s", variant, rec.Code, rec.Body.String())
		}
		if dl.pingedConfig.Password != "" {
			t.Fatalf("SECURITY VIOLATION: stored password hydrated for encoded slash variant %s", variant)
		}
	}

	// Decoded slash path must NOT hydrate password stored for encoded slash path.
	dl.mu.Lock()
	dl.pingedConfig = DownloadClientConfig{}
	dl.mu.Unlock()
	revPayload, _ := json.Marshal(map[string]any{
		"id":          encodedID,
		"client_type": "qbittorrent",
		"base_url":    "http://qbittorrent.local:8080/a/b",
		"username":    "qbadmin",
		"password":    "",
	})
	revReq := httptest.NewRequest(http.MethodPost, "/api/download-center/clients/test", bytes.NewReader(revPayload))
	revRec := httptest.NewRecorder()
	r.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("reverse encoded/decoded test failed: code=%d body=%s", revRec.Code, revRec.Body.String())
	}
	if dl.pingedConfig.Password != "" {
		t.Fatalf("SECURITY VIOLATION: stored password hydrated for decoded slash variant")
	}

	// Exact same path (modulo trailing slash) still hydrates stored password.
	dl.mu.Lock()
	dl.pingedConfig = DownloadClientConfig{}
	dl.mu.Unlock()
	okPayload, _ := json.Marshal(map[string]any{
		"id":          decodedID,
		"client_type": "qbittorrent",
		"base_url":    "http://qbittorrent.local:8080/a/b/",
		"username":    "qbadmin",
		"password":    "",
	})
	okReq := httptest.NewRequest(http.MethodPost, "/api/download-center/clients/test", bytes.NewReader(okPayload))
	okRec := httptest.NewRecorder()
	r.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK || dl.pingedConfig.Password != "DecodedPathSecret!" {
		t.Fatalf("expected same path with trailing slash to hydrate password, code=%d pw=%q", okRec.Code, dl.pingedConfig.Password)
	}
}

func TestDownloadClientsNeverExposePlaintextPassword(t *testing.T) {
	_, r := newDownloadClientCompatTestRouter(t, &recordingPingDownloader{}, true)

	secret := "UltraSecretDownloaderPass_42!"
	savePayload, _ := json.Marshal(map[string]any{
		"name":             "tr-box",
		"client_type":      "transmission",
		"base_url":         "http://transmission.local:9091",
		"username":         "truser",
		"password":         secret,
		"enabled":          true,
		"is_default":       false,
		"verify_tls":       true,
		"default_category": "anime",
	})
	saveReq := httptest.NewRequest(http.MethodPost, "/api/download-center/clients", bytes.NewReader(savePayload))
	saveRec := httptest.NewRecorder()
	r.ServeHTTP(saveRec, saveReq)
	if saveRec.Code != http.StatusOK {
		t.Fatalf("save failed: code=%d body=%s", saveRec.Code, saveRec.Body.String())
	}
	saveBody := saveRec.Body.String()
	if strings.Contains(saveBody, secret) {
		t.Fatalf("save response leaked plaintext password: %s", saveBody)
	}
	var saveMap map[string]any
	if err := json.Unmarshal(saveRec.Body.Bytes(), &saveMap); err != nil {
		t.Fatalf("unmarshal save response: %v", err)
	}
	savedClient, _ := saveMap["client"].(map[string]any)
	if _, hasPasswordKey := savedClient["password"]; hasPasswordKey {
		t.Fatalf("save response must not include password key: %s", saveBody)
	}
	if set, _ := savedClient["password_set"].(bool); !set {
		t.Fatalf("expected password_set:true in save response: %s", saveBody)
	}

	// List clients and verify no plaintext password or "password" JSON key.
	listReq := httptest.NewRequest(http.MethodGet, "/api/download-center/clients", nil)
	listRec := httptest.NewRecorder()
	r.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list failed: code=%d body=%s", listRec.Code, listRec.Body.String())
	}
	listBody := listRec.Body.String()
	if strings.Contains(listBody, secret) {
		t.Fatalf("list response leaked plaintext password: %s", listBody)
	}
	var listMap struct {
		Clients []map[string]any `json:"clients"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listMap); err != nil {
		t.Fatalf("unmarshal list response: %v", err)
	}
	if len(listMap.Clients) != 1 {
		t.Fatalf("expected 1 client, got %d", len(listMap.Clients))
	}
	if _, hasPasswordKey := listMap.Clients[0]["password"]; hasPasswordKey {
		t.Fatalf("list response must not include password key: %s", listBody)
	}
	if set, _ := listMap.Clients[0]["password_set"].(bool); !set {
		t.Fatalf("expected password_set:true in list response: %s", listBody)
	}

	// Verify dry_run contract is preserved when forceDryRun is true.
	dryReq := httptest.NewRequest(
		http.MethodPost,
		"/api/download-center/clients/test",
		bytes.NewBufferString(`{"client_type":"transmission","base_url":"http://transmission.local:9091"}`),
	)
	dryRec := httptest.NewRecorder()
	r.ServeHTTP(dryRec, dryReq)
	if dryRec.Code != http.StatusOK || !strings.Contains(dryRec.Body.String(), `"dry_run":true`) {
		t.Fatalf("expected dry_run:true in dry-run mode, got code=%d body=%s", dryRec.Code, dryRec.Body.String())
	}
}
