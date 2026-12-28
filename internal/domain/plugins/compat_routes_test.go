package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCompatRoutes_All41Endpoints_SQLiteAndMemory(t *testing.T) {
	modes := []struct {
		name      string
		useSQLite bool
	}{
		{name: "sqlite", useSQLite: true},
		{name: "memory", useSQLite: false},
	}

	for _, tc := range modes {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			opts := []Option{
				WithSecretKey([]byte("unit-test-secret-key-32-bytes-ok!")),
				WithDryRun(true),
				WithBackupDir(t.TempDir()),
				WithUserDirectory(&fakeUserDir{
					users: []ManagedUser{
						{UserID: "u-active", Username: "Alice", Enabled: true, IsAdmin: false, ExpiresAt: time.Now().UTC().Add(48 * time.Hour)},
						{UserID: "u-admin", Username: "Admin", Enabled: true, IsAdmin: true},
					},
				}),
				WithCloud115Client(&fakeCloud115{}),
			}
			var mgrDB func()
			var dbMgr = openTestDB(t)
			if tc.useSQLite {
				opts = append(opts, WithDB(dbMgr.MediaHub.Reader, dbMgr.MediaHub.Writer))
				mgrDB = func() {
					// Seed one HDHive account (with secret tokens!), one violation, and one orphan users_meta row
					_, err := dbMgr.MediaHub.Writer.ExecContext(ctx, `
						INSERT INTO hdhive_accounts (remote_user_id, nickname, account_hint, access_token, refresh_token, is_primary, checkin_enabled, checkin_mode)
						VALUES ('r1', 'PrimaryAcc', 'a***@x.com', 'plain-access-secret-123', 'plain-refresh-secret-456', 1, 1, 'normal');
						INSERT INTO hdhive_accounts (remote_user_id, nickname, account_hint, access_token, refresh_token, is_primary, checkin_enabled, checkin_mode)
						VALUES ('r2', 'SecondAcc', 'b***@x.com', 'plain-access-secret-789', '', 0, 1, 'normal');
						CREATE TABLE IF NOT EXISTS users_meta (user_id TEXT PRIMARY KEY, expire_date TEXT);
						INSERT OR REPLACE INTO users_meta (user_id, expire_date) VALUES ('u-active', '2026-12-31'), ('u-deleted', '2026-10-01');
					`)
					if err != nil {
						t.Fatalf("seed sqlite compat rows: %v", err)
					}
				}
			} else {
				mgrDB = func() {}
			}

			svc := NewService(opts...)
			if err := svc.EnsureSchema(ctx); err != nil {
				t.Fatalf("EnsureSchema: %v", err)
			}
			if tc.useSQLite {
				mgrDB()
			} else {
				svc.compat.mu.Lock()
				svc.compat.memNextHDHiveAccountID = 2
				svc.compat.memHDHiveAccounts[1] = compatHDHiveAccount{
					ID: 1, RemoteUserID: "r1", Nickname: "PrimaryAcc",
					AccessToken: "plain-access-secret-123", RefreshToken: "plain-refresh-secret-456",
					IsPrimary: true, CheckinEnabled: true, CheckinMode: "normal",
				}
				svc.compat.memHDHiveAccounts[2] = compatHDHiveAccount{
					ID: 2, RemoteUserID: "r2", Nickname: "SecondAcc",
					AccessToken: "plain-access-secret-789",
					IsPrimary:   false, CheckinEnabled: true, CheckinMode: "normal",
				}
				svc.compat.mu.Unlock()
			}

			r := svc.Routes()

			// ---- 1. hdhive (9 endpoints) ----
			// 1.1 GET /api/plugins/hdhive/dashboard
			rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/dashboard", nil)
			assertStatusSuccess(t, "hdhive/dashboard", rec)
			if strings.Contains(rec.Body.String(), "plain-access-secret") || strings.Contains(rec.Body.String(), "plain-refresh-secret") {
				t.Fatalf("hdhive dashboard leaked plaintext tokens: %s", rec.Body.String())
			}

			// 1.2 POST /api/plugins/hdhive/dashboard/refresh
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/dashboard/refresh", nil)
			assertStatusSuccess(t, "hdhive/dashboard/refresh", rec)

			// 1.3 GET /api/plugins/hdhive/oauth/authorize (with query params)
			rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/oauth/authorize?account_id=1", nil)
			assertStatusSuccess(t, "hdhive/oauth/authorize", rec)
			if !strings.Contains(rec.Body.String(), "authorize_url") {
				t.Fatalf("missing authorize_url: %s", rec.Body.String())
			}

			// 1.4 POST /api/plugins/hdhive/accounts/{id}/options
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/accounts/1/options", map[string]any{
				"checkin_enabled": false,
				"checkin_mode":    "gambler",
				"nickname":        "RenamedAcc",
			})
			assertStatusSuccess(t, "hdhive/accounts/1/options", rec)

			// 1.5 POST /api/plugins/hdhive/accounts/{id}/primary
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/accounts/2/primary", nil)
			assertStatusSuccess(t, "hdhive/accounts/2/primary", rec)

			// 1.6 DELETE /api/plugins/hdhive/accounts/{id}
			rec = doJSONReq(t, r, http.MethodDelete, "/api/plugins/hdhive/accounts/1", nil)
			assertStatusSuccess(t, "hdhive/accounts/1 delete", rec)

			// 1.7 POST /api/plugins/hdhive/transfer (also creates an unlock record for job lookup!)
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/transfer", map[string]any{
				"slug":      "movie-slug-001",
				"title":     "Test Movie",
				"folder_id": "100",
			})
			assertStatusSuccess(t, "hdhive/transfer", rec)
			var transferResp struct {
				Unlock HDHiveUnlockRecord `json:"unlock"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &transferResp)
			if transferResp.Unlock.ID <= 0 {
				t.Fatalf("expected persisted unlock record id, got %+v", transferResp.Unlock)
			}

			// 1.8 GET /api/plugins/hdhive/unlock/jobs/{id}
			rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/hdhive/unlock/jobs/1", nil)
			assertStatusSuccess(t, "hdhive/unlock/jobs/1", rec)

			// 1.9 POST /api/plugins/hdhive/transfer-folder
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/hdhive/transfer-folder", map[string]any{
				"folder_id":   "100",
				"folder_name": "Movies",
			})
			assertStatusSuccess(t, "hdhive/transfer-folder", rec)

			// ---- 2. fcloudpan (4 endpoints) ----
			assertStatusSuccess(t, "fcloudpan/account", doJSONReq(t, r, http.MethodGet, "/api/plugins/fcloudpan/account", nil))
			assertStatusSuccess(t, "fcloudpan/checkin", doJSONReq(t, r, http.MethodPost, "/api/plugins/fcloudpan/account/checkin", nil))
			assertStatusSuccess(t, "fcloudpan/schedule", doJSONReq(t, r, http.MethodGet, "/api/plugins/fcloudpan/schedule", nil))
			assertStatusSuccess(t, "fcloudpan/unlock-history", doJSONReq(t, r, http.MethodGet, "/api/plugins/fcloudpan/unlock-history", nil))

			// ---- 4. quark115 (1 endpoint) ----
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/quark115/qr/session_abc123/image", nil))
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
				t.Fatalf("quark115 qr image invalid: code=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
			}

			// ---- 5. re0-forwarder (6 endpoints) ----
			assertStatusSuccess(t, "re0/rss/run", doJSONReq(t, r, http.MethodPost, "/api/plugins/re0-forwarder/rss/run", nil))
			assertStatusSuccess(t, "re0/rss/runs", doJSONReq(t, r, http.MethodGet, "/api/plugins/re0-forwarder/rss/runs", nil))
			assertStatusSuccess(t, "re0/rss/schedule", doJSONReq(t, r, http.MethodGet, "/api/plugins/re0-forwarder/rss/schedule", nil))
			assertStatusSuccess(t, "re0/rss/stop", doJSONReq(t, r, http.MethodPost, "/api/plugins/re0-forwarder/rss/stop", nil))
			assertStatusSuccess(t, "re0/rss/telegram/monitor", doJSONReq(t, r, http.MethodGet, "/api/plugins/re0-forwarder/rss/telegram/monitor", nil))
			assertStatusSuccess(t, "re0/rss/telegram/preview", doJSONReq(t, r, http.MethodPost, "/api/plugins/re0-forwarder/rss/telegram/preview", map[string]any{"channel": "@test"}))

			// ---- 6. smart_collections removed -> 404 ----
			if rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/smart_collections/collection", map[string]any{"name": "Top SciFi"}); rec.Code != http.StatusNotFound {
				t.Fatalf("removed smart_collections create expected 404, got %d", rec.Code)
			}
			if rec := doJSONReq(t, r, http.MethodGet, "/api/plugins/smart_collections/collection/1", nil); rec.Code != http.StatusNotFound {
				t.Fatalf("removed smart_collections get one expected 404, got %d", rec.Code)
			}

			// ---- 8. user_backup WebDAV (3 endpoints) ----
			assertStatusSuccess(t, "user_backup/webdav_list", doJSONReq(t, r, http.MethodGet, "/api/plugins/user_backup/webdav_list", nil))
			assertStatusSuccess(t, "user_backup/webdav_download", doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/webdav_download", map[string]any{
				"filename": "user_backup_20261215.xlsx",
			}))
			assertStatusSuccess(t, "user_backup/webdav_test", doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/webdav_test", map[string]any{
				"url":      "https://dav.example.com/backups/",
				"user":     "davuser",
				"password": "***",
			}))

			// ---- 9. view_report (3 endpoints) ----
			rec = httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/view_report/preview/weekly/poster?theme=neon", nil))
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/png" || !bytes.HasPrefix(rec.Body.Bytes(), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
				t.Fatalf("view_report poster invalid: code=%d ct=%q len=%d", rec.Code, rec.Header().Get("Content-Type"), rec.Body.Len())
			}
			assertStatusSuccess(t, "view_report/report_config GET", doJSONReq(t, r, http.MethodGet, "/api/plugins/view_report/report_config/weekly", nil))
			rec = doJSONReq(t, r, http.MethodPost, "/api/plugins/view_report/report_config/weekly", map[string]any{
				"enabled": true,
				"theme":   "ocean",
				"cron":    "0 10 * * 1",
			})
			assertStatusSuccess(t, "view_report/report_config POST", rec)
			rec = doJSONReq(t, r, http.MethodGet, "/api/plugins/view_report/report_config/weekly", nil)
			if !strings.Contains(rec.Body.String(), `"theme":"ocean"`) {
				t.Fatalf("view_report report_config did not persist: %s", rec.Body.String())
			}

		})
	}
}

func TestCompatRoutes_SecurityGuards(t *testing.T) {
	svc := NewService(WithDryRun(true), WithBackupDir(t.TempDir()))
	r := svc.Routes()

	// SSRF checks on webdav_test
	ssrfTargets := []string{
		"http://127.0.0.1:8080/dav",
		"http://localhost/dav",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/dav",
		"http://192.168.1.1/dav",
		"file:///etc/passwd",
	}
	for _, target := range ssrfTargets {
		rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/webdav_test", map[string]any{
			"url": target,
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("SSRF target %q expected 400, got %d (%s)", target, rec.Code, rec.Body.String())
		}
	}

	// Path traversal checks on webdav_download
	badFiles := []string{
		"../secret.xlsx",
		"/etc/passwd",
		`..\..\evil.xlsx`,
		"script.sh",
	}
	for _, fn := range badFiles {
		rec := doJSONReq(t, r, http.MethodPost, "/api/plugins/user_backup/webdav_download", map[string]any{
			"filename": fn,
		})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("traversal filename %q expected 400, got %d (%s)", fn, rec.Code, rec.Body.String())
		}
	}

	// Invalid QR ID rejected
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/quark115/qr/bad..id/image", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid qr id expected 400, got %d", rec.Code)
	}

	// Invalid report_type rejected on poster & report_config
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/view_report/preview/invalid_type/poster", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid report_type poster expected 400, got %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/plugins/view_report/report_config/invalid_type", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid report_type config expected 400, got %d", rec.Code)
	}
}

func assertStatusSuccess(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("[%s] expected 200, got %d: %s", label, rec.Code, rec.Body.String())
	}
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("[%s] invalid json: %v (%s)", label, err, rec.Body.String())
	}
	if env["status"] != "success" {
		t.Fatalf("[%s] expected status=success, got %v (%s)", label, env["status"], rec.Body.String())
	}
}
