package telegram

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	// DefaultBaseURL is the official Telegram Bot API endpoint.
	DefaultBaseURL = "https://api.telegram.org"
	// DefaultTimeout is the default HTTP timeout for Telegram Bot API calls.
	DefaultTimeout = 15 * time.Second
)

var (
	// ErrNotConfigured indicates bot token is missing.
	ErrNotConfigured = errors.New("telegram: bot token not configured")
	// ErrChatIDRequired indicates neither request nor client default chat_id was provided.
	ErrChatIDRequired = errors.New("telegram: chat_id is required")
	// ErrInvalidProxyURL indicates a malformed or unsupported proxy URL.
	ErrInvalidProxyURL = errors.New("telegram: invalid proxy URL")
	// ErrUpdateConflict indicates another getUpdates poller is active (HTTP 409).
	ErrUpdateConflict = errors.New("telegram: getUpdates conflict (409)")

	reBotTokenSegment = regexp.MustCompile(`(?i)\bbot[0-9]{4,}:[A-Za-z0-9_-]{8,}`)
)

// Client defines the Telegram Bot gateway interface.
type Client interface {
	Configured() bool
	DefaultChatID() string
	SendMessage(ctx context.Context, req SendMessageRequest) (*MessageResult, error)
	SendPhoto(ctx context.Context, req SendPhotoRequest) (*MessageResult, error)
	DeleteMessage(ctx context.Context, chatID string, messageID int64) error
}

// Config configures HTTPClient with optional proxy, custom base URL, and injectable http.Client.
type Config struct {
	BotToken   string
	ChatID     string
	BaseURL    string
	ProxyURL   string
	Timeout    time.Duration
	HTTPClient *http.Client
}

// SendMessageRequest defines parameters for Telegram sendMessage.
type SendMessageRequest struct {
	ChatID                string
	Text                  string
	ParseMode             string
	ReplyMarkup           any
	DisableWebPagePreview bool
	DisableNotification   bool
	MessageThreadID       int64
}

// SendPhotoRequest defines parameters for Telegram sendPhoto.
// Provide either Photo (URL or Telegram file_id) OR PhotoBytes (+ optional Filename).
type SendPhotoRequest struct {
	ChatID              string
	Photo               string
	PhotoBytes          []byte
	Filename            string
	Caption             string
	ParseMode           string
	ReplyMarkup         any
	HasSpoiler          bool
	DisableNotification bool
	MessageThreadID     int64
}

// EditMessageRequest defines parameters for Telegram editMessageText.
type EditMessageRequest struct {
	ChatID                string
	MessageID             int64
	Text                  string
	ParseMode             string
	ReplyMarkup           any
	DisableWebPagePreview bool
}

// MessageResult captures the Telegram message metadata returned by sendMessage / sendPhoto.
type MessageResult struct {
	MessageID int64  `json:"message_id"`
	ChatID    string `json:"chat_id,omitempty"`
}

// IncomingChat captures minimal chat metadata from Telegram Bot API updates.
type IncomingChat struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Title    string `json:"title,omitempty"`
	Username string `json:"username,omitempty"`
}

// IncomingUser captures the sender of a Telegram message or callback.
type IncomingUser struct {
	ID           int64  `json:"id"`
	IsBot        bool   `json:"is_bot"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name,omitempty"`
	Username     string `json:"username,omitempty"`
	LanguageCode string `json:"language_code,omitempty"`
}

// DisplayName returns the best human-readable name for a Telegram user.
func (u *IncomingUser) DisplayName() string {
	if u == nil {
		return ""
	}
	name := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
	if name != "" {
		return name
	}
	if strings.TrimSpace(u.Username) != "" {
		return "@" + strings.TrimSpace(u.Username)
	}
	return strconv.FormatInt(u.ID, 10)
}

// MessageEntity is a Telegram message entity (mentions, text_mention, commands...).
type MessageEntity struct {
	Type   string        `json:"type"`
	Offset int           `json:"offset"`
	Length int           `json:"length"`
	User   *IncomingUser `json:"user,omitempty"`
}

// ForwardOrigin captures Telegram Bot API 7.0+ message origin metadata.
type ForwardOrigin struct {
	Type      string        `json:"type"`
	Chat      *IncomingChat `json:"chat,omitempty"`
	MessageID int64         `json:"message_id,omitempty"`
}

