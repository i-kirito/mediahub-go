package upload115

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"mediahub-go/internal/platform/logx"
)

const (
	defaultProBaseURL  = "https://proapi.115.com"
	defaultUplbBaseURL = "https://uplb.115.com"
	defaultWebBaseURL  = "https://webapi.115.com"
	defaultOSSEndpoint = "https://cn-shenzhen.oss.aliyuncs.com"

	uploadAppVersion = "27.0.5.7"
	uploadMD5Salt    = "Qclm8MGWUv59TnrR0XPg"
	uploadUserAgent  = "Mozilla/5.0 115disk/27.0.5.7 115Browser/27.0.5.7"
	ossUserAgent     = "aliyun-sdk-android/2.9.1"

	defaultMultipartThreshold = 5 * 1024 * 1024 // 5 MiB
	defaultPartSize           = 8 * 1024 * 1024 // 8 MiB
	minOSSPartSize            = 100 * 1024      // 100 KiB
	maxOSSParts               = 10000
	defaultSTSRefreshMargin   = 5 * time.Minute
	maxAPIResponseBytes       = 4 << 20
	dirCacheTTL               = 60 * time.Second
	dirCacheMaxEntries        = 512
)

type dirCacheEntry struct {
	cid      string
	cachedAt time.Time
}

var (
	re115CookiePairs = regexp.MustCompile(`(?i)\b(UID|CID|SEID|KID|PHPSESSID|acw_tc)=([^;\s,"'&]+)`)
	reOSSAuthHeader  = regexp.MustCompile(`(?i)\bOSS\s+[^:\s]+:[^\s,"']+`)
)

// UploadInfo represents the response of GET https://proapi.115.com/app/uploadinfo.
type UploadInfo struct {
	UserID        int64
	UserKey       string
	SizeLimit     int64
	UploadAllowed bool
}

// InitUploadRequest carries parameters for POST https://uplb.115.com/4.0/initupload.php.
type InitUploadRequest struct {
	ParentCID string
	FileName  string
	FileSize  int64
	PreID     string
	FileID    string
	FilePath  string // used when status == 7 (sign_check) requires byte-range SHA-1
}

// OSSCallbackParams carries 115's OSS callback directives.
type OSSCallbackParams struct {
	Callback    string `json:"callback"`
	CallbackVar string `json:"callback_var"`
}

// InitUploadResult represents the decrypted response from initupload.php.
type InitUploadResult struct {
	Status      int    // 2 = rapid hit, 1 = needs OSS upload
	StatusCode  int
	StatusMsg   string
	PickCode    string
	FileID      string
	Target      string
	Bucket      string
	Object      string
	Callback    OSSCallbackParams
	SignCheckOK bool
}

// OSSToken represents temporary Aliyun OSS STS credentials from GET /3.0/gettoken.php.
type OSSToken struct {
	AccessKeyID     string
	AccessKeySecret string
	SecurityToken   string
	Expiration      time.Time
}

// UploadConfirmResult carries 115-confirmed file identifiers after rapid or OSS upload.
type UploadConfirmResult struct {
	FileID   string
	PickCode string
	SHA1     string
	FileName string
	CID      string
}

// MultipartPart describes a completed OSS part for CompleteMultipartUpload.
type MultipartPart struct {
	PartNumber int
	ETag       string
}

// ProtocolClient abstracts the 115 upload & OSS operations for testability.
type ProtocolClient interface {
	HasCookie(ctx context.Context) bool
	GetUploadInfo(ctx context.Context) (*UploadInfo, error)
	EnsureDir(ctx context.Context, parentCID, name string) (string, error)
	InitUpload(ctx context.Context, info *UploadInfo, req InitUploadRequest) (*InitUploadResult, error)
	GetOSSToken(ctx context.Context) (*OSSToken, error)
	UploadOSSSingle(ctx context.Context, initRes *InitUploadResult, sts *OSSToken, filePath string, fileSize int64, limiter *TokenBucket, onProgress func(delta int64)) (*UploadConfirmResult, error)
	InitiateOSSMultipart(ctx context.Context, initRes *InitUploadResult, sts *OSSToken) (string, error)
	UploadOSSPart(ctx context.Context, initRes *InitUploadResult, sts *OSSToken, uploadID string, partNumber int, filePath string, offset, size int64, limiter *TokenBucket, onProgress func(delta int64)) (string, error)
	CompleteOSSMultipart(ctx context.Context, initRes *InitUploadResult, sts *OSSToken, uploadID string, parts []MultipartPart) (*UploadConfirmResult, error)
	MultipartThreshold() int64
	PartSizeFor(fileSize int64) int64
	STSRefreshMargin() time.Duration
}

// CookieProvider dynamically returns the decrypted 115 Cookie.
type CookieProvider func(ctx context.Context) string

// NativeClientOptions configures NativeClient.
type NativeClientOptions struct {
	CookieProvider     CookieProvider
	HTTPClient         *http.Client
	ProBaseURL         string
	UplbBaseURL        string
	WebBaseURL         string
	OSSEndpoint        string
	OSSPathStyle       bool
	MultipartThreshold int64
	MinPartSize        int64
	DefaultPartSize    int64
	STSRefreshMargin   time.Duration
	ECDHFactory        func() (*ECDHCipher, error)
	NowFunc            func() time.Time
	Logger             *logx.Logger
}

