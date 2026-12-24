package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

const defaultHDHiveDirectBaseURL = "https://re0.me"

func normalizeHDHiveDirectBaseURL(raw string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return defaultHDHiveDirectBaseURL, nil
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: 影巢直连地址必须是有效的 HTTPS URL", ErrInvalidArgument)
	}
	return base, nil
}

// NormalizeHDHiveRelayURL validates an optional self-hosted RE0 relay gateway base URL.
func NormalizeHDHiveRelayURL(raw string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return "", nil
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w: RE0 中转网关地址必须是有效的 HTTP/HTTPS URL", ErrInvalidArgument)
	}
	return base, nil
}

func (s *Service) fetchHDHiveRelayInfo(ctx context.Context, cfg DirectHDHiveSettings) (clientID, authorizeURLBase string, err error) {
	relayURL, err := NormalizeHDHiveRelayURL(cfg.RelayURL)
	if err != nil || relayURL == "" {
		return "", "", err
	}
	client := s.hdhiveOAuthHTTPClient
	if client == nil {
		client, err = BuildProxyHTTPClient(cfg.Proxy, 15*time.Second)
		if err != nil {
			return "", "", err
		}
		defer client.CloseIdleConnections()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, relayURL+"/re0/info", nil)
	if err != nil {
		return "", "", errors.New("RE0 中转网关地址无效")
	}
	req.Header.Set("Accept", "application/json")
	if strings.TrimSpace(cfg.RelayToken) != "" {
		req.Header.Set("X-Relay-Token", strings.TrimSpace(cfg.RelayToken))
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("连接 RE0 中转网关失败: %w", err)
	}
	defer resp.Body.Close()
	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out map[string]any
	decodeErr := readErr
	if decodeErr == nil {
		decodeErr = json.Unmarshal(rawBody, &out)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := ""
		if decodeErr == nil && out != nil {
			for _, k := range []string{"message", "error", "description"} {
				if v, ok := out[k].(string); ok && strings.TrimSpace(v) != "" {
					msg = strings.TrimSpace(v)
					break
				}
			}
		}
		if msg != "" {
			return "", "", fmt.Errorf("RE0 中转网关返回 HTTP %d: %s", resp.StatusCode, msg)
		}
		return "", "", fmt.Errorf("RE0 中转网关返回 HTTP %d", resp.StatusCode)
	}
	if decodeErr != nil || out == nil {
		return "", "", errors.New("RE0 中转网关返回了无效 JSON")
	}
	cid, _ := out["client_id"].(string)
	authBase, _ := out["authorize_url_base"].(string)
	cid = strings.TrimSpace(cid)
	authBase = strings.TrimRight(strings.TrimSpace(authBase), "/")
	if cid == "" {
		return "", "", errors.New("RE0 中转网关未返回有效的 client_id")
	}
	return cid, authBase, nil
}

