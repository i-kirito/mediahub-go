package community

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/db"
)

type miniAppExecResponse struct {
	Status  string `json:"status"`
	Error   string `json:"error"`
	Message string `json:"message"`
	State   string `json:"state"`
	Toast   string `json:"toast"`
	User    *struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		IsAdmin  bool   `json:"is_admin"`
	} `json:"user"`
	Messages []MiniAppBotMessage `json:"messages"`
}

type miniAppMenuResponse struct {
	Status         string                         `json:"status"`
	Authenticated  bool                           `json:"authenticated"`
	OpenRegEnabled bool                           `json:"open_reg_enabled"`
	User           *miniAppExecResponseUser       `json:"user"`
	State          *string                        `json:"state"`
	Categories     map[string][]MiniAppBotCommand `json:"categories"`
}

type miniAppExecResponseUser struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	IsAdmin  bool   `json:"is_admin"`
}

func decodeMiniAppJSON[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode json (status=%d): %v body=%s", rec.Code, err, rec.Body.String())
	}
	return out
}

func miniAppDoJSON(t *testing.T, h http.Handler, method, path string, body any, p *auth.Principal) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode body: %v", err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if p != nil {
		req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func miniAppJoinText(messages []MiniAppBotMessage) string {
	parts := make([]string, 0, len(messages))
	for _, msg := range messages {
		parts = append(parts, msg.Text)
	}
	return strings.Join(parts, "\n")
}

func miniAppButtonSet(messages []MiniAppBotMessage) map[string]bool {
	out := make(map[string]bool)
	for _, msg := range messages {
		for _, row := range msg.Buttons {
			for _, btn := range row {
				if btn.Text != "" {
					out["text:"+btn.Text] = true
				}
				if btn.CallbackData != "" {
					out["cb:"+btn.CallbackData] = true
				}
				if btn.URL != "" {
					out["url:"+btn.URL] = true
				}
			}
		}
	}
	return out
}

func miniAppExec(t *testing.T, h http.Handler, p *auth.Principal, payload map[string]any) (int, miniAppExecResponse) {
	t.Helper()
	rec := miniAppDoJSON(t, h, http.MethodPost, "/api/user/bot/exec", payload, p)
	return rec.Code, decodeMiniAppJSON[miniAppExecResponse](t, rec)
}

func miniAppGuestExec(t *testing.T, h http.Handler, payload map[string]any) (int, miniAppExecResponse) {
	t.Helper()
	rec := miniAppDoJSON(t, h, http.MethodPost, "/api/user/bot/guest", payload, nil)
	return rec.Code, decodeMiniAppJSON[miniAppExecResponse](t, rec)
}

