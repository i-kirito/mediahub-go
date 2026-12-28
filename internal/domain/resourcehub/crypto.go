package resourcehub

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
		return "", fmt.Errorf("resourcehub encrypt cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("resourcehub encrypt gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("resourcehub encrypt nonce: %w", err)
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

// truncateRunes safely truncates a UTF-8 string by rune count without splitting multi-byte sequences.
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
		if u, err := url.Parse(s); err == nil && u.User != nil {
			if userInfo := u.User.String(); userInfo != "" {
				out = strings.ReplaceAll(out, userInfo, logx.RedactedValue)
			}
			if pw, hasPW := u.User.Password(); hasPW && pw != "" {
				out = strings.ReplaceAll(out, pw, logx.RedactedValue)
				if escPW := url.QueryEscape(pw); escPW != "" && escPW != pw {
					out = strings.ReplaceAll(out, escPW, logx.RedactedValue)
				}
			}
		}
		if strings.Contains(s, "=") {
			for _, part := range strings.Split(s, ";") {
				if idx := strings.IndexByte(part, '='); idx > 0 {
					val := strings.TrimSpace(part[idx+1:])
					if len(val) >= 6 {
						out = strings.ReplaceAll(out, val, logx.RedactedValue)
					}
				}
			}
		}
	}
	return logx.RedactInlineSecrets(out)
}

func redactError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	clean := truncateRunes(redactSecretsText(err.Error(), secrets...), 400)
	for _, sentinel := range []error{
		ErrBlocked,
		ErrAuthRequired,
		ErrRegionBlocked,
		ErrCreditLimitExceeded,
		ErrOutcomeUncertain,
		ErrInvalidArgument,
		ErrNotFound,
		ErrSSRFBlocked,
		ErrUnsupportedProvider,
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