// NativeClient implements the pure Go 115 v4 upload & Aliyun OSS multipart client.
type NativeClient struct {
	cookieProvider     CookieProvider
	httpClient         *http.Client
	ossHTTPClient      *http.Client
	proBaseURL         string
	uplbBaseURL        string
	webBaseURL         string
	ossEndpoint        string
	ossPathStyle       bool
	multipartThreshold int64
	minPartSize        int64
	defaultPartSize    int64
	stsRefreshMargin   time.Duration
	ecdhFactory        func() (*ECDHCipher, error)
	nowFn              func() time.Time
	logger             *logx.Logger

	infoMu         sync.Mutex
	cachedInfo     *UploadInfo
	cachedCookieFP string
	cachedAt       time.Time

	dirMu    sync.Mutex
	dirCache map[string]dirCacheEntry
}

var _ ProtocolClient = (*NativeClient)(nil)

// NewNativeClient creates a pure Go 115 upload protocol client.
func NewNativeClient(opts NativeClientOptions) *NativeClient {
	proBase := strings.TrimRight(strings.TrimSpace(opts.ProBaseURL), "/")
	if proBase == "" {
		proBase = defaultProBaseURL
	}
	uplbBase := strings.TrimRight(strings.TrimSpace(opts.UplbBaseURL), "/")
	if uplbBase == "" {
		uplbBase = defaultUplbBaseURL
	}
	webBase := strings.TrimRight(strings.TrimSpace(opts.WebBaseURL), "/")
	if webBase == "" {
		webBase = defaultWebBaseURL
	}
	ossEp := strings.TrimRight(strings.TrimSpace(opts.OSSEndpoint), "/")
	if ossEp == "" {
		ossEp = defaultOSSEndpoint
	}
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	// Separate OSS HTTP client without a short total timeout so large parts don't time out under throttling.
	ossHC := opts.HTTPClient
	if ossHC == nil {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.ResponseHeaderTimeout = 60 * time.Second
		ossHC = &http.Client{Transport: tr}
	}
	threshold := opts.MultipartThreshold
	if threshold <= 0 {
		threshold = defaultMultipartThreshold
	}
	minPart := opts.MinPartSize
	if minPart <= 0 {
		minPart = minOSSPartSize
	}
	defPart := opts.DefaultPartSize
	if defPart <= 0 {
		defPart = defaultPartSize
	}
	margin := opts.STSRefreshMargin
	if margin <= 0 {
		margin = defaultSTSRefreshMargin
	}
	ecdhFn := opts.ECDHFactory
	if ecdhFn == nil {
		ecdhFn = NewECDHCipher
	}
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &NativeClient{
		cookieProvider:     opts.CookieProvider,
		httpClient:         hc,
		ossHTTPClient:      ossHC,
		proBaseURL:         proBase,
		uplbBaseURL:        uplbBase,
		webBaseURL:         webBase,
		ossEndpoint:        ossEp,
		ossPathStyle:       opts.OSSPathStyle,
		multipartThreshold: threshold,
		minPartSize:        minPart,
		defaultPartSize:    defPart,
		stsRefreshMargin:   margin,
		ecdhFactory:        ecdhFn,
		nowFn:              nowFn,
		logger:             opts.Logger,
		dirCache:           make(map[string]dirCacheEntry),
	}
}

func cookieFingerprint(ck string) string {
	sum := sha256.Sum256([]byte(ck))
	return hex.EncodeToString(sum[:8])
}

func (c *NativeClient) invalidateInfoCache() {
	c.infoMu.Lock()
	c.cachedInfo = nil
	c.cachedCookieFP = ""
	c.cachedAt = time.Time{}
	c.infoMu.Unlock()
}

func (c *NativeClient) invalidateDirCache() {
	c.dirMu.Lock()
	c.dirCache = make(map[string]dirCacheEntry)
	c.dirMu.Unlock()
}

func (c *NativeClient) invalidateCaches() {
	c.invalidateInfoCache()
	c.invalidateDirCache()
}

func (c *NativeClient) cookie(ctx context.Context) string {
	if c == nil || c.cookieProvider == nil {
		return ""
	}
	return strings.TrimSpace(c.cookieProvider(ctx))
}

func (c *NativeClient) HasCookie(ctx context.Context) bool {
	return c.cookie(ctx) != ""
}

func (c *NativeClient) MultipartThreshold() int64 {
	return c.multipartThreshold
}

func (c *NativeClient) STSRefreshMargin() time.Duration {
	return c.stsRefreshMargin
}

// PartSizeFor computes a valid OSS multipart part size for fileSize within 10,000 parts.
func (c *NativeClient) PartSizeFor(fileSize int64) int64 {
	partSize := c.defaultPartSize
	if partSize < c.minPartSize {
		partSize = c.minPartSize
	}
	if fileSize <= 0 {
		return partSize
	}
	// Ensure total parts stays safely below OSS 10,000-part cap.
	if fileSize/partSize >= maxOSSParts-100 {
		partSize = (fileSize / (maxOSSParts - 500)) + 1
		// Round up to nearest 1 MiB for clean alignment when larger than 1 MiB.
		const mib = 1024 * 1024
		if partSize > mib {
			partSize = ((partSize + mib - 1) / mib) * mib
		}
	}
	if partSize < c.minPartSize {
		partSize = c.minPartSize
	}
	return partSize
}

