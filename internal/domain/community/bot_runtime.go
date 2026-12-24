package community

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/gateway/emby"
	"mediahub-go/internal/gateway/telegram"
)

// botUsers returns the media server user list, preferring the short-lived cache
// so one bot reply does not repeat the same round trip.
func (s *Service) botUsers(ctx context.Context) ([]emby.User, error) {
	if s == nil || s.botEmby == nil {
		return nil, nil
	}
	if cached, ok := s.botEmby.(interface {
		GetUsersCached(ctx context.Context) ([]emby.User, error)
	}); ok {
		return cached.GetUsersCached(ctx)
	}
	return s.botEmby.GetUsers(ctx)
}

type ephemeralSessionAuth interface {
	AuthenticateSession(ctx context.Context, username, password string) (*emby.AuthResult, error)
	CleanupEphemeralSession(ctx context.Context, userID, accessToken string) error
}

// authenticateForTokenUse obtains a short-lived media-server session token for
// token-gated operations (such as SetUserPasswordWithToken) and returns a
// cleanup closure that MUST be deferred to revoke the session and remove the
// ephemeral server device once the operation completes.
func authenticateForTokenUse(
	ctx context.Context,
	client any,
	fallback func(context.Context, string, string) (*emby.AuthResult, error),
	username, password string,
) (*emby.AuthResult, func(), error) {
	if sc, ok := client.(ephemeralSessionAuth); ok {
		res, err := sc.AuthenticateSession(ctx, username, password)
		if err != nil || res == nil {
			return res, func() {}, err
		}
		uid := strings.TrimSpace(res.User.ID)
		tok := strings.TrimSpace(res.AccessToken)
		return res, func() {
			_ = sc.CleanupEphemeralSession(ctx, uid, tok)
		}, nil
	}
	res, err := fallback(ctx, username, password)
	return res, func() {}, err
}

// BotMediaServer is the narrow subset of the Emby/FBZ client needed by the
// interactive Telegram bot runtime.
type BotMediaServer interface {
	Configured() bool
	Ping(ctx context.Context) error
	GetSystemInfo(ctx context.Context) (*emby.SystemInfo, error)
	AuthenticateByName(ctx context.Context, username, password string) (*emby.AuthResult, error)
	GetUsers(ctx context.Context) ([]emby.User, error)
	GetUserByID(ctx context.Context, userID string) (*emby.User, error)
	CreateUser(ctx context.Context, name string) (*emby.User, error)
	CreateUserWithPassword(ctx context.Context, name, password string) (*emby.User, error)
	SetUserPassword(ctx context.Context, userID, password string) error
	SetUserPasswordWithToken(ctx context.Context, userID, currentPw, newPw, accessToken string) error
	DeleteUser(ctx context.Context, userID string) error
	UpdateUserPolicy(ctx context.Context, userID string, policy emby.UserPolicy) error
	GetActiveSessions(ctx context.Context) ([]emby.SessionInfo, error)
	QueryItems(ctx context.Context, opts emby.ItemQueryOptions) ([]emby.MediaItem, error)
	GetItemCounts(ctx context.Context) (*emby.ItemCounts, error)
	RestartServer(ctx context.Context) error
}

// BotTelegramAPI is the Telegram Bot API surface used by the runtime. It is
// implemented by *telegram.HTTPClient and can be replaced in tests.
type BotTelegramAPI interface {
	GetUpdates(ctx context.Context, offset int64, timeoutSec int, allowedUpdates []string) ([]telegram.Update, error)
	SendMessage(ctx context.Context, req telegram.SendMessageRequest) (*telegram.MessageResult, error)
	EditMessageText(ctx context.Context, req telegram.EditMessageRequest) (*telegram.MessageResult, error)
	DeleteMessage(ctx context.Context, chatID string, messageID int64) error
	AnswerCallbackQuery(ctx context.Context, callbackID, text string, showAlert bool) error
	GetChat(ctx context.Context, chatID string) (*telegram.ChatInfo, error)
	GetChatMember(ctx context.Context, chatID, userID string) (string, error)
	SetMyCommands(ctx context.Context, commands []telegram.BotCommand) error
}

// BotSession is one active playback session shown by /now.
type BotSession struct {
	UserName      string
	ItemName      string
	SeriesName    string
	Client        string
	DeviceName    string
	Paused        bool
	PositionTicks int64
	RunTimeTicks  int64
}

// BotMediaSummary is a compact media item used by /latest and /search.
type BotMediaSummary struct {
	ID         string
	Name       string
	Type       string
	SeriesName string
	Year       int
	Date       string
	Library    string
	Overview   string
}

// BotHistoryItem is one playback history row.
type BotHistoryItem struct {
	UserName string
	ItemName string
	ItemType string
	Client   string
	Device   string
	Date     string
	Duration int64
	// Plays is the play count reported by the media server (0 for legacy rows).
	Plays int
	// Source is "fbz" when the row came from the live media server (no legacy
	// duration metrics) and empty for the legacy playback database.
	Source string
}

// BotTopItem is one ranked playback item.
type BotTopItem struct {
	Name     string
	Type     string
	Plays    int
	Duration int64
}

// BotTopUser is one ranked playback user.
type BotTopUser struct {
	Name     string
	Plays    int
	Duration int64
}

// BotTrendPoint is one day of playback activity.
type BotTrendPoint struct {
	Date     string
	Plays    int
	Duration int64
}

// BotOverviewData is the dashboard summary consumed by /stats, /weekly, /monthly, /yearly.
type BotOverviewData struct {
	TotalPlays    int
	ActiveUsers   int
	TotalDuration int64
	LibraryMovies int
	LibrarySeries int
	LibraryEps    int
	Sessions      []BotSession
	RecentAdded   []BotMediaSummary
}

// BotAnalyticsProvider decouples the bot runtime from the analytics domain.
type BotAnalyticsProvider interface {
	BotOverview(ctx context.Context) (BotOverviewData, error)
	BotHistory(ctx context.Context, userID, username string, limit, offset int) ([]BotHistoryItem, int, error)
	BotTopItems(ctx context.Context, days, limit int) ([]BotTopItem, error)
	BotTopUsers(ctx context.Context, days, limit int) ([]BotTopUser, error)
	BotTrend(ctx context.Context, days int) ([]BotTrendPoint, error)
}

// BotCalendarEntry is one episode airing in the calendar.
type BotCalendarEntry struct {
	SeriesName   string
	EpisodeTitle string
	AirDate      string
	Status       string
	Season       int
	Episode      int
}

// BotCalendarProvider supplies today's calendar entries for /calendar.
type BotCalendarProvider interface {
	BotTodayCalendar(ctx context.Context) ([]BotCalendarEntry, error)
}

