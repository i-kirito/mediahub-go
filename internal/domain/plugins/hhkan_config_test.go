package plugins

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/hhkan"
)

const hhkanFixtureMagnet = "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"

func configureHHKanGapTest(t *testing.T, svc *Service, hhkan, cloud map[string]any) {
	t.Helper()
	ctx := context.Background()
	if _, err := svc.EnablePlugin(ctx, "cloud115"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SavePluginConfig(ctx, "cloud115", cloud, "test"); err != nil {
		t.Fatal(err)
	}
	// Seed legacy plugin_state / plugin_configs directly for fallback-path tests (hhkan is no longer in builtinRegistry).
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if svc.store.writer != nil {
		if _, err := svc.store.writer.ExecContext(ctx, `
			INSERT OR REPLACE INTO plugin_state (plugin_id, enabled, config, retired, updated_at)
			VALUES ('hhkan', 1, '{}', 0, '2026-01-01 00:00:00')
		`); err != nil {
			t.Fatal(err)
		}
	} else {
		if _, err := svc.store.setPluginEnabled(ctx, "hhkan", true); err != nil {
			t.Fatal(err)
		}
	}
	merged := defaultPluginConfig("hhkan")
	for k, v := range hhkan {
		merged[k] = v
	}
	if _, err := svc.store.saveRawConfig(ctx, "hhkan", merged, "test"); err != nil {
		t.Fatal(err)
	}
}

func TestHHKanGapSearchRespectsPanelNumberStrings(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		probe, limit, wantLimit string
		wantProbes              int32
	}{
		{"2", "20", "20", 2},
		{"0", "0", "1", 1},
		{"-1", "-1", "1", 1},
		{"99", "99", "50", 8},
	} {
		t.Run(tc.probe, func(t *testing.T) {
			var probes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/search":
					if got := r.URL.Query().Get("limit"); got != tc.wantLimit {
						t.Errorf("search limit = %s, want %s", got, tc.wantLimit)
					}
					cards := make([]HHKanSearchItem, 10)
					for i := range cards {
						cards[i] = HHKanSearchItem{VodID: fmt.Sprint(i + 1), Title: "剧名", Type: "剧集", Year: "2020"}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"items": cards})
				case "/bt":
					probes.Add(1)
					_, _ = w.Write([]byte(`{"has_bt":false}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			mgr := openTestDB(t)
			svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithCloud115Client(&fakeOfflineCloud115{}))
			t.Cleanup(svc.CloseAiying)
			configureHHKanGapTest(t, svc, map[string]any{
				"base_url": server.URL, "probe_max": tc.probe, "default_limit": tc.limit, "allow_whole_season": "1",
				"offline_dry_run": "0", "timeout_seconds": "150",
			}, map[string]any{"dry_run": false, "target_cid": "123"})
			search, err := svc.HHKanGapSource(ctx)
			if err != nil || search == nil {
				t.Fatalf("HHKan source unavailable: %v", err)
			}
			catalog, err := search(ctx, resources.HHKanGapQuery{Title: "剧名", Year: 2020, Season: 1})
			if err != nil || catalog.ProbeMax != int(tc.wantProbes) || probes.Load() != tc.wantProbes || !catalog.AllowPack {
				t.Fatalf("catalog=%+v probes=%d err=%v", catalog, probes.Load(), err)
			}
			if got := hhkanTimeout(svc.hhkanConfig(ctx)).Seconds(); got != 150 {
				t.Fatalf("timeout=%v", got)
			}
		})
	}
}

func TestHHKanConfigValueTypes(t *testing.T) {
	for _, value := range []any{2, int64(2), float64(2), json.Number("2"), "2"} {
		if n, ok := hhkanConfigInteger(value); !ok || n != 2 {
			t.Errorf("integer rejected for %T(%v)", value, value)
		}
	}
	for _, value := range []any{false, 0, int64(0), float64(0), json.Number("0"), "0", "false"} {
		if hhkanOfflineDryRun(map[string]any{"offline_dry_run": value}) || hhkanConfigBool(value, true) {
			t.Errorf("false flag rejected for %T(%v)", value, value)
		}
	}
	for _, value := range []any{true, 1, int64(1), float64(1), json.Number("1"), "1", "true"} {
		if !hhkanOfflineDryRun(map[string]any{"offline_dry_run": value}) || !hhkanConfigBool(value, false) {
			t.Errorf("true flag rejected for %T(%v)", value, value)
		}
	}
	if !hhkanOfflineDryRun(map[string]any{"offline_dry_run": nil}) {
		t.Errorf("explicit nil offline_dry_run must fail closed")
	}
	if hhkanOfflineDryRun(map[string]any{}) {
		t.Errorf("missing offline_dry_run key should default to false")
	}
}

func TestHHKanOfflineDryRunFailsClosed(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                 string
		value                any
		corrupt, unavailable bool
	}{
		{name: "true string", value: "true"}, {name: "one string", value: "1"}, {name: "one number", value: 1},
		{name: "unknown value", value: "yes"}, {name: "corrupt row", corrupt: true}, {name: "db read error", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drive := &fakeOfflineCloud115{}
			mgr := openTestDB(t)
			svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithCloud115Client(drive))
			t.Cleanup(svc.CloseAiying)
			configureHHKanGapTest(t, svc, map[string]any{"offline_dry_run": tc.value, "offline_target_cid": "987"}, map[string]any{"dry_run": false})
			if tc.corrupt {
				if _, err := mgr.MediaHub.Writer.ExecContext(ctx, "UPDATE plugin_configs SET config_json='{' WHERE plugin_id='hhkan'"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.unavailable {
				if _, err := mgr.MediaHub.Writer.ExecContext(ctx, "DROP TABLE plugin_configs"); err != nil {
					t.Fatal(err)
				}
			}
			if search, err := svc.HHKanGapSource(ctx); search != nil || err != nil {
				t.Fatalf("dry run activated search, err=%v", err)
			}
			res, err := svc.TransferHHKanGap(ctx, hhkanFixtureMagnet)
			if err != nil || res["dry_run"] != true || drive.lastURL != "" {
				t.Fatalf("unsafe automatic result %+v err=%v, submitted=%t", res, err, drive.lastURL != "")
			}
			router := chi.NewRouter()
			svc.MountResourceSearchRoutes(router)
			rec := doJSONReq(t, router, http.MethodPost, "/api/plugins/hhkan/offline", map[string]any{
				"magnet": hhkanFixtureMagnet, "target_cid": "987", "dry_run": false,
			})
			if rec.Code != http.StatusOK || drive.lastURL != "" {
				t.Fatalf("unsafe panel result %d, submitted=%t", rec.Code, drive.lastURL != "")
			}
			var receipt map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil || receipt["dry_run"] != true || receipt["submitted"] != false {
				t.Fatalf("wrong panel receipt %+v err=%v", receipt, err)
			}
			if tc.corrupt {
				repaired := defaultPluginConfig("hhkan")
				repaired["offline_dry_run"] = false
				if _, err := svc.store.saveRawConfig(ctx, "hhkan", repaired, "test"); err != nil {
					t.Fatalf("could not repair config: %v", err)
				}
				if hhkanOfflineDryRun(svc.hhkanConfig(ctx)) {
					t.Fatal("repaired config did not take effect")
				}
			}
		})
	}
}

type unavailableHHKanCloud struct{ fakeOfflineCloud115 }

func (*unavailableHHKanCloud) Configured() bool { return false }

func TestHHKanGapSourceRequiresUsableCloud115(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name                      string
		drive                     Cloud115Client
		disabled                  bool
		target, folders, override string
		wantSource                bool
	}{
		{name: "nil drive", override: "987"},
		{name: "unconfigured drive", drive: &unavailableHHKanCloud{}, override: "987"},
		{name: "disabled plugin", drive: &fakeOfflineCloud115{}, disabled: true, override: "987"},
		{name: "root only", drive: &fakeOfflineCloud115{}, target: "0", override: "0"},
		{name: "ambiguous target", drive: &fakeOfflineCloud115{}, folders: "one:1,two:2"},
		{name: "valid override", drive: &fakeOfflineCloud115{}, override: "987", folders: "one:1,two:2", wantSource: true},
		{name: "valid global folder", drive: &fakeOfflineCloud115{}, folders: "one:123", override: "0", wantSource: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewService(WithCloud115Client(tc.drive))
			t.Cleanup(svc.CloseAiying)
			configureHHKanGapTest(t, svc, map[string]any{"offline_target_cid": tc.override}, map[string]any{
				"dry_run": false, "target_cid": tc.target, "folders": tc.folders,
			})
			if tc.disabled {
				if _, err := svc.DisablePlugin(ctx, "cloud115"); err != nil {
					t.Fatal(err)
				}
			}
			source, err := svc.HHKanGapSource(ctx)
			if err != nil || (source != nil) != tc.wantSource {
				t.Fatalf("source available=%v err=%v, want available=%v", source != nil, err, tc.wantSource)
			}
		})
	}
}

func TestHHKanConfigProviderOverridesLegacyState(t *testing.T) {
	ctx := context.Background()
	svc := NewService(WithCloud115Client(&fakeOfflineCloud115{}))
	t.Cleanup(svc.CloseAiying)

	// Without provider and without legacy state, hhkan is disabled.
	if ok, err := svc.HHKanEnabled(ctx); ok || err != ErrPluginDisabled {
		t.Fatalf("expected ErrPluginDisabled without config, got (%v, %v)", ok, err)
	}

	// Inject resourcehub-backed runtime config.
	var enabled atomic.Bool
	enabled.Store(true)
	var dryRun atomic.Bool
	dryRun.Store(true)
	svc.SetHHKanConfigProvider(func(context.Context) (HHKanRuntimeConfig, error) {
		return HHKanRuntimeConfig{
			Enabled:          enabled.Load(),
			BaseURL:          "",
			Token:            "tok-from-rh",
			DefaultLimit:     15,
			ProbeMax:         4,
			TimeoutSeconds:   45,
			OfflineTargetCID: "777",
			OfflineDryRun:    dryRun.Load(),
			AllowWholeSeason: true,
		}, nil
	})

	if ok, err := svc.HHKanEnabled(ctx); err != nil || !ok {
		t.Fatalf("expected hhkan enabled from provider, got (%v, %v)", ok, err)
	}
	if !svc.IsAutomaticSourceOfflineDryRun(ctx, resources.HHKan) {
		t.Fatal("expected offline_dry_run=true from provider")
	}
	st := svc.HHKanStatus(ctx)
	if st["enabled"] != true || st["mode"] != "builtin" || st["offline_target_cid"] != "777" || st["offline_dry_run"] != true {
		t.Fatalf("unexpected HHKanStatus: %+v", st)
	}

	// Flip dryRun=false & enabled=false dynamically via provider.
	dryRun.Store(false)
	if svc.IsAutomaticSourceOfflineDryRun(ctx, resources.HHKan) {
		t.Fatal("expected offline_dry_run=false after provider update")
	}
	enabled.Store(false)
	if ok, err := svc.HHKanEnabled(ctx); ok || err != ErrPluginDisabled {
		t.Fatalf("expected ErrPluginDisabled when provider disables hhkan, got (%v, %v)", ok, err)
	}
}

func TestHHKanProviderErrorAndTOCTOUNoNilPanic(t *testing.T) {
	ctx := context.Background()
	errProvider := errors.New("provider transient db error")

	svc := NewService()
	t.Cleanup(svc.CloseAiying)

	var calls atomic.Int32
	svc.SetHHKanConfigProvider(func(context.Context) (HHKanRuntimeConfig, error) {
		calls.Add(1)
		return HHKanRuntimeConfig{}, errProvider
	})

	if _, err := svc.HHKanSearch(ctx, "沙丘", 10); !errors.Is(err, errProvider) {
		t.Fatalf("HHKanSearch err = %v, want %v", err, errProvider)
	}
	if _, err := svc.HHKanBTByVod(ctx, "v1"); !errors.Is(err, errProvider) {
		t.Fatalf("HHKanBTByVod err = %v, want %v", err, errProvider)
	}
	if _, err := svc.HHKanMagnetByID(ctx, "m1"); !errors.Is(err, errProvider) {
		t.Fatalf("HHKanMagnetByID err = %v, want %v", err, errProvider)
	}
	if _, err := svc.HHKanBT(ctx, 0); !errors.Is(err, errProvider) {
		t.Fatalf("HHKanBT err = %v, want %v", err, errProvider)
	}
	if _, err := svc.HHKanMagnet(ctx, 0, 0); !errors.Is(err, errProvider) {
		t.Fatalf("HHKanMagnet err = %v, want %v", err, errProvider)
	}
	if got := calls.Load(); got != 5 {
		t.Fatalf("expected 1 provider read per call (5 total), got %d", got)
	}

	// Simulate TOCTOU: provider succeeds on first read, fails on second read.
	// Because each method performs a single config read, the first call succeeds without panicking
	// and the second call cleanly returns the error without nil dereference.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/search":
			_, _ = w.Write([]byte(`{"items":[{"i":0,"vodId":"v1","title":"沙丘"}]}`))
		case "/bt":
			_, _ = w.Write([]byte(`{"title":"沙丘","has_bt":true,"count":1,"bt_items":[{"j":0,"magnetId":"m1","name":"Dune.mkv"}]}`))
		case "/magnet":
			_, _ = w.Write([]byte(`{"name":"Dune.mkv","magnet":"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"HHKanSearch", func() error { _, err := svc.HHKanSearch(ctx, "沙丘", 5); return err }},
		{"HHKanBTByVod", func() error { _, err := svc.HHKanBTByVod(ctx, "v1"); return err }},
		{"HHKanMagnetByID", func() error { _, err := svc.HHKanMagnetByID(ctx, "m1"); return err }},
		{"HHKanBT", func() error { _, err := svc.HHKanBT(ctx, 0); return err }},
		{"HHKanMagnet", func() error { _, err := svc.HHKanMagnet(ctx, 0, 0); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var n atomic.Int32
			svc.SetHHKanConfigProvider(func(context.Context) (HHKanRuntimeConfig, error) {
				if n.Add(1) == 1 {
					return HHKanRuntimeConfig{Enabled: true, BaseURL: srv.URL, TimeoutSeconds: 10}, nil
				}
				return HHKanRuntimeConfig{}, errProvider
			})
			if err := tc.call(); err != nil {
				t.Fatalf("first call failed (expected single provider read): %v", err)
			}
			if got := n.Load(); got != 1 {
				t.Fatalf("first call read provider %d times, want 1", got)
			}
			if err := tc.call(); !errors.Is(err, errProvider) {
				t.Fatalf("second call err = %v, want %v", err, errProvider)
			}
		})
	}
}

func encryptHHKanTestPayload(t *testing.T, payload map[string]any) []byte {
	t.Helper()
	const aesKey = "ayt5wy5afwmwrpb19k9s3psx3dymyd0n"
	iv := []byte("0123456789abcdef")
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	block, err := aes.NewCipher([]byte(aesKey))
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	pad := aes.BlockSize - (len(raw) % aes.BlockSize)
	padded := append(append([]byte(nil), raw...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return append(append([]byte(nil), iv...), ct...)
}

func TestHHKanMagnetByIDSurfacesDailyQuotaToastAndSharedCache(t *testing.T) {
	ctx := context.Background()
	var detailCalls atomic.Int32
	var mode atomic.Int32 // 0=quota toast, 1=non-quota toast

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/vod/magnet/detail" {
			http.NotFound(w, r)
			return
		}
		detailCalls.Add(1)
		payload := map[string]any{
			"type":    "toast",
			"message": "今天查阅已超上限，请明天再访问。",
		}
		if mode.Load() == 1 {
			payload = map[string]any{
				"type":    "toast",
				"message": "该条目暂时维护中",
			}
		}
		w.Header().Set("encrypted", "1")
		_, _ = w.Write(encryptHHKanTestPayload(t, payload))
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)

	svc := NewService()
	t.Cleanup(svc.CloseAiying)
	svc.hhkanNative.SetUpstreamForTest([]string{host, host}, port)
	svc.SetHHKanConfigProvider(func(context.Context) (HHKanRuntimeConfig, error) {
		return HHKanRuntimeConfig{Enabled: true, BaseURL: "", TimeoutSeconds: 10}, nil
	})
	svc.SetHHKanMagnetCache(
		func(_ context.Context, magnetID string) (hhkan.MagnetResult, bool) {
			if magnetID == "cached-mid" {
				return hhkan.MagnetResult{
					MagnetID: "cached-mid",
					Name:     "Cached.Movie.2024.mkv",
					Size:     "10 GB",
					Magnet:   hhkanFixtureMagnet,
				}, true
			}
			return hhkan.MagnetResult{}, false
		},
		nil,
	)

	// 1) Shared persistent cache returns magnet with 0 upstream calls.
	cachedRes, err := svc.HHKanMagnetByID(ctx, "cached-mid")
	if err != nil || cachedRes["magnet"] != hhkanFixtureMagnet || detailCalls.Load() != 0 {
		t.Fatalf("expected shared persistent cache hit with 0 upstream calls: res=%+v err=%v calls=%d", cachedRes, err, detailCalls.Load())
	}

	// 2) Non-quota toast surfaces real Chinese message without misreporting missing magnet.
	mode.Store(1)
	_, err = svc.HHKanMagnetByID(ctx, "nonquota-mid")
	if err == nil {
		t.Fatal("expected non-quota toast error")
	}
	if !strings.Contains(err.Error(), "好好看：该条目暂时维护中") || strings.Contains(err.Error(), "该资源未包含可用的磁力或离线链接") {
		t.Fatalf("non-quota toast error was misreported: %v", err)
	}
	if errors.Is(err, resources.QuotaExhausted) || detailCalls.Load() != 1 {
		t.Fatalf("non-quota toast should not be QuotaExhausted and must not retry host2: err=%v calls=%d", err, detailCalls.Load())
	}

	// 3) Daily quota toast returns resources.QuotaExhausted + ErrDailyQuotaExceeded + real Chinese message.
	mode.Store(0)
	_, err = svc.HHKanMagnetByID(ctx, "4jo8pylg76")
	if err == nil {
		t.Fatal("expected daily quota error")
	}
	if !errors.Is(err, resources.QuotaExhausted) || resources.Reason(err) != resources.QuotaExhausted {
		t.Fatalf("expected resources.QuotaExhausted, got err=%v reason=%q", err, resources.Reason(err))
	}
	if !errors.Is(err, hhkan.ErrDailyQuotaExceeded) {
		t.Fatalf("expected hhkan.ErrDailyQuotaExceeded, got %v", err)
	}
	if !strings.Contains(err.Error(), "好好看：今天查阅已超上限，请明天再访问。") {
		t.Fatalf("expected real Chinese toast message, got %q", err.Error())
	}
	if strings.Contains(err.Error(), "该资源未包含可用的磁力或离线链接") {
		t.Fatalf("must NOT overwrite quota toast with missing-magnet message: %q", err.Error())
	}
	if detailCalls.Load() != 2 {
		t.Fatalf("quota toast must not retry second host, calls=%d", detailCalls.Load())
	}

	// 4) Subsequent request is blocked by midnight circuit breaker with 0 upstream calls.
	_, err2 := svc.HHKanMagnetByID(ctx, "another-uncached-mid")
	if !errors.Is(err2, resources.QuotaExhausted) || !errors.Is(err2, hhkan.ErrDailyQuotaExceeded) || detailCalls.Load() != 2 {
		t.Fatalf("expected circuit-broken quota error with 0 new calls: err=%v calls=%d", err2, detailCalls.Load())
	}
}

func TestHHKanMagnetSidecarModeShortCircuitsOnQuotaBlock(t *testing.T) {
	ctx := context.Background()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/magnet" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"toast","message":"今天查阅已超上限，请明天再访问。"}`))
	}))
	defer srv.Close()

	svc := NewService()
	t.Cleanup(svc.CloseAiying)
	svc.SetHHKanConfigProvider(func(context.Context) (HHKanRuntimeConfig, error) {
		return HHKanRuntimeConfig{
			Enabled:        true,
			BaseURL:        srv.URL,
			TimeoutSeconds: 10,
		}, nil
	})

	// First sidecar call hits upstream once and activates the midnight circuit breaker.
	_, err1 := svc.HHKanMagnet(ctx, 0, 0)
	if !errors.Is(err1, resources.QuotaExhausted) || !errors.Is(err1, hhkan.ErrDailyQuotaExceeded) {
		t.Fatalf("first sidecar HHKanMagnet expected QuotaExhausted, got %v", err1)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 sidecar call, got %d", calls.Load())
	}

	// Second sidecar call MUST short-circuit before hitting sidecar again (0 new calls).
	_, err2 := svc.HHKanMagnet(ctx, 0, 1)
	if !errors.Is(err2, resources.QuotaExhausted) || !errors.Is(err2, hhkan.ErrDailyQuotaExceeded) {
		t.Fatalf("second sidecar HHKanMagnet expected circuit-broken QuotaExhausted, got %v", err2)
	}
	if calls.Load() != 1 {
		t.Fatalf("sidecar HHKanMagnet must short-circuit on active quota block, calls=%d", calls.Load())
	}
}
