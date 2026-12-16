package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/platform/db"
	"mediahub-go/migrations"
)

func openTestMediaHubDB(t *testing.T) *db.SQLiteDB {
	t.Helper()
	mgr, err := db.Open(context.Background(), db.Options{
		DataDir:             t.TempDir(),
		MediaHubMigrations:  migrations.MediaHubFS(),
		TelemetryMigrations: migrations.TelemetryFS(),
	})
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr.MediaHub
}

func newCompatRouter(svc *Service) chi.Router {
	r := chi.NewRouter()
	svc.MountInboxRoutes(r)
	return r
}

func TestNotifyRulesCompatSQLiteAndMemory(t *testing.T) {
	modes := []struct {
		name      string
		useSQLite bool
	}{
		{name: "sqlite", useSQLite: true},
		{name: "memory", useSQLite: false},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			var mhDB *db.SQLiteDB
			if tc.useSQLite {
				mhDB = openTestMediaHubDB(t)
				_, err := mhDB.Writer.ExecContext(context.Background(), `
					CREATE TABLE IF NOT EXISTS local_users (
						id INTEGER PRIMARY KEY AUTOINCREMENT,
						username TEXT NOT NULL,
						nickname TEXT DEFAULT ''
					);
					INSERT INTO local_users (username, nickname) VALUES ('alice', 'Alice Display');
					INSERT INTO local_users (username, nickname) VALUES ('bob', '');
				`)
				if err != nil {
					t.Fatalf("seed local_users: %v", err)
				}
			}

			svc := NewEngine(Config{DryRun: true}, Dependencies{MediaHub: mhDB})
			defer func() { _ = svc.Close(context.Background()) }()
			r := newCompatRouter(svc)

			// 1. GET /api/notify/types
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notify/types", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/notify/types status=%d body=%s", rec.Code, rec.Body.String())
			}
			var typesResp struct {
				Status   string             `json:"status"`
				Success  bool               `json:"success"`
				Data     []NotifyTypeDef    `json:"data"`
				Channels []ChannelOptionDef `json:"channels"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &typesResp); err != nil {
				t.Fatalf("unmarshal types: %v", err)
			}
			if typesResp.Status != "success" || !typesResp.Success || len(typesResp.Data) < 10 || len(typesResp.Channels) != 4 {
				t.Fatalf("unexpected types response: %+v", typesResp)
			}

			// 2. GET /api/notify/rules (defaults)
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notify/rules", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/notify/rules status=%d", rec.Code)
			}
			var rulesResp struct {
				Status string                     `json:"status"`
				Data   map[string]NotifyRuleEntry `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &rulesResp); err != nil {
				t.Fatalf("unmarshal rules: %v", err)
			}
			if rulesResp.Status != "success" || rulesResp.Data["request_new"].Enabled != 1 {
				t.Fatalf("expected default request_new rule enabled, got %+v", rulesResp.Data["request_new"])
			}

			// 3. POST /api/notify/rules (mixed boolean & integer enabled values)
			saveRulesBody := `{
				"rules": {
					"request_new": {"enabled": false, "channels": ["wecom", "web"]},
					"user_register": {"notify_type": "user_register", "notify_name": "用户注册通知", "enabled": 1, "channels": ["tg_bot"]}
				}
			}`
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/notify/rules", strings.NewReader(saveRulesBody)))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST /api/notify/rules status=%d body=%s", rec.Code, rec.Body.String())
			}

			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notify/rules", nil))
			if err := json.Unmarshal(rec.Body.Bytes(), &rulesResp); err != nil {
				t.Fatalf("unmarshal updated rules: %v", err)
			}
			if rulesResp.Data["request_new"].Enabled != 0 || len(rulesResp.Data["request_new"].Channels) != 2 {
				t.Fatalf("request_new did not persist: %+v", rulesResp.Data["request_new"])
			}
			if rulesResp.Data["user_register"].Enabled != 1 || rulesResp.Data["user_register"].NotifyName != "用户注册通知" {
				t.Fatalf("user_register did not persist: %+v", rulesResp.Data["user_register"])
			}

			// 4. POST /api/notify/channels_config (secret masking + placeholder preservation)
			secretToken := "123456789:AAFakeSecretTelegramBotTokenXYZ"
			secretWebhook := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=super-secret-wecom-key"
			chPayload := map[string]any{
				"tg_bot": map[string]any{
					"enabled": true,
					"token":   secretToken,
					"chat_id": "-100123456",
				},
				"tg_channels": []map[string]any{
					{"chat_id": "-100987654", "platform": "tg", "notify_types": []string{"movie", "series"}},
				},
				"wecom": map[string]any{
					"enabled": true,
					"webhook": secretWebhook,
				},
			}
			rawCh, _ := json.Marshal(chPayload)
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/notify/channels_config", bytes.NewReader(rawCh)))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST /api/notify/channels_config status=%d body=%s", rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), secretToken) || strings.Contains(rec.Body.String(), "super-secret-wecom-key") {
				t.Fatalf("plaintext secret leaked in POST response: %s", rec.Body.String())
			}

			// 5. GET /api/notify/channels_config
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notify/channels_config", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/notify/channels_config status=%d", rec.Code)
			}
			if strings.Contains(rec.Body.String(), secretToken) || strings.Contains(rec.Body.String(), "super-secret-wecom-key") {
				t.Fatalf("plaintext secret leaked in GET response: %s", rec.Body.String())
			}
			var chResp struct {
				Status string         `json:"status"`
				Data   ChannelsConfig `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &chResp); err != nil {
				t.Fatalf("unmarshal channels_config: %v", err)
			}
			if !chResp.Data.TGBot.Enabled || !chResp.Data.TGBot.HasToken || !strings.Contains(chResp.Data.TGBot.Token, "****") {
				t.Fatalf("unexpected tg_bot sanitized config: %+v", chResp.Data.TGBot)
			}
			if !chResp.Data.WeCom.Enabled || !chResp.Data.WeCom.HasWebhook || !strings.Contains(chResp.Data.WeCom.Webhook, "****") {
				t.Fatalf("unexpected wecom sanitized config: %+v", chResp.Data.WeCom)
			}
			if len(chResp.Data.TGChannels) != 1 || chResp.Data.TGChannels[0].ChatID != "-100987654" {
				t.Fatalf("unexpected tg_channels: %+v", chResp.Data.TGChannels)
			}

			// Submitting placeholder "***" must preserve existing secret!
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/notify/channels_config", strings.NewReader(`{
				"tg_bot": {"enabled": true, "token": "***", "chat_id": "-100123456"},
				"wecom": {"enabled": true, "webhook": "****"}
			}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("placeholder update failed: %d", rec.Code)
			}
			stored, err := svc.loadStoredChannelsConfig(context.Background())
			if err != nil {
				t.Fatalf("loadStoredChannelsConfig: %v", err)
			}
			if stored.TGBotToken != secretToken || stored.WeComWebhook != secretWebhook {
				t.Fatalf("placeholder overwrote stored secrets! token=%q webhook=%q", stored.TGBotToken, stored.WeComWebhook)
			}

			// 6. GET /api/notify_rules/users
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notify_rules/users", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/notify_rules/users status=%d", rec.Code)
			}
			var usersResp struct {
				Status  string           `json:"status"`
				Success bool             `json:"success"`
				Data    []NotifyRuleUser `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &usersResp); err != nil {
				t.Fatalf("unmarshal users: %v", err)
			}
			if !usersResp.Success || usersResp.Status != "success" {
				t.Fatalf("unexpected users response: %+v", usersResp)
			}
			if tc.useSQLite && len(usersResp.Data) != 2 {
				t.Fatalf("expected 2 users from sqlite, got %+v", usersResp.Data)
			}

			// 7. POST /api/notify_rules/mutes & 8. GET /api/notify_rules/mutes
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/notify_rules/mutes", strings.NewReader(`{
				"playback": ["u1", "u2", "u1"],
				"login": ["u3"]
			}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("POST /api/notify_rules/mutes status=%d body=%s", rec.Code, rec.Body.String())
			}

			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/notify_rules/mutes", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /api/notify_rules/mutes status=%d", rec.Code)
			}
			var mutesResp struct {
				Status  string             `json:"status"`
				Success bool               `json:"success"`
				Data    NotifyMutesPayload `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &mutesResp); err != nil {
				t.Fatalf("unmarshal mutes: %v", err)
			}
			if !mutesResp.Success || len(mutesResp.Data.Playback) != 2 || len(mutesResp.Data.Login) != 1 {
				t.Fatalf("unexpected mutes data: %+v", mutesResp)
			}
		})
	}
}