// WithBotMediaServer injects the Emby/FBZ client used by the Telegram bot runtime.
func WithBotMediaServer(m BotMediaServer) Option {
	return func(s *Service) { s.botEmby = m }
}

// WithBotMediaServerLink configures the public media server URL and flavour
// ("fbz" or "emby") for the home card server button.
func WithBotMediaServerLink(baseURL, style string) Option {
	return func(s *Service) {
		s.botMediaBaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
		s.botMediaStyle = strings.ToLower(strings.TrimSpace(style))
	}
}

// WithBotAnalyticsProvider injects the analytics-backed provider used by the bot.
func WithBotAnalyticsProvider(p BotAnalyticsProvider) Option {
	return func(s *Service) { s.botAnalytics = p }
}

// WithBotCalendarProvider injects the calendar provider used by the bot.
func WithBotCalendarProvider(p BotCalendarProvider) Option {
	return func(s *Service) { s.botCalendar = p }
}

// WithBotProxyURL sets the HTTP proxy used for Telegram API calls.
func WithBotProxyURL(proxy string) Option {
	return func(s *Service) { s.botProxyURL = strings.TrimSpace(proxy) }
}

// WithBotTelegramFactory overrides the Telegram API client factory (tests).
func WithBotTelegramFactory(fn func(token string) (BotTelegramAPI, error)) Option {
	return func(s *Service) { s.botTGNew = fn }
}

// WithBotWeComTester injects the WeCom test sender used by /api/bot/test_wecom.
func WithBotWeComTester(fn func(ctx context.Context, cfg map[string]any) error) Option {
	return func(s *Service) { s.botWeComTest = fn }
}

// WithBotUpdateSink registers a callback that receives every Telegram update
// consumed by the runtime (used to feed the linked-group forward unpinner).
func WithBotUpdateSink(fn func(ctx context.Context, upd telegram.Update)) Option {
	return func(s *Service) { s.botUpdateSink = fn }
}

