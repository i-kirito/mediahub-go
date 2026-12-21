package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"mediahub-go/internal/platform/logx"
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
		{"https://re0.me/resource/115/" + slug + "?ref=fixture", ""},
		{"https://re0.me/resource/115/" + slug + "#fixture", ""},
		{"https://re0.me/resource/115/" + strings.Repeat("a", 31) + "%20", ""},
		{"https://re0.me/resource/115/" + strings.Repeat("a", 31) + "%0a", ""},
		{"https://re0.me/resource/115/" + strings.Repeat("a", 30) + "%2fa", ""},
	} {
		items := symediaExtractItems(map[string]any{"items": []any{map[string]any{
			"source": "hdhive", "title": "Fixture (2024)", "cloud_type": "115", "url": tc.url, "points": float64(0),
		}}})
		if len(items) != 1 || items[0].Slug != tc.want || items[0].PointsCost != 0 {
			t.Fatalf("url=%q items=%+v want slug %q", tc.url, items, tc.want)
		}
	}
}

func TestSymediaExtractsSlugFromResourceURLAliases(t *testing.T) {
	const slug = "0123456789abcdef0123456789abcdef"
	for _, key := range []string{"full_url", "share_url"} {
		t.Run(key, func(t *testing.T) {
			items := symediaExtractItems(map[string]any{"items": []any{map[string]any{
				"url": "https://115.com/s/fixture", key: "https://re0.me/resource/115/" + slug,
			}}})
			if len(items) != 1 || items[0].Slug != slug {
				t.Fatalf("expected slug from %q, got %+v", key, items)
			}
		})
	}
}

