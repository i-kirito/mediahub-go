package plugins

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/gateway/aiying"
	"mediahub-go/internal/platform/logx"
)

func TestAiyingSecretsEncryptedMaskedPreservedAndCleared(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithSecretKey([]byte("offline-encryption-fixture")))
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if s.AiyingReady(ctx) {
		t.Fatal("Aiying should be disabled by default")
	}
	raw := append([]byte{2}, net.ParseIP("192.0.2.1").To4()...)
	raw = append(raw, 1, 187)
	raw = append(raw, []byte(strings.Repeat("k", 256))...)
	telethon := "1" + base64.RawURLEncoding.EncodeToString(raw)
	session, err := aiying.ImportString(telethon, 42)
	if err != nil {
		t.Fatal("test session could not be encoded")
	}
	hash := "prefix-fixture-hash-suffix"
	router := s.Routes()
	assertSafe := func(body string) {
		t.Helper()
		for _, value := range []string{telethon, session, hash, "prefix-", "-suffix", strings.Repeat("k", 32)} {
			if strings.Contains(body, value) {
				t.Fatal("session data leaked")
			}
		}
	}
	configure := doJSONReq(t, router, http.MethodPost, "/api/plugins/aiying/config", map[string]any{
		"enabled": true, "api_id": 42, "api_hash": hash, "session_string": telethon,
		"allow_whole_season_for_partial": false,
	})
	if configure.Code != 200 {
		t.Fatalf("configuration returned %d %s", configure.Code, configure.Body.String())
	}
	assertSafe(configure.Body.String())
	read := func() map[string]any {
		t.Helper()
		get := doJSONReq(t, router, http.MethodGet, "/api/plugins/aiying/config", nil)
		assertSafe(get.Body.String())
		var out struct{ Config map[string]any }
		if get.Code != 200 || json.Unmarshal(get.Body.Bytes(), &out) != nil {
			t.Fatal("could not read settings")
		}
		return out.Config
	}
	get := read()
	if get["has_session"] != true || get["api_hash"] != "****" || get["session_string"] != "****" ||
		get["enabled"] != true || get["allow_whole_season_for_partial"] != false {
		t.Fatalf("unexpected settings: %+v", get)
	}
	first, err := s.store.getRawConfig(ctx, "aiying")
	if err != nil {
		t.Fatal(err)
	}
	for key, plain := range map[string]string{"api_hash": hash, "session_string": session} {
		encrypted, _ := first.Config[key].(string)
		assertSafe(encrypted)
		if !strings.HasPrefix(encrypted, encPrefix) {
			t.Fatalf("%s not encrypted", key)
		}
		if decoded, ok := s.cipher.decrypt(encrypted); !ok || decoded != plain {
			t.Fatalf("%s not recoverable", key)
		}
	}
	update := doJSONReq(t, router, http.MethodPost, "/api/plugins/aiying/config", map[string]any{"api_hash": "", "session_string": "", "max_pages": 4})
	if update.Code != 200 {
		t.Fatal(update.Body.String())
	}
	second, err := s.store.getRawConfig(ctx, "aiying")
	if err != nil || first.Config["api_hash"] != second.Config["api_hash"] || first.Config["session_string"] != second.Config["session_string"] {
		t.Fatal("blank fields changed stored secrets")
	}
	invalid := doJSONReq(t, router, http.MethodPost, "/api/plugins/aiying/import_telethon", map[string]any{"session_string": "private-invalid"})
	if invalid.Code != 400 || strings.Contains(invalid.Body.String(), "private-invalid") {
		t.Fatal("invalid secret echoed")
	}
	logout := doJSONReq(t, router, http.MethodPost, "/api/plugins/aiying/logout", map[string]any{})
	if logout.Code != 200 {
		t.Fatal(logout.Body.String())
	}
	if cfg := read(); cfg["has_session"] != false || cfg["has_api_hash"] != true {
		t.Fatal("logout did not clear only the saved session")
	}
	status := doJSONReq(t, router, http.MethodGet, "/api/plugins/aiying/status", nil)
	assertSafe(status.Body.String())
	if !strings.Contains(status.Body.String(), "signed_out") {
		t.Fatal(status.Body.String())
	}
}

