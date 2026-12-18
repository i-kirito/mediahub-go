package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

type hdhiveTestAccountProvider struct {
	fakeHDHive
	info map[string]any
}

func TestHDHiveSymediaPasswordEncryptedAndPreserved(t *testing.T) {
	const username, password = "fixture-symedia-user", "fixture-login-password+&"
	const settingsPath = "/api/plugins/hdhive/settings"
	ctx := context.Background()
	mgr := openTestDB(t)
	withoutKey := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	rejected := doJSONReq(t, withoutKey.Routes(), http.MethodPost, settingsPath, map[string]any{"symedia_password": password})
	if rejected.Code != http.StatusServiceUnavailable || strings.Contains(rejected.Body.String(), password) {
		t.Fatalf("password save without encryption key returned %d", rejected.Code)
	}
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithSecretKey([]byte("fixture-settings-encryption-key")))
	router := svc.Routes()
	readStored := func() string {
		t.Helper()
		var raw string
		if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT config_json FROM plugin_configs WHERE plugin_id = 'hdhive'`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var config map[string]any
		if err := json.Unmarshal([]byte(raw), &config); err != nil {
			t.Fatal(err)
		}
		ciphertext, _ := config["symedia_password"].(string)
		if strings.Contains(raw, password) || !strings.HasPrefix(ciphertext, encPrefix) || config["symedia_username"] != username {
			t.Fatal("database did not persist the expected username and encrypted password")
		}
		return ciphertext
	}
	saved := doJSONReq(t, router, http.MethodPost, settingsPath, map[string]any{
		"symedia_username": username, "symedia_password": password,
	})
	if saved.Code != http.StatusOK || strings.Contains(saved.Body.String(), password) || strings.Contains(saved.Body.String(), encPrefix) {
		t.Fatalf("password save response returned %d or exposed a secret", saved.Code)
	}
	ciphertext := readStored()
	for _, path := range []string{settingsPath, "/api/plugins/hdhive/config"} {
		get := doJSONReq(t, router, http.MethodGet, path, nil)
		var body struct{ Config map[string]any }
		if err := json.Unmarshal(get.Body.Bytes(), &body); err != nil || get.Code != http.StatusOK ||
			body.Config["has_symedia_password"] != true || body.Config["symedia_password"] != maskSecret(password) ||
			strings.Contains(get.Body.String(), password) || strings.Contains(get.Body.String(), ciphertext) {
			t.Fatalf("password GET response was improperly sanitized at %s", path)
		}
	}
	for _, value := range []string{"", "********", maskSecret(password)} {
		result := doJSONReq(t, router, http.MethodPost, settingsPath, map[string]any{"symedia_password": value})
		if result.Code != http.StatusOK || readStored() != ciphertext {
			t.Fatal("empty or masked submission changed the stored password ciphertext")
		}
	}
	_, _, user, plain, _ := svc.HDHiveSymediaSettings(ctx)
	if user != username || plain != password {
		t.Fatal("Symedia resolver did not return the stored login")
	}
}

func TestHDHiveSymediaAutoCheckinUsesManagedAccount(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithHDHiveSymediaClient(&fakeHDHive{}),
		WithSecretKey([]byte("fixture-settings-encryption-key")))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO hdhive_accounts (id, remote_user_id, access_token, is_primary, checkin_enabled, checkin_mode)
		VALUES (101, 'legacy-account', 'fixture-local-token', 1, 1, 'normal')
	`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ username, target string }{
		{"fixture-symedia-user", "primary"},
		{"", "101"},
	} {
		if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{
			"account_source": "symedia", "symedia_username": tc.username,
			"symedia_password": "fixture-symedia-password", "dry_run": true,
		}, "fixture"); err != nil {
			t.Fatal(err)
		}
		records, err := svc.AutoCheckinHDHive(ctx)
		if err != nil || len(records) != 1 || records[0].AccountID != tc.target {
			t.Fatalf("auto checkin should target %q, got %v, %v", tc.target, records, err)
		}
	}
}

func (c *hdhiveTestAccountProvider) AccountInfo(context.Context) (map[string]any, error) {
	info := make(map[string]any, len(c.info))
	for key, value := range c.info {
		info[key] = value
	}
	return info, nil
}

func TestHDHiveProviderRoutingAndAuthorization(t *testing.T) {
	ctx := context.Background()
	cms := &fakeHDHive{}
	symedia := &hdhiveTestAccountProvider{info: map[string]any{"authorized": false, "nickname": "stale"}}
	direct := &hdhiveTestAccountProvider{info: map[string]any{"authorized": true, "nickname": "native"}}
	svc := NewService(WithHDHiveClient(cms), WithHDHiveSymediaClient(symedia),
		WithSecretKey([]byte("synthetic-encryption-key-test-only")))
	svc.SetHDHiveDirectClient(direct)
	r := chi.NewRouter()
	svc.MountRoutes(r)
	svc.MountResourceSearchRoutes(r)
	save := func(patch map[string]any) PluginConfigView {
		t.Helper()
		view, err := svc.SavePluginConfig(ctx, "hdhive", patch, "test")
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	save(map[string]any{"account_source": "symedia"})
	if svc.HDHiveAuthorized(ctx) {
		t.Fatal("stale Symedia account treated as authorized")
	}
	for _, path := range []string{"/api/plugins/hdhive/status", "/api/plugins/hdhive/dashboard"} {
		rec := doJSONReq(t, r, http.MethodGet, path, nil)
		if !strings.Contains(rec.Body.String(), `"authorized":false`) {
			t.Fatalf("%s disagrees with Symedia authorization: %s", path, rec.Body.String())
		}
	}

	view := save(map[string]any{"account_source": "re0", "direct_api_key": "synthetic-app-fixture-secret",
		"direct_access_token": "synthetic-access-fixture-token", "dry_run": false})
	if view.Config["has_direct_api_key"] != true || view.Config["has_direct_access_token"] != true {
		t.Fatal("native credentials absent from sanitized settings metadata")
	}
	save(map[string]any{"direct_api_key": "", "direct_access_token": ""})
	_, key, token := svc.HDHiveDirectSettings(ctx)
	if key != "synthetic-app-fixture-secret" || token != "synthetic-access-fixture-token" {
		t.Fatal("empty update cleared native credentials")
	}
	if svc.HDHiveSource(ctx) != "direct" || !svc.HDHiveAuthorized(ctx) {
		t.Fatal("native source was not selected")
	}
	if _, err := svc.AutoCheckinHDHive(ctx); err != nil || direct.checkinCalls.Load() != 1 || cms.checkinCalls.Load() != 0 {
		t.Fatalf("native auto checkin wiring: %v", err)
	}
	if _, err := svc.UnlockHDHive(ctx, HDHiveUnlockRequest{Slug: "example"}); err != nil || direct.unlockCalls.Load() != 1 || cms.unlockCalls.Load() != 0 {
		t.Fatalf("native unlock wiring: %v", err)
	}
}