// BuildProxyHTTPClient returns an HTTP client configured with optional HTTP/HTTPS/SOCKS5 proxy.
func BuildProxyHTTPClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed != "" {
		u, err := url.Parse(trimmed)
		if err != nil || u.Hostname() == "" {
			return nil, fmt.Errorf("%w: 代理地址格式无效", ErrInvalidArgument)
		}
		scheme := strings.ToLower(u.Scheme)
		switch scheme {
		case "http", "https", "socks5":
			// supported directly by net/http Transport.Proxy
		case "socks5h":
			u.Scheme = "socks5"
		default:
			return nil, fmt.Errorf("%w: 代理仅支持 http/https/socks5/socks5h 协议", ErrInvalidArgument)
		}
		transport.Proxy = http.ProxyURL(u)
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

func (s *Service) hdhiveOAuthCallbackBase(ctx context.Context, r *http.Request) string {
	for _, candidate := range []string{
		strings.TrimSpace(os.Getenv("EP_HDHIVE_OAUTH_CALLBACK_BASE")),
		s.configString(ctx, "hdhive", "public_url", ""),
	} {
		if candidate != "" {
			return strings.TrimRight(candidate, "/")
		}
	}
	if r != nil && r.Host != "" {
		scheme := "http"
		if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		return scheme + "://" + r.Host
	}
	return "http://localhost:10307"
}

// GET /api/plugins/hdhive/oauth/authorize
func (s *Service) handleHDHiveOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeDomainError(w, err)
		return
	}

	directCfg := s.HDHiveDirectFullSettings(ctx)
	relayURL, err := NormalizeHDHiveRelayURL(directCfg.RelayURL)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	baseURL, err := normalizeHDHiveDirectBaseURL(directCfg.BaseURL)
	if err != nil {
		writeErrorJSON(w, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	clientID := strings.TrimSpace(directCfg.ClientID)
	authorizeBase := baseURL + "/openapi/authorize"
	if relayURL != "" {
		discoveredCID, discoveredAuthBase, err := s.fetchHDHiveRelayInfo(ctx, directCfg)
		if err != nil {
			writeErrorJSON(w, http.StatusBadGateway, "relay_error", err.Error())
			return
		}
		clientID = discoveredCID
		if discoveredAuthBase != "" {
			authorizeBase = discoveredAuthBase
		}
	} else {
		if clientID == "" {
			if s.HDHiveSource(ctx) == "direct" {
				writeErrorJSON(w, http.StatusBadRequest, "missing_client_id", "请先在“解锁设置 → 本地/原生直连”填写 RE0 中转网关地址，或填写自己的 Open API Client ID 与应用 Secret 并保存")
				return
			}
			clientID = "mediahub-go"
		}
		if s.HDHiveSource(ctx) == "direct" && strings.TrimSpace(directCfg.APIKey) == "" {
			writeErrorJSON(w, http.StatusBadRequest, "missing_api_key", "请先在“解锁设置 → 本地/原生直连”填写 RE0 中转网关地址，或填写自己的 Open API 应用 Secret（X-API-Key）并保存")
			return
		}
	}

	rawState := make([]byte, 24)
	if _, err := rand.Read(rawState); err != nil {
		writeErrorJSON(w, http.StatusInternalServerError, "state_error", "failed to generate oauth state")
		return
	}
	state := hex.EncodeToString(rawState)
	sum := sha256.Sum256([]byte(state))
	stateHash := hex.EncodeToString(sum[:])

	now := s.nowFn().UTC()
	expiresAt := now.Add(10 * time.Minute)
	var targetAccountID *int64
	if rawAcc := strings.TrimSpace(r.URL.Query().Get("account_id")); rawAcc != "" {
		if id, err := strconv.ParseInt(rawAcc, 10, 64); err == nil && id > 0 {
			targetAccountID = &id
		}
	}

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		s.compat.memOAuthStates[stateHash] = expiresAt
		s.compat.mu.Unlock()
	} else {
		_, err := s.compat.writer.ExecContext(ctx, `
			INSERT INTO hdhive_oauth_states (state_hash, target_account_id, created_at, expires_at)
			VALUES (?, ?, ?, ?)
		`, stateHash, targetAccountID, float64(now.Unix()), float64(expiresAt.Unix()))
		if err != nil {
			writeDomainError(w, err)
			return
		}
	}

	redirectURI := s.hdhiveOAuthCallbackBase(ctx, r) + "/api/plugins/hdhive/oauth/callback"

	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", "meta query unlock write vip")
	q.Set("state", state)
	authorizeURL := authorizeBase + "?" + q.Encode()

	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "success",
		"success":          true,
		"authorize_url":    authorizeURL,
		"redirect_uri":     redirectURI,
		"state_expires_in": 600,
		"data": map[string]any{
			"authorize_url":    authorizeURL,
			"redirect_uri":     redirectURI,
			"state_expires_in": 600,
		},
	})
}