type quotaFixtureConversation struct{}

func (quotaFixtureConversation) Send(context.Context, string) (int32, error) { return 1, nil }
func (quotaFixtureConversation) Next(context.Context, int32, *aiying.Message) (aiying.Message, error) {
	return aiying.Message{ID: 2, Text: "Fixture https://115.com/s/fixture"}, nil
}
func (quotaFixtureConversation) Click(context.Context, aiying.Message, aiying.Button) error {
	return nil
}
func (quotaFixtureConversation) Close() {}

func TestAiyingLegacyQuotaDoesNotBlockAfterReconstruction(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	opens := 0
	newService := func() *Service {
		return NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithSecretKey([]byte("fixture-only")),
			WithAiyingConversation(func(context.Context, aiying.Config) (aiying.Conversation, error) {
				opens++
				return quotaFixtureConversation{}, nil
			}))
	}
	s := newService()
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	raw := append([]byte{2}, net.ParseIP("192.0.2.1").To4()...)
	raw = append(raw, 1, 187)
	raw = append(raw, []byte(strings.Repeat("k", 256))...)
	if _, err := s.SavePluginConfig(ctx, "aiying", map[string]any{"enabled": true, "api_id": 42, "api_hash": "fixture",
		"session_string": "1" + base64.RawURLEncoding.EncodeToString(raw), "daily_quota_limit": 1}, "fixture"); err != nil {
		t.Fatal(err)
	}
	stored, err := s.store.getRawConfig(ctx, aiyingID)
	if err != nil {
		t.Fatal(err)
	}
	stored.Config["daily_quota_limit"] = 1
	if _, err := s.store.saveRawConfig(ctx, aiyingID, stored.Config, "fixture"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().In(time.FixedZone("Asia/Shanghai", 8*3600))
	nextMonth := time.Date(now.Year(), now.Month()+1, 1, 0, 5, 0, 0, now.Location())
	monthly := aiying.Snapshot{Day: now.Format(time.DateOnly), Queries: 1,
		BackoffReason: resources.MonthlyQuotaExhausted, BackoffUntil: &nextMonth}
	if err := s.recordAiyingQuota(ctx, monthly, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	blocked := newService()
	if _, err := blocked.SearchAiying(ctx, resources.Query{Title: "Fixture", MediaType: "movie"}); !errors.Is(err, resources.MonthlyQuotaExhausted) || opens != 0 {
		t.Fatalf("monthly lock was lost after restart: err=%v opens=%d", err, opens)
	}
	blocked.CloseAiying()
	midnight := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	legacy := aiying.Snapshot{Day: now.Format(time.DateOnly), Queries: 100000,
		BackoffReason: resources.QuotaExhausted, BackoffUntil: &midnight}
	if err := s.recordAiyingQuota(ctx, legacy, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	s.CloseAiying()
	reopened := newService()
	rows, err := reopened.SearchAiying(ctx, resources.Query{Title: "Fixture", MediaType: "movie"})
	if err != nil || len(rows) != 1 || opens != 1 {
		t.Fatalf("legacy lock prevented search: rows=%v err=%v opens=%d", rows, err, opens)
	}
	quota, _ := reopened.aiying.engine.Status()
	if quota.BackoffUntil != nil || (quota.Day == legacy.Day && quota.Queries != 100001) {
		t.Fatalf("quota state = %+v", quota)
	}
}

func TestHDHiveResourceFiltersOnPointsAndAuthorization(t *testing.T) {
	ctx := context.Background()
	account := &hdhiveTestAccountProvider{info: map[string]any{"authorized": true, "points": 2}}
	svc := NewService(WithHDHiveClient(account))
	q := resources.Query{Title: "Dune", TMDBID: 42, MediaType: "movie"}
	if _, err := svc.SearchHDHiveResources(ctx, q); !errors.Is(err, resources.PointsExceeded) {
		t.Fatalf("low balance got %v", err)
	}
	account.info["points"] = 5
	if rows, err := svc.SearchHDHiveResources(ctx, q); err != nil || len(rows) != 1 || rows[0]["unlock_points"] != 5 {
		t.Fatalf("valid budget got %v / %v", rows, err)
	}
	account.info["authorized"] = false
	if _, err := svc.SearchHDHiveResources(ctx, q); !errors.Is(err, resources.Unauthorized) {
		t.Fatalf("unauthorized got %v", err)
	}
}

func TestAiyingProxyURLEncryptedMaskedClearedAndFailClosed(t *testing.T) {
	ctx := context.Background()
	mgr := openTestDB(t)
	// Without secret key, saving non-empty proxy_url must fail closed.
	noKey := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer))
	if err := noKey.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := noKey.SavePluginConfig(ctx, "aiying", map[string]any{"proxy_url": "socks5://user:pass@127.0.0.1:1080"}, "admin"); !errors.Is(err, ErrEncryptionKeyRequired) {
		t.Fatalf("expected ErrEncryptionKeyRequired without key, got %v", err)
	}

	s := NewService(WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer), WithSecretKey([]byte("proxy-key-fixture")))
	const secretProxy = "socks5://proxyuser:proxypass@127.0.0.1:1080"
	view, err := s.SavePluginConfig(ctx, "aiying", map[string]any{"proxy_url": secretProxy}, "admin")
	if err != nil {
		t.Fatalf("save proxy_url: %v", err)
	}
	if view.Config["proxy_url"] != "****" {
		t.Fatalf("credentialed proxy not masked in view: %v", view.Config["proxy_url"])
	}
	raw, err := s.store.getRawConfig(ctx, "aiying")
	if err != nil {
		t.Fatal(err)
	}
	storedProxy, _ := raw.Config["proxy_url"].(string)
	if !strings.HasPrefix(storedProxy, encPrefix) || strings.Contains(storedProxy, "proxypass") {
		t.Fatalf("proxy_url not encrypted at rest: %q", storedProxy)
	}
	cfg, err := s.aiyingConfig(ctx)
	if err != nil || cfg.Proxy != secretProxy {
		t.Fatalf("decrypted proxy=%q err=%v", cfg.Proxy, err)
	}
	// Sending "****" placeholder must preserve existing encrypted proxy.
	if _, err := s.SavePluginConfig(ctx, "aiying", map[string]any{"proxy_url": "****", "max_pages": 5}, "admin"); err != nil {
		t.Fatal(err)
	}
	cfg, err = s.aiyingConfig(ctx)
	if err != nil || cfg.Proxy != secretProxy {
		t.Fatalf("placeholder overwrote proxy: %q %v", cfg.Proxy, err)
	}
	// clear_secrets: true must also clear proxy_url.
	cleared, err := s.SavePluginConfig(ctx, "aiying", map[string]any{"clear_secrets": true}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Config["proxy_url"] != "" {
		t.Fatalf("clear_secrets did not clear proxy_url view: %v", cleared.Config["proxy_url"])
	}
	rawAfter, _ := s.store.getRawConfig(ctx, "aiying")
	if got, _ := rawAfter.Config["proxy_url"].(string); got != "" {
		t.Fatalf("clear_secrets did not clear stored proxy_url: %q", got)
	}

	// Verify IsCloud115DryRun reflects cloud115 dry_run setting.
	if !s.IsCloud115DryRun(ctx) {
		t.Fatal("cloud115 should default to dry_run=true")
	}
	if _, err := s.SavePluginConfig(ctx, "cloud115", map[string]any{"dry_run": false}, "admin"); err != nil {
		t.Fatal(err)
	}
	if s.IsCloud115DryRun(ctx) {
		t.Fatal("IsCloud115DryRun should be false when cloud115 dry_run=false")
	}
}