// StartBotRuntime launches the Telegram getUpdates poller and the lottery
// scheduler. It is safe to call multiple times.
func (s *Service) StartBotRuntime(ctx context.Context) {
	if s == nil {
		return
	}
	s.botMu.Lock()
	if s.botCancel != nil {
		s.botMu.Unlock()
		return
	}
	if s.botReloadCh == nil {
		s.botReloadCh = make(chan struct{}, 1)
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.botCancel = cancel
	s.botWG.Add(2)
	s.botMu.Unlock()

	s.botWG.Add(1)
	go func() {
		defer s.botWG.Done()
		// 与媒体服务器共用同一份 TG 绑定：启动时把 FBZ 侧已设置的 Telegram ID 导入本地。
		s.importMediaServerBindings(runCtx)
	}()
	go func() {
		defer s.botWG.Done()
		s.runBotRuntime(runCtx)
	}()
	go func() {
		defer s.botWG.Done()
		s.runBotScheduler(runCtx)
	}()
	if s.logger != nil {
		s.logger.Info("Telegram 机器人运行时已启动")
	}
}

// importMediaServerBindings pulls Telegram ids that were set directly on the
// media server (FBZ user profile telegramUserId) into the local binding table so
// both systems share one binding. Existing local bindings are never overwritten.
func (s *Service) importMediaServerBindings(ctx context.Context) {
	if s == nil || s.botEmby == nil || !s.botEmby.Configured() {
		return
	}
	type adminUserLister interface {
		GetAdminUsers(ctx context.Context) ([]emby.AdminUser, error)
	}
	type profileReader interface {
		GetHostingProfile(ctx context.Context, userID string) (*emby.HostingProfile, error)
	}
	lister, ok := s.botEmby.(adminUserLister)
	if !ok {
		return
	}
	reader, ok := s.botEmby.(profileReader)
	if !ok {
		return
	}
	users, err := lister.GetAdminUsers(ctx)
	if err != nil {
		if s.logger != nil {
			s.logger.WarnRateLimited(ctx, "bot:tg-binding:import", "读取媒体服务器用户列表失败", "error", err.Error())
		}
		return
	}
	imported := 0
	for _, u := range users {
		if ctx.Err() != nil {
			return
		}
		profile, pErr := reader.GetHostingProfile(ctx, u.ID)
		if pErr != nil || profile == nil || profile.TelegramUserID == nil {
			continue
		}
		tgID := strings.TrimSpace(*profile.TelegramUserID)
		if tgID == "" {
			continue
		}
		if existing, _ := s.botBinding(ctx, tgID); existing != nil && strings.TrimSpace(existing.EmbyUserID) != "" {
			continue
		}
		name := strings.TrimSpace(u.DisplayName)
		if name == "" {
			name = strings.TrimSpace(u.Username)
		}
		binding := TGBinding{
			TGUserID:      tgID,
			EmbyUserID:    strings.TrimSpace(u.ID),
			EmbyUsername:  name,
			NotifyEnabled: true,
			BoundAt:       formatSQLiteClock(s.nowFn()),
		}
		if err := s.botUpsertBinding(ctx, binding); err != nil {
			continue
		}
		imported++
	}
	if imported > 0 && s.logger != nil {
		s.logger.Info("已从媒体服务器导入 Telegram 绑定", "count", imported)
	}
}

// StopBotRuntime stops the polling loop and scheduler.
func (s *Service) StopBotRuntime() {
	if s == nil {
		return
	}
	s.botMu.Lock()
	cancel := s.botCancel
	s.botCancel = nil
	s.botMu.Unlock()
	if cancel != nil {
		cancel()
		s.botWG.Wait()
	}
}

func (s *Service) signalBotReload() {
	if s == nil || s.botReloadCh == nil {
		return
	}
	select {
	case s.botReloadCh <- struct{}{}:
	default:
	}
}

func (s *Service) newBotTelegramAPI(token string) (BotTelegramAPI, error) {
	if s.botTGNew != nil {
		return s.botTGNew(token)
	}
	client, err := telegram.NewClientWithConfig(telegram.Config{
		BotToken: token,
		ProxyURL: s.botProxyURL,
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

func (s *Service) loadBotOffset(ctx context.Context) int64 {
	var st struct {
		Offset int64 `json:"offset"`
	}
	if ok, err := s.getKVJSON(ctx, "bot_update_offset", &st); err == nil && ok {
		return st.Offset
	}
	return 0
}

func (s *Service) saveBotOffset(ctx context.Context, offset int64) {
	if offset <= 0 {
		return
	}
	_ = s.setKVJSON(ctx, "bot_update_offset", map[string]any{"offset": offset})
}

func (s *Service) runBotRuntime(ctx context.Context) {
	var api BotTelegramAPI
	var apiToken string
	offset := s.loadBotOffset(ctx)
	backoff := time.Second

	for {
		if ctx.Err() != nil {
			return
		}
		cfg, err := s.loadRawBotSettings(ctx)
		if err != nil {
			if s.logger != nil {
				s.logger.WarnRateLimited(ctx, "bot:settings:load", "load bot settings failed", "error", err.Error())
			}
			if !s.waitBotReload(ctx, 5*time.Second) {
				return
			}
			continue
		}
		token := strings.TrimSpace(anyToString(cfg["tg_bot_token"]))
		enabled := anyToBool(cfg["enable_bot"], false)
		if !enabled || token == "" || s.dryRun || s.privateMode {
			api = nil
			apiToken = ""
			if !s.waitBotReload(ctx, 5*time.Second) {
				return
			}
			continue
		}
		if api == nil || token != apiToken {
			newAPI, err := s.newBotTelegramAPI(token)
			if err != nil {
				if s.logger != nil {
					s.logger.WarnRateLimited(ctx, "bot:telegram:init", "init Telegram bot client failed", "error", err.Error())
				}
				if !s.waitBotReload(ctx, 10*time.Second) {
					return
				}
				continue
			}
			api = newAPI
			apiToken = token
			s.registerBotCommands(ctx, api)
		}

		updates, err := api.GetUpdates(ctx, offset, 20, []string{"message", "callback_query"})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, telegram.ErrUpdateConflict) {
				if s.logger != nil {
					s.logger.WarnRateLimited(ctx, "bot:poll:conflict", "Telegram getUpdates conflict (another poller/webhook active)")
				}
				if !s.waitBotReload(ctx, 15*time.Second) {
					return
				}
				continue
			}
			if s.logger != nil {
				s.logger.WarnRateLimited(ctx, "bot:poll:error", "Telegram getUpdates failed", "error", err.Error())
			}
			if !s.waitBotReload(ctx, backoff) {
				return
			}
			if backoff < 30*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		for _, u := range updates {
			if u.UpdateID >= offset {
				offset = u.UpdateID + 1
				s.saveBotOffset(ctx, offset)
			}
			s.dispatchBotUpdateAsync(ctx, api, cfg, u)
		}
	}
}

// dispatchBotUpdateAsync handles updates concurrently so one slow command does
// not delay everyone else's replies. Updates from the same user are serialized
// to keep the multi-step state machine (register/password flows) in order.
func (s *Service) dispatchBotUpdateAsync(ctx context.Context, api BotTelegramAPI, cfg map[string]any, u telegram.Update) {
	if s == nil {
		return
	}
	key := botUpdateLockKey(u)
	unlock := s.lockBotUser(key)
	s.botWG.Add(1)
	go func() {
		defer s.botWG.Done()
		defer unlock()
		defer func() {
			if r := recover(); r != nil && s.logger != nil {
				s.logger.WarnRateLimited(ctx, "bot:dispatch:panic", "处理 Telegram 更新时发生异常")
			}
		}()
		s.processBotUpdate(ctx, api, cfg, u)
	}()
}

// botUpdateLockKey identifies the chat/person an update belongs to.
// Both callback queries and text messages from the same user share the "u:<id>"
// key so multi-step conversation state transitions serialize cleanly.
func botUpdateLockKey(u telegram.Update) string {
	if u.CallbackQuery != nil {
		if u.CallbackQuery.From != nil {
			return "u:" + strconv.FormatInt(u.CallbackQuery.From.ID, 10)
		}
		if u.CallbackQuery.Message != nil {
			return "c:" + strconv.FormatInt(u.CallbackQuery.Message.Chat.ID, 10)
		}
		return "default"
	}
	if u.Message != nil {
		if u.Message.From != nil {
			return "u:" + strconv.FormatInt(u.Message.From.ID, 10)
		}
		return "c:" + strconv.FormatInt(u.Message.Chat.ID, 10)
	}
	return "default"
}

type botUserLockEntry struct {
	mu   sync.Mutex
	refs int
}

func (s *Service) lockBotUser(key string) func() {
	s.botUserLocksMu.Lock()
	if s.botUserLocks == nil {
		s.botUserLocks = make(map[string]*botUserLockEntry)
	}
	entry := s.botUserLocks[key]
	if entry == nil {
		entry = &botUserLockEntry{}
		s.botUserLocks[key] = entry
	}
	entry.refs++
	s.botUserLocksMu.Unlock()

	entry.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			entry.mu.Unlock()
			s.botUserLocksMu.Lock()
			entry.refs--
			if entry.refs == 0 && s.botUserLocks[key] == entry {
				delete(s.botUserLocks, key)
			}
			s.botUserLocksMu.Unlock()
		})
	}
}

// waitBotReload waits for d, the bot reload signal, or ctx cancellation.
// It returns false when ctx was cancelled.
func (s *Service) waitBotReload(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	case <-s.botReloadCh:
		return true
	}
}

func (s *Service) registerBotCommands(ctx context.Context, api BotTelegramAPI) {
	if api == nil {
		return
	}
	cmds := []telegram.BotCommand{
		{Command: "start", Description: "打开菜单"},
		{Command: "help", Description: "查看全部指令"},
		{Command: "bind", Description: "绑定账号：用户名 密码"},
		{Command: "unbind", Description: "解除绑定"},
		{Command: "profile", Description: "个人中心"},
		{Command: "history", Description: "最近观看"},
		{Command: "stats", Description: "观看统计"},
		{Command: "request", Description: "求片：剧名"},
		{Command: "myrequests", Description: "我的求片"},
		{Command: "server", Description: "服务器状态"},
		{Command: "library", Description: "媒体库统计"},
		{Command: "register", Description: "注册新账号"},
		{Command: "code", Description: "使用注册码"},
		{Command: "renew", Description: "使用续期码"},
		{Command: "password", Description: "修改密码"},
		{Command: "bind115", Description: "115 绑定状态"},
		{Command: "check", Description: "连通性检查"},
		{Command: "search", Description: "搜索影视：关键词"},
		{Command: "now", Description: "正在播放"},
		{Command: "latest", Description: "最近入库"},
		{Command: "recent", Description: "最近播放"},
		{Command: "calendar", Description: "今日更新"},
		{Command: "whois", Description: "用户信息：用户名"},
		{Command: "emby_restart", Description: "重启媒体服务器"},
	}
	setCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := api.SetMyCommands(setCtx, cmds); err != nil && s.logger != nil {
		s.logger.WarnRateLimited(ctx, "bot:setcommands", "setMyCommands failed", "error", err.Error())
	}
}