// GetUploadInfo fetches user_id and userkey via GET https://proapi.115.com/app/uploadinfo.
func (c *NativeClient) GetUploadInfo(ctx context.Context) (*UploadInfo, error) {
	ck := c.cookie(ctx)
	if ck == "" {
		return nil, ErrNotConfigured
	}

	ckFP := cookieFingerprint(ck)
	c.infoMu.Lock()
	if c.cachedInfo != nil && c.cachedCookieFP == ckFP && c.nowFn().Sub(c.cachedAt) < 10*time.Minute {
		cp := *c.cachedInfo
		c.infoMu.Unlock()
		return &cp, nil
	}
	c.infoMu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.proBaseURL+"/app/uploadinfo", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cookie", ck)
	req.Header.Set("User-Agent", uploadUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("115 uploadinfo request failed: %w", err), ck)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("115 uploadinfo read failed: %w", err), ck)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			c.invalidateCaches()
		}
		return nil, redactUploadErr(fmt.Errorf("115 uploadinfo HTTP %d: %s", resp.StatusCode, truncateString(string(body), 200)), ck)
	}

	var raw struct {
		Errno         int             `json:"errno"`
		ErrNo         int             `json:"errNo"`
		Error         string          `json:"error"`
		Message       string          `json:"message"`
		UserID        json.RawMessage `json:"user_id"`
		UserKey       string          `json:"userkey"`
		SizeLimit     json.RawMessage `json:"size_limit"`
		UploadAllowed *bool           `json:"upload_allowed"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, redactUploadErr(fmt.Errorf("115 uploadinfo decode failed: %w", err), ck)
	}
	userID := parseFlexibleInt64(raw.UserID)
	userKey := strings.TrimSpace(raw.UserKey)
	if userID <= 0 || userKey == "" {
		c.invalidateCaches()
		msg := firstNonEmptyStr(raw.Error, raw.Message)
		if msg == "" {
			msg = "missing user_id or userkey (cookie may be expired)"
		}
		return nil, redactUploadErr(fmt.Errorf("115 uploadinfo failed (errno=%d): %s", firstNonZeroInt(raw.Errno, raw.ErrNo), msg), ck, userKey)
	}
	allowed := true
	if raw.UploadAllowed != nil {
		allowed = *raw.UploadAllowed
	}
	info := &UploadInfo{
		UserID:        userID,
		UserKey:       userKey,
		SizeLimit:     parseFlexibleInt64(raw.SizeLimit),
		UploadAllowed: allowed,
	}

	c.infoMu.Lock()
	c.cachedInfo = info
	c.cachedCookieFP = ckFP
	c.cachedAt = c.nowFn()
	c.infoMu.Unlock()

	cp := *info
	return &cp, nil
}

// GenerateUploadSignature computes the 115 v4 `sig` parameter.
func GenerateUploadSignature(userID int64, userKey, fileID, target string) string {
	inner := sha1.Sum([]byte(strconv.FormatInt(userID, 10) + fileID + target + "0"))
	outer := sha1.Sum([]byte(userKey + hex.EncodeToString(inner[:]) + "000000"))
	return strings.ToUpper(hex.EncodeToString(outer[:]))
}

// GenerateUploadToken computes the 115 v4 `token` parameter.
func GenerateUploadToken(userID int64, fileID, fileSizeStr, signKey, signVal, timestampStr, appVersion string) string {
	uidStr := strconv.FormatInt(userID, 10)
	uidMD5 := md5.Sum([]byte(uidStr))
	tokenMD5 := md5.Sum([]byte(uploadMD5Salt + fileID + fileSizeStr + signKey + signVal + uidStr + timestampStr + hex.EncodeToString(uidMD5[:]) + appVersion))
	return hex.EncodeToString(tokenMD5[:])
}

// InitUpload calls POST https://uplb.115.com/4.0/initupload.php with ECDH P-224 + AES-128-CBC encryption.
// Handles status=2 (rapid hit), status=7 (sign_check range SHA-1 challenge), and status=1 (OSS upload params).
func (c *NativeClient) InitUpload(ctx context.Context, info *UploadInfo, req InitUploadRequest) (*InitUploadResult, error) {
	ck := c.cookie(ctx)
	if ck == "" {
		return nil, ErrNotConfigured
	}
	if info == nil || info.UserID <= 0 || strings.TrimSpace(info.UserKey) == "" {
		return nil, fmt.Errorf("%w: upload info missing user_id/userkey", ErrInvalidArgument)
	}
	if strings.TrimSpace(req.FileName) == "" || strings.TrimSpace(req.FileID) == "" || strings.TrimSpace(req.ParentCID) == "" {
		return nil, fmt.Errorf("%w: filename, fileid, and parent_cid are required", ErrInvalidArgument)
	}

	ecdhCipher, err := c.ecdhFactory()
	if err != nil {
		return nil, fmt.Errorf("init ecdh cipher: %w", err)
	}

	target := "U_1_" + strings.TrimSpace(req.ParentCID)
	userIDStr := strconv.FormatInt(info.UserID, 10)
	fileSizeStr := strconv.FormatInt(req.FileSize, 10)
	sig := GenerateUploadSignature(info.UserID, info.UserKey, req.FileID, target)

	signKey := ""
	signVal := ""
	signCheckUsed := false
	auth401Retries := 0

	// Loop at most 5 rounds (normal init + sign_check + occasional HTTP 401 retry).
	for round := 0; round < 5; round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ts := c.nowFn().UnixMilli()
		tsStr := strconv.FormatInt(ts, 10)

		kEC, err := ecdhCipher.EncodeToken(ts)
		if err != nil {
			return nil, fmt.Errorf("encode k_ec token: %w", err)
		}

		form := url.Values{}
		form.Set("appid", "0")
		form.Set("appversion", uploadAppVersion)
		form.Set("userid", userIDStr)
		form.Set("filename", req.FileName)
		form.Set("filesize", fileSizeStr)
		form.Set("fileid", req.FileID)
		if strings.TrimSpace(req.PreID) != "" {
			form.Set("preid", req.PreID)
		}
		form.Set("target", target)
		form.Set("sig", sig)
		form.Set("topupload", "true")
		form.Set("t", tsStr)
		form.Set("token", GenerateUploadToken(info.UserID, req.FileID, fileSizeStr, signKey, signVal, tsStr, uploadAppVersion))
		if signKey != "" && signVal != "" {
			form.Set("sign_key", signKey)
			form.Set("sign_val", signVal)
		}

		encrypted, err := ecdhCipher.Encrypt([]byte(form.Encode()))
		if err != nil {
			return nil, fmt.Errorf("encrypt initupload payload: %w", err)
		}

		endpoint := c.uplbBaseURL + "/4.0/initupload.php?k_ec=" + url.QueryEscape(kEC)
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encrypted))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		httpReq.Header.Set("Cookie", ck)
		httpReq.Header.Set("User-Agent", uploadUserAgent)

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			return nil, redactUploadErr(fmt.Errorf("115 initupload request failed: %w", err), ck, info.UserKey)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, redactUploadErr(fmt.Errorf("115 initupload read failed: %w", readErr), ck, info.UserKey)
		}
		if resp.StatusCode == http.StatusUnauthorized {
			c.invalidateCaches()
			if auth401Retries < 1 {
				auth401Retries++
				newCipher, cErr := c.ecdhFactory()
				if cErr != nil {
					return nil, fmt.Errorf("reinit ecdh cipher after 401: %w", cErr)
				}
				ecdhCipher = newCipher
				continue
			}
		}
		if resp.StatusCode != http.StatusOK {
			return nil, redactUploadErr(fmt.Errorf("115 initupload HTTP %d: %s", resp.StatusCode, truncateString(string(body), 200)), ck, info.UserKey)
		}

		decrypted, err := ecdhCipher.Decrypt(body)
		if err != nil {
			return nil, redactUploadErr(fmt.Errorf("115 initupload decrypt failed: %w", err), ck, info.UserKey)
		}

		var raw struct {
			Status     json.RawMessage `json:"status"`
			StatusCode int             `json:"statuscode"`
			StatusMsg  string          `json:"statusmsg"`
			PickCode   string          `json:"pickcode"`
			FileID     json.RawMessage `json:"fileid"`
			Target     string          `json:"target"`
			Bucket     string          `json:"bucket"`
			Object     string          `json:"object"`
			Callback   struct {
				Callback    string `json:"callback"`
				CallbackVar string `json:"callback_var"`
			} `json:"callback"`
			SignKey   string `json:"sign_key"`
			SignCheck string `json:"sign_check"`
		}
		if err := json.Unmarshal(decrypted, &raw); err != nil {
			return nil, redactUploadErr(fmt.Errorf("115 initupload decode json failed: %w", err), ck, info.UserKey)
		}

		status := int(parseFlexibleInt64(raw.Status))
		if raw.StatusCode != 0 && raw.StatusCode != 701 {
			c.invalidateCaches()
			return nil, redactUploadErr(fmt.Errorf("115 initupload rejected (status=%d, code=%d): %s", status, raw.StatusCode, raw.StatusMsg), ck, info.UserKey)
		}

		if status == 7 {
			if strings.TrimSpace(raw.SignKey) == "" || strings.TrimSpace(raw.SignCheck) == "" {
				return nil, errors.New("115 initupload status=7 missing sign_key or sign_check")
			}
			rangeHash, err := ComputeRangeSHA1(ctx, req.FilePath, raw.SignCheck)
			if err != nil {
				return nil, fmt.Errorf("compute sign_check range %q: %w", raw.SignCheck, err)
			}
			signKey = raw.SignKey
			signVal = rangeHash
			signCheckUsed = true
			continue
		}

		if status != 1 && status != 2 {
			return nil, redactUploadErr(fmt.Errorf("115 initupload unexpected status=%d code=%d msg=%s", status, raw.StatusCode, raw.StatusMsg), ck, info.UserKey)
		}

		res := &InitUploadResult{
			Status:     status,
			StatusCode: raw.StatusCode,
			StatusMsg:  raw.StatusMsg,
			PickCode:   strings.TrimSpace(raw.PickCode),
			FileID:     normalize115FileID(raw.FileID),
			Target:     strings.TrimSpace(raw.Target),
			Bucket:     strings.TrimSpace(raw.Bucket),
			Object:     strings.TrimSpace(raw.Object),
			Callback: OSSCallbackParams{
				Callback:    raw.Callback.Callback,
				CallbackVar: raw.Callback.CallbackVar,
			},
			SignCheckOK: signCheckUsed,
		}
		if status == 1 && (res.Bucket == "" || res.Object == "") {
			return nil, errors.New("115 initupload status=1 missing bucket or object")
		}
		return res, nil
	}

	return nil, errors.New("115 initupload exceeded maximum sign_check retries")
}

// GetOSSToken calls GET https://uplb.115.com/3.0/gettoken.php to acquire temporary Aliyun OSS STS credentials.
func (c *NativeClient) GetOSSToken(ctx context.Context) (*OSSToken, error) {
	ck := c.cookie(ctx)
	if ck == "" {
		return nil, ErrNotConfigured
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.uplbBaseURL+"/3.0/gettoken.php", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Cookie", ck)
	req.Header.Set("User-Agent", uploadUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("115 gettoken request failed: %w", err), ck)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("115 gettoken read failed: %w", err), ck)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			c.invalidateCaches()
		}
		return nil, redactUploadErr(fmt.Errorf("115 gettoken HTTP %d: %s", resp.StatusCode, truncateString(string(body), 200)), ck)
	}

	var raw struct {
		StatusCode      string `json:"StatusCode"`
		AccessKeyID     string `json:"AccessKeyID"`
		AccessKeySecret string `json:"AccessKeySecret"`
		SecurityToken   string `json:"SecurityToken"`
		Expiration      string `json:"Expiration"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, redactUploadErr(fmt.Errorf("115 gettoken decode failed: %w", err), ck)
	}
	if raw.StatusCode != "" && raw.StatusCode != "200" {
		return nil, redactUploadErr(fmt.Errorf("115 gettoken status=%s", raw.StatusCode), ck, raw.AccessKeyID, raw.AccessKeySecret, raw.SecurityToken)
	}
	if strings.TrimSpace(raw.AccessKeyID) == "" || strings.TrimSpace(raw.AccessKeySecret) == "" || strings.TrimSpace(raw.SecurityToken) == "" {
		return nil, errors.New("115 gettoken returned incomplete STS credentials")
	}
	exp := c.nowFn().Add(55 * time.Minute)
	if strings.TrimSpace(raw.Expiration) != "" {
		if parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(raw.Expiration)); err == nil {
			exp = parsed.UTC()
		}
	}
	return &OSSToken{
		AccessKeyID:     strings.TrimSpace(raw.AccessKeyID),
		AccessKeySecret: strings.TrimSpace(raw.AccessKeySecret),
		SecurityToken:   strings.TrimSpace(raw.SecurityToken),
		Expiration:      exp,
	}, nil
}