func TestSymediaIngestSendsOnlyCanonicalResourceURL(t *testing.T) {
	const slug = "0123456789abcdef0123456789abcdef"
	const canonical = "https://re0.me/resource/115/" + slug
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var payload struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Text != canonical {
			t.Errorf("ingest text=%q, err=%v, want=%q", payload.Text, err, canonical)
		}
		_, _ = w.Write([]byte(`{"ok":true,"data":{"transferred":true}}`))
	}))
	defer upstream.Close()
	adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
		return SymediaHDHiveConfig{BaseURL: upstream.URL, APIKey: "fixture-key"}
	})
	for _, suffix := range []string{"?ref=fixture", "#fixture"} {
		if err := adapter.IngestHDHive115(context.Background(), canonical+suffix); !errors.Is(err, resources.ErrTransferNotStarted) {
			t.Fatalf("expected preflight rejection for %q, got %v", suffix, err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("requests sent for rejected URLs: %d", requests.Load())
	}
	if err := adapter.IngestHDHive115(context.Background(), " http://hdhive.com/resource/115/"+slug+"/ "); err != nil || requests.Load() != 1 {
		t.Fatalf("canonical ingest failed: err=%v requests=%d", err, requests.Load())
	}
}

func TestSymediaIngestRequiresSuccessfulReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		wantError  bool
	}{
		{"confirmed", `{"ok":true,"data":{"success":true}}`, http.StatusOK, false},
		{"success envelope", `{"success":true,"message":"转存成功","data":{"saved_count":1}}`, http.StatusOK, false},
		{"success envelope with transfer flag", `{"success":true,"transferred":true}`, http.StatusOK, false},
		{"success envelope with transfer message", `{"success":true,"message":"转存成功"}`, http.StatusOK, false},
		{"nested success flag", `{"success":true,"data":{"results":[{"success":true}]}}`, http.StatusOK, false},
		{"transferred count", `{"ok":true,"data":{"transferred_count":"1"}}`, http.StatusOK, false},
		{"Chinese transfer result", `{"ok":true,"summary":"115转存任务处理完成，目标cid=123，成功=1，失败=0，跳过=0"}`, http.StatusOK, false},
		{"Chinese transfer message", `{"ok":true,"data":{"message":"转存成功"}}`, http.StatusOK, false},
		{"production submission with points", `{"ok":true,"summary":"已提交 115_share 转存到「转存目录」（消耗 4 积分）","data":{"detected_type":"hdhive","points":4,"raw_result":{},"resolved_type":"115_share","target_folder":"转存目录"}}`, http.StatusOK, false},
		{"production submission without points", `{"ok":true,"summary":"已提交 115_share 转存到「转存目录」","data":{"detected_type":"hdhive","raw_result":{},"resolved_type":"115_share","target_folder":"转存目录"}}`, http.StatusOK, false},
		{"nested submission summary", `{"ok":true,"data":{"summary":"已提交 115_share 转存到「转存目录」"}}`, http.StatusOK, false},
		{"raw result confirms transfer", `{"ok":true,"data":{"raw_result":{"result":{"transferred":true}}}}`, http.StatusOK, false},
		{"raw result failure overrides production summary", `{"ok":true,"summary":"已提交 115_share 转存到「转存目录」（消耗 4 积分）","data":{"detected_type":"hdhive","points":4,"raw_result":{"results":[{"success":true},{"success":false}]},"resolved_type":"115_share","target_folder":"转存目录"}}`, http.StatusOK, true},
		{"raw result failure text overrides production summary", `{"ok":true,"summary":"已提交 115_share 转存到「转存目录」","data":{"raw_result":"115 转存失败"}}`, http.StatusOK, true},
		{"raw result skipped overrides production summary", `{"ok":true,"summary":"已提交 115_share 转存到「转存目录」","data":{"raw_result":{"skipped":true}}}`, http.StatusOK, true},
		{"raw result zero count overrides production summary", `{"ok":true,"summary":"已提交 115_share 转存到「转存目录」","data":{"raw_result":{"count":0}}}`, http.StatusOK, true},
		{"raw result empty results override production summary", `{"ok":true,"summary":"已提交 115_share 转存到「转存目录」","data":{"raw_result":{"results":[]}}}`, http.StatusOK, true},
		{"false envelope overrides production summary", `{"ok":true,"success":false,"summary":"已提交 115_share 转存到「转存目录」"}`, http.StatusOK, true},
		{"ambiguous destination message", `{"ok":true,"summary":"即将转存到「转存目录」"}`, http.StatusOK, true},
		{"failed tally overrides count", `{"ok":true,"data":{"saved_count":1,"message":"转存任务处理完成，成功=1，失败=1"}}`, http.StatusOK, true},
		{"negated transfer message", `{"ok":true,"data":{"message":"未转存成功"}}`, http.StatusOK, true},
		{"only generic count and dispatch", `{"ok":true,"data":{"count":1,"submitted":true,"dispatched":true}}`, http.StatusOK, true},
		{"zero saved count overrides flag", `{"success":true,"data":{"saved_count":0}}`, http.StatusOK, true},
		{"confirmed result", `{"ok":true,"data":{"results":[{"status":"transferred"}]}}`, http.StatusOK, false},
		{"envelope only", `{"ok":true}`, http.StatusOK, true},
		{"success envelope only", `{"success":true}`, http.StatusOK, true},
		{"success envelope with empty data", `{"success":true,"data":{}}`, http.StatusOK, true},
		{"success envelope with unconfirmed result", `{"success":true,"data":{"results":[{}]}}`, http.StatusOK, true},
		{"empty data", `{"ok":true,"data":{}}`, http.StatusOK, true},
		{"empty results", `{"ok":true,"data":{"results":[]}}`, http.StatusOK, true},
		{"skipped", `{"ok":true,"data":{"status":"skipped"}}`, http.StatusOK, true},
		{"skipped with success flag", `{"ok":true,"data":{"success":true,"status":"skipped"}}`, http.StatusOK, true},
		{"zero successes", `{"ok":true,"data":{"success":true,"success_count":0}}`, http.StatusOK, true},
		{"unconfirmed result", `{"ok":true,"data":{"results":[{}]}}`, http.StatusOK, true},
		{"mixed results", `{"ok":true,"data":{"results":[{"success":true},{"success":false}]}}`, http.StatusOK, true},
		{"http error", `{"ok":true}`, http.StatusBadGateway, true},
		{"accepted only", `{"ok":true}`, http.StatusAccepted, true},
		{"envelope failure", `{"ok":false}`, http.StatusOK, true},
		{"business failure", `{"ok":true,"data":{"results":[{"success":false}]}}`, http.StatusOK, true},
		{"processing", `{"ok":true,"data":{"status":"processing"}}`, http.StatusOK, true},
		{"missing receipt", `{}`, http.StatusOK, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != symediaIngestPath || r.Method != http.MethodPost || r.Header.Get("X-API-Key") != "fixture-key" {
					t.Error("invalid ingest request")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer upstream.Close()
			adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
				return SymediaHDHiveConfig{BaseURL: upstream.URL, APIKey: "fixture-key"}
			})
			if err := adapter.IngestHDHive115(context.Background(), "https://re0.me/resource/115/"+strings.Repeat("9", 32)); (err != nil) != tc.wantError {
				t.Fatalf("ingest error=%v, want failure=%t", err, tc.wantError)
			}
		})
	}
}

