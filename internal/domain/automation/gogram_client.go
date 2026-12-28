package automation

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	tg "github.com/amarnathcjd/gogram/telegram"
)

var (
	reGogramFloodWait = regexp.MustCompile(`FLOOD_(?:PREMIUM_)?WAIT_?([0-9]+)`)
)

// GogramClient wraps github.com/amarnathcjd/gogram/telegram as an MTProtoClient.
// It only connects when explicitly constructed by a caller (never on startup when disabled).
type GogramClient struct {
	mu        sync.Mutex
	client    *tg.Client
	closed    bool
	noUpdates bool
}

// NewGogramClient connects a gogram MTProto user-session client.
func NewGogramClient(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
	return newGogramClient(ctx, cfg, true)
}

// NewGogramListenerClient connects a gogram MTProto client with updates enabled for keyword listening.
func NewGogramListenerClient(ctx context.Context, cfg MTProtoConfig) (MTProtoClient, error) {
	return newGogramClient(ctx, cfg, false)
}

func newGogramClient(ctx context.Context, cfg MTProtoConfig, noUpdates bool) (*GogramClient, error) {
	if cfg.APIID <= 0 || strings.TrimSpace(cfg.APIHash) == "" || strings.TrimSpace(cfg.SessionString) == "" {
		return nil, ErrNotConfigured
	}
	normalizedSession, err := normalizeMTProtoSessionString(cfg.SessionString, cfg.APIID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSessionInvalid, err)
	}
	proxyURL, err := parseGogramProxy(cfg.ProxyURL)
	if err != nil {
		return nil, err
	}
	timeout := 20 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		if d := time.Until(deadline); d > 0 && d < timeout {
			timeout = d
		}
	}

	raw, err := tg.NewClient(tg.ClientConfig{
		AppID:         cfg.APIID,
		AppHash:       strings.TrimSpace(cfg.APIHash),
		StringSession: normalizedSession,
		Proxy:         proxyURL,
		MemorySession: true,
		NoPreconnect:  true,
		DisableCache:  true,
		NoUpdates:     noUpdates,
		TransportMode: "abridged",
		LogLevel:      tg.LogDisable,
		Timeout:       timeout,
		ReqTimeout:    timeout,
	})
	if err != nil {
		return nil, classifyGogramError(err)
	}

	connErrCh := make(chan error, 1)
	go func() {
		connErrCh <- raw.Connect()
	}()
	select {
	case <-ctx.Done():
		raw.SetTerminated(true)
		_ = raw.Terminate()
		return nil, ctx.Err()
	case cErr := <-connErrCh:
		if cErr != nil {
			raw.SetTerminated(true)
			_ = raw.Terminate()
			return nil, classifyGogramError(cErr)
		}
	}
	return &GogramClient{client: raw, noUpdates: noUpdates}, nil
}

func parseGogramProxy(raw string) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "direct") {
		return nil, nil
	}
	if err := ValidateProxyURL(trimmed); err != nil {
		return nil, err
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: 无效代理 URL", ErrInvalidArgument)
	}
	if strings.EqualFold(u.Scheme, "socks5h") {
		u.Scheme = "socks5"
	}
	if u.Port() == "" {
		port := "1080"
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
		u.Host = net.JoinHostPort(u.Hostname(), port)
	}
	return u, nil
}

