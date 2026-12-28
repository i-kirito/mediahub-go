package automation

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const wecomCookieDomain = "work.weixin.qq.com"

type cookieCloudEnvelope struct {
	Encrypted string `json:"encrypted"`
}

type cookieCloudPayload struct {
	CookieData map[string][]cookieCloudEntry `json:"cookie_data"`
}

type cookieCloudEntry struct {
	Name           string  `json:"name"`
	Value          string  `json:"value"`
	Domain         string  `json:"domain"`
	ExpirationDate float64 `json:"expirationDate"`
}

// ValidateCookieCloudURL validates http/https scheme, rejects userinfo/query/fragment, and enforces SSRF checks.
func ValidateCookieCloudURL(raw string, allowPrivate bool) (*url.URL, error) {
	u, err := ValidateExternalURL(raw, allowPrivate)
	if err != nil {
		return nil, err
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: CookieCloud 地址不允许包含 userinfo", ErrInvalidArgument)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: CookieCloud 地址不允许包含 query 或 fragment", ErrInvalidArgument)
	}
	return u, nil
}

// cookieCloudPassphrase derives the 16-byte ASCII passphrase: hex(md5(uuid + "-" + password))[:16].
func cookieCloudPassphrase(uuidStr, password string) []byte {
	sum := md5.Sum([]byte(uuidStr + "-" + password))
	hexStr := hex.EncodeToString(sum[:])
	return []byte(hexStr[:16])
}

// evpBytesToKeyMD5 implements OpenSSL EVP_BytesToKey(MD5, count=1) returning 32B AES-256 key + 16B IV.
func evpBytesToKeyMD5(passphrase, salt []byte) (key, iv []byte) {
	var derived []byte
	var prev []byte
	for len(derived) < 48 {
		h := md5.New()
		if len(prev) > 0 {
			h.Write(prev)
		}
		h.Write(passphrase)
		h.Write(salt)
		prev = h.Sum(nil)
		derived = append(derived, prev...)
	}
	return derived[:32], derived[32:48]
}

// pkcs7Unpad validates and removes PKCS#7 padding strictly.
func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || blockSize <= 0 || len(data)%blockSize != 0 {
		return nil, fmt.Errorf("%w: 密文长度未按分组对齐", ErrCookieCloudDecrypt)
	}
	pad := int(data[len(data)-1])
	if pad < 1 || pad > blockSize || pad > len(data) {
		return nil, fmt.Errorf("%w: PKCS7 填充字节无效", ErrCookieCloudDecrypt)
	}
	var bad byte
	for i := len(data) - pad; i < len(data); i++ {
		bad |= data[i] ^ byte(pad)
	}
	if bad != 0 {
		return nil, fmt.Errorf("%w: PKCS7 填充校验失败", ErrCookieCloudDecrypt)
	}
	return data[:len(data)-pad], nil
}

// DecryptCookieCloudPayload decrypts base64 CookieCloud ciphertext supporting both
// OpenSSL "Salted__" (EVP_BytesToKey AES-256-CBC) and non-salted (AES-128-CBC zero IV) formats.
func DecryptCookieCloudPayload(encryptedB64, uuidStr, password string) ([]byte, error) {
	encryptedB64 = strings.TrimSpace(encryptedB64)
	if encryptedB64 == "" {
		return nil, fmt.Errorf("%w: 密文为空", ErrCookieCloudDecrypt)
	}
	raw, err := base64.StdEncoding.DecodeString(encryptedB64)
	if err != nil {
		// Try tolerant RawStdEncoding / newline-stripped base64.
		cleaned := strings.NewReplacer("\r", "", "\n", "", " ", "").Replace(encryptedB64)
		raw, err = base64.StdEncoding.DecodeString(cleaned)
		if err != nil {
			return nil, fmt.Errorf("%w: Base64 解码失败", ErrCookieCloudDecrypt)
		}
	}

	passphrase := cookieCloudPassphrase(uuidStr, password)
	var (
		key        []byte
		iv         []byte
		ciphertext []byte
	)
	if len(raw) >= 16 && bytes.Equal(raw[:8], []byte("Salted__")) {
		salt := raw[8:16]
		key, iv = evpBytesToKeyMD5(passphrase, salt)
		ciphertext = raw[16:]
	} else {
		key = passphrase
		iv = make([]byte, aes.BlockSize)
		ciphertext = raw
	}

	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("%w: AES-CBC 密文长度无效", ErrCookieCloudDecrypt)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("%w: AES 初始化失败", ErrCookieCloudDecrypt)
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)

	unpadded, err := pkcs7Unpad(plain, aes.BlockSize)
	if err != nil {
		return nil, err
	}
	return unpadded, nil
}

