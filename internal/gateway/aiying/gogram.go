package aiying

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	tg "github.com/amarnathcjd/gogram/telegram"
	"mediahub-go/internal/domain/resources"
)

var botName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,31}$`)
var floodWait = regexp.MustCompile(`FLOOD_(?:PREMIUM_)?WAIT_?([0-9]+)`)
var migration = regexp.MustCompile(`(?:PHONE|NETWORK|USER)_MIGRATE_([1-5])`)

var (
	ErrPasswordRequired = errors.New("请输入 Telegram 两步验证密码")
	ErrLogin            = errors.New("Telegram 登录失败，请检查凭据、验证码和代理")
	ErrProxy            = errors.New("Telegram 代理须为 HTTP、SOCKS5 或 direct")
)

type LoginChallenge struct {
	Session      string
	CodeHash     string
	needPassword bool
}

func ValidateBot(name string) bool { return botName.MatchString(strings.TrimPrefix(name, "@")) }

func parseProxy(raw string) (*url.URL, error) {
	if raw == "" || raw == "direct" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "socks5" && u.Scheme != "socks5h") ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, ErrProxy
	}
	if u.Scheme == "socks5h" {
		u.Scheme = "socks5"
	}
	if u.Port() == "" {
		port := "1080"
		if u.Scheme == "http" {
			port = "80"
		}
		u.Host = net.JoinHostPort(u.Hostname(), port)
	}
	if u.Scheme == "http" && u.User == nil {
		u.User = url.UserPassword("", "")
	}
	return u, nil
}

func ValidateProxy(raw string) bool { _, err := parseProxy(raw); return err == nil }

type telegramClient struct {
	*tg.Client
	stopTunnel context.CancelFunc
}

func (c *telegramClient) Close() {
	c.stopTunnel()
	_ = c.Terminate()
}

func openClient(ctx context.Context, cfg Config, dc int) (*telegramClient, error) {
	proxy, err := parseProxy(cfg.Proxy)
	if err != nil {
		return nil, resources.Failed
	}
	if cfg.AppID <= 0 || cfg.AppHash == "" {
		return nil, resources.Unauthorized
	}
	if cfg.Session != "" {
		cfg.Session, err = ImportString(cfg.Session, cfg.AppID)
		if err != nil {
			return nil, resources.Unauthorized
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	timeout := 5 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
	}
	tunnel, stopTunnel, err := startTunnel(ctx, proxy)
	if err != nil {
		return nil, resources.Failed
	}
	raw, err := tg.NewClient(tg.ClientConfig{
		AppID: cfg.AppID, AppHash: cfg.AppHash, StringSession: cfg.Session, Proxy: tunnel, DataCenter: dc,
		MemorySession: true, NoPreconnect: true, DisableCache: true, NoUpdates: true,
		LogLevel: tg.LogDisable, Timeout: timeout, ReqTimeout: timeout,
	})
	if err != nil {
		stopTunnel()
		return nil, resources.Failed
	}
	client := &telegramClient{Client: raw, stopTunnel: stopTunnel}
	// The connection bootstrap in gogram is synchronous. Give ownership to
	// this goroutine until bootstrap completes, then hand it off or terminate.
	result := make(chan error)
	go func() {
		err := client.Connect()
		select {
		case result <- err:
		case <-ctx.Done():
			client.Close()
		}
	}()
	select {
	case <-ctx.Done():
		stopTunnel()
		return nil, ctx.Err()
	case err = <-result:
		if err != nil || ctx.Err() != nil {
			client.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, telegramError(err)
		}
		return client, nil
	}
}

func OpenGogram(ctx context.Context, cfg Config) (Conversation, error) {
	name := strings.TrimPrefix(cfg.Bot, "@")
	if name == "" {
		name = "ayclub_bot"
	}
	if !ValidateBot(name) {
		return nil, resources.Failed
	}
	client, err := openClient(ctx, cfg, 0)
	if err != nil {
		return nil, err
	}
	value, err := client.MakeRequestCtx(ctx, &tg.ContactsResolveUsernameParams{Username: name})
	if err != nil {
		client.Close()
		return nil, telegramError(err)
	}
	if resolved, ok := value.(*tg.ContactsResolvedPeer); ok {
		if peer, ok := resolved.Peer.(*tg.PeerUser); ok {
			for _, record := range resolved.Users {
				if user, ok := record.(*tg.UserObj); ok && user.Bot && user.ID == peer.UserID && user.AccessHash != 0 {
					return &gogramConversation{client: client, peer: &tg.InputPeerUser{UserID: user.ID, AccessHash: user.AccessHash}}, nil
				}
			}
		}
	}
	client.Close()
	return nil, resources.Failed
}

type gogramConversation struct {
	client *telegramClient
	peer   *tg.InputPeerUser
}

func (c *gogramConversation) Close() { c.client.Close() }

func (c *gogramConversation) Send(ctx context.Context, text string) (int32, error) {
	if unsafeSearch.MatchString(text) || strings.ContainsAny(text, "\r\n\x00") {
		return 0, resources.NoMatch
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return 0, resources.Failed
	}
	id := int64(binary.LittleEndian.Uint64(random[:]))
	value, err := c.client.MakeRequestCtx(ctx, &tg.MessagesSendMessageParams{
		Peer: c.peer, Message: text, RandomID: id, NoWebpage: true,
	})
	if err != nil {
		return 0, telegramError(err)
	}
	var updates []tg.Update
	switch message := value.(type) {
	case *tg.UpdateShortSentMessage:
		return message.ID, nil
	case *tg.UpdatesObj:
		updates = message.Updates
	case *tg.UpdatesCombined:
		updates = message.Updates
	case *tg.UpdateShort:
		updates = []tg.Update{message.Update}
	}
	for _, update := range updates {
		if sent, ok := update.(*tg.UpdateMessageID); ok && sent.RandomID == id {
			return sent.ID, nil
		}
		if sent, ok := update.(*tg.UpdateNewMessage); ok {
			if m, ok := sent.Message.(*tg.MessageObj); ok && m.Out && m.Message == text {
				return m.ID, nil
			}
		}
	}
	return 0, resources.Failed
}

func (c *gogramConversation) Next(ctx context.Context, sent int32, previous *Message) (Message, error) {
	ticker := time.NewTicker(800 * time.Millisecond)
	defer ticker.Stop()
	for {
		value, err := c.client.MakeRequestCtx(ctx, &tg.MessagesGetHistoryParams{Peer: c.peer, MinID: sent, Limit: 12})
		if err != nil {
			return Message{}, telegramError(err)
		}
		var rows []tg.Message
		switch history := value.(type) {
		case *tg.MessagesMessagesObj:
			rows = history.Messages
		case *tg.MessagesMessagesSlice:
			rows = history.Messages
		}
		for _, r := range rows {
			m, ok := r.(*tg.MessageObj)
			if !ok || m.Out || m.ID <= sent || m.FwdFrom != nil {
				continue
			}
			peer, ok := m.PeerID.(*tg.PeerUser)
			if !ok || peer.UserID != c.peer.UserID {
				continue
			}
			if from, ok := m.FromID.(*tg.PeerUser); ok && from.UserID != c.peer.UserID {
				continue
			}
			if reply, ok := m.ReplyTo.(*tg.MessageReplyHeaderObj); ok && reply.ReplyToMsgID != 0 && reply.ReplyToMsgID != sent &&
				(previous == nil || reply.ReplyToMsgID != previous.ID) {
				continue
			}
			snapshot := snapshotMessage(m)
			if previous != nil {
				if m.ID < previous.ID || reflect.DeepEqual(snapshot, *previous) {
					continue
				}
				if pageNumber.MatchString(snapshot.Text) && firstMatch(pageNumber, snapshot.Text) == firstMatch(pageNumber, previous.Text) {
					continue
				}
			}
			if pageNumber.MatchString(snapshot.Text) || shareLink.MatchString(snapshot.Text) || ed2kLink.MatchString(snapshot.Text) ||
				noResults.MatchString(snapshot.Text) || quotaNotice.MatchString(strings.TrimSpace(snapshot.Text)) ||
				rateNotice.MatchString(strings.TrimSpace(snapshot.Text)) || len(snapshot.Entities) > 0 || len(snapshot.Buttons) > 0 {
				return snapshot, nil
			}
		}
		select {
		case <-ctx.Done():
			return Message{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *gogramConversation) Click(ctx context.Context, m Message, b Button) error {
	if !pageData.MatchString(b.Data) {
		return resources.Failed
	}
	_, err := c.client.MakeRequestCtx(ctx, &tg.MessagesGetBotCallbackAnswerParams{Peer: c.peer, MsgID: m.ID, Data: []byte(b.Data)})
	if err != nil && !strings.Contains(err.Error(), "BOT_RESPONSE_TIMEOUT") {
		return telegramError(err)
	}
	return nil
}

func snapshotMessage(m *tg.MessageObj) Message {
	out := Message{ID: m.ID, Text: m.Message}
	units := utf16.Encode([]rune(m.Message))
	for _, entity := range m.Entities {
		if e, ok := entity.(*tg.MessageEntityTextURL); ok && e.Offset >= 0 && e.Length > 0 && int64(e.Offset)+int64(e.Length) <= int64(len(units)) {
			if shareLink.MatchString(e.URL) || ed2kLink.MatchString(e.URL) {
				out.Entities = append(out.Entities, Entity{Label: string(utf16.Decode(units[e.Offset : e.Offset+e.Length])), URL: e.URL})
			}
		}
	}
	if markup, ok := m.ReplyMarkup.(*tg.ReplyInlineMarkup); ok {
		for _, row := range markup.Rows {
			for _, button := range row.Buttons {
				switch b := button.(type) {
				case *tg.KeyboardButtonCallback:
					if !b.RequiresPassword {
						out.Buttons = append(out.Buttons, Button{Text: b.Text, Data: string(b.Data)})
					}
				case *tg.KeyboardButtonURL:
					out.Buttons = append(out.Buttons, Button{Text: b.Text})
				}
			}
		}
	}
	return out
}

func telegramError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if strings.Contains(err.Error(), "AUTH_KEY_UNREGISTERED") || strings.Contains(err.Error(), "SESSION_REVOKED") ||
		strings.Contains(err.Error(), "SESSION_EXPIRED") {
		return resources.Unauthorized
	}
	if seconds, _ := strconv.Atoi(firstMatch(floodWait, err.Error())); seconds > 0 {
		return FloodWait(time.Duration(min(seconds, 86400*30)) * time.Second)
	}
	return resources.Failed
}

func SendCode(ctx context.Context, cfg Config, phone string) (LoginChallenge, error) {
	cfg.Session = ""
	dc := 0
	for attempt := 0; attempt < 2; attempt++ {
		client, err := openClient(ctx, cfg, dc)
		if err != nil {
			return LoginChallenge{}, ErrLogin
		}
		value, err := client.MakeRequestCtx(ctx, &tg.AuthSendCodeParams{
			PhoneNumber: phone, APIID: cfg.AppID, APIHash: cfg.AppHash, Settings: &tg.CodeSettings{AllowAppHash: true},
		})
		var challenge LoginChallenge
		if code, ok := value.(*tg.AuthSentCodeObj); ok && code.PhoneCodeHash != "" {
			challenge = LoginChallenge{Session: client.ExportSession(), CodeHash: code.PhoneCodeHash}
		}
		client.Close()
		if challenge.CodeHash != "" {
			return challenge, nil
		}
		if err == nil {
			break
		}
		dc, _ = strconv.Atoi(firstMatch(migration, err.Error()))
		if dc == 0 {
			break
		}
	}
	return LoginChallenge{}, ErrLogin
}

func VerifyCode(ctx context.Context, cfg Config, phone, code, password string, challenge *LoginChallenge) (string, error) {
	cfg.Session = challenge.Session
	client, err := openClient(ctx, cfg, 0)
	if err != nil {
		return "", ErrLogin
	}
	defer client.Close()
	var value any
	if !challenge.needPassword {
		value, err = client.MakeRequestCtx(ctx, &tg.AuthSignInParams{PhoneNumber: phone, PhoneCode: code, PhoneCodeHash: challenge.CodeHash})
		challenge.needPassword = err != nil && strings.Contains(err.Error(), "SESSION_PASSWORD_NEEDED")
	}
	if challenge.needPassword {
		if password == "" {
			return "", ErrPasswordRequired
		}
		raw, e := client.MakeRequestCtx(ctx, &tg.AccountGetPasswordParams{})
		params, ok := raw.(*tg.AccountPassword)
		if e != nil || !ok {
			return "", ErrLogin
		}
		proof, e := tg.GetInputCheckPassword(password, params)
		if e != nil {
			return "", ErrLogin
		}
		value, err = client.MakeRequestCtx(ctx, &tg.AuthCheckPasswordParams{Password: proof})
	}
	if auth, ok := value.(*tg.AuthAuthorizationObj); err == nil && ok {
		if account, ok := auth.User.(*tg.UserObj); ok && !account.Bot {
			return ImportString(client.ExportSession(), cfg.AppID)
		}
	}
	return "", ErrLogin
}