func TestSymediaLogsRedactedUnconfirmedReceipt(t *testing.T) {
	var logs bytes.Buffer
	const opaqueKey = "test-api-key"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "message": "待核验 " + strings.Repeat("核", 170) + " https://example.test/s/secret-share?password=secret-link",
			"data": map[string]any{"status": "unknown " + opaqueKey + ` {"Cookie":"secret-cookie; UID=00000"}`, "opaque": "secret-value"},
		})
	}))
	defer upstream.Close()
	adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
		return SymediaHDHiveConfig{BaseURL: upstream.URL, APIKey: opaqueKey}
	})
	adapter.SetLogger(logx.New(logx.Options{Writer: &logs}))
	if err := adapter.IngestHDHive115(context.Background(), "https://re0.me/resource/115/"+strings.Repeat("9", 32)); err == nil {
		t.Fatal("unexpected transfer confirmation")
	}
	var entry struct {
		Level, Status, Message string
		ResponseKeys           []string `json:"response_keys"`
		DataKeys               []string `json:"data_keys"`
	}
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil || entry.Level != "WARN" ||
		strings.Join(entry.ResponseKeys, ",") != "data,message,ok" || strings.Join(entry.DataKeys, ",") != "opaque,status" ||
		!strings.HasPrefix(entry.Status, "unknown") || !strings.HasPrefix(entry.Message, "待核验") || len([]rune(entry.Message)) != 160 {
		t.Fatalf("unexpected ingest diagnostic %s, err=%v", logs.String(), err)
	}
	for _, secret := range []string{opaqueKey, "example.test", "secret-share", "secret-link", "secret-cookie", "00000", "secret-value"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("ingest diagnostic leaked %q: %s", secret, logs.String())
		}
	}
}

