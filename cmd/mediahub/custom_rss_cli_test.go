package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	_ "modernc.org/sqlite"

	"mediahub-go/internal/domain/ptsub"
	"mediahub-go/internal/platform/logx"
)

func setupCustomRSSCLITestEnv(t *testing.T) (dataDir string) {
	t.Helper()
	tmp := t.TempDir()
	dataDir = filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	t.Setenv("MH_DATA_DIR", dataDir)
	t.Setenv("MH_CONFIG_DIR", configDir)
	t.Setenv("MH_CONFIG_FILE", filepath.Join(configDir, "config.json"))
	t.Setenv("EP_SYSTEM_DB", "")
	t.Setenv("JWT_SECRET", "unit-test-jwt-secret-key-32bytes!!")
	t.Setenv("EMBY_HOST", "")
	t.Setenv("EMBY_API_KEY", "")
	t.Setenv("TMDB_API_KEY", "")
	t.Setenv("MH_PROXY_URL", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("MH_LOG_LEVEL", "error")
	return dataDir
}

func TestCustomRSSCLIWorkflowAndSecurity(t *testing.T) {
	dataDir := setupCustomRSSCLITestEnv(t)
	ctx := context.Background()

	const (
		secretPasskey = "SUPER_SECRET_PASSKEY_987654321"
		secretToken   = "TOP_SECRET_RSSKEY_ABCDEF123456"
	)

	var feedHits atomic.Int32
	rssSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		feedHits.Add(1)
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0">
  <channel>
    <title>Test PT RSS</title>
    <item>
      <title>Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi-FraMeSToR</title>
      <guid>test-guid-1</guid>
      <link>https://pt.example.test/details.php?id=1001&amp;passkey=%s</link>
      <enclosure url="https://pt.example.test/download.php?id=1001&amp;passkey=%s" length="68719476736" type="application/x-bittorrent" />
      <pubDate>Mon, 28 Dec 2026 10:00:00 +0800</pubDate>
    </item>
  </channel>
</rss>`, secretPasskey, secretPasskey)
	}))
	t.Cleanup(rssSrv.Close)

	secretRSSURL := fmt.Sprintf("%s/rss.php?passkey=%s&token=%s", rssSrv.URL, secretPasskey, secretToken)

	// 1. upsert --file - creates task from stdin; DB stores encrypted rss_urls_enc; stdout/stderr leak nothing.
	createPayload, err := json.Marshal(map[string]any{
		"name":      "观众择优洗版",
		"mode":      "quality_wash",
		"enabled":   false,
		"cron_expr": "*/30 * * * *",
		"rss_urls":  secretRSSURL,
	})
	if err != nil {
		t.Fatalf("marshal create payload: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := runCustomRSSCommandWithIO(ctx, []string{"upsert", "--file", "-"}, bytes.NewReader(createPayload), &stdout, &stderr); err != nil {
		t.Fatalf("upsert create failed: %v (stderr=%s)", err, stderr.String())
	}
	assertNoSecretLeak(t, "upsert-create stdout", stdout.String(), secretPasskey, secretToken)
	assertNoSecretLeak(t, "upsert-create stderr", stderr.String(), secretPasskey, secretToken)

	var created ptsub.CustomRSSTaskView
	if err := json.Unmarshal(stdout.Bytes(), &created); err != nil {
		t.Fatalf("upsert create stdout invalid JSON: %v\noutput=%s", err, stdout.String())
	}
	if created.ID <= 0 || !created.HasRSSURLs || created.RSSURLCount != 1 || created.Enabled {
		t.Fatalf("unexpected created task view: %+v", created)
	}

	// Verify DB column pt_custom_rss_tasks.rss_urls_enc is encrypted and contains no plaintext secret.
	dbPath := filepath.Join(dataDir, "mediahub.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite db: %v", err)
	}
	defer rawDB.Close()

	var encBefore string
	if err := rawDB.QueryRow(`SELECT rss_urls_enc FROM pt_custom_rss_tasks WHERE id = ?`, created.ID).Scan(&encBefore); err != nil {
		t.Fatalf("query rss_urls_enc: %v", err)
	}
	if strings.TrimSpace(encBefore) == "" {
		t.Fatalf("expected non-empty encrypted rss_urls_enc")
	}
	if strings.Contains(encBefore, secretPasskey) || strings.Contains(encBefore, secretToken) || strings.Contains(encBefore, rssSrv.URL) {
		t.Fatalf("rss_urls_enc appears unencrypted: %q", encBefore)
	}

	// 2. upsert --id <id> --file - omitting rss_urls updates enabled=true while preserving encrypted RSS URLs.
	updatePayload := `{"enabled": true}`
	stdout.Reset()
	stderr.Reset()
	if err := runCustomRSSCommandWithIO(ctx, []string{"upsert", "--id", strconv.FormatInt(created.ID, 10), "--file", "-"}, strings.NewReader(updatePayload), &stdout, &stderr); err != nil {
		t.Fatalf("upsert update failed: %v (stderr=%s)", err, stderr.String())
	}
	assertNoSecretLeak(t, "upsert-update stdout", stdout.String(), secretPasskey, secretToken)
	assertNoSecretLeak(t, "upsert-update stderr", stderr.String(), secretPasskey, secretToken)

	var updated ptsub.CustomRSSTaskView
	if err := json.Unmarshal(stdout.Bytes(), &updated); err != nil {
		t.Fatalf("upsert update stdout invalid JSON: %v", err)
	}
	if !updated.Enabled || !updated.HasRSSURLs || updated.RSSURLCount != 1 {
		t.Fatalf("expected enabled=true with preserved rss_urls, got %+v", updated)
	}

	var encAfter string
	if err := rawDB.QueryRow(`SELECT rss_urls_enc FROM pt_custom_rss_tasks WHERE id = ?`, created.ID).Scan(&encAfter); err != nil {
		t.Fatalf("query rss_urls_enc after update: %v", err)
	}
	if strings.TrimSpace(encAfter) == "" || strings.Contains(encAfter, secretPasskey) || strings.Contains(encAfter, secretToken) {
		t.Fatalf("unexpected rss_urls_enc after update: %q", encAfter)
	}

	// 3. list outputs valid redacted task array JSON.
	stdout.Reset()
	stderr.Reset()
	if err := runCustomRSSCommandWithIO(ctx, []string{"list"}, nil, &stdout, &stderr); err != nil {
		t.Fatalf("list failed: %v (stderr=%s)", err, stderr.String())
	}
	assertNoSecretLeak(t, "list stdout", stdout.String(), secretPasskey, secretToken)
	assertNoSecretLeak(t, "list stderr", stderr.String(), secretPasskey, secretToken)

	var listed []ptsub.CustomRSSTaskView
	if err := json.Unmarshal(stdout.Bytes(), &listed); err != nil {
		t.Fatalf("list stdout invalid JSON array: %v\noutput=%s", err, stdout.String())
	}
	if len(listed) != 1 || listed[0].ID != created.ID || !listed[0].Enabled || !listed[0].HasRSSURLs {
		t.Fatalf("unexpected list result: %+v", listed)
	}

	// 4. import-mp --id <id> --file - imports MP records + history idempotently.
	mpPayload := `{
		"records": {
			"电影:693134:4k": {
				"media_key": "电影:693134:4k",
				"title": "沙丘2 (2024) [4K]",
				"type": "电影",
				"tmdbid": 693134,
				"quality_score_version": 2,
				"best_priority": 90,
				"best_upgrade_priority": 1800,
				"best_torrent_title": "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi-FraMeSToR",
				"best_size": 68719476736,
				"last_action": "first_download",
				"hit_count": 2,
				"download_count": 1
			},
			"电影:12345:1080p": {
				"media_key": "电影:12345:1080p",
				"title": "测试电影 (2025) [1080p]",
				"type": "电影",
				"tmdbid": 12345,
				"last_action": "deferred",
				"pending": {
					"schema_version": 2,
					"state": "waiting",
					"missed": 1,
					"candidates": [{
						"item_key": "ik1",
						"release_key": "rk1",
						"torrent_title": "Pending.Movie.2025.1080p.WEB-DL",
						"enclosure": "https://pt.example.test/dl?passkey=MP_PENDING_SECRET_777",
						"upgrade_priority": 800
					}]
				}
			}
		},
		"history": [
			{"item_key": "hist-1", "media_key": "电影:693134:4k", "title": "沙丘2", "torrent_title": "Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.DoVi-FraMeSToR", "action": "first_download", "priority": 90, "message": "首次命中", "time": "2026-12-28 10:00:00"}
		]
	}`

	stdout.Reset()
	stderr.Reset()
	if err := runCustomRSSCommandWithIO(ctx, []string{"import-mp", "--id", strconv.FormatInt(created.ID, 10), "--file", "-"}, strings.NewReader(mpPayload), &stdout, &stderr); err != nil {
		t.Fatalf("import-mp first run failed: %v (stderr=%s)", err, stderr.String())
	}
	assertNoSecretLeak(t, "import-mp stdout", stdout.String(), "MP_PENDING_SECRET_777")
	assertNoSecretLeak(t, "import-mp stderr", stderr.String(), "MP_PENDING_SECRET_777")

	var imp1 ptsub.CustomRSSImportMPStateResult
	if err := json.Unmarshal(stdout.Bytes(), &imp1); err != nil {
		t.Fatalf("import-mp first run invalid JSON: %v", err)
	}
	if imp1.TaskID != created.ID || imp1.RecordsImported != 2 || imp1.HistoryImported != 1 {
		t.Fatalf("unexpected first import-mp result: %+v", imp1)
	}

	// Second identical import must be idempotent (everything skipped).
	stdout.Reset()
	stderr.Reset()
	if err := runCustomRSSCommandWithIO(ctx, []string{"import-mp", "--id", strconv.FormatInt(created.ID, 10), "--file", "-"}, strings.NewReader(mpPayload), &stdout, &stderr); err != nil {
		t.Fatalf("import-mp second run failed: %v (stderr=%s)", err, stderr.String())
	}
	var imp2 ptsub.CustomRSSImportMPStateResult
	if err := json.Unmarshal(stdout.Bytes(), &imp2); err != nil {
		t.Fatalf("import-mp second run invalid JSON: %v", err)
	}
	if imp2.RecordsImported != 0 || imp2.RecordsSkipped != 2 || imp2.HistoryImported != 0 || imp2.HistorySkipped != 1 {
		t.Fatalf("expected second import-mp to skip all rows, got %+v", imp2)
	}

	// 5. run --id <id> defaults to --dry-run=true, hits local httptest RSS feed, returns dry_run=true JSON without leaking secrets.
	stdout.Reset()
	stderr.Reset()
	if err := runCustomRSSCommandWithIO(ctx, []string{"run", "--id", strconv.FormatInt(created.ID, 10)}, nil, &stdout, &stderr); err != nil {
		t.Fatalf("run failed: %v (stderr=%s)", err, stderr.String())
	}
	assertNoSecretLeak(t, "run stdout", stdout.String(), secretPasskey, secretToken)
	assertNoSecretLeak(t, "run stderr", stderr.String(), secretPasskey, secretToken)

	var runRes ptsub.CustomRSSRunResult
	if err := json.Unmarshal(stdout.Bytes(), &runRes); err != nil {
		t.Fatalf("run stdout invalid JSON: %v\noutput=%s", err, stdout.String())
	}
	if !runRes.DryRun {
		t.Fatalf("expected run to default to dry_run=true, got %+v", runRes)
	}
	if runRes.TaskID != created.ID || runRes.FeedsPolled != 1 || runRes.ItemsFetched != 1 {
		t.Fatalf("unexpected run result: %+v", runRes)
	}
	if feedHits.Load() != 1 {
		t.Fatalf("expected preserved encrypted RSS URL to be polled once, got %d hits", feedHits.Load())
	}
}

func TestCustomRSSCLIErrorCases(t *testing.T) {
	setupCustomRSSCLITestEnv(t)
	ctx := context.Background()

	cases := []struct {
		name      string
		args      []string
		stdin     []byte
		wantInErr string
	}{
		{
			name:      "missing subcommand",
			args:      nil,
			wantInErr: "missing subcommand",
		},
		{
			name:      "unknown subcommand",
			args:      []string{"bogus"},
			wantInErr: "unknown subcommand",
		},
		{
			name:      "upsert missing file",
			args:      []string{"upsert"},
			wantInErr: "--file is required",
		},
		{
			name:      "upsert negative id",
			args:      []string{"upsert", "--id", "-1", "--file", "-"},
			stdin:     []byte(`{}`),
			wantInErr: "--id must be >= 0",
		},
		{
			name:      "import-mp missing id",
			args:      []string{"import-mp", "--file", "-"},
			stdin:     []byte(`{}`),
			wantInErr: "--id (> 0) is required",
		},
		{
			name:      "import-mp missing file",
			args:      []string{"import-mp", "--id", "1"},
			wantInErr: "--file is required",
		},
		{
			name:      "run missing id",
			args:      []string{"run"},
			wantInErr: "--id (> 0) is required",
		},
		{
			name:      "upsert payload exceeds 1 MiB",
			args:      []string{"upsert", "--file", "-"},
			stdin:     bytes.Repeat([]byte("a"), int(customRSSUpsertMaxBytes)+1),
			wantInErr: "exceeds",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runCustomRSSCommandWithIO(ctx, tc.args, bytes.NewReader(tc.stdin), &stdout, &stderr)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil (stdout=%s)", tc.wantInErr, stdout.String())
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("expected error containing %q, got %q", tc.wantInErr, err.Error())
			}
			if stdout.Len() != 0 {
				t.Fatalf("expected empty stdout on error, got %q", stdout.String())
			}
		})
	}
}

func assertNoSecretLeak(t *testing.T, label, text string, secrets ...string) {
	t.Helper()
	lowerText := strings.ToLower(text)
	for _, s := range secrets {
		if s != "" && strings.Contains(lowerText, strings.ToLower(s)) {
			t.Fatalf("%s leaked secret %q in %q", label, s, text)
		}
	}
}

func TestCustomRSSCLIFlagAndSubcommandRedaction(t *testing.T) {
	setupCustomRSSCLITestEnv(t)
	ctx := context.Background()

	cases := []struct {
		name      string
		args      []string
		stdin     []byte
		secret    string
		wantInErr string
	}{
		{
			name:      "run invalid flag with passkey url",
			args:      []string{"run", "--id", "https://pt.example/rss.php?passkey=SECRET_FLAG_123"},
			secret:    "SECRET_FLAG_123",
			wantInErr: logx.RedactedValue,
		},
		{
			name:      "upsert invalid flag with torrent_pass kv",
			args:      []string{"upsert", "--id=torrent_pass=SECRET_TP_456", "--file", "-"},
			stdin:     []byte(`{}`),
			secret:    "SECRET_TP_456",
			wantInErr: logx.RedactedValue,
		},
		{
			name:      "import-mp invalid flag with dlkey url",
			args:      []string{"import-mp", "--id", "https://pt.example/rss.php?dlkey=SECRET_DLKEY_321", "--file", "-"},
			stdin:     []byte(`{}`),
			secret:    "SECRET_DLKEY_321",
			wantInErr: logx.RedactedValue,
		},
		{
			name:      "unknown subcommand with passkey url",
			args:      []string{"https://pt.example/rss.php?passkey=SECRET_SUBCMD_789"},
			secret:    "SECRET_SUBCMD_789",
			wantInErr: "unknown subcommand",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runCustomRSSCommandWithIO(ctx, tc.args, bytes.NewReader(tc.stdin), &stdout, &stderr)
			if err == nil {
				t.Fatalf("expected error, got nil")
			}
			if stdout.Len() != 0 {
				t.Fatalf("expected empty stdout on error, got %q", stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("expected empty stderr on flag/subcommand error, got %q", stderr.String())
			}
			assertNoSecretLeak(t, "stderr", stderr.String(), tc.secret)
			assertNoSecretLeak(t, "error", err.Error(), tc.secret)
			if !strings.Contains(err.Error(), logx.RedactedValue) {
				t.Fatalf("expected redacted marker %q in error %q", logx.RedactedValue, err.Error())
			}
			if tc.wantInErr != "" && !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("expected %q in error %q", tc.wantInErr, err.Error())
			}
		})
	}

	t.Run("help flag still prints usage to stderr", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		err := runCustomRSSCommandWithIO(ctx, []string{"run", "-h"}, nil, &stdout, &stderr)
		if !errors.Is(err, flag.ErrHelp) {
			t.Fatalf("expected flag.ErrHelp, got %v", err)
		}
		if stdout.Len() != 0 {
			t.Fatalf("expected empty stdout on help, got %q", stdout.String())
		}
		if !strings.Contains(stderr.String(), "Usage of custom-rss run") {
			t.Fatalf("expected usage in stderr, got %q", stderr.String())
		}
	})
}

func TestSanitizeCLIErrorTextPTCredentials(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		secret string
	}{
		{
			name:   "query passkey",
			input:  "fetch failed: https://pt.example/rss.php?passkey=SECRET_PASSKEY_01&cat=1",
			secret: "SECRET_PASSKEY_01",
		},
		{
			name:   "query torrent_pass",
			input:  "fetch failed: https://pt.example/download.php?id=99&torrent_pass=SECRET_TP_02",
			secret: "SECRET_TP_02",
		},
		{
			name:   "query dlkey",
			input:  "fetch failed: https://pt.example/rss.php?id=99&dlkey=SECRET_DLKEY_03",
			secret: "SECRET_DLKEY_03",
		},
		{
			name:   "query auth",
			input:  "fetch failed: https://pt.example/rss.php?id=99&auth=SECRET_AUTH_04",
			secret: "SECRET_AUTH_04",
		},
		{
			name:   "query dl",
			input:  "fetch failed: https://pt.example/rss.php?id=99&dl=SECRET_DL_05",
			secret: "SECRET_DL_05",
		},
		{
			name:   "xml escaped amp passkey",
			input:  "link=https://pt.example/details.php?id=1&amp;passkey=SECRET_AMP_06",
			secret: "SECRET_AMP_06",
		},
		{
			name:   "url encoded equals passkey",
			input:  "fetch failed: https://pt.example/rss.php?passkey%3DSECRET_ENC_07&cat=2",
			secret: "SECRET_ENC_07",
		},
		{
			name:   "json passkey field",
			input:  `invalid payload {"passkey":"SECRET_JSON_08","name":"demo"}`,
			secret: "SECRET_JSON_08",
		},
		{
			name:   "kv rsskey",
			input:  "parse error near rsskey=SECRET_KV_09",
			secret: "SECRET_KV_09",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeCLIErrorText(tc.input)
			assertNoSecretLeak(t, tc.name, got, tc.secret)
			if !strings.Contains(got, logx.RedactedValue) {
				t.Fatalf("expected %q in sanitized output %q", logx.RedactedValue, got)
			}
			if strings.Contains(got, logx.RedactedValue+"]") {
				t.Fatalf("unexpected double-bracket redaction artifact in %q", got)
			}
		})
	}
}

func TestCustomRSSCLINonObjectJSONPayloadRejected(t *testing.T) {
	setupCustomRSSCLITestEnv(t)
	ctx := context.Background()

	cases := []struct {
		name    string
		args    []string
		payload string
	}{
		{
			name:    "upsert create null",
			args:    []string{"upsert", "--file", "-"},
			payload: "null",
		},
		{
			name:    "upsert create array",
			args:    []string{"upsert", "--file", "-"},
			payload: "[]",
		},
		{
			name:    "upsert update null",
			args:    []string{"upsert", "--id", "1", "--file", "-"},
			payload: "  null\n",
		},
		{
			name:    "upsert update array",
			args:    []string{"upsert", "--id", "1", "--file", "-"},
			payload: "[]",
		},
		{
			name:    "import-mp null",
			args:    []string{"import-mp", "--id", "1", "--file", "-"},
			payload: "null",
		},
		{
			name:    "import-mp array",
			args:    []string{"import-mp", "--id", "1", "--file", "-"},
			payload: "[]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			err := runCustomRSSCommandWithIO(ctx, tc.args, strings.NewReader(tc.payload), &stdout, &stderr)
			if err == nil {
				t.Fatalf("expected error for %s, got nil (stdout=%s)", tc.name, stdout.String())
			}
			if !strings.Contains(err.Error(), "expected JSON object") {
				t.Fatalf("expected error containing %q, got %q", "expected JSON object", err.Error())
			}
			if stdout.Len() != 0 {
				t.Fatalf("expected empty stdout on error, got %q", stdout.String())
			}
		})
	}
}