// normalizeMTProtoSessionString accepts native gogram "1BvX..." strings or Telethon v1 StringSession.
func normalizeMTProtoSessionString(raw string, appID int32) (string, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) < 2 || len(raw) > 2048 {
		return "", errors.New("session string 长度无效")
	}
	if strings.HasPrefix(raw, "1BvX") {
		value, err := base64.RawURLEncoding.DecodeString(raw[4:])
		if err != nil {
			return "", errors.New("gogram session 解码失败")
		}
		parts := bytes.Split(value, []byte(":_:"))
		if len(parts) != 5 {
			parts = bytes.Split(value, []byte("::"))
		}
		if len(parts) != 5 || len(parts[0]) != 256 {
			return "", errors.New("gogram session 结构无效")
		}
		sum := sha1.Sum(parts[0])
		if !bytes.Equal(parts[1], sum[12:]) {
			return "", errors.New("gogram session 校验和错误")
		}
		host, portText, err := net.SplitHostPort(string(parts[2]))
		if err != nil {
			return "", errors.New("gogram session DC 地址无效")
		}
		port, err := strconv.Atoi(portText)
		if err != nil {
			return "", errors.New("gogram session 端口无效")
		}
		dc, err := strconv.Atoi(string(parts[3]))
		if err != nil {
			return "", errors.New("gogram session DC ID 无效")
		}
		return encodeGogramSession(parts[0], dc, host, port, appID)
	}
	// Telethon StringSession v1: '1' + urlsafe_b64(dc:1B | ip:4B/16B | port:2B | auth_key:256B)
	if raw[0] != '1' {
		return "", errors.New("不支持的 session 格式")
	}
	value, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(raw[1:], "="))
	if err != nil || (len(value) != 263 && len(value) != 275) {
		return "", errors.New("Telethon session 解码失败")
	}
	ipEnd := len(value) - 258
	dc := int(value[0])
	host := net.IP(value[1:ipEnd]).String()
	port := int(binary.BigEndian.Uint16(value[ipEnd : ipEnd+2]))
	key := value[ipEnd+2:]
	return encodeGogramSession(key, dc, host, port, appID)
}

func encodeGogramSession(key []byte, dc int, host string, port int, appID int32) (string, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if len(key) != 256 || bytes.Equal(key, make([]byte, 256)) || dc < 1 || dc > 5 || err != nil || isBlockedAddr(addr) || port < 1 || port > 65535 {
		return "", errors.New("MTProto session 参数无效")
	}
	sum := sha1.Sum(key)
	fields := []string{string(key), string(sum[12:]), net.JoinHostPort(addr.Unmap().String(), strconv.Itoa(port)), strconv.Itoa(dc), strconv.Itoa(int(appID))}
	value := strings.Join(fields, ":_:")
	return "1BvX" + base64.RawURLEncoding.EncodeToString([]byte(value)), nil
}

// DiscoverDialogs fetches account dialogs and filters usable bots, groups, and postable channels.
func (g *GogramClient) DiscoverDialogs(ctx context.Context) ([]Dialog, error) {
	g.mu.Lock()
	c := g.client
	closed := g.closed
	g.mu.Unlock()
	if closed || c == nil {
		return nil, ErrNotConfigured
	}

	raw, err := c.MakeRequestCtx(ctx, &tg.MessagesGetDialogsParams{
		OffsetPeer: &tg.InputPeerEmpty{},
		Limit:      100,
	})
	if err != nil {
		return nil, classifyGogramError(err)
	}

	var (
		users []tg.User
		chats []tg.Chat
	)
	switch resp := raw.(type) {
	case *tg.MessagesDialogsObj:
		users = resp.Users
		chats = resp.Chats
	case *tg.MessagesDialogsSlice:
		users = resp.Users
		chats = resp.Chats
	}

	seen := make(map[string]struct{})
	out := make([]Dialog, 0, len(users)+len(chats))

	for _, u := range users {
		uo, ok := u.(*tg.UserObj)
		if !ok || !uo.Bot || uo.Deleted {
			continue
		}
		key := fmt.Sprintf("bot:%d", uo.ID)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		name := strings.TrimSpace(strings.TrimSpace(uo.FirstName + " " + uo.LastName))
		if name == "" {
			name = uo.Username
		}
		out = append(out, Dialog{
			PeerID:     Int64String(uo.ID),
			AccessHash: Int64String(uo.AccessHash),
			Username:   uo.Username,
			Name:       name,
			Type:       "bot",
			CanSend:    true,
		})
	}

	for _, ch := range chats {
		switch cObj := ch.(type) {
		case *tg.ChatObj:
			if cObj.Left || cObj.Deactivated || cObj.Kicked {
				continue
			}
			canSend := true
			if cObj.DefaultBannedRights != nil && (cObj.DefaultBannedRights.SendMessages || cObj.DefaultBannedRights.SendPlain) {
				canSend = cObj.Creator || (cObj.AdminRights != nil)
			}
			if !canSend {
				continue
			}
			key := fmt.Sprintf("group:%d", cObj.ID)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, Dialog{
				PeerID:  Int64String(cObj.ID),
				Name:    strings.TrimSpace(cObj.Title),
				Type:    "group",
				CanSend: true,
			})
		case *tg.Channel:
			if cObj.Left {
				continue
			}
			if cObj.Broadcast && !cObj.Megagroup {
				canPost := cObj.Creator || (cObj.AdminRights != nil && cObj.AdminRights.PostMessages)
				if !canPost {
					continue
				}
				key := fmt.Sprintf("channel:%d", cObj.ID)
				if _, dup := seen[key]; dup {
					continue
				}
				seen[key] = struct{}{}
				out = append(out, Dialog{
					PeerID:     Int64String(cObj.ID),
					AccessHash: Int64String(cObj.AccessHash),
					Username:   cObj.Username,
					Name:       strings.TrimSpace(cObj.Title),
					Type:       "channel",
					CanSend:    true,
				})
				continue
			}
			// Supergroup (megagroup)
			banned := false
			if cObj.BannedRights != nil && (cObj.BannedRights.SendMessages || cObj.BannedRights.SendPlain) {
				banned = true
			}
			if !banned && cObj.DefaultBannedRights != nil && (cObj.DefaultBannedRights.SendMessages || cObj.DefaultBannedRights.SendPlain) {
				if !cObj.Creator && cObj.AdminRights == nil {
					banned = true
				}
			}
			if banned {
				continue
			}
			key := fmt.Sprintf("group:%d", cObj.ID)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, Dialog{
				PeerID:     Int64String(cObj.ID),
				AccessHash: Int64String(cObj.AccessHash),
				Username:   cObj.Username,
				Name:       strings.TrimSpace(cObj.Title),
				Type:       "group",
				CanSend:    true,
			})
		}
	}

	return out, nil
}

