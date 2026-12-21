package community

import (
	"context"
	"hash/fnv"
	"html"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"mediahub-go/internal/domain/auth"
	"mediahub-go/internal/gateway/telegram"
)

type MiniAppBotButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
}

type MiniAppBotMessage struct {
	ID      int64                `json:"id"`
	Mode    string               `json:"mode"` // "send" or "edit"
	HTML    string               `json:"html"`
	Text    string               `json:"text"`
	Buttons [][]MiniAppBotButton `json:"buttons,omitempty"`
}

type MiniAppBotCommand struct {
	Cmd         string `json:"cmd"`
	Label       string `json:"label"`
	Hint        string `json:"hint"`
	NeedsArg    bool   `json:"needs_arg"`
	Placeholder string `json:"placeholder"`
}

type captureBotAPI struct {
	mu        sync.Mutex
	nextMsgID int64
	messages  []MiniAppBotMessage
	toast     string
}

func newCaptureBotAPI() *captureBotAPI {
	return &captureBotAPI{
		nextMsgID: 1000,
		messages:  make([]MiniAppBotMessage, 0),
	}
}

func (c *captureBotAPI) GetUpdates(context.Context, int64, int, []string) ([]telegram.Update, error) {
	return nil, nil
}

func (c *captureBotAPI) SendMessage(_ context.Context, req telegram.SendMessageRequest) (*telegram.MessageResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nextMsgID < 1000 {
		c.nextMsgID = 1000
	}
	id := c.nextMsgID
	c.nextMsgID++
	c.messages = append(c.messages, MiniAppBotMessage{
		ID:      id,
		Mode:    "send",
		HTML:    req.Text,
		Text:    stripBotHTML(req.Text),
		Buttons: parseBotInlineButtons(req.ReplyMarkup),
	})
	return &telegram.MessageResult{MessageID: id, ChatID: req.ChatID}, nil
}

func (c *captureBotAPI) EditMessageText(_ context.Context, req telegram.EditMessageRequest) (*telegram.MessageResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = append(c.messages, MiniAppBotMessage{
		ID:      req.MessageID,
		Mode:    "edit",
		HTML:    req.Text,
		Text:    stripBotHTML(req.Text),
		Buttons: parseBotInlineButtons(req.ReplyMarkup),
	})
	return &telegram.MessageResult{MessageID: req.MessageID, ChatID: req.ChatID}, nil
}

func (c *captureBotAPI) DeleteMessage(context.Context, string, int64) error {
	return nil
}

func (c *captureBotAPI) AnswerCallbackQuery(_ context.Context, _ string, text string, _ bool) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	c.mu.Lock()
	c.toast = text
	c.mu.Unlock()
	return nil
}

func (c *captureBotAPI) GetChat(context.Context, string) (*telegram.ChatInfo, error) {
	return nil, nil
}

func (c *captureBotAPI) GetChatMember(context.Context, string, string) (string, error) {
	return "", nil
}

func (c *captureBotAPI) SetMyCommands(context.Context, []telegram.BotCommand) error {
	return nil
}

func (c *captureBotAPI) snapshot() ([]MiniAppBotMessage, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]MiniAppBotMessage, len(c.messages))
	copy(out, c.messages)
	return out, c.toast
}

var botHTMLTagRe = regexp.MustCompile(`</?[a-zA-Z][^>]*>`)

func stripBotHTML(raw string) string {
	if raw == "" {
		return ""
	}
	return html.UnescapeString(botHTMLTagRe.ReplaceAllString(raw, ""))
}