// summarizeWeComCookies parses decrypted CookieCloud JSON, filters unexpired work.weixin.qq.com cookies,
// and returns ONLY redacted metadata (count & expiry bounds) — NEVER plaintext cookie names or values.
func summarizeWeComCookies(decryptedJSON []byte, now time.Time) (CookieCloudSummary, error) {
	var payload cookieCloudPayload
	if err := json.Unmarshal(decryptedJSON, &payload); err != nil {
		return CookieCloudSummary{}, fmt.Errorf("%w: 解密后的 JSON 解析失败", ErrCookieCloudDecrypt)
	}
	nowUnix := float64(now.UTC().Unix())
	count := 0
	var earliest, latest int64
	for mapDomain, entries := range payload.CookieData {
		normMapDomain := normalizeCookieDomain(mapDomain)
		for _, entry := range entries {
			d := normalizeCookieDomain(entry.Domain)
			if d == "" {
				d = normMapDomain
			}
			if d != wecomCookieDomain {
				continue
			}
			if entry.ExpirationDate > 0 && entry.ExpirationDate <= nowUnix {
				continue
			}
			count++
			if entry.ExpirationDate > 0 {
				exp := int64(entry.ExpirationDate)
				if earliest == 0 || exp < earliest {
					earliest = exp
				}
				if exp > latest {
					latest = exp
				}
			}
		}
	}
	summary := CookieCloudSummary{
		OK:          count > 0,
		Domain:      wecomCookieDomain,
		CookieCount: count,
	}
	if earliest > 0 {
		summary.EarliestExpiry = time.Unix(earliest, 0).UTC().Format(time.RFC3339)
	}
	if latest > 0 {
		summary.LatestExpiry = time.Unix(latest, 0).UTC().Format(time.RFC3339)
	}
	if count > 0 {
		summary.Message = fmt.Sprintf("CookieCloud 解密成功，发现 %d 条有效 %s Cookie（明文已脱敏隐藏）", count, wecomCookieDomain)
	} else {
		summary.Message = fmt.Sprintf("CookieCloud 解密成功，但未找到未过期的 %s Cookie", wecomCookieDomain)
	}
	return summary, nil
}

func normalizeCookieDomain(d string) string {
	return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), ".")
}

// FetchCookieCloudSummary fetches and decrypts CookieCloud data over a direct no-redirect HTTP client,
// returning ONLY a redacted summary (count & expiry) with zero plaintext cookie exposure.
func FetchCookieCloudSummary(ctx context.Context, rawURL, uuidStr, password string, allowPrivate bool, baseClient *http.Client, now time.Time) (CookieCloudSummary, error) {
	u, err := ValidateCookieCloudURL(rawURL, allowPrivate)
	if err != nil {
		return CookieCloudSummary{}, redactError(err, uuidStr, password)
	}
	uuidStr = strings.TrimSpace(uuidStr)
	if uuidStr == "" || strings.TrimSpace(password) == "" {
		return CookieCloudSummary{}, fmt.Errorf("%w: CookieCloud UUID 和密码不能为空", ErrInvalidArgument)
	}
	endpoint := strings.TrimRight(u.String(), "/") + "/get/" + url.PathEscape(uuidStr)

	hc := newDirectNoRedirectClient(CookieCloudTimeout, allowPrivate, baseClient)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return CookieCloudSummary{}, redactError(err, uuidStr, password)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return CookieCloudSummary{}, redactError(fmt.Errorf("CookieCloud 请求失败: %w", err), uuidStr, password)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return CookieCloudSummary{}, fmt.Errorf("%w: CookieCloud 不允许重定向 (HTTP %d)", ErrSSRFBlocked, resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return CookieCloudSummary{}, fmt.Errorf("CookieCloud 返回 HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, CookieCloudMaxBody+1))
	if err != nil {
		return CookieCloudSummary{}, redactError(err, uuidStr, password)
	}
	if int64(len(body)) > CookieCloudMaxBody {
		return CookieCloudSummary{}, fmt.Errorf("%w: CookieCloud 响应体积超过 8 MiB 上限", ErrInvalidArgument)
	}

	var env cookieCloudEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return CookieCloudSummary{}, fmt.Errorf("%w: CookieCloud 响应 JSON 格式无效", ErrCookieCloudDecrypt)
	}
	plain, err := DecryptCookieCloudPayload(env.Encrypted, uuidStr, password)
	if err != nil {
		return CookieCloudSummary{}, redactError(err, uuidStr, password)
	}
	return summarizeWeComCookies(plain, now)
}
