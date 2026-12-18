package legacycrypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"

	"golang.org/x/crypto/pbkdf2"
)

// Prefix used by the legacy Python MediaHub (app/core/crypto_utils.py).
const ENC2Prefix = "ENC2:"

var (
	// ErrNotEncrypted is returned when the value does not carry the ENC2: prefix.
	ErrNotEncrypted = errors.New("legacycrypto: value is not ENC2 encrypted")
	// ErrNoSecretKey is returned when no legacy SECRET_KEY is configured.
	ErrNoSecretKey = errors.New("legacycrypto: SECRET_KEY not configured")
	// ErrMalformed is returned when the payload is too short or not valid base64.
	ErrMalformed = errors.New("legacycrypto: malformed ENC2 payload")
	// ErrAuthFailed is returned when the GCM tag does not verify (wrong key).
	ErrAuthFailed = errors.New("legacycrypto: GCM tag verification failed")
)

// IsEncrypted reports whether v looks like an ENC2: value.
func IsEncrypted(v string) bool {
	return strings.HasPrefix(strings.TrimSpace(v), ENC2Prefix)
}

// Decrypt reverses the legacy ENC2 scheme:
//
//	raw = b64(payload); salt=raw[0:16]; nonce=raw[16:28]; tag=raw[28:44]; ct=raw[44:]
//	key = PBKDF2-HMAC-SHA256(SECRET_KEY, salt, 100000, 32)
//	plaintext = AES-256-GCM(key, nonce).open(ct, tag)
func Decrypt(v, secretKey string) (string, error) {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, ENC2Prefix) {
		return "", ErrNotEncrypted
	}
	if strings.TrimSpace(secretKey) == "" {
		return "", ErrNoSecretKey
	}
	raw, err := base64.StdEncoding.DecodeString(v[len(ENC2Prefix):])
	if err != nil {
		return "", ErrMalformed
	}
	if len(raw) < 44 {
		return "", ErrMalformed
	}
	salt, nonce, tag, ct := raw[:16], raw[16:28], raw[28:44], raw[44:]
	key := pbkdf2.Key([]byte(secretKey), salt, 100000, 32, sha256.New)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	buf := make([]byte, 0, len(ct)+len(tag))
	buf = append(buf, ct...)
	buf = append(buf, tag...)
	pt, err := gcm.Open(nil, nonce, buf, nil)
	if err != nil {
		return "", ErrAuthFailed
	}
	return string(pt), nil
}

// DecryptIfEncrypted returns v unchanged when it is not ENC2:, otherwise the decrypted value.
// On failure it returns the original value and the error.
func DecryptIfEncrypted(v, secretKey string) (string, error) {
	if !IsEncrypted(v) {
		return v, nil
	}
	pt, err := Decrypt(v, secretKey)
	if err != nil {
		return v, err
	}
	return pt, nil
}

// Encrypt produces an ENC2: value compatible with the legacy Python reader.
func Encrypt(plaintext, secretKey string) (string, error) {
	if strings.TrimSpace(secretKey) == "" {
		return "", ErrNoSecretKey
	}
	salt := make([]byte, 16)
	nonce := make([]byte, 12)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	key := pbkdf2.Key([]byte(secretKey), salt, 100000, 32, sha256.New)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), nil)
	ct, tag := sealed[:len(sealed)-16], sealed[len(sealed)-16:]
	raw := make([]byte, 0, 44+len(ct))
	raw = append(raw, salt...)
	raw = append(raw, nonce...)
	raw = append(raw, tag...)
	raw = append(raw, ct...)
	return ENC2Prefix + base64.StdEncoding.EncodeToString(raw), nil
}