func (s *Service) runBotScheduler(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runBotScheduledTasks(ctx)
		}
	}
}

func (s *Service) runBotScheduledTasks(ctx context.Context) {
	cfg, err := s.loadRawBotSettings(ctx)
	if err != nil {
		return
	}
	if !anyToBool(cfg["enable_bot"], false) {
		return
	}
	// Daily lottery draw when enabled and the configured local hour has been reached.
	if s.botLotteryEnabled(ctx) {
		if _, err := s.maybeDrawLottery(ctx, cfg); err != nil && s.logger != nil {
			s.logger.WarnRateLimited(ctx, "bot:lottery:scheduler", "lottery auto draw failed", "error", err.Error())
		}
	}
}

// ---------------- Update Dispatch ----------------

func (s *Service) processBotUpdate(ctx context.Context, api BotTelegramAPI, cfg map[string]any, update telegram.Update) {
	if s.botUpdateSink != nil {
		func() {
			defer func() { _ = recover() }()
			s.botUpdateSink(ctx, update)
		}()
	}
	defer func() {
		if r := recover(); r != nil && s.logger != nil {
			s.logger.ErrorRateLimited(ctx, "bot:panic", "Telegram bot handler panic", "panic", fmt.Sprint(r))
		}
	}()
	uCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if update.CallbackQuery != nil {
		s.handleBotCallback(uCtx, api, cfg, update.CallbackQuery)
		return
	}
	if update.Message != nil {
		s.handleBotMessage(uCtx, api, cfg, update.Message)
	}
}

// ---------------- Sending Helpers ----------------

func splitBotText(text string, limit int) []string {
	if limit <= 0 {
		limit = 3900
	}
	if len(text) <= limit {
		return []string{text}
	}
	var chunks []string
	for len(text) > limit {
		cut := strings.LastIndex(text[:limit], "\n")
		if cut < limit/2 {
			cut = limit
		}
		chunks = append(chunks, strings.TrimRight(text[:cut], "\n"))
		text = strings.TrimLeft(text[cut:], "\n")
	}
	if strings.TrimSpace(text) != "" {
		chunks = append(chunks, text)
	}
	return chunks
}

// botEditTarget identifies the card message a callback button belongs to so
// replies can edit that card in place instead of sending a new message.
type botEditTarget struct {
	ChatID    string
	MessageID int64
}

type botEditTargetKey struct{}

func withBotEditTarget(ctx context.Context, chatID string, messageID int64) context.Context {
	if messageID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, botEditTargetKey{}, botEditTarget{ChatID: chatID, MessageID: messageID})
}

func botEditTargetFromContext(ctx context.Context) (botEditTarget, bool) {
	if ctx == nil {
		return botEditTarget{}, false
	}
	t, ok := ctx.Value(botEditTargetKey{}).(botEditTarget)
	return t, ok && t.MessageID > 0
}

func (s *Service) botSend(ctx context.Context, api BotTelegramAPI, chatID, text string, replyMarkup any) (*telegram.MessageResult, error) {
	if api == nil || strings.TrimSpace(chatID) == "" || strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var first *telegram.MessageResult
	chunks := splitBotText(text, 3900)
	// Button clicks switch the existing card in place. Long multi-message
	// output still falls back to new messages below.
	if target, ok := botEditTargetFromContext(ctx); ok && len(chunks) == 1 {
		markup := replyMarkup
		if markup == nil {
			markup = botInlineKeyboard([]map[string]any{botButton("🔙 返回主菜单", "menu:main")})
		}
		req := telegram.EditMessageRequest{
			ChatID:                target.ChatID,
			MessageID:             target.MessageID,
			Text:                  chunks[0],
			ParseMode:             "HTML",
			ReplyMarkup:           markup,
			DisableWebPagePreview: true,
		}
		if _, err := api.EditMessageText(ctx, req); err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(400 * time.Millisecond):
				if _, retryErr := api.EditMessageText(ctx, req); retryErr == nil {
					return &telegram.MessageResult{MessageID: target.MessageID, ChatID: target.ChatID}, nil
				}
			}
		} else {
			return &telegram.MessageResult{MessageID: target.MessageID, ChatID: target.ChatID}, nil
		}
	}
	for i, chunk := range chunks {
		var markup any
		if i == len(chunks)-1 {
			markup = replyMarkup
		}
		req := telegram.SendMessageRequest{
			ChatID:                chatID,
			Text:                  chunk,
			ParseMode:             "HTML",
			ReplyMarkup:           markup,
			DisableWebPagePreview: true,
		}
		res, err := api.SendMessage(ctx, req)
		if err != nil {
			// The proxy path to Telegram is occasionally slow or resets the TLS
			// handshake; one short retry avoids dropping the reply entirely.
			select {
			case <-ctx.Done():
				return first, err
			case <-time.After(400 * time.Millisecond):
			}
			res, err = api.SendMessage(ctx, req)
		}
		if err != nil {
			return first, err
		}
		if first == nil {
			first = res
		}
	}
	return first, nil
}

func (s *Service) botReply(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, text string, replyMarkup any) {
	if msg == nil {
		return
	}
	_, _ = s.botSend(ctx, api, strconv.FormatInt(msg.Chat.ID, 10), text, replyMarkup)
}

func (s *Service) botReplyToMessage(ctx context.Context, api BotTelegramAPI, msg *telegram.IncomingMessage, text string) {
	if msg == nil || msg.From == nil {
		return
	}
	// Best-effort reply in the same chat; Telegram's reply_to_message_id is not
	// exposed by the gateway request struct, so send a normal message.
	_, _ = s.botSend(ctx, api, strconv.FormatInt(msg.Chat.ID, 10), text, nil)
}

// ---------------- Per-User Conversation State ----------------

const (
	botStateTTL  = 30 * time.Minute
	maxBotStates = 4096
)

type botStateEntry struct {
	data      map[string]any
	updatedAt time.Time
}

func (s *Service) setBotState(tgUserID, state string, data map[string]any) {
	now := s.nowFn().UTC()
	s.botStateMu.Lock()
	defer s.botStateMu.Unlock()
	if s.botStates == nil {
		s.botStates = make(map[string]botStateEntry)
	}
	if len(s.botStates) >= maxBotStates {
		cutoff := now.Add(-botStateTTL)
		for k, v := range s.botStates {
			if v.updatedAt.Before(cutoff) {
				delete(s.botStates, k)
			}
		}
		if len(s.botStates) >= maxBotStates {
			var oldestKey string
			var oldestAt time.Time
			first := true
			for k, v := range s.botStates {
				if first || v.updatedAt.Before(oldestAt) {
					oldestKey = k
					oldestAt = v.updatedAt
					first = false
				}
			}
			if !first {
				delete(s.botStates, oldestKey)
			}
		}
	}
	entry := make(map[string]any, len(data)+1)
	entry["state"] = state
	for k, v := range data {
		entry[k] = v
	}
	s.botStates[tgUserID] = botStateEntry{data: entry, updatedAt: now}
}