type paginationBlockedConversation struct {
	quotaFixtureConversation
	text     string
	clickErr error
}

func (p paginationBlockedConversation) Next(_ context.Context, _ int32, previous *aiying.Message) (aiying.Message, error) {
	if previous != nil {
		return aiying.Message{ID: 3, Text: p.text}, nil
	}
	return aiying.Message{ID: 2, Text: "第 1 页\nFixture https://115.com/s/fixture",
		Buttons: []aiying.Button{{Text: "下一页", Data: "page:0123456789abcdef:2"}}}, nil
}

func (p paginationBlockedConversation) Click(context.Context, aiying.Message, aiying.Button) error {
	return p.clickErr
}

func TestAiyingPaginationPublishesBackoffAndRecordsSessionRejection(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		reason   resources.Code
		text     string
		clickErr error
	}{
		{reason: resources.Unauthorized, clickErr: resources.Unauthorized},
		{reason: resources.MonthlyQuotaExhausted, text: "本月搜索次数已用尽，请下月再试"},
		{reason: resources.RateLimited, text: "搜索太频繁，请 12 秒后再试"},
	} {
		t.Run(string(tt.reason), func(t *testing.T) {
			opens := 0
			s := NewService(WithSecretKey([]byte("fixture-only")), WithAiyingConversation(func(context.Context, aiying.Config) (aiying.Conversation, error) {
				opens++
				return paginationBlockedConversation{text: tt.text, clickErr: tt.clickErr}, nil
			}))
			t.Cleanup(s.CloseAiying)
			raw := append([]byte{2}, net.ParseIP("192.0.2.1").To4()...)
			raw = append(raw, 1, 187)
			raw = append(raw, []byte(strings.Repeat("k", 256))...)
			if _, err := s.SavePluginConfig(ctx, "aiying", map[string]any{"enabled": true, "api_id": 42, "api_hash": "fixture",
				"session_string": "1" + base64.RawURLEncoding.EncodeToString(raw)}, "fixture"); err != nil {
				t.Fatal(err)
			}
			query := resources.Query{Title: "Fixture", MediaType: "movie"}
			router := resources.MultiSourceRouter{Order: func(context.Context) string { return "aiying_only" }, Aiying: s.SearchAiying}
			result := router.Search(ctx, query)
			if tt.reason == resources.Unauthorized {
				if result.Reasons[resources.Aiying] != resources.Unauthorized || s.aiying.knownAuthorization.Load() != -1 || s.AiyingReady(ctx) {
					t.Fatalf("result=%+v authorization=%d", result, s.aiying.knownAuthorization.Load())
				}
			} else if len(result.Items) != 1 || result.Items[0]["provider_backoff"] != tt.reason || s.aiying.knownAuthorization.Load() != 1 {
				t.Fatalf("result=%+v authorization=%d", result, s.aiying.knownAuthorization.Load())
			}
			if rows, err := s.SearchAiying(ctx, query); len(rows) != 0 || !errors.Is(err, tt.reason) || opens != 1 {
				t.Fatalf("second search reopened connection: rows=%+v err=%v opens=%d", rows, err, opens)
			}
		})
	}
}

