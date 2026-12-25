package plugins

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"strings"

	"mediahub-go/internal/platform/legacycrypto"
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
		return "", fmt.Errorf("plugins encrypt cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("plugins encrypt gcm: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("plugins encrypt nonce: %w", err)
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

// isSensitiveField reports whether a config key stores a secret credential (cookie/token/secret/password/api_key).
func isSensitiveField(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	if strings.HasPrefix(k, "has_") || strings.HasPrefix(k, "clear_") {
		return false
	}
	for _, nonSecretSuffix := range []string{
		"_at", "_time", "_enabled", "_mode", "_ttl", "_days", "_count", "_url", "_masked",
	} {
		if strings.HasSuffix(k, nonSecretSuffix) {
			return false
		}
	}
	switch k {
	case "cookie", "cookies", "token", "secret", "password", "passwd", "pwd",
		"apikey", "api_key", "access_key", "private_key", "secret_key", "auth_key",
		"authorization", "api_hash", "session_string", "passcode":
		return true
	}
	parts := strings.FieldsFunc(k, func(r rune) bool {
		return r == '_' || r == '-' || r == '.'
	})
	for _, p := range parts {
		switch p {
		case "cookie", "cookies", "token", "secret", "password", "passwd", "pwd",
			"apikey", "authorization", "passcode":
			return true
		}
	}
	if strings.HasSuffix(k, "_api_key") || strings.HasSuffix(k, "_access_key") ||
		strings.HasSuffix(k, "_private_key") || strings.HasSuffix(k, "_secret_key") ||
		strings.HasSuffix(k, "_auth_key") || strings.HasSuffix(k, "_api_hash") ||
		strings.HasSuffix(k, "_session_string") {
		return true
	}
	return false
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

func isPlaceholderValue(incoming, existingPlain string) bool {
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

// sanitizeConfigMap recursively redacts all sensitive fields in storedCfg,
// replacing them with masked previews and adding has_<field> booleans.
func sanitizeConfigMap(storedCfg map[string]any, c secretCipher) map[string]any {
	out := make(map[string]any, len(storedCfg))
	for k, v := range storedCfg {
		if strings.HasPrefix(strings.ToLower(k), "has_") {
			continue
		}
		if sub, ok := v.(map[string]any); ok {
			out[k] = sanitizeConfigMap(sub, c)
			continue
		}
		if sl, ok := v.([]any); ok {
			sanitizedSlice := make([]any, len(sl))
			for idx, elem := range sl {
				if subMap, isMap := elem.(map[string]any); isMap {
					sanitizedSlice[idx] = sanitizeConfigMap(subMap, c)
				} else {
					sanitizedSlice[idx] = elem
				}
			}
			out[k] = sanitizedSlice
			continue
		}
		if raw, ok := v.(string); ok && isProxyField(k) {
			plain, decrypted := c.decrypt(raw)
			if !decrypted {
				out[k] = "****"
			} else {
				out[k] = maskProxyURL(plain)
			}
			continue
		}
		if isSensitiveField(k) {
			rawStr, _ := v.(string)
			hasVal := strings.TrimSpace(rawStr) != ""
			out["has_"+k] = hasVal
			if !hasVal {
				out[k] = ""
				continue
			}
			if legacycrypto.IsEncrypted(rawStr) {
				out[k] = "****"
				continue
			}
			plain, ok := c.decrypt(rawStr)
			if !ok || plain == "" {
				out[k] = "****"
			} else {
				out[k] = maskSecret(plain)
			}
			continue
		}
		out[k] = v
	}
	return out
}

func isProxyField(key string) bool {
	lk := strings.ToLower(strings.TrimSpace(key))
	return lk == "proxy" || strings.HasSuffix(lk, "_proxy")
}

func maskProxyURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err == nil && u.User != nil {
		if _, hasPassword := u.User.Password(); hasPassword {
			u.User = url.UserPassword(u.User.Username(), "****")
			return u.String()
		}
	}
	return logx.RedactInlineSecrets(raw)
}

// mergeAndEncryptConfigMap merges incoming config into existing stored config:
// - Omitted or placeholder sensitive fields preserve existing ciphertext.
// - Explicit clear_<field>: true clears the sensitive field.
// - Any new non-empty sensitive value requires c.hasKey (fail-closed with ErrEncryptionKeyRequired) and encrypts at rest.
func mergeAndEncryptConfigMap(existing, incoming map[string]any, c secretCipher) (map[string]any, error) {
	merged := cloneMap(existing)
	if merged == nil {
		merged = make(map[string]any)
	}
	clearAll, _ := incoming["clear_secrets"].(bool)

	for k, v := range incoming {
		lk := strings.ToLower(strings.TrimSpace(k))
		if lk == "clear_secrets" || strings.HasPrefix(lk, "has_") || strings.HasPrefix(lk, "clear_") {
			continue
		}
		if subIn, ok := v.(map[string]any); ok {
			var subExisting map[string]any
			if cur, exists := merged[k].(map[string]any); exists {
				subExisting = cur
			}
			nextSub, err := mergeAndEncryptConfigMap(subExisting, subIn, c)
			if err != nil {
				return nil, err
			}
			merged[k] = nextSub
			continue
		}
		if slIn, ok := v.([]any); ok {
			var slExisting []any
			if cur, exists := merged[k].([]any); exists {
				slExisting = cur
			}
			nextSlice, err := mergeAndEncryptSlice(slExisting, slIn, c)
			if err != nil {
				return nil, err
			}
			merged[k] = nextSlice
			continue
		}
		if raw, ok := v.(string); ok && isProxyField(lk) {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				merged[k] = ""
				continue
			}
			previousStored, _ := merged[k].(string)
			previousPlain, _ := c.decrypt(previousStored)
			if u, err := url.Parse(trimmed); err == nil && u.User != nil {
				if pass, _ := u.User.Password(); pass == "****" {
					if previousPlain != "" && maskProxyURL(previousPlain) == u.String() {
						continue
					}
					return nil, fmt.Errorf("%w: changing a proxy address requires its password", ErrInvalidArgument)
				}
				if _, hasPass := u.User.Password(); hasPass && c.hasKey {
					enc, err := c.encrypt(trimmed)
					if err != nil {
						return nil, err
					}
					merged[k] = enc
					continue
				}
			}
			merged[k] = trimmed
			continue
		}
		if isSensitiveField(k) {
			if clearAll {
				merged[k] = ""
				continue
			}
			if clearFlag, ok := incoming["clear_"+k].(bool); ok && clearFlag {
				merged[k] = ""
				continue
			}
			if v == nil {
				continue
			}
			inStr, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("%w: sensitive field %s must be string", ErrInvalidArgument, k)
			}
			existingStored, _ := merged[k].(string)
			existingPlain, _ := c.decrypt(existingStored)
			if isPlaceholderValue(inStr, existingPlain) {
				// Preserve existing ciphertext untouched.
				if _, exists := merged[k]; !exists {
					merged[k] = ""
				}
				continue
			}
			// New non-empty secret: fail closed if encryption key is absent.
			enc, err := c.encrypt(strings.TrimSpace(inStr))
			if err != nil {
				return nil, err
			}
			merged[k] = enc
			continue
		}
		merged[k] = v
	}

	// Process explicit clear_<field>: true even when <field> itself was omitted.
	for k, v := range incoming {
		lk := strings.ToLower(strings.TrimSpace(k))
		if strings.HasPrefix(lk, "clear_") && lk != "clear_secrets" {
			if flag, ok := v.(bool); ok && flag {
				target := k[len("clear_"):]
				if isSensitiveField(target) {
					merged[target] = ""
				}
			}
		}
	}

	return merged, nil
}

