package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/resources"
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

func TestHDHiveLegacySymediaFallbackAndStrip(t *testing.T) {
	const settingsPath = "/api/plugins/hdhive/settings"
	ctx := context.Background()
	mgr := openTestDB(t)
	fbz := &hdhiveTestAccountProvider{info: map[string]any{"authorized": true, "nickname": "fbz-owner"}}

	// Run without a secret key to verify legacy symedia keys are ignored rather than failing encryption.
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithHDHiveClient(fbz))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	legacyJSON := `{"account_source":"symedia","symedia_base_url":"http://127.0.0.1:8095","symedia_api_key":"legacy-key","symedia_username":"legacy-user","symedia_password":"legacy-password","symedia_timeout_seconds":15,"dry_run":false}`
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `UPDATE plugin_configs SET config_json = ? WHERE plugin_id = 'hdhive'`, legacyJSON); err != nil {
		t.Fatal(err)
	}

	if got := svc.HDHiveSource(ctx); got != "fbz" {
		t.Fatalf("legacy symedia HDHiveSource = %q, want fbz", got)
	}
	if !svc.HDHiveAuthorized(ctx) {
		t.Fatal("legacy symedia row should fall back to authorized FBZ client")
	}

	router := chi.NewRouter()
	svc.MountRoutes(router)
	svc.MountResourceSearchRoutes(router)
	assertNoSymediaKeys := func(label string, cfg map[string]any) {
		t.Helper()
		if cfg["account_source"] != "fbz" {
			t.Fatalf("%s: account_source = %v, want fbz", label, cfg["account_source"])
		}
		for k := range cfg {
			if strings.Contains(strings.ToLower(k), "symedia") {
				t.Fatalf("%s leaked legacy key %q: %+v", label, k, cfg)
			}
		}
	}

	// Read paths must normalize account_source -> fbz and strip all legacy symedia keys.
	for _, path := range []string{settingsPath, "/api/plugins/hdhive/config", "/api/plugins/hdhive/status"} {
		rec := doJSONReq(t, router, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s returned %d: %s", path, rec.Code, rec.Body.String())
		}
		var body struct {
			AccountSource string         `json:"account_source"`
			Config        map[string]any `json:"config"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if path == "/api/plugins/hdhive/status" && body.AccountSource != "fbz" {
			t.Fatalf("status account_source = %q, want fbz", body.AccountSource)
		}
		assertNoSymediaKeys("GET "+path, body.Config)
	}
	dashRec := doJSONReq(t, router, http.MethodGet, "/api/plugins/hdhive/dashboard", nil)
	if dashRec.Code != http.StatusOK {
		t.Fatalf("GET dashboard returned %d: %s", dashRec.Code, dashRec.Body.String())
	}
	var dashBody struct {
		Data struct {
			AccountSource   string         `json:"account_source"`
			AccountProvider string         `json:"account_provider"`
			Settings        map[string]any `json:"settings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(dashRec.Body.Bytes(), &dashBody); err != nil {
		t.Fatal(err)
	}
	if dashBody.Data.AccountSource != "fbz" || dashBody.Data.AccountProvider != "FBZ 插件" {
		t.Fatalf("dashboard source=%q provider=%q, want fbz / FBZ 插件", dashBody.Data.AccountSource, dashBody.Data.AccountProvider)
	}
	assertNoSymediaKeys("GET dashboard.settings", dashBody.Data.Settings)

	// Saving with legacy account_source="symedia" and legacy symedia_* keys must succeed (HTTP 200),
	// normalize to fbz, omit all symedia_* keys from response, and strip them from SQLite.
	saveRec := doJSONReq(t, router, http.MethodPost, settingsPath, map[string]any{
		"account_source":          "symedia",
		"symedia_base_url":        "http://127.0.0.1:8095",
		"symedia_api_key":         "legacy-key-2",
		"symedia_username":        "legacy-user-2",
		"symedia_password":        "legacy-password-2",
		"symedia_timeout_seconds": 20,
		"unlock_points_limit":     15,
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("POST settings with legacy symedia payload returned %d: %s", saveRec.Code, saveRec.Body.String())
	}
	var saveBody struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(saveRec.Body.Bytes(), &saveBody); err != nil {
		t.Fatal(err)
	}
	assertNoSymediaKeys("POST settings", saveBody.Config)
	if saveBody.Config["unlock_points_limit"] != float64(15) {
		t.Fatalf("unlock_points_limit not updated: %+v", saveBody.Config)
	}

	var storedRaw string
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT config_json FROM plugin_configs WHERE plugin_id = 'hdhive'`).Scan(&storedRaw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(storedRaw), "symedia") {
		t.Fatalf("persisted plugin_configs still contains symedia keys/values: %s", storedRaw)
	}
	var storedMap map[string]any
	if err := json.Unmarshal([]byte(storedRaw), &storedMap); err != nil {
		t.Fatal(err)
	}
	if storedMap["account_source"] != "fbz" {
		t.Fatalf("persisted account_source = %v, want fbz", storedMap["account_source"])
	}
}

func TestHDHiveProviderRoutingAndAuthorization(t *testing.T) {
	ctx := context.Background()
	fbz := &fakeHDHive{}
	direct := &hdhiveTestAccountProvider{info: map[string]any{"authorized": true, "nickname": "native"}}
	svc := NewService(WithHDHiveClient(fbz),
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

	// Default source is fbz, and legacy "cms" or "symedia" falls back seamlessly to "fbz".
	if got := svc.HDHiveSource(ctx); got != "fbz" {
		t.Fatalf("default HDHiveSource = %q, want fbz", got)
	}
	for _, legacySource := range []string{"cms", "symedia"} {
		legacyView := save(map[string]any{"account_source": legacySource})
		if legacyView.Config["account_source"] != "fbz" || svc.HDHiveSource(ctx) != "fbz" {
			t.Fatalf("legacy %q did not normalize to fbz: view=%+v source=%q", legacySource, legacyView.Config["account_source"], svc.HDHiveSource(ctx))
		}
		if cfgView, err := svc.GetPluginConfig(ctx, "hdhive"); err != nil || cfgView.Config["account_source"] != "fbz" {
			t.Fatalf("GetPluginConfig did not normalize legacy %q to fbz: cfg=%+v err=%v", legacySource, cfgView.Config["account_source"], err)
		}
	}
	dashRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/dashboard", nil)
	if !strings.Contains(dashRec.Body.String(), `"account_source":"fbz"`) || !strings.Contains(dashRec.Body.String(), `"account_provider":"FBZ 插件"`) {
		t.Fatalf("dashboard did not report FBZ provider: %s", dashRec.Body.String())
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
	if _, err := svc.AutoCheckinHDHive(ctx); err != nil || direct.checkinCalls.Load() != 1 || fbz.checkinCalls.Load() != 0 {
		t.Fatalf("native auto checkin wiring: %v", err)
	}
	if _, err := svc.UnlockHDHive(ctx, HDHiveUnlockRequest{Slug: "example"}); err != nil || direct.unlockCalls.Load() != 1 || fbz.unlockCalls.Load() != 0 {
		t.Fatalf("native unlock wiring: %v", err)
	}
}

type stubFBZFulfillerHDHive struct {
	fakeHDHive
	lastReq   HDHiveFBZFulfillRequest
	outcome   *HDHiveFBZFulfillOutcome
	fulfillErr error
	calls     int
}

func (f *stubFBZFulfillerHDHive) FulfillHDHive(_ context.Context, req HDHiveFBZFulfillRequest) (*HDHiveFBZFulfillOutcome, error) {
	f.calls++
	f.lastReq = req
	if f.fulfillErr != nil {
		return nil, f.fulfillErr
	}
	if f.outcome != nil {
		return f.outcome, nil
	}
	return &HDHiveFBZFulfillOutcome{
		Success:      true,
		Summary:      "已通过 FBZ 入库",
		JobID:        "fbz-job-1",
		DeliveryMode: "transfer_full",
		LibraryID:    "lib-movies",
		LibraryName:  "电影",
		PointsCost:   3,
	}, nil
}

func TestHDHiveFBZAutoCheckinAndTransferRoute(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	fulfiller := &stubFBZFulfillerHDHive{}
	var notifiedSource string
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithHDHiveClient(fulfiller),
		WithSecretKey([]byte("fixture-settings-encryption-key")),
	)
	svc.SetHDHiveIngestSuccessObserver(func(src string) { notifiedSource = src })
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	// Seed a stale local hdhive_accounts row; FBZ mode must ignore it and target "primary".
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		INSERT INTO hdhive_accounts (id, remote_user_id, access_token, is_primary, checkin_enabled, checkin_mode)
		VALUES (202, 'stale-local', 'stale-token', 1, 1, 'normal')
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SavePluginConfig(ctx, "hdhive", map[string]any{"account_source": "fbz", "dry_run": false}, "test"); err != nil {
		t.Fatal(err)
	}
	recs, err := svc.AutoCheckinHDHive(ctx)
	if err != nil || len(recs) != 1 || recs[0].AccountID != "primary" || fulfiller.checkinCalls.Load() != 1 {
		t.Fatalf("FBZ AutoCheckinHDHive should skip local rows and target primary: recs=%+v err=%v calls=%d", recs, err, fulfiller.checkinCalls.Load())
	}

	// POST /api/plugins/hdhive/transfer works via FBZ fulfiller WITHOUT local cloud115/quark configured.
	r := svc.Routes()
	dry := true
	dryRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/transfer", map[string]any{
		"slug":             "fbz-slug-1",
		"title":            "Matrix",
		"media_type":       "movie",
		"tmdb_id":          "603",
		"pan_type":         "115",
		"expected_points":  3,
		"dry_run":          dry,
		"require_transfer": true,
	})
	if dryRec.Code != http.StatusOK || fulfiller.calls != 0 || !strings.Contains(dryRec.Body.String(), `"dry_run":true`) {
		t.Fatalf("FBZ transfer dry_run failed: code=%d calls=%d body=%s", dryRec.Code, fulfiller.calls, dryRec.Body.String())
	}

	live := false
	liveRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/transfer", map[string]any{
		"slug":             "fbz-slug-1",
		"title":            "Matrix",
		"media_type":       "movie",
		"tmdb_id":          603,
		"pan_type":         "115",
		"expected_points":  3,
		"dry_run":          live,
		"require_transfer": true,
	})
	if liveRec.Code != http.StatusOK || fulfiller.calls != 1 {
		t.Fatalf("FBZ transfer live failed: code=%d calls=%d body=%s", liveRec.Code, fulfiller.calls, liveRec.Body.String())
	}
	if fulfiller.lastReq.Slug != "fbz-slug-1" || fulfiller.lastReq.TMDBID != 603 || fulfiller.lastReq.MediaType != "movie" ||
		fulfiller.lastReq.PanType != "115" || fulfiller.lastReq.ExpectedPoints == nil || *fulfiller.lastReq.ExpectedPoints != 3 {
		t.Fatalf("unexpected fulfill req: %+v", fulfiller.lastReq)
	}
	if notifiedSource != "fbz_hdhive" {
		t.Fatalf("expected onHDHiveIngestSuccess('fbz_hdhive'), got %q", notifiedSource)
	}
	if !strings.Contains(liveRec.Body.String(), `"backend":"fbz"`) || !strings.Contains(liveRec.Body.String(), `"job_id":"fbz-job-1"`) {
		t.Fatalf("unexpected transfer response: %s", liveRec.Body.String())
	}

	// Insufficient points in handleHDHiveTransfer FBZ branch triggers cooldown.
	fulfiller.fulfillErr = resources.ErrHDHiveInsufficientPoints
	errRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/transfer", map[string]any{
		"slug":             "fbz-slug-insufficient",
		"title":            "Matrix Paid",
		"media_type":       "movie",
		"tmdb_id":          603,
		"pan_type":         "115",
		"expected_points":  50,
		"dry_run":          live,
		"require_transfer": true,
	})
	if errRec.Code == http.StatusOK {
		t.Fatalf("expected error status on insufficient points, got 200: %s", errRec.Body.String())
	}
	if svc.HDHiveInsufficientPointsCooldownUntil().IsZero() {
		t.Fatal("expected handleHDHiveTransfer FBZ insufficient points to activate cooldown")
	}
}
