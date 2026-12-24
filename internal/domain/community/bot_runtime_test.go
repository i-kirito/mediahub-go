package community

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
	"mediahub-go/internal/platform/db"
)

type fakeBotTG struct {
	mu        sync.Mutex
	updates   []telegram.Update
	sent      []telegram.SendMessageRequest
	edits     []telegram.EditMessageRequest
	deleted   []int64
	callbacks []string
	chat      map[string]*telegram.ChatInfo
}

func (f *fakeBotTG) GetUpdates(context.Context, int64, int, []string) ([]telegram.Update, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.updates
	f.updates = nil
	return out, nil
}

func (f *fakeBotTG) SendMessage(_ context.Context, req telegram.SendMessageRequest) (*telegram.MessageResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, req)
	return &telegram.MessageResult{MessageID: int64(len(f.sent)), ChatID: req.ChatID}, nil
}

func (f *fakeBotTG) EditMessageText(_ context.Context, req telegram.EditMessageRequest) (*telegram.MessageResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.edits = append(f.edits, req)
	return &telegram.MessageResult{MessageID: req.MessageID, ChatID: req.ChatID}, nil
}

func (f *fakeBotTG) DeleteMessage(_ context.Context, _ string, messageID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, messageID)
	return nil
}

func (f *fakeBotTG) AnswerCallbackQuery(_ context.Context, callbackID, _ string, _ bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.callbacks = append(f.callbacks, callbackID)
	return nil
}

func (f *fakeBotTG) GetChat(_ context.Context, chatID string) (*telegram.ChatInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.chat != nil {
		if c, ok := f.chat[chatID]; ok {
			return c, nil
		}
	}
	return &telegram.ChatInfo{ID: mustParseInt64(chatID), Type: "private", Username: "user_" + chatID, Title: "User " + chatID}, nil
}

func (f *fakeBotTG) GetChatMember(context.Context, string, string) (string, error) {
	return "member", nil
}

func (f *fakeBotTG) SetMyCommands(context.Context, []telegram.BotCommand) error { return nil }

func (f *fakeBotTG) lastText() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return ""
	}
	return f.sent[len(f.sent)-1].Text
}

func (f *fakeBotTG) allText() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for _, m := range f.sent {
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	return b.String()
}

type fakeBotEmby struct {
	mu        sync.Mutex
	users     []emby.User
	nextID    int
	createErr error
	policies  map[string]emby.UserPolicy
	passwords map[string]string
	restarted bool
}

func (f *fakeBotEmby) Configured() bool           { return true }
func (f *fakeBotEmby) Ping(context.Context) error { return nil }
func (f *fakeBotEmby) GetSystemInfo(context.Context) (*emby.SystemInfo, error) {
	return &emby.SystemInfo{ServerName: "FakeFBZ", Version: "4.8.10"}, nil
}
func (f *fakeBotEmby) AuthenticateByName(_ context.Context, username, password string) (*emby.AuthResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if strings.EqualFold(u.Name, username) {
			if pw, ok := f.passwords[u.ID]; ok && pw != "" && pw != password {
				return nil, errors.New("bad password")
			}
			return &emby.AuthResult{User: u, AccessToken: "token"}, nil
		}
	}
	return nil, errors.New("not found")
}
func (f *fakeBotEmby) GetUsers(context.Context) ([]emby.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]emby.User(nil), f.users...), nil
}
func (f *fakeBotEmby) GetUserByID(_ context.Context, userID string) (*emby.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == userID {
			cp := u
			return &cp, nil
		}
	}
	return nil, errors.New("not found")
}
func (f *fakeBotEmby) CreateUser(_ context.Context, name string) (*emby.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.nextID++
	u := emby.User{ID: "uuid-" + name, Name: name}
	f.users = append(f.users, u)
	if f.passwords == nil {
		f.passwords = map[string]string{}
	}
	return &u, nil
}
func (f *fakeBotEmby) CreateUserWithPassword(_ context.Context, name, password string) (*emby.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return nil, f.createErr
	}
	f.nextID++
	u := emby.User{ID: "uuid-" + name, Name: name}
	f.users = append(f.users, u)
	if f.passwords == nil {
		f.passwords = map[string]string{}
	}
	f.passwords[u.ID] = password
	return &u, nil
}
func (f *fakeBotEmby) SetUserPasswordWithToken(_ context.Context, userID, currentPw, newPw, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.passwords == nil {
		f.passwords = map[string]string{}
	}
	if currentPw != "" && f.passwords[userID] != "" && f.passwords[userID] != currentPw {
		return errors.New("bad current password")
	}
	f.passwords[userID] = newPw
	return nil
}
func (f *fakeBotEmby) SetUserPassword(_ context.Context, userID, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.passwords == nil {
		f.passwords = map[string]string{}
	}
	f.passwords[userID] = password
	return nil
}
func (f *fakeBotEmby) DeleteUser(_ context.Context, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	kept := f.users[:0]
	for _, u := range f.users {
		if u.ID != userID {
			kept = append(kept, u)
		}
	}
	f.users = kept
	return nil
}
func (f *fakeBotEmby) UpdateUserPolicy(_ context.Context, userID string, policy emby.UserPolicy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.policies == nil {
		f.policies = map[string]emby.UserPolicy{}
	}
	f.policies[userID] = policy
	return nil
}
func (f *fakeBotEmby) GetActiveSessions(context.Context) ([]emby.SessionInfo, error) {
	return []emby.SessionInfo{{
		UserName:       "ikirito",
		Client:         "Emby Web",
		DeviceName:     "Chrome",
		NowPlayingItem: &emby.MediaItem{Name: "测试影片", Type: "Movie", RunTimeTicks: 3600},
		PlayState:      &emby.PlayState{PositionTicks: 1800},
	}}, nil
}
func (f *fakeBotEmby) QueryItems(context.Context, emby.ItemQueryOptions) ([]emby.MediaItem, error) {
	return []emby.MediaItem{{ID: "i1", Name: "测试影片", Type: "Movie", ProductionYear: 2026}}, nil
}
func (f *fakeBotEmby) GetItemCounts(context.Context) (*emby.ItemCounts, error) {
	return &emby.ItemCounts{MovieCount: 12, SeriesCount: 3, EpisodeCount: 45}, nil
}
func (f *fakeBotEmby) RestartServer(context.Context) error {
	f.restarted = true
	return nil
}