func (s *Service) getBotState(tgUserID string) (string, map[string]any) {
	now := s.nowFn().UTC()
	s.botStateMu.Lock()
	defer s.botStateMu.Unlock()
	entry, ok := s.botStates[tgUserID]
	if !ok || len(entry.data) == 0 {
		return "", nil
	}
	if !entry.updatedAt.IsZero() && now.Sub(entry.updatedAt) > botStateTTL {
		delete(s.botStates, tgUserID)
		return "", nil
	}
	copied := make(map[string]any, len(entry.data))
	for k, v := range entry.data {
		copied[k] = v
	}
	state, _ := copied["state"].(string)
	return state, copied
}

func (s *Service) clearBotState(tgUserID string) {
	s.botStateMu.Lock()
	defer s.botStateMu.Unlock()
	delete(s.botStates, tgUserID)
}

// ---------------- Settings Helpers ----------------

func (s *Service) botAdminIDs(cfg map[string]any) map[string]bool {
	out := make(map[string]bool)
	for _, id := range splitCSVTrimmed(anyToString(cfg["tg_chat_id"])) {
		out[id] = true
	}
	if raw, ok := s.loadConfigFileMap()["admin_tg_ids"]; ok {
		switch arr := raw.(type) {
		case []any:
			for _, item := range arr {
				if id := strings.TrimSpace(anyToString(item)); id != "" {
					out[id] = true
				}
			}
		case []string:
			for _, item := range arr {
				if id := strings.TrimSpace(item); id != "" {
					out[id] = true
				}
			}
		}
	}
	return out
}

func (s *Service) botIsAdmin(tgUserID string, cfg map[string]any) bool {
	if strings.TrimSpace(tgUserID) == "" {
		return false
	}
	return s.botAdminIDs(cfg)[strings.TrimSpace(tgUserID)]
}

func (s *Service) botPortalURL(cfg map[string]any) string {
	return strings.TrimSpace(anyToString(cfg["user_bot_portal_url"]))
}

// botMediaServerLink returns the public URL and button label for the active
// media server (FBZ or Emby) shown on the bot home card.
func (s *Service) botMediaServerLink(cfg map[string]any) (serverURL, label string) {
	style := strings.ToLower(strings.TrimSpace(s.botMediaStyle))
	serverURL = strings.TrimRight(strings.TrimSpace(s.botMediaBaseURL), "/")

	if serverURL == "" {
		cfgFile := s.loadConfigFileMap()
		if mainURL := parseEmbyPublicMainURL(cfgFile); mainURL != "" {
			serverURL = mainURL
		} else if v := strings.TrimSpace(anyToString(cfgFile["fbz_host"])); v != "" {
			serverURL = strings.TrimRight(v, "/")
		} else if v := strings.TrimSpace(anyToString(cfgFile["emby_host"])); v != "" {
			serverURL = strings.TrimRight(v, "/")
		}
		if style == "" {
			style = strings.ToLower(strings.TrimSpace(anyToString(cfgFile["emby_link_style"])))
		}
		if style == "" {
			style = strings.ToLower(strings.TrimSpace(anyToString(cfgFile["server_type"])))
		}
	}
	if style == "" {
		style = strings.ToLower(strings.TrimSpace(anyToString(cfg["emby_link_style"])))
	}
	if style == "" {
		style = strings.ToLower(strings.TrimSpace(anyToString(cfg["server_type"])))
	}
	if style == "" && strings.Contains(strings.ToLower(serverURL), "fbz") {
		style = "fbz"
	}

	if !strings.HasPrefix(serverURL, "http://") && !strings.HasPrefix(serverURL, "https://") {
		return "", ""
	}
	if style == "fbz" {
		return serverURL, "🌐 FBZ 服务端"
	}
	return serverURL, "🌐 Emby 服务端"
}

func (s *Service) botCheckRestrictions(ctx context.Context, api BotTelegramAPI, tgUserID string, cfg map[string]any) (bool, string) {
	if !anyToBool(cfg["user_bot_restriction_enabled"], false) {
		return true, ""
	}
	required := append([]string{}, splitBotList(anyToString(cfg["user_bot_required_channels"]))...)
	required = append(required, splitBotList(anyToString(cfg["user_bot_required_groups"]))...)
	if len(required) == 0 {
		return true, ""
	}
	ttl := time.Duration(anyToInt(cfg["user_bot_restriction_cache_ttl"], 120)) * time.Second
	if ttl <= 0 {
		ttl = 120 * time.Second
	}
	now := s.nowFn()
	s.botRestrictMu.Lock()
	if s.botRestrictCache == nil {
		s.botRestrictCache = make(map[string]time.Time)
	}
	if expires, ok := s.botRestrictCache[tgUserID]; ok && now.Before(expires) {
		s.botRestrictMu.Unlock()
		return true, ""
	}
	s.botRestrictMu.Unlock()

	var missing []string
	for _, chatID := range required {
		status, err := api.GetChatMember(ctx, chatID, tgUserID)
		if err != nil {
			// Do not lock users out when Telegram rejects the lookup (e.g. bot
			// removed from the chat); log and skip this check.
			if s.logger != nil {
				s.logger.WarnRateLimited(ctx, "bot:restriction:check", "getChatMember failed", "chat_id", chatID, "error", err.Error())
			}
			continue
		}
		switch strings.ToLower(status) {
		case "creator", "administrator", "member", "restricted":
		default:
			missing = append(missing, chatID)
		}
	}
	if len(missing) > 0 {
		return false, "⚠️ 请先加入以下频道/群组后再使用机器人：\n" + html.EscapeString(strings.Join(missing, "\n"))
	}
	s.botRestrictMu.Lock()
	if s.botRestrictCache == nil {
		s.botRestrictCache = make(map[string]time.Time)
	}
	s.botRestrictCache[tgUserID] = now.Add(ttl)
	s.botRestrictMu.Unlock()
	return true, ""
}

func splitBotList(raw string) []string {
	raw = strings.ReplaceAll(raw, "\r", "\n")
	raw = strings.ReplaceAll(raw, "，", ",")
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == ',' || r == ' ' || r == '\t'
	})
	out := make([]string, 0, len(fields))
	seen := make(map[string]bool)
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f == "" || seen[f] {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	return out
}

// ---------------- Command Parsing ----------------