// EnsureDir idempotently resolves or creates a child folder under parentCID on 115.
func (c *NativeClient) EnsureDir(ctx context.Context, parentCID, name string) (string, error) {
	ck := c.cookie(ctx)
	if ck == "" {
		return "", ErrNotConfigured
	}
	pid := strings.TrimSpace(parentCID)
	if pid == "" {
		pid = "0"
	}
	dirName := strings.TrimSpace(name)
	if dirName == "" || dirName == "." {
		return pid, nil
	}

	cacheKey := cookieFingerprint(ck) + "\x00" + pid + "\x00" + dirName
	now := c.nowFn()
	c.dirMu.Lock()
	if cached, ok := c.dirCache[cacheKey]; ok && cached.cid != "" && now.Sub(cached.cachedAt) < dirCacheTTL {
		c.dirMu.Unlock()
		return cached.cid, nil
	}
	c.dirMu.Unlock()

	if existing, err := c.findChildDirCID(ctx, ck, pid, dirName); err == nil && existing != "" {
		c.cacheDir(cacheKey, existing)
		return existing, nil
	}

	// Attempt to create via POST /files/add.
	form := url.Values{}
	form.Set("pid", pid)
	form.Set("cname", dirName)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webBaseURL+"/files/add", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Cookie", ck)
	req.Header.Set("User-Agent", uploadUserAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", redactUploadErr(fmt.Errorf("115 mkdir request failed: %w", err), ck)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	_ = resp.Body.Close()
	if readErr != nil {
		return "", redactUploadErr(fmt.Errorf("115 mkdir read failed: %w", readErr), ck)
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			c.invalidateCaches()
		} else {
			c.invalidateDirCache()
		}
		return "", redactUploadErr(fmt.Errorf("115 mkdir HTTP %d: %s", resp.StatusCode, truncateString(string(body), 200)), ck)
	}

	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", redactUploadErr(fmt.Errorf("115 mkdir decode failed: %w", err), ck)
	}
	if isTrueAny(raw["state"]) {
		for _, container := range []map[string]any{raw, mapFromAny(raw["data"])} {
			for _, key := range []string{"cid", "file_id", "id"} {
				if cid := stringFromAny(container[key]); cid != "" && cid != "0" {
					c.cacheDir(cacheKey, cid)
					return cid, nil
				}
			}
		}
	}

	// Directory may already exist (e.g. errno=20004 or concurrent creation): re-list parent.
	if existing, findErr := c.findChildDirCID(ctx, ck, pid, dirName); findErr == nil && existing != "" {
		c.cacheDir(cacheKey, existing)
		return existing, nil
	}

	c.invalidateDirCache()
	msg := firstNonEmptyStr(stringFromAny(raw["error"]), stringFromAny(raw["message"]))
	if msg == "" {
		msg = "unknown mkdir error"
	}
	return "", redactUploadErr(fmt.Errorf("115 mkdir %q under %s failed: %s", dirName, pid, msg), ck)
}

