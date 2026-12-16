package wecom

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	// DefaultBaseURL is the official Enterprise WeChat (WeCom) API base URL.
	DefaultBaseURL = "https://qyapi.weixin.qq.com"
	// DefaultTimeout is the default HTTP timeout for WeCom API requests.
	DefaultTimeout = 15 * time.Second
	// DefaultToUser targets all members in the configured WeCom app.
	DefaultToUser = "@all"
)

var (
	// ErrNotConfigured indicates neither WeCom app credentials nor group webhook URL is configured.
	ErrNotConfigured = errors.New("wecom: client is not configured")
	// ErrAppNotConfigured indicates corpID, secret, or agentID is missing for app messaging.
	ErrAppNotConfigured = errors.New("wecom: app credentials (corpid/secret/agentid) are incomplete")
	// ErrWebhookNotConfigured indicates group robot webhook URL is missing.
	ErrWebhookNotConfigured = errors.New("wecom: webhook URL is not configured")
	// ErrInvalidProxyURL indicates malformed or unsupported proxy URL.
	ErrInvalidProxyURL = errors.New("wecom: invalid proxy URL")
)

// Client defines the WeCom (Enterprise WeChat) gateway interface.
type Client interface {
	Configured() bool
	SendAppMessage(ctx context.Context, req AppMessageRequest) error
	SendWebhook(ctx context.Context, req WebhookMessageRequest) error
	SendText(ctx context.Context, content string) error
}

// Config configures the WeCom HTTPClient.
type Config struct {
	CorpID     string
	Secret     string
	AgentID    string
	ToUser     string
	WebhookURL string
	BaseURL    string
	ProxyURL   string
	Timeout    time.Duration
	HTTPClient *http.Client
	NowFunc    func() time.Time
}

// NewsArticle represents an article item for WeCom news messages (supports poster picurl).
type NewsArticle struct {
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
	PicURL      string `json:"picurl,omitempty"`
}

// AppMessageRequest defines parameters for WeCom cgi-bin/message/send.
type AppMessageRequest struct {
	ToUser   string
	MsgType  string // "text" (default), "markdown", or "news"
	Content  string
	Articles []NewsArticle
}

// WebhookMessageRequest defines parameters for WeCom group bot webhook messages.
type WebhookMessageRequest struct {
	MsgType  string // "text" (default), "markdown", or "news"
	Content  string
	Articles []NewsArticle
}

// HTTPClient is a concurrency-safe WeCom client with mutex-protected access_token caching,
// early expiration refresh, proxy support, and strict secret redaction.
type HTTPClient struct {
	corpID     string
	secret     string
	agentID    string
	toUser     string
	webhook    string
	baseURL    string
	proxyURL   string
	httpClient *http.Client
	nowFn      func() time.Time

	tokenMu        sync.Mutex
	cachedToken    string
	tokenExpiresAt time.Time
}

// NewClient constructs a WeCom client with default settings (Stage 0 compatible signature).
func NewClient(corpID, secret, agentID, webhook string) *HTTPClient {
	c, _ := NewClientWithConfig(Config{
		CorpID:     corpID,
		Secret:     secret,
		AgentID:    agentID,
		WebhookURL: webhook,
	})
	return c
}

// NewClientWithConfig constructs a WeCom client with optional proxy, custom base URL, and injectable http.Client.
func NewClientWithConfig(cfg Config) (*HTTPClient, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	toUser := strings.TrimSpace(cfg.ToUser)
	if toUser == "" {
		toUser = DefaultToUser
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	httpClient := cfg.HTTPClient
	proxyURL := strings.TrimSpace(cfg.ProxyURL)
	if httpClient == nil {
		tr, err := buildProxyTransport(proxyURL, timeout)
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrInvalidProxyURL, redactWeComSecrets(err.Error(), cfg.Secret, "", cfg.WebhookURL, proxyURL))
		}
		httpClient = &http.Client{
			Transport: tr,
			Timeout:   timeout,
		}
	}

	return &HTTPClient{
		corpID:     strings.TrimSpace(cfg.CorpID),
		secret:     strings.TrimSpace(cfg.Secret),
		agentID:    strings.TrimSpace(cfg.AgentID),
		toUser:     toUser,
		webhook:    strings.TrimSpace(cfg.WebhookURL),
		baseURL:    baseURL,
		proxyURL:   proxyURL,
		httpClient: httpClient,
		nowFn:      nowFn,
	}, nil
}

// Configured reports whether either webhook or app credentials are configured.
func (c *HTTPClient) Configured() bool {
	if c == nil {
		return false
	}
	return c.webhook != "" || (c.corpID != "" && c.secret != "")
}

// AppConfigured reports whether Enterprise WeChat app credentials are complete.
func (c *HTTPClient) AppConfigured() bool {
	return c != nil && c.corpID != "" && c.secret != "" && c.agentID != ""
}