func TestPingAiyingStates(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	mgr := openTestDB(t)
	s := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithSecretKey([]byte("ping-aiying-secret-fixture-key32")),
		WithClock(func() time.Time { return now }),
	)
	defer s.CloseAiying()
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. Disabled by default.
	if st, msg, ok := s.PingAiying(ctx); st != "disabled" || ok || !strings.Contains(msg, "未启用") {
		t.Fatalf("disabled ping = (%q, %q, %v)", st, msg, ok)
	}

	// 2. Enabled without credentials -> auth_required.
	if _, err := s.EnablePlugin(ctx, aiyingID); err != nil {
		t.Fatal(err)
	}
	if st, msg, ok := s.PingAiying(ctx); st != "auth_required" || ok || !strings.Contains(msg, "Telegram API") {
		t.Fatalf("missing creds ping = (%q, %q, %v)", st, msg, ok)
	}

	// 3. Configure full credentials -> ok.
	raw := append([]byte{2}, net.ParseIP("192.0.2.1").To4()...)
	raw = append(raw, 1, 187)
	raw = append(raw, []byte(strings.Repeat("k", 256))...)
	telethon := "1" + base64.RawURLEncoding.EncodeToString(raw)
	if _, err := s.SavePluginConfig(ctx, aiyingID, map[string]any{
		"enabled":        true,
		"api_id":         42,
		"api_hash":       "fixture-hash",
		"session_string": telethon,
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	if st, msg, ok := s.PingAiying(ctx); st != "ok" || !ok || !strings.Contains(msg, "可参与聚合检索") {
		t.Fatalf("ok ping = (%q, %q, %v)", st, msg, ok)
	}

	// 4. Invalidated session -> auth_required.
	s.aiying.knownAuthorization.Store(-1)
	if st, msg, ok := s.PingAiying(ctx); st != "auth_required" || ok || !strings.Contains(msg, "已失效") {
		t.Fatalf("invalidated session ping = (%q, %q, %v)", st, msg, ok)
	}
	s.aiying.knownAuthorization.Store(1)

	// 5. Active backoff window -> rate_limited.
	until := now.Add(15 * time.Minute)
	s.aiying.engine.RestoreQuota(aiying.Snapshot{
		Day:           now.Format(time.DateOnly),
		Queries:       3,
		BackoffReason: resources.RateLimited,
		BackoffUntil:  &until,
	}, now)
	if st, msg, ok := s.PingAiying(ctx); st != "rate_limited" || ok || !strings.Contains(msg, "退避") {
		t.Fatalf("rate_limited ping = (%q, %q, %v)", st, msg, ok)
	}
}

func TestHandleAiyingSearchMapsErrorsAndRedactsLogs(t *testing.T) {
	ctx := context.Background()
	raw := append([]byte{2}, net.ParseIP("192.0.2.1").To4()...)
	raw = append(raw, 1, 187)
	raw = append(raw, []byte(strings.Repeat("k", 256))...)
	const (
		secretHash  = "test-aiying-api-hash-secret"
		secretProxy = "socks5://aiyinguser:aiyingpass@127.0.0.1:7890"
	)
	telethon := "1" + base64.RawURLEncoding.EncodeToString(raw)
	importedSession, err := aiying.ImportString(telethon, 42)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name        string
		openErr     error
		wantCode    string
		wantMessage string
	}{
		{
			name:        "timeout",
			openErr:     context.DeadlineExceeded,
			wantCode:    string(resources.Timeout),
			wantMessage: "爱影机器人回复超时，请稍后重试",
		},
		{
			name:        "rate_limited",
			openErr:     resources.RateLimited,
			wantCode:    string(resources.RateLimited),
			wantMessage: "爱影搜索触发限流退避，请稍后重试",
		},
		{
			name:        "search_failed",
			openErr:     resources.Failed,
			wantCode:    string(resources.Failed),
			wantMessage: "爱影搜索失败，请检查代理连通性与机器人回复",
		},
		{
			name:        "unauthorized",
			openErr:     resources.Unauthorized,
			wantCode:    string(resources.Unauthorized),
			wantMessage: "爱影 Telegram 会话未授权或已失效，请重新登录",
		},
		{
			name:        "quota_exhausted",
			openErr:     resources.QuotaExhausted,
			wantCode:    string(resources.QuotaExhausted),
			wantMessage: "爱影今日搜索额度已耗尽，暂缓检索",
		},
		{
			name:        "monthly_quota_exhausted",
			openErr:     resources.MonthlyQuotaExhausted,
			wantCode:    string(resources.MonthlyQuotaExhausted),
			wantMessage: "爱影本月搜索额度已耗尽，下月恢复",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			logger := logx.New(logx.Options{Writer: &logs})
			var capturedLogger *logx.Logger
			s := NewService(
				WithSecretKey([]byte("aiying-search-error-map-key-32b!")),
				WithLogger(logger),
				WithAiyingConversation(func(_ context.Context, cfg aiying.Config) (aiying.Conversation, error) {
					capturedLogger = cfg.Logger
					return nil, tc.openErr
				}),
			)
			t.Cleanup(s.CloseAiying)
			if _, err := s.SavePluginConfig(ctx, aiyingID, map[string]any{
				"enabled":        true,
				"api_id":         42,
				"api_hash":       secretHash,
				"session_string": telethon,
				"proxy_url":      secretProxy,
			}, "admin"); err != nil {
				t.Fatal(err)
			}
			router := s.Routes()
			resp := doJSONReq(t, router, http.MethodPost, "/api/plugins/aiying/search", map[string]any{
				"title":      "Severance",
				"media_type": "tv",
				"tmdb_id":    95396,
			})
			if resp.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s", resp.Code, resp.Body.String())
			}
			var body struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(resp.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v (%s)", err, resp.Body.String())
			}
			if body.Code != tc.wantCode || body.Message != tc.wantMessage {
				t.Fatalf("got code=%q message=%q, want code=%q message=%q", body.Code, body.Message, tc.wantCode, tc.wantMessage)
			}
			if capturedLogger != logger {
				t.Fatal("aiyingConfig did not wire s.logger onto aiying.Config")
			}
			out := logs.String()
			if !strings.Contains(out, `"code":"`+tc.wantCode+`"`) || !strings.Contains(out, `"has_tmdb_id":true`) {
				t.Fatalf("expected structured failure log, got %s", out)
			}
			for _, secret := range []string{secretHash, telethon, importedSession, secretProxy, "aiyingpass"} {
				if strings.Contains(out, secret) || strings.Contains(resp.Body.String(), secret) {
					t.Fatalf("leaked secret %q in logs or response", secret)
				}
			}
		})
	}

	// Verify disabled plugin returns clear Chinese message.
	var disabledLogs bytes.Buffer
	disabledSvc := NewService(WithLogger(logx.New(logx.Options{Writer: &disabledLogs})))
	t.Cleanup(disabledSvc.CloseAiying)
	disabledResp := doJSONReq(t, disabledSvc.Routes(), http.MethodPost, "/api/plugins/aiying/search", map[string]any{
		"title":      "Severance",
		"media_type": "tv",
	})
	if disabledResp.Code != http.StatusBadRequest || !strings.Contains(disabledResp.Body.String(), `"code":"disabled"`) || !strings.Contains(disabledResp.Body.String(), "爱影插件未启用") {
		t.Fatalf("disabled response=%d %s", disabledResp.Code, disabledResp.Body.String())
	}

	// Verify login error logging also redacts sensitive inputs.
	var loginLogs bytes.Buffer
	s := NewService(
		WithSecretKey([]byte("aiying-login-redact-key-32bytes!")),
		WithLogger(logx.New(logx.Options{Writer: &loginLogs})),
	)
	t.Cleanup(s.CloseAiying)
	if _, err := s.SavePluginConfig(ctx, aiyingID, map[string]any{
		"enabled":   true,
		"api_id":    42,
		"api_hash":  secretHash,
		"proxy_url": secretProxy,
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	const secretPhone = "+8613800138000"
	const secretCode = "987654"
	const secretPassword = "my-2fa-password-secret"
	router := s.Routes()
	resp := doJSONReq(t, router, http.MethodPost, "/api/plugins/aiying/verify_code", map[string]any{
		"phone":    secretPhone,
		"code":     secretCode,
		"password": secretPassword,
	})
	if resp.Code != http.StatusBadRequest {
		t.Fatalf("verify_code status=%d body=%s", resp.Code, resp.Body.String())
	}
	out := loginLogs.String()
	if !strings.Contains(out, `"action":"verify_code"`) || !strings.Contains(out, `"err_kind":"invalid_argument"`) {
		t.Fatalf("unexpected login failure log: %s", out)
	}
	for _, secret := range []string{secretPhone, secretCode, secretPassword, secretHash, secretProxy, "aiyingpass"} {
		if strings.Contains(out, secret) {
			t.Fatalf("login log leaked %q: %s", secret, out)
		}
	}
}
