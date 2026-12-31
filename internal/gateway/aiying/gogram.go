package aiying

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	gogram "github.com/amarnathcjd/gogram"
	tg "github.com/amarnathcjd/gogram/telegram"
	"mediahub-go/internal/domain/resources"
	"mediahub-go/internal/platform/logx"
)

var botName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,31}$`)
var floodWaitLegacy = regexp.MustCompile(`FLOOD_(?:PREMIUM_)?WAIT_?([0-9]+)\b`)
var floodWaitExpanded = regexp.MustCompile(`FLOOD_(?:PREMIUM_)?WAIT_X[^\n]*?[^0-9-]([0-9]+)\s*seconds\b`)
var migrationLegacy = regexp.MustCompile(`(?:PHONE|NETWORK|USER)_MIGRATE_([1-5])\b`)
var migrationExpanded = regexp.MustCompile(`(?:PHONE|NETWORK|USER)_MIGRATE_X[^\n]*?\bDC\s*([1-5])\b`)
var loadingNotice = regexp.MustCompile(`正在搜索|搜索中|查询中|检索中|请稍候|请稍等|加载中|处理中`)
var safeRPCToken = regexp.MustCompile(`^[A-Z0-9_]{1,64}$`)

const stableUnmatchedPolls = 5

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
	tunnel      *tunnelState
	connectDone chan struct{}
	closeOnce   sync.Once
}

func (c *telegramClient) Close() {
	c.closeOnce.Do(func() {
		// Prevent the SDK reader from reconnecting while startup unwinds.
		c.SetTerminated(true)
		closeClient := func() {
			_ = c.Terminate()
			c.tunnel.stop()
		}
		if c.connectDone == nil {
			closeClient()
			return
		}
		select {
		case <-c.connectDone:
			closeClient()
		default:
			// Stop the local tunnel immediately so an in-flight Connect()
			// unblocks rather than waiting for the full dial/RPC timeout,
			// then Terminate once Connect finishes to avoid racing m.transport.
			c.tunnel.stop()
			go func() { <-c.connectDone; _ = c.Terminate() }()
		}
	})
}

func connectTimeout(ctx context.Context) (time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	timeout := 15 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline))
		if timeout < 200*time.Millisecond {
			return 0, context.DeadlineExceeded
		}
	}
	return timeout, nil
}

func openClient(ctx context.Context, cfg Config, dc int) (*telegramClient, error) {
	proxy, err := parseProxy(cfg.Proxy)
	if err != nil {
		logGogramError(ctx, cfg.Logger, "open_client", err, resources.Failed)
		return nil, resources.Failed
	}
	if cfg.AppID <= 0 || cfg.AppHash == "" {
		logGogramError(ctx, cfg.Logger, "open_client", resources.Unauthorized, resources.Unauthorized)
		return nil, resources.Unauthorized
	}
	if cfg.Session != "" {
		cfg.Session, err = ImportString(cfg.Session, cfg.AppID)
		if err != nil {
			logGogramError(ctx, cfg.Logger, "open_client", err, resources.Unauthorized)
			return nil, resources.Unauthorized
		}
	}
	timeout, err := connectTimeout(ctx)
	if err != nil {
		logGogramError(ctx, cfg.Logger, "open_client", err, err)
		return nil, err
	}
	tunnel, err := startTunnelWithLogger(context.WithoutCancel(ctx), proxy, cfg.Logger)
	if err != nil {
		logGogramError(ctx, cfg.Logger, "open_client", err, resources.Failed)
		return nil, resources.Failed
	}
	raw, err := tg.NewClient(tg.ClientConfig{
		AppID: cfg.AppID, AppHash: cfg.AppHash, StringSession: cfg.Session, Proxy: tunnel.url, DataCenter: dc,
		MemorySession: true, NoPreconnect: true, DisableCache: true, NoUpdates: true, TransportMode: "abridged",
		LogLevel: tg.LogDisable, Timeout: timeout, ReqTimeout: timeout,
	})
	if err != nil {
		logGogramError(ctx, cfg.Logger, "open_client", err, resources.Failed)
		tunnel.stop()
		return nil, resources.Failed
	}
	preventReconnect := func() { raw.SetTerminated(true) }
	tunnel.preventReconnect.Store(&preventReconnect)
	client := &telegramClient{Client: raw, tunnel: tunnel, connectDone: make(chan struct{})}
	result := make(chan error, 1)
	go func() {
		err := client.Connect()
		close(client.connectDone)
		result <- err
	}()
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case <-tunnel.failure.Done():
		err = context.Cause(tunnel.failure)
	case err = <-result:
		if err == nil {
			err = ctx.Err()
		}
	}
	rawErr := err
	if err = client.requestError(rawErr); err != nil {
		logGogramError(ctx, cfg.Logger, "open_client", rawErr, err)
		client.Close()
		return nil, err
	}
	return client, nil
}

func (c *telegramClient) requestContext(ctx context.Context) (context.Context, context.CancelFunc) {
	request, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.tunnel.failure, cancel)
	return request, func() { stop(); cancel() }
}

func (c *telegramClient) requestError(err error) error {
	if c.tunnel.authInvalid.Load() {
		return resources.Unauthorized
	}
	if failure := context.Cause(c.tunnel.failure); failure != nil && errors.Is(failure, resources.Failed) {
		return failure
	}
	mapped := telegramError(err)
	if errors.Is(mapped, resources.Unauthorized) {
		c.tunnel.report(mapped)
	}
	return mapped
}

// GogramConnections owns one long-lived search connection. Engine serializes
// conversations, and the owner closes the connection on configuration changes.
type GogramConnections struct {
	mu       sync.Mutex
	current  *gogramConversation
	key      gogramConfig
	rejected bool
	connect  func(context.Context, Config) (*gogramConversation, error)
}

type gogramConfig struct {
	appID                     int32
	hash, session, proxy, bot string
}

func (p *GogramConnections) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.disconnect()
	p.key = gogramConfig{}
	p.rejected = false
}

func (p *GogramConnections) disconnect() {
	if p.current != nil {
		p.current.client.Close()
		p.current = nil
	}
}

func (p *GogramConnections) Open(ctx context.Context, cfg Config) (Conversation, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := gogramConfig{cfg.AppID, cfg.AppHash, cfg.Session, cfg.Proxy, cfg.Bot}
	if p.key != key {
		p.disconnect()
		p.key, p.rejected = key, false
	}
	if p.current != nil {
		err := p.current.client.requestError(nil)
		if err == nil && p.current.client.IsConnected() {
			if cfg.Logger != nil {
				p.current.logger = cfg.Logger
			}
			return p.current, nil
		}
		p.rejected = errors.Is(err, resources.Unauthorized)
		p.disconnect()
	}
	if p.rejected {
		return nil, resources.Unauthorized
	}
	connect := p.connect
	if connect == nil {
		connect = openGogram
	}
	conv, err := connect(ctx, cfg)
	if err != nil {
		p.rejected = errors.Is(err, resources.Unauthorized)
		return nil, err
	}
	p.current = conv
	conv.onClose = p.release
	return conv, nil
}

func (p *GogramConnections) release(conv *gogramConversation) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.current != conv || conv == nil || conv.client == nil {
		return
	}
	err := conv.client.requestError(nil)
	if err == nil && conv.client.IsConnected() {
		return
	}
	p.rejected = errors.Is(err, resources.Unauthorized)
	p.disconnect()
}

func openGogram(ctx context.Context, cfg Config) (*gogramConversation, error) {
	name := strings.TrimPrefix(cfg.Bot, "@")
	if name == "" {
		name = "ayclub_bot"
	}
	if !ValidateBot(name) {
		logGogramError(ctx, cfg.Logger, "resolve_username", resources.Failed, resources.Failed)
		return nil, resources.Failed
	}
	client, err := openClient(ctx, cfg, 0)
	if err != nil {
		return nil, err
	}
	request, cancel := client.requestContext(ctx)
	defer cancel()
	value, rawErr := client.MakeRequestCtx(request, &tg.ContactsResolveUsernameParams{Username: name})
	if err = client.requestError(rawErr); err != nil {
		logGogramError(request, cfg.Logger, "resolve_username", rawErr, err)
		client.Close()
		return nil, err
	}
	if resolved, ok := value.(*tg.ContactsResolvedPeer); ok {
		if peer, ok := resolved.Peer.(*tg.PeerUser); ok {
			for _, record := range resolved.Users {
				if user, ok := record.(*tg.UserObj); ok && user.Bot && user.ID == peer.UserID && user.AccessHash != 0 {
					return &gogramConversation{
						client:  client,
						peer:    &tg.InputPeerUser{UserID: user.ID, AccessHash: user.AccessHash},
						logger:  cfg.Logger,
						secrets: []string{cfg.AppHash, cfg.Session, cfg.Proxy},
					}, nil
				}
			}
		}
	}
	logGogramError(request, cfg.Logger, "resolve_username", resources.Failed, resources.Failed)
	client.Close()
	return nil, resources.Failed
}

type gogramConversation struct {
	client  *telegramClient
	peer    *tg.InputPeerUser
	onClose func(*gogramConversation)
	logger  *logx.Logger
	secrets []string
}

func classifyTelegramError(err error) (errClass string, rpcCode int64, rpcMessage string) {
	if err == nil {
		return "", 0, ""
	}
	var rpcErr *gogram.ErrResponseCode
	if errors.As(err, &rpcErr) && rpcErr != nil {
		msg := strings.TrimSpace(rpcErr.Message)
		if !safeRPCToken.MatchString(msg) {
			msg = logx.UpstreamExcerpt(msg, 64)
		}
		return "rpc_error", rpcErr.Code, msg
	}
	var code resources.Code
	if errors.As(err, &code) {
		return string(code), 0, ""
	}
	var flood FloodWait
	if errors.As(err, &flood) {
		return "flood_wait", 420, "FLOOD_WAIT"
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded", 0, ""
	case errors.Is(err, context.Canceled):
		return "canceled", 0, ""
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "eof", 0, ""
	case errors.Is(err, net.ErrClosed):
		return "net_closed", 0, ""
	case errors.Is(err, ErrProxy):
		return "invalid_proxy", 0, ""
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		if netErr.Timeout() {
			return "net_timeout", 0, ""
		}
		return "net_error", 0, ""
	}
	return fmt.Sprintf("%T", err), 0, ""
}

func logGogramError(ctx context.Context, logger *logx.Logger, stage string, rawErr, mappedErr error) {
	if logger == nil {
		return
	}
	errClass, rpcCode, rpcMessage := classifyTelegramError(rawErr)
	args := []any{
		"stage", stage,
		"reason", resources.Reason(mappedErr),
		"err_class", errClass,
	}
	if rpcCode != 0 {
		args = append(args, "rpc_code", rpcCode)
	}
	if rpcMessage != "" {
		args = append(args, "rpc_message", rpcMessage)
	}
	logger.WarnContext(ctx, "Aiying Telegram operation failed", args...)
}

func isTransportFailure(rawErr, mappedErr error, allowTimeoutDiscard bool) bool {
	if mappedErr == nil || errors.Is(mappedErr, resources.Unauthorized) {
		return false
	}
	var flood FloodWait
	if errors.As(mappedErr, &flood) {
		return false
	}
	if !allowTimeoutDiscard && (errors.Is(rawErr, context.DeadlineExceeded) || errors.Is(rawErr, context.Canceled)) {
		return false
	}
	var rpcErr *gogram.ErrResponseCode
	if errors.As(rawErr, &rpcErr) && rpcErr != nil {
		return false
	}
	return true
}

// The connection belongs to GogramConnections; returning a healthy conversation
// keeps its shared MTProto session alive, while a failed or unauthorized
// session is closed immediately.
func (c *gogramConversation) Close() {
	if c.onClose != nil {
		c.onClose(c)
	}
}

func (c *gogramConversation) Send(ctx context.Context, text string) (int32, error) {
	if unsafeSearch.MatchString(text) || strings.ContainsAny(text, "\r\n\x00") {
		return 0, resources.NoMatch
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return 0, resources.Failed
	}
	id := int64(binary.LittleEndian.Uint64(random[:]))
	request, cancel := c.client.requestContext(ctx)
	defer cancel()
	value, rawErr := c.client.MakeRequestCtx(request, &tg.MessagesSendMessageParams{
		Peer: c.peer, Message: text, RandomID: id, NoWebpage: true,
	})
	if err := c.client.requestError(rawErr); err != nil {
		logGogramError(request, c.logger, "send", rawErr, err)
		if isTransportFailure(rawErr, err, true) {
			c.client.tunnel.report(resources.Failed)
		}
		return 0, err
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
	logGogramError(request, c.logger, "send", resources.Failed, resources.Failed)
	return 0, resources.Failed
}

type historySummary struct {
	rowsTotal      int
	skippedOut     int
	skippedID      int
	skippedFwd     int
	skippedPeer    int
	skippedReply   int
	unmatchedCount int
	newestMsgID    int32
	newestText     string
	newestButtons  int
	buttonLabels   []string
}

func summarizeHistory(rows []tg.Message, peerID int64, sent int32, previous *Message, secrets ...string) historySummary {
	summary := historySummary{rowsTotal: len(rows)}
	for _, row := range rows {
		m, ok := row.(*tg.MessageObj)
		if !ok {
			continue
		}
		if m.Out {
			summary.skippedOut++
			continue
		}
		if m.ID <= sent {
			summary.skippedID++
			continue
		}
		if m.FwdFrom != nil {
			summary.skippedFwd++
			continue
		}
		if !isDMFromPeer(m, peerID) {
			summary.skippedPeer++
			continue
		}
		if reply, ok := m.ReplyTo.(*tg.MessageReplyHeaderObj); ok && reply.ReplyToMsgID != 0 && reply.ReplyToMsgID != sent &&
			(previous == nil || reply.ReplyToMsgID != previous.ID) {
			summary.skippedReply++
			continue
		}
		summary.unmatchedCount++
		if m.ID > summary.newestMsgID {
			snap := snapshotMessage(m)
			summary.newestMsgID = m.ID
			summary.newestText = snap.Text
			summary.newestButtons = len(snap.Buttons)
			labels := make([]string, 0, min(len(snap.Buttons), 8))
			for i, b := range snap.Buttons {
				if i >= 8 {
					break
				}
				labels = append(labels, logx.UpstreamExcerpt(b.Text, 32, secrets...))
			}
			summary.buttonLabels = labels
		}
	}
	return summary
}

func (c *gogramConversation) logTimeout(ctx context.Context, summary historySummary) {
	if c.logger == nil {
		return
	}
	c.logger.WarnContext(ctx, "Aiying bot reply timed out",
		"stage", "next_timeout",
		"rows_total", summary.rowsTotal,
		"skipped_out", summary.skippedOut,
		"skipped_id", summary.skippedID,
		"skipped_fwd", summary.skippedFwd,
		"skipped_peer", summary.skippedPeer,
		"skipped_reply", summary.skippedReply,
		"unmatched_count", summary.unmatchedCount,
		"newest_msg_id", summary.newestMsgID,
		"newest_buttons", summary.newestButtons,
		"button_labels", summary.buttonLabels,
		"excerpt", logx.UpstreamExcerpt(summary.newestText, 160, c.secrets...),
	)
}

func pollConversationReply(
	ctx context.Context,
	interval time.Duration,
	peerID int64,
	sent int32,
	previous *Message,
	fetch func(context.Context) ([]tg.Message, error),
	mapCancel func(error) error,
	onTimeout func(context.Context, historySummary),
	secrets ...string,
) (Message, error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var (
		lastRows    []tg.Message
		stableID    int32
		stableText  string
		stablePolls int
	)
	for {
		rows, err := fetch(ctx)
		if err != nil {
			if onTimeout != nil && ctx.Err() != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
				onTimeout(ctx, summarizeHistory(lastRows, peerID, sent, previous, secrets...))
			}
			return Message{}, err
		}
		lastRows = rows
		if snapshot, ok := findReply(rows, peerID, sent, previous); ok {
			return snapshot, nil
		}
		if previous == nil {
			if candidate, ok := findUnmatchedReply(rows, peerID, sent, previous); ok {
				if candidate.ID == stableID && candidate.Text == stableText {
					stablePolls++
				} else {
					stableID = candidate.ID
					stableText = candidate.Text
					stablePolls = 1
				}
				if stablePolls >= stableUnmatchedPolls {
					return candidate, nil
				}
			} else {
				stableID = 0
				stableText = ""
				stablePolls = 0
			}
		}
		select {
		case <-ctx.Done():
			if onTimeout != nil {
				onTimeout(ctx, summarizeHistory(lastRows, peerID, sent, previous, secrets...))
			}
			if mapCancel != nil {
				return Message{}, mapCancel(ctx.Err())
			}
			return Message{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *gogramConversation) Next(ctx context.Context, sent int32, previous *Message) (Message, error) {
	request, cancel := c.client.requestContext(ctx)
	defer cancel()
	return pollConversationReply(
		request,
		800*time.Millisecond,
		c.peer.UserID,
		sent,
		previous,
		func(callCtx context.Context) ([]tg.Message, error) {
			value, rawErr := c.client.MakeRequestCtx(callCtx, &tg.MessagesGetHistoryParams{Peer: c.peer, MinID: sent, Limit: 12})
			if err := c.client.requestError(rawErr); err != nil {
				logGogramError(callCtx, c.logger, "next", rawErr, err)
				if isTransportFailure(rawErr, err, false) {
					c.client.tunnel.report(resources.Failed)
				}
				return nil, err
			}
			var rows []tg.Message
			switch history := value.(type) {
			case *tg.MessagesMessagesObj:
				rows = history.Messages
			case *tg.MessagesMessagesSlice:
				rows = history.Messages
			}
			return rows, nil
		},
		func(err error) error {
			return c.client.requestError(err)
		},
		c.logTimeout,
		c.secrets...,
	)
}

func isDMFromPeer(m *tg.MessageObj, peerID int64) bool {
	peer, ok := m.PeerID.(*tg.PeerUser)
	if !ok {
		return false
	}
	if peer.UserID == peerID {
		if m.FromID == nil {
			return true
		}
		from, ok := m.FromID.(*tg.PeerUser)
		return ok && from.UserID == peerID
	}
	from, ok := m.FromID.(*tg.PeerUser)
	return ok && from.UserID == peerID
}

func findUnmatchedReply(rows []tg.Message, peerID int64, sent int32, previous *Message) (Message, bool) {
	var newest *tg.MessageObj
	for _, row := range rows {
		m, ok := row.(*tg.MessageObj)
		if !ok || m.Out || m.ID <= sent || m.FwdFrom != nil || !isDMFromPeer(m, peerID) {
			continue
		}
		if reply, ok := m.ReplyTo.(*tg.MessageReplyHeaderObj); ok && reply.ReplyToMsgID != 0 && reply.ReplyToMsgID != sent &&
			(previous == nil || reply.ReplyToMsgID != previous.ID) {
			continue
		}
		if previous != nil && m.ID < previous.ID {
			continue
		}
		if newest == nil || m.ID > newest.ID {
			newest = m
		}
	}
	if newest == nil {
		return Message{}, false
	}
	snapshot := snapshotMessage(newest)
	if previous != nil && newest.ID == previous.ID && snapshot.Text == previous.Text {
		return Message{}, false
	}
	if loadingNotice.MatchString(snapshot.Text) {
		return Message{}, false
	}
	return snapshot, true
}

func findReply(rows []tg.Message, peerID int64, sent int32, previous *Message) (Message, bool) {
	ordered := make([]*tg.MessageObj, 0, len(rows))
	for _, row := range rows {
		if m, ok := row.(*tg.MessageObj); ok {
			ordered = append(ordered, m)
		}
	}
	slices.SortStableFunc(ordered, func(a, b *tg.MessageObj) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	for _, r := range ordered {
		m := r
		if m.Out || m.ID <= sent || m.FwdFrom != nil {
			continue
		}
		if !isDMFromPeer(m, peerID) {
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
			noResults.MatchString(snapshot.Text) || quotaNoticeReason(strings.TrimSpace(snapshot.Text)) != "" ||
			isRateNotice(strings.TrimSpace(snapshot.Text)) || len(snapshot.Entities) > 0 || slices.ContainsFunc(snapshot.Buttons, func(b Button) bool { return pageData.MatchString(b.Data) }) {
			return snapshot, true
		}
	}
	return Message{}, false
}

func (c *gogramConversation) Click(ctx context.Context, m Message, b Button) error {
	if !pageData.MatchString(b.Data) {
		return resources.Failed
	}
	request, cancel := c.client.requestContext(ctx)
	defer cancel()
	_, rawErr := c.client.MakeRequestCtx(request, &tg.MessagesGetBotCallbackAnswerParams{Peer: c.peer, MsgID: m.ID, Data: []byte(b.Data)})
	if rawErr != nil && strings.Contains(rawErr.Error(), "BOT_RESPONSE_TIMEOUT") {
		rawErr = nil
	}
	if err := c.client.requestError(rawErr); err != nil {
		logGogramError(request, c.logger, "click", rawErr, err)
		return err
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
					rawURL := strings.TrimSpace(b.URL)
					if shareLink.MatchString(rawURL) || ed2kLink.MatchString(rawURL) {
						out.Entities = append(out.Entities, Entity{Label: strings.TrimSpace(b.Text), URL: rawURL})
					}
				}
			}
		}
	}
	return out
}

func additionalInfoInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		if n < int64(math.MinInt) || n > int64(math.MaxInt) {
			return 0, false
		}
		return int(n), true
	case uint:
		if uint64(n) > uint64(math.MaxInt) {
			return 0, false
		}
		return int(n), true
	case uint8:
		return int(n), true
	case uint16:
		return int(n), true
	case uint32:
		if uint64(n) > uint64(math.MaxInt) {
			return 0, false
		}
		return int(n), true
	case uint64:
		if n > uint64(math.MaxInt) {
			return 0, false
		}
		return int(n), true
	default:
		return 0, false
	}
}

func migrationDC(err error) int {
	if err == nil {
		return 0
	}
	var rpcErr *gogram.ErrResponseCode
	if errors.As(err, &rpcErr) && rpcErr != nil {
		switch rpcErr.Message {
		case "PHONE_MIGRATE_X", "NETWORK_MIGRATE_X", "USER_MIGRATE_X":
			if dc, ok := additionalInfoInt(rpcErr.AdditionalInfo); ok {
				if dc >= 1 && dc <= 5 {
					return dc
				}
				return 0
			}
		}
	}
	msg := err.Error()
	if raw := firstMatch(migrationLegacy, msg); raw != "" {
		if dc, convErr := strconv.Atoi(raw); convErr == nil && dc >= 1 && dc <= 5 {
			return dc
		}
	}
	if raw := firstMatch(migrationExpanded, msg); raw != "" {
		if dc, convErr := strconv.Atoi(raw); convErr == nil && dc >= 1 && dc <= 5 {
			return dc
		}
	}
	return 0
}

func floodWaitSeconds(err error) int {
	if err == nil {
		return 0
	}
	var rpcErr *gogram.ErrResponseCode
	if errors.As(err, &rpcErr) && rpcErr != nil {
		switch rpcErr.Message {
		case "FLOOD_WAIT_X", "FLOOD_PREMIUM_WAIT_X":
			if seconds, ok := additionalInfoInt(rpcErr.AdditionalInfo); ok {
				if seconds > 0 {
					return seconds
				}
				return 0
			}
		}
	}
	msg := err.Error()
	if raw := firstMatch(floodWaitLegacy, msg); raw != "" {
		if seconds, convErr := strconv.Atoi(raw); convErr == nil && seconds > 0 {
			return seconds
		}
	}
	if raw := firstMatch(floodWaitExpanded, msg); raw != "" {
		if seconds, convErr := strconv.Atoi(raw); convErr == nil && seconds > 0 {
			return seconds
		}
	}
	return 0
}

func telegramError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if strings.Contains(err.Error(), "AUTH_KEY_INVALID") || strings.Contains(err.Error(), "AUTH_KEY_UNREGISTERED") || strings.Contains(err.Error(), "SESSION_REVOKED") ||
		strings.Contains(err.Error(), "SESSION_EXPIRED") {
		return resources.Unauthorized
	}
	if seconds := floodWaitSeconds(err); seconds > 0 {
		return FloodWait(time.Duration(min(seconds, 86400*30)) * time.Second)
	}
	return resources.Failed
}

func SendCode(ctx context.Context, cfg Config, phone string) (LoginChallenge, error) {
	cfg.Session = ""
	dc := 0
	seen := map[int]bool{}
	for attempt := 0; attempt < 3; attempt++ {
		currentDC := dc
		if currentDC == 0 {
			currentDC = tg.DefaultDataCenter
		}
		seen[currentDC] = true
		client, err := openClient(ctx, cfg, dc)
		if err != nil {
			return LoginChallenge{}, ErrLogin
		}
		request, cancel := client.requestContext(ctx)
		value, err := client.MakeRequestCtx(request, &tg.AuthSendCodeParams{
			PhoneNumber: phone, APIID: cfg.AppID, APIHash: cfg.AppHash, Settings: &tg.CodeSettings{AllowAppHash: true},
		})
		cancel()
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
		nextDC := migrationDC(err)
		if nextDC == 0 || seen[nextDC] {
			break
		}
		dc = nextDC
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
	request, cancel := client.requestContext(ctx)
	defer cancel()
	var value any
	if !challenge.needPassword {
		value, err = client.MakeRequestCtx(request, &tg.AuthSignInParams{PhoneNumber: phone, PhoneCode: code, PhoneCodeHash: challenge.CodeHash})
		challenge.needPassword = err != nil && strings.Contains(err.Error(), "SESSION_PASSWORD_NEEDED")
	}
	if challenge.needPassword {
		if password == "" {
			return "", ErrPasswordRequired
		}
		raw, e := client.MakeRequestCtx(request, &tg.AccountGetPasswordParams{})
		params, ok := raw.(*tg.AccountPassword)
		if e != nil || !ok {
			return "", ErrLogin
		}
		proof, e := tg.GetInputCheckPassword(password, params)
		if e != nil {
			return "", ErrLogin
		}
		value, err = client.MakeRequestCtx(request, &tg.AuthCheckPasswordParams{Password: proof})
	}
	if auth, ok := value.(*tg.AuthAuthorizationObj); err == nil && ok {
		if account, ok := auth.User.(*tg.UserObj); ok && !account.Bot {
			return ImportString(client.ExportSession(), cfg.AppID)
		}
	}
	return "", ErrLogin
}