func parseBotInlineButtons(markup any) [][]MiniAppBotButton {
	if markup == nil {
		return nil
	}
	m, ok := markup.(map[string]any)
	if !ok {
		return nil
	}
	kb, ok := m["inline_keyboard"]
	if !ok || kb == nil {
		return nil
	}
	rows := make([][]MiniAppBotButton, 0)
	switch v := kb.(type) {
	case [][]map[string]any:
		for _, rawRow := range v {
			row := make([]MiniAppBotButton, 0, len(rawRow))
			for _, rawBtn := range rawRow {
				if btn, ok := miniAppButtonFromMap(rawBtn); ok {
					row = append(row, btn)
				}
			}
			if len(row) > 0 {
				rows = append(rows, row)
			}
		}
	case []map[string]any:
		row := make([]MiniAppBotButton, 0, len(v))
		for _, rawBtn := range v {
			if btn, ok := miniAppButtonFromMap(rawBtn); ok {
				row = append(row, btn)
			}
		}
		if len(row) > 0 {
			rows = append(rows, row)
		}
	case []any:
		for _, rawRow := range v {
			row := make([]MiniAppBotButton, 0)
			switch rowValue := rawRow.(type) {
			case []map[string]any:
				for _, rawBtn := range rowValue {
					if btn, ok := miniAppButtonFromMap(rawBtn); ok {
						row = append(row, btn)
					}
				}
			case []any:
				for _, rawBtn := range rowValue {
					switch btnValue := rawBtn.(type) {
					case map[string]any:
						if btn, ok := miniAppButtonFromMap(btnValue); ok {
							row = append(row, btn)
						}
					case map[string]string:
						btn := MiniAppBotButton{
							Text:         btnValue["text"],
							CallbackData: btnValue["callback_data"],
							URL:          btnValue["url"],
						}
						if btn.Text != "" || btn.CallbackData != "" || btn.URL != "" {
							row = append(row, btn)
						}
					}
				}
			case map[string]any:
				if btn, ok := miniAppButtonFromMap(rowValue); ok {
					row = append(row, btn)
				}
			}
			if len(row) > 0 {
				rows = append(rows, row)
			}
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return rows
}

func miniAppButtonFromMap(m map[string]any) (MiniAppBotButton, bool) {
	if m == nil {
		return MiniAppBotButton{}, false
	}
	btn := MiniAppBotButton{
		Text:         anyToString(m["text"]),
		CallbackData: anyToString(m["callback_data"]),
		URL:          anyToString(m["url"]),
	}
	if btn.Text == "" && btn.CallbackData == "" && btn.URL == "" {
		return MiniAppBotButton{}, false
	}
	return btn, true
}

func cloneBotConfig(cfg map[string]any) map[string]any {
	out := make(map[string]any, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}
	return out
}

func fnv64a(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func appendCSVValue(raw, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return strings.TrimSpace(raw)
	}
	parts := splitCSVTrimmed(raw)
	for _, part := range parts {
		if part == value {
			return strings.Join(parts, ",")
		}
	}
	parts = append(parts, value)
	return strings.Join(parts, ",")
}

func removeCSVValue(raw, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return strings.TrimSpace(raw)
	}
	parts := splitCSVTrimmed(raw)
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != value {
			out = append(out, part)
		}
	}
	return strings.Join(out, ",")
}

func (s *Service) resolveMiniAppIdentity(ctx context.Context, p *auth.Principal) (int64, string, *TGBinding) {
	if p == nil {
		return 0, "", nil
	}
	if b, _ := s.botFindBindingByEmbyUserID(ctx, p.UserID); b != nil && mustParseInt64(b.TGUserID) != 0 {
		return mustParseInt64(b.TGUserID), b.TGUserID, nil
	}
	if b, _ := s.botFindBindingByUsername(ctx, p.Username); b != nil && mustParseInt64(b.TGUserID) != 0 {
		return mustParseInt64(b.TGUserID), b.TGUserID, nil
	}
	chatID := -(1000000000000 + int64(fnv64a("mp:"+p.UserID)%899999999999))
	tgID := strconv.FormatInt(chatID, 10)
	return chatID, tgID, &TGBinding{
		TGUserID:      tgID,
		EmbyUserID:    p.UserID,
		EmbyUsername:  p.Username,
		NotifyEnabled: false,
		BoundAt:       "小程序直连",
	}
}