func (c *NativeClient) cacheDir(key, cid string) {
	now := c.nowFn()
	c.dirMu.Lock()
	defer c.dirMu.Unlock()
	if len(c.dirCache) >= dirCacheMaxEntries {
		for k, v := range c.dirCache {
			if now.Sub(v.cachedAt) >= dirCacheTTL {
				delete(c.dirCache, k)
			}
		}
		if len(c.dirCache) >= dirCacheMaxEntries {
			c.dirCache = make(map[string]dirCacheEntry)
		}
	}
	c.dirCache[key] = dirCacheEntry{
		cid:      cid,
		cachedAt: now,
	}
}

func (c *NativeClient) findChildDirCID(ctx context.Context, ck, parentCID, dirName string) (string, error) {
	const pageLimit = 1150
	for offset := 0; offset < 10000; offset += pageLimit {
		q := url.Values{}
		q.Set("aid", "1")
		q.Set("cid", parentCID)
		q.Set("o", "user_ptime")
		q.Set("asc", "0")
		q.Set("offset", strconv.Itoa(offset))
		q.Set("show_dir", "1")
		q.Set("limit", strconv.Itoa(pageLimit))
		q.Set("natsort", "0")
		q.Set("format", "json")

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.webBaseURL+"/files?"+q.Encode(), nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("Cookie", ck)
		req.Header.Set("User-Agent", uploadUserAgent)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return "", redactUploadErr(fmt.Errorf("115 list dir failed: %w", err), ck)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return "", redactUploadErr(fmt.Errorf("115 list dir read failed: %w", readErr), ck)
		}
		if resp.StatusCode != http.StatusOK {
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
				c.invalidateCaches()
			} else {
				c.invalidateDirCache()
			}
			return "", redactUploadErr(fmt.Errorf("115 list dir HTTP %d", resp.StatusCode), ck)
		}

		var raw struct {
			State any `json:"state"`
			Count int `json:"count"`
			Data  []struct {
				CID  json.RawMessage `json:"cid"`
				FID  json.RawMessage `json:"fid"`
				N    string          `json:"n"`
				Name string          `json:"name"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &raw); err != nil {
			return "", err
		}
		if !isTrueAny(raw.State) {
			c.invalidateDirCache()
			return "", errors.New("115 list dir returned state=false")
		}
		for _, item := range raw.Data {
			// Directories have empty fid and non-empty cid.
			fid := parseFlexibleString(item.FID)
			if fid != "" && fid != "0" {
				continue
			}
			itemName := firstNonEmptyStr(item.N, item.Name)
			if itemName == dirName {
				if cid := parseFlexibleString(item.CID); cid != "" && cid != "0" {
					return cid, nil
				}
			}
		}
		if len(raw.Data) < pageLimit || offset+len(raw.Data) >= raw.Count {
			break
		}
	}
	return "", nil
}

// UploadOSSSingle uploads a small file via a single Aliyun OSS PutObject with 115 callback verification.
func (c *NativeClient) UploadOSSSingle(
	ctx context.Context,
	initRes *InitUploadResult,
	sts *OSSToken,
	filePath string,
	fileSize int64,
	limiter *TokenBucket,
	onProgress func(delta int64),
) (*UploadConfirmResult, error) {
	if initRes == nil || sts == nil {
		return nil, fmt.Errorf("%w: init result and STS token are required", ErrInvalidArgument)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("open file for OSS PUT: %w", err)
	}
	defer f.Close()

	reqURL, err := c.buildOSSURL(initRes.Bucket, initRes.Object, nil)
	if err != nil {
		return nil, err
	}
	bodyReader := NewProgressReader(ctx, io.LimitReader(f, fileSize), limiter, onProgress)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, bodyReader)
	if err != nil {
		return nil, err
	}
	req.ContentLength = fileSize
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", ossUserAgent)
	req.Header.Set("x-oss-security-token", sts.SecurityToken)
	if initRes.Callback.Callback != "" {
		req.Header.Set("x-oss-callback", base64.StdEncoding.EncodeToString([]byte(initRes.Callback.Callback)))
	}
	if initRes.Callback.CallbackVar != "" {
		req.Header.Set("x-oss-callback-var", base64.StdEncoding.EncodeToString([]byte(initRes.Callback.CallbackVar)))
	}
	c.signOSSRequest(req, initRes.Bucket, initRes.Object, nil, sts)

	resp, err := c.ossHTTPClient.Do(req)
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("OSS PutObject failed: %w", err), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("OSS PutObject read failed: %w", err), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, redactUploadErr(fmt.Errorf("OSS PutObject HTTP %d: %s", resp.StatusCode, truncateString(string(body), 300)), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	return parse115CallbackResponse(body, sts)
}

// InitiateOSSMultipart starts an Aliyun OSS sequential multipart upload and returns the uploadId.
func (c *NativeClient) InitiateOSSMultipart(ctx context.Context, initRes *InitUploadResult, sts *OSSToken) (string, error) {
	if initRes == nil || sts == nil {
		return "", fmt.Errorf("%w: init result and STS token are required", ErrInvalidArgument)
	}
	sub := map[string]string{
		"uploads":           "",
		"sequential":        "",
		"x-oss-enable-sha1": "",
	}
	reqURL, err := c.buildOSSURL(initRes.Bucket, initRes.Object, sub)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", ossUserAgent)
	req.Header.Set("x-oss-security-token", sts.SecurityToken)
	c.signOSSRequest(req, initRes.Bucket, initRes.Object, sub, sts)

	resp, err := c.ossHTTPClient.Do(req)
	if err != nil {
		return "", redactUploadErr(fmt.Errorf("OSS InitiateMultipartUpload failed: %w", err), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return "", redactUploadErr(fmt.Errorf("OSS InitiateMultipartUpload read failed: %w", err), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", redactUploadErr(fmt.Errorf("OSS InitiateMultipartUpload HTTP %d: %s", resp.StatusCode, truncateString(string(body), 300)), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}

	var parsed struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("decode OSS InitiateMultipartUpload XML: %w", err)
	}
	uploadID := strings.TrimSpace(parsed.UploadID)
	if uploadID == "" {
		return "", errors.New("OSS InitiateMultipartUpload returned empty UploadId")
	}
	return uploadID, nil
}

// UploadOSSPart streams a single file slice [offset, offset+size) to OSS UploadPart and returns its ETag.
func (c *NativeClient) UploadOSSPart(
	ctx context.Context,
	initRes *InitUploadResult,
	sts *OSSToken,
	uploadID string,
	partNumber int,
	filePath string,
	offset, size int64,
	limiter *TokenBucket,
	onProgress func(delta int64),
) (string, error) {
	if initRes == nil || sts == nil || strings.TrimSpace(uploadID) == "" || partNumber <= 0 {
		return "", fmt.Errorf("%w: invalid UploadOSSPart parameters", ErrInvalidArgument)
	}
	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("open file for OSS UploadPart %d: %w", partNumber, err)
	}
	defer f.Close()

	sub := map[string]string{
		"partNumber": strconv.Itoa(partNumber),
		"uploadId":   uploadID,
	}
	reqURL, err := c.buildOSSURL(initRes.Bucket, initRes.Object, sub)
	if err != nil {
		return "", err
	}

	section := io.NewSectionReader(f, offset, size)
	bodyReader := NewProgressReader(ctx, section, limiter, onProgress)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, reqURL, bodyReader)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", ossUserAgent)
	req.Header.Set("x-oss-security-token", sts.SecurityToken)
	c.signOSSRequest(req, initRes.Bucket, initRes.Object, sub, sts)

	resp, err := c.ossHTTPClient.Do(req)
	if err != nil {
		return "", redactUploadErr(fmt.Errorf("OSS UploadPart %d failed: %w", partNumber, err), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", redactUploadErr(fmt.Errorf("OSS UploadPart %d HTTP %d: %s", partNumber, resp.StatusCode, truncateString(string(body), 300)), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	etag := strings.Trim(strings.TrimSpace(resp.Header.Get("ETag")), `"`)
	if etag == "" {
		return "", fmt.Errorf("OSS UploadPart %d returned empty ETag", partNumber)
	}
	return etag, nil
}

// CompleteOSSMultipart finalizes the OSS multipart upload with X-Oss-Callback / X-Oss-Callback-Var
// and validates that 115's callback response reports state == true.
func (c *NativeClient) CompleteOSSMultipart(
	ctx context.Context,
	initRes *InitUploadResult,
	sts *OSSToken,
	uploadID string,
	parts []MultipartPart,
) (*UploadConfirmResult, error) {
	if initRes == nil || sts == nil || strings.TrimSpace(uploadID) == "" || len(parts) == 0 {
		return nil, fmt.Errorf("%w: invalid CompleteOSSMultipart parameters", ErrInvalidArgument)
	}
	sortedParts := append([]MultipartPart(nil), parts...)
	sort.Slice(sortedParts, func(i, j int) bool {
		return sortedParts[i].PartNumber < sortedParts[j].PartNumber
	})

	type xmlPart struct {
		PartNumber int    `xml:"PartNumber"`
		ETag       string `xml:"ETag"`
	}
	type xmlComplete struct {
		XMLName xml.Name  `xml:"CompleteMultipartUpload"`
		Parts   []xmlPart `xml:"Part"`
	}
	payload := xmlComplete{Parts: make([]xmlPart, 0, len(sortedParts))}
	for _, p := range sortedParts {
		etag := strings.Trim(strings.TrimSpace(p.ETag), `"`)
		payload.Parts = append(payload.Parts, xmlPart{
			PartNumber: p.PartNumber,
			ETag:       `"` + etag + `"`,
		})
	}
	xmlBytes, err := xml.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal CompleteMultipartUpload XML: %w", err)
	}

	sub := map[string]string{
		"uploadId": uploadID,
	}
	reqURL, err := c.buildOSSURL(initRes.Bucket, initRes.Object, sub)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(xmlBytes))
	if err != nil {
		return nil, err
	}
	req.ContentLength = int64(len(xmlBytes))
	req.Header.Set("Content-Type", "application/xml")
	req.Header.Set("User-Agent", ossUserAgent)
	req.Header.Set("x-oss-security-token", sts.SecurityToken)
	if initRes.Callback.Callback != "" {
		req.Header.Set("x-oss-callback", base64.StdEncoding.EncodeToString([]byte(initRes.Callback.Callback)))
	}
	if initRes.Callback.CallbackVar != "" {
		req.Header.Set("x-oss-callback-var", base64.StdEncoding.EncodeToString([]byte(initRes.Callback.CallbackVar)))
	}
	c.signOSSRequest(req, initRes.Bucket, initRes.Object, sub, sts)

	resp, err := c.ossHTTPClient.Do(req)
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("OSS CompleteMultipartUpload failed: %w", err), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, redactUploadErr(fmt.Errorf("OSS CompleteMultipartUpload read failed: %w", err), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, redactUploadErr(fmt.Errorf("OSS CompleteMultipartUpload HTTP %d: %s", resp.StatusCode, truncateString(string(body), 300)), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	return parse115CallbackResponse(body, sts)
}

func parse115CallbackResponse(body []byte, sts *OSSToken) (*UploadConfirmResult, error) {
	var raw struct {
		State   any    `json:"state"`
		Code    int    `json:"code"`
		Message string `json:"message"`
		Error   string `json:"error"`
		Data    struct {
			FileID   json.RawMessage `json:"file_id"`
			PickCode string          `json:"pick_code"`
			SHA1     string          `json:"sha1"`
			FileName string          `json:"file_name"`
			CID      json.RawMessage `json:"cid"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, redactUploadErr(fmt.Errorf("115 OSS callback response decode failed: %w", err), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	if !isTrueAny(raw.State) {
		msg := firstNonEmptyStr(raw.Message, raw.Error)
		if msg == "" {
			msg = "115 callback returned state=false"
		}
		return nil, redactUploadErr(fmt.Errorf("115 OSS callback failed (code=%d): %s", raw.Code, msg), sts.AccessKeyID, sts.AccessKeySecret, sts.SecurityToken)
	}
	res := &UploadConfirmResult{
		FileID:   normalize115FileID(raw.Data.FileID),
		PickCode: strings.TrimSpace(raw.Data.PickCode),
		SHA1:     strings.TrimSpace(raw.Data.SHA1),
		FileName: strings.TrimSpace(raw.Data.FileName),
		CID:      parseFlexibleString(raw.Data.CID),
	}
	if res.FileID == "" && res.PickCode == "" {
		return nil, errors.New("115 OSS callback returned state=true without file_id or pick_code")
	}
	return res, nil
}

func (c *NativeClient) buildOSSURL(bucket, object string, subresources map[string]string) (string, error) {
	ep := strings.TrimSpace(c.ossEndpoint)
	if !strings.Contains(ep, "://") {
		ep = "https://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil {
		return "", fmt.Errorf("invalid oss endpoint: %w", err)
	}

	host := u.Host
	hostname := u.Hostname()
	usePathStyle := c.ossPathStyle || hostname == "localhost" || net.ParseIP(hostname) != nil

	cleanObject := strings.TrimLeft(object, "/")
	escapedObj := escapeOSSObjectPath(cleanObject)
	if usePathStyle {
		u.Path = "/" + url.PathEscape(bucket) + "/" + escapedObj
	} else {
		u.Host = bucket + "." + host
		u.Path = "/" + escapedObj
	}
	if len(subresources) > 0 {
		keys := make([]string, 0, len(subresources))
		for k := range subresources {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			if v := subresources[k]; v != "" {
				parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
			} else {
				parts = append(parts, url.QueryEscape(k))
			}
		}
		u.RawQuery = strings.Join(parts, "&")
	}
	return u.String(), nil
}

func escapeOSSObjectPath(obj string) string {
	if obj == "" {
		return ""
	}
	segs := strings.Split(obj, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// signOSSRequest attaches GMT Date and Aliyun OSS V1 HMAC-SHA1 Authorization header.
func (c *NativeClient) signOSSRequest(req *http.Request, bucket, object string, subresources map[string]string, sts *OSSToken) {
	date := c.nowFn().UTC().Format(http.TimeFormat)
	req.Header.Set("Date", date)

	contentMD5 := req.Header.Get("Content-MD5")
	contentType := req.Header.Get("Content-Type")
	canonHeaders := canonicalizeOSSHeaders(req.Header)
	canonResource := canonicalizeOSSResource(bucket, object, subresources)

	stringToSign := req.Method + "\n" +
		contentMD5 + "\n" +
		contentType + "\n" +
		date + "\n" +
		canonHeaders +
		canonResource

	mac := hmac.New(sha1.New, []byte(sts.AccessKeySecret))
	_, _ = mac.Write([]byte(stringToSign))
	sig := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	req.Header.Set("Authorization", "OSS "+sts.AccessKeyID+":"+sig)
}

func canonicalizeOSSHeaders(h http.Header) string {
	type kv struct {
		k string
		v string
	}
	var items []kv
	for k, vals := range h {
		lk := strings.ToLower(strings.TrimSpace(k))
		if !strings.HasPrefix(lk, "x-oss-") {
			continue
		}
		trimmed := make([]string, 0, len(vals))
		for _, v := range vals {
			trimmed = append(trimmed, strings.TrimSpace(v))
		}
		items = append(items, kv{k: lk, v: strings.Join(trimmed, ",")})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].k < items[j].k })
	var b strings.Builder
	for _, item := range items {
		b.WriteString(item.k)
		b.WriteByte(':')
		b.WriteString(item.v)
		b.WriteByte('\n')
	}
	return b.String()
}

func canonicalizeOSSResource(bucket, object string, subresources map[string]string) string {
	res := "/" + bucket + "/" + strings.TrimLeft(object, "/")
	if len(subresources) == 0 {
		return res
	}
	keys := make([]string, 0, len(subresources))
	for k := range subresources {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if v := subresources[k]; v != "" {
			parts = append(parts, k+"="+v)
		} else {
			parts = append(parts, k)
		}
	}
	return res + "?" + strings.Join(parts, "&")
}

// redactUploadSecrets removes Cookie, userkey, STS AK/SK/SecurityToken, and OSS signatures from strings.
func redactUploadSecrets(s string, secrets ...string) string {
	out := s
	for _, sec := range secrets {
		trimmed := strings.TrimSpace(sec)
		if trimmed == "" {
			continue
		}
		out = strings.ReplaceAll(out, trimmed, logx.RedactedValue)
		out = strings.ReplaceAll(out, url.QueryEscape(trimmed), logx.RedactedValue)
		// Also scrub individual cookie pairs if a full cookie string was passed.
		if strings.Contains(trimmed, "=") && strings.Contains(trimmed, ";") {
			for _, part := range strings.Split(trimmed, ";") {
				kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
				if len(kv) == 2 && len(strings.TrimSpace(kv[1])) >= 6 {
					val := strings.TrimSpace(kv[1])
					out = strings.ReplaceAll(out, val, logx.RedactedValue)
					out = strings.ReplaceAll(out, url.QueryEscape(val), logx.RedactedValue)
				}
			}
		}
	}
	out = re115CookiePairs.ReplaceAllString(out, "${1}="+logx.RedactedValue)
	out = reOSSAuthHeader.ReplaceAllString(out, "OSS "+logx.RedactedValue)
	return logx.RedactInlineSecrets(out)
}

func redactUploadErr(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	return errors.New(redactUploadSecrets(err.Error(), secrets...))
}

func parseFlexibleInt64(raw json.RawMessage) int64 {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return int64(f)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if parsed, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return parsed
		}
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		if b {
			return 1
		}
		return 0
	}
	return 0
}

func normalize115FileID(raw json.RawMessage) string {
	id := parseFlexibleString(raw)
	if id == "0" {
		return ""
	}
	return id
}

func parseFlexibleString(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return strconv.FormatInt(n, 10)
	}
	return strings.Trim(trimmed, `"`)
}

func isTrueAny(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case int:
		return t != 0
	case string:
		l := strings.ToLower(strings.TrimSpace(t))
		return l == "true" || l == "1"
	}
	return false
}

func mapFromAny(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func stringFromAny(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case float64:
		return strconv.FormatInt(int64(t), 10)
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func firstNonZeroInt(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}

func truncateString(s string, maxRunes int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "..."
}