func miniAppCountNegative(t *testing.T, mgr *db.Manager, table string) int {
	t.Helper()
	var count int
	if err := mgr.MediaHub.Reader.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM `+table+` WHERE tg_user_id LIKE '-%'`).Scan(&count); err != nil {
		t.Fatalf("count negative rows in %s: %v", table, err)
	}
	return count
}

func TestMiniAppAuthenticatedRegularUserCommands(t *testing.T) {
	svc, _, embySrv, _, mgr := newBotTestEnv(t, nil)
	embySrv.users = append(embySrv.users, emby.User{ID: "user-1", Name: "alice"})
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)
	regular := &auth.Principal{UserID: "user-1", Username: "alice", Role: "user"}

	code, start := miniAppExec(t, router, regular, map[string]any{"text": "/start"})
	if code != http.StatusOK || start.Status != "success" {
		t.Fatalf("/start failed: code=%d resp=%+v", code, start)
	}
	if start.User == nil || start.User.ID != "user-1" || start.User.Username != "alice" || start.User.IsAdmin {
		t.Fatalf("/start user mismatch: %+v", start.User)
	}
	if start.State != "" {
		t.Fatalf("/start should not set state, got %q", start.State)
	}
	startText := miniAppJoinText(start.Messages)
	for _, want := range []string{"MediaHub", "alice", "小程序直连"} {
		if !strings.Contains(startText, want) {
			t.Fatalf("/start text missing %q: %q", want, startText)
		}
	}
	startButtons := miniAppButtonSet(start.Messages)
	for _, want := range []string{"cb:menu:acct", "cb:menu:watch", "cb:menu:req", "cb:help:all"} {
		if !startButtons[want] {
			t.Fatalf("/start buttons missing %q: %+v", want, startButtons)
		}
	}
	if startButtons["cb:menu:admin"] || startButtons["text:🛠 管理"] {
		t.Fatalf("regular user must not see admin menu: %+v", startButtons)
	}

	code, profile := miniAppExec(t, router, regular, map[string]any{"text": "/profile"})
	if code != http.StatusOK || profile.Status != "success" {
		t.Fatalf("/profile failed: code=%d resp=%+v", code, profile)
	}
	profileText := miniAppJoinText(profile.Messages)
	for _, want := range []string{"个人中心", "alice", "小程序直连"} {
		if !strings.Contains(profileText, want) {
			t.Fatalf("/profile text missing %q: %q", want, profileText)
		}
	}

	code, help := miniAppExec(t, router, regular, map[string]any{"text": "/help"})
	if code != http.StatusOK || help.Status != "success" {
		t.Fatalf("/help failed: code=%d resp=%+v", code, help)
	}
	helpText := miniAppJoinText(help.Messages)
	for _, want := range []string{"MediaHub 机器人", "/profile", "/request"} {
		if !strings.Contains(helpText, want) {
			t.Fatalf("/help text missing %q: %q", want, helpText)
		}
	}
	for _, denied := range []string{"/check", "/now", "管理员"} {
		if strings.Contains(helpText, denied) {
			t.Fatalf("/help leaked admin command %q to regular user: %q", denied, helpText)
		}
	}

	code, acct := miniAppExec(t, router, regular, map[string]any{
		"callback_data": "menu:acct",
		"message_id":    77,
	})
	if code != http.StatusOK || acct.Status != "success" || len(acct.Messages) == 0 {
		t.Fatalf("menu:acct failed: code=%d resp=%+v", code, acct)
	}
	last := acct.Messages[len(acct.Messages)-1]
	if last.Mode != "edit" || last.ID != 77 {
		t.Fatalf("menu:acct should edit card 77, got mode=%q id=%d", last.Mode, last.ID)
	}
	if !strings.Contains(last.Text, "账号") {
		t.Fatalf("menu:acct text unexpected: %q", last.Text)
	}
	acctButtons := miniAppButtonSet(acct.Messages)
	if !acctButtons["cb:run:profile"] || !acctButtons["cb:run:bind"] {
		t.Fatalf("menu:acct buttons missing account actions: %+v", acctButtons)
	}

	code, now := miniAppExec(t, router, regular, map[string]any{"text": "/now"})
	if code != http.StatusOK {
		t.Fatalf("/now failed: code=%d resp=%+v", code, now)
	}
	if !strings.Contains(miniAppJoinText(now.Messages), "该指令仅管理员可用") {
		t.Fatalf("regular user /now should be denied: %q", miniAppJoinText(now.Messages))
	}
	code, check := miniAppExec(t, router, regular, map[string]any{"text": "/check"})
	if code != http.StatusOK {
		t.Fatalf("/check failed: code=%d resp=%+v", code, check)
	}
	checkText := miniAppJoinText(check.Messages)
	if strings.Contains(checkText, "服务器连通性检查") || strings.Contains(checkText, "Telegram 机器人：运行中") {
		t.Fatalf("regular user /check leaked admin connectivity output: %q", checkText)
	}

	code, unbind := miniAppExec(t, router, regular, map[string]any{"text": "/unbind"})
	if code != http.StatusOK || len(unbind.Messages) == 0 {
		t.Fatalf("/unbind failed: code=%d resp=%+v", code, unbind)
	}
	if got := unbind.Messages[len(unbind.Messages)-1].Text; got != "ℹ️ 当前为小程序直连账号会话，如需切换账号请点击右上角「退出登录」。" {
		t.Fatalf("virtual /unbind message mismatch: %q", got)
	}

	if n := miniAppCountNegative(t, mgr, "tg_user_bindings"); n != 0 {
		t.Fatalf("tg_user_bindings polluted with %d negative synthetic IDs", n)
	}
	if n := miniAppCountNegative(t, mgr, "tg_bot_users"); n != 0 {
		t.Fatalf("tg_bot_users polluted with %d negative synthetic IDs", n)
	}
}

func TestMiniAppAuthenticatedAdminCommands(t *testing.T) {
	svc, _, _, _, _ := newBotTestEnv(t, map[string]any{
		"tg_chat_id":   "555555",
		"admin_tg_ids": []any{},
	})
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)
	admin := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	ctx := context.Background()
	_, tgID, virtual := svc.resolveMiniAppIdentity(ctx, admin)
	if virtual == nil || !strings.HasPrefix(tgID, "-") {
		t.Fatalf("expected derived virtual identity, got tgID=%q virtual=%+v", tgID, virtual)
	}
	cfgBefore, _ := svc.loadRawBotSettings(ctx)
	if strings.Contains(anyToString(cfgBefore["tg_chat_id"]), tgID) {
		t.Fatalf("admin tgID must not already be listed in tg_chat_id: %q", anyToString(cfgBefore["tg_chat_id"]))
	}

	code, start := miniAppExec(t, router, admin, map[string]any{"text": "/start"})
	if code != http.StatusOK || start.Status != "success" || start.User == nil || !start.User.IsAdmin {
		t.Fatalf("admin /start failed: code=%d resp=%+v", code, start)
	}
	startButtons := miniAppButtonSet(start.Messages)
	if !startButtons["cb:menu:admin"] || !startButtons["text:🛠 管理"] {
		t.Fatalf("admin /start missing admin menu button: %+v", startButtons)
	}

	code, help := miniAppExec(t, router, admin, map[string]any{"text": "/help"})
	if code != http.StatusOK {
		t.Fatalf("admin /help failed: code=%d resp=%+v", code, help)
	}
	helpText := miniAppJoinText(help.Messages)
	for _, want := range []string{"管理员", "/check", "/now", "/emby_restart"} {
		if !strings.Contains(helpText, want) {
			t.Fatalf("admin /help missing %q: %q", want, helpText)
		}
	}

	code, check := miniAppExec(t, router, admin, map[string]any{"text": "/check"})
	if code != http.StatusOK {
		t.Fatalf("admin /check failed: code=%d resp=%+v", code, check)
	}
	checkText := miniAppJoinText(check.Messages)
	for _, want := range []string{"服务器连通性检查", "Telegram 机器人：运行中"} {
		if !strings.Contains(checkText, want) {
			t.Fatalf("admin /check missing %q: %q", want, checkText)
		}
	}

	code, now := miniAppExec(t, router, admin, map[string]any{"text": "/now"})
	if code != http.StatusOK {
		t.Fatalf("admin /now failed: code=%d resp=%+v", code, now)
	}
	nowText := miniAppJoinText(now.Messages)
	for _, want := range []string{"正在播放", "测试影片"} {
		if !strings.Contains(nowText, want) {
			t.Fatalf("admin /now missing %q: %q", want, nowText)
		}
	}

	cfgAfter, _ := svc.loadRawBotSettings(ctx)
	if got := anyToString(cfgAfter["tg_chat_id"]); got != "555555" {
		t.Fatalf("MiniApp exec mutated persisted tg_chat_id: %q", got)
	}
}

func TestMiniAppMultiStepInteractiveStateFlow(t *testing.T) {
	svc, _, embySrv, _, _ := newBotTestEnv(t, nil)
	embySrv.users = append(embySrv.users, emby.User{ID: "user-2", Name: "bob"})
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)
	regular := &auth.Principal{UserID: "user-2", Username: "bob", Role: "user"}

	code, req := miniAppExec(t, router, regular, map[string]any{
		"callback_data": "run:request",
		"message_id":    12,
	})
	if code != http.StatusOK || req.Status != "success" || req.State != "request_input" {
		t.Fatalf("run:request did not set request_input: code=%d resp=%+v", code, req)
	}
	if !strings.Contains(miniAppJoinText(req.Messages), "求片") {
		t.Fatalf("run:request reply missing prompt: %q", miniAppJoinText(req.Messages))
	}

	menuRec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/menu", nil, regular)
	menu := decodeMiniAppJSON[miniAppMenuResponse](t, menuRec)
	if menu.State == nil || *menu.State != "request_input" {
		t.Fatalf("menu should expose request_input state, got %v", menu.State)
	}

	code, cancel := miniAppExec(t, router, regular, map[string]any{
		"callback_data": "ub_cancel_state",
		"message_id":    12,
	})
	if code != http.StatusOK || cancel.Status != "success" || cancel.State != "" {
		t.Fatalf("ub_cancel_state did not clear state: code=%d resp=%+v", code, cancel)
	}
	if !strings.Contains(miniAppJoinText(cancel.Messages), "已取消") {
		t.Fatalf("ub_cancel_state reply missing cancellation text: %q", miniAppJoinText(cancel.Messages))
	}

	menuRec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/menu", nil, regular)
	menu = decodeMiniAppJSON[miniAppMenuResponse](t, menuRec)
	if menu.State == nil || *menu.State != "" {
		t.Fatalf("menu state should be cleared, got %v", menu.State)
	}
}

func TestMiniAppGuestRegistrationAndRestrictions(t *testing.T) {
	svc, _, embySrv, _, mgr := newBotTestEnv(t, map[string]any{
		"user_bot_open_reg":       true,
		"user_bot_reg_quota_mode": "batch",
		"user_bot_reg_quota":      10,
		"user_bot_reg_batch_used": 0,
	})
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)
	ctx := context.Background()

	rejected := []struct {
		name    string
		payload map[string]any
	}{
		{"profile command", map[string]any{"guest_id": "guest-1", "text": "/profile"}},
		{"check command", map[string]any{"guest_id": "guest-1", "text": "/check"}},
		{"profile callback", map[string]any{"guest_id": "guest-1", "callback_data": "run:profile"}},
		{"plain text without state", map[string]any{"guest_id": "guest-1", "text": "hello"}},
		{"register with args", map[string]any{"guest_id": "guest-1", "text": "/register extra"}},
	}
	for _, tc := range rejected {
		code, resp := miniAppGuestExec(t, router, tc.payload)
		if code != http.StatusForbidden || resp.Error != "guest_command_not_allowed" || resp.Message != "请先登录 FBZ 账号后再使用该功能" {
			t.Fatalf("%s: expected 403 guest_command_not_allowed, got code=%d resp=%+v", tc.name, code, resp)
		}
	}

	if code, resp := miniAppGuestExec(t, router, map[string]any{"guest_id": "", "text": "/register"}); code != http.StatusBadRequest || resp.Error != "invalid_argument" {
		t.Fatalf("empty guest_id should be 400 invalid_argument, got code=%d resp=%+v", code, resp)
	}
	if code, resp := miniAppGuestExec(t, router, map[string]any{"guest_id": strings.Repeat("a", 65), "text": "/register"}); code != http.StatusBadRequest || resp.Error != "invalid_argument" {
		t.Fatalf("overlong guest_id should be 400 invalid_argument, got code=%d resp=%+v", code, resp)
	}
	if code, resp := miniAppGuestExec(t, router, map[string]any{"guest_id": "guest-1"}); code != http.StatusBadRequest || resp.Error != "invalid_argument" {
		t.Fatalf("missing text/callback should be 400 invalid_argument, got code=%d resp=%+v", code, resp)
	}

	code, codeStart := miniAppGuestExec(t, router, map[string]any{"guest_id": "guest-1", "text": "/code"})
	if code != http.StatusOK || codeStart.State != "code_input" {
		t.Fatalf("guest /code did not enter code_input: code=%d resp=%+v", code, codeStart)
	}
	code, invalidCode := miniAppGuestExec(t, router, map[string]any{"guest_id": "guest-1", "text": "INVITE-404"})
	if code != http.StatusOK || invalidCode.State != "" || !strings.Contains(miniAppJoinText(invalidCode.Messages), "注册码无效") {
		t.Fatalf("guest plain text in code_input should be accepted and dispatched: code=%d resp=%+v", code, invalidCode)
	}
	code, codeCallback := miniAppGuestExec(t, router, map[string]any{"guest_id": "guest-1", "callback_data": "run:code"})
	if code != http.StatusOK || codeCallback.State != "code_input" {
		t.Fatalf("guest run:code callback did not enter code_input: code=%d resp=%+v", code, codeCallback)
	}
	code, cancel := miniAppGuestExec(t, router, map[string]any{"guest_id": "guest-1", "callback_data": "ub_cancel_state"})
	if code != http.StatusOK || cancel.State != "" {
		t.Fatalf("guest ub_cancel_state did not clear state: code=%d resp=%+v", code, cancel)
	}

	code, regStart := miniAppGuestExec(t, router, map[string]any{"guest_id": "guest-2", "text": "/register"})
	if code != http.StatusOK || regStart.State != "register_name" {
		t.Fatalf("guest /register did not enter register_name: code=%d resp=%+v", code, regStart)
	}
	code, regDone := miniAppGuestExec(t, router, map[string]any{"guest_id": "guest-2", "text": "newguest"})
	if code != http.StatusOK || regDone.Status != "success" || regDone.State != "" {
		t.Fatalf("guest registration failed: code=%d resp=%+v", code, regDone)
	}
	doneText := miniAppJoinText(regDone.Messages)
	for _, want := range []string{"注册成功", "newguest", "密码", "有效期至"} {
		if !strings.Contains(doneText, want) {
			t.Fatalf("guest registration reply missing %q: %q", want, doneText)
		}
	}
	embySrv.mu.Lock()
	hasNewGuest := false
	for _, u := range embySrv.users {
		if u.Name == "newguest" {
			hasNewGuest = true
		}
	}
	embySrv.mu.Unlock()
	if !hasNewGuest {
		t.Fatal("guest registration did not create media server user")
	}

	if n := miniAppCountNegative(t, mgr, "tg_user_bindings"); n != 0 {
		t.Fatalf("tg_user_bindings polluted with %d negative synthetic IDs", n)
	}
	if n := miniAppCountNegative(t, mgr, "tg_bot_users"); n != 0 {
		t.Fatalf("tg_bot_users polluted with %d negative synthetic IDs", n)
	}
	var bindings int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM tg_user_bindings`).Scan(&bindings); err != nil {
		t.Fatalf("count tg_user_bindings: %v", err)
	}
	if bindings != 0 {
		t.Fatalf("guest registration must not create tg_user_bindings rows, got %d", bindings)
	}
	var regLogs int
	if err := mgr.MediaHub.Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM tg_reg_logs WHERE emby_username = 'newguest'`).Scan(&regLogs); err != nil {
		t.Fatalf("count tg_reg_logs: %v", err)
	}
	if regLogs != 1 {
		t.Fatalf("guest registration should still write one reg log, got %d", regLogs)
	}
	cfg, _ := svc.loadRawBotSettings(ctx)
	if used := anyToInt(cfg["user_bot_reg_batch_used"], 0); used != 1 {
		t.Fatalf("open registration batch counter should increment without binding, got %d", used)
	}
}

type fakeMiniAppEmbyAuth struct{}

func (f *fakeMiniAppEmbyAuth) AuthenticateByName(_ context.Context, username, password string) (*emby.AuthResult, error) {
	if username == "alice" && password == "secret" {
		return &emby.AuthResult{User: emby.User{ID: "user-1", Name: "alice"}}, nil
	}
	return nil, errors.New("invalid credentials")
}

func TestMiniAppPortalLoginJWTTokenAcceptedByAuthMiddleware(t *testing.T) {
	botSvc, _, embySrv, _, mgr := newBotTestEnv(t, nil)
	embySrv.users = append(embySrv.users, emby.User{ID: "user-1", Name: "alice"})
	localEnabled := false
	authSvc, err := auth.NewService(context.Background(), auth.ServiceConfig{
		DB:               mgr.MediaHub,
		Emby:             &fakeMiniAppEmbyAuth{},
		JWTSecret:        "0123456789abcdef0123456789abcdef",
		LocalAuthEnabled: &localEnabled,
		SessionMaxAge:    2 * time.Hour,
	})
	if err != nil {
		t.Fatalf("auth.NewService: %v", err)
	}

	router := chi.NewRouter()
	authSvc.MountPublicSettingsRoute(router)
	router.Group(func(g chi.Router) {
		g.Use(authSvc.CSRFMiddleware())
		g.Use(authSvc.AuthMiddleware())
		g.Get("/api/test/whoami", func(w http.ResponseWriter, r *http.Request) {
			p, ok := auth.PrincipalFromContext(r.Context())
			if !ok || p == nil {
				writeErrorJSON(w, http.StatusUnauthorized, "unauthorized", "authentication required")
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"status":      "success",
				"user_id":     p.UserID,
				"username":    p.Username,
				"role":        p.Role,
				"auth_source": p.AuthSource,
			})
		})
		botSvc.MountPortalRoutes(g)
	})

	loginReq := httptest.NewRequest(http.MethodPost, "/api/requests/auth", strings.NewReader(`{"username":"alice","password":"secret"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	router.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("portal login failed: code=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Status    string `json:"status"`
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
		User      struct {
			ID      string `json:"Id"`
			Name    string `json:"Name"`
			IsAdmin bool   `json:"is_admin"`
		} `json:"user"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginResp); err != nil {
		t.Fatalf("decode login response: %v body=%s", err, loginRec.Body.String())
	}
	if loginResp.Status != "success" || loginResp.Token == "" || loginResp.ExpiresAt == "" {
		t.Fatalf("portal login response missing token/expires_at: %s", loginRec.Body.String())
	}
	if loginResp.User.ID != "user-1" || loginResp.User.Name != "alice" || loginResp.User.IsAdmin {
		t.Fatalf("portal login user mismatch: %+v", loginResp.User)
	}
	if _, err := time.Parse(time.RFC3339, loginResp.ExpiresAt); err != nil {
		t.Fatalf("expires_at is not RFC3339: %q err=%v", loginResp.ExpiresAt, err)
	}
	claims, err := authSvc.TokenManager().Parse(loginResp.Token)
	if err != nil || claims == nil {
		t.Fatalf("issued token is not a valid JWT: %v", err)
	}
	if claims.Subject != "user-1" || claims.Username != "alice" || claims.Role != "user" {
		t.Fatalf("unexpected JWT claims: %+v", claims)
	}

	whoReq := httptest.NewRequest(http.MethodGet, "/api/test/whoami", nil)
	whoReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	whoRec := httptest.NewRecorder()
	router.ServeHTTP(whoRec, whoReq)
	if whoRec.Code != http.StatusOK {
		t.Fatalf("AuthMiddleware rejected Bearer token: code=%d body=%s", whoRec.Code, whoRec.Body.String())
	}
	var whoResp map[string]any
	if err := json.Unmarshal(whoRec.Body.Bytes(), &whoResp); err != nil {
		t.Fatalf("decode whoami response: %v", err)
	}
	if whoResp["user_id"] != "user-1" || whoResp["username"] != "alice" || whoResp["auth_source"] != "jwt" {
		t.Fatalf("unexpected whoami principal: %+v", whoResp)
	}

	execReq := httptest.NewRequest(http.MethodPost, "/api/user/bot/exec", strings.NewReader(`{"text":"/start"}`))
	execReq.Header.Set("Content-Type", "application/json")
	execReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	execRec := httptest.NewRecorder()
	router.ServeHTTP(execRec, execReq)
	if execRec.Code != http.StatusOK {
		t.Fatalf("Bearer-token /api/user/bot/exec failed: code=%d body=%s", execRec.Code, execRec.Body.String())
	}
	execResp := decodeMiniAppJSON[miniAppExecResponse](t, execRec)
	if execResp.Status != "success" || execResp.User == nil || execResp.User.ID != "user-1" {
		t.Fatalf("Bearer-token exec response mismatch: %+v", execResp)
	}
	if !strings.Contains(miniAppJoinText(execResp.Messages), "MediaHub") {
		t.Fatalf("Bearer-token exec did not run /start: %q", miniAppJoinText(execResp.Messages))
	}
}

func TestMiniAppBotMenuEndpoint(t *testing.T) {
	svc, _, _, _, _ := newBotTestEnv(t, map[string]any{"user_bot_open_reg": true})
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)

	guestRec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/menu", nil, nil)
	if guestRec.Code != http.StatusOK {
		t.Fatalf("guest menu failed: code=%d body=%s", guestRec.Code, guestRec.Body.String())
	}
	guest := decodeMiniAppJSON[miniAppMenuResponse](t, guestRec)
	if guest.Status != "success" || guest.Authenticated || !guest.OpenRegEnabled {
		t.Fatalf("unexpected guest menu: %+v", guest)
	}
	if guest.User != nil || guest.State != nil {
		t.Fatalf("guest menu must omit user/state: %+v", guest)
	}
	for _, cat := range []string{"account", "watch", "request"} {
		if len(guest.Categories[cat]) == 0 {
			t.Fatalf("guest menu missing category %s", cat)
		}
	}
	if _, ok := guest.Categories["admin"]; ok {
		t.Fatal("guest menu must not expose admin category")
	}

	regular := &auth.Principal{UserID: "user-9", Username: "carol", Role: "user"}
	regularRec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/menu", nil, regular)
	regularMenu := decodeMiniAppJSON[miniAppMenuResponse](t, regularRec)
	if !regularMenu.Authenticated || regularMenu.User == nil || regularMenu.User.ID != "user-9" || regularMenu.User.IsAdmin {
		t.Fatalf("unexpected regular menu: %+v", regularMenu)
	}
	if regularMenu.State == nil || *regularMenu.State != "" {
		t.Fatalf("regular menu should expose empty state, got %v", regularMenu.State)
	}
	if _, ok := regularMenu.Categories["admin"]; ok {
		t.Fatal("regular user menu must not expose admin category")
	}

	admin := &auth.Principal{UserID: "admin-9", Username: "root", Role: "admin"}
	adminRec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/menu", nil, admin)
	adminMenu := decodeMiniAppJSON[miniAppMenuResponse](t, adminRec)
	if !adminMenu.Authenticated || adminMenu.User == nil || !adminMenu.User.IsAdmin {
		t.Fatalf("unexpected admin menu: %+v", adminMenu)
	}
	adminCmds := adminMenu.Categories["admin"]
	if len(adminCmds) == 0 {
		t.Fatal("admin menu missing admin category")
	}
	foundCheck := false
	for _, cmd := range adminCmds {
		if cmd.Cmd == "/check" {
			foundCheck = true
			if cmd.Label == "" || cmd.Hint == "" {
				t.Fatalf("admin /check command metadata incomplete: %+v", cmd)
			}
		}
	}
	if !foundCheck {
		t.Fatalf("admin menu missing /check: %+v", adminCmds)
	}

	var raw map[string]any
	if err := json.Unmarshal(adminRec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw admin menu: %v", err)
	}
	categoriesRaw, _ := raw["categories"].(map[string]any)
	adminRaw, _ := categoriesRaw["admin"].([]any)
	if len(adminRaw) == 0 {
		t.Fatal("raw admin categories missing")
	}
	firstCmd, _ := adminRaw[0].(map[string]any)
	for _, key := range []string{"cmd", "label", "hint", "needs_arg", "placeholder"} {
		if _, ok := firstCmd[key]; !ok {
			t.Fatalf("command object missing key %q: %+v", key, firstCmd)
		}
	}
}

func TestMiniAppCaptureBotAPIAndHelpers(t *testing.T) {
	if got := stripBotHTML("<b>Hello</b> &amp; <code>&lt;world&gt;</code>"); got != "Hello & <world>" {
		t.Fatalf("stripBotHTML mismatch: %q", got)
	}

	markup := botInlineKeyboard(
		[]map[string]any{botButton("Go", "run:go"), {"text": "Web", "url": "https://example.com"}},
		[]map[string]any{botButton("Back", "menu:main")},
	)
	rows := parseBotInlineButtons(markup)
	if len(rows) != 2 || len(rows[0]) != 2 || len(rows[1]) != 1 {
		t.Fatalf("parseBotInlineButtons rows mismatch: %+v", rows)
	}
	if rows[0][0].Text != "Go" || rows[0][0].CallbackData != "run:go" || rows[0][1].URL != "https://example.com" || rows[1][0].Text != "Back" {
		t.Fatalf("parseBotInlineButtons fields mismatch: %+v", rows)
	}
	rawRows := parseBotInlineButtons(map[string]any{
		"inline_keyboard": []any{
			[]any{map[string]any{"text": "A", "callback_data": "a"}},
		},
	})
	if len(rawRows) != 1 || len(rawRows[0]) != 1 || rawRows[0][0].CallbackData != "a" {
		t.Fatalf("parseBotInlineButtons []any mismatch: %+v", rawRows)
	}

	capAPI := newCaptureBotAPI()
	sendRes, err := capAPI.SendMessage(context.Background(), telegram.SendMessageRequest{
		ChatID:      "-1001",
		Text:        "<b>hi</b> &amp; <i>there</i>",
		ReplyMarkup: markup,
	})
	if err != nil || sendRes == nil || sendRes.MessageID != 1000 || sendRes.ChatID != "-1001" {
		t.Fatalf("capture SendMessage mismatch: res=%+v err=%v", sendRes, err)
	}
	editRes, err := capAPI.EditMessageText(context.Background(), telegram.EditMessageRequest{
		ChatID:    "-1001",
		MessageID: 42,
		Text:      "<code>edit</code>",
	})
	if err != nil || editRes == nil || editRes.MessageID != 42 {
		t.Fatalf("capture EditMessageText mismatch: res=%+v err=%v", editRes, err)
	}
	_ = capAPI.AnswerCallbackQuery(context.Background(), "cb", "saved", false)
	_ = capAPI.AnswerCallbackQuery(context.Background(), "cb", "", false)
	messages, toast := capAPI.snapshot()
	if len(messages) != 2 || toast != "saved" {
		t.Fatalf("capture snapshot mismatch: len=%d toast=%q", len(messages), toast)
	}
	if messages[0].Mode != "send" || messages[0].ID != 1000 || messages[0].Text != "hi & there" || messages[0].HTML != "<b>hi</b> &amp; <i>there</i>" {
		t.Fatalf("captured send message mismatch: %+v", messages[0])
	}
	if messages[1].Mode != "edit" || messages[1].ID != 42 || messages[1].Text != "edit" {
		t.Fatalf("captured edit message mismatch: %+v", messages[1])
	}
	if updates, err := capAPI.GetUpdates(context.Background(), 0, 0, nil); err != nil || updates != nil {
		t.Fatalf("GetUpdates no-op mismatch: %v %v", updates, err)
	}
	if err := capAPI.DeleteMessage(context.Background(), "-1001", 1); err != nil {
		t.Fatalf("DeleteMessage no-op failed: %v", err)
	}
	if chat, err := capAPI.GetChat(context.Background(), "-1001"); err != nil || chat != nil {
		t.Fatalf("GetChat no-op mismatch: %v %v", chat, err)
	}
	if status, err := capAPI.GetChatMember(context.Background(), "-1001", "-1001"); err != nil || status != "" {
		t.Fatalf("GetChatMember no-op mismatch: %q %v", status, err)
	}
	if err := capAPI.SetMyCommands(context.Background(), nil); err != nil {
		t.Fatalf("SetMyCommands no-op failed: %v", err)
	}

	original := map[string]any{
		"tg_chat_id":                   "1,2",
		"user_bot_restriction_enabled": true,
	}
	cloned := cloneBotConfig(original)
	cloned["tg_chat_id"] = "9"
	cloned["user_bot_restriction_enabled"] = false
	if anyToString(original["tg_chat_id"]) != "1,2" || !anyToBool(original["user_bot_restriction_enabled"], false) {
		t.Fatalf("cloneBotConfig mutated shared map: %+v", original)
	}
}

func TestMiniAppVirtualBindingContext(t *testing.T) {
	svc, _, _, _, _ := newBotTestEnv(t, nil)
	virtual := &TGBinding{
		TGUserID:      "-42",
		EmbyUserID:    "user-42",
		EmbyUsername:  "vuser",
		NotifyEnabled: false,
		BoundAt:       "小程序直连",
	}
	ctx := withBotVirtualBinding(context.Background(), virtual)
	got, err := svc.botBinding(ctx, "-42")
	if err != nil || got == nil || got == virtual || *got != *virtual {
		t.Fatalf("virtual binding lookup mismatch: got=%+v err=%v", got, err)
	}
	if other, err := svc.botBinding(ctx, "-43"); err != nil || other != nil {
		t.Fatalf("virtual binding should not match another ID: got=%+v err=%v", other, err)
	}
	if none, err := svc.botBinding(context.Background(), "-42"); err != nil || none != nil {
		t.Fatalf("virtual binding should not leak outside context: got=%+v err=%v", none, err)
	}
}

func TestMiniAppBotEndpointsRequireAuthAndValidateInput(t *testing.T) {
	svc, _, _, _, _ := newBotTestEnv(t, nil)
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)

	rec := miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/exec", map[string]any{"text": "/start"}, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated exec should be 401, got %d body=%s", rec.Code, rec.Body.String())
	}
	regular := &auth.Principal{UserID: "user-1", Username: "alice", Role: "user"}
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/exec", map[string]any{}, regular)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty exec body should be 400, got %d body=%s", rec.Code, rec.Body.String())
	}
	errResp := decodeMiniAppJSON[miniAppExecResponse](t, rec)
	if errResp.Error != "invalid_argument" {
		t.Fatalf("empty exec error code mismatch: %+v", errResp)
	}
}

type miniAppErrorResponse struct {
	Status  string `json:"status"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

type miniAppDashboardResponse struct {
	Status  string `json:"status"`
	Profile struct {
		UserID            string `json:"user_id"`
		Username          string `json:"username"`
		IsAdmin           bool   `json:"is_admin"`
		BoundAt           string `json:"bound_at"`
		TGBound           bool   `json:"tg_bound"`
		Status            string `json:"status"`
		IsExpired         bool   `json:"is_expired"`
		ExpireDate        string `json:"expire_date"`
		DaysLeft          int    `json:"days_left"`
		WatchedMovies     int    `json:"watched_movies"`
		WatchedEpisodes   int    `json:"watched_episodes"`
		WatchSeconds      int64  `json:"watch_seconds"`
		WatchDurationText string `json:"watch_duration_text"`
		NowPlaying        string `json:"now_playing"`
		LastPlayed        string `json:"last_played"`
		TotalPlays        int    `json:"total_plays"`
		ServerURL         string `json:"server_url"`
	} `json:"profile"`
	LibraryCounts struct {
		Movies   int `json:"movies"`
		Series   int `json:"series"`
		Episodes int `json:"episodes"`
	} `json:"library_counts"`
	Bind115 struct {
		Bound     bool   `json:"bound"`
		Exempt    bool   `json:"exempt"`
		GateState string `json:"gate_state"`
	} `json:"bind115"`
	ServerLines []struct {
		Name      string `json:"name"`
		URL       string `json:"url"`
		Status    string `json:"status"`
		LatencyMS int64  `json:"latency_ms"`
	} `json:"server_lines"`
}

type miniAppHistoryResponse struct {
	Status     string `json:"status"`
	Page       int    `json:"page"`
	Limit      int    `json:"limit"`
	Total      int    `json:"total"`
	TotalPages int    `json:"total_pages"`
	Items      []struct {
		ItemName     string `json:"item_name"`
		ItemType     string `json:"item_type"`
		Client       string `json:"client"`
		Device       string `json:"device"`
		Date         string `json:"date"`
		Duration     int64  `json:"duration"`
		DurationText string `json:"duration_text"`
		Plays        int    `json:"plays"`
		Source       string `json:"source"`
	} `json:"items"`
}

type miniAppAdminPanelResponse struct {
	Status string `json:"status"`
	Health struct {
		EmbyOK      bool   `json:"emby_ok"`
		EmbyVersion string `json:"emby_version"`
		EmbyName    string `json:"emby_name"`
		DBOK        bool   `json:"db_ok"`
		BotEnabled  bool   `json:"bot_enabled"`
		LatencyMS   int64  `json:"latency_ms"`
	} `json:"health"`
	NowPlaying []struct {
		UserName    string `json:"user_name"`
		ItemName    string `json:"item_name"`
		SeriesName  string `json:"series_name"`
		Client      string `json:"client"`
		DeviceName  string `json:"device_name"`
		Paused      bool   `json:"paused"`
		ProgressPct int    `json:"progress_pct"`
	} `json:"now_playing"`
	Latest   []map[string]any `json:"latest"`
	Recent   []map[string]any `json:"recent"`
	Calendar []struct {
		SeriesName   string `json:"series_name"`
		EpisodeTitle string `json:"episode_title"`
		AirDate      string `json:"air_date"`
		Status       string `json:"status"`
		Season       int    `json:"season"`
		Episode      int    `json:"episode"`
	} `json:"calendar"`
	Period struct {
		Days              int              `json:"days"`
		TotalPlays        int              `json:"total_plays"`
		ActiveUsers       int              `json:"active_users"`
		TotalDurationText string           `json:"total_duration_text"`
		TopItems          []map[string]any `json:"top_items"`
		TopUsers          []map[string]any `json:"top_users"`
	} `json:"period"`
}

type miniAppAdminSearchResponse struct {
	Status       string           `json:"status"`
	Query        string           `json:"query"`
	LibraryItems []map[string]any `json:"library_items"`
	TMDBItems    []map[string]any `json:"tmdb_items"`
}

type miniAppAdminWhoisResponse struct {
	Status string `json:"status"`
	Found  bool   `json:"found"`
	User   *struct {
		ID              string `json:"id"`
		Username        string `json:"username"`
		IsAdmin         bool   `json:"is_admin"`
		IsDisabled      bool   `json:"is_disabled"`
		LastLogin       string `json:"last_login"`
		LastActivity    string `json:"last_activity"`
		ExpireDate      string `json:"expire_date"`
		DaysLeft        int    `json:"days_left"`
		Points          int    `json:"points"`
		TGBound         bool   `json:"tg_bound"`
		TGDisplay       string `json:"tg_display"`
		TGUsername      string `json:"tg_username"`
		WatchedMovies   int    `json:"watched_movies"`
		WatchedEpisodes int    `json:"watched_episodes"`
		NowPlaying      string `json:"now_playing"`
	} `json:"user"`
}

func TestMiniAppStructuredDashboardAndHistory(t *testing.T) {
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ServerName":"Probe"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer probeSrv.Close()
	lineCfg, err := json.Marshal([]map[string]string{{"name": "主线路", "url": probeSrv.URL}})
	if err != nil {
		t.Fatalf("marshal public lines: %v", err)
	}

	svc, _, embySrv, analytics, mgr := newBotTestEnv(t, map[string]any{
		"emby_public_url": string(lineCfg),
	})
	embySrv.users = append(embySrv.users, emby.User{ID: "user-1", Name: "alice"})
	analytics.history = []BotHistoryItem{
		{UserName: "alice", ItemName: "测试影片", ItemType: "Movie", Client: "Emby Web", Device: "Chrome", Date: "2026-12-20 10:00:00", Duration: 3600, Plays: 2},
		{UserName: "alice", ItemName: "第二部", ItemType: "Series", Client: "Emby Web", Device: "iPhone", Date: "2026-12-19 10:00:00", Duration: 1200, Plays: 1},
	}

	ctx := context.Background()
	exp, err := svc.botUpdateUserExpiry(ctx, "user-1", 30)
	if err != nil || exp == "" {
		t.Fatalf("botUpdateUserExpiry: exp=%q err=%v", exp, err)
	}
	today := time.Now().In(time.Local).Format("2006-01-02")
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO watch_samples (user_id, username, day, seconds, updated_at) VALUES ('user-1','alice',?,36000,'')`, today); err != nil {
		t.Fatalf("seed watch_samples: %v", err)
	}

	router := chi.NewRouter()
	svc.MountPortalRoutes(router)
	regular := &auth.Principal{UserID: "user-1", Username: "alice", Role: "user"}

	for _, path := range []string{"/api/user/bot/dashboard", "/api/user/bot/history"} {
		rec := miniAppDoJSON(t, router, http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s should be 401, got %d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/dashboard", nil, regular)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Fatalf("dashboard response leaked secret material: %s", rec.Body.String())
	}
	dash := decodeMiniAppJSON[miniAppDashboardResponse](t, rec)
	if dash.Status != "success" {
		t.Fatalf("dashboard status mismatch: %+v", dash)
	}
	if dash.Profile.UserID != "user-1" || dash.Profile.Username != "alice" || dash.Profile.IsAdmin {
		t.Fatalf("dashboard profile identity mismatch: %+v", dash.Profile)
	}
	if dash.Profile.BoundAt != "小程序直连" || dash.Profile.TGBound {
		t.Fatalf("dashboard virtual binding mismatch: %+v", dash.Profile)
	}
	if dash.Profile.Status != "active" || dash.Profile.IsExpired {
		t.Fatalf("dashboard expiry status mismatch: %+v", dash.Profile)
	}
	if dash.Profile.ExpireDate != exp {
		t.Fatalf("dashboard expire_date mismatch: got %q want %q", dash.Profile.ExpireDate, exp)
	}
	if dash.Profile.DaysLeft < 28 || dash.Profile.DaysLeft > 30 {
		t.Fatalf("dashboard days_left out of range: %d", dash.Profile.DaysLeft)
	}
	if dash.Profile.WatchSeconds != 36000 || dash.Profile.WatchDurationText != "10 小时 0 分钟" {
		t.Fatalf("dashboard watch duration mismatch: %+v", dash.Profile)
	}
	if dash.Profile.LastPlayed != "测试影片" || dash.Profile.TotalPlays != 2 {
		t.Fatalf("dashboard history summary mismatch: %+v", dash.Profile)
	}
	if dash.Profile.ServerURL != probeSrv.URL {
		t.Fatalf("dashboard server_url mismatch: got %q want %q", dash.Profile.ServerURL, probeSrv.URL)
	}
	if dash.LibraryCounts.Movies != 12 || dash.LibraryCounts.Series != 3 || dash.LibraryCounts.Episodes != 45 {
		t.Fatalf("dashboard library_counts mismatch: %+v", dash.LibraryCounts)
	}
	if dash.Bind115.Bound || dash.Bind115.Exempt || dash.Bind115.GateState != "" {
		t.Fatalf("dashboard bind115 should default unbound: %+v", dash.Bind115)
	}
	if len(dash.ServerLines) != 1 || dash.ServerLines[0].Name != "主线路" || dash.ServerLines[0].URL != probeSrv.URL ||
		dash.ServerLines[0].Status != "unchecked" || dash.ServerLines[0].LatencyMS != 0 {
		t.Fatalf("dashboard server_lines mismatch: %+v", dash.ServerLines)
	}

	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/dashboard?probe=1", nil, regular)
	if rec.Code != http.StatusOK {
		t.Fatalf("dashboard probe should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	dash = decodeMiniAppJSON[miniAppDashboardResponse](t, rec)
	if len(dash.ServerLines) != 1 || dash.ServerLines[0].Status != "online" || dash.ServerLines[0].LatencyMS < 0 {
		t.Fatalf("dashboard probe should report online: %+v", dash.ServerLines)
	}

	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/history?page=0&limit=100", nil, regular)
	if rec.Code != http.StatusOK {
		t.Fatalf("history should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	hist := decodeMiniAppJSON[miniAppHistoryResponse](t, rec)
	if hist.Status != "success" || hist.Page != 1 || hist.Limit != 30 || hist.Total != 2 || hist.TotalPages != 1 {
		t.Fatalf("history envelope mismatch: %+v", hist)
	}
	if len(hist.Items) != 2 {
		t.Fatalf("history items mismatch: %+v", hist.Items)
	}
	first := hist.Items[0]
	if first.ItemName != "测试影片" || first.ItemType != "Movie" || first.Client != "Emby Web" || first.Device != "Chrome" ||
		first.Duration != 3600 || first.DurationText != "1 小时 0 分钟" || first.Plays != 2 {
		t.Fatalf("history first item mismatch: %+v", first)
	}
}

func TestMiniAppStructuredPasswordAndRenew(t *testing.T) {
	svc, _, embySrv, _, mgr := newBotTestEnv(t, nil)
	embySrv.users = append(embySrv.users, emby.User{ID: "user-1", Name: "alice"})
	embySrv.mu.Lock()
	embySrv.passwords["user-1"] = "oldpassword"
	embySrv.mu.Unlock()

	router := chi.NewRouter()
	svc.MountPortalRoutes(router)
	regular := &auth.Principal{UserID: "user-1", Username: "alice", Role: "user"}

	rec := miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/password", map[string]any{
		"current_password": "oldpassword", "new_password": "newpassword123",
	}, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated password should be 401, got %d", rec.Code)
	}

	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/password", map[string]any{
		"current_password": "oldpassword", "new_password": "short",
	}, regular)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("short password should be 400, got %d body=%s", rec.Code, rec.Body.String())
	}
	if errResp := decodeMiniAppJSON[miniAppErrorResponse](t, rec); errResp.Error != "invalid_argument" {
		t.Fatalf("short password error code mismatch: %+v", errResp)
	}

	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/password", map[string]any{
		"current_password": "wrongpassword", "new_password": "newpassword123",
	}, regular)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong current password should be 400, got %d body=%s", rec.Code, rec.Body.String())
	}

	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/password", map[string]any{
		"current_password": "oldpassword", "new_password": "newpassword123",
	}, regular)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid password change should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	pwResp := decodeMiniAppJSON[miniAppExecResponse](t, rec)
	if pwResp.Status != "success" || pwResp.Message != "密码修改成功，已同步到 FBZ" {
		t.Fatalf("password response mismatch: %+v", pwResp)
	}
	if strings.Contains(rec.Body.String(), "newpassword123") || strings.Contains(rec.Body.String(), "oldpassword") {
		t.Fatalf("password response leaked credentials: %s", rec.Body.String())
	}
	embySrv.mu.Lock()
	synced := embySrv.passwords["user-1"]
	embySrv.mu.Unlock()
	if synced != "newpassword123" {
		t.Fatalf("password was not synced to botEmby: %q", synced)
	}

	ctx := context.Background()
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx,
		`INSERT INTO invitations (code, days, used_count, max_uses, type) VALUES ('RENEW-30', 30, 0, 1, 'renew')`); err != nil {
		t.Fatalf("seed invitation: %v", err)
	}
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/renew", map[string]any{"code": "RENEW-30"}, regular)
	if rec.Code != http.StatusOK {
		t.Fatalf("renew should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var renewResp struct {
		Status     string `json:"status"`
		Message    string `json:"message"`
		Days       int    `json:"days"`
		ExpireDate string `json:"expire_date"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &renewResp); err != nil {
		t.Fatalf("decode renew response: %v", err)
	}
	if renewResp.Status != "success" || renewResp.Message != "续期成功" || renewResp.Days != 30 || renewResp.ExpireDate == "" {
		t.Fatalf("renew response mismatch: %+v", renewResp)
	}
	if got := svc.botUserExpiry(ctx, "user-1"); got != renewResp.ExpireDate {
		t.Fatalf("renew did not persist users_meta expiry: got %q want %q", got, renewResp.ExpireDate)
	}

	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/renew", map[string]any{"code": "RENEW-30"}, regular)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("reused renew code should be 400, got %d body=%s", rec.Code, rec.Body.String())
	}
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/renew", map[string]any{"code": ""}, regular)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty renew code should be 400, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestMiniAppStructuredAdminEndpoints(t *testing.T) {
	svc, _, embySrv, analytics, _ := newBotTestEnv(t, nil)
	embySrv.users = append(embySrv.users,
		emby.User{ID: "user-1", Name: "alice", LastLoginDate: "2026-12-20T10:00:00Z", LastActivityDate: "2026-12-20T11:00:00Z"},
		emby.User{ID: "admin-2", Name: "boss", Policy: emby.UserPolicy{IsAdministrator: true}},
	)
	analytics.history = []BotHistoryItem{
		{UserName: "alice", ItemName: "测试影片", ItemType: "Movie", Client: "Emby Web", Device: "Chrome", Date: "2026-12-20 10:00:00", Duration: 3600, Plays: 2},
		{UserName: "boss", ItemName: "第二部", ItemType: "Series", Client: "Emby Web", Device: "TV", Date: "2026-12-19 10:00:00", Duration: 1200, Plays: 1},
	}

	router := chi.NewRouter()
	svc.MountPortalRoutes(router)
	regular := &auth.Principal{UserID: "user-1", Username: "alice", Role: "user"}
	admin := &auth.Principal{UserID: "admin-1", Username: "root", Role: "admin"}

	adminGets := []string{
		"/api/user/bot/admin/panel",
		"/api/user/bot/admin/search?q=测试",
		"/api/user/bot/admin/whois?username=alice",
	}
	for _, path := range adminGets {
		rec := miniAppDoJSON(t, router, http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s should be 401, got %d body=%s", path, rec.Code, rec.Body.String())
		}
		rec = miniAppDoJSON(t, router, http.MethodGet, path, nil, regular)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("non-admin %s should be 403, got %d body=%s", path, rec.Code, rec.Body.String())
		}
		if errResp := decodeMiniAppJSON[miniAppErrorResponse](t, rec); errResp.Error != "forbidden" {
			t.Fatalf("non-admin %s error code mismatch: %+v", path, errResp)
		}
	}
	rec := miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/admin/restart", map[string]any{"confirm": true}, regular)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin restart should be 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	if embySrv.restarted {
		t.Fatal("non-admin restart must not call RestartServer")
	}

	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/admin/panel?days=30", nil, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin panel should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	panel := decodeMiniAppJSON[miniAppAdminPanelResponse](t, rec)
	if panel.Status != "success" {
		t.Fatalf("admin panel status mismatch: %+v", panel)
	}
	if !panel.Health.EmbyOK || panel.Health.EmbyVersion != "4.8.10" || panel.Health.EmbyName != "FakeFBZ" || !panel.Health.DBOK || !panel.Health.BotEnabled {
		t.Fatalf("admin panel health mismatch: %+v", panel.Health)
	}
	if len(panel.NowPlaying) != 1 || panel.NowPlaying[0].UserName != "ikirito" || panel.NowPlaying[0].ItemName != "测试影片" || panel.NowPlaying[0].ProgressPct != 50 {
		t.Fatalf("admin panel now_playing mismatch: %+v", panel.NowPlaying)
	}
	if len(panel.Latest) != 1 || panel.Latest[0]["name"] != "测试影片" {
		t.Fatalf("admin panel latest mismatch: %+v", panel.Latest)
	}
	if len(panel.Recent) != 2 || panel.Recent[0]["item_name"] != "测试影片" || panel.Recent[0]["user_name"] != "alice" {
		t.Fatalf("admin panel recent mismatch: %+v", panel.Recent)
	}
	if len(panel.Calendar) != 1 || panel.Calendar[0].SeriesName != "测试剧" || panel.Calendar[0].Season != 1 || panel.Calendar[0].Episode != 2 {
		t.Fatalf("admin panel calendar mismatch: %+v", panel.Calendar)
	}
	if panel.Period.Days != 30 || panel.Period.TotalPlays != 5 || panel.Period.ActiveUsers != 1 || panel.Period.TotalDurationText != "1 小时 0 分钟" {
		t.Fatalf("admin panel period mismatch: %+v", panel.Period)
	}
	if len(panel.Period.TopItems) != 1 || len(panel.Period.TopUsers) != 1 {
		t.Fatalf("admin panel period rankings mismatch: %+v", panel.Period)
	}

	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/admin/search?q=测试", nil, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin search should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	search := decodeMiniAppJSON[miniAppAdminSearchResponse](t, rec)
	if search.Status != "success" || search.Query != "测试" || len(search.LibraryItems) != 1 || search.LibraryItems[0]["name"] != "测试影片" {
		t.Fatalf("admin search mismatch: %+v", search)
	}
	if search.TMDBItems == nil || len(search.TMDBItems) != 0 {
		t.Fatalf("admin search tmdb_items should be an empty array: %+v", search.TMDBItems)
	}
	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/admin/search", nil, admin)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("admin search without q should be 400, got %d", rec.Code)
	}

	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/admin/whois?username=alice", nil, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin whois should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	whois := decodeMiniAppJSON[miniAppAdminWhoisResponse](t, rec)
	if whois.Status != "success" || !whois.Found || whois.User == nil {
		t.Fatalf("admin whois mismatch: %+v", whois)
	}
	if whois.User.ID != "user-1" || whois.User.Username != "alice" || whois.User.IsAdmin || whois.User.IsDisabled {
		t.Fatalf("admin whois user mismatch: %+v", whois.User)
	}
	if whois.User.LastLogin != "2026-12-20T10:00:00Z" || whois.User.LastActivity != "2026-12-20T11:00:00Z" {
		t.Fatalf("admin whois activity mismatch: %+v", whois.User)
	}
	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/admin/whois?username=boss", nil, admin)
	whois = decodeMiniAppJSON[miniAppAdminWhoisResponse](t, rec)
	if rec.Code != http.StatusOK || !whois.Found || whois.User == nil || !whois.User.IsAdmin {
		t.Fatalf("admin whois boss mismatch: code=%d resp=%+v", rec.Code, whois)
	}
	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/admin/whois?username=nobody", nil, admin)
	whois = decodeMiniAppJSON[miniAppAdminWhoisResponse](t, rec)
	if rec.Code != http.StatusOK || whois.Status != "success" || whois.Found || whois.User != nil {
		t.Fatalf("admin whois unknown user mismatch: code=%d resp=%+v", rec.Code, whois)
	}
	rec = miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/admin/whois", nil, admin)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("admin whois without username should be 400, got %d", rec.Code)
	}

	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/admin/restart", map[string]any{"confirm": false}, admin)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("restart without confirm should be 400, got %d body=%s", rec.Code, rec.Body.String())
	}
	if errResp := decodeMiniAppJSON[miniAppErrorResponse](t, rec); errResp.Error != "confirm_required" {
		t.Fatalf("restart without confirm error code mismatch: %+v", errResp)
	}
	if embySrv.restarted {
		t.Fatal("restart without confirm must not call RestartServer")
	}
	rec = miniAppDoJSON(t, router, http.MethodPost, "/api/user/bot/admin/restart", map[string]any{"confirm": true}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("restart with confirm should be 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	restartResp := decodeMiniAppJSON[miniAppExecResponse](t, rec)
	if restartResp.Status != "success" || restartResp.Message != "已发送重启指令，媒体服务器将在稍后恢复" {
		t.Fatalf("restart response mismatch: %+v", restartResp)
	}
	if !embySrv.restarted {
		t.Fatal("restart with confirm must call RestartServer")
	}
}

func TestMiniAppFBZPublicStatsProxy(t *testing.T) {
	svc, _, _, _, _ := newBotTestEnv(t, nil)
	router := chi.NewRouter()
	svc.MountPortalRoutes(router)

	var seenQueries []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenQueries = append(seenQueries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"online":true,"version":"0.2.44","summary":{"publicItems":224567,"movies":12000}}`))
	}))
	defer upstream.Close()

	origURL := fbzPublicStatsUpstreamURL
	fbzPublicStatsUpstreamURL = upstream.URL + "/api/public/stats"
	t.Cleanup(func() { fbzPublicStatsUpstreamURL = origURL })

	// 1. 免登录 GET /api/user/bot/fbz-public-stats
	rec := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/fbz-public-stats", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}
	var statsResp struct {
		Online  bool   `json:"online"`
		Version string `json:"version"`
		Summary struct {
			PublicItems int `json:"publicItems"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &statsResp); err != nil {
		t.Fatalf("decode stats response: %v body=%s", err, rec.Body.String())
	}
	if !statsResp.Online || statsResp.Version != "0.2.44" || statsResp.Summary.PublicItems != 224567 {
		t.Fatalf("unexpected stats payload: %+v", statsResp)
	}

	// 2. 透传 ?refresh=1
	recRefresh := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/fbz-public-stats?refresh=1", nil, nil)
	if recRefresh.Code != http.StatusOK {
		t.Fatalf("expected 200 for refresh=1, got %d body=%s", recRefresh.Code, recRefresh.Body.String())
	}
	if len(seenQueries) != 2 || seenQueries[0] != "" || seenQueries[1] != "refresh=1" {
		t.Fatalf("unexpected upstream queries: %+v", seenQueries)
	}

	// 3. 上游返回 502 HTML 时返回干净 JSON 502 且不含 <html
	htmlUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`<html><body><h1>502 Bad Gateway</h1></body></html>`))
	}))
	defer htmlUpstream.Close()
	fbzPublicStatsUpstreamURL = htmlUpstream.URL + "/api/public/stats"

	recErr := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/fbz-public-stats", nil, nil)
	if recErr.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on upstream html error, got %d body=%s", recErr.Code, recErr.Body.String())
	}
	bodyLower := strings.ToLower(recErr.Body.String())
	if strings.Contains(bodyLower, "<html") {
		t.Fatalf("error response leaked HTML: %s", recErr.Body.String())
	}
	var errPayload map[string]string
	if err := json.Unmarshal(recErr.Body.Bytes(), &errPayload); err != nil {
		t.Fatalf("error response is not valid JSON: %v body=%s", err, recErr.Body.String())
	}
	if errPayload["error"] != "upstream_unavailable" || errPayload["message"] != "FBZ 实时统计暂不可用" {
		t.Fatalf("unexpected 502 JSON payload: %+v", errPayload)
	}

	// 4. 上游返回 302 重定向时不跟随跳转，返回干净 JSON 502
	redirectTargetHit := false
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectTargetHit = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"summary":{"publicItems":1}}`))
	}))
	defer redirectTarget.Close()
	redirectUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL, http.StatusFound)
	}))
	defer redirectUpstream.Close()
	fbzPublicStatsUpstreamURL = redirectUpstream.URL + "/api/public/stats"

	recRedir := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/fbz-public-stats", nil, nil)
	if recRedir.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on upstream redirect, got %d body=%s", recRedir.Code, recRedir.Body.String())
	}
	if redirectTargetHit {
		t.Fatal("fbz-public-stats proxy must not follow upstream redirects")
	}

	// 5. 默认地址下支持 MH_FBZ_PUBLIC_STATS_URL 环境变量覆盖
	fbzPublicStatsUpstreamURL = defaultFBZPublicStatsUpstreamURL
	t.Setenv("MH_FBZ_PUBLIC_STATS_URL", upstream.URL+"/api/public/stats")
	recEnv := miniAppDoJSON(t, router, http.MethodGet, "/api/user/bot/fbz-public-stats", nil, nil)
	if recEnv.Code != http.StatusOK {
		t.Fatalf("expected 200 via MH_FBZ_PUBLIC_STATS_URL, got %d body=%s", recEnv.Code, recEnv.Body.String())
	}
}
