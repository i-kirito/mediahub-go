package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/domain/ingestion"
	"mediahub-go/internal/domain/library"
	"mediahub-go/internal/domain/ops"
	"mediahub-go/internal/platform/config"
	"mediahub-go/internal/platform/db"
	"mediahub-go/internal/platform/logx"
	"mediahub-go/migrations"
)

func TestPhase2B1CoreMediaOpsSixDomains(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	logger := logx.New(logx.Options{Writer: &bytes.Buffer{}})

	cfg, err := config.LoadWithLookup(func(k string) (string, bool) {
		switch k {
		case "MH_DATA_DIR":
			return filepath.Join(tmp, "data"), true
		case "MH_CONFIG_DIR":
			return filepath.Join(tmp, "config"), true
		case "LOCAL_AUTH_ENABLED":
			return "true", true
		case "LOCAL_ADMIN_USERNAME":
			return "admin", true
		case "LOCAL_ADMIN_PASSWORD":
			return "AdminSecret#2026", true
		case "JWT_SECRET":
			return "0123456789abcdef0123456789abcdef", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("config.LoadWithLookup: %v", err)
	}

	dbMgr, err := db.Open(ctx, db.Options{
		DataDir:             cfg.DataDir,
		MediaHubDBPath:      cfg.MediaHubDBPath(),
		TelemetryDBPath:     cfg.TelemetryDBPath(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer dbMgr.Close()

	localAuth := true
	authSvc, err := auth.NewService(ctx, auth.ServiceConfig{
		DB:                 dbMgr.MediaHub,
		JWTSecret:          cfg.JWTSecret,
		LocalAuthEnabled:   &localAuth,
		LocalAdminUsername: cfg.LocalAdminUsername,
		LocalAdminPassword: cfg.LocalAdminPassword,
		Logger:             logger,
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	libSvc := library.NewService(
		library.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		library.WithDryRun(false),
		library.WithLogger(logger),
	)
	if err := libSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("library.EnsureSchema: %v", err)
	}

	ingSvc := ingestion.NewService(
		ingestion.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		ingestion.WithTelemetryDB(dbMgr.Telemetry.Reader, dbMgr.Telemetry.Writer),
		ingestion.WithSecretKey(authSvc.DeriveKey("ingestion")),
		ingestion.WithDryRun(true),
		ingestion.WithLogger(logger),
	)
	if err := ingSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("ingestion.EnsureSchema: %v", err)
	}

	opsSvc := ops.NewService(
		ops.WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer),
		ops.WithLogger(logger),
	)
	if err := opsSvc.EnsureSchema(ctx); err != nil {
		t.Fatalf("ops.EnsureSchema: %v", err)
	}

	deps := Dependencies{
		Config:    cfg,
		DB:        dbMgr,
		Logger:    logger,
		Auth:      authSvc,
		Library:   libSvc,
		Ingestion: ingSvc,
		Ops:       opsSvc,
	}
	mainHandler := NewMainHandler(deps)
	portalHandler := NewPortalHandler(deps)

	// 1. Auth gating (401 on Main) & Portal isolation (404 on Portal) across all 6 domains.
	for _, ep := range []string{
		"/api/gaps/config",
		"/api/refiner/subscribe/rules",
		"/api/download-center/clients",
		"/api/dedupe/status",
		"/api/tasks/config",
		"/api/calendar/notify/config",
	} {
		rec := httptest.NewRecorder()
		mainHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, ep, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 unauth on Main %s, got %d", ep, rec.Code)
		}
		pRec := httptest.NewRecorder()
		portalHandler.ServeHTTP(pRec, httptest.NewRequest(http.MethodGet, ep, nil))
		if pRec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 Portal isolation on %s, got %d", ep, pRec.Code)
		}
	}

	// Admin login
	loginReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:10317/api/login",
		strings.NewReader(`{"username":"admin","password":"AdminSecret#2026","auth_type":"local"}`))
	loginReq.RemoteAddr = "127.0.0.1:50201"
	loginReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mainHandler.ServeHTTP(rec, loginReq)
	var adminCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.DefaultSessionCookieName {
			adminCookie = c
		}
	}
	if adminCookie == nil {
		t.Fatalf("admin login failed: %d %s", rec.Code, rec.Body.String())
	}

	doAdmin := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://127.0.0.1:10317"+path, strings.NewReader(body))
		req.AddCookie(adminCookie)
		req.Header.Set("Origin", "http://127.0.0.1:10317")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rr := httptest.NewRecorder()
		mainHandler.ServeHTTP(rr, req)
		return rr
	}
	assertOK := func(method, path, body string) string {
		t.Helper()
		rr := doAdmin(method, path, body)
		if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"status":"success"`) {
			t.Fatalf("%s %s failed: code=%d body=%s", method, path, rr.Code, rr.Body.String())
		}
		return rr.Body.String()
	}

	// 2. Tasks (7) + Calendar (5)
	assertOK(http.MethodPost, "/api/tasks/config", `{"enable_notify":true}`)
	if body := assertOK(http.MethodGet, "/api/tasks/config", ""); !strings.Contains(body, `"enable_notify":true`) {
		t.Fatalf("tasks config mismatch: %s", body)
	}
	assertOK(http.MethodPost, "/api/tasks/translate", `{"original_name":"Scan Media Library","translated_name":"扫描媒体库"}`)
	assertOK(http.MethodPost, "/api/tasks/emby-scan/start", `{}`)
	assertOK(http.MethodPost, "/api/tasks/emby-scan/stop", `{}`)
	assertOK(http.MethodPut, "/api/tasks/emby-scan/triggers", `{"triggers":[{"Type":"IntervalTrigger","IntervalTicks":36000000000}]}`)
	if body := assertOK(http.MethodGet, "/api/tasks/emby-scan/triggers", ""); !strings.Contains(body, `"IntervalTrigger"`) {
		t.Fatalf("tasks triggers mismatch: %s", body)
	}

	assertOK(http.MethodPost, "/api/calendar/config", `{"calendar_cache_ttl":1800}`)
	if rr := doAdmin(http.MethodPost, "/api/calendar/notify/config", `{"notify_time":"99:99"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid HH:MM, got %d", rr.Code)
	}
	assertOK(http.MethodPost, "/api/calendar/notify/config", `{"enabled":true,"notify_time":"08:30","channels":["tg_bot"]}`)
	if body := assertOK(http.MethodGet, "/api/calendar/notify/config", ""); !strings.Contains(body, `"08:30"`) {
		t.Fatalf("calendar notify config mismatch: %s", body)
	}
	assertOK(http.MethodPost, "/api/calendar/notify/test", `{}`)
	assertOK(http.MethodPost, "/api/calendar/notify/send", `{}`)

	// 3. Downloads (11)
	if rr := doAdmin(http.MethodPost, "/api/download-center/clients", `{"name":"bad","base_url":"file:///etc/passwd"}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for SSRF URL scheme, got %d", rr.Code)
	}
	savedClientBody := assertOK(http.MethodPost, "/api/download-center/clients", `{"name":"qB-Main","client_type":"qbittorrent","base_url":"http://192.168.31.213:8080","username":"qbadmin","password":"SuperSecretQBPassword"}`)
	if strings.Contains(savedClientBody, "SuperSecretQBPassword") {
		t.Fatalf("plaintext password leaked in response: %s", savedClientBody)
	}
	var savedClient struct {
		Client struct {
			ID int64 `json:"id"`
		} `json:"client"`
	}
	_ = json.Unmarshal([]byte(savedClientBody), &savedClient)
	if savedClient.Client.ID <= 0 {
		t.Fatalf("expected positive client id: %s", savedClientBody)
	}
	if body := assertOK(http.MethodGet, "/api/download-center/clients", ""); !strings.Contains(body, `"password_set":true`) || strings.Contains(body, "SuperSecretQBPassword") {
		t.Fatalf("clients list failed masking: %s", body)
	}
	assertOK(http.MethodPost, "/api/download-center/clients/test", `{"client_type":"qbittorrent","base_url":"http://192.168.31.213:8080"}`)
	assertOK(http.MethodPost, fmt.Sprintf("/api/download-center/clients/%d", savedClient.Client.ID), `{"name":"qB-Updated"}`)
	assertOK(http.MethodGet, "/api/download-center/snapshot", "")
	assertOK(http.MethodGet, "/api/download-center/traffic", "")
	assertOK(http.MethodGet, fmt.Sprintf("/api/download-center/clients/%d/tasks/t1/detail", savedClient.Client.ID), "")
	if rr := doAdmin(http.MethodPost, "/api/download-center/tasks/action", `{"action":"exec_shell","task_ids":["t1"]}`); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid task action, got %d", rr.Code)
	}
	assertOK(http.MethodPost, "/api/download-center/tasks/action", `{"client_id":1,"action":"pause","task_ids":["t1"]}`)
	assertOK(http.MethodPost, "/api/download-center/tasks/add", `{"client_id":1,"url":"magnet:?xt=urn:btih:0123456789abcdef"}`)
	assertOK(http.MethodPost, "/api/download-center/tasks/link", `{"client_id":1,"task_id":"t1","request_id":"100:0"}`)
	assertOK(http.MethodGet, "/api/download-center/requests", "")
	assertOK(http.MethodDelete, fmt.Sprintf("/api/download-center/clients/%d", savedClient.Client.ID), "")

	// 4. Dedupe (7) — verify .strm protection!
	assertOK(http.MethodGet, "/api/dedupe/libraries", "")
	assertOK(http.MethodGet, "/api/dedupe/status", "")
	_, _ = dbMgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO dedupe_results (group_key, title, item_id, file_name, file_path, size_bytes)
		 VALUES ('g-strm', 'Dune', 'item-strm-1', 'Dune.strm', '/media/115/Dune.strm', 128)`,
	)
	if prevBody := assertOK(http.MethodPost, "/api/dedupe/delete/preview", `{"item_ids":["item-strm-1"]}`); !strings.Contains(prevBody, `"strm_protected":true`) {
		t.Fatalf("expected strm_protected:true in delete preview: %s", prevBody)
	}
	if delBody := assertOK(http.MethodPost, "/api/dedupe/delete", `{"item_ids":["item-strm-1"]}`); !strings.Contains(delBody, `"skipped_strm":1`) || !strings.Contains(delBody, `"deleted":0`) {
		t.Fatalf("expected .strm file to be strictly skipped on local delete: %s", delBody)
	}
	assertOK(http.MethodPost, "/api/dedupe/ignore", `{"group_key":"g-strm","title":"Dune"}`)
	if wl := assertOK(http.MethodGet, "/api/dedupe/whitelist", ""); !strings.Contains(wl, `"g-strm"`) {
		t.Fatalf("expected g-strm in whitelist: %s", wl)
	}
	assertOK(http.MethodPost, "/api/dedupe/whitelist/remove", `{"group_key":"g-strm"}`)

	// 5. Gaps (key lifecycle across all 35 endpoints)
	assertOK(http.MethodPost, "/api/gaps/config", `{"cache_interval_hours":6}`)
	assertOK(http.MethodGet, "/api/gaps/config", "")
	assertOK(http.MethodGet, "/api/gaps/libraries", "")
	assertOK(http.MethodPost, "/api/gaps/auto-fill/toggle", `{"series_id":"ser-1","enabled":true}`)
	assertOK(http.MethodPost, "/api/gaps/auto-fill/toggle-all", `{"enabled":true,"series_ids":["ser-1"]}`)
	assertOK(http.MethodGet, "/api/gaps/auto-fill", "")
	assertOK(http.MethodPost, "/api/gaps/scan/start", `{}`)
	assertOK(http.MethodGet, "/api/gaps/scan/progress", "")
	assertOK(http.MethodPost, "/api/gaps/scan/verify", `{}`)
	assertOK(http.MethodPost, "/api/gaps/scan/stop", `{}`)
	assertOK(http.MethodPost, "/api/gaps/scan/series/ser-1", `{}`)
	assertOK(http.MethodPost, "/api/gaps/refresh_series", `{"series_id":"ser-1"}`)
	assertOK(http.MethodPost, "/api/gaps/ignore", `{"series_id":"ser-1","series_name":"S1","season_number":1,"episode_number":2}`)
	assertOK(http.MethodPost, "/api/gaps/ignore/series", `{"series_id":"ser-2","series_name":"S2"}`)
	assertOK(http.MethodPost, "/api/gaps/ignore/batch_series", `{"items":[{"series_id":"ser-3","series_name":"S3"}]}`)
	assertOK(http.MethodGet, "/api/gaps/ignores", "")
	assertOK(http.MethodPost, "/api/gaps/unignore", `{"type":"record","id":1}`)
	assertOK(http.MethodPost, "/api/gaps/unignore/batch", `{"items":[{"type":"record","id":2}]}`)
	assertOK(http.MethodPost, "/api/gaps/ignore/delete", `{"id":"ser-3","target":"全剧集"}`)
	assertOK(http.MethodPost, "/api/gaps/ignore/batch_delete", `{"items":[{"id":"ser-2","target":"全剧集"}]}`)
	assertOK(http.MethodPost, "/api/gaps/series/ser-1/episode-group", `{"episode_source":"group","episode_group_id":"grp-1"}`)
	assertOK(http.MethodGet, "/api/gaps/series/ser-1/episode-groups", "")
	assertOK(http.MethodGet, "/api/gaps/episode-groups/grp-1/preview", "")
	assertOK(http.MethodPost, "/api/gaps/search_mp", `{"query":"Dune"}`)
	assertOK(http.MethodPost, "/api/gaps/search_hdhive", `{"query":"Dune"}`)
	assertOK(http.MethodPost, "/api/gaps/hdhive_file_preview", `{"url":"https://115.com/s/test"}`)
	assertOK(http.MethodPost, "/api/gaps/download", `{"title":"Dune"}`)
	hdBody := assertOK(http.MethodPost, "/api/gaps/download_hdhive", `{"title":"Dune"}`)
	var hdJob struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal([]byte(hdBody), &hdJob)
	assertOK(http.MethodGet, "/api/gaps/quark_job/"+hdJob.JobID, "")
	assertOK(http.MethodGet, "/api/gaps/quick-import/tmdb/1399", "")
	qiBody := assertOK(http.MethodPost, "/api/gaps/quick-import", `{"share_url":"https://115.com/s/test"}`)
	var qiJob struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal([]byte(qiBody), &qiJob)
	assertOK(http.MethodGet, "/api/gaps/quick-import/"+qiJob.JobID, "")
	assertOK(http.MethodPost, "/api/gaps/quick-import/ai/preview", `{"share_url":"https://115.com/s/test"}`)
	aiBody := assertOK(http.MethodPost, "/api/gaps/quick-import/ai/execute", `{"share_url":"https://115.com/s/test"}`)
	var aiJob struct {
		JobID string `json:"job_id"`
	}
	_ = json.Unmarshal([]byte(aiBody), &aiJob)
	assertOK(http.MethodGet, "/api/gaps/quick-import/ai/jobs/"+aiJob.JobID, "")

	// 6. Refiner (all 26 endpoints)
	assertOK(http.MethodGet, "/api/refiner/scan/status", "")
	assertOK(http.MethodGet, "/api/refiner/scan/items", "")
	assertOK(http.MethodPost, "/api/refiner/items/m1/upgrade", `{}`)
	assertOK(http.MethodGet, "/api/refiner/search/all", "")
	assertOK(http.MethodGet, "/api/refiner/search/hdhive", "")
	assertOK(http.MethodGet, "/api/refiner/search/moviepilot", "")
	if rr := doAdmin(http.MethodGet, "/api/refiner/search/invalid_src", ""); rr.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid refiner search source, got %d", rr.Code)
	}
	assertOK(http.MethodGet, "/api/refiner/download/plans", "")
	assertOK(http.MethodPost, "/api/refiner/download/moviepilot", `{"item_id":"m1"}`)
	assertOK(http.MethodPost, "/api/refiner/download/hdhive-transfer", `{"item_id":"m1"}`)
	ruleBody := assertOK(http.MethodPost, "/api/refiner/subscribe/rules", `{"name":"4K Remux Rule","enabled":true}`)
	var ruleResp struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(ruleBody), &ruleResp)
	assertOK(http.MethodGet, "/api/refiner/subscribe/rules", "")
	assertOK(http.MethodGet, fmt.Sprintf("/api/refiner/subscribe/rules/%d", ruleResp.Data.ID), "")
	assertOK(http.MethodPut, fmt.Sprintf("/api/refiner/subscribe/rules/%d", ruleResp.Data.ID), `{"name":"4K Remux Updated","enabled":true}`)
	assertOK(http.MethodPost, "/api/refiner/subscribe/run", `{}`)
	assertOK(http.MethodGet, "/api/refiner/subscribe/status", "")
	assertOK(http.MethodGet, "/api/refiner/subscribe/logs", "")
	assertOK(http.MethodGet, "/api/refiner/subscribe/reviews", "")
	assertOK(http.MethodPost, "/api/refiner/subscribe/reviews/1/approve", `{}`)
	assertOK(http.MethodPost, "/api/refiner/subscribe/reviews/1/reject", `{}`)
	assertOK(http.MethodPost, "/api/refiner/subscribe/reviews/1/ignore", `{}`)
	assertOK(http.MethodPost, "/api/refiner/subscribe/reviews/batch-approve", `{"review_ids":[1,2]}`)
	assertOK(http.MethodDelete, "/api/refiner/subscribe/reviews", "")
	assertOK(http.MethodGet, "/api/refiner/subscribe/history", "")
	assertOK(http.MethodPost, "/api/refiner/subscribe/history/m1/download", `{}`)
	assertOK(http.MethodDelete, "/api/refiner/subscribe/history/m1", "")
	assertOK(http.MethodDelete, fmt.Sprintf("/api/refiner/subscribe/rules/%d", ruleResp.Data.ID), "")
}