var botCommandAliases = map[string]string{
	"帮助":    "help",
	"菜单":    "menu",
	"绑定":    "bind",
	"解绑":    "unbind",
	"个人中心":  "profile",
	"签到":    "checkin",
	"积分":    "points",
	"排行":    "rank",
	"商城":    "shop",
	"转赠":    "transfer",
	"赠送":    "gift",
	"打劫":    "rob",
	"dj":    "rob",
	"骰子":    "pk",
	"tz":    "pk",
	"用户pk":  "upk",
	"用户PK":  "upk",
	"彩票":    "lottery",
	"cp":    "lottery",
	"刮刮乐":   "scratch",
	"ggl":   "scratch",
	"红包":    "hb",
	"抢":     "grab",
	"播放记录":  "history",
	"统计":    "stats",
	"求片":    "request",
	"我的求片":  "myrequests",
	"服务器":   "server",
	"媒体库":   "library",
	"密码":    "password",
	"注册":    "register",
	"注册码":   "code",
	"续期":    "renew",
	"今日更新":  "calendar",
	"验证":    "check",
	"接受":    "accept",
	"拒绝":    "reject",
	"115绑定": "bind115",
}

func parseBotCommand(text string) (cmd, args string, ok bool) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return "", "", false
	}
	text = strings.TrimPrefix(text, "/")
	idx := strings.IndexAny(text, " \t\n")
	head := text
	if idx >= 0 {
		head = text[:idx]
		args = strings.TrimSpace(text[idx+1:])
	}
	if at := strings.Index(head, "@"); at >= 0 {
		head = head[:at]
	}
	head = strings.TrimSpace(head)
	if head == "" {
		return "", "", false
	}
	lower := strings.ToLower(head)
	if alias, exists := botCommandAliases[head]; exists {
		lower = alias
	} else if alias, exists := botCommandAliases[lower]; exists {
		lower = alias
	}
	return lower, args, true
}

// ---------------- Message Handling ----------------

func (s *Service) handleBotMessage(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage) {
	if msg == nil {
		return
	}
	chatID := strconv.FormatInt(msg.Chat.ID, 10)
	chatType := strings.ToLower(strings.TrimSpace(msg.Chat.Type))
	text := strings.TrimSpace(msg.Text)
	if text == "" {
		// New members welcome message in groups.
		if len(msg.NewChatMembers) > 0 && chatType != "private" {
			s.handleBotNewMembers(ctx, api, cfg, msg)
		}
		return
	}

	tgID := ""
	tgUsername := ""
	tgDisplay := ""
	isChannel := false
	if msg.From != nil {
		tgID = strconv.FormatInt(msg.From.ID, 10)
		tgUsername = msg.From.Username
		tgDisplay = msg.From.DisplayName()
	} else if msg.SenderChat != nil && msg.SenderChat.Type == "channel" {
		isChannel = true
		binding, err := s.botChannelBinding(ctx, strconv.FormatInt(msg.SenderChat.ID, 10))
		if err != nil || binding == nil || strings.TrimSpace(binding.TGUserID) == "" {
			if strings.HasPrefix(text, "/") {
				_, _ = s.botSend(ctx, api, chatID, "❌ 频道未绑定账号\n\n💡 请先私聊机器人发送 /bind_channel <频道ID> 绑定频道", nil)
			}
			return
		}
		tgID = binding.TGUserID
		tgDisplay = msg.SenderChat.Title
	} else {
		return
	}

	if !isChannel {
		s.recordBotUser(ctx, tgID, tgDisplay)
		if s.botIsBlacklisted(ctx, tgID) {
			return
		}
	}

	isGroup := chatType == "group" || chatType == "supergroup"
	if isGroup {
		if !anyToBool(cfg["user_bot_group_enabled"], false) {
			return
		}
		allowed := splitBotList(anyToString(cfg["user_bot_allowed_groups"]))
		if len(allowed) > 0 && !containsString(allowed, chatID) {
			return
		}
	}

	// Interactive conversation state (private chat only).
	if !isGroup && !strings.HasPrefix(text, "/") {
		if state, data := s.getBotState(tgID); state != "" {
			s.handleBotStateInput(ctx, api, cfg, msg, tgID, tgDisplay, state, data, text)
			return
		}
		return
	}

	cmd, args, ok := parseBotCommand(text)
	if !ok {
		if !isGroup && !strings.HasPrefix(text, "/") {
			if state, data := s.getBotState(tgID); state != "" {
				s.handleBotStateInput(ctx, api, cfg, msg, tgID, tgDisplay, state, data, text)
			}
		}
		return
	}
	if cmd == "cancel" {
		s.clearBotState(tgID)
		s.botReply(ctx, api, msg, "已取消当前操作。", nil)
		return
	}
	if isGroup {
		if !s.botGroupCommandAllowed(cmd, cfg) {
			// Private-only commands used to disappear without any feedback, which
			// reads like "the bot does not answer". Tell the user where to run it.
			if botPrivateOnlyCommand(cmd) {
				s.scheduleBotGroupDelete(ctx, api, chatID, msg.MessageID, cfg)
				s.botReply(ctx, api, msg, "💬 请私聊机器人使用 <code>/"+cmd+"</code>。", nil)
			}
			return
		}
		s.scheduleBotGroupDelete(ctx, api, chatID, msg.MessageID, cfg)
	}

	isAdmin := s.botIsAdmin(tgID, cfg)
	if !isGroup && !isAdmin {
		if okRestrict, denyMsg := s.botCheckRestrictions(ctx, api, tgID, cfg); !okRestrict {
			s.botReply(ctx, api, msg, denyMsg, nil)
			return
		}
	}

	// Channel binding commands are allowed even without an account binding.
	switch cmd {
	case "bind_channel":
		s.cmdBotBindChannel(ctx, api, cfg, msg, tgID, isAdmin, args)
		return
	case "unbind_channel":
		s.cmdBotUnbindChannel(ctx, api, cfg, msg, tgID, isAdmin, args)
		return
	}

	s.dispatchBotCommand(ctx, api, cfg, msg, botCommandContext{
		ChatID:     chatID,
		ChatType:   chatType,
		IsGroup:    isGroup,
		TGUserID:   tgID,
		TGUsername: tgUsername,
		TGDisplay:  tgDisplay,
		IsAdmin:    isAdmin,
		IsChannel:  isChannel,
		Command:    cmd,
		Args:       args,
	})
}

type botCommandContext struct {
	ChatID     string
	ChatType   string
	IsGroup    bool
	TGUserID   string
	TGUsername string
	TGDisplay  string
	IsAdmin    bool
	IsChannel  bool
	Command    string
	Args       string
}