func TestSymediaIngestParticipatesInGapAutofillAndFBZSync(t *testing.T) {
	ctx := context.Background()
	const apiKey = "symedia-test-key"
	var ingests, directTransfers, notifications atomic.Int32
	resource := func(hexDigit string) string { return "https://re0.me/resource/115/" + strings.Repeat(hexDigit, 32) }
	candidate := func(hexDigit, title string, points any) map[string]any {
		return map[string]any{"url": resource(hexDigit), "title": title, "source": "hdhive", "cloud_type": "115", "points": points}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != apiKey {
			t.Error("Symedia API key missing")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/open/system/health":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"hdhive":{"configured":true,"reauth_required":false,"points":100}}}`))
		case "POST " + symediaIngestPath:
			ingests.Add(1)
			var payload struct{ Text string }
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
				return
			}
			switch payload.Text {
			case resource("1"), resource("2"):
				_, _ = w.Write([]byte(`{"ok":true,"data":{"success":true}}`))
			case resource("3"):
				_, _ = w.Write([]byte(`{"success":true,"message":"115转存任务处理完成，成功=1，失败=0","data":{"saved_count":1}}`))
			case resource("9"):
				_, _ = w.Write([]byte(`{"ok":true,"data":{"success":false}}`))
			default:
				t.Errorf("unexpected request for ingest candidate %q", payload.Text)
				http.Error(w, "unexpected", http.StatusBadRequest)
			}
		case "POST /api/v1/open/resources/search":
			var q struct {
				TMDBID int `json:"tmdb_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Error(err)
				return
			}
			var items []map[string]any
			switch q.TMDBID {
			case 201:
				items = []map[string]any{candidate("f", "Fixture S01E02", 4), candidate("1", "Fixture S01E02", 0)}
			case 202:
				items = []map[string]any{candidate("a", "Fixture S01E01", 21), candidate("b", "Fixture S01E01", nil), candidate("2", "Fixture S01E01", 6)}
			case 203:
				items = []map[string]any{{"full_url": resource("3"), "title": "Fixture", "cloud_type": "115", "points": 0}}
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
			if cid != "123" || share != "https://115.com/s/direct" {
				t.Errorf("unexpected 115 transfer to CID %q", cid)
			}
			if passcode != "code" {
				t.Error("the standalone access code was not sent to 115")
			}
			directTransfers.Add(1)
		}}))
	pluginSvc.SetHDHiveSymediaClient(NewSymediaHDHiveAdapter(func(ctx context.Context) SymediaHDHiveConfig {
		baseURL, key, _, _, timeout := pluginSvc.HDHiveSymediaSettings(ctx)
		return SymediaHDHiveConfig{BaseURL: baseURL, APIKey: key, Timeout: time.Duration(timeout) * time.Second}
	}))
	if err := pluginSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	pluginSvc.SetHDHiveIngestSuccessObserver(func(source string) {
		if source != "symedia_hdhive" {
			t.Errorf("unexpected organizer source %q", source)
		}
		notifications.Add(1)
	})
	for id, config := range map[string]map[string]any{
		"hdhive":   {"account_source": "symedia", "symedia_base_url": upstream.URL, "symedia_api_key": apiKey, "dry_run": true, "unlock_points_limit": 20, "unlock_rate_count": 3},
		"cloud115": {"target_cid": "123", "dry_run": false},
	} {
		if _, err := pluginSvc.SavePluginConfig(ctx, id, config, "test"); err != nil {
			t.Fatal(err)
		}
	}
	configureHDHive := func(config map[string]any) {
		t.Helper()
		if _, err := pluginSvc.SavePluginConfig(ctx, "hdhive", config, "test"); err != nil {
			t.Fatal(err)
		}
	}
	transfer := func(hexDigit string, points any) (map[string]any, error) {
		t.Helper()
		row := candidate(hexDigit, "Fixture", points)
		row["slug"] = strings.Repeat(hexDigit, 32)
		return pluginSvc.TransferHDHiveGap(ctx, row)
	}
	if result, err := transfer("9", 0); err != nil || result["dry_run"] != true || ingests.Load() != 0 {
		t.Fatalf("dry run called ingest: %v, %v", result, err)
	}
	configureHDHive(map[string]any{"dry_run": false})
	for _, points := range []any{21, nil, 20.5} {
		if _, err := transfer("9", points); !errors.Is(err, resources.PointsExceeded) || ingests.Load() != 0 {
			t.Fatalf("invalid cost %v reached ingest: %v", points, err)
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
	var waiting, marks int
	if err := reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_autofill_state WHERE status='waiting_library'`).Scan(&waiting); err != nil || waiting != 3 {
		t.Fatalf("expected three gaps waiting for the library, got %d, err=%v", waiting, err)
	}
	if err := reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM gap_transfer_marks WHERE resource_key LIKE 'autofill:hdhive:%'`).Scan(&marks); err != nil || marks != 2 {
		t.Fatalf("expected two durable HDHive marks, got %d, err=%v", marks, err)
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
	if err := json.Unmarshal(rec.Body.Bytes(), &fbz); rec.Code != http.StatusOK || err != nil || fbz.Transferred != 1 || fbz.Limit != "" || ingests.Load() != 3 || notifications.Load() != 3 {
		t.Fatalf("FBZ run returned %d: %s, ingests=%d, notifications=%d, err=%v", rec.Code, rec.Body, ingests.Load(), notifications.Load(), err)
	}
	var requestStatus string
	if err := reader.QueryRowContext(ctx, `SELECT local_status FROM fbz_request_sync_state WHERE fbz_request_id='fixture'`).Scan(&requestStatus); err != nil || requestStatus != "waiting_library" {
		t.Fatalf("FBZ request status=%q, err=%v", requestStatus, err)
	}
	if _, err := transfer("9", 0); !errors.Is(err, resources.RateLimited) || ingests.Load() != 3 {
		t.Fatalf("local rate limit did not block a fourth ingest: %v", err)
	}
	if result, err := pluginSvc.TransferHDHiveGap(ctx, map[string]any{
		"slug": "direct", "share_url": " https://115.com/s/direct ", "access_code": " code ",
	}); err != nil || result["transferred"] != true || directTransfers.Load() != 1 || ingests.Load() != 3 {
		t.Fatalf("direct share should bypass ingest: %v, %v", result, err)
	}
	configureHDHive(map[string]any{"unlock_rate_count": 4})
	if result, err := transfer("9", 0); err == nil || result["transferred"] == true || ingests.Load() != 4 || notifications.Load() != 3 {
		t.Fatalf("business failure was treated as successful: %v, %v", result, err)
	}
	var unlocks int
	if err := reader.QueryRowContext(ctx, "SELECT COUNT(*) FROM hdhive_unlock_history").Scan(&unlocks); err != nil || unlocks != 4 {
		t.Fatalf("expected all and only sent ingest attempts to count against the local limit, got %d, err=%v", unlocks, err)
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

func TestSymediaIngestDetectsInsufficientPoints(t *testing.T) {
	const slug = "0123456789abcdef0123456789abcdef"
	const resURL = "https://re0.me/resource/115/" + slug
	for _, tc := range []struct {
		name             string
		status           int
		body             string
		wantInsufficient bool
		wantNil          bool
	}{
		{"http 402 json", http.StatusPaymentRequired, `{"ok":false,"code":"INSUFFICIENT_POINTS","message":"积分不足"}`, true, false},
		{"http 402 plain text", http.StatusPaymentRequired, `INSUFFICIENT_POINTS`, true, false},
		{"http 402 empty", http.StatusPaymentRequired, ``, true, false},
		{"http 200 ok false code", http.StatusOK, `{"ok":false,"code":"INSUFFICIENT_POINTS","message":"unlock failed"}`, true, false},
		{"http 200 ok false zh", http.StatusOK, `{"ok":false,"message":"影巢积分不足"}`, true, false},
		{"http 200 summary balance", http.StatusOK, `{"ok":true,"summary":"解锁失败：余额不足"}`, true, false},
		{"http 500 detail", http.StatusInternalServerError, `{"detail":"HDHive error: INSUFFICIENT_POINTS"}`, true, false},
		{"unrelated title field with zh keyword must not trigger insufficient points", http.StatusOK, `{"ok":true,"data":{"title":"积分不足","target_folder":"余额不足"}}`, false, false},
		{"http 500 unrelated title field must not trigger insufficient points", http.StatusInternalServerError, `{"title":"INSUFFICIENT_POINTS"}`, false, false},
		{"post-unlock transfer failure must stay unconfirmed not insufficient points", http.StatusOK, `{"ok":true,"summary":"已提交 115_share 转存到「余额不足」","data":{"resolved_type":"115_share","raw_result":{"results":[{"success":false}]}}}`, false, false},
		{"mixed receipt status=submitted with INSUFFICIENT_POINTS error must stay unconfirmed", http.StatusOK, `{"ok":true,"data":{"status":"submitted","error":"INSUFFICIENT_POINTS"}}`, false, false},
		{"mixed receipt ok=false status=submitted with INSUFFICIENT_POINTS code must stay unconfirmed", http.StatusOK, `{"ok":false,"data":{"status":"submitted","code":"INSUFFICIENT_POINTS"}}`, false, false},
		{"mixed receipt status=transferred with INSUFFICIENT_POINTS error must stay unconfirmed", http.StatusOK, `{"ok":true,"data":{"status":"transferred","error":"INSUFFICIENT_POINTS"}}`, false, false},
		{"mixed receipt summary submitted with INSUFFICIENT_POINTS error must stay unconfirmed", http.StatusOK, `{"ok":true,"summary":"已提交 115 转存","error":"INSUFFICIENT_POINTS"}`, false, false},
		{"mixed receipt http 402 with status=submitted must stay unconfirmed", http.StatusPaymentRequired, `{"ok":false,"data":{"status":"submitted","code":"INSUFFICIENT_POINTS"}}`, false, false},
		{"mixed receipt ok=false data.succeeded=1 code=INSUFFICIENT_POINTS must stay unconfirmed", http.StatusOK, `{"ok":false,"data":{"succeeded":1},"code":"INSUFFICIENT_POINTS"}`, false, false},
		{"mixed receipt ok=true data.status=transferred code=INSUFFICIENT_POINTS must stay unconfirmed not success", http.StatusOK, `{"ok":true,"data":{"status":"transferred"},"code":"INSUFFICIENT_POINTS"}`, false, false},
		{"confirmed transfer whose folder mentions balance", http.StatusOK, `{"ok":true,"summary":"已提交 115_share 转存到「余额不足」"}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer upstream.Close()
			adapter := NewSymediaHDHiveAdapter(func(context.Context) SymediaHDHiveConfig {
				return SymediaHDHiveConfig{BaseURL: upstream.URL, APIKey: "fixture-key"}
			})
			err := adapter.IngestHDHive115(context.Background(), resURL)
			if tc.wantNil {
				if err != nil {
					t.Fatalf("got err=%v want nil", err)
				}
				return
			}
			if tc.wantInsufficient {
				if !errors.Is(err, resources.ErrHDHiveInsufficientPoints) || resources.Reason(err) != resources.InsufficientPoints {
					t.Fatalf("got err=%v want ErrHDHiveInsufficientPoints", err)
				}
				return
			}
			if err == nil || errors.Is(err, resources.ErrHDHiveInsufficientPoints) {
				t.Fatalf("got err=%v want non-insufficient-points error", err)
			}
		})
	}
}

