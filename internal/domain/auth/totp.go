package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

const (
	defaultTOTPIssuer = "MediaHub"
	totpPeriodSeconds = 30
	totpDigits        = 6
	totpSkewSteps     = 1
)

// TOTPSetup holds a newly generated RFC 6238 TOTP secret and provisioning URI.
type TOTPSetup struct {
	Secret  string `json:"secret"`
	URL     string `json:"otpauth_url"`
	Issuer  string `json:"issuer"`
	Account string `json:"account"`
}

// GenerateTOTPSecret generates a 160-bit Base32 TOTP secret and standard otpauth:// URI
// compatible with Google Authenticator, 1Password, Authy, and github.com/pquerna/otp/totp.
func GenerateTOTPSecret(issuer, account string) (*TOTPSetup, error) {
	issuer = strings.TrimSpace(issuer)
	if issuer == "" {
		issuer = defaultTOTPIssuer
	}
	account = strings.TrimSpace(account)
	if account == "" {
		return nil, errors.New("auth: totp account is required")
	}

	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("auth: generate totp secret: %w", err)
	}
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)

	label := url.PathEscape(issuer) + ":" + url.PathEscape(account)
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprintf("%d", totpDigits))
	q.Set("period", fmt.Sprintf("%d", totpPeriodSeconds))

	otpauthURL := "otpauth://totp/" + label + "?" + q.Encode()
	return &TOTPSetup{
		Secret:  secret,
		URL:     otpauthURL,
		Issuer:  issuer,
		Account: account,
	}, nil
}

// GenerateTOTPCode computes the 6-digit RFC 6238 TOTP code for secret at time t.
func GenerateTOTPCode(secret string, t time.Time) (string, error) {
	key, err := decodeBase32Secret(secret)
	if err != nil {
		return "", err
	}
	counter := uint64(t.UTC().Unix() / totpPeriodSeconds)
	return hotpSHA1(key, counter), nil
}

// VerifyTOTPCode validates a 6-digit TOTP code against secret at time now
// with +/- 1 step (30s) clock skew tolerance using constant-time comparison.
func VerifyTOTPCode(secret, code string, now time.Time) bool {
	cleanedCode := strings.TrimSpace(code)
	if len(cleanedCode) != totpDigits {
		return false
	}
	for i := 0; i < len(cleanedCode); i++ {
		if cleanedCode[i] < '0' || cleanedCode[i] > '9' {
			return false
		}
	}

	key, err := decodeBase32Secret(secret)
	if err != nil {
		return false
	}

	baseCounter := now.UTC().Unix() / totpPeriodSeconds
	matched := 0
	for offset := -totpSkewSteps; offset <= totpSkewSteps; offset++ {
		step := baseCounter + int64(offset)
		if step < 0 {
			continue
		}
		expected := hotpSHA1(key, uint64(step))
		if subtle.ConstantTimeCompare([]byte(cleanedCode), []byte(expected)) == 1 {
			matched = 1
		}
	}
	return matched == 1
}

func decodeBase32Secret(secret string) ([]byte, error) {
	normalized := strings.ToUpper(strings.TrimSpace(secret))
	normalized = strings.ReplaceAll(normalized, " ", "")
	normalized = strings.TrimRight(normalized, "=")
	if normalized == "" {
		return nil, errors.New("auth: empty totp secret")
	}
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(normalized)
	if err != nil || len(key) == 0 {
		return nil, errors.New("auth: invalid base32 totp secret")
	}
	return key, nil
}

func hotpSHA1(key []byte, counter uint64) string {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], counter)
	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(buf[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0f
	code := (uint32(sum[offset])&0x7f)<<24 |
		(uint32(sum[offset+1])&0xff)<<16 |
		(uint32(sum[offset+2])&0xff)<<8 |
		(uint32(sum[offset+3]) & 0xff)

	return fmt.Sprintf("%06d", code%1000000)
}