type fakeBotAnalytics struct {
	history []BotHistoryItem
}

func (f *fakeBotAnalytics) BotOverview(context.Context) (BotOverviewData, error) {
	return BotOverviewData{
		TotalPlays: 100, ActiveUsers: 8, TotalDuration: 7200,
		LibraryMovies: 12, LibrarySeries: 3, LibraryEps: 45,
		Sessions: []BotSession{{UserName: "ikirito", ItemName: "测试影片", Client: "Emby Web"}},
	}, nil
}
func (f *fakeBotAnalytics) BotHistory(context.Context, string, string, int, int) ([]BotHistoryItem, int, error) {
	return f.history, len(f.history), nil
}
func (f *fakeBotAnalytics) BotTopItems(context.Context, int, int) ([]BotTopItem, error) {
	return []BotTopItem{{Name: "测试影片", Plays: 5, Duration: 3600}}, nil
}
func (f *fakeBotAnalytics) BotTopUsers(context.Context, int, int) ([]BotTopUser, error) {
	return []BotTopUser{{Name: "ikirito", Plays: 5, Duration: 3600}}, nil
}
func (f *fakeBotAnalytics) BotTrend(context.Context, int) ([]BotTrendPoint, error) {
	return []BotTrendPoint{{Date: "2026-12-18", Plays: 5, Duration: 3600}}, nil
}

type fakeBotCalendar struct{}

func (f *fakeBotCalendar) BotTodayCalendar(context.Context) ([]BotCalendarEntry, error) {
	return []BotCalendarEntry{{SeriesName: "测试剧", Season: 1, Episode: 2, AirDate: time.Now().Format("2006-01-02")}}, nil
}

func openBotTestDB(t *testing.T) *db.Manager {
	t.Helper()
	dir := t.TempDir()
	mgr, err := db.Open(context.Background(), db.Options{
		MediaHubDBPath:     filepath.Join(dir, "mediahub.db"),
		TelemetryDBPath:    filepath.Join(dir, "telemetry.db"),
		MediaHubMigrations: os.DirFS(filepath.Join("..", "..", "..", "migrations", "mediahub")),
	})
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = mgr.Close() })
	return mgr
}

func newBotTestEnv(t *testing.T, overrides map[string]any) (*Service, *fakeBotTG, *fakeBotEmby, *fakeBotAnalytics, *db.Manager) {
	t.Helper()
	mgr := openBotTestDB(t)
	cfg := map[string]any{
		"enable_bot":                    true,
		"tg_bot_token":                  "123456:TEST-TOKEN",
		"tg_chat_id":                    "999999",
		"user_bot_portal_url":           "https://portal.example.com",
		"user_bot_open_reg":             true,
		"user_bot_reg_days":             30,
		"user_bot_reg_quota_mode":       "total",
		"user_bot_reg_quota":            10,
		"user_bot_group_enabled":        false,
		"user_bot_open_reg_notify_user": false,
		"admin_tg_ids":                  []any{float64(999999)},
	}
	for k, v := range overrides {
		cfg[k] = v
	}
	raw, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	tg := &fakeBotTG{}
	embySrv := &fakeBotEmby{
		users:     []emby.User{{ID: "legacy-ikirito", Name: "ikirito"}},
		passwords: map[string]string{"legacy-ikirito": "secret"},
	}
	analytics := &fakeBotAnalytics{}
	svc := NewService(
		WithDB(mgr.MediaHub.Reader, mgr.MediaHub.Writer),
		WithConfigFile(cfgPath),
		WithBotMediaServer(embySrv),
		WithBotAnalyticsProvider(analytics),
		WithBotCalendarProvider(&fakeBotCalendar{}),
		WithBotTelegramFactory(func(string) (BotTelegramAPI, error) { return tg, nil }),
		WithDryRun(false),
	)
	if err := svc.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return svc, tg, embySrv, analytics, mgr
}

