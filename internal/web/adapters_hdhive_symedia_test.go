package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/community"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/plugins"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func TestSymediaOpenAPIKeyDoesNotFollowRedirects(t *testing.T) {
	var received atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		if r.Header.Get("X-API-Key") != "" {
			t.Error("redirect destination received X-API-Key")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	redirectURL := strings.Replace(target.URL, "127.0.0.1", "localhost", 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/open/system/health" {
			t.Errorf("unexpected upstream request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("X-API-Key") != "redirect-test-key" {
			t.Error("Open API request is missing its credential")
		}
		http.Redirect(w, r, redirectURL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
		return SymediaHDHiveConfig{BaseURL: server.URL, APIKey: "redirect-test-key", Timeout: 3 * time.Second}
	})
	if _, err := adapter.AccountInfo(context.Background()); err == nil {
		t.Fatal("expected redirected Open API request to fail")
	}
	if received.Load() != 0 {
		t.Fatal("redirect destination received the Open API request")
	}
}

func TestSymediaHDHiveAdapterAccountInfoAndSearch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/open/system/health", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-API-Key"); got != "test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":      true,
			"summary": "ok",
			"data": map[string]any{
				"version":         "1.0.0",
				"configured":      true,
				"reauth_required": false,
				"hdhive": map[string]any{
					"userid":             "54606",
					"display_name":       "g2412712507@gmail.com",
					"refresh_expires_at": "2027-01-01T00:00:00Z",
					"points":             9050,
					"checked_in_today":   true,
				},
			},
		})
	})
	mux.HandleFunc("/api/v1/open/resources/search", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-API-Key"); got != "test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["target"] != "hdhive" {
			t.Errorf("expected target=hdhive, got %v", body["target"])
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": map[string]any{
				"items": []any{
					map[string]any{
						"slug":          "abc123",
						"resource_id":   "res-1",
						"title":         "测试影片",
						"media_type":    "movie",
						"tmdb_id":       678,
						"unlock_points": 12,
						"share_size":    "1.2GB",
					},
				},
			},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
		return SymediaHDHiveConfig{BaseURL: srv.URL, APIKey: "test-key", Timeout: 3 * time.Second}
	})
	if !adapter.Configured() {
		t.Fatalf("expected adapter configured")
	}
	info, err := adapter.AccountInfo(context.Background())
	if err != nil {
		t.Fatalf("AccountInfo: %v", err)
	}
	if info["userid"] != "54606" || info["source"] != "symedia" || info["provider_label"] != "Symedia" {
		t.Fatalf("unexpected account info: %+v", info)
	}
	if info["authorized"] != true {
		t.Fatalf("expected configured=true + reauth_required=false to be authorized, got %+v", info)
	}
	if info["points"] != float64(9050) && info["points"] != 9050 {
		t.Fatalf("expected points 9050, got %v", info["points"])
	}

	items, err := adapter.Search(context.Background(), plugins.HDHiveSearchRequest{Query: "测试", MediaType: "movie"})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(items) != 1 || items[0].Slug != "abc123" || items[0].PointsCost != 12 {
		t.Fatalf("unexpected search items: %+v", items)
	}
	if _, err := adapter.Checkin(context.Background(), "primary", "normal"); err == nil || !strings.Contains(err.Error(), "签到") {
		t.Fatalf("expected checkin unsupported error, got %v", err)
	}
	if _, err := adapter.Unlock(context.Background(), plugins.HDHiveUnlockRequest{Slug: "abc123"}); err == nil || !strings.Contains(err.Error(), "解锁") {
		t.Fatalf("expected unlock unsupported error, got %v", err)
	}
}

func TestSymediaExtractsHDHiveSlugFromResourcePage(t *testing.T) {
	const slug = "0123456789abcdef0123456789abcdef"
	for _, tc := range []struct{ url, want string }{
		{" https://re0.me/resource/115/" + slug + " ", slug},
		{"https://hdhive.com/resource/115/" + slug + "/", slug},
		{"https://re0.me/resource/quark/" + slug, ""},
		{"https://re0.me.example.com/resource/115/" + slug, ""},
		{"https://re0.me/resource/115/" + slug + "/more", ""},
		{"https://re0.me/resource/115/" + strings.Repeat("z", 32), ""},
	} {
		items := symediaExtractItems(map[string]any{"items": []any{map[string]any{
			"source": "hdhive", "title": "Fixture (2024)", "cloud_type": "115", "url": tc.url, "points": float64(0),
		}}})
		if len(items) != 1 || items[0].Slug != tc.want || items[0].PointsCost != 0 {
			t.Fatalf("url=%q items=%+v want slug %q", tc.url, items, tc.want)
		}
	}
}

