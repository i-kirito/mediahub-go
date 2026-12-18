package plugins

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

type hdhiveTestAccountProvider struct {
	fakeHDHive
	info map[string]any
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
