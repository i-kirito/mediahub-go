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
	fbz := &fakeHDHive{}
	symedia := &hdhiveTestAccountProvider{info: map[string]any{"authorized": false, "nickname": "stale"}}
	direct := &hdhiveTestAccountProvider{info: map[string]any{"authorized": true, "nickname": "native"}}
	svc := NewService(WithHDHiveClient(fbz), WithHDHiveSymediaClient(symedia),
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

	// Default source is fbz, and legacy "cms" or empty falls back seamlessly to "fbz".
	if got := svc.HDHiveSource(ctx); got != "fbz" {
		t.Fatalf("default HDHiveSource = %q, want fbz", got)
	}
	legacyView := save(map[string]any{"account_source": "cms"})
	if legacyView.Config["account_source"] != "fbz" || svc.HDHiveSource(ctx) != "fbz" {
		t.Fatalf("legacy cms did not normalize to fbz: view=%+v source=%q", legacyView.Config["account_source"], svc.HDHiveSource(ctx))
	}
	if cfgView, err := svc.GetPluginConfig(ctx, "hdhive"); err != nil || cfgView.Config["account_source"] != "fbz" {
		t.Fatalf("GetPluginConfig did not normalize legacy cms to fbz: cfg=%+v err=%v", cfgView.Config["account_source"], err)
	}
	dashRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/dashboard", nil)
	if !strings.Contains(dashRec.Body.String(), `"account_source":"fbz"`) || !strings.Contains(dashRec.Body.String(), `"account_provider":"FBZ 插件"`) {
		t.Fatalf("dashboard did not report FBZ provider: %s", dashRec.Body.String())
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