// IncomingMessage captures message fields needed by the channel unpinner and
// the interactive user bot (commands, replies, mentions and group membership).
type IncomingMessage struct {
	MessageID            int64            `json:"message_id"`
	Chat                 IncomingChat     `json:"chat"`
	From                 *IncomingUser    `json:"from,omitempty"`
	Date                 int64            `json:"date,omitempty"`
	Text                 string           `json:"text,omitempty"`
	Caption              string           `json:"caption,omitempty"`
	Entities             []MessageEntity  `json:"entities,omitempty"`
	CaptionEntities      []MessageEntity  `json:"caption_entities,omitempty"`
	ReplyToMessage       *IncomingMessage `json:"reply_to_message,omitempty"`
	NewChatMembers       []IncomingUser   `json:"new_chat_members,omitempty"`
	MessageThreadID      int64            `json:"message_thread_id,omitempty"`
	IsAutomaticForward   bool             `json:"is_automatic_forward"`
	SenderChat           *IncomingChat    `json:"sender_chat,omitempty"`
	ForwardFromChat      *IncomingChat    `json:"forward_from_chat,omitempty"`
	ForwardFromMessageID int64            `json:"forward_from_message_id,omitempty"`
	ForwardOrigin        *ForwardOrigin   `json:"forward_origin,omitempty"`
}

// CallbackQuery captures a Telegram inline-keyboard button press.
type CallbackQuery struct {
	ID      string           `json:"id"`
	From    *IncomingUser    `json:"from,omitempty"`
	Message *IncomingMessage `json:"message,omitempty"`
	Data    string           `json:"data,omitempty"`
}

// BotCommand describes one entry of the Telegram bot command menu.
type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// BotUser is the response of getMe.
type BotUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	Username  string `json:"username,omitempty"`
}

// ChatInfo is the subset of getChat used by the user bot.
type ChatInfo struct {
	ID       int64  `json:"id"`
	Type     string `json:"type"`
	Title    string `json:"title,omitempty"`
	Username string `json:"username,omitempty"`
}

// ChatMember is the subset of getChatMember used for membership restriction checks.
type ChatMember struct {
	Status string `json:"status"`
}

// OriginChannelMessage returns the originating channel chat ID and message ID
// for an automatic channel forward, if present.
func (m *IncomingMessage) OriginChannelMessage() (channelID string, channelMsgID int64, ok bool) {
	if m == nil || !m.IsAutomaticForward {
		return "", 0, false
	}
	if m.ForwardOrigin != nil && m.ForwardOrigin.Type == "channel" &&
		m.ForwardOrigin.Chat != nil && m.ForwardOrigin.Chat.ID != 0 &&
		m.ForwardOrigin.MessageID > 0 {
		return strconv.FormatInt(m.ForwardOrigin.Chat.ID, 10), m.ForwardOrigin.MessageID, true
	}
	if m.ForwardFromChat != nil && m.ForwardFromChat.ID != 0 && m.ForwardFromMessageID > 0 {
		return strconv.FormatInt(m.ForwardFromChat.ID, 10), m.ForwardFromMessageID, true
	}
	if m.SenderChat != nil && m.SenderChat.ID != 0 && m.ForwardFromMessageID > 0 {
		return strconv.FormatInt(m.SenderChat.ID, 10), m.ForwardFromMessageID, true
	}
	return "", 0, false
}

// Update captures a Telegram Bot API update item returned by getUpdates.
type Update struct {
	UpdateID      int64            `json:"update_id"`
	Message       *IncomingMessage `json:"message,omitempty"`
	CallbackQuery *CallbackQuery   `json:"callback_query,omitempty"`
}

// LinkedGroupUnpinClient is an optional extension implemented by *HTTPClient
// for polling channel auto-forward updates and unpinning specific group messages.
type LinkedGroupUnpinClient interface {
	GetUpdates(ctx context.Context, offset int64, timeoutSec int, allowedUpdates []string) ([]Update, error)
	UnpinChatMessage(ctx context.Context, chatID string, messageID int64) error
}

var _ LinkedGroupUnpinClient = (*HTTPClient)(nil)

// HTTPClient is a concurrency-safe Telegram Bot API HTTP client with proxy support and strict token redaction.
type HTTPClient struct {
	botToken   string
	chatID     string
	baseURL    string
	proxyURL   string
	httpClient *http.Client
}