func botTestUpdate(updateID, userID int64, chatID int64, chatType, username, text string) telegram.Update {
	return telegram.Update{
		UpdateID: updateID,
		Message: &telegram.IncomingMessage{
			MessageID: updateID,
			Chat:      telegram.IncomingChat{ID: chatID, Type: chatType},
			From:      &telegram.IncomingUser{ID: userID, FirstName: username, Username: username},
			Text:      text,
		},
	}
}

func (s *Service) testBotDispatch(t *testing.T, tg *fakeBotTG, update telegram.Update) {
	t.Helper()
	cfg, err := s.loadRawBotSettings(context.Background())
	if err != nil {
		t.Fatalf("loadRawBotSettings: %v", err)
	}
	s.processBotUpdate(context.Background(), tg, cfg, update)
}

func TestBotRuntimeStartHelpAndBindRetiredPoints(t *testing.T) {
	svc, tg, _, _, mgr := newBotTestEnv(t, nil)
	ctx := context.Background()

	svc.testBotDispatch(t, tg, botTestUpdate(1, 10001, 10001, "private", "alice", "/start"))
	if !strings.Contains(tg.lastText(), "MediaHub") || !strings.Contains(tg.lastText(), "/bind") {
		t.Fatalf("/start reply missing the home card: %q", tg.lastText())
	}
	if strings.Contains(tg.lastText(), "/checkin") || strings.Contains(tg.lastText(), "/points") {
		t.Fatalf("help text must not advertise retired point commands: %q", tg.lastText())
	}

	// /bind authenticates against the fake media server and stores the legacy canonical ID.
	svc.testBotDispatch(t, tg, botTestUpdate(2, 10001, 10001, "private", "alice", "/bind ikirito secret"))
	if !strings.Contains(tg.lastText(), "绑定成功") {
		t.Fatalf("/bind failed: %q", tg.lastText())
	}
	b, err := svc.botBinding(ctx, "10001")
	if err != nil || b == nil || b.EmbyUserID != "legacy-ikirito" || b.EmbyUsername != "ikirito" {
		t.Fatalf("unexpected binding: %+v err=%v", b, err)
	}

	// Point commands are retired: they must not be handled and must not award points.
	for i, cmd := range []string{"/points", "/checkin", "/rank", "/shop", "/rob", "/quest"} {
		svc.testBotDispatch(t, tg, botTestUpdate(int64(10+i), 10001, 10001, "private", "alice", cmd))
		if !strings.Contains(tg.lastText(), "未知命令") {
			t.Fatalf("%s should be retired, got %q", cmd, tg.lastText())
		}
	}
	var logs int
	_ = mgr.MediaHub.Writer.QueryRowContext(ctx, `SELECT COUNT(*) FROM point_logs WHERE user_id = 'legacy-ikirito'`).Scan(&logs)
	if logs != 0 {
		t.Fatalf("retired commands must not write point_logs, got %d", logs)
	}
}

func TestBotRuntimeOpenRegisterFlowAndQuota(t *testing.T) {
	svc, tg, embySrv, _, mgr := newBotTestEnv(t, map[string]any{
		"user_bot_open_reg":  true,
		"user_bot_reg_quota": 10,
	})
	ctx := context.Background()

	svc.testBotDispatch(t, tg, botTestUpdate(1, 20001, 20001, "private", "bob", "/register"))
	if !strings.Contains(tg.lastText(), "注册新账号") {
		t.Fatalf("expected username prompt, got %q", tg.lastText())
	}
	svc.testBotDispatch(t, tg, botTestUpdate(2, 20001, 20001, "private", "bob", "bobuser"))
	if !strings.Contains(tg.lastText(), "注册成功") {
		t.Fatalf("expected registration success, got %q", tg.lastText())
	}
	if len(embySrv.users) != 2 {
		t.Fatalf("expected 2 emby users after register, got %d", len(embySrv.users))
	}
	b, _ := svc.botBinding(ctx, "20001")
	if b == nil || b.EmbyUsername != "bobuser" {
		t.Fatalf("expected binding for bobuser, got %+v", b)
	}
	var regLogs int
	_ = mgr.MediaHub.Writer.QueryRowContext(ctx, `SELECT COUNT(*) FROM tg_reg_logs WHERE emby_username = 'bobuser'`).Scan(&regLogs)
	if regLogs != 1 {
		t.Fatalf("expected 1 reg log, got %d", regLogs)
	}
	// The registration quota counter should be preserved across settings saves.
	cfg, _ := svc.loadRawBotSettings(ctx)
	cfg["user_bot_reg_batch_used"] = 0
	if err := svc.setKVJSON(ctx, "bot_settings", cfg); err != nil {
		t.Fatalf("setKVJSON: %v", err)
	}
	allowed, reason := svc.botOpenRegAllowed(ctx, cfg)
	if !allowed {
		t.Fatalf("expected open reg still allowed: %s", reason)
	}
}