func (s *Service) consumeHDHiveOAuthState(ctx context.Context, state string) error {
	trimmed := strings.TrimSpace(state)
	if trimmed == "" {
		return errors.New("缺少 state 参数，请重新发起授权")
	}
	sum := sha256.Sum256([]byte(trimmed))
	stateHash := hex.EncodeToString(sum[:])
	now := s.nowFn().UTC()

	if s.compat.writer == nil {
		s.compat.mu.Lock()
		defer s.compat.mu.Unlock()
		exp, ok := s.compat.memOAuthStates[stateHash]
		if !ok {
			return errors.New("state 校验失败或已使用，请重新发起授权")
		}
		delete(s.compat.memOAuthStates, stateHash)
		if now.After(exp) {
			return errors.New("授权链接已过期（10 分钟），请重新发起授权")
		}
		return nil
	}

	tx, err := s.compat.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("读取授权状态失败: %w", err)
	}
	defer tx.Rollback()

	var expiresUnix float64
	err = tx.QueryRowContext(ctx, `
		SELECT expires_at FROM hdhive_oauth_states WHERE state_hash = ?
	`, stateHash).Scan(&expiresUnix)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("state 校验失败或已使用，请重新发起授权")
	}
	if err != nil {
		return fmt.Errorf("读取授权状态失败: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM hdhive_oauth_states WHERE state_hash = ?`, stateHash)
	if err != nil {
		return fmt.Errorf("核销授权状态失败: %w", err)
	}
	if affected, _ := res.RowsAffected(); affected != 1 {
		return errors.New("state 校验失败或已使用，请重新发起授权")
	}
	_, _ = tx.ExecContext(ctx, `DELETE FROM hdhive_oauth_states WHERE expires_at < ?`, float64(now.Unix()))
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("核销授权状态失败: %w", err)
	}
	if float64(now.Unix()) > expiresUnix {
		return errors.New("授权链接已过期（10 分钟），请重新发起授权")
	}
	return nil
}

type hdhiveOAuthTokenResult struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int64
}

func extractHDHiveOAuthTokens(out map[string]any) (hdhiveOAuthTokenResult, error) {
	pick := func(m map[string]any) hdhiveOAuthTokenResult {
		var res hdhiveOAuthTokenResult
		if m == nil {
			return res
		}
		if v, ok := m["access_token"].(string); ok {
			res.AccessToken = strings.TrimSpace(v)
		}
		if v, ok := m["refresh_token"].(string); ok {
			res.RefreshToken = strings.TrimSpace(v)
		}
		switch v := m["expires_in"].(type) {
		case float64:
			res.ExpiresIn = int64(v)
		case int64:
			res.ExpiresIn = v
		case int:
			res.ExpiresIn = int64(v)
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				res.ExpiresIn = n
			}
		}
		return res
	}
	res := pick(out)
	if res.AccessToken == "" {
		if data, ok := out["data"].(map[string]any); ok {
			res = pick(data)
		}
	}
	if res.AccessToken == "" {
		return res, errors.New("影巢 OAuth 响应未包含有效的 access_token")
	}
	return res, nil
}