func mergeAndEncryptSlice(existing, incoming []any, c secretCipher) ([]any, error) {
	out := make([]any, len(incoming))
	for i, elem := range incoming {
		subIn, isMap := elem.(map[string]any)
		if !isMap {
			out[i] = elem
			continue
		}
		subExisting := matchExistingMapInSlice(existing, subIn, i)
		mergedSub, err := mergeAndEncryptConfigMap(subExisting, subIn, c)
		if err != nil {
			return nil, err
		}
		out[i] = mergedSub
	}
	return out, nil
}

func matchExistingMapInSlice(existing []any, target map[string]any, fallbackIdx int) map[string]any {
	if len(existing) == 0 {
		return nil
	}
	strField := func(m map[string]any, key string) string {
		if m == nil {
			return ""
		}
		s, _ := m[key].(string)
		return strings.TrimSpace(s)
	}
	tID := strField(target, "id")
	tHost := strField(target, "host")
	tName := strField(target, "name")
	if tID != "" {
		for _, item := range existing {
			if m, ok := item.(map[string]any); ok && strField(m, "id") == tID {
				return m
			}
		}
	}
	if tHost != "" && tName != "" {
		for _, item := range existing {
			if m, ok := item.(map[string]any); ok && strings.EqualFold(strField(m, "host"), tHost) && strField(m, "name") == tName {
				return m
			}
		}
	}
	if tHost != "" {
		for _, item := range existing {
			if m, ok := item.(map[string]any); ok && strings.EqualFold(strField(m, "host"), tHost) {
				return m
			}
		}
	}
	if tName != "" {
		for _, item := range existing {
			if m, ok := item.(map[string]any); ok && strField(m, "name") == tName {
				return m
			}
		}
	}
	if fallbackIdx >= 0 && fallbackIdx < len(existing) {
		if m, ok := existing[fallbackIdx].(map[string]any); ok {
			return m
		}
	}
	return nil
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			out[k] = cloneMap(sub)
		} else if sl, ok := v.([]any); ok {
			cp := make([]any, len(sl))
			for idx, elem := range sl {
				if subMap, isMap := elem.(map[string]any); isMap {
					cp[idx] = cloneMap(subMap)
				} else {
					cp[idx] = elem
				}
			}
			out[k] = cp
		} else {
			out[k] = v
		}
	}
	return out
}