// NewClient constructs a Telegram Bot client with default settings (Stage 0 compatible signature).
func NewClient(botToken, chatID string) *HTTPClient {
	c, _ := NewClientWithConfig(Config{
		BotToken: botToken,
		ChatID:   chatID,
	})
	return c
}

// NewClientWithConfig constructs a Telegram Bot client with proxy, timeout, base URL, and optional HTTPClient.
func NewClientWithConfig(cfg Config) (*HTTPClient, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	httpClient := cfg.HTTPClient
	proxyURL := strings.TrimSpace(cfg.ProxyURL)
	if httpClient == nil {
		transport, err := buildProxyTransport(proxyURL, timeout)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidProxyURL, redactString(err.Error(), cfg.BotToken, proxyURL))
		}
		httpClient = &http.Client{
			Transport: transport,
			Timeout:   timeout,
		}
	}

	return &HTTPClient{
		botToken:   strings.TrimSpace(cfg.BotToken),
		chatID:     strings.TrimSpace(cfg.ChatID),
		baseURL:    baseURL,
		proxyURL:   proxyURL,
		httpClient: httpClient,
	}, nil
}

// Configured reports whether a non-empty bot token is configured.
func (c *HTTPClient) Configured() bool {
	return c != nil && c.botToken != ""
}

// DefaultChatID returns the configured default chat_id.
func (c *HTTPClient) DefaultChatID() string {
	if c == nil {
		return ""
	}
	return c.chatID
}