func (s *Service) hdhiveOAuthRequest(ctx context.Context, cfg DirectHDHiveSettings, endpoint string, payload map[string]any) (hdhiveOAuthTokenResult, error) {
	relayURL, err := NormalizeHDHiveRelayURL(cfg.RelayURL)
	if err != nil {
		return hdhiveOAuthTokenResult{}, err
	}
	targetURL := ""
	useRelay := relayURL != ""
	if useRelay {
		targetURL = relayURL + "/re0/oauth" + endpoint
	} else {
		baseURL, err := normalizeHDHiveDirectBaseURL(cfg.BaseURL)
		if err != nil {
			return hdhiveOAuthTokenResult{}, err
		}
		if strings.TrimSpace(cfg.APIKey) == "" {
			return hdhiveOAuthTokenResult{}, fmt.Errorf("%w: 请先填写影巢 Open API 应用 Secret（X-API-Key）或配置 RE0 中转网关", ErrDependencyNotConfigured)
		}
		targetURL = baseURL + "/api/public/openapi/oauth" + endpoint
	}
	client := s.hdhiveOAuthHTTPClient
	if client == nil {
		client, err = BuildProxyHTTPClient(cfg.Proxy, 15*time.Second)
		if err != nil {
			return hdhiveOAuthTokenResult{}, err
		}
		defer client.CloseIdleConnections()
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return hdhiveOAuthTokenResult{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return hdhiveOAuthTokenResult{}, errors.New("影巢 OAuth 请求地址无效")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	if useRelay {
		if strings.TrimSpace(cfg.RelayToken) != "" {
			req.Header.Set("X-Relay-Token", strings.TrimSpace(cfg.RelayToken))
		}
	} else {
		req.Header.Set("X-API-Key", strings.TrimSpace(cfg.APIKey))
	}

	resp, err := client.Do(req)
	if err != nil {
		return hdhiveOAuthTokenResult{}, fmt.Errorf("连接影巢 OAuth 接口失败（如直连受限请配置代理）: %w", err)
	}
	defer resp.Body.Close()

	rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var out map[string]any
	decodeErr := readErr
	if decodeErr == nil {
		decodeErr = json.Unmarshal(rawBody, &out)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := ""
		if decodeErr == nil && out != nil {
			for _, k := range []string{"description", "message", "error_description", "error"} {
				if v, ok := out[k].(string); ok && strings.TrimSpace(v) != "" {
					msg = strings.TrimSpace(v)
					break
				}
			}
		}
		if msg != "" {
			return hdhiveOAuthTokenResult{}, fmt.Errorf("影巢 OAuth 返回 HTTP %d: %s", resp.StatusCode, msg)
		}
		return hdhiveOAuthTokenResult{}, fmt.Errorf("影巢 OAuth 返回 HTTP %d", resp.StatusCode)
	}
	if decodeErr != nil {
		return hdhiveOAuthTokenResult{}, errors.New("影巢 OAuth 返回了无效 JSON")
	}
	if okVal, exists := out["success"]; exists && okVal == false {
		msg := "操作失败"
		for _, k := range []string{"description", "message", "error"} {
			if v, ok := out[k].(string); ok && strings.TrimSpace(v) != "" {
				msg = strings.TrimSpace(v)
				break
			}
		}
		return hdhiveOAuthTokenResult{}, fmt.Errorf("影巢 OAuth 失败: %s", msg)
	}
	return extractHDHiveOAuthTokens(out)
}

// RefreshHDHiveDirectToken uses the saved encrypted refresh_token to renew access_token via re0.me OAuth.
func (s *Service) RefreshHDHiveDirectToken(ctx context.Context) (string, error) {
	cfg := s.HDHiveDirectFullSettings(ctx)
	if strings.TrimSpace(cfg.RefreshToken) == "" {
		return "", fmt.Errorf("%w: 未配置影巢 Refresh Token，无法自动续期", ErrDependencyNotConfigured)
	}
	payload := map[string]any{
		"grant_type":    "refresh_token",
		"refresh_token": cfg.RefreshToken,
	}
	if cfg.ClientID != "" {
		payload["client_id"] = cfg.ClientID
	}
	res, err := s.hdhiveOAuthRequest(ctx, cfg, "/refresh", payload)
	if err != nil {
		s.store.appendLog(ctx, "hdhive", "error", "OAuth refresh failed: "+err.Error())
		return "", err
	}
	var expiresAt time.Time
	if res.ExpiresIn > 0 {
		expiresAt = s.nowFn().UTC().Add(time.Duration(res.ExpiresIn) * time.Second)
	}
	if err := s.SaveHDHiveDirectTokens(ctx, res.AccessToken, res.RefreshToken, expiresAt); err != nil {
		return "", err
	}
	s.store.appendLog(ctx, "hdhive", "info", "OAuth access token refreshed automatically")
	return res.AccessToken, nil
}

func writeHDHiveOAuthHTML(w http.ResponseWriter, status int, title, body string, autoCloseMs int) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	script := ""
	if autoCloseMs > 0 {
		script = fmt.Sprintf(`<script>setTimeout(function(){window.close();},%d);</script>`, autoCloseMs)
	}
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"><title>%s</title><style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;background:#f8fafc;color:#0f172a;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;padding:20px;box-sizing:border-box}.card{max-width:440px;width:100%%;background:#fff;border:1px solid #e2e8f0;border-radius:16px;padding:24px;box-shadow:0 10px 30px rgba(15,23,42,.08)}h2{margin:0 0 8px;font-size:18px}p{margin:0;font-size:13px;line-height:1.6;color:#475569}</style></head><body><div class="card"><h2>%s</h2><p>%s</p></div>%s</body></html>`,
		html.EscapeString(title), html.EscapeString(title), html.EscapeString(body), script)
}