func TestSymediaSharesParticipateInGapAutofillAndFBZSync(t *testing.T) {
	ctx := context.Background()
	const apiKey = "symedia-test-key"
	var transfers atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != apiKey {
			t.Error("Symedia API key missing")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/open/system/health":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"hdhive":{"configured":true,"reauth_required":false,"points":0}}}`))
		case "POST /api/v1/open/resources/search":
			var q struct {
				TMDBID int `json:"tmdb_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Error(err)
				return
			}
			// A slug-only candidate must not be unlocked or block a usable share behind it.
			items := []map[string]any{{"url": "https://re0.me/resource/115/0123456789abcdef0123456789abcdef", "title": "Fixture S01E02", "cloud_type": "115", "points": 0}}
			switch q.TMDBID {
			case 201:
				items = append(items, map[string]any{"slug": "union", "title": "Fixture S01E02", "share_url": " https://115.com/s/union ", "access_code": " code "})
			case 202:
				items = append(items, map[string]any{"slug": "fallback", "title": "Fixture S01E01", "share_url": "https://115.com/s/fallback?password=test"})
			case 203:
				items = append(items, map[string]any{"slug": "fbz", "title": "Fixture", "share_url": "https://115.com/s/fbz?password=test"})
			default:
				t.Errorf("unexpected search TMDB ID %d", q.TMDBID)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"items": items}})
		default:
			t.Errorf("unexpected Symedia request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	mgr, err := db.Open(ctx, db.Options{DataDir: t.TempDir(), MediaHubMigrations: migrations.MediaHubFS(), TelemetryMigrations: migrations.TelemetryFS()})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	reader, writer := mgr.MediaHub.Reader, mgr.MediaHub.Writer
	pluginSvc := plugins.NewService(plugins.WithDB(reader, writer), plugins.WithSecretKey([]byte("symedia-test-encryption-key")),
		plugins.WithCloud115Client(symediaTestDrive{transfer: func(share, passcode, cid string) {
			if cid != "123" || (share != "https://115.com/s/union" && share != "https://115.com/s/fallback?password=test" && share != "https://115.com/s/fbz?password=test") {
				t.Errorf("unexpected 115 transfer to CID %q", cid)
			}
			if share == "https://115.com/s/union" && passcode != "code" {
				t.Error("the standalone access code was not sent to 115")
			}
			transfers.Add(1)
		}}))
	pluginSvc.SetHDHiveSymediaClient(NewSymediaHDHiveAdapter(func(ctx context.Context) SymediaHDHiveConfig {
		baseURL, key, _, _, timeout := pluginSvc.HDHiveSymediaSettings(ctx)
		return SymediaHDHiveConfig{BaseURL: baseURL, APIKey: key, Timeout: time.Duration(timeout) * time.Second}
	}))
	if err := pluginSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for id, config := range map[string]map[string]any{
		"hdhive":   {"account_source": "symedia", "symedia_base_url": upstream.URL, "symedia_api_key": apiKey, "dry_run": false, "unlock_points_limit": 20},
		"cloud115": {"target_cid": "123", "dry_run": false},
	} {
		if _, err := pluginSvc.SavePluginConfig(ctx, id, config, "test"); err != nil {
			t.Fatal(err)
		}
	}
	var accounts int
	if err := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM hdhive_accounts").Scan(&accounts); err != nil || accounts != 0 {
		t.Fatalf("expected no local HDHive accounts, got %d, err=%v", accounts, err)
	}
	libSvc := library.NewService(library.WithDB(reader, writer), library.WithEmbyClient(symediaTestInventory{}))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := library.NewStore(reader, writer, time.Now).ReplaceGapRecords(ctx, []library.GapRecord{
		{SeriesID: "union", SeriesName: "Fixture", TMDBID: "201", SeasonNumber: 1, EpisodeNumber: 1},
		{SeriesID: "union", SeriesName: "Fixture", TMDBID: "201", SeasonNumber: 1, EpisodeNumber: 2},
		{SeriesID: "fallback", SeriesName: "Fixture", TMDBID: "202", SeasonNumber: 1, EpisodeNumber: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, `INSERT INTO kv_state(key,value_json,updated_at) VALUES ('gaps_auto_fill','{"_all":true}','')`); err != nil {
		t.Fatal(err)
	}
	resourceRouter := &resources.MultiSourceRouter{
		Order: func(context.Context) string { return "aiying_then_hdhive" },
		Aiying: func(_ context.Context, q resources.Query) ([]map[string]any, error) {
			if q.TMDBID == 201 {
				return []map[string]any{{"slug": "aiying:fixture"}}, nil
			}
			return nil, resources.MonthlyQuotaExhausted
		},
		HDHive: pluginSvc.SearchHDHiveResources, AcceptHDHive: community.HDHiveResourceMatches,
	}
	libSvc.AttachResourceRouter(resourceRouter, symediaTestAiying{})
	libSvc.AttachGapAutoFill(pluginSvc.TransferHDHiveGap, community.HDHiveGapCoverage, pluginSvc.HDHiveGapDryRun, pluginSvc.HDHiveGapPointsLimit, nil)
	libSvc.StartGapAutoFillWorker(ctx)
	defer libSvc.StopGapAutoFillWorker()
	router := chi.NewRouter()
	libSvc.MountGapsCompatRoutes(router)
	post := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`)))
		return rec
	}
	if rec := post("/api/gaps/auto-fill/run"); rec.Code != http.StatusAccepted {
		t.Fatalf("gap run returned %d: %s", rec.Code, rec.Body)
	}
	var gapHistory string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if err := reader.QueryRowContext(ctx, `SELECT record_json FROM gap_autofill_runs ORDER BY id DESC LIMIT 1`).Scan(&gapHistory); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var gaps struct {
		Aiying, HDHive int
		Limit          string `json:"limit_reason"`
	}
	if err := json.Unmarshal([]byte(gapHistory), &gaps); err != nil || gaps.Aiying != 1 || gaps.HDHive != 2 || gaps.Limit != "" {
		t.Fatalf("unexpected gap history %s, err=%v", gapHistory, err)
	}

	commSvc := community.NewService(community.WithDB(reader, writer), community.WithPrincipalResolver(func(*http.Request) (*auth.Principal, bool) {
		return &auth.Principal{UserID: "admin", Role: "admin"}, true
	}))
	if err := commSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	commSvc.AttachResourceRouter(resourceRouter, nil)
	commSvc.AttachFBZRequestSync(symediaTestFBZ{}, pluginSvc.TransferHDHiveGap, pluginSvc.IsCloud115DryRun, pluginSvc.HDHiveGapDryRun, nil)
	commSvc.MountAdminRoutes(router)
	rec := post("/api/manage/requests/fbz-sync/run")
	var fbz struct {
		Transferred int
		Limit       string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &fbz); rec.Code != http.StatusOK || err != nil || fbz.Transferred != 1 || fbz.Limit != "" || transfers.Load() != 3 {
		t.Fatalf("FBZ run returned %d: %s, transfers=%d, err=%v", rec.Code, rec.Body, transfers.Load(), err)
	}
	var unlocks int
	if err := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM hdhive_unlock_history").Scan(&unlocks); err != nil || unlocks != 0 {
		t.Fatalf("direct shares must not unlock HDHive resources, got %d, err=%v", unlocks, err)
	}
}

