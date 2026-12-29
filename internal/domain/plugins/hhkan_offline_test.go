package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
)

type fakeOfflineCloud115 struct {
	stubCategoryCloud115
	lastURL       string
	lastTargetCID string
}

func (f *fakeOfflineCloud115) CreateOfflineTask(_ context.Context, offlineURL, targetCID string) (map[string]any, error) {
	f.lastURL = offlineURL
	f.lastTargetCID = targetCID
	return map[string]any{"ok": true, "target_cid": targetCID}, nil
}

func TestHHKanBuiltinAndGlobal115OfflineReuse(t *testing.T) {
	ctx := context.Background()
	fake115 := &fakeOfflineCloud115{
		stubCategoryCloud115: stubCategoryCloud115{
			folders: map[string][]Cloud115Folder{
				"1000000000000000001": {},
			},
		},
	}
	svc := NewService(WithCloud115Client(fake115))
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	// Configure global cloud115 (live mode + global target_cid).
	if _, err := svc.SavePluginConfig(ctx, "cloud115", map[string]any{
		"dry_run":    false,
		"target_cid": "1000000000000000001",
		"folders":    "转存:1000000000000000001",
	}, "test"); err != nil {
		t.Fatalf("SavePluginConfig cloud115: %v", err)
	}
	// Configure hhkan via injected resourcehub runtime provider with legacy 127.0.0.1:8899 and empty offline_target_cid.
	svc.SetHHKanConfigProvider(func(context.Context) (HHKanRuntimeConfig, error) {
		return HHKanRuntimeConfig{
			Enabled:          true,
			BaseURL:          "http://127.0.0.1:8899",
			DefaultLimit:     20,
			ProbeMax:         5,
			TimeoutSeconds:   30,
			OfflineTargetCID: "",
			OfflineDryRun:    false,
		}, nil
	})

	ok, err := svc.HHKanEnabled(ctx)
	if err != nil || !ok {
		t.Fatalf("HHKanEnabled = (%v, %v), want (true, nil)", ok, err)
	}
	if got := svc.hhkanSidecar(ctx).Mode(); got != "builtin" {
		t.Fatalf("hhkan sidecar mode = %q, want builtin", got)
	}

	// Submit offline via HTTP handler without passing target_cid or dry_run:
	// must reuse global cloud115 target_cid, dry_run=false, and create movie + tmdb folder.
	r := chi.NewRouter()
	svc.MountResourceSearchRoutes(r)
	rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/hhkan/offline", map[string]any{
		"magnet":     "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567",
		"media_type": "movie",
		"tmdb_id":    20453,
		"title":      "三傻大闹宝莱坞",
		"year":       "2009",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/plugins/hhkan/offline status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode resp: %v", err)
	}
	if resp["dry_run"] != false || resp["submitted"] != true {
		t.Fatalf("expected live submission, got %+v", resp)
	}
	if fake115.lastURL != "magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("unexpected offline URL: %q", fake115.lastURL)
	}
	if fake115.lastTargetCID == "" || fake115.lastTargetCID == "1000000000000000001" {
		t.Fatalf("expected movie + tmdb child folder cid under global target, got %q", fake115.lastTargetCID)
	}
	if fake115.createCalls.Load() != 2 {
		t.Fatalf("expected 2 folder creations (电影 + TMDB anchor), got %d", fake115.createCalls.Load())
	}
}