// SendMessage sends a plain text message to a bot, group, supergroup, or channel.
func (g *GogramClient) SendMessage(ctx context.Context, target Dialog, message string) error {
	g.mu.Lock()
	c := g.client
	closed := g.closed
	g.mu.Unlock()
	if closed || c == nil {
		return ErrNotConfigured
	}

	peer, usedStoredHash, err := g.resolveInputPeer(ctx, c, target)
	if err != nil {
		return err
	}
	sendOnce := func(p tg.InputPeer) error {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return err
		}
		randomID := int64(binary.LittleEndian.Uint64(rnd[:]))
		_, err := c.MakeRequestCtx(ctx, &tg.MessagesSendMessageParams{
			Peer:      p,
			Message:   message,
			RandomID:  randomID,
			NoWebpage: true,
		})
		return err
	}
	err = sendOnce(peer)
	if err != nil && usedStoredHash && strings.TrimPrefix(strings.TrimSpace(target.Username), "@") != "" && isInvalidPeerHashError(err) {
		if fallbackPeer, fbErr := g.resolvePeerByUsername(ctx, c, target.Username); fbErr == nil {
			err = sendOnce(fallbackPeer)
		}
	}
	return classifyGogramError(err)
}

func isInvalidPeerHashError(err error) bool {
	if err == nil {
		return false
	}
	upper := strings.ToUpper(err.Error())
	return strings.Contains(upper, "PEER_ID_INVALID") ||
		strings.Contains(upper, "USER_ID_INVALID") ||
		strings.Contains(upper, "CHANNEL_INVALID") ||
		strings.Contains(upper, "CHAT_ID_INVALID")
}