// GET /api/plugins/hdhive/oauth/callback
func (s *Service) handleHDHiveOAuthCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := s.compat.ensureSchema(ctx); err != nil {
		writeHDHiveOAuthHTML(w, http.StatusInternalServerError, "授权失败", "服务初始化失败，请稍后重试。", 3500)
		return
	}
	q := r.URL.Query()
	if oauthErr := strings.TrimSpace(q.Get("error")); oauthErr != "" {
		desc := strings.TrimSpace(q.Get("error_description"))
		if desc == "" {
			desc = oauthErr
		}
		writeHDHiveOAuthHTML(w, http.StatusBadRequest, "授权已取消或失败", desc, 3500)
		return
	}
	code := strings.TrimSpace(q.Get("code"))
	state := strings.TrimSpace(q.Get("state"))
	if code == "" {
		writeHDHiveOAuthHTML(w, http.StatusBadRequest, "授权失败", "回调缺少 code 参数，请重新发起授权。", 3500)
		return
	}
	if err := s.consumeHDHiveOAuthState(ctx, state); err != nil {
		writeHDHiveOAuthHTML(w, http.StatusBadRequest, "授权失败", err.Error(), 3500)
		return
	}

	cfg := s.HDHiveDirectFullSettings(ctx)
	redirectURI := s.hdhiveOAuthCallbackBase(ctx, r) + "/api/plugins/hdhive/oauth/callback"
	payload := map[string]any{
		"grant_type":   "authorization_code",
		"code":         code,
		"redirect_uri": redirectURI,
	}
	if cfg.ClientID != "" {
		payload["client_id"] = cfg.ClientID
	}
	res, err := s.hdhiveOAuthRequest(ctx, cfg, "/token", payload)
	if err != nil {
		s.store.appendLog(ctx, "hdhive", "error", "OAuth callback token exchange failed: "+err.Error())
		writeHDHiveOAuthHTML(w, http.StatusBadGateway, "授权失败", err.Error(), 4500)
		return
	}
	var expiresAt time.Time
	if res.ExpiresIn > 0 {
		expiresAt = s.nowFn().UTC().Add(time.Duration(res.ExpiresIn) * time.Second)
	}
	if err := s.SaveHDHiveDirectTokens(ctx, res.AccessToken, res.RefreshToken, expiresAt); err != nil {
		writeHDHiveOAuthHTML(w, http.StatusInternalServerError, "保存授权失败", err.Error(), 4500)
		return
	}
	s.store.appendLog(ctx, "hdhive", "info", "OAuth tokens saved via re0.me authorization callback")
	writeHDHiveOAuthHTML(w, http.StatusOK, "授权成功", "影巢（RE0）OAuth 授权已完成并加密保存，窗口即将自动关闭。", 1800)
}
