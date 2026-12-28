package automation

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"mediahub-go/internal/platform/logx"
)

const encPrefix = "enc:v1:"

var reURLUserInfo = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s@]+)@`)

type secretCipher struct {
	key    [32]byte
	hasKey bool
}

func newSecretCipher(rawKey []byte) secretCipher {
	var c secretCipher
	if len(rawKey) > 0 {
		c.key = sha256.Sum256(rawKey)
		c.hasKey = true
	}
	return c
}

func (c secretCipher) encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if !c.hasKey {
		return "", ErrEncryptionKeyRequired
	}
	block, err := aes.NewCipher(c.key[:])
	if err != nil {
		return "", fmt.Errorf("automation encrypt cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("automation encrypt gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("automation encrypt nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return encPrefix + base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (c secretCipher) decrypt(stored string) (string, bool) {
	if stored == "" {
		return "", true
	}
	if !strings.HasPrefix(stored, encPrefix) {
		return stored, true
	}
	if !c.hasKey {
		return "", false
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(stored, encPrefix))
	if err != nil {
		return "", false
	}
	block, err := aes.NewCipher(c.key[:])
	if err != nil {
		return "", false
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize() {
		return "", false
	}
	nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	pt, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", false
	}
	return string(pt), true
}

func maskSecret(plain string) string {
	trimmed := strings.TrimSpace(plain)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) <= 4 {
		return "****"
	}
	if len(runes) <= 8 {
		return string(runes[:1]) + "****" + string(runes[len(runes)-1:])
	}
	return string(runes[:2]) + "****" + string(runes[len(runes)-2:])
}

func maskedViewSecret(plain, rawEnc string, decErr bool) (bool, string) {
	if strings.TrimSpace(rawEnc) == "" && strings.TrimSpace(plain) == "" {
		return false, ""
	}
	if decErr {
		return true, "****"
	}
	return true, maskSecret(plain)
}

// maskProxyURL hides proxy credentials while preserving scheme and host:port for operator visibility.
func maskProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return maskSecret(trimmed)
	}
	if u.User != nil {
		return fmt.Sprintf("%s://***@%s", strings.ToLower(u.Scheme), u.Host)
	}
	return fmt.Sprintf("%s://%s", strings.ToLower(u.Scheme), u.Host)
}

func maskedViewProxyURL(plain, rawEnc string, decErr bool) (bool, string) {
	if strings.TrimSpace(rawEnc) == "" && strings.TrimSpace(plain) == "" {
		return false, ""
	}
	if decErr {
		return true, "****"
	}
	return true, maskProxyURL(plain)
}

func isPlaceholderProxyURL(incoming, existingPlain string) bool {
	trimmed := strings.TrimSpace(incoming)
	if isPlaceholderSecret(trimmed, existingPlain) {
		return true
	}
	if existingPlain != "" && trimmed == maskProxyURL(existingPlain) {
		return true
	}
	return false
}

func isPlaceholderSecret(incoming, existingPlain string) bool {
	trimmed := strings.TrimSpace(incoming)
	if trimmed == "" {
		return true
	}
	switch trimmed {
	case "***", "****", "******", "********", "••••••••", "••••", "__KEEP__", logx.RedactedValue:
		return true
	}
	if strings.Trim(trimmed, "*•") == "" {
		return true
	}
	if existingPlain != "" && trimmed == maskSecret(existingPlain) {
		return true
	}
	return false
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func redactSecretsText(msg string, secrets ...string) string {
	out := msg
	for _, sec := range secrets {
		s := strings.TrimSpace(sec)
		if s == "" {
			continue
		}
		out = strings.ReplaceAll(out, s, logx.RedactedValue)
		if escaped := url.QueryEscape(s); escaped != "" && escaped != s {
			out = strings.ReplaceAll(out, escaped, logx.RedactedValue)
		}
		if u, err := url.Parse(s); err == nil {
			if u.User != nil {
				if userInfo := u.User.String(); userInfo != "" {
					out = strings.ReplaceAll(out, userInfo, logx.RedactedValue)
				}
				if pw, hasPW := u.User.Password(); hasPW && pw != "" {
					out = strings.ReplaceAll(out, pw, logx.RedactedValue)
				}
			}
			if u.RawQuery != "" {
				out = strings.ReplaceAll(out, u.RawQuery, logx.RedactedValue)
			}
		}
	}
	out = reURLUserInfo.ReplaceAllString(out, "${1}"+logx.RedactedValue+"@")
	return logx.RedactInlineSecrets(out)
}

func redactError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	clean := truncateRunes(redactSecretsText(err.Error(), secrets...), 400)
	for _, sentinel := range []error{
		ErrInvalidArgument,
		ErrNotFound,
		ErrSSRFBlocked,
		ErrEncryptionKeyRequired,
		ErrLeaseBusy,
		ErrNotConfigured,
		ErrFloodWait,
		ErrSessionInvalid,
		ErrPermissionDenied,
		ErrConsensusFailed,
		ErrCookieCloudDecrypt,
	} {
		if errors.Is(err, sentinel) {
			suffix := strings.TrimPrefix(clean, sentinel.Error())
			suffix = strings.TrimLeft(suffix, ": ：")
			if suffix == "" {
				return sentinel
			}
			return fmt.Errorf("%w: %s", sentinel, suffix)
		}
	}
	return errors.New(clean)
}

// isBlockedAddr reports whether addr is loopback, private, link-local, multicast, unspecified, CGNAT, or reserved.
func isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	if !addr.IsGlobalUnicast() {
		return true
	}
	if addr.Is4() {
		b := addr.As4()
		// RFC 6598 CGNAT 100.64.0.0/10
		if b[0] == 100 && (b[1]&0xc0) == 64 {
			return true
		}
		// 0.0.0.0/8, 240.0.0.0/4, benchmark 198.18.0.0/15, doc ranges
		if b[0] == 0 || b[0] >= 240 {
			return true
		}
		if b[0] == 198 && (b[1] == 18 || b[1] == 19) {
			return true
		}
	}
	return false
}

func isBlockedHostname(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return true
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return isBlockedAddr(addr)
	}
	return false
}

// ValidateExternalURL enforces http/https schemes and SSRF private/loopback IP blocking.
func ValidateExternalURL(raw string, allowPrivate bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: URL 不能为空", ErrInvalidArgument)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("%w: URL 格式无效", ErrInvalidArgument)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("%w: 仅允许 http 或 https 协议", ErrSSRFBlocked)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, fmt.Errorf("%w: URL 缺少有效主机名", ErrInvalidArgument)
	}
	if !allowPrivate && isBlockedHostname(host) {
		return nil, fmt.Errorf("%w: 禁止访问内网或回环主机 (%s)", ErrSSRFBlocked, host)
	}
	return u, nil
}

// ValidateProxyURL validates an optional proxy URL (http, https, socks5, socks5h, or empty).
func ValidateProxyURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || strings.TrimSpace(u.Hostname()) == "" {
		return fmt.Errorf("%w: 代理地址格式无效", ErrInvalidArgument)
	}
	switch strings.ToLower(strings.TrimSpace(u.Scheme)) {
	case "http", "https", "socks5", "socks5h":
		return nil
	default:
		return fmt.Errorf("%w: 代理协议仅支持 http/https/socks5/socks5h", ErrInvalidArgument)
	}
}

func safeDialContext(allowPrivate bool, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("%w: 无效地址 %q", ErrSSRFBlocked, addr)
		}
		if allowPrivate {
			return dialer.DialContext(ctx, network, addr)
		}
		if isBlockedHostname(host) {
			return nil, fmt.Errorf("%w: 禁止连接内网或回环地址 (%s)", ErrSSRFBlocked, host)
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			if isBlockedAddr(ip) {
				return nil, fmt.Errorf("%w: 禁止连接内网 IP (%s)", ErrSSRFBlocked, ip.String())
			}
			return dialer.DialContext(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("无法解析主机 %s", host)
		}
		allowed := make([]netip.Addr, 0, len(ips))
		for _, ip := range ips {
			if isBlockedAddr(ip) {
				return nil, fmt.Errorf("%w: 主机 %s 解析至受限内网 IP (%s)", ErrSSRFBlocked, host, ip.String())
			}
			allowed = append(allowed, ip)
		}
		var lastErr error
		for _, ip := range allowed {
			conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dErr == nil {
				return conn, nil
			}
			lastErr = dErr
		}
		return nil, lastErr
	}
}

func newDirectNoRedirectClient(timeout time.Duration, allowPrivate bool, base *http.Client) *http.Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	var tr *http.Transport
	if base != nil && base.Transport != nil {
		if orig, ok := base.Transport.(*http.Transport); ok {
			tr = orig.Clone()
		}
	}
	if tr == nil {
		tr = http.DefaultTransport.(*http.Transport).Clone()
	}
	// Always force direct connection (never inherit HTTP_PROXY / HTTPS_PROXY).
	tr.Proxy = nil
	if !allowPrivate {
		tr.DialContext = safeDialContext(false, timeout)
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