func (s *Service) dispatchBotCommand(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, c botCommandContext) {
	switch c.Command {
	case "start", "menu":
		s.cmdBotStart(ctx, api, cfg, msg, c)
	case "help":
		s.cmdBotHelp(ctx, api, cfg, msg, c)
	case "bind":
		s.cmdBotBind(ctx, api, cfg, msg, c)
	case "unbind":
		s.cmdBotUnbind(ctx, api, cfg, msg, c)
	case "profile":
		s.cmdBotProfile(ctx, api, cfg, msg, c)
	case "register":
		s.cmdBotRegister(ctx, api, cfg, msg, c)
	case "code":
		s.cmdBotCode(ctx, api, cfg, msg, c)
	case "renew":
		s.cmdBotRenew(ctx, api, cfg, msg, c)
	case "password":
		s.cmdBotPassword(ctx, api, cfg, msg, c)
	case "check":
		s.cmdBotCheck(ctx, api, cfg, msg, c)
	case "history":
		s.cmdBotHistory(ctx, api, cfg, msg, c)
	case "stats":
		s.cmdBotStats(ctx, api, cfg, msg, c)
	case "request":
		s.cmdBotRequest(ctx, api, cfg, msg, c)
	case "myrequests":
		s.cmdBotMyRequests(ctx, api, cfg, msg, c)
	case "server":
		s.cmdBotServer(ctx, api, cfg, msg, c)
	case "library":
		s.cmdBotLibrary(ctx, api, cfg, msg, c)
	case "bind115":
		s.cmdBotBind115(ctx, api, cfg, msg, c)
	case "search":
		s.cmdBotSearch(ctx, api, cfg, msg, c)
	case "now":
		s.cmdBotNow(ctx, api, cfg, msg, c)
	case "latest":
		s.cmdBotLatest(ctx, api, cfg, msg, c)
	case "recent":
		s.cmdBotRecent(ctx, api, cfg, msg, c)
	case "calendar":
		s.cmdBotCalendar(ctx, api, cfg, msg, c)
	case "whois":
		s.cmdBotWhois(ctx, api, cfg, msg, c)
	case "emby_restart":
		s.cmdBotEmbyRestart(ctx, api, cfg, msg, c)
	case "weekly":
		s.cmdBotPeriodStats(ctx, api, cfg, msg, c, 7, "本周")
	case "monthly":
		s.cmdBotPeriodStats(ctx, api, cfg, msg, c, 30, "本月")
	case "yearly":
		s.cmdBotPeriodStats(ctx, api, cfg, msg, c, 365, "年度")
	default:
		if !c.IsGroup {
			s.botReply(ctx, api, msg, "未知命令。发送 /help 查看可用指令。", nil)
		}
	}
}

// botPrivateOnlyCommand reports commands that only make sense in a private chat.
func botPrivateOnlyCommand(cmd string) bool {
	switch cmd {
	case "register", "code", "renew", "bind", "unbind", "password", "profile":
		return true
	}
	return false
}

func (s *Service) botGroupCommandAllowed(cmd string, cfg map[string]any) bool {
	allowedRaw := anyToString(cfg["user_bot_group_commands"])
	if strings.TrimSpace(allowedRaw) == "" {
		allowedRaw = "help,history,stats"
	}
	allowed := map[string]bool{}
	for _, item := range splitCSVTrimmed(allowedRaw) {
		allowed[strings.ToLower(item)] = true
	}
	canonical := cmd
	switch cmd {
	case "menu", "start":
		canonical = "help"
	}
	if allowed[canonical] {
		return true
	}
	// Commands without an explicit group toggle are allowed only if listed.
	return false
}

func (s *Service) scheduleBotGroupDelete(ctx context.Context, api BotTelegramAPI, chatID string, messageID int64, cfg map[string]any) {
	delay := anyToInt(cfg["user_bot_group_delete_delay"], 30)
	if delay <= 0 || messageID <= 0 {
		return
	}
	go func() {
		timer := time.NewTimer(time.Duration(delay) * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			dCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = api.DeleteMessage(dCtx, chatID, messageID)
		}
	}()
}

func (s *Service) handleBotNewMembers(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage) {
	if !anyToBool(cfg["user_bot_group_enabled"], false) {
		return
	}
	welcome := strings.TrimSpace(anyToString(cfg["user_bot_welcome_msg"]))
	if welcome == "" {
		return
	}
	for _, member := range msg.NewChatMembers {
		if member.IsBot {
			continue
		}
		text := strings.ReplaceAll(welcome, "{name}", html.EscapeString(member.DisplayName()))
		_, _ = s.botSend(ctx, api, strconv.FormatInt(msg.Chat.ID, 10), text, nil)
	}
}

func (s *Service) handleBotStateInput(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, tgID, tgDisplay, state string, data map[string]any, text string) {
	switch state {
	case "register_name":
		s.completeBotRegister(ctx, api, cfg, msg, tgID, tgDisplay, text, "", "open")
	case "code_input_name":
		code, _ := data["code"].(string)
		s.completeBotRegister(ctx, api, cfg, msg, tgID, tgDisplay, text, code, "code")
	case "change_pwd_current":
		s.setBotState(tgID, "change_pwd_new", map[string]any{"current": text})
		s.botReply(ctx, api, msg, "🔐 请输入新密码（至少 8 位）：", nil)
	case "change_pwd_new":
		if len(strings.TrimSpace(text)) < 8 {
			s.botReply(ctx, api, msg, "❌ 新密码至少 8 位，请重新输入：", nil)
			return
		}
		data["new"] = strings.TrimSpace(text)
		s.setBotState(tgID, "change_pwd_confirm", data)
		s.botReply(ctx, api, msg, "🔐 请再次输入新密码进行确认：", nil)
	case "change_pwd_confirm":
		newPwd, _ := data["new"].(string)
		if strings.TrimSpace(text) != newPwd {
			s.clearBotState(tgID)
			s.botReply(ctx, api, msg, "❌ 两次密码不一致，修改失败。", nil)
			return
		}
		current, _ := data["current"].(string)
		s.clearBotState(tgID)
		s.completeBotPasswordChange(ctx, api, cfg, msg, tgID, current, newPwd)
	case "rebind_reason":
		s.clearBotState(tgID)
		s.botReply(ctx, api, msg, "已取消换绑申请。", nil)
	case "bind_input":
		if len(strings.Fields(text)) < 2 {
			s.botReply(ctx, api, msg, "❌ 格式：<code>用户名 密码</code>（用空格隔开），请重新发送。", botCancelKeyboard())
			return
		}
		s.clearBotState(tgID)
		s.dispatchBotStateCommand(ctx, api, cfg, msg, tgID, tgDisplay, "bind", text)
	case "code_input":
		s.clearBotState(tgID)
		s.dispatchBotStateCommand(ctx, api, cfg, msg, tgID, tgDisplay, "code", text)
	case "renew_input":
		s.clearBotState(tgID)
		s.dispatchBotStateCommand(ctx, api, cfg, msg, tgID, tgDisplay, "renew", text)
	case "request_input":
		s.clearBotState(tgID)
		s.dispatchBotStateCommand(ctx, api, cfg, msg, tgID, tgDisplay, "request", text)
	case "search_input":
		s.clearBotState(tgID)
		s.dispatchBotStateCommand(ctx, api, cfg, msg, tgID, tgDisplay, "search", text)
	case "whois_input":
		s.clearBotState(tgID)
		s.dispatchBotStateCommand(ctx, api, cfg, msg, tgID, tgDisplay, "whois", text)
	default:
		s.clearBotState(tgID)
	}
}