func (s *Service) prepareMiniAppBotConfig(cfg map[string]any, p *auth.Principal, tgID string) map[string]any {
	reqCfg := cloneBotConfig(cfg)
	reqCfg["user_bot_restriction_enabled"] = false
	if p != nil && p.IsAdmin() {
		reqCfg["tg_chat_id"] = appendCSVValue(anyToString(reqCfg["tg_chat_id"]), tgID)
	} else if strings.HasPrefix(strings.TrimSpace(tgID), "-") || !s.botIsAdmin(tgID, cfg) {
		reqCfg["tg_chat_id"] = removeCSVValue(anyToString(reqCfg["tg_chat_id"]), tgID)
	}
	return reqCfg
}

func miniAppBotCategories(isAdmin bool) map[string][]MiniAppBotCommand {
	categories := map[string][]MiniAppBotCommand{
		"account": {
			{Cmd: "/start", Label: "主菜单", Hint: "打开机器人主菜单", NeedsArg: false, Placeholder: ""},
			{Cmd: "/help", Label: "全部命令", Hint: "查看全部命令说明", NeedsArg: false, Placeholder: ""},
			{Cmd: "/bind", Label: "绑定账号", Hint: "绑定媒体账号：/bind 用户名 密码", NeedsArg: true, Placeholder: "用户名 密码"},
			{Cmd: "/unbind", Label: "解除绑定", Hint: "解除当前账号绑定", NeedsArg: false, Placeholder: ""},
			{Cmd: "/profile", Label: "个人中心", Hint: "查看个人中心与有效期", NeedsArg: false, Placeholder: ""},
			{Cmd: "/password", Label: "修改密码", Hint: "修改媒体账号密码", NeedsArg: false, Placeholder: ""},
			{Cmd: "/register", Label: "自助注册", Hint: "自助注册新账号", NeedsArg: false, Placeholder: ""},
			{Cmd: "/code", Label: "注册码", Hint: "使用注册码注册：/code 注册码", NeedsArg: true, Placeholder: "注册码"},
			{Cmd: "/renew", Label: "续期码", Hint: "使用续期码续期：/renew 续期码", NeedsArg: true, Placeholder: "续期码"},
		},
		"watch": {
			{Cmd: "/history", Label: "最近观看", Hint: "查看最近观看记录，可带页码：/history [页码]", NeedsArg: false, Placeholder: "页码（可选）"},
			{Cmd: "/stats", Label: "观看统计", Hint: "查看观看统计", NeedsArg: false, Placeholder: ""},
			{Cmd: "/library", Label: "媒体库", Hint: "查看媒体库统计", NeedsArg: false, Placeholder: ""},
			{Cmd: "/server", Label: "服务器状态", Hint: "查看服务器线路与状态", NeedsArg: false, Placeholder: ""},
			{Cmd: "/bind115", Label: "115 绑定", Hint: "查看 115 网盘绑定状态", NeedsArg: false, Placeholder: ""},
		},
		"request": {
			{Cmd: "/request", Label: "求片", Hint: "提交求片：/request 剧名", NeedsArg: true, Placeholder: "影视名称"},
			{Cmd: "/myrequests", Label: "我的求片", Hint: "查看我的求片进度", NeedsArg: false, Placeholder: ""},
		},
	}
	if isAdmin {
		categories["admin"] = []MiniAppBotCommand{
			{Cmd: "/check", Label: "连通性检查", Hint: "检查媒体服务器、数据库与机器人状态", NeedsArg: false, Placeholder: ""},
			{Cmd: "/search", Label: "搜索影视", Hint: "搜索影视：/search 关键词", NeedsArg: true, Placeholder: "关键词"},
			{Cmd: "/now", Label: "正在播放", Hint: "查看当前正在播放的会话", NeedsArg: false, Placeholder: ""},
			{Cmd: "/latest", Label: "最近入库", Hint: "查看最近入库内容", NeedsArg: false, Placeholder: ""},
			{Cmd: "/recent", Label: "最近播放", Hint: "查看最近播放记录", NeedsArg: false, Placeholder: ""},
			{Cmd: "/calendar", Label: "今日更新", Hint: "查看今日更新日历", NeedsArg: false, Placeholder: ""},
			{Cmd: "/weekly", Label: "本周统计", Hint: "查看本周统计", NeedsArg: false, Placeholder: ""},
			{Cmd: "/monthly", Label: "本月统计", Hint: "查看本月统计", NeedsArg: false, Placeholder: ""},
			{Cmd: "/yearly", Label: "年度统计", Hint: "查看年度统计", NeedsArg: false, Placeholder: ""},
			{Cmd: "/whois", Label: "用户信息", Hint: "查看用户信息：/whois 用户名", NeedsArg: true, Placeholder: "用户名"},
			{Cmd: "/emby_restart", Label: "重启媒体服务器", Hint: "重启媒体服务器（需二次确认）", NeedsArg: false, Placeholder: ""},
		}
	}
	return categories
}