func TestSymediaInsufficientPointsSkipsPaidAndAllowsFreeAcrossGapAndFBZ(t *testing.T) {
	ctx := context.Background()
	const apiKey = "symedia-points-key"
	var ingestTexts []string
	resource := func(hexDigit string) string { return "https://re0.me/resource/115/" + strings.Repeat(hexDigit, 32) }
	candidate := func(hexDigit, title string, points any) map[string]any {
		return map[string]any{"url": resource(hexDigit), "title": title, "source": "hdhive", "cloud_type": "115", "points": points}
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/open/system/health":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"hdhive":{"configured":true,"reauth_required":false}}}`))
		case "POST " + symediaIngestPath:
			var payload struct{ Text string }
			_ = json.NewDecoder(r.Body).Decode(&payload)
			ingestTexts = append(ingestTexts, payload.Text)
			switch payload.Text {
			case resource("1"):
				w.WriteHeader(http.StatusPaymentRequired)
				_, _ = w.Write([]byte(`{"ok":false,"code":"INSUFFICIENT_POINTS","message":"积分不足"}`))
			case resource("3"), resource("5"):
				_, _ = w.Write([]byte(`{"ok":true,"summary":"已提交 115_share 转存到「转存目录」"}`))
			default:
				t.Errorf("paid candidate %q should not be sent to ingest after INSUFFICIENT_POINTS", payload.Text)
				w.WriteHeader(http.StatusPaymentRequired)
				_, _ = w.Write([]byte(`{"ok":false,"code":"INSUFFICIENT_POINTS"}`))
			}
		case "POST /api/v1/open/resources/search":
			var q struct {
				TMDBID int `json:"tmdb_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&q)
			var items []map[string]any
			switch q.TMDBID {
			case 301:
				// Only paid candidates; first triggers 402 INSUFFICIENT_POINTS, second must not hit ingest.
				items = []map[string]any{candidate("1", "Fixture S01E01", 4), candidate("2", "Fixture S01E01", 6)}
			case 302:
				// Paid + free; during cooldown paid must be filtered out and free must succeed.
				items = []map[string]any{candidate("4", "Fixture S01E01", 5), candidate("3", "Fixture S01E01", 0)}
			case 303:
				// FBZ request with paid only.
				items = []map[string]any{candidate("6", "FBZ Paid Only", 5)}
			case 304:
				// FBZ request with paid + free.
				items = []map[string]any{candidate("7", "FBZ Free", 5), candidate("5", "FBZ Free", 0)}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"items": items}})
		default:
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

	pluginSvc := plugins.NewService(plugins.WithDB(reader, writer), plugins.WithSecretKey([]byte("symedia-points-secret-key")),
		plugins.WithCloud115Client(symediaTestDrive{}))
	pluginSvc.SetHDHiveSymediaClient(NewSymediaHDHiveAdapter(func(ctx context.Context) SymediaHDHiveConfig {
		baseURL, key, _, _, timeout := pluginSvc.HDHiveSymediaSettings(ctx)
		return SymediaHDHiveConfig{BaseURL: baseURL, APIKey: key, Timeout: time.Duration(timeout) * time.Second}
	}))
	if err := pluginSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for id, cfg := range map[string]map[string]any{
		"hdhive":   {"account_source": "symedia", "symedia_base_url": upstream.URL, "symedia_api_key": apiKey, "dry_run": false, "unlock_points_limit": 20, "unlock_rate_count": 10},
		"cloud115": {"target_cid": "123", "dry_run": false},
	} {
		if _, err := pluginSvc.SavePluginConfig(ctx, id, cfg, "test"); err != nil {
			t.Fatal(err)
		}
	}

	libSvc := library.NewService(library.WithDB(reader, writer), library.WithEmbyClient(symediaTestInventory{}))
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := library.NewStore(reader, writer, time.Now).ReplaceGapRecords(ctx, []library.GapRecord{
		{SeriesID: "a_paid", SeriesName: "Fixture", TMDBID: "301", SeasonNumber: 1, EpisodeNumber: 1},
		{SeriesID: "b_free", SeriesName: "Fixture", TMDBID: "302", SeasonNumber: 1, EpisodeNumber: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, `INSERT INTO kv_state(key,value_json,updated_at) VALUES ('gaps_auto_fill','{"_all":true}','')`); err != nil {
		t.Fatal(err)
	}
	resourceRouter := &resources.MultiSourceRouter{
		Order:        func(context.Context) string { return "hdhive_only" },
		HDHive:       pluginSvc.SearchHDHiveResources,
		AcceptHDHive: community.HDHiveResourceMatches,
	}
	libSvc.AttachResourceRouter(resourceRouter, nil)
	libSvc.AttachGapAutoFill(pluginSvc.TransferHDHiveGap, community.HDHiveGapCoverage, pluginSvc.HDHiveGapDryRun, pluginSvc.HDHiveGapPointsLimit, nil)
	libSvc.StartGapAutoFillWorker(ctx)
	defer libSvc.StopGapAutoFillWorker()

	router := chi.NewRouter()
	libSvc.MountGapsCompatRoutes(router)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/gaps/auto-fill/run", strings.NewReader(`{}`)))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("gap run status=%d body=%s", rec.Code, rec.Body)
	}
	var gapHistory string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if err := reader.QueryRowContext(ctx, `SELECT record_json FROM gap_autofill_runs ORDER BY id DESC LIMIT 1`).Scan(&gapHistory); err == nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	var gapRun struct {
		HDHive         int                       `json:"hdhive"`
		Waiting        int                       `json:"waiting_library"`
		NoResource     int                       `json:"no_resource"`
		Manual         int                       `json:"manual_required"`
		ProviderIssues map[string]resources.Code `json:"provider_issues"`
	}
	if err := json.Unmarshal([]byte(gapHistory), &gapRun); err != nil || gapRun.HDHive != 1 || gapRun.Waiting != 1 ||
		gapRun.NoResource != 1 || gapRun.Manual != 0 || gapRun.ProviderIssues[resources.HDHive] != resources.InsufficientPoints {
		t.Fatalf("unexpected gap run: %s err=%v", gapHistory, err)
	}
	var paidStatus, paidErr string
	if err := reader.QueryRowContext(ctx, `SELECT status, last_error FROM gap_autofill_state WHERE series_id='a_paid'`).Scan(&paidStatus, &paidErr); err != nil || paidStatus != "no_resource" || paidErr != "影巢积分不足" {
		t.Fatalf("a_paid state status=%q err=%q scanErr=%v", paidStatus, paidErr, err)
	}

	// Now verify FBZ request sync under the active insufficient-points cooldown.
	commSvc := community.NewService(community.WithDB(reader, writer), community.WithPrincipalResolver(func(*http.Request) (*auth.Principal, bool) {
		return &auth.Principal{UserID: "admin", Role: "admin"}, true
	}))
	if err := commSvc.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	commSvc.AttachResourceRouter(resourceRouter, nil)
	commSvc.AttachFBZRequestSync(symediaPointsFBZ{}, pluginSvc.TransferHDHiveGap, pluginSvc.IsCloud115DryRun, pluginSvc.HDHiveGapDryRun, nil)
	commSvc.MountAdminRoutes(router)
	fbzRec := httptest.NewRecorder()
	router.ServeHTTP(fbzRec, httptest.NewRequest(http.MethodPost, "/api/manage/requests/fbz-sync/run", strings.NewReader(`{}`)))
	var fbzRun struct {
		Transferred int `json:"transferred"`
		Manual      int `json:"manual_required"`
	}
	if err := json.Unmarshal(fbzRec.Body.Bytes(), &fbzRun); fbzRec.Code != http.StatusOK || err != nil || fbzRun.Transferred != 1 || fbzRun.Manual != 0 {
		t.Fatalf("FBZ run code=%d body=%s err=%v", fbzRec.Code, fbzRec.Body, err)
	}
	var fbzPaidStatus, fbzPaidErr, fbzPaidCooldown string
	if err := reader.QueryRowContext(ctx, `SELECT local_status, last_error, cooldown_until FROM fbz_request_sync_state WHERE fbz_request_id='paid-only'`).Scan(&fbzPaidStatus, &fbzPaidErr, &fbzPaidCooldown); err != nil ||
		fbzPaidStatus == "manual_required" || fbzPaidErr != "影巢积分不足，已跳过付费资源" || fbzPaidCooldown == "" {
		t.Fatalf("FBZ paid-only state=%q err=%q cooldown=%q scanErr=%v", fbzPaidStatus, fbzPaidErr, fbzPaidCooldown, err)
	}
	var fbzFreeStatus string
	if err := reader.QueryRowContext(ctx, `SELECT local_status FROM fbz_request_sync_state WHERE fbz_request_id='has-free'`).Scan(&fbzFreeStatus); err != nil || fbzFreeStatus != "waiting_library" {
		t.Fatalf("FBZ has-free state=%q err=%v", fbzFreeStatus, err)
	}
	wantIngests := []string{resource("1"), resource("3"), resource("5")}
	if strings.Join(ingestTexts, ",") != strings.Join(wantIngests, ",") {
		t.Fatalf("ingest calls=%v want=%v", ingestTexts, wantIngests)
	}
}

type symediaPointsFBZ struct{ community.FBZRequestsClient }

func (symediaPointsFBZ) ListFBZRequests(context.Context, string) ([]emby.FBZRequest, error) {
	return []emby.FBZRequest{
		{ID: "paid-only", TMDBID: 303, MediaType: "movie", Title: "FBZ Paid Only", Status: "approved"},
		{ID: "has-free", TMDBID: 304, MediaType: "movie", Title: "FBZ Free", Status: "approved"},
	}, nil
}
func (symediaPointsFBZ) FBZRequestMissingSeasons(context.Context, emby.FBZRequest) ([]int, error) {
	return []int{0}, nil
}
func (symediaPointsFBZ) MarkFBZRequestProcessing(context.Context, string, string) error { return nil }
