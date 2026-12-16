package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAuthenticPluginConfigSchemasAndHideConfig(t *testing.T) {
	mgr := openTestDB(t)
	svc := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	// Verify hide_config for emby_restart, hdhive, user_backup.
	listRec := doJSONReq(t, r, http.MethodGet, "/api/plugins", nil)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/plugins status=%d", listRec.Code)
	}
	var listResp struct {
		Status string             `json:"status"`
		Data   []PluginDefinition `json:"data"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("decode plugins: %v", err)
	}
	hideExpected := map[string]bool{
		"emby_restart": true,
		"hdhive":       true,
		"user_backup":  true,
	}
	for _, p := range listResp.Data {
		if wantHide, ok := hideExpected[p.ID]; ok {
			if p.Panel == nil || p.Panel.HideConfig != wantHide {
				t.Fatalf("plugin %s expected Panel.HideConfig=%v, got %+v", p.ID, wantHide, p.Panel)
			}
		} else if p.Panel != nil && p.Panel.HideConfig {
			t.Fatalf("plugin %s should not set HideConfig=true", p.ID)
		}
	}

	// Verify exact authentic legacy schema field keys for all 13 plugins.
	expectedKeys := map[string][]string{
		"auto_expire":        {"remind_days", "notify_admin", "check_interval", "auto_clean_deleted", "notify_enabled"},
		"cloud115":           {"cookie", "folders", "offline_folders", "auto_offline", "notify_enabled"},
		"emby_restart":       {},
		"hdhive":             {},
		"keep_alive":         {"check_range", "min_hours", "min_days", "action", "whitelist", "auto_whitelist_permanent", "schedule_mode", "check_day", "check_hour", "cron_expression", "notify_enabled"},
		"metadata_translate": {"api_key"},
		"notify_template":    {"style", "playback_start", "playback_stop", "library_new_episode", "library_new_item", "transfer_complete", "notify_enabled"},
		"quark115":           {"quark_cookie", "cloud_root", "staging_dir", "segment_mb", "parallel", "upload_timeout_min", "cleanup_quark"},
		"smart_collections":  {"sync_interval", "auto_sync"},
		"temp_account":       {"password_length", "notify_enabled"},
		"tg_channel_monitor": {"channels", "interval_minutes", "proxy", "enable_115", "enable_quark", "prefer_115", "auto_new_enabled", "enable_wash", "auto_ingest", "initial_limit"},
		"user_backup":        {},
		"view_report":        {"top_users_limit", "top_content_limit", "exclude_types", "exclude_libraries"},
	}

	for pid, wantKeys := range expectedKeys {
		rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/"+pid+"/config", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/plugins/%s/config status=%d body=%s", pid, rec.Code, rec.Body.String())
		}
		var resp struct {
			Status string `json:"status"`
			Data   struct {
				Schema []map[string]any `json:"schema"`
				Values map[string]any   `json:"values"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode %s config: %v", pid, err)
		}
		if resp.Status != "success" {
			t.Fatalf("%s status=%q", pid, resp.Status)
		}
		if len(resp.Data.Schema) != len(wantKeys) {
			t.Fatalf("%s schema len=%d, want %d: %+v", pid, len(resp.Data.Schema), len(wantKeys), resp.Data.Schema)
		}
		for i, wk := range wantKeys {
			if gotKey, _ := resp.Data.Schema[i]["key"].(string); gotKey != wk {
				t.Fatalf("%s schema[%d].key=%q, want %q", pid, i, gotKey, wk)
			}
		}

		if pid == "notify_template" {
			styleOpts, _ := resp.Data.Schema[0]["options"].([]any)
			if len(styleOpts) != 6 {
				t.Fatalf("notify_template style options len=%d, want 6", len(styleOpts))
			}
			varGroups, _ := resp.Data.Schema[5]["variable_groups"].([]any)
			if len(varGroups) == 0 {
				t.Fatalf("notify_template transfer_complete missing variable_groups")
			}
		}
		if pid == "view_report" {
			excludeOpts, _ := resp.Data.Schema[2]["options"].([]any)
			if len(excludeOpts) != 6 {
				t.Fatalf("view_report exclude_types options len=%d, want 6", len(excludeOpts))
			}
			if resp.Data.Schema[3]["type"] != "multiselect" {
				t.Fatalf("view_report exclude_libraries type=%v, want multiselect", resp.Data.Schema[3]["type"])
			}
		}
	}
}

