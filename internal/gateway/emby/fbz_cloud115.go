package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// MiniProgramCloud115ClientName identifies ephemeral MiniProgram 115 requests.
	MiniProgramCloud115ClientName = "XAZZ-MiniProgram"
	// MiniProgramCloud115DeviceName is the human-readable device name sent to FBZ.
	MiniProgramCloud115DeviceName = "MiniProgram-115"
	// MiniProgramCloud115DeviceID is the dedicated, fixed DeviceId exclusively used
	// by the MiniProgram for ephemeral FBZ 115 Cloud operations so cleanup ONLY
	// removes this ephemeral device and never touches real user client devices.
	MiniProgramCloud115DeviceID = "xazz-miniprogram-cloud115"

	fbzCloud115RequestTimeout = 20 * time.Second
)

// FBZStorageAccount mirrors one entry of FBZ's GET /api/admin/storage accounts list.
type FBZStorageAccount struct {
	ID            string  `json:"id"`
	Provider      string  `json:"provider"`
	Name          string  `json:"name"`
	Status        string  `json:"status"`
	CloudUserID   string  `json:"cloudUserId"`
	AuthMode      string  `json:"authMode"`
	AuthLabel     string  `json:"authLabel"`
	OwnerUserID   *string `json:"ownerUserId,omitempty"`
	OwnerUsername *string `json:"ownerUsername,omitempty"`
}

// normalizeFBZUUID converts a 32-character hex Emby ID into a canonical dashed
// UUID expected by FBZ's /api/admin/hosting/users/{public_id}/... routes.
func normalizeFBZUUID(id string) string {
	s := strings.TrimSpace(id)
	if len(s) != 32 {
		return s
	}
	for i := 0; i < 32; i++ {
		ch := s[i]
		isHex := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
		if !isHex {
			return s
		}
	}
	lower := strings.ToLower(s)
	return lower[0:8] + "-" + lower[8:12] + "-" + lower[12:16] + "-" + lower[16:20] + "-" + lower[20:32]
}