func TestBotRuntimeTransferAndLotteryRetired(t *testing.T) {
	svc, tg, embySrv, _, mgr := newBotTestEnv(t, map[string]any{})
	ctx := context.Background()
	embySrv.users = append(embySrv.users, emby.User{ID: "fbz-a", Name: "alice"}, emby.User{ID: "fbz-b", Name: "bob"})
	_, _ = mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO users_meta (user_id, points, expire_date) VALUES ('u-a', 500, '2027-01-01'), ('u-b', 50, '2027-01-01')`)
	_ = svc.botUpsertBinding(ctx, TGBinding{TGUserID: "30001", EmbyUserID: "u-a", EmbyUsername: "alice", TGUsername: "alice"})
	_ = svc.botUpsertBinding(ctx, TGBinding{TGUserID: "30002", EmbyUserID: "u-b", EmbyUsername: "bob", TGUsername: "bob"})

	for i, cmd := range []string{"/transfer @bob 100", "/gift @bob 100", "/lottery 1234", "/scratch", "/hb 100 2", "/pk 100", "/upk @bob 100"} {
		svc.testBotDispatch(t, tg, botTestUpdate(int64(i+1), 30001, 30001, "private", "alice", cmd))
		if !strings.Contains(tg.lastText(), "未知命令") {
			t.Fatalf("%s should be retired, got %q", cmd, tg.lastText())
		}
	}
	if got := svc.botUserPoints(ctx, "u-a"); got != 500 {
		t.Fatalf("sender balance must stay 500, got %d", got)
	}
	if got := svc.botUserPoints(ctx, "u-b"); got != 50 {
		t.Fatalf("receiver balance must stay 50, got %d", got)
	}
}

func TestBotRuntimeWebhookAuthAndDispatch(t *testing.T) {
	svc, tg, _, _, _ := newBotTestEnv(t, map[string]any{"webhook_token": "hook-secret"})
	body, _ := json.Marshal(botTestUpdate(1, 40001, 40001, "private", "carol", "/help"))
	// Missing token -> 401.
	req := httptest.NewRequest(http.MethodPost, "/api/bot/webhook", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	svc.HandleBotWebhook(rec, req)
	if rec.Code != 401 {
		t.Fatalf("expected 401 without webhook token, got %d", rec.Code)
	}
	// With token -> 200 and command processed.
	req2 := httptest.NewRequest(http.MethodPost, "/api/bot/webhook", strings.NewReader(string(body)))
	req2.Header.Set("X-Telegram-Bot-Api-Secret-Token", "hook-secret")
	rec2 := httptest.NewRecorder()
	svc.HandleBotWebhook(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("expected 200 with webhook token, got %d body=%s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(tg.lastText(), "MediaHub 机器人") {
		t.Fatalf("webhook did not dispatch /help: %q", tg.lastText())
	}
}

func TestBotRuntimeAdminCommands(t *testing.T) {
	svc, tg, embySrv, _, _ := newBotTestEnv(t, nil)
	ctx := context.Background()
	svc.testBotDispatch(t, tg, botTestUpdate(1, 999999, 999999, "private", "admin", "/check"))
	if !strings.Contains(tg.lastText(), "连通性检查") {
		t.Fatalf("expected /check status, got %q", tg.lastText())
	}
	svc.testBotDispatch(t, tg, botTestUpdate(2, 999999, 999999, "private", "admin", "/now"))
	if !strings.Contains(tg.lastText(), "测试影片") {
		t.Fatalf("expected /now session, got %q", tg.lastText())
	}
	svc.testBotDispatch(t, tg, botTestUpdate(3, 999999, 999999, "private", "admin", "/emby_restart"))
	if !strings.Contains(tg.lastText(), "确认") {
		t.Fatalf("expected restart confirmation, got %q", tg.lastText())
	}
	svc.testBotDispatch(t, tg, botTestUpdate(4, 999999, 999999, "private", "admin", "/emby_restart confirm"))
	if !embySrv.restarted {
		t.Fatalf("expected RestartServer called")
	}
	svc.testBotDispatch(t, tg, botTestUpdate(5, 999999, 999999, "private", "admin", "/whois ikirito"))
	if !strings.Contains(tg.lastText(), "用户信息") {
		t.Fatalf("expected /whois info, got %q", tg.lastText())
	}
	_ = ctx
}

func TestLegacyPointsBridgeAlignsPortalAndBot(t *testing.T) {
	svc, _, _, _, mgr := newBotTestEnv(t, nil)
	ctx := context.Background()
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO users_meta (user_id, points, expire_date) VALUES ('legacy-1', 471, '2027-01-01')`); err != nil {
		t.Fatalf("seed users_meta: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO point_logs (user_id, username, action, amount, balance, created_at) VALUES ('legacy-1','ikirito','旧记录',20,471,'2026-01-01 00:00:00')`); err != nil {
		t.Fatalf("seed point_logs: %v", err)
	}
	// Portal principal uses the new local/FBZ UUID; the bridge resolves the
	// legacy points account by username so both surfaces show 471.
	pb, err := svc.GetPointsBalance(ctx, "portal-uuid", "ikirito")
	if err != nil {
		t.Fatalf("GetPointsBalance: %v", err)
	}
	if pb.Balance != 471 {
		t.Fatalf("expected legacy balance 471, got %d", pb.Balance)
	}
	if got := svc.botUserPoints(ctx, "legacy-1"); got != pb.Balance {
		t.Fatalf("bot/portal mismatch: bot=%d portal=%d", got, pb.Balance)
	}

	// Portal check-in writes the same legacy tables the bot reads.
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO users_meta (user_id, points, expire_date) VALUES ('legacy-2', 100, '2027-01-01')`); err != nil {
		t.Fatalf("seed users_meta 2: %v", err)
	}
	if _, err := mgr.MediaHub.Writer.ExecContext(ctx, `INSERT INTO point_logs (user_id, username, action, amount, balance, created_at) VALUES ('legacy-2','alice','旧记录',10,100,'2026-01-01 00:00:00')`); err != nil {
		t.Fatalf("seed point_logs 2: %v", err)
	}
	res, err := svc.CheckinPoints(ctx, "portal-alice", "alice")
	if err != nil {
		t.Fatalf("CheckinPoints: %v", err)
	}
	if res.Balance <= 100 {
		t.Fatalf("expected checkin balance > 100, got %d", res.Balance)
	}
	if got := svc.botUserPoints(ctx, "legacy-2"); got != res.Balance {
		t.Fatalf("bot/portal mismatch after checkin: bot=%d portal=%d", got, res.Balance)
	}
	pb2, err := svc.GrantPoints(ctx, "portal-alice", "alice", 50, "test", "test")
	if err != nil {
		t.Fatalf("GrantPoints: %v", err)
	}
	if pb2.Balance != res.Balance+50 {
		t.Fatalf("expected balance %d after grant, got %d", res.Balance+50, pb2.Balance)
	}
	if got := svc.botUserPoints(ctx, "legacy-2"); got != pb2.Balance {
		t.Fatalf("bot/portal mismatch after grant: bot=%d portal=%d", got, pb2.Balance)
	}
}

func TestBotStartCardShowsIdentityNowPlayingAndAllCommandButtons(t *testing.T) {
	svc, tg, _, _, _ := newBotTestEnv(t, nil)

	// Pressing the bind button must prompt for input instead of only showing a hint.
	svc.testBotDispatch(t, tg, telegram.Update{UpdateID: 1, CallbackQuery: &telegram.CallbackQuery{
		ID:      "cb-bind",
		From:    &telegram.IncomingUser{ID: 10001, FirstName: "alice", Username: "alice"},
		Message: &telegram.IncomingMessage{MessageID: 1, Chat: telegram.IncomingChat{ID: 10001, Type: "private"}},
		Data:    "run:bind",
	}})
	tg.mu.Lock()
	bindPrompt := ""
	if len(tg.edits) > 0 {
		bindPrompt = tg.edits[len(tg.edits)-1].Text
	}
	tg.mu.Unlock()
	if !strings.Contains(bindPrompt, "绑定账号") {
		t.Fatalf("bind button did not prompt: %q", bindPrompt)
	}
	// Plain text then completes the bind flow.
	svc.testBotDispatch(t, tg, botTestUpdate(2, 10001, 10001, "private", "alice", "ikirito secret"))
	if !strings.Contains(tg.lastText(), "绑定成功") {
		t.Fatalf("interactive bind failed: %q", tg.lastText())
	}

	// /start card: identity block + now playing + last played.
	svc.testBotDispatch(t, tg, botTestUpdate(3, 10001, 10001, "private", "alice", "/start"))
	card := tg.lastText()
	for _, want := range []string{"MediaHub", "ikirito", "服务器绑定时间", "正在播放", "测试影片"} {
		if !strings.Contains(card, want) {
			t.Fatalf("/start card missing %q: %q", want, card)
		}
	}
	if strings.Contains(card, "portal.example.com") || strings.Contains(card, "https://") {
		t.Fatalf("/start card must not display a website URL: %q", card)
	}
	// The home card keeps the layered buttons.
	tg.mu.Lock()
	markupRaw, _ := json.Marshal(tg.sent[len(tg.sent)-1].ReplyMarkup)
	tg.mu.Unlock()
	if !strings.Contains(string(markupRaw), "menu:acct") || !strings.Contains(string(markupRaw), "help:all") {
		t.Fatalf("/start keyboard missing menu buttons: %s", markupRaw)
	}

	// /help sends full command text and descriptions without the giant button grid.
	svc.testBotDispatch(t, tg, botTestUpdate(4, 999999, 999999, "private", "admin", "/help"))
	tg.mu.Lock()
	helpMsg := tg.sent[len(tg.sent)-1]
	tg.mu.Unlock()
	if helpMsg.ReplyMarkup != nil {
		t.Fatalf("/help should not attach a button wall, got %#v", helpMsg.ReplyMarkup)
	}
	for _, want := range []string{
		"/bind", "/unbind", "/profile", "/password", "/register", "/code", "/renew",
		"/history", "/stats", "/library", "/server", "/bind115", "/request", "/myrequests",
		"/check", "/search", "/now", "/latest", "/recent", "/calendar",
		"/weekly", "/monthly", "/yearly", "/whois", "/emby_restart",
	} {
		if !strings.Contains(helpMsg.Text, want) {
			t.Fatalf("/help text missing %s: %q", want, helpMsg.Text)
		}
	}
}

func TestBotCallbacksEditCardInPlace(t *testing.T) {
	svc, tg, _, _, _ := newBotTestEnv(t, nil)

	// Bind first so run:profile renders the profile card.
	svc.testBotDispatch(t, tg, botTestUpdate(1, 10001, 10001, "private", "alice", "/bind ikirito secret"))
	if !strings.Contains(tg.lastText(), "绑定成功") {
		t.Fatalf("bind failed: %q", tg.lastText())
	}
	// Clear out the bind replies; from here on button clicks must only edit.
	tg.mu.Lock()
	tg.sent = nil
	tg.edits = nil
	tg.mu.Unlock()

	callback := func(id int64, data string) {
		t.Helper()
		svc.testBotDispatch(t, tg, telegram.Update{UpdateID: id, CallbackQuery: &telegram.CallbackQuery{
			ID:      fmt.Sprintf("cb-%d", id),
			From:    &telegram.IncomingUser{ID: 10001, FirstName: "alice", Username: "alice"},
			Message: &telegram.IncomingMessage{MessageID: 77, Chat: telegram.IncomingChat{ID: 10001, Type: "private"}},
			Data:    data,
		}})
	}

	callback(10, "menu:acct")
	callback(11, "menu:main")
	callback(12, "run:profile")
	callback(13, "help:all")
	callback(14, "menu:watch")

	tg.mu.Lock()
	defer tg.mu.Unlock()
	if len(tg.sent) != 1 {
		t.Fatalf("only help:all should send a new text message, sent=%d", len(tg.sent))
	}
	if tg.sent[0].ReplyMarkup != nil {
		t.Fatalf("help:all should send plain command descriptions without buttons, got %#v", tg.sent[0].ReplyMarkup)
	}
	if !strings.Contains(tg.sent[0].Text, "/bind") || !strings.Contains(tg.sent[0].Text, "绑定媒体账号") {
		t.Fatalf("help:all sent text unexpected: %q", tg.sent[0].Text)
	}
	if len(tg.edits) != 4 {
		t.Fatalf("expected 4 in-place edits, got %d", len(tg.edits))
	}
	for i, ed := range tg.edits {
		if ed.MessageID != 77 || ed.ChatID != "10001" {
			t.Fatalf("edit %d targeted message %d chat %s", i, ed.MessageID, ed.ChatID)
		}
	}
	if !strings.Contains(tg.edits[0].Text, "账号") {
		t.Fatalf("menu:acct edit text unexpected: %q", tg.edits[0].Text)
	}
	if !strings.Contains(tg.edits[1].Text, "MediaHub") {
		t.Fatalf("menu:main edit text unexpected: %q", tg.edits[1].Text)
	}
	if !strings.Contains(tg.edits[2].Text, "个人中心") {
		t.Fatalf("run:profile edit text unexpected: %q", tg.edits[2].Text)
	}
	if !strings.Contains(tg.edits[3].Text, "观看统计") {
		t.Fatalf("menu:watch should open stats directly, got: %q", tg.edits[3].Text)
	}
	if raw, _ := json.Marshal(tg.edits[3].ReplyMarkup); !strings.Contains(string(raw), "menu:main") {
		t.Fatalf("menu:watch stats card missing back button: %s", raw)
	}
}

func TestBotCategoryCardsUseButtonsInsteadOfCommandText(t *testing.T) {
	svc, _, _, _, _ := newBotTestEnv(t, nil)
	cfg := map[string]any{"admin_tg_ids": []any{float64(999999)}}
	cmdTokens := []string{"/bind", "/unbind", "/profile", "/password", "/register", "/code", "/renew",
		"/history", "/stats", "/server", "/library", "/bind115", "/request", "/myrequests",
		"/check", "/search", "/now", "/latest", "/recent", "/calendar", "/weekly", "/monthly", "/yearly", "/whois", "/emby_restart"}
	for _, cat := range []string{"account", "watch", "request", "admin"} {
		text := svc.botHelpCategory(cfg, "999999", cat)
		for _, tok := range cmdTokens {
			if strings.Contains(text, tok) {
				t.Fatalf("category %s text should not list command %s: %q", cat, tok, text)
			}
		}
	}
	// Every category must expose its commands as buttons.
	checks := map[string][]string{
		"acct":  {"run:profile", "run:password", "run:bind", "run:unbind", "run:register", "run:code", "run:renew"},
		"watch": {"run:history", "run:stats", "run:library", "run:bind115", "run:server"},
		"req":   {"run:request", "run:myrequests"},
		"admin": {"run:check", "run:now", "run:search", "run:whois", "run:emby_restart"},
	}
	for cat, want := range checks {
		raw, _ := json.Marshal(svc.botMenuKeyboard(cfg, "999999", cat))
		for _, token := range want {
			if !strings.Contains(string(raw), token) {
				t.Fatalf("category %s keyboard missing button %s: %s", cat, token, raw)
			}
		}
	}
	adminRaw, _ := json.Marshal(svc.botMenuKeyboard(cfg, "999999", "admin"))
	for _, removed := range []string{"run:latest", "run:recent", "run:calendar", "run:weekly", "run:monthly", "run:yearly"} {
		if strings.Contains(string(adminRaw), removed) {
			t.Fatalf("admin keyboard should stay compact and drop %s: %s", removed, adminRaw)
		}
	}
}

func TestBotMainKeyboardUsesActiveMediaServerLink(t *testing.T) {
	svc, _, _, _, _ := newBotTestEnv(t, nil)
	cfg := map[string]any{"user_bot_portal_url": "https://portal.example.com"}

	// Explicit FBZ configuration.
	WithBotMediaServerLink("https://fbz.example.net/", "fbz")(svc)
	fbzRaw, _ := json.Marshal(svc.botMainKeyboard(cfg, "10001"))
	if !strings.Contains(string(fbzRaw), "FBZ 服务端") || !strings.Contains(string(fbzRaw), "https://fbz.example.net") {
		t.Fatalf("expected FBZ server button, got %s", fbzRaw)
	}
	if strings.Contains(string(fbzRaw), "portal.example.com") || strings.Contains(string(fbzRaw), "用户中心") {
		t.Fatalf("should not link to portal when FBZ server is configured: %s", fbzRaw)
	}

	// Explicit Emby configuration.
	WithBotMediaServerLink("https://emby.example.net", "emby")(svc)
	embyRaw, _ := json.Marshal(svc.botMainKeyboard(cfg, "10001"))
	if !strings.Contains(string(embyRaw), "Emby 服务端") || !strings.Contains(string(embyRaw), "https://emby.example.net") {
		t.Fatalf("expected Emby server button, got %s", embyRaw)
	}

	// Fallback to config.json emby_public_url is_main line when link option is unset.
	WithBotMediaServerLink("", "")(svc)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	_ = os.WriteFile(cfgPath, []byte(`{"emby_public_url":"[{\"name\":\"备\",\"url\":\"https://emby2.example.com\",\"is_main\":false},{\"name\":\"主 (FBZ)\",\"url\":\"https://fbz.example.com\",\"is_main\":true}]"}`), 0o600)
	svc.configFile = cfgPath
	fallbackRaw, _ := json.Marshal(svc.botMainKeyboard(cfg, "10001"))
	if !strings.Contains(string(fallbackRaw), "FBZ 服务端") || !strings.Contains(string(fallbackRaw), "https://fbz.example.com") {
		t.Fatalf("expected fallback main FBZ line button, got %s", fallbackRaw)
	}
}

type trackingSessionBotEmby struct {
	*fakeBotEmby
	events  []string
	failSet bool
}

func (t *trackingSessionBotEmby) AuthenticateSession(ctx context.Context, username, password string) (*emby.AuthResult, error) {
	t.events = append(t.events, "auth_session")
	return t.fakeBotEmby.AuthenticateByName(ctx, username, password)
}

func (t *trackingSessionBotEmby) SetUserPasswordWithToken(ctx context.Context, userID, currentPw, newPw, token string) error {
	t.events = append(t.events, "set_password:"+token)
	if t.failSet {
		return errors.New("boom")
	}
	return t.fakeBotEmby.SetUserPasswordWithToken(ctx, userID, currentPw, newPw, token)
}

func (t *trackingSessionBotEmby) CleanupEphemeralSession(_ context.Context, userID, token string) error {
	t.events = append(t.events, "cleanup:"+userID+":"+token)
	return nil
}

func TestBotPasswordChangeCleansUpEphemeralSessionAfterTokenUse(t *testing.T) {
	svc, tg, baseEmby, _, _ := newBotTestEnv(t, nil)
	baseEmby.passwords = map[string]string{"legacy-ikirito": "oldpass123"}
	tracked := &trackingSessionBotEmby{fakeBotEmby: baseEmby}
	svc.botEmby = tracked

	ctx := context.Background()
	if err := svc.botUpsertBinding(ctx, TGBinding{
		TGUserID: "10001", EmbyUserID: "legacy-ikirito", EmbyUsername: "ikirito",
	}); err != nil {
		t.Fatalf("upsert binding: %v", err)
	}
	msg := &telegram.IncomingMessage{MessageID: 99, Chat: telegram.IncomingChat{ID: 10001, Type: "private"}}

	svc.completeBotPasswordChange(ctx, tg, map[string]any{}, msg, "10001", "oldpass123", "newpass456")
	want := []string{"auth_session", "set_password:token", "cleanup:legacy-ikirito:token"}
	if len(tracked.events) != len(want) || strings.Join(tracked.events, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected call order on success: got %v want %v", tracked.events, want)
	}

	// Verify cleanup also runs if SetUserPasswordWithToken fails.
	tracked.events = nil
	tracked.failSet = true
	svc.completeBotPasswordChange(ctx, tg, map[string]any{}, msg, "10001", "newpass456", "anotherpass789")
	if len(tracked.events) != len(want) || strings.Join(tracked.events, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected call order on failure: got %v want %v", tracked.events, want)
	}
}

func TestBotWebhookFailsClosedWhenTokenEmpty(t *testing.T) {
	svc, _, _, _, _ := newBotTestEnv(t, map[string]any{"webhook_token": ""})
	body, _ := json.Marshal(botTestUpdate(1, 40001, 40001, "private", "carol", "/help"))
	req := httptest.NewRequest(http.MethodPost, "/api/bot/webhook", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	svc.HandleBotWebhook(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when webhook_token is empty, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBotUpdateLockKeyAndLockCleanupAndStateTTL(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewService(WithClock(func() time.Time { return now }))

	// CallbackQuery with nil From must not panic.
	if got := botUpdateLockKey(telegram.Update{CallbackQuery: &telegram.CallbackQuery{ID: "cb1"}}); got != "default" {
		t.Fatalf("expected default key for nil callback From, got %q", got)
	}
	// CallbackQuery and Message from same user must share identical lock key.
	cbKey := botUpdateLockKey(telegram.Update{CallbackQuery: &telegram.CallbackQuery{From: &telegram.IncomingUser{ID: 777}}})
	msgKey := botUpdateLockKey(telegram.Update{Message: &telegram.IncomingMessage{From: &telegram.IncomingUser{ID: 777}}})
	if cbKey != "u:777" || cbKey != msgKey {
		t.Fatalf("expected unified u:777 key, got cb=%q msg=%q", cbKey, msgKey)
	}

	// Ref-counted per-user locks must clean up completely after all holders unlock.
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			unlock := svc.lockBotUser(fmt.Sprintf("u:%d", id%4))
			defer unlock()
			unlock() // idempotent double-unlock must be safe
		}(i)
	}
	wg.Wait()
	svc.botUserLocksMu.Lock()
	remainingLocks := len(svc.botUserLocks)
	svc.botUserLocksMu.Unlock()
	if remainingLocks != 0 {
		t.Fatalf("expected 0 leaked botUserLocks entries, got %d", remainingLocks)
	}

	// getBotState must return a copy and respect botStateTTL.
	svc.setBotState("u-1", "register_name", map[string]any{"code": "ABC"})
	st, data := svc.getBotState("u-1")
	if st != "register_name" || data["code"] != "ABC" {
		t.Fatalf("unexpected state: %q %+v", st, data)
	}
	data["code"] = "MUTATED"
	_, data2 := svc.getBotState("u-1")
	if data2["code"] != "ABC" {
		t.Fatalf("getBotState leaked internal map reference")
	}

	now = now.Add(botStateTTL + time.Minute)
	if stExpired, _ := svc.getBotState("u-1"); stExpired != "" {
		t.Fatalf("expected expired state to be pruned, got %q", stExpired)
	}
}