func (s *Service) handleMiniAppBotMenu(w http.ResponseWriter, r *http.Request) {
	p, ok := s.resolvePrincipal(r)
	if !ok || p == nil || strings.TrimSpace(p.UserID) == "" {
		p = nil
	}
	cfg, _ := s.loadRawBotSettings(r.Context())
	resp := map[string]any{
		"status":           "success",
		"authenticated":    p != nil,
		"open_reg_enabled": anyToBool(cfg["user_bot_open_reg"], false),
		"categories":       miniAppBotCategories(p != nil && p.IsAdmin()),
	}
	if p != nil {
		_, tgID, _ := s.resolveMiniAppIdentity(r.Context(), p)
		state, _ := s.getBotState(tgID)
		resp["user"] = map[string]any{
			"id":       p.UserID,
			"username": p.Username,
			"is_admin": p.IsAdmin(),
		}
		resp["state"] = state
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Service) handleMiniAppBotExec(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requirePrincipal(w, r)
	if !ok {
		return
	}
	var body struct {
		Text         string `json:"text"`
		CallbackData string `json:"callback_data"`
		MessageID    int64  `json:"message_id"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	text := strings.TrimSpace(body.Text)
	callbackData := strings.TrimSpace(body.CallbackData)
	if text == "" && callbackData == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "text or callback_data is required")
		return
	}

	ctx := r.Context()
	cfg, _ := s.loadRawBotSettings(ctx)
	chatID, tgID, virtualBinding := s.resolveMiniAppIdentity(ctx, p)
	if virtualBinding != nil {
		ctx = withBotVirtualBinding(ctx, virtualBinding)
	}
	reqCfg := s.prepareMiniAppBotConfig(cfg, p, tgID)
	from := &telegram.IncomingUser{
		ID:        chatID,
		FirstName: firstNonEmptyStr(p.Username, p.UserID),
		Username:  p.Username,
	}

	var upd telegram.Update
	if callbackData != "" {
		upd = telegram.Update{CallbackQuery: &telegram.CallbackQuery{
			ID:   "mp_cb",
			From: from,
			Message: &telegram.IncomingMessage{
				MessageID: body.MessageID,
				Chat:      telegram.IncomingChat{ID: chatID, Type: "private"},
			},
			Data: callbackData,
		}}
	} else {
		upd = telegram.Update{Message: &telegram.IncomingMessage{
			MessageID: 1,
			Chat:      telegram.IncomingChat{ID: chatID, Type: "private"},
			From:      from,
			Text:      text,
		}}
	}

	capAPI := newCaptureBotAPI()
	unlock := s.lockBotUser(botUpdateLockKey(upd))
	defer unlock()
	s.processBotUpdate(ctx, capAPI, reqCfg, upd)

	curState, _ := s.getBotState(tgID)
	messages, toast := capAPI.snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"state":  curState,
		"toast":  toast,
		"user": map[string]any{
			"id":       p.UserID,
			"username": p.Username,
			"is_admin": p.IsAdmin(),
		},
		"messages": messages,
	})
}

func (s *Service) handleMiniAppBotGuest(w http.ResponseWriter, r *http.Request) {
	var body struct {
		GuestID      string `json:"guest_id"`
		Text         string `json:"text"`
		CallbackData string `json:"callback_data"`
	}
	if err := decodeRequiredJSON(r, &body); err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", err.Error())
		return
	}
	guestID := strings.TrimSpace(body.GuestID)
	if guestID == "" || len([]rune(guestID)) > 64 {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "guest_id is required and must be at most 64 characters")
		return
	}
	text := strings.TrimSpace(body.Text)
	callbackData := strings.TrimSpace(body.CallbackData)
	if text == "" && callbackData == "" {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_argument", "text or callback_data is required")
		return
	}

	chatID := -(2000000000000 + int64(fnv64a("guest:"+guestID)%899999999999))
	tgID := strconv.FormatInt(chatID, 10)
	allowed := false
	if callbackData != "" {
		switch callbackData {
		case "run:register", "run:code", "ub_cancel_state":
			allowed = true
		}
	} else if strings.HasPrefix(text, "/") {
		cmd, args := splitMiniAppGuestCommand(text)
		switch cmd {
		case "code":
			allowed = true
		case "register", "cancel":
			allowed = args == ""
		}
	} else {
		state, _ := s.getBotState(tgID)
		switch state {
		case "register_name", "code_input", "code_input_name":
			allowed = true
		}
	}
	if !allowed {
		writeErrorJSON(w, http.StatusForbidden, "guest_command_not_allowed", "请先登录 FBZ 账号后再使用该功能")
		return
	}

	from := &telegram.IncomingUser{ID: chatID, FirstName: "小程序访客", Username: "guest"}
	var upd telegram.Update
	if callbackData != "" {
		upd = telegram.Update{CallbackQuery: &telegram.CallbackQuery{
			ID:   "mp_cb",
			From: from,
			Message: &telegram.IncomingMessage{
				MessageID: 1,
				Chat:      telegram.IncomingChat{ID: chatID, Type: "private"},
			},
			Data: callbackData,
		}}
	} else {
		upd = telegram.Update{Message: &telegram.IncomingMessage{
			MessageID: 1,
			Chat:      telegram.IncomingChat{ID: chatID, Type: "private"},
			From:      from,
			Text:      text,
		}}
	}

	ctx := r.Context()
	cfg, _ := s.loadRawBotSettings(ctx)
	reqCfg := cloneBotConfig(cfg)
	reqCfg["user_bot_restriction_enabled"] = false
	reqCfg["tg_chat_id"] = removeCSVValue(anyToString(reqCfg["tg_chat_id"]), tgID)

	capAPI := newCaptureBotAPI()
	unlock := s.lockBotUser(botUpdateLockKey(upd))
	defer unlock()
	s.processBotUpdate(ctx, capAPI, reqCfg, upd)

	curState, _ := s.getBotState(tgID)
	messages, toast := capAPI.snapshot()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "success",
		"state":    curState,
		"toast":    toast,
		"messages": messages,
	})
}

func splitMiniAppGuestCommand(text string) (cmd, args string) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return "", ""
	}
	trimmed = strings.TrimPrefix(trimmed, "/")
	head := trimmed
	if idx := strings.IndexAny(trimmed, " \t\n"); idx >= 0 {
		head = trimmed[:idx]
		args = strings.TrimSpace(trimmed[idx+1:])
	}
	if at := strings.Index(head, "@"); at >= 0 {
		head = head[:at]
	}
	return strings.ToLower(strings.TrimSpace(head)), args
}