// dispatchBotStateCommand runs a command collected from an interactive button
// prompt (for example the bind or search flow).
func (s *Service) dispatchBotStateCommand(ctx context.Context, api BotTelegramAPI, cfg map[string]any, msg *telegram.IncomingMessage, tgID, tgDisplay, cmd, args string) {
	chatID := ""
	chatType := "private"
	tgUsername := ""
	if msg != nil {
		if msg.Chat.ID != 0 {
			chatID = strconv.FormatInt(msg.Chat.ID, 10)
		}
		if msg.Chat.Type != "" {
			chatType = msg.Chat.Type
		}
		if msg.From != nil {
			tgUsername = msg.From.Username
		}
	}
	s.dispatchBotCommand(ctx, api, cfg, msg, botCommandContext{
		ChatID:     chatID,
		ChatType:   chatType,
		TGUserID:   tgID,
		TGUsername: tgUsername,
		TGDisplay:  tgDisplay,
		IsAdmin:    s.botIsAdmin(tgID, cfg),
		Command:    cmd,
		Args:       strings.TrimSpace(args),
	})
}

// ---------------- Callback Query Handling ----------------

func (s *Service) handleBotCallback(ctx context.Context, api BotTelegramAPI, cfg map[string]any, cq *telegram.CallbackQuery) {
	if cq == nil || cq.From == nil {
		return
	}
	_ = api.AnswerCallbackQuery(ctx, cq.ID, "", false)
	tgID := strconv.FormatInt(cq.From.ID, 10)
	if s.botIsBlacklisted(ctx, tgID) {
		return
	}
	chatID := ""
	if cq.Message != nil {
		chatID = strconv.FormatInt(cq.Message.Chat.ID, 10)
	}
	if chatID == "" {
		chatID = tgID
	}
	editCtx := ctx
	if cq.Message != nil && cq.Message.MessageID > 0 {
		editCtx = withBotEditTarget(ctx, chatID, cq.Message.MessageID)
	}
	data := strings.TrimSpace(cq.Data)
	switch {
	case strings.HasPrefix(data, "req:"):
		s.callbackBotRequest(editCtx, api, cfg, cq, chatID, tgID, strings.TrimPrefix(data, "req:"))
	case data == "ub_menu", data == "menu:main":
		card := &telegram.IncomingMessage{Chat: telegram.IncomingChat{ID: mustParseInt64(chatID), Type: "private"}, From: cq.From}
		c := botCommandContext{ChatID: chatID, ChatType: "private", TGUserID: tgID, TGUsername: cq.From.Username, TGDisplay: cq.From.DisplayName(), IsAdmin: s.botIsAdmin(tgID, cfg)}
		s.cmdBotStart(editCtx, api, cfg, card, c)
	case data == "menu:watch":
		// The 观看 button opens the watch statistics directly instead of a submenu.
		s.handleBotCallbackSimple(editCtx, api, cfg, cq, chatID, tgID, "stats")
	case strings.HasPrefix(data, "menu:"):
		if cat := strings.TrimPrefix(data, "menu:"); cat != "main" {
			_, _ = s.botSend(editCtx, api, chatID, s.botHelpCategory(cfg, tgID, hdhiveMenuCategory(cat)), s.botMenuKeyboard(cfg, tgID, cat))
		}
	case strings.HasPrefix(data, "help:"):
		if cat := strings.TrimPrefix(data, "help:"); cat == "all" {
			// Send a new message with command descriptions instead of editing
			// the card into a large button wall.
			_, _ = s.botSend(ctx, api, chatID, s.botHelpText(cfg, tgID, cq.From), nil)
		} else {
			_, _ = s.botSend(editCtx, api, chatID, s.botHelpCategory(cfg, tgID, hdhiveMenuCategory(cat)), s.botMenuKeyboard(cfg, tgID, hdhiveMenuCategory(cat)))
		}
	case strings.HasPrefix(data, "run:"):
		s.handleBotCallbackSimple(editCtx, api, cfg, cq, chatID, tgID, strings.TrimPrefix(data, "run:"))
	case strings.HasPrefix(data, "hint:"):
		_, _ = s.botSend(editCtx, api, chatID, botCommandHint(strings.TrimPrefix(data, "hint:")), s.botMainKeyboard(cfg, tgID))
	case strings.HasPrefix(data, "ub_cancel_state"):
		s.clearBotState(tgID)
		_, _ = s.botSend(editCtx, api, chatID, "已取消。", s.botMainKeyboard(cfg, tgID))
	}
}

func (s *Service) handleBotCallbackSimple(ctx context.Context, api BotTelegramAPI, cfg map[string]any, cq *telegram.CallbackQuery, chatID, tgID, cmd string) {
	fakeMsg := &telegram.IncomingMessage{Chat: telegram.IncomingChat{ID: mustParseInt64(chatID), Type: "private"}, From: cq.From}
	c := botCommandContext{ChatID: chatID, ChatType: "private", TGUserID: tgID, TGUsername: cq.From.Username, TGDisplay: cq.From.DisplayName(), IsAdmin: s.botIsAdmin(tgID, cfg), Command: cmd}
	s.dispatchBotCommand(ctx, api, cfg, fakeMsg, c)
}

// hdhiveMenuCategory maps compact callback ids to help categories.
func hdhiveMenuCategory(cat string) string {
	switch strings.TrimSpace(cat) {
	case "acct", "account":
		return "account"
	case "watch":
		return "watch"
	case "req", "request":
		return "request"
	case "admin":
		return "admin"
	}
	return "account"
}

func mustParseInt64(s string) int64 {
	v, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return v
}

func containsString(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// botWeComTest is declared in service.go; keep the HTTP import used for server
// line probing helpers in bot_commands.go.
var _ = http.MethodGet