func (g *GogramClient) resolveInputPeer(ctx context.Context, c *tg.Client, target Dialog) (tg.InputPeer, bool, error) {
	peerID := int64(target.PeerID)
	accessHash := int64(target.AccessHash)
	switch strings.ToLower(strings.TrimSpace(target.Type)) {
	case "bot":
		if peerID > 0 && accessHash != 0 {
			return &tg.InputPeerUser{UserID: peerID, AccessHash: accessHash}, true, nil
		}
	case "channel":
		if peerID > 0 && accessHash != 0 {
			return &tg.InputPeerChannel{ChannelID: peerID, AccessHash: accessHash}, true, nil
		}
	case "group":
		if peerID > 0 && accessHash != 0 {
			return &tg.InputPeerChannel{ChannelID: peerID, AccessHash: accessHash}, true, nil
		}
		if peerID > 0 {
			return &tg.InputPeerChat{ChatID: peerID}, false, nil
		}
	}
	username := strings.TrimPrefix(strings.TrimSpace(target.Username), "@")
	if username != "" {
		p, err := g.resolvePeerByUsername(ctx, c, username)
		return p, false, err
	}
	return nil, false, fmt.Errorf("%w: 无法解析目标 peer (%d / %s)", ErrInvalidArgument, peerID, target.Username)
}

func (g *GogramClient) resolvePeerByUsername(ctx context.Context, c *tg.Client, rawUsername string) (tg.InputPeer, error) {
	username := strings.TrimPrefix(strings.TrimSpace(rawUsername), "@")
	if username == "" {
		return nil, fmt.Errorf("%w: username 为空", ErrInvalidArgument)
	}
	raw, err := c.MakeRequestCtx(ctx, &tg.ContactsResolveUsernameParams{Username: username})
	if err != nil {
		return nil, classifyGogramError(err)
	}
	if res, ok := raw.(*tg.ContactsResolvedPeer); ok {
		switch p := res.Peer.(type) {
		case *tg.PeerUser:
			for _, u := range res.Users {
				if uo, ok := u.(*tg.UserObj); ok && uo.ID == p.UserID {
					return &tg.InputPeerUser{UserID: uo.ID, AccessHash: uo.AccessHash}, nil
				}
			}
		case *tg.PeerChannel:
			for _, ch := range res.Chats {
				if co, ok := ch.(*tg.Channel); ok && co.ID == p.ChannelID {
					return &tg.InputPeerChannel{ChannelID: co.ID, AccessHash: co.AccessHash}, nil
				}
			}
		case *tg.PeerChat:
			return &tg.InputPeerChat{ChatID: p.ChatID}, nil
		}
	}
	return nil, fmt.Errorf("%w: 无法通过用户名解析目标 (%s)", ErrInvalidArgument, username)
}

// extractIncomingMessage derives the authoritative conversation peerID and peerType
// strictly from m.Message.PeerID (falling back to m.Channel / m.Chat / m.ChatID),
// NEVER substituting m.Sender.ID (which gogram initializes as non-nil &UserObj{ID: 0})
// for group or channel peer IDs. For *tg.PeerChannel when m.Channel is nil, it
// conservatively classifies the peer as "channel" so broadcast channels never bypass filtering.
func extractIncomingMessage(m *tg.NewMessage, now time.Time) IncomingMessage {
	if m == nil {
		return IncomingMessage{}
	}
	var (
		peerID    int64
		peerType  string
		peerName  string
		username  string
		out       bool
		isService bool
		text      string
		msgID     int64
	)
	if m.Action != nil {
		isService = true
	}
	if m.Message != nil {
		out = m.Message.Out
		text = m.Message.Message
		msgID = int64(m.Message.ID)
	} else {
		msgID = int64(m.ID)
		text = m.Text()
	}

	if m.Message != nil && m.Message.PeerID != nil {
		switch p := m.Message.PeerID.(type) {
		case *tg.PeerChannel:
			peerID = p.ChannelID
			if m.Channel != nil && m.Channel.ID == p.ChannelID {
				peerName = m.Channel.Title
				username = m.Channel.Username
				if m.Channel.Megagroup && !m.Channel.Broadcast {
					peerType = "group"
				} else {
					peerType = "channel"
				}
			} else {
				// DisableCache or missing channel metadata: fail closed as "channel" so
				// broadcast channels never bypass keyword filtering.
				peerType = "channel"
			}
		case *tg.PeerChat:
			peerID = p.ChatID
			peerType = "group"
			if m.Chat != nil && m.Chat.ID == p.ChatID {
				peerName = m.Chat.Title
			}
		case *tg.PeerUser:
			peerID = p.UserID
			peerType = "user"
			if m.Sender != nil && m.Sender.ID == p.UserID && p.UserID != 0 {
				peerName = strings.TrimSpace(m.Sender.FirstName + " " + m.Sender.LastName)
				username = m.Sender.Username
				if m.Sender.Bot {
					peerType = "bot"
				}
			}
		}
	} else {
		switch {
		case m.Channel != nil && m.Channel.ID != 0:
			peerID = m.Channel.ID
			peerName = m.Channel.Title
			username = m.Channel.Username
			if m.Channel.Megagroup && !m.Channel.Broadcast {
				peerType = "group"
			} else {
				peerType = "channel"
			}
		case m.Chat != nil && m.Chat.ID != 0:
			peerID = m.Chat.ID
			peerName = m.Chat.Title
			peerType = "group"
		default:
			if cid := m.ChatID(); cid != 0 {
				peerID = cid
				peerType = "user"
				if m.Sender != nil && m.Sender.ID == cid {
					peerName = strings.TrimSpace(m.Sender.FirstName + " " + m.Sender.LastName)
					username = m.Sender.Username
					if m.Sender.Bot {
						peerType = "bot"
					}
				}
			}
		}
	}

	return IncomingMessage{
		PeerID:     peerID,
		PeerType:   peerType,
		PeerName:   peerName,
		Username:   username,
		MessageID:  msgID,
		Text:       text,
		Out:        out,
		IsService:  isService,
		ReceivedAt: now.UTC(),
	}
}