type apiEnvelope struct {
	OK          bool            `json:"ok"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
}

type telegramMessagePayload struct {
	MessageID int64 `json:"message_id"`
}

func splitChatIDs(raw string) []string {
	parts := strings.Split(strings.ReplaceAll(raw, "，", ","), ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		id := strings.TrimSpace(p)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// SendMessage calls Telegram Bot API sendMessage.
// Comma-separated chat IDs are fanned out so multi-recipient defaults succeed cleanly.
func (c *HTTPClient) SendMessage(ctx context.Context, req SendMessageRequest) (*MessageResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	rawChatID := strings.TrimSpace(req.ChatID)
	if rawChatID == "" {
		rawChatID = c.chatID
	}
	targets := splitChatIDs(rawChatID)
	if len(targets) == 0 {
		return nil, ErrChatIDRequired
	}
	if strings.TrimSpace(req.Text) == "" {
		return nil, errors.New("telegram: message text is required")
	}

	var firstRes *MessageResult
	var lastErr error
	for _, chatID := range targets {
		body := map[string]any{
			"chat_id":                  chatID,
			"text":                     req.Text,
			"disable_web_page_preview": req.DisableWebPagePreview,
			"disable_notification":     req.DisableNotification,
		}
		if req.ParseMode != "" {
			body["parse_mode"] = req.ParseMode
		}
		if req.ReplyMarkup != nil {
			body["reply_markup"] = req.ReplyMarkup
		}
		if req.MessageThreadID > 0 {
			body["message_thread_id"] = req.MessageThreadID
		}

		env, err := c.postJSON(ctx, "sendMessage", body)
		if err != nil {
			lastErr = err
			continue
		}
		var msg telegramMessagePayload
		if len(env.Result) > 0 {
			_ = json.Unmarshal(env.Result, &msg)
		}
		if firstRes == nil {
			firstRes = &MessageResult{
				MessageID: msg.MessageID,
				ChatID:    chatID,
			}
		}
	}
	if firstRes != nil {
		return firstRes, nil
	}
	return nil, lastErr
}

// EditMessageText edits an existing message in place. When the new content is
// identical Telegram returns "message is not modified"; that is treated as a
// successful no-op so callers can edit cards without spamming new messages.
func (c *HTTPClient) EditMessageText(ctx context.Context, req EditMessageRequest) (*MessageResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	chatID := strings.TrimSpace(req.ChatID)
	if chatID == "" {
		chatID = c.chatID
	}
	if chatID == "" {
		return nil, ErrChatIDRequired
	}
	if req.MessageID <= 0 {
		return nil, errors.New("telegram: message_id is required")
	}
	if strings.TrimSpace(req.Text) == "" {
		return nil, errors.New("telegram: message text is required")
	}
	body := map[string]any{
		"chat_id":                  chatID,
		"message_id":               req.MessageID,
		"text":                     req.Text,
		"disable_web_page_preview": req.DisableWebPagePreview,
	}
	if req.ParseMode != "" {
		body["parse_mode"] = req.ParseMode
	}
	if req.ReplyMarkup != nil {
		body["reply_markup"] = req.ReplyMarkup
	}
	env, err := c.postJSON(ctx, "editMessageText", body)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "message is not modified") {
			return &MessageResult{MessageID: req.MessageID, ChatID: chatID}, nil
		}
		return nil, err
	}
	var msg telegramMessagePayload
	if len(env.Result) > 0 {
		_ = json.Unmarshal(env.Result, &msg)
	}
	if msg.MessageID == 0 {
		msg.MessageID = req.MessageID
	}
	return &MessageResult{MessageID: msg.MessageID, ChatID: chatID}, nil
}

// SendPhoto calls Telegram Bot API sendPhoto using JSON (for photo URL/file_id)
// or multipart/form-data (when PhotoBytes is supplied).
func (c *HTTPClient) SendPhoto(ctx context.Context, req SendPhotoRequest) (*MessageResult, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	rawChatID := strings.TrimSpace(req.ChatID)
	if rawChatID == "" {
		rawChatID = c.chatID
	}
	targets := splitChatIDs(rawChatID)
	if len(targets) == 0 {
		return nil, ErrChatIDRequired
	}
	if len(req.PhotoBytes) == 0 && strings.TrimSpace(req.Photo) == "" {
		return nil, errors.New("telegram: photo URL/file_id or photo bytes are required")
	}

	var firstRes *MessageResult
	var lastErr error
	for _, chatID := range targets {
		var env *apiEnvelope
		var err error
		if len(req.PhotoBytes) > 0 {
			env, err = c.postPhotoMultipart(ctx, chatID, req)
		} else {
			body := map[string]any{
				"chat_id":              chatID,
				"photo":                strings.TrimSpace(req.Photo),
				"disable_notification": req.DisableNotification,
			}
			if req.Caption != "" {
				body["caption"] = req.Caption
			}
			if req.ParseMode != "" {
				body["parse_mode"] = req.ParseMode
			}
			if req.ReplyMarkup != nil {
				body["reply_markup"] = req.ReplyMarkup
			}
			if req.HasSpoiler {
				body["has_spoiler"] = true
			}
			if req.MessageThreadID > 0 {
				body["message_thread_id"] = req.MessageThreadID
			}
			env, err = c.postJSON(ctx, "sendPhoto", body)
		}
		if err != nil {
			lastErr = err
			continue
		}

		var msg telegramMessagePayload
		if len(env.Result) > 0 {
			_ = json.Unmarshal(env.Result, &msg)
		}
		if firstRes == nil {
			firstRes = &MessageResult{
				MessageID: msg.MessageID,
				ChatID:    chatID,
			}
		}
	}
	if firstRes != nil {
		return firstRes, nil
	}
	return nil, lastErr
}

// DeleteMessage calls Telegram Bot API deleteMessage.
func (c *HTTPClient) DeleteMessage(ctx context.Context, chatID string, messageID int64) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	targetChat := strings.TrimSpace(chatID)
	if targetChat == "" {
		targetChat = c.chatID
	}
	if targetChat == "" {
		return ErrChatIDRequired
	}
	if messageID <= 0 {
		return errors.New("telegram: positive message_id is required")
	}

	_, err := c.postJSON(ctx, "deleteMessage", map[string]any{
		"chat_id":    targetChat,
		"message_id": messageID,
	})
	return err
}

// UnpinChatMessage calls Telegram Bot API unpinChatMessage for a specific message.
func (c *HTTPClient) UnpinChatMessage(ctx context.Context, chatID string, messageID int64) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	targetChat := strings.TrimSpace(chatID)
	if targetChat == "" {
		return ErrChatIDRequired
	}
	if messageID <= 0 {
		return errors.New("telegram: positive message_id is required")
	}

	_, err := c.postJSON(ctx, "unpinChatMessage", map[string]any{
		"chat_id":    targetChat,
		"message_id": messageID,
	})
	return err
}

// GetUpdates calls Telegram Bot API getUpdates for long polling updates.
func (c *HTTPClient) GetUpdates(ctx context.Context, offset int64, timeoutSec int, allowedUpdates []string) ([]Update, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	payload := map[string]any{}
	if offset > 0 {
		payload["offset"] = offset
	}
	if timeoutSec >= 0 {
		payload["timeout"] = timeoutSec
	}
	if len(allowedUpdates) > 0 {
		payload["allowed_updates"] = allowedUpdates
	}

	client := c.httpClient
	if timeoutSec > 0 && client != nil && client.Timeout > 0 {
		required := time.Duration(timeoutSec+15) * time.Second
		if client.Timeout < required {
			clientCopy := *client
			clientCopy.Timeout = required
			client = &clientCopy
		}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram getUpdates marshal: %w", err))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("getUpdates"), bytes.NewReader(raw))
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram getUpdates request: %w", err))
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	env, err := c.doAPIRequestWithClient(client, "getUpdates", req)
	if err != nil {
		return nil, err
	}

	var updates []Update
	if len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, &updates); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("telegram getUpdates decode result: %w", err))
		}
	}
	return updates, nil
}

// AnswerCallbackQuery acknowledges an inline-keyboard callback query.
func (c *HTTPClient) AnswerCallbackQuery(ctx context.Context, callbackID, text string, showAlert bool) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	callbackID = strings.TrimSpace(callbackID)
	if callbackID == "" {
		return errors.New("telegram: callback_query_id is required")
	}
	payload := map[string]any{"callback_query_id": callbackID}
	if strings.TrimSpace(text) != "" {
		payload["text"] = text
	}
	if showAlert {
		payload["show_alert"] = true
	}
	_, err := c.postJSON(ctx, "answerCallbackQuery", payload)
	return err
}

// GetMe returns the bot identity for the configured token.
func (c *HTTPClient) GetMe(ctx context.Context) (*BotUser, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	env, err := c.postJSON(ctx, "getMe", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out BotUser
	if len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, &out); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("telegram getMe decode: %w", err))
		}
	}
	return &out, nil
}

// SetMyCommands registers the bot command menu shown by Telegram clients.
func (c *HTTPClient) SetMyCommands(ctx context.Context, commands []BotCommand) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	if len(commands) > 100 {
		commands = commands[:100]
	}
	_, err := c.postJSON(ctx, "setMyCommands", map[string]any{"commands": commands})
	return err
}

// GetChat fetches basic chat metadata (used by the TG username sync tool).
func (c *HTTPClient) GetChat(ctx context.Context, chatID string) (*ChatInfo, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return nil, ErrChatIDRequired
	}
	env, err := c.postJSON(ctx, "getChat", map[string]any{"chat_id": chatID})
	if err != nil {
		return nil, err
	}
	var out ChatInfo
	if len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, &out); err != nil {
			return nil, c.sanitizeError(fmt.Errorf("telegram getChat decode: %w", err))
		}
	}
	return &out, nil
}

// GetChatMember returns the member status of userID in chatID (creator/administrator/member/restricted/left/kicked).
func (c *HTTPClient) GetChatMember(ctx context.Context, chatID, userID string) (string, error) {
	if !c.Configured() {
		return "", ErrNotConfigured
	}
	chatID = strings.TrimSpace(chatID)
	userID = strings.TrimSpace(userID)
	if chatID == "" || userID == "" {
		return "", errors.New("telegram: chat_id and user_id are required")
	}
	env, err := c.postJSON(ctx, "getChatMember", map[string]any{"chat_id": chatID, "user_id": userID})
	if err != nil {
		return "", err
	}
	var out ChatMember
	if len(env.Result) > 0 {
		if err := json.Unmarshal(env.Result, &out); err != nil {
			return "", c.sanitizeError(fmt.Errorf("telegram getChatMember decode: %w", err))
		}
	}
	return strings.TrimSpace(out.Status), nil
}

func (c *HTTPClient) endpoint(method string) string {
	return fmt.Sprintf("%s/bot%s/%s", c.baseURL, c.botToken, method)
}

func (c *HTTPClient) postJSON(ctx context.Context, method string, payload any) (*apiEnvelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram %s marshal: %w", method, err))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(method), bytes.NewReader(raw))
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram %s request: %w", method, err))
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	return c.doAPIRequest(method, req)
}

func (c *HTTPClient) postPhotoMultipart(ctx context.Context, chatID string, reqData SendPhotoRequest) (*apiEnvelope, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)

	_ = mw.WriteField("chat_id", chatID)
	if reqData.Caption != "" {
		_ = mw.WriteField("caption", reqData.Caption)
	}
	if reqData.ParseMode != "" {
		_ = mw.WriteField("parse_mode", reqData.ParseMode)
	}
	if reqData.ReplyMarkup != nil {
		if rmJSON, err := json.Marshal(reqData.ReplyMarkup); err == nil {
			_ = mw.WriteField("reply_markup", string(rmJSON))
		}
	}
	if reqData.HasSpoiler {
		_ = mw.WriteField("has_spoiler", "true")
	}
	if reqData.DisableNotification {
		_ = mw.WriteField("disable_notification", "true")
	}
	if reqData.MessageThreadID > 0 {
		_ = mw.WriteField("message_thread_id", strconv.FormatInt(reqData.MessageThreadID, 10))
	}

	filename := strings.TrimSpace(reqData.Filename)
	if filename == "" {
		filename = "photo.jpg"
	}
	part, err := mw.CreateFormFile("photo", filename)
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram sendPhoto create part: %w", err))
	}
	if _, err := part.Write(reqData.PhotoBytes); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram sendPhoto write bytes: %w", err))
	}
	if err := mw.Close(); err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram sendPhoto close multipart: %w", err))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("sendPhoto"), &buf)
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram sendPhoto request: %w", err))
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return c.doAPIRequest("sendPhoto", req)
}

func (c *HTTPClient) doAPIRequest(method string, req *http.Request) (*apiEnvelope, error) {
	return c.doAPIRequestWithClient(c.httpClient, method, req)
}

func (c *HTTPClient) doAPIRequestWithClient(httpClient *http.Client, method string, req *http.Request) (*apiEnvelope, error) {
	if httpClient == nil {
		httpClient = c.httpClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram %s http error: %w", method, err))
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, c.sanitizeError(fmt.Errorf("telegram %s read response: %w", method, err))
	}

	var env apiEnvelope
	if len(body) > 0 {
		_ = json.Unmarshal(body, &env)
	}

	desc := strings.TrimSpace(env.Description)
	if desc == "" {
		desc = strings.TrimSpace(string(body))
		if len(desc) > 256 {
			desc = desc[:256]
		}
	}

	if resp.StatusCode == http.StatusConflict || env.ErrorCode == 409 {
		if desc == "" {
			return nil, ErrUpdateConflict
		}
		return nil, fmt.Errorf("%w: %s", ErrUpdateConflict, redactString(desc, c.botToken, c.proxyURL))
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !env.OK {
		return nil, c.sanitizeError(fmt.Errorf("telegram %s failed: http=%d error_code=%d description=%s",
			method, resp.StatusCode, env.ErrorCode, desc))
	}
	return &env, nil
}

func (c *HTTPClient) sanitizeError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(redactString(err.Error(), c.botToken, c.proxyURL))
}

func redactString(s, botToken, proxyURL string) string {
	out := s
	if botToken != "" {
		out = strings.ReplaceAll(out, "bot"+botToken, "bot"+logx.RedactedValue)
		out = strings.ReplaceAll(out, botToken, logx.RedactedValue)
	}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				out = strings.ReplaceAll(out, pass, logx.RedactedValue)
			}
		}
	}
	out = reBotTokenSegment.ReplaceAllString(out, "bot"+logx.RedactedValue)
	return logx.RedactInlineSecrets(out)
}

// buildProxyTransport builds an *http.Transport supporting http://, https://, socks5://, and socks5h:// proxies
// using only the Go standard library (no external dependencies).
func buildProxyTransport(rawProxyURL string, timeout time.Duration) (*http.Transport, error) {
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if rawProxyURL == "" {
		tr.Proxy = http.ProxyFromEnvironment
		return tr, nil
	}

	u, err := url.Parse(rawProxyURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("malformed proxy URL")
	}

	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https":
		tr.Proxy = http.ProxyURL(u)
		return tr, nil
	case "socks5", "socks5h":
		tr.Proxy = nil
		tr.DialContext = newSOCKS5DialContext(u, dialer)
		return tr, nil
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q", u.Scheme)
	}
}

func newSOCKS5DialContext(proxyURL *url.URL, baseDialer *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	proxyAddr := proxyURL.Host
	var username, password string
	var hasAuth bool
	if proxyURL.User != nil {
		username = proxyURL.User.Username()
		password, _ = proxyURL.User.Password()
		hasAuth = true
	}

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" && network != "tcp4" && network != "tcp6" {
			return nil, fmt.Errorf("socks5: unsupported network %q", network)
		}
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("socks5: split host port: %w", err)
		}
		portNum, err := strconv.Atoi(portStr)
		if err != nil || portNum < 0 || portNum > 65535 {
			return nil, fmt.Errorf("socks5: invalid port %q", portStr)
		}

		conn, err := baseDialer.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, fmt.Errorf("socks5: dial proxy: %w", err)
		}
		if deadline, ok := ctx.Deadline(); ok {
			_ = conn.SetDeadline(deadline)
		}
		defer func() {
			if err != nil {
				_ = conn.Close()
			} else {
				_ = conn.SetDeadline(time.Time{})
			}
		}()

		// RFC 1928 method negotiation.
		methods := []byte{0x05, 0x01, 0x00}
		if hasAuth {
			methods = []byte{0x05, 0x02, 0x00, 0x02}
		}
		if _, err = conn.Write(methods); err != nil {
			return nil, fmt.Errorf("socks5: write greeting: %w", err)
		}
		var reply [2]byte
		if _, err = io.ReadFull(conn, reply[:]); err != nil {
			return nil, fmt.Errorf("socks5: read greeting reply: %w", err)
		}
		if reply[0] != 0x05 {
			err = fmt.Errorf("socks5: unexpected version %d", reply[0])
			return nil, err
		}

		switch reply[1] {
		case 0x00:
			// No authentication required.
		case 0x02:
			if !hasAuth || len(username) > 255 || len(password) > 255 {
				err = errors.New("socks5: username/password authentication required")
				return nil, err
			}
			authReq := make([]byte, 0, 3+len(username)+len(password))
			authReq = append(authReq, 0x01, byte(len(username)))
			authReq = append(authReq, username...)
			authReq = append(authReq, byte(len(password)))
			authReq = append(authReq, password...)
			if _, err = conn.Write(authReq); err != nil {
				return nil, fmt.Errorf("socks5: write auth: %w", err)
			}
			var authReply [2]byte
			if _, err = io.ReadFull(conn, authReply[:]); err != nil {
				return nil, fmt.Errorf("socks5: read auth reply: %w", err)
			}
			if authReply[1] != 0x00 {
				err = errors.New("socks5: authentication failed")
				return nil, err
			}
		default:
			err = fmt.Errorf("socks5: unsupported auth method 0x%02x", reply[1])
			return nil, err
		}

		// RFC 1928 CONNECT request.
		req := []byte{0x05, 0x01, 0x00}
		if ip := net.ParseIP(host); ip != nil {
			if ip4 := ip.To4(); ip4 != nil {
				req = append(req, 0x01)
				req = append(req, ip4...)
			} else {
				req = append(req, 0x04)
				req = append(req, ip.To16()...)
			}
		} else {
			if len(host) > 255 {
				err = errors.New("socks5: domain name too long")
				return nil, err
			}
			req = append(req, 0x03, byte(len(host)))
			req = append(req, host...)
		}
		var portBuf [2]byte
		binary.BigEndian.PutUint16(portBuf[:], uint16(portNum))
		req = append(req, portBuf[:]...)

		if _, err = conn.Write(req); err != nil {
			return nil, fmt.Errorf("socks5: write connect: %w", err)
		}

		var head [4]byte
		if _, err = io.ReadFull(conn, head[:]); err != nil {
			return nil, fmt.Errorf("socks5: read connect reply: %w", err)
		}
		if head[1] != 0x00 {
			err = fmt.Errorf("socks5: connect failed with status 0x%02x", head[1])
			return nil, err
		}
		var skipLen int
		switch head[3] {
		case 0x01:
			skipLen = 4 + 2
		case 0x04:
			skipLen = 16 + 2
		case 0x03:
			var domLen [1]byte
			if _, err = io.ReadFull(conn, domLen[:]); err != nil {
				return nil, fmt.Errorf("socks5: read bind domain len: %w", err)
			}
			skipLen = int(domLen[0]) + 2
		default:
			err = fmt.Errorf("socks5: unknown bind address type 0x%02x", head[3])
			return nil, err
		}
		if _, err = io.CopyN(io.Discard, conn, int64(skipLen)); err != nil {
			return nil, fmt.Errorf("socks5: read bind addr: %w", err)
		}
		return conn, nil
	}
}
