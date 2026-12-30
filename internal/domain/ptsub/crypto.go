package ptsub

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"

	"mediahub-go/internal/platform/logx"
)

const encPrefix = "enc:v1:"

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
		return "", fmt.Errorf("ptsub encrypt cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("ptsub encrypt gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("ptsub encrypt nonce: %w", err)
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

// sensitiveQueryKeys are masked when generating safe URL previews or normalized dedupe keys.
var sensitiveQueryKeys = map[string]struct{}{
	"passkey":     {},
	"apikey":      {},
	"api_key":     {},
	"key":         {},
	"token":       {},
	"auth":        {},
	"authkey":      {},
	"sign":         {},
	"par":          {},
	"dl":           {},
	"dlkey":        {},
	"secret":       {},
	"password":     {},
	"rsskey":       {},
	"torrent_pass": {},
}

var (
	rePTQuerySecret = regexp.MustCompile(`(?i)([?&;](?:passkey|rsskey|authkey|torrent_pass|dlkey|auth|sign|par|dl|key|token|apikey|api_key|secret)(?:=|%3d))([^&;\s"'<>\]\)\}]+)`)
	rePTKVSecret    = regexp.MustCompile(`(?i)\b((?:passkey|rsskey|authkey|torrent_pass|dlkey|sign|par)\s*[=:]\s*)(\[REDACTED\]|[^\s&;,"'#<>\]\)\}]+)`)
)

func maskRSSURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "magnet:") {
		return maskMagnetURL(trimmed)
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return maskSecret(trimmed)
	}
	if u.User != nil {
		u.User = url.UserPassword("****", "****")
	}
	q := u.Query()
	for k := range q {
		lk := strings.ToLower(strings.TrimSpace(k))
		if _, sensitive := sensitiveQueryKeys[lk]; sensitive || strings.Contains(lk, "pass") || strings.Contains(lk, "token") || strings.Contains(lk, "key") || strings.Contains(lk, "secret") {
			q.Set(k, "****")
		}
	}
	u.RawQuery = q.Encode()
	// Also mask path segments that look like long hex/alnum passkeys (>24 chars).
	segs := strings.Split(u.Path, "/")
	for i, seg := range segs {
		if len(seg) >= 24 && isLikelySecretToken(seg) {
			segs[i] = "****"
		}
	}
	u.Path = strings.Join(segs, "/")
	return u.String()
}

func isLikelySecretToken(seg string) bool {
	if strings.HasSuffix(strings.ToLower(seg), ".php") || strings.HasSuffix(strings.ToLower(seg), ".xml") || strings.HasSuffix(strings.ToLower(seg), ".rss") {
		return false
	}
	hasDigit := false
	hasAlpha := false
	for _, r := range seg {
		switch {
		case r >= '0' && r <= '9':
			hasDigit = true
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			hasAlpha = true
		case r == '-' || r == '_':
		default:
			return false
		}
	}
	return hasDigit && hasAlpha
}

func sanitizeGUID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "magnet:") {
		return maskMagnetURL(trimmed)
	}
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return maskRSSURL(trimmed)
	}
	return logx.RedactInlineSecrets(trimmed)
}

// maskMagnetURL redacts passkeys/tokens embedded in magnet tracker URLs (tr=, ws=, as=, xs=)
// or sensitive magnet query parameters while preserving xt/dn metadata.
func maskMagnetURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "magnet") {
		return logx.RedactInlineSecrets(trimmed)
	}
	q := u.Query()
	for k, vals := range q {
		lk := strings.ToLower(strings.TrimSpace(k))
		switch lk {
		case "tr", "ws", "as", "xs":
			maskedVals := make([]string, len(vals))
			for i, v := range vals {
				maskedVals[i] = maskRSSURL(v)
			}
			q[k] = maskedVals
		default:
			if _, sensitive := sensitiveQueryKeys[lk]; sensitive || strings.Contains(lk, "pass") || strings.Contains(lk, "token") || strings.Contains(lk, "key") || strings.Contains(lk, "secret") {
				q.Set(k, "****")
			}
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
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
	if existingPlain != "" && (trimmed == maskSecret(existingPlain) || trimmed == maskRSSURL(existingPlain)) {
		return true
	}
	return false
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
		// If secret is a URL (HTTP/HTTPS or magnet), also redact sensitive query param values (like passkey/tr).
		if u, err := url.Parse(s); err == nil && u.RawQuery != "" {
			for k, vals := range u.Query() {
				lk := strings.ToLower(k)
				if lk == "tr" || lk == "ws" || lk == "as" || lk == "xs" {
					for _, trVal := range vals {
						out = redactSecretsText(out, trVal)
					}
					continue
				}
				if _, sensitive := sensitiveQueryKeys[lk]; sensitive || strings.Contains(lk, "pass") || strings.Contains(lk, "key") || strings.Contains(lk, "token") || strings.Contains(lk, "secret") {
					for _, v := range vals {
						if len(v) >= 6 {
							out = strings.ReplaceAll(out, v, logx.RedactedValue)
							if escV := url.QueryEscape(v); escV != "" && escV != v {
								out = strings.ReplaceAll(out, escV, logx.RedactedValue)
							}
						}
					}
				}
			}
		} else if strings.Contains(s, "=") {
			// If secret is a Cookie header ("k1=v1; k2=v2"), also redact individual cookie pairs and values.
			for _, part := range strings.Split(s, ";") {
				trimmedPart := strings.TrimSpace(part)
				if idx := strings.IndexByte(trimmedPart, '='); idx > 0 {
					val := strings.TrimSpace(trimmedPart[idx+1:])
					if val != "" {
						out = strings.ReplaceAll(out, trimmedPart, logx.RedactedValue)
					}
					if len(val) >= 6 {
						out = strings.ReplaceAll(out, val, logx.RedactedValue)
					}
				}
			}
		}
	}
	out = rePTQuerySecret.ReplaceAllString(out, "${1}"+logx.RedactedValue)
	out = rePTKVSecret.ReplaceAllString(out, "${1}"+logx.RedactedValue)
	return logx.RedactInlineSecrets(out)
}

func stripURLQuery(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		if idx := strings.IndexByte(trimmed, '?'); idx >= 0 {
			return trimmed[:idx]
		}
		return trimmed
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.User = nil
	return u.String()
}

func stripURLQueryFromError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue != nil {
		return &url.Error{
			Op:  ue.Op,
			URL: stripURLQuery(ue.URL),
			Err: stripURLQueryFromError(ue.Err),
		}
	}
	return err
}

func redactError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	clean := redactSecretsText(err.Error(), secrets...)
	for _, sentinel := range []error{ErrAntiBotBlocked, ErrSiteAuthRequired, ErrInvalidArgument, ErrNotFound, ErrDuplicate} {
		if errors.Is(err, sentinel) {
			return fmt.Errorf("%w: %s", sentinel, strings.TrimPrefix(clean, sentinel.Error()+": "))
		}
	}
	return errors.New(clean)
}