// ListenMessages registers a gogram NewMessage handler and monitors connection liveness
// so dropped sockets exit cleanly and allow the supervisor to reconnect.
func (g *GogramClient) ListenMessages(ctx context.Context, handler func(IncomingMessage)) error {
	g.mu.Lock()
	c := g.client
	closed := g.closed
	g.mu.Unlock()
	if closed || c == nil {
		return ErrNotConfigured
	}

	c.AddMessageHandler(tg.OnMessage, func(m *tg.NewMessage) error {
		if m == nil || handler == nil {
			return nil
		}
		incoming := extractIncomingMessage(m, time.Now().UTC())
		if incoming.PeerID == 0 {
			return nil
		}
		handler(incoming)
		return nil
	})

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			g.mu.Lock()
			isClosed := g.closed || g.client == nil
			clientRef := g.client
			g.mu.Unlock()
			if isClosed {
				return errors.New("telegram mtproto client closed")
			}
			if !clientRef.IsConnected() {
				return errors.New("telegram mtproto connection lost")
			}
		}
	}
}

// Close terminates the underlying gogram MTProto connection cleanly.
func (g *GogramClient) Close() error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil
	}
	g.closed = true
	c := g.client
	g.client = nil
	g.mu.Unlock()
	if c != nil {
		c.SetTerminated(true)
		return c.Terminate()
	}
	return nil
}

func classifyGogramError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	msg := err.Error()
	upper := strings.ToUpper(msg)
	if m := reGogramFloodWait.FindStringSubmatch(upper); len(m) == 2 {
		sec, _ := strconv.Atoi(m[1])
		return &FloodWaitError{Wait: time.Duration(sec) * time.Second, Msg: msg}
	}
	if strings.Contains(upper, "AUTH_KEY_INVALID") ||
		strings.Contains(upper, "AUTH_KEY_UNREGISTERED") ||
		strings.Contains(upper, "AUTH_KEY_DUPLICATED") ||
		strings.Contains(upper, "SESSION_REVOKED") ||
		strings.Contains(upper, "SESSION_EXPIRED") ||
		strings.Contains(upper, "USER_DEACTIVATED") {
		return fmt.Errorf("%w: %s", ErrSessionInvalid, truncateRunes(msg, 200))
	}
	if strings.Contains(upper, "CHAT_WRITE_FORBIDDEN") ||
		strings.Contains(upper, "CHAT_SEND_PLAIN_FORBIDDEN") ||
		strings.Contains(upper, "CHAT_ADMIN_REQUIRED") ||
		strings.Contains(upper, "USER_BANNED_IN_CHANNEL") ||
		strings.Contains(upper, "CHANNEL_PRIVATE") {
		return fmt.Errorf("%w: %s", ErrPermissionDenied, truncateRunes(msg, 200))
	}
	return err
}