// WithDeviceIdentity derives a shallow client clone with a dedicated Emby client
// identity and request timeout, sharing the underlying transport without mutating c.
func (c *HTTPClient) WithDeviceIdentity(clientName, deviceName, deviceID string, timeout time.Duration) *HTTPClient {
	if c == nil {
		return nil
	}
	hc := *c.httpClient
	if timeout > 0 {
		hc.Timeout = timeout
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cn := strings.TrimSpace(clientName)
	if cn == "" {
		cn = c.clientName
	}
	dn := strings.TrimSpace(deviceName)
	if dn == "" {
		dn = c.deviceName
	}
	did := strings.TrimSpace(deviceID)
	if did == "" {
		did = c.deviceID
	}
	return &HTTPClient{
		baseURL:       c.baseURL,
		apiKey:        c.apiKey,
		httpClient:    &hc,
		logger:        c.logger,
		clientName:    cn,
		deviceName:    dn,
		deviceID:      did,
		clientVersion: c.clientVersion,
		nowFn:         c.nowFn,
	}
}

// GetAdminStorageAccounts reads configured storage accounts from FBZ's admin API
// (GET /api/admin/storage) without creating any user session or device.
func (c *HTTPClient) GetAdminStorageAccounts(ctx context.Context) ([]FBZStorageAccount, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	raw, err := root.doRaw(ctx, http.MethodGet, "/api/admin/storage", nil, nil, true)
	if err != nil {
		return nil, err
	}
	var env struct {
		Accounts []FBZStorageAccount `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("emby: decode admin storage accounts: %w", err)
	}
	if env.Accounts == nil {
		return []FBZStorageAccount{}, nil
	}
	return env.Accounts, nil
}

func isAllowedFBZCloud115SubPath(subPath string) bool {
	switch subPath {
	case "", "/login", "/poll", "/import-cookie", "/clear-cache", "/disconnect":
		return true
	default:
		return false
	}
}

func isAllowedFBZAdminRequestReadPath(reqPath string) bool {
	if reqPath == "" || strings.Contains(reqPath, "..") || strings.Contains(reqPath, "\\") || strings.ContainsAny(reqPath, "\r\n ") {
		return false
	}
	base := reqPath
	if idx := strings.IndexByte(base, '?'); idx >= 0 {
		base = base[:idx]
	}
	switch base {
	case "/api/requests/policy/public", "/api/requests/discover/search", "/api/admin/requests", "/api/admin/requests/policy":
		return true
	default:
		return false
	}
}

func isAllowedFBZUserRequestPath(method, reqPath string) bool {
	if reqPath == "" || strings.Contains(reqPath, "..") || strings.Contains(reqPath, "\\") || strings.ContainsAny(reqPath, "\r\n ") {
		return false
	}
	base := reqPath
	if idx := strings.IndexByte(base, '?'); idx >= 0 {
		base = base[:idx]
	}
	switch method {
	case http.MethodGet:
		return base == "/api/requests/policy/public" ||
			base == "/api/requests/discover/search" ||
			base == "/api/requests"
	case http.MethodPost:
		if base == "/api/requests" {
			return true
		}
		if strings.HasPrefix(base, "/api/requests/") && strings.HasSuffix(base, "/vote") {
			id := strings.TrimSuffix(strings.TrimPrefix(base, "/api/requests/"), "/vote")
			return fbzRequestID.MatchString(id)
		}
		return false
	case http.MethodDelete:
		if strings.HasPrefix(base, "/api/requests/") {
			id := strings.TrimPrefix(base, "/api/requests/")
			return fbzRequestID.MatchString(id)
		}
		return false
	default:
		return false
	}
}

// FBZAdminRequestReadCall executes a read-only FBZ requests endpoint using the
// configured Admin API key (zero user login, zero device slots).
func (c *HTTPClient) FBZAdminRequestReadCall(ctx context.Context, reqPath string) (int, []byte, error) {
	if !c.Configured() {
		return 0, nil, ErrNotConfigured
	}
	if !isAllowedFBZAdminRequestReadPath(reqPath) {
		return 0, nil, fmt.Errorf("%w: unsupported fbz request read path", ErrInvalidArgument)
	}
	root := c.fbzNoRedirect(strings.TrimSuffix(c.baseURL, "/emby"))
	callCtx, cancel := context.WithTimeout(ctx, fbzCloud115RequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, root.baseURL+reqPath, nil)
	if err != nil {
		return 0, nil, errors.New("emby: build fbz admin request failed")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", root.userAgentValue())
	req.Header.Set("X-Emby-Authorization", root.authHeaderValue())
	if root.apiKey != "" {
		req.Header.Set("X-Emby-Token", root.apiKey)
	}

	resp, err := root.httpClient.Do(req)
	if err != nil {
		return 0, nil, errors.New("emby: upstream fbz admin request failed")
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, errors.New("emby: read fbz admin response failed")
	}
	return resp.StatusCode, rawResp, nil
}

// FBZUserRequestCall executes one allowlisted FBZ /api/requests* operation using
// the dedicated ephemeral MiniProgram device (DeviceId="xazz-miniprogram-cloud115"),
// always revoking the temporary session and deleting ONLY that ephemeral device
// row in a deferred cleanup block.
func (c *HTTPClient) FBZUserRequestCall(
	ctx context.Context,
	username, password, method, reqPath string,
	payload any,
) (int, []byte, error) {
	if !c.Configured() {
		return 0, nil, ErrNotConfigured
	}
	user := strings.TrimSpace(username)
	if user == "" || password == "" {
		return 0, nil, fmt.Errorf("%w: username and password are required", ErrInvalidArgument)
	}
	upperMethod := strings.ToUpper(strings.TrimSpace(method))
	if !isAllowedFBZUserRequestPath(upperMethod, reqPath) {
		return 0, nil, fmt.Errorf("%w: unsupported fbz request path", ErrInvalidArgument)
	}

	ephem := c.WithDeviceIdentity(
		MiniProgramCloud115ClientName,
		MiniProgramCloud115DeviceName,
		MiniProgramCloud115DeviceID,
		fbzCloud115RequestTimeout,
	)

	authRes, err := ephem.AuthenticateSession(ctx, user, password)
	if err != nil {
		return 0, nil, err
	}
	if authRes == nil || strings.TrimSpace(authRes.AccessToken) == "" {
		return 0, nil, errors.New("emby: empty temporary access token")
	}

	userPublicID := normalizeFBZUUID(authRes.User.ID)
	accessToken := strings.TrimSpace(authRes.AccessToken)
	defer func() {
		_ = ephem.CleanupEphemeralSession(ctx, userPublicID, accessToken)
	}()

	var bodyReader io.Reader
	if upperMethod == http.MethodPost {
		bodyObj := payload
		if bodyObj == nil {
			bodyObj = map[string]any{}
		}
		rawReq, err := json.Marshal(bodyObj)
		if err != nil {
			return 0, nil, errors.New("emby: marshal fbz request failed")
		}
		bodyReader = bytes.NewReader(rawReq)
	}

	fbzRoot := strings.TrimSuffix(ephem.baseURL, "/emby")
	callCtx, cancel := context.WithTimeout(ctx, fbzCloud115RequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(callCtx, upperMethod, fbzRoot+reqPath, bodyReader)
	if err != nil {
		return 0, nil, errors.New("emby: build fbz user request failed")
	}
	authHeader := ephem.authHeaderValueWithToken(accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ephem.userAgentValue())
	req.Header.Set("X-Emby-Authorization", authHeader)
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("X-Emby-Token", accessToken)
	if upperMethod == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := ephem.httpClient.Do(req)
	if err != nil {
		return 0, nil, errors.New("emby: upstream fbz user request failed")
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, errors.New("emby: read fbz user response failed")
	}
	return resp.StatusCode, rawResp, nil
}

// FBZUserCloud115Call executes one personal FBZ /api/users/me/cloud115-account*
// operation using a dedicated ephemeral device (DeviceId="xazz-miniprogram-cloud115").
// In a deferred cleanup block, it always revokes the temporary session via
// POST /Sessions/Logout and removes ONLY the matching xazz-miniprogram-cloud115
// device row via FBZ Admin API so zero active devices or sessions linger.
// Passwords, cookies, and temporary tokens are never written to logs or errors.
func (c *HTTPClient) FBZUserCloud115Call(
	ctx context.Context,
	username, password, method, subPath string,
	payload any,
) (int, []byte, error) {
	if !c.Configured() {
		return 0, nil, ErrNotConfigured
	}
	user := strings.TrimSpace(username)
	if user == "" || password == "" {
		return 0, nil, fmt.Errorf("%w: username and password are required", ErrInvalidArgument)
	}
	if !isAllowedFBZCloud115SubPath(subPath) {
		return 0, nil, fmt.Errorf("%w: unsupported cloud115 sub-path", ErrInvalidArgument)
	}
	safeMethod := http.MethodGet
	if method == http.MethodPost {
		safeMethod = http.MethodPost
	}

	ephem := c.WithDeviceIdentity(
		MiniProgramCloud115ClientName,
		MiniProgramCloud115DeviceName,
		MiniProgramCloud115DeviceID,
		fbzCloud115RequestTimeout,
	)

	authRes, err := ephem.AuthenticateSession(ctx, user, password)
	if err != nil {
		return 0, nil, err
	}
	if authRes == nil || strings.TrimSpace(authRes.AccessToken) == "" {
		return 0, nil, errors.New("emby: empty temporary access token")
	}

	userPublicID := normalizeFBZUUID(authRes.User.ID)
	accessToken := strings.TrimSpace(authRes.AccessToken)
	defer func() {
		_ = ephem.CleanupEphemeralSession(ctx, userPublicID, accessToken)
	}()

	var bodyReader io.Reader
	if safeMethod == http.MethodPost {
		bodyObj := payload
		if bodyObj == nil {
			bodyObj = map[string]any{}
		}
		rawReq, err := json.Marshal(bodyObj)
		if err != nil {
			return 0, nil, errors.New("emby: marshal cloud115 request failed")
		}
		bodyReader = bytes.NewReader(rawReq)
	}

	fbzRoot := strings.TrimSuffix(ephem.baseURL, "/emby")
	reqURL := fbzRoot + "/api/users/me/cloud115-account" + subPath

	callCtx, cancel := context.WithTimeout(ctx, fbzCloud115RequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(callCtx, safeMethod, reqURL, bodyReader)
	if err != nil {
		return 0, nil, errors.New("emby: build cloud115 request failed")
	}
	authHeader := ephem.authHeaderValueWithToken(accessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", ephem.userAgentValue())
	req.Header.Set("X-Emby-Authorization", authHeader)
	req.Header.Set("Authorization", authHeader)
	req.Header.Set("X-Emby-Token", accessToken)
	if safeMethod == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := ephem.httpClient.Do(req)
	if err != nil {
		return 0, nil, errors.New("emby: upstream cloud115 request failed")
	}
	defer resp.Body.Close()

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, errors.New("emby: read cloud115 response failed")
	}
	return resp.StatusCode, rawResp, nil
}