// WebhookConfigured reports whether a group robot webhook URL is configured.
func (c *HTTPClient) WebhookConfigured() bool {
	return c != nil && c.webhook != ""
}

// InvalidateToken clears the cached WeCom access_token.
func (c *HTTPClient) InvalidateToken() {
	c.tokenMu.Lock()
	c.cachedToken = ""
	c.tokenExpiresAt = time.Time{}
	c.tokenMu.Unlock()
}

type tokenResponse struct {
	ErrCode     int    `json:"errcode"`
	ErrMsg      string `json:"errmsg"`
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

type sendResponse struct {
	ErrCode int    `json:"errcode"`
	ErrMsg  string `json:"errmsg"`
}

// GetAccessToken returns a cached WeCom access_token or refreshes it under mutex protection
// before it expires.
func (c *HTTPClient) GetAccessToken(ctx context.Context) (string, error) {
	if c == nil || c.corpID == "" || c.secret == "" {
		return "", ErrAppNotConfigured
	}

	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()

	now := c.nowFn().UTC()
	if c.cachedToken != "" && now.Before(c.tokenExpiresAt) {
		return c.cachedToken, nil
	}

	q := url.Values{}
	q.Set("corpid", c.corpID)
	q.Set("corpsecret", c.secret)
	endpoint := c.baseURL + "/cgi-bin/gettoken?" + q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", c.sanitizeError(fmt.Errorf("wecom gettoken request: %w", err), "")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", c.sanitizeError(fmt.Errorf("wecom gettoken http error: %w", err), "")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", c.sanitizeError(fmt.Errorf("wecom gettoken read response: %w", err), "")
	}

	var tr tokenResponse
	if len(body) > 0 {
		_ = json.Unmarshal(body, &tr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || tr.ErrCode != 0 || strings.TrimSpace(tr.AccessToken) == "" {
		return "", c.sanitizeError(fmt.Errorf("wecom gettoken failed: http=%d errcode=%d errmsg=%s",
			resp.StatusCode, tr.ErrCode, strings.TrimSpace(tr.ErrMsg)), tr.AccessToken)
	}

	ttl := time.Duration(tr.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = 7200 * time.Second
	}
	// Proactively refresh before expiry: 5 minutes early, or 20% of TTL for short lifetimes.
	margin := 5 * time.Minute
	if fifth := ttl / 5; fifth < margin {
		margin = fifth
	}
	if margin < 0 {
		margin = 0
	}
	c.cachedToken = strings.TrimSpace(tr.AccessToken)
	c.tokenExpiresAt = now.Add(ttl - margin)
	return c.cachedToken, nil
}

// SendAppMessage sends an application message via /cgi-bin/message/send using the cached access_token.
// If WeCom reports an expired/invalid access_token (40014/42001/40001), it refreshes once and retries.
func (c *HTTPClient) SendAppMessage(ctx context.Context, req AppMessageRequest) error {
	if !c.AppConfigured() {
		return ErrAppNotConfigured
	}

	agentIDInt, err := strconv.Atoi(c.agentID)
	if err != nil {
		return fmt.Errorf("wecom: invalid agentid")
	}

	payload, err := buildAppPayload(c.toUser, agentIDInt, req)
	if err != nil {
		return err
	}

	for attempt := 0; attempt < 2; attempt++ {
		tok, err := c.GetAccessToken(ctx)
		if err != nil {
			return err
		}

		errCode, sendErr := c.postMessageSend(ctx, tok, payload)
		if sendErr == nil {
			return nil
		}
		if attempt == 0 && (errCode == 40014 || errCode == 42001 || errCode == 40001) {
			c.InvalidateToken()
			continue
		}
		return sendErr
	}
	return nil
}

func (c *HTTPClient) postMessageSend(ctx context.Context, token string, payload map[string]any) (int, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, c.sanitizeError(fmt.Errorf("wecom message/send marshal: %w", err), token)
	}

	endpoint := c.baseURL + "/cgi-bin/message/send?access_token=" + url.QueryEscape(token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return 0, c.sanitizeError(fmt.Errorf("wecom message/send request: %w", err), token)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, c.sanitizeError(fmt.Errorf("wecom message/send http error: %w", err), token)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, c.sanitizeError(fmt.Errorf("wecom message/send read response: %w", err), token)
	}

	var sr sendResponse
	if len(body) > 0 {
		_ = json.Unmarshal(body, &sr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || sr.ErrCode != 0 {
		return sr.ErrCode, c.sanitizeError(fmt.Errorf("wecom message/send failed: http=%d errcode=%d errmsg=%s",
			resp.StatusCode, sr.ErrCode, strings.TrimSpace(sr.ErrMsg)), token)
	}
	return 0, nil
}

// SendWebhook sends a message to a WeCom group bot webhook URL.
func (c *HTTPClient) SendWebhook(ctx context.Context, req WebhookMessageRequest) error {
	if !c.WebhookConfigured() {
		return ErrWebhookNotConfigured
	}
	payload, err := buildWebhookPayload(req)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return c.sanitizeError(fmt.Errorf("wecom webhook marshal: %w", err), "")
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webhook, bytes.NewReader(raw))
	if err != nil {
		return c.sanitizeError(fmt.Errorf("wecom webhook request: %w", err), "")
	}
	httpReq.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return c.sanitizeError(fmt.Errorf("wecom webhook http error: %w", err), "")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return c.sanitizeError(fmt.Errorf("wecom webhook read response: %w", err), "")
	}

	var sr sendResponse
	if len(body) > 0 {
		_ = json.Unmarshal(body, &sr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || sr.ErrCode != 0 {
		return c.sanitizeError(fmt.Errorf("wecom webhook failed: http=%d errcode=%d errmsg=%s",
			resp.StatusCode, sr.ErrCode, strings.TrimSpace(sr.ErrMsg)), "")
	}
	return nil
}

// SendText sends a plain text notification via App API if configured, otherwise via group webhook.
func (c *HTTPClient) SendText(ctx context.Context, content string) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	if c.AppConfigured() {
		return c.SendAppMessage(ctx, AppMessageRequest{
			MsgType: "text",
			Content: content,
		})
	}
	if c.WebhookConfigured() {
		return c.SendWebhook(ctx, WebhookMessageRequest{
			MsgType: "text",
			Content: content,
		})
	}
	return ErrNotConfigured
}

func buildAppPayload(defaultToUser string, agentID int, req AppMessageRequest) (map[string]any, error) {
	toUser := strings.TrimSpace(req.ToUser)
	if toUser == "" {
		toUser = defaultToUser
	}
	msgType := strings.ToLower(strings.TrimSpace(req.MsgType))
	if msgType == "" {
		msgType = "text"
	}

	payload := map[string]any{
		"touser":  toUser,
		"agentid": agentID,
		"msgtype": msgType,
	}
	switch msgType {
	case "text":
		if strings.TrimSpace(req.Content) == "" {
			return nil, errors.New("wecom: text content is required")
		}
		payload["text"] = map[string]string{"content": req.Content}
	case "markdown":
		if strings.TrimSpace(req.Content) == "" {
			return nil, errors.New("wecom: markdown content is required")
		}
		payload["markdown"] = map[string]string{"content": req.Content}
	case "news":
		if len(req.Articles) == 0 {
			return nil, errors.New("wecom: news articles are required")
		}
		payload["news"] = map[string]any{"articles": req.Articles}
	default:
		return nil, fmt.Errorf("wecom: unsupported msgtype %q", req.MsgType)
	}
	return payload, nil
}

func buildWebhookPayload(req WebhookMessageRequest) (map[string]any, error) {
	msgType := strings.ToLower(strings.TrimSpace(req.MsgType))
	if msgType == "" {
		msgType = "text"
	}
	payload := map[string]any{"msgtype": msgType}
	switch msgType {
	case "text":
		if strings.TrimSpace(req.Content) == "" {
			return nil, errors.New("wecom: webhook text content is required")
		}
		payload["text"] = map[string]string{"content": req.Content}
	case "markdown":
		if strings.TrimSpace(req.Content) == "" {
			return nil, errors.New("wecom: webhook markdown content is required")
		}
		payload["markdown"] = map[string]string{"content": req.Content}
	case "news":
		if len(req.Articles) == 0 {
			return nil, errors.New("wecom: webhook news articles are required")
		}
		payload["news"] = map[string]any{"articles": req.Articles}
	default:
		return nil, fmt.Errorf("wecom: unsupported webhook msgtype %q", req.MsgType)
	}
	return payload, nil
}

func (c *HTTPClient) sanitizeError(err error, accessToken string) error {
	if err == nil {
		return nil
	}
	return errors.New(redactWeComSecrets(err.Error(), c.secret, accessToken, c.webhook, c.proxyURL))
}

func redactWeComSecrets(s, secret, accessToken, webhookURL, proxyURL string) string {
	out := s
	if secret != "" {
		out = strings.ReplaceAll(out, secret, logx.RedactedValue)
		out = strings.ReplaceAll(out, url.QueryEscape(secret), logx.RedactedValue)
	}
	if accessToken != "" {
		out = strings.ReplaceAll(out, accessToken, logx.RedactedValue)
		out = strings.ReplaceAll(out, url.QueryEscape(accessToken), logx.RedactedValue)
	}
	if webhookURL != "" {
		if u, err := url.Parse(webhookURL); err == nil {
			if key := u.Query().Get("key"); key != "" {
				out = strings.ReplaceAll(out, key, logx.RedactedValue)
			}
		}
	}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				out = strings.ReplaceAll(out, pass, logx.RedactedValue)
			}
		}
	}
	return logx.RedactInlineSecrets(out)
}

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

	switch strings.ToLower(u.Scheme) {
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