func TestPluginConfig_PreservesPluginStateKeysAndAll15Secrets(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()

	// Pre-seed legacy plugin_state with custom key + secret before EnsureSchema runs.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS plugin_state (
			plugin_id TEXT PRIMARY KEY,
			enabled INTEGER NOT NULL DEFAULT 0,
			config TEXT NOT NULL DEFAULT '{}'
		);
		INSERT INTO plugin_state (plugin_id, enabled, config)
		VALUES ('cloud115', 1, '{"legacy_custom_key":"keep-me","folders":"电影:12345","cookie":"legacy_cookie_secret_999"}');
	`); err != nil {
		t.Fatalf("seed legacy plugin_state: %v", err)
	}

	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("super-secret-master-key-32-bytes!!")),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	r := svc.Routes()

	// GET preserves legacy_custom_key and masks cookie.
	getRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/cloud115/config", nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET cloud115 config failed: %d %s", getRec.Code, getRec.Body.String())
	}
	if strings.Contains(getRec.Body.String(), "legacy_cookie_secret_999") {
		t.Fatalf("GET cloud115 config leaked plaintext cookie: %s", getRec.Body.String())
	}
	if !strings.Contains(getRec.Body.String(), `"legacy_custom_key":"keep-me"`) {
		t.Fatalf("GET cloud115 config dropped legacy_custom_key: %s", getRec.Body.String())
	}

	// Saving an unrelated key with blank/masked cookie preserves BOTH cookie and legacy_custom_key.
	saveRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/cloud115/config", map[string]any{
		"cookie":       "****",
		"auto_offline": true,
	})
	if saveRec.Code != http.StatusOK {
		t.Fatalf("POST cloud115 config failed: %d %s", saveRec.Code, saveRec.Body.String())
	}
	raw, err := svc.store.getRawConfig(ctx, "cloud115")
	if err != nil {
		t.Fatalf("getRawConfig: %v", err)
	}
	if raw.Config["legacy_custom_key"] != "keep-me" {
		t.Fatalf("expected legacy_custom_key preserved, got %#v", raw.Config["legacy_custom_key"])
	}
	if plain, ok := svc.cipher.decrypt(raw.Config["cookie"].(string)); !ok || plain != "legacy_cookie_secret_999" {
		t.Fatalf("expected legacy cookie preserved, got plain=%q ok=%v", plain, ok)
	}

	// Verify ALL 15 required secret keys are masked on GET and preserved on blank/"***"/"****" submit.
	allSecrets := []string{
		"cookie", "quark_cookie", "api_key", "llm_api_key", "webdav_password",
		"access_token", "refresh_token", "client_secret", "bot_token", "api_hash",
		"session_string", "default_password", "webhook_token", "cookie_115", "cms_token",
	}
	payload := map[string]any{"custom_note": "ok"}
	for _, k := range allSecrets {
		payload[k] = "secret_val_" + k + "_1234"
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/quark115/config", payload); rec.Code != http.StatusOK {
		t.Fatalf("save 15 secrets failed: %d %s", rec.Code, rec.Body.String())
	}
	checkRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/quark115/config", nil)
	bodyStr := checkRec.Body.String()
	for _, k := range allSecrets {
		if strings.Contains(bodyStr, "secret_val_"+k+"_1234") {
			t.Fatalf("secret %s leaked in GET config response", k)
		}
		if !strings.Contains(bodyStr, `"has_`+k+`":true`) {
			t.Fatalf("missing has_%s=true in GET config response", k)
		}
	}
	// Submit blanks & masks and verify none are overwritten.
	maskedUpdate := map[string]any{"custom_note": "updated"}
	for i, k := range allSecrets {
		switch i % 3 {
		case 0:
			maskedUpdate[k] = ""
		case 1:
			maskedUpdate[k] = "***"
		default:
			maskedUpdate[k] = "****"
		}
	}
	if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/quark115/config", maskedUpdate); rec.Code != http.StatusOK {
		t.Fatalf("masked update failed: %d %s", rec.Code, rec.Body.String())
	}
	rawQ, err := svc.store.getRawConfig(ctx, "quark115")
	if err != nil {
		t.Fatalf("getRawConfig quark115: %v", err)
	}
	for _, k := range allSecrets {
		stored, _ := rawQ.Config[k].(string)
		plain, ok := svc.cipher.decrypt(stored)
		if !ok || plain != "secret_val_"+k+"_1234" {
			t.Fatalf("secret %s was overwritten or lost: plain=%q ok=%v", k, plain, ok)
		}
	}
}

func TestMetadataTranslate_FullLifecycle_SQLiteAndMemory(t *testing.T) {
	for _, useSQLite := range []bool{true, false} {
		name := "memory"
		if useSQLite {
			name = "sqlite"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			opts := []Option{
				WithSecretKey([]byte("mt-test-key-32-bytes-long-enough")),
				WithDryRun(true),
			}
			if useSQLite {
				mgr := openTestDB(t)
				opts = append(opts, WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
			}
			svc := NewService(opts...)
			if err := svc.EnsureSchema(ctx); err != nil {
				t.Fatalf("EnsureSchema: %v", err)
			}
			r := svc.Routes()

			// 1. GET settings
			rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/metadata_translate/settings", nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"key_configured":false`) {
				t.Fatalf("GET settings unexpected: %d %s", rec.Code, rec.Body.String())
			}

			// 2. POST settings with api_key -> saved encrypted, never echoed
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/metadata_translate/settings", map[string]any{
				"base_url":                 "https://axon.example.com/v1",
				"model":                    "MiniMax-M2",
				"api_key":                  "axon-secret-key-9876",
				"glossary":                 "Dune=沙丘",
				"auto_run":                 true,
				"translate_episode_titles": true,
				"libraries":                []string{"lib1"},
			})
			if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "axon-secret-key-9876") || !strings.Contains(rec.Body.String(), `"key_configured":true`) {
				t.Fatalf("POST settings unexpected: %d %s", rec.Code, rec.Body.String())
			}

			// 3. POST settings with blank api_key preserves saved secret
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/metadata_translate/settings", map[string]any{
				"base_url": "https://axon.example.com/v1",
				"model":    "MiniMax-M2",
				"api_key":  "",
			})
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"key_configured":true`) {
				t.Fatalf("POST settings blank key lost secret: %d %s", rec.Code, rec.Body.String())
			}

			// 4. POST test
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/metadata_translate/test", map[string]any{})
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"models"`) {
				t.Fatalf("POST test unexpected: %d %s", rec.Code, rec.Body.String())
			}

			// 5. POST preview/{id}
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/metadata_translate/preview/12345", map[string]any{})
			if rec.Code != http.StatusOK {
				t.Fatalf("POST preview failed: %d %s", rec.Code, rec.Body.String())
			}
			var prev metadataTranslateRecord
			if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil || prev.ID <= 0 || prev.Status != "preview" || prev.ItemID != "12345" {
				t.Fatalf("unexpected preview record: err=%v rec=%+v", err, prev)
			}

			// 6. POST apply/{id}
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/metadata_translate/apply/1", map[string]any{})
			if rec.Code != http.StatusOK {
				t.Fatalf("POST apply failed: %d %s", rec.Code, rec.Body.String())
			}
			var applied metadataTranslateRecord
			if err := json.Unmarshal(rec.Body.Bytes(), &applied); err != nil || applied.Status != "applied" || applied.Message == "" {
				t.Fatalf("unexpected applied record: err=%v rec=%+v", err, applied)
			}

			// 7. GET history + GET history/{id} + DELETE history/{id}
			rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/metadata_translate/history?limit=25&status=applied&query=12345", nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"total":1`) {
				t.Fatalf("GET history unexpected: %d %s", rec.Code, rec.Body.String())
			}
			rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/metadata_translate/history/1", nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"readback_available":true`) {
				t.Fatalf("GET history/1 unexpected: %d %s", rec.Code, rec.Body.String())
			}
			rec = doJSONReq(t, r, http.MethodDelete, "/api/plugins/metadata_translate/history/1", nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":1`) {
				t.Fatalf("DELETE history/1 unexpected: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestPanelResponseShapes_All11Panels(t *testing.T) {
	mgr := openTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	userDir := &fakeUserDir{
		users: []ManagedUser{
			{UserID: "u-soon", Username: "Alice", Enabled: true, ExpiresAt: now.Add(48 * time.Hour)},
			{UserID: "u-later", Username: "Bob", Enabled: true, ExpiresAt: now.Add(20 * 24 * time.Hour)},
		},
	}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("panel-test-secret-key-32-bytes!!")),
		WithClock(func() time.Time { return now }),
		WithDryRun(true),
		WithBackupDir(t.TempDir()),
		WithUserDirectory(userDir),
		WithQuarkClient(&fakeQuark{}),
		WithCloud115Client(&fakeCloud115{}),
		WithHDHiveClient(&fakeHDHive{}),
		WithEmbyRestarter(&fakeEmbyRestarter{}),
		WithCollectionSyncer(&fakeCollectionSyncer{}),
	)
	if err := svc.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	// Seed media_gaps for quark115 /series test
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS media_gaps (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			series_id TEXT, series_name TEXT, library_name TEXT, year INTEGER,
			season_number INTEGER, episode_number INTEGER, status TEXT DEFAULT 'missing'
		);
		INSERT INTO media_gaps (series_id, series_name, library_name, year, season_number, episode_number)
		VALUES ('s1', 'Severance', '剧集', 2022, 2, 3), ('s1', 'Severance', '剧集', 2022, 2, 4);
	`); err != nil {
		t.Fatalf("seed media_gaps: %v", err)
	}

	r := svc.Routes()

	// 1. auto_expire: days query param, data array with name/expire/is_deleted, clean_deleted data.cleaned, check_now data.count
	rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/auto_expire/expiring_users?days=3", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("auto_expire/expiring_users: %d %s", rec.Code, rec.Body.String())
	}
	var aeExp struct {
		Status string           `json:"status"`
		Data   []map[string]any `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &aeExp)
	if aeExp.Status != "success" || len(aeExp.Data) != 1 || aeExp.Data[0]["name"] != "Alice" || aeExp.Data[0]["expire"] == "" {
		t.Fatalf("unexpected auto_expire expiring_users: %s", rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/auto_expire/clean_deleted", nil)
	if !strings.Contains(rec.Body.String(), `"data":{"cleaned":0`) {
		t.Fatalf("auto_expire/clean_deleted missing data.cleaned: %s", rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/auto_expire/check_now", nil)
	if !strings.Contains(rec.Body.String(), `"data":{`) || !strings.Contains(rec.Body.String(), `"count":1`) {
		t.Fatalf("auto_expire/check_now missing data.count: %s", rec.Body.String())
	}

	// 2. emby_restart: success:true + data.last_restart + history data[].time + cron_explain?expr=
	rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/emby_restart/restart_single", map[string]any{"index": "0"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("emby_restart/restart_single failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/emby_restart/status", nil)
	if !strings.Contains(rec.Body.String(), `"success":true`) || !strings.Contains(rec.Body.String(), `"last_restart"`) {
		t.Fatalf("emby_restart/status missing success/last_restart: %s", rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/emby_restart/history", nil)
	if !strings.Contains(rec.Body.String(), `"success":true`) || !strings.Contains(rec.Body.String(), `"time":`) {
		t.Fatalf("emby_restart/history missing success/time: %s", rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/emby_restart/cron_explain?expr=0+4+*+*+*", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) || !strings.Contains(rec.Body.String(), `"description":`) {
		t.Fatalf("emby_restart/cron_explain?expr failed: %d %s", rec.Code, rec.Body.String())
	}

	// 3. hdhive: dashboard data.settings + numeric account_id checkin
	rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/dashboard", nil)
	if !strings.Contains(rec.Body.String(), `"settings":{`) || !strings.Contains(rec.Body.String(), `"refreshing":[]`) {
		t.Fatalf("hdhive/dashboard missing settings/refreshing: %s", rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/checkin", map[string]any{"account_id": 1, "is_gambler": true})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"mode":"gambler"`) || !strings.Contains(rec.Body.String(), `"data":{`) {
		t.Fatalf("hdhive/checkin numeric account_id failed: %d %s", rec.Code, rec.Body.String())
	}

	// 4. keep_alive: stats total_disabled/month_violations, violations pagination/month_list, check_now data
	rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/keep_alive/stats", nil)
	if !strings.Contains(rec.Body.String(), `"total_disabled"`) || !strings.Contains(rec.Body.String(), `"month_violations"`) {
		t.Fatalf("keep_alive/stats missing keys: %s", rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/keep_alive/violations", nil)
	if !strings.Contains(rec.Body.String(), `"month_list"`) || !strings.Contains(rec.Body.String(), `"total_pages"`) {
		t.Fatalf("keep_alive/violations missing month_list/pagination: %s", rec.Body.String())
	}
	rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/keep_alive/check_now", map[string]any{"check_range": "this_month"})
	if !strings.Contains(rec.Body.String(), `"range_label":"本月"`) || !strings.Contains(rec.Body.String(), `"violations":[]`) {
		t.Fatalf("keep_alive/check_now missing data fields: %s", rec.Body.String())
	}

	// 5. notify_template: template_text + single-brace preview
	rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/notify_template/preview", map[string]any{
		"template_key":  "transfer_complete",
		"template_text": "{media_icon} {title} ({year})",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"preview":"🎬 沙丘 2 (Dune: Part Two) (2024)"`) {
		t.Fatalf("notify_template/preview unexpected: %d %s", rec.Code, rec.Body.String())
	}

	// 5b. notify_template: library card template with new card tokens + raw expandable overview block.
	rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/notify_template/preview", map[string]any{
		"template_key":  "library_new_item",
		"template_text": "<b>✅ 入库完成 · {card_title}</b>\n{divider_line}\n{rating_line}\n{genre_line}\n{meta_line}\n{overview_block}",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("notify_template/preview library card status unexpected: %d %s", rec.Code, rec.Body.String())
	}
	var prevResp struct {
		Preview string `json:"preview"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prevResp); err != nil {
		t.Fatalf("notify_template/preview library card decode: %v body=%s", err, rec.Body.String())
	}
	for _, want := range []string{
		"<b>✅ 入库完成 · 沙丘 2 (Dune: Part Two) (2024)</b>",
		"━━━━━━━━━━━━━━",
		"⭐ 评分：8.6 / 10",
		"🎭 类型：科幻 / 冒险",
		"📚 媒体库：4K 电影库",
		"<b>📖 简介</b>\n<blockquote expandable>保罗·厄崔迪与弗雷曼人联手",
	} {
		if !strings.Contains(prevResp.Preview, want) {
			t.Errorf("notify_template/preview library card missing %q\ngot:\n%s", want, prevResp.Preview)
		}
	}
	// 5c. episode template populates episode_line/file_line.
	rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/notify_template/preview", map[string]any{
		"template_key":  "library_new_episode",
		"template_text": "{card_title}\n{episode_line}\n{file_line}",
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "S02E01-S02E03") || !strings.Contains(rec.Body.String(), "3 个") {
		t.Fatalf("notify_template/preview episode card unexpected: %d %s", rec.Code, rec.Body.String())
	}

	// 6. quark115: status pills, qr create/poll/image, series, parse with {share}, jobs items
	rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/quark115/status", nil)
	if !strings.Contains(rec.Body.String(), `"cookie_configured"`) || !strings.Contains(rec.Body.String(), `"worker_alive":true`) {
		t.Fatalf("quark115/status missing panel fields: %s", rec.Body.String())
	}
	qrCreate := doJSONReq(t, r, http.MethodPost, "/api/plugins/quark115/qr", nil)
	if qrCreate.Code != http.StatusOK {
		t.Fatalf("POST quark115/qr failed: %d %s", qrCreate.Code, qrCreate.Body.String())
	}
	var qrResp struct {
		Token  string `json:"token"`
		Status string `json:"status"`
	}
	_ = json.Unmarshal(qrCreate.Body.Bytes(), &qrResp)
	if qrResp.Token == "" || qrResp.Status != "pending" {
		t.Fatalf("unexpected qr create response: %s", qrCreate.Body.String())
	}
	qrPoll := doJSONReq(t, r, http.MethodGet, "/api/plugins/quark115/qr/"+qrResp.Token, nil)
	if qrPoll.Code != http.StatusOK || !strings.Contains(qrPoll.Body.String(), `"status":"pending"`) {
		t.Fatalf("GET quark115/qr/{token} failed: %d %s", qrPoll.Code, qrPoll.Body.String())
	}
	qrImg := httptest.NewRecorder()
	r.ServeHTTP(qrImg, httptest.NewRequest(http.MethodGet, "/api/plugins/quark115/qr/"+qrResp.Token+"/image", nil))
	if qrImg.Code != http.StatusOK || qrImg.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("GET quark115/qr/{token}/image failed: %d", qrImg.Code)
	}
	serRec := doJSONReq(t, r, http.MethodGet, "/api/plugins/quark115/series", nil)
	if serRec.Code != http.StatusOK || !strings.Contains(serRec.Body.String(), `"gap_count":2`) {
		t.Fatalf("GET quark115/series unexpected: %d %s", serRec.Code, serRec.Body.String())
	}
	parseRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/quark115/parse", map[string]any{"share": "https://pan.quark.cn/s/abc123"})
	if parseRec.Code != http.StatusOK || !strings.Contains(parseRec.Body.String(), `"files":[`) {
		t.Fatalf("POST quark115/parse unexpected: %d %s", parseRec.Code, parseRec.Body.String())
	}
	jobRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/quark115/jobs", map[string]any{"share_url": "https://pan.quark.cn/s/abc123", "series_id": "s1"})
	if jobRec.Code != http.StatusOK || !strings.Contains(jobRec.Body.String(), `"id":"qk-`) {
		t.Fatalf("POST quark115/jobs unexpected: %d %s", jobRec.Code, jobRec.Body.String())
	}
	jobsList := doJSONReq(t, r, http.MethodGet, "/api/plugins/quark115/jobs", nil)
	if jobsList.Code != http.StatusOK || !strings.Contains(jobsList.Body.String(), `"items":[`) {
		t.Fatalf("GET quark115/jobs missing items: %d %s", jobsList.Code, jobsList.Body.String())
	}

	// 7. smart_collections: is_enabled create + collections data + logs status/action
	scRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/smart_collections/collection", map[string]any{
		"name":        "High Rated",
		"source_type": "tmdb_movie_top_rated",
		"min_rating":  8.0,
		"is_enabled":  true,
	})
	if scRec.Code != http.StatusOK || !strings.Contains(scRec.Body.String(), `"is_enabled":true`) {
		t.Fatalf("POST smart_collections/collection failed: %d %s", scRec.Code, scRec.Body.String())
	}
	scList := doJSONReq(t, r, http.MethodGet, "/api/plugins/smart_collections/collections", nil)
	if !strings.Contains(scList.Body.String(), `"data":[`) || !strings.Contains(scList.Body.String(), `"item_count":0`) {
		t.Fatalf("GET smart_collections/collections missing data/item_count: %s", scList.Body.String())
	}
	scLogs := doJSONReq(t, r, http.MethodGet, "/api/plugins/smart_collections/logs?limit=10", nil)
	if scLogs.Code != http.StatusOK || !strings.Contains(scLogs.Body.String(), `"action":`) {
		t.Fatalf("GET smart_collections/logs unexpected: %d %s", scLogs.Code, scLogs.Body.String())
	}

	// 8. tg_channel_monitor: status settings/summary, channels items, records items, logs items
	tgStatus := doJSONReq(t, r, http.MethodGet, "/api/plugins/tg_channel_monitor/status", nil)
	if !strings.Contains(tgStatus.Body.String(), `"worker_alive":true`) || !strings.Contains(tgStatus.Body.String(), `"by_status":{`) {
		t.Fatalf("tg_channel_monitor/status missing fields: %s", tgStatus.Body.String())
	}
	tgChans := doJSONReq(t, r, http.MethodGet, "/api/plugins/tg_channel_monitor/channels", nil)
	if !strings.Contains(tgChans.Body.String(), `"items":[`) {
		t.Fatalf("tg_channel_monitor/channels missing items: %s", tgChans.Body.String())
	}
	tgRecs := doJSONReq(t, r, http.MethodGet, "/api/plugins/tg_channel_monitor/records", nil)
	if !strings.Contains(tgRecs.Body.String(), `"items":[`) {
		t.Fatalf("tg_channel_monitor/records missing items: %s", tgRecs.Body.String())
	}
	tgLogs := doJSONReq(t, r, http.MethodGet, "/api/plugins/tg_channel_monitor/logs", nil)
	if !strings.Contains(tgLogs.Body.String(), `"items":[`) {
		t.Fatalf("tg_channel_monitor/logs missing items: %s", tgLogs.Body.String())
	}

	// 9. user_backup: GET/POST config, create data.filename/size, list data[].size, upload data.temp_filename, preview data.diffs
	ubCfgSave := doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/config", map[string]any{
		"backup_interval": "daily",
		"backup_time":     "04:00",
		"keep_count":      7,
		"webdav_enabled":  true,
		"webdav_url":      "https://dav.example.com",
		"webdav_user":     "u1",
		"webdav_password": "secret-webdav-password",
	})
	if ubCfgSave.Code != http.StatusOK || strings.Contains(ubCfgSave.Body.String(), "secret-webdav-password") {
		t.Fatalf("POST user_backup/config failed: %d %s", ubCfgSave.Code, ubCfgSave.Body.String())
	}
	ubCfgGet := doJSONReq(t, r, http.MethodGet, "/api/plugins/user_backup/config", nil)
	if ubCfgGet.Code != http.StatusOK || !strings.Contains(ubCfgGet.Body.String(), `"schema":[]`) || !strings.Contains(ubCfgGet.Body.String(), `"backup_interval":"daily"`) {
		t.Fatalf("GET user_backup/config unexpected: %d %s", ubCfgGet.Code, ubCfgGet.Body.String())
	}
	ubCreate := doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/create", nil)
	if ubCreate.Code != http.StatusOK || !strings.Contains(ubCreate.Body.String(), `"data":{`) || !strings.Contains(ubCreate.Body.String(), `"webdav_uploaded":false`) {
		t.Fatalf("POST user_backup/create unexpected: %d %s", ubCreate.Code, ubCreate.Body.String())
	}
	ubList := doJSONReq(t, r, http.MethodGet, "/api/plugins/user_backup/list", nil)
	if !strings.Contains(ubList.Body.String(), `"data":[`) || !strings.Contains(ubList.Body.String(), `"size":`) {
		t.Fatalf("GET user_backup/list unexpected: %s", ubList.Body.String())
	}
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, _ := mw.CreateFormFile("file", "upload_test.json")
	_, _ = fw.Write([]byte(`{"users":[{"user_id":"u1","username":"Alice"}]}`))
	_ = mw.Close()
	upReq := httptest.NewRequest(http.MethodPost, "/api/plugins/user_backup/upload", &mpBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	r.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK || !strings.Contains(upRec.Body.String(), `"temp_filename":"upload_test.json"`) || !strings.Contains(upRec.Body.String(), `"restore_fields":[`) {
		t.Fatalf("POST user_backup/upload unexpected: %d %s", upRec.Code, upRec.Body.String())
	}
	prevRec := doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/preview", map[string]any{"filename": "upload_test.json"})
	if prevRec.Code != http.StatusOK || !strings.Contains(prevRec.Body.String(), `"diff_count":0`) {
		t.Fatalf("POST user_backup/preview unexpected: %d %s", prevRec.Code, prevRec.Body.String())
	}

	// 10. view_report: report_config data.values with prefixed keys, preview success + data.text, send success:true
	vrSave := doJSONReq(t, r, http.MethodPost, "/api/plugins/view_report/report_config/daily", map[string]any{
		"daily_enabled": true,
		"daily_theme":   "waterfall",
		"daily_cron":    "30 8 * * *",
	})
	if vrSave.Code != http.StatusOK || !strings.Contains(vrSave.Body.String(), `"daily_theme":"waterfall"`) {
		t.Fatalf("POST view_report/report_config/daily unexpected: %d %s", vrSave.Code, vrSave.Body.String())
	}
	vrGet := doJSONReq(t, r, http.MethodGet, "/api/plugins/view_report/report_config/daily", nil)
	if !strings.Contains(vrGet.Body.String(), `"values":{`) || !strings.Contains(vrGet.Body.String(), `"daily_theme":"waterfall"`) {
		t.Fatalf("GET view_report/report_config/daily unexpected: %s", vrGet.Body.String())
	}
	vrPrev := doJSONReq(t, r, http.MethodGet, "/api/plugins/view_report/preview/daily", nil)
	if !strings.Contains(vrPrev.Body.String(), `"success":true`) || !strings.Contains(vrPrev.Body.String(), `"text":`) {
		t.Fatalf("GET view_report/preview/daily unexpected: %s", vrPrev.Body.String())
	}
	vrSend := doJSONReq(t, r, http.MethodPost, "/api/plugins/view_report/send/daily", nil)
	if !strings.Contains(vrSend.Body.String(), `"success":true`) {
		t.Fatalf("POST view_report/send/daily missing success:true: %s", vrSend.Body.String())
	}
}