type symediaTestDrive struct {
	plugins.Cloud115Client
	transfer func(share, passcode, cid string)
}

func (symediaTestDrive) Configured() bool { return true }
func (symediaTestDrive) ListFolders(context.Context, string) ([]plugins.Cloud115Folder, error) {
	return nil, nil
}
func (d symediaTestDrive) TransferShare(_ context.Context, share, passcode, cid string) (*plugins.Cloud115TransferResult, error) {
	d.transfer(share, passcode, cid)
	return &plugins.Cloud115TransferResult{Success: true}, nil
}

type symediaTestInventory struct{ library.EmbyClient }

func (symediaTestInventory) Configured() bool { return true }
func (symediaTestInventory) ListItems(context.Context, library.EmbyItemQuery) ([]library.EmbyMediaItem, error) {
	return nil, nil
}

type symediaTestAiying struct{}

func (symediaTestAiying) AiyingReady(context.Context) bool      { return true }
func (symediaTestAiying) IsCloud115DryRun(context.Context) bool { return false }
func (symediaTestAiying) AiyingCandidate(slug string) (resources.TransferCandidate, bool) {
	return resources.TransferCandidate{Kind: "115", Season: 1, Episodes: []int{1}, URL: "https://115.com/s/aiying",
		Query: resources.Query{SeriesID: "union", Season: 1, Title: "Fixture"}}, slug == "aiying:fixture"
}
func (symediaTestAiying) TransferAiying(context.Context, resources.TransferCandidate) (map[string]any, error) {
	return map[string]any{"transferred": true}, nil
}

type symediaTestFBZ struct{ community.FBZRequestsClient }

func (symediaTestFBZ) ListFBZRequests(context.Context, string) ([]emby.FBZRequest, error) {
	return []emby.FBZRequest{{ID: "fixture", TMDBID: 203, MediaType: "movie", Title: "Fixture", Status: "approved"}}, nil
}
func (symediaTestFBZ) FBZRequestMissingSeasons(context.Context, emby.FBZRequest) ([]int, error) {
	return []int{0}, nil
}
func (symediaTestFBZ) MarkFBZRequestProcessing(context.Context, string, string) error { return nil }
